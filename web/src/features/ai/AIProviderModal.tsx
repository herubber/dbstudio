import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  CheckCircle2,
  Cpu,
  KeyRound,
  Loader2,
  Plus,
  ShieldCheck,
  Star,
  Terminal,
  Trash2,
  XCircle,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type AIProviderProfile,
  type AgyCLIStatus,
  type ProviderTestResult,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';

interface VendorPreset {
  label: string;
  vendor: AIProviderProfile['vendor'];
  baseURL: string;
  model: string;
  needKey: boolean;
}

const VENDOR_PRESETS: VendorPreset[] = [
  { label: 'DeepSeek', vendor: 'openai_compatible', baseURL: 'https://api.deepseek.com/v1', model: 'deepseek-chat', needKey: true },
  { label: '通义千问 (DashScope)', vendor: 'openai_compatible', baseURL: 'https://dashscope.aliyuncs.com/compatible-mode/v1', model: 'qwen-plus', needKey: true },
  { label: '豆包火山方舟 (Ark)', vendor: 'openai_compatible', baseURL: 'https://ark.cn-beijing.volces.com/api/v3', model: 'doubao-seed-1-6', needKey: true },
  { label: 'OpenAI', vendor: 'openai_compatible', baseURL: 'https://api.openai.com/v1', model: 'gpt-4o-mini', needKey: true },
  { label: '内网 Ollama', vendor: 'ollama', baseURL: 'http://127.0.0.1:11434/v1', model: 'qwen2.5-coder:14b', needKey: false },
  { label: '内网 vLLM / OneAPI', vendor: 'openai_compatible', baseURL: 'http://127.0.0.1:8000/v1', model: 'Qwen2.5-Coder-32B', needKey: false },
  { label: 'Anthropic Claude', vendor: 'anthropic', baseURL: 'https://api.anthropic.com', model: 'claude-3-7-sonnet-latest', needKey: true },
  { label: 'Google Gemini', vendor: 'gemini', baseURL: 'https://generativelanguage.googleapis.com/v1beta', model: 'gemini-2.5-flash', needKey: true },
  { label: 'Antigravity CLI (本机订阅)', vendor: 'antigravity_cli', baseURL: '', model: '', needKey: false },
];

