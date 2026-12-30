import { isWireBytes, type ColumnMeta } from '@/shared/api/types';

/** 将任意后端 9 态单元格值格式化为单行显示文本 */
export function formatCellText(val: unknown): string {
  if (val === null || val === undefined) return 'NULL';
  if (isWireBytes(val)) {
    return `<BLOB ${formatByteSize(val.len)}>`;
  }
  if (typeof val === 'boolean') return val ? 'true' : 'false';
  if (typeof val === 'object') {
    try {
      return JSON.stringify(val);
    } catch {
      return String(val);
    }
  }
  return String(val);
}

/** 转为可编辑的纯文本初始值 */
export function toEditableString(val: unknown): string {
  if (val === null || val === undefined) return '';
  if (isWireBytes(val)) return val.$bytes;
  if (typeof val === 'object') {
    try {
      return JSON.stringify(val);
    } catch {
      return String(val);
    }
  }
  return String(val);
}

/** 判断数据库原生类型是否为数值型（用于网格右对齐及编辑解析） */
export function isNumericNativeType(nativeType?: string): boolean {
  const t = (nativeType ?? '').toLowerCase();
  return /int|serial|numeric|decimal|number|float|double|real|money|dec|fixed/.test(t);
}

/** 判断数据库原生类型是否为布尔型 */
export function isBoolNativeType(nativeType?: string): boolean {
  const t = (nativeType ?? '').toLowerCase();
  return t === 'bool' || t === 'boolean' || t === 'bit';
}

/** 根据列原生类型解析用户输入，避免把字符串误转或破坏超长整数精度 */
export function parseEditedInput(raw: string, col?: ColumnMeta): unknown {
  if (isBoolNativeType(col?.native_type)) {
    const low = raw.trim().toLowerCase();
    if (low === 'true' || low === '1') return true;
    if (low === 'false' || low === '0') return false;
  }
  if (isNumericNativeType(col?.native_type)) {
    const trimmed = raw.trim();
    if (trimmed !== '' && /^-?\d+(\.\d+)?$/.test(trimmed)) {
      const n = Number(trimmed);
      // 超过 JS 安全整数范围（>2^53-1）时保持字符串透传后端，防截断
      if (Number.isFinite(n) && (trimmed.includes('.') || Number.isSafeInteger(n))) {
        return n;
      }
    }
  }
  return raw;
}

export function formatByteSize(bytes: number): string {
  if (bytes < 1024) return `${bytes}B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)}KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)}MB`;
}

/** 将 Base64 解码为经典 16 字节/行 Hex + ASCII 转储视图（纯浏览器离线实现） */
export function base64ToHexDump(b64: string, maxBytes = 4096): string {
  try {
    const bin = atob(b64);
    const total = bin.length;
    const len = Math.min(total, maxBytes);
    const lines: string[] = [];
    for (let i = 0; i < len; i += 16) {
      const addr = i.toString(16).padStart(8, '0');
      const hexParts: string[] = [];
      let ascii = '';
      for (let j = 0; j < 16; j++) {
        if (i + j < len) {
          const code = bin.charCodeAt(i + j);
          hexParts.push(code.toString(16).padStart(2, '0'));
          ascii += code >= 32 && code <= 126 ? String.fromCharCode(code) : '.';
        } else {
          hexParts.push('  ');
          ascii += ' ';
        }
      }
      lines.push(`${addr}  ${hexParts.slice(0, 8).join(' ')}  ${hexParts.slice(8).join(' ')}  |${ascii}|`);
    }
    if (total > maxBytes) {
      lines.push(`... 共 ${total} 字节，已预览前 ${maxBytes} 字节`);
    }
    return lines.join('\n');
  } catch {
    return '(Base64 解码失败)';
  }
}

