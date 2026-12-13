import { useMemo } from 'react';
import { Plus, Trash2 } from 'lucide-react';
import type { ColumnTransformRule } from '@/shared/api/types';
import { ComboInput, type ComboOption } from './ComboInput';

interface TransformRulesEditorProps {
  rules: ColumnTransformRule[];
  onChange: (next: ColumnTransformRule[]) => void;
  defaultTable?: string;
  hideTableField?: boolean;
  compact?: boolean;
  /** 可选：全部候选表名（用于表名下拉联想，保留 * 通配与自由输入） */
  availableTables?: string[];
  /** 可选：按小写表名索引的真实列名映射（用于列名下拉联想，保留 * 通配与自由输入） */
  columnsByTable?: Record<string, string[]>;
}

const OP_OPTIONS: Array<{ value: ColumnTransformRule['op']; label: string; needFrom: boolean; needTo: boolean; toPlaceholder?: string }> = [
  { value: 'replace', label: '子串替换', needFrom: true, needTo: true, toPlaceholder: '替换为/内容' },
  { value: 'regex_replace', label: '正则替换', needFrom: true, needTo: true, toPlaceholder: '替换为/内容' },
  { value: 'trim', label: '去首尾空白', needFrom: false, needTo: false },
  { value: 'empty_to_null', label: '空串转 NULL', needFrom: false, needTo: false },
  { value: 'prefix', label: '加前缀', needFrom: false, needTo: true, toPlaceholder: '前缀文本' },
  { value: 'suffix', label: '加后缀', needFrom: false, needTo: true, toPlaceholder: '后缀文本' },
  { value: 'time_shift', label: '时间偏移 (如 -8h/+30m)', needFrom: false, needTo: true, toPlaceholder: '如 -8h / +8h / -480m' },
];

/**
 * 通用列级值变换规则编辑器（比对同步 / 离线导入 / 在线传输共用）：
 * 仅提供通用字段清洗原语（子串/正则替换、去空白、空串转 NULL、前后缀），不耦合任何具体业务场景；
 * 当传入表/列元数据时自动启用表名与列名下拉联想（仍支持 * 通配与任意手输）。
 */
