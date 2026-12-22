import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  ArrowDownToLine,
  ArrowRight,
  ArrowUpFromLine,
  Bug,
  CheckCircle2,
  Code2,
  Copy,
  Edit3,
  GitCompare,
  Info,
  Play,
  Plus,
  RefreshCw,
  Save,
  ShieldCheck,
  Sparkles,
  Square,
  Terminal,
  Trash2,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import { safeCopyText } from '@/shared/lib/clipboard';
import {
  extractApiError,
  type CompileDiagnostic,
  type DebugState,
  type DebugVariable,
  type ExecuteResult,
  type ParamInput,
  type ParamOutput,
  type ProbeResult,
  type ResultSetPayload,
  type RoutineInfo,
  type ServerNotice,
} from '@/shared/api/types';
import { toast } from '@/shared/ui/Toast';
import { QuickHelpButton } from '@/features/help/QuickHelpDrawer';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { ensureTabSession, openNewQueryTab } from '@/features/connections/sessionActions';
import { useWSConnectionStore } from '@/features/query-workspace/wsQueryBridge';
import { RoutineCodeEditor, type RoutineCodeEditorHandle } from './RoutineCodeEditor';

interface RoutineStudioWorkspaceProps {
  tab: WorkbenchTab;
}

type RightPanelTab = 'params' | 'debug';
type BottomPanelTab = 'results' | 'problems' | 'output' | 'sql';

interface TimestampedNotice extends ServerNotice {
  ts: string;
}

function formatWireCell(val: unknown): string {
  if (val === null || val === undefined) return 'NULL';
  if (typeof val === 'object') {
    const obj = val as Record<string, unknown>;
    if (typeof obj.$bytes === 'string') {
      return `<BLOB ${String(obj.len ?? '')}B>`;
    }
    return JSON.stringify(val);
  }
  return String(val);
}

function nowTimeStr(): string {
  const d = new Date();
  return d.toTimeString().slice(0, 8);
}

/** 计算简单的行级源码差异预览（本地编辑 vs 数据库线上源码） */
function computeLineDiff(online: string, local: string): Array<{ type: 'same' | 'add' | 'del'; line: string }> {
  const a = online.replace(/\r\n/g, '\n').split('\n');
  const b = local.replace(/\r\n/g, '\n').split('\n');
  const out: Array<{ type: 'same' | 'add' | 'del'; line: string }> = [];
  const maxLen = Math.max(a.length, b.length);
  for (let i = 0; i < maxLen; i++) {
    const la = a[i];
    const lb = b[i];
    if (la === lb && la !== undefined) {
      out.push({ type: 'same', line: la });
    } else {
      if (la !== undefined) out.push({ type: 'del', line: la });
      if (lb !== undefined) out.push({ type: 'add', line: lb });
    }
  }
  return out;
}

