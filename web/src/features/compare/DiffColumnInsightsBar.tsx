import { useState } from 'react';
import {
  AlertTriangle,
  ChevronDown,
  ChevronUp,
  Clock,
  EyeOff,
  RefreshCw,
  Sparkles,
  Wand2,
} from 'lucide-react';
import type {
  ColumnDiffStat,
  ColumnTransformRule,
  CompareOptions,
  DataTableDiff,
  TemporalColumnRule,
} from '@/shared/api/types';
import { formatCellText } from '@/features/result-grid/cellFormat';

interface ReasonMeta {
  label: string;
  badgeCls: string;
}

const REASON_META: Record<string, ReasonMeta> = {
  offset_over_shifted: { label: '固定偏移反推不等', badgeCls: 'bg-orange-500/22 text-orange-300 border-orange-500/45' },
  temporal_sentinel_null: { label: '哨兵空时间 vs NULL', badgeCls: 'bg-teal-500/22 text-teal-300 border-teal-500/45' },
  tz_offset: { label: '时区表示差异', badgeCls: 'bg-purple-500/20 text-purple-300 border-purple-500/40' },
  tz_shifted: { label: '固定时差偏移', badgeCls: 'bg-rose-500/20 text-rose-300 border-rose-500/40' },
  temporal_precision: { label: '时间精度差', badgeCls: 'bg-sky-500/20 text-sky-300 border-sky-500/40' },
  temporal_drift: { label: '小幅时间漂移', badgeCls: 'bg-indigo-500/20 text-indigo-300 border-indigo-500/40' },
  empty_vs_null: { label: '空串 vs NULL', badgeCls: 'bg-amber-500/20 text-amber-300 border-amber-500/40' },
  trailing_spaces: { label: '尾空格差异', badgeCls: 'bg-amber-500/20 text-amber-300 border-amber-500/40' },
  line_endings: { label: 'CRLF/LF换行', badgeCls: 'bg-amber-500/20 text-amber-300 border-amber-500/40' },
  separator_diff: { label: '分隔符方向', badgeCls: 'bg-cyan-500/20 text-cyan-300 border-cyan-500/40' },
  whitespace_diff: { label: '首尾空白', badgeCls: 'bg-cyan-500/20 text-cyan-300 border-cyan-500/40' },
  value_changed: { label: '业务值变更', badgeCls: 'bg-[var(--bg-elevated)] text-[var(--text-secondary)] border-[var(--border-subtle)]' },
};

function formatOffsetLabel(mins: number): string {
  const sign = mins >= 0 ? '+' : '-';
  const abs = Math.abs(mins);
  if (abs % 60 === 0) return `${sign}${abs / 60}h`;
  return `${sign}${abs}m`;
}

interface DiffColumnInsightsBarProps {
  table: DataTableDiff;
  compareOpts: CompareOptions;
  onIgnoreColumn: (tableName: string, colName: string) => void;
  onPatchCompareOptions: (patch: Partial<CompareOptions>, hint: string) => void;
  onUpsertTemporalOverride: (rule: TemporalColumnRule, hint: string) => void;
  onJumpToTransform: (tableName: string, colName: string, suggestedOp: ColumnTransformRule['op']) => void;
  onRerunCurrentTable?: (tableName: string) => void;
  onRerunDiffTables?: () => void;
  onRerunCompare?: () => void;
  diffTablesCount?: number;
  /** 用户刚点击过一键消噪动作，提示可立即重跑比对确认收敛 */
  pendingRerunHint?: string | null;
}

/**
 * P0 差异列聚合归因与一键消噪面板（纯通用，零业务硬编码）：
 * - 精准区分 tz_offset（单端无时区/同墙钟假差异）与 tz_shifted（双端均带时区却实差固定小时，如历史迁移 -8h）；
 * - 精准识别 temporal_drift（双写延迟/时钟轻漂），支持一键仅对该列或全局设置固定偏移 / 允许误差范围；
 * - 展示后端兜底的规则告警（如拼错忽略列、尝试忽略主键）。
 */
