import { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  Archive,
  Download,
  FileCode2,
  Loader2,
  PackageCheck,
  Play,
  RotateCcw,
  ShieldAlert,
} from 'lucide-react';
import { useQuery } from '@tanstack/react-query';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import {
  extractApiError,
  type ConnectionProfile,
  type JobRecord,
  type PatchInspectResult,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { formatByteSize } from '@/features/result-grid/cellFormat';
import { useJobStore } from '@/features/jobs/jobStore';

export interface PatchActionSource {
  jobId?: string;
  artifactName?: string;
  uploadId?: string;
  filename?: string;
}

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  source: PatchActionSource | null;
  initialDirection?: 'rollback' | 'forward';
  defaultTarget?: {
    connId: string;
    database: string;
    schema: string;
  };
  onStartedJob?: (rec: JobRecord, direction: 'rollback' | 'forward') => void;
  onOpenSQLInEditor?: (title: string, script: string, targetConnId?: string, db?: string, schema?: string) => void;
}

const PREVIEW_SQL_SAFE_LIMIT = 500;
const DIRECT_FULL_PREVIEW_THRESHOLD = 2000;

/**
 * 增量变更包 (.dbpatch) 统一重放与精确回滚控制台：
 * - 支持历史任务产物或外部上传 .dbpatch 毫秒级预检
 * - 支持严格 LIFO 精确回滚与正向重放（可按表勾选、可切换目标环境跨库复现）
 * - 支持按需流式导出原生 SQL（大文件零卡顿），小量或抽样可直接打开 SQL 编辑器
 */
