import { useMemo, useState } from 'react';
import { Ban, ChevronLeft, ChevronRight, KeyRound, Search } from 'lucide-react';
import { isWireBytes, type ColumnMeta } from '@/shared/api/types';
import { formatCellText, parseEditedInput, toEditableString } from './cellFormat';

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

/** 单条记录表单视图（Navicat Form View：适合宽表逐字段审阅与直编） */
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

  const pkSet = useMemo(() => new Set(primaryKeys.map((k) => k.toLowerCase())), [primaryKeys]);

  const filteredCols = useMemo(() => {
    const q = fieldFilter.trim().toLowerCase();
    return columns
      .map((col, index) => ({ col, index }))
      .filter(({ col }) => !q || col.name.toLowerCase().includes(q) || col.native_type.toLowerCase().includes(q));
  }, [columns, fieldFilter]);

  if (totalCount === 0) {
    return (
      <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
        当前结果集为空
      </div>
    );
  }

  const safeIdx = Math.max(0, Math.min(currentIndex, totalCount - 1));

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      {/* 表单导航条 */}
      <div className="flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        <div className="flex items-center gap-1.5">
          <button
            type="button"
            disabled={safeIdx <= 0}
            onClick={() => onChangeIndex(safeIdx - 1)}
            className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-35 cursor-pointer"
            title="上一条记录"
          >
            <ChevronLeft className="w-3.5 h-3.5" />
          </button>
          <span className="text-xs font-mono-code px-1.5">
            第 {safeIdx + 1} / {totalCount} 条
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
            placeholder="过滤字段名或类型..."
            className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
          />
        </div>
      </div>

      {/* 纵向字段卡片列表 */}
      <div className="flex-1 overflow-y-auto p-3 space-y-2">
        {filteredCols.map(({ col, index }) => {
          const val = getCellValue(safeIdx, index);
          const dirty = isCellDirty(safeIdx, index);
          const isNull = val === null || val === undefined;
          const isBlob = isWireBytes(val);
          const isPK = pkSet.has(col.name.toLowerCase());

          return (
            <div
              key={`${col.name}-${index}`}
              className={`grid grid-cols-12 gap-3 items-start px-3 py-2 rounded-lg border ${
                dirty
                  ? 'border-[var(--accent-warning)]/60 bg-[var(--grid-dirty-bg)]'
                  : 'border-[var(--border-subtle)] bg-[var(--bg-surface)]'
              }`}
            >
              <div className="col-span-4 min-w-0 pt-1">
                <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--text-primary)] truncate">
                  {isPK && <KeyRound className="w-3 h-3 text-[var(--accent-warning)] shrink-0" />}
                  <span className="truncate" title={col.name}>{col.name}</span>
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
                  <div className="flex-1 px-2.5 py-1.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)]/70 text-xs font-mono-code whitespace-pre-wrap break-all">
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
          );
        })}
      </div>
    </div>
  );
}
