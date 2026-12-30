import {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
} from 'react';
import * as Dialog from '@radix-ui/react-dialog';
import { Layers, Maximize2, Minimize2, Move, X } from 'lucide-react';

const ModalPortalContext = createContext<HTMLElement | null>(null);

/** 获取当前所处 Modal 内部的无裁切浮层挂载节点（位于 overflow 滚动体外部、Radix Dialog 子树内部） */
export function useModalPortalContainer(): HTMLElement | null {
  return useContext(ModalPortalContext);
}

interface ModalProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description?: string;
  widthClass?: string;
  /** 是否允许拖拽标题栏移动（默认 true） */
  draggable?: boolean;
  /** 是否允许拖拽边缘/右下角缩放与最大化（默认 true） */
  resizable?: boolean;
  /** 是否在标题栏提供「模态 / 非模态浮窗」一键切换（允许点击与滚动背后页面） */
  allowNonModal?: boolean;
  /** 初始是否以非模态浮窗打开（需配合 allowNonModal） */
  defaultNonModal?: boolean;
  /** 是否允许点击弹窗外部遮罩区域关闭（默认 false：强模态防误点丢失表单） */
  closeOnOutsideClick?: boolean;
  /** 是否允许按键盘 Esc 键关闭弹窗（默认 true） */
  closeOnEscape?: boolean;
  children: ReactNode;
}

/**
 * 基于 Radix Dialog 的统一增强型生产力弹窗：
 * - 拖拽标题栏自由移动位置（自动防拖出可视边界）；
 * - 拖拽右边 / 下边 / 右下角实时调整宽高 + 双击标题栏或按钮一键最大化/还原；
 * - 可选「非模态浮窗」模式（去除遮罩，可同时滚动和查看背后差异网格/表格）；
 * - 内置无 overflow 裁切浮层挂载层（供 FloatingPopover / 下拉多选 / WHERE 构造器使用）。
 */
