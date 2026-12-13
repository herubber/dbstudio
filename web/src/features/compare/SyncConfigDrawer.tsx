import { useEffect, useMemo, useRef, useState } from 'react';
import {
  Archive,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Clock,
  Code2,
  FolderDown,
  FolderUp,
  KeyRound,
  Layers,
  Loader2,
  Play,
  Plus,
  RefreshCw,
  Search,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Trash2,
  Wand2,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type ColumnTransformRule,
  type CompareOptions,
  type CompareTableMeta,
  type EndpointRef,
  type InspectCompareTablesResult,
  type TableSyncRule,
  type ValidateWhereItemResult,
} from '@/shared/api/types';
import { ColumnTagPicker } from '@/shared/ui/ColumnTagPicker';
import { FloatingPopover } from '@/shared/ui/FloatingPopover';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { TransformRulesEditor } from '@/shared/ui/TransformRulesEditor';
import { downloadTextFile } from '@/features/result-grid/cellFormat';
import {
  autoQuoteWhereColumns,
  extractReferencedColumnsFromWhere,
  quoteIdentForDialect,
} from './dialectWhereUtils';
import { TemporalRulesPanel } from './TemporalRulesPanel';
import { WhereInputAssist } from './WhereInputAssist';

/** 业界通用 ORM / 数据库迁移框架元数据表（纯通用，不耦合任何具体业务） */
const FRAMEWORK_MIGRATION_TABLES = new Set([
  '__efmigrationshistory',
  'flyway_schema_history',
  'schema_migrations',
  'ar_internal_metadata',
  'alembic_version',
  'databasechangelog',
  'databasechangeloglock',
  'django_migrations',
  'knex_migrations',
  'knex_migrations_lock',
  'typeorm_migrations',
  '_prisma_migrations',
  'goose_db_version',
  'migrations',
]);

interface BatchOpSummary {
  action: string;
  appliedCount: number;
  skipped: Array<{ table: string; reason: string }>;
}

interface SyncConfigDrawerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  availableTables: string[];
  /** 可选：打开抽屉时自动过滤聚焦到指定表 */
  focusTable?: string;
  /** 可选：打开抽屉时默认定位的子页签 */
  initialTab?: 'tables' | 'semantics' | 'transforms' | 'cutover';
  /** 源/目标端点（用于批量自省列元数据与 WHERE 真库 0 行预检） */
  sourceEndpoint: EndpointRef;
  targetEndpoint: EndpointRef;
  /** 可选：当前绑定的方案 ID 与水位线（用于预检 {{last_sync_at}}） */
  activeProfileId?: string;
  activeWatermarkMs?: number;
  /** 外部共享或按需拉取的双端表元数据快照 */
  inspectMeta?: InspectCompareTablesResult | null;
  inspectLoading?: boolean;
  onRefreshInspect?: () => void;
  options: CompareOptions;
  onOptionsChange: (next: CompareOptions) => void;
  tableRules: TableSyncRule[];
  onTableRulesChange: (next: TableSyncRule[]) => void;
  transforms: ColumnTransformRule[];
  onTransformsChange: (next: ColumnTransformRule[]) => void;
  backupBeforeSync: boolean;
  onBackupBeforeSyncChange: (v: boolean) => void;
  disableFKChecks: boolean;
  onDisableFKChecksChange: (v: boolean) => void;
  postSQL: string;
  onPostSQLChange: (v: string) => void;
}

const SYNC_MODE_OPTIONS: Array<{ value: '' | NonNullable<TableSyncRule['sync_mode']>; label: string }> = [
  { value: '', label: '继承全局开关' },
  { value: 'insert_only', label: '仅新增 (insert_only)' },
  { value: 'upsert', label: '增+改不删 (upsert · 推荐)' },
  { value: 'skip', label: '锁定跳过 (skip)' },
  { value: 'full_sync', label: '全量增+改+删 (full_sync)' },
];

function formatCompactRows(n?: number | null): string {
  if (typeof n !== 'number' || Number.isNaN(n)) return '';
  if (n >= 100_000_000) return `${(n / 100_000_000).toFixed(1)}亿`;
  if (n >= 10_000) return `${(n / 10_000).toFixed(1)}万`;
  return String(n);
}

/**
 * 生产增量迁移与并行割接精细策略配置弹窗：
 * 1) 逐表策略矩阵：支持表名/包含字段/无主键筛选、复选框多选批量操作（智能跳过不含字段表）、
 *    忽略列/匹配键下拉多选与防呆校验、WHERE 方言引号辅助 + 可视化构造 + 真库 0 行预检、表特征徽章与通用策略预设；
 * 2) 列级值变换：共享表/列元数据实现表名与列名下拉联想；
 * 3) 割接安全护栏（前置 .dbbak 备份、临时关外键、后置 SQL 钩子）+ 抽屉内快捷导出/导入纯规则 JSON。
 */
