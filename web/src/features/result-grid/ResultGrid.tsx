import { useEffect, useMemo, useRef, useState } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import {
  ArrowDown,
  ArrowUp,
  ChevronLeft,
  ChevronRight,
  Columns3,
  Copy,
  Download,
  Eye,
  FileText,
  Filter,
  KeyRound,
  LayoutList,
  Pin,
  Search,
  Table2,
  X,
} from 'lucide-react';
import { isWireBytes, type ColumnMeta } from '@/shared/api/types';
import { toast } from '@/shared/ui/Toast';
import type { WorkbenchTab } from '@/entities/workbench/store';
import { tabRuntime, useTabRuntime } from '@/entities/query/tabRuntimeStore';
import {
  buildRowInsertSQL,
  downloadTextFile,
  exportRowsAsCSV,
  exportRowsAsJSON,
  exportRowsAsSQL,
  formatCellText,
  isNumericNativeType,
  parseEditedInput,
  toEditableString,
} from './cellFormat';
import { CellInspectorDrawer, type InspectedCellTarget } from './CellInspectorDrawer';
import { GridEditBar } from './GridEditBar';
import { RecordFormView } from './RecordFormView';

interface ResultGridProps {
  tab: WorkbenchTab;
  onRefresh: () => void;
  onPageChange: (nextPage: number, nextPageSize: number) => void;
}

type DisplayRow =
  | { kind: 'inserted'; insertIdx: number }
  | { kind: 'existing'; origIdx: number };

interface ContextMenuState {
  x: number;
  y: number;
  displayIdx: number;
  colIdx: number;
}

const ROW_NUM_WIDTH = 52;
const DEFAULT_COL_WIDTH = 150;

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
 * 基于 @tanstack/react-virtual 的高性能结果网格：
 * - 零行对象转换，直接消费紧凑二维数组 unknown[][]，十万行 60fps
 * - 排序 / 快速筛选 / 列显隐与左固定 / 拖拽列宽 / Form View 切换
 * - 单元格双击直编 / 详情抽屉(Text/JSON/Hex) / 选中统计(计数/非空/和/均/小/大) / 离线导出
 */
