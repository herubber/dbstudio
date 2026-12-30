import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ChevronRight } from 'lucide-react';

export interface TreeMenuItem {
  label: string;
  danger?: boolean;
  divider?: boolean;
  onClick?: () => void;
  children?: TreeMenuItem[];
}

export interface TreeMenuState {
  x: number;
  y: number;
  nodeKey?: string;
  items: TreeMenuItem[];
}

interface TreeActionMenuProps {
  menu: TreeMenuState | null;
  onClose: () => void;
}

/**
 * 对象树统一悬浮上下文菜单（同时承接鼠标右键与行尾「···」左键点击）：
 * - 通过 Portal 渲染至 document.body（z-[9999]），彻底杜绝被侧栏/画布裁切遮挡；
 * - 自动测量实际宽高并贴合视口边缘（上下左右防溢出，超高自动滚动）；
 * - 支持轻量二级子菜单（用于收拢「导出数据字典 ▸」「生成 SQL 模板 ▸」等成组操作）。
 */
export function TreeActionMenu({ menu, onClose }: TreeActionMenuProps) {
  const menuRef = useRef<HTMLDivElement | null>(null);
  const subMenuRef = useRef<HTMLDivElement | null>(null);
  const [pos, setPos] = useState<{ left: number; top: number } | null>(null);
  const [openSub, setOpenSub] = useState<{
    idx: number;
    anchorRect: DOMRect;
    items: TreeMenuItem[];
  } | null>(null);
  const [subPos, setSubPos] = useState<{ left: number; top: number } | null>(null);

  useEffect(() => {
    setOpenSub(null);
    setSubPos(null);
    if (menu) {
      setPos({ left: menu.x, top: menu.y });
    } else {
      setPos(null);
    }
  }, [menu]);

  useLayoutEffect(() => {
    if (!menu || !menuRef.current) return;
    const rect = menuRef.current.getBoundingClientRect();
    const pad = 8;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    let left = menu.x;
    let top = menu.y;
    if (left + rect.width + pad > vw) {
      left = Math.max(pad, vw - rect.width - pad);
    }
    if (top + rect.height + pad > vh) {
      top = Math.max(pad, vh - rect.height - pad);
    }
    setPos({ left, top });
  }, [menu]);

  useLayoutEffect(() => {
    if (!openSub || !subMenuRef.current) return;
    const subRect = subMenuRef.current.getBoundingClientRect();
    const pad = 8;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    let left = openSub.anchorRect.right - 2;
    if (left + subRect.width + pad > vw) {
      left = Math.max(pad, openSub.anchorRect.left - subRect.width + 2);
    }
    let top = openSub.anchorRect.top - 4;
    if (top + subRect.height + pad > vh) {
      top = Math.max(pad, vh - subRect.height - pad);
    }
    setSubPos({ left, top });
  }, [openSub]);

  useEffect(() => {
    if (!menu) return;
    const handleMouseDown = (e: MouseEvent) => {
      const target = e.target as HTMLElement | null;
      if (menuRef.current?.contains(target) || subMenuRef.current?.contains(target)) {
        return;
      }
      if (menu.nodeKey && target?.closest?.(`[data-tree-menu-trigger="${CSS.escape(menu.nodeKey)}"]`)) {
        return;
      }
      onClose();
    };
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        onClose();
      }
    };
    const handleScroll = (e: Event) => {
      const target = e.target as Node | null;
      if (menuRef.current?.contains(target) || subMenuRef.current?.contains(target)) {
        return;
      }
      onClose();
    };
    window.addEventListener('mousedown', handleMouseDown, true);
    window.addEventListener('keydown', handleKeyDown);
    window.addEventListener('scroll', handleScroll, true);
    return () => {
      window.removeEventListener('mousedown', handleMouseDown, true);
      window.removeEventListener('keydown', handleKeyDown);
      window.removeEventListener('scroll', handleScroll, true);
    };
  }, [menu, onClose]);

  if (!menu) return null;

  return createPortal(
    <>
      <div
        ref={menuRef}
        role="menu"
        style={{
          left: pos?.left ?? menu.x,
          top: pos?.top ?? menu.y,
        }}
        className="fixed z-[9999] w-56 max-h-[82vh] overflow-y-auto rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl py-1 text-xs select-none"
        onClick={(e) => e.stopPropagation()}
        onContextMenu={(e) => e.preventDefault()}
      >
        {menu.items.map((item, idx) => {
          const hasChildren = Boolean(item.children && item.children.length > 0);
          const isSubOpen = openSub?.idx === idx;
          return (
            <div key={`${item.label}-${idx}`}>
              {item.divider && idx > 0 && <div className="my-1 border-t border-[var(--border-subtle)]" />}
              <button
                type="button"
                role="menuitem"
                onMouseEnter={(e) => {
                  if (hasChildren && item.children) {
                    const anchorRect = e.currentTarget.getBoundingClientRect();
                    setOpenSub({ idx, anchorRect, items: item.children });
                  } else if (openSub) {
                    setOpenSub(null);
                  }
                }}
                onClick={(e) => {
                  e.stopPropagation();
                  if (hasChildren && item.children) {
                    const anchorRect = e.currentTarget.getBoundingClientRect();
                    setOpenSub({ idx, anchorRect, items: item.children });
                    return;
                  }
                  onClose();
                  item.onClick?.();
                }}
                className={`w-full flex items-center justify-between gap-2 text-left px-3 py-1.5 cursor-pointer ${
                  isSubOpen ? 'bg-[var(--bg-hover)]' : 'hover:bg-[var(--bg-hover)]'
                } ${item.danger ? 'text-[var(--accent-danger)]' : 'text-[var(--text-primary)]'}`}
              >
                <span className="truncate">{item.label}</span>
                {hasChildren && <ChevronRight className="w-3.5 h-3.5 text-[var(--text-muted)] shrink-0" />}
              </button>
            </div>
          );
        })}
      </div>

      {openSub && (
        <div
          ref={subMenuRef}
          role="menu"
          style={{
            left: subPos?.left ?? openSub.anchorRect.right,
            top: subPos?.top ?? openSub.anchorRect.top,
          }}
          className="fixed z-[10000] w-52 max-h-[76vh] overflow-y-auto rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl py-1 text-xs select-none"
          onClick={(e) => e.stopPropagation()}
          onContextMenu={(e) => e.preventDefault()}
        >
          {openSub.items.map((sub, sIdx) => (
            <div key={`${sub.label}-${sIdx}`}>
              {sub.divider && sIdx > 0 && <div className="my-1 border-t border-[var(--border-subtle)]" />}
              <button
                type="button"
                role="menuitem"
                onClick={(e) => {
                  e.stopPropagation();
                  onClose();
                  sub.onClick?.();
                }}
                className={`w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer ${
                  sub.danger ? 'text-[var(--accent-danger)]' : 'text-[var(--text-primary)]'
                }`}
              >
                {sub.label}
              </button>
            </div>
          ))}
        </div>
      )}
    </>,
    document.body,
  );
}
