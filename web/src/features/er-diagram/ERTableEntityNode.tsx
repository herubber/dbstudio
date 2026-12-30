import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  Handle,
  NodeResizeControl,
  Position,
  ResizeControlVariant,
  useUpdateNodeInternals,
  type Node,
  type NodeProps,
} from '@xyflow/react';
import {
  BookOpen,
  ChevronDown,
  ChevronRight,
  Clock,
  Copy,
  CopyPlus,
  EyeOff,
  Filter,
  Fingerprint,
  KeyRound,
  Link2,
  Lock,
  MessageSquareText,
  MoreHorizontal,
  MoveHorizontal,
  Pencil,
  Rows3,
  Search,
  ShieldCheck,
  Table2,
  Trash2,
  Unlink,
  Unlock,
  Wrench,
  Zap,
} from 'lucide-react';
import type { ERNode } from '@/shared/api/types';
import { formatCompactDataType } from '@/shared/lib/sqlTypeFormat';
import { ANNOTATION_PALETTES, type TableAccentColorKey } from './erAnnotations';

export { formatCompactDataType };
import { formatEntitySourceBadge, isExternalRefEntity } from './erCrossDbUtils';
import { EMPTY_STR_ARR, useERScenarioStore } from './erScenarioStore';

export const DEFAULT_CARD_WIDTH_COMMENTS = 308;
export const DEFAULT_CARD_WIDTH_COMPACT = 256;

export interface TableNodeActionHandlers {
  onToggleCollapse: (nodeId: string) => void;
  onToggleNodeCompact?: (nodeId: string) => void;
  onToggleNodeComments?: (nodeId: string) => void;
  onToggleNodeLock?: (nodeId: string) => void;
  onUnbundleNode?: (nodeId: string) => void;
  onEditDraftTable?: (nodeId: string) => void;
  onCloneTableAsDraft?: (nodeId: string) => void;
  onRemoveTableFromCanvas?: (nodeId: string) => void;
  onOpenTableData?: (entity: ERNode) => void;
  onOpenTableDesigner?: (entity: ERNode) => void;
  onCopyTableDDL?: (entity: ERNode) => void;
  onOpenNodeScenarios?: (nodeId: string) => void;
  onOpenNodeInspector?: (nodeId: string) => void;
  onNodeResizeStart?: () => void;
  onNodeResizeEnd: () => void;
}

export type TableFlowNodeData = {
  tabId?: string;
  entity: ERNode;
  highlighted: boolean;
  showComments: boolean;
  showSchemaBadge: boolean;
  collapsed: boolean;
  compactColumns: boolean;
  /** 受众视图模式：developer(研发技术视图) | business(大白话业务视图：表头主显中文名，自动折叠审计列) */
  audienceMode?: 'developer' | 'business';
  /** 单表纯阅读态临时覆盖：undefined 跟随全局；false 强制展开全列；true 强制仅关键列 */
  compactOverride?: boolean;
  /** 单表纯阅读态临时覆盖：undefined 跟随全局；true 强制显示注释；false 强制隐藏注释 */
  commentsOverride?: boolean;
  /** 单对象锁定态（禁止拖动/缩放/删除） */
  locked?: boolean;
  /** 画布全局布局锁定态 */
  layoutLocked?: boolean;
  /** 多对象无框组合 ID */
  bundleId?: string;
  /** 同组合其他成员被选中时的共振高亮提示 */
  bundleHighlighted?: boolean;
  accentColor?: TableAccentColorKey;
  primaryConnId?: string;
  linkedCols: string[];
  /** 当前选中连线映射到的本表字段名列表（用于在表卡片中联动高亮对应字段） */
  activeEdgeCols: string[];
  canQuickOpen: boolean;
  handlersRef: React.MutableRefObject<TableNodeActionHandlers>;
};

export function getEffectiveCompact(data: Pick<TableFlowNodeData, 'compactColumns' | 'compactOverride'>): boolean {
  return data.compactOverride !== undefined ? data.compactOverride : data.compactColumns;
}

export function getEffectiveShowComments(data: Pick<TableFlowNodeData, 'showComments' | 'commentsOverride'>): boolean {
  return data.commentsOverride !== undefined ? data.commentsOverride : data.showComments;
}

export type TableFlowNode = Node<TableFlowNodeData, 'tableEntity'>;

export function colHandleId(side: 'l' | 'r', colName: string): string {
  return `col-${side}:${colName}`;
}

export function parseHandleColumn(handleId?: string | null): string {
  if (!handleId) return '';
  if (handleId.startsWith('col-l:')) return handleId.slice(6);
  if (handleId.startsWith('col-r:')) return handleId.slice(6);
  return '';
}

