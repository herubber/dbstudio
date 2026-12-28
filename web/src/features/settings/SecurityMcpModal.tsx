import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  Copy,
  HardDrive,
  History,
  KeyRound,
  Lock,
  LogOut,
  PlugZap,
  RefreshCw,
  Shield,
  ShieldAlert,
  ShieldCheck,
  ShieldOff,
  Terminal,
  Trash2,
  Unlock,
  UserPlus,
  Users,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type AuthUserRecord } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useAuthStore } from '@/features/auth/AuthGate';

type SettingsTab = 'security' | 'users' | 'audits' | 'mcp';

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let v = bytes;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i += 1;
  }
  return `${v.toFixed(i >= 2 ? 1 : 0)} ${units[i]}`;
}

/** 统一安全设置、多账号管理、防爆破审计、磁盘空间与 MCP Server 接入向导 */
export function SecurityMcpModal() {
  const open = useWorkbenchStore((s) => s.securityModalOpen);
  const setOpen = useWorkbenchStore((s) => s.setSecurityModalOpen);
  const queryClient = useQueryClient();

  const authStatus = useAuthStore((s) => s.status);
  const refreshAuth = useAuthStore((s) => s.refresh);
  const markLocked = useAuthStore((s) => s.markLocked);

  const isAdmin = !authStatus.enabled || authStatus.user?.role === 'admin';
  const [tab, setTab] = useState<SettingsTab>('security');

  // 密码表单
  const [curPwd, setCurPwd] = useState('');
  const [newPwd, setNewPwd] = useState('');
  const [confirmPwd, setConfirmPwd] = useState('');
  const [savingPwd, setSavingPwd] = useState(false);

  // 新建成员表单
  const [newUsername, setNewUsername] = useState('');
  const [newDisplay, setNewDisplay] = useState('');
  const [newUserPwd, setNewUserPwd] = useState('');
  const [newUserRole, setNewUserRole] = useState<'member' | 'admin'>('member');
  const [creatingUser, setCreatingUser] = useState(false);

  // 重置某用户密码临时态
  const [resetUserId, setResetUserId] = useState<string | null>(null);
  const [resetPwdVal, setResetPwdVal] = useState('');

  // API Bearer Token
  const [issuedToken, setIssuedToken] = useState('');
  const [issuingToken, setIssuingToken] = useState(false);
  const [mcpAllowWrite, setMcpAllowWrite] = useState(false);
  const [mcpAllowERWrite, setMcpAllowERWrite] = useState(true);

  const storageQuery = useQuery({
    queryKey: ['system-storage'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/system/storage');
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: open,
  });

  const usersQuery = useQuery({
    queryKey: ['auth-users'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/auth/users');
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: open && isAdmin && tab === 'users',
  });

  const auditsQuery = useQuery({
    queryKey: ['auth-audits'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/auth/audits', {
        params: { query: { limit: 80 } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: open && isAdmin && tab === 'audits',
  });

  const mcpInfoQuery = useQuery({
    queryKey: ['mcp-info'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/mcp/info');
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: open && isAdmin && tab === 'mcp',
  });

  const mcpInfo = mcpInfoQuery.data;
  const storageData = storageQuery.data;

  const stdioConfigJSON = useMemo(() => {
    const exe = mcpInfo?.executable_path || 'dbstudio';
    const args = ['mcp'];
    if (mcpInfo?.data_dir) {
      args.push('--data-dir', mcpInfo.data_dir);
    }
    if (mcpAllowWrite) {
      args.push('--allow-write');
    } else if (!mcpAllowERWrite) {
      args.push('--allow-er-write=false');
    }
    return JSON.stringify(
      {
        mcpServers: {
          dbstudio: {
            command: exe,
            args,
          },
        },
      },
      null,
      2,
    );
  }, [mcpInfo, mcpAllowWrite, mcpAllowERWrite]);

  const httpConfigJSON = useMemo(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8520';
    const endpoint = mcpInfo?.http_endpoint || '/mcp';
    const headers: Record<string, string> = {};
    if (authStatus.enabled || issuedToken) {
      headers.Authorization = `Bearer ${issuedToken || '<请先签发 Bearer Token>'}`;
    }
    return JSON.stringify(
      {
        mcpServers: {
          'dbstudio-remote': {
            url: `${origin}${endpoint}`,
            ...(Object.keys(headers).length > 0 ? { headers } : {}),
          },
        },
      },
      null,
      2,
    );
  }, [mcpInfo, authStatus.enabled, issuedToken]);

  const canModifySelfPassword =
    !authStatus.enabled ||
    authStatus.user?.user_id !== 'builtin-admin' ||
    !authStatus.managed_by_env;

  const handleSavePassword = async () => {
    if (newPwd.trim().length < 4) {
      toast.warning('密码长度至少为 4 位');
      return;
    }
    if (newPwd !== confirmPwd) {
      toast.warning('两次输入的新密码不一致');
      return;
    }
    if (authStatus.enabled && !curPwd) {
      toast.warning('修改密码需先输入当前密码');
      return;
    }
    setSavingPwd(true);
    try {
      const { error } = await apiClient.POST('/api/v1/auth/password', {
        body: {
          current_password: curPwd || undefined,
          new_password: newPwd,
        },
      });
      if (error) {
        toast.error('保存密码失败', extractApiError(error));
        return;
      }
      setCurPwd('');
      setNewPwd('');
      setConfirmPwd('');
      await refreshAuth();
      toast.success(authStatus.enabled ? '密码已更新，该账号其他设备需重新登录' : '已开启单密码访问保护');
    } finally {
      setSavingPwd(false);
    }
  };

  const handleDisablePassword = async () => {
    if (!curPwd) {
      toast.warning('请先输入当前访问密码');
      return;
    }
    setSavingPwd(true);
    try {
      const { error } = await apiClient.POST('/api/v1/auth/disable', {
        body: { current_password: curPwd },
      });
      if (error) {
        toast.error('关闭密码保护失败', extractApiError(error));
        return;
      }
      setCurPwd('');
      await refreshAuth();
      toast.info('已关闭单密码访问保护');
    } finally {
      setSavingPwd(false);
    }
  };

  const handleCreateUser = async () => {
    if (newUsername.trim().length < 2 || newUserPwd.trim().length < 4) {
      toast.warning('用户名至少 2 位，初始密码至少 4 位');
      return;
    }
    setCreatingUser(true);
    try {
      const { error } = await apiClient.POST('/api/v1/auth/users', {
        body: {
          username: newUsername.trim(),
          display_name: newDisplay.trim() || newUsername.trim(),
          password: newUserPwd,
          role: newUserRole,
        },
      });
      if (error) {
        toast.error('创建用户失败', extractApiError(error));
        return;
      }
      setNewUsername('');
      setNewDisplay('');
      setNewUserPwd('');
      setNewUserRole('member');
      await queryClient.invalidateQueries({ queryKey: ['auth-users'] });
      await refreshAuth();
      toast.success('成员账号已创建，登录页已自动切换为账号 + 密码模式');
    } finally {
      setCreatingUser(false);
    }
  };

  const handleToggleDisableUser = async (u: AuthUserRecord) => {
    const { error } = await apiClient.PUT('/api/v1/auth/users/{user_id}', {
      params: { path: { user_id: u.id } },
      body: { disabled: !u.disabled },
    });
    if (error) {
      toast.error('更新状态失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['auth-users'] });
    await refreshAuth();
    toast.info(u.disabled ? `已启用账号 ${u.username}` : `已禁用账号 ${u.username}（旧会话已立即踢出）`);
  };

  const handleResetUserPassword = async (u: AuthUserRecord) => {
    if (resetPwdVal.trim().length < 4) {
      toast.warning('新密码至少 4 位');
      return;
    }
    const { error } = await apiClient.PUT('/api/v1/auth/users/{user_id}', {
      params: { path: { user_id: u.id } },
      body: { new_password: resetPwdVal },
    });
    if (error) {
      toast.error('重置密码失败', extractApiError(error));
      return;
    }
    setResetUserId(null);
    setResetPwdVal('');
    toast.success(`已重置 ${u.username} 的密码，其旧登录态已立即失效`);
  };

  const handleDeleteUser = async (u: AuthUserRecord) => {
    const ok = await confirmAction({
      title: '删除成员账号',
      message: `确认永久删除用户「${u.username}」？其已登录会话将立即失效。`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/auth/users/{user_id}', {
      params: { path: { user_id: u.id } },
    });
    if (error) {
      toast.error('删除失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['auth-users'] });
    await refreshAuth();
    toast.info(`已删除用户 ${u.username}`);
  };

  const handleUnlock = async (key = '') => {
    const { error } = await apiClient.POST('/api/v1/auth/unlock', { body: { key } });
    if (error) {
      toast.error('解除锁定失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['auth-audits'] });
    toast.success(key ? `已解除 ${key} 的防爆破锁定` : '已解除全部防爆破锁定');
  };

  const handleLogoutNow = async () => {
    await apiClient.POST('/api/v1/auth/logout');
    setOpen(false);
    markLocked();
  };

  const handleIssueToken = async () => {
    setIssuingToken(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/auth/api-token', {
        body: { ttl_days: 30 },
      });
      if (error || !data) {
        toast.error('签发令牌失败', extractApiError(error));
        return;
      }
      setIssuedToken(data.token);
      toast.success('已生成 30 天有效的 Bearer Token');
    } finally {
      setIssuingToken(false);
    }
  };

  return (
    <Modal
      open={open}
      onOpenChange={setOpen}
      title="访问安全、多账号与系统资源"
      description="统一管理单密码 / 多账号认证、四维防爆破审计、服务端磁盘剩余空间与内置 MCP Server 接入"
      widthClass="max-w-3xl"
    >
      <div className="space-y-4 text-xs">
        {/* 页签切换栏 */}
        <div className="inline-flex rounded-lg border border-[var(--border-subtle)] overflow-hidden">
          <button
            type="button"
            onClick={() => setTab('security')}
            className={`inline-flex items-center gap-1.5 px-3 py-1.5 cursor-pointer ${
              tab === 'security'
                ? 'bg-[var(--accent-primary)] text-white font-medium'
                : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <Shield className="w-3.5 h-3.5" />
            安全与磁盘
          </button>
          {isAdmin && (
            <>
              <button
                type="button"
                onClick={() => setTab('users')}
                className={`inline-flex items-center gap-1.5 px-3 py-1.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                  tab === 'users'
                    ? 'bg-[var(--accent-primary)] text-white font-medium'
                    : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <Users className="w-3.5 h-3.5" />
                成员账号
              </button>
              <button
                type="button"
                onClick={() => setTab('audits')}
                className={`inline-flex items-center gap-1.5 px-3 py-1.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                  tab === 'audits'
                    ? 'bg-[var(--accent-primary)] text-white font-medium'
                    : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <History className="w-3.5 h-3.5" />
                防爆破与审计
              </button>
              <button
                type="button"
                onClick={() => setTab('mcp')}
                className={`inline-flex items-center gap-1.5 px-3 py-1.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                  tab === 'mcp'
                    ? 'bg-[var(--accent-primary)] text-white font-medium'
                    : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <PlugZap className="w-3.5 h-3.5" />
                MCP 接入
              </button>
            </>
          )}
        </div>

        {/* ---- 页签 1：安全概览、改密与磁盘剩余空间 ---- */}
        {tab === 'security' && (
          <div className="space-y-3.5">
            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] flex items-center justify-between gap-3">
              <div className="flex items-center gap-2.5">
                {authStatus.enabled ? (
                  <ShieldCheck className="w-5 h-5 text-emerald-400 shrink-0" />
                ) : (
                  <ShieldOff className="w-5 h-5 text-[var(--text-muted)] shrink-0" />
                )}
                <div>
                  <div className="font-medium text-[var(--text-primary)] flex items-center gap-2">
                    <span>
                      {authStatus.mode === 'multi_user'
                        ? '多账号安全认证已启用'
                        : authStatus.enabled
                          ? '单密码保护已开启（兼容升级多账号）'
                          : '访问认证未开启（免登录直通）'}
                    </span>
                    {authStatus.user && (
                      <span className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] text-[10px] font-mono-code">
                        {authStatus.user.username} ({authStatus.user.role === 'admin' ? '管理员' : '普通成员'})
                      </span>
                    )}
                  </div>
                  <div className="text-[11px] text-[var(--text-muted)] mt-0.5">
                    {authStatus.mode === 'multi_user'
                      ? '每位成员拥有独立 SQL 历史、收藏夹、私有连接与后台任务视图，团队共享连接全员可用。'
                      : authStatus.managed_by_env
                        ? '内置管理员密码由环境变量 / 配置文件锁定；在「成员账号」中添加新成员即可无缝升级为多账号模式。'
                        : '开启密码保护后支持 IP + 账号双维度防爆破锁定，适配反向代理真实 IP 透传。'}
                  </div>
                </div>
              </div>
              {authStatus.enabled && (
                <button
                  type="button"
                  onClick={() => void handleLogoutNow()}
                  className="shrink-0 inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                >
                  <LogOut className="w-3.5 h-3.5" /> 退出登录
                </button>
              )}
            </div>

            {/* 服务端磁盘剩余空间与上传限额卡片 */}
            {storageData?.disk && (
              <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="flex items-center justify-between">
                  <span className="font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                    <HardDrive className="w-3.5 h-3.5 text-sky-400" />
                    服务端存储与上传磁盘剩余空间
                  </span>
                  <button
                    type="button"
                    onClick={() => void storageQuery.refetch()}
                    className="inline-flex items-center gap-1 text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <RefreshCw className="w-3 h-3" /> 刷新
                  </button>
                </div>
                {storageData.disk.available ? (
                  <>
                    <div className="w-full h-2 rounded-full bg-[var(--bg-elevated)] overflow-hidden">
                      <div
                        className={`h-full transition-all ${
                          storageData.disk.used_percent >= 90
                            ? 'bg-red-500'
                            : storageData.disk.used_percent >= 75
                              ? 'bg-amber-400'
                              : 'bg-emerald-500'
                        }`}
                        style={{ width: `${Math.min(100, Math.max(2, storageData.disk.used_percent))}%` }}
                      />
                    </div>
                    <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-[var(--text-secondary)]">
                      <span>
                        可用剩余：<strong className="text-emerald-400">{formatBytes(storageData.disk.free_bytes)}</strong> / 总计{' '}
                        {formatBytes(storageData.disk.total_bytes)}（已用 {storageData.disk.used_percent.toFixed(1)}%）
                      </span>
                      <span className="text-[var(--text-muted)]">
                        单次上传上限：{storageData.max_upload_mb > 0 ? `${storageData.max_upload_mb} MB` : '不限（受磁盘水位保护）'} · 最低安全水位：{storageData.min_free_disk_mb} MB
                      </span>
                    </div>
                  </>
                ) : (
                  <div className="text-[11px] text-[var(--text-muted)]">当前操作系统未提供磁盘容量统计。</div>
                )}
              </div>
            )}

            {/* 修改自己密码 / 开启单密码 */}
            {canModifySelfPassword && (
              <div className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-3">
                <div className="font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                  <KeyRound className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                  {authStatus.enabled ? '修改当前账号登录密码' : '开启访问密码保护'}
                </div>

                {authStatus.enabled && (
                  <label className="block space-y-1">
                    <span className="text-[var(--text-secondary)]">当前密码 *</span>
                    <input
                      type="password"
                      value={curPwd}
                      onChange={(e) => setCurPwd(e.target.value)}
                      placeholder="输入当前登录密码"
                      className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                    />
                  </label>
                )}

                <div className="grid grid-cols-2 gap-2.5">
                  <label className="block space-y-1">
                    <span className="text-[var(--text-secondary)]">新密码（至少 4 位）</span>
                    <input
                      type="password"
                      value={newPwd}
                      onChange={(e) => setNewPwd(e.target.value)}
                      placeholder="输入新密码"
                      className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                    />
                  </label>
                  <label className="block space-y-1">
                    <span className="text-[var(--text-secondary)]">确认新密码</span>
                    <input
                      type="password"
                      value={confirmPwd}
                      onChange={(e) => setConfirmPwd(e.target.value)}
                      placeholder="再次输入新密码"
                      className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                    />
                  </label>
                </div>

                <div className="flex items-center justify-between pt-1">
                  {authStatus.enabled && isAdmin && authStatus.mode === 'web' ? (
                    <button
                      type="button"
                      disabled={savingPwd}
                      onClick={() => void handleDisablePassword()}
                      className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-red-500/40 text-red-400 hover:bg-red-500/10 cursor-pointer"
                    >
                      关闭密码保护
                    </button>
                  ) : (
                    <span className="text-[11px] text-[var(--text-muted)]">
                      支持通过 <code className="font-mono-code">--config dbstudio.yaml</code> 统一配置监听、认证、上传限额与反代信任网段
                    </span>
                  )}
                  <button
                    type="button"
                    disabled={savingPwd}
                    onClick={() => void handleSavePassword()}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
                  >
                    <Lock className="w-3.5 h-3.5" />
                    {authStatus.enabled ? '更新密码' : '立即开启保护'}
                  </button>
                </div>
              </div>
            )}

            {authStatus.enabled && isAdmin && (
              <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="flex items-center justify-between">
                  <span className="font-medium text-[var(--text-secondary)]">远程 API / MCP Bearer Token</span>
                  <button
                    type="button"
                    disabled={issuingToken}
                    onClick={() => void handleIssueToken()}
                    className="px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                  >
                    {issuingToken ? '签发中...' : '生成 30 天访问令牌'}
                  </button>
                </div>
                {issuedToken && (
                  <div className="flex items-center gap-2">
                    <input
                      readOnly
                      value={issuedToken}
                      className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                    <button
                      type="button"
                      onClick={() => {
                        void safeCopyText(issuedToken);
                        toast.info('已复制 Bearer Token');
                      }}
                      className="inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--accent-primary)] text-white text-[11px] cursor-pointer"
                    >
                      <Copy className="w-3 h-3" /> 复制
                    </button>
                  </div>
                )}
              </div>
            )}
          </div>
        )}

        {/* ---- 页签 2：多账号成员管理（仅管理员） ---- */}
        {tab === 'users' && isAdmin && (
          <div className="space-y-3.5">
            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2.5">
              <div className="font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                <UserPlus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                新增成员账号（创建后登录页自动升级为「用户名 + 密码」模式）
              </div>
              <div className="grid grid-cols-2 md:grid-cols-4 gap-2">
                <input
                  value={newUsername}
                  onChange={(e) => setNewUsername(e.target.value)}
                  placeholder="用户名 * (如 alice)"
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                />
                <input
                  value={newDisplay}
                  onChange={(e) => setNewDisplay(e.target.value)}
                  placeholder="显示名 (可选)"
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                />
                <input
                  type="password"
                  value={newUserPwd}
                  onChange={(e) => setNewUserPwd(e.target.value)}
                  placeholder="初始密码 * (至少 4 位)"
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                />
                <div className="flex items-center gap-1.5">
                  <select
                    value={newUserRole}
                    onChange={(e) => setNewUserRole(e.target.value as 'member' | 'admin')}
                    className="flex-1 px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                  >
                    <option value="member">普通成员</option>
                    <option value="admin">管理员</option>
                  </select>
                  <button
                    type="button"
                    disabled={creatingUser}
                    onClick={() => void handleCreateUser()}
                    className="px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer shrink-0"
                  >
                    添加
                  </button>
                </div>
              </div>
              <div className="text-[11px] text-[var(--text-muted)]">
                权限说明：<strong>普通成员</strong>可使用全部「团队共享连接」并自建「个人私有连接」，其 SQL 历史、收藏与任务产物严格按本人隔离；<strong>管理员</strong>可管理用户、共享连接、AI 供应商与防爆破审计。
              </div>
            </div>

            <div className="space-y-1.5 max-h-64 overflow-y-auto">
              {/* 内置管理员条目 */}
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] flex items-center justify-between">
                <div className="flex items-center gap-2">
                  <span className="font-mono-code font-semibold">{usersQuery.data?.builtin_admin || 'admin'}</span>
                  <span className="px-1.5 py-0.5 rounded bg-purple-500/15 text-purple-300 text-[10px]">内置管理员</span>
                  {usersQuery.data?.managed_by_env && (
                    <span className="px-1.5 py-0.5 rounded bg-emerald-500/15 text-emerald-300 text-[10px]">环境变量锁定</span>
                  )}
                </div>
                <span className="text-[11px] text-[var(--text-muted)]">系统内置，永不可删除</span>
              </div>

              {(usersQuery.data?.users ?? []).length === 0 ? (
                <div className="p-5 text-center rounded-lg border border-dashed border-[var(--border-subtle)] text-[var(--text-muted)]">
                  尚未添加额外成员（当前为简洁的单密码模式，可直接上方添加团队成员）。
                </div>
              ) : (
                (usersQuery.data?.users ?? []).map((u) => (
                  <div
                    key={u.id}
                    className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2 min-w-0">
                        <span className="font-mono-code font-semibold">{u.username}</span>
                        {u.display_name && u.display_name !== u.username && (
                          <span className="text-[var(--text-secondary)]">({u.display_name})</span>
                        )}
                        <span
                          className={`px-1.5 py-0.5 rounded text-[10px] ${
                            u.role === 'admin'
                              ? 'bg-purple-500/15 text-purple-300'
                              : 'bg-sky-500/15 text-sky-300'
                          }`}
                        >
                          {u.role === 'admin' ? '管理员' : '普通成员'}
                        </span>
                        {u.disabled && (
                          <span className="px-1.5 py-0.5 rounded bg-red-500/15 text-red-400 text-[10px]">已禁用</span>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <button
                          type="button"
                          onClick={() => {
                            setResetUserId(resetUserId === u.id ? null : u.id);
                            setResetPwdVal('');
                          }}
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                        >
                          重设密码
                        </button>
                        <button
                          type="button"
                          onClick={() => void handleToggleDisableUser(u)}
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                        >
                          {u.disabled ? '启用' : '禁用'}
                        </button>
                        <button
                          type="button"
                          onClick={() => void handleDeleteUser(u)}
                          className="p-1 rounded hover:bg-red-500/15 text-[var(--text-muted)] hover:text-red-400 cursor-pointer"
                          title="删除账号"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      </div>
                    </div>

                    {resetUserId === u.id && (
                      <div className="flex items-center gap-2 pt-1 border-t border-[var(--border-subtle)]">
                        <input
                          type="password"
                          value={resetPwdVal}
                          onChange={(e) => setResetPwdVal(e.target.value)}
                          placeholder={`输入 ${u.username} 的新密码...`}
                          className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                        />
                        <button
                          type="button"
                          onClick={() => void handleResetUserPassword(u)}
                          className="px-2.5 py-1 rounded bg-[var(--accent-primary)] text-white text-[11px] cursor-pointer"
                        >
                          确认重置
                        </button>
                      </div>
                    )}
                  </div>
                ))
              )}
            </div>
          </div>
        )}

        {/* ---- 页签 3：防暴力破解锁定列表与登录安全审计（仅管理员） ---- */}
        {tab === 'audits' && isAdmin && (
          <div className="space-y-3.5">
            {/* 当前活跃锁定 */}
            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
              <div className="flex items-center justify-between">
                <span className="font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                  <ShieldAlert className="w-3.5 h-3.5 text-amber-400" />
                  当前防爆破锁定条目（{auditsQuery.data?.lockouts?.length ?? 0}）
                </span>
                <div className="flex items-center gap-2">
                  {(auditsQuery.data?.lockouts?.length ?? 0) > 0 && (
                    <button
                      type="button"
                      onClick={() => void handleUnlock('')}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-amber-500/40 text-amber-300 hover:bg-amber-500/15 text-[11px] cursor-pointer"
                    >
                      <Unlock className="w-3 h-3" /> 全部解封
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={() => void auditsQuery.refetch()}
                    className="inline-flex items-center gap-1 text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <RefreshCw className="w-3 h-3" /> 刷新
                  </button>
                </div>
              </div>
              {(auditsQuery.data?.lockouts ?? []).length === 0 ? (
                <div className="text-[11px] text-[var(--text-muted)]">
                  当前无被锁定的 IP 或账号。策略：15 分钟内同一 IP 或同一账号连续错 5/10/15 次分别锁定 1/5/30 分钟，且已屏蔽伪造 X-Forwarded-For 绕过。
                </div>
              ) : (
                <div className="space-y-1.5">
                  {(auditsQuery.data?.lockouts ?? []).map((lk) => (
                    <div
                      key={lk.key}
                      className="flex items-center justify-between px-2.5 py-1.5 rounded bg-red-500/10 border border-red-500/30 text-[11px]"
                    >
                      <span className="font-mono-code text-red-300">
                        [{lk.kind === 'ip' ? 'IP' : '账号'}] {lk.target} · 失败 {lk.fail_count} 次 · 剩余 {lk.remaining_secs}s
                      </span>
                      <button
                        type="button"
                        onClick={() => void handleUnlock(lk.key)}
                        className="px-2 py-0.5 rounded bg-red-500/20 hover:bg-red-500/35 text-red-200 cursor-pointer"
                      >
                        解封
                      </button>
                    </div>
                  ))}
                </div>
              )}
            </div>

            {/* 最近安全审计记录 */}
            <div className="space-y-1.5">
              <div className="text-[11px] font-medium text-[var(--text-secondary)]">
                近期登录与安全审计日志（含反代透传真实来源 IP）
              </div>
              <div className="max-h-60 overflow-y-auto rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] divide-y divide-[var(--border-subtle)]">
                {(auditsQuery.data?.audits ?? []).length === 0 ? (
                  <div className="p-4 text-center text-[var(--text-muted)]">暂无审计记录</div>
                ) : (
                  (auditsQuery.data?.audits ?? []).map((a) => (
                    <div key={a.id} className="px-2.5 py-1.5 flex items-center justify-between gap-2 text-[11px]">
                      <div className="min-w-0 flex items-center gap-2">
                        <span
                          className={`px-1.5 py-0.5 rounded text-[10px] shrink-0 font-mono-code ${
                            a.event === 'login_ok'
                              ? 'bg-emerald-500/15 text-emerald-400'
                              : a.event === 'locked' || a.event === 'login_fail'
                                ? 'bg-red-500/15 text-red-400'
                                : 'bg-sky-500/15 text-sky-400'
                          }`}
                        >
                          {a.event}
                        </span>
                        <span className="font-mono-code text-[var(--text-primary)] shrink-0">{a.username || '-'}</span>
                        <span className="font-mono-code text-[var(--text-muted)] shrink-0">{a.client_ip || '-'}</span>
                        <span className="text-[var(--text-secondary)] truncate">{a.detail}</span>
                      </div>
                      <span className="text-[10px] text-[var(--text-muted)] font-mono-code shrink-0">
                        {new Date(a.created_at_ms).toLocaleString()}
                      </span>
                    </div>
                  ))
                )}
              </div>
            </div>
          </div>
        )}

        {/* ---- 页签 4：内置 MCP Server 接入向导（仅管理员） ---- */}
        {tab === 'mcp' && isAdmin && (
          <div className="space-y-3.5">
            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1.5">
              <div className="flex items-center gap-1.5 font-medium text-[var(--text-primary)]">
                <CheckCircle2 className="w-4 h-4 text-emerald-400" />
                零额外凭据复用 DBStudio 的 47 方言加密连接与 SSH 隧道
              </div>
              <p className="text-[11px] text-[var(--text-muted)] leading-relaxed">
                通过内置 <code className="font-mono-code">dbstudio mcp</code>，Antigravity、Claude Code、Codex、Cursor、Zed 等客户端可直接查询连接清单、表结构/DDL、存储过程源码、执行计划及受限只读 SQL，并默认支持创建/修补/回滚 ER 图与导出 SVG/Mermaid/DDL/设计文档（绝不改动业务数据库与泄露密码）。
              </p>
            </div>

            <div className="space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                  <Terminal className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                  方式 A：本地 stdio 配置（推荐）
                </span>
                <div className="flex items-center gap-3">
                  <label className="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer" title="默认开启：仅写本地 ER 画布，不动业务数据库">
                    <input
                      type="checkbox"
                      checked={mcpAllowWrite || mcpAllowERWrite}
                      disabled={mcpAllowWrite}
                      onChange={(e) => setMcpAllowERWrite(e.target.checked)}
                    />
                    允许 ER 图建模（默认开）
                  </label>
                  <label className="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer">
                    <input
                      type="checkbox"
                      checked={mcpAllowWrite}
                      onChange={(e) => setMcpAllowWrite(e.target.checked)}
                    />
                    附加 --allow-write（业务库写）
                  </label>
                </div>
              </div>
              <div className="relative">
                <pre className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px] overflow-x-auto leading-relaxed">
                  {stdioConfigJSON}
                </pre>
                <button
                  type="button"
                  onClick={() => {
                    void safeCopyText(stdioConfigJSON);
                    toast.success('已复制 stdio MCP 配置 JSON');
                  }}
                  className="absolute top-2 right-2 inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                >
                  <Copy className="w-3 h-3" /> 复制配置
                </button>
              </div>
            </div>

            <div className="space-y-2">
              <div className="flex items-center justify-between">
                <span className="font-medium text-[var(--text-secondary)]">方式 B：Streamable HTTP 远程端点</span>
                <span
                  className={`px-2 py-0.5 rounded-full text-[10px] ${
                    mcpInfo?.http_enabled
                      ? 'bg-emerald-500/15 text-emerald-400 border border-emerald-500/30'
                      : 'bg-[var(--bg-elevated)] text-[var(--text-muted)] border border-[var(--border-subtle)]'
                  }`}
                >
                  {mcpInfo?.http_enabled
                    ? `已挂载 ${mcpInfo.http_endpoint}（业务库${mcpInfo.allow_write ? '读写' : '只读'} · ER图${mcpInfo.allow_er_write ? '可建模' : '只读'}）`
                    : '未开启（配置 mcp.http_enabled 或 --enable-mcp-http 开启）'}
                </span>
              </div>
              <div className="relative">
                <pre className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[11px] overflow-x-auto leading-relaxed">
                  {httpConfigJSON}
                </pre>
                <button
                  type="button"
                  onClick={() => {
                    void safeCopyText(httpConfigJSON);
                    toast.success('已复制 HTTP MCP 配置 JSON');
                  }}
                  className="absolute top-2 right-2 inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                >
                  <Copy className="w-3 h-3" /> 复制配置
                </button>
              </div>
            </div>

            {/* 方式 C：让外部 AI Agent 自动理解全部工作流（一键安装 / 复制 SKILL.md） */}
            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-[var(--text-secondary)]">
                  方式 C：一键安装 Agent Skill（教 AI 正确用全套建连/建库/建模/落库工具）
                </span>
                <div className="flex items-center gap-1.5">
                  <button
                    type="button"
                    onClick={() => {
                      const cmd = `"${mcpInfo?.executable_path || 'dbstudio'}" mcp install-skill`;
                      void safeCopyText(cmd);
                      toast.success('已复制一键安装命令（自动识别 Claude Code / Codex / Antigravity / Cursor / OpenCode）');
                    }}
                    className="inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                  >
                    <Terminal className="w-3 h-3 text-sky-400" />
                    复制安装命令
                  </button>
                  {mcpInfo?.skill_markdown && (
                    <button
                      type="button"
                      onClick={() => {
                        void safeCopyText(mcpInfo.skill_markdown);
                        toast.success('已复制内嵌权威 SKILL.md 全文');
                      }}
                      className="inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--accent-primary)]/15 border border-[var(--accent-primary)]/45 hover:bg-[var(--accent-primary)]/25 text-[var(--accent-primary)] font-medium text-[11px] cursor-pointer"
                    >
                      <Copy className="w-3 h-3" />
                      复制 SKILL.md
                    </button>
                  )}
                </div>
              </div>
              <pre className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-[11px] overflow-x-auto text-[var(--text-secondary)]">
                {`"${mcpInfo?.executable_path || 'dbstudio'}" mcp install-skill`}
              </pre>
              <p className="text-[11px] text-[var(--text-muted)] leading-relaxed">
                支持 <code className="font-mono-code">--list</code> 探测状态、<code className="font-mono-code">--target claude|codex|gemini|antigravity|cursor|opencode</code> 定向安装与 <code className="font-mono-code">--uninstall</code> 卸载；也可运行 <code className="font-mono-code">dbstudio mcp tools --json</code> 查看全量工具。仅向本机已存在客户端写入并自动保护用户手改内容，同时支持 MCP 原生 Prompts（<code className="font-mono-code">er-full-lifecycle</code> / <code className="font-mono-code">er-from-codebase</code> / <code className="font-mono-code">er-design-blueprint</code> / <code className="font-mono-code">er-audit-and-polish</code>）。
              </p>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
