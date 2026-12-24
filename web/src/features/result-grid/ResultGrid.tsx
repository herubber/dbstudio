import { useDeferredValue, useEffect, useMemo, useRef, useState } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import {
  ArrowDown,
  ArrowUp,
  Braces,
  ChevronLeft,
  ChevronRight,
  Columns3,
  Copy,
  Download,
  Eye,
  FileCode2,
  FileText,
  Filter,
  KeyRound,
  LayoutList,
  Loader2,
  Pin,
  Search,
  Table2,
  X,
} from 'lucide-react';
import { isWireBytes, type ColumnMeta } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import type { WorkbenchTab } from '@/entities/workbench/store';
import { createResultSet, tabRuntime, useTabRuntime, type ResultSetState } from '@/entities/query/tabRuntimeStore';
import { openNewQueryTab, openTextOutputTab } from '@/features/connections/sessionActions';
import {
  EXPORT_SQL_DIALECT_OPTIONS,
  buildRowSQL,
  downloadTextFile,
  exportRowsAsCSV,
  exportRowsAsJSON,
  exportRowsAsMarkdown,
  exportRowsAsSQL,
  exportRowsAsTSV,
  formatCellText,
  formatColumnDisplayName,
  formatSqlLiteral,
  inferTableNameFromSQL,
  isNumericNativeType,
  normalizeExportSqlDialect,
  parseEditedInput,
  quoteSqlIdentForDialect,
  toEditableString,
  type ExportSqlDialect,
  type ExportSqlMode,
} from './cellFormat';
import { formatSpatialCompact, formatVectorCompact } from './spatialVectorUtils';
import { CellInspectorDrawer, type InspectedCellTarget } from './CellInspectorDrawer';
import { GridEditBar } from './GridEditBar';
import { RecordFormView } from './RecordFormView';
import { ResultJsonView } from './ResultJsonView';

interface ResultGridProps {
  tab: WorkbenchTab;
  resultSet: ResultSetState | null;
  onRefresh: () => void;
  onPageChange: (nextPage: number, nextPageSize: number) => void;
}

const EMPTY_RESULT_SET: ResultSetState = createResultSet({
  id: '',
  index: 0,
  sql: '',
  columns: [],
});

type DisplayRow =
  | { kind: 'inserted'; insertIdx: number }
  | { kind: 'existing'; origIdx: number };

interface RectSelection {
  r0: number;
  c0: number; // 可见列下标 (orderedCols index)
  r1: number;
  c1: number;
}

/** O(1) 空间与更新开销的网格选区：主矩形范围 + Ctrl+Click 离散附加单元 */
interface GridSelection {
  rect: RectSelection | null;
  /** key = `${displayIdx}:${origColIdx}` */
  extras: Set<string>;
}

interface ContextMenuState {
  x: number;
  y: number;
  displayIdx: number;
  colIdx: number;
  visColPos: number;
}

const ROW_NUM_WIDTH = 52;
const DEFAULT_COL_WIDTH = 150;
const EMPTY_SELECTION: GridSelection = { rect: null, extras: new Set() };
const MAX_STATS_CELLS = 25_000;
const MAX_CLIPBOARD_CELLS = 100_000;

function normalizeRect(r: RectSelection) {
  return {
    rMin: Math.min(r.r0, r.r1),
    rMax: Math.max(r.r0, r.r1),
    cMin: Math.min(r.c0, r.c1),
    cMax: Math.max(r.c0, r.c1),
  };
}

function compareValues(a: unknown, b: unknown): number {
  if (a === b) return 0;
  if (a === null || a === undefined) return -1;
  if (b === null || b === undefined) return 1;
  if (typeof a === 'number' && typeof b === 'number') return a - b;
  const na = Number(a);
  const nb = Number(b);
  if (
    typeof a !== 'boolean' &&
    typeof b !== 'boolean' &&
    !Number.isNaN(na) &&
    !Number.isNaN(nb) &&
    String(a).trim() !== '' &&
    String(b).trim() !== ''
  ) {
    return na - nb;
  }
  return formatCellText(a).localeCompare(formatCellText(b), 'zh-CN');
}

/**
 * 百万行 × 百列宽表双向虚拟滚动结果网格：
 * - 纵向行虚拟 + 横向列虚拟（非固定列），DOM 恒定 ~300 节点，60fps 无卡顿；
 * - O(1) 矩形选区模型（支持鼠标按住拖拉圈选、Shift 扩展、Ctrl 多选、Ctrl+A 全选、Ctrl+C 复制 TSV）；
 * - React 19 useDeferredValue 异步防抖筛选；
 * - 三视图无缝切换（网格 / 表单 / 虚拟化 JSON）+ 格式 × 去向（复制 / 编辑器 / 下载）离线导出。
 */
