import { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  ArrowDownLeft,
  ArrowUpRight,
  Check,
  ChevronDown,
  ChevronRight,
  Database,
  FileCode2,
  Link2,
  Loader2,
  Play,
  ShieldAlert,
  Sparkles,
  Table2,
  Trash2,
  X,
} from 'lucide-react';
import type {
  ERDBDiffResult,
  ERPlannedFKDiffItem,
  ERTableDiffItem,
} from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { QuickHelpButton } from '@/features/help/QuickHelpButton';
import type { RelatedTableCandidate } from './erCrossDbUtils';

// ============================================================================
// 1. 非阻塞轻量发现浮条：拖入带物理外键表后提示 1 跳未入画布关联表
// ============================================================================

export interface RelatedTablesSuggestionState {
  anchorNodeId: string;
  anchorTable: string;
  connId: string;
  connName: string;
  driver: string;
  database: string;
  isExternal: boolean;
  candidates: RelatedTableCandidate[];
}

interface ERRelatedTablesBannerProps {
  suggestion: RelatedTablesSuggestionState | null;
  bringingIn: boolean;
  onBringTables: (selected: RelatedTableCandidate[]) => void;
  onDismiss: () => void;
}

export function ERRelatedTablesBanner({
  suggestion,
  bringingIn,
  onBringTables,
  onDismiss,
}: ERRelatedTablesBannerProps) {
  const [pickerOpen, setPickerOpen] = useState(false);
  const [pickedKeys, setPickedKeys] = useState<Set<string>>(new Set());

  useEffect(() => {
    setPickerOpen(false);
    if (suggestion) {
      setPickedKeys(new Set(suggestion.candidates.map((c) => c.key)));
    } else {
      setPickedKeys(new Set());
    }
  }, [suggestion]);

  if (!suggestion || suggestion.candidates.length === 0) return null;

  const { candidates, anchorTable } = suggestion;
  const allowOneClick = candidates.length <= 3;
  const previewNames = candidates
    .slice(0, 3)
    .map((c) => c.table)
    .join(', ');

  const togglePick = (key: string) => {
    setPickedKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  return (
    <>
      <div className="absolute top-3 left-1/2 -translate-x-1/2 z-20 max-w-[92%] flex flex-wrap items-center gap-2 px-3 py-1.5 rounded-lg border border-sky-500/55 bg-[var(--bg-surface)]/95 shadow-2xl text-xs backdrop-blur-[2px]">
        <Sparkles className="w-3.5 h-3.5 text-sky-400 shrink-0" />
        <span className="text-[var(--text-primary)]">
          已加入 <strong className="font-mono-code">{anchorTable}</strong> · 检测到{' '}
          <strong className="text-sky-300">{candidates.length}</strong> 张 1 跳物理外键关联表未在画布中
          <span className="text-[var(--text-muted)] ml-1 font-mono-code">
            ({previewNames}
            {candidates.length > 3 ? ' ...' : ''})
          </span>
        </span>
        <div className="flex items-center gap-1.5 shrink-0">
          {allowOneClick && (
            <button
              type="button"
              disabled={bringingIn}
              onClick={() => onBringTables(candidates)}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-50 cursor-pointer"
            >
              {bringingIn && <Loader2 className="w-3 h-3 animate-spin" />}
              一键带入 ({candidates.length})
            </button>
          )}
          <button
            type="button"
            disabled={bringingIn}
            onClick={() => setPickerOpen(true)}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-sky-500/45 bg-sky-500/12 hover:bg-sky-500/22 text-sky-300 font-medium disabled:opacity-50 cursor-pointer"
          >
            按需勾选{!allowOneClick ? ` (${candidates.length})` : '...'}
          </button>
          <button
            type="button"
            onClick={onDismiss}
            className="p-0.5 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
            title="忽略（仅保留当前表与画布已有表外键）"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        </div>
      </div>

      <Modal
        open={pickerOpen}
        onOpenChange={setPickerOpen}
        title={`带入「${anchorTable}」的 1 跳物理外键关联表`}
        description="仅展示直接 1 跳且尚未在画布中的同库关联表，带入后会自动连出蓝色物理外键，不触发二次级联。"
        widthClass="max-w-lg"
      >
        <div className="space-y-3 text-xs">
          <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
            <span>
              已选 <strong className="text-[var(--text-primary)]">{pickedKeys.size}</strong> / {candidates.length} 张
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => setPickedKeys(new Set(candidates.map((c) => c.key)))}
                className="text-[var(--accent-primary)] hover:underline cursor-pointer"
              >
                全选
              </button>
              <button
                type="button"
                onClick={() => setPickedKeys(new Set())}
                className="text-[var(--text-muted)] hover:underline cursor-pointer"
              >
                清空
              </button>
            </div>
          </div>

          <div className="max-h-72 overflow-y-auto divide-y divide-[var(--border-subtle)] rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
            {candidates.map((c) => {
              const checked = pickedKeys.has(c.key);
              return (
                <label
                  key={c.key}
                  className="flex items-center gap-2.5 px-3 py-2 hover:bg-[var(--bg-hover)] cursor-pointer select-none"
                >
                  <input
                    type="checkbox"
                    checked={checked}
                    onChange={() => togglePick(c.key)}
                  />
                  {c.direction === 'parent' ? (
                    <ArrowUpRight className="w-3.5 h-3.5 text-sky-400 shrink-0" />
                  ) : (
                    <ArrowDownLeft className="w-3.5 h-3.5 text-purple-400 shrink-0" />
                  )}
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="font-mono-code font-medium text-[var(--text-primary)] truncate">
                        {c.schema ? `${c.schema}.` : ''}
                        {c.table}
                      </span>
                      <span
                        className={`px-1.5 py-0 rounded text-[10px] ${
                          c.direction === 'parent'
                            ? 'bg-sky-500/15 text-sky-300'
                            : 'bg-purple-500/15 text-purple-300'
                        }`}
                      >
                        {c.direction === 'parent' ? '主表（被引用）' : '子表（引用本表）'}
                      </span>
                    </div>
                    {(c.viaColumn || c.refColumn) && (
                      <div className="text-[10.5px] text-[var(--text-muted)] font-mono-code truncate">
                        {c.direction === 'parent'
                          ? `${anchorTable}.${c.viaColumn} → ${c.table}.${c.refColumn}`
                          : `${c.table}.${c.viaColumn} → ${anchorTable}.${c.refColumn}`}
                      </div>
                    )}
                  </div>
                </label>
              );
            })}
          </div>

          <div className="flex justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={() => setPickerOpen(false)}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={bringingIn || pickedKeys.size === 0}
              onClick={() => {
                const chosen = candidates.filter((c) => pickedKeys.has(c.key));
                setPickerOpen(false);
                onBringTables(chosen);
              }}
              className="inline-flex items-center gap-1 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-50 cursor-pointer"
            >
              {bringingIn && <Loader2 className="w-3 h-3 animate-spin" />}
              带入所选 ({pickedKeys.size})
            </button>
          </div>
        </div>
      </Modal>
    </>
  );
}

