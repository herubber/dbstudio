import { create } from 'zustand';
import { apiClient } from '@/shared/api/client';
import { streamWS, type WSEnvelope, type WSStatus } from '@/shared/api/wsClient';
import {
  extractApiError,
  type ColumnMeta,
  type JobRecord,
  type SplitStatementItem,
  type TxSnapshot,
} from '@/shared/api/types';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { tabRuntime, type QuerySummaryRow } from '@/entities/query/tabRuntimeStore';
import { ensureTabSession, restoreTabsAfterReconnect } from '@/features/connections/sessionActions';
import { useJobStore } from '@/features/jobs/jobStore';
import { toast } from '@/shared/ui/Toast';

interface WSConnectionStore {
  status: WSStatus;
  clientId: string | null;
  rttMs: number | null;
  serverVersion: string;
  setStatus: (status: WSStatus) => void;
  setHello: (clientId: string, serverVersion: string) => void;
  setRtt: (rttMs: number | null) => void;
}

export const useWSConnectionStore = create<WSConnectionStore>((set) => ({
  status: 'closed',
  clientId: null,
  rttMs: null,
  serverVersion: '',
  setStatus: (status) => set({ status }),
  setHello: (clientId, serverVersion) => set({ clientId, serverVersion }),
  setRtt: (rttMs) => set({ rttMs }),
}));

interface StreamJobOutcome {
  ok: boolean;
  hasResult: boolean;
  affectedRows: number;
  rowsFetched: number;
  totalMs: number;
}

interface PendingStreamJob {
  tabId: string;
  sql: string;
  resolve: (res: StreamJobOutcome) => void;
}

/** 正在流式运行的 query_id -> 任务句柄 */
const activeJobsByQueryId = new Map<string, PendingStreamJob>();
/** 正在顺序执行多语句队列的 tabId -> 取消标记 */
const cancelledQueues = new Set<string>();

let bridgeInitialized = false;
let pingTimer: number | null = null;

function formatTimeStamp(): string {
  const d = new Date();
  return d.toTimeString().slice(0, 8);
}

function appendLog(tabId: string, line: string): void {
  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    messages: [...prev.messages.slice(-300), `[${formatTimeStamp()}] ${line}`],
  }));
}

