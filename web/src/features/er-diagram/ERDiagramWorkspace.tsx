import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  Background,
  ConnectionMode,
  Controls,
  Handle,
  MarkerType,
  NodeResizeControl,
  Position,
  ReactFlow,
  ResizeControlVariant,
  addEdge,
  reconnectEdge,
  useEdgesState,
  useNodesState,
  type Connection,
  type Node,
  type NodeProps,
  type OnNodeDrag,
  type OnReconnect,
  type ReactFlowInstance,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import {
  AlignCenter,
  AlignLeft,
  AlignRight,
  ArrowLeft,
  ArrowRight,
  BoxSelect,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Copy,
  CopyPlus,
  Download,
  FileCode2,
  Filter,
  FolderOpen,
  GitBranchPlus,
  KeyRound,
  Layers,
  LayoutGrid,
  Link2,
  Loader2,
  Merge,
  MessageSquareText,
  MoveHorizontal,
  Network,
  Plus,
  RefreshCw,
  Rows3,
  Save,
  SaveAll,
  Search,
  Shapes,
  Spline,
  SquareDashed,
  StickyNote,
  Table2,
  Tag,
  Trash2,
  Type,
  Wrench,
  X,
} from 'lucide-react';
import {
  ANNOTATION_PALETTES,
  ER_ANNOTATION_DRAG_MIME,
  GroupZoneNodeView,
  PALETTE_KEYS,
  ShapeBadgeNodeView,
  TextNoteNodeView,
  getAnnotationBounds,
  isAnnotationNodeType,
  renderForegroundAnnotationSVG,
  renderGroupZoneSVG,
  type AnnotationActionHandlers,
  type AnnotationAlign,
  type AnnotationBorderStyle,
  type AnnotationFontSize,
  type AnnotationShapeKind,
  type ERAnnotationNode,
  type GroupZoneNode,
  type PalettePresetKind,
  type SavedERAnnotation,
  type ShapeBadgeNode,
  type TextNoteNode,
} from './erAnnotations';
import {
  ERRelationEdge,
  formatEdgeLabel,
  getEdgeColumnPairs,
  normalizeEdgePairsData,
  stripRuntimeEdgeData,
  type ColumnPair,
  type EREdgeActionHandlers,
  type ERFlowEdge,
  type ERFlowEdgeData,
  type EdgeCardinality,
  type EdgeLabelMode,
  type EdgePathType,
} from './erEdges';
import { ERMiniMap } from './ERMiniMap';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type ERDiagram,
  type EREdge,
  type ERNode,
  type SavedERDiagramSummary,
} from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { safeCopyText } from '@/shared/lib/clipboard';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import {
  ensureTabSession,
  openNewQueryTab,
  openSavedERDiagramTab,
  openTableDataTab,
  openTableDesignerTab,
  openTextOutputTab,
} from '@/features/connections/sessionActions';
import { downloadTextFile } from '@/features/result-grid/cellFormat';
import { quoteIdentifierAuto, resolveQuoteDialectInfo } from '@/features/query-workspace/sqlQuote';

interface ERDiagramWorkspaceProps {
  tab: WorkbenchTab;
}

interface TableNodeActionHandlers {
  onToggleCollapse: (nodeId: string) => void;
  onOpenTableData?: (entity: ERNode) => void;
  onOpenTableDesigner?: (entity: ERNode) => void;
  onCopyTableDDL?: (entity: ERNode) => void;
  onNodeResizeEnd: () => void;
}

type TableFlowNodeData = {
  entity: ERNode;
  highlighted: boolean;
  showComments: boolean;
  showSchemaBadge: boolean;
  collapsed: boolean;
  compactColumns: boolean;
  linkedCols: string[];
  /** 当前选中连线映射到的本表字段名列表（用于在表卡片中联动高亮对应字段） */
  activeEdgeCols: string[];
  canQuickOpen: boolean;
  handlersRef: React.MutableRefObject<TableNodeActionHandlers>;
};

type TableFlowNode = Node<TableFlowNodeData, 'tableEntity'>;
type ERCanvasNode = TableFlowNode | ERAnnotationNode;

function isTableNode(node: ERCanvasNode | undefined | null): node is TableFlowNode {
  return Boolean(node && node.type === 'tableEntity');
}

function getMiniMapNodeColor(n: Node): string {
  if (n.type === 'groupZone') return 'rgba(59, 130, 246, 0.35)';
  if (n.type === 'textNote') return '#f59e0b';
  if (n.type === 'shapeBadge') return '#06b6d4';
  return (n.data as TableFlowNodeData | undefined)?.highlighted ? '#f59e0b' : '#3b82f6';
}

function isAnnotationNode(node: ERCanvasNode | undefined | null): node is ERAnnotationNode {
  return Boolean(node && isAnnotationNodeType(node.type));
}

interface SavedERPayload {
  version: 1;
  nodes: Array<{
    id: string;
    position: { x: number; y: number };
    width?: number;
    collapsed?: boolean;
    entity: ERNode;
  }>;
  annotations?: SavedERAnnotation[];
  edges: Array<{
    id: string;
    source: string;
    target: string;
    sourceHandle?: string | null;
    targetHandle?: string | null;
    data: ERFlowEdgeData;
  }>;
  options: {
    showComments: boolean;
    hideIsolated: boolean;
    compactColumns?: boolean;
    edgeLabelMode?: EdgeLabelMode;
  };
}

const CARDINALITIES: EdgeCardinality[] = ['1:1', '1:N', 'N:1', 'N:M'];
const DEFAULT_CARD_WIDTH_COMMENTS = 308;
const DEFAULT_CARD_WIDTH_COMPACT = 256;

/** 智能简写 PG/Kingbase/ANSI 等冗长类型名（悬停仍保留原始完整数据库类型名） */
function formatCompactDataType(rawType: string): string {
  const s = (rawType || '').trim();
  if (!s) return '';
  return s
    .replace(/^character\s+varying\b/i, 'varchar')
    .replace(/^character\b/i, 'char')
    .replace(/^timestamp(\s*\(\d+\))?\s+without\s+time\s+zone\b/i, (_m, prec) => `timestamp${prec ?? ''}`)
    .replace(/^timestamp(\s*\(\d+\))?\s+with\s+time\s+zone\b/i, (_m, prec) => `timestamptz${prec ?? ''}`)
    .replace(/^time(\s*\(\d+\))?\s+without\s+time\s+zone\b/i, (_m, prec) => `time${prec ?? ''}`)
    .replace(/^time(\s*\(\d+\))?\s+with\s+time\s+zone\b/i, (_m, prec) => `timetz${prec ?? ''}`)
    .replace(/^double\s+precision\b/i, 'double');
}

const ER_PLACEMENT_MODE_KEY = 'dbstudio.er.placement_mode.v1';
type PalettePlacementMode = 'drag' | 'draw';

const PRESET_LABELS: Record<PalettePresetKind, string> = {
  group: '业务分组框',
  text: '文字说明',
  note: '批注便签',
  shape: '标注图形',
};

function colHandleId(side: 'l' | 'r', colName: string): string {
  return `col-${side}:${colName}`;
}

function parseHandleColumn(handleId?: string | null): string {
  if (!handleId) return '';
  if (handleId.startsWith('col-l:')) return handleId.slice(6);
  if (handleId.startsWith('col-r:')) return handleId.slice(6);
  return '';
}

/** 获取某张表在当前视图模式下的可见列列表 */
function getVisibleEntityColumns(entity: ERNode, compactColumns: boolean, linkedCols: string[]) {
  if (!compactColumns) return entity.columns;
  const linkedSet = new Set(linkedCols.map((c) => c.toLowerCase()));
  const filtered = entity.columns.filter(
    (c) => c.is_primary_key || c.is_foreign_key || linkedSet.has(c.name.toLowerCase()),
  );
  // 若该表没有任何 PK/FK/连线列，保底展示前 4 列避免卡片空白
  return filtered.length > 0 ? filtered : entity.columns.slice(0, 4);
}

/** 根据节点当前是否折叠及可见列集合，为边解析有效 Handle，展开后精准回落原字段锚点（标注节点保留其 anno-* 锚点） */
function resolveEffectiveEdgeHandles(
  edge: ERFlowEdge,
  nodeMap: Map<string, ERCanvasNode>,
): { sourceHandle: string | undefined; targetHandle: string | undefined } {
  const srcNode = nodeMap.get(edge.source);
  const tgtNode = nodeMap.get(edge.target);
  const pairs = getEdgeColumnPairs(edge.data);
  const firstSrc = pairs[0]?.sourceColumn || parseHandleColumn(edge.sourceHandle);
  const firstTgt = pairs[0]?.targetColumn || parseHandleColumn(edge.targetHandle);

  let sourceHandle: string | undefined = edge.sourceHandle ?? undefined;
  if (isTableNode(srcNode)) {
    const srcSide: 'l' | 'r' =
      edge.sourceHandle?.startsWith('col-l:') || edge.sourceHandle === 'tbl-l' ? 'l' : 'r';
    sourceHandle = srcSide === 'l' ? 'tbl-l' : 'tbl-r';
    if (!srcNode.data.collapsed && firstSrc) {
      const visibleCols = getVisibleEntityColumns(
        srcNode.data.entity,
        srcNode.data.compactColumns,
        srcNode.data.linkedCols,
      );
      if (visibleCols.some((c) => c.name === firstSrc)) {
        sourceHandle = colHandleId(srcSide, firstSrc);
      }
    }
  }

  let targetHandle: string | undefined = edge.targetHandle ?? undefined;
  if (isTableNode(tgtNode)) {
    const tgtSide: 'l' | 'r' =
      edge.targetHandle?.startsWith('col-r:') || edge.targetHandle === 'tbl-r' ? 'r' : 'l';
    targetHandle = tgtSide === 'r' ? 'tbl-r' : 'tbl-l';
    if (!tgtNode.data.collapsed && firstTgt) {
      const visibleCols = getVisibleEntityColumns(
        tgtNode.data.entity,
        tgtNode.data.compactColumns,
        tgtNode.data.linkedCols,
      );
      if (visibleCols.some((c) => c.name === firstTgt)) {
        targetHandle = colHandleId(tgtSide, firstTgt);
      }
    }
  }

  return { sourceHandle, targetHandle };
}

function getNodeActualWidth(node: TableFlowNode, showComments: boolean): number {
  const measured = node.measured?.width;
  if (typeof measured === 'number' && measured >= 180) return Math.round(measured);
  if (typeof node.width === 'number' && node.width >= 180) return Math.round(node.width);
  const styleW = node.style?.width;
  if (typeof styleW === 'number' && styleW >= 180) return Math.round(styleW);
  return showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;
}

function decorateFlowEdge(
  base: {
    id: string;
    source: string;
    target: string;
    sourceHandle?: string | null;
    targetHandle?: string | null;
    data: ERFlowEdgeData;
  },
): ERFlowEdge {
  const origin = base.data.origin;
  const isAnnotation = origin === 'annotation';
  const isCustom = origin === 'custom';
  const stroke = isAnnotation ? '#22d3ee' : isCustom ? '#a855f7' : '#60a5fa';
  return {
    id: base.id,
    type: 'erRelation',
    source: base.source,
    target: base.target,
    sourceHandle: base.sourceHandle || undefined,
    targetHandle: base.targetHandle || undefined,
    data: stripRuntimeEdgeData(base.data),
    animated: false,
    deletable: origin !== 'fk',
    reconnectable: origin !== 'fk',
    markerEnd: { type: MarkerType.ArrowClosed, color: stroke, width: 14, height: 14 },
  };
}

function buildFKEdgesFromDiagram(edges: EREdge[], validNodes: Map<string, ERNode>): ERFlowEdge[] {
  const out: ERFlowEdge[] = [];
  for (const e of edges) {
    const srcNode = validNodes.get(e.source_node_id);
    const tgtNode = validNodes.get(e.target_node_id);
    if (!srcNode || !tgtNode) continue;
    const firstSrcCol = (e.source_column || '').split(',')[0]?.trim() || '';
    const firstTgtCol = (e.target_column || '').split(',')[0]?.trim() || '';
    const hasSrcCol = firstSrcCol && srcNode.columns.some((c) => c.name === firstSrcCol);
    const hasTgtCol = firstTgtCol && tgtNode.columns.some((c) => c.name === firstTgtCol);
    out.push(
      decorateFlowEdge({
        id: e.id,
        source: e.source_node_id,
        target: e.target_node_id,
        sourceHandle: hasSrcCol ? colHandleId('r', firstSrcCol) : 'tbl-r',
        targetHandle: hasTgtCol ? colHandleId('l', firstTgtCol) : 'tbl-l',
        data: {
          origin: 'fk',
          sourceColumn: e.source_column,
          targetColumn: e.target_column,
          fkName: e.name,
          onDelete: e.on_delete,
          onUpdate: e.on_update,
        },
      }),
    );
  }
  return out;
}

/** 增强型离线表实体卡片节点：支持横向自由缩放、表头折叠、关键列过滤、备注换行、字段级连线与快捷跳转 */
function TableEntityNode({ id, data, selected }: NodeProps<TableFlowNode>) {
  const {
    entity,
    highlighted,
    showComments,
    showSchemaBadge,
    collapsed,
    compactColumns,
    linkedCols,
    activeEdgeCols,
    canQuickOpen,
    handlersRef,
  } = data;

  const visibleCols = useMemo(
    () => getVisibleEntityColumns(entity, compactColumns, linkedCols),
    [entity, compactColumns, linkedCols],
  );
  const hiddenColCount = Math.max(0, entity.columns.length - visibleCols.length);
  const linkedSet = useMemo(() => new Set(linkedCols.map((c) => c.toLowerCase())), [linkedCols]);
  const activeEdgeSet = useMemo(() => new Set(activeEdgeCols.map((c) => c.toLowerCase())), [activeEdgeCols]);

  return (
    <div
      className={`group/card relative w-full rounded-lg border shadow-md bg-[var(--bg-surface)] text-[var(--text-primary)] ${
        highlighted
          ? 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/45'
          : selected
            ? 'border-[var(--accent-primary)]/80'
            : 'border-[var(--border-strong)]'
      }`}
    >
      {/* 仅横向缩放的右下角手柄（与列右侧连线圆点垂直错开，零操作冲突） */}
      <NodeResizeControl
        position="bottom-right"
        variant={ResizeControlVariant.Handle}
        resizeDirection="horizontal"
        minWidth={220}
        maxWidth={680}
        onResizeEnd={() => handlersRef.current.onNodeResizeEnd()}
        className="!bg-transparent !border-0 !w-4 !h-4 !-right-1.5 !-bottom-1.5 flex items-center justify-center opacity-0 group-hover/card:opacity-100 transition-opacity"
        style={{ cursor: 'ew-resize' }}
      >
        <span
          className="w-4 h-4 rounded-full bg-[var(--bg-elevated)] border border-[var(--accent-primary)]/70 shadow flex items-center justify-center text-[var(--accent-primary)]"
          title="左右拖拽调整表卡片宽度"
        >
          <MoveHorizontal className="w-2.5 h-2.5" />
        </span>
      </NodeResizeControl>

      {/* 表头级左右连接锚点 + 折叠 + 快捷操作 */}
      <div
        className={`relative px-2 py-1.5 bg-[var(--bg-elevated)] border-[var(--border-subtle)] flex items-center gap-1 ${
          collapsed ? 'rounded-lg' : 'rounded-t-lg border-b'
        }`}
      >
        <Handle
          id="tbl-l"
          type="source"
          position={Position.Left}
          className="!w-2.5 !h-2.5 !bg-[var(--accent-primary)] !border-[var(--bg-surface)] opacity-75 group-hover/card:opacity-100"
          title="拖拽此处可创建表级连线"
        />
        <Handle
          id="tbl-r"
          type="source"
          position={Position.Right}
          className="!w-2.5 !h-2.5 !bg-[var(--accent-warning)] !border-[var(--bg-surface)] opacity-75 group-hover/card:opacity-100"
          title="拖拽此处可创建表级连线"
        />

        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            handlersRef.current.onToggleCollapse(id);
          }}
          className="nodrag nopan p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
          title={collapsed ? '展开字段列表' : '折叠字段列表'}
        >
          {collapsed ? <ChevronRight className="w-3.5 h-3.5" /> : <ChevronDown className="w-3.5 h-3.5" />}
        </button>

        <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
        <span
          className="font-semibold text-xs truncate flex-1"
          title={entity.schema ? `${entity.schema}.${entity.table}` : entity.table}
        >
          {showSchemaBadge && entity.schema && (
            <span className="text-[10px] font-normal text-amber-400 mr-0.5">{entity.schema}.</span>
          )}
          {entity.table}
        </span>

        {canQuickOpen && (
          <div className="nodrag nopan flex items-center gap-0.5 opacity-0 group-hover/card:opacity-100 transition-opacity shrink-0">
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                handlersRef.current.onOpenTableData?.(entity);
              }}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--accent-primary)] cursor-pointer"
              title="打开表数据"
            >
              <Rows3 className="w-3 h-3" />
            </button>
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                handlersRef.current.onOpenTableDesigner?.(entity);
              }}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-amber-400 cursor-pointer"
              title="可视化设计表结构"
            >
              <Wrench className="w-3 h-3" />
            </button>
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                handlersRef.current.onCopyTableDDL?.(entity);
              }}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-emerald-400 cursor-pointer"
              title="复制建表 DDL（CREATE TABLE）"
            >
              <Copy className="w-3 h-3" />
            </button>
          </div>
        )}

        <span className="text-[10px] text-[var(--text-muted)] shrink-0 pl-0.5">{entity.columns.length}</span>
      </div>

      {/* 表级备注（开启备注时展示，拉宽卡片自动换行铺开完整阅读） */}
      {!collapsed && showComments && entity.comment && (
        <div
          className="px-2.5 py-1 text-[10.5px] leading-snug text-[var(--text-secondary)] bg-[var(--bg-elevated)]/45 border-b border-[var(--border-subtle)]/70 break-words whitespace-normal"
          title={entity.comment}
        >
          {entity.comment}
        </div>
      )}

      {/* 字段列表 */}
      {!collapsed && (
        <div className="divide-y divide-[var(--border-subtle)]/40">
          {visibleCols.map((col) => {
            const isLinked = linkedSet.has(col.name.toLowerCase());
            const isActiveEdgeCol = activeEdgeSet.has(col.name.toLowerCase());
            return (
              <div
                key={col.name}
                className={`group/col relative px-2.5 py-1 transition-colors ${
                  isActiveEdgeCol
                    ? 'bg-purple-500/20 ring-1 ring-inset ring-purple-400/55'
                    : 'hover:bg-[var(--bg-hover)]/60'
                }`}
                title={
                  col.comment
                    ? `${col.name} (${col.data_type}) — ${col.comment}（拖拽两侧圆点可连线，按住 Shift 拖到已有连线的目标表可合并为复合关联）`
                    : `${col.name} (${col.data_type})（拖拽两侧圆点可连线，按住 Shift 拖到已有连线的目标表可合并为复合关联）`
                }
              >
                <Handle
                  id={colHandleId('l', col.name)}
                  type="source"
                  position={Position.Left}
                  className="!w-2 !h-2 !bg-sky-400 !border-[var(--bg-surface)] opacity-35 group-hover/card:opacity-80 group-hover/col:!opacity-100 group-hover/col:!scale-125 transition-all"
                />
                <Handle
                  id={colHandleId('r', col.name)}
                  type="source"
                  position={Position.Right}
                  className="!w-2 !h-2 !bg-purple-400 !border-[var(--bg-surface)] opacity-35 group-hover/card:opacity-80 group-hover/col:!opacity-100 group-hover/col:!scale-125 transition-all"
                />
                <div className="flex items-center gap-2 text-[11px] font-mono-code min-w-0">
                  <span className="w-3.5 shrink-0 inline-flex justify-center">
                    {col.is_primary_key ? (
                      <KeyRound className="w-3 h-3 text-[var(--accent-warning)]" />
                    ) : col.is_foreign_key || isLinked ? (
                      <Link2 className={`w-3 h-3 ${isActiveEdgeCol ? 'text-purple-300' : 'text-purple-400'}`} />
                    ) : null}
                  </span>
                  <span
                    className={`truncate flex-1 min-w-[68px] ${
                      isActiveEdgeCol ? 'text-purple-200 font-semibold' : 'text-[var(--text-primary)]'
                    }`}
                  >
                    {col.name}
                  </span>
                  <span
                    className="text-[10px] text-[var(--text-muted)] shrink-0 max-w-[62%] truncate text-right"
                    title={col.data_type}
                  >
                    {formatCompactDataType(col.data_type)}
                  </span>
                </div>
                {showComments && col.comment && (
                  <div className="pl-5 pt-0.5 text-[10px] leading-snug text-[var(--text-secondary)] break-words whitespace-normal">
                    {col.comment}
                  </div>
                )}
              </div>
            );
          })}
          {hiddenColCount > 0 && (
            <div className="px-2.5 py-1 text-[10px] text-center text-[var(--text-muted)] bg-[var(--bg-elevated)]/25 rounded-b-lg">
              已折叠 {hiddenColCount} 个普通列（关闭「关键列」可看全部）
            </div>
          )}
        </div>
      )}
    </div>
  );
}