export function ResultGrid({ tab, onRefresh, onPageChange }: ResultGridProps) {
  const rt = useTabRuntime(tab.id);
  const scrollParentRef = useRef<HTMLDivElement | null>(null);

  const [viewMode, setViewMode] = useState<'grid' | 'form'>('grid');
  const [filterText, setFilterText] = useState('');
  const [sortState, setSortState] = useState<{ colIdx: number; dir: 'asc' | 'desc' } | null>(null);
  const [hiddenCols, setHiddenCols] = useState<Record<number, boolean>>({});
  const [pinnedCols, setPinnedCols] = useState<Record<number, boolean>>({});
  const [colWidths, setColWidths] = useState<Record<number, number>>({});
  const [colMenuOpen, setColMenuOpen] = useState(false);
  const [exportMenuOpen, setExportMenuOpen] = useState(false);

  // 选中单元格集合：`${displayIdx}:${colIdx}`
  const [selectedCells, setSelectedCells] = useState<Set<string>>(new Set());
  const [activeDisplayRow, setActiveDisplayRow] = useState(0);
  const [editingCell, setEditingCell] = useState<{ displayIdx: number; colIdx: number; draft: string } | null>(null);
  const [inspectedTarget, setInspectedTarget] = useState<InspectedCellTarget | null>(null);
  const [ctxMenu, setCtxMenu] = useState<ContextMenuState | null>(null);

  // 结果列变化时重置列视图状态
  const colSignature = useMemo(
    () => rt.columns.map((c) => `${c.name}:${c.native_type}`).join('|'),
    [rt.columns],
  );
  useEffect(() => {
    setSortState(null);
    setHiddenCols({});
    setPinnedCols({});
    setColWidths({});
    setSelectedCells(new Set());
    setEditingCell(null);
    setActiveDisplayRow(0);
  }, [colSignature]);

  // 关闭右键菜单
  useEffect(() => {
    if (!ctxMenu) return;
    const onDown = () => setCtxMenu(null);
    window.addEventListener('click', onDown);
    return () => window.removeEventListener('click', onDown);
  }, [ctxMenu]);

  const pkSet = useMemo(
    () => new Set((rt.editPlan?.primary_key ?? []).map((k) => k.toLowerCase())),
    [rt.editPlan?.primary_key],
  );
  const deletedSet = useMemo(() => new Set(rt.deletedRowIndices), [rt.deletedRowIndices]);

  // 可见列排序（固定列优先靠左）
  const orderedCols = useMemo(() => {
    const pinned: { col: ColumnMeta; index: number }[] = [];
    const normal: { col: ColumnMeta; index: number }[] = [];
    rt.columns.forEach((col, index) => {
      if (hiddenCols[index]) return;
      if (pinnedCols[index]) pinned.push({ col, index });
      else normal.push({ col, index });
    });
    return [...pinned, ...normal];
  }, [rt.columns, hiddenCols, pinnedCols]);

  // 计算左固定列偏移量
  const pinnedOffsets = useMemo(() => {
    const offsets: Record<number, number> = {};
    let left = ROW_NUM_WIDTH;
    for (const item of orderedCols) {
      if (pinnedCols[item.index]) {
        offsets[item.index] = left;
        left += colWidths[item.index] ?? DEFAULT_COL_WIDTH;
      }
    }
    return offsets;
  }, [orderedCols, pinnedCols, colWidths]);

  const totalTableWidth = useMemo(() => {
    let w = ROW_NUM_WIDTH;
    for (const item of orderedCols) {
      w += colWidths[item.index] ?? DEFAULT_COL_WIDTH;
    }
    return w;
  }, [orderedCols, colWidths]);

  // 获取已有行单元格最新值（含脏编辑覆盖）
  const getExistingCellValue = (origIdx: number, colIdx: number): unknown => {
    const key = `${origIdx}:${colIdx}`;
    if (key in rt.dirtyCells) return rt.dirtyCells[key];
    return rt.rows[origIdx]?.[colIdx] ?? null;
  };

  // 构建经筛选 + 排序后的展示行列表（新增行始终置顶便于直编）
  const displayRows = useMemo<DisplayRow[]>(() => {
    const list: DisplayRow[] = [];
    for (let i = 0; i < rt.insertedRows.length; i++) {
      list.push({ kind: 'inserted', insertIdx: i });
    }

    const q = filterText.trim().toLowerCase();
    const matchedIndices: number[] = [];
    for (let r = 0; r < rt.rows.length; r++) {
      if (!q) {
        matchedIndices.push(r);
        continue;
      }
      const row = rt.rows[r]!;
      let hit = false;
      for (let c = 0; c < rt.columns.length; c++) {
        const key = `${r}:${c}`;
        const v = key in rt.dirtyCells ? rt.dirtyCells[key] : row[c];
        if (formatCellText(v).toLowerCase().includes(q)) {
          hit = true;
          break;
        }
      }
      if (hit) matchedIndices.push(r);
    }

    if (sortState) {
      const { colIdx, dir } = sortState;
      const factor = dir === 'asc' ? 1 : -1;
      matchedIndices.sort((a, b) => {
        const ka = `${a}:${colIdx}`;
        const kb = `${b}:${colIdx}`;
        const va = ka in rt.dirtyCells ? rt.dirtyCells[ka] : rt.rows[a]?.[colIdx];
        const vb = kb in rt.dirtyCells ? rt.dirtyCells[kb] : rt.rows[b]?.[colIdx];
        return compareValues(va, vb) * factor;
      });
    }

    for (const origIdx of matchedIndices) {
      list.push({ kind: 'existing', origIdx });
    }
    return list;
  }, [rt.insertedRows.length, rt.rows, rt.columns.length, rt.dirtyCells, filterText, sortState]);

  const rowVirtualizer = useVirtualizer({
    count: displayRows.length,
    getScrollElement: () => scrollParentRef.current,
    estimateSize: () => 28,
    overscan: 14,
  });

  const getDisplayCellValue = (displayIdx: number, colIdx: number): unknown => {
    const dr = displayRows[displayIdx];
    if (!dr) return null;
    if (dr.kind === 'inserted') return rt.insertedRows[dr.insertIdx]?.[colIdx] ?? null;
    return getExistingCellValue(dr.origIdx, colIdx);
  };

  const isDisplayCellDirty = (displayIdx: number, colIdx: number): boolean => {
    const dr = displayRows[displayIdx];
    if (!dr) return false;
    if (dr.kind === 'inserted') return true;
    return `${dr.origIdx}:${colIdx}` in rt.dirtyCells;
  };

  const writeDisplayCellValue = (displayIdx: number, colIdx: number, nextVal: unknown) => {
    const dr = displayRows[displayIdx];
    if (!dr) return;
    if (dr.kind === 'inserted') {
      tabRuntime.update(tab.id, (prev) => {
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
    const origVal = rt.rows[dr.origIdx]?.[colIdx] ?? null;
    const key = `${dr.origIdx}:${colIdx}`;
    tabRuntime.update(tab.id, (prev) => {
      const nextDirty = { ...prev.dirtyCells };
      if (Object.is(origVal, nextVal)) {
        delete nextDirty[key];
      } else {
        nextDirty[key] = nextVal;
      }
      return { ...prev, dirtyCells: nextDirty };
    });
  };

  // 计算选中原行索引（供删行按钮使用）
  const selectedExistingRowIndices = useMemo(() => {
    const set = new Set<number>();
    selectedCells.forEach((key) => {
      const dIdx = Number(key.split(':')[0]);
      const dr = displayRows[dIdx];
      if (dr?.kind === 'existing') set.add(dr.origIdx);
    });
    return Array.from(set);
  }, [selectedCells, displayRows]);

  // 底部选中单元格实时聚合统计（计数 / 非空 / 求和 / 均值 / 最小 / 最大）
  const selectionStats = useMemo(() => {
    if (selectedCells.size === 0) return null;
    let count = 0;
    let nonNull = 0;
    let numCount = 0;
    let sum = 0;
    let min = Infinity;
    let max = -Infinity;

    selectedCells.forEach((key) => {
      const [dStr, cStr] = key.split(':');
      const val = getDisplayCellValue(Number(dStr), Number(cStr));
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
    });

    return {
      count,
      nonNull,
      numCount,
      sum,
      avg: numCount > 0 ? sum / numCount : 0,
      min: numCount > 0 ? min : 0,
      max: numCount > 0 ? max : 0,
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedCells, displayRows, rt.dirtyCells, rt.insertedRows]);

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

  const handleSelectCell = (displayIdx: number, colIdx: number, e: React.MouseEvent) => {
    setActiveDisplayRow(displayIdx);
    const key = `${displayIdx}:${colIdx}`;
    if (e.ctrlKey || e.metaKey) {
      setSelectedCells((prev) => {
        const next = new Set(prev);
        if (next.has(key)) next.delete(key);
        else next.add(key);
        return next;
      });
    } else if (e.shiftKey && selectedCells.size > 0) {
      const firstKey = Array.from(selectedCells)[0]!;
      const [r0, c0] = firstKey.split(':').map(Number);
      const rMin = Math.min(r0!, displayIdx);
      const rMax = Math.max(r0!, displayIdx);
      const cMin = Math.min(c0!, colIdx);
      const cMax = Math.max(c0!, colIdx);
      const next = new Set<string>();
      // 保护大区间选区不超过 5000 格，防浏览器卡顿
      const cappedRMax = Math.min(rMax, rMin + 500);
      for (let r = rMin; r <= cappedRMax; r++) {
        for (let c = cMin; c <= cMax; c++) {
          if (!hiddenCols[c]) next.add(`${r}:${c}`);
        }
      }
      setSelectedCells(next);
    } else {
      setSelectedCells(new Set([key]));
    }
  };

  const handleSelectWholeRow = (displayIdx: number) => {
    setActiveDisplayRow(displayIdx);
    const next = new Set<string>();
    for (const item of orderedCols) {
      next.add(`${displayIdx}:${item.index}`);
    }
    setSelectedCells(next);
  };

  const openInspector = (displayIdx: number, colIdx: number) => {
    const col = rt.columns[colIdx];
    const dr = displayRows[displayIdx];
    if (!col || !dr) return;
    const isDeleted = dr.kind === 'existing' && deletedSet.has(dr.origIdx);
    setInspectedTarget({
      rowLabel: dr.kind === 'inserted' ? `新增第 ${dr.insertIdx + 1} 行` : `第 ${dr.origIdx + 1} 行`,
      colIndex: colIdx,
      column: col,
      value: getDisplayCellValue(displayIdx, colIdx),
      canEdit: rt.editMode && !isDeleted,
      onApplyValue: (nextVal) => writeDisplayCellValue(displayIdx, colIdx, nextVal),
    });
  };

  const handleDoubleClickCell = (displayIdx: number, colIdx: number) => {
    const dr = displayRows[displayIdx];
    if (!dr) return;
    const isDeleted = dr.kind === 'existing' && deletedSet.has(dr.origIdx);
    const val = getDisplayCellValue(displayIdx, colIdx);
    if (rt.editMode && !isDeleted && !isWireBytes(val)) {
      setEditingCell({ displayIdx, colIdx, draft: toEditableString(val) });
    } else {
      openInspector(displayIdx, colIdx);
    }
  };

  const commitInlineEdit = () => {
    if (!editingCell) return;
    const col = rt.columns[editingCell.colIdx];
    writeDisplayCellValue(
      editingCell.displayIdx,
      editingCell.colIdx,
      parseEditedInput(editingCell.draft, col),
    );
    setEditingCell(null);
  };

  const handleExport = (fmt: 'csv' | 'json' | 'sql') => {
    setExportMenuOpen(false);
    const exportCols = orderedCols.map((o) => o.col);
    const exportRows = displayRows.map((_, dIdx) =>
      orderedCols.map((o) => getDisplayCellValue(dIdx, o.index)),
    );
    const baseName = (tab.tableName || tab.title || 'query_result').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
    if (fmt === 'csv') {
      downloadTextFile(`${baseName}.csv`, exportRowsAsCSV(exportCols, exportRows), 'text/csv;charset=utf-8');
    } else if (fmt === 'json') {
      downloadTextFile(`${baseName}.json`, exportRowsAsJSON(exportCols, exportRows), 'application/json;charset=utf-8');
    } else {
      downloadTextFile(`${baseName}.sql`, exportRowsAsSQL(tab.tableName || 'target_table', exportCols, exportRows));
    }
    toast.success(`已导出 ${exportRows.length} 行 (${fmt.toUpperCase()})`);
  };

  if (rt.columns.length === 0) {
    return (
      <div className="h-full flex flex-col items-center justify-center text-xs text-[var(--text-muted)] gap-1.5 select-none">
        <Table2 className="w-6 h-6 opacity-40" />
        <span>{rt.running ? '正在执行查询并等待结果流...' : '暂无查询结果集，运行 SELECT 语句后将在此高速展示'}</span>
      </div>
    );
  }

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)] relative">
      {/* 网格顶部工具条 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        <div className="flex items-center gap-1.5 flex-wrap">
          {/* 快速筛选 */}
          <div className="relative w-44">
            <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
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

          {/* 网格 / 表单视图切换 */}
          <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
            <button
              type="button"
              onClick={() => setViewMode('grid')}
              className={`inline-flex items-center gap-1 px-2 py-1 text-xs cursor-pointer ${
                viewMode === 'grid'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="电子表格视图"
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
              列 ({orderedCols.length}/{rt.columns.length})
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
                {rt.columns.map((c, idx) => (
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
                      <span className="truncate" title={c.name}>{c.name}</span>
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

          {/* 快捷离线导出 */}
          <div className="relative">
            <button
              type="button"
              onClick={() => {
                setExportMenuOpen((v) => !v);
                setColMenuOpen(false);
              }}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="将当前筛选结果导出为本地文件"
            >
              <Download className="w-3.5 h-3.5" />
              导出
            </button>
            {exportMenuOpen && (
              <div className="absolute left-0 top-full mt-1 z-30 w-36 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-xl py-1 text-xs">
                <button
                  type="button"
                  onClick={() => handleExport('csv')}
                  className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  导出为 CSV
                </button>
                <button
                  type="button"
                  onClick={() => handleExport('json')}
                  className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  导出为 JSON
                </button>
                <button
                  type="button"
                  onClick={() => handleExport('sql')}
                  className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  导出为 SQL INSERT
                </button>
              </div>
            )}
          </div>

          {/* 网格直编控制条 */}
          <GridEditBar
            tab={tab}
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
              disabled={rt.running || !rt.hasMorePage}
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

      {/* 主体：虚拟网格 或 单条记录表单视图 */}
      {viewMode === 'form' ? (
        <div className="flex-1 min-h-0">
          <RecordFormView
            columns={rt.columns}
            primaryKeys={rt.editPlan?.primary_key ?? []}
            totalCount={displayRows.length}
            currentIndex={activeDisplayRow}
            onChangeIndex={setActiveDisplayRow}
            getCellValue={getDisplayCellValue}
            isCellDirty={isDisplayCellDirty}
            editMode={rt.editMode}
            isCurrentRowDeleted={(() => {
              const dr = displayRows[activeDisplayRow];
              return dr?.kind === 'existing' ? deletedSet.has(dr.origIdx) : false;
            })()}
            onUpdateCell={writeDisplayCellValue}
          />
        </div>
      ) : (
        <div ref={scrollParentRef} className="flex-1 min-h-0 overflow-auto relative select-none">
          <div style={{ width: totalTableWidth, minWidth: '100%' }}>
            {/* 固定表头 */}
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

              {orderedCols.map(({ col, index }) => {
                const w = colWidths[index] ?? DEFAULT_COL_WIDTH;
                const isPinned = !!pinnedCols[index];
                const isPK = pkSet.has(col.name.toLowerCase());
                const isSorted = sortState?.colIdx === index;

                return (
                  <div
                    key={`${col.name}-${index}`}
                    style={{
                      width: w,
                      left: isPinned ? pinnedOffsets[index] : undefined,
                    }}
                    onClick={() => handleToggleSort(index)}
                    className={`relative shrink-0 flex items-center gap-1 px-2 border-r border-[var(--border-subtle)] cursor-pointer hover:bg-[var(--bg-hover)] ${
                      isPinned ? 'sticky z-20 bg-[var(--grid-header-bg)] shadow-[2px_0_4px_rgba(0,0,0,0.18)]' : ''
                    }`}
                    title={`${col.name} (${col.native_type || 'unknown'}) — 点击排序`}
                  >
                    {isPK && <KeyRound className="w-3 h-3 text-[var(--accent-warning)] shrink-0" />}
                    <span className="truncate flex-1">{col.name}</span>
                    <span className="text-[10px] text-[var(--text-muted)] shrink-0 hidden sm:inline">
                      {col.native_type}
                    </span>
                    {isSorted &&
                      (sortState.dir === 'asc' ? (
                        <ArrowUp className="w-3 h-3 text-[var(--accent-primary)] shrink-0" />
                      ) : (
                        <ArrowDown className="w-3 h-3 text-[var(--accent-primary)] shrink-0" />
                      ))}
                    {/* 列宽拖拽手柄 */}
                    <div
                      onMouseDown={(e) => handleStartColResize(e, index)}
                      onClick={(e) => e.stopPropagation()}
                      className="absolute right-0 top-0 bottom-0 w-1.5 cursor-col-resize hover:bg-[var(--accent-primary)]/60"
                    />
                  </div>
                );
              })}
            </div>

            {/* 虚拟化数据行画布 */}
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

                    {/* 数据列 */}
                    {orderedCols.map(({ col, index }) => {
                      const w = colWidths[index] ?? DEFAULT_COL_WIDTH;
                      const isPinned = !!pinnedCols[index];
                      const cellKey = `${displayIdx}:${index}`;
                      const isSelected = selectedCells.has(cellKey);
                      const isDirty = !isInserted && isDisplayCellDirty(displayIdx, index);
                      const isEditing =
                        editingCell?.displayIdx === displayIdx && editingCell?.colIdx === index;
                      const val = getDisplayCellValue(displayIdx, index);
                      const isNull = val === null || val === undefined;
                      const isBlob = isWireBytes(val);
                      const isNum = isNumericNativeType(col.native_type);

                      return (
                        <div
                          key={index}
                          style={{
                            width: w,
                            left: isPinned ? pinnedOffsets[index] : undefined,
                          }}
                          onClick={(e) => handleSelectCell(displayIdx, index, e)}
                          onDoubleClick={() => handleDoubleClickCell(displayIdx, index)}
                          onContextMenu={(e) => {
                            e.preventDefault();
                            setActiveDisplayRow(displayIdx);
                            if (!selectedCells.has(cellKey)) {
                              setSelectedCells(new Set([cellKey]));
                            }
                            setCtxMenu({ x: e.clientX, y: e.clientY, displayIdx, colIdx: index });
                          }}
                          className={`shrink-0 px-2 flex items-center border-r border-[var(--border-subtle)]/60 overflow-hidden whitespace-nowrap ${
                            isNum ? 'justify-end' : 'justify-start'
                          } ${isDirty ? 'bg-[var(--grid-dirty-bg)]' : ''} ${
                            isSelected ? 'ring-1 ring-inset ring-[var(--accent-primary)] bg-[var(--bg-active)]/50' : ''
                          } ${isPinned ? 'sticky z-10 bg-[var(--bg-surface)] shadow-[2px_0_4px_rgba(0,0,0,0.12)]' : ''}`}
                        >
                          {isEditing ? (
                            <input
                              autoFocus
                              type="text"
                              value={editingCell.draft}
                              onChange={(e) =>
                                setEditingCell((prev) =>
                                  prev ? { ...prev, draft: e.target.value } : null,
                                )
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
                          ) : isBlob ? (
                            <span className="px-1.5 py-0.2 rounded bg-[var(--blob-badge-bg)] text-[var(--blob-badge-text)] text-[10px]">
                              {formatCellText(val)}
                            </span>
                          ) : (
                            <span className="truncate">{formatCellText(val)}</span>
                          )}
                        </div>
                      );
                    })}
                  </div>
                );
              })}
            </div>
          </div>
        </div>
      )}

      {/* 底部行数与选区实时统计状态栏 */}
      <div className="flex items-center justify-between gap-3 px-3 py-1 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[11px] text-[var(--text-secondary)] shrink-0">
        <div className="flex items-center gap-3">
          <span>
            共 <strong className="text-[var(--text-primary)]">{rt.rows.length}</strong> 行
            {filterText && `（筛选后 ${displayRows.length - rt.insertedRows.length} 行）`}
          </span>
          {rt.insertedRows.length > 0 && (
            <span className="text-[var(--accent-success)]">+{rt.insertedRows.length} 新增</span>
          )}
          {rt.deletedRowIndices.length > 0 && (
            <span className="text-[var(--accent-danger)]">-{rt.deletedRowIndices.length} 待删</span>
          )}
        </div>

        {selectionStats && (
          <div className="flex items-center gap-3 font-mono-code text-[11px]">
            <span>计数: {selectionStats.count}</span>
            <span>非空: {selectionStats.nonNull}</span>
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
          style={{ left: Math.min(ctxMenu.x, window.innerWidth - 200), top: Math.min(ctxMenu.y, window.innerHeight - 240) }}
          className="fixed z-50 w-48 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl py-1 text-xs"
          onClick={(e) => e.stopPropagation()}
        >
          <button
            type="button"
            onClick={async () => {
              const v = getDisplayCellValue(ctxMenu.displayIdx, ctxMenu.colIdx);
              await navigator.clipboard.writeText(formatCellText(v));
              toast.success('已复制单元格值');
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Copy className="w-3.5 h-3.5" />
            复制单元格
          </button>
          <button
            type="button"
            onClick={() => {
              openInspector(ctxMenu.displayIdx, ctxMenu.colIdx);
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Eye className="w-3.5 h-3.5" />
            查看完整详情 (JSON/Hex)
          </button>
          <button
            type="button"
            onClick={() => {
              const v = getDisplayCellValue(ctxMenu.displayIdx, ctxMenu.colIdx);
              setFilterText(formatCellText(v));
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Filter className="w-3.5 h-3.5" />
            按此值快速筛选
          </button>
          <div className="my-1 border-t border-[var(--border-subtle)]" />
          <button
            type="button"
            onClick={async () => {
              const rowArr = rt.columns.map((_, i) => getDisplayCellValue(ctxMenu.displayIdx, i));
              const sql = buildRowInsertSQL(tab.tableName || 'target_table', rt.columns, rowArr);
              await navigator.clipboard.writeText(sql);
              toast.success('已复制整行为 SQL INSERT');
              setCtxMenu(null);
            }}
            className="w-full flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <FileText className="w-3.5 h-3.5" />
            复制整行为 INSERT SQL
          </button>
          {rt.editMode && (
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

      {/* 单元格详情抽屉 */}
      <CellInspectorDrawer target={inspectedTarget} onClose={() => setInspectedTarget(null)} />
    </div>
  );
}
