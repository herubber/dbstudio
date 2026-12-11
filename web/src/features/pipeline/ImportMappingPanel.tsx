import { useMemo, useState } from 'react';
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Filter,
  Plus,
  Sparkles,
  Table2,
  Trash2,
} from 'lucide-react';
import type {
  ColumnDef,
  ColumnMapping,
  ImportPreviewResult,
  ImportRowFilter,
} from '@/shared/api/types';
import { ComboInput, type ComboOption } from '@/shared/ui/ComboInput';

interface ImportMappingPanelProps {
  preview: ImportPreviewResult;
  targetColumns: ColumnDef[];
  mappings: ColumnMapping[];
  onMappingsChange: (next: ColumnMapping[]) => void;
  startRow: string;
  onStartRowChange: (v: string) => void;
  maxRows: string;
  onMaxRowsChange: (v: string) => void;
  filterLogic: 'and' | 'or';
  onFilterLogicChange: (v: 'and' | 'or') => void;
  filters: ImportRowFilter[];
  onFiltersChange: (next: ImportRowFilter[]) => void;
  onSheetChange?: (sheet: string) => void;
}

const FILTER_OPERATORS: Array<{ value: ImportRowFilter['operator']; label: string; needValue: boolean }> = [
  { value: 'eq', label: '等于 (=)', needValue: true },
  { value: 'neq', label: '不等于 (!=)', needValue: true },
  { value: 'contains', label: '包含', needValue: true },
  { value: 'not_contains', label: '不包含', needValue: true },
  { value: 'gt', label: '大于 (>)', needValue: true },
  { value: 'gte', label: '大于等于 (>=)', needValue: true },
  { value: 'lt', label: '小于 (<)', needValue: true },
  { value: 'lte', label: '小于等于 (<=)', needValue: true },
  { value: 'is_empty', label: '为空', needValue: false },
  { value: 'not_empty', label: '非空', needValue: false },
];

function evalClientFilter(cellVal: string, f: ImportRowFilter): boolean {
  const trimmed = cellVal.trim();
  const target = (f.value ?? '').trim();
  switch (f.operator) {
    case 'eq':
      return trimmed === target;
    case 'neq':
      return trimmed !== target;
    case 'contains':
      return cellVal.toLowerCase().includes((f.value ?? '').toLowerCase());
    case 'not_contains':
      return !cellVal.toLowerCase().includes((f.value ?? '').toLowerCase());
    case 'is_empty':
      return trimmed === '' || trimmed.toLowerCase() === 'null';
    case 'not_empty':
      return trimmed !== '' && trimmed.toLowerCase() !== 'null';
    case 'gt':
    case 'gte':
    case 'lt':
    case 'lte': {
      const fa = Number(trimmed);
      const fb = Number(target);
      const cmp =
        trimmed !== '' && target !== '' && !Number.isNaN(fa) && !Number.isNaN(fb)
          ? fa === fb
            ? 0
            : fa < fb
              ? -1
              : 1
          : trimmed.localeCompare(target);
      if (f.operator === 'gt') return cmp > 0;
      if (f.operator === 'gte') return cmp >= 0;
      if (f.operator === 'lt') return cmp < 0;
      return cmp <= 0;
    }
    default:
      return true;
  }
}

/**
 * 导入预检增强面板：
 * 1) Excel 多 Sheet 切换 + 前 5 行真实样例预览（同步标出筛选命中/跳过）；
 * 2) 部分导入行范围（起始行/最多行数）+ 可视化多条件筛选规则（AND/OR）；
 * 3) 表格化高级列映射（源列映射 / 固定常量值 / 跳过 / 空串转 NULL + 目标表列元信息提示 + 必填缺失红字预警）。
 */
