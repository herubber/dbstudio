import type {
  ColumnTransformRule,
  CompareOptions,
  DataCompareReport,
  TableSyncRule,
} from '@/shared/api/types';
import type { RowEditState } from './DataDiffReviewGrid';

export interface CompareReviewProgressState {
  selectedDataTables: Record<string, boolean>;
  rowChecked: Record<string, boolean>;
  rowEdits: Record<string, RowEditState>;
  activeDataTable: string | null;
}

export interface SnapshotEndpointInfo {
  kind: 'database' | 'file' | 'dbbak';
  conn_id?: string;
  conn_name?: string;
  driver?: string;
  database?: string;
  schema?: string;
  target_table?: string;
}

export interface CompareSnapshotFile {
  kind: 'dbstudio_data_compare_snapshot';
  version: 1;
  captured_at: string;
  source_label: string;
  target_label: string;
  endpoints?: {
    source?: SnapshotEndpointInfo;
    target?: SnapshotEndpointInfo;
  };
  report: DataCompareReport;
  rules: {
    options: CompareOptions;
    table_rules: TableSyncRule[];
    transforms: ColumnTransformRule[];
    backup_before_sync?: boolean;
    disable_fk_checks?: boolean;
    post_sql?: string;
    include_insert?: boolean;
    include_update?: boolean;
    include_delete?: boolean;
  };
  review?: CompareReviewProgressState;
}

/**
 * 导出比对结果快照（优先使用浏览器原生 gzip 压缩为 .dbdiff.json.gz，降级为 .dbdiff.json，零第三方依赖）
 */
export async function exportCompareSnapshotFile(
  snapshot: CompareSnapshotFile,
  baseName: string,
): Promise<{ filename: string; compressed: boolean; sizeBytes: number }> {
  const safeBase = baseName.replace(/[^\w\u4e00-\u9fa5-]+/g, '_').replace(/^_+|_+$/g, '') || 'compare_snapshot';
  const jsonText = JSON.stringify(snapshot);
  const rawBytes = new TextEncoder().encode(jsonText);

  let blob: Blob;
  let filename: string;
  let compressed = false;

  if (typeof CompressionStream !== 'undefined') {
    try {
      const cs = new CompressionStream('gzip');
      const writer = cs.writable.getWriter();
      const writePromise = writer.write(rawBytes).then(() => writer.close());
      const compressedBuf = await new Response(cs.readable).arrayBuffer();
      await writePromise;
      blob = new Blob([compressedBuf], { type: 'application/gzip' });
      filename = `${safeBase}.dbdiff.json.gz`;
      compressed = true;
    } catch {
      blob = new Blob([rawBytes], { type: 'application/json;charset=utf-8' });
      filename = `${safeBase}.dbdiff.json`;
    }
  } else {
    blob = new Blob([rawBytes], { type: 'application/json;charset=utf-8' });
    filename = `${safeBase}.dbdiff.json`;
  }

  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);

  return { filename, compressed, sizeBytes: blob.size };
}

/**
 * 解析导入的比对快照文件（自动识别 gzip 魔数 0x1f 0x8b 或纯 JSON 文本）
 */
export async function parseCompareSnapshotFile(file: File): Promise<CompareSnapshotFile> {
  const buf = await file.arrayBuffer();
  const u8 = new Uint8Array(buf);
  let text: string;

  const isGzip = u8.length >= 2 && u8[0] === 0x1f && u8[1] === 0x8b;
  if (isGzip) {
    if (typeof DecompressionStream === 'undefined') {
      throw new Error('当前浏览器不支持原生 gzip 解压，请解压出 .json 后导入');
    }
    const ds = new DecompressionStream('gzip');
    const writer = ds.writable.getWriter();
    const writePromise = writer.write(u8).then(() => writer.close());
    const decompressedBuf = await new Response(ds.readable).arrayBuffer();
    await writePromise;
    text = new TextDecoder().decode(decompressedBuf);
  } else {
    text = new TextDecoder().decode(u8);
  }

  const parsed = JSON.parse(text) as Partial<CompareSnapshotFile> & { tables?: unknown };
  // 同时兼容完整快照包与裸 DataCompareReport JSON（如从 Job Center 直接下载的产物）
  if (parsed && parsed.kind === 'dbstudio_data_compare_snapshot' && parsed.report && Array.isArray(parsed.report.tables)) {
    return parsed as CompareSnapshotFile;
  }
  if (parsed && Array.isArray(parsed.tables)) {
    const rawReport = parsed as unknown as DataCompareReport;
    return {
      kind: 'dbstudio_data_compare_snapshot',
      version: 1,
      captured_at: new Date(file.lastModified || Date.now()).toISOString(),
      source_label: rawReport.source_dialect || 'source',
      target_label: rawReport.target_dialect || 'target',
      report: rawReport,
      rules: {
        options: {},
        table_rules: [],
        transforms: [],
      },
    };
  }
  throw new Error('文件不是有效的 DBStudio 比对快照 (.dbdiff.json.gz / .json)');
}
