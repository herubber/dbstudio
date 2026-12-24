import { useEffect, useRef, useState } from 'react';
import {
  Handle,
  NodeResizer,
  Position,
  type Node,
  type NodeProps,
} from '@xyflow/react';

/** ER 图画布拖放标注元件的自定义 MIME 类型 */
export const ER_ANNOTATION_DRAG_MIME = 'application/x-dbstudio-er-annotation';

export type PalettePresetKind = 'group' | 'text' | 'note' | 'shape';
export type AnnotationColorKey =
  | 'blue'
  | 'emerald'
  | 'purple'
  | 'amber'
  | 'rose'
  | 'cyan'
  | 'slate'
  | 'none';
export type AnnotationBorderStyle = 'solid' | 'dashed';
export type AnnotationFontSize = 'sm' | 'md' | 'lg' | 'xl';
export type AnnotationAlign = 'left' | 'center' | 'right';
export type AnnotationShapeKind = 'rounded' | 'pill' | 'diamond';

export interface PaletteStyleSpec {
  key: AnnotationColorKey;
  label: string;
  swatch: string;
  border: string;
  groupBg: string;
  groupHeaderBg: string;
  noteBg: string;
  text: string;
  svgFill: string;
  svgGroupFill: string;
  svgStroke: string;
  svgText: string;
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
    svgFill: 'rgba(59,130,246,0.18)',
    svgGroupFill: 'rgba(59,130,246,0.09)',
    svgStroke: '#3b82f6',
    svgText: '#93c5fd',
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
    svgFill: 'rgba(16,185,129,0.18)',
    svgGroupFill: 'rgba(16,185,129,0.09)',
    svgStroke: '#10b981',
    svgText: '#6ee7b7',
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
    svgFill: 'rgba(168,85,247,0.18)',
    svgGroupFill: 'rgba(168,85,247,0.09)',
    svgStroke: '#a855f7',
    svgText: '#d8b4fe',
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
    svgFill: 'rgba(245,158,11,0.2)',
    svgGroupFill: 'rgba(245,158,11,0.09)',
    svgStroke: '#f59e0b',
    svgText: '#fcd34d',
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
    svgFill: 'rgba(244,63,94,0.18)',
    svgGroupFill: 'rgba(244,63,94,0.09)',
    svgStroke: '#f43f5e',
    svgText: '#fda4af',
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
    svgFill: 'rgba(6,182,212,0.18)',
    svgGroupFill: 'rgba(6,182,212,0.09)',
    svgStroke: '#06b6d4',
    svgText: '#67e8f9',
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
    svgFill: 'rgba(148,163,184,0.16)',
    svgGroupFill: 'rgba(148,163,184,0.08)',
    svgStroke: '#64748b',
    svgText: '#cbd5e1',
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
    svgFill: 'none',
    svgGroupFill: 'none',
    svgStroke: '#64748b',
    svgText: '#e6edf3',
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

export const FONT_SIZE_PX: Record<AnnotationFontSize, number> = {
  sm: 11,
  md: 13,
  lg: 16,
  xl: 20,
};

/** 标注节点共享回调引用（防止引用变更引发节点无效重渲染） */
export interface AnnotationActionHandlers {
  onUpdateData: (nodeId: string, patch: Record<string, unknown>) => void;
  onResizeEnd: () => void;
}

export type GroupZoneNodeData = {
  title: string;
  description: string;
  color: AnnotationColorKey;
  borderStyle: AnnotationBorderStyle;
  handlersRef: React.MutableRefObject<AnnotationActionHandlers>;
};

export type TextNoteNodeData = {
  variant: 'text' | 'note';
  text: string;
  color: AnnotationColorKey;
  fontSize: AnnotationFontSize;
  align: AnnotationAlign;
  handlersRef: React.MutableRefObject<AnnotationActionHandlers>;
};

export type ShapeBadgeNodeData = {
  shape: AnnotationShapeKind;
  text: string;
  color: AnnotationColorKey;
  borderStyle: AnnotationBorderStyle;
  fontSize: AnnotationFontSize;
  handlersRef: React.MutableRefObject<AnnotationActionHandlers>;
};

export type GroupZoneNode = Node<GroupZoneNodeData, 'groupZone'>;
export type TextNoteNode = Node<TextNoteNodeData, 'textNote'>;
export type ShapeBadgeNode = Node<ShapeBadgeNodeData, 'shapeBadge'>;
export type ERAnnotationNode = GroupZoneNode | TextNoteNode | ShapeBadgeNode;

/** 持久化到 SavedERPayload.annotations 的序列化结构 */
export interface SavedERAnnotation {
  id: string;
  type: 'groupZone' | 'textNote' | 'shapeBadge';
  position: { x: number; y: number };
  width: number;
  height: number;
  data: {
    title?: string;
    description?: string;
    variant?: 'text' | 'note';
    shape?: AnnotationShapeKind;
    text?: string;
    color: AnnotationColorKey;
    borderStyle?: AnnotationBorderStyle;
    fontSize?: AnnotationFontSize;
    align?: AnnotationAlign;
  };
}

export function isAnnotationNodeType(type?: string): type is 'groupZone' | 'textNote' | 'shapeBadge' {
  return type === 'groupZone' || type === 'textNote' || type === 'shapeBadge';
}

export function getAnnotationBounds(node: ERAnnotationNode): { width: number; height: number } {
  const defaultW = node.type === 'groupZone' ? 440 : node.type === 'shapeBadge' ? 160 : 220;
  const defaultH = node.type === 'groupZone' ? 300 : node.type === 'shapeBadge' ? 58 : 96;
  const w =
    (typeof node.measured?.width === 'number' && node.measured.width > 20
      ? node.measured.width
      : typeof node.width === 'number' && node.width > 20
        ? node.width
        : typeof node.style?.width === 'number' && node.style.width > 20
          ? node.style.width
          : defaultW);
  const h =
    (typeof node.measured?.height === 'number' && node.measured.height > 20
      ? node.measured.height
      : typeof node.height === 'number' && node.height > 20
        ? node.height
        : typeof node.style?.height === 'number' && node.style.height > 20
          ? node.style.height
          : defaultH);
  return { width: Math.round(w), height: Math.round(h) };
}

/** 通用四向微悬停连线锚点（让分组框、文字、便签与图形都能自由连线） */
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

/** 1. 业务分组框节点（永久锁定底层、内部区域鼠标穿透，仅顶部标题栏可拖动/选中，绝不干扰框内表与连线操作） */
export function GroupZoneNodeView({ id, data, selected }: NodeProps<GroupZoneNode>) {
  const pal = ANNOTATION_PALETTES[data.color] ?? ANNOTATION_PALETTES.blue;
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
      data.handlersRef.current.onUpdateData(id, { title: draft.trim() || '业务分组' });
    } else if (editingField === 'desc') {
      data.handlersRef.current.onUpdateData(id, { description: draft.trim() });
    }
    setEditingField(null);
  };

  const accent = pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch;

  return (
    <div
      className="group/anno relative w-full h-full rounded-xl flex flex-col transition-shadow pointer-events-none"
      style={{
        backgroundColor: pal.groupBg,
        border: `1.5px ${data.borderStyle} ${pal.border}`,
        boxShadow: selected ? `0 0 0 2px ${accent}55` : undefined,
      }}
    >
      <NodeResizer
        isVisible={selected}
        minWidth={180}
        minHeight={120}
        color={accent}
        handleStyle={{ width: 9, height: 9, borderRadius: 2, pointerEvents: 'auto' }}
        lineStyle={{ pointerEvents: 'auto' }}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={accent} />

      {/* 仅顶部业务域标题栏响应点击与拖动（er-group-drag-handle），框内空白 100% 穿透给里面的表与连线 */}
      <div
        className="er-group-drag-handle pointer-events-auto px-3 py-1.5 rounded-t-[10px] flex items-center gap-2 border-b select-none cursor-grab active:cursor-grabbing"
        style={{
          backgroundColor: pal.groupHeaderBg,
          borderColor: pal.border,
        }}
        title="拖动标题栏可联动移动框内所有对象；按住 Alt 拖动仅移框；框内表可直接独立拖动"
      >
        <span
          className="w-2.5 h-2.5 rounded-full shrink-0"
          style={{ backgroundColor: pal.swatch === 'transparent' ? '#94a3b8' : pal.swatch }}
        />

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
            className="text-xs font-semibold tracking-wide truncate cursor-text"
            style={{ color: data.color === 'none' ? 'var(--text-primary)' : pal.text }}
            title="双击编辑分组标题（拖动标题栏联动框内表，按住 Alt 仅移框）"
          >
            {data.title || '业务分组'}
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
            title={data.description ? `${data.description}（双击编辑）` : '双击添加业务域说明'}
          >
            {data.description || (selected ? '双击添加说明...' : '')}
          </span>
        )}
      </div>

      {/* 底部极淡操作提示（仅选中时浮现，完全不拦截鼠标） */}
      {selected && (
        <div className="mt-auto px-2.5 py-1 text-[10px] text-[var(--text-muted)]/85 pointer-events-none select-none flex justify-end">
          拖标题栏联动整组 · Alt+拖标题栏仅移框 · 框内表可直接拖动
        </div>
      )}
    </div>
  );
}

