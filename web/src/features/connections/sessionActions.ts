import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import { extractApiError, type ConnectionProfile, type SavedERDiagramSummary } from '@/shared/api/types';
import { defaultTx, useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { tabRuntime } from '@/entities/query/tabRuntimeStore';
import { toast } from '@/shared/ui/Toast';

function newId(prefix: string): string {
  return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`;
}

/** 飞行中会话建连 Promise 去重表：彻底消灭 React StrictMode 或并发 ensureTabSession 引发的 409 Conflict */
const inFlightSessionOpens = new Map<string, Promise<string | null>>();

/** 打开或收养一个页签对应的持久会话（刷新或 WS 重连后自动凭原 session_id 收养未提交事务或无缝重建） */
export async function ensureTabSession(
  tabId: string,
  opts?: { forceReclaim?: boolean; silent?: boolean },
): Promise<string | null> {
  const existingPromise = inFlightSessionOpens.get(tabId);
  if (existingPromise) {
    return existingPromise;
  }

  const store = useWorkbenchStore.getState();
  const tab = store.tabs.find((t) => t.id === tabId);
  if (!tab) return null;
  if (!opts?.forceReclaim && tab.sessionStatus === 'open' && tab.sessionId) {
    return tab.sessionId;
  }

  const task = (async (): Promise<string | null> => {
    if (!opts?.silent) {
      store.updateTab(tabId, { sessionStatus: 'connecting', sessionError: undefined });
    }
    const { data, error } = await apiClient.POST('/api/v1/sessions/open', {
      body: {
        session_id: tab.sessionId,
        conn_id: tab.connId,
        mode: 'persistent',
        database: tab.database || undefined,
        schema: tab.schema || undefined,
        owner_client_id: streamWS.getClientID() ?? undefined,
      },
    });

    if (error || !data) {
      const msg = extractApiError(error, '建立数据库会话失败');
      store.updateTab(tabId, { sessionStatus: 'failed', sessionError: msg });
      if (!opts?.silent) {
        toast.error('会话连接失败', msg);
      }
      return null;
    }

    store.updateTab(tabId, {
      sessionId: data.session_id,
      database: data.database || tab.database,
      schema: data.schema || tab.schema,
      serverVersion: data.server_version || undefined,
      capabilities: data.capabilities,
      tx: data.tx,
      sessionStatus: 'open',
      sessionError: undefined,
      adoptedBanner: data.adopted && data.tx.state !== 'idle',
    });
    return data.session_id;
  })();

  inFlightSessionOpens.set(tabId, task);
  try {
    return await task;
  } finally {
    inFlightSessionOpens.delete(tabId);
  }
}

/** 新建空白查询页签并自动异步建连 */
export function openNewQueryTab(conn: ConnectionProfile, database = '', schema = '', initialSQL = ''): string {
  const tabId = newId('tab');
  const sessionId = newId('sess');
  const dbName = database || conn.database || '';
  const titleScope = [dbName, schema].filter(Boolean).join('.');
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'query',
    title: titleScope ? `${conn.name} · ${titleScope}` : conn.name,
    connId: conn.conn_id ?? '',
    connName: conn.name,
    driver: conn.driver,
    database: dbName,
    schema,
    sql: initialSQL,
    sessionId,
    sessionStatus: 'connecting',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  void ensureTabSession(tabId);
  return tabId;
}

export interface ResolvedNewQueryTarget {
  conn: ConnectionProfile;
  database: string;
  schema: string;
  source: 'tree' | 'active-tab' | 'opened-db' | 'first-conn';
}

/**
 * Navicat 风格新建查询目标解析：
 * 1) 优先取左侧对象树最近一次点击选中的连接/数据库/模式；
 * 2) 其次沿用当前激活页签的连接/数据库/模式；
 * 3) 再回退到已打开的数据库或第一个已保存连接。
 */
export function resolveNewQueryTarget(connections: ConnectionProfile[]): ResolvedNewQueryTarget | null {
  if (connections.length === 0) return null;
  const st = useWorkbenchStore.getState();
  const openedList = Object.values(st.openedDatabases);

  const pickDbAndSchema = (conn: ConnectionProfile, prefDB?: string, prefSchema?: string) => {
    const connId = conn.conn_id ?? '';
    const openedForConn = openedList.find((d) => d.connId === connId);
    const db =
      (prefDB && prefDB.trim()) ||
      openedForConn?.database ||
      (conn.driver === 'sqlite' ? 'main' : conn.database || '');
    const dbKey = `${connId}::${db}`;
    const schema = (prefSchema && prefSchema.trim()) || st.defaultSchemaByDbKey[dbKey] || '';
    return { database: db, schema };
  };

  // 1. 左侧树最后选中的节点上下文
  if (st.selectedTreeContext) {
    const conn = connections.find((c) => c.conn_id === st.selectedTreeContext!.connId);
    if (conn) {
      const { database, schema } = pickDbAndSchema(
        conn,
        st.selectedTreeContext.database,
        st.selectedTreeContext.schema,
      );
      return { conn, database, schema, source: 'tree' };
    }
  }

  // 2. 当前激活页签
  const activeTab = st.tabs.find((t) => t.id === st.activeTabId);
  if (activeTab && activeTab.connId) {
    const conn = connections.find((c) => c.conn_id === activeTab.connId);
    if (conn) {
      const { database, schema } = pickDbAndSchema(conn, activeTab.database, activeTab.schema);
      return { conn, database, schema, source: 'active-tab' };
    }
  }

  // 3. 已打开的任意数据库
  if (openedList.length > 0) {
    const conn = connections.find((c) => c.conn_id === openedList[0]!.connId);
    if (conn) {
      const { database, schema } = pickDbAndSchema(conn, openedList[0]!.database, '');
      return { conn, database, schema, source: 'opened-db' };
    }
  }

  // 4. 第一个已保存连接
  const first = connections[0]!;
  const { database, schema } = pickDbAndSchema(first);
  return { conn: first, database, schema, source: 'first-conn' };
}

/** 按 Navicat 上下文优先级一键新建查询（无任何连接时引导新建连接） */
export function openQuickNewQuery(connections: ConnectionProfile[]): string | null {
  const target = resolveNewQueryTarget(connections);
  if (!target) {
    useWorkbenchStore.getState().openConnectionDialog(null);
    return null;
  }
  return openNewQueryTab(target.conn, target.database, target.schema);
}

/** 双击表节点打开表数据预览与可编辑页签 */
export function openTableDataTab(
  conn: ConnectionProfile,
  database: string,
  schema: string,
  tableName: string,
): string {
  const qualified = formatQualifiedForSelect(conn.driver, schema, tableName);
  const previewSQL =
    conn.driver === 'sqlserver'
      ? `SELECT TOP 200 * FROM ${qualified}`
      : `SELECT * FROM ${qualified} LIMIT 200`;

  const tabId = newId('tab');
  const sessionId = newId('sess');
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'table-data',
    title: schema ? `${schema}.${tableName}` : tableName,
    connId: conn.conn_id ?? '',
    connName: conn.name,
    driver: conn.driver,
    database: database || conn.database || '',
    schema,
    tableName,
    sql: previewSQL,
    sessionId,
    sessionStatus: 'connecting',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  return tabId;
}

function formatQualifiedForSelect(driver: string, schema: string, table: string): string {
  const quote = (ident: string) => {
    if (driver === 'mysql' || driver === 'mariadb' || driver === 'tidb' || driver === 'clickhouse' || driver === 'doris') {
      return `\`${ident.replace(/`/g, '``')}\``;
    }
    if (driver === 'sqlserver') {
      return `[${ident.replace(/\]/g, ']]')}]`;
    }
    return `"${ident.replace(/"/g, '""')}"`;
  };
  return schema ? `${quote(schema)}.${quote(table)}` : quote(table);
}

