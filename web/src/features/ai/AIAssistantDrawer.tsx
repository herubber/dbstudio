import { useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  ArrowRight,
  Bot,
  ChevronDown,
  ChevronRight,
  Code2,
  Copy,
  Database,
  FilePlus2,
  Loader2,
  Network,
  Send,
  Settings,
  ShieldAlert,
  Sparkles,
  Wrench,
  X,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type ConnectionDraft,
  type ERDiagramActionResult,
  type ExplainReport,
  type ToolTrace,
} from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { openNewQueryTab, openSavedERDiagramTab, openTextOutputTab } from '@/features/connections/sessionActions';

interface ChatTurn {
  id: string;
  role: 'user' | 'assistant';
  content: string;
  extractedSQL?: string;
  connectionDraft?: ConnectionDraft;
  erDiagramAction?: ERDiagramActionResult;
  requiresApproval?: boolean;
  toolTraces?: ToolTrace[];
  meta?: string;
}

type AssistantTab = 'chat' | 'assist' | 'convert';

/**
 * 全局 AI 数据库智能助手侧滑抽屉：
 * 1) 多轮对话 & NL2SQL（支持只读 Function Calling 工具透明轨迹与写语句人工审批）
 * 2) SQL 释义 / 报错自动修复 / 光标 FIM 续写
 * 3) 异构程序体（存储过程 / 函数 / 触发器 / 视图）跨方言精确转换
 */
