import { useMemo, useState } from 'react';
import {
  Check,
  Code2,
  KeyRound,
  Loader2,
  Pencil,
  Plus,
  RotateCcw,
  Trash2,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type EditCandidate } from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import {
  buildRowChangesFromResultSet,
  tabRuntime,
  useTabRuntime,
  type ResultSetState,
} from '@/entities/query/tabRuntimeStore';

interface GridEditBarProps {
  tab: WorkbenchTab;
  resultSet: ResultSetState | null;
  selectedRowIndices: number[];
  onRefreshAfterApply: () => void;
}

/**
 * 结果网格直接编辑控制条：
 * - 单表真实主键直编 + JOIN 多表目标表选择确认弹窗
 * - 新增行 / 删行标记 / 预览生成 DML / 乐观锁批量提交 / 一键放弃
 */
export function GridEditBar({ tab, resultSet, selectedRowIndices, onRefreshAfterApply }: GridEditBarProps) {
  const rt = useTabRuntime(tab.id);
  const updateTab = useWorkbenchStore((s) => s.updateTab);

  const [busy, setBusy] = useState(false);
  const [joinCandidates, setJoinCandidates] = useState<EditCandidate[]>([]);
  const [previewSQLs, setPreviewSQLs] = useState<string[] | null>(null);

  const pendingChanges = useMemo(() => buildRowChangesFromResultSet(resultSet), [resultSet]);
  const changeCount = pendingChanges.length;

  const beginEdit = async (schemaHint = '', tableHint = '') => {
    if (!resultSet || !resultSet.sql.trim() || tab.sessionStatus !== 'open') {
      toast.warning('当前没有可编辑的结果集');
      return;
    }
    setBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/query/edit/begin', {
        body: {
          session_id: tab.sessionId,
          sql: resultSet.sql,
          schema_hint: schemaHint || tab.schema || undefined,
          table_hint: tableHint || tab.tableName || undefined,
        },
      });
      if (error || !data) {
        toast.error('分析编辑权限失败', extractApiError(error));
        return;
      }

      if (data.multi_table && data.candidates.length > 0 && !tableHint) {
        setJoinCandidates(data.candidates);
        return;
      }

      if (!data.editable) {
        toast.warning('该结果集暂不支持直接编辑', data.readonly_reason || '查询未定位到具有主键的目标基表');
        return;
      }

      setJoinCandidates([]);
      tabRuntime.updateResultSet(tab.id, resultSet.id, (prev) => ({
        ...prev,
        editMode: true,
        editPlan: data,
      }));
      toast.success(
        `已进入编辑模式：${data.schema ? `${data.schema}.` : ''}${data.table}`,
        data.primary_key.length > 0 ? `主键列：${data.primary_key.join(', ')}` : '无显式主键，将按全列乐观锁匹配',
      );
    } finally {
      setBusy(false);
    }
  };

  const handleInsertRow = () => {
    if (!resultSet) return;
    const emptyRow = resultSet.columns.map(() => null);
    tabRuntime.updateResultSet(tab.id, resultSet.id, (prev) => ({
      ...prev,
      insertedRows: [emptyRow, ...prev.insertedRows],
    }));
  };

  const handleToggleDeleteSelected = () => {
    if (!resultSet) return;
    if (selectedRowIndices.length === 0) {
      toast.info('请先点击选择要删除的数据行');
      return;
    }
    tabRuntime.updateResultSet(tab.id, resultSet.id, (prev) => {
      const nextSet = new Set(prev.deletedRowIndices);
      for (const idx of selectedRowIndices) {
        if (idx >= 0 && idx < prev.rows.length) {
          if (nextSet.has(idx)) nextSet.delete(idx);
          else nextSet.add(idx);
        }
      }
      return { ...prev, deletedRowIndices: Array.from(nextSet) };
    });
  };

  const handleDiscard = () => {
    if (!resultSet) return;
    tabRuntime.updateResultSet(tab.id, resultSet.id, (prev) => ({
      ...prev,
      editMode: false,
      dirtyCells: {},
      insertedRows: [],
      deletedRowIndices: [],
    }));
    toast.info('已放弃未保存的网格修改');
  };

  const handlePreviewSQL = async () => {
    if (!resultSet?.editPlan?.table || changeCount === 0) return;
    setBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/query/edit/preview', {
        body: {
          session_id: tab.sessionId,
          schema: resultSet.editPlan.schema || undefined,
          table: resultSet.editPlan.table,
          optimistic: true,
          changes: pendingChanges,
        },
      });
      if (error || !data) {
        toast.error('生成预览 SQL 失败', extractApiError(error));
        return;
      }
      setPreviewSQLs(data.statements);
    } finally {
      setBusy(false);
    }
  };

  const handleApply = async () => {
    if (!resultSet?.editPlan?.table || changeCount === 0) return;
    setBusy(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/query/edit/apply', {
        body: {
          session_id: tab.sessionId,
          schema: resultSet.editPlan.schema || undefined,
          table: resultSet.editPlan.table,
          optimistic: true,
          changes: pendingChanges,
        },
      });
      if (error || !data) {
        toast.error('提交更改失败', extractApiError(error));
        return;
      }
      if (data.tx) {
        updateTab(tab.id, { tx: data.tx });
      }
      tabRuntime.updateResultSet(tab.id, resultSet.id, (prev) => ({
        ...prev,
        dirtyCells: {},
        insertedRows: [],
        deletedRowIndices: [],
      }));
      setPreviewSQLs(null);
      toast.success(
        `保存成功：已应用 ${data.applied_count} 项变更（影响 ${data.affected_rows} 行）`,
      );
      onRefreshAfterApply();
    } finally {
      setBusy(false);
    }
  };

  if (!resultSet || resultSet.columns.length === 0) return null;

  return (
    <>
      <div className="inline-flex items-center gap-1 border-l border-[var(--border-subtle)] pl-2">
        {!resultSet.editMode ? (
          <button
            type="button"
            disabled={busy || rt.running || tab.sessionStatus !== 'open'}
            onClick={() => beginEdit()}
            className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
            title="开启结果网格直编（自动探测真实主键或弹出多表确认）"
          >
            {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Pencil className="w-3.5 h-3.5 text-[var(--accent-primary)]" />}
            编辑数据
          </button>
        ) : (
          <>
            <span
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-[var(--accent-primary)]/15 text-[var(--accent-primary)] text-[11px] font-medium"
              title={`目标表：${resultSet.editPlan?.schema ? `${resultSet.editPlan.schema}.` : ''}${resultSet.editPlan?.table}`}
            >
              <KeyRound className="w-3 h-3" />
              {resultSet.editPlan?.table}
            </span>

            <button
              type="button"
              onClick={handleInsertRow}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="在顶部新增一行"
            >
              <Plus className="w-3.5 h-3.5 text-[var(--accent-success)]" />
              新增行
            </button>

            <button
              type="button"
              onClick={handleToggleDeleteSelected}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              title="标记或取消删除已选行"
            >
              <Trash2 className="w-3.5 h-3.5 text-[var(--accent-danger)]" />
              删行
            </button>

            <button
              type="button"
              disabled={busy || changeCount === 0}
              onClick={handlePreviewSQL}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
              title="预览将要执行的 DML 语句"
            >
              <Code2 className="w-3.5 h-3.5" />
              预览 SQL
            </button>

            <button
              type="button"
              disabled={busy || changeCount === 0}
              onClick={handleApply}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs bg-[var(--accent-success)] text-white hover:opacity-90 disabled:opacity-40 cursor-pointer font-medium"
              title="按乐观锁批量写入数据库"
            >
              {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
              提交 ({changeCount})
            </button>

            <button
              type="button"
              disabled={busy}
              onClick={handleDiscard}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
              title="放弃全部未提交修改并退出编辑模式"
            >
              <RotateCcw className="w-3.5 h-3.5" />
              退出
            </button>
          </>
        )}
      </div>

      {/* JOIN 多表编辑确认弹窗 */}
      <Modal
        open={joinCandidates.length > 0}
        onOpenChange={(open) => {
          if (!open) setJoinCandidates([]);
        }}
        title="多表查询：请选择本次编辑的目标基表"
        description="检测到当前结果集来自多表 JOIN，请指定要写回的唯一目标表（将使用该表的真实主键定位记录）"
        widthClass="max-w-lg"
      >
        <div className="space-y-2">
          {joinCandidates.map((cand) => (
            <button
              key={`${cand.schema}.${cand.table}.${cand.alias}`}
              type="button"
              onClick={() => void beginEdit(cand.schema ?? '', cand.table)}
              className="w-full text-left px-3 py-2.5 rounded-lg border border-[var(--border-subtle)] hover:border-[var(--accent-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
            >
              <div className="flex items-center justify-between text-xs font-semibold text-[var(--text-primary)]">
                <span>
                  {cand.schema ? `${cand.schema}.` : ''}
                  {cand.table}
                  {cand.alias ? ` (别名 ${cand.alias})` : ''}
                </span>
                <span className="text-[11px] font-normal text-[var(--accent-primary)]">
                  {cand.primary_key.length > 0 ? `PK: ${cand.primary_key.join(', ')}` : '无显式主键'}
                </span>
              </div>
            </button>
          ))}
        </div>
      </Modal>

      {/* DML 预览弹窗 */}
      <Modal
        open={previewSQLs !== null}
        onOpenChange={(open) => {
          if (!open) setPreviewSQLs(null);
        }}
        title={`DML 变更预览（共 ${previewSQLs?.length ?? 0} 条）`}
        description="以下语句将在提交时按乐观锁受影响行数校验并执行，请核对无误后提交"
        widthClass="max-w-3xl"
      >
        <pre className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-xs leading-relaxed whitespace-pre-wrap break-all max-h-[50vh] overflow-auto">
          {(previewSQLs ?? []).join(';\n\n') + (previewSQLs && previewSQLs.length > 0 ? ';' : '')}
        </pre>
        <div className="mt-4 flex justify-end gap-2">
          <button
            type="button"
            onClick={() => setPreviewSQLs(null)}
            className="px-3 py-1.5 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
          >
            返回修改
          </button>
          <button
            type="button"
            disabled={busy}
            onClick={handleApply}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-md bg-[var(--accent-success)] text-white hover:opacity-90 text-xs font-medium cursor-pointer"
          >
            {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
            确认执行并提交
          </button>
        </div>
      </Modal>
    </>
  );
}
