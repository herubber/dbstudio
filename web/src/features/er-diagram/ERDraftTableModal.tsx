import { useEffect, useState } from 'react';
import {
  ArrowDown,
  ArrowUp,
  ChevronDown,
  ChevronRight,
  KeyRound,
  Plus,
  Sparkles,
  Trash2,
} from 'lucide-react';
import type { ERNode } from '@/shared/api/types';

type ERColumn = ERNode['columns'][number];
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import {
  ANNOTATION_PALETTES,
  TABLE_ACCENT_KEYS,
  type TableAccentColorKey,
} from './erAnnotations';

export interface DraftTableEditorResult {
  entity: ERNode;
  accentColor?: TableAccentColorKey;
}

interface ERDraftTableModalProps {
  open: boolean;
  mode: 'create' | 'edit' | 'clone';
  defaultSchema?: string;
  initialEntity?: ERNode | null;
  initialAccentColor?: TableAccentColorKey;
  existingTableIds: string[];
  onOpenChange: (open: boolean) => void;
  onConfirm: (result: DraftTableEditorResult) => void;
}

const COMMON_TYPES = [
  'bigint',
  'int',
  'smallint',
  'varchar(64)',
  'varchar(128)',
  'varchar(255)',
  'text',
  'boolean',
  'decimal(12,2)',
  'timestamp',
  'timestamptz',
  'date',
  'jsonb',
  'uuid',
];

const QUICK_FIELD_TEMPLATES: Array<{
  id: string;
  label: string;
  tip: string;
  columns: ERColumn[];
}> = [
  {
    id: 'pk_id',
    label: '+ 主键 id',
    tip: '追加 bigint 自增主键 id',
    columns: [
      {
        name: 'id',
        data_type: 'bigint',
        nullable: false,
        is_primary_key: true,
        is_foreign_key: false,
        auto_increment: true,
        comment: '主键 ID',
      },
    ],
  },
  {
    id: 'timestamps',
    label: '+ 审计时间',
    tip: '追加 created_at 与 updated_at 字段',
    columns: [
      {
        name: 'created_at',
        data_type: 'timestamp',
        nullable: false,
        is_primary_key: false,
        is_foreign_key: false,
        default_expr: 'CURRENT_TIMESTAMP',
        comment: '创建时间',
      },
      {
        name: 'updated_at',
        data_type: 'timestamp',
        nullable: false,
        is_primary_key: false,
        is_foreign_key: false,
        default_expr: 'CURRENT_TIMESTAMP',
        comment: '更新时间',
      },
    ],
  },
  {
    id: 'soft_delete',
    label: '+ 软删除',
    tip: '追加 deleted_at 逻辑删除时间戳',
    columns: [
      {
        name: 'deleted_at',
        data_type: 'timestamp',
        nullable: true,
        is_primary_key: false,
        is_foreign_key: false,
        comment: '软删除时间（空表示未删除）',
      },
    ],
  },
  {
    id: 'tenant_id',
    label: '+ 租户 ID',
    tip: '追加多租户隔离列 tenant_id',
    columns: [
      {
        name: 'tenant_id',
        data_type: 'bigint',
        nullable: false,
        is_primary_key: false,
        is_foreign_key: false,
        comment: '所属租户 ID',
      },
    ],
  },
  {
    id: 'status',
    label: '+ 状态码',
    tip: '追加 status 状态列（可配套枚举卡片使用）',
    columns: [
      {
        name: 'status',
        data_type: 'smallint',
        nullable: false,
        is_primary_key: false,
        is_foreign_key: false,
        default_expr: '1',
        comment: '状态（1启用 0禁用）',
      },
    ],
  },
];

interface DraftIndexRow {
  name: string;
  unique: boolean;
  columnsCSV: string;
}

interface DraftCheckRow {
  name: string;
  expression: string;
}

