import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import { extractApiError, type ConnectionProfile } from '@/shared/api/types';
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
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'query',
    title: dbName ? `${conn.name} · ${dbName}` : conn.name,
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

/** 打开可视化设计表页签（新建表或编辑已有表） */
export function openTableDesignerTab(
  conn: ConnectionProfile,
  database: string,
  schema: string,
  tableName = '',
  mode: 'create' | 'alter' = tableName ? 'alter' : 'create',
): string {
  const tabId = newId('des');
  const sessionId = newId('sess');
  const dbName = database || conn.database || '';
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'table-designer',
    designerMode: mode,
    title: mode === 'create' ? `新建表 · ${dbName || conn.name}` : `设计 ${schema ? `${schema}.` : ''}${tableName}`,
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

/** 打开离线 ER 关系图页签 */
export function openERDiagramTab(
  conn: ConnectionProfile,
  database: string,
  schema = '',
): string {
  const tabId = newId('er');
  const sessionId = newId('sess');
  const dbName = database || conn.database || '';
  const tab: WorkbenchTab = {
    id: tabId,
    kind: 'er-diagram',
    title: `ER 图 · ${schema || dbName || conn.name}`,
    connId: conn.conn_id ?? '',
    connName: conn.name,
    driver: conn.driver,
    database: dbName,
    schema,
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

/** 打开一个不占数据库连接的纯文本/JSON/CSV/SQL 输出编辑器页签（方便剪贴板受限时自由全选复制或二次编辑） */
export function openTextOutputTab(
  title: string,
  content: string,
  format: 'json' | 'csv' | 'sql' | 'tsv' = 'json',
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
    if (t.sessionStatus === 'disconnected') continue;
    if (reclaimAll || t.sessionStatus !== 'open') {
      await ensureTabSession(t.id, {
        forceReclaim: reclaimAll,
        silent: t.sessionStatus === 'open',
      });
    }
  }
}
