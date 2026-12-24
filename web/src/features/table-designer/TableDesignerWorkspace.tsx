import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Check,
  Code2,
  Copy,
  FileCode2,
  Filter,
  GitBranch,
  HardDrive,
  KeyRound,
  Layers,
  Link2,
  Loader2,
  Plus,
  RefreshCw,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  TableProperties,
  Trash2,
  X,
  Zap,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type CheckDef,
  type ColumnDef,
  type DDLPlan,
  type ForeignKeyDef,
  type IndexDef,
  type SessionFeatures,
  type StorageParam,
  type TableSchema,
  type TableSummary,
  type TablespaceInfo,
} from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { safeCopyText } from '@/shared/lib/clipboard';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { ensureTabSession, openNewQueryTab, openTextOutputTab } from '@/features/connections/sessionActions';
import {
  TableOptionsPanel,
  TablePartitionPanel,
  findMissingPGPartitionPKCols,
  type DesignerDialectFamily,
} from './TableOptionsPartitionPanels';

interface TableDesignerWorkspaceProps {
  tab: WorkbenchTab;
}

type DesignerSubTab = 'columns' | 'indexes' | 'fks' | 'checks' | 'partition' | 'options' | 'ddl';

interface IndexDialectCaps {
  family: DesignerDialectFamily;
  types: Array<{ value: string; label: string }>;
  defaultType: string;
  supportsWhere: boolean;
  supportsConcurrently: boolean;
  supportsComment: boolean;
  supportsTablespace: boolean;
}

const COMMON_TYPES_BY_FAMILY: Record<string, string[]> = {
  mysql: [
    'BIGINT', 'INT', 'TINYINT', 'VARCHAR(64)', 'VARCHAR(255)', 'TEXT', 'DECIMAL(12,2)', 'DOUBLE',
    'DATETIME', 'TIMESTAMP', 'DATE', 'BOOLEAN', 'JSON', 'BLOB',
    'VECTOR(1536)', 'VECTOR(1024)', 'VECTOR(768)', 'GEOMETRY', 'POINT', 'LINESTRING', 'POLYGON',
  ],
  pg: [
    'BIGINT', 'INTEGER', 'SMALLINT', 'VARCHAR(64)', 'VARCHAR(255)', 'TEXT', 'NUMERIC(12,2)', 'DOUBLE PRECISION',
    'TIMESTAMP', 'TIMESTAMPTZ', 'DATE', 'BOOLEAN', 'JSONB', 'UUID', 'BYTEA',
    'VECTOR(1536)', 'VECTOR(1024)', 'VECTOR(768)', 'VECTOR(384)', 'HALFVEC(1536)', 'SPARSEVEC(1536)',
    'GEOMETRY(Point, 4326)', 'GEOMETRY(Polygon, 4326)', 'GEOGRAPHY(Point, 4326)',
  ],
  mssql: [
    'BIGINT', 'INT', 'NVARCHAR(64)', 'NVARCHAR(255)', 'NVARCHAR(MAX)', 'DECIMAL(12,2)', 'FLOAT',
    'DATETIME2', 'DATE', 'BIT', 'UNIQUEIDENTIFIER', 'VARBINARY(MAX)',
    'VECTOR(1536)', 'GEOMETRY', 'GEOGRAPHY',
  ],
  oracle: [
    'NUMBER(19)', 'NUMBER(12,2)', 'VARCHAR2(64)', 'VARCHAR2(255)', 'CLOB', 'DATE', 'TIMESTAMP', 'BLOB',
    'VECTOR(1536, FLOAT32)', 'SDO_GEOMETRY',
  ],
  sqlite: ['INTEGER', 'TEXT', 'REAL', 'BLOB', 'NUMERIC', 'VARCHAR(255)'],
};

const PG_DEFAULT_VECTOR_OPS: Array<{ value: string; label: string }> = [
  { value: 'vector_cosine_ops', label: 'vector_cosine_ops（余弦距离 <=> · 推荐）' },
  { value: 'vector_l2_ops', label: 'vector_l2_ops（欧氏距离 <->）' },
  { value: 'vector_ip_ops', label: 'vector_ip_ops（负内积 <#>）' },
  { value: 'vector_l1_ops', label: 'vector_l1_ops（曼哈顿距离 <+>）' },
  { value: 'halfvec_cosine_ops', label: 'halfvec_cosine_ops（半精度余弦）' },
  { value: 'halfvec_l2_ops', label: 'halfvec_l2_ops（半精度欧氏）' },
  { value: 'sparsevec_cosine_ops', label: 'sparsevec_cosine_ops（稀疏余弦）' },
];

const PG_SPATIAL_TRGM_OPS: Array<{ value: string; label: string }> = [
  { value: 'gist_geometry_ops_2d', label: 'gist_geometry_ops_2d（2D 空间索引）' },
  { value: 'gist_geometry_ops_nd', label: 'gist_geometry_ops_nd（ND 空间索引）' },
  { value: 'gist_geography_ops', label: 'gist_geography_ops（地理球面空间）' },
  { value: 'gin_trgm_ops', label: 'gin_trgm_ops（三元组模糊检索）' },
  { value: 'jsonb_path_ops', label: 'jsonb_path_ops（JSONB 路径优化）' },
];

function isVectorIndexType(indexType?: string): boolean {
  const t = (indexType || '').toUpperCase().trim();
  return (
    t === 'HNSW' ||
    t === 'IVFFLAT' ||
    t === 'DISKANN' ||
    t === 'VCHORDRQ' ||
    t === 'VCHORDG' ||
    t === 'IVFPQ' ||
    t === 'VECTOR'
  );
}

function resolveDialectFamily(driver: string): DesignerDialectFamily {
  const d = driver.toLowerCase();
  if (
    d.includes('mysql') ||
    d === 'mariadb' ||
    d === 'tidb' ||
    d === 'doris' ||
    d === 'starrocks' ||
    d === 'oceanbase-mysql' ||
    d === 'polardb-x'
  ) {
    return 'mysql';
  }
  if (d === 'sqlserver' || d === 'mssql' || d === 'sybase') return 'mssql';
  if (d === 'sqlite' || d === 'duckdb') return 'sqlite';
  if (d === 'oracle' || d === 'dm' || d === 'oceanbase-oracle') return 'oracle';
  return 'pg';
}

function resolveIndexCaps(driver: string, features?: SessionFeatures | null): IndexDialectCaps {
  const family = resolveDialectFamily(driver);
  switch (family) {
    case 'mysql': {
      const types: Array<{ value: string; label: string }> = [
        { value: 'BTREE', label: 'BTREE（默认）' },
        { value: 'HASH', label: 'HASH' },
        { value: 'FULLTEXT', label: 'FULLTEXT 全文' },
        { value: 'SPATIAL', label: 'SPATIAL 空间' },
        { value: 'VECTOR', label: 'VECTOR 向量（MariaDB/TiDB/OB）' },
      ];
      return {
        family,
        defaultType: 'BTREE',
        types,
        supportsWhere: false,
        supportsConcurrently: false,
        supportsComment: true,
        supportsTablespace: false,
      };
    }
    case 'mssql':
      return {
        family,
        defaultType: 'NONCLUSTERED',
        types: [
          { value: 'NONCLUSTERED', label: 'NONCLUSTERED（默认）' },
          { value: 'CLUSTERED', label: 'CLUSTERED 聚集' },
          { value: 'NONCLUSTERED COLUMNSTORE', label: 'NONCLUSTERED COLUMNSTORE' },
          { value: 'CLUSTERED COLUMNSTORE', label: 'CLUSTERED COLUMNSTORE' },
          { value: 'SPATIAL', label: 'SPATIAL 空间' },
          { value: 'VECTOR', label: 'VECTOR 向量（2025+）' },
        ],
        supportsWhere: true,
        supportsConcurrently: false,
        supportsComment: false,
        supportsTablespace: false,
      };
    case 'oracle':
      return {
        family,
        defaultType: 'NORMAL',
        types: [
          { value: 'NORMAL', label: 'NORMAL（B-Tree 默认）' },
          { value: 'BITMAP', label: 'BITMAP 位图' },
          { value: 'REVERSE', label: 'REVERSE 反向键' },
          { value: 'SPATIAL', label: 'SPATIAL 空间（SDO）' },
          { value: 'VECTOR', label: 'VECTOR 向量（Oracle 23ai）' },
        ],
        supportsWhere: false,
        supportsConcurrently: false,
        supportsComment: false,
        supportsTablespace: true,
      };
    case 'sqlite':
      return {
        family,
        defaultType: '',
        types: [],
        supportsWhere: true,
        supportsConcurrently: false,
        supportsComment: false,
        supportsTablespace: false,
      };
    default: {
      const types: Array<{ value: string; label: string }> = [
        { value: 'BTREE', label: 'BTREE（默认）' },
        { value: 'HASH', label: 'HASH 等值' },
        { value: 'GIN', label: 'GIN（JSONB/数组/全文）' },
        { value: 'GIST', label: 'GiST（范围/GIS 空间）' },
        { value: 'BRIN', label: 'BRIN（时序大表）' },
        { value: 'SPGIST', label: 'SP-GiST（空间/前缀）' },
        { value: 'HNSW', label: 'HNSW（向量图索引 · V9R1/pgvector）' },
        { value: 'IVFFLAT', label: 'IVFFLAT（向量倒排索引）' },
      ];
      // 动态合并当前库活体探测到的额外扩展索引访问方法（如 diskann / vchordrq 等）
      for (const am of features?.vector_index_methods ?? []) {
        const up = am.toUpperCase();
        if (!types.some((t) => t.value === up)) {
          types.push({ value: up, label: `${up}（已检测向量扩展）` });
        }
      }
      return {
        family: 'pg',
        defaultType: 'BTREE',
        types,
        supportsWhere: true,
        supportsConcurrently: true,
        supportsComment: true,
        supportsTablespace: true,
      };
    }
  }
}

