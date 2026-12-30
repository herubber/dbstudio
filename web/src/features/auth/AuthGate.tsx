import { useEffect, useRef, useState } from 'react';
import { create } from 'zustand';
import { KeyRound, Loader2, Lock, ShieldCheck, User } from 'lucide-react';
import { apiClient, onApiUnauthorized } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import { extractApiError, type AuthStatus } from '@/shared/api/types';

interface AuthStoreState {
  checked: boolean;
  status: AuthStatus;
  refresh: () => Promise<AuthStatus>;
  markLocked: () => void;
  markAuthenticated: () => void;
}

const defaultStatus: AuthStatus = {
  enabled: false,
  authenticated: true,
  managed_by_env: false,
  require_username: false,
  mode: 'disabled',
  session_ttl_seconds: 604800,
};

export const useAuthStore = create<AuthStoreState>((set) => ({
  checked: false,
  status: defaultStatus,
  refresh: async () => {
    try {
      const { data, error } = await apiClient.GET('/api/v1/auth/status');
      if (error || !data) {
        set({ checked: true });
        return defaultStatus;
      }
      if (data.enabled && !data.authenticated) {
        streamWS.pause();
      } else {
        streamWS.resume();
      }
      set({ checked: true, status: data });
      return data;
    } catch {
      set({ checked: true });
      return defaultStatus;
    }
  },
  markLocked: () => {
    streamWS.pause();
    set((s) => ({
      checked: true,
      status: { ...s.status, enabled: true, authenticated: false, user: undefined },
    }));
  },
  markAuthenticated: () => {
    streamWS.resume();
    set((s) => ({
      checked: true,
      status: { ...s.status, authenticated: true },
    }));
  },
}));

interface AuthGateProps {
  children: React.ReactNode;
}

/**
 * 统一自适应访问门禁：
 * - 关闭验证时透明直通；
 * - 单密码模式自动隐藏用户名输入框，仅输密码解锁；
 * - 存在多账号成员时自动展示「用户名 + 密码」登录框，全程内置四维防暴力破解保护。
 */
export function AuthGate({ children }: AuthGateProps) {
  const checked = useAuthStore((s) => s.checked);
  const status = useAuthStore((s) => s.status);
  const refresh = useAuthStore((s) => s.refresh);
  const markLocked = useAuthStore((s) => s.markLocked);
  const markAuthenticated = useAuthStore((s) => s.markAuthenticated);

  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [errMsg, setErrMsg] = useState('');
  const userRef = useRef<HTMLInputElement | null>(null);
  const pwdRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    void refresh();
    return onApiUnauthorized(() => {
      markLocked();
    });
  }, [refresh, markLocked]);

  useEffect(() => {
    if (checked && status.enabled && !status.authenticated) {
      window.setTimeout(() => {
        if (status.require_username) {
          userRef.current?.focus();
        } else {
          pwdRef.current?.focus();
        }
      }, 60);
    }
  }, [checked, status.enabled, status.authenticated, status.require_username]);

  const handleLogin = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!password || submitting) return;
    if (status.require_username && !username.trim()) {
      setErrMsg('请输入登录用户名');
      return;
    }
    setSubmitting(true);
    setErrMsg('');
    try {
      const { error } = await apiClient.POST('/api/v1/auth/login', {
        body: {
          username: status.require_username ? username.trim() : undefined,
          password,
        },
      });
      if (error) {
        setErrMsg(extractApiError(error, '身份验证失败'));
        return;
      }
      setPassword('');
      markAuthenticated();
      await refresh();
    } finally {
      setSubmitting(false);
    }
  };

  if (!checked) {
    return (
      <div className="h-screen w-screen flex items-center justify-center bg-[var(--bg-canvas)] text-[var(--text-secondary)] text-xs gap-2">
        <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
        正在检查 DBStudio 访问安全状态...
      </div>
    );
  }

  if (status.enabled && !status.authenticated) {
    const pendingGrantHint =
      typeof window !== 'undefined' &&
      (window.location.search.includes('grant=') || window.location.search.includes('open=mcp-grant'));
    return (
      <div className="h-screen w-screen flex items-center justify-center bg-[var(--bg-canvas)] text-[var(--text-primary)] p-4">
        <form
          onSubmit={(e) => void handleLogin(e)}
          className="w-full max-w-sm rounded-xl border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl p-6 space-y-5"
        >
          {pendingGrantHint && (
            <div className="px-3 py-2 rounded-lg border border-sky-500/40 bg-sky-500/12 text-[11px] text-sky-200 leading-relaxed">
              检测到待审阅的 <strong>AI Agent 权限申请单</strong>，请先完成身份验证，登录后将自动打开权限确认卡片。
            </div>
          )}
          <div className="flex flex-col items-center text-center space-y-2">
            <div className="w-11 h-11 rounded-xl bg-[var(--accent-primary)]/15 border border-[var(--accent-primary)]/40 flex items-center justify-center text-[var(--accent-primary)]">
              <Lock className="w-5 h-5" />
            </div>
            <h1 className="text-base font-semibold tracking-tight">DBStudio 访问验证</h1>
            <p className="text-xs text-[var(--text-muted)]">
              {status.require_username
                ? '当前实例已启用多账号安全认证，请输入您的账号与密码进入工作台。'
                : '当前实例已启用单密码保护，无需用户名，请输入访问密码解锁工作台。'}
            </p>
          </div>

          <div className="space-y-3">
            {status.require_username && (
              <div className="space-y-1.5">
                <label className="block text-xs text-[var(--text-secondary)]">用户名</label>
                <div className="relative">
                  <User className="w-4 h-4 text-[var(--text-muted)] absolute left-3 top-1/2 -translate-y-1/2" />
                  <input
                    ref={userRef}
                    type="text"
                    autoComplete="username"
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    placeholder="如 admin 或您的成员账号..."
                    className="w-full pl-9 pr-3 py-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] text-sm focus:outline-none focus:border-[var(--accent-primary)]"
                  />
                </div>
              </div>
            )}

            <div className="space-y-1.5">
              <label className="block text-xs text-[var(--text-secondary)]">访问密码</label>
              <div className="relative">
                <KeyRound className="w-4 h-4 text-[var(--text-muted)] absolute left-3 top-1/2 -translate-y-1/2" />
                <input
                  ref={pwdRef}
                  type="password"
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  placeholder="请输入访问密码..."
                  className="w-full pl-9 pr-3 py-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] text-sm focus:outline-none focus:border-[var(--accent-primary)]"
                />
              </div>
            </div>

            {errMsg && (
              <div className="text-xs text-red-400 bg-red-500/10 border border-red-500/30 rounded-md px-2.5 py-1.5">
                {errMsg}
              </div>
            )}
          </div>

          <button
            type="submit"
            disabled={!password || (status.require_username && !username.trim()) || submitting}
            className="w-full inline-flex items-center justify-center gap-1.5 py-2 rounded-lg bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] disabled:opacity-50 text-white text-xs font-medium cursor-pointer"
          >
            {submitting ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
            {submitting ? '正在验证...' : '验证并进入工作台'}
          </button>

          <div className="text-[11px] text-center text-[var(--text-muted)]">
            已启用 IP + 账号双维度防暴力破解保护 · HttpOnly Cookie 安全会话
          </div>
        </form>
      </div>
    );
  }

  return <>{children}</>;
}
