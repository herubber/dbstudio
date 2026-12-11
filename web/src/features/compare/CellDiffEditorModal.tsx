import { useEffect, useState } from 'react';
import { ArrowRight, Check, Copy, RotateCcw, ShieldCheck } from 'lucide-react';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';
import { formatCellText } from '@/features/result-grid/cellFormat';
import { safeCopyText } from '@/shared/lib/clipboard';

export interface CellEditContext {
  table: string;
  rowIdx: number;
  rowKind: 'insert' | 'update' | 'delete';
  colName: string;
  colIdx: number;
  isPK: boolean;
  /** 原始源端值（insert/update） */
  originalSourceValue: unknown;
  /** 目标端当前值（update/delete） */
  targetValue: unknown;
  /** 当前最终将要写入目标库的值（含手工修改） */
  currentValue: unknown;
  /** 对于 UPDATE 行，当前该列是否包含在待更新列表中 */
  isColumnApplied: boolean;
}

interface Props {
  target: CellEditContext | null;
  onClose: () => void;
  /** 将该单元格设置为指定最终值，并决定 UPDATE 行中该列是否纳入 SET 子句 */
  onCommit: (nextValue: unknown, applyColumnInUpdate: boolean) => void;
  /** 恢复该单元格为默认比对结果 */
  onResetCell: () => void;
}

/**
 * 差异网格单元格级三向裁决与在线编辑弹窗：
 * - 完整展示源端与目标端原值（彻底解决宽表/长 JSON 截断问题），支持一键复制；
 * - UPDATE 行支持字段级三向裁决：「采用源值」/「保留目标值（不更新此列）」/「手工编辑新值」/「设为 NULL」；
 * - INSERT 行支持「手工编辑待插入值」/「设为 NULL」/「还原源端原值」。
 */
