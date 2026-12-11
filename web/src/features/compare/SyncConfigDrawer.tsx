import { useEffect, useMemo, useState } from 'react';
import {
  Archive,
  Code2,
  Plus,
  Search,
  ShieldCheck,
  SlidersHorizontal,
  Sparkles,
  Trash2,
} from 'lucide-react';
import type {
  ColumnTransformRule,
  CompareOptions,
  TableSyncRule,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { TransformRulesEditor } from '@/shared/ui/TransformRulesEditor';

interface SyncConfigDrawerProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  availableTables: string[];
  /** 可选：打开抽屉时自动过滤聚焦到指定表 */
  focusTable?: string;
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
  { value: 'insert_only', label: '仅新增 (insert_only · 流水/日志)' },
  { value: 'upsert', label: '增+改不删 (upsert · 业务表推荐)' },
  { value: 'skip', label: '锁定跳过 (skip · 保护目标表)' },
  { value: 'full_sync', label: '全量增+改+删 (full_sync · 高危)' },
];

/**
 * 生产增量迁移与并行割接精细策略配置弹窗：
 * 1) 按表独立配置同步模式、源/目标增量 WHERE 窗口与忽略列；
 * 2) 列级值变换规则 + 比对前应用开关（消除 \ vs / 假 UPDATE）；
 * 3) 割接安全护栏（同步前自动 .dbbak 备份、临时关外键、后置 SQL 钩子如序列校准/VACUUM）。
 */
