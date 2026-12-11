import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  AlertTriangle,
  Archive,
  ArrowLeftRight,
  Download,
  FileUp,
  Loader2,
  Play,
  RotateCcw,
  Upload,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import {
  extractApiError,
  type BackupInspectResult,
  type ColumnMapping,
  type ImportPreviewResult,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useJobStore } from '@/features/jobs/jobStore';

type ModalTab = 'export' | 'import' | 'backup' | 'restore' | 'transfer';

/**
 * 7 合 1 统一数据搬运工作室弹窗：
 * 大表流式导出 (CSV/XLSX/JSON/NDJSON/SQL) | 文件预检导入 | .dbbak 逻辑备份 | .dbbak 异构恢复 | 跨库在线直传与表复制
 */
export function DataTransferModal() {
  const modal = useWorkbenchStore((s) => s.transferModal);
  const closeModal = useWorkbenchStore((s) => s.closeTransferModal);
  const setJobDrawerOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);

  const [activeTab, setActiveTab] = useState<ModalTab>('export');
  const [busy, setBusy] = useState(false);

  // 通用源/目标参数
  const [srcConnId, setSrcConnId] = useState('');
  const [srcDb, setSrcDb] = useState('');
  const [srcSchema, setSrcSchema] = useState('');
  const [srcTable, setSrcTable] = useState('');

  const [dstConnId, setDstConnId] = useState('');
  const [dstDb, setDstDb] = useState('');
  const [dstSchema, setDstSchema] = useState('');
  const [dstTable, setDstTable] = useState('');

  // 导出选项
  const [exportFormat, setExportFormat] = useState<'csv' | 'xlsx' | 'json' | 'ndjson' | 'sql'>('xlsx');
  const [exportSQL, setExportSQL] = useState('');

  // 导入选项
  const [uploading, setUploading] = useState(false);
  const [importPreview, setImportPreview] = useState<ImportPreviewResult | null>(null);
  const [mappings, setMappings] = useState<ColumnMapping[]>([]);
  const [truncateFirst, setTruncateFirst] = useState(false);
  const [skipErrors, setSkipErrors] = useState(false);

  // 备份与恢复选项
  const [consistentSnapshot, setConsistentSnapshot] = useState(true);
  const [includeViews, setIncludeViews] = useState(true);
  const [includeRoutines, setIncludeRoutines] = useState(true);
  const [backupUploadId, setBackupUploadId] = useState('');
  const [backupInspect, setBackupInspect] = useState<BackupInspectResult | null>(null);
  const [dropIfExists, setDropIfExists] = useState(true);

  // 传输/复制选项
  const [includeData, setIncludeData] = useState(true);
  const [transferTablesText, setTransferTablesText] = useState('');

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
    enabled: modal.open,
  });

  const conns = connsQuery.data ?? [];

  useEffect(() => {
    if (!modal.open) return;
    setActiveTab(modal.initialTab);
    const wb = useWorkbenchStore.getState();
    const activeTabObj = wb.tabs.find((t) => t.id === wb.activeTabId);
    const defaultConn = modal.connId || activeTabObj?.connId || conns[0]?.conn_id || '';
    const defaultDb = modal.database ?? (modal.connId ? '' : activeTabObj?.database ?? '');
    const defaultSchema = modal.schema ?? (modal.connId ? '' : activeTabObj?.schema ?? '');
    setSrcConnId(defaultConn);
    setDstConnId(defaultConn);
    setSrcDb(defaultDb);
    setDstDb(defaultDb);
    setSrcSchema(defaultSchema);
    setDstSchema(defaultSchema);
    setSrcTable(modal.table ?? '');
    setDstTable(modal.table ? `${modal.table}_copy` : '');
    setTransferTablesText(modal.table ?? '');
    setExportSQL('');
    setImportPreview(null);
    setMappings([]);
    setBackupUploadId('');
    setBackupInspect(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [modal.open, modal.initialTab, modal.connId, modal.database, modal.schema, modal.table]);

  // 若打开时连接列表刚完成加载，自动补齐默认源/目标连接
  useEffect(() => {
    if (!modal.open || conns.length === 0) return;
    if (!srcConnId) setSrcConnId(conns[0]!.conn_id!);
    if (!dstConnId) setDstConnId(conns[0]!.conn_id!);
  }, [modal.open, conns, srcConnId, dstConnId]);

  const uploadFileToServer = async (file: File): Promise<{ upload_id: string; filename: string }> => {
    const fd = new FormData();
    fd.append('file', file);
    const res = await fetch(`${resolveBasePath()}/api/v1/pipeline/upload`, {
      method: 'POST',
      body: fd,
    });
    const json = await res.json();
    if (!res.ok || !json.upload_id) {
      throw new Error(json.detail || '上传文件失败');
    }
    return json;
  };

  const handleImportFileChange = async (file: File | null) => {
    if (!file) return;
    setUploading(true);
    try {
      const up = await uploadFileToServer(file);
      const ext = file.name.split('.').pop()?.toLowerCase() ?? 'csv';
      const fmt = ext === 'tsv' || ext === 'json' || ext === 'ndjson' ? ext : 'csv';
      const { data, error } = await apiClient.POST('/api/v1/pipeline/import/preview', {
        body: {
          upload_id: up.upload_id,
          filename: up.filename,
          format: fmt,
          conn_id: dstConnId || undefined,
          database: dstDb || undefined,
          schema: dstSchema || undefined,
          table: srcTable || dstTable || undefined,
        },
      });
      if (error || !data) {
        toast.error('预检导入文件失败', extractApiError(error));
        return;
      }
      setImportPreview(data);
      setMappings(data.auto_mappings);
      toast.success(`已解析文件 ${file.name}（约 ${data.estimated_rows} 行，${data.source_columns.length} 列）`);
    } catch (e) {
      toast.error('上传预检失败', extractApiError(e));
    } finally {
      setUploading(false);
    }
  };

  const handleBackupFileChange = async (file: File | null) => {
    if (!file) return;
    setUploading(true);
    try {
      const up = await uploadFileToServer(file);
      const { data, error } = await apiClient.POST('/api/v1/pipeline/backup/inspect', {
        body: { upload_id: up.upload_id },
      });
      if (error || !data) {
        toast.error('解析 .dbbak 备份包失败', extractApiError(error));
        return;
      }
      setBackupUploadId(up.upload_id);
      setBackupInspect(data);
      toast.success(`已识别 .dbbak 归档（${data.tables.length} 表 / ${data.total_rows} 行）`);
    } catch (e) {
      toast.error('上传备份包失败', extractApiError(e));
    } finally {
      setUploading(false);
    }
  };

  const openJobCenterOnSubmit = (jobRec: { id: string } & Record<string, any>) => {
    useJobStore.getState().upsertJob(jobRec as any);
    closeModal();
    setJobDrawerOpen(true);
  };

  const handleSubmit = async () => {
    setBusy(true);
    try {
      if (activeTab === 'export') {
        if (!srcConnId || (!srcTable.trim() && !exportSQL.trim())) {
          toast.warning('请选择连接并填写表名或自定义查询 SQL');
          return;
        }
        const { data, error } = await apiClient.POST('/api/v1/pipeline/export', {
          body: {
            conn_id: srcConnId,
            database: srcDb || undefined,
            schema: srcSchema || undefined,
            table: srcTable.trim() || undefined,
            sql: exportSQL.trim() || undefined,
            format: exportFormat,
          },
        });
        if (error || !data) {
          toast.error('提交导出任务失败', extractApiError(error));
          return;
        }
        toast.info('已提交后台流式导出任务');
        openJobCenterOnSubmit(data);
        return;
      }

      if (activeTab === 'import') {
        const targetTbl = srcTable.trim() || dstTable.trim();
        if (!importPreview || !dstConnId || !targetTbl) {
          toast.warning('请先上传导入文件并填写目标连接与目标表名');
          return;
        }
        const validMappings = mappings.filter((m) => m.source_column.trim() && m.target_column.trim());
        const fmt = (['csv', 'tsv', 'json', 'ndjson'].includes(importPreview.format)
          ? importPreview.format
          : 'csv') as 'csv' | 'tsv' | 'json' | 'ndjson';
        const { data, error } = await apiClient.POST('/api/v1/pipeline/import', {
          body: {
            upload_id: importPreview.upload_id,
            format: fmt,
            conn_id: dstConnId,
            database: dstDb || undefined,
            schema: dstSchema || undefined,
            table: targetTbl,
            mappings: validMappings,
            truncate_first: truncateFirst,
            skip_errors: skipErrors,
          },
        });
        if (error || !data) {
          toast.error('提交导入任务失败', extractApiError(error));
          return;
        }
        toast.info('已提交后台流式导入任务');
        openJobCenterOnSubmit(data);
        return;
      }

      if (activeTab === 'backup') {
        if (!srcConnId) {
          toast.warning('请选择源连接');
          return;
        }
        const tables = transferTablesText
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);
        const { data, error } = await apiClient.POST('/api/v1/pipeline/backup', {
          body: {
            conn_id: srcConnId,
            database: srcDb || undefined,
            schema: srcSchema || undefined,
            tables: tables.length > 0 ? tables : undefined,
            include_views: includeViews,
            include_routines: includeRoutines,
            consistent_snapshot: consistentSnapshot,
          },
        });
        if (error || !data) {
          toast.error('提交备份任务失败', extractApiError(error));
          return;
        }
        toast.info('已提交 .dbbak 逻辑备份任务');
        openJobCenterOnSubmit(data);
        return;
      }

      if (activeTab === 'restore') {
        if (!backupUploadId || !dstConnId) {
          toast.warning('请先上传 .dbbak 备份包并选择目标连接');
          return;
        }
        const { data, error } = await apiClient.POST('/api/v1/pipeline/restore', {
          body: {
            upload_id: backupUploadId,
            target_conn_id: dstConnId,
            target_database: dstDb || undefined,
            target_schema: dstSchema || undefined,
            drop_if_exists: dropIfExists,
            skip_errors: skipErrors,
          },
        });
        if (error || !data) {
          toast.error('提交恢复任务失败', extractApiError(error));
          return;
        }
        toast.info('已提交 .dbbak 恢复任务');
        openJobCenterOnSubmit(data);
        return;
      }

      if (activeTab === 'transfer') {
        if (!srcConnId || !dstConnId) {
          toast.warning('请选择源连接与目标连接');
          return;
        }
        const tables = transferTablesText
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);

        // 若单表且用户指定了不同的目标表名，走精确表复制接口；否则走多表在线直传
        if (tables.length === 1 && dstTable.trim() && dstTable.trim() !== tables[0]) {
          const { data, error } = await apiClient.POST('/api/v1/pipeline/copy', {
            body: {
              source_conn_id: srcConnId,
              source_database: srcDb || undefined,
              source_schema: srcSchema || undefined,
              source_table: tables[0]!,
              target_conn_id: dstConnId,
              target_database: dstDb || undefined,
              target_schema: dstSchema || undefined,
              target_table: dstTable.trim(),
              include_data: includeData,
              drop_if_exists: dropIfExists,
            },
          });
          if (error || !data) {
            toast.error('提交表复制任务失败', extractApiError(error));
            return;
          }
          toast.info('已提交表复制任务');
          openJobCenterOnSubmit(data);
          return;
        }

        const { data, error } = await apiClient.POST('/api/v1/pipeline/transfer', {
          body: {
            source_conn_id: srcConnId,
            source_database: srcDb || undefined,
            source_schema: srcSchema || undefined,
            tables: tables.length > 0 ? tables : undefined,
            target_conn_id: dstConnId,
            target_database: dstDb || undefined,
            target_schema: dstSchema || undefined,
            include_data: includeData,
            drop_if_exists: dropIfExists,
            consistent_snapshot: consistentSnapshot,
            skip_errors: skipErrors,
          },
        });
        if (error || !data) {
          toast.error('提交在线传输任务失败', extractApiError(error));
          return;
        }
        toast.info('已提交跨库在线传输任务');
        openJobCenterOnSubmit(data);
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={modal.open}
      onOpenChange={(open) => {
        if (!open) closeModal();
      }}
      title="数据搬运工作室（7 合 1 流式管道）"
      description="所有任务均使用独立连接在后台异步执行，绝不阻塞您的查询页签；进度与产物在「任务中心」实时查看"
      widthClass="max-w-3xl"
    >
      <div className="space-y-4 text-xs">
        {/* 模式切换 Tab */}
        <div className="flex flex-wrap gap-1 border-b border-[var(--border-subtle)] pb-2">
          {(
            [
              { id: 'export', label: '大表导出', icon: Download },
              { id: 'import', label: '文件导入', icon: Upload },
              { id: 'backup', label: '.dbbak 备份', icon: Archive },
              { id: 'restore', label: '.dbbak 恢复', icon: RotateCcw },
              { id: 'transfer', label: '在线传输 / 复制', icon: ArrowLeftRight },
            ] as const
          ).map((item) => {
            const Icon = item.icon;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => setActiveTab(item.id)}
                className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md cursor-pointer ${
                  activeTab === item.id
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <Icon className="w-3.5 h-3.5" />
                {item.label}
              </button>
            );
          })}
        </div>

        {/* ---- Tab 1: 流式大表导出 ---- */}
        {activeTab === 'export' && (
          <div className="space-y-3">
            <div className="grid grid-cols-2 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">源连接</span>
                <select
                  value={srcConnId}
                  onChange={(e) => setSrcConnId(e.target.value)}
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>
                      {c.name} ({c.driver})
                    </option>
                  ))}
                </select>
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">导出格式</span>
                <select
                  value={exportFormat}
                  onChange={(e) => setExportFormat(e.target.value as any)}
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  <option value="xlsx">Excel (.xlsx 原生流式)</option>
                  <option value="csv">CSV (UTF-8 BOM)</option>
                  <option value="json">JSON 数组</option>
                  <option value="ndjson">NDJSON (每行一条)</option>
                  <option value="sql">SQL INSERT 脚本</option>
                </select>
              </label>
            </div>
            <div className="grid grid-cols-3 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">数据库名（可选）</span>
                <input value={srcDb} onChange={(e) => setSrcDb(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">模式名（可选）</span>
                <input value={srcSchema} onChange={(e) => setSrcSchema(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">源表名</span>
                <input value={srcTable} onChange={(e) => setSrcTable(e.target.value)} placeholder="如 users" className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
            </div>
            <label className="block space-y-1">
              <span className="text-[var(--text-secondary)]">或自定义导出查询 SQL（填写后优先于上方表名）</span>
              <textarea
                rows={3}
                value={exportSQL}
                onChange={(e) => setExportSQL(e.target.value)}
                placeholder="例如：SELECT * FROM orders WHERE created_at >= '2026-01-01'"
                className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
            </label>
          </div>
        )}

        {/* ---- Tab 2: 文件预检导入 ---- */}
        {activeTab === 'import' && (
          <div className="space-y-3">
            <div className="grid grid-cols-4 gap-2.5">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标连接</span>
                <select value={dstConnId} onChange={(e) => setDstConnId(e.target.value)} className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]">
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>{c.name}</option>
                  ))}
                </select>
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标库</span>
                <input value={dstDb} onChange={(e) => setDstDb(e.target.value)} className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">模式</span>
                <input value={dstSchema} onChange={(e) => setDstSchema(e.target.value)} className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标表名 *</span>
                <input value={srcTable} onChange={(e) => setSrcTable(e.target.value)} placeholder="表名" className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
            </div>

            <label className="flex items-center justify-center gap-2 p-4 rounded-lg border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] cursor-pointer bg-[var(--bg-canvas)]">
              {uploading ? <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" /> : <FileUp className="w-4 h-4 text-[var(--accent-primary)]" />}
              <span>{importPreview ? `已上传：${importPreview.filename}（点击重选）` : '点击选择本地 CSV / TSV / JSON / NDJSON 文件进行自动预检'}</span>
              <input
                type="file"
                accept=".csv,.tsv,.json,.ndjson,.txt"
                className="hidden"
                onChange={(e) => void handleImportFileChange(e.target.files?.[0] ?? null)}
              />
            </label>

            {importPreview && (
              <div className="space-y-2">
                {importPreview.warnings.length > 0 && (
                  <div className="p-2 rounded bg-amber-500/12 border border-amber-500/30 text-[var(--accent-warning)] space-y-0.5">
                    {importPreview.warnings.map((w, i) => (
                      <div key={i} className="flex items-center gap-1"><AlertTriangle className="w-3.5 h-3.5 shrink-0" /> {w}</div>
                    ))}
                  </div>
                )}
                <div className="text-[11px] text-[var(--text-secondary)]">
                  自动列映射（共 {mappings.length} 列，预估 {importPreview.estimated_rows} 行）：
                </div>
                <div className="max-h-36 overflow-y-auto space-y-1.5 pr-1">
                  {mappings.map((m, idx) => (
                    <div key={idx} className="grid grid-cols-12 gap-2 items-center">
                      <input
                        value={m.source_column}
                        readOnly
                        className="col-span-5 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-elevated)] font-mono-code"
                      />
                      <span className="col-span-2 text-center text-[var(--text-muted)]">→</span>
                      <input
                        value={m.target_column}
                        onChange={(e) =>
                          setMappings((prev) =>
                            prev.map((it, i) => (i === idx ? { ...it, target_column: e.target.value } : it)),
                          )
                        }
                        className="col-span-5 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                      />
                    </div>
                  ))}
                </div>
              </div>
            )}

            <div className="flex items-center gap-4 pt-1">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={truncateFirst} onChange={(e) => setTruncateFirst(e.target.checked)} />
                导入前清空目标表
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={skipErrors} onChange={(e) => setSkipErrors(e.target.checked)} />
                遇问题行跳过并记录告警
              </label>
            </div>
          </div>
        )}

        {/* ---- Tab 3: .dbbak 强语义备份 ---- */}
        {activeTab === 'backup' && (
          <div className="space-y-3">
            <div className="grid grid-cols-3 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">源连接</span>
                <select value={srcConnId} onChange={(e) => setSrcConnId(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]">
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>{c.name} ({c.driver})</option>
                  ))}
                </select>
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">数据库名</span>
                <input value={srcDb} onChange={(e) => setSrcDb(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">模式名（可选）</span>
                <input value={srcSchema} onChange={(e) => setSrcSchema(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
            </div>
            <label className="block space-y-1">
              <span className="text-[var(--text-secondary)]">指定备份表名（逗号分隔，留空表示备份该库/模式下全部表）</span>
              <input
                value={transferTablesText}
                onChange={(e) => setTransferTablesText(e.target.value)}
                placeholder="留空 = 全量备份"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
            </label>
            <div className="flex flex-wrap items-center gap-4">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={consistentSnapshot} onChange={(e) => setConsistentSnapshot(e.target.checked)} />
                开启一致性事务快照读（推荐）
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={includeViews} onChange={(e) => setIncludeViews(e.target.checked)} />
                包含视图源码
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={includeRoutines} onChange={(e) => setIncludeRoutines(e.target.checked)} />
                包含函数 / 存储过程 / 触发器源码
              </label>
            </div>
          </div>
        )}

        {/* ---- Tab 4: .dbbak 预检与异构恢复 ---- */}
        {activeTab === 'restore' && (
          <div className="space-y-3">
            <label className="flex items-center justify-center gap-2 p-4 rounded-lg border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] cursor-pointer bg-[var(--bg-canvas)]">
              {uploading ? <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" /> : <Archive className="w-4 h-4 text-[var(--accent-primary)]" />}
              <span>{backupInspect ? `已加载备份：来源 ${backupInspect.source_dialect}（${backupInspect.tables.length} 表 / ${backupInspect.total_rows} 行）` : '点击选择本地 .dbbak 归档文件预检'}</span>
              <input
                type="file"
                accept=".dbbak,.zip"
                className="hidden"
                onChange={(e) => void handleBackupFileChange(e.target.files?.[0] ?? null)}
              />
            </label>

            {backupInspect && (
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1.5 max-h-32 overflow-y-auto">
                <div className="text-[11px] text-[var(--text-secondary)]">
                  快照模式：{backupInspect.snapshot_mode || '标准'} · 源库：{backupInspect.database || '-'} · 视图/例程：{backupInspect.object_count}
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {backupInspect.tables.map((t) => (
                    <span key={t.name} className="px-2 py-0.5 rounded bg-[var(--bg-elevated)] font-mono-code text-[11px]">
                      {t.name} ({t.row_count})
                    </span>
                  ))}
                </div>
              </div>
            )}

            <div className="grid grid-cols-3 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标连接（支持异构跨方言恢复）</span>
                <select value={dstConnId} onChange={(e) => setDstConnId(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]">
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>{c.name} ({c.driver})</option>
                  ))}
                </select>
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标库</span>
                <input value={dstDb} onChange={(e) => setDstDb(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标模式</span>
                <input value={dstSchema} onChange={(e) => setDstSchema(e.target.value)} className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </label>
            </div>
            <div className="flex items-center gap-4">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={dropIfExists} onChange={(e) => setDropIfExists(e.target.checked)} />
                恢复前删除目标同名表 (DROP IF EXISTS)
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={skipErrors} onChange={(e) => setSkipErrors(e.target.checked)} />
                遇错跳过继续
              </label>
            </div>
          </div>
        )}

        {/* ---- Tab 5: 跨库在线直传 / 表复制 ---- */}
        {activeTab === 'transfer' && (
          <div className="space-y-3">
            <div className="grid grid-cols-2 gap-3">
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="font-semibold text-[var(--accent-primary)]">源端（Source）</div>
                <select value={srcConnId} onChange={(e) => setSrcConnId(e.target.value)} className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]">
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>{c.name} ({c.driver})</option>
                  ))}
                </select>
                <div className="grid grid-cols-2 gap-2">
                  <input value={srcDb} onChange={(e) => setSrcDb(e.target.value)} placeholder="源库名" className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
                  <input value={srcSchema} onChange={(e) => setSrcSchema(e.target.value)} placeholder="源模式" className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
                </div>
                <input value={transferTablesText} onChange={(e) => setTransferTablesText(e.target.value)} placeholder="表名（逗号分隔，留空=整库）" className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </div>

              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="font-semibold text-[var(--accent-success)]">目标端（Target）</div>
                <select value={dstConnId} onChange={(e) => setDstConnId(e.target.value)} className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]">
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>{c.name} ({c.driver})</option>
                  ))}
                </select>
                <div className="grid grid-cols-2 gap-2">
                  <input value={dstDb} onChange={(e) => setDstDb(e.target.value)} placeholder="目标库名" className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
                  <input value={dstSchema} onChange={(e) => setDstSchema(e.target.value)} placeholder="目标模式" className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
                </div>
                <input value={dstTable} onChange={(e) => setDstTable(e.target.value)} placeholder="单表复制重命名（多表时留空）" className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code" />
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-4">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={includeData} onChange={(e) => setIncludeData(e.target.checked)} />
                复制表数据（不勾选仅复制结构）
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={dropIfExists} onChange={(e) => setDropIfExists(e.target.checked)} />
                覆盖目标同名表
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={skipErrors} onChange={(e) => setSkipErrors(e.target.checked)} />
                遇错跳过继续
              </label>
            </div>
          </div>
        )}

        {/* 底部提交栏 */}
        <div className="flex justify-end gap-2 pt-3 border-t border-[var(--border-subtle)]">
          <button
            type="button"
            onClick={closeModal}
            className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            取消
          </button>
          <button
            type="button"
            disabled={busy || uploading}
            onClick={() => void handleSubmit()}
            className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer disabled:opacity-45"
          >
            {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Play className="w-3.5 h-3.5 fill-current" />}
            启动后台任务
          </button>
        </div>
      </div>
    </Modal>
  );
}
