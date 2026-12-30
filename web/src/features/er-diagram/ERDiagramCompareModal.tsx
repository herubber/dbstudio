import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  Background,
  Controls,
  Handle,
  Position,
  ReactFlow,
  ReactFlowProvider,
  type Edge,
  type Node,
  type NodeProps,
  type ReactFlowInstance,
  type Viewport,
} from '@xyflow/react';
import {
  CheckCircle2,
  Copy,
  Crosshair,
  GitCompareArrows,
  Layers,
  Link2,
  Loader2,
  Table2,
  Unlink2,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type ERDiagramCompareResult,
  type ERDiagramTableDiff,
  type ERNode,
} from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';

type CompareNodeStatus = 'identical' | 'different' | 'left_only' | 'right_only';

interface CompareTableNodeData extends Record<string, unknown> {
  entity: ERNode;
  status: CompareNodeStatus;
  selected: boolean;
  onSelect: (tableKey: string) => void;
  tableKey: string;
}

type CompareTableFlowNode = Node<CompareTableNodeData, 'compareTable'>;

const STATUS_STYLE: Record<
  CompareNodeStatus,
  { border: string; headerBg: string; badge: string; label: string }
> = {
  identical: {
    border: 'border-emerald-500/60',
    headerBg: 'bg-emerald-500/15 text-emerald-200',
    badge: 'bg-emerald-500/20 text-emerald-300 border-emerald-500/45',
    label: '同构',
  },
  different: {
    border: 'border-amber-400/80',
    headerBg: 'bg-amber-500/20 text-amber-200',
    badge: 'bg-amber-500/20 text-amber-200 border-amber-400/50',
    label: '异列',
  },
  left_only: {
    border: 'border-sky-400/80',
    headerBg: 'bg-sky-500/20 text-sky-200',
    badge: 'bg-sky-500/20 text-sky-200 border-sky-400/50',
    label: '仅左',
  },
  right_only: {
    border: 'border-rose-400/80',
    headerBg: 'bg-rose-500/20 text-rose-200',
    badge: 'bg-rose-500/20 text-rose-200 border-rose-400/50',
    label: '仅右',
  },
};

const CompareTableNodeView = memo(function CompareTableNodeView({
  data,
}: NodeProps<CompareTableFlowNode>) {
  const st = STATUS_STYLE[data.status] ?? STATUS_STYLE.identical;
  const cols = data.entity.columns ?? [];
  const previewCols = cols.slice(0, 8);
  const rest = Math.max(0, cols.length - previewCols.length);

  return (
    <div
      onClick={() => data.onSelect(data.tableKey)}
      className={`rounded-lg border-2 bg-[var(--bg-surface)] shadow-md overflow-hidden cursor-pointer select-none transition-all ${st.border} ${
        data.selected ? 'ring-2 ring-white/80 scale-[1.01]' : ''
      }`}
      style={{ width: 236 }}
    >
      <Handle type="target" position={Position.Left} className="!w-1.5 !h-1.5 !opacity-0" />
      <Handle type="source" position={Position.Right} className="!w-1.5 !h-1.5 !opacity-0" />
      <div className={`px-2.5 py-1.5 flex items-center justify-between gap-1.5 border-b border-[var(--border-subtle)] ${st.headerBg}`}>
        <div className="flex items-center gap-1 min-w-0 font-mono-code text-[11px] font-semibold">
          <Table2 className="w-3 h-3 shrink-0" />
          <span className="truncate" title={data.entity.table}>
            {data.entity.table}
          </span>
        </div>
        <span className={`px-1.5 py-0 rounded border text-[9.5px] shrink-0 ${st.badge}`}>
          {st.label}
        </span>
      </div>
      <div className="px-2 py-1 space-y-0.5 text-[10px] font-mono-code">
        {previewCols.map((c) => (
          <div key={c.name} className="flex items-center justify-between gap-1 text-[var(--text-secondary)]">
            <span className="truncate">
              {c.is_primary_key ? '🔑 ' : c.is_foreign_key ? '🔗 ' : ''}
              {c.name}
            </span>
            <span className="text-[9.5px] text-[var(--text-muted)] shrink-0 truncate max-w-[92px]">
              {c.data_type}
            </span>
          </div>
        ))}
        {rest > 0 && (
          <div className="text-[9.5px] text-[var(--text-muted)] pt-0.5">
            …其余 {rest} 列
          </div>
        )}
      </div>
    </div>
  );
});

