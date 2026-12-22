import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  AlertTriangle,
  Archive,
  ArrowLeftRight,
  Check,
  Clock,
  Code2,
  Database,
  Eye,
  FileCode2,
  FolderDown,
  FolderUp,
  GitCompareArrows,
  Layers,
  ListChecks,
  Loader2,
  PackageCheck,
  Play,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldAlert,
  SlidersHorizontal,
  Sparkles,
  Square,
  Table2,
  Terminal,
  Trash2,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import { useCatalogBrowse } from '@/shared/api/useCatalogBrowse';
import {
  extractApiError,
  type ColumnTransformRule,
  type CompareOptions,
  type DataCompareReport,
  type DataTablePatch,
  type EndpointRef,
  type InspectCompareTablesResult,
  type JobRecord,
  type SchemaCompareReport,
  type SchemaDiffItem,
  type SyncProfileRecord,
  type TableRowOverride,
  type TableSyncRule,
  type TemporalColumnRule,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { TableMultiPicker, type PickerTableItem } from '@/shared/ui/TableMultiPicker';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { safeCopyText } from '@/shared/lib/clipboard';
import { QuickHelpButton } from '@/features/help/QuickHelpDrawer';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { openNewQueryTab, openTextOutputTab } from '@/features/connections/sessionActions';
import { useJobStore } from '@/features/jobs/jobStore';
import { downloadTextFile } from '@/features/result-grid/cellFormat';
import { SyncConfigDrawer } from './SyncConfigDrawer';
import {
  createInitialEndpointState,
  SourceEndpointPanel,
  type EndpointUIState,
} from './SourceEndpointPanel';
import {
  DataDiffReviewGrid,
  type DataRowFilter,
  type RowEditState,
} from './DataDiffReviewGrid';
import {
  exportCompareSnapshotFile,
  parseCompareSnapshotFile,
  type SnapshotEndpointInfo,
} from './compareSnapshot';
import { PatchActionModal, type PatchActionSource } from './PatchActionModal';

interface Props {
  tab: WorkbenchTab;
}

type CompareMode = 'schema' | 'data';
type SchemaFilter = 'all' | 'diff' | 'create' | 'alter' | 'drop';

interface PendingProfileImport {
  filename: string;
  payload: Record<string, any>;
  missingSrcConn: boolean;
  missingDstConn: boolean;
  isRulesOnlyTemplate: boolean;
}

function formatLocalTimestamp(ms?: number): string {
  if (!ms || ms <= 0) return '';
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

/**
 * 统一双向比对与可视化裁决工作室：
 * 1) 结构两步制比对（只读快照比对 → 勾选审核同步 DDL 预览与风险分级 → 一键应用）
 * 2) 三源统一数据比对（异构数据库 / CSV·XLSX·JSON 文件 / .dbbak 备份包 → 条件筛选比对 →
 *    逐行勾选与单元格级三向裁决改值 → 精确行落库(+自动逆向回滚 SQL) 或 后台全量流式同步）
 */
export function CompareWorkspace({ tab }: Props) {
  const queryClient = useQueryClient();
  const bumpCatalogRefresh = useWorkbenchStore((s) => s.bumpCatalogRefresh);
  const setJobDrawerOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const profileFileInputRef = useRef<HTMLInputElement | null>(null);
  const snapshotFileInputRef = useRef<HTMLInputElement | null>(null);
  const patchFileInputRef = useRef<HTMLInputElement | null>(null);
  const reviewStateGetterRef = useRef<
    (() => { rowChecked: Record<string, boolean>; rowEdits: Record<string, RowEditState> }) | null
  >(null);
  const configOpenSnapshotRef = useRef<{
    optionsJson: string;
    tableRulesByKey: Record<string, string>;
    transformsByTable: Record<string, string>;
  } | null>(null);

  const [mode, setMode] = useState<CompareMode>(tab.compareMode ?? 'schema');
  const [srcEp, setSrcEp] = useState<EndpointUIState>(() =>
    createInitialEndpointState(tab.connId || '', tab.database || '', tab.schema || ''),
  );
  const [dstEp, setDstEp] = useState<EndpointUIState>(() => createInitialEndpointState('', '', ''));

  // 顶部表范围多选状态
  const [allTablesMode, setAllTablesMode] = useState(!tab.tableName);
  const [pickedTables, setPickedTables] = useState<string[]>(tab.tableName ? [tab.tableName] : []);
  const [tablePickerOpen, setTablePickerOpen] = useState(false);

  // 生产增量迁移与并行割接方案状态
  const [activeProfileId, setActiveProfileId] = useState('');
  const [profileName, setProfileName] = useState('');
  const [saveModalOpen, setSaveModalOpen] = useState(false);
  const [saveAsNew, setSaveAsNew] = useState(false);
  const [saveNameDraft, setSaveNameDraft] = useState('');

  const [configOpen, setConfigOpen] = useState(false);
  const [configFocusTable, setConfigFocusTable] = useState<string | undefined>(undefined);
  const [configInitialTab, setConfigInitialTab] = useState<'tables' | 'semantics' | 'transforms' | 'cutover'>('tables');
  const [pendingRerunHint, setPendingRerunHint] = useState<string | null>(null);
  const [affectedTablesForRerun, setAffectedTablesForRerun] = useState<string[]>([]);
  const [inspectRefreshNonce, setInspectRefreshNonce] = useState(0);

  // 跨环境方案安全导入弹窗
  const [importDialog, setImportDialog] = useState<PendingProfileImport | null>(null);
  const [importRulesOnly, setImportRulesOnly] = useState(true);
  const [importMergeRules, setImportMergeRules] = useState(false);

  // 方案高水位线 (Watermark) 查看与调整弹窗
  const [watermarkModalOpen, setWatermarkModalOpen] = useState(false);
  const [watermarkDraft, setWatermarkDraft] = useState('');

  const [compareOpts, setCompareOpts] = useState<CompareOptions>({
    temporal_semantic_equal: true,
    temporal_precision: 'microsecond',
    temporal_tz_mode: 'utc_instant',
    naive_timezone: '+08:00',
    treat_empty_as_null: false,
    normalize_line_endings: false,
    trim_trailing_spaces: false,
    apply_transforms_before_compare: true,
  });
  const [tableRules, setTableRules] = useState<TableSyncRule[]>([]);
  const [transforms, setTransforms] = useState<ColumnTransformRule[]>([]);
  const [backupBeforeSync, setBackupBeforeSync] = useState(false);
  const [disableFKChecks, setDisableFKChecks] = useState(false);
  const [postSQL, setPostSQL] = useState('');

  // 结构比对选项与结果
  const [includeViews, setIncludeViews] = useState(true);
  const [includeRoutines, setIncludeRoutines] = useState(false);
  const [useSQLGlot, setUseSQLGlot] = useState(true);
  const [schemaBusy, setSchemaBusy] = useState(false);
  const [applyBusy, setApplyBusy] = useState(false);
  const [schemaReport, setSchemaReport] = useState<SchemaCompareReport | null>(null);
  const [schemaFilter, setSchemaFilter] = useState<SchemaFilter>('diff');
  const [selectedSchemaIds, setSelectedSchemaIds] = useState<Record<string, boolean>>({});
  const [activeSchemaId, setActiveSchemaId] = useState<string | null>(null);

  // 数据比对选项与结果
  const [maxDiffRows, setMaxDiffRows] = useState(500);
  const [dataBusy, setDataBusy] = useState(false);
  const [activeCompareJobId, setActiveCompareJobId] = useState<string | null>(null);
  const [rerunningTables, setRerunningTables] = useState<Record<string, boolean>>({});
  const [dataSyncBusy, setDataSyncBusy] = useState(false);
  const [dataReport, setDataReport] = useState<DataCompareReport | null>(null);
  const [reportSessionKey, setReportSessionKey] = useState(0);
  const [partialRefresh, setPartialRefresh] = useState<{ nonce: number; tables: string[] }>({
    nonce: 0,
    tables: [],
  });
  const [restoredReview, setRestoredReview] = useState<{
    nonce: number;
    rowChecked?: Record<string, boolean>;
    rowEdits?: Record<string, RowEditState>;
  }>({ nonce: 0 });
  const [snapshotMeta, setSnapshotMeta] = useState<{
    capturedAt: string;
    sourceLabel: string;
    targetLabel: string;
    sourceDialect?: string;
    targetDialect?: string;
    endpoints?: {
      source?: SnapshotEndpointInfo;
      target?: SnapshotEndpointInfo;
    };
    filename?: string;
  } | null>(null);
  const [confirmMismatchAck, setConfirmMismatchAck] = useState(false);
  const [selectedDataTables, setSelectedDataTables] = useState<Record<string, boolean>>({});
  const [activeDataTable, setActiveDataTable] = useState<string | null>(null);
  const [rowFilter, setRowFilter] = useState<DataRowFilter>('all');
  const [syncInsert, setSyncInsert] = useState(true);
  const [syncUpdate, setSyncUpdate] = useState(true);
  const [syncDelete, setSyncDelete] = useState(false);

  // 统一同步/变更包执行（支持精确行同步、全量流式同步、.dbpatch 重放/回滚的实时进度、外键安全确认与多产物追溯）
  const [pendingSyncConfirm, setPendingSyncConfirm] = useState<{
    kind: 'row_patch' | 'stream_sync';
    patches?: DataTablePatch[];
    overrides?: TableRowOverride[];
    tableNames: string[];
    ins: number;
    upd: number;
    del: number;
    expectedRows: number;
    hasDangerDelete: boolean;
    truncatedTables: string[];
    missingParentFKs: Array<{ table: string; parents: string[] }>;
    selfFKTables: string[];
  } | null>(null);
  const [rowApplySkipErrors, setRowApplySkipErrors] = useState(false);
  const [activeSyncJob, setActiveSyncJob] = useState<{
    jobId: string;
    tables: string[];
    label: string;
    kind: 'row_patch' | 'stream_sync' | 'patch_replay' | 'patch_rollback';
  } | null>(null);
  const [lastSyncJob, setLastSyncJob] = useState<JobRecord | null>(null);
  const [patchModalSource, setPatchModalSource] = useState<PatchActionSource | null>(null);
  const [patchModalDirection, setPatchModalDirection] = useState<'rollback' | 'forward'>('rollback');

  const activeCompareJob = useJobStore((s) =>
    activeCompareJobId ? s.jobs.find((j) => j.id === activeCompareJobId) ?? null : null,
  );
  const liveSyncJob = useJobStore((s) =>
    activeSyncJob ? s.jobs.find((j) => j.id === activeSyncJob.jobId) ?? null : null,
  );

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
  });

  const capsQuery = useQuery({
    queryKey: ['compare-capabilities'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/compare/capabilities');
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    staleTime: 60_000,
  });

  const profilesQuery = useQuery({
    queryKey: ['sync-profiles'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/compare/profiles');
      if (error || !data) throw new Error(extractApiError(error));
      return data.profiles;
    },
  });

  const conns = connsQuery.data ?? [];
  const syncProfiles = profilesQuery.data ?? [];
  const activeProfile = useMemo(
    () => syncProfiles.find((p) => p.id === activeProfileId) ?? null,
    [syncProfiles, activeProfileId],
  );

  // 共享双端表列元数据快照（供高级策略抽屉的下拉多选/防呆校验/WHERE 辅助/变换联想/表特征标签共同消费）
  const canInspectEndpoints =
    (srcEp.kind === 'database' ? Boolean(srcEp.connId) : Boolean(srcEp.uploadId)) ||
    (dstEp.kind === 'database' ? Boolean(dstEp.connId) : Boolean(dstEp.uploadId));
  const inspectTablesQuery = useQuery<InspectCompareTablesResult>({
    queryKey: [
      'compare-inspect-tables',
      srcEp.kind,
      srcEp.connId,
      srcEp.database,
      srcEp.schema,
      srcEp.uploadId,
      srcEp.targetTable,
      dstEp.kind,
      dstEp.connId,
      dstEp.database,
      dstEp.schema,
      dstEp.uploadId,
      inspectRefreshNonce,
    ],
    enabled: mode === 'data' && configOpen && canInspectEndpoints,
    staleTime: 60_000,
    retry: 0,
    queryFn: async () => {
      const { data, error } = await apiClient.POST('/api/v1/compare/inspect-tables', {
        body: {
          source: buildEndpointRef(srcEp),
          target: buildEndpointRef(dstEp),
          refresh: inspectRefreshNonce > 0,
        },
      });
      if (error || !data) throw new Error(extractApiError(error, '拉取双端表列元数据失败'));
      return data;
    },
  });

  const srcBrowse = useCatalogBrowse({
    connId: srcEp.connId,
    database: srcEp.database,
    schema: srcEp.schema,
    enabled: srcEp.kind === 'database' && Boolean(srcEp.connId),
  });
  const dstBrowse = useCatalogBrowse({
    connId: dstEp.connId,
    database: dstEp.database,
    schema: dstEp.schema,
    enabled: dstEp.kind === 'database' && Boolean(dstEp.connId),
  });

  // 自动补齐默认库/模式
  useEffect(() => {
    if (srcEp.kind !== 'database') return;
    if (!srcEp.database && srcBrowse.defaultDatabase) {
      setSrcEp((prev) => (prev.database ? prev : { ...prev, database: srcBrowse.defaultDatabase }));
    }
    if (srcBrowse.supportsSchema && !srcEp.schema && srcBrowse.defaultSchema) {
      setSrcEp((prev) => (prev.schema ? prev : { ...prev, schema: srcBrowse.defaultSchema }));
    }
  }, [srcEp.kind, srcEp.database, srcEp.schema, srcBrowse.defaultDatabase, srcBrowse.defaultSchema, srcBrowse.supportsSchema]);

  useEffect(() => {
    if (dstEp.kind !== 'database') return;
    if (!dstEp.database && dstBrowse.defaultDatabase) {
      setDstEp((prev) => (prev.database ? prev : { ...prev, database: dstBrowse.defaultDatabase }));
    }
    if (dstBrowse.supportsSchema && !dstEp.schema && dstBrowse.defaultSchema) {
      setDstEp((prev) => (prev.schema ? prev : { ...prev, schema: dstBrowse.defaultSchema }));
    }
  }, [dstEp.kind, dstEp.database, dstEp.schema, dstBrowse.defaultDatabase, dstBrowse.defaultSchema, dstBrowse.supportsSchema]);

  // 初始化默认源/目标连接：优先恢复上次在比对工作室使用的连接/库/模式（避免刷新页面后退回默认第 1/2 个不通或错误连接）
  const COMPARE_LAST_ENDPOINTS_KEY = 'dbstudio.compare.lastEndpoints.v1';
  useEffect(() => {
    if (conns.length === 0) return;
    let saved: {
      src?: { connId: string; database: string; schema: string };
      dst?: { connId: string; database: string; schema: string };
    } | null = null;
    try {
      const raw = window.localStorage.getItem(COMPARE_LAST_ENDPOINTS_KEY);
      if (raw) saved = JSON.parse(raw);
    } catch {
      saved = null;
    }

    const savedSrcValid = saved?.src?.connId ? conns.find((c) => c.conn_id === saved!.src!.connId) : undefined;
    const savedDstValid = saved?.dst?.connId ? conns.find((c) => c.conn_id === saved!.dst!.connId) : undefined;

    setSrcEp((prev) => {
      if (prev.connId) return prev;
      if (savedSrcValid) {
        return {
          ...prev,
          connId: savedSrcValid.conn_id!,
          database: saved!.src!.database || savedSrcValid.database || '',
          schema: saved!.src!.schema || '',
        };
      }
      const first = conns[0]!;
      return { ...prev, connId: first.conn_id!, database: prev.database || first.database || '' };
    });
    setDstEp((prev) => {
      if (prev.connId) return prev;
      if (savedDstValid) {
        return {
          ...prev,
          connId: savedDstValid.conn_id!,
          database: saved!.dst!.database || savedDstValid.database || '',
          schema: saved!.dst!.schema || '',
        };
      }
      const srcId = srcEp.connId || savedSrcValid?.conn_id || conns[0]!.conn_id!;
      const preferred = conns.find((c) => c.conn_id !== srcId) ?? conns[0]!;
      return { ...prev, connId: preferred.conn_id!, database: prev.database || preferred.database || '' };
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conns]);

  // 持久化最近一次选用的数据库源/目标连接，刷新浏览器后原样恢复
  useEffect(() => {
    if (srcEp.kind !== 'database' && dstEp.kind !== 'database') return;
    if (!srcEp.connId && !dstEp.connId) return;
    try {
      const payload = {
        src: srcEp.kind === 'database' && srcEp.connId ? { connId: srcEp.connId, database: srcEp.database, schema: srcEp.schema } : undefined,
        dst: dstEp.kind === 'database' && dstEp.connId ? { connId: dstEp.connId, database: dstEp.database, schema: dstEp.schema } : undefined,
      };
      window.localStorage.setItem(COMPARE_LAST_ENDPOINTS_KEY, JSON.stringify(payload));
    } catch {
      // 忽略浏览器隐私模式存储限制
    }
  }, [srcEp.kind, srcEp.connId, srcEp.database, srcEp.schema, dstEp.kind, dstEp.connId, dstEp.database, dstEp.schema]);

  // 切换到结构比对时若两端处于文件/备份模式，自动切回数据库端点
  useEffect(() => {
    if (mode === 'schema') {
      if (srcEp.kind !== 'database') setSrcEp((p) => ({ ...p, kind: 'database' }));
      if (dstEp.kind !== 'database') setDstEp((p) => ({ ...p, kind: 'database' }));
    }
  }, [mode, srcEp.kind, dstEp.kind]);

  // 切换源/目标端点关键标识时自动清空旧比对报告；但在「快照审阅模式」下允许用户先对齐顶部源/目标连接而不丢弃已导入的快照！
  const updateSrcEp = (next: EndpointUIState) => {
    const endpointChanged =
      next.kind !== srcEp.kind ||
      next.connId !== srcEp.connId ||
      next.database !== srcEp.database ||
      next.schema !== srcEp.schema ||
      next.uploadId !== srcEp.uploadId;
    setSrcEp(next);
    if (endpointChanged && !snapshotMeta) {
      setDataReport(null);
      setSchemaReport(null);
      setLastSyncJob(null);
    }
  };

  const updateDstEp = (next: EndpointUIState) => {
    const endpointChanged =
      next.kind !== dstEp.kind ||
      next.connId !== dstEp.connId ||
      next.database !== dstEp.database ||
      next.schema !== dstEp.schema ||
      next.uploadId !== dstEp.uploadId;
    setDstEp(next);
    if (endpointChanged && !snapshotMeta) {
      setDataReport(null);
      setSchemaReport(null);
      setLastSyncJob(null);
    }
  };

  // 检测当前顶部源/目标端点是否与已导入快照的采集库不一致（防误写护栏，兼容新旧两代快照）
  const snapshotEndpointCheck = useMemo(() => {
    if (!snapshotMeta) return { mismatch: false, reasons: [] as string[] };
    const reasons: string[] = [];
    const curSrcConn = srcEp.kind === 'database' ? conns.find((c) => c.conn_id === srcEp.connId) : undefined;
    const curDstConn = dstEp.kind === 'database' ? conns.find((c) => c.conn_id === dstEp.connId) : undefined;
    const epSrc = snapshotMeta.endpoints?.source;
    const epDst = snapshotMeta.endpoints?.target;

    const normDialect = (d?: string) => (d || '').trim().toLowerCase();
    const normStr = (s?: string) => (s || '').trim().toLowerCase();

    if (epSrc && epSrc.kind === 'database') {
      if (srcEp.kind !== 'database') {
        reasons.push(`源端类型不符（快照为数据库 ${epSrc.conn_name || epSrc.database || ''}）`);
      } else {
        if (epSrc.conn_id && srcEp.connId !== epSrc.conn_id) {
          reasons.push(`源连接不同（快照：${epSrc.conn_name || epSrc.conn_id}，当前：${curSrcConn?.name || srcEp.connId || '未选'}）`);
        }
        if (epSrc.database && normStr(srcEp.database) !== normStr(epSrc.database)) {
          reasons.push(`源数据库不同（快照：${epSrc.database}，当前：${srcEp.database || '未选'}）`);
        }
      }
    } else if (snapshotMeta.sourceDialect && srcEp.kind === 'database') {
      const wantD = normDialect(snapshotMeta.sourceDialect);
      const curD = normDialect(curSrcConn?.driver);
      if (wantD && curD && wantD !== curD) {
        reasons.push(`源方言不同（快照：${snapshotMeta.sourceDialect} / ${snapshotMeta.sourceLabel}，当前：${curSrcConn?.driver}）`);
      } else if (
        snapshotMeta.sourceLabel &&
        normStr(snapshotMeta.sourceLabel) !== wantD &&
        normStr(srcEp.database) &&
        normStr(srcEp.database) !== normStr(snapshotMeta.sourceLabel)
      ) {
        reasons.push(`源数据库不同（快照：${snapshotMeta.sourceLabel}，当前：${srcEp.database}）`);
      }
    }

    if (epDst && epDst.kind === 'database') {
      if (dstEp.kind !== 'database') {
        reasons.push(`目标端类型不符（快照为数据库 ${epDst.conn_name || epDst.database || ''}）`);
      } else {
        if (epDst.conn_id && dstEp.connId !== epDst.conn_id) {
          reasons.push(`目标连接不同（快照：${epDst.conn_name || epDst.conn_id}，当前：${curDstConn?.name || dstEp.connId || '未选'}）`);
        }
        if (epDst.database && normStr(dstEp.database) !== normStr(epDst.database)) {
          reasons.push(`目标数据库不同（快照：${epDst.database}，当前：${dstEp.database || '未选'}）`);
        }
      }
    } else if (snapshotMeta.targetDialect && dstEp.kind === 'database') {
      const wantD = normDialect(snapshotMeta.targetDialect);
      const curD = normDialect(curDstConn?.driver);
      if (wantD && curD && wantD !== curD) {
        reasons.push(`目标方言不同（快照：${snapshotMeta.targetDialect} / ${snapshotMeta.targetLabel}，当前：${curDstConn?.driver}）`);
      } else if (
        snapshotMeta.targetLabel &&
        normStr(snapshotMeta.targetLabel) !== wantD &&
        normStr(dstEp.database) &&
        normStr(dstEp.database) !== normStr(snapshotMeta.targetLabel)
      ) {
        reasons.push(`目标数据库不同（快照：${snapshotMeta.targetLabel}，当前：${dstEp.database}）`);
      }
    }

    return { mismatch: reasons.length > 0, reasons };
  }, [snapshotMeta, srcEp, dstEp, conns]);

  // 将 UI 端点状态转为 OpenAPI EndpointRef
  const buildEndpointRef = (ep: EndpointUIState): EndpointRef => {
    if (ep.kind === 'database') {
      return {
        kind: 'database',
        conn_id: ep.connId,
        database: ep.database || undefined,
        schema: ep.schema || undefined,
      };
    }
    const startRow = Number(ep.startRow);
    const maxRows = Number(ep.maxRows);
    const activeFilters = ep.filters.filter((f) => f.source_column.trim() !== '');
    if (ep.kind === 'file') {
      return {
        kind: 'file',
        upload_id: ep.uploadId,
        format: ep.format,
        sheet: ep.sheet || undefined,
        target_table: ep.targetTable.trim() || undefined,
        mappings: ep.mappings.length > 0 ? ep.mappings : undefined,
        start_row: !Number.isNaN(startRow) && startRow > 0 ? Math.floor(startRow) : undefined,
        max_rows: !Number.isNaN(maxRows) && maxRows > 0 ? Math.floor(maxRows) : undefined,
        filter_logic: activeFilters.length > 0 ? ep.filterLogic : undefined,
        filters: activeFilters.length > 0 ? activeFilters : undefined,
      };
    }
    return {
      kind: 'dbbak',
      upload_id: ep.uploadId,
      start_row: !Number.isNaN(startRow) && startRow > 0 ? Math.floor(startRow) : undefined,
      max_rows: !Number.isNaN(maxRows) && maxRows > 0 ? Math.floor(maxRows) : undefined,
      filter_logic: activeFilters.length > 0 ? ep.filterLogic : undefined,
      filters: activeFilters.length > 0 ? activeFilters : undefined,
    };
  };

  // 若文件源配置了自定义匹配键，合并到本次请求的 table_rules 中
  const effectiveTableRules = useMemo<TableSyncRule[]>(() => {
    if (srcEp.kind !== 'file' || !srcEp.matchKeysText.trim() || !srcEp.targetTable.trim()) {
      return tableRules;
    }
    const keys = srcEp.matchKeysText
      .split(',')
      .map((k) => k.trim())
      .filter(Boolean);
    if (keys.length === 0) return tableRules;
    const tbl = srcEp.targetTable.trim();
    const exists = tableRules.find((r) => r.table.toLowerCase() === tbl.toLowerCase());
    if (exists) {
      return tableRules.map((r) =>
        r.table.toLowerCase() === tbl.toLowerCase() ? { ...r, match_keys: keys } : r,
      );
    }
    return [...tableRules, { table: tbl, match_keys: keys }];
  }, [srcEp.kind, srcEp.matchKeysText, srcEp.targetTable, tableRules]);

  const effectiveTablesFilter = useMemo(() => {
    if (srcEp.kind === 'file') {
      return srcEp.targetTable.trim() ? [srcEp.targetTable.trim()] : [];
    }
    return allTablesMode ? [] : pickedTables;
  }, [srcEp.kind, srcEp.targetTable, allTablesMode, pickedTables]);

  // 顶部可选表列表（自动适配数据库表清单与 .dbbak 包内表清单）
  const availablePickerTables = useMemo<PickerTableItem[]>(() => {
    if (srcEp.kind === 'dbbak' && srcEp.bakInspect) {
      return srcEp.bakInspect.tables.map((t) => ({
        name: t.name,
        rowCount: t.row_count,
        comment: `${t.column_count} 列`,
      }));
    }
    return srcBrowse.tables
      .filter((t) => t.kind === 'table')
      .map((t) => ({
        name: t.name,
        comment: t.comment || undefined,
        rowCount: t.estimated_rows,
      }));
  }, [srcEp.kind, srcEp.bakInspect, srcBrowse.tables]);

  // ---- 方案序列化与持久化（替代浏览器原生 window.prompt） ----
  const serializeCurrentProfile = () => ({
    source: buildEndpointRef(srcEp),
    target: buildEndpointRef(dstEp),
    tables: effectiveTablesFilter,
    tables_filter: effectiveTablesFilter.join(','),
    options: compareOpts,
    table_rules: effectiveTableRules,
    transforms,
    include_insert: syncInsert,
    include_update: syncUpdate,
    include_delete: syncDelete,
    backup_before_sync: backupBeforeSync,
    disable_fk_checks: disableFKChecks,
    post_sql: postSQL,
  });

  const applyProfilePayload = (
    payload: Record<string, any>,
    opts?: { preserveEndpoints?: boolean; mergeTableRules?: boolean },
  ) => {
    const preserveEndpoints = Boolean(opts?.preserveEndpoints);
    if (!preserveEndpoints && payload.source && typeof payload.source === 'object') {
      setSrcEp((prev) => ({
        ...prev,
        kind: (payload.source.kind || 'database') as EndpointUIState['kind'],
        connId: payload.source.conn_id ?? prev.connId,
        database: payload.source.database ?? '',
        schema: payload.source.schema ?? '',
        uploadId: payload.source.upload_id ?? '',
        format: payload.source.format ?? prev.format,
        sheet: payload.source.sheet ?? '',
        targetTable: payload.source.target_table ?? '',
        mappings: Array.isArray(payload.source.mappings) ? payload.source.mappings : [],
        filters: Array.isArray(payload.source.filters) ? payload.source.filters : [],
        filterLogic: payload.source.filter_logic === 'or' ? 'or' : 'and',
      }));
    }
    if (!preserveEndpoints && payload.target && typeof payload.target === 'object') {
      setDstEp((prev) => ({
        ...prev,
        kind: (payload.target.kind || 'database') as EndpointUIState['kind'],
        connId: payload.target.conn_id ?? prev.connId,
        database: payload.target.database ?? '',
        schema: payload.target.schema ?? '',
        uploadId: payload.target.upload_id ?? '',
      }));
    }
    if (!opts?.mergeTableRules) {
      const nextTables: string[] = Array.isArray(payload.tables)
        ? payload.tables.filter((x: unknown) => typeof x === 'string' && x.trim())
        : typeof payload.tables_filter === 'string' && payload.tables_filter.trim()
          ? payload.tables_filter
              .split(',')
              .map((s: string) => s.trim())
              .filter(Boolean)
          : [];
      if (Array.isArray(payload.tables) || typeof payload.tables_filter === 'string') {
        setAllTablesMode(nextTables.length === 0);
        setPickedTables(nextTables);
      }
    }

    if (payload.options && typeof payload.options === 'object') {
      setCompareOpts({
        temporal_semantic_equal: true,
        temporal_precision: 'microsecond',
        temporal_tz_mode: 'utc_instant',
        naive_timezone: '+08:00',
        ...payload.options,
      });
    }
    if (Array.isArray(payload.table_rules)) {
      if (opts?.mergeTableRules) {
        setTableRules((prev) => {
          const merged = new Map<string, TableSyncRule>();
          for (const r of prev) merged.set(r.table.toLowerCase(), r);
          for (const r of payload.table_rules as TableSyncRule[]) {
            if (r && typeof r.table === 'string' && r.table.trim()) {
              merged.set(r.table.toLowerCase(), r);
            }
          }
          return Array.from(merged.values());
        });
      } else {
        setTableRules(payload.table_rules);
      }
    }
    if (Array.isArray(payload.transforms)) setTransforms(payload.transforms);
    if (typeof payload.include_insert === 'boolean') setSyncInsert(payload.include_insert);
    if (typeof payload.include_update === 'boolean') setSyncUpdate(payload.include_update);
    if (typeof payload.include_delete === 'boolean') setSyncDelete(payload.include_delete);
    if (typeof payload.backup_before_sync === 'boolean') setBackupBeforeSync(payload.backup_before_sync);
    if (typeof payload.disable_fk_checks === 'boolean') setDisableFKChecks(payload.disable_fk_checks);
    if (typeof payload.post_sql === 'string') setPostSQL(payload.post_sql);
    setDataReport(null);
    setPendingRerunHint(null);
  };

  const handleLoadProfile = (id: string) => {
    setActiveProfileId(id);
    const found = syncProfiles.find((p: SyncProfileRecord) => p.id === id);
    if (!found) return;
    setProfileName(found.name);
    try {
      const parsed = JSON.parse(found.config_json || '{}');
      applyProfilePayload(parsed);
      toast.success(`已加载迁移方案「${found.name}」`);
    } catch {
      toast.error('解析方案 JSON 失败');
    }
  };

  const openSaveProfileModal = (asNew: boolean) => {
    setSaveAsNew(asNew);
    setSaveNameDraft(
      asNew ? `${profileName || '增量迁移方案'} (副本)` : profileName || `${srcEp.database || srcEp.filename || 'source'}→${dstEp.database || 'target'}`,
    );
    setSaveModalOpen(true);
  };

  const handleConfirmSaveProfile = async () => {
    const name = saveNameDraft.trim();
    if (!name) {
      toast.warning('请输入迁移方案名称');
      return;
    }
    const { data, error } = await apiClient.POST('/api/v1/compare/profiles', {
      body: {
        id: saveAsNew ? '' : activeProfileId,
        name,
        description: `${srcEp.database || srcEp.filename || srcEp.kind} → ${dstEp.database || dstEp.filename || dstEp.kind} (${effectiveTableRules.length} 表策略 / ${transforms.length} 列变换)`,
        config_json: JSON.stringify(serializeCurrentProfile()),
        created_at_ms: 0,
        updated_at_ms: 0,
      },
    });
    if (error || !data) {
      toast.error('保存迁移方案失败', extractApiError(error));
      return;
    }
    setActiveProfileId(data.id);
    setProfileName(data.name);
    setSaveModalOpen(false);
    void queryClient.invalidateQueries({ queryKey: ['sync-profiles'] });
    toast.success(`已保存迁移方案「${data.name}」`);
  };

  const handleDeleteProfile = async () => {
    if (!activeProfileId) return;
    const found = syncProfiles.find((p) => p.id === activeProfileId);
    const ok = await confirmAction({
      title: '删除增量迁移方案',
      message: `确认删除方案「${found?.name || activeProfileId}」？`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/compare/profiles/{id}', {
      params: { path: { id: activeProfileId } },
    });
    if (error) {
      toast.error('删除方案失败', extractApiError(error));
      return;
    }
    setActiveProfileId('');
    setProfileName('');
    void queryClient.invalidateQueries({ queryKey: ['sync-profiles'] });
    toast.success('已删除迁移方案');
  };

  const handleCopyCLICommand = async () => {
    const targetArg = activeProfileId ? `--profile ${activeProfileId}` : `--profile-file ./sync_profile.json`;
    const dryCmd = `dbstudio sync ${targetArg} --dry-run --export-diff ./diff_review.xlsx`;
    const applyCmd = `0 2 * * * /usr/local/bin/dbstudio sync ${targetArg} --apply --since -24h --report ./sync_audit.md`;
    await safeCopyText(`# 1) 只读试算复核:\n${dryCmd}\n\n# 2) Crontab 定时增量执行:\n${applyCmd}`);
    toast.success('已复制 CLI 试算与 Crontab 定时增量命令');
  };

  const handleExportProfileJSON = () => {
    const fname = `${(profileName.trim() || 'sync_profile').replace(/[^\w\u4e00-\u9fa5-]+/g, '_')}.json`;
    downloadTextFile(
      fname,
      JSON.stringify({ name: profileName.trim() || '增量迁移方案', ...serializeCurrentProfile() }, null, 2),
      'application/json;charset=utf-8',
    );
    toast.success(`已导出方案 JSON：${fname}`);
  };

  const handleImportProfileJSON = async (file: File | null) => {
    if (!file) return;
    try {
      const txt = await file.text();
      const parsed = JSON.parse(txt);
      const isRulesOnlyTemplate =
        Array.isArray(parsed) ||
        parsed.kind === 'dbstudio_sync_rules_template' ||
        (!parsed.source && !parsed.target);
      const normalizedPayload: Record<string, any> = Array.isArray(parsed)
        ? { table_rules: parsed }
        : parsed;

      const connIdSet = new Set(conns.map((c) => c.conn_id));
      const srcCid = normalizedPayload.source?.conn_id;
      const dstCid = normalizedPayload.target?.conn_id;
      const missingSrcConn =
        Boolean(srcCid) &&
        (normalizedPayload.source?.kind || 'database') === 'database' &&
        !connIdSet.has(srcCid);
      const missingDstConn =
        Boolean(dstCid) &&
        (normalizedPayload.target?.kind || 'database') === 'database' &&
        !connIdSet.has(dstCid);

      // 跨环境防呆：若原 conn_id 在当前实例不存在或文件本身为纯规则模板，默认勾选「仅导入规则模板，保留当前连接」
      setImportRulesOnly(isRulesOnlyTemplate || missingSrcConn || missingDstConn);
      setImportMergeRules(false);
      setImportDialog({
        filename: file.name,
        payload: normalizedPayload,
        missingSrcConn,
        missingDstConn,
        isRulesOnlyTemplate,
      });
    } catch (e) {
      toast.error('导入 JSON 方案失败', extractApiError(e));
    }
  };

  const handleConfirmImportProfile = () => {
    if (!importDialog) return;
    const { payload, filename } = importDialog;
    if (typeof payload.name === 'string' && !importRulesOnly) {
      setProfileName(payload.name);
      setActiveProfileId('');
    } else if (typeof payload.name === 'string' && !profileName) {
      setProfileName(payload.name);
    }
    applyProfilePayload(payload, {
      preserveEndpoints: importRulesOnly,
      mergeTableRules: importMergeRules,
    });
    setImportDialog(null);
    toast.success(
      importRulesOnly
        ? `已从 ${filename} 仅导入规则模板（保留当前源/目标连接）`
        : `已从 ${filename} 完整导入迁移方案（可点击「保存」持久化）`,
    );
  };

  const handleSaveWatermark = async (clear = false) => {
    if (!activeProfileId) return;
    let ms = 0;
    if (!clear) {
      const parsed = Date.parse(watermarkDraft.trim().replace(' ', 'T'));
      if (Number.isNaN(parsed)) {
        toast.warning('请输入有效时间格式，如 2026-12-13 00:00:00');
        return;
      }
      ms = parsed;
    }
    const { error } = await apiClient.PUT('/api/v1/compare/profiles/{id}/watermark', {
      params: { path: { id: activeProfileId } },
      body: { last_sync_at_ms: ms },
    });
    if (error) {
      toast.error('更新高水位线失败', extractApiError(error));
      return;
    }
    void queryClient.invalidateQueries({ queryKey: ['sync-profiles'] });
    setWatermarkModalOpen(false);
    toast.success(clear ? '已重置该方案的高水位线' : `已更新高水位线为 ${formatLocalTimestamp(ms)}`);
  };

  // ---- 高级策略抽屉开关：关闭时自动对比修改了哪些表的规则，支持秒级局部重跑 ----
  const handleConfigOpenChange = (nextOpen: boolean) => {
    if (nextOpen) {
      const tableRulesByKey: Record<string, string> = {};
      for (const r of tableRules) {
        tableRulesByKey[r.table.toLowerCase()] = JSON.stringify(r);
      }
      const transformsByTable: Record<string, string> = {};
      for (const tx of transforms) {
        const k = (tx.table || '*').toLowerCase();
        transformsByTable[k] = (transformsByTable[k] || '') + '|' + JSON.stringify(tx);
      }
      configOpenSnapshotRef.current = {
        optionsJson: JSON.stringify(compareOpts),
        tableRulesByKey,
        transformsByTable,
      };
      setConfigOpen(true);
      return;
    }

    setConfigOpen(false);
    const snap = configOpenSnapshotRef.current;
    configOpenSnapshotRef.current = null;
    if (!snap || !dataReport) return;

    const changedTables = new Set<string>();
    let globalChanged = snap.optionsJson !== JSON.stringify(compareOpts);

    // 若仅改动了 temporal_overrides 中针对具体表的规则，视为局部表改动而非全局改动
    if (globalChanged) {
      const prevOpts = JSON.parse(snap.optionsJson) as CompareOptions;
      const { temporal_overrides: prevOv, ...prevRest } = prevOpts;
      const { temporal_overrides: curOv, ...curRest } = compareOpts;
      if (JSON.stringify(prevRest) === JSON.stringify(curRest)) {
        globalChanged = false;
        const prevOvMap = new Map<string, string>();
        for (const r of prevOv ?? []) {
          prevOvMap.set(`${(r.table || '*').toLowerCase()}::${r.column.toLowerCase()}`, JSON.stringify(r));
        }
        const curOvMap = new Map<string, string>();
        for (const r of curOv ?? []) {
          curOvMap.set(`${(r.table || '*').toLowerCase()}::${r.column.toLowerCase()}`, JSON.stringify(r));
        }
        const allOvKeys = new Set([...prevOvMap.keys(), ...curOvMap.keys()]);
        for (const k of allOvKeys) {
          if (prevOvMap.get(k) !== curOvMap.get(k)) {
            const tbl = k.split('::')[0] || '*';
            if (tbl === '*' || tbl === '') globalChanged = true;
            else changedTables.add(tbl);
          }
        }
      }
    }

    const curRuleMap: Record<string, string> = {};
    for (const r of tableRules) {
      curRuleMap[r.table.toLowerCase()] = JSON.stringify(r);
    }
    for (const k of new Set([...Object.keys(snap.tableRulesByKey), ...Object.keys(curRuleMap)])) {
      if (snap.tableRulesByKey[k] !== curRuleMap[k]) {
        changedTables.add(k);
      }
    }

    const curTxMap: Record<string, string> = {};
    for (const tx of transforms) {
      const k = (tx.table || '*').toLowerCase();
      curTxMap[k] = (curTxMap[k] || '') + '|' + JSON.stringify(tx);
    }
    for (const k of new Set([...Object.keys(snap.transformsByTable), ...Object.keys(curTxMap)])) {
      if (snap.transformsByTable[k] !== curTxMap[k]) {
        if (k === '*' || k === '') globalChanged = true;
        else changedTables.add(k);
      }
    }

    if (globalChanged) {
      setAffectedTablesForRerun([]);
      setPendingRerunHint('高级策略全局规则已更新');
    } else if (changedTables.size > 0) {
      // 还原报告中原有大小写表名
      const reportNameMap = new Map(dataReport.tables.map((t) => [t.table.toLowerCase(), t.table]));
      const names = Array.from(changedTables).map((low) => reportNameMap.get(low) ?? low);
      setAffectedTablesForRerun(names);
      setPendingRerunHint(`已修改 ${names.length} 张表策略 (${names.slice(0, 3).join(', ')}${names.length > 3 ? '...' : ''})`);
    }
  };

  // ---- P0 差异列归因一键消噪与单元格规则试算保存动作（支持直接单表重跑，杜绝 React 闭包旧值） ----
  const handleQuickIgnoreColumn = (tableName: string, colName: string, rerunTable?: string) => {
    const low = tableName.toLowerCase();
    const existing = tableRules.find((r) => r.table.toLowerCase() === low);
    let nextRules = tableRules;
    if (existing) {
      const curCols = existing.ignore_columns ?? [];
      if (!curCols.some((c) => c.toLowerCase() === colName.toLowerCase())) {
        nextRules = tableRules.map((r) =>
          r.table.toLowerCase() === low ? { ...r, ignore_columns: [...curCols, colName] } : r,
        );
      }
    } else {
      nextRules = [...tableRules, { table: tableName, ignore_columns: [colName] }];
    }
    setTableRules(nextRules);
    toast.success(`已将列 ${colName} 加入表 ${tableName} 的忽略列表`);
    if (rerunTable) {
      void handleRerunTables([rerunTable], { tableRules: nextRules });
    } else {
      setAffectedTablesForRerun([tableName]);
      setPendingRerunHint(`已将 ${tableName}.${colName} 加入忽略列`);
    }
  };

  const handlePatchCompareOptions = (patch: Partial<CompareOptions>, hint: string, rerunTable?: string) => {
    const nextOpts: CompareOptions = { ...compareOpts, ...patch };
    setCompareOpts(nextOpts);
    toast.success(hint);
    if (rerunTable) {
      void handleRerunTables([rerunTable], { options: nextOpts });
    } else {
      setAffectedTablesForRerun([]);
      setPendingRerunHint(hint);
    }
  };

  const handleUpsertTemporalOverride = (rule: TemporalColumnRule, hint: string, rerunTable?: string) => {
    const cur = compareOpts.temporal_overrides ?? [];
    const tLow = (rule.table ?? '*').trim().toLowerCase();
    const cLow = rule.column.trim().toLowerCase();
    const idx = cur.findIndex(
      (it) => (it.table ?? '*').trim().toLowerCase() === tLow && it.column.trim().toLowerCase() === cLow,
    );
    const nextOverrides =
      idx >= 0 ? cur.map((it, i) => (i === idx ? { ...it, ...rule } : it)) : [...cur, rule];
    const nextOpts: CompareOptions = {
      ...compareOpts,
      temporal_semantic_equal: true,
      temporal_overrides: nextOverrides,
    };
    setCompareOpts(nextOpts);
    toast.success(hint);
    if (rerunTable) {
      void handleRerunTables([rerunTable], { options: nextOpts });
    } else {
      if (tLow && tLow !== '*') setAffectedTablesForRerun([rule.table || rerunTable || ''].filter(Boolean));
      else setAffectedTablesForRerun([]);
      setPendingRerunHint(hint);
    }
  };

  const handleAddTransformRule = (
    rule: ColumnTransformRule,
    enableBeforeCompare: boolean,
    hint: string,
    rerunTable?: string,
  ) => {
    const nextTransforms = [...transforms, rule];
    setTransforms(nextTransforms);
    let nextOpts = compareOpts;
    if (enableBeforeCompare && !compareOpts.apply_transforms_before_compare) {
      nextOpts = { ...compareOpts, apply_transforms_before_compare: true };
      setCompareOpts(nextOpts);
    }
    toast.success(hint);
    if (rerunTable) {
      void handleRerunTables([rerunTable], { options: nextOpts, transforms: nextTransforms });
    } else {
      const tbl = (rule.table ?? '*').trim();
      setAffectedTablesForRerun(tbl && tbl !== '*' ? [tbl] : []);
      setPendingRerunHint(hint);
    }
  };

  const handleJumpToTransform = (
    tableName: string,
    colName: string,
    suggestedOp: ColumnTransformRule['op'],
  ) => {
    setTransforms((prev) => {
      const exists = prev.some(
        (r) =>
          (r.table ?? '*').toLowerCase() === tableName.toLowerCase() &&
          r.column.toLowerCase() === colName.toLowerCase(),
      );
      if (exists) return prev;
      return [
        ...prev,
        {
          table: tableName,
          column: colName,
          op: suggestedOp,
          from: '',
          to: '',
        },
      ];
    });
    setConfigFocusTable(tableName);
    setConfigInitialTab('transforms');
    handleConfigOpenChange(true);
    toast.info(`已预填 ${tableName}.${colName} 的列变换草稿，请补充参数后重跑比对`);
  };

  const handleSwapEndpoints = () => {
    if (srcEp.kind === 'file') {
      toast.warning('数据文件仅支持作为源端与目标库比对，不可互换到目标端');
      return;
    }
    const prevSrc = srcEp;
    setSrcEp(dstEp);
    setDstEp(prevSrc);
    setDataReport(null);
    setSchemaReport(null);
    toast.info('已互换源端与目标端方向');
  };

  // ---- 第 1 步：结构比对 ----
  const handleRunSchemaCompare = async () => {
    if (!srcEp.connId || !dstEp.connId) {
      toast.warning('请先选择源连接与目标连接');
      return;
    }
    setSchemaBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/schema', {
        body: {
          source: buildEndpointRef(srcEp),
          target: buildEndpointRef(dstEp),
          tables: effectiveTablesFilter.length > 0 ? effectiveTablesFilter : undefined,
          include_views: includeViews,
          include_routines: includeRoutines,
          include_drops: false,
          use_sqlglot: useSQLGlot,
        },
      });
      if (error || !data) {
        toast.error('结构比对失败', extractApiError(error));
        return;
      }
      setSchemaReport(data);
      const initSel: Record<string, boolean> = {};
      for (const it of data.items) {
        if (it.default_selected) initSel[it.id] = true;
      }
      setSelectedSchemaIds(initSel);
      const firstDiff = data.items.find((i) => i.action !== 'identical') ?? data.items[0] ?? null;
      setActiveSchemaId(firstDiff?.id ?? null);
      toast.success(
        `结构比对完成（耗时 ${data.duration_ms}ms）：新建 ${data.summary.create} · 修改 ${data.summary.alter} · 删除 ${data.summary.drop} · 一致 ${data.summary.identical}`,
      );
    } finally {
      setSchemaBusy(false);
    }
  };

  const filteredSchemaItems = useMemo(() => {
    if (!schemaReport) return [];
    return schemaReport.items.filter((it) => {
      if (schemaFilter === 'all') return true;
      if (schemaFilter === 'diff') return it.action !== 'identical';
      return it.action === schemaFilter;
    });
  }, [schemaReport, schemaFilter]);

  const activeSchemaItem: SchemaDiffItem | null = useMemo(() => {
    if (!schemaReport || !activeSchemaId) return null;
    return schemaReport.items.find((i) => i.id === activeSchemaId) ?? null;
  }, [schemaReport, activeSchemaId]);

  const checkedSchemaItems = useMemo(() => {
    if (!schemaReport) return [];
    return schemaReport.items.filter((i) => selectedSchemaIds[i.id] && i.statements.length > 0);
  }, [schemaReport, selectedSchemaIds]);

  const allCheckedStatements = useMemo(() => checkedSchemaItems.flatMap((i) => i.statements), [checkedSchemaItems]);
  const hasDestructiveChecked = useMemo(() => checkedSchemaItems.some((i) => i.risk === 'destructive'), [checkedSchemaItems]);

  const openScriptInTargetEditor = (title: string, script: string) => {
    const dstConn = dstEp.kind === 'database' ? conns.find((c) => c.conn_id === dstEp.connId) : undefined;
    if (dstConn) {
      openNewQueryTab(dstConn, dstEp.database || dstConn.database || '', dstEp.schema, script);
    } else {
      openTextOutputTab(title, script, 'sql');
    }
  };

  const handleSendSchemaSQLToEditor = () => {
    if (allCheckedStatements.length === 0) {
      toast.warning('请先勾选至少一项含同步 DDL 的差异对象');
      return;
    }
    const script = allCheckedStatements.map((s) => `${s};`).join('\n\n');
    openScriptInTargetEditor('结构同步 DDL.sql', script);
    toast.success(`已发送 ${allCheckedStatements.length} 条同步 DDL 到查询编辑器`);
  };

  const handleApplySchemaSync = async () => {
    if (allCheckedStatements.length === 0) {
      toast.warning('请先勾选至少一项差异对象');
      return;
    }
    const ok = await confirmAction({
      title: hasDestructiveChecked ? '高危结构同步确认（含删除操作）' : '确认应用结构同步 DDL',
      message: `即将向目标库顺序执行 ${allCheckedStatements.length} 条 DDL 语句（涉及 ${checkedSchemaItems.length} 个对象）。${
        hasDestructiveChecked ? '\n⚠ 警告：勾选列表包含 DROP TABLE / 删除列等不可逆操作，请确认已备份！' : ''
      }`,
      confirmText: hasDestructiveChecked ? '我已备份，确认执行' : '确认应用同步',
      danger: hasDestructiveChecked,
    });
    if (!ok) return;

    setApplyBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/schema/apply', {
        body: {
          target: buildEndpointRef(dstEp),
          statements: allCheckedStatements,
          stop_on_error: true,
        },
      });
      if (error || !data) {
        toast.error('应用结构同步失败', extractApiError(error));
        return;
      }
      if (data.failed_count > 0) {
        toast.warning(`部分同步完成：成功 ${data.executed_count} 条，失败 ${data.failed_count} 条`, data.errors[0]);
      } else {
        toast.success(`结构同步成功：已执行 ${data.executed_count} 条 DDL（耗时 ${data.duration_ms}ms）`);
      }
      bumpCatalogRefresh();
      await handleRunSchemaCompare();
    } finally {
      setApplyBusy(false);
    }
  };

  // ---- 第 1 步：三源统一数据比对 ----
  const validateBeforeDataCompare = (): boolean => {
    if (srcEp.kind === 'database' && !srcEp.connId) {
      toast.warning('请先选择源数据库连接');
      return false;
    }
    if (srcEp.kind === 'file') {
      if (!srcEp.uploadId) {
        toast.warning('请先上传或从项目 upload 目录选择源数据文件');
        return false;
      }
      if (!srcEp.targetTable.trim()) {
        toast.warning('请指定文件要比对的目标表名');
        return false;
      }
    }
    if (srcEp.kind === 'dbbak' && !srcEp.uploadId) {
      toast.warning('请先上传或选择源 .dbbak 备份包');
      return false;
    }
    if (dstEp.kind === 'database' && !dstEp.connId) {
      toast.warning('请先选择目标数据库连接');
      return false;
    }
    if (dstEp.kind === 'dbbak' && !dstEp.uploadId) {
      toast.warning('请先上传或选择目标 .dbbak 备份包');
      return false;
    }
    return true;
  };

  const applyCompletedFullReport = (data: DataCompareReport) => {
    setDataReport(data);
    setReportSessionKey((k) => k + 1);
    setSnapshotMeta(null);
    setAffectedTablesForRerun([]);
    setPendingRerunHint(null);
    const initSel: Record<string, boolean> = {};
    for (const tb of data.tables) {
      if (!tb.skipped_reason && (tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0)) {
        initSel[tb.table] = true;
      }
    }
    setSelectedDataTables(initSel);
    const firstActive =
      data.tables.find((t) => !t.skipped_reason && t.diffs.length > 0) ?? data.tables[0] ?? null;
    setActiveDataTable(firstActive?.table ?? null);
    toast.success(
      `数据比对完成（耗时 ${data.duration_ms}ms）：+${data.total_insert} 新增 · ~${data.total_update} 变更 · ${data.total_delete} 目标独有`,
    );
  };

  // 监听后台异步数据比对任务进度与结束产物拉取（WS 实时推送 + 1.5s 兜底校验）
  useEffect(() => {
    if (!activeCompareJobId) return;
    let cancelled = false;
    const jobId = activeCompareJobId;

    const finalizeJob = async (status: string, errMsg?: string) => {
      if (cancelled) return;
      if (status === 'completed') {
        try {
          const resp = await fetch(`${resolveBasePath()}/api/v1/jobs/${encodeURIComponent(jobId)}/artifact`);
          if (!resp.ok) throw new Error(`拉取比对结果产物失败 (HTTP ${resp.status})`);
          const report = (await resp.json()) as DataCompareReport;
          if (!cancelled) {
            applyCompletedFullReport(report);
          }
        } catch (err) {
          if (!cancelled) {
            toast.error('加载数据比对结果失败', extractApiError(err));
          }
        } finally {
          if (!cancelled) {
            setActiveCompareJobId(null);
            setDataBusy(false);
          }
        }
      } else if (status === 'cancelled') {
        toast.info('已停止数据比对');
        setActiveCompareJobId(null);
        setDataBusy(false);
      } else if (status === 'failed') {
        toast.error('数据比对失败', errMsg || '后台任务执行失败');
        setActiveCompareJobId(null);
        setDataBusy(false);
      }
    };

    if (
      activeCompareJob &&
      (activeCompareJob.status === 'completed' ||
        activeCompareJob.status === 'cancelled' ||
        activeCompareJob.status === 'failed')
    ) {
      void finalizeJob(activeCompareJob.status, activeCompareJob.error_message);
      return () => {
        cancelled = true;
      };
    }

    const timer = window.setInterval(() => {
      void apiClient
        .GET('/api/v1/jobs/{job_id}', { params: { path: { job_id: jobId } } })
        .then(({ data }) => {
          if (cancelled || !data) return;
          useJobStore.getState().upsertJob(data);
          if (data.status === 'completed' || data.status === 'cancelled' || data.status === 'failed') {
            window.clearInterval(timer);
            void finalizeJob(data.status, data.error_message);
          }
        });
    }, 1500);

    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeCompareJobId, activeCompareJob?.status]);

  const handleRunDataCompare = async () => {
    if (!validateBeforeDataCompare()) return;
    setDataBusy(true);
    setPendingRerunHint(null);
    setAffectedTablesForRerun([]);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/start', {
        body: {
          source: buildEndpointRef(srcEp),
          target: buildEndpointRef(dstEp),
          tables: effectiveTablesFilter.length > 0 ? effectiveTablesFilter : undefined,
          max_diff_rows: maxDiffRows,
          options: compareOpts,
          table_rules: effectiveTableRules.length > 0 ? effectiveTableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
          profile_id: activeProfileId || undefined,
        },
      });
      if (error || !data) {
        toast.error('启动数据比对失败', extractApiError(error));
        setDataBusy(false);
        return;
      }
      useJobStore.getState().upsertJob(data);
      setActiveCompareJobId(data.id);
    } catch (e) {
      toast.error('启动数据比对失败', extractApiError(e));
      setDataBusy(false);
    }
  };

  const handleCancelDataCompare = async () => {
    if (!activeCompareJobId) return;
    const { error } = await apiClient.POST('/api/v1/jobs/{job_id}/cancel', {
      params: { path: { job_id: activeCompareJobId } },
    });
    if (error) {
      toast.error('发送停止指令失败', extractApiError(error));
      return;
    }
    toast.info('正在停止当前数据比对...');
  };

  // ---- 单表 / 受影响表 / 差异表秒级局部重跑（原地替换，绝不重扫其他大表、绝不清空其他表勾选进度） ----
  const handleRerunTables = async (
    tableNames: string[],
    overrideState?: {
      options?: CompareOptions;
      tableRules?: TableSyncRule[];
      transforms?: ColumnTransformRule[];
    },
  ) => {
    const cleanNames = Array.from(new Set(tableNames.map((n) => n.trim()).filter(Boolean)));
    if (cleanNames.length === 0) return;
    if (!dataReport) {
      await handleRunDataCompare();
      return;
    }
    if (!validateBeforeDataCompare()) return;

    setRerunningTables((prev) => {
      const next = { ...prev };
      for (const t of cleanNames) next[t.toLowerCase()] = true;
      return next;
    });
    try {
      const useOpts = overrideState?.options ?? compareOpts;
      const useRules = overrideState?.tableRules ?? effectiveTableRules;
      const useTransforms = overrideState?.transforms ?? transforms;

      const { data, error } = await apiClient.POST('/api/v1/compare/data', {
        body: {
          source: buildEndpointRef(srcEp),
          target: buildEndpointRef(dstEp),
          tables: cleanNames,
          max_diff_rows: maxDiffRows,
          options: useOpts,
          table_rules: useRules.length > 0 ? useRules : undefined,
          transforms: useTransforms.length > 0 ? useTransforms : undefined,
          profile_id: activeProfileId || undefined,
        },
      });
      if (error || !data) {
        toast.error('局部重跑失败', extractApiError(error));
        return;
      }

      const freshMap = new Map(data.tables.map((tb) => [tb.table.toLowerCase(), tb]));
      const mergedTables = dataReport.tables.map((oldTb) => freshMap.get(oldTb.table.toLowerCase()) ?? oldTb);
      for (const tb of data.tables) {
        if (!dataReport.tables.some((old) => old.table.toLowerCase() === tb.table.toLowerCase())) {
          mergedTables.push(tb);
        }
      }
      let totalIns = 0;
      let totalUpd = 0;
      let totalDel = 0;
      for (const tb of mergedTables) {
        totalIns += tb.insert_count;
        totalUpd += tb.update_count;
        totalDel += tb.delete_count;
      }
      setDataReport({
        ...dataReport,
        tables: mergedTables,
        total_insert: totalIns,
        total_update: totalUpd,
        total_delete: totalDel,
        duration_ms: data.duration_ms,
      });
      setSelectedDataTables((prev) => {
        const next = { ...prev };
        for (const tb of data.tables) {
          const hasDiff = !tb.skipped_reason && (tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0);
          next[tb.table] = hasDiff;
        }
        return next;
      });
      setPartialRefresh((p) => ({ nonce: p.nonce + 1, tables: cleanNames }));
      setPendingRerunHint(null);
      setAffectedTablesForRerun([]);
      toast.success(
        `已局部刷新 ${cleanNames.length} 张表（${data.duration_ms}ms）：+${data.total_insert} 新增 · ~${data.total_update} 变更 · ${data.total_delete} 目标独有`,
      );
    } finally {
      setRerunningTables((prev) => {
        const next = { ...prev };
        for (const t of cleanNames) delete next[t.toLowerCase()];
        return next;
      });
    }
  };

  const handleRerunDiffTables = () => {
    if (!dataReport) return;
    const diffNames = dataReport.tables
      .filter((t) => !t.skipped_reason && (t.insert_count > 0 || t.update_count > 0 || t.delete_count > 0))
      .map((t) => t.table);
    if (diffNames.length === 0) {
      toast.info('当前所有表已无差异，无需重跑');
      return;
    }
    void handleRerunTables(diffNames);
  };

  // ---- 比对结果快照导出 / 导入（.dbdiff.json.gz / .json，完整保存端点 + 报告 + 规则 + 逐行审核进度） ----
  const handleExportCompareSnapshot = async () => {
    if (!dataReport) return;
    try {
      const reviewState = reviewStateGetterRef.current?.();
      const srcConn = srcEp.kind === 'database' ? conns.find((c) => c.conn_id === srcEp.connId) : undefined;
      const dstConn = dstEp.kind === 'database' ? conns.find((c) => c.conn_id === dstEp.connId) : undefined;
      const srcLabel = srcEp.database || srcEp.filename || srcEp.kind || dataReport.source_dialect;
      const dstLabel = dstEp.database || dstEp.filename || dstEp.kind || dataReport.target_dialect;
      const stamp = new Date().toISOString().slice(0, 16).replace(/[-:T]/g, '');
      const res = await exportCompareSnapshotFile(
        {
          kind: 'dbstudio_data_compare_snapshot',
          version: 1,
          captured_at: new Date().toISOString(),
          source_label: srcLabel,
          target_label: dstLabel,
          endpoints: {
            source: {
              kind: srcEp.kind,
              conn_id: srcEp.kind === 'database' ? srcEp.connId : undefined,
              conn_name: srcConn?.name,
              driver: srcConn?.driver || dataReport.source_dialect,
              database: srcEp.database || undefined,
              schema: srcEp.schema || undefined,
              target_table: srcEp.targetTable || undefined,
            },
            target: {
              kind: dstEp.kind,
              conn_id: dstEp.kind === 'database' ? dstEp.connId : undefined,
              conn_name: dstConn?.name,
              driver: dstConn?.driver || dataReport.target_dialect,
              database: dstEp.database || undefined,
              schema: dstEp.schema || undefined,
            },
          },
          report: dataReport,
          rules: {
            options: compareOpts,
            table_rules: effectiveTableRules,
            transforms,
            backup_before_sync: backupBeforeSync,
            disable_fk_checks: disableFKChecks,
            post_sql: postSQL,
            include_insert: syncInsert,
            include_update: syncUpdate,
            include_delete: syncDelete,
          },
          review: {
            selectedDataTables,
            rowChecked: reviewState?.rowChecked ?? {},
            rowEdits: reviewState?.rowEdits ?? {},
            activeDataTable,
          },
        },
        `dbdiff_${srcLabel}_to_${dstLabel}_${stamp}`,
      );
      const sizeKB = (res.sizeBytes / 1024).toFixed(1);
      toast.success(`已导出比对快照：${res.filename}（${sizeKB} KB${res.compressed ? ' · gzip压缩' : ''}）`);
    } catch (e) {
      toast.error('导出比对快照失败', extractApiError(e));
    }
  };

  const handleImportCompareSnapshot = async (file: File | null) => {
    if (!file) return;
    try {
      const snap = await parseCompareSnapshotFile(file);
      setMode('data');

      // 优先自动恢复快照采集时的源/目标数据库连接、库与模式，避免误连默认连接！
      const restoredLabels: string[] = [];
      const tryRestoreDbEndpoint = (
        epInfo: SnapshotEndpointInfo | undefined,
        setter: React.Dispatch<React.SetStateAction<EndpointUIState>>,
        sideName: string,
      ) => {
        if (!epInfo || epInfo.kind !== 'database') return;
        const matched =
          (epInfo.conn_id ? conns.find((c) => c.conn_id === epInfo.conn_id) : undefined) ??
          (epInfo.conn_name
            ? conns.find((c) => c.name === epInfo.conn_name && (!epInfo.driver || c.driver === epInfo.driver))
            : undefined);
        if (matched?.conn_id) {
          setter(
            createInitialEndpointState(
              matched.conn_id,
              epInfo.database || matched.database || '',
              epInfo.schema || '',
            ),
          );
          restoredLabels.push(`${sideName}:${matched.name}/${epInfo.database || matched.database || ''}`);
        }
      };
      tryRestoreDbEndpoint(snap.endpoints?.source, setSrcEp, '源');
      tryRestoreDbEndpoint(snap.endpoints?.target, setDstEp, '目标');

      if (snap.rules) {
        if (snap.rules.options) {
          setCompareOpts({
            temporal_semantic_equal: true,
            temporal_precision: 'microsecond',
            temporal_tz_mode: 'utc_instant',
            naive_timezone: '+08:00',
            ...snap.rules.options,
          });
        }
        if (Array.isArray(snap.rules.table_rules)) setTableRules(snap.rules.table_rules);
        if (Array.isArray(snap.rules.transforms)) setTransforms(snap.rules.transforms);
        if (typeof snap.rules.backup_before_sync === 'boolean') setBackupBeforeSync(snap.rules.backup_before_sync);
        if (typeof snap.rules.disable_fk_checks === 'boolean') setDisableFKChecks(snap.rules.disable_fk_checks);
        if (typeof snap.rules.post_sql === 'string') setPostSQL(snap.rules.post_sql);
        if (typeof snap.rules.include_insert === 'boolean') setSyncInsert(snap.rules.include_insert);
        if (typeof snap.rules.include_update === 'boolean') setSyncUpdate(snap.rules.include_update);
        if (typeof snap.rules.include_delete === 'boolean') setSyncDelete(snap.rules.include_delete);
      }

      setDataReport(snap.report);
      setReportSessionKey((k) => k + 1);
      setPendingRerunHint(null);
      setAffectedTablesForRerun([]);
      setSnapshotMeta({
        capturedAt: snap.captured_at,
        sourceLabel: snap.source_label || snap.report.source_dialect,
        targetLabel: snap.target_label || snap.report.target_dialect,
        sourceDialect: snap.report.source_dialect,
        targetDialect: snap.report.target_dialect,
        endpoints: snap.endpoints,
        filename: file.name,
      });

      if (snap.review?.selectedDataTables) {
        setSelectedDataTables(snap.review.selectedDataTables);
      } else {
        const initSel: Record<string, boolean> = {};
        for (const tb of snap.report.tables) {
          if (!tb.skipped_reason && (tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0)) {
            initSel[tb.table] = true;
          }
        }
        setSelectedDataTables(initSel);
      }
      const firstActive =
        snap.review?.activeDataTable ??
        snap.report.tables.find((t) => !t.skipped_reason && t.diffs.length > 0)?.table ??
        snap.report.tables[0]?.table ??
        null;
      setActiveDataTable(firstActive);

      if (snap.review && (snap.review.rowChecked || snap.review.rowEdits)) {
        // 等待 reportSessionKey 重置周期结束后再恢复精确勾选与改值
        window.setTimeout(() => {
          setRestoredReview((prev) => ({
            nonce: prev.nonce + 1,
            rowChecked: snap.review?.rowChecked,
            rowEdits: snap.review?.rowEdits,
          }));
        }, 0);
      }

      toast.success(
        `已秒开比对快照「${file.name}」（共 ${snap.report.tables.length} 表 · +${snap.report.total_insert} / ~${snap.report.total_update} / 保留 ${snap.report.total_delete}）`,
        restoredLabels.length > 0
          ? `已自动还原连接：${restoredLabels.join(' → ')}`
          : '提示：旧版快照未内置连接 ID，同步前请在顶部核对源/目标连接与库名',
      );
    } catch (e) {
      toast.error('导入比对快照失败', extractApiError(e));
    }
  };

  const checkedDataTableNames = useMemo(
    () => Object.entries(selectedDataTables).filter(([, v]) => v).map(([k]) => k),
    [selectedDataTables],
  );

  // ---- 精确行预览（同步 DML + 自动逆向回滚 Undo SQL） ----
  const handlePreviewCheckedRows = async (patches: DataTablePatch[]) => {
    if (patches.length === 0) {
      toast.warning('请先在差异网格中勾选至少一条变更记录');
      return;
    }
    setDataSyncBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/preview-rows', {
        body: {
          target: buildEndpointRef(dstEp),
          tables: patches,
        },
      });
      if (error || !data) {
        toast.error('生成精确同步 SQL 失败', extractApiError(error));
        return;
      }
      const sections: string[] = [
        `-- ============================================================\n-- DBStudio 可视化精确行同步 DML（+${data.insert_count} 新增 / ~${data.update_count} 变更 / -${data.delete_count} 删除）\n-- ============================================================`,
        data.statements.map((s) => `${s};`).join('\n'),
      ];
      if (data.undo_statements.length > 0) {
        sections.push(
          `\n-- ============================================================\n-- 自动生成的逆向回滚脚本 (Undo SQL · 如需撤销上述操作可按序执行)\n-- ============================================================`,
          data.undo_statements.map((s) => `-- ${s};`).join('\n'),
        );
      }
      openScriptInTargetEditor('精确数据同步与回滚脚本.sql', sections.join('\n\n'));
      toast.success(`已生成 ${data.statements.length} 条精确同步 DML 及 ${data.undo_statements.length} 条逆向回滚脚本`);
    } finally {
      setDataSyncBusy(false);
    }
  };

  // ---- 监听异步同步/重放/回滚任务实时进度与结束反馈（WS 实时推流 + 1.2s 兜底校验 + 多产物与 .dbpatch 追溯） ----
  useEffect(() => {
    if (!activeSyncJob) return;
    let cancelled = false;
    const { jobId, tables, label } = activeSyncJob;

    const finalizeSyncJob = (rec: JobRecord) => {
      if (cancelled) return;
      setLastSyncJob(rec);
      setActiveSyncJob(null);
      setDataSyncBusy(false);

      const s = rec.audit_summary;
      const hasPatch = Boolean(
        rec.artifacts?.some((a) => a.kind === 'patch' || a.name.toLowerCase().endsWith('.dbpatch')) ||
          rec.artifact_name?.toLowerCase().endsWith('.dbpatch'),
      );
      if (rec.status === 'completed') {
        if (activeProfileId) {
          void queryClient.invalidateQueries({ queryKey: ['sync-profiles'] });
        }
        toast.success(
          `${label}完成（${s?.duration_ms ?? 0}ms）：+${s?.total_inserted ?? 0} 新增 · ~${s?.total_updated ?? 0} 变更 · -${s?.total_deleted ?? 0} 删除${
            (s?.total_failed ?? 0) > 0 ? ` · ${s!.total_failed} 失败` : ''
          }${hasPatch ? '（已生成可回滚 .dbpatch 变更包）' : ''}`,
        );
        if (tables.length > 0 && tables.length <= 30 && dataReport) {
          void handleRerunTables(tables);
        }
      } else if (rec.status === 'cancelled') {
        toast.warning(
          `${label}已手动停止${hasPatch ? '：已为停止前提交部分自动生成 .dbpatch 变更包，支持一键精确回滚' : ''}`,
        );
      } else if (rec.status === 'failed') {
        toast.error(
          `${label}遇到错误中止`,
          `${rec.error_message || '执行出错'}${hasPatch ? '（已为失败前提交部分生成 .dbpatch 变更包，支持一键精确回滚）' : ''}`,
        );
      }
    };

    if (
      liveSyncJob &&
      (liveSyncJob.status === 'completed' ||
        liveSyncJob.status === 'cancelled' ||
        liveSyncJob.status === 'failed')
    ) {
      finalizeSyncJob(liveSyncJob);
      return () => {
        cancelled = true;
      };
    }

    const timer = window.setInterval(() => {
      void apiClient
        .GET('/api/v1/jobs/{job_id}', { params: { path: { job_id: jobId } } })
        .then(({ data }) => {
          if (cancelled || !data) return;
          useJobStore.getState().upsertJob(data);
          if (data.status === 'completed' || data.status === 'cancelled' || data.status === 'failed') {
            window.clearInterval(timer);
            finalizeSyncJob(data);
          }
        });
    }, 1200);

    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeSyncJob, liveSyncJob?.status]);

  const analyzeFKWarningsForTables = (targetTableNames: string[]) => {
    const tblSet = new Set(targetTableNames.map((t) => t.toLowerCase()));
    const missingParentFKs: Array<{ table: string; parents: string[] }> = [];
    const selfFKTables: string[] = [];
    if (inspectTablesQuery.data) {
      for (const meta of inspectTablesQuery.data.tables) {
        if (!tblSet.has(meta.table.toLowerCase())) continue;
        if (meta.has_self_fk) selfFKTables.push(meta.table);
        const missing = (meta.fk_parents ?? []).filter((p) => !tblSet.has(p.toLowerCase()));
        if (missing.length > 0) {
          missingParentFKs.push({ table: meta.table, parents: missing });
        }
      }
    }
    return { missingParentFKs, selfFKTables };
  };

  // ---- 精确行所见即所得执行：打开带外键拓扑分析与安全护栏开关的确认弹窗 ----
  const handleApplyCheckedRows = async (patches: DataTablePatch[]) => {
    if (patches.length === 0) {
      toast.warning('请先在差异网格中勾选至少一条变更记录');
      return;
    }
    let ins = 0;
    let upd = 0;
    let del = 0;
    const tableNames = patches.map((p) => p.table);
    const patchTblSet = new Set(tableNames.map((t) => t.toLowerCase()));
    for (const p of patches) {
      for (const r of p.rows) {
        if (r.kind === 'insert') ins++;
        else if (r.kind === 'update') upd++;
        else del++;
      }
    }

    const truncatedTables: string[] = [];
    if (dataReport) {
      for (const tb of dataReport.tables) {
        if (patchTblSet.has(tb.table.toLowerCase()) && tb.truncated) {
          truncatedTables.push(tb.table);
        }
      }
    }
    const { missingParentFKs, selfFKTables } = analyzeFKWarningsForTables(tableNames);

    setConfirmMismatchAck(false);
    setPendingSyncConfirm({
      kind: 'row_patch',
      patches,
      tableNames,
      ins,
      upd,
      del,
      expectedRows: ins + upd + del,
      hasDangerDelete: del > 0,
      truncatedTables,
      missingParentFKs,
      selfFKTables,
    });
  };

  const handleConfirmStartSync = async () => {
    if (!pendingSyncConfirm) return;
    const confirm = pendingSyncConfirm;
    setPendingSyncConfirm(null);
    setDataSyncBusy(true);
    setLastSyncJob(null);
    try {
      if (confirm.kind === 'row_patch' && confirm.patches) {
        const { data, error } = await apiClient.POST('/api/v1/compare/data/apply-rows/start', {
          body: {
            target: buildEndpointRef(dstEp),
            tables: confirm.patches,
            skip_errors: rowApplySkipErrors,
            backup_before_sync: backupBeforeSync,
            disable_fk_checks: disableFKChecks,
            post_sql: postSQL.trim() || undefined,
            profile_id: activeProfileId || undefined,
          },
        });
        if (error || !data) {
          toast.error('提交精确行同步任务失败', extractApiError(error));
          setDataSyncBusy(false);
          return;
        }
        useJobStore.getState().upsertJob(data);
        setActiveSyncJob({
          jobId: data.id,
          tables: confirm.tableNames,
          label: '精确行同步',
          kind: 'row_patch',
        });
      } else {
        const overrides = confirm.overrides ?? [];
        const { data, error } = await apiClient.POST('/api/v1/compare/data/apply', {
          body: {
            source: buildEndpointRef(srcEp),
            target: buildEndpointRef(dstEp),
            tables: confirm.tableNames,
            include_insert: syncInsert,
            include_update: syncUpdate,
            include_delete: syncDelete,
            skip_errors: rowApplySkipErrors,
            options: compareOpts,
            table_rules: effectiveTableRules.length > 0 ? effectiveTableRules : undefined,
            transforms: transforms.length > 0 ? transforms : undefined,
            row_overrides: overrides.length > 0 ? overrides : undefined,
            backup_before_sync: backupBeforeSync,
            disable_fk_checks: disableFKChecks,
            post_sql: postSQL.trim() || undefined,
            profile_id: activeProfileId || undefined,
            expected_rows: confirm.expectedRows > 0 ? confirm.expectedRows : undefined,
          },
        });
        if (error || !data) {
          toast.error('提交全量流式同步任务失败', extractApiError(error));
          setDataSyncBusy(false);
          return;
        }
        useJobStore.getState().upsertJob(data);
        setActiveSyncJob({
          jobId: data.id,
          tables: confirm.tableNames,
          label: '全量流式同步',
          kind: 'stream_sync',
        });
      }
    } catch (e) {
      toast.error('提交后台同步任务失败', extractApiError(e));
      setDataSyncBusy(false);
    }
  };

  const handleCancelActiveSyncJob = async () => {
    if (!activeSyncJob) return;
    const { error } = await apiClient.POST('/api/v1/jobs/{job_id}/cancel', {
      params: { path: { job_id: activeSyncJob.jobId } },
    });
    if (error) {
      toast.error('发送停止指令失败', extractApiError(error));
      return;
    }
    toast.info('正在中止任务，已提交部分将自动封包保存至 .dbpatch 供精确回滚...');
  };

  const handleOpenJobUndoInEditor = async (rec: JobRecord, artifactName?: string) => {
    try {
      const qs = artifactName ? `?name=${encodeURIComponent(artifactName)}` : '';
      const resp = await fetch(`${resolveBasePath()}/api/v1/jobs/${encodeURIComponent(rec.id)}/artifact${qs}`);
      if (!resp.ok) throw new Error(`拉取回滚脚本失败 (HTTP ${resp.status})`);
      const script = await resp.text();
      openScriptInTargetEditor(artifactName || rec.artifact_name || '精确同步逆向回滚.sql', script);
      toast.success('已在连接目标库的查询编辑器中打开逆向回滚脚本（核对后按 Ctrl+R 即可执行回滚）');
    } catch (e) {
      toast.error('加载持久化回滚脚本失败', extractApiError(e));
    }
  };

  const handleUploadPatchFile = async (file: File | null) => {
    if (!file) return;
    try {
      const form = new FormData();
      form.append('file', file);
      const resp = await fetch(`${resolveBasePath()}/api/v1/pipeline/upload`, {
        method: 'POST',
        body: form,
      });
      const payload = (await resp.json()) as { upload_id?: string; filename?: string; detail?: string };
      if (!resp.ok || !payload.upload_id) {
        throw new Error(payload.detail || `上传失败 (HTTP ${resp.status})`);
      }
      setPatchModalDirection('rollback');
      setPatchModalSource({ uploadId: payload.upload_id, filename: payload.filename || file.name });
    } catch (e) {
      toast.error('上传 .dbpatch 变更包失败', extractApiError(e));
    }
  };

  // ---- 全量差异复核表导出 ----
  const handleExportDiffReview = async (format: 'xlsx' | 'csv') => {
    if (!validateBeforeDataCompare()) return;
    setDataSyncBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/export-diff', {
        body: {
          source: buildEndpointRef(srcEp),
          target: buildEndpointRef(dstEp),
          tables:
            checkedDataTableNames.length > 0
              ? checkedDataTableNames
              : effectiveTablesFilter.length > 0
                ? effectiveTablesFilter
                : undefined,
          options: compareOpts,
          table_rules: effectiveTableRules.length > 0 ? effectiveTableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
          format,
          profile_id: activeProfileId || undefined,
        },
      });
      if (error || !data) {
        toast.error('导出差异复核表失败', extractApiError(error));
        return;
      }
      useJobStore.getState().upsertJob(data);
      setJobDrawerOpen(true);
      toast.info(`已提交全量差异复核表 (${format.toUpperCase()}) 后台导出任务`);
    } finally {
      setDataSyncBusy(false);
    }
  };

  // ---- 流式整表预览与后台全量同步（自动叠加行级排除/覆写） ----
  const handlePreviewStreamSQL = async (overrides: TableRowOverride[]) => {
    if (checkedDataTableNames.length === 0) {
      toast.warning('请先在左侧勾选至少一张要同步的表');
      return;
    }
    setDataSyncBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/preview-sql', {
        body: {
          source: buildEndpointRef(srcEp),
          target: buildEndpointRef(dstEp),
          tables: checkedDataTableNames,
          include_insert: syncInsert,
          include_update: syncUpdate,
          include_delete: syncDelete,
          max_preview_sql: 1500,
          options: compareOpts,
          table_rules: effectiveTableRules.length > 0 ? effectiveTableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
          row_overrides: overrides.length > 0 ? overrides : undefined,
          profile_id: activeProfileId || undefined,
        },
      });
      if (error || !data) {
        toast.error('生成流式同步脚本失败', extractApiError(error));
        return;
      }
      if (data.statements.length === 0) {
        toast.info('当前勾选范围下没有需要同步的数据行');
        return;
      }
      const header = `-- 数据流式同步 DML 预览（共 ${data.total_count} 条${data.truncated ? `，当前仅展示前 ${data.statements.length} 条` : ''}）\n\n`;
      openScriptInTargetEditor('数据流式同步 DML.sql', header + data.statements.map((s) => `${s};`).join('\n'));
      toast.success(`已生成 ${data.statements.length} 条流式同步 DML 到查询页签`);
    } finally {
      setDataSyncBusy(false);
    }
  };

  const handleStartStreamSync = async (overrides: TableRowOverride[], expectedRows: number) => {
    if (checkedDataTableNames.length === 0) {
      toast.warning('请先在左侧勾选至少一张要同步的表');
      return;
    }
    const hasFullSyncRule = effectiveTableRules.some(
      (r) => r.sync_mode === 'full_sync' && checkedDataTableNames.some((t) => t.toLowerCase() === r.table.toLowerCase()),
    );
    const hasIndividualDel = overrides.some((o) => (o.patched_rows ?? []).some((r) => r.kind === 'delete'));
    const hasDangerDelete = syncDelete || hasFullSyncRule || hasIndividualDel;

    let ins = 0;
    let upd = 0;
    let del = 0;
    const selSet = new Set(checkedDataTableNames.map((t) => t.toLowerCase()));
    if (dataReport) {
      for (const tb of dataReport.tables) {
        if (!selSet.has(tb.table.toLowerCase()) || tb.skipped_reason) continue;
        const m = tb.sync_mode || '';
        const doIns = m === 'insert_only' || m === 'upsert' || m === 'full_sync' ? true : syncInsert;
        const doUpd = m === 'upsert' || m === 'full_sync' ? true : m === 'insert_only' ? false : syncUpdate;
        const doDel = m === 'full_sync' ? true : m === 'insert_only' || m === 'upsert' ? false : syncDelete;
        if (doIns) ins += tb.insert_count;
        if (doUpd) upd += tb.update_count;
        if (doDel) del += tb.delete_count;
      }
    }
    const { missingParentFKs, selfFKTables } = analyzeFKWarningsForTables(checkedDataTableNames);

    setConfirmMismatchAck(false);
    setPendingSyncConfirm({
      kind: 'stream_sync',
      overrides,
      tableNames: checkedDataTableNames,
      ins,
      upd,
      del,
      expectedRows: expectedRows > 0 ? expectedRows : ins + upd + del,
      hasDangerDelete,
      truncatedTables: [],
      missingParentFKs,
      selfFKTables,
    });
  };

  return (
    <div className="h-full flex flex-col overflow-hidden bg-[var(--bg-canvas)] text-xs">
      {/* 顶部模式切换 + 源/目标三源统一配置条 */}
      <div className="shrink-0 p-2.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <div className="inline-flex rounded-md border border-[var(--border-subtle)] overflow-hidden">
              <button
                type="button"
                onClick={() => setMode('schema')}
                className={`inline-flex items-center gap-1.5 px-3 py-1 cursor-pointer ${
                  mode === 'schema'
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <Layers className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                结构比对
              </button>
              <button
                type="button"
                onClick={() => setMode('data')}
                className={`inline-flex items-center gap-1.5 px-3 py-1 border-l border-[var(--border-subtle)] cursor-pointer ${
                  mode === 'data'
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <Table2 className="w-3.5 h-3.5 text-[var(--accent-success)]" />
                数据比对与裁决
              </button>
            </div>

            {mode === 'schema' ? (
              <div className="flex items-center gap-3 text-[11px] text-[var(--text-secondary)]">
                <label className="inline-flex items-center gap-1 cursor-pointer">
                  <input type="checkbox" checked={includeViews} onChange={(e) => setIncludeViews(e.target.checked)} />
                  比对视图
                </label>
                <label className="inline-flex items-center gap-1 cursor-pointer">
                  <input type="checkbox" checked={includeRoutines} onChange={(e) => setIncludeRoutines(e.target.checked)} />
                  比对程序体
                </label>
                <label
                  className="inline-flex items-center gap-1 cursor-pointer"
                  title={capsQuery.data?.reason || '可选 sqlglot-worker 辅助异构视图转译'}
                >
                  <input type="checkbox" checked={useSQLGlot} onChange={(e) => setUseSQLGlot(e.target.checked)} />
                  <span>sqlglot 增强</span>
                  <span
                    className={`px-1.5 py-0.2 rounded text-[10px] ${
                      capsQuery.data?.available
                        ? 'bg-emerald-500/15 text-[var(--accent-success)]'
                        : 'bg-[var(--bg-elevated)] text-[var(--text-muted)]'
                    }`}
                  >
                    {capsQuery.data?.available ? `v${capsQuery.data.version}` : '纯Go内置'}
                  </span>
                </label>
              </div>
            ) : (
              <label className="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)]">
                单表预览上限
                <input
                  type="number"
                  min={50}
                  max={5000}
                  step={100}
                  value={maxDiffRows}
                  onChange={(e) => setMaxDiffRows(Math.max(50, Math.min(5000, Number(e.target.value) || 500)))}
                  className="w-16 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                行
              </label>
            )}
          </div>

          <div className="flex items-center gap-2">
            {/* 多表可视化选择按钮（文件源时由目标表下拉决定，不重复显示） */}
            {srcEp.kind !== 'file' && (
              <button
                type="button"
                onClick={() => setTablePickerOpen(true)}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                title="点击勾选要参与比对的一张或多张表"
              >
                <ListChecks className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                {allTablesMode || pickedTables.length === 0
                  ? `全库表 (${availablePickerTables.length})`
                  : `已选 ${pickedTables.length} 张表`}
              </button>
            )}
            {mode === 'data' && (
              <div className="inline-flex items-center rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] overflow-hidden text-[11px]">
                <button
                  type="button"
                  disabled={!dataReport || dataBusy}
                  onClick={() => void handleExportCompareSnapshot()}
                  className="inline-flex items-center gap-1 px-2 py-1.5 hover:bg-[var(--bg-hover)] border-r border-[var(--border-subtle)] cursor-pointer disabled:opacity-40"
                  title="将当前比对结果、规则与逐行勾选/改值进度压缩导出为 .dbdiff.json.gz 快照"
                >
                  <FolderDown className="w-3.5 h-3.5 text-sky-400" />
                  导出快照
                </button>
                <button
                  type="button"
                  onClick={() => snapshotFileInputRef.current?.click()}
                  className="inline-flex items-center gap-1 px-2 py-1.5 hover:bg-[var(--bg-hover)] border-r border-[var(--border-subtle)] cursor-pointer"
                  title="导入之前保存的比对结果快照 (.dbdiff.json.gz / .json)，0 秒秒开继续审阅与改值"
                >
                  <FolderUp className="w-3.5 h-3.5 text-sky-400" />
                  导入快照
                </button>
                <button
                  type="button"
                  onClick={() => patchFileInputRef.current?.click()}
                  className="inline-flex items-center gap-1 px-2 py-1.5 hover:bg-[var(--bg-hover)] cursor-pointer"
                  title="上传同步生成的 .dbpatch 增量变更包，执行一键精确回滚 (LIFO) / 跨环境正向重放 / 流式导出 SQL"
                >
                  <PackageCheck className="w-3.5 h-3.5 text-amber-400" />
                  变更包 (.dbpatch)
                </button>
                <input
                  ref={snapshotFileInputRef}
                  type="file"
                  accept=".gz,.json,.dbdiff"
                  className="hidden"
                  onChange={(e) => {
                    const f = e.target.files?.[0] ?? null;
                    void handleImportCompareSnapshot(f);
                    e.target.value = '';
                  }}
                />
                <input
                  ref={patchFileInputRef}
                  type="file"
                  accept=".dbpatch,.zip"
                  className="hidden"
                  onChange={(e) => {
                    const f = e.target.files?.[0] ?? null;
                    void handleUploadPatchFile(f);
                    e.target.value = '';
                  }}
                />
              </div>
            )}
            {dataBusy && activeCompareJobId ? (
              <button
                type="button"
                onClick={() => void handleCancelDataCompare()}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded bg-[var(--accent-danger)] hover:opacity-90 text-white font-medium cursor-pointer"
                title="立即中止正在执行的数据库比对扫描"
              >
                <Square className="w-3 h-3 fill-current" />
                停止比对
              </button>
            ) : (
              <button
                type="button"
                disabled={schemaBusy || dataBusy}
                onClick={() => void (mode === 'schema' ? handleRunSchemaCompare() : handleRunDataCompare())}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer disabled:opacity-45"
              >
                {schemaBusy || dataBusy ? (
                  <Loader2 className="w-3.5 h-3.5 animate-spin" />
                ) : (
                  <GitCompareArrows className="w-3.5 h-3.5" />
                )}
                开始{mode === 'schema' ? '结构' : '数据'}比对
              </button>
            )}
          </div>
        </div>

        {/* 源端 <-> 目标端三源统一选择面板 */}
        <div className="grid grid-cols-1 lg:grid-cols-[1fr_auto_1fr] gap-2 items-start">
          <SourceEndpointPanel
            role="source"
            allowFile={mode === 'data'}
            allowDbbak={mode === 'data'}
            state={srcEp}
            onChange={updateSrcEp}
            conns={conns}
            dbOptions={srcBrowse.databases.map((d) => ({ value: d.name }))}
            schemaOptions={srcBrowse.schemas.map((s) => ({ value: s.name }))}
            supportsSchema={srcBrowse.supportsSchema}
            browsing={srcBrowse.isFetching}
            targetTableOptions={
              dstEp.kind === 'dbbak' && dstEp.bakInspect
                ? dstEp.bakInspect.tables.map((t) => ({ value: t.name, sublabel: `${t.row_count} 行` }))
                : dstBrowse.tables
                    .filter((t) => t.kind === 'table')
                    .map((t) => ({ value: t.name, sublabel: t.comment || undefined }))
            }
            targetConnContext={
              dstEp.kind === 'database'
                ? { connId: dstEp.connId, database: dstEp.database, schema: dstEp.schema }
                : undefined
            }
          />

          <button
            type="button"
            onClick={handleSwapEndpoints}
            className="p-1.5 mt-1 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer justify-self-center"
            title="一键互换源端与目标端（双向比对）"
          >
            <ArrowLeftRight className="w-4 h-4" />
          </button>

          <SourceEndpointPanel
            role="target"
            allowFile={false}
            allowDbbak={mode === 'data'}
            state={dstEp}
            onChange={updateDstEp}
            conns={conns}
            dbOptions={dstBrowse.databases.map((d) => ({ value: d.name }))}
            schemaOptions={dstBrowse.schemas.map((s) => ({ value: s.name }))}
            supportsSchema={dstBrowse.supportsSchema}
            browsing={dstBrowse.isFetching}
          />
        </div>

        {/* 数据比对模式工具条：方案预设 + 异构语义开关 + 高级策略 */}
        {mode === 'data' && (
          <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-[var(--border-subtle)]/70 text-[11px]">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[var(--text-muted)]">方案:</span>
              <select
                aria-label="选择已保存增量迁移方案"
                value={activeProfileId}
                onChange={(e) => handleLoadProfile(e.target.value)}
                className="max-w-[165px] px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
              >
                <option value="">-- 未选方案 --</option>
                {syncProfiles.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </select>
              <button
                type="button"
                onClick={() => openSaveProfileModal(false)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="保存或更新当前迁移方案到加密配置库"
              >
                <Save className="w-3 h-3 text-[var(--accent-primary)]" /> 保存
              </button>
              {activeProfileId && (
                <button
                  type="button"
                  onClick={() => openSaveProfileModal(true)}
                  className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  title="另存为新方案"
                >
                  另存
                </button>
              )}
              <button
                type="button"
                onClick={() => void handleCopyCLICommand()}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="复制 `dbstudio sync` 命令行与 Crontab 定时增量触发命令"
              >
                <Terminal className="w-3 h-3 text-emerald-400" /> CLI
              </button>
              <button
                type="button"
                onClick={handleExportProfileJSON}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="导出完整迁移方案 JSON（含源/目标连接配置 + 全部策略规则；如只需跨环境纯规则模板可在「高级策略」内导出纯规则）"
              >
                <FolderDown className="w-3 h-3" /> 导出方案
              </button>
              <button
                type="button"
                onClick={() => profileFileInputRef.current?.click()}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="导入完整迁移方案 JSON 或纯规则模板 JSON（跨环境连接不存在时自动仅导入规则并保留当前连接）"
              >
                <FolderUp className="w-3 h-3" /> 导入方案
              </button>
              <input
                ref={profileFileInputRef}
                type="file"
                accept=".json"
                className="hidden"
                onChange={(e) => {
                  const f = e.target.files?.[0] ?? null;
                  void handleImportProfileJSON(f);
                  e.target.value = '';
                }}
              />
              {activeProfileId && (
                <>
                  <button
                    type="button"
                    onClick={() => {
                      setWatermarkDraft(
                        formatLocalTimestamp(activeProfile?.last_sync_at_ms) || formatLocalTimestamp(Date.now()),
                      );
                      setWatermarkModalOpen(true);
                    }}
                    className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-sky-500/35 bg-sky-500/10 text-sky-300 hover:bg-sky-500/20 text-[10px] font-mono-code cursor-pointer"
                    title="方案高水位线 ({{last_sync_at}})：同步成功后自动推进，点击可手动设定或重置"
                  >
                    <Clock className="w-3 h-3" />
                    {activeProfile?.last_sync_at_ms
                      ? formatLocalTimestamp(activeProfile.last_sync_at_ms)
                      : '水位线未记录'}
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleDeleteProfile()}
                    className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                    title="删除当前选中的迁移方案"
                  >
                    <Trash2 className="w-3 h-3" />
                  </button>
                </>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-2 text-[var(--text-secondary)]">
              <label
                className="inline-flex items-center gap-1 cursor-pointer"
                title="将跨库时间按语义精度（默认微秒 6 位，兼容截断与四舍五入）比对"
              >
                <input
                  type="checkbox"
                  checked={compareOpts.temporal_semantic_equal ?? true}
                  onChange={(e) => setCompareOpts({ ...compareOpts, temporal_semantic_equal: e.target.checked })}
                />
                时间语义等价
              </label>

              {(compareOpts.temporal_semantic_equal ?? true) && (
                <div className="inline-flex items-center gap-1">
                  <select
                    aria-label="跨库时间时区比对策略"
                    value={compareOpts.temporal_tz_mode || 'utc_instant'}
                    onChange={(e) =>
                      setCompareOpts({
                        ...compareOpts,
                        temporal_tz_mode: e.target.value as CompareOptions['temporal_tz_mode'],
                        naive_timezone: compareOpts.naive_timezone || '+08:00',
                      })
                    }
                    title="解决无时区时间列（如 MSSQL datetime2）与有时区列（如 PG/Kingbase timestamptz）的整表 8 小时假差异"
                    className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
                  >
                    <option value="utc_instant">UTC 绝对瞬间</option>
                    <option value="assume_tz">无时区按指定时区</option>
                    <option value="wall_clock">仅比本地墙钟</option>
                  </select>
                  {compareOpts.temporal_tz_mode === 'assume_tz' && (
                    <select
                      aria-label="无时区时间假定时区"
                      value={compareOpts.naive_timezone || '+08:00'}
                      onChange={(e) => setCompareOpts({ ...compareOpts, naive_timezone: e.target.value })}
                      className="px-1 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                    >
                      <option value="+08:00">+08:00</option>
                      <option value="UTC">UTC</option>
                      <option value="Local">服务端Local</option>
                      <option value="+09:00">+09:00</option>
                      <option value="-05:00">-05:00</option>
                      <option value="-08:00">-08:00</option>
                    </select>
                  )}
                  <QuickHelpButton
                    topicId="compare-temporal-tz"
                    label="时区对比"
                    title="对比 UTC 瞬间 / 无时区按指定时区 / 仅比本地墙钟 的本质差异"
                    className="ml-0.5"
                  />
                  <QuickHelpButton
                    topicId="compare-offset-vs-transform"
                    label="偏移/变换?"
                    title="对比「固定时间偏移」与「列级值变换 time_shift」是否改写写入值"
                  />
                </div>
              )}

              <label
                className="inline-flex items-center gap-1 cursor-pointer"
                title="将空串 '' 与 NULL 视为相等（兼容 Kingbase Oracle 模式 / Oracle / DM8）"
              >
                <input
                  type="checkbox"
                  checked={Boolean(compareOpts.treat_empty_as_null)}
                  onChange={(e) => setCompareOpts({ ...compareOpts, treat_empty_as_null: e.target.checked })}
                />
                空串=NULL
              </label>
              <label className="inline-flex items-center gap-1 cursor-pointer" title="忽略 Windows CRLF 与 Linux LF 换行符差异">
                <input
                  type="checkbox"
                  checked={Boolean(compareOpts.normalize_line_endings)}
                  onChange={(e) => setCompareOpts({ ...compareOpts, normalize_line_endings: e.target.checked })}
                />
                忽略换行符
              </label>
              <label
                className="inline-flex items-center gap-1 cursor-pointer"
                title="忽略字符串末尾空格差异（适配 CHAR/NCHAR 定长补空等异构迁移场景）"
              >
                <input
                  type="checkbox"
                  checked={Boolean(compareOpts.trim_trailing_spaces)}
                  onChange={(e) => setCompareOpts({ ...compareOpts, trim_trailing_spaces: e.target.checked })}
                />
                忽略尾空格
              </label>

              <button
                type="button"
                onClick={() => {
                  setConfigFocusTable(undefined);
                  setConfigInitialTab('semantics');
                  handleConfigOpenChange(true);
                }}
                title="配置灵活时间比对规则：截断精度、固定偏移（如 -8h）、兼容 0 偏移混合行、允许误差范围（±Ns）及单表/单列精细覆盖"
                className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border cursor-pointer ${
                  (compareOpts.temporal_offset_minutes ?? 0) !== 0 ||
                  (compareOpts.temporal_tolerance_seconds ?? 0) > 0 ||
                  (compareOpts.temporal_overrides?.length ?? 0) > 0
                    ? 'border-rose-500/45 bg-rose-500/12 text-rose-300 font-medium'
                    : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]'
                }`}
              >
                <Clock className="w-3 h-3" />
                时间规则
                {((compareOpts.temporal_offset_minutes ?? 0) !== 0 ||
                  (compareOpts.temporal_tolerance_seconds ?? 0) > 0 ||
                  (compareOpts.temporal_overrides?.length ?? 0) > 0) && (
                  <span className="font-mono-code text-[10px]">
                    ({[
                      (compareOpts.temporal_offset_minutes ?? 0) !== 0 &&
                        `${compareOpts.temporal_offset_minutes! > 0 ? '+' : ''}${
                          compareOpts.temporal_offset_minutes! % 60 === 0
                            ? `${compareOpts.temporal_offset_minutes! / 60}h`
                            : `${compareOpts.temporal_offset_minutes}m`
                        }${compareOpts.temporal_allow_zero_offset ? '·兼0h' : ''}`,
                      (compareOpts.temporal_tolerance_seconds ?? 0) > 0 &&
                        `±${compareOpts.temporal_tolerance_seconds}s`,
                      (compareOpts.temporal_overrides?.length ?? 0) > 0 &&
                        `列覆写×${compareOpts.temporal_overrides!.length}`,
                    ]
                      .filter(Boolean)
                      .join('/')})
                  </span>
                )}
              </button>

              <button
                type="button"
                onClick={() => {
                  setConfigFocusTable(undefined);
                  setConfigInitialTab('tables');
                  handleConfigOpenChange(true);
                }}
                className={`inline-flex items-center gap-1 px-2.5 py-0.5 rounded border cursor-pointer ${
                  effectiveTableRules.length > 0 || transforms.length > 0 || postSQL.trim()
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] font-medium'
                    : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)]'
                }`}
              >
                <SlidersHorizontal className="w-3 h-3" />
                高级策略
                {(effectiveTableRules.length > 0 || transforms.length > 0) && (
                  <span className="inline-flex items-center gap-0.5 text-[10px] font-mono-code">
                    ({effectiveTableRules.length}表/{transforms.length}变换)
                  </span>
                )}
                {transforms.length > 0 && <Sparkles className="w-3 h-3 text-amber-400" />}
              </button>
            </div>
          </div>
        )}
      </div>

      {/* ================== 模式一：结构两步制比对主体 ================== */}
      {mode === 'schema' && (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          {!schemaReport ? (
            <div className="flex-1 flex flex-col items-center justify-center text-[var(--text-muted)] gap-2 p-6">
              <GitCompareArrows className="w-10 h-10 opacity-40" />
              <div className="text-sm font-medium text-[var(--text-secondary)]">选择源库与目标库后，点击「开始结构比对」</div>
              <div className="text-xs max-w-md text-center">
                支持同构及异构库（MySQL ↔ PG / KingbaseES / MSSQL / DM8 / Oracle / SQLite）表结构、索引、外键、视图与程序体两步制安全同步。
              </div>
            </div>
          ) : (
            <>
              <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
                <div className="flex items-center gap-3">
                  <span className="font-medium">
                    {schemaReport.source_dialect} → {schemaReport.target_dialect}
                    {schemaReport.heterogeneous && (
                      <span className="ml-1.5 px-1.5 py-0.2 rounded bg-purple-500/20 text-purple-300 text-[10px]">
                        异构映射
                      </span>
                    )}
                  </span>
                  <span className="text-emerald-400">新建 {schemaReport.summary.create}</span>
                  <span className="text-amber-400">修改 {schemaReport.summary.alter}</span>
                  <span className="text-red-400">删表 {schemaReport.summary.drop}</span>
                  <span className="text-[var(--text-muted)]">
                    一致 {schemaReport.summary.identical} · {schemaReport.duration_ms}ms
                  </span>
                </div>
                <div className="flex items-center gap-1">
                  {(
                    [
                      ['diff', '仅差异'],
                      ['all', '全部'],
                      ['create', '新建'],
                      ['alter', '修改'],
                      ['drop', '删除'],
                    ] as const
                  ).map(([id, label]) => (
                    <button
                      key={id}
                      type="button"
                      onClick={() => setSchemaFilter(id)}
                      className={`px-2 py-0.5 rounded cursor-pointer ${
                        schemaFilter === id
                          ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="flex-1 min-h-0 flex overflow-hidden">
                <div className="w-[300px] shrink-0 border-r border-[var(--border-subtle)] overflow-y-auto p-1.5 space-y-1 bg-[var(--bg-surface)]">
                  {filteredSchemaItems.length === 0 ? (
                    <div className="py-10 text-center text-[var(--text-muted)]">当前筛选下无对象</div>
                  ) : (
                    filteredSchemaItems.map((item) => {
                      const active = item.id === activeSchemaId;
                      const checked = Boolean(selectedSchemaIds[item.id]);
                      const canSelect = item.statements.length > 0;
                      return (
                        <div
                          key={item.id}
                          onClick={() => setActiveSchemaId(item.id)}
                          className={`flex items-center gap-2 px-2 py-1.5 rounded-md cursor-pointer border ${
                            active
                              ? 'bg-[var(--bg-active)] border-[var(--accent-primary)]/60'
                              : 'border-transparent hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          <input
                            type="checkbox"
                            disabled={!canSelect}
                            checked={checked}
                            onClick={(e) => e.stopPropagation()}
                            onChange={(e) =>
                              setSelectedSchemaIds((prev) => ({ ...prev, [item.id]: e.target.checked }))
                            }
                          />
                          {item.object_kind === 'table' ? (
                            <Table2 className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                          ) : item.object_kind === 'view' || item.object_kind === 'mview' ? (
                            <Eye className="w-3.5 h-3.5 text-emerald-400 shrink-0" />
                          ) : (
                            <Code2 className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                          )}
                          <div className="min-w-0 flex-1">
                            <div className="font-mono-code font-medium truncate">{item.name}</div>
                            <div className="text-[10px] text-[var(--text-muted)] truncate">{item.summary}</div>
                          </div>
                          <ActionBadge action={item.action} risk={item.risk} />
                        </div>
                      );
                    })
                  )}
                </div>

                <div className="flex-1 min-w-0 overflow-y-auto p-3 space-y-3">
                  {!activeSchemaItem ? (
                    <div className="py-16 text-center text-[var(--text-muted)]">点击左侧对象查看变更详情与目标 DDL 预览</div>
                  ) : (
                    <>
                      <div className="flex items-center justify-between gap-2 pb-2 border-b border-[var(--border-subtle)]">
                        <div className="flex items-center gap-2">
                          <span className="font-mono-code text-sm font-semibold">{activeSchemaItem.name}</span>
                          <ActionBadge action={activeSchemaItem.action} risk={activeSchemaItem.risk} />
                          {activeSchemaItem.transpiled_by && (
                            <span className="px-1.5 py-0.5 rounded bg-purple-500/18 text-purple-300 text-[10px]">
                              由 {activeSchemaItem.transpiled_by} 转译
                            </span>
                          )}
                        </div>
                        <span className="text-[11px] text-[var(--text-secondary)]">
                          共 {activeSchemaItem.statements.length} 条同步 DDL
                        </span>
                      </div>

                      {activeSchemaItem.warnings.length > 0 && (
                        <div className="p-2.5 rounded-lg bg-amber-500/12 border border-amber-500/30 text-[var(--accent-warning)] space-y-1">
                          {activeSchemaItem.warnings.map((w, i) => (
                            <div key={i} className="flex items-start gap-1.5">
                              <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
                              <span>{w}</span>
                            </div>
                          ))}
                        </div>
                      )}

                      {activeSchemaItem.changes.length > 0 && (
                        <div className="space-y-1">
                          <div className="text-[11px] font-semibold text-[var(--text-secondary)]">细粒度变更清单</div>
                          <ul className="space-y-1 pl-4 list-disc text-[var(--text-primary)]">
                            {activeSchemaItem.changes.map((c, i) => (
                              <li key={i}>{c}</li>
                            ))}
                          </ul>
                        </div>
                      )}

                      {activeSchemaItem.statements.length > 0 && (
                        <div className="space-y-1">
                          <div className="text-[11px] font-semibold text-[var(--text-secondary)]">目标库同步 DDL 预览</div>
                          <pre className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-[11px] leading-relaxed overflow-x-auto whitespace-pre-wrap m-0">
                            {activeSchemaItem.statements.map((s) => `${s};`).join('\n\n')}
                          </pre>
                        </div>
                      )}

                      {(activeSchemaItem.source_sql || activeSchemaItem.target_sql) && (
                        <div className="grid grid-cols-1 lg:grid-cols-2 gap-3 pt-1">
                          <div className="space-y-1">
                            <div className="text-[11px] font-semibold text-[var(--accent-primary)]">源端定义（规范映射后）</div>
                            <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-[11px] max-h-60 overflow-auto whitespace-pre-wrap m-0">
                              {activeSchemaItem.source_sql || '-- 源端不存在'}
                            </pre>
                          </div>
                          <div className="space-y-1">
                            <div className="text-[11px] font-semibold text-[var(--accent-success)]">目标端当前定义</div>
                            <pre className="p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-[11px] max-h-60 overflow-auto whitespace-pre-wrap m-0">
                              {activeSchemaItem.target_sql || '-- 目标端不存在'}
                            </pre>
                          </div>
                        </div>
                      )}
                    </>
                  )}
                </div>
              </div>

              <div className="shrink-0 flex items-center justify-between px-3 py-2 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                <div className="flex items-center gap-2 text-[11px] text-[var(--text-secondary)]">
                  <span>
                    已勾选 <strong className="text-[var(--text-primary)]">{checkedSchemaItems.length}</strong> 个对象 · 共{' '}
                    <strong className="text-[var(--text-primary)]">{allCheckedStatements.length}</strong> 条同步 DDL
                  </span>
                  {hasDestructiveChecked && (
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-red-500/18 text-[var(--accent-danger)] font-medium">
                      <ShieldAlert className="w-3.5 h-3.5" /> 含破坏性删表/删列语句
                    </span>
                  )}
                </div>
                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={allCheckedStatements.length === 0}
                    onClick={handleSendSchemaSQLToEditor}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
                  >
                    <FileCode2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                    发送到查询编辑器
                  </button>
                  <button
                    type="button"
                    disabled={allCheckedStatements.length === 0 || applyBusy}
                    onClick={() => void handleApplySchemaSync()}
                    className={`inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded text-white font-medium cursor-pointer disabled:opacity-40 ${
                      hasDestructiveChecked
                        ? 'bg-[var(--accent-danger)] hover:opacity-90'
                        : 'bg-[var(--accent-success)] hover:opacity-90'
                    }`}
                  >
                    {applyBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
                    应用勾选同步 DDL
                  </button>
                </div>
              </div>
            </>
          )}
        </div>
      )}

      {/* ================== 模式二：三源统一数据比对与可视化裁决主体 ================== */}
      {mode === 'data' && (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          {/* 统一后台同步 / 变更包重放 / 精确回滚实时执行进度条（全量流式与精确行共用，随时可停止） */}
          {activeSyncJob && (
            <div className="shrink-0 px-3 py-2 bg-emerald-500/12 border-b border-emerald-500/35 space-y-1.5 text-[11px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  <Loader2 className="w-3.5 h-3.5 animate-spin text-emerald-400 shrink-0" />
                  <span className="font-medium text-emerald-200 truncate">
                    [{activeSyncJob.label}] {liveSyncJob?.current_stage || '正在按外键拓扑顺序批量提交...'}
                  </span>
                </div>
                <div className="flex items-center gap-2.5 shrink-0 font-mono-code text-[10px] text-[var(--text-secondary)]">
                  {liveSyncJob && liveSyncJob.tables_total > 0 && (
                    <span>
                      表 {liveSyncJob.tables_done}/{liveSyncJob.tables_total}
                    </span>
                  )}
                  {liveSyncJob && (
                    <span>
                      已处理 {liveSyncJob.rows_done.toLocaleString()}
                      {liveSyncJob.rows_total > 0 ? ` / ${liveSyncJob.rows_total.toLocaleString()}` : ''} 行
                      {liveSyncJob.rows_per_sec > 0
                        ? ` (${liveSyncJob.rows_per_sec.toLocaleString()} 行/秒)`
                        : ''}
                    </span>
                  )}
                  <button
                    type="button"
                    onClick={() => setJobDrawerOpen(true)}
                    className="px-2 py-0.5 rounded border border-emerald-500/40 text-emerald-200 hover:bg-emerald-500/20 font-sans cursor-pointer"
                  >
                    查看日志
                  </button>
                  <button
                    type="button"
                    onClick={() => void handleCancelActiveSyncJob()}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-danger)] hover:opacity-90 text-white font-sans cursor-pointer"
                  >
                    <Square className="w-2.5 h-2.5 fill-current" /> 停止执行
                  </button>
                </div>
              </div>
              <div className="w-full h-1.5 rounded-full bg-[var(--bg-canvas)] overflow-hidden">
                <div
                  className="h-full bg-emerald-500 transition-all duration-300"
                  style={{ width: `${Math.max(4, liveSyncJob?.progress_pct ?? 5)}%` }}
                />
              </div>
            </div>
          )}

          {/* 同步 / 重放 / 回滚完成结果与多产物控制横幅（.dbpatch 一键回滚重放 + .dbbak 前置备份 + 轻量 Undo.sql 互不覆盖） */}
          {lastSyncJob && !activeSyncJob && (() => {
            const arts =
              lastSyncJob.artifacts && lastSyncJob.artifacts.length > 0
                ? lastSyncJob.artifacts
                : lastSyncJob.artifact_name
                  ? [{ kind: lastSyncJob.artifact_name.endsWith('.dbpatch') ? 'patch' : 'file', name: lastSyncJob.artifact_name, size: lastSyncJob.artifact_size ?? 0 }]
                  : [];
            const patchArt = arts.find((a) => a.kind === 'patch' || a.name.toLowerCase().endsWith('.dbpatch'));
            const backupArt = arts.find((a) => a.kind === 'backup' || a.name.toLowerCase().endsWith('.dbbak'));
            const undoSqlArt = arts.find((a) => a.kind === 'undo_sql' || a.name.toLowerCase().endsWith('.sql'));
            const kindTitle =
              lastSyncJob.kind === 'patch_rollback'
                ? '变更包精确回滚'
                : lastSyncJob.kind === 'patch_replay'
                  ? '变更包正向重放'
                  : lastSyncJob.title || '数据同步';
            return (
              <div
                className={`shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-b text-[11px] ${
                  lastSyncJob.status === 'completed'
                    ? 'bg-emerald-500/12 border-emerald-500/35 text-emerald-200'
                    : lastSyncJob.status === 'cancelled'
                      ? 'bg-amber-500/12 border-amber-500/35 text-amber-200'
                      : 'bg-red-500/12 border-red-500/35 text-red-200'
                }`}
              >
                <div className="space-y-0.5 min-w-0">
                  <div className="font-medium">
                    {lastSyncJob.status === 'completed'
                      ? `✅ ${kindTitle}已完成`
                      : lastSyncJob.status === 'cancelled'
                        ? `⚠ ${kindTitle}已手动停止`
                        : `❌ ${kindTitle}遇到错误中止`}
                    {lastSyncJob.audit_summary && (
                      <span className="ml-2 font-mono-code text-[10px]">
                        (+{lastSyncJob.audit_summary.total_inserted.toLocaleString()} 新增 · ~
                        {lastSyncJob.audit_summary.total_updated.toLocaleString()} 变更 · -
                        {lastSyncJob.audit_summary.total_deleted.toLocaleString()} 删除
                        {lastSyncJob.audit_summary.total_failed > 0
                          ? ` · ${lastSyncJob.audit_summary.total_failed} 失败`
                          : ''}
                        {' · '}
                        {lastSyncJob.audit_summary.duration_ms}ms)
                      </span>
                    )}
                  </div>
                  {lastSyncJob.error_message && (
                    <div className="text-[10px] opacity-90 truncate" title={lastSyncJob.error_message}>
                      原因：{lastSyncJob.error_message}
                    </div>
                  )}
                </div>
                <div className="flex flex-wrap items-center gap-1.5 shrink-0">
                  {patchArt && (
                    <>
                      <button
                        type="button"
                        onClick={() => {
                          setPatchModalDirection('rollback');
                          setPatchModalSource({ jobId: lastSyncJob.id, artifactName: patchArt.name, filename: patchArt.name });
                        }}
                        className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-amber-600 hover:bg-amber-500 text-white font-medium cursor-pointer"
                        title="基于紧凑分片 .dbpatch 后台一键精确回滚 (LIFO 外键安全逆序，支持按表回滚与流式导 SQL)"
                      >
                        <RotateCcw className="w-3 h-3" /> 一键精确回滚
                      </button>
                      <button
                        type="button"
                        onClick={() => {
                          setPatchModalDirection('forward');
                          setPatchModalSource({ jobId: lastSyncJob.id, artifactName: patchArt.name, filename: patchArt.name });
                        }}
                        className="inline-flex items-center gap-1 px-2 py-1 rounded border border-sky-400/50 text-sky-200 hover:bg-sky-500/20 cursor-pointer"
                        title="将本次变更包重放到当前或其他目标库（或导出正向 SQL）"
                      >
                        <Play className="w-3 h-3" /> 重放 / 导SQL
                      </button>
                      <a
                        href={`${resolveBasePath()}/api/v1/jobs/${encodeURIComponent(lastSyncJob.id)}/artifact?name=${encodeURIComponent(patchArt.name)}`}
                        download={patchArt.name}
                        className="inline-flex items-center gap-1 px-2 py-1 rounded border border-current/40 hover:bg-white/10 no-underline cursor-pointer"
                        title="下载分片 zstd 压缩增量变更归档包 .dbpatch"
                      >
                        <PackageCheck className="w-3 h-3" /> .dbpatch
                      </a>
                    </>
                  )}
                  {backupArt && (
                    <a
                      href={`${resolveBasePath()}/api/v1/jobs/${encodeURIComponent(lastSyncJob.id)}/artifact?name=${encodeURIComponent(backupArt.name)}`}
                      download={backupArt.name}
                      className="inline-flex items-center gap-1 px-2 py-1 rounded border border-sky-400/45 text-sky-200 hover:bg-sky-500/15 no-underline cursor-pointer"
                      title="下载同步前生成的一致性快照备份 .dbbak"
                    >
                      <Archive className="w-3 h-3" /> 前置备份 .dbbak
                    </a>
                  )}
                  {undoSqlArt && (
                    <button
                      type="button"
                      onClick={() => void handleOpenJobUndoInEditor(lastSyncJob, undoSqlArt.name)}
                      className="inline-flex items-center gap-1 px-2 py-1 rounded border border-current/40 hover:bg-white/10 cursor-pointer"
                      title="在连接目标库的 SQL 编辑器中直接打开轻量逆向回滚脚本"
                    >
                      <FileCode2 className="w-3 h-3" /> 查看 Undo.sql
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={() => setJobDrawerOpen(true)}
                    className="px-2 py-1 rounded border border-current/35 hover:bg-white/10 cursor-pointer"
                    title="在右上角「任务中心」可永久查看逐表执行审计、报错日志、下载变更包与前置 .dbbak 备份"
                  >
                    任务中心审计
                  </button>
                  <button
                    type="button"
                    onClick={() => setLastSyncJob(null)}
                    className="text-[10px] opacity-75 hover:opacity-100 cursor-pointer px-1"
                  >
                    关闭
                  </button>
                </div>
              </div>
            );
          })()}

          {/* 后台并发数据比对实时进度条（彻底消除黑盒干等，随时可停止） */}
          {dataBusy && activeCompareJobId && (
            <div className="shrink-0 px-3 py-2 bg-[var(--accent-primary)]/12 border-b border-[var(--accent-primary)]/35 space-y-1.5 text-[11px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  <Loader2 className="w-3.5 h-3.5 animate-spin text-[var(--accent-primary)] shrink-0" />
                  <span className="font-medium text-[var(--text-primary)] truncate">
                    {activeCompareJob?.current_stage || '正在初始化并发数据比对...'}
                  </span>
                </div>
                <div className="flex items-center gap-3 shrink-0 font-mono-code text-[10px] text-[var(--text-secondary)]">
                  {activeCompareJob && activeCompareJob.tables_total > 0 && (
                    <span>
                      表 {activeCompareJob.tables_done}/{activeCompareJob.tables_total}
                    </span>
                  )}
                  {activeCompareJob && activeCompareJob.rows_done > 0 && (
                    <span>
                      已扫 {activeCompareJob.rows_done.toLocaleString()} 行
                      {activeCompareJob.rows_per_sec > 0
                        ? ` (${activeCompareJob.rows_per_sec.toLocaleString()} 行/秒)`
                        : ''}
                    </span>
                  )}
                  <button
                    type="button"
                    onClick={() => void handleCancelDataCompare()}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-danger)] hover:opacity-90 text-white font-sans cursor-pointer"
                  >
                    <Square className="w-2.5 h-2.5 fill-current" /> 停止比对
                  </button>
                </div>
              </div>
              <div className="w-full h-1.5 rounded-full bg-[var(--bg-canvas)] overflow-hidden">
                <div
                  className="h-full bg-[var(--accent-primary)] transition-all duration-300"
                  style={{ width: `${Math.max(4, activeCompareJob?.progress_pct ?? 5)}%` }}
                />
              </div>
            </div>
          )}

          {/* 快照审阅模式横幅（若顶部连接/库与快照采集对象不一致，立即高亮告警防误写） */}
          {snapshotMeta && dataReport && (
            <div
              className={`shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b text-[11px] ${
                snapshotEndpointCheck.mismatch
                  ? 'bg-amber-500/18 border-amber-500/50 text-amber-200'
                  : 'bg-sky-500/12 border-sky-500/35 text-sky-200'
              }`}
            >
              <span className="space-y-0.5">
                <div>
                  {snapshotEndpointCheck.mismatch ? '⚠️ ' : '📦 '}
                  <strong>快照审阅模式</strong>
                  {snapshotMeta.filename ? ` · ${snapshotMeta.filename}` : ''} · 采集于{' '}
                  <span className="font-mono-code">
                    {formatLocalTimestamp(Date.parse(snapshotMeta.capturedAt)) || snapshotMeta.capturedAt}
                  </span>{' '}
                  ({snapshotMeta.sourceLabel} → {snapshotMeta.targetLabel})
                  {!snapshotEndpointCheck.mismatch && ' — 支持继续勾选/改值/试算规则，也可点击表旁 ↻ 刷新实时库数据'}
                </div>
                {snapshotEndpointCheck.mismatch && (
                  <div className="text-[10px] text-amber-300 font-medium">
                    当前顶部选中的连接/库与本快照采集对象不一致（{snapshotEndpointCheck.reasons.join('；')}）—— 请先在顶部切回正确的源/目标连接与数据库（切换不会清空当前快照审阅内容）后再同步！
                  </div>
                )}
              </span>
              <button
                type="button"
                onClick={() => setSnapshotMeta(null)}
                className="text-[10px] opacity-80 hover:opacity-100 cursor-pointer shrink-0"
              >
                隐藏提示
              </button>
            </div>
          )}

          {/* 局部受影响表快速重跑横幅（修改某几张表策略关闭抽屉后出现） */}
          {affectedTablesForRerun.length > 0 && dataReport && !dataBusy && (
            <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 bg-emerald-500/12 border-b border-emerald-500/35 text-[11px] text-emerald-200">
              <span>
                ⚡ 检测到你刚修改了 <strong>{affectedTablesForRerun.length}</strong> 张表的策略（
                <span className="font-mono-code">
                  {affectedTablesForRerun.slice(0, 4).join(', ')}
                  {affectedTablesForRerun.length > 4 ? '...' : ''}
                </span>
                ），无需重扫全库！
              </span>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => void handleRerunTables(affectedTablesForRerun)}
                  className="inline-flex items-center gap-1 px-2.5 py-0.5 rounded bg-emerald-600 hover:bg-emerald-500 text-white font-medium cursor-pointer"
                >
                  <RefreshCw className="w-3 h-3" /> 仅重跑受影响表 ({affectedTablesForRerun.length})
                </button>
                <button
                  type="button"
                  onClick={() => setAffectedTablesForRerun([])}
                  className="text-[10px] text-emerald-300 hover:text-white cursor-pointer"
                >
                  忽略
                </button>
              </div>
            </div>
          )}

          {!dataReport ? (
            <div className="flex-1 flex flex-col items-center justify-center text-[var(--text-muted)] gap-3 p-6">
              <Database className="w-10 h-10 opacity-40" />
              <div className="text-sm font-medium text-[var(--text-secondary)]">
                支持「异构数据库 / CSV·XLSX·JSON 文件 / .dbbak 备份包」统一可视化比对
              </div>
              <div className="text-xs max-w-lg text-center leading-relaxed">
                先配置条件筛选并点击「开始数据比对」（多表并发扫描 + 实时进度随时可停），或直接导入之前保存的比对快照秒开续审。
              </div>
              <button
                type="button"
                onClick={() => snapshotFileInputRef.current?.click()}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-surface)] hover:bg-[var(--bg-hover)] text-xs text-[var(--text-primary)] cursor-pointer"
              >
                <FolderUp className="w-3.5 h-3.5 text-sky-400" />
                导入历史比对快照 (.dbdiff.json.gz / .json)
              </button>
            </div>
          ) : (
            <DataDiffReviewGrid
              report={dataReport}
              reportSessionKey={reportSessionKey}
              partialRefresh={partialRefresh}
              restoredReview={restoredReview}
              reviewStateGetterRef={reviewStateGetterRef}
              maxDiffRows={maxDiffRows}
              selectedDataTables={selectedDataTables}
              onSelectedDataTablesChange={setSelectedDataTables}
              activeDataTable={activeDataTable}
              onActiveDataTableChange={setActiveDataTable}
              rowFilter={rowFilter}
              onRowFilterChange={setRowFilter}
              syncInsert={syncInsert}
              onSyncInsertChange={setSyncInsert}
              syncUpdate={syncUpdate}
              onSyncUpdateChange={setSyncUpdate}
              syncDelete={syncDelete}
              onSyncDeleteChange={setSyncDelete}
              backupBeforeSync={backupBeforeSync}
              onBackupBeforeSyncChange={setBackupBeforeSync}
              busy={dataSyncBusy}
              rerunningTables={rerunningTables}
              onConfigureTableRule={(tableName) => {
                setConfigFocusTable(tableName);
                setConfigInitialTab('tables');
                handleConfigOpenChange(true);
              }}
              compareOpts={compareOpts}
              transforms={transforms}
              onIgnoreColumn={handleQuickIgnoreColumn}
              onPatchCompareOptions={handlePatchCompareOptions}
              onUpsertTemporalOverride={handleUpsertTemporalOverride}
              onAddTransformRule={handleAddTransformRule}
              onJumpToTransform={handleJumpToTransform}
              onRerunSingleTable={(tbl) => void handleRerunTables([tbl])}
              onRerunDiffTables={handleRerunDiffTables}
              onRerunCompare={() => void handleRunDataCompare()}
              pendingRerunHint={pendingRerunHint}
              onExportDiffReview={(fmt) => void handleExportDiffReview(fmt)}
              onPreviewCheckedRows={(patches) => void handlePreviewCheckedRows(patches)}
              onApplyCheckedRows={(patches) => void handleApplyCheckedRows(patches)}
              onPreviewStreamSQL={(ov) => void handlePreviewStreamSQL(ov)}
              onStartStreamSync={(ov, expRows) => void handleStartStreamSync(ov, expRows)}
            />
          )}
        </div>
      )}

      {/* 高级策略抽屉 */}
      <SyncConfigDrawer
        open={configOpen}
        onOpenChange={handleConfigOpenChange}
        availableTables={availablePickerTables.map((t) => t.name)}
        focusTable={configFocusTable}
        initialTab={configInitialTab}
        sourceEndpoint={buildEndpointRef(srcEp)}
        targetEndpoint={buildEndpointRef(dstEp)}
        activeProfileId={activeProfileId}
        activeWatermarkMs={activeProfile?.last_sync_at_ms}
        inspectMeta={inspectTablesQuery.data ?? null}
        inspectLoading={inspectTablesQuery.isFetching}
        onRefreshInspect={() => setInspectRefreshNonce((n) => n + 1)}
        options={compareOpts}
        onOptionsChange={setCompareOpts}
        tableRules={tableRules}
        onTableRulesChange={setTableRules}
        transforms={transforms}
        onTransformsChange={setTransforms}
        backupBeforeSync={backupBeforeSync}
        onBackupBeforeSyncChange={setBackupBeforeSync}
        disableFKChecks={disableFKChecks}
        onDisableFKChecksChange={setDisableFKChecks}
        postSQL={postSQL}
        onPostSQLChange={setPostSQL}
      />

      {/* 统一同步安全确认与外键护栏弹窗（绿色精确行与蓝色全量流式同步共用） */}
      <Modal
        open={Boolean(pendingSyncConfirm)}
        onOpenChange={(open) => {
          if (!open) setPendingSyncConfirm(null);
        }}
        title={
          pendingSyncConfirm
            ? pendingSyncConfirm.kind === 'stream_sync'
              ? pendingSyncConfirm.hasDangerDelete
                ? '高危全量流式同步确认（包含 DELETE 删除）'
                : '确认启动后台全量流式同步'
              : pendingSyncConfirm.del > 0
                ? '高危精确行同步确认（含 DELETE 删除）'
                : '确认启动精确行同步任务'
            : ''
        }
        description="将以异步可取消任务在目标库按外键拓扑顺序分批提交（Multi-Row 批插提速 + 200 条/批事务），并将已真实提交记录流式归档为紧凑分片 .dbpatch 变更包供一键回滚与重放"
        widthClass="max-w-xl"
      >
        {pendingSyncConfirm && (() => {
          const curSrcConn = srcEp.kind === 'database' ? conns.find((c) => c.conn_id === srcEp.connId) : undefined;
          const curDstConn = dstEp.kind === 'database' ? conns.find((c) => c.conn_id === dstEp.connId) : undefined;
          const srcDesc =
            srcEp.kind === 'database'
              ? `${curSrcConn?.name || srcEp.connId || '未选连接'} (${curSrcConn?.host ? `${curSrcConn.host}:${curSrcConn.port} · ` : ''}${srcEp.database || '-'}${srcEp.schema ? `.${srcEp.schema}` : ''})`
              : `${srcEp.kind.toUpperCase()}: ${srcEp.filename || srcEp.uploadId || '-'}`;
          const dstDesc =
            dstEp.kind === 'database'
              ? `${curDstConn?.name || dstEp.connId || '未选连接'} (${curDstConn?.host ? `${curDstConn.host}:${curDstConn.port} · ` : ''}${dstEp.database || '-'}${dstEp.schema ? `.${dstEp.schema}` : ''})`
              : `${dstEp.kind.toUpperCase()}: ${dstEp.filename || '-'}`;
          return (
          <div className="space-y-3 text-xs">
            {/* 显式展示本次真实将要写入的源/目标连接与主机库名，杜绝盲写 */}
            <div className="p-2.5 rounded-lg border border-sky-500/35 bg-sky-500/10 text-[11px] space-y-1">
              <div className="text-[10px] text-[var(--text-muted)]">本次实际执行方向（请务必核对目标主机与库名）：</div>
              <div className="font-mono-code text-[11px] flex flex-wrap items-center gap-1.5">
                <span className="text-[var(--text-secondary)]">{srcDesc}</span>
                <span className="text-sky-400 font-bold">→</span>
                <strong className="text-emerald-300">{dstDesc}</strong>
              </div>
            </div>

            {snapshotEndpointCheck.mismatch && (
              <div className="p-2.5 rounded-lg border border-red-500/60 bg-red-500/15 text-[11px] text-red-200 space-y-1.5">
                <div className="flex items-start gap-2 font-semibold">
                  <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-red-400" />
                  <span>
                    高危提醒：当前顶部选中的连接/库与快照采集对象不一致！
                  </span>
                </div>
                <div className="text-[10px] pl-6 space-y-0.5">
                  {snapshotEndpointCheck.reasons.map((r, idx) => (
                    <div key={idx}>• {r}</div>
                  ))}
                  <div className="pt-0.5 text-amber-200">
                    建议先点「取消」在页面顶部选回正确连接（不会清空快照审阅进度）。若确实要跨库/换目标执行，请勾选下方确认：
                  </div>
                </div>
                <label className="flex items-center gap-2 pl-6 pt-0.5 cursor-pointer font-medium text-white">
                  <input
                    type="checkbox"
                    checked={confirmMismatchAck}
                    onChange={(e) => setConfirmMismatchAck(e.target.checked)}
                  />
                  我已核对上方目标主机与库名，确认向该目标库执行写入
                </label>
              </div>
            )}

            <div className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1.5 text-[11px]">
              <div>
                {pendingSyncConfirm.kind === 'stream_sync' ? '本次全量无截断流式同步范围：预计约 ' : '本次精确落库范围：共 '}
                <strong className="text-[var(--text-primary)]">
                  {pendingSyncConfirm.expectedRows.toLocaleString()}
                </strong>{' '}
                行（涉及 <strong>{pendingSyncConfirm.tableNames.length}</strong> 张表）
              </div>
              <div className="flex flex-wrap items-center gap-3 font-mono-code">
                <span className="text-emerald-400">+{pendingSyncConfirm.ins.toLocaleString()} INSERT 新增</span>
                <span className="text-amber-400">~{pendingSyncConfirm.upd.toLocaleString()} UPDATE 变更</span>
                <span className={pendingSyncConfirm.del > 0 ? 'text-red-400 font-semibold' : 'text-[var(--text-muted)]'}>
                  -{pendingSyncConfirm.del.toLocaleString()} DELETE 删除
                </span>
              </div>
              {pendingSyncConfirm.kind === 'stream_sync' && (pendingSyncConfirm.overrides?.length ?? 0) > 0 && (
                <div className="text-[10px] text-sky-300">
                  • 已自动叠加你在预览网格里配置的 {pendingSyncConfirm.overrides!.length} 张表行级排除与人工改值覆写
                </div>
              )}
              <div className="text-[10px] text-[var(--text-muted)] pt-0.5">
                • 性能与外键保障：同表连续新增自动合并 Multi-Row INSERT 提速（遇错无缝降级单行 SAVEPOINT），严格按父→子拓扑序 + 自引用/循环外键多轮收敛；
                <br />• 变更包归档：仅针对已真实 COMMIT 的记录边执行边写分片压缩 <code className="font-mono-code">.dbpatch</code>（体积省 85%~95%），完成后或中途停止均可一键后台精确回滚、跨环境重放或按需流式导出 SQL。
              </div>
            </div>

            {snapshotMeta && (
              <div className="flex items-start gap-2 p-2.5 rounded-lg border border-amber-500/40 bg-amber-500/12 text-[11px] text-amber-200">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span>
                  当前处于历史快照模式（采集于{' '}
                  {formatLocalTimestamp(Date.parse(snapshotMeta.capturedAt)) || snapshotMeta.capturedAt}
                  ），{pendingSyncConfirm.kind === 'stream_sync'
                    ? '「全量流式同步」将实时重连顶部源/目标库重新扫描并写入最新全量差异，请确认顶部连接与库名无误。'
                    : '建议先点单表 ↻ 刷新确认目标库未被他人修改。'}
                </span>
              </div>
            )}

            {pendingSyncConfirm.truncatedTables.length > 0 && (
              <div className="flex items-start gap-2 p-2.5 rounded-lg border border-sky-500/40 bg-sky-500/12 text-[11px] text-sky-200">
                <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                <span>
                  注意：{pendingSyncConfirm.truncatedTables.slice(0, 4).join(', ')}
                  {pendingSyncConfirm.truncatedTables.length > 4
                    ? ` 等 ${pendingSyncConfirm.truncatedTables.length} 张表`
                    : ''}{' '}
                  超过单表预览上限。「执行已勾选行」仅写入当前预览页里勾选的这{' '}
                  {pendingSyncConfirm.expectedRows.toLocaleString()} 条；如需全量无截断同步请点底部蓝色「全量流式同步」。
                </span>
              </div>
            )}

            {(pendingSyncConfirm.missingParentFKs.length > 0 || pendingSyncConfirm.selfFKTables.length > 0) && (
              <div className="p-2.5 rounded-lg border border-purple-500/40 bg-purple-500/12 text-[11px] text-purple-200 space-y-1">
                <div className="font-medium inline-flex items-center gap-1">
                  <Layers className="w-3.5 h-3.5" /> 外键依赖提示
                </div>
                {pendingSyncConfirm.missingParentFKs.length > 0 && (
                  <div className="text-[10px]">
                    以下子表的依赖父表不在本次勾选列表中（若目标库缺少对应父行将触发外键约束报错）：
                    <ul className="mt-1 pl-4 list-disc font-mono-code">
                      {pendingSyncConfirm.missingParentFKs.slice(0, 5).map((item) => (
                        <li key={item.table}>
                          {item.table} → 依赖父表 {item.parents.join(', ')}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {pendingSyncConfirm.selfFKTables.length > 0 && (
                  <div className="text-[10px]">
                    含自引用外键表：{pendingSyncConfirm.selfFKTables.join(', ')}（引擎将自动多轮收敛）。
                  </div>
                )}
              </div>
            )}

            {/* 安全护栏开关（与高级策略割接保险双向同步） */}
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2 text-[11px]">
              <label className="flex items-start gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={backupBeforeSync}
                  onChange={(e) => setBackupBeforeSync(e.target.checked)}
                />
                <span>
                  <strong className="text-[var(--text-primary)] inline-flex items-center gap-1">
                    <Archive className="w-3 h-3 text-[var(--accent-primary)]" /> 执行前自动备份涉及表 (.dbbak)
                  </strong>
                  <span className="block text-[10px] text-[var(--text-muted)]">
                    与 .dbpatch 变更包并列保存于任务中心，互不覆盖，随时可整表还原
                  </span>
                </span>
              </label>

              <label className="flex items-start gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={disableFKChecks}
                  onChange={(e) => setDisableFKChecks(e.target.checked)}
                />
                <span>
                  <strong className="text-[var(--text-primary)]">
                    临时关闭目标会话外键检查（推荐用于复杂/循环外键大批量写入）
                  </strong>
                  <span className="block text-[10px] text-[var(--text-muted)]">
                    PG/Kingbase 使用 session_replication_role = replica（无 superuser 权限自动安全退回拓扑+多轮收敛），结束自动恢复
                  </span>
                </span>
              </label>

              <label className="flex items-start gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={rowApplySkipErrors}
                  onChange={(e) => setRowApplySkipErrors(e.target.checked)}
                />
                <span>
                  <strong className="text-[var(--text-primary)]">
                    遇单条错误跳过并继续（SAVEPOINT 单条隔离）
                  </strong>
                  <span className="block text-[10px] text-[var(--text-muted)]">
                    不勾选则遇首条错误立即中止并回滚当前批次；勾选后跳过单条失败记录并在任务中心汇总报错明细
                  </span>
                </span>
              </label>
            </div>

            <div className="flex items-center justify-end gap-2 pt-2 border-t border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={() => setPendingSyncConfirm(null)}
                className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                disabled={snapshotEndpointCheck.mismatch && !confirmMismatchAck}
                onClick={() => void handleConfirmStartSync()}
                className={`inline-flex items-center gap-1.5 px-4 py-1.5 rounded text-white font-medium cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed ${
                  pendingSyncConfirm.hasDangerDelete
                    ? 'bg-[var(--accent-danger)] hover:opacity-90'
                    : pendingSyncConfirm.kind === 'stream_sync'
                      ? 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
                      : 'bg-[var(--accent-success)] hover:opacity-90'
                }`}
              >
                {pendingSyncConfirm.kind === 'stream_sync' ? (
                  <Play className="w-3.5 h-3.5 fill-current" />
                ) : (
                  <Check className="w-3.5 h-3.5" />
                )}
                {pendingSyncConfirm.kind === 'stream_sync'
                  ? pendingSyncConfirm.hasDangerDelete
                    ? '确认启动全量流式同步（含删除）'
                    : '确认启动全量流式同步'
                  : pendingSyncConfirm.del > 0
                    ? '确认启动精确同步（含删除）'
                    : '确认启动精确同步'}
              </button>
            </div>
          </div>
          );
        })()}
      </Modal>

      {/* .dbpatch 分片变更包重放与精确回滚控制台 */}
      <PatchActionModal
        open={Boolean(patchModalSource)}
        onOpenChange={(v) => {
          if (!v) setPatchModalSource(null);
        }}
        source={patchModalSource}
        initialDirection={patchModalDirection}
        defaultTarget={
          dstEp.kind === 'database'
            ? { connId: dstEp.connId, database: dstEp.database, schema: dstEp.schema }
            : undefined
        }
        onStartedJob={(rec, dir) => {
          setLastSyncJob(null);
          setDataSyncBusy(true);
          setActiveSyncJob({
            jobId: rec.id,
            tables: [],
            label: dir === 'rollback' ? '变更包精确回滚' : '变更包正向重放',
            kind: dir === 'rollback' ? 'patch_rollback' : 'patch_replay',
          });
        }}
        onOpenSQLInEditor={(title, script) => openScriptInTargetEditor(title, script)}
      />

      {/* 跨环境安全导入迁移方案弹窗 */}
      <Modal
        open={Boolean(importDialog)}
        onOpenChange={(open) => {
          if (!open) setImportDialog(null);
        }}
        title="导入迁移方案 JSON"
        description={importDialog ? `文件：${importDialog.filename}` : ''}
        widthClass="max-w-lg"
      >
        {importDialog && (
          <div className="space-y-3 text-xs">
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1 text-[11px]">
              <div>
                方案摘要：
                <strong className="text-[var(--text-primary)]">
                  {Array.isArray(importDialog.payload.table_rules) ? importDialog.payload.table_rules.length : 0} 条表策略
                </strong>
                {' · '}
                <strong className="text-[var(--text-primary)]">
                  {Array.isArray(importDialog.payload.transforms) ? importDialog.payload.transforms.length : 0} 条列变换
                </strong>
                {importDialog.payload.post_sql ? ' · 含后置 SQL' : ''}
              </div>
              {(importDialog.missingSrcConn || importDialog.missingDstConn) && (
                <div className="flex items-start gap-1.5 text-amber-300 pt-0.5">
                  <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
                  <span>
                    检测到方案内原连接 ID 在当前机器不存在（跨环境迁移），已自动为你选中「仅导入规则模板，保留当前源/目标连接」。
                  </span>
                </div>
              )}
            </div>

            <div className="space-y-2">
              <label className="flex items-start gap-2 p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] cursor-pointer">
                <input
                  type="radio"
                  name="import-profile-mode"
                  className="mt-0.5"
                  checked={importRulesOnly}
                  onChange={() => setImportRulesOnly(true)}
                />
                <div>
                  <div className="font-medium text-[var(--text-primary)]">
                    仅导入规则模板（保留当前源/目标连接、库与模式）
                    <span className="ml-1.5 px-1 py-0.2 rounded bg-emerald-500/18 text-emerald-300 text-[10px]">
                      跨环境推荐
                    </span>
                  </div>
                  <div className="text-[11px] text-[var(--text-secondary)]">
                    导入逐表策略、比对语义选项、列变换、同步开关与后置 SQL，绝不覆盖当前页面已选好的数据库连接。
                  </div>
                </div>
              </label>

              {!importDialog.isRulesOnlyTemplate && (
                <label className="flex items-start gap-2 p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] cursor-pointer">
                  <input
                    type="radio"
                    name="import-profile-mode"
                    className="mt-0.5"
                    checked={!importRulesOnly}
                    onChange={() => setImportRulesOnly(false)}
                  />
                  <div>
                    <div className="font-medium text-[var(--text-primary)]">
                      完整导入（同时覆写源/目标连接配置）
                    </div>
                    <div className="text-[11px] text-[var(--text-secondary)]">
                      适合同机还原备份方案；若跨机导入且连接 ID 不存在，导入后需手动重新选择连接。
                    </div>
                  </div>
                </label>
              )}

              <label className="flex items-center gap-2 pt-1 text-[11px] text-[var(--text-secondary)] cursor-pointer">
                <input
                  type="checkbox"
                  checked={importMergeRules}
                  onChange={(e) => setImportMergeRules(e.target.checked)}
                />
                按表名合并到现有表规则（不勾选则覆盖替换全部表规则）
              </label>
            </div>

            <div className="flex items-center justify-end gap-2 pt-2 border-t border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={() => setImportDialog(null)}
                className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                onClick={handleConfirmImportProfile}
                className="inline-flex items-center gap-1 px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                <FolderUp className="w-3.5 h-3.5" /> 确认导入
              </button>
            </div>
          </div>
        )}
      </Modal>

      {/* 方案高水位线 (Watermark) 手动设置与重置弹窗 */}
      <Modal
        open={watermarkModalOpen}
        onOpenChange={setWatermarkModalOpen}
        title="方案高水位线 ({{last_sync_at}})"
        description="每次同步成功且零失败时自动记录同步起点时间戳；可在 WHERE 中写 col >= '{{last_sync_at}}' 实现无重叠滚动增量"
        widthClass="max-w-md"
      >
        <div className="space-y-3 text-xs">
          <div className="space-y-1">
            <label className="text-[11px] font-medium text-[var(--text-secondary)]">
              水位线时间（本地时间，格式 YYYY-MM-DD HH:mm:ss）
            </label>
            <input
              value={watermarkDraft}
              onChange={(e) => setWatermarkDraft(e.target.value)}
              placeholder="2026-12-13 00:00:00"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
            />
          </div>
          <div className="flex items-center justify-between pt-2 border-t border-[var(--border-subtle)]">
            <button
              type="button"
              onClick={() => void handleSaveWatermark(true)}
              className="px-2.5 py-1 rounded border border-red-500/40 text-red-300 hover:bg-red-500/15 cursor-pointer"
            >
              重置清空
            </button>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => setWatermarkModalOpen(false)}
                className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                onClick={() => void handleSaveWatermark(false)}
                className="px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                保存水位线
              </button>
            </div>
          </div>
        </div>
      </Modal>

      {/* 多选表弹窗（替代逗号手敲） */}
      <Modal
        open={tablePickerOpen}
        onOpenChange={setTablePickerOpen}
        title="选择参与比对的数据表"
        description="默认比对全部公共表；也可按关键词搜索并精确勾选指定表"
        widthClass="max-w-2xl"
      >
        <div className="space-y-3">
          <TableMultiPicker
            tables={availablePickerTables}
            selected={pickedTables}
            onChange={setPickedTables}
            allMode={allTablesMode}
            onAllModeChange={setAllTablesMode}
            loading={srcBrowse.isFetching}
            onRefresh={srcEp.kind === 'database' ? () => void srcBrowse.refetch() : undefined}
            allLabel="全量公共表"
            partialLabel="仅勾选指定表"
            maxHeightClass="max-h-72"
          />
          <div className="flex justify-end">
            <button
              type="button"
              onClick={() => setTablePickerOpen(false)}
              className="px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-xs font-medium cursor-pointer"
            >
              确认表范围
            </button>
          </div>
        </div>
      </Modal>

      {/* 保存/另存迁移方案弹窗（彻底移除 window.prompt） */}
      <Modal
        open={saveModalOpen}
        onOpenChange={setSaveModalOpen}
        title={saveAsNew ? '另存为新迁移方案' : activeProfileId ? '更新增量迁移方案' : '保存增量迁移方案'}
        description="方案将加密持久化到本地 SQLite 配置库，支持在 WebUI、CLI `dbstudio sync` 及定期任务中一键复用"
        widthClass="max-w-md"
      >
        <div className="space-y-3 text-xs">
          <div className="space-y-1">
            <label className="text-[11px] font-medium text-[var(--text-secondary)]">方案名称</label>
            <input
              autoFocus
              value={saveNameDraft}
              onChange={(e) => setSaveNameDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') void handleConfirmSaveProfile();
              }}
              placeholder="例如：生产每日增量同步方案"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
          <div className="flex items-center justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => setSaveModalOpen(false)}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              onClick={() => void handleConfirmSaveProfile()}
              className="inline-flex items-center gap-1 px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
            >
              <Save className="w-3.5 h-3.5" /> 确认保存
            </button>
          </div>
        </div>
      </Modal>
    </div>
  );
}

function ActionBadge({ action, risk }: { action: SchemaDiffItem['action']; risk: SchemaDiffItem['risk'] }) {
  if (action === 'identical') {
    return <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] text-[10px] shrink-0">一致</span>;
  }
  if (action === 'create') {
    return <span className="px-1.5 py-0.2 rounded bg-emerald-500/18 text-emerald-400 text-[10px] font-medium shrink-0">新建</span>;
  }
  if (action === 'drop') {
    return (
      <span className="inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded bg-red-500/18 text-red-400 text-[10px] font-medium shrink-0">
        <ShieldAlert className="w-2.5 h-2.5" /> 高危删
      </span>
    );
  }
  return (
    <span
      className={`inline-flex items-center gap-0.5 px-1.5 py-0.2 rounded text-[10px] font-medium shrink-0 ${
        risk === 'destructive'
          ? 'bg-red-500/18 text-red-400'
          : risk === 'rebuild'
            ? 'bg-purple-500/18 text-purple-300'
            : 'bg-amber-500/18 text-amber-400'
      }`}
    >
      {risk === 'rebuild' ? <RefreshCw className="w-2.5 h-2.5" /> : <Zap className="w-2.5 h-2.5" />}
      {risk === 'destructive' ? '改(高危)' : risk === 'rebuild' ? '改(重建)' : '修改'}
    </span>
  );
}
