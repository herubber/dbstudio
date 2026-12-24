import { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  AlertTriangle,
  Archive,
  ArrowLeftRight,
  ArrowRight,
  CheckSquare,
  Code2,
  Download,
  GitBranch,
  Layers,
  Loader2,
  Play,
  RotateCcw,
  Square,
  Trash2,
  Upload,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import { useCatalogBrowse } from '@/shared/api/useCatalogBrowse';
import {
  extractApiError,
  type BackupInspectResult,
  type ColumnMapping,
  type ColumnTransformRule,
  type ImportOrderPlan,
  type ImportPreviewResult,
  type ImportRowFilter,
  type LocalUploadFile,
} from '@/shared/api/types';
import { ComboInput, type ComboOption } from '@/shared/ui/ComboInput';
import { Modal } from '@/shared/ui/Modal';
import { TableMultiPicker } from '@/shared/ui/TableMultiPicker';
import { TransformRulesEditor } from '@/shared/ui/TransformRulesEditor';
import { toast } from '@/shared/ui/Toast';
import { QuickHelpButton } from '@/features/help/QuickHelpDrawer';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { useJobStore } from '@/features/jobs/jobStore';
import { ImportMappingPanel } from './ImportMappingPanel';
import { LocalUploadPicker } from './LocalUploadPicker';

type ModalTab = 'export' | 'import' | 'backup' | 'restore' | 'transfer';

interface BatchQueueRow {
  id: string;
  uploadId: string;
  filename: string;
  format: 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx';
  sheet?: string;
  targetTable: string;
  enabled: boolean;
}

function guessTableFromFilename(filename: string): string {
  const base = filename.replace(/^.*[\\/]/, '');
  const dot = base.lastIndexOf('.');
  return dot > 0 ? base.slice(0, dot) : base;
}

function detectFormatFromName(filename: string): 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx' {
  const ext = filename.split('.').pop()?.toLowerCase() ?? 'csv';
  if (ext === 'xlsx') return 'xlsx';
  if (ext === 'tsv') return 'tsv';
  if (ext === 'json') return 'json';
  if (ext === 'ndjson' || ext === 'jsonl') return 'ndjson';
  return 'csv';
}