const nodeTypes = {
  tableEntity: TableEntityNode,
  groupZone: GroupZoneNodeView,
  textNote: TextNoteNodeView,
  shapeBadge: ShapeBadgeNodeView,
};

const edgeTypes = {
  erRelation: ERRelationEdge,
};

function estimateCardHeight(entity: ERNode, showComments: boolean): number {
  let h = 34;
  if (showComments && entity.comment) h += 26;
  for (const col of entity.columns) {
    h += showComments && col.comment ? 38 : 24;
  }
  return h;
}

function matchesSearch(entity: ERNode, q: string): boolean {
  if (!q) return false;
  if (entity.table.toLowerCase().includes(q)) return true;
  if ((entity.comment ?? '').toLowerCase().includes(q)) return true;
  return entity.columns.some(
    (c) => c.name.toLowerCase().includes(q) || (c.comment ?? '').toLowerCase().includes(q),
  );
}

/** 纯本地零依赖拓扑分层 + 网格自动布局算法（保留全部现有节点，支持重排） */
function computeAutoLayoutPositions(
  entities: ERNode[],
  edges: ERFlowEdge[],
  showComments: boolean,
): Map<string, { x: number; y: number }> {
  const connectedIds = new Set<string>();
  const inDegree = new Map<string, number>();
  for (const e of edges) {
    connectedIds.add(e.source);
    connectedIds.add(e.target);
    inDegree.set(e.source, (inDegree.get(e.source) ?? 0) + 1);
  }

  const sorted = [...entities].sort((a, b) => {
    const ca = connectedIds.has(a.id) ? 0 : 1;
    const cb = connectedIds.has(b.id) ? 0 : 1;
    if (ca !== cb) return ca - cb;
    const da = inDegree.get(a.id) ?? 0;
    const db = inDegree.get(b.id) ?? 0;
    if (da !== db) return da - db;
    return a.id.localeCompare(b.id);
  });

  const colCount = Math.max(2, Math.min(4, Math.ceil(Math.sqrt(sorted.length))));
  const colY = new Array<number>(colCount).fill(36);
  const colPitch = showComments ? 365 : 320;
  const positions = new Map<string, { x: number; y: number }>();

  sorted.forEach((entity, idx) => {
    const colIdx = idx % colCount;
    const x = 40 + colIdx * colPitch;
    const y = colY[colIdx]!;
    positions.set(entity.id, { x, y });
    colY[colIdx] = y + estimateCardHeight(entity, showComments) + 48;
  });
  return positions;
}

/** 导出 100% 本地分层矢量 SVG ER 图（底层业务分组框 → 中层连线与表卡片 → 顶层文字/便签/图形） */
function buildDiagramSVG(
  nodes: ERCanvasNode[],
  edges: ERFlowEdge[],
  showComments: boolean,
  edgeLabelMode: EdgeLabelMode = 'compact',
): string {
  const visibleNodes = nodes.filter((n) => !n.hidden);
  if (visibleNodes.length === 0) return '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="120"></svg>';
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;

  interface NodeGeom {
    x: number;
    y: number;
    w: number;
    h: number;
    colY: Map<string, number>;
    visibleCols: ERNode['columns'];
    isTable: boolean;
  }
  const geomMap = new Map<string, NodeGeom>();
  const groupNodes: GroupZoneNode[] = [];
  const tableNodesList: TableFlowNode[] = [];
  const fgAnnotationNodes: Array<TextNoteNode | ShapeBadgeNode> = [];

  for (const n of visibleNodes) {
    if (isTableNode(n)) {
      tableNodesList.push(n);
      const entity = n.data.entity;
      const cardW = getNodeActualWidth(n, showComments);
      const colY = new Map<string, number>();
      const visibleCols = n.data.collapsed
        ? []
        : getVisibleEntityColumns(entity, n.data.compactColumns, n.data.linkedCols);
      let curY = 30;
      if (!n.data.collapsed && showComments && entity.comment) curY += 20;
      for (const c of visibleCols) {
        const rowH = showComments && c.comment ? 34 : 21;
        colY.set(c.name, curY + 12);
        curY += rowH;
      }
      const h = n.data.collapsed ? 30 : Math.max(48, curY + 6);
      geomMap.set(n.id, { x: n.position.x, y: n.position.y, w: cardW, h, colY, visibleCols, isTable: true });
      minX = Math.min(minX, n.position.x);
      minY = Math.min(minY, n.position.y);
      maxX = Math.max(maxX, n.position.x + cardW);
      maxY = Math.max(maxY, n.position.y + h);
    } else if (isAnnotationNode(n)) {
      if (n.type === 'groupZone') groupNodes.push(n);
      else fgAnnotationNodes.push(n);
      const { width, height } = getAnnotationBounds(n);
      geomMap.set(n.id, {
        x: n.position.x,
        y: n.position.y,
        w: width,
        h: height,
        colY: new Map(),
        visibleCols: [],
        isTable: false,
      });
      minX = Math.min(minX, n.position.x);
      minY = Math.min(minY, n.position.y);
      maxX = Math.max(maxX, n.position.x + width);
      maxY = Math.max(maxY, n.position.y + height);
    }
  }

  const pad = 48;
  const shiftX = pad - minX;
  const shiftY = pad - minY;
  const svgW = Math.max(600, Math.ceil(maxX - minX + pad * 2));
  const svgH = Math.max(360, Math.ceil(maxY - minY + pad * 2));

  const esc = (s: string) =>
    s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
  const clip = (s: string, maxLen: number) => (s.length > maxLen ? `${s.slice(0, maxLen - 1)}…` : s);

  const lines: string[] = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${svgW}" height="${svgH}" viewBox="0 0 ${svgW} ${svgH}">`,
    `<defs>`,
    `  <marker id="arrow-fk" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="#60a5fa"/></marker>`,
    `  <marker id="arrow-custom" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="#a855f7"/></marker>`,
    `  <marker id="arrow-anno" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="#22d3ee"/></marker>`,
    `</defs>`,
    `<rect width="100%" height="100%" fill="#0d1117"/>`,
  ];

  // 1) 最底层：业务分组框
  for (const gn of groupNodes) {
    lines.push(...renderGroupZoneSVG(gn, shiftX, shiftY, esc));
  }

  // 解析连线端点坐标（同时支持表字段锚点与标注节点四向锚点）
  const resolveAnchorPoint = (
    g: NodeGeom,
    handleId: string | null | undefined,
    colName: string,
    defaultSide: 'left' | 'right',
  ): { x: number; y: number } => {
    if (!g.isTable) {
      if (handleId === 'anno-t') return { x: g.x + shiftX + g.w / 2, y: g.y + shiftY };
      if (handleId === 'anno-b') return { x: g.x + shiftX + g.w / 2, y: g.y + shiftY + g.h };
      if (handleId === 'anno-l') return { x: g.x + shiftX, y: g.y + shiftY + g.h / 2 };
      if (handleId === 'anno-r') return { x: g.x + shiftX + g.w, y: g.y + shiftY + g.h / 2 };
      return { x: g.x + shiftX + (defaultSide === 'left' ? 0 : g.w), y: g.y + shiftY + g.h / 2 };
    }
    const isLeft =
      handleId?.startsWith('col-l:') || handleId === 'tbl-l'
        ? true
        : handleId?.startsWith('col-r:') || handleId === 'tbl-r'
          ? false
          : defaultSide === 'left';
    return {
      x: g.x + shiftX + (isLeft ? 0 : g.w),
      y: g.y + shiftY + (g.colY.get(colName) ?? 15),
    };
  };

  // 2) 中层：物理外键、表间自定义连线与批注连线
  for (const e of edges) {
    if (e.hidden) continue;
    const sg = geomMap.get(e.source);
    const tg = geomMap.get(e.target);
    if (!sg || !tg) continue;
    const origin = e.data?.origin ?? 'custom';
    const isAnno = origin === 'annotation';
    const isCustom = origin === 'custom';
    const pairs = getEdgeColumnPairs(e.data);
    const srcCol = pairs[0]?.sourceColumn || parseHandleColumn(e.sourceHandle);
    const tgtCol = pairs[0]?.targetColumn || parseHandleColumn(e.targetHandle);

    const p1 = resolveAnchorPoint(sg, e.sourceHandle, srcCol, 'right');
    const p2 = resolveAnchorPoint(tg, e.targetHandle, tgtCol, 'left');
    const mx = (p1.x + p2.x) / 2;
    const stroke = isAnno ? '#22d3ee' : isCustom ? '#a855f7' : '#60a5fa';
    const dash = isAnno ? ' stroke-dasharray="4 3"' : isCustom ? ' stroke-dasharray="6 3"' : '';
    const marker = isAnno ? 'url(#arrow-anno)' : isCustom ? 'url(#arrow-custom)' : 'url(#arrow-fk)';
    lines.push(
      `<path d="M ${p1.x} ${p1.y} C ${mx} ${p1.y}, ${mx} ${p2.y}, ${p2.x} ${p2.y}" fill="none" stroke="${stroke}" stroke-width="1.6"${dash} marker-end="${marker}"/>`,
    );
    const label = formatEdgeLabel(e.data, edgeLabelMode);
    if (label) {
      const lx = (p1.x + p2.x) / 2;
      const ly = (p1.y + p2.y) / 2 - 4;
      lines.push(
        `<text x="${lx}" y="${ly}" text-anchor="middle" fill="${isAnno ? '#67e8f9' : isCustom ? '#d8b4fe' : '#94a3b8'}" font-size="10" font-family="sans-serif">${esc(label)}</text>`,
      );
    }
  }

  // 3) 表实体卡片
  for (const n of tableNodesList) {
    const g = geomMap.get(n.id)!;
    const entity = n.data.entity;
    const px = g.x + shiftX;
    const py = g.y + shiftY;
    const maxChars = Math.max(24, Math.floor(g.w / 7.5));
    lines.push(`<g transform="translate(${px},${py})">`);
    lines.push(`<rect width="${g.w}" height="${g.h}" rx="8" fill="#161b22" stroke="#3d4a60" stroke-width="1.2"/>`);
    lines.push(`<rect width="${g.w}" height="28" rx="8" fill="#1e2530"/>`);
    const title = n.data.showSchemaBadge && entity.schema ? `${entity.schema}.${entity.table}` : entity.table;
    lines.push(
      `<text x="12" y="18" fill="#e6edf3" font-size="12" font-weight="600" font-family="sans-serif">${esc(clip(title, maxChars))}</text>`,
    );

    if (!n.data.collapsed) {
      let cy = 30;
      if (showComments && entity.comment) {
        lines.push(`<rect y="28" width="${g.w}" height="20" fill="#18202b"/>`);
        lines.push(
          `<text x="12" y="41" fill="#8b949e" font-size="10" font-family="sans-serif">${esc(clip(entity.comment, maxChars + 6))}</text>`,
        );
        cy += 20;
      }

      g.visibleCols.forEach((c) => {
        const rowH = showComments && c.comment ? 34 : 21;
        const prefix = c.is_primary_key ? 'PK ' : c.is_foreign_key ? 'FK ' : '';
        const compactType = formatCompactDataType(c.data_type);
        const typeMaxChars = Math.max(16, Math.floor((g.w * 0.52) / 6.2));
        lines.push(
          `<text x="12" y="${cy + 14}" fill="#c9d1d9" font-size="11" font-family="monospace">${esc(clip(prefix + c.name, maxChars - 8))}</text>`,
        );
        lines.push(
          `<text x="${g.w - 10}" y="${cy + 14}" text-anchor="end" fill="#8b949e" font-size="10" font-family="monospace">${esc(clip(compactType, typeMaxChars))}</text>`,
        );
        if (showComments && c.comment) {
          lines.push(
            `<text x="18" y="${cy + 27}" fill="#7d8590" font-size="9.5" font-family="sans-serif">${esc(clip(c.comment, maxChars + 8))}</text>`,
          );
        }
        cy += rowH;
      });
    }
    lines.push(`</g>`);
  }

  // 4) 最顶层：文字说明、批注便签与标注图形
  for (const fg of fgAnnotationNodes) {
    lines.push(...renderForegroundAnnotationSVG(fg, shiftX, shiftY, esc));
  }

  lines.push('</svg>');
  return lines.join('\n');
}

