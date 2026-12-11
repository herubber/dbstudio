import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ChevronDown,
  ChevronRight,
  Code2,
  Columns3,
  Copy,
  Database,
  Eye,
  FilePlus2,
  Folder,
  KeyRound,
  Link2,
  Loader2,
  Pencil,
  PlugZap,
  Plus,
  RefreshCw,
  Search,
  Table2,
  Trash2,
  Unplug,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import {
  extractApiError,
  type ConnectionProfile,
  type DatabaseInfo,
  type RoutineInfo,
  type SchemaInfo,
  type TableSchema,
  type TableSummary,
} from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import {
  closeConnectionScope,
  closeDatabaseScope,
  openNewQueryTab,
  openTableDataTab,
} from './sessionActions';

interface DbObjectsCache {
  schemas: SchemaInfo[];
  tablesBySchema: Record<string, TableSummary[]>;
  routinesBySchema: Record<string, RoutineInfo[]>;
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

  const [filter, setFilter] = useState('');
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [loadingKeys, setLoadingKeys] = useState<Record<string, boolean>>({});

  const [dbsByConn, setDbsByConn] = useState<Record<string, DatabaseInfo[]>>({});
  const [dbObjects, setDbObjects] = useState<Record<string, DbObjectsCache>>({});
  const [tableSchemas, setTableSchemas] = useState<Record<string, TableSchema>>({});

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

  const dialectSupportsSchema = useMemo(() => {
    const map = new Map<string, boolean>();
    for (const d of dialectsQuery.data ?? []) {
      map.set(d.id, d.supports_schema);
    }
    return map;
  }, [dialectsQuery.data]);

  const connections = useMemo(() => {
    const q = filter.trim().toLowerCase();
    const list = connsQuery.data ?? [];
    if (!q) return list;
    return list.filter(
      (c) =>
        c.name.toLowerCase().includes(q) ||
        c.driver.toLowerCase().includes(q) ||
        (c.group ?? '').toLowerCase().includes(q),
    );
  }, [connsQuery.data, filter]);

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

  /** 第 1 级：打开连接（非 SQLite 走 maintenance 维护会话列库，零业务库占用） */
  const handleToggleConnection = async (conn: ConnectionProfile) => {
    const connId = conn.conn_id!;
    const nodeKey = `conn:${connId}`;
    if (expanded[nodeKey]) {
      toggleKey(nodeKey, false);
      return;
    }

    if (conn.driver === 'sqlite') {
      toggleKey(nodeKey, true);
      await openDatabaseNode(conn, 'main');
      return;
    }

    if (connMaintSessions[connId] && dbsByConn[connId]) {
      toggleKey(nodeKey, true);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/sessions/open', {
        body: {
          conn_id: connId,
          mode: 'maintenance',
          owner_client_id: streamWS.getClientID() ?? undefined,
        },
      });
      if (error || !data) {
        toast.error(`连接「${conn.name}」失败`, extractApiError(error));
        return;
      }
      setConnMaintSession(connId, data.session_id);
      const dbsRes = await apiClient.GET('/api/v1/sessions/{session_id}/databases', {
        params: { path: { session_id: data.session_id } },
      });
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