const BOILERPLATE_AUDIT_COLUMNS = new Set([
  'is_del', 'is_deleted', 'del_flag', 'deleted',
  'deleted_at', 'delete_time', 'delete_by', 'deleted_by',
  'insert_time', 'create_time', 'created_at', 'gmt_create',
  'update_time', 'updated_at', 'gmt_modified',
  'create_by', 'created_by', 'creator', 'creator_id',
  'update_by', 'updated_by', 'updater', 'updater_id',
  'operator', 'operator_id',
  'version', 'revision', 'opt_lock',
]);

export function isBoilerplateAuditColumn(colName: string): boolean {
  return BOILERPLATE_AUDIT_COLUMNS.has(colName.trim().toLowerCase());
}

export function getBusinessDisplayLabel(comment: string | undefined | null, fallback: string): string {
  const c = (comment ?? '').trim();
  if (!c) return fallback;
  let head = c;
  for (const sep of ['\n', '。', '；', ';']) {
    const idx = head.indexOf(sep);
    if (idx > 0) head = head.slice(0, idx).trim();
  }
  return head || fallback;
}

/** 获取某张表在当前视图模式下的可见列列表（聚光灯激活时自动临时展开场景聚焦列；business 模式自动折叠通用审计列） */
export function getVisibleEntityColumns(
  entity: ERNode,
  compactColumns: boolean,
  linkedCols: string[],
  focusCols: string[] = EMPTY_STR_ARR,
  audienceMode: 'developer' | 'business' = 'developer',
) {
  const linkedSet = new Set(linkedCols.map((c) => c.toLowerCase()));
  for (const fc of focusCols) {
    if (fc) linkedSet.add(fc.toLowerCase());
  }
  let baseCols = entity.columns;
  if (audienceMode === 'business') {
    const nonAudit = entity.columns.filter(
      (c) =>
        c.is_primary_key ||
        c.is_foreign_key ||
        (c.semantic_tags?.length ?? 0) > 0 ||
        linkedSet.has(c.name.toLowerCase()) ||
        !isBoilerplateAuditColumn(c.name),
    );
    if (nonAudit.length > 0) baseCols = nonAudit;
  }
  if (!compactColumns) return baseCols;
  const filtered = baseCols.filter(
    (c) =>
      c.is_primary_key ||
      c.is_foreign_key ||
      (audienceMode === 'business' && (c.semantic_tags?.length ?? 0) > 0) ||
      linkedSet.has(c.name.toLowerCase()),
  );
  return filtered.length > 0 ? filtered : baseCols.slice(0, 4);
}

export function getNodeActualWidth(node: TableFlowNode, showComments: boolean): number {
  const measured = node.measured?.width;
  if (typeof measured === 'number' && measured >= 180) return Math.round(measured);
  if (typeof node.width === 'number' && node.width >= 180) return Math.round(node.width);
  const styleW = node.style?.width;
  if (typeof styleW === 'number' && styleW >= 180) return Math.round(styleW);
  return showComments ? DEFAULT_CARD_WIDTH_COMMENTS : DEFAULT_CARD_WIDTH_COMPACT;
}

export function getTableNodeApproxHeight(node: TableFlowNode, showComments: boolean): number {
  const measured = node.measured?.height;
  if (typeof measured === 'number' && measured >= 30) return Math.round(measured);
  if (node.data.collapsed) return 34;
  const effCompact = getEffectiveCompact(node.data);
  const effComments = node.data.commentsOverride !== undefined ? node.data.commentsOverride : showComments;
  const visibleCols = getVisibleEntityColumns(
    node.data.entity,
    effCompact,
    node.data.linkedCols,
    EMPTY_STR_ARR,
    node.data.audienceMode ?? 'developer',
  );
  const hiddenCount = Math.max(0, node.data.entity.columns.length - visibleCols.length);
  let h = 34;
  if (effComments && node.data.entity.comment) h += 22;
  for (const c of visibleCols) {
    h += effComments && c.comment ? 36 : 23;
  }
  if (hiddenCount > 0) h += 22;
  return Math.max(52, h + 8);
}

