import { create } from 'zustand';
import { AlertTriangle, CheckCircle2, Info, X, XCircle } from 'lucide-react';
import { Modal } from './Modal';

export type ToastLevel = 'info' | 'success' | 'warning' | 'error';

interface ToastItem {
  id: string;
  level: ToastLevel;
  title: string;
  detail?: string;
}

interface ConfirmOptions {
  title: string;
  message: string;
  confirmText?: string;
  cancelText?: string;
  danger?: boolean;
}

interface FeedbackState {
  toasts: ToastItem[];
  confirmReq: (ConfirmOptions & { resolve: (ok: boolean) => void }) | null;
  pushToast: (level: ToastLevel, title: string, detail?: string) => void;
  dismissToast: (id: string) => void;
  confirm: (opts: ConfirmOptions) => Promise<boolean>;
  resolveConfirm: (ok: boolean) => void;
}

export const useFeedbackStore = create<FeedbackState>((set, get) => ({
  toasts: [],
  confirmReq: null,
  pushToast: (level, title, detail) => {
    const id = `t-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`;
    set((s) => ({ toasts: [...s.toasts.slice(-4), { id, level, title, detail }] }));
    window.setTimeout(() => {
      get().dismissToast(id);
    }, level === 'error' ? 5500 : 3200);
  },
  dismissToast: (id) => set((s) => ({ toasts: s.toasts.filter((t) => t.id !== id) })),
  confirm: (opts) =>
    new Promise<boolean>((resolve) => {
      set({ confirmReq: { ...opts, resolve } });
    }),
  resolveConfirm: (ok) => {
    const cur = get().confirmReq;
    set({ confirmReq: null });
    cur?.resolve(ok);
  },
}));

export const toast = {
  info: (title: string, detail?: string) => useFeedbackStore.getState().pushToast('info', title, detail),
  success: (title: string, detail?: string) => useFeedbackStore.getState().pushToast('success', title, detail),
  warning: (title: string, detail?: string) => useFeedbackStore.getState().pushToast('warning', title, detail),
  error: (title: string, detail?: string) => useFeedbackStore.getState().pushToast('error', title, detail),
};

export const confirmAction = (opts: ConfirmOptions) => useFeedbackStore.getState().confirm(opts);

/** 挂载在 App 根部的全局非阻塞 Toast 与确认弹窗宿主 */
export function FeedbackHost() {
  const toasts = useFeedbackStore((s) => s.toasts);
  const dismissToast = useFeedbackStore((s) => s.dismissToast);
  const confirmReq = useFeedbackStore((s) => s.confirmReq);
  const resolveConfirm = useFeedbackStore((s) => s.resolveConfirm);

  return (
    <>
      <div className="fixed right-4 bottom-8 z-[120] flex flex-col gap-2 w-80 pointer-events-none">
        {toasts.map((item) => (
          <div
            key={item.id}
            className="pointer-events-auto flex items-start gap-2.5 px-3 py-2.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-lg text-xs"
          >
            {item.level === 'success' && <CheckCircle2 className="w-4 h-4 shrink-0 text-[var(--accent-success)] mt-0.5" />}
            {item.level === 'error' && <XCircle className="w-4 h-4 shrink-0 text-[var(--accent-danger)] mt-0.5" />}
            {item.level === 'warning' && <AlertTriangle className="w-4 h-4 shrink-0 text-[var(--accent-warning)] mt-0.5" />}
            {item.level === 'info' && <Info className="w-4 h-4 shrink-0 text-[var(--accent-primary)] mt-0.5" />}
            <div className="flex-1 min-w-0">
              <div className="font-medium text-[var(--text-primary)] break-words">{item.title}</div>
              {item.detail && (
                <div className="mt-0.5 text-[var(--text-secondary)] break-words line-clamp-3">{item.detail}</div>
              )}
            </div>
            <button
              type="button"
              onClick={() => dismissToast(item.id)}
              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        ))}
      </div>

      <Modal
        open={confirmReq !== null}
        onOpenChange={(open) => {
          if (!open) resolveConfirm(false);
        }}
        title={confirmReq?.title ?? '请确认'}
        widthClass="max-w-md"
      >
        <p className="text-sm text-[var(--text-secondary)] whitespace-pre-wrap leading-relaxed">
          {confirmReq?.message}
        </p>
        <div className="mt-5 flex justify-end gap-2">
          <button
            type="button"
            onClick={() => resolveConfirm(false)}
            className="px-3 py-1.5 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
          >
            {confirmReq?.cancelText ?? '取消'}
          </button>
          <button
            type="button"
            onClick={() => resolveConfirm(true)}
            className={`px-3 py-1.5 rounded-md text-xs font-medium text-white cursor-pointer ${
              confirmReq?.danger
                ? 'bg-[var(--accent-danger)] hover:opacity-90'
                : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
            }`}
          >
            {confirmReq?.confirmText ?? '确认'}
          </button>
        </div>
      </Modal>
    </>
  );
}