export function DiffColumnInsightsBar({
  table,
  compareOpts,
  onIgnoreColumn,
  onPatchCompareOptions,
  onUpsertTemporalOverride,
  onJumpToTransform,
  onRerunCurrentTable,
  onRerunDiffTables,
  onRerunCompare,
  diffTablesCount = 0,
  pendingRerunHint,
}: DiffColumnInsightsBarProps) {
  const [collapsed, setCollapsed] = useState(false);
  const [showAll, setShowAll] = useState(false);

  const stats = table.column_diff_stats ?? [];
  const warnings = table.rule_warnings ?? [];

  if (stats.length === 0 && warnings.length === 0 && !pendingRerunHint) {
    return null;
  }

  const visibleStats = showAll ? stats : stats.slice(0, 5);
  const isPKCol = (col: string) =>
    table.primary_key.some((pk) => pk.toLowerCase() === col.toLowerCase());

  const renderQuickDenoiseAction = (st: ColumnDiffStat) => {
    switch (st.top_reason) {
      case 'offset_over_shifted':
        return (
          <span className="inline-flex flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() =>
                onPatchCompareOptions(
                  { temporal_semantic_equal: true, temporal_allow_zero_offset: true },
                  '已开启「同时兼容 0 偏移（混合新老行）」',
                )
              }
              title="原 UTC 瞬间本已相等，开启后同时接受 0 偏移与当前固定偏移"
              className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-orange-500/22 hover:bg-orange-500/35 text-orange-200 cursor-pointer"
            >
              <Sparkles className="w-2.5 h-2.5" /> 全局兼容 0 偏移
            </button>
            <button
              type="button"
              onClick={() =>
                onUpsertTemporalOverride(
                  { table: table.table, column: st.column, offset_minutes: 0 },
                  `已取消 ${table.table}.${st.column} 的固定偏移 (0m)`,
                )
              }
              className="px-1.5 py-0.2 rounded border border-orange-500/40 text-orange-200 hover:bg-orange-500/20 cursor-pointer"
            >
              仅此列取消偏移
            </button>
          </span>
        );
      case 'temporal_sentinel_null': {
        const sampleText = String(st.sample_source ?? st.sample_target ?? '');
        const sentinelDate = sampleText.startsWith('1900-01-01')
          ? '1900-01-01'
          : sampleText.startsWith('1970-01-01')
            ? '1970-01-01'
            : '0001-01-01';
        return (
          <span className="inline-flex flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() =>
                onUpsertTemporalOverride(
                  { table: table.table, column: st.column, null_sentinels: [sentinelDate] },
                  `已设置 ${table.table}.${st.column} 的哨兵时间 ${sentinelDate} 等价于 NULL`,
                )
              }
              className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-teal-500/22 hover:bg-teal-500/35 text-teal-200 cursor-pointer"
            >
              <Clock className="w-2.5 h-2.5" /> 仅此列 {sentinelDate}=NULL
            </button>
            <button
              type="button"
              onClick={() => {
                const cur = compareOpts.temporal_null_sentinels ?? [];
                const next = cur.includes(sentinelDate) ? cur : [...cur, sentinelDate];
                onPatchCompareOptions(
                  { temporal_semantic_equal: true, temporal_null_sentinels: next },
                  `已全局将哨兵时间 ${sentinelDate} 视为等价于 NULL`,
                );
              }}
              className="px-1.5 py-0.2 rounded border border-teal-500/40 text-teal-200 hover:bg-teal-500/20 cursor-pointer"
            >
              全局 {sentinelDate}=NULL
            </button>
          </span>
        );
      }
      case 'empty_vs_null':
        if (compareOpts.treat_empty_as_null) return null;
        return (
          <button
            type="button"
            onClick={() =>
              onPatchCompareOptions({ treat_empty_as_null: true }, '已开启「空串=NULL」')
            }
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-amber-500/20 hover:bg-amber-500/35 text-amber-200 cursor-pointer"
          >
            <Sparkles className="w-2.5 h-2.5" /> 开启空串=NULL
          </button>
        );
      case 'trailing_spaces':
        if (compareOpts.trim_trailing_spaces) return null;
        return (
          <button
            type="button"
            onClick={() =>
              onPatchCompareOptions({ trim_trailing_spaces: true }, '已开启「忽略尾空格」')
            }
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-amber-500/20 hover:bg-amber-500/35 text-amber-200 cursor-pointer"
          >
            <Sparkles className="w-2.5 h-2.5" /> 开启忽略尾空格
          </button>
        );
      case 'line_endings':
        if (compareOpts.normalize_line_endings) return null;
        return (
          <button
            type="button"
            onClick={() =>
              onPatchCompareOptions({ normalize_line_endings: true }, '已开启「忽略换行符」')
            }
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-amber-500/20 hover:bg-amber-500/35 text-amber-200 cursor-pointer"
          >
            <Sparkles className="w-2.5 h-2.5" /> 开启忽略换行符
          </button>
        );
      case 'tz_offset':
        return (
          <span className="inline-flex items-center gap-1">
            {compareOpts.temporal_tz_mode === 'wall_clock' ? (
              <button
                type="button"
                onClick={() =>
                  onPatchCompareOptions(
                    { temporal_semantic_equal: true, temporal_tz_mode: 'utc_instant' },
                    '已切回「UTC 绝对瞬间」比对',
                  )
                }
                className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-purple-500/20 hover:bg-purple-500/35 text-purple-200 cursor-pointer"
              >
                <Sparkles className="w-2.5 h-2.5" /> 切回 UTC 绝对瞬间
              </button>
            ) : (
              <>
                {compareOpts.temporal_tz_mode !== 'assume_tz' && (
                  <button
                    type="button"
                    onClick={() =>
                      onPatchCompareOptions(
                        {
                          temporal_semantic_equal: true,
                          temporal_tz_mode: 'assume_tz',
                          naive_timezone: compareOpts.naive_timezone || '+08:00',
                        },
                        '已切换「无时区时间按 +08:00 解释」',
                      )
                    }
                    className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-purple-500/20 hover:bg-purple-500/35 text-purple-200 cursor-pointer"
                    title="适合一端无时区（如 MSSQL datetime2）与另一端有时区（如 PG/Kingbase timestamptz）的假差异"
                  >
                    <Sparkles className="w-2.5 h-2.5" /> 按 +08:00 解释无时区
                  </button>
                )}
                <button
                  type="button"
                  onClick={() =>
                    onPatchCompareOptions(
                      { temporal_semantic_equal: true, temporal_tz_mode: 'wall_clock' },
                      '已切换「仅比对本地墙钟时间」',
                    )
                  }
                  className="px-1.5 py-0.2 rounded border border-purple-500/35 text-purple-200 hover:bg-purple-500/20 cursor-pointer"
                >
                  按墙钟比对
                </button>
              </>
            )}
          </span>
        );
      case 'tz_shifted': {
        const offMin = st.suggested_offset_minutes ?? -480;
        const offText = formatOffsetLabel(offMin);
        return (
          <span className="inline-flex flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() =>
                onUpsertTemporalOverride(
                  { table: table.table, column: st.column, offset_minutes: offMin, allow_zero_offset: true },
                  `已仅对 ${table.table}.${st.column} 设置固定偏移 ${offText}（并兼容 0 偏移混合行）`,
                )
              }
              title={`双端均带时区但实差 ${offText}：点击仅对该列按 source ${offText} == target 判等（同时兼容 0h 正常行，绝不误伤正常数据）`}
              className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-rose-500/22 hover:bg-rose-500/35 text-rose-200 cursor-pointer"
            >
              <Clock className="w-2.5 h-2.5" /> 仅此列按 {offText}(兼0h) 判等
            </button>
            <button
              type="button"
              onClick={() =>
                onPatchCompareOptions(
                  {
                    temporal_semantic_equal: true,
                    temporal_offset_minutes: offMin,
                    temporal_allow_zero_offset: true,
                  },
                  `已设置全局固定偏移 ${offText}（并同时兼容 0 偏移正常行）`,
                )
              }
              title={`对所有表的全部时间列按 ${offText} 或 0 偏移判等，兼顾历史老行与正常行`}
              className="px-1.5 py-0.2 rounded border border-rose-500/40 text-rose-200 hover:bg-rose-500/20 cursor-pointer"
            >
              全局按 {offText}(兼0h) 判等
            </button>
          </span>
        );
      }
      case 'temporal_drift': {
        const tolSec = Math.max(1, st.suggested_tolerance_seconds ?? 5);
        return (
          <button
            type="button"
            onClick={() =>
              onUpsertTemporalOverride(
                { table: table.table, column: st.column, tolerance_seconds: tolSec },
                `已仅对 ${table.table}.${st.column} 设置允许时间误差 ±${tolSec}秒`,
              )
            }
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-indigo-500/22 hover:bg-indigo-500/35 text-indigo-200 cursor-pointer"
          >
            <Clock className="w-2.5 h-2.5" /> 仅此列允许 ±{tolSec}s 误差
          </button>
        );
      }
      case 'temporal_precision':
        return (
          <button
            type="button"
            onClick={() =>
              onUpsertTemporalOverride(
                { table: table.table, column: st.column, precision: 'second' },
                `已将 ${table.table}.${st.column} 的时间比对精度调整为秒级 (second)`,
              )
            }
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-sky-500/20 hover:bg-sky-500/35 text-sky-200 cursor-pointer"
          >
            <Sparkles className="w-2.5 h-2.5" /> 此列放宽至秒级
          </button>
        );
      case 'separator_diff':
        return (
          <button
            type="button"
            onClick={() => onJumpToTransform(table.table, st.column, 'replace')}
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-cyan-500/20 hover:bg-cyan-500/35 text-cyan-200 cursor-pointer"
          >
            <Wand2 className="w-2.5 h-2.5" /> 去配列变换
          </button>
        );
      case 'whitespace_diff':
        return (
          <button
            type="button"
            onClick={() => onJumpToTransform(table.table, st.column, 'trim')}
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-cyan-500/20 hover:bg-cyan-500/35 text-cyan-200 cursor-pointer"
          >
            <Wand2 className="w-2.5 h-2.5" /> 去配去空白变换
          </button>
        );
      default:
        return (
          <button
            type="button"
            onClick={() => onJumpToTransform(table.table, st.column, 'replace')}
            className="px-1.5 py-0.2 rounded border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            配列变换
          </button>
        );
    }
  };

  return (
    <div className="shrink-0 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/45 text-[10px]">
      {/* 规则防呆告警条 */}
      {warnings.length > 0 && (
        <div className="px-2.5 py-1 bg-amber-500/12 border-b border-amber-500/25 text-amber-300 space-y-0.5">
          {warnings.map((w, i) => (
            <div key={i} className="flex items-center gap-1.5">
              <AlertTriangle className="w-3 h-3 shrink-0" />
              <span>{w}</span>
            </div>
          ))}
        </div>
      )}

      {/* 刚调整消噪配置后的智能局部重跑提示 */}
      {pendingRerunHint && (onRerunCurrentTable || onRerunDiffTables || onRerunCompare) && (
        <div className="px-2.5 py-1.5 bg-[var(--accent-primary)]/14 border-b border-[var(--accent-primary)]/30 flex flex-wrap items-center justify-between gap-2 text-[var(--accent-primary)]">
          <span>✨ {pendingRerunHint}，选择局部或全量重跑即可立刻验证收敛。</span>
          <div className="flex flex-wrap items-center gap-1.5 shrink-0">
            {onRerunCurrentTable && (
              <button
                type="button"
                onClick={() => onRerunCurrentTable(table.table)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
                title={`仅重扫当前表 ${table.table}，秒级原地刷新，不动其他表`}
              >
                <RefreshCw className="w-3 h-3" /> 仅重跑本表
              </button>
            )}
            {onRerunDiffTables && diffTablesCount > 1 && (
              <button
                type="button"
                onClick={onRerunDiffTables}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--accent-primary)]/60 bg-[var(--bg-surface)] text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/15 font-medium cursor-pointer"
                title={`仅重扫当前存在差异的 ${diffTablesCount} 张表，跳过已一致大表`}
              >
                仅重跑差异表 ({diffTablesCount})
              </button>
            )}
            {onRerunCompare && (
              <button
                type="button"
                onClick={onRerunCompare}
                className="px-2 py-0.5 rounded border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                全量重跑
              </button>
            )}
          </div>
        </div>
      )}

      {/* 高频差异列聚合归因 TOP5 */}
      {stats.length > 0 && (
        <div className="px-2.5 py-1.5 space-y-1">
          <div className="flex items-center justify-between gap-2">
            <button
              type="button"
              onClick={() => setCollapsed((v) => !v)}
              className="inline-flex items-center gap-1 font-semibold text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            >
              {collapsed ? <ChevronDown className="w-3 h-3" /> : <ChevronUp className="w-3 h-3" />}
              高频变更列归因 TOP{Math.min(5, stats.length)}（全表共 {stats.length} 个差异列）
            </button>
            {!collapsed && stats.length > 5 && (
              <button
                type="button"
                onClick={() => setShowAll((v) => !v)}
                className="text-[var(--accent-primary)] hover:underline cursor-pointer"
              >
                {showAll ? '收起至 TOP5' : `展开全部 ${stats.length} 列`}
              </button>
            )}
          </div>

          {!collapsed && (
            <div className="flex flex-wrap gap-1.5">
              {visibleStats.map((st) => {
                const rm = REASON_META[st.top_reason] ?? REASON_META.value_changed!;
                const extraBadge =
                  st.top_reason === 'tz_shifted' && st.suggested_offset_minutes
                    ? ` (${formatOffsetLabel(st.suggested_offset_minutes)})`
                    : st.top_reason === 'temporal_drift' && st.suggested_tolerance_seconds
                      ? ` (≤${st.suggested_tolerance_seconds}s)`
                      : '';
                const sampleText =
                  st.sample_source !== undefined || st.sample_target !== undefined
                    ? `${formatCellText(st.sample_target)} → ${formatCellText(st.sample_source)}`
                    : '';
                return (
                  <div
                    key={st.column}
                    className="inline-flex flex-wrap items-center gap-1.5 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] max-w-full"
                    title={sampleText ? `典型样本 (目标 → 源): ${sampleText}` : st.column}
                  >
                    <span className="font-mono-code font-semibold text-[var(--text-primary)]">
                      {st.column}
                    </span>
                    <span className="font-mono-code text-amber-400">{st.diff_count}行</span>
                    <span className={`px-1 py-0.2 rounded border text-[9px] ${rm.badgeCls}`}>
                      {rm.label}
                      {extraBadge}
                    </span>
                    {renderQuickDenoiseAction(st)}
                    {!isPKCol(st.column) && (
                      <button
                        type="button"
                        onClick={() => onIgnoreColumn(table.table, st.column)}
                        title={`将列 ${st.column} 加入本表忽略列`}
                        className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded border border-[var(--border-subtle)] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                      >
                        <EyeOff className="w-2.5 h-2.5" /> 忽略该列
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
