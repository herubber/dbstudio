import { memo, useRef } from 'react';
import { useOnViewportChange } from '@xyflow/react';
import { Eye, EyeOff, Flashlight, X } from 'lucide-react';
import { EMPTY_STR_ARR, useERScenarioStore } from './erScenarioStore';

function cssAttrEscape(val: string): string {
  return val.replace(/\\/g, '\\\\').replace(/"/g, '\\"');
}

/**
 * 零 React 重渲染的页签级 CSS 聚光灯样式注入器：
 * - 激活场景用例或单表 1 跳邻域时，仅通过动态 <style> 控制节点、SVG 边与 Portal 胶囊标签透明度与层级；
 * - 50+ 表切换聚光灯时节点与连线 React 组件 0 次 re-render。
 */
export const ERSpotlightStyle = memo(function ERSpotlightStyle({
  tabId,
  scopeId,
}: {
  tabId: string;
  scopeId: string;
}) {
  const spotlightActive = useERScenarioStore((s) => s.tabs[tabId]?.spotlightActive ?? false);
  const spotlightIsolate = useERScenarioStore((s) => s.tabs[tabId]?.spotlightIsolate ?? false);
  const spotlightNodeIds = useERScenarioStore((s) => s.tabs[tabId]?.spotlightNodeIds ?? EMPTY_STR_ARR);
  const spotlightEdgeIds = useERScenarioStore((s) => s.tabs[tabId]?.spotlightEdgeIds ?? EMPTY_STR_ARR);

  const safeScope = cssAttrEscape(scopeId);

  // 基础静态 LOD 缩放降级与拖拽期 GPU 减负样式（严守 visibility:hidden 防 ResizeObserver 塌陷抖动）
  const basePerfCss = `
[data-er-scope="${safeScope}"][data-lod="low"] .er-lod-detail {
  visibility: hidden !important;
  pointer-events: none !important;
}
[data-er-scope="${safeScope}"][data-lod="low"] .er-edge-label {
  opacity: 0 !important;
  pointer-events: none !important;
}
[data-er-scope="${safeScope}"].er-dragging .er-table-card {
  box-shadow: none !important;
}
[data-er-scope="${safeScope}"].er-dragging .er-table-card,
[data-er-scope="${safeScope}"].er-dragging .react-flow__edge-path,
[data-er-scope="${safeScope}"].er-dragging .er-edge-label {
  transition: none !important;
}
@keyframes erColFlashPulse {
  0%, 100% { background-color: rgba(56, 189, 248, 0.16); box-shadow: inset 0 0 0 1px rgba(56, 189, 248, 0.65); }
  50% { background-color: rgba(56, 189, 248, 0.38); box-shadow: inset 0 0 0 1.5px rgba(125, 211, 252, 0.95); }
}
[data-er-scope="${safeScope}"] .er-col-flashing {
  animation: erColFlashPulse 0.7s ease-in-out 3;
}
`;

  if (!spotlightActive || spotlightNodeIds.length === 0) {
    return <style>{basePerfCss}</style>;
  }

  const nodeSelectors = spotlightNodeIds
    .map((id) => `[data-er-scope="${safeScope}"] .react-flow__node[data-id="${cssAttrEscape(id)}"]`)
    .join(',\n');

  const edgeSelectors = spotlightEdgeIds
    .map((id) => `[data-er-scope="${safeScope}"] .react-flow__edge[data-id="${cssAttrEscape(id)}"]`)
    .join(',\n');

  const edgePathSelectors = spotlightEdgeIds
    .map(
      (id) =>
        `[data-er-scope="${safeScope}"] .react-flow__edge[data-id="${cssAttrEscape(id)}"] .react-flow__edge-path`,
    )
    .join(',\n');

  const labelSelectors = spotlightEdgeIds
    .map((id) => `[data-er-scope="${safeScope}"] .er-edge-label[data-edge-id="${cssAttrEscape(id)}"]`)
    .join(',\n');

  const dimNodeOpacity = spotlightIsolate ? '0 !important' : '0.18';
  const dimGroupOpacity = spotlightIsolate ? '0 !important' : '0.28';
  const dimEdgeOpacity = spotlightIsolate ? '0 !important' : '0.09';
  const dimLabelOpacity = spotlightIsolate ? '0 !important' : '0.06';
  const dimPointerRule = spotlightIsolate ? 'pointer-events: none !important;' : '';

  const spotlightCss = `
[data-er-scope="${safeScope}"] .react-flow__node:not(.react-flow__node-groupZone) {
  opacity: ${dimNodeOpacity};
  filter: saturate(0.45);
  ${dimPointerRule}
  transition: opacity 150ms ease, filter 150ms ease;
}
[data-er-scope="${safeScope}"] .react-flow__node.react-flow__node-groupZone {
  opacity: ${dimGroupOpacity};
  ${dimPointerRule}
  transition: opacity 150ms ease;
}
[data-er-scope="${safeScope}"] .react-flow__edge {
  opacity: ${dimEdgeOpacity};
  ${dimPointerRule}
  transition: opacity 150ms ease;
}
[data-er-scope="${safeScope}"] .er-edge-label {
  opacity: ${dimLabelOpacity};
  pointer-events: none !important;
  transition: opacity 150ms ease;
}
${nodeSelectors} {
  opacity: 1 !important;
  filter: none !important;
  pointer-events: all !important;
  z-index: 40 !important;
}
${nodeSelectors} .er-table-card {
  box-shadow: 0 0 0 1.5px rgba(56, 189, 248, 0.72), 0 10px 26px -6px rgba(14, 165, 233, 0.35) !important;
}
${
  edgeSelectors
    ? `${edgeSelectors} {
  opacity: 1 !important;
  z-index: 45 !important;
}
${edgePathSelectors} {
  stroke-width: 2.4px !important;
}`
    : ''
}
${
  labelSelectors
    ? `${labelSelectors} {
  opacity: 1 !important;
  pointer-events: all !important;
}`
    : ''
}
`;

  return <style>{basePerfCss + spotlightCss}</style>;
});

/**
 * 画布顶部聚光灯激活状态提示胶囊（支持一键或 Esc 退出聚光灯）
 */
export const ERSpotlightBanner = memo(function ERSpotlightBanner({ tabId }: { tabId: string }) {
  const spotlightActive = useERScenarioStore((s) => s.tabs[tabId]?.spotlightActive ?? false);
  const spotlightTitle = useERScenarioStore((s) => s.tabs[tabId]?.spotlightTitle ?? '');
  const spotlightIsolate = useERScenarioStore((s) => s.tabs[tabId]?.spotlightIsolate ?? false);
  const nodeCount = useERScenarioStore((s) => s.tabs[tabId]?.spotlightNodeIds.length ?? 0);
  const toggleSpotlightIsolate = useERScenarioStore((s) => s.toggleSpotlightIsolate);
  const clearSpotlight = useERScenarioStore((s) => s.clearSpotlight);

  if (!spotlightActive) return null;

  return (
    <div className="absolute top-2.5 left-1/2 -translate-x-1/2 z-25 flex items-center gap-2 px-3 py-1 rounded-full bg-sky-500/18 border border-sky-400/55 text-sky-200 text-[11px] shadow-lg backdrop-blur-[3px] select-none">
      <Flashlight className="w-3.5 h-3.5 text-sky-400 shrink-0" />
      <span className="font-medium max-w-[340px] truncate">{spotlightTitle}</span>
      <span className="text-[10px] text-sky-300/80 shrink-0">({nodeCount} 对象)</span>
      <button
        type="button"
        onClick={() => toggleSpotlightIsolate(tabId)}
        className={`inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded-full text-[10px] cursor-pointer transition-colors ${
          spotlightIsolate
            ? 'bg-amber-500/35 border border-amber-300/70 text-amber-100 font-medium'
            : 'bg-sky-500/20 hover:bg-sky-500/35 text-sky-100'
        }`}
        title="开启后完全隐藏无关表与连线，作为零重绘轻量专题子视图浏览（保留节点原坐标零塌陷）"
      >
        {spotlightIsolate ? <Eye className="w-2.5 h-2.5" /> : <EyeOff className="w-2.5 h-2.5" />}
        {spotlightIsolate ? '显示全部' : '仅看相关'}
      </button>
      <button
        type="button"
        onClick={() => clearSpotlight(tabId)}
        className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded-full bg-sky-500/25 hover:bg-sky-500/40 text-[10px] text-white cursor-pointer transition-colors"
        title="退出聚光灯高亮模式（快捷键 Esc）"
      >
        <X className="w-2.5 h-2.5" />
        退出
      </button>
    </div>
  );
});

/**
 * 位于 <ReactFlow> 内部的轻量视口缩放监听器：
 * 缩放跨越 0.50 阈值时直接切换外层容器 DOM dataset.lod，全程 0 setState、0 React 树重渲染。
 */
export const ERViewportLODMonitor = memo(function ERViewportLODMonitor({
  wrapRef,
}: {
  wrapRef: React.RefObject<HTMLDivElement | null>;
}) {
  const lodRef = useRef<'high' | 'low'>('high');

  useOnViewportChange({
    onChange: (vp) => {
      const next: 'high' | 'low' = vp.zoom < 0.5 ? 'low' : 'high';
      if (next !== lodRef.current) {
        lodRef.current = next;
        if (wrapRef.current) {
          wrapRef.current.dataset.lod = next;
        }
      }
    },
  });

  return null;
});
