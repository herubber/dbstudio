import { create } from 'zustand';
import type { Capabilities, ConnectionDraft, TxSnapshot } from '@/shared/api/types';
import type { HelpTopicId } from '@/features/help/helpTopics';

export type ThemeMode = 'dark' | 'light';
export type TabSessionStatus = 'disconnected' | 'connecting' | 'open' | 'failed';
export type TabKind =
  | 'query'
  | 'table-data'
  | 'text'
  | 'table-designer'
  | 'er-diagram'
  | 'compare'
  | 'dba-monitor'
  | 'routine-editor';

export interface WorkbenchTab {
  id: string;
  kind: TabKind;
  title: string;
  /** 用户通过双击或右键手动重命名后为 true，切库/切模式时不覆盖自定义标题 */
  customTitle?: boolean;
  connId: string;
  connName: string;
  driver: string;
  database: string;
  schema: string;
  tableName?: string;
  /** 设计表页签模式（create 新建表 / alter 编辑已有表） */
  designerMode?: 'create' | 'alter';
  /** 设计表打开时默认定位的子页签 */
  designerInitialTab?: 'columns' | 'indexes' | 'fks' | 'checks' | 'partition' | 'options' | 'ddl';
  /** 新建分区子表（PARTITION OF）快捷预设 */
  designerPartitionPreset?: {
    mode: 'child';
    parentSchema?: string;
    parentTable: string;
    strategy?: string;
  };
  /** 双向比对工作室初始模式（schema 结构比对 / data 数据比对） */
  compareMode?: 'schema' | 'data';
  /** DBA 运维仪表盘初始子页签 */
  dbaInitialTab?: 'activity' | 'users' | 'variables' | 'tasks';
  /** 纯文本导出/输出页签的格式标识（json / csv / sql / tsv） */
  textFormat?: 'json' | 'csv' | 'sql' | 'tsv' | 'md';
  /** 存储过程/函数专属编辑器元信息 */
  routineKind?: 'function' | 'procedure' | 'trigger';
  routineName?: string;
  routineOID?: string;
  routineMode?: 'create' | 'edit';
  routineInitialPanel?: 'params' | 'debug';
  /** 已保存 ER 关系图唯一 ID（存在时优先加载持久化快照并支持原地覆盖保存） */
  erDiagramId?: string;
  /** 新建专题 ER 图时是否以空白画布起手（不自动拉取整库全部表，方便从左侧树按需拖表组装） */
  erStartBlank?: boolean;
  sql: string;
  /** 服务端会话句柄（与 tab.id 解耦，支持刷新宽限期收养与断连保留草稿） */
  sessionId: string;
  sessionStatus: TabSessionStatus;
  sessionError?: string;
  serverVersion?: string;
  adoptedBanner?: boolean;
  capabilities?: Capabilities;
  tx: TxSnapshot;
  executionMode: 'stream' | 'page';
  page: number;
  pageSize: number;
}

export interface OpenedDatabaseEntry {
  key: string; // `${connId}::${database}`
  connId: string;
  database: string;
  sessionId: string;
  driver: string;
}

/** 左侧对象树最近一次点击/选中的节点上下文（供 Navicat 风格「新建查询」智能归属） */
export interface TreeSelectionContext {
  nodeKey: string;
  kind:
    | 'connection'
    | 'database'
    | 'schema'
    | 'folder'
    | 'table'
    | 'view'
    | 'column'
    | 'routine'
    | 'trigger'
    | 'er-diagram';
  connId: string;
  database?: string;
  schema?: string;
  updatedAt: number;
}

interface PersistedTabSnapshot {
  id: string;
  kind: TabKind;
  title: string;
  customTitle?: boolean;
  connId: string;
  connName: string;
  driver: string;
  database: string;
  schema: string;
  tableName?: string;
  /** 设计表页签模式（create 新建表 / alter 编辑已有表） */
  designerMode?: 'create' | 'alter';
  /** 设计表打开时默认定位的子页签 */
  designerInitialTab?: 'columns' | 'indexes' | 'fks' | 'checks' | 'partition' | 'options' | 'ddl';
  /** 新建分区子表（PARTITION OF）快捷预设 */
  designerPartitionPreset?: {
    mode: 'child';
    parentSchema?: string;
    parentTable: string;
    strategy?: string;
  };
  /** 双向比对工作室初始模式（schema 结构比对 / data 数据比对） */
  compareMode?: 'schema' | 'data';
  /** DBA 运维仪表盘初始子页签 */
  dbaInitialTab?: 'activity' | 'users' | 'variables' | 'tasks';
  /** 纯文本导出/输出页签的格式标识（json / csv / sql / tsv） */
  textFormat?: 'json' | 'csv' | 'sql' | 'tsv' | 'md';
  routineKind?: 'function' | 'procedure' | 'trigger';
  routineName?: string;
  routineOID?: string;
  routineMode?: 'create' | 'edit';
  routineInitialPanel?: 'params' | 'debug';
  erDiagramId?: string;
  sql: string;
  sessionId: string;
  wasDisconnected?: boolean;
}

