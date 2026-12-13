import { useState } from 'react';
import {
  Archive,
  ChevronDown,
  ChevronUp,
  Database,
  FileSpreadsheet,
  Filter,
  KeyRound,
  Plus,
  Trash2,
} from 'lucide-react';
import { resolveBasePath } from '@/shared/api/basePath';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type BackupInspectResult,
  type ColumnMapping,
  type ConnectionProfile,
  type ImportPreviewResult,
  type ImportRowFilter,
  type LocalUploadFile,
} from '@/shared/api/types';
import { ComboInput, type ComboOption } from '@/shared/ui/ComboInput';
import { toast } from '@/shared/ui/Toast';
import { LocalUploadPicker } from '@/features/pipeline/LocalUploadPicker';

export type EndpointKind = 'database' | 'file' | 'dbbak';

export interface EndpointUIState {
  kind: EndpointKind;
  connId: string;
  database: string;
  schema: string;
  uploadId: string;
  filename: string;
  format: 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx';
  sheet: string;
  targetTable: string;
  mappings: ColumnMapping[];
  matchKeysText: string;
  startRow: string;
  maxRows: string;
  filterLogic: 'and' | 'or';
  filters: ImportRowFilter[];
  filePreview: ImportPreviewResult | null;
  bakInspect: BackupInspectResult | null;
}

export function createInitialEndpointState(connId = '', database = '', schema = ''): EndpointUIState {
  return {
    kind: 'database',
    connId,
    database,
    schema,
    uploadId: '',
    filename: '',
    format: 'csv',
    sheet: '',
    targetTable: '',
    mappings: [],
    matchKeysText: '',
    startRow: '',
    maxRows: '',
    filterLogic: 'and',
    filters: [],
    filePreview: null,
    bakInspect: null,
  };
}

function detectFileFormat(name: string): 'csv' | 'tsv' | 'json' | 'ndjson' | 'xlsx' {
  const low = name.toLowerCase();
  if (low.endsWith('.xlsx')) return 'xlsx';
  if (low.endsWith('.tsv')) return 'tsv';
  if (low.endsWith('.json')) return 'json';
  if (low.endsWith('.ndjson') || low.endsWith('.jsonl')) return 'ndjson';
  return 'csv';
}

const FILTER_OPS: Array<{ value: ImportRowFilter['operator']; label: string }> = [
  { value: 'eq', label: '等于 (=)' },
  { value: 'neq', label: '不等于 (!=)' },
  { value: 'contains', label: '包含' },
  { value: 'not_contains', label: '不包含' },
  { value: 'gt', label: '大于 (>)' },
  { value: 'gte', label: '大于等于 (>=)' },
  { value: 'lt', label: '小于 (<)' },
  { value: 'lte', label: '小于等于 (<=)' },
  { value: 'is_empty', label: '为空' },
  { value: 'not_empty', label: '非空' },
];

interface Props {
  role: 'source' | 'target';
  allowFile: boolean;
  allowDbbak: boolean;
  state: EndpointUIState;
  onChange: (next: EndpointUIState) => void;
  conns: ConnectionProfile[];
  dbOptions: ComboOption[];
  schemaOptions: ComboOption[];
  supportsSchema: boolean;
  browsing: boolean;
  /** 目标库可选表名（仅当 role==='source' && kind==='file' 时用于目标表联动下拉） */
  targetTableOptions?: ComboOption[];
  /** 目标库上下文（仅文件源预检列映射时使用） */
  targetConnContext?: { connId: string; database: string; schema: string };
}

/**
 * 统一比对端点选择面板（支持 数据库连接 / 数据文件 CSV·XLSX·JSON / .dbbak 备份归档）：
 * - 数据库模式：保持极简连接/库/模式单行条；
 * - 文件 / .dbbak 模式：自动探查列/Sheet/表清单，并提供可视化行条件筛选、列映射与匹配键配置。
 */
