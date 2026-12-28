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
import {
  createResultSet,
  tabRuntime,
  type QueryMessageEntry,
  type QuerySummaryRow,
} from '@/entities/query/tabRuntimeStore';
import { ensureTabSession, restoreTabsAfterReconnect } from '@/features/connections/sessionActions';
import { useJobStore } from '@/features/jobs/jobStore';
import { toast } from '@/shared/ui/Toast';

interface WSConnectionStore {
  status: WSStatus;
  hasEverConnected: boolean;
  clientId: string | null;
  rttMs: number | null;
  serverVersion: string;
  setStatus: (status: WSStatus) => void;
  setHello: (clientId: string, serverVersion: string) => void;
  setRtt: (rttMs: number | null) => void;
}

export const useWSConnectionStore = create<WSConnectionStore>((set) => ({
  status: 'closed',
  hasEverConnected: false,
  clientId: null,
  rttMs: null,
  serverVersion: '',
  setStatus: (status) => set({ status }),
  setHello: (clientId, serverVersion) =>
    set({ clientId, serverVersion, hasEverConnected: true }),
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
  /** 若存在，表示原地刷新指定结果集，保留同页签其他结果集 */
  replaceResultId?: string;
  resolve: (res: StreamJobOutcome) => void;
}

/** 正在流式运行的 query_id -> 任务句柄 */
const activeJobsByQueryId = new Map<string, PendingStreamJob>();
/** 正在顺序执行多语句队列的 tabId -> 取消标记 */
const cancelledQueues = new Set<string>();

let bridgeInitialized = false;
let pingTimer: number | null = null;
let msgSeq = 0;

function nextMsgId(): string {
  msgSeq += 1;
  return `m-${Date.now().toString(36)}-${msgSeq}`;
}

/** 格式化毫秒耗时为 Navicat 风格易读秒数 */
export function formatElapsedSec(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return '0s';
  if (ms < 1000) return `${(ms / 1000).toFixed(3)}s`;
  return `${(ms / 1000).toFixed(3)}s`;
}

function appendMessage(tabId: string, entry: Omit<QueryMessageEntry, 'id' | 'timestamp'>): void {
  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    messages: [
      ...prev.messages.slice(-299),
      {
        ...entry,
        id: nextMsgId(),
        timestamp: Date.now(),
      },
    ],
  }));
}