/** 判断指定索引类型是否与 UNIQUE 互斥 */
function isUniqueDisabledForType(indexType?: string): boolean {
  const t = (indexType || '').toUpperCase().trim();
  return (
    t === 'FULLTEXT' ||
    t === 'SPATIAL' ||
    t === 'BITMAP' ||
    t.includes('COLUMNSTORE') ||
    isVectorIndexType(t)
  );
}

/** 切换单个索引列条目的排序方向（表达式列保持原样不切换） */
function toggleIndexColDirection(entry: string): string {
  const trimmed = entry.trim();
  if (!trimmed || trimmed.includes('(')) return trimmed;
  const parts = trimmed.split(/\s+/);
  if (parts.length === 1) return `${parts[0]} DESC`;
  const dir = parts[1]?.toUpperCase();
  if (dir === 'DESC') return parts[0]!;
  if (dir === 'ASC') return `${parts[0]} DESC`;
  return trimmed;
}

function resolveTypeSuggestions(driver: string, features?: SessionFeatures | null): string[] {
  const fam = resolveDialectFamily(driver);
  const base = [...(COMMON_TYPES_BY_FAMILY[fam] ?? COMMON_TYPES_BY_FAMILY.pg!)];
  for (const vt of features?.vector_types ?? []) {
    const label = vt.includes('(') ? vt.toUpperCase() : `${vt.toUpperCase()}(1536)`;
    if (!base.some((x) => x.toUpperCase() === label)) base.push(label);
  }
  return base;
}

function createInitialNewTable(
  schema: string,
  driver: string,
  preset?: WorkbenchTab['designerPartitionPreset'],
): TableSchema {
  const idType = driver === 'sqlite' ? 'INTEGER' : 'BIGINT';
  if (preset?.mode === 'child' && preset.parentTable) {
    const strat = (preset.strategy || 'RANGE').toUpperCase();
    const boundKind = strat === 'LIST' ? 'list' : strat === 'HASH' ? 'hash' : 'range';
    return {
      schema,
      name: `${preset.parentTable}_p1`,
      kind: 'table',
      comment: '',
      columns: [],
      primary_key: [],
      indexes: [],
      foreign_keys: [],
      checks: [],
      triggers: [],
      partition: {
        mode: 'child',
        strategy: strat,
        parent_schema: preset.parentSchema || schema || undefined,
        parent_table: preset.parentTable,
        bound_kind: boundKind,
        hash_modulus: 4,
        hash_remainder: 0,
      },
    };
  }
  return {
    schema,
    name: 'new_table',
    kind: 'table',
    comment: '',
    engine: driver.includes('mysql') ? 'InnoDB' : '',
    charset: driver.includes('mysql') ? 'utf8mb4' : '',
    columns: [
      {
        name: 'id',
        ordinal: 1,
        data_type: idType,
        nullable: false,
        auto_increment: true,
        is_primary_key: true,
        comment: '主键ID',
      },
      {
        name: 'name',
        ordinal: 2,
        data_type: driver === 'sqlite' ? 'TEXT' : 'VARCHAR(128)',
        nullable: false,
        auto_increment: false,
        is_primary_key: false,
        comment: '名称',
      },
    ],
    primary_key: ['id'],
    indexes: [],
    foreign_keys: [],
    checks: [],
    triggers: [],
  };
}

/**
 * 可视化表结构设计器（Navicat 级体验）：
 * - 支持新建表与编辑已有表，直出权威 TableSchema Diff DDL（含 PG9 降级与 SQLite 整表重建）
 * - 字段列 / 索引 / 外键 / 检查约束 / 实时 DDL 预览五页签
 */
