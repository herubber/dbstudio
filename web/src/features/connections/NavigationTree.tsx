import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  BookOpen,
  Boxes,
  ChevronDown,
  ChevronRight,
  Code2,
  Columns3,
  Database,
  Eye,
  FilePlus2,
  GitBranch,
  KeyRound,
  Layers,
  Link2,
  Loader2,
  MessageSquareText,
  MoreHorizontal,
  Network,
  Plus,
  RefreshCw,
  ScanEye,
  Search,
  SquareFunction,
  Table,
  Table2,
  TableProperties,
  Waypoints,
  Workflow,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import {
  extractApiError,
  type ConnectionProfile,
  type DatabaseInfo,
  type DialectSpec,
  type RoutineInfo,
  type SavedERDiagramSummary,
  type SchemaInfo,
  type TableSchema,
  type TableSummary,
} from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type TreeSelectionContext } from '@/entities/workbench/store';
import { safeCopyText } from '@/shared/lib/clipboard';
import { formatCompactDataType } from '@/shared/lib/sqlTypeFormat';
import { downloadBase64File, downloadTextFile } from '@/features/result-grid/cellFormat';
import {
  quoteIdentifierAuto,
  resolveQuoteDialectInfo,
  setTreeObjectDragData,
} from '@/features/query-workspace/sqlQuote';
import { ObjectOpsModal, type ObjectOpTarget } from './ObjectOpsModal';
import { TreeActionMenu, type TreeMenuItem, type TreeMenuState } from './TreeActionMenu';
import {
  closeConnectionScope,
  closeDatabaseScope,
  openBlankDesignERDiagramTab,
  openCompareTab,
  openDBAMonitorTab,
  openERDiagramTab,
  openNewQueryTab,
  openQuickNewQuery,
  openRoutineEditorTab,
  openSavedERDiagramTab,
  openTableDataTab,
  openTableDesignerTab,
  resolveNewQueryTarget,
} from './sessionActions';

interface DbObjectsCache {
  schemas: SchemaInfo[];
  tablesBySchema: Record<string, TableSummary[]>;
  routinesBySchema: Record<string, RoutineInfo[]>;
}

/**
 * 判断目录查询错误是否属于服务端瞬态会话已失效/关闭或底层空闲连接断开，
 * 命中时可通过静默重开会话并重试一次无感自愈（避免 WS 闪断后刷新目录把 Schema/表清零）。
 */
function isRecoverableSessionError(error: unknown): boolean {
  if (!error) return false;
  const text = extractApiError(error, '').toLowerCase();
  return (
    text.includes('会话不存在') ||
    text.includes('会话已关闭') ||
    text.includes('session not found') ||
    text.includes('session closed') ||
    text.includes('bad connection') ||
    text.includes('unexpected eof') ||
    text.includes('broken pipe') ||
    text.includes('connection reset') ||
    text.includes('closed network connection')
  );
}

/**
 * Navicat 式两级独立连接对象树：
 * 1) 连接节点：使用 maintenance 会话列库，绝不占用业务库；
 * 2) 数据库节点：独立开关，点亮绿灯，支持展开模式 → 表(含列/主键/索引/外键/触发器)/视图/程序体；
 */