/** 初始化全局 WS 事件桥接（幂等，在 App 根挂载一次） */
export function initWSQueryBridge(): () => void {
  if (bridgeInitialized) {
    return () => {};
  }
  bridgeInitialized = true;

  const unsubStatus = streamWS.onStatus((status) => {
    useWSConnectionStore.getState().setStatus(status);
    if (status === 'closed') {
      useWSConnectionStore.getState().setRtt(null);
      // 通知所有等待中的流式作业异常结束，避免按钮卡在运行态
      for (const [qid, job] of activeJobsByQueryId.entries()) {
        activeJobsByQueryId.delete(qid);
        tabRuntime.update(job.tabId, (prev) => ({
          ...prev,
          running: false,
          activeQueryId: null,
          summaries: prev.summaries.map((s) =>
            s.queryId === qid ? { ...s, status: 'error', errorMessage: 'WebSocket 连接中断' } : s,
          ),
        }));
        appendLog(job.tabId, '连接中断：WebSocket 意外断开，正在自动重连...');
        job.resolve({ ok: false, hasResult: false, affectedRows: 0, rowsFetched: 0, totalMs: 0 });
      }
    }
  });

  const unsubMsg = streamWS.onMessage((env: WSEnvelope) => {
    switch (env.type) {
      case 'system.hello.ok': {
        const ack = env.payload as { client_id?: string; server?: { version?: string } } | undefined;
        useWSConnectionStore.getState().setHello(ack?.client_id ?? '', ack?.server?.version ?? '');
        // 握手成功后立刻做一次心跳探测、尝试宽限期收养页签并拉取任务中心最新快照
        streamWS.send('system.ping', undefined, 'ping-init');
        void restoreTabsAfterReconnect();
        void useJobStore.getState().refreshJobs();
        break;
      }

      case 'system.pong': {
        const pong = env.payload as { client_ts?: number } | undefined;
        if (pong?.client_ts) {
          useWSConnectionStore.getState().setRtt(Math.max(0, Date.now() - pong.client_ts));
        }
        break;
      }

      case 'query.meta': {
        const p = env.payload as { query_id: string; columns: ColumnMeta[]; query_ms: number } | undefined;
        if (!p) return;
        const job = activeJobsByQueryId.get(p.query_id);
        if (!job) return;
        tabRuntime.update(job.tabId, (prev) => ({
          ...prev,
          lastExecutedSQL: job.sql,
          columns: p.columns ?? [],
          rows: [],
          rowsVersion: prev.rowsVersion + 1,
          hasMorePage: false,
          activeBottomTab: 'result',
          editMode: false,
          editPlan: null,
          dirtyCells: {},
          insertedRows: [],
          deletedRowIndices: [],
          summaries: prev.summaries.map((s) =>
            s.queryId === p.query_id ? { ...s, queryMs: p.query_ms } : s,
          ),
        }));
        break;
      }

      case 'query.chunk': {
        const p = env.payload as { query_id: string; rows: unknown[][]; total_fetched: number } | undefined;
        if (!p || !Array.isArray(p.rows) || p.rows.length === 0) return;
        const job = activeJobsByQueryId.get(p.query_id);
        if (!job) return;
        // O(N) 原地追加 + 80ms 合并渲染，彻底消除百万行流式 O(N^2) 拷贝
        tabRuntime.appendRowsThrottled(job.tabId, p.query_id, p.rows, p.total_fetched);
        break;
      }

      case 'query.done': {
        const p = env.payload as {
          query_id: string;
          status: 'ok' | 'error' | 'cancelled';
          has_result: boolean;
          rows_fetched: number;
          affected_rows: number;
          query_ms: number;
          fetch_ms: number;
          total_ms: number;
          tx?: TxSnapshot;
          tx_changed?: boolean;
          error_message?: string;
        } | undefined;
        if (!p) return;
        const job = activeJobsByQueryId.get(p.query_id);
        if (!job) return;
        activeJobsByQueryId.delete(p.query_id);

        tabRuntime.update(job.tabId, (prev) => {
          const summaries = prev.summaries.map((s) =>
            s.queryId === p.query_id
              ? {
                  ...s,
                  status: p.status,
                  rowsFetched: p.rows_fetched,
                  affectedRows: p.affected_rows,
                  queryMs: p.query_ms,
                  fetchMs: p.fetch_ms,
                  totalMs: p.total_ms,
                  errorMessage: p.error_message,
                }
              : s,
          );
          const statusLine =
            p.status === 'cancelled'
              ? `已中止执行（${p.total_ms}ms）`
              : p.has_result
                ? `查询成功：返回 ${p.rows_fetched} 行（查询 ${p.query_ms}ms / 拉取 ${p.fetch_ms}ms / 总计 ${p.total_ms}ms）`
                : `执行成功：影响 ${p.affected_rows} 行（耗时 ${p.total_ms}ms）`;
          return {
            ...prev,
            activeQueryId: prev.activeQueryId === p.query_id ? null : prev.activeQueryId,
            // 有结果集切回「结果」；纯 DML/DDL（UPDATE/INSERT/DELETE 等无结果集语句）立刻切到「摘要」，
            // 避免停留在上一次 SELECT 的旧网格上让用户误以为未执行而重复点击！
            activeBottomTab: p.has_result ? 'result' : p.status === 'error' ? 'messages' : 'summary',
            summaries,
            messages: [...prev.messages.slice(-300), `[${formatTimeStamp()}] ${statusLine}`],
          };
        });

        if (p.tx) {
          useWorkbenchStore.getState().updateTab(job.tabId, { tx: p.tx });
        }
        job.resolve({
          ok: p.status === 'ok',
          hasResult: Boolean(p.has_result),
          affectedRows: p.affected_rows ?? 0,
          rowsFetched: p.rows_fetched ?? 0,
          totalMs: p.total_ms ?? 0,
        });
        break;
      }

      case 'query.error': {
        const p = env.payload as {
          query_id: string;
          error?: { code?: string; message?: string; detail?: string };
        } | undefined;
        if (!p) return;
        const job = activeJobsByQueryId.get(p.query_id);
        if (!job) return;
        activeJobsByQueryId.delete(p.query_id);
        const msg = p.error?.message || p.error?.detail || 'SQL 执行失败';

        tabRuntime.update(job.tabId, (prev) => ({
          ...prev,
          activeQueryId: prev.activeQueryId === p.query_id ? null : prev.activeQueryId,
          activeBottomTab: 'messages',
          summaries: prev.summaries.map((s) =>
            s.queryId === p.query_id ? { ...s, status: 'error', errorMessage: msg } : s,
          ),
          messages: [...prev.messages.slice(-300), `[${formatTimeStamp()}] 错误：${msg}`],
        }));
        job.resolve({ ok: false, hasResult: false, affectedRows: 0, rowsFetched: 0, totalMs: 0 });
        break;
      }

      case 'session.tx_changed': {
        const p = env.payload as { session_id: string; tx: TxSnapshot } | undefined;
        if (!p?.session_id || !p.tx) return;
        const tabs = useWorkbenchStore.getState().tabs;
        for (const t of tabs) {
          if (t.sessionId === p.session_id) {
            useWorkbenchStore.getState().updateTab(t.id, { tx: p.tx });
          }
        }
        break;
      }

      case 'job.update': {
        const rec = env.payload as JobRecord | undefined;
        if (!rec?.id) return;
        const prev = useJobStore.getState().jobs.find((j) => j.id === rec.id);
        useJobStore.getState().upsertJob(rec);
        // 任务首次进入终态时给出清晰反馈，并按需刷新左侧对象树
        if (prev?.status !== rec.status) {
          if (rec.status === 'completed') {
            toast.success(
              `${rec.title} 完成`,
              rec.artifact_name ? `已生成可下载产物：${rec.artifact_name}` : `共处理 ${rec.rows_done.toLocaleString()} 行`,
            );
            if (rec.kind === 'import' || rec.kind === 'copy' || rec.kind === 'restore' || rec.kind === 'transfer') {
              useWorkbenchStore.getState().bumpCatalogRefresh();
            }
          } else if (rec.status === 'failed') {
            toast.error(`${rec.title} 失败`, rec.error_message || '请打开任务中心查看详情');
          }
        }
        break;
      }

      default:
        break;
    }
  });

  streamWS.connect();
  pingTimer = window.setInterval(() => {
    streamWS.send('system.ping', undefined, `ping-${Date.now()}`);
  }, 25000);

  return () => {
    unsubStatus();
    unsubMsg();
    if (pingTimer !== null) {
      window.clearInterval(pingTimer);
      pingTimer = null;
    }
    bridgeInitialized = false;
  };
}

