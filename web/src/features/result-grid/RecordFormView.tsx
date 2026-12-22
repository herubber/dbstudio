import { useDeferredValue, useMemo, useRef, useState } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import { Ban, ChevronLeft, ChevronRight, KeyRound, Search } from 'lucide-react';
import { isWireBytes, type ColumnMeta } from '@/shared/api/types';
import { formatCellText, formatColumnDisplayName, parseEditedInput, toEditableString } from './cellFormat';

interface RecordFormViewProps {
  columns: ColumnMeta[];
  primaryKeys: string[];
  totalCount: number;
  currentIndex: number;
  onChangeIndex: (nextIndex: number) => void;
  getCellValue: (rowIdx: number, colIdx: number) => unknown;
  isCellDirty: (rowIdx: number, colIdx: number) => boolean;
  editMode: boolean;
  isCurrentRowDeleted: boolean;
  onUpdateCell: (rowIdx: number, colIdx: number, nextVal: unknown) => void;
}

/**
 * 单条记录表单视图（Navicat Form View）：
 * - 支持记录号直接跳转（百万行 O(1) 瞬移）；
 * - 字段列表采用 @tanstack/react-virtual 纵向虚拟化（300+ 列超宽表依旧 60fps 秒开）。
 */
export function RecordFormView({
  columns,
  primaryKeys,
  totalCount,
  currentIndex,
  onChangeIndex,
  getCellValue,
  isCellDirty,
  editMode,
  isCurrentRowDeleted,
  onUpdateCell,
}: RecordFormViewProps) {
  const [fieldFilter, setFieldFilter] = useState('');
  const deferredFilter = useDeferredValue(fieldFilter);
  const [jumpDraft, setJumpDraft] = useState<string | null>(null);
  const scrollRef = useRef<HTMLDivElement | null>(null);

  const pkSet = useMemo(() => new Set(primaryKeys.map((k) => k.toLowerCase())), [primaryKeys]);

  const filteredCols = useMemo(() => {
    const q = deferredFilter.trim().toLowerCase();
    return columns
      .map((col, index) => ({ col, index }))
      .filter(({ col }) => !q || col.name.toLowerCase().includes(q) || col.native_type.toLowerCase().includes(q));
  }, [columns, deferredFilter]);

  const fieldVirtualizer = useVirtualizer({
    count: filteredCols.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => 64,
    overscan: 8,
  });

  if (totalCount === 0) {
    return (
      <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
        当前结果集为空
      </div>
    );
  }

  const safeIdx = Math.max(0, Math.min(currentIndex, totalCount - 1));

  const commitJump = () => {
    if (jumpDraft === null) return;
    const n = Number(jumpDraft.trim());
    if (Number.isInteger(n) && n >= 1 && n <= totalCount) {
      onChangeIndex(n - 1);
    }
    setJumpDraft(null);
  };

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      {/* 表单导航条（含直接跳页输入） */}
      <div className="flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        <div className="flex items-center gap-1.5 text-xs">
          <button
            type="button"
            disabled={safeIdx <= 0}
            onClick={() => onChangeIndex(safeIdx - 1)}
            className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-35 cursor-pointer"
            title="上一条记录"
          >
            <ChevronLeft className="w-3.5 h-3.5" />
          </button>
          <span className="text-[var(--text-secondary)]">第</span>
          <input
            type="text"
            value={jumpDraft !== null ? jumpDraft : String(safeIdx + 1)}
            onFocus={(e) => {
              setJumpDraft(String(safeIdx + 1));
              e.currentTarget.select();
            }}
            onChange={(e) => setJumpDraft(e.target.value)}
            onBlur={commitJump}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault();
                commitJump();
              } else if (e.key === 'Escape') {
                setJumpDraft(null);
              }
            }}
            className="w-16 px-1.5 py-0.5 text-center rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            title="输入记录号按 Enter 直跳"
          />
          <span className="font-mono-code text-[var(--text-secondary)]">
            / {totalCount.toLocaleString()} 条
          </span>
          <button
            type="button"
            disabled={safeIdx >= totalCount - 1}
            onClick={() => onChangeIndex(safeIdx + 1)}
            className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-35 cursor-pointer"
            title="下一条记录"
          >
            <ChevronRight className="w-3.5 h-3.5" />
          </button>
          {isCurrentRowDeleted && (
            <span className="ml-2 px-1.5 py-0.5 rounded text-[11px] bg-red-500/20 text-[var(--accent-danger)]">
              已标记待删除
            </span>
          )}
        </div>

        <div className="relative w-56">
          <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
          <input
            type="text"
            value={fieldFilter}
            onChange={(e) => setFieldFilter(e.target.value)}
            placeholder={`过滤 ${columns.length} 个字段...`}
            className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
          />
        </div>
      </div>

      {/* 虚拟化纵向字段卡片列表 */}
      <div ref={scrollRef} className="flex-1 min-h-0 overflow-y-auto p-3">
        <div style={{ height: fieldVirtualizer.getTotalSize(), position: 'relative' }}>
          {fieldVirtualizer.getVirtualItems().map((vItem) => {
            const { col, index } = filteredCols[vItem.index]!;
            const val = getCellValue(safeIdx, index);
            const dirty = isCellDirty(safeIdx, index);
            const isNull = val === null || val === undefined;
            const isBlob = isWireBytes(val);
            const isPK = pkSet.has(col.name.toLowerCase());

            return (
              <div
                key={`${col.name}-${index}`}
                data-index={vItem.index}
                ref={fieldVirtualizer.measureElement}
                style={{
                  position: 'absolute',
                  top: 0,
                  left: 0,
                  width: '100%',
                  transform: `translateY(${vItem.start}px)`,
                }}
                className="pb-2"
              >
                <div
                  className={`grid grid-cols-12 gap-3 items-start px-3 py-2 rounded-lg border ${
                    dirty
                      ? 'border-[var(--accent-warning)]/60 bg-[var(--grid-dirty-bg)]'
                      : 'border-[var(--border-subtle)] bg-[var(--bg-surface)]'
                  }`}
                >
                  <div className="col-span-4 min-w-0 pt-1">
                    <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--text-primary)] truncate">
                      {isPK && <KeyRound className="w-3 h-3 text-[var(--accent-warning)] shrink-0" />}
                      <span className="truncate" title={formatColumnDisplayName(col)}>
                        {formatColumnDisplayName(col)}
                      </span>
                    </div>
                    <div className="text-[11px] text-[var(--text-muted)] mt-0.5 truncate">
                      {col.native_type || 'unknown'}
                    </div>
                  </div>

                  <div className="col-span-8 flex items-start gap-1.5">
                    {editMode && !isCurrentRowDeleted && !isBlob ? (
                      <>
                        <textarea
                          rows={isNull ? 1 : Math.min(4, Math.max(1, toEditableString(val).split('\n').length))}
                          value={isNull ? '' : toEditableString(val)}
                          placeholder={isNull ? 'NULL' : ''}
                          onChange={(e) => onUpdateCell(safeIdx, index, parseEditedInput(e.target.value, col))}
                          className="flex-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs font-mono-code text-[var(--text-primary)] focus:outline-none focus:border-[var(--accent-primary)] resize-y"
                        />
                        <button
                          type="button"
                          onClick={() => onUpdateCell(safeIdx, index, null)}
                          title="置为 NULL"
                          className="p-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer shrink-0"
                        >
                          <Ban className="w-3.5 h-3.5" />
                        </button>
                      </>
                    ) : (
                      <div className="flex-1 px-2.5 py-1.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)]/70 text-xs font-mono-code whitespace-pre-wrap break-all select-text">
                        {isNull ? (
                          <span className="px-1.5 py-0.5 rounded bg-[var(--null-badge-bg)] text-[var(--text-muted)] italic">
                            NULL
                          </span>
                        ) : isBlob ? (
                          <span className="px-1.5 py-0.5 rounded bg-[var(--blob-badge-bg)] text-[var(--blob-badge-text)]">
                            {formatCellText(val)}
                          </span>
                        ) : (
                          toEditableString(val)
                        )}
                      </div>
                    )}
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
