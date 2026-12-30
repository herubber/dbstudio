import { memo } from 'react';
import {
  AlignCenter,
  AlignCenterHorizontal,
  AlignCenterVertical,
  AlignEndHorizontal,
  AlignEndVertical,
  AlignHorizontalDistributeCenter,
  AlignLeft,
  AlignRight,
  AlignStartHorizontal,
  AlignStartVertical,
  AlignVerticalDistributeCenter,
  ArrowLeft,
  ArrowLeftRight,
  ArrowRight,
  BoxSelect,
  Copy,
  CopyPlus,
  FileCode2,
  Link2,
  Lock,
  Merge,
  Pencil,
  Plus,
  Sparkles,
  Spline,
  Trash2,
  Unlink,
  Unlock,
  X,
} from 'lucide-react';
import type { ERNode } from '@/shared/api/types';
import {
  ANNOTATION_PALETTES,
  PALETTE_KEYS,
  TABLE_ACCENT_KEYS,
  type AnnotationAlign,
  type AnnotationBadgeIcon,
  type AnnotationBorderStyle,
  type AnnotationFontSize,
  type AnnotationShapeKind,
  type AnnotationZoneStyle,
  type ERAnnotationNode,
  type TableAccentColorKey,
} from './erAnnotations';
import {
  getEdgeColumnPairs,
  type ColumnPair,
  type EdgeCardinality,
  type EdgePathType,
  type EdgeRelationKind,
  type ERFlowEdge,
  type ERFlowEdgeData,
} from './erEdges';
import type { ERAlignOperation } from './erPayloadCodec';
import type { TableFlowNode } from './ERTableEntityNode';
import { formatEntitySourceBadge, isExternalRefEntity } from './erCrossDbUtils';

const CARDINALITIES: EdgeCardinality[] = ['1:1', '1:N', 'N:1', 'N:M'];

interface ERSelectionBarsProps {
  hasConn: boolean;
  primaryConnId?: string;
  canUsePhysicalFK: boolean;
  layoutLocked: boolean;
  selectedWrappableCount: number;
  selectedAnyCount: number;
  selectedHasBundle: boolean;
  selectedTableNode: TableFlowNode | null;
  selectedTableBundleSize: number;
  selectedAnnotation: ERAnnotationNode | null;
  selectedAnnotationBundleSize: number;
  selectedEdge: ERFlowEdge | null;
  selectedEdgeNodes: { src: ERNode | null; tgt: ERNode | null };
  samePairCustomEdgeCount: number;
  onWrapSelectionInGroup: () => void;
  onBundleSelection: () => void;
  onUnbundleSelection: () => void;
  onToggleNodeLock: (nodeId: string) => void;
  onUnbundleNode: (nodeId: string) => void;
  onAlignSelection: (op: ERAlignOperation) => void;
  onSetTableAccent: (nodeId: string, color?: TableAccentColorKey) => void;
  onEditDraftTable: (nodeId: string) => void;
  onCloneTableAsDraft: (nodeId: string) => void;
  onDeleteDraftTable: (nodeId: string) => void;
  onRemoveTableFromCanvas: (nodeId: string) => void;
  onUpdateAnnotationData: (nodeId: string, patch: Record<string, unknown>) => void;
  onDuplicateAnnotation: () => void;
  onDeleteAnnotation: () => void;
  onCloseAnnotation: () => void;
  onUpdateEdge: (patch: Partial<ERFlowEdgeData>) => void;
  onUpdateEdgePairs: (pairs: ColumnPair[]) => void;
  onGenerateJoinSQL: (edge: ERFlowEdge) => void;
  onCopyFKDDL: (edge: ERFlowEdge) => void;
  onOpenApplyFK: (edge: ERFlowEdge) => void;
  onMergeSamePairEdges: () => void;
  onDeleteEdge: () => void;
  onCloseEdge: () => void;
}

