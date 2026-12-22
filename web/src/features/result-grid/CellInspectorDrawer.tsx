import { useEffect, useMemo, useState } from 'react';
import { Ban, Check, Copy, FileCode2, FileText, Hash, X } from 'lucide-react';
import { isWireBytes, type ColumnMeta } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { base64ToHexDump, formatByteSize, parseEditedInput, toEditableString, tryFormatJSON } from './cellFormat';

export interface InspectedCellTarget {
  rowLabel: string;
  colIndex: number;
  column: ColumnMeta;
  value: unknown;
  canEdit: boolean;
  onApplyValue: (nextVal: unknown) => void;
}

interface CellInspectorDrawerProps {
  target: InspectedCellTarget | null;
  onClose: () => void;
}

type ViewTab = 'text' | 'json' | 'hex';

/** 单元格完整详情抽屉：支持长文本 / JSON 格式化 / 十六进制 Hex 预览与编辑回写 */
export function CellInspectorDrawer({ target, onClose }: CellInspectorDrawerProps) {
  const [viewTab, setViewTab] = useState<ViewTab>('text');
  const [draft, setDraft] = useState('');

  const jsonCheck = useMemo(() => (target ? tryFormatJSON(target.value) : { ok: false, formatted: '' }), [target]);
  const isBlob = target ? isWireBytes(target.value) : false;

  useEffect(() => {
    if (!target) return;
    if (isWireBytes(target.value)) {
      setViewTab('hex');
    } else if (tryFormatJSON(target.value).ok) {
      setViewTab('json');
    } else {
      setViewTab('text');
    }
    setDraft(toEditableString(target.value));
  }, [target]);

  const isNull = target ? target.value === null || target.value === undefined : true;

  const hexContent = useMemo(() => {
    if (!target) return '';
    if (isWireBytes(target.value)) {
      return base64ToHexDump(target.value.$bytes);
    }
    if (typeof target.value === 'string') {
      try {
        const bytes = new TextEncoder().encode(target.value);
        let bin = '';
        for (let i = 0; i < Math.min(bytes.length, 4096); i++) {
          bin += String.fromCharCode(bytes[i]!);
        }
        return base64ToHexDump(btoa(bin));
      } catch {
        return '(无法编码为十六进制)';
      }
    }
    return '(无二进制内容)';
  }, [target]);

  if (!target) return null;

  const handleCopy = async () => {
    const content =
      viewTab === 'json' && jsonCheck.ok
        ? jsonCheck.formatted
        : viewTab === 'hex'
          ? hexContent
          : isNull
            ? 'NULL'
            : toEditableString(target.value);
    const ok = await safeCopyText(content);
    if (ok) toast.success('已复制单元格内容');
    else toast.error('浏览器限制写入剪贴板，请直接在框内选中按 Ctrl+C 复制');
  };

  const handleSave = () => {
    if (!target.canEdit) return;
    target.onApplyValue(parseEditedInput(draft, target.column));
    toast.info('已更新单元格草稿（待提交保存）');
    onClose();
  };

  const handleSetNull = () => {
    if (!target.canEdit) return;
    target.onApplyValue(null);
    toast.info('已将该单元格置为 NULL（待提交保存）');
    onClose();
  };

  return (
    <div className="fixed inset-y-0 right-0 z-40 w-[440px] max-w-[92vw] flex flex-col border-l border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl">
      <div className="flex items-center justify-between px-3.5 py-2.5 border-b border-[var(--border-subtle)]">
        <div className="min-w-0">
          <div className="text-xs font-semibold text-[var(--text-primary)] truncate">
            {target.column.name || '(无列名)'}
            <span className="ml-2 font-normal text-[var(--text-muted)]">({target.rowLabel})</span>
          </div>
          <div className="text-[11px] text-[var(--text-secondary)] mt-0.5 flex items-center gap-2">
            <span>{target.column.native_type || 'unknown'}</span>
            {isNull && <span className="px-1 rounded bg-[var(--null-badge-bg)]">NULL</span>}
            {isBlob && isWireBytes(target.value) && (
              <span className="px-1 rounded bg-[var(--blob-badge-bg)] text-[var(--blob-badge-text)]">
                BLOB {formatByteSize(target.value.len)}
              </span>
            )}
          </div>
        </div>
        <button
          type="button"
          onClick={onClose}
          className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
        >
          <X className="w-4 h-4" />
        </button>
      </div>

      {/* 视图模式切换栏 */}
      <div className="flex items-center justify-between px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60">
        <div className="inline-flex items-center gap-1">
          <button
            type="button"
            onClick={() => setViewTab('text')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
              viewTab === 'text' ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium' : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <FileText className="w-3 h-3" />
            文本
          </button>
          <button
            type="button"
            onClick={() => setViewTab('json')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
              viewTab === 'json' ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium' : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <FileCode2 className="w-3 h-3" />
            JSON
          </button>
          <button
            type="button"
            onClick={() => setViewTab('hex')}
            className={`inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] cursor-pointer ${
              viewTab === 'hex' ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium' : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            <Hash className="w-3 h-3" />
            Hex
          </button>
        </div>

        <button
          type="button"
          onClick={handleCopy}
          className="inline-flex items-center gap-1 px-2 py-1 rounded text-[11px] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
        >
          <Copy className="w-3 h-3" />
          复制
        </button>
      </div>

      {/* 内容区 */}
      <div className="flex-1 min-h-0 p-3 overflow-auto">
        {viewTab === 'text' && (
          target.canEdit && !isBlob ? (
            <textarea
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              spellCheck={false}
              className="w-full h-full min-h-[260px] p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-xs leading-relaxed resize-none focus:outline-none focus:border-[var(--accent-primary)]"
              placeholder={isNull ? '当前为 NULL，输入内容后点击写回将覆盖为非空值' : ''}
            />
          ) : (
            <pre className="w-full h-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] font-mono-code text-xs whitespace-pre-wrap break-all overflow-auto">
              {isNull ? 'NULL' : toEditableString(target.value)}
            </pre>
          )
        )}

        {viewTab === 'json' && (
          jsonCheck.ok ? (
            <pre className="w-full h-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] font-mono-code text-xs whitespace-pre overflow-auto">
              {jsonCheck.formatted}
            </pre>
          ) : (
            <div className="text-xs text-[var(--text-muted)] py-10 text-center">
              当前单元格内容不是合法 JSON 结构
            </div>
          )
        )}

        {viewTab === 'hex' && (
          <pre className="w-full h-full p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] font-mono-code text-[11px] leading-5 whitespace-pre overflow-auto">
            {hexContent}
          </pre>
        )}
      </div>

      {/* 底部编辑操作栏 */}
      {target.canEdit && !isBlob && (
        <div className="flex items-center justify-between px-3.5 py-2.5 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40">
          <button
            type="button"
            onClick={handleSetNull}
            className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
          >
            <Ban className="w-3.5 h-3.5" />
            置为 NULL
          </button>
          <button
            type="button"
            onClick={handleSave}
            className="inline-flex items-center gap-1 px-3 py-1.5 rounded text-xs bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
          >
            <Check className="w-3.5 h-3.5" />
            写回单元格
          </button>
        </div>
      )}
    </div>
  );
}
