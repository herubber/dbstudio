import { memo, useEffect, useRef, useState } from 'react';
import {
  Handle,
  NodeResizer,
  Position,
  type Node,
  type NodeProps,
} from '@xyflow/react';
import { Clock, Cloud, Link2, Lock, Plus, Server, Trash2, User } from 'lucide-react';

/** ER 图画布拖放标注元件的自定义 MIME 类型 */
export const ER_ANNOTATION_DRAG_MIME = 'application/x-dbstudio-er-annotation';

export type PalettePresetKind = 'group' | 'lane' | 'text' | 'note' | 'shape' | 'enum';
export type AnnotationColorKey =
  | 'blue'
  | 'emerald'
  | 'purple'
  | 'amber'
  | 'rose'
  | 'cyan'
  | 'slate'
  | 'none';
export type TableAccentColorKey = Exclude<AnnotationColorKey, 'none'>;
export type AnnotationBorderStyle = 'solid' | 'dashed';
export type AnnotationFontSize = 'sm' | 'md' | 'lg' | 'xl';
export type AnnotationAlign = 'left' | 'center' | 'right';
export type AnnotationShapeKind = 'rounded' | 'pill' | 'diamond' | 'cylinder' | 'queue';
export type AnnotationBadgeIcon = 'none' | 'service' | 'user' | 'clock' | 'cloud';
export type AnnotationZoneStyle = 'box' | 'lane';

export interface EREnumItem {
  code: string;
  label: string;
  note?: string;
}

export interface PaletteStyleSpec {
  key: AnnotationColorKey;
  label: string;
  swatch: string;
  border: string;
  groupBg: string;
  groupHeaderBg: string;
  noteBg: string;
  text: string;
}

/** 适配暗色/浅色双主题的 8 种低饱和度专业设计色板 */
export const ANNOTATION_PALETTES: Record<AnnotationColorKey, PaletteStyleSpec> = {
  blue: {
    key: 'blue',
    label: '海蓝',
    swatch: '#3b82f6',
    border: 'rgba(59, 130, 246, 0.58)',
    groupBg: 'rgba(59, 130, 246, 0.075)',
    groupHeaderBg: 'rgba(59, 130, 246, 0.16)',
    noteBg: 'rgba(59, 130, 246, 0.14)',
    text: '#60a5fa',
  },
  emerald: {
    key: 'emerald',
    label: '翠绿',
    swatch: '#10b981',
    border: 'rgba(16, 185, 129, 0.58)',
    groupBg: 'rgba(16, 185, 129, 0.075)',
    groupHeaderBg: 'rgba(16, 185, 129, 0.16)',
    noteBg: 'rgba(16, 185, 129, 0.14)',
    text: '#34d399',
  },
  purple: {
    key: 'purple',
    label: '紫罗兰',
    swatch: '#a855f7',
    border: 'rgba(168, 85, 247, 0.58)',
    groupBg: 'rgba(168, 85, 247, 0.075)',
    groupHeaderBg: 'rgba(168, 85, 247, 0.16)',
    noteBg: 'rgba(168, 85, 247, 0.14)',
    text: '#c084fc',
  },
  amber: {
    key: 'amber',
    label: '琥珀',
    swatch: '#f59e0b',
    border: 'rgba(245, 158, 11, 0.62)',
    groupBg: 'rgba(245, 158, 11, 0.08)',
    groupHeaderBg: 'rgba(245, 158, 11, 0.18)',
    noteBg: 'rgba(245, 158, 11, 0.16)',
    text: '#fbbf24',
  },
  rose: {
    key: 'rose',
    label: '玫红',
    swatch: '#f43f5e',
    border: 'rgba(244, 63, 94, 0.58)',
    groupBg: 'rgba(244, 63, 94, 0.075)',
    groupHeaderBg: 'rgba(244, 63, 94, 0.16)',
    noteBg: 'rgba(244, 63, 94, 0.14)',
    text: '#fb7185',
  },
  cyan: {
    key: 'cyan',
    label: '青蓝',
    swatch: '#06b6d4',
    border: 'rgba(6, 182, 212, 0.58)',
    groupBg: 'rgba(6, 182, 212, 0.075)',
    groupHeaderBg: 'rgba(6, 182, 212, 0.16)',
    noteBg: 'rgba(6, 182, 212, 0.14)',
    text: '#22d3ee',
  },
  slate: {
    key: 'slate',
    label: '石板灰',
    swatch: '#64748b',
    border: 'rgba(148, 163, 184, 0.5)',
    groupBg: 'rgba(148, 163, 184, 0.07)',
    groupHeaderBg: 'rgba(148, 163, 184, 0.14)',
    noteBg: 'rgba(148, 163, 184, 0.13)',
    text: '#94a3b8',
  },
  none: {
    key: 'none',
    label: '无底色',
    swatch: 'transparent',
    border: 'rgba(148, 163, 184, 0.35)',
    groupBg: 'transparent',
    groupHeaderBg: 'rgba(148, 163, 184, 0.09)',
    noteBg: 'transparent',
    text: 'var(--text-primary)',
  },
};

