import { Plus, Sparkles, Trash2 } from 'lucide-react';
import type { ColumnTransformRule } from '@/shared/api/types';

interface TransformRulesEditorProps {
  rules: ColumnTransformRule[];
  onChange: (next: ColumnTransformRule[]) => void;
  defaultTable?: string;
  hideTableField?: boolean;
  compact?: boolean;
}

const OP_OPTIONS: Array<{ value: ColumnTransformRule['op']; label: string; needFrom: boolean; needTo: boolean }> = [
  { value: 'replace', label: '子串替换', needFrom: true, needTo: true },
  { value: 'regex_replace', label: '正则替换', needFrom: true, needTo: true },
  { value: 'trim', label: '去首尾空白', needFrom: false, needTo: false },
  { value: 'empty_to_null', label: '空串转 NULL', needFrom: false, needTo: false },
  { value: 'prefix', label: '加前缀', needFrom: false, needTo: true },
  { value: 'suffix', label: '加后缀', needFrom: false, needTo: true },
];

/**
 * 通用列级值变换规则编辑器（比对同步 / 离线导入 / 在线传输共用）：
 * 内置一键路径反斜杠转正斜杠、去空白、空串转 NULL 快捷模板。
 */
export function TransformRulesEditor({
  rules,
  onChange,
  defaultTable = '*',
  hideTableField = false,
  compact = false,
}: TransformRulesEditorProps) {
  const addRule = (rule: ColumnTransformRule) => {
    onChange([...rules, rule]);
  };

  return (
    <div className="space-y-2 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <span className="text-[11px] text-[var(--text-secondary)]">
          按顺序执行列级值变换（共 {rules.length} 条；表名留空或 `*` 匹配全部表）
        </span>
        <div className="flex flex-wrap items-center gap-1">
          <button
            type="button"
            onClick={() =>
              addRule({
                table: defaultTable,
                column: 'FilePath',
                op: 'replace',
                from: '\\',
                to: '/',
              })
            }
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--accent-primary)]/40 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/10 text-[11px] cursor-pointer"
          >
            <Sparkles className="w-3 h-3" /> + 路径 \ → /
          </button>
          <button
            type="button"
            onClick={() => addRule({ table: defaultTable, column: '*', op: 'trim' })}
            className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            + 去空白
          </button>
          <button
            type="button"
            onClick={() => addRule({ table: defaultTable, column: '*', op: 'empty_to_null' })}
            className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            + 空串→NULL
          </button>
          <button
            type="button"
            onClick={() => addRule({ table: defaultTable, column: '', op: 'replace', from: '', to: '' })}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            <Plus className="w-3 h-3" /> 添加规则
          </button>
        </div>
      </div>

      {rules.length === 0 ? (
        <div className="px-3 py-2.5 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)] text-center">
          暂未配置列级值变换（例如将 Windows 附件路径 `\` 统一替换为 Linux `/`）
        </div>
      ) : (
        <div className={`space-y-1.5 ${compact ? 'max-h-36 overflow-y-auto pr-1' : ''}`}>
          {rules.map((r, idx) => {
            const meta = OP_OPTIONS.find((o) => o.value === r.op) ?? OP_OPTIONS[0]!;
            return (
              <div key={idx} className="grid grid-cols-12 gap-1.5 items-center">
                {!hideTableField && (
                  <input
                    value={r.table ?? '*'}
                    onChange={(e) =>
                      onChange(rules.map((it, i) => (i === idx ? { ...it, table: e.target.value } : it)))
                    }
                    placeholder="表名或 *"
                    title="目标表名（留空或 * 匹配全部表）"
                    className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                )}
                <input
                  value={r.column}
                  onChange={(e) =>
                    onChange(rules.map((it, i) => (i === idx ? { ...it, column: e.target.value } : it)))
                  }
                  placeholder="列名（如 FilePath 或 *）"
                  className={`${hideTableField ? 'col-span-3' : 'col-span-2'} px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]`}
                />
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
                  placeholder={meta.needTo ? '替换为/内容' : '无需'}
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
