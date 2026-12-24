import { useMemo, useState } from 'react';
import {
  AlertTriangle,
  CalendarPlus,
  Database,
  GitBranch,
  HardDrive,
  Info,
  Layers,
  Plus,
  Sparkles,
  Trash2,
  Unlink,
} from 'lucide-react';
import type {
  PartitionChildDef,
  StorageParam,
  TablePartitionDef,
  TableSchema,
  TableSummary,
  TablespaceInfo,
} from '@/shared/api/types';

export type DesignerDialectFamily = 'pg' | 'mysql' | 'mssql' | 'oracle' | 'sqlite';

const PG_STORAGE_PRESETS: Array<{ key: string; value: string; hint: string }> = [
  { key: 'fillfactor', value: '80', hint: '页填充因子（高更新表推荐 70~90）' },
  { key: 'autovacuum_enabled', value: 'true', hint: '是否启用自动清理' },
  { key: 'toast_tuple_target', value: '128', hint: 'TOAST 压缩阈值（字节）' },
  { key: 'parallel_workers', value: '4', hint: '并行扫描工作进程数' },
];

const MYSQL_ENGINES = ['InnoDB', 'MyISAM', 'MEMORY', 'ARCHIVE', 'CSV'];
const MYSQL_CHARSETS = ['utf8mb4', 'utf8mb3', 'gbk', 'gb18030', 'latin1', 'ascii'];
const MYSQL_COLLATIONS = [
  'utf8mb4_0900_ai_ci',
  'utf8mb4_unicode_ci',
  'utf8mb4_general_ci',
  'utf8mb4_bin',
  'gbk_chinese_ci',
  'latin1_swedish_ci',
];

function pad2(n: number): string {
  return n < 10 ? `0${n}` : String(n);
}

/** 根据起始日期、粒度与数量批量生成规范时间范围子分区（左闭右开） */
function generateTimePartitions(opts: {
  tableName: string;
  schema: string;
  granularity: 'month' | 'day' | 'year';
  startDate: string; // YYYY-MM-DD
  count: number;
  withTimeSuffix: boolean;
  tablespace: string;
  isPG: boolean;
}): PartitionChildDef[] {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(opts.startDate.trim());
  if (!m) return [];
  const y0 = Number(m[1]);
  const m0 = Number(m[2]) - 1;
  const d0 = Number(m[3]);
  const baseName = (opts.tableName || 'tbl').trim();
  const suffix = opts.withTimeSuffix ? ' 00:00:00' : '';
  const total = Math.max(1, Math.min(60, opts.count));

  const out: PartitionChildDef[] = [];
  for (let i = 0; i < total; i++) {
    let fromDate: Date;
    let toDate: Date;
    let nameSuffix: string;
    if (opts.granularity === 'year') {
      fromDate = new Date(Date.UTC(y0 + i, 0, 1));
      toDate = new Date(Date.UTC(y0 + i + 1, 0, 1));
      nameSuffix = String(fromDate.getUTCFullYear());
    } else if (opts.granularity === 'day') {
      fromDate = new Date(Date.UTC(y0, m0, d0 + i));
      toDate = new Date(Date.UTC(y0, m0, d0 + i + 1));
      nameSuffix = `${fromDate.getUTCFullYear()}${pad2(fromDate.getUTCMonth() + 1)}${pad2(fromDate.getUTCDate())}`;
    } else {
      fromDate = new Date(Date.UTC(y0, m0 + i, 1));
      toDate = new Date(Date.UTC(y0, m0 + i + 1, 1));
      nameSuffix = `${fromDate.getUTCFullYear()}${pad2(fromDate.getUTCMonth() + 1)}`;
    }

    const fmt = (dt: Date) =>
      `'${dt.getUTCFullYear()}-${pad2(dt.getUTCMonth() + 1)}-${pad2(dt.getUTCDate())}${suffix}'`;

    out.push({
      schema: opts.isPG ? opts.schema || undefined : undefined,
      name: opts.isPG ? `${baseName}_${nameSuffix}` : `p${nameSuffix}`,
      bound_kind: 'range',
      range_from: opts.isPG ? fmt(fromDate) : undefined,
      range_to: fmt(toDate),
      tablespace: opts.tablespace || undefined,
      existing: false,
    });
  }
  return out;
}

