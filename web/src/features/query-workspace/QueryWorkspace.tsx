import { useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  AlertCircle,
  BookOpen,
  CheckCircle2,
  Database,
  GitFork,
  ListTree,
  Loader2,
  Play,
  PlugZap,
  RefreshCw,
  ShieldAlert,
  Sparkles,
  Square,
  StepForward,
  TerminalSquare,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type SplitStatementItem } from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { tabRuntime, useTabRuntime } from '@/entities/query/tabRuntimeStore';
import { ensureTabSession } from '@/features/connections/sessionActions';
import { ResultGrid } from '@/features/result-grid/ResultGrid';
import { ExplainPanel } from '@/features/dba/ExplainPanel';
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
  prepareStatementsForRun,
  runStatementsInTab,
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
  const theme = useWorkbenchStore((s) => s.theme);
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const openAIAssistantWith = useWorkbenchStore((s) => s.openAIAssistantWith);
  const rt = useTabRuntime(tab.id);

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
  const [explainBusy, setExplainBusy] = useState(false);
  const [explainAnalyze, setExplainAnalyze] = useState(false);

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

  useEffect(() => {
    const onGlobalKeyDown = (e: KeyboardEvent) => {
      // 1) 若 CodeMirror 编辑器已消费 Mod-r（e.defaultPrevented === true），绝不二次触发！
      // 2) 仅当前激活的查询页签响应全局快捷键，防止多页签并发触发
      if (e.defaultPrevented) return;
      if (useWorkbenchStore.getState().activeTabId !== tab.id) return;
      if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === 'r') {
        const tag = (e.target as HTMLElement | null)?.tagName;
        if (tag === 'INPUT' || tag === 'TEXTAREA') return;
        e.preventDefault();
        triggerRunRef.current(e.shiftKey ? 'current' : 'all');
      }
    };
    window.addEventListener('keydown', onGlobalKeyDown);
    return () => window.removeEventListener('keydown', onGlobalKeyDown);
  }, [tab.id]);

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
        tx: data.tx,
        title: tab.kind === 'query' ? `${tab.connName} · ${data.database}` : tab.title,
      });
      toast.success(`已切换至数据库 ${data.database}`);
    } finally {
      setRebinding(false);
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
    const sqlToRun = rt.lastExecutedSQL || tab.sql;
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
            {tab.sessionStatus === 'open' && (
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
                schema={tab.schema}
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

        {/* 下半区：结果 / 摘要 / 消息 三页签 */}
        <div className="flex-1 min-h-0 flex flex-col">
          <div className="flex items-center justify-between px-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
            <div className="flex items-center gap-1">
              {(
                [
                  { id: 'result', label: `结果${rt.rows.length > 0 ? ` (${rt.rows.length})` : ''}` },
                  { id: 'summary', label: `摘要${rt.summaries.length > 0 ? ` (${rt.summaries.length})` : ''}` },
                  { id: 'messages', label: `消息${rt.messages.length > 0 ? ` (${rt.messages.length})` : ''}` },
                  {
                    id: 'explain',
                    label: `执行计划${rt.explainReport ? ` (${rt.explainReport.diagnostics.length} 建议)` : ''}`,
                  },
                ] as const
              ).map((bt) => (
                <button
                  key={bt.id}
                  type="button"
                  onClick={() =>
                    tabRuntime.update(tab.id, (prev) => ({ ...prev, activeBottomTab: bt.id }))
                  }
                  className={`px-3 py-1.5 text-xs border-b-2 transition-colors cursor-pointer ${
                    rt.activeBottomTab === bt.id
                      ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                      : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  {bt.label}
                </button>
              ))}
            </div>

            {rt.running ? (
              <span className="inline-flex items-center gap-1.5 text-[11px] text-[var(--accent-primary)] pr-2">
                <Loader2 className="w-3 h-3 animate-spin" />
                流式执行中...
              </span>
            ) : rt.summaries.length > 0 ? (() => {
              const last = rt.summaries[rt.summaries.length - 1]!;
              const ts = new Date(last.timestamp).toTimeString().slice(0, 8);
              const isOk = last.status === 'ok';
              const isErr = last.status === 'error';
              return (
                <span
                  className={`inline-flex items-center gap-1.5 text-[11px] font-mono-code pr-2 ${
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
                    {ts} · {isErr ? '执行失败' : last.rowsFetched > 0 ? `返回 ${last.rowsFetched} 行` : `影响 ${last.affectedRows} 行`} · {last.totalMs}ms
                  </span>
                </span>
              );
            })() : null}
          </div>

          <div className="flex-1 min-h-0 overflow-hidden">
            {rt.activeBottomTab === 'result' && (
              <ResultGrid
                tab={tab}
                onRefresh={handleRefreshLastQuery}
                onPageChange={(nextPage, nextPageSize) => {
                  const sqlToRun = rt.lastExecutedSQL || tab.sql;
                  void executePagedInTab(tab.id, sqlToRun, nextPage, nextPageSize, lastParamValues);
                }}
              />
            )}

            {rt.activeBottomTab === 'summary' && (
              <div className="h-full overflow-auto p-2">
                {rt.summaries.length === 0 ? (
                  <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
                    暂无语句执行摘要
                  </div>
                ) : (
                  <table className="w-full text-xs border-collapse">
                    <thead>
                      <tr className="border-b border-[var(--border-subtle)] bg-[var(--grid-header-bg)] text-left text-[var(--text-secondary)]">
                        <th className="py-1.5 px-2.5 w-20">状态</th>
                        <th className="py-1.5 px-2.5 w-20">时间</th>
                        <th className="py-1.5 px-2.5">SQL 语句</th>
                        <th className="py-1.5 px-2.5 w-24 text-right">返回/影响</th>
                        <th className="py-1.5 px-2.5 w-20 text-right">查询</th>
                        <th className="py-1.5 px-2.5 w-20 text-right">拉取</th>
                        <th className="py-1.5 px-2.5 w-20 text-right">总耗时</th>
                      </tr>
                    </thead>
                    <tbody>
                      {rt.summaries.map((s) => (
                        <tr
                          key={s.queryId}
                          className="border-b border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/40"
                        >
                          <td className="py-1.5 px-2.5">
                            {s.status === 'ok' && (
                              <span className="inline-flex items-center gap-1 text-[var(--accent-success)]">
                                <CheckCircle2 className="w-3.5 h-3.5" /> 成功
                              </span>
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
                              <span className="inline-flex items-center gap-1 text-[var(--accent-danger)]">
                                <XCircle className="w-3.5 h-3.5" /> 失败
                              </span>
                            )}
                          </td>
                          <td className="py-1.5 px-2.5 font-mono-code text-[var(--text-muted)]">
                            {new Date(s.timestamp).toTimeString().slice(0, 8)}
                          </td>
                          <td className="py-1.5 px-2.5 font-mono-code max-w-md truncate" title={s.errorMessage || s.sql}>
                            <div>{s.sql}</div>
                            {s.errorMessage && (
                              <div className="text-[11px] text-[var(--accent-danger)] mt-0.5 truncate">
                                {s.errorMessage}
                              </div>
                            )}
                          </td>
                          <td className="py-1.5 px-2.5 text-right font-mono-code">
                            {s.rowsFetched > 0 ? `${s.rowsFetched} 行` : `${s.affectedRows} 行`}
                          </td>
                          <td className="py-1.5 px-2.5 text-right font-mono-code text-[var(--text-secondary)]">
                            {s.queryMs}ms
                          </td>
                          <td className="py-1.5 px-2.5 text-right font-mono-code text-[var(--text-secondary)]">
                            {s.fetchMs}ms
                          </td>
                          <td className="py-1.5 px-2.5 text-right font-mono-code font-medium">
                            {s.totalMs}ms
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </div>
            )}

            {rt.activeBottomTab === 'messages' && (
              <div className="h-full overflow-auto p-3 font-mono-code text-xs space-y-1 bg-[var(--bg-canvas)]">
                {rt.messages.length === 0 ? (
                  <div className="h-full flex items-center justify-center text-[var(--text-muted)] gap-1.5">
                    <TerminalSquare className="w-4 h-4 opacity-50" />
                    暂无执行日志
                  </div>
                ) : (
                  rt.messages.map((line, i) => (
                    <div
                      key={i}
                      className={
                        line.includes('错误')
                          ? 'text-[var(--accent-danger)]'
                          : line.includes('成功')
                            ? 'text-[var(--accent-success)]'
                            : 'text-[var(--text-secondary)]'
                      }
                    >
                      {line}
                    </div>
                  ))
                )}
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
    </div>
  );
}
