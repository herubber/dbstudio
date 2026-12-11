import { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  Check,
  Code2,
  KeyRound,
  Link2,
  Loader2,
  Plus,
  RefreshCw,
  ShieldCheck,
  TableProperties,
  Trash2,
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
  type TableSchema,
} from '@/shared/api/types';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { ensureTabSession } from '@/features/connections/sessionActions';

interface TableDesignerWorkspaceProps {
  tab: WorkbenchTab;
}

type DesignerSubTab = 'columns' | 'indexes' | 'fks' | 'checks' | 'ddl';

const COMMON_TYPES_BY_FAMILY: Record<string, string[]> = {
  mysql: ['BIGINT', 'INT', 'TINYINT', 'VARCHAR(64)', 'VARCHAR(255)', 'TEXT', 'DECIMAL(12,2)', 'DOUBLE', 'DATETIME', 'TIMESTAMP', 'DATE', 'BOOLEAN', 'JSON', 'BLOB'],
  pg: ['BIGINT', 'INTEGER', 'SMALLINT', 'VARCHAR(64)', 'VARCHAR(255)', 'TEXT', 'NUMERIC(12,2)', 'DOUBLE PRECISION', 'TIMESTAMP', 'TIMESTAMPTZ', 'DATE', 'BOOLEAN', 'JSONB', 'UUID', 'BYTEA'],
  mssql: ['BIGINT', 'INT', 'NVARCHAR(64)', 'NVARCHAR(255)', 'NVARCHAR(MAX)', 'DECIMAL(12,2)', 'FLOAT', 'DATETIME2', 'DATE', 'BIT', 'UNIQUEIDENTIFIER', 'VARBINARY(MAX)'],
  sqlite: ['INTEGER', 'TEXT', 'REAL', 'BLOB', 'NUMERIC', 'VARCHAR(255)'],
};

function resolveTypeSuggestions(driver: string): string[] {
  const d = driver.toLowerCase();
  if (d.includes('mysql') || d === 'mariadb' || d === 'tidb' || d === 'doris') return COMMON_TYPES_BY_FAMILY.mysql!;
  if (d === 'sqlserver') return COMMON_TYPES_BY_FAMILY.mssql!;
  if (d === 'sqlite') return COMMON_TYPES_BY_FAMILY.sqlite!;
  return COMMON_TYPES_BY_FAMILY.pg!;
}

