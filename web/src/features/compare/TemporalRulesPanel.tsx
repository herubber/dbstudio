import { useMemo } from 'react';
import { AlertTriangle, Clock, Plus, Trash2 } from 'lucide-react';
import type {
  CompareOptions,
  CompareTableMeta,
  TemporalColumnRule,
} from '@/shared/api/types';
import { ComboInput, type ComboOption } from '@/shared/ui/ComboInput';

interface TemporalRulesPanelProps {
  options: CompareOptions;
  onOptionsChange: (next: CompareOptions) => void;
  availableTables: string[];
  tableMetas?: CompareTableMeta[];
}

const OFFSET_PRESETS: Array<{ mins: number; label: string }> = [
  { mins: 0, label: '0 (无偏移)' },
  { mins: -480, label: '-8h (-480m)' },
  { mins: 480, label: '+8h (+480m)' },
  { mins: -300, label: '-5h (-300m)' },
  { mins: 60, label: '+1h (+60m)' },
];

const TOLERANCE_PRESETS: Array<{ sec: number; label: string }> = [
  { sec: 0, label: '0 (严格)' },
  { sec: 1, label: '±1秒' },
  { sec: 5, label: '±5秒' },
  { sec: 60, label: '±1分钟' },
  { sec: 300, label: '±5分钟' },
];

const SENTINEL_PRESETS = ['0001-01-01', '1900-01-01', '1970-01-01'];

function parseSentinelCSV(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(/[,，;\s]+/)) {
    const t = part.trim();
    if (t && !seen.has(t)) {
      seen.add(t);
      out.push(t);
    }
  }
  return out;
}

/**
 * 通用比对语义与灵活时间规则面板：
 * - 上半区：全局统一设置（精度 / 时区模式 / 固定偏移 / 误差范围 / 文本消噪）；
 * - 下半区：单表 / 单列精细时间规则覆盖（留空字段自动继承全局，支持 * 通配与元数据下拉联想）。
 */