const SNAPSHOT_KEY = 'dbstudio.tabs.v1';
const THEME_KEY = 'dbstudio.theme.v1';

export function defaultTx(): TxSnapshot {
  return { state: 'idle', autocommit: true, pending_ops: 0, savepoints: [] };
}

function loadSavedTheme(): ThemeMode {
  try {
    const v = window.localStorage.getItem(THEME_KEY);
    if (v === 'light' || v === 'dark') return v;
  } catch {
    // 忽略存储限制
  }
  return 'dark';
}

function loadSavedTabs(): { tabs: WorkbenchTab[]; activeTabId: string | null } {
  try {
    const raw = window.sessionStorage.getItem(SNAPSHOT_KEY);
    if (!raw) return { tabs: [], activeTabId: null };
    const parsed = JSON.parse(raw) as { activeTabId?: string | null; tabs?: PersistedTabSnapshot[] };
    const tabs: WorkbenchTab[] = (parsed.tabs ?? []).map((t) => ({
      ...t,
      sessionStatus: t.wasDisconnected ? 'disconnected' : 'connecting',
      tx: defaultTx(),
      executionMode: 'stream',
      page: 1,
      pageSize: 200,
    }));
    return { tabs, activeTabId: parsed.activeTabId ?? tabs[0]?.id ?? null };
  } catch {
    return { tabs: [], activeTabId: null };
  }
}

let saveSnapshotTimer: ReturnType<typeof setTimeout> | null = null;
let pendingSnapshotPayload: { tabs: WorkbenchTab[]; activeTabId: string | null } | null = null;

function flushTabSnapshotNow(tabs: WorkbenchTab[], activeTabId: string | null): void {
  try {
    const snapshots: PersistedTabSnapshot[] = tabs.map((t) => ({
      id: t.id,
      kind: t.kind,
      title: t.title,
      customTitle: t.customTitle,
      connId: t.connId,
      connName: t.connName,
      driver: t.driver,
      database: t.database,
      schema: t.schema,
      tableName: t.tableName,
      designerMode: t.designerMode,
      compareMode: t.compareMode,
      dbaInitialTab: t.dbaInitialTab,
      textFormat: t.textFormat,
      routineKind: t.routineKind,
      routineName: t.routineName,
      routineOID: t.routineOID,
      routineMode: t.routineMode,
      routineInitialPanel: t.routineInitialPanel,
      erDiagramId: t.erDiagramId,
      sql: t.sql,
      sessionId: t.sessionId,
      wasDisconnected: t.sessionStatus === 'disconnected',
    }));
    window.sessionStorage.setItem(SNAPSHOT_KEY, JSON.stringify({ activeTabId, tabs: snapshots }));
  } catch {
    // 忽略配额异常
  }
}

/**
 * 防抖落盘页签草稿到 sessionStorage：
 * 彻底消除 SQL 编辑器每次按键同步 JSON.stringify 全量页签带来的主线程卡顿，
 * 同时在页面刷新/关闭（beforeunload/pagehide）前强制立即刷盘，保证草稿零丢失。
 */
function saveTabSnapshot(tabs: WorkbenchTab[], activeTabId: string | null, immediate = false): void {
  if (immediate) {
    if (saveSnapshotTimer !== null) {
      clearTimeout(saveSnapshotTimer);
      saveSnapshotTimer = null;
    }
    pendingSnapshotPayload = null;
    flushTabSnapshotNow(tabs, activeTabId);
    return;
  }
  pendingSnapshotPayload = { tabs, activeTabId };
  if (saveSnapshotTimer !== null) {
    clearTimeout(saveSnapshotTimer);
  }
  saveSnapshotTimer = setTimeout(() => {
    saveSnapshotTimer = null;
    const payload = pendingSnapshotPayload;
    pendingSnapshotPayload = null;
    if (payload) {
      flushTabSnapshotNow(payload.tabs, payload.activeTabId);
    }
  }, 400);
}

