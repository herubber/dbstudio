import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  AlertTriangle,
  Archive,
  ArrowLeftRight,
  Check,
  CheckCircle2,
  Code2,
  Database,
  Download,
  Eye,
  FileCode2,
  FolderDown,
  FolderUp,
  GitCompareArrows,
  Layers,
  Loader2,
  Play,
  RefreshCw,
  Save,
  ShieldAlert,
  SlidersHorizontal,
  Sparkles,
  Table2,
  Trash2,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { useCatalogBrowse } from '@/shared/api/useCatalogBrowse';
import {
  extractApiError,
  type ColumnTransformRule,
  type CompareOptions,
  type DataCompareReport,
  type DataRowDiff,
  type DataTableDiff,
  type SchemaCompareReport,
  type SchemaDiffItem,
  type SyncProfileRecord,
  type TableSyncRule,
} from '@/shared/api/types';
import { ComboInput } from '@/shared/ui/ComboInput';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { openNewQueryTab, openTextOutputTab } from '@/features/connections/sessionActions';
import { useJobStore } from '@/features/jobs/jobStore';
import { downloadTextFile, formatCellText } from '@/features/result-grid/cellFormat';
import { SyncConfigDrawer } from './SyncConfigDrawer';

interface Props {
  tab: WorkbenchTab;
}

type CompareMode = 'schema' | 'data';
type SchemaFilter = 'all' | 'diff' | 'create' | 'alter' | 'drop';
type DataRowFilter = 'all' | 'insert' | 'update' | 'delete';

/**
 * 双向比对工作室：
 * 1) 结构两步制比对（只读快照比对 → 勾选审核同步 DDL 预览与风险分级 → 一键应用）
 * 2) 数据流式主键比对（单/多表有序归并 → 单元格级红绿变更高亮 → 预览 DML 或后台异步流式同步）
 */