/** 2. 文字说明 / 批注便签卡片节点（支持双击多行编辑、字号、对齐与自由拉批注连线） */
export function TextNoteNodeView({ id, data, selected }: NodeProps<TextNoteNode>) {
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

  return (
    <div
      onDoubleClick={(e) => {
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
              boxShadow: selected ? `0 0 0 2px ${pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch}55` : undefined,
            }
          : {
              borderColor: selected ? 'var(--accent-primary)' : undefined,
              borderStyle: selected ? 'dashed' : undefined,
            }
      }
      title="双击编辑文字内容；悬停四周圆点可拉批注连线指向表或字段"
    >
      <NodeResizer
        isVisible={selected}
        minWidth={100}
        minHeight={38}
        color={pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch}
        handleStyle={{ width: 7, height: 7, borderRadius: 2 }}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={pal.swatch === 'transparent' ? '#60a5fa' : pal.swatch} />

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
}

/** 3. 轻量标注图形节点（圆角卡片 / 流程胶囊 / 菱形判断，支持双击编辑文字与四向连线） */
export function ShapeBadgeNodeView({ id, data, selected }: NodeProps<ShapeBadgeNode>) {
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
  const isDiamond = data.shape === 'diamond';
  const isPill = data.shape === 'pill';

  return (
    <div
      onDoubleClick={(e) => {
        e.stopPropagation();
        setDraft(data.text);
        setEditing(true);
      }}
      className="group/anno relative w-full h-full flex items-center justify-center select-none"
      title="双击编辑文字；悬停四周圆点可拉连线"
    >
      <NodeResizer
        isVisible={selected}
        minWidth={90}
        minHeight={42}
        color={strokeColor}
        handleStyle={{ width: 7, height: 7, borderRadius: 2 }}
        onResizeEnd={() => data.handlersRef.current.onResizeEnd()}
      />
      <AnnotationHandles accent={strokeColor} />

      {isDiamond ? (
        <svg
          viewBox="0 0 100 100"
          preserveAspectRatio="none"
          className="absolute inset-0 w-full h-full pointer-events-none overflow-visible"
        >
          <polygon
            points="50,2 98,50 50,98 2,50"
            fill={data.color === 'none' ? 'var(--bg-surface)' : pal.noteBg}
            stroke={pal.border}
            strokeWidth={selected ? 2.6 : 1.8}
            strokeDasharray={data.borderStyle === 'dashed' ? '5 3' : undefined}
            vectorEffect="non-scaling-stroke"
          />
        </svg>
      ) : (
        <div
          className={`absolute inset-0 pointer-events-none ${isPill ? 'rounded-full' : 'rounded-xl'}`}
          style={{
            backgroundColor: data.color === 'none' ? 'var(--bg-surface)' : pal.noteBg,
            border: `1.5px ${data.borderStyle} ${pal.border}`,
            boxShadow: selected ? `0 0 0 2px ${strokeColor}55` : undefined,
          }}
        />
      )}

      <div className={`relative z-10 w-full text-center ${isDiamond ? 'px-6 py-3' : 'px-3 py-1.5'}`}>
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
            style={{
              fontSize: fontSizePx,
              color: data.color === 'none' ? 'var(--text-primary)' : pal.text,
            }}
            className="font-medium leading-snug whitespace-pre-wrap break-words"
          >
            {data.text || '标注图形'}
          </div>
        )}
      </div>
    </div>
  );
}

