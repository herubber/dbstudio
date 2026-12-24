import { useEffect, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  AlertCircle,
  ArrowUpDown,
  BookOpen,
  CheckCircle2,
  Copy,
  Database,
  Download,
  FileCode2,
  Filter,
  Folder,
  FolderOpen,
  GitFork,
  ListTree,
  Loader2,
  Play,
  PlugZap,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldAlert,
  Sparkles,
  Square,
  StepForward,
  TerminalSquare,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type SplitStatementItem } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { getActiveResultSet, tabRuntime, useTabRuntime, type QuerySummaryRow } from '@/entities/query/tabRuntimeStore';
import { ensureTabSession, openTextOutputTab } from '@/features/connections/sessionActions';
import { downloadTextFile, isNumericNativeType } from '@/features/result-grid/cellFormat';
import { quoteIdentifierAuto, resolveQuoteDialectInfo } from './sqlQuote';
import { ResultGrid } from '@/features/result-grid/ResultGrid';
import { ExplainPanel } from '@/features/dba/ExplainPanel';
import {
  exportSingleSummaryAsJSON,
  exportSummaryAsCSV,
  exportSummaryAsJSON,
  exportSummaryAsMarkdown,
} from './summaryExport';
import { ParamPromptDialog } from './ParamPromptDialog';
import { SqlEditor, type EditorSelectionSnapshot, type SqlEditorHandle } from './SqlEditor';
import { DialectReferenceDrawer } from './DialectReferenceDrawer';
import {
  fetchDialectKnowledge,
  fetchEditorContext,
  getCachedDialectKnowledge,
  getCachedEditorContext,
  type EditorContextSnapshot,
  type EvaluatedDialectPack,
} from './dialectKnowledge';
import { formatSQLText } from './sqlFormatter';
import { useEditorSelectionStore } from './editorSelectionStore';
import { AdoptedTxBanner, TxToolbar } from './TxToolbar';
import {
  cancelActiveQueryInTab,
  executePagedInTab,
  formatElapsedSec,
  formatMessagesAsText,
  prepareStatementsForRun,
  refreshSingleResultSetInTab,
  runStatementsInTab,
  useWSConnectionStore,
} from './wsQueryBridge';

interface QueryWorkspaceProps {
  tab: WorkbenchTab;
}

/**
 * 单个查询 / 表数据页签工作区：
 * - 顶栏：连接与数据库原地切换 (rebind) / 流式与分页模式切换 / 运行 / 运行当前语句 / 驱动级真取消 / 显式事务条
 * - 断连保草稿横幅（「已断开 · 重新连接」）+ 刷新宽限期收养未提交事务横幅
 * - 上下可拖拽分屏：上 CodeMirror 6 SQL 编辑器，下 结果网格 / Navicat 摘要 / 消息日志三页签
 */
