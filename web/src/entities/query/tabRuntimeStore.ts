import { useSyncExternalStore } from 'react';
import type { ColumnMeta, EditPlanResult, ExplainReport, RowChange } from '@/shared/api/types';

export interface QuerySummaryRow {
  queryId: string;
  sql: string;
  status: 'running' | 'ok' | 'error' | 'cancelled';
  rowsFetched: number;
  affectedRows: number;
  queryMs: number;
  fetchMs: number;
  totalMs: number;
  errorMessage?: string;
  timestamp: number;
}

export interface TabRuntimeData {
  running: boolean;
  activeQueryId: string | null;
  lastExecutedSQL: string;
  columns: ColumnMeta[];
  /** 紧凑二维行值数组，流式到达时原地 O(1) 均摊追加，零 O(N^2) 拷贝 */
  rows: unknown[][];
  /** 行数组版本号（流式原地追加后递增，配合 RAF 节流通知 React） */
  rowsVersion: number;
  hasMorePage: boolean;
  summaries: QuerySummaryRow[];
  messages: string[];
  activeBottomTab: 'result' | 'summary' | 'messages' | 'explain';
  explainReport: ExplainReport | null;

  /** 网格编辑态（按 tabId 隔离持久化，切页签永不丢失） */
  editMode: boolean;
  editPlan: EditPlanResult | null;
  /** key = `${rowIndex}:${colIndex}` -> 新值 */
  dirtyCells: Record<string, unknown>;
  /** 新增待提交行（与 columns 列序对应） */
  insertedRows: unknown[][];
  /** 标记待删除的原行下标集合 */
  deletedRowIndices: number[];
}

function createEmptyRuntime(): TabRuntimeData {
  return {
    running: false,
    activeQueryId: null,
    lastExecutedSQL: '',
    columns: [],
    rows: [],
    rowsVersion: 0,
    hasMorePage: false,
    summaries: [],
    messages: [],
    activeBottomTab: 'result',
    explainReport: null,
    editMode: false,
    editPlan: null,
    dirtyCells: {},
    insertedRows: [],
    deletedRowIndices: [],
  };
}

/**
 * 独立于 React 树外的按 tabId 隔离运行时数据池：
 * 1) 流式 chunk 原地 push 追加 + 80ms 合并节流广播，100 万行零 O(N^2) 拷贝、不卡主线程；
 * 2) 切换页签时编辑态与结果集 100% 存活不丢失。
 */
class TabRuntimeRegistry {
  private map = new Map<string, TabRuntimeData>();
  private listeners = new Map<string, Set<() => void>>();
  private flushTimers = new Map<string, number>();

  public get(tabId: string): TabRuntimeData {
    let cur = this.map.get(tabId);
    if (!cur) {
      cur = createEmptyRuntime();
      this.map.set(tabId, cur);
    }
    return cur;
  }

  public update(tabId: string, updater: (prev: TabRuntimeData) => TabRuntimeData): void {
    this.clearScheduledFlush(tabId);
    const next = updater(this.get(tabId));
    this.map.set(tabId, next);
    this.notify(tabId);
  }

  /**
   * 高频流式 chunk 专用 O(N) 原地追加：
   * 直接向底桶 rows push 新行并记录最新 fetched 计数，节流每 ~80ms 才生成一次浅快照通知 UI，
   * 彻底消灭百万行流式接收时的 O(N^2) concat 拷贝与掉帧。
   */
  public appendRowsThrottled(tabId: string, queryId: string, chunk: unknown[][], totalFetched: number): void {
    if (chunk.length === 0) return;
    const cur = this.get(tabId);
    // 原地追加（避免每次 concat 拷贝全量数组）
    for (let i = 0; i < chunk.length; i++) {
      cur.rows.push(chunk[i]!);
    }
    const nextSummaries = cur.summaries.map((s) =>
      s.queryId === queryId ? { ...s, rowsFetched: totalFetched } : s,
    );
    const nextSnapshot: TabRuntimeData = {
      ...cur,
      rowsVersion: cur.rowsVersion + 1,
      summaries: nextSummaries,
    };
    this.map.set(tabId, nextSnapshot);

    // 首包立即刷新让用户秒见首屏数据；后续包按 80ms 节流合并渲染
    if (cur.rowsVersion === 0 || cur.rows.length <= chunk.length) {
      this.clearScheduledFlush(tabId);
      this.notify(tabId);
      return;
    }
    if (!this.flushTimers.has(tabId)) {
      const timer = window.setTimeout(() => {
        this.flushTimers.delete(tabId);
        this.notify(tabId);
      }, 80);
      this.flushTimers.set(tabId, timer);
    }
  }

