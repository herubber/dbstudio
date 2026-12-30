import { memo, useState } from 'react';
import {
  BaseEdge,
  EdgeLabelRenderer,
  getBezierPath,
  getSmoothStepPath,
  type Edge,
  type EdgeProps,
} from '@xyflow/react';
import type { ERNode } from '@/shared/api/types';

export type EdgeCardinality = '1:1' | '1:N' | 'N:1' | 'N:M';
export type EdgeLabelMode = 'compact' | 'full' | 'hidden';
export type EdgePathType = 'smoothstep' | 'bezier';
export type EdgeRelationKind = 'logical' | 'planned_fk';
export type ERNotationMode = 'arrow' | 'crowsfoot';

export interface ColumnPair {
  sourceColumn: string;
  targetColumn: string;
}

export interface EREdgeActionHandlers {
  onSelectEdge: (edgeId: string) => void;
}

export interface ERFlowEdgeData extends Record<string, unknown> {
  origin: 'fk' | 'custom' | 'annotation';
  /** 自定义表间关系语义：logical（默认，业务弱关联/逻辑外键）| planned_fk（规划待落库外键） */
  relationKind?: EdgeRelationKind;
  sourceColumn?: string;
  targetColumn?: string;
  columnPairs?: ColumnPair[];
  cardinality?: EdgeCardinality;
  note?: string;
  fkName?: string;
  onDelete?: string;
  onUpdate?: string;
  /** 连线路径风格（默认表间关系为折线 smoothstep，批注为曲线 bezier） */
  pathType?: EdgePathType;
  /** 手动微调折线中轴/曲线弯曲偏移量（范围约 -0.35 ~ +0.35） */
  bendOffset?: number;
  /** 仅 origin === 'annotation' 生效：两端箭头 */
  bidirectional?: boolean;
  /** 仅 origin === 'annotation' 生效：虚线数据流动效 */
  animated?: boolean;
  /** 以下为运行时渲染派生字段，保存快照时剔除 */
  labelMode?: EdgeLabelMode;
  notation?: ERNotationMode;
  pairIndex?: number;
  pairCount?: number;
  handlersRef?: React.MutableRefObject<EREdgeActionHandlers>;
}

export type ERFlowEdge = Edge<ERFlowEdgeData>;

/** 将 tabId 规范化为安全的 SVG Marker ID 前缀（隔离多 ER 页签防隐藏 DOM 遮蔽） */
export function sanitizeMarkerPrefix(tabId: string): string {
  return `er-${tabId.replace(/[^a-zA-Z0-9_-]/g, '_')}`;
}

/** 推算边的有效基数：物理 FK 根据源表外键列的唯一性/单列主键自动推导 1:1 或 N:1 */
export function inferEdgeCardinality(data?: ERFlowEdgeData, srcEntity?: ERNode): EdgeCardinality {
  if (data?.cardinality) return data.cardinality;
  if (data?.origin === 'fk' && srcEntity) {
    const pairs = getEdgeColumnPairs(data).filter((p) => p.sourceColumn.trim());
    if (pairs.length === 1) {
      const targetCol = pairs[0]!.sourceColumn.trim().toLowerCase();
      const pkCount = srcEntity.columns.filter((c) => c.is_primary_key).length;
      const col = srcEntity.columns.find((c) => c.name.toLowerCase() === targetCol);
      if (col && (col.unique || (col.is_primary_key && pkCount === 1))) {
        return '1:1';
      }
    } else if (pairs.length > 1 && Array.isArray(srcEntity.indexes)) {
      const want = new Set(pairs.map((p) => p.sourceColumn.trim().toLowerCase()));
      for (const idx of srcEntity.indexes) {
        if (idx.unique && idx.columns.length === want.size) {
          if (idx.columns.every((c) => want.has(c.toLowerCase()))) {
            return '1:1';
          }
        }
      }
    }
  }
  return 'N:1';
}

