import type { Node } from '@xyflow/react';
import type { EREdge, ERNode } from '@/shared/api/types';
import {
  ANNOTATION_PALETTES,
  getAnnotationBounds,
  isAnnotationNodeType,
  type ERAnnotationNode,
  type SavedERAnnotation,
  type TableAccentColorKey,
} from './erAnnotations';
import {
  getEdgeColumnPairs,
  stripRuntimeEdgeData,
  type EdgeLabelMode,
  type ERFlowEdge,
  type ERFlowEdgeData,
  type ERNotationMode,
} from './erEdges';
import {
  colHandleId,
  getEffectiveCompact,
  getNodeActualWidth,
  getTableNodeApproxHeight,
  getVisibleEntityColumns,
  parseHandleColumn,
  type TableFlowNode,
  type TableFlowNodeData,
} from './ERTableEntityNode';

export type ERCanvasNode = TableFlowNode | ERAnnotationNode;

export function isTableNode(node: ERCanvasNode | undefined | null): node is TableFlowNode {
  return Boolean(node && node.type === 'tableEntity');
}

export function isAnnotationNode(node: ERCanvasNode | undefined | null): node is ERAnnotationNode {
  return Boolean(node && isAnnotationNodeType(node.type));
}

/** MiniMap 节点颜色映射（同步表头色标、搜索高亮、草稿表与枚举卡片） */
export function getMiniMapNodeColor(n: Node): string {
  if (n.type === 'groupZone') return 'rgba(59, 130, 246, 0.35)';
  if (n.type === 'textNote') return '#f59e0b';
  if (n.type === 'shapeBadge') return '#06b6d4';
  if (n.type === 'enumCard') return '#a855f7';
  const td = n.data as TableFlowNodeData | undefined;
  if (td?.highlighted) return '#f59e0b';
  if (td?.accentColor && ANNOTATION_PALETTES[td.accentColor]) {
    return ANNOTATION_PALETTES[td.accentColor].swatch;
  }
  if (td?.entity?.is_draft) return '#f59e0b';
  return '#3b82f6';
}

/** 单模型多子视图（Saved Lens）：仅保存可见节点集合与专属坐标覆写，底层与全量画布 100% 共用表结构、连线与场景 */
export interface SavedERView {
  id: string;
  name: string;
  description?: string;
  visibleNodeIds: string[];
  positions?: Record<string, { x: number; y: number }>;
}

