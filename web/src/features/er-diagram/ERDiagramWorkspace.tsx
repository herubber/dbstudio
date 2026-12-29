import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  Background,
  ConnectionMode,
  Controls,
  ReactFlow,
  addEdge,
  reconnectEdge,
  useEdgesState,
  useNodesState,
  type Connection,
  type OnNodeDrag,
  type OnReconnect,
  type ReactFlowInstance,
} from '@xyflow/react';
import '@xyflow/react/dist/style.css';
import {
  ChevronDown,
  Clipboard,
  Download,
  FileCode2,
  FileImage,
  FileText,
  Filter,
  FolderOpen,
  GitBranchPlus,
  GitCompareArrows,
  History,
  Layers,
  LayoutGrid,
  Link2,
  Loader2,
  MessageSquareText,
  Network,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  SaveAll,
  Search,
  SquareDashed,
  Table2,
  TableProperties,
  Tag,
  Trash2,
  X,
} from 'lucide-react';
import {
  ER_ANNOTATION_DRAG_MIME,
  EnumCardNodeView,
  GroupZoneNodeView,
  ShapeBadgeNodeView,
  TextNoteNodeView,
  getAnnotationBounds,
  type AnnotationActionHandlers,
  type ERAnnotationNode,
  type GroupZoneNode,
  type PalettePresetKind,
  type SavedERAnnotation,
  type TableAccentColorKey,
} from './erAnnotations';
import {
  ERCrowsFootDefs,
  ERRelationEdge,
  getEdgeColumnPairs,
  normalizeEdgePairsData,
  resolveEdgeMarkerIds,
  type ColumnPair,
  type EREdgeActionHandlers,
  type ERFlowEdge,
  type ERFlowEdgeData,
  type EdgeCardinality,
  type EdgeLabelMode,
  type ERNotationMode,
} from './erEdges';
import {
  DEFAULT_CARD_WIDTH_COMMENTS,
  DEFAULT_CARD_WIDTH_COMPACT,
  TableEntityNode,
  getNodeActualWidth,
  getTableNodeApproxHeight,
  parseHandleColumn,
  type TableFlowNode,
  type TableNodeActionHandlers,
} from './ERTableEntityNode';
import {
  alignOrDistributeCanvasNodes,
  buildFKEdgesFromDiagram,
  decorateFlowEdge,
  getMiniMapNodeColor,
  isAnnotationNode,
  isTableNode,
  resolveEffectiveEdgeHandles,
  serializeCanvasToPayload,
  type ERAlignOperation,
  type ERCanvasNode,
  type SavedERPayload,
} from './erPayloadCodec';
import {
  copyPNGOrFallbackDownload,
  rasterizeSVGToPNG,
  triggerBlobDownload,
} from './erPngExporter';
import { ERDraftTableModal, type DraftTableEditorResult } from './ERDraftTableModal';
import { ERSelectionBars } from './ERSelectionBars';
import { ERPaletteAndLegend, type PalettePlacementMode } from './ERPaletteAndLegend';
import { ERMiniMap } from './ERMiniMap';
import {
  canHavePhysicalFKBetween,
  collectRelatedTablesForDroppedNode,
  formatEntitySourceBadge,
  getEffectiveEntityScope,
  isExternalRefEntity,
  isSamePrimaryScope,
  makeExternalTableNodeId,
  makeLocalTableNodeId,
  stitchPhysicalFKEdgesForCanvas,
  tableSchemaToERNode,
  type RelatedTableCandidate,
} from './erCrossDbUtils';
import {
  ERApplyDDLModal,
  ERRefreshProtectModal,
  ERRelatedTablesBanner,
  type MissingTableResolutionItem,
  type RelatedTablesSuggestionState,
} from './ERSyncModals';
import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import {
  extractApiError,
  type ConnectionProfile,
  type ERDBDiffResult,
  type ERDiagramRevisionSummary,
  type ERNode,
  type ForeignKeyEdge,
  type SavedERDiagramSummary,
} from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { Modal } from '@/shared/ui/Modal';
import { QuickHelpButton } from '@/features/help/QuickHelpButton';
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
import {
  DBSTUDIO_DRAG_MIME,
  parseTreeObjectDragData,
  quoteIdentifierAuto,
  resolveQuoteDialectInfo,
  type TreeObjectDragPayload,
} from '@/features/query-workspace/sqlQuote';

interface ERDiagramWorkspaceProps {
  tab: WorkbenchTab;
}

const CARDINALITIES: EdgeCardinality[] = ['1:1', '1:N', 'N:1', 'N:M'];
const ER_PLACEMENT_MODE_KEY = 'dbstudio.er.placement_mode.v1';

const PRESET_LABELS: Record<PalettePresetKind, string> = {
  group: '业务分组框',
  lane: '横向泳道',
  enum: '枚举字典卡',
  text: '文字说明',
  note: '批注便签',
  shape: '标注图形',
};

const nodeTypes = {
  tableEntity: TableEntityNode,
  groupZone: GroupZoneNodeView,
  textNote: TextNoteNodeView,
  shapeBadge: ShapeBadgeNodeView,
  enumCard: EnumCardNodeView,
};

const edgeTypes = {
  erRelation: ERRelationEdge,
};

function matchesSearch(entity: ERNode, q: string): boolean {
  if (!q) return false;
  if (entity.table.toLowerCase().includes(q)) return true;
  if ((entity.schema ?? '').toLowerCase().includes(q)) return true;
  if ((entity.comment ?? '').toLowerCase().includes(q)) return true;
  return entity.columns.some(
    (c) => c.name.toLowerCase().includes(q) || (c.comment ?? '').toLowerCase().includes(q),
  );
}