/** 增强型离线表实体卡片节点（React.memo 化，支持 8 色表头色标、单表全列/备注覆盖、精简更多菜单、锁定与无框组合） */
export const TableEntityNode = memo(function TableEntityNode({
  id,
  data,
  selected,
}: NodeProps<TableFlowNode>) {
  const {
    tabId,
    entity,
    highlighted,
    showComments,
    showSchemaBadge,
    collapsed,
    compactColumns,
    audienceMode = 'developer',
    compactOverride,
    commentsOverride,
    locked,
    layoutLocked,
    bundleId,
    bundleHighlighted,
    accentColor,
    primaryConnId,
    linkedCols,
    activeEdgeCols,
    canQuickOpen,
    handlersRef,
  } = data;

  const updateNodeInternals = useUpdateNodeInternals();
  const [menuOpen, setMenuOpen] = useState(false);
  const [menuPos, setMenuPos] = useState<{ left: number; top: number; openUp: boolean } | null>(null);
  const menuBtnRef = useRef<HTMLButtonElement | null>(null);
  const menuPopoverRef = useRef<HTMLDivElement | null>(null);

  const openMenuAtButton = () => {
    const btn = menuBtnRef.current;
    if (!btn) {
      setMenuOpen(false);
      return;
    }
    const rect = btn.getBoundingClientRect();
    const menuW = 196;
    const estMenuH = 290;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const left = Math.max(8, Math.min(vw - menuW - 8, rect.right - menuW));
    const spaceBelow = vh - rect.bottom - 8;
    const openUp = spaceBelow < estMenuH && rect.top > spaceBelow;
    const top = openUp ? Math.max(8, rect.top - 4) : Math.min(vh - 8, rect.bottom + 4);
    setMenuPos({ left: Math.round(left), top: Math.round(top), openUp });
    setMenuOpen(true);
  };

  useEffect(() => {
    if (!menuOpen) return;
    const onDown = (e: MouseEvent) => {
      const target = e.target as globalThis.Node | null;
      if (
        (menuBtnRef.current && target && menuBtnRef.current.contains(target)) ||
        (menuPopoverRef.current && target && menuPopoverRef.current.contains(target))
      ) {
        return;
      }
      setMenuOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenuOpen(false);
    };
    const onViewportChange = () => setMenuOpen(false);
    window.addEventListener('mousedown', onDown, true);
    window.addEventListener('keydown', onKey);
    window.addEventListener('wheel', onViewportChange, true);
    window.addEventListener('resize', onViewportChange);
    return () => {
      window.removeEventListener('mousedown', onDown, true);
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('wheel', onViewportChange, true);
      window.removeEventListener('resize', onViewportChange);
    };
  }, [menuOpen]);

  const effectiveCompact = getEffectiveCompact({ compactColumns, compactOverride });
  const effectiveShowComments = getEffectiveShowComments({ showComments, commentsOverride });
  const hasCompactOverride = compactOverride !== undefined && compactOverride !== compactColumns;
  const hasCommentsOverride = commentsOverride !== undefined && commentsOverride !== showComments;
  const isEditLocked = Boolean(locked || layoutLocked);
  const hasAnyComment = useMemo(
    () => Boolean(entity.comment?.trim() || entity.columns.some((c) => Boolean(c.comment?.trim()))),
    [entity.columns, entity.comment],
  );

  // 按 (tabId, id) 细粒度订阅场景与聚光灯派生状态：无关表切换聚光灯时 0 次 re-render
  const focusCols = useERScenarioStore(
    (s) => (tabId ? s.tabs[tabId]?.focusColsByNode[id] : undefined) ?? EMPTY_STR_ARR,
  );
  const scenarioRole = useERScenarioStore(
    (s) => (tabId ? s.tabs[tabId]?.roleByNode[id] : undefined) ?? '',
  );
  const scenarioCount = useERScenarioStore(
    (s) => (tabId ? s.tabs[tabId]?.scenarioCountByNode[id] : undefined) ?? 0,
  );
  const flashingCol = useERScenarioStore((s) => {
    const k = tabId ? s.tabs[tabId]?.flashingColKey : null;
    return k && k.startsWith(`${id}::`) ? k.slice(id.length + 2) : '';
  });

  const effectiveFocusCols = useMemo(() => {
    if (flashingCol && flashingCol !== '__table__') {
      return focusCols.includes(flashingCol) ? focusCols : [...focusCols, flashingCol];
    }
    return focusCols;
  }, [flashingCol, focusCols]);

  const isBusinessMode = audienceMode === 'business';
  const visibleCols = useMemo(
    () => getVisibleEntityColumns(entity, effectiveCompact, linkedCols, effectiveFocusCols, audienceMode),
    [entity, effectiveCompact, linkedCols, effectiveFocusCols, audienceMode],
  );

  // 计算如果按仅关键列折叠会隐藏多少列（供单表临时展开时判断是否显示底部「收起普通列」条）
  const collapsibleColCount = useMemo(() => {
    if (effectiveCompact) return 0;
    const compactList = getVisibleEntityColumns(entity, true, linkedCols, effectiveFocusCols, audienceMode);
    return Math.max(0, entity.columns.length - compactList.length);
  }, [audienceMode, effectiveCompact, effectiveFocusCols, entity, linkedCols]);

  // 单表切换全列/备注/受众模式或聚光灯临时展开聚焦列时，重算 React Flow 节点 Handle 偏移避免连线错位
  const layoutSig = `${effectiveCompact ? 1 : 0}:${effectiveShowComments ? 1 : 0}:${isBusinessMode ? 1 : 0}:${effectiveFocusCols.join(',')}`;
  const prevLayoutSigRef = useRef(layoutSig);
  useLayoutEffect(() => {
    if (prevLayoutSigRef.current !== layoutSig) {
      prevLayoutSigRef.current = layoutSig;
      if (!collapsed) {
        updateNodeInternals(id);
      }
    }
  }, [collapsed, id, layoutSig, updateNodeInternals]);

  const hiddenColCount = Math.max(0, entity.columns.length - visibleCols.length);
  const linkedSet = useMemo(() => new Set(linkedCols.map((c) => c.toLowerCase())), [linkedCols]);
  const activeEdgeSet = useMemo(() => new Set(activeEdgeCols.map((c) => c.toLowerCase())), [activeEdgeCols]);
  const focusSet = useMemo(() => new Set(focusCols.map((c) => c.toLowerCase())), [focusCols]);

  // 统计高价值隐含约束数（CHECK 约束 + 条件部分索引 WHERE / 操作符类 + 计算生成列）
  const specialConstraintCount = useMemo(() => {
    const checkCnt = entity.checks?.length ?? 0;
    const specialIdxCnt = (entity.indexes ?? []).filter((ix) => Boolean(ix.where || ix.op_class)).length;
    const genColCnt = entity.columns.filter((c) => Boolean(c.generated_expr)).length;
    return checkCnt + specialIdxCnt + genColCnt;
  }, [entity.checks, entity.columns, entity.indexes]);

  const isDraft = Boolean(entity.is_draft);
  const isExternal = isExternalRefEntity(entity);
  const sourceBadge = isExternal ? formatEntitySourceBadge(entity, primaryConnId ?? '') : '';
  const accentPal = accentColor ? ANNOTATION_PALETTES[accentColor] : undefined;
  const isTableFlashing = flashingCol === '__table__';

  return (
    <div
      className={`er-table-card group/card relative w-full rounded-lg border shadow-md bg-[var(--bg-surface)] text-[var(--text-primary)] overflow-visible ${
        isTableFlashing ? 'er-col-flashing' : ''
      } ${
        isDraft ? 'border-dashed' : ''
      } ${
        highlighted
          ? 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/45'
          : selected
            ? isDraft
              ? 'border-amber-400 ring-1 ring-amber-400/40'
              : isExternal
                ? 'border-cyan-400 ring-1 ring-cyan-400/40'
                : 'border-[var(--accent-primary)]/80'
            : bundleHighlighted
              ? 'border-cyan-400/75 ring-1 ring-cyan-400/45'
              : isDraft
                ? 'border-amber-500/75'
                : isExternal
                  ? 'border-cyan-500/60'
                  : 'border-[var(--border-strong)]'
      }`}
      style={
        !highlighted && !isDraft && accentPal
          ? { borderColor: selected ? accentPal.swatch : accentPal.border }
          : undefined
      }
    >
      {/* 顶部 3.5px 业务域表头色标强调条 */}
      {accentPal && (
        <div
          className="h-[3.5px] w-full rounded-t-[7px]"
          style={{ backgroundColor: accentPal.swatch }}
        />
      )}

      {/* 仅横向缩放的右下角手柄（锁定态禁用） */}
      {!isEditLocked && (
        <NodeResizeControl
          position="bottom-right"
          variant={ResizeControlVariant.Handle}
          resizeDirection="horizontal"
          minWidth={220}
          maxWidth={680}
          onResizeStart={() => handlersRef.current.onNodeResizeStart?.()}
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
      )}

      {/* 表头级左右连接锚点 + 折叠 + 独立视图开关与精简更多菜单 */}
      <div
        onDoubleClick={(e) => {
          if (isDraft && !isEditLocked) {
            e.stopPropagation();
            handlersRef.current.onEditDraftTable?.(id);
          }
        }}
        className={`relative px-2 py-1.5 border-[var(--border-subtle)] flex items-center gap-1 ${
          collapsed ? (accentPal ? 'rounded-b-lg' : 'rounded-lg') : `${accentPal ? '' : 'rounded-t-lg'} border-b`
        }`}
        style={{
          backgroundColor: accentPal ? accentPal.groupHeaderBg : 'var(--bg-elevated)',
        }}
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

        <Table2
          className="w-3.5 h-3.5 shrink-0"
          style={{
            color: accentPal
              ? accentPal.swatch
              : isDraft
                ? '#fbbf24'
                : 'var(--accent-primary)',
          }}
        />
        <span
          className="font-semibold text-xs truncate flex-1"
          title={
            isDraft
              ? `${entity.schema ? `${entity.schema}.` : ''}${entity.table}（双击表头可编辑草稿表结构）`
              : entity.schema
                ? `${entity.schema}.${entity.table}`
                : entity.table
          }
        >
          {isBusinessMode ? (
            getBusinessDisplayLabel(entity.comment, entity.table)
          ) : (
            <>
              {showSchemaBadge && entity.schema && (
                <span className="text-[10px] font-normal text-amber-400 mr-0.5">{entity.schema}.</span>
              )}
              {entity.table}
            </>
          )}
        </span>
        {locked && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              if (!layoutLocked) handlersRef.current.onToggleNodeLock?.(id);
            }}
            className="nodrag nopan p-0.5 rounded bg-amber-500/18 border border-amber-400/45 text-amber-300 hover:bg-amber-500/30 cursor-pointer shrink-0"
            title={layoutLocked ? '已锁定此表位置（画布当前也处于全局锁定态）' : '已锁定此表位置（点击解锁）'}
          >
            <Lock className="w-2.5 h-2.5" />
          </button>
        )}
        {bundleId && (
          <span
            className="p-0.5 rounded bg-cyan-500/15 border border-cyan-400/40 text-cyan-300 shrink-0"
            title="已加入多对象组合（拖动任一成员整组同步移动；按住 Alt 拖动可单独微调）"
          >
            <Link2 className="w-2.5 h-2.5" />
          </span>
        )}
        {isDraft && (
          <span
            className="px-1 py-0.2 rounded bg-amber-500/20 border border-amber-500/45 text-amber-300 text-[9.5px] font-medium shrink-0"
            title="设计态草稿表（双击表头或从「···」编辑字段）"
          >
            草稿
          </span>
        )}
        {!isDraft && sourceBadge && (
          <span
            className="px-1 py-0.2 rounded bg-cyan-500/15 border border-cyan-500/45 text-cyan-300 text-[9.5px] font-mono-code max-w-[96px] truncate shrink-0"
            title={`外部库只读引用表 · 来源：${sourceBadge}${entity.source_driver ? ` (${entity.source_driver})` : ''}（不参与主库 DDL 落库）`}
          >
            {sourceBadge}
          </span>
        )}
        {scenarioCount > 0 && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              handlersRef.current.onOpenNodeScenarios?.(id);
            }}
            className="nodrag nopan inline-flex items-center gap-0.5 px-1 py-0.2 rounded bg-sky-500/18 hover:bg-sky-500/32 border border-sky-400/45 text-sky-300 text-[9.5px] font-medium cursor-pointer shrink-0 transition-colors"
            title={`该表关联了 ${scenarioCount} 个业务场景用例（点击在右侧抽屉查看并开启聚光灯）`}
          >
            <BookOpen className="w-2.5 h-2.5" />
            <span>{scenarioCount}</span>
          </button>
        )}
        {specialConstraintCount > 0 && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              handlersRef.current.onOpenNodeInspector?.(id);
            }}
            className="nodrag nopan inline-flex items-center gap-0.5 px-1 py-0.2 rounded bg-amber-500/16 hover:bg-amber-500/28 border border-amber-400/45 text-amber-300 text-[9.5px] font-medium cursor-pointer shrink-0 transition-colors"
            title={`含 ${specialConstraintCount} 项高级约束/部分唯一索引/生成列（点击在右侧检视面板查看）`}
          >
            <Zap className="w-2.5 h-2.5" />
            <span>{specialConstraintCount}</span>
          </button>
        )}

        {/* 右上角独立视图切换（仅关键列 / 显示备注）+ 精简「···」更多操作菜单 */}
        <div className="nodrag nopan flex items-center gap-0.5 shrink-0">
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              handlersRef.current.onToggleNodeCompact?.(id);
            }}
            className={`p-0.5 rounded border transition-all cursor-pointer ${
              hasCompactOverride
                ? effectiveCompact
                  ? 'border-amber-400/60 bg-amber-500/22 text-amber-300 opacity-100'
                  : 'border-sky-400/60 bg-sky-500/22 text-sky-300 opacity-100'
                : effectiveCompact
                  ? 'border-transparent text-amber-300/80 hover:bg-[var(--bg-hover)] hover:text-amber-200 opacity-55 group-hover/card:opacity-100'
                  : 'border-transparent text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] opacity-45 group-hover/card:opacity-100'
            }`}
            title={
              effectiveCompact
                ? '当前仅显示关键列 · 点击临时展开此表全部列（纯阅读态，不影响其他表）'
                : '当前显示全部列 · 点击临时切回仅关键列（纯阅读态，不影响其他表）'
            }
          >
            <Filter className="w-3 h-3" />
          </button>

          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              handlersRef.current.onToggleNodeComments?.(id);
            }}
            className={`p-0.5 rounded border transition-all cursor-pointer ${
              hasCommentsOverride
                ? effectiveShowComments
                  ? 'border-sky-400/60 bg-sky-500/22 text-sky-300 opacity-100'
                  : 'border-slate-400/50 bg-slate-500/20 text-slate-300 opacity-100'
                : effectiveShowComments
                  ? 'border-transparent text-sky-300/80 hover:bg-[var(--bg-hover)] hover:text-sky-200 opacity-55 group-hover/card:opacity-100'
                  : 'border-transparent text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] opacity-45 group-hover/card:opacity-100'
            }`}
            title={
              !hasAnyComment
                ? '该表当前快照暂无表/字段注释（可点顶部「从库刷新」或在表设计器补充 COMMENT）'
                : effectiveShowComments
                  ? '当前显示表/字段注释 · 点击临时隐藏本表注释'
                  : '当前隐藏注释 · 点击临时显示本表与字段注释（纯阅读态，不影响其他表）'
            }
          >
            <MessageSquareText className="w-3 h-3" />
          </button>

          <div className="relative">
            <button
              ref={menuBtnRef}
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                if (menuOpen) {
                  setMenuOpen(false);
                } else {
                  openMenuAtButton();
                }
              }}
              className={`p-0.5 rounded transition-all cursor-pointer ${
                menuOpen
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] opacity-100'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] opacity-60 group-hover/card:opacity-100'
              }`}
              title="更多表操作（检视 / 数据 / 设计器 / DDL / 锁定 / 移出画布）"
            >
              <MoreHorizontal className="w-3.5 h-3.5" />
            </button>

            {menuOpen && menuPos && typeof document !== 'undefined' &&
              createPortal(
                <div
                  ref={menuPopoverRef}
                  onClick={(e) => e.stopPropagation()}
                  onMouseDown={(e) => e.stopPropagation()}
                  style={{
                    left: `${menuPos.left}px`,
                    top: `${menuPos.top}px`,
                    transform: menuPos.openUp ? 'translateY(-100%)' : undefined,
                  }}
                  className="fixed w-[196px] rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl py-1 z-[9999] text-xs text-[var(--text-primary)]"
                >
                <button
                  type="button"
                  onClick={() => {
                    setMenuOpen(false);
                    handlersRef.current.onOpenNodeInspector?.(id);
                  }}
                  className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                >
                  <ShieldCheck className="w-3.5 h-3.5 text-sky-400 shrink-0" />
                  <span>检视完整字段与约束</span>
                </button>

                <button
                  type="button"
                  disabled={Boolean(layoutLocked)}
                  onClick={() => {
                    setMenuOpen(false);
                    handlersRef.current.onToggleNodeLock?.(id);
                  }}
                  className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] disabled:opacity-40 text-left cursor-pointer"
                  title={layoutLocked ? '画布当前处于全局锁定态，请先解锁画布' : undefined}
                >
                  {locked ? (
                    <Unlock className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                  ) : (
                    <Lock className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                  )}
                  <span>{locked ? '解锁此表位置' : '锁定此表位置'}</span>
                </button>

                {bundleId && (
                  <button
                    type="button"
                    disabled={Boolean(layoutLocked)}
                    onClick={() => {
                      setMenuOpen(false);
                      handlersRef.current.onUnbundleNode?.(id);
                    }}
                    className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] disabled:opacity-40 text-left cursor-pointer"
                  >
                    <Unlink className="w-3.5 h-3.5 text-cyan-400 shrink-0" />
                    <span>解除所在组合</span>
                  </button>
                )}

                <div className="my-1 border-t border-[var(--border-subtle)]" />

                {isDraft ? (
                  <button
                    type="button"
                    disabled={isEditLocked}
                    onClick={() => {
                      setMenuOpen(false);
                      handlersRef.current.onEditDraftTable?.(id);
                    }}
                    className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] disabled:opacity-40 text-left cursor-pointer"
                  >
                    <Pencil className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                    <span>编辑离线草稿表</span>
                  </button>
                ) : (
                  <>
                    {canQuickOpen && (
                      <>
                        <button
                          type="button"
                          onClick={() => {
                            setMenuOpen(false);
                            handlersRef.current.onOpenTableData?.(entity);
                          }}
                          className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                        >
                          <Rows3 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                          <span>打开表数据</span>
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            setMenuOpen(false);
                            handlersRef.current.onOpenTableDesigner?.(entity);
                          }}
                          className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                        >
                          <Wrench className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                          <span>可视化设计表结构</span>
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            setMenuOpen(false);
                            handlersRef.current.onCopyTableDDL?.(entity);
                          }}
                          className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                        >
                          <Copy className="w-3.5 h-3.5 text-emerald-400 shrink-0" />
                          <span>复制建表 DDL</span>
                        </button>
                      </>
                    )}
                    <button
                      type="button"
                      disabled={Boolean(layoutLocked)}
                      onClick={() => {
                        setMenuOpen(false);
                        handlersRef.current.onCloneTableAsDraft?.(id);
                      }}
                      className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-[var(--bg-hover)] disabled:opacity-40 text-left cursor-pointer"
                    >
                      <CopyPlus className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                      <span>克隆为草稿推演</span>
                    </button>
                  </>
                )}

                <div className="my-1 border-t border-[var(--border-subtle)]" />

                <button
                  type="button"
                  disabled={isEditLocked}
                  onClick={() => {
                    setMenuOpen(false);
                    handlersRef.current.onRemoveTableFromCanvas?.(id);
                  }}
                  className="w-full px-2.5 py-1.5 flex items-center gap-2 hover:bg-red-500/15 text-red-400 disabled:opacity-40 text-left cursor-pointer"
                  title={isEditLocked ? '锁定状态下不可移出，请先解锁' : undefined}
                >
                  <Trash2 className="w-3.5 h-3.5 shrink-0" />
                  <span>{isDraft ? '删除草稿表' : '移出画布（不删库表）'}</span>
                </button>
              </div>,
                document.body,
              )}
          </div>
        </div>

        <span className="text-[10px] text-[var(--text-muted)] shrink-0 pl-0.5">{entity.columns.length}</span>
      </div>

      {/* 激活聚光灯时的业务场景角色标签 */}
      {scenarioRole && (
        <div className="px-2.5 py-0.5 text-[10px] font-medium text-sky-300 bg-sky-500/14 border-b border-sky-400/30 flex items-center justify-between">
          <span className="truncate">角色：{scenarioRole}</span>
        </div>
      )}

      {/* 表级备注（业务视图下展示弱化物理表名副标签带） */}
      {!collapsed && isBusinessMode ? (
        <div
          className="er-lod-detail px-2.5 py-0.5 text-[10px] font-mono-code text-[var(--text-muted)] bg-[var(--bg-elevated)]/45 border-b border-[var(--border-subtle)]/70 truncate"
          title={entity.comment ? `${entity.table} — ${entity.comment}` : entity.table}
        >
          {entity.schema ? `${entity.schema}.${entity.table}` : entity.table}
        </div>
      ) : (
        !collapsed && effectiveShowComments && entity.comment && (
          <div
            className="er-lod-detail px-2.5 py-1 text-[10.5px] leading-snug text-[var(--text-secondary)] bg-[var(--bg-elevated)]/45 border-b border-[var(--border-subtle)]/70 break-words whitespace-normal"
            title={entity.comment}
          >
            {entity.comment}
          </div>
        )
      )}

      {/* 字段列表 */}
      {!collapsed && (
        <div className="er-lod-detail divide-y divide-[var(--border-subtle)]/40">
          {visibleCols.map((col) => {
            const colLow = col.name.toLowerCase();
            const isLinked = linkedSet.has(colLow);
            const isActiveEdgeCol = activeEdgeSet.has(colLow);
            const isScenarioFocus = focusSet.has(colLow);
            const isColFlashing = flashingCol === colLow;
            return (
              <div
                key={col.name}
                data-col-name={colLow}
                className={`group/col relative px-2.5 py-1 ${
                  isColFlashing
                    ? 'er-col-flashing'
                    : isActiveEdgeCol
                      ? 'bg-purple-500/20 ring-1 ring-inset ring-purple-400/55'
                      : isScenarioFocus
                        ? 'bg-sky-500/15 ring-1 ring-inset ring-sky-400/45'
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
                  className="!w-2 !h-2 !bg-sky-400 !border-[var(--bg-surface)] opacity-35 group-hover/card:opacity-80 group-hover/col:!opacity-100 transition-opacity"
                />
                <Handle
                  id={colHandleId('r', col.name)}
                  type="source"
                  position={Position.Right}
                  className="!w-2 !h-2 !bg-purple-400 !border-[var(--bg-surface)] opacity-35 group-hover/card:opacity-80 group-hover/col:!opacity-100 transition-opacity"
                />
                <div className={`flex items-center gap-2 text-[11px] min-w-0 ${isBusinessMode ? '' : 'font-mono-code'}`}>
                  <span className="w-3.5 shrink-0 inline-flex justify-center">
                    {col.is_primary_key ? (
                      <KeyRound className="w-3 h-3 text-[var(--accent-warning)]" />
                    ) : col.is_foreign_key || isLinked ? (
                      <Link2 className={`w-3 h-3 ${isActiveEdgeCol ? 'text-purple-300' : 'text-purple-400'}`} />
                    ) : null}
                  </span>
                  <span
                    className={`truncate flex-1 min-w-[68px] ${
                      isActiveEdgeCol
                        ? 'text-purple-200 font-semibold'
                        : isScenarioFocus
                          ? 'text-sky-200 font-semibold'
                          : 'text-[var(--text-primary)]'
                    }`}
                  >
                    {isBusinessMode ? getBusinessDisplayLabel(col.comment, col.name) : col.name}
                  </span>
                  {col.semantic_tags && col.semantic_tags.length > 0 && (
                    <span className="inline-flex items-center gap-0.5 shrink-0">
                      {col.semantic_tags.slice(0, 2).map((tag) => {
                        if (tag === 'encrypted') {
                          return (
                            <span
                              key={tag}
                              className="inline-flex items-center justify-center w-3.5 h-3.5 rounded bg-amber-500/18 text-amber-300"
                              title="密文存储 (encrypted)"
                            >
                              <Lock className="w-2.5 h-2.5" />
                            </span>
                          );
                        }
                        if (tag === 'blind_index') {
                          return (
                            <span
                              key={tag}
                              className="inline-flex items-center justify-center w-3.5 h-3.5 rounded bg-purple-500/18 text-purple-300"
                              title="盲索引 (blind_index)"
                            >
                              <Search className="w-2.5 h-2.5" />
                            </span>
                          );
                        }
                        if (tag === 'masked') {
                          return (
                            <span
                              key={tag}
                              className="inline-flex items-center justify-center w-3.5 h-3.5 rounded bg-cyan-500/18 text-cyan-300"
                              title="脱敏展示 (masked)"
                            >
                              <EyeOff className="w-2.5 h-2.5" />
                            </span>
                          );
                        }
                        if (tag === 'immutable') {
                          return (
                            <span
                              key={tag}
                              className="inline-flex items-center justify-center w-3.5 h-3.5 rounded bg-slate-500/25 text-slate-300"
                              title="历史不可变 (immutable)"
                            >
                              <Clock className="w-2.5 h-2.5" />
                            </span>
                          );
                        }
                        if (tag === 'business_key') {
                          return (
                            <span
                              key={tag}
                              className="inline-flex items-center justify-center w-3.5 h-3.5 rounded bg-emerald-500/18 text-emerald-300"
                              title="稳定业务键 (business_key)"
                            >
                              <Fingerprint className="w-2.5 h-2.5" />
                            </span>
                          );
                        }
                        return null;
                      })}
                      {col.semantic_tags.length > 2 && (
                        <span
                          className="text-[9px] text-[var(--text-muted)]"
                          title={col.semantic_tags.join(', ')}
                        >
                          +{col.semantic_tags.length - 2}
                        </span>
                      )}
                    </span>
                  )}
                  <span
                    className="text-[10px] font-mono-code text-[var(--text-muted)] shrink-0 max-w-[48%] truncate text-right"
                    title={isBusinessMode ? `${col.name} (${col.data_type})` : col.data_type}
                  >
                    {isBusinessMode ? col.name : formatCompactDataType(col.data_type)}
                  </span>
                </div>
                {!isBusinessMode && effectiveShowComments && col.comment && (
                  <div className="pl-5 pt-0.5 text-[10px] leading-snug text-[var(--text-secondary)] break-words whitespace-normal">
                    {col.comment}
                  </div>
                )}
              </div>
            );
          })}
          {hiddenColCount > 0 && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                handlersRef.current.onToggleNodeCompact?.(id);
              }}
              className="nodrag nopan w-full px-2.5 py-1 text-[10px] text-center text-[var(--text-muted)] hover:text-sky-300 bg-[var(--bg-elevated)]/25 hover:bg-sky-500/12 rounded-b-lg transition-colors cursor-pointer"
              title="点击仅对本表临时展开全部列（纯阅读态，不影响其他表布局）"
            >
              {isBusinessMode && !effectiveCompact
                ? `已折叠 ${hiddenColCount} 个通用审计字段`
                : `已折叠 ${hiddenColCount} 个普通列 · 点击展开全部`}
            </button>
          )}
          {hiddenColCount === 0 && hasCompactOverride && !effectiveCompact && collapsibleColCount > 0 && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                handlersRef.current.onToggleNodeCompact?.(id);
              }}
              className="nodrag nopan w-full px-2.5 py-1 text-[10px] text-center text-sky-300/90 hover:text-sky-200 bg-sky-500/10 hover:bg-sky-500/18 rounded-b-lg transition-colors cursor-pointer"
              title="点击收起普通列，恢复仅关键列紧凑态"
            >
              已临时展开全部列 · 点击收起 {collapsibleColCount} 个普通列
            </button>
          )}
        </div>
      )}
    </div>
  );
});
