import { useEffect, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  FileJson,
  FileText,
  Loader2,
  PackageCheck,
  RefreshCw,
  RotateCcw,
  Square,
  Trash2,
  X,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import type { ConnectionProfile, JobArtifactRef, JobRecord } from '@/shared/api/types';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { openNewQueryTab, openTextOutputTab } from '@/features/connections/sessionActions';
import { downloadTextFile, formatByteSize } from '@/features/result-grid/cellFormat';
import { PatchActionModal, type PatchActionSource } from '@/features/compare/PatchActionModal';
import { useJobStore } from './jobStore';

function buildAuditMarkdown(job: JobRecord): string {
  const s = job.audit_summary;
  if (!s) return '';
  const lines: string[] = [
    `# 迁移与同步审计报告 — ${job.title}`,
    '',
    `- **任务 ID**：\`${job.id}\``,
    `- **状态**：${job.status}`,
    `- **方向**：\`${s.source_dialect || '-'}\` → \`${s.target_dialect || '-'}\``,
    `- **总耗时**：${s.duration_ms} ms`,
    `- **总计**：新增 **${s.total_inserted}** · 更新 **${s.total_updated}** · 目标保留 **${s.total_retained}** · 删除 **${s.total_deleted}** · 失败 **${s.total_failed}**`,
  ];
  if (s.backup_artifact) {
    lines.push(`- **前置备份归档**：\`${s.backup_artifact}\``);
  }
  lines.push('', '## 逐表执行明细', '', '| 表名 | 策略 | 新增 | 更新 | 目标保留 | 删除 | 失败 | 耗时(ms) | 状态 | 说明 |', '|---|---|---:|---:|---:|---:|---:|---:|---|---|');
  for (const t of s.tables) {
    lines.push(
      `| \`${t.table}\` | ${t.sync_mode || '-'} | ${t.insert_count} | ${t.update_count} | ${t.target_retained} | ${t.delete_count} | ${t.failed_count} | ${t.duration_ms} | ${t.status} | ${t.message || ''} |`,
    );
  }
  if (s.post_sql.length > 0) {
    lines.push('', '## 后置 SQL 钩子结果', '', '| # | 状态 | 耗时(ms) | SQL | 错误 |', '|---:|---|---:|---|---|');
    s.post_sql.forEach((p, idx) => {
      lines.push(`| ${idx + 1} | ${p.status} | ${p.duration_ms} | \`${p.sql.replace(/\s+/g, ' ').slice(0, 120)}\` | ${p.error || ''} |`);
    });
  }
  return lines.join('\n') + '\n';
}

/** 组装单条任务的完整纯文本排障诊断信息（便于一键复制排查） */
function buildDiagnosticText(job: JobRecord): string {
  const lines: string[] = [
    `任务: ${job.title}`,
    `任务 ID: ${job.id}`,
    `类型: ${KIND_LABELS[job.kind] ?? job.kind} (${job.kind})`,
    `状态: ${job.status}`,
    `阶段: ${job.current_stage || '-'}`,
    `进度: 行 ${job.rows_done.toLocaleString()}${job.rows_total > 0 ? ` / ${job.rows_total.toLocaleString()}` : ''}${job.tables_total > 0 ? ` | 表 ${job.tables_done}/${job.tables_total}` : ''}${job.rows_per_sec > 0 ? ` | ${job.rows_per_sec.toLocaleString()} 行/秒` : ''}`,
  ];
  if (job.error_message) {
    lines.push(`错误: ${job.error_message}`);
  }
  if (job.warnings.length > 0) {
    lines.push('', `告警 (${job.warnings.length}):`, ...job.warnings.map((w) => `- ${w}`));
  }
  if (job.logs.length > 0) {
    lines.push('', `执行日志 (${job.logs.length}):`, ...job.logs);
  }
  return lines.join('\n');
}

/** 兼容内网 HTTP 非安全上下文的剪贴板复制函数 */
async function copyTextSafe(text: string): Promise<boolean> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // 非 HTTPS 内网地址可能被浏览器拒绝，降级走 execCommand
    }
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.focus();
  ta.select();
  try {
    return document.execCommand('copy');
  } catch {
    return false;
  } finally {
    document.body.removeChild(ta);
  }
}

const KIND_LABELS: Record<string, string> = {
  export: '流式导出',
  import: '文件导入',
  copy: '表复制',
  backup: '逻辑备份',
  restore: '备份恢复',
  transfer: '在线传输',
  data_sync: '数据同步',
  data_compare: '数据比对',
  patch_replay: '变更包重放',
  patch_rollback: '变更包回滚',
};

