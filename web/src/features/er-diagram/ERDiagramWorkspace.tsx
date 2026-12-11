import { useCallback, useEffect, useState } from 'react';
import {
  Background,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  useEdgesState,
  useNodesState,
  type Edge,
  type Node,
  type NodeProps,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import {
  Download,
  KeyRound,
  LayoutGrid,
  Link2,
  Loader2,
  RefreshCw,
  Search,
  Table2,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type ERDiagram, type ERNode } from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { ensureTabSession } from '@/features/connections/sessionActions';
import { downloadTextFile } from '@/features/result-grid/cellFormat';

interface ERDiagramWorkspaceProps {
  tab: WorkbenchTab;
}

type TableFlowNodeData = {
  entity: ERNode;
  highlighted: boolean;
};

type TableFlowNode = Node<TableFlowNodeData, 'tableEntity'>;

/** 精美离线表实体卡片节点 */
function TableEntityNode({ data }: NodeProps<TableFlowNode>) {
  const { entity, highlighted } = data;
  return (
    <div
      className={`w-[240px] rounded-lg border shadow-md overflow-hidden bg-[var(--bg-surface)] text-[var(--text-primary)] ${
        highlighted ? 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/40' : 'border-[var(--border-strong)]'
      }`}
    >
      <Handle type="target" position={Position.Left} className="!w-2 !h-2 !bg-[var(--accent-primary)]" />
      <Handle type="source" position={Position.Right} className="!w-2 !h-2 !bg-[var(--accent-warning)]" />

      <div className="px-2.5 py-1.5 bg-[var(--bg-elevated)] border-b border-[var(--border-subtle)] flex items-center gap-1.5">
        <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
        <span className="font-semibold text-xs truncate flex-1" title={entity.table}>
          {entity.table}
        </span>
        <span className="text-[10px] text-[var(--text-muted)] shrink-0">{entity.columns.length}</span>
      </div>
      {entity.comment && (
        <div className="px-2.5 py-1 text-[10px] text-[var(--text-secondary)] border-b border-[var(--border-subtle)]/60 truncate">
          {entity.comment}
        </div>
      )}
      <div className="max-h-56 overflow-y-auto divide-y divide-[var(--border-subtle)]/40">
        {entity.columns.map((col) => (
          <div key={col.name} className="px-2.5 py-1 flex items-center gap-1.5 text-[11px] font-mono-code">
            <span className="w-3.5 shrink-0 inline-flex justify-center">
              {col.is_primary_key ? (
                <KeyRound className="w-3 h-3 text-[var(--accent-warning)]" />
              ) : col.is_foreign_key ? (
                <Link2 className="w-3 h-3 text-purple-400" />
              ) : null}
            </span>
            <span className="truncate flex-1 text-[var(--text-primary)]" title={col.comment || col.name}>
              {col.name}
            </span>
            <span className="text-[10px] text-[var(--text-muted)] shrink-0 max-w-[90px] truncate">
              {col.data_type}
            </span>
          </div>
        ))}
      </div>
    </div>
  );
}

const nodeTypes = { tableEntity: TableEntityNode };

/** 纯本地零依赖拓扑分层 + 网格自动布局算法（被引用主表放左侧，子表依次右排，消除节点重叠） */
function computeAutoLayout(diagram: ERDiagram, hideIsolated: boolean, searchTerm: string) {
  const connectedIds = new Set<string>();
  const inDegree = new Map<string, number>();
  for (const e of diagram.edges) {
    connectedIds.add(e.source_node_id);
    connectedIds.add(e.target_node_id);
    inDegree.set(e.source_node_id, (inDegree.get(e.source_node_id) ?? 0) + 1);
  }

  const filtered = hideIsolated && diagram.edges.length > 0
    ? diagram.nodes.filter((n) => connectedIds.has(n.id))
    : diagram.nodes;

  // 按关联度降序 + 入度升序（主表靠前）排序，分 4 列排布
  const sorted = [...filtered].sort((a, b) => {
    const ca = connectedIds.has(a.id) ? 0 : 1;
    const cb = connectedIds.has(b.id) ? 0 : 1;
    if (ca !== cb) return ca - cb;
    const da = inDegree.get(a.id) ?? 0;
    const db = inDegree.get(b.id) ?? 0;
    if (da !== db) return da - db;
    return a.table.localeCompare(b.table);
  });

  const colCount = Math.max(2, Math.min(4, Math.ceil(Math.sqrt(sorted.length))));
  const colY = new Array(colCount).fill(32);
  const q = searchTerm.trim().toLowerCase();

  const flowNodes: TableFlowNode[] = sorted.map((entity, idx) => {
    const colIdx = idx % colCount;
    const x = 40 + colIdx * 320;
    const y = colY[colIdx]!;
    const cardHeight = Math.min(280, 48 + entity.columns.length * 24) + (entity.comment ? 22 : 0);
    colY[colIdx] = y + cardHeight + 48;

    return {
      id: entity.id,
      type: 'tableEntity',
      position: { x, y },
      data: {
        entity,
        highlighted: Boolean(q && (entity.table.toLowerCase().includes(q) || (entity.comment ?? '').toLowerCase().includes(q))),
      },
    };
  });

  const validIds = new Set(flowNodes.map((n) => n.id));
  const flowEdges: Edge[] = diagram.edges
    .filter((e) => validIds.has(e.source_node_id) && validIds.has(e.target_node_id))
    .map((e) => ({
      id: e.id,
      source: e.source_node_id,
      target: e.target_node_id,
      label: `${e.source_column} → ${e.target_column}`,
      animated: false,
      type: 'smoothstep',
      style: { stroke: '#60a5fa', strokeWidth: 1.6 },
      labelStyle: { fontSize: 10, fill: '#94a3b8' },
      labelBgStyle: { fill: 'var(--bg-surface)', fillOpacity: 0.9 },
      markerEnd: { type: MarkerType.ArrowClosed, color: '#60a5fa', width: 16, height: 16 },
    }));

  return { flowNodes, flowEdges };
}

/** 导出 100% 本地矢量 SVG ER 图（零外网依赖、无限缩放清晰） */
function buildDiagramSVG(nodes: TableFlowNode[], edges: Edge[]): string {
  if (nodes.length === 0) return '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="120"></svg>';
  const cardW = 240;
  let maxX = 600;
  let maxY = 400;
  const posMap = new Map<string, { x: number; y: number; h: number }>();

  for (const n of nodes) {
    const h = 34 + n.data.entity.columns.length * 20;
    posMap.set(n.id, { x: n.position.x, y: n.position.y, h });
    maxX = Math.max(maxX, n.position.x + cardW + 60);
    maxY = Math.max(maxY, n.position.y + h + 60);
  }

  const esc = (s: string) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  const lines: string[] = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${Math.ceil(maxX)}" height="${Math.ceil(maxY)}" viewBox="0 0 ${Math.ceil(maxX)} ${Math.ceil(maxY)}">`,
    `<rect width="100%" height="100%" fill="#0d1117"/>`,
  ];

  for (const e of edges) {
    const s = posMap.get(e.source);
    const t = posMap.get(e.target);
    if (!s || !t) continue;
    const x1 = s.x + cardW;
    const y1 = s.y + 24;
    const x2 = t.x;
    const y2 = t.y + 24;
    const mx = (x1 + x2) / 2;
    lines.push(`<path d="M ${x1} ${y1} C ${mx} ${y1}, ${mx} ${y2}, ${x2} ${y2}" fill="none" stroke="#60a5fa" stroke-width="1.6"/>`);
  }

  for (const n of nodes) {
    const p = posMap.get(n.id)!;
    lines.push(`<g transform="translate(${p.x},${p.y})">`);
    lines.push(`<rect width="${cardW}" height="${p.h}" rx="8" fill="#161b22" stroke="#3d4a60" stroke-width="1.2"/>`);
    lines.push(`<rect width="${cardW}" height="28" rx="8" fill="#1e2530"/>`);
    lines.push(`<text x="12" y="18" fill="#e6edf3" font-size="12" font-weight="600" font-family="sans-serif">${esc(n.data.entity.table)}</text>`);
    n.data.entity.columns.forEach((c, idx) => {
      const cy = 44 + idx * 20;
      const prefix = c.is_primary_key ? '🔑 ' : c.is_foreign_key ? '🔗 ' : '';
      lines.push(`<text x="12" y="${cy}" fill="#c9d1d9" font-size="11" font-family="monospace">${esc(prefix + c.name)}</text>`);
      lines.push(`<text x="${cardW - 10}" y="${cy}" text-anchor="end" fill="#8b949e" font-size="10" font-family="monospace">${esc(c.data_type)}</text>`);
    });
    lines.push(`</g>`);
  }

  lines.push('</svg>');
  return lines.join('\n');
}

