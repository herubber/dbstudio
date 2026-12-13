import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from 'react';
import { createPortal } from 'react-dom';
import { useModalPortalContainer } from './Modal';

interface FloatingPopoverProps {
  open: boolean;
  anchorRef: RefObject<HTMLElement | null>;
  onClose: () => void;
  /** 建议浮层宽度（px）；不传时跟随 anchor 宽度并保底 minWidth */
  width?: number;
  minWidth?: number;
  /** 预估高度（px），用于判定下方空间不足时自动向上翻转展开 */
  estimatedHeight?: number;
  align?: 'left' | 'right';
  className?: string;
  children: ReactNode;
}

/**
 * 通用防 overflow 裁切定位浮层：
 * - 自动优先 Portal 至所在 Modal 的无裁切挂载层（或 document.body），彻底逃离内部表格/滚动容器裁切；
 * - 精准抵消祖先 transform 坐标系偏移，支持下方空间不足时自动向上翻转、左右越界自动内收；
 * - 监听外部点击、Escape 键与滚动/缩放实时重算位置。
 */
export function FloatingPopover({
  open,
  anchorRef,
  onClose,
  width,
  minWidth = 220,
  estimatedHeight = 260,
  align = 'left',
  className = '',
  children,
}: FloatingPopoverProps) {
  const modalPortal = useModalPortalContainer();
  const popoverRef = useRef<HTMLDivElement | null>(null);
  const [coords, setCoords] = useState<{
    left: number;
    top: number;
    width: number;
    openUp: boolean;
    ready: boolean;
  }>({ left: 0, top: 0, width: width ?? minWidth, openUp: false, ready: false });

  const recalc = useCallback(() => {
    const anchor = anchorRef.current;
    if (!anchor) return;
    const aRect = anchor.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const popW = Math.min(vw - 16, Math.max(width ?? Math.max(aRect.width, minWidth), minWidth));

    // 若挂载在含 transform 的 Modal 内部 portalEl，需要减去 portalEl 的包含块原点，保证像素级精确对齐
    const containerRect = modalPortal ? modalPortal.getBoundingClientRect() : { left: 0, top: 0 };

    const spaceBelow = vh - aRect.bottom - 10;
    const spaceAbove = aRect.top - 10;
    const actualH = popoverRef.current?.offsetHeight || estimatedHeight;
    const openUp = spaceBelow < Math.min(actualH, estimatedHeight) && spaceAbove > spaceBelow;

    let vpLeft = align === 'right' ? aRect.right - popW : aRect.left;
    vpLeft = Math.max(8, Math.min(vw - popW - 8, vpLeft));

    let vpTop = openUp ? aRect.top - actualH - 4 : aRect.bottom + 4;
    vpTop = Math.max(8, Math.min(vh - Math.min(actualH, vh - 16) - 8, vpTop));

    setCoords({
      left: Math.round(vpLeft - containerRect.left),
      top: Math.round(vpTop - containerRect.top),
      width: Math.round(popW),
      openUp,
      ready: true,
    });
  }, [anchorRef, modalPortal, width, minWidth, estimatedHeight, align]);

  useLayoutEffect(() => {
    if (!open) return;
    recalc();
    const raf = requestAnimationFrame(recalc);
    return () => cancelAnimationFrame(raf);
  }, [open, recalc]);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      const target = e.target as Node | null;
      if (
        target &&
        !anchorRef.current?.contains(target) &&
        !popoverRef.current?.contains(target)
      ) {
        onClose();
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        onClose();
      }
    };
    const onScrollOrResize = () => recalc();

    window.addEventListener('mousedown', onDown, true);
    window.addEventListener('keydown', onKey);
    window.addEventListener('resize', onScrollOrResize);
    window.addEventListener('scroll', onScrollOrResize, true);
    return () => {
      window.removeEventListener('mousedown', onDown, true);
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('resize', onScrollOrResize);
      window.removeEventListener('scroll', onScrollOrResize, true);
    };
  }, [open, anchorRef, onClose, recalc]);

  if (!open) return null;
  const host = modalPortal ?? document.body;

  return createPortal(
    <div
      ref={popoverRef}
      style={{
        position: 'fixed',
        left: `${coords.left}px`,
        top: `${coords.top}px`,
        width: `${coords.width}px`,
        visibility: coords.ready ? 'visible' : 'hidden',
      }}
      className={`pointer-events-auto z-[90] ${className}`}
    >
      {children}
    </div>,
    host,
  );
}