function quickFallbackGridPositions(
  entities: ERNode[],
  showComments: boolean,
): Map<string, { x: number; y: number }> {
  const colCount = Math.max(2, Math.min(4, Math.ceil(Math.sqrt(entities.length))));
  const colY = new Array<number>(colCount).fill(36);
  const colPitch = showComments ? 365 : 320;
  const positions = new Map<string, { x: number; y: number }>();
  entities.forEach((entity, idx) => {
    const colIdx = idx % colCount;
    const x = 40 + colIdx * colPitch;
    const y = colY[colIdx]!;
    positions.set(entity.id, { x, y });
    const h = 42 + entity.columns.length * (showComments ? 32 : 24) + (showComments && entity.comment ? 24 : 0);
    colY[colIdx] = y + Math.max(80, h) + 48;
  });
  return positions;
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
  const catalogRefreshNonce = useWorkbenchStore((s) => s.catalogRefreshNonce);

  const [loading, setLoading] = useState(true);
  const [syncing, setSyncing] = useState(false);
  const [applyingDDL, setApplyingDDL] = useState(false);
  const [droppingTable, setDroppingTable] = useState(false);
  const [isDraggingTreeOver, setIsDraggingTreeOver] = useState(false);
  const [relatedSuggestion, setRelatedSuggestion] = useState<RelatedTablesSuggestionState | null>(null);
  const [bringingRelated, setBringingRelated] = useState(false);
  const [missingProtectItems, setMissingProtectItems] = useState<MissingTableResolutionItem[]>([]);
  const [missingProtectOpen, setMissingProtectOpen] = useState(false);
  const [dropPickModal, setDropPickModal] = useState<{
    open: boolean;
    connId: string;
    connName: string;
    driver: string;
    database: string;
    schema: string;
    tables: string[];
    selected: Set<string>;
    importing: boolean;
  }>({
    open: false,
    connId: '',
    connName: '',
    driver: '',
    database: '',
    schema: '',
    tables: [],
    selected: new Set(),
    importing: false,
  });
  /** 入向物理外键会话级异步缓存（随 catalogRefreshNonce 自动失效，避免重复查系统目录） */
  const inboundFkCacheRef = useRef<Map<string, ForeignKeyEdge[]>>(new Map());
  const [search, setSearch] = useState('');
  const [hideIsolated, setHideIsolated] = useState(false);
  const [showComments, setShowComments] = useState(true);
  const [compactColumns, setCompactColumns] = useState(false);
  const [edgeLabelMode, setEdgeLabelMode] = useState<EdgeLabelMode>('compact');
  const [notation, setNotation] = useState<ERNotationMode>('arrow');
  const [hideLegend, setHideLegend] = useState(false);
  const [relayouting, setRelayouting] = useState(false);
  const [exportMenuOpen, setExportMenuOpen] = useState(false);
  const [exportIncludeLegend, setExportIncludeLegend] = useState(true);
  const [draftModal, setDraftModal] = useState<{
    open: boolean;
    mode: 'create' | 'edit' | 'clone';
    editingNodeId: string | null;
    initialEntity: ERNode | null;
    initialAccentColor?: TableAccentColorKey;
  }>({ open: false, mode: 'create', editingNodeId: null, initialEntity: null });

  const [nodes, setNodes, onNodesChange] = useNodesState<ERCanvasNode>([]);
  const [edges, setEdges, onEdgesChange] = useEdgesState<ERFlowEdge>([]);

  const [savedMeta, setSavedMeta] = useState<{
    id: string;
    name: string;
    description: string;
    updatedAtMs: number;
  } | null>(null);
  const [externalUpdateMs, setExternalUpdateMs] = useState<number | null>(null);
  const [revisionsModalOpen, setRevisionsModalOpen] = useState(false);
  const [revisionsList, setRevisionsList] = useState<ERDiagramRevisionSummary[]>([]);
  const [loadingRevisions, setLoadingRevisions] = useState(false);
  const [rollingBackId, setRollingBackId] = useState<string | null>(null);
  const [diffModalOpen, setDiffModalOpen] = useState(false);
  const [diffReport, setDiffReport] = useState<ERDBDiffResult | null>(null);
  const [loadingDiff, setLoadingDiff] = useState(false);
  const [exportingFormat, setExportingFormat] = useState<string | null>(null);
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
            zoneStyle: item.data.zoneStyle ?? 'box',
            members: item.data.members,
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
            icon: item.data.icon ?? 'none',
            text: item.data.text ?? '外部系统',
            color: item.data.color ?? 'cyan',
            borderStyle: item.data.borderStyle ?? 'solid',
            fontSize: item.data.fontSize ?? 'md',
            handlersRef: annotationHandlersRef,
          },
        };
      }
      if (item.type === 'enumCard') {
        return {
          id: item.id,
          type: 'enumCard',
          position: item.position ?? { x: 40, y: 40 },
          style: baseStyle,
          zIndex: 9,
          deletable: true,
          data: {
            title: item.data.title ?? '枚举字典',
            color: item.data.color ?? 'purple',
            enumItems: Array.isArray(item.data.enumItems) ? item.data.enumItems : [],
            targetColumn: item.data.targetColumn,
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
          targetColumn: item.data.targetColumn,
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
      if (preset === 'group' || preset === 'lane') {
        const isLane = preset === 'lane';
        const w = Math.max(180, Math.round(box?.width ?? (isLane ? 680 : 440)));
        const h = Math.max(120, Math.round(box?.height ?? (isLane ? 240 : 300)));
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
            title: isLane ? '业务分层泳道' : '业务分组',
            description: '双击编辑说明',
            color: isLane ? 'purple' : 'blue',
            borderStyle: isLane ? 'solid' : 'dashed',
            zoneStyle: isLane ? 'lane' : 'box',
            handlersRef: annotationHandlersRef,
          },
        };
      } else if (preset === 'enum') {
        const w = Math.max(210, Math.round(box?.width ?? 248));
        const h = Math.max(110, Math.round(box?.height ?? 132));
        node = {
          id,
          type: 'enumCard',
          position: {
            x: Math.round(isTopLeft ? pos.x : pos.x - w / 2),
            y: Math.round(isTopLeft ? pos.y : pos.y - h / 2),
          },
          style: { width: w, height: h },
          zIndex: 9,
          deletable: true,
          selected: true,
          data: {
            title: '状态枚举字典',
            color: 'purple',
            enumItems: [
              { code: '1', label: '启用 / 生效' },
              { code: '0', label: '禁用 / 作废' },
            ],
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
      const h = getTableNodeApproxHeight(n, showComments);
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

  // 新增关系连线弹窗（后端权威 DdlEmitter 预览创建物理外键）
  const [applyFkModal, setApplyFkModal] = useState<{
    open: boolean;
    edgeId: string;
    fkName: string;
    sourceSchema: string;
    sourceTable: string;
    targetSchema: string;
    targetTable: string;
    pairs: ColumnPair[];
    onDelete: string;
    onUpdate: string;
    previewStatements: string[];
    previewWarnings: string[];
    requiresRebuild: boolean;
    previewLoading: boolean;
    previewError: string;
  }>({
    open: false,
    edgeId: '',
    fkName: '',
    sourceSchema: '',
    sourceTable: '',
    targetSchema: '',
    targetTable: '',
    pairs: [],
    onDelete: 'NO ACTION',
    onUpdate: 'NO ACTION',
    previewStatements: [],
    previewWarnings: [],
    requiresRebuild: false,
    previewLoading: false,
    previewError: '',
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

  const connById = useMemo(() => {
    const m = new Map<string, ConnectionProfile>();
    for (const c of connectionsQuery.data ?? []) {
      if (c.conn_id) m.set(c.conn_id, c);
    }
    return m;
  }, [connectionsQuery.data]);

  /**
   * 获取指定 (connId, database) 的只读自省会话：
   * 1) 优先复用左侧树已打开库的热 sessionId（0 建连延迟）；
   * 2) 其次复用当前页签主会话（若同连接同库且已打开）；
   * 3) 否则临时开启短命 ModeEphemeral 会话并在用完后立即关闭，绝不污染当前 ER 页签主会话。
   */
  const withTargetSession = useCallback(
    async <T,>(
      connId: string,
      database: string,
      fn: (sessionId: string) => Promise<T>,
    ): Promise<T | null> => {
      const store = useWorkbenchStore.getState();
      const dbKey = `${connId}::${database}`;
      const openedSid = store.openedDatabases[dbKey]?.sessionId;
      if (openedSid) {
        return await fn(openedSid);
      }
      if (
        tab.connId &&
        tab.connId === connId &&
        (tab.database || '').toLowerCase() === (database || '').toLowerCase()
      ) {
        const sid = await ensureTabSession(tab.id);
        if (sid) return await fn(sid);
      }
      const { data, error } = await apiClient.POST('/api/v1/sessions/open', {
        body: {
          conn_id: connId,
          mode: 'ephemeral',
          database: database || undefined,
          owner_client_id: streamWS.getClientID() ?? undefined,
        },
      });
      if (error || !data) {
        toast.error('连接目标库失败', extractApiError(error));
        return null;
      }
      try {
        return await fn(data.session_id);
      } finally {
        void apiClient.POST('/api/v1/sessions/{session_id}/close', {
          params: { path: { session_id: data.session_id } },
        });
      }
    },
    [tab.connId, tab.database, tab.id],
  );

  /** 安全将表节点（草稿表或实表）从当前画布移出，绝不删除数据库真实表；同步清理连线与分组 members */
  const handleRemoveTableFromCanvas = useCallback(
    (nodeId: string) => {
      const target = nodes.find((n) => n.id === nodeId && isTableNode(n));
      if (!target || !isTableNode(target)) return;
      const isDraft = Boolean(target.data.entity.is_draft);
      setNodes((prev) =>
        prev
          .filter((n) => n.id !== nodeId)
          .map((n) => {
            if (n.type === 'groupZone' && Array.isArray(n.data.members) && n.data.members.includes(nodeId)) {
              return {
                ...n,
                data: {
                  ...n.data,
                  members: n.data.members.filter((m) => m !== nodeId),
                },
              };
            }
            return n;
          }),
      );
      setEdges((prev) => prev.filter((e) => e.source !== nodeId && e.target !== nodeId));
      setRelatedSuggestion((cur) => (cur?.anchorNodeId === nodeId ? null : cur));
      setDirty(true);
      toast.success(
        isDraft
          ? `已移除草稿表「${target.data.entity.table}」`
          : `已将表「${target.data.entity.table}」移出画布（未影响数据库真实表）`,
      );
    },
    [nodes, setEdges, setNodes],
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
    onEditDraftTable: (nodeId: string) => {
      const target = nodes.find((n) => n.id === nodeId && isTableNode(n));
      if (!target || !isTableNode(target)) return;
      setDraftModal({
        open: true,
        mode: 'edit',
        editingNodeId: target.id,
        initialEntity: target.data.entity,
        initialAccentColor: target.data.accentColor,
      });
    },
    onCloneTableAsDraft: (nodeId: string) => {
      const target = nodes.find((n) => n.id === nodeId && isTableNode(n));
      if (!target || !isTableNode(target)) return;
      // 克隆外部引用实表为草稿表时剥离 source_* 字段，自动归入当前主库设计态
      const clonedEntity: ERNode = {
        ...target.data.entity,
        source_conn_id: undefined,
        source_conn_name: undefined,
        source_driver: undefined,
        source_database: undefined,
      };
      setDraftModal({
        open: true,
        mode: 'clone',
        editingNodeId: target.id,
        initialEntity: clonedEntity,
        initialAccentColor: target.data.accentColor,
      });
    },
    onRemoveTableFromCanvas: handleRemoveTableFromCanvas,
    onOpenTableData: (entity: ERNode) => {
      const scope = getEffectiveEntityScope(entity, tab.connId, tab.database, tab.driver);
      const targetConn = connById.get(scope.connId) ?? (scope.connId === tab.connId ? currentConn : null);
      if (!targetConn) {
        toast.warning('当前账号无权或未找到该表对应的数据库连接，无法直接打开表数据');
        return;
      }
      openTableDataTab(targetConn, scope.database, entity.schema || (!isExternalRefEntity(entity) ? tab.schema : ''), entity.table);
    },
    onOpenTableDesigner: (entity: ERNode) => {
      const scope = getEffectiveEntityScope(entity, tab.connId, tab.database, tab.driver);
      const targetConn = connById.get(scope.connId) ?? (scope.connId === tab.connId ? currentConn : null);
      if (!targetConn) {
        toast.warning('当前账号无权或未找到该表对应的数据库连接，无法直接设计表');
        return;
      }
      openTableDesignerTab(
        targetConn,
        scope.database,
        entity.schema || (!isExternalRefEntity(entity) ? tab.schema : ''),
        entity.table,
        'alter',
      );
    },
    onCopyTableDDL: (entity: ERNode) => {
      void (async () => {
        const scope = getEffectiveEntityScope(entity, tab.connId, tab.database, tab.driver);
        if (!scope.connId) return;
        const sqlText = await withTargetSession(scope.connId, scope.database, async (sid) => {
          const { data, error } = await apiClient.POST('/api/v1/schema/table/quick-sql', {
            body: {
              session_id: sid,
              schema: entity.schema || (!isExternalRefEntity(entity) ? tab.schema : '') || undefined,
              table: entity.table,
              template_kind: 'create',
            },
          });
          if (error || !data?.sql) {
            toast.error(`生成「${entity.table}」建表 DDL 失败`, extractApiError(error));
            return '';
          }
          return data.sql;
        });
        if (!sqlText) return;
        const ok = await safeCopyText(sqlText);
        if (ok) {
          toast.success(`已复制「${entity.table}」建表 DDL 到剪贴板`);
        } else {
          openTextOutputTab(`DDL · ${entity.table}.sql`, sqlText, 'sql');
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
      updated_at_ms?: number;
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
      const nextNotation: ERNotationMode = payload.options?.notation === 'crowsfoot' ? 'crowsfoot' : 'arrow';
      const nextHideLegend = Boolean(payload.options?.hideLegend);
      const multiSchema = computeMultiSchema(payload.nodes);
      const defaultW = nextShowComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;

      const flowNodes: TableFlowNode[] = payload.nodes.map((n) => {
        const effScope = getEffectiveEntityScope(
          n.entity,
          rec.conn_id || tab.connId,
          rec.database || tab.database,
          rec.driver || tab.driver,
        );
        return {
          id: n.id,
          type: 'tableEntity',
          position: n.position ?? { x: 40, y: 40 },
          style: { width: n.width && n.width >= 200 ? n.width : defaultW },
          deletable: true,
          data: {
            entity: n.entity,
            highlighted: false,
            showComments: nextShowComments,
            showSchemaBadge: multiSchema,
            collapsed: Boolean(n.collapsed),
            compactColumns: nextCompactColumns,
            accentColor: n.accentColor,
            primaryConnId: rec.conn_id || tab.connId,
            linkedCols: [],
            activeEdgeCols: [],
            canQuickOpen: Boolean(effScope.connId) && !n.entity?.is_draft,
            handlersRef: nodeHandlersRef,
          },
        };
      });
      const annotationNodes: ERAnnotationNode[] = (payload.annotations ?? []).map((item) =>
        restoreAnnotationNode(item),
      );
      const flowEdges: ERFlowEdge[] = (payload.edges ?? []).map((e) => decorateFlowEdge(e));

      setShowComments(nextShowComments);
      setHideIsolated(nextHideIsolated);
      setCompactColumns(nextCompactColumns);
      setEdgeLabelMode(nextEdgeLabelMode);
      setNotation(nextNotation);
      setHideLegend(nextHideLegend);
      setNodes([...annotationNodes.filter((a) => a.type === 'groupZone'), ...flowNodes, ...annotationNodes.filter((a) => a.type !== 'groupZone')]);
      setEdges(flowEdges);
      setSavedMeta({
        id: rec.id,
        name: rec.name,
        description: rec.description || '',
        updatedAtMs: rec.updated_at_ms ?? Date.now(),
      });
      setExternalUpdateMs(null);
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
      const multiSchema = computeMultiSchema(data.nodes.map((entity) => ({ entity })));

      // 优先请求后端权威 ER 混合排版引擎计算分层与锚点，失败则回退本地紧凑网格
      const fallbackPos = quickFallbackGridPositions(data.nodes, true);
      let positionedMap = fallbackPos;
      let laidEdges = fkEdges;
      if (data.nodes.length > 0) {
        const draftPayload = {
          version: 1,
          nodes: data.nodes.map((entity) => ({
            id: entity.id,
            position: fallbackPos.get(entity.id) ?? { x: 40, y: 40 },
            width: DEFAULT_CARD_WIDTH_COMMENTS,
            collapsed: false,
            entity,
          })),
          edges: fkEdges.map((e) => ({
            id: e.id,
            source: e.source,
            target: e.target,
            sourceHandle: e.sourceHandle ?? undefined,
            targetHandle: e.targetHandle ?? undefined,
            data: e.data ?? { origin: 'fk' },
          })),
          options: {
            showComments: true,
            hideIsolated: false,
            compactColumns: false,
            edgeLabelMode: 'compact',
          },
        };
        const layoutResp = await apiClient.POST('/api/v1/schema/er/layout', {
          body: { mode: 'auto', payload: draftPayload as never },
        });
        if (!layoutResp.error && layoutResp.data?.payload) {
          positionedMap = new Map(
            (layoutResp.data.payload.nodes ?? []).map((n) => [n.id, { x: n.position.x, y: n.position.y }]),
          );
          const handleMap = new Map(
            (layoutResp.data.payload.edges ?? []).map((e) => [
              e.id,
              { sourceHandle: e.sourceHandle ?? undefined, targetHandle: e.targetHandle ?? undefined },
            ]),
          );
          laidEdges = fkEdges.map((e) => {
            const h = handleMap.get(e.id);
            return h ? { ...e, sourceHandle: h.sourceHandle, targetHandle: h.targetHandle } : e;
          });
        }
      }

      const flowNodes: TableFlowNode[] = data.nodes.map((entity) => ({
        id: entity.id,
        type: 'tableEntity',
        position: positionedMap.get(entity.id) ?? { x: 40, y: 40 },
        style: { width: DEFAULT_CARD_WIDTH_COMMENTS },
        deletable: true,
        data: {
          entity,
          highlighted: false,
          showComments: true,
          showSchemaBadge: multiSchema,
          collapsed: false,
          compactColumns: false,
          primaryConnId: tab.connId,
          linkedCols: [],
          activeEdgeCols: [],
          canQuickOpen: Boolean(tab.connId),
          handlersRef: nodeHandlersRef,
        },
      }));
      setNodes(flowNodes);
      setEdges(laidEdges);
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
      } else if (tab.connId && !tab.erStartBlank) {
        await loadFreshFromDB();
      } else {
        // 空白专题 ER 图或无连接的独立设计草案图：直接呈现干净画布，等待从左树拖表或起草
        setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
    // 仅在页签初始化或外部切换绑定 erDiagramId 时加载
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab.id, tab.erDiagramId]);

  /** 双通道无感热刷新（HTTP /mcp WS 推送 + 窗口焦点探测兼容 stdio 跨进程）：未编辑时自动平滑加载，有未保存改动时防覆盖提醒 */
  const checkExternalRevisionRef = useRef<() => Promise<void>>(async () => {});
  checkExternalRevisionRef.current = async () => {
    if (!savedMeta?.id) return;
    const { data, error } = await apiClient.GET('/api/v1/schema/er/saved/{diagram_id}', {
      params: { path: { diagram_id: savedMeta.id } },
    });
    if (error || !data) return;
    if (data.updated_at_ms > savedMeta.updatedAtMs) {
      if (!dirty) {
        applySavedRecord(data);
        toast.info(`ER 图「${data.name}」已自动同步外部更新`);
      } else {
        setExternalUpdateMs(data.updated_at_ms);
      }
    }
  };

  useEffect(() => {
    if (!savedMeta?.id) return;
    const onWSUpdated = (ev: Event) => {
      const detail = (ev as CustomEvent<{ diagram_id?: string; updated_at_ms?: number }>).detail;
      if (!detail || detail.diagram_id !== savedMeta.id) return;
      if (detail.updated_at_ms && detail.updated_at_ms <= savedMeta.updatedAtMs) return;
      void checkExternalRevisionRef.current();
    };
    const onFocusOrVisible = () => {
      if (document.visibilityState === 'hidden') return;
      void checkExternalRevisionRef.current();
    };
    window.addEventListener('dbstudio:er-updated', onWSUpdated);
    window.addEventListener('focus', onFocusOrVisible);
    document.addEventListener('visibilitychange', onFocusOrVisible);
    return () => {
      window.removeEventListener('dbstudio:er-updated', onWSUpdated);
      window.removeEventListener('focus', onFocusOrVisible);
      document.removeEventListener('visibilitychange', onFocusOrVisible);
    };
  }, [savedMeta?.id, savedMeta?.updatedAtMs]);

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

    setNodes((prev) => {
      let changed = false;
      const next = prev.map((n) => {
        if (!isTableNode(n)) return n;
        const nextHighlighted = matchesSearch(n.data.entity, q);
        const nextHidden = hideIsolated && edges.length > 0 && !connectedIds.has(n.id);
        const effScope = getEffectiveEntityScope(n.data.entity, tab.connId, tab.database, tab.driver);
        const hasVisibleTargetConn = Boolean(
          effScope.connId && (connById.has(effScope.connId) || effScope.connId === tab.connId && currentConn),
        );
        const nextCanQuickOpen = hasVisibleTargetConn && !n.data.entity.is_draft;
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
          n.data.primaryConnId === tab.connId &&
          n.data.canQuickOpen === nextCanQuickOpen &&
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
            primaryConnId: tab.connId,
            linkedCols: nextLinked,
            activeEdgeCols: nextActiveCols,
            canQuickOpen: nextCanQuickOpen,
          },
        };
      });
      return changed ? next : prev;
    });
  }, [search, showComments, hideIsolated, compactColumns, selectedEdgeId, currentConn, connById, tab.connId, tab.database, tab.driver, edges, nodes.length, setNodes]);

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

  /**
   * 增量回源刷新画布已有表结构（DB → 画布，绝不改库、绝不拉入无关表冲爆专题图）：
   * - 按 (effConnId, effDatabase) 分组逐表刷新画布上已有的实表与草稿表（支持跨库/跨连接外来表）；
   * - 草稿表在库中已存在时自动转正摘帽并重映射连线/分组 ID；
   * - 若某实表在库中已不存在（missing_in_db），绝不静默删节点，而是弹出保护框让用户选「转为离线草稿保留 / 保留快照 / 移出画布」。
   */
  const handleSyncFromDB = async () => {
    if (syncing) return;
    const curTableNodes = nodes.filter(isTableNode);
    const hasAnySource = Boolean(tab.connId) || curTableNodes.some((n) => Boolean(n.data.entity.source_conn_id));
    if (!hasAnySource) {
      toast.warning('该 ER 图未关联数据库连接，无法从库刷新结构');
      return;
    }
    if (curTableNodes.length === 0) {
      toast.info('当前画布尚无表节点，可直接从左侧对象树拖拽表进入画布');
      return;
    }
    setSyncing(true);
    try {
      // 按实际来源 (connId::database) 分组，仅刷新画布上已有表
      const groups = new Map<
        string,
        {
          connId: string;
          database: string;
          isExternalGroup: boolean;
          nodes: TableFlowNode[];
        }
      >();
      for (const n of curTableNodes) {
        const sc = getEffectiveEntityScope(n.data.entity, tab.connId, tab.database, tab.driver);
        if (!sc.connId) continue;
        const gk = `${sc.connId}::${sc.database}`;
        let g = groups.get(gk);
        if (!g) {
          g = {
            connId: sc.connId,
            database: sc.database,
            isExternalGroup: !isSamePrimaryScope(tab.connId, tab.database, sc.connId, sc.database),
            nodes: [],
          };
          groups.set(gk, g);
        }
        g.nodes.push(n);
      }

      const refreshedByOldId = new Map<string, ERNode>();
      const missingCandidates: MissingTableResolutionItem[] = [];
      let skippedExtCount = 0;

      for (const g of groups.values()) {
        // 检查外部连接是否在当前用户可见连接列表中
        if (g.isExternalGroup && !connById.has(g.connId)) {
          skippedExtCount += g.nodes.length;
          continue;
        }
        const okGroup = await withTargetSession(g.connId, g.database, async (sid) => {
          for (const tn of g.nodes) {
            const ent = tn.data.entity;
            const sch = ent.schema || (!isExternalRefEntity(ent) ? tab.schema : '') || '';
            let tsRes = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
              params: {
                path: { session_id: sid, table: ent.table },
                query: { schema: sch || undefined },
              },
            });
            if ((tsRes.error || !tsRes.data) && sch) {
              tsRes = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
                params: { path: { session_id: sid, table: ent.table } },
              });
            }
            if (tsRes.data) {
              const extMeta = isExternalRefEntity(ent)
                ? {
                    connId: ent.source_conn_id || g.connId,
                    connName: ent.source_conn_name || connById.get(g.connId)?.name || g.connId,
                    driver: ent.source_driver || connById.get(g.connId)?.driver || tab.driver,
                    database: ent.source_database || g.database,
                  }
                : null;
              refreshedByOldId.set(tn.id, tableSchemaToERNode(tsRes.data, extMeta));
            } else if (!ent.is_draft) {
              const customEdgeCount = edges.filter(
                (e) =>
                  (e.data?.origin === 'custom' || e.data?.origin === 'annotation') &&
                  (e.source === tn.id || e.target === tn.id),
              ).length;
              missingCandidates.push({
                nodeId: tn.id,
                tableName: ent.table,
                schema: ent.schema || '',
                sourceLabel: formatEntitySourceBadge(ent, tab.connId),
                customEdgeCount,
              });
            }
          }
          return true;
        });
        if (!okGroup && g.isExternalGroup) {
          skippedExtCount += g.nodes.length;
        }
      }

      const curAnnotations = nodes.filter(isAnnotationNode);
      const idRemap = new Map<string, string>();
      let updatedReal = 0;
      let promotedDraft = 0;
      let keptDraft = 0;

      const nextTableNodes: TableFlowNode[] = curTableNodes.map((tn) => {
        const fresh = refreshedByOldId.get(tn.id);
        if (fresh) {
          if (tn.data.entity.is_draft) promotedDraft++;
          else updatedReal++;
          if (fresh.id !== tn.id) idRemap.set(tn.id, fresh.id);
          const effSc = getEffectiveEntityScope(fresh, tab.connId, tab.database, tab.driver);
          return {
            ...tn,
            id: fresh.id,
            deletable: true,
            data: {
              ...tn.data,
              entity: fresh,
              primaryConnId: tab.connId,
              canQuickOpen: Boolean(effSc.connId && connById.has(effSc.connId)),
            },
          };
        }
        if (tn.data.entity.is_draft) {
          keptDraft++;
        }
        return tn;
      });

      const multiSchema = computeMultiSchema(nextTableNodes.map((n) => ({ entity: n.data.entity })));
      const finalTableNodes = nextTableNodes.map((n) => ({
        ...n,
        data: { ...n.data, showSchemaBadge: multiSchema },
      }));

      // 重映射草稿转正后节点 ID 变化的分组 members 与自定义/批注连线
      const nextAnnotations = curAnnotations.map((a) => {
        if (a.type === 'groupZone' && Array.isArray(a.data.members) && idRemap.size > 0) {
          return {
            ...a,
            data: {
              ...a.data,
              members: a.data.members.map((m) => idRemap.get(m) ?? m),
            },
          };
        }
        return a;
      });

      const preservedNonFkEdges = edges
        .filter((e) => e.data?.origin !== 'fk')
        .map((e) => ({
          ...e,
          source: idRemap.get(e.source) ?? e.source,
          target: idRemap.get(e.target) ?? e.target,
        }));

      // 基于最新 ERNode.foreign_keys 内存重算全部同源物理外键蓝线
      const freshFkEdges = stitchPhysicalFKEdgesForCanvas(
        finalTableNodes,
        tab.connId,
        tab.database,
        tab.driver,
        [],
      );

      setNodes([
        ...nextAnnotations.filter((a) => a.type === 'groupZone'),
        ...finalTableNodes,
        ...nextAnnotations.filter((a) => a.type !== 'groupZone'),
      ]);
      setEdges([...freshFkEdges, ...preservedNonFkEdges]);
      setDirty(true);

      const parts = [`更新 ${updatedReal} 张实表`];
      if (promotedDraft > 0) parts.push(`转正 ${promotedDraft} 张草稿表`);
      if (keptDraft > 0) parts.push(`保留 ${keptDraft} 张未建草稿表`);
      if (skippedExtCount > 0) parts.push(`跳过 ${skippedExtCount} 张离线/无权外来表`);
      toast.success(`已从库刷新画布已有表（${parts.join(' · ')}）`);

      if (missingCandidates.length > 0) {
        setMissingProtectItems(missingCandidates);
        setMissingProtectOpen(true);
      }
    } finally {
      setSyncing(false);
    }
  };

  /** 应用「从库刷新保护弹窗」中用户对库中已不存在表的处置方案 */
  const handleResolveMissingTables = (
    actions: Record<string, 'convert_draft' | 'keep_snapshot' | 'remove'>,
  ) => {
    const removeIds = new Set<string>();
    const convertDraftIds = new Set<string>();
    for (const [id, act] of Object.entries(actions)) {
      if (act === 'remove') removeIds.add(id);
      else if (act === 'convert_draft') convertDraftIds.add(id);
    }
    setNodes((prev) =>
      prev
        .filter((n) => !removeIds.has(n.id))
        .map((n) => {
          if (isTableNode(n) && convertDraftIds.has(n.id)) {
            return {
              ...n,
              data: {
                ...n.data,
                entity: {
                  ...n.data.entity,
                  is_draft: true,
                  source_conn_id: undefined,
                  source_conn_name: undefined,
                  source_driver: undefined,
                  source_database: undefined,
                },
                canQuickOpen: false,
              },
            };
          }
          if (n.type === 'groupZone' && Array.isArray(n.data.members) && removeIds.size > 0) {
            return {
              ...n,
              data: {
                ...n.data,
                members: n.data.members.filter((m) => !removeIds.has(m)),
              },
            };
          }
          return n;
        }),
    );
    if (removeIds.size > 0) {
      setEdges((prev) => prev.filter((e) => !removeIds.has(e.source) && !removeIds.has(e.target)));
    }
    setMissingProtectOpen(false);
    setMissingProtectItems([]);
    setDirty(true);
    toast.success(
      `已处理缺失表：转为草稿 ${convertDraftIds.size} 张 · 移出画布 ${removeIds.size} 张`,
    );
  };

  /** 异步获取某库/模式的全部物理外键边（供发现入向关联子表，带 800ms 超时熔断降级与会话缓存） */
  const fetchInboundForeignKeysWithTimeout = useCallback(
    async (connId: string, database: string, schema: string): Promise<ForeignKeyEdge[]> => {
      const cacheKey = `${catalogRefreshNonce}::${connId}::${database}::${schema}`;
      const cached = inboundFkCacheRef.current.get(cacheKey);
      if (cached) return cached;

      const fetchTask = (async (): Promise<ForeignKeyEdge[]> => {
        const res = await withTargetSession(connId, database, async (sid) => {
          const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/foreign-keys', {
            params: {
              path: { session_id: sid },
              query: { schema: schema || undefined },
            },
          });
          if (error || !data) return [] as ForeignKeyEdge[];
          return data.edges ?? [];
        });
        const edgesList = res ?? [];
        inboundFkCacheRef.current.set(cacheKey, edgesList);
        return edgesList;
      })();

      const timeoutTask = new Promise<ForeignKeyEdge[]>((resolve) => {
        window.setTimeout(() => resolve([]), 800);
      });
      return Promise.race([fetchTask, timeoutTask]);
    },
    [catalogRefreshNonce, withTargetSession],
  );

  /** 将已自省出的一批表实体追加到画布，自动双向缝合物理外键蓝线并返回最终合并后的表节点数组 */
  const appendEntitiesToCanvas = useCallback(
    (
      items: Array<{ entity: ERNode; position: { x: number; y: number } }>,
      effectivePrimaryConnId: string,
      effectivePrimaryDb: string,
      effectivePrimaryDriver: string,
    ): TableFlowNode[] => {
      const defaultW = showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;
      const existingTableNodes = nodes.filter(isTableNode);
      const existingIds = new Set(existingTableNodes.map((n) => n.id.toLowerCase()));
      const newFlowNodes: TableFlowNode[] = [];

      for (const item of items) {
        if (existingIds.has(item.entity.id.toLowerCase())) continue;
        existingIds.add(item.entity.id.toLowerCase());
        const effSc = getEffectiveEntityScope(
          item.entity,
          effectivePrimaryConnId,
          effectivePrimaryDb,
          effectivePrimaryDriver,
        );
        newFlowNodes.push({
          id: item.entity.id,
          type: 'tableEntity',
          position: item.position,
          style: { width: defaultW },
          deletable: true,
          selected: items.length === 1,
          data: {
            entity: item.entity,
            highlighted: false,
            showComments,
            showSchemaBadge: false,
            collapsed: false,
            compactColumns,
            primaryConnId: effectivePrimaryConnId,
            linkedCols: [],
            activeEdgeCols: [],
            canQuickOpen: Boolean(effSc.connId && connById.has(effSc.connId)),
            handlersRef: nodeHandlersRef,
          },
        });
      }
      if (newFlowNodes.length === 0) return existingTableNodes;

      const allTableNodes = [...existingTableNodes, ...newFlowNodes];
      const multiSchema = computeMultiSchema(allTableNodes.map((n) => ({ entity: n.data.entity })));

      setNodes((prev) => {
        const updatedPrev = prev.map((n) => {
          const base = items.length === 1 && n.selected ? { ...n, selected: false } : n;
          return isTableNode(base)
            ? {
                ...base,
                data: {
                  ...base.data,
                  showSchemaBadge: multiSchema,
                  primaryConnId: effectivePrimaryConnId,
                },
              }
            : base;
        });
        const annotatedNew = newFlowNodes.map((n) => ({
          ...n,
          data: { ...n.data, showSchemaBadge: multiSchema },
        }));
        return [...updatedPrev, ...annotatedNew];
      });

      const stitchedFks = stitchPhysicalFKEdgesForCanvas(
        allTableNodes,
        effectivePrimaryConnId,
        effectivePrimaryDb,
        effectivePrimaryDriver,
        edges,
      );
      if (stitchedFks.length > 0) {
        setEdges((prev) => [...prev, ...stitchedFks]);
      }
      setDirty(true);
      return allTableNodes;
    },
    [compactColumns, connById, edges, nodes, setEdges, setNodes, showComments],
  );

  /** 处理从左侧树拖拽单张表/分区子表到 ER 画布（含空白图自动吸附、去重居中定位、双向外键缝合与非阻塞关联表发现） */
  const handleDropTreeTable = async (
    payload: TreeObjectDragPayload,
    dropPos: { x: number; y: number },
  ) => {
    if (droppingTable) return;
    const srcConn = connById.get(payload.connId);
    const srcConnName = srcConn?.name || payload.connId;
    const srcDriver = payload.driver || srcConn?.driver || tab.driver;
    const srcDb = payload.database || '';
    const srcSchema = payload.schema || '';
    const tblName = payload.name.trim();
    if (!tblName || !payload.connId) return;

    const existingTables = nodes.filter(isTableNode);
    // 空白独立设计图首次拖入实表时，自动吸附该表的连接/库/模式作为主作用域
    let effPrimaryConnId = tab.connId;
    let effPrimaryDb = tab.database;
    let effPrimaryDriver = tab.driver;
    let autoBound = false;
    if (!tab.connId && existingTables.length === 0) {
      effPrimaryConnId = payload.connId;
      effPrimaryDb = srcDb;
      effPrimaryDriver = srcDriver;
      autoBound = true;
      updateTab(tab.id, {
        connId: payload.connId,
        connName: srcConnName,
        driver: srcDriver,
        database: srcDb,
        schema: srcSchema,
        erStartBlank: false,
      });
    }

    const isExternal = !isSamePrimaryScope(effPrimaryConnId, effPrimaryDb, payload.connId, srcDb);
    const expectedId = isExternal
      ? makeExternalTableNodeId(payload.connId, srcDb, srcSchema, tblName)
      : makeLocalTableNodeId(srcSchema, tblName);

    // 防重复拖入：若已在画布中则平滑平移居中 + 选中高亮，绝不重复创建
    const dupNode = existingTables.find(
      (n) =>
        n.id.toLowerCase() === expectedId.toLowerCase() ||
        (!isExternal &&
          !isExternalRefEntity(n.data.entity) &&
          n.data.entity.table.toLowerCase() === tblName.toLowerCase() &&
          (n.data.entity.schema || '').toLowerCase() === srcSchema.toLowerCase()),
    );
    if (dupNode) {
      setNodes((prev) => prev.map((n) => ({ ...n, selected: n.id === dupNode.id })));
      setSelectedEdgeId(null);
      setSelectedAnnotationId(null);
      const rf = rfInstanceRef.current;
      if (rf) {
        const w = getNodeActualWidth(dupNode, showComments);
        const h = getTableNodeApproxHeight(dupNode, showComments);
        void rf.setCenter(dupNode.position.x + w / 2, dupNode.position.y + h / 2, {
          zoom: Math.max(rf.getZoom(), 0.9),
          duration: 320,
        });
      }
      toast.info(`表「${tblName}」已在当前画布中，已为您居中定位`);
      return;
    }

    setDroppingTable(true);
    try {
      const ts = await withTargetSession(payload.connId, srcDb, async (sid) => {
        const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
          params: {
            path: { session_id: sid, table: tblName },
            query: { schema: srcSchema || undefined },
          },
        });
        if (error || !data) {
          toast.error(`读取表「${tblName}」结构失败`, extractApiError(error));
          return null;
        }
        return data;
      });
      if (!ts) return;

      const entity = tableSchemaToERNode(
        ts,
        isExternal
          ? {
              connId: payload.connId,
              connName: srcConnName,
              driver: srcDriver,
              database: srcDb,
            }
          : null,
      );

      // 再次防止服务端归一化 schema 后与现有节点 ID 重复
      const dupAfter = existingTables.find((n) => n.id.toLowerCase() === entity.id.toLowerCase());
      if (dupAfter) {
        setNodes((prev) => prev.map((n) => ({ ...n, selected: n.id === dupAfter.id })));
        toast.info(`表「${entity.table}」已在当前画布中`);
        return;
      }

      const defaultW = showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;
      const placedPos =
        existingTables.length === 0
          ? { x: 120, y: 80 }
          : { x: Math.round(dropPos.x - defaultW / 2), y: Math.round(dropPos.y - 24) };

      const allAfter = appendEntitiesToCanvas(
        [{ entity, position: placedPos }],
        effPrimaryConnId,
        effPrimaryDb,
        effPrimaryDriver,
      );

      if (autoBound) {
        toast.success(
          `已将「${entity.table}」加入画布，并自动绑定主库 ${srcConnName}${srcDb ? ` / ${srcDb}` : ''}`,
        );
      } else if (isExternal) {
        toast.success(
          `已跨库引入外部引用表「${entity.table}」（来源：${formatEntitySourceBadge(entity, effPrimaryConnId)}）`,
        );
      } else {
        toast.success(`已将表「${entity.table}」加入画布`);
      }

      // 立即用 0 开销出向 FK 生成非阻塞关联表发现条
      const outCandidates = collectRelatedTablesForDroppedNode(
        entity,
        allAfter,
        null,
        effPrimaryConnId,
        effPrimaryDb,
        effPrimaryDriver,
      );
      if (outCandidates.length > 0) {
        setRelatedSuggestion({
          anchorNodeId: entity.id,
          anchorTable: entity.table,
          connId: payload.connId,
          connName: srcConnName,
          driver: srcDriver,
          database: srcDb,
          isExternal,
          candidates: outCandidates,
        });
      } else {
        setRelatedSuggestion(null);
      }

      // 后台 800ms 熔断异步拉取入向 FK 缓存，命中后平滑补充引用当前表的 1 跳子表
      void (async () => {
        const inboundEdges = await fetchInboundForeignKeysWithTimeout(
          payload.connId,
          srcDb,
          entity.schema || srcSchema,
        );
        if (inboundEdges.length === 0) return;
        const merged = collectRelatedTablesForDroppedNode(
          entity,
          allAfter,
          inboundEdges,
          effPrimaryConnId,
          effPrimaryDb,
          effPrimaryDriver,
        );
        if (merged.length > outCandidates.length) {
          setRelatedSuggestion({
            anchorNodeId: entity.id,
            anchorTable: entity.table,
            connId: payload.connId,
            connName: srcConnName,
            driver: srcDriver,
            database: srcDb,
            isExternal,
            candidates: merged,
          });
        }
      })();
    } finally {
      setDroppingTable(false);
    }
  };

  /** 批量自省并追加指定表清单（供 Schema/库拖入与关联表带入共用） */
  const batchIntrospectAndAppend = async (params: {
    connId: string;
    connName: string;
    driver: string;
    database: string;
    targets: Array<{ schema: string; table: string; side?: 'left' | 'right' }>;
    anchorPos?: { x: number; y: number; width: number };
  }): Promise<number> => {
    const existingTables = nodes.filter(isTableNode);
    let effPrimaryConnId = tab.connId;
    let effPrimaryDb = tab.database;
    let effPrimaryDriver = tab.driver;
    if (!tab.connId && existingTables.length === 0 && params.targets.length > 0) {
      effPrimaryConnId = params.connId;
      effPrimaryDb = params.database;
      effPrimaryDriver = params.driver;
      updateTab(tab.id, {
        connId: params.connId,
        connName: params.connName,
        driver: params.driver,
        database: params.database,
        schema: params.targets[0]?.schema || '',
        erStartBlank: false,
      });
    }
    const isExternal = !isSamePrimaryScope(effPrimaryConnId, effPrimaryDb, params.connId, params.database);
    const defaultW = showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;

    const fetched = await withTargetSession(params.connId, params.database, async (sid) => {
      const list: Array<{ entity: ERNode; side?: 'left' | 'right' }> = [];
      for (const item of params.targets) {
        const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
          params: {
            path: { session_id: sid, table: item.table },
            query: { schema: item.schema || undefined },
          },
        });
        if (!error && data) {
          list.push({
            entity: tableSchemaToERNode(
              data,
              isExternal
                ? {
                    connId: params.connId,
                    connName: params.connName,
                    driver: params.driver,
                    database: params.database,
                  }
                : null,
            ),
            side: item.side,
          });
        }
      }
      return list;
    });

    if (!fetched || fetched.length === 0) return 0;

    // 相对排版不乱跳：若有锚点表，主表排左侧、子表排右侧；否则在右侧空位分列网格排布
    let leftY = params.anchorPos ? params.anchorPos.y : 48;
    let rightY = params.anchorPos ? params.anchorPos.y : 48;
    let maxRightX = 60;
    for (const n of existingTables) {
      maxRightX = Math.max(maxRightX, n.position.x + getNodeActualWidth(n, showComments) + 72);
    }

    const toAppend: Array<{ entity: ERNode; position: { x: number; y: number } }> = [];
    fetched.forEach((f, idx) => {
      const estH = 44 + f.entity.columns.length * (showComments ? 32 : 24) + 36;
      if (params.anchorPos && f.side === 'left') {
        toAppend.push({
          entity: f.entity,
          position: { x: Math.round(params.anchorPos.x - defaultW - 88), y: Math.round(leftY) },
        });
        leftY += estH;
      } else if (params.anchorPos && f.side === 'right') {
        toAppend.push({
          entity: f.entity,
          position: {
            x: Math.round(params.anchorPos.x + params.anchorPos.width + 88),
            y: Math.round(rightY),
          },
        });
        rightY += estH;
      } else {
        const col = idx % 3;
        const row = Math.floor(idx / 3);
        toAppend.push({
          entity: f.entity,
          position: {
            x: Math.round(maxRightX + col * (defaultW + 64)),
            y: Math.round(48 + row * 280),
          },
        });
      }
    });

    appendEntitiesToCanvas(toAppend, effPrimaryConnId, effPrimaryDb, effPrimaryDriver);
    return toAppend.length;
  };

  /** 点击非阻塞关联浮条一键/勾选带入 1 跳关联表（严格 1 跳，不触发新一轮连锁浮条） */
  const handleBringRelatedTables = async (selected: RelatedTableCandidate[]) => {
    if (!relatedSuggestion || selected.length === 0 || bringingRelated) return;
    setBringingRelated(true);
    try {
      const anchorNode = nodes.find((n) => n.id === relatedSuggestion.anchorNodeId && isTableNode(n));
      const anchorPos =
        anchorNode && isTableNode(anchorNode)
          ? {
              x: anchorNode.position.x,
              y: anchorNode.position.y,
              width: getNodeActualWidth(anchorNode, showComments),
            }
          : undefined;
      const addedCount = await batchIntrospectAndAppend({
        connId: relatedSuggestion.connId,
        connName: relatedSuggestion.connName,
        driver: relatedSuggestion.driver,
        database: relatedSuggestion.database,
        targets: selected.map((c) => ({
          schema: c.schema,
          table: c.table,
          side: c.direction === 'parent' ? 'left' : 'right',
        })),
        anchorPos,
      });
      setRelatedSuggestion(null);
      if (addedCount > 0) {
        toast.success(`已带入 ${addedCount} 张 1 跳关联表并自动接通物理外键`);
      }
    } finally {
      setBringingRelated(false);
    }
  };

  /** 处理从左侧树拖拽整个 Schema / 数据库节点到画布（<=20 表直接导入，>20 表弹出挑表防大库卡死） */
  const handleDropTreeContainer = async (payload: TreeObjectDragPayload) => {
    if (droppingTable) return;
    const srcConn = connById.get(payload.connId);
    const srcConnName = srcConn?.name || payload.connId;
    const srcDriver = payload.driver || srcConn?.driver || tab.driver;
    const srcDb = payload.database || '';
    const srcSchema = payload.kind === 'schema' ? payload.schema || payload.name : payload.schema || '';

    setDroppingTable(true);
    try {
      const rawTables = await withTargetSession(payload.connId, srcDb, async (sid) => {
        const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables', {
          params: {
            path: { session_id: sid },
            query: { schema: srcSchema || undefined },
          },
        });
        if (error || !data) {
          toast.error('读取目标表清单失败', extractApiError(error));
          return null;
        }
        return (data.tables ?? [])
          .filter((t) => t.kind === 'table' && !t.parent_table)
          .map((t) => t.name);
      });
      if (!rawTables) return;

      const existingIds = new Set(nodes.filter(isTableNode).map((n) => n.id.toLowerCase()));
      const isExt = Boolean(tab.connId) && !isSamePrimaryScope(tab.connId, tab.database, payload.connId, srcDb);
      const pendingNames = rawTables.filter((name) => {
        const id = isExt
          ? makeExternalTableNodeId(payload.connId, srcDb, srcSchema, name)
          : makeLocalTableNodeId(srcSchema, name);
        return !existingIds.has(id.toLowerCase());
      });

      if (pendingNames.length === 0) {
        toast.info('该节点下的物理表均已在当前画布中');
        return;
      }

      if (pendingNames.length <= 20) {
        const added = await batchIntrospectAndAppend({
          connId: payload.connId,
          connName: srcConnName,
          driver: srcDriver,
          database: srcDb,
          targets: pendingNames.map((name) => ({ schema: srcSchema, table: name })),
        });
        if (added > 0) {
          toast.success(`已从「${srcSchema || srcDb}」批量带入 ${added} 张表`);
        }
      } else {
        setDropPickModal({
          open: true,
          connId: payload.connId,
          connName: srcConnName,
          driver: srcDriver,
          database: srcDb,
          schema: srcSchema,
          tables: pendingNames,
          selected: new Set(pendingNames.slice(0, 10)),
          importing: false,
        });
      }
    } finally {
      setDroppingTable(false);
    }
  };

  const handleConfirmDropPickedTables = async () => {
    if (dropPickModal.selected.size === 0 || dropPickModal.importing) return;
    setDropPickModal((prev) => ({ ...prev, importing: true }));
    try {
      const added = await batchIntrospectAndAppend({
        connId: dropPickModal.connId,
        connName: dropPickModal.connName,
        driver: dropPickModal.driver,
        database: dropPickModal.database,
        targets: Array.from(dropPickModal.selected).map((name) => ({
          schema: dropPickModal.schema,
          table: name,
        })),
      });
      setDropPickModal((prev) => ({ ...prev, open: false, importing: false }));
      if (added > 0) {
        toast.success(`已批量带入 ${added} 张表到当前 ER 图`);
      }
    } finally {
      setDropPickModal((prev) => ({ ...prev, importing: false }));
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

  /** 计算渲染期边列表：自动错峰、注入线标模式与页签隔离的箭头/鸦足 Marker */
  const renderedEdges = useMemo(() => {
    const groups = new Map<string, string[]>();
    const entityById = new Map<string, ERNode>();
    for (const n of nodes) {
      if (isTableNode(n)) entityById.set(n.id, n.data.entity);
    }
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
      const markers = resolveEdgeMarkerIds(e, tab.id, notation, entityById.get(e.source));
      return {
        ...e,
        type: 'erRelation',
        selected: isSel,
        animated: e.data?.origin === 'annotation' && Boolean(e.data.animated),
        markerStart: markers.markerStart,
        markerEnd: markers.markerEnd,
        zIndex: isSel ? 1000 : undefined,
        data: {
          ...(e.data ?? { origin: 'custom' }),
          labelMode: edgeLabelMode,
          notation,
          pairIndex,
          pairCount,
          handlersRef: edgeHandlersRef,
        },
      } as ERFlowEdge;
    });
  }, [edges, edgeLabelMode, notation, nodes, selectedEdgeId, tab.id]);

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

  /** 基于当前选中连线按目标方言生成规范 JOIN SQL（同连接跨库自动补齐库名前缀，跨连接输出参考 SQL） */
  const handleGenerateJoinSQL = (edge: ERFlowEdge) => {
    const srcNode = nodes.find((n) => n.id === edge.source);
    const tgtNode = nodes.find((n) => n.id === edge.target);
    const srcEntity = isTableNode(srcNode) ? srcNode.data.entity : null;
    const tgtEntity = isTableNode(tgtNode) ? tgtNode.data.entity : null;
    if (!srcEntity || !tgtEntity) return;

    const srcScope = getEffectiveEntityScope(srcEntity, tab.connId, tab.database, tab.driver);
    const tgtScope = getEffectiveEntityScope(tgtEntity, tab.connId, tab.database, tab.driver);
    const isCrossConn = Boolean(
      srcScope.connId && tgtScope.connId && srcScope.connId.toLowerCase() !== tgtScope.connId.toLowerCase(),
    );
    const isCrossDb = Boolean(
      srcScope.database &&
        tgtScope.database &&
        srcScope.database.toLowerCase() !== tgtScope.database.toLowerCase(),
    );

    const effDriver = srcScope.driver || tab.driver;
    const spec = dialectsQuery.data?.find((d) => d.id === effDriver) ?? null;
    const qInfo = resolveQuoteDialectInfo(effDriver, null, spec);
    const q = (ident: string) => quoteIdentifierAuto(ident, qInfo);
    const fmtTable = (ent: ERNode, sc: { database: string }) => {
      if (isCrossDb && sc.database) {
        if (qInfo.supportsSchema && ent.schema) {
          return `${q(sc.database)}.${q(ent.schema)}.${q(ent.table)}`;
        }
        return `${q(sc.database)}.${q(ent.table)}`;
      }
      return qInfo.supportsSchema && ent.schema ? `${q(ent.schema)}.${q(ent.table)}` : q(ent.table);
    };

    const pairs = getEdgeColumnPairs(edge.data).filter((p) => p.sourceColumn && p.targetColumn);
    const onClauses =
      pairs.length > 0
        ? pairs.map((p) => `t1.${q(p.sourceColumn)} = t2.${q(p.targetColumn)}`).join('\n   AND ')
        : '/* 请补充关联条件 */ 1 = 1';
    const isMSSQL = effDriver.toLowerCase() === 'sqlserver';
    const crossConnComment = isCrossConn
      ? `-- 注意：此连线跨越不同数据库连接（${srcScope.connId}/${srcScope.database} ↔ ${tgtScope.connId}/${tgtScope.database}），以下为跨库关联参考 SQL\n`
      : '';
    const sql =
      crossConnComment +
      (isMSSQL
        ? `SELECT TOP 200 t1.*, t2.*\nFROM ${fmtTable(srcEntity, srcScope)} AS t1\nINNER JOIN ${fmtTable(tgtEntity, tgtScope)} AS t2\n    ON ${onClauses};`
        : `SELECT t1.*, t2.*\nFROM ${fmtTable(srcEntity, srcScope)} AS t1\nINNER JOIN ${fmtTable(tgtEntity, tgtScope)} AS t2\n    ON ${onClauses}\nLIMIT 200;`);

    const targetConn = connById.get(srcScope.connId) ?? currentConn;
    if (!isCrossConn && targetConn) {
      openNewQueryTab(targetConn, srcScope.database || tab.database, srcEntity.schema || tab.schema, sql);
      toast.success(isCrossDb ? '已在新查询页签生成跨库 JOIN SQL' : '已在新查询页签生成 JOIN SQL');
    } else {
      openTextOutputTab(`JOIN · ${srcEntity.table}_${tgtEntity.table}`, sql, 'sql');
      toast.success(isCrossConn ? '已在参考 SQL 页签生成跨连接 JOIN 模板' : '已在 SQL 预览页签生成 JOIN SQL');
    }
  };

  /** 通过后端 47 方言权威 DdlEmitter 为单条连线生成添加物理外键 DDL（兼容 SQLite 整表重建） */
  const fetchForeignKeyPreview = async (params: {
    sourceSchema: string;
    sourceTable: string;
    targetSchema: string;
    targetTable: string;
    pairs: ColumnPair[];
    fkName: string;
    onDelete: string;
    onUpdate: string;
  }) => {
    const sid = await ensureTabSession(tab.id);
    if (!sid) {
      return { statements: [] as string[], warnings: [] as string[], requiresRebuild: false, error: '无法建立数据库会话' };
    }
    const { data, error } = await apiClient.POST('/api/v1/schema/er/fk/preview', {
      body: {
        session_id: sid,
        source_schema: params.sourceSchema || undefined,
        source_table: params.sourceTable,
        target_schema: params.targetSchema || undefined,
        target_table: params.targetTable,
        column_pairs: params.pairs.map((p) => ({
          sourceColumn: p.sourceColumn,
          targetColumn: p.targetColumn,
        })),
        fk_name: params.fkName || undefined,
        on_delete: params.onDelete !== 'NO ACTION' ? params.onDelete : undefined,
        on_update: params.onUpdate !== 'NO ACTION' ? params.onUpdate : undefined,
      },
    });
    if (error || !data) {
      return { statements: [] as string[], warnings: [] as string[], requiresRebuild: false, error: extractApiError(error) };
    }
    return {
      statements: data.statements ?? [],
      warnings: data.warnings ?? [],
      requiresRebuild: Boolean(data.requires_rebuild),
      error: '',
    };
  };

  /** 基于当前选中连线通过后端权威 DdlEmitter 复制物理外键 DDL */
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
    if (!tab.connId || srcEntity.is_draft || tgtEntity.is_draft) {
      if (savedMeta?.id) {
        await handleBackendExport('ddl');
        return;
      }
      toast.info('设计态草稿图请先点击「保存」，再用顶部「DDL」按钮经后端权威方言生成器导出建表与外键语句');
      return;
    }
    const fkName =
      edge.data?.fkName ||
      `fk_${srcEntity.table}_${pairs.map((p) => p.sourceColumn).join('_')}`.slice(0, 60);
    const preview = await fetchForeignKeyPreview({
      sourceSchema: srcEntity.schema || '',
      sourceTable: srcEntity.table,
      targetSchema: tgtEntity.schema || '',
      targetTable: tgtEntity.table,
      pairs,
      fkName,
      onDelete: edge.data?.onDelete || 'NO ACTION',
      onUpdate: edge.data?.onUpdate || 'NO ACTION',
    });
    if (preview.error || preview.statements.length === 0) {
      toast.error('生成外键 DDL 失败', preview.error || '当前表结构无新增外键语句');
      return;
    }
    const ddl = preview.statements.join(';\n\n') + ';';
    const ok = await safeCopyText(ddl);
    if (ok) {
      toast.success('已通过方言权威生成器复制外键 DDL 到剪贴板');
    } else {
      openTextOutputTab(`FK DDL · ${fkName}`, ddl, 'sql');
    }
  };

  /** 打开「从自定义连线一键创建真实物理外键」预览确认窗（走后端权威 DdlEmitter） */
  const openApplyForeignKeyModal = (edge: ERFlowEdge) => {
    if (edge.data?.origin !== 'custom') return;
    const srcNode = nodes.find((n) => n.id === edge.source);
    const tgtNode = nodes.find((n) => n.id === edge.target);
    const srcEntity = isTableNode(srcNode) ? srcNode.data.entity : null;
    const tgtEntity = isTableNode(tgtNode) ? tgtNode.data.entity : null;
    if (!srcEntity || !tgtEntity) return;
    if (!canHavePhysicalFKBetween(srcEntity, tgtEntity, tab.connId, tab.database, tab.driver)) {
      toast.warning('跨连接或跨库表之间不支持创建物理外键，请保留为业务弱关联（紫线）');
      return;
    }
    if (isExternalRefEntity(srcEntity) || isExternalRefEntity(tgtEntity)) {
      toast.warning('外部库只读引用表不支持在当前画布直接创建物理外键');
      return;
    }
    if (srcEntity.is_draft || tgtEntity.is_draft) {
      toast.warning('源表或目标表尚为设计态草稿表，请先建表落库后再创建物理外键');
      return;
    }
    const pairs = getEdgeColumnPairs(edge.data).filter((p) => p.sourceColumn && p.targetColumn);
    if (pairs.length === 0) {
      toast.warning('请先在下方字段映射中选择源列与目标列，再创建真实外键');
      return;
    }
    const fkName =
      edge.data?.fkName ||
      `fk_${srcEntity.table}_${pairs.map((p) => p.sourceColumn).join('_')}`.slice(0, 60);
    const nextModal = {
      open: true,
      edgeId: edge.id,
      fkName,
      sourceSchema: srcEntity.schema || '',
      sourceTable: srcEntity.table,
      targetSchema: tgtEntity.schema || '',
      targetTable: tgtEntity.table,
      pairs,
      onDelete: edge.data?.onDelete || 'NO ACTION',
      onUpdate: edge.data?.onUpdate || 'NO ACTION',
      previewStatements: [] as string[],
      previewWarnings: [] as string[],
      requiresRebuild: false,
      previewLoading: true,
      previewError: '',
    };
    setApplyFkModal(nextModal);
    void (async () => {
      const res = await fetchForeignKeyPreview(nextModal);
      setApplyFkModal((prev) => ({
        ...prev,
        previewStatements: res.statements,
        previewWarnings: res.warnings,
        requiresRebuild: res.requiresRebuild,
        previewLoading: false,
        previewError: res.error,
      }));
    })();
  };

  const refreshApplyFkPreview = (patch: Partial<Pick<typeof applyFkModal, 'fkName' | 'onDelete' | 'onUpdate'>>) => {
    setApplyFkModal((prev) => {
      const next = { ...prev, ...patch, previewLoading: true, previewError: '' };
      void (async () => {
        const res = await fetchForeignKeyPreview(next);
        setApplyFkModal((cur) => ({
          ...cur,
          previewStatements: res.statements,
          previewWarnings: res.warnings,
          requiresRebuild: res.requiresRebuild,
          previewLoading: false,
          previewError: res.error,
        }));
      })();
      return next;
    });
  };

  /** 执行物理外键创建并自动将自定义虚线升级为真实蓝色实线外键 */
  const handleConfirmApplyForeignKey = async () => {
    if (!applyFkModal.fkName.trim()) {
      toast.warning('请填写外键约束名');
      return;
    }
    if (applyFkModal.previewStatements.length === 0) {
      toast.warning('暂无可执行的 DDL 预览语句');
      return;
    }
    setApplyingFk(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const { error } = await apiClient.POST('/api/v1/schema/ddl/apply', {
        body: {
          session_id: sid,
          statements: applyFkModal.previewStatements,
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

  /** 序列化当前画布的统一助手（保存、后端排布与后端导出全部共用此单一源，彻底消灭前后端漂移） */
  const buildCurrentPayload = useCallback((): SavedERPayload => {
    return serializeCanvasToPayload(nodes, edges, {
      showComments,
      hideIsolated,
      compactColumns,
      edgeLabelMode,
      notation,
      hideLegend,
    });
  }, [compactColumns, edgeLabelMode, edges, hideIsolated, hideLegend, nodes, notation, showComments]);

  /** 离线新建 / 编辑 / 克隆草稿表确认回调 */
  const handleConfirmDraftTable = (result: DraftTableEditorResult) => {
    const { entity, accentColor } = result;
    const defaultW = showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;

    if (draftModal.mode === 'edit' && draftModal.editingNodeId) {
      const oldId = draftModal.editingNodeId;
      const newId = entity.id;
      setNodes((prev) => {
        const nextNodes = prev.map((n) => {
          if (n.id === oldId && isTableNode(n)) {
            return {
              ...n,
              id: newId,
              data: {
                ...n.data,
                entity,
                accentColor,
              },
            };
          }
          if (n.type === 'groupZone' && Array.isArray(n.data.members) && oldId !== newId) {
            return {
              ...n,
              data: {
                ...n.data,
                members: n.data.members.map((m) => (m === oldId ? newId : m)),
              },
            };
          }
          return n;
        });
        const multiSchema = computeMultiSchema(
          nextNodes.filter(isTableNode).map((t) => ({ entity: t.data.entity })),
        );
        return nextNodes.map((n) =>
          isTableNode(n) ? { ...n, data: { ...n.data, showSchemaBadge: multiSchema } } : n,
        );
      });
      if (oldId !== newId) {
        setEdges((prev) =>
          prev.map((e) => ({
            ...e,
            source: e.source === oldId ? newId : e.source,
            target: e.target === oldId ? newId : e.target,
          })),
        );
      }
      setDirty(true);
      toast.success(`已更新草稿表「${entity.table}」`);
      return;
    }

    // 新建或克隆草稿表：智能找右侧空位或画布中心放入
    let pos = { x: 120, y: 80 };
    if (draftModal.mode === 'clone' && draftModal.editingNodeId) {
      const src = nodes.find((n) => n.id === draftModal.editingNodeId && isTableNode(n));
      if (src && isTableNode(src)) {
        pos = {
          x: Math.round(src.position.x + getNodeActualWidth(src, showComments) + 64),
          y: Math.round(src.position.y),
        };
      }
    } else if (nodes.length > 0) {
      let maxRight = 40;
      for (const n of nodes) {
        if (isTableNode(n)) {
          maxRight = Math.max(maxRight, n.position.x + getNodeActualWidth(n, showComments) + 64);
        }
      }
      pos = { x: Math.round(maxRight), y: 48 };
    }

    const newNode: TableFlowNode = {
      id: entity.id,
      type: 'tableEntity',
      position: pos,
      style: { width: defaultW },
      deletable: true,
      selected: true,
      data: {
        entity,
        highlighted: false,
        showComments,
        showSchemaBadge: false,
        collapsed: false,
        compactColumns,
        accentColor,
        linkedCols: [],
        activeEdgeCols: [],
        canQuickOpen: false,
        handlersRef: nodeHandlersRef,
      },
    };

    setNodes((prev) => {
      const combined: ERCanvasNode[] = [
        ...prev.map((n) => (n.selected ? { ...n, selected: false } : n)),
        newNode,
      ];
      const multiSchema = computeMultiSchema(
        combined.filter(isTableNode).map((t) => ({ entity: t.data.entity })),
      );
      return combined.map((n) =>
        isTableNode(n) ? { ...n, data: { ...n.data, showSchemaBadge: multiSchema } } : n,
      );
    });
    setSelectedEdgeId(null);
    setSelectedAnnotationId(null);
    setDirty(true);
    toast.success(`已将草稿表「${entity.table}」加入画布`);
  };

  const handleSetTableAccent = (nodeId: string, accentColor?: TableAccentColorKey) => {
    setNodes((prev) =>
      prev.map((n) =>
        n.id === nodeId && isTableNode(n)
          ? { ...n, data: { ...n.data, accentColor } }
          : n,
      ),
    );
    setDirty(true);
  };

  const handleDeleteDraftTable = (nodeId: string) => {
    const target = nodes.find((n) => n.id === nodeId && isTableNode(n));
    if (!target || !isTableNode(target) || !target.data.entity.is_draft) return;
    setNodes((prev) => prev.filter((n) => n.id !== nodeId));
    setEdges((prev) => prev.filter((e) => e.source !== nodeId && e.target !== nodeId));
    setDirty(true);
    toast.success(`已移除草稿表「${target.data.entity.table}」`);
  };

  const handleAlignSelection = (op: ERAlignOperation) => {
    setNodes((prev) => alignOrDistributeCanvasNodes(prev, op, showComments));
    setDirty(true);
  };

  /** 调用后端权威 ER 混合排版引擎（自动分层 + 分组包框 + 最优锚点），彻底替代前端简陋网格 */
  const handleRelayout = async () => {
    const tblNodes = nodes.filter(isTableNode);
    if (tblNodes.length === 0 || relayouting) return;
    setRelayouting(true);
    try {
      const payload = buildCurrentPayload();
      const { data, error } = await apiClient.POST('/api/v1/schema/er/layout', {
        body: { mode: 'auto', payload: payload as never },
      });
      if (error || !data?.payload) {
        toast.error('后端自动排布失败', extractApiError(error));
        return;
      }
      const nextNodePos = new Map((data.payload.nodes ?? []).map((n) => [n.id, n.position]));
      const nextAnnoMap = new Map(
        (data.payload.annotations ?? []).map((a) => [a.id, a]),
      );
      const nextEdgeHandles = new Map(
        (data.payload.edges ?? []).map((e) => [
          e.id,
          { sourceHandle: e.sourceHandle ?? undefined, targetHandle: e.targetHandle ?? undefined },
        ]),
      );
      setNodes((prev) =>
        prev.map((n) => {
          if (isTableNode(n)) {
            const pos = nextNodePos.get(n.id);
            return pos ? { ...n, position: pos } : n;
          }
          const ann = nextAnnoMap.get(n.id);
          if (ann) {
            return {
              ...n,
              position: ann.position,
              style: {
                ...n.style,
                width: ann.width,
                height: ann.height,
              },
            } as ERCanvasNode;
          }
          return n;
        }),
      );
      setEdges((prev) =>
        prev.map((e) => {
          const h = nextEdgeHandles.get(e.id);
          return h ? { ...e, sourceHandle: h.sourceHandle, targetHandle: h.targetHandle } : e;
        }),
      );
      setDirty(true);
      toast.success('已完成后端智能分层排布');
    } finally {
      setRelayouting(false);
    }
  };

  /** 序列化当前画布（含业务分组框/泳道/枚举卡/色标/记法等全量字段）并发往后端 SQLite 持久化 */
  const persistDiagram = async (id: string | undefined, name: string, description: string) => {
    const tblNodes = nodes.filter(isTableNode);
    const payload = buildCurrentPayload();

    const { data, error } = await apiClient.POST('/api/v1/schema/er/saved', {
      body: {
        id: id || undefined,
        expected_updated_at_ms: id && savedMeta?.id === id ? savedMeta.updatedAtMs : undefined,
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
      const msg = extractApiError(error);
      if (msg.includes('CONFLICT') || msg.includes('已被其他会话修改')) {
        setExternalUpdateMs(Date.now());
        toast.warning('保存冲突：该 ER 图已被外部 Agent 或其他标签页更新', '请点击顶部提示条加载新版或选择「另存为」保留本地修改');
        return false;
      }
      toast.error('保存 ER 关系图失败', msg);
      return false;
    }

    setSavedMeta({
      id: data.id,
      name: data.name,
      description: data.description || '',
      updatedAtMs: data.updated_at_ms,
    });
    setExternalUpdateMs(null);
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
          deletable: true,
          data: {
            entity,
            highlighted: false,
            showComments,
            showSchemaBadge: true,
            collapsed: false,
            compactColumns,
            primaryConnId: tab.connId,
            linkedCols: [],
            activeEdgeCols: [],
            canQuickOpen: Boolean(currentConn),
            handlersRef: nodeHandlersRef,
          },
        });
        curY += 42 + entity.columns.length * (showComments ? 32 : 24) + 40;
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

  /** 调用后端唯一无状态渲染端点（POST /api/v1/schema/er/render），未保存与编辑中画布均可实时导出最新产物 */
  const renderViaBackend = async (opts: {
    format: 'svg' | 'mermaid' | 'ddl' | 'markdown';
    theme?: 'dark' | 'light';
    includeLegend?: boolean;
  }) => {
    const baseName = savedMeta?.name || tab.schema || tab.database || 'er_diagram';
    const payload = buildCurrentPayload();
    const { data, error } = await apiClient.POST('/api/v1/schema/er/render', {
      body: {
        name: baseName,
        description: savedMeta?.description || undefined,
        conn_name: tab.connName || undefined,
        database: tab.database || undefined,
        schema: tab.schema || undefined,
        driver: tab.driver || undefined,
        format: opts.format,
        target_dialect: tab.driver || undefined,
        ddl_scope: 'draft_only',
        theme: opts.theme,
        include_legend: opts.includeLegend,
        payload: payload as never,
      },
    });
    if (error || !data) {
      throw new Error(extractApiError(error));
    }
    return data;
  };

  const handleExportSVG = async (svgTheme: 'dark' | 'light') => {
    setExportMenuOpen(false);
    setExportingFormat(`svg-${svgTheme}`);
    try {
      const data = await renderViaBackend({
        format: 'svg',
        theme: svgTheme,
        includeLegend: exportIncludeLegend,
      });
      const suffix = svgTheme === 'light' ? '_light.svg' : '.svg';
      const filename = data.filename.replace(/\.svg$/i, '') + suffix;
      downloadTextFile(filename, data.content, 'image/svg+xml;charset=utf-8');
      toast.success(`已导出${svgTheme === 'light' ? '浅色文档版' : '暗色版'}矢量 SVG (${filename})`);
    } catch (err) {
      toast.error('导出矢量 SVG 失败', err instanceof Error ? err.message : String(err));
    } finally {
      setExportingFormat(null);
    }
  };

  const handleExportPNG = async (pngTheme: 'dark' | 'light', copyToClipboard = false) => {
    setExportMenuOpen(false);
    setExportingFormat(copyToClipboard ? 'png-clip' : `png-${pngTheme}`);
    try {
      const data = await renderViaBackend({
        format: 'svg',
        theme: pngTheme,
        includeLegend: exportIncludeLegend,
      });
      const bgFill = pngTheme === 'light' ? '#f8fafc' : '#0d1117';
      const raster = await rasterizeSVGToPNG(data.content, 2, bgFill);
      const base = data.filename.replace(/\.svg$/i, '');
      const filename = `${base}${pngTheme === 'light' ? '_light' : ''}_2x.png`;

      if (copyToClipboard) {
        const outcome = await copyPNGOrFallbackDownload(raster.blob, filename);
        if (outcome === 'copied') {
          toast.success(
            `已复制高清 PNG 到剪贴板（${raster.pixelWidth}×${raster.pixelHeight}）`,
            raster.downsampled ? `画布较大已自动按 ${raster.scaleUsed}x 安全缩放` : undefined,
          );
        } else {
          toast.info(`当前页面不支持图片剪贴板直贴，已自动下载 ${filename}`);
        }
      } else {
        triggerBlobDownload(raster.blob, filename);
        toast.success(
          `已导出高清 PNG (${filename})`,
          raster.downsampled ? `画布较大已自动按 ${raster.scaleUsed}x 安全缩放` : undefined,
        );
      }
    } catch (err) {
      toast.error('导出高清 PNG 失败', err instanceof Error ? err.message : String(err));
    } finally {
      setExportingFormat(null);
    }
  };

  /** 调用后端统一多格式导出引擎（Mermaid / 47 方言权威 DDL / 完整架构设计 Markdown，无需先保存） */
  const handleBackendExport = async (format: 'mermaid' | 'ddl' | 'markdown') => {
    setExportMenuOpen(false);
    setExportingFormat(format);
    try {
      const data = await renderViaBackend({ format });
      const tabFmt = format === 'ddl' ? 'sql' : 'md';
      openTextOutputTab(data.filename, data.content, tabFmt);
      toast.success(`已生成最新画布产物 ${data.filename}`);
    } catch (err) {
      toast.error('导出 ER 图失败', err instanceof Error ? err.message : String(err));
    } finally {
      setExportingFormat(null);
    }
  };

  /** 打开历史修订版本弹窗（查看最近 20 版并支持一键安全回滚） */
  const handleOpenRevisions = async () => {
    if (!savedMeta?.id) return;
    setRevisionsModalOpen(true);
    setLoadingRevisions(true);
    try {
      const { data, error } = await apiClient.GET('/api/v1/schema/er/saved/{diagram_id}/revisions', {
        params: { path: { diagram_id: savedMeta.id }, query: { limit: 20 } },
      });
      if (error || !data) {
        toast.error('读取历史修订失败', extractApiError(error));
        return;
      }
      setRevisionsList(data.items ?? []);
    } finally {
      setLoadingRevisions(false);
    }
  };

  const handleRollbackRevision = async (rev: ERDiagramRevisionSummary) => {
    if (!savedMeta?.id) return;
    const ok = await confirmAction({
      title: `回滚到历史版本 v${rev.revision_no}`,
      message: `将画布恢复至 v${rev.revision_no}（${rev.name}，${rev.node_count} 表 / ${rev.edge_count} 连线）？当前画布会自动留档为新修订，绝不丢数据。`,
      confirmText: '确认回滚',
    });
    if (!ok) return;
    setRollingBackId(rev.id);
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/saved/{diagram_id}/rollback', {
        params: { path: { diagram_id: savedMeta.id } },
        body: { revision_id: rev.id },
      });
      if (error || !data) {
        toast.error('回滚失败', extractApiError(error));
        return;
      }
      applySavedRecord(data);
      bumpERRefresh();
      setRevisionsModalOpen(false);
      toast.success(`已安全回滚至 v${rev.revision_no}`);
    } finally {
      setRollingBackId(null);
    }
  };

  /** 打开「落库同步 (DDL)」交互式勾选弹窗（画布 → DB）：已保存且有修改时先自动增量保存留档再做比对 */
  const handleRunDBDiff = async () => {
    if (!tab.connId) {
      toast.warning('该 ER 图尚未绑定数据库连接，无法执行落库同步');
      return;
    }
    if (!savedMeta?.id) {
      toast.info('请先点击「保存」为该 ER 图命名，即可开启落库同步并自动留存历史修订版本');
      void handleClickSave();
      return;
    }
    if (dirty) {
      const ok = await persistDiagram(savedMeta.id, savedMeta.name, savedMeta.description);
      if (!ok) return;
    }
    setDiffModalOpen(true);
    setLoadingDiff(true);
    setDiffReport(null);
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/saved/{diagram_id}/diff-db', {
        params: { path: { diagram_id: savedMeta.id } },
      });
      if (error || !data) {
        toast.error('生成落库同步计划失败', extractApiError(error));
        return;
      }
      setDiffReport(data);
    } finally {
      setLoadingDiff(false);
    }
  };

  /** 执行用户在「落库同步 (DDL)」弹窗中勾选的表与规划外键，完成后自动热加载已转正的最新画布 */
  const handleApplySelectedDDL = async (params: {
    selectedTableIds: string[];
    selectedFkEdgeIds: string[];
  }) => {
    if (!savedMeta?.id || applyingDDL) return;
    setApplyingDDL(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/schema/er/saved/{diagram_id}/apply-ddl', {
        params: { path: { diagram_id: savedMeta.id } },
        body: {
          diagram_id: savedMeta.id,
          explicit_selection: true,
          selected_table_ids: params.selectedTableIds,
          selected_fk_edge_ids: params.selectedFkEdgeIds,
          auto_refresh: true,
        },
      });
      if (error || !data) {
        toast.error('执行落库 DDL 失败', extractApiError(error));
        return;
      }
      const promotedCnt = data.promoted_tables?.length ?? 0;
      toast.success(
        `落库同步完成：已执行 ${data.executed_count} 条 DDL${promotedCnt > 0 ? ` · 转正 ${promotedCnt} 张草稿表` : ''}`,
        data.warnings?.length ? data.warnings[0] : undefined,
      );
      setDiffModalOpen(false);
      bumpCatalogRefresh();
      bumpERRefresh();
      // 若服务端已自动回刷转正，热加载服务端最新画布快照
      if (data.refreshed) {
        await handleReloadLatestFromServer();
      }
    } finally {
      setApplyingDDL(false);
    }
  };

  /** 在落库同步弹窗中将 missing_in_db 实表一键转为离线草稿表 */
  const handleConvertMissingToDraft = (tableId: string) => {
    setNodes((prev) =>
      prev.map((n) =>
        isTableNode(n) && n.id === tableId
          ? {
              ...n,
              data: {
                ...n.data,
                entity: { ...n.data.entity, is_draft: true },
                canQuickOpen: false,
              },
            }
          : n,
      ),
    );
    setDirty(true);
    setDiffModalOpen(false);
    toast.success(`已将「${tableId}」转为离线草稿表，可保存后重新勾选建表落库`);
  };

  const handleReloadLatestFromServer = async () => {
    if (!savedMeta?.id) return;
    const { data, error } = await apiClient.GET('/api/v1/schema/er/saved/{diagram_id}', {
      params: { path: { diagram_id: savedMeta.id } },
    });
    if (error || !data) {
      toast.error('加载最新版本失败', extractApiError(error));
      return;
    }
    applySavedRecord(data);
    toast.success(`已加载最新 ER 图「${data.name}」`);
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
  const selectedTableNode = useMemo(() => {
    const sel = nodes.filter((n) => n.selected && !n.hidden && isTableNode(n));
    return sel.length === 1 ? (sel[0] as TableFlowNode) : null;
  }, [nodes]);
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
            onClick={() => {
              setNotation((v) => (v === 'crowsfoot' ? 'arrow' : 'crowsfoot'));
              setDirty(true);
            }}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded border text-[11px] cursor-pointer ${
              notation === 'crowsfoot'
                ? 'border-sky-500/60 bg-sky-500/15 text-sky-300 font-medium'
                : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
            title="切换专业 ER 记法：Crow's Foot 鸦足记法（|| 一端 / |< 多端，自动识别唯一物理外键为 1:1）或标准箭头"
          >
            <Network className="w-3.5 h-3.5" />
            {notation === 'crowsfoot' ? '鸦足' : '箭头'}
          </button>

          <button
            type="button"
            onClick={() =>
              setDraftModal({
                open: true,
                mode: 'create',
                editingNodeId: null,
                initialEntity: null,
              })
            }
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-amber-500/45 bg-amber-500/12 hover:bg-amber-500/22 text-amber-300 cursor-pointer"
            title="离线手工新建一张设计态草稿表（无需数据库连接，随时可导出 47 方言权威 DDL）"
          >
            <TableProperties className="w-3.5 h-3.5" />
            + 草稿表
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
              建实表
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
            onClick={() => void handleRelayout()}
            disabled={nodes.length === 0 || relayouting}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
            title="调用后端权威混合排版引擎（自动拓扑分层 + 分组包框 + 最优锚点）"
          >
            {relayouting ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <LayoutGrid className="w-3.5 h-3.5" />}
            排布
          </button>

          {(tab.connId || tableNodes.some((n) => Boolean(n.data.entity.source_conn_id))) && (
            <button
              type="button"
              disabled={loading || syncing || tableNodes.length === 0}
              onClick={() => void handleSyncFromDB()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
              title="从数据库刷新画布中已有表的最新列、备注与物理外键（只读 0 DDL，绝不拉入无关表冲散专题图）"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${syncing ? 'animate-spin' : ''}`} />
              从库刷新
            </button>
          )}

          {tab.connId && (
            <button
              type="button"
              disabled={loading || loadingDiff || tableNodes.length === 0}
              onClick={() => void handleRunDBDiff()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-amber-500/45 bg-amber-500/12 hover:bg-amber-500/22 text-amber-300 disabled:opacity-45 cursor-pointer"
              title="对比画布设计态与主库现状，按库/模式/表预览 47 方言权威 DDL 并自由勾选执行或放弃"
            >
              <GitCompareArrows className="w-3.5 h-3.5" />
              落库同步 (DDL)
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

          {/* 统一后端渲染与多格式导出菜单（未保存与编辑中画布均实时导出最新结果） */}
          <div className="relative">
            <button
              type="button"
              disabled={nodes.length === 0 || exportingFormat !== null}
              onClick={() => setExportMenuOpen((v) => !v)}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 cursor-pointer"
              title="统一导出 100% 离线矢量 SVG / 2x 高清 PNG（暗色/浅色）/ 剪贴板图片 / Mermaid / 47 方言 DDL / 架构设计文档"
            >
              {exportingFormat ? (
                <Loader2 className="w-3.5 h-3.5 animate-spin text-[var(--accent-primary)]" />
              ) : (
                <Download className="w-3.5 h-3.5 text-sky-400" />
              )}
              导出
              <ChevronDown className="w-3 h-3 text-[var(--text-muted)]" />
            </button>

            {exportMenuOpen && (
              <>
                <div
                  className="fixed inset-0 z-30"
                  onClick={() => setExportMenuOpen(false)}
                />
                <div className="absolute right-0 mt-1 w-60 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl py-1.5 z-40 text-xs">
                  <label className="flex items-center justify-between px-3 py-1.5 border-b border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                    <span>图片导出附带图例栏</span>
                    <input
                      type="checkbox"
                      checked={exportIncludeLegend}
                      onChange={(e) => setExportIncludeLegend(e.target.checked)}
                    />
                  </label>
                  <div className="px-3 pt-1.5 pb-0.5 text-[10px] font-semibold text-[var(--text-muted)] uppercase">
                    高清图片（100% 离线渲染）
                  </div>
                  <button
                    type="button"
                    onClick={() => void handleExportPNG(theme === 'light' ? 'light' : 'dark', true)}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <Clipboard className="w-3.5 h-3.5 text-emerald-400" />
                    <span>复制 2x 高清图到剪贴板</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleExportPNG('light', false)}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <FileImage className="w-3.5 h-3.5 text-amber-400" />
                    <span>导出 PNG（浅色文档打印版）</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleExportPNG('dark', false)}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <FileImage className="w-3.5 h-3.5 text-sky-400" />
                    <span>导出 PNG（暗色主题 2x）</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleExportSVG('light')}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <Download className="w-3.5 h-3.5 text-amber-400" />
                    <span>导出矢量 SVG（浅色版）</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleExportSVG('dark')}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <Download className="w-3.5 h-3.5 text-sky-400" />
                    <span>导出矢量 SVG（暗色版）</span>
                  </button>

                  <div className="my-1 border-t border-[var(--border-subtle)]" />
                  <div className="px-3 pt-0.5 pb-0.5 text-[10px] font-semibold text-[var(--text-muted)] uppercase">
                    代码与架构设计文档
                  </div>
                  <button
                    type="button"
                    onClick={() => void handleBackendExport('ddl')}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <FileCode2 className="w-3.5 h-3.5 text-emerald-400" />
                    <span>导出 47 方言权威 DDL (.sql)</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleBackendExport('markdown')}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <FileText className="w-3.5 h-3.5 text-sky-400" />
                    <span>导出架构设计文档 (.md)</span>
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleBackendExport('mermaid')}
                    className="w-full px-3 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                  >
                    <Network className="w-3.5 h-3.5 text-purple-400" />
                    <span>导出 Mermaid erDiagram</span>
                  </button>
                </div>
              </>
            )}
          </div>

          {savedMeta && (
            <button
              type="button"
              onClick={() => void handleOpenRevisions()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="查看最近 20 版历史修订并支持一键安全回滚"
            >
              <History className="w-3.5 h-3.5 text-purple-400" />
              历史
            </button>
          )}

          <QuickHelpButton
            topicId="er-cross-db-modeling"
            title="查看 ER 拖表拼图、跨库外部引用表与双向同步速查说明 (F1)"
            className="px-1.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] !no-underline"
          />
        </div>
      </div>

      {/* 外部 Agent / 其他窗口更新冲突非侵入提醒条 */}
      {externalUpdateMs && (
        <div className="px-3 py-1.5 bg-amber-500/15 border-b border-amber-500/40 flex items-center justify-between gap-2 text-xs text-amber-200 shrink-0">
          <span>
            检测到该 ER 图已被外部 MCP Agent 或其他标签页更新，为防覆盖您当前未保存的修改已暂停自动覆盖。
          </span>
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onClick={() => void handleReloadLatestFromServer()}
              className="px-2 py-0.5 rounded bg-amber-500/30 hover:bg-amber-500/45 text-amber-100 font-medium cursor-pointer"
            >
              加载外部新版
            </button>
            <button
              type="button"
              onClick={handleClickSaveAs}
              className="px-2 py-0.5 rounded border border-amber-400/40 hover:bg-amber-500/20 text-amber-100 cursor-pointer"
            >
              本地另存副本
            </button>
            <button
              type="button"
              onClick={() => setExternalUpdateMs(null)}
              className="p-0.5 rounded hover:bg-amber-500/20 cursor-pointer"
              title="暂时关闭提示"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      )}

      {/* 画布主体（支持元件箱拖放 + 左侧对象树拖表/模式/库 + 点画拉框绘制） */}
      <div
        ref={canvasWrapRef}
        className={`flex-1 min-h-0 relative ${
          isDraggingPaletteOver || isDraggingTreeOver
            ? 'ring-2 ring-inset ring-[var(--accent-primary)]/80 bg-[var(--accent-primary)]/[0.03]'
            : ''
        }`}
        onDragOver={(e) => {
          const types = Array.from(e.dataTransfer.types ?? []);
          if (types.includes(ER_ANNOTATION_DRAG_MIME)) {
            e.preventDefault();
            e.dataTransfer.dropEffect = 'copy';
            if (!isDraggingPaletteOver) setIsDraggingPaletteOver(true);
            return;
          }
          if (types.includes(DBSTUDIO_DRAG_MIME)) {
            e.preventDefault();
            e.dataTransfer.dropEffect = 'copy';
            if (!isDraggingTreeOver) setIsDraggingTreeOver(true);
          }
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as globalThis.Node | null)) {
            setIsDraggingPaletteOver(false);
            setIsDraggingTreeOver(false);
          }
        }}
        onDrop={(e) => {
          setIsDraggingPaletteOver(false);
          setIsDraggingTreeOver(false);
          const preset = e.dataTransfer.getData(ER_ANNOTATION_DRAG_MIME) as PalettePresetKind | '';
          if (preset) {
            e.preventDefault();
            const rf = rfInstanceRef.current;
            const pos = rf
              ? rf.screenToFlowPosition({ x: e.clientX, y: e.clientY })
              : { x: 240, y: 180 };
            createAnnotationAt(preset, pos);
            setActiveDrawPreset(null);
            return;
          }
          const treeObj = parseTreeObjectDragData(e.dataTransfer);
          if (!treeObj) return;
          e.preventDefault();
          if (treeObj.kind === 'table') {
            const rf = rfInstanceRef.current;
            const pos = rf
              ? rf.screenToFlowPosition({ x: e.clientX, y: e.clientY })
              : { x: 160, y: 100 };
            void handleDropTreeTable(treeObj, pos);
            return;
          }
          if (treeObj.kind === 'schema' || treeObj.kind === 'database') {
            void handleDropTreeContainer(treeObj);
            return;
          }
          toast.info(
            `暂仅支持将数据表、模式或数据库拖入 ER 画布（当前拖入类型：${treeObj.kind}）`,
          );
        }}
      >
        {/* 拖入左侧树表悬停提示条 */}
        {isDraggingTreeOver && (
          <div className="pointer-events-none absolute top-3 left-1/2 -translate-x-1/2 z-30 px-3.5 py-1.5 rounded-full bg-[var(--accent-primary)] text-white text-xs font-medium shadow-xl flex items-center gap-1.5">
            <Table2 className="w-3.5 h-3.5" />
            松开以将左侧对象树的表 / 模式加入当前 ER 关系图
          </div>
        )}

        {/* 单表/批量自省加载浮标 */}
        {droppingTable && (
          <div className="pointer-events-none absolute top-3 right-3 z-30 px-2.5 py-1 rounded-md border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-lg text-xs text-[var(--text-secondary)] flex items-center gap-1.5">
            <Loader2 className="w-3.5 h-3.5 animate-spin text-[var(--accent-primary)]" />
            正在读取表结构并缝合外键...
          </div>
        )}

        {loading ? (
          <div className="h-full flex items-center justify-center gap-2 text-xs text-[var(--text-secondary)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            {tab.erDiagramId ? '正在加载已保存的 ER 关系图...' : '正在批量自省表结构与外键关系...'}
          </div>
        ) : nodes.length === 0 ? (
          <div className="h-full flex flex-col items-center justify-center gap-3 text-xs text-[var(--text-muted)] px-6">
            <div
              className={`max-w-lg w-full rounded-xl border-2 border-dashed px-6 py-8 flex flex-col items-center gap-3 text-center transition-colors ${
                isDraggingTreeOver
                  ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/10 text-[var(--text-primary)]'
                  : 'border-[var(--border-strong)]/70 bg-[var(--bg-surface)]/40'
              }`}
            >
              <Table2 className="w-7 h-7 text-[var(--accent-primary)] opacity-80" />
              <div className="text-sm font-medium text-[var(--text-primary)]">
                直接从左侧连接树拖拽「数据表 / 模式」到此处即可组装专题 ER 图
              </div>
              <div className="text-[11px] text-[var(--text-secondary)] leading-relaxed">
                支持跨 Schema、跨库与跨连接自由拖入；自动双向缝合物理外键并发现 1 跳关联表；也可离线新建草稿表从零设计。
              </div>
              <div className="flex flex-wrap items-center justify-center gap-2 pt-1">
                <button
                  type="button"
                  onClick={() =>
                    setDraftModal({
                      open: true,
                      mode: 'create',
                      editingNodeId: null,
                      initialEntity: null,
                    })
                  }
                  className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded bg-amber-500 hover:bg-amber-400 text-slate-950 font-semibold cursor-pointer"
                >
                  <TableProperties className="w-3.5 h-3.5" />
                  + 新建离线草稿表
                </button>
                <button
                  type="button"
                  onClick={() => createAnnotationAt('group', { x: 340, y: 240 })}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
                >
                  <SquareDashed className="w-3.5 h-3.5" />
                  新建业务分组框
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
          </div>
        ) : (
          <>
          <ERCrowsFootDefs tabId={tab.id} />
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
                const removedIds = new Set(removed.map((c) => c.id));
                setDirty(true);
                if (selectedAnnotationId && removedIds.has(selectedAnnotationId)) {
                  setSelectedAnnotationId(null);
                }
                setRelatedSuggestion((cur) => (cur && removedIds.has(cur.anchorNodeId) ? null : cur));
                // 同步清理分组框 members 中被移出画布的节点 ID
                setNodes((prev) =>
                  prev.map((n) =>
                    n.type === 'groupZone' &&
                    Array.isArray(n.data.members) &&
                    n.data.members.some((m) => removedIds.has(m))
                      ? {
                          ...n,
                          data: {
                            ...n.data,
                            members: n.data.members.filter((m) => !removedIds.has(m)),
                          },
                        }
                      : n,
                  ),
                );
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
          </>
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

        {/* 左上角悬浮元件条 + 右上角全语义可折叠图例 */}
        <ERPaletteAndLegend
          visible={!loading && nodes.length > 0}
          paletteExpanded={paletteExpanded}
          placementMode={placementMode}
          activeDrawPreset={activeDrawPreset}
          hideLegend={hideLegend}
          showLegendRight={!selectedEdge && !selectedAnnotation}
          notation={notation}
          onTogglePalette={(expanded) => {
            setPaletteExpanded(expanded);
            if (!expanded) setActiveDrawPreset(null);
          }}
          onSwitchPlacementMode={switchPlacementMode}
          onPaletteClick={handlePaletteButtonClick}
          onDragEnd={() => setIsDraggingPaletteOver(false)}
          onOpenNewDraftTable={() =>
            setDraftModal({
              open: true,
              mode: 'create',
              editingNodeId: null,
              initialEntity: null,
            })
          }
          onToggleLegend={() => {
            setHideLegend((v) => !v);
            setDirty(true);
          }}
        />

        {/* 拖入带物理外键表后的非阻塞 1 跳关联表发现浮条 */}
        <ERRelatedTablesBanner
          suggestion={relatedSuggestion}
          bringingIn={bringingRelated}
          onBringTables={(chosen) => void handleBringRelatedTables(chosen)}
          onDismiss={() => setRelatedSuggestion(null)}
        />

        {/* 底部统一悬浮属性条（多选 6 向对齐/等距分布 + 单表色标/草稿/移出画布 + 标注属性 + 连线属性） */}
        <ERSelectionBars
          hasConn={Boolean(tab.connId)}
          primaryConnId={tab.connId}
          canUsePhysicalFK={canHavePhysicalFKBetween(
            selectedEdgeNodes.src,
            selectedEdgeNodes.tgt,
            tab.connId,
            tab.database,
            tab.driver,
          )}
          selectedWrappableCount={selectedWrappableCount}
          selectedTableNode={selectedTableNode}
          selectedAnnotation={selectedAnnotation}
          selectedEdge={selectedEdge}
          selectedEdgeNodes={selectedEdgeNodes}
          samePairCustomEdgeCount={samePairCustomEdgeCount}
          onWrapSelectionInGroup={handleWrapSelectionInGroup}
          onAlignSelection={handleAlignSelection}
          onSetTableAccent={handleSetTableAccent}
          onEditDraftTable={(nodeId) => nodeHandlersRef.current.onEditDraftTable?.(nodeId)}
          onCloneTableAsDraft={(nodeId) => nodeHandlersRef.current.onCloneTableAsDraft?.(nodeId)}
          onDeleteDraftTable={handleDeleteDraftTable}
          onRemoveTableFromCanvas={handleRemoveTableFromCanvas}
          onUpdateAnnotationData={(nodeId, patch) =>
            annotationHandlersRef.current.onUpdateData(nodeId, patch)
          }
          onDuplicateAnnotation={duplicateSelectedAnnotation}
          onDeleteAnnotation={deleteSelectedAnnotation}
          onCloseAnnotation={() => setSelectedAnnotationId(null)}
          onUpdateEdge={updateSelectedCustomEdge}
          onUpdateEdgePairs={updateSelectedCustomEdgePairs}
          onGenerateJoinSQL={handleGenerateJoinSQL}
          onCopyFKDDL={(edge) => void handleCopyForeignKeyDDL(edge)}
          onOpenApplyFK={openApplyForeignKeyModal}
          onMergeSamePairEdges={handleMergeSamePairEdges}
          onDeleteEdge={deleteSelectedCustomEdge}
          onCloseEdge={() => setSelectedEdgeId(null)}
        />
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

      {/* 从自定义连线一键创建真实物理外键确认弹窗（走后端 47 方言权威 DdlEmitter） */}
      <Modal
        open={applyFkModal.open}
        onOpenChange={(open) => setApplyFkModal((prev) => ({ ...prev, open }))}
        title="从连线创建真实物理外键"
        description="以下 DDL 由后端目标方言权威引擎生成（自动适配 SQLite 整表重建与全部方言引号规则），执行成功后此虚线将升级为物理外键实线。"
      >
        <div className="space-y-3 text-xs">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
            <label className="sm:col-span-3 space-y-1">
              <span className="block text-[var(--text-secondary)]">外键约束名</span>
              <input
                type="text"
                value={applyFkModal.fkName}
                onChange={(e) => refreshApplyFkPreview({ fkName: e.target.value })}
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
              />
            </label>
            <label className="space-y-1">
              <span className="block text-[var(--text-secondary)]">ON DELETE</span>
              <select
                value={applyFkModal.onDelete}
                onChange={(e) => refreshApplyFkPreview({ onDelete: e.target.value })}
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
                onChange={(e) => refreshApplyFkPreview({ onUpdate: e.target.value })}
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

          {applyFkModal.previewWarnings.length > 0 && (
            <div className="p-2 rounded border border-amber-500/40 bg-amber-500/10 text-amber-200 text-[11px] space-y-0.5">
              {applyFkModal.previewWarnings.map((w, i) => (
                <div key={i}>• {w}</div>
              ))}
            </div>
          )}

          <div className="space-y-1">
            <div className="flex items-center justify-between">
              <span className="text-[var(--text-secondary)]">待执行 DDL 预览</span>
              {applyFkModal.requiresRebuild && (
                <span className="px-1.5 py-0.5 rounded bg-amber-500/20 text-amber-300 text-[10px]">
                  触发 SQLite 事务内整表安全重建
                </span>
              )}
            </div>
            {applyFkModal.previewLoading ? (
              <div className="p-3 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-muted)] flex items-center gap-2">
                <Loader2 className="w-3.5 h-3.5 animate-spin" />
                正在由后端方言引擎生成权威 DDL...
              </div>
            ) : applyFkModal.previewError ? (
              <div className="p-2.5 rounded border border-red-500/40 bg-red-500/10 text-red-300 text-[11px]">
                {applyFkModal.previewError}
              </div>
            ) : (
              <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px] whitespace-pre-wrap select-text max-h-60 overflow-auto">
                {applyFkModal.previewStatements.length > 0
                  ? `${applyFkModal.previewStatements.join(';\n\n')};`
                  : '-- 无待执行变更'}
              </pre>
            )}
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
              disabled={applyingFk || applyFkModal.previewLoading || applyFkModal.previewStatements.length === 0}
              onClick={() => void handleConfirmApplyForeignKey()}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-success)] hover:opacity-90 text-white font-medium cursor-pointer disabled:opacity-50"
            >
              {applyingFk ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Link2 className="w-3.5 h-3.5" />}
              确认创建外键
            </button>
          </div>
        </div>
      </Modal>

      {/* ER 图历史修订与一键安全回滚弹窗 */}
      <Modal
        open={revisionsModalOpen}
        onOpenChange={setRevisionsModalOpen}
        title="ER 图历史修订与回滚"
        description="每次覆盖保存或 MCP 增量修补前均会自动留存修订快照（保留最近 20 版），回滚前也会先自动备份当前版本。"
        widthClass="max-w-xl"
      >
        <div className="space-y-2.5 text-xs">
          {loadingRevisions ? (
            <div className="py-8 flex items-center justify-center gap-2 text-[var(--text-muted)]">
              <Loader2 className="w-4 h-4 animate-spin" />
              正在加载历史修订...
            </div>
          ) : revisionsList.length === 0 ? (
            <div className="py-8 text-center text-[var(--text-muted)]">
              暂无历史修订记录（首次覆盖保存或由 MCP/AI 修补后自动生成）。
            </div>
          ) : (
            <div className="max-h-80 overflow-y-auto divide-y divide-[var(--border-subtle)] rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
              {revisionsList.map((rev) => (
                <div key={rev.id} className="p-2.5 flex items-center justify-between gap-3">
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex items-center gap-2">
                      <span className="px-1.5 py-0.5 rounded bg-purple-500/20 text-purple-300 font-mono-code text-[10px] font-semibold">
                        v{rev.revision_no}
                      </span>
                      <span className="font-medium text-[var(--text-primary)] truncate">{rev.name}</span>
                      <span className="text-[10.5px] text-[var(--text-muted)]">
                        {rev.node_count} 表 · {rev.edge_count} 连线
                      </span>
                    </div>
                    <div className="text-[11px] text-[var(--text-secondary)] truncate">
                      {rev.change_summary || '历史快照'}
                      {rev.actor_username ? ` · 操作者: ${rev.actor_username}` : ''}
                      {' · '}
                      {formatSavedTime(rev.created_at_ms)}
                    </div>
                  </div>
                  <button
                    type="button"
                    disabled={rollingBackId !== null}
                    onClick={() => void handleRollbackRevision(rev)}
                    className="shrink-0 inline-flex items-center gap-1 px-2.5 py-1 rounded border border-purple-500/45 bg-purple-500/15 hover:bg-purple-500/25 text-purple-200 cursor-pointer disabled:opacity-50"
                  >
                    {rollingBackId === rev.id ? (
                      <Loader2 className="w-3 h-3 animate-spin" />
                    ) : (
                      <RotateCcw className="w-3 h-3" />
                    )}
                    回滚到此版
                  </button>
                </div>
              ))}
            </div>
          )}
        </div>
      </Modal>

      {/* 从库刷新（DB → 画布）缺失表保护弹窗：绝不静默删掉画布表节点 */}
      <ERRefreshProtectModal
        open={missingProtectOpen}
        items={missingProtectItems}
        onOpenChange={setMissingProtectOpen}
        onConfirm={handleResolveMissingTables}
      />

      {/* 落库同步 (DDL) 交互式预览与勾选执行弹窗（画布 → DB） */}
      <ERApplyDDLModal
        open={diffModalOpen}
        loading={loadingDiff}
        applying={applyingDDL}
        report={diffReport}
        onOpenChange={setDiffModalOpen}
        onRefreshDiff={() => void handleRunDBDiff()}
        onOpenSqlTab={(sql, title) => {
          openTextOutputTab(title, sql, 'sql');
          setDiffModalOpen(false);
        }}
        onConvertMissingToDraft={handleConvertMissingToDraft}
        onRemoveMissingFromCanvas={(tableId) => {
          handleRemoveTableFromCanvas(tableId);
          setDiffModalOpen(false);
        }}
        onApplySelected={(sel) => void handleApplySelectedDDL(sel)}
      />

      {/* 大库 / 大模式节点拖入画布时的按需挑表护栏弹窗（>20 表触发，防卡死） */}
      <Modal
        open={dropPickModal.open}
        onOpenChange={(open) => setDropPickModal((prev) => ({ ...prev, open }))}
        title={`从「${dropPickModal.schema || dropPickModal.database}」选择要加入的表`}
        description={`该节点包含 ${dropPickModal.tables.length} 张未入画布的物理表（超过 20 张自动触发挑选护栏），请勾选需要的核心表。`}
        widthClass="max-w-lg"
      >
        <div className="space-y-3 text-xs">
          <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
            <span>
              已选 <strong className="text-[var(--text-primary)]">{dropPickModal.selected.size}</strong> /{' '}
              {dropPickModal.tables.length} 张
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() =>
                  setDropPickModal((prev) => ({ ...prev, selected: new Set(prev.tables.slice(0, 30)) }))
                }
                className="text-[var(--accent-primary)] hover:underline cursor-pointer"
              >
                选前 30 张
              </button>
              <button
                type="button"
                onClick={() => setDropPickModal((prev) => ({ ...prev, selected: new Set() }))}
                className="text-[var(--text-muted)] hover:underline cursor-pointer"
              >
                清空
              </button>
            </div>
          </div>
          <div className="max-h-72 overflow-y-auto divide-y divide-[var(--border-subtle)] rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
            {dropPickModal.tables.map((tName) => {
              const checked = dropPickModal.selected.has(tName);
              return (
                <label
                  key={tName}
                  className="flex items-center gap-2 px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer select-none"
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    onChange={() =>
                      setDropPickModal((prev) => {
                        const next = new Set(prev.selected);
                        if (next.has(tName)) next.delete(tName);
                        else next.add(tName);
                        return { ...prev, selected: next };
                      })
                    }
                  />
                  <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                  <span className="font-mono-code truncate">{tName}</span>
                </label>
              );
            })}
          </div>
          <div className="flex justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => setDropPickModal((prev) => ({ ...prev, open: false }))}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={dropPickModal.importing || dropPickModal.selected.size === 0}
              onClick={() => void handleConfirmDropPickedTables()}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-50 cursor-pointer"
            >
              {dropPickModal.importing && <Loader2 className="w-3 h-3 animate-spin" />}
              带入所选 ({dropPickModal.selected.size})
            </button>
          </div>
        </div>
      </Modal>
      {/* 离线新建 / 编辑 / 克隆草稿表弹窗 */}
      <ERDraftTableModal
        open={draftModal.open}
        mode={draftModal.mode}
        defaultSchema={tab.schema}
        initialEntity={draftModal.initialEntity}
        initialAccentColor={draftModal.initialAccentColor}
        existingTableIds={tableNodes.map((n) => n.id)}
        onOpenChange={(open) => setDraftModal((prev) => ({ ...prev, open }))}
        onConfirm={handleConfirmDraftTable}
      />
    </div>
  );
}