const COMPARE_NODE_TYPES = { compareTable: CompareTableNodeView };

/** 单侧独立 ReactFlow 实例（严格隔离 DOM/ID 前缀，避免同表名双图并排时箭头与飞镜串台） */
function CompareCanvasPane({
  sidePrefix,
  title,
  nodes,
  edges,
  syncViewport,
  onViewportBroadcast,
  registerInstance,
}: {
  sidePrefix: 'cmp-l' | 'cmp-r';
  title: string;
  nodes: CompareTableFlowNode[];
  edges: Edge[];
  syncViewport: boolean;
  onViewportBroadcast: (vp: Viewport) => void;
  registerInstance: (inst: ReactFlowInstance<CompareTableFlowNode, Edge> | null) => void;
}) {
  return (
    <div className="flex-1 min-w-0 h-full flex flex-col border border-[var(--border-subtle)] rounded-lg overflow-hidden bg-[var(--bg-canvas)]">
      <div className="px-2.5 py-1.5 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)] flex items-center justify-between text-[11px]">
        <span className="font-semibold text-[var(--text-primary)] truncate">{title}</span>
        <span className="text-[10px] text-[var(--text-muted)] font-mono-code shrink-0">
          {nodes.length} 表 · {edges.length} 边
        </span>
      </div>
      <div className="flex-1 min-h-0 relative">
        <ReactFlowProvider>
          <ReactFlow
            id={sidePrefix}
            nodes={nodes}
            edges={edges}
            nodeTypes={COMPARE_NODE_TYPES}
            nodesDraggable={false}
            nodesConnectable={false}
            elementsSelectable={false}
            fitView
            minZoom={0.12}
            maxZoom={2}
            onInit={(inst) => registerInstance(inst)}
            onMove={(_, vp) => {
              if (syncViewport) onViewportBroadcast(vp);
            }}
          >
            <Background gap={22} size={1} color="rgba(148,163,184,0.16)" />
            <Controls showInteractive={false} />
          </ReactFlow>
        </ReactFlowProvider>
      </div>
    </div>
  );
}