// ============================================================================
// 2. 从库刷新（DB → 画布）有损画布保护弹窗：绝不静默删掉库中已不存在的表节点
// ============================================================================

export interface MissingTableResolutionItem {
  nodeId: string;
  tableName: string;
  schema: string;
  sourceLabel: string;
  customEdgeCount: number;
}

interface ERRefreshProtectModalProps {
  open: boolean;
  items: MissingTableResolutionItem[];
  onOpenChange: (open: boolean) => void;
  onConfirm: (actions: Record<string, 'convert_draft' | 'keep_snapshot' | 'remove'>) => void;
}

export function ERRefreshProtectModal({
  open,
  items,
  onOpenChange,
  onConfirm,
}: ERRefreshProtectModalProps) {
  const [actions, setActions] = useState<Record<string, 'convert_draft' | 'keep_snapshot' | 'remove'>>({});

  useEffect(() => {
    if (open) {
      const init: Record<string, 'convert_draft' | 'keep_snapshot' | 'remove'> = {};
      for (const it of items) {
        init[it.nodeId] = 'convert_draft';
      }
      setActions(init);
    }
  }, [open, items]);

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title="从库刷新保护：以下表在数据库中未找到"
      description="为防止线上改名/删表导致画布上手绘连线与批注静默丢失，请决定每张表的画布处置方式（绝不影响数据库）。"
      widthClass="max-w-xl"
    >
      <div className="space-y-3 text-xs">
        <div className="max-h-72 overflow-y-auto divide-y divide-[var(--border-subtle)] rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)]">
          {items.map((it) => {
            const act = actions[it.nodeId] ?? 'convert_draft';
            return (
              <div key={it.nodeId} className="p-2.5 flex items-center justify-between gap-3">
                <div className="min-w-0">
                  <div className="flex items-center gap-1.5">
                    <Table2 className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                    <span className="font-mono-code font-semibold text-[var(--text-primary)] truncate">
                      {it.schema ? `${it.schema}.` : ''}
                      {it.tableName}
                    </span>
                    {it.sourceLabel && (
                      <span className="px-1.5 py-0 rounded bg-cyan-500/15 text-cyan-300 text-[10px] font-mono-code">
                        {it.sourceLabel}
                      </span>
                    )}
                  </div>
                  <div className="text-[10.5px] text-[var(--text-muted)] mt-0.5">
                    {it.customEdgeCount > 0
                      ? `关联了 ${it.customEdgeCount} 条自定义连线/批注线`
                      : '数据库中未找到该表（可能已删除或重命名）'}
                  </div>
                </div>
                <select
                  value={act}
                  onChange={(e) =>
                    setActions((prev) => ({
                      ...prev,
                      [it.nodeId]: e.target.value as 'convert_draft' | 'keep_snapshot' | 'remove',
                    }))
                  }
                  className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs cursor-pointer shrink-0"
                >
                  <option value="convert_draft">转为离线草稿保留（推荐）</option>
                  <option value="keep_snapshot">原样保留静态快照</option>
                  <option value="remove">从画布移出</option>
                </select>
              </div>
            );
          })}
        </div>

        <div className="flex justify-end gap-2 pt-1">
          <button
            type="button"
            onClick={() => onOpenChange(false)}
            className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            保留全部原样
          </button>
          <button
            type="button"
            onClick={() => onConfirm(actions)}
            className="px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
          >
            应用处置方案
          </button>
        </div>
      </div>
    </Modal>
  );
}

