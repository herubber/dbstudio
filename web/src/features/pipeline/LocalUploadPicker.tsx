import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  CheckCircle2,
  FileSpreadsheet,
  FileUp,
  FolderSearch,
  Loader2,
  RefreshCw,
  Search,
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

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(2)} MB`;
}

/**
 * 双来源文件选择器：
 * 1) 本地浏览器上传（CSV/TSV/JSON/NDJSON/Excel XLSX 或 .dbbak）；
 * 2) 从当前项目 upload/uploads 目录及服务端暂存区直接查找选用，免重复上传大文件。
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
  const [sourceTab, setSourceTab] = useState<'upload' | 'local'>('upload');
  const [searchText, setSearchText] = useState('');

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

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2">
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
          <button
            type="button"
            onClick={() => setSourceTab('local')}
            className={`inline-flex items-center gap-1 px-2.5 py-1 rounded cursor-pointer ${
              sourceTab === 'local'
                ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                : 'text-[var(--text-secondary)] hover:text-[var(--text-primary)]'
            }`}
          >
            <FolderSearch className="w-3 h-3" /> 从项目 upload 目录查找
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