/** 双 ER 图纯快照并排视口联动 Diff 视图 */
export function ERDiagramCompareModal({
  open,
  initialLeftId,
  onOpenChange,
}: {
  open: boolean;
  initialLeftId?: string;
  onOpenChange: (open: boolean) => void;
}) {
  const [leftId, setLeftId] = useState(initialLeftId ?? '');
  const [rightId, setRightId] = useState('');
  const [syncViewport, setSyncViewport] = useState(true);
  const [statusFilter, setStatusFilter] = useState<'all' | 'diff_only' | 'left_only' | 'right_only'>('all');
  const [activeTab, setActiveTab] = useState<'tables' | 'scenarios'>('tables');
  const [selectedTableKey, setSelectedTableKey] = useState<string | null>(null);
  const [comparing, setComparing] = useState(false);
  const [result, setResult] = useState<ERDiagramCompareResult | null>(null);

  const leftInstRef = useRef<ReactFlowInstance<CompareTableFlowNode, Edge> | null>(null);
  const rightInstRef = useRef<ReactFlowInstance<CompareTableFlowNode, Edge> | null>(null);
  const syncingRef = useRef(false);

  const diagramsQuery = useQuery({
    queryKey: ['saved-er-diagrams-for-compare'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/schema/er/saved');
      if (error || !data) throw new Error(extractApiError(error));
      return data.items ?? [];
    },
    enabled: open,
  });

  const diagrams = diagramsQuery.data ?? [];

  useEffect(() => {
    if (!open) return;
    if (initialLeftId) setLeftId(initialLeftId);
  }, [open, initialLeftId]);

  useEffect(() => {
    if (!open || diagrams.length < 2) return;
    if (!leftId && diagrams[0]) setLeftId(diagrams[0].id);
    if (!rightId) {
      const alt = diagrams.find((d) => d.id !== (leftId || diagrams[0]?.id));
      if (alt) setRightId(alt.id);
    }
  }, [open, diagrams, leftId, rightId]);

  const runCompare = useCallback(async (lId: string, rId: string) => {
    if (!lId || !rId) {
      toast.warning('请选择左侧与右侧两张 ER 图');
      return;
    }
    setComparing(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/compare', {
        body: { left_diagram_id: lId, right_diagram_id: rId },
      });
      if (error || !data) {
        toast.error('双图对比失败', extractApiError(error));
        return;
      }
      setResult(data);
      const firstDiff = (data.table_diffs ?? []).find((t) => t.status !== 'identical');
      setSelectedTableKey(firstDiff?.table_key ?? data.table_diffs?.[0]?.table_key ?? null);
    } finally {
      setComparing(false);
    }
  }, []);

  useEffect(() => {
    if (open && leftId && rightId && leftId !== rightId && !result && !comparing) {
      void runCompare(leftId, rightId);
    }
  }, [open, leftId, rightId, result, comparing, runCompare]);

  const broadcastFromLeft = useCallback((vp: Viewport) => {
    if (syncingRef.current || !rightInstRef.current) return;
    syncingRef.current = true;
    void rightInstRef.current.setViewport(vp, { duration: 0 });
    requestAnimationFrame(() => {
      syncingRef.current = false;
    });
  }, []);

  const broadcastFromRight = useCallback((vp: Viewport) => {
    if (syncingRef.current || !leftInstRef.current) return;
    syncingRef.current = true;
    void leftInstRef.current.setViewport(vp, { duration: 0 });
    requestAnimationFrame(() => {
      syncingRef.current = false;
    });
  }, []);

  const tableKeyByLeftNode = useMemo(() => {
    const m = new Map<string, string>();
    for (const td of result?.table_diffs ?? []) {
      if (td.left_node_id) m.set(td.left_node_id, td.table_key);
    }
    return m;
  }, [result]);

  const tableKeyByRightNode = useMemo(() => {
    const m = new Map<string, string>();
    for (const td of result?.table_diffs ?? []) {
      if (td.right_node_id) m.set(td.right_node_id, td.table_key);
    }
    return m;
  }, [result]);

  const focusTablePair = useCallback(
    (tableKey: string) => {
      setSelectedTableKey(tableKey);
      const td = result?.table_diffs?.find((t) => t.table_key === tableKey);
      if (!td) return;
      if (td.left_node_id && leftInstRef.current) {
        const ln = result?.left.payload.nodes?.find((n) => n.id === td.left_node_id);
        if (ln) {
          void leftInstRef.current.setCenter(ln.position.x + 120, ln.position.y + 90, {
            zoom: 0.9,
            duration: 280,
          });
        }
      }
      if (td.right_node_id && rightInstRef.current) {
        const rn = result?.right.payload.nodes?.find((n) => n.id === td.right_node_id);
        if (rn) {
          void rightInstRef.current.setCenter(rn.position.x + 120, rn.position.y + 90, {
            zoom: 0.9,
            duration: 280,
          });
        }
      }
    },
    [result],
  );

  const buildSideGraph = useCallback(
    (
      prefix: 'cmp-l' | 'cmp-r',
      side: ERDiagramCompareResult['left'] | undefined,
      statusMap: Record<string, string> | undefined,
      keyByNode: Map<string, string>,
    ): { nodes: CompareTableFlowNode[]; edges: Edge[] } => {
      if (!side) return { nodes: [], edges: [] };
      const nodes: CompareTableFlowNode[] = (side.payload.nodes ?? []).map((n) => {
        const rawStatus = (statusMap?.[n.id] ?? 'identical') as CompareNodeStatus;
        const tKey = keyByNode.get(n.id) ?? n.entity.table.toLowerCase();
        return {
          id: `${prefix}:${n.id}`,
          type: 'compareTable',
          position: n.position,
          data: {
            entity: n.entity,
            status: rawStatus,
            selected: selectedTableKey === tKey,
            tableKey: tKey,
            onSelect: focusTablePair,
          },
        };
      });
      const nodeSet = new Set(nodes.map((n) => n.id));
      const edges: Edge[] = (side.payload.edges ?? [])
        .filter((e) => e.data?.origin !== 'annotation')
        .map((e) => ({
          id: `${prefix}:e:${e.id}`,
          source: `${prefix}:${e.source}`,
          target: `${prefix}:${e.target}`,
          style: {
            stroke: e.data?.origin === 'fk' ? '#60a5fa' : '#94a3b8',
            strokeWidth: 1.4,
            strokeDasharray: e.data?.origin === 'fk' ? undefined : '4 3',
          },
        }))
        .filter((e) => nodeSet.has(e.source) && nodeSet.has(e.target));
      return { nodes, edges };
    },
    [selectedTableKey, focusTablePair],
  );

  const leftGraph = useMemo(
    () => buildSideGraph('cmp-l', result?.left, result?.node_status_left, tableKeyByLeftNode),
    [buildSideGraph, result, tableKeyByLeftNode],
  );
  const rightGraph = useMemo(
    () => buildSideGraph('cmp-r', result?.right, result?.node_status_right, tableKeyByRightNode),
    [buildSideGraph, result, tableKeyByRightNode],
  );

  const filteredTableDiffs = useMemo(() => {
    const list = result?.table_diffs ?? [];
    if (statusFilter === 'all') return list;
    if (statusFilter === 'diff_only') return list.filter((t) => t.status !== 'identical');
    return list.filter((t) => t.status === statusFilter);
  }, [result, statusFilter]);

  const selectedDiff: ERDiagramTableDiff | null = useMemo(
    () => (result?.table_diffs ?? []).find((t) => t.table_key === selectedTableKey) ?? null,
    [result, selectedTableKey],
  );

  if (!open) return null;

  return (
    <Modal
      open={open}
      onOpenChange={(v) => {
        if (!v) setResult(null);
        onOpenChange(v);
      }}
      title="双 ER 图并排视口联动对比（纯快照零连库）"
      description="按表名对齐多微服务同构图或演进版本图，自动以四色高亮同构表、异列/安全徽标/约束差异表与各自专属表"
      widthClass="max-w-[96vw]"
    >
      <div className="h-[80vh] flex flex-col gap-2.5 text-xs">
        {/* 顶部选择栏与统计徽章 */}
        <div className="flex flex-wrap items-center gap-2 pb-2 border-b border-[var(--border-subtle)] shrink-0">
          <div className="flex items-center gap-1.5">
            <span className="text-[var(--text-muted)]">左侧基准图:</span>
            <select
              value={leftId}
              onChange={(e) => {
                setLeftId(e.target.value);
                setResult(null);
              }}
              className="max-w-[260px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11.5px]"
            >
              <option value="">-- 选择左侧 ER 图 --</option>
              {diagrams.map((d) => (
                <option key={d.id} value={d.id}>
                  {d.name} ({d.node_count}表)
                </option>
              ))}
            </select>
          </div>

          <GitCompareArrows className="w-4 h-4 text-sky-400 shrink-0" />

          <div className="flex items-center gap-1.5">
            <span className="text-[var(--text-muted)]">右侧对比图:</span>
            <select
              value={rightId}
              onChange={(e) => {
                setRightId(e.target.value);
                setResult(null);
              }}
              className="max-w-[260px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11.5px]"
            >
              <option value="">-- 选择右侧 ER 图 --</option>
              {diagrams.map((d) => (
                <option key={d.id} value={d.id}>
                  {d.name} ({d.node_count}表)
                </option>
              ))}
            </select>
          </div>

          <button
            type="button"
            disabled={comparing || !leftId || !rightId}
            onClick={() => void runCompare(leftId, rightId)}
            className="inline-flex items-center gap-1 px-3 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-45 cursor-pointer"
          >
            {comparing ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <GitCompareArrows className="w-3.5 h-3.5" />}
            开始比对
          </button>

          <button
            type="button"
            onClick={() => setSyncViewport((v) => !v)}
            className={`inline-flex items-center gap-1 px-2.5 py-1 rounded border text-[11px] cursor-pointer ${
              syncViewport
                ? 'border-sky-500/50 bg-sky-500/15 text-sky-200'
                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="开启后平移或缩放任意一侧画布时，另一侧同步联动"
          >
            {syncViewport ? <Link2 className="w-3.5 h-3.5" /> : <Unlink2 className="w-3.5 h-3.5" />}
            视口联动
          </button>

          {result && (
            <div className="ml-auto flex flex-wrap items-center gap-1.5 text-[10.5px] font-mono-code">
              <span className="px-2 py-0.5 rounded border border-emerald-500/45 bg-emerald-500/15 text-emerald-300">
                同构 {result.summary.identical_tables}
              </span>
              <span className="px-2 py-0.5 rounded border border-amber-400/50 bg-amber-500/15 text-amber-200">
                差异 {result.summary.different_tables}
              </span>
              <span className="px-2 py-0.5 rounded border border-sky-400/50 bg-sky-500/15 text-sky-200">
                仅左 {result.summary.left_only_tables}
              </span>
              <span className="px-2 py-0.5 rounded border border-rose-400/50 bg-rose-500/15 text-rose-200">
                仅右 {result.summary.right_only_tables}
              </span>
            </div>
          )}
        </div>

        {/* 主体区：左侧双栏并排 ReactFlow + 右侧差异清单与明细抽屉 */}
        {!result ? (
          <div className="flex-1 flex flex-col items-center justify-center text-[var(--text-muted)] gap-2">
            {comparing ? (
              <>
                <Loader2 className="w-6 h-6 animate-spin text-sky-400" />
                <span>正在纯内存比对两张 ER 图快照...</span>
              </>
            ) : (
              <span>请在上方选择两张已保存 ER 图并点击「开始比对」</span>
            )}
          </div>
        ) : (
          <div className="flex-1 min-h-0 flex gap-2.5">
            {/* 双图并排画布 */}
            <div className="flex-1 min-w-0 flex gap-2">
              <CompareCanvasPane
                sidePrefix="cmp-l"
                title={`左：${result.left.diagram.name}`}
                nodes={leftGraph.nodes}
                edges={leftGraph.edges}
                syncViewport={syncViewport}
                onViewportBroadcast={broadcastFromLeft}
                registerInstance={(inst) => {
                  leftInstRef.current = inst;
                }}
              />
              <CompareCanvasPane
                sidePrefix="cmp-r"
                title={`右：${result.right.diagram.name}`}
                nodes={rightGraph.nodes}
                edges={rightGraph.edges}
                syncViewport={syncViewport}
                onViewportBroadcast={broadcastFromRight}
                registerInstance={(inst) => {
                  rightInstRef.current = inst;
                }}
              />
            </div>

            {/* 右侧差异检查抽屉 */}
            <div className="w-[340px] shrink-0 flex flex-col border border-[var(--border-subtle)] rounded-lg bg-[var(--bg-surface)] overflow-hidden">
              <div className="flex border-b border-[var(--border-subtle)] text-[11px]">
                <button
                  type="button"
                  onClick={() => setActiveTab('tables')}
                  className={`flex-1 py-2 font-semibold cursor-pointer border-b-2 ${
                    activeTab === 'tables'
                      ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                      : 'border-transparent text-[var(--text-muted)]'
                  }`}
                >
                  表差异 ({result.table_diffs.length})
                </button>
                <button
                  type="button"
                  onClick={() => setActiveTab('scenarios')}
                  className={`flex-1 py-2 font-semibold cursor-pointer border-b-2 ${
                    activeTab === 'scenarios'
                      ? 'border-[var(--accent-primary)] text-[var(--text-primary)]'
                      : 'border-transparent text-[var(--text-muted)]'
                  }`}
                >
                  场景差异 ({result.scenario_diffs.length})
                </button>
              </div>

              {activeTab === 'tables' ? (
                <div className="flex-1 min-h-0 flex flex-col">
                  <div className="p-2 border-b border-[var(--border-subtle)] flex items-center gap-1 text-[10.5px]">
                    {(
                      [
                        ['all', '全部'],
                        ['diff_only', '仅差异'],
                        ['left_only', '仅左'],
                        ['right_only', '仅右'],
                      ] as const
                    ).map(([k, label]) => (
                      <button
                        key={k}
                        type="button"
                        onClick={() => setStatusFilter(k)}
                        className={`px-2 py-0.5 rounded cursor-pointer ${
                          statusFilter === k
                            ? 'bg-[var(--accent-primary)] text-white font-medium'
                            : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        {label}
                      </button>
                    ))}
                  </div>

                  <div className="flex-1 overflow-y-auto divide-y divide-[var(--border-subtle)]/50">
                    {filteredTableDiffs.map((td) => {
                      const st = STATUS_STYLE[td.status];
                      const active = td.table_key === selectedTableKey;
                      return (
                        <button
                          key={td.table_key}
                          type="button"
                          onClick={() => focusTablePair(td.table_key)}
                          className={`w-full px-2.5 py-2 text-left transition-colors cursor-pointer ${
                            active ? 'bg-sky-500/15' : 'hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          <div className="flex items-center justify-between gap-1.5">
                            <span className="font-mono-code font-semibold text-[var(--text-primary)] truncate inline-flex items-center gap-1">
                              <Crosshair className="w-3 h-3 text-sky-400 shrink-0" />
                              {td.table_name}
                            </span>
                            <span className={`px-1.5 py-0 rounded border text-[9.5px] shrink-0 ${st.badge}`}>
                              {st.label}
                            </span>
                          </div>
                          <div className="text-[10.5px] text-[var(--text-muted)] mt-0.5 truncate">
                            {td.summary}
                          </div>
                        </button>
                      );
                    })}
                  </div>

                  {/* 选中表详细 Diff 与权威对齐 DDL */}
                  {selectedDiff && (
                    <div className="max-h-[44%] overflow-y-auto border-t border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2 text-[11px]">
                      <div className="font-mono-code font-semibold text-[var(--text-primary)] flex items-center justify-between">
                        <span>{selectedDiff.table_name} 详情</span>
                        {selectedDiff.status === 'identical' && (
                          <span className="inline-flex items-center gap-1 text-emerald-400 text-[10.5px]">
                            <CheckCircle2 className="w-3.5 h-3.5" /> 完全同构
                          </span>
                        )}
                      </div>

                      {selectedDiff.column_diffs.length > 0 && (
                        <div className="space-y-1">
                          <div className="text-[10px] font-semibold text-[var(--text-muted)]">列与安全徽标差异</div>
                          {selectedDiff.column_diffs.map((cd) => (
                            <div
                              key={cd.column}
                              className="p-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[10.5px]"
                            >
                              <div className="font-mono-code font-semibold text-amber-200">{cd.column}</div>
                              <div className="text-[var(--text-secondary)]">
                                {cd.differences.join('；')}
                              </div>
                            </div>
                          ))}
                        </div>
                      )}

                      {(selectedDiff.index_diffs.length > 0 ||
                        selectedDiff.check_diffs.length > 0 ||
                        selectedDiff.fk_diffs.length > 0) && (
                        <div className="space-y-1 text-[10.5px] text-[var(--text-secondary)]">
                          <div className="text-[10px] font-semibold text-[var(--text-muted)]">索引 / CHECK / 关系差异</div>
                          {[...selectedDiff.index_diffs, ...selectedDiff.check_diffs, ...selectedDiff.fk_diffs].map(
                            (msg, i) => (
                              <div key={i} className="font-mono-code">
                                • {msg}
                              </div>
                            ),
                          )}
                        </div>
                      )}

                      {selectedDiff.align_to_right_sql && selectedDiff.align_to_right_sql.length > 0 && (
                        <div className="space-y-1">
                          <div className="flex items-center justify-between">
                            <span className="text-[10px] font-semibold text-[var(--text-muted)]">
                              左 → 右 对齐参考 DDL ({result.dialect})
                            </span>
                            <button
                              type="button"
                              onClick={() => {
                                void safeCopyText(selectedDiff.align_to_right_sql!.join(';\n') + ';');
                                toast.success('已复制对齐参考 DDL');
                              }}
                              className="inline-flex items-center gap-1 text-[10px] text-sky-400 hover:underline cursor-pointer"
                            >
                              <Copy className="w-3 h-3" /> 复制
                            </button>
                          </div>
                          <pre className="p-2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] font-mono-code text-[10px] overflow-x-auto whitespace-pre-wrap">
                            {selectedDiff.align_to_right_sql.join(';\n') + ';'}
                          </pre>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              ) : (
                <div className="flex-1 overflow-y-auto p-2 space-y-1.5">
                  {result.scenario_diffs.length === 0 ? (
                    <div className="py-8 text-center text-[var(--text-muted)]">两侧均暂无场景用例</div>
                  ) : (
                    result.scenario_diffs.map((sc) => {
                      const st = STATUS_STYLE[sc.status];
                      return (
                        <div
                          key={sc.title}
                          className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1"
                        >
                          <div className="flex items-center justify-between gap-1.5">
                            <span className="font-semibold text-[var(--text-primary)] truncate inline-flex items-center gap-1">
                              <Layers className="w-3 h-3 text-purple-400 shrink-0" />
                              {sc.title}
                            </span>
                            <span className={`px-1.5 py-0 rounded border text-[9.5px] shrink-0 ${st.badge}`}>
                              {st.label}
                            </span>
                          </div>
                          {sc.differences.length > 0 && (
                            <div className="text-[10.5px] text-[var(--text-secondary)]">
                              {sc.differences.join('；')}
                            </div>
                          )}
                        </div>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
