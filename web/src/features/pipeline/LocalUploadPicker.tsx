import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  CheckCircle2,
  ClipboardPaste,
  FileSpreadsheet,
  FileUp,
  FolderSearch,
  HardDrive,
  Loader2,
  RefreshCw,
  Search,
  Sparkles,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type LocalUploadFile } from '@/shared/api/types';

interface LocalUploadPickerProps {
  kind: 'import' | 'backup';
  accept: string;
  uploading: boolean;
  selectedLabel?: string;
  multiSelect?: boolean;
  selectedUploadIds?: string[];
  onUploadFile: (file: File) => void;
  onSelectLocalFile: (file: LocalUploadFile) => void;
  onToggleMultiLocalFile?: (file: LocalUploadFile) => void;
}

type PasteFormatChoice = 'auto' | 'json' | 'ndjson' | 'csv' | 'tsv';
type ResolvedPasteFormat = 'json' | 'ndjson' | 'csv' | 'tsv';

interface ExtractedResultChoice {
  label: string;
  rows: Record<string, unknown>[];
}

interface ParsedPasteInspection {
  ok: boolean;
  format: ResolvedPasteFormat;
  content: string;
  rowCount: number;
  hint: string;
  error?: string;
  /** 若粘贴的是「摘要复制 JSON」且内含多个结果集，列出供用户快速切换 */
  resultChoices?: ExtractedResultChoice[];
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

function isRecordArray(v: unknown): v is Record<string, unknown>[] {
  return Array.isArray(v) && v.every((it) => isPlainObject(it));
}

/**
 * 智能解析粘贴文本（支持标准 JSON 数组、单对象、摘要复制 JSON、NDJSON、CSV 与网格/Excel 复制的 TSV）
 */
function inspectPastedText(
  rawText: string,
  choice: PasteFormatChoice,
  selectedResultIdx: number,
): ParsedPasteInspection {
  const trimmed = rawText.trim();
  if (!trimmed) {
    return { ok: false, format: 'json', content: '', rowCount: 0, hint: '' };
  }

  const tryParseJSON = (): ParsedPasteInspection | null => {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      if (isRecordArray(parsed)) {
        return {
          ok: parsed.length > 0,
          format: 'json',
          content: JSON.stringify(parsed),
          rowCount: parsed.length,
          hint: `识别为 JSON 数组（${parsed.length} 行）`,
          error: parsed.length === 0 ? 'JSON 数组为空，暂无可导入记录' : undefined,
        };
      }
      if (isPlainObject(parsed)) {
        // 1) 兼容 DBStudio 摘要导出 JSON：{ summary: ..., queries: [{ sql, rows: [...] }] }
        if (Array.isArray(parsed.queries)) {
          const choices: ExtractedResultChoice[] = [];
          parsed.queries.forEach((q, idx) => {
            if (isPlainObject(q) && isRecordArray(q.rows) && q.rows.length > 0) {
              const rIdx = typeof q.result_index === 'number' ? q.result_index : idx + 1;
              const sqlPreview = typeof q.sql === 'string' ? q.sql.replace(/\s+/g, ' ').slice(0, 42) : '';
              choices.push({
                label: `结果 ${rIdx} (${q.rows.length} 行)${sqlPreview ? ` · ${sqlPreview}` : ''}`,
                rows: q.rows,
              });
            }
          });
          if (choices.length > 0) {
            const safeIdx = selectedResultIdx >= 0 && selectedResultIdx < choices.length ? selectedResultIdx : 0;
            const picked = choices[safeIdx]!;
            return {
              ok: true,
              format: 'json',
              content: JSON.stringify(picked.rows),
              rowCount: picked.rows.length,
              hint: `已从摘要 JSON 自动提取「${picked.label}」`,
              resultChoices: choices.length > 1 ? choices : undefined,
            };
          }
        }
        // 2) 兼容单条查询摘要 JSON 或常见接口包装：{ rows: [...] } / { data: [...] }
        for (const key of ['rows', 'data', 'items', 'records'] as const) {
          const inner = parsed[key];
          if (isRecordArray(inner) && inner.length > 0) {
            return {
              ok: true,
              format: 'json',
              content: JSON.stringify(inner),
              rowCount: inner.length,
              hint: `已从 JSON.${key} 自动提取数组（${inner.length} 行）`,
            };
          }
        }
        // 3) 单个普通 JSON 对象自动包装为单行数组
        return {
          ok: true,
          format: 'json',
          content: JSON.stringify([parsed]),
          rowCount: 1,
          hint: '识别为单个 JSON 对象（已自动封装为 1 行记录）',
        };
      }
      return {
        ok: false,
        format: 'json',
        content: '',
        rowCount: 0,
        hint: '',
        error: 'JSON 根节点需为对象数组 [{...}]、单个对象 {...} 或摘要导出 JSON',
      };
    } catch (e) {
      if (choice === 'json') {
        return {
          ok: false,
          format: 'json',
          content: '',
          rowCount: 0,
          hint: '',
          error: `JSON 格式语法错误：${e instanceof Error ? e.message : String(e)}`,
        };
      }
      return null;
    }
  };

