import type {
  BatchExecutionMeta,
  QuerySummaryRow,
  ResultSetState,
} from '@/entities/query/tabRuntimeStore';
import {
  buildUniqueColumnKeys,
  formatCellText,
  formatColumnDisplayName,
} from '@/features/result-grid/cellFormat';
import { formatElapsedSec } from './wsQueryBridge';

export interface SummaryExportContext {
  connectionName: string;
  database: string;
  dialect: string;
  batchMeta: BatchExecutionMeta | null;
  summaries: QuerySummaryRow[];
  resultSets: ResultSetState[];
}

export interface SummaryExportOptions {
  /** 是否内嵌每条查询对应的结果集行数据（默认 true） */
  includeResults: boolean;
  /** 单个结果集最多内联的行数，防止超大结果集把剪贴板或主线程撑爆 */
  maxRowsPerResult?: number;
}

function buildRowsAsObjects(
  rs: ResultSetState,
  maxRows: number,
): { columns: string[]; rows: Record<string, unknown>[]; totalRows: number; truncated: boolean } {
  const keys = buildUniqueColumnKeys(rs.columns);
  const totalRows = rs.rows.length;
  const take = maxRows > 0 ? Math.min(totalRows, maxRows) : totalRows;
  const rows: Record<string, unknown>[] = new Array(take);
  for (let r = 0; r < take; r++) {
    const srcRow = rs.rows[r] ?? [];
    const obj: Record<string, unknown> = {};
    for (let c = 0; c < keys.length; c++) {
      obj[keys[c]!] = srcRow[c] ?? null;
    }
    rows[r] = obj;
  }
  return {
    columns: keys,
    rows,
    totalRows,
    truncated: take < totalRows,
  };
}

function formatClock(ts?: number): string {
  if (!ts) return '';
  return new Date(ts).toTimeString().slice(0, 8);
}

/** 构建单条摘要项（含可选结果集数据）的 JSON 对象，供整批导出与单行一键复制复用 */
export function buildSummaryQueryItemObject(
  s: QuerySummaryRow,
  index: number,
  resultSet: ResultSetState | undefined,
  opts: SummaryExportOptions,
): Record<string, unknown> {
  const item: Record<string, unknown> = {
    index,
    sql: s.sql,
    status: s.status,
    has_result: s.hasResult,
    rows_fetched: s.rowsFetched,
    affected_rows: s.affectedRows,
    query_ms: s.queryMs,
    fetch_ms: s.fetchMs,
    total_ms: s.totalMs,
  };
  if (s.resultIndex) {
    item.result_index = s.resultIndex;
  }
  if (s.errorMessage) {
    item.error = s.errorMessage;
  }
  if (opts.includeResults && resultSet) {
    const packed = buildRowsAsObjects(resultSet, opts.maxRowsPerResult ?? 1000);
    item.columns = packed.columns;
    item.rows = packed.rows;
    if (packed.truncated) {
      item.rows_truncated = true;
      item.rows_total = packed.totalRows;
    }
  }
  return item;
}

/** 导出摘要（及可选全部结果集）为格式化 JSON */
export function exportSummaryAsJSON(
  ctx: SummaryExportContext,
  opts: SummaryExportOptions,
): { text: string; truncatedCount: number } {
  const rsById = new Map<string, ResultSetState>();
  for (const rs of ctx.resultSets) {
    rsById.set(rs.id, rs);
  }

  const totalCount = ctx.summaries.length;
  const okCount = ctx.summaries.filter((s) => s.status === 'ok').length;
  const errCount = ctx.summaries.filter((s) => s.status === 'error').length;
  const elapsedMs =
    ctx.batchMeta?.finishedAtMs && ctx.batchMeta.startedAtMs
      ? Math.max(0, ctx.batchMeta.finishedAtMs - ctx.batchMeta.startedAtMs)
      : ctx.summaries.reduce((acc, s) => acc + s.totalMs, 0);

  let truncatedCount = 0;
  const queries = ctx.summaries.map((s, idx) => {
    const rs = s.resultSetId ? rsById.get(s.resultSetId) : undefined;
    const obj = buildSummaryQueryItemObject(s, idx + 1, rs, opts);
    if (obj.rows_truncated) truncatedCount++;
    return obj;
  });

  const payload = {
    connection: ctx.connectionName,
    database: ctx.database,
    dialect: ctx.dialect,
    summary: {
      total_queries: totalCount,
      success: okCount,
      error: errCount,
      result_sets: ctx.resultSets.length,
      started_at: formatClock(ctx.batchMeta?.startedAtMs ?? ctx.summaries[0]?.timestamp),
      finished_at: formatClock(ctx.batchMeta?.finishedAtMs),
      elapsed_ms: elapsedMs,
    },
    queries,
  };

  return {
    text: JSON.stringify(payload, null, 2),
    truncatedCount,
  };
}