export function tryFormatJSON(val: unknown): { ok: boolean; formatted: string } {
  if (val === null || val === undefined || isWireBytes(val)) {
    return { ok: false, formatted: '' };
  }
  if (typeof val === 'object') {
    try {
      return { ok: true, formatted: JSON.stringify(val, null, 2) };
    } catch {
      return { ok: false, formatted: '' };
    }
  }
  if (typeof val === 'string') {
    const trimmed = val.trim();
    if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
      try {
        const parsed = JSON.parse(trimmed);
        return { ok: true, formatted: JSON.stringify(parsed, null, 2) };
      } catch {
        return { ok: false, formatted: '' };
      }
    }
  }
  return { ok: false, formatted: '' };
}

/** 目标 SQL 导出方言分组选项（覆盖主流、国产信创、商业与分析型数据库） */
export type ExportSqlDialect =
  | 'postgres'
  | 'kingbase'
  | 'opengauss'
  | 'mysql'
  | 'mariadb'
  | 'tidb'
  | 'doris'
  | 'sqlserver'
  | 'oracle'
  | 'dm'
  | 'sqlite'
  | 'clickhouse';

export type ExportSqlMode = 'insert' | 'upsert';

export interface ExportSqlOptions {
  dialect?: string;
  mode?: ExportSqlMode;
  conflictKeys?: string[];
}

export const EXPORT_SQL_DIALECT_OPTIONS: ReadonlyArray<{ value: ExportSqlDialect; label: string }> = [
  { value: 'postgres', label: 'PostgreSQL' },
  { value: 'kingbase', label: 'KingbaseES (人大金仓)' },
  { value: 'opengauss', label: 'openGauss / GaussDB' },
  { value: 'mysql', label: 'MySQL' },
  { value: 'mariadb', label: 'MariaDB' },
  { value: 'tidb', label: 'TiDB' },
  { value: 'doris', label: 'Apache Doris / StarRocks' },
  { value: 'sqlserver', label: 'SQL Server (MSSQL)' },
  { value: 'oracle', label: 'Oracle' },
  { value: 'dm', label: '达梦 DM8' },
  { value: 'sqlite', label: 'SQLite' },
  { value: 'clickhouse', label: 'ClickHouse' },
];

type SqlDialectFamily = 'pg' | 'mysql' | 'mssql' | 'oracle' | 'sqlite' | 'clickhouse';

/** 将任意连接 driver 标识归一化为导出 SQL 选项值 */
export function normalizeExportSqlDialect(driver?: string): ExportSqlDialect {
  const low = (driver ?? '').trim().toLowerCase();
  switch (low) {
    case 'kingbase':
    case 'kingbase_pg':
      return 'kingbase';
    case 'opengauss':
    case 'gaussdb':
    case 'mogdb':
    case 'vastbase':
    case 'gbase8c':
      return 'opengauss';
    case 'mysql':
    case 'oceanbase_mysql':
    case 'polardb_mysql':
      return 'mysql';
    case 'mariadb':
      return 'mariadb';
    case 'tidb':
      return 'tidb';
    case 'doris':
    case 'starrocks':
    case 'selectdb':
      return 'doris';
    case 'sqlserver':
    case 'mssql':
    case 'azure_sql':
    case 'sybase':
      return 'sqlserver';
    case 'oracle':
    case 'oceanbase_oracle':
    case 'kingbase_oracle':
    case 'polardb_o':
      return 'oracle';
    case 'dm':
    case 'dm8':
    case 'oscar':
      return 'dm';
    case 'sqlite':
    case 'sqlite3':
    case 'duckdb':
      return 'sqlite';
    case 'clickhouse':
      return 'clickhouse';
    default:
      return 'postgres';
  }
}

function resolveSqlFamily(dialect?: string): SqlDialectFamily {
  const norm = normalizeExportSqlDialect(dialect);
  switch (norm) {
    case 'mysql':
    case 'mariadb':
    case 'tidb':
    case 'doris':
      return 'mysql';
    case 'sqlserver':
      return 'mssql';
    case 'oracle':
    case 'dm':
      return 'oracle';
    case 'sqlite':
      return 'sqlite';
    case 'clickhouse':
      return 'clickhouse';
    default:
      return 'pg';
  }
}