/**
 * 7 合 1 统一数据搬运工作室弹窗（全面联动升级版）：
 * - 源/目标库、模式、表、列全链路自动下拉提示与输入过滤；
 * - 大表部分导出（列勾选 + WHERE 条件 + ORDER BY + LIMIT + SQL 预览）；
 * - 文件导入支持 Excel(.xlsx 多 Sheet) / CSV / TSV / JSON / NDJSON，支持本地上传或扫描项目 upload 文件夹，
 *   支持行范围与多条件筛选、表格化高级列映射、以及多表/多 Sheet 外键拓扑自动排序批量导入；
 * - 备份 / 恢复 / 跨库传输全部升级为可视化多选表选择器。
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

  // Tab 1: 导出选项（结构化部分导出 vs 自定义 SQL）
  const [exportFormat, setExportFormat] = useState<'csv' | 'xlsx' | 'json' | 'ndjson' | 'sql'>('xlsx');
  const [exportMode, setExportMode] = useState<'table' | 'sql'>('table');
  const [exportColumns, setExportColumns] = useState<string[]>([]);
  const [exportWhere, setExportWhere] = useState('');
  const [exportOrderBy, setExportOrderBy] = useState('');
  const [exportLimit, setExportLimit] = useState('');
  const [exportSQL, setExportSQL] = useState('');

  // Tab 2: 导入选项（单表精细导入 vs 多表/多 Sheet 自动外键排序批量导入）
  const [importMode, setImportMode] = useState<'single' | 'batch'>('single');
  const [uploading, setUploading] = useState(false);
  const [importPreview, setImportPreview] = useState<ImportPreviewResult | null>(null);
  const [mappings, setMappings] = useState<ColumnMapping[]>([]);
  const [importStartRow, setImportStartRow] = useState('');
  const [importMaxRows, setImportMaxRows] = useState('');
  const [importFilterLogic, setImportFilterLogic] = useState<'and' | 'or'>('and');
  const [importFilters, setImportFilters] = useState<ImportRowFilter[]>([]);
  const [truncateFirst, setTruncateFirst] = useState(false);
  const [skipErrors, setSkipErrors] = useState(false);
  const [disableFKChecks, setDisableFKChecks] = useState(false);

  // 多表批量导入队列与外键规划
  const [batchQueue, setBatchQueue] = useState<BatchQueueRow[]>([]);
  const [autoOrderFK, setAutoOrderFK] = useState(true);
  const [fkPlan, setFkPlan] = useState<ImportOrderPlan | null>(null);
  const [fkPlanLoading, setFkPlanLoading] = useState(false);

  // Tab 3 & 4: 备份与恢复选项
  const [backupAllTables, setBackupAllTables] = useState(true);
  const [backupSelectedTables, setBackupSelectedTables] = useState<string[]>([]);
  const [consistentSnapshot, setConsistentSnapshot] = useState(true);
  const [includeViews, setIncludeViews] = useState(true);
  const [includeRoutines, setIncludeRoutines] = useState(true);
  const [backupCompression, setBackupCompression] = useState<'zstd' | 'zstd_best' | 'gzip' | 'none'>('zstd');

  const [backupUploadId, setBackupUploadId] = useState('');
  const [backupFilename, setBackupFilename] = useState('');
  const [backupInspect, setBackupInspect] = useState<BackupInspectResult | null>(null);
  const [restoreAllTables, setRestoreAllTables] = useState(true);
  const [restoreSelectedTables, setRestoreSelectedTables] = useState<string[]>([]);
  const [dropIfExists, setDropIfExists] = useState(true);

  // 冲突写入策略、列变换与后置 SQL（离线导入 / 批量导入 / 在线传输共用）
  const [conflictMode, setConflictMode] = useState<'insert' | 'skip' | 'upsert'>('insert');
  const [conflictKeysText, setConflictKeysText] = useState('');
  const [pipelineTransforms, setPipelineTransforms] = useState<ColumnTransformRule[]>([]);
  const [pipelinePostSQL, setPipelinePostSQL] = useState('');
  const [showWriteAdvanced, setShowWriteAdvanced] = useState(false);

  // Tab 5: 跨库在线直传 / 复制选项
  const [transferAllTables, setTransferAllTables] = useState(true);
  const [transferSelectedTables, setTransferSelectedTables] = useState<string[]>([]);
  const [includeData, setIncludeData] = useState(true);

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

  // 源端与目标端元数据联动速查（全 5 个 Tab 共享缓存）
  const needSrcBrowse = modal.open && (activeTab === 'export' || activeTab === 'backup' || activeTab === 'transfer');
  const needDstBrowse = modal.open && (activeTab === 'import' || activeTab === 'restore' || activeTab === 'transfer');

  const srcBrowse = useCatalogBrowse({
    connId: srcConnId,
    database: srcDb,
    schema: srcSchema,
    table: activeTab === 'export' ? srcTable : '',
    enabled: needSrcBrowse,
  });

  const dstBrowse = useCatalogBrowse({
    connId: dstConnId,
    database: dstDb,
    schema: dstSchema,
    table: activeTab === 'import' ? dstTable : '',
    enabled: needDstBrowse,
  });

  // 打开弹窗时初始化上下文（从右键对象树或当前查询页签精准带入）
  useEffect(() => {
    if (!modal.open) return;
    setActiveTab(modal.initialTab);
    const wb = useWorkbenchStore.getState();
    const activeTabObj = wb.tabs.find((t) => t.id === wb.activeTabId);
    const defaultConn = modal.connId || activeTabObj?.connId || conns[0]?.conn_id || '';
    const defaultDb = modal.database ?? (modal.connId ? '' : activeTabObj?.database ?? '');
    const defaultSchema = modal.schema ?? (modal.connId ? '' : activeTabObj?.schema ?? '');
    const initTable = modal.table ?? '';

    setSrcConnId(defaultConn);
    setDstConnId(defaultConn);
    setSrcDb(defaultDb);
    setDstDb(defaultDb);
    setSrcSchema(defaultSchema);
    setDstSchema(defaultSchema);
    setSrcTable(initTable);
    setDstTable(modal.initialTab === 'import' ? initTable : initTable ? `${initTable}_copy` : '');

    // 导出重置
    setExportMode('table');
    setExportColumns([]);
    setExportWhere('');
    setExportOrderBy('');
    setExportLimit('');
    setExportSQL('');

    // 导入重置
    setImportMode('single');
    setImportPreview(null);
    setMappings([]);
    setImportStartRow('');
    setImportMaxRows('');
    setImportFilterLogic('and');
    setImportFilters([]);
    setBatchQueue([]);
    setFkPlan(null);
    setDisableFKChecks(false);

    // 备份/恢复/传输重置
    setBackupAllTables(!initTable);
    setBackupSelectedTables(initTable ? [initTable] : []);
    setBackupUploadId('');
    setBackupFilename('');
    setBackupInspect(null);
    setRestoreAllTables(true);
    setRestoreSelectedTables([]);

    setTransferAllTables(!initTable);
    setTransferSelectedTables(initTable ? [initTable] : []);
    setConflictMode('insert');
    setConflictKeysText('');
    setPipelineTransforms([]);
    setPipelinePostSQL('');
    setShowWriteAdvanced(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [modal.open, modal.initialTab, modal.connId, modal.database, modal.schema, modal.table]);

  // 连接列表首次加载完毕时补齐默认连接（必须用函数式更新，避免同帧覆盖上方初始化 effect 设定的激活页签连接）
  useEffect(() => {
    if (!modal.open || conns.length === 0) return;
    const firstId = conns[0]!.conn_id!;
    setSrcConnId((prev) => prev || firstId);
    setDstConnId((prev) => prev || firstId);
  }, [modal.open, conns]);

  // 源端自动补齐默认库 / 默认模式
  useEffect(() => {
    if (!needSrcBrowse) return;
    if (!srcDb && srcBrowse.defaultDatabase) {
      setSrcDb(srcBrowse.defaultDatabase);
    }
    if (srcBrowse.supportsSchema && !srcSchema && srcBrowse.defaultSchema) {
      setSrcSchema(srcBrowse.defaultSchema);
    }
  }, [needSrcBrowse, srcDb, srcSchema, srcBrowse.defaultDatabase, srcBrowse.defaultSchema, srcBrowse.supportsSchema]);

  // 目标端自动补齐默认库 / 默认模式
  useEffect(() => {
    if (!needDstBrowse) return;
    if (!dstDb && dstBrowse.defaultDatabase) {
      setDstDb(dstBrowse.defaultDatabase);
    }
    if (dstBrowse.supportsSchema && !dstSchema && dstBrowse.defaultSchema) {
      setDstSchema(dstBrowse.defaultSchema);
    }
  }, [needDstBrowse, dstDb, dstSchema, dstBrowse.defaultDatabase, dstBrowse.defaultSchema, dstBrowse.supportsSchema]);

  // 导出表切换或列加载完成时默认全选导出列
  useEffect(() => {
    if (activeTab !== 'export') return;
    if (srcBrowse.columns.length > 0) {
      setExportColumns(srcBrowse.columns.map((c) => c.name));
    } else {
      setExportColumns([]);
    }
  }, [activeTab, srcTable, srcBrowse.columns]);

  // 导入单表模式下，当用户已选文件后再切换目标表，自动按最新目标列重新匹配（无需重新上传）
  useEffect(() => {
    if (activeTab !== 'import' || importMode !== 'single' || !importPreview || !dstConnId || !dstTable.trim()) {
      return;
    }
    if (dstBrowse.columns.length === 0) return;
    const byLower = new Map(dstBrowse.columns.map((c) => [c.name.toLowerCase(), c.name]));
    const used = new Set<string>();
    const next: ColumnMapping[] = importPreview.source_columns.map((sc) => {
      const m = byLower.get(sc.trim().toLowerCase());
      if (m && !used.has(m.toLowerCase())) {
        used.add(m.toLowerCase());
        return { mode: 'column', source_column: sc, target_column: m, null_if_empty: true };
      }
      return { mode: 'skip', source_column: sc, target_column: '', null_if_empty: true };
    });
    setMappings(next);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dstTable, dstBrowse.columns]);

  // 多表批量导入队列变更时，自动规划外键拓扑顺序
  const enabledBatchTablesKey = useMemo(
    () =>
      batchQueue
        .filter((r) => r.enabled && r.targetTable.trim() !== '')
        .map((r) => r.targetTable.trim())
        .join('|'),
    [batchQueue],
  );

  useEffect(() => {
    if (activeTab !== 'import' || importMode !== 'batch' || !dstConnId) {
      setFkPlan(null);
      return;
    }
    const tables = enabledBatchTablesKey ? enabledBatchTablesKey.split('|') : [];
    if (tables.length < 2) {
      setFkPlan(null);
      return;
    }
    let cancelled = false;
    setFkPlanLoading(true);
    apiClient
      .POST('/api/v1/pipeline/import/plan-order', {
        body: {
          conn_id: dstConnId,
          database: dstDb || undefined,
          schema: dstSchema || undefined,
          tables,
        },
      })
      .then(({ data }) => {
        if (!cancelled && data) setFkPlan(data);
      })
      .finally(() => {
        if (!cancelled) setFkPlanLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [activeTab, importMode, dstConnId, dstDb, dstSchema, enabledBatchTablesKey]);

  // 组合框选项转换
  const srcDbOptions: ComboOption[] = useMemo(
    () => srcBrowse.databases.map((d) => ({ value: d.name, sublabel: d.charset || undefined })),
    [srcBrowse.databases],
  );
  const srcSchemaOptions: ComboOption[] = useMemo(
    () => srcBrowse.schemas.map((s) => ({ value: s.name })),
    [srcBrowse.schemas],
  );
  const srcBaseTables = useMemo(
    () => srcBrowse.tables.filter((t) => t.kind === 'table'),
    [srcBrowse.tables],
  );
  const srcTableOptions: ComboOption[] = useMemo(
    () =>
      srcBrowse.tables.map((t) => ({
        value: t.name,
        badge: t.kind === 'table' ? '表' : t.kind === 'mview' ? '物化视图' : '视图',
        sublabel: t.comment || ((t.estimated_rows ?? 0) > 0 ? `约 ${t.estimated_rows} 行` : undefined),
      })),
    [srcBrowse.tables],
  );

  const dstDbOptions: ComboOption[] = useMemo(
    () => dstBrowse.databases.map((d) => ({ value: d.name, sublabel: d.charset || undefined })),
    [dstBrowse.databases],
  );
  const dstSchemaOptions: ComboOption[] = useMemo(
    () => dstBrowse.schemas.map((s) => ({ value: s.name })),
    [dstBrowse.schemas],
  );
  const dstTableOptions: ComboOption[] = useMemo(
    () =>
      dstBrowse.tables
        .filter((t) => t.kind === 'table')
        .map((t) => ({
          value: t.name,
          badge: '表',
          sublabel: t.comment || ((t.estimated_rows ?? 0) > 0 ? `约 ${t.estimated_rows} 行` : undefined),
        })),
    [dstBrowse.tables],
  );

  // 实时预览即将执行的导出 SQL
  const exportPreviewSQL = useMemo(() => {
    if (!srcTable.trim()) return '';
    const colExpr =
      exportColumns.length > 0 && exportColumns.length < srcBrowse.columns.length
        ? exportColumns.join(', ')
        : '*';
    const tblRef = srcSchema.trim() && srcBrowse.supportsSchema ? `${srcSchema.trim()}.${srcTable.trim()}` : srcTable.trim();
    const parts = [`SELECT ${colExpr} FROM ${tblRef}`];
    if (exportWhere.trim()) {
      const w = exportWhere.trim().replace(/^where\s+/i, '');
      parts.push(`WHERE ${w}`);
    }
    if (exportOrderBy.trim()) {
      const o = exportOrderBy.trim().replace(/^order\s+by\s+/i, '');
      parts.push(`ORDER BY ${o}`);
    }
    const lim = Number(exportLimit);
    if (exportLimit.trim() && !Number.isNaN(lim) && lim > 0) {
      parts.push(`LIMIT ${Math.floor(lim)}`);
    }
    return parts.join(' ');
  }, [srcTable, srcSchema, srcBrowse.supportsSchema, srcBrowse.columns.length, exportColumns, exportWhere, exportOrderBy, exportLimit]);

  const uploadFileToServer = async (file: File): Promise<{ upload_id: string; filename: string }> => {
    const fd = new FormData();
    fd.append('file', file);
    const res = await fetch(`${resolveBasePath()}/api/v1/pipeline/upload`, {
      method: 'POST',
      credentials: 'same-origin',
      body: fd,
    });
    const json = await res.json();
    if (!res.ok || !json.upload_id) {
      throw new Error(json.detail || '上传文件失败');
    }
    return json;
  };

  const runImportPreview = async (
    uploadId: string,
    filename: string,
    format: 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx',
    sheet?: string,
  ) => {
    setUploading(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/pipeline/import/preview', {
        body: {
          upload_id: uploadId,
          filename,
          format,
          sheet: sheet || undefined,
          conn_id: dstConnId || undefined,
          database: dstDb || undefined,
          schema: dstSchema || undefined,
          table: dstTable.trim() || undefined,
        },
      });
      if (error || !data) {
        toast.error('预检导入文件失败', extractApiError(error));
        return null;
      }
      setImportPreview(data);
      setMappings(data.auto_mappings);
      toast.success(
        `已解析 ${filename}${data.selected_sheet ? ` [${data.selected_sheet}]` : ''}（约 ${data.estimated_rows} 行，${data.source_columns.length} 列）`,
      );
      return data;
    } catch (e) {
      toast.error('预检失败', extractApiError(e));
      return null;
    } finally {
      setUploading(false);
    }
  };

  const handleSingleImportUpload = async (file: File) => {
    setUploading(true);
    try {
      const up = await uploadFileToServer(file);
      const fmt = detectFormatFromName(file.name);
      await runImportPreview(up.upload_id, up.filename, fmt);
    } catch (e) {
      toast.error('上传预检失败', extractApiError(e));
      setUploading(false);
    }
  };

  const handleSingleImportSelectLocal = async (f: LocalUploadFile) => {
    const fmt = (['csv', 'tsv', 'json', 'ndjson', 'xlsx'].includes(f.format) ? f.format : 'csv') as
      | 'csv'
      | 'tsv'
      | 'json'
      | 'ndjson'
      | 'xlsx';
    await runImportPreview(f.upload_id, f.filename, fmt);
  };

  // 批量模式：上传文件（若是多 Sheet Excel 自动展开全部工作表）
  const handleBatchUploadFile = async (file: File) => {
    setUploading(true);
    try {
      const up = await uploadFileToServer(file);
      const fmt = detectFormatFromName(file.name);
      await appendFileToBatchQueue(up.upload_id, up.filename, fmt);
    } catch (e) {
      toast.error('上传批量文件失败', extractApiError(e));
    } finally {
      setUploading(false);
    }
  };

  const appendFileToBatchQueue = async (
    uploadId: string,
    filename: string,
    format: 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx',
  ) => {
    const existingTbls = new Map(dstBrowse.tables.map((t) => [t.name.toLowerCase(), t.name]));
    const resolveTargetName = (candidate: string) => existingTbls.get(candidate.toLowerCase()) ?? candidate;

    if (format === 'xlsx') {
      const { data, error } = await apiClient.POST('/api/v1/pipeline/import/preview', {
        body: { upload_id: uploadId, filename, format: 'xlsx' },
      });
      if (error || !data) {
        toast.error(`解析 Excel ${filename} 失败`, extractApiError(error));
        return;
      }
      const sheets = data.sheets.length > 0 ? data.sheets : ['Sheet1'];
      const newRows: BatchQueueRow[] = sheets.map((sh) => ({
        id: `${uploadId}::${sh}`,
        uploadId,
        filename,
        format: 'xlsx',
        sheet: sh,
        targetTable: resolveTargetName(sh),
        enabled: true,
      }));
      setBatchQueue((prev) => {
        const exists = new Set(prev.map((p) => p.id));
        return [...prev, ...newRows.filter((r) => !exists.has(r.id))];
      });
      toast.success(`已从 ${filename} 添加 ${sheets.length} 个工作表到批量导入队列`);
      return;
    }

    const guessed = resolveTargetName(guessTableFromFilename(filename));
    const rowId = `${uploadId}::`;
    setBatchQueue((prev) => {
      if (prev.some((p) => p.id === rowId)) return prev;
      return [
        ...prev,
        {
          id: rowId,
          uploadId,
          filename,
          format,
          targetTable: guessed,
          enabled: true,
        },
      ];
    });
  };

  const handleToggleMultiLocalBatchFile = (f: LocalUploadFile) => {
    const exists = batchQueue.some((r) => r.uploadId === f.upload_id);
    if (exists) {
      setBatchQueue((prev) => prev.filter((r) => r.uploadId !== f.upload_id));
      return;
    }
    const fmt = (['csv', 'tsv', 'json', 'ndjson', 'xlsx'].includes(f.format) ? f.format : 'csv') as
      | 'csv'
      | 'tsv'
      | 'json'
      | 'ndjson'
      | 'xlsx';
    void appendFileToBatchQueue(f.upload_id, f.filename, fmt);
  };

  const runBackupInspect = async (uploadId: string, filename: string) => {
    setUploading(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/pipeline/backup/inspect', {
        body: { upload_id: uploadId },
      });
      if (error || !data) {
        toast.error('解析 .dbbak 备份包失败', extractApiError(error));
        return;
      }
      setBackupUploadId(uploadId);
      setBackupFilename(filename);
      setBackupInspect(data);
      setRestoreAllTables(true);
      setRestoreSelectedTables(data.tables.map((t) => t.name));
      toast.success(`已识别 .dbbak 归档（${data.tables.length} 表 / ${data.total_rows} 行）`);
    } catch (e) {
      toast.error('解析备份包失败', extractApiError(e));
    } finally {
      setUploading(false);
    }
  };

  const handleBackupUpload = async (file: File) => {
    setUploading(true);
    try {
      const up = await uploadFileToServer(file);
      await runBackupInspect(up.upload_id, up.filename);
    } catch (e) {
      toast.error('上传备份包失败', extractApiError(e));
      setUploading(false);
    }
  };

  const openJobCenterOnSubmit = (jobRec: { id: string } & Record<string, unknown>) => {
    useJobStore.getState().upsertJob(jobRec as never);
    closeModal();
    setJobDrawerOpen(true);
  };

  const handleSubmit = async () => {
    setBusy(true);
    try {
      // ---- 1. 导出 ----
      if (activeTab === 'export') {
        if (!srcConnId) {
          toast.warning('请选择源连接');
          return;
        }
        if (exportMode === 'sql' && !exportSQL.trim()) {
          toast.warning('请输入自定义导出查询 SQL');
          return;
        }
        if (exportMode === 'table' && !srcTable.trim()) {
          toast.warning('请选择或输入要导出的源表名');
          return;
        }
        const limitNum = exportLimit.trim() ? Number(exportLimit) : 0;
        if (exportMode === 'table' && exportLimit.trim() && (Number.isNaN(limitNum) || limitNum <= 0)) {
          toast.warning('最多导出行数必须为正整数');
          return;
        }
        const useAllCols =
          exportColumns.length === 0 || (srcBrowse.columns.length > 0 && exportColumns.length === srcBrowse.columns.length);

        const { data, error } = await apiClient.POST('/api/v1/pipeline/export', {
          body: {
            conn_id: srcConnId,
            database: srcDb || undefined,
            schema: srcSchema || undefined,
            table: exportMode === 'table' ? srcTable.trim() : undefined,
            columns: exportMode === 'table' && !useAllCols ? exportColumns : undefined,
            where_clause: exportMode === 'table' && exportWhere.trim() ? exportWhere.trim() : undefined,
            order_by: exportMode === 'table' && exportOrderBy.trim() ? exportOrderBy.trim() : undefined,
            limit: exportMode === 'table' && limitNum > 0 ? Math.floor(limitNum) : undefined,
            sql: exportMode === 'sql' ? exportSQL.trim() : undefined,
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

      // ---- 2. 导入 ----
      if (activeTab === 'import') {
        if (!dstConnId) {
          toast.warning('请选择目标连接');
          return;
        }

        if (importMode === 'batch') {
          const activeItems = batchQueue.filter((r) => r.enabled && r.targetTable.trim() !== '');
          if (activeItems.length === 0) {
            toast.warning('请在批量队列中至少启用一个文件或工作表，并指定目标表名');
            return;
          }
          const { data, error } = await apiClient.POST('/api/v1/pipeline/import/batch', {
            body: {
              conn_id: dstConnId,
              database: dstDb || undefined,
              schema: dstSchema || undefined,
              auto_order_fk: autoOrderFK,
              disable_fk_checks: disableFKChecks,
              conflict_mode: conflictMode,
              transforms: pipelineTransforms.length > 0 ? pipelineTransforms : undefined,
              post_sql: pipelinePostSQL.trim() || undefined,
              truncate_first: truncateFirst,
              skip_errors: skipErrors,
              items: activeItems.map((r) => ({
                upload_id: r.uploadId,
                format: r.format,
                sheet: r.sheet || undefined,
                table: r.targetTable.trim(),
              })),
            },
          });
          if (error || !data) {
            toast.error('提交批量导入任务失败', extractApiError(error));
            return;
          }
          toast.info(`已提交多表批量导入任务（${activeItems.length} 项${autoOrderFK ? '，自动外键排序' : ''}）`);
          openJobCenterOnSubmit(data);
          return;
        }

        // 单表精细导入
        if (!importPreview || !dstTable.trim()) {
          toast.warning('请先选择导入文件并指定目标表名');
          return;
        }
        const validMappings = mappings.filter((m) => {
          const mode = m.mode ?? 'column';
          if (mode === 'skip') return false;
          if (!m.target_column.trim()) return false;
          if (mode === 'column' && !m.source_column.trim()) return false;
          return true;
        });
        if (validMappings.length === 0) {
          toast.warning('请至少映射一个有效的目标列');
          return;
        }
        const fmt = (['csv', 'tsv', 'json', 'ndjson', 'xlsx'].includes(importPreview.format)
          ? importPreview.format
          : 'csv') as 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx';
        const sRow = importStartRow.trim() ? Number(importStartRow) : 0;
        const mRows = importMaxRows.trim() ? Number(importMaxRows) : 0;

        const parsedConflictKeys = conflictKeysText
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);

        const { data, error } = await apiClient.POST('/api/v1/pipeline/import', {
          body: {
            upload_id: importPreview.upload_id,
            format: fmt,
            sheet: importPreview.selected_sheet || undefined,
            conn_id: dstConnId,
            database: dstDb || undefined,
            schema: dstSchema || undefined,
            table: dstTable.trim(),
            mappings: validMappings,
            start_row: sRow > 1 ? Math.floor(sRow) : undefined,
            max_rows: mRows > 0 ? Math.floor(mRows) : undefined,
            filter_logic: importFilters.length > 0 ? importFilterLogic : undefined,
            filters: importFilters.length > 0 ? importFilters.filter((f) => f.source_column.trim() !== '') : undefined,
            conflict_mode: conflictMode,
            conflict_keys: parsedConflictKeys.length > 0 ? parsedConflictKeys : undefined,
            transforms: pipelineTransforms.length > 0 ? pipelineTransforms : undefined,
            post_sql: pipelinePostSQL.trim() || undefined,
            truncate_first: truncateFirst,
            skip_errors: skipErrors,
            disable_fk_checks: disableFKChecks,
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

      // ---- 3. .dbbak 备份 ----
      if (activeTab === 'backup') {
        if (!srcConnId) {
          toast.warning('请选择源连接');
          return;
        }
        if (!backupAllTables && backupSelectedTables.length === 0) {
          toast.warning('已切换为「仅勾选指定表」，请至少勾选 1 张表');
          return;
        }
        const { data, error } = await apiClient.POST('/api/v1/pipeline/backup', {
          body: {
            conn_id: srcConnId,
            database: srcDb || undefined,
            schema: srcSchema || undefined,
            tables: backupAllTables ? undefined : backupSelectedTables,
            include_views: includeViews,
            include_routines: includeRoutines,
            consistent_snapshot: consistentSnapshot,
            compression: backupCompression,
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

      // ---- 4. .dbbak 恢复 ----
      if (activeTab === 'restore') {
        if (!backupUploadId || !dstConnId) {
          toast.warning('请先选择 .dbbak 备份包并指定目标连接');
          return;
        }
        if (!restoreAllTables && restoreSelectedTables.length === 0) {
          toast.warning('请至少勾选 1 张要恢复的表');
          return;
        }
        const { data, error } = await apiClient.POST('/api/v1/pipeline/restore', {
          body: {
            upload_id: backupUploadId,
            target_conn_id: dstConnId,
            target_database: dstDb || undefined,
            target_schema: dstSchema || undefined,
            tables: restoreAllTables ? undefined : restoreSelectedTables,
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

      // ---- 5. 在线传输 / 表复制 ----
      if (activeTab === 'transfer') {
        if (!srcConnId || !dstConnId) {
          toast.warning('请选择源连接与目标连接');
          return;
        }
        if (!transferAllTables && transferSelectedTables.length === 0) {
          toast.warning('请至少勾选 1 张源表或切换为全量传输');
          return;
        }
        const tables = transferAllTables ? [] : transferSelectedTables;

        // 若单表且用户指定了不同的目标表名，走精确表复制接口；否则走多表外键拓扑在线直传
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

        const parsedConflictKeys = conflictKeysText
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);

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
            conflict_mode: conflictMode,
            conflict_keys: parsedConflictKeys.length > 0 ? parsedConflictKeys : undefined,
            transforms: pipelineTransforms.length > 0 ? pipelineTransforms : undefined,
            post_sql: pipelinePostSQL.trim() || undefined,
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
      description="独立物理连接后台异步执行，支持全链路联动下拉、部分导出过滤、Excel/项目 upload 目录导入与多表外键自动排序"
      widthClass="max-w-4xl"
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
          <QuickHelpButton
            topicId="pipeline-transfer"
            label="格式与恢复说明"
            title="对比 .dbbak / SQL / CSV / XLSX 适用场景"
            className="ml-auto self-center px-1.5"
          />
        </div>

        {/* ============================================================
            Tab 1: 流式大表导出（全联动下拉 + 部分列裁剪 + WHERE + LIMIT）
           ============================================================ */}
        {activeTab === 'export' && (
          <div className="space-y-3">
            <div className="grid grid-cols-2 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">源连接</span>
                <select
                  value={srcConnId}
                  onChange={(e) => {
                    setSrcConnId(e.target.value);
                    setSrcDb('');
                    setSrcSchema('');
                    setSrcTable('');
                    setExportColumns([]);
                  }}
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
                  onChange={(e) => setExportFormat(e.target.value as typeof exportFormat)}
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
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">源数据库</span>
                <ComboInput
                  value={srcDb}
                  onChange={(v) => {
                    setSrcDb(v);
                    setSrcSchema('');
                    setSrcTable('');
                  }}
                  options={srcDbOptions}
                  loading={srcBrowse.isFetching}
                  onRefresh={srcBrowse.refresh}
                  placeholder="下拉选择或输入库名"
                />
              </div>
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">
                  源模式 {!srcBrowse.supportsSchema && <span className="text-[10px] text-[var(--text-muted)]">(该方言无需)</span>}
                </span>
                <ComboInput
                  value={srcSchema}
                  onChange={(v) => {
                    setSrcSchema(v);
                    setSrcTable('');
                  }}
                  options={srcSchemaOptions}
                  disabled={!srcBrowse.supportsSchema && srcSchemaOptions.length === 0}
                  loading={srcBrowse.isFetching}
                  placeholder={srcBrowse.supportsSchema ? '选择模式' : '无模式概念'}
                />
              </div>
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">源表 / 视图</span>
                <ComboInput
                  value={srcTable}
                  onChange={setSrcTable}
                  options={srcTableOptions}
                  loading={srcBrowse.isFetching}
                  onRefresh={srcBrowse.refresh}
                  placeholder="下拉选择或输入表名"
                />
              </div>
            </div>

            {/* 导出方式切换 */}
            <div className="flex items-center justify-between">
              <div className="inline-flex rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-0.5 text-[11px]">
                <button
                  type="button"
                  onClick={() => setExportMode('table')}
                  className={`px-2.5 py-1 rounded cursor-pointer ${
                    exportMode === 'table'
                      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                      : 'text-[var(--text-secondary)]'
                  }`}
                >
                  可视化部分导出（列裁剪 + 条件过滤）
                </button>
                <button
                  type="button"
                  onClick={() => setExportMode('sql')}
                  className={`px-2.5 py-1 rounded cursor-pointer ${
                    exportMode === 'sql'
                      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                      : 'text-[var(--text-secondary)]'
                  }`}
                >
                  自定义 SQL 导出
                </button>
              </div>
              {exportMode === 'table' && exportPreviewSQL && (
                <button
                  type="button"
                  onClick={() => {
                    setExportSQL(exportPreviewSQL);
                    setExportMode('sql');
                  }}
                  className="inline-flex items-center gap-1 text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                >
                  <Code2 className="w-3 h-3" /> 转为自定义 SQL 编辑
                </button>
              )}
            </div>

            {exportMode === 'table' ? (
              <div className="space-y-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-3">
                {/* 勾选导出列 */}
                {srcBrowse.columns.length > 0 && (
                  <div className="space-y-1.5">
                    <div className="flex items-center justify-between">
                      <span className="text-[11px] text-[var(--text-secondary)]">
                        选择导出列（已选 <span className="text-[var(--accent-primary)] font-medium">{exportColumns.length}</span> / {srcBrowse.columns.length}，点击 `+条件` 可快捷插入到 WHERE）
                      </span>
                      <div className="flex items-center gap-1.5 text-[11px]">
                        <button
                          type="button"
                          onClick={() => setExportColumns(srcBrowse.columns.map((c) => c.name))}
                          className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                        >
                          全选
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            const cur = new Set(exportColumns);
                            setExportColumns(srcBrowse.columns.filter((c) => !cur.has(c.name)).map((c) => c.name));
                          }}
                          className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                        >
                          反选
                        </button>
                      </div>
                    </div>
                    <div className="flex flex-wrap gap-1.5 max-h-24 overflow-y-auto">
                      {srcBrowse.columns.map((col) => {
                        const checked = exportColumns.includes(col.name);
                        return (
                          <div
                            key={col.name}
                            className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border text-[11px] font-mono-code ${
                              checked
                                ? 'border-[var(--accent-primary)]/50 bg-[var(--accent-primary)]/12 text-[var(--text-primary)]'
                                : 'border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-muted)]'
                            }`}
                          >
                            <button
                              type="button"
                              onClick={() =>
                                setExportColumns((prev) =>
                                  prev.includes(col.name) ? prev.filter((x) => x !== col.name) : [...prev, col.name],
                                )
                              }
                              className="inline-flex items-center gap-1 cursor-pointer"
                            >
                              {checked ? <CheckSquare className="w-3 h-3 text-[var(--accent-primary)]" /> : <Square className="w-3 h-3" />}
                              <span>{col.name}</span>
                            </button>
                            <button
                              type="button"
                              title={`插入 ${col.name} 到 WHERE 条件`}
                              onClick={() =>
                                setExportWhere((prev) => (prev.trim() ? `${prev.trim()} AND ${col.name} = ` : `${col.name} = `))
                              }
                              className="text-[10px] text-[var(--text-muted)] hover:text-[var(--accent-primary)] pl-1 border-l border-[var(--border-subtle)] cursor-pointer"
                            >
                              +条件
                            </button>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                )}

                <div className="grid grid-cols-12 gap-2.5">
                  <label className="col-span-6 space-y-1">
                    <span className="text-[11px] text-[var(--text-secondary)]">WHERE 过滤条件（可选，无需写 WHERE）</span>
                    <input
                      value={exportWhere}
                      onChange={(e) => setExportWhere(e.target.value)}
                      placeholder="例如：status = 1 AND amount >= 100"
                      className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                    />
                  </label>
                  <label className="col-span-4 space-y-1">
                    <span className="text-[11px] text-[var(--text-secondary)]">ORDER BY 排序（可选）</span>
                    <input
                      value={exportOrderBy}
                      onChange={(e) => setExportOrderBy(e.target.value)}
                      placeholder="例如：id DESC"
                      className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                    />
                  </label>
                  <label className="col-span-2 space-y-1">
                    <span className="text-[11px] text-[var(--text-secondary)]">最多行数</span>
                    <input
                      type="number"
                      min={1}
                      value={exportLimit}
                      onChange={(e) => setExportLimit(e.target.value)}
                      placeholder="不限"
                      className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                    />
                  </label>
                </div>

                {exportPreviewSQL && (
                  <div className="p-2 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)] text-[11px] font-mono-code text-[var(--text-secondary)] break-all">
                    <span className="text-[var(--text-muted)] select-none">预览 SQL：</span>
                    {exportPreviewSQL}
                  </div>
                )}
              </div>
            ) : (
              <label className="block space-y-1">
                <span className="text-[var(--text-secondary)]">自定义导出查询 SQL（支持多表 JOIN、聚合与子查询）</span>
                <textarea
                  rows={4}
                  value={exportSQL}
                  onChange={(e) => setExportSQL(e.target.value)}
                  placeholder="例如：SELECT o.id, u.name, o.amount FROM orders o JOIN users u ON o.user_id = u.id WHERE o.amount >= 100"
                  className="w-full p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                />
              </label>
            )}
          </div>
        )}

        {/* ============================================================
            Tab 2: 文件导入（单表精细 + 多表/多 Sheet 自动外键排序批量导入）
           ============================================================ */}
        {activeTab === 'import' && (
          <div className="space-y-3">
            {/* 目标端联动选择 */}
            <div className="grid grid-cols-12 gap-2.5">
              <label className="col-span-3 space-y-1">
                <span className="text-[var(--text-secondary)]">目标连接</span>
                <select
                  value={dstConnId}
                  onChange={(e) => {
                    setDstConnId(e.target.value);
                    setDstDb('');
                    setDstSchema('');
                    setDstTable('');
                  }}
                  className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>
                      {c.name} ({c.driver})
                    </option>
                  ))}
                </select>
              </label>
              <div className="col-span-3 space-y-1">
                <span className="text-[var(--text-secondary)] block">目标库</span>
                <ComboInput
                  value={dstDb}
                  onChange={(v) => {
                    setDstDb(v);
                    setDstSchema('');
                    setDstTable('');
                  }}
                  options={dstDbOptions}
                  loading={dstBrowse.isFetching}
                  onRefresh={dstBrowse.refresh}
                  placeholder="选择目标库"
                />
              </div>
              <div className="col-span-3 space-y-1">
                <span className="text-[var(--text-secondary)] block">目标模式</span>
                <ComboInput
                  value={dstSchema}
                  onChange={(v) => {
                    setDstSchema(v);
                    setDstTable('');
                  }}
                  options={dstSchemaOptions}
                  disabled={!dstBrowse.supportsSchema && dstSchemaOptions.length === 0}
                  loading={dstBrowse.isFetching}
                  placeholder={dstBrowse.supportsSchema ? '选择模式' : '无模式'}
                />
              </div>
              <div className="col-span-3 space-y-1">
                <span className="text-[var(--text-secondary)] block">
                  {importMode === 'single' ? '目标表名 *' : '导入模式'}
                </span>
                {importMode === 'single' ? (
                  <ComboInput
                    value={dstTable}
                    onChange={setDstTable}
                    options={dstTableOptions}
                    loading={dstBrowse.isFetching}
                    onRefresh={dstBrowse.refresh}
                    placeholder="下拉或输入目标表"
                  />
                ) : (
                  <div className="px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-elevated)] text-[11px] text-[var(--accent-primary)]">
                    队列内逐项映射目标表
                  </div>
                )}
              </div>
            </div>

            {/* 单表精细导入 vs 多表/多 Sheet 自动外键拓扑批量导入 */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="inline-flex rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-0.5 text-[11px]">
                <button
                  type="button"
                  onClick={() => setImportMode('single')}
                  className={`px-2.5 py-1 rounded cursor-pointer ${
                    importMode === 'single'
                      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                      : 'text-[var(--text-secondary)]'
                  }`}
                >
                  单表精细导入（筛选 + 高级列映射）
                </button>
                <button
                  type="button"
                  onClick={() => setImportMode('batch')}
                  className={`inline-flex items-center gap-1 px-2.5 py-1 rounded cursor-pointer ${
                    importMode === 'batch'
                      ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                      : 'text-[var(--text-secondary)]'
                  }`}
                >
                  <Layers className="w-3 h-3" /> 多表 / 多 Sheet 批量导入（自动外键排序）
                </button>
              </div>
            </div>

            {importMode === 'single' ? (
              <div className="space-y-3">
                <LocalUploadPicker
                  kind="import"
                  accept=".xlsx,.csv,.tsv,.json,.ndjson,.jsonl,.txt"
                  uploading={uploading}
                  selectedLabel={
                    importPreview
                      ? `当前文件：${importPreview.filename}${importPreview.selected_sheet ? ` [${importPreview.selected_sheet}]` : ''}（点击重选或切换下方项目目录）`
                      : undefined
                  }
                  selectedUploadIds={importPreview ? [importPreview.upload_id] : []}
                  onUploadFile={(f) => void handleSingleImportUpload(f)}
                  onSelectLocalFile={(f) => void handleSingleImportSelectLocal(f)}
                />

                {importPreview && (
                  <ImportMappingPanel
                    preview={importPreview}
                    targetColumns={dstBrowse.columns}
                    mappings={mappings}
                    onMappingsChange={setMappings}
                    startRow={importStartRow}
                    onStartRowChange={setImportStartRow}
                    maxRows={importMaxRows}
                    onMaxRowsChange={setImportMaxRows}
                    filterLogic={importFilterLogic}
                    onFilterLogicChange={setImportFilterLogic}
                    filters={importFilters}
                    onFiltersChange={setImportFilters}
                    onSheetChange={(sh) =>
                      void runImportPreview(
                        importPreview.upload_id,
                        importPreview.filename,
                        'xlsx',
                        sh,
                      )
                    }
                  />
                )}
              </div>
            ) : (
              <div className="space-y-3">
                <LocalUploadPicker
                  kind="import"
                  accept=".xlsx,.csv,.tsv,.json,.ndjson,.jsonl,.txt"
                  uploading={uploading}
                  multiSelect
                  selectedLabel="点击上传本地文件加入队列（多 Sheet .xlsx 将自动按工作表展开）"
                  selectedUploadIds={batchQueue.map((r) => r.uploadId)}
                  onUploadFile={(f) => void handleBatchUploadFile(f)}
                  onSelectLocalFile={(f) => handleToggleMultiLocalBatchFile(f)}
                  onToggleMultiLocalFile={handleToggleMultiLocalBatchFile}
                />

                {/* 批量导入队列清单 */}
                {batchQueue.length > 0 && (
                  <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-hidden">
                    <div className="px-2.5 py-1.5 bg-[var(--bg-elevated)] border-b border-[var(--border-subtle)] flex items-center justify-between text-[11px]">
                      <span className="font-medium text-[var(--text-secondary)]">
                        待导入队列（已启用 {batchQueue.filter((r) => r.enabled).length} / {batchQueue.length} 项）
                      </span>
                      <button
                        type="button"
                        onClick={() => setBatchQueue([])}
                        className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                      >
                        清空队列
                      </button>
                    </div>
                    <div className="max-h-44 overflow-y-auto divide-y divide-[var(--border-subtle)]/50">
                      {batchQueue.map((row, idx) => (
                        <div key={row.id} className="grid grid-cols-12 gap-2 px-2.5 py-1.5 items-center text-xs">
                          <div className="col-span-1">
                            <input
                              type="checkbox"
                              checked={row.enabled}
                              onChange={(e) =>
                                setBatchQueue((prev) =>
                                  prev.map((it, i) => (i === idx ? { ...it, enabled: e.target.checked } : it)),
                                )
                              }
                            />
                          </div>
                          <div className="col-span-5 min-w-0 font-mono-code truncate" title={`${row.filename}${row.sheet ? ` [${row.sheet}]` : ''}`}>
                            <span>{row.filename}</span>
                            {row.sheet && (
                              <span className="ml-1.5 px-1 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] text-[10px]">
                                Sheet: {row.sheet}
                              </span>
                            )}
                          </div>
                          <div className="col-span-1 flex justify-center text-[var(--text-muted)]">
                            <ArrowRight className="w-3.5 h-3.5" />
                          </div>
                          <div className="col-span-4">
                            <ComboInput
                              value={row.targetTable}
                              options={dstTableOptions}
                              placeholder="选择或输入目标表"
                              inputClassName="py-1"
                              onChange={(val) =>
                                setBatchQueue((prev) =>
                                  prev.map((it, i) => (i === idx ? { ...it, targetTable: val } : it)),
                                )
                              }
                            />
                          </div>
                          <div className="col-span-1 flex justify-end">
                            <button
                              type="button"
                              onClick={() => setBatchQueue((prev) => prev.filter((_, i) => i !== idx))}
                              className="p-1 text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                            >
                              <Trash2 className="w-3.5 h-3.5" />
                            </button>
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                )}

                {/* 外键依赖自动排序可视化规划卡 */}
                {(fkPlanLoading || fkPlan) && (
                  <div className="p-2.5 rounded-lg border border-[var(--accent-primary)]/35 bg-[var(--accent-primary)]/8 space-y-1.5 text-[11px]">
                    <div className="flex items-center gap-1.5 font-medium text-[var(--accent-primary)]">
                      {fkPlanLoading ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <GitBranch className="w-3.5 h-3.5" />}
                      <span>外键依赖拓扑执行计划（父表优先灌入，若清空则按子表→父表逆序清空）</span>
                    </div>
                    {fkPlan && fkPlan.ordered_tables.length > 0 && (
                      <div className="flex flex-wrap items-center gap-1 font-mono-code text-[var(--text-primary)]">
                        {fkPlan.ordered_tables.map((t, idx) => (
                          <span key={t} className="inline-flex items-center gap-1">
                            <span className="px-1.5 py-0.5 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)]">
                              {idx + 1}. {t}
                            </span>
                            {idx < fkPlan.ordered_tables.length - 1 && (
                              <ArrowRight className="w-3 h-3 text-[var(--text-muted)]" />
                            )}
                          </span>
                        ))}
                      </div>
                    )}
                    {fkPlan && fkPlan.edges.length > 0 && (
                      <div className="text-[10px] text-[var(--text-secondary)]">
                        检测到外键依赖：{fkPlan.edges.map((e) => `${e.table} → ${e.ref_table}`).join('；')}
                      </div>
                    )}
                    {fkPlan && fkPlan.warnings.length > 0 && (
                      <div className="space-y-0.5 text-[var(--accent-warning)]">
                        {fkPlan.warnings.map((w, i) => (
                          <div key={i} className="flex items-start gap-1">
                            <AlertTriangle className="w-3 h-3 shrink-0 mt-0.5" />
                            <span>{w}</span>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </div>
            )}

            {/* 冲突写入策略（原生 UPSERT / 冲突跳过）+ 列值变换与后置 SQL 折叠区 */}
            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2">
              <div className="grid grid-cols-12 gap-2.5 items-center">
                <label className="col-span-5 space-y-1">
                  <span className="text-[11px] text-[var(--text-secondary)]">主键/唯一键冲突策略</span>
                  <select
                    value={conflictMode}
                    onChange={(e) => setConflictMode(e.target.value as 'insert' | 'skip' | 'upsert')}
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                  >
                    <option value="insert">普通插入 (INSERT · 冲突报错)</option>
                    <option value="skip">冲突跳过 (ON CONFLICT DO NOTHING / IGNORE)</option>
                    <option value="upsert">存在即更新 (原生 UPSERT / MERGE INTO)</option>
                  </select>
                </label>
                <label className="col-span-4 space-y-1">
                  <span className="text-[11px] text-[var(--text-secondary)]">冲突键列（留空自动探测主键）</span>
                  <input
                    disabled={conflictMode === 'insert'}
                    value={conflictKeysText}
                    onChange={(e) => setConflictKeysText(e.target.value)}
                    placeholder="自动探测主键，或填 id, code"
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-45"
                  />
                </label>
                <div className="col-span-3 flex justify-end pt-4">
                  <button
                    type="button"
                    onClick={() => setShowWriteAdvanced((v) => !v)}
                    className="px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--accent-primary)] cursor-pointer"
                  >
                    {showWriteAdvanced ? '收起变换/后置SQL' : `列变换(${pipelineTransforms.length}) / 后置SQL`}
                  </button>
                </div>
              </div>

              {showWriteAdvanced && (
                <div className="pt-2 border-t border-[var(--border-subtle)] space-y-2.5">
                  <TransformRulesEditor
                    rules={pipelineTransforms}
                    onChange={setPipelineTransforms}
                    defaultTable={importMode === 'single' && dstTable.trim() ? dstTable.trim() : '*'}
                    compact
                  />
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[var(--text-secondary)]">导入完成后执行的后置 SQL（可选，支持多语句与 VACUUM）</span>
                    <textarea
                      rows={2}
                      value={pipelinePostSQL}
                      onChange={(e) => setPipelinePostSQL(e.target.value)}
                      placeholder="例如：VACUUM ANALYZE;"
                      className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                  </label>
                </div>
              )}
            </div>

            {/* 导入通用策略勾选 */}
            <div className="flex flex-wrap items-center gap-4 pt-1">
              {importMode === 'batch' && (
                <label className="inline-flex items-center gap-1.5 cursor-pointer">
                  <input type="checkbox" checked={autoOrderFK} onChange={(e) => setAutoOrderFK(e.target.checked)} />
                  自动按外键依赖拓扑排序（推荐）
                </label>
              )}
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={truncateFirst} onChange={(e) => setTruncateFirst(e.target.checked)} />
                导入前清空目标表{importMode === 'batch' ? '（自动按外键逆序清空）' : ''}
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={disableFKChecks} onChange={(e) => setDisableFKChecks(e.target.checked)} />
                导入期间临时关闭外键检查（循环外键时适用）
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={skipErrors} onChange={(e) => setSkipErrors(e.target.checked)} />
                遇问题行跳过并记录告警
              </label>
            </div>
          </div>
        )}

        {/* ============================================================
            Tab 3: .dbbak 强语义备份（联动下拉 + 可视化多选表）
           ============================================================ */}
        {activeTab === 'backup' && (
          <div className="space-y-3">
            <div className="grid grid-cols-3 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">源连接</span>
                <select
                  value={srcConnId}
                  onChange={(e) => {
                    setSrcConnId(e.target.value);
                    setSrcDb('');
                    setSrcSchema('');
                    setBackupSelectedTables([]);
                  }}
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>
                      {c.name} ({c.driver})
                    </option>
                  ))}
                </select>
              </label>
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">源数据库</span>
                <ComboInput
                  value={srcDb}
                  onChange={(v) => {
                    setSrcDb(v);
                    setSrcSchema('');
                    setBackupSelectedTables([]);
                  }}
                  options={srcDbOptions}
                  loading={srcBrowse.isFetching}
                  onRefresh={srcBrowse.refresh}
                  placeholder="下拉选择或输入库名"
                />
              </div>
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">源模式</span>
                <ComboInput
                  value={srcSchema}
                  onChange={(v) => {
                    setSrcSchema(v);
                    setBackupSelectedTables([]);
                  }}
                  options={srcSchemaOptions}
                  disabled={!srcBrowse.supportsSchema && srcSchemaOptions.length === 0}
                  loading={srcBrowse.isFetching}
                  placeholder={srcBrowse.supportsSchema ? '选择模式' : '无模式'}
                />
              </div>
            </div>

            <TableMultiPicker
              tables={srcBaseTables.map((t) => ({
                name: t.name,
                comment: t.comment,
                rowCount: t.estimated_rows,
              }))}
              selected={backupSelectedTables}
              onChange={setBackupSelectedTables}
              allMode={backupAllTables}
              onAllModeChange={setBackupAllTables}
              loading={srcBrowse.isFetching}
              onRefresh={srcBrowse.refresh}
              allLabel="整库 / 当前模式全量备份"
              partialLabel="仅备份勾选表"
            />

            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2">
              <div className="grid grid-cols-12 gap-2.5 items-center">
                <label className="col-span-5 space-y-1">
                  <span className="text-[11px] text-[var(--text-secondary)]">目标已存在记录冲突策略</span>
                  <select
                    value={conflictMode}
                    onChange={(e) => setConflictMode(e.target.value as 'insert' | 'skip' | 'upsert')}
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                  >
                    <option value="insert">普通插入 (INSERT)</option>
                    <option value="skip">冲突跳过 (DO NOTHING / IGNORE)</option>
                    <option value="upsert">存在即更新 (原生 UPSERT / MERGE INTO)</option>
                  </select>
                </label>
                <label className="col-span-4 space-y-1">
                  <span className="text-[11px] text-[var(--text-secondary)]">冲突键列（留空自动取主键）</span>
                  <input
                    disabled={conflictMode === 'insert'}
                    value={conflictKeysText}
                    onChange={(e) => setConflictKeysText(e.target.value)}
                    placeholder="自动探测主键"
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-45"
                  />
                </label>
                <div className="col-span-3 flex justify-end pt-4">
                  <button
                    type="button"
                    onClick={() => setShowWriteAdvanced((v) => !v)}
                    className="px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--accent-primary)] cursor-pointer"
                  >
                    {showWriteAdvanced ? '收起变换/后置SQL' : `列变换(${pipelineTransforms.length}) / 后置SQL`}
                  </button>
                </div>
              </div>
              {showWriteAdvanced && (
                <div className="pt-2 border-t border-[var(--border-subtle)] space-y-2.5">
                  <TransformRulesEditor rules={pipelineTransforms} onChange={setPipelineTransforms} compact />
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[var(--text-secondary)]">传输完成后执行的后置 SQL（可选）</span>
                    <textarea
                      rows={2}
                      value={pipelinePostSQL}
                      onChange={(e) => setPipelinePostSQL(e.target.value)}
                      placeholder="例如：VACUUM ANALYZE;"
                      className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                  </label>
                </div>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-4">
              <label className="inline-flex items-center gap-1.5">
                <span className="text-[var(--text-secondary)]">归档压缩</span>
                <select
                  aria-label="选择 .dbbak 压缩档位"
                  value={backupCompression}
                  onChange={(e) =>
                    setBackupCompression(e.target.value as 'zstd' | 'zstd_best' | 'gzip' | 'none')
                  }
                  className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                >
                  <option value="zstd">Zstd 标准（默认 · 极速高压缩）</option>
                  <option value="zstd_best">Zstd 最高压缩（体积最小）</option>
                  <option value="gzip">Gzip（兼容旧版）</option>
                  <option value="none">不压缩（极速直写）</option>
                </select>
              </label>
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

        {/* ============================================================
            Tab 4: .dbbak 预检与异构恢复（支持项目 upload 查找 + 按表勾选恢复 + 目标联动）
           ============================================================ */}
        {activeTab === 'restore' && (
          <div className="space-y-3">
            <LocalUploadPicker
              kind="backup"
              accept=".dbbak,.zip"
              uploading={uploading}
              selectedLabel={
                backupInspect
                  ? `已加载备份：${backupFilename || 'archive.dbbak'}（来源 ${backupInspect.source_dialect} · ${backupInspect.tables.length} 表 / ${backupInspect.total_rows} 行）`
                  : undefined
              }
              selectedUploadIds={backupUploadId ? [backupUploadId] : []}
              onUploadFile={(f) => void handleBackupUpload(f)}
              onSelectLocalFile={(f) => void runBackupInspect(f.upload_id, f.filename)}
            />

            {backupInspect && (
              <div className="space-y-2">
                <div className="text-[11px] text-[var(--text-secondary)]">
                  快照模式：{backupInspect.snapshot_mode || '标准'} · 压缩：
                  <strong className="font-mono-code text-[var(--text-primary)]">
                    {backupInspect.compression || 'gzip'}
                  </strong>
                  {typeof backupInspect.file_size_bytes === 'number' && backupInspect.file_size_bytes > 0 && (
                    <>
                      {' '}
                      ({(backupInspect.file_size_bytes / 1024 / 1024).toFixed(2)} MB
                      {typeof backupInspect.raw_bytes === 'number' &&
                        backupInspect.raw_bytes > 0 &&
                        typeof backupInspect.compressed_bytes === 'number' &&
                        backupInspect.compressed_bytes < backupInspect.raw_bytes && (
                          <> · 节省 {((1 - backupInspect.compressed_bytes / backupInspect.raw_bytes) * 100).toFixed(1)}%</>
                        )}
                      )
                    </>
                  )}{' '}
                  · 源库：{backupInspect.database || '-'} · 视图/例程：{backupInspect.object_count}（恢复时将自动按外键依赖拓扑排序：逆序清理旧表 → 正序建表灌数 → 补建外键）
                </div>
                <TableMultiPicker
                  tables={backupInspect.tables.map((t) => ({
                    name: t.name,
                    rowCount: t.row_count,
                    comment: `${t.column_count} 列`,
                  }))}
                  selected={restoreSelectedTables}
                  onChange={setRestoreSelectedTables}
                  allMode={restoreAllTables}
                  onAllModeChange={setRestoreAllTables}
                  allLabel="恢复归档内全部表"
                  partialLabel="仅恢复勾选表"
                  maxHeightClass="max-h-36"
                />
              </div>
            )}

            <div className="grid grid-cols-3 gap-3">
              <label className="space-y-1">
                <span className="text-[var(--text-secondary)]">目标连接（支持异构跨方言恢复）</span>
                <select
                  value={dstConnId}
                  onChange={(e) => {
                    setDstConnId(e.target.value);
                    setDstDb('');
                    setDstSchema('');
                  }}
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>
                      {c.name} ({c.driver})
                    </option>
                  ))}
                </select>
              </label>
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">目标库</span>
                <ComboInput
                  value={dstDb}
                  onChange={(v) => {
                    setDstDb(v);
                    setDstSchema('');
                  }}
                  options={dstDbOptions}
                  loading={dstBrowse.isFetching}
                  onRefresh={dstBrowse.refresh}
                  placeholder="下拉选择目标库"
                />
              </div>
              <div className="space-y-1">
                <span className="text-[var(--text-secondary)] block">目标模式</span>
                <ComboInput
                  value={dstSchema}
                  onChange={setDstSchema}
                  options={dstSchemaOptions}
                  disabled={!dstBrowse.supportsSchema && dstSchemaOptions.length === 0}
                  loading={dstBrowse.isFetching}
                  placeholder={dstBrowse.supportsSchema ? '选择目标模式' : '无模式'}
                />
              </div>
            </div>

            <div className="flex items-center gap-4">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={dropIfExists} onChange={(e) => setDropIfExists(e.target.checked)} />
                恢复前按外键逆序删除目标同名表 (DROP IF EXISTS)
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={skipErrors} onChange={(e) => setSkipErrors(e.target.checked)} />
                遇错跳过继续
              </label>
            </div>
          </div>
        )}

        {/* ============================================================
            Tab 5: 跨库在线直传 / 表复制（双端联动下拉 + 源端可视化多选表）
           ============================================================ */}
        {activeTab === 'transfer' && (
          <div className="space-y-3">
            <div className="grid grid-cols-2 gap-3">
              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="font-semibold text-[var(--accent-primary)]">源端（Source）</div>
                <select
                  value={srcConnId}
                  onChange={(e) => {
                    setSrcConnId(e.target.value);
                    setSrcDb('');
                    setSrcSchema('');
                    setTransferSelectedTables([]);
                  }}
                  className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>
                      {c.name} ({c.driver})
                    </option>
                  ))}
                </select>
                <div className="grid grid-cols-2 gap-2">
                  <ComboInput
                    value={srcDb}
                    onChange={(v) => {
                      setSrcDb(v);
                      setSrcSchema('');
                      setTransferSelectedTables([]);
                    }}
                    options={srcDbOptions}
                    loading={srcBrowse.isFetching}
                    placeholder="源库名"
                    inputClassName="py-1"
                  />
                  <ComboInput
                    value={srcSchema}
                    onChange={(v) => {
                      setSrcSchema(v);
                      setTransferSelectedTables([]);
                    }}
                    options={srcSchemaOptions}
                    disabled={!srcBrowse.supportsSchema && srcSchemaOptions.length === 0}
                    loading={srcBrowse.isFetching}
                    placeholder={srcBrowse.supportsSchema ? '源模式' : '无模式'}
                    inputClassName="py-1"
                  />
                </div>
              </div>

              <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-2">
                <div className="font-semibold text-[var(--accent-success)]">目标端（Target）</div>
                <select
                  value={dstConnId}
                  onChange={(e) => {
                    setDstConnId(e.target.value);
                    setDstDb('');
                    setDstSchema('');
                    setDstTable('');
                  }}
                  className="w-full px-2 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  {conns.map((c) => (
                    <option key={c.conn_id} value={c.conn_id}>
                      {c.name} ({c.driver})
                    </option>
                  ))}
                </select>
                <div className="grid grid-cols-2 gap-2">
                  <ComboInput
                    value={dstDb}
                    onChange={(v) => {
                      setDstDb(v);
                      setDstSchema('');
                      setDstTable('');
                    }}
                    options={dstDbOptions}
                    loading={dstBrowse.isFetching}
                    placeholder="目标库名"
                    inputClassName="py-1"
                  />
                  <ComboInput
                    value={dstSchema}
                    onChange={(v) => {
                      setDstSchema(v);
                      setDstTable('');
                    }}
                    options={dstSchemaOptions}
                    disabled={!dstBrowse.supportsSchema && dstSchemaOptions.length === 0}
                    loading={dstBrowse.isFetching}
                    placeholder={dstBrowse.supportsSchema ? '目标模式' : '无模式'}
                    inputClassName="py-1"
                  />
                </div>
                {!transferAllTables && transferSelectedTables.length === 1 && (
                  <ComboInput
                    value={dstTable}
                    onChange={setDstTable}
                    options={dstTableOptions}
                    loading={dstBrowse.isFetching}
                    placeholder="目标表名（可下拉或输入新表名重命名复制）"
                    inputClassName="py-1"
                  />
                )}
              </div>
            </div>

            <TableMultiPicker
              tables={srcBaseTables.map((t) => ({
                name: t.name,
                comment: t.comment,
                rowCount: t.estimated_rows,
              }))}
              selected={transferSelectedTables}
              onChange={(next) => {
                setTransferSelectedTables(next);
                if (next.length === 1 && !dstTable) {
                  setDstTable(`${next[0]}_copy`);
                }
              }}
              allMode={transferAllTables}
              onAllModeChange={setTransferAllTables}
              loading={srcBrowse.isFetching}
              onRefresh={srcBrowse.refresh}
              allLabel="传输源库/模式下全部表（自动外键拓扑排序）"
              partialLabel="仅传输勾选表（选单表可重命名复制）"
              maxHeightClass="max-h-36"
            />

            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2">
              <div className="grid grid-cols-12 gap-2.5 items-center">
                <label className="col-span-5 space-y-1">
                  <span className="text-[11px] text-[var(--text-secondary)]">目标已存在记录冲突策略</span>
                  <select
                    value={conflictMode}
                    onChange={(e) => setConflictMode(e.target.value as 'insert' | 'skip' | 'upsert')}
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                  >
                    <option value="insert">普通插入 (INSERT)</option>
                    <option value="skip">冲突跳过 (DO NOTHING / IGNORE)</option>
                    <option value="upsert">存在即更新 (原生 UPSERT / MERGE INTO)</option>
                  </select>
                </label>
                <label className="col-span-4 space-y-1">
                  <span className="text-[11px] text-[var(--text-secondary)]">冲突键列（留空自动取主键）</span>
                  <input
                    disabled={conflictMode === 'insert'}
                    value={conflictKeysText}
                    onChange={(e) => setConflictKeysText(e.target.value)}
                    placeholder="自动探测主键"
                    className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-45"
                  />
                </label>
                <div className="col-span-3 flex justify-end pt-4">
                  <button
                    type="button"
                    onClick={() => setShowWriteAdvanced((v) => !v)}
                    className="px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--accent-primary)] cursor-pointer"
                  >
                    {showWriteAdvanced ? '收起变换/后置SQL' : `列变换(${pipelineTransforms.length}) / 后置SQL`}
                  </button>
                </div>
              </div>
              {showWriteAdvanced && (
                <div className="pt-2 border-t border-[var(--border-subtle)] space-y-2.5">
                  <TransformRulesEditor rules={pipelineTransforms} onChange={setPipelineTransforms} compact />
                  <label className="block space-y-1">
                    <span className="text-[11px] text-[var(--text-secondary)]">传输完成后执行的后置 SQL（可选）</span>
                    <textarea
                      rows={2}
                      value={pipelinePostSQL}
                      onChange={(e) => setPipelinePostSQL(e.target.value)}
                      placeholder="例如：VACUUM ANALYZE;"
                      className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                  </label>
                </div>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-4">
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={includeData} onChange={(e) => setIncludeData(e.target.checked)} />
                复制表数据（不勾选仅复制结构）
              </label>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={dropIfExists} onChange={(e) => setDropIfExists(e.target.checked)} />
                覆盖目标同名表（按外键逆序清理）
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