export function Modal({
  open,
  onOpenChange,
  title,
  description,
  widthClass = 'max-w-2xl',
  draggable = true,
  resizable = true,
  allowNonModal = false,
  defaultNonModal = false,
  closeOnOutsideClick = false,
  closeOnEscape = true,
  children,
}: ModalProps) {
  const contentRef = useRef<HTMLDivElement | null>(null);
  const [portalEl, setPortalEl] = useState<HTMLDivElement | null>(null);
  const [offset, setOffset] = useState({ x: 0, y: 0 });
  const [size, setSize] = useState<{ w?: number; h?: number }>({});
  const [maximized, setMaximized] = useState(false);
  const [nonModal, setNonModal] = useState(Boolean(allowNonModal && defaultNonModal));
  const [outsideBlockedPulse, setOutsideBlockedPulse] = useState(false);
  const pulseTimerRef = useRef<number | null>(null);

  const triggerBlockedPulse = () => {
    setOutsideBlockedPulse(true);
    if (pulseTimerRef.current !== null) window.clearTimeout(pulseTimerRef.current);
    pulseTimerRef.current = window.setTimeout(() => {
      setOutsideBlockedPulse(false);
      pulseTimerRef.current = null;
    }, 220);
  };

  useEffect(() => {
    return () => {
      if (pulseTimerRef.current !== null) window.clearTimeout(pulseTimerRef.current);
    };
  }, []);

  // 每次打开重置位置/最大化状态，避免切换分辨率或上次拖偏后找不到窗口
  useEffect(() => {
    if (open) {
      setOffset({ x: 0, y: 0 });
      setMaximized(false);
      setNonModal(Boolean(allowNonModal && defaultNonModal));
    }
  }, [open, allowNonModal, defaultNonModal]);

  const startDragMove = (e: ReactMouseEvent<HTMLDivElement>) => {
    if (!draggable || maximized || e.button !== 0) return;
    // 忽略点击标题栏内按钮或输入控件
    const targetEl = e.target as HTMLElement | null;
    if (targetEl?.closest('button, input, select, a, [data-no-drag="true"]')) return;
    e.preventDefault();
    const startX = e.clientX;
    const startY = e.clientY;
    const origX = offset.x;
    const origY = offset.y;
    const rect = contentRef.current?.getBoundingClientRect();
    const curW = rect?.width ?? 640;
    const curH = rect?.height ?? 420;

    const onMove = (ev: MouseEvent) => {
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const maxX = Math.max(40, (vw + curW) / 2 - 90);
      const minY = -(vh - curH) / 2 + 12;
      const maxY = Math.max(40, (vh + curH) / 2 - 56);
      const nextX = Math.max(-maxX, Math.min(maxX, origX + (ev.clientX - startX)));
      const nextY = Math.max(minY, Math.min(maxY, origY + (ev.clientY - startY)));
      setOffset({ x: nextX, y: nextY });
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  const startResize = (edge: 'e' | 's' | 'se') => (e: ReactMouseEvent<HTMLDivElement>) => {
    if (!resizable || maximized || e.button !== 0) return;
    e.preventDefault();
    e.stopPropagation();
    const rect = contentRef.current?.getBoundingClientRect();
    if (!rect) return;
    const startX = e.clientX;
    const startY = e.clientY;
    const origW = rect.width;
    const origH = rect.height;

    const onMove = (ev: MouseEvent) => {
      const maxW = Math.max(420, window.innerWidth - 24);
      const maxH = Math.max(280, window.innerHeight - 24);
      setSize((prev) => {
        const next = { ...prev };
        if (edge === 'e' || edge === 'se') {
          // 弹窗按中心锚点居中，向右拖时两边对称增长会感官过快，按 1.5x 线性体感调宽并保持平稳
          next.w = Math.round(Math.max(420, Math.min(maxW, origW + (ev.clientX - startX) * 1.4)));
        }
        if (edge === 's' || edge === 'se') {
          next.h = Math.round(Math.max(280, Math.min(maxH, origH + (ev.clientY - startY) * 1.4)));
        }
        return next;
      });
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  const contentStyle: React.CSSProperties = maximized
    ? {
        left: '50%',
        top: '50%',
        width: '96vw',
        height: '94vh',
        maxWidth: 'none',
        maxHeight: 'none',
      }
    : {
        left: `calc(50% + ${offset.x}px)`,
        top: `calc(50% + ${offset.y}px)`,
        ...(size.w ? { width: `${size.w}px`, maxWidth: '96vw' } : {}),
        ...(size.h ? { height: `${size.h}px`, maxHeight: '94vh' } : {}),
      };

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange} modal={!nonModal}>
      <Dialog.Portal>
        {!nonModal && <Dialog.Overlay className="fixed inset-0 z-50 bg-black/55 backdrop-blur-[1px]" />}
        <Dialog.Content
          ref={contentRef}
          style={contentStyle}
          onInteractOutside={(e) => {
            if (nonModal || !closeOnOutsideClick) {
              e.preventDefault();
              if (!nonModal) triggerBlockedPulse();
            }
          }}
          onPointerDownOutside={(e) => {
            if (nonModal || !closeOnOutsideClick) {
              e.preventDefault();
              if (!nonModal) triggerBlockedPulse();
            }
          }}
          onEscapeKeyDown={(e) => {
            if (!closeOnEscape) e.preventDefault();
          }}
          className={`fixed z-50 -translate-x-1/2 -translate-y-1/2 ${
            maximized || size.w ? '' : `w-[calc(100vw-2rem)] ${widthClass}`
          } ${
            maximized || size.h ? '' : 'max-h-[88vh]'
          } flex flex-col rounded-xl border transition-shadow ${
            outsideBlockedPulse
              ? 'border-[var(--accent-primary)] ring-2 ring-[var(--accent-primary)]/45 shadow-2xl'
              : nonModal
                ? 'border-[var(--accent-primary)]/70 shadow-[0_18px_50px_rgba(0,0,0,0.65)]'
                : 'border-[var(--border-strong)] shadow-2xl'
          } bg-[var(--bg-surface)] text-[var(--text-primary)] focus:outline-none`}
        >
          {/* 标题栏：支持拖拽移动、双击最大化、模态/非模态切换 */}
          <div
            onMouseDown={startDragMove}
            onDoubleClick={() => {
              if (resizable) setMaximized((v) => !v);
            }}
            className={`flex items-center justify-between gap-2 px-4 py-2.5 border-b border-[var(--border-subtle)] shrink-0 ${
              draggable && !maximized ? 'cursor-move select-none' : ''
            }`}
            title={draggable && !maximized ? '按住拖动可移动弹窗，双击标题栏可最大化/还原' : undefined}
          >
            <div className="min-w-0 flex items-start gap-2">
              {draggable && !maximized && (
                <Move className="w-3.5 h-3.5 mt-0.5 text-[var(--text-muted)] shrink-0 opacity-60" />
              )}
              <div className="min-w-0">
                <div className="flex items-center gap-2">
                  <Dialog.Title className="text-sm font-semibold truncate">{title}</Dialog.Title>
                  {nonModal && (
                    <span className="px-1.5 py-0.2 rounded bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] text-[10px] font-medium shrink-0">
                      非模态浮窗
                    </span>
                  )}
                </div>
                {description && (
                  <Dialog.Description className="text-xs text-[var(--text-secondary)] mt-0.5 line-clamp-2">
                    {description}
                  </Dialog.Description>
                )}
              </div>
            </div>

            <div className="flex items-center gap-1 shrink-0" data-no-drag="true">
              {allowNonModal && (
                <button
                  type="button"
                  onClick={() => setNonModal((v) => !v)}
                  className={`inline-flex items-center gap-1 px-2 py-1 rounded-md border text-[11px] cursor-pointer transition-colors ${
                    nonModal
                      ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
                      : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                  }`}
                  title={
                    nonModal
                      ? '当前为非模态浮窗（可自由滚动/点击背后页面）；点击切回模态锁定'
                      : '切换为非模态浮窗：去除遮罩，可边看背后表格数据边操作本窗口'
                  }
                >
                  <Layers className="w-3.5 h-3.5" />
                  <span className="hidden sm:inline">{nonModal ? '切回模态' : '非模态'}</span>
                </button>
              )}

              {resizable && (
                <button
                  type="button"
                  onClick={() => setMaximized((v) => !v)}
                  className="p-1 rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                  title={maximized ? '还原窗口大小' : '最大化弹窗'}
                  aria-label={maximized ? '还原窗口大小' : '最大化弹窗'}
                >
                  {maximized ? <Minimize2 className="w-3.5 h-3.5" /> : <Maximize2 className="w-3.5 h-3.5" />}
                </button>
              )}

              <Dialog.Close asChild>
                <button
                  type="button"
                  className="p-1 rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                  aria-label="关闭"
                >
                  <X className="w-4 h-4" />
                </button>
              </Dialog.Close>
            </div>
          </div>

          <ModalPortalContext.Provider value={portalEl}>
            <div className="p-4 overflow-y-auto flex-1 min-h-0">{children}</div>
          </ModalPortalContext.Provider>

          {/* 内部无 overflow 裁切的浮层挂载层（处于 Dialog.Content 子树内，完全避免 Radix FocusTrap / outside-click 拦截） */}
          <div ref={setPortalEl} className="fixed inset-0 pointer-events-none z-[80]" />

          {/* 边缘与右下角拖拽缩放热区 */}
          {resizable && !maximized && (
            <>
              <div
                onMouseDown={startResize('e')}
                className="absolute top-10 right-0 bottom-3 w-1.5 cursor-ew-resize hover:bg-[var(--accent-primary)]/40 transition-colors"
                title="拖动调整窗口宽度"
              />
              <div
                onMouseDown={startResize('s')}
                className="absolute left-3 right-3 bottom-0 h-1.5 cursor-ns-resize hover:bg-[var(--accent-primary)]/40 transition-colors"
                title="拖动调整窗口高度"
              />
              <div
                onMouseDown={startResize('se')}
                className="absolute right-0 bottom-0 w-4 h-4 cursor-nwse-resize flex items-end justify-end p-0.5 text-[var(--text-muted)] hover:text-[var(--accent-primary)] select-none"
                title="拖拽调整弹窗大小"
              >
                <svg viewBox="0 0 10 10" className="w-2.5 h-2.5 opacity-70" aria-hidden="true">
                  <path d="M9 1L1 9M9 5L5 9" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
                </svg>
              </div>
            </>
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