/** 按目标方言强制对单个标识符加引号，彻底免疫保留字（如 User / Order / Group）与特殊字符 */
export function quoteSqlIdentForDialect(ident: string, dialect?: string): string {
  const fam = resolveSqlFamily(dialect);
  if (fam === 'mysql' || fam === 'clickhouse') {
    return '`' + ident.replace(/`/g, '``') + '`';
  }
  if (fam === 'mssql') {
    return '[' + ident.replace(/\]/g, ']]') + ']';
  }
  return '"' + ident.replace(/"/g, '""') + '"';
}

/** 按目标方言格式化表名（支持 schema.table 多段式与已带引号的表名自动剥离重引） */
export function quoteSqlTableForDialect(tableExpr: string, dialect?: string): string {
  const raw = (tableExpr || 'target_table').trim();
  const parts = raw
    .split('.')
    .map((p) => {
      const t = p.trim();
      if (
        (t.startsWith('"') && t.endsWith('"') && t.length >= 2) ||
        (t.startsWith('`') && t.endsWith('`') && t.length >= 2) ||
        (t.startsWith('[') && t.endsWith(']') && t.length >= 2)
      ) {
        return t.slice(1, -1).replace(/""|``|\]\]/g, (m) => m[0]!);
      }
      return t;
    })
    .filter(Boolean);
  if (parts.length === 0) {
    return quoteSqlIdentForDialect('target_table', dialect);
  }
  const fam = resolveSqlFamily(dialect);
  // SQLite 单库通常不带 schema 前缀
  if (fam === 'sqlite' && parts.length > 1) {
    return quoteSqlIdentForDialect(parts[parts.length - 1]!, dialect);
  }
  return parts.map((p) => quoteSqlIdentForDialect(p, dialect)).join('.');
}