/** 从简单分区表达式中提取缺失于当前主键的分区键列名（PG / Kingbase 防呆校验用） */
export function findMissingPGPartitionPKCols(draft: TableSchema): string[] {
  const part = draft.partition;
  if (!part || part.mode !== 'parent') return [];
  const expr = (part.expression || '').trim();
  if (!expr || expr.includes('(')) return [];
  const pks = draft.columns.filter((c) => c.is_primary_key && c.name.trim()).map((c) => c.name.trim().toLowerCase());
  if (pks.length === 0) return [];
  const pkSet = new Set(pks);
  const colNamesMap = new Map(draft.columns.map((c) => [c.name.trim().toLowerCase(), c.name.trim()]));

  const missing: string[] = [];
  for (const partItem of expr.split(',')) {
    const token = partItem.trim().replace(/^["`[\]]+|["`[\]]+$/g, '').split(/\s+/)[0] ?? '';
    const low = token.toLowerCase();
    if (low && colNamesMap.has(low) && !pkSet.has(low)) {
      missing.push(colNamesMap.get(low)!);
    }
  }
  return missing;
}

export interface TableOptionsPanelProps {
  draft: TableSchema;
  family: DesignerDialectFamily;
  tablespaces: TablespaceInfo[];
  datalistPrefix: string;
  onChange: (updater: (prev: TableSchema) => TableSchema) => void;
}

/** 表选项（存储引擎 / 字符集 / 表空间 / UNLOGGED / WITH 存储参数）可视化面板 */
export function TableOptionsPanel({
  draft,
  family,
  tablespaces,
  datalistPrefix,
  onChange,
}: TableOptionsPanelProps) {
  const supportsTablespace = family === 'pg' || family === 'oracle' || family === 'mysql';
  const isPG = family === 'pg';
  const isMySQL = family === 'mysql';
  const storageParams = draft.storage_params ?? [];

  const setStorageParams = (next: StorageParam[]) => {
    onChange((prev) => ({ ...prev, storage_params: next }));
  };

  const addStorageParam = (key = '', value = '') => {
    if (key && storageParams.some((p) => p.key.toLowerCase() === key.toLowerCase())) return;
    setStorageParams([...storageParams, { key, value }]);
  };

  return (
    <div className="space-y-4 max-w-4xl text-xs">
      {/* 表空间配置（PG / Kingbase / Oracle / 达梦 / MySQL） */}
      {supportsTablespace && (
        <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 font-semibold text-[var(--text-primary)]">
              <HardDrive className="w-4 h-4 text-[var(--accent-primary)]" />
              表空间（TABLESPACE）
            </div>
            <span className="text-[11px] text-[var(--text-muted)]">
              {tablespaces.length > 0 ? `已检测到 ${tablespaces.length} 个可用表空间` : '留空则使用数据库默认表空间'}
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {tablespaces.length > 0 && (
              <select
                value={tablespaces.some((t) => t.name === (draft.tablespace ?? '')) ? draft.tablespace ?? '' : '__custom__'}
                onChange={(e) => {
                  const v = e.target.value;
                  if (v === '__custom__') return;
                  onChange((prev) => ({ ...prev, tablespace: v }));
                }}
                className="min-w-[200px] px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
              >
                <option value="">（使用默认表空间）</option>
                {tablespaces.map((ts) => (
                  <option key={ts.name} value={ts.name}>
                    {ts.name}
                    {ts.location ? ` — ${ts.location}` : ''}
                  </option>
                ))}
                {draft.tablespace && !tablespaces.some((t) => t.name === draft.tablespace) && (
                  <option value="__custom__">自定义：{draft.tablespace}</option>
                )}
              </select>
            )}

            <input
              type="text"
              list={`${datalistPrefix}-tablespaces`}
              value={draft.tablespace ?? ''}
              onChange={(e) => onChange((prev) => ({ ...prev, tablespace: e.target.value }))}
              placeholder={isPG ? '可选：如 pg_default 或自定义表空间名' : '可选：输入表空间名'}
              className="flex-1 min-w-[220px] px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
            {draft.tablespace && (
              <button
                type="button"
                onClick={() => onChange((prev) => ({ ...prev, tablespace: '' }))}
                className="px-2 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
              >
                恢复默认
              </button>
            )}
          </div>
          <p className="text-[11px] text-[var(--text-muted)]">
            {family === 'oracle'
              ? '建表将输出 TABLESPACE 子句；修改已有表表空间将生成 ALTER TABLE ... MOVE TABLESPACE（注意锁表与索引重建）。'
              : isPG
                ? '建表将输出 TABLESPACE 子句；修改已有表表空间将生成 ALTER TABLE ... SET TABLESPACE。索引页签也支持为二级索引单独指定索引表空间。'
                : '仅在使用 InnoDB 通用表空间时填写；普通独立表空间场景请保持留空。'}
          </p>
        </section>
      )}

      {/* MySQL 专属存储引擎 / 字符集 / 排序规则 */}
      {isMySQL && (
        <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-3">
          <div className="flex items-center gap-1.5 font-semibold text-[var(--text-primary)]">
            <Database className="w-4 h-4 text-[var(--accent-primary)]" />
            MySQL 存储引擎与字符集
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <label className="space-y-1">
              <span className="block text-[11px] text-[var(--text-secondary)]">存储引擎（ENGINE）</span>
              <input
                type="text"
                list={`${datalistPrefix}-engines`}
                value={draft.engine ?? ''}
                onChange={(e) => onChange((prev) => ({ ...prev, engine: e.target.value }))}
                placeholder="InnoDB"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
              />
              <datalist id={`${datalistPrefix}-engines`}>
                {MYSQL_ENGINES.map((eng) => (
                  <option key={eng} value={eng} />
                ))}
              </datalist>
            </label>

            <label className="space-y-1">
              <span className="block text-[11px] text-[var(--text-secondary)]">默认字符集（CHARSET）</span>
              <input
                type="text"
                list={`${datalistPrefix}-charsets`}
                value={draft.charset ?? ''}
                onChange={(e) => onChange((prev) => ({ ...prev, charset: e.target.value }))}
                placeholder="utf8mb4"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
              />
              <datalist id={`${datalistPrefix}-charsets`}>
                {MYSQL_CHARSETS.map((cs) => (
                  <option key={cs} value={cs} />
                ))}
              </datalist>
            </label>

            <label className="space-y-1">
              <span className="block text-[11px] text-[var(--text-secondary)]">排序规则（COLLATE）</span>
              <input
                type="text"
                list={`${datalistPrefix}-collations`}
                value={draft.collation ?? ''}
                onChange={(e) => onChange((prev) => ({ ...prev, collation: e.target.value }))}
                placeholder="可选，如 utf8mb4_0900_ai_ci"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
              />
              <datalist id={`${datalistPrefix}-collations`}>
                {MYSQL_COLLATIONS.map((cl) => (
                  <option key={cl} value={cl} />
                ))}
              </datalist>
            </label>
          </div>
        </section>
      )}

      {/* PG / Kingbase 专属：UNLOGGED 与 WITH (...) 存储参数 */}
      {isPG && (
        <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-3">
          <div className="flex items-center gap-1.5 font-semibold text-[var(--text-primary)]">
            <Sparkles className="w-4 h-4 text-[var(--accent-primary)]" />
            PostgreSQL / 金仓高级存储选项
          </div>

          <label className="flex items-start gap-2.5 p-2.5 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] cursor-pointer">
            <input
              type="checkbox"
              className="mt-0.5"
              checked={Boolean(draft.unlogged)}
              onChange={(e) => onChange((prev) => ({ ...prev, unlogged: e.target.checked }))}
            />
            <div className="space-y-0.5">
              <div className="font-medium text-[var(--text-primary)]">UNLOGGED 非日志表</div>
              <div className="text-[11px] text-[var(--text-muted)]">
                写入跳过 WAL 日志，显著提升写入吞吐；仅适合中间汇总/缓存数据（数据库异常宕机重启后会被自动截断清空，且不复制到备库）。
              </div>
            </div>
          </label>

          <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="font-medium text-[var(--text-secondary)]">WITH (...) 存储参数</span>
              <div className="flex flex-wrap items-center gap-1.5">
                {PG_STORAGE_PRESETS.map((preset) => (
                  <button
                    key={preset.key}
                    type="button"
                    onClick={() => addStorageParam(preset.key, preset.value)}
                    className="px-2 py-0.5 rounded border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-[11px] font-mono-code text-[var(--text-secondary)] cursor-pointer"
                    title={preset.hint}
                  >
                    + {preset.key}={preset.value}
                  </button>
                ))}
              </div>
            </div>

            {storageParams.length > 0 ? (
              <div className="space-y-1.5">
                {storageParams.map((item, idx) => (
                  <div key={idx} className="flex items-center gap-2">
                    <input
                      type="text"
                      value={item.key}
                      onChange={(e) =>
                        setStorageParams(storageParams.map((p, i) => (i === idx ? { ...p, key: e.target.value } : p)))
                      }
                      placeholder="参数名，如 fillfactor"
                      className="w-52 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
                    />
                    <span className="text-[var(--text-muted)]">=</span>
                    <input
                      type="text"
                      value={item.value}
                      onChange={(e) =>
                        setStorageParams(storageParams.map((p, i) => (i === idx ? { ...p, value: e.target.value } : p)))
                      }
                      placeholder="参数值，如 80"
                      className="w-40 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
                    />
                    <button
                      type="button"
                      onClick={() => setStorageParams(storageParams.filter((_, i) => i !== idx))}
                      className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                      title="移除参数"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                ))}
              </div>
            ) : (
              <div className="text-[11px] text-[var(--text-muted)]">暂未配置自定义存储参数（点击上方快捷参数或下方按钮添加）。</div>
            )}

            <button
              type="button"
              onClick={() => addStorageParam('', '')}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
            >
              <Plus className="w-3 h-3 text-[var(--accent-primary)]" />
              添加自定义参数
            </button>
          </div>
        </section>
      )}

      {!supportsTablespace && !isMySQL && !isPG && (
        <div className="p-4 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-[var(--text-muted)] flex items-center gap-2">
          <Info className="w-4 h-4 shrink-0" />
          当前数据库方言暂无需额外表级存储选项，请使用「DDL 预览」查看完整建表语句。
        </div>
      )}
    </div>
  );
}

export interface TablePartitionPanelProps {
  draft: TableSchema;
  mode: 'create' | 'alter';
  family: DesignerDialectFamily;
  currentSchema: string;
  availableTables: TableSummary[];
  tablespaces: TablespaceInfo[];
  datalistPrefix: string;
  onChange: (updater: (prev: TableSchema) => TableSchema) => void;
}

/** 分区表设计器（普通表 / PARTITION BY 主表 / PG&Kingbase PARTITION OF 子表 / 已有子分区管理 + 按月/按日批量生成） */
export function TablePartitionPanel({
  draft,
  mode,
  family,
  currentSchema,
  availableTables,
  tablespaces,
  datalistPrefix,
  onChange,
}: TablePartitionPanelProps) {
  const isPG = family === 'pg';
  const isMySQL = family === 'mysql';
  const isOracle = family === 'oracle';
  const supportsPartitionOf = isPG;

  const part: TablePartitionDef = draft.partition ?? { mode: '' };
  const partMode = (part.mode || '') as '' | 'parent' | 'child';

  // 批量按时间生成分区小工具状态
  const [batchOpen, setBatchOpen] = useState(false);
  const [batchGranularity, setBatchGranularity] = useState<'month' | 'day' | 'year'>('month');
  const [batchStartDate, setBatchStartDate] = useState(() => {
    const now = new Date();
    return `${now.getFullYear()}-${pad2(now.getMonth() + 1)}-01`;
  });
  const [batchCount, setBatchCount] = useState(6);
  const [batchWithTime, setBatchWithTime] = useState(false);
  const [batchTablespace, setBatchTablespace] = useState('');

  const currentColNames = useMemo(
    () => draft.columns.map((c) => c.name.trim()).filter(Boolean),
    [draft.columns],
  );

  // 当前模式下所有分区主表（relkind='p'）与普通表分开排序，优先展示分区主表
  const partitionedParents = useMemo(
    () => availableTables.filter((t) => t.kind === 'table' && t.is_partitioned),
    [availableTables],
  );
  const otherPhysicalTables = useMemo(
    () => availableTables.filter((t) => t.kind === 'table' && !t.is_partitioned),
    [availableTables],
  );

  const strategyOptions = useMemo(() => {
    if (isMySQL) {
      return [
        { value: 'RANGE', label: 'RANGE（整型/表达式范围）' },
        { value: 'RANGE COLUMNS', label: 'RANGE COLUMNS（日期/字符串列范围）' },
        { value: 'LIST', label: 'LIST（整型枚举）' },
        { value: 'LIST COLUMNS', label: 'LIST COLUMNS（字符/多列枚举）' },
        { value: 'HASH', label: 'HASH（哈希取模）' },
        { value: 'KEY', label: 'KEY（内部哈希键）' },
      ];
    }
    return [
      { value: 'RANGE', label: 'RANGE（范围，如按日期/时间）' },
      { value: 'LIST', label: 'LIST（列表，如按地区/租户）' },
      { value: 'HASH', label: 'HASH（哈希分片）' },
    ];
  }, [isMySQL]);

  const missingPKCols = useMemo(
    () => (isPG ? findMissingPGPartitionPKCols(draft) : []),
    [draft, isPG],
  );

  const patchPartition = (updater: (cur: TablePartitionDef) => TablePartitionDef | undefined) => {
    onChange((prev) => ({
      ...prev,
      partition: updater(prev.partition ?? { mode: '' }),
    }));
  };

  const switchPartMode = (nextMode: '' | 'parent' | 'child') => {
    if (mode === 'alter') return; // 已有表禁止切换形态（PG/MySQL 不支持原地改普通表↔分区表）
    if (nextMode === '') {
      patchPartition(() => undefined);
      return;
    }
    if (nextMode === 'parent') {
      const defaultCol =
        currentColNames.find((c) => /time|date|created|insert/i.test(c)) ?? currentColNames[0] ?? '';
      patchPartition((cur) => ({
        ...cur,
        mode: 'parent',
        strategy: cur.strategy || 'RANGE',
        expression: cur.expression || defaultCol,
        partitions: cur.partitions ?? [],
      }));
      return;
    }
    // child 模式（PG / Kingbase PARTITION OF）
    const firstParent = partitionedParents[0];
    const autoBoundKind =
      firstParent?.partition_strategy === 'LIST'
        ? 'list'
        : firstParent?.partition_strategy === 'HASH'
          ? 'hash'
          : 'range';
    patchPartition((cur) => ({
      ...cur,
      mode: 'child',
      parent_schema: cur.parent_schema || currentSchema || undefined,
      parent_table: cur.parent_table || firstParent?.name || '',
      strategy: cur.strategy || firstParent?.partition_strategy || 'RANGE',
      bound_kind: cur.bound_kind || autoBoundKind,
      hash_modulus: cur.hash_modulus || 4,
      hash_remainder: cur.hash_remainder ?? 0,
    }));
  };

  const fixMissingPKCols = () => {
    if (missingPKCols.length === 0) return;
    const missingSet = new Set(missingPKCols.map((c) => c.toLowerCase()));
    onChange((prev) => ({
      ...prev,
      columns: prev.columns.map((col) =>
        missingSet.has(col.name.trim().toLowerCase())
          ? { ...col, is_primary_key: true, nullable: false }
          : col,
      ),
    }));
  };

  const addChildPartition = (asDefault = false) => {
    const strat = (part.strategy || 'RANGE').toUpperCase();
    const list = part.partitions ?? [];
    const baseName = (draft.name || 'tbl').trim();
    const nextIdx = list.length + 1;

    let item: PartitionChildDef;
    if (asDefault) {
      item = {
        schema: isPG ? currentSchema || undefined : undefined,
        name: isPG ? `${baseName}_default` : `p_max`,
        bound_kind: 'default',
        range_to: isPG ? undefined : 'MAXVALUE',
        existing: false,
      };
    } else if (strat.startsWith('LIST')) {
      item = {
        schema: isPG ? currentSchema || undefined : undefined,
        name: isPG ? `${baseName}_p${nextIdx}` : `p${nextIdx}`,
        bound_kind: 'list',
        list_values: '',
        existing: false,
      };
    } else if (strat.includes('HASH')) {
      const mod = Math.max(2, part.partition_num || 4);
      item = {
        schema: isPG ? currentSchema || undefined : undefined,
        name: isPG ? `${baseName}_p${list.length}` : `p${list.length}`,
        bound_kind: 'hash',
        hash_modulus: mod,
        hash_remainder: list.length % mod,
        existing: false,
      };
    } else {
      item = {
        schema: isPG ? currentSchema || undefined : undefined,
        name: isPG ? `${baseName}_p${nextIdx}` : `p${nextIdx}`,
        bound_kind: 'range',
        range_from: isPG ? '' : undefined,
        range_to: '',
        existing: false,
      };
    }

    patchPartition((cur) => ({
      ...cur,
      partitions: [...(cur.partitions ?? []), item],
    }));
  };

  const applyBatchGenerate = () => {
    const generated = generateTimePartitions({
      tableName: draft.name,
      schema: currentSchema,
      granularity: batchGranularity,
      startDate: batchStartDate,
      count: batchCount,
      withTimeSuffix: batchWithTime,
      tablespace: batchTablespace,
      isPG,
    });
    if (generated.length === 0) return;
    patchPartition((cur) => {
      const existing = cur.partitions ?? [];
      const existNames = new Set(existing.map((c) => c.name.trim().toLowerCase()));
      const merged = [...existing];
      for (const g of generated) {
        if (!existNames.has(g.name.toLowerCase())) {
          merged.push(g);
          existNames.add(g.name.toLowerCase());
        }
      }
      return { ...cur, partitions: merged };
    });
    setBatchOpen(false);
  };

  const updateChildAt = (idx: number, patch: Partial<PartitionChildDef>) => {
    patchPartition((cur) => ({
      ...cur,
      partitions: (cur.partitions ?? []).map((it, i) => (i === idx ? { ...it, ...patch } : it)),
    }));
  };

  const removeChildAt = (idx: number) => {
    patchPartition((cur) => ({
      ...cur,
      partitions: (cur.partitions ?? []).filter((_, i) => i !== idx),
    }));
  };

  const curStratUpper = (part.strategy || 'RANGE').toUpperCase();
  const isRangeLike = curStratUpper.startsWith('RANGE');
  const isHashLike = curStratUpper.includes('HASH') || curStratUpper.includes('KEY');
  const childList = part.partitions ?? [];

  return (
    <div className="space-y-4 max-w-5xl text-xs">
      {/* 1. 表形态选择（普通表 / 分区主表 / 分区子表 PARTITION OF） */}
      <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 font-semibold text-[var(--text-primary)]">
            <Layers className="w-4 h-4 text-[var(--accent-primary)]" />
            表分区形态
          </div>
          {mode === 'alter' && (
            <span className="text-[11px] text-[var(--text-muted)]">
              已有表不可原地切换分区形态；分区主表可直接在下方挂载新子分区或安全卸载（DETACH）
            </span>
          )}
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
          {(
            [
              {
                id: '' as const,
                title: '普通表',
                desc: '常规独立物理表，无分区',
                enabled: true,
              },
              {
                id: 'parent' as const,
                title: '分区主表（PARTITION BY）',
                desc: '声明按 RANGE / LIST / HASH 分区并管理子分区',
                enabled: isPG || isMySQL || isOracle,
              },
              {
                id: 'child' as const,
                title: '分区子表（PARTITION OF）',
                desc: 'PG / 金仓专属：作为已有分区主表的独立子分区挂载',
                enabled: supportsPartitionOf,
              },
            ] as const
          )
            .filter((opt) => opt.enabled)
            .map((opt) => {
              const active = partMode === opt.id;
              const disabled = mode === 'alter' && !active;
              return (
                <button
                  key={opt.id || 'plain'}
                  type="button"
                  disabled={disabled}
                  onClick={() => switchPartMode(opt.id)}
                  className={`text-left p-2.5 rounded-lg border transition-colors ${
                    active
                      ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/10 text-[var(--text-primary)]'
                      : disabled
                        ? 'border-[var(--border-subtle)] opacity-45 cursor-not-allowed'
                        : 'border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer'
                  }`}
                >
                  <div className="font-semibold text-xs flex items-center gap-1.5">
                    {opt.id === 'child' && <GitBranch className="w-3.5 h-3.5 text-[var(--accent-primary)]" />}
                    {opt.title}
                  </div>
                  <div className="mt-0.5 text-[11px] text-[var(--text-muted)]">{opt.desc}</div>
                </button>
              );
            })}
        </div>
      </section>

      {/* 2A. 分区主表（PARTITION BY）配置与子分区管理 */}
      {partMode === 'parent' && (
        <>
          <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-3">
            <div className="font-semibold text-[var(--text-primary)]">分区主表策略（PARTITION BY）</div>

            <div className="flex flex-wrap items-center gap-3">
              <label className="space-y-1">
                <span className="block text-[11px] text-[var(--text-secondary)]">分区策略</span>
                <select
                  disabled={mode === 'alter'}
                  value={part.strategy || 'RANGE'}
                  onChange={(e) => patchPartition((cur) => ({ ...cur, strategy: e.target.value }))}
                  className="min-w-[210px] px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] text-xs disabled:opacity-60 focus:outline-none focus:border-[var(--accent-primary)]"
                >
                  {strategyOptions.map((opt) => (
                    <option key={opt.value} value={opt.value}>
                      {opt.label}
                    </option>
                  ))}
                </select>
              </label>

              <label className="flex-1 min-w-[260px] space-y-1">
                <span className="block text-[11px] text-[var(--text-secondary)]">
                  分区键（列名或表达式，多列用英文逗号分隔）
                </span>
                <input
                  type="text"
                  disabled={mode === 'alter'}
                  value={part.expression ?? ''}
                  onChange={(e) => patchPartition((cur) => ({ ...cur, expression: e.target.value }))}
                  placeholder="例如 created_at 或 tenant_id, created_at"
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-60 focus:outline-none focus:border-[var(--accent-primary)]"
                />
              </label>

              {(isMySQL || isOracle) && isHashLike && (
                <label className="w-28 space-y-1">
                  <span className="block text-[11px] text-[var(--text-secondary)]">分片数量</span>
                  <input
                    type="number"
                    min={1}
                    max={1024}
                    disabled={mode === 'alter'}
                    value={part.partition_num || ''}
                    onChange={(e) =>
                      patchPartition((cur) => ({ ...cur, partition_num: Math.max(0, Number(e.target.value) || 0) }))
                    }
                    placeholder="如 8"
                    className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-60"
                  />
                </label>
              )}
            </div>

            {/* 一键点选表列填入分区键 */}
            {mode === 'create' && currentColNames.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="text-[11px] text-[var(--text-muted)]">点击快速添加分区键列：</span>
                {currentColNames.map((cn) => (
                  <button
                    key={cn}
                    type="button"
                    onClick={() => {
                      patchPartition((cur) => {
                        const existing = (cur.expression || '')
                          .split(',')
                          .map((s) => s.trim())
                          .filter(Boolean);
                        if (existing.some((x) => x.toLowerCase() === cn.toLowerCase())) return cur;
                        return { ...cur, expression: [...existing, cn].join(', ') };
                      });
                    }}
                    className="px-2 py-0.5 rounded bg-[var(--bg-elevated)] border border-[var(--border-subtle)] hover:border-[var(--accent-primary)] font-mono-code text-[11px] cursor-pointer"
                  >
                    + {cn}
                  </button>
                ))}
              </div>
            )}

            {/* PG / Kingbase 分区键与主键一致性防呆提醒 */}
            {isPG && missingPKCols.length > 0 && (
              <div className="flex flex-wrap items-center justify-between gap-2 p-2.5 rounded-md border border-amber-500/45 bg-amber-500/12 text-[var(--accent-warning)]">
                <div className="flex items-center gap-2 text-[11.5px]">
                  <AlertTriangle className="w-4 h-4 shrink-0" />
                  <span>
                    PostgreSQL / 金仓要求分区主表的主键必须包含所有分区键列，当前主键缺少：
                    <strong className="font-mono-code mx-1">{missingPKCols.join(', ')}</strong>
                  </span>
                </div>
                <button
                  type="button"
                  onClick={fixMissingPKCols}
                  className="px-2.5 py-1 rounded bg-amber-500 hover:bg-amber-600 text-slate-950 font-medium text-[11px] cursor-pointer shrink-0"
                >
                  一键补入主键
                </button>
              </div>
            )}
          </section>

          {/* 子分区管理区（PG/Kingbase 独立子分区表，MySQL/Oracle 内联分区） */}
          <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="font-semibold text-[var(--text-primary)]">
                  {isPG ? `子分区表管理（PARTITION OF，共 ${childList.length} 个）` : `分区定义清单（共 ${childList.length} 个）`}
                </div>
                <div className="text-[11px] text-[var(--text-muted)]">
                  {isPG
                    ? mode === 'create'
                      ? '可在此预配初始子分区，建主表时自动一并执行 CREATE TABLE ... PARTITION OF；也可后续随时新增或安全卸载。'
                      : '新增条目将在应用时生成 CREATE TABLE ... PARTITION OF；点击已有子分区的卸载按钮将生成安全 DETACH PARTITION（保留原数据不删表）。'
                    : '按当前分区策略配置各分区上界或枚举值。'}
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-1.5">
                {isRangeLike && (
                  <button
                    type="button"
                    onClick={() => setBatchOpen((v) => !v)}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--accent-primary)]/50 bg-[var(--accent-primary)]/10 hover:bg-[var(--accent-primary)]/18 text-[var(--accent-primary)] text-[11px] font-medium cursor-pointer"
                  >
                    <CalendarPlus className="w-3.5 h-3.5" />
                    批量生成时间分区
                  </button>
                )}
                <button
                  type="button"
                  onClick={() => addChildPartition(false)}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--border-strong)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                >
                  <Plus className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                  添加子分区
                </button>
                {(isPG || isRangeLike) && (
                  <button
                    type="button"
                    onClick={() => addChildPartition(true)}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-dashed border-[var(--border-strong)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
                  >
                    + {isPG ? 'DEFAULT 默认分区' : 'MAXVALUE 兜底分区'}
                  </button>
                )}
              </div>
            </div>

            {/* 按月/按日/按年批量生成时间分区快捷面板 */}
            {batchOpen && isRangeLike && (
              <div className="p-3 rounded-lg border border-[var(--accent-primary)]/40 bg-[var(--bg-canvas)] space-y-2.5">
                <div className="flex items-center justify-between">
                  <span className="font-semibold text-[var(--accent-primary)] text-[11.5px]">
                    一键批量生成左闭右开时间范围分区
                  </span>
                  <button
                    type="button"
                    onClick={() => setBatchOpen(false)}
                    className="text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    收起
                  </button>
                </div>
                <div className="flex flex-wrap items-end gap-2.5">
                  <label className="space-y-1">
                    <span className="block text-[11px] text-[var(--text-secondary)]">时间粒度</span>
                    <select
                      value={batchGranularity}
                      onChange={(e) => setBatchGranularity(e.target.value as 'month' | 'day' | 'year')}
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] text-xs"
                    >
                      <option value="month">按月（如 _202601）</option>
                      <option value="day">按日（如 _20260101）</option>
                      <option value="year">按年（如 _2026）</option>
                    </select>
                  </label>
                  <label className="space-y-1">
                    <span className="block text-[11px] text-[var(--text-secondary)]">起始日期</span>
                    <input
                      type="date"
                      value={batchStartDate}
                      onChange={(e) => setBatchStartDate(e.target.value)}
                      className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                    />
                  </label>
                  <label className="w-20 space-y-1">
                    <span className="block text-[11px] text-[var(--text-secondary)]">数量</span>
                    <input
                      type="number"
                      min={1}
                      max={60}
                      value={batchCount}
                      onChange={(e) => setBatchCount(Math.max(1, Math.min(60, Number(e.target.value) || 1)))}
                      className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                    />
                  </label>
                  {(isPG || isOracle) && (
                    <label className="w-36 space-y-1">
                      <span className="block text-[11px] text-[var(--text-secondary)]">表空间（可选）</span>
                      <input
                        type="text"
                        list={`${datalistPrefix}-tablespaces`}
                        value={batchTablespace}
                        onChange={(e) => setBatchTablespace(e.target.value)}
                        placeholder="默认跟随主表"
                        className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                      />
                    </label>
                  )}
                  <label className="inline-flex items-center gap-1.5 py-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer">
                    <input
                      type="checkbox"
                      checked={batchWithTime}
                      onChange={(e) => setBatchWithTime(e.target.checked)}
                    />
                    附带 00:00:00
                  </label>
                  <button
                    type="button"
                    onClick={applyBatchGenerate}
                    className="px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:opacity-90 text-white font-medium text-xs cursor-pointer"
                  >
                    生成 {batchCount} 个分区
                  </button>
                </div>
              </div>
            )}

            {/* 子分区列表 */}
            {childList.length === 0 ? (
              <div className="p-4 rounded border border-dashed border-[var(--border-subtle)] text-center text-[var(--text-muted)] text-[11.5px]">
                {isPG
                  ? '暂无子分区，可点击右上角「批量生成时间分区」或「添加子分区」快速配置。'
                  : '暂无内联分区定义（HASH/KEY 可直接填上方分片数量）。'}
              </div>
            ) : (
              <div className="space-y-2">
                {childList.map((child, idx) => {
                  const bKind = (child.bound_kind || (isRangeLike ? 'range' : curStratUpper.startsWith('LIST') ? 'list' : 'hash')).toLowerCase();
                  const isExisting = Boolean(child.existing);
                  return (
                    <div
                      key={`${child.name}-${idx}`}
                      className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] flex flex-wrap items-center gap-2"
                    >
                      <span
                        className={`px-1.5 py-0.5 rounded text-[10px] font-medium shrink-0 ${
                          isExisting
                            ? 'bg-emerald-500/15 text-emerald-400 border border-emerald-500/30'
                            : 'bg-blue-500/15 text-blue-400 border border-blue-500/30'
                        }`}
                      >
                        {isExisting ? '已挂载' : '待新建'}
                      </span>

                      <input
                        type="text"
                        disabled={isExisting}
                        value={child.name}
                        onChange={(e) => updateChildAt(idx, { name: e.target.value })}
                        placeholder="子分区名"
                        className="w-44 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-70"
                      />

                      {isPG && !isExisting && (
                        <select
                          value={bKind}
                          onChange={(e) => updateChildAt(idx, { bound_kind: e.target.value })}
                          className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] text-[11px]"
                        >
                          <option value="range">RANGE 范围</option>
                          <option value="list">LIST 列表</option>
                          <option value="hash">HASH 哈希</option>
                          <option value="default">DEFAULT 默认</option>
                          <option value="raw">自定义表达式</option>
                        </select>
                      )}

                      {/* 边界字段 */}
                      {bKind === 'default' ? (
                        <span className="px-2 py-1 rounded bg-[var(--bg-elevated)] font-mono-code text-[11px] text-[var(--text-secondary)]">
                          {isPG ? 'DEFAULT（兜底接收未匹配数据）' : 'VALUES LESS THAN MAXVALUE'}
                        </span>
                      ) : bKind === 'range' ? (
                        <div className="flex flex-wrap items-center gap-1.5 flex-1 min-w-[260px]">
                          {isPG && (
                            <>
                              <span className="text-[11px] text-[var(--text-muted)]">FROM</span>
                              <input
                                type="text"
                                disabled={isExisting}
                                value={child.range_from ?? ''}
                                onChange={(e) => updateChildAt(idx, { range_from: e.target.value })}
                                placeholder="'2026-01-01' 或 MINVALUE"
                                className="w-40 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-70"
                              />
                            </>
                          )}
                          <span className="text-[11px] text-[var(--text-muted)]">{isPG ? 'TO' : 'LESS THAN'}</span>
                          <input
                            type="text"
                            disabled={isExisting}
                            value={child.range_to ?? ''}
                            onChange={(e) => updateChildAt(idx, { range_to: e.target.value })}
                            placeholder="'2026-02-01' 或 MAXVALUE"
                            className="w-40 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-70"
                          />
                        </div>
                      ) : bKind === 'list' ? (
                        <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
                          <span className="text-[11px] text-[var(--text-muted)]">IN</span>
                          <input
                            type="text"
                            disabled={isExisting}
                            value={child.list_values ?? ''}
                            onChange={(e) => updateChildAt(idx, { list_values: e.target.value })}
                            placeholder="'CN', 'US' 或 1, 2"
                            className="flex-1 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-70"
                          />
                        </div>
                      ) : bKind === 'hash' && isPG ? (
                        <div className="flex items-center gap-1.5 flex-1 min-w-[220px]">
                          <span className="text-[11px] text-[var(--text-muted)]">MODULUS</span>
                          <input
                            type="number"
                            min={1}
                            disabled={isExisting}
                            value={child.hash_modulus ?? 4}
                            onChange={(e) =>
                              updateChildAt(idx, { hash_modulus: Math.max(1, Number(e.target.value) || 1) })
                            }
                            className="w-16 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-70"
                          />
                          <span className="text-[11px] text-[var(--text-muted)]">REMAINDER</span>
                          <input
                            type="number"
                            min={0}
                            disabled={isExisting}
                            value={child.hash_remainder ?? 0}
                            onChange={(e) =>
                              updateChildAt(idx, { hash_remainder: Math.max(0, Number(e.target.value) || 0) })
                            }
                            className="w-16 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-70"
                          />
                        </div>
                      ) : (
                        <input
                          type="text"
                          disabled={isExisting}
                          value={child.bound_expr ?? ''}
                          onChange={(e) => updateChildAt(idx, { bound_expr: e.target.value })}
                          placeholder="FOR VALUES ..."
                          className="flex-1 min-w-[220px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-70"
                        />
                      )}

                      {/* 子分区表空间 */}
                      {(isPG || isOracle) && (
                        <input
                          type="text"
                          list={`${datalistPrefix}-tablespaces`}
                          value={child.tablespace ?? ''}
                          onChange={(e) => updateChildAt(idx, { tablespace: e.target.value })}
                          placeholder="表空间(可选)"
                          title="子分区专属表空间（修改已有子分区表空间会生成 SET TABLESPACE）"
                          className="w-32 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                        />
                      )}

                      <button
                        type="button"
                        onClick={() => removeChildAt(idx)}
                        className="inline-flex items-center gap-1 px-2 py-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] text-[11px] cursor-pointer shrink-0"
                        title={
                          isExisting && isPG
                            ? '安全卸载此子分区（生成 ALTER TABLE ... DETACH PARTITION，保留表和数据）'
                            : isExisting
                              ? '删除此分区（注意会丢弃该分区数据）'
                              : '移除此待建子分区'
                        }
                      >
                        {isExisting && isPG ? (
                          <>
                            <Unlink className="w-3 h-3" />
                            卸载
                          </>
                        ) : (
                          <Trash2 className="w-3.5 h-3.5" />
                        )}
                      </button>
                    </div>
                  );
                })}
              </div>
            )}
          </section>
        </>
      )}

      {/* 2B. PG / Kingbase 分区子表（PARTITION OF）专属设计面板 */}
      {partMode === 'child' && (
        <section className="p-3.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-3.5">
          <div className="flex items-center gap-1.5 font-semibold text-[var(--text-primary)]">
            <GitBranch className="w-4 h-4 text-[var(--accent-primary)]" />
            分区子表配置（CREATE TABLE ... PARTITION OF ...）
          </div>

          <div className="p-2.5 rounded-md border border-[var(--accent-primary)]/30 bg-[var(--accent-primary)]/8 text-[11.5px] text-[var(--text-secondary)] flex items-start gap-2">
            <Info className="w-4 h-4 text-[var(--accent-primary)] shrink-0 mt-0.5" />
            <span>
              子分区表自动继承父分区表的全部列定义与主键结构，无需在「字段列」页签重复建列。如需为此子分区单独指定局部索引、检查约束或独立表空间，可在下方或对应页签补充。
            </span>
          </div>

          {/* 父分区表选择 */}
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <label className="space-y-1">
              <span className="block text-[11px] text-[var(--text-secondary)]">父表模式（可选，默认当前模式）</span>
              <input
                type="text"
                disabled={mode === 'alter'}
                value={part.parent_schema ?? ''}
                onChange={(e) => patchPartition((cur) => ({ ...cur, parent_schema: e.target.value }))}
                placeholder={currentSchema || 'public'}
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
              />
            </label>

            <label className="sm:col-span-2 space-y-1">
              <span className="block text-[11px] text-[var(--text-secondary)]">
                父分区表（优先显示当前模式下的分区主表）
              </span>
              <div className="flex gap-2">
                <select
                  disabled={mode === 'alter'}
                  value={
                    availableTables.some((t) => t.name === (part.parent_table ?? ''))
                      ? part.parent_table ?? ''
                      : '__manual__'
                  }
                  onChange={(e) => {
                    const picked = e.target.value;
                    if (picked === '__manual__' || !picked) return;
                    const meta = availableTables.find((t) => t.name === picked);
                    const strat = meta?.partition_strategy || '';
                    const nextBound =
                      strat === 'LIST'
                        ? 'list'
                        : strat === 'HASH'
                          ? 'hash'
                          : strat === 'RANGE'
                            ? 'range'
                            : part.bound_kind || 'range';
                    patchPartition((cur) => ({
                      ...cur,
                      parent_table: picked,
                      strategy: strat || cur.strategy,
                      bound_kind: nextBound,
                    }));
                    // 如果当前表名还是默认占位名，自动生成规范子分区表名建议
                    if (mode === 'create' && (!draft.name || draft.name === 'new_table')) {
                      onChange((prev) => ({ ...prev, name: `${picked}_p1` }));
                    }
                  }}
                  className="min-w-[210px] px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-xs disabled:opacity-65"
                >
                  <option value="">-- 选择父分区表 --</option>
                  {partitionedParents.length > 0 && (
                    <optgroup label="分区主表（推荐）">
                      {partitionedParents.map((t) => (
                        <option key={t.name} value={t.name}>
                          {t.name}
                          {t.partition_strategy ? ` [${t.partition_strategy}]` : ''}
                        </option>
                      ))}
                    </optgroup>
                  )}
                  {otherPhysicalTables.length > 0 && (
                    <optgroup label="当前模式其他表">
                      {otherPhysicalTables.map((t) => (
                        <option key={t.name} value={t.name}>
                          {t.name}
                        </option>
                      ))}
                    </optgroup>
                  )}
                  {part.parent_table && !availableTables.some((t) => t.name === part.parent_table) && (
                    <option value="__manual__">手填：{part.parent_table}</option>
                  )}
                </select>
                <input
                  type="text"
                  disabled={mode === 'alter'}
                  value={part.parent_table ?? ''}
                  onChange={(e) => patchPartition((cur) => ({ ...cur, parent_table: e.target.value }))}
                  placeholder="或直接输入父分区表名"
                  className="flex-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                />
              </div>
            </label>
          </div>

          {/* 分区边界条件 */}
          <div className="space-y-2.5 pt-1 border-t border-[var(--border-subtle)]">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-[var(--text-secondary)]">分区边界类型：</span>
              {(
                [
                  { id: 'range', label: 'RANGE（FROM ... TO ...）' },
                  { id: 'list', label: 'LIST（IN ...）' },
                  { id: 'hash', label: 'HASH（MODULUS / REMAINDER）' },
                  { id: 'default', label: 'DEFAULT（默认兜底分区）' },
                  { id: 'raw', label: '自定义表达式' },
                ] as const
              ).map((b) => {
                const active = (part.bound_kind || 'range') === b.id;
                return (
                  <button
                    key={b.id}
                    type="button"
                    disabled={mode === 'alter'}
                    onClick={() => patchPartition((cur) => ({ ...cur, bound_kind: b.id }))}
                    className={`px-2.5 py-1 rounded text-[11px] border transition-colors ${
                      active
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] font-medium'
                        : 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    } ${mode === 'alter' ? 'opacity-65 cursor-not-allowed' : 'cursor-pointer'}`}
                  >
                    {b.label}
                  </button>
                );
              })}
            </div>

            {(part.bound_kind || 'range') === 'range' && (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="space-y-1">
                  <div className="flex items-center justify-between">
                    <span className="text-[11px] text-[var(--text-secondary)]">起始下界 FROM (...)（包含）</span>
                    {mode === 'create' && (
                      <button
                        type="button"
                        onClick={() => patchPartition((cur) => ({ ...cur, range_from: 'MINVALUE' }))}
                        className="text-[10.5px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                      >
                        设为 MINVALUE
                      </button>
                    )}
                  </div>
                  <input
                    type="text"
                    disabled={mode === 'alter'}
                    value={part.range_from ?? ''}
                    onChange={(e) => patchPartition((cur) => ({ ...cur, range_from: e.target.value }))}
                    placeholder="如 '2026-01-01' 或 0 或 MINVALUE"
                    className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                  />
                </div>
                <div className="space-y-1">
                  <div className="flex items-center justify-between">
                    <span className="text-[11px] text-[var(--text-secondary)]">结束上界 TO (...)（不包含）</span>
                    {mode === 'create' && (
                      <button
                        type="button"
                        onClick={() => patchPartition((cur) => ({ ...cur, range_to: 'MAXVALUE' }))}
                        className="text-[10.5px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                      >
                        设为 MAXVALUE
                      </button>
                    )}
                  </div>
                  <input
                    type="text"
                    disabled={mode === 'alter'}
                    value={part.range_to ?? ''}
                    onChange={(e) => patchPartition((cur) => ({ ...cur, range_to: e.target.value }))}
                    placeholder="如 '2026-02-01' 或 1000000 或 MAXVALUE"
                    className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                  />
                </div>
              </div>
            )}

            {part.bound_kind === 'list' && (
              <label className="block space-y-1">
                <span className="block text-[11px] text-[var(--text-secondary)]">
                  枚举值列表 IN (...)（字符串请用单引号，多值逗号分隔）
                </span>
                <input
                  type="text"
                  disabled={mode === 'alter'}
                  value={part.list_values ?? ''}
                  onChange={(e) => patchPartition((cur) => ({ ...cur, list_values: e.target.value }))}
                  placeholder="例如 'CN', 'HK', 'MO' 或 1, 2, 3"
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                />
              </label>
            )}

            {part.bound_kind === 'hash' && (
              <div className="flex flex-wrap items-center gap-4">
                <label className="w-36 space-y-1">
                  <span className="block text-[11px] text-[var(--text-secondary)]">模数 MODULUS</span>
                  <input
                    type="number"
                    min={1}
                    disabled={mode === 'alter'}
                    value={part.hash_modulus ?? 4}
                    onChange={(e) =>
                      patchPartition((cur) => ({ ...cur, hash_modulus: Math.max(1, Number(e.target.value) || 1) }))
                    }
                    className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                  />
                </label>
                <label className="w-36 space-y-1">
                  <span className="block text-[11px] text-[var(--text-secondary)]">余数 REMAINDER</span>
                  <input
                    type="number"
                    min={0}
                    disabled={mode === 'alter'}
                    value={part.hash_remainder ?? 0}
                    onChange={(e) =>
                      patchPartition((cur) => ({ ...cur, hash_remainder: Math.max(0, Number(e.target.value) || 0) }))
                    }
                    className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                  />
                </label>
                <span className="text-[11px] text-[var(--text-muted)] pt-4">
                  提示：余数须满足 0 ≤ REMAINDER &lt; MODULUS
                </span>
              </div>
            )}

            {part.bound_kind === 'default' && (
              <div className="p-2.5 rounded bg-[var(--bg-canvas)] border border-[var(--border-subtle)] text-[11.5px] text-[var(--text-secondary)]">
                将生成 <code className="font-mono-code text-[var(--accent-primary)]">DEFAULT</code> 默认分区，用于兜底接收不落入其他分区边界的所有记录（每个父表最多允许 1 个默认分区）。
              </div>
            )}

            {part.bound_kind === 'raw' && (
              <label className="block space-y-1">
                <span className="block text-[11px] text-[var(--text-secondary)]">原始边界表达式</span>
                <input
                  type="text"
                  disabled={mode === 'alter'}
                  value={part.bound_expr ?? ''}
                  onChange={(e) => patchPartition((cur) => ({ ...cur, bound_expr: e.target.value }))}
                  placeholder="例如 FOR VALUES FROM ('2026-01-01', 0) TO ('2026-02-01', 100)"
                  className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs disabled:opacity-65"
                />
              </label>
            )}
          </div>

          {/* 快捷指定该子分区的表空间（与表选项页签同步） */}
          <div className="pt-2 border-t border-[var(--border-subtle)] flex flex-wrap items-center gap-2">
            <span className="text-[11px] text-[var(--text-secondary)]">子分区表空间（可选）：</span>
            {tablespaces.length > 0 && (
              <select
                value={tablespaces.some((t) => t.name === (draft.tablespace ?? '')) ? draft.tablespace ?? '' : '__custom__'}
                onChange={(e) => {
                  const v = e.target.value;
                  if (v === '__custom__') return;
                  onChange((prev) => ({ ...prev, tablespace: v }));
                }}
                className="min-w-[160px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-xs"
              >
                <option value="">（默认表空间）</option>
                {tablespaces.map((ts) => (
                  <option key={ts.name} value={ts.name}>
                    {ts.name}
                  </option>
                ))}
                {draft.tablespace && !tablespaces.some((t) => t.name === draft.tablespace) && (
                  <option value="__custom__">自定义：{draft.tablespace}</option>
                )}
              </select>
            )}
            <input
              type="text"
              list={`${datalistPrefix}-tablespaces`}
              value={draft.tablespace ?? ''}
              onChange={(e) => onChange((prev) => ({ ...prev, tablespace: e.target.value }))}
              placeholder="留空则使用默认表空间"
              className="w-56 px-2.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
            />
          </div>
        </section>
      )}
    </div>
  );
}
