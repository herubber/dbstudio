import { useMemo, useRef, useState } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import { Copy, Download, FileCode2 } from 'lucide-react';
import type { ColumnMeta } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { openTextOutputTab } from '@/features/connections/sessionActions';
import { buildUniqueColumnKeys, downloadTextFile, exportRowsAsJSON, exportRowsAsNDJSON } from './cellFormat';

interface ResultJsonViewProps {
  title: string;
  columns: ColumnMeta[];
  totalRows: number;
  getRowValues: (displayIdx: number) => unknown[];
}

type JsonStyle = 'pretty' | 'compact' | 'ndjson';

function rowToObject(colKeys: string[], vals: unknown[]): Record<string, unknown> {
  const obj: Record<string, unknown> = {};
  for (let i = 0; i < colKeys.length; i++) {
    obj[colKeys[i]!] = vals[i] ?? null;
  }
  return obj;
}

/**
 * 大数据虚拟化 JSON 视图：
 * - 按行虚拟滚动，仅序列化当前视口可见的 ~10~25 条记录，十万行结果 0ms 秒切零卡顿；
 * - 支持格式化卡片 / 紧凑单行 / NDJSON、单条一键复制、原生自由划选、以及全量复制/到编辑器/下载。
 */
export function ResultJsonView({ title, columns, totalRows, getRowValues }: ResultJsonViewProps) {
  const [style, setStyle] = useState<JsonStyle>('pretty');
  const [jumpInput, setJumpInput] = useState('');
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const uniqueColKeys = useMemo(() => buildUniqueColumnKeys(columns), [columns]);

  const estimatedRowHeight = useMemo(() => {
    if (style !== 'pretty') return 36;
    // 估算格式化 JSON 对象的高度（列数 * 18px + 上下括号与内边距）
    return Math.min(480, Math.max(72, (columns.length + 2) * 18 + 24));
  }, [style, columns.length]);

  const virtualizer = useVirtualizer({
    count: totalRows,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => estimatedRowHeight,
    overscan: 6,
  });

  const collectAllRows = (): unknown[][] => {
    const out: unknown[][] = new Array(totalRows);
    for (let i = 0; i < totalRows; i++) {
      out[i] = getRowValues(i);
    }
    return out;
  };

  const buildFullText = (limit?: number): string => {
    const count = limit ? Math.min(totalRows, limit) : totalRows;
    const rows: unknown[][] = new Array(count);
    for (let i = 0; i < count; i++) {
      rows[i] = getRowValues(i);
    }
    if (style === 'ndjson') return exportRowsAsNDJSON(columns, rows);
    return exportRowsAsJSON(columns, rows, style === 'pretty');
  };

  const handleCopyAll = async () => {
    if (totalRows > 50_000) {
      toast.warning('数据量超过 50,000 行', '建议点击「下载」导出为本地 JSON 文件以避免剪贴板溢出');
      return;
    }
    const full = buildFullText();
    const ok = await safeCopyText(full);
    if (ok) {
      toast.success(`已复制全部 ${totalRows} 条记录的 JSON 到剪贴板`);
    } else {
      openTextOutputTab(`${title}.json`, full, 'json');
      toast.warning('当前环境限制写入剪贴板', '已为您在编辑器页签中打开 JSON，可直接 Ctrl+A / Ctrl+C 复制');
    }
  };

  const handleSendToEditor = () => {
    const cap = 15_000;
    const truncated = totalRows > cap;
    const content = buildFullText(cap);
    openTextOutputTab(`${title}${truncated ? `_前${cap}条` : ''}.json`, content, 'json');
    if (truncated) {
      toast.warning(`结果共 ${totalRows} 行，为防编辑器卡顿已发送前 ${cap} 条`, '完整数据请使用「下载」');
    } else {
      toast.success(`已将 ${totalRows} 条记录发送到新编辑器页签`);
    }
  };

  const handleDownload = () => {
    const base = (title || 'query_result').replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
    const ext = style === 'ndjson' ? 'ndjson' : 'json';
    const allRows = collectAllRows();
    const content =
      style === 'ndjson'
        ? exportRowsAsNDJSON(columns, allRows)
        : exportRowsAsJSON(columns, allRows, style === 'pretty');
    downloadTextFile(`${base}.${ext}`, content, 'application/json;charset=utf-8');
    toast.success(`已下载 ${totalRows} 条记录 (${base}.${ext})`);
  };

  const handleJump = (e: React.FormEvent) => {
    e.preventDefault();
    const n = Number(jumpInput.trim());
    if (!Number.isInteger(n) || n < 1 || n > totalRows) {
      toast.info(`请输入 1 ~ ${totalRows} 之间的记录序号`);
      return;
    }
    virtualizer.scrollToIndex(n - 1, { align: 'start' });
  };

  if (totalRows === 0) {
    return (
      <div className="h-full flex items-center justify-center text-xs text-[var(--text-muted)]">
        当前结果集为空（[]）
      </div>
    );
  }

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0">
        <div className="flex items-center gap-2 flex-wrap">
          <div className="inline-flex rounded border border-[var(--border-subtle)] overflow-hidden">
            {(
              [
                { id: 'pretty', label: '格式化' },
                { id: 'compact', label: '紧凑' },
                { id: 'ndjson', label: 'NDJSON' },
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

          <form onSubmit={handleJump} className="inline-flex items-center gap-1 text-[11px] text-[var(--text-secondary)]">
            <span>共 {totalRows.toLocaleString()} 条 · 跳至</span>
            <input
              type="text"
              value={jumpInput}
              onChange={(e) => setJumpInput(e.target.value)}
              placeholder={`1-${totalRows}`}
              className="w-20 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[var(--text-primary)] font-mono-code text-[11px] focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </form>
        </div>

        <div className="flex items-center gap-1.5">
          <button
            type="button"
            onClick={() => void handleCopyAll()}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
          >
            <Copy className="w-3 h-3" />
            复制全部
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

      {/* 按记录虚拟滚动区：永远只渲染可视区内十几条 JSON，百万行 60fps */}
      <div ref={scrollRef} className="flex-1 min-h-0 overflow-auto p-3 select-text">
        <div style={{ height: virtualizer.getTotalSize(), position: 'relative' }}>
          {virtualizer.getVirtualItems().map((vItem) => {
            const rowObj = rowToObject(uniqueColKeys, getRowValues(vItem.index));
            const text =
              style === 'pretty' ? JSON.stringify(rowObj, null, 2) : JSON.stringify(rowObj);

            return (
              <div
                key={vItem.key}
                data-index={vItem.index}
                ref={virtualizer.measureElement}
                style={{
                  position: 'absolute',
                  top: 0,
                  left: 0,
                  width: '100%',
                  transform: `translateY(${vItem.start}px)`,
                }}
                className="pb-2"
              >
                <div className="group relative rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] px-3 py-2">
                  <div className="flex items-center justify-between mb-1">
                    <span className="text-[10px] font-mono-code text-[var(--text-muted)]">
                      #{vItem.index + 1}
                    </span>
                    <button
                      type="button"
                      onClick={async () => {
                        const ok = await safeCopyText(text);
                        if (ok) toast.success(`已复制第 #${vItem.index + 1} 条记录 JSON`);
                        else toast.warning('剪贴板受限，请直接划选文本按 Ctrl+C 复制');
                      }}
                      className="opacity-0 group-hover:opacity-100 inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10px] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer transition-opacity"
                    >
                      <Copy className="w-2.5 h-2.5" />
                      复制本条
                    </button>
                  </div>
                  <pre className="font-mono-code text-xs leading-relaxed text-[var(--text-primary)] whitespace-pre-wrap break-all m-0">
                    {text}
                  </pre>
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