  /** 第 2 级：独立打开单个数据库并懒加载其模式/表/程序体 */
  const openDatabaseNode = async (conn: ConnectionProfile, dbName: string, forceRefresh = false) => {
    const connId = conn.conn_id!;
    const dbKey = `${connId}::${dbName}`;
    const nodeKey = `db:${dbKey}`;
    if (!forceRefresh && expanded[nodeKey] && dbObjects[dbKey]) {
      toggleKey(nodeKey, false);
      return;
    }

    setLoading(nodeKey, true);
    try {
      let sid = openedDatabases[dbKey]?.sessionId;
      if (!sid) {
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
          return;
        }
        sid = data.session_id;
        setOpenedDatabase({
          key: dbKey,
          connId,
          database: dbName,
          sessionId: sid,
          driver: conn.driver,
        });
      }

      const supportsSchema = dialectSupportsSchema.get(conn.driver) ?? false;
      let schemas: SchemaInfo[] = [];
      if (supportsSchema) {
        const schRes = await apiClient.GET('/api/v1/sessions/{session_id}/schemas', {
          params: { path: { session_id: sid } },
        });
        schemas = schRes.data?.schemas ?? [];
      }

      const defaultSchema = schemas[0]?.name ?? '';
      const [tblRes, rtRes] = await Promise.all([
        apiClient.GET('/api/v1/sessions/{session_id}/tables', {
          params: { path: { session_id: sid }, query: { schema: defaultSchema || undefined } },
        }),
        apiClient.GET('/api/v1/sessions/{session_id}/routines', {
          params: { path: { session_id: sid }, query: { schema: defaultSchema || undefined } },
        }),
      ]);

      setDbObjects((prev) => ({
        ...prev,
        [dbKey]: {
          schemas,
          tablesBySchema: { [defaultSchema]: tblRes.data?.tables ?? [] },
          routinesBySchema: { [defaultSchema]: rtRes.data?.routines ?? [] },
        },
      }));
      toggleKey(nodeKey, true);
      if (defaultSchema) {
        toggleKey(`sch:${dbKey}:${defaultSchema}`, true);
      }
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /** 展开指定模式（PG/Kingbase/MSSQL 多模式懒加载） */
  const handleToggleSchema = async (dbKey: string, schemaName: string) => {
    const nodeKey = `sch:${dbKey}:${schemaName}`;
    if (expanded[nodeKey]) {
      toggleKey(nodeKey, false);
      return;
    }
    const opened = openedDatabases[dbKey];
    if (!opened) return;
    if (dbObjects[dbKey]?.tablesBySchema[schemaName]) {
      toggleKey(nodeKey, true);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const [tblRes, rtRes] = await Promise.all([
        apiClient.GET('/api/v1/sessions/{session_id}/tables', {
          params: { path: { session_id: opened.sessionId }, query: { schema: schemaName } },
        }),
        apiClient.GET('/api/v1/sessions/{session_id}/routines', {
          params: { path: { session_id: opened.sessionId }, query: { schema: schemaName } },
        }),
      ]);
      setDbObjects((prev) => {
        const cur = prev[dbKey] ?? { schemas: [], tablesBySchema: {}, routinesBySchema: {} };
        return {
          ...prev,
          [dbKey]: {
            ...cur,
            tablesBySchema: { ...cur.tablesBySchema, [schemaName]: tblRes.data?.tables ?? [] },
            routinesBySchema: { ...cur.routinesBySchema, [schemaName]: rtRes.data?.routines ?? [] },
          },
        };
      });
      toggleKey(nodeKey, true);
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /** 表节点真展开：直查权威 TableSchema 展示列/主键/索引/外键/触发器 */
  const handleToggleTable = async (dbKey: string, schemaName: string, tableName: string) => {
    const tKey = `${dbKey}::${schemaName}::${tableName}`;
    const nodeKey = `tbl:${tKey}`;
    if (expanded[nodeKey]) {
      toggleKey(nodeKey, false);
      return;
    }
    const opened = openedDatabases[dbKey];
    if (!opened) return;
    if (tableSchemas[tKey]) {
      toggleKey(nodeKey, true);
      return;
    }

    setLoading(nodeKey, true);
    try {
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
        params: {
          path: { session_id: opened.sessionId, table: tableName },
          query: { schema: schemaName || undefined },
        },
      });
      if (error || !data) {
        toast.error(`读取表「${tableName}」结构失败`, extractApiError(error));
        return;
      }
      setTableSchemas((prev) => ({ ...prev, [tKey]: data }));
      toggleKey(nodeKey, true);
    } finally {
      setLoading(nodeKey, false);
    }
  };

  /** 查看任意表/视图/函数/过程/触发器的数据库精确原文源码 */
  const handleViewSource = async (
    dbKey: string,
    kind: 'table' | 'view' | 'mview' | 'function' | 'procedure' | 'trigger',
    schemaName: string,
    name: string,
  ) => {
    const opened = openedDatabases[dbKey];
    if (!opened) return;
    const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/source', {
      params: {
        path: { session_id: opened.sessionId },
        query: { kind, name, schema: schemaName || undefined },
      },
    });
    if (error || !data) {
      toast.error(`读取源码失败 (${name})`, extractApiError(error));
      return;
    }
    openSourceViewer(`${kind.toUpperCase()} · ${schemaName ? `${schemaName}.` : ''}${name}`, opened.driver, data.sql);
  };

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

  const renderSchemaContent = (conn: ConnectionProfile, dbName: string, dbKey: string, schemaName: string) => {
    const cache = dbObjects[dbKey];
    const tables = cache?.tablesBySchema[schemaName] ?? [];
    const routines = cache?.routinesBySchema[schemaName] ?? [];
    const baseTables = tables.filter((t) => t.kind === 'table');
    const views = tables.filter((t) => t.kind !== 'table');

    return (
      <div className="pl-3 space-y-0.5">
        {/* 表 */}
        {baseTables.map((tbl) => {
          const tKey = `${dbKey}::${schemaName}::${tbl.name}`;
          const tNodeKey = `tbl:${tKey}`;
          const isOpen = Boolean(expanded[tNodeKey]);
          const ts = tableSchemas[tKey];
          return (
            <div key={`t-${tbl.name}`}>
              <div
                onClick={() => handleToggleTable(dbKey, schemaName, tbl.name)}
                onDoubleClick={() => openTableDataTab(conn, dbName, schemaName, tbl.name)}
                className="group flex items-center gap-1.5 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)] cursor-pointer select-none"
                title={tbl.comment ? `${tbl.name} — ${tbl.comment}` : `${tbl.name}（双击查看数据）`}
              >
                {loadingKeys[tNodeKey] ? (
                  <Loader2 className="w-3 h-3 animate-spin text-[var(--text-muted)] shrink-0" />
                ) : isOpen ? (
                  <ChevronDown className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                ) : (
                  <ChevronRight className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                )}
                <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                <span className="truncate flex-1 text-xs">{tbl.name}</span>
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    openTableDataTab(conn, dbName, schemaName, tbl.name);
                  }}
                  className="opacity-0 group-hover:opacity-100 p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
                  title="打开表数据"
                >
                  <Eye className="w-3 h-3" />
                </button>
              </div>

              {isOpen && ts && (
                <div className="pl-5 py-0.5 space-y-0.5 border-l border-[var(--border-subtle)] ml-2.5 text-[11px] text-[var(--text-secondary)]">
                  {ts.columns.map((col) => (
                    <div key={col.name} className="flex items-center gap-1.5 py-0.5 px-1 rounded hover:bg-[var(--bg-hover)]">
                      {col.is_primary_key ? (
                        <KeyRound className="w-3 h-3 text-[var(--accent-warning)] shrink-0" />
                      ) : (
                        <Columns3 className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
                      )}
                      <span className="text-[var(--text-primary)] truncate">{col.name}</span>
                      <span className="text-[10px] text-[var(--text-muted)] font-mono-code truncate ml-auto">
                        {col.data_type}
                      </span>
                    </div>
                  ))}
                  {ts.indexes.map((idx) => (
                    <div key={`idx-${idx.name}`} className="flex items-center gap-1.5 py-0.5 px-1 text-[var(--text-muted)]">
                      <Zap className="w-3 h-3 text-sky-400 shrink-0" />
                      <span className="truncate">
                        {idx.unique ? 'UNIQUE ' : 'IDX '}
                        {idx.name} ({idx.columns.join(', ')})
                      </span>
                    </div>
                  ))}
                  {ts.foreign_keys.map((fk) => (
                    <div key={`fk-${fk.name}`} className="flex items-center gap-1.5 py-0.5 px-1 text-[var(--text-muted)]">
                      <Link2 className="w-3 h-3 text-purple-400 shrink-0" />
                      <span className="truncate">
                        FK {fk.columns.join(',')} → {fk.ref_table}({fk.ref_columns.join(',')})
                      </span>
                    </div>
                  ))}
                  {ts.triggers.map((tr) => (
                    <div key={`tr-${tr.name}`} className="flex items-center gap-1.5 py-0.5 px-1 text-[var(--text-muted)]">
                      <Code2 className="w-3 h-3 text-amber-400 shrink-0" />
                      <span className="truncate">TRIGGER {tr.name}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          );
        })}

        {/* 视图与物化视图 */}
        {views.map((v) => (
          <div
            key={`v-${v.name}`}
            onDoubleClick={() => openTableDataTab(conn, dbName, schemaName, v.name)}
            className="group flex items-center gap-1.5 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)] cursor-pointer select-none"
          >
            <span className="w-3 shrink-0" />
            <Eye className="w-3.5 h-3.5 text-emerald-400 shrink-0" />
            <span className="truncate flex-1 text-xs">{v.name}</span>
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                void handleViewSource(dbKey, v.kind === 'mview' ? 'mview' : 'view', schemaName, v.name);
              }}
              className="opacity-0 group-hover:opacity-100 p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
              title="查看视图源码"
            >
              <Code2 className="w-3 h-3" />
            </button>
          </div>
        ))}

        {/* 程序体（函数/过程/触发器） */}
        {routines.map((rt) => (
          <div
            key={`r-${rt.kind}-${rt.name}`}
            onDoubleClick={() => void handleViewSource(dbKey, rt.kind, schemaName, rt.name)}
            className="group flex items-center gap-1.5 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)] cursor-pointer select-none"
            title="双击查看数据库精确原文源码"
          >
            <span className="w-3 shrink-0" />
            <Code2 className="w-3.5 h-3.5 text-amber-400 shrink-0" />
            <span className="truncate flex-1 text-xs">{rt.name}</span>
            <span className="text-[10px] text-[var(--text-muted)] uppercase">{rt.kind.slice(0, 4)}</span>
          </div>
        ))}

        {baseTables.length === 0 && views.length === 0 && routines.length === 0 && (
          <div className="px-4 py-1 text-[11px] text-[var(--text-muted)]">空对象目录</div>
        )}
      </div>
    );
  };

  return (
    <aside className="h-full flex flex-col bg-[var(--bg-surface)] border-r border-[var(--border-subtle)] select-none">
      {/* 导航栏头：新建连接 + 过滤 */}
      <div className="p-2 border-b border-[var(--border-subtle)] space-y-2">
        <div className="flex items-center justify-between">
          <span className="text-xs font-semibold text-[var(--text-secondary)] uppercase tracking-wider">
            数据库对象
          </span>
          <button
            type="button"
            onClick={() => openConnectionDialog(null)}
            className="inline-flex items-center gap-1 px-2 py-1 text-[11px] font-medium rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white cursor-pointer"
          >
            <Plus className="w-3 h-3" /> 新建连接
          </button>
        </div>
        <div className="relative">
          <Search className="w-3.5 h-3.5 absolute left-2 top-1.5 text-[var(--text-muted)]" />
          <input
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="过滤连接 / 分组 / 方言..."
            className="w-full pl-7 pr-2 py-1 text-xs rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] focus:border-[var(--accent-primary)] focus:outline-none"
          />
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

              return (
                <div key={connId}>
                  <div
                    onClick={() => void handleToggleConnection(conn)}
                    className="group flex items-center gap-1.5 px-1.5 py-1.5 rounded-md hover:bg-[var(--bg-hover)] cursor-pointer"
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
                      className="opacity-0 group-hover:opacity-100 flex items-center gap-0.5 shrink-0"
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
                        className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
                        title="新建查询"
                      >
                        <FilePlus2 className="w-3.5 h-3.5" />
                      </button>
                      {isConnected && (
                        <button
                          type="button"
                          onClick={() => void handleDisconnectConnection(conn)}
                          className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--accent-warning)]"
                          title="断开此连接"
                        >
                          <Unplug className="w-3.5 h-3.5" />
                        </button>
                      )}
                      <button
                        type="button"
                        onClick={() => openConnectionDialog(connId)}
                        className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
                        title="编辑连接"
                      >
                        <Pencil className="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleCloneConn(conn)}
                        className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
                        title="克隆连接"
                      >
                        <Copy className="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleDeleteConn(conn)}
                        className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--accent-danger)]"
                        title="删除连接"
                      >
                        <Trash2 className="w-3 h-3" />
                      </button>
                    </div>
                  </div>

                  {/* 子级：SQLite 直接展示对象；网络库先展示数据库列表（独立两级开关） */}
                  {isOpen && conn.driver === 'sqlite' && (
                    <div className="pl-3 mt-0.5">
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

                        return (
                          <div key={db.name}>
                            <div
                              onClick={() => void openDatabaseNode(conn, db.name)}
                              className={`group flex items-center gap-1.5 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)] cursor-pointer ${
                                isDbOpen ? 'text-[var(--text-primary)]' : 'text-[var(--text-secondary)]'
                              }`}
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
                                className="opacity-0 group-hover:opacity-100 flex items-center gap-0.5 shrink-0"
                                onClick={(e) => e.stopPropagation()}
                              >
                                <button
                                  type="button"
                                  onClick={() => openNewQueryTab(conn, db.name, cache?.schemas[0]?.name ?? '')}
                                  className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
                                  title={`在 ${db.name} 新建查询`}
                                >
                                  <FilePlus2 className="w-3 h-3" />
                                </button>
                                {isDbOpen && (
                                  <>
                                    <button
                                      type="button"
                                      onClick={() => void openDatabaseNode(conn, db.name, true)}
                                      className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-secondary)]"
                                      title="刷新目录"
                                    >
                                      <RefreshCw className="w-3 h-3" />
                                    </button>
                                    <button
                                      type="button"
                                      onClick={() => void handleCloseDb(connId, db.name)}
                                      className="p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--accent-warning)]"
                                      title="关闭此数据库"
                                    >
                                      <PlugZap className="w-3 h-3" />
                                    </button>
                                  </>
                                )}
                              </div>
                            </div>

                            {isDbExpanded && cache && (
                              <div className="pl-2 mt-0.5 space-y-0.5">
                                {cache.schemas.length > 0
                                  ? cache.schemas.map((sch) => {
                                      const schNodeKey = `sch:${dbKey}:${sch.name}`;
                                      const isSchOpen = Boolean(expanded[schNodeKey]);
                                      return (
                                        <div key={sch.name}>
                                          <div
                                            onClick={() => void handleToggleSchema(dbKey, sch.name)}
                                            className="flex items-center gap-1.5 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)] cursor-pointer text-xs text-[var(--text-secondary)]"
                                          >
                                            {loadingKeys[schNodeKey] ? (
                                              <Loader2 className="w-3 h-3 animate-spin shrink-0" />
                                            ) : isSchOpen ? (
                                              <ChevronDown className="w-3 h-3 shrink-0" />
                                            ) : (
                                              <ChevronRight className="w-3 h-3 shrink-0" />
                                            )}
                                            <Folder className="w-3.5 h-3.5 text-amber-400/80 shrink-0" />
                                            <span className="truncate flex-1">{sch.name}</span>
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
      </div>
    </aside>
  );
}
