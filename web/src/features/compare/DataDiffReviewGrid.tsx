import { useEffect, useMemo, useState, type MutableRefObject } from 'react';
import {
  AlertTriangle,
  Archive,
  ArrowDownWideNarrow,
  Check,
  CheckCircle2,
  CheckSquare,
  Columns3,
  Download,
  Edit3,
  FileCode2,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
  Search,
  Settings2,
  ShieldCheck,
  Square,
  Zap,
} from 'lucide-react';
import type {
  ColumnTransformRule,
  CompareOptions,
  DataCompareReport,
  DataRowDiff,
  DataRowPatchItem,
  DataTableDiff,
  DataTablePatch,
  TableRowOverride,
  TemporalColumnRule,
} from '@/shared/api/types';
import { formatCellText } from '@/features/result-grid/cellFormat';
import { CellDiffEditorModal, type CellEditContext } from './CellDiffEditorModal';
import { DiffColumnInsightsBar } from './DiffColumnInsightsBar';

export type DataRowFilter = 'all' | 'insert' | 'update' | 'delete';

export interface RowEditState {
  /** colIdx -> 用户手工改写后的最终值（可为 null） */
  values: Record<number, unknown>;
  /** UPDATE 行中用户选择「保留目标值（不更新该列）」的列名集合 */
  skippedCols: Record<string, boolean>;
  /** UPDATE 行中用户手工改写且原本不在 changed_columns 里的列名集合 */
  addedCols: Record<string, boolean>;
}

export function rowKey(table: string, idx: number): string {
  return `${table}::${idx}`;
}

/** 计算单行应用用户手工编辑后的最终写入行数组与最终更新列集合 */
export function resolveEffectiveRow(
  tb: DataTableDiff,
  row: DataRowDiff,
  edit?: RowEditState,
): {
  finalRow: unknown[];
  effectiveChangedCols: string[];
  editedColCount: number;
} {
  const baseRow = row.kind === 'delete' ? row.target_row ?? [] : row.source_row ?? [];
  const finalRow = tb.common_columns.map((_, idx) => {
    if (edit && Object.prototype.hasOwnProperty.call(edit.values, idx)) {
      return edit.values[idx];
    }
    return baseRow[idx];
  });

  if (row.kind !== 'update') {
    const editedCount = edit ? Object.keys(edit.values).length : 0;
    return {
      finalRow,
      effectiveChangedCols: row.kind === 'insert' ? tb.common_columns : [],
      editedColCount: editedCount,
    };
  }

  const changedSet = new Set<string>(row.changed_columns);
  if (edit) {
    for (const [col, skipped] of Object.entries(edit.skippedCols)) {
      if (skipped) changedSet.delete(col);
    }
    for (const [col, added] of Object.entries(edit.addedCols)) {
      if (added) changedSet.add(col);
    }
  }
  const effectiveChangedCols = tb.common_columns.filter((c) => changedSet.has(c));
  const editedColCount = edit
    ? Object.keys(edit.values).length + Object.values(edit.skippedCols).filter(Boolean).length
    : 0;
  return { finalRow, effectiveChangedCols, editedColCount };
}

interface Props {
  report: DataCompareReport;
  /** 每次发起全量新比对或导入新快照时递增，用于区分「全量重置」与「单表原地刷新」 */
  reportSessionKey: number;
  /** 最近一次单表/局部重跑更新的表名批次，仅重置这些表的勾选与改值，保留其他表进度 */
  partialRefresh?: { nonce: number; tables: string[] };
  /** 从比对快照还原的逐行勾选与手工改值状态 */
  restoredReview?: {
    nonce: number;
    rowChecked?: Record<string, boolean>;
    rowEdits?: Record<string, RowEditState>;
  };
  /** 供父组件导出快照时实时读取当前逐行勾选与单元格改值状态 */
  reviewStateGetterRef?: MutableRefObject<
    (() => { rowChecked: Record<string, boolean>; rowEdits: Record<string, RowEditState> }) | null
  >;
  maxDiffRows: number;
  selectedDataTables: Record<string, boolean>;
  onSelectedDataTablesChange: (next: Record<string, boolean>) => void;
  activeDataTable: string | null;
  onActiveDataTableChange: (name: string | null) => void;
  rowFilter: DataRowFilter;
  onRowFilterChange: (next: DataRowFilter) => void;
  syncInsert: boolean;
  onSyncInsertChange: (v: boolean) => void;
  syncUpdate: boolean;
  onSyncUpdateChange: (v: boolean) => void;
  syncDelete: boolean;
  onSyncDeleteChange: (v: boolean) => void;
  backupBeforeSync: boolean;
  onBackupBeforeSyncChange: (v: boolean) => void;
  busy: boolean;
  /** 正在单表/局部重跑的表名集合 */
  rerunningTables?: Record<string, boolean>;
  /** 打开策略抽屉并聚焦到某张表 */
  onConfigureTableRule: (tableName: string) => void;
  /** P0 差异列归因一键消噪与单元格规则试算回调 */
  compareOpts: CompareOptions;
  transforms: ColumnTransformRule[];
  onIgnoreColumn: (tableName: string, colName: string, rerunTable?: string) => void;
  onPatchCompareOptions: (patch: Partial<CompareOptions>, hint: string, rerunTable?: string) => void;
  onUpsertTemporalOverride: (rule: TemporalColumnRule, hint: string, rerunTable?: string) => void;
  onAddTransformRule: (
    rule: ColumnTransformRule,
    enableBeforeCompare: boolean,
    hint: string,
    rerunTable?: string,
  ) => void;
  onJumpToTransform: (tableName: string, colName: string, suggestedOp: ColumnTransformRule['op']) => void;
  onRerunSingleTable?: (tableName: string) => void;
  onRerunDiffTables?: () => void;
  onRerunCompare?: () => void;
  pendingRerunHint?: string | null;
  /** 导出全量差异复核表 */
  onExportDiffReview: (format: 'xlsx' | 'csv') => void;
  /** 预览可视化勾选精确行 DML + 逆向 Undo SQL */
  onPreviewCheckedRows: (patches: DataTablePatch[]) => void;
  /** 所见即所得执行可视化勾选并修改过的精确行 */
  onApplyCheckedRows: (patches: DataTablePatch[]) => void;
  /** 预览/执行海量全量流式同步（携带行级排除/覆写清单与预估全量总行数） */
  onPreviewStreamSQL: (overrides: TableRowOverride[]) => void;
  onStartStreamSync: (overrides: TableRowOverride[], expectedRows: number) => void;
}

/**
 * 可视化数据差异裁决工作台：
 * 1) 左侧表列表：搜索、仅看有差异、快捷全选/清空、表策略直达；
 * 2) 右侧交互式差异网格：逐行 Checkbox 勾选、单行控制 INSERT/UPDATE/DELETE、
 *    仅看变更列+主键开关、单击/双击单元格三向裁决与在线编辑（采用源/保旧/手改/置 NULL）；
 * 3) 底部双轨执行：精确行所见即所得提交（含自动逆向 Undo SQL） + 大表后台流式同步（叠加排除/覆写）。
 */