export function PatchActionModal({
  open,
  onOpenChange,
  source,
  initialDirection = 'rollback',
  defaultTarget,
  onStartedJob,
  onOpenSQLInEditor,
}: Props) {
  const [direction, setDirection] = useState<'rollback' | 'forward'>(initialDirection);
  const [inspectLoading, setInspectLoading] = useState(false);
  const [inspectError, setInspectError] = useState<string | null>(null);
  const [info, setInfo] = useState<PatchInspectResult | null>(null);

  const [selectedTables, setSelectedTables] = useState<Record<string, boolean>>({});
  const [targetConnId, setTargetConnId] = useState('');
  const [targetDb, setTargetDb] = useState('');
  const [targetSchema, setTargetSchema] = useState('');

  const [backupBefore, setBackupBefore] = useState(false);
  const [disableFK, setDisableFK] = useState(false);
  const [skipErrors, setSkipErrors] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [previewBusy, setPreviewBusy] = useState(false);

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data } = await apiClient.GET('/api/v1/connections');
      return (data?.connections ?? []) as ConnectionProfile[];
    },
    enabled: open,
  });
  const conns = connsQuery.data ?? [];

  useEffect(() => {
    if (!open || !source) return;
    setDirection(initialDirection);
    setInspectLoading(true);
    setInspectError(null);
    setInfo(null);

    let cancelled = false;
    void apiClient
      .POST('/api/v1/compare/patch/inspect', {
        body: {
          job_id: source.jobId || undefined,
          artifact_name: source.artifactName || undefined,
          upload_id: source.uploadId || undefined,
        },
      })
      .then(({ data, error }) => {
        if (cancelled) return;
        if (error || !data) {
          setInspectError(extractApiError(error, '预检 .dbpatch 变更包失败'));
          return;
        }
        setInfo(data);
        const initSel: Record<string, boolean> = {};
        for (const t of data.tables) {
          initSel[t.table] = true;
        }
        setSelectedTables(initSel);

        const initConn = defaultTarget?.connId || data.target_conn_id || '';
        const initDb = defaultTarget?.database || data.target_database || '';
        const initSchema = defaultTarget?.schema || data.target_schema || '';
        setTargetConnId(initConn);
        setTargetDb(initDb);
        setTargetSchema(initSchema);
      })
      .finally(() => {
        if (!cancelled) setInspectLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [open, source?.jobId, source?.artifactName, source?.uploadId, initialDirection]);

  const checkedTableNames = useMemo(() => {
    if (!info) return [];
    return info.tables.filter((t) => selectedTables[t.table]).map((t) => t.table);
  }, [info, selectedTables]);

  const selectedRowStats = useMemo(() => {
    if (!info) return { ins: 0, upd: 0, del: 0, total: 0 };
    let ins = 0;
    let upd = 0;
    let del = 0;
    for (const t of info.tables) {
      if (!selectedTables[t.table]) continue;
      ins += t.insert_count;
      upd += t.update_count;
      del += t.delete_count;
    }
    return { ins, upd, del, total: ins + upd + del };
  }, [info, selectedTables]);

  const isPartialTableSelect = Boolean(info && checkedTableNames.length > 0 && checkedTableNames.length < info.tables.length);

  const buildExportSQLUrl = (opts?: { limit?: number; inline?: boolean }) => {
    const params = new URLSearchParams();
    if (source?.jobId) params.set('job_id', source.jobId);
    if (source?.artifactName) params.set('artifact_name', source.artifactName);
    if (source?.uploadId) params.set('upload_id', source.uploadId);
    params.set('direction', direction);
    const chosenConn = conns.find((c) => c.conn_id === targetConnId);
    if (chosenConn?.driver) params.set('dialect', chosenConn.driver);
    if (targetSchema.trim()) params.set('schema', targetSchema.trim());
    if (isPartialTableSelect) params.set('tables', checkedTableNames.join(','));
    if (opts?.limit && opts.limit > 0) params.set('limit', String(opts.limit));
    if (opts?.inline) params.set('inline', '1');
    return `${resolveBasePath()}/api/v1/compare/patch/export-sql?${params.toString()}`;
  };

  const handleOpenPreviewInEditor = async () => {
    if (!info || checkedTableNames.length === 0) {
      toast.warning('请先勾选至少一张表');
      return;
    }
    setPreviewBusy(true);
    try {
      const limit = selectedRowStats.total > DIRECT_FULL_PREVIEW_THRESHOLD ? PREVIEW_SQL_SAFE_LIMIT : 0;
      const resp = await fetch(buildExportSQLUrl({ limit, inline: true }));
      if (!resp.ok) {
        const msg = await resp.text();
        throw new Error(msg || `HTTP ${resp.status}`);
      }
      const script = await resp.text();
      const title =
        direction === 'rollback'
          ? `变更包回滚_${info.filename.replace(/\.dbpatch$/i, '')}.sql`
          : `变更包重放_${info.filename.replace(/\.dbpatch$/i, '')}.sql`;
      if (onOpenSQLInEditor) {
        onOpenSQLInEditor(title, script, targetConnId || undefined, targetDb || undefined, targetSchema || undefined);
      }
      if (limit > 0) {
        toast.info(`为防浏览器卡顿，已在编辑器打开前 ${limit} 条抽样 SQL；全量执行请直接点「启动后台执行」或「流式导出完整 SQL」`);
      } else {
        toast.success(`已生成 ${selectedRowStats.total} 条 SQL 到查询编辑器`);
      }
      onOpenChange(false);
    } catch (e) {
      toast.error('生成预览 SQL 失败', extractApiError(e));
    } finally {
      setPreviewBusy(false);
    }
  };

  const handleSubmitApply = async () => {
    if (!source || !info) return;
    if (!targetConnId) {
      toast.warning('请先选择要执行的目标数据库连接');
      return;
    }
    if (checkedTableNames.length === 0) {
      toast.warning('请先勾选至少一张表');
      return;
    }
    setSubmitting(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/patch/apply', {
        body: {
          job_id: source.jobId || undefined,
          artifact_name: source.artifactName || undefined,
          upload_id: source.uploadId || undefined,
          target: {
            kind: 'database',
            conn_id: targetConnId,
            database: targetDb.trim() || undefined,
            schema: targetSchema.trim() || undefined,
          },
          direction,
          tables: isPartialTableSelect ? checkedTableNames : undefined,
          backup_before_sync: backupBefore,
          disable_fk_checks: disableFK,
          skip_errors: skipErrors,
        },
      });
      if (error || !data) {
        toast.error(direction === 'rollback' ? '提交精确回滚任务失败' : '提交正向重放任务失败', extractApiError(error));
        return;
      }
      useJobStore.getState().upsertJob(data);
      onStartedJob?.(data, direction);
      onOpenChange(false);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title="增量变更包 (.dbpatch) 执行与精确回滚"
      description={source?.filename || source?.artifactName || '分片 zstd 压缩变更归档 · O(1) 内存流式批量执行与严格 LIFO 回滚'}
      widthClass="max-w-2xl"
    >
      <div className="space-y-3 text-xs">
        {inspectLoading && (
          <div className="py-10 flex items-center justify-center gap-2 text-[var(--text-secondary)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            正在读取 .dbpatch 变更包清单...
          </div>
        )}

        {inspectError && !inspectLoading && (
          <div className="p-3 rounded-lg border border-red-500/40 bg-red-500/12 text-red-200 flex items-start gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
            <div className="break-all">{inspectError}</div>
          </div>
        )}

        {info && !inspectLoading && (
          <>
            {/* 包摘要 */}
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1 text-[11px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 font-medium text-[var(--text-primary)]">
                  <PackageCheck className="w-3.5 h-3.5 text-emerald-400" />
                  {info.filename}
                </span>
                <span className="font-mono-code text-[10px] text-[var(--text-muted)]">
                  {formatByteSize(info.file_size_bytes)} · {info.chunk_count} 分片 · 原方言 {info.target_dialect}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-2 text-[10px] text-[var(--text-secondary)] font-mono-code">
                <span>原提交记录：共 {info.total_rows.toLocaleString()} 行</span>
                <span className="text-emerald-400">+{info.total_insert.toLocaleString()} 新增</span>
                <span className="text-amber-400">~{info.total_update.toLocaleString()} 变更</span>
                <span className="text-red-400">-{info.total_delete.toLocaleString()} 删除</span>
                {info.source_label && <span className="text-[var(--text-muted)]">· 来源 {info.source_label}</span>}
              </div>
              {info.partial && (
                <div className="mt-1 px-2 py-1 rounded bg-amber-500/15 border border-amber-500/35 text-amber-200 text-[10px]">
                  ⚠ 原同步任务中途停止/出错，本变更包仅包含停止前已真实 COMMIT 的 {info.total_rows.toLocaleString()} 行记录，可精准回滚至同步前原状。
                </div>
              )}
              {info.has_cycle_fk && (
                <div className="mt-1 px-2 py-1 rounded bg-purple-500/15 border border-purple-500/35 text-purple-200 text-[10px]">
                  含跨表循环外键依赖：引擎将自动启用多轮收敛重试；大批量建议勾选「临时关闭外键检查」。
                </div>
              )}
            </div>

            {/* 执行方向切换：精确逆向回滚 vs 正向重放 */}
            <div className="grid grid-cols-2 gap-2">
              <button
                type="button"
                onClick={() => setDirection('rollback')}
                className={`p-2.5 rounded-lg border text-left cursor-pointer transition-colors ${
                  direction === 'rollback'
                    ? 'border-amber-500/70 bg-amber-500/15 text-[var(--text-primary)]'
                    : 'border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <div className="flex items-center gap-1.5 font-semibold text-amber-300">
                  <RotateCcw className="w-3.5 h-3.5" />
                  精确逆向回滚 (LIFO)
                </div>
                <div className="text-[10px] text-[var(--text-secondary)] mt-0.5 leading-snug">
                  按提交分片严格倒序撤销：还原被删/修改记录，并批量 <code className="font-mono-code">DELETE IN</code> 删除新插子表→父表。
                </div>
              </button>

              <button
                type="button"
                onClick={() => setDirection('forward')}
                className={`p-2.5 rounded-lg border text-left cursor-pointer transition-colors ${
                  direction === 'forward'
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--text-primary)]'
                    : 'border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <div className="flex items-center gap-1.5 font-semibold text-sky-300">
                  <Play className="w-3.5 h-3.5" />
                  正向重新执行 (重放)
                </div>
                <div className="text-[10px] text-[var(--text-secondary)] mt-0.5 leading-snug">
                  按原外键顺序 Multi-Row 批插与更新重放；也可切换到其他环境目标库直接复现同批增量变更。
                </div>
              </button>
            </div>

            {/* 目标数据库连接配置 */}
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2">
              <div className="text-[11px] font-medium text-[var(--text-secondary)]">目标执行数据库</div>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                <div>
                  <label className="block text-[10px] text-[var(--text-muted)] mb-0.5">目标连接</label>
                  <select
                    value={targetConnId}
                    onChange={(e) => {
                      const nextId = e.target.value;
                      setTargetConnId(nextId);
                      const found = conns.find((c) => c.conn_id === nextId);
                      if (found && !targetDb) {
                        setTargetDb(found.database || '');
                      }
                    }}
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  >
                    <option value="">请选择目标连接...</option>
                    {conns.map((c) => (
                      <option key={c.conn_id} value={c.conn_id}>
                        {c.name} ({c.driver})
                      </option>
                    ))}
                  </select>
                </div>
                <div>
                  <label className="block text-[10px] text-[var(--text-muted)] mb-0.5">数据库名 (可选)</label>
                  <input
                    value={targetDb}
                    onChange={(e) => setTargetDb(e.target.value)}
                    placeholder="默认使用连接默认库"
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                </div>
                <div>
                  <label className="block text-[10px] text-[var(--text-muted)] mb-0.5">Schema 覆写 (可选)</label>
                  <input
                    value={targetSchema}
                    onChange={(e) => setTargetSchema(e.target.value)}
                    placeholder="留空沿用包内原 Schema"
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                </div>
              </div>
            </div>

            {/* 按表选择列表（支持单表局部回滚或重放） */}
            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-hidden">
              <div className="flex items-center justify-between px-2.5 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 text-[11px]">
                <span>
                  涉及表范围（已选 <strong>{checkedTableNames.length}</strong> / {info.tables.length} 表 ·{' '}
                  <strong>{selectedRowStats.total.toLocaleString()}</strong> 行）
                </span>
                <div className="flex items-center gap-2 text-[10px]">
                  <button
                    type="button"
                    onClick={() => {
                      const next: Record<string, boolean> = {};
                      for (const t of info.tables) next[t.table] = true;
                      setSelectedTables(next);
                    }}
                    className="text-[var(--accent-primary)] hover:underline cursor-pointer"
                  >
                    全选
                  </button>
                  <button
                    type="button"
                    onClick={() => setSelectedTables({})}
                    className="text-[var(--text-muted)] hover:underline cursor-pointer"
                  >
                    清空
                  </button>
                </div>
              </div>
              <div className="max-h-40 overflow-y-auto divide-y divide-[var(--border-subtle)]/50">
                {info.tables.map((t) => {
                  const checked = Boolean(selectedTables[t.table]);
                  return (
                    <label
                      key={t.table}
                      className="flex items-center justify-between px-2.5 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer text-[11px]"
                    >
                      <span className="flex items-center gap-2 min-w-0">
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={(e) => setSelectedTables((prev) => ({ ...prev, [t.table]: e.target.checked }))}
                        />
                        <span className="font-mono-code truncate" title={t.table}>
                          {t.table}
                        </span>
                        {t.has_self_fk && (
                          <span className="px-1 py-0.2 rounded bg-purple-500/20 text-purple-300 text-[9px]">自引用外键</span>
                        )}
                      </span>
                      <span className="font-mono-code text-[10px] shrink-0 flex items-center gap-2">
                        {t.insert_count > 0 && <span className="text-emerald-400">+{t.insert_count.toLocaleString()}</span>}
                        {t.update_count > 0 && <span className="text-amber-400">~{t.update_count.toLocaleString()}</span>}
                        {t.delete_count > 0 && <span className="text-red-400">-{t.delete_count.toLocaleString()}</span>}
                      </span>
                    </label>
                  );
                })}
              </div>
            </div>

            {/* 安全护栏开关 */}
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-1.5 text-[11px]">
              <label className="flex items-center gap-2 cursor-pointer">
                <input type="checkbox" checked={backupBefore} onChange={(e) => setBackupBefore(e.target.checked)} />
                <Archive className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                <span>执行前先对涉及目标表自动生成 .dbbak 一致性快照备份</span>
              </label>
              <label className="flex items-center gap-2 cursor-pointer">
                <input type="checkbox" checked={disableFK} onChange={(e) => setDisableFK(e.target.checked)} />
                <span>临时关闭目标会话外键检查（推荐用于循环外键或局部选表回滚，结束自动恢复）</span>
              </label>
              <label className="flex items-center gap-2 cursor-pointer">
                <input type="checkbox" checked={skipErrors} onChange={(e) => setSkipErrors(e.target.checked)} />
                <span>遇单条错误跳过并继续（SAVEPOINT 隔离，适合容错幂等重放/补救回滚）</span>
              </label>
            </div>

            {/* 底部操作条：导出 SQL 逃生口 + 后台高性能流式执行 */}
            <div className="flex flex-wrap items-center justify-between gap-2 pt-2 border-t border-[var(--border-subtle)]">
              <div className="flex flex-wrap items-center gap-1.5">
                <a
                  href={checkedTableNames.length > 0 ? buildExportSQLUrl() : undefined}
                  onClick={(e) => {
                    if (checkedTableNames.length === 0) {
                      e.preventDefault();
                      toast.warning('请先勾选至少一张表');
                    }
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] no-underline cursor-pointer"
                  title="后端 O(1) 内存流式渲染并直接下载原生可执行 .sql 文件（脱离 DBStudio 也能跑，绝不卡死浏览器）"
                >
                  <Download className="w-3.5 h-3.5 text-sky-400" />
                  流式导出 {direction === 'rollback' ? '回滚' : '正向'} SQL
                </a>
                {onOpenSQLInEditor && (
                  <button
                    type="button"
                    disabled={previewBusy || checkedTableNames.length === 0}
                    onClick={() => void handleOpenPreviewInEditor()}
                    className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer disabled:opacity-40"
                    title="在查询编辑器中查看 SQL（超过 2000 条自动抽样前 500 条防卡顿）"
                  >
                    {previewBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <FileCode2 className="w-3.5 h-3.5" />}
                    {selectedRowStats.total > DIRECT_FULL_PREVIEW_THRESHOLD
                      ? `预览前 ${PREVIEW_SQL_SAFE_LIMIT} 条 SQL`
                      : '在编辑器查看 SQL'}
                  </button>
                )}
              </div>

              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => onOpenChange(false)}
                  className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  取消
                </button>
                <button
                  type="button"
                  disabled={submitting || checkedTableNames.length === 0 || !targetConnId}
                  onClick={() => void handleSubmitApply()}
                  className={`inline-flex items-center gap-1.5 px-4 py-1.5 rounded text-white font-medium cursor-pointer disabled:opacity-40 ${
                    direction === 'rollback'
                      ? 'bg-amber-600 hover:bg-amber-500'
                      : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
                  }`}
                >
                  {submitting ? (
                    <Loader2 className="w-3.5 h-3.5 animate-spin" />
                  ) : direction === 'rollback' ? (
                    <ShieldAlert className="w-3.5 h-3.5" />
                  ) : (
                    <Play className="w-3.5 h-3.5 fill-current" />
                  )}
                  {direction === 'rollback'
                    ? `启动后台精确回滚 (${selectedRowStats.total.toLocaleString()} 行)`
                    : `启动后台正向重放 (${selectedRowStats.total.toLocaleString()} 行)`}
                </button>
              </div>
            </div>
          </>
        )}
      </div>
    </Modal>
  );
}
