import { useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Columns3,
  Loader2,
  Play,
  Plus,
  Sparkles,
  Trash2,
  Wand2,
  XCircle,
} from 'lucide-react';
import type {
  CompareColumnMeta,
  DialectQuoteMeta,
  ValidateWhereSideResult,
} from '@/shared/api/types';
import { FloatingPopover } from '@/shared/ui/FloatingPopover';
import {
  autoQuoteWhereColumns,
  detectUnquotedMixedCaseColumns,
  quoteIdentForDialect,
} from './dialectWhereUtils';

interface BuilderCond {
  column: string;
  op: '>=' | '>' | '=' | '!=' | '<=' | '<' | 'LIKE' | 'IN' | 'IS NULL' | 'IS NOT NULL';
  value: string;
}

const BUILDER_OPS: Array<{ value: BuilderCond['op']; label: string; needValue: boolean }> = [
  { value: '>=', label: '>= 大于等于', needValue: true },
  { value: '>', label: '> 大于', needValue: true },
  { value: '=', label: '= 等于', needValue: true },
  { value: '!=', label: '!= 不等于', needValue: true },
  { value: '<=', label: '<= 小于等于', needValue: true },
  { value: '<', label: '< 小于', needValue: true },
  { value: 'LIKE', label: 'LIKE 模糊匹配', needValue: true },
  { value: 'IN', label: 'IN 多值列表', needValue: true },
  { value: 'IS NULL', label: 'IS NULL 为空', needValue: false },
  { value: 'IS NOT NULL', label: 'IS NOT NULL 非空', needValue: false },
];

interface WhereInputAssistProps {
  value: string;
  onChange: (next: string) => void;
  side: 'source' | 'target';
  columns?: CompareColumnMeta[];
  dialectMeta?: DialectQuoteMeta;
  disabled?: boolean;
  placeholder?: string;
  /** 单表预检结果（若有） */
  validation?: ValidateWhereSideResult;
  validating?: boolean;
  onValidate?: () => void;
  ariaLabel?: string;
}