/** 关闭单个页签并显式释放其服务端会话（不进宽限期） */
export async function closeWorkbenchTab(tabId: string): Promise<void> {
  const store = useWorkbenchStore.getState();
  const tab = store.tabs.find((t) => t.id === tabId);
  store.closeTab(tabId);
  tabRuntime.remove(tabId);
  if (tab?.sessionId && tab.sessionStatus === 'open') {
    await apiClient.POST('/api/v1/sessions/{session_id}/close', {
      params: { path: { session_id: tab.sessionId } },
    });
  }
}

/** 断开整个连接（方案 A：保留页签 SQL 草稿，服务端按作用域释放全部关联会话） */
export async function closeConnectionScope(connId: string): Promise<void> {
  const store = useWorkbenchStore.getState();
  await apiClient.POST('/api/v1/sessions/close-scope', {
    body: { conn_id: connId, only_disposable: false },
  });
  store.clearConnectionTreeState(connId);
  store.disconnectTabsByScope(connId);
}

/** 仅关闭单个数据库（同连接其他已打开库和页签完全不受影响） */
export async function closeDatabaseScope(connId: string, database: string): Promise<void> {
  const store = useWorkbenchStore.getState();
  await apiClient.POST('/api/v1/sessions/close-scope', {
    body: { conn_id: connId, database, only_disposable: false },
  });
  store.removeOpenedDatabase(connId, database);
  store.disconnectTabsByScope(connId, database);
}