export function TemporalRulesPanel({
  options,
  onOptionsChange,
  availableTables,
  tableMetas = [],
}: TemporalRulesPanelProps) {
  const overrides = options.temporal_overrides ?? [];

  const metaByLower = useMemo(() => {
    const m = new Map<string, CompareTableMeta>();
    for (const tb of tableMetas) {
      m.set(tb.table.toLowerCase(), tb);
    }
    return m;
  }, [tableMetas]);

  const tableOptions = useMemo<ComboOption[]>(() => {
    const seen = new Set<string>();
    const list: ComboOption[] = [{ value: '*', label: '* (全部表)' }];
    for (const t of availableTables) {
      const low = t.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        const meta = metaByLower.get(low);
        list.push({
          value: t,
          sublabel:
            meta && meta.temporal_columns.length > 0
              ? `时间列×${meta.temporal_columns.length}`
              : undefined,
        });
      }
    }
    return list;
  }, [availableTables, metaByLower]);

  // 全部表的时间列高频汇总（当表名为 * 时优先展示时间列）
  const allTemporalCols = useMemo<ComboOption[]>(() => {
    const freq = new Map<string, { name: string; count: number; isTemporal: boolean }>();
    for (const tb of tableMetas) {
      for (const c of tb.columns) {
        if (c.presence !== 'common') continue;
        const low = c.name.toLowerCase();
        const prev = freq.get(low);
        if (prev) {
          prev.count++;
          if (c.is_temporal) prev.isTemporal = true;
        } else {
          freq.set(low, { name: c.name, count: 1, isTemporal: c.is_temporal });
        }
      }
    }
    const sorted = Array.from(freq.values()).sort((a, b) => {
      if (a.isTemporal !== b.isTemporal) return a.isTemporal ? -1 : 1;
      return b.count !== a.count ? b.count - a.count : a.name.localeCompare(b.name);
    });
    return [
      { value: '*', label: '* (全部时间列)' },
      ...sorted.map((it) => ({
        value: it.name,
        badge: it.isTemporal ? '时间' : undefined,
        sublabel: it.count > 1 ? `${it.count}表` : undefined,
      })),
    ];
  }, [tableMetas]);

  const getColumnOptionsForTable = (tableName?: string): ComboOption[] => {
    const t = (tableName ?? '').trim();
    if (!t || t === '*') return allTemporalCols;
    const meta = metaByLower.get(t.toLowerCase());
    if (!meta) return allTemporalCols;
    const sorted = [...meta.columns]
      .filter((c) => c.presence === 'common')
      .sort((a, b) => {
        if (a.is_temporal !== b.is_temporal) return a.is_temporal ? -1 : 1;
        return a.name.localeCompare(b.name);
      });
    return [
      { value: '*', label: '* (该表全部时间列)' },
      ...sorted.map((c) => ({
        value: c.name,
        badge: c.is_temporal ? '时间' : undefined,
        sublabel: c.data_type || undefined,
      })),
    ];
  };

  const setOverrides = (next: TemporalColumnRule[]) => {
    onOptionsChange({
      ...options,
      temporal_overrides: next.length > 0 ? next : undefined,
    });
  };

  const updateOverride = (idx: number, patch: Partial<TemporalColumnRule>) => {
    setOverrides(overrides.map((it, i) => (i === idx ? { ...it, ...patch } : it)));
  };

  const addOverride = () => {
    const firstWithTemp = tableMetas.find((t) => t.temporal_columns.length > 0);
    setOverrides([
      ...overrides,
      {
        table: firstWithTemp?.table ?? '*',
        column: firstWithTemp?.temporal_columns[0] ?? '*',
      },
    ]);
  };

  const globalTolSec = options.temporal_tolerance_seconds ?? 0;
  const globalOffsetMin = options.temporal_offset_minutes ?? 0;
  const anyLargeTolerance =
    globalTolSec > 3600 || overrides.some((ov) => (ov.tolerance_seconds ?? 0) > 3600);

  return (
    <div className="space-y-3 text-xs">
      {/* 区块 A：全局统一比对语义与时间规则 */}
      <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-3 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] pb-2">
          <div className="font-semibold text-[var(--text-primary)] inline-flex items-center gap-1.5">
            <Clock className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            全局统一比对语义与时间规则
          </div>
          <label className="inline-flex items-center gap-1.5 cursor-pointer text-[11px]">
            <input
              type="checkbox"
              checked={options.temporal_semantic_equal ?? true}
              onChange={(e) =>
                onOptionsChange({ ...options, temporal_semantic_equal: e.target.checked })
              }
            />
            启用跨库时间语义比对
          </label>
        </div>

        <div className="grid grid-cols-1 md:grid-cols-3 gap-3 text-[11px]">
          <label className="space-y-1">
            <span className="text-[var(--text-secondary)]">时间截断精度（兼容截断与四舍五入）</span>
            <select
              disabled={!(options.temporal_semantic_equal ?? true)}
              value={options.temporal_precision || 'microsecond'}
              onChange={(e) =>
                onOptionsChange({
                  ...options,
                  temporal_precision: e.target.value as CompareOptions['temporal_precision'],
                })
              }
              className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] disabled:opacity-45"
            >
              <option value="microsecond">微秒 6 位 (microsecond · 默认，兼容 7 位 vs 6 位)</option>
              <option value="millisecond">毫秒 3 位 (millisecond)</option>
              <option value="second">秒级 (second · 忽略小数位)</option>
              <option value="exact">严格纳秒精确 (exact)</option>
            </select>
          </label>

          <label className="space-y-1">
            <span className="text-[var(--text-secondary)]">跨库时区比对策略</span>
            <select
              disabled={!(options.temporal_semantic_equal ?? true)}
              value={options.temporal_tz_mode || 'utc_instant'}
              onChange={(e) =>
                onOptionsChange({
                  ...options,
                  temporal_tz_mode: e.target.value as CompareOptions['temporal_tz_mode'],
                  naive_timezone: options.naive_timezone || '+08:00',
                })
              }
              className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] disabled:opacity-45"
            >
              <option value="utc_instant">UTC 绝对瞬间（默认 · 推荐）</option>
              <option value="assume_tz">无时区列按指定时区解释（datetime2 ↔ timestamptz）</option>
              <option value="wall_clock">仅比对本地日历墙钟（忽略时区标签）</option>
            </select>
          </label>

          <label className="space-y-1">
            <span className="text-[var(--text-secondary)]">无时区列假定时区（assume_tz 生效）</span>
            <input
              disabled={
                !(options.temporal_semantic_equal ?? true) ||
                options.temporal_tz_mode !== 'assume_tz'
              }
              value={options.naive_timezone ?? '+08:00'}
              onChange={(e) => onOptionsChange({ ...options, naive_timezone: e.target.value })}
              list="dbstudio-tz-datalist"
              placeholder="+08:00 / UTC / Local / Asia/Shanghai"
              className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code disabled:opacity-45"
            />
            <datalist id="dbstudio-tz-datalist">
              <option value="+08:00" />
              <option value="UTC" />
              <option value="Local" />
              <option value="Asia/Shanghai" />
              <option value="+09:00" />
              <option value="-05:00" />
              <option value="-08:00" />
            </datalist>
          </label>
        </div>

        {/* 固定偏移 + 允许误差范围：|(source + offset) - target| <= tolerance */}
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3 text-[11px] pt-1">
          <div className="space-y-1.5 p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
            <div className="flex items-center justify-between">
              <span className="font-medium text-[var(--text-primary)]">
                固定时间偏移（分钟 · source + offset == target）
              </span>
              <span className="font-mono-code text-[10px] text-[var(--accent-primary)]">
                {globalOffsetMin === 0
                  ? '无偏移'
                  : `${globalOffsetMin > 0 ? '+' : ''}${globalOffsetMin}m (${(globalOffsetMin / 60).toFixed(globalOffsetMin % 60 === 0 ? 0 : 1)}h)`}
              </span>
            </div>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                step={30}
                disabled={!(options.temporal_semantic_equal ?? true)}
                value={globalOffsetMin}
                onChange={(e) =>
                  onOptionsChange({
                    ...options,
                    temporal_offset_minutes: Number(e.target.value) || 0,
                  })
                }
                aria-label="全局固定时间偏移分钟数"
                className="w-28 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
              <div className="flex flex-wrap gap-1">
                {OFFSET_PRESETS.map((p) => (
                  <button
                    key={p.mins}
                    type="button"
                    disabled={!(options.temporal_semantic_equal ?? true)}
                    onClick={() =>
                      onOptionsChange({ ...options, temporal_offset_minutes: p.mins })
                    }
                    className={`px-1.5 py-0.5 rounded border text-[10px] cursor-pointer ${
                      globalOffsetMin === p.mins
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                        : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {p.label}
                  </button>
                ))}
              </div>
            </div>
            <div className="pt-1 flex items-center justify-between gap-2 border-t border-[var(--border-subtle)]/50">
              <label
                className={`inline-flex items-center gap-1.5 text-[11px] cursor-pointer ${
                  globalOffsetMin === 0 ? 'opacity-55' : 'text-[var(--text-primary)]'
                }`}
                title="当某表/某列同时混有「-8h 历史偏移老行」与「0h 正常行（如 0001-01-01Z / 2023-03-24T16:00:00Z）」时，勾选此项可让双离散点同时判等，且绝不吞掉其他时差的真实修改"
              >
                <input
                  type="checkbox"
                  disabled={!(options.temporal_semantic_equal ?? true) || globalOffsetMin === 0}
                  checked={Boolean(options.temporal_allow_zero_offset)}
                  onChange={(e) =>
                    onOptionsChange({ ...options, temporal_allow_zero_offset: e.target.checked })
                  }
                />
                <span>同时兼容 0 偏移（混合正常行与历史偏移行）</span>
              </label>
            </div>
            <div className="text-[10px] text-[var(--text-muted)]">
              适合历史双重时区扣减（如源 `15:51+08` vs 目 `07:51+08` 设 `-480`）。若同库混有正常 `Z` 行请勾选上方「兼容 0 偏移」；仅作用于比对判等，写入改值请去「列级值变换」添加 `time_shift`。
            </div>
          </div>

          <div className="space-y-1.5 p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
            <div className="flex items-center justify-between">
              <span className="font-medium text-[var(--text-primary)]">
                允许误差范围（秒 · |Δt| ≤ tolerance）
              </span>
              <span className="font-mono-code text-[10px] text-[var(--accent-primary)]">
                {globalTolSec === 0 ? '严格 (0s)' : `±${globalTolSec} 秒`}
              </span>
            </div>
            <div className="flex items-center gap-1.5">
              <input
                type="number"
                min={0}
                step={1}
                disabled={!(options.temporal_semantic_equal ?? true)}
                value={globalTolSec}
                onChange={(e) =>
                  onOptionsChange({
                    ...options,
                    temporal_tolerance_seconds: Math.max(0, Math.floor(Number(e.target.value) || 0)),
                  })
                }
                aria-label="全局允许时间误差秒数"
                className="w-28 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
              <div className="flex flex-wrap gap-1">
                {TOLERANCE_PRESETS.map((p) => (
                  <button
                    key={p.sec}
                    type="button"
                    disabled={!(options.temporal_semantic_equal ?? true)}
                    onClick={() =>
                      onOptionsChange({ ...options, temporal_tolerance_seconds: p.sec })
                    }
                    className={`px-1.5 py-0.5 rounded border text-[10px] cursor-pointer ${
                      globalTolSec === p.sec
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                        : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {p.label}
                  </button>
                ))}
              </div>
            </div>
            <div className="text-[10px] text-[var(--text-muted)]">
              适合双写延迟（`GETDATE()` vs `NOW()`）、异步落盘延迟或服务器时钟轻微漂移，可与左侧「固定偏移」叠加使用。
            </div>
          </div>
        </div>

        {/* 大误差范围防呆提醒 */}
        {anyLargeTolerance && (
          <div className="flex items-start gap-1.5 p-2 rounded border border-amber-500/40 bg-amber-500/12 text-[11px] text-amber-300">
            <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
            <span>
              防呆提醒：当前配置的「允许误差范围」大于 1 小时（3600 秒），可能会将误差范围内的真实业务时间修改误判为一致。如果是固定时区偏移（如 8 小时），强烈建议改用「固定时间偏移 (-480m)」并把误差范围调回 0~5 秒！
            </span>
          </div>
        )}

        {/* 哨兵默认空时间等价 NULL（解决 0001-01-01 / 1900-01-01 ↔ NULL 假差异） */}
        <div className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-1.5 text-[11px]">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium text-[var(--text-primary)]">
              哨兵默认时间等价 NULL（如老库 `0001-01-01` ↔ 新库 `NULL`）
            </span>
            <div className="flex flex-wrap items-center gap-1">
              {SENTINEL_PRESETS.map((dt) => {
                const cur = options.temporal_null_sentinels ?? [];
                const active = cur.includes(dt);
                return (
                  <button
                    key={dt}
                    type="button"
                    disabled={!(options.temporal_semantic_equal ?? true)}
                    onClick={() => {
                      const next = active ? cur.filter((x) => x !== dt) : [...cur, dt];
                      onOptionsChange({
                        ...options,
                        temporal_null_sentinels: next.length > 0 ? next : undefined,
                      });
                    }}
                    className={`px-1.5 py-0.5 rounded border font-mono-code text-[10px] cursor-pointer ${
                      active
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                        : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {active ? '✓ ' : '+ '}
                    {dt}
                  </button>
                );
              })}
            </div>
          </div>
          <input
            disabled={!(options.temporal_semantic_equal ?? true)}
            value={(options.temporal_null_sentinels ?? []).join(', ')}
            onChange={(e) => {
              const list = parseSentinelCSV(e.target.value);
              onOptionsChange({
                ...options,
                temporal_null_sentinels: list.length > 0 ? list : undefined,
              });
            }}
            placeholder="自定义哨兵日期前缀（逗号分隔，如 0001-01-01, 1900-01-01；留空不启用）"
            className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-45"
          />
        </div>

        {/* 文本类通用消噪开关 */}
        <div className="flex flex-wrap items-center gap-4 pt-1 border-t border-[var(--border-subtle)]/70 text-[11px] text-[var(--text-secondary)]">
          <label className="inline-flex items-center gap-1.5 cursor-pointer">
            <input
              type="checkbox"
              checked={Boolean(options.treat_empty_as_null)}
              onChange={(e) => onOptionsChange({ ...options, treat_empty_as_null: e.target.checked })}
            />
            空串 &apos;&apos; = NULL
          </label>
          <label className="inline-flex items-center gap-1.5 cursor-pointer">
            <input
              type="checkbox"
              checked={Boolean(options.normalize_line_endings)}
              onChange={(e) => onOptionsChange({ ...options, normalize_line_endings: e.target.checked })}
            />
            忽略 CRLF / LF 换行符差异
          </label>
          <label className="inline-flex items-center gap-1.5 cursor-pointer">
            <input
              type="checkbox"
              checked={Boolean(options.trim_trailing_spaces)}
              onChange={(e) => onOptionsChange({ ...options, trim_trailing_spaces: e.target.checked })}
            />
            忽略字符串末尾空格（CHAR/NCHAR 补空）
          </label>
        </div>
      </div>

      {/* 区块 B：针对单表 / 单列的精细时间规则覆盖 */}
      <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] p-3 space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <div className="font-semibold text-[var(--text-primary)]">
              针对单表 / 单列的时间规则覆盖 ({overrides.length})
            </div>
            <div className="text-[10px] text-[var(--text-muted)]">
              留空字段自动继承上方全局设置；匹配优先级：精确表+精确列 &gt; 精确表+* &gt; *+精确列 &gt; 全局默认
            </div>
          </div>
          <button
            type="button"
            onClick={addOverride}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--accent-primary)]/45 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/12 text-[11px] cursor-pointer"
          >
            <Plus className="w-3 h-3" /> 添加单表/单列规则
          </button>
        </div>

        {overrides.length === 0 ? (
          <div className="px-3 py-4 rounded border border-dashed border-[var(--border-subtle)] text-center text-[11px] text-[var(--text-muted)]">
            暂无单表/单列覆盖规则（全部时间列均沿用上方全局设置；也可在比对结果页「高频差异列归因 TOP5」里一键针对单列添加）
          </div>
        ) : (
          <div className="space-y-1.5">
            <div className="grid grid-cols-12 gap-1.5 px-1 text-[10px] font-semibold text-[var(--text-muted)]">
              <div className="col-span-2">表名 (或 *)</div>
              <div className="col-span-2">列名 (或 *)</div>
              <div className="col-span-2">截断精度</div>
              <div className="col-span-2">时区模式</div>
              <div className="col-span-1">偏移(分)</div>
              <div className="col-span-1" title="偏移非 0 时是否同时允许原瞬间 (0 偏移) 判等">
                兼0偏移
              </div>
              <div className="col-span-1">误差(秒)</div>
              <div className="col-span-1 text-center">操作</div>
            </div>
            {overrides.map((ov, idx) => (
              <div
                key={idx}
                className="space-y-1 p-1.5 rounded border border-[var(--border-subtle)]/60 bg-[var(--bg-canvas)]/50"
              >
                <div className="grid grid-cols-12 gap-1.5 items-center">
                  <ComboInput
                    value={ov.table ?? '*'}
                    onChange={(v) => updateOverride(idx, { table: v })}
                    options={tableOptions}
                    placeholder="表名或 *"
                    className="col-span-2"
                    inputClassName="py-1 font-mono-code text-[11px]"
                  />
                  <ComboInput
                    value={ov.column}
                    onChange={(v) => updateOverride(idx, { column: v })}
                    options={getColumnOptionsForTable(ov.table)}
                    placeholder="时间列名或 *"
                    className="col-span-2"
                    inputClassName="py-1 font-mono-code text-[11px]"
                  />
                  <select
                    value={ov.precision ?? ''}
                    onChange={(e) =>
                      updateOverride(idx, {
                        precision: (e.target.value || undefined) as TemporalColumnRule['precision'],
                      })
                    }
                    className="col-span-2 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  >
                    <option value="">继承全局</option>
                    <option value="microsecond">微秒 (6位)</option>
                    <option value="millisecond">毫秒 (3位)</option>
                    <option value="second">秒级</option>
                    <option value="exact">严格精确</option>
                  </select>
                  <select
                    value={ov.tz_mode ?? ''}
                    onChange={(e) =>
                      updateOverride(idx, {
                        tz_mode: (e.target.value || undefined) as TemporalColumnRule['tz_mode'],
                      })
                    }
                    className="col-span-2 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  >
                    <option value="">继承全局</option>
                    <option value="utc_instant">UTC 绝对瞬间</option>
                    <option value="assume_tz">无时区按指定时区</option>
                    <option value="wall_clock">仅比本地墙钟</option>
                  </select>
                  <input
                    type="number"
                    step={30}
                    value={ov.offset_minutes ?? ''}
                    onChange={(e) =>
                      updateOverride(idx, {
                        offset_minutes: e.target.value === '' ? undefined : Number(e.target.value),
                      })
                    }
                    placeholder="-480"
                    title="固定偏移（分钟，如 -480=-8h，留空继承全局）"
                    className="col-span-1 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                  <select
                    aria-label={`表 ${ov.table || '*'} 列 ${ov.column || '*'} 是否兼容0偏移`}
                    value={
                      ov.allow_zero_offset === undefined
                        ? ''
                        : ov.allow_zero_offset
                          ? 'true'
                          : 'false'
                    }
                    onChange={(e) =>
                      updateOverride(idx, {
                        allow_zero_offset:
                          e.target.value === '' ? undefined : e.target.value === 'true',
                      })
                    }
                    title="当固定偏移非 0 时，是否同时允许原瞬间(0 偏移)判等（兼容混合新老行）"
                    className="col-span-1 px-1 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
                  >
                    <option value="">继承</option>
                    <option value="true">是</option>
                    <option value="false">否</option>
                  </select>
                  <input
                    type="number"
                    min={0}
                    step={1}
                    value={ov.tolerance_seconds ?? ''}
                    onChange={(e) =>
                      updateOverride(idx, {
                        tolerance_seconds:
                          e.target.value === '' ? undefined : Math.max(0, Math.floor(Number(e.target.value))),
                      })
                    }
                    placeholder="继承"
                    className="col-span-1 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                  <button
                    type="button"
                    onClick={() => setOverrides(overrides.filter((_, i) => i !== idx))}
                    className="col-span-1 p-1 rounded text-[var(--text-muted)] hover:text-[var(--accent-danger)] hover:bg-[var(--bg-hover)] flex justify-center cursor-pointer"
                    title="删除此条时间覆盖规则"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
                <div className="flex flex-wrap items-center gap-1.5 pl-1 text-[10px]">
                  <span className="text-[var(--text-muted)]">此列哨兵空时间=NULL：</span>
                  <input
                    value={(ov.null_sentinels ?? []).join(', ')}
                    onChange={(e) => {
                      const list = parseSentinelCSV(e.target.value);
                      updateOverride(idx, { null_sentinels: list.length > 0 ? list : undefined });
                    }}
                    placeholder="留空继承全局（如 0001-01-01, 1900-01-01）"
                    className="flex-1 min-w-[200px] px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                  />
                  {SENTINEL_PRESETS.map((dt) => {
                    const cur = ov.null_sentinels ?? [];
                    const has = cur.includes(dt);
                    return (
                      <button
                        key={dt}
                        type="button"
                        onClick={() => {
                          const next = has ? cur.filter((x) => x !== dt) : [...cur, dt];
                          updateOverride(idx, { null_sentinels: next.length > 0 ? next : undefined });
                        }}
                        className={`px-1 py-0.2 rounded border font-mono-code cursor-pointer ${
                          has
                            ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                            : 'border-[var(--border-subtle)] text-[var(--text-muted)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        {dt}
                      </button>
                    );
                  })}
                </div>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
