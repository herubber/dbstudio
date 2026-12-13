import { useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, Check, ChevronDown, KeyRound, Search, Sparkles, X } from 'lucide-react';
import type { CompareColumnMeta } from '@/shared/api/types';
import { closestColumnSuggestion } from '@/features/compare/dialectWhereUtils';

export interface ColumnTagValidation {
  value: string;
  status: 'ok' | 'warning' | 'error';
  reason?: string;
  suggestion?: string | null;
}

interface ColumnTagPickerProps {
  mode: 'ignore_columns' | 'match_keys';
  value: string[];
  onChange: (next: string[]) => void;
  /** 该表双端列元数据（未连库或未知表时为空数组，自动降级为自由输入模式） */
  columns?: CompareColumnMeta[];
  /** 表默认主键列（用于 match_keys 占位提示与 ignore_columns 防呆） */
  primaryKey?: string[];
  /** ignore_columns 模式时传入当前生效的匹配键（自定义 match_keys 优先，否则默认 PK），自动置灰禁选 */
  protectedMatchKeys?: string[];
  disabled?: boolean;
  placeholder?: string;
  ariaLabel?: string;
}

/**
 * 通用列名可搜索下拉多选 + 手动输入/逗号粘贴防呆控件：
 * - 优先展示双端公共列交集；
 * - match_keys 模式：默认 PK 置顶标徽章，单端列置灰禁选，无主键时橙色提示；
 * - ignore_columns 模式：生效匹配键/PK 自动置灰禁选并提示不可忽略；
 * - 手输/粘贴/JSON 导入即时做不区分大小写归一化与去重，拼错或单端列标红/标黄并附近似列名一键替换。
 */