export function TransformRulesEditor({
  rules,
  onChange,
  defaultTable = '*',
  hideTableField = false,
  compact = false,
  availableTables = [],
  columnsByTable,
}: TransformRulesEditorProps) {
  const addRule = (rule: ColumnTransformRule) => {
    onChange([...rules, rule]);
  };

  const tableOptions = useMemo<ComboOption[]>(() => {
    if (availableTables.length === 0) return [];
    return [
      { value: '*', label: '* (全部表)' },
      ...availableTables.map((t) => ({ value: t })),
    ];
  }, [availableTables]);

  // 全部表的去重列名并集（当表名为空或 * 时提供高频列名提示）
  const allColumnOptions = useMemo<ComboOption[]>(() => {
    if (!columnsByTable) return [];
    const freq = new Map<string, { name: string; count: number }>();
    for (const cols of Object.values(columnsByTable)) {
      for (const c of cols) {
        const low = c.toLowerCase();
        const prev = freq.get(low);
        if (prev) prev.count++;
        else freq.set(low, { name: c, count: 1 });
      }
    }
    const sorted = Array.from(freq.values()).sort((a, b) =>
      b.count !== a.count ? b.count - a.count : a.name.localeCompare(b.name),
    );
    return [
      { value: '*', label: '* (全部列)' },
      ...sorted.map((it) => ({
        value: it.name,
        sublabel: it.count > 1 ? `${it.count} 表共有` : undefined,
      })),
    ];
  }, [columnsByTable]);

  const getColumnOptionsForTable = (tableVal?: string): ComboOption[] => {
    if (!columnsByTable) return [];
    const t = (tableVal ?? '').trim();
    if (!t || t === '*') return allColumnOptions;
    const cols = columnsByTable[t.toLowerCase()];
    if (!cols || cols.length === 0) return allColumnOptions;
    return [
      { value: '*', label: '* (该表全部列)' },
      ...cols.map((c) => ({ value: c })),
    ];
  };

  const hasTableSuggestions = tableOptions.length > 0;
  const hasColSuggestions = Boolean(columnsByTable && Object.keys(columnsByTable).length > 0);

  return (
    <div className="space-y-2 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <span className="text-[11px] text-[var(--text-secondary)]">
          按顺序执行通用列级值变换（共 {rules.length} 条；表名留空或 `*` 匹配全部表）
        </span>
        <button
          type="button"
          onClick={() => addRule({ table: defaultTable, column: '', op: 'replace', from: '', to: '' })}
          className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--accent-primary)]/40 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/10 text-[11px] cursor-pointer"
        >
          <Plus className="w-3 h-3" /> 添加变换规则
        </button>
      </div>

      {rules.length === 0 ? (
        <div className="px-3 py-2.5 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)] text-center">
          暂未配置列级值变换（支持子串/正则替换、去首尾空白、空串转 NULL、加前缀/后缀；具体业务规则可随迁移方案保存复用）
        </div>
      ) : (
        <div className={`space-y-1.5 ${compact ? 'max-h-36 overflow-y-auto pr-1' : ''}`}>
          {rules.map((r, idx) => {
            const meta = OP_OPTIONS.find((o) => o.value === r.op) ?? OP_OPTIONS[0]!;
            const colOpts = getColumnOptionsForTable(hideTableField ? defaultTable : r.table);
            return (
              <div key={idx} className="grid grid-cols-12 gap-1.5 items-center">
                {!hideTableField && (
                  hasTableSuggestions ? (
                    <ComboInput
                      value={r.table ?? '*'}
                      onChange={(v) =>
                        onChange(rules.map((it, i) => (i === idx ? { ...it, table: v } : it)))
                      }
                      options={tableOptions}
                      placeholder="表名或 *"
                      className="col-span-2"
                      inputClassName="py-1 font-mono-code text-[11px]"
                    />
                  ) : (
                    <input
                      value={r.table ?? '*'}
                      onChange={(e) =>
                        onChange(rules.map((it, i) => (i === idx ? { ...it, table: e.target.value } : it)))
                      }
                      placeholder="表名或 *"
                      title="目标表名（留空或 * 匹配全部表）"
                      className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                  )
                )}
                {hasColSuggestions ? (
                  <ComboInput
                    value={r.column}
                    onChange={(v) =>
                      onChange(rules.map((it, i) => (i === idx ? { ...it, column: v } : it)))
                    }
                    options={colOpts}
                    placeholder="列名或 *"
                    className={hideTableField ? 'col-span-3' : 'col-span-2'}
                    inputClassName="py-1 font-mono-code text-[11px]"
                  />
                ) : (
                  <input
                    value={r.column}
                    onChange={(e) =>
                      onChange(rules.map((it, i) => (i === idx ? { ...it, column: e.target.value } : it)))
                    }
                    placeholder="列名或 *"
                    className={`${hideTableField ? 'col-span-3' : 'col-span-2'} px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]`}
                  />
                )}
                <select
                  value={r.op}
                  onChange={(e) =>
                    onChange(
                      rules.map((it, i) =>
                        i === idx ? { ...it, op: e.target.value as ColumnTransformRule['op'] } : it,
                      ),
                    )
                  }
                  className={`${hideTableField ? 'col-span-3' : 'col-span-2'} px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]`}
                >
                  {OP_OPTIONS.map((op) => (
                    <option key={op.value} value={op.value}>
                      {op.label}
                    </option>
                  ))}
                </select>
                <input
                  disabled={!meta.needFrom}
                  value={r.from ?? ''}
                  onChange={(e) =>
                    onChange(rules.map((it, i) => (i === idx ? { ...it, from: e.target.value } : it)))
                  }
                  placeholder={meta.needFrom ? '原值/正则' : '无需'}
                  className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-40"
                />
                <input
                  disabled={!meta.needTo}
                  value={r.to ?? ''}
                  onChange={(e) =>
                    onChange(rules.map((it, i) => (i === idx ? { ...it, to: e.target.value } : it)))
                  }
                  placeholder={meta.needTo ? (meta.toPlaceholder || '替换为/内容') : '无需'}
                  className={`${hideTableField ? 'col-span-3' : 'col-span-3'} px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-40`}
                />
                <button
                  type="button"
                  onClick={() => onChange(rules.filter((_, i) => i !== idx))}
                  className="col-span-1 p-1 rounded text-[var(--text-muted)] hover:text-[var(--accent-danger)] hover:bg-[var(--bg-hover)] flex justify-center cursor-pointer"
                  title="删除规则"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
