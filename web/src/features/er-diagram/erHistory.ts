import type { ERFlowEdge } from './erEdges';
import { isTableNode, type ERCanvasNode, type SavedERView } from './erPayloadCodec';

export const MAX_ER_HISTORY_STEPS = 40;

export interface ERViewHistoryMeta {
  activeViewId: string | null;
  views: SavedERView[];
  masterPositions: Record<string, { x: number; y: number }>;
}

/** 轻量级画布撤销快照（结构共享：绝不深拷贝表列元数据 entity.columns，并同步记录双轨多子视图坐标防跨镜头撤回撕裂） */
export interface ERHistorySnapshot {
  label: string;
  nodes: ERCanvasNode[];
  edges: ERFlowEdge[];
  viewMeta?: ERViewHistoryMeta;
}

function cloneViewMeta(meta?: ERViewHistoryMeta): ERViewHistoryMeta | undefined {
  if (!meta) return undefined;
  const masterPositions: Record<string, { x: number; y: number }> = {};
  for (const [k, v] of Object.entries(meta.masterPositions)) {
    masterPositions[k] = { x: v.x, y: v.y };
  }
  const views: SavedERView[] = meta.views.map((v) => ({
    ...v,
    visibleNodeIds: [...v.visibleNodeIds],
    positions: v.positions
      ? Object.fromEntries(Object.entries(v.positions).map(([k, p]) => [k, { x: p.x, y: p.y }]))
      : undefined,
  }));
  return { activeViewId: meta.activeViewId, views, masterPositions };
}

export interface ERHistoryStacks {
  past: ERHistorySnapshot[];
  future: ERHistorySnapshot[];
}

export function createEmptyERHistory(): ERHistoryStacks {
  return { past: [], future: [] };
}

/**
 * 构造结构共享轻快照：
 * - 浅拷贝节点外壳、position、style、data 外壳与小型数组（members/enumItems）；
 * - 表节点的 data.entity 保持不可变引用共享，避免 30+ 大表反复克隆几百列引发卡顿；
 * - 清除瞬时选中态，保留节点锁定与组合归属，并避免单表临时展开覆盖污染撤销栈。
 */
export function cloneERHistorySnapshot(
  nodes: ERCanvasNode[],
  edges: ERFlowEdge[],
  label: string,
  viewMeta?: ERViewHistoryMeta,
): ERHistorySnapshot {
  const clonedNodes: ERCanvasNode[] = nodes.map((n) => {
    const baseStyle = n.style ? { ...n.style } : undefined;
    const basePos = { x: n.position.x, y: n.position.y };
    if (isTableNode(n)) {
      return {
        ...n,
        selected: false,
        position: basePos,
        style: baseStyle,
        data: {
          ...n.data,
          compactOverride: undefined,
          commentsOverride: undefined,
          bundleHighlighted: false,
        },
      };
    }
    if (n.type === 'groupZone') {
      return {
        ...n,
        selected: false,
        position: basePos,
        style: baseStyle,
        data: {
          ...n.data,
          members: Array.isArray(n.data.members) ? [...n.data.members] : undefined,
          bundleHighlighted: false,
        },
      };
    }
    if (n.type === 'enumCard') {
      return {
        ...n,
        selected: false,
        position: basePos,
        style: baseStyle,
        data: {
          ...n.data,
          enumItems: Array.isArray(n.data.enumItems) ? n.data.enumItems.map((it) => ({ ...it })) : [],
          bundleHighlighted: false,
        },
      };
    }
    return {
      ...n,
      selected: false,
      position: basePos,
      style: baseStyle,
      data: {
        ...n.data,
        bundleHighlighted: false,
      },
    } as ERCanvasNode;
  });

  const clonedEdges: ERFlowEdge[] = edges.map((e) => ({
    ...e,
    selected: false,
    data: e.data
      ? {
          ...e.data,
          columnPairs: Array.isArray(e.data.columnPairs)
            ? e.data.columnPairs.map((p) => ({ ...p }))
            : undefined,
        }
      : undefined,
  }));

  return { label, nodes: clonedNodes, edges: clonedEdges, viewMeta: cloneViewMeta(viewMeta) };
}

