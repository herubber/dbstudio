import { useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Code2,
  Flame,
  Gauge,
  GitFork,
  Lightbulb,
  ShieldAlert,
  Sparkles,
} from 'lucide-react';
import type { ExplainReport, PlanNode } from '@/shared/api/types';

interface Props {
  report: ExplainReport | null;
  loading?: boolean;
  onAIOptimize?: () => void;
}

/** 执行计划可视化面板：静态反模式诊断卡片 + 算子树/成本耗时火焰占比条 + 原始 EXPLAIN 文本 */
export function ExplainPanel({ report, loading, onAIOptimize }: Props) {
  const [viewMode, setViewMode] = useState<'tree' | 'raw'>('tree');
  const [selectedNode, setSelectedNode] = useState<PlanNode | null>(null);

  if (loading) {
    return (
      <div className="h-full flex items-center justify-center text-xs text-[var(--text-secondary)] gap-2">
        <Gauge className="w-4 h-4 animate-pulse text-[var(--accent-primary)]" />
        正在分析 SQL 执行计划与静态反模式规则...
      </div>
    );
  }

  if (!report) {
    return (
      <div className="h-full flex flex-col items-center justify-center text-xs text-[var(--text-muted)] gap-1.5 p-6">
        <GitFork className="w-8 h-8 opacity-40" />
        <div>点击上方工具条「执行计划」按钮即可可视化分析当前 SQL 的算子树、成本火焰占比与索引优化建议</div>
      </div>
    );
  }

  const activeNode = selectedNode ?? report.root;

  return (
    <div className="h-full flex flex-col overflow-hidden bg-[var(--bg-canvas)] text-xs">
      {/* 顶部总览指标条 */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[11px]">
        <div className="flex items-center gap-3 flex-wrap">
          <span className="inline-flex items-center gap-1 font-medium text-[var(--text-primary)]">
            <Flame className="w-3.5 h-3.5 text-amber-400" />
            {report.analyze ? 'EXPLAIN ANALYZE（真实采样）' : 'EXPLAIN（只读估算）'}
          </span>
          <span className="text-[var(--text-secondary)]">方言：{report.dialect}</span>
          {report.total_cost > 0 && (
            <span className="font-mono-code">总成本：{report.total_cost.toFixed(1)}</span>
          )}
          {report.total_time_ms > 0 && (
            <span className="font-mono-code text-[var(--accent-primary)]">
              执行耗时：{report.total_time_ms.toFixed(2)} ms
            </span>
          )}
          {report.diagnostics.length === 0 ? (
            <span className="inline-flex items-center gap-1 text-[var(--accent-success)]">
              <CheckCircle2 className="w-3.5 h-3.5" /> 未检出明显反模式
            </span>
          ) : (
            <span className="inline-flex items-center gap-1 text-[var(--accent-warning)] font-medium">
              <AlertTriangle className="w-3.5 h-3.5" /> 检出 {report.diagnostics.length} 项优化建议
            </span>
          )}
        </div>

        <div className="flex items-center gap-2">
          {onAIOptimize && (
            <button
              type="button"
              onClick={onAIOptimize}
              className="inline-flex items-center gap-1 px-2.5 py-0.5 rounded bg-purple-500/20 text-purple-300 border border-purple-500/40 hover:bg-purple-500/30 font-medium cursor-pointer"
              title="将当前 SQL 与执行计划报告发给 AI 助手，生成索引 DDL 与 SQL 改写建议"
            >
              <Sparkles className="w-3 h-3" /> AI 深度优化
            </button>
          )}
          <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
          <button
            type="button"
            onClick={() => setViewMode('tree')}
            className={`inline-flex items-center gap-1 px-2.5 py-0.5 cursor-pointer ${
              viewMode === 'tree'
                ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <GitFork className="w-3 h-3" /> 树与火焰条
          </button>
          <button
            type="button"
            onClick={() => setViewMode('raw')}
            className={`inline-flex items-center gap-1 px-2.5 py-0.5 border-l border-[var(--border-subtle)] cursor-pointer ${
              viewMode === 'raw'
                ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <Code2 className="w-3 h-3" /> 原始输出
          </button>
          </div>
        </div>
      </div>

      {/* 静态反模式规则诊断区 */}
      {report.diagnostics.length > 0 && (
        <div className="shrink-0 max-h-36 overflow-y-auto px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/30 space-y-1.5">
          {report.diagnostics.map((d, idx) => (
            <div
              key={`${d.code}-${idx}`}
              className={`p-2 rounded-md border flex items-start gap-2 ${
                d.severity === 'high'
                  ? 'bg-red-500/10 border-red-500/35 text-[var(--text-primary)]'
                  : 'bg-amber-500/10 border-amber-500/35 text-[var(--text-primary)]'
              }`}
            >
              {d.severity === 'high' ? (
                <ShieldAlert className="w-4 h-4 text-[var(--accent-danger)] shrink-0 mt-0.5" />
              ) : (
                <Lightbulb className="w-4 h-4 text-[var(--accent-warning)] shrink-0 mt-0.5" />
              )}
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="flex items-center gap-2">
                  <span className="font-semibold">{d.title}</span>
                  <span className="font-mono-code text-[10px] px-1.5 rounded bg-[var(--bg-surface)] text-[var(--text-muted)]">
                    {d.code}
                  </span>
                </div>
                <div className="text-[11px] text-[var(--text-secondary)]">{d.detail}</div>
                <div className="text-[11px] text-[var(--accent-primary)]">建议：{d.suggestion}</div>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* 主体：可视化算子火焰树 vs 原始输出 */}
      {viewMode === 'raw' ? (
        <pre className="flex-1 overflow-auto p-3 font-mono-code text-[11px] leading-relaxed whitespace-pre-wrap m-0">
          {report.raw_output || '(空)'}
        </pre>
      ) : (
        <div className="flex-1 min-h-0 flex overflow-hidden">
          <div className="flex-1 min-w-0 overflow-auto p-2.5 space-y-1">
            <PlanTreeRow
              node={report.root}
              depth={0}
              selectedId={activeNode.id}
              onSelect={setSelectedNode}
            />
          </div>

          <div className="w-[300px] shrink-0 border-l border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-y-auto p-3 space-y-2 text-[11px]">
            <div className="font-semibold text-xs text-[var(--text-primary)] border-b border-[var(--border-subtle)] pb-1.5">
              算子详情 · {activeNode.operation}
            </div>
            <DetailKV label="节点 ID" value={activeNode.id} mono />
            {activeNode.relation && <DetailKV label="目标表 / 对象" value={activeNode.relation} mono />}
            {activeNode.index_name && <DetailKV label="命中索引" value={activeNode.index_name} mono />}
            <DetailKV label="估算成本" value={`${activeNode.cost.toFixed(2)} (${activeNode.cost_pct}%)`} mono />
            {activeNode.actual_time_ms > 0 && (
              <DetailKV label="实际耗时" value={`${activeNode.actual_time_ms.toFixed(2)} ms (${activeNode.time_pct}%)`} mono />
            )}
            {activeNode.estimated_rows > 0 && (
              <DetailKV label="估算行数" value={activeNode.estimated_rows.toLocaleString()} mono />
            )}
            {activeNode.actual_rows > 0 && (
              <DetailKV label="实际行数" value={activeNode.actual_rows.toLocaleString()} mono />
            )}
            {activeNode.filter && (
              <div className="space-y-0.5 pt-1">
                <div className="text-[var(--text-muted)]">过滤 / 连接条件</div>
                <pre className="p-2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono-code whitespace-pre-wrap break-all m-0">
                  {activeNode.filter}
                </pre>
              </div>
            )}
            {activeNode.extra && (
              <div className="space-y-0.5 pt-1">
                <div className="text-[var(--text-muted)]">附加执行说明</div>
                <pre className="p-2 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono-code whitespace-pre-wrap break-all m-0">
                  {activeNode.extra}
                </pre>
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function PlanTreeRow({
  node,
  depth,
  selectedId,
  onSelect,
}: {
  node: PlanNode;
  depth: number;
  selectedId: string;
  onSelect: (n: PlanNode) => void;
}) {
  const isSelected = node.id === selectedId;
  const pct = node.time_pct > 0 ? node.time_pct : node.cost_pct;
  const barColor =
    node.risk_level === 'high'
      ? 'bg-red-500/75'
      : node.risk_level === 'medium'
        ? 'bg-amber-500/75'
        : 'bg-[var(--accent-primary)]/70';

  return (
    <div className="space-y-1">
      <div
        onClick={() => onSelect(node)}
        style={{ marginLeft: depth * 18 }}
        className={`p-2 rounded-md border cursor-pointer transition-colors ${
          isSelected
            ? 'bg-[var(--bg-active)] border-[var(--accent-primary)]'
            : 'bg-[var(--bg-surface)] border-[var(--border-subtle)] hover:bg-[var(--bg-hover)]'
        }`}
      >
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 min-w-0">
            <span className="font-semibold text-[var(--text-primary)]">{node.operation}</span>
            {node.relation && (
              <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] font-mono-code text-[11px] text-[var(--accent-primary)]">
                {node.relation}
              </span>
            )}
            {node.index_name && (
              <span className="px-1.5 py-0.2 rounded bg-emerald-500/15 font-mono-code text-[10px] text-emerald-400">
                IDX {node.index_name}
              </span>
            )}
            {node.risk_level === 'high' && (
              <span className="px-1.5 py-0.2 rounded bg-red-500/20 text-[var(--accent-danger)] text-[10px] font-medium">
                全表扫描风险
              </span>
            )}
            {node.risk_level === 'medium' && (
              <span className="px-1.5 py-0.2 rounded bg-amber-500/20 text-[var(--accent-warning)] text-[10px] font-medium">
                性能留意
              </span>
            )}
          </div>

          <div className="flex items-center gap-2 font-mono-code text-[11px] text-[var(--text-secondary)] shrink-0">
            {node.actual_rows > 0 ? (
              <span>实 {node.actual_rows.toLocaleString()} 行</span>
            ) : node.estimated_rows > 0 ? (
              <span>估 {node.estimated_rows.toLocaleString()} 行</span>
            ) : null}
            {node.actual_time_ms > 0 ? (
              <span className="text-[var(--accent-primary)]">{node.actual_time_ms.toFixed(2)}ms</span>
            ) : node.cost > 0 ? (
              <span>cost {node.cost.toFixed(1)}</span>
            ) : null}
          </div>
        </div>

        {/* 火焰占比条 */}
        {pct > 0 && (
          <div className="mt-1.5 flex items-center gap-2">
            <div className="flex-1 h-1.5 rounded-full bg-[var(--bg-elevated)] overflow-hidden">
              <div className={`h-full rounded-full ${barColor}`} style={{ width: `${Math.max(4, pct)}%` }} />
            </div>
            <span className="font-mono-code text-[10px] text-[var(--text-muted)] w-10 text-right">{pct}%</span>
          </div>
        )}

        {node.extra && (
          <div className="mt-1 text-[10px] font-mono-code text-[var(--text-muted)] truncate">{node.extra}</div>
        )}
      </div>

      {node.children.map((ch) => (
        <PlanTreeRow key={ch.id} node={ch} depth={depth + 1} selectedId={selectedId} onSelect={onSelect} />
      ))}
    </div>
  );
}

function DetailKV({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return (
    <div className="flex items-center justify-between gap-2">
      <span className="text-[var(--text-muted)] shrink-0">{label}</span>
      <span className={`truncate text-right ${mono ? 'font-mono-code' : ''}`} title={value}>
        {value}
      </span>
    </div>
  );
}