/** 根据当前记法（箭头/鸦足）与边语义解析 React Flow 使用的 markerStart / markerEnd 字符串 ID */
export function resolveEdgeMarkerIds(
  edge: ERFlowEdge,
  tabId: string,
  notation: ERNotationMode,
  srcEntity?: ERNode,
): { markerStart?: string; markerEnd?: string } {
  const prefix = sanitizeMarkerPrefix(tabId);
  const origin = edge.data?.origin ?? 'custom';

  if (origin === 'annotation') {
    return {
      markerStart: edge.data?.bidirectional ? `${prefix}-arrow-start` : undefined,
      markerEnd: `${prefix}-arrow-end`,
    };
  }

  if (notation === 'crowsfoot') {
    const card = inferEdgeCardinality(edge.data, srcEntity);
    const srcMany = card === 'N:1' || card === 'N:M';
    const tgtMany = card === '1:N' || card === 'N:M';
    return {
      markerStart: srcMany ? `${prefix}-cf-many-start` : `${prefix}-cf-one-start`,
      markerEnd: tgtMany ? `${prefix}-cf-many-end` : `${prefix}-cf-one-end`,
    };
  }

  return {
    markerStart: undefined,
    markerEnd: `${prefix}-arrow-end`,
  };
}

/**
 * 页签隔离的 SVG Marker 定义：
 * - 所有 Marker ID 带 tabId 前缀，彻底杜绝多 ER 标签页隐藏 DOM 互相遮蔽
 * - 统一使用 context-stroke / context-fill，连线选中与悬停变色时端点符号自动同步高亮
 */
export const ERCrowsFootDefs = memo(function ERCrowsFootDefs({ tabId }: { tabId: string }) {
  const p = sanitizeMarkerPrefix(tabId);
  return (
    <svg
      aria-hidden="true"
      style={{ position: 'absolute', width: 0, height: 0, pointerEvents: 'none', overflow: 'hidden' }}
    >
      <defs>
        {/* 标准实心箭头（终点） */}
        <marker
          id={`${p}-arrow-end`}
          viewBox="0 0 12 12"
          markerWidth="13"
          markerHeight="13"
          refX="10"
          refY="6"
          orient="auto"
          markerUnits="userSpaceOnUse"
        >
          <path d="M 1 2 L 10 6 L 1 10 z" fill="context-stroke" />
        </marker>

        {/* 标准实心箭头（双向起点，朝向离开曲线指向源端点） */}
        <marker
          id={`${p}-arrow-start`}
          viewBox="0 0 12 12"
          markerWidth="13"
          markerHeight="13"
          refX="2"
          refY="6"
          orient="auto"
          markerUnits="userSpaceOnUse"
        >
          <path d="M 11 2 L 2 6 L 11 10 z" fill="context-stroke" />
        </marker>

        {/* Crow's Foot 一端 ||（终点，贴近目标节点边缘） */}
        <marker
          id={`${p}-cf-one-end`}
          viewBox="0 0 16 16"
          markerWidth="16"
          markerHeight="16"
          refX="15"
          refY="8"
          orient="auto"
          markerUnits="userSpaceOnUse"
        >
          <path
            d="M 1 8 L 15 8 M 7 2.5 L 7 13.5 M 11 2.5 L 11 13.5"
            fill="none"
            stroke="context-stroke"
            strokeWidth="1.7"
            strokeLinecap="round"
          />
        </marker>

        {/* Crow's Foot 一端 ||（起点，贴近源节点边缘） */}
        <marker
          id={`${p}-cf-one-start`}
          viewBox="0 0 16 16"
          markerWidth="16"
          markerHeight="16"
          refX="1"
          refY="8"
          orient="auto"
          markerUnits="userSpaceOnUse"
        >
          <path
            d="M 1 8 L 15 8 M 5 2.5 L 5 13.5 M 9 2.5 L 9 13.5"
            fill="none"
            stroke="context-stroke"
            strokeWidth="1.7"
            strokeLinecap="round"
          />
        </marker>

        {/* Crow's Foot 多端 三叉鸦足（终点，三叉张开抵向目标节点） */}
        <marker
          id={`${p}-cf-many-end`}
          viewBox="0 0 18 18"
          markerWidth="18"
          markerHeight="18"
          refX="16"
          refY="9"
          orient="auto"
          markerUnits="userSpaceOnUse"
        >
          <path
            d="M 1 9 L 16 9 M 16 2.5 L 4 9 L 16 15.5"
            fill="none"
            stroke="context-stroke"
            strokeWidth="1.7"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </marker>

        {/* Crow's Foot 多端 三叉鸦足（起点，三叉张开抵向源节点） */}
        <marker
          id={`${p}-cf-many-start`}
          viewBox="0 0 18 18"
          markerWidth="18"
          markerHeight="18"
          refX="2"
          refY="9"
          orient="auto"
          markerUnits="userSpaceOnUse"
        >
          <path
            d="M 2 9 L 17 9 M 2 2.5 L 14 9 L 2 15.5"
            fill="none"
            stroke="context-stroke"
            strokeWidth="1.7"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </marker>
      </defs>
    </svg>
  );
});