export interface RunSQLPlanResult {
  /** 需要先收集命名参数时返回参数清单，暂不执行 */
  needsParams?: string[];
  statements?: SplitStatementItem[];
}

/** 切分并预检待执行 SQL（提取命名参数） */
export async function prepareStatementsForRun(
  dialect: string,
  fullSQL: string,
  opts: { selectedSQL?: string; cursorPos?: number; mode: 'all' | 'current' },
): Promise<SplitStatementItem[]> {
  const targetSQL = opts.selectedSQL?.trim() ? opts.selectedSQL : fullSQL;
  if (!targetSQL.trim()) return [];

  const { data, error } = await apiClient.POST('/api/v1/query/split', {
    body: {
      dialect,
      sql: targetSQL,
      cursor_pos: opts.selectedSQL?.trim() ? undefined : opts.cursorPos,
    },
  });
  if (error || !data) {
    throw new Error(extractApiError(error, 'SQL 语句解析失败'));
  }
  const stmts = data.statements ?? [];
  if (stmts.length === 0) return [];
  if (opts.mode === 'current' && !opts.selectedSQL?.trim()) {
    const idx = data.active_index >= 0 && data.active_index < stmts.length ? data.active_index : 0;
    return [stmts[idx]!];
  }
  return stmts;
}