if (typeof window !== 'undefined') {
  const flushOnUnload = () => {
    if (pendingSnapshotPayload) {
      const payload = pendingSnapshotPayload;
      pendingSnapshotPayload = null;
      if (saveSnapshotTimer !== null) {
        clearTimeout(saveSnapshotTimer);
        saveSnapshotTimer = null;
      }
      flushTabSnapshotNow(payload.tabs, payload.activeTabId);
    }
  };
  window.addEventListener('beforeunload', flushOnUnload);
  window.addEventListener('pagehide', flushOnUnload);
}

interface WorkbenchState {
  theme: ThemeMode;
  sidebarOpen: boolean;
  sidebarWidth: number;
  commandPaletteOpen: boolean;

  /** 连接级维护会话（打开连接列库时不占业务库）：connId -> maintenance sessionId */
  connMaintSessions: Record<string, string>;
  /** 数据库级已打开会话（Navicat 两级独立连接）：`${connId}::${db}` -> entry */
  openedDatabases: Record<string, OpenedDatabaseEntry>;
  /** 左侧对象树最近一次点击选中的上下文节点 */
  selectedTreeContext: TreeSelectionContext | null;
  /** 各已打开数据库的默认首 Schema 缓存（`${connId}::${db}` -> schemaName） */
  defaultSchemaByDbKey: Record<string, string>;

  tabs: WorkbenchTab[];
  activeTabId: string | null;

  /** 弹窗统一开关状态 */
  connDialogOpen: boolean;
  editingConnId: string | null;
  connDraftPrefill: ConnectionDraft | null;
  securityModalOpen: boolean;
  mcpGrantModal: { open: boolean; mode: 'grant' | 'paste'; requestId: string | null };
  historyDrawerOpen: boolean;
  jobDrawerOpen: boolean;
  aiDrawerOpen: boolean;
  helpDrawerOpen: boolean;
  helpTopicId: HelpTopicId | null;
  aiProviderModalOpen: boolean;
  aiPrefill: {
    nonce: number;
    mode: 'chat' | 'assist' | 'convert';
    prompt?: string;
    sql?: string;
    errorMessage?: string;
    dialect?: string;
    explainReport?: unknown;
  } | null;
  transferModal: {
    open: boolean;
    initialTab: 'export' | 'import' | 'backup' | 'restore' | 'transfer';
    connId?: string;
    database?: string;
    schema?: string;
    table?: string;
  };
  catalogRefreshNonce: number;
  erRefreshNonce: number;
  sourceViewer: { open: boolean; title: string; dialect: string; sql: string };

  setTheme: (theme: ThemeMode) => void;
  toggleTheme: () => void;
  toggleSidebar: () => void;
  setSidebarWidth: (w: number) => void;
  setCommandPaletteOpen: (open: boolean) => void;
  setHistoryDrawerOpen: (open: boolean) => void;
  setJobDrawerOpen: (open: boolean) => void;
  setAIDrawerOpen: (open: boolean) => void;
  openQuickHelp: (topicId?: HelpTopicId) => void;
  closeQuickHelp: () => void;
  setAIProviderModalOpen: (open: boolean) => void;
  openAIAssistantWith: (opts: {
    mode: 'chat' | 'assist' | 'convert';
    prompt?: string;
    sql?: string;
    errorMessage?: string;
    dialect?: string;
    explainReport?: unknown;
  }) => void;
  openTransferModal: (opts?: {
    initialTab?: 'export' | 'import' | 'backup' | 'restore' | 'transfer';
    connId?: string;
    database?: string;
    schema?: string;
    table?: string;
  }) => void;
  closeTransferModal: () => void;
  bumpCatalogRefresh: () => void;
  bumpERRefresh: () => void;

  setConnMaintSession: (connId: string, sessionId: string | null) => void;
  setOpenedDatabase: (entry: OpenedDatabaseEntry) => void;
  removeOpenedDatabase: (connId: string, database: string) => void;
  clearConnectionTreeState: (connId: string) => void;
  setSelectedTreeContext: (ctx: Omit<TreeSelectionContext, 'updatedAt'> | null) => void;
  setDefaultSchemaForDb: (dbKey: string, schema: string) => void;

  openConnectionDialog: (connId?: string | null) => void;
  openConnectionDialogWithDraft: (draft: ConnectionDraft) => void;
  closeConnectionDialog: () => void;
  setSecurityModalOpen: (open: boolean) => void;
  openMCPGrantModal: (opts: { mode: 'grant' | 'paste'; requestId?: string | null }) => void;
  closeMCPGrantModal: () => void;
  openSourceViewer: (title: string, dialect: string, sql: string) => void;
  closeSourceViewer: () => void;