// ============================================================================
// 3. 落库同步 (DDL) 交互式预览与勾选执行弹窗（画布 → DB）
// ============================================================================

interface ERApplyDDLModalProps {
  open: boolean;
  loading: boolean;
  applying: boolean;
  report: ERDBDiffResult | null;
  onOpenChange: (open: boolean) => void;
  onRefreshDiff: () => void;
  onOpenSqlTab: (sql: string, title: string) => void;
  onConvertMissingToDraft: (tableId: string) => void;
  onRemoveMissingFromCanvas: (tableId: string) => void;
  onApplySelected: (params: {
    selectedTableIds: string[];
    selectedFkEdgeIds: string[];
  }) => void;
}

const TABLE_STATUS_META: Record<
  ERTableDiffItem['status'],
  { label: string; cls: string }
> = {
  uncreated_draft: {
    label: '新建草稿表',
    cls: 'bg-emerald-500/15 text-emerald-300 border-emerald-500/40',
  },
  promotable_draft: {
    label: '草稿转正',
    cls: 'bg-sky-500/15 text-sky-300 border-sky-500/40',
  },
  drifted: {
    label: '结构漂移',
    cls: 'bg-amber-500/15 text-amber-300 border-amber-500/40',
  },
  missing_in_db: {
    label: '库中已不存在',
    cls: 'bg-red-500/15 text-red-300 border-red-500/40',
  },
};