export function CompareWorkspace({ tab }: Props) {
  const queryClient = useQueryClient();
  const bumpCatalogRefresh = useWorkbenchStore((s) => s.bumpCatalogRefresh);
  const setJobDrawerOpen = useWorkbenchStore((s) => s.setJobDrawerOpen);
  const profileFileInputRef = useRef<HTMLInputElement | null>(null);

  const [mode, setMode] = useState<CompareMode>(tab.compareMode ?? 'schema');
  const [srcConnId, setSrcConnId] = useState(tab.connId || '');
  const [srcDb, setSrcDb] = useState(tab.database || '');
  const [srcSchema, setSrcSchema] = useState(tab.schema || '');

  const [dstConnId, setDstConnId] = useState('');
  const [dstDb, setDstDb] = useState('');
  const [dstSchema, setDstSchema] = useState('');

  const [tablesFilter, setTablesFilter] = useState(tab.tableName || '');

  // 生产增量迁移与并行割接高级配置状态（含可保存复用的 Sync Profile）
  const [activeProfileId, setActiveProfileId] = useState('');
  const [profileName, setProfileName] = useState('');
  const [configOpen, setConfigOpen] = useState(false);
  const [compareOpts, setCompareOpts] = useState<CompareOptions>({
    temporal_semantic_equal: true,
    temporal_precision: 'microsecond',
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
  const [dataSyncBusy, setDataSyncBusy] = useState(false);
  const [dataReport, setDataReport] = useState<DataCompareReport | null>(null);
  const [selectedDataTables, setSelectedDataTables] = useState<Record<string, boolean>>({});
  const [activeDataTable, setActiveDataTable] = useState<string | null>(null);
  const [rowFilter, setRowFilter] = useState<DataRowFilter>('all');
  const [syncInsert, setSyncInsert] = useState(true);
  const [syncUpdate, setSyncUpdate] = useState(true);
  const [syncDelete, setSyncDelete] = useState(false);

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

  const syncProfiles = profilesQuery.data ?? [];

  const serializeCurrentProfile = () => ({
    source: { conn_id: srcConnId, database: srcDb, schema: srcSchema },
    target: { conn_id: dstConnId, database: dstDb, schema: dstSchema },
    tables_filter: tablesFilter,
    options: compareOpts,
    table_rules: tableRules,
    transforms,
    include_insert: syncInsert,
    include_update: syncUpdate,
    include_delete: syncDelete,
    backup_before_sync: backupBeforeSync,
    disable_fk_checks: disableFKChecks,
    post_sql: postSQL,
  });

  const applyProfilePayload = (payload: Record<string, any>) => {
    if (payload.source?.conn_id) setSrcConnId(payload.source.conn_id);
    if (typeof payload.source?.database === 'string') setSrcDb(payload.source.database);
    if (typeof payload.source?.schema === 'string') setSrcSchema(payload.source.schema);
    if (payload.target?.conn_id) setDstConnId(payload.target.conn_id);
    if (typeof payload.target?.database === 'string') setDstDb(payload.target.database);
    if (typeof payload.target?.schema === 'string') setDstSchema(payload.target.schema);
    if (typeof payload.tables_filter === 'string') setTablesFilter(payload.tables_filter);
    if (payload.options && typeof payload.options === 'object') {
      setCompareOpts({
        temporal_semantic_equal: true,
        temporal_precision: 'microsecond',
        ...payload.options,
      });
    }
    if (Array.isArray(payload.table_rules)) setTableRules(payload.table_rules);
    if (Array.isArray(payload.transforms)) setTransforms(payload.transforms);
    if (typeof payload.include_insert === 'boolean') setSyncInsert(payload.include_insert);
    if (typeof payload.include_update === 'boolean') setSyncUpdate(payload.include_update);
    if (typeof payload.include_delete === 'boolean') setSyncDelete(payload.include_delete);
    if (typeof payload.backup_before_sync === 'boolean') setBackupBeforeSync(payload.backup_before_sync);
    if (typeof payload.disable_fk_checks === 'boolean') setDisableFKChecks(payload.disable_fk_checks);
    if (typeof payload.post_sql === 'string') setPostSQL(payload.post_sql);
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

  const handleSaveProfile = async (asNew = false) => {
    const name = (profileName.trim() || window.prompt('请输入增量迁移方案名称（如：东城OA割接方案）', profileName || '增量迁移方案') || '').trim();
    if (!name) return;
    const { data, error } = await apiClient.POST('/api/v1/compare/profiles', {
      body: {
        id: asNew ? '' : activeProfileId,
        name,
        description: `${srcDb || 'source'} → ${dstDb || 'target'} (${tableRules.length} 表策略 / ${transforms.length} 列变换)`,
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
      if (typeof parsed.name === 'string') setProfileName(parsed.name);
      applyProfilePayload(parsed);
      setActiveProfileId('');
      toast.success(`已导入迁移方案 JSON：${file.name}（可点击「保存」持久化）`);
    } catch (e) {
      toast.error('导入 JSON 方案失败', extractApiError(e));
    }
  };

  const conns = connsQuery.data ?? [];

  const srcBrowse = useCatalogBrowse({
    connId: srcConnId,
    database: srcDb,
    schema: srcSchema,
    enabled: Boolean(srcConnId),
  });
  const dstBrowse = useCatalogBrowse({
    connId: dstConnId,
    database: dstDb,
    schema: dstSchema,
    enabled: Boolean(dstConnId),
  });

  useEffect(() => {
    if (!srcDb && srcBrowse.defaultDatabase) setSrcDb(srcBrowse.defaultDatabase);
    if (srcBrowse.supportsSchema && !srcSchema && srcBrowse.defaultSchema) setSrcSchema(srcBrowse.defaultSchema);
  }, [srcDb, srcSchema, srcBrowse.defaultDatabase, srcBrowse.defaultSchema, srcBrowse.supportsSchema]);

  useEffect(() => {
    if (!dstDb && dstBrowse.defaultDatabase) setDstDb(dstBrowse.defaultDatabase);
    if (dstBrowse.supportsSchema && !dstSchema && dstBrowse.defaultSchema) setDstSchema(dstBrowse.defaultSchema);
  }, [dstDb, dstSchema, dstBrowse.defaultDatabase, dstBrowse.defaultSchema, dstBrowse.supportsSchema]);

  // 初始化默认源/目标连接（若有两个以上连接，目标自动预选第二个连接，单连接则选同一连接方便跨库比对）
  useEffect(() => {
    if (conns.length === 0) return;
    if (!srcConnId) {
      const first = conns[0]!;
      setSrcConnId(first.conn_id!);
      if (!srcDb && first.database) setSrcDb(first.database);
    }
    if (!dstConnId) {
      const preferred = conns.find((c) => c.conn_id !== (srcConnId || conns[0]!.conn_id)) ?? conns[0]!;
      setDstConnId(preferred.conn_id!);
      if (!dstDb && preferred.database) setDstDb(preferred.database);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [conns]);

  const handleSwapEndpoints = () => {
    setSrcConnId(dstConnId);
    setDstConnId(srcConnId);
    setSrcDb(dstDb);
    setDstDb(srcDb);
    setSrcSchema(dstSchema);
    setDstSchema(srcSchema);
    toast.info('已互换源端与目标端方向');
  };

  const parsedTables = useMemo(
    () =>
      tablesFilter
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean),
    [tablesFilter],
  );

  // ---- 执行第 1 步：结构比对 ----
  const handleRunSchemaCompare = async () => {
    if (!srcConnId || !dstConnId) {
      toast.warning('请先选择源连接与目标连接');
      return;
    }
    setSchemaBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/schema', {
        body: {
          source: { conn_id: srcConnId, database: srcDb || undefined, schema: srcSchema || undefined },
          target: { conn_id: dstConnId, database: dstDb || undefined, schema: dstSchema || undefined },
          tables: parsedTables.length > 0 ? parsedTables : undefined,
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

  const allCheckedStatements = useMemo(
    () => checkedSchemaItems.flatMap((i) => i.statements),
    [checkedSchemaItems],
  );

  const hasDestructiveChecked = useMemo(
    () => checkedSchemaItems.some((i) => i.risk === 'destructive'),
    [checkedSchemaItems],
  );

  const handleSendSchemaSQLToEditor = () => {
    if (allCheckedStatements.length === 0) {
      toast.warning('请先勾选至少一项含同步 DDL 的差异对象');
      return;
    }
    const script = allCheckedStatements.map((s) => `${s};`).join('\n\n');
    const dstConn = conns.find((c) => c.conn_id === dstConnId);
    if (dstConn) {
      openNewQueryTab(dstConn, dstDb || dstConn.database || '', dstSchema, script);
      toast.success(`已发送 ${allCheckedStatements.length} 条同步 DDL 到目标库查询页签`);
    } else {
      openTextOutputTab('结构同步 DDL.sql', script, 'sql');
    }
  };

  const handleApplySchemaSync = async () => {
    if (allCheckedStatements.length === 0) {
      toast.warning('请先勾选至少一项差异对象');
      return;
    }
    const ok = await confirmAction({
      title: hasDestructiveChecked ? '高危结构同步确认（含删除操作）' : '确认应用结构同步 DDL',
      message: `即将向目标库顺序执行 ${allCheckedStatements.length} 条 DDL 语句（涉及 ${checkedSchemaItems.length} 个对象）。${
        hasDestructiveChecked ? '\n⚠ 警告：勾选列表包含 DROP TABLE / 删除列等不可逆破坏性操作，请确认已做好 .dbbak 备份！' : ''
      }`,
      confirmText: hasDestructiveChecked ? '我已备份，确认执行' : '确认应用同步',
      danger: hasDestructiveChecked,
    });
    if (!ok) return;

    setApplyBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/schema/apply', {
        body: {
          target: { conn_id: dstConnId, database: dstDb || undefined, schema: dstSchema || undefined },
          statements: allCheckedStatements,
          stop_on_error: true,
        },
      });
      if (error || !data) {
        toast.error('应用结构同步失败', extractApiError(error));
        return;
      }
      if (data.failed_count > 0) {
        toast.warning(
          `部分同步完成：成功 ${data.executed_count} 条，失败 ${data.failed_count} 条`,
          data.errors[0],
        );
      } else {
        toast.success(`结构同步成功：已执行 ${data.executed_count} 条 DDL（耗时 ${data.duration_ms}ms）`);
      }
      bumpCatalogRefresh();
      // 自动重跑一次比对确认收敛状态
      await handleRunSchemaCompare();
    } finally {
      setApplyBusy(false);
    }
  };

  // ---- 执行第 1 步：数据流式比对 ----
  const handleRunDataCompare = async () => {
    if (!srcConnId || !dstConnId) {
      toast.warning('请先选择源连接与目标连接');
      return;
    }
    setDataBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data', {
        body: {
          source: { conn_id: srcConnId, database: srcDb || undefined, schema: srcSchema || undefined },
          target: { conn_id: dstConnId, database: dstDb || undefined, schema: dstSchema || undefined },
          tables: parsedTables.length > 0 ? parsedTables : undefined,
          max_diff_rows: maxDiffRows,
          options: compareOpts,
          table_rules: tableRules.length > 0 ? tableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
        },
      });
      if (error || !data) {
        toast.error('数据比对失败', extractApiError(error));
        return;
      }
      setDataReport(data);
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
    } finally {
      setDataBusy(false);
    }
  };

  const currentDataTable: DataTableDiff | null = useMemo(() => {
    if (!dataReport || !activeDataTable) return null;
    return dataReport.tables.find((t) => t.table === activeDataTable) ?? null;
  }, [dataReport, activeDataTable]);

  const filteredDataRows = useMemo(() => {
    if (!currentDataTable) return [];
    if (rowFilter === 'all') return currentDataTable.diffs;
    return currentDataTable.diffs.filter((d) => d.kind === rowFilter);
  }, [currentDataTable, rowFilter]);

  const checkedDataTableNames = useMemo(
    () => Object.entries(selectedDataTables).filter(([, v]) => v).map(([k]) => k),
    [selectedDataTables],
  );

  const handleExportDiffReview = async (format: 'xlsx' | 'csv') => {
    if (!srcConnId || !dstConnId) {
      toast.warning('请先选择源连接与目标连接');
      return;
    }
    setDataSyncBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/export-diff', {
        body: {
          source: { conn_id: srcConnId, database: srcDb || undefined, schema: srcSchema || undefined },
          target: { conn_id: dstConnId, database: dstDb || undefined, schema: dstSchema || undefined },
          tables: checkedDataTableNames.length > 0 ? checkedDataTableNames : parsedTables.length > 0 ? parsedTables : undefined,
          options: compareOpts,
          table_rules: tableRules.length > 0 ? tableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
          format,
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

  const handlePreviewDataDML = async () => {
    if (checkedDataTableNames.length === 0) {
      toast.warning('请先在左侧勾选至少一张要同步的表');
      return;
    }
    const hasTableRuleAction = tableRules.some((r) => r.sync_mode && r.sync_mode !== 'skip');
    if (!syncInsert && !syncUpdate && !syncDelete && !hasTableRuleAction) {
      toast.warning('请至少勾选一种同步动作（新增 / 变更 / 删除）或配置逐表策略');
      return;
    }
    setDataSyncBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/preview-sql', {
        body: {
          source: { conn_id: srcConnId, database: srcDb || undefined, schema: srcSchema || undefined },
          target: { conn_id: dstConnId, database: dstDb || undefined, schema: dstSchema || undefined },
          tables: checkedDataTableNames,
          include_insert: syncInsert,
          include_update: syncUpdate,
          include_delete: syncDelete,
          max_preview_sql: 1500,
          options: compareOpts,
          table_rules: tableRules.length > 0 ? tableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
        },
      });
      if (error || !data) {
        toast.error('生成数据同步脚本失败', extractApiError(error));
        return;
      }
      if (data.statements.length === 0) {
        toast.info('当前勾选范围下没有需要同步的数据行');
        return;
      }
      const header = `-- 数据同步 DML 预览（共 ${data.total_count} 条${data.truncated ? `，当前仅展示前 ${data.statements.length} 条；大数据量请直接点击「启动后台流式同步」` : ''}）\n\n`;
      const script = header + data.statements.map((s) => `${s};`).join('\n');
      const dstConn = conns.find((c) => c.conn_id === dstConnId);
      if (dstConn) {
        openNewQueryTab(dstConn, dstDb || dstConn.database || '', dstSchema, script);
      } else {
        openTextOutputTab('数据同步 DML.sql', script, 'sql');
      }
      toast.success(`已生成 ${data.statements.length} 条同步 DML 到新查询页签`);
    } finally {
      setDataSyncBusy(false);
    }
  };

  const handleStartDataSyncJob = async () => {
    if (checkedDataTableNames.length === 0) {
      toast.warning('请先在左侧勾选至少一张要同步的表');
      return;
    }
    const hasTableRuleAction = tableRules.some((r) => r.sync_mode && r.sync_mode !== 'skip');
    if (!syncInsert && !syncUpdate && !syncDelete && !hasTableRuleAction) {
      toast.warning('请至少勾选一种同步动作（新增 / 变更 / 删除）或配置逐表策略');
      return;
    }
    const hasFullSyncRule = tableRules.some(
      (r) => r.sync_mode === 'full_sync' && checkedDataTableNames.some((t) => t.toLowerCase() === r.table.toLowerCase()),
    );
    const hasDangerDelete = syncDelete || hasFullSyncRule;
    const ok = await confirmAction({
      title: hasDangerDelete ? '高危数据同步确认（包含 DELETE 删除目标独有行）' : '确认启动后台流式增量同步',
      message: `即将按外键拓扑顺序将源库数据增量同步至目标库（共 ${checkedDataTableNames.length} 张表）：\n• 全局动作：${[
        syncInsert && 'INSERT 新增',
        syncUpdate && 'UPDATE 变更',
        syncDelete ? 'DELETE 删除目标多余行' : '目标独有行默认保留不删除',
      ]
        .filter(Boolean)
        .join(' + ')}\n• 逐表覆盖：${tableRules.length} 张 · 列变换：${transforms.length} 条${
        backupBeforeSync ? '\n• 保护措施：同步前自动 .dbbak 备份目标涉及表' : ''
      }${postSQL.trim() ? '\n• 后置钩子：同步结束后执行自定义后置 SQL' : ''}`,
      confirmText: '启动后台同步任务',
      danger: hasDangerDelete,
    });
    if (!ok) return;

    setDataSyncBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/data/apply', {
        body: {
          source: { conn_id: srcConnId, database: srcDb || undefined, schema: srcSchema || undefined },
          target: { conn_id: dstConnId, database: dstDb || undefined, schema: dstSchema || undefined },
          tables: checkedDataTableNames,
          include_insert: syncInsert,
          include_update: syncUpdate,
          include_delete: syncDelete,
          options: compareOpts,
          table_rules: tableRules.length > 0 ? tableRules : undefined,
          transforms: transforms.length > 0 ? transforms : undefined,
          backup_before_sync: backupBeforeSync,
          disable_fk_checks: disableFKChecks,
          post_sql: postSQL.trim() || undefined,
        },
      });
      if (error || !data) {
        toast.error('提交后台数据同步任务失败', extractApiError(error));
        return;
      }
      useJobStore.getState().upsertJob(data);
      setJobDrawerOpen(true);
      toast.info('已提交后台流式数据同步任务至 Job Center');
    } finally {
      setDataSyncBusy(false);
    }
  };

  return (
    <div className="h-full flex flex-col overflow-hidden bg-[var(--bg-canvas)] text-xs">
      {/* 顶部模式切换 + 源/目标双端配置条 */}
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
                数据比对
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
                单表差异预览上限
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
            <ComboInput
              value={tablesFilter}
              onChange={setTablesFilter}
              options={srcBrowse.tables
                .filter((t) => t.kind === 'table')
                .map((t) => ({ value: t.name, sublabel: t.comment || undefined }))}
              loading={srcBrowse.isFetching}
              placeholder="指定表名（下拉或逗号分隔，留空全库）"
              className="w-64"
              inputClassName="py-1 text-[11px]"
            />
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
          </div>
        </div>

        {/* 源端 <-> 目标端连接选择条 */}
        <div className="grid grid-cols-[1fr_auto_1fr] gap-2 items-center">
          <div className="flex items-center gap-1.5 p-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
            <span className="px-1.5 py-0.5 rounded bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] font-semibold text-[10px] shrink-0">
              源 Source
            </span>
            <select
              aria-label="源连接"
              value={srcConnId}
              onChange={(e) => {
                setSrcConnId(e.target.value);
                setSrcDb('');
                setSrcSchema('');
              }}
              className="flex-1 min-w-0 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
            >
              {conns.map((c) => (
                <option key={c.conn_id} value={c.conn_id}>
                  {c.name} ({c.driver})
                </option>
              ))}
            </select>
            <ComboInput
              value={srcDb}
              onChange={(v) => {
                setSrcDb(v);
                setSrcSchema('');
              }}
              options={srcBrowse.databases.map((d) => ({ value: d.name }))}
              loading={srcBrowse.isFetching}
              placeholder="源库名"
              className="w-36"
              inputClassName="py-1"
            />
            <ComboInput
              value={srcSchema}
              onChange={setSrcSchema}
              options={srcBrowse.schemas.map((s) => ({ value: s.name }))}
              disabled={!srcBrowse.supportsSchema && srcBrowse.schemas.length === 0}
              loading={srcBrowse.isFetching}
              placeholder="模式"
              className="w-24"
              inputClassName="py-1"
            />
          </div>

          <button
            type="button"
            onClick={handleSwapEndpoints}
            className="p-1.5 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
            title="一键互换源端与目标端（双向比对）"
          >
            <ArrowLeftRight className="w-4 h-4" />
          </button>

          <div className="flex items-center gap-1.5 p-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
            <span className="px-1.5 py-0.5 rounded bg-[var(--accent-success)]/18 text-[var(--accent-success)] font-semibold text-[10px] shrink-0">
              目标 Target
            </span>
            <select
              aria-label="目标连接"
              value={dstConnId}
              onChange={(e) => {
                setDstConnId(e.target.value);
                setDstDb('');
                setDstSchema('');
              }}
              className="flex-1 min-w-0 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
            >
              {conns.map((c) => (
                <option key={c.conn_id} value={c.conn_id}>
                  {c.name} ({c.driver})
                </option>
              ))}
            </select>
            <ComboInput
              value={dstDb}
              onChange={(v) => {
                setDstDb(v);
                setDstSchema('');
              }}
              options={dstBrowse.databases.map((d) => ({ value: d.name }))}
              loading={dstBrowse.isFetching}
              placeholder="目标库名"
              className="w-36"
              inputClassName="py-1"
            />
            <ComboInput
              value={dstSchema}
              onChange={setDstSchema}
              options={dstBrowse.schemas.map((s) => ({ value: s.name }))}
              disabled={!dstBrowse.supportsSchema && dstBrowse.schemas.length === 0}
              loading={dstBrowse.isFetching}
              placeholder="模式"
              className="w-24"
              inputClassName="py-1"
            />
          </div>
        </div>

        {/* 生产增量迁移与并行割接工具条（数据比对模式专属） */}
        {mode === 'data' && (
          <div className="flex flex-wrap items-center justify-between gap-2 pt-1 border-t border-[var(--border-subtle)]/70 text-[11px]">
            {/* 左侧：可复用增量迁移方案预设 */}
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[var(--text-muted)]">迁移方案:</span>
              <select
                aria-label="选择已保存增量迁移方案"
                value={activeProfileId}
                onChange={(e) => handleLoadProfile(e.target.value)}
                className="max-w-[170px] px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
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
                onClick={() => void handleSaveProfile(false)}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="保存或更新当前增量迁移方案到加密配置库"
              >
                <Save className="w-3 h-3 text-[var(--accent-primary)]" /> 保存
              </button>
              <button
                type="button"
                onClick={handleExportProfileJSON}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="导出当前迁移方案为 JSON 文件"
              >
                <FolderDown className="w-3 h-3" /> 导出
              </button>
              <button
                type="button"
                onClick={() => profileFileInputRef.current?.click()}
                className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                title="从 JSON 文件导入增量迁移方案"
              >
                <FolderUp className="w-3 h-3" /> 导入
              </button>
              <input
                ref={profileFileInputRef}
                type="file"
                accept=".json"
                className="hidden"
                onChange={(e) => {
                  void handleImportProfileJSON(e.target.files?.[0] ?? null);
                  e.target.value = '';
                }}
              />
              {activeProfileId && (
                <button
                  type="button"
                  onClick={() => void handleDeleteProfile()}
                  className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                  title="删除当前方案"
                >
                  <Trash2 className="w-3 h-3" />
                </button>
              )}
            </div>

            {/* 右侧：异构语义宽松比对开关 + 逐表策略抽屉入口 */}
            <div className="flex flex-wrap items-center gap-2.5 text-[var(--text-secondary)]">
              <label className="inline-flex items-center gap-1 cursor-pointer" title="将 MSSQL datetimeoffset(7)+08:00 与 PG/Kingbase timestamptz(6) UTC 解析为同一时间瞬间">
                <input
                  type="checkbox"
                  checked={compareOpts.temporal_semantic_equal !== false}
                  onChange={(e) =>
                    setCompareOpts((prev) => ({ ...prev, temporal_semantic_equal: e.target.checked }))
                  }
                />
                <span>时间语义等价</span>
              </label>
              {compareOpts.temporal_semantic_equal !== false && (
                <select
                  aria-label="时间比对精度"
                  value={compareOpts.temporal_precision || 'microsecond'}
                  onChange={(e) =>
                    setCompareOpts((prev) => ({
                      ...prev,
                      temporal_precision: e.target.value as CompareOptions['temporal_precision'],
                    }))
                  }
                  className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
                >
                  <option value="microsecond">微秒(6位)</option>
                  <option value="millisecond">毫秒(3位)</option>
                  <option value="second">秒级</option>
                  <option value="exact">纳秒精确</option>
                </select>
              )}
              <label className="inline-flex items-center gap-1 cursor-pointer" title="Kingbase Oracle 模式 / Oracle / DM8 空串与 NULL 视为相同">
                <input
                  type="checkbox"
                  checked={Boolean(compareOpts.treat_empty_as_null)}
                  onChange={(e) =>
                    setCompareOpts((prev) => ({ ...prev, treat_empty_as_null: e.target.checked }))
                  }
                />
                <span>空串=NULL</span>
              </label>
              <label className="inline-flex items-center gap-1 cursor-pointer" title="忽略 Windows CRLF 与 Linux LF 换行符差异">
                <input
                  type="checkbox"
                  checked={Boolean(compareOpts.normalize_line_endings)}
                  onChange={(e) =>
                    setCompareOpts((prev) => ({ ...prev, normalize_line_endings: e.target.checked }))
                  }
                />
                <span>忽略换行符</span>
              </label>
              <button
                type="button"
                onClick={() => setConfigOpen(true)}
                className={`inline-flex items-center gap-1 px-2.5 py-0.5 rounded border cursor-pointer ${
                  tableRules.length > 0 || transforms.length > 0 || backupBeforeSync || postSQL.trim()
                    ? 'border-[var(--accent-primary)]/60 bg-[var(--accent-primary)]/12 text-[var(--accent-primary)] font-medium'
                    : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)]'
                }`}
              >
                <SlidersHorizontal className="w-3 h-3" />
                逐表策略 / 列变换 / 割接保护
                {(tableRules.length > 0 || transforms.length > 0 || backupBeforeSync) && (
                  <span className="text-[10px] font-mono-code">
                    ({tableRules.length}表·{transforms.length}变换{backupBeforeSync ? '·备份' : ''})
                  </span>
                )}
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
                两步制安全工作流：第 1 步只读拉取双端目录并自动完成异构方言映射与风险分级；第 2 步审核勾选同步 DDL 后一键应用。
              </div>
            </div>
          ) : (
            <>
              {/* 结构汇总 + 筛选栏 */}
              <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="font-medium">
                    {schemaReport.source_dialect} → {schemaReport.target_dialect}
                  </span>
                  {schemaReport.heterogeneous && (
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.2 rounded bg-purple-500/18 text-purple-300">
                      <Sparkles className="w-3 h-3" /> 异构映射
                    </span>
                  )}
                  <span className="text-emerald-400">新建 {schemaReport.summary.create}</span>
                  <span className="text-amber-400">修改 {schemaReport.summary.alter}</span>
                  <span className="text-red-400">删除 {schemaReport.summary.drop}</span>
                  <span className="text-[var(--text-muted)]">一致 {schemaReport.summary.identical}</span>
                  <span className="text-[var(--text-muted)]">· {schemaReport.duration_ms}ms</span>
                </div>

                <div className="flex items-center gap-1.5">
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

                  <button
                    type="button"
                    onClick={() => {
                      const next: Record<string, boolean> = {};
                      for (const it of schemaReport.items) {
                        if (it.action !== 'identical' && it.risk !== 'destructive' && it.statements.length > 0) {
                          next[it.id] = true;
                        }
                      }
                      setSelectedSchemaIds(next);
                    }}
                    className="ml-2 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    全选安全项
                  </button>
                  <button
                    type="button"
                    onClick={() => setSelectedSchemaIds({})}
                    className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    清空
                  </button>
                </div>
              </div>

              {/* 左右分栏：对象勾选列表 + 详细变更与 DDL 预览 */}
              <div className="flex-1 min-h-0 flex overflow-hidden">
                <div className="w-[340px] shrink-0 border-r border-[var(--border-subtle)] overflow-y-auto p-1.5 space-y-1 bg-[var(--bg-surface)]">
                  {filteredSchemaItems.length === 0 ? (
                    <div className="py-10 text-center text-[var(--text-muted)]">
                      <CheckCircle2 className="w-6 h-6 mx-auto mb-1 text-[var(--accent-success)]" />
                      当前筛选条件下无结构差异
                    </div>
                  ) : (
                    filteredSchemaItems.map((item) => {
                      const active = item.id === activeSchemaId;
                      const checked = Boolean(selectedSchemaIds[item.id]);
                      const canSelect = item.action !== 'identical' && item.statements.length > 0;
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

              {/* 结构同步底部执行栏 */}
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

      {/* ================== 模式二：数据流式归并比对主体 ================== */}
      {mode === 'data' && (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          {!dataReport ? (
            <div className="flex-1 flex flex-col items-center justify-center text-[var(--text-muted)] gap-2 p-6">
              <Database className="w-10 h-10 opacity-40" />
              <div className="text-sm font-medium text-[var(--text-secondary)]">选择源库与目标库后，点击「开始数据比对」</div>
              <div className="text-xs max-w-md text-center">
                采用主键有序流式二路归并引擎（O(1) 窗口内存），支持单元格级差异红绿高亮、外键拓扑序 DML 预览与 Job Center 后台流式同步。
              </div>
            </div>
          ) : (
            <>
              <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
                <div className="flex items-center gap-3">
                  <span className="font-medium">
                    {dataReport.source_dialect} → {dataReport.target_dialect}
                  </span>
                  <span className="text-emerald-400 font-mono-code">+{dataReport.total_insert} 新增</span>
                  <span className="text-amber-400 font-mono-code">~{dataReport.total_update} 变更</span>
                  <span className="text-sky-400 font-mono-code">
                    {dataReport.total_delete} 目标独有({syncDelete ? '将删除' : '默认保留'})
                  </span>
                  <span className="text-[var(--text-muted)]">· {dataReport.duration_ms}ms</span>
                </div>

                <div className="flex items-center gap-1.5">
                  {(
                    [
                      ['all', '全部差异'],
                      ['insert', '仅新增'],
                      ['update', '仅变更'],
                      ['delete', '仅目标独有(默认保留)'],
                    ] as const
                  ).map(([id, label]) => (
                    <button
                      key={id}
                      type="button"
                      onClick={() => setRowFilter(id)}
                      className={`px-2 py-0.5 rounded cursor-pointer ${
                        rowFilter === id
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
                {/* 左侧表汇总勾选栏 */}
                <div className="w-[310px] shrink-0 border-r border-[var(--border-subtle)] overflow-y-auto p-1.5 space-y-1 bg-[var(--bg-surface)]">
                  {dataReport.tables.length === 0 ? (
                    <div className="py-10 text-center text-[var(--text-muted)]">未发现双端同名公共表</div>
                  ) : (
                    dataReport.tables.map((tb) => {
                      const active = tb.table === activeDataTable;
                      const skipped = Boolean(tb.skipped_reason);
                      const hasDiff = tb.insert_count > 0 || tb.update_count > 0 || tb.delete_count > 0;
                      return (
                        <div
                          key={tb.table}
                          onClick={() => setActiveDataTable(tb.table)}
                          className={`flex items-start gap-2 px-2 py-1.5 rounded-md cursor-pointer border ${
                            active
                              ? 'bg-[var(--bg-active)] border-[var(--accent-primary)]/60'
                              : 'border-transparent hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          <input
                            type="checkbox"
                            className="mt-0.5"
                            disabled={skipped || !hasDiff}
                            checked={Boolean(selectedDataTables[tb.table])}
                            onClick={(e) => e.stopPropagation()}
                            onChange={(e) =>
                              setSelectedDataTables((prev) => ({ ...prev, [tb.table]: e.target.checked }))
                            }
                          />
                          <div className="min-w-0 flex-1 space-y-0.5">
                            <div className="flex items-center justify-between gap-1">
                              <span className="font-mono-code font-medium truncate">{tb.table}</span>
                              <div className="flex items-center gap-1 shrink-0">
                                {tb.sync_mode && (
                                  <span className="px-1 rounded text-[9px] bg-[var(--bg-elevated)] text-[var(--accent-primary)] border border-[var(--border-subtle)]">
                                    {tb.sync_mode}
                                  </span>
                                )}
                                {!skipped && !hasDiff && (
                                  <span className="text-[10px] text-[var(--accent-success)]">一致</span>
                                )}
                              </div>
                            </div>
                            {skipped ? (
                              <div className="text-[10px] text-[var(--accent-warning)]">{tb.skipped_reason}</div>
                            ) : (
                              <div className="flex items-center gap-2 font-mono-code text-[10px]">
                                <span className="text-emerald-400">+{tb.insert_count}</span>
                                <span className="text-amber-400">~{tb.update_count}</span>
                                <span className="text-sky-400" title="仅目标库存在的并行期新数据（默认保留不删除）">
                                  保留{tb.delete_count}
                                </span>
                                <span className="text-[var(--text-muted)]">={tb.identical_rows}</span>
                              </div>
                            )}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>

                {/* 右侧单元格级红绿差异网格 */}
                <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
                  {!currentDataTable ? (
                    <div className="flex-1 flex items-center justify-center text-[var(--text-muted)]">
                      选择左侧表查看逐行与逐字段差异明细
                    </div>
                  ) : currentDataTable.skipped_reason ? (
                    <div className="p-6 text-center text-[var(--accent-warning)] space-y-2">
                      <AlertTriangle className="w-7 h-7 mx-auto" />
                      <div className="font-medium">表 {currentDataTable.table} 已跳过数据比对</div>
                      <div className="text-[11px]">{currentDataTable.skipped_reason}</div>
                    </div>
                  ) : filteredDataRows.length === 0 ? (
                    <div className="flex-1 flex flex-col items-center justify-center text-[var(--text-muted)] gap-1">
                      <CheckCircle2 className="w-7 h-7 text-[var(--accent-success)]" />
                      <div>表 {currentDataTable.table} 在当前筛选下无差异行（一致 {currentDataTable.identical_rows} 行）</div>
                    </div>
                  ) : (
                    <div className="flex-1 overflow-auto">
                      {currentDataTable.truncated && (
                        <div className="px-3 py-1 bg-amber-500/12 border-b border-amber-500/30 text-[11px] text-[var(--accent-warning)]">
                          差异行超过预览上限 {maxDiffRows} 行，仅展示前 {currentDataTable.diffs.length} 行；点击下方「启动后台流式同步」将全量完整同步无截断。
                        </div>
                      )}
                      <table className="w-full border-collapse text-[11px] font-mono-code">
                        <thead className="sticky top-0 z-10 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)]">
                          <tr>
                            <th className="px-2 py-1.5 text-left w-16 border-r border-[var(--border-subtle)]">类型</th>
                            {currentDataTable.common_columns.map((col) => {
                              const isPK = currentDataTable.primary_key.some(
                                (pk) => pk.toLowerCase() === col.toLowerCase(),
                              );
                              return (
                                <th
                                  key={col}
                                  className="px-2 py-1.5 text-left border-r border-[var(--border-subtle)] whitespace-nowrap"
                                >
                                  {isPK ? `🔑 ${col}` : col}
                                </th>
                              );
                            })}
                          </tr>
                        </thead>
                        <tbody>
                          {filteredDataRows.map((row: DataRowDiff, rIdx: number) => {
                            const changedSet = new Set(row.changed_columns);
                            const rowBg =
                              row.kind === 'insert'
                                ? 'bg-emerald-500/8'
                                : row.kind === 'delete'
                                  ? 'bg-red-500/8'
                                  : 'bg-amber-500/6';
                            return (
                              <tr
                                key={rIdx}
                                className={`border-b border-[var(--border-subtle)]/70 ${rowBg}`}
                                title={row.preview_sql || ''}
                              >
                                <td className="px-2 py-1 border-r border-[var(--border-subtle)] font-sans">
                                  <span
                                    className={`px-1.5 py-0.2 rounded text-[10px] font-semibold ${
                                      row.kind === 'insert'
                                        ? 'bg-emerald-500/20 text-emerald-400'
                                        : row.kind === 'delete'
                                          ? syncDelete
                                            ? 'bg-red-500/20 text-red-400'
                                            : 'bg-sky-500/20 text-sky-400'
                                          : 'bg-amber-500/20 text-amber-400'
                                    }`}
                                  >
                                    {row.kind === 'insert'
                                      ? '+新增'
                                      : row.kind === 'delete'
                                        ? syncDelete
                                          ? '-待删'
                                          : '目标保留'
                                        : '~变更'}
                                  </span>
                                </td>
                                {currentDataTable.common_columns.map((col, cIdx) => {
                                  const sVal = row.source_row ? formatCellText(row.source_row[cIdx]) : '';
                                  const dVal = row.target_row ? formatCellText(row.target_row[cIdx]) : '';
                                  if (row.kind === 'insert') {
                                    return (
                                      <td
                                        key={col}
                                        className="px-2 py-1 border-r border-[var(--border-subtle)] text-emerald-300 max-w-[260px] truncate"
                                      >
                                        {sVal}
                                      </td>
                                    );
                                  }
                                  if (row.kind === 'delete') {
                                    return (
                                      <td
                                        key={col}
                                        className="px-2 py-1 border-r border-[var(--border-subtle)] text-red-300 line-through max-w-[260px] truncate"
                                      >
                                        {dVal}
                                      </td>
                                    );
                                  }
                                  const isChanged = changedSet.has(col);
                                  return (
                                    <td
                                      key={col}
                                      className={`px-2 py-1 border-r border-[var(--border-subtle)] max-w-[300px] truncate ${
                                        isChanged
                                          ? 'bg-amber-500/22 text-[var(--text-primary)] font-semibold'
                                          : 'text-[var(--text-muted)]'
                                      }`}
                                    >
                                      {isChanged ? (
                                        <span>
                                          <span className="text-red-300 line-through mr-1">{dVal}</span>
                                          <span className="text-[var(--text-muted)] mr-1">→</span>
                                          <span className="text-emerald-300">{sVal}</span>
                                        </span>
                                      ) : (
                                        sVal
                                      )}
                                    </td>
                                  );
                                })}
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </div>

              {/* 数据同步底部执行栏 */}
              <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-t border-[var(--border-subtle)] bg-[var(--bg-surface)]">
                <div className="flex items-center gap-3 text-[11px]">
                  <span className="text-[var(--text-secondary)]">
                    已选 <strong>{checkedDataTableNames.length}</strong> 张表
                  </span>
                  <label className="inline-flex items-center gap-1 cursor-pointer text-emerald-400">
                    <input type="checkbox" checked={syncInsert} onChange={(e) => setSyncInsert(e.target.checked)} />
                    同步新增 (INSERT)
                  </label>
                  <label className="inline-flex items-center gap-1 cursor-pointer text-amber-400">
                    <input type="checkbox" checked={syncUpdate} onChange={(e) => setSyncUpdate(e.target.checked)} />
                    同步变更 (UPDATE)
                  </label>
                  <label className="inline-flex items-center gap-1 cursor-pointer text-red-400" title="默认不勾选以保护目标库并行期新增数据">
                    <input type="checkbox" checked={syncDelete} onChange={(e) => setSyncDelete(e.target.checked)} />
                    删除目标独有行 (高危)
                  </label>
                  <label className="inline-flex items-center gap-1 cursor-pointer text-[var(--text-secondary)]">
                    <input
                      type="checkbox"
                      checked={backupBeforeSync}
                      onChange={(e) => setBackupBeforeSync(e.target.checked)}
                    />
                    <Archive className="w-3 h-3 text-[var(--accent-primary)]" />
                    同步前自动备份 (.dbbak)
                  </label>
                </div>

                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    disabled={dataSyncBusy}
                    onClick={() => void handleExportDiffReview('xlsx')}
                    className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
                    title="导出全量差异与冲突明细 Excel 复核表供割接前人工审查"
                  >
                    <Download className="w-3.5 h-3.5 text-emerald-400" />
                    导出差异复核 (XLSX)
                  </button>
                  <button
                    type="button"
                    disabled={checkedDataTableNames.length === 0 || dataSyncBusy}
                    onClick={() => void handlePreviewDataDML()}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
                  >
                    <FileCode2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                    预览同步 DML
                  </button>
                  <button
                    type="button"
                    disabled={checkedDataTableNames.length === 0 || dataSyncBusy}
                    onClick={() => void handleStartDataSyncJob()}
                    className={`inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded text-white font-medium cursor-pointer disabled:opacity-40 ${
                      syncDelete ? 'bg-[var(--accent-danger)] hover:opacity-90' : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
                    }`}
                  >
                    {dataSyncBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Play className="w-3.5 h-3.5 fill-current" />}
                    启动后台流式同步
                  </button>
                </div>
              </div>
            </>
          )}
        </div>
      )}

      <SyncConfigDrawer
        open={configOpen}
        onOpenChange={setConfigOpen}
        availableTables={srcBrowse.tables.filter((t) => t.kind === 'table').map((t) => t.name)}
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
