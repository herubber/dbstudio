import { lazy, Suspense, useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  Activity,
  AlertTriangle,
  ArrowLeftRight,
  Clock,
  Code2,
  Command,
  Database,
  FileCode2,
  GitCompareArrows,
  HelpCircle,
  Lock,
  Moon,
  Network,
  PanelLeft,
  Plus,
  RefreshCw,
  Server,
  Shield,
  ShieldCheck,
  Sparkles,
  Sun,
  Table2,
  TableProperties,
  X,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { streamWS } from '@/shared/api/wsClient';
import { extractApiError } from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { FeedbackHost } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { ConnectionDialog } from '@/features/connections/ConnectionDialog';
import { NavigationTree } from '@/features/connections/NavigationTree';
import { SourceViewerDialog } from '@/features/connections/SourceViewerDialog';
import {
  closeWorkbenchTab,
  openCompareTab,
  openDBAMonitorTab,
  openNewQueryTab,
  openQuickNewQuery,
  resolveNewQueryTarget,
} from '@/features/connections/sessionActions';
import { QueryWorkspace } from '@/features/query-workspace/QueryWorkspace';
import { initWSQueryBridge, useWSConnectionStore } from '@/features/query-workspace/wsQueryBridge';
import { TextOutputWorkspace } from '@/features/result-grid/TextOutputWorkspace';
import { TableDesignerWorkspace } from '@/features/table-designer/TableDesignerWorkspace';
import { ERDiagramWorkspace } from '@/features/er-diagram/ERDiagramWorkspace';
import { HistoryDrawer } from '@/features/history/HistoryDrawer';
import { JobCenterDrawer } from '@/features/jobs/JobCenterDrawer';
import { useJobStore } from '@/features/jobs/jobStore';
import { DataTransferModal } from '@/features/pipeline/DataTransferModal';
import { CompareWorkspace } from '@/features/compare/CompareWorkspace';
import { ServerMonitorWorkspace } from '@/features/dba/ServerMonitorWorkspace';
import { RoutineStudioWorkspace } from '@/features/routine-studio/RoutineStudioWorkspace';
import { AIAssistantDrawer } from '@/features/ai/AIAssistantDrawer';
import { AIProviderModal } from '@/features/ai/AIProviderModal';
import { AuthGate, useAuthStore } from '@/features/auth/AuthGate';
import { SecurityMcpModal } from '@/features/settings/SecurityMcpModal';
import { MCPGrantApprovalModal } from '@/features/settings/MCPGrantApprovalModal';
import { CommandPalette } from './CommandPalette';
import { StatusBar } from './StatusBar';

/** 帮助抽屉与帮助文案按需懒加载，未打开前不占主包体积 */
const QuickHelpDrawer = lazy(() => import('@/features/help/QuickHelpDrawer'));

interface TabContextMenu {
  x: number;
  y: number;
  tabId: string;
}

/** DBStudio 主应用入口（外层由单密码访问门禁保护，验证通过后挂载完整工作台） */
export function App() {
  const theme = useWorkbenchStore((s) => s.theme);
  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
  }, [theme]);

  return (
    <AuthGate>
      <WorkbenchShell />
    </AuthGate>
  );
}