function formatSavedTime(tsMs: number): string {
  if (!tsMs) return '';
  const d = new Date(tsMs);
  const p = (v: number) => String(v).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

/**
 * 100% 本地离线 React Flow 增强型 ER 关系图工作区：
 * - 字段级 & 表级自由连线（物理外键蓝色实线受保护 + 自定义逻辑连线紫色虚线可设基数/备注/删除）
 * - 表备注 & 字段备注清晰展示（默认开启，可切换紧凑模式），搜索高亮绝不重置拖拽坐标
 * - 命名保存 / 另存为 / 打开已保存（后端 SQLite 持久化，支持离线打开快照与在线智能合并最新结构）
 * - 支持多 Schema 方言向当前画布引入其他模式表，绘制跨 Schema ER 关系图
 */
export function ERDiagramWorkspace({ tab }: ERDiagramWorkspaceProps) {
  const theme = useWorkbenchStore((s) => s.theme);
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const bumpERRefresh = useWorkbenchStore((s) => s.bumpERRefresh);
  const bumpCatalogRefresh = useWorkbenchStore((s) => s.bumpCatalogRefresh);
  const erRefreshNonce = useWorkbenchStore((s) => s.erRefreshNonce);

  const [loading, setLoading] = useState(true);
  const [syncing, setSyncing] = useState(false);
  const [search, setSearch] = useState('');
  const [hideIsolated, setHideIsolated] = useState(false);
  const [showComments, setShowComments] = useState(true);
  const [compactColumns, setCompactColumns] = useState(false);
  const [edgeLabelMode, setEdgeLabelMode] = useState<EdgeLabelMode>('compact');

  const [nodes, setNodes, onNodesChange] = useNodesState<ERCanvasNode>([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState<ERFlowEdge>([]);

  const [savedMeta, setSavedMeta] = useState<{ id: string; name: string; description: string } | null>(null);
  const [dirty, setDirty] = useState(false);
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null);
  const [selectedAnnotationId, setSelectedAnnotationId] = useState<string | null>(null);
  const [paletteExpanded, setPaletteExpanded] = useState(true);
  /** 元件放置方式：drag（默认，拖入画布即放）| draw（点选元件后在画布点击放置或拉框绘制大小） */
  const [placementMode, setPlacementMode] = useState<PalettePlacementMode>(() => {
    try {
      const saved = window.localStorage.getItem(ER_PLACEMENT_MODE_KEY);
      return saved === 'draw' ? 'draw' : 'drag';
    } catch {
      return 'drag';
    }
  });
  const [activeDrawPreset, setActiveDrawPreset] = useState<PalettePresetKind | null>(null);
  const [isDraggingPaletteOver, setIsDraggingPaletteOver] = useState(false);
  const [drawDraftRect, setDrawDraftRect] = useState<{
    startClientX: number;
    startClientY: number;
    x0: number;
    y0: number;
    x1: number;
    y1: number;
  } | null>(null);

  const switchPlacementMode = (mode: PalettePlacementMode) => {
    setPlacementMode(mode);
    if (mode === 'drag') {
      setActiveDrawPreset(null);
      setDrawDraftRect(null);
    }
    try {
      window.localStorage.setItem(ER_PLACEMENT_MODE_KEY, mode);
    } catch {
      // 忽略存储限制
    }
  };

  useEffect(() => {
    if (!activeDrawPreset) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setActiveDrawPreset(null);
        setDrawDraftRect(null);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [activeDrawPreset]);

  const canvasWrapRef = useRef<HTMLDivElement | null>(null);
  const rfInstanceRef = useRef<ReactFlowInstance<ERCanvasNode, ERFlowEdge> | null>(null);
  /** 追踪 Shift 键实时状态，供按住 Shift 拖线到同对表自动合并为复合字段关联 */
  const shiftPressedRef = useRef(false);
  useEffect(() => {
    const onDown = (e: KeyboardEvent) => {
      if (e.key === 'Shift') shiftPressedRef.current = true;
    };
    const onUp = (e: KeyboardEvent) => {
      if (e.key === 'Shift') shiftPressedRef.current = false;
    };
    const onBlur = () => {
      shiftPressedRef.current = false;
    };
    window.addEventListener('keydown', onDown);
    window.addEventListener('keyup', onUp);
    window.addEventListener('blur', onBlur);
    return () => {
      window.removeEventListener('keydown', onDown);
      window.removeEventListener('keyup', onUp);
      window.removeEventListener('blur', onBlur);
    };
  }, []);

  // 连线标签点击选中回调（通过稳定 ref 注入每条边，点击胶囊标签本身即可精准选中连线）
  const edgeHandlersRef = useRef<EREdgeActionHandlers>({
    onSelectEdge: () => {},
  });
  edgeHandlersRef.current = {
    onSelectEdge: (edgeId: string) => {
      setSelectedAnnotationId(null);
      setSelectedEdgeId(edgeId);
    },
  };

  /** 分组框拖动期间软包容联动缓存：拖动分组框时同步平移框内所有表与便签（按住 Alt 仅移框） */
  const groupDragRef = useRef<{
    groupId: string;
    startX: number;
    startY: number;
    children: Array<{ id: string; startX: number; startY: number }>;
  } | null>(null);

  // 稳定标注节点事件回调引用
  const annotationHandlersRef = useRef<AnnotationActionHandlers>({
    onUpdateData: () => {},
    onResizeEnd: () => {},
  });
  annotationHandlersRef.current = {
    onUpdateData: (nodeId, patch) => {
      setNodes((prev) =>
        prev.map((n) => (n.id === nodeId ? ({ ...n, data: { ...n.data, ...patch } } as ERCanvasNode) : n)),
      );
      setDirty(true);
    },
    onResizeEnd: () => {
      setDirty(true);
    },
  };

  /** 将持久化的 SavedERAnnotation 还原为 React Flow 节点 */
  const restoreAnnotationNode = useCallback(
    (item: SavedERAnnotation): ERAnnotationNode => {
      const baseStyle = { width: item.width, height: item.height };
      if (item.type === 'groupZone') {
        return {
          id: item.id,
          type: 'groupZone',
          dragHandle: '.er-group-drag-handle',
          position: item.position ?? { x: 40, y: 40 },
          style: { ...baseStyle, pointerEvents: 'none' },
          zIndex: -10,
          deletable: true,
          data: {
            title: item.data.title ?? '业务分组',
            description: item.data.description ?? '',
            color: item.data.color ?? 'blue',
            borderStyle: item.data.borderStyle ?? 'dashed',
            handlersRef: annotationHandlersRef,
          },
        };
      }
      if (item.type === 'shapeBadge') {
        return {
          id: item.id,
          type: 'shapeBadge',
          position: item.position ?? { x: 40, y: 40 },
          style: baseStyle,
          zIndex: 8,
          deletable: true,
          data: {
            shape: item.data.shape ?? 'rounded',
            text: item.data.text ?? '外部系统',
            color: item.data.color ?? 'cyan',
            borderStyle: item.data.borderStyle ?? 'solid',
            fontSize: item.data.fontSize ?? 'md',
            handlersRef: annotationHandlersRef,
          },
        };
      }
      return {
        id: item.id,
        type: 'textNote',
        position: item.position ?? { x: 40, y: 40 },
        style: baseStyle,
        zIndex: 10,
        deletable: true,
        data: {
          variant: item.data.variant ?? 'note',
          text: item.data.text ?? '',
          color: item.data.color ?? (item.data.variant === 'text' ? 'none' : 'amber'),
          fontSize: item.data.fontSize ?? (item.data.variant === 'text' ? 'lg' : 'sm'),
          align: item.data.align ?? 'left',
          handlersRef: annotationHandlersRef,
        },
      };
    },
    [],
  );

  /** 按预设类型在指定画布坐标创建新的标注元件（支持中心落点或拉框精确左上角+自定义宽高） */
  const createAnnotationAt = useCallback(
    (
      preset: PalettePresetKind,
      pos: { x: number; y: number },
      box?: { width: number; height: number; anchor?: 'center' | 'top-left' },
    ) => {
      const id = `anno-${preset}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 5)}`;
      const isTopLeft = box?.anchor === 'top-left';
      let node: ERAnnotationNode;
      if (preset === 'group') {
        const w = Math.max(180, Math.round(box?.width ?? 440));
        const h = Math.max(120, Math.round(box?.height ?? 300));
        node = {
          id,
          type: 'groupZone',
          dragHandle: '.er-group-drag-handle',
          position: {
            x: Math.round(isTopLeft ? pos.x : pos.x - w / 2),
            y: Math.round(isTopLeft ? pos.y : pos.y - h / 2),
          },
          style: { width: w, height: h, pointerEvents: 'none' },
          zIndex: -10,
          deletable: true,
          selected: true,
          data: {
            title: '业务分组',
            description: '双击编辑说明',
            color: 'blue',
            borderStyle: 'dashed',
            handlersRef: annotationHandlersRef,
          },
        };
      } else if (preset === 'text') {
        const w = Math.max(120, Math.round(box?.width ?? 220));
        const h = Math.max(44, Math.round(box?.height ?? 64));
        node = {
          id,
          type: 'textNote',
          position: {
            x: Math.round(isTopLeft ? pos.x : pos.x - w / 2),
            y: Math.round(isTopLeft ? pos.y : pos.y - h / 2),
          },
          style: { width: w, height: h },
          zIndex: 10,
          deletable: true,
          selected: true,
          data: {
            variant: 'text',
            text: '设计标题 / 说明文字',
            color: 'none',
            fontSize: 'lg',
            align: 'left',
            handlersRef: annotationHandlersRef,
          },
        };
      } else if (preset === 'note') {
        const w = Math.max(140, Math.round(box?.width ?? 220));
        const h = Math.max(68, Math.round(box?.height ?? 108));
        node = {
          id,
          type: 'textNote',
          position: {
            x: Math.round(isTopLeft ? pos.x : pos.x - w / 2),
            y: Math.round(isTopLeft ? pos.y : pos.y - h / 2),
          },
          style: { width: w, height: h },
          zIndex: 10,
          deletable: true,
          selected: true,
          data: {
            variant: 'note',
            text: '批注说明：\n双击编辑，悬停圆点可拉线指向表',
            color: 'amber',
            fontSize: 'sm',
            align: 'left',
            handlersRef: annotationHandlersRef,
          },
        };
      } else {
        const w = Math.max(100, Math.round(box?.width ?? 160));
        const h = Math.max(44, Math.round(box?.height ?? 56));
        node = {
          id,
          type: 'shapeBadge',
          position: {
            x: Math.round(isTopLeft ? pos.x : pos.x - w / 2),
            y: Math.round(isTopLeft ? pos.y : pos.y - h / 2),
          },
          style: { width: w, height: h },
          zIndex: 8,
          deletable: true,
          selected: true,
          data: {
            shape: 'rounded',
            text: '外部服务 / 流程',
            color: 'cyan',
            borderStyle: 'solid',
            fontSize: 'md',
            handlersRef: annotationHandlersRef,
          },
        };
      }
      setNodes((prev) => [...prev.map((n) => (n.selected ? { ...n, selected: false } : n)), node]);
      setSelectedEdgeId(null);
      setSelectedAnnotationId(id);
      setDirty(true);
    },
    [setNodes],
  );

  /** 点击元件按钮：拖放模式下不凭空往屏幕中央丢元件，仅引导拖入或切到点画模式；点画模式下激活十字准星放置/拉框绘制 */
  const handlePaletteButtonClick = (preset: PalettePresetKind) => {
    if (placementMode === 'drag') {
      toast.info(
        `请按住「${PRESET_LABELS[preset]}」直接拖入右侧画布放置`,
        '也可在元件条底部切换为「点画」模式，在画布上点击或拉框绘制',
      );
      return;
    }
    setActiveDrawPreset((cur) => (cur === preset ? null : preset));
    setDrawDraftRect(null);
  };

  /** 估算任意画布节点宽高（用于软包容判定与一键框选建组） */
  const getAnyNodeBox = useCallback(
    (n: ERCanvasNode): { x: number; y: number; w: number; h: number } => {
      if (isAnnotationNode(n)) {
        const { width, height } = getAnnotationBounds(n);
        return { x: n.position.x, y: n.position.y, w: width, h: height };
      }
      const w = getNodeActualWidth(n, showComments);
      const h =
        typeof n.measured?.height === 'number' && n.measured.height > 20
          ? n.measured.height
          : n.data.collapsed
            ? 32
            : estimateCardHeight(n.data.entity, showComments);
      return { x: n.position.x, y: n.position.y, w, h };
    },
    [showComments],
  );

  /** 分组框软包容拖动开始：锁定当前框内的表/文字/便签/图形 */
  const handleNodeDragStart: OnNodeDrag<ERCanvasNode> = useCallback(
    (_ev, dragged) => {
      if (dragged.type !== 'groupZone') {
        groupDragRef.current = null;
        return;
      }
      const gBox = getAnyNodeBox(dragged);
      const gArea = gBox.w * gBox.h;
      const children: Array<{ id: string; startX: number; startY: number }> = [];
      for (const other of nodes) {
        if (other.id === dragged.id || other.hidden) continue;
        const oBox = getAnyNodeBox(other);
        if (other.type === 'groupZone' && oBox.w * oBox.h >= gArea) continue;
        const cx = oBox.x + oBox.w / 2;
        const cy = oBox.y + oBox.h / 2;
        if (cx >= gBox.x && cx <= gBox.x + gBox.w && cy >= gBox.y && cy <= gBox.y + gBox.h) {
          children.push({ id: other.id, startX: other.position.x, startY: other.position.y });
        }
      }
      groupDragRef.current = {
        groupId: dragged.id,
        startX: dragged.position.x,
        startY: dragged.position.y,
        children,
      };
    },
    [getAnyNodeBox, nodes],
  );

  /** 分组框拖动中：未按 Alt 时同步平移框内所有对象，丝滑不掉队 */
  const handleNodeDrag: OnNodeDrag<ERCanvasNode> = useCallback(
    (ev, dragged) => {
      const ctx = groupDragRef.current;
      if (!ctx || ctx.groupId !== dragged.id || ctx.children.length === 0) return;
      if ('altKey' in ev && ev.altKey) return;
      const dx = dragged.position.x - ctx.startX;
      const dy = dragged.position.y - ctx.startY;
      const childMap = new Map(ctx.children.map((c) => [c.id, c]));
      setNodes((prev) =>
        prev.map((n) => {
          const init = childMap.get(n.id);
          if (!init) return n;
          return { ...n, position: { x: init.startX + dx, y: init.startY + dy } };
        }),
      );
    },
    [setNodes],
  );

  const handleNodeDragStop: OnNodeDrag<ERCanvasNode> = useCallback(() => {
    groupDragRef.current = null;
    setDirty(true);
  }, []);

  /** 将当前框选的多个对象一键包入一个新的业务分组框 */
  const handleWrapSelectionInGroup = () => {
    const targets = nodes.filter((n) => n.selected && !n.hidden && n.type !== 'groupZone');
    if (targets.length === 0) return;
    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;
    for (const n of targets) {
      const b = getAnyNodeBox(n);
      minX = Math.min(minX, b.x);
      minY = Math.min(minY, b.y);
      maxX = Math.max(maxX, b.x + b.w);
      maxY = Math.max(maxY, b.y + b.h);
    }
    const padX = 28;
    const padTop = 52;
    const padBottom = 28;
    const id = `anno-group-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 5)}`;
    const groupNode: GroupZoneNode = {
      id,
      type: 'groupZone',
      dragHandle: '.er-group-drag-handle',
      position: { x: Math.round(minX - padX), y: Math.round(minY - padTop) },
      style: {
        width: Math.max(240, Math.round(maxX - minX + padX * 2)),
        height: Math.max(160, Math.round(maxY - minY + padTop + padBottom)),
        pointerEvents: 'none',
      },
      zIndex: -10,
      deletable: true,
      selected: true,
      data: {
        title: '业务域分组',
        description: `包含 ${targets.length} 个对象`,
        color: 'blue',
        borderStyle: 'dashed',
        handlersRef: annotationHandlersRef,
      },
    };
    setNodes((prev) => [groupNode, ...prev.map((n) => (n.selected ? { ...n, selected: false } : n))]);
    setSelectedAnnotationId(id);
    setSelectedEdgeId(null);
    setDirty(true);
    toast.success(`已为 ${targets.length} 个对象创建业务分组框`);
  };

  // 新增关系连线弹窗
  const [applyFkModal, setApplyFkModal] = useState<{
    open: boolean;
    edgeId: string;
    fkName: string;
    srcTableExpr: string;
    tgtTableExpr: string;
    srcColsExpr: string;
    tgtColsExpr: string;
    onDelete: string;
    onUpdate: string;
  }>({
    open: false,
    edgeId: '',
    fkName: '',
    srcTableExpr: '',
    tgtTableExpr: '',
    srcColsExpr: '',
    tgtColsExpr: '',
    onDelete: 'NO ACTION',
    onUpdate: 'NO ACTION',
  });
  const [applyingFk, setApplyingFk] = useState(false);

  const [addEdgeModal, setAddEdgeModal] = useState<{
    open: boolean;
    sourceId: string;
    targetId: string;
    pairs: ColumnPair[];
    cardinality: EdgeCardinality;
    note: string;
  }>({
    open: false,
    sourceId: '',
    targetId: '',
    pairs: [{ sourceColumn: '', targetColumn: '' }],
    cardinality: 'N:1',
    note: '',
  });

  // 稳定节点事件回调引用（避免因回调重建引起全部节点不必要重渲染）
  const nodeHandlersRef = useRef<TableNodeActionHandlers>({
    onToggleCollapse: () => {},
    onNodeResizeEnd: () => {},
  });

  // 连接列表（供表卡片快捷打开表数据 / 设计表以及生成 JOIN SQL 打开新查询页签）
  const connectionsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) return [];
      return data.connections;
    },
    staleTime: 60_000,
  });

  const currentConn = useMemo(
    () => connectionsQuery.data?.find((c) => c.conn_id === tab.connId) ?? null,
    [connectionsQuery.data, tab.connId],
  );

  // 更新稳定事件处理器
  nodeHandlersRef.current = {
    onToggleCollapse: (nodeId: string) => {
      setNodes((prev) =>
        prev.map((n) =>
          n.id === nodeId && isTableNode(n)
            ? { ...n, data: { ...n.data, collapsed: !n.data.collapsed } }
            : n,
        ),
      );
      setDirty(true);
    },
    onOpenTableData: (entity: ERNode) => {
      if (!currentConn) {
        toast.warning('未找到对应的数据库连接配置，无法直接打开表数据');
        return;
      }
      openTableDataTab(currentConn, tab.database, entity.schema || tab.schema, entity.table);
    },
    onOpenTableDesigner: (entity: ERNode) => {
      if (!currentConn) {
        toast.warning('未找到对应的数据库连接配置，无法直接设计表');
        return;
      }
      openTableDesignerTab(currentConn, tab.database, entity.schema || tab.schema, entity.table, 'alter');
    },
    onCopyTableDDL: (entity: ERNode) => {
      void (async () => {
        const sid = await ensureTabSession(tab.id);
        if (!sid) return;
        const { data, error } = await apiClient.POST('/api/v1/schema/table/quick-sql', {
          body: {
            session_id: sid,
            schema: entity.schema || tab.schema || undefined,
            table: entity.table,
            template_kind: 'create',
          },
        });
        if (error || !data?.sql) {
          toast.error(`生成「${entity.table}」建表 DDL 失败`, extractApiError(error));
          return;
        }
        const ok = await safeCopyText(data.sql);
        if (ok) {
          toast.success(`已复制「${entity.table}」建表 DDL 到剪贴板`);
        } else {
          openTextOutputTab(`DDL · ${entity.table}.sql`, data.sql, 'sql');
          toast.warning('浏览器限制自动复制，已在新页签打开建表 DDL');
        }
      })();
    },
    onNodeResizeEnd: () => {
      setDirty(true);
    },
  };

  // 保存 / 另存为弹窗
  const [saveDialog, setSaveDialog] = useState<{
    open: boolean;
    saveAs: boolean;
    name: string;
    description: string;
    saving: boolean;
  }>({ open: false, saveAs: false, name: '', description: '', saving: false });

  // 打开已保存弹窗
  const [openDialog, setOpenDialog] = useState(false);
  const [openFilter, setOpenFilter] = useState('');

  // 跨 Schema 添加表弹窗
  const [addSchemaModal, setAddSchemaModal] = useState(false);
  const [availableSchemas, setAvailableSchemas] = useState<string[]>([]);
  const [pickedSchema, setPickedSchema] = useState('');
  const [schemaTables, setSchemaTables] = useState<string[]>([]);
  const [selectedAddTables, setSelectedAddTables] = useState<Set<string>>(new Set());
  const [loadingSchemaTables, setLoadingSchemaTables] = useState(false);
  const [addingTables, setAddingTables] = useState(false);

  const dialectsQuery = useQuery({
    queryKey: ['dialects'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/dialects');
      if (error || !data) throw new Error(extractApiError(error));
      return data.dialects;
    },
    staleTime: Infinity,
  });
  const supportsSchema = useMemo(
    () => dialectsQuery.data?.find((d) => d.id === tab.driver)?.supports_schema ?? false,
    [dialectsQuery.data, tab.driver],
  );

  const savedListQuery = useQuery({
    queryKey: ['saved-er-diagrams', erRefreshNonce],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/schema/er/saved');
      if (error || !data) throw new Error(extractApiError(error));
      return data.items;
    },
    enabled: openDialog,
  });

  /** 判定画布是否包含多个不同 Schema，决定卡片标题是否显示 schema. 徽标 */
  const computeMultiSchema = (list: Array<{ entity: ERNode }>) => {
    const set = new Set<string>();
    for (const item of list) {
      if (item.entity.schema) set.add(item.entity.schema.toLowerCase());
    }
    return set.size > 1;
  };

  /** 从保存的快照载荷恢复画布 */
  const applySavedRecord = useCallback(
    (rec: {
      id: string;
      name: string;
      description?: string;
      payload_json: string;
      database?: string;
      schema?: string;
      conn_id?: string;
      conn_name?: string;
      driver?: string;
    }) => {
      let payload: SavedERPayload | null = null;
      try {
        payload = JSON.parse(rec.payload_json) as SavedERPayload;
      } catch {
        payload = null;
      }
      if (!payload || !Array.isArray(payload.nodes)) {
        toast.error('无法解析已保存的 ER 图快照');
        return;
      }
      const nextShowComments = payload.options?.showComments ?? true;
      const nextHideIsolated = payload.options?.hideIsolated ?? false;
      const nextCompactColumns = payload.options?.compactColumns ?? false;
      const nextEdgeLabelMode: EdgeLabelMode = payload.options?.edgeLabelMode ?? 'compact';
      const multiSchema = computeMultiSchema(payload.nodes);
      const defaultW = nextShowComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;

      const flowNodes: TableFlowNode[] = payload.nodes.map((n) => ({
        id: n.id,
        type: 'tableEntity',
        position: n.position ?? { x: 40, y: 40 },
        style: { width: n.width && n.width >= 200 ? n.width : defaultW },
        deletable: false,
        data: {
          entity: n.entity,
          highlighted: false,
          showComments: nextShowComments,
          showSchemaBadge: multiSchema,
          collapsed: Boolean(n.collapsed),
          compactColumns: nextCompactColumns,
          linkedCols: [],
          activeEdgeCols: [],
          canQuickOpen: Boolean(rec.conn_id || tab.connId),
          handlersRef: nodeHandlersRef,
        },
      }));
      const annotationNodes: ERAnnotationNode[] = (payload.annotations ?? []).map((item) =>
        restoreAnnotationNode(item),
      );
      const flowEdges: ERFlowEdge[] = (payload.edges ?? []).map((e) => decorateFlowEdge(e));

      setShowComments(nextShowComments);
      setHideIsolated(nextHideIsolated);
      setCompactColumns(nextCompactColumns);
      setEdgeLabelMode(nextEdgeLabelMode);
      setNodes([...annotationNodes.filter((a) => a.type === 'groupZone'), ...flowNodes, ...annotationNodes.filter((a) => a.type !== 'groupZone')]);
      setEdges(flowEdges);
      setSavedMeta({ id: rec.id, name: rec.name, description: rec.description || '' });
      setDirty(false);
      setSelectedEdgeId(null);
      setSelectedAnnotationId(null);
      updateTab(tab.id, {
        erDiagramId: rec.id,
        title: `ER · ${rec.name}`,
        ...(rec.conn_id ? { connId: rec.conn_id } : {}),
        ...(rec.conn_name ? { connName: rec.conn_name } : {}),
        ...(rec.driver ? { driver: rec.driver } : {}),
        ...(rec.database ? { database: rec.database } : {}),
        ...(rec.schema !== undefined ? { schema: rec.schema } : {}),
      });
    },
    [restoreAnnotationNode, setEdges, setNodes, tab.connId, tab.id, updateTab],
  );

  /** 从数据库首次自省生成 ER 图 */
  const loadFreshFromDB = useCallback(async () => {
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
      const nodeMap = new Map<string, ERNode>();
      for (const n of data.nodes) nodeMap.set(n.id, n);
      const fkEdges = buildFKEdgesFromDiagram(data.edges, nodeMap);
      const positions = computeAutoLayoutPositions(data.nodes, fkEdges, true);
      const multiSchema = computeMultiSchema(data.nodes.map((entity) => ({ entity })));

      const flowNodes: TableFlowNode[] = data.nodes.map((entity) => ({
        id: entity.id,
        type: 'tableEntity',
        position: positions.get(entity.id) ?? { x: 40, y: 40 },
        style: { width: DEFAULT_CARD_WIDTH_COMMENTS },
        deletable: false,
        data: {
          entity,
          highlighted: false,
          showComments: true,
          showSchemaBadge: multiSchema,
          collapsed: false,
          compactColumns: false,
          linkedCols: [],
          activeEdgeCols: [],
          canQuickOpen: Boolean(tab.connId),
          handlersRef: nodeHandlersRef,
        },
      }));
      setNodes(flowNodes);
      setEdges(fkEdges);
      setSavedMeta(null);
      setDirty(false);
      setSelectedEdgeId(null);
      setSelectedAnnotationId(null);
    } finally {
      setLoading(false);
    }
  }, [setEdges, setNodes, tab.connId, tab.id, tab.schema]);

  /** 初始化：若页签绑定了 erDiagramId 则优先从后端 SQLite 恢复，否则自省当前数据库 */
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      if (tab.erDiagramId) {
        setLoading(true);
        try {
          const { data, error } = await apiClient.GET('/api/v1/schema/er/saved/{diagram_id}', {
            params: { path: { diagram_id: tab.erDiagramId } },
          });
          if (cancelled) return;
          if (error || !data) {
            toast.error('打开已保存 ER 图失败', extractApiError(error));
            return;
          }
          applySavedRecord(data);
        } finally {
          if (!cancelled) setLoading(false);
        }
      } else {
        await loadFreshFromDB();
      }
    })();
    return () => {
      cancelled = true;
    };
    // 仅在页签初始化或外部切换绑定 erDiagramId 时加载
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab.id, tab.erDiagramId]);

  /** 搜索高亮、显示备注、关键列模式、已连线字段与隐藏孤立表：原地更新样式/hidden，绝不重置已拖拽坐标与宽度 */
  useEffect(() => {
    const q = search.trim().toLowerCase();
    const connectedIds = new Set<string>();
    const linkedColsByNode = new Map<string, Set<string>>();
    const addLinked = (nodeId: string, col: string) => {
      if (!col) return;
      let set = linkedColsByNode.get(nodeId);
      if (!set) {
        set = new Set<string>();
        linkedColsByNode.set(nodeId, set);
      }
      set.add(col);
    };
    for (const e of edges) {
      connectedIds.add(e.source);
      connectedIds.add(e.target);
      for (const pair of getEdgeColumnPairs(e.data)) {
        addLinked(e.source, pair.sourceColumn);
        addLinked(e.target, pair.targetColumn);
      }
      addLinked(e.source, parseHandleColumn(e.sourceHandle));
      addLinked(e.target, parseHandleColumn(e.targetHandle));
    }
    const activeColsByNode = new Map<string, Set<string>>();
    const addActive = (nodeId: string, col: string) => {
      if (!col) return;
      let set = activeColsByNode.get(nodeId);
      if (!set) {
        set = new Set<string>();
        activeColsByNode.set(nodeId, set);
      }
      set.add(col);
    };
    const activeEdgeObj = selectedEdgeId ? edges.find((e) => e.id === selectedEdgeId) : null;
    if (activeEdgeObj) {
      for (const pair of getEdgeColumnPairs(activeEdgeObj.data)) {
        addActive(activeEdgeObj.source, pair.sourceColumn);
        addActive(activeEdgeObj.target, pair.targetColumn);
      }
      addActive(activeEdgeObj.source, parseHandleColumn(activeEdgeObj.sourceHandle));
      addActive(activeEdgeObj.target, parseHandleColumn(activeEdgeObj.targetHandle));
    }

    const multiSchema = computeMultiSchema(
      nodes.filter(isTableNode).map((n) => ({ entity: n.data.entity })),
    );
    const canQuickOpen = Boolean(currentConn);

    setNodes((prev) => {
      let changed = false;
      const next = prev.map((n) => {
        if (!isTableNode(n)) return n;
        const nextHighlighted = matchesSearch(n.data.entity, q);
        const nextHidden = hideIsolated && edges.length > 0 && !connectedIds.has(n.id);
        const nextLinked = Array.from(linkedColsByNode.get(n.id) ?? []).sort();
        const nextActiveCols = Array.from(activeColsByNode.get(n.id) ?? []).sort();
        const sameLinked =
          nextLinked.length === n.data.linkedCols.length &&
          nextLinked.every((v, idx) => v === n.data.linkedCols[idx]);
        const sameActive =
          nextActiveCols.length === n.data.activeEdgeCols.length &&
          nextActiveCols.every((v, idx) => v === n.data.activeEdgeCols[idx]);
        if (
          n.data.highlighted === nextHighlighted &&
          n.data.showComments === showComments &&
          n.data.showSchemaBadge === multiSchema &&
          n.data.compactColumns === compactColumns &&
          n.data.canQuickOpen === canQuickOpen &&
          sameLinked &&
          sameActive &&
          Boolean(n.hidden) === nextHidden
        ) {
          return n;
        }
        changed = true;
        return {
          ...n,
          hidden: nextHidden,
          data: {
            ...n.data,
            highlighted: nextHighlighted,
            showComments,
            showSchemaBadge: multiSchema,
            compactColumns,
            linkedCols: nextLinked,
            activeEdgeCols: nextActiveCols,
            canQuickOpen,
          },
        };
      });
      return changed ? next : prev;
    });
  }, [search, showComments, hideIsolated, compactColumns, selectedEdgeId, currentConn, edges, nodes.length, setNodes]);

  /** 折叠态或关键列模式变更时，自动将受影响边的 Handle 柔和收拢到表头或还原回精准字段锚点 */
  const collapseSignature = useMemo(
    () =>
      nodes
        .filter(isTableNode)
        .map((n) => `${n.id}:${n.data.collapsed ? 1 : 0}:${n.data.compactColumns ? 1 : 0}`)
        .join('|'),
    [nodes],
  );
  useEffect(() => {
    if (nodes.length === 0 || edges.length === 0) return;
    const nodeMap = new Map(nodes.map((n) => [n.id, n]));
    setEdges((prev) => {
      let changed = false;
      const next = prev.map((e) => {
        const { sourceHandle, targetHandle } = resolveEffectiveEdgeHandles(e, nodeMap);
        if (e.sourceHandle === sourceHandle && e.targetHandle === targetHandle) return e;
        changed = true;
        return { ...e, sourceHandle, targetHandle };
      });
      return changed ? next : prev;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [collapseSignature, setEdges]);

  /** 在线从数据库同步最新结构，同时 100% 保留现有拖拽坐标、全部业务分组框/文字/图形标注与自定义连线 */
  const handleSyncFromDB = async () => {
    if (syncing) return;
    if (!tab.connId) {
      toast.warning('该 ER 图未关联数据库连接，无法在线同步表结构');
      return;
    }
    setSyncing(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;

      const curTableNodes = nodes.filter(isTableNode);
      const curAnnotations = nodes.filter(isAnnotationNode);

      // 收集画布当前涉及的所有 Schema（支持跨 Schema ER 图全量同步）
      const schemaSet = new Set<string>();
      for (const n of curTableNodes) {
        schemaSet.add(n.data.entity.schema || '');
      }
      if (schemaSet.size === 0) {
        schemaSet.add(tab.schema || '');
      }

      const diagrams: ERDiagram[] = [];
      for (const sch of schemaSet) {
        const { data, error } = await apiClient.POST('/api/v1/schema/er', {
          body: { session_id: sid, schema: sch || undefined },
        });
        if (!error && data) {
          diagrams.push(data);
        }
      }
      if (diagrams.length === 0) {
        toast.error('同步表结构失败，请检查数据库连接状态');
        return;
      }

      const existingNodeMap = new Map(curTableNodes.map((n) => [n.id, n]));
      let maxRightX = 40;
      for (const n of curTableNodes) {
        maxRightX = Math.max(maxRightX, n.position.x + getNodeActualWidth(n, showComments) + 64);
      }

      const mergedEntities = new Map<string, ERNode>();
      const allRawFKEdges: EREdge[] = [];
      for (const d of diagrams) {
        for (const entity of d.nodes) {
          // 若当前为多 Schema 画布且某附加 Schema 原先只引入了部分表，则仅更新已有表；主 Schema 全量同步
          const isPrimarySchema = (entity.schema || '').toLowerCase() === (tab.schema || '').toLowerCase();
          if (schemaSet.size > 1 && !isPrimarySchema && !existingNodeMap.has(entity.id)) {
            continue;
          }
          mergedEntities.set(entity.id, entity);
        }
        allRawFKEdges.push(...d.edges);
      }

      const nextEntities = Array.from(mergedEntities.values());
      const multiSchema = computeMultiSchema(nextEntities.map((entity) => ({ entity })));
      let newY = 36;
      const defaultW = showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;
      const nextTableNodes: TableFlowNode[] = nextEntities.map((entity) => {
        const prevNode = existingNodeMap.get(entity.id);
        if (prevNode) {
          return {
            id: entity.id,
            type: 'tableEntity',
            position: prevNode.position,
            style: { width: getNodeActualWidth(prevNode, showComments) },
            deletable: false,
            data: {
              entity,
              highlighted: matchesSearch(entity, search.trim().toLowerCase()),
              showComments,
              showSchemaBadge: multiSchema,
              collapsed: prevNode.data.collapsed,
              compactColumns,
              linkedCols: prevNode.data.linkedCols,
              activeEdgeCols: prevNode.data.activeEdgeCols,
              canQuickOpen: Boolean(currentConn),
              handlersRef: nodeHandlersRef,
            },
          };
        }
        const placed = { x: maxRightX, y: newY };
        newY += estimateCardHeight(entity, showComments) + 40;
        return {
          id: entity.id,
          type: 'tableEntity',
          position: placed,
          style: { width: defaultW },
          deletable: false,
          data: {
            entity,
            highlighted: matchesSearch(entity, search.trim().toLowerCase()),
            showComments,
            showSchemaBadge: multiSchema,
            collapsed: false,
            compactColumns,
            linkedCols: [],
            activeEdgeCols: [],
            canQuickOpen: Boolean(currentConn),
            handlersRef: nodeHandlersRef,
          },
        };
      });

      const validTableMap = new Map(nextEntities.map((e) => [e.id, e]));
      const validNodeIds = new Set<string>([
        ...nextEntities.map((e) => e.id),
        ...curAnnotations.map((a) => a.id),
      ]);
      const fkEdges = buildFKEdgesFromDiagram(allRawFKEdges, validTableMap);
      // 完整保留用户手工创建的自定义关系连线与批注连线（只要两端节点仍存在）
      const preservedUserEdges = edges.filter(
        (e) =>
          (e.data?.origin === 'custom' || e.data?.origin === 'annotation') &&
          validNodeIds.has(e.source) &&
          validNodeIds.has(e.target),
      );

      setNodes([
        ...curAnnotations.filter((a) => a.type === 'groupZone'),
        ...nextTableNodes,
        ...curAnnotations.filter((a) => a.type !== 'groupZone'),
      ]);
      setEdges([...fkEdges, ...preservedUserEdges]);
      setDirty(true);
      const annoHint = curAnnotations.length > 0 ? ` · 保留 ${curAnnotations.length} 个标注/分组` : '';
      toast.success(
        `已同步最新表结构（${nextTableNodes.length} 张表 · ${fkEdges.length} 外键 · 保留 ${preservedUserEdges.length} 条连线${annoHint}）`,
      );
    } finally {
      setSyncing(false);
    }
  };

  /** 手工拖拽创建新连线（支持 Shift+拖线自动追加到两表已有自定义连线中形成复合字段关联） */
  const handleConnect = useCallback(
    (conn: Connection) => {
      if (!conn.source || !conn.target) return;
      const srcNode = nodes.find((n) => n.id === conn.source);
      const tgtNode = nodes.find((n) => n.id === conn.target);
      const involvesAnnotation = isAnnotationNode(srcNode) || isAnnotationNode(tgtNode);

      const srcCol = parseHandleColumn(conn.sourceHandle);
      const tgtCol = parseHandleColumn(conn.targetHandle);

      // 按住 Shift 从表列拖向已有同向自定义连线的目标表 → 自动合并为复合多字段映射，避免产生多余重叠线
      if (!involvesAnnotation && shiftPressedRef.current && (srcCol || tgtCol)) {
        const existing = edges.find(
          (e) => e.source === conn.source && e.target === conn.target && e.data?.origin === 'custom',
        );
        if (existing) {
          const curPairs = getEdgeColumnPairs(existing.data);
          const dup = curPairs.some(
            (p) => p.sourceColumn === srcCol && p.targetColumn === tgtCol,
          );
          const nextPairs = dup ? curPairs : [...curPairs, { sourceColumn: srcCol, targetColumn: tgtCol }];
          const nextData = normalizeEdgePairsData(existing.data ?? { origin: 'custom' }, nextPairs, {
            dropEmpty: true,
          });
          setEdges((prev) =>
            prev.map((e) =>
              e.id === existing.id
                ? decorateFlowEdge({
                    id: e.id,
                    source: e.source,
                    target: e.target,
                    sourceHandle: e.sourceHandle,
                    targetHandle: e.targetHandle,
                    data: nextData,
                  })
                : e,
            ),
          );
          setSelectedAnnotationId(null);
          setSelectedEdgeId(existing.id);
          setDirty(true);
          toast.success(`已追加字段映射到复合关联（共 ${nextPairs.length} 组字段）`);
          return;
        }
      }

      const id = `${involvesAnnotation ? 'anno-edge' : 'custom'}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
      const pairs: ColumnPair[] =
        !involvesAnnotation && (srcCol || tgtCol) ? [{ sourceColumn: srcCol, targetColumn: tgtCol }] : [];
      const newEdge = decorateFlowEdge({
        id,
        source: conn.source,
        target: conn.target,
        sourceHandle: conn.sourceHandle,
        targetHandle: conn.targetHandle,
        data: involvesAnnotation
          ? {
              origin: 'annotation',
              note: '',
            }
          : {
              origin: 'custom',
              sourceColumn: srcCol,
              targetColumn: tgtCol,
              columnPairs: pairs,
              cardinality: 'N:1',
              note: '',
            },
      });
      setEdges((eds) => addEdge(newEdge, eds));
      setSelectedAnnotationId(null);
      setSelectedEdgeId(id);
      setDirty(true);
    },
    [edges, nodes, setEdges],
  );

  /** 拖拽自定义/批注连线两端箭头重新吸附到其他字段或节点（免删重连） */
  const handleReconnect: OnReconnect<ERFlowEdge> = useCallback(
    (oldEdge, newConn) => {
      if (oldEdge.data?.origin === 'fk') return;
      if (!newConn.source || !newConn.target) return;
      setEdges((prev) => {
        const updatedList = reconnectEdge(oldEdge, newConn, prev);
        return updatedList.map((e) => {
          if (e.id !== oldEdge.id) return e;
          const srcNode = nodes.find((n) => n.id === e.source);
          const tgtNode = nodes.find((n) => n.id === e.target);
          const involvesAnno = isAnnotationNode(srcNode) || isAnnotationNode(tgtNode);
          if (involvesAnno) {
            return decorateFlowEdge({
              id: e.id,
              source: e.source,
              target: e.target,
              sourceHandle: e.sourceHandle,
              targetHandle: e.targetHandle,
              data: { ...(e.data ?? { origin: 'annotation' }), origin: 'annotation' },
            });
          }
          const newSrcCol = parseHandleColumn(e.sourceHandle);
          const newTgtCol = parseHandleColumn(e.targetHandle);
          const sameEndpoints = oldEdge.source === e.source && oldEdge.target === e.target;
          const basePairs = sameEndpoints ? getEdgeColumnPairs(e.data) : [];
          const nextPairs: ColumnPair[] =
            basePairs.length > 0
              ? [{ sourceColumn: newSrcCol, targetColumn: newTgtCol }, ...basePairs.slice(1)]
              : newSrcCol || newTgtCol
                ? [{ sourceColumn: newSrcCol, targetColumn: newTgtCol }]
                : [];
          const nextData = normalizeEdgePairsData(
            { ...(e.data ?? { origin: 'custom' }), origin: 'custom' },
            nextPairs,
          );
          return decorateFlowEdge({
            id: e.id,
            source: e.source,
            target: e.target,
            sourceHandle: e.sourceHandle,
            targetHandle: e.targetHandle,
            data: nextData,
          });
        });
      });
      setSelectedEdgeId(oldEdge.id);
      setDirty(true);
    },
    [nodes, setEdges],
  );

  /** 一键将当前选中连线与同方向同对表的其余自定义连线合并为 1 条复合字段连线 */
  const handleMergeSamePairEdges = () => {
    if (!selectedEdge || selectedEdge.data?.origin !== 'custom') return;
    const sameList = edges.filter(
      (e) =>
        e.source === selectedEdge.source &&
        e.target === selectedEdge.target &&
        e.data?.origin === 'custom',
    );
    if (sameList.length <= 1) return;

    const mergedPairs: ColumnPair[] = [];
    const seen = new Set<string>();
    const notes: string[] = [];
    for (const item of sameList) {
      if (item.data?.note?.trim() && !notes.includes(item.data.note.trim())) {
        notes.push(item.data.note.trim());
      }
      for (const p of getEdgeColumnPairs(item.data)) {
        const key = `${p.sourceColumn}::${p.targetColumn}`;
        if (!seen.has(key)) {
          seen.add(key);
          mergedPairs.push(p);
        }
      }
    }
    const mergedData = normalizeEdgePairsData(
      { ...(selectedEdge.data ?? { origin: 'custom' }), note: notes.join(' / ') },
      mergedPairs,
      { dropEmpty: true },
    );
    const removeIds = new Set(sameList.filter((e) => e.id !== selectedEdge.id).map((e) => e.id));
    setEdges((prev) =>
      prev
        .filter((e) => !removeIds.has(e.id))
        .map((e) =>
          e.id === selectedEdge.id
            ? decorateFlowEdge({
                id: e.id,
                source: e.source,
                target: e.target,
                sourceHandle: e.sourceHandle,
                targetHandle: e.targetHandle,
                data: mergedData,
              })
            : e,
        ),
    );
    setDirty(true);
    toast.success(`已合并 ${sameList.length} 条同类连线为 1 条复合关联（共 ${mergedPairs.length} 组字段）`);
  };

  /** 计算渲染期边列表：自动为同对表多连线分配防重叠错峰索引，并注入线标模式、置顶高亮与点击选中回调 */
  const renderedEdges = useMemo(() => {
    const groups = new Map<string, string[]>();
    for (const e of edges) {
      if (e.hidden) continue;
      const pairKey = [e.source, e.target].sort().join('::');
      const arr = groups.get(pairKey) ?? [];
      arr.push(e.id);
      groups.set(pairKey, arr);
    }
    return edges.map((e) => {
      const pairKey = [e.source, e.target].sort().join('::');
      const arr = groups.get(pairKey) ?? [e.id];
      const pairIndex = Math.max(0, arr.indexOf(e.id));
      const pairCount = arr.length;
      const isSel = e.id === selectedEdgeId;
      return {
        ...e,
        type: 'erRelation',
        selected: isSel,
        zIndex: isSel ? 1000 : undefined,
        data: {
          ...(e.data ?? { origin: 'custom' }),
          labelMode: edgeLabelMode,
          pairIndex,
          pairCount,
          handlersRef: edgeHandlersRef,
        },
      } as ERFlowEdge;
    });
  }, [edges, edgeLabelMode, selectedEdgeId]);

  const selectedEdge = useMemo(
    () => (selectedEdgeId ? edges.find((e) => e.id === selectedEdgeId) ?? null : null),
    [edges, selectedEdgeId],
  );

  const selectedAnnotation = useMemo(
    () =>
      selectedAnnotationId
        ? (nodes.find((n) => n.id === selectedAnnotationId && isAnnotationNode(n)) as ERAnnotationNode | undefined) ??
          null
        : null,
    [nodes, selectedAnnotationId],
  );

  const selectedEdgeNodes = useMemo(() => {
    if (!selectedEdge) return { src: null as ERNode | null, tgt: null as ERNode | null };
    const srcNode = nodes.find((n) => n.id === selectedEdge.source);
    const tgtNode = nodes.find((n) => n.id === selectedEdge.target);
    return {
      src: isTableNode(srcNode) ? srcNode.data.entity : null,
      tgt: isTableNode(tgtNode) ? tgtNode.data.entity : null,
    };
  }, [nodes, selectedEdge]);

  const updateSelectedCustomEdge = (patch: Partial<ERFlowEdgeData>) => {
    if (!selectedEdgeId) return;
    setEdges((prev) =>
      prev.map((e) => {
        if (e.id !== selectedEdgeId || e.data?.origin === 'fk') return e;
        const nextData: ERFlowEdgeData = { ...(e.data ?? { origin: 'custom' }), ...patch };
        return decorateFlowEdge({
          id: e.id,
          source: e.source,
          target: e.target,
          sourceHandle: e.sourceHandle,
          targetHandle: e.targetHandle,
          data: nextData,
        });
      }),
    );
    setDirty(true);
  };

  /** 更新选中自定义连线的字段对应关系并自动重锚 Handle */
  const updateSelectedCustomEdgePairs = (nextPairs: ColumnPair[]) => {
    if (!selectedEdgeId) return;
    const nodeMap = new Map(nodes.map((n) => [n.id, n]));
    setEdges((prev) =>
      prev.map((e) => {
        if (e.id !== selectedEdgeId || e.data?.origin !== 'custom') return e;
        const nextData = normalizeEdgePairsData(e.data, nextPairs);
        const draftEdge: ERFlowEdge = { ...e, data: nextData };
        const { sourceHandle, targetHandle } = resolveEffectiveEdgeHandles(draftEdge, nodeMap);
        return decorateFlowEdge({
          id: e.id,
          source: e.source,
          target: e.target,
          sourceHandle,
          targetHandle,
          data: nextData,
        });
      }),
    );
    setDirty(true);
  };

  /** 打开「+ 新增关系连线」弹窗 */
  const openAddEdgeModal = () => {
    const tblNodes = nodes.filter(isTableNode);
    if (tblNodes.length === 0) return;
    const first = tblNodes[0]!;
    const second = tblNodes[1] ?? first;
    setAddEdgeModal({
      open: true,
      sourceId: first.id,
      targetId: second.id,
      pairs: [
        {
          sourceColumn: first.data.entity.columns[0]?.name ?? '',
          targetColumn:
            second.data.entity.columns.find((c) => c.is_primary_key)?.name ??
            second.data.entity.columns[0]?.name ??
            '',
        },
      ],
      cardinality: 'N:1',
      note: '',
    });
  };

  const handleConfirmAddEdge = () => {
    const { sourceId, targetId, pairs, cardinality, note } = addEdgeModal;
    if (!sourceId || !targetId) {
      toast.warning('请选择源表和目标表');
      return;
    }
    const nodeMap = new Map(nodes.map((n) => [n.id, n]));
    const id = `custom-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    const edgeData = normalizeEdgePairsData(
      { origin: 'custom', cardinality, note: note.trim() },
      pairs,
      { dropEmpty: true },
    );
    const provisional: ERFlowEdge = {
      id,
      source: sourceId,
      target: targetId,
      sourceHandle: 'tbl-r',
      targetHandle: 'tbl-l',
      data: edgeData,
    };
    const { sourceHandle, targetHandle } = resolveEffectiveEdgeHandles(provisional, nodeMap);
    const created = decorateFlowEdge({
      id,
      source: sourceId,
      target: targetId,
      sourceHandle,
      targetHandle,
      data: edgeData,
    });
    setEdges((prev) => addEdge(created, prev));
    setSelectedEdgeId(id);
    setDirty(true);
    setAddEdgeModal((prev) => ({ ...prev, open: false }));
    toast.success('已创建自定义关系连线');
  };

  /** 基于当前选中连线按目标方言生成规范 JOIN SQL 并打开新查询页签 */
  const handleGenerateJoinSQL = (edge: ERFlowEdge) => {
    const srcNode = nodes.find((n) => n.id === edge.source);
    const tgtNode = nodes.find((n) => n.id === edge.target);
    const srcEntity = isTableNode(srcNode) ? srcNode.data.entity : null;
    const tgtEntity = isTableNode(tgtNode) ? tgtNode.data.entity : null;
    if (!srcEntity || !tgtEntity) return;
    const spec = dialectsQuery.data?.find((d) => d.id === tab.driver) ?? null;
    const qInfo = resolveQuoteDialectInfo(tab.driver, null, spec);
    const q = (ident: string) => quoteIdentifierAuto(ident, qInfo);
    const fmtTable = (ent: ERNode) =>
      qInfo.supportsSchema && ent.schema ? `${q(ent.schema)}.${q(ent.table)}` : q(ent.table);

    const pairs = getEdgeColumnPairs(edge.data).filter((p) => p.sourceColumn && p.targetColumn);
    const onClauses =
      pairs.length > 0
        ? pairs.map((p) => `t1.${q(p.sourceColumn)} = t2.${q(p.targetColumn)}`).join('\n   AND ')
        : '/* 请补充关联条件 */ 1 = 1';
    const isMSSQL = tab.driver.toLowerCase() === 'sqlserver';
    const sql = isMSSQL
      ? `SELECT TOP 200 t1.*, t2.*\nFROM ${fmtTable(srcEntity)} AS t1\nINNER JOIN ${fmtTable(tgtEntity)} AS t2\n    ON ${onClauses};`
      : `SELECT t1.*, t2.*\nFROM ${fmtTable(srcEntity)} AS t1\nINNER JOIN ${fmtTable(tgtEntity)} AS t2\n    ON ${onClauses}\nLIMIT 200;`;

    if (currentConn) {
      openNewQueryTab(currentConn, tab.database, srcEntity.schema || tab.schema, sql);
      toast.success('已在新查询页签生成 JOIN SQL');
    } else {
      openTextOutputTab(`JOIN · ${srcEntity.table}_${tgtEntity.table}`, sql, 'sql');
      toast.success('已在 SQL 预览页签生成 JOIN SQL');
    }
  };

  /** 基于当前选中连线复制 ALTER TABLE ADD FOREIGN KEY DDL */
  const handleCopyForeignKeyDDL = async (edge: ERFlowEdge) => {
    const srcNode = nodes.find((n) => n.id === edge.source);
    const tgtNode = nodes.find((n) => n.id === edge.target);
    const srcEntity = isTableNode(srcNode) ? srcNode.data.entity : null;
    const tgtEntity = isTableNode(tgtNode) ? tgtNode.data.entity : null;
    if (!srcEntity || !tgtEntity) return;
    const pairs = getEdgeColumnPairs(edge.data).filter((p) => p.sourceColumn && p.targetColumn);
    if (pairs.length === 0) {
      toast.warning('该连线尚未配置具体的字段对应关系，请先选择源/目标字段');
      return;
    }
    const spec = dialectsQuery.data?.find((d) => d.id === tab.driver) ?? null;
    const qInfo = resolveQuoteDialectInfo(tab.driver, null, spec);
    const q = (ident: string) => quoteIdentifierAuto(ident, qInfo);
    const fmtTable = (ent: ERNode) =>
      qInfo.supportsSchema && ent.schema ? `${q(ent.schema)}.${q(ent.table)}` : q(ent.table);

    const fkName =
      edge.data?.fkName ||
      `fk_${srcEntity.table}_${pairs.map((p) => p.sourceColumn).join('_')}`.slice(0, 60);
    const srcCols = pairs.map((p) => q(p.sourceColumn)).join(', ');
    const tgtCols = pairs.map((p) => q(p.targetColumn)).join(', ');
    const ddl = `ALTER TABLE ${fmtTable(srcEntity)}\n  ADD CONSTRAINT ${q(fkName)}\n  FOREIGN KEY (${srcCols})\n  REFERENCES ${fmtTable(tgtEntity)} (${tgtCols});`;
    const ok = await safeCopyText(ddl);
    if (ok) {
      toast.success('已复制外键 DDL 到剪贴板');
    } else {
      openTextOutputTab(`FK DDL · ${fkName}`, ddl, 'sql');
    }
  };

  /** 打开「从自定义连线一键创建真实物理外键」预览确认窗 */
  const openApplyForeignKeyModal = (edge: ERFlowEdge) => {
    if (edge.data?.origin !== 'custom') return;
    const srcNode = nodes.find((n) => n.id === edge.source);
    const tgtNode = nodes.find((n) => n.id === edge.target);
    const srcEntity = isTableNode(srcNode) ? srcNode.data.entity : null;
    const tgtEntity = isTableNode(tgtNode) ? tgtNode.data.entity : null;
    if (!srcEntity || !tgtEntity) return;
    const pairs = getEdgeColumnPairs(edge.data).filter((p) => p.sourceColumn && p.targetColumn);
    if (pairs.length === 0) {
      toast.warning('请先在下方字段映射中选择源列与目标列，再创建真实外键');
      return;
    }
    const spec = dialectsQuery.data?.find((d) => d.id === tab.driver) ?? null;
    const qInfo = resolveQuoteDialectInfo(tab.driver, null, spec);
    const q = (ident: string) => quoteIdentifierAuto(ident, qInfo);
    const fmtTable = (ent: ERNode) =>
      qInfo.supportsSchema && ent.schema ? `${q(ent.schema)}.${q(ent.table)}` : q(ent.table);

    const fkName =
      edge.data?.fkName ||
      `fk_${srcEntity.table}_${pairs.map((p) => p.sourceColumn).join('_')}`.slice(0, 60);
    setApplyFkModal({
      open: true,
      edgeId: edge.id,
      fkName,
      srcTableExpr: fmtTable(srcEntity),
      tgtTableExpr: fmtTable(tgtEntity),
      srcColsExpr: pairs.map((p) => q(p.sourceColumn)).join(', '),
      tgtColsExpr: pairs.map((p) => q(p.targetColumn)).join(', '),
      onDelete: 'NO ACTION',
      onUpdate: 'NO ACTION',
    });
  };

  const buildApplyForeignKeySQL = () => {
    const spec = dialectsQuery.data?.find((d) => d.id === tab.driver) ?? null;
    const qInfo = resolveQuoteDialectInfo(tab.driver, null, spec);
    const q = (ident: string) => quoteIdentifierAuto(ident, qInfo);
    const fkIdent = q(applyFkModal.fkName.trim() || 'fk_relation');
    let sql = `ALTER TABLE ${applyFkModal.srcTableExpr}\n  ADD CONSTRAINT ${fkIdent}\n  FOREIGN KEY (${applyFkModal.srcColsExpr})\n  REFERENCES ${applyFkModal.tgtTableExpr} (${applyFkModal.tgtColsExpr})`;
    if (applyFkModal.onDelete && applyFkModal.onDelete !== 'NO ACTION') {
      sql += `\n  ON DELETE ${applyFkModal.onDelete}`;
    }
    if (applyFkModal.onUpdate && applyFkModal.onUpdate !== 'NO ACTION') {
      sql += `\n  ON UPDATE ${applyFkModal.onUpdate}`;
    }
    return sql;
  };

  /** 执行物理外键创建并自动将自定义虚线升级为真实蓝色实线外键 */
  const handleConfirmApplyForeignKey = async () => {
    if (!applyFkModal.fkName.trim()) {
      toast.warning('请填写外键约束名');
      return;
    }
    setApplyingFk(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const ddl = buildApplyForeignKeySQL();
      const { error } = await apiClient.POST('/api/v1/schema/ddl/apply', {
        body: {
          session_id: sid,
          statements: [ddl],
        },
      });
      if (error) {
        toast.error('创建物理外键失败', extractApiError(error));
        return;
      }
      // 移除已落地的自定义虚线，再同步数据库最新结构以呈现真实外键蓝线
      setEdges((prev) => prev.filter((e) => e.id !== applyFkModal.edgeId));
      setSelectedEdgeId(null);
      setApplyFkModal((prev) => ({ ...prev, open: false }));
      bumpCatalogRefresh();
      toast.success(`物理外键「${applyFkModal.fkName.trim()}」创建成功`, '正在刷新 ER 关系图');
      await handleSyncFromDB();
    } finally {
      setApplyingFk(false);
    }
  };

  const deleteSelectedCustomEdge = () => {
    if (!selectedEdgeId) return;
    const target = edges.find((e) => e.id === selectedEdgeId);
    if (!target || target.data?.origin === 'fk') return;
    setEdges((prev) => prev.filter((e) => e.id !== selectedEdgeId));
    setSelectedEdgeId(null);
    setDirty(true);
  };

  /** 复制当前选中的标注元件（向右下方轻微错位放置） */
  const duplicateSelectedAnnotation = () => {
    if (!selectedAnnotation) return;
    const { width, height } = getAnnotationBounds(selectedAnnotation);
    const id = `anno-${selectedAnnotation.type}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 5)}`;
    const cloned = {
      ...selectedAnnotation,
      id,
      ...(selectedAnnotation.type === 'groupZone' ? { dragHandle: '.er-group-drag-handle' } : {}),
      position: {
        x: Math.round(selectedAnnotation.position.x + 28),
        y: Math.round(selectedAnnotation.position.y + 28),
      },
      style:
        selectedAnnotation.type === 'groupZone'
          ? { width, height, pointerEvents: 'none' as const }
          : { width, height },
      selected: true,
      data: { ...selectedAnnotation.data },
    } as ERAnnotationNode;
    setNodes((prev) => [
      ...prev.map((n) => (n.selected ? { ...n, selected: false } : n)),
      cloned,
    ]);
    setSelectedAnnotationId(id);
    setDirty(true);
  };

  /** 删除当前选中的标注元件（绝不影响框内的物理表节点） */
  const deleteSelectedAnnotation = () => {
    if (!selectedAnnotationId) return;
    setNodes((prev) => prev.filter((n) => n.id !== selectedAnnotationId));
    setEdges((prev) => prev.filter((e) => e.source !== selectedAnnotationId && e.target !== selectedAnnotationId));
    setSelectedAnnotationId(null);
    setDirty(true);
  };

  /** 自动重新排布所有物理表节点（保留全部业务分组框、文字标注与所有连线） */
  const handleRelayout = () => {
    const tblNodes = nodes.filter(isTableNode);
    if (tblNodes.length === 0) return;
    const positions = computeAutoLayoutPositions(
      tblNodes.map((n) => n.data.entity),
      edges,
      showComments,
    );
    setNodes((prev) =>
      prev.map((n) =>
        isTableNode(n) ? { ...n, position: positions.get(n.id) ?? n.position } : n,
      ),
    );
    setDirty(true);
  };

  /** 序列化当前画布（含业务分组框/文字/便签/图形标注）并发往后端 SQLite 持久化 */
  const persistDiagram = async (id: string | undefined, name: string, description: string) => {
    const tblNodes = nodes.filter(isTableNode);
    const annoNodes = nodes.filter(isAnnotationNode);
    const annotations: SavedERAnnotation[] = annoNodes.map((a) => {
      const { width, height } = getAnnotationBounds(a);
      if (a.type === 'groupZone') {
        return {
          id: a.id,
          type: 'groupZone',
          position: { x: Math.round(a.position.x), y: Math.round(a.position.y) },
          width,
          height,
          data: {
            title: a.data.title,
            description: a.data.description,
            color: a.data.color,
            borderStyle: a.data.borderStyle,
          },
        };
      }
      if (a.type === 'shapeBadge') {
        return {
          id: a.id,
          type: 'shapeBadge',
          position: { x: Math.round(a.position.x), y: Math.round(a.position.y) },
          width,
          height,
          data: {
            shape: a.data.shape,
            text: a.data.text,
            color: a.data.color,
            borderStyle: a.data.borderStyle,
            fontSize: a.data.fontSize,
          },
        };
      }
      return {
        id: a.id,
        type: 'textNote',
        position: { x: Math.round(a.position.x), y: Math.round(a.position.y) },
        width,
        height,
        data: {
          variant: a.data.variant,
          text: a.data.text,
          color: a.data.color,
          fontSize: a.data.fontSize,
          align: a.data.align,
        },
      };
    });

    const payload: SavedERPayload = {
      version: 1,
      nodes: tblNodes.map((n) => ({
        id: n.id,
        position: { x: Math.round(n.position.x), y: Math.round(n.position.y) },
        width: getNodeActualWidth(n, showComments),
        collapsed: Boolean(n.data.collapsed),
        entity: n.data.entity,
      })),
      annotations,
      edges: edges.map((e) => ({
        id: e.id,
        source: e.source,
        target: e.target,
        sourceHandle: e.sourceHandle,
        targetHandle: e.targetHandle,
        data: stripRuntimeEdgeData(e.data, { dropEmptyPairs: true }),
      })),
      options: {
        showComments,
        hideIsolated,
        compactColumns,
        edgeLabelMode,
      },
    };

    const { data, error } = await apiClient.POST('/api/v1/schema/er/saved', {
      body: {
        id: id || undefined,
        name: name.trim(),
        description: description.trim() || undefined,
        conn_id: tab.connId || undefined,
        conn_name: tab.connName || undefined,
        driver: tab.driver || undefined,
        database: tab.database || undefined,
        schema: tab.schema || undefined,
        node_count: tblNodes.length,
        edge_count: edges.length,
        payload_json: JSON.stringify(payload),
      },
    });
    if (error || !data) {
      toast.error('保存 ER 关系图失败', extractApiError(error));
      return false;
    }

    setSavedMeta({ id: data.id, name: data.name, description: data.description || '' });
    setDirty(false);
    updateTab(tab.id, { erDiagramId: data.id, title: `ER · ${data.name}` });
    bumpERRefresh();
    toast.success(`已保存 ER 图「${data.name}」`);
    return true;
  };

  const handleClickSave = async () => {
    if (nodes.length === 0) return;
    if (savedMeta) {
      await persistDiagram(savedMeta.id, savedMeta.name, savedMeta.description);
      return;
    }
    const defaultName = [tab.database, tab.schema].filter(Boolean).join('.') || tab.connName || 'ER 关系图';
    setSaveDialog({ open: true, saveAs: false, name: defaultName, description: '', saving: false });
  };

  const handleClickSaveAs = () => {
    if (nodes.length === 0) return;
    const base = savedMeta?.name
      ? `${savedMeta.name} (副本)`
      : [tab.database, tab.schema].filter(Boolean).join('.') || 'ER 关系图';
    setSaveDialog({
      open: true,
      saveAs: true,
      name: base,
      description: savedMeta?.description ?? '',
      saving: false,
    });
  };

  const handleConfirmSaveDialog = async () => {
    if (!saveDialog.name.trim() || saveDialog.saving) {
      toast.warning('请输入 ER 图保存名称');
      return;
    }
    setSaveDialog((prev) => ({ ...prev, saving: true }));
    try {
      const targetId = saveDialog.saveAs ? undefined : savedMeta?.id;
      const ok = await persistDiagram(targetId, saveDialog.name, saveDialog.description);
      if (ok) {
        setSaveDialog((prev) => ({ ...prev, open: false }));
      }
    } finally {
      setSaveDialog((prev) => ({ ...prev, saving: false }));
    }
  };

  const handleOpenSavedInCurrentTab = async (summary: SavedERDiagramSummary) => {
    if (dirty) {
      const ok = await confirmAction({
        title: '切换已保存的 ER 图',
        message: '当前 ER 图有尚未保存的修改，继续在当前页签打开将覆盖未保存变更，是否继续？',
        confirmText: '继续打开',
        danger: true,
      });
      if (!ok) return;
    }
    setOpenDialog(false);
    setLoading(true);
    try {
      const { data, error } = await apiClient.GET('/api/v1/schema/er/saved/{diagram_id}', {
        params: { path: { diagram_id: summary.id } },
      });
      if (error || !data) {
        toast.error('读取已保存 ER 图失败', extractApiError(error));
        return;
      }
      applySavedRecord(data);
      toast.success(`已打开 ER 图「${data.name}」`);
    } finally {
      setLoading(false);
    }
  };

  const handleDeleteSavedFromDialog = async (summary: SavedERDiagramSummary) => {
    const ok = await confirmAction({
      title: '删除已保存的 ER 图',
      message: `确认删除 ER 图「${summary.name}」？`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/schema/er/saved/{diagram_id}', {
      params: { path: { diagram_id: summary.id } },
    });
    if (error) {
      toast.error('删除 ER 图失败', extractApiError(error));
      return;
    }
    if (savedMeta?.id === summary.id) {
      setSavedMeta(null);
      setDirty(true);
      updateTab(tab.id, { erDiagramId: undefined });
    }
    bumpERRefresh();
    toast.success(`已删除 ER 图「${summary.name}」`);
  };

  /** 跨 Schema 引入表弹窗：加载可用 Schema 与该 Schema 下的表 */
  const openCrossSchemaModal = async () => {
    if (!tab.connId) {
      toast.warning('当前 ER 图未绑定数据库连接');
      return;
    }
    setAddSchemaModal(true);
    setLoadingSchemaTables(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/schemas', {
        params: { path: { session_id: sid } },
      });
      if (error || !data) {
        toast.error('读取模式列表失败', extractApiError(error));
        return;
      }
      const names = data.schemas.map((s) => s.name);
      setAvailableSchemas(names);
      const initial = names.find((n) => n.toLowerCase() !== (tab.schema || '').toLowerCase()) ?? names[0] ?? '';
      setPickedSchema(initial);
      if (initial) {
        await loadTablesForPickedSchema(sid, initial);
      } else {
        setSchemaTables([]);
      }
    } finally {
      setLoadingSchemaTables(false);
    }
  };

  const loadTablesForPickedSchema = async (sessionId: string, schemaName: string) => {
    setLoadingSchemaTables(true);
    try {
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables', {
        params: { path: { session_id: sessionId }, query: { schema: schemaName } },
      });
      if (error || !data) {
        toast.error('读取表清单失败', extractApiError(error));
        setSchemaTables([]);
        return;
      }
      const existingIds = new Set(nodes.map((n) => n.id.toLowerCase()));
      const tbls = data.tables
        .filter((t) => t.kind === 'table')
        .map((t) => t.name)
        .filter((name) => !existingIds.has(`${schemaName}.${name}`.toLowerCase()) && !existingIds.has(name.toLowerCase()));
      setSchemaTables(tbls);
      setSelectedAddTables(new Set());
    } finally {
      setLoadingSchemaTables(false);
    }
  };

  const handleConfirmAddCrossSchemaTables = async () => {
    if (!pickedSchema || selectedAddTables.size === 0 || addingTables) return;
    setAddingTables(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const { data, error } = await apiClient.POST('/api/v1/schema/er', {
        body: {
          session_id: sid,
          schema: pickedSchema,
          tables: Array.from(selectedAddTables),
        },
      });
      if (error || !data) {
        toast.error('引入其他模式表失败', extractApiError(error));
        return;
      }
      const curTableNodes = nodes.filter(isTableNode);
      const existingMap = new Map(curTableNodes.map((n) => [n.id, n.data.entity]));
      let maxRightX = 40;
      for (const n of curTableNodes) {
        maxRightX = Math.max(maxRightX, n.position.x + getNodeActualWidth(n, showComments) + 64);
      }
      let curY = 36;
      const defaultW = showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;
      const appendedNodes: TableFlowNode[] = [];
      for (const entity of data.nodes) {
        if (existingMap.has(entity.id)) continue;
        existingMap.set(entity.id, entity);
        appendedNodes.push({
          id: entity.id,
          type: 'tableEntity',
          position: { x: maxRightX, y: curY },
          style: { width: defaultW },
          deletable: false,
          data: {
            entity,
            highlighted: false,
            showComments,
            showSchemaBadge: true,
            collapsed: false,
            compactColumns,
            linkedCols: [],
            activeEdgeCols: [],
            canQuickOpen: Boolean(currentConn),
            handlersRef: nodeHandlersRef,
          },
        });
        curY += estimateCardHeight(entity, showComments) + 40;
      }

      if (appendedNodes.length === 0) {
        toast.info('所选表均已在画布中');
        setAddSchemaModal(false);
        return;
      }

      const fkNew = buildFKEdgesFromDiagram(data.edges, existingMap);
      const existingEdgeIds = new Set(edges.map((e) => e.id));
      const appendedEdges = fkNew.filter((e) => !existingEdgeIds.has(e.id));

      setNodes((prev) => [
        ...prev.map((n) => (isTableNode(n) ? { ...n, data: { ...n.data, showSchemaBadge: true } } : n)),
        ...appendedNodes,
      ]);
      if (appendedEdges.length > 0) {
        setEdges((prev) => [...prev, ...appendedEdges]);
      }
      setDirty(true);
      setAddSchemaModal(false);
      toast.success(`已从模式「${pickedSchema}」引入 ${appendedNodes.length} 张表`);
    } finally {
      setAddingTables(false);
    }
  };

  const handleExportSVG = () => {
    const svg = buildDiagramSVG(nodes, edges, showComments, edgeLabelMode);
    const base = savedMeta?.name || tab.schema || tab.database || 'er_diagram';
    const filename = `${base.replace(/[^\w\u4e00-\u9fa5.-]+/g, '_')}_er.svg`;
    downloadTextFile(filename, svg, 'image/svg+xml;charset=utf-8');
    toast.success(`已导出矢量 ER 图 (${filename})`);
  };

  const samePairCustomEdgeCount = useMemo(() => {
    if (!selectedEdge || selectedEdge.data?.origin !== 'custom') return 0;
    return edges.filter(
      (e) =>
        e.source === selectedEdge.source &&
        e.target === selectedEdge.target &&
        e.data?.origin === 'custom',
    ).length;
  }, [edges, selectedEdge]);

  const tableNodes = useMemo(() => nodes.filter(isTableNode), [nodes]);
  const annotationCount = useMemo(() => nodes.filter(isAnnotationNode).length, [nodes]);
  const selectedWrappableCount = useMemo(
    () => nodes.filter((n) => n.selected && !n.hidden && n.type !== 'groupZone').length,
    [nodes],
  );
  const fkCount = useMemo(() => edges.filter((e) => e.data?.origin === 'fk').length, [edges]);
  const customCount = useMemo(
    () => edges.filter((e) => e.data?.origin === 'custom' || e.data?.origin === 'annotation').length,
    [edges],
  );

  const filteredSavedList = useMemo(() => {
    const q = openFilter.trim().toLowerCase();
    const list = savedListQuery.data ?? [];
    if (!q) return list;
    return list.filter(
      (item) =>
        item.name.toLowerCase().includes(q) ||
        (item.description ?? '').toLowerCase().includes(q) ||
        (item.conn_name ?? '').toLowerCase().includes(q) ||
        (item.database ?? '').toLowerCase().includes(q) ||
        (item.schema ?? '').toLowerCase().includes(q),
    );
  }, [savedListQuery.data, openFilter]);

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      {/* 顶部工具栏 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0">
        <div className="flex items-center gap-2 min-w-0">
          <DialectBadge driver={tab.driver} size="xs" />
          <span className="font-semibold truncate max-w-[200px]" title={savedMeta?.name || 'ER 关系图'}>
            {savedMeta ? savedMeta.name : 'ER 关系图'}
          </span>
          {dirty && (
            <span
              className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-amber-500/15 text-amber-400 text-[10px] font-medium shrink-0"
              title="当前有未保存的拖拽布局或连线修改"
            >
              <span className="w-1.5 h-1.5 rounded-full bg-amber-400" />
              未保存
            </span>
          )}
          <span className="text-[var(--text-secondary)] truncate hidden md:inline">
            {tab.database}
            {tab.schema ? ` · ${tab.schema}` : ''}
          </span>
          {nodes.length > 0 && (
            <span className="px-2 py-0.5 rounded bg-[var(--bg-elevated)] text-[11px] text-[var(--text-secondary)] shrink-0">
              {tableNodes.length} 表 · {fkCount} 外键{customCount > 0 ? ` · ${customCount} 连线` : ''}
              {annotationCount > 0 ? ` · ${annotationCount} 标注` : ''}
            </span>
          )}
        </div>

        <div className="flex items-center gap-1.5 flex-wrap">
          <div className="relative w-44">
            <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
            <input
              type="text"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="搜表名 / 字段 / 备注..."
              className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>

          <button
            type="button"
            onClick={() => {
              setShowComments((v) => !v);
              setDirty(true);
            }}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded border text-[11px] cursor-pointer ${
              showComments
                ? 'border-[var(--accent-primary)]/60 bg-[var(--accent-primary)]/15 text-[var(--text-primary)]'
                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="显示 / 隐藏表备注与字段备注（拖表卡片右下角可拉宽完整查看长备注）"
          >
            <MessageSquareText className="w-3.5 h-3.5" />
            备注
          </button>

          <button
            type="button"
            onClick={() => {
              setCompactColumns((v) => !v);
              setDirty(true);
            }}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded border text-[11px] cursor-pointer ${
              compactColumns
                ? 'border-amber-500/60 bg-amber-500/15 text-amber-300'
                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="仅显示主键 (PK)、外键 (FK) 与已连线字段，适合字段很多的大表总览"
          >
            <Filter className="w-3.5 h-3.5" />
            仅关键列
          </button>

          <button
            type="button"
            onClick={() => {
              const order: EdgeLabelMode[] = ['compact', 'full', 'hidden'];
              const next = order[(order.indexOf(edgeLabelMode) + 1) % order.length]!;
              setEdgeLabelMode(next);
              setDirty(true);
            }}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded border text-[11px] cursor-pointer ${
              edgeLabelMode === 'full'
                ? 'border-purple-500/60 bg-purple-500/15 text-purple-300'
                : edgeLabelMode === 'hidden'
                  ? 'border-[var(--border-subtle)] text-[var(--text-muted)] hover:bg-[var(--bg-hover)]'
                  : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="点击切换连线文字显示：简洁（默认防遮挡，悬停显示完整映射）/ 完整 / 隐藏"
          >
            <Tag className="w-3.5 h-3.5" />
            线标:{edgeLabelMode === 'compact' ? '简洁' : edgeLabelMode === 'full' ? '完整' : '隐藏'}
          </button>

          <button
            type="button"
            disabled={tableNodes.length === 0}
            onClick={openAddEdgeModal}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-purple-500/45 bg-purple-500/12 hover:bg-purple-500/20 text-purple-300 disabled:opacity-45 cursor-pointer"
            title="弹窗精准指定源表/目标表与一组或多组字段对应关系创建连线"
          >
            <GitBranchPlus className="w-3.5 h-3.5" />
            新增连线
          </button>

          <label className="inline-flex items-center gap-1 px-1.5 py-1 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
            <input
              type="checkbox"
              checked={hideIsolated}
              onChange={(e) => {
                setHideIsolated(e.target.checked);
                setDirty(true);
              }}
            />
            仅关联表
          </label>

          {currentConn && (
            <button
              type="button"
              onClick={() => openTableDesignerTab(currentConn, tab.database, tab.schema, '', 'create')}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="在当前库/模式下打开可视化新建表（保存后点击「同步结构」即可出现在 ER 图中）"
            >
              <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              新建表
            </button>
          )}

          {supportsSchema && tab.connId && (
            <button
              type="button"
              onClick={() => void openCrossSchemaModal()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="引入同数据库其他模式的表到当前画布，绘制跨 Schema 关联"
            >
              <Layers className="w-3.5 h-3.5 text-amber-400" />
              添加模式表
            </button>
          )}

          <button
            type="button"
            onClick={handleRelayout}
            disabled={nodes.length === 0}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
            title="自动分层网格排布（保留所有自定义连线）"
          >
            <LayoutGrid className="w-3.5 h-3.5" />
            排布
          </button>

          {tab.connId && (
            <button
              type="button"
              disabled={loading || syncing}
              onClick={() => void handleSyncFromDB()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
              title="从数据库拉取最新表/列/备注/外键，并完整保留已拖好坐标与自定义连线"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${syncing ? 'animate-spin' : ''}`} />
              同步结构
            </button>
          )}

          <div className="h-4 w-px bg-[var(--border-subtle)] mx-0.5" />

          <button
            type="button"
            onClick={() => setOpenDialog(true)}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            title="打开已保存的命名 ER 关系图"
          >
            <FolderOpen className="w-3.5 h-3.5 text-sky-400" />
            打开
          </button>

          <button
            type="button"
            disabled={nodes.length === 0}
            onClick={() => void handleClickSave()}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-45 cursor-pointer"
            title={savedMeta ? `覆盖保存到「${savedMeta.name}」` : '输入名称保存当前布局与连线'}
          >
            <Save className="w-3.5 h-3.5" />
            保存
          </button>

          {savedMeta && (
            <button
              type="button"
              disabled={nodes.length === 0}
              onClick={handleClickSaveAs}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
              title="另存为一份新的命名 ER 关系图"
            >
              <SaveAll className="w-3.5 h-3.5" />
              另存为
            </button>
          )}

          <button
            type="button"
            disabled={nodes.length === 0}
            onClick={handleExportSVG}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
            title="导出 100% 离线高清矢量 SVG（含备注与连线）"
          >
            <Download className="w-3.5 h-3.5" />
            SVG
          </button>
        </div>
      </div>

      {/* 画布主体（支持方式 A 直接拖放 + 方式 B 准星点击/拉框绘制） */}
      <div
        ref={canvasWrapRef}
        className={`flex-1 min-h-0 relative ${
          isDraggingPaletteOver ? 'ring-2 ring-inset ring-[var(--accent-primary)]/70' : ''
        }`}
        onDragOver={(e) => {
          if (e.dataTransfer.types.includes(ER_ANNOTATION_DRAG_MIME)) {
            e.preventDefault();
            e.dataTransfer.dropEffect = 'copy';
            if (!isDraggingPaletteOver) setIsDraggingPaletteOver(true);
          }
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as globalThis.Node | null)) {
            setIsDraggingPaletteOver(false);
          }
        }}
        onDrop={(e) => {
          setIsDraggingPaletteOver(false);
          const preset = e.dataTransfer.getData(ER_ANNOTATION_DRAG_MIME) as PalettePresetKind | '';
          if (!preset) return;
          e.preventDefault();
          const rf = rfInstanceRef.current;
          const pos = rf
            ? rf.screenToFlowPosition({ x: e.clientX, y: e.clientY })
            : { x: 240, y: 180 };
          createAnnotationAt(preset, pos);
          setActiveDrawPreset(null);
        }}
      >
        {loading ? (
          <div className="h-full flex items-center justify-center gap-2 text-xs text-[var(--text-secondary)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            {tab.erDiagramId ? '正在加载已保存的 ER 关系图...' : '正在批量自省表结构与外键关系...'}
          </div>
        ) : nodes.length === 0 ? (
          <div className="h-full flex flex-col items-center justify-center gap-2.5 text-xs text-[var(--text-muted)]">
            <div>当前模式下暂无物理表可供展示</div>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => createAnnotationAt('group', { x: 340, y: 240 })}
                className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                <SquareDashed className="w-3.5 h-3.5" />
                新建空白设计画布
              </button>
              <button
                type="button"
                onClick={() => setOpenDialog(true)}
                className="inline-flex items-center gap-1 px-3 py-1.5 rounded border border-[var(--border-strong)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
              >
                <FolderOpen className="w-3.5 h-3.5" />
                打开已保存的 ER 图
              </button>
            </div>
          </div>
        ) : (
          <ReactFlow
            className={theme === 'dark' ? 'dark' : ''}
            nodes={nodes}
            edges={renderedEdges}
            onInit={(inst) => {
              rfInstanceRef.current = inst;
            }}
            onNodesChange={(changes) => {
              onNodesChange(changes);
              const removed = changes.getByType('remove');
              if (removed.length > 0) {
                setDirty(true);
                if (selectedAnnotationId && removed.some((c) => c.id === selectedAnnotationId)) {
                  setSelectedAnnotationId(null);
                }
              }
            }}
            onEdgesChange={(changes) => {
              onEdgesChange(changes);
              if (changes.getByType('remove').length > 0) {
                setDirty(true);
                setSelectedEdgeId(null);
              }
            }}
            onNodeDragStart={handleNodeDragStart}
            onNodeDrag={handleNodeDrag}
            onNodeDragStop={handleNodeDragStop}
            onConnect={handleConnect}
            onReconnect={handleReconnect}
            onNodeClick={(_ev, node) => {
              setSelectedEdgeId(null);
              if (isAnnotationNode(node)) {
                setSelectedAnnotationId(node.id);
              } else {
                setSelectedAnnotationId(null);
              }
            }}
            onEdgeClick={(_ev, edge) => {
              setSelectedAnnotationId(null);
              setSelectedEdgeId(edge.id);
            }}
            onPaneClick={() => {
              setSelectedEdgeId(null);
              setSelectedAnnotationId(null);
            }}
            elevateNodesOnSelect={false}
            elevateEdgesOnSelect
            connectionMode={ConnectionMode.Loose}
            deleteKeyCode={['Backspace', 'Delete']}
            nodeTypes={nodeTypes}
            edgeTypes={edgeTypes}
            fitView
            minZoom={0.15}
            maxZoom={2}
            proOptions={{ hideAttribution: true }}
          >
            <Background gap={18} size={1} />
            <Controls />
            <ERMiniMap
              theme={theme}
              minZoom={0.15}
              maxZoom={2}
              nodeColor={getMiniMapNodeColor}
            />
          </ReactFlow>
        )}

        {/* 方式 B「点画」模式绘制覆盖层：十字准星定点放置，或按住鼠标直接拉出精确尺寸预览框 */}
        {!loading && nodes.length > 0 && activeDrawPreset && (
          <div
            className="absolute inset-0 z-[15] cursor-crosshair select-none"
            onMouseDown={(e) => {
              if (e.button !== 0) return;
              const wrap = canvasWrapRef.current;
              if (!wrap) return;
              const rect = wrap.getBoundingClientRect();
              const x = e.clientX - rect.left;
              const y = e.clientY - rect.top;
              setDrawDraftRect({
                startClientX: e.clientX,
                startClientY: e.clientY,
                x0: x,
                y0: y,
                x1: x,
                y1: y,
              });
            }}
            onMouseMove={(e) => {
              if (!drawDraftRect) return;
              const wrap = canvasWrapRef.current;
              if (!wrap) return;
              const rect = wrap.getBoundingClientRect();
              setDrawDraftRect((prev) =>
                prev ? { ...prev, x1: e.clientX - rect.left, y1: e.clientY - rect.top } : null,
              );
            }}
            onMouseUp={(e) => {
              if (!drawDraftRect) return;
              const rf = rfInstanceRef.current;
              const dist = Math.hypot(
                e.clientX - drawDraftRect.startClientX,
                e.clientY - drawDraftRect.startClientY,
              );
              if (rf) {
                if (dist < 14) {
                  const pt = rf.screenToFlowPosition({ x: e.clientX, y: e.clientY });
                  createAnnotationAt(activeDrawPreset, pt);
                } else {
                  const p1 = rf.screenToFlowPosition({
                    x: drawDraftRect.startClientX,
                    y: drawDraftRect.startClientY,
                  });
                  const p2 = rf.screenToFlowPosition({ x: e.clientX, y: e.clientY });
                  createAnnotationAt(
                    activeDrawPreset,
                    { x: Math.min(p1.x, p2.x), y: Math.min(p1.y, p2.y) },
                    {
                      width: Math.abs(p2.x - p1.x),
                      height: Math.abs(p2.y - p1.y),
                      anchor: 'top-left',
                    },
                  );
                }
              }
              setDrawDraftRect(null);
              setActiveDrawPreset(null);
            }}
            onContextMenu={(e) => {
              e.preventDefault();
              setDrawDraftRect(null);
              setActiveDrawPreset(null);
            }}
          >
            {/* 顶部中央绘制模式轻提示 */}
            <div className="pointer-events-none absolute top-2.5 left-1/2 -translate-x-1/2 px-3 py-1 rounded-full bg-[var(--accent-primary)] text-white text-[11px] font-medium shadow-lg">
              点画模式：在画布点击放置「{PRESET_LABELS[activeDrawPreset]}」，或按住拉出精确范围（Esc / 右键取消）
            </div>

            {/* 实时半透明虚线拉框预览 */}
            {drawDraftRect &&
              Math.hypot(drawDraftRect.x1 - drawDraftRect.x0, drawDraftRect.y1 - drawDraftRect.y0) >= 6 && (
                <div
                  className="pointer-events-none absolute rounded-xl border-2 border-dashed border-[var(--accent-primary)] bg-[var(--accent-primary)]/12"
                  style={{
                    left: Math.min(drawDraftRect.x0, drawDraftRect.x1),
                    top: Math.min(drawDraftRect.y0, drawDraftRect.y1),
                    width: Math.abs(drawDraftRect.x1 - drawDraftRect.x0),
                    height: Math.abs(drawDraftRect.y1 - drawDraftRect.y0),
                  }}
                />
              )}
          </div>
        )}

        {/* 左上角悬浮可折叠竖排迷你元件条（支持方式 A 拖放[默认] / 方式 B 点画自由切换） */}
        {!loading && nodes.length > 0 && (
          <div className="absolute top-2.5 left-2.5 z-20 select-none">
            {paletteExpanded ? (
              <div className="w-[80px] rounded-xl border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-lg backdrop-blur-[3px] p-1.5 flex flex-col gap-1">
                <div className="flex items-center justify-between px-1 pb-1 border-b border-[var(--border-subtle)]">
                  <span className="text-[10px] font-semibold text-[var(--text-secondary)]">元件</span>
                  <button
                    type="button"
                    onClick={() => {
                      setPaletteExpanded(false);
                      setActiveDrawPreset(null);
                    }}
                    className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                    title="收起元件条"
                  >
                    <ChevronLeft className="w-3 h-3" />
                  </button>
                </div>
                {(
                  [
                    {
                      preset: 'group',
                      label: '分组框',
                      icon: SquareDashed,
                      colorCls: 'text-sky-400',
                      tipDrag: '按住拖入画布放置业务域分组框（框内表可直接拖动，拖标题栏联动整组）',
                      tipDraw: '点击激活后，在画布点选或按住拉框绘制业务域分组框',
                    },
                    {
                      preset: 'text',
                      label: '文字',
                      icon: Type,
                      colorCls: 'text-[var(--text-primary)]',
                      tipDrag: '按住拖入画布放置无边框标题 / 说明文字',
                      tipDraw: '点击激活后，在画布指定位置点击或拉框放置文字说明',
                    },
                    {
                      preset: 'note',
                      label: '便签',
                      icon: StickyNote,
                      colorCls: 'text-amber-400',
                      tipDrag: '按住拖入画布放置批注便签（悬停圆点可拉线指向表）',
                      tipDraw: '点击激活后，在画布指定位置点击或拉框放置批注便签',
                    },
                    {
                      preset: 'shape',
                      label: '图形',
                      icon: Shapes,
                      colorCls: 'text-cyan-400',
                      tipDrag: '按住拖入画布放置标注图形（支持圆角/胶囊/菱形与连线）',
                      tipDraw: '点击激活后，在画布指定位置点击或拉框放置标注图形',
                    },
                  ] as const
                ).map((item) => {
                  const Icon = item.icon;
                  const isActiveDraw = activeDrawPreset === item.preset;
                  return (
                    <button
                      key={item.preset}
                      type="button"
                      draggable
                      onDragStart={(e) => {
                        setActiveDrawPreset(null);
                        e.dataTransfer.setData(ER_ANNOTATION_DRAG_MIME, item.preset);
                        e.dataTransfer.effectAllowed = 'copy';
                      }}
                      onDragEnd={() => setIsDraggingPaletteOver(false)}
                      onClick={() => handlePaletteButtonClick(item.preset)}
                      title={placementMode === 'drag' ? item.tipDrag : item.tipDraw}
                      className={`flex flex-col items-center gap-0.5 py-1.5 px-1 rounded-lg transition-all text-[10.5px] ${
                        isActiveDraw
                          ? 'bg-[var(--accent-primary)]/20 text-[var(--accent-primary)] ring-1 ring-[var(--accent-primary)] font-medium cursor-crosshair'
                          : placementMode === 'drag'
                            ? 'hover:bg-[var(--bg-hover)] active:scale-95 text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-grab active:cursor-grabbing'
                            : 'hover:bg-[var(--bg-hover)] active:scale-95 text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer'
                      }`}
                    >
                      <Icon className={`w-4 h-4 ${isActiveDraw ? 'text-[var(--accent-primary)]' : item.colorCls}`} />
                      <span>{item.label}</span>
                    </button>
                  );
                })}

                {/* 方式 A（拖放，默认） / 方式 B（点画）切换开关 */}
                <div className="pt-1 border-t border-[var(--border-subtle)]">
                  <div
                    className="grid grid-cols-2 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 p-0.5 text-[9.5px]"
                    title="切换元件放置方式：拖放（按住拖进画布落点）/ 点画（点击后在画布点选或拉框绘制）"
                  >
                    <button
                      type="button"
                      onClick={() => switchPlacementMode('drag')}
                      className={`py-0.5 rounded cursor-pointer transition-colors ${
                        placementMode === 'drag'
                          ? 'bg-[var(--accent-primary)] text-white font-medium'
                          : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                      }`}
                    >
                      拖放
                    </button>
                    <button
                      type="button"
                      onClick={() => switchPlacementMode('draw')}
                      className={`py-0.5 rounded cursor-pointer transition-colors ${
                        placementMode === 'draw'
                          ? 'bg-[var(--accent-primary)] text-white font-medium'
                          : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                      }`}
                    >
                      点画
                    </button>
                  </div>
                </div>
              </div>
            ) : (
              <button
                type="button"
                onClick={() => setPaletteExpanded(true)}
                className="inline-flex items-center gap-1 px-2 py-1.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 hover:bg-[var(--bg-hover)] shadow-md text-[11px] font-medium text-[var(--text-primary)] cursor-pointer"
                title="展开标注元件条（业务分组框 / 文字 / 便签 / 图形）"
              >
                <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                元件
              </button>
            )}
          </div>
        )}

        {/* 右上角轻量图例指引胶囊 */}
        {!loading && nodes.length > 0 && !selectedEdge && !selectedAnnotation && (
          <div className="pointer-events-none absolute top-2.5 right-3 z-10 flex items-center gap-3 px-2.5 py-1 rounded-md bg-[var(--bg-surface)]/90 border border-[var(--border-subtle)] text-[10.5px] text-[var(--text-secondary)] shadow-sm backdrop-blur-[2px]">
            <span className="inline-flex items-center gap-1.5">
              <span className="w-4 h-0.5 bg-[#60a5fa] inline-block" /> 外键
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="w-4 border-t-2 border-dashed border-[#a855f7] inline-block" /> 逻辑连线
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="w-4 border-t-2 border-dotted border-[#22d3ee] inline-block" /> 批注连线
            </span>
            <span className="hidden xl:inline text-[var(--text-muted)]">· Shift 框选多表可一键建组</span>
          </div>
        )}

        {/* Shift 框选多对象底部快捷胶囊：一键用业务分组框框起来 */}
        {!selectedEdge && !selectedAnnotation && selectedWrappableCount >= 2 && (
          <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-20 flex items-center gap-2.5 px-3 py-1.5 rounded-lg border border-[var(--accent-primary)]/60 bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[2px]">
            <span className="text-[var(--text-secondary)]">
              已框选 <strong className="text-[var(--text-primary)]">{selectedWrappableCount}</strong> 个对象
            </span>
            <button
              type="button"
              onClick={handleWrapSelectionInGroup}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
            >
              <BoxSelect className="w-3.5 h-3.5" />
              合并到业务分组框
            </button>
          </div>
        )}

        {/* 底部选中标注元件浮动属性编辑条（配色 / 实虚线 / 字号 / 对齐 / 形态 / 复制 / 删除） */}
        {selectedAnnotation && !selectedEdge && (
          <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-20 max-w-[94%] flex flex-wrap items-center gap-2 px-3 py-2 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[2px]">
            <span className="px-1.5 py-0.5 rounded bg-sky-500/20 text-sky-300 text-[10.5px] font-medium shrink-0">
              {selectedAnnotation.type === 'groupZone'
                ? '业务分组框'
                : selectedAnnotation.type === 'shapeBadge'
                  ? '标注图形'
                  : selectedAnnotation.data.variant === 'note'
                    ? '批注便签'
                    : '文字说明'}
            </span>

            {/* 8 色主题色板 */}
            <div className="inline-flex items-center gap-1" title="切换配色主题">
              {PALETTE_KEYS.map((ck) => {
                const spec = ANNOTATION_PALETTES[ck];
                const active = selectedAnnotation.data.color === ck;
                return (
                  <button
                    key={ck}
                    type="button"
                    onClick={() => annotationHandlersRef.current.onUpdateData(selectedAnnotation.id, { color: ck })}
                    className={`w-4 h-4 rounded-full border cursor-pointer transition-transform ${
                      active ? 'ring-2 ring-white/80 scale-110' : 'opacity-80 hover:opacity-100'
                    }`}
                    style={{
                      backgroundColor: ck === 'none' ? 'transparent' : spec.swatch,
                      borderColor: ck === 'none' ? '#94a3b8' : spec.swatch,
                      backgroundImage:
                        ck === 'none'
                          ? 'linear-gradient(135deg, transparent 44%, #f43f5e 44%, #f43f5e 56%, transparent 56%)'
                          : undefined,
                    }}
                    title={spec.label}
                  />
                );
              })}
            </div>

            {/* 分组框 & 图形：实线 / 虚线边框切换 */}
            {(selectedAnnotation.type === 'groupZone' || selectedAnnotation.type === 'shapeBadge') && (
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                {(
                  [
                    { id: 'solid', label: '实线' },
                    { id: 'dashed', label: '虚线' },
                  ] as const
                ).map((b) => (
                  <button
                    key={b.id}
                    type="button"
                    onClick={() =>
                      annotationHandlersRef.current.onUpdateData(selectedAnnotation.id, {
                        borderStyle: b.id as AnnotationBorderStyle,
                      })
                    }
                    className={`px-1.5 py-0.5 text-[11px] cursor-pointer ${
                      selectedAnnotation.data.borderStyle === b.id
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {b.label}
                  </button>
                ))}
              </div>
            )}

            {/* 文字/便签：纯文字 ↔ 便签卡片模式切换 */}
            {selectedAnnotation.type === 'textNote' && (
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                {(
                  [
                    { id: 'text', label: '纯文字' },
                    { id: 'note', label: '便签' },
                  ] as const
                ).map((v) => (
                  <button
                    key={v.id}
                    type="button"
                    onClick={() =>
                      annotationHandlersRef.current.onUpdateData(selectedAnnotation.id, {
                        variant: v.id,
                        ...(v.id === 'note' && selectedAnnotation.data.color === 'none' ? { color: 'amber' } : {}),
                      })
                    }
                    className={`px-1.5 py-0.5 text-[11px] cursor-pointer ${
                      selectedAnnotation.data.variant === v.id
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {v.label}
                  </button>
                ))}
              </div>
            )}

            {/* 标注图形：圆角 / 胶囊 / 菱形切换 */}
            {selectedAnnotation.type === 'shapeBadge' && (
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                {(
                  [
                    { id: 'rounded', label: '圆角' },
                    { id: 'pill', label: '胶囊' },
                    { id: 'diamond', label: '菱形' },
                  ] as const
                ).map((sh) => (
                  <button
                    key={sh.id}
                    type="button"
                    onClick={() =>
                      annotationHandlersRef.current.onUpdateData(selectedAnnotation.id, {
                        shape: sh.id as AnnotationShapeKind,
                      })
                    }
                    className={`px-1.5 py-0.5 text-[11px] cursor-pointer ${
                      selectedAnnotation.data.shape === sh.id
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {sh.label}
                  </button>
                ))}
              </div>
            )}

            {/* 文字/便签 & 图形：字号切换 */}
            {(selectedAnnotation.type === 'textNote' || selectedAnnotation.type === 'shapeBadge') && (
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                {(['sm', 'md', 'lg', 'xl'] as AnnotationFontSize[]).map((sz) => (
                  <button
                    key={sz}
                    type="button"
                    onClick={() =>
                      annotationHandlersRef.current.onUpdateData(selectedAnnotation.id, { fontSize: sz })
                    }
                    className={`px-1.5 py-0.5 text-[10.5px] uppercase cursor-pointer ${
                      selectedAnnotation.data.fontSize === sz
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-semibold'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                    title={`字号 ${sz.toUpperCase()}`}
                  >
                    {sz}
                  </button>
                ))}
              </div>
            )}

            {/* 文字/便签：对齐方式 */}
            {selectedAnnotation.type === 'textNote' && (
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                {(
                  [
                    { id: 'left', icon: AlignLeft },
                    { id: 'center', icon: AlignCenter },
                    { id: 'right', icon: AlignRight },
                  ] as const
                ).map((al) => {
                  const Icon = al.icon;
                  return (
                    <button
                      key={al.id}
                      type="button"
                      onClick={() =>
                        annotationHandlersRef.current.onUpdateData(selectedAnnotation.id, {
                          align: al.id as AnnotationAlign,
                        })
                      }
                      className={`p-1 cursor-pointer ${
                        selectedAnnotation.data.align === al.id
                          ? 'bg-[var(--bg-active)] text-[var(--text-primary)]'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                      title={`对齐：${al.id}`}
                    >
                      <Icon className="w-3 h-3" />
                    </button>
                  );
                })}
              </div>
            )}

            <div className="h-3.5 w-px bg-[var(--border-subtle)]" />

            <button
              type="button"
              onClick={duplicateSelectedAnnotation}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
              title="复制一份相同样式的元件"
            >
              <CopyPlus className="w-3 h-3" />
              复制
            </button>

            <button
              type="button"
              onClick={deleteSelectedAnnotation}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/15 hover:bg-red-500/25 text-red-300 cursor-pointer"
              title="仅删除此标注/分组框（绝不影响里面的数据表）"
            >
              <Trash2 className="w-3 h-3" />
              删除
            </button>

            <button
              type="button"
              onClick={() => setSelectedAnnotationId(null)}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] cursor-pointer"
              title="关闭"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}

        {/* 底部选中连线浮动属性编辑条（右上角固定关闭按钮不折行，支持线型/中轴微调/同类合并/多字段映射） */}
        {selectedEdge && (
          <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-30 max-w-[94%] flex flex-col gap-2 pl-3 pr-9 py-2 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[3px]">
            <button
              type="button"
              onClick={() => setSelectedEdgeId(null)}
              className="absolute top-1.5 right-1.5 p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
              title="关闭属性条"
            >
              <X className="w-3.5 h-3.5" />
            </button>

            <div className="flex flex-wrap items-center gap-2">
              {selectedEdge.data?.origin === 'annotation' ? (
                <>
                  <span className="px-1.5 py-0.5 rounded bg-cyan-500/20 text-cyan-300 text-[10.5px] font-medium shrink-0">
                    批注连线
                  </span>
                  <input
                    type="text"
                    value={selectedEdge.data.note ?? ''}
                    onChange={(e) => updateSelectedCustomEdge({ note: e.target.value })}
                    placeholder="输入连线标签 / 流向说明（如：异步写入、调用）..."
                    className="w-56 px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-cyan-400"
                  />
                </>
              ) : selectedEdge.data?.origin === 'custom' ? (
                <>
                  <span className="px-1.5 py-0.5 rounded bg-purple-500/20 text-purple-300 text-[10.5px] font-medium shrink-0">
                    自定义连线
                  </span>
                  <span className="text-[11px] font-mono-code text-[var(--text-primary)] font-medium">
                    {selectedEdge.source} → {selectedEdge.target}
                  </span>
                  <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                    {CARDINALITIES.map((card) => (
                      <button
                        key={card}
                        type="button"
                        onClick={() => updateSelectedCustomEdge({ cardinality: card })}
                        className={`px-1.5 py-0.5 text-[11px] cursor-pointer ${
                          selectedEdge.data?.cardinality === card
                            ? 'bg-purple-500/30 text-purple-200 font-semibold'
                            : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        {card}
                      </button>
                    ))}
                  </div>
                  <input
                    type="text"
                    value={selectedEdge.data.note ?? ''}
                    onChange={(e) => updateSelectedCustomEdge({ note: e.target.value })}
                    placeholder="简短备注（可选）..."
                    className="w-36 px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-purple-400"
                  />
                </>
              ) : (
                <>
                  <span className="px-1.5 py-0.5 rounded bg-sky-500/20 text-sky-300 text-[10.5px] font-medium shrink-0">
                    物理外键
                  </span>
                  <span className="text-[11px] font-mono-code text-[var(--text-primary)]">
                    {selectedEdge.source}.{selectedEdge.data?.sourceColumn} → {selectedEdge.target}.
                    {selectedEdge.data?.targetColumn}
                  </span>
                  {selectedEdge.data?.fkName && (
                    <span className="text-[11px] text-[var(--text-muted)]">约束: {selectedEdge.data.fkName}</span>
                  )}
                  {selectedEdge.data?.onDelete && (
                    <span className="text-[10.5px] px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)]">
                      ON DELETE {selectedEdge.data.onDelete}
                    </span>
                  )}
                </>
              )}

              {/* 线型切换（折线 / 曲线）与折点中轴偏移微调（全类型连线可用） */}
              {selectedEdge.data?.origin !== 'fk' && (
                <>
                  <div className="h-3.5 w-px bg-[var(--border-subtle)]" />
                  <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden" title="切换连线路径风格">
                    {(
                      [
                        { id: 'smoothstep', label: '折线' },
                        { id: 'bezier', label: '曲线' },
                      ] as const
                    ).map((pt) => {
                      const curType: EdgePathType =
                        selectedEdge.data?.pathType ??
                        (selectedEdge.data?.origin === 'annotation' ? 'bezier' : 'smoothstep');
                      return (
                        <button
                          key={pt.id}
                          type="button"
                          onClick={() => updateSelectedCustomEdge({ pathType: pt.id })}
                          className={`inline-flex items-center gap-0.5 px-1.5 py-0.5 text-[10.5px] cursor-pointer ${
                            curType === pt.id
                              ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          {pt.id === 'bezier' && <Spline className="w-3 h-3" />}
                          {pt.label}
                        </button>
                      );
                    })}
                  </div>
                  <div className="inline-flex items-center rounded border border-[var(--border-subtle)] overflow-hidden" title="微调连线折点/弯曲位置以避开遮挡">
                    <button
                      type="button"
                      onClick={() =>
                        updateSelectedCustomEdge({
                          bendOffset: Math.max(-0.35, Number(((selectedEdge.data?.bendOffset ?? 0) - 0.1).toFixed(2))),
                        })
                      }
                      className="px-1 py-0.5 hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                      title="折点左移"
                    >
                      <ArrowLeft className="w-3 h-3" />
                    </button>
                    <button
                      type="button"
                      onClick={() => updateSelectedCustomEdge({ bendOffset: 0 })}
                      className="px-1.5 py-0.5 text-[10px] hover:bg-[var(--bg-hover)] text-[var(--text-muted)] border-x border-[var(--border-subtle)] cursor-pointer"
                      title="重置连线偏移"
                    >
                      居中
                    </button>
                    <button
                      type="button"
                      onClick={() =>
                        updateSelectedCustomEdge({
                          bendOffset: Math.min(0.35, Number(((selectedEdge.data?.bendOffset ?? 0) + 0.1).toFixed(2))),
                        })
                      }
                      className="px-1 py-0.5 hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                      title="折点右移"
                    >
                      <ArrowRight className="w-3 h-3" />
                    </button>
                  </div>
                </>
              )}

              {selectedEdge.data?.origin !== 'annotation' && (
                <>
                  <div className="h-3.5 w-px bg-[var(--border-subtle)]" />

                  <button
                    type="button"
                    onClick={() => handleGenerateJoinSQL(selectedEdge)}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-sky-500/40 bg-sky-500/12 hover:bg-sky-500/22 text-sky-300 cursor-pointer"
                    title="基于此关联生成规范 JOIN 查询并打开新查询页签"
                  >
                    <FileCode2 className="w-3 h-3" />
                    生成 JOIN
                  </button>

                  <button
                    type="button"
                    onClick={() => void handleCopyForeignKeyDDL(selectedEdge)}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                    title="复制 ALTER TABLE ... ADD FOREIGN KEY 语句"
                  >
                    <Copy className="w-3 h-3" />
                    复制外键 DDL
                  </button>

                  {selectedEdge.data?.origin === 'custom' && tab.connId && (
                    <button
                      type="button"
                      onClick={() => openApplyForeignKeyModal(selectedEdge)}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-emerald-500/45 bg-emerald-500/15 hover:bg-emerald-500/25 text-emerald-300 font-medium cursor-pointer"
                      title="预览并直接在数据库中创建该物理外键，成功后自动升级为实线外键"
                    >
                      <Link2 className="w-3 h-3" />
                      创建真实外键
                    </button>
                  )}

                  {samePairCustomEdgeCount > 1 && (
                    <button
                      type="button"
                      onClick={handleMergeSamePairEdges}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-purple-500/50 bg-purple-500/20 hover:bg-purple-500/30 text-purple-200 font-medium cursor-pointer"
                      title="将这两张表之间的多条独立连线合并为 1 条复合字段连线，画布更清爽"
                    >
                      <Merge className="w-3 h-3" />
                      合并同类连线 ({samePairCustomEdgeCount}→1)
                    </button>
                  )}
                </>
              )}

              {selectedEdge.data?.origin !== 'fk' && (
                <button
                  type="button"
                  onClick={deleteSelectedCustomEdge}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/15 hover:bg-red-500/25 text-red-300 cursor-pointer"
                  title="删除此连线 (Delete)"
                >
                  <Trash2 className="w-3 h-3" />
                  删除
                </button>
              )}
            </div>

            {/* 自定义连线专属：字段对应关系映射器（支持多组复合键） */}
            {selectedEdge.data?.origin === 'custom' && selectedEdgeNodes.src && selectedEdgeNodes.tgt && (
              <div className="flex flex-wrap items-center gap-1.5 pt-1.5 border-t border-[var(--border-subtle)]/70 text-[11px]">
                <span className="text-[var(--text-muted)] shrink-0">字段映射：</span>
                {(getEdgeColumnPairs(selectedEdge.data).length > 0
                  ? getEdgeColumnPairs(selectedEdge.data)
                  : [{ sourceColumn: '', targetColumn: '' }]
                ).map((pair, idx, list) => (
                  <div
                    key={idx}
                    className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)]"
                  >
                    <select
                      value={pair.sourceColumn}
                      onChange={(e) => {
                        const next = list.map((p, i) =>
                          i === idx ? { ...p, sourceColumn: e.target.value } : p,
                        );
                        updateSelectedCustomEdgePairs(next);
                      }}
                      className="max-w-[140px] rounded bg-[var(--bg-elevated)] text-[var(--text-primary)] font-mono-code text-[11px] focus:outline-none cursor-pointer"
                      title={`选择 ${selectedEdgeNodes.src!.table} 的关联列`}
                    >
                      <option value="">{idx === 0 ? '（表级）' : '选择源列...'}</option>
                      {selectedEdgeNodes.src!.columns.map((c) => (
                        <option key={c.name} value={c.name}>
                          {c.name}
                          {c.comment ? ` · ${c.comment.slice(0, 12)}` : ''}
                        </option>
                      ))}
                    </select>
                    <span className="text-purple-400">↔</span>
                    <select
                      value={pair.targetColumn}
                      onChange={(e) => {
                        const next = list.map((p, i) =>
                          i === idx ? { ...p, targetColumn: e.target.value } : p,
                        );
                        updateSelectedCustomEdgePairs(next);
                      }}
                      className="max-w-[140px] rounded bg-[var(--bg-elevated)] text-[var(--text-primary)] font-mono-code text-[11px] focus:outline-none cursor-pointer"
                      title={`选择 ${selectedEdgeNodes.tgt!.table} 的对应列`}
                    >
                      <option value="">{idx === 0 ? '（表级）' : '选择目标列...'}</option>
                      {selectedEdgeNodes.tgt!.columns.map((c) => (
                        <option key={c.name} value={c.name}>
                          {c.name}
                          {c.comment ? ` · ${c.comment.slice(0, 12)}` : ''}
                        </option>
                      ))}
                    </select>
                    {list.length > 1 && (
                      <button
                        type="button"
                        onClick={() => updateSelectedCustomEdgePairs(list.filter((_, i) => i !== idx))}
                        className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                        title="移除该组字段映射"
                      >
                        <X className="w-3 h-3" />
                      </button>
                    )}
                  </div>
                ))}
                <button
                  type="button"
                  onClick={() => {
                    const cur = getEdgeColumnPairs(selectedEdge.data);
                    const base = cur.length > 0 ? cur : [{ sourceColumn: '', targetColumn: '' }];
                    updateSelectedCustomEdgePairs([...base, { sourceColumn: '', targetColumn: '' }]);
                  }}
                  className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-dashed border-[var(--border-strong)] hover:border-purple-400 text-[var(--text-secondary)] hover:text-purple-300 cursor-pointer"
                  title="增加一组复合对应字段"
                >
                  <Plus className="w-3 h-3" />
                  添加字段对
                </button>
                <span className="text-[10px] text-[var(--text-muted)] ml-auto hidden lg:inline">
                  拖两端端点可换列 · 按住 Shift 拖线到同表自动追加字段对
                </span>
              </div>
            )}
          </div>
        )}
      </div>

      {/* 保存 / 另存为命名弹窗 */}
      <Modal
        open={saveDialog.open}
        onOpenChange={(open) => setSaveDialog((prev) => ({ ...prev, open }))}
        title={saveDialog.saveAs ? '另存为 ER 关系图' : '保存 ER 关系图'}
        description="保存当前所有表节点、字段备注快照、拖拽坐标以及全部物理/自定义连线。"
        widthClass="max-w-md"
      >
        <div className="space-y-3">
          <div>
            <label className="block text-xs text-[var(--text-secondary)] mb-1">保存名称 *</label>
            <input
              type="text"
              autoFocus
              value={saveDialog.name}
              onChange={(e) => setSaveDialog((prev) => ({ ...prev, name: e.target.value }))}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  void handleConfirmSaveDialog();
                }
              }}
              placeholder="例如：订单中心核心 ER 图"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
          <div>
            <label className="block text-xs text-[var(--text-secondary)] mb-1">备注说明（可选）</label>
            <textarea
              rows={2}
              value={saveDialog.description}
              onChange={(e) => setSaveDialog((prev) => ({ ...prev, description: e.target.value }))}
              placeholder="记录这张 ER 图的业务域或版本说明..."
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)] resize-none"
            />
          </div>
          <div className="text-[11px] text-[var(--text-muted)]">
            归属位置：{tab.connName || '本地'}
            {tab.database ? ` / ${tab.database}` : ''}
            {tab.schema ? `.${tab.schema}` : ''}（保存后可在左侧对象树「ER 图」文件夹直接打开）
          </div>
          <div className="flex justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => setSaveDialog((prev) => ({ ...prev, open: false }))}
              className="px-3 py-1.5 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={saveDialog.saving}
              onClick={() => void handleConfirmSaveDialog()}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded text-xs font-medium bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white disabled:opacity-50 cursor-pointer"
            >
              {saveDialog.saving && <Loader2 className="w-3 h-3 animate-spin" />}
              确认保存
            </button>
          </div>
        </div>
      </Modal>

      {/* 打开已保存 ER 图弹窗 */}
      <Modal
        open={openDialog}
        onOpenChange={setOpenDialog}
        title="打开已保存的 ER 关系图"
        description="支持离线打开任意已保存快照，并在原库在线时随时同步最新结构。"
        widthClass="max-w-xl"
      >
        <div className="space-y-3">
          <div className="relative">
            <Search className="w-3.5 h-3.5 absolute left-2.5 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
            <input
              type="text"
              value={openFilter}
              onChange={(e) => setOpenFilter(e.target.value)}
              placeholder="按名称、备注、连接或库名筛选..."
              className="w-full pl-8 pr-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>

          <div className="max-h-80 overflow-y-auto divide-y divide-[var(--border-subtle)] border border-[var(--border-subtle)] rounded-lg">
            {savedListQuery.isLoading ? (
              <div className="py-10 flex items-center justify-center gap-2 text-xs text-[var(--text-muted)]">
                <Loader2 className="w-4 h-4 animate-spin" /> 加载已保存列表...
              </div>
            ) : filteredSavedList.length === 0 ? (
              <div className="py-10 text-center text-xs text-[var(--text-muted)]">
                {openFilter ? '未找到匹配的 ER 关系图' : '暂无已保存的 ER 关系图，编辑画布后点击「保存」即可存档'}
              </div>
            ) : (
              filteredSavedList.map((item) => {
                const isCurrent = savedMeta?.id === item.id;
                return (
                  <div
                    key={item.id}
                    className="flex items-center gap-2.5 px-3 py-2 hover:bg-[var(--bg-hover)]/70"
                  >
                    <Network className="w-4 h-4 text-sky-400 shrink-0" />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        <span className="text-xs font-semibold truncate">{item.name}</span>
                        {isCurrent && (
                          <span className="px-1.5 py-0.2 rounded bg-emerald-500/20 text-emerald-400 text-[10px]">
                            当前打开
                          </span>
                        )}
                        {item.driver && <DialectBadge driver={item.driver} size="xs" />}
                      </div>
                      <div className="text-[11px] text-[var(--text-secondary)] truncate mt-0.5">
                        {[item.conn_name, item.database, item.schema].filter(Boolean).join(' / ') || '未绑定连接'}
                        {' · '}
                        {item.node_count} 表 · {item.edge_count} 线
                        {' · '}
                        {formatSavedTime(item.updated_at_ms)}
                      </div>
                      {item.description && (
                        <div className="text-[10.5px] text-[var(--text-muted)] truncate mt-0.5">
                          {item.description}
                        </div>
                      )}
                    </div>
                    <div className="flex items-center gap-1 shrink-0">
                      <button
                        type="button"
                        onClick={() => void handleOpenSavedInCurrentTab(item)}
                        className="px-2 py-1 rounded text-[11px] font-medium bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white cursor-pointer"
                      >
                        打开
                      </button>
                      <button
                        type="button"
                        onClick={() => {
                          setOpenDialog(false);
                          openSavedERDiagramTab(item);
                        }}
                        className="px-2 py-1 rounded text-[11px] border border-[var(--border-subtle)] hover:bg-[var(--bg-elevated)] cursor-pointer"
                        title="在独立的新页签中打开"
                      >
                        新页签
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleDeleteSavedFromDialog(item)}
                        className="p-1 rounded hover:bg-red-500/15 text-[var(--accent-danger)] cursor-pointer"
                        title="删除此 ER 图"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </div>
                );
              })
            )}
          </div>
        </div>
      </Modal>

      {/* 跨 Schema 添加表弹窗 */}
      <Modal
        open={addSchemaModal}
        onOpenChange={setAddSchemaModal}
        title="添加其他模式的表（跨 Schema ER 图）"
        description="将同数据库下其他 Schema 的物理表追加到当前画布，支持跨 Schema 连线与保存。"
        widthClass="max-w-md"
      >
        <div className="space-y-3">
          <div>
            <label className="block text-xs text-[var(--text-secondary)] mb-1">选择源模式 (Schema)</label>
            <select
              value={pickedSchema}
              onChange={(e) => {
                const nextSch = e.target.value;
                setPickedSchema(nextSch);
                void (async () => {
                  const sid = await ensureTabSession(tab.id);
                  if (sid && nextSch) await loadTablesForPickedSchema(sid, nextSch);
                })();
              }}
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
            >
              {availableSchemas.map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </select>
          </div>

          <div>
            <div className="flex items-center justify-between mb-1">
              <span className="text-xs text-[var(--text-secondary)]">
                可引入的表（已选 {selectedAddTables.size} / {schemaTables.length}）
              </span>
              {schemaTables.length > 0 && (
                <button
                  type="button"
                  onClick={() =>
                    setSelectedAddTables((prev) =>
                      prev.size === schemaTables.length ? new Set() : new Set(schemaTables),
                    )
                  }
                  className="text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                >
                  {selectedAddTables.size === schemaTables.length ? '取消全选' : '全选'}
                </button>
              )}
            </div>
            <div className="max-h-60 overflow-y-auto border border-[var(--border-subtle)] rounded-lg divide-y divide-[var(--border-subtle)]/50">
              {loadingSchemaTables ? (
                <div className="py-8 flex items-center justify-center gap-2 text-xs text-[var(--text-muted)]">
                  <Loader2 className="w-3.5 h-3.5 animate-spin" /> 加载表清单...
                </div>
              ) : schemaTables.length === 0 ? (
                <div className="py-8 text-center text-xs text-[var(--text-muted)]">
                  该模式下没有更多可引入的新表
                </div>
              ) : (
                schemaTables.map((tbl) => {
                  const checked = selectedAddTables.has(tbl);
                  return (
                    <label
                      key={tbl}
                      className="flex items-center gap-2 px-2.5 py-1.5 hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
                    >
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={(e) => {
                          setSelectedAddTables((prev) => {
                            const next = new Set(prev);
                            if (e.target.checked) next.add(tbl);
                            else next.delete(tbl);
                            return next;
                          });
                        }}
                      />
                      <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                      <span className="truncate font-mono-code">{tbl}</span>
                    </label>
                  );
                })
              )}
            </div>
          </div>

          <div className="flex justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => setAddSchemaModal(false)}
              className="px-3 py-1.5 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={selectedAddTables.size === 0 || addingTables}
              onClick={() => void handleConfirmAddCrossSchemaTables()}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded text-xs font-medium bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white disabled:opacity-45 cursor-pointer"
            >
              {addingTables ? <Loader2 className="w-3 h-3 animate-spin" /> : <Plus className="w-3 h-3" />}
              引入所选表 ({selectedAddTables.size})
            </button>
          </div>
        </div>
      </Modal>

      {/* 新增自定义关系连线弹窗（支持精准选择源/目标表与多组字段对应关系） */}
      <Modal
        open={addEdgeModal.open}
        onOpenChange={(open) => setAddEdgeModal((prev) => ({ ...prev, open }))}
        title="新增关系连线"
        description="为画布中的两张表创建逻辑关联，支持配置单字段或复合多字段对应关系。"
        widthClass="max-w-lg"
      >
        {(() => {
          const srcEnt = tableNodes.find((n) => n.id === addEdgeModal.sourceId)?.data.entity;
          const tgtEnt = tableNodes.find((n) => n.id === addEdgeModal.targetId)?.data.entity;
          return (
            <div className="space-y-3 text-xs">
              <div className="grid grid-cols-2 gap-2.5">
                <div>
                  <label className="block text-[var(--text-secondary)] mb-1">源表（引用方）</label>
                  <select
                    value={addEdgeModal.sourceId}
                    onChange={(e) => {
                      const nextId = e.target.value;
                      const ent = tableNodes.find((n) => n.id === nextId)?.data.entity;
                      setAddEdgeModal((prev) => ({
                        ...prev,
                        sourceId: nextId,
                        pairs: [
                          {
                            sourceColumn: ent?.columns[0]?.name ?? '',
                            targetColumn: prev.pairs[0]?.targetColumn ?? '',
                          },
                        ],
                      }));
                    }}
                    className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                  >
                    {tableNodes.map((n) => (
                      <option key={n.id} value={n.id}>
                        {n.id}
                      </option>
                    ))}
                  </select>
                </div>
                <div>
                  <label className="block text-[var(--text-secondary)] mb-1">目标表（被引用方）</label>
                  <select
                    value={addEdgeModal.targetId}
                    onChange={(e) => {
                      const nextId = e.target.value;
                      const ent = tableNodes.find((n) => n.id === nextId)?.data.entity;
                      setAddEdgeModal((prev) => ({
                        ...prev,
                        targetId: nextId,
                        pairs: [
                          {
                            sourceColumn: prev.pairs[0]?.sourceColumn ?? '',
                            targetColumn:
                              ent?.columns.find((c) => c.is_primary_key)?.name ??
                              ent?.columns[0]?.name ??
                              '',
                          },
                        ],
                      }));
                    }}
                    className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                  >
                    {tableNodes.map((n) => (
                      <option key={n.id} value={n.id}>
                        {n.id}
                      </option>
                    ))}
                  </select>
                </div>
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <label className="text-[var(--text-secondary)]">字段对应关系</label>
                  <button
                    type="button"
                    onClick={() =>
                      setAddEdgeModal((prev) => ({
                        ...prev,
                        pairs: [...prev.pairs, { sourceColumn: '', targetColumn: '' }],
                      }))
                    }
                    className="inline-flex items-center gap-0.5 text-[11px] text-purple-400 hover:underline cursor-pointer"
                  >
                    <Plus className="w-3 h-3" />
                    增加一对字段
                  </button>
                </div>
                {addEdgeModal.pairs.map((pair, idx) => (
                  <div key={idx} className="flex items-center gap-1.5">
                    <select
                      value={pair.sourceColumn}
                      onChange={(e) =>
                        setAddEdgeModal((prev) => ({
                          ...prev,
                          pairs: prev.pairs.map((p, i) =>
                            i === idx ? { ...p, sourceColumn: e.target.value } : p,
                          ),
                        }))
                      }
                      className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    >
                      <option value="">（不指定列 / 表级）</option>
                      {(srcEnt?.columns ?? []).map((c) => (
                        <option key={c.name} value={c.name}>
                          {c.name} ({c.data_type}){c.comment ? ` - ${c.comment.slice(0, 14)}` : ''}
                        </option>
                      ))}
                    </select>
                    <span className="text-purple-400 font-bold">↔</span>
                    <select
                      value={pair.targetColumn}
                      onChange={(e) =>
                        setAddEdgeModal((prev) => ({
                          ...prev,
                          pairs: prev.pairs.map((p, i) =>
                            i === idx ? { ...p, targetColumn: e.target.value } : p,
                          ),
                        }))
                      }
                      className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    >
                      <option value="">（不指定列 / 表级）</option>
                      {(tgtEnt?.columns ?? []).map((c) => (
                        <option key={c.name} value={c.name}>
                          {c.name} ({c.data_type}){c.comment ? ` - ${c.comment.slice(0, 14)}` : ''}
                        </option>
                      ))}
                    </select>
                    {addEdgeModal.pairs.length > 1 && (
                      <button
                        type="button"
                        onClick={() =>
                          setAddEdgeModal((prev) => ({
                            ...prev,
                            pairs: prev.pairs.filter((_, i) => i !== idx),
                          }))
                        }
                        className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                      >
                        <Trash2 className="w-3 h-3" />
                      </button>
                    )}
                  </div>
                ))}
              </div>

              <div className="flex items-center gap-3">
                <div>
                  <label className="block text-[var(--text-secondary)] mb-1">关系基数</label>
                  <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                    {CARDINALITIES.map((card) => (
                      <button
                        key={card}
                        type="button"
                        onClick={() => setAddEdgeModal((prev) => ({ ...prev, cardinality: card }))}
                        className={`px-2 py-1 text-[11px] cursor-pointer ${
                          addEdgeModal.cardinality === card
                            ? 'bg-purple-500/30 text-purple-200 font-semibold'
                            : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        {card}
                      </button>
                    ))}
                  </div>
                </div>
                <div className="flex-1">
                  <label className="block text-[var(--text-secondary)] mb-1">关系说明（可选）</label>
                  <input
                    type="text"
                    value={addEdgeModal.note}
                    onChange={(e) => setAddEdgeModal((prev) => ({ ...prev, note: e.target.value }))}
                    placeholder="如：归属用户 / 订单明细"
                    className="w-full px-2.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:outline-none focus:border-purple-400"
                  />
                </div>
              </div>

              <div className="flex justify-end gap-2 pt-1">
                <button
                  type="button"
                  onClick={() => setAddEdgeModal((prev) => ({ ...prev, open: false }))}
                  className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  取消
                </button>
                <button
                  type="button"
                  onClick={handleConfirmAddEdge}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-purple-600 hover:bg-purple-500 text-white font-medium cursor-pointer"
                >
                  <GitBranchPlus className="w-3.5 h-3.5" />
                  创建连线
                </button>
              </div>
            </div>
          );
        })()}
      </Modal>

      {/* 从自定义连线一键创建真实物理外键确认弹窗 */}
      <Modal
        open={applyFkModal.open}
        onOpenChange={(open) => setApplyFkModal((prev) => ({ ...prev, open }))}
        title="从连线创建真实物理外键"
        description="确认以下 DDL 后将直接在数据库执行，成功后此自定义虚线会自动升级为物理外键实线。"
      >
        <div className="space-y-3 text-xs">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
            <label className="sm:col-span-3 space-y-1">
              <span className="block text-[var(--text-secondary)]">外键约束名</span>
              <input
                type="text"
                value={applyFkModal.fkName}
                onChange={(e) => setApplyFkModal((prev) => ({ ...prev, fkName: e.target.value }))}
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
              />
            </label>
            <label className="space-y-1">
              <span className="block text-[var(--text-secondary)]">ON DELETE</span>
              <select
                value={applyFkModal.onDelete}
                onChange={(e) => setApplyFkModal((prev) => ({ ...prev, onDelete: e.target.value }))}
                className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)]"
              >
                {['NO ACTION', 'RESTRICT', 'CASCADE', 'SET NULL'].map((act) => (
                  <option key={act} value={act}>
                    {act}
                  </option>
                ))}
              </select>
            </label>
            <label className="space-y-1">
              <span className="block text-[var(--text-secondary)]">ON UPDATE</span>
              <select
                value={applyFkModal.onUpdate}
                onChange={(e) => setApplyFkModal((prev) => ({ ...prev, onUpdate: e.target.value }))}
                className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)]"
              >
                {['NO ACTION', 'RESTRICT', 'CASCADE', 'SET NULL'].map((act) => (
                  <option key={act} value={act}>
                    {act}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <div className="space-y-1">
            <span className="block text-[var(--text-secondary)]">待执行 DDL 预览</span>
            <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px] whitespace-pre-wrap select-text">
              {buildApplyForeignKeySQL()};
            </pre>
          </div>

          <div className="flex justify-end gap-2 pt-1">
            <button
              type="button"
              disabled={applyingFk}
              onClick={() => setApplyFkModal((prev) => ({ ...prev, open: false }))}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={applyingFk}
              onClick={() => void handleConfirmApplyForeignKey()}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-success)] hover:opacity-90 text-white font-medium cursor-pointer disabled:opacity-50"
            >
              {applyingFk ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Link2 className="w-3.5 h-3.5" />}
              确认创建外键
            </button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
