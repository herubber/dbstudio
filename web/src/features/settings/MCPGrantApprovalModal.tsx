import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ClipboardPaste,
  Copy,
  KeyRound,
  Loader2,
  Plus,
  ShieldAlert,
  ShieldCheck,
  Sliders,
  Sparkles,
  Terminal,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type APITokenPolicy,
  type ConnAccessPolicy,
  type GrantTargetTokenSnapshot,
} from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useAuthStore } from '@/features/auth/AuthGate';
import {
  ATOMIC_SCOPES,
  estimateExposedMCPTools,
  evaluateGrantHighRisks,
  matchGrantConnHints,
  parseLocalGrantJSON,
  type GrantConnHintInput,
  type TokenScopeKey,
} from './mcpPatShared';

interface GrantApprovalDraft {
  source: 'remote' | 'paste';
  requestId: string | null;
  status?: 'active' | 'expired';
  intent?: 'new' | 'upgrade' | 'renew';
  targetToken?: GrantTargetTokenSnapshot | null;
  name: string;
  agentName?: string;
  reason: string;
  preset?: string;
  requesterIP?: string;
  expiresInSeconds?: number;
  expiresAtMs?: number;
  warnings: string[];
  scopes: TokenScopeKey[];
  defaultAccess: 'denied' | 'read_only' | 'read_write';
  defaultMask: boolean;
  envRules: Record<string, ConnAccessPolicy>;
  connHints: GrantConnHintInput[];
  // 保留原令牌已有连接级策略（原地扩容时自动 Additive Merge 增量合并，不抹掉人类已配连接）
  inheritedConnPolicies?: Record<string, ConnAccessPolicy>;
  allowDestructive: boolean;
  ttlDays: number;
}

const SAMPLE_OFFLINE_JSON = `{
  "name": "AI 开发工作台令牌",
  "agent_name": "Claude Code",
  "reason": "分析开发库结构、维护 ER 图与验证迁移脚本",
  "scopes": ["db:read", "workspace:write", "schema:migrate", "ops:backup"],
  "default_access": "read_only",
  "default_mask": true,
  "env_rules": { "prod": { "level": "read_only", "mask_sensitive": true } },
  "conn_hints": [
    { "match": "app_dev", "level": "read_write", "mask_sensitive": false }
  ],
  "allow_destructive": false,
  "ttl_days": 30
}`;

/** 清除地址栏中的 ?grant= / ?open= 参数，防止用户刷新页面重复弹出审批框 */
function clearGrantQueryParamsFromURL() {
  if (typeof window === 'undefined') return;
  try {
    const url = new URL(window.location.href);
    let changed = false;
    if (url.searchParams.has('grant')) {
      url.searchParams.delete('grant');
      changed = true;
    }
    if (url.searchParams.get('open') === 'mcp-grant') {
      url.searchParams.delete('open');
      changed = true;
    }
    if (changed) {
      const next = url.pathname + (url.search ? url.search : '') + url.hash;
      window.history.replaceState({}, '', next);
    }
  } catch {
    // 忽略异常 URL 场景
  }
}