/** 分页模式执行单条 SELECT/WITH（跳页与切换每页行数专用） */
export async function executePagedInTab(
  tabId: string,
  sqlText: string,
  page: number,
  pageSize: number,
  params?: Record<string, string>,
): Promise<void> {
  const sid = await ensureTabSession(tabId);
  if (!sid) return;

  const qid = `pg-${Date.now().toString(36)}`;
  const startRow: QuerySummaryRow = {
    queryId: qid,
    sql: sqlText,
    status: 'running',
    rowsFetched: 0,
    affectedRows: 0,
    queryMs: 0,
    fetchMs: 0,
    totalMs: 0,
    timestamp: Date.now(),
  };

  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: true,
    activeQueryId: qid,
    lastExecutedSQL: sqlText,
    summaries: [startRow, ...prev.summaries.slice(0, 49)],
  }));

  const { data, error } = await apiClient.POST('/api/v1/query/page', {
    body: {
      session_id: sid,
      sql: sqlText,
      params,
      page,
      page_size: pageSize,
    },
  });

  if (error || !data) {
    const msg = extractApiError(error, '分页查询失败');
    tabRuntime.update(tabId, (prev) => ({
      ...prev,
      running: false,
      activeQueryId: null,
      activeBottomTab: 'messages',
      summaries: prev.summaries.map((s) =>
        s.queryId === qid ? { ...s, status: 'error', errorMessage: msg } : s,
      ),
      messages: [...prev.messages.slice(-300), `[${formatTimeStamp()}] 分页查询错误：${msg}`],
    }));
    return;
  }

  const totalMs = data.query_ms + data.fetch_ms;
  useWorkbenchStore.getState().updateTab(tabId, { page: data.page, pageSize: data.page_size });
  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: false,
    activeQueryId: null,
    columns: data.columns,
    rows: (data.rows ?? []).map((r) => r ?? []),
    rowsVersion: prev.rowsVersion + 1,
    hasMorePage: data.has_more,
    activeBottomTab: 'result',
    editMode: false,
    editPlan: null,
    dirtyCells: {},
    insertedRows: [],
    deletedRowIndices: [],
    summaries: prev.summaries.map((s) =>
      s.queryId === qid
        ? {
            ...s,
            status: 'ok',
            rowsFetched: data.rows.length,
            queryMs: data.query_ms,
            fetchMs: data.fetch_ms,
            totalMs,
          }
        : s,
    ),
    messages: [
      ...prev.messages.slice(-300),
      `[${formatTimeStamp()}] 第 ${data.page} 页返回 ${data.rows.length} 行（${data.has_more ? '有下一页' : '已到末页'}，耗时 ${totalMs}ms）`,
    ],
  }));
}