  public remove(tabId: string): void {
    this.clearScheduledFlush(tabId);
    this.map.delete(tabId);
    this.listeners.delete(tabId);
  }

  public subscribe(tabId: string, listener: () => void): () => void {
    let set = this.listeners.get(tabId);
    if (!set) {
      set = new Set();
      this.listeners.set(tabId, set);
    }
    set.add(listener);
    return () => {
      set?.delete(listener);
    };
  }

  private clearScheduledFlush(tabId: string): void {
    const t = this.flushTimers.get(tabId);
    if (t !== undefined) {
      window.clearTimeout(t);
      this.flushTimers.delete(tabId);
    }
  }

  private notify(tabId: string): void {
    const subs = this.listeners.get(tabId);
    if (subs) {
      subs.forEach((fn) => fn());
    }
  }
}

export const tabRuntime = new TabRuntimeRegistry();

export function useTabRuntime(tabId: string): TabRuntimeData {
  return useSyncExternalStore(
    (cb) => tabRuntime.subscribe(tabId, cb),
    () => tabRuntime.get(tabId),
  );
}

/** 将某页签网格的脏编辑态汇编为后端标准 RowChange[]（含乐观锁原值） */
export function buildRowChangesFromRuntime(rt: TabRuntimeData): RowChange[] {
  const plan = rt.editPlan;
  if (!plan || !plan.editable) return [];

  const cols = rt.columns;
  const colIndexByName = new Map<string, number>();
  cols.forEach((c, idx) => colIndexByName.set(c.name.toLowerCase(), idx));

  const keyCols = plan.primary_key.length > 0 ? plan.primary_key : cols.map((c) => c.name);
  const deletedSet = new Set(rt.deletedRowIndices);
  const changes: RowChange[] = [];

  // 1. 删除行
  for (const rIdx of rt.deletedRowIndices) {
    const row = rt.rows[rIdx];
    if (!row) continue;
    const keys: Record<string, unknown> = {};
    const oldValues: Record<string, unknown> = {};
    for (const k of keyCols) {
      const ci = colIndexByName.get(k.toLowerCase());
      if (ci !== undefined) keys[k] = row[ci] ?? null;
    }
    cols.forEach((c, ci) => {
      oldValues[c.name] = row[ci] ?? null;
    });
    changes.push({ op: 'delete', keys, old_values: oldValues });
  }

  // 2. 修改行（按行聚合全部脏单元格）
  const dirtyByRow = new Map<number, Map<number, unknown>>();
  for (const [cellKey, newVal] of Object.entries(rt.dirtyCells)) {
    const [rStr, cStr] = cellKey.split(':');
    const rIdx = Number(rStr);
    const cIdx = Number(cStr);
    if (Number.isNaN(rIdx) || Number.isNaN(cIdx) || deletedSet.has(rIdx)) continue;
    let rowMap = dirtyByRow.get(rIdx);
    if (!rowMap) {
      rowMap = new Map();
      dirtyByRow.set(rIdx, rowMap);
    }
    rowMap.set(cIdx, newVal);
  }

  for (const [rIdx, cellMap] of dirtyByRow.entries()) {
    const origRow = rt.rows[rIdx];
    if (!origRow) continue;
    const keys: Record<string, unknown> = {};
    for (const k of keyCols) {
      const ci = colIndexByName.get(k.toLowerCase());
      if (ci !== undefined) keys[k] = origRow[ci] ?? null;
    }
    const oldValues: Record<string, unknown> = {};
    const newValues: Record<string, unknown> = {};
    for (const [cIdx, newVal] of cellMap.entries()) {
      const colName = cols[cIdx]?.name;
      if (!colName) continue;
      oldValues[colName] = origRow[cIdx] ?? null;
      newValues[colName] = newVal;
    }
    changes.push({ op: 'update', keys, old_values: oldValues, new_values: newValues });
  }

  // 3. 新增行
  for (const insRow of rt.insertedRows) {
    const newValues: Record<string, unknown> = {};
    cols.forEach((c, ci) => {
      if (insRow[ci] !== undefined) {
        newValues[c.name] = insRow[ci];
      }
    });
    if (Object.keys(newValues).length > 0) {
      changes.push({ op: 'insert', new_values: newValues });
    }
  }

  return changes;
}
