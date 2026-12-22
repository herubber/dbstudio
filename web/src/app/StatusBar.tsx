import { Activity, AlertTriangle, Database, HelpCircle, Loader2, Plug, RefreshCw, Terminal } from 'lucide-react';
import { streamWS } from '@/shared/api/wsClient';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useJobStore } from '@/features/jobs/jobStore';
import { useWSConnectionStore } from '@/features/query-workspace/wsQueryBridge';
import { useEditorSelectionStore } from '@/features/query-workspace/editorSelectionStore';

/** 底部专业 IDE 状态栏（WS 状态与 RTT / 打开库数 / 活动事务告警 / 光标与选区信息） */
export function StatusBar() {
  const activeTabId = useWorkbenchStore((s) => s.activeTabId);
  const editorSelection = useEditorSelectionStore((s) => (activeTabId ? s.selection : null));
  const wsStatus = useWSConnectionStore((s) => s.status);
  const rttMs = useWSConnectionStore((s) => s.rttMs);
  const serverVersion = useWSConnectionStore((s) => s.serverVersion);

  const openedDatabases = useWorkbenchStore((s) => s.openedDatabases);
  const connMaintSessions = useWorkbenchStore((s) => s.connMaintSessions);
  const tabs = useWorkbenchStore((s) => s.tabs);
  const setCommandPaletteOpen = useWorkbenchStore((s) => s.setCommandPaletteOpen);
  const setJobDrawerOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const openQuickHelp = useWorkbenchStore((s) => s.openQuickHelp);
  const jobs = useJobStore((s) => s.jobs);

  const openConnCount = Object.keys(connMaintSessions).length;
  const openDbCount = Object.keys(openedDatabases).length;
  const activeTxCount = tabs.filter((t) => t.tx.state !== 'idle').length;
  const activeJobs = jobs.filter((j) => j.status === 'pending' || j.status === 'running');
  const firstActiveJob = activeJobs[0];

  return (
    <footer className="h-6 shrink-0 flex items-center justify-between px-3 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[11px] text-[var(--text-secondary)] select-none">
      <div className="flex items-center gap-3.5">
        <span className="inline-flex items-center gap-1.5" title="WebSocket 实时流通道状态（20s 心跳 + 30s 协议 Ping 保活，断线自动重连）">
          <span
            className={`w-2 h-2 rounded-full ${
              wsStatus === 'open'
                ? 'bg-[var(--accent-success)]'
                : wsStatus === 'connecting'
                  ? 'bg-[var(--accent-warning)] animate-pulse'
                  : 'bg-[var(--accent-danger)]'
            }`}
          />
          {wsStatus === 'closed' ? (
            <button
              type="button"
              onClick={() => streamWS.forceReconnect()}
              className="inline-flex items-center gap-1 text-[var(--accent-danger)] hover:underline cursor-pointer"
              title="点击立即手动重连 WebSocket 并恢复所有页签会话"
            >
              <span>WS 已断开</span>
              <RefreshCw className="w-3 h-3" />
              <span>立即重连</span>
            </button>
          ) : (
            <span>
              {wsStatus === 'open'
                ? `WS 已连接${rttMs !== null ? ` · ${rttMs}ms` : ''}`
                : 'WS 连接中...'}
            </span>
          )}
        </span>

        <span className="inline-flex items-center gap-1" title="已打开的连接与数据库数">
          <Plug className="w-3 h-3 text-[var(--text-muted)]" />
          {openConnCount} 连接
          <Database className="w-3 h-3 text-[var(--text-muted)] ml-1" />
          {openDbCount} 库
        </span>

        {activeTxCount > 0 && (
          <span className="inline-flex items-center gap-1 px-1.5 rounded bg-amber-500/18 text-[var(--accent-warning)] font-medium">
            <AlertTriangle className="w-3 h-3" />
            {activeTxCount} 个活动事务未提交
          </span>
        )}

        {activeJobs.length > 0 && (
          <button
            type="button"
            onClick={() => setJobDrawerOpen(true)}
            className="inline-flex items-center gap-1.5 px-2 py-0.2 rounded bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/28 font-medium cursor-pointer"
            title="点击打开后台任务中心查看进度与日志"
          >
            <Loader2 className="w-3 h-3 animate-spin" />
            <span>
              {activeJobs.length === 1 && firstActiveJob
                ? `${firstActiveJob.title} (${firstActiveJob.progress_pct}%)`
                : `${activeJobs.length} 个后台任务运行中`}
            </span>
          </button>
        )}
      </div>

      <div className="flex items-center gap-3.5">
        {editorSelection && (
          <span className="font-mono-code">
            行 {editorSelection.line}, 列 {editorSelection.col}
            {editorSelection.selectedLength > 0 && ` · 已选 ${editorSelection.selectedLength} 字符`}
          </span>
        )}

        <button
          type="button"
          onClick={() => openQuickHelp()}
          className="inline-flex items-center gap-1 hover:text-[var(--text-primary)] cursor-pointer"
          title="打开快捷帮助中心 (F1)"
        >
          <HelpCircle className="w-3 h-3 text-sky-400" />
          F1 帮助
        </button>

        <button
          type="button"
          onClick={() => setCommandPaletteOpen(true)}
          className="inline-flex items-center gap-1 hover:text-[var(--text-primary)] cursor-pointer"
          title="打开全局命令面板"
        >
          <Terminal className="w-3 h-3" />
          Ctrl+K
        </button>

        {serverVersion && (
          <span className="inline-flex items-center gap-1 text-[var(--text-muted)]">
            <Activity className="w-3 h-3" />
            DBStudio {serverVersion}
          </span>
        )}
      </div>
    </footer>
  );
}