export function SyncConfigDrawer({
  open,
  onOpenChange,
  availableTables,
  focusTable,
  initialTab,
  sourceEndpoint,
  targetEndpoint,
  activeProfileId,
  activeWatermarkMs,
  inspectMeta,
  inspectLoading = false,
  onRefreshInspect,
  options,
  onOptionsChange,
  tableRules,
  onTableRulesChange,
  transforms,
  onTransformsChange,
  backupBeforeSync,
  onBackupBeforeSyncChange,
  disableFKChecks,
  onDisableFKChecksChange,
  postSQL,
  onPostSQLChange,
}: SyncConfigDrawerProps) {
  const rulesFileInputRef = useRef<HTMLInputElement | null>(null);
  const [tab, setTab] = useState<'tables' | 'semantics' | 'transforms' | 'cutover'>('tables');
  const [tableSearch, setTableSearch] = useState('');
  const [columnFilter, setColumnFilter] = useState('');
  const [statusFilter, setStatusFilter] = useState<'all' | 'configured' | 'no_pk' | 'has_temporal'>('all');
  const [newRuleTable, setNewRuleTable] = useState('');

  // 多选批量操作状态
  const [selectedTables, setSelectedTables] = useState<Record<string, boolean>>({});
  const [batchMode, setBatchMode] = useState<'' | NonNullable<TableSyncRule['sync_mode']>>('upsert');
  const [batchSrcWhere, setBatchSrcWhere] = useState('');
  const [batchDstWhere, setBatchDstWhere] = useState('');
  const [batchIgnoreCols, setBatchIgnoreCols] = useState('');
  const [batchIgnoreAction, setBatchIgnoreAction] = useState<'append' | 'replace' | 'clear'>('append');
  const [batchSmartSkip, setBatchSmartSkip] = useState(true);
  const [batchSummary, setBatchSummary] = useState<BatchOpSummary | null>(null);
  const [batchSkipExpanded, setBatchSkipExpanded] = useState(false);

  // WHERE 真库预检状态（默认 0 行扫描；显式勾选 countMatches 才查 COUNT(*)）
  const [whereResults, setWhereResults] = useState<Record<string, ValidateWhereItemResult>>({});
  const [validatingTables, setValidatingTables] = useState<Record<string, boolean>>({});
  const [validatingAll, setValidatingAll] = useState(false);
  const [countMatches, setCountMatches] = useState(false);
  const [testSinceExpr, setTestSinceExpr] = useState('');

  // 特征徽章明细浮层状态（点击 时间×N 或 L1/L2 弹出具体时间列名与外键父表详情）
  const badgeAnchorRef = useRef<HTMLElement | null>(null);
  const [badgePopover, setBadgePopover] = useState<{
    kind: 'temporal' | 'fk';
    table: string;
    meta: CompareTableMeta;
  } | null>(null);

  useEffect(() => {
    if (open) {
      if (initialTab) setTab(initialTab);
      else if (focusTable) setTab('tables');
      if (focusTable) setTableSearch(focusTable);
    } else {
      setTableSearch('');
      setColumnFilter('');
      setBatchSummary(null);
      setBatchSkipExpanded(false);
    }
  }, [open, focusTable, initialTab]);

  // 按小写表名建立元数据与规则索引
  const metaMap = useMemo(() => {
    const m = new Map<string, CompareTableMeta>();
    for (const tb of inspectMeta?.tables ?? []) {
      m.set(tb.table.toLowerCase(), tb);
    }
    return m;
  }, [inspectMeta]);

  const ruleMap = useMemo(() => {
    const m = new Map<string, TableSyncRule>();
    for (const r of tableRules) {
      m.set(r.table.toLowerCase(), r);
    }
    return m;
  }, [tableRules]);

  // 全库高频公共列统计（用于「按包含列名筛选」与批量填写提示）
  const commonColumnCatalog = useMemo(() => {
    const freq = new Map<string, { name: string; count: number; isTemporal: boolean }>();
    for (const tb of inspectMeta?.tables ?? []) {
      for (const c of tb.columns) {
        if (c.presence !== 'common') continue;
        const low = c.name.toLowerCase();
        const prev = freq.get(low);
        if (prev) {
          prev.count++;
          if (c.is_temporal) prev.isTemporal = true;
        } else {
          freq.set(low, { name: c.name, count: 1, isTemporal: c.is_temporal });
        }
      }
    }
    return Array.from(freq.values()).sort((a, b) =>
      b.count !== a.count ? b.count - a.count : a.name.localeCompare(b.name),
    );
  }, [inspectMeta]);

  const allKnownColumnsLower = useMemo(() => {
    const set = new Set<string>();
    for (const tb of inspectMeta?.tables ?? []) {
      for (const c of tb.columns) {
        set.add(c.name.toLowerCase());
        if (c.source_name) set.add(c.source_name.toLowerCase());
        if (c.target_name) set.add(c.target_name.toLowerCase());
      }
    }
    return set;
  }, [inspectMeta]);

  // 供 TransformRulesEditor 复用的表名 -> 公共列名映射
  const columnsByTableForTransforms = useMemo(() => {
    const out: Record<string, string[]> = {};
    for (const tb of inspectMeta?.tables ?? []) {
      out[tb.table.toLowerCase()] = tb.columns
        .filter((c) => c.presence === 'common')
        .map((c) => c.name);
    }
    return out;
  }, [inspectMeta]);

  // 合并展示：已配置规则表 + 元数据表 + 源库已发现表
  const allTableNames = useMemo(() => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const r of tableRules) {
      const low = r.table.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        out.push(r.table);
      }
    }
    for (const tb of inspectMeta?.tables ?? []) {
      const low = tb.table.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        out.push(tb.table);
      }
    }
    for (const t of availableTables) {
      const low = t.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        out.push(t);
      }
    }
    return out;
  }, [tableRules, inspectMeta, availableTables]);

  const filteredTableNames = useMemo(() => {
    const q = tableSearch.trim().toLowerCase();
    const colQ = columnFilter.trim().toLowerCase();
    return allTableNames.filter((tName) => {
      const low = tName.toLowerCase();
      if (q && !low.includes(q)) return false;
      const meta = metaMap.get(low);
      const rule = ruleMap.get(low);
      if (statusFilter === 'configured' && !rule) return false;
      if (statusFilter === 'no_pk') {
        if (!meta || meta.primary_key.length > 0) return false;
      }
      if (statusFilter === 'has_temporal') {
        if (!meta || meta.temporal_columns.length === 0) return false;
      }
      if (colQ) {
        if (!meta) return false;
        const hasCol = meta.columns.some(
          (c) =>
            c.name.toLowerCase() === colQ ||
            (c.source_name && c.source_name.toLowerCase() === colQ) ||
            (c.target_name && c.target_name.toLowerCase() === colQ),
        );
        if (!hasCol) return false;
      }
      return true;
    });
  }, [allTableNames, tableSearch, columnFilter, statusFilter, metaMap, ruleMap]);

  const selectedTableList = useMemo(
    () => allTableNames.filter((t) => selectedTables[t.toLowerCase()]),
    [allTableNames, selectedTables],
  );

  const allFilteredSelected =
    filteredTableNames.length > 0 &&
    filteredTableNames.every((t) => selectedTables[t.toLowerCase()]);

  const toggleSelectAllFiltered = (checked: boolean) => {
    setSelectedTables((prev) => {
      const next = { ...prev };
      for (const t of filteredTableNames) {
        if (checked) next[t.toLowerCase()] = true;
        else delete next[t.toLowerCase()];
      }
      return next;
    });
  };

  // 单表更新（自动保持 match_keys 与 ignore_columns 互斥）
  const upsertTableRule = (tableName: string, patch: Partial<TableSyncRule>) => {
    const low = tableName.toLowerCase();
    const existing = ruleMap.get(low);
    const merged: TableSyncRule = {
      table: existing?.table ?? tableName,
      sync_mode: existing?.sync_mode ?? '',
      source_where: existing?.source_where ?? '',
      target_where: existing?.target_where ?? '',
      ignore_columns: existing?.ignore_columns ?? [],
      match_keys: existing?.match_keys ?? [],
      ...patch,
    };

    // 互斥保护：如果更新了 match_keys，自动从 ignore_columns 中移除重叠列
    if (patch.match_keys && patch.match_keys.length > 0 && (merged.ignore_columns?.length ?? 0) > 0) {
      const mkLow = new Set(patch.match_keys.map((k) => k.toLowerCase()));
      const removed: string[] = [];
      merged.ignore_columns = (merged.ignore_columns ?? []).filter((ic) => {
        if (mkLow.has(ic.toLowerCase())) {
          removed.push(ic);
          return false;
        }
        return true;
      });
      if (removed.length > 0) {
        toast.info(`已自动从忽略列中移除匹配键: ${removed.join(', ')}`);
      }
    }

    // 修改 WHERE 后清除该表旧预检结果，避免误信过期状态
    if (patch.source_where !== undefined || patch.target_where !== undefined) {
      setWhereResults((prev) => {
        if (!prev[low]) return prev;
        const next = { ...prev };
        delete next[low];
        return next;
      });
    }

    const isEmptyRule =
      !merged.sync_mode &&
      !(merged.source_where ?? '').trim() &&
      !(merged.target_where ?? '').trim() &&
      (merged.ignore_columns?.length ?? 0) === 0 &&
      (merged.match_keys?.length ?? 0) === 0;

    if (isEmptyRule) {
      onTableRulesChange(tableRules.filter((r) => r.table.toLowerCase() !== low));
      return;
    }
    if (existing) {
      onTableRulesChange(tableRules.map((r) => (r.table.toLowerCase() === low ? merged : r)));
    } else {
      onTableRulesChange([...tableRules, merged]);
    }
  };

  // ---- 批量操作应用引擎（带智能跳过不含字段的表） ----
  const applyBatchMutator = (
    actionLabel: string,
    mutate: (
      tableName: string,
      cur: TableSyncRule,
      meta: CompareTableMeta | undefined,
    ) => { next?: TableSyncRule; skipReason?: string },
  ) => {
    if (selectedTableList.length === 0) {
      toast.warning('请先勾选至少一张表');
      return;
    }
    const nextMap = new Map<string, TableSyncRule>();
    for (const r of tableRules) {
      nextMap.set(r.table.toLowerCase(), { ...r });
    }
    let appliedCount = 0;
    const skipped: Array<{ table: string; reason: string }> = [];

    for (const tName of selectedTableList) {
      const low = tName.toLowerCase();
      const cur: TableSyncRule = nextMap.get(low) ?? {
        table: tName,
        sync_mode: '',
        source_where: '',
        target_where: '',
        ignore_columns: [],
        match_keys: [],
      };
      const meta = metaMap.get(low);
      const outcome = mutate(tName, cur, meta);
      if (outcome.skipReason) {
        skipped.push({ table: tName, reason: outcome.skipReason });
        continue;
      }
      if (outcome.next) {
        const m = outcome.next;
        const isEmpty =
          !m.sync_mode &&
          !(m.source_where ?? '').trim() &&
          !(m.target_where ?? '').trim() &&
          (m.ignore_columns?.length ?? 0) === 0 &&
          (m.match_keys?.length ?? 0) === 0;
        if (isEmpty) nextMap.delete(low);
        else nextMap.set(low, m);
        appliedCount++;
      }
    }
    onTableRulesChange(Array.from(nextMap.values()));
    setBatchSummary({ action: actionLabel, appliedCount, skipped });
    setBatchSkipExpanded(false);
    if (skipped.length > 0) {
      toast.info(`${actionLabel}：已应用 ${appliedCount} 张表，智能跳过 ${skipped.length} 张表`);
    } else {
      toast.success(`${actionLabel}：已批量应用至 ${appliedCount} 张表`);
    }
  };

  const handleBatchApplyMode = () => {
    applyBatchMutator(`批量设同步模式 (${batchMode || '继承全局'})`, (_t, cur) => ({
      next: { ...cur, sync_mode: batchMode },
    }));
  };

  const handleBatchApplyWhere = (side: 'source' | 'target') => {
    const rawExpr = (side === 'source' ? batchSrcWhere : batchDstWhere).trim();
    const label = side === 'source' ? '批量设源端 WHERE' : '批量设目标端 WHERE';
    if (!rawExpr) {
      applyBatchMutator(`批量清空${side === 'source' ? '源端' : '目标端'} WHERE`, (_t, cur) => ({
        next: side === 'source' ? { ...cur, source_where: '' } : { ...cur, target_where: '' },
      }));
      return;
    }

    const refCols = extractReferencedColumnsFromWhere(rawExpr, allKnownColumnsLower);
    const dialMeta = side === 'source' ? inspectMeta?.source_dialect : inspectMeta?.target_dialect;

    applyBatchMutator(label, (_t, cur, meta) => {
      if (cur.sync_mode === 'skip') {
        return { skipReason: '当前表已锁定跳过 (skip)' };
      }
      if (batchSmartSkip && refCols.length > 0 && meta) {
        const sideColsLower = new Set(
          meta.columns
            .filter((c) => (side === 'source' ? c.presence !== 'target_only' : c.presence !== 'source_only'))
            .flatMap((c) => [c.name, c.source_name, c.target_name].filter(Boolean).map((x) => x!.toLowerCase())),
        );
        const missing = refCols.filter((rc) => !sideColsLower.has(rc));
        if (missing.length > 0) {
          return { skipReason: `不含条件列: ${missing.join(', ')}` };
        }
      }
      // 自动为当前表在该方言下的混合大小写列名补齐引号（避免 PG/Kingbase 批量写完后全表报错）
      const adapted = meta
        ? autoQuoteWhereColumns(rawExpr, meta.columns, dialMeta, side)
        : rawExpr;
      return {
        next: side === 'source' ? { ...cur, source_where: adapted } : { ...cur, target_where: adapted },
      };
    });
    setWhereResults({});
  };

  const handleBatchApplyIgnoreCols = () => {
    if (batchIgnoreAction === 'clear') {
      applyBatchMutator('批量清空忽略列', (_t, cur) => ({
        next: { ...cur, ignore_columns: [] },
      }));
      return;
    }
    const tokens = batchIgnoreCols
      .split(/[,，;\n]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (tokens.length === 0) {
      toast.warning('请输入要批量设置的忽略列名（支持逗号分隔）');
      return;
    }

    applyBatchMutator(
      batchIgnoreAction === 'append' ? `批量追加忽略列 (${tokens.join(', ')})` : `批量覆盖忽略列 (${tokens.join(', ')})`,
      (_t, cur, meta) => {
        if (cur.sync_mode === 'skip') {
          return { skipReason: '当前表已锁定跳过 (skip)' };
        }
        const protectedKeys = new Set(
          ((cur.match_keys && cur.match_keys.length > 0 ? cur.match_keys : meta?.primary_key) ?? [])
            .map((k) => k.toLowerCase()),
        );
        const validForTable: string[] = [];
        const skippedReasons: string[] = [];

        if (batchSmartSkip && meta) {
          const commonByLow = new Map<string, string>();
          for (const c of meta.columns) {
            if (c.presence === 'common') commonByLow.set(c.name.toLowerCase(), c.name);
          }
          for (const tok of tokens) {
            const low = tok.toLowerCase();
            const canonical = commonByLow.get(low);
            if (!canonical) {
              skippedReasons.push(`不含公共列 ${tok}`);
              continue;
            }
            if (protectedKeys.has(low)) {
              skippedReasons.push(`${canonical} 为匹配键不可忽略`);
              continue;
            }
            validForTable.push(canonical);
          }
          if (validForTable.length === 0) {
            return { skipReason: skippedReasons.join('；') || '无适用忽略列' };
          }
        } else {
          for (const tok of tokens) {
            if (!protectedKeys.has(tok.toLowerCase())) {
              validForTable.push(tok);
            }
          }
          if (validForTable.length === 0) {
            return { skipReason: '目标列均为匹配键不可忽略' };
          }
        }

        const base = batchIgnoreAction === 'append' ? [...(cur.ignore_columns ?? [])] : [];
        const seen = new Set(base.map((c) => c.toLowerCase()));
        for (const v of validForTable) {
          if (!seen.has(v.toLowerCase())) {
            seen.add(v.toLowerCase());
            base.push(v);
          }
        }
        return { next: { ...cur, ignore_columns: base } };
      },
    );
  };

  // ---- P2 通用策略预设 ----
  const handlePresetSkipMigrationTables = () => {
    const matched = allTableNames.filter((t) => FRAMEWORK_MIGRATION_TABLES.has(t.toLowerCase()));
    if (matched.length === 0) {
      toast.info('当前表清单中未检测到常见迁移框架元数据表（如 __EFMigrationsHistory / flyway_schema_history）');
      return;
    }
    const nextMap = new Map<string, TableSyncRule>();
    for (const r of tableRules) nextMap.set(r.table.toLowerCase(), { ...r });
    for (const t of matched) {
      const low = t.toLowerCase();
      const cur = nextMap.get(low) ?? { table: t };
      nextMap.set(low, { ...cur, sync_mode: 'skip' });
    }
    onTableRulesChange(Array.from(nextMap.values()));
    toast.success(`已将 ${matched.length} 张框架迁移元数据表设为 skip：${matched.join(', ')}`);
  };

  const handlePresetAllCommonUpsert = () => {
    const targets = allTableNames.filter((t) => {
      const low = t.toLowerCase();
      if (FRAMEWORK_MIGRATION_TABLES.has(low)) return false;
      const meta = metaMap.get(low);
      if (meta && meta.presence !== 'common') return false;
      const existing = ruleMap.get(low);
      if (existing?.sync_mode === 'skip') return false;
      return true;
    });
    if (targets.length === 0) {
      toast.info('没有可设为 upsert 的公共表');
      return;
    }
    const nextMap = new Map<string, TableSyncRule>();
    for (const r of tableRules) nextMap.set(r.table.toLowerCase(), { ...r });
    for (const t of targets) {
      const low = t.toLowerCase();
      const cur = nextMap.get(low) ?? { table: t };
      if (!cur.sync_mode) {
        nextMap.set(low, { ...cur, sync_mode: 'upsert' });
      }
    }
    onTableRulesChange(Array.from(nextMap.values()));
    toast.success(`已为 ${targets.length} 张公共表默认设为 upsert（增+改不删，已保留原有自定义模式与 skip 表）`);
  };

  // ---- 真库 WHERE 预检（单表或全部已填） ----
  const runWhereValidation = async (targetRules: TableSyncRule[]) => {
    const items = targetRules
      .filter((r) => r.sync_mode !== 'skip' && ((r.source_where ?? '').trim() !== '' || (r.target_where ?? '').trim() !== ''))
      .map((r) => ({
        table: r.table,
        source_where: (r.source_where ?? '').trim() || undefined,
        target_where: (r.target_where ?? '').trim() || undefined,
      }));
    if (items.length === 0) {
      toast.info('当前没有已填写的 WHERE 条件需要预检');
      return;
    }
    const isBatch = items.length > 1;
    if (isBatch) setValidatingAll(true);
    setValidatingTables((prev) => {
      const next = { ...prev };
      for (const it of items) next[it.table.toLowerCase()] = true;
      return next;
    });

    try {
      const { data, error } = await apiClient.POST('/api/v1/compare/validate-where', {
        body: {
          source: sourceEndpoint,
          target: targetEndpoint,
          items,
          profile_id: activeProfileId || undefined,
          since_expr: testSinceExpr.trim() || undefined,
          last_sync_at_ms: activeWatermarkMs || undefined,
          count_matches: countMatches,
        },
      });
      if (error || !data) {
        toast.error('WHERE 预检请求失败', extractApiError(error));
        return;
      }
      setWhereResults((prev) => {
        const next = { ...prev };
        for (const r of data.results) {
          next[r.table.toLowerCase()] = r;
        }
        return next;
      });
      let okCnt = 0;
      let errCnt = 0;
      for (const r of data.results) {
        if (r.source.checked) {
          if (r.source.valid) okCnt++;
          else errCnt++;
        }
        if (r.target.checked) {
          if (r.target.valid) okCnt++;
          else errCnt++;
        }
      }
      if (errCnt > 0) {
        toast.warning(`WHERE 预检完成（${data.duration_ms}ms）：${okCnt} 条通过，${errCnt} 条报错（请查看标红条件）`);
      } else {
        toast.success(`WHERE 预检全部通过（${okCnt} 条，耗时 ${data.duration_ms}ms${countMatches ? ' · 含行数统计' : ' · 0行扫描'}）`);
      }
    } finally {
      if (isBatch) setValidatingAll(false);
      setValidatingTables((prev) => {
        const next = { ...prev };
        for (const it of items) delete next[it.table.toLowerCase()];
        return next;
      });
    }
  };

  // ---- 抽屉内快捷导出 / 导入纯规则 JSON（不碰任何环境 conn_id） ----
  const handleExportRulesJSON = () => {
    const payload = {
      kind: 'dbstudio_sync_rules_template',
      exported_at: new Date().toISOString(),
      options,
      table_rules: tableRules,
      transforms,
      backup_before_sync: backupBeforeSync,
      disable_fk_checks: disableFKChecks,
      post_sql: postSQL,
    };
    downloadTextFile('sync_rules_template.json', JSON.stringify(payload, null, 2), 'application/json;charset=utf-8');
    toast.success(`已导出规则模板 JSON（含 ${tableRules.length} 条表策略 / ${transforms.length} 条列变换，不含连接 ID）`);
  };

  const handleImportRulesJSON = async (file: File | null) => {
    if (!file) return;
    try {
      const parsed = JSON.parse(await file.text());
      // 同时兼容纯规则数组、规则模板对象与完整 Sync Profile JSON
      const incomingRules: TableSyncRule[] = Array.isArray(parsed)
        ? parsed
        : Array.isArray(parsed.table_rules)
          ? parsed.table_rules
          : [];
      // 利用当前元数据即时做大小写规范化与去重
      const normalizedRules = incomingRules
        .filter((r) => r && typeof r.table === 'string' && r.table.trim())
        .map((r) => {
          const meta = metaMap.get(r.table.trim().toLowerCase());
          const normCol = (c: string) => {
            if (!meta) return c.trim();
            const hit = meta.columns.find((col) => col.name.toLowerCase() === c.trim().toLowerCase());
            return hit ? hit.name : c.trim();
          };
          const dedup = (arr?: string[] | null) => {
            if (!Array.isArray(arr)) return [];
            const seen = new Set<string>();
            const out: string[] = [];
            for (const x of arr) {
              if (typeof x !== 'string') continue;
              const n = normCol(x);
              if (n && !seen.has(n.toLowerCase())) {
                seen.add(n.toLowerCase());
                out.push(n);
              }
            }
            return out;
          };
          return {
            ...r,
            table: meta?.table ?? r.table.trim(),
            ignore_columns: dedup(r.ignore_columns),
            match_keys: dedup(r.match_keys),
          };
        });

      if (normalizedRules.length > 0 || Array.isArray(parsed.table_rules)) {
        onTableRulesChange(normalizedRules);
      }
      if (!Array.isArray(parsed)) {
        if (parsed.options && typeof parsed.options === 'object') {
          onOptionsChange({ ...options, ...parsed.options });
        }
        if (Array.isArray(parsed.transforms)) onTransformsChange(parsed.transforms);
        if (typeof parsed.backup_before_sync === 'boolean') onBackupBeforeSyncChange(parsed.backup_before_sync);
        if (typeof parsed.disable_fk_checks === 'boolean') onDisableFKChecksChange(parsed.disable_fk_checks);
        if (typeof parsed.post_sql === 'string') onPostSQLChange(parsed.post_sql);
      }
      setWhereResults({});
      toast.success(`已从 ${file.name} 导入规则（${normalizedRules.length} 条表策略；保留当前源/目标连接不变）`);
    } catch (e) {
      toast.error('导入规则 JSON 失败', extractApiError(e));
    }
  };

  const filledWhereCount = useMemo(
    () =>
      tableRules.filter(
        (r) =>
          r.sync_mode !== 'skip' &&
          ((r.source_where ?? '').trim() !== '' || (r.target_where ?? '').trim() !== ''),
      ).length,
    [tableRules],
  );

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title="生产增量迁移与并行割接策略配置"
      description="按表精细控制同步模式、增量 WHERE（含方言引号辅助与 0 行预检）、忽略列/匹配键下拉防呆、列级值变换与割接保护"
      widthClass="max-w-7xl"
      allowNonModal
    >
      <div className="space-y-3 text-xs">
        {/* 子导航 + 抽屉内快捷规则导入导出 */}
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] pb-2">
          <div className="flex flex-wrap items-center gap-1">
            <button
              type="button"
              onClick={() => setTab('tables')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md cursor-pointer ${
                tab === 'tables'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              <SlidersHorizontal className="w-3.5 h-3.5" />
              逐表策略 / WHERE / 忽略列 ({tableRules.length})
            </button>
            <button
              type="button"
              onClick={() => setTab('semantics')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md cursor-pointer ${
                tab === 'semantics'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              <Clock className="w-3.5 h-3.5" />
              比对语义与时间规则
              {((options.temporal_overrides?.length ?? 0) > 0 ||
                (options.temporal_offset_minutes ?? 0) !== 0 ||
                (options.temporal_tolerance_seconds ?? 0) > 0) && (
                <span className="px-1 rounded bg-[var(--accent-primary)]/20 text-[var(--accent-primary)] font-mono-code text-[10px]">
                  {(options.temporal_overrides?.length ?? 0) > 0
                    ? `${options.temporal_overrides!.length}覆盖`
                    : '自定义'}
                </span>
              )}
            </button>
            <button
              type="button"
              onClick={() => setTab('transforms')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md cursor-pointer ${
                tab === 'transforms'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              <Sparkles className="w-3.5 h-3.5" />
              列级值变换 ({transforms.length})
            </button>
            <button
              type="button"
              onClick={() => setTab('cutover')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md cursor-pointer ${
                tab === 'cutover'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              <ShieldCheck className="w-3.5 h-3.5" />
              割接保险与后置 SQL 钩子
            </button>
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
            {onRefreshInspect && (
              <button
                type="button"
                disabled={inspectLoading}
                onClick={onRefreshInspect}
                title="重新从源端与目标端自省最新表列元数据"
                className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer disabled:opacity-45"
              >
                <RefreshCw className={`w-3 h-3 ${inspectLoading ? 'animate-spin' : ''}`} />
                {inspectLoading
                  ? '加载列元数据...'
                  : inspectMeta
                    ? `元数据已就绪 (${inspectMeta.tables.length}表)`
                    : '加载列元数据'}
              </button>
            )}
            <button
              type="button"
              onClick={handleExportRulesJSON}
              title="导出纯规则模板 JSON（仅含表策略、时间语义、列变换与后置 SQL，不含连接 ID，方便跨环境复用）"
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <FolderDown className="w-3 h-3 text-[var(--accent-primary)]" /> 导出纯规则
            </button>
            <button
              type="button"
              onClick={() => rulesFileInputRef.current?.click()}
              title="导入纯规则模板 JSON 或完整方案 JSON（始终只导入规则，保留当前源/目标连接不变）"
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <FolderUp className="w-3 h-3 text-emerald-400" /> 导入纯规则
            </button>
            <input
              ref={rulesFileInputRef}
              type="file"
              accept=".json"
              className="hidden"
              onChange={(e) => {
                void handleImportRulesJSON(e.target.files?.[0] ?? null);
                e.target.value = '';
              }}
            />
          </div>
        </div>

        {/* ================== Tab 1: 逐表策略矩阵 ================== */}
        {tab === 'tables' && (
          <div className="space-y-2.5">
            {/* 筛选工具行 + 通用预设 + WHERE 预检入口 */}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5 flex-1 min-w-[280px]">
                <div className="relative w-44">
                  <Search className="w-3.5 h-3.5 absolute left-2 top-1.5 text-[var(--text-muted)]" />
                  <input
                    value={tableSearch}
                    onChange={(e) => setTableSearch(e.target.value)}
                    placeholder="搜索表名..."
                    className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  />
                </div>

                {/* 按包含列名筛选 */}
                <div className="flex items-center gap-1">
                  <select
                    aria-label="按包含列名筛选表"
                    value={columnFilter}
                    onChange={(e) => setColumnFilter(e.target.value)}
                    className="max-w-[180px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    title="快速筛出包含指定公共列的表，便于全选批量填写 WHERE 或忽略列"
                  >
                    <option value="">按包含字段筛选 (全部)</option>
                    {commonColumnCatalog.slice(0, 60).map((col) => (
                      <option key={col.name} value={col.name}>
                        {col.name} ({col.count}表{col.isTemporal ? '·时间' : ''})
                      </option>
                    ))}
                  </select>
                </div>

                <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden text-[10px]">
                  {(
                    [
                      ['all', '全部'],
                      ['configured', `已配(${tableRules.length})`],
                      ['has_temporal', '含时间列'],
                      ['no_pk', '无主键'],
                    ] as const
                  ).map(([id, label]) => (
                    <button
                      key={id}
                      type="button"
                      onClick={() => setStatusFilter(id)}
                      className={`px-2 py-1 cursor-pointer ${
                        statusFilter === id
                          ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                          : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-1.5">
                {/* P2 通用快捷预设 */}
                <button
                  type="button"
                  onClick={handlePresetSkipMigrationTables}
                  title="一键将常见 ORM/数据库迁移框架元数据表（如 __EFMigrationsHistory、flyway_schema_history 等）设为 skip"
                  className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
                >
                  <Wand2 className="w-3 h-3 text-amber-400" /> 跳过迁移框架表
                </button>
                <button
                  type="button"
                  onClick={handlePresetAllCommonUpsert}
                  title="为尚未配置模式的公共表统一设为 upsert（增+改，保留目标独有行）"
                  className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
                >
                  公共表一键 upsert
                </button>

                <div className="h-4 w-px bg-[var(--border-subtle)]" />

                <input
                  value={newRuleTable}
                  onChange={(e) => setNewRuleTable(e.target.value)}
                  placeholder="手动加表..."
                  className="w-28 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                />
                <button
                  type="button"
                  onClick={() => {
                    const name = newRuleTable.trim();
                    if (!name) return;
                    upsertTableRule(name, { sync_mode: 'upsert' });
                    setNewRuleTable('');
                  }}
                  className="inline-flex items-center gap-0.5 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer text-[11px]"
                >
                  <Plus className="w-3 h-3" /> 添加
                </button>
                {tableRules.length > 0 && (
                  <button
                    type="button"
                    onClick={() => {
                      onTableRulesChange([]);
                      setWhereResults({});
                    }}
                    className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-muted)] text-[11px] cursor-pointer"
                  >
                    清空规则
                  </button>
                )}
              </div>
            </div>

            {/* WHERE 批量预检栏（默认 0 行扫描；显式勾选才查 COUNT(*)） */}
            <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[11px]">
              <div className="flex flex-wrap items-center gap-2 text-[var(--text-secondary)]">
                <span>
                  源端方言:{' '}
                  <strong className="font-mono-code text-[var(--text-primary)]">
                    {inspectMeta?.source_dialect.dialect || sourceEndpoint.kind || 'database'}
                  </strong>
                  {inspectMeta?.source_dialect.unquoted_fold === 'lower' && (
                    <span className="ml-1 text-[10px] text-amber-300">(大小写敏感 · 混合大小写列需双引号)</span>
                  )}
                </span>
                <span className="text-[var(--text-muted)]">→</span>
                <span>
                  目标方言:{' '}
                  <strong className="font-mono-code text-[var(--text-primary)]">
                    {inspectMeta?.target_dialect.dialect || targetEndpoint.kind || 'database'}
                  </strong>
                  {inspectMeta?.target_dialect.unquoted_fold === 'lower' && (
                    <span className="ml-1 text-[10px] text-amber-300">(大小写敏感 · 混合大小写列需双引号)</span>
                  )}
                </span>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                <input
                  value={testSinceExpr}
                  onChange={(e) => setTestSinceExpr(e.target.value)}
                  title="测试 {{since}} 占位符代入值（支持相对时长如 -24h / -7d 或具体日期时间；留空默认按当前时刻代入 WHERE 预检）"
                  placeholder="测试 {{since}} 如 -24h (默认当前)"
                  className="w-60 px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                />
                <label
                  className="inline-flex items-center gap-1 text-[10px] text-[var(--text-secondary)] cursor-pointer"
                  title="默认关闭：仅跑 LIMIT 0 / TOP 0 / ROWNUM=0 零扫描验证语法与列名；勾选后才额外执行 COUNT(*) 统计命中行数"
                >
                  <input
                    type="checkbox"
                    checked={countMatches}
                    onChange={(e) => setCountMatches(e.target.checked)}
                  />
                  统计命中行数 (COUNT)
                </label>
                <button
                  type="button"
                  disabled={validatingAll || filledWhereCount === 0}
                  onClick={() => void runWhereValidation(tableRules)}
                  className="inline-flex items-center gap-1 px-2.5 py-0.5 rounded bg-emerald-600/85 hover:bg-emerald-600 text-white text-[11px] font-medium cursor-pointer disabled:opacity-40"
                >
                  {validatingAll ? (
                    <Loader2 className="w-3 h-3 animate-spin" />
                  ) : (
                    <Play className="w-3 h-3 fill-current" />
                  )}
                  一键预检全部 WHERE ({filledWhereCount})
                </button>
              </div>
            </div>

            {/* 文件 / .dbbak 源端过滤分工提示 */}
            {(sourceEndpoint.kind === 'file' || sourceEndpoint.kind === 'dbbak') && (
              <div className="px-2.5 py-1.5 rounded-md border border-sky-500/30 bg-sky-500/10 text-[11px] text-sky-200">
                提示：当前源端为 <strong>{sourceEndpoint.kind === 'file' ? '数据文件' : '.dbbak 备份包'}</strong>，源端行过滤可在主界面源端面板使用「可视化行条件过滤」配置；下方忽略列、匹配键、时间语义、列变换与目标库 WHERE 均同样完整生效。
              </div>
            )}

            {/* 顶部批量操作条（多选 ≥ 1 张表时出现） */}
            {selectedTableList.length > 0 && (
              <div className="p-2.5 rounded-lg border border-[var(--accent-primary)]/45 bg-[var(--accent-primary)]/8 space-y-2 text-[11px]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="font-semibold text-[var(--accent-primary)]">
                      已勾选 {selectedTableList.length} 张表 · 批量操作
                    </span>
                    <label
                      className="inline-flex items-center gap-1 text-[10px] text-[var(--text-secondary)] cursor-pointer"
                      title="批量写入 WHERE 或忽略列时，自动跳过不含对应字段（或该列为主键/匹配键）的表，并汇报跳过明细"
                    >
                      <input
                        type="checkbox"
                        checked={batchSmartSkip}
                        onChange={(e) => setBatchSmartSkip(e.target.checked)}
                      />
                      智能跳过不含相关字段的表（推荐）
                    </label>
                  </div>
                  <button
                    type="button"
                    onClick={() => setSelectedTables({})}
                    className="text-[10px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    取消全部勾选
                  </button>
                </div>

                <div className="grid grid-cols-1 lg:grid-cols-12 gap-2 items-center">
                  {/* 批量同步模式 */}
                  <div className="lg:col-span-3 flex items-center gap-1">
                    <select
                      aria-label="批量同步模式"
                      value={batchMode}
                      onChange={(e) => setBatchMode(e.target.value as '' | NonNullable<TableSyncRule['sync_mode']>)}
                      className="flex-1 min-w-0 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                    >
                      {SYNC_MODE_OPTIONS.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </select>
                    <button
                      type="button"
                      onClick={handleBatchApplyMode}
                      className="px-2 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[10px] shrink-0 cursor-pointer"
                    >
                      设模式
                    </button>
                  </div>

                  {/* 批量源端 WHERE */}
                  <div className="lg:col-span-3 flex items-center gap-1">
                    <input
                      value={batchSrcWhere}
                      onChange={(e) => setBatchSrcWhere(e.target.value)}
                      title="为已勾选的表批量设置源端 WHERE 条件（留空点击「应用源」可批量清空；自动按源库方言补齐列名引号）"
                      placeholder="批量源端 WHERE (留空=清空)"
                      className="flex-1 min-w-0 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                    <button
                      type="button"
                      onClick={() => handleBatchApplyWhere('source')}
                      className="px-2 py-1 rounded border border-[var(--accent-primary)]/50 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/15 text-[10px] shrink-0 cursor-pointer"
                    >
                      应用源
                    </button>
                  </div>

                  {/* 批量目标端 WHERE */}
                  <div className="lg:col-span-2 flex items-center gap-1">
                    <input
                      value={batchDstWhere}
                      onChange={(e) => setBatchDstWhere(e.target.value)}
                      title="为已勾选的表批量设置目标端 WHERE（增量场景建议留空，引擎将自动走目标主键 IN 分批点查防撞主键）"
                      placeholder="批量目标 WHERE"
                      className="flex-1 min-w-0 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                    />
                    <button
                      type="button"
                      onClick={() => handleBatchApplyWhere('target')}
                      className="px-2 py-1 rounded border border-[var(--accent-primary)]/50 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/15 text-[10px] shrink-0 cursor-pointer"
                    >
                      应用目
                    </button>
                  </div>

                  {/* 批量忽略列 */}
                  <div className="lg:col-span-4 flex items-center gap-1">
                    <select
                      aria-label="批量忽略列操作方式"
                      value={batchIgnoreAction}
                      onChange={(e) => setBatchIgnoreAction(e.target.value as 'append' | 'replace' | 'clear')}
                      className="px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px] shrink-0"
                    >
                      <option value="append">追加忽略</option>
                      <option value="replace">覆盖忽略</option>
                      <option value="clear">清空忽略</option>
                    </select>
                    <input
                      disabled={batchIgnoreAction === 'clear'}
                      value={batchIgnoreCols}
                      onChange={(e) => setBatchIgnoreCols(e.target.value)}
                      placeholder="列名（逗号分隔）"
                      list="dbstudio-common-col-datalist"
                      className="flex-1 min-w-0 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-45"
                    />
                    <datalist id="dbstudio-common-col-datalist">
                      {commonColumnCatalog.slice(0, 40).map((c) => (
                        <option key={c.name} value={c.name} />
                      ))}
                    </datalist>
                    <button
                      type="button"
                      onClick={handleBatchApplyIgnoreCols}
                      className="px-2 py-1 rounded border border-[var(--accent-primary)]/50 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/15 text-[10px] shrink-0 cursor-pointer"
                    >
                      应用列
                    </button>
                  </div>
                </div>
              </div>
            )}

            {/* 批量操作执行结果与智能跳过明细 */}
            {batchSummary && (
              <div className="px-2.5 py-1.5 rounded-md border border-emerald-500/30 bg-emerald-500/8 text-[11px] space-y-1">
                <div className="flex items-center justify-between gap-2">
                  <span className="inline-flex items-center gap-1.5 text-emerald-300">
                    <CheckCircle2 className="w-3.5 h-3.5 shrink-0" />
                    <strong>{batchSummary.action}</strong>：已生效 {batchSummary.appliedCount} 张表
                    {batchSummary.skipped.length > 0 && (
                      <span className="text-amber-300">
                        ，智能跳过 {batchSummary.skipped.length} 张表
                      </span>
                    )}
                  </span>
                  <div className="flex items-center gap-2 text-[10px]">
                    {batchSummary.skipped.length > 0 && (
                      <button
                        type="button"
                        onClick={() => setBatchSkipExpanded((v) => !v)}
                        className="inline-flex items-center gap-0.5 text-amber-300 hover:underline cursor-pointer"
                      >
                        {batchSkipExpanded ? <ChevronUp className="w-3 h-3" /> : <ChevronDown className="w-3 h-3" />}
                        {batchSkipExpanded ? '收起跳过明细' : '查看跳过明细'}
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => setBatchSummary(null)}
                      className="text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      关闭
                    </button>
                  </div>
                </div>
                {batchSkipExpanded && batchSummary.skipped.length > 0 && (
                  <div className="max-h-24 overflow-y-auto pt-1 border-t border-emerald-500/20 grid grid-cols-1 sm:grid-cols-2 gap-1 text-[10px] text-[var(--text-secondary)]">
                    {batchSummary.skipped.map((sk) => (
                      <div key={sk.table} className="truncate font-mono-code">
                        <span className="text-amber-300">{sk.table}</span>: {sk.reason}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {/* 逐表策略主网格 */}
            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-visible">
              <div className="grid grid-cols-12 gap-2 px-2.5 py-1.5 bg-[var(--bg-elevated)] border-b border-[var(--border-subtle)] text-[10px] font-semibold text-[var(--text-muted)] items-center">
                <div className="col-span-2 flex items-center gap-1.5">
                  <input
                    type="checkbox"
                    aria-label="全选当前筛选表"
                    checked={allFilteredSelected}
                    onChange={(e) => toggleSelectAllFiltered(e.target.checked)}
                  />
                  <span>表名与特征 ({filteredTableNames.length})</span>
                </div>
                <div className="col-span-2">同步模式</div>
                <div className="col-span-2">源端 WHERE（{'{{since}}'} / {'{{last_sync_at}}'}）</div>
                <div className="col-span-2">目标端 WHERE</div>
                <div className="col-span-2">忽略列（下拉多选/防呆）</div>
                <div className="col-span-2">匹配键（默认 PK）</div>
              </div>
              <div className="min-h-[220px] max-h-[52vh] overflow-y-auto divide-y divide-[var(--border-subtle)]/50">
                {filteredTableNames.length === 0 ? (
                  <div className="py-8 text-center text-[var(--text-muted)]">
                    {allTableNames.length === 0
                      ? '请先选择源库或手动输入表名添加逐表策略'
                      : '当前搜索/字段筛选条件下无匹配表'}
                  </div>
                ) : (
                  filteredTableNames.map((tName) => {
                    const low = tName.toLowerCase();
                    const r = ruleMap.get(low);
                    const meta = metaMap.get(low);
                    const mode = r?.sync_mode ?? '';
                    const isSkip = mode === 'skip';
                    const checked = Boolean(selectedTables[low]);
                    const whereRes = whereResults[low];
                    const isValidating = Boolean(validatingTables[low]);
                    const rowsLabel = formatCompactRows(meta?.estimated_rows);

                    return (
                      <div
                        key={tName}
                        className={`grid grid-cols-12 gap-2 px-2.5 py-1.5 items-start ${
                          isSkip
                            ? 'bg-[var(--bg-canvas)] opacity-60'
                            : checked
                              ? 'bg-[var(--accent-primary)]/6'
                              : ''
                        }`}
                      >
                        {/* 表名 + 复选框 + P2 特征标签 */}
                        <div className="col-span-2 min-w-0 space-y-0.5 pt-0.5">
                          <div className="flex items-center gap-1.5">
                            <input
                              type="checkbox"
                              aria-label={`勾选表 ${tName}`}
                              checked={checked}
                              onChange={(e) =>
                                setSelectedTables((prev) => {
                                  const next = { ...prev };
                                  if (e.target.checked) next[low] = true;
                                  else delete next[low];
                                  return next;
                                })
                              }
                            />
                            <span className="font-mono-code font-medium truncate flex-1" title={tName}>
                              {tName}
                            </span>
                            {r && (
                              <button
                                type="button"
                                onClick={() =>
                                  onTableRulesChange(tableRules.filter((it) => it.table.toLowerCase() !== low))
                                }
                                title="清除该表自定义规则"
                                className="p-0.5 text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer shrink-0"
                              >
                                <Trash2 className="w-3 h-3" />
                              </button>
                            )}
                          </div>

                          {/* P2 轻量表特征徽章 */}
                          {meta && (
                            <div className="flex flex-wrap items-center gap-1 pl-5 text-[9px]">
                              {rowsLabel && (
                                <span className="px-1 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)] font-mono-code">
                                  ~{rowsLabel}行
                                </span>
                              )}
                              {meta.primary_key.length === 0 ? (
                                <span
                                  className="inline-flex items-center gap-0.5 px-1 rounded bg-amber-500/20 text-amber-300"
                                  title="该表缺少数据库主键，请在右侧「匹配键」指定业务键"
                                >
                                  <KeyRound className="w-2 h-2" /> 无PK
                                </span>
                              ) : null}
                              {meta.temporal_columns.length > 0 && (
                                <button
                                  type="button"
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    badgeAnchorRef.current = e.currentTarget;
                                    setBadgePopover((prev) =>
                                      prev?.kind === 'temporal' && prev.table === tName
                                        ? null
                                        : { kind: 'temporal', table: tName, meta },
                                    );
                                  }}
                                  className="px-1 rounded bg-sky-500/18 hover:bg-sky-500/30 text-sky-300 cursor-pointer transition-colors"
                                  title={`时间列 (${meta.temporal_columns.length}): ${meta.temporal_columns.join(', ')} — 点击查看明细并一键插入 WHERE 或配时间规则`}
                                >
                                  时间×{meta.temporal_columns.length}
                                </button>
                              )}
                              {(meta.fk_level > 0 || meta.has_self_fk) && (
                                <button
                                  type="button"
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    badgeAnchorRef.current = e.currentTarget;
                                    setBadgePopover((prev) =>
                                      prev?.kind === 'fk' && prev.table === tName
                                        ? null
                                        : { kind: 'fk', table: tName, meta },
                                    );
                                  }}
                                  className="inline-flex items-center gap-0.5 px-1 rounded bg-purple-500/18 hover:bg-purple-500/30 text-purple-300 cursor-pointer transition-colors"
                                  title={
                                    meta.fk_parents?.length
                                      ? `外键拓扑层级 L${meta.fk_level} · 依赖父表: ${meta.fk_parents.join(', ')}（点击查看详情）`
                                      : meta.has_self_fk
                                        ? '包含自引用外键（同步自动多轮收敛，点击查看详情）'
                                        : `外键拓扑层级 L${meta.fk_level}（点击查看详情）`
                                  }
                                >
                                  <Layers className="w-2 h-2" />
                                  {meta.has_self_fk ? '自引用' : `L${meta.fk_level}`}
                                </button>
                              )}
                              {(meta.source_only_count > 0 || meta.target_only_count > 0) && (
                                <span
                                  className="px-1 rounded bg-[var(--bg-elevated)] text-[var(--text-muted)]"
                                  title={`双端公共 ${meta.common_count} 列 · 仅源端 ${meta.source_only_count} 列 · 仅目标端 ${meta.target_only_count} 列`}
                                >
                                  列差+{meta.source_only_count}/{meta.target_only_count}
                                </span>
                              )}
                            </div>
                          )}
                        </div>

                        {/* 同步模式 */}
                        <div className="col-span-2">
                          <select
                            value={mode}
                            onChange={(e) =>
                              upsertTableRule(tName, {
                                sync_mode: e.target.value as TableSyncRule['sync_mode'],
                              })
                            }
                            className="w-full px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                          >
                            {SYNC_MODE_OPTIONS.map((opt) => (
                              <option key={opt.value} value={opt.value}>
                                {opt.label}
                              </option>
                            ))}
                          </select>
                        </div>

                        {/* 源端 WHERE 辅助 */}
                        <div className="col-span-2">
                          <WhereInputAssist
                            side="source"
                            disabled={isSkip}
                            value={r?.source_where ?? ''}
                            onChange={(v) => upsertTableRule(tName, { source_where: v })}
                            columns={meta?.columns}
                            dialectMeta={inspectMeta?.source_dialect}
                            placeholder="如 col >= '{{since}}'"
                            validation={whereRes?.source}
                            validating={isValidating}
                            onValidate={() =>
                              void runWhereValidation([
                                {
                                  table: tName,
                                  source_where: r?.source_where ?? '',
                                },
                              ])
                            }
                            ariaLabel={`${tName} 源端 WHERE`}
                          />
                        </div>

                        {/* 目标端 WHERE 辅助 */}
                        <div className="col-span-2">
                          <WhereInputAssist
                            side="target"
                            disabled={isSkip}
                            value={r?.target_where ?? ''}
                            onChange={(v) => upsertTableRule(tName, { target_where: v })}
                            columns={meta?.columns}
                            dialectMeta={inspectMeta?.target_dialect}
                            placeholder="留空走主键点查"
                            validation={whereRes?.target}
                            validating={isValidating}
                            onValidate={() =>
                              void runWhereValidation([
                                {
                                  table: tName,
                                  target_where: r?.target_where ?? '',
                                },
                              ])
                            }
                            ariaLabel={`${tName} 目标端 WHERE`}
                          />
                        </div>

                        {/* 忽略列：下拉多选 + 防呆校验 */}
                        <div className="col-span-2">
                          <ColumnTagPicker
                            mode="ignore_columns"
                            disabled={isSkip}
                            value={r?.ignore_columns ?? []}
                            onChange={(cols) => upsertTableRule(tName, { ignore_columns: cols })}
                            columns={meta?.columns}
                            primaryKey={meta?.primary_key}
                            protectedMatchKeys={r?.match_keys ?? undefined}
                            ariaLabel={`${tName} 忽略列`}
                          />
                        </div>

                        {/* 匹配键：下拉多选 + PK/单端列防呆 */}
                        <div className="col-span-2">
                          <ColumnTagPicker
                            mode="match_keys"
                            disabled={isSkip}
                            value={r?.match_keys ?? []}
                            onChange={(keys) => upsertTableRule(tName, { match_keys: keys })}
                            columns={meta?.columns}
                            primaryKey={meta?.primary_key}
                            ariaLabel={`${tName} 匹配键`}
                          />
                        </div>
                      </div>
                    );
                  })
                )}
              </div>
            </div>

            <div className="text-[11px] text-[var(--text-muted)]">
              提示：点击「时间×N」或「L1/L2」徽章可查看具体时间列与外键依赖父表；支持用顶部「按包含字段筛选」+「全选」批量设 WHERE/忽略列；支持 `{'{{since}}'}` 与高水位线 `{'{{last_sync_at}}'}`；目标端 WHERE 留空且仅源端有窗口时自动走主键 `IN` 分批点查，既免扫大表又绝不撞主键。
            </div>

            {/* 特征徽章点击明细浮层（时间列列表 / 外键依赖父表详情） */}
            <FloatingPopover
              open={Boolean(badgePopover)}
              anchorRef={badgeAnchorRef}
              onClose={() => setBadgePopover(null)}
              width={320}
              estimatedHeight={200}
            >
              {badgePopover && (
                <div className="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl p-2.5 space-y-2 text-[11px]">
                  {badgePopover.kind === 'temporal' ? (
                    <>
                      <div className="flex items-center justify-between border-b border-[var(--border-subtle)] pb-1.5">
                        <span className="font-semibold text-sky-300 inline-flex items-center gap-1">
                          <Clock className="w-3.5 h-3.5" />
                          {badgePopover.table} 的时间列 ({badgePopover.meta.temporal_columns.length})
                        </span>
                        <button
                          type="button"
                          onClick={() => setBadgePopover(null)}
                          className="text-[10px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                        >
                          关闭
                        </button>
                      </div>
                      <div className="space-y-1 max-h-48 overflow-y-auto">
                        {badgePopover.meta.temporal_columns.map((colName) => {
                          const colMeta = badgePopover.meta.columns.find(
                            (c) => c.name.toLowerCase() === colName.toLowerCase(),
                          );
                          const srcColName = colMeta?.source_name || colName;
                          return (
                            <div
                              key={colName}
                              className="flex items-center justify-between gap-2 px-2 py-1 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)]/70"
                            >
                              <div className="min-w-0">
                                <div className="font-mono-code font-medium truncate">{colName}</div>
                                {colMeta?.data_type && (
                                  <div className="text-[9px] text-[var(--text-muted)] font-mono-code">
                                    {colMeta.source_type || colMeta.data_type}
                                    {colMeta.target_type && colMeta.target_type !== colMeta.source_type
                                      ? ` → ${colMeta.target_type}`
                                      : ''}
                                  </div>
                                )}
                              </div>
                              <div className="flex items-center gap-1 shrink-0">
                                <button
                                  type="button"
                                  onClick={() => {
                                    const q = quoteIdentForDialect(srcColName, inspectMeta?.source_dialect);
                                    upsertTableRule(badgePopover.table, {
                                      source_where: `${q} >= '{{since}}'`,
                                    });
                                    setBadgePopover(null);
                                    toast.success(`已为 ${badgePopover.table} 填入源端窗口条件 ${q} >= '{{since}}'`);
                                  }}
                                  className="px-1.5 py-0.5 rounded bg-sky-500/18 hover:bg-sky-500/30 text-sky-200 text-[10px] cursor-pointer"
                                  title="直接写入该表的源端增量 WHERE"
                                >
                                  + WHERE
                                </button>
                                <button
                                  type="button"
                                  onClick={() => {
                                    const existing = options.temporal_overrides ?? [];
                                    const hasIt = existing.some(
                                      (ov) =>
                                        (ov.table || '*').toLowerCase() === badgePopover.table.toLowerCase() &&
                                        ov.column.toLowerCase() === colName.toLowerCase(),
                                    );
                                    if (!hasIt) {
                                      onOptionsChange({
                                        ...options,
                                        temporal_semantic_equal: true,
                                        temporal_overrides: [
                                          ...existing,
                                          { table: badgePopover.table, column: colName },
                                        ],
                                      });
                                    }
                                    setBadgePopover(null);
                                    setTab('semantics');
                                  }}
                                  className="px-1.5 py-0.5 rounded border border-[var(--accent-primary)]/50 text-[var(--accent-primary)] hover:bg-[var(--accent-primary)]/15 text-[10px] cursor-pointer"
                                  title="跳转到「比对语义与时间规则」为此列单独定制偏移/容差/哨兵空值规则"
                                >
                                  配规则
                                </button>
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    </>
                  ) : (
                    <>
                      <div className="flex items-center justify-between border-b border-[var(--border-subtle)] pb-1.5">
                        <span className="font-semibold text-purple-300 inline-flex items-center gap-1">
                          <Layers className="w-3.5 h-3.5" />
                          {badgePopover.table} 外键拓扑详情
                        </span>
                        <button
                          type="button"
                          onClick={() => setBadgePopover(null)}
                          className="text-[10px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                        >
                          关闭
                        </button>
                      </div>
                      <div className="space-y-1.5 text-[11px] text-[var(--text-secondary)]">
                        <div>
                          外键层级：
                          <strong className="text-purple-300 font-mono-code">L{badgePopover.meta.fk_level}</strong>
                          {badgePopover.meta.has_self_fk && (
                            <span className="ml-1.5 px-1 py-0.2 rounded bg-purple-500/20 text-purple-200 text-[10px]">
                              含自引用外键（自动多轮收敛）
                            </span>
                          )}
                        </div>
                        {badgePopover.meta.fk_parents && badgePopover.meta.fk_parents.length > 0 ? (
                          <div className="space-y-1">
                            <div className="text-[10px] text-[var(--text-muted)]">
                              直接依赖父表（写入时引擎自动先写父表、删除时先删子表）：
                            </div>
                            <div className="flex flex-wrap gap-1">
                              {badgePopover.meta.fk_parents.map((pName) => (
                                <button
                                  key={pName}
                                  type="button"
                                  onClick={() => {
                                    setTableSearch(pName);
                                    setBadgePopover(null);
                                  }}
                                  className="px-1.5 py-0.5 rounded bg-purple-500/15 hover:bg-purple-500/30 border border-purple-500/35 text-purple-200 font-mono-code text-[10px] cursor-pointer"
                                  title={`点击筛选定位到父表 ${pName}`}
                                >
                                  {pName}
                                </button>
                              ))}
                            </div>
                          </div>
                        ) : (
                          <div className="text-[10px] text-[var(--text-muted)]">
                            仅存在表内自引用外键，不依赖其他外部父表。
                          </div>
                        )}
                        <div className="text-[10px] text-[var(--text-muted)] pt-1 border-t border-[var(--border-subtle)]/60">
                          若单独同步子表且目标库缺父表行，请连带同步父表或在割接保护/执行弹窗中勾选「临时关闭外键检查」。
                        </div>
                      </div>
                    </>
                  )}
                </div>
              )}
            </FloatingPopover>
          </div>
        )}

        {/* ================== Tab 2: 比对语义与时间规则（全局 + 单表/单列覆盖） ================== */}
        {tab === 'semantics' && (
          <TemporalRulesPanel
            options={options}
            onOptionsChange={onOptionsChange}
            availableTables={allTableNames}
            tableMetas={inspectMeta?.tables}
          />
        )}

        {/* ================== Tab 3: 列级值变换 ================== */}
        {tab === 'transforms' && (
          <div className="space-y-3">
            <label className="flex items-center gap-2 p-2.5 rounded-lg border border-[var(--accent-primary)]/35 bg-[var(--accent-primary)]/8 cursor-pointer">
              <input
                type="checkbox"
                checked={Boolean(options.apply_transforms_before_compare)}
                onChange={(e) =>
                  onOptionsChange({ ...options, apply_transforms_before_compare: e.target.checked })
                }
              />
              <div>
                <div className="font-medium text-[var(--text-primary)]">
                  比对前先对源端数据应用列变换（强烈推荐）
                </div>
                <div className="text-[11px] text-[var(--text-secondary)]">
                  开启后先按下方规则归一化源端字段值，再与目标端做差异比对，可避免因格式/编码/分隔符约定不同产生的大量假 UPDATE。
                </div>
              </div>
            </label>

            <TransformRulesEditor
              rules={transforms}
              onChange={onTransformsChange}
              availableTables={allTableNames}
              columnsByTable={columnsByTableForTransforms}
            />
          </div>
        )}

        {/* ================== Tab 3: 割接安全护栏与后置 SQL ================== */}
        {tab === 'cutover' && (
          <div className="space-y-3">
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <label className="flex items-start gap-2 p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={backupBeforeSync}
                  onChange={(e) => onBackupBeforeSyncChange(e.target.checked)}
                />
                <div className="space-y-0.5">
                  <div className="font-medium inline-flex items-center gap-1 text-[var(--text-primary)]">
                    <Archive className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                    同步前自动备份目标涉及表 (.dbbak)
                  </div>
                  <div className="text-[11px] text-[var(--text-secondary)]">
                    写入前自动对目标库本次涉及的全部表做一致性 `.dbbak` 逻辑快照并挂为任务产物，割接异常可一键回滚。
                  </div>
                </div>
              </label>

              <label className="flex items-start gap-2 p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] cursor-pointer">
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={disableFKChecks}
                  onChange={(e) => onDisableFKChecksChange(e.target.checked)}
                />
                <div className="space-y-0.5">
                  <div className="font-medium text-[var(--text-primary)]">
                    写入期间临时关闭外键检查（自引用/循环外键）
                  </div>
                  <div className="text-[11px] text-[var(--text-secondary)]">
                    若不开启，同步引擎仍对 `ParentId → Id` 类自引用树形表内置多轮收敛重试；遇到复杂环路或大批量导入可开启此开关。
                  </div>
                </div>
              </label>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <span className="font-medium text-[var(--text-secondary)] inline-flex items-center gap-1">
                  <Code2 className="w-3.5 h-3.5" />
                  同步完成后执行的后置 SQL 钩子（支持多语句；`VACUUM` 等非事务语句自动独立执行）
                </span>
                <button
                  type="button"
                  onClick={() =>
                    onPostSQLChange(
                      postSQL.trim()
                        ? `${postSQL.trim()}\nVACUUM ANALYZE;`
                        : `-- 示例：校准 PG/Kingbase 自增序列并更新统计信息\n-- SELECT setval(pg_get_serial_sequence('orders', 'id'), COALESCE(MAX(id), 1)) FROM orders;\nVACUUM ANALYZE;`,
                    )
                  }
                  className="text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                >
                  插入 PG 系收尾示例
                </button>
              </div>
              <textarea
                rows={5}
                value={postSQL}
                onChange={(e) => onPostSQLChange(e.target.value)}
                placeholder="例如：重置自增序列 SELECT setval(...) 或执行 VACUUM ANALYZE;"
                className="w-full p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
              />
            </div>
          </div>
        )}

        <div className="flex justify-end pt-2 border-t border-[var(--border-subtle)]">
          <button
            type="button"
            onClick={() => onOpenChange(false)}
            className="px-4 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
          >
            确认配置
          </button>
        </div>
      </div>
    </Modal>
  );
}
