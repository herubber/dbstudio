import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  Activity,
  ArrowLeftRight,
  Command,
  FilePlus2,
  GitCompareArrows,
  Moon,
  Network,
  PanelLeft,
  Plus,
  Search,
  Server,
  Sparkles,
  Sun,
  Terminal,
  X,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError } from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { useWorkbenchStore } from '@/entities/workbench/store';
import {
  closeWorkbenchTab,
  openCompareTab,
  openDBAMonitorTab,
  openNewQueryTab,
  openQuickNewQuery,
  openSavedERDiagramTab,
} from '@/features/connections/sessionActions';

interface PaletteAction {
  id: string;
  group: string;
  label: string;
  subtitle?: string;
  driver?: string;
  icon?: 'plus' | 'query' | 'theme' | 'sidebar' | 'tab' | 'close' | 'transfer' | 'jobs' | 'compare' | 'dba' | 'ai' | 'er';
  run: () => void;
}

/** 全局 Ctrl+K 命令面板（零外部依赖，全键盘导航） */
export function CommandPalette() {
  const open = useWorkbenchStore((s) => s.commandPaletteOpen);
  const setOpen = useWorkbenchStore((s) => s.setCommandPaletteOpen);
  const theme = useWorkbenchStore((s) => s.theme);
  const toggleTheme = useWorkbenchStore((s) => s.toggleTheme);
  const toggleSidebar = useWorkbenchStore((s) => s.toggleSidebar);
  const openConnectionDialog = useWorkbenchStore((s) => s.openConnectionDialog);
  const setHistoryDrawerOpen = useWorkbenchStore((s) => s.setHistoryDrawerOpen);
  const setJobDrawerOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const setAIDrawerOpen = useWorkbenchStore((s) => s.setAIDrawerOpen);
  const openQuickHelp = useWorkbenchStore((s) => s.openQuickHelp);
  const setAIProviderModalOpen = useWorkbenchStore((s) => s.setAIProviderModalOpen);
  const openTransferModal = useWorkbenchStore((s) => s.openTransferModal);
  const tabs = useWorkbenchStore((s) => s.tabs);
  const setActiveTab = useWorkbenchStore((s) => s.setActiveTab);
  const erRefreshNonce = useWorkbenchStore((s) => s.erRefreshNonce);

  const [query, setQuery] = useState('');
  const [selectedIdx, setSelectedIdx] = useState(0);

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
    enabled: open,
  });

  const savedERsQuery = useQuery({
    queryKey: ['saved-er-diagrams', erRefreshNonce],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/schema/er/saved');
      if (error || !data) throw new Error(extractApiError(error));
      return data.items;
    },
    enabled: open,
  });

  useEffect(() => {
    if (open) {
      setQuery('');
      setSelectedIdx(0);
    }
  }, [open]);

  const actions = useMemo<PaletteAction[]>(() => {
    const list: PaletteAction[] = [
      {
        id: 'quick-new-query',
        group: '工作台',
        label: '新建 SQL 查询（沿用对象树当前选中上下文）',
        subtitle: '自动绑定左侧树最后选中的连接 / 数据库 / 模式',
        icon: 'query',
        run: () => openQuickNewQuery(connsQuery.data ?? []),
      },
      {
        id: 'new-conn',
        group: '工作台',
        label: '新建数据库连接',
        subtitle: '打开 47 方言分类连接配置向导',
        icon: 'plus',
        run: () => openConnectionDialog(null),
      },
      {
        id: 'open-quick-help',
        group: '快捷帮助',
        label: '打开快捷帮助中心 (F1)',
        subtitle: '时间时区对比 / 固定偏移 vs 列变换 / 存储过程调试 / 反代保活配置',
        icon: 'tab',
        run: () => openQuickHelp(),
      },
      {
        id: 'help-temporal-tz',
        group: '快捷帮助',
        label: '帮助：时间时区比对与固定偏移 vs time_shift 对比',
        subtitle: '一眼看懂 wall_clock / assume_tz(+08:00) / -480 是否改写写入值',
        icon: 'compare',
        run: () => openQuickHelp('compare-temporal-tz'),
      },
      {
        id: 'help-proxy-reconnect',
        group: '快捷帮助',
        label: '帮助：反向代理部署与自动重连保活配置',
        subtitle: 'Nginx/Caddy WebSocket 配置片段与断连宽限期说明',
        icon: 'dba',
        run: () => openQuickHelp('proxy-reconnect'),
      },
      {
        id: 'open-ai-assistant',
        group: 'AI 智能助手',
        label: '打开 AI 数据库智能助手（NL2SQL / 优化 / 程序体转换）',
        subtitle: '支持多供应商与内网 Ollama/vLLM、分级数据脱敏与受控只读工具探测',
        icon: 'ai',
        run: () => setAIDrawerOpen(true),
      },
      {
        id: 'open-ai-settings',
        group: 'AI 智能助手',
        label: '配置 AI 模型供应商与隐私脱敏策略',
        subtitle: '管理 DeepSeek / 通义千问 / 豆包方舟 / OpenAI / Anthropic / Gemini / Ollama',
        icon: 'ai',
        run: () => setAIProviderModalOpen(true),
      },
      {
        id: 'open-dba-activity',
        group: 'DBA 运维',
        label: '打开服务器实时监控（会话与锁 / 用户权限 / 系统参数）',
        subtitle: '定位慢查询与锁等待阻塞链、支持取消/强杀会话与参数检索',
        icon: 'dba',
        run: () => openDBAMonitorTab({ initialTab: 'activity' }),
      },
      {
        id: 'open-dba-tasks',
        group: 'DBA 运维',
        label: '打开定期任务与自动备份计划管理器',
        subtitle: '内置 Cron 调度、.dbbak 滚动保留策略、支持系统 Crontab 无常驻触发',
        icon: 'dba',
        run: () => openDBAMonitorTab({ initialTab: 'tasks' }),
      },
      {
        id: 'open-schema-compare',
        group: '双向比对',
        label: '打开双向比对工作室（结构比对 / 同步）',
        subtitle: '同/异构数据库结构两步制对比、风险分级与同步 DDL 应用',
        icon: 'compare',
        run: () => openCompareTab({ mode: 'schema' }),
      },
      {
        id: 'open-data-compare',
        group: '双向比对',
        label: '打开双向比对工作室（数据比对 / 裁决同步）',
        subtitle: '异构库 / 文件 / .dbbak 统一比对、逐行裁决改值与后台增量同步',
        icon: 'compare',
        run: () => openCompareTab({ mode: 'data' }),
      },
      {
        id: 'open-transfer',
        group: '数据搬运',
        label: '打开数据搬运工作室（导出 / 导入 / 备份 / 恢复 / 传输）',
        subtitle: '支持 Excel/CSV/JSON/SQL 大表导出、.dbbak 强语义备份恢复与跨库在线直传',
        icon: 'transfer',
        run: () => openTransferModal({ initialTab: 'export' }),
      },
      {
        id: 'open-jobs',
        group: '数据搬运',
        label: '打开后台任务中心 (Job Center)',
        subtitle: '查看实时搬运进度、吞吐速率、阶段日志与产物下载',
        icon: 'jobs',
        run: () => setJobDrawerOpen(true),
      },
      {
        id: 'open-history',
        group: '工作台',
        label: '打开 SQL 执行历史与常用收藏夹',
        subtitle: '检索近期执行过的 SQL、管理常用 SQL 片段',
        icon: 'query',
        run: () => setHistoryDrawerOpen(true),
      },
      {
        id: 'toggle-theme',
        group: '工作台',
        label: theme === 'dark' ? '切换为浅色主题 (Light)' : '切换为暗色主题 (Dark)',
        subtitle: '立即生效并持久化到本地',
        icon: 'theme',
        run: () => toggleTheme(),
      },
      {
        id: 'toggle-sidebar',
        group: '工作台',
        label: '展开 / 折叠左侧数据库导航树',
        icon: 'sidebar',
        run: () => toggleSidebar(),
      },
    ];

    if (tabs.length > 0) {
      list.push({
        id: 'close-all-tabs',
        group: '工作台',
        label: '关闭全部查询页签并释放会话',
        subtitle: `当前共 ${tabs.length} 个页签`,
        icon: 'close',
        run: () => {
          for (const t of tabs) {
            void closeWorkbenchTab(t.id);
          }
        },
      });
    }

    for (const er of savedERsQuery.data ?? []) {
      const scope = [er.conn_name, er.database, er.schema].filter(Boolean).join(' / ');
      list.push({
        id: `saved-er-${er.id}`,
        group: '已保存 ER 图',
        label: `打开 ER 图：${er.name}`,
        subtitle: `${scope ? `${scope} · ` : ''}${er.node_count} 张表 · ${er.edge_count} 条连线`,
        driver: er.driver || undefined,
        icon: 'er',
        run: () => openSavedERDiagramTab(er),
      });
    }

    for (const c of connsQuery.data ?? []) {
      list.push({
        id: `query-conn-${c.conn_id}`,
        group: '快速新建查询',
        label: `在「${c.name}」新建查询页签`,
        subtitle: `${c.driver}${c.database ? ` · ${c.database}` : ''}`,
        driver: c.driver,
        icon: 'query',
        run: () => openNewQueryTab(c, c.database ?? ''),
      });
    }

    for (const t of tabs) {
      list.push({
        id: `switch-tab-${t.id}`,
        group: '切换页签',
        label: t.title,
        subtitle: `${t.connName}${t.database ? ` / ${t.database}` : ''}`,
        driver: t.driver,
        icon: 'tab',
        run: () => setActiveTab(t.id),
      });
    }

    const q = query.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (a) =>
        a.label.toLowerCase().includes(q) ||
        (a.subtitle ?? '').toLowerCase().includes(q) ||
        a.group.toLowerCase().includes(q),
    );
  }, [
    openConnectionDialog,
    openTransferModal,
    setJobDrawerOpen,
    setHistoryDrawerOpen,
    setAIDrawerOpen,
    setAIProviderModalOpen,
    theme,
    toggleTheme,
    toggleSidebar,
    tabs,
    connsQuery.data,
    savedERsQuery.data,
    setActiveTab,
    query,
  ]);

  useEffect(() => {
    setSelectedIdx(0);
  }, [query]);

  if (!open) return null;

  const execute = (action?: PaletteAction) => {
    if (!action) return;
    setOpen(false);
    action.run();
  };

  return (
    <div
      className="fixed inset-0 z-[100] bg-black/50 backdrop-blur-[1px] flex items-start justify-center pt-[14vh] px-4"
      onClick={() => setOpen(false)}
    >
      <div
        className="w-full max-w-xl rounded-xl border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl overflow-hidden flex flex-col"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center gap-2.5 px-3.5 py-2.5 border-b border-[var(--border-subtle)]">
          <Search className="w-4 h-4 text-[var(--text-muted)] shrink-0" />
          <input
            autoFocus
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Escape') {
                setOpen(false);
              } else if (e.key === 'ArrowDown') {
                e.preventDefault();
                setSelectedIdx((i) => Math.min(actions.length - 1, i + 1));
              } else if (e.key === 'ArrowUp') {
                e.preventDefault();
                setSelectedIdx((i) => Math.max(0, i - 1));
              } else if (e.key === 'Enter') {
                e.preventDefault();
                execute(actions[selectedIdx]);
              }
            }}
            placeholder="输入命令、连接名或页签标题...（↑↓ 选择，Enter 执行，Esc 关闭）"
            className="flex-1 bg-transparent text-sm text-[var(--text-primary)] placeholder:text-[var(--text-muted)] focus:outline-none"
          />
          <kbd className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] text-[10px] text-[var(--text-muted)]">
            ESC
          </kbd>
        </div>

        <div className="max-h-80 overflow-y-auto py-1.5">
          {actions.length === 0 ? (
            <div className="py-8 text-center text-xs text-[var(--text-muted)]">未匹配到任何命令</div>
          ) : (
            actions.map((item, idx) => {
              const active = idx === selectedIdx;
              return (
                <button
                  key={item.id}
                  type="button"
                  onMouseEnter={() => setSelectedIdx(idx)}
                  onClick={() => execute(item)}
                  className={`w-full flex items-center gap-2.5 px-3.5 py-2 text-left text-xs cursor-pointer ${
                    active ? 'bg-[var(--bg-active)] text-[var(--text-primary)]' : 'text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                  }`}
                >
                  {item.driver ? (
                    <DialectBadge driver={item.driver} size="xs" />
                  ) : item.icon === 'plus' ? (
                    <Plus className="w-4 h-4 text-[var(--accent-primary)] shrink-0" />
                  ) : item.icon === 'theme' ? (
                    theme === 'dark' ? (
                      <Sun className="w-4 h-4 text-[var(--accent-warning)] shrink-0" />
                    ) : (
                      <Moon className="w-4 h-4 text-[var(--accent-primary)] shrink-0" />
                    )
                  ) : item.icon === 'sidebar' ? (
                    <PanelLeft className="w-4 h-4 text-[var(--text-secondary)] shrink-0" />
                  ) : item.icon === 'close' ? (
                    <X className="w-4 h-4 text-[var(--accent-danger)] shrink-0" />
                  ) : item.icon === 'ai' ? (
                    <Sparkles className="w-4 h-4 text-purple-400 shrink-0" />
                  ) : item.icon === 'dba' ? (
                    <Server className="w-4 h-4 text-emerald-400 shrink-0" />
                  ) : item.icon === 'compare' ? (
                    <GitCompareArrows className="w-4 h-4 text-purple-400 shrink-0" />
                  ) : item.icon === 'transfer' ? (
                    <ArrowLeftRight className="w-4 h-4 text-[var(--accent-primary)] shrink-0" />
                  ) : item.icon === 'jobs' ? (
                    <Activity className="w-4 h-4 text-[var(--accent-success)] shrink-0" />
                  ) : item.icon === 'er' ? (
                    <Network className="w-4 h-4 text-emerald-400 shrink-0" />
                  ) : item.icon === 'query' ? (
                    <FilePlus2 className="w-4 h-4 text-[var(--accent-primary)] shrink-0" />
                  ) : (
                    <Terminal className="w-4 h-4 text-[var(--text-secondary)] shrink-0" />
                  )}

                  <div className="flex-1 min-w-0">
                    <div className="font-medium truncate">{item.label}</div>
                    {item.subtitle && (
                      <div className="text-[11px] text-[var(--text-secondary)] truncate">{item.subtitle}</div>
                    )}
                  </div>
                  <span className="text-[10px] px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] shrink-0">
                    {item.group}
                  </span>
                </button>
              );
            })
          )}
        </div>

        <div className="flex items-center justify-between px-3.5 py-1.5 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 text-[10px] text-[var(--text-muted)]">
          <span className="inline-flex items-center gap-1">
            <Command className="w-3 h-3" /> DBStudio 命令面板
          </span>
          <span>共 {actions.length} 项可用操作</span>
        </div>
      </div>
    </div>
  );
}