/** 将消息条目格式化为 Navicat 风格纯文本（供一键复制与日志排查） */
export function formatMessagesAsText(entries: QueryMessageEntry[]): string {
  return entries
    .map((m) => {
      if (m.kind === 'statement') {
        const lines: string[] = [];
        if (m.sql) lines.push(m.sql);
        lines.push(`> ${m.statusText}`);
        if (m.detailText) lines.push(`> ${m.detailText}`);
        if (m.elapsedText) lines.push(`> ${m.elapsedText}`);
        return lines.join('\n');
      }
      const ts = new Date(m.timestamp).toTimeString().slice(0, 8);
      return `[${ts}] ${m.statusText}${m.detailText ? ` — ${m.detailText}` : ''}`;
    })
    .join('\n\n');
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
        appendMessage(job.tabId, {
          kind: 'error',
          statusText: '连接中断：WebSocket 意外断开，正在自动重连...',
          isError: true,
        });
        job.resolve({ ok: false, hasResult: false, affectedRows: 0, rowsFetched: 0, totalMs: 0 });
      }
    }
  });

  const unsubMsg = streamWS.onMessage((env: WSEnvelope) => {
    switch (env.type) {
      case 'system.hello.ok': {
        const ack = env.payload as { client_id?: string; server?: { version?: string } } | undefined;
        useWSConnectionStore.getState().setHello(ack?.client_id ?? '', ack?.server?.version ?? '');
        // 握手成功后立刻做一次心跳探测、全量认领所有非主动断开页签（含宽限期无感收养与超期自动重建）并刷新任务快照
        streamWS.send('system.ping', undefined, 'ping-init');
        void restoreTabsAfterReconnect(true);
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

        tabRuntime.update(job.tabId, (prev) => {
          const cols = p.columns ?? [];
          if (job.replaceResultId) {
            const existIdx = prev.resultSets.findIndex((r) => r.id === job.replaceResultId);
            if (existIdx >= 0) {
              const oldRS = prev.resultSets[existIdx]!;
              const refreshed = createResultSet({
                id: p.query_id,
                index: oldRS.index,
                sql: job.sql,
                columns: cols,
                queryMs: p.query_ms,
              });
              const nextSets = prev.resultSets.slice();
              nextSets[existIdx] = refreshed;
              return {
                ...prev,
                resultSets: nextSets,
                activeResultId: prev.activeResultId === job.replaceResultId ? p.query_id : prev.activeResultId,
                activeBottomTab: 'result',
                summaries: prev.summaries.map((s) =>
                  s.queryId === p.query_id
                    ? { ...s, hasResult: true, resultSetId: p.query_id, resultIndex: oldRS.index, queryMs: p.query_ms }
                    : s,
                ),
              };
            }
          }

          // 正常批量/单条执行：追加新结果集（结果 1 / 结果 2 / 结果 3 ...），不覆盖前序结果
          const nextIndex = prev.resultSets.length + 1;
          const nextRS = createResultSet({
            id: p.query_id,
            index: nextIndex,
            sql: job.sql,
            columns: cols,
            queryMs: p.query_ms,
          });
          const isFirstResult = prev.resultSets.length === 0;
          return {
            ...prev,
            resultSets: [...prev.resultSets, nextRS],
            // 首个结果集到达时立即聚焦展示；后续结果集静默追加页签，不强抢用户当前视角
            activeResultId: isFirstResult ? p.query_id : prev.activeResultId ?? p.query_id,
            activeBottomTab: isFirstResult ? 'result' : prev.activeBottomTab,
            summaries: prev.summaries.map((s) =>
              s.queryId === p.query_id
                ? { ...s, hasResult: true, resultSetId: p.query_id, resultIndex: nextIndex, queryMs: p.query_ms }
                : s,
            ),
          };
        });
        break;
      }

      case 'query.chunk': {
        const p = env.payload as { query_id: string; rows: unknown[][]; total_fetched: number } | undefined;
        if (!p || !Array.isArray(p.rows) || p.rows.length === 0) return;
        const job = activeJobsByQueryId.get(p.query_id);
        if (!job) return;
        // O(N) 原地追加 + 80ms 合并节流，彻底消除百万行流式 O(N^2) 拷贝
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
                  hasResult: Boolean(p.has_result || s.hasResult),
                  rowsFetched: p.rows_fetched,
                  affectedRows: p.affected_rows,
                  queryMs: p.query_ms,
                  fetchMs: p.fetch_ms,
                  totalMs: p.total_ms,
                  errorMessage: p.error_message,
                }
              : s,
          );
          const resultSets = prev.resultSets.map((rs) =>
            rs.id === p.query_id
              ? { ...rs, queryMs: p.query_ms, fetchMs: p.fetch_ms, totalMs: p.total_ms }
              : rs,
          );

          // 若此前 query.error 已记录错误，不再重复追加消息
          let nextMessages = prev.messages;
          if (p.status !== 'error') {
            const matchedRS = resultSets.find((r) => r.id === p.query_id);
            const msgEntry: QueryMessageEntry =
              p.status === 'cancelled'
                ? {
                    id: nextMsgId(),
                    kind: 'statement',
                    sql: job.sql,
                    statusText: '已中止执行',
                    elapsedText: `耗时: ${formatElapsedSec(p.total_ms)}`,
                    timestamp: Date.now(),
                  }
                : p.has_result
                  ? {
                      id: nextMsgId(),
                      kind: 'statement',
                      sql: job.sql,
                      statusText: matchedRS
                        ? `OK (结果 ${matchedRS.index} · 返回 ${p.rows_fetched.toLocaleString()} 行)`
                        : `OK (返回 ${p.rows_fetched.toLocaleString()} 行)`,
                      elapsedText: `查询时间: ${formatElapsedSec(p.total_ms)}`,
                      timestamp: Date.now(),
                    }
                  : {
                      id: nextMsgId(),
                      kind: 'statement',
                      sql: job.sql,
                      statusText:
                        p.affected_rows > 0
                          ? `OK · 受影响的行: ${p.affected_rows.toLocaleString()}`
                          : 'OK',
                      elapsedText: `查询时间: ${formatElapsedSec(p.total_ms)}`,
                      timestamp: Date.now(),
                    };
            nextMessages = [...prev.messages.slice(-299), msgEntry];
          }

          return {
            ...prev,
            activeQueryId: prev.activeQueryId === p.query_id ? null : prev.activeQueryId,
            resultSets,
            summaries,
            messages: nextMessages,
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
          error?: { code?: string; message?: string; detail?: string; vendor_code?: number; sql_state?: string };
        } | undefined;
        if (!p) return;
        const job = activeJobsByQueryId.get(p.query_id);
        if (!job) return;
        activeJobsByQueryId.delete(p.query_id);

        const baseMsg = p.error?.message || p.error?.detail || 'SQL 执行失败';
        const diagParts: string[] = [];
        if (p.error?.sql_state) diagParts.push(`SQLState=${p.error.sql_state}`);
        if (p.error?.vendor_code) diagParts.push(`Code=${p.error.vendor_code}`);
        const msg = diagParts.length > 0 ? `${baseMsg} (${diagParts.join(', ')})` : baseMsg;

        tabRuntime.update(job.tabId, (prev) => ({
          ...prev,
          activeQueryId: prev.activeQueryId === p.query_id ? null : prev.activeQueryId,
          activeBottomTab: 'messages',
          summaries: prev.summaries.map((s) =>
            s.queryId === p.query_id ? { ...s, status: 'error', errorMessage: msg } : s,
          ),
          messages: [
            ...prev.messages.slice(-299),
            {
              id: nextMsgId(),
              kind: 'statement',
              sql: job.sql,
              statusText: `[Err] ${msg}`,
              isError: true,
              timestamp: Date.now(),
            },
          ],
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

      case 'er.updated': {
        useWorkbenchStore.getState().bumpERRefresh();
        if (typeof window !== 'undefined') {
          window.dispatchEvent(new CustomEvent('dbstudio:er-updated', { detail: env.payload }));
        }
        break;
      }

      default:
        break;
    }
  });

  streamWS.connect();
  // 每 20s 心跳保活（低于 Nginx 常见 60s proxy_read_timeout）；若超过 50s 未收到任何服务端帧则判定半开死链并强制重连
  pingTimer = window.setInterval(() => {
    if (streamWS.isOpen()) {
      const lastAt = streamWS.getLastMessageAt();
      if (lastAt > 0 && Date.now() - lastAt > 50000) {
        streamWS.forceReconnect();
        return;
      }
      streamWS.send('system.ping', undefined, `ping-${Date.now()}`);
    }
  }, 20000);

  // 浏览器切回前台或网络恢复时立即唤醒探测（防止后台标签页被节流后长时间处于断线态）
  const onVisibilityChange = () => {
    if (document.visibilityState !== 'visible') return;
    if (!streamWS.isOpen()) {
      streamWS.forceReconnect();
      return;
    }
    const lastAt = streamWS.getLastMessageAt();
    if (lastAt > 0 && Date.now() - lastAt > 50000) {
      streamWS.forceReconnect();
    } else {
      streamWS.send('system.ping', undefined, `ping-vis-${Date.now()}`);
    }
  };
  const onOnline = () => {
    if (!streamWS.isOpen()) {
      streamWS.forceReconnect();
    }
  };
  document.addEventListener('visibilitychange', onVisibilityChange);
  window.addEventListener('online', onOnline);

  return () => {
    unsubStatus();
    unsubMsg();
    document.removeEventListener('visibilitychange', onVisibilityChange);
    window.removeEventListener('online', onOnline);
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

/** 分页模式执行单条 SELECT/WITH（支持新建结果集或原地刷新指定结果集） */
export async function executePagedInTab(
  tabId: string,
  sqlText: string,
  page: number,
  pageSize: number,
  params?: Record<string, string>,
  replaceResultId?: string,
): Promise<void> {
  const sid = await ensureTabSession(tabId);
  if (!sid) return;

  const qid = `pg-${Date.now().toString(36)}`;
  const startedAtMs = Date.now();
  const startRow: QuerySummaryRow = {
    queryId: qid,
    sql: sqlText,
    status: 'running',
    hasResult: true,
    rowsFetched: 0,
    affectedRows: 0,
    queryMs: 0,
    fetchMs: 0,
    totalMs: 0,
    timestamp: startedAtMs,
  };

  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: true,
    activeQueryId: qid,
    // 独立发起单条分页查询时重置本轮摘要与消息；原地翻页/刷新时保留其他结果集
    resultSets: replaceResultId ? prev.resultSets : [],
    activeResultId: replaceResultId ?? null,
    summaries: replaceResultId ? [startRow, ...prev.summaries.slice(0, 49)] : [startRow],
    batchMeta: replaceResultId ? prev.batchMeta : { startedAtMs, totalQueries: 1 },
    messages: replaceResultId ? prev.messages : [],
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
    const finishedAtMs = Date.now();
    tabRuntime.update(tabId, (prev) => ({
      ...prev,
      running: false,
      activeQueryId: null,
      activeBottomTab: 'messages',
      batchMeta: prev.batchMeta ? { ...prev.batchMeta, finishedAtMs } : null,
      summaries: prev.summaries.map((s) =>
        s.queryId === qid ? { ...s, status: 'error', hasResult: false, errorMessage: msg } : s,
      ),
      messages: [
        ...prev.messages.slice(-299),
        {
          id: nextMsgId(),
          kind: 'statement',
          sql: sqlText,
          statusText: `[Err] ${msg}`,
          isError: true,
          timestamp: finishedAtMs,
        },
      ],
    }));
    return;
  }

  const totalMs = data.query_ms + data.fetch_ms;
  const finishedAtMs = Date.now();
  const rows = (data.rows ?? []).map((r) => r ?? []);
  useWorkbenchStore.getState().updateTab(tabId, { page: data.page, pageSize: data.page_size });

  tabRuntime.update(tabId, (prev) => {
    let nextSets = prev.resultSets;
    let targetIndex = 1;
    if (replaceResultId) {
      const idx = prev.resultSets.findIndex((r) => r.id === replaceResultId);
      if (idx >= 0) {
        targetIndex = prev.resultSets[idx]!.index;
        const refreshed = createResultSet({
          id: qid,
          index: targetIndex,
          sql: sqlText,
          columns: data.columns,
          rows,
          hasMorePage: data.has_more,
          queryMs: data.query_ms,
          fetchMs: data.fetch_ms,
          totalMs,
        });
        nextSets = prev.resultSets.slice();
        nextSets[idx] = refreshed;
      } else {
        targetIndex = prev.resultSets.length + 1;
        nextSets = [
          ...prev.resultSets,
          createResultSet({
            id: qid,
            index: targetIndex,
            sql: sqlText,
            columns: data.columns,
            rows,
            hasMorePage: data.has_more,
            queryMs: data.query_ms,
            fetchMs: data.fetch_ms,
            totalMs,
          }),
        ];
      }
    } else {
      nextSets = [
        createResultSet({
          id: qid,
          index: 1,
          sql: sqlText,
          columns: data.columns,
          rows,
          hasMorePage: data.has_more,
          queryMs: data.query_ms,
          fetchMs: data.fetch_ms,
          totalMs,
        }),
      ];
    }

    return {
      ...prev,
      running: false,
      activeQueryId: null,
      resultSets: nextSets,
      activeResultId: qid,
      activeBottomTab: 'result',
      batchMeta: prev.batchMeta ? { ...prev.batchMeta, finishedAtMs } : null,
      summaries: prev.summaries.map((s) =>
        s.queryId === qid
          ? {
              ...s,
              status: 'ok',
              hasResult: true,
              resultSetId: qid,
              resultIndex: targetIndex,
              rowsFetched: rows.length,
              queryMs: data.query_ms,
              fetchMs: data.fetch_ms,
              totalMs,
            }
          : s,
      ),
      messages: [
        ...prev.messages.slice(-299),
        {
          id: nextMsgId(),
          kind: 'statement',
          sql: sqlText,
          statusText: `OK (结果 ${targetIndex} · 第 ${data.page} 页返回 ${rows.length} 行${data.has_more ? '，有下一页' : '，已到末页'})`,
          elapsedText: `查询时间: ${formatElapsedSec(totalMs)}`,
          timestamp: finishedAtMs,
        },
      ],
    };
  });
}

/** 原地刷新当前结果集（不清空同页签其他结果集，适用于多结果集场景下点击刷新或编辑提交后刷新） */
export async function refreshSingleResultSetInTab(
  tabId: string,
  resultSetId: string,
  sqlText: string,
  params?: Record<string, string>,
): Promise<void> {
  const store = useWorkbenchStore.getState();
  const tab = store.tabs.find((t) => t.id === tabId);
  if (!tab || !sqlText.trim()) return;

  if (tab.executionMode === 'page') {
    await executePagedInTab(tabId, sqlText, tab.page, tab.pageSize, params, resultSetId);
    return;
  }

  const sid = await ensureTabSession(tabId);
  if (!sid) return;

  const qid = `q-${Date.now().toString(36)}-r`;
  const summaryRow: QuerySummaryRow = {
    queryId: qid,
    sql: sqlText,
    status: 'running',
    hasResult: true,
    resultSetId,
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

  await new Promise<StreamJobOutcome>((resolve) => {
    activeJobsByQueryId.set(qid, { tabId, sql: sqlText, replaceResultId: resultSetId, resolve });
    const sent = streamWS.send(
      'query.start',
      {
        query_id: qid,
        session_id: sid,
        sql: sqlText,
        params,
        chunk_size: 500,
      },
      `start-${qid}`,
    );
    if (!sent) {
      activeJobsByQueryId.delete(qid);
      tabRuntime.update(tabId, (prev) => ({
        ...prev,
        running: false,
        activeQueryId: null,
        activeBottomTab: 'messages',
        summaries: prev.summaries.map((s) =>
          s.queryId === qid ? { ...s, status: 'error', errorMessage: 'WebSocket 尚未就绪，请稍后重试' } : s,
        ),
      }));
      appendMessage(tabId, {
        kind: 'error',
        sql: sqlText,
        statusText: '发送失败：WebSocket 尚未连接',
        isError: true,
      });
      resolve({ ok: false, hasResult: false, affectedRows: 0, rowsFetched: 0, totalMs: 0 });
    }
  });

  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: false,
    activeQueryId: null,
  }));
}