/** 打开可视化设计表页签（新建表或编辑已有表，支持指定初始页签与 PARTITION OF 子表预设） */
export function openTableDesignerTab(
  conn: ConnectionProfile,
  database: string,
  schema: string,
  tableName = '',
  mode: 'create' | 'alter' = tableName ? 'alter' : 'create',
  opts?: {
    initialTab?: WorkbenchTab['designerInitialTab'];
    partitionPreset?: WorkbenchTab['designerPartitionPreset'];
  },
): string {
  const tabId = newId('des');
  const sessionId = newId('sess');
  const dbName = database || conn.database || '';
  const preset = opts?.partitionPreset;
  const title =
    mode === 'create'
      ? preset?.parentTable
        ? `新建子分区 · ${preset.parentTable}`
        : `新建表 · ${dbName || conn.name}`
      : `设计 ${schema ? `${schema}.` : ''}${tableName}`;
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'table-designer',
    designerMode: mode,
    designerInitialTab: opts?.initialTab,
    designerPartitionPreset: preset,
    title,
    connId: conn.conn_id ?? '',
    connName: conn.name,
    driver: conn.driver,
    database: dbName,
    schema,
    tableName,
    sql: '',
    sessionId,
    sessionStatus: 'connecting',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  void ensureTabSession(tabId);
  return tabId;
}

/** 打开离线 ER 关系图页签（可选 startBlank 以空白专题画布起手，方便从左树按需拖表） */
export function openERDiagramTab(
  conn: ConnectionProfile,
  database: string,
  schema = '',
  opts?: { startBlank?: boolean },
): string {
  const tabId = newId('er');
  const sessionId = newId('sess');
  const dbName = database || conn.database || '';
  const startBlank = Boolean(opts?.startBlank);
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'er-diagram',
    title: startBlank
      ? `ER 专题图 · ${schema || dbName || conn.name}`
      : `ER 图 · ${schema || dbName || conn.name}`,
    connId: conn.conn_id ?? '',
    connName: conn.name,
    driver: conn.driver,
    database: dbName,
    schema,
    erStartBlank: startBlank,
    sql: '',
    sessionId,
    sessionStatus: 'connecting',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  if (!startBlank) {
    void ensureTabSession(tabId);
  }
  return tabId;
}

/** 打开已保存的命名 ER 关系图（若同一图已打开则直接复用页签；即使原库离线或无绑定连接也能直接查看/编辑快照） */
export function openSavedERDiagramTab(summary: SavedERDiagramSummary): string {
  const store = useWorkbenchStore.getState();
  const existing = store.tabs.find((t) => t.kind === 'er-diagram' && t.erDiagramId === summary.id);
  if (existing) {
    store.setActiveTab(existing.id);
    return existing.id;
  }
  const tabId = newId('er');
  const hasConn = Boolean(summary.conn_id);
  const sessionId = hasConn ? newId('sess') : '';
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'er-diagram',
    title: `ER · ${summary.name}`,
    connId: summary.conn_id || '',
    connName: summary.conn_name || (hasConn ? '已保存 ER 图' : '独立设计草案'),
    driver: summary.driver || '',
    database: summary.database || '',
    schema: summary.schema || '',
    erDiagramId: summary.id,
    sql: '',
    sessionId,
    sessionStatus: 'disconnected',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  store.addTab(tab);
  return tabId;
}

/** 打开一个无数据库连接的空白设计态 ER 关系图页签（用于需求/架构设计阶段规划草稿表与业务弱关联） */
export function openBlankDesignERDiagramTab(defaultDriver = 'postgres'): string {
  const tabId = newId('er');
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'er-diagram',
    title: 'ER · 设计草案',
    connId: '',
    connName: '独立设计草案',
    driver: defaultDriver,
    database: '',
    schema: '',
    sql: '',
    sessionId: '',
    sessionStatus: 'disconnected',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  return tabId;
}

/** 打开一个不占数据库连接的纯文本/JSON/CSV/SQL 输出编辑器页签（方便剪贴板受限时自由全选复制或二次编辑） */
export function openTextOutputTab(
  title: string,
  content: string,
  format: 'json' | 'csv' | 'sql' | 'tsv' | 'md' = 'json',
): string {
  const tabId = newId('txt');
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'text',
    title,
    connId: '',
    connName: format.toUpperCase(),
    driver: format === 'sql' ? 'sql' : format,
    database: '',
    schema: '',
    textFormat: format,
    sql: content,
    sessionId: '',
    sessionStatus: 'disconnected',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  return tabId;
}