/** 导出单条语句摘要（及其关联结果集）为格式化 JSON */
export function exportSingleSummaryAsJSON(
  s: QuerySummaryRow,
  index: number,
  resultSet: ResultSetState | undefined,
  maxRows = 1000,
): { text: string; truncated: boolean } {
  const obj = buildSummaryQueryItemObject(s, index, resultSet, {
    includeResults: true,
    maxRowsPerResult: maxRows,
  });
  return {
    text: JSON.stringify(obj, null, 2),
    truncated: Boolean(obj.rows_truncated),
  };
}

function escapeMdCell(raw: string): string {
  return raw.replace(/\|/g, '\\|').replace(/\r?\n/g, ' ');
}

/** 导出摘要（及可选各结果集表格）为 Markdown 报告 */
export function exportSummaryAsMarkdown(
  ctx: SummaryExportContext,
  opts: SummaryExportOptions,
): { text: string; truncatedCount: number } {
  const rsById = new Map<string, ResultSetState>();
  for (const rs of ctx.resultSets) {
    rsById.set(rs.id, rs);
  }

  const totalCount = ctx.summaries.length;
  const okCount = ctx.summaries.filter((s) => s.status === 'ok').length;
  const errCount = ctx.summaries.filter((s) => s.status === 'error').length;
  const elapsedMs =
    ctx.batchMeta?.finishedAtMs && ctx.batchMeta.startedAtMs
      ? Math.max(0, ctx.batchMeta.finishedAtMs - ctx.batchMeta.startedAtMs)
      : ctx.summaries.reduce((acc, s) => acc + s.totalMs, 0);

  const lines: string[] = [
    `# 查询执行摘要 — ${ctx.connectionName}${ctx.database ? ` / ${ctx.database}` : ''}`,
    '',
    `- **方言**：\`${ctx.dialect}\``,
    `- **汇总**：已处理 **${totalCount}** · 成功 **${okCount}** · 错误 **${errCount}** · 结果集 **${ctx.resultSets.length}** · 总耗时 **${formatElapsedSec(elapsedMs)}**`,
    '',
    '## 执行明细',
    '',
    '| # | 状态 | 结果 / 影响 | 耗时 | SQL |',
    '|---:|---|---|---:|---|',
  ];

  ctx.summaries.forEach((s, idx) => {
    const resDesc =
      s.status === 'error'
        ? `失败: ${escapeMdCell(s.errorMessage || '')}`
        : s.hasResult && s.resultIndex
          ? `结果 ${s.resultIndex} (${s.rowsFetched} 行)`
          : `影响 ${s.affectedRows} 行`;
    const oneLineSQL = escapeMdCell(s.sql.replace(/\s+/g, ' ').trim());
    lines.push(
      `| ${idx + 1} | ${s.status} | ${resDesc} | ${formatElapsedSec(s.totalMs)} | \`${oneLineSQL}\` |`,
    );
  });

  let truncatedCount = 0;
  if (opts.includeResults && ctx.resultSets.length > 0) {
    const maxRows = opts.maxRowsPerResult ?? 200;
    for (const s of ctx.summaries) {
      if (!s.resultSetId) continue;
      const rs = rsById.get(s.resultSetId);
      if (!rs) continue;
      const take = Math.min(rs.rows.length, maxRows);
      if (take < rs.rows.length) truncatedCount++;
      lines.push(
        '',
        `## 结果 ${rs.index}（共 ${rs.rows.length} 行${take < rs.rows.length ? `，展示前 ${take} 行` : ''}）`,
        '',
        '```sql',
        rs.sql,
        '```',
        '',
      );
      if (rs.columns.length > 0) {
        const headers = rs.columns.map((c) => escapeMdCell(formatColumnDisplayName(c)));
        lines.push(`| ${headers.join(' | ')} |`);
        lines.push(`| ${headers.map(() => '---').join(' | ')} |`);
        for (let r = 0; r < take; r++) {
          const row = rs.rows[r] ?? [];
          const cells = rs.columns.map((_, cIdx) => escapeMdCell(formatCellText(row[cIdx])));
          lines.push(`| ${cells.join(' | ')} |`);
        }
      }
    }
  }

  return { text: lines.join('\n') + '\n', truncatedCount };
}

/** 导出摘要明细表为 UTF-8 BOM CSV */
export function exportSummaryAsCSV(summaries: QuerySummaryRow[]): string {
  const esc = (v: string) => {
    if (/[",\r\n]/.test(v)) return `"${v.replace(/"/g, '""')}"`;
    return v;
  };
  const header = ['序号', '状态', '时间', '结果集', '返回行数', '影响行数', '查询(ms)', '拉取(ms)', '总耗时(ms)', 'SQL', '错误信息']
    .map(esc)
    .join(',');
  const rows = summaries.map((s, idx) =>
    [
      String(idx + 1),
      s.status,
      formatClock(s.timestamp),
      s.resultIndex ? `结果 ${s.resultIndex}` : '',
      String(s.rowsFetched),
      String(s.affectedRows),
      String(s.queryMs),
      String(s.fetchMs),
      String(s.totalMs),
      s.sql,
      s.errorMessage ?? '',
    ]
      .map(esc)
      .join(','),
  );
  return '\uFEFF' + [header, ...rows].join('\r\n');
}