/** 独立 AI 令牌短链授权确认与离线 JSON 一键预填弹窗（人类最终审阅把关） */
export function MCPGrantApprovalModal() {
  const modalState = useWorkbenchStore((s) => s.mcpGrantModal);
  const closeModal = useWorkbenchStore((s) => s.closeMCPGrantModal);
  const openConnectionDialog = useWorkbenchStore((s) => s.openConnectionDialog);
  const queryClient = useQueryClient();

  const authStatus = useAuthStore((s) => s.status);
  const isAdmin = !authStatus.enabled || authStatus.user?.role === 'admin';

  const [pasteInput, setPasteInput] = useState('');
  const [pasteError, setPasteError] = useState('');
  const [draft, setDraft] = useState<GrantApprovalDraft | null>(null);
  const [showTweak, setShowTweak] = useState(false);

  // 每条 conn_hints 的人工指派态：conn_id | '__ignore__' | ''(未解决)
  const [hintBindings, setHintBindings] = useState<Record<number, string>>({});
  // 对高危风险项（R1~R3）的人工独立确认勾选项
  const [riskAcks, setRiskAcks] = useState<Record<string, boolean>>({});
  const [issuing, setIssuing] = useState(false);
  const [rejecting, setRejecting] = useState(false);
  const [issuedToken, setIssuedToken] = useState('');
  const [issuedTokenName, setIssuedTokenName] = useState('');
  // 当携带同归属人有效/仅过期未吊销 dbs_pat_ 申请扩容时，默认勾选「原地更新现有令牌（免重配热生效）」
  const [inPlaceMode, setInPlaceMode] = useState(true);
  const [updatedInPlaceInfo, setUpdatedInPlaceInfo] = useState<{
    id: string;
    name: string;
    tokenPrefix: string;
    scopes: string[];
  } | null>(null);

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections ?? [];
    },
    enabled: modalState.open,
  });

  const mcpInfoQuery = useQuery({
    queryKey: ['mcp-info'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/mcp/info');
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: modalState.open && isAdmin,
  });

  const remoteGrantQuery = useQuery({
    queryKey: ['mcp-grant-request', modalState.requestId],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/mcp/grant-requests/{request_id}', {
        params: { path: { request_id: modalState.requestId ?? '' } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: modalState.open && modalState.mode === 'grant' && Boolean(modalState.requestId),
    retry: false,
  });

  // 打开模式变化时重置局部状态
  useEffect(() => {
    if (!modalState.open) {
      setDraft(null);
      setPasteInput('');
      setPasteError('');
      setHintBindings({});
      setRiskAcks({});
      setShowTweak(false);
      setIssuedToken('');
      setIssuedTokenName('');
      setInPlaceMode(true);
      setUpdatedInPlaceInfo(null);
      return;
    }
    if (modalState.mode === 'paste') {
      setDraft(null);
      setPasteError('');
      setIssuedToken('');
      setUpdatedInPlaceInfo(null);
    }
  }, [modalState.open, modalState.mode, modalState.requestId]);

  // 远端申请单加载成功后填充审批草稿（支持 24h 过期墓碑摘要与同归属人原地扩容 Additive Merge）
  useEffect(() => {
    if (modalState.mode !== 'grant' || !remoteGrantQuery.data) return;
    const d = remoteGrantQuery.data;
    const reqScopes = (d.scopes ?? []).filter((s): s is TokenScopeKey =>
      ATOMIC_SCOPES.some((a) => a.key === s),
    );
    const targetTok = d.target_token ?? null;
    const canInPlace = Boolean(targetTok?.can_in_place_update && targetTok?.current_policy);
    setInPlaceMode(canInPlace);

    // 原地扩容模式：默认执行 Additive Merge（并集保留原令牌既有 Scopes、EnvRules 与 ConnPolicies，不抹掉人工已配连接）
    let mergedScopes: TokenScopeKey[] = reqScopes.length > 0 ? reqScopes : ['db:read'];
    let mergedEnvRules: Record<string, ConnAccessPolicy> = d.env_rules ? { ...d.env_rules } : {};
    let inheritedConnPolicies: Record<string, ConnAccessPolicy> | undefined;
    let initDestructive = Boolean(d.allow_destructive);
    let initName = d.name;

    if (canInPlace && targetTok?.current_policy) {
      const cur = targetTok.current_policy;
      const curScopes = (cur.scopes ?? []).filter((s): s is TokenScopeKey =>
        ATOMIC_SCOPES.some((a) => a.key === s),
      );
      mergedScopes = Array.from(new Set<TokenScopeKey>([...curScopes, ...mergedScopes]));
      mergedEnvRules = { ...(cur.env_rules ?? {}), ...mergedEnvRules };
      if (cur.conn_policies && Object.keys(cur.conn_policies).length > 0) {
        inheritedConnPolicies = { ...cur.conn_policies };
      }
      initDestructive = Boolean(cur.allow_destructive || d.allow_destructive);
      if (targetTok.name) {
        initName = targetTok.name;
      }
    }

    setDraft({
      source: 'remote',
      requestId: d.request_id,
      status: d.status === 'expired' ? 'expired' : 'active',
      intent: d.intent,
      targetToken: targetTok,
      name: initName,
      agentName: d.agent_name,
      reason: d.reason,
      preset: d.preset,
      requesterIP: d.requester_ip,
      expiresInSeconds: d.expires_in_seconds,
      expiresAtMs: d.expires_at_ms,
      warnings: d.warnings ?? [],
      scopes: mergedScopes,
      defaultAccess: d.default_access,
      defaultMask: Boolean(d.default_mask),
      envRules: mergedEnvRules,
      connHints: (d.conn_hints ?? []).map((h) => ({
        match: h.match,
        level: h.level,
        mask_sensitive: h.mask_sensitive,
      })),
      inheritedConnPolicies,
      allowDestructive: initDestructive,
      ttlDays: d.ttl_days || 30,
    });
    setRiskAcks({});
  }, [modalState.mode, remoteGrantQuery.data]);

  const connections = connsQuery.data ?? [];

  // 4 级确定性连接匹配（当 connections 更新如联动新建连接后自动重算！）
  const matchedHints = useMemo(() => {
    if (!draft) return [];
    return matchGrantConnHints(draft.connHints, connections);
  }, [draft, connections]);

  // 自动填充 Tier 1 / Tier 2 的预选绑定（保留用户已手动选定或已忽略的项）
  useEffect(() => {
    if (!draft || matchedHints.length === 0) return;
    setHintBindings((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const m of matchedHints) {
        const cur = next[m.index];
        // 若用户还没选，且 Tier 1/2 找到了唯一绑定目标，自动填上
        if (!cur && m.autoBoundConnId) {
          next[m.index] = m.autoBoundConnId;
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [draft, matchedHints]);

  // 基于当前绑定态计算最终 conn_policies 覆盖映射（原地扩容自动继承原连接策略并应用只读硬锁钳制）
  const effectiveConnOverrides = useMemo(() => {
    const out: Record<string, { level: 'inherit' | 'denied' | 'read_only' | 'read_write'; mask: boolean }> = {};
    if (!draft) return out;
    const useInPlace = Boolean(draft.targetToken?.can_in_place_update && inPlaceMode);
    if (useInPlace && draft.inheritedConnPolicies) {
      for (const [cid, pol] of Object.entries(draft.inheritedConnPolicies)) {
        out[cid] = { level: pol.level, mask: Boolean(pol.mask_sensitive) };
      }
    }
    for (const m of matchedHints) {
      const boundId = hintBindings[m.index];
      if (!boundId || boundId === '__ignore__') continue;
      const conn = connections.find((c) => c.conn_id === boundId);
      let lv = m.hint.level;
      if (conn?.read_only && lv === 'read_write') {
        lv = 'read_only';
      }
      const mask =
        typeof m.hint.mask_sensitive === 'boolean'
          ? m.hint.mask_sensitive
          : lv === 'read_only'
            ? true
            : draft.defaultMask;
      out[boundId] = { level: lv, mask };
    }
    return out;
  }, [draft, matchedHints, hintBindings, connections, inPlaceMode]);

  const unresolvedHintCount = useMemo(() => {
    if (!draft) return 0;
    let count = 0;
    for (const m of matchedHints) {
      const v = hintBindings[m.index];
      if (!v) count += 1;
    }
    return count;
  }, [draft, matchedHints, hintBindings]);

  const scopeSet = useMemo(() => new Set<TokenScopeKey>(draft?.scopes ?? []), [draft?.scopes]);

  const toolPreview = useMemo(() => {
    if (!draft) return null;
    return estimateExposedMCPTools(
      scopeSet,
      isAdmin,
      connections,
      draft.defaultAccess,
      draft.defaultMask,
      draft.envRules,
      effectiveConnOverrides,
    );
  }, [draft, scopeSet, isAdmin, connections, effectiveConnOverrides]);

  const highRisks = useMemo(() => {
    if (!draft) return [];
    return evaluateGrantHighRisks({
      allowDestructive: draft.allowDestructive,
      defaultAccess: draft.defaultAccess,
      envRules: draft.envRules,
      connOverrides: effectiveConnOverrides,
      connections,
    });
  }, [draft, effectiveConnOverrides, connections]);

  const unackedHighRisks = highRisks.filter((r) => !riskAcks[r.id]);

  // 签发成功后直接构造已自动填好新 Token 的 3 套开箱即用配置
  const readyConfigs = useMemo(() => {
    if (!issuedToken) return null;
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8520';
    const basePath = typeof window !== 'undefined'
      ? (window.location.pathname.replace(/\/+$/, '') || '')
      : '';
    const endpointPath = mcpInfoQuery.data?.http_endpoint || `${basePath}/mcp`;
    const fullURL = `${origin}${endpointPath}`;
    const hostname = typeof window !== 'undefined' ? window.location.hostname : '127.0.0.1';
    const isSelfSigned =
      typeof window !== 'undefined' &&
      window.location.protocol === 'https:' &&
      (hostname === 'localhost' || /^(\d{1,3}\.){3}\d{1,3}$/.test(hostname) || hostname.includes(':'));
    const exe = mcpInfoQuery.data?.executable_path || 'dbstudio';

    const claudeCmd = `claude mcp add --transport http dbstudio "${fullURL}" \\\n  --header "Authorization: Bearer ${issuedToken}"`;
    const httpJSON = JSON.stringify(
      {
        mcpServers: {
          dbstudio: {
            url: fullURL,
            headers: { Authorization: `Bearer ${issuedToken}` },
          },
        },
      },
      null,
      2,
    );
    const remoteArgs = ['mcp', '--remote', fullURL, '--token-env', 'DBSTUDIO_API_TOKEN'];
    if (isSelfSigned) remoteArgs.push('--insecure-skip-verify');
    const remoteJSON = JSON.stringify(
      {
        mcpServers: {
          dbstudio: {
            command: exe,
            args: remoteArgs,
            env: { DBSTUDIO_API_TOKEN: issuedToken },
          },
        },
      },
      null,
      2,
    );
    return { claudeCmd, httpJSON, remoteJSON };
  }, [issuedToken, mcpInfoQuery.data]);

  const handleClose = () => {
    clearGrantQueryParamsFromURL();
    closeModal();
  };

  const handleParsePasteJSON = () => {
    setPasteError('');
    try {
      const parsed = parseLocalGrantJSON(pasteInput);
      setDraft({
        source: 'paste',
        requestId: null,
        name: parsed.name,
        agentName: parsed.agent_name,
        reason: parsed.reason,
        preset: parsed.preset,
        warnings: parsed.warnings,
        scopes: parsed.scopes,
        defaultAccess: parsed.default_access,
        defaultMask: parsed.default_mask,
        envRules: parsed.env_rules,
        connHints: parsed.conn_hints,
        allowDestructive: parsed.allow_destructive,
        ttlDays: parsed.ttl_days,
      });
      setHintBindings({});
      setRiskAcks({});
    } catch (err) {
      setPasteError(err instanceof Error ? err.message : 'JSON 格式解析失败');
    }
  };

  const handleRejectRemote = async () => {
    if (!draft?.requestId || rejecting) {
      handleClose();
      return;
    }
    setRejecting(true);
    try {
      await apiClient.DELETE('/api/v1/mcp/grant-requests/{request_id}', {
        params: { path: { request_id: draft.requestId } },
      });
      toast.info('已拒绝并立即销毁该 AI 权限申请单');
      handleClose();
    } finally {
      setRejecting(false);
    }
  };

  const handleApproveAndIssue = async () => {
    if (!draft || issuing) return;
    if (draft.scopes.length === 0) {
      toast.warning('请至少保留 1 个原子权限 Scope');
      return;
    }
    if (unresolvedHintCount > 0) {
      toast.warning(`还有 ${unresolvedHintCount} 条连接匹配项未确认，请先绑定已有连接或点击忽略`);
      return;
    }
    if (unackedHighRisks.length > 0) {
      toast.warning('请先逐项勾选确认上方高危权限风险提示');
      return;
    }

    const connPolicies: Record<string, ConnAccessPolicy> = {};
    for (const [cid, ov] of Object.entries(effectiveConnOverrides)) {
      if (ov.level === 'inherit') continue;
      connPolicies[cid] = {
        level: ov.level,
        mask_sensitive: ov.mask,
      };
    }

    // 强制锁死 scope_mode = 'mcp_only'，绝不借外部预填开启 REST API 旁路
    const finalScopes = isAdmin
      ? draft.scopes
      : draft.scopes.filter((s) => s !== 'admin:connections');

    const policy: APITokenPolicy = {
      policy_version: 2,
      preset: draft.preset || 'custom',
      scope_mode: 'mcp_only',
      scopes: finalScopes,
      allow_destructive: draft.allowDestructive,
      allow_er_write: finalScopes.includes('workspace:write'),
      allow_conn_manage: isAdmin && finalScopes.includes('admin:connections'),
      default_access: draft.defaultAccess,
      default_mask: draft.defaultMask,
      env_rules: Object.keys(draft.envRules).length > 0 ? draft.envRules : undefined,
      conn_policies: Object.keys(connPolicies).length > 0 ? connPolicies : undefined,
    };

    const useInPlace = Boolean(
      draft.status !== 'expired' && draft.targetToken?.can_in_place_update && inPlaceMode && draft.targetToken?.id,
    );

    setIssuing(true);
    try {
      if (useInPlace && draft.targetToken?.id) {
        const { data, error } = await apiClient.PUT('/api/v1/auth/tokens/{token_id}', {
          params: { path: { token_id: draft.targetToken.id } },
          body: {
            name: draft.name.trim() || draft.targetToken.name,
            ttl_days: draft.ttlDays,
            never_expires: false,
            keep_expiry: false,
            policy,
            grant_request_id: draft.requestId || undefined,
          },
        });
        if (error || !data) {
          toast.error('原地更新令牌失败', extractApiError(error));
          return;
        }
        setUpdatedInPlaceInfo({
          id: data.id,
          name: data.name,
          tokenPrefix: data.token_prefix,
          scopes: data.policy.scopes ?? [],
        });
        clearGrantQueryParamsFromURL();
        await queryClient.invalidateQueries({ queryKey: ['policy-api-tokens'] });
        toast.success('原令牌权限已原地热生效，客户端无需更换配置');
        return;
      }

      const { data, error } = await apiClient.POST('/api/v1/auth/tokens', {
        body: {
          name: draft.name.trim() || 'AI Agent 访问令牌',
          ttl_days: draft.ttlDays,
          never_expires: false,
          policy,
          grant_request_id: draft.requestId || undefined,
        },
      });
      if (error || !data) {
        toast.error('签发令牌失败', extractApiError(error));
        return;
      }
      setIssuedToken(data.token);
      setIssuedTokenName(data.record.name);
      clearGrantQueryParamsFromURL();
      await queryClient.invalidateQueries({ queryKey: ['policy-api-tokens'] });
      toast.success('令牌已签发（明文仅在当前页面展示一次，请立即复制）');
    } finally {
      setIssuing(false);
    }
  };

  /** 将已过期墓碑摘要一键转为本地手动预填草稿（剥离过期 requestId，人类核对后即可签发） */
  const handleConvertExpiredToManual = () => {
    if (!draft) return;
    setDraft({
      ...draft,
      source: 'paste',
      requestId: null,
      status: 'active',
      expiresInSeconds: undefined,
      warnings: [
        ...draft.warnings.filter((w) => !w.includes('已从过期申请单摘要转入')),
        '已从过期申请单摘要转入本地手动预填模式，核对权限后点击底部按钮即可直接签发或原地更新',
      ],
    });
    toast.info('已转为手动预填模式，请核对权限后确认签发');
  };

  if (!modalState.open) return null;

  const isExpiredTombstone = draft?.status === 'expired';
  const canInPlaceUpdate = Boolean(draft?.targetToken?.can_in_place_update);
  const useInPlaceNow = Boolean(!isExpiredTombstone && canInPlaceUpdate && inPlaceMode);
  const prevScopesSet = new Set<string>(draft?.targetToken?.current_policy?.scopes ?? []);

  return (
    <Modal
      open={modalState.open}
      onOpenChange={(open) => {
        if (!open) handleClose();
      }}
      title={
        updatedInPlaceInfo
          ? '原令牌权限已原地热生效'
          : issuedToken
            ? '细粒度 MCP 令牌已签发'
            : isExpiredTombstone
              ? `该权限申请短链已过期：${draft?.name}`
              : draft
                ? useInPlaceNow
                  ? `原地扩容 / 续期令牌：${draft.name}`
                  : `审阅 AI 权限申请：${draft.name}`
                : '粘贴 AI 权限申请 JSON 一键预填'
      }
      description={
        updatedInPlaceInfo
          ? '新权限策略与有效期已立即生效，AI 客户端无需修改任何 Token 配置即可继续调用'
          : issuedToken
            ? '令牌明文仅展示这一次，服务端仅保存 SHA-256 哈希；可随时在「访问安全 → MCP 接入」一键吊销'
            : '由 AI Agent 协助预填最小权限清单，所有权限均需由您本人核对并最终点击确认签发'
      }
      widthClass="max-w-2xl"
    >
      <div className="space-y-3.5 text-xs">
        {/* 状态 1：远端短链加载中 */}
        {modalState.mode === 'grant' && remoteGrantQuery.isLoading && !draft && (
          <div className="py-12 flex flex-col items-center justify-center gap-2 text-[var(--text-secondary)]">
            <Loader2 className="w-5 h-5 animate-spin text-[var(--accent-primary)]" />
            <span>正在拉取 AI 权限申请单 ({modalState.requestId})...</span>
          </div>
        )}

        {/* 状态 2：远端短链不存在或已过期 */}
        {modalState.mode === 'grant' && remoteGrantQuery.isError && !draft && (
          <div className="p-4 rounded-lg border border-red-500/35 bg-red-500/10 space-y-3">
            <div className="flex items-start gap-2 text-red-300">
              <XCircle className="w-4 h-4 shrink-0 mt-0.5" />
              <div className="space-y-1">
                <div className="font-semibold">无法加载该权限申请单</div>
                <div className="text-[11px] text-red-200/90">
                  {extractApiError(remoteGrantQuery.error, '该短链申请单不存在、已超过 10 分钟有效期，或已被签发/拒绝消费')}
                </div>
              </div>
            </div>
            <div className="flex justify-end gap-2">
              <button
                type="button"
                onClick={handleClose}
                className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                关闭
              </button>
            </div>
          </div>
        )}

        {/* 状态 3：离线 JSON 粘贴入口 */}
        {modalState.mode === 'paste' && !draft && !issuedToken && (
          <div className="space-y-3">
            <div className="p-2.5 rounded-lg border border-sky-500/30 bg-sky-500/[0.07] text-[11px] text-[var(--text-secondary)] leading-relaxed">
              当 AI Agent 位于无法直连服务器的纯聊天环境时，可直接将 AI 给出的权限申请 JSON 代码块粘贴到下方，点击解析后自动勾选全部 Scope、环境护栏与连接匹配，您只需核对确认即可签发。
            </div>
            <textarea
              rows={10}
              value={pasteInput}
              onChange={(e) => {
                setPasteInput(e.target.value);
                setPasteError('');
              }}
              placeholder={SAMPLE_OFFLINE_JSON}
              className="w-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] leading-relaxed focus:outline-none focus:border-[var(--accent-primary)]"
            />
            {pasteError && (
              <div className="px-2.5 py-1.5 rounded bg-red-500/12 border border-red-500/35 text-red-300 text-[11px]">
                {pasteError}
              </div>
            )}
            <div className="flex items-center justify-between">
              <button
                type="button"
                onClick={() => setPasteInput(SAMPLE_OFFLINE_JSON)}
                className="text-[11px] text-sky-400 hover:underline cursor-pointer"
              >
                填入示例模板
              </button>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={handleClose}
                  className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  取消
                </button>
                <button
                  type="button"
                  disabled={!pasteInput.trim()}
                  onClick={handleParsePasteJSON}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] disabled:opacity-45 text-white font-medium cursor-pointer"
                >
                  <ClipboardPaste className="w-3.5 h-3.5" />
                  解析并进入审批确认
                </button>
              </div>
            </div>
          </div>
        )}

        {/* 状态 4：人类最终审批确认卡片（含过期墓碑只读摘要态与同归属人原地扩容 Diff 态） */}
        {draft && !issuedToken && !updatedInPlaceInfo && (
          <div className="space-y-3">
            {/* 过期墓碑提示条（24h 内仍展示摘要，并支持一键转手动预填） */}
            {isExpiredTombstone && (
              <div className="p-3 rounded-lg border border-amber-500/50 bg-amber-500/12 space-y-2">
                <div className="flex items-start gap-2 text-amber-200">
                  <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-400" />
                  <div className="space-y-1 flex-1 min-w-0">
                    <div className="font-semibold">
                      该审批短链已过期，不可直接消费签发（只读摘要为您保留 24 小时）
                    </div>
                    <div className="text-[11px] text-amber-200/85">
                      刚才 AI 申请了 {draft.scopes.length} 项 Scope（{draft.scopes.join(', ')}），您无需回去重催 Agent，可直接将下方摘要一键转为本地手动预填确认。
                    </div>
                  </div>
                </div>
                <div className="flex justify-end gap-2">
                  <button
                    type="button"
                    onClick={handleClose}
                    className="px-3 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    关闭
                  </button>
                  <button
                    type="button"
                    onClick={handleConvertExpiredToManual}
                    className="inline-flex items-center gap-1.5 px-3 py-1 rounded bg-amber-600 hover:bg-amber-500 text-white font-medium cursor-pointer"
                  >
                    <ClipboardPaste className="w-3.5 h-3.5" />
                    以此摘要预填手动签发
                  </button>
                </div>
              </div>
            )}

            {/* 原地扩容 / 续期目标令牌提示与前后策略 Diff */}
            {draft.targetToken && !isExpiredTombstone && (
              <div
                className={`p-3 rounded-lg border space-y-2 ${
                  canInPlaceUpdate
                    ? 'border-emerald-500/45 bg-emerald-500/[0.08]'
                    : 'border-amber-500/45 bg-amber-500/[0.08]'
                }`}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 font-semibold text-[var(--text-primary)]">
                    <ShieldCheck className="w-4 h-4 text-emerald-400 shrink-0" />
                    <span>
                      已识别现有令牌「{draft.targetToken.name}」
                      <code className="ml-1.5 text-[10.5px] font-mono-code text-[var(--text-secondary)]">
                        {draft.targetToken.token_prefix}
                      </code>
                    </span>
                    {draft.targetToken.expired && (
                      <span className="px-1.5 py-0.2 rounded bg-amber-500/20 text-amber-300 text-[10px]">
                        已到期·可一键续期
                      </span>
                    )}
                  </div>
                  {canInPlaceUpdate && (
                    <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden text-[10.5px]">
                      <button
                        type="button"
                        onClick={() => setInPlaceMode(true)}
                        className={`px-2 py-0.5 cursor-pointer ${
                          inPlaceMode
                            ? 'bg-emerald-600 text-white font-medium'
                            : 'bg-[var(--bg-surface)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        原地更新（免重配推荐）
                      </button>
                      <button
                        type="button"
                        onClick={() => setInPlaceMode(false)}
                        className={`px-2 py-0.5 cursor-pointer ${
                          !inPlaceMode
                            ? 'bg-sky-600 text-white font-medium'
                            : 'bg-[var(--bg-surface)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        签发全新令牌
                      </button>
                    </div>
                  )}
                </div>

                {!canInPlaceUpdate && draft.targetToken.in_place_denied_reason ? (
                  <div className="text-[11px] text-amber-200">{draft.targetToken.in_place_denied_reason}</div>
                ) : (
                  useInPlaceNow && (
                    <div className="text-[11px] text-emerald-200/90 space-y-1">
                      <div>
                        已自动执行<strong>增量合并（Additive Merge）</strong>：保留该令牌原有的{' '}
                        {Object.keys(draft.inheritedConnPolicies ?? {}).length} 条连接规则与既有权限，确认后原 Token 毫秒级热生效。
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 pt-0.5 text-[10.5px]">
                        <span className="text-[var(--text-muted)]">Scope 变更对比：</span>
                        {draft.scopes.map((sc) => {
                          const isNew = !prevScopesSet.has(sc);
                          return (
                            <span
                              key={sc}
                              className={`px-1.5 py-0.2 rounded font-mono-code border ${
                                isNew
                                  ? 'bg-emerald-500/20 border-emerald-400/60 text-emerald-200 font-semibold'
                                  : 'bg-[var(--bg-surface)] border-[var(--border-subtle)] text-[var(--text-muted)]'
                              }`}
                            >
                              {isNew ? `+ ${sc}` : `= ${sc}`}
                            </span>
                          );
                        })}
                      </div>
                    </div>
                  )
                )}
              </div>
            )}

            {/* 头部：申请主体、原因与来源 IP（防远程钓鱼一眼识别） */}
            <div className="p-3 rounded-lg border border-sky-500/35 bg-[var(--bg-canvas)] space-y-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  <KeyRound className="w-4 h-4 text-sky-400 shrink-0" />
                  <span className="font-semibold text-[var(--text-primary)] truncate">{draft.name}</span>
                  {draft.agentName && (
                    <span className="px-1.5 py-0.2 rounded bg-sky-500/18 text-sky-300 text-[10px] font-mono-code">
                      {draft.agentName}
                    </span>
                  )}
                  <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] text-[10px]">
                    仅限 /mcp · 有效期 {draft.ttlDays} 天
                  </span>
                </div>
                {toolPreview && (
                  <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-sky-500/15 border border-sky-400/40 text-sky-200 text-[10.5px] font-mono-code">
                    <Sparkles className="w-3 h-3 text-sky-400" />
                    预计暴露 {toolPreview.exposed}/{toolPreview.total} 工具
                  </span>
                )}
              </div>

              <div className="text-[11.5px] text-[var(--text-primary)] bg-[var(--bg-surface)] px-2.5 py-1.5 rounded border border-[var(--border-subtle)] leading-relaxed">
                <span className="text-[var(--text-muted)] mr-1">申请说明：</span>
                {draft.reason}
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 text-[10.5px] text-[var(--text-muted)]">
                <span>
                  {draft.requesterIP ? (
                    <>
                      申请来源 IP：<code className="font-mono-code text-[var(--text-secondary)]">{draft.requesterIP}</code>
                      {draft.requestId ? ` · 申请单 ${draft.requestId}` : ''}
                    </>
                  ) : (
                    '来源：本地离线 JSON 预填（无网络请求）'
                  )}
                </span>
                {draft.expiresInSeconds !== undefined && draft.expiresInSeconds > 0 && (
                  <span>该短链剩余有效约 {Math.max(1, Math.ceil(draft.expiresInSeconds / 60))} 分钟</span>
                )}
              </div>
            </div>

            {/* 服务端归一化警告（如被忽略的未知 Scope） */}
            {draft.warnings.length > 0 && (
              <div className="p-2.5 rounded-lg border border-amber-500/40 bg-amber-500/10 text-[11px] text-amber-200 space-y-0.5">
                {draft.warnings.map((w, i) => (
                  <div key={i} className="flex items-center gap-1.5">
                    <AlertTriangle className="w-3.5 h-3.5 shrink-0 text-amber-400" />
                    <span>{w}</span>
                  </div>
                ))}
              </div>
            )}

            {/* 白话中文权限摘要 */}
            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
              <div className="flex items-center justify-between">
                <span className="font-semibold text-[var(--text-secondary)]">本次将授予的能力摘要</span>
                <button
                  type="button"
                  onClick={() => setShowTweak((v) => !v)}
                  className="inline-flex items-center gap-1 text-[11px] text-sky-400 hover:text-sky-300 cursor-pointer"
                >
                  <Sliders className="w-3 h-3" />
                  <span>微调名称 / Scope / 有效期</span>
                  {showTweak ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                </button>
              </div>

              <div className="flex flex-wrap gap-1.5">
                {ATOMIC_SCOPES.filter((sc) => scopeSet.has(sc.key)).map((sc) => (
                  <span
                    key={sc.key}
                    className={`inline-flex items-center gap-1 px-2 py-0.5 rounded-md border text-[11px] ${
                      sc.risk === 'high'
                        ? 'bg-amber-500/15 border-amber-400/50 text-amber-200'
                        : 'bg-emerald-500/12 border-emerald-500/40 text-emerald-300'
                    }`}
                    title={sc.desc}
                  >
                    <CheckCircle2 className="w-3 h-3 shrink-0" />
                    {sc.shortLabel}
                    <code className="text-[9.5px] opacity-75">({sc.key})</code>
                  </span>
                ))}
              </div>

              <div className="flex flex-wrap items-center gap-3 pt-1 text-[11px] text-[var(--text-secondary)]">
                <span>
                  未指定连接默认：
                  <strong className="text-[var(--text-primary)] ml-1">
                    {draft.defaultAccess === 'denied'
                      ? '禁止访问 (denied)'
                      : draft.defaultAccess === 'read_write'
                        ? '可读写 (read_write)'
                        : '仅只读 (read_only)'}
                  </strong>
                  {draft.defaultAccess !== 'denied' && (
                    <span className="ml-1 text-[var(--text-muted)]">
                      ({draft.defaultMask ? '自动脱敏' : '明文可见'})
                    </span>
                  )}
                </span>
                <span>
                  硬件破坏锁：
                  <strong className={draft.allowDestructive ? 'text-red-400 ml-1' : 'text-emerald-400 ml-1'}>
                    {draft.allowDestructive ? '已请求解锁（高危）' : '已锁死（禁 DROP/TRUNCATE/删表删列）'}
                  </strong>
                </span>
              </div>

              {Object.keys(draft.envRules).length > 0 && (
                <div className="flex flex-wrap items-center gap-1.5 pt-0.5 text-[10.5px]">
                  <span className="text-[var(--text-muted)]">按环境规则：</span>
                  {Object.entries(draft.envRules).map(([env, r]) => (
                    <span
                      key={env}
                      className={`px-1.5 py-0.5 rounded border font-mono-code ${
                        env === 'prod' && (r.level === 'read_write' || !r.mask_sensitive)
                          ? 'bg-red-500/18 border-red-400/55 text-red-200'
                          : 'bg-[var(--bg-surface)] border-[var(--border-subtle)] text-[var(--text-secondary)]'
                      }`}
                    >
                      {env}: {r.level}
                      {r.level !== 'denied' ? (r.mask_sensitive ? '+脱敏' : '+明文') : ''}
                    </span>
                  ))}
                </div>
              )}

              {/* 可折叠微调区 */}
              {showTweak && (
                <div className="mt-2 pt-2.5 border-t border-[var(--border-subtle)] space-y-2.5">
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
                    <input
                      value={draft.name}
                      onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                      placeholder="令牌名称"
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                    />
                    <select
                      value={draft.defaultAccess}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          defaultAccess: e.target.value as 'denied' | 'read_only' | 'read_write',
                        })
                      }
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                    >
                      <option value="read_only">默认连接：只读</option>
                      <option value="denied">默认连接：禁止（白名单）</option>
                      <option value="read_write">默认连接：读写（高危）</option>
                    </select>
                    <select
                      value={draft.ttlDays}
                      onChange={(e) => setDraft({ ...draft, ttlDays: Number(e.target.value) })}
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                    >
                      <option value={7}>有效期 7 天</option>
                      <option value={30}>有效期 30 天</option>
                      <option value={90}>有效期 90 天</option>
                      <option value={365}>有效期 365 天</option>
                    </select>
                  </div>

                  <div className="flex flex-wrap items-center gap-3 text-[11px]">
                    <label className="inline-flex items-center gap-1.5 cursor-pointer">
                      <input
                        type="checkbox"
                        checked={draft.defaultMask}
                        onChange={(e) => setDraft({ ...draft, defaultMask: e.target.checked })}
                      />
                      <span>默认自动脱敏</span>
                    </label>
                    <label className="inline-flex items-center gap-1.5 cursor-pointer text-red-300">
                      <input
                        type="checkbox"
                        checked={draft.allowDestructive}
                        onChange={(e) => setDraft({ ...draft, allowDestructive: e.target.checked })}
                      />
                      <span>解锁硬件破坏锁 (allow_destructive)</span>
                    </label>
                  </div>

                  <div className="grid grid-cols-1 md:grid-cols-2 gap-1.5">
                    {ATOMIC_SCOPES.map((sc) => {
                      const checked = scopeSet.has(sc.key);
                      const disabled = sc.key === 'admin:connections' && !isAdmin;
                      return (
                        <label
                          key={sc.key}
                          className={`p-1.5 rounded border flex items-start gap-2 cursor-pointer ${
                            checked
                              ? 'border-sky-500/45 bg-sky-500/[0.08]'
                              : 'border-[var(--border-subtle)]/60'
                          } ${disabled ? 'opacity-45 cursor-not-allowed' : ''}`}
                        >
                          <input
                            type="checkbox"
                            checked={checked}
                            disabled={disabled}
                            onChange={() => {
                              const next = checked
                                ? draft.scopes.filter((s) => s !== sc.key)
                                : [...draft.scopes, sc.key];
                              setDraft({ ...draft, scopes: next });
                            }}
                            className="mt-0.5"
                          />
                          <div className="min-w-0">
                            <div className="text-[11px] font-medium">{sc.label}</div>
                            <div className="text-[10px] text-[var(--text-muted)]">{sc.desc}</div>
                          </div>
                        </label>
                      );
                    })}
                  </div>
                </div>
              )}
            </div>

            {/* 4 级确定性连接匹配区 */}
            {matchedHints.length > 0 && (
              <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="flex items-center justify-between">
                  <span className="font-semibold text-[var(--text-secondary)]">
                    指定连接权限匹配结果（{matchedHints.length} 项）
                  </span>
                  <button
                    type="button"
                    onClick={() => openConnectionDialog(null)}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] text-sky-400 cursor-pointer"
                  >
                    <Plus className="w-3 h-3" /> 新建连接
                  </button>
                </div>

                <div className="space-y-1.5 max-h-44 overflow-y-auto">
                  {matchedHints.map((m) => {
                    const boundVal = hintBindings[m.index] ?? '';
                    const isIgnored = boundVal === '__ignore__';
                    const boundConn = !isIgnored && boundVal
                      ? connections.find((c) => c.conn_id === boundVal)
                      : undefined;
                    const candidateIds = new Set(m.candidates.map((c) => c.conn_id));
                    const orderedConns = [
                      ...m.candidates,
                      ...connections.filter((c) => !candidateIds.has(c.conn_id)),
                    ];
                    const effectiveLevel =
                      boundConn?.read_only && m.hint.level === 'read_write'
                        ? 'read_only'
                        : m.hint.level;

                    return (
                      <div
                        key={m.index}
                        className={`p-2 rounded border space-y-1.5 text-[11px] ${
                          isIgnored
                            ? 'border-[var(--border-subtle)]/50 bg-[var(--bg-surface)]/40 opacity-65'
                            : boundConn
                              ? m.tier === 'exact'
                                ? 'border-emerald-500/35 bg-emerald-500/[0.05]'
                                : 'border-amber-500/40 bg-amber-500/[0.06]'
                              : 'border-amber-500/55 bg-amber-500/10'
                        }`}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex items-center gap-1.5 min-w-0">
                            <span className="text-[var(--text-muted)]">AI 申请:</span>
                            <code className="font-mono-code font-semibold text-[var(--text-primary)]">
                              {m.hint.match}
                            </code>
                            <span className="px-1.5 py-0.1 rounded bg-[var(--bg-elevated)] font-mono-code text-[10px]">
                              {effectiveLevel}
                              {effectiveLevel !== 'denied'
                                ? (m.hint.mask_sensitive ?? (effectiveLevel === 'read_only' ? true : draft.defaultMask))
                                  ? '+脱敏'
                                  : '+明文'
                                : ''}
                            </span>
                          </div>

                          <div className="flex items-center gap-1.5 shrink-0">
                            <select
                              value={boundVal}
                              onChange={(e) =>
                                setHintBindings((prev) => ({ ...prev, [m.index]: e.target.value }))
                              }
                              className="max-w-[230px] px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10.5px]"
                            >
                              <option value="">-- 请选择真实连接 --</option>
                              {orderedConns.map((c) => (
                                <option key={c.conn_id} value={c.conn_id}>
                                  {candidateIds.has(c.conn_id) ? '★ ' : ''}
                                  {c.name} ({c.driver}
                                  {c.database ? `/${c.database}` : ''}
                                  {c.env_tag ? ` · ${c.env_tag}` : ''}
                                  {c.read_only ? ' · 只读硬锁' : ''})
                                </option>
                              ))}
                              <option value="__ignore__">忽略此项（不单独赋权）</option>
                            </select>
                          </div>
                        </div>

                        <div className="text-[10.5px] text-[var(--text-secondary)]">
                          {isIgnored
                            ? '已选择忽略该连接提示（将按默认/环境规则处理）'
                            : boundConn
                              ? boundConn.read_only && m.hint.level === 'read_write'
                                ? `已绑定「${boundConn.name}」，但该连接开启了只读硬锁，实际将强制钳制为 read_only`
                                : `已绑定连接「${boundConn.name}」(${boundConn.driver}${boundConn.database ? ` / ${boundConn.database}` : ''})`
                              : m.message}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}

            {/* 高危项红色独立二次确认栏（R1~R3 强制不静默代勾） */}
            {highRisks.length > 0 && (
              <div className="p-3 rounded-lg border border-red-500/55 bg-red-500/12 space-y-2">
                <div className="flex items-center gap-1.5 font-semibold text-red-300">
                  <ShieldAlert className="w-4 h-4 shrink-0" />
                  检测到 {highRisks.length} 项高危权限偏离，请逐项人工勾选确认后方可签发：
                </div>
                <div className="space-y-1.5">
                  {highRisks.map((rk) => (
                    <label
                      key={rk.id}
                      className="flex items-start gap-2 p-2 rounded border border-red-500/35 bg-[var(--bg-canvas)]/70 cursor-pointer"
                    >
                      <input
                        type="checkbox"
                        checked={Boolean(riskAcks[rk.id])}
                        onChange={(e) =>
                          setRiskAcks((prev) => ({ ...prev, [rk.id]: e.target.checked }))
                        }
                        className="mt-0.5"
                      />
                      <div className="min-w-0">
                        <div className="font-medium text-red-200 text-[11px]">
                          我已知晓并确认风险：{rk.title}
                        </div>
                        <div className="text-[10.5px] text-red-200/80">{rk.detail}</div>
                      </div>
                    </label>
                  ))}
                </div>
              </div>
            )}

            {/* 底部审批操作栏（过期只读态隐藏提交按钮，由顶部提示栏一键转手动预填） */}
            {!isExpiredTombstone && (
              <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-[var(--border-subtle)]">
                <button
                  type="button"
                  disabled={rejecting || issuing}
                  onClick={() => void handleRejectRemote()}
                  className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-red-500/10 hover:border-red-500/40 hover:text-red-300 cursor-pointer"
                >
                  {draft.requestId ? (rejecting ? '处理中...' : '拒绝并销毁申请单') : '取消'}
                </button>

                <button
                  type="button"
                  disabled={issuing || unresolvedHintCount > 0 || unackedHighRisks.length > 0 || draft.scopes.length === 0}
                  onClick={() => void handleApproveAndIssue()}
                  className={`inline-flex items-center gap-1.5 px-4 py-1.5 rounded font-medium text-white disabled:opacity-45 cursor-pointer ${
                    highRisks.length > 0
                      ? 'bg-red-600 hover:bg-red-500'
                      : useInPlaceNow
                        ? 'bg-emerald-600 hover:bg-emerald-500'
                        : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
                  }`}
                >
                  {issuing ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <ShieldCheck className="w-3.5 h-3.5" />}
                  {issuing
                    ? useInPlaceNow
                      ? '正在热更新...'
                      : '签发中...'
                    : unresolvedHintCount > 0
                      ? `请先确认 ${unresolvedHintCount} 项连接匹配`
                      : unackedHighRisks.length > 0
                        ? `请先勾选确认 ${unackedHighRisks.length} 项高危风险`
                        : useInPlaceNow
                          ? highRisks.length > 0
                            ? '高危确认并原地更新现有令牌'
                            : '确认原地更新现有令牌（免重配）'
                          : highRisks.length > 0
                            ? '高危确认并签发新令牌'
                            : '确认签发令牌'}
                </button>
              </div>
            )}
          </div>
        )}

        {/* 状态 4.5：原地扩容 / 续期成功（免换客户端配置） */}
        {updatedInPlaceInfo && (
          <div className="space-y-3">
            <div className="p-3.5 rounded-lg border border-emerald-500/45 bg-emerald-500/12 space-y-2">
              <div className="flex items-center gap-1.5 font-semibold text-emerald-300">
                <CheckCircle2 className="w-4 h-4 shrink-0" />
                令牌「{updatedInPlaceInfo.name}」({updatedInPlaceInfo.tokenPrefix}) 已原地完成热更新！
              </div>
              <div className="text-[11.5px] text-[var(--text-primary)] leading-relaxed">
                新权限策略与有效期已立即生效。您<strong>无需修改客户端的 MCP 配置或重新粘贴 Token</strong>，直接回到 AI 对话继续执行即可。
              </div>
              <div className="flex flex-wrap gap-1.5 pt-1">
                {updatedInPlaceInfo.scopes.map((sc) => (
                  <span
                    key={sc}
                    className="px-2 py-0.5 rounded bg-emerald-500/18 border border-emerald-500/40 text-emerald-200 font-mono-code text-[10.5px]"
                  >
                    {sc}
                  </span>
                ))}
              </div>
            </div>
            <div className="flex justify-end">
              <button
                type="button"
                onClick={handleClose}
                className="px-4 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                完成并关闭
              </button>
            </div>
          </div>
        )}

        {/* 状态 5：签发成功，一次性复制 Token 或已嵌好 Token 的开箱即用配置 */}
        {issuedToken && readyConfigs && (
          <div className="space-y-3">
            <div className="p-3 rounded-lg border border-emerald-500/45 bg-emerald-500/12 space-y-2">
              <div className="flex items-center gap-1.5 font-semibold text-emerald-300">
                <CheckCircle2 className="w-4 h-4 shrink-0" />
                已为「{issuedTokenName}」签发细粒度 MCP 令牌（明文仅展示这一次）：
              </div>
              <div className="flex items-center gap-2">
                <input
                  readOnly
                  value={issuedToken}
                  className="flex-1 px-2.5 py-1.5 rounded border border-emerald-500/40 bg-[var(--bg-input)] font-mono-code text-[11px] text-emerald-200"
                />
                <button
                  type="button"
                  onClick={() => {
                    void safeCopyText(issuedToken);
                    toast.success('已复制 dbs_pat_ 令牌');
                  }}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-emerald-600 hover:bg-emerald-500 text-white font-medium cursor-pointer shrink-0"
                >
                  <Copy className="w-3.5 h-3.5" /> 复制令牌
                </button>
              </div>
            </div>

            <div className="space-y-2">
              <div className="text-[11px] font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                <Terminal className="w-3.5 h-3.5 text-sky-400" />
                或者直接复制下方已自动填入令牌的配置（避免把明文粘贴进聊天记录）：
              </div>

              <div className="grid grid-cols-1 gap-2">
                <div className="relative">
                  <div className="text-[10.5px] text-[var(--text-muted)] mb-1">1. Claude Code CLI 一键接入</div>
                  <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[10.5px] overflow-x-auto">
                    {readyConfigs.claudeCmd}
                  </pre>
                  <button
                    type="button"
                    onClick={() => {
                      void safeCopyText(readyConfigs.claudeCmd);
                      toast.success('已复制 Claude Code 接入命令');
                    }}
                    className="absolute top-6 right-2 inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] cursor-pointer"
                  >
                    <Copy className="w-3 h-3" /> 复制
                  </button>
                </div>

                <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                  <div className="relative">
                    <div className="text-[10.5px] text-[var(--text-muted)] mb-1">2. Streamable HTTP (.mcp.json)</div>
                    <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[10px] overflow-x-auto">
                      {readyConfigs.httpJSON}
                    </pre>
                    <button
                      type="button"
                      onClick={() => {
                        void safeCopyText(readyConfigs.httpJSON);
                        toast.success('已复制 HTTP MCP 配置');
                      }}
                      className="absolute top-6 right-2 inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
                    >
                      <Copy className="w-2.5 h-2.5" /> 复制
                    </button>
                  </div>

                  <div className="relative">
                    <div className="text-[10.5px] text-[var(--text-muted)] mb-1">3. 本地无锁代理 (--remote)</div>
                    <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-[10px] overflow-x-auto">
                      {readyConfigs.remoteJSON}
                    </pre>
                    <button
                      type="button"
                      onClick={() => {
                        void safeCopyText(readyConfigs.remoteJSON);
                        toast.success('已复制 --remote 代理配置');
                      }}
                      className="absolute top-6 right-2 inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
                    >
                      <Copy className="w-2.5 h-2.5" /> 复制
                    </button>
                  </div>
                </div>
              </div>
            </div>

            <div className="flex justify-end pt-1">
              <button
                type="button"
                onClick={handleClose}
                className="px-4 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                完成并关闭
              </button>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
