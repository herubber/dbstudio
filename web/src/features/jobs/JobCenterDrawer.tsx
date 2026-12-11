import { useEffect, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Download,
  Loader2,
  RefreshCw,
  Square,
  Trash2,
  X,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import type { JobRecord } from '@/shared/api/types';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { formatByteSize } from '@/features/result-grid/cellFormat';
import { useJobStore } from './jobStore';

const KIND_LABELS: Record<string, string> = {
  export: '流式导出',
  import: '文件导入',
  copy: '表复制',
  backup: '逻辑备份',
  restore: '备份恢复',
  transfer: '在线传输',
  data_sync: '数据同步',
};

/** 统一后台任务中心抽屉（实时 WS 推流、进度条、吞吐速率、阶段日志、取消与产物下载） */
export function JobCenterDrawer() {
  const open = useWorkbenchStore((s) => s.jobDrawerOpen);
  const setOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const jobs = useJobStore((s) => s.jobs);
  const refreshJobs = useJobStore((s) => s.refreshJobs);
  const removeJobLocal = useJobStore((s) => s.removeJobLocal);

  const [expandedLogs, setExpandedLogs] = useState<Record<string, boolean>>({});

  useEffect(() => {
    if (open) {
      void refreshJobs();
    }
  }, [open, refreshJobs]);

  if (!open) return null;

  const handleCancel = async (jobId: string) => {
    await apiClient.POST('/api/v1/jobs/{job_id}/cancel', {
      params: { path: { job_id: jobId } },
    });
    toast.info('已发送任务中止信号');
  };

  const handleDelete = async (jobId: string) => {
    await apiClient.DELETE('/api/v1/jobs/{job_id}', {
      params: { path: { job_id: jobId } },
    });
    removeJobLocal(jobId);
  };

  const buildArtifactURL = (jobId: string) => `${resolveBasePath()}/api/v1/jobs/${encodeURIComponent(jobId)}/artifact`;

  return (
    <div className="fixed inset-y-0 right-0 z-40 w-[480px] max-w-[95vw] flex flex-col border-l border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl">
      <div className="flex items-center justify-between px-3.5 py-2.5 border-b border-[var(--border-subtle)]">
        <div className="flex items-center gap-2 text-xs font-semibold">
          <Activity className="w-4 h-4 text-[var(--accent-primary)]" />
          <span>后台任务中心 (Job Center)</span>
          <span className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-secondary)]">
            {jobs.length}
          </span>
        </div>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => void refreshJobs()}
            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
            title="刷新任务列表"
          >
            <RefreshCw className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label="关闭任务中心"
            title="关闭任务中心"
            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto p-3 space-y-2.5">
        {jobs.length === 0 ? (
          <div className="py-14 text-center text-xs text-[var(--text-muted)]">
            暂无后台搬运任务（支持导出 / 导入 / 备份 / 恢复 / 表复制 / 跨库传输）
          </div>
        ) : (
          jobs.map((job: JobRecord) => {
            const isActive = job.status === 'pending' || job.status === 'running';
            const isExpanded = Boolean(expandedLogs[job.id]);

            return (
              <div
                key={job.id}
                className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2 text-xs"
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      {isActive && <Loader2 className="w-3.5 h-3.5 animate-spin text-[var(--accent-primary)] shrink-0" />}
                      {job.status === 'completed' && <CheckCircle2 className="w-3.5 h-3.5 text-[var(--accent-success)] shrink-0" />}
                      {job.status === 'failed' && <XCircle className="w-3.5 h-3.5 text-[var(--accent-danger)] shrink-0" />}
                      {job.status === 'cancelled' && <AlertTriangle className="w-3.5 h-3.5 text-[var(--accent-warning)] shrink-0" />}
                      <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-secondary)] shrink-0">
                        {KIND_LABELS[job.kind] ?? job.kind}
                      </span>
                      <span className="font-medium truncate" title={job.title}>
                        {job.title}
                      </span>
                    </div>
                    <div className="text-[11px] text-[var(--text-secondary)] mt-1 flex items-center gap-2 flex-wrap">
                      <span>{job.current_stage || job.status}</span>
                      <span className="font-mono-code">
                        已处理 {job.rows_done.toLocaleString()} 行
                        {job.rows_total > 0 ? ` / ${job.rows_total.toLocaleString()}` : ''}
                      </span>
                      {job.rows_per_sec > 0 && (
                        <span className="font-mono-code text-[var(--accent-primary)]">
                          {job.rows_per_sec.toLocaleString()} 行/秒
                        </span>
                      )}
                      {job.tables_total > 0 && (
                        <span className="font-mono-code">
                          表 {job.tables_done}/{job.tables_total}
                        </span>
                      )}
                    </div>
                  </div>

                  <div className="flex items-center gap-1 shrink-0">
                    {isActive ? (
                      <button
                        type="button"
                        onClick={() => void handleCancel(job.id)}
                        className="inline-flex items-center gap-1 px-2 py-1 rounded bg-[var(--accent-danger)]/15 text-[var(--accent-danger)] border border-[var(--accent-danger)]/35 hover:bg-[var(--accent-danger)]/25 text-[11px] cursor-pointer"
                      >
                        <Square className="w-2.5 h-2.5 fill-current" />
                        中止
                      </button>
                    ) : (
                      <button
                        type="button"
                        onClick={() => void handleDelete(job.id)}
                        className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                        title="删除记录并清理产物"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    )}
                  </div>
                </div>

                {/* 进度条 */}
                <div className="h-1.5 rounded-full bg-[var(--bg-elevated)] overflow-hidden">
                  <div
                    className={`h-full transition-all duration-200 ${
                      job.status === 'failed'
                        ? 'bg-[var(--accent-danger)]'
                        : job.status === 'completed'
                          ? 'bg-[var(--accent-success)]'
                          : job.status === 'cancelled'
                            ? 'bg-[var(--accent-warning)]'
                            : 'bg-[var(--accent-primary)]'
                    }`}
                    style={{ width: `${isActive && job.progress_pct === 0 ? 15 : job.progress_pct}%` }}
                  />
                </div>

                {job.error_message && (
                  <div className="px-2 py-1.5 rounded bg-red-500/12 border border-red-500/30 text-[11px] text-[var(--accent-danger)] break-all">
                    {job.error_message}
                  </div>
                )}

                {job.warnings.length > 0 && (
                  <div className="px-2 py-1.5 rounded bg-amber-500/12 border border-amber-500/30 text-[11px] text-[var(--accent-warning)] space-y-0.5">
                    {job.warnings.slice(0, 5).map((w, i) => (
                      <div key={i}>⚠ {w}</div>
                    ))}
                    {job.warnings.length > 5 && <div>... 共 {job.warnings.length} 条告警</div>}
                  </div>
                )}

                {/* 底部产物下载与日志折叠 */}
                <div className="flex items-center justify-between pt-0.5">
                  <button
                    type="button"
                    onClick={() => setExpandedLogs((p) => ({ ...p, [job.id]: !p[job.id] }))}
                    className="inline-flex items-center gap-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    {isExpanded ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                    执行日志 ({job.logs.length})
                  </button>

                  {job.artifact_name && job.status === 'completed' && (
                    <a
                      href={buildArtifactURL(job.id)}
                      download={job.artifact_name}
                      className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[11px] font-medium no-underline"
                    >
                      <Download className="w-3 h-3" />
                      下载 {job.artifact_name}
                      {job.artifact_size ? ` (${formatByteSize(job.artifact_size)})` : ''}
                    </a>
                  )}
                </div>

                {isExpanded && (
                  <pre className="p-2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] font-mono-code text-[11px] text-[var(--text-secondary)] max-h-40 overflow-auto whitespace-pre-wrap m-0">
                    {job.logs.join('\n')}
                  </pre>
                )}
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}
