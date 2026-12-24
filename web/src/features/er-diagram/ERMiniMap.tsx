import { memo, useEffect, useRef } from 'react';
import { MiniMap, useReactFlow, type Node } from '@xyflow/react';

export interface ERMiniMapProps {
  theme: 'dark' | 'light';
  minZoom?: number;
  maxZoom?: number;
  nodeColor: (node: Node) => string;
}

interface MiniMapDragState {
  pointerId: number;
  startClientX: number;
  startClientY: number;
  downWorldX: number;
  downWorldY: number;
  /** 按下瞬间锁定的 SVG 屏幕→世界坐标逆矩阵，避免拖到画布外扩边界时产生视口发散 */
  ctmInv: DOMMatrix;
  zoom: number;
  flowW: number;
  flowH: number;
  grabOffsetX: number;
  grabOffsetY: number;
  moved: boolean;
}

const DRAG_THRESHOLD_PX = 3;

function clientToWorld(clientX: number, clientY: number, ctmInv: DOMMatrix): { x: number; y: number } {
  const pt = new DOMPoint(clientX, clientY).matrixTransform(ctmInv);
  return { x: pt.x, y: pt.y };
}

/**
 * 可交互 ER 图小地图：
 * - 单击任意位置：保持当前缩放比例，将屏幕中心平滑定位到点击处
 * - 框内按住拖动：保持相对抓手偏移，平滑拖着视口框漫游（不突兀跳动）
 * - 框外按住拖动：实时以鼠标为中心跟手巡航全图
 * - 滚轮缩放：悬停小地图时直接缩放主画布
 * - 全部交互通过 DOM 事件与 Ref 驱动，拖动全程零 React 重渲染
 */