export function ERApplyDDLModal({
  open,
  loading,
  applying,
  report,
  onOpenChange,
  onRefreshDiff,
  onOpenSqlTab,
  onConvertMissingToDraft,
  onRemoveMissingFromCanvas,
  onApplySelected,
}: ERApplyDDLModalProps) {
  const [selectedTables, setSelectedTables] = useState<Set<string>>(new Set());
  const [selectedFks, setSelectedFks] = useState<Set<string>>(new Set());
  const [expandedKeys, setExpandedKeys] = useState<Set<string>>(new Set());

  // 每次打开新报告时按风险分级初始化默认勾选：安全新增默认勾选，高危漂移/重建默认不勾
  useEffect(() => {
    if (!report) return;
    const initT = new Set<string>();
    const initF = new Set<string>();
    const initExp = new Set<string>();

    for (const td of report.table_diffs) {
      if (td.status === 'uncreated_draft') {
        initT.add(td.table_id);
        if (initExp.size < 2) initExp.add(`tbl:${td.table_id}`);
      } else if (td.status === 'promotable_draft' && !td.has_destructive && !td.requires_rebuild) {
        initT.add(td.table_id);
      }
      // drifted 或 has_destructive 默认不勾选，避免旧快照误删 DBA 线上新加列
    }
    for (const fk of report.planned_fk_diffs) {
      if (fk.status === 'pending' && !fk.requires_rebuild) {
        initF.add(fk.edge_id);
      } else if (fk.status === 'source_uncreated' && initT.has(fk.source)) {
        initF.add(fk.edge_id);
      }
    }
    setSelectedTables(initT);
    setSelectedFks(initF);
    setExpandedKeys(initExp);
  }, [report]);

  const groupedTablesBySchema = useMemo(() => {
    if (!report) return [] as Array<[string, ERTableDiffItem[]]>;
    const map = new Map<string, ERTableDiffItem[]>();
    for (const td of report.table_diffs) {
      const sch = td.schema || report.schema || '默认模式';
      const arr = map.get(sch) ?? [];
      arr.push(td);
      map.set(sch, arr);
    }
    return Array.from(map.entries());
  }, [report]);

  const pendingOrSourceUncreatedFks = useMemo(
    () => (report?.planned_fk_diffs ?? []).filter((f) => f.status !== 'fulfilled'),
    [report],
  );

  // 检测依赖冲突：勾选了子表或外键，但目标草稿父表未被勾选
  const dependencyWarnings = useMemo(() => {
    if (!report) return [] as Array<{ message: string; missingParentId: string }>;
    const uncreatedSet = new Set(
      report.table_diffs.filter((t) => t.status === 'uncreated_draft').map((t) => t.table_id),
    );
    const out: Array<{ message: string; missingParentId: string }> = [];
    const seen = new Set<string>();
    for (const fk of report.planned_fk_diffs) {
      if (fk.status === 'fulfilled') continue;
      const relevant =
        selectedFks.has(fk.edge_id) ||
        (fk.status === 'source_uncreated' && selectedTables.has(fk.source));
      if (!relevant) continue;
      if (uncreatedSet.has(fk.target) && !selectedTables.has(fk.target)) {
        const k = `${fk.source}->${fk.target}`;
        if (seen.has(k)) continue;
        seen.add(k);
        out.push({
          missingParentId: fk.target,
          message: `外键 ${fk.source} → ${fk.target} 依赖未勾选的草稿父表「${fk.target}」（落库时将自动跳过该外键，或点击右侧顺带勾选父表）`,
        });
      }
    }
    return out;
  }, [report, selectedTables, selectedFks]);

  // 汇总当前勾选对应的预览 DDL（用于统计条数与「在 SQL 页签打开」）
  const selectedDDLPreview = useMemo(() => {
    if (!report) return [] as string[];
    const stmts: string[] = [];
    for (const td of report.table_diffs) {
      if (td.status === 'missing_in_db') continue;
      if (!selectedTables.has(td.table_id)) continue;
      stmts.push(...(td.sync_statements ?? []));
    }
    for (const fk of report.planned_fk_diffs) {
      if (fk.status !== 'pending') continue;
      if (!selectedFks.has(fk.edge_id)) continue;
      stmts.push(...(fk.sync_statements ?? []));
    }
    return stmts;
  }, [report, selectedTables, selectedFks]);

  const actionableCount = useMemo(() => {
    if (!report) return 0;
    const tCount = report.table_diffs.filter(
      (t) => t.status !== 'missing_in_db' && selectedTables.has(t.table_id),
    ).length;
    const fCount = report.planned_fk_diffs.filter(
      (f) => f.status === 'pending' && selectedFks.has(f.edge_id),
    ).length;
    return tCount + fCount;
  }, [report, selectedTables, selectedFks]);

  const toggleTable = (tableId: string) => {
    setSelectedTables((prev) => {
      const next = new Set(prev);
      if (next.has(tableId)) next.delete(tableId);
      else next.add(tableId);
      return next;
    });
  };

  const toggleFk = (edgeId: string) => {
    setSelectedFks((prev) => {
      const next = new Set(prev);
      if (next.has(edgeId)) next.delete(edgeId);
      else next.add(edgeId);
      return next;
    });
  };

  const toggleExpand = (k: string) => {
    setExpandedKeys((prev) => {
      const next = new Set(prev);
      if (next.has(k)) next.delete(k);
      else next.add(k);
      return next;
    });
  };

  const selectSafeDefaults = () => {
    if (!report) return;
    const t = new Set<string>();
    const f = new Set<string>();
    for (const td of report.table_diffs) {
      if (td.status === 'uncreated_draft') t.add(td.table_id);
      else if (td.status === 'promotable_draft' && !td.has_destructive && !td.requires_rebuild) {
        t.add(td.table_id);
      }
    }
    for (const fk of report.planned_fk_diffs) {
      if (fk.status === 'pending' && !fk.requires_rebuild) f.add(fk.edge_id);
      else if (fk.status === 'source_uncreated' && t.has(fk.source)) f.add(fk.edge_id);
    }
    setSelectedTables(t);
    setSelectedFks(f);
  };

  return (
    <Modal
      open={open}
      onOpenChange={onOpenChange}
      title="落库同步 (DDL) — 画布设计 → 数据库"
      description="按目标库、模式与表逐项预览 47 方言权威 DDL，自由勾选执行或放弃。高危变更默认不勾选，执行后自动转正草稿表。"
      widthClass="max-w-3xl"
    >
      <div className="space-y-3 text-xs">
        {loading ? (
          <div className="py-12 flex items-center justify-center gap-2 text-[var(--text-muted)]">
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
            正在连接主库逐表比对结构并生成 47 方言权威 DDL...
          </div>
        ) : !report ? (
          <div className="py-8 text-center text-[var(--text-muted)]">未能生成落库同步计划</div>
        ) : (
          <>
            {/* 目标作用域总览头 */}
            <div className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Database className="w-4 h-4 text-[var(--accent-primary)] shrink-0" />
                <span className="font-semibold text-[var(--text-primary)]">
                  目标库：{report.conn_name || report.conn_id}
                  {report.database ? ` / ${report.database}` : ''}
                  {report.schema ? ` · ${report.schema}` : ''}
                </span>
                <span className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] font-mono-code text-[10.5px] text-sky-300">
                  {report.dialect}
                </span>
              </div>
              <div className="flex items-center gap-3">
                <QuickHelpButton
                  topicId="er-sync-and-ai-mcp"
                  label="同步规则说明"
                  title="查看「从库刷新」与「落库同步 (DDL)」安全边界对比"
                />
                <button
                  type="button"
                  onClick={onRefreshDiff}
                  className="text-[11px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                >
                  重新比对
                </button>
              </div>
            </div>

            {/* 跳过外部只读引用表提示 */}
            {report.skipped_external_tables && report.skipped_external_tables.length > 0 && (
              <div className="px-2.5 py-1.5 rounded border border-cyan-500/35 bg-cyan-500/10 text-cyan-200 text-[11px]">
                已自动跳过 {report.skipped_external_tables.length} 张外部库只读引用表（落库同步仅操作主连接主库）：
                <span className="font-mono-code ml-1">
                  {report.skipped_external_tables.slice(0, 6).join('、')}
                  {report.skipped_external_tables.length > 6 ? ' 等' : ''}
                </span>
              </div>
            )}

            {/* 同步状态总览 */}
            {report.in_sync ? (
              <div className="p-4 rounded-lg border border-emerald-500/40 bg-emerald-500/10 text-emerald-300 flex items-center gap-2">
                <Check className="w-4 h-4 shrink-0" />
                <span>{report.summary_text}</span>
              </div>
            ) : (
              <>
                {/* 快捷选择与依赖联动告警 */}
                <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
                  <span className="text-[var(--text-secondary)]">{report.summary_text}</span>
                  <div className="flex items-center gap-2 shrink-0">
                    <button
                      type="button"
                      onClick={selectSafeDefaults}
                      className="text-emerald-400 hover:underline cursor-pointer"
                    >
                      仅选安全项
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setSelectedTables(new Set());
                        setSelectedFks(new Set());
                      }}
                      className="text-[var(--text-muted)] hover:underline cursor-pointer"
                    >
                      全部放弃
                    </button>
                  </div>
                </div>

                {dependencyWarnings.length > 0 && (
                  <div className="p-2 rounded-lg border border-amber-500/45 bg-amber-500/10 space-y-1 text-[11px] text-amber-200">
                    {dependencyWarnings.map((w, idx) => (
                      <div key={idx} className="flex items-center justify-between gap-2">
                        <span className="flex items-center gap-1.5">
                          <AlertTriangle className="w-3.5 h-3.5 text-amber-400 shrink-0" />
                          {w.message}
                        </span>
                        <button
                          type="button"
                          onClick={() =>
                            setSelectedTables((prev) => {
                              const next = new Set(prev);
                              next.add(w.missingParentId);
                              return next;
                            })
                          }
                          className="px-2 py-0.5 rounded bg-amber-500/25 hover:bg-amber-500/40 text-amber-100 shrink-0 cursor-pointer"
                        >
                          顺带勾选父表
                        </button>
                      </div>
                    ))}
                  </div>
                )}

                {/* 分组变更清单（Schema → 表 & 规划外键） */}
                <div className="max-h-[46vh] overflow-y-auto space-y-2.5 pr-0.5">
                  {groupedTablesBySchema.map(([schemaName, list]) => (
                    <div
                      key={schemaName}
                      className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] overflow-hidden"
                    >
                      <div className="px-3 py-1.5 bg-[var(--bg-elevated)]/80 border-b border-[var(--border-subtle)] flex items-center justify-between text-[11px]">
                        <span className="font-semibold text-[var(--text-secondary)]">
                          模式 (Schema)：<span className="font-mono-code text-[var(--text-primary)]">{schemaName}</span>
                        </span>
                        <span className="text-[var(--text-muted)]">{list.length} 张表差异</span>
                      </div>

                      <div className="divide-y divide-[var(--border-subtle)]/80">
                        {list.map((td) => {
                          const expKey = `tbl:${td.table_id}`;
                          const isExp = expandedKeys.has(expKey);
                          const checked = selectedTables.has(td.table_id);
                          const meta = TABLE_STATUS_META[td.status];
                          const isMissing = td.status === 'missing_in_db';
                          const hasStmts = (td.sync_statements?.length ?? 0) > 0;
                          return (
                            <div key={td.table_id} className="p-2.5 space-y-1.5">
                              <div className="flex items-start gap-2">
                                {!isMissing ? (
                                  <input
                                    type="checkbox"
                                    className="mt-0.5 cursor-pointer"
                                    checked={checked}
                                    onChange={() => toggleTable(td.table_id)}
                                  />
                                ) : (
                                  <ShieldAlert className="w-3.5 h-3.5 text-red-400 mt-0.5 shrink-0" />
                                )}

                                <div className="min-w-0 flex-1">
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="font-mono-code font-semibold text-[var(--text-primary)]">
                                      {td.table_id}
                                    </span>
                                    <span className={`px-1.5 py-0 rounded border text-[10px] ${meta.cls}`}>
                                      {meta.label}
                                    </span>
                                    {td.has_destructive && (
                                      <span className="px-1.5 py-0 rounded bg-red-500/20 border border-red-500/45 text-red-300 text-[10px] font-medium">
                                        高危：含删列/改类型（默认不勾选）
                                      </span>
                                    )}
                                    {td.requires_rebuild && (
                                      <span className="px-1.5 py-0 rounded bg-amber-500/20 border border-amber-500/45 text-amber-300 text-[10px]">
                                        触发事务内整表重建
                                      </span>
                                    )}
                                  </div>
                                  <div className="text-[11px] text-[var(--text-secondary)] mt-0.5">
                                    {td.summary}
                                  </div>
                                </div>

                                <div className="flex items-center gap-1 shrink-0">
                                  {isMissing ? (
                                    <>
                                      <button
                                        type="button"
                                        onClick={() => onConvertMissingToDraft(td.table_id)}
                                        className="px-2 py-0.5 rounded border border-amber-500/45 bg-amber-500/12 hover:bg-amber-500/22 text-amber-300 text-[11px] cursor-pointer"
                                      >
                                        转为草稿表
                                      </button>
                                      <button
                                        type="button"
                                        onClick={() => onRemoveMissingFromCanvas(td.table_id)}
                                        className="inline-flex items-center gap-0.5 px-2 py-0.5 rounded border border-red-500/40 bg-red-500/12 hover:bg-red-500/22 text-red-300 text-[11px] cursor-pointer"
                                      >
                                        <Trash2 className="w-3 h-3" />
                                        移出画布
                                      </button>
                                    </>
                                  ) : (
                                    hasStmts && (
                                      <button
                                        type="button"
                                        onClick={() => toggleExpand(expKey)}
                                        className="inline-flex items-center gap-0.5 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
                                      >
                                        {isExp ? (
                                          <ChevronDown className="w-3 h-3" />
                                        ) : (
                                          <ChevronRight className="w-3 h-3" />
                                        )}
                                        预览 DDL ({td.sync_statements.length})
                                      </button>
                                    )
                                  )}
                                </div>
                              </div>

                              {isExp && hasStmts && (
                                <div className="pl-5 space-y-1">
                                  {td.warnings && td.warnings.length > 0 && (
                                    <div className="text-[10.5px] text-amber-300 space-y-0.5">
                                      {td.warnings.map((w, i) => (
                                        <div key={i}>⚠ {w}</div>
                                      ))}
                                    </div>
                                  )}
                                  <pre className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-[11px] overflow-x-auto max-h-44 whitespace-pre-wrap select-text text-[var(--text-primary)]">
                                    {td.sync_statements.join(';\n\n')};
                                  </pre>
                                </div>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    </div>
                  ))}

                  {/* 待落库规划外键清单 */}
                  {pendingOrSourceUncreatedFks.length > 0 && (
                    <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] overflow-hidden">
                      <div className="px-3 py-1.5 bg-[var(--bg-elevated)]/80 border-b border-[var(--border-subtle)] flex items-center justify-between text-[11px]">
                        <span className="font-semibold text-[var(--text-secondary)] flex items-center gap-1.5">
                          <Link2 className="w-3.5 h-3.5 text-emerald-400" />
                          规划物理外键 (planned_fk)
                        </span>
                        <span className="text-[var(--text-muted)]">
                          {pendingOrSourceUncreatedFks.length} 条
                        </span>
                      </div>
                      <div className="divide-y divide-[var(--border-subtle)]/80">
                        {pendingOrSourceUncreatedFks.map((fk: ERPlannedFKDiffItem) => {
                          const expKey = `fk:${fk.edge_id}`;
                          const isExp = expandedKeys.has(expKey);
                          const checked = selectedFks.has(fk.edge_id);
                          const hasStmts = (fk.sync_statements?.length ?? 0) > 0;
                          const pairDesc = (fk.column_pairs ?? [])
                            .map((p) => `${p.sourceColumn}→${p.targetColumn}`)
                            .join(', ');
                          return (
                            <div key={fk.edge_id} className="p-2.5 space-y-1.5">
                              <div className="flex items-start gap-2">
                                <input
                                  type="checkbox"
                                  className="mt-0.5 cursor-pointer"
                                  checked={checked}
                                  onChange={() => toggleFk(fk.edge_id)}
                                />
                                <div className="min-w-0 flex-1">
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="font-mono-code font-medium text-[var(--text-primary)]">
                                      {fk.source} → {fk.target}
                                    </span>
                                    {fk.status === 'source_uncreated' ? (
                                      <span className="px-1.5 py-0 rounded bg-sky-500/15 text-sky-300 text-[10px]">
                                        随新建表内联创建
                                      </span>
                                    ) : (
                                      <span className="px-1.5 py-0 rounded bg-emerald-500/15 text-emerald-300 text-[10px]">
                                        待追加外键约束
                                      </span>
                                    )}
                                    {fk.requires_rebuild && (
                                      <span className="px-1.5 py-0 rounded bg-amber-500/20 text-amber-300 text-[10px]">
                                        触发整表重建（默认不勾）
                                      </span>
                                    )}
                                  </div>
                                  <div className="text-[11px] text-[var(--text-muted)] font-mono-code mt-0.5">
                                    {fk.fk_name ? `${fk.fk_name} · ` : ''}
                                    {pairDesc || '未指定列映射'}
                                  </div>
                                </div>
                                {hasStmts && (
                                  <button
                                    type="button"
                                    onClick={() => toggleExpand(expKey)}
                                    className="inline-flex items-center gap-0.5 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] shrink-0 cursor-pointer"
                                  >
                                    {isExp ? (
                                      <ChevronDown className="w-3 h-3" />
                                    ) : (
                                      <ChevronRight className="w-3 h-3" />
                                    )}
                                    预览 DDL
                                  </button>
                                )}
                              </div>
                              {isExp && hasStmts && (
                                <pre className="ml-5 p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] font-mono-code text-[11px] overflow-x-auto max-h-40 whitespace-pre-wrap select-text text-[var(--text-primary)]">
                                  {(fk.sync_statements ?? []).join(';\n\n')};
                                </pre>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    </div>
                  )}
                </div>
              </>
            )}

            {/* 底部执行与导出操作条 */}
            <div className="flex flex-wrap items-center justify-between gap-2 pt-2 border-t border-[var(--border-subtle)]">
              <div className="text-[11px] text-[var(--text-secondary)]">
                {!report.in_sync && (
                  <>
                    已选 <strong className="text-[var(--text-primary)]">{actionableCount}</strong> 项变更（预估{' '}
                    <strong className="text-[var(--text-primary)]">{selectedDDLPreview.length}</strong> 条 DDL）
                  </>
                )}
              </div>
              <div className="flex items-center gap-2">
                {selectedDDLPreview.length > 0 && (
                  <button
                    type="button"
                    onClick={() => {
                      onOpenSqlTab(
                        `${selectedDDLPreview.join(';\n\n')};`,
                        `ER 落库 DDL · ${report.diagram_name}`,
                      );
                    }}
                    className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
                  >
                    <FileCode2 className="w-3.5 h-3.5 text-sky-400" />
                    在 SQL 页签审阅
                  </button>
                )}
                <button
                  type="button"
                  onClick={() => onOpenChange(false)}
                  className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  关闭
                </button>
                {!report.in_sync && (
                  <button
                    type="button"
                    disabled={applying || actionableCount === 0}
                    onClick={() =>
                      onApplySelected({
                        selectedTableIds: Array.from(selectedTables),
                        selectedFkEdgeIds: Array.from(selectedFks),
                      })
                    }
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-45 cursor-pointer"
                  >
                    {applying ? (
                      <Loader2 className="w-3.5 h-3.5 animate-spin" />
                    ) : (
                      <Play className="w-3.5 h-3.5" />
                    )}
                    执行所选变更 ({actionableCount})
                  </button>
                )}
              </div>
            </div>
          </>
        )}
      </div>
    </Modal>
  );
}
