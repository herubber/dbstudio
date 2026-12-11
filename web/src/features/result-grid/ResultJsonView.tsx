import { useMemo, useState } from 'react';
import { Copy, Download, FileCode2, Maximize2 } from 'lucide-react';
import type { ColumnMeta } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { openTextOutputTab } from '@/features/connections/sessionActions';
import { downloadTextFile, exportRowsAsJSON, exportRowsAsNDJSON } from './cellFormat';

interface ResultJsonViewProps {
  title: string;
  columns: ColumnMeta[];
  rows: unknown[][];
}

type JsonStyle = 'pretty' | 'compact' | 'ndjson';

const INITIAL_RENDER_LIMIT = 200;

/** 结果集 JSON 视图：支持格式化/紧凑/NDJSON、原生划选复制、一键复制、发送到编辑器与下载 */
export function ResultJsonView({ title, columns, rows }: ResultJsonViewProps) {
  const [style, setStyle] = useState<JsonStyle>('pretty');
  const [showAll, setShowAll] = useState(false);

  const displayRows = useMemo(
    () => (showAll || rows.length <= INITIAL_RENDER_LIMIT ? rows : rows.slice(0, INITIAL_RENDER_LIMIT)),
    [rows, showAll],
  );

  const renderedText = useMemo(() => {
    if (style === 'ndjson') return exportRowsAsNDJSON(columns, displayRows);
    return exportRowsAsJSON(columns, displayRows, style === 'pretty');
  }, [columns, displayRows, style]);

  const buildFullText = () =>
    style === 'ndjson'
      ? exportRowsAsNDJSON(columns, rows)
      : exportRowsAsJSON(columns, rows, style === 'pretty');

  const handleCopy = async () => {
    const full = buildFullText();
    const ok = await safeCopyText(full);
    if (ok) {
      toast.success(`已复制全部 ${rows.length} 条记录的 JSON 到剪贴板`);
    } else {
      openTextOutputTab(`${title}.json`, full, 'json');
      toast.warning('当前环境限制写入剪贴板', '已为您在编辑器页签中打开 JSON，可直接 Ctrl+A / Ctrl+C 复制');
    }
  };

  const handleSendToEditor = () => {
    const full = buildFullText();
    openTextOutputTab(`${title}.json`, full, 'json');
    toast.success(`已将 ${rows.length} 条记录发送到新编辑器页签`);
  };

  const handleDownload = () => {
    const base = (title || 'query_result').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
    const ext = style === 'ndjson' ? 'ndjson' : 'json';
    downloadTextFile(`${base}.${ext}`, buildFullText(), 'application/json;charset=utf-8');
    toast.success(`已下载 ${base}.${ext}`);
  };

  if (rows.length === 0) {
    return (
      <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
        当前结果集为空（[]）
      </div>
    );
  }

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0">
        <div className="flex items-center gap-2">
          <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
            {(
              [
                { id: 'pretty', label: '格式化' },
                { id: 'compact', label: '紧凑' },
                { id: 'ndjson', label: 'NDJSON (每行一条)' },
              ] as const
            ).map((opt) => (
              <button
                key={opt.id}
                type="button"
                onClick={() => setStyle(opt.id)}
                className={`px-2 py-0.5 text-[11px] cursor-pointer ${
                  opt.id !== 'pretty' ? 'border-l border-[var(--border-subtle)]' : ''
                } ${
                  style === opt.id
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                {opt.label}
              </button>
            ))}
          </div>

          {!showAll && rows.length > INITIAL_RENDER_LIMIT && (
            <button
              type="button"
              onClick={() => setShowAll(true)}
              className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-amber-500/15 text-[var(--accent-warning)] border border-amber-500/30 hover:bg-amber-500/25 text-[11px] cursor-pointer"
            >
              <Maximize2 className="w-3 h-3" />
              仅预览前 {INITIAL_RENDER_LIMIT} / {rows.length} 条 · 点击展开全部
            </button>
          )}
        </div>

        <div className="flex items-center gap-1.5">
          <button
            type="button"
            onClick={() => void handleCopy()}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            <Copy className="w-3 h-3" />
            复制 JSON
          </button>
          <button
            type="button"
            onClick={handleSendToEditor}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            <FileCode2 className="w-3 h-3 text-[var(--accent-primary)]" />
            发送到编辑器
          </button>
          <button
            type="button"
            onClick={handleDownload}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            <Download className="w-3 h-3" />
            下载
          </button>
        </div>
      </div>

      <div className="flex-1 min-h-0 overflow-auto p-3 select-text">
        <pre className="font-mono-code text-xs leading-relaxed text-[var(--text-primary)] whitespace-pre">
          {renderedText}
        </pre>
      </div>
    </div>
  );
}