function createInitialNewTable(schema: string, driver: string): TableSchema {
  const idType = driver === 'sqlite' ? 'INTEGER' : 'BIGINT';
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
  const [subTab, setSubTab] = useState<DesignerSubTab>('columns');
  const [loading, setLoading] = useState(mode === 'alter');
  const [saving, setSaving] = useState(false);
  const [previewing, setPreviewing] = useState(false);

  const [draft, setDraft] = useState<TableSchema>(() => createInitialNewTable(tab.schema, tab.driver));
  const [plan, setPlan] = useState<DDLPlan | null>(null);
  const [availableTables, setAvailableTables] = useState<string[]>([]);

  const typeList = useMemo(() => resolveTypeSuggestions(tab.driver), [tab.driver]);
  const isMySQLLike = useMemo(
    () => ['mysql', 'mariadb', 'tidb', 'oceanbase-mysql', 'doris', 'starrocks'].includes(tab.driver),
    [tab.driver],
  );

  // 加载既有表权威结构 + 同模式表清单（供外键引用下拉）
  const loadSchema = async (targetTable: string, targetMode: 'create' | 'alter') => {
    setLoading(true);
    try {
      const sid = await ensureTabSession(tab.id);
      if (!sid) return;

      const tblsRes = await apiClient.GET('/api/v1/sessions/{session_id}/tables', {
        params: { path: { session_id: sid }, query: { schema: tab.schema || undefined } },
      });
      setAvailableTables((tblsRes.data?.tables ?? []).filter((t) => t.kind === 'table').map((t) => t.name));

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
        setDraft(data);
        setOriginalTable(data.name);
      }
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void loadSchema(tab.tableName ?? '', tab.designerMode ?? (tab.tableName ? 'alter' : 'create'));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab.id]);

  // 同步主键列表与列上的 is_primary_key
  const buildNormalizedDraft = (): TableSchema => {
    const pks = draft.columns.filter((c) => c.is_primary_key && c.name.trim()).map((c) => c.name.trim());
    return {
      ...draft,
      name: draft.name.trim(),
      columns: draft.columns
        .filter((c) => c.name.trim() !== '')
        .map((c, idx) => ({ ...c, name: c.name.trim(), ordinal: idx + 1 })),
      primary_key: pks,
    };
  };

  const fetchPreview = async (switchToDDL = true): Promise<DDLPlan | null> => {
    const normalized = buildNormalizedDraft();
    if (!normalized.name) {
      toast.warning('请先填写表名');
      return null;
    }
    if (normalized.columns.length === 0) {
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
    };
    setDraft((prev) => ({ ...prev, indexes: [...prev.indexes, nextIdx] }));
  };

  // ---- 外键操作 ----
  const addFK = () => {
    const firstCol = draft.columns[0]?.name ?? '';
    const nextFK: ForeignKeyDef = {
      name: `fk_${draft.name || 'tbl'}_${draft.foreign_keys.length + 1}`,
      columns: firstCol ? [firstCol] : [],
      ref_schema: tab.schema || undefined,
      ref_table: availableTables[0] ?? '',
      ref_columns: ['id'],
      on_delete: 'NO ACTION',
      on_update: 'NO ACTION',
    };
    setDraft((prev) => ({ ...prev, foreign_keys: [...prev.foreign_keys, nextFK] }));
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
          {isMySQLLike && (
            <>
              <input
                type="text"
                value={draft.engine ?? ''}
                onChange={(e) => setDraft((prev) => ({ ...prev, engine: e.target.value }))}
                placeholder="InnoDB"
                className="w-24 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                title="存储引擎"
              />
              <input
                type="text"
                value={draft.charset ?? ''}
                onChange={(e) => setDraft((prev) => ({ ...prev, charset: e.target.value }))}
                placeholder="utf8mb4"
                className="w-24 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs"
                title="默认字符集"
              />
            </>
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
      <div className="flex items-center gap-1 px-3 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0">
        {(
          [
            { id: 'columns', label: `字段列 (${draft.columns.length})`, icon: TableProperties },
            { id: 'indexes', label: `索引 (${draft.indexes.filter((i) => !i.primary).length})`, icon: Zap },
            { id: 'fks', label: `外键 (${draft.foreign_keys.length})`, icon: Link2 },
            { id: 'checks', label: `检查约束 (${draft.checks.length})`, icon: ShieldCheck },
            { id: 'ddl', label: `DDL 预览${plan ? ` (${plan.statements.length})` : ''}`, icon: Code2 },
          ] as const
        ).map((item) => {
          const Icon = item.icon;
          return (
            <button
              key={item.id}
              type="button"
              onClick={() => {
                setSubTab(item.id);
                if (item.id === 'ddl') void fetchPreview(true);
              }}
              className={`inline-flex items-center gap-1.5 px-3 py-2 border-b-2 cursor-pointer transition-colors ${
                subTab === item.id
                  ? 'border-[var(--accent-primary)] text-[var(--text-primary)] font-medium'
                  : 'border-transparent text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
              }`}
            >
              <Icon className="w-3.5 h-3.5" />
              {item.label}
            </button>
          );
        })}
      </div>

      {/* 主体内容区 */}
      <div className="flex-1 min-h-0 overflow-auto p-3">
        {loading ? (
          <div className="h-full flex items-center justify-center gap-2 text-xs text-[var(--text-secondary)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            正在直查系统目录加载表结构...
          </div>
        ) : subTab === 'columns' ? (
          <div className="space-y-2">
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
                          checked={col.auto_increment}
                          onChange={(e) => updateCol(idx, { auto_increment: e.target.checked })}
                        />
                      </td>
                      <td className="py-1 px-2">
                        <input
                          type="text"
                          value={col.default_expr ?? ''}
                          onChange={(e) =>
                            updateCol(idx, { default_expr: e.target.value === '' ? undefined : e.target.value })
                          }
                          placeholder="如 0 / '' / CURRENT_TIMESTAMP"
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
                        />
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
              .map(({ idxObj, origPos }) => (
                <div
                  key={origPos}
                  className="flex flex-wrap items-center gap-2 p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs"
                >
                  <input
                    type="text"
                    value={idxObj.name}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        indexes: prev.indexes.map((it, i) => (i === origPos ? { ...it, name: e.target.value } : it)),
                      }))
                    }
                    placeholder="索引名"
                    className="w-44 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                  />
                  <input
                    type="text"
                    value={idxObj.columns.join(', ')}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        indexes: prev.indexes.map((it, i) =>
                          i === origPos
                            ? {
                                ...it,
                                columns: e.target.value
                                  .split(',')
                                  .map((s) => s.trim())
                                  .filter(Boolean),
                              }
                            : it,
                        ),
                      }))
                    }
                    placeholder="索引列（逗号分隔，如 col1, col2）"
                    className="flex-1 min-w-[200px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                  />
                  <label className="inline-flex items-center gap-1.5 cursor-pointer">
                    <input
                      type="checkbox"
                      checked={idxObj.unique}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          indexes: prev.indexes.map((it, i) => (i === origPos ? { ...it, unique: e.target.checked } : it)),
                        }))
                      }
                    />
                    唯一索引
                  </label>
                  <button
                    type="button"
                    onClick={() =>
                      setDraft((prev) => ({ ...prev, indexes: prev.indexes.filter((_, i) => i !== origPos) }))
                    }
                    className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
              ))}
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
            {draft.foreign_keys.map((fk, idx) => (
              <div
                key={idx}
                className="grid grid-cols-12 gap-2 items-center p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs"
              >
                <input
                  type="text"
                  value={fk.name}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      foreign_keys: prev.foreign_keys.map((it, i) => (i === idx ? { ...it, name: e.target.value } : it)),
                    }))
                  }
                  placeholder="外键名"
                  className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                <input
                  type="text"
                  value={fk.columns.join(', ')}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      foreign_keys: prev.foreign_keys.map((it, i) =>
                        i === idx
                          ? { ...it, columns: e.target.value.split(',').map((s) => s.trim()).filter(Boolean) }
                          : it,
                      ),
                    }))
                  }
                  placeholder="本表列"
                  className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                <input
                  type="text"
                  list={`ref-tables-${tab.id}`}
                  value={fk.ref_table}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      foreign_keys: prev.foreign_keys.map((it, i) => (i === idx ? { ...it, ref_table: e.target.value } : it)),
                    }))
                  }
                  placeholder="引用表名"
                  className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                <input
                  type="text"
                  value={fk.ref_columns.join(', ')}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      foreign_keys: prev.foreign_keys.map((it, i) =>
                        i === idx
                          ? { ...it, ref_columns: e.target.value.split(',').map((s) => s.trim()).filter(Boolean) }
                          : it,
                      ),
                    }))
                  }
                  placeholder="引用列"
                  className="col-span-2 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                />
                <select
                  value={fk.on_delete || 'NO ACTION'}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      foreign_keys: prev.foreign_keys.map((it, i) => (i === idx ? { ...it, on_delete: e.target.value } : it)),
                    }))
                  }
                  className="col-span-2 px-1.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  title="ON DELETE 规则"
                >
                  {['NO ACTION', 'CASCADE', 'SET NULL', 'RESTRICT'].map((r) => (
                    <option key={r} value={r}>
                      DEL: {r}
                    </option>
                  ))}
                </select>
                <select
                  value={fk.on_update || 'NO ACTION'}
                  onChange={(e) =>
                    setDraft((prev) => ({
                      ...prev,
                      foreign_keys: prev.foreign_keys.map((it, i) => (i === idx ? { ...it, on_update: e.target.value } : it)),
                    }))
                  }
                  className="col-span-1 px-1 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  title="ON UPDATE 规则"
                >
                  {['NO ACTION', 'CASCADE', 'SET NULL', 'RESTRICT'].map((r) => (
                    <option key={r} value={r}>
                      {r}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  onClick={() =>
                    setDraft((prev) => ({ ...prev, foreign_keys: prev.foreign_keys.filter((_, i) => i !== idx) }))
                  }
                  className="col-span-1 justify-self-center p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </div>
            ))}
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
