import { describe, expect, test } from 'bun:test';
import type { ERNode } from '@/shared/api/types';
import {
  applyBundleToNodes,
  cloneERHistorySnapshot,
  createEmptyERHistory,
  hydrateRestoredNodes,
  popERRedo,
  popERUndo,
  pushERHistory,
  unbundleByBundleId,
} from './erHistory';
import {
  computeEffectiveViewVisibleSet,
  resolveEffectiveEdgeHandles,
  serializeCanvasToPayload,
  type ERCanvasNode,
  type SavedERView,
} from './erPayloadCodec';
import {
  dedupePlannedFkEdgesCoveredByRealFk,
  preserveColumnSemanticTags,
} from './erCrossDbUtils';
import { getEffectiveCompact, getEffectiveShowComments, type TableFlowNode } from './ERTableEntityNode';
import type { EnumCardNode, GroupZoneNode } from './erAnnotations';
import type { ERFlowEdge } from './erEdges';

function makeTableNode(id: string, x: number, y: number, extra?: Partial<TableFlowNode['data']>): TableFlowNode {
  const entity: ERNode = {
    id,
    schema: 'public',
    table: id,
    comment: `${id} 表备注`,
    columns: [
      { name: 'id', data_type: 'bigint', nullable: false, is_primary_key: true, is_foreign_key: false, comment: '主键' },
      { name: 'org_id', data_type: 'bigint', nullable: false, is_primary_key: false, is_foreign_key: true, comment: '组织ID' },
      { name: 'remark', data_type: 'varchar(200)', nullable: true, is_primary_key: false, is_foreign_key: false, comment: '说明备注' },
    ],
  };
  return {
    id,
    type: 'tableEntity',
    position: { x, y },
    data: {
      entity,
      highlighted: false,
      showComments: false,
      showSchemaBadge: false,
      collapsed: false,
      compactColumns: true,
      linkedCols: [],
      activeEdgeCols: [],
      canQuickOpen: true,
      handlersRef: { current: { onToggleCollapse: () => {}, onNodeResizeEnd: () => {} } },
      ...extra,
    },
  };
}

function makeEnumNode(id: string, x: number, y: number): EnumCardNode {
  return {
    id,
    type: 'enumCard',
    position: { x, y },
    style: { width: 240, height: 120 },
    data: {
      title: '状态字典',
      color: 'purple',
      enumItems: [{ code: '1', label: '启用' }],
      handlersRef: { current: { onUpdateData: () => {}, onResizeEnd: () => {} } },
    },
  };
}