export const PALETTE_KEYS: AnnotationColorKey[] = [
  'blue',
  'emerald',
  'purple',
  'amber',
  'rose',
  'cyan',
  'slate',
  'none',
];

export const TABLE_ACCENT_KEYS: TableAccentColorKey[] = [
  'blue',
  'emerald',
  'purple',
  'amber',
  'rose',
  'cyan',
  'slate',
];

export const FONT_SIZE_PX: Record<AnnotationFontSize, number> = {
  sm: 11,
  md: 13,
  lg: 16,
  xl: 20,
};

/** 标注节点共享回调引用（防止引用变更引发节点无效重渲染） */
export interface AnnotationActionHandlers {
  onUpdateData: (nodeId: string, patch: Record<string, unknown>) => void;
  onResizeStart?: () => void;
  onResizeEnd: () => void;
  onToggleLock?: (nodeId: string) => void;
}

export type AnnotationCommonState = {
  locked?: boolean;
  layoutLocked?: boolean;
  bundleId?: string;
  bundleHighlighted?: boolean;
  handlersRef: React.MutableRefObject<AnnotationActionHandlers>;
};

export type GroupZoneNodeData = AnnotationCommonState & {
  title: string;
  description: string;
  color: AnnotationColorKey;
  borderStyle: AnnotationBorderStyle;
  zoneStyle?: AnnotationZoneStyle;
  members?: string[];
};

export type TextNoteNodeData = AnnotationCommonState & {
  variant: 'text' | 'note';
  text: string;
  color: AnnotationColorKey;
  fontSize: AnnotationFontSize;
  align: AnnotationAlign;
  targetColumn?: string;
};

export type ShapeBadgeNodeData = AnnotationCommonState & {
  shape: AnnotationShapeKind;
  icon?: AnnotationBadgeIcon;
  text: string;
  color: AnnotationColorKey;
  borderStyle: AnnotationBorderStyle;
  fontSize: AnnotationFontSize;
};

export type EnumCardNodeData = AnnotationCommonState & {
  title: string;
  color: AnnotationColorKey;
  enumItems: EREnumItem[];
  targetColumn?: string;
};

export type GroupZoneNode = Node<GroupZoneNodeData, 'groupZone'>;
export type TextNoteNode = Node<TextNoteNodeData, 'textNote'>;
export type ShapeBadgeNode = Node<ShapeBadgeNodeData, 'shapeBadge'>;
export type EnumCardNode = Node<EnumCardNodeData, 'enumCard'>;
export type ERAnnotationNode = GroupZoneNode | TextNoteNode | ShapeBadgeNode | EnumCardNode;

/** 持久化到 SavedERPayload.annotations 的序列化结构（与后端 schemaops.SavedERAnnotation 100% 协议一致） */
export interface SavedERAnnotation {
  id: string;
  type: 'groupZone' | 'textNote' | 'shapeBadge' | 'enumCard';
  position: { x: number; y: number };
  width: number;
  height: number;
  locked?: boolean;
  bundleId?: string;
  data: {
    title?: string;
    description?: string;
    variant?: 'text' | 'note';
    shape?: AnnotationShapeKind;
    icon?: AnnotationBadgeIcon;
    zoneStyle?: AnnotationZoneStyle;
    text?: string;
    color: AnnotationColorKey;
    borderStyle?: AnnotationBorderStyle;
    fontSize?: AnnotationFontSize;
    align?: AnnotationAlign;
    members?: string[];
    enumItems?: EREnumItem[];
    targetColumn?: string;
  };
}

export function isAnnotationNodeType(
  type?: string,
): type is 'groupZone' | 'textNote' | 'shapeBadge' | 'enumCard' {
  return (
    type === 'groupZone' ||
    type === 'textNote' ||
    type === 'shapeBadge' ||
    type === 'enumCard'
  );
}