  const tryParseNDJSON = (): ParsedPasteInspection | null => {
    const lines = trimmed
      .split(/\r?\n/)
      .map((l) => l.trim())
      .filter(Boolean);
    if (lines.length === 0) return null;
    if (!lines[0]!.startsWith('{')) return null;
    let valid = 0;
    for (const line of lines) {
      try {
        const obj: unknown = JSON.parse(line);
        if (!isPlainObject(obj)) return null;
        valid++;
      } catch {
        if (choice === 'ndjson') {
          return {
            ok: false,
            format: 'ndjson',
            content: '',
            rowCount: 0,
            hint: '',
            error: `第 ${valid + 1} 行不是合法的 JSON 对象`,
          };
        }
        return null;
      }
    }
    return {
      ok: valid > 0,
      format: 'ndjson',
      content: lines.join('\n'),
      rowCount: valid,
      hint: `识别为 NDJSON（每行 1 个对象，共 ${valid} 行）`,
    };
  };

  if (choice === 'json') {
    return tryParseJSON()!;
  }
  if (choice === 'ndjson') {
    return (
      tryParseNDJSON() ?? {
        ok: false,
        format: 'ndjson',
        content: '',
        rowCount: 0,
        hint: '',
        error: 'NDJSON 每行需为独立的 JSON 对象 {...}',
      }
    );
  }
  if (choice === 'auto') {
    if (trimmed.startsWith('[') || trimmed.startsWith('{')) {
      const asJson = tryParseJSON();
      if (asJson) return asJson;
      const asNdjson = tryParseNDJSON();
      if (asNdjson) return asNdjson;
      return {
        ok: false,
        format: 'json',
        content: '',
        rowCount: 0,
        hint: '',
        error: '疑似 JSON/NDJSON 文本但解析失败，请检查括号与引号配对或手动切换格式',
      };
    }
  }