export function DataDiffReviewGrid({
  report,
  reportSessionKey,
  partialRefresh,
  restoredReview,
  reviewStateGetterRef,
  maxDiffRows,
  selectedDataTables,
  onSelectedDataTablesChange,
  activeDataTable,
  onActiveDataTableChange,
  rowFilter,
  onRowFilterChange,
  syncInsert,
  onSyncInsertChange,
  syncUpdate,
  onSyncUpdateChange,
  syncDelete,
  onSyncDeleteChange,
  backupBeforeSync,
  onBackupBeforeSyncChange,
  busy,
  rerunningTables = {},
  onConfigureTableRule,
  compareOpts,
  transforms,
  onIgnoreColumn,
  onPatchCompareOptions,
  onUpsertTemporalOverride,
  onAddTransformRule,
  onJumpToTransform,
  onRerunSingleTable,
  onRerunDiffTables,
  onRerunCompare,
  pendingRerunHint,
  onExportDiffReview,
  onPreviewCheckedRows,
  onApplyCheckedRows,
  onPreviewStreamSQL,
  onStartStreamSync,
}: Props) {
  const [tableSearch, setTableSearch] = useState('');
  const [onlyDiffTables, setOnlyDiffTables] = useState(false);
  const [tableSortBy, setTableSortBy] = useState<'diff_desc' | 'name'>('diff_desc');
  const [onlyChangedCols, setOnlyChangedCols] = useState(false);

  // 逐行勾选状态与单元格级在线编辑状态
  const [rowChecked, setRowChecked] = useState<Record<string, boolean>>({});
  const [rowEdits, setRowEdits] = useState<Record<string, RowEditState>>({});
  const [editingCell, setEditingCell] = useState<CellEditContext | null>(null);

  // 暴露给父组件导出快照时读取当前审核勾选与修改进度
  useEffect(() => {
    if (!reviewStateGetterRef) return;
    reviewStateGetterRef.current = () => ({ rowChecked, rowEdits });
    return () => {
      reviewStateGetterRef.current = null;
    };
  }, [reviewStateGetterRef, rowChecked, rowEdits]);

  const computeDefaultCheckedForTable = (tb: DataTableDiff): Record<string, boolean> => {
    const out: Record<string, boolean> = {};
    if (tb.skipped_reason) return out;
    const mode = tb.sync_mode || '';
    const defIns = mode === 'insert_only' || mode === 'upsert' || mode === 'full_sync' ? true : syncInsert;
    const defUpd = mode === 'upsert' || mode === 'full_sync' ? true : mode === 'insert_only' ? false : syncUpdate;
    const defDel = mode === 'full_sync' ? true : mode === 'insert_only' || mode === 'upsert' ? false : syncDelete;
    tb.diffs.forEach((row, idx) => {
      const key = rowKey(tb.table, idx);
      if (row.kind === 'insert') out[key] = defIns;
      else if (row.kind === 'update') out[key] = defUpd;
      else out[key] = defDel;
    });
    return out;
  };

  // 全量新比对会话时重置全部预览行勾选状态（局部单表重跑不触发全量重置，保留其他表进度）
  useEffect(() => {
    const nextChecked: Record<string, boolean> = {};
    for (const tb of report.tables) {
      Object.assign(nextChecked, computeDefaultCheckedForTable(tb));
    }
    setRowChecked(nextChecked);
    setRowEdits({});
    setEditingCell(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reportSessionKey]);

  // 单表 / 局部重跑完成时，仅刷新被更新那几张表的勾选与改值，绝不影响其他表
  useEffect(() => {
    if (!partialRefresh || partialRefresh.nonce === 0 || partialRefresh.tables.length === 0) return;
    const targetLow = new Set(partialRefresh.tables.map((t) => t.toLowerCase()));
    setRowChecked((prev) => {
      const next: Record<string, boolean> = {};
      for (const [k, v] of Object.entries(prev)) {
        const tbl = k.split('::')[0]?.toLowerCase() ?? '';
        if (!targetLow.has(tbl)) next[k] = v;
      }
      for (const tb of report.tables) {
        if (targetLow.has(tb.table.toLowerCase())) {
          Object.assign(next, computeDefaultCheckedForTable(tb));
        }
      }
      return next;
    });
    setRowEdits((prev) => {
      const next: Record<string, RowEditState> = {};
      for (const [k, v] of Object.entries(prev)) {
        const tbl = k.split('::')[0]?.toLowerCase() ?? '';
        if (!targetLow.has(tbl)) next[k] = v;
      }
      return next;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [partialRefresh?.nonce]);

  // 导入比对快照时还原逐行勾选与单元格改值进度
  useEffect(() => {
    if (!restoredReview || restoredReview.nonce === 0) return;
    if (restoredReview.rowChecked) {
      setRowChecked(restoredReview.rowChecked);
    }
    if (restoredReview.rowEdits) {
      setRowEdits(restoredReview.rowEdits);
    }
    setEditingCell(null);
  }, [restoredReview]);

  // 当用户切换全局 INSERT / UPDATE / DELETE 开关时，同步联动更新对应类型行的勾选状态（方便一键批量勾选或取消）
  const toggleGlobalKind = (kind: 'insert' | 'update' | 'delete', checked: boolean) => {
    if (kind === 'insert') onSyncInsertChange(checked);
    else if (kind === 'update') onSyncUpdateChange(checked);
    else onSyncDeleteChange(checked);

    setRowChecked((prev) => {
      const next = { ...prev };
      for (const tb of report.tables) {
        if (tb.skipped_reason) continue;
        tb.diffs.forEach((row, idx) => {
          if (row.kind === kind) {
            next[rowKey(tb.table, idx)] = checked;
          }
        });
      }
      return next;
    });
  };

  const filteredTables = useMemo(() => {
    const q = tableSearch.trim().toLowerCase();
    const list = report.tables.filter((tb) => {
      const hasDiff = tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0;
      if (onlyDiffTables && (!hasDiff || Boolean(tb.skipped_reason))) return false;
      if (q && !tb.table.toLowerCase().includes(q)) return false;
      return true;
    });
    if (tableSortBy === 'diff_desc') {
      return [...list].sort((a, b) => {
        const aSkip = a.skipped_reason ? 1 : 0;
        const bSkip = b.skipped_reason ? 1 : 0;
        if (aSkip !== bSkip) return aSkip - bSkip;
        const aDiff = a.insert_count + a.update_count + a.delete_count;
        const bDiff = b.insert_count + b.update_count + b.delete_count;
        if (aDiff !== bDiff) return bDiff - aDiff;
        return a.table.localeCompare(b.table);
      });
    }
    return [...list].sort((a, b) => a.table.localeCompare(b.table));
  }, [report.tables, tableSearch, onlyDiffTables, tableSortBy]);

  const currentTable: DataTableDiff | null = useMemo(() => {
    if (!activeDataTable) return null;
    return report.tables.find((t) => t.table === activeDataTable) ?? null;
  }, [report.tables, activeDataTable]);

  // 保留原始行索引，避免筛选后 rowKey 错位
  const filteredRows = useMemo(() => {
    if (!currentTable) return [];
    const list: Array<{ row: DataRowDiff; origIdx: number }> = [];
    currentTable.diffs.forEach((row, origIdx) => {
      if (rowFilter === 'all' || row.kind === rowFilter) {
        list.push({ row, origIdx });
      }
    });
    return list;
  }, [currentTable, rowFilter]);

  // 可见列集合：开启「仅看变更列 + 主键」时，隐藏本表全部展示行都未发生变化的无关列
  const visibleColumnIndices = useMemo(() => {
    if (!currentTable) return [];
    const allIdx = currentTable.common_columns.map((_, i) => i);
    if (!onlyChangedCols) return allIdx;
    const pkLow = new Set(currentTable.primary_key.map((k) => k.toLowerCase()));
    const changedSet = new Set<string>();
    for (const { row, origIdx } of filteredRows) {
      const ed = rowEdits[rowKey(currentTable.table, origIdx)];
      if (row.kind === 'update') {
        for (const c of row.changed_columns) changedSet.add(c.toLowerCase());
      }
      if (ed) {
        for (const ciStr of Object.keys(ed.values)) {
          const ci = Number(ciStr);
          if (currentTable.common_columns[ci]) changedSet.add(currentTable.common_columns[ci]!.toLowerCase());
        }
      }
    }
    const picked = allIdx.filter((i) => {
      const low = currentTable.common_columns[i]!.toLowerCase();
      return pkLow.has(low) || changedSet.has(low);
    });
    return picked.length > 0 ? picked : allIdx;
  }, [currentTable, onlyChangedCols, filteredRows, rowEdits]);

  // 汇总全部已勾选表的精准行统计、全库真实差异总数（含截断表）与修改计数
  const checkedSummary = useMemo(() => {
    let ins = 0;
    let upd = 0;
    let del = 0;
    let fullIns = 0;
    let fullUpd = 0;
    let fullDel = 0;
    let editedCells = 0;
    let truncatedTableCount = 0;
    const perTableChecked: Record<string, number> = {};

    for (const tb of report.tables) {
      if (tb.skipped_reason) continue;
      let tCount = 0;
      const isSelected = Boolean(selectedDataTables[tb.table]);
      if (isSelected) {
        if (tb.truncated) truncatedTableCount++;
        const mode = tb.sync_mode || '';
        const doIns = mode === 'insert_only' || mode === 'upsert' || mode === 'full_sync' ? true : syncInsert;
        const doUpd = mode === 'upsert' || mode === 'full_sync' ? true : mode === 'insert_only' ? false : syncUpdate;
        const doDel = mode === 'full_sync' ? true : mode === 'insert_only' || mode === 'upsert' ? false : syncDelete;
        if (doIns) fullIns += tb.insert_count;
        if (doUpd) fullUpd += tb.update_count;
        if (doDel) fullDel += tb.delete_count;
      }
      tb.diffs.forEach((row, idx) => {
        const key = rowKey(tb.table, idx);
        if (!rowChecked[key]) return;
        const { effectiveChangedCols, editedColCount } = resolveEffectiveRow(tb, row, rowEdits[key]);
        if (row.kind === 'update' && effectiveChangedCols.length === 0) {
          return;
        }
        tCount++;
        if (isSelected) {
          if (row.kind === 'insert') ins++;
          else if (row.kind === 'update') upd++;
          else del++;
          editedCells += editedColCount;
        }
      });
      perTableChecked[tb.table] = tCount;
    }
    const fullTotal = fullIns + fullUpd + fullDel;
    return {
      ins,
      upd,
      del,
      total: ins + upd + del,
      fullIns,
      fullUpd,
      fullDel,
      fullTotal,
      editedCells,
      truncatedTableCount,
      hasTruncatedSelected: truncatedTableCount > 0,
      perTableChecked,
    };
  }, [report.tables, selectedDataTables, rowChecked, rowEdits, syncInsert, syncUpdate, syncDelete]);

  const checkedDataTableNames = useMemo(
    () => Object.entries(selectedDataTables).filter(([, v]) => v).map(([k]) => k),
    [selectedDataTables],
  );

  // 构建精确行补丁载荷（供「预览精确 SQL」与「执行已勾选行」所见即所得提交）
  const buildCheckedPatches = (): DataTablePatch[] => {
    const patches: DataTablePatch[] = [];
    for (const tb of report.tables) {
      if (tb.skipped_reason || !selectedDataTables[tb.table]) continue;
      const rows: DataRowPatchItem[] = [];
      tb.diffs.forEach((row, idx) => {
        const key = rowKey(tb.table, idx);
        if (!rowChecked[key]) return;
        const { finalRow, effectiveChangedCols } = resolveEffectiveRow(tb, row, rowEdits[key]);
        if (row.kind === 'update' && effectiveChangedCols.length === 0) return;
        rows.push({
          kind: row.kind,
          key_values: row.key_values,
          row_values: row.kind === 'delete' ? undefined : finalRow,
          target_row: row.target_row,
          changed_columns: row.kind === 'update' ? effectiveChangedCols : undefined,
        });
      });
      if (rows.length > 0) {
        patches.push({
          table: tb.table,
          primary_key: tb.primary_key,
          columns: tb.common_columns,
          rows,
        });
      }
    }
    return patches;
  };

  // 构建流式同步的「行级排除 + 手工覆写」清单（无缝融合大表全量同步与小步人工微调）
  const buildStreamOverrides = (): TableRowOverride[] => {
    const overrides: TableRowOverride[] = [];
    for (const tb of report.tables) {
      if (tb.skipped_reason || !selectedDataTables[tb.table]) continue;
      const mode = tb.sync_mode || '';
      const defIns = mode === 'insert_only' || mode === 'upsert' || mode === 'full_sync' ? true : syncInsert;
      const defUpd = mode === 'upsert' || mode === 'full_sync' ? true : mode === 'insert_only' ? false : syncUpdate;
      const defDel = mode === 'full_sync' ? true : mode === 'insert_only' || mode === 'upsert' ? false : syncDelete;

      const excludedKeys: unknown[][] = [];
      const patchedRows: DataRowPatchItem[] = [];

      tb.diffs.forEach((row, idx) => {
        const key = rowKey(tb.table, idx);
        const isChecked = Boolean(rowChecked[key]);
        const edit = rowEdits[key];
        const defaultOn =
          row.kind === 'insert' ? defIns : row.kind === 'update' ? defUpd : defDel;

        if (defaultOn && !isChecked) {
          excludedKeys.push(row.key_values);
          return;
        }
        if (row.kind === 'delete' && !defaultOn && isChecked) {
          // 未全局开删除，但用户单独勾选了这一条删除
          patchedRows.push({
            kind: 'delete',
            key_values: row.key_values,
            target_row: row.target_row,
          });
          return;
        }
        if (isChecked && edit && (Object.keys(edit.values).length > 0 || Object.keys(edit.skippedCols).length > 0)) {
          const { finalRow, effectiveChangedCols } = resolveEffectiveRow(tb, row, edit);
          if (row.kind === 'update' && effectiveChangedCols.length === 0) {
            excludedKeys.push(row.key_values);
          } else {
            patchedRows.push({
              kind: row.kind,
              key_values: row.key_values,
              row_values: finalRow,
              target_row: row.target_row,
              changed_columns: row.kind === 'update' ? effectiveChangedCols : undefined,
            });
          }
        }
      });

      if (excludedKeys.length > 0 || patchedRows.length > 0) {
        overrides.push({
          table: tb.table,
          excluded_keys: excludedKeys.length > 0 ? excludedKeys : undefined,
          patched_rows: patchedRows.length > 0 ? patchedRows : undefined,
        });
      }
    }
    return overrides;
  };

  // 当前表快捷行批选
  const batchSelectCurrentRows = (mode: 'all' | 'none' | 'invert' | 'insert' | 'update' | 'delete') => {
    if (!currentTable) return;
    setRowChecked((prev) => {
      const next = { ...prev };
      if (mode === 'all' || mode === 'none' || mode === 'invert') {
        for (const { origIdx } of filteredRows) {
          const k = rowKey(currentTable.table, origIdx);
          if (mode === 'all') next[k] = true;
          else if (mode === 'none') next[k] = false;
          else next[k] = !next[k];
        }
      } else {
        currentTable.diffs.forEach((row, idx) => {
          next[rowKey(currentTable.table, idx)] = row.kind === mode;
        });
      }
      return next;
    });
    if (mode !== 'none' && !selectedDataTables[currentTable.table]) {
      onSelectedDataTablesChange({ ...selectedDataTables, [currentTable.table]: true });
    }
  };

  const resetCurrentTableEdits = () => {
    if (!currentTable) return;
    const prefix = `${currentTable.table}::`;
    setRowEdits((prev) => {
      const next: Record<string, RowEditState> = {};
      for (const [k, v] of Object.entries(prev)) {
        if (!k.startsWith(prefix)) next[k] = v;
      }
      return next;
    });
  };

  const currentTableEditCount = useMemo(() => {
    if (!currentTable) return 0;
    const prefix = `${currentTable.table}::`;
    let c = 0;
    for (const [k, ed] of Object.entries(rowEdits)) {
      if (k.startsWith(prefix)) {
        c += Object.keys(ed.values).length + Object.values(ed.skippedCols).filter(Boolean).length;
      }
    }
    return c;
  }, [currentTable, rowEdits]);

  const handleCommitCellEdit = (nextValue: unknown, applyColumnInUpdate: boolean) => {
    if (!editingCell || !currentTable) return;
    const key = rowKey(editingCell.table, editingCell.rowIdx);
    const origRow = currentTable.diffs[editingCell.rowIdx];
    if (!origRow) return;

    setRowEdits((prev) => {
      const cur: RowEditState = prev[key]
        ? {
            values: { ...prev[key]!.values },
            skippedCols: { ...prev[key]!.skippedCols },
            addedCols: { ...prev[key]!.addedCols },
          }
        : { values: {}, skippedCols: {}, addedCols: {} };

      if (editingCell.rowKind === 'update') {
        if (!applyColumnInUpdate) {
          // 保留目标库原值（本列不纳入 UPDATE SET）
          cur.skippedCols[editingCell.colName] = true;
          delete cur.addedCols[editingCell.colName];
          delete cur.values[editingCell.colIdx];
        } else {
          delete cur.skippedCols[editingCell.colName];
          if (nextValue === editingCell.originalSourceValue) {
            delete cur.values[editingCell.colIdx];
            if (!origRow.changed_columns.includes(editingCell.colName)) {
              delete cur.addedCols[editingCell.colName];
            }
          } else {
            cur.values[editingCell.colIdx] = nextValue;
            if (!origRow.changed_columns.includes(editingCell.colName)) {
              cur.addedCols[editingCell.colName] = true;
            }
          }
        }
      } else if (editingCell.rowKind === 'insert') {
        if (nextValue === editingCell.originalSourceValue) {
          delete cur.values[editingCell.colIdx];
        } else {
          cur.values[editingCell.colIdx] = nextValue;
        }
      }
      return { ...prev, [key]: cur };
    });

    // 用户编辑了该行某列，自动确保该行与该表被勾选
    if (applyColumnInUpdate) {
      setRowChecked((prev) => ({ ...prev, [key]: true }));
      if (!selectedDataTables[editingCell.table]) {
        onSelectedDataTablesChange({ ...selectedDataTables, [editingCell.table]: true });
      }
    }
  };

  const handleResetCellEdit = () => {
    if (!editingCell) return;
    const key = rowKey(editingCell.table, editingCell.rowIdx);
    setRowEdits((prev) => {
      const cur = prev[key];
      if (!cur) return prev;
      const next: RowEditState = {
        values: { ...cur.values },
        skippedCols: { ...cur.skippedCols },
        addedCols: { ...cur.addedCols },
      };
      delete next.values[editingCell.colIdx];
      delete next.skippedCols[editingCell.colName];
      delete next.addedCols[editingCell.colName];
      return { ...prev, [key]: next };
    });
  };

  const selectAllDiffTables = (checked: boolean) => {
    const next: Record<string, boolean> = {};
    for (const tb of report.tables) {
      if (!tb.skipped_reason && (tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0)) {
        next[tb.table] = checked;
      }
    }
    onSelectedDataTablesChange(next);
  };

  return (
    <>
      {/* 顶部全局统计与筛选条 */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
        <div className="flex flex-wrap items-center gap-3">
          <span className="font-medium">
            {report.source_dialect} → {report.target_dialect}
          </span>
          {report.target_read_only && (
            <span className="px-1.5 py-0.2 rounded bg-amber-500/18 text-amber-300 text-[10px]">
              目标为备份归档 · 只读对比
            </span>
          )}
          <span className="text-emerald-400 font-mono-code">+{report.total_insert} 新增</span>
          <span className="text-amber-400 font-mono-code">~{report.total_update} 变更</span>
          <span className="text-sky-400 font-mono-code">
            {report.total_delete} 目标独有({checkedSummary.del > 0 ? `已勾删 ${checkedSummary.del}` : '默认保留'})
          </span>
          <span className="text-[var(--text-muted)]">· {report.duration_ms}ms</span>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {(
            [
              ['all', '全部差异'],
              ['insert', '仅新增'],
              ['update', '仅变更'],
              ['delete', '仅目标独有'],
            ] as const
          ).map(([id, label]) => (
            <button
              key={id}
              type="button"
              onClick={() => onRowFilterChange(id)}
              className={`px-2 py-0.5 rounded cursor-pointer ${
                rowFilter === id
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              {label}
            </button>
          ))}
          <button
            type="button"
            onClick={() => setOnlyChangedCols((v) => !v)}
            className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border cursor-pointer ${
              onlyChangedCols
                ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] font-medium'
                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="宽表聚焦：仅显示主键列与存在变更/人工修改的列"
          >
            <Columns3 className="w-3 h-3" /> 仅看变更列
          </button>
        </div>
      </div>

      {/* 主体：左表清单 + 右侧可勾选可编辑差异网格 */}
      <div className="flex-1 min-h-0 flex overflow-hidden">
        {/* 左侧表汇总勾选栏 */}
        <div className="w-[310px] shrink-0 border-r border-[var(--border-subtle)] flex flex-col bg-[var(--bg-surface)]">
          <div className="shrink-0 p-1.5 border-b border-[var(--border-subtle)] space-y-1.5">
            <div className="flex items-center gap-1">
              <div className="relative flex-1 min-w-0">
                <Search className="w-3 h-3 absolute left-2 top-2 text-[var(--text-muted)]" />
                <input
                  value={tableSearch}
                  onChange={(e) => setTableSearch(e.target.value)}
                  placeholder="筛选表名..."
                  className="w-full pl-6 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                />
              </div>
              <button
                type="button"
                onClick={() => setTableSortBy((s) => (s === 'diff_desc' ? 'name' : 'diff_desc'))}
                title={tableSortBy === 'diff_desc' ? '当前按差异行数降序排列（点击切换为按表名字母排序）' : '当前按表名字母排序（点击切换为按差异行数降序）'}
                className={`inline-flex items-center gap-0.5 px-1.5 py-1 rounded border text-[10px] shrink-0 cursor-pointer ${
                  tableSortBy === 'diff_desc'
                    ? 'border-[var(--accent-primary)]/50 bg-[var(--accent-primary)]/12 text-[var(--accent-primary)]'
                    : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <ArrowDownWideNarrow className="w-3 h-3" />
                {tableSortBy === 'diff_desc' ? '差异↓' : '表名'}
              </button>
            </div>
            <div className="flex items-center justify-between text-[10px] text-[var(--text-secondary)]">
              <label className="inline-flex items-center gap-1 cursor-pointer">
                <input
                  type="checkbox"
                  checked={onlyDiffTables}
                  onChange={(e) => setOnlyDiffTables(e.target.checked)}
                />
                仅看有差异 ({report.tables.filter((t) => !t.skipped_reason && (t.insert_count > 0 || t.update_count > 0 || t.delete_count > 0)).length})
              </label>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => selectAllDiffTables(true)}
                  className="hover:text-[var(--text-primary)] cursor-pointer"
                >
                  全选差异
                </button>
                <span>·</span>
                <button
                  type="button"
                  onClick={() => selectAllDiffTables(false)}
                  className="hover:text-[var(--text-primary)] cursor-pointer"
                >
                  清空
                </button>
              </div>
            </div>
          </div>

          <div className="flex-1 overflow-y-auto p-1.5 space-y-1">
            {filteredTables.length === 0 ? (
              <div className="py-10 text-center text-[var(--text-muted)] text-[11px]">无匹配表</div>
            ) : (
              filteredTables.map((tb) => {
                const active = tb.table === activeDataTable;
                const skipped = Boolean(tb.skipped_reason);
                const hasDiff = tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0;
                const rowCheckedCnt = checkedSummary.perTableChecked[tb.table] ?? 0;
                return (
                  <div
                    key={tb.table}
                    onClick={() => onActiveDataTableChange(tb.table)}
                    className={`group flex items-start gap-2 px-2 py-1.5 rounded-md cursor-pointer border ${
                      active
                        ? 'bg-[var(--bg-active)] border-[var(--accent-primary)]/60'
                        : 'border-transparent hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    <input
                      type="checkbox"
                      className="mt-0.5"
                      disabled={skipped || !hasDiff}
                      checked={Boolean(selectedDataTables[tb.table])}
                      onClick={(e) => e.stopPropagation()}
                      onChange={(e) =>
                        onSelectedDataTablesChange({ ...selectedDataTables, [tb.table]: e.target.checked })
                      }
                    />
                    <div className="min-w-0 flex-1 space-y-0.5">
                      <div className="flex items-center justify-between gap-1">
                        <span className="font-mono-code font-medium truncate" title={tb.table}>
                          {tb.table}
                        </span>
                        <div className="flex items-center gap-1 shrink-0">
                          {(tb.rule_warnings?.length ?? 0) > 0 && (
                            <span
                              title={tb.rule_warnings.join('\n')}
                              className="text-amber-400 shrink-0"
                            >
                              <AlertTriangle className="w-3 h-3" />
                            </span>
                          )}
                          {rowCheckedCnt > 0 && selectedDataTables[tb.table] && (
                            <span className="px-1 rounded text-[9px] bg-emerald-500/18 text-emerald-300 font-mono-code">
                              选{rowCheckedCnt}
                            </span>
                          )}
                          {tb.sync_mode && (
                            <span className="px-1 rounded text-[9px] bg-[var(--bg-elevated)] text-[var(--accent-primary)] border border-[var(--border-subtle)]">
                              {tb.sync_mode}
                            </span>
                          )}
                          {!skipped && !hasDiff && (
                            <span className="text-[10px] text-[var(--accent-success)]">一致</span>
                          )}
                          {onRerunSingleTable && (
                            <button
                              type="button"
                              disabled={Boolean(rerunningTables[tb.table.toLowerCase()])}
                              onClick={(e) => {
                                e.stopPropagation();
                                onRerunSingleTable(tb.table);
                              }}
                              title={`仅重跑此表 (${tb.table})，原地刷新，不动其他表`}
                              className={`p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--accent-primary)] cursor-pointer ${
                                rerunningTables[tb.table.toLowerCase()]
                                  ? 'opacity-100 text-[var(--accent-primary)]'
                                  : 'opacity-0 group-hover:opacity-100'
                              }`}
                            >
                              <RefreshCw
                                className={`w-3 h-3 ${
                                  rerunningTables[tb.table.toLowerCase()] ? 'animate-spin' : ''
                                }`}
                              />
                            </button>
                          )}
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onConfigureTableRule(tb.table);
                            }}
                            title="配置此表的同步策略 / 增量 WHERE / 忽略列 / 匹配键"
                            className="opacity-0 group-hover:opacity-100 p-0.5 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                          >
                            <Settings2 className="w-3 h-3" />
                          </button>
                        </div>
                      </div>
                      {skipped ? (
                        <div className="text-[10px] text-[var(--accent-warning)]">{tb.skipped_reason}</div>
                      ) : (
                        <div className="flex items-center gap-2 font-mono-code text-[10px]">
                          <span className="text-emerald-400">+{tb.insert_count}</span>
                          <span className="text-amber-400">~{tb.update_count}</span>
                          <span className="text-sky-400" title="仅目标端存在的记录（默认保留不删除）">
                            保留{tb.delete_count}
                          </span>
                          <span className="text-[var(--text-muted)]">={tb.identical_rows}</span>
                        </div>
                      )}
                    </div>
                  </div>
                );
              })
            )}
          </div>
        </div>

        {/* 右侧可视化逐行勾选 + 单元格级在线编辑差异网格 */}
        <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
          {!currentTable ? (
            <div className="flex-1 flex items-center justify-center text-[var(--text-muted)]">
              选择左侧表查看逐行与逐字段差异明细
            </div>
          ) : currentTable.skipped_reason ? (
            <div className="p-6 text-center text-[var(--accent-warning)] space-y-2">
              <AlertTriangle className="w-7 h-7 mx-auto" />
              <div className="font-medium">表 {currentTable.table} 已跳过数据比对</div>
              <div className="text-[11px]">{currentTable.skipped_reason}</div>
            </div>
          ) : filteredRows.length === 0 ? (
            <div className="flex-1 flex flex-col items-center justify-center text-[var(--text-muted)] gap-1">
              <CheckCircle2 className="w-7 h-7 text-[var(--accent-success)]" />
              <div>表 {currentTable.table} 在当前筛选下无差异行（一致 {currentTable.identical_rows} 行）</div>
            </div>
          ) : (
            <>
              {/* 单表交互工具条：快捷逐行勾选 + 修改提示 */}
              <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-2.5 py-1 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[10px]">
                <div className="flex flex-wrap items-center gap-1">
                  <span className="text-[var(--text-muted)] mr-1">逐行批选:</span>
                  <button
                    type="button"
                    onClick={() => batchSelectCurrentRows('all')}
                    className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    <CheckSquare className="w-3 h-3" /> 全选当前
                  </button>
                  <button
                    type="button"
                    onClick={() => batchSelectCurrentRows('invert')}
                    className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    反选
                  </button>
                  <button
                    type="button"
                    onClick={() => batchSelectCurrentRows('insert')}
                    className="px-1.5 py-0.5 rounded border border-emerald-500/30 text-emerald-400 hover:bg-emerald-500/12 cursor-pointer"
                  >
                    仅选新增
                  </button>
                  <button
                    type="button"
                    onClick={() => batchSelectCurrentRows('update')}
                    className="px-1.5 py-0.5 rounded border border-amber-500/30 text-amber-400 hover:bg-amber-500/12 cursor-pointer"
                  >
                    仅选变更
                  </button>
                  <button
                    type="button"
                    onClick={() => batchSelectCurrentRows('delete')}
                    className="px-1.5 py-0.5 rounded border border-red-500/30 text-red-400 hover:bg-red-500/12 cursor-pointer"
                    title="勾选后将把目标独有行纳入 DELETE 执行"
                  >
                    仅选待删
                  </button>
                  <button
                    type="button"
                    onClick={() => batchSelectCurrentRows('none')}
                    className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    <Square className="w-3 h-3" /> 全不选
                  </button>
                </div>

                <div className="flex items-center gap-2 text-[var(--text-muted)]">
                  <span className="inline-flex items-center gap-1">
                    <Edit3 className="w-3 h-3 text-[var(--accent-primary)]" /> 点击任意单元格可查看全文、三向裁决或手工改值
                  </span>
                  {currentTableEditCount > 0 && (
                    <button
                      type="button"
                      onClick={resetCurrentTableEdits}
                      className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-blue-500/40 bg-blue-500/12 text-blue-300 hover:bg-blue-500/20 cursor-pointer"
                    >
                      <RotateCcw className="w-3 h-3" /> 撤销本表 {currentTableEditCount} 处修改
                    </button>
                  )}
                </div>
              </div>

              {currentTable.truncated && (
                <div className="shrink-0 px-3 py-1 bg-amber-500/12 border-b border-amber-500/30 text-[11px] text-[var(--accent-warning)]">
                  差异行超过预览上限 {maxDiffRows} 行，网格展示前 {currentTable.diffs.length} 行；你可勾选精确行先小批执行，或直接点底部「后台全量流式同步」（自动带上你在预览页里取消勾选和手工修改的行覆写）。
                </div>
              )}

              {/* P0 差异列聚合归因 + 规则告警 + 一键消噪 */}
              <DiffColumnInsightsBar
                table={currentTable}
                compareOpts={compareOpts}
                onIgnoreColumn={(t, c) => onIgnoreColumn(t, c)}
                onPatchCompareOptions={(p, h) => onPatchCompareOptions(p, h)}
                onUpsertTemporalOverride={(r, h) => onUpsertTemporalOverride(r, h)}
                onJumpToTransform={onJumpToTransform}
                onRerunCurrentTable={onRerunSingleTable}
                onRerunDiffTables={onRerunDiffTables}
                onRerunCompare={onRerunCompare}
                diffTablesCount={
                  report.tables.filter(
                    (t) => !t.skipped_reason && (t.insert_count > 0 || t.update_count > 0 || t.delete_count > 0),
                  ).length
                }
                pendingRerunHint={pendingRerunHint}
              />

              <div className="flex-1 overflow-auto">
                <table className="w-full border-collapse text-[11px] font-mono-code">
                  <thead className="sticky top-0 z-10 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)]">
                    <tr>
                      <th className="px-2 py-1.5 text-center w-8 border-r border-[var(--border-subtle)]">选</th>
                      <th className="px-2 py-1.5 text-left w-20 border-r border-[var(--border-subtle)]">动作</th>
                      {visibleColumnIndices.map((cIdx) => {
                        const col = currentTable.common_columns[cIdx]!;
                        const isPK = currentTable.primary_key.some((pk) => pk.toLowerCase() === col.toLowerCase());
                        return (
                          <th
                            key={col}
                            className="px-2 py-1.5 text-left border-r border-[var(--border-subtle)] whitespace-nowrap"
                          >
                            {isPK ? `🔑 ${col}` : col}
                          </th>
                        );
                      })}
                    </tr>
                  </thead>
                  <tbody>
                    {filteredRows.map(({ row, origIdx }) => {
                      const rKey = rowKey(currentTable.table, origIdx);
                      const isChecked = Boolean(rowChecked[rKey]);
                      const edit = rowEdits[rKey];
                      const { finalRow, effectiveChangedCols } = resolveEffectiveRow(currentTable, row, edit);
                      const effectiveChangedSet = new Set(effectiveChangedCols);
                      const origChangedSet = new Set(row.changed_columns);

                      const rowBg = !isChecked
                        ? 'opacity-50 bg-transparent'
                        : row.kind === 'insert'
                          ? 'bg-emerald-500/8'
                          : row.kind === 'delete'
                            ? 'bg-red-500/10'
                            : 'bg-amber-500/7';

                      return (
                        <tr
                          key={origIdx}
                          className={`border-b border-[var(--border-subtle)]/70 transition-opacity ${rowBg}`}
                          title={row.preview_sql || ''}
                        >
                          <td className="px-2 py-1 text-center border-r border-[var(--border-subtle)]">
                            <input
                              type="checkbox"
                              aria-label={`勾选第 ${origIdx + 1} 行`}
                              checked={isChecked}
                              onChange={(e) => {
                                const v = e.target.checked;
                                setRowChecked((prev) => ({ ...prev, [rKey]: v }));
                                if (v && !selectedDataTables[currentTable.table]) {
                                  onSelectedDataTablesChange({ ...selectedDataTables, [currentTable.table]: true });
                                }
                              }}
                            />
                          </td>
                          <td className="px-2 py-1 border-r border-[var(--border-subtle)] font-sans whitespace-nowrap">
                            {row.kind === 'insert' ? (
                              <span
                                className={`px-1.5 py-0.2 rounded text-[10px] font-semibold ${
                                  isChecked
                                    ? 'bg-emerald-500/20 text-emerald-400'
                                    : 'bg-[var(--bg-elevated)] text-[var(--text-muted)]'
                                }`}
                              >
                                {isChecked ? '+INSERT' : '跳过新增'}
                              </span>
                            ) : row.kind === 'delete' ? (
                              <span
                                className={`px-1.5 py-0.2 rounded text-[10px] font-semibold ${
                                  isChecked
                                    ? 'bg-red-500/22 text-red-400'
                                    : 'bg-sky-500/18 text-sky-400'
                                }`}
                              >
                                {isChecked ? '-DELETE' : '目标保留'}
                              </span>
                            ) : (
                              <span
                                className={`px-1.5 py-0.2 rounded text-[10px] font-semibold ${
                                  isChecked && effectiveChangedCols.length > 0
                                    ? 'bg-amber-500/20 text-amber-400'
                                    : 'bg-[var(--bg-elevated)] text-[var(--text-muted)]'
                                }`}
                              >
                                {isChecked && effectiveChangedCols.length > 0 ? '~UPDATE' : '跳过变更'}
                              </span>
                            )}
                          </td>

                          {visibleColumnIndices.map((cIdx) => {
                            const col = currentTable.common_columns[cIdx]!;
                            const isPK = currentTable.primary_key.some((pk) => pk.toLowerCase() === col.toLowerCase());
                            const origSrcVal = row.source_row ? row.source_row[cIdx] : undefined;
                            const dstVal = row.target_row ? row.target_row[cIdx] : undefined;
                            const curVal = finalRow[cIdx];

                            const hasManualValue = Boolean(edit && Object.prototype.hasOwnProperty.call(edit.values, cIdx));
                            const isSkippedCol = Boolean(edit?.skippedCols[col]);
                            const curStr = formatCellText(curVal);
                            const dstStr = formatCellText(dstVal);

                            const openEditor = () =>
                              setEditingCell({
                                table: currentTable.table,
                                rowIdx: origIdx,
                                rowKind: row.kind,
                                colName: col,
                                colIdx: cIdx,
                                isPK,
                                originalSourceValue: origSrcVal,
                                targetValue: dstVal,
                                currentValue: curVal,
                                isColumnApplied: effectiveChangedSet.has(col),
                              });

                            if (row.kind === 'insert') {
                              return (
                                <td
                                  key={col}
                                  onClick={openEditor}
                                  className={`px-2 py-1 border-r border-[var(--border-subtle)] max-w-[260px] truncate cursor-pointer hover:ring-1 hover:ring-inset hover:ring-[var(--accent-primary)] ${
                                    hasManualValue
                                      ? 'bg-blue-500/18 text-blue-200 font-semibold'
                                      : 'text-emerald-300'
                                  }`}
                                  title="点击查看全文或修改待插入值"
                                >
                                  {hasManualValue && (
                                    <span className="mr-1 px-1 rounded bg-blue-500/30 text-blue-200 text-[9px] font-sans">
                                      已改
                                    </span>
                                  )}
                                  {curStr}
                                </td>
                              );
                            }

                            if (row.kind === 'delete') {
                              return (
                                <td
                                  key={col}
                                  onClick={openEditor}
                                  className={`px-2 py-1 border-r border-[var(--border-subtle)] max-w-[260px] truncate cursor-pointer hover:ring-1 hover:ring-inset hover:ring-[var(--accent-primary)] ${
                                    isChecked ? 'text-red-300 line-through' : 'text-sky-300/90'
                                  }`}
                                  title="点击查看完整单元格内容"
                                >
                                  {dstStr}
                                </td>
                              );
                            }

                            // UPDATE 行
                            const isEffectiveChanged = effectiveChangedSet.has(col);
                            const wasOrigChanged = origChangedSet.has(col);
                            return (
                              <td
                                key={col}
                                onClick={openEditor}
                                className={`px-2 py-1 border-r border-[var(--border-subtle)] max-w-[300px] truncate cursor-pointer hover:ring-1 hover:ring-inset hover:ring-[var(--accent-primary)] ${
                                  hasManualValue
                                    ? 'bg-blue-500/20 text-blue-100 font-semibold'
                                    : isSkippedCol
                                      ? 'bg-sky-500/12 text-sky-300'
                                      : isEffectiveChanged
                                        ? 'bg-amber-500/22 text-[var(--text-primary)] font-semibold'
                                        : 'text-[var(--text-muted)]'
                                }`}
                                title="点击进行字段级三向裁决（用源值 / 保目标值 / 手工改值）"
                              >
                                {isSkippedCol ? (
                                  <span>
                                    <span className="mr-1 px-1 rounded bg-sky-500/25 text-sky-200 text-[9px] font-sans">
                                      保旧
                                    </span>
                                    {dstStr}
                                  </span>
                                ) : isEffectiveChanged || hasManualValue ? (
                                  <span>
                                    {hasManualValue && (
                                      <span className="mr-1 px-1 rounded bg-blue-500/30 text-blue-200 text-[9px] font-sans">
                                        已改
                                      </span>
                                    )}
                                    {(wasOrigChanged || hasManualValue) && (
                                      <>
                                        <span className="text-red-300 line-through mr-1">{dstStr}</span>
                                        <span className="text-[var(--text-muted)] mr-1">→</span>
                                      </>
                                    )}
                                    <span className={hasManualValue ? 'text-blue-200' : 'text-emerald-300'}>{curStr}</span>
                                  </span>
                                ) : (
                                  curStr
                                )}
                              </td>
                            );
                          })}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </>
          )}
        </div>
      </div>

      {/* 底部可视化执行栏：支持「精确行所见即所得落库」与「全量流式后台同步」双轨 */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)]">
        <div className="flex flex-wrap items-center gap-3 text-[11px]">
          <span className="text-[var(--text-secondary)]">
            已选 <strong>{checkedDataTableNames.length}</strong> 表 ·{' '}
            {checkedSummary.hasTruncatedSelected ? (
              <>
                预览已勾 <strong className="text-[var(--text-primary)]">{checkedSummary.total.toLocaleString()}</strong> / 全库差异{' '}
                <strong className="text-sky-300">{checkedSummary.fullTotal.toLocaleString()}</strong> 行
                <span
                  className="ml-1.5 px-1.5 py-0.2 rounded bg-amber-500/20 text-amber-300 text-[10px]"
                  title={`有 ${checkedSummary.truncatedTableCount} 张表超出单表 ${maxDiffRows} 行预览上限；「执行已勾选行」仅写预览页勾中行，「全量流式同步」无截断写入全部 ${checkedSummary.fullTotal.toLocaleString()} 行并生成可回滚 .dbpatch 变更包`}
                >
                  含 {checkedSummary.truncatedTableCount} 截断表
                </span>
              </>
            ) : (
              <>
                精确勾选 <strong className="text-[var(--text-primary)]">{checkedSummary.total.toLocaleString()}</strong> 行
              </>
            )}
            <span className="ml-1 font-mono-code text-[10px]">
              (<span className="text-emerald-400">+{checkedSummary.ins}</span>{' '}
              <span className="text-amber-400">~{checkedSummary.upd}</span>{' '}
              <span className={checkedSummary.del > 0 ? 'text-red-400' : 'text-sky-400'}>-{checkedSummary.del}</span>)
            </span>
            {checkedSummary.editedCells > 0 && (
              <span className="ml-1.5 px-1.5 py-0.2 rounded bg-blue-500/20 text-blue-300 text-[10px]">
                含 {checkedSummary.editedCells} 处人工改值
              </span>
            )}
          </span>

          {!report.target_read_only && (
            <>
              <label className="inline-flex items-center gap-1 cursor-pointer text-emerald-400">
                <input
                  type="checkbox"
                  checked={syncInsert}
                  onChange={(e) => toggleGlobalKind('insert', e.target.checked)}
                />
                INSERT
              </label>
              <label className="inline-flex items-center gap-1 cursor-pointer text-amber-400">
                <input
                  type="checkbox"
                  checked={syncUpdate}
                  onChange={(e) => toggleGlobalKind('update', e.target.checked)}
                />
                UPDATE
              </label>
              <label
                className="inline-flex items-center gap-1 cursor-pointer text-red-400"
                title="全局删除开关默认关闭，保护目标库并行期新增数据；你也可在上方网格单独勾某条执行删除"
              >
                <input
                  type="checkbox"
                  checked={syncDelete}
                  onChange={(e) => toggleGlobalKind('delete', e.target.checked)}
                />
                DELETE (高危)
              </label>
              <label className="inline-flex items-center gap-1 cursor-pointer text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  checked={backupBeforeSync}
                  onChange={(e) => onBackupBeforeSyncChange(e.target.checked)}
                />
                <Archive className="w-3 h-3 text-[var(--accent-primary)]" />
                前置备份 (.dbbak)
              </label>
            </>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            disabled={busy}
            onClick={() => onExportDiffReview('xlsx')}
            className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
            title="导出全量差异明细 Excel 复核表"
          >
            <Download className="w-3.5 h-3.5 text-emerald-400" />
            导出复核 (XLSX)
          </button>

          {!report.target_read_only && (
            <>
              <button
                type="button"
                disabled={checkedSummary.total === 0 || busy}
                onClick={() => onPreviewCheckedRows(buildCheckedPatches())}
                className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
                title="生成已勾选并微调过的精确同步 DML 与自动逆向回滚 Undo SQL"
              >
                <FileCode2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                预览精确 SQL (+回滚)
              </button>

              <button
                type="button"
                disabled={checkedSummary.total === 0 || busy}
                onClick={() => onApplyCheckedRows(buildCheckedPatches())}
                className={`inline-flex items-center gap-1 px-3 py-1.5 rounded text-white font-medium cursor-pointer disabled:opacity-40 ${
                  checkedSummary.del > 0
                    ? 'bg-[var(--accent-danger)] hover:opacity-90'
                    : 'bg-[var(--accent-success)] hover:opacity-90'
                }`}
                title="所见即所得：仅执行上方网格中已勾选（含手工改值）的精确记录，并自动生成回滚脚本"
              >
                {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
                执行已勾选行 ({checkedSummary.total})
              </button>

              {(checkedSummary.hasTruncatedSelected || checkedDataTableNames.length > 1) && (
                <button
                  type="button"
                  disabled={checkedDataTableNames.length === 0 || busy}
                  onClick={() => onStartStreamSync(buildStreamOverrides(), checkedSummary.fullTotal)}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer disabled:opacity-40"
                  title="大批量全量无截断流式同步（Multi-Row 批插提速 + 外键收敛 + 自动生成可一键回滚/重放的 .dbpatch 变更包，并叠加网格排除与改值）"
                >
                  {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Play className="w-3.5 h-3.5 fill-current" />}
                  全量流式同步{checkedSummary.fullTotal > 0 ? ` (${checkedSummary.fullTotal.toLocaleString()})` : ''}
                </button>
              )}

              {!(checkedSummary.hasTruncatedSelected || checkedDataTableNames.length > 1) && (
                <button
                  type="button"
                  disabled={checkedDataTableNames.length === 0 || busy}
                  onClick={() => onPreviewStreamSQL(buildStreamOverrides())}
                  className="inline-flex items-center gap-1 px-2 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer disabled:opacity-40"
                  title="按后台流式引擎预览整表同步 DML"
                >
                  <Zap className="w-3 h-3" /> 整表流式预览
                </button>
              )}
            </>
          )}

          {report.target_read_only && (
            <span className="inline-flex items-center gap-1 text-[11px] text-amber-300">
              <ShieldCheck className="w-3.5 h-3.5" /> 只读比对模式，不可直接写入 .dbbak
            </span>
          )}
        </div>
      </div>

      {/* 单元格三向裁决、在线编辑与所见即所得规则实时试算弹窗 */}
      <CellDiffEditorModal
        target={editingCell}
        onClose={() => setEditingCell(null)}
        onCommit={handleCommitCellEdit}
        onResetCell={handleResetCellEdit}
        compareOpts={compareOpts}
        transforms={transforms}
        onSaveTemporalOverride={onUpsertTemporalOverride}
        onPatchCompareOptions={onPatchCompareOptions}
        onAddTransformRule={onAddTransformRule}
        onIgnoreColumn={onIgnoreColumn}
      />
    </>
  );
}
