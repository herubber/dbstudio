import { memo, useMemo } from 'react';
import {
  Handle,
  NodeResizeControl,
  Position,
  ResizeControlVariant,
  type Node,
  type NodeProps,
} from '@xyflow/react';
import {
  ChevronDown,
  ChevronRight,
  Copy,
  CopyPlus,
  KeyRound,
  Link2,
  MoveHorizontal,
  Pencil,
  Rows3,
  Table2,
  Wrench,
  X,
} from 'lucide-react';
import type { ERNode } from '@/shared/api/types';
import { ANNOTATION_PALETTES, type TableAccentColorKey } from './erAnnotations';
import { formatEntitySourceBadge, isExternalRefEntity } from './erCrossDbUtils';

export const DEFAULT_CARD_WIDTH_COMMENTS = 308;
export const DEFAULT_CARD_WIDTH_COMPACT = 256;

export interface TableNodeActionHandlers {
  onToggleCollapse: (nodeId: string) => void;
  onEditDraftTable?: (nodeId: string) => void;
  onCloneTableAsDraft?: (nodeId: string) => void;
  onRemoveTableFromCanvas?: (nodeId: string) => void;
  onOpenTableData?: (entity: ERNode) => void;
  onOpenTableDesigner?: (entity: ERNode) => void;
  onCopyTableDDL?: (entity: ERNode) => void;
  onNodeResizeEnd: () => void;
}

export type TableFlowNodeData = {
  entity: ERNode;
  highlighted: boolean;
  showComments: boolean;
  showSchemaBadge: boolean;
  collapsed: boolean;
  compactColumns: boolean;
  accentColor?: TableAccentColorKey;
  primaryConnId?: string;
  linkedCols: string[];
  /** 当前选中连线映射到的本表字段名列表（用于在表卡片中联动高亮对应字段） */
  activeEdgeCols: string[];
  canQuickOpen: boolean;
  handlersRef: React.MutableRefObject<TableNodeActionHandlers>;
};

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

/** 智能简写 PG/Kingbase/ANSI 等冗长类型名（悬停仍保留原始完整数据库类型名） */
export function formatCompactDataType(rawType: string): string {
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

/** 获取某张表在当前视图模式下的可见列列表 */
export function getVisibleEntityColumns(entity: ERNode, compactColumns: boolean, linkedCols: string[]) {
  if (!compactColumns) return entity.columns;
  const linkedSet = new Set(linkedCols.map((c) => c.toLowerCase()));
  const filtered = entity.columns.filter(
    (c) => c.is_primary_key || c.is_foreign_key || linkedSet.has(c.name.toLowerCase()),
  );
  return filtered.length > 0 ? filtered : entity.columns.slice(0, 4);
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
  const visibleCols = getVisibleEntityColumns(
    node.data.entity,
    node.data.compactColumns,
    node.data.linkedCols,
  );
  const hiddenCount = Math.max(0, node.data.entity.columns.length - visibleCols.length);
  let h = 34;
  if (showComments && node.data.entity.comment) h += 22;
  for (const c of visibleCols) {
    h += showComments && c.comment ? 36 : 23;
  }
  if (hiddenCount > 0) h += 22;
  return Math.max(52, h + 8);
}

/** 增强型离线表实体卡片节点（React.memo 化，支持 8 色表头色标、草稿表离线编辑与实表克隆推演） */
export const TableEntityNode = memo(function TableEntityNode({
  id,
  data,
  selected,
}: NodeProps<TableFlowNode>) {
  const {
    entity,
    highlighted,
    showComments,
    showSchemaBadge,
    collapsed,
    compactColumns,
    accentColor,
    primaryConnId,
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

  const isDraft = Boolean(entity.is_draft);
  const isExternal = isExternalRefEntity(entity);
  const sourceBadge = isExternal ? formatEntitySourceBadge(entity, primaryConnId ?? '') : '';
  const accentPal = accentColor ? ANNOTATION_PALETTES[accentColor] : undefined;

  return (
    <div
      className={`group/card relative w-full rounded-lg border shadow-md bg-[var(--bg-surface)] text-[var(--text-primary)] overflow-visible ${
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

      {/* 仅横向缩放的右下角手柄 */}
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
        onDoubleClick={(e) => {
          if (isDraft) {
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
          {showSchemaBadge && entity.schema && (
            <span className="text-[10px] font-normal text-amber-400 mr-0.5">{entity.schema}.</span>
          )}
          {entity.table}
        </span>
        {isDraft && (
          <span
            className="px-1 py-0.2 rounded bg-amber-500/20 border border-amber-500/45 text-amber-300 text-[9.5px] font-medium shrink-0"
            title="设计态草稿表（双击表头或点编辑按钮修改字段，选中按 Delete 可移除）"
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

        {/* 快捷操作按钮：草稿表显示编辑；实表显示打开数据/设计器/复制DDL/克隆为草稿推演 */}
        <div className="nodrag nopan flex items-center gap-0.5 opacity-0 group-hover/card:opacity-100 transition-opacity shrink-0">
          {isDraft ? (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                handlersRef.current.onEditDraftTable?.(id);
              }}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-amber-400 hover:text-amber-300 cursor-pointer"
              title="编辑离线草稿表结构"
            >
              <Pencil className="w-3 h-3" />
            </button>
          ) : (
            <>
              {canQuickOpen && (
                <>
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
                </>
              )}
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  handlersRef.current.onCloneTableAsDraft?.(id);
                }}
                className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-amber-400 cursor-pointer"
                title="克隆为离线草稿表副本进行改表推演（绝不动真实表）"
              >
                <CopyPlus className="w-3 h-3" />
              </button>
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  handlersRef.current.onRemoveTableFromCanvas?.(id);
                }}
                className="p-0.5 rounded hover:bg-red-500/15 text-[var(--text-secondary)] hover:text-red-400 cursor-pointer"
                title="移出画布（仅从当前 ER 图移除，绝不删除数据库表）"
              >
                <X className="w-3 h-3" />
              </button>
            </>
          )}
        </div>

        <span className="text-[10px] text-[var(--text-muted)] shrink-0 pl-0.5">{entity.columns.length}</span>
      </div>

      {/* 表级备注 */}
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
});