  // CSV / TSV 表格文本（自动按首行是否包含制表符区分 Excel/网格 TSV 与标准 CSV）
  const lines = trimmed.split(/\r?\n/).filter((l) => l.trim() !== '');
  const detected: ResolvedPasteFormat =
    choice === 'tsv' || (choice === 'auto' && lines[0]!.includes('\t')) ? 'tsv' : 'csv';
  const dataRows = Math.max(0, lines.length - 1);
  return {
    ok: lines.length >= 2,
    format: detected,
    content: trimmed,
    rowCount: dataRows,
    hint: `识别为 ${detected.toUpperCase()}（含表头，约 ${dataRows} 行数据）`,
    error: lines.length < 2 ? `${detected.toUpperCase()} 至少需要包含 1 行表头和 1 行数据` : undefined,
  };
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(2)} MB`;
}

/**
 * 三来源数据选择器：
 * 1) 本地浏览器上传（CSV/TSV/JSON/NDJSON/Excel XLSX 或 .dbbak）；
 * 2) 直接粘贴文本（JSON / 摘要 JSON / NDJSON / CSV / TSV，打通导入 UPSERT 与数据比对三向裁决）；
 * 3) 从当前项目 upload/uploads 目录及服务端暂存区直接查找选用，免重复上传大文件。
 */
export function LocalUploadPicker({
  kind,
  accept,
  uploading,
  selectedLabel,
  multiSelect = false,
  selectedUploadIds = [],
  onUploadFile,
  onSelectLocalFile,
  onToggleMultiLocalFile,
}: LocalUploadPickerProps) {
  const [sourceTab, setSourceTab] = useState<'upload' | 'paste' | 'local'>('upload');
  const [searchText, setSearchText] = useState('');
  const [pasteText, setPasteText] = useState('');
  const [pasteFormat, setPasteFormat] = useState<PasteFormatChoice>('auto');
  const [pasteResultIdx, setPasteResultIdx] = useState(0);

  const storageQuery = useQuery({
    queryKey: ['system-storage'],
    staleTime: 15_000,
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/system/storage');
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
  });

  const localQuery = useQuery({
    queryKey: ['pipeline-local-uploads', kind],
    enabled: sourceTab === 'local',
    staleTime: 5_000,
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/pipeline/uploads', {
        params: { query: { kind } },
      });
      if (error || !data) throw new Error(extractApiError(error, '扫描项目 upload 目录失败'));
      return data;
    },
  });

  const files = useMemo(() => {
    const list = localQuery.data?.files ?? [];
    const q = searchText.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (f) =>
        f.filename.toLowerCase().includes(q) ||
        f.rel_path.toLowerCase().includes(q) ||
        f.source_label.toLowerCase().includes(q),
    );
  }, [localQuery.data?.files, searchText]);

  const selectedSet = useMemo(() => new Set(selectedUploadIds), [selectedUploadIds]);

  const pasteInspect = useMemo(
    () => inspectPastedText(pasteText, pasteFormat, pasteResultIdx),
    [pasteText, pasteFormat, pasteResultIdx],
  );

  const handleApplyPasted = () => {
    if (!pasteInspect.ok || uploading) return;
    const ext = pasteInspect.format;
    const mime =
      ext === 'json' || ext === 'ndjson'
        ? 'application/json;charset=utf-8'
        : 'text/plain;charset=utf-8';
    const ts = new Date().toTimeString().slice(0, 8).replace(/:/g, '');
    const file = new File([pasteInspect.content], `pasted_${ts}.${ext}`, { type: mime });
    onUploadFile(file);
  };

  const diskInfo = storageQuery.data?.disk;
  const formatDiskSize = (b: number) => {
    if (!Number.isFinite(b) || b <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let v = b;
    let i = 0;
    while (v >= 1024 && i < units.length - 1) {
      v /= 1024;
      i += 1;
    }
    return `${v.toFixed(i >= 2 ? 1 : 0)} ${units[i]}`;
  };

  return (
    <div className="space-y-2">
      {diskInfo?.available && (
        <div className="flex items-center justify-between gap-2 px-2.5 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[11px] text-[var(--text-secondary)]">
          <span className="inline-flex items-center gap-1.5 min-w-0">
            <HardDrive className="w-3.5 h-3.5 text-sky-400 shrink-0" />
            <span>
              服务端硬盘剩余：
              <strong
                className={
                  diskInfo.used_percent >= 90
                    ? 'text-red-400'
                    : diskInfo.used_percent >= 75
                      ? 'text-amber-300'
                      : 'text-emerald-400'
                }
              >
                {formatDiskSize(diskInfo.free_bytes)}
              </strong>{' '}
              / {formatDiskSize(diskInfo.total_bytes)}（已用 {diskInfo.used_percent.toFixed(0)}%）
            </span>
          </span>
          <span className="text-[10px] text-[var(--text-muted)] shrink-0">
            单次上限：
            {(storageQuery.data?.max_upload_mb ?? 512) > 0
              ? `${storageQuery.data?.max_upload_mb} MB`
              : '不限（按磁盘水位保护）'}
          </span>
        </div>
      )}
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="inline-flex rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-0.5 text-[11px]">
          <button
            type="button"
            onClick={() => setSourceTab('upload')}
            className={`inline-flex items-center gap-1 px-2.5 py-1 rounded cursor-pointer ${
              sourceTab === 'upload'
                ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
            }`}
          >
            <FileUp className="w-3 h-3" /> 本地上传文件
          </button>
          {kind === 'import' && (
            <button
              type="button"
              onClick={() => setSourceTab('paste')}
              className={`inline-flex items-center gap-1 px-2.5 py-1 rounded cursor-pointer ${
                sourceTab === 'paste'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
              }`}
              title="直接粘贴 JSON / 摘要 JSON / NDJSON / CSV / TSV 文本加载预检"
            >
              <ClipboardPaste className="w-3 h-3" /> 粘贴文本
            </button>
          )}
          <button
            type="button"
            onClick={() => setSourceTab('local')}
            className={`inline-flex items-center gap-1 px-2.5 py-1 rounded cursor-pointer ${
              sourceTab === 'local'
                ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
            }`}
          >
            <FolderSearch className="w-3 h-3" /> 项目 upload 目录
          </button>
        </div>

        {sourceTab === 'local' && (
          <button
            type="button"
            onClick={() => void localQuery.refetch()}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] text-[var(--text-secondary)] cursor-pointer"
          >
            <RefreshCw className={`w-3 h-3 ${localQuery.isFetching ? 'animate-spin' : ''}`} /> 刷新目录
          </button>
        )}
      </div>

      {sourceTab === 'upload' ? (
        <label className="flex items-center justify-center gap-2 p-3.5 rounded-lg border border-dashed border-[var(--border-strong)] hover:border-[var(--accent-primary)] cursor-pointer bg-[var(--bg-canvas)] text-xs">
          {uploading ? (
            <Loader2 className="w-4 h-4 animate-spin text-[var(--accent-primary)]" />
          ) : (
            <FileUp className="w-4 h-4 text-[var(--accent-primary)]" />
          )}
          <span>
            {selectedLabel
              ? selectedLabel
              : kind === 'backup'
                ? '点击选择本地 .dbbak 归档文件预检'
                : '点击选择本地 Excel (.xlsx) / CSV / TSV / JSON / NDJSON 文件自动预检'}
          </span>
          <input
            type="file"
            accept={accept}
            className="hidden"
            onChange={(e) => {
              const file = e.target.files?.[0];
              if (file) onUploadFile(file);
              e.target.value = '';
            }}
          />
        </label>
      ) : sourceTab === 'paste' && kind === 'import' ? (
        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
            <div className="inline-flex items-center gap-1.5">
              <span className="text-[var(--text-secondary)]">文本格式</span>
              <select
                value={pasteFormat}
                onChange={(e) => {
                  setPasteFormat(e.target.value as PasteFormatChoice);
                  setPasteResultIdx(0);
                }}
                className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
              >
                <option value="auto">自动识别 (推荐)</option>
                <option value="json">JSON 数组 / 摘要 JSON</option>
                <option value="ndjson">NDJSON (每行 JSON)</option>
                <option value="csv">CSV (逗号分隔)</option>
                <option value="tsv">TSV (Excel / 网格复制)</option>
              </select>
            </div>
            {pasteInspect.resultChoices && pasteInspect.resultChoices.length > 1 && (
              <div className="inline-flex items-center gap-1.5">
                <span className="text-[var(--text-secondary)]">摘要结果集</span>
                <select
                  value={pasteResultIdx}
                  onChange={(e) => setPasteResultIdx(Number(e.target.value))}
                  className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px] max-w-[220px]"
                >
                  {pasteInspect.resultChoices.map((ch, idx) => (
                    <option key={idx} value={idx}>
                      {ch.label}
                    </option>
                  ))}
                </select>
              </div>
            )}
          </div>

          <textarea
            rows={5}
            value={pasteText}
            onChange={(e) => {
              setPasteText(e.target.value);
              setPasteResultIdx(0);
            }}
            placeholder={`直接粘贴 JSON 数组 [{ "id": 1, "name": "demo" }]、本工具「摘要复制 JSON」、NDJSON，或从 Excel / 结果网格复制的带表头 TSV / CSV 文本...`}
            className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px] leading-relaxed focus:outline-none focus:border-[var(--accent-primary)] resize-y"
          />

          <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
            <div className="min-w-0 flex-1">
              {pasteText.trim() === '' ? (
                <span className="text-[var(--text-muted)]">
                  粘贴后点击右侧按钮即可进入列映射 / UPSERT 导入或差异三向裁决
                </span>
              ) : pasteInspect.error ? (
                <span className="text-[var(--accent-danger)]">{pasteInspect.error}</span>
              ) : (
                <span className="inline-flex items-center gap-1 text-[var(--accent-success)]">
                  <Sparkles className="w-3 h-3 shrink-0" />
                  {pasteInspect.hint}
                </span>
              )}
            </div>
            <div className="inline-flex items-center gap-1.5 shrink-0">
              {pasteText && (
                <button
                  type="button"
                  onClick={() => setPasteText('')}
                  className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                >
                  清空
                </button>
              )}
              <button
                type="button"
                disabled={!pasteInspect.ok || uploading}
                onClick={handleApplyPasted}
                className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium disabled:opacity-45 cursor-pointer"
              >
                {uploading ? (
                  <Loader2 className="w-3 h-3 animate-spin" />
                ) : (
                  <ClipboardPaste className="w-3 h-3" />
                )}
                加载并预检
              </button>
            </div>
          </div>
        </div>
      ) : (
        <div className="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-2.5 space-y-2">
          <div className="flex items-center gap-2">
            <div className="relative flex-1">
              <Search className="w-3 h-3 absolute left-2 top-2 text-[var(--text-muted)]" />
              <input
                value={searchText}
                onChange={(e) => setSearchText(e.target.value)}
                placeholder="搜索项目 upload 文件夹中的文件名或子路径..."
                className="w-full pl-6 pr-2 py-1 text-xs rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] focus:border-[var(--accent-primary)] focus:outline-none"
              />
            </div>
            <span className="text-[10px] text-[var(--text-muted)] shrink-0">
              共 {files.length} 个文件
            </span>
          </div>

          <div className="max-h-40 overflow-y-auto rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] divide-y divide-[var(--border-subtle)]/50">
            {localQuery.isLoading ? (
              <div className="py-5 text-center text-[11px] text-[var(--text-muted)] flex items-center justify-center gap-1.5">
                <Loader2 className="w-3.5 h-3.5 animate-spin" /> 正在扫描项目 upload 目录...
              </div>
            ) : files.length === 0 ? (
              <div className="py-4 px-3 text-center text-[11px] text-[var(--text-muted)] space-y-1">
                <div>未发现可用文件</div>
                {(localQuery.data?.search_dirs?.length ?? 0) > 0 && (
                  <div className="text-[10px] font-mono-code break-all opacity-80">
                    可将文件放入：{localQuery.data!.search_dirs[0]}
                  </div>
                )}
              </div>
            ) : (
              files.map((f) => {
                const isSelected = selectedSet.has(f.upload_id);
                return (
                  <div
                    key={f.upload_id}
                    onClick={() => {
                      if (multiSelect && onToggleMultiLocalFile) {
                        onToggleMultiLocalFile(f);
                      } else {
                        onSelectLocalFile(f);
                      }
                    }}
                    className={`flex items-center gap-2 px-2.5 py-1.5 cursor-pointer text-xs ${
                      isSelected ? 'bg-[var(--accent-primary)]/12' : 'hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {multiSelect && (
                      <input
                        type="checkbox"
                        checked={isSelected}
                        onChange={() => {}}
                        className="shrink-0 pointer-events-none"
                      />
                    )}
                    <FileSpreadsheet className="w-3.5 h-3.5 text-[var(--accent-primary)] shrink-0" />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        <span className="font-mono-code truncate">{f.rel_path}</span>
                        <span className="px-1 rounded text-[10px] uppercase bg-[var(--bg-elevated)] border border-[var(--border-subtle)] text-[var(--text-secondary)] shrink-0">
                          {f.format}
                        </span>
                      </div>
                      <div className="text-[10px] text-[var(--text-muted)] truncate">
                        {f.source_label} · {formatBytes(f.size_bytes)}
                      </div>
                    </div>
                    {!multiSelect && isSelected && (
                      <CheckCircle2 className="w-3.5 h-3.5 text-[var(--accent-success)] shrink-0" />
                    )}
                  </div>
                );
              })
            )}
          </div>

          {(localQuery.data?.search_dirs?.length ?? 0) > 0 && (
            <div className="text-[10px] text-[var(--text-muted)] truncate" title={localQuery.data!.search_dirs.join(' ; ')}>
              扫描路径：{localQuery.data!.search_dirs.slice(0, 2).join(' · ')}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