export function AIAssistantDrawer() {
  const open = useWorkbenchStore((s) => s.aiDrawerOpen);
  const setOpen = useWorkbenchStore((s) => s.setAIDrawerOpen);
  const setProviderModalOpen = useWorkbenchStore((s) => s.setAIProviderModalOpen);
  const openConnectionDialogWithDraft = useWorkbenchStore((s) => s.openConnectionDialogWithDraft);
  const aiPrefill = useWorkbenchStore((s) => s.aiPrefill);
  const tabs = useWorkbenchStore((s) => s.tabs);
  const activeTabId = useWorkbenchStore((s) => s.activeTabId);
  const updateTab = useWorkbenchStore((s) => s.updateTab);

  const activeTab = tabs.find((t) => t.id === activeTabId) ?? null;

  const [subTab, setSubTab] = useState<AssistantTab>('chat');
  const [providerId, setProviderId] = useState('');
  const [enableTools, setEnableTools] = useState(true);
  const [input, setInput] = useState('');
  const [turns, setTurns] = useState<ChatTurn[]>([]);
  const [busy, setBusy] = useState(false);
  const [expandedTrace, setExpandedTrace] = useState<Record<string, boolean>>({});

  // SQL 释义 / 报错修复表单
  const [assistAction, setAssistAction] = useState<'explain' | 'fix' | 'fim'>('explain');
  const [assistSQL, setAssistSQL] = useState('');
  const [assistErr, setAssistErr] = useState('');

  // 异构程序体转换表单
  const [convKind, setConvKind] = useState<'procedure' | 'function' | 'trigger' | 'view' | 'ddl'>('procedure');
  const [convSrcDial, setConvSrcDial] = useState('oracle');
  const [convDstDial, setConvDstDial] = useState('kingbase');
  const [convSQL, setConvSQL] = useState('');

  const lastPrefillNonceRef = useRef(0);
  const listEndRef = useRef<HTMLDivElement | null>(null);

  const providersQuery = useQuery({
    queryKey: ['ai-providers'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/ai/providers');
      if (error || !data) throw new Error(extractApiError(error));
      return data.providers;
    },
    enabled: open,
  });

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
    enabled: open,
  });

  const providers = providersQuery.data ?? [];

  useEffect(() => {
    if (!providerId && providers.length > 0) {
      const def = providers.find((p) => p.is_default) ?? providers[0]!;
      setProviderId(def.id ?? '');
    }
  }, [providers, providerId]);

  // 监听从执行计划「AI 深度优化」或查询工作区一键触发的预填上下文（等供应商列表就绪后消费，消除首帧竞态）
  useEffect(() => {
    if (!open || !aiPrefill || aiPrefill.nonce === lastPrefillNonceRef.current) return;
    if (aiPrefill.explainReport && !providersQuery.isFetched) return;
    lastPrefillNonceRef.current = aiPrefill.nonce;
    setSubTab(aiPrefill.mode);
    if (aiPrefill.mode === 'assist') {
      setAssistSQL(aiPrefill.sql ?? activeTab?.sql ?? '');
      if (aiPrefill.errorMessage) {
        setAssistAction('fix');
        setAssistErr(aiPrefill.errorMessage);
      }
    } else if (aiPrefill.mode === 'convert') {
      if (aiPrefill.sql) setConvSQL(aiPrefill.sql);
      if (aiPrefill.dialect) setConvSrcDial(aiPrefill.dialect);
    } else if (aiPrefill.explainReport && aiPrefill.sql) {
      void runOptimizePlan(aiPrefill.sql, aiPrefill.dialect || activeTab?.driver || 'sql', aiPrefill.explainReport as ExplainReport);
    } else if (aiPrefill.prompt) {
      setInput(aiPrefill.prompt);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, aiPrefill, providersQuery.isFetched]);

  useEffect(() => {
    listEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, [turns.length]);

  if (!open) return null;

  const ensureProviderReady = (): boolean => {
    if (providers.length === 0) {
      toast.warning('请先配置至少一个 AI 模型供应商（支持内网 Ollama 零 Key 运行）');
      setProviderModalOpen(true);
      return false;
    }
    return true;
  };

  const runOptimizePlan = async (sqlText: string, dial: string, report: ExplainReport) => {
    if (!ensureProviderReady()) return;
    const userTurn: ChatTurn = {
      id: `u-${Date.now()}`,
      role: 'user',
      content: `请帮我深度优化以下 ${dial} SQL 的执行计划：\n${sqlText}`,
    };
    setTurns((prev) => [...prev, userTurn]);
    setBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/ai/optimize-plan', {
        body: {
          provider_id: providerId || undefined,
          dialect: dial,
          sql: sqlText,
          report,
        },
      });
      if (error || !data) {
        toast.error('AI 计划优化失败', extractApiError(error));
        return;
      }
      setTurns((prev) => [
        ...prev,
        {
          id: `a-${Date.now()}`,
          role: 'assistant',
          content: data.reply,
          extractedSQL: data.extracted_sql,
          requiresApproval: data.requires_approval,
          toolTraces: data.tool_traces,
          meta: `${data.model} · ${data.duration_ms}ms`,
        },
      ]);
    } finally {
      setBusy(false);
    }
  };

  const handleSendChat = async () => {
    const text = input.trim();
    if (!text || busy) return;
    if (!ensureProviderReady()) return;

    const userTurn: ChatTurn = { id: `u-${Date.now()}`, role: 'user', content: text };
    const nextTurns = [...turns, userTurn];
    setTurns(nextTurns);
    setInput('');
    setBusy(true);

    try {
      const historyPayload = nextTurns.slice(-10).map((t) => ({ role: t.role, content: t.content }));
      const { data, error } = await apiClient.POST('/api/v1/ai/chat', {
        body: {
          provider_id: providerId || undefined,
          conn_id: activeTab?.connId || undefined,
          database: activeTab?.database || undefined,
          schema: activeTab?.schema || undefined,
          dialect: activeTab?.driver || undefined,
          current_sql: activeTab?.sql || undefined,
          enable_tools: enableTools,
          messages: historyPayload,
        },
      });
      if (error || !data) {
        toast.error('AI 回复失败', extractApiError(error));
        return;
      }
      if (data.er_diagram_action) {
        useWorkbenchStore.getState().bumpERRefresh();
      }
      setTurns((prev) => [
        ...prev,
        {
          id: `a-${Date.now()}`,
          role: 'assistant',
          content: data.reply,
          extractedSQL: data.extracted_sql,
          connectionDraft: data.connection_draft,
          erDiagramAction: data.er_diagram_action,
          requiresApproval: data.requires_approval,
          toolTraces: data.tool_traces,
          meta: `${data.model || 'default'} · ${data.privacy_mode} · ${data.duration_ms}ms`,
        },
      ]);
    } finally {
      setBusy(false);
    }
  };

  const handleRunAssist = async () => {
    const targetSQL = (assistSQL || activeTab?.sql || '').trim();
    if (!targetSQL) {
      toast.warning('请输入需要释义、修复或续写的 SQL');
      return;
    }
    if (!ensureProviderReady()) return;
    setBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/ai/assist', {
        body: {
          provider_id: providerId || undefined,
          action: assistAction,
          conn_id: activeTab?.connId || undefined,
          database: activeTab?.database || undefined,
          schema: activeTab?.schema || undefined,
          dialect: activeTab?.driver || undefined,
          sql: targetSQL,
          error_message: assistAction === 'fix' ? assistErr : undefined,
        },
      });
      if (error || !data) {
        toast.error('AI 辅助分析失败', extractApiError(error));
        return;
      }
      setSubTab('chat');
      setTurns((prev) => [
        ...prev,
        {
          id: `u-${Date.now()}`,
          role: 'user',
          content: `[${assistAction === 'explain' ? 'SQL 释义' : assistAction === 'fix' ? '报错修复' : 'FIM 续写'}]\n${targetSQL}`,
        },
        {
          id: `a-${Date.now() + 1}`,
          role: 'assistant',
          content: data.reply,
          extractedSQL: data.extracted_sql,
          requiresApproval: data.requires_approval,
          toolTraces: data.tool_traces,
          meta: `${data.model} · ${data.duration_ms}ms`,
        },
      ]);
    } finally {
      setBusy(false);
    }
  };

  const handleRunConvert = async () => {
    if (!convSQL.trim()) {
      toast.warning('请粘贴待转换的源程序体或视图 SQL');
      return;
    }
    if (!ensureProviderReady()) return;
    setBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/ai/convert-object', {
        body: {
          provider_id: providerId || undefined,
          object_kind: convKind,
          source_dialect: convSrcDial,
          target_dialect: convDstDial,
          source_sql: convSQL,
        },
      });
      if (error || !data) {
        toast.error('异构程序体转换失败', extractApiError(error));
        return;
      }
      setSubTab('chat');
      setTurns((prev) => [
        ...prev,
        {
          id: `u-${Date.now()}`,
          role: 'user',
          content: `[异构转换 ${convSrcDial} → ${convDstDial} (${convKind})]\n${convSQL.slice(0, 260)}${convSQL.length > 260 ? '...' : ''}`,
        },
        {
          id: `a-${Date.now() + 1}`,
          role: 'assistant',
          content: data.reply,
          extractedSQL: data.extracted_sql,
          requiresApproval: data.requires_approval,
          toolTraces: data.tool_traces,
          meta: `${data.model} · ${data.duration_ms}ms`,
        },
      ]);
    } finally {
      setBusy(false);
    }
  };

  const insertSQLToEditor = (sqlText: string) => {
    if (activeTab && (activeTab.kind === 'query' || activeTab.kind === 'table-data')) {
      const sep = activeTab.sql.trim() ? '\n\n' : '';
      updateTab(activeTab.id, { sql: `${activeTab.sql}${sep}${sqlText}` });
      toast.success('已插入当前查询编辑器');
      return;
    }
    const conns = connsQuery.data ?? [];
    const targetConn = conns.find((c) => c.conn_id === activeTab?.connId) ?? conns[0];
    if (targetConn) {
      openNewQueryTab(targetConn, activeTab?.database || targetConn.database || '', activeTab?.schema || '', sqlText);
      toast.success('已在新查询页签打开 SQL');
    } else {
      openTextOutputTab('AI 生成 SQL.sql', sqlText, 'sql');
    }
  };

  return (
    <div className="fixed inset-y-0 right-0 z-40 w-[500px] max-w-[96vw] flex flex-col border-l border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl text-xs">
      {/* 头部标题 + 供应商选择 + 设置按钮 */}
      <div className="flex items-center justify-between px-3.5 py-2.5 border-b border-[var(--border-subtle)] gap-2">
        <div className="flex items-center gap-1.5 font-semibold shrink-0">
          <Sparkles className="w-4 h-4 text-purple-400" />
          <span>AI 数据库助手</span>
        </div>

        <div className="flex items-center gap-1.5 min-w-0">
          <select
            aria-label="选择 AI 模型"
            value={providerId}
            onChange={(e) => setProviderId(e.target.value)}
            className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] max-w-[170px]"
          >
            {providers.length === 0 ? (
              <option value="">未配置模型</option>
            ) : (
              providers.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} ({p.model})
                </option>
              ))
            )}
          </select>
          <button
            type="button"
            onClick={() => setProviderModalOpen(true)}
            className="p-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="配置 AI 模型供应商与隐私脱敏策略"
          >
            <Settings className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label="关闭 AI 助手"
            title="关闭 AI 助手"
            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>
      </div>

      {/* 子模式切换条 */}
      <div className="flex items-center justify-between px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40">
        <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden text-[11px]">
          {(
            [
              ['chat', '对话 / NL2SQL'],
              ['assist', '释义 / 纠错'],
              ['convert', '异构程序体转换'],
            ] as const
          ).map(([id, label], idx) => (
            <button
              key={id}
              type="button"
              onClick={() => {
                setSubTab(id);
                if (id === 'assist' && !assistSQL && activeTab?.sql) {
                  setAssistSQL(activeTab.sql);
                }
              }}
              className={`px-2.5 py-1 cursor-pointer ${idx > 0 ? 'border-l border-[var(--border-subtle)]' : ''} ${
                subTab === id
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              {label}
            </button>
          ))}
        </div>

        {activeTab?.connName && (
          <span className="text-[10px] text-[var(--text-muted)] truncate max-w-[140px]" title={`${activeTab.connName} (${activeTab.driver})`}>
            上下文：{activeTab.connName}
          </span>
        )}
      </div>

      {/* ---- 模式 1：多轮对话 & NL2SQL ---- */}
      {subTab === 'chat' && (
        <>
          <div className="flex-1 min-h-0 overflow-y-auto p-3 space-y-3">
            {turns.length === 0 ? (
              <div className="py-10 text-center space-y-3 text-[var(--text-muted)]">
                <Bot className="w-9 h-9 mx-auto text-purple-400/70" />
                <div className="text-xs text-[var(--text-secondary)] font-medium">
                  自然语言生成 SQL · 执行计划优化 · 只读元数据工具探测
                </div>
                <div className="flex flex-wrap justify-center gap-1.5">
                  {[
                    '列出当前库所有表并分析核心实体关系',
                    '帮我写一条统计各部门员工数的 SQL',
                    '帮我新建一个 10.0.0.5:5432 PostgreSQL 测试库连接，库名 demo，用户 postgres',
                    '检查当前 SQL 是否存在索引失效风险',
                  ].map((sample) => (
                    <button
                      key={sample}
                      type="button"
                      onClick={() => setInput(sample)}
                      className="px-2.5 py-1 rounded-full border border-[var(--border-subtle)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
                    >
                      {sample}
                    </button>
                  ))}
                </div>
              </div>
            ) : (
              turns.map((t) => (
                <div
                  key={t.id}
                  className={`p-2.5 rounded-lg border space-y-2 ${
                    t.role === 'user'
                      ? 'bg-[var(--accent-primary)]/10 border-[var(--accent-primary)]/30 ml-6'
                      : 'bg-[var(--bg-canvas)] border-[var(--border-subtle)] mr-3'
                  }`}
                >
                  <div className="flex items-center justify-between text-[10px] text-[var(--text-muted)]">
                    <span className="font-semibold text-[var(--text-secondary)]">
                      {t.role === 'user' ? '您' : 'AI 助手'}
                    </span>
                    {t.meta && <span className="font-mono-code">{t.meta}</span>}
                  </div>

                  {/* Function Calling 工具轨迹可折叠审阅 */}
                  {t.toolTraces && t.toolTraces.length > 0 && (
                    <div className="rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[11px]">
                      <button
                        type="button"
                        onClick={() => setExpandedTrace((p) => ({ ...p, [t.id]: !p[t.id] }))}
                        className="w-full flex items-center gap-1.5 px-2 py-1 text-left text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                      >
                        {expandedTrace[t.id] ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        <Wrench className="w-3 h-3 text-purple-400" />
                        <span>已调用 {t.toolTraces.length} 次受控数据库工具</span>
                      </button>
                      {expandedTrace[t.id] && (
                        <div className="border-t border-[var(--border-subtle)] p-2 space-y-1.5 font-mono-code text-[10px]">
                          {t.toolTraces.map((tr, idx) => (
                            <div key={idx} className="space-y-0.5">
                              <div className="flex items-center gap-1.5">
                                <span className="text-[var(--accent-primary)] font-semibold">{tr.tool_name}</span>
                                {tr.blocked && (
                                  <span className="px-1 rounded bg-red-500/20 text-red-400">安全拦截</span>
                                )}
                              </div>
                              <div className="text-[var(--text-muted)] break-all">{tr.summary}</div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  )}

                  <div className="whitespace-pre-wrap leading-relaxed break-words">{t.content}</div>

                  {/* AI 生成或更新的 ER 关系图产物卡片（一键在工作台打开查看） */}
                  {t.erDiagramAction && (
                    <div className="p-2.5 rounded-lg border border-purple-500/40 bg-purple-500/8 space-y-1.5 text-[11px]">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5 font-medium text-purple-200 min-w-0">
                          <Network className="w-3.5 h-3.5 text-purple-400 shrink-0" />
                          <span className="truncate">
                            {t.erDiagramAction.action === 'updated' ? '已更新 ER 图' : '已创建 ER 图'}：{t.erDiagramAction.name}
                          </span>
                        </div>
                        <span className="text-[10px] text-[var(--text-muted)] shrink-0">
                          {t.erDiagramAction.node_count} 表 · {t.erDiagramAction.edge_count} 关系
                        </span>
                      </div>
                      {t.erDiagramAction.summary && (
                        <div className="text-[10.5px] text-[var(--text-secondary)] truncate">
                          {t.erDiagramAction.summary}
                        </div>
                      )}
                      <div className="flex justify-end">
                        <button
                          type="button"
                          onClick={() => {
                            const act = t.erDiagramAction!;
                            openSavedERDiagramTab({
                              id: act.diagram_id,
                              name: act.name,
                              conn_id: act.conn_id,
                              database: act.database,
                              schema: act.schema,
                              node_count: act.node_count,
                              edge_count: act.edge_count,
                              created_at_ms: Date.now(),
                              updated_at_ms: Date.now(),
                            });
                            setOpen(false);
                          }}
                          className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-purple-600 hover:bg-purple-500 text-white text-[11px] font-medium cursor-pointer"
                        >
                          <ArrowRight className="w-3 h-3" />
                          在工作台打开 ER 图
                        </button>
                      </div>
                    </div>
                  )}

                  {/* AI 生成的结构化连接草稿卡片（一键预填连接表单，人工确认补密保存） */}
                  {t.connectionDraft && (
                    <div className="p-2.5 rounded-lg border border-emerald-500/40 bg-emerald-500/5 space-y-2 text-[11px]">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5 font-medium text-emerald-300">
                          <Database className="w-3.5 h-3.5" />
                          <span>连接草稿：{t.connectionDraft.name}</span>
                        </div>
                        <span className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] font-mono-code text-[10px]">
                          {t.connectionDraft.driver}
                        </span>
                      </div>
                      <div className="grid grid-cols-2 gap-x-3 gap-y-0.5 text-[10px] text-[var(--text-secondary)] font-mono-code">
                        {t.connectionDraft.host && (
                          <div>
                            地址：{t.connectionDraft.host}
                            {t.connectionDraft.port ? `:${t.connectionDraft.port}` : ''}
                          </div>
                        )}
                        {t.connectionDraft.database && <div>库名：{t.connectionDraft.database}</div>}
                        {t.connectionDraft.username && <div>用户：{t.connectionDraft.username}</div>}
                        {t.connectionDraft.ssh?.host && (
                          <div>
                            SSH 隧道：{t.connectionDraft.ssh.username || 'root'}@{t.connectionDraft.ssh.host}:
                            {t.connectionDraft.ssh.port || 22}
                          </div>
                        )}
                      </div>
                      {t.connectionDraft.warnings?.length > 0 && (
                        <div className="text-[10px] text-amber-300 space-y-0.5">
                          {t.connectionDraft.warnings.map((w, idx) => (
                            <div key={idx}>• {w}</div>
                          ))}
                        </div>
                      )}
                      <button
                        type="button"
                        onClick={() => openConnectionDialogWithDraft(t.connectionDraft!)}
                        className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-emerald-600 hover:bg-emerald-500 text-white text-[11px] font-medium cursor-pointer"
                      >
                        <Database className="w-3 h-3" /> 填入并创建连接
                      </button>
                    </div>
                  )}

                  {/* 提取出的可执行 SQL 快捷动作与写操作人工审批提醒 */}
                  {t.extractedSQL && (
                    <div className="pt-1.5 border-t border-[var(--border-subtle)] space-y-1.5">
                      {t.requiresApproval && (
                        <div className="flex items-center gap-1 text-[10px] text-[var(--accent-warning)]">
                          <ShieldAlert className="w-3.5 h-3.5 shrink-0" />
                          检测到写操作 / DDL，已禁止自动执行，请审阅后手动插入编辑器确认运行
                        </div>
                      )}
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <button
                          type="button"
                          onClick={() => insertSQLToEditor(t.extractedSQL!)}
                          className="inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[11px] cursor-pointer"
                        >
                          <FilePlus2 className="w-3 h-3" /> 插入编辑器
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            void safeCopyText(t.extractedSQL!);
                            toast.info('已复制 SQL');
                          }}
                          className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                        >
                          <Copy className="w-3 h-3" /> 复制 SQL
                        </button>
                      </div>
                    </div>
                  )}
                </div>
              ))
            )}
            <div ref={listEndRef} />
          </div>

          <div className="shrink-0 p-2.5 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2">
            <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input
                  type="checkbox"
                  checked={enableTools}
                  onChange={(e) => setEnableTools(e.target.checked)}
                />
                允许 AI 自动调用只读工具（查表结构 / EXPLAIN / 脱敏查询）
              </label>
              {turns.length > 0 && (
                <button
                  type="button"
                  onClick={() => setTurns([])}
                  className="text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  清空对话
                </button>
              )}
            </div>
            <div className="flex gap-2">
              <textarea
                rows={2}
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && !e.shiftKey) {
                    e.preventDefault();
                    void handleSendChat();
                  }
                }}
                placeholder="用自然语言描述需求（Enter 发送，Shift+Enter 换行）..."
                className="flex-1 p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] resize-none focus:outline-none focus:border-[var(--accent-primary)]"
              />
              <button
                type="button"
                disabled={busy || !input.trim()}
                onClick={() => void handleSendChat()}
                className="px-3 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white flex items-center justify-center cursor-pointer disabled:opacity-45"
              >
                {busy ? <Loader2 className="w-4 h-4 animate-spin" /> : <Send className="w-4 h-4" />}
              </button>
            </div>
          </div>
        </>
      )}

      {/* ---- 模式 2：SQL 释义 / 报错修复 / FIM 续写 ---- */}
      {subTab === 'assist' && (
        <div className="flex-1 overflow-y-auto p-3 space-y-3">
          <div className="flex items-center gap-1.5">
            {(
              [
                ['explain', '逐句释义'],
                ['fix', '结合报错修复'],
                ['fim', 'FIM 智能续写'],
              ] as const
            ).map(([act, label]) => (
              <button
                key={act}
                type="button"
                onClick={() => setAssistAction(act)}
                className={`px-2.5 py-1 rounded border cursor-pointer ${
                  assistAction === act
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--text-primary)] font-medium'
                    : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          <label className="block space-y-1">
            <span className="text-[var(--text-secondary)]">待分析 SQL</span>
            <textarea
              rows={8}
              value={assistSQL}
              onChange={(e) => setAssistSQL(e.target.value)}
              placeholder="粘贴 SQL 或默认读取当前查询页签内容..."
              className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
            />
          </label>

          {assistAction === 'fix' && (
            <label className="block space-y-1">
              <span className="text-[var(--text-secondary)]">数据库报错原文（可选，填得越完整修复越精准）</span>
              <textarea
                rows={3}
                value={assistErr}
                onChange={(e) => setAssistErr(e.target.value)}
                placeholder="粘贴报错信息..."
                className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
            </label>
          )}

          <button
            type="button"
            disabled={busy}
            onClick={() => void handleRunAssist()}
            className="w-full inline-flex items-center justify-center gap-1.5 py-2 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer disabled:opacity-45"
          >
            {busy ? <Loader2 className="w-4 h-4 animate-spin" /> : <Sparkles className="w-4 h-4" />}
            开始 AI 分析
          </button>
        </div>
      )}

      {/* ---- 模式 3：异构程序体（存储过程/函数/触发器/视图）跨方言转换 ---- */}
      {subTab === 'convert' && (
        <div className="flex-1 overflow-y-auto p-3 space-y-3">
          <div className="grid grid-cols-3 gap-2 items-end">
            <label className="space-y-1">
              <span className="text-[var(--text-secondary)]">对象类型</span>
              <select
                value={convKind}
                onChange={(e) => setConvKind(e.target.value as typeof convKind)}
                className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
              >
                <option value="procedure">存储过程</option>
                <option value="function">自定义函数</option>
                <option value="trigger">触发器</option>
                <option value="view">视图</option>
                <option value="ddl">建表 DDL</option>
              </select>
            </label>
            <label className="space-y-1">
              <span className="text-[var(--text-secondary)]">源方言</span>
              <select
                value={convSrcDial}
                onChange={(e) => setConvSrcDial(e.target.value)}
                className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
              >
                {['oracle', 'mysql', 'sqlserver', 'postgres', 'kingbase', 'dm', 'opengauss', 'sqlite'].map((d) => (
                  <option key={d} value={d}>{d}</option>
                ))}
              </select>
            </label>
            <label className="space-y-1">
              <span className="text-[var(--text-secondary)] flex items-center gap-1">
                <ArrowRight className="w-3 h-3" /> 目标方言
              </span>
              <select
                value={convDstDial}
                onChange={(e) => setConvDstDial(e.target.value)}
                className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
              >
                {['kingbase', 'postgres', 'dm', 'opengauss', 'mysql', 'oracle', 'sqlserver', 'sqlite'].map((d) => (
                  <option key={d} value={d}>{d}</option>
                ))}
              </select>
            </label>
          </div>

          <label className="block space-y-1">
            <span className="text-[var(--text-secondary)]">源对象 SQL 源码</span>
            <textarea
              rows={11}
              value={convSQL}
              onChange={(e) => setConvSQL(e.target.value)}
              placeholder="粘贴 Oracle PL/SQL、MySQL 存储过程、MSSQL T-SQL 或触发器源码..."
              className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
            />
          </label>

          <button
            type="button"
            disabled={busy}
            onClick={() => void handleRunConvert()}
            className="w-full inline-flex items-center justify-center gap-1.5 py-2 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer disabled:opacity-45"
          >
            {busy ? <Loader2 className="w-4 h-4 animate-spin" /> : <Code2 className="w-4 h-4" />}
            AI 跨方言精确转换（含差异复核清单）
          </button>
        </div>
      )}
    </div>
  );
}