export function ColumnTagPicker({
  mode,
  value,
  onChange,
  columns = [],
  primaryKey = [],
  protectedMatchKeys = [],
  disabled = false,
  placeholder,
  ariaLabel,
}: ColumnTagPickerProps) {
  const rootRef = useRef<HTMLDivElement | null>(null);
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState('');

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    window.addEventListener('mousedown', onDown);
    return () => window.removeEventListener('mousedown', onDown);
  }, [open]);

  const hasMetadata = columns.length > 0;

  const colByLower = useMemo(() => {
    const m = new Map<string, CompareColumnMeta>();
    for (const c of columns) {
      m.set(c.name.toLowerCase(), c);
      if (c.source_name) m.set(c.source_name.toLowerCase(), c);
      if (c.target_name) m.set(c.target_name.toLowerCase(), c);
    }
    return m;
  }, [columns]);

  const commonColNames = useMemo(
    () => columns.filter((c) => c.presence === 'common').map((c) => c.name),
    [columns],
  );

  const effectiveProtectedLower = useMemo(() => {
    const list = protectedMatchKeys.length > 0 ? protectedMatchKeys : primaryKey;
    return new Set(list.map((k) => k.trim().toLowerCase()).filter(Boolean));
  }, [protectedMatchKeys, primaryKey]);

  const pkLowerSet = useMemo(
    () => new Set(primaryKey.map((k) => k.trim().toLowerCase()).filter(Boolean)),
    [primaryKey],
  );

  const selectedLowerSet = useMemo(
    () => new Set(value.map((v) => v.trim().toLowerCase()).filter(Boolean)),
    [value],
  );

  // 对当前每一个已选/已导入 Tag 进行即时防呆校验
  const validatedTags = useMemo<ColumnTagValidation[]>(() => {
    const candidateNames = commonColNames.length > 0 ? commonColNames : columns.map((c) => c.name);
    return value.map((raw) => {
      if (!hasMetadata) {
        return { value: raw, status: 'ok' };
      }
      const low = raw.trim().toLowerCase();
      const meta = colByLower.get(low);
      if (!meta) {
        const sug = closestColumnSuggestion(raw, candidateNames);
        return {
          value: raw,
          status: 'error',
          reason: sug
            ? `列 "${raw}" 不存在（是否指 "${sug}"？）`
            : `列 "${raw}" 在表结构中不存在，执行时将失效或跳过表`,
          suggestion: sug,
        };
      }
      if (mode === 'match_keys') {
        if (meta.presence === 'source_only') {
          return {
            value: raw,
            status: 'error',
            reason: `列 "${meta.name}" 仅源端存在、目标端缺失，无法作为双端匹配键（会导致整表被跳过）`,
          };
        }
        if (meta.presence === 'target_only') {
          return {
            value: raw,
            status: 'error',
            reason: `列 "${meta.name}" 仅目标端存在、源端缺失，无法作为双端匹配键（会导致整表被跳过）`,
          };
        }
        return { value: raw, status: 'ok' };
      }

      // ignore_columns 模式
      if (effectiveProtectedLower.has(low)) {
        return {
          value: raw,
          status: 'warning',
          reason: `列 "${meta.name}" 为当前匹配键/主键，不可忽略（运行时会被自动跳过）`,
        };
      }
      if (meta.presence === 'source_only') {
        return {
          value: raw,
          status: 'warning',
          reason: `列 "${meta.name}" 仅源端存在，默认不参与双端比对，无需额外忽略`,
        };
      }
      if (meta.presence === 'target_only') {
        return {
          value: raw,
          status: 'warning',
          reason: `列 "${meta.name}" 仅目标端存在，默认不参与双端比对，无需额外忽略`,
        };
      }
      return { value: raw, status: 'ok' };
    });
  }, [value, hasMetadata, colByLower, commonColNames, columns, mode, effectiveProtectedLower]);

  const issueCount = useMemo(
    () => validatedTags.filter((t) => t.status !== 'ok').length,
    [validatedTags],
  );

  // 归一化 + 去重后写入
  const commitTokens = (tokens: string[]) => {
    const next = [...value];
    const seen = new Set(next.map((v) => v.toLowerCase()));
    for (const raw of tokens) {
      const t = raw.trim();
      if (!t) continue;
      const meta = colByLower.get(t.toLowerCase());
      const canonical = meta ? meta.name : t;
      const low = canonical.toLowerCase();
      if (seen.has(low)) continue;
      // 忽略列下拉交互中阻止添加当前匹配键；手输时允许进入以便标黄提醒或直接提示
      seen.add(low);
      next.push(canonical);
    }
    onChange(next);
  };

  const toggleColumn = (col: CompareColumnMeta) => {
    const low = col.name.toLowerCase();
    if (selectedLowerSet.has(low)) {
      onChange(value.filter((v) => v.toLowerCase() !== low));
      return;
    }
    // 防呆拦截：不可选列
    if (mode === 'match_keys' && col.presence !== 'common') return;
    if (mode === 'ignore_columns' && (effectiveProtectedLower.has(low) || col.presence !== 'common')) return;
    onChange([...value, col.name]);
  };

  const replaceTag = (oldVal: string, newVal: string) => {
    const targetLow = newVal.toLowerCase();
    const next: string[] = [];
    const seen = new Set<string>();
    for (const v of value) {
      const item = v === oldVal ? newVal : v;
      const low = item.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        next.push(item);
      }
    }
    if (!seen.has(targetLow)) next.push(newVal);
    onChange(next);
  };

  const removeTag = (val: string) => {
    onChange(value.filter((v) => v !== val));
  };

  // 下拉候选项排序：公共列在前（match_keys 下主键置顶），单端列置底灰显
  const sortedOptions = useMemo(() => {
    const q = draft.trim().toLowerCase();
    const list = columns.filter((c) => {
      if (!q) return true;
      return (
        c.name.toLowerCase().includes(q) ||
        (c.data_type && c.data_type.toLowerCase().includes(q))
      );
    });
    return [...list].sort((a, b) => {
      const aCommon = a.presence === 'common' ? 0 : 1;
      const bCommon = b.presence === 'common' ? 0 : 1;
      if (aCommon !== bCommon) return aCommon - bCommon;
      if (mode === 'match_keys') {
        const aPK = a.is_primary_key || pkLowerSet.has(a.name.toLowerCase()) ? 0 : 1;
        const bPK = b.is_primary_key || pkLowerSet.has(b.name.toLowerCase()) ? 0 : 1;
        if (aPK !== bPK) return aPK - bPK;
      }
      return a.name.localeCompare(b.name);
    });
  }, [columns, draft, mode, pkLowerSet]);

  const effectivePlaceholder = useMemo(() => {
    if (placeholder) return placeholder;
    if (mode === 'match_keys') {
      if (primaryKey.length > 0) return `默认 PK: ${primaryKey.join(', ')}`;
      if (hasMetadata) return '⚠ 无主键，请选业务键';
      return '默认 PK';
    }
    return '选择或粘贴忽略列...';
  }, [placeholder, mode, primaryKey, hasMetadata]);

  const noPKAlert = mode === 'match_keys' && hasMetadata && primaryKey.length === 0 && value.length === 0;

  return (
    <div ref={rootRef} className="relative w-full">
      <div
        onClick={() => {
          if (!disabled) setOpen(true);
        }}
        className={`min-h-[26px] flex flex-wrap items-center gap-1 px-1.5 py-0.5 rounded border bg-[var(--bg-input)] text-[11px] transition-colors ${
          disabled ? 'opacity-45 pointer-events-none' : 'cursor-text'
        } ${
          issueCount > 0
            ? 'border-red-500/60'
            : noPKAlert
              ? 'border-amber-500/65'
              : open
                ? 'border-[var(--accent-primary)]'
                : 'border-[var(--border-subtle)]'
        }`}
      >
        {validatedTags.map((tag) => {
          const tagCls =
            tag.status === 'error'
              ? 'bg-red-500/20 text-red-300 border-red-500/45'
              : tag.status === 'warning'
                ? 'bg-amber-500/18 text-amber-300 border-amber-500/45'
                : mode === 'match_keys'
                  ? 'bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] border-[var(--accent-primary)]/35'
                  : 'bg-[var(--bg-elevated)] text-[var(--text-primary)] border-[var(--border-subtle)]';
          return (
            <span
              key={tag.value}
              title={tag.reason || tag.value}
              className={`inline-flex items-center gap-0.5 px-1 py-0.2 rounded border font-mono-code text-[10px] leading-tight max-w-full ${tagCls}`}
            >
              {tag.status !== 'ok' && <AlertTriangle className="w-2.5 h-2.5 shrink-0" />}
              <span className="truncate max-w-[110px]">{tag.value}</span>
              {tag.suggestion && (
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    replaceTag(tag.value, tag.suggestion!);
                  }}
                  title={`点击一键更正为 "${tag.suggestion}"`}
                  className="ml-0.5 px-0.5 rounded bg-emerald-500/25 text-emerald-200 hover:bg-emerald-500/40 font-sans text-[9px] cursor-pointer"
                >
                  →{tag.suggestion}
                </button>
              )}
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  removeTag(tag.value);
                }}
                aria-label={`移除列 ${tag.value}`}
                className="hover:text-white cursor-pointer shrink-0"
              >
                <X className="w-2.5 h-2.5" />
              </button>
            </span>
          );
        })}

        <input
          type="text"
          disabled={disabled}
          aria-label={ariaLabel}
          value={draft}
          onFocus={() => setOpen(true)}
          onChange={(e) => {
            const raw = e.target.value;
            // 支持逗号/中文逗号/分号直接切分提交为 Tag
            if (/[,，;\n]/.test(raw)) {
              const parts = raw.split(/[,，;\n]+/);
              const tail = parts.pop() ?? '';
              commitTokens(parts);
              setDraft(tail);
            } else {
              setDraft(raw);
            }
            setOpen(true);
          }}
          onPaste={(e) => {
            const pasted = e.clipboardData.getData('text');
            if (/[,，;\n\t]/.test(pasted)) {
              e.preventDefault();
              commitTokens(pasted.split(/[,，;\n\t]+/));
              setDraft('');
            }
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && draft.trim()) {
              e.preventDefault();
              commitTokens([draft]);
              setDraft('');
            } else if (e.key === 'Backspace' && !draft && value.length > 0) {
              onChange(value.slice(0, -1));
            } else if (e.key === 'Escape') {
              setOpen(false);
            }
          }}
          placeholder={value.length === 0 ? effectivePlaceholder : ''}
          className={`flex-1 min-w-[48px] bg-transparent outline-none font-mono-code text-[11px] ${
            noPKAlert ? 'placeholder:text-amber-400' : 'placeholder:text-[var(--text-muted)]'
          }`}
        />

        <button
          type="button"
          tabIndex={-1}
          disabled={disabled}
          onClick={(e) => {
            e.stopPropagation();
            setOpen((v) => !v);
          }}
          className="text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
          title="展开列元数据多选下拉"
        >
          <ChevronDown className="w-3 h-3" />
        </button>
      </div>

      {/* 下拉多选面板 */}
      {open && !disabled && (
        <div className="absolute left-0 top-full mt-1 z-50 w-64 max-w-[320px] rounded-md border border-[var(--border-subtle)] bg-[var(--bg-surface)] shadow-xl overflow-hidden text-[11px]">
          <div className="px-2 py-1 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 flex items-center justify-between gap-1 text-[10px] text-[var(--text-muted)]">
            <span className="inline-flex items-center gap-1">
              <Search className="w-2.5 h-2.5" />
              {hasMetadata
                ? mode === 'match_keys'
                  ? `匹配键多选 (${commonColNames.length} 公共列)`
                  : `忽略列多选 (${commonColNames.length} 公共列)`
                : '元数据未就绪（可直接输入逗号分隔列名）'}
            </span>
            {value.length > 0 && (
              <button
                type="button"
                onClick={() => onChange([])}
                className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
              >
                清空
              </button>
            )}
          </div>

          {/* 异常 Tag 明细摘要与一键清理 */}
          {issueCount > 0 && (
            <div className="px-2 py-1 bg-red-500/10 border-b border-red-500/25 space-y-0.5 text-[10px]">
              {validatedTags
                .filter((t) => t.status !== 'ok')
                .map((t) => (
                  <div key={t.value} className="flex items-center justify-between gap-1 text-red-300">
                    <span className="truncate" title={t.reason}>
                      ⚠ {t.reason}
                    </span>
                    <button
                      type="button"
                      onClick={() => removeTag(t.value)}
                      className="shrink-0 text-[var(--text-muted)] hover:text-white cursor-pointer"
                    >
                      移除
                    </button>
                  </div>
                ))}
            </div>
          )}

          {hasMetadata ? (
            <div className="max-h-52 overflow-y-auto divide-y divide-[var(--border-subtle)]/35">
              {sortedOptions.length === 0 ? (
                <div className="px-2.5 py-3 text-center text-[var(--text-muted)] text-[10px]">
                  无匹配列名（按 Enter 可手动添加）
                </div>
              ) : (
                sortedOptions.map((col) => {
                  const low = col.name.toLowerCase();
                  const checked = selectedLowerSet.has(low);
                  const isPK = col.is_primary_key || pkLowerSet.has(low);
                  const isProtectedKey = mode === 'ignore_columns' && effectiveProtectedLower.has(low);
                  const isSingleSide = col.presence !== 'common';
                  const blocked = isProtectedKey || isSingleSide;
                  const blockTip = isProtectedKey
                    ? '当前匹配键/主键不可忽略'
                    : col.presence === 'source_only'
                      ? '仅源端存在，非双端公共列'
                      : col.presence === 'target_only'
                        ? '仅目标端存在，非双端公共列'
                        : '';

                  return (
                    <button
                      key={`${col.presence}-${col.name}`}
                      type="button"
                      disabled={blocked && !checked}
                      title={blockTip || `${col.name} (${col.data_type || 'unknown'})`}
                      onClick={() => toggleColumn(col)}
                      className={`w-full px-2 py-1 text-left flex items-center justify-between gap-1.5 transition-colors ${
                        blocked && !checked
                          ? 'opacity-45 cursor-not-allowed bg-[var(--bg-canvas)]/40'
                          : checked
                            ? 'bg-[var(--accent-primary)]/14 text-[var(--text-primary)] cursor-pointer'
                            : 'hover:bg-[var(--bg-hover)] cursor-pointer'
                      }`}
                    >
                      <div className="min-w-0 flex items-center gap-1.5">
                        <span
                          className={`w-3.5 h-3.5 rounded border flex items-center justify-center shrink-0 ${
                            checked
                              ? 'bg-[var(--accent-primary)] border-[var(--accent-primary)] text-white'
                              : 'border-[var(--border-subtle)]'
                          }`}
                        >
                          {checked && <Check className="w-2.5 h-2.5" />}
                        </span>
                        <span className="font-mono-code truncate">{col.name}</span>
                        {isPK && (
                          <span className="inline-flex items-center gap-0.5 px-1 rounded bg-sky-500/20 text-sky-300 text-[9px] shrink-0">
                            <KeyRound className="w-2 h-2" /> PK
                          </span>
                        )}
                        {isProtectedKey && (
                          <span className="px-1 rounded bg-amber-500/18 text-amber-300 text-[9px] shrink-0">
                            匹配键禁选
                          </span>
                        )}
                        {col.presence === 'source_only' && (
                          <span className="px-1 rounded bg-red-500/18 text-red-300 text-[9px] shrink-0">
                            仅源端
                          </span>
                        )}
                        {col.presence === 'target_only' && (
                          <span className="px-1 rounded bg-purple-500/18 text-purple-300 text-[9px] shrink-0">
                            仅目标端
                          </span>
                        )}
                      </div>
                      {col.data_type && (
                        <span className="text-[9px] text-[var(--text-muted)] font-mono-code truncate max-w-[72px] shrink-0">
                          {col.data_type}
                        </span>
                      )}
                    </button>
                  );
                })
              )}
            </div>
          ) : (
            <div className="px-2.5 py-2.5 text-[10px] text-[var(--text-muted)] space-y-1">
              <div>支持直接键入列名后按 Enter，或粘贴逗号分隔列名。</div>
              {draft.trim() && (
                <button
                  type="button"
                  onClick={() => {
                    commitTokens([draft]);
                    setDraft('');
                  }}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] cursor-pointer"
                >
                  <Sparkles className="w-2.5 h-2.5" /> 添加 “{draft.trim()}”
                </button>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