export function NavigationTree() {
  const queryClient = useQueryClient();
  const connMaintSessions = useWorkbenchStore((s) => s.connMaintSessions);
  const openedDatabases = useWorkbenchStore((s) => s.openedDatabases);
  const setConnMaintSession = useWorkbenchStore((s) => s.setConnMaintSession);
  const setOpenedDatabase = useWorkbenchStore((s) => s.setOpenedDatabase);
  const openConnectionDialog = useWorkbenchStore((s) => s.openConnectionDialog);
  const openSourceViewer = useWorkbenchStore((s) => s.openSourceViewer);
  const openTransferModal = useWorkbenchStore((s) => s.openTransferModal);
  const catalogRefreshNonce = useWorkbenchStore((s) => s.catalogRefreshNonce);
  const erRefreshNonce = useWorkbenchStore((s) => s.erRefreshNonce);
  const bumpERRefresh = useWorkbenchStore((s) => s.bumpERRefresh);
  const selectedTreeContext = useWorkbenchStore((s) => s.selectedTreeContext);
  const setSelectedTreeContext = useWorkbenchStore((s) => s.setSelectedTreeContext);
  const setDefaultSchemaForDb = useWorkbenchStore((s) => s.setDefaultSchemaForDb);

  const [filter, setFilter] = useState('');
  const [showTreeComments, setShowTreeComments] = useState<boolean>(() => {
    try {
      const saved = window.localStorage.getItem('dbstudio.tree.comments.v1');
      return saved === null ? true : saved === '1';
    } catch {
      return true;
    }
  });
  const toggleTreeComments = () => {
    setShowTreeComments((prev) => {
      const next = !prev;
      try {
        window.localStorage.setItem('dbstudio.tree.comments.v1', next ? '1' : '0');
      } catch {
        // 忽略存储限制
      }
      return next;
    });
  };
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [loadingKeys, setLoadingKeys] = useState<Record<string, boolean>>({});
  const [opTarget, setOpTarget] = useState<ObjectOpTarget | null>(null);
  const [renamingER, setRenamingER] = useState<{ id: string; name: string; saving: boolean } | null>(null);
  const [treeMenu, setTreeMenu] = useState<TreeMenuState | null>(null);

  const [dbsByConn, setDbsByConn] = useState<Record<string, DatabaseInfo[]>>({});
  const [dbObjects, setDbObjects] = useState<Record<string, DbObjectsCache>>({});
  const [tableSchemas, setTableSchemas] = useState<Record<string, TableSchema>>({});

  // 持有最新展开态与缓存引用，避免异步刷新或 effect 回调读取到陈旧闭包
  const expandedRef = useRef(expanded);
  expandedRef.current = expanded;
  const dbObjectsRef = useRef(dbObjects);
  dbObjectsRef.current = dbObjects;
  const tableSchemasRef = useRef(tableSchemas);
  tableSchemasRef.current = tableSchemas;

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
  });

  const dialectsQuery = useQuery({
    queryKey: ['dialects'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/dialects');
      if (error || !data) throw new Error(extractApiError(error));
      return data.dialects;
    },
    staleTime: Infinity,
  });

  // 轻量加载全部已保存 ER 图摘要（不含大图载荷），按 连接+库+模式 分组挂入左侧树同级「ER 图」文件夹
  const savedERsQuery = useQuery({
    queryKey: ['saved-er-diagrams', erRefreshNonce],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/schema/er/saved');
      if (error || !data) throw new Error(extractApiError(error));
      return data.items;
    },
    staleTime: 30_000,
  });

  const savedERsByScope = useMemo(() => {
    const map = new Map<string, SavedERDiagramSummary[]>();
    for (const item of savedERsQuery.data ?? []) {
      const key = `${item.conn_id || ''}::${(item.database || '').toLowerCase()}::${(item.schema || '').toLowerCase()}`;
      const list = map.get(key) ?? [];
      list.push(item);
      map.set(key, list);
    }
    return map;
  }, [savedERsQuery.data]);

  // 独立设计草稿 ER 图（未绑定 conn_id 或其绑定连接不在当前连接列表中），避免在对象树中隐身
  const standaloneERs = useMemo(() => {
    const validConnIds = new Set((connsQuery.data ?? []).map((c) => c.conn_id).filter(Boolean));
    const q = filter.trim().toLowerCase();
    return (savedERsQuery.data ?? []).filter((item) => {
      const isStandalone = !item.conn_id || !validConnIds.has(item.conn_id);
      if (!isStandalone) return false;
      if (!q) return true;
      return (
        item.name.toLowerCase().includes(q) ||
        (item.description ?? '').toLowerCase().includes(q) ||
        (item.driver ?? '').toLowerCase().includes(q)
      );
    });
  }, [savedERsQuery.data, connsQuery.data, filter]);

  const dialectSpecById = useMemo(() => {
    const map = new Map<string, DialectSpec>();
    for (const d of dialectsQuery.data ?? []) {
      map.set(d.id, d);
    }
    return map;
  }, [dialectsQuery.data]);

  const dialectSupportsSchema = useMemo(() => {
    const map = new Map<string, boolean>();
    for (const d of dialectsQuery.data ?? []) {
      map.set(d.id, d.supports_schema);
    }
    return map;
  }, [dialectsQuery.data]);

  const selectTreeNode = (
    nodeKey: string,
    kind: TreeSelectionContext['kind'],
    connId: string,
    database?: string,
    schema?: string,
  ) => {
    setSelectedTreeContext({ nodeKey, kind, connId, database, schema });
  };

  const isNodeSelected = (nodeKey: string) => selectedTreeContext?.nodeKey === nodeKey;
  const isMenuOpenFor = (nodeKey: string) => treeMenu?.nodeKey === nodeKey;

  const selectedRowClass = (nodeKey: string) =>
    isNodeSelected(nodeKey) || isMenuOpenFor(nodeKey)
      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] ring-1 ring-inset ring-[var(--accent-primary)]/40'
      : 'hover:bg-[var(--bg-hover)]';

  /** 行尾悬停动作区：平时隐藏零占位防截断对象名，悬停或菜单展开时显示 */
  const rowActionsClass = (nodeKey: string, extra = '') =>
    `${isMenuOpenFor(nodeKey) ? 'inline-flex' : 'hidden group-hover:inline-flex'} items-center gap-0.5 shrink-0 ${extra}`.trim();

  const quickQueryTarget = useMemo(() => {
    void selectedTreeContext;
    void openedDatabases;
    return resolveNewQueryTarget(connsQuery.data ?? []);
  }, [connsQuery.data, selectedTreeContext, openedDatabases]);

  const quickQueryTooltip = quickQueryTarget
    ? `新建查询（${quickQueryTarget.conn.name}${
        quickQueryTarget.database
          ? ` / ${quickQueryTarget.database}${quickQueryTarget.schema ? `.${quickQueryTarget.schema}` : ''}`
          : ''
      }）`
    : '新建查询（请先添加连接）';

  const connections = useMemo(() => {
    const q = filter.trim().toLowerCase();
    const list = connsQuery.data ?? [];
    if (!q) return list;
    return list.filter((c) => {
      if (
        c.name.toLowerCase().includes(q) ||
        c.driver.toLowerCase().includes(q) ||
        (c.group ?? '').toLowerCase().includes(q)
      ) {
        return true;
      }
      // 若已展开库中存在匹配表名/表注释/视图/函数/ER 图名，同样保留所属连接
      const cid = c.conn_id ?? '';
      const prefix = `${cid}::`;
      for (const [k, cache] of Object.entries(dbObjects)) {
        if (!k.startsWith(prefix)) continue;
        for (const tbls of Object.values(cache.tablesBySchema)) {
          if (
            tbls.some(
              (t) =>
                t.name.toLowerCase().includes(q) ||
                (t.comment ?? '').toLowerCase().includes(q),
            )
          ) {
            return true;
          }
        }
        for (const rts of Object.values(cache.routinesBySchema)) {
          if (
            rts.some(
              (r) =>
                r.name.toLowerCase().includes(q) ||
                (r.comment ?? '').toLowerCase().includes(q),
            )
          ) {
            return true;
          }
        }
      }
      if (
        (savedERsQuery.data ?? []).some(
          (er) =>
            er.conn_id === cid &&
            (er.name.toLowerCase().includes(q) || (er.description ?? '').toLowerCase().includes(q)),
        )
      ) {
        return true;
      }
      return false;
    });
  }, [connsQuery.data, filter, dbObjects, savedERsQuery.data]);

  /** 按当前连接方言规则复制对象名（自动判断是否加引号） */
  const handleCopyQuotedObjectName = async (
    driver: string,
    schemaName: string,
    objName: string,
    withSchema: boolean,
  ) => {
    const info = resolveQuoteDialectInfo(driver, null, dialectSpecById.get(driver));
    const quotedName = quoteIdentifierAuto(objName, info);
    const text =
      withSchema && schemaName
        ? `${quoteIdentifierAuto(schemaName, info)}.${quotedName}`
        : quotedName;
    const ok = await safeCopyText(text);
    if (ok) {
      toast.success(`已复制：${text}`);
    } else {
      toast.warning('剪贴板不可用，请手动拖拽该对象到 SQL 编辑器');
    }
  };

  const groupedConnections = useMemo(() => {
    const groups = new Map<string, ConnectionProfile[]>();
    for (const c of connections) {
      const g = c.group?.trim() || '未分组连接';
      const arr = groups.get(g) ?? [];
      arr.push(c);
      groups.set(g, arr);
    }
    return Array.from(groups.entries());
  }, [connections]);

  const setLoading = (key: string, val: boolean) =>
    setLoadingKeys((prev) => ({ ...prev, [key]: val }));

  const toggleKey = (key: string, force?: boolean) =>
    setExpanded((prev) => ({ ...prev, [key]: force !== undefined ? force : !prev[key] }));

  /** 获取或重建连接级维护会话（仅用于列库与建删库，不占业务库） */
  const ensureMaintSession = async (
    conn: ConnectionProfile,
    forceReopen = false,
  ): Promise<string | null> => {
    const connId = conn.conn_id!;
    if (!forceReopen) {
      const existing = useWorkbenchStore.getState().connMaintSessions[connId];
      if (existing) return existing;
    }
    const { data, error } = await apiClient.POST('/api/v1/sessions/open', {
      body: {
        conn_id: connId,
        mode: 'maintenance',
        owner_client_id: streamWS.getClientID() ?? undefined,
      },
    });
    if (error || !data) {
      toast.error(`连接「${conn.name}」失败`, extractApiError(error));
      return null;
    }
    setConnMaintSession(connId, data.session_id);
    return data.session_id;
  };

  /** 在有效维护会话上执行请求；若因 WS 闪断导致服务端瞬态会话已回收，则自动重连并重试一次 */
  const withValidMaintSession = async <T,>(
    conn: ConnectionProfile,
    runner: (sid: string) => Promise<{ data?: T; error?: unknown }>,
  ): Promise<{ data?: T; error?: unknown; sid?: string } | null> => {
    const sid = await ensureMaintSession(conn, false);
    if (!sid) return null;
    const first = await runner(sid);
    if (!first.error) {
      return { ...first, sid };
    }
    if (!isRecoverableSessionError(first.error)) {
      return { ...first, sid };
    }
    const reopened = await ensureMaintSession(conn, true);
    if (!reopened) return null;
    const second = await runner(reopened);
    return { ...second, sid: reopened };
  };

  /** 获取或重建数据库级临时浏览会话（ephemeral） */
  const ensureDbSession = async (
    conn: ConnectionProfile,
    dbName: string,
    forceReopen = false,
  ): Promise<string | null> => {
    const connId = conn.conn_id!;
    const dbKey = `${connId}::${dbName}`;
    if (!forceReopen) {
      const existing = useWorkbenchStore.getState().openedDatabases[dbKey]?.sessionId;
      if (existing) return existing;
    }
    const { data, error } = await apiClient.POST('/api/v1/sessions/open', {
      body: {
        conn_id: connId,
        mode: 'ephemeral',
        database: conn.driver === 'sqlite' ? undefined : dbName,
        owner_client_id: streamWS.getClientID() ?? undefined,
      },
    });
    if (error || !data) {
      toast.error(`打开库「${dbName}」失败`, extractApiError(error));
      return null;
    }
    setOpenedDatabase({
      key: dbKey,
      connId,
      database: dbName,
      sessionId: data.session_id,
      driver: conn.driver,
    });
    return data.session_id;
  };

  /** 在有效单库浏览会话上执行请求；遇到会话已关闭/过期或底层连接断开时自动重开会话并重试一次 */
  const withValidDbSession = async <T,>(
    conn: ConnectionProfile,
    dbName: string,
    runner: (sid: string) => Promise<{ data?: T; error?: unknown }>,
  ): Promise<{ data?: T; error?: unknown; sid?: string } | null> => {
    const sid = await ensureDbSession(conn, dbName, false);
    if (!sid) return null;
    const first = await runner(sid);
    if (!first.error) {
      return { ...first, sid };
    }
    if (!isRecoverableSessionError(first.error)) {
      return { ...first, sid };
    }
    const reopened = await ensureDbSession(conn, dbName, true);
    if (!reopened) return null;
    const second = await runner(reopened);
    return { ...second, sid: reopened };
  };

  /** 清理已刷新模式下的表结构缓存；若某些表当前仍处于展开状态，顺手静默拉取最新列结构 */
  const refreshOrInvalidateTableSchemas = async (
    sid: string,
    dbKey: string,
    schemaName: string,
    latestTables: TableSummary[],
  ) => {
    const prefix = `${dbKey}::${schemaName}::`;
    const latestNameSet = new Set(latestTables.map((t) => t.name));
    const curSchemas = tableSchemasRef.current;
    const curExpanded = expandedRef.current;

    const affectedKeys = Object.keys(curSchemas).filter((k) => k.startsWith(prefix));
    if (affectedKeys.length === 0) return;

    const expandedTablesToReload: Array<{ tKey: string; tableName: string }> = [];
    const keysToDelete: string[] = [];
    const nodesToCollapse: string[] = [];

    for (const tKey of affectedKeys) {
      const tableName = tKey.slice(prefix.length);
      const nodeKey = `tbl:${tKey}`;
      if (!latestNameSet.has(tableName)) {
        keysToDelete.push(tKey);
        if (curExpanded[nodeKey]) nodesToCollapse.push(nodeKey);
      } else if (curExpanded[nodeKey]) {
        expandedTablesToReload.push({ tKey, tableName });
      } else {
        keysToDelete.push(tKey);
      }
    }

    if (keysToDelete.length > 0) {
      setTableSchemas((prev) => {
        const next = { ...prev };
        for (const k of keysToDelete) delete next[k];
        return next;
      });
    }
    if (nodesToCollapse.length > 0) {
      setExpanded((prev) => {
        const next = { ...prev };
        for (const nk of nodesToCollapse) next[nk] = false;
        return next;
      });
    }

    if (expandedTablesToReload.length > 0) {
      const reloaded = await Promise.all(
        expandedTablesToReload.map(async ({ tKey, tableName }) => {
          const res = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
            params: {
              path: { session_id: sid, table: tableName },
              query: { schema: schemaName || undefined },
            },
          });
          return { tKey, data: res.data };
        }),
      );
      setTableSchemas((prev) => {
        const next = { ...prev };
        for (const item of reloaded) {
          if (item.data) next[item.tKey] = item.data;
        }
        return next;
      });
    }
  };

  /** 第 1 级：打开连接（非 SQLite 走 maintenance 维护会话列库，零业务库占用） */
  const handleToggleConnection = async (conn: ConnectionProfile) => {
    const connId = conn.conn_id!;
    const nodeKey = `conn:${connId}`;
    if (expandedRef.current[nodeKey]) {
      toggleKey(nodeKey, false);
      return;
    }

    if (conn.driver === 'sqlite') {
      toggleKey(nodeKey, true);
      await openDatabaseNode(conn, 'main');
      return;
    }

    if (useWorkbenchStore.getState().connMaintSessions[connId] && dbsByConn[connId]) {
      toggleKey(nodeKey, true);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const dbsRes = await withValidMaintSession(conn, (sid) =>
        apiClient.GET('/api/v1/sessions/{session_id}/databases', {
          params: { path: { session_id: sid } },
        }),
      );
      if (!dbsRes) return;
      if (dbsRes.error || !dbsRes.data) {
        toast.error('获取数据库列表失败', extractApiError(dbsRes.error));
        return;
      }
      setDbsByConn((prev) => ({ ...prev, [connId]: dbsRes.data!.databases }));
      toggleKey(nodeKey, true);
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /**
   * 局部刷新指定模式（或无模式库）的表/视图/函数/触发器目录：
   * 1) 仅更新目标 schema 的缓存，绝不清空同库其他已展开 schema；
   * 2) 遇到 WS 闪断导致的会话失效时自动重建会话重试；
   * 3) 任一接口报错时保留原有缓存并弹窗提示，绝不覆写为 0 张表。
   */
  const refreshSchemaObjects = async (
    conn: ConnectionProfile,
    dbName: string,
    schemaName: string,
  ) => {
    const connId = conn.conn_id!;
    const dbKey = `${connId}::${dbName}`;
    const loadKey = schemaName ? `sch:${dbKey}:${schemaName}` : `db:${dbKey}`;

    setLoading(loadKey, true);
    try {
      const res = await withValidDbSession(conn, dbName, async (sid) => {
        const [tblRes, rtRes] = await Promise.all([
          apiClient.GET('/api/v1/sessions/{session_id}/tables', {
            params: { path: { session_id: sid }, query: { schema: schemaName || undefined } },
          }),
          apiClient.GET('/api/v1/sessions/{session_id}/routines', {
            params: { path: { session_id: sid }, query: { schema: schemaName || undefined } },
          }),
        ]);
        if (tblRes.error) return { error: tblRes.error };
        if (rtRes.error) return { error: rtRes.error };
        return {
          data: {
            tables: tblRes.data?.tables ?? [],
            routines: rtRes.data?.routines ?? [],
          },
        };
      });
      if (!res) return;
      if (res.error || !res.data) {
        toast.error(
          `刷新${schemaName ? `模式「${schemaName}」` : `数据库「${dbName}」`}目录失败`,
          extractApiError(res.error),
        );
        return;
      }

      const { tables, routines } = res.data;
      setDbObjects((prev) => {
        const cur = prev[dbKey] ?? { schemas: [], tablesBySchema: {}, routinesBySchema: {} };
        return {
          ...prev,
          [dbKey]: {
            ...cur,
            tablesBySchema: { ...cur.tablesBySchema, [schemaName]: tables },
            routinesBySchema: { ...cur.routinesBySchema, [schemaName]: routines },
          },
        };
      });
      if (res.sid) {
        await refreshOrInvalidateTableSchemas(res.sid, dbKey, schemaName, tables);
      }
    } finally {
      setLoading(loadKey, false);
    }
  };

  /**
   * 第 2 级：独立打开或整库刷新单个数据库：
   * - 首次打开：拉取模式列表与默认首模式对象；
   * - 强制刷新：重新拉取最新模式列表，并并发刷新全部当前已展开的模式，避免清空其他模式缓存；
   * - 发生会话失效时自动重建会话重试；请求失败时保留现有缓存，防止 Schema 消失或表归零。
   */
  const openDatabaseNode = async (conn: ConnectionProfile, dbName: string, forceRefresh = false) => {
    const connId = conn.conn_id!;
    const dbKey = `${connId}::${dbName}`;
    const nodeKey = `db:${dbKey}`;
    if (!forceRefresh && expandedRef.current[nodeKey] && dbObjectsRef.current[dbKey]) {
      toggleKey(nodeKey, false);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const supportsSchema = dialectSupportsSchema.get(conn.driver) ?? false;
      let activeSid: string | undefined;
      let schemas: SchemaInfo[] = [];

      if (supportsSchema) {
        const schRes = await withValidDbSession(conn, dbName, (sid) =>
          apiClient.GET('/api/v1/sessions/{session_id}/schemas', {
            params: { path: { session_id: sid } },
          }),
        );
        if (!schRes) return;
        if (schRes.error || !schRes.data) {
          toast.error(`获取库「${dbName}」模式列表失败`, extractApiError(schRes.error));
          return;
        }
        activeSid = schRes.sid;
        schemas = schRes.data.schemas ?? [];
      } else {
        const sid = await ensureDbSession(conn, dbName, false);
        if (!sid) return;
        activeSid = sid;
      }

      const defaultSchema = schemas[0]?.name ?? '';
      if (defaultSchema) {
        setDefaultSchemaForDb(dbKey, defaultSchema);
      }

      // 多模式库（PG/Kingbase/MSSQL 等）展开数据库时仅列出全部模式、不默认展开 public/首模式；
      // 整库刷新时仅并发刷新当前已展开的模式，未展开模式留待用户点击时按需懒加载
      let targetSchemas: string[];
      if (schemas.length > 0) {
        if (forceRefresh) {
          const curExpanded = expandedRef.current;
          targetSchemas = schemas
            .map((s) => s.name)
            .filter((name) => Boolean(curExpanded[`sch:${dbKey}:${name}`]));
        } else {
          targetSchemas = [];
        }
      } else {
        targetSchemas = [''];
      }

      const fetchOneSchema = async (schName: string) => {
        const res = await withValidDbSession(conn, dbName, async (sid) => {
          const [tblRes, rtRes] = await Promise.all([
            apiClient.GET('/api/v1/sessions/{session_id}/tables', {
              params: { path: { session_id: sid }, query: { schema: schName || undefined } },
            }),
            apiClient.GET('/api/v1/sessions/{session_id}/routines', {
              params: { path: { session_id: sid }, query: { schema: schName || undefined } },
            }),
          ]);
          if (tblRes.error) return { error: tblRes.error };
          if (rtRes.error) return { error: rtRes.error };
          return {
            data: {
              tables: tblRes.data?.tables ?? [],
              routines: rtRes.data?.routines ?? [],
            },
          };
        });
        return { schName, res };
      };

      const fetchedList = await Promise.all(targetSchemas.map(fetchOneSchema));
      const succeeded = fetchedList.filter((item) => item.res && !item.res.error && item.res.data);
      const failed = fetchedList.filter((item) => !item.res || item.res.error || !item.res.data);

      if (succeeded.length === 0 && failed.length > 0) {
        const firstErr = failed[0]?.res?.error;
        if (firstErr) {
          toast.error(`读取库「${dbName}」对象目录失败`, extractApiError(firstErr));
        }
        return;
      }

      if (failed.length > 0) {
        const failedNames = failed.map((f) => f.schName || dbName).join('、');
        toast.warning(`部分模式刷新失败（${failedNames}），已保留旧缓存`);
      }

      const prevCache = dbObjectsRef.current[dbKey];
      const nextTablesBySchema: Record<string, TableSummary[]> = {};
      const nextRoutinesBySchema: Record<string, RoutineInfo[]> = {};

      for (const item of succeeded) {
        nextTablesBySchema[item.schName] = item.res!.data!.tables;
        nextRoutinesBySchema[item.schName] = item.res!.data!.routines;
        if (item.res?.sid) activeSid = item.res.sid;
      }
      // 部分失败时保留该模式旧缓存，避免静默清空
      for (const item of failed) {
        if (prevCache?.tablesBySchema[item.schName]) {
          nextTablesBySchema[item.schName] = prevCache.tablesBySchema[item.schName]!;
        }
        if (prevCache?.routinesBySchema[item.schName]) {
          nextRoutinesBySchema[item.schName] = prevCache.routinesBySchema[item.schName]!;
        }
      }

      setDbObjects((prev) => ({
        ...prev,
        [dbKey]: {
          schemas,
          tablesBySchema: nextTablesBySchema,
          routinesBySchema: nextRoutinesBySchema,
        },
      }));

      // 同步更新或清理对应表结构缓存
      if (activeSid) {
        const refreshedSet = new Set(succeeded.map((s) => s.schName));
        await Promise.all(
          succeeded.map((item) =>
            refreshOrInvalidateTableSchemas(activeSid!, dbKey, item.schName, item.res!.data!.tables),
          ),
        );
        // 清理已折叠但曾经缓存过的旧表结构，避免下次展开时看到陈旧列
        const dbPrefix = `${dbKey}::`;
        setTableSchemas((prev) => {
          let changed = false;
          const next = { ...prev };
          for (const k of Object.keys(next)) {
            if (!k.startsWith(dbPrefix)) continue;
            const rest = k.slice(dbPrefix.length);
            const sep = rest.indexOf('::');
            const sch = sep >= 0 ? rest.slice(0, sep) : '';
            if (!refreshedSet.has(sch)) {
              delete next[k];
              changed = true;
            }
          }
          return changed ? next : prev;
        });
      }

      toggleKey(nodeKey, true);
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /** 展开指定模式（PG/Kingbase/MSSQL 多模式懒加载，带会话自愈与错误保护） */
  const handleToggleSchema = async (
    conn: ConnectionProfile,
    dbName: string,
    dbKey: string,
    schemaName: string,
  ) => {
    const nodeKey = `sch:${dbKey}:${schemaName}`;
    if (expandedRef.current[nodeKey]) {
      toggleKey(nodeKey, false);
      return;
    }
    if (dbObjectsRef.current[dbKey]?.tablesBySchema[schemaName]) {
      toggleKey(nodeKey, true);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const res = await withValidDbSession(conn, dbName, async (sid) => {
        const [tblRes, rtRes] = await Promise.all([
          apiClient.GET('/api/v1/sessions/{session_id}/tables', {
            params: { path: { session_id: sid }, query: { schema: schemaName } },
          }),
          apiClient.GET('/api/v1/sessions/{session_id}/routines', {
            params: { path: { session_id: sid }, query: { schema: schemaName } },
          }),
        ]);
        if (tblRes.error) return { error: tblRes.error };
        if (rtRes.error) return { error: rtRes.error };
        return {
          data: {
            tables: tblRes.data?.tables ?? [],
            routines: rtRes.data?.routines ?? [],
          },
        };
      });
      if (!res) return;
      if (res.error || !res.data) {
        toast.error(`加载模式「${schemaName}」对象失败`, extractApiError(res.error));
        return;
      }

      setDbObjects((prev) => {
        const cur = prev[dbKey] ?? { schemas: [], tablesBySchema: {}, routinesBySchema: {} };
        return {
          ...prev,
          [dbKey]: {
            ...cur,
            tablesBySchema: { ...cur.tablesBySchema, [schemaName]: res.data!.tables },
            routinesBySchema: { ...cur.routinesBySchema, [schemaName]: res.data!.routines },
          },
        };
      });
      toggleKey(nodeKey, true);
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /** 表节点真展开：直查权威 TableSchema 展示列/主键/索引/外键/触发器（带会话自愈） */
  const handleToggleTable = async (
    conn: ConnectionProfile,
    dbName: string,
    dbKey: string,
    schemaName: string,
    tableName: string,
  ) => {
    const tKey = `${dbKey}::${schemaName}::${tableName}`;
    const nodeKey = `tbl:${tKey}`;
    if (expandedRef.current[nodeKey]) {
      toggleKey(nodeKey, false);
      return;
    }
    if (tableSchemasRef.current[tKey]) {
      toggleKey(nodeKey, true);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const res = await withValidDbSession(conn, dbName, (sid) =>
        apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
          params: {
            path: { session_id: sid, table: tableName },
            query: { schema: schemaName || undefined },
          },
        }),
      );
      if (!res) return;
      if (res.error || !res.data) {
        toast.error(`读取表「${tableName}」结构失败`, extractApiError(res.error));
        return;
      }
      setTableSchemas((prev) => ({ ...prev, [tKey]: res.data! }));
      toggleKey(nodeKey, true);
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /** 查看任意表/视图/函数/过程/触发器的数据库精确原文源码（带会话自愈） */
  const handleViewSource = async (
    conn: ConnectionProfile,
    dbName: string,
    kind: 'table' | 'view' | 'mview' | 'function' | 'procedure' | 'trigger',
    schemaName: string,
    name: string,
  ) => {
    const res = await withValidDbSession(conn, dbName, (sid) =>
      apiClient.GET('/api/v1/sessions/{session_id}/source', {
        params: {
          path: { session_id: sid },
          query: { kind, name, schema: schemaName || undefined },
        },
      }),
    );
    if (!res) return;
    if (res.error || !res.data) {
      toast.error(`读取源码失败 (${name})`, extractApiError(res.error));
      return;
    }
    openSourceViewer(`${kind.toUpperCase()} · ${schemaName ? `${schemaName}.` : ''}${name}`, conn.driver, res.data.sql);
  };

  /** 生成表高频 SQL 模板并发送到新查询页签（带会话自愈） */
  const handleQuickTableSQL = async (
    conn: ConnectionProfile,
    dbName: string,
    schemaName: string,
    tableName: string,
    templateKind: 'select' | 'insert' | 'update' | 'delete' | 'create',
  ) => {
    const res = await withValidDbSession(conn, dbName, (sid) =>
      apiClient.POST('/api/v1/schema/table/quick-sql', {
        body: {
          session_id: sid,
          schema: schemaName || undefined,
          table: tableName,
          template_kind: templateKind,
        },
      }),
    );
    if (!res) return;
    if (res.error || !res.data) {
      toast.error('生成 SQL 模板失败', extractApiError(res.error));
      return;
    }
    openNewQueryTab(conn, dbName, schemaName, res.data.sql);
  };

  /** 一键导出数据字典（Excel .xlsx / Word .docx / 离线 HTML / Markdown，带会话自愈） */
  const handleExportDictionary = async (
    conn: ConnectionProfile,
    dbName: string,
    schemaName: string,
    format: 'xlsx' | 'docx' | 'html' | 'markdown',
  ) => {
    const labelMap: Record<typeof format, string> = {
      xlsx: 'Excel 数据字典 (.xlsx)',
      docx: 'Word 架构说明书 (.docx)',
      html: '离线 HTML 数据字典',
      markdown: 'Markdown 数据字典',
    };
    toast.info(`正在生成 ${labelMap[format]}...`);
    const res = await withValidDbSession(conn, dbName, (sid) =>
      apiClient.POST('/api/v1/schema/dictionary', {
        body: {
          session_id: sid,
          schema: schemaName || undefined,
          format,
        },
      }),
    );
    if (!res) return;
    if (res.error || !res.data) {
      toast.error('导出数据字典失败', extractApiError(res.error));
      return;
    }
    if (format === 'xlsx' || format === 'docx') {
      if (!res.data.binary_base64) {
        toast.error('导出数据字典失败', '服务端未返回二进制文档内容');
        return;
      }
      const fallbackMime =
        format === 'xlsx'
          ? 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'
          : 'application/vnd.openxmlformats-officedocument.wordprocessingml.document';
      downloadBase64File(res.data.filename, res.data.binary_base64, res.data.mime_type || fallbackMime);
    } else {
      const mime = format === 'html' ? 'text/html;charset=utf-8' : 'text/markdown;charset=utf-8';
      downloadTextFile(res.data.filename, res.data.content, mime);
    }
    toast.success(`已导出数据字典：${res.data.filename}（共 ${res.data.table_count} 张表）`);
  };

  /** 从左侧树直接导出已保存 / 设计草稿 ER 图为交付级文档（含分组、枚举、安全徽标与场景用例） */
  const handleExportSavedER = async (
    er: SavedERDiagramSummary,
    format: 'xlsx' | 'docx' | 'html' | 'markdown',
  ) => {
    const labelMap: Record<typeof format, string> = {
      xlsx: 'Excel 数据字典 (.xlsx)',
      docx: 'Word 架构说明书 (.docx)',
      html: '离线交互式 HTML',
      markdown: 'Markdown 架构手册',
    };
    toast.info(`正在导出「${er.name}」为 ${labelMap[format]}...`);
    const { data, error } = await apiClient.POST('/api/v1/schema/er/saved/{diagram_id}/export', {
      params: { path: { diagram_id: er.id } },
      body: {
        format,
        theme: 'light',
        include_legend: true,
      },
    });
    if (error || !data) {
      toast.error(`导出 ER 图「${er.name}」失败`, extractApiError(error));
      return;
    }
    if (format === 'xlsx' || format === 'docx') {
      if (!data.binary_base64) {
        toast.error('导出失败', '服务端未返回二进制文档内容');
        return;
      }
      const fallbackMime =
        format === 'xlsx'
          ? 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'
          : 'application/vnd.openxmlformats-officedocument.wordprocessingml.document';
      downloadBase64File(data.filename, data.binary_base64, data.mime_type || fallbackMime);
    } else {
      const mime = format === 'html' ? 'text/html;charset=utf-8' : 'text/markdown;charset=utf-8';
      downloadTextFile(data.filename, data.content, mime);
    }
    toast.success(`已导出：${data.filename}`);
  };

  const buildDictionaryMenuItem = (
    conn: ConnectionProfile,
    dbName: string,
    schemaName: string,
    divider = true,
  ): TreeMenuItem => ({
    label: '导出数据字典',
    divider,
    children: [
      { label: 'Excel 数据字典 (.xlsx)', onClick: () => void handleExportDictionary(conn, dbName, schemaName, 'xlsx') },
      { label: 'Word 架构说明书 (.docx)', onClick: () => void handleExportDictionary(conn, dbName, schemaName, 'docx') },
      { label: '离线自包含 HTML (.html)', divider: true, onClick: () => void handleExportDictionary(conn, dbName, schemaName, 'html') },
      { label: 'Markdown 字典 (.md)', onClick: () => void handleExportDictionary(conn, dbName, schemaName, 'markdown') },
    ],
  });

  const buildSavedERExportMenuItem = (er: SavedERDiagramSummary): TreeMenuItem => ({
    label: '导出文档 / 数据字典',
    divider: true,
    children: [
      { label: 'Excel 数据字典 (.xlsx)', onClick: () => void handleExportSavedER(er, 'xlsx') },
      { label: 'Word 架构说明书 (.docx)', onClick: () => void handleExportSavedER(er, 'docx') },
      { label: '离线交互式 HTML (.html)', divider: true, onClick: () => void handleExportSavedER(er, 'html') },
      { label: 'Markdown 架构手册 (.md)', onClick: () => void handleExportSavedER(er, 'markdown') },
    ],
  });

  /** 刷新指定连接的数据库列表（维护会话失效时自动重建） */
  const refreshConnectionDatabases = async (conn: ConnectionProfile) => {
    const connId = conn.conn_id!;
    const dbsRes = await withValidMaintSession(conn, (sid) =>
      apiClient.GET('/api/v1/sessions/{session_id}/databases', {
        params: { path: { session_id: sid } },
      }),
    );
    if (dbsRes?.data) {
      setDbsByConn((prev) => ({ ...prev, [connId]: dbsRes.data!.databases }));
    }
  };

  /** 打开安全 DDL 运维弹窗前确保具备最新有效会话（防止 WS 闪断后直接弹窗报会话过期） */
  const openDbObjectOp = async (
    conn: ConnectionProfile,
    dbName: string,
    target: Omit<ObjectOpTarget, 'sessionId' | 'driver' | 'reopenSession'>,
  ) => {
    const sid = await ensureDbSession(conn, dbName, false);
    if (!sid) return;
    setOpTarget({
      ...target,
      sessionId: sid,
      driver: conn.driver,
      reopenSession: () => ensureDbSession(conn, dbName, true),
    });
  };

  const openMaintObjectOp = async (
    conn: ConnectionProfile,
    target: Omit<ObjectOpTarget, 'sessionId' | 'driver' | 'reopenSession'>,
  ) => {
    const sid = await ensureMaintSession(conn, false);
    if (!sid) return;
    setOpTarget({
      ...target,
      sessionId: sid,
      driver: conn.driver,
      reopenSession: () => ensureMaintSession(conn, true),
    });
  };

  // 设计表建表/改表后自动静默刷新当前已打开的数据库对象树（保留全部已展开模式）
  useEffect(() => {
    if (catalogRefreshNonce === 0) return;
    const conns = connsQuery.data ?? [];
    for (const opened of Object.values(useWorkbenchStore.getState().openedDatabases)) {
      const conn = conns.find((c) => c.conn_id === opened.connId);
      if (conn) {
        void openDatabaseNode(conn, opened.database, true);
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [catalogRefreshNonce]);

  const showTreeMenu = (
    e: React.MouseEvent,
    items: TreeMenuItem[],
    nodeKey?: string,
  ) => {
    e.preventDefault();
    e.stopPropagation();
    setTreeMenu({ x: e.clientX, y: e.clientY, nodeKey, items });
  };

  /** 行尾「···」图标左键点击弹出与右键完全一致的菜单（再次点击同一节点即关闭） */
  const openTreeMenuFromButton = (
    e: React.MouseEvent<HTMLButtonElement>,
    nodeKey: string,
    items: TreeMenuItem[],
  ) => {
    e.preventDefault();
    e.stopPropagation();
    if (treeMenu?.nodeKey === nodeKey) {
      setTreeMenu(null);
      return;
    }
    const rect = e.currentTarget.getBoundingClientRect();
    setTreeMenu({
      x: rect.right + 4,
      y: rect.top,
      nodeKey,
      items,
    });
  };

  const renderMoreButton = (
    nodeKey: string,
    items: TreeMenuItem[],
    onSelect?: () => void,
    iconSizeClass = 'w-3 h-3',
  ) => (
    <button
      type="button"
      data-tree-menu-trigger={nodeKey}
      onClick={(e) => {
        onSelect?.();
        openTreeMenuFromButton(e, nodeKey, items);
      }}
      className={`p-0.5 rounded cursor-pointer ${
        isMenuOpenFor(nodeKey)
          ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)]'
          : 'hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]'
      }`}
      title="更多操作（同右键菜单）"
      aria-label="更多操作"
    >
      <MoreHorizontal className={iconSizeClass} />
    </button>
  );

  const handleDisconnectConnection = async (conn: ConnectionProfile) => {
    const connId = conn.conn_id!;
    await closeConnectionScope(connId);
    setDbsByConn((prev) => {
      const cp = { ...prev };
      delete cp[connId];
      return cp;
    });
    toggleKey(`conn:${connId}`, false);
    toast.info(`已断开连接「${conn.name}」`, '已有查询页签草稿已保留，可随时一键重连');
  };

  const handleCloseDb = async (connId: string, dbName: string) => {
    await closeDatabaseScope(connId, dbName);
    const dbKey = `${connId}::${dbName}`;
    toggleKey(`db:${dbKey}`, false);
    toast.info(`已关闭数据库「${dbName}」`);
  };

  const handleCloneConn = async (conn: ConnectionProfile) => {
    const { data, error } = await apiClient.POST('/api/v1/connections/{conn_id}/clone', {
      params: { path: { conn_id: conn.conn_id! } },
      body: {},
    });
    if (error || !data) {
      toast.error('克隆连接失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['connections'] });
    toast.success('已克隆连接', data.name);
  };

  const handleDeleteConn = async (conn: ConnectionProfile) => {
    const ok = await confirmAction({
      title: '删除数据库连接',
      message: `确认删除连接「${conn.name}」？\n关联的活动会话将被同步关闭（已打开的查询页签草稿将保留）。`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/connections/{conn_id}', {
      params: { path: { conn_id: conn.conn_id! } },
    });
    if (error) {
      toast.error('删除失败', extractApiError(error));
      return;
    }
    await closeConnectionScope(conn.conn_id!);
    await queryClient.invalidateQueries({ queryKey: ['connections'] });
    toast.success(`已删除连接「${conn.name}」`);
  };

  const handleDeleteSavedER = async (er: SavedERDiagramSummary) => {
    const ok = await confirmAction({
      title: '删除已保存的 ER 图',
      message: `确认删除 ER 图「${er.name}」？此操作不会影响数据库中的实际表结构。`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/schema/er/saved/{diagram_id}', {
      params: { path: { diagram_id: er.id } },
    });
    if (error) {
      toast.error('删除 ER 图失败', extractApiError(error));
      return;
    }
    bumpERRefresh();
    toast.success(`已删除 ER 图「${er.name}」`);
  };

  const handleConfirmRenameER = async () => {
    if (!renamingER || renamingER.saving) return;
    const nextName = renamingER.name.trim();
    if (!nextName) {
      toast.warning('ER 图名称不能为空');
      return;
    }
    setRenamingER((prev) => (prev ? { ...prev, saving: true } : null));
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/saved', {
        body: { id: renamingER.id, name: nextName },
      });
      if (error || !data) {
        toast.error('重命名 ER 图失败', extractApiError(error));
        return;
      }
      // 同步更新已打开的同 ID 页签标题
      const st = useWorkbenchStore.getState();
      const openTab = st.tabs.find((t) => t.kind === 'er-diagram' && t.erDiagramId === data.id);
      if (openTab) {
        st.updateTab(openTab.id, { title: `ER · ${data.name}` });
      }
      bumpERRefresh();
      setRenamingER(null);
      toast.success(`已重命名为「${data.name}」`);
    } finally {
      setRenamingER((prev) => (prev ? { ...prev, saving: false } : null));
    }
  };

  const renderSchemaContent = (conn: ConnectionProfile, dbName: string, dbKey: string, schemaName: string) => {
    const cache = dbObjects[dbKey];
    const allTables = cache?.tablesBySchema[schemaName] ?? [];
    const allRoutines = cache?.routinesBySchema[schemaName] ?? [];

    // 若用户输入了过滤词且并非专门匹配连接名/分组/方言，则同步按对象名过滤
    const q = filter.trim().toLowerCase();
    const connMatchedDirectly =
      q !== '' &&
      (conn.name.toLowerCase().includes(q) ||
        conn.driver.toLowerCase().includes(q) ||
        (conn.group ?? '').toLowerCase().includes(q));
    const objQuery = q && !connMatchedDirectly ? q : '';

    const rawBaseTables = allTables.filter((t) => t.kind === 'table');
    const rawViews = allTables.filter((t) => t.kind !== 'table');
    const rawFuncs = allRoutines.filter((r) => r.kind !== 'trigger');
    const rawTriggers = allRoutines.filter((r) => r.kind === 'trigger');
    const erScopeKey = `${conn.conn_id ?? ''}::${dbName.toLowerCase()}::${schemaName.toLowerCase()}`;
    const rawSavedERs = savedERsByScope.get(erScopeKey) ?? [];

    // 将同模式下属于某分区主表的 PARTITION OF 子分区收纳到父表节点下，避免几十上百张按月/按日分表刷屏
    const parentNameSet = new Set(
      rawBaseTables.filter((t) => t.is_partitioned).map((t) => t.name.toLowerCase()),
    );
    const childrenByParent = new Map<string, TableSummary[]>();
    const topLevelRawTables: TableSummary[] = [];
    for (const tbl of rawBaseTables) {
      const pName = (tbl.parent_table ?? '').trim();
      const pSchema = (tbl.parent_schema ?? '').trim();
      const sameSchema = !pSchema || !schemaName || pSchema.toLowerCase() === schemaName.toLowerCase();
      if (pName && sameSchema && parentNameSet.has(pName.toLowerCase())) {
        const key = pName.toLowerCase();
        const arr = childrenByParent.get(key) ?? [];
        arr.push(tbl);
        childrenByParent.set(key, arr);
      } else {
        topLevelRawTables.push(tbl);
      }
    }

    const matchesTable = (t: TableSummary) =>
      t.name.toLowerCase().includes(objQuery) || (t.comment ?? '').toLowerCase().includes(objQuery);

    const baseTables = objQuery
      ? topLevelRawTables.filter((t) => {
          if (matchesTable(t)) return true;
          const kids = childrenByParent.get(t.name.toLowerCase());
          return Boolean(kids && kids.some(matchesTable));
        })
      : topLevelRawTables;
    const views = objQuery
      ? rawViews.filter(
          (v) =>
            v.name.toLowerCase().includes(objQuery) ||
            (v.comment ?? '').toLowerCase().includes(objQuery),
        )
      : rawViews;
    const funcs = objQuery
      ? rawFuncs.filter(
          (r) =>
            r.name.toLowerCase().includes(objQuery) ||
            (r.comment ?? '').toLowerCase().includes(objQuery),
        )
      : rawFuncs;
    const triggers = objQuery
      ? rawTriggers.filter(
          (r) =>
            r.name.toLowerCase().includes(objQuery) ||
            (r.comment ?? '').toLowerCase().includes(objQuery),
        )
      : rawTriggers;
    const savedERs = objQuery
      ? rawSavedERs.filter(
          (er) =>
            er.name.toLowerCase().includes(objQuery) ||
            (er.description ?? '').toLowerCase().includes(objQuery),
        )
      : rawSavedERs;

    const catPrefix = `cat:${dbKey}:${schemaName}`;
    const tablesCatKey = `${catPrefix}:tables`;
    const viewsCatKey = `${catPrefix}:views`;
    const funcsCatKey = `${catPrefix}:funcs`;
    const triggersCatKey = `${catPrefix}:triggers`;
    const erCatKey = `${catPrefix}:er-diagrams`;

    // 推荐折叠策略：表文件夹默认展开；ER 图文件夹在已有保存图时默认展开，其余分类默认折叠
    const tablesOpen = objQuery ? baseTables.length > 0 : expanded[tablesCatKey] !== false;
    const viewsOpen = objQuery ? views.length > 0 : Boolean(expanded[viewsCatKey]);
    const funcsOpen = objQuery ? funcs.length > 0 : Boolean(expanded[funcsCatKey]);
    const triggersOpen = objQuery ? triggers.length > 0 : Boolean(expanded[triggersCatKey]);
    const erOpen = objQuery
      ? savedERs.length > 0
      : expanded[erCatKey] !== undefined
        ? Boolean(expanded[erCatKey])
        : rawSavedERs.length > 0;

    const toggleCategory = (key: string, currentOpen: boolean) => {
      setExpanded((prev) => ({ ...prev, [key]: !currentOpen }));
    };

    const tablesFolderMenu: TreeMenuItem[] = [
      { label: '新建表（可视化设计表）', onClick: () => openTableDesignerTab(conn, dbName, schemaName, '', 'create') },
      { label: '查看 ER 关系图', onClick: () => openERDiagramTab(conn, dbName, schemaName) },
      {
        label: '新建空白 ER 图（拖表组装）',
        onClick: () => openERDiagramTab(conn, dbName, schemaName, { startBlank: true }),
      },
      buildDictionaryMenuItem(conn, dbName, schemaName, true),
      {
        label: '.dbbak 逻辑备份...',
        divider: true,
        onClick: () => openTransferModal({ initialTab: 'backup', connId: conn.conn_id!, database: dbName, schema: schemaName }),
      },
      {
        label: '跨库在线传输...',
        onClick: () => openTransferModal({ initialTab: 'transfer', connId: conn.conn_id!, database: dbName, schema: schemaName }),
      },
      { label: '刷新表目录', divider: true, onClick: () => void refreshSchemaObjects(conn, dbName, schemaName) },
    ];

    return (
      <div className="pl-2.5 space-y-0.5">
        {/* 分类文件夹 1：表（默认自动展开） */}
        <div>
          <div
            data-testid={`tree-folder-tables-${dbName}`}
            onClick={() => {
              selectTreeNode(tablesCatKey, 'folder', conn.conn_id!, dbName, schemaName);
              toggleCategory(tablesCatKey, tablesOpen);
            }}
            onContextMenu={(e) => {
              selectTreeNode(tablesCatKey, 'folder', conn.conn_id!, dbName, schemaName);
              showTreeMenu(e, tablesFolderMenu, tablesCatKey);
            }}
            className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none text-[var(--text-secondary)] ${selectedRowClass(tablesCatKey)}`}
          >
            {tablesOpen ? (
              <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
            ) : (
              <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
            )}
            <Table className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
            <span className="text-xs font-medium text-[var(--text-primary)]">表</span>
            <span className="text-[10px] text-[var(--text-muted)] font-mono-code">({baseTables.length})</span>
            <div className={`ml-auto ${rowActionsClass(tablesCatKey)}`}>
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  openTableDesignerTab(conn, dbName, schemaName, '', 'create');
                }}
                className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                title="新建表"
              >
                <Plus className="w-3 h-3" />
              </button>
              {renderMoreButton(tablesCatKey, tablesFolderMenu, () =>
                selectTreeNode(tablesCatKey, 'folder', conn.conn_id!, dbName, schemaName),
              )}
            </div>
          </div>

          {tablesOpen && (
            <div className="pl-3 space-y-0.5 border-l border-[var(--border-subtle)]/60 ml-2.5">
              {baseTables.length === 0 ? (
                <div className="px-3 py-0.5 text-[11px] text-[var(--text-muted)]">无数据表</div>
              ) : (
                baseTables.map((tbl) => {
                  const tKey = `${dbKey}::${schemaName}::${tbl.name}`;
                  const tNodeKey = `tbl:${tKey}`;
                  const allPartChildren = childrenByParent.get(tbl.name.toLowerCase()) ?? [];
                  const matchedPartChildren = objQuery
                    ? allPartChildren.filter(matchesTable)
                    : allPartChildren;
                  const childHitBySearch = objQuery !== '' && matchedPartChildren.length > 0;
                  const isOpen = Boolean(expanded[tNodeKey]) || childHitBySearch;
                  const partFolderKey = `parts:${tKey}`;
                  const partsOpen = childHitBySearch || Boolean(expanded[partFolderKey]);
                  const ts = tableSchemas[tKey];
                  const tableMenuItems: TreeMenuItem[] = [
                    { label: '打开表数据', onClick: () => openTableDataTab(conn, dbName, schemaName, tbl.name) },
                    { label: '可视化设计表', onClick: () => openTableDesignerTab(conn, dbName, schemaName, tbl.name, 'alter') },
                    ...(tbl.is_partitioned
                      ? [
                          {
                            label: '新建子分区 (PARTITION OF)...',
                            onClick: () =>
                              openTableDesignerTab(conn, dbName, schemaName, '', 'create', {
                                initialTab: 'partition',
                                partitionPreset: {
                                  mode: 'child',
                                  parentSchema: schemaName,
                                  parentTable: tbl.name,
                                  strategy: tbl.partition_strategy,
                                },
                              }),
                          },
                          {
                            label: `管理子分区 (${allPartChildren.length})`,
                            onClick: () =>
                              openTableDesignerTab(conn, dbName, schemaName, tbl.name, 'alter', {
                                initialTab: 'partition',
                              }),
                          },
                        ]
                      : []),
                    {
                      label: '复制表名（带方言引号）',
                      divider: true,
                      onClick: () => void handleCopyQuotedObjectName(conn.driver, schemaName, tbl.name, false),
                    },
                    ...(schemaName
                      ? [
                          {
                            label: '复制全限定表名（含模式）',
                            onClick: () =>
                              void handleCopyQuotedObjectName(conn.driver, schemaName, tbl.name, true),
                          },
                        ]
                      : []),
                    {
                      label: '生成 SQL 模板',
                      divider: true,
                      children: [
                        { label: '生成 SELECT SQL', onClick: () => void handleQuickTableSQL(conn, dbName, schemaName, tbl.name, 'select') },
                        { label: '生成 INSERT SQL', onClick: () => void handleQuickTableSQL(conn, dbName, schemaName, tbl.name, 'insert') },
                        { label: '生成 UPDATE SQL', onClick: () => void handleQuickTableSQL(conn, dbName, schemaName, tbl.name, 'update') },
                        { label: '生成 CREATE TABLE DDL', divider: true, onClick: () => void handleQuickTableSQL(conn, dbName, schemaName, tbl.name, 'create') },
                      ],
                    },
                    { label: '查看原文源码', onClick: () => void handleViewSource(conn, dbName, 'table', schemaName, tbl.name) },
                    {
                      label: '导入导出与比对',
                      divider: true,
                      children: [
                        {
                          label: '后台流式导出 (Excel/CSV/JSON/SQL)...',
                          onClick: () =>
                            openTransferModal({
                              initialTab: 'export',
                              connId: conn.conn_id!,
                              database: dbName,
                              schema: schemaName,
                              table: tbl.name,
                            }),
                        },
                        {
                          label: '导入文件到此表...',
                          onClick: () =>
                            openTransferModal({
                              initialTab: 'import',
                              connId: conn.conn_id!,
                              database: dbName,
                              schema: schemaName,
                              table: tbl.name,
                            }),
                        },
                        {
                          label: '复制到新表 / 跨库迁移...',
                          onClick: () =>
                            openTransferModal({
                              initialTab: 'transfer',
                              connId: conn.conn_id!,
                              database: dbName,
                              schema: schemaName,
                              table: tbl.name,
                            }),
                        },
                        {
                          label: '单表结构 / 数据比对...',
                          divider: true,
                          onClick: () =>
                            openCompareTab({
                              mode: 'data',
                              connId: conn.conn_id!,
                              connName: conn.name,
                              driver: conn.driver,
                              database: dbName,
                              schema: schemaName,
                              tableName: tbl.name,
                            }),
                        },
                      ],
                    },
                    {
                      label: '重命名表...',
                      divider: true,
                      onClick: () =>
                        void openDbObjectOp(conn, dbName, {
                          action: 'rename_table',
                          kind: 'table',
                          schema: schemaName,
                          name: tbl.name,
                          title: `重命名表 ${tbl.name}`,
                          onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                        }),
                    },
                    {
                      label: '复制表结构...',
                      onClick: () =>
                        void openDbObjectOp(conn, dbName, {
                          action: 'duplicate_table_structure',
                          kind: 'table',
                          schema: schemaName,
                          name: tbl.name,
                          title: `复制表结构 ${tbl.name}`,
                          onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                        }),
                    },
                    {
                      label: '清空表数据 (TRUNCATE)',
                      danger: true,
                      divider: true,
                      onClick: () =>
                        void openDbObjectOp(conn, dbName, {
                          action: 'truncate_table',
                          kind: 'table',
                          schema: schemaName,
                          name: tbl.name,
                          title: `清空表 ${tbl.name}`,
                          danger: true,
                          onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                        }),
                    },
                    {
                      label: '删除表 (DROP TABLE)',
                      danger: true,
                      onClick: () =>
                        void openDbObjectOp(conn, dbName, {
                          action: 'drop_object',
                          kind: 'table',
                          schema: schemaName,
                          name: tbl.name,
                          title: `删除表 ${tbl.name}`,
                          danger: true,
                          onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                        }),
                    },
                  ];
                  const partFolderMenuItems: TreeMenuItem[] = [
                    {
                      label: '新建子分区 (PARTITION OF)...',
                      onClick: () =>
                        openTableDesignerTab(conn, dbName, schemaName, '', 'create', {
                          initialTab: 'partition',
                          partitionPreset: {
                            mode: 'child',
                            parentSchema: schemaName,
                            parentTable: tbl.name,
                            strategy: tbl.partition_strategy,
                          },
                        }),
                    },
                    {
                      label: '管理全部分区',
                      onClick: () =>
                        openTableDesignerTab(conn, dbName, schemaName, tbl.name, 'alter', {
                          initialTab: 'partition',
                        }),
                    },
                  ];
                  return (
                    <div key={`t-${tbl.name}`}>
                      <div
                        draggable
                        onDragStart={(e) => {
                          e.stopPropagation();
                          setTreeObjectDragData(
                            e.dataTransfer,
                            {
                              kind: 'table',
                              connId: conn.conn_id!,
                              driver: conn.driver,
                              database: dbName,
                              schema: schemaName,
                              name: tbl.name,
                            },
                            dialectSpecById.get(conn.driver),
                          );
                        }}
                        onClick={() => {
                          selectTreeNode(tNodeKey, 'table', conn.conn_id!, dbName, schemaName);
                          void handleToggleTable(conn, dbName, dbKey, schemaName, tbl.name);
                        }}
                        onDoubleClick={() => openTableDataTab(conn, dbName, schemaName, tbl.name)}
                        onContextMenu={(e) => {
                          selectTreeNode(tNodeKey, 'table', conn.conn_id!, dbName, schemaName);
                          showTreeMenu(e, tableMenuItems, tNodeKey);
                        }}
                        className={`group flex items-start gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none ${selectedRowClass(tNodeKey)}`}
                        title={tbl.comment ? `${tbl.name} — ${tbl.comment}（可拖拽至 SQL 编辑器或 ER 图画布 / 右键或点「···」运维 / 双击看数据）` : `${tbl.name}（可拖拽至 SQL 编辑器或 ER 图画布 / 右键或点「···」运维 / 双击查看数据）`}
                      >
                        <span className="mt-0.5 shrink-0 inline-flex items-center gap-1">
                          {loadingKeys[tNodeKey] ? (
                            <Loader2 className="w-3 h-3 animate-spin text-[var(--text-muted)] shrink-0" />
                          ) : isOpen ? (
                            <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                          ) : (
                            <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                          )}
                          {tbl.is_partitioned ? (
                            <Layers className="w-3.5 h-3.5 text-violet-400 shrink-0" />
                          ) : (
                            <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                          )}
                        </span>
                        <div className="min-w-0 flex-1 flex flex-col overflow-hidden">
                          <div className="flex items-center gap-1 min-w-0">
                            <span className="truncate text-xs text-[var(--text-primary)] leading-snug">{tbl.name}</span>
                            {tbl.is_partitioned && (
                              <span
                                className="px-1 py-0 rounded bg-violet-500/15 text-violet-400 border border-violet-500/30 font-mono-code text-[9.5px] shrink-0"
                                title={`分区主表 (${tbl.partition_strategy || 'PARTITION'}) · 共 ${allPartChildren.length} 个子分区`}
                              >
                                {tbl.partition_strategy || 'PART'}
                                {allPartChildren.length > 0 ? `·${allPartChildren.length}` : ''}
                              </span>
                            )}
                          </div>
                          {showTreeComments && tbl.comment && (
                            <span className="truncate text-[10px] leading-tight text-[var(--text-muted)] mt-0.5">
                              {tbl.comment}
                            </span>
                          )}
                        </div>
                        <div className={rowActionsClass(tNodeKey, 'mt-0.5')}>
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              openTableDesignerTab(conn, dbName, schemaName, tbl.name, 'alter');
                            }}
                            className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                            title="可视化设计表"
                          >
                            <TableProperties className="w-3 h-3" />
                          </button>
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              openTableDataTab(conn, dbName, schemaName, tbl.name);
                            }}
                            className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                            title="打开表数据"
                          >
                            <Eye className="w-3 h-3" />
                          </button>
                          {renderMoreButton(tNodeKey, tableMenuItems, () =>
                            selectTreeNode(tNodeKey, 'table', conn.conn_id!, dbName, schemaName),
                          )}
                        </div>
                      </div>

                      {isOpen && (ts || allPartChildren.length > 0) && (
                        <div className="pl-5 py-0.5 space-y-0.5 border-l border-[var(--border-subtle)] ml-2.5 text-[11px] text-[var(--text-secondary)]">
                          {/* 分区主表下属子分区收纳文件夹 */}
                          {allPartChildren.length > 0 && (
                            <div>
                              <div
                                onClick={(e) => {
                                  e.stopPropagation();
                                  toggleCategory(partFolderKey, partsOpen);
                                }}
                                onContextMenu={(e) => showTreeMenu(e, partFolderMenuItems, partFolderKey)}
                                className="group flex items-center gap-1.5 py-0.5 px-1 rounded cursor-pointer hover:bg-[var(--bg-hover)] text-violet-300"
                              >
                                {partsOpen ? (
                                  <ChevronDown className="w-3 h-3 shrink-0" />
                                ) : (
                                  <ChevronRight className="w-3 h-3 shrink-0" />
                                )}
                                <GitBranch className="w-3 h-3 shrink-0" />
                                <span className="font-medium">子分区</span>
                                <span className="text-[10px] text-[var(--text-muted)] font-mono-code">
                                  ({matchedPartChildren.length})
                                </span>
                                <div className={`ml-auto ${rowActionsClass(partFolderKey)}`}>
                                  <button
                                    type="button"
                                    onClick={(e) => {
                                      e.stopPropagation();
                                      openTableDesignerTab(conn, dbName, schemaName, '', 'create', {
                                        initialTab: 'partition',
                                        partitionPreset: {
                                          mode: 'child',
                                          parentSchema: schemaName,
                                          parentTable: tbl.name,
                                          strategy: tbl.partition_strategy,
                                        },
                                      });
                                    }}
                                    className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-violet-300 cursor-pointer"
                                    title="新建子分区"
                                  >
                                    <Plus className="w-3 h-3" />
                                  </button>
                                  {renderMoreButton(partFolderKey, partFolderMenuItems)}
                                </div>
                              </div>
                              {partsOpen && (
                                <div className="pl-3.5 py-0.5 space-y-0.5 border-l border-violet-500/30 ml-2">
                                  {matchedPartChildren.map((childTbl) => {
                                    const childKey = `tbl:${dbKey}::${schemaName}::${childTbl.name}`;
                                    const childMenuItems: TreeMenuItem[] = [
                                      { label: '打开子分区数据', onClick: () => openTableDataTab(conn, dbName, schemaName, childTbl.name) },
                                      { label: '设计子分区表', onClick: () => openTableDesignerTab(conn, dbName, schemaName, childTbl.name, 'alter') },
                                      { label: '管理父表全部分区', onClick: () => openTableDesignerTab(conn, dbName, schemaName, tbl.name, 'alter', { initialTab: 'partition' }) },
                                      { label: '复制表名（带方言引号）', divider: true, onClick: () => void handleCopyQuotedObjectName(conn.driver, schemaName, childTbl.name, false) },
                                      { label: '生成 SELECT SQL', onClick: () => void handleQuickTableSQL(conn, dbName, schemaName, childTbl.name, 'select') },
                                      { label: '生成 CREATE TABLE DDL', onClick: () => void handleQuickTableSQL(conn, dbName, schemaName, childTbl.name, 'create') },
                                      {
                                        label: '删除子分区 (DROP TABLE)',
                                        divider: true,
                                        danger: true,
                                        onClick: () =>
                                          void openDbObjectOp(conn, dbName, {
                                            action: 'drop_object',
                                            kind: 'table',
                                            schema: schemaName,
                                            name: childTbl.name,
                                            title: `删除子分区 ${childTbl.name}`,
                                            danger: true,
                                            onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                                          }),
                                      },
                                    ];
                                    return (
                                      <div
                                        key={`part-${childTbl.name}`}
                                        draggable
                                        onDragStart={(e) => {
                                          e.stopPropagation();
                                          setTreeObjectDragData(
                                            e.dataTransfer,
                                            {
                                              kind: 'table',
                                              connId: conn.conn_id!,
                                              driver: conn.driver,
                                              database: dbName,
                                              schema: schemaName,
                                              name: childTbl.name,
                                            },
                                            dialectSpecById.get(conn.driver),
                                          );
                                        }}
                                        onClick={(e) => {
                                          e.stopPropagation();
                                          selectTreeNode(childKey, 'table', conn.conn_id!, dbName, schemaName);
                                        }}
                                        onDoubleClick={(e) => {
                                          e.stopPropagation();
                                          openTableDataTab(conn, dbName, schemaName, childTbl.name);
                                        }}
                                        onContextMenu={(e) => {
                                          selectTreeNode(childKey, 'table', conn.conn_id!, dbName, schemaName);
                                          showTreeMenu(e, childMenuItems, childKey);
                                        }}
                                        className={`group flex items-start gap-1.5 py-0.5 px-1 rounded cursor-pointer ${selectedRowClass(childKey)}`}
                                        title={`子分区 ${childTbl.name}${childTbl.comment ? ` — ${childTbl.comment}` : ''}${childTbl.tablespace ? ` · 表空间 ${childTbl.tablespace}` : ''}（双击查看数据 / 可拖拽）`}
                                      >
                                        <Table2 className="w-3 h-3 mt-0.5 text-violet-400/80 shrink-0" />
                                        <div className="min-w-0 flex-1 flex flex-col overflow-hidden">
                                          <div className="flex items-center gap-1 min-w-0">
                                            <span className="truncate text-[11px] text-[var(--text-primary)]">{childTbl.name}</span>
                                            {childTbl.tablespace && (
                                              <span className="ml-auto text-[9.5px] font-mono-code text-[var(--text-muted)] shrink-0">
                                                {childTbl.tablespace}
                                              </span>
                                            )}
                                          </div>
                                          {showTreeComments && childTbl.comment && (
                                            <span className="truncate text-[10px] leading-tight text-[var(--text-muted)]">
                                              {childTbl.comment}
                                            </span>
                                          )}
                                        </div>
                                        <div className={rowActionsClass(childKey)}>
                                          {renderMoreButton(childKey, childMenuItems, () =>
                                            selectTreeNode(childKey, 'table', conn.conn_id!, dbName, schemaName),
                                          )}
                                        </div>
                                      </div>
                                    );
                                  })}
                                </div>
                              )}
                            </div>
                          )}
                          {ts?.columns.map((col) => {
                            const colNodeKey = `col:${tKey}:${col.name}`;
                            return (
                              <div
                                key={col.name}
                                draggable
                                onDragStart={(e) => {
                                  e.stopPropagation();
                                  setTreeObjectDragData(
                                    e.dataTransfer,
                                    {
                                      kind: 'column',
                                      connId: conn.conn_id!,
                                      driver: conn.driver,
                                      database: dbName,
                                      schema: schemaName,
                                      table: tbl.name,
                                      name: col.name,
                                    },
                                    dialectSpecById.get(conn.driver),
                                  );
                                }}
                                onClick={() => selectTreeNode(colNodeKey, 'column', conn.conn_id!, dbName, schemaName)}
                                className={`flex items-start gap-1.5 py-0.5 px-1 rounded cursor-grab active:cursor-grabbing ${selectedRowClass(colNodeKey)}`}
                                title={col.comment ? `${col.name} (${col.data_type}) — ${col.comment}（可拖拽至 SQL 编辑器）` : `${col.name} (${col.data_type})（可拖拽至 SQL 编辑器）`}
                              >
                                {col.is_primary_key ? (
                                  <KeyRound className="w-3 h-3 mt-0.5 text-[var(--accent-warning)] shrink-0" />
                                ) : (
                                  <Columns3 className="w-3 h-3 mt-0.5 text-[var(--text-muted)] shrink-0" />
                                )}
                                <div className="min-w-0 flex-1 flex flex-col overflow-hidden">
                                  <div className="flex items-center gap-1.5 min-w-0">
                                    <span className="text-[var(--text-primary)] truncate flex-1 min-w-0">{col.name}</span>
                                    <span
                                      className="text-[10px] text-[var(--text-muted)] font-mono-code truncate max-w-[46%] shrink-0 text-right"
                                      title={col.data_type}
                                    >
                                      {formatCompactDataType(col.data_type)}
                                    </span>
                                  </div>
                                  {showTreeComments && col.comment && (
                                    <span className="text-[10px] leading-tight text-[var(--text-muted)] truncate">
                                      {col.comment}
                                    </span>
                                  )}
                                </div>
                              </div>
                            );
                          })}
                          {ts?.indexes.map((idx) => (
                            <div key={`idx-${idx.name}`} className="flex items-center gap-1.5 py-0.5 px-1 text-[var(--text-muted)]">
                              <Zap className="w-3 h-3 text-sky-400 shrink-0" />
                              <span className="truncate">
                                {idx.unique ? 'UNIQUE ' : 'IDX '}
                                {idx.name} ({idx.columns.join(', ')})
                              </span>
                            </div>
                          ))}
                          {ts?.foreign_keys.map((fk) => (
                            <div key={`fk-${fk.name}`} className="flex items-center gap-1.5 py-0.5 px-1 text-[var(--text-muted)]">
                              <Link2 className="w-3 h-3 text-purple-400 shrink-0" />
                              <span className="truncate">
                                FK {fk.columns.join(',')} → {fk.ref_table}({fk.ref_columns.join(',')})
                              </span>
                            </div>
                          ))}
                          {ts?.triggers.map((tr) => (
                            <div key={`tr-${tr.name}`} className="flex items-center gap-1.5 py-0.5 px-1 text-[var(--text-muted)]">
                              <Code2 className="w-3 h-3 text-amber-400 shrink-0" />
                              <span className="truncate">TRIGGER {tr.name}</span>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  );
                })
              )}
            </div>
          )}
        </div>

        {/* 分类文件夹 2：视图与物化视图（默认折叠） */}
        {(() => {
          const viewsFolderMenu: TreeMenuItem[] = [
            { label: '刷新视图目录', onClick: () => void refreshSchemaObjects(conn, dbName, schemaName) },
          ];
          return (
            <div>
              <div
                data-testid={`tree-folder-views-${dbName}`}
                onClick={() => {
                  selectTreeNode(viewsCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  toggleCategory(viewsCatKey, viewsOpen);
                }}
                onContextMenu={(e) => {
                  selectTreeNode(viewsCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  showTreeMenu(e, viewsFolderMenu, viewsCatKey);
                }}
                className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none text-[var(--text-secondary)] ${selectedRowClass(viewsCatKey)}`}
              >
                {viewsOpen ? (
                  <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                ) : (
                  <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                )}
                <ScanEye className="w-3.5 h-3.5 text-emerald-400 shrink-0" />
                <span className="text-xs font-medium text-[var(--text-primary)]">视图</span>
                <span className="text-[10px] text-[var(--text-muted)] font-mono-code">({views.length})</span>
                <div className={`ml-auto ${rowActionsClass(viewsCatKey)}`}>
                  {renderMoreButton(viewsCatKey, viewsFolderMenu, () =>
                    selectTreeNode(viewsCatKey, 'folder', conn.conn_id!, dbName, schemaName),
                  )}
                </div>
              </div>

              {viewsOpen && (
                <div className="pl-3 space-y-0.5 border-l border-[var(--border-subtle)]/60 ml-2.5">
                  {views.length === 0 ? (
                    <div className="px-3 py-0.5 text-[11px] text-[var(--text-muted)]">无视图</div>
                  ) : (
                    views.map((v) => {
                      const objKind = v.kind === 'mview' ? 'mview' : 'view';
                      const vNodeKey = `view:${dbKey}:${schemaName}:${v.name}`;
                      const viewMenuItems: TreeMenuItem[] = [
                        { label: '打开视图数据', onClick: () => openTableDataTab(conn, dbName, schemaName, v.name) },
                        { label: '查看视图源码', onClick: () => void handleViewSource(conn, dbName, objKind, schemaName, v.name) },
                        {
                          label: '复制视图名（带方言引号）',
                          divider: true,
                          onClick: () =>
                            void handleCopyQuotedObjectName(conn.driver, schemaName, v.name, Boolean(schemaName)),
                        },
                        {
                          label: '删除视图 (DROP)',
                          danger: true,
                          divider: true,
                          onClick: () =>
                            void openDbObjectOp(conn, dbName, {
                              action: 'drop_object',
                              kind: objKind,
                              schema: schemaName,
                              name: v.name,
                              title: `删除视图 ${v.name}`,
                              danger: true,
                              onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                            }),
                        },
                      ];
                      return (
                        <div
                          key={`v-${v.name}`}
                          draggable
                          onDragStart={(e) => {
                            e.stopPropagation();
                            setTreeObjectDragData(
                              e.dataTransfer,
                              {
                                kind: objKind,
                                connId: conn.conn_id!,
                                driver: conn.driver,
                                database: dbName,
                                schema: schemaName,
                                name: v.name,
                              },
                              dialectSpecById.get(conn.driver),
                            );
                          }}
                          onClick={() => selectTreeNode(vNodeKey, 'view', conn.conn_id!, dbName, schemaName)}
                          onDoubleClick={() => openTableDataTab(conn, dbName, schemaName, v.name)}
                          onContextMenu={(e) => {
                            selectTreeNode(vNodeKey, 'view', conn.conn_id!, dbName, schemaName);
                            showTreeMenu(e, viewMenuItems, vNodeKey);
                          }}
                          className={`group flex items-start gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none ${selectedRowClass(vNodeKey)}`}
                          title={v.comment ? `${v.name} — ${v.comment}（可拖拽至 SQL 编辑器 / 双击看数据）` : `${v.name}（可拖拽至 SQL 编辑器 / 双击看数据）`}
                        >
                          <Eye className="w-3.5 h-3.5 mt-0.5 text-emerald-400 shrink-0" />
                          <div className="min-w-0 flex-1 flex flex-col overflow-hidden">
                            <div className="flex items-center gap-1 min-w-0">
                              <span className="truncate text-xs text-[var(--text-primary)] leading-snug">{v.name}</span>
                              {v.kind === 'mview' && (
                                <span className="text-[9px] px-1 rounded bg-emerald-500/15 text-emerald-400 shrink-0">MV</span>
                              )}
                            </div>
                            {showTreeComments && v.comment && (
                              <span className="truncate text-[10px] leading-tight text-[var(--text-muted)] mt-0.5">
                                {v.comment}
                              </span>
                            )}
                          </div>
                          <div className={rowActionsClass(vNodeKey, 'mt-0.5')}>
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                void handleViewSource(conn, dbName, objKind, schemaName, v.name);
                              }}
                              className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                              title="查看视图源码"
                            >
                              <Code2 className="w-3 h-3" />
                            </button>
                            {renderMoreButton(vNodeKey, viewMenuItems, () =>
                              selectTreeNode(vNodeKey, 'view', conn.conn_id!, dbName, schemaName),
                            )}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          );
        })()}

        {/* 分类文件夹 3：函数与存储过程（默认折叠） */}
        {(() => {
          const funcsFolderMenu: TreeMenuItem[] = [
            {
              label: '新建函数 (FUNCTION)',
              onClick: () =>
                openRoutineEditorTab(conn, dbName, schemaName, {
                  mode: 'create',
                  kind: 'function',
                }),
            },
            {
              label: '新建存储过程 (PROCEDURE)',
              onClick: () =>
                openRoutineEditorTab(conn, dbName, schemaName, {
                  mode: 'create',
                  kind: 'procedure',
                }),
            },
            {
              label: '刷新函数 / 过程目录',
              divider: true,
              onClick: () => void refreshSchemaObjects(conn, dbName, schemaName),
            },
          ];
          return (
            <div>
              <div
                data-testid={`tree-folder-routines-${dbName}`}
                onClick={() => {
                  selectTreeNode(funcsCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  toggleCategory(funcsCatKey, funcsOpen);
                }}
                onContextMenu={(e) => {
                  selectTreeNode(funcsCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  showTreeMenu(e, funcsFolderMenu, funcsCatKey);
                }}
                className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none text-[var(--text-secondary)] ${selectedRowClass(funcsCatKey)}`}
                title="点击展开；右键或点「···」可新建存储过程或函数"
              >
                {funcsOpen ? (
                  <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                ) : (
                  <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                )}
                <SquareFunction className="w-3.5 h-3.5 text-orange-400 shrink-0" />
                <span className="text-xs font-medium text-[var(--text-primary)] flex-1">函数 / 过程</span>
                <span className="text-[10px] text-[var(--text-muted)] font-mono-code">({funcs.length})</span>
                <div className={rowActionsClass(funcsCatKey)}>
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      openRoutineEditorTab(conn, dbName, schemaName, {
                        mode: 'create',
                        kind: 'function',
                      });
                    }}
                    className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-orange-400 cursor-pointer"
                    title="新建函数/存储过程"
                  >
                    <Plus className="w-3 h-3" />
                  </button>
                  {renderMoreButton(funcsCatKey, funcsFolderMenu, () =>
                    selectTreeNode(funcsCatKey, 'folder', conn.conn_id!, dbName, schemaName),
                  )}
                </div>
              </div>

              {funcsOpen && (
                <div className="pl-3 space-y-0.5 border-l border-[var(--border-subtle)]/60 ml-2.5">
                  {funcs.length === 0 ? (
                    <div className="px-3 py-0.5 text-[11px] text-[var(--text-muted)]">无函数或存储过程</div>
                  ) : (
                    funcs.map((rt) => {
                      const rtNodeKey = `rt:${dbKey}:${schemaName}:${rt.kind}:${rt.name}:${rt.oid ?? ''}`;
                      const rtMenuItems: TreeMenuItem[] = [
                        {
                          label: '编辑 / 调试 (Routine Studio)',
                          onClick: () =>
                            openRoutineEditorTab(conn, dbName, schemaName, {
                              mode: 'edit',
                              kind: rt.kind,
                              name: rt.name,
                              oid: rt.oid,
                              initialPanel: 'params',
                            }),
                        },
                        {
                          label: '断点调试 (Debug)',
                          onClick: () =>
                            openRoutineEditorTab(conn, dbName, schemaName, {
                              mode: 'edit',
                              kind: rt.kind,
                              name: rt.name,
                              oid: rt.oid,
                              initialPanel: 'debug',
                            }),
                        },
                        { label: '查看只读源码', onClick: () => void handleViewSource(conn, dbName, rt.kind, schemaName, rt.name) },
                        {
                          label: `删除 ${rt.kind.toUpperCase()}`,
                          danger: true,
                          divider: true,
                          onClick: () =>
                            void openDbObjectOp(conn, dbName, {
                              action: 'drop_object',
                              kind: rt.kind,
                              schema: schemaName,
                              name: rt.name,
                              title: `删除 ${rt.kind} ${rt.name}`,
                              danger: true,
                              onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                            }),
                        },
                      ];
                      return (
                        <div
                          key={`r-${rt.kind}-${rt.name}-${rt.oid ?? rt.signature ?? ''}`}
                          draggable
                          onDragStart={(e) => {
                            e.stopPropagation();
                            setTreeObjectDragData(
                              e.dataTransfer,
                              {
                                kind: rt.kind === 'procedure' ? 'procedure' : 'function',
                                connId: conn.conn_id!,
                                driver: conn.driver,
                                database: dbName,
                                schema: schemaName,
                                name: rt.name,
                              },
                              dialectSpecById.get(conn.driver),
                            );
                          }}
                          onClick={() => selectTreeNode(rtNodeKey, 'routine', conn.conn_id!, dbName, schemaName)}
                          onDoubleClick={() =>
                            openRoutineEditorTab(conn, dbName, schemaName, {
                              mode: 'edit',
                              kind: rt.kind,
                              name: rt.name,
                              oid: rt.oid,
                            })
                          }
                          onContextMenu={(e) => {
                            selectTreeNode(rtNodeKey, 'routine', conn.conn_id!, dbName, schemaName);
                            showTreeMenu(e, rtMenuItems, rtNodeKey);
                          }}
                          className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none ${selectedRowClass(rtNodeKey)}`}
                          title={rt.signature ? `${rt.signature} — 可拖拽至 SQL 编辑器 / 双击打开程序体编辑与调试工作台` : '可拖拽至 SQL 编辑器 / 双击打开程序体编辑与调试工作台'}
                        >
                          <Code2 className="w-3.5 h-3.5 text-orange-400 shrink-0" />
                          <span className="truncate flex-1 text-xs">{rt.name}</span>
                          {rt.status === 'INVALID' && (
                            <span className="px-1 rounded text-[9px] bg-red-500/20 text-red-400 font-semibold">
                              ERR
                            </span>
                          )}
                          <span className="text-[10px] text-[var(--text-muted)] uppercase group-hover:hidden">{rt.kind.slice(0, 4)}</span>
                          <div className={rowActionsClass(rtNodeKey)}>
                            {renderMoreButton(rtNodeKey, rtMenuItems, () =>
                              selectTreeNode(rtNodeKey, 'routine', conn.conn_id!, dbName, schemaName),
                            )}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          );
        })()}

        {/* 分类文件夹 4：触发器（默认折叠） */}
        {(() => {
          const triggersFolderMenu: TreeMenuItem[] = [
            {
              label: '新建触发器 (TRIGGER)',
              onClick: () =>
                openRoutineEditorTab(conn, dbName, schemaName, {
                  mode: 'create',
                  kind: 'trigger',
                }),
            },
            {
              label: '刷新触发器目录',
              divider: true,
              onClick: () => void refreshSchemaObjects(conn, dbName, schemaName),
            },
          ];
          return (
            <div>
              <div
                data-testid={`tree-folder-triggers-${dbName}`}
                onClick={() => {
                  selectTreeNode(triggersCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  toggleCategory(triggersCatKey, triggersOpen);
                }}
                onContextMenu={(e) => {
                  selectTreeNode(triggersCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  showTreeMenu(e, triggersFolderMenu, triggersCatKey);
                }}
                className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none text-[var(--text-secondary)] ${selectedRowClass(triggersCatKey)}`}
                title="点击展开；右键或点「···」可新建触发器"
              >
                {triggersOpen ? (
                  <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                ) : (
                  <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                )}
                <Workflow className="w-3.5 h-3.5 text-purple-400 shrink-0" />
                <span className="text-xs font-medium text-[var(--text-primary)]">触发器</span>
                <span className="text-[10px] text-[var(--text-muted)] font-mono-code">({triggers.length})</span>
                <div className={`ml-auto ${rowActionsClass(triggersCatKey)}`}>
                  {renderMoreButton(triggersCatKey, triggersFolderMenu, () =>
                    selectTreeNode(triggersCatKey, 'folder', conn.conn_id!, dbName, schemaName),
                  )}
                </div>
              </div>

              {triggersOpen && (
                <div className="pl-3 space-y-0.5 border-l border-[var(--border-subtle)]/60 ml-2.5">
                  {triggers.length === 0 ? (
                    <div className="px-3 py-0.5 text-[11px] text-[var(--text-muted)]">无触发器</div>
                  ) : (
                    triggers.map((rt) => {
                      const trNodeKey = `tr:${dbKey}:${schemaName}:${rt.name}`;
                      const trMenuItems: TreeMenuItem[] = [
                        {
                          label: '编辑触发器 (Routine Studio)',
                          onClick: () =>
                            openRoutineEditorTab(conn, dbName, schemaName, {
                              mode: 'edit',
                              kind: rt.kind,
                              name: rt.name,
                              oid: rt.oid,
                            }),
                        },
                        { label: '查看触发器源码', onClick: () => void handleViewSource(conn, dbName, rt.kind, schemaName, rt.name) },
                        {
                          label: '删除触发器 (DROP TRIGGER)',
                          danger: true,
                          divider: true,
                          onClick: () =>
                            void openDbObjectOp(conn, dbName, {
                              action: 'drop_object',
                              kind: rt.kind,
                              schema: schemaName,
                              name: rt.name,
                              title: `删除触发器 ${rt.name}`,
                              danger: true,
                              onSuccess: () => void refreshSchemaObjects(conn, dbName, schemaName),
                            }),
                        },
                      ];
                      return (
                        <div
                          key={`tr-${rt.name}`}
                          draggable
                          onDragStart={(e) => {
                            e.stopPropagation();
                            setTreeObjectDragData(
                              e.dataTransfer,
                              {
                                kind: 'trigger',
                                connId: conn.conn_id!,
                                driver: conn.driver,
                                database: dbName,
                                schema: schemaName,
                                name: rt.name,
                              },
                              dialectSpecById.get(conn.driver),
                            );
                          }}
                          onClick={() => selectTreeNode(trNodeKey, 'trigger', conn.conn_id!, dbName, schemaName)}
                          onDoubleClick={() =>
                            openRoutineEditorTab(conn, dbName, schemaName, {
                              mode: 'edit',
                              kind: rt.kind,
                              name: rt.name,
                              oid: rt.oid,
                            })
                          }
                          onContextMenu={(e) => {
                            selectTreeNode(trNodeKey, 'trigger', conn.conn_id!, dbName, schemaName);
                            showTreeMenu(e, trMenuItems, trNodeKey);
                          }}
                          className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none ${selectedRowClass(trNodeKey)}`}
                          title="可拖拽至 SQL 编辑器 / 双击查看触发器源码，右键或点「···」可删除"
                        >
                          <Zap className="w-3.5 h-3.5 text-purple-400 shrink-0" />
                          <span className="truncate flex-1 text-xs">{rt.name}</span>
                          <div className={rowActionsClass(trNodeKey)}>
                            {renderMoreButton(trNodeKey, trMenuItems, () =>
                              selectTreeNode(trNodeKey, 'trigger', conn.conn_id!, dbName, schemaName),
                            )}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          );
        })()}

        {/* 分类文件夹 5：已保存的 ER 关系图（与表/视图/函数/触发器同级） */}
        {(() => {
          const erFolderMenu: TreeMenuItem[] = [
            { label: '新建 ER 关系图', onClick: () => openERDiagramTab(conn, dbName, schemaName) },
            {
              label: '新建空白 ER 图（拖表组装）',
              onClick: () => openERDiagramTab(conn, dbName, schemaName, { startBlank: true }),
            },
          ];
          return (
            <div>
              <div
                data-testid={`tree-folder-er-${dbName}`}
                onClick={() => {
                  selectTreeNode(erCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  toggleCategory(erCatKey, erOpen);
                }}
                onContextMenu={(e) => {
                  selectTreeNode(erCatKey, 'folder', conn.conn_id!, dbName, schemaName);
                  showTreeMenu(e, erFolderMenu, erCatKey);
                }}
                className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none text-[var(--text-secondary)] ${selectedRowClass(erCatKey)}`}
                title="已保存的 ER 关系图（点击 + / ··· 或右键可新建）"
              >
                {erOpen ? (
                  <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                ) : (
                  <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                )}
                <Waypoints className="w-3.5 h-3.5 text-sky-400 shrink-0" />
                <span className="text-xs font-medium text-[var(--text-primary)]">ER 图</span>
                <span className="text-[10px] text-[var(--text-muted)] font-mono-code">({savedERs.length})</span>
                <div className={`ml-auto ${rowActionsClass(erCatKey)}`}>
                  <button
                    type="button"
                    onClick={(e) => {
                      e.stopPropagation();
                      openERDiagramTab(conn, dbName, schemaName);
                    }}
                    className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-sky-400 cursor-pointer"
                    title="新建 ER 关系图"
                  >
                    <Plus className="w-3 h-3" />
                  </button>
                  {renderMoreButton(erCatKey, erFolderMenu, () =>
                    selectTreeNode(erCatKey, 'folder', conn.conn_id!, dbName, schemaName),
                  )}
                </div>
              </div>

              {erOpen && (
                <div className="pl-3 space-y-0.5 border-l border-[var(--border-subtle)]/60 ml-2.5">
                  {savedERs.length === 0 ? (
                    <div className="px-3 py-0.5 text-[11px] text-[var(--text-muted)]">暂无已保存 ER 图</div>
                  ) : (
                    savedERs.map((er) => {
                      const erNodeKey = `er:${er.id}`;
                      const erMenuItems: TreeMenuItem[] = [
                        { label: '打开 ER 关系图', onClick: () => openSavedERDiagramTab(er) },
                        buildSavedERExportMenuItem(er),
                        {
                          label: '重命名 ER 图...',
                          divider: true,
                          onClick: () => setRenamingER({ id: er.id, name: er.name, saving: false }),
                        },
                        {
                          label: '删除 ER 图',
                          danger: true,
                          onClick: () => void handleDeleteSavedER(er),
                        },
                      ];
                      return (
                        <div
                          key={er.id}
                          onClick={() => selectTreeNode(erNodeKey, 'er-diagram', conn.conn_id!, dbName, schemaName)}
                          onDoubleClick={() => openSavedERDiagramTab(er)}
                          onContextMenu={(e) => {
                            selectTreeNode(erNodeKey, 'er-diagram', conn.conn_id!, dbName, schemaName);
                            showTreeMenu(e, erMenuItems, erNodeKey);
                          }}
                          className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer select-none ${selectedRowClass(erNodeKey)}`}
                          title={`${er.name}${er.description ? ` — ${er.description}` : ''}（${er.node_count} 张表 · ${er.edge_count} 条连线，双击打开 / 点「···」可直接导出数据字典）`}
                        >
                          <Network className="w-3.5 h-3.5 text-sky-400 shrink-0" />
                          <span className="truncate flex-1 text-xs">{er.name}</span>
                          <span className={`text-[10px] text-[var(--text-muted)] font-mono-code shrink-0 ${isMenuOpenFor(erNodeKey) ? 'hidden' : 'group-hover:hidden'}`}>
                            {er.node_count}表
                          </span>
                          <div className={rowActionsClass(erNodeKey)}>
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                openSavedERDiagramTab(er);
                              }}
                              className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                              title="打开 ER 图"
                            >
                              <Eye className="w-3 h-3" />
                            </button>
                            {renderMoreButton(erNodeKey, erMenuItems, () =>
                              selectTreeNode(erNodeKey, 'er-diagram', conn.conn_id!, dbName, schemaName),
                            )}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          );
        })()}
      </div>
    );
  };

  return (
    <aside className="h-full flex flex-col bg-[var(--bg-surface)] border-r border-[var(--border-subtle)] select-none">
      {/* 导航栏头：数据库对象 + 新建查询 + 新建连接 + 过滤 */}
      <div className="p-2 border-b border-[var(--border-subtle)] space-y-2">
        <div className="flex items-center justify-between gap-1">
          <span className="text-xs font-semibold text-[var(--text-secondary)] uppercase tracking-wider truncate">
            数据库对象
          </span>
          <div className="flex items-center gap-1 shrink-0">
            <button
              type="button"
              onClick={() => openQuickNewQuery(connsQuery.data ?? [])}
              className="inline-flex items-center gap-1 px-1.5 py-1 text-[11px] font-medium rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
              title={quickQueryTooltip}
            >
              <FilePlus2 className="w-3 h-3 text-[var(--accent-primary)]" /> 新建查询
            </button>
            <button
              type="button"
              onClick={() => openConnectionDialog(null)}
              className="inline-flex items-center gap-1 px-1.5 py-1 text-[11px] font-medium rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white cursor-pointer"
              title="新建数据库连接"
            >
              <Plus className="w-3 h-3" /> 新建连接
            </button>
          </div>
        </div>
        <div className="flex items-center gap-1">
          <div className="relative flex-1 min-w-0">
            <Search className="w-3.5 h-3.5 absolute left-2 top-1.5 text-[var(--text-muted)]" />
            <input
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder="过滤连接 / 表名 / 注释 / 对象..."
              className="w-full pl-7 pr-2 py-1 text-xs rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] focus:border-[var(--accent-primary)] focus:outline-none"
            />
          </div>
          <button
            type="button"
            onClick={toggleTreeComments}
            className={`p-1 rounded border cursor-pointer shrink-0 ${
              showTreeComments
                ? 'border-[var(--accent-primary)]/50 bg-[var(--accent-primary)]/15 text-[var(--accent-primary)]'
                : 'border-[var(--border-subtle)] text-[var(--text-muted)] hover:bg-[var(--bg-hover)]'
            }`}
            title={showTreeComments ? '隐藏表与字段注释' : '显示表与字段注释'}
            aria-label="切换对象树注释显示"
          >
            <MessageSquareText className="w-3.5 h-3.5" />
          </button>
        </div>
      </div>

      {/* 对象树主体 */}
      <div className="flex-1 overflow-y-auto p-1.5 space-y-2">
        {connsQuery.isLoading && (
          <div className="flex items-center justify-center py-8 text-xs text-[var(--text-muted)] gap-2">
            <Loader2 className="w-4 h-4 animate-spin" /> 加载连接列表...
          </div>
        )}

        {!connsQuery.isLoading && connections.length === 0 && (
          <div className="text-center py-10 px-3 space-y-2">
            <Database className="w-8 h-8 mx-auto text-[var(--text-muted)] opacity-60" />
            <div className="text-xs text-[var(--text-secondary)]">尚未配置数据库连接</div>
            <button
              type="button"
              onClick={() => openConnectionDialog(null)}
              className="inline-flex items-center gap-1 px-3 py-1.5 text-xs rounded-md border border-[var(--border-strong)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5" /> 添加第一个连接
            </button>
          </div>
        )}

        {groupedConnections.map(([groupName, list]) => (
          <div key={groupName} className="space-y-0.5">
            {groupedConnections.length > 1 && (
              <div className="px-1.5 py-0.5 text-[10px] font-semibold text-[var(--text-muted)] uppercase tracking-wide">
                {groupName}
              </div>
            )}

            {list.map((conn) => {
              const connId = conn.conn_id!;
              const nodeKey = `conn:${connId}`;
              const isOpen = Boolean(expanded[nodeKey]);
              const isConnected =
                Boolean(connMaintSessions[connId]) ||
                Object.values(openedDatabases).some((d) => d.connId === connId);
              const dbs = dbsByConn[connId] ?? [];

              const connMenuItems: TreeMenuItem[] = [
                {
                  label: '新建查询',
                  onClick: () => {
                    const openedForConn = Object.values(openedDatabases).find((d) => d.connId === connId);
                    openNewQueryTab(conn, openedForConn?.database || conn.database || '');
                  },
                },
              ];
              if (conn.driver === 'sqlite') {
                connMenuItems.push(
                  { label: '新建表（设计表）', onClick: () => openTableDesignerTab(conn, 'main', '', '', 'create') },
                  { label: '查看 ER 关系图', onClick: () => openERDiagramTab(conn, 'main', '') },
                  {
                    label: '新建空白 ER 图（拖表组装）',
                    onClick: () => openERDiagramTab(conn, 'main', '', { startBlank: true }),
                  },
                  buildDictionaryMenuItem(conn, 'main', '', true),
                  {
                    label: '.dbbak 逻辑备份...',
                    divider: true,
                    onClick: () => openTransferModal({ initialTab: 'backup', connId, database: 'main' }),
                  },
                  {
                    label: '从 .dbbak 恢复...',
                    onClick: () => openTransferModal({ initialTab: 'restore', connId, database: 'main' }),
                  },
                  {
                    label: '跨库在线传输...',
                    onClick: () => openTransferModal({ initialTab: 'transfer', connId, database: 'main' }),
                  },
                  {
                    label: '双向结构 / 数据比对...',
                    onClick: () =>
                      openCompareTab({
                        mode: 'schema',
                        connId,
                        connName: conn.name,
                        driver: conn.driver,
                        database: 'main',
                      }),
                  },
                );
              } else if (connMaintSessions[connId]) {
                connMenuItems.push({
                  label: '新建数据库...',
                  onClick: () =>
                    void openMaintObjectOp(conn, {
                      action: 'create_database',
                      name: '',
                      title: `在「${conn.name}」新建数据库`,
                      onSuccess: () => void refreshConnectionDatabases(conn),
                    }),
                });
              }
              connMenuItems.push(
                {
                  label: '服务器会话监控 / 权限 / 参数...',
                  divider: true,
                  onClick: () =>
                    openDBAMonitorTab({
                      initialTab: 'activity',
                      connId,
                      connName: conn.name,
                      driver: conn.driver,
                      database: conn.database || '',
                    }),
                },
                {
                  label: '定期备份计划 / 定时 SQL...',
                  onClick: () =>
                    openDBAMonitorTab({
                      initialTab: 'tasks',
                      connId,
                      connName: conn.name,
                      driver: conn.driver,
                      database: conn.database || '',
                    }),
                },
                { label: '编辑连接配置', divider: true, onClick: () => openConnectionDialog(connId) },
                { label: '克隆连接', onClick: () => void handleCloneConn(conn) },
              );
              if (isConnected) {
                connMenuItems.push({ label: '断开连接', onClick: () => void handleDisconnectConnection(conn) });
              }
              connMenuItems.push({ label: '删除连接', danger: true, divider: true, onClick: () => void handleDeleteConn(conn) });

              const selectConn = () =>
                selectTreeNode(
                  nodeKey,
                  'connection',
                  connId,
                  conn.driver === 'sqlite' ? 'main' : undefined,
                  undefined,
                );

              return (
                <div key={connId}>
                  <div
                    onClick={() => {
                      selectConn();
                      void handleToggleConnection(conn);
                    }}
                    onContextMenu={(e) => {
                      selectConn();
                      showTreeMenu(e, connMenuItems, nodeKey);
                    }}
                    className={`group flex items-center gap-1.5 px-1.5 py-1.5 rounded-md cursor-pointer ${selectedRowClass(nodeKey)}`}
                  >
                    {loadingKeys[nodeKey] ? (
                      <Loader2 className="w-3.5 h-3.5 animate-spin text-[var(--accent-primary)] shrink-0" />
                    ) : isOpen ? (
                      <ChevronDown className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                    ) : (
                      <ChevronRight className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                    )}

                    <span
                      className="w-2 h-2 rounded-full shrink-0"
                      style={{
                        backgroundColor: isConnected ? 'var(--accent-success)' : conn.color || 'var(--border-strong)',
                      }}
                      title={isConnected ? '已连接' : '未连接'}
                    />
                    <DialectBadge driver={conn.driver} size="xs" />
                    <span className="truncate flex-1 text-xs font-medium">{conn.name}</span>

                    <div
                      className={rowActionsClass(nodeKey)}
                      onClick={(e) => e.stopPropagation()}
                    >
                      <button
                        type="button"
                        onClick={() => {
                          const openedForConn = Object.values(openedDatabases).find((d) => d.connId === connId);
                          const chosenDB = openedForConn?.database || conn.database || '';
                          const chosenSchema = openedForConn
                            ? (dbObjects[openedForConn.key]?.schemas[0]?.name ?? '')
                            : '';
                          openNewQueryTab(conn, chosenDB, chosenSchema);
                        }}
                        className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                        title="新建查询"
                      >
                        <FilePlus2 className="w-3.5 h-3.5" />
                      </button>
                      {renderMoreButton(nodeKey, connMenuItems, selectConn, 'w-3.5 h-3.5')}
                    </div>
                  </div>

                  {/* 子级：SQLite 直接展示对象与快捷操作条；网络库先展示数据库列表（独立两级开关） */}
                  {isOpen && conn.driver === 'sqlite' && (
                    <div className="pl-3 mt-0.5 space-y-1">
                      <div className="flex items-center gap-1 px-1.5 py-0.5 text-[11px]">
                        <button
                          type="button"
                          onClick={() => openTableDesignerTab(conn, 'main', '', '', 'create')}
                          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                          title="可视化新建表"
                        >
                          <Plus className="w-3 h-3 text-[var(--accent-primary)]" />
                          建表
                        </button>
                        <button
                          type="button"
                          onClick={() => openERDiagramTab(conn, 'main', '')}
                          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                          title="查看离线 ER 关系图"
                        >
                          <Network className="w-3 h-3 text-[var(--accent-primary)]" />
                          ER图
                        </button>
                        <button
                          type="button"
                          data-tree-menu-trigger={`sqlite-dict:${connId}`}
                          onClick={(e) => {
                            const dictItems = buildDictionaryMenuItem(conn, 'main', '', false).children ?? [];
                            openTreeMenuFromButton(e, `sqlite-dict:${connId}`, dictItems);
                          }}
                          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                          title="导出数据字典（Excel / Word / HTML / Markdown）"
                        >
                          <BookOpen className="w-3 h-3 text-[var(--accent-success)]" />
                          字典
                        </button>
                      </div>
                      {renderSchemaContent(conn, 'main', `${connId}::main`, '')}
                    </div>
                  )}

                  {isOpen && conn.driver !== 'sqlite' && (
                    <div className="pl-3 mt-0.5 space-y-0.5">
                      {dbs.map((db) => {
                        const dbKey = `${connId}::${db.name}`;
                        const dbNodeKey = `db:${dbKey}`;
                        const isDbOpen = Boolean(openedDatabases[dbKey]);
                        const isDbExpanded = Boolean(expanded[dbNodeKey]);
                        const cache = dbObjects[dbKey];
                        const defSchema = cache?.schemas[0]?.name ?? '';
                        const opened = openedDatabases[dbKey];
                        const dbMenuItems: TreeMenuItem[] = [
                          { label: `在 ${db.name} 新建查询`, onClick: () => openNewQueryTab(conn, db.name, defSchema) },
                          { label: '新建表（设计表）', onClick: () => openTableDesignerTab(conn, db.name, defSchema, '', 'create') },
                          { label: '查看 ER 关系图', onClick: () => openERDiagramTab(conn, db.name, defSchema) },
                          {
                            label: '新建空白 ER 图（拖表组装）',
                            onClick: () => openERDiagramTab(conn, db.name, defSchema, { startBlank: true }),
                          },
                          buildDictionaryMenuItem(conn, db.name, defSchema, true),
                          {
                            label: '.dbbak 逻辑备份...',
                            divider: true,
                            onClick: () => openTransferModal({ initialTab: 'backup', connId, database: db.name, schema: defSchema }),
                          },
                          {
                            label: '从 .dbbak 恢复...',
                            onClick: () => openTransferModal({ initialTab: 'restore', connId, database: db.name, schema: defSchema }),
                          },
                          {
                            label: '跨库在线传输...',
                            onClick: () => openTransferModal({ initialTab: 'transfer', connId, database: db.name, schema: defSchema }),
                          },
                          {
                            label: '双向结构 / 数据比对...',
                            onClick: () =>
                              openCompareTab({
                                mode: 'schema',
                                connId,
                                connName: conn.name,
                                driver: conn.driver,
                                database: db.name,
                                schema: defSchema,
                              }),
                          },
                        ];
                        if (opened && dialectSupportsSchema.get(conn.driver)) {
                          dbMenuItems.push({
                            label: '新建模式 (SCHEMA)...',
                            divider: true,
                            onClick: () =>
                              void openDbObjectOp(conn, db.name, {
                                action: 'create_schema',
                                name: '',
                                title: `在 ${db.name} 新建模式`,
                                onSuccess: () => void openDatabaseNode(conn, db.name, true),
                              }),
                          });
                        }
                        if (isDbOpen) {
                          dbMenuItems.push(
                            { label: '刷新目录', divider: true, onClick: () => void openDatabaseNode(conn, db.name, true) },
                            { label: '关闭数据库', onClick: () => void handleCloseDb(connId, db.name) },
                          );
                        }
                        if (connMaintSessions[connId]) {
                          dbMenuItems.push({
                            label: `删除数据库 ${db.name}`,
                            danger: true,
                            divider: true,
                            onClick: () =>
                              void openMaintObjectOp(conn, {
                                action: 'drop_database',
                                name: db.name,
                                title: `删除数据库 ${db.name}`,
                                danger: true,
                                onSuccess: async () => {
                                  await handleCloseDb(connId, db.name);
                                  await refreshConnectionDatabases(conn);
                                },
                              }),
                          });
                        }

                        return (
                          <div key={db.name}>
                            <div
                              draggable
                              onDragStart={(e) => {
                                e.stopPropagation();
                                setTreeObjectDragData(
                                  e.dataTransfer,
                                  {
                                    kind: 'database',
                                    connId,
                                    driver: conn.driver,
                                    database: db.name,
                                    schema: '',
                                    name: db.name,
                                  },
                                  dialectSpecById.get(conn.driver),
                                );
                              }}
                              onClick={() => {
                                selectTreeNode(dbNodeKey, 'database', connId, db.name, defSchema);
                                void openDatabaseNode(conn, db.name);
                              }}
                              onContextMenu={(e) => {
                                selectTreeNode(dbNodeKey, 'database', connId, db.name, defSchema);
                                showTreeMenu(e, dbMenuItems, dbNodeKey);
                              }}
                              className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer ${
                                isDbOpen ? 'text-[var(--text-primary)]' : 'text-[var(--text-secondary)]'
                              } ${selectedRowClass(dbNodeKey)}`}
                            >
                              {loadingKeys[dbNodeKey] ? (
                                <Loader2 className="w-3 h-3 animate-spin text-[var(--accent-primary)] shrink-0" />
                              ) : isDbExpanded ? (
                                <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                              ) : (
                                <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                              )}
                              <Database
                                className="w-3.5 h-3.5 shrink-0"
                                style={{ color: isDbOpen ? 'var(--accent-success)' : 'var(--text-muted)' }}
                              />
                              <span className="truncate flex-1 text-xs">{db.name}</span>

                              <div
                                className={rowActionsClass(dbNodeKey)}
                                onClick={(e) => e.stopPropagation()}
                              >
                                <button
                                  type="button"
                                  onClick={() => openNewQueryTab(conn, db.name, defSchema)}
                                  className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                                  title={`在 ${db.name} 新建查询`}
                                >
                                  <FilePlus2 className="w-3 h-3" />
                                </button>
                                {isDbOpen && (
                                  <button
                                    type="button"
                                    onClick={() => void openDatabaseNode(conn, db.name, true)}
                                    className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                                    title="刷新目录"
                                  >
                                    <RefreshCw className="w-3 h-3" />
                                  </button>
                                )}
                                {renderMoreButton(dbNodeKey, dbMenuItems, () =>
                                  selectTreeNode(dbNodeKey, 'database', connId, db.name, defSchema),
                                )}
                              </div>
                            </div>

                            {isDbExpanded && cache && (
                              <div className="pl-2 mt-0.5 space-y-0.5">
                                {cache.schemas.length > 0
                                  ? cache.schemas.map((sch) => {
                                      const schNodeKey = `sch:${dbKey}:${sch.name}`;
                                      const isSchOpen = Boolean(expanded[schNodeKey]);
                                      const schMenuItems: TreeMenuItem[] = [
                                        { label: `在 ${sch.name} 新建查询`, onClick: () => openNewQueryTab(conn, db.name, sch.name) },
                                        { label: '新建表（设计表）', onClick: () => openTableDesignerTab(conn, db.name, sch.name, '', 'create') },
                                        { label: '查看本模式 ER 关系图', onClick: () => openERDiagramTab(conn, db.name, sch.name) },
                                        {
                                          label: '新建空白 ER 图（拖表组装）',
                                          onClick: () => openERDiagramTab(conn, db.name, sch.name, { startBlank: true }),
                                        },
                                        buildDictionaryMenuItem(conn, db.name, sch.name, true),
                                        {
                                          label: '.dbbak 逻辑备份...',
                                          divider: true,
                                          onClick: () => openTransferModal({ initialTab: 'backup', connId, database: db.name, schema: sch.name }),
                                        },
                                        {
                                          label: '从 .dbbak 恢复...',
                                          onClick: () => openTransferModal({ initialTab: 'restore', connId, database: db.name, schema: sch.name }),
                                        },
                                        {
                                          label: '跨库在线传输...',
                                          onClick: () => openTransferModal({ initialTab: 'transfer', connId, database: db.name, schema: sch.name }),
                                        },
                                        {
                                          label: '双向结构 / 数据比对...',
                                          onClick: () =>
                                            openCompareTab({
                                              mode: 'schema',
                                              connId,
                                              connName: conn.name,
                                              driver: conn.driver,
                                              database: db.name,
                                              schema: sch.name,
                                            }),
                                        },
                                        {
                                          label: '刷新此模式',
                                          divider: true,
                                          onClick: () => void refreshSchemaObjects(conn, db.name, sch.name),
                                        },
                                        {
                                          label: `删除模式 ${sch.name}`,
                                          danger: true,
                                          divider: true,
                                          onClick: () =>
                                            void openDbObjectOp(conn, db.name, {
                                              action: 'drop_schema',
                                              name: sch.name,
                                              title: `删除模式 ${sch.name}`,
                                              danger: true,
                                              onSuccess: () => void openDatabaseNode(conn, db.name, true),
                                            }),
                                        },
                                      ];
                                      return (
                                        <div key={sch.name}>
                                          <div
                                            draggable
                                            onDragStart={(e) => {
                                              e.stopPropagation();
                                              setTreeObjectDragData(
                                                e.dataTransfer,
                                                {
                                                  kind: 'schema',
                                                  connId,
                                                  driver: conn.driver,
                                                  database: db.name,
                                                  schema: sch.name,
                                                  name: sch.name,
                                                },
                                                dialectSpecById.get(conn.driver),
                                              );
                                            }}
                                            onClick={() => {
                                              selectTreeNode(schNodeKey, 'schema', connId, db.name, sch.name);
                                              void handleToggleSchema(conn, db.name, dbKey, sch.name);
                                            }}
                                            onContextMenu={(e) => {
                                              selectTreeNode(schNodeKey, 'schema', connId, db.name, sch.name);
                                              showTreeMenu(e, schMenuItems, schNodeKey);
                                            }}
                                            className={`group flex items-center gap-1.5 px-1.5 py-1 rounded cursor-pointer text-xs text-[var(--text-secondary)] ${selectedRowClass(schNodeKey)}`}
                                          >
                                            {loadingKeys[schNodeKey] ? (
                                              <Loader2 className="w-3 h-3 animate-spin shrink-0" />
                                            ) : isSchOpen ? (
                                              <ChevronDown className="w-3 h-3 shrink-0" />
                                            ) : (
                                              <ChevronRight className="w-3 h-3 shrink-0" />
                                            )}
                                            <Boxes className={`w-3.5 h-3.5 shrink-0 ${isSchOpen ? 'text-amber-400' : 'text-amber-400/80'}`} />
                                            <span className="truncate flex-1">{sch.name}</span>
                                            <div className={rowActionsClass(schNodeKey)} onClick={(e) => e.stopPropagation()}>
                                              <button
                                                type="button"
                                                onClick={() => void refreshSchemaObjects(conn, db.name, sch.name)}
                                                className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer"
                                                title="刷新此模式"
                                              >
                                                <RefreshCw className="w-3 h-3" />
                                              </button>
                                              {renderMoreButton(schNodeKey, schMenuItems, () =>
                                                selectTreeNode(schNodeKey, 'schema', connId, db.name, sch.name),
                                              )}
                                            </div>
                                          </div>
                                          {isSchOpen && renderSchemaContent(conn, db.name, dbKey, sch.name)}
                                        </div>
                                      );
                                    })
                                  : renderSchemaContent(conn, db.name, dbKey, '')}
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        ))}

        {/* 独立设计草稿 ER 图分区（承接无数据库连接的设计态蓝图，让 MCP / AI / 手工创建的设计图一目了然） */}
        <div className="pt-2 mt-2 border-t border-[var(--border-subtle)]/70">
          <div className="px-2 py-1 flex items-center justify-between text-[10px] font-semibold uppercase tracking-wider text-[var(--text-muted)]">
            <button
              type="button"
              onClick={() => setExpanded((prev) => ({ ...prev, __standalone_er__: !(prev.__standalone_er__ ?? true) }))}
              className="inline-flex items-center gap-1 hover:text-[var(--text-primary)] cursor-pointer"
            >
              {(expanded.__standalone_er__ ?? true) ? (
                <ChevronDown className="w-3 h-3" />
              ) : (
                <ChevronRight className="w-3 h-3" />
              )}
              <span>设计草稿 ER 图 ({standaloneERs.length})</span>
            </button>
            <button
              type="button"
              onClick={() => openBlankDesignERDiagramTab()}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-amber-400 cursor-pointer"
              title="新建空白独立设计 ER 图（无需连接数据库）"
            >
              <Plus className="w-3 h-3" />
            </button>
          </div>
          {(expanded.__standalone_er__ ?? true) && (
            <div className="space-y-0.5 px-1">
              {standaloneERs.length === 0 ? (
                <div className="px-2 py-1 text-[11px] text-[var(--text-muted)] italic">
                  暂无独立设计草案（可点 + 新建或通过 MCP 创建）
                </div>
              ) : (
                standaloneERs.map((er) => {
                  const standaloneKey = `standalone-er:${er.id}`;
                  const standaloneMenuItems: TreeMenuItem[] = [
                    { label: '打开设计 ER 图', onClick: () => openSavedERDiagramTab(er) },
                    buildSavedERExportMenuItem(er),
                    {
                      label: '重命名',
                      divider: true,
                      onClick: () => setRenamingER({ id: er.id, name: er.name, saving: false }),
                    },
                    {
                      label: '删除 ER 图',
                      danger: true,
                      onClick: () => void handleDeleteSavedER(er),
                    },
                  ];
                  return (
                    <div
                      key={er.id}
                      onClick={() => openSavedERDiagramTab(er)}
                      onContextMenu={(e) => showTreeMenu(e, standaloneMenuItems, standaloneKey)}
                      className={`group flex items-center gap-1.5 px-2 py-1 rounded cursor-pointer text-xs text-[var(--text-secondary)] ${selectedRowClass(standaloneKey)}`}
                      title={er.description ? `${er.name} — ${er.description}` : er.name}
                    >
                      <Network className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                      <span className="truncate flex-1 text-[var(--text-primary)]">{er.name}</span>
                      {er.driver && (
                        <span className={`text-[9.5px] px-1 rounded bg-amber-500/10 text-amber-300 font-mono-code shrink-0 ${isMenuOpenFor(standaloneKey) ? 'hidden' : 'group-hover:hidden'}`}>
                          {er.driver}
                        </span>
                      )}
                      <span className={`text-[10px] text-[var(--text-muted)] shrink-0 ${isMenuOpenFor(standaloneKey) ? 'hidden' : 'group-hover:hidden'}`}>
                        {er.node_count}表
                      </span>
                      <div className={rowActionsClass(standaloneKey)} onClick={(e) => e.stopPropagation()}>
                        {renderMoreButton(standaloneKey, standaloneMenuItems)}
                      </div>
                    </div>
                  );
                })
              )}
            </div>
          )}
        </div>
      </div>

      {/* 对象树统一悬浮上下文菜单（Portal + 边缘自适应 + 二级子菜单，右键与行尾「···」共享） */}
      <TreeActionMenu menu={treeMenu} onClose={() => setTreeMenu(null)} />

      {/* 对象运维安全 DDL 预览确认弹窗 */}
      <ObjectOpsModal target={opTarget} onClose={() => setOpTarget(null)} />

      {/* 已保存 ER 图重命名弹窗 */}
      <Modal
        open={Boolean(renamingER)}
        onOpenChange={(open) => {
          if (!open) setRenamingER(null);
        }}
        title="重命名 ER 关系图"
        widthClass="max-w-sm"
      >
        <div className="space-y-3">
          <div>
            <label className="block text-xs text-[var(--text-secondary)] mb-1">新名称</label>
            <input
              type="text"
              autoFocus
              value={renamingER?.name ?? ''}
              onChange={(e) => setRenamingER((prev) => (prev ? { ...prev, name: e.target.value } : null))}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  void handleConfirmRenameER();
                }
              }}
              placeholder="输入 ER 图名称..."
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
          <div className="flex justify-end gap-2">
            <button
              type="button"
              onClick={() => setRenamingER(null)}
              className="px-3 py-1.5 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={renamingER?.saving}
              onClick={() => void handleConfirmRenameER()}
              className="px-3 py-1.5 rounded text-xs font-medium bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white disabled:opacity-50 cursor-pointer"
            >
              {renamingER?.saving ? '保存中...' : '确认重命名'}
            </button>
          </div>
        </div>
      </Modal>
    </aside>
  );
}