export function SourceEndpointPanel({
  role,
  allowFile,
  allowDbbak,
  state,
  onChange,
  conns,
  dbOptions,
  schemaOptions,
  supportsSchema,
  browsing,
  targetTableOptions = [],
  targetConnContext,
}: Props) {
  const [uploading, setUploading] = useState(false);
  const [expanded, setExpanded] = useState(true);
  const [showMapping, setShowMapping] = useState(false);

  const isSource = role === 'source';
  const badgeClass = isSource
    ? 'bg-[var(--accent-primary)]/18 text-[var(--accent-primary)]'
    : 'bg-[var(--accent-success)]/18 text-[var(--accent-success)]';

  const uploadFileToServer = async (file: File): Promise<{ upload_id: string; filename: string }> => {
    const fd = new FormData();
    fd.append('file', file);
    const res = await fetch(`${resolveBasePath()}/api/v1/pipeline/upload`, {
      method: 'POST',
      body: fd,
    });
    const json = await res.json();
    if (!res.ok || !json.upload_id) {
      throw new Error(json.detail || '上传文件失败');
    }
    return json;
  };

  const inspectFile = async (
    uploadId: string,
    filename: string,
    format: EndpointUIState['format'],
    sheet?: string,
    targetTableOverride?: string,
  ) => {
    setUploading(true);
    try {
      const tbl = (targetTableOverride ?? state.targetTable).trim();
      const { data, error } = await apiClient.POST('/api/v1/pipeline/import/preview', {
        body: {
          upload_id: uploadId,
          filename,
          format,
          sheet: sheet || undefined,
          conn_id: targetConnContext?.connId || undefined,
          database: targetConnContext?.database || undefined,
          schema: targetConnContext?.schema || undefined,
          table: tbl || undefined,
        },
      });
      if (error || !data) {
        toast.error('解析文件表头失败', extractApiError(error));
        return;
      }
      // 若未选目标表，尝试用文件名或工作表名自动匹配目标表
      let inferredTable = tbl;
      if (!inferredTable && targetTableOptions.length > 0) {
        const stem = (data.selected_sheet || filename.replace(/\.[^.]+$/, '')).toLowerCase();
        const found = targetTableOptions.find((t) => t.value.toLowerCase() === stem);
        if (found) inferredTable = found.value;
      }
      onChange({
        ...state,
        uploadId,
        filename,
        format,
        sheet: data.selected_sheet || sheet || '',
        targetTable: inferredTable,
        mappings: data.auto_mappings,
        filePreview: data,
        bakInspect: null,
      });
      setExpanded(true);
      toast.success(
        `已加载文件 ${filename}${data.selected_sheet ? ` [${data.selected_sheet}]` : ''}（约 ${data.estimated_rows} 行，${data.source_columns.length} 列）`,
      );
    } finally {
      setUploading(false);
    }
  };

  const inspectBackup = async (uploadId: string, filename: string) => {
    setUploading(true);
    try {
      const { data, error } = await apiClient.POST('/api/v1/pipeline/backup/inspect', {
        body: { upload_id: uploadId },
      });
      if (error || !data) {
        toast.error('解析 .dbbak 备份清单失败', extractApiError(error));
        return;
      }
      onChange({
        ...state,
        uploadId,
        filename,
        bakInspect: data,
        filePreview: null,
      });
      setExpanded(true);
      toast.success(`已加载备份 ${filename}（${data.source_dialect}，${data.tables.length} 张表 / ${data.total_rows} 行）`);
    } finally {
      setUploading(false);
    }
  };

  const handleUpload = async (file: File) => {
    setUploading(true);
    try {
      const up = await uploadFileToServer(file);
      if (state.kind === 'file') {
        await inspectFile(up.upload_id, up.filename, detectFileFormat(up.filename));
      } else {
        await inspectBackup(up.upload_id, up.filename);
      }
    } catch (e) {
      toast.error('上传文件失败', extractApiError(e));
      setUploading(false);
    }
  };

  const handlePickLocal = async (f: LocalUploadFile) => {
    if (state.kind === 'file') {
      await inspectFile(f.upload_id, f.filename, detectFileFormat(f.filename));
    } else {
      await inspectBackup(f.upload_id, f.filename);
    }
  };

  const switchKind = (nextKind: EndpointKind) => {
    if (nextKind === state.kind) return;
    onChange({
      ...state,
      kind: nextKind,
      uploadId: '',
      filename: '',
      filePreview: null,
      bakInspect: null,
      filters: [],
      mappings: [],
    });
    setExpanded(true);
  };

  const addFilter = () => {
    const firstCol = state.filePreview?.source_columns[0] || '';
    onChange({
      ...state,
      filters: [...state.filters, { source_column: firstCol, operator: 'eq', value: '' }],
    });
  };

  const filterColChoices = state.filePreview?.source_columns ?? [];

  return (
    <div className="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] p-1.5 space-y-1.5 min-w-0">
      {/* 顶行：角色标签 + 三源切换胶囊 + 核心选择器 */}
      <div className="flex flex-wrap items-center gap-1.5">
        <span className={`px-1.5 py-0.5 rounded font-semibold text-[10px] shrink-0 ${badgeClass}`}>
          {isSource ? '源 Source' : '目标 Target'}
        </span>

        {/* 端点类型切换（仅数据比对模式允许多源时展示） */}
        {(allowFile || allowDbbak) && (
          <div className="inline-flex rounded border border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-hidden text-[10px] shrink-0">
            <button
              type="button"
              onClick={() => switchKind('database')}
              className={`inline-flex items-center gap-1 px-1.5 py-0.5 cursor-pointer ${
                state.kind === 'database'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-semibold'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
              title="连接实时数据库（支持异构库）"
            >
              <Database className="w-3 h-3" /> 库
            </button>
            {allowFile && (
              <button
                type="button"
                onClick={() => switchKind('file')}
                className={`inline-flex items-center gap-1 px-1.5 py-0.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                  state.kind === 'file'
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-semibold'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
                title="数据文件（CSV / TSV / JSON / NDJSON / Excel XLSX）"
              >
                <FileSpreadsheet className="w-3 h-3 text-emerald-400" /> 文件
              </button>
            )}
            {allowDbbak && (
              <button
                type="button"
                onClick={() => switchKind('dbbak')}
                className={`inline-flex items-center gap-1 px-1.5 py-0.5 border-l border-[var(--border-subtle)] cursor-pointer ${
                  state.kind === 'dbbak'
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-semibold'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
                title={isSource ? '.dbbak 逻辑备份归档' : '.dbbak 备份归档（只读对比）'}
              >
                <Archive className="w-3 h-3 text-amber-400" /> 备份
              </button>
            )}
          </div>
        )}

        {/* 数据库端点选择条 */}
        {state.kind === 'database' ? (
          <>
            <select
              aria-label={isSource ? '源连接' : '目标连接'}
              value={state.connId}
              onChange={(e) => onChange({ ...state, connId: e.target.value, database: '', schema: '' })}
              className="flex-1 min-w-[120px] px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
            >
              {conns.map((c) => (
                <option key={c.conn_id} value={c.conn_id}>
                  {c.name} ({c.driver})
                </option>
              ))}
            </select>
            <ComboInput
              value={state.database}
              onChange={(v) => onChange({ ...state, database: v, schema: '' })}
              options={dbOptions}
              loading={browsing}
              placeholder={isSource ? '源库名' : '目标库名'}
              className="w-32"
              inputClassName="py-1 text-[11px]"
            />
            <ComboInput
              value={state.schema}
              onChange={(v) => onChange({ ...state, schema: v })}
              options={schemaOptions}
              disabled={!supportsSchema && schemaOptions.length === 0}
              loading={browsing}
              placeholder="模式"
              className="w-20"
              inputClassName="py-1 text-[11px]"
            />
          </>
        ) : (
          <div className="flex-1 min-w-0 flex items-center justify-between gap-2">
            <span className="truncate text-[11px] font-mono-code text-[var(--text-primary)]">
              {state.filename ? (
                <>
                  {state.filename}
                  {state.kind === 'file' && state.filePreview && (
                    <span className="ml-1.5 text-[10px] text-[var(--text-muted)]">
                      ({state.filePreview.estimated_rows}行 · {state.filePreview.source_columns.length}列)
                    </span>
                  )}
                  {state.kind === 'dbbak' && state.bakInspect && (
                    <span className="ml-1.5 text-[10px] text-[var(--text-muted)]">
                      ({state.bakInspect.source_dialect} · {state.bakInspect.compression || 'gzip'} · {state.bakInspect.tables.length}表 · {state.bakInspect.total_rows}行)
                    </span>
                  )}
                </>
              ) : (
                <span className="text-[var(--text-muted)]">
                  {state.kind === 'file' ? '请选择或上传 CSV / XLSX / JSON 文件' : '请选择或上传 .dbbak 备份文件'}
                </span>
              )}
            </span>
            <button
              type="button"
              onClick={() => setExpanded((v) => !v)}
              className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] text-[var(--text-secondary)] cursor-pointer shrink-0"
            >
              {expanded ? <ChevronUp className="w-3 h-3" /> : <ChevronDown className="w-3 h-3" />}
              {expanded ? '收起' : '配置'}
            </button>
          </div>
        )}
      </div>

      {/* 文件 / .dbbak 展开配置区 */}
      {state.kind !== 'database' && expanded && (
        <div className="pt-1.5 border-t border-[var(--border-subtle)]/70 space-y-2 text-[11px]">
          <LocalUploadPicker
            kind={state.kind === 'file' ? 'import' : 'backup'}
            accept={state.kind === 'file' ? '.csv,.tsv,.json,.ndjson,.jsonl,.xlsx' : '.dbbak,.zip'}
            uploading={uploading}
            selectedLabel={state.filename || undefined}
            onUploadFile={(f) => void handleUpload(f)}
            onSelectLocalFile={(f) => void handlePickLocal(f)}
          />

          {/* 文件源：目标表 + Sheet + 自定义匹配键 */}
          {state.kind === 'file' && state.uploadId && (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-1.5 pt-1">
              <div className="flex items-center gap-1.5">
                <span className="text-[10px] text-[var(--text-muted)] shrink-0">目标表:</span>
                <ComboInput
                  value={state.targetTable}
                  onChange={(v) => {
                    const next = { ...state, targetTable: v };
                    onChange(next);
                  }}
                  options={targetTableOptions}
                  placeholder="选择目标库中要比对的表"
                  className="flex-1"
                  inputClassName="py-0.5 text-[11px]"
                />
              </div>

              {state.filePreview && state.filePreview.sheets.length > 1 ? (
                <div className="flex items-center gap-1.5">
                  <span className="text-[10px] text-[var(--text-muted)] shrink-0">Sheet:</span>
                  <select
                    value={state.sheet}
                    onChange={(e) => void inspectFile(state.uploadId, state.filename, state.format, e.target.value)}
                    className="flex-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[11px]"
                  >
                    {state.filePreview.sheets.map((s) => (
                      <option key={s} value={s}>
                        {s}
                      </option>
                    ))}
                  </select>
                </div>
              ) : (
                <div className="flex items-center gap-1.5">
                  <KeyRound className="w-3 h-3 text-amber-400 shrink-0" />
                  <input
                    value={state.matchKeysText}
                    onChange={(e) => onChange({ ...state, matchKeysText: e.target.value })}
                    title="自定义匹配键列（留空自动使用目标表主键；联合主键用逗号分隔）"
                    placeholder="匹配键列（留空用主键）"
                    className="flex-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                </div>
              )}

              {state.filePreview && state.filePreview.sheets.length > 1 && (
                <div className="md:col-span-2 flex items-center gap-1.5">
                  <KeyRound className="w-3 h-3 text-amber-400 shrink-0" />
                  <input
                    value={state.matchKeysText}
                    onChange={(e) => onChange({ ...state, matchKeysText: e.target.value })}
                    title="自定义匹配键列（留空自动取目标表主键；联合主键用逗号分隔）"
                    placeholder="匹配键列（留空用主键，多列逗号分隔）"
                    className="flex-1 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[11px]"
                  />
                </div>
              )}
            </div>
          )}

          {/* 文件 / .dbbak 通用条件筛选 + 行范围 */}
          {state.uploadId && (
            <div className="space-y-1.5 rounded border border-[var(--border-subtle)]/80 bg-[var(--bg-surface)] p-1.5">
              <div className="flex flex-wrap items-center justify-between gap-1.5">
                <div className="flex items-center gap-2 text-[10px] text-[var(--text-secondary)]">
                  <span className="inline-flex items-center gap-1 font-medium">
                    <Filter className="w-3 h-3 text-[var(--accent-primary)]" /> 条件筛选 ({state.filters.length})
                  </span>
                  <select
                    value={state.filterLogic}
                    onChange={(e) => onChange({ ...state, filterLogic: e.target.value as 'and' | 'or' })}
                    className="px-1 py-0.2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
                  >
                    <option value="and">满足全部 (AND)</option>
                    <option value="or">满足任一 (OR)</option>
                  </select>
                  <input
                    type="number"
                    min={1}
                    value={state.startRow}
                    onChange={(e) => onChange({ ...state, startRow: e.target.value })}
                    placeholder="起始行"
                    className="w-16 px-1.5 py-0.2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                  />
                  <input
                    type="number"
                    min={1}
                    value={state.maxRows}
                    onChange={(e) => onChange({ ...state, maxRows: e.target.value })}
                    placeholder="最多行"
                    className="w-16 px-1.5 py-0.2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                  />
                </div>
                <div className="flex items-center gap-1">
                  {state.kind === 'file' && state.filePreview && (
                    <button
                      type="button"
                      onClick={() => setShowMapping((v) => !v)}
                      className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
                    >
                      列映射 ({state.mappings.filter((m) => m.mode !== 'skip' && m.target_column).length})
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={addFilter}
                    className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[10px] cursor-pointer"
                  >
                    <Plus className="w-3 h-3" /> 添加条件
                  </button>
                </div>
              </div>

              {state.filters.map((f, idx) => (
                <div key={idx} className="flex items-center gap-1">
                  {filterColChoices.length > 0 ? (
                    <select
                      value={f.source_column}
                      onChange={(e) =>
                        onChange({
                          ...state,
                          filters: state.filters.map((it, i) => (i === idx ? { ...it, source_column: e.target.value } : it)),
                        })
                      }
                      className="w-28 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                    >
                      {filterColChoices.map((c) => (
                        <option key={c} value={c}>
                          {c}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <input
                      value={f.source_column}
                      onChange={(e) =>
                        onChange({
                          ...state,
                          filters: state.filters.map((it, i) => (i === idx ? { ...it, source_column: e.target.value } : it)),
                        })
                      }
                      placeholder="列名"
                      className="w-28 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                    />
                  )}
                  <select
                    value={f.operator}
                    onChange={(e) =>
                      onChange({
                        ...state,
                        filters: state.filters.map((it, i) =>
                          i === idx ? { ...it, operator: e.target.value as ImportRowFilter['operator'] } : it,
                        ),
                      })
                    }
                    className="w-24 px-1 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-[10px]"
                  >
                    {FILTER_OPS.map((op) => (
                      <option key={op.value} value={op.value}>
                        {op.label}
                      </option>
                    ))}
                  </select>
                  {f.operator !== 'is_empty' && f.operator !== 'not_empty' && (
                    <input
                      value={f.value ?? ''}
                      onChange={(e) =>
                        onChange({
                          ...state,
                          filters: state.filters.map((it, i) => (i === idx ? { ...it, value: e.target.value } : it)),
                        })
                      }
                      placeholder="条件值"
                      className="flex-1 min-w-0 px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code text-[10px]"
                    />
                  )}
                  <button
                    type="button"
                    onClick={() => onChange({ ...state, filters: state.filters.filter((_, i) => i !== idx) })}
                    className="p-0.5 text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                  >
                    <Trash2 className="w-3 h-3" />
                  </button>
                </div>
              ))}

              {/* 可选文件列映射微调 */}
              {state.kind === 'file' && showMapping && state.filePreview && (
                <div className="pt-1 border-t border-[var(--border-subtle)]/70 max-h-36 overflow-y-auto space-y-1">
                  <div className="text-[10px] text-[var(--text-muted)]">
                    文件列 → 目标表列（留空目标列表示跳过该列；默认已按同名自动映射）：
                  </div>
                  {state.filePreview.source_columns.map((sc) => {
                    const existing = state.mappings.find(
                      (m) => m.mode !== 'constant' && m.source_column.toLowerCase() === sc.toLowerCase(),
                    );
                    const tgtVal = existing && existing.mode !== 'skip' ? existing.target_column : '';
                    return (
                      <div key={sc} className="grid grid-cols-[1fr_auto_1fr] items-center gap-1 text-[10px]">
                        <span className="font-mono-code truncate px-1.5 py-0.5 rounded bg-[var(--bg-canvas)]">{sc}</span>
                        <span className="text-[var(--text-muted)]">→</span>
                        <input
                          value={tgtVal}
                          onChange={(e) => {
                            const val = e.target.value.trim();
                            const others = state.mappings.filter(
                              (m) => m.mode === 'constant' || m.source_column.toLowerCase() !== sc.toLowerCase(),
                            );
                            if (val) {
                              others.push({ mode: 'column', source_column: sc, target_column: val, null_if_empty: true });
                            }
                            onChange({ ...state, mappings: others });
                          }}
                          placeholder="(跳过)"
                          className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                        />
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