export function TableDesignerWorkspace({ tab }: TableDesignerWorkspaceProps) {
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const bumpCatalogRefresh = useWorkbenchStore((s) => s.bumpCatalogRefresh);

  const [mode, setMode] = useState<'create' | 'alter'>(tab.designerMode ?? (tab.tableName ? 'alter' : 'create'));
  const [originalTable, setOriginalTable] = useState(tab.tableName ?? '');
  const [subTab, setSubTab] = useState<DesignerSubTab>(tab.designerInitialTab ?? 'columns');
  const [loading, setLoading] = useState(mode === 'alter');
  const [saving, setSaving] = useState(false);
  const [previewing, setPreviewing] = useState(false);
  const [importingTemplate, setImportingTemplate] = useState(false);

  const [draft, setDraft] = useState<TableSchema>(() =>
    createInitialNewTable(tab.schema, tab.driver, tab.designerPartitionPreset),
  );
  const [plan, setPlan] = useState<DDLPlan | null>(null);
  const [availableTableSummaries, setAvailableTableSummaries] = useState<TableSummary[]>([]);
  const [tablespaces, setTablespaces] = useState<TablespaceInfo[]>([]);
  const [sessionFeatures, setSessionFeatures] = useState<SessionFeatures | null>(null);
  const [indexExprInputs, setIndexExprInputs] = useState<Record<number, string>>({});
  const [expandedAdvIndexes, setExpandedAdvIndexes] = useState<Record<number, boolean>>({});
  const [genColEditingIdx, setGenColEditingIdx] = useState<Record<number, boolean>>({});
  const [refColsCache, setRefColsCache] = useState<Record<string, string[]>>({});
  const loadingRefTablesRef = useRef<Set<string>>(new Set());

  const typeList = useMemo(() => resolveTypeSuggestions(tab.driver, sessionFeatures), [tab.driver, sessionFeatures]);
  const indexCaps = useMemo(() => resolveIndexCaps(tab.driver, sessionFeatures), [tab.driver, sessionFeatures]);
  const isMySQLLike = indexCaps.family === 'mysql';
  const supportsPartitionTab = indexCaps.family === 'pg' || indexCaps.family === 'mysql' || indexCaps.family === 'oracle';
  const supportsOptionsTab = indexCaps.family !== 'sqlite';
  const isPartitionChildMode = draft.partition?.mode === 'child';
  const availableTables = useMemo(
    () => availableTableSummaries.filter((t) => t.kind === 'table').map((t) => t.name),
    [availableTableSummaries],
  );
  const missingPGPartPKCols = useMemo(
    () => (indexCaps.family === 'pg' ? findMissingPGPartitionPKCols(draft) : []),
    [draft, indexCaps.family],
  );
  const currentColNames = useMemo(
    () => draft.columns.map((c) => c.name.trim()).filter(Boolean),
    [draft.columns],
  );

  // 按需拉取外键引用表的字段清单，供可视化下拉选择
  const ensureRefTableColumns = useCallback(
    async (refTable: string, refSchema?: string) => {
      const tbl = refTable.trim();
      if (!tbl) return;
      const cacheKey = `${refSchema || tab.schema || ''}::${tbl}`.toLowerCase();
      if (refColsCache[cacheKey] || loadingRefTablesRef.current.has(cacheKey)) return;
      loadingRefTablesRef.current.add(cacheKey);
      try {
        const sid = await ensureTabSession(tab.id);
        if (!sid) return;
        const { data } = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
          params: {
            path: { session_id: sid, table: tbl },
            query: { schema: refSchema || tab.schema || undefined },
          },
        });
        if (data?.columns) {
          setRefColsCache((prev) => ({ ...prev, [cacheKey]: data.columns.map((c) => c.name) }));
        }
      } finally {
        loadingRefTablesRef.current.delete(cacheKey);
      }
    },
    [refColsCache, tab.id, tab.schema],
  );

  // 加载既有表权威结构 + 同模式表清单（供外键引用下拉）
  const loadSchema = async (targetTable: string, targetMode: 'create' | 'alter') => {
    setLoading(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;

      const [tblsRes, tsRes, featRes] = await Promise.all([
        apiClient.GET('/api/v1/sessions/{session_id}/tables', {
          params: { path: { session_id: sid }, query: { schema: tab.schema || undefined } },
        }),
        supportsOptionsTab
          ? apiClient.GET('/api/v1/sessions/{session_id}/tablespaces', {
              params: { path: { session_id: sid } },
            })
          : Promise.resolve({ data: undefined }),
        apiClient.GET('/api/v1/sessions/{session_id}/features', {
          params: { path: { session_id: sid } },
        }),
      ]);
      setAvailableTableSummaries((tblsRes.data?.tables ?? []).filter((t) => t.kind === 'table'));
      if (tsRes.data?.tablespaces) {
        setTablespaces(tsRes.data.tablespaces);
      }
      if (featRes.data) {
        setSessionFeatures(featRes.data);
      }

      if (targetMode === 'alter' && targetTable) {
        const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
          params: {
            path: { session_id: sid, table: targetTable },
            query: { schema: tab.schema || undefined },
          },
        });
        if (error || !data) {
          toast.error(`加载表「${targetTable}」结构失败`, extractApiError(error));
          return;
        }
        // 记录加载时的原始列名，改名时自动发射 RENAME / CHANGE COLUMN 避免删列丢数据
        setDraft({
          ...data,
          columns: data.columns.map((c) => ({ ...c, original_name: c.name })),
        });
        setOriginalTable(data.name);
        // 预加载已有外键引用表的列列表
        for (const fk of data.foreign_keys ?? []) {
          if (fk.ref_table) void ensureRefTableColumns(fk.ref_table, fk.ref_schema);
        }
      }
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void loadSchema(tab.tableName ?? '', tab.designerMode ?? (tab.tableName ? 'alter' : 'create'));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab.id]);

  // 同步主键列表与列上的 is_primary_key，并清洗空白存储参数与表空间首尾空格
  const buildNormalizedDraft = (): TableSchema => {
    const pks = draft.columns.filter((c) => c.is_primary_key && c.name.trim()).map((c) => c.name.trim());
    const cleanParams = (draft.storage_params ?? [])
      .map((p) => ({ key: p.key.trim(), value: p.value.trim() }))
      .filter((p) => p.key !== '' && p.value !== '');
    return {
      ...draft,
      name: draft.name.trim(),
      tablespace: draft.tablespace?.trim() || undefined,
      engine: draft.engine?.trim() || undefined,
      charset: draft.charset?.trim() || undefined,
      collation: draft.collation?.trim() || undefined,
      storage_params: cleanParams.length > 0 ? cleanParams : undefined,
      indexes: draft.indexes.map((idx) => {
        const cleanWith = (idx.with_params ?? [])
          .map((p) => ({ key: p.key.trim(), value: p.value.trim() }))
          .filter((p) => p.key !== '' && p.value !== '');
        return {
          ...idx,
          op_class: idx.op_class?.trim() || undefined,
          tablespace: idx.tablespace?.trim() || undefined,
          with_params: cleanWith.length > 0 ? cleanWith : undefined,
        };
      }),
      columns: draft.columns
        .filter((c) => c.name.trim() !== '')
        .map((c, idx) => ({
          ...c,
          name: c.name.trim(),
          ordinal: idx + 1,
          generated_expr: c.generated_expr?.trim() || undefined,
        })),
      primary_key: pks,
    };
  };

  /** 新建表时从同模式已有表一键导入字段、主键、索引（自动重命名防冲突）、约束与表选项作为模板 */
  const handleImportTemplateTable = async (srcTableName: string) => {
    const target = srcTableName.trim();
    if (!target || mode !== 'create') return;
    setImportingTemplate(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const { data, error } = await apiClient.GET('/api/v1/sessions/{session_id}/tables/{table}', {
        params: {
          path: { session_id: sid, table: target },
          query: { schema: tab.schema || undefined },
        },
      });
      if (error || !data) {
        toast.error(`导入模板表「${target}」失败`, extractApiError(error));
        return;
      }
      const nextName =
        draft.name.trim() && draft.name.trim() !== 'new_table' ? draft.name.trim() : `${target}_copy`;
      setDraft({
        ...data,
        name: nextName,
        columns: data.columns.map((c, idx) => ({ ...c, original_name: undefined, ordinal: idx + 1 })),
        indexes: (data.indexes ?? [])
          .filter((i) => !i.primary)
          .map((i, idx) => ({ ...i, name: `idx_${nextName}_${idx + 1}` })),
        foreign_keys: (data.foreign_keys ?? []).map((fk, idx) => ({
          ...fk,
          name: `fk_${nextName}_${idx + 1}`,
        })),
        checks: (data.checks ?? []).map((chk, idx) => ({
          ...chk,
          name: `chk_${nextName}_${idx + 1}`,
        })),
        triggers: [],
        partition: data.partition
          ? { ...data.partition, partitions: [] }
          : undefined,
      });
      setPlan(null);
      toast.success(`已从「${target}」导入表结构模板`, `共载入 ${data.columns.length} 列`);
    } finally {
      setImportingTemplate(false);
    }
  };

  /** 将当前预览 DDL 发送到新的 SQL 编辑器页签以便微调与手动执行 */
  const handleOpenDDLInEditor = () => {
    if (!plan || plan.statements.length === 0) return;
    const sqlText = `${plan.statements.join(';\n\n')};\n`;
    const savedConns = useWorkbenchStore.getState().tabs;
    void savedConns;
    openNewQueryTab(
      {
        conn_id: tab.connId,
        name: tab.connName,
        driver: tab.driver,
        database: tab.database,
      } as Parameters<typeof openNewQueryTab>[0],
      tab.database,
      tab.schema,
      sqlText,
    );
    toast.success('已在新的 SQL 查询页签中打开 DDL');
  };

  const fetchPreview = async (switchToDDL = true): Promise<DDLPlan | null> => {
    const normalized = buildNormalizedDraft();
    if (!normalized.name) {
      toast.warning('请先填写表名');
      return null;
    }
    const isPartChild = normalized.partition?.mode === 'child';
    if (isPartChild) {
      if (!normalized.partition?.parent_table?.trim()) {
        toast.warning('请在「分区」页签选择或输入父分区表');
        setSubTab('partition');
        return null;
      }
    } else if (normalized.columns.length === 0) {
      toast.warning('请至少保留一个有效列');
      return null;
    }
    setPreviewing(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return null;
      const { data, error } = await apiClient.POST('/api/v1/schema/table/preview', {
        body: {
          session_id: sid,
          mode,
          original_schema: tab.schema || undefined,
          original_table: mode === 'alter' ? originalTable : undefined,
          desired: normalized,
        },
      });
      if (error || !data) {
        toast.error('生成 DDL 预览失败', extractApiError(error));
        return null;
      }
      setPlan(data);
      if (switchToDDL) setSubTab('ddl');
      return data;
    } finally {
      setPreviewing(false);
    }
  };

  const handleApply = async () => {
    const currentPlan = await fetchPreview(false);
    if (!currentPlan) return;
    if (currentPlan.statements.length === 0) {
      toast.info('表结构未检测到任何实质变更');
      return;
    }
    if (currentPlan.requires_rebuild || currentPlan.warnings.length > 0) {
      const ok = await confirmAction({
        title: currentPlan.requires_rebuild ? '确认执行整表重建迁移？' : '确认应用包含风险提示的表结构变更？',
        message: currentPlan.warnings.map((w) => `• ${w}`).join('\n'),
        confirmText: '确认应用',
        danger: true,
      });
      if (!ok) return;
    }
    setSaving(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;
      const { data, error } = await apiClient.POST('/api/v1/schema/ddl/apply', {
        body: {
          session_id: sid,
          statements: currentPlan.statements,
        },
      });
      if (error || !data) {
        toast.error('保存表结构失败', extractApiError(error));
        return;
      }
      const savedName = draft.name.trim();
      toast.success(
        mode === 'create' ? `建表「${savedName}」成功` : `修改表「${savedName}」成功`,
        `已执行 ${data.executed_count} 条 DDL 语句`,
      );
      setMode('alter');
      setOriginalTable(savedName);
      setPlan(null);
      updateTab(tab.id, {
        designerMode: 'alter',
        tableName: savedName,
        title: `设计 ${tab.schema ? `${tab.schema}.` : ''}${savedName}`,
      });
      bumpCatalogRefresh();
      await loadSchema(savedName, 'alter');
    } finally {
      setSaving(false);
    }
  };

  // ---- 列操作 ----
  const updateCol = (idx: number, patch: Partial<ColumnDef>) => {
    setDraft((prev) => {
      const cols = prev.columns.map((c, i) => (i === idx ? { ...c, ...patch } : c));
      return { ...prev, columns: cols };
    });
  };
  const addCol = () => {
    setDraft((prev) => ({
      ...prev,
      columns: [
        ...prev.columns,
        {
          name: `col_${prev.columns.length + 1}`,
          ordinal: prev.columns.length + 1,
          data_type: tab.driver === 'sqlite' ? 'TEXT' : 'VARCHAR(128)',
          nullable: true,
          auto_increment: false,
          is_primary_key: false,
          comment: '',
        },
      ],
    }));
  };
  const removeCol = (idx: number) => {
    setDraft((prev) => ({ ...prev, columns: prev.columns.filter((_, i) => i !== idx) }));
  };
  const moveCol = (idx: number, delta: -1 | 1) => {
    setDraft((prev) => {
      const target = idx + delta;
      if (target < 0 || target >= prev.columns.length) return prev;
      const copy = [...prev.columns];
      const [item] = copy.splice(idx, 1);
      copy.splice(target, 0, item!);
      return { ...prev, columns: copy };
    });
  };

  // ---- 索引操作 ----
  const addIndex = () => {
    const firstCol = draft.columns[0]?.name ?? '';
    const nextIdx: IndexDef = {
      name: `idx_${draft.name || 'tbl'}_${draft.indexes.length + 1}`,
      columns: firstCol ? [firstCol] : [],
      unique: false,
      primary: false,
      index_type: indexCaps.defaultType || undefined,
      where: '',
      concurrently: false,
      comment: '',
    };
    setDraft((prev) => ({ ...prev, indexes: [...prev.indexes, nextIdx] }));
  };

  const updateIndexAt = (origPos: number, updater: (it: IndexDef) => IndexDef) => {
    setDraft((prev) => ({
      ...prev,
      indexes: prev.indexes.map((it, i) => (i === origPos ? updater(it) : it)),
    }));
  };

  // ---- 外键操作 ----
  const addFK = () => {
    const firstCol = draft.columns[0]?.name ?? '';
    const defaultRef = availableTables[0] ?? '';
    const nextFK: ForeignKeyDef = {
      name: `fk_${draft.name || 'tbl'}_${draft.foreign_keys.length + 1}`,
      columns: firstCol ? [firstCol] : [],
      ref_schema: tab.schema || undefined,
      ref_table: defaultRef,
      ref_columns: ['id'],
      on_delete: 'NO ACTION',
      on_update: 'NO ACTION',
    };
    setDraft((prev) => ({ ...prev, foreign_keys: [...prev.foreign_keys, nextFK] }));
    if (defaultRef) void ensureRefTableColumns(defaultRef, tab.schema || undefined);
  };

  // ---- 检查约束操作 ----
  const addCheck = () => {
    const nextChk: CheckDef = {
      name: `chk_${draft.name || 'tbl'}_${draft.checks.length + 1}`,
      expression: '',
    };
    setDraft((prev) => ({ ...prev, checks: [...prev.checks, nextChk] }));
  };

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      {/* 顶栏：表基本属性 + 预览/应用操作 */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] shrink-0">
        <div className="flex items-center gap-2 flex-wrap">
          <DialectBadge driver={tab.driver} />
          <span className="text-xs font-semibold text-[var(--accent-primary)]">
            {mode === 'create' ? '新建表' : '设计表'}
          </span>
          <input
            type="text"
            aria-label="表名"
            value={draft.name}
            onChange={(e) => setDraft((prev) => ({ ...prev, name: e.target.value }))}
            placeholder="输入表名"
            className="w-44 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs font-mono-code font-medium focus:outline-none focus:border-[var(--accent-primary)]"
          />
          <input
            type="text"
            aria-label="表注释"
            value={draft.comment ?? ''}
            onChange={(e) => setDraft((prev) => ({ ...prev, comment: e.target.value }))}
            placeholder="表说明 / 注释"
            className="w-48 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
          />

          {/* 当前分区/表空间/引擎状态快捷徽章（点击直达对应高级页签，保持顶栏清爽） */}
          {draft.partition?.mode === 'parent' && (
            <button
              type="button"
              onClick={() => setSubTab('partition')}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] border border-[var(--accent-primary)]/35 text-[11px] font-medium cursor-pointer hover:bg-[var(--accent-primary)]/22"
              title="点击查看/管理分区主表与子分区"
            >
              <Layers className="w-3 h-3" />
              分区主表 · {draft.partition.strategy || 'RANGE'}
            </button>
          )}
          {draft.partition?.mode === 'child' && (
            <button
              type="button"
              onClick={() => setSubTab('partition')}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-violet-500/15 text-violet-400 border border-violet-500/35 text-[11px] font-medium cursor-pointer hover:bg-violet-500/22"
              title="点击配置 PARTITION OF 父表与边界"
            >
              <GitBranch className="w-3 h-3" />
              PARTITION OF {draft.partition.parent_table || '未选择'}
            </button>
          )}
          {draft.tablespace && (
            <button
              type="button"
              onClick={() => setSubTab('options')}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-emerald-500/12 text-emerald-400 border border-emerald-500/30 text-[11px] font-mono-code cursor-pointer hover:bg-emerald-500/20"
              title="当前表空间（点击修改）"
            >
              <HardDrive className="w-3 h-3" />
              {draft.tablespace}
            </button>
          )}
          {draft.unlogged && (
            <button
              type="button"
              onClick={() => setSubTab('options')}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-amber-500/15 text-amber-400 border border-amber-500/35 text-[11px] font-mono-code cursor-pointer"
              title="UNLOGGED 非日志表（点击修改）"
            >
              UNLOGGED
            </button>
          )}
          {isMySQLLike && (draft.engine || draft.charset) && (
            <button
              type="button"
              onClick={() => setSubTab('options')}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-full bg-[var(--bg-elevated)] text-[var(--text-secondary)] border border-[var(--border-subtle)] text-[11px] font-mono-code cursor-pointer hover:border-[var(--accent-primary)]"
              title="点击修改存储引擎 / 字符集 / 排序规则"
            >
              {[draft.engine, draft.charset].filter(Boolean).join(' · ')}
            </button>
          )}
          {mode === 'create' && availableTables.length > 0 && (
            <select
              value=""
              disabled={importingTemplate}
              onChange={(e) => {
                if (e.target.value) void handleImportTemplateTable(e.target.value);
              }}
              className="max-w-[165px] px-2 py-1 rounded border border-dashed border-[var(--border-strong)] bg-[var(--bg-input)] text-[var(--text-secondary)] text-[11px] cursor-pointer hover:border-[var(--accent-primary)]"
              title="从同模式已有表一键复制字段、主键、索引、约束与表空间作为建表模板"
            >
              <option value="">{importingTemplate ? '导入模板中...' : '从已有表导入模板...'}</option>
              {availableTables.map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </select>
          )}
          {sessionFeatures?.vector_supported && (
            <span
              className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-cyan-500/12 text-cyan-400 border border-cyan-500/30 text-[10px] font-mono-code"
              title={`已检测到向量能力：${[...sessionFeatures.vector_types, ...sessionFeatures.vector_index_methods].join(', ')}`}
            >
              <Sparkles className="w-2.5 h-2.5" />
              Vector
            </span>
          )}
          {sessionFeatures?.gis_supported && (
            <span
              className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-emerald-500/12 text-emerald-400 border border-emerald-500/30 text-[10px] font-mono-code"
              title={`已检测到 GIS 空间类型：${sessionFeatures.gis_types.join(', ')}`}
            >
              GIS
            </span>
          )}
        </div>

        <div className="flex items-center gap-1.5">
          {mode === 'alter' && (
            <button
              type="button"
              disabled={loading}
              onClick={() => void loadSchema(originalTable, 'alter')}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="重新加载数据库当前表结构"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
              重新加载
            </button>
          )}
          <button
            type="button"
            disabled={previewing || loading}
            onClick={() => void fetchPreview(true)}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            {previewing ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Code2 className="w-3.5 h-3.5 text-[var(--accent-primary)]" />}
            预览 DDL
          </button>
          <button
            type="button"
            disabled={saving || loading}
            onClick={() => void handleApply()}
            className="inline-flex items-center gap-1 px-3 py-1 rounded text-xs font-medium bg-[var(--accent-success)] hover:opacity-90 text-white cursor-pointer disabled:opacity-45"
          >
            {saving ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
            保存并应用
          </button>
        </div>
      </div>

      {/* 子页签切换条 */}
      <div className="flex items-center gap-1 px-3 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0 overflow-x-auto">
        {(
          [
            {
              id: 'columns' as const,
              label:
                isPartitionChildMode && mode === 'create'
                  ? '字段列 (继承父表)'
                  : `字段列 (${draft.columns.length})`,
              icon: TableProperties,
              visible: true,
              warn: false,
            },
            {
              id: 'indexes' as const,
              label: `索引 (${draft.indexes.filter((i) => !i.primary).length})`,
              icon: Zap,
              visible: true,
              warn: false,
            },
            {
              id: 'fks' as const,
              label: `外键 (${draft.foreign_keys.length})`,
              icon: Link2,
              visible: true,
              warn: false,
            },
            {
              id: 'checks' as const,
              label: `检查约束 (${draft.checks.length})`,
              icon: ShieldCheck,
              visible: true,
              warn: false,
            },
            {
              id: 'partition' as const,
              label:
                draft.partition?.mode === 'parent'
                  ? `分区 (${draft.partition.partitions?.length ?? 0})`
                  : draft.partition?.mode === 'child'
                    ? '分区 (OF)'
                    : '分区',
              icon: Layers,
              visible: supportsPartitionTab,
              warn: missingPGPartPKCols.length > 0,
            },
            {
              id: 'options' as const,
              label: '表选项',
              icon: SlidersHorizontal,
              visible: supportsOptionsTab,
              warn: false,
            },
            {
              id: 'ddl' as const,
              label: `DDL 预览${plan ? ` (${plan.statements.length})` : ''}`,
              icon: Code2,
              visible: true,
              warn: false,
            },
          ] as const
        )
          .filter((item) => item.visible)
          .map((item) => {
            const Icon = item.icon;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => {
                  setSubTab(item.id);
                  if (item.id === 'ddl') void fetchPreview(true);
                }}
                className={`inline-flex items-center gap-1.5 px-3 py-2 border-b-2 cursor-pointer transition-colors shrink-0 ${
                  subTab === item.id
                    ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                    : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
                }`}
              >
                <Icon className="w-3.5 h-3.5" />
                {item.label}
                {item.warn && (
                  <AlertTriangle className="w-3 h-3 text-amber-400" />
                )}
              </button>
            );
          })}
      </div>

      {/* 全局共享表空间自动补全数据源（表选项 / 分区 / 索引页签共用） */}
      <datalist id={`ts-list-${tab.id}-tablespaces`}>
        {tablespaces.map((ts) => (
          <option key={ts.name} value={ts.name} />
        ))}
      </datalist>

      {/* 主体内容区 */}
      <div className="flex-1 min-h-0 overflow-auto p-3">
        {loading ? (
          <div className="h-full flex items-center justify-center gap-2 text-xs text-[var(--text-secondary)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            正在直查系统目录加载表结构...
          </div>
        ) : subTab === 'columns' ? (
          <div className="space-y-2">
            {isPartitionChildMode && mode === 'create' && (
              <div className="p-3 rounded-lg border border-violet-500/35 bg-violet-500/10 text-xs flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-[var(--text-primary)]">
                  <GitBranch className="w-4 h-4 text-violet-400 shrink-0" />
                  <span>
                    当前为 <strong>PARTITION OF</strong> 分区子表模式，建表时将自动继承父分区表
                    <code className="mx-1 font-mono-code text-violet-300">
                      {draft.partition?.parent_table || '（未选择）'}
                    </code>
                    的全部字段，无需在此重复定义列。
                  </span>
                </div>
                <button
                  type="button"
                  onClick={() => setSubTab('partition')}
                  className="px-2.5 py-1 rounded bg-violet-500/20 hover:bg-violet-500/30 text-violet-200 font-medium cursor-pointer"
                >
                  前往配置分区边界 →
                </button>
              </div>
            )}
            <datalist id={`col-types-${tab.id}`}>
              {typeList.map((tp) => (
                <option key={tp} value={tp} />
              ))}
            </datalist>

            <div className="rounded-lg border border-[var(--border-subtle)] overflow-x-auto bg-[var(--bg-surface)]">
              <table className="w-full text-xs border-collapse">
                <thead>
                  <tr className="border-b border-[var(--border-subtle)] bg-[var(--grid-header-bg)] text-left text-[var(--text-secondary)]">
                    <th className="py-2 px-2 w-10 text-center">#</th>
                    <th className="py-2 px-2 min-w-[140px]">字段名</th>
                    <th className="py-2 px-2 min-w-[150px]">数据类型</th>
                    <th className="py-2 px-2 w-14 text-center">可空</th>
                    <th className="py-2 px-2 w-14 text-center">主键</th>
                    <th className="py-2 px-2 w-14 text-center">自增</th>
                    <th className="py-2 px-2 min-w-[120px]">默认值表达式</th>
                    <th className="py-2 px-2 min-w-[150px]">注释说明</th>
                    <th className="py-2 px-2 w-24 text-center">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {draft.columns.map((col, idx) => (
                    <tr key={idx} className="border-b border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/35">
                      <td className="py-1.5 px-2 text-center text-[var(--text-muted)] font-mono-code">
                        {idx + 1}
                      </td>
                      <td className="py-1 px-2">
                        <input
                          type="text"
                          value={col.name}
                          onChange={(e) => updateCol(idx, { name: e.target.value })}
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                        {col.original_name &&
                          col.name.trim() !== '' &&
                          col.original_name.toLowerCase() !== col.name.trim().toLowerCase() && (
                            <div className="mt-0.5 text-[10px] text-[var(--accent-primary)] font-mono-code">
                              重命名自 {col.original_name}（保留数据）
                            </div>
                          )}
                      </td>
                      <td className="py-1 px-2">
                        <input
                          type="text"
                          list={`col-types-${tab.id}`}
                          value={col.data_type}
                          onChange={(e) => updateCol(idx, { data_type: e.target.value })}
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                      </td>
                      <td className="py-1 px-2 text-center">
                        <input
                          type="checkbox"
                          checked={col.nullable}
                          disabled={col.is_primary_key}
                          onChange={(e) => updateCol(idx, { nullable: e.target.checked })}
                        />
                      </td>
                      <td className="py-1 px-2 text-center">
                        <button
                          type="button"
                          onClick={() =>
                            updateCol(idx, {
                              is_primary_key: !col.is_primary_key,
                              nullable: !col.is_primary_key ? false : col.nullable,
                            })
                          }
                          className={`p-1 rounded cursor-pointer ${
                            col.is_primary_key
                              ? 'text-[var(--accent-warning)] bg-[var(--accent-warning)]/15'
                              : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
                          }`}
                          title="设为主键列"
                        >
                          <KeyRound className="w-3.5 h-3.5" />
                        </button>
                      </td>
                      <td className="py-1 px-2 text-center">
                        <input
                          type="checkbox"
                          checked={!col.generated_expr && col.auto_increment}
                          disabled={Boolean(col.generated_expr)}
                          onChange={(e) => updateCol(idx, { auto_increment: e.target.checked })}
                          title={col.generated_expr ? '生成列不支持自增' : '设为自增列'}
                        />
                      </td>
                      <td className="py-1 px-2">
                        {col.generated_expr || genColEditingIdx[idx] ? (
                          <div className="flex items-center gap-1">
                            <span
                              className="px-1 py-0.5 rounded bg-violet-500/15 text-violet-300 font-mono-code text-[10px] shrink-0"
                              title="生成列 / 计算列（GENERATED ALWAYS AS (...)）"
                            >
                              AS
                            </span>
                            <input
                              type="text"
                              value={col.generated_expr ?? ''}
                              onChange={(e) =>
                                updateCol(idx, {
                                  generated_expr: e.target.value,
                                  default_expr: undefined,
                                  auto_increment: false,
                                  generated_stored:
                                    indexCaps.family === 'pg' ? true : (col.generated_stored ?? true),
                                })
                              }
                              placeholder="如 price * qty"
                              className="flex-1 min-w-[90px] px-1.5 py-1 rounded border border-violet-500/40 bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-violet-400"
                            />
                            {indexCaps.family !== 'pg' && indexCaps.family !== 'oracle' && (
                              <button
                                type="button"
                                onClick={() =>
                                  updateCol(idx, { generated_stored: !(col.generated_stored ?? false) })
                                }
                                className="px-1 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-elevated)] font-mono-code text-[9.5px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
                                title="切换存储方式（STORED / PERSISTED 落盘 vs VIRTUAL 实时计算）"
                              >
                                {col.generated_stored
                                  ? indexCaps.family === 'mssql'
                                    ? 'PERSISTED'
                                    : 'STORED'
                                  : 'VIRTUAL'}
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={() => {
                                updateCol(idx, { generated_expr: undefined, generated_stored: false });
                                setGenColEditingIdx((prev) => ({ ...prev, [idx]: false }));
                              }}
                              className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
                              title="取消生成列，切换回普通默认值"
                            >
                              <X className="w-3 h-3" />
                            </button>
                          </div>
                        ) : (
                          <div className="flex items-center gap-1">
                            <input
                              type="text"
                              value={col.default_expr ?? ''}
                              onChange={(e) =>
                                updateCol(idx, { default_expr: e.target.value === '' ? undefined : e.target.value })
                              }
                              placeholder="如 0 / '' / CURRENT_TIMESTAMP"
                              className="flex-1 min-w-[90px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
                            />
                            <button
                              type="button"
                              onClick={() => {
                                setGenColEditingIdx((prev) => ({ ...prev, [idx]: true }));
                                updateCol(idx, {
                                  default_expr: undefined,
                                  auto_increment: false,
                                  generated_stored: indexCaps.family === 'pg' ? true : col.generated_stored,
                                });
                              }}
                              className="px-1 py-0.5 rounded border border-transparent hover:border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] font-mono-code text-[10px] text-[var(--text-muted)] hover:text-violet-400 cursor-pointer shrink-0"
                              title="切换为生成列 / 计算列（GENERATED ALWAYS AS (...)）"
                            >
                              fx
                            </button>
                          </div>
                        )}
                      </td>
                      <td className="py-1 px-2">
                        <input
                          type="text"
                          value={col.comment ?? ''}
                          onChange={(e) => updateCol(idx, { comment: e.target.value })}
                          placeholder="列说明"
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                      </td>
                      <td className="py-1 px-2">
                        <div className="flex items-center justify-center gap-0.5">
                          <button
                            type="button"
                            disabled={idx === 0}
                            onClick={() => moveCol(idx, -1)}
                            className="p-1 rounded hover:bg-[var(--bg-hover)] disabled:opacity-30 cursor-pointer"
                            title="上移"
                          >
                            <ArrowUp className="w-3 h-3" />
                          </button>
                          <button
                            type="button"
                            disabled={idx === draft.columns.length - 1}
                            onClick={() => moveCol(idx, 1)}
                            className="p-1 rounded hover:bg-[var(--bg-hover)] disabled:opacity-30 cursor-pointer"
                            title="下移"
                          >
                            <ArrowDown className="w-3 h-3" />
                          </button>
                          <button
                            type="button"
                            onClick={() => removeCol(idx)}
                            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                            title="删除列"
                          >
                            <Trash2 className="w-3.5 h-3.5" />
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <button
              type="button"
              onClick={addCol}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              添加字段列
            </button>
          </div>
        ) : subTab === 'indexes' ? (
          <div className="space-y-2.5">
            {draft.indexes
              .map((idxObj, origPos) => ({ idxObj, origPos }))
              .filter(({ idxObj }) => !idxObj.primary)
              .map(({ idxObj, origPos }) => {
                const curType = (idxObj.index_type || indexCaps.defaultType || '').toUpperCase();
                const uniqueDisabled = isUniqueDisabledForType(curType);
                const typeOptions = [...indexCaps.types];
                if (curType && !typeOptions.some((o) => o.value.toUpperCase() === curType)) {
                  typeOptions.push({ value: curType, label: curType });
                }
                const exprDraft = indexExprInputs[origPos] ?? '';
                const addExprKey = () => {
                  const v = exprDraft.trim();
                  if (!v) return;
                  updateIndexAt(origPos, (it) => ({ ...it, columns: [...it.columns, v] }));
                  setIndexExprInputs((prev) => ({ ...prev, [origPos]: '' }));
                };

                return (
                  <div
                    key={origPos}
                    className="space-y-2 p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs"
                  >
                    {/* 第一行：索引名、索引类型、唯一/并发选项、删除 */}
                    <div className="flex flex-wrap items-center gap-2">
                      <input
                        type="text"
                        value={idxObj.name}
                        onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, name: e.target.value }))}
                        placeholder="索引名"
                        className="w-48 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
                      />

                      {indexCaps.types.length > 0 && (
                        <select
                          value={curType || indexCaps.defaultType}
                          onChange={(e) => {
                            const nextType = e.target.value;
                            const nextUp = nextType.toUpperCase();
                            updateIndexAt(origPos, (it) => {
                              let nextOp = it.op_class;
                              let nextWith = it.with_params;
                              if (nextUp === 'HNSW') {
                                if (!nextOp && indexCaps.family === 'pg') nextOp = 'vector_cosine_ops';
                                if (!nextWith || nextWith.length === 0) {
                                  nextWith = [
                                    { key: 'm', value: '16' },
                                    { key: 'ef_construction', value: '64' },
                                  ];
                                }
                              } else if (nextUp === 'IVFFLAT') {
                                if (!nextOp && indexCaps.family === 'pg') nextOp = 'vector_cosine_ops';
                                if (!nextWith || nextWith.length === 0) {
                                  nextWith = [{ key: 'lists', value: '100' }];
                                }
                              } else if (nextUp === 'VECTOR') {
                                if (!nextOp) {
                                  nextOp = indexCaps.family === 'oracle' ? 'COSINE' : 'cosine';
                                }
                              }
                              return {
                                ...it,
                                index_type: nextType,
                                op_class: nextOp,
                                with_params: nextWith,
                                unique: isUniqueDisabledForType(nextType) ? false : it.unique,
                              };
                            });
                          }}
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
                          title="索引算法 / 类型（含 HNSW / IVFFlat / 空间 / 全文等）"
                        >
                          {typeOptions.map((opt) => (
                            <option key={opt.value} value={opt.value}>
                              {opt.label}
                            </option>
                          ))}
                        </select>
                      )}

                      <label
                        className={`inline-flex items-center gap-1.5 ${
                          uniqueDisabled ? 'opacity-45 cursor-not-allowed' : 'cursor-pointer'
                        }`}
                        title={uniqueDisabled ? '当前索引类型不支持 UNIQUE 约束' : '唯一索引'}
                      >
                        <input
                          type="checkbox"
                          checked={!uniqueDisabled && idxObj.unique}
                          disabled={uniqueDisabled}
                          onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, unique: e.target.checked }))}
                        />
                        唯一
                      </label>

                      {indexCaps.supportsConcurrently && (
                        <label
                          className="inline-flex items-center gap-1.5 cursor-pointer text-[var(--text-secondary)]"
                          title="CONCURRENTLY：在线并发建索引不阻塞表读写（不能在显式事务块内执行）"
                        >
                          <input
                            type="checkbox"
                            checked={Boolean(idxObj.concurrently)}
                            onChange={(e) =>
                              updateIndexAt(origPos, (it) => ({ ...it, concurrently: e.target.checked }))
                            }
                          />
                          CONCURRENTLY（不锁表）
                        </label>
                      )}

                      <div className="flex-1" />

                      <button
                        type="button"
                        onClick={() =>
                          setDraft((prev) => ({ ...prev, indexes: prev.indexes.filter((_, i) => i !== origPos) }))
                        }
                        className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                        title="删除索引"
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>

                    {/* 第二行：索引列可视化选择器（支持 ASC/DESC 切换与表达式键） */}
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-[11px] text-[var(--text-muted)] shrink-0">索引列：</span>
                      {idxObj.columns.map((colKey, colIdx) => {
                        const isExpr = colKey.includes('(');
                        return (
                          <span
                            key={`${colKey}-${colIdx}`}
                            className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-[var(--bg-elevated)] border border-[var(--border-subtle)] font-mono-code text-[11px]"
                          >
                            <span>{colKey}</span>
                            {!isExpr && (
                              <button
                                type="button"
                                onClick={() =>
                                  updateIndexAt(origPos, (it) => ({
                                    ...it,
                                    columns: it.columns.map((c, ci) =>
                                      ci === colIdx ? toggleIndexColDirection(c) : c,
                                    ),
                                  }))
                                }
                                className="px-1 rounded text-[10px] text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                                title="点击切换 ASC / DESC 排序方向"
                              >
                                {colKey.toUpperCase().endsWith(' DESC') ? '↓' : '↑'}
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={() =>
                                updateIndexAt(origPos, (it) => ({
                                  ...it,
                                  columns: it.columns.filter((_, ci) => ci !== colIdx),
                                }))
                              }
                              className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                              title="移除该列"
                            >
                              <X className="w-3 h-3" />
                            </button>
                          </span>
                        );
                      })}

                      <select
                        value=""
                        onChange={(e) => {
                          const picked = e.target.value;
                          if (!picked) return;
                          updateIndexAt(origPos, (it) => ({
                            ...it,
                            columns: it.columns.includes(picked) ? it.columns : [...it.columns, picked],
                          }));
                        }}
                        className="px-1.5 py-0.5 rounded border border-dashed border-[var(--border-strong)] bg-[var(--bg-input)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
                      >
                        <option value="">+ 选择表列</option>
                        {currentColNames.map((cn) => (
                          <option key={cn} value={cn}>
                            {cn}
                          </option>
                        ))}
                      </select>

                      <div className="inline-flex items-center gap-1">
                        <input
                          type="text"
                          value={exprDraft}
                          onChange={(e) => setIndexExprInputs((prev) => ({ ...prev, [origPos]: e.target.value }))}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              addExprKey();
                            }
                          }}
                          placeholder="或输入表达式如 LOWER(email) 回车"
                          className="w-52 px-2 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                        {exprDraft.trim() && (
                          <button
                            type="button"
                            onClick={addExprKey}
                            className="px-1.5 py-0.5 rounded bg-[var(--accent-primary)] text-white text-[10px] cursor-pointer"
                          >
                            添加
                          </button>
                        )}
                      </div>
                    </div>

                    {/* 第三行：条件索引 WHERE 谓词 + 可选索引注释 */}
                    <div className="flex flex-wrap items-center gap-2">
                      {indexCaps.supportsWhere ? (
                        <div className="flex-1 min-w-[240px] flex items-center gap-1.5">
                          <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-amber-500/12 text-amber-400 font-mono-code text-[10px] shrink-0">
                            <Filter className="w-3 h-3" />
                            WHERE
                          </span>
                          <input
                            type="text"
                            value={idxObj.where ?? ''}
                            onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, where: e.target.value }))}
                            placeholder="条件索引谓词（可选），如 deleted_at IS NULL"
                            className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                          />
                        </div>
                      ) : (
                        <span className="text-[10.5px] text-[var(--text-muted)]">
                          当前方言不支持条件索引（Partial Index WHERE）
                        </span>
                      )}

                      {indexCaps.supportsTablespace && (
                        <input
                          type="text"
                          list={`ts-list-${tab.id}-tablespaces`}
                          value={idxObj.tablespace ?? ''}
                          onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, tablespace: e.target.value }))}
                          placeholder="索引表空间（可选）"
                          title="指定该索引存储的表空间（留空使用默认表空间）"
                          className="w-40 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                      )}

                      {indexCaps.supportsComment && (
                        <input
                          type="text"
                          value={idxObj.comment ?? ''}
                          onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, comment: e.target.value }))}
                          placeholder="索引注释（可选）"
                          className="w-52 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                      )}

                      {indexCaps.family !== 'sqlite' && (
                        <button
                          type="button"
                          onClick={() =>
                            setExpandedAdvIndexes((prev) => ({ ...prev, [origPos]: !prev[origPos] }))
                          }
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10.5px] text-[var(--text-secondary)] cursor-pointer"
                          title="配置操作符类（如 vector_cosine_ops / gist_geometry_ops_2d）与 WITH 算法参数"
                        >
                          {expandedAdvIndexes[origPos] ||
                          isVectorIndexType(curType) ||
                          Boolean(idxObj.op_class) ||
                          (idxObj.with_params?.length ?? 0) > 0
                            ? '操作符类 / WITH 参数'
                            : '+ 操作符类 / 参数'}
                        </button>
                      )}
                    </div>

                    {/* 第四行：向量/空间/高级索引专属 OpClass（操作符类或距离度量）+ WITH (...) 参数 */}
                    {(isVectorIndexType(curType) ||
                      curType === 'GIST' ||
                      curType === 'SPGIST' ||
                      Boolean(idxObj.op_class) ||
                      (idxObj.with_params?.length ?? 0) > 0 ||
                      expandedAdvIndexes[origPos]) && (
                      <div className="p-2.5 rounded-md border border-cyan-500/25 bg-[var(--bg-canvas)] space-y-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-[11px] font-medium text-cyan-400 shrink-0">
                            {indexCaps.family === 'pg' ? '操作符类 (OpClass)：' : '距离度量 (DISTANCE)：'}
                          </span>
                          <select
                            value={idxObj.op_class ?? ''}
                            onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, op_class: e.target.value }))}
                            className="min-w-[220px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-[11px]"
                          >
                            <option value="">（默认 / 不指定）</option>
                            {indexCaps.family === 'pg' ? (
                              <>
                                <optgroup label="向量距离操作符类（Kingbase V9R1 / pgvector）">
                                  {[
                                    ...PG_DEFAULT_VECTOR_OPS,
                                    ...(sessionFeatures?.vector_op_classes ?? [])
                                      .filter((oc) => !PG_DEFAULT_VECTOR_OPS.some((d) => d.value === oc))
                                      .map((oc) => ({ value: oc, label: `${oc}（已探测扩展）` })),
                                  ].map((opt) => (
                                    <option key={opt.value} value={opt.value}>
                                      {opt.label}
                                    </option>
                                  ))}
                                </optgroup>
                                <optgroup label="空间 / 全文 / JSONB 操作符类">
                                  {PG_SPATIAL_TRGM_OPS.map((opt) => (
                                    <option key={opt.value} value={opt.value}>
                                      {opt.label}
                                    </option>
                                  ))}
                                </optgroup>
                              </>
                            ) : (
                              <>
                                <option value={indexCaps.family === 'oracle' ? 'COSINE' : 'cosine'}>
                                  cosine（余弦距离 · 推荐）
                                </option>
                                <option value={indexCaps.family === 'oracle' ? 'EUCLIDEAN' : 'euclidean'}>
                                  euclidean / l2（欧氏距离）
                                </option>
                                <option value={indexCaps.family === 'oracle' ? 'DOT' : 'inner_product'}>
                                  dot / inner_product（内积）
                                </option>
                              </>
                            )}
                          </select>
                          <input
                            type="text"
                            value={idxObj.op_class ?? ''}
                            onChange={(e) => updateIndexAt(origPos, (it) => ({ ...it, op_class: e.target.value }))}
                            placeholder="或手输自定义操作符类 / 距离函数"
                            className="flex-1 min-w-[160px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                          />
                        </div>

                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-[11px] text-[var(--text-secondary)] shrink-0">WITH 算法参数：</span>
                          {(idxObj.with_params ?? []).map((wp: StorageParam, wpIdx: number) => (
                            <span
                              key={wpIdx}
                              className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-surface)] border border-[var(--border-subtle)]"
                            >
                              <input
                                type="text"
                                value={wp.key}
                                onChange={(e) =>
                                  updateIndexAt(origPos, (it) => ({
                                    ...it,
                                    with_params: (it.with_params ?? []).map((p, pi) =>
                                      pi === wpIdx ? { ...p, key: e.target.value } : p,
                                    ),
                                  }))
                                }
                                placeholder="m"
                                className="w-24 px-1 py-0.5 bg-transparent font-mono-code text-[11px] focus:outline-none"
                              />
                              <span className="text-[var(--text-muted)]">=</span>
                              <input
                                type="text"
                                value={wp.value}
                                onChange={(e) =>
                                  updateIndexAt(origPos, (it) => ({
                                    ...it,
                                    with_params: (it.with_params ?? []).map((p, pi) =>
                                      pi === wpIdx ? { ...p, value: e.target.value } : p,
                                    ),
                                  }))
                                }
                                placeholder="16"
                                className="w-16 px-1 py-0.5 bg-transparent font-mono-code text-[11px] focus:outline-none"
                              />
                              <button
                                type="button"
                                onClick={() =>
                                  updateIndexAt(origPos, (it) => ({
                                    ...it,
                                    with_params: (it.with_params ?? []).filter((_, pi) => pi !== wpIdx),
                                  }))
                                }
                                className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                              >
                                <X className="w-3 h-3" />
                              </button>
                            </span>
                          ))}
                          <button
                            type="button"
                            onClick={() =>
                              updateIndexAt(origPos, (it) => ({
                                ...it,
                                with_params: [...(it.with_params ?? []), { key: '', value: '' }],
                              }))
                            }
                            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] text-[10.5px] text-[var(--text-secondary)] cursor-pointer"
                          >
                            <Plus className="w-3 h-3" />
                            参数
                          </button>
                          {curType === 'HNSW' && (
                            <span className="text-[10.5px] text-[var(--text-muted)]">
                              提示：常用 m=16（连边数）, ef_construction=64（建图宽度）
                            </span>
                          )}
                          {curType === 'IVFFLAT' && (
                            <span className="text-[10.5px] text-[var(--text-muted)]">
                              提示：常用 lists=100（聚类数，建议约为 √行数）
                            </span>
                          )}
                        </div>
                      </div>
                    )}
                  </div>
                );
              })}
            <button
              type="button"
              onClick={addIndex}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              添加索引
            </button>
          </div>
        ) : subTab === 'fks' ? (
          <div className="space-y-2.5">
            {draft.foreign_keys.map((fk, idx) => {
              const refKey = `${fk.ref_schema || tab.schema || ''}::${fk.ref_table}`.toLowerCase();
              const refColOptions = refColsCache[refKey] ?? [];
              const updateFK = (patch: Partial<ForeignKeyDef>) =>
                setDraft((prev) => ({
                  ...prev,
                  foreign_keys: prev.foreign_keys.map((it, i) => (i === idx ? { ...it, ...patch } : it)),
                }));

              return (
                <div
                  key={idx}
                  className="space-y-2 p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs"
                >
                  <div className="flex flex-wrap items-center gap-2">
                    <input
                      type="text"
                      value={fk.name}
                      onChange={(e) => updateFK({ name: e.target.value })}
                      placeholder="外键名"
                      className="w-44 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                    />
                    <input
                      type="text"
                      list={`ref-tables-${tab.id}`}
                      value={fk.ref_table}
                      onChange={(e) => {
                        const nextRef = e.target.value;
                        updateFK({ ref_table: nextRef });
                        if (availableTables.includes(nextRef.trim())) {
                          void ensureRefTableColumns(nextRef.trim(), fk.ref_schema);
                        }
                      }}
                      onBlur={() => {
                        if (fk.ref_table.trim()) void ensureRefTableColumns(fk.ref_table, fk.ref_schema);
                      }}
                      placeholder="引用表名"
                      className="w-44 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                    />
                    <select
                      value={fk.on_delete || 'NO ACTION'}
                      onChange={(e) => updateFK({ on_delete: e.target.value })}
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                      title="ON DELETE 规则"
                    >
                      {['NO ACTION', 'CASCADE', 'SET NULL', 'RESTRICT'].map((r) => (
                        <option key={r} value={r}>
                          ON DELETE: {r}
                        </option>
                      ))}
                    </select>
                    <select
                      value={fk.on_update || 'NO ACTION'}
                      onChange={(e) => updateFK({ on_update: e.target.value })}
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                      title="ON UPDATE 规则"
                    >
                      {['NO ACTION', 'CASCADE', 'SET NULL', 'RESTRICT'].map((r) => (
                        <option key={r} value={r}>
                          ON UPDATE: {r}
                        </option>
                      ))}
                    </select>
                    <div className="flex-1" />
                    <button
                      type="button"
                      onClick={() =>
                        setDraft((prev) => ({ ...prev, foreign_keys: prev.foreign_keys.filter((_, i) => i !== idx) }))
                      }
                      className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                      title="删除外键"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>

                  {/* 本表列 ↔ 引用列可视化映射 */}
                  <div className="flex flex-wrap items-center gap-2 text-[11px]">
                    <div className="flex flex-wrap items-center gap-1 flex-1 min-w-[200px]">
                      <span className="text-[var(--text-muted)] shrink-0">本表列：</span>
                      {fk.columns.map((c, ci) => (
                        <span
                          key={`${c}-${ci}`}
                          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] font-mono-code"
                        >
                          {c}
                          <button
                            type="button"
                            onClick={() => updateFK({ columns: fk.columns.filter((_, i) => i !== ci) })}
                            className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </span>
                      ))}
                      <select
                        value=""
                        onChange={(e) => {
                          if (!e.target.value) return;
                          updateFK({
                            columns: fk.columns.includes(e.target.value)
                              ? fk.columns
                              : [...fk.columns, e.target.value],
                          });
                        }}
                        className="px-1.5 py-0.5 rounded border border-dashed border-[var(--border-strong)] bg-[var(--bg-input)] text-[11px] cursor-pointer"
                      >
                        <option value="">+ 本表列</option>
                        {currentColNames.map((cn) => (
                          <option key={cn} value={cn}>
                            {cn}
                          </option>
                        ))}
                      </select>
                    </div>

                    <span className="text-[var(--text-muted)]">→</span>

                    <div className="flex flex-wrap items-center gap-1 flex-1 min-w-[200px]">
                      <span className="text-[var(--text-muted)] shrink-0">引用列：</span>
                      {fk.ref_columns.map((c, ci) => (
                        <span
                          key={`${c}-${ci}`}
                          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] font-mono-code"
                        >
                          {c}
                          <button
                            type="button"
                            onClick={() => updateFK({ ref_columns: fk.ref_columns.filter((_, i) => i !== ci) })}
                            className="text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                          >
                            <X className="w-3 h-3" />
                          </button>
                        </span>
                      ))}
                      {refColOptions.length > 0 ? (
                        <select
                          value=""
                          onChange={(e) => {
                            if (!e.target.value) return;
                            updateFK({
                              ref_columns: fk.ref_columns.includes(e.target.value)
                                ? fk.ref_columns
                                : [...fk.ref_columns, e.target.value],
                            });
                          }}
                          className="px-1.5 py-0.5 rounded border border-dashed border-[var(--border-strong)] bg-[var(--bg-input)] text-[11px] cursor-pointer"
                        >
                          <option value="">+ 引用列</option>
                          {refColOptions.map((cn) => (
                            <option key={cn} value={cn}>
                              {cn}
                            </option>
                          ))}
                        </select>
                      ) : (
                        <input
                          type="text"
                          value={fk.ref_columns.join(', ')}
                          onChange={(e) =>
                            updateFK({
                              ref_columns: e.target.value
                                .split(',')
                                .map((s) => s.trim())
                                .filter(Boolean),
                            })
                          }
                          placeholder="引用列（逗号分隔）"
                          className="w-36 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                        />
                      )}
                    </div>
                  </div>
                </div>
              );
            })}
            <datalist id={`ref-tables-${tab.id}`}>
              {availableTables.map((t) => (
                <option key={t} value={t} />
              ))}
            </datalist>
            <button
              type="button"
              onClick={addFK}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              添加外键约束
            </button>
          </div>
        ) : subTab === 'checks' ? (
          <div className="space-y-2.5">
            {draft.checks.map((chk, idx) => (
              <div
                key={idx}
                className="flex items-center gap-2 p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs"
              >
                <input
                  type="text"
                  value={chk.name}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      checks: prev.checks.map((it, i) => (i === idx ? { ...it, name: e.target.value } : it)),
                    }))
                  }
                  placeholder="检查约束名"
                  className="w-44 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                <input
                  type="text"
                  value={chk.expression}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      checks: prev.checks.map((it, i) => (i === idx ? { ...it, expression: e.target.value } : it)),
                    }))
                  }
                  placeholder="布尔表达式，例如 price >= 0"
                  className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                <button
                  type="button"
                  onClick={() =>
                    setDraft((prev) => ({ ...prev, checks: prev.checks.filter((_, i) => i !== idx) }))
                  }
                  className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </div>
            ))}
            <button
              type="button"
              onClick={addCheck}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
              添加检查约束
            </button>
          </div>
        ) : subTab === 'partition' ? (
          <TablePartitionPanel
            draft={draft}
            mode={mode}
            family={indexCaps.family}
            currentSchema={tab.schema}
            availableTables={availableTableSummaries}
            tablespaces={tablespaces}
            datalistPrefix={`ts-list-${tab.id}`}
            onChange={setDraft}
          />
        ) : subTab === 'options' ? (
          <TableOptionsPanel
            draft={draft}
            family={indexCaps.family}
            tablespaces={tablespaces}
            datalistPrefix={`ts-list-${tab.id}`}
            onChange={setDraft}
          />
        ) : (
          <div className="space-y-3">
            {plan?.warnings && plan.warnings.length > 0 && (
              <div className="p-3 rounded-lg border border-amber-500/40 bg-amber-500/12 text-xs text-[var(--accent-warning)] space-y-1">
                <div className="font-semibold flex items-center gap-1.5">
                  <AlertTriangle className="w-4 h-4" />
                  {plan.requires_rebuild ? '注意：将执行整表重建迁移' : 'DDL 风险提示'}
                </div>
                {plan.warnings.map((w, i) => (
                  <div key={i}>• {w}</div>
                ))}
              </div>
            )}
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11px] text-[var(--text-secondary)]">
                {plan && plan.statements.length > 0
                  ? `共生成 ${plan.statements.length} 条正向 DDL 语句（点击「保存并应用」直接执行，或发往 SQL 编辑器微调）`
                  : '点击右上角「预览 DDL」生成当前草稿对应的正向 SQL'}
              </span>
              {plan && plan.statements.length > 0 && (
                <div className="flex items-center gap-1.5">
                  <button
                    type="button"
                    onClick={async () => {
                      const sqlText = `${plan.statements.join(';\n\n')};`;
                      const ok = await safeCopyText(sqlText);
                      if (ok) toast.success('已复制完整 DDL 到剪贴板');
                      else openTextOutputTab(`${draft.name || 'table'}.ddl.sql`, sqlText, 'sql');
                    }}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
                  >
                    <Copy className="w-3.5 h-3.5" />
                    复制 DDL
                  </button>
                  <button
                    type="button"
                    onClick={handleOpenDDLInEditor}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs border border-[var(--accent-primary)]/45 bg-[var(--accent-primary)]/12 hover:bg-[var(--accent-primary)]/20 text-[var(--accent-primary)] font-medium cursor-pointer"
                  >
                    <FileCode2 className="w-3.5 h-3.5" />
                    在 SQL 编辑器打开
                  </button>
                </div>
              )}
            </div>
            <pre className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-xs leading-relaxed whitespace-pre-wrap select-text">
              {plan && plan.statements.length > 0
                ? plan.statements.join(';\n\n') + ';'
                : '-- 当前未检测到需要执行的 DDL 语句（点击右上角「预览 DDL」刷新）'}
            </pre>
          </div>
        )}
      </div>
    </div>
  );
}