export function QueryWorkspace({ tab }: QueryWorkspaceProps) {
  const queryClient = useQueryClient();
  const theme = useWorkbenchStore((s) => s.theme);
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const openAIAssistantWith = useWorkbenchStore((s) => s.openAIAssistantWith);
  const wsStatus = useWSConnectionStore((s) => s.status);
  const wsHasEverConnected = useWSConnectionStore((s) => s.hasEverConnected);
  const rt = useTabRuntime(tab.id);

  // 本地 .sql 文件导入与 Ctrl+S 保存/导出弹窗状态
  const sqlFileInputRef = useRef<HTMLInputElement | null>(null);
  const [saveSqlModal, setSaveSqlModal] = useState<{
    open: boolean;
    title: string;
    category: string;
    description: string;
    saving: boolean;
  }>({ open: false, title: '', category: '', description: '', saving: false });

  // 表数据页签（tab.kind === 'table-data'）快捷筛选 / 排序条状态
  const [quickFilterCol, setQuickFilterCol] = useState('');
  const [quickFilterOp, setQuickFilterOp] = useState<
    '=' | '!=' | 'LIKE' | '>' | '>=' | '<' | '<=' | 'IN' | 'IS NULL' | 'IS NOT NULL'
  >('=');
  const [quickFilterVal, setQuickFilterVal] = useState('');
  const [quickWhere, setQuickWhere] = useState('');
  const [quickSortCol, setQuickSortCol] = useState('');
  const [quickSortDir, setQuickSortDir] = useState<'ASC' | 'DESC'>('ASC');
  const [quickLimit, setQuickLimit] = useState<number>(200);

  const [splitRatio, setSplitRatio] = useState(tab.kind === 'table-data' ? 0.24 : 0.44);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const selectionRef = useRef<EditorSelectionSnapshot>({
    cursorUtf16: 0,
    cursorBytes: 0,
    selectedText: '',
    selectedLength: 0,
    line: 1,
    col: 1,
  });

  // 命名参数弹窗状态
  const [paramPrompt, setParamPrompt] = useState<{
    names: string[];
    statements: SplitStatementItem[];
  } | null>(null);
  const [lastParamValues, setLastParamValues] = useState<Record<string, string>>({});
  const [rebinding, setRebinding] = useState(false);
  const [switchingSchema, setSwitchingSchema] = useState(false);
  const [explainBusy, setExplainBusy] = useState(false);
  const [explainAnalyze, setExplainAnalyze] = useState(false);
  const [summaryErrorsOnly, setSummaryErrorsOnly] = useState(false);
  const [summaryExportOpen, setSummaryExportOpen] = useState(false);
  const [summaryIncludeResults, setSummaryIncludeResults] = useState(true);

  // 编辑器智能编写增强状态：方言知识包、会话活体自省上下文、速查抽屉与诊断开关
  const editorRef = useRef<SqlEditorHandle | null>(null);
  const [knowledgePack, setKnowledgePack] = useState<EvaluatedDialectPack | null>(() =>
    getCachedDialectKnowledge(tab.driver, tab.serverVersion || ''),
  );
  const [editorCtx, setEditorCtx] = useState<EditorContextSnapshot | null>(() =>
    getCachedEditorContext(tab.sessionId, tab.schema),
  );
  const [refDrawerOpen, setRefDrawerOpen] = useState(false);
  const [lintEnabled, setLintEnabled] = useState(true);
  const [diagSummary, setDiagSummary] = useState({ errors: 0, warnings: 0, infos: 0 });
  const [refreshingCtx, setRefreshingCtx] = useState(false);

  // 1) 加载并缓存当前方言的离线全量知识包（结合精确 serverVersion 做版本门控评估）
  useEffect(() => {
    let cancelled = false;
    const ver = editorCtx?.server_version || tab.serverVersion || '';
    void fetchDialectKnowledge(tab.driver, ver).then((pack) => {
      if (!cancelled && pack) {
        setKnowledgePack(pack);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [tab.driver, tab.serverVersion, editorCtx?.server_version]);

  // 2) 会话就绪或切库后异步拉取一次活体自省快照（扩展函数/精确关键字/存储过程签名/外键边）
  useEffect(() => {
    if (tab.sessionStatus !== 'open' || !tab.sessionId) return;
    let cancelled = false;
    void fetchEditorContext(tab.sessionId, tab.schema, false).then((ctx) => {
      if (!cancelled && ctx) {
        setEditorCtx(ctx);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [tab.sessionId, tab.sessionStatus, tab.database, tab.schema]);

  const handleRefreshEditorContext = async () => {
    if (tab.sessionStatus !== 'open' || !tab.sessionId || refreshingCtx) return;
    setRefreshingCtx(true);
    try {
      const ctx = await fetchEditorContext(tab.sessionId, tab.schema, true);
      if (ctx) {
        setEditorCtx(ctx);
        toast.success(
          `元数据已刷新（${ctx.tables_count} 张表 · ${ctx.live_functions.length} 活体函数 · ${ctx.foreign_keys.length} 条外键）`,
        );
      }
    } finally {
      setRefreshingCtx(false);
    }
  };

  // 读取全局方言规格缓存，判断当前方言是否支持 Schema 以及驱动拖拽自动引号规则
  const dialectsQuery = useQuery({
    queryKey: ['dialects'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/dialects');
      if (error || !data) throw new Error(extractApiError(error));
      return data.dialects;
    },
    staleTime: Infinity,
  });
  const dialectSpec = dialectsQuery.data?.find((d) => d.id === tab.driver) ?? null;
  const supportsSchema = dialectSpec?.supports_schema ?? false;

  // 查询当前会话可用数据库列表，供顶部库切换下拉使用
  const dbListQuery = useQuery({
    queryKey: ['tab-databases', tab.sessionId, tab.sessionStatus],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/databases', {
        params: { path: { session_id: tab.sessionId } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data.databases;
    },
    enabled: tab.sessionStatus === 'open' && tab.driver !== 'sqlite',
    staleTime: 60_000,
  });

  // 多 Schema 方言（PG/Kingbase/Oracle/DM/MSSQL 等）拉取当前数据库下全部用户模式
  const schemaListQuery = useQuery({
    queryKey: ['tab-schemas', tab.sessionId, tab.database, tab.sessionStatus],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/schemas', {
        params: { path: { session_id: tab.sessionId } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data.schemas;
    },
    enabled: tab.sessionStatus === 'open' && supportsSchema,
    staleTime: 60_000,
  });

  // 在当前查询工作区激活时，全局拦截 Ctrl+R / Cmd+R（兼容 Navicat 习惯运行 SQL，同时防止浏览器刷新重置左侧对象树）
  const triggerRunRef = useRef<(mode: 'all' | 'current') => void>(() => {});

  // 针对表数据预览页签（双击对象树表打开）：首次建连完成后自动执行一次预览查询
  const autoRanRef = useRef(false);
  useEffect(() => {
    if (tab.kind !== 'table-data' || autoRanRef.current) return;
    autoRanRef.current = true;
    void (async () => {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      try {
        const stmts = await prepareStatementsForRun(tab.driver, tab.sql, { mode: 'all' });
        await runStatementsInTab(tab.id, stmts);
      } catch (e) {
        toast.error('打开表数据失败', extractApiError(e));
      }
    })();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab.id]);

  // 同步防重入锁：覆盖 /api/v1/query/split 异步切分空窗期，杜绝快捷键冒泡或手抖双击导致同一条 DML 连跑两次
  const runInFlightRef = useRef(false);

  const triggerRun = async (mode: 'all' | 'current') => {
    if (rt.running || runInFlightRef.current) return;
    if (tab.sessionStatus === 'disconnected') {
      toast.warning('当前页签已断开连接', '请先点击「重新连接」后再运行 SQL');
      return;
    }
    runInFlightRef.current = true;
    try {
      const stmts = await prepareStatementsForRun(tab.driver, tab.sql, {
        selectedSQL: mode === 'all' ? selectionRef.current.selectedText : undefined,
        cursorPos: selectionRef.current.cursorBytes,
        mode,
      });
      if (stmts.length === 0) {
        toast.info('没有可执行的 SQL 语句');
        return;
      }

      // 汇总去重命名参数
      const paramSet = new Set<string>();
      for (const s of stmts) {
        for (const p of s.params) paramSet.add(p);
      }
      if (paramSet.size > 0) {
        setParamPrompt({ names: Array.from(paramSet), statements: stmts });
        return;
      }

      await runStatementsInTab(tab.id, stmts);
    } catch (err) {
      toast.error('语句解析失败', extractApiError(err));
    } finally {
      runInFlightRef.current = false;
    }
  };

  triggerRunRef.current = (mode) => {
    void triggerRun(mode);
  };

  const openSaveSqlModalRef = useRef<() => void>(() => {});
  openSaveSqlModalRef.current = () => {
    setSaveSqlModal({
      open: true,
      title: tab.title.replace(/\.sql$/i, '').trim() || '未命名查询',
      category: tab.database || '',
      description: '',
      saving: false,
    });
  };

  useEffect(() => {
    const onGlobalKeyDown = (e: KeyboardEvent) => {
      // 1) 若 CodeMirror 编辑器已消费 Mod-r（e.defaultPrevented === true），绝不二次触发！
      // 2) 仅当前激活的查询页签响应全局快捷键，防止多页签并发触发
      if (e.defaultPrevented) return;
      if (useWorkbenchStore.getState().activeTabId !== tab.id) return;
      const lowerKey = e.key.toLowerCase();
      if ((e.ctrlKey || e.metaKey) && !e.altKey && lowerKey === 's') {
        e.preventDefault();
        openSaveSqlModalRef.current();
        return;
      }
      if ((e.ctrlKey || e.metaKey) && !e.altKey && lowerKey === 'r') {
        const tag = (e.target as HTMLElement | null)?.tagName;
        if (tag === 'INPUT' || tag === 'TEXTAREA') return;
        e.preventDefault();
        triggerRunRef.current(e.shiftKey ? 'current' : 'all');
      }
    };
    window.addEventListener('keydown', onGlobalKeyDown);
    return () => window.removeEventListener('keydown', onGlobalKeyDown);
  }, [tab.id]);

  /** 从本地磁盘导入 .sql 文件到当前查询编辑器 */
  const handlePickSqlFile = async (file: File | null) => {
    if (!file) return;
    try {
      const content = await file.text();
      if (tab.sql.trim() && tab.sql.trim() !== content.trim()) {
        const ok = await confirmAction({
          title: '导入本地 SQL 文件',
          message: `当前页签已有 SQL 内容，导入「${file.name}」将覆盖当前编辑器内容，是否继续？`,
          confirmText: '覆盖导入',
        });
        if (!ok) return;
      }
      const nextTitle = file.name.replace(/\.(sql|txt)$/i, '') || file.name;
      updateTab(tab.id, {
        sql: content,
        ...(tab.customTitle ? {} : { title: nextTitle, customTitle: true }),
      });
      toast.success(`已导入 ${file.name}（${content.length} 字符）`);
    } catch (err) {
      toast.error('读取 SQL 文件失败', extractApiError(err));
    }
  };

  /** 将当前 SQL 保存到常用收藏片段（后端 SQLite 持久化） */
  const handleSaveAsSnippet = async () => {
    if (!tab.sql.trim()) {
      toast.warning('当前编辑器 SQL 为空，无法保存');
      return;
    }
    const title = saveSqlModal.title.trim();
    if (!title) {
      toast.warning('请输入保存名称');
      return;
    }
    setSaveSqlModal((prev) => ({ ...prev, saving: true }));
    try {
      const { error } = await apiClient.POST('/api/v1/snippets', {
        body: {
          title,
          sql: tab.sql,
          dialect: tab.driver || undefined,
          category: saveSqlModal.category.trim() || undefined,
          description: saveSqlModal.description.trim() || undefined,
        },
      });
      if (error) {
        toast.error('保存到收藏片段失败', extractApiError(error));
        return;
      }
      void queryClient.invalidateQueries({ queryKey: ['snippets'] });
      updateTab(tab.id, { title, customTitle: true });
      setSaveSqlModal((prev) => ({ ...prev, open: false }));
      toast.success(`已收藏 SQL 片段「${title}」`, '可在顶部「历史 / 收藏」中随时检索复用');
    } finally {
      setSaveSqlModal((prev) => ({ ...prev, saving: false }));
    }
  };

  /** 将当前 SQL 导出下载为本地 .sql 文件 */
  const handleDownloadSqlFile = (customName?: string) => {
    const rawName = (customName || tab.title || 'query').trim().replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
    const filename = rawName.toLowerCase().endsWith('.sql') ? rawName : `${rawName}.sql`;
    downloadTextFile(filename, tab.sql, 'application/sql;charset=utf-8');
    setSaveSqlModal((prev) => ({ ...prev, open: false }));
    toast.success(`已导出 SQL 脚本 (${filename})`);
  };

  // ---- 表数据页签快捷筛选 / 排序条逻辑 ----
  const activeTableCols = getActiveResultSet(rt)?.columns ?? [];

  const formatQuickFilterLiteral = (rawVal: string, colName: string): string => {
    const colMeta = activeTableCols.find((c) => c.name === colName);
    const trimmed = rawVal.trim();
    if (isNumericNativeType(colMeta?.native_type) && /^-?\d+(\.\d+)?$/.test(trimmed)) {
      return trimmed;
    }
    return `'${rawVal.replace(/'/g, "''")}'`;
  };

  /** 把快捷列+运算符+值拼成一个规范 SQL 条件追加到 WHERE 输入框 */
  const handleAppendQuickCondition = () => {
    const col = quickFilterCol || activeTableCols[0]?.name || '';
    if (!col) {
      toast.warning('请先选择筛选列');
      return;
    }
    const qInfo = resolveQuoteDialectInfo(tab.driver, knowledgePack, dialectSpec);
    const qCol = quoteIdentifierAuto(col, qInfo);
    let expr = '';
    if (quickFilterOp === 'IS NULL' || quickFilterOp === 'IS NOT NULL') {
      expr = `${qCol} ${quickFilterOp}`;
    } else if (quickFilterOp === 'IN') {
      const parts = quickFilterVal
        .split(/[,，\n]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      if (parts.length === 0) {
        toast.warning('请输入逗号分隔的 IN 值列表');
        return;
      }
      expr = `${qCol} IN (${parts.map((p) => formatQuickFilterLiteral(p, col)).join(', ')})`;
    } else if (quickFilterOp === 'LIKE') {
      const pattern = quickFilterVal.includes('%') || quickFilterVal.includes('_')
        ? quickFilterVal
        : `%${quickFilterVal}%`;
      expr = `${qCol} LIKE '${pattern.replace(/'/g, "''")}'`;
    } else {
      if (quickFilterVal === '') {
        toast.warning('请输入筛选值');
        return;
      }
      expr = `${qCol} ${quickFilterOp} ${formatQuickFilterLiteral(quickFilterVal, col)}`;
    }
    setQuickWhere((prev) => (prev.trim() ? `${prev.trim()} AND ${expr}` : expr));
    setQuickFilterVal('');
  };

  /** 依据当前筛选/排序/LIMIT 合成方言规范 SELECT SQL 并立即执行 */
  const runTableQuickFilter = async (opts?: {
    where?: string;
    sortCol?: string;
    sortDir?: 'ASC' | 'DESC';
    limit?: number;
  }) => {
    if (!tab.tableName || rt.running || runInFlightRef.current) return;
    if (tab.sessionStatus === 'disconnected') {
      toast.warning('当前页签已断开连接', '请先点击「重新连接」后再筛选');
      return;
    }
    const whereText = (opts?.where ?? quickWhere).trim();
    const sortCol = (opts?.sortCol ?? quickSortCol).trim();
    const sortDir = opts?.sortDir ?? quickSortDir;
    const limitVal = Math.max(1, opts?.limit ?? quickLimit);

    const qInfo = resolveQuoteDialectInfo(tab.driver, knowledgePack, dialectSpec);
    const q = (ident: string) => quoteIdentifierAuto(ident, qInfo);
    const qualifiedTbl = tab.schema ? `${q(tab.schema)}.${q(tab.tableName)}` : q(tab.tableName);
    const wherePart = whereText ? ` WHERE ${whereText}` : '';
    const orderPart = sortCol ? ` ORDER BY ${q(sortCol)} ${sortDir}` : '';
    const driverLower = tab.driver.toLowerCase();

    let nextSQL = '';
    if (driverLower === 'sqlserver' || driverLower === 'mssql') {
      nextSQL = `SELECT TOP ${limitVal} * FROM ${qualifiedTbl}${wherePart}${orderPart}`;
    } else if (driverLower === 'oracle') {
      nextSQL = `SELECT * FROM ${qualifiedTbl}${wherePart}${orderPart} FETCH FIRST ${limitVal} ROWS ONLY`;
    } else {
      nextSQL = `SELECT * FROM ${qualifiedTbl}${wherePart}${orderPart} LIMIT ${limitVal}`;
    }

    updateTab(tab.id, { sql: nextSQL });
    runInFlightRef.current = true;
    try {
      const stmts = await prepareStatementsForRun(tab.driver, nextSQL, { mode: 'all' });
      if (stmts.length > 0) {
        await runStatementsInTab(tab.id, stmts);
      }
    } catch (err) {
      toast.error('快捷筛选执行失败', extractApiError(err));
    } finally {
      runInFlightRef.current = false;
    }
  };

  const handleRebindDatabase = async (nextDB: string) => {
    if (!nextDB || nextDB === tab.database || tab.sessionStatus !== 'open') return;
    setRebinding(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/sessions/{session_id}/rebind', {
        params: { path: { session_id: tab.sessionId } },
        body: { database: nextDB },
      });
      if (error || !data) {
        toast.error('切换数据库失败', extractApiError(error));
        return;
      }
      updateTab(tab.id, {
        database: data.database,
        schema: data.schema || '',
        tx: data.tx,
        title: tab.kind === 'query' && !tab.customTitle ? `${tab.connName} · ${data.database}` : tab.title,
      });
      toast.success(`已切换至数据库 ${data.database}`);
    } finally {
      setRebinding(false);
    }
  };

  const handleSwitchSchema = async (nextSchema: string) => {
    if (nextSchema === tab.schema || tab.sessionStatus !== 'open' || switchingSchema) return;
    setSwitchingSchema(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/sessions/{session_id}/schema', {
        params: { path: { session_id: tab.sessionId } },
        body: { schema: nextSchema },
      });
      if (error || !data) {
        toast.error('切换模式失败', extractApiError(error));
        return;
      }
      const resolvedSchema = data.schema ?? nextSchema;
      const scopeLabel = [tab.database, resolvedSchema].filter(Boolean).join('.');
      updateTab(tab.id, {
        schema: resolvedSchema,
        tx: data.tx,
        title:
          tab.kind === 'query' && !tab.customTitle && scopeLabel
            ? `${tab.connName} · ${scopeLabel}`
            : tab.title,
      });
      toast.success(resolvedSchema ? `已切换默认模式至 ${resolvedSchema}` : '已重置为默认模式');
    } finally {
      setSwitchingSchema(false);
    }
  };

  const handleStartSplitDrag = (e: React.MouseEvent) => {
    e.preventDefault();
    const el = containerRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    const onMove = (ev: MouseEvent) => {
      const ratio = (ev.clientY - rect.top) / rect.height;
      setSplitRatio(Math.max(0.15, Math.min(0.82, ratio)));
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  const handleRefreshLastQuery = () => {
    const activeRS = getActiveResultSet(rt);
    if (activeRS && activeRS.sql.trim()) {
      void refreshSingleResultSetInTab(tab.id, activeRS.id, activeRS.sql, lastParamValues);
      return;
    }
    const sqlToRun = tab.sql;
    if (!sqlToRun.trim()) return;
    if (tab.executionMode === 'page') {
      void executePagedInTab(tab.id, sqlToRun, tab.page, tab.pageSize, lastParamValues);
    } else {
      void (async () => {
        const stmts = await prepareStatementsForRun(tab.driver, sqlToRun, { mode: 'all' });
        await runStatementsInTab(tab.id, stmts, lastParamValues);
      })();
    }
  };

  const handleFormatSQL = () => {
    if (!tab.sql.trim()) return;
    const formatted = formatSQLText(tab.sql);
    updateTab(tab.id, { sql: formatted });
    toast.success('已完成 SQL 格式化排版');
  };

  /** 摘要页签统一导出（支持 JSON / Markdown / CSV × 复制 / 编辑器 / 下载，含可选各结果集行数据） */
  const handleSummaryExport = async (
    fmt: 'json' | 'md' | 'csv',
    dest: 'clipboard' | 'editor' | 'download',
    includeResults = summaryIncludeResults,
  ) => {
    setSummaryExportOpen(false);
    const list = summaryErrorsOnly
      ? rt.summaries.filter((s) => s.status === 'error')
      : rt.summaries;
    if (list.length === 0) {
      toast.info('当前没有可导出的执行摘要');
      return;
    }

    const ctx = {
      connectionName: tab.connName || tab.driver,
      database: tab.database || '',
      dialect: tab.driver,
      batchMeta: rt.batchMeta,
      summaries: list,
      resultSets: rt.resultSets,
    };
    const maxRows = dest === 'download' ? 20_000 : fmt === 'md' ? 200 : 1_000;

    let content = '';
    let ext = fmt;
    let mime = 'text/plain;charset=utf-8';
    let textFmt: 'json' | 'csv' | undefined;
    let truncatedCount = 0;

    if (fmt === 'json') {
      const res = exportSummaryAsJSON(ctx, { includeResults, maxRowsPerResult: maxRows });
      content = res.text;
      truncatedCount = res.truncatedCount;
      ext = 'json';
      mime = 'application/json;charset=utf-8';
      textFmt = 'json';
    } else if (fmt === 'md') {
      const res = exportSummaryAsMarkdown(ctx, { includeResults, maxRowsPerResult: maxRows });
      content = res.text;
      truncatedCount = res.truncatedCount;
      ext = 'md';
      mime = 'text/markdown;charset=utf-8';
      textFmt = undefined;
    } else {
      content = exportSummaryAsCSV(list);
      ext = 'csv';
      mime = 'text/csv;charset=utf-8';
      textFmt = 'csv';
    }

    const baseName = `${(tab.database || tab.connName || 'query').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_')}_summary`;
    const scopeLabel = includeResults && fmt !== 'csv' ? '摘要与结果集' : '执行摘要';
    const truncHint = truncatedCount > 0 ? `（${truncatedCount} 个大结果集已按前 ${maxRows} 行截断）` : undefined;

    if (dest === 'download') {
      downloadTextFile(`${baseName}.${ext}`, content, mime);
      toast.success(`已下载 ${scopeLabel} (${baseName}.${ext})`, truncHint);
      return;
    }
    if (dest === 'editor') {
      openTextOutputTab(`${baseName}.${ext}`, content, textFmt);
      toast.success(`已将 ${scopeLabel} 打开到新编辑器页签`, truncHint);
      return;
    }
    const ok = await safeCopyText(content);
    if (ok) {
      toast.success(`已复制 ${scopeLabel} (${fmt.toUpperCase()}) 到剪贴板`, truncHint);
    } else {
      openTextOutputTab(`${baseName}.${ext}`, content, textFmt);
      toast.warning(
        '浏览器限制自动写入剪贴板',
        `已自动将 ${scopeLabel} 打开在编辑器页签中，按 Ctrl+A / Ctrl+C 即可复制`,
      );
    }
  };

  /** 复制单条摘要记录及其对应结果集 JSON */
  const handleCopySingleSummary = async (s: QuerySummaryRow, index: number) => {
    const rs = s.resultSetId ? rt.resultSets.find((r) => r.id === s.resultSetId) : undefined;
    const { text, truncated } = exportSingleSummaryAsJSON(s, index, rs, 1_000);
    const ok = await safeCopyText(text);
    const label = rs ? `第 ${index} 条查询与结果 ${rs.index} JSON` : `第 ${index} 条摘要 JSON`;
    if (ok) {
      toast.success(`已复制 ${label}`, truncated ? '大结果集已按前 1,000 行截断' : undefined);
    } else {
      openTextOutputTab(`query_${index}.json`, text, 'json');
      toast.warning('当前环境限制写入剪贴板', '已为您在编辑器页签中打开 JSON');
    }
  };

  const handleExplainSQL = async () => {
    if (explainBusy) return;
    const sqlText = (selectionRef.current.selectedText || tab.sql).trim();
    if (!sqlText) {
      toast.info('请先输入或选中要分析执行计划的 SQL');
      return;
    }
    const sid = await ensureTabSession(tab.id);
    if (!sid) return;
    setExplainBusy(true);
    tabRuntime.update(tab.id, (prev) => ({ ...prev, activeBottomTab: 'explain' }));
    try {
      const { data, error } = await apiClient.POST('/api/v1/dba/explain', {
        body: {
          session_id: sid,
          sql: sqlText,
          analyze: explainAnalyze,
        },
      });
      if (error || !data) {
        toast.error('执行计划分析失败', extractApiError(error));
        return;
      }
      tabRuntime.update(tab.id, (prev) => ({
        ...prev,
        explainReport: data,
        activeBottomTab: 'explain',
      }));
      toast.success(
        `执行计划分析完成 (${data.duration_ms}ms)${
          data.diagnostics.length > 0 ? `，检出 ${data.diagnostics.length} 项优化建议` : ''
        }`,
      );
    } finally {
      setExplainBusy(false);
    }
  };

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)] min-w-0">
      {/* 页签主工具条 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        <div className="flex items-center gap-1.5 flex-wrap">
          {/* 运行 / 停止按钮 */}
          {!rt.running ? (
            <>
              <button
                type="button"
                disabled={tab.sessionStatus === 'connecting'}
                onClick={() => void triggerRun('all')}
                className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded text-xs font-medium bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white disabled:opacity-45 cursor-pointer"
                title="运行全部或已选中的 SQL (Ctrl+Enter / Ctrl+R / F9)"
              >
                <Play className="w-3.5 h-3.5 fill-current" />
                运行
              </button>
              <button
                type="button"
                disabled={tab.sessionStatus === 'connecting'}
                onClick={() => void triggerRun('current')}
                className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
                title="仅运行光标所在语句 (Ctrl+Shift+Enter)"
              >
                <StepForward className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                运行当前
              </button>
              <button
                type="button"
                onClick={handleFormatSQL}
                className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="离线美化排版当前 SQL (Shift+Alt+F)"
              >
                <Sparkles className="w-3.5 h-3.5 text-[var(--accent-warning)]" />
                格式化
              </button>
              <button
                type="button"
                onClick={() => sqlFileInputRef.current?.click()}
                className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="从本地磁盘打开 .sql 脚本文件导入当前编辑器"
              >
                <FolderOpen className="w-3.5 h-3.5 text-sky-400" />
                打开
              </button>
              <button
                type="button"
                onClick={() => openSaveSqlModalRef.current()}
                className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="保存 SQL 到收藏片段或下载导出 .sql 文件 (Ctrl+S)"
              >
                <Save className="w-3.5 h-3.5 text-emerald-400" />
                保存
              </button>
              <input
                ref={sqlFileInputRef}
                type="file"
                accept=".sql,.txt,text/plain"
                className="hidden"
                onChange={(e) => {
                  const file = e.target.files?.[0] ?? null;
                  e.target.value = '';
                  void handlePickSqlFile(file);
                }}
              />
              <button
                type="button"
                disabled={tab.sessionStatus !== 'open'}
                onClick={() => void editorRef.current?.expandStarAtCursor()}
                className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
                title="一键将光标所在语句的 SELECT * 或 alias.* 展开为带方言引号的完整列清单 (Alt+E)"
              >
                <ListTree className="w-3.5 h-3.5 text-sky-400" />
                展开 *
              </button>
              <button
                type="button"
                onClick={() => setRefDrawerOpen((v) => !v)}
                className={`inline-flex items-center gap-1 px-2 py-1 rounded text-xs border cursor-pointer ${
                  refDrawerOpen
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--text-primary)]'
                    : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)]'
                }`}
                title="打开/关闭当前方言函数、存储过程与语法模板速查抽屉 (Alt+K)"
              >
                <BookOpen className="w-3.5 h-3.5 text-purple-400" />
                语法速查
              </button>
              <button
                type="button"
                onClick={() => setLintEnabled((v) => !v)}
                className={`inline-flex items-center gap-1 px-2 py-1 rounded text-xs border cursor-pointer ${
                  lintEnabled
                    ? 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)]'
                    : 'border-[var(--border-subtle)] opacity-55 hover:opacity-80'
                }`}
                title="开启/关闭实时静态诊断（括号/高危无 WHERE DML/低版本函数兼容预警）"
              >
                <ShieldAlert
                  className={`w-3.5 h-3.5 ${
                    diagSummary.errors > 0
                      ? 'text-[var(--accent-danger)]'
                      : diagSummary.warnings > 0
                        ? 'text-[var(--accent-warning)]'
                        : 'text-[var(--text-muted)]'
                  }`}
                />
                <span>诊断</span>
                {lintEnabled && diagSummary.errors + diagSummary.warnings > 0 && (
                  <span
                    className={`rounded-full px-1.5 text-[10px] font-semibold ${
                      diagSummary.errors > 0
                        ? 'bg-red-500/20 text-red-400'
                        : 'bg-amber-500/20 text-amber-400'
                    }`}
                  >
                    {diagSummary.errors + diagSummary.warnings}
                  </span>
                )}
              </button>
              <div className="inline-flex items-center rounded border border-[var(--border-subtle)] overflow-hidden">
                <button
                  type="button"
                  disabled={explainBusy || tab.sessionStatus === 'connecting'}
                  onClick={() => void handleExplainSQL()}
                  className="inline-flex items-center gap-1 px-2 py-1 text-xs hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
                  title="可视化分析当前或已选中 SQL 的执行计划、火焰成本占比与索引优化建议"
                >
                  {explainBusy ? (
                    <Loader2 className="w-3.5 h-3.5 animate-spin text-[var(--accent-primary)]" />
                  ) : (
                    <GitFork className="w-3.5 h-3.5 text-emerald-400" />
                  )}
                  执行计划
                </button>
                <label
                  className="inline-flex items-center gap-1 px-1.5 py-1 border-l border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 text-[10px] text-[var(--text-secondary)] cursor-pointer"
                  title="开启 EXPLAIN ANALYZE 真实执行耗时采样（注意：写语句会产生副作用）"
                >
                  <input
                    type="checkbox"
                    checked={explainAnalyze}
                    onChange={(e) => setExplainAnalyze(e.target.checked)}
                  />
                  Analyze
                </label>
              </div>
            </>
          ) : (
            <button
              type="button"
              onClick={() => cancelActiveQueryInTab(tab.id)}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded text-xs font-medium bg-[var(--accent-danger)] hover:opacity-90 text-white cursor-pointer"
              title="向数据库发送驱动级中止指令"
            >
              <Square className="w-3 h-3 fill-current" />
              停止执行
            </button>
          )}

          {/* 流式 / 分页模式切换 */}
          <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden ml-1">
            <button
              type="button"
              onClick={() => updateTab(tab.id, { executionMode: 'stream' })}
              className={`px-2 py-1 text-[11px] cursor-pointer ${
                tab.executionMode === 'stream'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="WebSocket 增量流式拉取结果集"
            >
              流式
            </button>
            <button
              type="button"
              onClick={() => updateTab(tab.id, { executionMode: 'page' })}
              className={`px-2 py-1 text-[11px] border-l border-[var(--border-subtle)] cursor-pointer ${
                tab.executionMode === 'page'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="分页模式（支持上一页 / 下一页跳转）"
            >
              分页
            </button>
          </div>

          {/* 显式事务工具栏 */}
          <TxToolbar tab={tab} />
        </div>

        {/* 右侧：连接状态与数据库就地切换器 */}
        <div className="flex items-center gap-2 text-xs">
          <div className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)]">
            <DialectBadge driver={tab.driver} size="xs" />
            <span className="font-medium max-w-[120px] truncate" title={tab.connName}>
              {tab.connName}
            </span>
            {tab.sessionStatus === 'connecting' && (
              <Loader2 className="w-3 h-3 animate-spin text-[var(--accent-primary)]" />
            )}
            {tab.sessionStatus === 'open' && wsHasEverConnected && wsStatus !== 'open' && (
              <span
                className="inline-flex items-center gap-1 text-[10px] text-amber-400"
                title="WebSocket 通道已断开，正在等待重连并认领会话"
              >
                <span className="w-2 h-2 rounded-full bg-amber-400 animate-pulse" />
                等待WS重连
              </span>
            )}
            {tab.sessionStatus === 'open' && (!wsHasEverConnected || wsStatus === 'open') && (
              <span className="w-2 h-2 rounded-full bg-[var(--accent-success)]" title="会话已连接" />
            )}
            {tab.sessionStatus === 'disconnected' && (
              <span className="w-2 h-2 rounded-full bg-[var(--text-muted)]" title="已断开" />
            )}
            {tab.sessionStatus === 'failed' && (
              <span className="w-2 h-2 rounded-full bg-[var(--accent-danger)]" title={tab.sessionError || '连接失败'} />
            )}
          </div>

          {tab.driver !== 'sqlite' && (
            <div className="inline-flex items-center gap-1">
              <Database className="w-3.5 h-3.5 text-[var(--text-muted)]" />
              <select
                disabled={tab.sessionStatus !== 'open' || rebinding || tab.tx.state !== 'idle'}
                value={tab.database}
                onChange={(e) => void handleRebindDatabase(e.target.value)}
                title={
                  tab.tx.state !== 'idle'
                    ? '活动事务中禁止切换数据库'
                    : '就地切换当前页签绑定的数据库'
                }
                className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs max-w-[150px] disabled:opacity-50"
              >
                {!dbListQuery.data?.some((d) => d.name === tab.database) && tab.database && (
                  <option value={tab.database}>{tab.database}</option>
                )}
                {(dbListQuery.data ?? []).map((db) => (
                  <option key={db.name} value={db.name}>
                    {db.name}
                  </option>
                ))}
              </select>
            </div>
          )}

          {supportsSchema && (
            <div className="inline-flex items-center gap-1">
              <Folder className="w-3.5 h-3.5 text-amber-400/80" />
              <select
                disabled={tab.sessionStatus !== 'open' || switchingSchema || tab.tx.state !== 'idle'}
                value={tab.schema}
                onChange={(e) => void handleSwitchSchema(e.target.value)}
                title={
                  tab.tx.state !== 'idle'
                    ? '活动事务中禁止切换模式'
                    : '切换当前页签默认模式（自动同步会话搜索路径与补全上下文）'
                }
                className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs max-w-[140px] disabled:opacity-50"
              >
                <option value="">默认模式</option>
                {!schemaListQuery.data?.some((sc) => sc.name === tab.schema) && tab.schema && (
                  <option value={tab.schema}>{tab.schema}</option>
                )}
                {(schemaListQuery.data ?? []).map((sc) => (
                  <option key={sc.name} value={sc.name}>
                    {sc.name}
                  </option>
                ))}
              </select>
            </div>
          )}
        </div>
      </div>

      {/* 方案 A 断连/建连失败横幅（保留 SQL 草稿，支持一键重连） */}
      {(tab.sessionStatus === 'disconnected' || tab.sessionStatus === 'failed') && (
        <div className="flex items-center justify-between gap-2 px-3 py-1.5 bg-[var(--bg-elevated)] border-b border-[var(--border-strong)] text-xs">
          <div className="flex items-center gap-2 text-[var(--text-secondary)]">
            <AlertCircle
              className={`w-4 h-4 shrink-0 ${
                tab.sessionStatus === 'failed' ? 'text-[var(--accent-danger)]' : 'text-[var(--accent-warning)]'
              }`}
            />
            <span>
              {tab.sessionStatus === 'failed'
                ? `连接失败：${tab.sessionError || '无法连通数据库'}`
                : '连接已断开（SQL 草稿已安全保留，点击右侧即可重新连接）'}
            </span>
          </div>
          <button
            type="button"
            onClick={() => void ensureTabSession(tab.id)}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer shrink-0"
          >
            <PlugZap className="w-3.5 h-3.5" />
            重新连接
          </button>
        </div>
      )}

      {/* 刷新宽限期收养未提交事务提醒横幅 */}
      <AdoptedTxBanner tab={tab} />

      {/* 表数据页签专属：Navicat 风格快捷筛选 / 排序条 */}
      {tab.kind === 'table-data' && tab.tableName && (
        <div className="flex flex-wrap items-center gap-1.5 px-2.5 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/55 text-xs shrink-0">
          {/* 快捷条件生成器 */}
          <div className="inline-flex items-center gap-1">
            <select
              value={quickFilterCol}
              onChange={(e) => setQuickFilterCol(e.target.value)}
              className="px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code max-w-[130px]"
              title="选择筛选列"
            >
              <option value="">选择列...</option>
              {activeTableCols.map((c) => (
                <option key={c.name} value={c.name}>
                  {c.name}
                </option>
              ))}
            </select>
            <select
              value={quickFilterOp}
              onChange={(e) => setQuickFilterOp(e.target.value as typeof quickFilterOp)}
              className="px-1 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code"
              title="运算符"
            >
              {(['=', '!=', 'LIKE', '>', '>=', '<', '<=', 'IN', 'IS NULL', 'IS NOT NULL'] as const).map((op) => (
                <option key={op} value={op}>
                  {op}
                </option>
              ))}
            </select>
            {quickFilterOp !== 'IS NULL' && quickFilterOp !== 'IS NOT NULL' && (
              <input
                type="text"
                value={quickFilterVal}
                onChange={(e) => setQuickFilterVal(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault();
                    handleAppendQuickCondition();
                  }
                }}
                placeholder={quickFilterOp === 'IN' ? '值1, 值2...' : '值'}
                className="w-24 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
              />
            )}
            <button
              type="button"
              onClick={handleAppendQuickCondition}
              className="inline-flex items-center gap-0.5 px-1.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
              title="将条件追加到右侧 WHERE 表达式"
            >
              <Plus className="w-3 h-3 text-[var(--accent-primary)]" />
              条件
            </button>
          </div>

          {/* 自由 WHERE 表达式输入框 */}
          <div className="flex-1 min-w-[200px] flex items-center gap-1">
            <span className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded bg-sky-500/12 text-sky-400 font-mono-code text-[10px] shrink-0">
              <Filter className="w-2.5 h-2.5" />
              WHERE
            </span>
            <input
              type="text"
              value={quickWhere}
              onChange={(e) => setQuickWhere(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  void runTableQuickFilter();
                }
              }}
              placeholder="输入任意 WHERE 条件（回车即执行），如 status = 1"
              className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>

          {/* 排序 + LIMIT + 执行/重置 */}
          <div className="inline-flex items-center gap-1 shrink-0">
            <ArrowUpDown className="w-3 h-3 text-[var(--text-muted)]" />
            <select
              value={quickSortCol}
              onChange={(e) => setQuickSortCol(e.target.value)}
              className="px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code max-w-[125px]"
              title="排序列 (ORDER BY)"
            >
              <option value="">默认排序</option>
              {activeTableCols.map((c) => (
                <option key={c.name} value={c.name}>
                  {c.name}
                </option>
              ))}
            </select>
            {quickSortCol && (
              <button
                type="button"
                onClick={() => setQuickSortDir((d) => (d === 'ASC' ? 'DESC' : 'ASC'))}
                className="px-1.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] font-mono-code text-[10.5px] cursor-pointer"
                title="切换升序 / 降序"
              >
                {quickSortDir}
              </button>
            )}
            <select
              value={quickLimit}
              onChange={(e) => setQuickLimit(Number(e.target.value))}
              className="px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code"
              title="返回行数上限 (LIMIT / TOP)"
            >
              {[50, 200, 500, 1000, 5000].map((n) => (
                <option key={n} value={n}>
                  LIMIT {n}
                </option>
              ))}
            </select>
            <button
              type="button"
              disabled={rt.running || tab.sessionStatus === 'connecting'}
              onClick={() => void runTableQuickFilter()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[11px] font-medium disabled:opacity-45 cursor-pointer"
              title="合成筛选/排序 SQL 并立即执行"
            >
              <Filter className="w-3 h-3" />
              筛选
            </button>
            {(quickWhere || quickSortCol || quickLimit !== 200) && (
              <button
                type="button"
                disabled={rt.running}
                onClick={() => {
                  setQuickWhere('');
                  setQuickSortCol('');
                  setQuickSortDir('ASC');
                  setQuickLimit(200);
                  void runTableQuickFilter({ where: '', sortCol: '', sortDir: 'ASC', limit: 200 });
                }}
                className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                title="重置筛选条件与排序并重新查询"
              >
                <RotateCcw className="w-3 h-3" />
              </button>
            )}
          </div>
        </div>
      )}

      {/* 上下可拖拽分屏：上编辑器(+速查抽屉) / 下结果三页签 */}
      <div ref={containerRef} className="flex-1 min-h-0 flex flex-col">
        {/* 上半区：CodeMirror 6 编辑器 + 可折叠方言语法速查抽屉 + 底部微状态栏 */}
        <div style={{ height: `${splitRatio * 100}%` }} className="min-h-[110px] flex flex-col overflow-hidden">
          <div className="flex-1 min-h-0 flex overflow-hidden">
            <div className="flex-1 min-w-0 h-full overflow-hidden">
              <SqlEditor
                ref={editorRef}
                value={tab.sql}
                driver={tab.driver}
                theme={theme}
                sessionId={tab.sessionId}
                sessionOpen={tab.sessionStatus === 'open'}
                database={tab.database}
                schema={tab.schema}
                dialectSpec={dialectSpec}
                knowledgePack={knowledgePack}
                editorContext={editorCtx}
                lintEnabled={lintEnabled}
                onDiagnosticsChange={setDiagSummary}
                onChange={(nextSql) => updateTab(tab.id, { sql: nextSql })}
                onSelectionChange={(snap) => {
                  selectionRef.current = snap;
                  useEditorSelectionStore.getState().setSelection(snap);
                }}
                onRunAll={() => void triggerRun('all')}
                onRunCurrent={() => void triggerRun('current')}
                onFormat={handleFormatSQL}
                onToggleReference={() => setRefDrawerOpen((v) => !v)}
              />
            </div>
            <DialectReferenceDrawer
              open={refDrawerOpen}
              onClose={() => setRefDrawerOpen(false)}
              pack={knowledgePack}
              editorCtx={editorCtx}
              onInsertSnippet={(tpl, isSnip) => editorRef.current?.insertTemplate(tpl, isSnip)}
            />
          </div>

          {/* 编辑器微状态条：展示精确服务器版本、活体自省统计、一键刷新元数据 */}
          <div className="flex items-center justify-between gap-2 px-2.5 py-0.5 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)]/80 text-[10.5px] text-[var(--text-muted)] shrink-0">
            <div className="flex items-center gap-2.5 min-w-0">
              <span className="font-medium text-[var(--text-secondary)] truncate">
                {knowledgePack?.dialect_name || tab.driver}
                {(editorCtx?.server_version_short || knowledgePack?.server_version_short)
                  ? ` ${editorCtx?.server_version_short || knowledgePack?.server_version_short}`
                  : ''}
              </span>
              {knowledgePack && (
                <span>
                  离线库 {knowledgePack.functions.length} 函数 / {knowledgePack.snippets.length} 模板
                </span>
              )}
              {editorCtx && (
                <span className="truncate" title={editorCtx.server_version || undefined}>
                  {editorCtx.introspected
                    ? `活体自省 ${editorCtx.live_functions.length} 扩展`
                    : '标准目录'}
                  {editorCtx.foreign_keys.length > 0 ? ` · ${editorCtx.foreign_keys.length} 外键` : ''}
                  {editorCtx.routines.length > 0 ? ` · ${editorCtx.routines.length} 过程/函数` : ''}
                </span>
              )}
            </div>
            <div className="flex items-center gap-2 shrink-0">
              {tab.sessionStatus === 'open' && (
                <button
                  type="button"
                  disabled={refreshingCtx}
                  onClick={() => void handleRefreshEditorContext()}
                  className="inline-flex items-center gap-1 hover:text-[var(--text-primary)] cursor-pointer disabled:opacity-50"
                  title="强制刷新当前会话的表、列、存储过程、外键与活体自省缓存"
                >
                  <RefreshCw className={`w-3 h-3 ${refreshingCtx ? 'animate-spin' : ''}`} />
                  刷新元数据
                </button>
              )}
            </div>
          </div>
        </div>

        {/* 拖拽分隔条 */}
        <div
          onMouseDown={handleStartSplitDrag}
          className="h-1.5 shrink-0 cursor-row-resize bg-[var(--border-subtle)]/70 hover:bg-[var(--accent-primary)]/70 transition-colors"
          title="上下拖拽调整编辑器与结果区比例"
        />

        {/* 下半区：Navicat 风格页签栏（消息 / 摘要 / 结果 1..N / 执行计划） */}
        <div className="flex-1 min-h-0 flex flex-col">
          <div className="flex items-center justify-between gap-2 px-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
            <div className="flex items-center gap-0.5 overflow-x-auto min-w-0">
              {/* 1. 消息 */}
              <button
                type="button"
                onClick={() =>
                  tabRuntime.update(tab.id, (prev) => ({ ...prev, activeBottomTab: 'messages' }))
                }
                className={`px-3 py-1.5 text-xs border-b-2 transition-colors cursor-pointer shrink-0 inline-flex items-center gap-1 ${
                  rt.activeBottomTab === 'messages'
                    ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                    : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                }`}
              >
                <span>消息{rt.messages.length > 0 ? ` (${rt.messages.length})` : ''}</span>
                {rt.messages.some((m) => m.isError) && (
                  <span className="w-1.5 h-1.5 rounded-full bg-[var(--accent-danger)]" />
                )}
              </button>

              {/* 2. 摘要 */}
              <button
                type="button"
                onClick={() =>
                  tabRuntime.update(tab.id, (prev) => ({ ...prev, activeBottomTab: 'summary' }))
                }
                className={`px-3 py-1.5 text-xs border-b-2 transition-colors cursor-pointer shrink-0 ${
                  rt.activeBottomTab === 'summary'
                    ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                    : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                }`}
              >
                摘要{rt.summaries.length > 0 ? ` (${rt.summaries.length})` : ''}
              </button>

              {/* 3. 多结果集页签（结果 1 / 结果 2 / 结果 3 ...） */}
              {rt.resultSets.length === 0 ? (
                <button
                  type="button"
                  onClick={() =>
                    tabRuntime.update(tab.id, (prev) => ({ ...prev, activeBottomTab: 'result' }))
                  }
                  className={`px-3 py-1.5 text-xs border-b-2 transition-colors cursor-pointer shrink-0 ${
                    rt.activeBottomTab === 'result'
                      ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                      : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  结果
                </button>
              ) : (
                rt.resultSets.map((rs) => {
                  const isActiveRS =
                    rt.activeBottomTab === 'result' &&
                    (rt.activeResultId === rs.id || (!rt.activeResultId && rs.index === 1));
                  const sqlTip = rs.sql.replace(/\s+/g, ' ').slice(0, 140);
                  return (
                    <button
                      key={rs.id}
                      type="button"
                      title={`结果 ${rs.index}：${sqlTip}`}
                      onClick={() =>
                        tabRuntime.update(tab.id, (prev) => ({
                          ...prev,
                          activeBottomTab: 'result',
                          activeResultId: rs.id,
                        }))
                      }
                      className={`px-3 py-1.5 text-xs border-b-2 transition-colors cursor-pointer shrink-0 inline-flex items-center gap-1 ${
                        isActiveRS
                          ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                          : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                      }`}
                    >
                      <span>结果 {rs.index}</span>
                      <span className="text-[10px] font-mono-code text-[var(--text-muted)]">
                        ({rs.rows.length.toLocaleString()})
                      </span>
                    </button>
                  );
                })
              )}

              {/* 4. 执行计划 */}
              <button
                type="button"
                onClick={() =>
                  tabRuntime.update(tab.id, (prev) => ({ ...prev, activeBottomTab: 'explain' }))
                }
                className={`px-3 py-1.5 text-xs border-b-2 transition-colors cursor-pointer shrink-0 ${
                  rt.activeBottomTab === 'explain'
                    ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                    : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                }`}
              >
                执行计划{rt.explainReport ? ` (${rt.explainReport.diagnostics.length} 建议)` : ''}
              </button>
            </div>

            {rt.running ? (
              <span className="inline-flex items-center gap-1.5 text-[11px] text-[var(--accent-primary)] pr-2 shrink-0">
                <Loader2 className="w-3 h-3 animate-spin" />
                流式执行中...
              </span>
            ) : rt.summaries.length > 0 ? (() => {
              const okCount = rt.summaries.filter((s) => s.status === 'ok').length;
              const errCount = rt.summaries.filter((s) => s.status === 'error').length;
              const last = rt.summaries[rt.summaries.length - 1]!;
              const ts = new Date(last.timestamp).toTimeString().slice(0, 8);
              const batchElapsed =
                rt.batchMeta?.finishedAtMs && rt.batchMeta.startedAtMs
                  ? Math.max(0, rt.batchMeta.finishedAtMs - rt.batchMeta.startedAtMs)
                  : rt.summaries.reduce((acc, s) => acc + s.totalMs, 0);
              const isErr = errCount > 0;
              const isOk = !isErr && okCount > 0;
              return (
                <span
                  className={`inline-flex items-center gap-1.5 text-[11px] font-mono-code pr-2 shrink-0 ${
                    isErr
                      ? 'text-[var(--accent-danger)]'
                      : isOk
                        ? 'text-[var(--accent-success)]'
                        : 'text-[var(--text-secondary)]'
                  }`}
                  title={last.errorMessage || last.sql}
                >
                  {isOk && <CheckCircle2 className="w-3 h-3 shrink-0" />}
                  {isErr && <XCircle className="w-3 h-3 shrink-0" />}
                  <span>
                    {rt.summaries.length > 1
                      ? `${ts} · ${okCount}/${rt.summaries.length} 成功${rt.resultSets.length > 0 ? ` · ${rt.resultSets.length} 结果集` : ''} · ${formatElapsedSec(batchElapsed)}`
                      : `${ts} · ${isErr ? '执行失败' : last.hasResult ? `返回 ${last.rowsFetched} 行` : `影响 ${last.affectedRows} 行`} · ${last.totalMs}ms`}
                  </span>
                </span>
              );
            })() : null}
          </div>

          <div className="flex-1 min-h-0 overflow-hidden">
            {rt.activeBottomTab === 'result' && (
              <ResultGrid
                tab={tab}
                resultSet={getActiveResultSet(rt)}
                onRefresh={handleRefreshLastQuery}
                onPageChange={(nextPage, nextPageSize) => {
                  const activeRS = getActiveResultSet(rt);
                  const sqlToRun = activeRS?.sql || tab.sql;
                  void executePagedInTab(tab.id, sqlToRun, nextPage, nextPageSize, lastParamValues, activeRS?.id);
                }}
              />
            )}

            {rt.activeBottomTab === 'summary' && (() => {
              const totalCount = rt.summaries.length;
              const okCount = rt.summaries.filter((s) => s.status === 'ok').length;
              const errCount = rt.summaries.filter((s) => s.status === 'error').length;
              const visibleSummaries = summaryErrorsOnly
                ? rt.summaries.filter((s) => s.status === 'error')
                : rt.summaries;
              const startStr = rt.batchMeta?.startedAtMs
                ? new Date(rt.batchMeta.startedAtMs).toTimeString().slice(0, 8)
                : totalCount > 0
                  ? new Date(rt.summaries[0]!.timestamp).toTimeString().slice(0, 8)
                  : '-';
              const endStr = rt.batchMeta?.finishedAtMs
                ? new Date(rt.batchMeta.finishedAtMs).toTimeString().slice(0, 8)
                : rt.running
                  ? '运行中...'
                  : '-';
              const elapsedMs =
                rt.batchMeta?.finishedAtMs && rt.batchMeta.startedAtMs
                  ? Math.max(0, rt.batchMeta.finishedAtMs - rt.batchMeta.startedAtMs)
                  : rt.summaries.reduce((acc, s) => acc + s.totalMs, 0);

              return (
                <div className="h-full flex flex-col overflow-hidden">
                  {totalCount === 0 ? (
                    <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
                      暂无语句执行摘要
                    </div>
                  ) : (
                    <>
                      {/* Navicat 风格批次执行汇总卡片 */}
                      <div className="flex flex-wrap items-center justify-between gap-3 px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)]/70 text-xs shrink-0">
                        <div className="flex flex-wrap items-center gap-x-5 gap-y-1 font-mono-code">
                          <span className="text-[var(--text-secondary)]">
                            已处理查询: <strong className="text-[var(--text-primary)]">{totalCount}</strong>
                          </span>
                          <span className="text-[var(--text-secondary)]">
                            成功: <strong className="text-[var(--accent-success)]">{okCount}</strong>
                          </span>
                          <span className="text-[var(--text-secondary)]">
                            错误:{' '}
                            <strong className={errCount > 0 ? 'text-[var(--accent-danger)]' : 'text-[var(--text-primary)]'}>
                              {errCount}
                            </strong>
                          </span>
                          <span className="text-[var(--text-secondary)]">
                            开始时间: <span className="text-[var(--text-primary)]">{startStr}</span>
                          </span>
                          <span className="text-[var(--text-secondary)]">
                            结束时间: <span className="text-[var(--text-primary)]">{endStr}</span>
                          </span>
                          <span className="text-[var(--text-secondary)]">
                            总耗时: <strong className="text-[var(--text-primary)]">{formatElapsedSec(elapsedMs)}</strong>
                          </span>
                        </div>
                        <div className="flex items-center gap-2 shrink-0">
                          <label className="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                            <input
                              type="checkbox"
                              checked={summaryErrorsOnly}
                              onChange={(e) => setSummaryErrorsOnly(e.target.checked)}
                            />
                            仅显示错误
                          </label>

                          <button
                            type="button"
                            onClick={() => void handleSummaryExport('json', 'clipboard', summaryIncludeResults)}
                            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-primary)] cursor-pointer"
                            title={summaryIncludeResults ? '一键复制摘要及全部结果集 JSON' : '一键复制执行摘要 JSON'}
                          >
                            <Copy className="w-3 h-3 text-[var(--accent-primary)]" />
                            复制 JSON
                          </button>

                          <div className="relative">
                            <button
                              type="button"
                              onClick={() => setSummaryExportOpen((v) => !v)}
                              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                              title="导出摘要与结果：支持 JSON / Markdown / CSV，支持复制到剪贴板、打开到编辑器或下载"
                            >
                              <Download className="w-3 h-3" />
                              导出
                            </button>
                            {summaryExportOpen && (
                              <div className="absolute right-0 top-full mt-1 z-30 w-72 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl p-2 text-xs space-y-1.5">
                                <div className="flex items-center justify-between pb-1.5 border-b border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)]">
                                  <span>选择导出格式与目标</span>
                                  <label className="inline-flex items-center gap-1 cursor-pointer text-[var(--accent-primary)]">
                                    <input
                                      type="checkbox"
                                      checked={summaryIncludeResults}
                                      onChange={(e) => setSummaryIncludeResults(e.target.checked)}
                                    />
                                    含结果数据
                                  </label>
                                </div>

                                {(
                                  [
                                    { fmt: 'json', label: 'JSON' },
                                    { fmt: 'md', label: 'Markdown' },
                                    { fmt: 'csv', label: 'CSV (摘要)' },
                                  ] as const
                                ).map(({ fmt, label }) => (
                                  <div
                                    key={fmt}
                                    className="flex items-center justify-between gap-2 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)]/60"
                                  >
                                    <span className="font-medium text-[var(--text-primary)]">{label}</span>
                                    <div className="inline-flex items-center gap-1">
                                      <button
                                        type="button"
                                        onClick={() => void handleSummaryExport(fmt, 'clipboard')}
                                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                                        title={`复制 ${label} 到剪贴板`}
                                      >
                                        <Copy className="w-3 h-3" />
                                        复制
                                      </button>
                                      <button
                                        type="button"
                                        onClick={() => void handleSummaryExport(fmt, 'editor')}
                                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                                        title={`将 ${label} 打开到新编辑器页签`}
                                      >
                                        <FileCode2 className="w-3 h-3 text-[var(--accent-primary)]" />
                                        编辑器
                                      </button>
                                      <button
                                        type="button"
                                        onClick={() => void handleSummaryExport(fmt, 'download')}
                                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                                        title={`下载 ${label} 文件到本地`}
                                      >
                                        <Download className="w-3 h-3" />
                                        下载
                                      </button>
                                    </div>
                                  </div>
                                ))}
                              </div>
                            )}
                          </div>
                        </div>
                      </div>

                      <div className="flex-1 min-h-0 overflow-auto p-2" onClick={() => summaryExportOpen && setSummaryExportOpen(false)}>
                        {visibleSummaries.length === 0 ? (
                          <div className="py-10 text-center text-xs text-[var(--text-muted)]">
                            当前筛选条件下无错误记录
                          </div>
                        ) : (
                          <table className="w-full text-xs border-collapse">
                            <thead>
                              <tr className="border-b border-[var(--border-subtle)] bg-[var(--grid-header-bg)] text-left text-[var(--text-secondary)]">
                                <th className="py-1.5 px-2.5 w-10 text-center">#</th>
                                <th className="py-1.5 px-2.5">查询</th>
                                <th className="py-1.5 px-2.5 w-52">消息 / 结果</th>
                                <th className="py-1.5 px-2.5 w-24 text-right">耗时</th>
                                <th className="py-1.5 px-2 w-12 text-center">复制</th>
                              </tr>
                            </thead>
                            <tbody>
                              {visibleSummaries.map((s, idx) => (
                                <tr
                                  key={s.queryId}
                                  onClick={() => {
                                    if (s.resultSetId) {
                                      tabRuntime.update(tab.id, (prev) => ({
                                        ...prev,
                                        activeBottomTab: 'result',
                                        activeResultId: s.resultSetId ?? prev.activeResultId,
                                      }));
                                    }
                                  }}
                                  className={`border-b border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/40 align-top ${
                                    s.resultSetId ? 'cursor-pointer' : ''
                                  }`}
                                >
                                  <td className="py-1.5 px-2.5 text-center font-mono-code text-[var(--text-muted)]">
                                    {idx + 1}
                                  </td>
                                  <td className="py-1.5 px-2.5 font-mono-code max-w-xl" title={s.sql}>
                                    <pre className="m-0 whitespace-pre-wrap break-all line-clamp-4 font-mono-code text-[11.5px] leading-snug text-[var(--text-primary)]">
                                      {s.sql}
                                    </pre>
                                    {s.errorMessage && (
                                      <div className="text-[11px] text-[var(--accent-danger)] mt-1 break-all">
                                        {s.errorMessage}
                                      </div>
                                    )}
                                  </td>
                                  <td className="py-1.5 px-2.5">
                                    {s.status === 'ok' && (
                                      <div className="flex items-center gap-1.5 flex-wrap">
                                        <span className="inline-flex items-center gap-1 text-[var(--accent-success)] font-medium">
                                          <CheckCircle2 className="w-3.5 h-3.5 shrink-0" />
                                          OK
                                        </span>
                                        {s.hasResult && s.resultSetId && s.resultIndex ? (
                                          <span className="px-1.5 py-0.2 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] text-[10.5px] font-mono-code">
                                            结果 {s.resultIndex} · {s.rowsFetched.toLocaleString()} 行
                                          </span>
                                        ) : (
                                          <span className="text-[11px] font-mono-code text-[var(--text-secondary)]">
                                            影响 {s.affectedRows.toLocaleString()} 行
                                          </span>
                                        )}
                                      </div>
                                    )}
                                    {s.status === 'running' && (
                                      <span className="inline-flex items-center gap-1 text-[var(--accent-primary)]">
                                        <Loader2 className="w-3.5 h-3.5 animate-spin" /> 运行中
                                      </span>
                                    )}
                                    {s.status === 'cancelled' && (
                                      <span className="text-[var(--accent-warning)]">已中止</span>
                                    )}
                                    {s.status === 'error' && (
                                      <span className="inline-flex items-center gap-1 text-[var(--accent-danger)] font-medium">
                                        <XCircle className="w-3.5 h-3.5 shrink-0" /> 失败
                                      </span>
                                    )}
                                  </td>
                                  <td
                                    className="py-1.5 px-2.5 text-right font-mono-code text-[var(--text-secondary)] whitespace-nowrap"
                                    title={`查询 ${s.queryMs}ms / 拉取 ${s.fetchMs}ms / 总计 ${s.totalMs}ms`}
                                  >
                                    {formatElapsedSec(s.totalMs)}
                                  </td>
                                  <td className="py-1.5 px-2 text-center">
                                    <button
                                      type="button"
                                      onClick={(e) => {
                                        e.stopPropagation();
                                        void handleCopySingleSummary(s, idx + 1);
                                      }}
                                      className="p-1 rounded hover:bg-[var(--bg-active)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                                      title={s.resultSetId ? `复制本条 SQL 及结果 ${s.resultIndex ?? ''} JSON` : '复制本条摘要 JSON'}
                                    >
                                      <Copy className="w-3.5 h-3.5" />
                                    </button>
                                  </td>
                                </tr>
                              ))}
                            </tbody>
                          </table>
                        )}
                      </div>
                    </>
                  )}
                </div>
              );
            })()}

            {rt.activeBottomTab === 'messages' && (
              <div className="h-full flex flex-col bg-[var(--bg-canvas)] overflow-hidden">
                {rt.messages.length > 0 && (
                  <div className="flex items-center justify-between px-3 py-1 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)]/70 text-[11px] text-[var(--text-secondary)] shrink-0">
                    <span>共 {rt.messages.length} 条执行记录</span>
                    <button
                      type="button"
                      onClick={async () => {
                        const ok = await safeCopyText(formatMessagesAsText(rt.messages));
                        if (ok) toast.success('已复制全部执行消息');
                        else toast.warning('当前环境限制写入剪贴板，请直接划选下方文本复制');
                      }}
                      className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] cursor-pointer"
                    >
                      <Copy className="w-3 h-3" />
                      复制消息
                    </button>
                  </div>
                )}
                <div className="flex-1 min-h-0 overflow-auto p-3 font-mono-code text-xs space-y-3 select-text">
                  {rt.messages.length === 0 ? (
                    <div className="h-full flex items-center justify-center text-[var(--text-muted)] gap-1.5">
                      <TerminalSquare className="w-4 h-4 opacity-50" />
                      暂无执行日志
                    </div>
                  ) : (
                    rt.messages.map((m) => (
                      <div key={m.id} className="leading-relaxed">
                        {m.sql && (
                          <pre className="m-0 whitespace-pre-wrap break-all font-mono-code text-[var(--text-primary)]">
                            {m.sql}
                          </pre>
                        )}
                        <div
                          className={
                            m.isError
                              ? 'text-[var(--accent-danger)]'
                              : m.kind === 'statement'
                                ? 'text-[var(--accent-success)]'
                                : 'text-[var(--text-secondary)]'
                          }
                        >
                          {m.kind === 'statement' ? `> ${m.statusText}` : `[${new Date(m.timestamp).toTimeString().slice(0, 8)}] ${m.statusText}`}
                        </div>
                        {m.detailText && (
                          <div className="text-[var(--text-secondary)]">&gt; {m.detailText}</div>
                        )}
                        {m.elapsedText && (
                          <div className="text-[var(--text-muted)]">&gt; {m.elapsedText}</div>
                        )}
                      </div>
                    ))
                  )}
                </div>
              </div>
            )}

            {rt.activeBottomTab === 'explain' && (
              <ExplainPanel
                report={rt.explainReport}
                loading={explainBusy}
                onAIOptimize={
                  rt.explainReport
                    ? () =>
                        openAIAssistantWith({
                          mode: 'chat',
                          sql: (selectionRef.current.selectedText || tab.sql).trim(),
                          dialect: tab.driver,
                          explainReport: rt.explainReport,
                        })
                    : undefined
                }
              />
            )}
          </div>
        </div>
      </div>

      {/* 命名参数弹窗 */}
      <ParamPromptDialog
        open={paramPrompt !== null}
        paramNames={paramPrompt?.names ?? []}
        initialValues={lastParamValues}
        onCancel={() => setParamPrompt(null)}
        onConfirm={(vals) => {
          const stmts = paramPrompt?.statements ?? [];
          setLastParamValues((prev) => ({ ...prev, ...vals }));
          setParamPrompt(null);
          void runStatementsInTab(tab.id, stmts, vals);
        }}
      />

      {/* 保存 SQL 到收藏片段 / 导出 .sql 文件弹窗 (Ctrl+S) */}
      <Modal
        open={saveSqlModal.open}
        onOpenChange={(open) => setSaveSqlModal((prev) => ({ ...prev, open }))}
        title="保存或导出 SQL 脚本"
        description="可将当前 SQL 存入本地加密收藏夹（随时复用），或直接导出为 .sql 脚本文件。"
        widthClass="max-w-md"
      >
        <div className="space-y-3 text-xs">
          <div>
            <label className="block text-[var(--text-secondary)] mb-1">名称 / 文件名 *</label>
            <input
              type="text"
              autoFocus
              value={saveSqlModal.title}
              onChange={(e) => setSaveSqlModal((prev) => ({ ...prev, title: e.target.value }))}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  void handleSaveAsSnippet();
                }
              }}
              placeholder="例如：月度订单对账脚本"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
          <div className="grid grid-cols-2 gap-2">
            <div>
              <label className="block text-[var(--text-secondary)] mb-1">分类标签（可选）</label>
              <input
                type="text"
                value={saveSqlModal.category}
                onChange={(e) => setSaveSqlModal((prev) => ({ ...prev, category: e.target.value }))}
                placeholder="如：报表 / 运维"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:outline-none focus:border-[var(--accent-primary)]"
              />
            </div>
            <div>
              <label className="block text-[var(--text-secondary)] mb-1">备注说明（可选）</label>
              <input
                type="text"
                value={saveSqlModal.description}
                onChange={(e) => setSaveSqlModal((prev) => ({ ...prev, description: e.target.value }))}
                placeholder="简要说明用途"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:outline-none focus:border-[var(--accent-primary)]"
              />
            </div>
          </div>
          <div className="flex items-center justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => setSaveSqlModal((prev) => ({ ...prev, open: false }))}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              onClick={() => handleDownloadSqlFile(saveSqlModal.title)}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded border border-sky-500/45 bg-sky-500/12 hover:bg-sky-500/20 text-sky-300 cursor-pointer"
            >
              <Download className="w-3.5 h-3.5" />
              导出 .sql 文件
            </button>
            <button
              type="button"
              disabled={saveSqlModal.saving}
              onClick={() => void handleSaveAsSnippet()}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded font-medium bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white disabled:opacity-50 cursor-pointer"
            >
              {saveSqlModal.saving ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
              保存到收藏夹
            </button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