export function getAnnotationBounds(node: ERAnnotationNode): { width: number; height: number } {
  const defaultW =
    node.type === 'groupZone'
      ? 440
      : node.type === 'shapeBadge'
        ? 164
        : node.type === 'enumCard'
          ? 248
          : 220;
  const defaultH =
    node.type === 'groupZone'
      ? 300
      : node.type === 'shapeBadge'
        ? 58
        : node.type === 'enumCard'
          ? Math.max(96, 34 + Math.max(1, node.data.enumItems.length) * 24 + 24)
          : 96;
  const w =
    typeof node.measured?.width === 'number' && node.measured.width > 20
      ? node.measured.width
      : typeof node.width === 'number' && node.width > 20
        ? node.width
        : typeof node.style?.width === 'number' && node.style.width > 20
          ? node.style.width
          : defaultW;
  const h =
    typeof node.measured?.height === 'number' && node.measured.height > 20
      ? node.measured.height
      : typeof node.height === 'number' && node.height > 20
        ? node.height
        : typeof node.style?.height === 'number' && node.style.height > 20
          ? node.style.height
          : defaultH;
  return { width: Math.round(w), height: Math.round(h) };
}

/** 通用四向微悬停连线锚点（让分组框、文字、便签、图形与枚举卡都能自由连线） */
function AnnotationHandles({ accent }: { accent: string }) {
  const cls =
    'pointer-events-auto !w-2 !h-2 !border-[var(--bg-surface)] opacity-0 group-hover/anno:opacity-90 hover:!opacity-100 hover:!scale-125 transition-all';
  return (
    <>
      <Handle id="anno-t" type="source" position={Position.Top} className={cls} style={{ background: accent }} />
      <Handle id="anno-r" type="source" position={Position.Right} className={cls} style={{ background: accent }} />
      <Handle id="anno-b" type="source" position={Position.Bottom} className={cls} style={{ background: accent }} />
      <Handle id="anno-l" type="source" position={Position.Left} className={cls} style={{ background: accent }} />
    </>
  );
}

/** 1. 业务分组框 / 横向分层泳道节点（支持 zoneStyle: 'box' | 'lane'，内部鼠标穿透） */
export const GroupZoneNodeView = memo(function GroupZoneNodeView({
  id,
  data,
  selected,
}: NodeProps<GroupZoneNode>) {
  const pal = ANNOTATION_PALETTES[data.color] ?? ANNOTATION_PALETTES.blue;
  const isLane = data.zoneStyle === 'lane';
  const [editingField, setEditingField] = useState<'title' | 'desc' | null>(null);
  const [draft, setDraft] = useState('');
  const inputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (editingField) {
      inputRef.current?.focus();
      inputRef.current?.select();
    }
  }, [editingField]);

  const commit = () => {
    if (editingField === 'title') {
      data.handlersRef.current.onUpdateData(id, { title: draft.trim() || (isLane ? '业务分层泳道' : '业务分组') });
    } else if (editingField === 'desc') {
      data.handlersRef.current.onUpdateData(id, { description: draft.trim() });
    }
    setEditingField(null);
  };

  const accent = pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch;
  const isLocked = Boolean(data.locked || data.layoutLocked);

  return (
    <div
      className={`group/anno relative w-full h-full flex flex-col transition-shadow pointer-events-none ${
        isLane ? 'rounded-lg' : 'rounded-xl'
      }`}
      style={{
        backgroundColor: pal.groupBg,
        border: `1.5px ${isLane ? 'solid' : data.borderStyle} ${pal.border}`,
        borderLeftWidth: isLane ? 4 : 1.5,
        borderLeftColor: isLane ? accent : pal.border,
        boxShadow: selected
          ? `0 0 0 2px ${accent}55`
          : data.bundleHighlighted
            ? '0 0 0 2px rgba(34, 211, 238, 0.5)'
            : undefined,
      }}
    >
      <NodeResizer
        isVisible={selected && !isLocked}
        minWidth={180}
        minHeight={120}
        color={accent}
        handleStyle={{ width: 9, height: 9, borderRadius: 2, pointerEvents: 'auto' }}
        lineStyle={{ pointerEvents: 'auto' }}
        onResizeStart={() => data.handlersRef.current.onResizeStart?.()}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={accent} />

      <div
        className={`er-group-drag-handle pointer-events-auto px-3 py-1.5 flex items-center gap-2 border-b select-none ${
          isLocked ? 'cursor-default' : 'cursor-grab active:cursor-grabbing'
        } ${
          isLane ? 'rounded-tr-[6px]' : 'rounded-t-[10px]'
        }`}
        style={{
          backgroundColor: pal.groupHeaderBg,
          borderColor: pal.border,
        }}
        title={
          isLocked
            ? '该分组框已锁定位置（解除锁定后可拖动或调整尺寸）'
            : '拖动标题栏可联动移动框内所有对象；按住 Alt 拖动仅移框；框内表可直接独立拖动'
        }
      >
        {!isLane && (
          <span
            className="w-2.5 h-2.5 rounded-full shrink-0"
            style={{ backgroundColor: pal.swatch === 'transparent' ? '#94a3b8' : pal.swatch }}
          />
        )}
        {data.locked && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              if (!data.layoutLocked) data.handlersRef.current.onToggleLock?.(id);
            }}
            className="nodrag nopan p-0.5 rounded bg-amber-500/20 border border-amber-400/45 text-amber-300 cursor-pointer shrink-0"
            title={data.layoutLocked ? '已锁定位置' : '已锁定位置（点击解锁）'}
          >
            <Lock className="w-2.5 h-2.5" />
          </button>
        )}
        {data.bundleId && (
          <span
            className="p-0.5 rounded bg-cyan-500/18 border border-cyan-400/40 text-cyan-300 shrink-0"
            title="已加入多对象组合"
          >
            <Link2 className="w-2.5 h-2.5" />
          </span>
        )}

        {editingField === 'title' ? (
          <input
            ref={inputRef}
            type="text"
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onBlur={commit}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault();
                commit();
              } else if (e.key === 'Escape') {
                e.preventDefault();
                setEditingField(null);
              }
            }}
            className="nodrag nopan nowheel px-1.5 py-0.5 text-xs font-semibold rounded bg-[var(--bg-input)] border border-[var(--accent-primary)] text-[var(--text-primary)] focus:outline-none min-w-[100px]"
          />
        ) : (
          <span
            onDoubleClick={(e) => {
              e.stopPropagation();
              setDraft(data.title);
              setEditingField('title');
            }}
            className={`text-xs tracking-wide truncate cursor-text ${isLane ? 'font-bold' : 'font-semibold'}`}
            style={{ color: data.color === 'none' ? 'var(--text-primary)' : pal.text }}
            title="双击编辑标题（拖动标题栏联动框内表，按住 Alt 仅移框）"
          >
            {data.title || (isLane ? '业务分层泳道' : '业务分组')}
          </span>
        )}

        {editingField === 'desc' ? (
          <input
            ref={inputRef}
            type="text"
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onBlur={commit}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault();
                commit();
              } else if (e.key === 'Escape') {
                e.preventDefault();
                setEditingField(null);
              }
            }}
            placeholder="补充业务域描述..."
            className="nodrag nopan nowheel flex-1 min-w-[80px] px-1.5 py-0.5 text-[11px] rounded bg-[var(--bg-input)] border border-[var(--accent-primary)] text-[var(--text-primary)] focus:outline-none"
          />
        ) : (
          <span
            onDoubleClick={(e) => {
              e.stopPropagation();
              setDraft(data.description);
              setEditingField('desc');
            }}
            className="text-[11px] text-[var(--text-secondary)] truncate flex-1 cursor-text opacity-85 hover:opacity-100"
            title={data.description ? `${data.description}（双击编辑）` : '双击添加说明'}
          >
            {data.description || (selected ? '双击添加说明...' : '')}
          </span>
        )}
      </div>

      {selected && (
        <div className="mt-auto px-2.5 py-1 text-[10px] text-[var(--text-muted)]/85 pointer-events-none select-none flex justify-end">
          拖标题栏联动整组 · Alt+拖仅移框 · 框内表可直接拖动
        </div>
      )}
    </div>
  );
});

