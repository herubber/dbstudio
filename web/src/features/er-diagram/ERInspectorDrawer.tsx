import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import ReactMarkdown, { defaultUrlTransform, type Components } from 'react-markdown';
import remarkGfm from 'remark-gfm';
import {
  AlertTriangle,
  BookOpen,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Copy,
  Crosshair,
  Edit3,
  Flashlight,
  GitBranch,
  Info,
  KeyRound,
  Layers,
  Link2,
  ListOrdered,
  Loader2,
  Play,
  Plus,
  RefreshCw,
  Search,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Table2,
  Trash2,
  X,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type ERLintReport,
  type ERNode,
  type ERScenario,
  type ERScenarioBinding,
  type ERScenarioRowHighlight,
  type ERScenarioSampleDataset,
  type ERScenarioStep,
  type ERScenarioValidationItem,
} from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { getEdgeColumnPairs, type ERFlowEdge } from './erEdges';
import { formatCompactDataType } from './ERTableEntityNode';
import { resolveCanvasTableNodeId } from './erCrossDbUtils';
import type { SavedERPayload } from './erPayloadCodec';
import { useERScenarioStore } from './erScenarioStore';

// --- 轻量离线 Remark AST 插件：解析 [[table]] / [[table.col]] / [[table.col|别名]]，严格跳过代码块与行内代码 ---

interface MdastNode {
  type: string;
  value?: string;
  url?: string;
  children?: MdastNode[];
}

const SKIP_MDAST_TYPES = new Set(['code', 'inlineCode', 'link', 'linkReference', 'definition', 'html']);

function splitTextWithEntityRefs(raw: string): MdastNode[] | null {
  if (!raw.includes('[[')) return null;
  const nodes: MdastNode[] = [];
  let cursor = 0;
  let i = 0;
  const n = raw.length;

  while (i < n) {
    if (raw[i] === '[' && i + 1 < n && raw[i + 1] === '[' && (i + 2 >= n || raw[i + 2] !== '[')) {
      const closeIdx = raw.indexOf(']]', i + 2);
      if (closeIdx > i + 2) {
        const inner = raw.slice(i + 2, closeIdx).trim();
        let target = inner;
        let alias = '';
        const barIdx = inner.indexOf('|');
        if (barIdx >= 0) {
          target = inner.slice(0, barIdx).trim();
          alias = inner.slice(barIdx + 1).trim();
        }
        // 过滤含空白、冒号或括号的非实体引用（如正则 [:digit:]）
        if (target && !/[\s:`[\]()]/.test(target) && !target.startsWith(':')) {
          if (i > cursor) {
            nodes.push({ type: 'text', value: raw.slice(cursor, i) });
          }
          nodes.push({
            type: 'link',
            url: `#er-ref:${encodeURIComponent(target)}`,
            children: [{ type: 'text', value: alias || target }],
          });
          i = closeIdx + 2;
          cursor = i;
          continue;
        }
      }
    }
    i += 1;
  }

  if (nodes.length === 0) return null;
  if (cursor < n) {
    nodes.push({ type: 'text', value: raw.slice(cursor) });
  }
  return nodes;
}

function transformMdastChildren(parent: MdastNode): void {
  if (!Array.isArray(parent.children) || SKIP_MDAST_TYPES.has(parent.type)) return;
  const nextChildren: MdastNode[] = [];
  let replaced = false;

  for (const child of parent.children) {
    if (child.type === 'text' && typeof child.value === 'string') {
      const split = splitTextWithEntityRefs(child.value);
      if (split) {
        nextChildren.push(...split);
        replaced = true;
        continue;
      }
    } else if (!SKIP_MDAST_TYPES.has(child.type)) {
      transformMdastChildren(child);
    }
    nextChildren.push(child);
  }

  if (replaced) {
    parent.children = nextChildren;
  }
}

function remarkEREntityRefs() {
  return (tree: MdastNode) => {
    transformMdastChildren(tree);
  };
}

function safeMarkdownUrlTransform(url: string): string {
  if (url.startsWith('#er-ref:')) return url;
  return defaultUrlTransform(url);
}

// --- 跨表同值联动高亮防低熵噪声辅助 ---

const LOW_ENTROPY_VALUES = new Set(['0', '1', 'true', 'false', 'y', 'n', 'yes', 'no', 't', 'f']);

function isLowEntropyValue(val: string): boolean {
  return LOW_ENTROPY_VALUES.has(val.trim().toLowerCase());
}

const CATEGORY_META: Record<
  string,
  { label: string; badgeCls: string }
> = {
  use_case: {
    label: '业务用例',
    badgeCls: 'bg-sky-500/15 text-sky-300 border-sky-500/35',
  },
  sample_data: {
    label: '联动数据',
    badgeCls: 'bg-emerald-500/15 text-emerald-300 border-emerald-500/35',
  },
  design_decision: {
    label: '架构决策',
    badgeCls: 'bg-purple-500/15 text-purple-300 border-purple-500/35',
  },
  edge_case: {
    label: '边界异常',
    badgeCls: 'bg-amber-500/15 text-amber-300 border-amber-500/35',
  },
  migration: {
    label: '演进迁移',
    badgeCls: 'bg-cyan-500/15 text-cyan-300 border-cyan-500/35',
  },
};

export interface ERInspectorDrawerProps {
  tabId: string;
  diagramId: string;
  driver?: string;
  primaryDatabase: string;
  defaultSchema: string;
  tableNodes: Array<{ id: string; entity: ERNode }>;
  edges: ERFlowEdge[];
  getActivePayload: () => SavedERPayload;
  onRequestSaveDiagramFirst: () => void;
  onRefreshScenarios: (updatedAtHint?: number) => Promise<void>;
  onFlyToNodeAndColumn: (nodeId: string, column?: string) => void;
  onTryRunScenarioSQL: (sqlText: string, preferredTargetTable?: string) => void;
}

interface LinkedCellSelection {
  value: string;
  colLower: string;
  lowEntropy: boolean;
}