export const ERMiniMap = memo(function ERMiniMap({
  theme,
  minZoom = 0.15,
  maxZoom = 2,
  nodeColor,
}: ERMiniMapProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const { getViewport, setViewport, setCenter, zoomTo } = useReactFlow();

  const rfActionsRef = useRef({ getViewport, setViewport, setCenter, zoomTo });
  rfActionsRef.current = { getViewport, setViewport, setCenter, zoomTo };

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    const panel = host.querySelector<HTMLElement>('.react-flow__minimap');
    const svg = host.querySelector<SVGSVGElement>('svg.react-flow__minimap-svg');
    if (!svg) return;

    if (panel) {
      panel.title = '点击定位屏幕中心 · 拖动漫游 · 滚轮缩放';
    }
    svg.style.touchAction = 'none';
    svg.style.cursor = 'grab';

    let drag: MiniMapDragState | null = null;
    let rafId: number | null = null;
    let pendingTarget: { x: number; y: number } | null = null;

    const flushViewport = () => {
      rafId = null;
      if (!drag || !pendingTarget) return;
      const { flowW, flowH, zoom } = drag;
      const { x, y } = pendingTarget;
      pendingTarget = null;
      void rfActionsRef.current.setViewport(
        {
          x: flowW / 2 - x * zoom,
          y: flowH / 2 - y * zoom,
          zoom,
        },
        { duration: 0 },
      );
    };

    const scheduleViewportCenter = (centerX: number, centerY: number) => {
      pendingTarget = { x: centerX, y: centerY };
      if (rafId === null) {
        rafId = window.requestAnimationFrame(flushViewport);
      }
    };

    const stopDragging = (pointerId?: number) => {
      if (rafId !== null) {
        window.cancelAnimationFrame(rafId);
        rafId = null;
      }
      pendingTarget = null;
      if (pointerId !== undefined && svg.hasPointerCapture(pointerId)) {
        try {
          svg.releasePointerCapture(pointerId);
        } catch {
          // 忽略已释放的指针捕获异常
        }
      }
      svg.style.cursor = 'grab';
      drag = null;
    };

    const onPointerDown = (ev: PointerEvent) => {
      // 仅响应主键（左键或触控主指）
      if (ev.button !== 0) return;
      const ctm = svg.getScreenCTM();
      if (!ctm) return;

      ev.preventDefault();
      ev.stopPropagation();

      const ctmInv = ctm.inverse();
      const downWorld = clientToWorld(ev.clientX, ev.clientY, ctmInv);
      const vp = rfActionsRef.current.getViewport();
      const flowEl = svg.closest('.react-flow') as HTMLElement | null;
      const flowW = flowEl?.clientWidth || 1;
      const flowH = flowEl?.clientHeight || 1;

      // 当前视口在画布世界坐标系中的矩形与中心
      const viewX = -vp.x / vp.zoom;
      const viewY = -vp.y / vp.zoom;
      const viewW = flowW / vp.zoom;
      const viewH = flowH / vp.zoom;
      const centerX = viewX + viewW / 2;
      const centerY = viewY + viewH / 2;

      const insideViewport =
        downWorld.x >= viewX &&
        downWorld.x <= viewX + viewW &&
        downWorld.y >= viewY &&
        downWorld.y <= viewY + viewH;

      drag = {
        pointerId: ev.pointerId,
        startClientX: ev.clientX,
        startClientY: ev.clientY,
        downWorldX: downWorld.x,
        downWorldY: downWorld.y,
        ctmInv,
        zoom: vp.zoom,
        flowW,
        flowH,
        grabOffsetX: insideViewport ? centerX - downWorld.x : 0,
        grabOffsetY: insideViewport ? centerY - downWorld.y : 0,
        moved: false,
      };

      try {
        svg.setPointerCapture(ev.pointerId);
      } catch {
        // 某些合成事件环境不支持 capture，保持兼容
      }
      svg.style.cursor = 'grabbing';
    };

    const onPointerMove = (ev: PointerEvent) => {
      if (!drag || ev.pointerId !== drag.pointerId) return;
      ev.preventDefault();
      ev.stopPropagation();

      const dist = Math.hypot(ev.clientX - drag.startClientX, ev.clientY - drag.startClientY);
      if (!drag.moved) {
        if (dist < DRAG_THRESHOLD_PX) return;
        drag.moved = true;
      }

      const curWorld = clientToWorld(ev.clientX, ev.clientY, drag.ctmInv);
      scheduleViewportCenter(curWorld.x + drag.grabOffsetX, curWorld.y + drag.grabOffsetY);
    };

    const onPointerUp = (ev: PointerEvent) => {
      if (!drag || ev.pointerId !== drag.pointerId) return;
      ev.preventDefault();
      ev.stopPropagation();

      const finished = drag;
      // 若拖动结束前仍有待提交的最后一帧位移，先立即落位避免丢帧
      if (finished.moved && pendingTarget) {
        if (rafId !== null) {
          window.cancelAnimationFrame(rafId);
          rafId = null;
        }
        flushViewport();
      }
      stopDragging(ev.pointerId);

      // 纯点击（未超过拖动阈值）：保持当前缩放，将屏幕中心平滑定位到点击位置
      if (!finished.moved) {
        void rfActionsRef.current.setCenter(finished.downWorldX, finished.downWorldY, {
          zoom: finished.zoom,
          duration: 180,
        });
      }
    };

    const onPointerCancel = (ev: PointerEvent) => {
      if (!drag || ev.pointerId !== drag.pointerId) return;
      stopDragging(ev.pointerId);
    };

    const onLostPointerCapture = (ev: PointerEvent) => {
      if (!drag || ev.pointerId !== drag.pointerId) return;
      stopDragging();
    };

    const onClick = (ev: MouseEvent) => {
      // 阻止事件冒泡触发画布底层的 onPaneClick，避免清空当前已选中的连线/标注
      ev.stopPropagation();
    };

    const onWheel = (ev: WheelEvent) => {
      ev.preventDefault();
      ev.stopPropagation();

      const vp = rfActionsRef.current.getViewport();
      const deltaFactor = ev.deltaMode === 1 ? 0.05 : ev.deltaMode ? 1 : 0.002;
      const step = -ev.deltaY * deltaFactor * (ev.ctrlKey ? 2 : 1);
      const nextZoom = Math.min(maxZoom, Math.max(minZoom, vp.zoom * Math.pow(2, step)));
      if (Math.abs(nextZoom - vp.zoom) < 1e-4) return;
      void rfActionsRef.current.zoomTo(nextZoom, { duration: 0 });
    };

    svg.addEventListener('pointerdown', onPointerDown);
    svg.addEventListener('pointermove', onPointerMove);
    svg.addEventListener('pointerup', onPointerUp);
    svg.addEventListener('pointercancel', onPointerCancel);
    svg.addEventListener('lostpointercapture', onLostPointerCapture);
    svg.addEventListener('click', onClick);
    svg.addEventListener('wheel', onWheel, { passive: false });

    return () => {
      stopDragging();
      svg.removeEventListener('pointerdown', onPointerDown);
      svg.removeEventListener('pointermove', onPointerMove);
      svg.removeEventListener('pointerup', onPointerUp);
      svg.removeEventListener('pointercancel', onPointerCancel);
      svg.removeEventListener('lostpointercapture', onLostPointerCapture);
      svg.removeEventListener('click', onClick);
      svg.removeEventListener('wheel', onWheel);
    };
  }, [minZoom, maxZoom]);

  return (
    <div ref={hostRef} className="contents">
      <MiniMap
        pannable={false}
        zoomable={false}
        nodeColor={nodeColor}
        bgColor={theme === 'dark' ? 'rgba(15, 23, 42, 0.92)' : 'rgba(255, 255, 255, 0.94)'}
        maskColor={theme === 'dark' ? 'rgba(2, 6, 23, 0.68)' : 'rgba(226, 232, 240, 0.62)'}
        maskStrokeColor={theme === 'dark' ? 'rgba(96, 165, 250, 0.92)' : 'rgba(37, 99, 235, 0.85)'}
        maskStrokeWidth={1.6}
        className="!rounded-md !border !border-[var(--border-strong)] !shadow-lg overflow-hidden"
        ariaLabel="ER 图导航小地图"
      />
    </div>
  );
});