/** 2. 文字说明 / 批注便签卡片节点 */
export const TextNoteNodeView = memo(function TextNoteNodeView({
  id,
  data,
  selected,
}: NodeProps<TextNoteNode>) {
  const pal = ANNOTATION_PALETTES[data.color] ?? ANNOTATION_PALETTES.amber;
  const isNote = data.variant === 'note';
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(data.text);
  const areaRef = useRef<HTMLTextAreaElement | null>(null);

  useEffect(() => {
    if (editing) {
      areaRef.current?.focus();
      areaRef.current?.select();
    }
  }, [editing]);

  const commit = () => {
    data.handlersRef.current.onUpdateData(id, { text: draft });
    setEditing(false);
  };

  const fontSizePx = FONT_SIZE_PX[data.fontSize] ?? 13;
  const textAlignCls =
    data.align === 'center' ? 'text-center' : data.align === 'right' ? 'text-right' : 'text-left';
  const isLocked = Boolean(data.locked || data.layoutLocked);

  return (
    <div
      onDoubleClick={(e) => {
        if (isLocked) return;
        e.stopPropagation();
        setDraft(data.text);
        setEditing(true);
      }}
      className={`group/anno relative w-full h-full rounded-lg transition-colors flex flex-col ${
        isNote
          ? 'shadow-md px-3 py-2'
          : 'px-2 py-1 border border-transparent hover:border-dashed hover:border-[var(--border-strong)]'
      }`}
      style={
        isNote
          ? {
              backgroundColor: data.color === 'none' ? 'var(--bg-surface)' : pal.noteBg,
              border: `1.2px solid ${pal.border}`,
              borderLeftWidth: 3.5,
              borderLeftColor: pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch,
              boxShadow: selected
                ? `0 0 0 2px ${pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch}55`
                : data.bundleHighlighted
                  ? '0 0 0 2px rgba(34, 211, 238, 0.5)'
                  : undefined,
            }
          : {
              borderColor: selected ? 'var(--accent-primary)' : data.bundleHighlighted ? '#22d3ee' : undefined,
              borderStyle: selected || data.bundleHighlighted ? 'dashed' : undefined,
            }
      }
      title="双击编辑文字内容；悬停四周圆点可拉批注连线指向表或字段"
    >
      <NodeResizer
        isVisible={selected && !isLocked}
        minWidth={100}
        minHeight={38}
        color={pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch}
        handleStyle={{ width: 7, height: 7, borderRadius: 2 }}
        onResizeStart={() => data.handlersRef.current.onResizeStart?.()}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch} />
      {(data.locked || data.bundleId) && (
        <div className="nodrag nopan absolute -top-2 right-1.5 flex items-center gap-0.5 z-20">
          {data.locked && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                if (!data.layoutLocked) data.handlersRef.current.onToggleLock?.(id);
              }}
              className="p-0.5 rounded bg-[var(--bg-surface)] border border-amber-400/55 text-amber-300 shadow cursor-pointer"
              title={data.layoutLocked ? '已锁定位置' : '已锁定位置（点击解锁）'}
            >
              <Lock className="w-2.5 h-2.5" />
            </button>
          )}
          {data.bundleId && (
            <span
              className="p-0.5 rounded bg-[var(--bg-surface)] border border-cyan-400/50 text-cyan-300 shadow"
              title="已加入多对象组合"
            >
              <Link2 className="w-2.5 h-2.5" />
            </span>
          )}
        </div>
      )}

      {editing ? (
        <textarea
          ref={areaRef}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onBlur={commit}
          onKeyDown={(e) => {
            if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
              e.preventDefault();
              commit();
            } else if (e.key === 'Escape') {
              e.preventDefault();
              setEditing(false);
            }
          }}
          placeholder="输入文字说明（Ctrl+Enter 完成）..."
          style={{ fontSize: fontSizePx }}
          className={`nodrag nopan nowheel w-full h-full flex-1 resize-none bg-transparent text-[var(--text-primary)] leading-relaxed focus:outline-none ${textAlignCls}`}
        />
      ) : (
        <div
          style={{
            fontSize: fontSizePx,
            color: !isNote && data.color !== 'none' ? pal.text : 'var(--text-primary)',
          }}
          className={`w-full h-full whitespace-pre-wrap break-words leading-relaxed overflow-hidden ${textAlignCls} ${
            !isNote && (data.fontSize === 'lg' || data.fontSize === 'xl') ? 'font-semibold' : ''
          }`}
        >
          {data.text || <span className="text-[var(--text-muted)] italic">双击输入文字说明...</span>}
        </div>
      )}
    </div>
  );
});