/** 统一解析边上的字段对应关系列表（兼容旧版逗号串与新版 columnPairs） */
export function getEdgeColumnPairs(data?: ERFlowEdgeData): ColumnPair[] {
  if (!data) return [];
  if (Array.isArray(data.columnPairs) && data.columnPairs.length > 0) {
    return data.columnPairs;
  }
  const srcList = (data.sourceColumn || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  const tgtList = (data.targetColumn || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  const maxLen = Math.max(srcList.length, tgtList.length);
  if (maxLen === 0) return [];
  const pairs: ColumnPair[] = [];
  for (let i = 0; i < maxLen; i++) {
    pairs.push({
      sourceColumn: srcList[i] ?? '',
      targetColumn: tgtList[i] ?? '',
    });
  }
  return pairs;
}

/** 将 columnPairs 规范化并同步回 sourceColumn / targetColumn 字段（编辑期默认保留空占位行以便用户新增后逐个下拉选列） */
export function normalizeEdgePairsData(
  data: ERFlowEdgeData,
  pairs: ColumnPair[],
  opts?: { dropEmpty?: boolean },
): ERFlowEdgeData {
  const normalized = pairs.map((p) => ({
    sourceColumn: p.sourceColumn.trim(),
    targetColumn: p.targetColumn.trim(),
  }));
  const kept = opts?.dropEmpty
    ? normalized.filter((p) => p.sourceColumn || p.targetColumn)
    : normalized;
  const nonEmpty = kept.filter((p) => p.sourceColumn || p.targetColumn);
  const srcJoined = nonEmpty.map((p) => p.sourceColumn).filter(Boolean).join(', ');
  const tgtJoined = nonEmpty.map((p) => p.targetColumn).filter(Boolean).join(', ');
  return {
    ...data,
    columnPairs: kept,
    sourceColumn: srcJoined,
    targetColumn: tgtJoined,
  };
}

/** 提取序列化持久化用的干净 ERFlowEdgeData（剥离运行时引用和派生索引，并清理未填写的空字段占位行） */
export function stripRuntimeEdgeData(
  data?: ERFlowEdgeData,
  opts?: { dropEmptyPairs?: boolean },
): ERFlowEdgeData {
  if (!data) return { origin: 'custom' };
  const {
    labelMode: _lm,
    notation: _nt,
    pairIndex: _pi,
    pairCount: _pc,
    handlersRef: _hr,
    ...rest
  } = data;
  // bidirectional 与 animated 仅在 annotation 边上允许持久化
  if (rest.origin !== 'annotation') {
    delete rest.bidirectional;
    delete rest.animated;
  }
  if (opts?.dropEmptyPairs && Array.isArray(rest.columnPairs)) {
    return normalizeEdgePairsData(rest, rest.columnPairs, { dropEmpty: true });
  }
  return rest;
}

/** 按指定显示模式格式化连线胶囊文案（compact 极简模式防遮挡；full 完整模式） */
export function formatEdgeLabel(data?: ERFlowEdgeData, mode: EdgeLabelMode = 'compact'): string {
  if (!data || mode === 'hidden') return '';
  const pairs = getEdgeColumnPairs(data).filter((p) => p.sourceColumn.trim() || p.targetColumn.trim());
  const note = data.note?.trim() || '';

  if (data.origin === 'annotation') {
    if (!note) return '';
    return mode === 'compact' && note.length > 14 ? `${note.slice(0, 13)}…` : note;
  }

  if (mode === 'compact') {
    if (data.origin === 'custom') {
      const card = data.cardinality || 'N:1';
      const prefix = data.relationKind === 'planned_fk' ? '拟FK·' : '';
      if (note) {
        const shortNote = note.length > 12 ? `${note.slice(0, 11)}…` : note;
        return `${prefix}${card} · ${shortNote}`;
      }
      if (pairs.length > 1) return `${prefix}${card} · ${pairs.length}列`;
      return `${prefix}${card}`;
    }
    return pairs.length > 1 ? `FK · ${pairs.length}列` : 'FK';
  }

  const colPart =
    pairs.length > 0
      ? pairs.map((p) => `${p.sourceColumn || '*'} → ${p.targetColumn || '*'}`).join(' & ')
      : '';
  if (data.origin === 'custom') {
    const parts: string[] = [];
    if (data.cardinality) parts.push(`[${data.cardinality}]`);
    if (note) parts.push(note);
    if (colPart) parts.push(colPart);
    return parts.join(' ');
  }
  return colPart || data.fkName || 'FK';
}

function buildEdgeHoverLines(data?: ERFlowEdgeData): string[] {
  if (!data) return [];
  const lines: string[] = [];
  if (data.note?.trim()) lines.push(data.note.trim());
  const pairs = getEdgeColumnPairs(data).filter((p) => p.sourceColumn.trim() || p.targetColumn.trim());
  for (const p of pairs) {
    lines.push(`${p.sourceColumn || '*'}  →  ${p.targetColumn || '*'}`);
  }
  if (data.origin === 'fk') {
    if (data.fkName) lines.push(`约束: ${data.fkName}`);
    if (data.onDelete && data.onDelete !== 'NO ACTION') lines.push(`ON DELETE ${data.onDelete}`);
  }
  return lines;
}

/**
 * 增强型 ER 关系连线组件：
 * - 完整透传 markerStart 与 markerEnd，支持标准箭头与 Crow's Foot 专业鸦足双记法
 * - 宽 22px 隐形点击热区 + 点击胶囊标签直接选中连线并置顶
 * - 同对表多条连线自动错开折线中轴（stepPosition）与标签偏移
 * - 批注连线支持可选双向箭头与虚线流动动效
 */
export const ERRelationEdge = memo(function ERRelationEdge({
  id,
  sourceX,
  sourceY,
  targetX,
  targetY,
  sourcePosition,
  targetPosition,
  markerStart,
  markerEnd,
  selected,
  data,
}: EdgeProps<ERFlowEdge>) {
  const [hovered, setHovered] = useState(false);

  const origin = data?.origin ?? 'custom';
  const isAnno = origin === 'annotation';
  const isCustom = origin === 'custom';
  const isPlannedFK = isCustom && data?.relationKind === 'planned_fk';
  const labelMode: EdgeLabelMode = data?.labelMode ?? 'compact';
  const pairIndex = data?.pairIndex ?? 0;
  const pairCount = data?.pairCount ?? 1;
  const bendOffset = data?.bendOffset ?? 0;
  const pathType: EdgePathType = data?.pathType ?? (isAnno ? 'bezier' : 'smoothstep');

  const spreadIndex = pairCount > 1 ? pairIndex - (pairCount - 1) / 2 : 0;
  const autoStepDelta = pairCount > 1 ? Math.max(-0.26, Math.min(0.26, spreadIndex * 0.14)) : 0;
  const stepPosition = Math.max(0.14, Math.min(0.86, 0.5 + autoStepDelta + bendOffset));

  let edgePath = '';
  let labelX = 0;
  let labelY = 0;

  if (pathType === 'bezier') {
    const curvature = Math.max(0.1, Math.min(0.85, 0.28 + spreadIndex * 0.14 + bendOffset * 0.6));
    const [p, lx, ly] = getBezierPath({
      sourceX,
      sourceY,
      sourcePosition,
      targetX,
      targetY,
      targetPosition,
      curvature,
    });
    edgePath = p;
    labelX = lx;
    labelY = ly;
  } else {
    const [p, lx, ly] = getSmoothStepPath({
      sourceX,
      sourceY,
      sourcePosition,
      targetX,
      targetY,
      targetPosition,
      borderRadius: 10,
      offset: 20 + pairIndex * 6,
      stepPosition,
    });
    edgePath = p;
    labelX = lx;
    labelY = ly;
  }

  const dxAbs = Math.abs(targetX - sourceX);
  const dyAbs = Math.abs(targetY - sourceY);
  const extraLabelOffsetX =
    pairCount > 1 && dxAbs >= 120 ? spreadIndex * Math.min(34, dxAbs * 0.14) : 0;
  const extraLabelOffsetY =
    pairCount > 1 && dxAbs < 120 && dyAbs < 60 ? spreadIndex * 18 : 0;

  const finalLabelX = labelX + extraLabelOffsetX;
  const finalLabelY = labelY + extraLabelOffsetY;

  const baseColor = isAnno ? '#22d3ee' : isPlannedFK ? '#10b981' : isCustom ? '#a855f7' : '#60a5fa';
  const activeColor = isAnno ? '#67e8f9' : isPlannedFK ? '#34d399' : isCustom ? '#d8b4fe' : '#93c5fd';
  const strokeColor = selected || hovered ? activeColor : baseColor;
  const strokeWidth = selected ? 2.6 : hovered ? 2.3 : isCustom ? 1.8 : 1.5;

  const shortText = formatEdgeLabel(
    data,
    labelMode === 'hidden' ? (selected || hovered ? 'compact' : 'hidden') : labelMode,
  );
  const hoverLines = buildEdgeHoverLines(data);
  const showDetailPopover = (hovered || selected) && labelMode !== 'full' && hoverLines.length > 0;

  return (
    <>
      <BaseEdge
        id={id}
        path={edgePath}
        markerStart={markerStart}
        markerEnd={markerEnd}
        interactionWidth={22}
        style={{
          stroke: strokeColor,
          strokeWidth,
          strokeDasharray: isAnno ? (data?.animated ? '6 4' : '4 3') : isCustom ? '6 3' : undefined,
          filter: selected ? `drop-shadow(0 0 4px ${baseColor}aa)` : undefined,
          cursor: 'pointer',
          transition: 'stroke 120ms, stroke-width 120ms',
        }}
      />

      {shortText && (
        <EdgeLabelRenderer>
          <div
            data-edge-id={id}
            style={{
              position: 'absolute',
              transform: `translate(-50%, -50%) translate(${finalLabelX}px, ${finalLabelY}px)`,
              pointerEvents: 'all',
              zIndex: selected ? 1002 : hovered ? 1001 : 20 + pairIndex,
            }}
            className="er-edge-label nodrag nopan"
            onMouseEnter={() => setHovered(true)}
            onMouseLeave={() => setHovered(false)}
            onClick={(e) => {
              e.stopPropagation();
              data?.handlersRef?.current.onSelectEdge(id);
            }}
          >
            <div className="relative flex flex-col items-center">
              <button
                type="button"
                className={`px-1.5 py-0.5 rounded-full text-[10px] leading-none font-mono-code border shadow-sm cursor-pointer transition-all select-none whitespace-nowrap ${
                  selected
                    ? 'scale-105 font-semibold ring-1 ring-white/40'
                    : hovered
                      ? 'scale-105 font-semibold'
                      : 'opacity-90 hover:opacity-100'
                }`}
                style={{
                  backgroundColor: 'var(--bg-surface)',
                  borderColor: selected || hovered ? activeColor : `${baseColor}88`,
                  color:
                    selected || hovered
                      ? activeColor
                      : isPlannedFK
                        ? '#34d399'
                        : isCustom
                          ? '#c084fc'
                          : isAnno
                            ? '#67e8f9'
                            : '#93c5fd',
                }}
                title="点击选中并编辑此连线；拖拽连线两端端点可直接换绑列"
              >
                {shortText}
              </button>

              {showDetailPopover && (
                <div
                  className="pointer-events-none absolute bottom-full mb-1.5 px-2 py-1 rounded-md border bg-[var(--bg-surface)]/95 shadow-xl text-[10.5px] font-mono-code whitespace-nowrap space-y-0.5 backdrop-blur-[3px]"
                  style={{ borderColor: `${baseColor}77`, color: 'var(--text-primary)' }}
                >
                  {hoverLines.map((ln, idx) => (
                    <div key={idx} className={idx === 0 && data?.note?.trim() ? 'text-[var(--text-secondary)] font-sans' : ''}>
                      {ln}
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>
        </EdgeLabelRenderer>
      )}
    </>
  );
});