/** 按顺序在指定页签内执行切分好的多条语句（支持多结果集、查询与修改混合、Navicat 摘要与消息） */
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

  const batchStartedAt = Date.now();
  cancelledQueues.delete(tabId);
  // 新一轮执行：清空上一轮结果集/摘要/消息，保留干净的本轮多结果与摘要视图
  tabRuntime.update(tabId, (prev) => ({
    ...prev,
    running: true,
    activeQueryId: null,
    resultSets: [],
    activeResultId: null,
    summaries: [],
    batchMeta: {
      startedAtMs: batchStartedAt,
      totalQueries: statements.length,
    },
    messages: [],
  }));

  let batchHasResult = false;
  let batchExecuted = 0;
  let batchAffected = 0;
  let batchTotalMs = 0;
  let batchHadError = false;
  let batchWasCancelled = false;

  for (let i = 0; i < statements.length; i++) {
    if (cancelledQueues.has(tabId)) {
      batchWasCancelled = true;
      appendMessage(tabId, {
        kind: 'info',
        statusText: `已取消后续 ${statements.length - i} 条未执行语句`,
      });
      break;
    }
    const stmt = statements[i]!;
    const qid = `q-${Date.now().toString(36)}-${i}`;

    const summaryRow: QuerySummaryRow = {
      queryId: qid,
      sql: stmt.span.sql,
      status: 'running',
      hasResult: false,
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
        appendMessage(tabId, {
          kind: 'error',
          sql: stmt.span.sql,
          statusText: '发送失败：WebSocket 尚未连接',
          isError: true,
        });
        resolve({ ok: false, hasResult: false, affectedRows: 0, rowsFetched: 0, totalMs: 0 });
      }
    });

    if (!outcome.ok) {
      batchHadError = true;
      if (i + 1 < statements.length && !cancelledQueues.has(tabId)) {
        appendMessage(tabId, {
          kind: 'info',
          statusText: `第 ${i + 1} 条语句执行中止，已安全停止后续 ${statements.length - i - 1} 条语句`,
        });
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
  const batchFinishedAt = Date.now();

  tabRuntime.update(tabId, (prev) => {
    let nextBottomTab = prev.activeBottomTab;
    if (batchHadError) {
      nextBottomTab = 'messages';
    } else if (!batchHasResult && batchExecuted > 0) {
      // 若整批纯 DML/DDL 无结果集，停在「摘要」让用户立刻看到全部影响行数
      nextBottomTab = 'summary';
    } else if (batchHasResult && prev.resultSets.length > 0 && prev.activeBottomTab !== 'summary' && prev.activeBottomTab !== 'messages') {
      nextBottomTab = 'result';
    }
    return {
      ...prev,
      running: false,
      activeQueryId: null,
      batchMeta: prev.batchMeta
        ? { ...prev.batchMeta, finishedAtMs: batchFinishedAt }
        : { startedAtMs: batchStartedAt, finishedAtMs: batchFinishedAt, totalQueries: statements.length },
      activeBottomTab: nextBottomTab,
    };
  });

  // 对纯 DML/DDL 或混合执行中的写操作给予清晰反馈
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
  appendMessage(tabId, {
    kind: 'info',
    statusText: `已发送驱动级中止信号 (${rt.activeQueryId})...`,
  });
}