/** 统一后台任务中心抽屉（实时 WS 推流、进度条、吞吐速率、阶段日志、取消与产物下载） */
export function JobCenterDrawer() {
  const open = useWorkbenchStore((s) => s.jobDrawerOpen);
  const setOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const jobs = useJobStore((s) => s.jobs);
  const refreshJobs = useJobStore((s) => s.refreshJobs);
  const removeJobLocal = useJobStore((s) => s.removeJobLocal);

  const [expandedLogs, setExpandedLogs] = useState<Record<string, boolean>>({});
  const [expandedAudit, setExpandedAudit] = useState<Record<string, boolean>>({});
  const [copiedJobId, setCopiedJobId] = useState<string | null>(null);
  const [patchModalSource, setPatchModalSource] = useState<PatchActionSource | null>(null);
  const [patchModalDirection, setPatchModalDirection] = useState<'rollback' | 'forward'>('rollback');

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

  const handleCopyDiagnostics = async (job: JobRecord) => {
    const ok = await copyTextSafe(buildDiagnosticText(job));
    if (ok) {
      setCopiedJobId(job.id);
      toast.success('已复制完整诊断日志到剪贴板');
      window.setTimeout(() => {
        setCopiedJobId((prev) => (prev === job.id ? null : prev));
      }, 1800);
    } else {
      toast.error('复制失败，请展开日志后手动复制');
    }
  };

  const buildArtifactURL = (jobId: string, name?: string) => {
    const base = `${resolveBasePath()}/api/v1/jobs/${encodeURIComponent(jobId)}/artifact`;
    return name ? `${base}?name=${encodeURIComponent(name)}` : base;
  };

  const resolveJobArtifacts = (job: JobRecord): JobArtifactRef[] => {
    if (job.artifacts && job.artifacts.length > 0) {
      return job.artifacts;
    }
    if (job.artifact_name) {
      return [
        {
          kind: job.artifact_name.toLowerCase().endsWith('.dbpatch')
            ? 'patch'
            : job.artifact_name.toLowerCase().endsWith('.dbbak')
              ? 'backup'
              : 'file',
          name: job.artifact_name,
          size: job.artifact_size ?? 0,
        },
      ];
    }
    return [];
  };

  const handleOpenPatchSQLInEditor = async (title: string, script: string, connId?: string, db?: string, schema?: string) => {
    if (connId) {
      const { data } = await apiClient.GET('/api/v1/connections');
      const found = ((data?.connections ?? []) as ConnectionProfile[]).find((c) => c.conn_id === connId);
      if (found) {
        openNewQueryTab(found, db || found.database || '', schema || '', script);
        setOpen(false);
        return;
      }
    }
    openTextOutputTab(title, script, 'sql');
    setOpen(false);
  };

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

                {/* 结构化迁移审计摘要卡片（同步任务完成后自动呈现，支持导出 JSON / Markdown 留档） */}
                {job.audit_summary && (
                  <div className="rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] p-2 space-y-1.5 text-[11px]">
                    <div className="flex flex-wrap items-center justify-between gap-1.5">
                      <button
                        type="button"
                        onClick={() => setExpandedAudit((p) => ({ ...p, [job.id]: !p[job.id] }))}
                        className="inline-flex items-center gap-1 font-medium text-[var(--text-primary)] cursor-pointer"
                      >
                        {expandedAudit[job.id] ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                        <span>迁移审计摘要 ({job.audit_summary.tables.length} 表)</span>
                      </button>
                      <div className="flex items-center gap-1">
                        <button
                          type="button"
                          onClick={() =>
                            downloadTextFile(
                              `audit_${job.id}.json`,
                              JSON.stringify({ job_id: job.id, title: job.title, status: job.status, ...job.audit_summary }, null, 2),
                              'application/json;charset=utf-8',
                            )
                          }
                          className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
                          title="导出 JSON 格式迁移审计报告"
                        >
                          <FileJson className="w-3 h-3 text-sky-400" /> JSON
                        </button>
                        <button
                          type="button"
                          onClick={() =>
                            downloadTextFile(
                              `audit_${job.id}.md`,
                              buildAuditMarkdown(job),
                              'text/markdown;charset=utf-8',
                            )
                          }
                          className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
                          title="导出 Markdown 格式迁移审计报告"
                        >
                          <FileText className="w-3 h-3 text-emerald-400" /> MD
                        </button>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center gap-2 font-mono-code text-[10px]">
                      <span className="text-emerald-400">+{job.audit_summary.total_inserted} 新增</span>
                      <span className="text-amber-400">~{job.audit_summary.total_updated} 更新</span>
                      <span className="text-sky-400">保留 {job.audit_summary.total_retained}</span>
                      {job.audit_summary.total_deleted > 0 && (
                        <span className="text-red-400">-{job.audit_summary.total_deleted} 删除</span>
                      )}
                      {job.audit_summary.total_failed > 0 && (
                        <span className="text-[var(--accent-danger)]">失败 {job.audit_summary.total_failed}</span>
                      )}
                      <span className="text-[var(--text-muted)]">· {job.audit_summary.duration_ms}ms</span>
                    </div>

                    {expandedAudit[job.id] && (
                      <div className="space-y-1.5 pt-1 border-t border-[var(--border-subtle)] max-h-44 overflow-auto">
                        <table className="w-full text-[10px] font-mono-code border-collapse">
                          <thead className="text-[var(--text-muted)]">
                            <tr className="border-b border-[var(--border-subtle)]">
                              <th className="text-left py-0.5 pr-1">表名</th>
                              <th className="text-left py-0.5 pr-1">策略</th>
                              <th className="text-right py-0.5 pr-1">+增</th>
                              <th className="text-right py-0.5 pr-1">~改</th>
                              <th className="text-right py-0.5 pr-1">保留</th>
                              <th className="text-right py-0.5">状态</th>
                            </tr>
                          </thead>
                          <tbody>
                            {job.audit_summary.tables.map((t, ti) => (
                              <tr key={ti} className="border-b border-[var(--border-subtle)]/40">
                                <td className="py-0.5 pr-1 truncate max-w-[120px]" title={t.table}>{t.table}</td>
                                <td className="py-0.5 pr-1 text-[var(--text-muted)]">{t.sync_mode || '-'}</td>
                                <td className="py-0.5 pr-1 text-right text-emerald-400">{t.insert_count}</td>
                                <td className="py-0.5 pr-1 text-right text-amber-400">{t.update_count}</td>
                                <td className="py-0.5 pr-1 text-right text-sky-400">{t.target_retained}</td>
                                <td className="py-0.5 text-right">{t.status}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                        {job.audit_summary.post_sql.length > 0 && (
                          <div className="text-[10px] text-[var(--text-secondary)]">
                            后置 SQL：{job.audit_summary.post_sql.filter((p) => p.status === 'ok').length}/{job.audit_summary.post_sql.length} 条成功
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}

                {/* 多产物持久化下载与变更包一键回滚/重放区（任务中止/失败时若已落盘同样可下载挽救） */}
                {(() => {
                  const artifacts = resolveJobArtifacts(job);
                  const visibleArtifacts = isActive
                    ? []
                    : artifacts.filter((a) => !(job.kind === 'data_compare' && a.kind === 'report'));
                  return (
                    <div className="space-y-1.5 pt-0.5">
                      {visibleArtifacts.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          {visibleArtifacts.map((art) => {
                            const isPatch = art.kind === 'patch' || art.name.toLowerCase().endsWith('.dbpatch');
                            const isBackup = art.kind === 'backup' || art.name.toLowerCase().endsWith('.dbbak');
                            return (
                              <div key={art.name} className="inline-flex items-center gap-1">
                                {isPatch && (
                                  <button
                                    type="button"
                                    onClick={() => {
                                      setPatchModalDirection('rollback');
                                      setPatchModalSource({ jobId: job.id, artifactName: art.name, filename: art.name });
                                    }}
                                    className="inline-flex items-center gap-1 px-2 py-1 rounded bg-amber-600 hover:bg-amber-500 text-white text-[11px] font-medium cursor-pointer"
                                    title="打开增量变更包控制台：支持一键精确回滚 (LIFO)、正向重放或流式导出 SQL"
                                  >
                                    <RotateCcw className="w-3 h-3" />
                                    回滚 / 重放
                                  </button>
                                )}
                                <a
                                  href={buildArtifactURL(job.id, art.name)}
                                  download={art.name}
                                  className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] font-medium no-underline ${
                                    isPatch
                                      ? 'border border-emerald-500/45 bg-emerald-500/12 text-emerald-200 hover:bg-emerald-500/20'
                                      : isBackup
                                        ? 'border border-sky-500/45 bg-sky-500/12 text-sky-200 hover:bg-sky-500/20'
                                        : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white'
                                  }`}
                                  title={`下载产物 ${art.name}`}
                                >
                                  {isPatch ? <PackageCheck className="w-3 h-3" /> : <Download className="w-3 h-3" />}
                                  <span className="truncate max-w-[160px]">{art.name}</span>
                                  {art.size > 0 ? ` (${formatByteSize(art.size)})` : ''}
                                </a>
                              </div>
                            );
                          })}
                        </div>
                      )}

                      <div className="flex items-center justify-between gap-2">
                        <button
                          type="button"
                          onClick={() => setExpandedLogs((p) => ({ ...p, [job.id]: !p[job.id] }))}
                          className="inline-flex items-center gap-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                        >
                          {isExpanded ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                          执行日志 ({job.logs.length})
                        </button>
                        <button
                          type="button"
                          onClick={() => void handleCopyDiagnostics(job)}
                          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                          title="一键复制任务状态、失败阶段、错误详情与全部执行日志"
                        >
                          {copiedJobId === job.id ? (
                            <>
                              <Check className="w-3 h-3 text-[var(--accent-success)]" />
                              已复制
                            </>
                          ) : (
                            <>
                              <Copy className="w-3 h-3" />
                              复制诊断日志
                            </>
                          )}
                        </button>
                      </div>
                    </div>
                  );
                })()}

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

      <PatchActionModal
        open={Boolean(patchModalSource)}
        onOpenChange={(v) => {
          if (!v) setPatchModalSource(null);
        }}
        source={patchModalSource}
        initialDirection={patchModalDirection}
        onStartedJob={(rec, dir) => {
          toast.info(dir === 'rollback' ? `已启动后台精确回滚任务 (${rec.title})` : `已启动后台正向重放任务 (${rec.title})`);
        }}
        onOpenSQLInEditor={(title, script, connId, db, schema) =>
          void handleOpenPatchSQLInEditor(title, script, connId, db, schema)
        }
      />
    </div>
  );
}
