import { useState } from 'react';
import {
  BaseEdge,
  EdgeLabelRenderer,
  getBezierPath,
  getSmoothStepPath,
  type Edge,
  type EdgeProps,
} from '@xyflow/react';

export type EdgeCardinality = '1:1' | '1:N' | 'N:1' | 'N:M';
export type EdgeLabelMode = 'compact' | 'full' | 'hidden';
export type EdgePathType = 'smoothstep' | 'bezier';

export interface ColumnPair {
  sourceColumn: string;
  targetColumn: string;
}

export interface EREdgeActionHandlers {
  onSelectEdge: (edgeId: string) => void;
}

export interface ERFlowEdgeData extends Record<string, unknown> {
  origin: 'fk' | 'custom' | 'annotation';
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
  /** 以下为运行时渲染派生字段，保存快照时剔除 */
  labelMode?: EdgeLabelMode;
  pairIndex?: number;
  pairCount?: number;
  handlersRef?: React.MutableRefObject<EREdgeActionHandlers>;
}

export type ERFlowEdge = Edge<ERFlowEdgeData>;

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
    pairIndex: _pi,
    pairCount: _pc,
    handlersRef: _hr,
    ...rest
  } = data;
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
      if (note) {
        const shortNote = note.length > 12 ? `${note.slice(0, 11)}…` : note;
        return `${card} · ${shortNote}`;
      }
      if (pairs.length > 1) return `${card} · ${pairs.length}列`;
      return card;
    }
    // 物理外键在简洁模式下只放超紧凑 FK 徽标，绝不挡线
    return pairs.length > 1 ? `FK · ${pairs.length}列` : 'FK';
  }

  // 完整模式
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

/** 生成连线悬停浮层详情列表（用于悬停短徽标时无遮挡查阅全部字段映射） */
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
 * - 宽 22px 隐形点击热区 + 点击胶囊标签直接选中连线并置顶，彻底解决文字挡线难选问题
 * - 同对表多条连线自动错开折线中轴（stepPosition）与标签偏移，杜绝相邻标签叠罗汉
 * - 支持折线 (smoothstep) / 曲线 (bezier) 切换与手动偏移微调
 * - 简洁模式下默认只展示极短徽标（如 N:1 / N:1·2列 / FK），悬停即浮显完整字段映射
 */
export function ERRelationEdge({
  id,
  sourceX,
  sourceY,
  targetX,
  targetY,
  sourcePosition,
  targetPosition,
  markerEnd,
  selected,
  data,
}: EdgeProps<ERFlowEdge>) {
  const [hovered, setHovered] = useState(false);

  const origin = data?.origin ?? 'custom';
  const isAnno = origin === 'annotation';
  const isCustom = origin === 'custom';
  const labelMode: EdgeLabelMode = data?.labelMode ?? 'compact';
  const pairIndex = data?.pairIndex ?? 0;
  const pairCount = data?.pairCount ?? 1;
  const bendOffset = data?.bendOffset ?? 0;
  const pathType: EdgePathType = data?.pathType ?? (isAnno ? 'bezier' : 'smoothstep');

  // 同对表多条连线自动错峰：中轴左右错开，避免路径重叠与标签叠罗汉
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

  // 当两表横向间距较窄且同对表有多条连线时，给标签附加柔和的阶梯错开，避免两个胶囊互相盖住
  const dxAbs = Math.abs(targetX - sourceX);
  const dyAbs = Math.abs(targetY - sourceY);
  const extraLabelOffsetX =
    pairCount > 1 && dxAbs >= 120 ? spreadIndex * Math.min(34, dxAbs * 0.14) : 0;
  const extraLabelOffsetY =
    pairCount > 1 && dxAbs < 120 && dyAbs < 60 ? spreadIndex * 18 : 0;

  const finalLabelX = labelX + extraLabelOffsetX;
  const finalLabelY = labelY + extraLabelOffsetY;

  const baseColor = isAnno ? '#22d3ee' : isCustom ? '#a855f7' : '#60a5fa';
  const activeColor = isAnno ? '#67e8f9' : isCustom ? '#d8b4fe' : '#93c5fd';
  const strokeColor = selected || hovered ? activeColor : baseColor;
  const strokeWidth = selected ? 2.6 : hovered ? 2.3 : isCustom ? 1.8 : 1.5;

  const shortText = formatEdgeLabel(data, labelMode === 'hidden' ? (selected || hovered ? 'compact' : 'hidden') : labelMode);
  const hoverLines = buildEdgeHoverLines(data);
  const showDetailPopover = (hovered || selected) && labelMode !== 'full' && hoverLines.length > 0;

  return (
    <>
      <BaseEdge
        id={id}
        path={edgePath}
        markerEnd={markerEnd}
        interactionWidth={22}
        style={{
          stroke: strokeColor,
          strokeWidth,
          strokeDasharray: isAnno ? '4 3' : isCustom ? '6 3' : undefined,
          filter: selected ? `drop-shadow(0 0 4px ${baseColor}aa)` : undefined,
          cursor: 'pointer',
          transition: 'stroke 120ms, stroke-width 120ms',
        }}
      />

      {shortText && (
        <EdgeLabelRenderer>
          <div
            style={{
              position: 'absolute',
              transform: `translate(-50%, -50%) translate(${finalLabelX}px, ${finalLabelY}px)`,
              pointerEvents: 'all',
              zIndex: selected ? 1002 : hovered ? 1001 : 20 + pairIndex,
            }}
            className="nodrag nopan"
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
                  color: selected || hovered ? activeColor : isCustom ? '#c084fc' : isAnno ? '#67e8f9' : '#93c5fd',
                }}
                title="点击选中并编辑此连线；拖拽连线两端端点可直接换绑列"
              >
                {shortText}
              </button>

              {/* 悬停或选中时在胶囊上方优雅展开完整字段映射（不遮挡下方线条与其他胶囊） */}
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
}