export function RoutineStudioWorkspace({ tab }: RoutineStudioWorkspaceProps) {
  const theme = useWorkbenchStore((s) => s.theme);
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const bumpCatalogRefresh = useWorkbenchStore((s) => s.bumpCatalogRefresh);
  const openAIAssistantWith = useWorkbenchStore((s) => s.openAIAssistantWith);
  const wsStatus = useWSConnectionStore((s) => s.status);
  const wsHasEverConnected = useWSConnectionStore((s) => s.hasEverConnected);

  const editorRef = useRef<RoutineCodeEditorHandle | null>(null);

  const [source, setSource] = useState(tab.sql || '');
  const [onlineSource, setOnlineSource] = useState('');
  const [showDiff, setShowDiff] = useState(false);
  const [loading, setLoading] = useState(false);
  const [compiling, setCompiling] = useState(false);
  const [executing, setExecuting] = useState(false);
  const [debugBusy, setDebugBusy] = useState(false);

  const [info, setInfo] = useState<RoutineInfo | null>(null);
  const [versionNotes, setVersionNotes] = useState<string[]>([]);
  const [probe, setProbe] = useState<ProbeResult | null>(null);
  const [showNotesBanner, setShowNotesBanner] = useState(true);

  const [compileDebugFlag, setCompileDebugFlag] = useState(true);
  const [rollbackAfter, setRollbackAfter] = useState(true);
  const [allowMySQLInstrumented, setAllowMySQLInstrumented] = useState(false);

  const [params, setParams] = useState<ParamInput[]>([]);
  const [breakpoints, setBreakpoints] = useState<number[]>([]);
  const [diagnostics, setDiagnostics] = useState<CompileDiagnostic[]>([]);
  const [notices, setNotices] = useState<TimestampedNotice[]>([]);
  const [outputs, setOutputs] = useState<ParamOutput[]>([]);
  const [resultSets, setResultSets] = useState<ResultSetPayload[]>([]);
  const [activeResultIdx, setActiveResultIdx] = useState(0);
  const [generatedSQL, setGeneratedSQL] = useState('');
  const [execSummary, setExecSummary] = useState<string>('');

  const [debugState, setDebugState] = useState<DebugState | null>(null);
  const [editingVar, setEditingVar] = useState<{ name: string; value: string } | null>(null);

  const [rightTab, setRightTab] = useState<RightPanelTab>(tab.routineInitialPanel ?? 'params');
  const [bottomTab, setBottomTab] = useState<BottomPanelTab>('results');

  const isDebugActive = Boolean(
    debugState &&
      (debugState.status === 'starting' ||
        debugState.status === 'running' ||
        debugState.status === 'paused'),
  );
  const isPaused = debugState?.status === 'paused';

  const isOracleFamily =
    tab.driver === 'oracle' ||
    tab.driver === 'dm' ||
    tab.driver === 'oceanbase_oracle' ||
    tab.driver === 'polardb_o';

  const dirty = onlineSource !== '' && source !== onlineSource;

  const appendNotices = useCallback((items: ServerNotice[]) => {
    if (!items || items.length === 0) return;
    const ts = nowTimeStr();
    setNotices((prev) => [...prev, ...items.map((n) => ({ ...n, ts }))]);
  }, []);

  // 从 RoutineInfo 初始化或同步参数表单（保留用户已填测试值）
  const syncParamsFromInfo = useCallback((rt: RoutineInfo | null) => {
    if (!rt?.params) return;
    setParams((prev) => {
      const prevMap = new Map(prev.map((p) => [p.name.toLowerCase(), p]));
      return rt.params!.map((rp) => {
        const old = prevMap.get(rp.name.toLowerCase());
        return {
          name: rp.name,
          type: rp.type ?? '',
          mode: rp.mode || 'IN',
          value: old ? old.value : (rp.default_expr ?? ''),
          is_null: old ? old.is_null : false,
          is_raw: old ? old.is_raw : false,
        };
      });
    });
  }, []);

  // 首次会话就绪后自动拉取程序体源码/模板与调试能力探测
  const loadRoutineAndProbe = useCallback(
    async (forceRefresh = false) => {
      if (tab.sessionStatus !== 'open' || !tab.sessionId) return;
      setLoading(true);
      try {
        if (tab.routineMode === 'create' && !info && !forceRefresh && !tab.sql) {
          const tplRes = await apiClient.POST('/api/v1/sessions/{session_id}/routines/template', {
            params: { path: { session_id: tab.sessionId } },
            body: {
              kind: tab.routineKind ?? 'function',
              schema: tab.schema || undefined,
              name: tab.routineName || undefined,
            },
          });
          if (tplRes.data) {
            setSource(tplRes.data.source);
            setOnlineSource('');
            setVersionNotes(tplRes.data.version_notes ?? []);
            updateTab(tab.id, { sql: tplRes.data.source });
          }
        } else if (tab.routineName) {
          const detRes = await apiClient.GET('/api/v1/sessions/{session_id}/routines/detail', {
            params: {
              path: { session_id: tab.sessionId },
              query: {
                kind: tab.routineKind ?? 'function',
                name: tab.routineName,
                schema: tab.schema || undefined,
                oid: tab.routineOID || undefined,
              },
            },
          });
          if (detRes.error) {
            toast.error(extractApiError(detRes.error, '加载程序体源码失败'));
          } else if (detRes.data) {
            setInfo(detRes.data.info);
            setOnlineSource(detRes.data.source);
            if (forceRefresh || !source) {
              setSource(detRes.data.source);
              updateTab(tab.id, { sql: detRes.data.source });
            }
            setVersionNotes(detRes.data.version_notes ?? []);
            syncParamsFromInfo(detRes.data.info);
          }
        }

        // 探测服务端调试器就绪状态
        const probeRes = await apiClient.GET('/api/v1/sessions/{session_id}/debug/probe', {
          params: {
            path: { session_id: tab.sessionId },
            query: {
              schema: tab.schema || undefined,
              name: tab.routineName || undefined,
              kind: tab.routineKind || undefined,
            },
          },
        });
        if (probeRes.data) {
          setProbe(probeRes.data);
        }
      } finally {
        setLoading(false);
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [tab.sessionStatus, tab.sessionId, tab.routineMode, tab.routineKind, tab.routineName, tab.routineOID, tab.schema],
  );

  useEffect(() => {
    if (tab.sessionStatus === 'open') {
      void loadRoutineAndProbe(false);
    }
  }, [tab.sessionStatus, loadRoutineAndProbe]);

  // 订阅 WS 实时日志与调试器状态事件
  useEffect(() => {
    return streamWS.onMessage((env) => {
      if (env.type === 'routine.notice' && env.payload) {
        const p = env.payload as { session_id?: string; notice?: ServerNotice };
        if (p.session_id === tab.sessionId && p.notice) {
          appendNotices([p.notice]);
        }
      } else if (env.type === 'debug.output' && env.payload) {
        const p = env.payload as { debug_id?: string; notice?: ServerNotice };
        if (debugState?.debug_id && p.debug_id === debugState.debug_id && p.notice) {
          appendNotices([p.notice]);
        }
      } else if (env.type === 'debug.state' && env.payload) {
        const st = env.payload as DebugState;
        if (debugState?.debug_id && st.debug_id === debugState.debug_id) {
          setDebugState(st);
          if (st.outputs?.length) setOutputs(st.outputs);
          if (st.result_sets?.length) {
            setResultSets(st.result_sets);
            setActiveResultIdx(0);
          }
        }
      }
    });
  }, [tab.sessionId, debugState?.debug_id, appendNotices]);

  // 组件卸载时若仍有活跃调试会话，自动发送中止释放双物理连接
  const debugIdRef = useRef<string | null>(null);
  debugIdRef.current = isDebugActive && debugState ? debugState.debug_id : null;
  useEffect(() => {
    return () => {
      const id = debugIdRef.current;
      if (id) {
        void apiClient.DELETE('/api/v1/debug/sessions/{debug_id}', {
          params: { path: { debug_id: id } },
        });
      }
    };
  }, []);

  // 编译并保存部署
  const handleCompile = useCallback(async () => {
    if (tab.sessionStatus !== 'open' || !source.trim()) return;
    setCompiling(true);
    try {
      const res = await apiClient.POST('/api/v1/sessions/{session_id}/routines/compile', {
        params: { path: { session_id: tab.sessionId } },
        body: {
          kind: info?.kind ?? tab.routineKind ?? 'function',
          schema: info?.schema || tab.schema || undefined,
          name: info?.name || tab.routineName || undefined,
          oid: info?.oid || tab.routineOID || undefined,
          source,
          compile_debug: isOracleFamily ? compileDebugFlag : undefined,
        },
      });
      if (res.error) {
        toast.error(extractApiError(res.error, '编译请求失败'));
        return;
      }
      const data = res.data;
      if (!data) return;

      setDiagnostics(data.diagnostics ?? []);
      if (data.notices?.length) appendNotices(data.notices);

      if (data.success) {
        setOnlineSource(source);
        toast.success(`编译部署成功 (${data.duration_ms} ms)`);
        if (data.refreshed_info) {
          setInfo(data.refreshed_info);
          syncParamsFromInfo(data.refreshed_info);
          const nextTitle = data.refreshed_info.schema
            ? `${data.refreshed_info.schema}.${data.refreshed_info.name}`
            : data.refreshed_info.name;
          updateTab(tab.id, {
            title: nextTitle,
            routineMode: 'edit',
            routineName: data.refreshed_info.name,
            routineKind: data.refreshed_info.kind,
            routineOID: data.refreshed_info.oid ?? '',
            schema: data.refreshed_info.schema ?? tab.schema,
            sql: source,
          });
        }
        bumpCatalogRefresh();
        if (data.diagnostics.length > 0) {
          setBottomTab('problems');
        }
      } else {
        setBottomTab('problems');
        const firstErr = data.diagnostics[0];
        if (firstErr?.line && firstErr.line > 0) {
          editorRef.current?.scrollToLine(firstErr.line, firstErr.column || 1);
        }
        toast.error(data.error?.message ?? '编译失败，请查看下方诊断面板');
      }
    } finally {
      setCompiling(false);
    }
  }, [
    tab.sessionStatus,
    tab.sessionId,
    tab.routineKind,
    tab.schema,
    tab.routineName,
    tab.routineOID,
    tab.id,
    source,
    info,
    isOracleFamily,
    compileDebugFlag,
    appendNotices,
    syncParamsFromInfo,
    updateTab,
    bumpCatalogRefresh,
  ]);

  // 参数化试跑
  const handleExecute = useCallback(async () => {
    if (tab.sessionStatus !== 'open') return;
    const targetName = info?.name || tab.routineName;
    if (!targetName) {
      toast.error('请先点击「编译保存」创建该过程或函数后再试跑');
      return;
    }
    setExecuting(true);
    setNotices([]);
    try {
      const res = await apiClient.POST('/api/v1/sessions/{session_id}/routines/execute', {
        params: { path: { session_id: tab.sessionId } },
        body: {
          kind: info?.kind ?? tab.routineKind ?? 'function',
          schema: info?.schema || tab.schema || undefined,
          name: targetName,
          oid: info?.oid || tab.routineOID || undefined,
          sub_kind: info?.sub_kind || undefined,
          return_type: info?.return_type || undefined,
          params,
          rollback_after: rollbackAfter,
          max_rows: 500,
        },
      });
      if (res.error) {
        toast.error(extractApiError(res.error, '试跑调用失败'));
        return;
      }
      const data: ExecuteResult | undefined = res.data;
      if (!data) return;

      setGeneratedSQL(data.generated_sql ?? '');
      setOutputs(data.outputs ?? []);
      setResultSets(data.result_sets ?? []);
      setActiveResultIdx(0);
      setDiagnostics(data.diagnostics ?? []);
      if (data.notices?.length) {
        setNotices(data.notices.map((n) => ({ ...n, ts: nowTimeStr() })));
      }

      if (data.success) {
        const rbTag = data.rolled_back ? ' · 已沙箱自动回滚' : '';
        setExecSummary(`执行成功 · ${data.duration_ms} ms${rbTag}`);
        toast.success(`试跑完成 (${data.duration_ms} ms)${rbTag}`);
        if ((data.outputs?.length ?? 0) > 0 || (data.result_sets?.length ?? 0) > 0) {
          setBottomTab('results');
        } else if ((data.notices?.length ?? 0) > 0) {
          setBottomTab('output');
        }
      } else {
        setExecSummary(`执行失败 · ${data.error?.message ?? ''}`);
        setBottomTab('problems');
        if (data.diagnostics?.[0]?.line) {
          editorRef.current?.scrollToLine(data.diagnostics[0].line, data.diagnostics[0].column || 1);
        }
        toast.error(data.error?.message ?? '试跑执行出错');
      }
    } finally {
      setExecuting(false);
    }
  }, [tab.sessionStatus, tab.sessionId, tab.routineKind, tab.schema, tab.routineName, tab.routineOID, info, params, rollbackAfter]);

  // 切换断点（若正在调试则实时同步到服务端）
  const handleToggleBreakpoint = useCallback(
    async (lineNo: number) => {
      const next = breakpoints.includes(lineNo)
        ? breakpoints.filter((b) => b !== lineNo)
        : [...breakpoints, lineNo].sort((a, b) => a - b);
      setBreakpoints(next);
      if (isDebugActive && debugState?.debug_id) {
        const res = await apiClient.PUT('/api/v1/debug/sessions/{debug_id}/breakpoints', {
          params: { path: { debug_id: debugState.debug_id } },
          body: { breakpoints: next },
        });
        if (res.error) {
          toast.error(extractApiError(res.error, '同步断点失败'));
        }
      }
    },
    [breakpoints, isDebugActive, debugState?.debug_id],
  );

  // 启动调试会话
  const handleStartDebug = useCallback(async () => {
    if (tab.sessionStatus !== 'open') return;
    const targetName = info?.name || tab.routineName;
    if (!targetName) {
      toast.error('请先编译保存对象后再启动调试');
      return;
    }
    if (probe && !probe.ready) {
      toast.error(probe.message || '当前数据库调试环境尚未就绪');
      setShowNotesBanner(true);
      return;
    }
    if (probe?.mode === 'instrumented' && !allowMySQLInstrumented) {
      setAllowMySQLInstrumented(true);
      setRightTab('debug');
      toast.info('MySQL 沙箱插桩模式将在当前库创建 __dbstudio_dbg_* 临时对象（结束自动清理），请再次点击「启动调试」确认执行');
      return;
    }
    if (dirty) {
      toast.info('提示：本地源码有未编译修改，建议先按 Ctrl+S 编译部署，否则行号可能与库内版本不一致');
    }

    setDebugBusy(true);
    setRightTab('debug');
    setNotices([]);
    try {
      const res = await apiClient.POST('/api/v1/debug/sessions', {
        body: {
          session_id: tab.sessionId,
          owner_client_id: streamWS.getClientID() ?? undefined,
          kind: info?.kind ?? tab.routineKind ?? 'function',
          schema: info?.schema || tab.schema || undefined,
          name: targetName,
          oid: info?.oid || tab.routineOID || undefined,
          sub_kind: info?.sub_kind || undefined,
          return_type: info?.return_type || undefined,
          source,
          params,
          breakpoints,
          rollback_after: rollbackAfter,
          allow_instrumented: probe?.mode === 'instrumented' ? true : undefined,
        },
      });
      if (res.error) {
        toast.error(extractApiError(res.error, '启动调试会话失败'));
        return;
      }
      const st = res.data;
      if (!st) return;
      setDebugState(st);
      if (st.generated_sql) setGeneratedSQL(st.generated_sql);
      if (st.outputs?.length) setOutputs(st.outputs);
      if (st.result_sets?.length) {
        setResultSets(st.result_sets);
        setActiveResultIdx(0);
      }
      if (st.notices?.length) {
        setNotices(st.notices.map((n) => ({ ...n, ts: nowTimeStr() })));
      }
      if (st.status === 'paused') {
        toast.success(`已在第 ${st.current_line} 行暂停`);
      } else if (st.status === 'finished') {
        toast.success(`调试运行完成${st.rolled_back ? '（已沙箱回滚）' : ''}`);
        setBottomTab('results');
      } else if (st.status === 'error') {
        toast.error(st.error?.message ?? '调试执行出错');
        setBottomTab('problems');
      }
    } finally {
      setDebugBusy(false);
    }
  }, [
    tab.sessionStatus,
    tab.sessionId,
    tab.routineKind,
    tab.schema,
    tab.routineName,
    tab.routineOID,
    info,
    probe,
    allowMySQLInstrumented,
    dirty,
    source,
    params,
    breakpoints,
    rollbackAfter,
  ]);

  // 单步控制
  const handleStep = useCallback(
    async (action: 'continue' | 'step_over' | 'step_into' | 'step_out') => {
      if (!debugState?.debug_id || !isPaused || debugBusy) return;
      setDebugBusy(true);
      try {
        const res = await apiClient.POST('/api/v1/debug/sessions/{debug_id}/step', {
          params: { path: { debug_id: debugState.debug_id } },
          body: { action },
        });
        if (res.error) {
          toast.error(extractApiError(res.error, '单步控制失败'));
          return;
        }
        const st = res.data;
        if (!st) return;
        setDebugState(st);
        if (st.outputs?.length) setOutputs(st.outputs);
        if (st.result_sets?.length) {
          setResultSets(st.result_sets);
          setActiveResultIdx(0);
        }
        if (st.status === 'finished') {
          toast.success(`调试执行完毕${st.rolled_back ? '（已自动回滚事务）' : ''}`);
          setBottomTab('results');
        } else if (st.status === 'error') {
          toast.error(st.error?.message ?? '调试执行异常终止');
        }
      } finally {
        setDebugBusy(false);
      }
    },
    [debugState?.debug_id, isPaused, debugBusy],
  );

  // 停止调试
  const handleStopDebug = useCallback(async () => {
    if (!debugState?.debug_id) return;
    setDebugBusy(true);
    try {
      const res = await apiClient.DELETE('/api/v1/debug/sessions/{debug_id}', {
        params: { path: { debug_id: debugState.debug_id } },
      });
      if (res.data) {
        setDebugState(res.data);
      } else {
        setDebugState((prev) => (prev ? { ...prev, status: 'aborted', current_line: 0 } : null));
      }
      toast.info('已终止调试会话并释放数据库连接');
    } finally {
      setDebugBusy(false);
    }
  }, [debugState?.debug_id]);

  // 在线修改局部变量值
  const handleSaveVariable = useCallback(async () => {
    if (!editingVar || !debugState?.debug_id) return;
    setDebugBusy(true);
    try {
      const res = await apiClient.POST('/api/v1/debug/sessions/{debug_id}/variables', {
        params: { path: { debug_id: debugState.debug_id } },
        body: { name: editingVar.name, value: editingVar.value },
      });
      if (res.error) {
        toast.error(extractApiError(res.error, '修改变量值失败'));
        return;
      }
      if (res.data?.variables) {
        setDebugState((prev) => (prev ? { ...prev, variables: res.data!.variables } : prev));
        toast.success(`已将变量 ${editingVar.name} 更新为 ${editingVar.value}`);
      }
      setEditingVar(null);
    } finally {
      setDebugBusy(false);
    }
  }, [editingVar, debugState?.debug_id]);

  const diffRows = useMemo(
    () => (showDiff ? computeLineDiff(onlineSource, source) : []),
    [showDiff, onlineSource, source],
  );

  const errorCount = diagnostics.filter((d) => d.severity === 'error' || !d.severity).length;
  const warnCount = diagnostics.filter((d) => d.severity === 'warning').length;

  return (
    <div className="h-full w-full flex flex-col bg-[var(--bg-canvas)] text-[var(--text-primary)] overflow-hidden">
      {/* 顶部专业动作条 */}
      <div className="flex flex-wrap items-center gap-1.5 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        {/* 对象身份与状态徽章 */}
        <div className="flex items-center gap-1.5 mr-2">
          <Code2 className="w-4 h-4 text-amber-400 shrink-0" />
          <span className="text-xs font-semibold truncate max-w-[200px]">
            {info?.name || tab.routineName || '未命名程序体'}
          </span>
          <span className="px-1.5 py-0.5 rounded text-[10px] uppercase font-mono-code bg-[var(--bg-elevated)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
            {info?.kind || tab.routineKind || 'function'}
          </span>
          {info?.language && (
            <span className="px-1.5 py-0.5 rounded text-[10px] font-mono-code bg-sky-500/15 text-sky-400">
              {info.language}
            </span>
          )}
          {info?.status && (
            <span
              className={`px-1.5 py-0.5 rounded text-[10px] font-semibold ${
                info.status === 'INVALID'
                  ? 'bg-red-500/20 text-red-400'
                  : 'bg-emerald-500/15 text-emerald-400'
              }`}
            >
              {info.status}
            </span>
          )}
          {dirty && (
            <span className="text-[10px] text-amber-400" title="本地源码与数据库线上版本不一致">
              ● 未编译
            </span>
          )}
        </div>

        {/* 会话重连提示 */}
        {tab.sessionStatus !== 'open' ? (
          <button
            type="button"
            onClick={() => void ensureTabSession(tab.id)}
            className="px-2 py-1 rounded text-xs bg-amber-500/20 text-amber-300 hover:bg-amber-500/30 cursor-pointer"
          >
            {tab.sessionStatus === 'connecting' ? '正在连接会话...' : '重新连接会话'}
          </button>
        ) : wsHasEverConnected && wsStatus !== 'open' ? (
          <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] bg-amber-500/15 text-amber-400">
            <span className="w-1.5 h-1.5 rounded-full bg-amber-400 animate-pulse" />
            等待 WS 重连
          </span>
        ) : null}

        {/* 编译与部署 */}
        <button
          type="button"
          data-testid="routine-compile-btn"
          disabled={compiling || tab.sessionStatus !== 'open' || isDebugActive}
          onClick={() => void handleCompile()}
          className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs font-medium bg-[var(--accent-primary)] text-white hover:opacity-90 disabled:opacity-45 cursor-pointer"
          title="编译并部署到数据库 (Ctrl/Cmd + S)"
        >
          <Save className="w-3.5 h-3.5" />
          {compiling ? '编译中...' : '编译部署'}
        </button>

        {isOracleFamily && (
          <label
            className="inline-flex items-center gap-1 text-[11px] text-[var(--text-secondary)] px-1.5 cursor-pointer select-none"
            title="编译成功后自动附加 ALTER ... COMPILE DEBUG 符号"
          >
            <input
              type="checkbox"
              checked={compileDebugFlag}
              onChange={(e) => setCompileDebugFlag(e.target.checked)}
              className="accent-[var(--accent-primary)]"
            />
            DEBUG符号
          </label>
        )}

        {/* 试跑 */}
        <button
          type="button"
          data-testid="routine-run-btn"
          disabled={executing || tab.sessionStatus !== 'open' || isDebugActive}
          onClick={() => void handleExecute()}
          className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs font-medium bg-emerald-600 text-white hover:bg-emerald-500 disabled:opacity-45 cursor-pointer"
          title="使用右侧参数表单试跑"
        >
          <Play className="w-3.5 h-3.5" />
          {executing ? '执行中...' : '试跑'}
        </button>

        {/* 事务回滚沙箱开关 */}
        <label
          className="inline-flex items-center gap-1 text-[11px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-elevated)] text-[var(--text-secondary)] cursor-pointer select-none"
          title="在独立事务中执行，结束后自动 ROLLBACK 防止污染业务数据"
        >
          <input
            type="checkbox"
            checked={rollbackAfter}
            onChange={(e) => setRollbackAfter(e.target.checked)}
            disabled={isDebugActive}
            className="accent-emerald-500"
          />
          <ShieldCheck className="w-3.5 h-3.5 text-emerald-400" />
          沙箱回滚
        </label>

        <div className="h-4 w-px bg-[var(--border-subtle)] mx-1" />

        {/* 调试器控制组 */}
        {!isDebugActive ? (
          <button
            type="button"
            data-testid="routine-debug-start-btn"
            disabled={debugBusy || tab.sessionStatus !== 'open' || !probe?.supported}
            onClick={() => void handleStartDebug()}
            className={`inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs font-medium cursor-pointer disabled:opacity-45 ${
              probe?.ready
                ? 'bg-amber-600 text-white hover:bg-amber-500'
                : 'bg-[var(--bg-elevated)] text-[var(--text-secondary)] border border-[var(--border-subtle)]'
            }`}
            title={probe?.message ?? '启动单步断点调试 (F5)'}
          >
            <Bug className="w-3.5 h-3.5" />
            {debugBusy
              ? '启动调试...'
              : probe?.mode === 'instrumented'
                ? allowMySQLInstrumented
                  ? '确认插桩调试'
                  : '插桩调试'
                : '断点调试'}
          </button>
        ) : (
          <div className="inline-flex items-center gap-1 bg-amber-500/15 border border-amber-500/35 rounded px-1.5 py-0.5">
            <span className="text-[11px] font-medium text-amber-400 px-1">
              {isPaused ? `暂停于第 ${debugState?.current_line || '-'} 行` : '调试运行中...'}
            </span>
            <button
              type="button"
              data-testid="debug-continue-btn"
              disabled={!isPaused || debugBusy}
              onClick={() => void handleStep('continue')}
              className="p-1 rounded hover:bg-amber-500/25 text-emerald-400 disabled:opacity-40 cursor-pointer"
              title="继续执行到下一断点 (F5)"
            >
              <Play className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              data-testid="debug-step-over-btn"
              disabled={!isPaused || debugBusy}
              onClick={() => void handleStep('step_over')}
              className="p-1 rounded hover:bg-amber-500/25 text-sky-400 disabled:opacity-40 cursor-pointer"
              title="单步步过 Step Over (F10)"
            >
              <ArrowRight className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              data-testid="debug-step-into-btn"
              disabled={!isPaused || debugBusy}
              onClick={() => void handleStep('step_into')}
              className="p-1 rounded hover:bg-amber-500/25 text-sky-400 disabled:opacity-40 cursor-pointer"
              title="单步步入 Step Into (F11)"
            >
              <ArrowDownToLine className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              data-testid="debug-step-out-btn"
              disabled={!isPaused || debugBusy}
              onClick={() => void handleStep('step_out')}
              className="p-1 rounded hover:bg-amber-500/25 text-sky-400 disabled:opacity-40 cursor-pointer"
              title="步出当前栈帧 Step Out (Shift+F11)"
            >
              <ArrowUpFromLine className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              data-testid="debug-stop-btn"
              disabled={debugBusy}
              onClick={() => void handleStopDebug()}
              className="p-1 rounded hover:bg-red-500/25 text-red-400 disabled:opacity-40 cursor-pointer"
              title="中止调试并释放连接 (Shift+F5)"
            >
              <Square className="w-3.5 h-3.5" />
            </button>
          </div>
        )}

        <div className="flex-1" />

        {/* 右侧辅助工具 */}
        {onlineSource && (
          <button
            type="button"
            onClick={() => setShowDiff((v) => !v)}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-xs border cursor-pointer ${
              showDiff
                ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--accent-primary)]'
                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="对比本地改动与数据库线上源码"
          >
            <GitCompare className="w-3.5 h-3.5" />
            源码 Diff
          </button>
        )}

        <button
          type="button"
          disabled={loading || tab.sessionStatus !== 'open' || isDebugActive}
          onClick={() => void loadRoutineAndProbe(true)}
          className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
          title="重新从数据库加载最新源码与元数据"
        >
          <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
          重载
        </button>

        <button
          type="button"
          onClick={() =>
            openAIAssistantWith({
              mode: 'assist',
              dialect: tab.driver,
              sql: source,
              prompt: `请帮我审查并优化这段 ${tab.driver} 存储过程/函数源码，指出潜在逻辑或性能问题。`,
            })
          }
          className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] text-purple-400 hover:bg-purple-500/10 cursor-pointer"
          title="用 AI 助手审查、修复或异构转换该程序体"
        >
          <Sparkles className="w-3.5 h-3.5" />
          AI 审查
        </button>

        <QuickHelpButton
          topicId="routine-debug"
          label="调试帮助"
          title="查看各数据库存储过程调试能力矩阵与 pldbgapi 配置指南"
          className="px-1.5 py-1"
        />
      </div>

      {/* 方言版本与调试环境提示条（可一键关闭） */}
      {showNotesBanner && (versionNotes.length > 0 || (probe && !probe.ready)) && (
        <div className="px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 text-[11px] flex items-start gap-2 shrink-0">
          <Info className="w-3.5 h-3.5 text-sky-400 mt-0.5 shrink-0" />
          <div className="flex-1 space-y-1 text-[var(--text-secondary)]">
            {versionNotes.map((n, i) => (
              <div key={i}>{n}</div>
            ))}
            {probe && !probe.ready && probe.setup_hints && probe.setup_hints.length > 0 && (
              <div className="mt-1 p-1.5 rounded bg-amber-500/10 border border-amber-500/30 text-amber-300 space-y-0.5">
                <div className="font-medium flex items-center gap-1">
                  <AlertTriangle className="w-3 h-3" />
                  {probe.message}
                </div>
                {probe.setup_hints.map((h, i) => (
                  <div key={i} className="font-mono-code text-[11px] pl-4">
                    • {h}
                  </div>
                ))}
              </div>
            )}
          </div>
          <button
            type="button"
            onClick={() => setShowNotesBanner(false)}
            className="text-[10px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
          >
            收起
          </button>
        </div>
      )}

      {/* 主体：左编辑器 + 右参数/调试面板 */}
      <div className="flex-1 min-h-0 flex overflow-hidden">
        {/* 左侧编辑器或 Diff 视图 */}
        <div className="flex-1 min-w-0 flex flex-col border-r border-[var(--border-subtle)] overflow-hidden">
          {showDiff ? (
            <div className="flex-1 overflow-auto p-3 font-mono-code text-xs bg-[var(--bg-canvas)] space-y-0.5">
              <div className="text-[11px] text-[var(--text-muted)] mb-2">
                红色为数据库线上原文，绿色为本地修改内容
              </div>
              {diffRows.map((row, idx) => (
                <div
                  key={idx}
                  className={`px-2 py-0.5 whitespace-pre ${
                    row.type === 'add'
                      ? 'bg-emerald-500/15 text-emerald-300'
                      : row.type === 'del'
                        ? 'bg-red-500/15 text-red-300'
                        : 'text-[var(--text-secondary)]'
                  }`}
                >
                  {row.type === 'add' ? '+ ' : row.type === 'del' ? '- ' : '  '}
                  {row.line}
                </div>
              ))}
            </div>
          ) : (
            <div className="flex-1 min-h-0 overflow-hidden">
              <RoutineCodeEditor
                ref={editorRef}
                value={source}
                driver={tab.driver}
                theme={theme}
                breakpoints={breakpoints}
                activeLine={isPaused ? (debugState?.current_line ?? 0) : 0}
                diagnostics={diagnostics}
                readOnly={isDebugActive}
                onChange={(next) => {
                  setSource(next);
                  updateTab(tab.id, { sql: next });
                }}
                onToggleBreakpoint={(ln) => void handleToggleBreakpoint(ln)}
                onCompileShortcut={() => void handleCompile()}
                onContinueShortcut={() => {
                  if (isPaused) void handleStep('continue');
                  else if (!isDebugActive) void handleStartDebug();
                }}
                onStepOverShortcut={() => void handleStep('step_over')}
                onStepIntoShortcut={() => void handleStep('step_into')}
                onStepOutShortcut={() => void handleStep('step_out')}
                onStopDebugShortcut={() => void handleStopDebug()}
              />
            </div>
          )}
        </div>

        {/* 右侧：试跑参数 / 调试器面板 */}
        <div className="w-[340px] shrink-0 flex flex-col bg-[var(--bg-surface)] overflow-hidden">
          <div className="flex items-center border-b border-[var(--border-subtle)] px-2 pt-1 gap-1 shrink-0">
            <button
              type="button"
              onClick={() => setRightTab('params')}
              className={`px-2.5 py-1.5 text-xs font-medium border-b-2 cursor-pointer ${
                rightTab === 'params'
                  ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                  : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
              }`}
            >
              试跑参数 ({params.length})
            </button>
            <button
              type="button"
              onClick={() => setRightTab('debug')}
              className={`inline-flex items-center gap-1 px-2.5 py-1.5 text-xs font-medium border-b-2 cursor-pointer ${
                rightTab === 'debug'
                  ? 'border-amber-400 text-[var(--text-primary)]'
                  : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
              }`}
            >
              <Bug className="w-3.5 h-3.5 text-amber-400" />
              调试器
              {isDebugActive && <span className="w-1.5 h-1.5 rounded-full bg-amber-400 animate-pulse" />}
            </button>
          </div>

          {rightTab === 'params' ? (
            <div className="flex-1 overflow-y-auto p-3 space-y-2.5">
              <div className="flex items-center justify-between">
                <span className="text-[11px] font-medium text-[var(--text-secondary)]">
                  入参 / 出参配置
                </span>
                <button
                  type="button"
                  onClick={() =>
                    setParams((prev) => [
                      ...prev,
                      { name: `p_${prev.length + 1}`, type: 'varchar', mode: 'IN', value: '' },
                    ])
                  }
                  className="inline-flex items-center gap-0.5 text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                >
                  <Plus className="w-3 h-3" /> 添加参数
                </button>
              </div>

              {params.length === 0 ? (
                <div className="text-xs text-[var(--text-muted)] py-4 text-center border border-dashed border-[var(--border-subtle)] rounded-lg">
                  无参数定义，可直接点击顶部「试跑」或「断点调试」
                </div>
              ) : (
                params.map((p, idx) => {
                  const modeUpper = (p.mode || 'IN').toUpperCase();
                  const isPureOut = modeUpper === 'OUT';
                  return (
                    <div
                      key={`${p.name}-${idx}`}
                      className="p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1.5"
                    >
                      <div className="flex items-center justify-between gap-1">
                        <div className="flex items-center gap-1.5 min-w-0">
                          <span
                            className={`px-1 py-0.5 rounded text-[10px] font-mono-code font-semibold ${
                              modeUpper === 'OUT'
                                ? 'bg-purple-500/20 text-purple-300'
                                : modeUpper === 'INOUT'
                                  ? 'bg-amber-500/20 text-amber-300'
                                  : 'bg-sky-500/15 text-sky-400'
                            }`}
                          >
                            {modeUpper}
                          </span>
                          <span className="text-xs font-mono-code font-medium truncate">
                            {p.name}
                          </span>
                        </div>
                        <div className="flex items-center gap-1 shrink-0">
                          <span className="text-[10px] font-mono-code text-[var(--text-muted)]">
                            {p.type || 'any'}
                          </span>
                          <button
                            type="button"
                            onClick={() => setParams((prev) => prev.filter((_, i) => i !== idx))}
                            className="p-0.5 text-[var(--text-muted)] hover:text-red-400 cursor-pointer"
                            title="移除参数"
                          >
                            <Trash2 className="w-3 h-3" />
                          </button>
                        </div>
                      </div>

                      {!isPureOut ? (
                        <div className="space-y-1">
                          <input
                            type="text"
                            disabled={Boolean(p.is_null) || isDebugActive}
                            value={p.value ?? ''}
                            placeholder={p.is_null ? 'NULL' : '输入测试值...'}
                            onChange={(e) => {
                              const val = e.target.value;
                              setParams((prev) =>
                                prev.map((item, i) => (i === idx ? { ...item, value: val } : item)),
                              );
                            }}
                            className="w-full px-2 py-1 text-xs font-mono-code rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] focus:outline-none focus:border-[var(--accent-primary)] disabled:opacity-50"
                          />
                          <div className="flex items-center gap-3 text-[10px] text-[var(--text-muted)]">
                            <label className="inline-flex items-center gap-1 cursor-pointer">
                              <input
                                type="checkbox"
                                checked={Boolean(p.is_null)}
                                onChange={(e) => {
                                  const checked = e.target.checked;
                                  setParams((prev) =>
                                    prev.map((item, i) =>
                                      i === idx ? { ...item, is_null: checked } : item,
                                    ),
                                  );
                                }}
                              />
                              NULL
                            </label>
                            <label
                              className="inline-flex items-center gap-1 cursor-pointer"
                              title="勾选后直接按原始 SQL 表达式拼接（如 NOW()、ARRAY[1,2]）"
                            >
                              <input
                                type="checkbox"
                                checked={Boolean(p.is_raw)}
                                onChange={(e) => {
                                  const checked = e.target.checked;
                                  setParams((prev) =>
                                    prev.map((item, i) =>
                                      i === idx ? { ...item, is_raw: checked } : item,
                                    ),
                                  );
                                }}
                              />
                              原始表达式
                            </label>
                          </div>
                        </div>
                      ) : (
                        <div className="text-[11px] text-[var(--text-muted)] italic">
                          纯 OUT 参数，执行结束后在下方「结果与出参」回显
                        </div>
                      )}
                    </div>
                  );
                })
              )}

              {execSummary && (
                <div className="text-[11px] px-2 py-1.5 rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)]">
                  {execSummary}
                </div>
              )}
            </div>
          ) : (
            <div className="flex-1 overflow-y-auto p-3 space-y-3">
              {/* 调试能力状态卡片 */}
              {probe && (
                <div className="p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[11px] space-y-1">
                  <div className="flex items-center justify-between">
                    <span className="font-semibold text-[var(--text-primary)]">
                      调试引擎：{probe.backend || 'none'}
                    </span>
                    <span
                      className={`px-1.5 py-0.5 rounded text-[10px] ${
                        probe.mode === 'native'
                          ? 'bg-emerald-500/15 text-emerald-400'
                          : probe.mode === 'instrumented'
                            ? 'bg-amber-500/15 text-amber-400'
                            : 'bg-zinc-500/20 text-zinc-400'
                      }`}
                    >
                      {probe.mode === 'native'
                        ? '原生内核断点'
                        : probe.mode === 'instrumented'
                          ? '沙箱插桩单步'
                          : '观测模式'}
                    </span>
                  </div>
                  <div className="text-[var(--text-secondary)] leading-relaxed">{probe.message}</div>
                  {probe.warnings?.map((w, i) => (
                    <div key={i} className="text-amber-400/90">
                      • {w}
                    </div>
                  ))}
                </div>
              )}

              {/* 局部变量与参数监视 */}
              <div className="space-y-1.5">
                <div className="text-[11px] font-semibold text-[var(--text-secondary)] flex items-center justify-between">
                  <span>变量监视 ({debugState?.variables?.length ?? 0})</span>
                  {debugState?.can_set_variable && isPaused && (
                    <span className="text-[10px] text-emerald-400 font-normal">点击铅笔可改值</span>
                  )}
                </div>
                {!debugState || debugState.variables.length === 0 ? (
                  <div className="text-[11px] text-[var(--text-muted)] px-2 py-2 border border-dashed border-[var(--border-subtle)] rounded">
                    {isPaused ? '当前作用域暂无可见局部变量' : '暂停在断点时将实时展示全部参数与局部变量'}
                  </div>
                ) : (
                  <div className="border border-[var(--border-subtle)] rounded-lg overflow-hidden divide-y divide-[var(--border-subtle)]">
                    {debugState.variables.map((v: DebugVariable) => {
                      const isEditing = editingVar?.name === v.name;
                      return (
                        <div
                          key={`${v.name}-${v.line ?? 0}`}
                          className="px-2 py-1.5 bg-[var(--bg-canvas)] text-xs space-y-1"
                        >
                          <div className="flex items-center justify-between gap-1">
                            <div className="flex items-center gap-1 min-w-0">
                              <span className="text-[10px] px-1 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] font-mono-code">
                                {v.class === 'A' ? 'ARG' : 'VAR'}
                              </span>
                              <span className="font-mono-code font-medium truncate">{v.name}</span>
                              {v.type && (
                                <span className="text-[10px] text-[var(--text-muted)] truncate">
                                  {v.type}
                                </span>
                              )}
                            </div>
                            {debugState.can_set_variable && isPaused && !v.is_const && !isEditing && (
                              <button
                                type="button"
                                onClick={() =>
                                  setEditingVar({ name: v.name, value: v.is_null ? '' : v.value })
                                }
                                className="p-0.5 text-[var(--text-muted)] hover:text-amber-400 cursor-pointer"
                                title="修改此变量当前值"
                              >
                                <Edit3 className="w-3 h-3" />
                              </button>
                            )}
                          </div>
                          {isEditing ? (
                            <div className="flex items-center gap-1">
                              <input
                                type="text"
                                value={editingVar.value}
                                onChange={(e) =>
                                  setEditingVar({ ...editingVar, value: e.target.value })
                                }
                                onKeyDown={(e) => {
                                  if (e.key === 'Enter') void handleSaveVariable();
                                  if (e.key === 'Escape') setEditingVar(null);
                                }}
                                className="flex-1 px-1.5 py-0.5 text-xs font-mono-code rounded border border-amber-400 bg-[var(--bg-surface)] focus:outline-none"
                                autoFocus
                              />
                              <button
                                type="button"
                                onClick={() => void handleSaveVariable()}
                                className="px-1.5 py-0.5 text-[10px] rounded bg-amber-600 text-white cursor-pointer"
                              >
                                保存
                              </button>
                              <button
                                type="button"
                                onClick={() => setEditingVar(null)}
                                className="px-1 py-0.5 text-[10px] text-[var(--text-muted)] cursor-pointer"
                              >
                                取消
                              </button>
                            </div>
                          ) : (
                            <div
                              className={`font-mono-code text-[11px] break-all ${
                                v.is_null ? 'text-[var(--text-muted)] italic' : 'text-emerald-400'
                              }`}
                            >
                              {v.is_null ? 'NULL' : v.value}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>

              {/* 调用栈 */}
              <div className="space-y-1.5">
                <div className="text-[11px] font-semibold text-[var(--text-secondary)]">
                  调用栈 ({debugState?.frames?.length ?? 0})
                </div>
                {!debugState || debugState.frames.length === 0 ? (
                  <div className="text-[11px] text-[var(--text-muted)] px-2 py-2 border border-dashed border-[var(--border-subtle)] rounded">
                    暂无活动栈帧
                  </div>
                ) : (
                  <div className="space-y-1">
                    {debugState.frames.map((f) => (
                      <button
                        key={`${f.level}-${f.target_name}-${f.line}`}
                        type="button"
                        onClick={() => f.line > 0 && editorRef.current?.scrollToLine(f.line)}
                        className="w-full text-left px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:border-amber-400 text-xs flex items-center justify-between gap-2 cursor-pointer"
                      >
                        <span className="font-mono-code truncate">
                          #{f.level} {f.target_name}
                        </span>
                        <span className="text-[10px] text-amber-400 font-mono-code shrink-0">
                          行 {f.line}
                        </span>
                      </button>
                    ))}
                  </div>
                )}
              </div>

              {/* 断点清单 */}
              <div className="space-y-1.5">
                <div className="text-[11px] font-semibold text-[var(--text-secondary)] flex items-center justify-between">
                  <span>已设断点 ({breakpoints.length})</span>
                  {breakpoints.length > 0 && (
                    <button
                      type="button"
                      onClick={() => {
                        setBreakpoints([]);
                        if (isDebugActive && debugState?.debug_id) {
                          void apiClient.PUT('/api/v1/debug/sessions/{debug_id}/breakpoints', {
                            params: { path: { debug_id: debugState.debug_id } },
                            body: { breakpoints: [] },
                          });
                        }
                      }}
                      className="text-[10px] text-red-400 hover:underline cursor-pointer"
                    >
                      清空全部
                    </button>
                  )}
                </div>
                {breakpoints.length === 0 ? (
                  <div className="text-[11px] text-[var(--text-muted)]">
                    点击左侧编辑器行号旁空白槽即可添加红点断点（不打断点将默认停在首行）
                  </div>
                ) : (
                  <div className="flex flex-wrap gap-1">
                    {breakpoints.map((ln) => (
                      <span
                        key={ln}
                        className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-mono-code bg-red-500/15 text-red-300 border border-red-500/30"
                      >
                        <button
                          type="button"
                          onClick={() => editorRef.current?.scrollToLine(ln)}
                          className="hover:underline cursor-pointer"
                        >
                          行 {ln}
                        </button>
                        <button
                          type="button"
                          onClick={() => void handleToggleBreakpoint(ln)}
                          className="hover:text-white cursor-pointer"
                          title="取消此断点"
                        >
                          ×
                        </button>
                      </span>
                    ))}
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </div>

      {/* 底部多标签结果 / 诊断 / 实时日志 / SQL 脚手架区 */}
      <div className="h-[220px] shrink-0 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] flex flex-col overflow-hidden">
        <div className="flex items-center gap-1 px-2 border-b border-[var(--border-subtle)] shrink-0">
          <button
            type="button"
            onClick={() => setBottomTab('results')}
            className={`px-2.5 py-1.5 text-xs font-medium border-b-2 cursor-pointer ${
              bottomTab === 'results'
                ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                : 'border-transparent text-[var(--text-secondary)]'
            }`}
          >
            结果与出参 ({outputs.length + resultSets.length})
          </button>
          <button
            type="button"
            onClick={() => setBottomTab('problems')}
            className={`inline-flex items-center gap-1 px-2.5 py-1.5 text-xs font-medium border-b-2 cursor-pointer ${
              bottomTab === 'problems'
                ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                : 'border-transparent text-[var(--text-secondary)]'
            }`}
          >
            编译诊断
            {errorCount > 0 && (
              <span className="px-1.5 rounded-full text-[10px] bg-red-500/20 text-red-400">
                {errorCount}
              </span>
            )}
            {warnCount > 0 && (
              <span className="px-1.5 rounded-full text-[10px] bg-amber-500/20 text-amber-400">
                {warnCount}
              </span>
            )}
          </button>
          <button
            type="button"
            onClick={() => setBottomTab('output')}
            className={`inline-flex items-center gap-1 px-2.5 py-1.5 text-xs font-medium border-b-2 cursor-pointer ${
              bottomTab === 'output'
                ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                : 'border-transparent text-[var(--text-secondary)]'
            }`}
          >
            <Terminal className="w-3.5 h-3.5" />
            实时日志 ({notices.length})
          </button>
          <button
            type="button"
            onClick={() => setBottomTab('sql')}
            className={`px-2.5 py-1.5 text-xs font-medium border-b-2 cursor-pointer ${
              bottomTab === 'sql'
                ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                : 'border-transparent text-[var(--text-secondary)]'
            }`}
          >
            调用脚手架
          </button>
        </div>

        <div className="flex-1 min-h-0 overflow-auto p-2.5 text-xs">
          {bottomTab === 'results' && (
            <div className="space-y-3">
              {outputs.length > 0 && (
                <div className="space-y-1">
                  <div className="text-[11px] font-semibold text-[var(--text-secondary)]">
                    返回值 / OUT / INOUT 输出
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 gap-2">
                    {outputs.map((o, i) => (
                      <div
                        key={`${o.name}-${i}`}
                        className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)]"
                      >
                        <div className="flex items-center justify-between text-[10px] text-[var(--text-muted)]">
                          <span className="font-mono-code text-[var(--text-primary)] font-semibold">
                            {o.name}
                          </span>
                          <span className="px-1 rounded bg-purple-500/15 text-purple-300">
                            {o.mode}
                          </span>
                        </div>
                        <div className="mt-1 font-mono-code text-emerald-400 break-all">
                          {formatWireCell(o.value)}
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {resultSets.length > 0 && (
                <div className="space-y-1.5">
                  {resultSets.length > 1 && (
                    <div className="flex items-center gap-1">
                      {resultSets.map((_, idx) => (
                        <button
                          key={idx}
                          type="button"
                          onClick={() => setActiveResultIdx(idx)}
                          className={`px-2 py-0.5 rounded text-[11px] cursor-pointer ${
                            activeResultIdx === idx
                              ? 'bg-[var(--accent-primary)] text-white'
                              : 'bg-[var(--bg-elevated)] text-[var(--text-secondary)]'
                          }`}
                        >
                          结果集 #{idx + 1} ({resultSets[idx].rows.length} 行)
                        </button>
                      ))}
                    </div>
                  )}
                  {resultSets[activeResultIdx] && (
                    <div className="overflow-auto border border-[var(--border-subtle)] rounded">
                      <table className="w-full border-collapse font-mono-code text-[11px]">
                        <thead className="bg-[var(--bg-elevated)]">
                          <tr>
                            {resultSets[activeResultIdx].columns.map((c, ci) => (
                              <th
                                key={`${c.name}-${ci}`}
                                className="px-2 py-1 text-left border-b border-[var(--border-subtle)] font-semibold text-[var(--text-secondary)]"
                              >
                                {c.name}
                              </th>
                            ))}
                          </tr>
                        </thead>
                        <tbody>
                          {resultSets[activeResultIdx].rows.map((row, ri) => (
                            <tr
                              key={ri}
                              className="border-b border-[var(--border-subtle)]/50 hover:bg-[var(--bg-hover)]"
                            >
                              {(row ?? []).map((cell, ci) => (
                                <td key={ci} className="px-2 py-1 whitespace-nowrap">
                                  {formatWireCell(cell)}
                                </td>
                              ))}
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              )}

              {outputs.length === 0 && resultSets.length === 0 && (
                <div className="text-[var(--text-muted)] py-4 text-center">
                  点击上方「试跑」或「断点调试」后，返回值、OUT/INOUT 参数及多结果集将展示于此
                </div>
              )}
            </div>
          )}

          {bottomTab === 'problems' && (
            <div className="space-y-1">
              {diagnostics.length === 0 ? (
                <div className="flex items-center gap-1.5 text-emerald-400 py-3">
                  <CheckCircle2 className="w-4 h-4" />
                  <span>无编译或运行错误诊断</span>
                </div>
              ) : (
                diagnostics.map((d, idx) => (
                  <button
                    key={idx}
                    type="button"
                    onClick={() => d.line && editorRef.current?.scrollToLine(d.line, d.column || 1)}
                    className="w-full text-left flex items-start gap-2 px-2 py-1.5 rounded hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    {d.severity === 'warning' ? (
                      <AlertTriangle className="w-3.5 h-3.5 text-amber-400 mt-0.5 shrink-0" />
                    ) : (
                      <XCircle className="w-3.5 h-3.5 text-red-400 mt-0.5 shrink-0" />
                    )}
                    <div className="flex-1 min-w-0">
                      <span className="font-mono-code text-[11px] text-[var(--text-muted)] mr-2">
                        {d.line ? `第 ${d.line} 行${d.column ? `:${d.column}` : ''}` : '全局'}
                        {d.code ? ` [${d.code}]` : ''}
                      </span>
                      <span className="text-[var(--text-primary)]">{d.message}</span>
                    </div>
                  </button>
                ))
              )}
            </div>
          )}

          {bottomTab === 'output' && (
            <div className="space-y-1 font-mono-code text-[11px]">
              {notices.length === 0 ? (
                <div className="text-[var(--text-muted)] py-3">
                  暂无过程输出（支持 PG RAISE NOTICE、Oracle/达梦 DBMS_OUTPUT、SQL Server PRINT）
                </div>
              ) : (
                notices.map((n, idx) => (
                  <div key={idx} className="flex items-start gap-2 leading-relaxed">
                    <span className="text-[var(--text-muted)] shrink-0">[{n.ts}]</span>
                    <span className="px-1 rounded bg-sky-500/15 text-sky-400 shrink-0">
                      {n.severity || 'NOTICE'}
                    </span>
                    <span className="text-[var(--text-primary)] break-all">{n.message}</span>
                    {n.where && (
                      <span className="text-[var(--text-muted)] shrink-0">({n.where})</span>
                    )}
                  </div>
                ))
              )}
            </div>
          )}

          {bottomTab === 'sql' && (
            <div className="space-y-2">
              {generatedSQL ? (
                <>
                  <div className="flex items-center gap-2">
                    <button
                      type="button"
                      onClick={() => {
                        void safeCopyText(generatedSQL);
                        toast.success('已复制调用脚手架 SQL');
                      }}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      <Copy className="w-3 h-3" /> 复制 SQL
                    </button>
                    <button
                      type="button"
                      onClick={() =>
                        openNewQueryTab(
                          {
                            conn_id: tab.connId,
                            name: tab.connName,
                            driver: tab.driver as never,
                            database: tab.database,
                          },
                          tab.database,
                          tab.schema,
                          generatedSQL,
                        )
                      }
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      在查询页签打开
                    </button>
                  </div>
                  <pre className="p-2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono-code text-[11px] whitespace-pre-wrap">
                    {generatedSQL}
                  </pre>
                </>
              ) : (
                <div className="text-[var(--text-muted)] py-3">
                  运行一次「试跑」或「调试」后将展示自动生成的底层调用脚手架 SQL
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