/** 从简单单表 SELECT SQL 中推断目标表名（用于网格导出 SQL 自动预填表名） */
export function inferTableNameFromSQL(sql?: string, fallbackTable?: string, fallbackSchema?: string): string {
  if (fallbackTable?.trim()) {
    return fallbackSchema?.trim() ? `${fallbackSchema.trim()}.${fallbackTable.trim()}` : fallbackTable.trim();
  }
  if (!sql?.trim()) return 'target_table';
  const m = sql.match(
    /\bFROM\s+((?:\[[^\]]+\]|"[^"]+"|`[^`]+`|[A-Za-z_][\w$]*)(?:\s*\.\s*(?:\[[^\]]+\]|"[^"]+"|`[^`]+`|[A-Za-z_][\w$]*))?)/i,
  );
  if (!m?.[1]) return 'target_table';
  return m[1]
    .split('.')
    .map((p) => {
      const t = p.trim();
      if (
        (t.startsWith('"') && t.endsWith('"') && t.length >= 2) ||
        (t.startsWith('`') && t.endsWith('`') && t.length >= 2) ||
        (t.startsWith('[') && t.endsWith(']') && t.length >= 2)
      ) {
        return t.slice(1, -1).replace(/""|``|\]\]/g, (s) => s[0]!);
      }
      return t;
    })
    .filter(Boolean)
    .join('.');
}

/** Base64 转十六进制字符串，用于按目标方言生成精确 BLOB/BYTEA/VARBINARY 字面量 */
function base64ToHex(b64: string): string {
  try {
    const bin = atob(b64);
    let hex = '';
    for (let i = 0; i < bin.length; i++) {
      hex += bin.charCodeAt(i).toString(16).padStart(2, '0');
    }
    return hex;
  } catch {
    return '';
  }
}

/** 按目标方言构造 SQL 值字面量（严格与后端 pipeline.FormatValueSQLLiteral 对齐） */
export function formatSqlLiteral(val: unknown, dialect?: string): string {
  if (val === null || val === undefined) return 'NULL';
  const fam = resolveSqlFamily(dialect);

  if (typeof val === 'boolean') {
    if (fam === 'mssql' || fam === 'oracle' || fam === 'sqlite') {
      return val ? '1' : '0';
    }
    if (fam === 'clickhouse') {
      return val ? 'true' : 'false';
    }
    return val ? 'TRUE' : 'FALSE';
  }
  if (typeof val === 'number') {
    return Number.isFinite(val) ? String(val) : 'NULL';
  }
  if (isWireBytes(val)) {
    const hex = base64ToHex(val.$bytes);
    switch (fam) {
      case 'pg':
        return `E'\\\\x${hex}'::bytea`;
      case 'mssql':
        return hex ? `0x${hex}` : '0x';
      case 'oracle':
        return `HEXTORAW('${hex}')`;
      case 'clickhouse':
        return `unhex('${hex}')`;
      default:
        return `X'${hex}'`;
    }
  }
  const str = typeof val === 'object' ? JSON.stringify(val) : String(val);
  if (fam === 'mysql' || fam === 'clickhouse') {
    const escaped = str.replace(/\\/g, '\\\\').replace(/'/g, "''");
    return `'${escaped}'`;
  }
  const escaped = str.replace(/'/g, "''");
  if (fam === 'mssql') {
    return `N'${escaped}'`;
  }
  return `'${escaped}'`;
}

/** 返回网格表头/表单展示用列名（兼容 MSSQL `SELECT 1, 2` 返回空列名场景） */
export function formatColumnDisplayName(col: ColumnMeta): string {
  const trimmed = (col.name ?? '').trim();
  return trimmed || '(无列名)';
}

/**
 * 为 JSON 对象序列化与导出生成 100% 唯一的列键名：
 * - 空列名兜底为 column_1 / column_2；
 * - 重复列名（如 PG/Kingbase `SELECT 1, 2;` 返回多个 `?column?`）自动追加序号后缀，杜绝后者覆盖前者丢列。
 */
export function buildUniqueColumnKeys(cols: ColumnMeta[]): string[] {
  const used = new Map<string, number>();
  return cols.map((c, idx) => {
    const base = (c.name ?? '').trim() || `column_${idx + 1}`;
    const count = used.get(base) ?? 0;
    used.set(base, count + 1);
    return count === 0 ? base : `${base}_${count + 1}`;
  });
}

function resolveValidConflictKeys(colKeys: string[], explicitKeys?: string[]): string[] {
  const byLower = new Map<string, string>();
  for (const k of colKeys) {
    if (!byLower.has(k.toLowerCase())) byLower.set(k.toLowerCase(), k);
  }
  const out: string[] = [];
  const seen = new Set<string>();
  for (const raw of explicitKeys ?? []) {
    const low = raw.trim().toLowerCase();
    const matched = byLower.get(low);
    if (matched && !seen.has(low)) {
      seen.add(low);
      out.push(matched);
    }
  }
  if (out.length > 0) return out;
  // 未显式指定时优先选 id，其次兜底第 1 列
  const idCol = byLower.get('id');
  if (idCol) return [idCol];
  return colKeys.length > 0 ? [colKeys[0]!] : [];
}

/** 按目标方言生成单行 INSERT 或原生 UPSERT (ON CONFLICT / ON DUPLICATE KEY / MERGE INTO) SQL */
export function buildRowSQL(
  tableName: string,
  cols: ColumnMeta[],
  row: unknown[],
  opts?: ExportSqlOptions,
): string {
  const dialect = opts?.dialect;
  const fam = resolveSqlFamily(dialect);
  const mode: ExportSqlMode = opts?.mode ?? 'insert';
  const tblRef = quoteSqlTableForDialect(tableName, dialect);
  const colKeys = buildUniqueColumnKeys(cols);
  const qCols = colKeys.map((k) => quoteSqlIdentForDialect(k, dialect));
  const vals = cols.map((_, i) => formatSqlLiteral(row[i], dialect));

  if (mode === 'insert' || fam === 'clickhouse') {
    return `INSERT INTO ${tblRef} (${qCols.join(', ')}) VALUES (${vals.join(', ')});`;
  }

  const validKeys = resolveValidConflictKeys(colKeys, opts?.conflictKeys);
  const keyLowerSet = new Set(validKeys.map((k) => k.toLowerCase()));
  const nonKeyCols = colKeys.filter((k) => !keyLowerSet.has(k.toLowerCase()));
  const qKeys = validKeys.map((k) => quoteSqlIdentForDialect(k, dialect));

  switch (fam) {
    case 'pg':
    case 'sqlite': {
      const base = `INSERT INTO ${tblRef} (${qCols.join(', ')}) VALUES (${vals.join(', ')})`;
      if (qKeys.length === 0) return `${base};`;
      if (nonKeyCols.length === 0) {
        return `${base} ON CONFLICT (${qKeys.join(', ')}) DO NOTHING;`;
      }
      const excludedRef = fam === 'pg' ? 'EXCLUDED' : 'excluded';
      const sets = nonKeyCols.map((c) => {
        const qc = quoteSqlIdentForDialect(c, dialect);
        return `${qc} = ${excludedRef}.${qc}`;
      });
      return `${base} ON CONFLICT (${qKeys.join(', ')}) DO UPDATE SET ${sets.join(', ')};`;
    }

    case 'mysql': {
      const base = `INSERT INTO ${tblRef} (${qCols.join(', ')}) VALUES (${vals.join(', ')})`;
      const updCols = nonKeyCols.length > 0 ? nonKeyCols : colKeys;
      const sets = updCols.map((c) => {
        const qc = quoteSqlIdentForDialect(c, dialect);
        return `${qc} = VALUES(${qc})`;
      });
      return `${base} ON DUPLICATE KEY UPDATE ${sets.join(', ')};`;
    }

    case 'mssql': {
      if (qKeys.length === 0) {
        return `INSERT INTO ${tblRef} (${qCols.join(', ')}) VALUES (${vals.join(', ')});`;
      }
      const onClause = qKeys.map((qk) => `T.${qk} = S.${qk}`).join(' AND ');
      const updateClause =
        nonKeyCols.length > 0
          ? ` WHEN MATCHED THEN UPDATE SET ${nonKeyCols
              .map((c) => {
                const qc = quoteSqlIdentForDialect(c, dialect);
                return `T.${qc} = S.${qc}`;
              })
              .join(', ')}`
          : '';
      const srcVals = qCols.map((qc) => `S.${qc}`).join(', ');
      return `MERGE INTO ${tblRef} AS T USING (VALUES (${vals.join(', ')})) AS S (${qCols.join(', ')}) ON (${onClause})${updateClause} WHEN NOT MATCHED THEN INSERT (${qCols.join(', ')}) VALUES (${srcVals});`;
    }

    case 'oracle': {
      if (qKeys.length === 0) {
        return `INSERT INTO ${tblRef} (${qCols.join(', ')}) VALUES (${vals.join(', ')});`;
      }
      const selectCols = vals.map((v, i) => `${v} AS ${qCols[i]}`).join(', ');
      const onClause = qKeys.map((qk) => `T.${qk} = S.${qk}`).join(' AND ');
      const updateClause =
        nonKeyCols.length > 0
          ? ` WHEN MATCHED THEN UPDATE SET ${nonKeyCols
              .map((c) => {
                const qc = quoteSqlIdentForDialect(c, dialect);
                return `T.${qc} = S.${qc}`;
              })
              .join(', ')}`
          : '';
      const srcVals = qCols.map((qc) => `S.${qc}`).join(', ');
      return `MERGE INTO ${tblRef} T USING (SELECT ${selectCols} FROM DUAL) S ON (${onClause})${updateClause} WHEN NOT MATCHED THEN INSERT (${qCols.join(', ')}) VALUES (${srcVals});`;
    }
  }
}

export function buildRowInsertSQL(
  tableName: string,
  cols: ColumnMeta[],
  row: unknown[],
  opts?: ExportSqlOptions,
): string {
  return buildRowSQL(tableName, cols, row, opts);
}

/** 触发本地浏览器文件下载（纯离线 Blob） */
export function downloadTextFile(filename: string, content: string, mime = 'text/plain;charset=utf-8'): void {
  const blob = new Blob([content], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

/** 将后端返回的 Base64 二进制文档（如 .xlsx / .docx）解码为纯离线 Blob 触发浏览器下载 */
export function downloadBase64File(
  filename: string,
  base64: string,
  mime = 'application/octet-stream',
): void {
  const binary = atob(base64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  const blob = new Blob([bytes], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

export function exportRowsAsCSV(cols: ColumnMeta[], rows: unknown[][]): string {
  const esc = (v: string) => {
    if (/[",\r\n]/.test(v)) return `"${v.replace(/"/g, '""')}"`;
    return v;
  };
  const header = cols.map((c) => esc(formatColumnDisplayName(c))).join(',');
  const lines = rows.map((row) =>
    cols
      .map((_, i) => {
        const v = row[i];
        if (v === null || v === undefined) return '';
        return esc(formatCellText(v));
      })
      .join(','),
  );
  return '\uFEFF' + [header, ...lines].join('\r\n');
}