function formatTodayStart(): string {
  const d = new Date();
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} 00:00:00`;
}

function isNumericDataType(dt?: string): boolean {
  if (!dt) return false;
  const low = dt.toLowerCase();
  return (
    low.includes('int') ||
    low.includes('decimal') ||
    low.includes('numeric') ||
    low.includes('float') ||
    low.includes('double') ||
    low.includes('real') ||
    low.includes('money') ||
    low.includes('number')
  );
}

/**
 * 通用 WHERE 条件输入防呆辅助组件：
 * 1) 列名下拉插入（按当前方言自动补齐 "" / [] / `` 标识符引号）；
 * 2) PG/Kingbase/Oracle 混合大小写未引实时标黄告警 + 一键补齐方言引号；
 * 3) P1 简易可视化条件构造器（选列 + 操作符 + 值 / {{since}} / {{last_sync_at}} 自动拼 SQL）；
 * 4) 一键触发真库 0 行预检并内联展示通过/命中行数/报错明细。
 */
export function WhereInputAssist({
  value,
  onChange,
  side,
  columns = [],
  dialectMeta,
  disabled = false,
  placeholder,
  validation,
  validating = false,
  onValidate,
  ariaLabel,
}: WhereInputAssistProps) {
  const rootRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const [colMenuOpen, setColMenuOpen] = useState(false);
  const [colSearch, setColSearch] = useState('');
  const [builderOpen, setBuilderOpen] = useState(false);
  const [builderLogic, setBuilderLogic] = useState<'AND' | 'OR'>('AND');
  const [conds, setConds] = useState<BuilderCond[]>([]);

  // 过滤出当前端真实存在的列
  const sideColumns = useMemo(() => {
    return columns
      .filter((c) =>
        side === 'source' ? c.presence !== 'target_only' : c.presence !== 'source_only',
      )
      .map((c) => ({
        actualName: side === 'source' ? c.source_name || c.name : c.target_name || c.name,
        dataType: side === 'source' ? c.source_type || c.data_type : c.target_type || c.data_type,
        isTemporal: c.is_temporal,
        isPK: c.is_primary_key,
      }));
  }, [columns, side]);

  const filteredCols = useMemo(() => {
    const q = colSearch.trim().toLowerCase();
    const list = q
      ? sideColumns.filter(
          (c) =>
            c.actualName.toLowerCase().includes(q) ||
            (c.dataType && c.dataType.toLowerCase().includes(q)),
        )
      : sideColumns;
    // 时间列与主键排前，更方便拼增量窗口条件
    return [...list].sort((a, b) => {
      const aScore = (a.isTemporal ? 0 : 2) + (a.isPK ? 0 : 1);
      const bScore = (b.isTemporal ? 0 : 2) + (b.isPK ? 0 : 1);
      if (aScore !== bScore) return aScore - bScore;
      return a.actualName.localeCompare(b.actualName);
    });
  }, [sideColumns, colSearch]);

  // PG/Kingbase/Oracle 未加引号的混合大小写列名实时告警
  const unquotedIssues = useMemo(
    () => detectUnquotedMixedCaseColumns(value, columns, dialectMeta, side),
    [value, columns, dialectMeta, side],
  );

  const insertQuotedColumn = (colName: string) => {
    const quoted = quoteIdentForDialect(colName, dialectMeta);
    const el = inputRef.current;
    if (el && typeof el.selectionStart === 'number') {
      const start = el.selectionStart;
      const end = el.selectionEnd ?? start;
      const before = value.slice(0, start);
      const after = value.slice(end);
      const sepBefore = before.length > 0 && !/[\s(]$/.test(before) ? ' ' : '';
      const next = `${before}${sepBefore}${quoted}${after}`;
      onChange(next);
      setColMenuOpen(false);
      requestAnimationFrame(() => {
        el.focus();
        const pos = before.length + sepBefore.length + quoted.length;
        el.setSelectionRange(pos, pos);
      });
      return;
    }
    const next = value.trim() ? `${value.trim()} ${quoted}` : quoted;
    onChange(next);
    setColMenuOpen(false);
  };

  const openBuilder = () => {
    setColMenuOpen(false);
    if (conds.length === 0) {
      const preferred =
        sideColumns.find((c) => c.isTemporal)?.actualName ??
        sideColumns[0]?.actualName ??
        '';
      setConds([{ column: preferred, op: '>=', value: '{{since}}' }]);
    }
    setBuilderOpen((v) => !v);
  };

  const applyBuilder = () => {
    const parts: string[] = [];
    for (const c of conds) {
      const colName = c.column.trim();
      if (!colName) continue;
      const qCol = quoteIdentForDialect(colName, dialectMeta);
      if (c.op === 'IS NULL' || c.op === 'IS NOT NULL') {
        parts.push(`${qCol} ${c.op}`);
        continue;
      }
      const colMeta = sideColumns.find((x) => x.actualName.toLowerCase() === colName.toLowerCase());
      const rawVal = c.value.trim();
      if (c.op === 'IN') {
        const items = rawVal
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean)
          .map((item) => {
            if (/^'.*'$/.test(item)) return item;
            if (isNumericDataType(colMeta?.dataType) && /^-?\d+(\.\d+)?$/.test(item)) return item;
            return `'${item.replace(/'/g, "''")}'`;
          });
        if (items.length > 0) {
          parts.push(`${qCol} IN (${items.join(', ')})`);
        }
        continue;
      }
      if (/^'.*'$/.test(rawVal)) {
        parts.push(`${qCol} ${c.op} ${rawVal}`);
      } else if (isNumericDataType(colMeta?.dataType) && /^-?\d+(\.\d+)?$/.test(rawVal)) {
        parts.push(`${qCol} ${c.op} ${rawVal}`);
      } else {
        parts.push(`${qCol} ${c.op} '${rawVal.replace(/'/g, "''")}'`);
      }
    }
    if (parts.length > 0) {
      onChange(parts.join(` ${builderLogic} `));
    }
    setBuilderOpen(false);
  };

  const hasValidationError = Boolean(validation?.checked && !validation.valid);
  const hasValidationOK = Boolean(validation?.checked && validation.valid);

  return (
    <div ref={rootRef} className="relative w-full space-y-0.5">
      <div
        className={`flex items-center rounded border bg-[var(--bg-input)] transition-colors ${
          disabled ? 'opacity-45' : ''
        } ${
          hasValidationError
            ? 'border-red-500/70'
            : unquotedIssues.length > 0
              ? 'border-amber-500/70'
              : hasValidationOK
                ? 'border-emerald-500/55'
                : 'border-[var(--border-subtle)] focus-within:border-[var(--accent-primary)]'
        }`}
      >
        <input
          ref={inputRef}
          type="text"
          disabled={disabled}
          aria-label={ariaLabel}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          title={value || placeholder || ''}
          placeholder={placeholder}
          className="flex-1 min-w-0 px-2 py-1 bg-transparent outline-none font-mono-code text-[11px]"
        />

        {!disabled && (
          <div className="flex items-center pr-1 gap-0.5 shrink-0">
            {sideColumns.length > 0 && (
              <button
                type="button"
                tabIndex={-1}
                onClick={() => {
                  setBuilderOpen(false);
                  setColMenuOpen((v) => !v);
                }}
                title="插入当前表列名（自动按方言补齐引号）"
                className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                <Columns3 className="w-3 h-3" />
              </button>
            )}
            <button
              type="button"
              tabIndex={-1}
              onClick={openBuilder}
              title="打开简易可视化 WHERE 条件构造器"
              className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <Wand2 className="w-3 h-3" />
            </button>
            {onValidate && value.trim() !== '' && (
              <button
                type="button"
                tabIndex={-1}
                disabled={validating}
                onClick={onValidate}
                title="在真实连接上 0 行预检此 WHERE 语法、列名与引号"
                className="p-0.5 rounded text-[var(--text-muted)] hover:text-emerald-400 hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
              >
                {validating ? (
                  <Loader2 className="w-3 h-3 animate-spin" />
                ) : (
                  <Play className="w-3 h-3" />
                )}
              </button>
            )}
          </div>
        )}
      </div>

      {/* PG/Kingbase/Oracle 未加引号混合大小写实时标黄提示 + 一键补齐 */}
      {!disabled && unquotedIssues.length > 0 && (
        <div className="flex items-center justify-between gap-1 px-1.5 py-0.5 rounded bg-amber-500/12 border border-amber-500/35 text-[10px] text-amber-300">
          <span className="truncate inline-flex items-center gap-1" title={`未加引号将被方言折叠大小写: ${unquotedIssues.map((i) => i.raw).join(', ')}`}>
            <AlertTriangle className="w-2.5 h-2.5 shrink-0" />
            未引混合大小写列: {Array.from(new Set(unquotedIssues.map((i) => i.raw))).join(', ')}
          </span>
          <button
            type="button"
            onClick={() => onChange(autoQuoteWhereColumns(value, columns, dialectMeta, side))}
            className="shrink-0 inline-flex items-center gap-0.5 px-1 py-0.2 rounded bg-amber-500/25 hover:bg-amber-500/40 text-amber-100 cursor-pointer"
          >
            <Sparkles className="w-2.5 h-2.5" /> 补引号
          </button>
        </div>
      )}

      {/* 真库预检结果反馈条 */}
      {validation?.checked && (
        <div
          className={`flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] ${
            validation.valid
              ? 'bg-emerald-500/12 text-emerald-300'
              : 'bg-red-500/12 text-red-300'
          }`}
          title={validation.error || validation.sql || ''}
        >
          {validation.valid ? (
            <>
              <CheckCircle2 className="w-2.5 h-2.5 shrink-0" />
              <span className="truncate">
                通过 ({validation.duration_ms}ms)
                {typeof validation.matched_rows === 'number' ? ` · 命中 ${validation.matched_rows} 行` : ''}
              </span>
            </>
          ) : (
            <>
              <XCircle className="w-2.5 h-2.5 shrink-0" />
              <span className="truncate">{validation.error}</span>
            </>
          )}
        </div>
      )}

      {/* 列名联想下拉菜单（通过 FloatingPopover 脱离表格 overflow 裁切） */}
      <FloatingPopover
        open={colMenuOpen && sideColumns.length > 0}
        anchorRef={rootRef}
        onClose={() => setColMenuOpen(false)}
        width={256}
        estimatedHeight={260}
      >
        <div className="rounded-md border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl overflow-hidden text-[11px]">
          <div className="p-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 space-y-1">
            <input
              autoFocus
              value={colSearch}
              onChange={(e) => setColSearch(e.target.value)}
              placeholder="搜索列名插入（自动方言引号）..."
              className="w-full px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
            />
            <div className="flex flex-wrap items-center gap-1 text-[9px]">
              <button
                type="button"
                onClick={() => {
                  onChange(value ? `${value} '{{since}}'` : `'{{since}}'`);
                  setColMenuOpen(false);
                }}
                className="px-1 py-0.2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] font-mono-code cursor-pointer"
              >
                + {'{{since}}'}
              </button>
              <button
                type="button"
                onClick={() => {
                  onChange(value ? `${value} '{{last_sync_at}}'` : `'{{last_sync_at}}'`);
                  setColMenuOpen(false);
                }}
                className="px-1 py-0.2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] font-mono-code cursor-pointer"
              >
                + {'{{last_sync_at}}'}
              </button>
            </div>
          </div>
          <div className="max-h-56 overflow-y-auto divide-y divide-[var(--border-subtle)]/35">
            {filteredCols.map((c) => {
              const quoted = quoteIdentForDialect(c.actualName, dialectMeta);
              return (
                <button
                  key={c.actualName}
                  type="button"
                  onClick={() => insertQuotedColumn(c.actualName)}
                  className="w-full px-2 py-1 text-left flex items-center justify-between gap-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <span className="font-mono-code truncate">
                    {quoted}
                    {c.isTemporal && (
                      <span className="ml-1 px-1 rounded bg-sky-500/18 text-sky-300 font-sans text-[9px]">
                        时间
                      </span>
                    )}
                  </span>
                  {c.dataType && (
                    <span className="text-[9px] text-[var(--text-muted)] font-mono-code truncate max-w-[70px] shrink-0">
                      {c.dataType}
                    </span>
                  )}
                </button>
              );
            })}
          </div>
        </div>
      </FloatingPopover>

      {/* P1 简易可视化 WHERE 条件构造器 Popover（通过 FloatingPopover 脱离表格 overflow 裁切） */}
      <FloatingPopover
        open={builderOpen}
        anchorRef={rootRef}
        onClose={() => setBuilderOpen(false)}
        width={430}
        estimatedHeight={280}
      >
        <div className="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl p-2.5 space-y-2 text-[11px]">
          <div className="flex items-center justify-between gap-2 border-b border-[var(--border-subtle)] pb-1.5">
            <span className="font-medium text-[var(--text-primary)] inline-flex items-center gap-1">
              <Wand2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              可视化 WHERE 构造器
              {dialectMeta?.dialect && (
                <span className="text-[10px] font-mono-code text-[var(--text-muted)]">
                  ({dialectMeta.dialect})
                </span>
              )}
            </span>
            <div className="flex items-center gap-1 text-[10px]">
              <span className="text-[var(--text-muted)]">组合:</span>
              <select
                value={builderLogic}
                onChange={(e) => setBuilderLogic(e.target.value as 'AND' | 'OR')}
                className="px-1 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
              >
                <option value="AND">AND（全部满足）</option>
                <option value="OR">OR（任一满足）</option>
              </select>
            </div>
          </div>

          <div className="space-y-1.5 max-h-48 overflow-y-auto">
            {conds.map((c, idx) => {
              const opMeta = BUILDER_OPS.find((o) => o.value === c.op) ?? BUILDER_OPS[0]!;
              return (
                <div key={idx} className="space-y-1 p-1.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)]/70">
                  <div className="grid grid-cols-12 gap-1 items-center">
                    {sideColumns.length > 0 ? (
                      <select
                        value={c.column}
                        onChange={(e) =>
                          setConds(conds.map((it, i) => (i === idx ? { ...it, column: e.target.value } : it)))
                        }
                        className="col-span-4 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                      >
                        <option value="">-- 选列 --</option>
                        {sideColumns.map((sc) => (
                          <option key={sc.actualName} value={sc.actualName}>
                            {sc.actualName} {sc.dataType ? `(${sc.dataType})` : ''}
                          </option>
                        ))}
                      </select>
                    ) : (
                      <input
                        value={c.column}
                        onChange={(e) =>
                          setConds(conds.map((it, i) => (i === idx ? { ...it, column: e.target.value } : it)))
                        }
                        placeholder="列名"
                        className="col-span-4 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                      />
                    )}

                    <select
                      value={c.op}
                      onChange={(e) =>
                        setConds(
                          conds.map((it, i) =>
                            i === idx ? { ...it, op: e.target.value as BuilderCond['op'] } : it,
                          ),
                        )
                      }
                      className="col-span-3 px-1 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
                    >
                      {BUILDER_OPS.map((op) => (
                        <option key={op.value} value={op.value}>
                          {op.label}
                        </option>
                      ))}
                    </select>

                    <input
                      disabled={!opMeta.needValue}
                      value={c.value}
                      onChange={(e) =>
                        setConds(conds.map((it, i) => (i === idx ? { ...it, value: e.target.value } : it)))
                      }
                      placeholder={c.op === 'IN' ? '逗号分隔多值' : '值或 {{since}}'}
                      className="col-span-4 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px] disabled:opacity-40"
                    />

                    <button
                      type="button"
                      onClick={() => setConds(conds.filter((_, i) => i !== idx))}
                      className="col-span-1 flex justify-center text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                    >
                      <Trash2 className="w-3 h-3" />
                    </button>
                  </div>
                  {opMeta.needValue && (
                    <div className="flex items-center gap-1 text-[9px] text-[var(--text-muted)]">
                      <span>快捷值:</span>
                      {[
                        ['{{since}}', '{{since}}'],
                        ['{{last_sync_at}}', '{{last_sync_at}}'],
                        ['今日零点', formatTodayStart()],
                      ].map(([label, val]) => (
                        <button
                          key={label}
                          type="button"
                          onClick={() =>
                            setConds(conds.map((it, i) => (i === idx ? { ...it, value: val! } : it)))
                          }
                          className="px-1 py-0.2 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] font-mono-code cursor-pointer"
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              );
            })}
          </div>

          <div className="flex items-center justify-between pt-1 border-t border-[var(--border-subtle)]">
            <button
              type="button"
              onClick={() =>
                setConds([
                  ...conds,
                  { column: sideColumns[0]?.actualName ?? '', op: '=', value: '' },
                ])
              }
              className="inline-flex items-center gap-0.5 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
            >
              <Plus className="w-3 h-3" /> 添加条件
            </button>
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={() => setBuilderOpen(false)}
                className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                onClick={applyBuilder}
                className="px-2.5 py-0.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[10px] font-medium cursor-pointer"
              >
                生成带引号 WHERE
              </button>
            </div>
          </div>
        </div>
      </FloatingPopover>
    </div>
  );
}