export function ResultGrid({ tab, resultSet, onRefresh, onPageChange }: ResultGridProps) {
  const rt = useTabRuntime(tab.id);
  const activeRS = resultSet ?? EMPTY_RESULT_SET;
  const scrollParentRef = useRef<HTMLDivElement | null>(null);

  const [viewMode, setViewMode] = useState<'grid' | 'form' | 'json'>('grid');
  const [filterText, setFilterText] = useState('');
  const deferredFilter = useDeferredValue(filterText);
  const isFiltering = filterText !== deferredFilter;

  const [colFilters, setColFilters] = useState<Record<number, string>>({});
  const deferredColFilters = useDeferredValue(colFilters);
  const [colFilterMenu, setColFilterMenu] = useState<{ colIdx: number; x: number; y: number } | null>(null);

  const [sortState, setSortState] = useState<{ colIdx: number; dir: 'asc' | 'desc' } | null>(null);
  const [hiddenCols, setHiddenCols] = useState<Record<number, boolean>>({});
  const [pinnedCols, setPinnedCols] = useState<Record<number, boolean>>({});
  const [colWidths, setColWidths] = useState<Record<number, number>>({});
  const [colMenuOpen, setColMenuOpen] = useState(false);
  const [exportMenuOpen, setExportMenuOpen] = useState(false);
  const [exportOnlySelected, setExportOnlySelected] = useState(false);
  const [exportSqlDialect, setExportSqlDialect] = useState<ExportSqlDialect>(() =>
    normalizeExportSqlDialect(tab.driver),
  );
  const [exportSqlMode, setExportSqlMode] = useState<ExportSqlMode>('insert');
  const [exportSqlTable, setExportSqlTable] = useState('');
  const [exportSqlConflictKeys, setExportSqlConflictKeys] = useState('');

  const [selection, setSelection] = useState<GridSelection>(EMPTY_SELECTION);
  const dragAnchorRef = useRef<{ displayIdx: number; visColPos: number } | null>(null);
  const isDraggingRef = useRef(false);
  const [activeDisplayRow, setActiveDisplayRow] = useState(0);
  const [editingCell, setEditingCell] = useState<{ displayIdx: number; colIdx: number; draft: string } | null>(null);
  const [inspectedTarget, setInspectedTarget] = useState<InspectedCellTarget | null>(null);
  const [ctxMenu, setCtxMenu] = useState<ContextMenuState | null>(null);

  useEffect(() => {
    const onMouseUp = () => {
      isDraggingRef.current = false;
    };
    window.addEventListener('mouseup', onMouseUp);
    return () => window.removeEventListener('mouseup', onMouseUp);
  }, []);

  // 切换结果集或列结构变化时重置列视图与选区状态（带上 activeRS.id 防止同列结构结果集串状态）
  const colSignature = useMemo(
    () => `${activeRS.id}|${activeRS.columns.map((c) => `${c.name}:${c.native_type}`).join('|')}`,
    [activeRS.id, activeRS.columns],
  );
  useEffect(() => {
    setSortState(null);
    setColFilters({});
    setColFilterMenu(null);
    setHiddenCols({});
    setPinnedCols({});
    setColWidths({});
    setSelection(EMPTY_SELECTION);
    setEditingCell(null);
    setActiveDisplayRow(0);
  }, [colSignature]);

  useEffect(() => {
    if (!ctxMenu) return;
    const onDown = () => setCtxMenu(null);
    window.addEventListener('click', onDown);
    return () => window.removeEventListener('click', onDown);
  }, [ctxMenu]);

  useEffect(() => {
    if (!colFilterMenu) return;
    const onDown = () => setColFilterMenu(null);
    window.addEventListener('click', onDown);
    return () => window.removeEventListener('click', onDown);
  }, [colFilterMenu]);

  const pkSet = useMemo(
    () => new Set((activeRS.editPlan?.primary_key ?? []).map((k) => k.toLowerCase())),
    [activeRS.editPlan?.primary_key],
  );
  const deletedSet = useMemo(() => new Set(activeRS.deletedRowIndices), [activeRS.deletedRowIndices]);

  // 可见列分为：左固定列（常驻）+ 可滚动普通列（横向虚拟化）
  const { orderedCols, pinnedColsList, scrollableColsList } = useMemo(() => {
    const pinned: { col: ColumnMeta; index: number }[] = [];
    const normal: { col: ColumnMeta; index: number }[] = [];
    activeRS.columns.forEach((col, index) => {
      if (hiddenCols[index]) return;
      if (pinnedCols[index]) pinned.push({ col, index });
      else normal.push({ col, index });
    });
    return {
      orderedCols: [...pinned, ...normal],
      pinnedColsList: pinned,
      scrollableColsList: normal,
    };
  }, [activeRS.columns, hiddenCols, pinnedCols]);

  // 计算左固定区累计偏移与总宽
  const { pinnedOffsets, pinnedTotalWidth } = useMemo(() => {
    const offsets: Record<number, number> = {};
    let left = ROW_NUM_WIDTH;
    for (const item of pinnedColsList) {
      offsets[item.index] = left;
      left += colWidths[item.index] ?? DEFAULT_COL_WIDTH;
    }
    return { pinnedOffsets: offsets, pinnedTotalWidth: left };
  }, [pinnedColsList, colWidths]);

  const getExistingCellValue = (origIdx: number, colIdx: number): unknown => {
    const key = `${origIdx}:${colIdx}`;
    if (key in activeRS.dirtyCells) return activeRS.dirtyCells[key];
    return activeRS.rows[origIdx]?.[colIdx] ?? null;
  };

  // 经延迟筛选 + 排序后的展示行清单（依赖 rowsVersion 适配 O(N) 原地追加）
  const displayRows = useMemo<DisplayRow[]>(() => {
    const list: DisplayRow[] = [];
    for (let i = 0; i < activeRS.insertedRows.length; i++) {
      list.push({ kind: 'inserted', insertIdx: i });
    }

    const q = deferredFilter.trim().toLowerCase();
    const activeColFilters = Object.entries(deferredColFilters)
      .map(([k, v]) => ({ colIdx: Number(k), needle: v.trim().toLowerCase() }))
      .filter((item) => item.needle !== '');
    const rowCount = activeRS.rows.length;
    const colCount = activeRS.columns.length;

    // 快速无筛选无排序路径：避免额外扫描开销
    if (!q && activeColFilters.length === 0 && !sortState) {
      for (let r = 0; r < rowCount; r++) {
        list.push({ kind: 'existing', origIdx: r });
      }
      return list;
    }

    const matchedIndices: number[] = [];
    if (!q && activeColFilters.length === 0) {
      for (let r = 0; r < rowCount; r++) matchedIndices.push(r);
    } else {
      for (let r = 0; r < rowCount; r++) {
        const row = activeRS.rows[r]!;
        let colOk = true;
        for (let fi = 0; fi < activeColFilters.length; fi++) {
          const { colIdx, needle } = activeColFilters[fi]!;
          const key = `${r}:${colIdx}`;
          const v = key in activeRS.dirtyCells ? activeRS.dirtyCells[key] : row[colIdx];
          if (!formatCellText(v).toLowerCase().includes(needle)) {
            colOk = false;
            break;
          }
        }
        if (!colOk) continue;

        if (!q) {
          matchedIndices.push(r);
          continue;
        }
        let hit = false;
        for (let c = 0; c < colCount; c++) {
          const key = `${r}:${c}`;
          const v = key in activeRS.dirtyCells ? activeRS.dirtyCells[key] : row[c];
          if (formatCellText(v).toLowerCase().includes(q)) {
            hit = true;
            break;
          }
        }
        if (hit) matchedIndices.push(r);
      }
    }

    if (sortState) {
      const { colIdx, dir } = sortState;
      const factor = dir === 'asc' ? 1 : -1;
      matchedIndices.sort((a, b) => {
        const ka = `${a}:${colIdx}`;
        const kb = `${b}:${colIdx}`;
        const va = ka in activeRS.dirtyCells ? activeRS.dirtyCells[ka] : activeRS.rows[a]?.[colIdx];
        const vb = kb in activeRS.dirtyCells ? activeRS.dirtyCells[kb] : activeRS.rows[b]?.[colIdx];
        return compareValues(va, vb) * factor;
      });
    }

    for (const origIdx of matchedIndices) {
      list.push({ kind: 'existing', origIdx });
    }
    return list;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeRS.id, activeRS.insertedRows.length, activeRS.rowsVersion, activeRS.rows.length, activeRS.columns.length, activeRS.dirtyCells, deferredFilter, deferredColFilters, sortState]);

  // 纵向虚拟化（行）
  const rowVirtualizer = useVirtualizer({
    count: displayRows.length,
    getScrollElement: () => scrollParentRef.current,
    estimateSize: () => 28,
    overscan: 12,
  });

  // 横向虚拟化（非固定列）
  const colVirtualizer = useVirtualizer({
    horizontal: true,
    count: scrollableColsList.length,
    getScrollElement: () => scrollParentRef.current,
    estimateSize: (i) => {
      const item = scrollableColsList[i];
      return item ? (colWidths[item.index] ?? DEFAULT_COL_WIDTH) : DEFAULT_COL_WIDTH;
    },
    overscan: 4,
  });

  // 列宽或可见列变更时刷新横向虚拟布局
  useEffect(() => {
    colVirtualizer.measure();
  }, [colVirtualizer, colWidths, scrollableColsList]);

  const totalTableWidth = pinnedTotalWidth + colVirtualizer.getTotalSize();

  const getDisplayCellValue = (displayIdx: number, colIdx: number): unknown => {
    const dr = displayRows[displayIdx];
    if (!dr) return null;
    if (dr.kind === 'inserted') return activeRS.insertedRows[dr.insertIdx]?.[colIdx] ?? null;
    return getExistingCellValue(dr.origIdx, colIdx);
  };

  const getDisplayRowVisibleValues = (displayIdx: number): unknown[] => {
    const out = new Array(orderedCols.length);
    for (let i = 0; i < orderedCols.length; i++) {
      out[i] = getDisplayCellValue(displayIdx, orderedCols[i]!.index);
    }
    return out;
  };

  const isDisplayCellDirty = (displayIdx: number, colIdx: number): boolean => {
    const dr = displayRows[displayIdx];
    if (!dr) return false;
    if (dr.kind === 'inserted') return true;
    return `${dr.origIdx}:${colIdx}` in activeRS.dirtyCells;
  };

  const writeDisplayCellValue = (displayIdx: number, colIdx: number, nextVal: unknown) => {
    const dr = displayRows[displayIdx];
    if (!dr || !activeRS.id) return;
    if (dr.kind === 'inserted') {
      tabRuntime.updateResultSet(tab.id, activeRS.id, (prev) => {
        const nextInserted = prev.insertedRows.map((row, i) => {
          if (i !== dr.insertIdx) return row;
          const cloned = [...row];
          cloned[colIdx] = nextVal;
          return cloned;
        });
        return { ...prev, insertedRows: nextInserted };
      });
      return;
    }
    const origVal = activeRS.rows[dr.origIdx]?.[colIdx] ?? null;
    const key = `${dr.origIdx}:${colIdx}`;
    tabRuntime.updateResultSet(tab.id, activeRS.id, (prev) => {
      const nextDirty = { ...prev.dirtyCells };
      if (Object.is(origVal, nextVal)) {
        delete nextDirty[key];
      } else {
        nextDirty[key] = nextVal;
      }
      return { ...prev, dirtyCells: nextDirty };
    });
  };

  // O(1) 判断单元格是否在当前选区内
  const isCellSelected = (displayIdx: number, visColPos: number, origColIdx: number): boolean => {
    if (selection.rect) {
      const { rMin, rMax, cMin, cMax } = normalizeRect(selection.rect);
      if (displayIdx >= rMin && displayIdx <= rMax && visColPos >= cMin && visColPos <= cMax) {
        return true;
      }
    }
    return selection.extras.has(`${displayIdx}:${origColIdx}`);
  };

  const selectionCellCount = useMemo(() => {
    let total = 0;
    let rectBounds: ReturnType<typeof normalizeRect> | null = null;
    if (selection.rect && orderedCols.length > 0 && displayRows.length > 0) {
      rectBounds = normalizeRect(selection.rect);
      const rMax = Math.min(rectBounds.rMax, displayRows.length - 1);
      const cMax = Math.min(rectBounds.cMax, orderedCols.length - 1);
      if (rMax >= rectBounds.rMin && cMax >= rectBounds.cMin) {
        total += (rMax - rectBounds.rMin + 1) * (cMax - rectBounds.cMin + 1);
      }
    }
    if (selection.extras.size > 0) {
      const visPosByOrig = new Map<number, number>();
      orderedCols.forEach((o, vp) => visPosByOrig.set(o.index, vp));
      selection.extras.forEach((k) => {
        const [rStr, cStr] = k.split(':');
        const r = Number(rStr);
        const c = Number(cStr);
        const vp = visPosByOrig.get(c);
        if (vp === undefined) return;
        if (rectBounds && r >= rectBounds.rMin && r <= rectBounds.rMax && vp >= rectBounds.cMin && vp <= rectBounds.cMax) {
          return;
        }
        total++;
      });
    }
    return total;
  }, [selection, orderedCols, displayRows.length]);

  const hasSelection = selectionCellCount > 0;

  // 计算选中原行索引（供删行按钮使用，上限防大选区卡顿）
  const selectedExistingRowIndices = useMemo(() => {
    const set = new Set<number>();
    if (selection.rect) {
      const { rMin, rMax } = normalizeRect(selection.rect);
      const capped = Math.min(rMax, rMin + 5000, displayRows.length - 1);
      for (let r = rMin; r <= capped; r++) {
        const dr = displayRows[r];
        if (dr?.kind === 'existing') set.add(dr.origIdx);
      }
    }
    selection.extras.forEach((k) => {
      const dr = displayRows[Number(k.split(':')[0])];
      if (dr?.kind === 'existing') set.add(dr.origIdx);
    });
    return Array.from(set);
  }, [selection, displayRows]);

  // 底部选中区域实时聚合统计（上限保护 MAX_STATS_CELLS，永远不卡主线程）
  const selectionStats = useMemo(() => {
    if (!hasSelection) return null;
    let count = 0;
    let nonNull = 0;
    let numCount = 0;
    let sum = 0;
    let min = Infinity;
    let max = -Infinity;
    let truncated = false;

    const visitValue = (val: unknown) => {
      count++;
      if (val !== null && val !== undefined) {
        nonNull++;
        if (typeof val === 'number' && Number.isFinite(val)) {
          numCount++;
          sum += val;
          if (val < min) min = val;
          if (val > max) max = val;
        } else if (typeof val === 'string' && /^-?\d+(\.\d+)?$/.test(val.trim())) {
          const n = Number(val.trim());
          if (Number.isFinite(n)) {
            numCount++;
            sum += n;
            if (n < min) min = n;
            if (n > max) max = n;
          }
        }
      }
    };

    let rectBounds: ReturnType<typeof normalizeRect> | null = null;
    if (selection.rect && orderedCols.length > 0 && displayRows.length > 0) {
      rectBounds = normalizeRect(selection.rect);
      const rMax = Math.min(rectBounds.rMax, displayRows.length - 1);
      const cMax = Math.min(rectBounds.cMax, orderedCols.length - 1);
      outer: for (let r = rectBounds.rMin; r <= rMax; r++) {
        for (let vc = rectBounds.cMin; vc <= cMax; vc++) {
          if (count >= MAX_STATS_CELLS) {
            truncated = true;
            break outer;
          }
          visitValue(getDisplayCellValue(r, orderedCols[vc]!.index));
        }
      }
    }

    if (!truncated && selection.extras.size > 0) {
      const visPosByOrig = new Map<number, number>();
      orderedCols.forEach((o, vp) => visPosByOrig.set(o.index, vp));
      for (const k of selection.extras) {
        if (count >= MAX_STATS_CELLS) {
          truncated = true;
          break;
        }
        const [rStr, cStr] = k.split(':');
        const r = Number(rStr);
        const c = Number(cStr);
        const vp = visPosByOrig.get(c);
        if (vp === undefined) continue;
        if (rectBounds && r >= rectBounds.rMin && r <= rectBounds.rMax && vp >= rectBounds.cMin && vp <= rectBounds.cMax) {
          continue;
        }
        visitValue(getDisplayCellValue(r, c));
      }
    }

    return {
      totalCells: selectionCellCount,
      sampled: truncated,
      count,
      nonNull,
      numCount,
      sum,
      avg: numCount > 0 ? sum / numCount : 0,
      min: numCount > 0 ? min : 0,
      max: numCount > 0 ? max : 0,
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hasSelection, selection, selectionCellCount, displayRows, orderedCols, activeRS.dirtyCells, activeRS.insertedRows]);

  const handleToggleSort = (colIdx: number) => {
    setSortState((prev) => {
      if (!prev || prev.colIdx !== colIdx) return { colIdx, dir: 'asc' };
      if (prev.dir === 'asc') return { colIdx, dir: 'desc' };
      return null;
    });
  };

  const handleStartColResize = (e: React.MouseEvent, colIdx: number) => {
    e.stopPropagation();
    e.preventDefault();
    const startX = e.clientX;
    const startW = colWidths[colIdx] ?? DEFAULT_COL_WIDTH;
    const onMove = (ev: MouseEvent) => {
      const next = Math.max(64, Math.min(640, startW + (ev.clientX - startX)));
      setColWidths((prev) => ({ ...prev, [colIdx]: next }));
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  /** 双击表头右侧分隔线，自动扫描表头与前 200 行样本自适应计算最佳列宽 */
  const handleAutoFitColWidth = (colIdx: number) => {
    const col = activeRS.columns[colIdx];
    if (!col) return;
    const measureStrPx = (s: string) => {
      let units = 0;
      const capped = s.length > 80 ? s.slice(0, 80) : s;
      for (let i = 0; i < capped.length; i++) {
        units += capped.charCodeAt(i) > 0x7f ? 1.7 : 1;
      }
      return units * 7.4;
    };
    const headerTitle = `${formatColumnDisplayName(col)} ${col.native_type || ''}`;
    let maxPx = measureStrPx(headerTitle) + 46;
    const sampleCount = Math.min(displayRows.length, 200);
    for (let dIdx = 0; dIdx < sampleCount; dIdx++) {
      const val = getDisplayCellValue(dIdx, colIdx);
      const compact =
        formatVectorCompact(val, col.native_type) ??
        formatSpatialCompact(val, col.native_type) ??
        formatCellText(val);
      const w = measureStrPx(compact) + 24;
      if (w > maxPx) maxPx = w;
    }
    const fitted = Math.max(84, Math.min(480, Math.round(maxPx)));
    setColWidths((prev) => ({ ...prev, [colIdx]: fitted }));
  };

  /** 获取当前选区涵盖的全部展示行索引（去重有序，支持多行批量生成 INSERT / UPSERT） */
  const getSelectedDisplayRowIndices = (fallbackDisplayIdx: number): number[] => {
    const rowSet = new Set<number>();
    if (selection.rect) {
      const rMin = Math.min(selection.rect.r0, selection.rect.r1);
      const rMax = Math.max(selection.rect.r0, selection.rect.r1);
      for (let r = rMin; r <= rMax; r++) {
        if (r >= 0 && r < displayRows.length) rowSet.add(r);
      }
    }
    for (const k of selection.extras) {
      const r = Number(k.split(':')[0]);
      if (Number.isInteger(r) && r >= 0 && r < displayRows.length) rowSet.add(r);
    }
    if (rowSet.size === 0 && fallbackDisplayIdx >= 0 && fallbackDisplayIdx < displayRows.length) {
      rowSet.add(fallbackDisplayIdx);
    }
    return Array.from(rowSet).sort((a, b) => a - b);
  };

  const handleCellMouseDown = (displayIdx: number, colIdx: number, visColPos: number, e: React.MouseEvent) => {
    if (e.button !== 0) return;
    if (editingCell?.displayIdx === displayIdx && editingCell?.colIdx === colIdx) return;
    scrollParentRef.current?.focus({ preventScroll: true });
    setActiveDisplayRow(displayIdx);
    const key = `${displayIdx}:${colIdx}`;

    if (e.ctrlKey || e.metaKey) {
      dragAnchorRef.current = { displayIdx, visColPos };
      setSelection((prev) => {
        const nextExtras = new Set(prev.extras);
        if (nextExtras.has(key)) nextExtras.delete(key);
        else nextExtras.add(key);
        return { rect: prev.rect, extras: nextExtras };
      });
    } else if (e.shiftKey && dragAnchorRef.current) {
      setSelection({
        rect: {
          r0: dragAnchorRef.current.displayIdx,
          c0: dragAnchorRef.current.visColPos,
          r1: displayIdx,
          c1: visColPos,
        },
        extras: new Set(),
      });
    } else {
      dragAnchorRef.current = { displayIdx, visColPos };
      isDraggingRef.current = true;
      setSelection({
        rect: { r0: displayIdx, c0: visColPos, r1: displayIdx, c1: visColPos },
        extras: new Set(),
      });
    }
  };

  const handleCellMouseEnter = (displayIdx: number, visColPos: number) => {
    if (!isDraggingRef.current || !dragAnchorRef.current) return;
    // O(1) 更新矩形四顶点，百万行拖选完全零分配
    setSelection({
      rect: {
        r0: dragAnchorRef.current.displayIdx,
        c0: dragAnchorRef.current.visColPos,
        r1: displayIdx,
        c1: visColPos,
      },
      extras: new Set(),
    });
  };

  const handleSelectWholeRow = (displayIdx: number) => {
    scrollParentRef.current?.focus({ preventScroll: true });
    setActiveDisplayRow(displayIdx);
    if (orderedCols.length === 0) return;
    dragAnchorRef.current = { displayIdx, visColPos: 0 };
    setSelection({
      rect: { r0: displayIdx, c0: 0, r1: displayIdx, c1: orderedCols.length - 1 },
      extras: new Set(),
    });
  };

  /** 将当前 O(1) 选区抽取为有序二维矩阵（供复制与导出） */
  const extractSelectedMatrix = (maxCells = MAX_CLIPBOARD_CELLS): { cols: ColumnMeta[]; rows: unknown[][]; tooLarge?: boolean } | null => {
    if (!hasSelection) return null;
    if (selectionCellCount > maxCells) {
      return { cols: [], rows: [], tooLarge: true };
    }

    // 快捷纯矩形路径
    if (selection.rect && selection.extras.size === 0) {
      const { rMin, rMax, cMin, cMax } = normalizeRect(selection.rect);
      const safeRMax = Math.min(rMax, displayRows.length - 1);
      const safeCMax = Math.min(cMax, orderedCols.length - 1);
      const cols: ColumnMeta[] = [];
      const colIndices: number[] = [];
      for (let vc = cMin; vc <= safeCMax; vc++) {
        cols.push(orderedCols[vc]!.col);
        colIndices.push(orderedCols[vc]!.index);
      }
      const rows: unknown[][] = [];
      for (let r = rMin; r <= safeRMax; r++) {
        rows.push(colIndices.map((ci) => getDisplayCellValue(r, ci)));
      }
      return { cols, rows };
    }

    // 混合选区（矩形 + Ctrl 离散点选）
    const rowSet = new Set<number>();
    const visColSet = new Set<number>();
    const picked = new Set<string>();
    const visPosByOrig = new Map<number, number>();
    orderedCols.forEach((o, vp) => visPosByOrig.set(o.index, vp));

    if (selection.rect) {
      const { rMin, rMax, cMin, cMax } = normalizeRect(selection.rect);
      const safeRMax = Math.min(rMax, displayRows.length - 1);
      const safeCMax = Math.min(cMax, orderedCols.length - 1);
      for (let r = rMin; r <= safeRMax; r++) {
        rowSet.add(r);
        for (let vc = cMin; vc <= safeCMax; vc++) {
          visColSet.add(vc);
          picked.add(`${r}:${vc}`);
        }
      }
    }
    selection.extras.forEach((k) => {
      const [rStr, cStr] = k.split(':');
      const r = Number(rStr);
      const vp = visPosByOrig.get(Number(cStr));
      if (vp !== undefined && r < displayRows.length) {
        rowSet.add(r);
        visColSet.add(vp);
        picked.add(`${r}:${vp}`);
      }
    });

    const sortedRows = Array.from(rowSet).sort((a, b) => a - b);
    const sortedVisCols = Array.from(visColSet).sort((a, b) => a - b);
    const cols = sortedVisCols.map((vc) => orderedCols[vc]!.col);
    const rows = sortedRows.map((r) =>
      sortedVisCols.map((vc) => (picked.has(`${r}:${vc}`) ? getDisplayCellValue(r, orderedCols[vc]!.index) : null)),
    );
    return { cols, rows };
  };

  const copySelectedCells = async (includeHeader = false) => {
    const mat = extractSelectedMatrix(MAX_CLIPBOARD_CELLS);
    if (!mat) {
      toast.info('请先点选或拖拉圈选网格内容');
      return;
    }
    if (mat.tooLarge) {
      toast.warning(
        `选区超过 ${MAX_CLIPBOARD_CELLS.toLocaleString()} 个单元格`,
        '大批量数据请使用上方「导出 → 下载」生成文件，避免剪贴板卡顿',
      );
      return;
    }
    const text =
      mat.rows.length === 1 && mat.cols.length === 1 && !includeHeader
        ? formatCellText(mat.rows[0]![0])
        : exportRowsAsTSV(mat.cols, mat.rows, includeHeader);

    const ok = await safeCopyText(text);
    if (ok) {
      toast.success(
        mat.rows.length === 1 && mat.cols.length === 1 && !includeHeader
          ? '已复制选中单元格'
          : `已复制 ${mat.rows.length} 行 × ${mat.cols.length} 列${includeHeader ? '（含表头）' : ''}，可直接粘贴至 Excel`,
      );
    } else {
      const baseName = (tab.tableName || tab.title || 'selection').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
      openTextOutputTab(`${baseName}_选区.tsv`, text, 'tsv');
      toast.warning('浏览器限制自动写入剪贴板', '已将选区打开在编辑器页签中，可直接 Ctrl+A / Ctrl+C 复制');
    }
  };

  /** 将选区中右键所在列的单元格值去重格式化为 SQL `col IN (...)` 条件并复制到剪贴板 */
  const copySelectedColumnAsInClause = async (clickedDisplayIdx: number, clickedColIdx: number) => {
    const targetCol = activeRS.columns[clickedColIdx];
    if (!targetCol) return;

    // 收集选区中涉及的行下标；若右键行未在选区中则直接对该单元格生效
    const rowSet = new Set<number>();
    const visPosByOrig = new Map<number, number>();
    orderedCols.forEach((o, vp) => visPosByOrig.set(o.index, vp));
    const clickedVisCol = visPosByOrig.get(clickedColIdx);

    if (selection.rect && clickedVisCol !== undefined) {
      const { rMin, rMax, cMin, cMax } = normalizeRect(selection.rect);
      const safeRMax = Math.min(rMax, displayRows.length - 1);
      if (clickedVisCol >= cMin && clickedVisCol <= cMax && clickedDisplayIdx >= rMin && clickedDisplayIdx <= safeRMax) {
        for (let r = rMin; r <= safeRMax; r++) {
          rowSet.add(r);
        }
      }
    }
    selection.extras.forEach((k) => {
      const [rStr, cStr] = k.split(':');
      const r = Number(rStr);
      const ci = Number(cStr);
      if (ci === clickedColIdx && r < displayRows.length) {
        rowSet.add(r);
      }
    });
    if (rowSet.size === 0) {
      rowSet.add(clickedDisplayIdx);
    }

    const sortedRows = Array.from(rowSet).sort((a, b) => a - b);
    const isNumCol = isNumericNativeType(targetCol.native_type);
    const seen = new Set<string>();
    const literals: string[] = [];
    let nullCount = 0;

    for (const r of sortedRows) {
      const v = getDisplayCellValue(r, clickedColIdx);
      if (v === null || v === undefined) {
        nullCount++;
        continue;
      }
      let lit: string;
      if (isNumCol && typeof v === 'string' && /^-?\d+(\.\d+)?$/.test(v.trim())) {
        // 大整数(BIGINT/雪花ID)以字符串透传时按裸数值拼装，避免加引号或精度丢失
        lit = v.trim();
      } else {
        lit = formatSqlLiteral(v, exportSqlDialect);
      }
      if (!seen.has(lit)) {
        seen.add(lit);
        literals.push(lit);
      }
    }

    const qCol = quoteSqlIdentForDialect(targetCol.name, exportSqlDialect);
    const clause =
      literals.length === 0 ? `${qCol} IS NULL` : `${qCol} IN (${literals.join(', ')})`;

    const ok = await safeCopyText(clause);
    if (ok) {
      if (literals.length === 0) {
        toast.success(`选中值全为空，已复制 ${clause}`);
      } else {
        const nullHint = nullCount > 0 ? `（已跳过 ${nullCount} 个 NULL）` : '';
        toast.success(`已复制 ${targetCol.name} IN (...) 条件`, `共 ${literals.length} 个去重值${nullHint}`);
      }
    } else {
      openTextOutputTab(`${targetCol.name}_in.sql`, clause, 'sql');
      toast.warning('剪贴板受限，已将 IN 条件发送到编辑器页签');
    }
  };

  const handleGridKeyDown = (e: React.KeyboardEvent) => {
    if (editingCell) return;
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'c') {
      if (!hasSelection) return;
      e.preventDefault();
      void copySelectedCells(e.shiftKey);
    } else if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'a') {
      if (displayRows.length === 0 || orderedCols.length === 0) return;
      e.preventDefault();
      // O(1) 全选任意规模结果集！
      setSelection({
        rect: { r0: 0, c0: 0, r1: displayRows.length - 1, c1: orderedCols.length - 1 },
        extras: new Set(),
      });
    }
  };

  const openInspector = (displayIdx: number, colIdx: number) => {
    const col = activeRS.columns[colIdx];
    const dr = displayRows[displayIdx];
    if (!col || !dr) return;
    const isDeleted = dr.kind === 'existing' && deletedSet.has(dr.origIdx);
    setInspectedTarget({
      rowLabel: dr.kind === 'inserted' ? `新增第 ${dr.insertIdx + 1} 行` : `第 ${dr.origIdx + 1} 行`,
      colIndex: colIdx,
      column: col,
      value: getDisplayCellValue(displayIdx, colIdx),
      canEdit: activeRS.editMode && !isDeleted,
      driver: tab.driver,
      tableName: inferredSqlTable,
      onApplyValue: (nextVal) => writeDisplayCellValue(displayIdx, colIdx, nextVal),
      onOpenKNNSQL: tab.connId
        ? (sql) =>
            openNewQueryTab(
              {
                conn_id: tab.connId,
                name: tab.connName,
                driver: tab.driver,
                database: tab.database,
              } as Parameters<typeof openNewQueryTab>[0],
              tab.database,
              tab.schema,
              sql,
            )
        : undefined,
    });
  };

  const handleDoubleClickCell = (displayIdx: number, colIdx: number) => {
    const dr = displayRows[displayIdx];
    const col = activeRS.columns[colIdx];
    if (!dr || !col) return;
    const isDeleted = dr.kind === 'existing' && deletedSet.has(dr.origIdx);
    const val = getDisplayCellValue(displayIdx, colIdx);
    const isRichComplex =
      isWireBytes(val) ||
      Boolean(formatVectorCompact(val, col.native_type)) ||
      Boolean(formatSpatialCompact(val, col.native_type));
    if (activeRS.editMode && !isDeleted && !isRichComplex) {
      setEditingCell({ displayIdx, colIdx, draft: toEditableString(val) });
    } else {
      openInspector(displayIdx, colIdx);
    }
  };

  const commitInlineEdit = () => {
    if (!editingCell) return;
    const col = activeRS.columns[editingCell.colIdx];
    writeDisplayCellValue(
      editingCell.displayIdx,
      editingCell.colIdx,
      parseEditedInput(editingCell.draft, col),
    );
    setEditingCell(null);
  };

  const inferredSqlTable = useMemo(
    () =>
      inferTableNameFromSQL(
        activeRS.sql,
        activeRS.editPlan?.table || tab.tableName,
        activeRS.editPlan?.schema || tab.schema,
      ),
    [activeRS.sql, activeRS.editPlan?.table, activeRS.editPlan?.schema, tab.tableName, tab.schema],
  );

  const defaultConflictKeyHint = useMemo(() => {
    if (activeRS.editPlan?.primary_key && activeRS.editPlan.primary_key.length > 0) {
      return activeRS.editPlan.primary_key.join(', ');
    }
    const idCol = activeRS.columns.find((c) => c.name.toLowerCase() === 'id');
    if (idCol) return idCol.name;
    return activeRS.columns[0]?.name || 'id';
  }, [activeRS.editPlan?.primary_key, activeRS.columns]);

  const resolveSqlExportOptions = (modeOverride?: ExportSqlMode) => {
    const parsedKeys = exportSqlConflictKeys
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);
    const conflictKeys =
      parsedKeys.length > 0
        ? parsedKeys
        : activeRS.editPlan?.primary_key && activeRS.editPlan.primary_key.length > 0
          ? activeRS.editPlan.primary_key
          : undefined;
    return {
      tableName: exportSqlTable.trim() || inferredSqlTable,
      options: {
        dialect: exportSqlDialect,
        mode: modeOverride ?? exportSqlMode,
        conflictKeys,
      },
    };
  };

  useEffect(() => {
    setExportSqlDialect(normalizeExportSqlDialect(tab.driver));
  }, [tab.driver]);

  const handleExport = async (
    fmt: 'csv' | 'json' | 'sql' | 'tsv' | 'md',
    dest: 'download' | 'clipboard' | 'editor',
    forceSelection = false,
  ) => {
    setExportMenuOpen(false);
    const useSelection = forceSelection || (exportOnlySelected && hasSelection);
    let exportCols: ColumnMeta[];
    let exportRows: unknown[][];

    if (useSelection) {
      const mat = extractSelectedMatrix(dest === 'download' ? 5_000_000 : MAX_CLIPBOARD_CELLS);
      if (!mat) {
        toast.info('当前没有选中的网格区域');
        return;
      }
      if (mat.tooLarge) {
        toast.warning('选区过大', '请改用「下载」目标直接落盘文件');
        return;
      }
      exportCols = mat.cols;
      exportRows = mat.rows;
    } else {
      const cap = dest === 'editor' ? 15_000 : dest === 'clipboard' ? 50_000 : displayRows.length;
      if (dest === 'clipboard' && displayRows.length > cap) {
        toast.warning(`结果共 ${displayRows.length.toLocaleString()} 行，超出剪贴板建议上限`, '请点击「下载」导出完整文件');
        return;
      }
      const count = Math.min(displayRows.length, cap);
      exportCols = orderedCols.map((o) => o.col);
      exportRows = new Array(count);
      for (let dIdx = 0; dIdx < count; dIdx++) {
        exportRows[dIdx] = getDisplayRowVisibleValues(dIdx);
      }
      if (dest === 'editor' && displayRows.length > cap) {
        toast.warning(`结果共 ${displayRows.length.toLocaleString()} 行，为防编辑器卡顿仅发送前 ${cap.toLocaleString()} 行`, '完整数据请使用「下载」');
      }
    }

    const baseName = (tab.tableName || tab.title || 'query_result').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
    let content = '';
    let mime = 'text/plain;charset=utf-8';
    let fmtBadge = fmt.toUpperCase();
    if (fmt === 'csv') {
      content = exportRowsAsCSV(exportCols, exportRows);
      mime = 'text/csv;charset=utf-8';
    } else if (fmt === 'json') {
      content = exportRowsAsJSON(exportCols, exportRows, true);
      mime = 'application/json;charset=utf-8';
    } else if (fmt === 'tsv') {
      content = exportRowsAsTSV(exportCols, exportRows, true);
    } else if (fmt === 'md') {
      content = exportRowsAsMarkdown(exportCols, exportRows);
      mime = 'text/markdown;charset=utf-8';
      fmtBadge = 'Markdown';
    } else {
      const sqlCfg = resolveSqlExportOptions();
      content = exportRowsAsSQL(sqlCfg.tableName, exportCols, exportRows, sqlCfg.options);
      fmtBadge = `${sqlCfg.options.mode.toUpperCase()} · ${sqlCfg.options.dialect}`;
    }

    const scopeLabel = useSelection ? `选中 ${exportRows.length} 行` : `${exportRows.length} 行`;

    if (dest === 'download') {
      downloadTextFile(`${baseName}.${fmt}`, content, mime);
      toast.success(`已下载 ${scopeLabel} (${fmtBadge})`);
      return;
    }

    if (dest === 'editor') {
      openTextOutputTab(`${baseName}${useSelection ? '_选区' : ''}.${fmt}`, content, fmt);
      toast.success(`已将 ${scopeLabel} (${fmtBadge}) 发送到新编辑器页签`);
      return;
    }

    const ok = await safeCopyText(content);
    if (ok) {
      toast.success(`已复制 ${scopeLabel} (${fmtBadge}) 到剪贴板`);
    } else {
      openTextOutputTab(`${baseName}.${fmt}`, content, fmt);
      toast.warning(
        '浏览器限制自动写入剪贴板',
        `已自动将 ${scopeLabel} 打开在编辑器页签中，按 Ctrl+A / Ctrl+C 即可复制`,
      );
    }
  };

  if (activeRS.columns.length === 0) {
    return (
      <div className="h-full flex flex-col items-center justify-center text-xs text-[var(--text-muted)] gap-1.5 select-none">
        <Table2 className="w-6 h-6 opacity-40" />
        <span>{rt.running ? '正在执行查询并等待结果流...' : '暂无查询结果集，运行 SELECT 语句后将在此高速展示'}</span>
      </div>
    );
  }

  /** 渲染单个数据单元格（固定列与横向虚拟列共用，确保视觉与交互 100% 一致） */
  const renderDataCell = (
    displayIdx: number,
    isInserted: boolean,
    col: ColumnMeta,
    origColIdx: number,
    visColPos: number,
    style: React.CSSProperties,
    extraClass: string,
  ) => {
    const isSelected = isCellSelected(displayIdx, visColPos, origColIdx);
    const isDirty = !isInserted && isDisplayCellDirty(displayIdx, origColIdx);
    const isEditing =
      editingCell?.displayIdx === displayIdx && editingCell?.colIdx === origColIdx;
    const val = getDisplayCellValue(displayIdx, origColIdx);
    const isNull = val === null || val === undefined;
    const isBlob = isWireBytes(val);
    const isNum = isNumericNativeType(col.native_type);
    const vectorBadge = !isNull && !isEditing ? formatVectorCompact(val, col.native_type) : null;
    const spatialBadge = !isNull && !isEditing && !vectorBadge ? formatSpatialCompact(val, col.native_type) : null;

    return (
      <div
        key={origColIdx}
        style={style}
        onMouseDown={(e) => handleCellMouseDown(displayIdx, origColIdx, visColPos, e)}
        onMouseEnter={() => handleCellMouseEnter(displayIdx, visColPos)}
        onDoubleClick={() => handleDoubleClickCell(displayIdx, origColIdx)}
        onContextMenu={(e) => {
          e.preventDefault();
          setActiveDisplayRow(displayIdx);
          if (!isCellSelected(displayIdx, visColPos, origColIdx)) {
            setSelection({
              rect: { r0: displayIdx, c0: visColPos, r1: displayIdx, c1: visColPos },
              extras: new Set(),
            });
          }
          setCtxMenu({ x: e.clientX, y: e.clientY, displayIdx, colIdx: origColIdx, visColPos });
        }}
        className={`px-2 flex items-center border-r border-[var(--border-subtle)]/60 overflow-hidden whitespace-nowrap ${
          isNum ? 'justify-end' : 'justify-start'
        } ${isDirty ? 'bg-[var(--grid-dirty-bg)]' : ''} ${
          isSelected ? 'ring-1 ring-inset ring-[var(--accent-primary)] bg-[var(--bg-active)]/50' : ''
        } ${extraClass}`}
      >
        {isEditing ? (
          <input
            autoFocus
            type="text"
            value={editingCell.draft}
            onChange={(e) =>
              setEditingCell((prev) => (prev ? { ...prev, draft: e.target.value } : null))
            }
            onBlur={commitInlineEdit}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault();
                commitInlineEdit();
              } else if (e.key === 'Escape') {
                e.preventDefault();
                setEditingCell(null);
              }
            }}
            className="w-full h-5 px-1 bg-[var(--bg-input)] text-[var(--text-primary)] border border-[var(--accent-primary)] rounded-sm outline-none font-mono-code text-xs"
          />
        ) : isNull ? (
          <span className="px-1 py-0.2 rounded bg-[var(--null-badge-bg)] text-[var(--text-muted)] text-[10px] italic">
            NULL
          </span>
        ) : vectorBadge ? (
          <span
            className="truncate px-1.5 py-0.2 rounded bg-cyan-500/12 text-cyan-300 border border-cyan-500/25 text-[11px]"
            title="向量字段（双击打开右侧向量分析与 KNN 相似检索抽屉）"
          >
            {vectorBadge}
          </span>
        ) : spatialBadge ? (
          <span
            className="truncate px-1.5 py-0.2 rounded bg-emerald-500/12 text-emerald-300 border border-emerald-500/25 text-[11px]"
            title="GIS 空间字段（双击打开右侧离线 SVG 图形与 WKT/GeoJSON 抽屉）"
          >
            {spatialBadge}
          </span>
        ) : isBlob ? (
          <span className="px-1.5 py-0.2 rounded bg-[var(--blob-badge-bg)] text-[var(--blob-badge-text)] text-[10px]">
            {formatCellText(val)}
          </span>
        ) : (
          <span className="truncate">{formatCellText(val)}</span>
        )}
      </div>
    );
  };

  /** 渲染表头单元格（固定列与横向虚拟列共用，支持排序、单列快速过滤与双击边界自适应宽度） */
  const renderHeaderCell = (
    col: ColumnMeta,
    origColIdx: number,
    style: React.CSSProperties,
    extraClass: string,
  ) => {
    const isPK = pkSet.has(col.name.toLowerCase());
    const isSorted = sortState?.colIdx === origColIdx;
    const hasColFilter = Boolean((colFilters[origColIdx] ?? '').trim());
    const displayName = formatColumnDisplayName(col);
    return (
      <div
        key={`${col.name}-${origColIdx}`}
        style={style}
        onClick={() => handleToggleSort(origColIdx)}
        className={`group/hdr flex items-center gap-1 px-2 border-r border-[var(--border-subtle)] cursor-pointer hover:bg-[var(--bg-hover)] ${extraClass}`}
        title={`${displayName} (${col.native_type || 'unknown'}) — 点击排序 · 双击右侧边界自适应列宽`}
      >
        {isPK && <KeyRound className="w-3 h-3 text-[var(--accent-warning)] shrink-0" />}
        <span className="truncate flex-1">{displayName}</span>
        <span className="text-[10px] text-[var(--text-muted)] shrink-0 hidden sm:inline">
          {col.native_type}
        </span>
        {isSorted &&
          (sortState.dir === 'asc' ? (
            <ArrowUp className="w-3 h-3 text-[var(--accent-primary)] shrink-0" />
          ) : (
            <ArrowDown className="w-3 h-3 text-[var(--accent-primary)] shrink-0" />
          ))}
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            const rect = e.currentTarget.getBoundingClientRect();
            setColFilterMenu((prev) =>
              prev?.colIdx === origColIdx
                ? null
                : {
                    colIdx: origColIdx,
                    x: Math.min(rect.left, window.innerWidth - 260),
                    y: Math.min(rect.bottom + 4, window.innerHeight - 280),
                  },
            );
          }}
          className={`p-0.5 rounded shrink-0 cursor-pointer transition-opacity ${
            hasColFilter
              ? 'opacity-100 text-[var(--accent-primary)] bg-[var(--accent-primary)]/15'
              : 'opacity-0 group-hover/hdr:opacity-100 text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-elevated)]'
          }`}
          title={hasColFilter ? `当前列筛选: ${colFilters[origColIdx]}` : '按该列筛选'}
        >
          <Filter className="w-3 h-3" />
        </button>
        <div
          onMouseDown={(e) => handleStartColResize(e, origColIdx)}
          onDoubleClick={(e) => {
            e.stopPropagation();
            handleAutoFitColWidth(origColIdx);
          }}
          onClick={(e) => e.stopPropagation()}
          className="absolute right-0 top-0 bottom-0 w-1.5 cursor-col-resize hover:bg-[var(--accent-primary)]/60"
          title="拖拽调整列宽 · 双击自适应列宽"
        />
      </div>
    );
  };

  const virtualCols = colVirtualizer.getVirtualItems();

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)] relative">
      {/* 网格顶部工具条 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        <div className="flex items-center gap-1.5 flex-wrap">
          {/* 快速筛选（React 19 useDeferredValue 防大数据输入掉帧） */}
          <div className="relative w-44">
            {isFiltering ? (
              <Loader2 className="w-3.5 h-3.5 animate-spin absolute left-2 top-1/2 -translate-y-1/2 text-[var(--accent-primary)]" />
            ) : (
              <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
            )}
            <input
              type="text"
              value={filterText}
              onChange={(e) => setFilterText(e.target.value)}
              placeholder="快速筛选当前结果..."
              className="w-full pl-7 pr-6 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
            {filterText && (
              <button
                type="button"
                onClick={() => setFilterText('')}
                className="absolute right-1.5 top-1/2 -translate-y-1/2 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
              >
                <X className="w-3 h-3" />
              </button>
            )}
          </div>

          {/* 已激活的单列筛选标签胶囊 */}
          {Object.entries(colFilters)
            .filter(([, v]) => v.trim() !== '')
            .map(([k, v]) => {
              const ci = Number(k);
              const col = activeRS.columns[ci];
              if (!col) return null;
              return (
                <span
                  key={k}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-[var(--accent-primary)]/12 text-[var(--accent-primary)] border border-[var(--accent-primary)]/30 text-[11px] font-mono-code"
                >
                  <Filter className="w-2.5 h-2.5" />
                  {formatColumnDisplayName(col)} ≈ {v}
                  <button
                    type="button"
                    onClick={() =>
                      setColFilters((prev) => {
                        const next = { ...prev };
                        delete next[ci];
                        return next;
                      })
                    }
                    className="hover:text-[var(--accent-danger)] cursor-pointer"
                    title="移除该列筛选"
                  >
                    <X className="w-3 h-3" />
                  </button>
                </span>
              );
            })}

          {/* 网格 / 表单 / JSON 三视图切换 */}
          <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
            <button
              type="button"
              onClick={() => setViewMode('grid')}
              className={`inline-flex items-center gap-1 px-2 py-1 text-xs cursor-pointer ${
                viewMode === 'grid'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="双向虚拟化表格视图（支持鼠标拖拉圈选与 Ctrl+C 复制）"
            >
              <Table2 className="w-3.5 h-3.5" />
              网格
            </button>
            <button
              type="button"
              onClick={() => setViewMode('form')}
              className={`inline-flex items-center gap-1 px-2 py-1 text-xs cursor-pointer border-l border-[var(--border-subtle)] ${
                viewMode === 'form'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="单条记录表单视图 (Form View)"
            >
              <LayoutList className="w-3.5 h-3.5" />
              表单
            </button>
            <button
              type="button"
              onClick={() => setViewMode('json')}
              className={`inline-flex items-center gap-1 px-2 py-1 text-xs cursor-pointer border-l border-[var(--border-subtle)] ${
                viewMode === 'json'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="虚拟化 JSON 结构视图（十万行零卡顿秒开）"
            >
              <Braces className="w-3.5 h-3.5" />
              JSON
            </button>
          </div>

          {/* 列管理弹层 */}
          <div className="relative">
            <button
              type="button"
              onClick={() => {
                setColMenuOpen((v) => !v);
                setExportMenuOpen(false);
              }}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="管理列显示与左侧固定"
            >
              <Columns3 className="w-3.5 h-3.5" />
              列 ({orderedCols.length}/{activeRS.columns.length})
            </button>

            {colMenuOpen && (
              <div className="absolute left-0 top-full mt-1 z-30 w-64 max-h-72 overflow-y-auto rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-xl p-2 space-y-1">
                <div className="flex items-center justify-between pb-1.5 mb-1 border-b border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)]">
                  <span>列显隐与左固定</span>
                  <button
                    type="button"
                    onClick={() => {
                      setHiddenCols({});
                      setPinnedCols({});
                    }}
                    className="text-[var(--accent-primary)] hover:underline cursor-pointer"
                  >
                    重置
                  </button>
                </div>
                {activeRS.columns.map((c, idx) => (
                  <div
                    key={`${c.name}-${idx}`}
                    className="flex items-center justify-between gap-2 px-1.5 py-1 rounded hover:bg-[var(--bg-hover)] text-xs"
                  >
                    <label className="flex items-center gap-2 min-w-0 flex-1 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={!hiddenCols[idx]}
                        onChange={(e) =>
                          setHiddenCols((prev) => ({ ...prev, [idx]: !e.target.checked }))
                        }
                      />
                      <span className="truncate" title={formatColumnDisplayName(c)}>
                        {formatColumnDisplayName(c)}
                      </span>
                    </label>
                    <button
                      type="button"
                      onClick={() =>
                        setPinnedCols((prev) => ({ ...prev, [idx]: !prev[idx] }))
                      }
                      className={`p-0.5 rounded cursor-pointer ${
                        pinnedCols[idx]
                          ? 'text-[var(--accent-primary)] bg-[var(--accent-primary)]/15'
                          : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                      }`}
                      title="固定到左侧"
                    >
                      <Pin className="w-3 h-3" />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* 离线导出矩阵：格式 (CSV/JSON/SQL/TSV) × 去向 (复制 / 编辑器 / 下载) */}
          <div className="relative">
            <button
              type="button"
              onClick={() => {
                setExportMenuOpen((v) => !v);
                setColMenuOpen(false);
              }}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="导出结果：支持复制到剪贴板、发送到编辑器页签或下载文件"
            >
              <Download className="w-3.5 h-3.5" />
              导出
            </button>
            {exportMenuOpen && (
              <div className="absolute left-0 top-full mt-1 z-30 w-80 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl p-2.5 text-xs space-y-2">
                <div className="flex items-center justify-between pb-1.5 border-b border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)]">
                  <span>选择导出格式与目标</span>
                  {hasSelection && (
                    <label className="inline-flex items-center gap-1 cursor-pointer text-[var(--accent-primary)]">
                      <input
                        type="checkbox"
                        checked={exportOnlySelected}
                        onChange={(e) => setExportOnlySelected(e.target.checked)}
                      />
                      仅导出选区
                    </label>
                  )}
                </div>

                {(
                  [
                    { fmt: 'csv', label: 'CSV' },
                    { fmt: 'json', label: 'JSON' },
                    { fmt: 'tsv', label: 'TSV (Excel)' },
                    { fmt: 'md', label: 'Markdown (.md)' },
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
                        onClick={() => void handleExport(fmt, 'clipboard')}
                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                        title={`复制 ${label} 到剪贴板`}
                      >
                        <Copy className="w-3 h-3" />
                        复制
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleExport(fmt, 'editor')}
                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                        title={`将 ${label} 打开到新编辑器页签（剪贴板受限时可用）`}
                      >
                        <FileCode2 className="w-3 h-3 text-[var(--accent-primary)]" />
                        编辑器
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleExport(fmt, 'download')}
                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                        title={`下载 ${label} 文件到本地`}
                      >
                        <Download className="w-3 h-3" />
                        下载
                      </button>
                    </div>
                  </div>
                ))}

                {/* SQL 跨方言导出配置区（支持目标方言选择、INSERT / UPSERT 切换、表名与冲突键） */}
                <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2 space-y-2">
                  <div className="flex items-center justify-between gap-1.5">
                    <div className="inline-flex items-center gap-1.5">
                      <span className="font-medium text-[var(--text-primary)]">SQL</span>
                      <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden text-[10px]">
                        <button
                          type="button"
                          onClick={() => setExportSqlMode('insert')}
                          className={`px-1.5 py-0.5 cursor-pointer ${
                            exportSqlMode === 'insert'
                              ? 'bg-[var(--accent-primary)] text-white font-medium'
                              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          INSERT
                        </button>
                        <button
                          type="button"
                          onClick={() => setExportSqlMode('upsert')}
                          className={`px-1.5 py-0.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                            exportSqlMode === 'upsert'
                              ? 'bg-[var(--accent-primary)] text-white font-medium'
                              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                          title="按目标方言生成原生 UPSERT（ON CONFLICT / ON DUPLICATE KEY / MERGE INTO）"
                        >
                          UPSERT
                        </button>
                      </div>
                    </div>
                    <div className="inline-flex items-center gap-1">
                      <button
                        type="button"
                        onClick={() => void handleExport('sql', 'clipboard')}
                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                        title={`复制 ${exportSqlMode.toUpperCase()} SQL (${exportSqlDialect})`}
                      >
                        <Copy className="w-3 h-3" />
                        复制
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleExport('sql', 'editor')}
                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                        title="发送到新编辑器页签"
                      >
                        <FileCode2 className="w-3 h-3 text-[var(--accent-primary)]" />
                        编辑器
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleExport('sql', 'download')}
                        className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-active)] text-[11px] cursor-pointer"
                        title="下载 SQL 文件"
                      >
                        <Download className="w-3 h-3" />
                        下载
                      </button>
                    </div>
                  </div>

                  <div className="grid grid-cols-2 gap-1.5">
                    <label className="space-y-0.5">
                      <span className="text-[10px] text-[var(--text-muted)]">目标数据库方言</span>
                      <select
                        value={exportSqlDialect}
                        onChange={(e) => setExportSqlDialect(e.target.value as ExportSqlDialect)}
                        className="w-full px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                      >
                        {EXPORT_SQL_DIALECT_OPTIONS.map((opt) => (
                          <option key={opt.value} value={opt.value}>
                            {opt.label}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label className="space-y-0.5">
                      <span className="text-[10px] text-[var(--text-muted)]">目标表名 (支持 schema.table)</span>
                      <input
                        type="text"
                        value={exportSqlTable}
                        onChange={(e) => setExportSqlTable(e.target.value)}
                        placeholder={inferredSqlTable}
                        className="w-full px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                      />
                    </label>
                  </div>

                  {exportSqlMode === 'upsert' && (
                    <label className="block space-y-0.5">
                      <span className="text-[10px] text-[var(--text-muted)]">
                        UPSERT 冲突键列（逗号分隔，留空默认 {defaultConflictKeyHint}）
                      </span>
                      <input
                        type="text"
                        value={exportSqlConflictKeys}
                        onChange={(e) => setExportSqlConflictKeys(e.target.value)}
                        placeholder={defaultConflictKeyHint}
                        className="w-full px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                      />
                    </label>
                  )}
                </div>
              </div>
            )}
          </div>

          {/* 网格直编控制条 */}
          <GridEditBar
            tab={tab}
            resultSet={resultSet}
            selectedRowIndices={selectedExistingRowIndices}
            onRefreshAfterApply={onRefresh}
          />
        </div>

        {/* 分页控件（分页模式时展示） */}
        {tab.executionMode === 'page' && (
          <div className="inline-flex items-center gap-1 text-xs">
            <button
              type="button"
              disabled={rt.running || tab.page <= 1}
              onClick={() => onPageChange(tab.page - 1, tab.pageSize)}
              className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-35 cursor-pointer"
              title="上一页"
            >
              <ChevronLeft className="w-3.5 h-3.5" />
            </button>
            <span className="px-1.5 font-mono-code">第 {tab.page} 页</span>
            <button
              type="button"
              disabled={rt.running || !activeRS.hasMorePage}
              onClick={() => onPageChange(tab.page + 1, tab.pageSize)}
              className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-35 cursor-pointer"
              title="下一页"
            >
              <ChevronRight className="w-3.5 h-3.5" />
            </button>
            <select
              value={tab.pageSize}
              onChange={(e) => onPageChange(1, Number(e.target.value))}
              className="ml-1 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
            >
              {[100, 200, 500, 1000].map((n) => (
                <option key={n} value={n}>
                  {n} 行/页
                </option>
              ))}
            </select>
          </div>
        )}
      </div>

      {/* 主体：双向虚拟网格 / 虚拟化单条表单 / 虚拟化 JSON 视图 */}
      {viewMode === 'form' ? (
        <div className="flex-1 min-h-0">
          <RecordFormView
            columns={activeRS.columns}
            primaryKeys={activeRS.editPlan?.primary_key ?? []}
            totalCount={displayRows.length}
            currentIndex={activeDisplayRow}
            onChangeIndex={setActiveDisplayRow}
            getCellValue={getDisplayCellValue}
            isCellDirty={isDisplayCellDirty}
            editMode={activeRS.editMode}
            isCurrentRowDeleted={(() => {
              const dr = displayRows[activeDisplayRow];
              return dr?.kind === 'existing' ? deletedSet.has(dr.origIdx) : false;
            })()}
            onUpdateCell={writeDisplayCellValue}
          />
        </div>
      ) : viewMode === 'json' ? (
        <div className="flex-1 min-h-0">
          <ResultJsonView
            title={tab.tableName || tab.title || 'query_result'}
            columns={orderedCols.map((o) => o.col)}
            totalRows={displayRows.length}
            getRowValues={getDisplayRowVisibleValues}
          />
        </div>
      ) : (
        <div
          ref={scrollParentRef}
          tabIndex={0}
          onKeyDown={handleGridKeyDown}
          className="flex-1 min-h-0 overflow-auto relative select-none focus:outline-none"
        >
          <div style={{ width: totalTableWidth, minWidth: '100%' }}>
            {/* 固定表头（左侧行号 + 固定列 + 横向虚拟列） */}
            <div
              className="sticky top-0 z-20 flex border-b border-[var(--border-strong)] bg-[var(--grid-header-bg)] text-xs font-medium"
              style={{ height: 32 }}
            >
              <div
                style={{ width: ROW_NUM_WIDTH }}
                className="sticky left-0 z-30 shrink-0 flex items-center justify-center border-r border-[var(--border-subtle)] bg-[var(--grid-header-bg)] text-[11px] text-[var(--text-muted)]"
              >
                #
              </div>

              {pinnedColsList.map(({ col, index }) =>
                renderHeaderCell(
                  col,
                  index,
                  {
                    width: colWidths[index] ?? DEFAULT_COL_WIDTH,
                    left: pinnedOffsets[index],
                  },
                  'relative shrink-0 sticky z-20 bg-[var(--grid-header-bg)] shadow-[2px_0_4px_rgba(0,0,0,0.18)]',
                ),
              )}

              <div
                style={{ width: colVirtualizer.getTotalSize(), position: 'relative', height: '100%' }}
                className="shrink-0"
              >
                {virtualCols.map((vCol) => {
                  const item = scrollableColsList[vCol.index]!;
                  return renderHeaderCell(
                    item.col,
                    item.index,
                    {
                      position: 'absolute',
                      top: 0,
                      bottom: 0,
                      left: vCol.start,
                      width: vCol.size,
                    },
                    'bg-[var(--grid-header-bg)]',
                  );
                })}
              </div>
            </div>

            {/* 双向虚拟化数据行画布 */}
            <div style={{ height: rowVirtualizer.getTotalSize(), position: 'relative' }}>
              {rowVirtualizer.getVirtualItems().map((vRow) => {
                const displayIdx = vRow.index;
                const dr = displayRows[displayIdx]!;
                const isInserted = dr.kind === 'inserted';
                const isDeleted = dr.kind === 'existing' && deletedSet.has(dr.origIdx);
                const rowBg = isInserted
                  ? 'bg-[var(--grid-inserted-bg)]'
                  : isDeleted
                    ? 'bg-[var(--grid-deleted-bg)] line-through opacity-75'
                    : displayIdx % 2 === 1
                      ? 'bg-[var(--grid-row-alt)]'
                      : 'bg-[var(--bg-canvas)]';

                return (
                  <div
                    key={vRow.key}
                    style={{
                      position: 'absolute',
                      top: 0,
                      left: 0,
                      width: '100%',
                      height: vRow.size,
                      transform: `translateY(${vRow.start}px)`,
                    }}
                    className={`flex border-b border-[var(--border-subtle)]/60 text-xs font-mono-code ${rowBg}`}
                  >
                    {/* 行号列 */}
                    <div
                      style={{ width: ROW_NUM_WIDTH }}
                      onClick={() => handleSelectWholeRow(displayIdx)}
                      className={`sticky left-0 z-10 shrink-0 flex items-center justify-center border-r border-[var(--border-subtle)] text-[11px] cursor-pointer hover:bg-[var(--bg-hover)] ${
                        isInserted
                          ? 'bg-[var(--grid-inserted-bg)] text-[var(--accent-success)] font-bold'
                          : isDeleted
                            ? 'bg-[var(--grid-deleted-bg)] text-[var(--accent-danger)]'
                            : 'bg-[var(--bg-surface)] text-[var(--text-muted)]'
                      }`}
                      title="点击选中整行"
                    >
                      {isInserted ? '+' : dr.origIdx + 1}
                    </div>

                    {/* 左侧固定数据列 */}
                    {pinnedColsList.map(({ col, index }, pIdx) =>
                      renderDataCell(
                        displayIdx,
                        isInserted,
                        col,
                        index,
                        pIdx,
                        {
                          width: colWidths[index] ?? DEFAULT_COL_WIDTH,
                          left: pinnedOffsets[index],
                        },
                        'shrink-0 sticky z-10 bg-[var(--bg-surface)] shadow-[2px_0_4px_rgba(0,0,0,0.12)]',
                      ),
                    )}

                    {/* 横向虚拟化普通数据列 */}
                    <div
                      style={{ width: colVirtualizer.getTotalSize(), position: 'relative', height: '100%' }}
                      className="shrink-0"
                    >
                      {virtualCols.map((vCol) => {
                        const item = scrollableColsList[vCol.index]!;
                        const visColPos = pinnedColsList.length + vCol.index;
                        return renderDataCell(
                          displayIdx,
                          isInserted,
                          item.col,
                          item.index,
                          visColPos,
                          {
                            position: 'absolute',
                            top: 0,
                            bottom: 0,
                            left: vCol.start,
                            width: vCol.size,
                          },
                          '',
                        );
                      })}
                    </div>
                  </div>
                );
              })}
            </div>
          </div>
        </div>
      )}

      {/* 底部行数与选区实时统计状态栏 */}
      <div className="flex items-center justify-between gap-3 px-3 py-1 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[11px] text-[var(--text-secondary)] shrink-0">
        <div className="flex items-center gap-3 min-w-0">
          {rt.resultSets.length > 1 && (
            <span className="font-mono-code text-[var(--accent-primary)] shrink-0">
              结果 {activeRS.index}/{rt.resultSets.length}
            </span>
          )}
          <span className="shrink-0">
            共 <strong className="text-[var(--text-primary)]">{activeRS.rows.length.toLocaleString()}</strong> 行
            {deferredFilter && `（筛选后 ${(displayRows.length - activeRS.insertedRows.length).toLocaleString()} 行）`}
          </span>
          {activeRS.sql && (
            <span
              className="font-mono-code text-[var(--text-muted)] truncate max-w-[320px] hidden lg:inline"
              title={activeRS.sql}
            >
              {activeRS.sql.replace(/\s+/g, ' ')}
            </span>
          )}
          {activeRS.insertedRows.length > 0 && (
            <span className="text-[var(--accent-success)]">+{activeRS.insertedRows.length} 新增</span>
          )}
          {activeRS.deletedRowIndices.length > 0 && (
            <span className="text-[var(--accent-danger)]">-{activeRS.deletedRowIndices.length} 待删</span>
          )}
        </div>

        {selectionStats && (
          <div className="flex items-center gap-3 font-mono-code text-[11px]">
            <span className="text-[var(--text-muted)] font-sans hidden md:inline">
              Ctrl+C 复制 · Ctrl+Shift+C 含表头
            </span>
            <span>
              选中: {selectionStats.totalCells.toLocaleString()}
              {selectionStats.sampled ? ` (统计前${MAX_STATS_CELLS.toLocaleString()}格)` : ''}
            </span>
            <span>非空: {selectionStats.nonNull.toLocaleString()}</span>
            {selectionStats.numCount > 0 && (
              <>
                <span>和: {Number(selectionStats.sum.toFixed(6))}</span>
                <span>均: {Number(selectionStats.avg.toFixed(4))}</span>
                <span>小: {selectionStats.min}</span>
                <span>大: {selectionStats.max}</span>
              </>
            )}
          </div>
        )}
      </div>

      {/* 右键上下文菜单 */}
      {ctxMenu && (
        <div
          style={{ left: Math.min(ctxMenu.x, window.innerWidth - 220), top: Math.min(ctxMenu.y, window.innerHeight - 320) }}
          className="fixed z-50 w-52 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl py-1 text-xs"
          onClick={(e) => e.stopPropagation()}
        >
          <button
            type="button"
            onClick={() => {
              void copySelectedCells(false);
              setCtxMenu(null);
            }}
            className="w-full flex items-center justify-between gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <span className="inline-flex items-center gap-2">
              <Copy className="w-3.5 h-3.5" />
              {selectionCellCount > 1 ? `复制选区 (${selectionCellCount.toLocaleString()} 格)` : '复制单元格'}
            </span>
            <span className="text-[10px] text-[var(--text-muted)]">Ctrl+C</span>
          </button>
          <button
            type="button"
            onClick={() => {
              void copySelectedCells(true);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Copy className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            复制选区（含表头 TSV）
          </button>
          <button
            type="button"
            onClick={() => {
              void handleExport('json', 'clipboard', true);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Braces className="w-3.5 h-3.5" />
            复制选区为 JSON
          </button>
          <button
            type="button"
            onClick={() => {
              void handleExport('md', 'clipboard', true);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Table2 className="w-3.5 h-3.5 text-emerald-400" />
            复制选区为 Markdown 表格
          </button>
          <button
            type="button"
            onClick={() => {
              void copySelectedColumnAsInClause(ctxMenu.displayIdx, ctxMenu.colIdx);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Filter className="w-3.5 h-3.5 text-amber-400" />
            复制列值为 SQL IN (...)
          </button>
          <button
            type="button"
            onClick={() => {
              void handleExport('tsv', 'editor', true);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <FileCode2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            将选区发送到编辑器
          </button>
          <div className="my-1 border-t border-[var(--border-subtle)]" />
          <button
            type="button"
            onClick={() => {
              openInspector(ctxMenu.displayIdx, ctxMenu.colIdx);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Eye className="w-3.5 h-3.5" />
            查看完整详情 (JSON/向量/空间/Hex)
          </button>
          <button
            type="button"
            onClick={() => {
              const v = getDisplayCellValue(ctxMenu.displayIdx, ctxMenu.colIdx);
              setColFilters((prev) => ({ ...prev, [ctxMenu.colIdx]: formatCellText(v) }));
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Filter className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            按本列此值筛选
          </button>
          <div className="my-1 border-t border-[var(--border-subtle)]" />
          {(() => {
            const targetRows = getSelectedDisplayRowIndices(ctxMenu.displayIdx);
            const rowLabel = targetRows.length > 1 ? `选中 ${targetRows.length} 行` : '整行';
            return (
              <>
                <button
                  type="button"
                  onClick={async () => {
                    const sqlCfg = resolveSqlExportOptions('insert');
                    const sql = targetRows
                      .map((dIdx) => {
                        const rowArr = activeRS.columns.map((_, i) => getDisplayCellValue(dIdx, i));
                        return buildRowSQL(sqlCfg.tableName, activeRS.columns, rowArr, sqlCfg.options);
                      })
                      .join('\n');
                    const ok = await safeCopyText(sql);
                    if (ok) toast.success(`已复制${rowLabel}为 INSERT SQL (${sqlCfg.options.dialect})`);
                    else {
                      openTextOutputTab(`${sqlCfg.tableName || 'rows'}.sql`, sql, 'sql');
                      toast.warning('剪贴板受限，已发送到编辑器页签');
                    }
                    setCtxMenu(null);
                  }}
                  className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <FileText className="w-3.5 h-3.5" />
                  复制{rowLabel}为 INSERT ({exportSqlDialect})
                </button>
                <button
                  type="button"
                  onClick={async () => {
                    const sqlCfg = resolveSqlExportOptions('upsert');
                    const sql = targetRows
                      .map((dIdx) => {
                        const rowArr = activeRS.columns.map((_, i) => getDisplayCellValue(dIdx, i));
                        return buildRowSQL(sqlCfg.tableName, activeRS.columns, rowArr, sqlCfg.options);
                      })
                      .join('\n');
                    const ok = await safeCopyText(sql);
                    if (ok) toast.success(`已复制${rowLabel}为 UPSERT SQL (${sqlCfg.options.dialect})`);
                    else {
                      openTextOutputTab(`${sqlCfg.tableName || 'rows'}_upsert.sql`, sql, 'sql');
                      toast.warning('剪贴板受限，已发送到编辑器页签');
                    }
                    setCtxMenu(null);
                  }}
                  className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <FileText className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                  复制{rowLabel}为 UPSERT ({exportSqlDialect})
                </button>
              </>
            );
          })()}
          {activeRS.editMode && (
            <>
              <div className="my-1 border-t border-[var(--border-subtle)]" />
              <button
                type="button"
                onClick={() => {
                  writeDisplayCellValue(ctxMenu.displayIdx, ctxMenu.colIdx, null);
                  setCtxMenu(null);
                }}
                className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] text-[var(--accent-warning)] cursor-pointer"
              >
                将该单元格置为 NULL
              </button>
            </>
          )}
        </div>
      )}

      {/* 单列快速筛选浮层（含输入框与前 25 个去重样本值一键点击筛选） */}
      {colFilterMenu && activeRS.columns[colFilterMenu.colIdx] && (() => {
        const ci = colFilterMenu.colIdx;
        const col = activeRS.columns[ci]!;
        const curVal = colFilters[ci] ?? '';
        const distinctSamples: string[] = [];
        const seen = new Set<string>();
        const scanCap = Math.min(activeRS.rows.length, 500);
        for (let r = 0; r < scanCap && distinctSamples.length < 25; r++) {
          const v = getExistingCellValue(r, ci);
          const txt = formatCellText(v);
          if (!seen.has(txt)) {
            seen.add(txt);
            distinctSamples.push(txt);
          }
        }
        return (
          <div
            style={{ left: colFilterMenu.x, top: colFilterMenu.y }}
            onClick={(e) => e.stopPropagation()}
            className="fixed z-50 w-60 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl p-2 text-xs space-y-2"
          >
            <div className="flex items-center justify-between gap-1">
              <span className="font-semibold text-[var(--text-primary)] truncate">
                筛选列：{formatColumnDisplayName(col)}
              </span>
              <button
                type="button"
                onClick={() => setColFilterMenu(null)}
                className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] cursor-pointer"
              >
                <X className="w-3.5 h-3.5" />
              </button>
            </div>
            <input
              autoFocus
              type="text"
              value={curVal}
              onChange={(e) => setColFilters((prev) => ({ ...prev, [ci]: e.target.value }))}
              onKeyDown={(e) => {
                if (e.key === 'Enter' || e.key === 'Escape') setColFilterMenu(null);
              }}
              placeholder="输入本列包含文本..."
              className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
            {distinctSamples.length > 0 && (
              <div className="max-h-40 overflow-auto space-y-0.5 border-t border-[var(--border-subtle)] pt-1.5">
                <div className="text-[10px] text-[var(--text-muted)] px-1">快速点选样本值：</div>
                {distinctSamples.map((sv) => (
                  <button
                    key={sv}
                    type="button"
                    onClick={() => {
                      setColFilters((prev) => ({ ...prev, [ci]: sv }));
                      setColFilterMenu(null);
                    }}
                    className={`w-full text-left px-1.5 py-0.5 rounded truncate font-mono-code text-[11px] cursor-pointer ${
                      curVal === sv
                        ? 'bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] font-medium'
                        : 'hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
                    }`}
                  >
                    {sv}
                  </button>
                ))}
              </div>
            )}
            <div className="flex items-center justify-between pt-1 border-t border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={() => {
                  setColFilters((prev) => {
                    const next = { ...prev };
                    delete next[ci];
                    return next;
                  });
                  setColFilterMenu(null);
                }}
                className="text-[11px] text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
              >
                清除此列筛选
              </button>
              <button
                type="button"
                onClick={() => setColFilterMenu(null)}
                className="px-2 py-0.5 rounded bg-[var(--accent-primary)] text-white text-[11px] cursor-pointer"
              >
                确定
              </button>
            </div>
          </div>
        );
      })()}

      {/* 单元格详情抽屉 */}
      <CellInspectorDrawer target={inspectedTarget} onClose={() => setInspectedTarget(null)} />
    </div>
  );
}