export function CellDiffEditorModal({ target, onClose, onCommit, onResetCell }: Props) {
  const [draftText, setDraftText] = useState('');
  const [isNullDraft, setIsNullDraft] = useState(false);

  useEffect(() => {
    if (!target) return;
    if (target.currentValue === null || target.currentValue === undefined) {
      setIsNullDraft(true);
      setDraftText('');
    } else {
      setIsNullDraft(false);
      setDraftText(typeof target.currentValue === 'string' ? target.currentValue : formatCellText(target.currentValue));
    }
  }, [target]);

  if (!target) return null;

  const isReadOnly = target.rowKind === 'delete' || (target.rowKind === 'update' && target.isPK);
  const srcDisplay = target.originalSourceValue === undefined ? '—' : formatCellText(target.originalSourceValue);
  const dstDisplay = target.targetValue === undefined ? '—' : formatCellText(target.targetValue);

  const handleCopy = async (label: string, val: unknown) => {
    const txt = val === null || val === undefined ? '' : typeof val === 'string' ? val : formatCellText(val);
    await safeCopyText(txt);
    toast.success(`已复制${label}`);
  };

  return (
    <Modal
      open={Boolean(target)}
      onOpenChange={(v) => {
        if (!v) onClose();
      }}
      title={`单元格裁决与编辑 · ${target.table}.${target.colName}`}
      description={
        target.rowKind === 'update'
          ? '完整对比新旧值，并可选择采用源值、保留目标值（本列不更新）或直接手工改写待写入值'
          : target.rowKind === 'insert'
            ? '预览并可直接微调即将 INSERT 到目标库的字段值'
            : '只读预览目标端即将删除或保留的原始字段内容'
      }
      widthClass="max-w-2xl"
    >
      <div className="space-y-3 text-xs">
        {/* 顶部双端完整值对比区 */}
        <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
          {target.rowKind !== 'insert' && (
            <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-1">
              <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
                <span className="font-semibold text-sky-400">目标库当前值 (Target)</span>
                <button
                  type="button"
                  onClick={() => void handleCopy('目标库值', target.targetValue)}
                  className="inline-flex items-center gap-1 text-[10px] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Copy className="w-3 h-3" /> 复制
                </button>
              </div>
              <pre className="m-0 max-h-40 overflow-auto whitespace-pre-wrap break-all font-mono-code text-[11px] text-[var(--text-primary)] bg-[var(--bg-surface)] p-2 rounded border border-[var(--border-subtle)]/70">
                {dstDisplay}
              </pre>
            </div>
          )}

          {target.rowKind !== 'delete' && (
            <div
              className={`rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-1 ${
                target.rowKind === 'insert' ? 'md:col-span-2' : ''
              }`}
            >
              <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
                <span className="font-semibold text-emerald-400">源端原始值 (Source)</span>
                <button
                  type="button"
                  onClick={() => void handleCopy('源端值', target.originalSourceValue)}
                  className="inline-flex items-center gap-1 text-[10px] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Copy className="w-3 h-3" /> 复制
                </button>
              </div>
              <pre className="m-0 max-h-40 overflow-auto whitespace-pre-wrap break-all font-mono-code text-[11px] text-[var(--text-primary)] bg-[var(--bg-surface)] p-2 rounded border border-[var(--border-subtle)]/70">
                {srcDisplay}
              </pre>
            </div>
          )}
        </div>

        {/* 快捷三向裁决按钮（仅非只读单元格可见） */}
        {!isReadOnly ? (
          <div className="space-y-2 pt-1">
            {target.rowKind === 'update' && (
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[11px] text-[var(--text-muted)]">快捷裁决：</span>
                <button
                  type="button"
                  onClick={() => {
                    onCommit(target.originalSourceValue, true);
                    onClose();
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-emerald-500/40 bg-emerald-500/12 text-emerald-300 hover:bg-emerald-500/20 cursor-pointer"
                >
                  <ArrowRight className="w-3 h-3" /> 采用源值覆盖
                </button>
                <button
                  type="button"
                  onClick={() => {
                    onCommit(target.targetValue, false);
                    onClose();
                  }}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-sky-500/40 bg-sky-500/12 text-sky-300 hover:bg-sky-500/20 cursor-pointer"
                >
                  <ShieldCheck className="w-3 h-3" /> 保留目标值（本列不更新）
                </button>
                <button
                  type="button"
                  onClick={() => {
                    onResetCell();
                    onClose();
                  }}
                  className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <RotateCcw className="w-3 h-3" /> 恢复默认
                </button>
              </div>
            )}

            <div className="space-y-1.5">
              <div className="flex items-center justify-between">
                <label className="text-[11px] font-medium text-[var(--text-secondary)]">
                  手工编辑待写入值 {isNullDraft && <span className="ml-1 px-1.5 py-0.2 rounded bg-amber-500/20 text-amber-300 text-[10px]">NULL</span>}
                </label>
                <div className="flex items-center gap-2">
                  <label className="inline-flex items-center gap-1 text-[11px] cursor-pointer text-[var(--text-secondary)]">
                    <input
                      type="checkbox"
                      checked={isNullDraft}
                      onChange={(e) => setIsNullDraft(e.target.checked)}
                    />
                    设为 NULL
                  </label>
                  {target.rowKind === 'insert' && (
                    <button
                      type="button"
                      onClick={() => {
                        onResetCell();
                        onClose();
                      }}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      <RotateCcw className="w-3 h-3" /> 还原源值
                    </button>
                  )}
                </div>
              </div>
              <textarea
                rows={4}
                disabled={isNullDraft}
                value={draftText}
                onChange={(e) => setDraftText(e.target.value)}
                placeholder="输入新的字段值（支持多行文本/JSON/日期/数值）..."
                className="w-full p-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)] disabled:opacity-45"
              />
            </div>

            <div className="flex items-center justify-end gap-2 pt-1 border-t border-[var(--border-subtle)]">
              <button
                type="button"
                onClick={onClose}
                className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                取消
              </button>
              <button
                type="button"
                onClick={() => {
                  const nextVal = isNullDraft ? null : draftText;
                  onCommit(nextVal, true);
                  onClose();
                }}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
              >
                <Check className="w-3.5 h-3.5" /> 应用修改值
              </button>
            </div>
          </div>
        ) : (
          <div className="flex items-center justify-between pt-2 border-t border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)]">
            <span>
              {target.rowKind === 'delete'
                ? '目标独有行仅支持查看完整值或勾选/取消删除'
                : 'UPDATE 行的主键/匹配键列不可直接修改（防定位偏移）'}
            </span>
            <button
              type="button"
              onClick={onClose}
              className="px-3 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
            >
              关闭
            </button>
          </div>
        )}
      </div>
    </Modal>
  );
}