export function exportRowsAsJSON(cols: ColumnMeta[], rows: unknown[][], pretty = true): string {
  const keys = buildUniqueColumnKeys(cols);
  const list = rows.map((row) => {
    const obj: Record<string, unknown> = {};
    keys.forEach((k, i) => {
      obj[k] = row[i] ?? null;
    });
    return obj;
  });
  return pretty ? JSON.stringify(list, null, 2) : JSON.stringify(list);
}

export function exportRowsAsNDJSON(cols: ColumnMeta[], rows: unknown[][]): string {
  const keys = buildUniqueColumnKeys(cols);
  return rows
    .map((row) => {
      const obj: Record<string, unknown> = {};
      keys.forEach((k, i) => {
        obj[k] = row[i] ?? null;
      });
      return JSON.stringify(obj);
    })
    .join('\n');
}

/** 导出为制表符分隔 TSV（可直接粘贴到 Excel / WPS / 飞书表格完美分列对齐） */
export function exportRowsAsTSV(cols: ColumnMeta[], rows: unknown[][], includeHeader = false): string {
  const cleanCell = (val: unknown): string => {
    if (val === null || val === undefined) return '';
    const s = formatCellText(val);
    if (/[\t\r\n"]/.test(s)) {
      return `"${s.replace(/"/g, '""')}"`;
    }
    return s;
  };
  const lines: string[] = [];
  if (includeHeader) {
    lines.push(cols.map((c) => cleanCell(formatColumnDisplayName(c))).join('\t'));
  }
  for (const row of rows) {
    lines.push(cols.map((_, i) => cleanCell(row[i])).join('\t'));
  }
  return lines.join('\n');
}

/** 导出为标准 GFM Markdown 表格（数值列自动右对齐，自动转义管道符与换行，适合贴入文档/工单/周报） */
export function exportRowsAsMarkdown(cols: ColumnMeta[], rows: unknown[][]): string {
  if (cols.length === 0) return '';
  const escMd = (s: string) => s.replace(/\|/g, '\\|').replace(/\r?\n/g, '<br>');
  const headers = cols.map((c) => escMd(formatColumnDisplayName(c)));
  const aligns = cols.map((c) => (isNumericNativeType(c.native_type) ? '---:' : '---'));
  const lines = [`| ${headers.join(' | ')} |`, `| ${aligns.join(' | ')} |`];
  for (const row of rows) {
    const cells = cols.map((_, i) => {
      const v = row[i];
      if (v === null || v === undefined) return '_NULL_';
      return escMd(formatCellText(v));
    });
    lines.push(`| ${cells.join(' | ')} |`);
  }
  return lines.join('\n');
}

export function exportRowsAsSQL(
  tableName: string,
  cols: ColumnMeta[],
  rows: unknown[][],
  opts?: ExportSqlOptions,
): string {
  const lines = rows.map((r) => buildRowSQL(tableName, cols, r, opts));
  if (opts?.mode === 'upsert' && resolveSqlFamily(opts.dialect) === 'clickhouse') {
    return `-- ClickHouse 请使用 ReplacingMergeTree 引擎，写入同排序键即自动合并（以下为标准 INSERT 语句）\n${lines.join('\n')}`;
  }
  return lines.join('\n');
}
