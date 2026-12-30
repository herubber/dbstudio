import { useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ClipboardPaste,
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
  Sliders,
  Sparkles,
  Terminal,
  Trash2,
  Unlock,
  UserPlus,
  Users,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type APITokenPolicy,
  type APITokenRecord,
  type AuthUserRecord,
  type ConnAccessPolicy,
} from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useAuthStore } from '@/features/auth/AuthGate';
import {
  ATOMIC_SCOPES,
  PAT_PRESETS,
  estimateExposedMCPTools,
  type PatPresetDef,
  type TokenScopeKey,
} from './mcpPatShared';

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
  const openMCPGrantModal = useWorkbenchStore((s) => s.openMCPGrantModal);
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

  // API Bearer Token & 分级权限持久化令牌 (dbs_pat_)
  const [issuedToken, setIssuedToken] = useState('');
  const [issuingToken, setIssuingToken] = useState(false);
  const [mcpAllowWrite, setMcpAllowWrite] = useState(false);
  const [mcpAllowERWrite, setMcpAllowERWrite] = useState(true);
  const [updatingMcpHttp, setUpdatingMcpHttp] = useState(false);

  const [patName, setPatName] = useState('AI Agent 工作台令牌');
  const [patPreset, setPatPreset] = useState<string>('er_architect');
  const [patTtlDays, setPatTtlDays] = useState(90);
  const [patScopeMode, setPatScopeMode] = useState<'mcp_only' | 'full_api'>('mcp_only');
  const [patScopes, setPatScopes] = useState<TokenScopeKey[]>(['db:read', 'workspace:write']);
  const [patAllowDestructive, setPatAllowDestructive] = useState(false);
  const [patAdvancedOpen, setPatAdvancedOpen] = useState(false);
  const [patDefaultAccess, setPatDefaultAccess] = useState<'denied' | 'read_only' | 'read_write'>('read_only');
  const [patDefaultMask, setPatDefaultMask] = useState(true);
  const [patEnvRules, setPatEnvRules] = useState<Record<string, ConnAccessPolicy>>({
    prod: { level: 'read_only', mask_sensitive: true },
  });
  const [patConnOverrides, setPatConnOverrides] = useState<
    Record<string, { level: 'inherit' | 'denied' | 'read_only' | 'read_write'; mask: boolean }>
  >({});
  const [issuedPatToken, setIssuedPatToken] = useState('');
  const [creatingPat, setCreatingPat] = useState(false);

  // 审计页签子视图：登录防爆破 vs 独立 MCP 操作审计
  const [auditSubTab, setAuditSubTab] = useState<'auth' | 'mcp'>('auth');
  const [mcpAuditRiskFilter, setMcpAuditRiskFilter] = useState<
    '' | 'denied' | 'read' | 'workspace' | 'write' | 'destructive'
  >('');
  const [mcpAuditToolFilter, setMcpAuditToolFilter] = useState<string>('');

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
    enabled: open && isAdmin && tab === 'audits' && auditSubTab === 'auth',
  });

  const mcpAuditsQuery = useQuery({
    queryKey: ['mcp-audits', mcpAuditRiskFilter, mcpAuditToolFilter],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/mcp/audits', {
        params: {
          query: {
            limit: 120,
            risk_level: mcpAuditRiskFilter || undefined,
            tool_name: mcpAuditToolFilter.trim() || undefined,
          },
        },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: open && isAdmin && tab === 'audits' && auditSubTab === 'mcp',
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

  const policyTokensQuery = useQuery({
    queryKey: ['policy-api-tokens'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/auth/tokens');
      if (error || !data) throw new Error(extractApiError(error));
      return data.tokens ?? [];
    },
    enabled: open && isAdmin && tab === 'mcp',
  });

  const mcpConnsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections ?? [];
    },
    enabled: open && isAdmin && tab === 'mcp',
  });

  const mcpInfo = mcpInfoQuery.data;
  const storageData = storageQuery.data;
  const activeTokenForConfig = issuedPatToken || issuedToken;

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
    if (authStatus.enabled || activeTokenForConfig) {
      headers.Authorization = `Bearer ${activeTokenForConfig || '<请先签发下方 dbs_pat_ 分级权限令牌>'}`;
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
  }, [mcpInfo, authStatus.enabled, activeTokenForConfig]);

  const publicDiscoveryInfo = useMemo(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8520';
    const guidePath = mcpInfo?.guide_endpoint || '/mcphow';
    const skillPath = mcpInfo?.skill_endpoint || '/SKILL.md';
    const guideUrl = `${origin}${guidePath}`;
    const skillUrl = `${origin}${skillPath}`;
    const prompt = `请先阅读 ${guideUrl} 了解本实例 DBStudio MCP 的接入方式与能力清单（完整工作流见 ${skillUrl}），然后按指引帮我完成接入。`;
    return { guidePath, skillPath, guideUrl, skillUrl, prompt };
  }, [mcpInfo]);

  const remoteStdioProxyConfigJSON = useMemo(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8520';
    const endpoint = mcpInfo?.http_endpoint || '/mcp';
    const hostname = typeof window !== 'undefined' ? window.location.hostname : '127.0.0.1';
    const isHttpsSelfSignedCandidate =
      typeof window !== 'undefined' &&
      window.location.protocol === 'https:' &&
      (hostname === 'localhost' || /^(\d{1,3}\.){3}\d{1,3}$/.test(hostname) || hostname.includes(':'));
    const exe = mcpInfo?.executable_path || 'dbstudio';
    const args = ['mcp', '--remote', `${origin}${endpoint}`, '--token-env', 'DBSTUDIO_API_TOKEN'];
    if (isHttpsSelfSignedCandidate) {
      args.push('--insecure-skip-verify');
    }
    return JSON.stringify(
      {
        mcpServers: {
          dbstudio: {
            command: exe,
            args,
            env: {
              DBSTUDIO_API_TOKEN: activeTokenForConfig || '<请先签发下方 dbs_pat_ 分级权限令牌>',
            },
          },
        },
      },
      null,
      2,
    );
  }, [mcpInfo, activeTokenForConfig]);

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

  const handleUpdateMcpHttpSettings = async (patch: {
    http_enabled?: boolean;
    allow_er_write?: boolean;
    allow_write?: boolean;
  }) => {
    setUpdatingMcpHttp(true);
    try {
      const { error } = await apiClient.PUT('/api/v1/mcp/settings', { body: patch });
      if (error) {
        toast.error('更新 MCP 服务端设置失败', extractApiError(error));
        return;
      }
      await queryClient.invalidateQueries({ queryKey: ['mcp-info'] });
      toast.success('MCP 服务端设置已即时热生效（无需重启服务）');
    } finally {
      setUpdatingMcpHttp(false);
    }
  };

  const applyPatPreset = (preset: PatPresetDef) => {
    setPatPreset(preset.id);
    setPatScopes([...preset.scopes]);
    setPatDefaultAccess(preset.defaultAccess);
    setPatDefaultMask(preset.defaultMask);
    setPatAllowDestructive(preset.allowDestructive);
    setPatEnvRules({ ...preset.envRules });
  };

  const togglePatScope = (key: TokenScopeKey) => {
    setPatPreset('custom');
    setPatScopes((prev) => (prev.includes(key) ? prev.filter((k) => k !== key) : [...prev, key]));
  };

  const patScopeSet = useMemo(() => new Set<TokenScopeKey>(patScopes), [patScopes]);

  const exposedToolPreview = useMemo(
    () =>
      estimateExposedMCPTools(
        patScopeSet,
        isAdmin,
        mcpConnsQuery.data ?? [],
        patDefaultAccess,
        patDefaultMask,
        patEnvRules,
        patConnOverrides,
      ),
    [patScopeSet, isAdmin, mcpConnsQuery.data, patDefaultAccess, patDefaultMask, patEnvRules, patConnOverrides],
  );

  const handleCreatePolicyToken = async () => {
    if (!patName.trim() || creatingPat) {
      toast.warning('请填写令牌名称');
      return;
    }
    if (patScopes.length === 0) {
      toast.warning('请至少勾选 1 个原子权限 Scope');
      return;
    }
    const connPolicies: Record<string, ConnAccessPolicy> = {};
    for (const [cid, ov] of Object.entries(patConnOverrides)) {
      if (ov.level === 'inherit') continue;
      connPolicies[cid] = {
        level: ov.level,
        mask_sensitive: ov.mask,
      };
    }
    const policy: APITokenPolicy = {
      policy_version: 2,
      preset: patPreset || 'custom',
      scope_mode: patScopeMode,
      scopes: patScopes,
      allow_destructive: patAllowDestructive,
      allow_er_write: patScopes.includes('workspace:write'),
      allow_conn_manage: patScopes.includes('admin:connections'),
      default_access: patDefaultAccess,
      default_mask: patDefaultMask,
      env_rules: Object.keys(patEnvRules).length > 0 ? patEnvRules : undefined,
      conn_policies: Object.keys(connPolicies).length > 0 ? connPolicies : undefined,
    };

    setCreatingPat(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/auth/tokens', {
        body: {
          name: patName.trim(),
          ttl_days: patTtlDays,
          never_expires: patTtlDays === 0,
          policy,
        },
      });
      if (error || !data) {
        toast.error('签发分级权限令牌失败', extractApiError(error));
        return;
      }
      setIssuedPatToken(data.token);
      await queryClient.invalidateQueries({ queryKey: ['policy-api-tokens'] });
      toast.success('已签发分级权限令牌（明文仅展示一次，请立即复制）');
    } finally {
      setCreatingPat(false);
    }
  };

  const handleRevokePolicyToken = async (rec: APITokenRecord) => {
    const { error } = await apiClient.POST('/api/v1/auth/tokens/{token_id}/revoke', {
      params: { path: { token_id: rec.id } },
    });
    if (error) {
      toast.error('吊销令牌失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['policy-api-tokens'] });
    toast.info(`已吊销令牌「${rec.name}」`);
  };

  const handleDeletePolicyToken = async (rec: APITokenRecord) => {
    const ok = await confirmAction({
      title: '删除 API 令牌',
      message: `确认删除令牌「${rec.name}」(${rec.token_prefix}...)？`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/auth/tokens/{token_id}', {
      params: { path: { token_id: rec.id } },
    });
    if (error) {
      toast.error('删除令牌失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['policy-api-tokens'] });
    toast.info(`已删除令牌「${rec.name}」`);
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

        {/* ---- 页签 3：防暴力破解锁定、登录审计与独立 MCP 操作审计（仅管理员） ---- */}
        {tab === 'audits' && isAdmin && (
          <div className="space-y-3.5">
            <div className="flex items-center justify-between gap-2">
              <div className="inline-flex rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-0.5 text-[11px]">
                <button
                  type="button"
                  onClick={() => setAuditSubTab('auth')}
                  className={`px-2.5 py-1 rounded cursor-pointer ${
                    auditSubTab === 'auth'
                      ? 'bg-[var(--accent-primary)] text-white font-medium'
                      : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  登录与防爆破审计
                </button>
                <button
                  type="button"
                  onClick={() => setAuditSubTab('mcp')}
                  className={`px-2.5 py-1 rounded cursor-pointer ${
                    auditSubTab === 'mcp'
                      ? 'bg-[var(--accent-primary)] text-white font-medium'
                      : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  MCP 工具操作审计（独立 10,000 条仓）
                </button>
              </div>
              <button
                type="button"
                onClick={() =>
                  void (auditSubTab === 'auth' ? auditsQuery.refetch() : mcpAuditsQuery.refetch())
                }
                className="inline-flex items-center gap-1 text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
              >
                <RefreshCw className="w-3 h-3" /> 刷新
              </button>
            </div>

            {auditSubTab === 'mcp' ? (
              <div className="space-y-2.5">
                <div className="flex flex-wrap items-center gap-2">
                  <select
                    value={mcpAuditRiskFilter}
                    onChange={(e) =>
                      setMcpAuditRiskFilter(
                        e.target.value as '' | 'denied' | 'read' | 'workspace' | 'write' | 'destructive',
                      )
                    }
                    className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  >
                    <option value="">全部风险级别</option>
                    <option value="destructive">destructive（高危破坏/删改）</option>
                    <option value="denied">denied（越权拦截/硬件锁拒绝）</option>
                    <option value="write">write（库写入/迁移/备份）</option>
                    <option value="workspace">workspace（本地画布/片段）</option>
                    <option value="read">read（只读查库）</option>
                  </select>
                  <input
                    value={mcpAuditToolFilter}
                    onChange={(e) => setMcpAuditToolFilter(e.target.value)}
                    placeholder="按工具名过滤（如 execute_sql / backup_database）"
                    className="flex-1 min-w-[200px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  />
                  <span className="text-[10.5px] text-[var(--text-muted)]">
                    共 {mcpAuditsQuery.data?.audits?.length ?? 0} 条 · SQL 已自动脱敏为字面量指纹
                  </span>
                </div>

                <div className="max-h-80 overflow-y-auto rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] divide-y divide-[var(--border-subtle)]">
                  {(mcpAuditsQuery.data?.audits ?? []).length === 0 ? (
                    <div className="p-6 text-center text-[var(--text-muted)]">暂无匹配的 MCP 操作审计记录</div>
                  ) : (
                    (mcpAuditsQuery.data?.audits ?? []).map((a) => (
                      <div key={a.id} className="px-2.5 py-2 space-y-1 text-[11px]">
                        <div className="flex items-center justify-between gap-2">
                          <div className="min-w-0 flex items-center gap-1.5 flex-wrap">
                            <span
                              className={`px-1.5 py-0.2 rounded text-[10px] font-mono-code ${
                                a.status === 'denied' || a.risk_level === 'denied'
                                  ? 'bg-red-500/20 text-red-300'
                                  : a.risk_level === 'destructive'
                                    ? 'bg-amber-500/22 text-amber-300'
                                    : a.status === 'error'
                                      ? 'bg-rose-500/18 text-rose-300'
                                      : a.risk_level === 'write'
                                        ? 'bg-sky-500/18 text-sky-300'
                                        : 'bg-emerald-500/15 text-emerald-300'
                              }`}
                            >
                              {a.risk_level}/{a.status}
                            </span>
                            <code className="font-mono-code font-semibold text-[var(--text-primary)]">
                              {a.tool_name}
                            </code>
                            <span className="px-1 py-0.1 rounded bg-[var(--bg-elevated)] text-[9.5px] font-mono-code text-[var(--text-muted)]">
                              {a.scope_required}
                            </span>
                            <span className="text-[10px] text-[var(--text-secondary)]">
                              {a.token_name || a.actor_username || 'local'} ({a.transport})
                            </span>
                            {a.conn_id && (
                              <span className="text-[10px] font-mono-code text-sky-300/90">
                                @{a.conn_id}
                                {a.database_name ? `/${a.database_name}` : ''}
                              </span>
                            )}
                            {a.target_object && (
                              <span className="text-[10px] font-mono-code text-[var(--text-muted)]">
                                [{a.target_object}]
                              </span>
                            )}
                          </div>
                          <span className="text-[10px] font-mono-code text-[var(--text-muted)] shrink-0">
                            {a.duration_ms}ms · {new Date(a.created_at_ms).toLocaleString()}
                          </span>
                        </div>
                        {a.sql_fingerprint && (
                          <div className="font-mono-code text-[10.5px] text-[var(--text-muted)] truncate pl-1">
                            SQL 指纹: {a.sql_fingerprint}
                          </div>
                        )}
                      </div>
                    ))
                  )}
                </div>
              </div>
            ) : (
              <>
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
              </>
            )}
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
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-[var(--text-secondary)]">
                  方式 B：Streamable HTTP <code className="font-mono-code">/mcp</code> 服务端点 &amp; <code className="font-mono-code">--remote</code> 无锁代理（服务常驻部署首选）
                </span>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={updatingMcpHttp}
                    onClick={() =>
                      void handleUpdateMcpHttpSettings({
                        http_enabled: !mcpInfo?.http_enabled,
                      })
                    }
                    className={`px-2.5 py-1 rounded-md text-[11px] font-medium border cursor-pointer transition-colors ${
                      mcpInfo?.http_enabled
                        ? 'bg-emerald-500/18 border-emerald-500/45 text-emerald-300 hover:bg-emerald-500/28'
                        : 'bg-[var(--accent-primary)] border-[var(--accent-primary)] text-white hover:bg-[var(--accent-primary-hover)]'
                    }`}
                  >
                    {mcpInfo?.http_enabled ? '已开启 /mcp（点击关闭）' : '一键热开启 /mcp 端点'}
                  </button>
                </div>
              </div>

              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[11px] font-medium text-[var(--text-secondary)]">
                    免登录 AI Agent 自发现入口（跟随 <code className="font-mono-code">/mcp</code> 热开关，关闭时返回 404，绝不泄露连接与密钥）
                  </span>
                  <button
                    type="button"
                    disabled={!mcpInfo?.http_enabled}
                    onClick={() => {
                      void safeCopyText(publicDiscoveryInfo.prompt);
                      toast.success('已复制发给外部 AI Agent 的引导指令');
                    }}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)]/15 border border-[var(--accent-primary)]/40 hover:bg-[var(--accent-primary)]/25 disabled:opacity-45 disabled:cursor-not-allowed text-[var(--accent-primary)] text-[10.5px] font-medium cursor-pointer"
                  >
                    <Copy className="w-3 h-3" /> 复制给 AI 的引导词
                  </button>
                </div>
                <div className="grid grid-cols-1 md:grid-cols-2 gap-1.5 text-[10.5px]">
                  <div className="flex items-center justify-between gap-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                    <div className="min-w-0 truncate">
                      <span className="text-[var(--text-muted)] mr-1.5">对接指南:</span>
                      <code className="font-mono-code text-[var(--text-primary)]">{publicDiscoveryInfo.guideUrl}</code>
                    </div>
                    <button
                      type="button"
                      disabled={!mcpInfo?.http_enabled}
                      onClick={() => {
                        void safeCopyText(publicDiscoveryInfo.guideUrl);
                        toast.success('已复制对接指南链接（兼容 /llms.txt）');
                      }}
                      className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 disabled:cursor-not-allowed text-[10px] cursor-pointer shrink-0"
                    >
                      <Copy className="w-2.5 h-2.5" /> 复制
                    </button>
                  </div>
                  <div className="flex items-center justify-between gap-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                    <div className="min-w-0 truncate">
                      <span className="text-[var(--text-muted)] mr-1.5">完整 Skill:</span>
                      <code className="font-mono-code text-[var(--text-primary)]">{publicDiscoveryInfo.skillUrl}</code>
                    </div>
                    <button
                      type="button"
                      disabled={!mcpInfo?.http_enabled}
                      onClick={() => {
                        void safeCopyText(publicDiscoveryInfo.skillUrl);
                        toast.success('已复制权威 SKILL.md 链接（兼容 /skill）');
                      }}
                      className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-45 disabled:cursor-not-allowed text-[10px] cursor-pointer shrink-0"
                    >
                      <Copy className="w-2.5 h-2.5" /> 复制
                    </button>
                  </div>
                </div>
              </div>

              <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                <div className="relative">
                  <div className="text-[10.5px] text-[var(--text-muted)] mb-1">
                    B1. 本地 stdio 透明远程代理（跨系统用户 / Docker / 远程 VPS 无锁共享连接）
                  </div>
                  <pre className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[10.5px] overflow-x-auto leading-relaxed">
                    {remoteStdioProxyConfigJSON}
                  </pre>
                  <button
                    type="button"
                    onClick={() => {
                      void safeCopyText(remoteStdioProxyConfigJSON);
                      toast.success('已复制 dbstudio mcp --remote 无锁代理配置');
                    }}
                    className="absolute top-6 right-2 inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] cursor-pointer"
                  >
                    <Copy className="w-3 h-3" /> 复制
                  </button>
                </div>

                <div className="relative">
                  <div className="text-[10.5px] text-[var(--text-muted)] mb-1">
                    B2. 原生 Streamable HTTP 直连配置
                  </div>
                  <pre className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[10.5px] overflow-x-auto leading-relaxed">
                    {httpConfigJSON}
                  </pre>
                  <button
                    type="button"
                    onClick={() => {
                      void safeCopyText(httpConfigJSON);
                      toast.success('已复制 HTTP MCP 配置 JSON');
                    }}
                    className="absolute top-6 right-2 inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] cursor-pointer"
                  >
                    <Copy className="w-3 h-3" /> 复制
                  </button>
                </div>
              </div>
            </div>

            {/* GitHub 风格细粒度持久化 API 令牌（dbs_pat_ V2）签发与管理面板 */}
            <div className="p-3 rounded-lg border border-sky-500/30 bg-[var(--bg-canvas)] space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="font-medium text-[var(--text-primary)] flex items-center gap-1.5">
                  <KeyRound className="w-3.5 h-3.5 text-sky-400" />
                  GitHub 风格细粒度权限令牌（<code className="font-mono-code">dbs_pat_</code> V2）
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <button
                    type="button"
                    onClick={() => {
                      setOpen(false);
                      openMCPGrantModal({ mode: 'paste' });
                    }}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-emerald-500/15 hover:bg-emerald-500/25 border border-emerald-500/40 text-emerald-300 text-[10.5px] cursor-pointer"
                    title="粘贴 AI Agent 给出的权限申请 JSON，自动勾选全部 Scope、环境护栏与连接匹配"
                  >
                    <ClipboardPaste className="w-3 h-3" />
                    粘贴 AI 申请 JSON 一键预填
                  </button>
                  <div className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full bg-sky-500/14 border border-sky-400/40 text-[10.5px] text-sky-200 font-mono-code">
                    <Sparkles className="w-3 h-3 text-sky-400" />
                    预计暴露给 AI：{exposedToolPreview.exposed} / {exposedToolPreview.total} 工具
                    {mcpConnsQuery.data && mcpConnsQuery.data.length > 0 && (
                      <span className="text-sky-300/75">
                        （可读 {exposedToolPreview.readableConns} · 可写 {exposedToolPreview.writableConns}）
                      </span>
                    )}
                  </div>
                </div>
              </div>

              {/* 5 大场景一键预设卡片 */}
              <div className="grid grid-cols-2 md:grid-cols-5 gap-1.5">
                {PAT_PRESETS.map((ps) => {
                  const active = patPreset === ps.id;
                  return (
                    <button
                      key={ps.id}
                      type="button"
                      onClick={() => applyPatPreset(ps)}
                      className={`p-2 rounded-lg border text-left transition-colors cursor-pointer space-y-1 ${
                        active
                          ? 'border-sky-400 bg-sky-500/15 text-[var(--text-primary)]'
                          : 'border-[var(--border-subtle)] bg-[var(--bg-surface)] hover:border-sky-400/50 text-[var(--text-secondary)]'
                      }`}
                    >
                      <div className="flex items-center justify-between gap-1">
                        <span className="font-semibold text-[11px] truncate">{ps.name}</span>
                        <span className="px-1 py-0.1 rounded bg-[var(--bg-elevated)] text-[9px] text-sky-300 shrink-0">
                          {ps.badge}
                        </span>
                      </div>
                      <div className="text-[10px] text-[var(--text-muted)] leading-snug line-clamp-2">
                        {ps.desc}
                      </div>
                    </button>
                  );
                })}
              </div>

              <div className="grid grid-cols-1 md:grid-cols-4 gap-2">
                <input
                  value={patName}
                  onChange={(e) => setPatName(e.target.value)}
                  placeholder="令牌名称（如 Claude / T3 Code）"
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                />
                <select
                  value={patScopeMode}
                  onChange={(e) => setPatScopeMode(e.target.value as 'mcp_only' | 'full_api')}
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                >
                  <option value="mcp_only">仅限 /mcp 端点（推荐，封堵 REST 旁路）</option>
                  <option value="full_api">允许 /mcp + 受控 REST API（仍禁鉴权/WS）</option>
                </select>
                <select
                  value={patDefaultAccess}
                  onChange={(e) => {
                    setPatPreset('custom');
                    setPatDefaultAccess(e.target.value as 'denied' | 'read_only' | 'read_write');
                  }}
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                >
                  <option value="read_only">默认连接级别：只读 (read_only)</option>
                  <option value="denied">默认连接级别：禁止（严格白名单）</option>
                  <option value="read_write">默认连接级别：读写 (read_write)</option>
                </select>
                <select
                  value={patTtlDays}
                  onChange={(e) => setPatTtlDays(Number(e.target.value))}
                  className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                >
                  <option value={30}>有效期 30 天</option>
                  <option value={90}>有效期 90 天</option>
                  <option value={365}>有效期 365 天</option>
                  <option value={0}>长期有效（可随时吊销）</option>
                </select>
              </div>

              {/* 生产环境 (prod) 护栏快捷条 + 硬件破坏总锁 */}
              <div className="p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] flex flex-wrap items-center justify-between gap-2 text-[11px]">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium text-red-300 inline-flex items-center gap-1">
                    <ShieldAlert className="w-3.5 h-3.5" />
                    prod 生产环境护栏：
                  </span>
                  {(
                    [
                      { id: 'denied', label: '禁止访问', rule: { level: 'denied' as const, mask_sensitive: true } },
                      { id: 'ro_mask', label: '只读+脱敏（推荐）', rule: { level: 'read_only' as const, mask_sensitive: true } },
                      { id: 'ro_raw', label: '只读明文（可备份）', rule: { level: 'read_only' as const, mask_sensitive: false } },
                    ] as const
                  ).map((opt) => {
                    const curProd = patEnvRules.prod;
                    const active =
                      curProd &&
                      curProd.level === opt.rule.level &&
                      Boolean(curProd.mask_sensitive) === opt.rule.mask_sensitive;
                    return (
                      <button
                        key={opt.id}
                        type="button"
                        onClick={() => {
                          setPatPreset('custom');
                          setPatEnvRules((prev) => ({ ...prev, prod: opt.rule }));
                        }}
                        className={`px-2 py-0.5 rounded border text-[10.5px] cursor-pointer ${
                          active
                            ? 'bg-red-500/20 border-red-400/60 text-red-200 font-medium'
                            : 'border-[var(--border-subtle)] text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                        }`}
                      >
                        {opt.label}
                      </button>
                    );
                  })}
                </div>

                <label
                  className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded border cursor-pointer ${
                    patAllowDestructive
                      ? 'bg-red-500/18 border-red-500/50 text-red-200 font-medium'
                      : 'bg-emerald-500/12 border-emerald-500/35 text-emerald-300'
                  }`}
                  title="关闭时服务端硬件级拦截 DROP / TRUNCATE / 无 WHERE DELETE / 删列 / 恢复删表 / 数据同步删除，AI 无法通过入参绕过"
                >
                  <input
                    type="checkbox"
                    checked={patAllowDestructive}
                    onChange={(e) => {
                      setPatPreset('custom');
                      setPatAllowDestructive(e.target.checked);
                    }}
                  />
                  <span>
                    {patAllowDestructive ? '已解锁破坏性删改 (allow_destructive)' : '破坏性操作已硬件锁死（推荐）'}
                  </span>
                </label>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
                <div className="flex flex-wrap items-center gap-3">
                  <label className="inline-flex items-center gap-1.5 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={patDefaultMask}
                      onChange={(e) => {
                        setPatPreset('custom');
                        setPatDefaultMask(e.target.checked);
                      }}
                    />
                    <span>默认连接自动脱敏（手机号/身份证/密码哈希）</span>
                  </label>
                  <button
                    type="button"
                    onClick={() => setPatAdvancedOpen((v) => !v)}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-sky-300 cursor-pointer"
                  >
                    <Sliders className="w-3 h-3" />
                    <span>高级：8 大原子 Scope ({patScopes.length}/8)</span>
                    {patAdvancedOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                  </button>
                </div>

                <button
                  type="button"
                  disabled={creatingPat}
                  onClick={() => void handleCreatePolicyToken()}
                  className="px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer shrink-0"
                >
                  {creatingPat ? '签发中...' : '签发细粒度令牌'}
                </button>
              </div>

              {/* 折叠 8 大原子 Scope 抽屉 */}
              {patAdvancedOpen && (
                <div className="grid grid-cols-1 md:grid-cols-2 gap-1.5 p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                  {ATOMIC_SCOPES.map((sc) => {
                    const checked = patScopeSet.has(sc.key);
                    const disabled = sc.key === 'admin:connections' && !isAdmin;
                    return (
                      <label
                        key={sc.key}
                        className={`p-1.5 rounded border flex items-start gap-2 cursor-pointer transition-colors ${
                          checked
                            ? 'border-sky-500/45 bg-sky-500/[0.08]'
                            : 'border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/40'
                        } ${disabled ? 'opacity-45 cursor-not-allowed' : ''}`}
                      >
                        <input
                          type="checkbox"
                          checked={checked}
                          disabled={disabled}
                          onChange={() => togglePatScope(sc.key)}
                          className="mt-0.5"
                        />
                        <div className="min-w-0">
                          <div className="text-[11px] font-medium text-[var(--text-primary)] flex items-center gap-1.5">
                            <span>{sc.label}</span>
                            {sc.risk === 'high' && (
                              <span className="px-1 rounded bg-amber-500/18 text-amber-300 text-[9px]">高敏</span>
                            )}
                          </div>
                          <div className="text-[10px] text-[var(--text-muted)] leading-snug">{sc.desc}</div>
                        </div>
                      </label>
                    );
                  })}
                </div>
              )}

              {/* 按连接精细化权限与脱敏覆盖矩阵 */}
              {(mcpConnsQuery.data?.length ?? 0) > 0 && (
                <div className="max-h-40 overflow-y-auto rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] divide-y divide-[var(--border-subtle)]/60">
                  {mcpConnsQuery.data!.map((c) => {
                    const cid = c.conn_id ?? '';
                    const ov = patConnOverrides[cid] ?? { level: 'inherit', mask: patDefaultMask };
                    return (
                      <div
                        key={cid}
                        className="px-2.5 py-1.5 flex items-center justify-between gap-2 text-[11px]"
                      >
                        <div className="min-w-0 flex items-center gap-1.5">
                          <span className="font-semibold truncate">{c.name}</span>
                          <span className="text-[10px] font-mono-code text-[var(--text-muted)]">
                            ({c.driver})
                          </span>
                          {c.env_tag && (
                            <span
                              className={`px-1.5 py-0.1 rounded text-[9.5px] uppercase font-mono-code ${
                                c.env_tag === 'prod'
                                  ? 'bg-red-500/20 text-red-300'
                                  : c.env_tag === 'uat' || c.env_tag === 'staging'
                                    ? 'bg-amber-500/20 text-amber-300'
                                    : 'bg-emerald-500/15 text-emerald-300'
                              }`}
                            >
                              {c.env_tag}
                            </span>
                          )}
                          {c.read_only && (
                            <span className="px-1.5 py-0.1 rounded bg-amber-500/18 text-amber-300 text-[9.5px]">
                              只读硬锁
                            </span>
                          )}
                        </div>

                        <div className="flex items-center gap-2 shrink-0">
                          <select
                            value={ov.level}
                            onChange={(e) => {
                              const lv = e.target.value as
                                | 'inherit'
                                | 'denied'
                                | 'read_only'
                                | 'read_write';
                              setPatConnOverrides((prev) => ({
                                ...prev,
                                [cid]: { level: lv, mask: prev[cid]?.mask ?? patDefaultMask },
                              }));
                            }}
                            className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10.5px]"
                          >
                            <option value="inherit">跟随默认</option>
                            <option value="read_only">只读 (read_only)</option>
                            <option value="read_write" disabled={Boolean(c.read_only)}>
                              读写 (read_write){c.read_only ? ' [受只读硬锁限制]' : ''}
                            </option>
                            <option value="denied">禁止访问 (denied)</option>
                          </select>

                          {ov.level !== 'inherit' && ov.level !== 'denied' && (
                            <label className="inline-flex items-center gap-1 text-[10.5px] text-[var(--text-secondary)] cursor-pointer">
                              <input
                                type="checkbox"
                                checked={ov.mask}
                                onChange={(e) => {
                                  const m = e.target.checked;
                                  setPatConnOverrides((prev) => ({
                                    ...prev,
                                    [cid]: { level: ov.level, mask: m },
                                  }));
                                }}
                              />
                              脱敏
                            </label>
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}

              {issuedPatToken && (
                <div className="p-2 rounded bg-emerald-500/12 border border-emerald-500/40 flex items-center gap-2">
                  <input
                    readOnly
                    value={issuedPatToken}
                    className="flex-1 px-2 py-1 rounded border border-emerald-500/35 bg-[var(--bg-input)] font-mono-code text-[11px] text-emerald-200"
                  />
                  <button
                    type="button"
                    onClick={() => {
                      void safeCopyText(issuedPatToken);
                      toast.success('已复制分级权限令牌（上方 B1/B2 配置已自动填入该令牌）');
                    }}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-emerald-600 hover:bg-emerald-500 text-white text-[11px] font-medium cursor-pointer shrink-0"
                  >
                    <Copy className="w-3 h-3" /> 复制令牌
                  </button>
                </div>
              )}

              {(policyTokensQuery.data?.length ?? 0) > 0 && (
                <div className="space-y-1 pt-1">
                  <div className="text-[10.5px] text-[var(--text-muted)]">
                    已签发的持久化令牌（{policyTokensQuery.data!.length}）：
                  </div>
                  <div className="max-h-36 overflow-y-auto divide-y divide-[var(--border-subtle)] border border-[var(--border-subtle)] rounded bg-[var(--bg-surface)]">
                    {policyTokensQuery.data!.map((tk) => {
                      const revoked = Boolean(tk.revoked_at_ms);
                      return (
                        <div
                          key={tk.id}
                          className="px-2.5 py-1.5 flex items-center justify-between gap-2 text-[11px]"
                        >
                          <div className="min-w-0 flex items-center gap-2">
                            <span className="font-semibold truncate">{tk.name}</span>
                            <code className="text-[10px] font-mono-code text-sky-300">
                              {tk.token_prefix}...
                            </code>
                            <span className="px-1.5 py-0.1 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-secondary)]">
                              {tk.policy.policy_version === 2
                                ? `V2 · ${(tk.policy.scopes?.length ?? 0)} Scope · ${tk.policy.allow_destructive ? '允许删改' : '破坏已锁'}`
                                : `V1 · ${tk.policy.scope_mode} · 默认 ${tk.policy.default_access}`}
                            </span>
                            {revoked && (
                              <span className="px-1.5 py-0.1 rounded bg-red-500/18 text-red-400 text-[10px]">
                                已吊销
                              </span>
                            )}
                          </div>
                          <div className="flex items-center gap-1.5 shrink-0">
                            {!revoked && (
                              <button
                                type="button"
                                onClick={() => void handleRevokePolicyToken(tk)}
                                className="px-2 py-0.5 rounded border border-amber-500/40 text-amber-300 hover:bg-amber-500/15 text-[10.5px] cursor-pointer"
                              >
                                吊销
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={() => void handleDeletePolicyToken(tk)}
                              className="p-1 rounded hover:bg-red-500/15 text-[var(--text-muted)] hover:text-red-400 cursor-pointer"
                              title="删除记录"
                            >
                              <Trash2 className="w-3 h-3" />
                            </button>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                </div>
              )}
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