  addTab: (tab: WorkbenchTab) => void;
  updateTab: (tabId: string, patch: Partial<WorkbenchTab>) => void;
  setActiveTab: (tabId: string | null) => void;
  closeTab: (tabId: string) => void;
  closeOtherTabs: (keepTabId: string) => void;
  closeAllTabs: () => void;
  /** 方案 A：断连/删库时保留页签与 SQL 草稿，仅将匹配作用域页签置为 disconnected */
  disconnectTabsByScope: (connId: string, database?: string) => void;
}

const initialTabs = loadSavedTabs();

export const useWorkbenchStore = create<WorkbenchState>((set, get) => ({
  theme: loadSavedTheme(),
  sidebarOpen: true,
  sidebarWidth: 280,
  commandPaletteOpen: false,

  connMaintSessions: {},
  openedDatabases: {},
  selectedTreeContext: null,
  defaultSchemaByDbKey: {},

  tabs: initialTabs.tabs,
  activeTabId: initialTabs.activeTabId,

  connDialogOpen: false,
  editingConnId: null,
  connDraftPrefill: null,
  securityModalOpen: false,
  mcpGrantModal: { open: false, mode: 'grant', requestId: null },
  historyDrawerOpen: false,
  jobDrawerOpen: false,
  aiDrawerOpen: false,
  helpDrawerOpen: false,
  helpTopicId: null,
  aiProviderModalOpen: false,
  aiPrefill: null,
  transferModal: { open: false, initialTab: 'export' },
  catalogRefreshNonce: 0,
  erRefreshNonce: 0,
  sourceViewer: { open: false, title: '', dialect: 'sql', sql: '' },

  setTheme: (theme) => {
    try {
      window.localStorage.setItem(THEME_KEY, theme);
    } catch {
      // ignore
    }
    document.documentElement.setAttribute('data-theme', theme);
    set({ theme });
  },
  toggleTheme: () => {
    const next = get().theme === 'dark' ? 'light' : 'dark';
    get().setTheme(next);
  },
  toggleSidebar: () => set((s) => ({ sidebarOpen: !s.sidebarOpen })),
  setSidebarWidth: (w) => set({ sidebarWidth: Math.max(200, Math.min(520, w)) }),
  setCommandPaletteOpen: (open) => set({ commandPaletteOpen: open }),
  setHistoryDrawerOpen: (open) =>
    set((s) => ({
      historyDrawerOpen: open,
      jobDrawerOpen: open ? false : s.jobDrawerOpen,
      aiDrawerOpen: open ? false : s.aiDrawerOpen,
      helpDrawerOpen: open ? false : s.helpDrawerOpen,
    })),
  setJobDrawerOpen: (open) =>
    set((s) => ({
      jobDrawerOpen: open,
      historyDrawerOpen: open ? false : s.historyDrawerOpen,
      aiDrawerOpen: open ? false : s.aiDrawerOpen,
      helpDrawerOpen: open ? false : s.helpDrawerOpen,
    })),
  setAIDrawerOpen: (open) =>
    set((s) => ({
      aiDrawerOpen: open,
      historyDrawerOpen: open ? false : s.historyDrawerOpen,
      jobDrawerOpen: open ? false : s.jobDrawerOpen,
      helpDrawerOpen: open ? false : s.helpDrawerOpen,
    })),
  openQuickHelp: (topicId) =>
    set((s) => ({
      helpDrawerOpen: true,
      helpTopicId: topicId ?? s.helpTopicId ?? 'compare-temporal-tz',
      historyDrawerOpen: false,
      jobDrawerOpen: false,
      aiDrawerOpen: false,
    })),
  closeQuickHelp: () => set({ helpDrawerOpen: false }),
  setAIProviderModalOpen: (open) => set({ aiProviderModalOpen: open }),
  openAIAssistantWith: (opts) =>
    set({
      aiDrawerOpen: true,
      historyDrawerOpen: false,
      jobDrawerOpen: false,
      helpDrawerOpen: false,
      aiPrefill: { nonce: Date.now(), ...opts },
    }),
  openTransferModal: (opts = {}) =>
    set({
      transferModal: {
        open: true,
        initialTab: opts.initialTab ?? 'export',
        connId: opts.connId,
        database: opts.database,
        schema: opts.schema,
        table: opts.table,
      },
    }),
  closeTransferModal: () =>
    set((s) => ({ transferModal: { ...s.transferModal, open: false } })),
  bumpCatalogRefresh: () => set((s) => ({ catalogRefreshNonce: s.catalogRefreshNonce + 1 })),
  bumpERRefresh: () => set((s) => ({ erRefreshNonce: s.erRefreshNonce + 1 })),

  setConnMaintSession: (connId, sessionId) =>
    set((s) => {
      const next = { ...s.connMaintSessions };
      if (!sessionId) delete next[connId];
      else next[connId] = sessionId;
      return { connMaintSessions: next };
    }),

  setOpenedDatabase: (entry) =>
    set((s) => ({
      openedDatabases: { ...s.openedDatabases, [entry.key]: entry },
    })),

  removeOpenedDatabase: (connId, database) =>
    set((s) => {
      const next = { ...s.openedDatabases };
      delete next[`${connId}::${database}`];
      return { openedDatabases: next };
    }),

  clearConnectionTreeState: (connId) =>
    set((s) => {
      const maint = { ...s.connMaintSessions };
      delete maint[connId];
      const dbs: Record<string, OpenedDatabaseEntry> = {};
      for (const [k, v] of Object.entries(s.openedDatabases)) {
        if (v.connId !== connId) dbs[k] = v;
      }
      return { connMaintSessions: maint, openedDatabases: dbs };
    }),

  setSelectedTreeContext: (ctx) =>
    set({
      selectedTreeContext: ctx ? { ...ctx, updatedAt: Date.now() } : null,
    }),

  setDefaultSchemaForDb: (dbKey, schema) =>
    set((s) => {
      if (s.defaultSchemaByDbKey[dbKey] === schema) return s;
      return { defaultSchemaByDbKey: { ...s.defaultSchemaByDbKey, [dbKey]: schema } };
    }),

  openConnectionDialog: (connId = null) =>
    set({ connDialogOpen: true, editingConnId: connId, connDraftPrefill: null }),
  openConnectionDialogWithDraft: (draft) =>
    set({ connDialogOpen: true, editingConnId: null, connDraftPrefill: draft }),
  closeConnectionDialog: () =>
    set({ connDialogOpen: false, editingConnId: null, connDraftPrefill: null }),
  setSecurityModalOpen: (open) => set({ securityModalOpen: open }),
  openMCPGrantModal: (opts) =>
    set({ mcpGrantModal: { open: true, mode: opts.mode, requestId: opts.requestId ?? null } }),
  closeMCPGrantModal: () =>
    set({ mcpGrantModal: { open: false, mode: 'grant', requestId: null } }),

  openSourceViewer: (title, dialect, sql) =>
    set({ sourceViewer: { open: true, title, dialect, sql } }),
  closeSourceViewer: () =>
    set((s) => ({ sourceViewer: { ...s.sourceViewer, open: false } })),

  addTab: (tab) =>
    set((s) => {
      const tabs = [...s.tabs, tab];
      saveTabSnapshot(tabs, tab.id, true);
      return { tabs, activeTabId: tab.id };
    }),

  updateTab: (tabId, patch) =>
    set((s) => {
      const tabs = s.tabs.map((t) => (t.id === tabId ? { ...t, ...patch } : t));
      // 仅修改 sql 草稿时走防抖写 sessionStorage，显著提升打字流畅度；结构性变化立即落盘
      const isSqlOnly = Object.keys(patch).length === 1 && 'sql' in patch;
      saveTabSnapshot(tabs, s.activeTabId, !isSqlOnly);
      return { tabs };
    }),

  setActiveTab: (tabId) =>
    set((s) => {
      saveTabSnapshot(s.tabs, tabId, true);
      return { activeTabId: tabId };
    }),

  closeTab: (tabId) =>
    set((s) => {
      const idx = s.tabs.findIndex((t) => t.id === tabId);
      const tabs = s.tabs.filter((t) => t.id !== tabId);
      let activeTabId = s.activeTabId;
      if (activeTabId === tabId) {
        activeTabId = tabs[Math.min(idx, tabs.length - 1)]?.id ?? null;
      }
      saveTabSnapshot(tabs, activeTabId, true);
      return { tabs, activeTabId };
    }),

  closeOtherTabs: (keepTabId) =>
    set((s) => {
      const tabs = s.tabs.filter((t) => t.id === keepTabId);
      saveTabSnapshot(tabs, keepTabId, true);
      return { tabs, activeTabId: keepTabId };
    }),

  closeAllTabs: () => {
    saveTabSnapshot([], null, true);
    set({ tabs: [], activeTabId: null });
  },

  disconnectTabsByScope: (connId, database) =>
    set((s) => {
      const tabs = s.tabs.map((t) => {
        if (t.connId !== connId) return t;
        if (database && t.database.toLowerCase() !== database.toLowerCase()) return t;
        return {
          ...t,
          sessionStatus: 'disconnected' as const,
          sessionError: undefined,
          adoptedBanner: false,
          tx: defaultTx(),
        };
      });
      saveTabSnapshot(tabs, s.activeTabId);
      return { tabs };
    }),
}));