/** 按顺序在指定页签内执行切分好的语句列表（支持流式与分页双模式） */
export async function runStatementsInTab(
  tabId: string,
  statements: SplitStatementItem[],
  params?: Record<string, string>,
): Promise<void> {
  if (statements.length === 0) {
    toast.info('没有可执行的 SQL 语句');
    return;
  }

  const store = useWorkbenchStore.getState();
  const tab = store.tabs.find((t) => t.id === tabId);
  if (!tab) return;

  // 若单条查询语句且用户开启分页模式，走精准分页接口
  if (tab.executionMode === 'page' && statements.length === 1 && statements[0]!.meta.pageable) {
    await executePagedInTab(tabId, statements[0]!.span.sql, 1, tab.pageSize, params);
    return;
  }

  const sid = await ensureTabSession(tabId);
  if (!sid) return;

  cancelledQueues.delete(tabId);
  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: true,
    summaries: [],
  }));
  appendLog(tabId, `开始执行 ${statements.length} 条语句...`);

  let batchHasResult = false;
  let batchExecuted = 0;
  let batchAffected = 0;
  let batchTotalMs = 0;
  let batchHadError = false;
  let batchWasCancelled = false;

  for (let i = 0; i < statements.length; i++) {
    if (cancelledQueues.has(tabId)) {
      batchWasCancelled = true;
      appendLog(tabId, `已取消后续 ${statements.length - i} 条语句`);
      break;
    }
    const stmt = statements[i]!;
    const qid = `q-${Date.now().toString(36)}-${i}`;

    const summaryRow: QuerySummaryRow = {
      queryId: qid,
      sql: stmt.span.sql,
      status: 'running',
      rowsFetched: 0,
      affectedRows: 0,
      queryMs: 0,
      fetchMs: 0,
      totalMs: 0,
      timestamp: Date.now(),
    };

    tabRuntime.update(tabId, (prev) => ({
      ...prev,
      running: true,
      activeQueryId: qid,
      summaries: [...prev.summaries, summaryRow],
    }));

    const outcome = await new Promise<StreamJobOutcome>((resolve) => {
      activeJobsByQueryId.set(qid, { tabId, sql: stmt.span.sql, resolve });
      const sent = streamWS.send(
        'query.start',
        {
          query_id: qid,
          session_id: sid,
          sql: stmt.span.sql,
          params,
          chunk_size: 500,
        },
        `start-${qid}`,
      );
      if (!sent) {
        activeJobsByQueryId.delete(qid);
        tabRuntime.update(tabId, (prev) => ({
          ...prev,
          activeQueryId: null,
          activeBottomTab: 'messages',
          summaries: prev.summaries.map((s) =>
            s.queryId === qid ? { ...s, status: 'error', errorMessage: 'WebSocket 尚未就绪，请稍后重试' } : s,
          ),
        }));
        appendLog(tabId, '发送失败：WebSocket 尚未连接');
        resolve({ ok: false, hasResult: false, affectedRows: 0, rowsFetched: 0, totalMs: 0 });
      }
    });

    if (!outcome.ok) {
      batchHadError = true;
      if (i + 1 < statements.length && !cancelledQueues.has(tabId)) {
        appendLog(tabId, `第 ${i + 1} 条语句执行中止，已停止执行剩余 ${statements.length - i - 1} 条语句`);
      }
      break;
    }
    batchExecuted++;
    if (outcome.hasResult) batchHasResult = true;
    batchAffected += outcome.affectedRows;
    batchTotalMs += outcome.totalMs;
  }

  if (cancelledQueues.has(tabId)) {
    batchWasCancelled = true;
  }
  cancelledQueues.delete(tabId);
  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: false,
    activeQueryId: null,
    // 若整批纯 DML/DDL 无结果集，确保停在「摘要」让用户立刻看到执行结果
    activeBottomTab: !batchHasResult && !batchHadError && batchExecuted > 0 ? 'summary' : prev.activeBottomTab,
  }));

  // 对纯 DML/DDL（如 UPDATE/INSERT/DELETE/DDL）弹即时成功反馈，彻底消除“以为没执行而连点两次”的风险
  if (!batchHasResult && !batchHadError && !batchWasCancelled && batchExecuted > 0) {
    if (batchExecuted === 1) {
      toast.success(`执行成功：影响 ${batchAffected.toLocaleString()} 行（${batchTotalMs}ms）`);
    } else {
      toast.success(`已执行 ${batchExecuted} 条语句：共影响 ${batchAffected.toLocaleString()} 行（${batchTotalMs}ms）`);
    }
  }
}

/** 触发驱动级真取消（MySQL KILL QUERY / PG CancelRequest / MSSQL Attention） */
export function cancelActiveQueryInTab(tabId: string): void {
  cancelledQueues.add(tabId);
  const rt = tabRuntime.get(tabId);
  if (!rt.activeQueryId) return;
  streamWS.send('query.cancel', { query_id: rt.activeQueryId }, `cancel-${rt.activeQueryId}`);
  appendLog(tabId, `已发送中止信号 (${rt.activeQueryId})...`);
}