/** 与后端 schemaops.SavedERPayload 100% 协议一致的 v1 画布快照结构 */
export interface SavedERPayload {
  version: 1;
  nodes: Array<{
    id: string;
    position: { x: number; y: number };
    width?: number;
    collapsed?: boolean;
    accentColor?: TableAccentColorKey;
    locked?: boolean;
    bundleId?: string;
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
  views?: SavedERView[];
  options: {
    showComments: boolean;
    hideIsolated: boolean;
    compactColumns?: boolean;
    edgeLabelMode?: EdgeLabelMode;
    notation?: ERNotationMode;
    hideLegend?: boolean;
    layoutLocked?: boolean;
    audienceMode?: 'developer' | 'business';
  };
}

/**
 * 计算某个子视图下实际可见的全部节点 ID 集合：
 * - 显式勾选在 view.visibleNodeIds 中的表与标注节点；
 * - 附着在可见表上的 enumCard/textNote/shapeBadge（通过 origin='annotation' 连线）自动跟随可见；
 * - 与可见表存在交集的 groupZone 分组框自动可见。
 */
export function computeEffectiveViewVisibleSet(
  view: SavedERView,
  nodes: ERCanvasNode[],
  edges: ERFlowEdge[],
): Set<string> {
  const visible = new Set<string>(view.visibleNodeIds);
  const visibleTables = new Set<string>();
  for (const n of nodes) {
    if (isTableNode(n) && visible.has(n.id)) {
      visibleTables.add(n.id);
    }
  }
  const annoById = new Map<string, ERAnnotationNode>();
  for (const n of nodes) {
    if (isAnnotationNode(n)) annoById.set(n.id, n);
  }
  for (const e of edges) {
    if (e.data?.origin !== 'annotation') continue;
    if (visibleTables.has(e.source) && annoById.has(e.target)) {
      visible.add(e.target);
    } else if (visibleTables.has(e.target) && annoById.has(e.source)) {
      visible.add(e.source);
    }
  }
  for (const a of annoById.values()) {
    if (a.type === 'groupZone' && Array.isArray(a.data.members)) {
      if (a.data.members.some((mid) => visibleTables.has(mid))) {
        visible.add(a.id);
      }
    }
  }
  return visible;
}

/** 将当前画布状态无损序列化为 SavedERPayload（支持 overridePositions 回填全量主坐标，绝不让子视图坐标覆盖主画布） */
export function serializeCanvasToPayload(
  nodes: ERCanvasNode[],
  edges: ERFlowEdge[],
  options: {
    showComments: boolean;
    hideIsolated: boolean;
    compactColumns: boolean;
    edgeLabelMode: EdgeLabelMode;
    notation: ERNotationMode;
    hideLegend: boolean;
    layoutLocked?: boolean;
    audienceMode?: 'developer' | 'business';
  },
  extra?: {
    overridePositions?: Record<string, { x: number; y: number }>;
    views?: SavedERView[];
    onlyVisibleIds?: Set<string>;
  },
): SavedERPayload {
  const filterSet = extra?.onlyVisibleIds;
  const posMap = extra?.overridePositions;
  const pickPos = (n: ERCanvasNode) => {
    const p = posMap?.[n.id] ?? n.position;
    return { x: Math.round(p.x), y: Math.round(p.y) };
  };

  const tblNodes = nodes.filter((n): n is TableFlowNode => isTableNode(n) && (!filterSet || filterSet.has(n.id)));
  const annoNodes = nodes.filter(
    (n): n is ERAnnotationNode => isAnnotationNode(n) && (!filterSet || filterSet.has(n.id)),
  );
  const keptNodeIds = filterSet ? new Set([...tblNodes.map((n) => n.id), ...annoNodes.map((a) => a.id)]) : null;

  const annotations: SavedERAnnotation[] = annoNodes.map((a) => {
    const { width, height } = getAnnotationBounds(a);
    const pos = pickPos(a);
    const commonMeta = {
      ...(a.data.locked ? { locked: true } : {}),
      ...(a.data.bundleId ? { bundleId: a.data.bundleId } : {}),
    };
    if (a.type === 'groupZone') {
      const members =
        keptNodeIds && Array.isArray(a.data.members)
          ? a.data.members.filter((m) => keptNodeIds.has(m))
          : a.data.members;
      return {
        id: a.id,
        type: 'groupZone',
        position: pos,
        width,
        height,
        ...commonMeta,
        data: {
          title: a.data.title,
          description: a.data.description,
          color: a.data.color,
          borderStyle: a.data.borderStyle,
          zoneStyle: a.data.zoneStyle,
          members,
        },
      };
    }
    if (a.type === 'shapeBadge') {
      return {
        id: a.id,
        type: 'shapeBadge',
        position: pos,
        width,
        height,
        ...commonMeta,
        data: {
          shape: a.data.shape,
          icon: a.data.icon,
          text: a.data.text,
          color: a.data.color,
          borderStyle: a.data.borderStyle,
          fontSize: a.data.fontSize,
        },
      };
    }
    if (a.type === 'enumCard') {
      return {
        id: a.id,
        type: 'enumCard',
        position: pos,
        width,
        height,
        ...commonMeta,
        data: {
          title: a.data.title,
          color: a.data.color,
          enumItems: a.data.enumItems,
          targetColumn: a.data.targetColumn,
        },
      };
    }
    return {
      id: a.id,
      type: 'textNote',
      position: pos,
      width,
      height,
      ...commonMeta,
      data: {
        variant: a.data.variant,
        text: a.data.text,
        color: a.data.color,
        fontSize: a.data.fontSize,
        align: a.data.align,
        targetColumn: a.data.targetColumn,
      },
    };
  });

  const filteredEdges = keptNodeIds
    ? edges.filter((e) => keptNodeIds.has(e.source) && keptNodeIds.has(e.target))
    : edges;

  return {
    version: 1,
    nodes: tblNodes.map((n) => ({
      id: n.id,
      position: pickPos(n),
      width: getNodeActualWidth(n, options.showComments),
      collapsed: Boolean(n.data.collapsed),
      accentColor: n.data.accentColor,
      ...(n.data.locked ? { locked: true } : {}),
      ...(n.data.bundleId ? { bundleId: n.data.bundleId } : {}),
      entity: n.data.entity,
    })),
    annotations,
    edges: filteredEdges.map((e) => ({
      id: e.id,
      source: e.source,
      target: e.target,
      sourceHandle: e.sourceHandle ?? undefined,
      targetHandle: e.targetHandle ?? undefined,
      data: stripRuntimeEdgeData(e.data, { dropEmptyPairs: true }),
    })),
    ...(extra?.views && extra.views.length > 0 ? { views: extra.views } : {}),
    options: {
      showComments: options.showComments,
      hideIsolated: options.hideIsolated,
      compactColumns: options.compactColumns,
      edgeLabelMode: options.edgeLabelMode,
      notation: options.notation,
      hideLegend: options.hideLegend,
      ...(options.layoutLocked ? { layoutLocked: true } : {}),
      ...(options.audienceMode && options.audienceMode !== 'developer' ? { audienceMode: options.audienceMode } : {}),
    },
  };
}

/** 根据节点折叠态及可见列解析有效 Handle，展开后精准回落原字段锚点 */
export function resolveEffectiveEdgeHandles(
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
        getEffectiveCompact(srcNode.data),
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
        getEffectiveCompact(tgtNode.data),
        tgtNode.data.linkedCols,
      );
      if (visibleCols.some((c) => c.name === firstTgt)) {
        targetHandle = colHandleId(tgtSide, firstTgt);
      }
    }
  }

  return { sourceHandle, targetHandle };
}