const SampleDatasetsPanel = memo(function SampleDatasetsPanel({
  datasets,
  highlightedDatasetIndices,
  rowHighlights,
  tableNodes,
  primaryDatabase,
  defaultSchema,
  onFlyToTable,
}: {
  datasets: ERScenarioSampleDataset[];
  highlightedDatasetIndices?: number[];
  rowHighlights?: ERScenarioRowHighlight[];
  tableNodes: Array<{ id: string; entity: ERNode }>;
  primaryDatabase: string;
  defaultSchema: string;
  onFlyToTable: (tableRef: string, col?: string) => void;
}) {
  const [linkedCell, setLinkedCell] = useState<LinkedCellSelection | null>(null);

  if (!datasets || datasets.length === 0) return null;

  // 自动将 rowHighlights 涉及的 dataset_index 并入激活数据集，防止高亮行所在的数据表未被标亮
  const stepHighlightSet = (() => {
    const s = new Set<number>(highlightedDatasetIndices ?? []);
    for (const rh of rowHighlights ?? []) {
      s.add(rh.dataset_index);
    }
    return s.size > 0 ? s : null;
  })();

  const rowHighlightMap = new Map<
    string,
    { kind: 'added' | 'modified' | 'deprecated'; changedCols: Set<string>; note?: string }
  >();
  for (const rh of rowHighlights ?? []) {
    rowHighlightMap.set(`${rh.dataset_index}:${rh.row_index}`, {
      kind: rh.kind,
      changedCols: new Set((rh.changed_columns ?? []).map((c) => c.toLowerCase())),
      note: rh.note,
    });
  }

  return (
    <div className="space-y-2.5 pt-1">
      <div className="flex items-center justify-between text-[11px]">
        <span className="font-semibold text-[var(--text-secondary)] flex items-center gap-1">
          <Layers className="w-3.5 h-3.5 text-emerald-400" />
          多表联动示例数据（点击任意主键/外键值跨表同步高亮）
        </span>
        {linkedCell && (
          <button
            type="button"
            onClick={() => setLinkedCell(null)}
            className="px-1.5 py-0.5 rounded bg-amber-500/20 text-amber-200 text-[10px] hover:bg-amber-500/30 cursor-pointer"
          >
            清除联动值: {linkedCell.value}
          </button>
        )}
      </div>

      {datasets.map((ds, dIdx) => {
        const rows = ds.rows ?? [];
        if (rows.length === 0) return null;
        const hlSet = new Set((ds.highlight_columns ?? []).map((c) => c.toLowerCase()));
        const nid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, ds.table);
        const schemaNode = nid ? tableNodes.find((t) => t.id === nid)?.entity : undefined;

        // 列序：highlight_columns -> 表真实字段序 -> 行内其余键
        const presentKeyMap = new Map<string, string>();
        for (const r of rows) {
          for (const k of Object.keys(r ?? {})) {
            const low = k.toLowerCase();
            if (!presentKeyMap.has(low)) presentKeyMap.set(low, k);
          }
        }
        const colOrder: string[] = [];
        const seen = new Set<string>();
        const pushCol = (c: string) => {
          const low = c.toLowerCase();
          if (!seen.has(low) && presentKeyMap.has(low)) {
            seen.add(low);
            colOrder.push(presentKeyMap.get(low)!);
          }
        };
        for (const hc of ds.highlight_columns ?? []) pushCol(hc);
        for (const sc of schemaNode?.columns ?? []) pushCol(sc.name);
        for (const orig of presentKeyMap.values()) pushCol(orig);

        const isStepHighlighted = Boolean(stepHighlightSet?.has(dIdx));
        return (
          <div
            key={`${ds.table}-${dIdx}`}
            className={`rounded-lg border overflow-hidden transition-colors ${
              isStepHighlighted
                ? 'border-amber-400/80 ring-1 ring-amber-400/40 bg-[var(--bg-canvas)]'
                : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)]'
            }`}
          >
            <div className="px-2.5 py-1.5 bg-[var(--bg-elevated)]/75 border-b border-[var(--border-subtle)] flex items-center justify-between gap-2 text-[11px]">
              <button
                type="button"
                onClick={() => onFlyToTable(ds.table)}
                className="font-mono-code font-semibold text-sky-300 hover:text-sky-200 inline-flex items-center gap-1 cursor-pointer truncate"
                title="点击在画布居中定位该表"
              >
                <Crosshair className="w-3 h-3 shrink-0" />
                <span className="truncate">{ds.table}</span>
              </button>
              {ds.caption && (
                <span className="text-[10.5px] text-[var(--text-secondary)] truncate">{ds.caption}</span>
              )}
            </div>

            <div className="overflow-x-auto">
              <table className="w-full text-[11px] font-mono-code border-collapse">
                <thead>
                  <tr className="border-b border-[var(--border-subtle)] bg-[var(--bg-surface)]/60 text-left">
                    {colOrder.map((col) => {
                      const isHl = hlSet.has(col.toLowerCase());
                      return (
                        <th
                          key={col}
                          onClick={() => onFlyToTable(ds.table, col)}
                          className={`px-2 py-1 font-medium whitespace-nowrap cursor-pointer hover:text-sky-300 ${
                            isHl ? 'text-amber-300 bg-amber-500/10' : 'text-[var(--text-secondary)]'
                          }`}
                          title="点击飞镜闪烁该列"
                        >
                          {col}
                          {isHl ? ' ★' : ''}
                        </th>
                      );
                    })}
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border-subtle)]/50">
                  {rows.map((row, rIdx) => {
                    const rh = rowHighlightMap.get(`${dIdx}:${rIdx}`);
                    const rowBgCls =
                      rh?.kind === 'added'
                        ? 'bg-emerald-500/[0.13] hover:bg-emerald-500/[0.18]'
                        : rh?.kind === 'modified'
                          ? 'bg-amber-500/[0.10] hover:bg-amber-500/[0.16]'
                          : rh?.kind === 'deprecated'
                            ? 'bg-slate-500/[0.12] text-[var(--text-muted)] line-through hover:bg-slate-500/[0.18]'
                            : 'hover:bg-[var(--bg-hover)]/45';
                    return (
                      <tr key={rIdx} className={rowBgCls} title={rh?.note || undefined}>
                        {colOrder.map((col, colIdx) => {
                          const colLow = col.toLowerCase();
                          let val = row?.[col];
                          if (val === undefined && row) {
                            const hitKey = Object.keys(row).find((rk) => rk.toLowerCase() === colLow);
                            if (hitKey) val = row[hitKey];
                          }
                          const isNull = val === null || val === undefined;
                          const strVal = isNull ? '' : String(val);
                          const isMatched =
                            !isNull &&
                            linkedCell !== null &&
                            linkedCell.value === strVal &&
                            (!linkedCell.lowEntropy || linkedCell.colLower === colLow);
                          const isChangedCol = Boolean(
                            rh && rh.kind === 'modified' && rh.changedCols.has(colLow),
                          );

                          return (
                            <td
                              key={col}
                              onClick={() => {
                                if (isNull || !strVal.trim()) return;
                                setLinkedCell((prev) =>
                                  prev && prev.value === strVal && prev.colLower === colLow
                                    ? null
                                    : {
                                        value: strVal,
                                        colLower: colLow,
                                        lowEntropy: isLowEntropyValue(strVal),
                                      },
                                );
                              }}
                              className={`px-2 py-1 whitespace-nowrap max-w-[210px] truncate transition-colors ${
                                isNull
                                  ? 'text-[var(--text-muted)] italic'
                                  : isChangedCol
                                    ? 'bg-amber-400/30 text-amber-100 font-semibold ring-1 ring-inset ring-amber-400/80 cursor-pointer'
                                    : isMatched
                                      ? 'bg-amber-400/28 text-amber-100 font-semibold ring-1 ring-inset ring-amber-400 cursor-pointer'
                                      : hlSet.has(colLow)
                                        ? 'bg-amber-500/[0.04] text-[var(--text-primary)] hover:bg-amber-500/15 cursor-pointer'
                                        : 'text-[var(--text-primary)] hover:bg-amber-500/15 cursor-pointer'
                              }`}
                              title={isNull ? 'NULL' : `${col} = ${strVal}（点击跨表同值联动高亮）`}
                            >
                              {colIdx === 0 && rh && (
                                <span
                                  className={`inline-block mr-1.5 px-1 py-0 rounded text-[9.5px] font-bold no-underline ${
                                    rh.kind === 'added'
                                      ? 'bg-emerald-500/25 text-emerald-300 border border-emerald-500/40'
                                      : rh.kind === 'deprecated'
                                        ? 'bg-slate-500/25 text-slate-300 border border-slate-500/40'
                                        : 'bg-amber-500/25 text-amber-300 border border-amber-500/40'
                                  }`}
                                >
                                  {rh.kind === 'added' ? '+新增' : rh.kind === 'deprecated' ? '×废弃' : '~变更'}
                                </span>
                              )}
                              {isNull ? 'NULL' : strVal}
                            </td>
                          );
                        })}
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
            {(() => {
              const notes = rows
                .map((_, rIdx) => {
                  const rh = rowHighlightMap.get(`${dIdx}:${rIdx}`);
                  return rh?.note ? { rIdx, kind: rh.kind, note: rh.note } : null;
                })
                .filter((x): x is { rIdx: number; kind: 'added' | 'modified' | 'deprecated'; note: string } => x !== null);
              if (notes.length === 0) return null;
              return (
                <div className="px-2.5 py-1.5 border-t border-[var(--border-subtle)]/60 bg-[var(--bg-surface)]/55 space-y-0.5 text-[10.5px]">
                  {notes.map((n) => (
                    <div key={n.rIdx} className="text-[var(--text-secondary)] flex items-center gap-1.5">
                      <span
                        className={`px-1 rounded text-[9.5px] font-semibold shrink-0 ${
                          n.kind === 'added'
                            ? 'bg-emerald-500/20 text-emerald-300'
                            : n.kind === 'deprecated'
                              ? 'bg-slate-500/20 text-slate-300'
                              : 'bg-amber-500/20 text-amber-300'
                        }`}
                      >
                        行{n.rIdx + 1}
                      </span>
                      <span className="truncate">{n.note}</span>
                    </div>
                  ))}
                </div>
              );
            })()}
          </div>
        );
      })}
    </div>
  );
});

// --- 在线新建 / 编辑场景弹窗或内嵌表单 ---

interface ScenarioDraftForm {
  id?: string;
  title: string;
  category: string;
  tagsInput: string;
  bindings: ERScenarioBinding[];
  markdown: string;
  sampleDatasetsText: string;
  steps?: ERScenarioStep[];
}

function scenarioToDraftForm(sc?: ERScenario | null): ScenarioDraftForm {
  if (!sc) {
    return {
      title: '',
      category: 'use_case',
      tagsInput: '',
      bindings: [{ target: '', columns: [], role: '' }],
      markdown: '',
      sampleDatasetsText: '[]',
    };
  }
  return {
    id: sc.id,
    title: sc.title,
    category: sc.category || 'use_case',
    tagsInput: (sc.tags ?? []).join(', '),
    bindings:
      sc.bindings && sc.bindings.length > 0
        ? sc.bindings.map((b) => ({
            target: b.target,
            columns: [...(b.columns ?? [])],
            role: b.role ?? '',
          }))
        : [{ target: '', columns: [], role: '' }],
    markdown: sc.markdown ?? '',
    sampleDatasetsText: JSON.stringify(sc.sample_datasets ?? [], null, 2),
    steps: sc.steps ? sc.steps.map((st) => ({ ...st })) : undefined,
  };
}

export const ERInspectorDrawer = memo(function ERInspectorDrawer({
  tabId,
  diagramId,
  driver,
  primaryDatabase,
  defaultSchema,
  tableNodes,
  edges,
  getActivePayload,
  onRequestSaveDiagramFirst,
  onRefreshScenarios,
  onFlyToNodeAndColumn,
  onTryRunScenarioSQL,
}: ERInspectorDrawerProps) {
  const drawerOpen = useERScenarioStore((s) => s.tabs[tabId]?.drawerOpen ?? false);
  const drawerTab = useERScenarioStore((s) => s.tabs[tabId]?.drawerTab ?? 'scenarios');
  const scenarios = useERScenarioStore((s) => s.tabs[tabId]?.scenarios ?? []);
  const validation = useERScenarioStore((s) => s.tabs[tabId]?.validation ?? null);
  const loadingScenarios = useERScenarioStore((s) => s.tabs[tabId]?.loading ?? false);
  const activeScenarioId = useERScenarioStore((s) => s.tabs[tabId]?.activeScenarioId ?? null);
  const activeStepIndex = useERScenarioStore((s) => s.tabs[tabId]?.activeStepIndex ?? null);
  const oneHopNodeId = useERScenarioStore((s) => s.tabs[tabId]?.oneHopNodeId ?? null);
  const inspectedNodeId = useERScenarioStore((s) => s.tabs[tabId]?.inspectedNodeId ?? null);
  const scenarioFilterNodeId = useERScenarioStore((s) => s.tabs[tabId]?.scenarioFilterNodeId ?? null);

  const setDrawerOpen = useERScenarioStore((s) => s.setDrawerOpen);
  const setDrawerTab = useERScenarioStore((s) => s.setDrawerTab);
  const setInspectedNode = useERScenarioStore((s) => s.setInspectedNode);
  const setScenarioFilterNode = useERScenarioStore((s) => s.setScenarioFilterNode);
  const activateScenario = useERScenarioStore((s) => s.activateScenario);
  const setActiveStepIndex = useERScenarioStore((s) => s.setActiveStepIndex);
  const toggleOneHopSpotlight = useERScenarioStore((s) => s.toggleOneHopSpotlight);

  const [keyword, setKeyword] = useState('');
  const [categoryFilter, setCategoryFilter] = useState<string>('all');
  const [editingForm, setEditingForm] = useState<ScenarioDraftForm | null>(null);
  const [savingForm, setSavingForm] = useState(false);
  const [copiedCodeKey, setCopiedCodeKey] = useState<string | null>(null);
  const [inspectorColsExpanded, setInspectorColsExpanded] = useState(true);
  const [inspectorColSearch, setInspectorColSearch] = useState('');
  const [lintReport, setLintReport] = useState<ERLintReport | null>(null);
  const [lintLoading, setLintLoading] = useState(false);
  const [lintSeverityFilter, setLintSeverityFilter] = useState<'all' | 'error' | 'warning' | 'info'>('all');
  const [autoPlayingScenarioId, setAutoPlayingScenarioId] = useState<string | null>(null);
  const getActivePayloadRef = useRef(getActivePayload);
  getActivePayloadRef.current = getActivePayload;

  // 故事板自动播放导览定时器（每 2.8 秒自动推进聚光灯与行级 Diff 高亮）
  useEffect(() => {
    if (!autoPlayingScenarioId) return;
    if (autoPlayingScenarioId !== activeScenarioId) {
      setAutoPlayingScenarioId(null);
      return;
    }
    const sc = scenarios.find((s) => s.id === autoPlayingScenarioId);
    const stepLen = sc?.steps?.length ?? 0;
    if (stepLen <= 1) {
      setAutoPlayingScenarioId(null);
      return;
    }
    const timer = window.setInterval(() => {
      const curIdx = useERScenarioStore.getState().tabs[tabId]?.activeStepIndex ?? -1;
      setActiveStepIndex(tabId, (curIdx + 1) % stepLen);
    }, 2800);
    return () => window.clearInterval(timer);
  }, [autoPlayingScenarioId, activeScenarioId, scenarios, tabId, setActiveStepIndex]);

  // 仅基于表/列/注释/索引/连线结构生成签名：拖拽节点坐标 0 触发规范体检请求，保障 60fps
  const lintStructSig = useMemo(() => {
    const tPart = tableNodes
      .map(
        (t) =>
          `${t.id}:${t.entity.comment ?? ''}:${t.entity.columns
            .map((c) => `${c.name}|${c.data_type}|${c.is_primary_key ? 1 : 0}|${c.unique ? 1 : 0}|${c.comment ?? ''}`)
            .join(',')}:${(t.entity.indexes ?? []).map((ix) => `${ix.name}|${ix.columns.join('+')}|${ix.where ?? ''}`).join(',')}`,
      )
      .join(';');
    const ePart = edges
      .filter((e) => e.data?.origin !== 'annotation')
      .map((e) => `${e.id}:${e.source}->${e.target}:${e.data?.origin ?? ''}:${e.data?.relationKind ?? ''}:${e.data?.sourceColumn ?? ''}`)
      .join(';');
    return `${driver ?? ''}|${tPart}#${ePart}`;
  }, [driver, edges, tableNodes]);

  const runModelLint = useCallback(async () => {
    const payload = getActivePayloadRef.current();
    if (payload.nodes.length === 0) {
      setLintReport({
        score: 100,
        integrity_score: 100,
        doc_score: 100,
        index_score: 100,
        error_count: 0,
        warning_count: 0,
        info_count: 0,
        summary: {
          checked_tables: 0,
          external_table_count: 0,
          total_columns: 0,
          commented_tables: 0,
          commented_columns: 0,
        },
        issues: [],
      });
      return;
    }
    setLintLoading(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/lint', {
        body: {
          driver: driver || undefined,
          payload: payload as never,
        },
      });
      if (error || !data) {
        toast.error('表设计规范体检失败', extractApiError(error));
        return;
      }
      setLintReport(data);
    } finally {
      setLintLoading(false);
    }
  }, [driver]);

  // 仅当抽屉打开且切到「规范体检」页签时按结构签名 350ms 防抖自动体检
  useEffect(() => {
    if (!drawerOpen || drawerTab !== 'lint') return;
    const timer = window.setTimeout(() => {
      void runModelLint();
    }, 350);
    return () => window.clearTimeout(timer);
  }, [drawerOpen, drawerTab, lintStructSig, runModelLint]);

  const validationByScenarioId = useMemo(() => {
    const m = new Map<string, ERScenarioValidationItem>();
    for (const r of validation?.results ?? []) {
      m.set(r.scenario_id, r);
    }
    return m;
  }, [validation]);

  const effectiveInspectedNode = useMemo(() => {
    if (inspectedNodeId) {
      const hit = tableNodes.find((n) => n.id === inspectedNodeId);
      if (hit) return hit;
    }
    return tableNodes[0] ?? null;
  }, [inspectedNodeId, tableNodes]);

  // 计算每张表反向关联的场景清单
  const scenariosForNode = useMemo(() => {
    const byNode = new Map<string, ERScenario[]>();
    for (const sc of scenarios) {
      const touched = new Set<string>();
      for (const b of sc.bindings ?? []) {
        const nid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, b.target);
        if (nid) touched.add(nid);
      }
      for (const ds of sc.sample_datasets ?? []) {
        const nid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, ds.table);
        if (nid) touched.add(nid);
      }
      for (const nid of touched) {
        const arr = byNode.get(nid) ?? [];
        arr.push(sc);
        byNode.set(nid, arr);
      }
    }
    return byNode;
  }, [defaultSchema, primaryDatabase, scenarios, tableNodes]);

  const filteredScenarios = useMemo(() => {
    const q = keyword.trim().toLowerCase();
    const filterSet = scenarioFilterNodeId
      ? new Set((scenariosForNode.get(scenarioFilterNodeId) ?? []).map((s) => s.id))
      : null;

    return scenarios.filter((sc) => {
      if (filterSet && !filterSet.has(sc.id)) return false;
      if (categoryFilter !== 'all' && (sc.category || 'use_case') !== categoryFilter) return false;
      if (!q) return true;
      if (sc.title.toLowerCase().includes(q)) return true;
      if ((sc.markdown ?? '').toLowerCase().includes(q)) return true;
      if ((sc.tags ?? []).some((t) => t.toLowerCase().includes(q))) return true;
      if (
        (sc.bindings ?? []).some(
          (b) =>
            b.target.toLowerCase().includes(q) ||
            (b.role ?? '').toLowerCase().includes(q) ||
            (b.columns ?? []).some((c) => c.toLowerCase().includes(q)),
        )
      ) {
        return true;
      }
      return false;
    });
  }, [categoryFilter, keyword, scenarioFilterNodeId, scenarios, scenariosForNode]);

  const activeScenario = useMemo(
    () => (activeScenarioId ? scenarios.find((s) => s.id === activeScenarioId) ?? null : null),
    [activeScenarioId, scenarios],
  );

  const handleClickInlineEntityRef = (rawTarget: string) => {
    const trimmed = rawTarget.trim();
    if (!trimmed) return;
    const directNid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, trimmed);
    if (directNid) {
      onFlyToNodeAndColumn(directNid);
      return;
    }
    const dot = trimmed.lastIndexOf('.');
    if (dot > 0 && dot < trimmed.length - 1) {
      const tblPart = trimmed.slice(0, dot);
      const colPart = trimmed.slice(dot + 1);
      const nid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, tblPart);
      if (nid) {
        onFlyToNodeAndColumn(nid, colPart);
        return;
      }
    }
    toast.warning(`当前画布中未找到引用目标「${trimmed}」`);
  };

  const handleStartCreateScenario = () => {
    if (!diagramId) {
      toast.info('场景用例独立关联于已保存的 ER 图，请先保存当前 ER 图');
      onRequestSaveDiagramFirst();
      return;
    }
    const defaultTarget = effectiveInspectedNode?.entity.table ?? tableNodes[0]?.entity.table ?? '';
    setEditingForm({
      title: '',
      category: 'use_case',
      tagsInput: '',
      bindings: defaultTarget ? [{ target: defaultTarget, columns: [], role: '' }] : [],
      markdown: defaultTarget
        ? `### 业务背景\n围绕 [[${defaultTarget}]] 说明核心字段配合规则与状态流转。\n`
        : '',
      sampleDatasetsText: '[]',
    });
  };

  const handleSaveScenarioForm = async () => {
    if (!editingForm || !diagramId || savingForm) return;
    const title = editingForm.title.trim();
    if (!title) {
      toast.warning('请填写场景用例标题');
      return;
    }
    let parsedDatasets: ERScenarioSampleDataset[] = [];
    const dsRaw = editingForm.sampleDatasetsText.trim();
    if (dsRaw) {
      try {
        const parsed = JSON.parse(dsRaw) as unknown;
        if (!Array.isArray(parsed)) {
          toast.warning('示例数据集 JSON 顶层必须是数组（如 []）');
          return;
        }
        parsedDatasets = parsed as ERScenarioSampleDataset[];
      } catch (e) {
        toast.error('示例数据集 JSON 语法有误', e instanceof Error ? e.message : String(e));
        return;
      }
    }

    const cleanBindings: ERScenarioBinding[] = editingForm.bindings
      .map((b) => ({
        target: b.target.trim(),
        columns: (b.columns ?? []).map((c) => c.trim()).filter(Boolean),
        role: (b.role ?? '').trim() || undefined,
      }))
      .filter((b) => Boolean(b.target));

    const tags = editingForm.tagsInput
      .split(/[,，]/)
      .map((t) => t.trim())
      .filter(Boolean);

    setSavingForm(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/saved/{diagram_id}/scenarios', {
        params: { path: { diagram_id: diagramId } },
        body: {
          scenarios: [
            {
              id: editingForm.id || '',
              title,
              category: (editingForm.category || 'use_case') as ERScenario['category'],
              tags,
              bindings: cleanBindings,
              markdown: editingForm.markdown,
              sample_datasets: parsedDatasets,
              steps: editingForm.steps,
            },
          ],
        },
      });
      if (error || !data) {
        toast.error('保存场景用例失败', extractApiError(error));
        return;
      }
      const savedItem = data.scenarios?.[0];
      await onRefreshScenarios(data.scenarios_updated_at_ms);
      setEditingForm(null);
      if (savedItem?.id) {
        useERScenarioStore.getState().openDrawer(tabId, {
          tab: 'scenarios',
          activeScenarioId: savedItem.id,
        });
      }
      toast.success(`已保存场景用例「${title}」`);
    } finally {
      setSavingForm(false);
    }
  };

  const handleDeleteScenario = async (sc: ERScenario) => {
    if (!diagramId) return;
    const ok = await confirmAction({
      title: '删除业务场景用例',
      message: `确认删除用例「${sc.title}」？此操作不会影响画布表结构与连线。`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { data, error } = await apiClient.DELETE(
      '/api/v1/schema/er/saved/{diagram_id}/scenarios/{scenario_id}',
      {
        params: { path: { diagram_id: diagramId, scenario_id: sc.id } },
      },
    );
    if (error) {
      toast.error('删除场景用例失败', extractApiError(error));
      return;
    }
    await onRefreshScenarios(data?.scenarios_updated_at_ms);
    toast.info(`已删除场景用例「${sc.title}」`);
  };

  const buildMarkdownComponents = (preferredTargetTable?: string): Components => ({
    a: ({ href, children }) => {
      if (href && href.startsWith('#er-ref:')) {
        const rawRef = decodeURIComponent(href.slice('#er-ref:'.length));
        return (
          <button
            type="button"
            onClick={(e) => {
              e.preventDefault();
              handleClickInlineEntityRef(rawRef);
            }}
            className="inline-flex items-center gap-0.5 px-1.2 py-0.2 mx-0.5 rounded bg-sky-500/16 hover:bg-sky-500/28 border border-sky-400/40 text-sky-300 font-mono-code text-[11px] leading-snug cursor-pointer align-baseline transition-colors"
            title={`点击在左侧画布居中定位并闪烁 ${rawRef}`}
          >
            <Crosshair className="w-2.5 h-2.5 shrink-0" />
            <span>{children}</span>
          </button>
        );
      }
      return (
        <a
          href={href}
          target="_blank"
          rel="noopener noreferrer"
          className="text-sky-400 hover:underline break-all"
        >
          {children}
        </a>
      );
    },
    table: ({ children }) => (
      <div className="my-2 overflow-x-auto rounded-md border border-[var(--border-subtle)]">
        <table className="w-full text-[11px] border-collapse">{children}</table>
      </div>
    ),
    thead: ({ children }) => (
      <thead className="bg-[var(--bg-elevated)] text-[var(--text-secondary)] border-b border-[var(--border-subtle)]">
        {children}
      </thead>
    ),
    th: ({ children }) => <th className="px-2 py-1 text-left font-medium whitespace-nowrap">{children}</th>,
    td: ({ children }) => (
      <td className="px-2 py-1 border-t border-[var(--border-subtle)]/50 align-top">{children}</td>
    ),
    code: ({ className, children }) => {
      const text = String(children ?? '').replace(/\n$/, '');
      const langMatch = /language-([\w-]+)/.exec(className || '');
      const isBlock = Boolean(langMatch) || text.includes('\n');
      if (!isBlock) {
        return (
          <code className="px-1 py-0.2 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)]/80 font-mono-code text-[11px] text-amber-200">
            {children}
          </code>
        );
      }
      const lang = (langMatch?.[1] || '').toLowerCase();
      const isSQL = lang === 'sql' || lang === 'pgsql' || lang === 'mysql' || lang === 'plsql';
      const codeKey = `${lang}:${text.slice(0, 48)}`;
      return (
        <div className="my-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] overflow-hidden">
          <div className="px-2.5 py-1 bg-[var(--bg-elevated)]/80 border-b border-[var(--border-subtle)] flex items-center justify-between text-[10px] text-[var(--text-muted)]">
            <span className="font-mono-code uppercase">{lang || 'code'}</span>
            <div className="flex items-center gap-1.5">
              {isSQL && (
                <button
                  type="button"
                  onClick={() => onTryRunScenarioSQL(text, preferredTargetTable)}
                  className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded bg-emerald-500/18 hover:bg-emerald-500/30 border border-emerald-500/40 text-emerald-300 cursor-pointer"
                  title="在数据库查询页签中打开并试跑此 SQL（自动匹配跨库表所属连接）"
                >
                  <Play className="w-2.5 h-2.5" />
                  查询台试跑
                </button>
              )}
              <button
                type="button"
                onClick={() => {
                  void safeCopyText(text);
                  setCopiedCodeKey(codeKey);
                  window.setTimeout(() => setCopiedCodeKey(null), 1500);
                }}
                className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
              >
                {copiedCodeKey === codeKey ? (
                  <>
                    <Check className="w-2.5 h-2.5 text-emerald-400" /> 已复制
                  </>
                ) : (
                  <>
                    <Copy className="w-2.5 h-2.5" /> 复制
                  </>
                )}
              </button>
            </div>
          </div>
          <pre className="p-2.5 text-[11px] font-mono-code overflow-x-auto leading-relaxed text-[var(--text-primary)]">
            <code>{text}</code>
          </pre>
        </div>
      );
    },
    pre: ({ children }) => <>{children}</>,
    h1: ({ children }) => <h3 className="text-xs font-bold text-[var(--text-primary)] mt-2.5 mb-1">{children}</h3>,
    h2: ({ children }) => <h4 className="text-xs font-bold text-[var(--text-primary)] mt-2.5 mb-1">{children}</h4>,
    h3: ({ children }) => <h5 className="text-[11.5px] font-semibold text-sky-200 mt-2 mb-1">{children}</h5>,
    h4: ({ children }) => <h6 className="text-[11px] font-semibold text-[var(--text-primary)] mt-1.5 mb-0.5">{children}</h6>,
    p: ({ children }) => <p className="text-[11.5px] leading-relaxed text-[var(--text-primary)] my-1.5">{children}</p>,
    ul: ({ children }) => <ul className="list-disc pl-4 space-y-0.5 my-1.5 text-[11.5px]">{children}</ul>,
    ol: ({ children }) => <ol className="list-decimal pl-4 space-y-0.5 my-1.5 text-[11.5px]">{children}</ol>,
    blockquote: ({ children }) => (
      <blockquote className="pl-2.5 py-0.5 my-1.5 border-l-2 border-sky-400/60 bg-sky-500/[0.06] text-[var(--text-secondary)] rounded-r">
        {children}
      </blockquote>
    ),
  });

  if (!drawerOpen) return null;

  const driftTotal = (validation?.warning_count ?? 0) + (validation?.broken_count ?? 0);
  const inspectedEntity = effectiveInspectedNode?.entity ?? null;
  const inspectedRelatedEdges = effectiveInspectedNode
    ? edges.filter(
        (e) =>
          e.data?.origin !== 'annotation' &&
          (e.source === effectiveInspectedNode.id || e.target === effectiveInspectedNode.id),
      )
    : [];
  const inspectedRelatedScenarios = effectiveInspectedNode
    ? scenariosForNode.get(effectiveInspectedNode.id) ?? []
    : [];
  const isOneHopActiveOnInspected =
    Boolean(effectiveInspectedNode) && oneHopNodeId === effectiveInspectedNode?.id;

  return (
    <aside className="w-[430px] max-w-[46vw] shrink-0 h-full border-l border-[var(--border-strong)] bg-[var(--bg-surface)] flex flex-col select-text z-20">
      {/* 顶部双页签切换头 */}
      <div className="px-2.5 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 flex items-center justify-between gap-2 shrink-0">
        <div className="inline-flex rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-0.5 text-[11px]">
          <button
            type="button"
            onClick={() => setDrawerTab(tabId, 'scenarios')}
            className={`inline-flex items-center gap-1 px-2.5 py-1 rounded-md cursor-pointer transition-colors ${
              drawerTab === 'scenarios'
                ? 'bg-[var(--accent-primary)] text-white font-medium'
                : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
            }`}
          >
            <BookOpen className="w-3.5 h-3.5" />
            <span>场景用例</span>
            {scenarios.length > 0 && (
              <span className="px-1 rounded-full bg-black/25 text-[10px] font-mono-code">
                {scenarios.length}
              </span>
            )}
            {driftTotal > 0 && (
              <AlertTriangle className="w-3 h-3 text-amber-300" />
            )}
          </button>

          <button
            type="button"
            onClick={() => setDrawerTab(tabId, 'inspector')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded-md cursor-pointer transition-colors ${
              drawerTab === 'inspector'
                ? 'bg-[var(--accent-primary)] text-white font-medium'
                : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
            }`}
          >
            <ShieldCheck className="w-3.5 h-3.5" />
            <span>结构与约束</span>
          </button>

          <button
            type="button"
            onClick={() => setDrawerTab(tabId, 'lint')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded-md cursor-pointer transition-colors ${
              drawerTab === 'lint'
                ? 'bg-[var(--accent-primary)] text-white font-medium'
                : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
            }`}
            title="运行 9 项表设计规范体检（缺主键/缺注释/外键类型不兼容/外键缺索引/命名与冗余索引）"
          >
            <ShieldAlert className="w-3.5 h-3.5" />
            <span>规范体检</span>
            {lintReport && lintReport.error_count + lintReport.warning_count > 0 && (
              <span
                className={`px-1 rounded-full text-[10px] font-mono-code ${
                  lintReport.error_count > 0
                    ? 'bg-rose-500/30 text-rose-100'
                    : 'bg-amber-500/30 text-amber-100'
                }`}
              >
                {lintReport.error_count + lintReport.warning_count}
              </span>
            )}
          </button>
        </div>

        <button
          type="button"
          onClick={() => setDrawerOpen(tabId, false)}
          className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
          title="收起右侧检视抽屉"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      {/* ================= 页签 1：一等业务场景与示例数据 ================= */}
      {drawerTab === 'scenarios' && (
        <div className="flex-1 min-h-0 flex flex-col">
          {editingForm ? (
            /* 在线新建 / 编辑场景表单 */
            <div className="flex-1 overflow-y-auto p-3 space-y-3 text-xs">
              <div className="flex items-center justify-between pb-1 border-b border-[var(--border-subtle)]">
                <span className="font-semibold text-[var(--text-primary)]">
                  {editingForm.id ? '编辑业务场景用例' : '新建业务场景用例'}
                </span>
                <button
                  type="button"
                  onClick={() => setEditingForm(null)}
                  className="text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  取消返回
                </button>
              </div>

              <div className="space-y-1">
                <label className="text-[11px] text-[var(--text-secondary)]">场景标题 *</label>
                <input
                  value={editingForm.title}
                  onChange={(e) => setEditingForm((f) => (f ? { ...f, title: e.target.value } : f))}
                  placeholder="例如：用例：订单履约拆分与状态流转追溯"
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                />
              </div>

              <div className="grid grid-cols-2 gap-2">
                <div className="space-y-1">
                  <label className="text-[11px] text-[var(--text-secondary)]">类别</label>
                  <select
                    value={editingForm.category}
                    onChange={(e) => setEditingForm((f) => (f ? { ...f, category: e.target.value } : f))}
                    className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                  >
                    <option value="use_case">业务用例 (use_case)</option>
                    <option value="sample_data">联动数据 (sample_data)</option>
                    <option value="design_decision">架构决策 (design_decision)</option>
                    <option value="edge_case">边界异常 (edge_case)</option>
                    <option value="migration">演进迁移 (migration)</option>
                  </select>
                </div>
                <div className="space-y-1">
                  <label className="text-[11px] text-[var(--text-secondary)]">业务标签（逗号分隔）</label>
                  <input
                    value={editingForm.tagsInput}
                    onChange={(e) => setEditingForm((f) => (f ? { ...f, tagsInput: e.target.value } : f))}
                    placeholder="订单履约, 权限模型"
                    className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                  />
                </div>
              </div>

              {/* 多对多表与聚焦列绑定编辑器 */}
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <label className="text-[11px] text-[var(--text-secondary)]">
                    绑定表与聚焦列（激活聚光灯时自动高亮并临时展开）
                  </label>
                  <button
                    type="button"
                    onClick={() =>
                      setEditingForm((f) =>
                        f
                          ? {
                              ...f,
                              bindings: [
                                ...f.bindings,
                                { target: tableNodes[0]?.entity.table ?? '', columns: [], role: '' },
                              ],
                            }
                          : f,
                      )
                    }
                    className="inline-flex items-center gap-0.5 text-[11px] text-sky-400 hover:text-sky-300 cursor-pointer"
                  >
                    <Plus className="w-3 h-3" /> 添加绑定表
                  </button>
                </div>

                {editingForm.bindings.map((b, bIdx) => {
                  const nid = resolveCanvasTableNodeId(tableNodes, primaryDatabase, defaultSchema, b.target);
                  const targetNode = nid ? tableNodes.find((t) => t.id === nid)?.entity : undefined;
                  return (
                    <div
                      key={bIdx}
                      className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1.5"
                    >
                      <div className="grid grid-cols-[1fr_115px_24px] gap-1.5 items-center">
                        <select
                          value={b.target}
                          onChange={(e) => {
                            const val = e.target.value;
                            setEditingForm((f) =>
                              f
                                ? {
                                    ...f,
                                    bindings: f.bindings.map((it, idx) =>
                                      idx === bIdx ? { ...it, target: val, columns: [] } : it,
                                    ),
                                  }
                                : f,
                            );
                          }}
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code"
                        >
                          <option value="">-- 选择画布表 --</option>
                          {tableNodes.map((tn) => (
                            <option key={tn.id} value={tn.id}>
                              {tn.entity.table} ({tn.id})
                            </option>
                          ))}
                        </select>
                        <input
                          value={b.role ?? ''}
                          onChange={(e) => {
                            const val = e.target.value;
                            setEditingForm((f) =>
                              f
                                ? {
                                    ...f,
                                    bindings: f.bindings.map((it, idx) =>
                                      idx === bIdx ? { ...it, role: val } : it,
                                    ),
                                  }
                                : f,
                            );
                          }}
                          placeholder="业务角色短名"
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                        />
                        <button
                          type="button"
                          onClick={() =>
                            setEditingForm((f) =>
                              f
                                ? { ...f, bindings: f.bindings.filter((_, idx) => idx !== bIdx) }
                                : f,
                            )
                          }
                          className="p-1 rounded hover:bg-red-500/15 text-[var(--text-muted)] hover:text-red-400 cursor-pointer"
                        >
                          <X className="w-3 h-3" />
                        </button>
                      </div>

                      {targetNode && targetNode.columns.length > 0 && (
                        <div className="flex flex-wrap gap-1 pt-0.5">
                          {targetNode.columns.map((col) => {
                            const checked = (b.columns ?? []).some(
                              (c) => c.toLowerCase() === col.name.toLowerCase(),
                            );
                            return (
                              <button
                                key={col.name}
                                type="button"
                                onClick={() => {
                                  setEditingForm((f) => {
                                    if (!f) return f;
                                    return {
                                      ...f,
                                      bindings: f.bindings.map((it, idx) => {
                                        if (idx !== bIdx) return it;
                                        const cur = it.columns ?? [];
                                        const nextCols = checked
                                          ? cur.filter((c) => c.toLowerCase() !== col.name.toLowerCase())
                                          : [...cur, col.name];
                                        return { ...it, columns: nextCols };
                                      }),
                                    };
                                  });
                                }}
                                className={`px-1.5 py-0.5 rounded text-[10px] font-mono-code border cursor-pointer ${
                                  checked
                                    ? 'bg-sky-500/22 border-sky-400/60 text-sky-200 font-medium'
                                    : 'bg-[var(--bg-surface)] border-[var(--border-subtle)] text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                                }`}
                              >
                                {col.name}
                              </button>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>

              <div className="space-y-1">
                <label className="text-[11px] text-[var(--text-secondary)]">
                  Markdown 解析说明（支持 GFM 表格、```sql 代码块及 <code className="font-mono-code">[[表.列|别名]]</code> 点击飞镜）
                </label>
                <textarea
                  rows={8}
                  value={editingForm.markdown}
                  onChange={(e) => setEditingForm((f) => (f ? { ...f, markdown: e.target.value } : f))}
                  placeholder="支持使用 [[sys_org.org_id]] 引用画布表和列，点击即可飞镜闪烁定位..."
                  className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11.5px] font-mono-code leading-relaxed"
                />
              </div>

              <div className="space-y-1">
                <label className="text-[11px] text-[var(--text-secondary)]">
                  可选：结构化多表联动示例数据 JSON（<code className="font-mono-code">{`[{ "table": "表名", "caption": "说明", "highlight_columns": ["id"], "rows": [{"id": 1}] }]`}</code>）
                </label>
                <textarea
                  rows={5}
                  value={editingForm.sampleDatasetsText}
                  onChange={(e) =>
                    setEditingForm((f) => (f ? { ...f, sampleDatasetsText: e.target.value } : f))
                  }
                  className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] font-mono-code"
                />
              </div>

              <div className="flex justify-end gap-2 pt-1">
                <button
                  type="button"
                  onClick={() => setEditingForm(null)}
                  className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  取消
                </button>
                <button
                  type="button"
                  disabled={savingForm}
                  onClick={() => void handleSaveScenarioForm()}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-50 cursor-pointer"
                >
                  {savingForm && <Loader2 className="w-3 h-3 animate-spin" />}
                  保存用例
                </button>
              </div>
            </div>
          ) : (
            /* 场景列表 + 当前展开场景精读视图 */
            <>
              <div className="p-2.5 border-b border-[var(--border-subtle)] space-y-2 shrink-0">
                <div className="flex items-center gap-1.5">
                  <div className="relative flex-1">
                    <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
                    <input
                      value={keyword}
                      onChange={(e) => setKeyword(e.target.value)}
                      placeholder="搜用例标题 / 表名 / 字段 / 标签..."
                      className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
                    />
                  </div>
                  <button
                    type="button"
                    onClick={handleStartCreateScenario}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[11px] font-medium cursor-pointer shrink-0"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    新建用例
                  </button>
                </div>

                <div className="flex flex-wrap items-center gap-1 text-[10.5px]">
                  {(
                    [
                      ['all', '全部'],
                      ['use_case', '业务用例'],
                      ['sample_data', '联动数据'],
                      ['design_decision', '架构决策'],
                      ['edge_case', '边界异常'],
                      ['migration', '演进迁移'],
                    ] as const
                  ).map(([catKey, lbl]) => (
                    <button
                      key={catKey}
                      type="button"
                      onClick={() => setCategoryFilter(catKey)}
                      className={`px-1.5 py-0.5 rounded cursor-pointer ${
                        categoryFilter === catKey
                          ? 'bg-sky-500/22 text-sky-200 border border-sky-400/50 font-medium'
                          : 'bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                      }`}
                    >
                      {lbl}
                    </button>
                  ))}
                </div>

                {scenarioFilterNodeId && (
                  <div className="flex items-center justify-between px-2 py-1 rounded bg-sky-500/12 border border-sky-400/35 text-[11px] text-sky-200">
                    <span className="truncate">
                      仅看关联表：<strong className="font-mono-code">{scenarioFilterNodeId}</strong>
                    </span>
                    <button
                      type="button"
                      onClick={() => setScenarioFilterNode(tabId, null)}
                      className="text-[10px] underline hover:text-white cursor-pointer shrink-0"
                    >
                      显示全部
                    </button>
                  </div>
                )}
              </div>

              <div className="flex-1 overflow-y-auto p-2.5 space-y-2.5">
                {loadingScenarios ? (
                  <div className="py-10 flex items-center justify-center gap-2 text-xs text-[var(--text-muted)]">
                    <Loader2 className="w-4 h-4 animate-spin text-sky-400" />
                    正在加载场景用例与防漂移报告...
                  </div>
                ) : !diagramId ? (
                  <div className="p-4 rounded-xl border border-dashed border-[var(--border-strong)] bg-[var(--bg-canvas)]/50 text-center space-y-2">
                    <BookOpen className="w-6 h-6 mx-auto text-sky-400/80" />
                    <div className="text-xs font-medium text-[var(--text-primary)]">
                      保存 ER 图后即可添加或由 AI 生成一等场景用例
                    </div>
                    <p className="text-[11px] text-[var(--text-muted)] leading-relaxed">
                      支持多对多表/字段聚光灯绑定、<code className="font-mono-code">[[table.col]]</code> 双向飞镜定位与跨表同值联动示例数据；需要看表约束可直接切到上方「表结构与约束」页签。
                    </p>
                    <button
                      type="button"
                      onClick={onRequestSaveDiagramFirst}
                      className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] text-white text-xs font-medium cursor-pointer"
                    >
                      先命名保存当前 ER 图
                    </button>
                  </div>
                ) : filteredScenarios.length === 0 ? (
                  <div className="p-5 rounded-xl border border-dashed border-[var(--border-subtle)] text-center space-y-2 text-xs text-[var(--text-muted)]">
                    <Sparkles className="w-5 h-5 mx-auto text-sky-400/75" />
                    <div>
                      {scenarios.length === 0
                        ? '当前 ER 图暂无业务场景用例（可点击右上角「新建用例」或让 AI 通过 upsert_er_scenarios 批量写入）'
                        : '没有匹配当前筛选条件的场景用例'}
                    </div>
                  </div>
                ) : (
                  filteredScenarios.map((sc) => {
                    const isExpanded = activeScenario?.id === sc.id;
                    const cat = CATEGORY_META[sc.category || 'use_case'] ?? CATEGORY_META.use_case!;
                    const valItem = validationByScenarioId.get(sc.id);
                    const hasDrift = Boolean(valItem && valItem.issues && valItem.issues.length > 0);
                    const preferredTable = sc.bindings?.[0]?.target || sc.sample_datasets?.[0]?.table;

                    return (
                      <div
                        key={sc.id}
                        className={`rounded-xl border transition-colors overflow-hidden ${
                          isExpanded
                            ? 'border-sky-400/75 bg-[var(--bg-canvas)] shadow-lg'
                            : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)]/65 hover:border-[var(--border-strong)]'
                        }`}
                      >
                        {/* 折叠锚点标题栏（平时不挂载任何 Markdown DOM，点击才按需懒渲染并联动聚光灯） */}
                        <div
                          onClick={() => activateScenario(tabId, sc.id)}
                          className="p-2.5 cursor-pointer space-y-1.5"
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0 flex-1">
                              <div className="flex items-center gap-1.5 flex-wrap">
                                <span
                                  className={`px-1.5 py-0.2 rounded border text-[10px] font-medium ${cat.badgeCls}`}
                                >
                                  {cat.label}
                                </span>
                                <span className="text-xs font-semibold text-[var(--text-primary)] leading-snug">
                                  {sc.title}
                                </span>
                              </div>
                            </div>

                            <span
                              className={`shrink-0 inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded-full text-[10px] border ${
                                isExpanded
                                  ? 'bg-sky-500/25 border-sky-400 text-sky-200 font-medium'
                                  : 'bg-[var(--bg-elevated)] border-[var(--border-subtle)] text-[var(--text-muted)]'
                              }`}
                              title="点击展开用例解析并激活左侧画布聚光灯"
                            >
                              <Flashlight className="w-2.5 h-2.5" />
                              {isExpanded ? '聚光中' : `${sc.bindings?.length ?? 0} 表`}
                            </span>
                          </div>

                          {/* 标签与绑定表紧凑摘要 */}
                          {((sc.tags?.length ?? 0) > 0 || (sc.bindings?.length ?? 0) > 0 || hasDrift) && (
                            <div className="flex flex-wrap items-center gap-1">
                              {hasDrift && (
                                <span className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-amber-500/18 border border-amber-400/45 text-amber-300 text-[10px]">
                                  <AlertTriangle className="w-2.5 h-2.5" />
                                  漂移预警 ({valItem?.issues.length})
                                </span>
                              )}
                              {(sc.tags ?? []).map((t) => (
                                <span
                                  key={t}
                                  className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-secondary)]"
                                >
                                  #{t}
                                </span>
                              ))}
                              {!isExpanded &&
                                (sc.bindings ?? []).slice(0, 4).map((b, idx) => (
                                  <span
                                    key={`${b.target}-${idx}`}
                                    className="px-1.5 py-0.2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] font-mono-code text-[10px] text-[var(--text-muted)]"
                                  >
                                    {b.target}
                                  </span>
                                ))}
                            </div>
                          )}
                        </div>

                        {/* 按需懒渲染展开态：仅当前激活的 1 份用例挂载 Markdown AST 与示例数据网格 */}
                        {isExpanded && (
                          <div className="px-3 pb-3 pt-2 border-t border-[var(--border-subtle)] space-y-2.5 bg-[var(--bg-surface)]/40">
                            {/* 防漂移校验告警明细 */}
                            {hasDrift && valItem && (
                              <div className="p-2 rounded-lg bg-amber-500/12 border border-amber-400/40 space-y-1 text-[11px] text-amber-200">
                                <div className="font-semibold flex items-center gap-1">
                                  <ShieldAlert className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                                  检测到表结构/枚举变更引起的文档漂移：
                                </div>
                                {valItem.issues.map((iss, iIdx) => (
                                  <div key={iIdx} className="pl-4 text-[10.5px] leading-snug">
                                    • <span className="font-mono-code">[{iss.reference}]</span> {iss.message}
                                    {iss.suggestion ? `（${iss.suggestion}）` : ''}
                                  </div>
                                ))}
                              </div>
                            )}

                            {/* 分步演练故事板步进条（若该用例配有 steps[]，支持自动播放与红盾物理拦截凭证卡） */}
                            {(sc.steps?.length ?? 0) > 0 && (() => {
                              const steps = sc.steps!;
                              const inStepMode = activeStepIndex !== null && activeStepIndex >= 0 && activeStepIndex < steps.length;
                              const curStep = inStepMode ? steps[activeStepIndex!] : null;
                              const isCurBlocked = curStep?.step_kind === 'blocked';
                              const isAutoPlaying = autoPlayingScenarioId === sc.id;
                              return (
                                <div
                                  className={`p-2.5 rounded-lg border space-y-2 ${
                                    isCurBlocked
                                      ? 'border-rose-400/60 bg-rose-500/[0.10]'
                                      : 'border-sky-400/45 bg-sky-500/[0.08]'
                                  }`}
                                >
                                  <div className="flex items-center justify-between gap-2 text-[11px]">
                                    <span className={`font-semibold inline-flex items-center gap-1 ${isCurBlocked ? 'text-rose-200' : 'text-sky-200'}`}>
                                      <ListOrdered className={`w-3.5 h-3.5 ${isCurBlocked ? 'text-rose-400' : 'text-sky-400'}`} />
                                      分步演练故事板 ({inStepMode ? `${activeStepIndex! + 1}/${steps.length}` : `${steps.length} 步`})
                                    </span>
                                    <div className="flex items-center gap-1">
                                      {steps.length > 1 && (
                                        <button
                                          type="button"
                                          onClick={() => {
                                            if (isAutoPlaying) {
                                              setAutoPlayingScenarioId(null);
                                            } else {
                                              if (!inStepMode) setActiveStepIndex(tabId, 0);
                                              setAutoPlayingScenarioId(sc.id);
                                            }
                                          }}
                                          className={`px-1.5 py-0.5 rounded border text-[10px] cursor-pointer ${
                                            isAutoPlaying
                                              ? 'border-amber-400/60 bg-amber-500/25 text-amber-200'
                                              : 'border-sky-400/35 text-sky-200 hover:bg-sky-500/20'
                                          }`}
                                          title="每 2.8 秒自动切换下一步聚光灯与数据行 Diff"
                                        >
                                          {isAutoPlaying ? '暂停' : '自动播放'}
                                        </button>
                                      )}
                                      {inStepMode && (
                                        <button
                                          type="button"
                                          onClick={() => {
                                            setAutoPlayingScenarioId(null);
                                            setActiveStepIndex(tabId, null);
                                          }}
                                          className="px-1.5 py-0.5 rounded border border-sky-400/35 text-[10px] text-sky-200 hover:bg-sky-500/20 cursor-pointer"
                                        >
                                          全览
                                        </button>
                                      )}
                                      <button
                                        type="button"
                                        disabled={!inStepMode || activeStepIndex! <= 0}
                                        onClick={() => {
                                          setAutoPlayingScenarioId(null);
                                          setActiveStepIndex(tabId, Math.max(0, (activeStepIndex ?? 0) - 1));
                                        }}
                                        className="p-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-35 cursor-pointer"
                                        title="上一步"
                                      >
                                        <ChevronLeft className="w-3.5 h-3.5" />
                                      </button>
                                      <button
                                        type="button"
                                        onClick={() => {
                                          setAutoPlayingScenarioId(null);
                                          setActiveStepIndex(
                                            tabId,
                                            inStepMode ? Math.min(steps.length - 1, activeStepIndex! + 1) : 0,
                                          );
                                        }}
                                        disabled={inStepMode && activeStepIndex! >= steps.length - 1}
                                        className="px-1.5 py-0.5 rounded bg-sky-500/25 hover:bg-sky-500/40 text-sky-100 text-[10px] inline-flex items-center gap-0.5 disabled:opacity-35 cursor-pointer"
                                      >
                                        <span>{inStepMode ? '下一步' : '开始演练'}</span>
                                        <ChevronRight className="w-3 h-3" />
                                      </button>
                                    </div>
                                  </div>

                                  <div className="flex flex-wrap gap-1">
                                    {steps.map((st, sIdx) => {
                                      const isCur = inStepMode && activeStepIndex === sIdx;
                                      const isBlk = st.step_kind === 'blocked';
                                      return (
                                        <button
                                          key={sIdx}
                                          type="button"
                                          onClick={() => {
                                            setAutoPlayingScenarioId(null);
                                            setActiveStepIndex(tabId, isCur ? null : sIdx);
                                          }}
                                          title={st.title}
                                          className={`px-2 py-0.5 rounded-full text-[10px] font-medium border cursor-pointer transition-colors ${
                                            isCur
                                              ? isBlk
                                                ? 'bg-rose-500 border-rose-400 text-white'
                                                : 'bg-sky-500 border-sky-400 text-white'
                                              : isBlk
                                                ? 'bg-rose-500/10 border-rose-400/45 text-rose-300 hover:border-rose-400'
                                                : 'bg-[var(--bg-surface)] border-[var(--border-subtle)] text-[var(--text-secondary)] hover:border-sky-400/60'
                                          }`}
                                        >
                                          {isBlk ? '[拦截] ' : ''}
                                          {sIdx + 1}. {st.title.length > 16 ? `${st.title.slice(0, 16)}…` : st.title}
                                        </button>
                                      );
                                    })}
                                  </div>

                                  {curStep && (
                                    <div className={`pt-1 border-t space-y-1.5 text-[11px] ${isCurBlocked ? 'border-rose-400/30' : 'border-sky-400/25'}`}>
                                      <div className="font-semibold text-[var(--text-primary)]">{curStep.title}</div>
                                      {curStep.note && (
                                        <div className="text-[var(--text-secondary)] leading-relaxed">{curStep.note}</div>
                                      )}
                                      {isCurBlocked && (
                                        <div className="p-2 rounded-md border border-rose-400/50 bg-rose-950/35 space-y-1">
                                          <div className="text-[10.5px] font-semibold text-rose-300">
                                            已被数据库物理拦截 · 规则：{curStep.blocked_rule || '物理约束'}
                                          </div>
                                          {curStep.blocked_error && (
                                            <div className="text-[10px] font-mono-code text-rose-200/80 break-all">
                                              {curStep.blocked_error}
                                            </div>
                                          )}
                                        </div>
                                      )}
                                      {(curStep.focus_tables?.length ?? 0) > 0 && (
                                        <div className="flex flex-wrap gap-1 pt-0.5">
                                          {curStep.focus_tables!.map((ft) => (
                                            <button
                                              key={ft}
                                              type="button"
                                              onClick={() => handleClickInlineEntityRef(ft)}
                                              className="px-1.5 py-0.2 rounded bg-sky-500/20 border border-sky-400/45 text-[10px] font-mono-code text-sky-200 hover:bg-sky-500/30 cursor-pointer"
                                            >
                                              {ft}
                                            </button>
                                          ))}
                                        </div>
                                      )}
                                    </div>
                                  )}
                                </div>
                              );
                            })()}

                            {/* 绑定表与聚焦列可点击芯片 */}
                            {(sc.bindings?.length ?? 0) > 0 && (
                              <div className="space-y-1">
                                <div className="text-[10.5px] font-medium text-[var(--text-muted)]">
                                  关联实体与聚焦列（点击直接飞镜居中）：
                                </div>
                                <div className="flex flex-wrap gap-1.5">
                                  {sc.bindings.map((b, bIdx) => (
                                    <div
                                      key={`${b.target}-${bIdx}`}
                                      className="inline-flex flex-wrap items-center gap-1 px-2 py-1 rounded-md border border-sky-500/30 bg-sky-500/[0.07] text-[10.5px]"
                                    >
                                      <button
                                        type="button"
                                        onClick={() => handleClickInlineEntityRef(b.target)}
                                        className="font-mono-code font-semibold text-sky-300 hover:underline cursor-pointer"
                                      >
                                        {b.target}
                                      </button>
                                      {b.role && (
                                        <span className="text-[10px] text-[var(--text-secondary)]">
                                          ({b.role})
                                        </span>
                                      )}
                                      {(b.columns ?? []).map((col) => (
                                        <button
                                          key={col}
                                          type="button"
                                          onClick={() => handleClickInlineEntityRef(`${b.target}.${col}`)}
                                          className="px-1 py-0.1 rounded bg-[var(--bg-surface)] hover:bg-sky-500/25 text-[10px] font-mono-code text-sky-200 cursor-pointer"
                                          title={`飞镜并闪烁 ${b.target}.${col}`}
                                        >
                                          .{col}
                                        </button>
                                      ))}
                                    </div>
                                  ))}
                                </div>
                              </div>
                            )}

                            {/* 安全离线 GFM Markdown 渲染（零 rehype-raw，防 XSS） */}
                            {sc.markdown?.trim() && (
                              <div className="pt-0.5">
                                <ReactMarkdown
                                  remarkPlugins={[remarkGfm, remarkEREntityRefs]}
                                  urlTransform={safeMarkdownUrlTransform}
                                  components={buildMarkdownComponents(preferredTable)}
                                >
                                  {sc.markdown}
                                </ReactMarkdown>
                              </div>
                            )}

                            {/* 结构化多表同值联动示例数据网格（支持步骤级行 Diff 高亮） */}
                            <SampleDatasetsPanel
                              datasets={sc.sample_datasets ?? []}
                              highlightedDatasetIndices={
                                activeStepIndex !== null && sc.steps && sc.steps[activeStepIndex]
                                  ? (sc.steps[activeStepIndex]!.highlight_datasets ?? undefined)
                                  : undefined
                              }
                              rowHighlights={
                                activeStepIndex !== null && sc.steps && sc.steps[activeStepIndex]
                                  ? (sc.steps[activeStepIndex]!.row_highlights ?? undefined)
                                  : undefined
                              }
                              tableNodes={tableNodes}
                              primaryDatabase={primaryDatabase}
                              defaultSchema={defaultSchema}
                              onFlyToTable={(tbl, col) =>
                                handleClickInlineEntityRef(col ? `${tbl}.${col}` : tbl)
                              }
                            />

                            {/* 操作底栏 */}
                            <div className="pt-1.5 border-t border-[var(--border-subtle)]/70 flex items-center justify-between text-[11px]">
                              <button
                                type="button"
                                onClick={() => activateScenario(tabId, null)}
                                className="text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                              >
                                收起并退出聚光灯
                              </button>
                              <div className="flex items-center gap-2">
                                <button
                                  type="button"
                                  onClick={() => setEditingForm(scenarioToDraftForm(sc))}
                                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                                >
                                  <Edit3 className="w-3 h-3" /> 编辑
                                </button>
                                <button
                                  type="button"
                                  onClick={() => void handleDeleteScenario(sc)}
                                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/35 hover:bg-red-500/15 text-red-300 cursor-pointer"
                                >
                                  <Trash2 className="w-3 h-3" /> 删除
                                </button>
                              </div>
                            </div>
                          </div>
                        )}
                      </div>
                    );
                  })
                )}
              </div>
            </>
          )}
        </div>
      )}

      {/* ================= 页签 2：表结构与约束检视（Constraint Inspector） ================= */}
      {drawerTab === 'inspector' && (
        <div className="flex-1 min-h-0 flex flex-col">
          {tableNodes.length === 0 || !effectiveInspectedNode || !inspectedEntity ? (
            <div className="p-6 text-center text-xs text-[var(--text-muted)]">
              当前画布暂无表节点，拖入真实表或新建草稿表后即可检视完整约束与索引。
            </div>
          ) : (
            <>
              {/* 顶部表选择器 + 1 跳邻域聚光灯 + 飞镜定位 */}
              <div className="p-2.5 border-b border-[var(--border-subtle)] space-y-2 shrink-0">
                <div className="flex items-center gap-1.5">
                  <select
                    value={effectiveInspectedNode.id}
                    onChange={(e) => setInspectedNode(tabId, e.target.value)}
                    className="flex-1 min-w-0 px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs font-mono-code"
                  >
                    {tableNodes.map((tn) => {
                      const cCnt =
                        (tn.entity.checks?.length ?? 0) +
                        (tn.entity.indexes?.filter((ix) => Boolean(ix.where || ix.op_class)).length ?? 0);
                      return (
                        <option key={tn.id} value={tn.id}>
                          {tn.entity.schema ? `${tn.entity.schema}.` : ''}
                          {tn.entity.table}
                          {cCnt > 0 ? ` (⚡${cCnt})` : ''}
                        </option>
                      );
                    })}
                  </select>

                  <button
                    type="button"
                    onClick={() => onFlyToNodeAndColumn(effectiveInspectedNode.id)}
                    className="p-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                    title="将画布居中定位到此表"
                  >
                    <Crosshair className="w-3.5 h-3.5 text-sky-400" />
                  </button>

                  <button
                    type="button"
                    onClick={() => toggleOneHopSpotlight(tabId, effectiveInspectedNode.id)}
                    className={`inline-flex items-center gap-1 px-2 py-1.5 rounded border text-[11px] cursor-pointer shrink-0 ${
                      isOneHopActiveOnInspected
                        ? 'bg-sky-500/22 border-sky-400 text-sky-200 font-medium'
                        : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
                    }`}
                    title="在画布中仅高亮此表及其直接相连的 1 跳父表/子表与连线"
                  >
                    <Flashlight className="w-3.5 h-3.5 text-sky-400" />
                    1 跳聚光
                  </button>
                </div>

                {inspectedEntity.comment && (
                  <div className="text-[11px] text-[var(--text-secondary)] px-1 leading-snug">
                    {inspectedEntity.comment}
                  </div>
                )}
              </div>

              <div className="flex-1 overflow-y-auto p-2.5 space-y-3 text-xs">
                {/* 0. 完整字段与中文注释清单（大图紧凑模式下无需撑开画布即可全览全部列） */}
                <section className="space-y-1.5">
                  <div className="flex items-center justify-between gap-1.5">
                    <button
                      type="button"
                      onClick={() => setInspectorColsExpanded((v) => !v)}
                      className="font-semibold text-[var(--text-secondary)] hover:text-[var(--text-primary)] inline-flex items-center gap-1 cursor-pointer"
                    >
                      {inspectorColsExpanded ? (
                        <ChevronDown className="w-3.5 h-3.5 text-[var(--text-muted)]" />
                      ) : (
                        <ChevronRight className="w-3.5 h-3.5 text-[var(--text-muted)]" />
                      )}
                      <Table2 className="w-3.5 h-3.5 text-sky-400" />
                      <span>完整字段与注释 ({inspectedEntity.columns.length})</span>
                      {inspectedEntity.columns.every((c) => !(c.comment ?? '').trim()) && (
                        <span
                          className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[9.5px] font-normal text-[var(--text-muted)]"
                          title="该表所有字段在当前快照中均未写入数据库 COMMENT 注释"
                        >
                          无注释
                        </span>
                      )}
                    </button>
                    {inspectorColsExpanded && inspectedEntity.columns.length > 6 && (
                      <div className="relative w-36">
                        <Search className="w-3 h-3 absolute left-1.5 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
                        <input
                          type="text"
                          value={inspectorColSearch}
                          onChange={(e) => setInspectorColSearch(e.target.value)}
                          placeholder="筛列名/注释..."
                          className="w-full pl-5 pr-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10.5px] focus:outline-none focus:border-sky-400"
                        />
                      </div>
                    )}
                  </div>
                  {inspectorColsExpanded && (() => {
                    const q = inspectorColSearch.trim().toLowerCase();
                    const filteredCols = q
                      ? inspectedEntity.columns.filter(
                          (c) =>
                            c.name.toLowerCase().includes(q) ||
                            (c.data_type ?? '').toLowerCase().includes(q) ||
                            (c.comment ?? '').toLowerCase().includes(q),
                        )
                      : inspectedEntity.columns;
                    if (filteredCols.length === 0) {
                      return (
                        <div className="px-2.5 py-2 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
                          无匹配字段
                        </div>
                      );
                    }
                    return (
                      <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] divide-y divide-[var(--border-subtle)]/55 overflow-hidden">
                        {filteredCols.map((col) => (
                          <div
                            key={col.name}
                            className="px-2 py-1.5 hover:bg-[var(--bg-hover)]/45 space-y-0.5"
                          >
                            <div className="flex items-center justify-between gap-1.5 min-w-0">
                              <button
                                type="button"
                                onClick={() => onFlyToNodeAndColumn(effectiveInspectedNode.id, col.name)}
                                className="inline-flex items-center gap-1 min-w-0 font-mono-code font-medium text-[11px] text-[var(--text-primary)] hover:text-sky-300 cursor-pointer text-left"
                                title="点击在画布中定位并高亮此字段"
                              >
                                {col.is_primary_key ? (
                                  <KeyRound className="w-3 h-3 text-[var(--accent-warning)] shrink-0" />
                                ) : col.is_foreign_key ? (
                                  <Link2 className="w-3 h-3 text-purple-400 shrink-0" />
                                ) : (
                                  <span className="w-3 shrink-0" />
                                )}
                                <span className="truncate">{col.name}</span>
                              </button>
                              <span
                                className="text-[10px] font-mono-code text-[var(--text-muted)] shrink-0 max-w-[46%] truncate"
                                title={col.data_type}
                              >
                                {formatCompactDataType(col.data_type)}
                              </span>
                            </div>

                            {/* 约束徽标与安全语义标签 */}
                            <div className="pl-4 flex flex-wrap items-center gap-1 text-[9.5px]">
                              {!col.nullable && (
                                <span className="px-1 py-0.1 rounded bg-rose-500/14 text-rose-300 font-mono-code">
                                  NOT NULL
                                </span>
                              )}
                              {col.unique && !col.is_primary_key && (
                                <span className="px-1 py-0.1 rounded bg-emerald-500/14 text-emerald-300 font-mono-code">
                                  UNIQUE
                                </span>
                              )}
                              {col.auto_increment && (
                                <span className="px-1 py-0.1 rounded bg-sky-500/14 text-sky-300 font-mono-code">
                                  AUTO
                                </span>
                              )}
                              {col.default_expr && (
                                <span
                                  className="px-1 py-0.1 rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)] font-mono-code max-w-[180px] truncate"
                                  title={`默认值: ${col.default_expr}`}
                                >
                                  = {col.default_expr}
                                </span>
                              )}
                              {(col.semantic_tags ?? []).map((tg) => (
                                <span
                                  key={tg}
                                  className="px-1 py-0.1 rounded bg-amber-500/15 border border-amber-500/35 text-amber-200"
                                >
                                  {tg === 'encrypted'
                                    ? '密文'
                                    : tg === 'blind_index'
                                      ? '盲索引'
                                      : tg === 'masked'
                                        ? '脱敏'
                                        : tg === 'immutable'
                                          ? '不可变'
                                          : tg === 'business_key'
                                            ? '业务键'
                                            : tg}
                                </span>
                              ))}
                            </div>

                            {col.comment && (
                              <div className="pl-4 text-[10.5px] leading-snug text-[var(--text-secondary)] break-words whitespace-normal">
                                {col.comment}
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    );
                  })()}
                </section>

                {/* 1. CHECK 约束 */}
                <section className="space-y-1.5">
                  <div className="font-semibold text-[var(--text-secondary)] flex items-center justify-between">
                    <span className="inline-flex items-center gap-1">
                      <Zap className="w-3.5 h-3.5 text-amber-400" />
                      CHECK 业务不变式约束 ({inspectedEntity.checks?.length ?? 0})
                    </span>
                  </div>
                  {!inspectedEntity.checks || inspectedEntity.checks.length === 0 ? (
                    <div className="px-2.5 py-2 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
                      未定义表级 CHECK 约束
                    </div>
                  ) : (
                    <div className="space-y-1.5">
                      {inspectedEntity.checks.map((ck, idx) => (
                        <div
                          key={`${ck.name}-${idx}`}
                          className="p-2 rounded-lg border border-amber-500/30 bg-amber-500/[0.06] space-y-1"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-mono-code font-semibold text-amber-300 text-[11px] truncate">
                              {ck.name || `check_${idx + 1}`}
                            </span>
                            <button
                              type="button"
                              onClick={() => {
                                void safeCopyText(ck.expression);
                                toast.info('已复制 CHECK 表达式');
                              }}
                              className="text-[10px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                            >
                              复制
                            </button>
                          </div>
                          <pre className="text-[11px] font-mono-code text-[var(--text-primary)] whitespace-pre-wrap break-words leading-snug">
                            {ck.expression}
                          </pre>
                        </div>
                      ))}
                    </div>
                  )}
                </section>

                {/* 2. 索引（突出部分唯一索引 WHERE 与操作符类 OpClass） */}
                <section className="space-y-1.5">
                  <div className="font-semibold text-[var(--text-secondary)] flex items-center gap-1">
                    <KeyRound className="w-3.5 h-3.5 text-sky-400" />
                    索引与部分唯一约束 ({inspectedEntity.indexes?.length ?? 0})
                  </div>
                  {!inspectedEntity.indexes || inspectedEntity.indexes.length === 0 ? (
                    <div className="px-2.5 py-2 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
                      除主键外无二级索引
                    </div>
                  ) : (
                    <div className="space-y-1.5">
                      {inspectedEntity.indexes.map((ix, idx) => (
                        <div
                          key={`${ix.name}-${idx}`}
                          className="p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1"
                        >
                          <div className="flex items-center justify-between gap-1.5 flex-wrap">
                            <span className="font-mono-code font-semibold text-[11px] text-[var(--text-primary)] break-all">
                              {ix.name}
                            </span>
                            <div className="flex items-center gap-1">
                              {ix.unique && (
                                <span className="px-1.5 py-0.2 rounded bg-emerald-500/18 text-emerald-300 text-[9.5px] font-medium">
                                  UNIQUE
                                </span>
                              )}
                              {ix.index_type && (
                                <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] text-[9.5px] font-mono-code uppercase">
                                  {ix.index_type}
                                </span>
                              )}
                              {ix.op_class && (
                                <span
                                  className="px-1.5 py-0.2 rounded bg-purple-500/18 text-purple-300 text-[9.5px] font-mono-code"
                                  title="自定义操作符类 / 向量距离度量"
                                >
                                  {ix.op_class}
                                </span>
                              )}
                            </div>
                          </div>

                          <div className="flex flex-wrap gap-1">
                            {(ix.columns ?? []).map((col) => (
                              <button
                                key={col}
                                type="button"
                                onClick={() => onFlyToNodeAndColumn(effectiveInspectedNode.id, col)}
                                className="px-1.5 py-0.2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] hover:border-sky-400 text-[10.5px] font-mono-code text-sky-200 cursor-pointer"
                              >
                                {col}
                              </button>
                            ))}
                          </div>

                          {ix.where && (
                            <div className="mt-1 px-2 py-1 rounded bg-amber-500/10 border border-amber-500/30 font-mono-code text-[10.5px] text-amber-200 break-words">
                              WHERE {ix.where}
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </section>

                {/* 3. 生成列 / 计算列 */}
                {inspectedEntity.columns.some((c) => Boolean(c.generated_expr)) && (
                  <section className="space-y-1.5">
                    <div className="font-semibold text-[var(--text-secondary)]">计算 / 生成列</div>
                    <div className="space-y-1">
                      {inspectedEntity.columns
                        .filter((c) => Boolean(c.generated_expr))
                        .map((c) => (
                          <div
                            key={c.name}
                            className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px]"
                          >
                            <div className="flex items-center justify-between">
                              <span className="text-sky-300 font-semibold">{c.name}</span>
                              <span className="text-[10px] text-[var(--text-muted)]">
                                {c.generated_stored ? 'STORED' : 'VIRTUAL'}
                              </span>
                            </div>
                            <div className="text-[var(--text-secondary)] mt-0.5 break-words">
                              AS ({c.generated_expr})
                            </div>
                          </div>
                        ))}
                    </div>
                  </section>
                )}

                {/* 3.5 字段安全语义标注清单 */}
                {inspectedEntity.columns.some((c) => (c.semantic_tags?.length ?? 0) > 0) && (
                  <section className="space-y-1.5">
                    <div className="font-semibold text-[var(--text-secondary)]">字段安全语义标注</div>
                    <div className="space-y-1">
                      {inspectedEntity.columns
                        .filter((c) => (c.semantic_tags?.length ?? 0) > 0)
                        .map((c) => (
                          <div
                            key={c.name}
                            className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] flex items-center justify-between gap-2 text-[11px]"
                          >
                            <button
                              type="button"
                              onClick={() => onFlyToNodeAndColumn(effectiveInspectedNode.id, c.name)}
                              className="font-mono-code text-sky-300 hover:underline cursor-pointer truncate"
                            >
                              {c.name}
                            </button>
                            <div className="flex flex-wrap items-center gap-1 shrink-0">
                              {(c.semantic_tags ?? []).map((tg) => (
                                <span
                                  key={tg}
                                  className="px-1.5 py-0.2 rounded bg-amber-500/15 border border-amber-500/35 text-amber-200 text-[10px]"
                                >
                                  {tg === 'encrypted'
                                    ? '密文'
                                    : tg === 'blind_index'
                                      ? '盲索引'
                                      : tg === 'masked'
                                        ? '脱敏'
                                        : tg === 'immutable'
                                          ? '不可变'
                                          : tg === 'business_key'
                                            ? '业务键'
                                            : tg}
                                </span>
                              ))}
                            </div>
                          </div>
                        ))}
                    </div>
                  </section>
                )}

                {/* 4. 关联边与外键级联规则（出向 + 入向） */}
                <section className="space-y-1.5">
                  <div className="font-semibold text-[var(--text-secondary)] flex items-center gap-1">
                    <GitBranch className="w-3.5 h-3.5 text-purple-400" />
                    画布关联与级联动作 ({inspectedRelatedEdges.length})
                  </div>
                  {inspectedRelatedEdges.length === 0 ? (
                    <div className="px-2.5 py-2 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
                      当前画布无连接到此表的外键或弱关联
                    </div>
                  ) : (
                    <div className="space-y-1.5">
                      {inspectedRelatedEdges.map((e) => {
                        const isOutgoing = e.source === effectiveInspectedNode.id;
                        const peerId = isOutgoing ? e.target : e.source;
                        const pairs = getEdgeColumnPairs(e.data);
                        const origin = e.data?.origin ?? 'custom';
                        const kindBadge =
                          origin === 'fk'
                            ? '物理 FK'
                            : e.data?.relationKind === 'planned_fk'
                              ? '规划 FK'
                              : '弱关联';
                        return (
                          <div
                            key={e.id}
                            className="p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1 text-[11px]"
                          >
                            <div className="flex items-center justify-between gap-1.5">
                              <button
                                type="button"
                                onClick={() => {
                                  setInspectedNode(tabId, peerId);
                                  onFlyToNodeAndColumn(peerId);
                                }}
                                className="font-mono-code font-semibold text-sky-300 hover:underline cursor-pointer truncate"
                              >
                                {isOutgoing ? `→ ${peerId}` : `← ${peerId}`}
                              </button>
                              <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-secondary)] shrink-0">
                                {kindBadge} · {e.data?.cardinality || 'N:1'}
                              </span>
                            </div>
                            {pairs.length > 0 && (
                              <div className="font-mono-code text-[10.5px] text-[var(--text-secondary)]">
                                {pairs.map((p) => `${p.sourceColumn} → ${p.targetColumn}`).join(', ')}
                              </div>
                            )}
                            {(e.data?.onDelete || e.data?.onUpdate) && (
                              <div className="flex flex-wrap gap-1.5 text-[10px] font-mono-code text-amber-300">
                                {e.data.onDelete && <span>ON DELETE {e.data.onDelete}</span>}
                                {e.data.onUpdate && <span>ON UPDATE {e.data.onUpdate}</span>}
                              </div>
                            )}
                            {e.data?.note && (
                              <div className="text-[10.5px] text-[var(--text-muted)]">{e.data.note}</div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </section>

                {/* 5. 反向引用此表的全部业务场景用例 */}
                <section className="space-y-1.5">
                  <div className="font-semibold text-[var(--text-secondary)] flex items-center gap-1">
                    <BookOpen className="w-3.5 h-3.5 text-sky-400" />
                    涉及此表的业务场景用例 ({inspectedRelatedScenarios.length})
                  </div>
                  {inspectedRelatedScenarios.length === 0 ? (
                    <div className="px-2.5 py-2 rounded border border-dashed border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
                      暂无场景用例绑定此表
                    </div>
                  ) : (
                    <div className="space-y-1">
                      {inspectedRelatedScenarios.map((sc) => (
                        <button
                          key={sc.id}
                          type="button"
                          onClick={() => {
                            useERScenarioStore.getState().openDrawer(tabId, {
                              tab: 'scenarios',
                              activeScenarioId: sc.id,
                            });
                          }}
                          className="w-full px-2.5 py-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:border-sky-400/60 text-left flex items-center justify-between gap-2 cursor-pointer"
                        >
                          <span className="text-[11px] font-medium text-[var(--text-primary)] truncate">
                            {sc.title}
                          </span>
                          <Flashlight className="w-3 h-3 text-sky-400 shrink-0" />
                        </button>
                      ))}
                    </div>
                  )}
                </section>
              </div>
            </>
          )}
        </div>
      )}
      {/* ================= 页签 3：表设计规范体检（Model Check / 9 项规则） ================= */}
      {drawerTab === 'lint' && (
        <div className="flex-1 min-h-0 flex flex-col">
          <div className="p-2.5 border-b border-[var(--border-subtle)] space-y-2 shrink-0 bg-[var(--bg-canvas)]/60">
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <span
                  className={`px-2 py-0.5 rounded-md font-mono-code text-sm font-bold border ${
                    !lintReport
                      ? 'border-[var(--border-subtle)] text-[var(--text-muted)]'
                      : lintReport.score >= 85
                        ? 'border-emerald-500/50 bg-emerald-500/15 text-emerald-300'
                        : lintReport.score >= 60
                          ? 'border-amber-500/50 bg-amber-500/15 text-amber-300'
                          : 'border-rose-500/50 bg-rose-500/15 text-rose-300'
                  }`}
                >
                  {lintReport ? `${lintReport.score} 分` : '--'}
                </span>
                <div className="text-[11px] text-[var(--text-secondary)] leading-tight">
                  <div>模型规范健康分（9 项规则）</div>
                  {lintReport && (
                    <div className="text-[10px] text-[var(--text-muted)]">
                      结构 {lintReport.integrity_score} · 文档 {lintReport.doc_score} · 索引 {lintReport.index_score} | 表注释{' '}
                      {lintReport.summary.commented_tables}/{lintReport.summary.checked_tables} · 列注释{' '}
                      {lintReport.summary.commented_columns}/{lintReport.summary.total_columns}
                    </div>
                  )}
                </div>
              </div>
              <button
                type="button"
                disabled={lintLoading}
                onClick={() => void runModelLint()}
                className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer disabled:opacity-45"
                title="立即重新执行表设计规范体检"
              >
                <RefreshCw className={`w-3 h-3 ${lintLoading ? 'animate-spin' : ''}`} />
                重检
              </button>
            </div>

            {lintReport && (
              <div className="flex items-center gap-1 text-[10.5px]">
                {(
                  [
                    { key: 'all', label: `全部 (${lintReport.issues.length})` },
                    { key: 'error', label: `严重 (${lintReport.error_count})` },
                    { key: 'warning', label: `警告 (${lintReport.warning_count})` },
                    { key: 'info', label: `提示 (${lintReport.info_count})` },
                  ] as const
                ).map((tabItem) => (
                  <button
                    key={tabItem.key}
                    type="button"
                    onClick={() => setLintSeverityFilter(tabItem.key)}
                    className={`px-2 py-0.5 rounded border cursor-pointer transition-colors ${
                      lintSeverityFilter === tabItem.key
                        ? 'border-sky-400/70 bg-sky-500/20 text-sky-200 font-medium'
                        : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {tabItem.label}
                  </button>
                ))}
              </div>
            )}
          </div>

          <div className="flex-1 overflow-y-auto p-2.5 space-y-2 text-xs">
            {lintLoading && !lintReport ? (
              <div className="py-10 flex items-center justify-center gap-2 text-[var(--text-muted)]">
                <Loader2 className="w-4 h-4 animate-spin text-sky-400" />
                正在执行表设计规范体检...
              </div>
            ) : !lintReport || lintReport.issues.length === 0 ? (
              <div className="py-10 px-4 text-center space-y-2">
                <CheckCircle2 className="w-8 h-8 mx-auto text-emerald-400 opacity-90" />
                <div className="text-xs font-medium text-emerald-300">全部 9 项表设计规范体检零告警</div>
                <div className="text-[11px] text-[var(--text-muted)]">
                  当前视图内表结构主键、注释、外键类型、索引与命名均符合最佳实践。
                </div>
              </div>
            ) : (
              lintReport.issues
                .filter((iss) => lintSeverityFilter === 'all' || iss.severity === lintSeverityFilter)
                .map((iss, idx) => {
                  const isErr = iss.severity === 'error';
                  const isWarn = iss.severity === 'warning';
                  return (
                    <div
                      key={`${iss.rule_id}-${iss.node_id}-${iss.column ?? idx}-${idx}`}
                      className={`p-2.5 rounded-lg border space-y-1.5 ${
                        isErr
                          ? 'border-rose-500/45 bg-rose-500/[0.07]'
                          : isWarn
                            ? 'border-amber-500/40 bg-amber-500/[0.06]'
                            : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)]'
                      }`}
                    >
                      <div className="flex items-start justify-between gap-2">
                        <button
                          type="button"
                          onClick={() => onFlyToNodeAndColumn(iss.node_id, iss.column)}
                          className="inline-flex items-center gap-1 font-mono-code font-semibold text-[11px] text-sky-300 hover:underline cursor-pointer text-left min-w-0"
                          title="点击在画布中居中定位并高亮对应表/列"
                        >
                          {isErr ? (
                            <ShieldAlert className="w-3.5 h-3.5 text-rose-400 shrink-0" />
                          ) : isWarn ? (
                            <AlertTriangle className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                          ) : (
                            <Info className="w-3.5 h-3.5 text-sky-400 shrink-0" />
                          )}
                          <span className="truncate">
                            {iss.table}
                            {iss.column && (!iss.columns || iss.columns.length <= 1) ? `.${iss.column}` : ''}
                          </span>
                        </button>
                        <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] font-mono-code text-[9.5px] text-[var(--text-muted)] shrink-0">
                          {iss.rule_id}
                        </span>
                      </div>
                      <div className="text-[11px] text-[var(--text-primary)] leading-snug">{iss.message}</div>
                      {iss.columns && iss.columns.length > 1 && (
                        <div className="flex flex-wrap gap-1 pt-0.5">
                          {iss.columns.slice(0, 12).map((col) => (
                            <button
                              key={col}
                              type="button"
                              onClick={() => onFlyToNodeAndColumn(iss.node_id, col)}
                              className="px-1.5 py-0.2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] hover:border-sky-400 text-[10px] font-mono-code text-sky-200 cursor-pointer"
                            >
                              {col}
                            </button>
                          ))}
                          {iss.columns.length > 12 && (
                            <span className="text-[10px] text-[var(--text-muted)] self-center">
                              +{iss.columns.length - 12} 列
                            </span>
                          )}
                        </div>
                      )}
                      {iss.suggestion && (
                        <div className="text-[10.5px] text-[var(--text-secondary)] leading-snug">
                          建议：{iss.suggestion}
                        </div>
                      )}
                    </div>
                  );
                })
            )}
          </div>
        </div>
      )}
    </aside>
  );
});

export default ERInspectorDrawer;