/** DBStudio 主工作台壳层（全离线单二进制 IDE 布局） */
function WorkbenchShell() {
  const theme = useWorkbenchStore((s) => s.theme);
  const toggleTheme = useWorkbenchStore((s) => s.toggleTheme);
  const sidebarOpen = useWorkbenchStore((s) => s.sidebarOpen);
  const sidebarWidth = useWorkbenchStore((s) => s.sidebarWidth);
  const toggleSidebar = useWorkbenchStore((s) => s.toggleSidebar);
  const setSidebarWidth = useWorkbenchStore((s) => s.setSidebarWidth);
  const openConnectionDialog = useWorkbenchStore((s) => s.openConnectionDialog);
  const setCommandPaletteOpen = useWorkbenchStore((s) => s.setCommandPaletteOpen);
  const setHistoryDrawerOpen = useWorkbenchStore((s) => s.setHistoryDrawerOpen);
  const setJobDrawerOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const setAIDrawerOpen = useWorkbenchStore((s) => s.setAIDrawerOpen);
  const setSecurityModalOpen = useWorkbenchStore((s) => s.setSecurityModalOpen);
  const openMCPGrantModal = useWorkbenchStore((s) => s.openMCPGrantModal);

  // 进入工作台后自动检测 URL 短链审批参数 (?grant=grt_xxx 或 ?open=mcp-grant) 并弹出人类确认卡片
  useEffect(() => {
    if (typeof window === 'undefined') return;
    const params = new URLSearchParams(window.location.search);
    const grantId = params.get('grant')?.trim();
    if (grantId) {
      openMCPGrantModal({ mode: 'grant', requestId: grantId });
      return;
    }
    if (params.get('open') === 'mcp-grant') {
      openMCPGrantModal({ mode: 'paste' });
    }
  }, [openMCPGrantModal]);
  const openQuickHelp = useWorkbenchStore((s) => s.openQuickHelp);
  const helpDrawerOpen = useWorkbenchStore((s) => s.helpDrawerOpen);
  const openTransferModal = useWorkbenchStore((s) => s.openTransferModal);
  const authStatus = useAuthStore((s) => s.status);
  const markLocked = useAuthStore((s) => s.markLocked);
  const activeJobCount = useJobStore(
    (s) => s.jobs.filter((j) => j.status === 'pending' || j.status === 'running').length,
  );

  const tabs = useWorkbenchStore((s) => s.tabs);
  const activeTabId = useWorkbenchStore((s) => s.activeTabId);
  const setActiveTab = useWorkbenchStore((s) => s.setActiveTab);
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const selectedTreeContext = useWorkbenchStore((s) => s.selectedTreeContext);
  const openedDatabases = useWorkbenchStore((s) => s.openedDatabases);
  const wsStatus = useWSConnectionStore((s) => s.status);
  const wsHasEverConnected = useWSConnectionStore((s) => s.hasEverConnected);

  const [tabCtxMenu, setTabCtxMenu] = useState<TabContextMenu | null>(null);
  const [renamingTab, setRenamingTab] = useState<{ id: string; draft: string } | null>(null);

  const startRenameTab = (tabId: string) => {
    const target = useWorkbenchStore.getState().tabs.find((t) => t.id === tabId);
    if (!target) return;
    setRenamingTab({ id: tabId, draft: target.title });
  };

  const commitRenameTab = () => {
    if (!renamingTab) return;
    const trimmed = renamingTab.draft.trim();
    if (trimmed) {
      updateTab(renamingTab.id, { title: trimmed, customTitle: true });
    }
    setRenamingTab(null);
  };

  // 读取连接列表（用于欢迎页与顶部一键新建查询）
  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
  });

  // 初始化主题 DOM 属性与全局 WS 实时流桥接
  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
  }, [theme]);

  useEffect(() => {
    return initWSQueryBridge();
  }, []);

  // 注册全局快捷键 Ctrl+K / Cmd+K（命令面板）与 F1（快捷帮助中心）
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setCommandPaletteOpen(!useWorkbenchStore.getState().commandPaletteOpen);
        return;
      }
      if (e.key === 'F1') {
        e.preventDefault();
        const st = useWorkbenchStore.getState();
        if (st.helpDrawerOpen) {
          st.closeQuickHelp();
        } else {
          st.openQuickHelp();
        }
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [setCommandPaletteOpen]);

  useEffect(() => {
    if (!tabCtxMenu) return;
    const onClick = () => setTabCtxMenu(null);
    window.addEventListener('click', onClick);
    return () => window.removeEventListener('click', onClick);
  }, [tabCtxMenu]);

  const activeTab = tabs.find((t) => t.id === activeTabId) ?? null;

  const handleStartSidebarResize = (e: React.MouseEvent) => {
    e.preventDefault();
    const startX = e.clientX;
    const startW = sidebarWidth;
    const onMove = (ev: MouseEvent) => {
      setSidebarWidth(startW + (ev.clientX - startX));
    };
    const onUp = () => {
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('mouseup', onUp);
    };
    window.addEventListener('mousemove', onMove);
    window.addEventListener('mouseup', onUp);
  };

  const quickQueryTarget = (() => {
    void selectedTreeContext;
    void openedDatabases;
    void activeTabId;
    return resolveNewQueryTarget(connsQuery.data ?? []);
  })();

  const quickQueryTooltip = quickQueryTarget
    ? `新建查询（${quickQueryTarget.conn.name}${
        quickQueryTarget.database
          ? ` / ${quickQueryTarget.database}${quickQueryTarget.schema ? `.${quickQueryTarget.schema}` : ''}`
          : ''
      }）`
    : '新建查询';

  const handleQuickNewQuery = () => {
    openQuickNewQuery(connsQuery.data ?? []);
  };

  const handleCloseOtherTabs = async (keepId: string) => {
    const toClose = tabs.filter((t) => t.id !== keepId);
    for (const t of toClose) {
      await closeWorkbenchTab(t.id);
    }
  };

  const handleCloseAllTabs = async () => {
    const snapshot = [...tabs];
    for (const t of snapshot) {
      await closeWorkbenchTab(t.id);
    }
  };

  return (
    <div className="h-screen w-screen flex flex-col overflow-hidden bg-[var(--bg-canvas)] text-[var(--text-primary)]">
      {/* 顶部工作台标题与快捷工具栏 */}
      <header className="h-10 shrink-0 flex items-center justify-between px-3 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] select-none">
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={toggleSidebar}
            className="p-1.5 rounded-md hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="折叠 / 展开左侧对象树"
          >
            <PanelLeft className="w-4 h-4" />
          </button>

          <div className="flex items-center gap-2 pr-1">
            <span className="w-6 h-6 rounded-md bg-[var(--accent-primary)] text-white inline-flex items-center justify-center font-bold text-xs shadow-sm">
              DB
            </span>
            <span className="font-semibold text-sm tracking-tight">DBStudio</span>
          </div>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => setAIDrawerOpen(true)}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-purple-500/40 bg-purple-500/12 hover:bg-purple-500/22 text-xs text-purple-300 font-medium cursor-pointer"
            title="打开 AI 数据库智能助手（NL2SQL / 执行计划优化 / 异构程序体转换 / 只读工具探测）"
          >
            <Sparkles className="w-3.5 h-3.5 text-purple-400" />
            <span className="hidden sm:inline">AI 助手</span>
          </button>

          <button
            type="button"
            onClick={() =>
              openDBAMonitorTab({
                initialTab: 'activity',
                connId: activeTab?.connId,
                connName: activeTab?.connName,
                driver: activeTab?.driver,
                database: activeTab?.database,
              })
            }
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="打开深度 DBA 运维与定期任务（会话锁监控 / 用户权限 / 服务器参数 / 备份计划）"
          >
            <Server className="w-3.5 h-3.5 text-emerald-400" />
            <span className="hidden sm:inline">DBA 运维</span>
          </button>

          <button
            type="button"
            onClick={() => openCompareTab({ mode: 'schema', connId: activeTab?.connId, database: activeTab?.database, schema: activeTab?.schema })}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="打开双向比对工作室（结构两步制比对 / 主键流式数据比对）"
          >
            <GitCompareArrows className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            <span className="hidden sm:inline">双向比对</span>
          </button>

          <button
            type="button"
            onClick={() => openTransferModal({ initialTab: 'export' })}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="打开 7 合 1 数据搬运工作室（导出 / 导入 / .dbbak 备份恢复 / 跨库传输）"
          >
            <ArrowLeftRight className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            <span className="hidden sm:inline">数据搬运</span>
          </button>

          <button
            type="button"
            onClick={() => setJobDrawerOpen(true)}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="打开后台任务中心 (Job Center)"
          >
            <Activity
              className={`w-3.5 h-3.5 ${
                activeJobCount > 0 ? 'text-[var(--accent-primary)] animate-pulse' : 'text-[var(--accent-primary)]'
              }`}
            />
            <span className="hidden sm:inline">任务中心</span>
            {activeJobCount > 0 && (
              <span className="px-1.5 py-0.2 rounded-full bg-[var(--accent-primary)] text-white text-[10px] font-semibold">
                {activeJobCount}
              </span>
            )}
          </button>

          <button
            type="button"
            onClick={() => setHistoryDrawerOpen(true)}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="打开 SQL 执行历史与常用片段收藏夹"
          >
            <Clock className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
            <span className="hidden sm:inline">历史 / 收藏</span>
          </button>

          <button
            type="button"
            onClick={() => setCommandPaletteOpen(true)}
            className="inline-flex items-center gap-2 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] cursor-pointer"
            title="打开命令面板 (Ctrl+K)"
          >
            <Command className="w-3.5 h-3.5" />
            <span className="hidden sm:inline">命令面板</span>
            <kbd className="px-1 py-0.2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] text-[10px]">
              Ctrl+K
            </kbd>
          </button>

          <button
            type="button"
            onClick={() => setSecurityModalOpen(true)}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="访问安全（免账号单密码保护）与内置 MCP Server 外部 AI 接入配置"
          >
            {authStatus.enabled ? (
              <ShieldCheck className="w-3.5 h-3.5 text-emerald-400" />
            ) : (
              <Shield className="w-3.5 h-3.5 text-[var(--text-secondary)]" />
            )}
            <span className="hidden sm:inline">
              {authStatus.enabled && authStatus.user?.username ? authStatus.user.username : '安全 / MCP'}
            </span>
          </button>

          {authStatus.enabled && (
            <button
              type="button"
              onClick={async () => {
                await apiClient.POST('/api/v1/auth/logout');
                markLocked();
              }}
              className="p-1.5 rounded-md border border-emerald-500/35 bg-emerald-500/10 hover:bg-emerald-500/20 text-emerald-300 cursor-pointer"
              title="立即锁定工作台（退出登录）"
            >
              <Lock className="w-3.5 h-3.5" />
            </button>
          )}

          <button
            type="button"
            onClick={() => openQuickHelp()}
            className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="打开 DBStudio 快捷帮助中心（对比说明 / 避坑指南 / 快捷键，按 F1 开关）"
          >
            <HelpCircle className="w-3.5 h-3.5 text-sky-400" />
            <span className="hidden sm:inline">快捷帮助</span>
          </button>

          <button
            type="button"
            onClick={toggleTheme}
            className="p-1.5 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title={theme === 'dark' ? '切换为浅色主题' : '切换为暗色主题'}
          >
            {theme === 'dark' ? <Sun className="w-4 h-4 text-[var(--accent-warning)]" /> : <Moon className="w-4 h-4 text-[var(--accent-primary)]" />}
          </button>
        </div>
      </header>

      {/* 主体分栏：左侧对象导航树 + 右侧多页签工作区 */}
      <div className="flex-1 min-h-0 flex overflow-hidden">
        {sidebarOpen && (
          <>
            <aside
              style={{ width: sidebarWidth }}
              className="shrink-0 h-full border-r border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-hidden"
            >
              <NavigationTree />
            </aside>
            <div
              onMouseDown={handleStartSidebarResize}
              className="w-1 shrink-0 cursor-col-resize hover:bg-[var(--accent-primary)]/70 transition-colors"
              title="拖拽调整导航栏宽度"
            />
          </>
        )}

        <main className="flex-1 min-w-0 flex flex-col overflow-hidden bg-[var(--bg-canvas)]">
          {/* 全局 WS 断线提示条（仅在首次建连成功后再发生断连时显示，恢复后自动消失） */}
          {wsHasEverConnected && wsStatus !== 'open' && (
            <div className="shrink-0 flex items-center justify-between gap-2 px-3 py-1 bg-amber-500/15 border-b border-amber-500/35 text-xs text-amber-300">
              <div className="flex items-center gap-2 min-w-0">
                <AlertTriangle className="w-3.5 h-3.5 shrink-0 text-amber-400" />
                <span className="truncate">
                  {wsStatus === 'connecting'
                    ? '正在重新连接服务端实时通道，连上后将自动恢复全部页签与 5 分钟宽限期内的未提交事务...'
                    : '与服务端实时通道已断开，正在自动重连（SQL 草稿已保留，连上后自动认领全部页签）'}
                </span>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                <button
                  type="button"
                  onClick={() => openQuickHelp('proxy-reconnect')}
                  className="text-[11px] text-sky-400 hover:underline cursor-pointer"
                >
                  反代保活说明
                </button>
                <button
                  type="button"
                  onClick={() => streamWS.forceReconnect()}
                  className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-amber-500/25 hover:bg-amber-500/35 text-amber-200 font-medium cursor-pointer"
                >
                  <RefreshCw className={`w-3 h-3 ${wsStatus === 'connecting' ? 'animate-spin' : ''}`} />
                  立即重连
                </button>
              </div>
            </div>
          )}

          {/* 多页签栏 */}
          {tabs.length > 0 && (
            <div className="h-9 shrink-0 flex items-center gap-0.5 px-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-x-auto select-none">
              {tabs.map((t) => {
                const isActive = t.id === activeTabId;
                const inTx = t.tx.state !== 'idle';
                return (
                  <div
                    key={t.id}
                    onClick={() => setActiveTab(t.id)}
                    onContextMenu={(e) => {
                      e.preventDefault();
                      setTabCtxMenu({ x: e.clientX, y: e.clientY, tabId: t.id });
                    }}
                    className={`group flex items-center gap-1.5 h-7 px-2.5 rounded-t-md border-t border-x text-xs cursor-pointer shrink-0 max-w-[220px] ${
                      isActive
                        ? 'bg-[var(--bg-canvas)] border-[var(--border-strong)] text-[var(--text-primary)] font-medium'
                        : 'bg-transparent border-transparent text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                    title={`${t.connName}${t.database ? ` / ${t.database}` : ''} (${t.driver})`}
                  >
                    {t.kind === 'text' ? (
                      <FileCode2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                    ) : t.kind === 'table-designer' ? (
                      <TableProperties className="w-3.5 h-3.5 text-[var(--accent-warning)] shrink-0" />
                    ) : t.kind === 'er-diagram' ? (
                      <Network className="w-3.5 h-3.5 text-emerald-400 shrink-0" />
                    ) : t.kind === 'compare' ? (
                      <GitCompareArrows className="w-3.5 h-3.5 text-purple-400 shrink-0" />
                    ) : t.kind === 'dba-monitor' ? (
                      <Server className="w-3.5 h-3.5 text-emerald-400 shrink-0" />
                    ) : t.kind === 'routine-editor' ? (
                      <Code2 className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                    ) : (
                      <DialectBadge driver={t.driver} size="xs" />
                    )}
                    {t.kind === 'table-data' && (
                      <Table2 className="w-3 h-3 text-[var(--accent-primary)] shrink-0" />
                    )}
                    {renamingTab?.id === t.id ? (
                      <input
                        type="text"
                        autoFocus
                        value={renamingTab.draft}
                        onClick={(e) => e.stopPropagation()}
                        onDoubleClick={(e) => e.stopPropagation()}
                        onChange={(e) =>
                          setRenamingTab((prev) => (prev ? { ...prev, draft: e.target.value } : null))
                        }
                        onBlur={commitRenameTab}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter') {
                            e.preventDefault();
                            commitRenameTab();
                          } else if (e.key === 'Escape') {
                            e.preventDefault();
                            setRenamingTab(null);
                          }
                        }}
                        className="w-32 px-1 py-0 text-xs rounded border border-[var(--accent-primary)] bg-[var(--bg-input)] text-[var(--text-primary)] focus:outline-none"
                      />
                    ) : (
                      <span
                        className="truncate"
                        onDoubleClick={(e) => {
                          e.stopPropagation();
                          startRenameTab(t.id);
                        }}
                        title={`${t.title}（双击可重命名页签）`}
                      >
                        {t.title}
                      </span>
                    )}
                    {inTx && (
                      <span
                        className="w-1.5 h-1.5 rounded-full bg-[var(--accent-warning)] animate-pulse shrink-0"
                        title="此页签有未提交事务"
                      />
                    )}
                    {t.kind !== 'text' && t.kind !== 'compare' && t.kind !== 'dba-monitor' && (
                      t.sessionStatus === 'disconnected' ? (
                        <span
                          className="w-1.5 h-1.5 rounded-full bg-[var(--text-muted)] shrink-0"
                          title="此页签已断开连接"
                        />
                      ) : t.sessionStatus === 'failed' ? (
                        <span
                          className="w-1.5 h-1.5 rounded-full bg-[var(--accent-danger)] shrink-0"
                          title={t.sessionError || '此页签连接失败，点击进入后可重试'}
                        />
                      ) : t.sessionStatus === 'connecting' ? (
                        <span
                          className="w-1.5 h-1.5 rounded-full bg-[var(--accent-warning)] animate-pulse shrink-0"
                          title="此页签正在建立或恢复会话..."
                        />
                      ) : wsHasEverConnected && wsStatus !== 'open' ? (
                        <span
                          className="w-1.5 h-1.5 rounded-full bg-amber-400 animate-pulse shrink-0"
                          title="实时通道已断开，等待 WS 自动重连并恢复此页签"
                        />
                      ) : null
                    )}
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        void closeWorkbenchTab(t.id);
                      }}
                      className="p-0.5 rounded hover:bg-[var(--bg-hover)] opacity-60 group-hover:opacity-100 cursor-pointer shrink-0"
                      title="关闭页签并释放会话"
                    >
                      <X className="w-3 h-3" />
                    </button>
                  </div>
                );
              })}
              {/* 多页签栏末尾极简 + 新建查询入口（侧边栏折叠时亦能一键触发 Navicat 上下文新建查询） */}
              <button
                type="button"
                onClick={handleQuickNewQuery}
                className="ml-0.5 p-1.5 rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer shrink-0"
                title={quickQueryTooltip}
                aria-label="新建查询"
              >
                <Plus className="w-3.5 h-3.5" />
              </button>
            </div>
          )}

          {/* 激活页签工作区 或 欢迎引导页（双向比对/设计表/ER图/DBA监控保活挂载，切页签状态零丢失） */}
          <div className="flex-1 min-h-0 overflow-hidden relative">
            {tabs
              .filter(
                (t) =>
                  t.kind === 'compare' ||
                  t.kind === 'table-designer' ||
                  t.kind === 'er-diagram' ||
                  t.kind === 'dba-monitor' ||
                  t.kind === 'routine-editor',
              )
              .map((t) => {
                const isActive = t.id === activeTabId;
                return (
                  <div key={t.id} className={isActive ? 'h-full w-full' : 'hidden'}>
                    {t.kind === 'compare' ? (
                      <CompareWorkspace tab={t} />
                    ) : t.kind === 'table-designer' ? (
                      <TableDesignerWorkspace tab={t} />
                    ) : t.kind === 'er-diagram' ? (
                      <ERDiagramWorkspace tab={t} />
                    ) : t.kind === 'routine-editor' ? (
                      <RoutineStudioWorkspace tab={t} />
                    ) : (
                      <ServerMonitorWorkspace tab={t} />
                    )}
                  </div>
                );
              })}

            {activeTab ? (
              activeTab.kind === 'compare' ||
              activeTab.kind === 'table-designer' ||
              activeTab.kind === 'er-diagram' ||
              activeTab.kind === 'dba-monitor' ||
              activeTab.kind === 'routine-editor' ? null : activeTab.kind === 'text' ? (
                <TextOutputWorkspace key={activeTab.id} tab={activeTab} />
              ) : (
                <QueryWorkspace key={activeTab.id} tab={activeTab} />
              )
            ) : (
              <div className="h-full flex items-center justify-center p-6 overflow-y-auto">
                <div className="max-w-2xl w-full space-y-6">
                  <div className="space-y-2">
                    <div className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] text-xs font-medium">
                      <Sparkles className="w-3.5 h-3.5" />
                      全离线 · 跨平台 · 47 方言通用查询分析器
                    </div>
                    <h1 className="text-2xl font-bold tracking-tight">欢迎使用 DBStudio</h1>
                    <p className="text-sm text-[var(--text-secondary)] leading-relaxed">
                      单二进制本地运行，零外网 CDN 依赖。支持 MySQL、PostgreSQL、KingbaseES、达梦、SQL Server、SQLite 等主流与国产信创数据库，提供两级独立对象树、流式查询真取消、方言智能补全与主键乐观锁结果直编。
                    </p>
                  </div>

                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <button
                      type="button"
                      onClick={() => openConnectionDialog(null)}
                      className="flex items-start gap-3 p-4 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-elevated)] text-left transition-colors cursor-pointer"
                    >
                      <span className="p-2 rounded-lg bg-[var(--accent-primary)]/15 text-[var(--accent-primary)]">
                        <Plus className="w-5 h-5" />
                      </span>
                      <div>
                        <div className="text-sm font-semibold">新建数据库连接</div>
                        <div className="text-xs text-[var(--text-secondary)] mt-1">
                          配置直连、TLS 加密或进程内 SSH 隧道，AES-256-GCM 加密存储
                        </div>
                      </div>
                    </button>

                    <button
                      type="button"
                      onClick={() => setCommandPaletteOpen(true)}
                      className="flex items-start gap-3 p-4 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-elevated)] text-left transition-colors cursor-pointer"
                    >
                      <span className="p-2 rounded-lg bg-[var(--accent-success)]/15 text-[var(--accent-success)]">
                        <Command className="w-5 h-5" />
                      </span>
                      <div>
                        <div className="text-sm font-semibold">全局命令面板 (Ctrl+K)</div>
                        <div className="text-xs text-[var(--text-secondary)] mt-1">
                          快速切换连接、新建查询、切换暗浅主题与管理工作区
                        </div>
                      </div>
                    </button>
                  </div>

                  {/* 已保存连接快速入口 */}
                  {(connsQuery.data?.length ?? 0) > 0 && (
                    <div className="space-y-2">
                      <div className="text-xs font-medium text-[var(--text-secondary)] flex items-center gap-1.5">
                        <Database className="w-3.5 h-3.5" />
                        快速打开已保存连接
                      </div>
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                        {(connsQuery.data ?? []).slice(0, 6).map((c) => (
                          <button
                            key={c.conn_id}
                            type="button"
                            onClick={() => openNewQueryTab(c, c.database ?? '')}
                            className="flex items-center gap-2.5 px-3 py-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-left cursor-pointer"
                          >
                            <DialectBadge driver={c.driver} />
                            <div className="min-w-0 flex-1">
                              <div className="text-xs font-medium truncate">{c.name}</div>
                              <div className="text-[11px] text-[var(--text-muted)] truncate">
                                {c.driver === 'sqlite' ? c.file_path : `${c.host}:${c.port}`}
                                {c.database ? ` / ${c.database}` : ''}
                              </div>
                            </div>
                          </button>
                        ))}
                      </div>
                    </div>
                  )}

                  <div className="grid grid-cols-3 gap-2 pt-2 border-t border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
                    <div>
                      <kbd className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] mr-1">
                        Ctrl+Enter / Ctrl+R
                      </kbd>
                      运行 SQL
                    </div>
                    <div>
                      <kbd className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] mr-1">
                        Ctrl+Shift+Enter
                      </kbd>
                      运行当前语句
                    </div>
                    <div>
                      <kbd className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] mr-1">
                        Ctrl+Space
                      </kbd>
                      智能补全
                    </div>
                  </div>
                </div>
              </div>
            )}
          </div>
        </main>
      </div>

      {/* 底部状态栏 */}
      <StatusBar />

      {/* 页签右键菜单 */}
      {tabCtxMenu && (
        <div
          style={{ left: Math.min(tabCtxMenu.x, window.innerWidth - 170), top: tabCtxMenu.y }}
          className="fixed z-50 w-40 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-xl py-1 text-xs"
          onClick={(e) => e.stopPropagation()}
        >
          <button
            type="button"
            onClick={() => {
              const id = tabCtxMenu.tabId;
              setTabCtxMenu(null);
              startRenameTab(id);
            }}
            className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            重命名页签
          </button>
          <div className="my-1 border-t border-[var(--border-subtle)]" />
          <button
            type="button"
            onClick={() => {
              void closeWorkbenchTab(tabCtxMenu.tabId);
              setTabCtxMenu(null);
            }}
            className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            关闭当前页签
          </button>
          <button
            type="button"
            onClick={() => {
              void handleCloseOtherTabs(tabCtxMenu.tabId);
              setTabCtxMenu(null);
            }}
            className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            关闭其他页签
          </button>
          <button
            type="button"
            onClick={() => {
              void handleCloseAllTabs();
              setTabCtxMenu(null);
            }}
            className="w-full text-left px-3 py-1.5 hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
          >
            关闭全部页签
          </button>
        </div>
      )}

      {/* 全局弹窗与反馈宿主 */}
      <ConnectionDialog />
      <SourceViewerDialog />
      <HistoryDrawer />
      <JobCenterDrawer />
      <AIAssistantDrawer />
      <AIProviderModal />
      <SecurityMcpModal />
      <MCPGrantApprovalModal />
      {helpDrawerOpen && (
        <Suspense fallback={null}>
          <QuickHelpDrawer />
        </Suspense>
      )}
      <DataTransferModal />
      <CommandPalette />
      <FeedbackHost />
    </div>
  );
}