describe('ER 撤回栈、单表覆盖、锁定与多对象组合', () => {
  test('轻快照共享 entity 引用且隔离坐标/临时视图覆盖', () => {
    const t1 = makeTableNode('sys_org', 100, 200, {
      compactOverride: false,
      commentsOverride: true,
      locked: true,
      bundleId: 'bundle-1',
    });
    const snap = cloneERHistorySnapshot([t1], [], '移动表');
    const s1 = snap.nodes[0] as TableFlowNode;

    // 共享重型 entity 引用实现零卡顿
    expect(s1.data.entity).toBe(t1.data.entity);
    // 坐标深隔离，防止原地修改污染快照
    t1.position.x = 999;
    expect(s1.position.x).toBe(100);
    // 纯阅读态临时覆盖不进入历史栈，持久化锁与组合归属完整保留
    expect(s1.data.compactOverride).toBeUndefined();
    expect(s1.data.commentsOverride).toBeUndefined();
    expect(s1.data.locked).toBe(true);
    expect(s1.data.bundleId).toBe('bundle-1');
  });

  test('Undo / Redo 完整状态机与步数上限淘汰', () => {
    let stacks = createEmptyERHistory();
    const n0 = makeTableNode('t1', 0, 0);
    const n1 = makeTableNode('t1', 100, 0);
    const n2 = makeTableNode('t1', 200, 0);

    stacks = pushERHistory(stacks, cloneERHistorySnapshot([n0], [], '步骤1'), 2);
    stacks = pushERHistory(stacks, cloneERHistorySnapshot([n1], [], '步骤2'), 2);
    stacks = pushERHistory(stacks, cloneERHistorySnapshot([n2], [], '步骤3'), 2);
    // 超出 maxSteps=2 自动淘汰最旧的「步骤1」
    expect(stacks.past.map((s) => s.label)).toEqual(['步骤2', '步骤3']);

    const cur = [makeTableNode('t1', 300, 0)];
    const u1 = popERUndo(stacks, cur, []);
    expect(u1.restored?.label).toBe('步骤3');
    expect((u1.restored?.nodes[0] as TableFlowNode).position.x).toBe(200);
    expect(u1.stacks.future.length).toBe(1);

    const r1 = popERRedo(u1.stacks, u1.restored!.nodes, []);
    expect(r1.restored?.label).toBe('步骤3');
    expect((r1.restored?.nodes[0] as TableFlowNode).position.x).toBe(300);

    // 撤回后再执行新操作，清空重做栈
    const u2 = popERUndo(r1.stacks, r1.restored!.nodes, []);
    const pushed = pushERHistory(u2.stacks, cloneERHistorySnapshot(u2.restored!.nodes, [], '新分支'));
    expect(pushed.future.length).toBe(0);
  });

  test('恢复快照时正确对齐全局锁定与单对象锁定的 draggable/deletable', () => {
    const tLocked = makeTableNode('t_locked', 10, 10, { locked: true });
    const tFree = makeTableNode('t_free', 200, 10, { locked: false });

    const unlockedCanvas = hydrateRestoredNodes([tLocked, tFree], {
      showComments: true,
      compactColumns: false,
      layoutLocked: false,
    });
    expect(unlockedCanvas[0]!.draggable).toBe(false);
    expect(unlockedCanvas[0]!.deletable).toBe(false);
    expect(unlockedCanvas[1]!.draggable).toBe(true);
    expect(unlockedCanvas[1]!.deletable).toBe(true);

    const lockedCanvas = hydrateRestoredNodes([tLocked, tFree], {
      showComments: true,
      compactColumns: false,
      layoutLocked: true,
    });
    expect(lockedCanvas[1]!.draggable).toBe(false);
    expect(lockedCanvas[1]!.deletable).toBe(false);
    expect(lockedCanvas[1]!.data.layoutLocked).toBe(true);
  });

  test('多对象无框组合、解组与 SavedERPayload 无损持久化', () => {
    const t1 = makeTableNode('biz_order', 100, 100, { locked: true });
    const e1 = makeEnumNode('enum-order', 420, 100);
    const bundled = applyBundleToNodes([t1, e1], new Set(['biz_order', 'enum-order']), 'bundle-a');

    expect(bundled[0]!.data.bundleId).toBe('bundle-a');
    expect(bundled[1]!.data.bundleId).toBe('bundle-a');

    const payload = serializeCanvasToPayload(bundled, [], {
      showComments: false,
      hideIsolated: false,
      compactColumns: true,
      edgeLabelMode: 'compact',
      notation: 'crowsfoot',
      hideLegend: false,
      layoutLocked: true,
    });
    expect(payload.nodes[0]!.locked).toBe(true);
    expect(payload.nodes[0]!.bundleId).toBe('bundle-a');
    expect(payload.annotations?.[0]!.bundleId).toBe('bundle-a');
    expect(payload.options.layoutLocked).toBe(true);

    const unbundled = unbundleByBundleId(bundled, 'bundle-a');
    expect(unbundled[0]!.data.bundleId).toBeUndefined();
    expect(unbundled[1]!.data.bundleId).toBeUndefined();
  });

  test('单表临时展开全列与备注覆盖生效并同步恢复列级连线 Handle', () => {
    const t1 = makeTableNode('t1', 0, 0, { compactColumns: true, showComments: false });
    expect(getEffectiveCompact(t1.data)).toBe(true);
    expect(getEffectiveShowComments(t1.data)).toBe(false);

    const t1Expanded = makeTableNode('t1', 0, 0, {
      compactColumns: true,
      showComments: false,
      compactOverride: false,
      commentsOverride: true,
    });
    expect(getEffectiveCompact(t1Expanded.data)).toBe(false);
    expect(getEffectiveShowComments(t1Expanded.data)).toBe(true);

    const edge: ERFlowEdge = {
      id: 'e1',
      source: 't1',
      target: 't2',
      sourceHandle: 'col-r:remark',
      targetHandle: 'col-l:id',
      data: { origin: 'custom', sourceColumn: 'remark', targetColumn: 'id' },
    };
    const t2 = makeTableNode('t2', 400, 0);

    // 折叠态下 remark 未显示在关键列中且未在 linkedCols 时退化为表头锚点；单表展开后自动回落到 col-r:remark
    const foldedHandles = resolveEffectiveEdgeHandles(edge, new Map<string, ERCanvasNode>([['t1', t1], ['t2', t2]]));
    expect(foldedHandles.sourceHandle).toBe('tbl-r');

    const expandedHandles = resolveEffectiveEdgeHandles(
      edge,
      new Map<string, ERCanvasNode>([['t1', t1Expanded], ['t2', t2]]),
    );
    expect(expandedHandles.sourceHandle).toBe('col-r:remark');
  });

  test('从库刷新全保真继承列级 semantic_tags 且去重已转正的 planned_fk 规划线', () => {
    const oldCols = [
      { name: 'id', data_type: 'bigint', nullable: false, is_primary_key: true, is_foreign_key: false, semantic_tags: ['business_key'] },
      { name: 'mobile_cipher', data_type: 'varchar(512)', nullable: true, is_primary_key: false, is_foreign_key: false, semantic_tags: ['encrypted', 'pii'] },
    ];
    const freshCols = [
      { name: 'id', data_type: 'bigint', nullable: false, is_primary_key: true, is_foreign_key: false, comment: '主键新注释' },
      { name: 'mobile_cipher', data_type: 'varchar(512)', nullable: true, is_primary_key: false, is_foreign_key: false, comment: '手机号密文新注释' },
      { name: 'remark', data_type: 'text', nullable: true, is_primary_key: false, is_foreign_key: false, comment: '新增字段' },
    ];
    const merged = preserveColumnSemanticTags(oldCols, freshCols);
    expect(merged.preservedCount).toBe(3);
    expect(merged.columns[0]!.comment).toBe('主键新注释');
    expect(merged.columns[0]!.semantic_tags).toEqual(['business_key']);
    expect(merged.columns[1]!.semantic_tags).toEqual(['encrypted', 'pii']);
    expect(merged.columns[2]!.semantic_tags).toBeUndefined();

    const freshFk: ERFlowEdge = {
      id: 'fk-real',
      source: 'public.orders',
      target: 'public.users',
      data: { origin: 'fk', sourceColumn: 'user_id', targetColumn: 'id' },
    };
    const plannedDuplicate: ERFlowEdge = {
      id: 'custom-planned-1',
      source: 'public.orders',
      target: 'public.users',
      data: { origin: 'custom', relationKind: 'planned_fk', sourceColumn: 'user_id', targetColumn: 'id' },
    };
    const logicalKeep: ERFlowEdge = {
      id: 'custom-logical-1',
      source: 'public.orders',
      target: 'public.users',
      data: { origin: 'custom', relationKind: 'logical', sourceColumn: 'user_id', targetColumn: 'id' },
    };
    const deduped = dedupePlannedFkEdgesCoveredByRealFk([freshFk], [plannedDuplicate, logicalKeep]);
    expect(deduped.removedCount).toBe(1);
    expect(deduped.edges.map((e) => e.id)).toEqual(['custom-logical-1']);
  });

  test('单模型多子视图自动跟随附着卡/交集分组框、双轨坐标隔离且 Undo 同步还原视图态', () => {
    const t1 = makeTableNode('public.sys_org', 500, 600);
    const t2 = makeTableNode('public.sys_user', 800, 600);
    const enumAttached = makeEnumNode('anno-enum-1', 520, 420);
    const enumUnrelated = makeEnumNode('anno-enum-2', 900, 420);
    const grpOverlap: GroupZoneNode = {
      id: 'anno-grp-1',
      type: 'groupZone',
      position: { x: 460, y: 560 },
      style: { width: 420, height: 260 },
      data: {
        title: '组织与用户域',
        color: 'blue',
        borderStyle: 'dashed',
        members: ['public.sys_org', 'public.sys_user'],
        handlersRef: { current: { onUpdateData: () => {}, onResizeEnd: () => {} } },
      },
    };
    const annoEdge: ERFlowEdge = {
      id: 'e-anno-1',
      source: 'anno-enum-1',
      target: 'public.sys_org',
      data: { origin: 'annotation' },
    };
    const view: SavedERView = {
      id: 'view-org',
      name: '仅组织域',
      visibleNodeIds: ['public.sys_org'],
      positions: { 'public.sys_org': { x: 500, y: 600 } },
    };
    const allNodes: ERCanvasNode[] = [t1, t2, enumAttached, enumUnrelated, grpOverlap];
    const vis = computeEffectiveViewVisibleSet(view, allNodes, [annoEdge]);

    expect(vis.has('public.sys_org')).toBe(true);
    expect(vis.has('anno-enum-1')).toBe(true); // 附着于可见表自动跟随
    expect(vis.has('anno-grp-1')).toBe(true);  // 含交集可见表的分组框自动跟随
    expect(vis.has('public.sys_user')).toBe(false);
    expect(vis.has('anno-enum-2')).toBe(false);

    // 落盘序列化：overridePositions 强行还原全量主坐标，绝不被子视图坐标污染
    const masterPayload = serializeCanvasToPayload(
      allNodes,
      [annoEdge],
      {
        showComments: false,
        hideIsolated: false,
        compactColumns: true,
        edgeLabelMode: 'compact',
        notation: 'crowsfoot',
        hideLegend: false,
      },
      {
        overridePositions: { 'public.sys_org': { x: 100, y: 120 } },
        views: [view],
      },
    );
    expect(masterPayload.nodes.find((n) => n.id === 'public.sys_org')?.position).toEqual({ x: 100, y: 120 });
    expect(masterPayload.views?.[0]?.positions?.['public.sys_org']).toEqual({ x: 500, y: 600 });

    // 子视图导出序列化：onlyVisibleIds 仅输出当前子视图内的表和裁剪后的分组框成员
    const viewPayload = serializeCanvasToPayload(
      allNodes,
      [annoEdge],
      {
        showComments: false,
        hideIsolated: false,
        compactColumns: true,
        edgeLabelMode: 'compact',
        notation: 'crowsfoot',
        hideLegend: false,
      },
      { onlyVisibleIds: vis },
    );
    expect(viewPayload.nodes.map((n) => n.id)).toEqual(['public.sys_org']);
    const savedGrp = viewPayload.annotations?.find((a) => a.id === 'anno-grp-1');
    expect(savedGrp?.data.members).toEqual(['public.sys_org']);

    // Undo / Redo 同步还原 viewMeta（activeViewId / views / masterPositions）
    let stacks = createEmptyERHistory();
    const snapBefore = cloneERHistorySnapshot(allNodes, [annoEdge], '切至子视图', {
      activeViewId: null,
      views: [],
      masterPositions: { 'public.sys_org': { x: 100, y: 120 } },
    });
    stacks = pushERHistory(stacks, snapBefore);
    const undone = popERUndo(stacks, allNodes, [annoEdge], {
      activeViewId: 'view-org',
      views: [view],
      masterPositions: { 'public.sys_org': { x: 100, y: 120 } },
    });
    expect(undone.restored?.viewMeta?.activeViewId).toBeNull();
    expect(undone.restored?.viewMeta?.views).toEqual([]);
    const redone = popERRedo(undone.stacks, allNodes, [annoEdge], undone.restored?.viewMeta);
    expect(redone.restored?.viewMeta?.activeViewId).toBe('view-org');
    expect(redone.restored?.viewMeta?.views.length).toBe(1);
  });
});
