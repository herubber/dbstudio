import { useMemo, useState } from 'react';
import { CheckSquare, Loader2, RefreshCw, Search, Square, Table2 } from 'lucide-react';

export interface PickerTableItem {
  name: string;
  comment?: string;
  rowCount?: number;
}

interface TableMultiPickerProps {
  tables: PickerTableItem[];
  selected: string[];
  onChange: (next: string[]) => void;
  allMode: boolean;
  onAllModeChange: (all: boolean) => void;
  loading?: boolean;
  onRefresh?: () => void;
  allLabel?: string;
  partialLabel?: string;
  emptyText?: string;
  maxHeightClass?: string;
  hideAllToggle?: boolean;
}

/**
 * 可视化多选表选择器：
 * 明确区分「整库/全量」与「勾选指定表」，支持关键词过滤、全选/反选/清空与行数/注释展示。
 */
export function TableMultiPicker({
  tables,
  selected,
  onChange,
  allMode,
  onAllModeChange,
  loading = false,
  onRefresh,
  allLabel = '全量（当前库/模式下全部表）',
  partialLabel = '仅勾选指定表',
  emptyText = '当前库/模式下暂无可选表',
  maxHeightClass = 'max-h-44',
  hideAllToggle = false,
}: TableMultiPickerProps) {
  const [query, setQuery] = useState('');

  const selectedSet = useMemo(() => new Set(selected), [selected]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return tables;
    return tables.filter(
      (t) =>
        t.name.toLowerCase().includes(q) ||
        (t.comment && t.comment.toLowerCase().includes(q)),
    );
  }, [tables, query]);

  const toggleOne = (name: string) => {
    if (selectedSet.has(name)) {
      onChange(selected.filter((x) => x !== name));
    } else {
      onChange([...selected, name]);
    }
  };

  const selectAllFiltered = () => {
    const next = new Set(selected);
    for (const t of filtered) next.add(t.name);
    onChange(Array.from(next));
  };

  const invertFiltered = () => {
    const next = new Set(selected);
    for (const t of filtered) {
      if (next.has(t.name)) next.delete(t.name);
      else next.add(t.name);
    }
    onChange(Array.from(next));
  };

  return (
    <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2">
      {/* 顶部模式切换 + 计数 + 刷新 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        {!hideAllToggle ? (
          <div className="flex items-center gap-3">
            <label className="inline-flex items-center gap-1.5 cursor-pointer text-xs">
              <input
                type="radio"
                checked={allMode}
                onChange={() => onAllModeChange(true)}
              />
              <span>{allLabel}</span>
              <span className="text-[11px] text-[var(--text-muted)]">({tables.length} 张)</span>
            </label>
            <label className="inline-flex items-center gap-1.5 cursor-pointer text-xs">
              <input
                type="radio"
                checked={!allMode}
                onChange={() => onAllModeChange(false)}
              />
              <span>{partialLabel}</span>
              {!allMode && (
                <span className="px-1.5 py-0.2 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] text-[11px] font-medium">
                  已选 {selected.length} / {tables.length}
                </span>
              )}
            </label>
          </div>
        ) : (
          <div className="text-xs text-[var(--text-secondary)]">
            已选 <span className="text-[var(--accent-primary)] font-semibold">{selected.length}</span> / {tables.length} 张表
          </div>
        )}
        {onRefresh && (
          <button
            type="button"
            onClick={onRefresh}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
          >
            <RefreshCw className={`w-3 h-3 ${loading ? 'animate-spin' : ''}`} /> 刷新表清单
          </button>
        )}
      </div>

      {/* 指定表模式下的可视化勾选面板 */}
      {(!allMode || hideAllToggle) && (
        <div className="space-y-1.5">
          <div className="flex items-center gap-2">
            <div className="relative flex-1">
              <Search className="w-3 h-3 absolute left-2 top-2 text-[var(--text-muted)]" />
              <input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="筛选表名或注释..."
                className="w-full pl-6 pr-2 py-1 text-xs rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:border-[var(--accent-primary)] focus:outline-none"
              />
            </div>
            <button
              type="button"
              onClick={selectAllFiltered}
              className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              全选
            </button>
            <button
              type="button"
              onClick={invertFiltered}
              className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              反选
            </button>
            <button
              type="button"
              onClick={() => onChange([])}
              className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              清空
            </button>
          </div>

          <div className={`${maxHeightClass} overflow-y-auto rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] divide-y divide-[var(--border-subtle)]/50`}>
            {loading && tables.length === 0 ? (
              <div className="py-5 text-center text-[11px] text-[var(--text-muted)] flex items-center justify-center gap-1.5">
                <Loader2 className="w-3.5 h-3.5 animate-spin" /> 正在加载表清单...
              </div>
            ) : filtered.length === 0 ? (
              <div className="py-5 text-center text-[11px] text-[var(--text-muted)]">{emptyText}</div>
            ) : (
              filtered.map((tbl) => {
                const checked = selectedSet.has(tbl.name);
                return (
                  <div
                    key={tbl.name}
                    onClick={() => toggleOne(tbl.name)}
                    className={`flex items-center gap-2 px-2.5 py-1.5 cursor-pointer select-none text-xs ${
                      checked ? 'bg-[var(--accent-primary)]/10' : 'hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {checked ? (
                      <CheckSquare className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                    ) : (
                      <Square className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />
                    )}
                    <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)]/80 shrink-0" />
                    <span className="font-mono-code truncate">{tbl.name}</span>
                    {tbl.comment && (
                      <span className="text-[11px] text-[var(--text-muted)] truncate max-w-[40%]">
                        — {tbl.comment}
                      </span>
                    )}
                    {typeof tbl.rowCount === 'number' && tbl.rowCount >= 0 && (
                      <span className="ml-auto text-[10px] text-[var(--text-muted)] font-mono-code shrink-0">
                        约 {tbl.rowCount.toLocaleString()} 行
                      </span>
                    )}
                  </div>
                );
              })
            )}
          </div>
        </div>
      )}
    </div>
  );
}