/** 渲染底层业务分组框到离线 SVG */
export function renderGroupZoneSVG(
  node: GroupZoneNode,
  shiftX: number,
  shiftY: number,
  esc: (s: string) => string,
): string[] {
  const { width, height } = getAnnotationBounds(node);
  const px = node.position.x + shiftX;
  const py = node.position.y + shiftY;
  const pal = ANNOTATION_PALETTES[node.data.color] ?? ANNOTATION_PALETTES.blue;
  const dash = node.data.borderStyle === 'dashed' ? ' stroke-dasharray="6 4"' : '';
  const out: string[] = [
    `<g transform="translate(${px},${py})">`,
    `  <rect width="${width}" height="${height}" rx="12" fill="${pal.svgGroupFill}" stroke="${pal.svgStroke}" stroke-width="1.5"${dash}/>`,
    `  <rect width="${width}" height="30" rx="12" fill="${pal.svgFill}"/>`,
    `  <circle cx="14" cy="15" r="4" fill="${pal.svgStroke}"/>`,
    `  <text x="26" y="19" fill="${pal.svgText}" font-size="12" font-weight="600" font-family="sans-serif">${esc(node.data.title || '业务分组')}</text>`,
  ];
  if (node.data.description) {
    out.push(
      `  <text x="${width - 12}" y="19" text-anchor="end" fill="#94a3b8" font-size="10.5" font-family="sans-serif">${esc(node.data.description)}</text>`,
    );
  }
  out.push(`</g>`);
  return out;
}