/** 打开双向比对工作室页签（结构两步制比对 / 主键流式数据比对） */
export function openCompareTab(opts?: {
  mode?: 'schema' | 'data';
  connId?: string;
  connName?: string;
  driver?: string;
  database?: string;
  schema?: string;
  tableName?: string;
}): string {
  const mode = opts?.mode ?? 'schema';
  const tabId = newId('cmp');
  const suffix = opts?.tableName || opts?.database || opts?.connName || '工作室';
  const label = opts?.tableName ? (mode === 'data' ? '数据比对' : '结构比对') : '双向比对';
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'compare',
    compareMode: mode,
    title: `${label} · ${suffix}`,
    connId: opts?.connId ?? '',
    connName: opts?.connName ?? '双向比对',
    driver: opts?.driver ?? 'compare',
    database: opts?.database ?? '',
    schema: opts?.schema ?? '',
    tableName: opts?.tableName,
    sql: '',
    sessionId: '',
    sessionStatus: 'disconnected',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  return tabId;
}

/** 打开深度 DBA 运维与定期任务页签（会话与锁 / 用户权限 / 服务器变量 / 定期任务） */
export function openDBAMonitorTab(opts?: {
  initialTab?: 'activity' | 'users' | 'variables' | 'tasks';
  connId?: string;
  connName?: string;
  driver?: string;
  database?: string;
}): string {
  const initialTab = opts?.initialTab ?? 'activity';
  const tabId = newId('dba');
  const labelMap = {
    activity: '会话与锁',
    users: '用户权限',
    variables: '参数变量',
    tasks: '定期任务',
  } as const;
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'dba-monitor',
    dbaInitialTab: initialTab,
    title: `DBA ${labelMap[initialTab]}${opts?.connName ? ` · ${opts.connName}` : ''}`,
    connId: opts?.connId ?? '',
    connName: opts?.connName ?? 'DBA 运维',
    driver: opts?.driver ?? 'dba',
    database: opts?.database ?? '',
    schema: '',
    sql: '',
    sessionId: '',
    sessionStatus: 'disconnected',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  useWorkbenchStore.getState().addTab(tab);
  return tabId;
}

/** 打开存储过程/函数/触发器专属 IDE 编辑器与断点调试页签 */
export function openRoutineEditorTab(
  conn: ConnectionProfile,
  database: string,
  schema: string,
  opts: {
    mode: 'create' | 'edit';
    kind: 'function' | 'procedure' | 'trigger';
    name?: string;
    oid?: string;
    initialPanel?: 'params' | 'debug';
  },
): string {
  const store = useWorkbenchStore.getState();
  const dbName = database || conn.database || '';
  const connId = conn.conn_id ?? '';
  // 编辑已有程序体时优先复用已打开的同对象页签
  if (opts.mode === 'edit' && opts.name) {
    const existing = store.tabs.find(
      (t) =>
        t.kind === 'routine-editor' &&
        t.connId === connId &&
        t.database === dbName &&
        t.schema === schema &&
        t.routineKind === opts.kind &&
        t.routineName === opts.name &&
        (!opts.oid || t.routineOID === opts.oid),
    );
    if (existing) {
      if (opts.initialPanel) {
        store.updateTab(existing.id, { routineInitialPanel: opts.initialPanel });
      }
      store.setActiveTab(existing.id);
      return existing.id;
    }
  }

  const tabId = newId('rt');
  const sessionId = newId('sess');
  const kindLabel =
    opts.kind === 'procedure' ? '过程' : opts.kind === 'trigger' ? '触发器' : '函数';
  const title =
    opts.mode === 'create'
      ? `新建${kindLabel}`
      : schema
        ? `${schema}.${opts.name}`
        : (opts.name ?? kindLabel);

  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'routine-editor',
    title,
    connId,
    connName: conn.name,
    driver: conn.driver,
    database: dbName,
    schema,
    routineKind: opts.kind,
    routineName: opts.name ?? '',
    routineOID: opts.oid ?? '',
    routineMode: opts.mode,
    routineInitialPanel: opts.initialPanel ?? 'params',
    sql: '',
    sessionId,
    sessionStatus: 'connecting',
    tx: defaultTx(),
    executionMode: 'stream',
    page: 1,
    pageSize: 200,
  };
  store.addTab(tab);
  void ensureTabSession(tabId);
  return tabId;
}

/** 刷新或 WS 重连后，自动重新认领/重连所有非主动断开的页签（宽限期内同 ID 零感收养，超期或重启后无缝重建） */
export async function restoreTabsAfterReconnect(reclaimAll = true): Promise<void> {
  const tabs = useWorkbenchStore.getState().tabs;
  for (const t of tabs) {
    if (t.kind === 'text' || t.kind === 'compare' || t.kind === 'dba-monitor') continue;
    if (t.kind === 'er-diagram' && t.erDiagramId && !t.connId) continue;
    if (t.sessionStatus === 'disconnected') continue;
    if (reclaimAll || t.sessionStatus !== 'open') {
      await ensureTabSession(t.id, {
        forceReclaim: reclaimAll,
        silent: t.sessionStatus === 'open',
      });
    }
  }
}