export function decorateFlowEdge(base: {
  id: string;
  source: string;
  target: string;
  sourceHandle?: string | null;
  targetHandle?: string | null;
  data: ERFlowEdgeData;
}): ERFlowEdge {
  const origin = base.data.origin;
  const cleaned = stripRuntimeEdgeData(base.data);
  return {
    id: base.id,
    type: 'erRelation',
    source: base.source,
    target: base.target,
    sourceHandle: base.sourceHandle || undefined,
    targetHandle: base.targetHandle || undefined,
    data: cleaned,
    animated: origin === 'annotation' && Boolean(cleaned.animated),
    deletable: origin !== 'fk',
    reconnectable: origin !== 'fk',
  };
}

export function buildFKEdgesFromDiagram(edges: EREdge[], validNodes: Map<string, ERNode>): ERFlowEdge[] {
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

export type ERAlignOperation =
  | 'left'
  | 'centerH'
  | 'right'
  | 'top'
  | 'centerV'
  | 'bottom'
  | 'distH'
  | 'distV';

/** 多选节点 6 向对齐 + 2 向等距分布（仅对选中且非 groupZone 的前景元素生效） */
export function alignOrDistributeCanvasNodes(
  nodes: ERCanvasNode[],
  op: ERAlignOperation,
  showComments: boolean,
): ERCanvasNode[] {
  const targets = nodes.filter((n) => n.selected && !n.hidden && n.type !== 'groupZone');
  if (targets.length < 2) return nodes;
  if ((op === 'distH' || op === 'distV') && targets.length < 3) return nodes;

  const bounds = new Map<string, { x: number; y: number; w: number; h: number }>();
  for (const n of targets) {
    if (isTableNode(n)) {
      bounds.set(n.id, {
        x: n.position.x,
        y: n.position.y,
        w: getNodeActualWidth(n, showComments),
        h: getTableNodeApproxHeight(n, showComments),
      });
    } else {
      const { width, height } = getAnnotationBounds(n);
      bounds.set(n.id, { x: n.position.x, y: n.position.y, w: width, h: height });
    }
  }

  const nextPos = new Map<string, { x: number; y: number }>();
  const all = Array.from(bounds.entries()).map(([id, b]) => ({ id, ...b }));

  switch (op) {
    case 'left': {
      const minX = Math.min(...all.map((b) => b.x));
      for (const b of all) nextPos.set(b.id, { x: Math.round(minX), y: b.y });
      break;
    }
    case 'right': {
      const maxR = Math.max(...all.map((b) => b.x + b.w));
      for (const b of all) nextPos.set(b.id, { x: Math.round(maxR - b.w), y: b.y });
      break;
    }
    case 'centerH': {
      const minX = Math.min(...all.map((b) => b.x));
      const maxR = Math.max(...all.map((b) => b.x + b.w));
      const mid = (minX + maxR) / 2;
      for (const b of all) nextPos.set(b.id, { x: Math.round(mid - b.w / 2), y: b.y });
      break;
    }
    case 'top': {
      const minY = Math.min(...all.map((b) => b.y));
      for (const b of all) nextPos.set(b.id, { x: b.x, y: Math.round(minY) });
      break;
    }
    case 'bottom': {
      const maxB = Math.max(...all.map((b) => b.y + b.h));
      for (const b of all) nextPos.set(b.id, { x: b.x, y: Math.round(maxB - b.h) });
      break;
    }
    case 'centerV': {
      const minY = Math.min(...all.map((b) => b.y));
      const maxB = Math.max(...all.map((b) => b.y + b.h));
      const mid = (minY + maxB) / 2;
      for (const b of all) nextPos.set(b.id, { x: b.x, y: Math.round(mid - b.h / 2) });
      break;
    }
    case 'distH': {
      const sorted = [...all].sort((a, b) => a.x - b.x);
      const first = sorted[0]!;
      const last = sorted[sorted.length - 1]!;
      const totalSpan = last.x + last.w - first.x;
      const sumW = sorted.reduce((acc, b) => acc + b.w, 0);
      const gap = (totalSpan - sumW) / (sorted.length - 1);
      let cursor = first.x;
      for (const b of sorted) {
        nextPos.set(b.id, { x: Math.round(cursor), y: b.y });
        cursor += b.w + gap;
      }
      break;
    }
    case 'distV': {
      const sorted = [...all].sort((a, b) => a.y - b.y);
      const first = sorted[0]!;
      const last = sorted[sorted.length - 1]!;
      const totalSpan = last.y + last.h - first.y;
      const sumH = sorted.reduce((acc, b) => acc + b.h, 0);
      const gap = (totalSpan - sumH) / (sorted.length - 1);
      let cursor = first.y;
      for (const b of sorted) {
        nextPos.set(b.id, { x: b.x, y: Math.round(cursor) });
        cursor += b.h + gap;
      }
      break;
    }
  }

  return nodes.map((n) => {
    const p = nextPos.get(n.id);
    return p ? ({ ...n, position: p } as ERCanvasNode) : n;
  });
}