export function SyncConfigDrawer({
  open,
  onOpenChange,
  availableTables,
  focusTable,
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
  const [tab, setTab] = useState<'tables' | 'transforms' | 'cutover'>('tables');
  const [tableSearch, setTableSearch] = useState('');
  const [newRuleTable, setNewRuleTable] = useState('');

  useEffect(() => {
    if (open && focusTable) {
      setTab('tables');
      setTableSearch(focusTable);
    } else if (!open) {
      setTableSearch('');
    }
  }, [open, focusTable]);

  const ruleMap = useMemo(() => {
    const m = new Map<string, TableSyncRule>();
    for (const r of tableRules) {
      m.set(r.table.toLowerCase(), r);
    }
    return m;
  }, [tableRules]);

  // 合并展示：已配置的规则表 + 源库已发现表
  const mergedTableNames = useMemo(() => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const r of tableRules) {
      const low = r.table.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        out.push(r.table);
      }
    }
    for (const t of availableTables) {
      const low = t.toLowerCase();
      if (!seen.has(low)) {
        seen.add(low);
        out.push(t);
      }
    }
    const q = tableSearch.trim().toLowerCase();
    if (!q) return out;
    return out.filter((n) => n.toLowerCase().includes(q));
  }, [tableRules, availableTables, tableSearch]);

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

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title="生产增量迁移与并行割接策略配置"
      description="按表精细控制同步模式、增量窗口 WHERE、忽略列、列级值变换与割接回滚保护"
      widthClass="max-w-5xl"
    >
      <div className="space-y-3 text-xs">
        {/* 子导航 */}
        <div className="flex flex-wrap items-center gap-1 border-b border-[var(--border-subtle)] pb-2">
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
            逐表策略 / 增量 WHERE / 忽略列 ({tableRules.length})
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

        {/* Tab 1: 逐表策略矩阵 */}
        {tab === 'tables' && (
          <div className="space-y-2.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="relative flex-1 min-w-[200px]">
                <Search className="w-3.5 h-3.5 absolute left-2 top-2 text-[var(--text-muted)]" />
                <input
                  value={tableSearch}
                  onChange={(e) => setTableSearch(e.target.value)}
                  placeholder="搜索表名..."
                  className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                />
              </div>
              <div className="flex items-center gap-1.5">
                <input
                  value={newRuleTable}
                  onChange={(e) => setNewRuleTable(e.target.value)}
                  placeholder="手动添加表名..."
                  className="w-36 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs"
                />
                <button
                  type="button"
                  onClick={() => {
                    const name = newRuleTable.trim();
                    if (!name) return;
                    upsertTableRule(name, { sync_mode: 'upsert' });
                    setNewRuleTable('');
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <Plus className="w-3 h-3" /> 添加表
                </button>
                {tableRules.length > 0 && (
                  <button
                    type="button"
                    onClick={() => onTableRulesChange([])}
                    className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-muted)] cursor-pointer"
                  >
                    清空全部覆盖
                  </button>
                )}
              </div>
            </div>

            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-hidden">
              <div className="grid grid-cols-12 gap-2 px-2.5 py-1.5 bg-[var(--bg-elevated)] border-b border-[var(--border-subtle)] text-[10px] font-semibold text-[var(--text-muted)]">
                <div className="col-span-2">表名</div>
                <div className="col-span-2">同步模式</div>
                <div className="col-span-3">源端增量 WHERE（支持 {'{{since}}'}）</div>
                <div className="col-span-2">目标端过滤 WHERE</div>
                <div className="col-span-2">忽略列（逗号分隔）</div>
                <div className="col-span-1">匹配键</div>
              </div>
              <div className="max-h-72 overflow-y-auto divide-y divide-[var(--border-subtle)]/50">
                {mergedTableNames.length === 0 ? (
                  <div className="py-6 text-center text-[var(--text-muted)]">
                    请先选择源库或手动输入表名添加逐表策略
                  </div>
                ) : (
                  mergedTableNames.map((tName) => {
                    const r = ruleMap.get(tName.toLowerCase());
                    const mode = r?.sync_mode ?? '';
                    const isSkip = mode === 'skip';
                    return (
                      <div
                        key={tName}
                        className={`grid grid-cols-12 gap-2 px-2.5 py-1.5 items-center ${
                          isSkip ? 'bg-[var(--bg-canvas)] opacity-60' : ''
                        }`}
                      >
                        <div className="col-span-2 font-mono-code truncate flex items-center gap-1" title={tName}>
                          <span className="truncate">{tName}</span>
                          {r && (
                            <button
                              type="button"
                              onClick={() =>
                                onTableRulesChange(tableRules.filter((it) => it.table.toLowerCase() !== tName.toLowerCase()))
                              }
                              title="清除该表自定义规则"
                              className="p-0.5 text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer shrink-0"
                            >
                              <Trash2 className="w-3 h-3" />
                            </button>
                          )}
                        </div>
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
                        <div className="col-span-3">
                          <input
                            disabled={isSkip}
                            value={r?.source_where ?? ''}
                            onChange={(e) => upsertTableRule(tName, { source_where: e.target.value })}
                            placeholder="如 UpdateTime >= '{{since}}'"
                            className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-45"
                          />
                        </div>
                        <div className="col-span-2">
                          <input
                            disabled={isSkip}
                            value={r?.target_where ?? ''}
                            onChange={(e) => upsertTableRule(tName, { target_where: e.target.value })}
                            placeholder="留空走主键点查"
                            className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-45"
                          />
                        </div>
                        <div className="col-span-2">
                          <input
                            disabled={isSkip}
                            value={(r?.ignore_columns ?? []).join(', ')}
                            onChange={(e) =>
                              upsertTableRule(tName, {
                                ignore_columns: e.target.value
                                  .split(',')
                                  .map((s) => s.trim())
                                  .filter(Boolean),
                              })
                            }
                            placeholder="如 UpdateTime"
                            className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-45"
                          />
                        </div>
                        <div className="col-span-1">
                          <input
                            disabled={isSkip}
                            value={(r?.match_keys ?? []).join(',')}
                            onChange={(e) =>
                              upsertTableRule(tName, {
                                match_keys: e.target.value
                                  .split(',')
                                  .map((s) => s.trim())
                                  .filter(Boolean),
                              })
                            }
                            placeholder="默认PK"
                            title="自定义匹配键（逗号分隔），无主键表可指定唯一业务键"
                            className="w-full px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] disabled:opacity-45"
                          />
                        </div>
                      </div>
                    );
                  })
                )}
              </div>
            </div>

            <div className="text-[11px] text-[var(--text-muted)]">
              提示：常规业务表可留空 WHERE 走全表主键流式归并 + `upsert`（默认保留目标库独有行）；大流量只增表可配 `insert_only` + 时间窗口；已改造或无需同步的表可设为 `skip`。
            </div>
          </div>
        )}

        {/* Tab 2: 列级值变换 */}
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

            <TransformRulesEditor rules={transforms} onChange={onTransformsChange} />
          </div>
        )}

        {/* Tab 3: 割接安全护栏与后置 SQL */}
        {tab === 'cutover' && (
          <div className="space-y-3">
            <div className="grid grid-cols-2 gap-3">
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