export function ImportMappingPanel({
  preview,
  targetColumns,
  mappings,
  onMappingsChange,
  startRow,
  onStartRowChange,
  maxRows,
  onMaxRowsChange,
  filterLogic,
  onFilterLogicChange,
  filters,
  onFiltersChange,
  onSheetChange,
}: ImportMappingPanelProps) {
  const [showSample, setShowSample] = useState(true);
  const [showFilters, setShowFilters] = useState(filters.length > 0);

  const effectiveTargetCols = useMemo(
    () => (targetColumns.length > 0 ? targetColumns : preview.target_columns ?? []),
    [targetColumns, preview.target_columns],
  );

  const targetColOptions: ComboOption[] = useMemo(
    () =>
      effectiveTargetCols.map((c) => {
        const flags: string[] = [];
        if (c.is_primary_key) flags.push('PK');
        if (c.auto_increment) flags.push('自增');
        if (!c.nullable && !c.auto_increment && !c.default_expr) flags.push('*必填');
        return {
          value: c.name,
          badge: flags.length > 0 ? flags.join(' ') : undefined,
          sublabel: `${c.data_type}${c.nullable ? '' : ' NOT NULL'}`,
        };
      }),
    [effectiveTargetCols],
  );

  const firstSampleBySrc = useMemo(() => {
    const map = new Map<string, string>();
    const firstRow = preview.sample_rows?.[0] ?? [];
    preview.source_columns.forEach((sc, idx) => {
      map.set(sc, firstRow[idx] ?? '');
    });
    return map;
  }, [preview.source_columns, preview.sample_rows]);

  // 实时检测：1) 目标列重复映射；2) 目标表必填列未映射
  const validationWarnings = useMemo(() => {
    const warns: string[] = [];
    const targetCount = new Map<string, number>();
    for (const m of mappings) {
      if ((m.mode ?? 'column') === 'skip') continue;
      const t = m.target_column.trim().toLowerCase();
      if (!t) continue;
      targetCount.set(t, (targetCount.get(t) ?? 0) + 1);
    }
    for (const [col, cnt] of targetCount.entries()) {
      if (cnt > 1) {
        warns.push(`目标列「${col}」被重复映射了 ${cnt} 次，请将多余行设为跳过或调整目标列`);
      }
    }
    for (const tc of effectiveTargetCols) {
      if (!tc.nullable && !tc.auto_increment && !tc.default_expr && !targetCount.has(tc.name.toLowerCase())) {
        warns.push(`必填列「${tc.name} (${tc.data_type})」未映射，可能导致 NOT NULL 报错（可映射源列或添加固定常量列）`);
      }
    }
    return warns;
  }, [mappings, effectiveTargetCols]);

  const sampleMatchFlags = useMemo(() => {
    const activeFilters = filters.filter((f) => f.source_column.trim() !== '');
    const sRow = Math.max(1, Number(startRow) || 1);
    return (preview.sample_rows ?? []).slice(0, 5).map((row, idx) => {
      const rowNum = idx + 1;
      if (rowNum < sRow) return false;
      if (activeFilters.length === 0) return true;
      const byLower = new Map<string, string>();
      preview.source_columns.forEach((c, ci) => {
        byLower.set(c.toLowerCase(), row?.[ci] ?? '');
      });
      if (filterLogic === 'or') {
        return activeFilters.some((f) => evalClientFilter(byLower.get(f.source_column.toLowerCase()) ?? '', f));
      }
      return activeFilters.every((f) => evalClientFilter(byLower.get(f.source_column.toLowerCase()) ?? '', f));
    });
  }, [preview.sample_rows, preview.source_columns, filters, filterLogic, startRow]);

  const handleAutoMatchByName = () => {
    const byLower = new Map(effectiveTargetCols.map((c) => [c.name.toLowerCase(), c.name]));
    const used = new Set<string>();
    const next: ColumnMapping[] = preview.source_columns.map((sc) => {
      const match = byLower.get(sc.trim().toLowerCase());
      if (match && !used.has(match.toLowerCase())) {
        used.add(match.toLowerCase());
        return { mode: 'column', source_column: sc, target_column: match, null_if_empty: true };
      }
      return {
        mode: effectiveTargetCols.length > 0 ? 'skip' : 'column',
        source_column: sc,
        target_column: effectiveTargetCols.length > 0 ? '' : sc,
        null_if_empty: true,
      };
    });
    onMappingsChange(next);
  };

  const handleMatchByOrder = () => {
    const next: ColumnMapping[] = preview.source_columns.map((sc, idx) => {
      const tc = effectiveTargetCols[idx];
      return {
        mode: tc ? 'column' : 'skip',
        source_column: sc,
        target_column: tc?.name ?? '',
        null_if_empty: true,
      };
    });
    onMappingsChange(next);
  };

  const handleAddConstantRow = () => {
    onMappingsChange([
      ...mappings,
      {
        mode: 'constant',
        source_column: '',
        target_column: '',
        constant_value: '',
        null_if_empty: false,
      },
    ]);
  };

  const activeMappingCount = mappings.filter(
    (m) => (m.mode ?? 'column') !== 'skip' && m.target_column.trim() !== '',
  ).length;

  return (
    <div className="space-y-3">
      {/* 1. Excel 工作表选择（仅多 Sheet xlsx 展示） */}
      {(preview.sheets?.length ?? 0) > 1 && onSheetChange && (
        <div className="flex items-center gap-2 p-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
          <span className="text-[11px] font-medium text-[var(--text-secondary)] shrink-0">
            Excel 工作表 (Sheet)：
          </span>
          <select
            value={preview.selected_sheet || preview.sheets[0]}
            onChange={(e) => onSheetChange(e.target.value)}
            className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
          >
            {preview.sheets.map((sh) => (
              <option key={sh} value={sh}>
                {sh}
              </option>
            ))}
          </select>
          <span className="text-[11px] text-[var(--text-muted)]">
            共检测到 {preview.sheets.length} 个工作表（如需多工作表一起导入，可切换上方「多表批量导入」模式）
          </span>
        </div>
      )}

      {/* 2. 数据前 5 行真实样例预览 */}
      {preview.sample_rows.length > 0 && (
        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] overflow-hidden">
          <button
            type="button"
            onClick={() => setShowSample((s) => !s)}
            className="w-full flex items-center justify-between px-2.5 py-1.5 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <span className="inline-flex items-center gap-1.5">
              {showSample ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
              <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              源文件数据样例预览（前 {Math.min(5, preview.sample_rows.length)} 行 / 共约 {preview.estimated_rows} 行，{preview.source_columns.length} 列）
            </span>
            {filters.length > 0 && (
              <span className="text-[10px] text-[var(--accent-primary)]">
                样例命中：{sampleMatchFlags.filter(Boolean).length} / {sampleMatchFlags.length} 行
              </span>
            )}
          </button>
          {showSample && (
            <div className="overflow-x-auto max-h-36 border-t border-[var(--border-subtle)]">
              <table className="w-full text-[11px] font-mono-code border-collapse">
                <thead className="bg-[var(--bg-elevated)] sticky top-0">
                  <tr>
                    <th className="px-2 py-1 text-left border-b border-r border-[var(--border-subtle)] text-[var(--text-muted)]">#</th>
                    {preview.source_columns.map((c, ci) => (
                      <th key={ci} className="px-2 py-1 text-left border-b border-r border-[var(--border-subtle)] whitespace-nowrap">
                        {c}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {preview.sample_rows.slice(0, 5).map((row, ri) => {
                    const matched = sampleMatchFlags[ri] ?? true;
                    return (
                      <tr
                        key={ri}
                        className={matched ? 'bg-[var(--bg-surface)]' : 'bg-[var(--bg-canvas)] opacity-45 line-through'}
                        title={matched ? '满足当前筛选条件，将被导入' : '被行范围或筛选条件过滤跳过'}
                      >
                        <td className="px-2 py-0.5 border-b border-r border-[var(--border-subtle)] text-[var(--text-muted)]">
                          {ri + 1}
                        </td>
                        {preview.source_columns.map((_, ci) => (
                          <td key={ci} className="px-2 py-0.5 border-b border-r border-[var(--border-subtle)] max-w-[160px] truncate">
                            {row?.[ci] ?? ''}
                          </td>
                        ))}
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}

      {/* 3. 部分导入：行范围 + 可视化条件筛选 */}
      <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] overflow-hidden">
        <button
          type="button"
          onClick={() => setShowFilters((s) => !s)}
          className="w-full flex items-center justify-between px-2.5 py-1.5 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
        >
          <span className="inline-flex items-center gap-1.5">
            {showFilters ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
            <Filter className="w-3.5 h-3.5 text-amber-400" />
            部分导入筛选（行范围控制与多条件过滤）
          </span>
          <span className="text-[10px] text-[var(--text-muted)]">
            {filters.length > 0 || startRow || maxRows
              ? `已设 ${filters.length} 条条件${startRow ? ` · 从第 ${startRow} 行` : ''}${maxRows ? ` · 最多 ${maxRows} 行` : ''}`
              : '未启用（全量导入）'}
          </span>
        </button>

        {showFilters && (
          <div className="p-2.5 border-t border-[var(--border-subtle)] space-y-2.5">
            <div className="grid grid-cols-3 gap-2.5">
              <label className="space-y-1">
                <span className="text-[11px] text-[var(--text-secondary)]">起始数据行（从 1 起，留空不跳过）</span>
                <input
                  type="number"
                  min={1}
                  value={startRow}
                  onChange={(e) => onStartRowChange(e.target.value)}
                  placeholder="例如：1"
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                />
              </label>
              <label className="space-y-1">
                <span className="text-[11px] text-[var(--text-secondary)]">最多导入行数（留空不限）</span>
                <input
                  type="number"
                  min={1}
                  value={maxRows}
                  onChange={(e) => onMaxRowsChange(e.target.value)}
                  placeholder="例如：100（先试导）"
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                />
              </label>
              <label className="space-y-1">
                <span className="text-[11px] text-[var(--text-secondary)]">多条件组合逻辑</span>
                <select
                  value={filterLogic}
                  onChange={(e) => onFilterLogicChange(e.target.value as 'and' | 'or')}
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                >
                  <option value="and">满足全部条件 (AND)</option>
                  <option value="or">满足任一条件 (OR)</option>
                </select>
              </label>
            </div>

            <div className="space-y-1.5">
              {filters.map((f, idx) => {
                const opMeta = FILTER_OPERATORS.find((o) => o.value === f.operator) ?? FILTER_OPERATORS[0]!;
                return (
                  <div key={idx} className="grid grid-cols-12 gap-1.5 items-center">
                    <select
                      value={f.source_column}
                      onChange={(e) =>
                        onFiltersChange(filters.map((it, i) => (i === idx ? { ...it, source_column: e.target.value } : it)))
                      }
                      className="col-span-4 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                    >
                      {preview.source_columns.map((sc) => (
                        <option key={sc} value={sc}>
                          {sc}
                        </option>
                      ))}
                    </select>
                    <select
                      value={f.operator}
                      onChange={(e) =>
                        onFiltersChange(
                          filters.map((it, i) =>
                            i === idx ? { ...it, operator: e.target.value as ImportRowFilter['operator'] } : it,
                          ),
                        )
                      }
                      className="col-span-3 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                    >
                      {FILTER_OPERATORS.map((op) => (
                        <option key={op.value} value={op.value}>
                          {op.label}
                        </option>
                      ))}
                    </select>
                    <input
                      disabled={!opMeta.needValue}
                      value={f.value ?? ''}
                      onChange={(e) =>
                        onFiltersChange(filters.map((it, i) => (i === idx ? { ...it, value: e.target.value } : it)))
                      }
                      placeholder={opMeta.needValue ? '匹配值...' : '无需填值'}
                      className="col-span-4 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-45"
                    />
                    <button
                      type="button"
                      onClick={() => onFiltersChange(filters.filter((_, i) => i !== idx))}
                      className="col-span-1 p-1 rounded text-[var(--text-muted)] hover:text-[var(--accent-danger)] hover:bg-[var(--bg-hover)] flex justify-center cursor-pointer"
                      title="删除筛选条件"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                );
              })}

              <button
                type="button"
                onClick={() =>
                  onFiltersChange([
                    ...filters,
                    {
                      source_column: preview.source_columns[0] ?? '',
                      operator: 'eq',
                      value: '',
                    },
                  ])
                }
                className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--accent-primary)] cursor-pointer"
              >
                <Plus className="w-3 h-3" /> 添加行筛选条件
              </button>
            </div>
          </div>
        )}
      </div>

      {/* 4. 必填缺失与重复映射校验提示 */}
      {validationWarnings.length > 0 && (
        <div className="p-2 rounded-md bg-amber-500/12 border border-amber-500/35 text-[var(--accent-warning)] space-y-0.5 text-[11px]">
          {validationWarnings.map((w, i) => (
            <div key={i} className="flex items-start gap-1.5">
              <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
              <span>{w}</span>
            </div>
          ))}
        </div>
      )}

      {/* 5. 表格化高级列映射面板 */}
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-[11px] font-medium text-[var(--text-secondary)]">
            字段映射配置（有效映射 <span className="text-[var(--accent-primary)]">{activeMappingCount}</span> / 共 {mappings.length} 项）
          </span>
          <div className="flex flex-wrap items-center gap-1.5">
            <button
              type="button"
              onClick={handleAutoMatchByName}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              <Sparkles className="w-3 h-3 text-[var(--accent-primary)]" /> 同名匹配
            </button>
            <button
              type="button"
              onClick={handleMatchByOrder}
              className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              按序匹配
            </button>
            <button
              type="button"
              onClick={() =>
                onMappingsChange(mappings.map((m) => ({ ...m, mode: 'skip', target_column: '' })))
              }
              className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              全部跳过
            </button>
            <button
              type="button"
              onClick={handleAddConstantRow}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--accent-primary)]/40 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/10 text-[11px] cursor-pointer"
            >
              <Plus className="w-3 h-3" /> 添加固定常量列
            </button>
          </div>
        </div>

        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
          <div className="grid grid-cols-12 gap-2 px-2.5 py-1.5 text-[10px] font-semibold text-[var(--text-muted)] uppercase border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]">
            <div className="col-span-3">源列 / 固定常量值</div>
            <div className="col-span-2">样例值</div>
            <div className="col-span-2">映射方式</div>
            <div className="col-span-3">目标表列（下拉/输入）</div>
            <div className="col-span-2 text-right">空串→NULL</div>
          </div>

          <div className="max-h-56 overflow-y-auto divide-y divide-[var(--border-subtle)]/50">
            {mappings.map((m, idx) => {
              const mode = m.mode || 'column';
              const isSkip = mode === 'skip';
              const isConst = mode === 'constant';
              const sampleVal = isConst ? '' : firstSampleBySrc.get(m.source_column) ?? '';

              return (
                <div
                  key={idx}
                  className={`grid grid-cols-12 gap-2 px-2.5 py-1.5 items-center text-xs ${
                    isSkip ? 'opacity-50 bg-[var(--bg-canvas)]/50' : ''
                  }`}
                >
                  {/* 源列或常量输入框 */}
                  <div className="col-span-3 min-w-0">
                    {isConst ? (
                      <input
                        value={m.constant_value ?? ''}
                        onChange={(e) =>
                          onMappingsChange(
                            mappings.map((it, i) => (i === idx ? { ...it, constant_value: e.target.value } : it)),
                          )
                        }
                        placeholder="输入固定常量值..."
                        className="w-full px-2 py-1 rounded border border-[var(--accent-primary)]/50 bg-[var(--bg-input)] font-mono-code text-xs"
                      />
                    ) : (
                      <div className="px-2 py-1 rounded bg-[var(--bg-elevated)] font-mono-code truncate" title={m.source_column}>
                        {m.source_column}
                      </div>
                    )}
                  </div>

                  {/* 第 1 行样例值 */}
                  <div className="col-span-2 text-[11px] font-mono-code text-[var(--text-muted)] truncate" title={sampleVal}>
                    {isConst ? <span className="text-[var(--accent-primary)]">常量填充</span> : sampleVal || '(空)'}
                  </div>

                  {/* 模式切换 */}
                  <div className="col-span-2">
                    <select
                      value={mode}
                      onChange={(e) => {
                        const nextMode = e.target.value as 'column' | 'constant' | 'skip';
                        onMappingsChange(
                          mappings.map((it, i) =>
                            i === idx
                              ? {
                                  ...it,
                                  mode: nextMode,
                                  target_column: nextMode === 'skip' ? '' : it.target_column,
                                }
                              : it,
                          ),
                        );
                      }}
                      className="w-full px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                    >
                      {!isConst && <option value="column">映射源列</option>}
                      <option value="constant">固定常量</option>
                      <option value="skip">跳过</option>
                    </select>
                  </div>

                  {/* 目标列下拉组合框 */}
                  <div className="col-span-3">
                    <ComboInput
                      value={m.target_column}
                      disabled={isSkip}
                      options={targetColOptions}
                      placeholder={isSkip ? '已跳过' : '选择或输入目标列'}
                      inputClassName="py-1"
                      onChange={(val) =>
                        onMappingsChange(
                          mappings.map((it, i) =>
                            i === idx
                              ? {
                                  ...it,
                                  target_column: val,
                                  mode: val && it.mode === 'skip' ? 'column' : it.mode,
                                }
                              : it,
                          ),
                        )
                      }
                    />
                  </div>

                  {/* 空串转 NULL + 常量行删除按钮 */}
                  <div className="col-span-2 flex items-center justify-end gap-2">
                    <input
                      type="checkbox"
                      disabled={isSkip}
                      checked={Boolean(m.null_if_empty)}
                      onChange={(e) =>
                        onMappingsChange(
                          mappings.map((it, i) => (i === idx ? { ...it, null_if_empty: e.target.checked } : it)),
                        )
                      }
                      title="空字符串自动转为 NULL（推荐开启，防止数值/日期列导入失败）"
                    />
                    {isConst && (
                      <button
                        type="button"
                        onClick={() => onMappingsChange(mappings.filter((_, i) => i !== idx))}
                        className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                        title="移除常量列"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
}