/** 渲染顶层文字说明 / 批注便签 / 标注图形到离线 SVG */
export function renderForegroundAnnotationSVG(
  node: TextNoteNode | ShapeBadgeNode,
  shiftX: number,
  shiftY: number,
  esc: (s: string) => string,
): string[] {
  const { width, height } = getAnnotationBounds(node);
  const px = node.position.x + shiftX;
  const py = node.position.y + shiftY;
  const pal = ANNOTATION_PALETTES[node.data.color] ?? ANNOTATION_PALETTES.amber;
  const fs = FONT_SIZE_PX[node.data.fontSize] ?? 13;
  const out: string[] = [`<g transform="translate(${px},${py})">`];

  if (node.type === 'textNote') {
    const isNote = node.data.variant === 'note';
    if (isNote) {
      out.push(
        `  <rect width="${width}" height="${height}" rx="8" fill="${pal.svgFill}" stroke="${pal.svgStroke}" stroke-width="1.2"/>`,
        `  <rect width="3.5" height="${height}" rx="2" fill="${pal.svgStroke}"/>`,
      );
    }
    const textLines = (node.data.text || '').split('\n');
    const anchor =
      node.data.align === 'center' ? 'middle' : node.data.align === 'right' ? 'end' : 'start';
    const tx =
      node.data.align === 'center' ? width / 2 : node.data.align === 'right' ? width - 10 : isNote ? 12 : 6;
    const fill = !isNote && node.data.color !== 'none' ? pal.svgText : '#e6edf3';
    textLines.forEach((line, i) => {
      const ty = 12 + fs + i * (fs + 5);
      if (ty <= height - 4) {
        out.push(
          `  <text x="${tx}" y="${ty}" text-anchor="${anchor}" fill="${fill}" font-size="${fs}" font-family="sans-serif">${esc(line)}</text>`,
        );
      }
    });
  } else {
    const dash = node.data.borderStyle === 'dashed' ? ' stroke-dasharray="5 3"' : '';
    if (node.data.shape === 'diamond') {
      const pts = `${width / 2},2 ${width - 2},${height / 2} ${width / 2},${height - 2} 2,${height / 2}`;
      out.push(
        `  <polygon points="${pts}" fill="${pal.svgFill}" stroke="${pal.svgStroke}" stroke-width="1.5"${dash}/>`,
      );
    } else {
      const rx = node.data.shape === 'pill' ? height / 2 : 12;
      out.push(
        `  <rect width="${width}" height="${height}" rx="${rx}" fill="${pal.svgFill}" stroke="${pal.svgStroke}" stroke-width="1.5"${dash}/>`,
      );
    }
    const textLines = (node.data.text || '').split('\n');
    const totalH = textLines.length * (fs + 4);
    const startY = (height - totalH) / 2 + fs;
    textLines.forEach((line, i) => {
      out.push(
        `  <text x="${width / 2}" y="${startY + i * (fs + 4)}" text-anchor="middle" fill="${pal.svgText}" font-size="${fs}" font-weight="600" font-family="sans-serif">${esc(line)}</text>`,
      );
    });
  }

  out.push(`</g>`);
  return out;
}