function makeDefaultColumns(): ERColumn[] {
  return [
    {
      name: 'id',
      data_type: 'bigint',
      nullable: false,
      is_primary_key: true,
      is_foreign_key: false,
      auto_increment: true,
      comment: '主键 ID',
    },
    {
      name: 'name',
      data_type: 'varchar(128)',
      nullable: false,
      is_primary_key: false,
      is_foreign_key: false,
      comment: '名称',
    },
    {
      name: 'created_at',
      data_type: 'timestamp',
      nullable: false,
      is_primary_key: false,
      is_foreign_key: false,
      default_expr: 'CURRENT_TIMESTAMP',
      comment: '创建时间',
    },
  ];
}

/** 离线手工新建 / 编辑 / 克隆草稿表弹窗（零数据库连接依赖，直接进入画布并可导出 47 方言权威 DDL） */
export function ERDraftTableModal({
  open,
  mode,
  defaultSchema,
  initialEntity,
  initialAccentColor,
  existingTableIds,
  onOpenChange,
  onConfirm,
}: ERDraftTableModalProps) {
  const [tableName, setTableName] = useState('');
  const [schemaName, setSchemaName] = useState('');
  const [comment, setComment] = useState('');
  const [accentColor, setAccentColor] = useState<TableAccentColorKey | undefined>(undefined);
  const [columns, setColumns] = useState<ERColumn[]>([]);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [indexes, setIndexes] = useState<DraftIndexRow[]>([]);
  const [checks, setChecks] = useState<DraftCheckRow[]>([]);

  useEffect(() => {
    if (!open) return;
    if (initialEntity && (mode === 'edit' || mode === 'clone')) {
      setTableName(mode === 'clone' ? `${initialEntity.table}_draft` : initialEntity.table);
      setSchemaName(initialEntity.schema ?? defaultSchema ?? '');
      setComment(initialEntity.comment ?? '');
      setAccentColor(initialAccentColor);
      setColumns(
        initialEntity.columns.length > 0
          ? initialEntity.columns.map((c) => ({ ...c }))
          : makeDefaultColumns(),
      );
      setIndexes(
        (initialEntity.indexes ?? []).map((idx) => ({
          name: idx.name,
          unique: Boolean(idx.unique),
          columnsCSV: (idx.columns ?? []).join(', '),
        })),
      );
      setChecks(
        (initialEntity.checks ?? []).map((ck) => ({
          name: ck.name,
          expression: ck.expression,
        })),
      );
      setAdvancedOpen(
        Boolean((initialEntity.indexes && initialEntity.indexes.length > 0) || (initialEntity.checks && initialEntity.checks.length > 0)),
      );
    } else {
      setTableName('');
      setSchemaName(defaultSchema ?? '');
      setComment('');
      setAccentColor(undefined);
      setColumns(makeDefaultColumns());
      setIndexes([]);
      setChecks([]);
      setAdvancedOpen(false);
    }
  }, [open, mode, initialEntity, initialAccentColor, defaultSchema]);

  const updateCol = (idx: number, patch: Partial<ERColumn>) => {
    setColumns((prev) =>
      prev.map((c, i) => {
        if (i !== idx) return c;
        const next = { ...c, ...patch };
        if (patch.is_primary_key) {
          next.nullable = false;
        }
        return next;
      }),
    );
  };

  const moveCol = (idx: number, delta: -1 | 1) => {
    setColumns((prev) => {
      const target = idx + delta;
      if (target < 0 || target >= prev.length) return prev;
      const copy = [...prev];
      const [item] = copy.splice(idx, 1);
      copy.splice(target, 0, item!);
      return copy;
    });
  };

  const appendTemplate = (tpl: (typeof QUICK_FIELD_TEMPLATES)[number]) => {
    setColumns((prev) => {
      const existing = new Set(prev.map((c) => c.name.trim().toLowerCase()));
      const toAdd = tpl.columns.filter((c) => !existing.has(c.name.toLowerCase()));
      if (toAdd.length === 0) {
        toast.info(`字段 ${tpl.columns.map((c) => c.name).join(' / ')} 已存在`);
        return prev;
      }
      return [...prev, ...toAdd.map((c) => ({ ...c }))];
    });
  };

  const handleSubmit = () => {
    const cleanTable = tableName.trim();
    if (!cleanTable) {
      toast.warning('请填写草稿表名');
      return;
    }
    const cleanSchema = schemaName.trim();
    const targetId = cleanSchema ? `${cleanSchema}.${cleanTable}` : cleanTable;
    const origId = mode === 'edit' && initialEntity ? initialEntity.id : '';
    if (
      targetId.toLowerCase() !== origId.toLowerCase() &&
      existingTableIds.some((id) => id.toLowerCase() === targetId.toLowerCase())
    ) {
      toast.warning(`画布中已存在同名表「${targetId}」，请换一个表名`);
      return;
    }

    const validCols: ERColumn[] = [];
    const seenCols = new Set<string>();
    for (const c of columns) {
      const cname = c.name.trim();
      if (!cname) continue;
      const low = cname.toLowerCase();
      if (seenCols.has(low)) {
        toast.warning(`存在重复列名：${cname}`);
        return;
      }
      seenCols.add(low);
      validCols.push({
        ...c,
        name: cname,
        data_type: c.data_type.trim() || 'varchar(64)',
        nullable: c.is_primary_key ? false : Boolean(c.nullable),
        default_expr: c.default_expr?.trim() || undefined,
        comment: c.comment?.trim() || undefined,
      });
    }
    if (validCols.length === 0) {
      toast.warning('草稿表至少需要 1 个有效字段');
      return;
    }

    const parsedIndexes = indexes
      .map((r, i) => {
        const cols = r.columnsCSV
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);
        if (cols.length === 0) return null;
        return {
          name: r.name.trim() || `idx_${cleanTable}_${i + 1}`,
          unique: r.unique,
          primary: false,
          columns: cols,
        };
      })
      .filter((x): x is NonNullable<typeof x> => x !== null);

    const parsedChecks = checks
      .map((r, i) => {
        const expr = r.expression.trim();
        if (!expr) return null;
        return {
          name: r.name.trim() || `chk_${cleanTable}_${i + 1}`,
          expression: expr,
        };
      })
      .filter((x): x is NonNullable<typeof x> => x !== null);

    const entity: ERNode = {
      id: targetId,
      schema: cleanSchema || undefined,
      table: cleanTable,
      comment: comment.trim() || undefined,
      is_draft: true,
      columns: validCols,
      indexes: parsedIndexes.length > 0 ? parsedIndexes : undefined,
      checks: parsedChecks.length > 0 ? parsedChecks : undefined,
    };

    onConfirm({ entity, accentColor });
    onOpenChange(false);
  };

  const title =
    mode === 'edit'
      ? `编辑草稿表 · ${initialEntity?.table ?? ''}`
      : mode === 'clone'
        ? `克隆为离线草稿表推演 · ${initialEntity?.table ?? ''}`
        : '新建离线草稿表（设计态）';

  return (
    <Modal open={open} onOpenChange={onOpenChange} title={title} widthClass="max-w-4xl">
      <div className="space-y-3 text-xs">
        {/* 基本信息 + 8 色色标 */}
        <div className="grid grid-cols-1 sm:grid-cols-12 gap-2.5">
          <div className="sm:col-span-4">
            <label className="block text-[11px] text-[var(--text-secondary)] mb-1">
              表名 <span className="text-rose-400">*</span>
            </label>
            <input
              type="text"
              value={tableName}
              onChange={(e) => setTableName(e.target.value)}
              placeholder="例如：orders / payment_records"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
              autoFocus
            />
          </div>
          <div className="sm:col-span-3">
            <label className="block text-[11px] text-[var(--text-secondary)] mb-1">
              所属 Schema（可选）
            </label>
            <input
              type="text"
              value={schemaName}
              onChange={(e) => setSchemaName(e.target.value)}
              placeholder="留空继承当前模式"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
          <div className="sm:col-span-5">
            <label className="block text-[11px] text-[var(--text-secondary)] mb-1">
              表业务注释（可选）
            </label>
            <input
              type="text"
              value={comment}
              onChange={(e) => setComment(e.target.value)}
              placeholder="例如：订单主表（设计阶段草稿）"
              className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
        </div>

        {/* 快捷常用字段模板 + 表头色标 */}
        <div className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/55">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="inline-flex items-center gap-1 text-[11px] text-[var(--text-secondary)] mr-0.5">
              <Sparkles className="w-3 h-3 text-amber-400" />
              常用字段：
            </span>
            {QUICK_FIELD_TEMPLATES.map((tpl) => (
              <button
                key={tpl.id}
                type="button"
                onClick={() => appendTemplate(tpl)}
                title={tpl.tip}
                className="px-2 py-0.5 rounded border border-[var(--border-strong)] bg-[var(--bg-surface)] hover:border-amber-400 hover:text-amber-300 text-[11px] cursor-pointer transition-colors"
              >
                {tpl.label}
              </button>
            ))}
          </div>

          <div className="inline-flex items-center gap-1.5">
            <span className="text-[11px] text-[var(--text-muted)]">表头色标:</span>
            <button
              type="button"
              onClick={() => setAccentColor(undefined)}
              className={`w-4 h-4 rounded-full border cursor-pointer ${
                !accentColor ? 'ring-2 ring-white/75 scale-110' : 'opacity-70 hover:opacity-100'
              }`}
              style={{
                borderColor: '#94a3b8',
                backgroundImage:
                  'linear-gradient(135deg, transparent 44%, #f43f5e 44%, #f43f5e 56%, transparent 56%)',
              }}
              title="默认无色标"
            />
            {TABLE_ACCENT_KEYS.map((ck) => {
              const spec = ANNOTATION_PALETTES[ck];
              const active = accentColor === ck;
              return (
                <button
                  key={ck}
                  type="button"
                  onClick={() => setAccentColor(ck)}
                  className={`w-4 h-4 rounded-full border cursor-pointer transition-transform ${
                    active ? 'ring-2 ring-white/80 scale-110' : 'opacity-80 hover:opacity-100'
                  }`}
                  style={{ backgroundColor: spec.swatch, borderColor: spec.swatch }}
                  title={`表头色标：${spec.label}`}
                />
              );
            })}
          </div>
        </div>

        {/* 字段定义网格 */}
        <div className="rounded-lg border border-[var(--border-subtle)] overflow-hidden">
          <datalist id="er-draft-common-types">
            {COMMON_TYPES.map((t) => (
              <option key={t} value={t} />
            ))}
          </datalist>
          <div className="max-h-[300px] overflow-auto">
            <table className="w-full text-[11px] border-collapse">
              <thead className="sticky top-0 z-10 bg-[var(--bg-elevated)] text-[var(--text-secondary)] border-b border-[var(--border-subtle)]">
                <tr>
                  <th className="py-1.5 px-2 text-left font-medium w-[150px]">列名</th>
                  <th className="py-1.5 px-2 text-left font-medium w-[145px]">类型</th>
                  <th className="py-1.5 px-1.5 text-center font-medium w-9" title="主键">PK</th>
                  <th className="py-1.5 px-1.5 text-center font-medium w-10" title="自增">自增</th>
                  <th className="py-1.5 px-1.5 text-center font-medium w-10" title="允许空">可空</th>
                  <th className="py-1.5 px-1.5 text-center font-medium w-10" title="唯一约束">唯一</th>
                  <th className="py-1.5 px-2 text-left font-medium w-[115px]">默认值</th>
                  <th className="py-1.5 px-2 text-left font-medium">注释</th>
                  <th className="py-1.5 px-2 text-right font-medium w-[72px]">操作</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--border-subtle)]/50">
                {columns.map((col, idx) => (
                  <tr key={idx} className="hover:bg-[var(--bg-hover)]/35">
                    <td className="p-1.5">
                      <div className="flex items-center gap-1">
                        {col.is_primary_key && <KeyRound className="w-3 h-3 text-amber-400 shrink-0" />}
                        <input
                          type="text"
                          value={col.name}
                          onChange={(e) => updateCol(idx, { name: e.target.value })}
                          placeholder="col_name"
                          className="w-full px-1.5 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                        />
                      </div>
                    </td>
                    <td className="p-1.5">
                      <input
                        type="text"
                        list="er-draft-common-types"
                        value={col.data_type}
                        onChange={(e) => updateCol(idx, { data_type: e.target.value })}
                        placeholder="varchar(64)"
                        className="w-full px-1.5 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                      />
                    </td>
                    <td className="p-1 text-center">
                      <input
                        type="checkbox"
                        checked={Boolean(col.is_primary_key)}
                        onChange={(e) => updateCol(idx, { is_primary_key: e.target.checked })}
                      />
                    </td>
                    <td className="p-1 text-center">
                      <input
                        type="checkbox"
                        checked={Boolean(col.auto_increment)}
                        onChange={(e) => updateCol(idx, { auto_increment: e.target.checked })}
                      />
                    </td>
                    <td className="p-1 text-center">
                      <input
                        type="checkbox"
                        checked={Boolean(col.nullable)}
                        disabled={Boolean(col.is_primary_key)}
                        onChange={(e) => updateCol(idx, { nullable: e.target.checked })}
                      />
                    </td>
                    <td className="p-1 text-center">
                      <input
                        type="checkbox"
                        checked={Boolean(col.unique)}
                        onChange={(e) => updateCol(idx, { unique: e.target.checked })}
                      />
                    </td>
                    <td className="p-1.5">
                      <input
                        type="text"
                        value={col.default_expr ?? ''}
                        onChange={(e) => updateCol(idx, { default_expr: e.target.value })}
                        placeholder="可选默认值"
                        className="w-full px-1.5 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                      />
                    </td>
                    <td className="p-1.5">
                      <input
                        type="text"
                        value={col.comment ?? ''}
                        onChange={(e) => updateCol(idx, { comment: e.target.value })}
                        placeholder="字段说明..."
                        className="w-full px-1.5 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
                      />
                    </td>
                    <td className="p-1 text-right whitespace-nowrap">
                      <button
                        type="button"
                        disabled={idx === 0}
                        onClick={() => moveCol(idx, -1)}
                        className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] disabled:opacity-30 cursor-pointer"
                        title="上移"
                      >
                        <ArrowUp className="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        disabled={idx === columns.length - 1}
                        onClick={() => moveCol(idx, 1)}
                        className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] disabled:opacity-30 cursor-pointer"
                        title="下移"
                      >
                        <ArrowDown className="w-3 h-3" />
                      </button>
                      <button
                        type="button"
                        onClick={() => setColumns((prev) => prev.filter((_, i) => i !== idx))}
                        className="p-1 rounded hover:bg-rose-500/20 text-[var(--text-muted)] hover:text-rose-400 cursor-pointer"
                        title="删除列"
                      >
                        <Trash2 className="w-3 h-3" />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="px-2.5 py-1.5 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 flex items-center justify-between">
            <button
              type="button"
              onClick={() =>
                setColumns((prev) => [
                  ...prev,
                  {
                    name: `col_${prev.length + 1}`,
                    data_type: 'varchar(64)',
                    nullable: true,
                    is_primary_key: false,
                    is_foreign_key: false,
                  },
                ])
              }
              className="inline-flex items-center gap-1 px-2 py-1 rounded border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] text-[11px] text-[var(--text-primary)] cursor-pointer"
            >
              <Plus className="w-3 h-3" />
              新增字段
            </button>
            <span className="text-[10.5px] text-[var(--text-muted)]">
              共 {columns.length} 列 · 草稿表不改动业务库，可随时导出 47 方言 DDL 或由 MCP `apply_er_ddl` 一键落库
            </span>
          </div>
        </div>

        {/* 折叠高级区：轻量索引与 Check 约束 */}
        <div className="rounded-lg border border-[var(--border-subtle)]">
          <button
            type="button"
            onClick={() => setAdvancedOpen((v) => !v)}
            className="w-full px-3 py-1.5 flex items-center justify-between text-[11px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
          >
            <span className="inline-flex items-center gap-1">
              {advancedOpen ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
              索引与检查约束（可选，{indexes.length} 索引 / {checks.length} CHECK）
            </span>
          </button>
          {advancedOpen && (
            <div className="px-3 pb-2.5 pt-1 border-t border-[var(--border-subtle)] space-y-2.5">
              <div className="space-y-1.5">
                <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
                  <span>二级索引 / 复合唯一索引</span>
                  <button
                    type="button"
                    onClick={() =>
                      setIndexes((prev) => [...prev, { name: '', unique: false, columnsCSV: '' }])
                    }
                    className="inline-flex items-center gap-0.5 text-sky-400 hover:underline cursor-pointer"
                  >
                    <Plus className="w-3 h-3" /> 添加索引
                  </button>
                </div>
                {indexes.map((idxRow, i) => (
                  <div key={i} className="flex items-center gap-1.5">
                    <input
                      type="text"
                      value={idxRow.name}
                      onChange={(e) =>
                        setIndexes((prev) =>
                          prev.map((r, ri) => (ri === i ? { ...r, name: e.target.value } : r)),
                        )
                      }
                      placeholder="索引名（留空自动生成）"
                      className="w-44 px-2 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px]"
                    />
                    <input
                      type="text"
                      value={idxRow.columnsCSV}
                      onChange={(e) =>
                        setIndexes((prev) =>
                          prev.map((r, ri) => (ri === i ? { ...r, columnsCSV: e.target.value } : r)),
                        )
                      }
                      placeholder="列名（多列用逗号分隔，如 tenant_id, code）"
                      className="flex-1 px-2 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px]"
                    />
                    <label className="inline-flex items-center gap-1 text-[11px] shrink-0">
                      <input
                        type="checkbox"
                        checked={idxRow.unique}
                        onChange={(e) =>
                          setIndexes((prev) =>
                            prev.map((r, ri) => (ri === i ? { ...r, unique: e.target.checked } : r)),
                          )
                        }
                      />
                      唯一
                    </label>
                    <button
                      type="button"
                      onClick={() => setIndexes((prev) => prev.filter((_, ri) => ri !== i))}
                      className="p-1 rounded hover:bg-rose-500/20 text-[var(--text-muted)] hover:text-rose-400 cursor-pointer"
                    >
                      <Trash2 className="w-3 h-3" />
                    </button>
                  </div>
                ))}
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
                  <span>CHECK 检查约束</span>
                  <button
                    type="button"
                    onClick={() => setChecks((prev) => [...prev, { name: '', expression: '' }])}
                    className="inline-flex items-center gap-0.5 text-sky-400 hover:underline cursor-pointer"
                  >
                    <Plus className="w-3 h-3" /> 添加 CHECK
                  </button>
                </div>
                {checks.map((ckRow, i) => (
                  <div key={i} className="flex items-center gap-1.5">
                    <input
                      type="text"
                      value={ckRow.name}
                      onChange={(e) =>
                        setChecks((prev) =>
                          prev.map((r, ri) => (ri === i ? { ...r, name: e.target.value } : r)),
                        )
                      }
                      placeholder="约束名（可选）"
                      className="w-44 px-2 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px]"
                    />
                    <input
                      type="text"
                      value={ckRow.expression}
                      onChange={(e) =>
                        setChecks((prev) =>
                          prev.map((r, ri) => (ri === i ? { ...r, expression: e.target.value } : r)),
                        )
                      }
                      placeholder="表达式，如 amount >= 0"
                      className="flex-1 px-2 py-1 rounded bg-[var(--bg-input)] border border-[var(--border-subtle)] font-mono-code text-[11px]"
                    />
                    <button
                      type="button"
                      onClick={() => setChecks((prev) => prev.filter((_, ri) => ri !== i))}
                      className="p-1 rounded hover:bg-rose-500/20 text-[var(--text-muted)] hover:text-rose-400 cursor-pointer"
                    >
                      <Trash2 className="w-3 h-3" />
                    </button>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>

        {/* 底部操作按钮 */}
        <div className="flex justify-end gap-2 pt-1">
          <button
            type="button"
            onClick={() => onOpenChange(false)}
            className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
          >
            取消
          </button>
          <button
            type="button"
            onClick={handleSubmit}
            className="px-3.5 py-1.5 rounded bg-amber-500 hover:bg-amber-400 text-slate-950 font-semibold text-xs cursor-pointer"
          >
            {mode === 'edit' ? '保存草稿表修改' : '放入 ER 画布'}
          </button>
        </div>
      </div>
    </Modal>
  );
}
