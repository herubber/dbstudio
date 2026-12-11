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

/** 构造 SQL 值字面量，供客户端快捷复制/导出 INSERT 语句 */
export function formatSqlLiteral(val: unknown): string {
  if (val === null || val === undefined) return 'NULL';
  if (typeof val === 'boolean') return val ? 'TRUE' : 'FALSE';
  if (typeof val === 'number') return String(val);
  if (isWireBytes(val)) return `/* BLOB ${val.len}B */ NULL`;
  const str = typeof val === 'object' ? JSON.stringify(val) : String(val);
  return `'${str.replace(/'/g, "''")}'`;
}

export function buildRowInsertSQL(tableName: string, cols: ColumnMeta[], row: unknown[]): string {
  const tbl = tableName || 'target_table';
  const colNames = cols.map((c) => `"${c.name.replace(/"/g, '""')}"`).join(', ');
  const vals = cols.map((_, i) => formatSqlLiteral(row[i])).join(', ');
  return `INSERT INTO ${tbl} (${colNames}) VALUES (${vals});`;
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

export function exportRowsAsCSV(cols: ColumnMeta[], rows: unknown[][]): string {
  const esc = (v: string) => {
    if (/[",\r\n]/.test(v)) return `"${v.replace(/"/g, '""')}"`;
    return v;
  };
  const header = cols.map((c) => esc(c.name)).join(',');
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
  const list = rows.map((row) => {
    const obj: Record<string, unknown> = {};
    cols.forEach((c, i) => {
      obj[c.name] = row[i] ?? null;
    });
    return obj;
  });
  return pretty ? JSON.stringify(list, null, 2) : JSON.stringify(list);
}

export function exportRowsAsNDJSON(cols: ColumnMeta[], rows: unknown[][]): string {
  return rows
    .map((row) => {
      const obj: Record<string, unknown> = {};
      cols.forEach((c, i) => {
        obj[c.name] = row[i] ?? null;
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
    lines.push(cols.map((c) => cleanCell(c.name)).join('\t'));
  }
  for (const row of rows) {
    lines.push(cols.map((_, i) => cleanCell(row[i])).join('\t'));
  }
  return lines.join('\n');
}

export function exportRowsAsSQL(tableName: string, cols: ColumnMeta[], rows: unknown[][]): string {
  return rows.map((r) => buildRowInsertSQL(tableName, cols, r)).join('\n');
}