/** 多供应商与内网大模型管理弹窗（API Key AES-256-GCM 加密存储 + 隐私脱敏分级 + 一键连通测试） */
export function AIProviderModal() {
  const open = useWorkbenchStore((s) => s.aiProviderModalOpen);
  const setOpen = useWorkbenchStore((s) => s.setAIProviderModalOpen);
  const queryClient = useQueryClient();

  const [editing, setEditing] = useState<Partial<AIProviderProfile> | null>(null);
  const [testing, setTesting] = useState(false);
  const [testRes, setTestRes] = useState<ProviderTestResult | null>(null);
  const [agyStatus, setAgyStatus] = useState<AgyCLIStatus | null>(null);
  const [checkingAgy, setCheckingAgy] = useState(false);
  const [saving, setSaving] = useState(false);

  const providersQuery = useQuery({
    queryKey: ['ai-providers'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/ai/providers');
      if (error || !data) throw new Error(extractApiError(error));
      return data.providers;
    },
    enabled: open,
  });

  const applyPreset = (p: VendorPreset) => {
    setTestRes(null);
    setAgyStatus(null);
    setEditing({
      name: p.label,
      vendor: p.vendor,
      base_url: p.baseURL,
      model: p.model,
      api_key: '',
      privacy_mode: 'schema_only',
      temperature: 0.2,
      max_tokens: 2048,
      timeout_sec: p.vendor === 'antigravity_cli' ? 90 : 60,
      is_default: (providersQuery.data?.length ?? 0) === 0,
    });
  };

  const handleCheckAgy = async () => {
    setCheckingAgy(true);
    try {
      const { data, error } = await apiClient.GET('/api/v1/ai/agy/status', {
        params: {
          query: editing?.base_url?.trim() ? { bin_path: editing.base_url.trim() } : {},
        },
      });
      if (error || !data) {
        toast.error('检测 Antigravity CLI 失败', extractApiError(error));
        return;
      }
      setAgyStatus(data);
    } finally {
      setCheckingAgy(false);
    }
  };

  const handleTest = async () => {
    const isAgy = editing?.vendor === 'antigravity_cli';
    if (!isAgy && (!editing?.base_url || !editing?.model)) {
      toast.warning('请先填写 Base URL 与模型名称');
      return;
    }
    setTesting(true);
    setTestRes(null);
    try {
      const { data, error } = await apiClient.POST('/api/v1/ai/providers/test', {
        body: {
          id: editing?.id || undefined,
          name: editing?.name || '测试配置',
          vendor: (editing?.vendor ?? 'openai_compatible') as AIProviderProfile['vendor'],
          base_url: editing?.base_url ?? '',
          model: editing?.model ?? '',
          api_key: editing?.api_key || undefined,
          privacy_mode: (editing?.privacy_mode ?? 'schema_only') as AIProviderProfile['privacy_mode'],
          is_default: Boolean(editing?.is_default),
        },
      });
      if (error || !data) {
        toast.error('测试失败', extractApiError(error));
        return;
      }
      setTestRes(data);
    } finally {
      setTesting(false);
    }
  };

  const handleSave = async () => {
    const isAgy = editing?.vendor === 'antigravity_cli';
    if (!editing?.name?.trim() || (!isAgy && (!editing.base_url?.trim() || !editing.model?.trim()))) {
      toast.warning(isAgy ? '请填写配置名称' : '请填写配置名称、Base URL 与模型名');
      return;
    }
    setSaving(true);
    try {
      const { error } = await apiClient.POST('/api/v1/ai/providers', {
        body: {
          id: editing.id || undefined,
          name: editing.name.trim(),
          vendor: (editing.vendor ?? 'openai_compatible') as AIProviderProfile['vendor'],
          base_url: (editing.base_url ?? '').trim(),
          model: (editing.model ?? '').trim(),
          api_key: isAgy ? undefined : editing.api_key || undefined,
          privacy_mode: (editing.privacy_mode ?? 'schema_only') as AIProviderProfile['privacy_mode'],
          temperature: editing.temperature ?? 0.2,
          max_tokens: editing.max_tokens ?? 2048,
          timeout_sec: editing.timeout_sec ?? (isAgy ? 90 : 60),
          is_default: Boolean(editing.is_default),
        },
      });
      if (error) {
        toast.error('保存 AI 配置失败', extractApiError(error));
        return;
      }
      toast.success('已加密保存 AI 模型配置');
      setEditing(null);
      setTestRes(null);
      await queryClient.invalidateQueries({ queryKey: ['ai-providers'] });
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (p: AIProviderProfile) => {
    if (!p.id) return;
    const ok = await confirmAction({
      title: '删除 AI 供应商',
      message: `确认删除配置「${p.name}」？`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    await apiClient.DELETE('/api/v1/ai/providers/{provider_id}', {
      params: { path: { provider_id: p.id } },
    });
    await queryClient.invalidateQueries({ queryKey: ['ai-providers'] });
    toast.info('已删除 AI 供应商配置');
  };

  return (
    <Modal
      open={open}
      onOpenChange={setOpen}
      title="AI 模型供应商与隐私脱敏配置"
      description="支持公有云与内网离线模型（Ollama / vLLM），API Key 采用 AES-256-GCM 加密存盘，绝不明文落盘或回传前端"
      widthClass="max-w-3xl"
    >
      <div className="space-y-4 text-xs">
        {/* 快速模板栏 */}
        <div className="space-y-1.5">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-medium text-[var(--text-secondary)]">一键填充主流 / 内网供应商预设</span>
            <button
              type="button"
              onClick={() =>
                applyPreset(VENDOR_PRESETS[0]!)
              }
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[11px] cursor-pointer"
            >
              <Plus className="w-3 h-3" /> 新建配置
            </button>
          </div>
          <div className="flex flex-wrap gap-1.5">
            {VENDOR_PRESETS.map((p) => (
              <button
                key={p.label}
                type="button"
                onClick={() => applyPreset(p)}
                className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
              >
                {p.label}
              </button>
            ))}
          </div>
        </div>

        {/* 编辑 / 新增表单 */}
        {editing && (
          <div className="p-3.5 rounded-lg border border-[var(--accent-primary)]/60 bg-[var(--bg-canvas)] space-y-3">
            <div className="grid grid-cols-3 gap-2.5">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">配置名称 *</span>
                <input
                  aria-label="AI 配置名称"
                  value={editing.name ?? ''}
                  onChange={(e) => setEditing({ ...editing, name: e.target.value })}
                  placeholder="例如：内网 Qwen-Coder"
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">协议类型</span>
                <select
                  value={editing.vendor ?? 'openai_compatible'}
                  onChange={(e) => setEditing({ ...editing, vendor: e.target.value as AIProviderProfile['vendor'] })}
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  <option value="openai_compatible">OpenAI 兼容 (DeepSeek/Qwen/Ark/vLLM)</option>
                  <option value="ollama">本地 / 内网 Ollama</option>
                  <option value="anthropic">Anthropic Claude</option>
                  <option value="gemini">Google Gemini</option>
                  <option value="antigravity_cli">Antigravity CLI（本机订阅，免 API Key）</option>
                </select>
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">
                  {editing.vendor === 'antigravity_cli' ? '模型名（留空用订阅默认）' : '模型名 (Model) *'}
                </span>
                <input
                  aria-label="模型名称"
                  value={editing.model ?? ''}
                  onChange={(e) => setEditing({ ...editing, model: e.target.value })}
                  placeholder={editing.vendor === 'antigravity_cli' ? '留空沿用 agy 默认订阅模型' : '如 deepseek-chat / qwen2.5-coder'}
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
              </label>
            </div>

            {editing.vendor === 'antigravity_cli' ? (
              <div className="space-y-2">
                <div className="flex items-end gap-2">
                  <label className="flex-1 space-y-1">
                    <span className="text-[var(--text-secondary)] flex items-center gap-1">
                      <Terminal className="w-3 h-3" /> agy 可执行路径（留空自动从宿主机 PATH 查找）
                    </span>
                    <input
                      aria-label="agy 可执行路径"
                      value={editing.base_url ?? ''}
                      onChange={(e) => setEditing({ ...editing, base_url: e.target.value })}
                      placeholder="留空自动查找 agy，或填写 /usr/local/bin/agy"
                      className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                    />
                  </label>
                  <button
                    type="button"
                    disabled={checkingAgy}
                    onClick={() => void handleCheckAgy()}
                    className="px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer shrink-0"
                  >
                    {checkingAgy ? '检测中...' : '检测本机 agy'}
                  </button>
                </div>
                {agyStatus && (
                  <div
                    className={`p-2 rounded border text-[11px] ${
                      agyStatus.installed
                        ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
                        : 'border-amber-500/40 bg-amber-500/10 text-amber-300'
                    }`}
                  >
                    <div className="font-medium">
                      {agyStatus.installed ? `已检测到：${agyStatus.resolved_path}` : '未检测到 agy 命令'}
                      {agyStatus.version ? ` (${agyStatus.version})` : ''}
                    </div>
                    {agyStatus.hint && <div className="mt-0.5 opacity-90">{agyStatus.hint}</div>}
                  </div>
                )}
              </div>
            ) : (
              <div className="grid grid-cols-2 gap-2.5">
                <label className="space-y-1">
                  <span className="text-[var(--text-secondary)]">Base URL *</span>
                  <input
                    aria-label="AI Base URL"
                    value={editing.base_url ?? ''}
                    onChange={(e) => setEditing({ ...editing, base_url: e.target.value })}
                    placeholder="https://api.openai.com/v1"
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                  />
                </label>
                <label className="space-y-1">
                  <span className="text-[var(--text-secondary)] flex items-center gap-1">
                    <KeyRound className="w-3 h-3" /> API Key（内网 Ollama 可留空；编辑留空保持原密钥）
                  </span>
                  <input
                    aria-label="AI API Key"
                    type="password"
                    value={editing.api_key ?? ''}
                    onChange={(e) => setEditing({ ...editing, api_key: e.target.value })}
                    placeholder={editing.has_api_key ? `已加密保存 (${editing.api_key_masked})` : 'sk-...'}
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                  />
                </label>
              </div>
            )}

            <div className="grid grid-cols-3 gap-2.5 items-center">
              <label className="space-y-1 col-span-2">
                <span className="text-[var(--text-secondary)] flex items-center gap-1">
                  <ShieldCheck className="w-3.5 h-3.5 text-emerald-400" /> 数据隐私脱敏策略
                </span>
                <select
                  value={editing.privacy_mode ?? 'schema_only'}
                  onChange={(e) => setEditing({ ...editing, privacy_mode: e.target.value as AIProviderProfile['privacy_mode'] })}
                  className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  <option value="schema_only">最高安全：仅传表结构元数据（严禁任何业务数据行出境）</option>
                  <option value="masked_sample">平衡推荐：脱敏样例（自动红抹密码并掩码手机/邮箱/身份证，最多 5 行）</option>
                  <option value="full">内网诊断：完整样例（仅红抹密码/Token 列，最多 15 行，适合内网本地模型）</option>
                </select>
              </label>
              <label className="inline-flex items-center gap-1.5 pt-4 cursor-pointer">
                <input
                  type="checkbox"
                  checked={Boolean(editing.is_default)}
                  onChange={(e) => setEditing({ ...editing, is_default: e.target.checked })}
                />
                设为默认 AI 模型
              </label>
            </div>

            {testRes && (
              <div
                className={`p-2 rounded text-[11px] flex items-center gap-2 ${
                  testRes.ok
                    ? 'bg-emerald-500/12 border border-emerald-500/35 text-[var(--accent-success)]'
                    : 'bg-red-500/12 border border-red-500/35 text-[var(--accent-danger)]'
                }`}
              >
                {testRes.ok ? <CheckCircle2 className="w-4 h-4 shrink-0" /> : <XCircle className="w-4 h-4 shrink-0" />}
                <span className="break-all">
                  {testRes.ok
                    ? `连通成功（耗时 ${testRes.latency_ms}ms，回复：${testRes.reply || 'OK'}）`
                    : `连通失败：${testRes.error}`}
                </span>
              </div>
            )}

            <div className="flex items-center justify-between pt-1">
              <button
                type="button"
                disabled={testing}
                onClick={() => void handleTest()}
                className="inline-flex items-center gap-1.5 px-3 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-45"
              >
                {testing ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Zap className="w-3.5 h-3.5 text-amber-400" />}
                测试连通性
              </button>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => {
                    setEditing(null);
                    setTestRes(null);
                  }}
                  className="px-3 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  取消
                </button>
                <button
                  type="button"
                  disabled={saving}
                  onClick={() => void handleSave()}
                  className="px-3.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer disabled:opacity-45"
                >
                  {saving ? '保存中...' : '加密保存'}
                </button>
              </div>
            </div>
          </div>
        )}

        {/* 已配置供应商列表 */}
        <div className="space-y-1.5">
          <div className="text-[11px] font-medium text-[var(--text-secondary)]">
            已保存的 AI 供应商（{providersQuery.data?.length ?? 0}）
          </div>
          {(providersQuery.data ?? []).length === 0 ? (
            <div className="p-6 text-center rounded-lg border border-dashed border-[var(--border-subtle)] text-[var(--text-muted)]">
              尚未添加任何 AI 模型，点击上方预设模板即可一键配置（支持内网 Ollama 零 Key 运行）。
            </div>
          ) : (
            <div className="space-y-1.5 max-h-56 overflow-y-auto">
              {(providersQuery.data ?? []).map((p) => (
                <div
                  key={p.id}
                  className="flex items-center justify-between gap-2 p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]"
                >
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex items-center gap-1.5">
                      <Cpu className="w-3.5 h-3.5 text-purple-400 shrink-0" />
                      <span className="font-semibold">{p.name}</span>
                      {p.is_default && (
                        <span className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-amber-500/20 text-amber-400 text-[10px]">
                          <Star className="w-2.5 h-2.5 fill-current" /> 默认
                        </span>
                      )}
                      <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] font-mono-code text-[10px]">
                        {p.model || (p.vendor === 'antigravity_cli' ? '订阅默认模型' : '-')}
                      </span>
                      <span className="px-1.5 py-0.2 rounded bg-emerald-500/15 text-emerald-400 text-[10px]">
                        {p.privacy_mode}
                      </span>
                    </div>
                    <div className="text-[11px] font-mono-code text-[var(--text-muted)] truncate">
                      {p.vendor === 'antigravity_cli'
                        ? `${p.base_url || 'agy (PATH 自动查找)'} · 复用本机订阅`
                        : `${p.base_url} ${p.has_api_key ? `· Key: ${p.api_key_masked}` : '· 无需 Key'}`}
                    </div>
                  </div>
                  <div className="flex items-center gap-1 shrink-0">
                    <button
                      type="button"
                      onClick={() => {
                        setTestRes(null);
                        setEditing({ ...p, api_key: '' });
                      }}
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                    >
                      编辑
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDelete(p)}
                      className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </Modal>
  );
}