/** 将变更前快照压入 past 栈（超出上限自动淘汰最旧项，并清空 future 重做栈） */
export function pushERHistory(
  stacks: ERHistoryStacks,
  snapshot: ERHistorySnapshot,
  maxSteps: number = MAX_ER_HISTORY_STEPS,
): ERHistoryStacks {
  const nextPast =
    stacks.past.length >= maxSteps
      ? [...stacks.past.slice(stacks.past.length - maxSteps + 1), snapshot]
      : [...stacks.past, snapshot];
  return { past: nextPast, future: [] };
}

/** 弹出一步撤回，将当前状态压入 future 栈 */
export function popERUndo(
  stacks: ERHistoryStacks,
  currentNodes: ERCanvasNode[],
  currentEdges: ERFlowEdge[],
  currentViewMeta?: ERViewHistoryMeta,
): { stacks: ERHistoryStacks; restored: ERHistorySnapshot | null } {
  if (stacks.past.length === 0) return { stacks, restored: null };
  const target = stacks.past[stacks.past.length - 1]!;
  const currentSnap = cloneERHistorySnapshot(currentNodes, currentEdges, target.label, currentViewMeta);
  const nextFuture =
    stacks.future.length >= MAX_ER_HISTORY_STEPS
      ? [...stacks.future.slice(stacks.future.length - MAX_ER_HISTORY_STEPS + 1), currentSnap]
      : [...stacks.future, currentSnap];
  return {
    stacks: {
      past: stacks.past.slice(0, -1),
      future: nextFuture,
    },
    restored: target,
  };
}

/** 弹出一步重做，将当前状态压回 past 栈 */
export function popERRedo(
  stacks: ERHistoryStacks,
  currentNodes: ERCanvasNode[],
  currentEdges: ERFlowEdge[],
  currentViewMeta?: ERViewHistoryMeta,
): { stacks: ERHistoryStacks; restored: ERHistorySnapshot | null } {
  if (stacks.future.length === 0) return { stacks, restored: null };
  const target = stacks.future[stacks.future.length - 1]!;
  const currentSnap = cloneERHistorySnapshot(currentNodes, currentEdges, target.label, currentViewMeta);
  const nextPast =
    stacks.past.length >= MAX_ER_HISTORY_STEPS
      ? [...stacks.past.slice(stacks.past.length - MAX_ER_HISTORY_STEPS + 1), currentSnap]
      : [...stacks.past, currentSnap];
  return {
    stacks: {
      past: nextPast,
      future: stacks.future.slice(0, -1),
    },
    restored: target,
  };
}

/** 恢复快照时统一对齐当前最新的全局视图开关与布局锁状态 */
export function hydrateRestoredNodes(
  snapshotNodes: ERCanvasNode[],
  opts: {
    showComments: boolean;
    compactColumns: boolean;
    layoutLocked: boolean;
  },
): ERCanvasNode[] {
  return snapshotNodes.map((n) => {
    const nodeLocked = Boolean(n.data.locked);
    const draggable = !opts.layoutLocked && !nodeLocked;
    const deletable = !opts.layoutLocked && !nodeLocked;
    if (isTableNode(n)) {
      return {
        ...n,
        draggable,
        deletable,
        data: {
          ...n.data,
          showComments: opts.showComments,
          compactColumns: opts.compactColumns,
          layoutLocked: opts.layoutLocked,
          compactOverride: undefined,
          commentsOverride: undefined,
          bundleHighlighted: false,
        },
      };
    }
    return {
      ...n,
      draggable,
      deletable,
      data: {
        ...n.data,
        layoutLocked: opts.layoutLocked,
        bundleHighlighted: false,
      },
    } as ERCanvasNode;
  });
}

/** 为任意一组节点计算组合操作（分配统一 bundleId，或解散组合） */
export function applyBundleToNodes(
  nodes: ERCanvasNode[],
  targetIds: Set<string>,
  bundleId: string | undefined,
): ERCanvasNode[] {
  if (targetIds.size === 0) return nodes;
  return nodes.map((n) => {
    if (!targetIds.has(n.id)) return n;
    return {
      ...n,
      data: {
        ...n.data,
        bundleId,
      },
    } as ERCanvasNode;
  });
}

/** 按某个节点所属组合 ID 解散整个组合 */
export function unbundleByBundleId(nodes: ERCanvasNode[], bundleId: string): ERCanvasNode[] {
  if (!bundleId) return nodes;
  return nodes.map((n) => {
    if (n.data.bundleId !== bundleId) return n;
    return {
      ...n,
      data: {
        ...n.data,
        bundleId: undefined,
      },
    } as ERCanvasNode;
  });
}