function renderBadgeIcon(icon?: AnnotationBadgeIcon, color?: string) {
  const cls = 'w-3.5 h-3.5 shrink-0';
  const style = color ? { color } : undefined;
  switch (icon) {
    case 'service':
      return <Server className={cls} style={style} />;
    case 'user':
      return <User className={cls} style={style} />;
    case 'clock':
      return <Clock className={cls} style={style} />;
    case 'cloud':
      return <Cloud className={cls} style={style} />;
    default:
      return null;
  }
}

/** 3. 标注图形/外部组件徽章（圆角 / 胶囊 / 菱形 / 圆柱缓存 / 消息队列 + 4 轻量图标前缀） */
export const ShapeBadgeNodeView = memo(function ShapeBadgeNodeView({
  id,
  data,
  selected,
}: NodeProps<ShapeBadgeNode>) {
  const pal = ANNOTATION_PALETTES[data.color] ?? ANNOTATION_PALETTES.cyan;
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(data.text);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);

  useEffect(() => {
    if (editing) {
      inputRef.current?.focus();
      inputRef.current?.select();
    }
  }, [editing]);

  const commit = () => {
    data.handlersRef.current.onUpdateData(id, { text: draft.trim() || '标注图形' });
    setEditing(false);
  };

  const fontSizePx = FONT_SIZE_PX[data.fontSize] ?? 12;
  const strokeColor = pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch;
  const shape = data.shape ?? 'rounded';
  const fillCol = data.color === 'none' ? 'var(--bg-surface)' : pal.noteBg;
  const textCol = data.color === 'none' ? 'var(--text-primary)' : pal.text;
  const isLocked = Boolean(data.locked || data.layoutLocked);

  return (
    <div
      onDoubleClick={(e) => {
        if (isLocked) return;
        e.stopPropagation();
        setDraft(data.text);
        setEditing(true);
      }}
      className={`group/anno relative w-full h-full flex items-center justify-center select-none ${
        data.bundleHighlighted && !selected ? 'ring-1 ring-cyan-400/60 rounded-xl' : ''
      }`}
      title="双击编辑文字；悬停四周圆点可拉连线"
    >
      <NodeResizer
        isVisible={selected && !isLocked}
        minWidth={90}
        minHeight={42}
        color={strokeColor}
        handleStyle={{ width: 7, height: 7, borderRadius: 2 }}
        onResizeStart={() => data.handlersRef.current.onResizeStart?.()}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={strokeColor} />
      {(data.locked || data.bundleId) && (
        <div className="nodrag nopan absolute -top-2 right-1.5 flex items-center gap-0.5 z-20">
          {data.locked && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                if (!data.layoutLocked) data.handlersRef.current.onToggleLock?.(id);
              }}
              className="p-0.5 rounded bg-[var(--bg-surface)] border border-amber-400/55 text-amber-300 shadow cursor-pointer"
              title={data.layoutLocked ? '已锁定位置' : '已锁定位置（点击解锁）'}
            >
              <Lock className="w-2.5 h-2.5" />
            </button>
          )}
          {data.bundleId && (
            <span
              className="p-0.5 rounded bg-[var(--bg-surface)] border border-cyan-400/50 text-cyan-300 shadow"
              title="已加入多对象组合"
            >
              <Link2 className="w-2.5 h-2.5" />
            </span>
          )}
        </div>
      )}

      {shape === 'diamond' ? (
        <svg
          viewBox="0 0 100 100"
          preserveAspectRatio="none"
          className="absolute inset-0 w-full h-full pointer-events-none overflow-visible"
        >
          <polygon
            points="50,2 98,50 50,98 2,50"
            fill={fillCol}
            stroke={pal.border}
            strokeWidth={selected ? 2.6 : 1.8}
            strokeDasharray={data.borderStyle === 'dashed' ? '5 3' : undefined}
            vectorEffect="non-scaling-stroke"
          />
        </svg>
      ) : shape === 'cylinder' ? (
        <svg
          viewBox="0 0 100 100"
          preserveAspectRatio="none"
          className="absolute inset-0 w-full h-full pointer-events-none overflow-visible"
        >
          <path
            d="M 2,16 A 48,13 0 0,1 98,16 L 98,84 A 48,13 0 0,1 2,84 Z"
            fill={fillCol}
            stroke={pal.border}
            strokeWidth={selected ? 2.5 : 1.7}
            strokeDasharray={data.borderStyle === 'dashed' ? '5 3' : undefined}
            vectorEffect="non-scaling-stroke"
          />
          <ellipse
            cx="50"
            cy="16"
            rx="48"
            ry="13"
            fill={fillCol}
            stroke={pal.border}
            strokeWidth={1.5}
            vectorEffect="non-scaling-stroke"
          />
        </svg>
      ) : shape === 'queue' ? (
        <svg
          viewBox="0 0 120 60"
          preserveAspectRatio="none"
          className="absolute inset-0 w-full h-full pointer-events-none overflow-visible"
        >
          <rect
            x="2"
            y="2"
            width="116"
            height="56"
            rx="28"
            fill={fillCol}
            stroke={pal.border}
            strokeWidth={selected ? 2.5 : 1.7}
            strokeDasharray={data.borderStyle === 'dashed' ? '5 3' : undefined}
            vectorEffect="non-scaling-stroke"
          />
          <path
            d="M 96,6 Q 106,30 96,54 M 86,6 Q 96,30 86,54"
            fill="none"
            stroke={pal.border}
            strokeWidth={1.4}
            vectorEffect="non-scaling-stroke"
          />
        </svg>
      ) : (
        <div
          className={`absolute inset-0 pointer-events-none ${shape === 'pill' ? 'rounded-full' : 'rounded-xl'}`}
          style={{
            backgroundColor: fillCol,
            border: `1.5px ${data.borderStyle} ${pal.border}`,
            boxShadow: selected ? `0 0 0 2px ${strokeColor}55` : undefined,
          }}
        />
      )}

      <div
        className={`relative z-10 w-full flex items-center justify-center gap-1.5 text-center ${
          shape === 'diamond'
            ? 'px-6 py-3'
            : shape === 'cylinder'
              ? 'px-3 pt-4 pb-1.5'
              : shape === 'queue'
                ? 'pl-3 pr-7 py-1.5'
                : 'px-3 py-1.5'
        }`}
      >
        {!editing && renderBadgeIcon(data.icon, strokeColor)}
        {editing ? (
          <textarea
            ref={inputRef}
            rows={2}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onBlur={commit}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                commit();
              } else if (e.key === 'Escape') {
                e.preventDefault();
                setEditing(false);
              }
            }}
            style={{ fontSize: fontSizePx }}
            className="nodrag nopan nowheel w-full resize-none bg-transparent text-center font-medium text-[var(--text-primary)] focus:outline-none leading-snug"
          />
        ) : (
          <div
            style={{ fontSize: fontSizePx, color: textCol }}
            className="font-medium leading-snug whitespace-pre-wrap break-words"
          >
            {data.text || '标注图形'}
          </div>
        )}
      </div>
    </div>
  );
});

