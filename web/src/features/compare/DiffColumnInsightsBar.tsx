import { useState } from 'react';
import {
  AlertTriangle,
  ChevronDown,
  ChevronUp,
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
} from '@/shared/api/types';
import { formatCellText } from '@/features/result-grid/cellFormat';

interface ReasonMeta {
  label: string;
  badgeCls: string;
}

const REASON_META: Record<string, ReasonMeta> = {
  tz_offset: { label: '时区偏移', badgeCls: 'bg-purple-500/20 text-purple-300 border-purple-500/40' },
  temporal_precision: { label: '时间精度差', badgeCls: 'bg-sky-500/20 text-sky-300 border-sky-500/40' },
  empty_vs_null: { label: '空串 vs NULL', badgeCls: 'bg-amber-500/20 text-amber-300 border-amber-500/40' },
  trailing_spaces: { label: '尾空格差异', badgeCls: 'bg-amber-500/20 text-amber-300 border-amber-500/40' },
  line_endings: { label: 'CRLF/LF换行', badgeCls: 'bg-amber-500/20 text-amber-300 border-amber-500/40' },
  separator_diff: { label: '分隔符方向', badgeCls: 'bg-cyan-500/20 text-cyan-300 border-cyan-500/40' },
  whitespace_diff: { label: '首尾空白', badgeCls: 'bg-cyan-500/20 text-cyan-300 border-cyan-500/40' },
  value_changed: { label: '业务值变更', badgeCls: 'bg-[var(--bg-elevated)] text-[var(--text-secondary)] border-[var(--border-subtle)]' },
};

interface DiffColumnInsightsBarProps {
  table: DataTableDiff;
  compareOpts: CompareOptions;
  onIgnoreColumn: (tableName: string, colName: string) => void;
  onPatchCompareOptions: (patch: Partial<CompareOptions>, hint: string) => void;
  onJumpToTransform: (tableName: string, colName: string, suggestedOp: ColumnTransformRule['op']) => void;
  onRerunCompare?: () => void;
  /** 用户刚点击过一键消噪动作，提示可立即重跑比对确认收敛 */
  pendingRerunHint?: string | null;
}

/**
 * P0 差异列聚合归因与一键消噪面板（纯通用，零业务硬编码）：
 * - 展示后端全量扫描汇总的高频变更列 TOP5 及自动归因原因；
 * - 展示后端兜底的规则告警（如拼错忽略列、尝试忽略主键）；
 * - 提供一键忽略列 / 开启消噪选项 / 跳转配置列变换，并支持立即重跑比对确认假差异归零。
 */
export function DiffColumnInsightsBar({
  table,
  compareOpts,
  onIgnoreColumn,
  onPatchCompareOptions,
  onJumpToTransform,
  onRerunCompare,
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
                title="适合一端无时区（如 MSSQL datetime2）与另一端有时区（如 PG/Kingbase timestamptz）的 8 小时假差异"
              >
                <Sparkles className="w-2.5 h-2.5" /> 按 +08:00 解释无时区
              </button>
            )}
            {compareOpts.temporal_tz_mode !== 'wall_clock' && (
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
            )}
          </span>
        );
      case 'temporal_precision':
        return (
          <button
            type="button"
            onClick={() =>
              onPatchCompareOptions(
                { temporal_semantic_equal: true, temporal_precision: 'second' },
                '已将时间语义比对精度调整为秒级 (second)',
              )
            }
            className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-sky-500/20 hover:bg-sky-500/35 text-sky-200 cursor-pointer"
          >
            <Sparkles className="w-2.5 h-2.5" /> 放宽至秒级精度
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

      {/* 刚调整消噪配置后的重跑提示 */}
      {pendingRerunHint && onRerunCompare && (
        <div className="px-2.5 py-1 bg-[var(--accent-primary)]/14 border-b border-[var(--accent-primary)]/30 flex items-center justify-between gap-2 text-[var(--accent-primary)]">
          <span>✨ {pendingRerunHint}，重新比对即可生效并验证假差异收敛。</span>
          <button
            type="button"
            onClick={onRerunCompare}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer shrink-0"
          >
            <RefreshCw className="w-3 h-3" /> 立即重新比对
          </button>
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