/** 底部统一浮动属性编辑条合集（多选对齐分布/组合 + 单表色标/锁定/草稿操作 + 标注属性 + 连线属性） */
export const ERSelectionBars = memo(function ERSelectionBars({
  hasConn,
  primaryConnId,
  canUsePhysicalFK,
  layoutLocked,
  selectedWrappableCount,
  selectedAnyCount,
  selectedHasBundle,
  selectedTableNode,
  selectedTableBundleSize,
  selectedAnnotation,
  selectedAnnotationBundleSize,
  selectedEdge,
  selectedEdgeNodes,
  samePairCustomEdgeCount,
  onWrapSelectionInGroup,
  onBundleSelection,
  onUnbundleSelection,
  onToggleNodeLock,
  onUnbundleNode,
  onAlignSelection,
  onSetTableAccent,
  onEditDraftTable,
  onCloneTableAsDraft,
  onDeleteDraftTable,
  onRemoveTableFromCanvas,
  onUpdateAnnotationData,
  onDuplicateAnnotation,
  onDeleteAnnotation,
  onCloseAnnotation,
  onUpdateEdge,
  onUpdateEdgePairs,
  onGenerateJoinSQL,
  onCopyFKDDL,
  onOpenApplyFK,
  onMergeSamePairEdges,
  onDeleteEdge,
  onCloseEdge,
}: ERSelectionBarsProps) {
  return (
    <>
      {/* 1. 多选对象快捷胶囊（>=2）：组合/解组 + 建分组框 + 6 向对齐 + 2 向等距分布（优先于单选标注条，确保 Ctrl+点选表+枚举卡也能一键组合） */}
      {!selectedEdge && selectedAnyCount >= 2 && (
        <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-20 flex flex-wrap items-center gap-2 px-3 py-1.5 rounded-lg border border-[var(--accent-primary)]/60 bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[2px]">
          <span className="text-[var(--text-secondary)]">
            已选 <strong className="text-[var(--text-primary)]">{selectedAnyCount}</strong> 项
          </span>

          {selectedWrappableCount >= 2 && (
            <>
              <div className="h-3.5 w-px bg-[var(--border-subtle)]" />

              {/* 6 向对齐 */}
              <div className="inline-flex items-center rounded border border-[var(--border-subtle)] overflow-hidden">
                {(
                  [
                    { op: 'left', icon: AlignStartVertical, tip: '左对齐' },
                    { op: 'centerH', icon: AlignCenterVertical, tip: '水平居中对齐' },
                    { op: 'right', icon: AlignEndVertical, tip: '右对齐' },
                    { op: 'top', icon: AlignStartHorizontal, tip: '顶对齐' },
                    { op: 'centerV', icon: AlignCenterHorizontal, tip: '垂直居中对齐' },
                    { op: 'bottom', icon: AlignEndHorizontal, tip: '底对齐' },
                  ] as const
                ).map((it) => {
                  const Icon = it.icon;
                  return (
                    <button
                      key={it.op}
                      type="button"
                      disabled={layoutLocked}
                      onClick={() => onAlignSelection(it.op)}
                      className="p-1 hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] disabled:opacity-35 cursor-pointer"
                      title={layoutLocked ? '已锁定布局' : it.tip}
                    >
                      <Icon className="w-3.5 h-3.5" />
                    </button>
                  );
                })}
              </div>

              {/* 2 向等距分布（>=3 项生效） */}
              <div className="inline-flex items-center rounded border border-[var(--border-subtle)] overflow-hidden">
                <button
                  type="button"
                  disabled={layoutLocked || selectedWrappableCount < 3}
                  onClick={() => onAlignSelection('distH')}
                  className="p-1 hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] disabled:opacity-35 cursor-pointer"
                  title="水平等距分布（需选中至少 3 个对象）"
                >
                  <AlignHorizontalDistributeCenter className="w-3.5 h-3.5" />
                </button>
                <button
                  type="button"
                  disabled={layoutLocked || selectedWrappableCount < 3}
                  onClick={() => onAlignSelection('distV')}
                  className="p-1 hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] disabled:opacity-35 cursor-pointer"
                  title="垂直等距分布（需选中至少 3 个对象）"
                >
                  <AlignVerticalDistributeCenter className="w-3.5 h-3.5" />
                </button>
              </div>
            </>
          )}

          <div className="h-3.5 w-px bg-[var(--border-subtle)]" />

          <button
            type="button"
            disabled={layoutLocked}
            onClick={onBundleSelection}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-cyan-500/50 bg-cyan-500/15 hover:bg-cyan-500/25 text-cyan-200 font-medium disabled:opacity-40 cursor-pointer"
            title="将选中对象无框组合为一个整体，拖动任一成员同步整体移动（Ctrl+G；Alt+拖可单独微调）"
          >
            <Link2 className="w-3.5 h-3.5" />
            组合
          </button>

          {selectedHasBundle && (
            <button
              type="button"
              disabled={layoutLocked}
              onClick={onUnbundleSelection}
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] disabled:opacity-40 cursor-pointer"
              title="解散选中对象所在的组合（Ctrl+Shift+G）"
            >
              <Unlink className="w-3.5 h-3.5" />
              解组
            </button>
          )}

          {selectedWrappableCount >= 2 && (
            <button
              type="button"
              disabled={layoutLocked}
              onClick={onWrapSelectionInGroup}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-40 cursor-pointer"
            >
              <BoxSelect className="w-3.5 h-3.5" />
              建分组框
            </button>
          )}
        </div>
      )}

      {/* 2. 单选表卡片轻量色标、锁定、组合与草稿操作胶囊 */}
      {!selectedEdge && !selectedAnnotation && selectedAnyCount === 1 && selectedTableNode && (
        <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-20 flex flex-wrap items-center gap-2 px-3 py-1.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[2px]">
          <span className="font-mono-code font-semibold text-[var(--text-primary)] max-w-[160px] truncate">
            {selectedTableNode.data.entity.table}
          </span>
          {selectedTableNode.data.entity.is_draft && (
            <span className="px-1.5 py-0.5 rounded bg-amber-500/20 text-amber-300 text-[10px]">草稿表</span>
          )}
          {isExternalRefEntity(selectedTableNode.data.entity) && (
            <span
              className="px-1.5 py-0.5 rounded bg-cyan-500/15 border border-cyan-500/40 text-cyan-300 font-mono-code text-[10px]"
              title="外部库只读引用实表（支持从库刷新与双击查数，不参与主库 DDL 落库）"
            >
              外部引用 · {formatEntitySourceBadge(selectedTableNode.data.entity, primaryConnId ?? '')}
            </span>
          )}

          <div className="h-3.5 w-px bg-[var(--border-subtle)]" />

          {/* 表头 8 色色标快速切换 */}
          <div className="inline-flex items-center gap-1" title="切换表卡片业务域表头色标（联动小地图与导出）">
            <span className="text-[10.5px] text-[var(--text-muted)] mr-0.5">色标</span>
            <button
              type="button"
              onClick={() => onSetTableAccent(selectedTableNode.id, undefined)}
              className={`w-4 h-4 rounded-full border cursor-pointer ${
                !selectedTableNode.data.accentColor ? 'ring-2 ring-white/80 scale-110' : 'opacity-75 hover:opacity-100'
              }`}
              style={{
                borderColor: '#94a3b8',
                backgroundImage:
                  'linear-gradient(135deg, transparent 44%, #f43f5e 44%, #f43f5e 56%, transparent 56%)',
              }}
              title="清除表头色标"
            />
            {TABLE_ACCENT_KEYS.map((ck) => {
              const spec = ANNOTATION_PALETTES[ck];
              const active = selectedTableNode.data.accentColor === ck;
              return (
                <button
                  key={ck}
                  type="button"
                  onClick={() => onSetTableAccent(selectedTableNode.id, ck)}
                  className={`w-4 h-4 rounded-full border cursor-pointer transition-transform ${
                    active ? 'ring-2 ring-white/80 scale-110' : 'opacity-80 hover:opacity-100'
                  }`}
                  style={{ backgroundColor: spec.swatch, borderColor: spec.swatch }}
                  title={`表头色标：${spec.label}`}
                />
              );
            })}
          </div>

          <div className="h-3.5 w-px bg-[var(--border-subtle)]" />

          <button
            type="button"
            disabled={layoutLocked}
            onClick={() => onToggleNodeLock(selectedTableNode.id)}
            className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border cursor-pointer disabled:opacity-40 ${
              selectedTableNode.data.locked
                ? 'border-amber-400/60 bg-amber-500/20 text-amber-200'
                : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
            }`}
            title={selectedTableNode.data.locked ? '解锁此表位置' : '锁定此表位置，避免误拖动或误删'}
          >
            {selectedTableNode.data.locked ? <Unlock className="w-3 h-3" /> : <Lock className="w-3 h-3" />}
            {selectedTableNode.data.locked ? '已锁定' : '锁定'}
          </button>

          {selectedTableNode.data.bundleId && (
            <button
              type="button"
              disabled={layoutLocked}
              onClick={() => onUnbundleNode(selectedTableNode.id)}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-cyan-500/45 bg-cyan-500/12 hover:bg-cyan-500/22 text-cyan-200 disabled:opacity-40 cursor-pointer"
              title="解除该对象所在的多对象组合（Ctrl+Shift+G；拖动时按住 Alt 可不拆组微调）"
            >
              <Unlink className="w-3 h-3" />
              解组 ({selectedTableBundleSize})
            </button>
          )}

          {selectedTableNode.data.entity.is_draft ? (
            <>
              <button
                type="button"
                disabled={layoutLocked || Boolean(selectedTableNode.data.locked)}
                onClick={() => onEditDraftTable(selectedTableNode.id)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-amber-500/45 bg-amber-500/15 hover:bg-amber-500/25 text-amber-300 font-medium disabled:opacity-40 cursor-pointer"
              >
                <Pencil className="w-3 h-3" />
                编辑草稿表
              </button>
              <button
                type="button"
                disabled={layoutLocked || Boolean(selectedTableNode.data.locked)}
                onClick={() => onDeleteDraftTable(selectedTableNode.id)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/15 hover:bg-red-500/25 text-red-300 disabled:opacity-40 cursor-pointer"
              >
                <Trash2 className="w-3 h-3" />
                移除
              </button>
            </>
          ) : (
            <>
              <button
                type="button"
                disabled={layoutLocked}
                onClick={() => onCloneTableAsDraft(selectedTableNode.id)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-amber-500/40 bg-amber-500/12 hover:bg-amber-500/22 text-amber-300 disabled:opacity-40 cursor-pointer"
                title="复制此实表为离线草稿表副本进行改表推演（外来表克隆后自动归入当前主库）"
              >
                <CopyPlus className="w-3 h-3" />
                克隆为草稿推演
              </button>
              <button
                type="button"
                disabled={layoutLocked || Boolean(selectedTableNode.data.locked)}
                onClick={() => onRemoveTableFromCanvas(selectedTableNode.id)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/12 hover:bg-red-500/22 text-red-300 disabled:opacity-40 cursor-pointer"
                title="仅从当前 ER 图画布移出该表节点与关联连线，绝不删除数据库中的真实表（需二次确认）"
              >
                <Trash2 className="w-3 h-3" />
                移出画布（不删库表）
              </button>
            </>
          )}
        </div>
      )}

      {/* 3. 选中标注元件浮动属性条 */}
      {selectedAnnotation && !selectedEdge && selectedAnyCount <= 1 && (
        <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-20 max-w-[95%] flex flex-wrap items-center gap-2 px-3 py-2 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[2px]">
          <span className="px-1.5 py-0.5 rounded bg-sky-500/20 text-sky-300 text-[10.5px] font-medium shrink-0">
            {selectedAnnotation.type === 'groupZone'
              ? selectedAnnotation.data.zoneStyle === 'lane'
                ? '横向泳道'
                : '业务分组框'
              : selectedAnnotation.type === 'shapeBadge'
                ? '标注图形'
                : selectedAnnotation.type === 'enumCard'
                  ? '枚举字典卡'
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
                  onClick={() => onUpdateAnnotationData(selectedAnnotation.id, { color: ck })}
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

          {/* 分组框：标准分组框 ↔ 横向分层泳道 */}
          {selectedAnnotation.type === 'groupZone' && (
            <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
              {(
                [
                  { id: 'box', label: '分组框' },
                  { id: 'lane', label: '横向泳道' },
                ] as const
              ).map((zs) => {
                const cur: AnnotationZoneStyle = selectedAnnotation.data.zoneStyle === 'lane' ? 'lane' : 'box';
                return (
                  <button
                    key={zs.id}
                    type="button"
                    onClick={() => onUpdateAnnotationData(selectedAnnotation.id, { zoneStyle: zs.id })}
                    className={`px-1.5 py-0.5 text-[11px] cursor-pointer ${
                      cur === zs.id
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {zs.label}
                  </button>
                );
              })}
            </div>
          )}

          {/* 分组框 & 图形：实线 / 虚线 */}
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
                    onUpdateAnnotationData(selectedAnnotation.id, {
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

          {/* 文字/便签：纯文字 ↔ 便签 */}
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
                    onUpdateAnnotationData(selectedAnnotation.id, {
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

          {/* 标注图形：5 形态 + 5 轻量图标 */}
          {selectedAnnotation.type === 'shapeBadge' && (
            <>
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                {(
                  [
                    { id: 'rounded', label: '圆角' },
                    { id: 'pill', label: '胶囊' },
                    { id: 'diamond', label: '菱形' },
                    { id: 'cylinder', label: '圆柱' },
                    { id: 'queue', label: '队列' },
                  ] as const
                ).map((sh) => (
                  <button
                    key={sh.id}
                    type="button"
                    onClick={() =>
                      onUpdateAnnotationData(selectedAnnotation.id, {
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
              <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden" title="可选前缀图标（表示微服务/角色/定时任务/外部云服务）">
                {(
                  [
                    { id: 'none', label: '无图标' },
                    { id: 'service', label: '服务' },
                    { id: 'user', label: '角色' },
                    { id: 'clock', label: '定时' },
                    { id: 'cloud', label: '云端' },
                  ] as const
                ).map((ic) => {
                  const curIcon: AnnotationBadgeIcon = selectedAnnotation.data.icon ?? 'none';
                  return (
                    <button
                      key={ic.id}
                      type="button"
                      onClick={() =>
                        onUpdateAnnotationData(selectedAnnotation.id, { icon: ic.id })
                      }
                      className={`px-1.5 py-0.5 text-[10.5px] cursor-pointer ${
                        curIcon === ic.id
                          ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      {ic.label}
                    </button>
                  );
                })}
              </div>
            </>
          )}

          {/* 枚举卡片：关联字段标签 */}
          {selectedAnnotation.type === 'enumCard' && (
            <input
              type="text"
              value={selectedAnnotation.data.targetColumn ?? ''}
              onChange={(e) =>
                onUpdateAnnotationData(selectedAnnotation.id, { targetColumn: e.target.value })
              }
              placeholder="关联字段名（如 orders.status）"
              className="w-40 px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-purple-400"
            />
          )}

          {/* 字号切换 */}
          {(selectedAnnotation.type === 'textNote' || selectedAnnotation.type === 'shapeBadge') && (
            <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
              {(['sm', 'md', 'lg', 'xl'] as AnnotationFontSize[]).map((sz) => (
                <button
                  key={sz}
                  type="button"
                  onClick={() => onUpdateAnnotationData(selectedAnnotation.id, { fontSize: sz })}
                  className={`px-1.5 py-0.5 text-[10.5px] uppercase cursor-pointer ${
                    selectedAnnotation.data.fontSize === sz
                      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-semibold'
                      : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                  }`}
                >
                  {sz}
                </button>
              ))}
            </div>
          )}

          {/* 对齐方式 */}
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
                      onUpdateAnnotationData(selectedAnnotation.id, {
                        align: al.id as AnnotationAlign,
                      })
                    }
                    className={`p-1 cursor-pointer ${
                      selectedAnnotation.data.align === al.id
                        ? 'bg-[var(--bg-active)] text-[var(--text-primary)]'
                        : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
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
            disabled={layoutLocked}
            onClick={() => onToggleNodeLock(selectedAnnotation.id)}
            className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border disabled:opacity-40 cursor-pointer ${
              selectedAnnotation.data.locked
                ? 'border-amber-400/60 bg-amber-500/20 text-amber-200'
                : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
            }`}
            title={selectedAnnotation.data.locked ? '解锁该标注元件位置' : '锁定该标注元件位置，防止误拖动'}
          >
            {selectedAnnotation.data.locked ? <Unlock className="w-3 h-3" /> : <Lock className="w-3 h-3" />}
            {selectedAnnotation.data.locked ? '已锁定' : '锁定'}
          </button>

          {selectedAnnotation.data.bundleId && (
            <button
              type="button"
              disabled={layoutLocked}
              onClick={() => onUnbundleNode(selectedAnnotation.id)}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-cyan-500/45 bg-cyan-500/12 hover:bg-cyan-500/22 text-cyan-200 disabled:opacity-40 cursor-pointer"
              title="解除所在多对象组合（Ctrl+Shift+G）"
            >
              <Unlink className="w-3 h-3" />
              解组 ({selectedAnnotationBundleSize})
            </button>
          )}

          <button
            type="button"
            disabled={layoutLocked}
            onClick={onDuplicateAnnotation}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] disabled:opacity-40 cursor-pointer"
          >
            <CopyPlus className="w-3 h-3" />
            复制
          </button>

          <button
            type="button"
            disabled={layoutLocked || Boolean(selectedAnnotation.data.locked)}
            onClick={onDeleteAnnotation}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/15 hover:bg-red-500/25 text-red-300 disabled:opacity-40 cursor-pointer"
          >
            <Trash2 className="w-3 h-3" />
            删除
          </button>

          <button
            type="button"
            onClick={onCloseAnnotation}
            className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] cursor-pointer"
            title="关闭"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      )}

      {/* 4. 选中连线浮动属性条 */}
      {selectedEdge && (
        <div className="absolute bottom-3 left-1/2 -translate-x-1/2 z-30 max-w-[94%] flex flex-col gap-2 pl-3 pr-9 py-2 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[3px]">
          <button
            type="button"
            onClick={onCloseEdge}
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
                  onChange={(e) => onUpdateEdge({ note: e.target.value })}
                  placeholder="输入连线标签 / 流向说明（如：异步写入、调用）..."
                  className="w-48 px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-cyan-400"
                />
                <button
                  type="button"
                  onClick={() => onUpdateEdge({ bidirectional: !selectedEdge.data?.bidirectional })}
                  className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border text-[10.5px] cursor-pointer ${
                    selectedEdge.data?.bidirectional
                      ? 'border-cyan-400/70 bg-cyan-500/20 text-cyan-200 font-medium'
                      : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                  }`}
                  title="切换单向 / 双向箭头"
                >
                  <ArrowLeftRight className="w-3 h-3" />
                  双向
                </button>
                <button
                  type="button"
                  onClick={() => onUpdateEdge({ animated: !selectedEdge.data?.animated })}
                  className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border text-[10.5px] cursor-pointer ${
                    selectedEdge.data?.animated
                      ? 'border-cyan-400/70 bg-cyan-500/20 text-cyan-200 font-medium'
                      : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                  }`}
                  title="开启虚线数据流动画（仅标注/架构连线可用）"
                >
                  <Sparkles className="w-3 h-3" />
                  流动
                </button>
              </>
            ) : selectedEdge.data?.origin === 'custom' ? (
              <>
                <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden shrink-0">
                  {(
                    [
                      { id: 'logical' as EdgeRelationKind, label: '弱关联' },
                      { id: 'planned_fk' as EdgeRelationKind, label: '规划外键' },
                    ] as const
                  ).map((rk) => {
                    const curKind: EdgeRelationKind =
                      selectedEdge.data?.relationKind === 'planned_fk' ? 'planned_fk' : 'logical';
                    const blockedByCrossDb = rk.id === 'planned_fk' && !canUsePhysicalFK;
                    return (
                      <button
                        key={rk.id}
                        type="button"
                        disabled={blockedByCrossDb}
                        title={
                          blockedByCrossDb
                            ? '跨连接或跨库表之间不支持物理外键，仅可使用业务弱关联（紫线）'
                            : undefined
                        }
                        onClick={() => onUpdateEdge({ relationKind: rk.id })}
                        className={`px-1.5 py-0.5 text-[10.5px] disabled:opacity-35 disabled:cursor-not-allowed cursor-pointer ${
                          curKind === rk.id
                            ? rk.id === 'planned_fk'
                              ? 'bg-emerald-500/25 text-emerald-300 font-semibold'
                              : 'bg-purple-500/25 text-purple-200 font-semibold'
                            : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        {rk.label}
                      </button>
                    );
                  })}
                </div>
                <span className="text-[11px] font-mono-code text-[var(--text-primary)] font-medium">
                  {selectedEdge.source} → {selectedEdge.target}
                </span>
                <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                  {CARDINALITIES.map((card) => (
                    <button
                      key={card}
                      type="button"
                      onClick={() => onUpdateEdge({ cardinality: card })}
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
                  onChange={(e) => onUpdateEdge({ note: e.target.value })}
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

            {selectedEdge.data?.origin !== 'fk' && (
              <>
                <div className="h-3.5 w-px bg-[var(--border-subtle)]" />
                <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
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
                        onClick={() => onUpdateEdge({ pathType: pt.id })}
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
                <div className="inline-flex items-center rounded border border-[var(--border-subtle)] overflow-hidden">
                  <button
                    type="button"
                    onClick={() =>
                      onUpdateEdge({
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
                    onClick={() => onUpdateEdge({ bendOffset: 0 })}
                    className="px-1.5 py-0.5 text-[10px] hover:bg-[var(--bg-hover)] text-[var(--text-muted)] border-x border-[var(--border-subtle)] cursor-pointer"
                  >
                    居中
                  </button>
                  <button
                    type="button"
                    onClick={() =>
                      onUpdateEdge({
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
                  onClick={() => onGenerateJoinSQL(selectedEdge)}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-sky-500/40 bg-sky-500/12 hover:bg-sky-500/22 text-sky-300 cursor-pointer"
                >
                  <FileCode2 className="w-3 h-3" />
                  生成 JOIN
                </button>
                <button
                  type="button"
                  onClick={() => onCopyFKDDL(selectedEdge)}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                >
                  <Copy className="w-3 h-3" />
                  复制外键 DDL
                </button>
                {selectedEdge.data?.origin === 'custom' && hasConn && (
                  <button
                    type="button"
                    disabled={!canUsePhysicalFK}
                    title={
                      !canUsePhysicalFK
                        ? '跨连接或跨库表之间不支持创建物理外键'
                        : '通过后端 47 方言权威生成器预览并创建真实物理外键'
                    }
                    onClick={() => onOpenApplyFK(selectedEdge)}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-emerald-500/45 bg-emerald-500/15 hover:bg-emerald-500/25 text-emerald-300 font-medium disabled:opacity-35 disabled:cursor-not-allowed cursor-pointer"
                  >
                    <Link2 className="w-3 h-3" />
                    创建真实外键
                  </button>
                )}
                {samePairCustomEdgeCount > 1 && (
                  <button
                    type="button"
                    onClick={onMergeSamePairEdges}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-purple-500/50 bg-purple-500/20 hover:bg-purple-500/30 text-purple-200 font-medium cursor-pointer"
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
                onClick={onDeleteEdge}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/15 hover:bg-red-500/25 text-red-300 cursor-pointer"
              >
                <Trash2 className="w-3 h-3" />
                删除
              </button>
            )}
          </div>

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
                      onUpdateEdgePairs(next);
                    }}
                    className="max-w-[140px] rounded bg-[var(--bg-elevated)] text-[var(--text-primary)] font-mono-code text-[11px] focus:outline-none cursor-pointer"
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
                      onUpdateEdgePairs(next);
                    }}
                    className="max-w-[140px] rounded bg-[var(--bg-elevated)] text-[var(--text-primary)] font-mono-code text-[11px] focus:outline-none cursor-pointer"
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
                      onClick={() => onUpdateEdgePairs(list.filter((_, i) => i !== idx))}
                      className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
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
                  onUpdateEdgePairs([...base, { sourceColumn: '', targetColumn: '' }]);
                }}
                className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-dashed border-[var(--border-strong)] hover:border-purple-400 text-[var(--text-secondary)] hover:text-purple-300 cursor-pointer"
              >
                <Plus className="w-3 h-3" />
                添加字段对
              </button>
            </div>
          )}
        </div>
      )}
    </>
  );
});