/** 100% 本地离线 React Flow ER 关系图工作区 */
export function ERDiagramWorkspace({ tab }: ERDiagramWorkspaceProps) {
  const theme = useWorkbenchStore((s) => s.theme);
  const [loading, setLoading] = useState(true);
  const [diagram, setDiagram] = useState<ERDiagram | null>(null);
  const [search, setSearch] = useState('');
  const [hideIsolated, setHideIsolated] = useState(false);

  const [nodes, setNodes, onNodesChange] = useNodesState<TableFlowNode>([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>([]);

  const loadER = useCallback(async () => {
    setLoading(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const { data, error } = await apiClient.POST('/api/v1/schema/er', {
        body: { session_id: sid, schema: tab.schema || undefined },
      });
      if (error || !data) {
        toast.error('生成 ER 关系图失败', extractApiError(error));
        return;
      }
      setDiagram(data);
    } finally {
      setLoading(false);
    }
  }, [tab.id, tab.schema]);

  useEffect(() => {
    void loadER();
  }, [loadER]);

  useEffect(() => {
    if (!diagram) return;
    const { flowNodes, flowEdges } = computeAutoLayout(diagram, hideIsolated, search);
    setNodes(flowNodes);
    setEdges(flowEdges);
  }, [diagram, hideIsolated, search, setNodes, setEdges]);

  const handleRelayout = () => {
    if (!diagram) return;
    const { flowNodes, flowEdges } = computeAutoLayout(diagram, hideIsolated, search);
    setNodes(flowNodes);
    setEdges(flowEdges);
  };

  const handleExportSVG = () => {
    const svg = buildDiagramSVG(nodes, edges);
    const filename = `${(tab.schema || tab.database || 'er_diagram').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_')}_er.svg`;
    downloadTextFile(filename, svg, 'image/svg+xml;charset=utf-8');
    toast.success(`已导出矢量 ER 图 (${filename})`);
  };

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0">
        <div className="flex items-center gap-2">
          <DialectBadge driver={tab.driver} size="xs" />
          <span className="font-semibold">ER 关系图</span>
          <span className="text-[var(--text-secondary)]">
            {tab.database}{tab.schema ? ` · ${tab.schema}` : ''}
          </span>
          {diagram && (
            <span className="px-2 py-0.5 rounded bg-[var(--bg-elevated)] text-[11px] text-[var(--text-secondary)]">
              {diagram.nodes.length} 张表 · {diagram.edges.length} 条外键
            </span>
          )}
        </div>

        <div className="flex items-center gap-2 flex-wrap">
          <div className="relative w-44">
            <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
            <input
              type="text"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="高亮查找表名..."
              className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>

          <label className="inline-flex items-center gap-1 text-[11px] text-[var(--text-secondary)] cursor-pointer">
            <input
              type="checkbox"
              checked={hideIsolated}
              onChange={(e) => setHideIsolated(e.target.checked)}
            />
            仅显示有外键关联的表
          </label>

          <button
            type="button"
            onClick={handleRelayout}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <LayoutGrid className="w-3.5 h-3.5" />
            自动排布
          </button>

          <button
            type="button"
            onClick={() => void loadER()}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            刷新
          </button>

          <button
            type="button"
            disabled={nodes.length === 0}
            onClick={handleExportSVG}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-45 cursor-pointer"
          >
            <Download className="w-3.5 h-3.5" />
            导出 SVG
          </button>
        </div>
      </div>

      <div className="flex-1 min-h-0 relative">
        {loading ? (
          <div className="h-full flex items-center justify-center gap-2 text-xs text-[var(--text-secondary)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            正在批量自省表结构与外键关系...
          </div>
        ) : nodes.length === 0 ? (
          <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
            当前模式下暂无物理表可供展示
          </div>
        ) : (
          <ReactFlow
            className={theme === 'dark' ? 'dark' : ''}
            nodes={nodes}
            edges={edges}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            nodeTypes={nodeTypes}
            fitView
            minZoom={0.2}
            maxZoom={2}
            proOptions={{ hideAttribution: true }}
          >
            <Background gap={18} size={1} />
            <Controls />
            <MiniMap
              nodeColor={() => '#3b82f6'}
              maskColor={theme === 'dark' ? 'rgba(13, 17, 23, 0.7)' : 'rgba(245, 247, 250, 0.7)'}
            />
          </ReactFlow>
        )}
      </div>
    </div>
  );
}
