import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { CheckCircle2, Loader2, Plug, Plus, Search, Shield, Sparkles, Terminal, Trash2 } from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type ConnectionDraft,
  type ConnectionProfile,
  type DialectSpec,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useAuthStore } from '@/features/auth/AuthGate';

const COLOR_PRESETS = ['#3b82f6', '#22c55e', '#f59e0b', '#ef4444', '#a855f7', '#06b6d4', ''];
const CATEGORIES = ['全部', '主流', '国产信创', '分布式/分析', '传统商业/ODBC'] as const;

type FormTab = 'general' | 'ssl' | 'ssh' | 'params';

interface ParamRow {
  key: string;
  value: string;
}

export function ConnectionDialog() {
  const open = useWorkbenchStore((s) => s.connDialogOpen);
  const editingConnId = useWorkbenchStore((s) => s.editingConnId);
  const draftPrefill = useWorkbenchStore((s) => s.connDraftPrefill);
  const closeDialog = useWorkbenchStore((s) => s.closeConnectionDialog);
  const authStatus = useAuthStore((s) => s.status);
  const isAdmin = !authStatus.enabled || authStatus.user?.role === 'admin';
  const queryClient = useQueryClient();

  const dialectsQuery = useQuery({
    queryKey: ['dialects'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/dialects');
      if (error || !data) throw new Error(extractApiError(error));
      return data.dialects;
    },
    staleTime: Infinity,
  });

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
  });

  const dialects = dialectsQuery.data ?? [];

  const [category, setCategory] = useState<string>('全部');
  const [search, setSearch] = useState('');
  const [activeTab, setActiveTab] = useState<FormTab>('general');
  const [testing, setTesting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [testInfo, setTestInfo] = useState<string | null>(null);
  const [smartInput, setSmartInput] = useState('');
  const [parsingSmart, setParsingSmart] = useState(false);
  const [draftNotice, setDraftNotice] = useState<{ summary?: string; warnings: string[] } | null>(null);

  // 表单字段
  const [driver, setDriver] = useState('mysql');
  const [name, setName] = useState('');
  const [host, setHost] = useState('127.0.0.1');
  const [port, setPort] = useState<number>(3306);
  const [username, setUsername] = useState('root');
  const [password, setPassword] = useState('');
  const [hasSavedPwd, setHasSavedPwd] = useState(false);
  const [database, setDatabase] = useState('');
  const [filePath, setFilePath] = useState('');
  const [group, setGroup] = useState('');
  const [envTag, setEnvTag] = useState<NonNullable<ConnectionProfile['env_tag']>>('');
  const [readOnly, setReadOnly] = useState(false);
  const [color, setColor] = useState('');
  const [visibility, setVisibility] = useState<'shared' | 'private'>('shared');
  const [quoteMode, setQuoteMode] = useState<'auto' | 'always' | 'never'>('auto');

  const [sslMode, setSslMode] = useState<'disable' | 'prefer' | 'require' | 'verify-ca' | 'verify-full'>('disable');
  const [sslCA, setSslCA] = useState('');

  const [sshEnabled, setSshEnabled] = useState(false);
  const [sshHost, setSshHost] = useState('');
  const [sshPort, setSshPort] = useState(22);
  const [sshUser, setSshUser] = useState('root');
  const [sshAuth, setSshAuth] = useState<'password' | 'key'>('password');
  const [sshSecret, setSshSecret] = useState('');
  const [sshPassphrase, setSshPassphrase] = useState('');

  const [paramRows, setParamRows] = useState<ParamRow[]>([]);

  const selectedSpec: DialectSpec | undefined = useMemo(
    () => dialects.find((d) => d.id === driver) ?? dialects[0],
    [dialects, driver],
  );

  const applyDraftToForm = (d: ConnectionDraft) => {
    setDriver(d.driver || 'postgres');
    setName(d.name || '');
    setHost(d.host || '127.0.0.1');
    setPort(d.port || 0);
    setUsername(d.username || '');
    setPassword(d.password || '');
    setHasSavedPwd(false);
    setDatabase(d.database || '');
    setFilePath(d.file_path || '');
    setGroup(d.group || '');
    setEnvTag('');
    setReadOnly(false);
    setColor(d.color || '');
    setQuoteMode('auto');
    const validSSL = ['disable', 'prefer', 'require', 'verify-ca', 'verify-full'] as const;
    setSslMode(
      validSSL.includes(d.ssl_mode as (typeof validSSL)[number])
        ? (d.ssl_mode as (typeof validSSL)[number])
        : 'disable',
    );
    setSslCA('');
    if (d.ssh?.enabled || d.ssh?.host) {
      setSshEnabled(true);
      setSshHost(d.ssh.host || '');
      setSshPort(d.ssh.port || 22);
      setSshUser(d.ssh.username || 'root');
      setSshAuth(d.ssh.auth === 'key' ? 'key' : 'password');
      setSshSecret('');
      setSshPassphrase('');
    } else {
      setSshEnabled(false);
      setSshHost('');
      setSshPort(22);
      setSshUser('root');
      setSshAuth('password');
      setSshSecret('');
      setSshPassphrase('');
    }
    const entries = Object.entries(d.params ?? {});
    setParamRows(entries.map(([key, value]) => ({ key, value })));
    setDraftNotice({
      summary: d.summary || (d.source === 'rule' ? '已通过本地规则解析连接串' : '已由 AI 生成连接草稿'),
      warnings: d.warnings ?? [],
    });
  };

  const handleSmartParse = async () => {
    const raw = smartInput.trim();
    if (!raw || parsingSmart) return;
    setParsingSmart(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/ai/parse-connection', {
        body: { input: raw, use_ai: true },
      });
      if (error || !data) {
        toast.error('智能识别连接失败', extractApiError(error));
        return;
      }
      applyDraftToForm(data.draft);
      toast.success(data.draft.source === 'rule' ? '已通过本地规则填充连接表单' : '已通过 AI 填充连接草稿，请核对并补填密码');
    } finally {
      setParsingSmart(false);
    }
  };

  // 打开弹窗时初始化新建、草稿预填或回填编辑态
  useEffect(() => {
    if (!open) return;
    setTestInfo(null);
    setActiveTab('general');
    setSmartInput('');
    setDraftNotice(null);

    const existing = editingConnId
      ? connsQuery.data?.find((c) => c.conn_id === editingConnId)
      : undefined;

    if (existing) {
      setDriver(existing.driver);
      setName(existing.name);
      setHost(existing.host ?? '127.0.0.1');
      setPort(existing.port ?? 3306);
      setUsername(existing.username ?? '');
      setPassword('');
      setHasSavedPwd(Boolean(existing.has_password));
      setDatabase(existing.database ?? '');
      setFilePath(existing.file_path ?? '');
      setGroup(existing.group ?? '');
      setEnvTag(existing.env_tag ?? '');
      setReadOnly(Boolean(existing.read_only));
      setColor(existing.color ?? '');
      setVisibility(existing.visibility === 'private' ? 'private' : 'shared');
      setQuoteMode(existing.identifier_quote_mode ?? 'auto');
      setSslMode(existing.ssl?.mode ?? 'disable');
      setSslCA(existing.ssl?.ca ?? '');
      setSshEnabled(Boolean(existing.ssh?.enabled));
      setSshHost(existing.ssh?.host ?? '');
      setSshPort(existing.ssh?.port ?? 22);
      setSshUser(existing.ssh?.username ?? 'root');
      setSshAuth(existing.ssh?.auth ?? 'password');
      setSshSecret('');
      setSshPassphrase('');
      const entries = Object.entries(existing.params ?? {});
      setParamRows(entries.map(([key, value]) => ({ key, value })));
    } else if (draftPrefill) {
      applyDraftToForm(draftPrefill);
    } else {
      setDriver('mysql');
      setName('');
      setHost('127.0.0.1');
      setPort(3306);
      setUsername('root');
      setPassword('');
      setHasSavedPwd(false);
      setDatabase('');
      setFilePath('');
      setGroup('');
      setEnvTag('');
      setReadOnly(false);
      setColor('');
      setVisibility(isAdmin ? 'shared' : 'private');
      setQuoteMode('auto');
      setSslMode('disable');
      setSslCA('');
      setSshEnabled(false);
      setSshHost('');
      setSshPort(22);
      setSshUser('root');
      setSshAuth('password');
      setSshSecret('');
      setSshPassphrase('');
      setParamRows([]);
    }
  }, [open, editingConnId, draftPrefill, connsQuery.data]);

  const filteredDialects = useMemo(() => {
    const q = search.trim().toLowerCase();
    return dialects.filter((d) => {
      if (category !== '全部' && d.category !== category) return false;
      if (!q) return true;
      return d.label.toLowerCase().includes(q) || d.id.toLowerCase().includes(q);
    });
  }, [dialects, category, search]);

  const handleSelectDialect = (spec: DialectSpec) => {
    setDriver(spec.id);
    if (!editingConnId) {
      setPort(spec.default_port);
      if (spec.id === 'postgres' || spec.id === 'polardb-pg' || spec.id === 'polardb-o') setUsername('postgres');
      else if (spec.id === 'kingbase' || spec.id === 'kingbase-oracle') setUsername('system');
      else if (spec.id === 'opengauss' || spec.id === 'gaussdb' || spec.id === 'mogdb' || spec.id === 'vastbase') setUsername('gaussdb');
      else if (spec.id === 'dm') setUsername('SYSDBA');
      else if (spec.id === 'oracle' || spec.id === 'oceanbase-oracle') setUsername('system');
      else if (spec.id === 'clickhouse') setUsername('default');
      else if (spec.id === 'sqlserver') setUsername('sa');
      else if (spec.id === 'mysql' || spec.id === 'mariadb' || spec.id === 'tidb' || spec.id === 'doris' || spec.id === 'starrocks') setUsername('root');
      else if (spec.id === 'sqlite') setUsername('');
    }
  };

  const buildPayload = (): ConnectionProfile => {
    const params: Record<string, string> = {};
    for (const r of paramRows) {
      if (r.key.trim()) params[r.key.trim()] = r.value;
    }
    return {
      conn_id: editingConnId ?? undefined,
      name: name.trim() || `${selectedSpec?.label ?? driver} (${selectedSpec?.form === 'sqlite' ? filePath || 'memory' : host})`,
      driver,
      host: selectedSpec?.form === 'sqlite' ? undefined : host.trim(),
      port: selectedSpec?.form === 'sqlite' ? undefined : Number(port) || undefined,
      username: selectedSpec?.form === 'sqlite' ? undefined : username.trim(),
      password: password || undefined,
      database: database.trim() || undefined,
      file_path: selectedSpec?.form === 'sqlite' ? filePath.trim() : undefined,
      group: group.trim() || undefined,
      env_tag: envTag || undefined,
      read_only: readOnly || undefined,
      color: color || undefined,
      visibility: isAdmin ? visibility : 'private',
      identifier_quote_mode: quoteMode,
      params: Object.keys(params).length > 0 ? params : undefined,
      ssl: sslMode !== 'disable' ? { mode: sslMode, ca: sslCA.trim() || undefined } : { mode: 'disable' },
      ssh: sshEnabled
        ? {
            enabled: true,
            host: sshHost.trim(),
            port: Number(sshPort) || 22,
            username: sshUser.trim(),
            auth: sshAuth,
            secret: sshSecret || undefined,
            passphrase: sshPassphrase || undefined,
          }
        : undefined,
    };
  };

  const handleTest = async () => {
    setTesting(true);
    setTestInfo(null);
    try {
      const { data, error } = await apiClient.POST('/api/v1/connections/test', {
        body: buildPayload(),
      });
      if (error || !data) {
        const msg = extractApiError(error, '连通性探测失败');
        setTestInfo(`失败: ${msg}`);
        toast.error('连接测试失败', msg);
      } else {
        const info = `连接成功 (${data.latency_ms}ms) · ${data.server_version}`;
        setTestInfo(info);
        toast.success('连接测试通过', info);
      }
    } finally {
      setTesting(false);
    }
  };

  const handleSave = async () => {
    const payload = buildPayload();
    if (!payload.name.trim()) {
      toast.warning('请填写连接名称');
      return;
    }
    setSaving(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/connections', {
        body: payload,
      });
      if (error || !data) {
        toast.error('保存失败', extractApiError(error));
        return;
      }
      await queryClient.invalidateQueries({ queryKey: ['connections'] });
      toast.success(editingConnId ? '连接配置已更新' : '新连接已保存', data.name);
      closeDialog();
    } finally {
      setSaving(false);
    }
  };

  return (
    <Modal
      open={open}
      onOpenChange={(v) => {
        if (!v) closeDialog();
      }}
      title={editingConnId ? '编辑数据库连接' : '新建数据库连接（支持 47 种主流与国产库）'}
      widthClass="max-w-4xl"
    >
      {/* 智能粘贴连接串 / 自然语言 AI 识别快捷条（新建态显示） */}
      {!editingConnId && (
        <div className="mb-3 p-2.5 rounded-lg border border-purple-500/30 bg-purple-500/5 space-y-1.5">
          <div className="flex items-center gap-2">
            <Sparkles className="w-3.5 h-3.5 text-purple-400 shrink-0" />
            <input
              value={smartInput}
              onChange={(e) => setSmartInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  void handleSmartParse();
                }
              }}
              placeholder="粘贴 JDBC/DSN 连接串，或自然语言描述（如：10.0.1.5 端口 5236 达梦库 ERP 用户 SYSDBA 经跳板机 192.168.1.2）"
              className="flex-1 px-2.5 py-1 text-xs rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:outline-none focus:border-purple-400"
            />
            <button
              type="button"
              disabled={!smartInput.trim() || parsingSmart}
              onClick={() => void handleSmartParse()}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-purple-600 hover:bg-purple-500 disabled:opacity-50 text-white text-xs font-medium cursor-pointer shrink-0"
            >
              {parsingSmart ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Sparkles className="w-3.5 h-3.5" />}
              智能解析
            </button>
          </div>
          {draftNotice && (
            <div className="text-[11px] text-[var(--text-secondary)] space-y-0.5 pl-5">
              <div className="text-emerald-400 font-medium">{draftNotice.summary}</div>
              {draftNotice.warnings.map((w, idx) => (
                <div key={idx} className="text-amber-300">
                  • {w}
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      <div className="grid grid-cols-1 md:grid-cols-[240px_1fr] gap-4 min-h-[430px]">
        {/* 左侧：47 方言分类选择器 */}
        <div className="flex flex-col border border-[var(--border-subtle)] rounded-lg bg-[var(--bg-canvas)] overflow-hidden">
          <div className="p-2 border-b border-[var(--border-subtle)] space-y-2">
            <div className="relative">
              <Search className="w-3.5 h-3.5 absolute left-2.5 top-2 text-[var(--text-muted)]" />
              <input
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder="搜索 MySQL / 金仓 / 达梦..."
                className="w-full pl-8 pr-2 py-1 text-xs rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] focus:border-[var(--accent-primary)] focus:outline-none"
              />
            </div>
            <div className="flex flex-wrap gap-1">
              {CATEGORIES.map((cat) => (
                <button
                  key={cat}
                  type="button"
                  onClick={() => setCategory(cat)}
                  className={`px-1.5 py-0.5 text-[11px] rounded cursor-pointer ${
                    category === cat
                      ? 'bg-[var(--accent-primary)] text-white'
                      : 'bg-[var(--bg-elevated)] text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                  }`}
                >
                  {cat}
                </button>
              ))}
            </div>
          </div>

          <div className="flex-1 overflow-y-auto p-1.5 space-y-0.5 max-h-[340px]">
            {filteredDialects.map((spec) => {
              const active = spec.id === driver;
              return (
                <button
                  key={spec.id}
                  type="button"
                  onClick={() => handleSelectDialect(spec)}
                  className={`w-full flex items-center gap-2 px-2 py-1.5 rounded text-left text-xs cursor-pointer ${
                    active
                      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                      : 'hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
                  }`}
                >
                  <DialectBadge driver={spec.id} size="xs" />
                  <span className="truncate flex-1">{spec.label}</span>
                  {!spec.native_driver && (
                    <span className="text-[10px] px-1 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)]">
                      ODBC
                    </span>
                  )}
                </button>
              );
            })}
          </div>
        </div>

        {/* 右侧：四页签连接参数表单 */}
        <div className="flex flex-col min-w-0">
          <div className="flex items-center gap-1 border-b border-[var(--border-subtle)] pb-2 mb-3">
            {(
              [
                ['general', '常规配置'],
                ['ssl', 'SSL / TLS'],
                ['ssh', 'SSH 隧道'],
                ['params', '附加参数'],
              ] as const
            ).map(([key, label]) => (
              <button
                key={key}
                type="button"
                onClick={() => setActiveTab(key)}
                className={`px-3 py-1 text-xs rounded-md cursor-pointer ${
                  activeTab === key
                    ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          <div className="flex-1 space-y-3 overflow-y-auto pr-1">
            {activeTab === 'general' && (
              <>
                <div className="grid grid-cols-2 gap-3">
                  <Field label="连接名称 *">
                    <input
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      placeholder={`例如：测试 ${selectedSpec?.label ?? driver}`}
                      className={inputCls}
                    />
                  </Field>
                  <Field label="分组（可选）">
                    <input
                      value={group}
                      onChange={(e) => setGroup(e.target.value)}
                      placeholder="生产 / 测试 / 本地"
                      className={inputCls}
                    />
                  </Field>
                </div>

                {authStatus.enabled && (
                  <div className="flex items-center justify-between gap-2 px-2.5 py-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[11px]">
                    <span className="text-[var(--text-secondary)]">连接可见范围</span>
                    {isAdmin ? (
                      <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
                        <button
                          type="button"
                          onClick={() => setVisibility('shared')}
                          className={`px-2 py-0.5 cursor-pointer ${
                            visibility === 'shared'
                              ? 'bg-[var(--accent-primary)] text-white font-medium'
                              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          团队共享
                        </button>
                        <button
                          type="button"
                          onClick={() => setVisibility('private')}
                          className={`px-2 py-0.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                            visibility === 'private'
                              ? 'bg-[var(--accent-primary)] text-white font-medium'
                              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          仅我私有
                        </button>
                      </div>
                    ) : (
                      <span className="text-sky-400">个人私有（仅您自己可见与管理）</span>
                    )}
                  </div>
                )}

                {selectedSpec?.form === 'sqlite' ? (
                  <Field label="SQLite 文件路径（支持 :memory:）*">
                    <input
                      value={filePath}
                      onChange={(e) => setFilePath(e.target.value)}
                      placeholder="/path/to/app.db 或 :memory:"
                      className={inputCls}
                    />
                  </Field>
                ) : (
                  <>
                    <div className="grid grid-cols-[1fr_110px] gap-3">
                      <Field label={selectedSpec?.form === 'dsn' ? 'ODBC DSN 名 / 完整连接串 *' : '主机地址 *'}>
                        <input
                          value={host}
                          onChange={(e) => setHost(e.target.value)}
                          placeholder={
                            selectedSpec?.form === 'dsn'
                              ? '如 MY_DSN 或 DRIVER={GBase ODBC};SERVER=10.0.0.1;PORT=9088'
                              : '127.0.0.1'
                          }
                          className={inputCls}
                        />
                      </Field>
                      <Field label="端口 *">
                        <input
                          type="number"
                          value={port}
                          onChange={(e) => setPort(Number(e.target.value))}
                          className={inputCls}
                        />
                      </Field>
                    </div>

                    <div className="grid grid-cols-2 gap-3">
                      <Field label="用户名">
                        <input value={username} onChange={(e) => setUsername(e.target.value)} className={inputCls} />
                      </Field>
                      <Field label={hasSavedPwd ? '密码（留空保留已加密密码）' : '密码'}>
                        <input
                          type="password"
                          value={password}
                          onChange={(e) => setPassword(e.target.value)}
                          placeholder={hasSavedPwd ? '••••••••（已加密保存）' : '请输入密码'}
                          className={inputCls}
                        />
                      </Field>
                    </div>

                    <Field label={selectedSpec?.form === 'oracle' ? '服务名 / SID（前缀 SID: 表示按 SID 连接）' : '默认数据库 / 模式（可留空，先连维护库浏览）'}>
                      <input
                        value={database}
                        onChange={(e) => setDatabase(e.target.value)}
                        placeholder={
                          selectedSpec?.form === 'oracle'
                            ? '例如：ORCL / FREEPDB1 或 SID:XE'
                            : selectedSpec?.id === 'dm'
                              ? '例如：SYSDBA 或业务模式名'
                              : selectedSpec?.id === 'clickhouse'
                                ? '例如：default'
                                : selectedSpec?.id === 'kingbase' || selectedSpec?.id === 'kingbase-oracle'
                                  ? '例如：kingbase / 业务库名'
                                  : '可选'
                        }
                        className={inputCls}
                      />
                    </Field>
                  </>
                )}

                <div className="grid grid-cols-2 gap-3 pt-1">
                  <Field label="环境分类标签（供 AI 分级授权与醒目提示）">
                    <select
                      value={envTag}
                      onChange={(e) =>
                        setEnvTag(e.target.value as NonNullable<ConnectionProfile['env_tag']>)
                      }
                      className={inputCls}
                    >
                      <option value="">未标记</option>
                      <option value="dev">开发 (dev)</option>
                      <option value="test">测试 (test)</option>
                      <option value="uat">预发验收 (uat)</option>
                      <option value="staging">准生产 (staging)</option>
                      <option value="prod">生产环境 (prod)</option>
                    </select>
                  </Field>

                  <Field label="连接级写保护（硬件级防误伤）">
                    <label
                      className={`h-8 px-2.5 rounded border flex items-center gap-2 text-xs cursor-pointer select-none ${
                        readOnly
                          ? 'border-amber-500/60 bg-amber-500/12 text-amber-200 font-medium'
                          : 'border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-secondary)]'
                      }`}
                      title="开启后，无论是 Web 查询台还是任何 MCP / API Token，一律在底层拦截写 SQL、DDL 与回滚沙盒"
                    >
                      <input
                        type="checkbox"
                        checked={readOnly}
                        onChange={(e) => setReadOnly(e.target.checked)}
                      />
                      <span>强制只读硬锁 (Read-Only)</span>
                    </label>
                  </Field>
                </div>

                <div className="grid grid-cols-2 gap-3 pt-1">
                  <Field label="标识符自动引号策略">
                    <select
                      value={quoteMode}
                      onChange={(e) => setQuoteMode(e.target.value as 'auto' | 'always' | 'never')}
                      className={inputCls}
                    >
                      <option value="auto">自动（关键字/特殊字符/大小写冲突时）</option>
                      <option value="always">总是加引号</option>
                      <option value="never">从不加引号</option>
                    </select>
                  </Field>

                  <Field label="颜色标签">
                    <div className="flex items-center gap-2 h-8">
                      {COLOR_PRESETS.map((c) => (
                        <button
                          key={c || 'none'}
                          type="button"
                          onClick={() => setColor(c)}
                          className={`w-5 h-5 rounded-full border cursor-pointer ${
                            color === c ? 'ring-2 ring-offset-1 ring-[var(--accent-primary)]' : 'border-[var(--border-strong)]'
                          }`}
                          style={{ backgroundColor: c || 'transparent' }}
                          title={c || '无色标'}
                        />
                      ))}
                    </div>
                  </Field>
                </div>
              </>
            )}

            {activeTab === 'ssl' && (
              <div className="space-y-3">
                <div className="flex items-center gap-2 text-xs text-[var(--text-secondary)]">
                  <Shield className="w-4 h-4 text-[var(--accent-primary)]" />
                  所有原生驱动内置纯 Go TLS（零系统 OpenSSL 依赖）
                </div>
                <Field label="SSL 模式">
                  <select
                    value={sslMode}
                    onChange={(e) => setSslMode(e.target.value as typeof sslMode)}
                    className={inputCls}
                  >
                    <option value="disable">关闭 (disable)</option>
                    <option value="prefer">优先加密、失败降级 (prefer)</option>
                    <option value="require">强制加密、跳过证书链校验 (require)</option>
                    <option value="verify-ca">校验 CA 证书链 (verify-ca)</option>
                    <option value="verify-full">完整校验 CA + 主机名 (verify-full)</option>
                  </select>
                </Field>
                {sslMode !== 'disable' && (
                  <Field label="CA 证书 PEM 内容或本机路径（可选）">
                    <textarea
                      rows={4}
                      value={sslCA}
                      onChange={(e) => setSslCA(e.target.value)}
                      placeholder="/etc/ssl/certs/ca.pem 或直接粘贴 -----BEGIN CERTIFICATE-----"
                      className={`${inputCls} font-mono-code`}
                    />
                  </Field>
                )}
              </div>
            )}

            {activeTab === 'ssh' && (
              <div className="space-y-3">
                <label className="flex items-center gap-2 text-xs cursor-pointer">
                  <input
                    type="checkbox"
                    checked={sshEnabled}
                    onChange={(e) => setSshEnabled(e.target.checked)}
                  />
                  <Terminal className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                  启用进程内纯 Go SSH 隧道（零外部 ssh 二进制与临时密钥文件）
                </label>

                {sshEnabled && (
                  <>
                    <div className="grid grid-cols-[1fr_100px] gap-3">
                      <Field label="跳板机主机 *">
                        <input value={sshHost} onChange={(e) => setSshHost(e.target.value)} className={inputCls} />
                      </Field>
                      <Field label="SSH 端口">
                        <input
                          type="number"
                          value={sshPort}
                          onChange={(e) => setSshPort(Number(e.target.value))}
                          className={inputCls}
                        />
                      </Field>
                    </div>
                    <div className="grid grid-cols-2 gap-3">
                      <Field label="SSH 用户名 *">
                        <input value={sshUser} onChange={(e) => setSshUser(e.target.value)} className={inputCls} />
                      </Field>
                      <Field label="认证方式">
                        <select
                          value={sshAuth}
                          onChange={(e) => setSshAuth(e.target.value as 'password' | 'key')}
                          className={inputCls}
                        >
                          <option value="password">密码认证</option>
                          <option value="key">私钥认证 (PEM / 路径)</option>
                        </select>
                      </Field>
                    </div>
                    <Field label={sshAuth === 'password' ? 'SSH 密码' : '私钥内容或本机路径'}>
                      {sshAuth === 'password' ? (
                        <input
                          type="password"
                          value={sshSecret}
                          onChange={(e) => setSshSecret(e.target.value)}
                          placeholder={editingConnId ? '留空保留原加密凭据' : ''}
                          className={inputCls}
                        />
                      ) : (
                        <textarea
                          rows={3}
                          value={sshSecret}
                          onChange={(e) => setSshSecret(e.target.value)}
                          placeholder="~/.ssh/id_ed25519 或粘贴 -----BEGIN OPENSSH PRIVATE KEY-----"
                          className={`${inputCls} font-mono-code`}
                        />
                      )}
                    </Field>
                    {sshAuth === 'key' && (
                      <Field label="私钥口令（无口令留空）">
                        <input
                          type="password"
                          value={sshPassphrase}
                          onChange={(e) => setSshPassphrase(e.target.value)}
                          className={inputCls}
                        />
                      </Field>
                    )}
                  </>
                )}
              </div>
            )}

            {activeTab === 'params' && (
              <div className="space-y-2">
                <div className="flex items-center justify-between">
                  <span className="text-xs text-[var(--text-secondary)]">自定义连接附加参数（键值对）</span>
                  <button
                    type="button"
                    onClick={() => setParamRows((r) => [...r, { key: '', value: '' }])}
                    className="inline-flex items-center gap-1 px-2 py-1 text-xs rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    <Plus className="w-3.5 h-3.5" /> 添加参数
                  </button>
                </div>
                {paramRows.length === 0 && (
                  <p className="text-xs text-[var(--text-muted)] py-4 text-center">暂无附加参数</p>
                )}
                {paramRows.map((row, idx) => (
                  <div key={idx} className="grid grid-cols-[1fr_1fr_32px] gap-2">
                    <input
                      value={row.key}
                      onChange={(e) =>
                        setParamRows((list) => list.map((it, i) => (i === idx ? { ...it, key: e.target.value } : it)))
                      }
                      placeholder="参数名（如 search_path）"
                      className={inputCls}
                    />
                    <input
                      value={row.value}
                      onChange={(e) =>
                        setParamRows((list) => list.map((it, i) => (i === idx ? { ...it, value: e.target.value } : it)))
                      }
                      placeholder="参数值"
                      className={inputCls}
                    />
                    <button
                      type="button"
                      onClick={() => setParamRows((list) => list.filter((_, i) => i !== idx))}
                      className="flex items-center justify-center rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </div>

          {testInfo && (
            <div className="mt-3 px-3 py-2 rounded-md text-xs bg-[var(--bg-elevated)] border border-[var(--border-subtle)] flex items-center gap-2 break-all">
              <CheckCircle2 className="w-4 h-4 shrink-0 text-[var(--accent-primary)]" />
              <span>{testInfo}</span>
            </div>
          )}

          <div className="mt-4 pt-3 border-t border-[var(--border-subtle)] flex items-center justify-between">
            <button
              type="button"
              onClick={handleTest}
              disabled={testing}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs rounded-md border border-[var(--border-strong)] hover:bg-[var(--bg-hover)] disabled:opacity-50 cursor-pointer"
            >
              {testing ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Plug className="w-3.5 h-3.5" />}
              测试连接
            </button>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={closeDialog}
                className="px-3 py-1.5 text-xs rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                onClick={handleSave}
                disabled={saving}
                className="inline-flex items-center gap-1.5 px-4 py-1.5 text-xs font-medium rounded-md bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white disabled:opacity-50 cursor-pointer"
              >
                {saving && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
                保存连接
              </button>
            </div>
          </div>
        </div>
      </div>
    </Modal>
  );
}

const inputCls =
  'w-full px-2.5 py-1.5 text-xs rounded-md bg-[var(--bg-input)] border border-[var(--border-subtle)] focus:border-[var(--accent-primary)] focus:outline-none text-[var(--text-primary)]';

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="block space-y-1">
      <span className="block text-[11px] text-[var(--text-secondary)]">{label}</span>
      {children}
    </label>
  );
}
