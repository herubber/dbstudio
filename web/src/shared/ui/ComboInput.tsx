import { useEffect, useMemo, useRef, useState } from 'react';
import { ChevronDown, Loader2, RefreshCw, X } from 'lucide-react';

export interface ComboOption {
  value: string;
  label?: string;
  sublabel?: string;
  badge?: string;
}

interface ComboInputProps {
  value: string;
  onChange: (value: string) => void;
  options: ComboOption[];
  placeholder?: string;
  loading?: boolean;
  disabled?: boolean;
  onRefresh?: () => void;
  allowCustom?: boolean;
  emptyText?: string;
  className?: string;
  inputClassName?: string;
  ariaLabel?: string;
}

/**
 * 100% 离线通用可输入可下拉组合框：
 * - 聚焦或点击展开即展示全量候选项，仅在主动键入时进行模糊过滤，方便快速切换库/模式/表/列；
 * - 支持键盘 ↑/↓/Enter/Escape 导航；支持自定义新值（如复制重命名表）与一键刷新元数据。
 */
export function ComboInput({
  value,
  onChange,
  options,
  placeholder,
  loading = false,
  disabled = false,
  onRefresh,
  allowCustom = true,
  emptyText = '暂无候选项（可直接手动输入）',
  className = '',
  inputClassName = '',
  ariaLabel,
}: ComboInputProps) {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const [open, setOpen] = useState(false);
  const [typingFilter, setTypingFilter] = useState(false);
  const [highlightIdx, setHighlightIdx] = useState(0);

  useEffect(() => {
    if (!open) return;
    const handleOutside = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false);
        setTypingFilter(false);
      }
    };
    window.addEventListener('mousedown', handleOutside);
    return () => window.removeEventListener('mousedown', handleOutside);
  }, [open]);

  const filtered = useMemo(() => {
    if (!typingFilter) return options;
    const q = value.trim().toLowerCase();
    if (!q) return options;
    return options.filter(
      (opt) =>
        opt.value.toLowerCase().includes(q) ||
        (opt.label && opt.label.toLowerCase().includes(q)) ||
        (opt.sublabel && opt.sublabel.toLowerCase().includes(q)),
    );
  }, [options, typingFilter, value]);

  useEffect(() => {
    setHighlightIdx(0);
  }, [filtered.length, open]);

  const commitOption = (optVal: string) => {
    onChange(optVal);
    setOpen(false);
    setTypingFilter(false);
  };

  return (
    <div ref={containerRef} className={`relative ${className}`}>
      <div className="relative flex items-center">
        <input
          type="text"
          value={value}
          disabled={disabled}
          aria-label={ariaLabel}
          placeholder={placeholder}
          onFocus={() => {
            if (!disabled) {
              setOpen(true);
              setTypingFilter(false);
            }
          }}
          onChange={(e) => {
            onChange(e.target.value);
            setOpen(true);
            setTypingFilter(true);
          }}
          onKeyDown={(e) => {
            if (e.key === 'ArrowDown') {
              e.preventDefault();
              setOpen(true);
              setHighlightIdx((i) => (filtered.length === 0 ? 0 : (i + 1) % filtered.length));
            } else if (e.key === 'ArrowUp') {
              e.preventDefault();
              setOpen(true);
              setHighlightIdx((i) =>
                filtered.length === 0 ? 0 : (i - 1 + filtered.length) % filtered.length,
              );
            } else if (e.key === 'Enter' && open && filtered[highlightIdx]) {
              e.preventDefault();
              commitOption(filtered[highlightIdx]!.value);
            } else if (e.key === 'Escape') {
              setOpen(false);
              setTypingFilter(false);
            }
          }}
          className={`w-full pl-2.5 pr-12 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:border-[var(--accent-primary)] focus:outline-none font-mono-code text-xs disabled:opacity-50 ${inputClassName}`}
        />
        <div className="absolute right-1 flex items-center gap-0.5">
          {value && !disabled && (
            <button
              type="button"
              tabIndex={-1}
              onClick={() => {
                onChange('');
                setTypingFilter(false);
              }}
              title="清空"
              className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <X className="w-3 h-3" />
            </button>
          )}
          {onRefresh && !disabled && (
            <button
              type="button"
              tabIndex={-1}
              onClick={() => onRefresh()}
              title="刷新候选列表"
              className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <RefreshCw className={`w-3 h-3 ${loading ? 'animate-spin text-[var(--accent-primary)]' : ''}`} />
            </button>
          )}
          <button
            type="button"
            tabIndex={-1}
            disabled={disabled}
            onClick={() => {
              setOpen((o) => !o);
              setTypingFilter(false);
            }}
            className="p-0.5 rounded text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            {loading && !onRefresh ? (
              <Loader2 className="w-3 h-3 animate-spin text-[var(--accent-primary)]" />
            ) : (
              <ChevronDown className={`w-3.5 h-3.5 transition-transform ${open ? 'rotate-180' : ''}`} />
            )}
          </button>
        </div>
      </div>

      {open && !disabled && (
        <div className="absolute left-0 right-0 mt-1 z-50 rounded-md border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-xl overflow-hidden">
          <div className="max-h-52 overflow-y-auto py-1">
            {loading && options.length === 0 ? (
              <div className="px-2.5 py-2 text-[11px] text-[var(--text-muted)] flex items-center gap-1.5">
                <Loader2 className="w-3 h-3 animate-spin" /> 正在拉取元数据...
              </div>
            ) : filtered.length === 0 ? (
              <div className="px-2.5 py-2 text-[11px] text-[var(--text-muted)]">
                {allowCustom && value.trim()
                  ? `未找到匹配项，将直接使用自定义值「${value.trim()}」`
                  : emptyText}
              </div>
            ) : (
              filtered.map((opt, idx) => {
                const isSelected = opt.value === value;
                const isHighlighted = idx === highlightIdx;
                return (
                  <button
                    key={`${opt.value}-${idx}`}
                    type="button"
                    onMouseEnter={() => setHighlightIdx(idx)}
                    onMouseDown={(e) => {
                      e.preventDefault();
                      commitOption(opt.value);
                    }}
                    className={`w-full text-left px-2.5 py-1.5 flex items-center gap-2 text-xs cursor-pointer ${
                      isHighlighted
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)]'
                        : isSelected
                          ? 'bg-[var(--bg-hover)] text-[var(--accent-primary)] font-medium'
                          : 'text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    <span className="font-mono-code truncate">{opt.label ?? opt.value}</span>
                    {opt.badge && (
                      <span className="px-1 py-0.2 rounded text-[10px] bg-[var(--bg-elevated)] text-[var(--text-secondary)] border border-[var(--border-subtle)] shrink-0">
                        {opt.badge}
                      </span>
                    )}
                    {opt.sublabel && (
                      <span className="ml-auto text-[10px] text-[var(--text-muted)] truncate max-w-[45%]">
                        {opt.sublabel}
                      </span>
                    )}
                  </button>
                );
              })
            )}
          </div>
          {options.length > 0 && (
            <div className="px-2.5 py-1 border-t border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[10px] text-[var(--text-muted)] flex items-center justify-between">
              <span>共 {options.length} 项{typingFilter && value.trim() ? `，命中 ${filtered.length} 项` : ''}</span>
              <span>↑↓ 选择 · Enter 确认</span>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