/** 4. 枚举/状态码字典卡片节点（可锚定到具体表字段，支持行内编辑增删码值，并自动写入 Markdown 字典章节） */
export const EnumCardNodeView = memo(function EnumCardNodeView({
  id,
  data,
  selected,
}: NodeProps<EnumCardNode>) {
  const pal = ANNOTATION_PALETTES[data.color] ?? ANNOTATION_PALETTES.purple;
  const accent = pal.swatch === 'transparent' ? '#a855f7' : pal.swatch;
  const [editingTitle, setEditingTitle] = useState(false);
  const [titleDraft, setTitleDraft] = useState(data.title);
  const [editingIdx, setEditingIdx] = useState<number | null>(null);
  const [codeDraft, setCodeDraft] = useState('');
  const [labelDraft, setLabelDraft] = useState('');
  const [noteDraft, setNoteDraft] = useState('');

  const items = Array.isArray(data.enumItems) ? data.enumItems : [];

  const commitTitle = () => {
    data.handlersRef.current.onUpdateData(id, { title: titleDraft.trim() || '枚举字典' });
    setEditingTitle(false);
  };

  const startEditRow = (idx: number) => {
    const it = items[idx];
    if (!it) return;
    setEditingIdx(idx);
    setCodeDraft(it.code);
    setLabelDraft(it.label);
    setNoteDraft(it.note ?? '');
  };

  const commitRow = () => {
    if (editingIdx === null) return;
    const next = items.map((it, idx) =>
      idx === editingIdx
        ? { code: codeDraft.trim() || it.code, label: labelDraft.trim() || it.label, note: noteDraft.trim() || undefined }
        : it,
    );
    data.handlersRef.current.onUpdateData(id, { enumItems: next });
    setEditingIdx(null);
  };

  const addRow = () => {
    const next = [...items, { code: String(items.length + 1), label: '新枚举项' }];
    data.handlersRef.current.onUpdateData(id, { enumItems: next });
    setEditingIdx(next.length - 1);
    setCodeDraft(String(items.length + 1));
    setLabelDraft('新枚举项');
    setNoteDraft('');
  };

  const removeRow = (idx: number) => {
    const next = items.filter((_, i) => i !== idx);
    data.handlersRef.current.onUpdateData(id, { enumItems: next });
    if (editingIdx === idx) setEditingIdx(null);
  };

  const isLocked = Boolean(data.locked || data.layoutLocked);

  return (
    <div
      className="group/anno relative w-full h-full rounded-lg border shadow-md bg-[var(--bg-surface)] flex flex-col overflow-hidden"
      style={{
        borderColor: pal.border,
        boxShadow: selected
          ? `0 0 0 2px ${accent}55`
          : data.bundleHighlighted
            ? '0 0 0 2px rgba(34, 211, 238, 0.55)'
            : undefined,
      }}
      title="双击标题或码值行即可直接编辑；悬停四周圆点可拉批注线锚定到表字段"
    >
      <NodeResizer
        isVisible={selected && !isLocked}
        minWidth={210}
        minHeight={84}
        color={accent}
        handleStyle={{ width: 7, height: 7, borderRadius: 2 }}
        onResizeStart={() => data.handlersRef.current.onResizeStart?.()}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={accent} />

      {/* 枚举卡片标题栏 */}
      <div
        className="px-2.5 py-1.5 flex items-center gap-1.5 border-b shrink-0"
        style={{ backgroundColor: pal.groupHeaderBg, borderColor: pal.border }}
      >
        <span
          className="w-2 h-2 rotate-45 shrink-0"
          style={{ backgroundColor: accent }}
        />
        {data.locked && (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              if (!data.layoutLocked) data.handlersRef.current.onToggleLock?.(id);
            }}
            className="nodrag nopan p-0.5 rounded bg-amber-500/20 border border-amber-400/45 text-amber-300 cursor-pointer shrink-0"
            title={data.layoutLocked ? '已锁定位置' : '已锁定位置（点击解锁）'}
          >
            <Lock className="w-2.5 h-2.5" />
          </button>
        )}
        {data.bundleId && (
          <span
            className="p-0.5 rounded bg-cyan-500/18 border border-cyan-400/40 text-cyan-300 shrink-0"
            title="已加入多对象组合"
          >
            <Link2 className="w-2.5 h-2.5" />
          </span>
        )}
        {editingTitle ? (
          <input
            autoFocus
            value={titleDraft}
            onChange={(e) => setTitleDraft(e.target.value)}
            onBlur={commitTitle}
            onKeyDown={(e) => {
              if (e.key === 'Enter') commitTitle();
              else if (e.key === 'Escape') setEditingTitle(false);
            }}
            className="nodrag nopan nowheel flex-1 min-w-0 px-1 py-0.5 text-[11px] font-semibold rounded bg-[var(--bg-input)] border border-[var(--accent-primary)] text-[var(--text-primary)] focus:outline-none"
          />
        ) : (
          <span
            onDoubleClick={(e) => {
              e.stopPropagation();
              setTitleDraft(data.title);
              setEditingTitle(true);
            }}
            className="text-[11.5px] font-semibold truncate flex-1 cursor-text"
            style={{ color: data.color === 'none' ? 'var(--text-primary)' : pal.text }}
          >
            {data.title || '枚举字典'}
          </span>
        )}
        {data.targetColumn && (
          <span className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)]/80 text-[9.5px] font-mono-code text-[var(--text-secondary)] shrink-0">
            {data.targetColumn}
          </span>
        )}
      </div>

      {/* 码值列表 */}
      <div className="flex-1 overflow-auto divide-y divide-[var(--border-subtle)]/45 text-[11px]">
        {items.length === 0 ? (
          <div className="px-2.5 py-2 text-[10.5px] text-[var(--text-muted)] italic">
            点击下方添加枚举码值...
          </div>
        ) : (
          items.map((it, idx) =>
            editingIdx === idx ? (
              <div key={idx} className="nodrag nopan nowheel px-2 py-1 flex items-center gap-1 bg-[var(--bg-elevated)]/70">
                <input
                  autoFocus
                  value={codeDraft}
                  onChange={(e) => setCodeDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') commitRow();
                    else if (e.key === 'Escape') setEditingIdx(null);
                  }}
                  placeholder="码值"
                  className="w-16 px-1 py-0.5 rounded bg-[var(--bg-input)] border border-[var(--border-strong)] font-mono-code text-[10.5px] text-[var(--text-primary)] focus:outline-none"
                />
                <input
                  value={labelDraft}
                  onChange={(e) => setLabelDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') commitRow();
                    else if (e.key === 'Escape') setEditingIdx(null);
                  }}
                  placeholder="业务含义"
                  className="flex-1 min-w-0 px-1 py-0.5 rounded bg-[var(--bg-input)] border border-[var(--border-strong)] text-[10.5px] text-[var(--text-primary)] focus:outline-none"
                />
                <button
                  type="button"
                  onClick={commitRow}
                  className="px-1.5 py-0.5 rounded bg-[var(--accent-primary)] text-white text-[10px] cursor-pointer shrink-0"
                >
                  定
                </button>
              </div>
            ) : (
              <div
                key={idx}
                onDoubleClick={(e) => {
                  e.stopPropagation();
                  startEditRow(idx);
                }}
                className="group/row px-2.5 py-1 flex items-center gap-2 hover:bg-[var(--bg-hover)]/50"
              >
                <span
                  className="font-mono-code font-semibold shrink-0 max-w-[40%] truncate self-start pt-0.5"
                  style={{ color: data.color === 'none' ? 'var(--text-primary)' : pal.text }}
                  title={it.code}
                >
                  {it.code}
                </span>
                <span className="flex-1 text-right text-[var(--text-primary)] break-words whitespace-normal leading-snug" title={it.note ? `${it.label} · ${it.note}` : it.label}>
                  {it.label}
                  {it.note && <span className="text-[10px] text-[var(--text-muted)] ml-1">· {it.note}</span>}
                </span>
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    removeRow(idx);
                  }}
                  className="nodrag nopan opacity-0 group-hover/row:opacity-100 p-0.5 rounded hover:bg-rose-500/20 text-[var(--text-muted)] hover:text-rose-400 cursor-pointer shrink-0"
                  title="删除此枚举项"
                >
                  <Trash2 className="w-3 h-3" />
                </button>
              </div>
            ),
          )
        )}
      </div>

      {/* 选中时显示快捷追加码值按钮 */}
      {selected && (
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            addRow();
          }}
          className="nodrag nopan w-full py-1 px-2 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/50 hover:bg-[var(--bg-hover)] text-[10.5px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] inline-flex items-center justify-center gap-1 cursor-pointer shrink-0"
        >
          <Plus className="w-3 h-3" />
          添加码值
        </button>
      )}
    </div>
  );
});
