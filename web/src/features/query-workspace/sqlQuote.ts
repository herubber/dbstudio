import type { DialectSpec } from '@/shared/api/types';
import type { EvaluatedDialectPack } from './dialectKnowledge';

/** 左侧对象树拖放到 SQL 编辑器的自定义 MIME 类型 */
export const DBSTUDIO_DRAG_MIME = 'application/x-dbstudio-object';

export type DraggedObjectKind =
  | 'database'
  | 'schema'
  | 'table'
  | 'view'
  | 'mview'
  | 'column'
  | 'function'
  | 'procedure'
  | 'trigger';

export interface TreeObjectDragPayload {
  kind: DraggedObjectKind;
  connId: string;
  driver: string;
  database: string;
  schema: string;
  table?: string;
  name: string;
}

export interface QuoteDialectInfo {
  driver: string;
  quoteStyle?: string;
  unquotedFold?: string;
  supportsSchema?: boolean;
  reservedKeywords?: readonly string[];
}

/** 兜底核心 SQL 保留字集合（仅在知识包尚未加载完成时生效） */
const FALLBACK_RESERVED_KEYWORDS = new Set([
  'ALL', 'ALTER', 'AND', 'AS', 'ASC', 'BETWEEN', 'BY', 'CASE', 'CAST', 'CHECK', 'COLUMN',
  'CONSTRAINT', 'CREATE', 'CROSS', 'CURRENT_DATE', 'CURRENT_TIME', 'CURRENT_TIMESTAMP',
  'CURRENT_USER', 'DATABASE', 'DEFAULT', 'DELETE', 'DESC', 'DISTINCT', 'DROP', 'ELSE', 'END',
  'EXCEPT', 'EXISTS', 'FALSE', 'FETCH', 'FOR', 'FOREIGN', 'FROM', 'FULL', 'FUNCTION', 'GRANT',
  'GROUP', 'HAVING', 'IF', 'IN', 'INDEX', 'INNER', 'INSERT', 'INTERSECT', 'INTO', 'IS', 'JOIN',
  'KEY', 'LEFT', 'LIKE', 'LIMIT', 'NOT', 'NULL', 'OFFSET', 'ON', 'OR', 'ORDER', 'OUTER',
  'PRIMARY', 'PROCEDURE', 'REFERENCES', 'RETURNING', 'REVOKE', 'RIGHT', 'SCHEMA', 'SELECT',
  'SET', 'SHOW', 'TABLE', 'THEN', 'TO', 'TRIGGER', 'TRUE', 'TRUNCATE', 'UNION', 'UNIQUE',
  'UPDATE', 'USER', 'USING', 'VALUES', 'VIEW', 'WHEN', 'WHERE', 'WINDOW', 'WITH',
]);

/** 合法无引号标识符正则（字母/下划线开头，后接字母/数字/下划线，与 Go unicode.IsLetter/IsDigit 一致） */
const SAFE_UNQUOTED_IDENT_RE = /^[\p{L}_][\p{L}\p{N}_]*$/u;

function resolveFallbackStyle(driver: string): {
  quoteStyle: 'backtick' | 'bracket' | 'double_quote';
  unquotedFold: 'upper' | 'lower' | 'preserve';
  supportsSchema: boolean;
} {
  const d = (driver || '').toLowerCase();
  if (
    d === 'mysql' ||
    d === 'mariadb' ||
    d === 'tidb' ||
    d === 'oceanbase-mysql' ||
    d === 'polardb-mysql' ||
    d === 'tdsql-mysql' ||
    d === 'goldendb' ||
    d === 'hotdb' ||
    d === 'doris' ||
    d === 'starrocks' ||
    d === 'selectdb' ||
    d === 'adb-mysql' ||
    d === 'gbase8a' ||
    d === 'kundb' ||
    d === 'sequoiadb' ||
    d === 'clickhouse'
  ) {
    return { quoteStyle: 'backtick', unquotedFold: 'preserve', supportsSchema: false };
  }
  if (d === 'sqlserver' || d === 'sybase' || d === 'azure-sql') {
    return { quoteStyle: 'bracket', unquotedFold: 'preserve', supportsSchema: true };
  }
  if (
    d === 'oracle' ||
    d === 'dm' ||
    d === 'oscar' ||
    d === 'oceanbase-oracle' ||
    d === 'kingbase-oracle' ||
    d === 'polardb-o'
  ) {
    return { quoteStyle: 'double_quote', unquotedFold: 'upper', supportsSchema: true };
  }
  if (
    d === 'postgres' ||
    d === 'postgresql' ||
    d === 'kingbase' ||
    d === 'opengauss' ||
    d === 'gaussdb' ||
    d === 'mogdb' ||
    d === 'vastbase' ||
    d === 'highgo' ||
    d === 'uxdb' ||
    d === 'antdb' ||
    d === 'polardb-pg' ||
    d === 'tdsql-pg' ||
    d === 'gbase8c' ||
    d === 'ivorysql'
  ) {
    return { quoteStyle: 'double_quote', unquotedFold: 'lower', supportsSchema: true };
  }
  if (d === 'sqlite' || d === 'duckdb' || d === 'informix' || d === 'gbase8s') {
    return { quoteStyle: 'double_quote', unquotedFold: 'preserve', supportsSchema: false };
  }
  return { quoteStyle: 'double_quote', unquotedFold: 'preserve', supportsSchema: true };
}

/** 从 EvaluatedDialectPack 与 DialectSpec 合成精确的引号规则信息 */
export function resolveQuoteDialectInfo(
  driver: string,
  pack?: EvaluatedDialectPack | null,
  spec?: DialectSpec | null,
): QuoteDialectInfo {
  const fb = resolveFallbackStyle(driver);
  return {
    driver,
    quoteStyle: pack?.quote_style || spec?.quote_style || fb.quoteStyle,
    unquotedFold:
      (pack as (EvaluatedDialectPack & { unquoted_fold?: string }) | null)?.unquoted_fold ||
      spec?.unquoted_fold ||
      fb.unquotedFold,
    supportsSchema: spec?.supports_schema ?? fb.supportsSchema,
    reservedKeywords: pack?.reserved_keywords,
  };
}

/**
 * 与后端 internal/dialect/quote.go `QuoteIdent(..., QuoteAuto)` 100% 镜像一致的方言自动引号函数：
 * - 空串 / 保留关键字 / 数字开头 / 含空格或特殊符号 / 违反方言大小写折叠规则 -> 自动加对应方言引号并转义；
 * - 普通合法标识符 -> 直接返回原名，不额外套冗余引号。
 */
export function quoteIdentifierAuto(name: string, info: QuoteDialectInfo): string {
  if (!name) return '';

  const fb = resolveFallbackStyle(info.driver);
  const quoteStyle = info.quoteStyle || fb.quoteStyle;
  const fold = info.unquotedFold || fb.unquotedFold;

  let needQuote = false;
  if (!SAFE_UNQUOTED_IDENT_RE.test(name)) {
    needQuote = true;
  } else {
    const upper = name.toUpperCase();
    if (info.reservedKeywords && info.reservedKeywords.length > 0) {
      // reserved_keywords 已按字典序/短列表提供，小数组直接查即可；高频场景可外层缓存 Set
      if (info.reservedKeywords.includes(upper)) {
        needQuote = true;
      }
    } else if (FALLBACK_RESERVED_KEYWORDS.has(upper)) {
      needQuote = true;
    }
  }

  if (!needQuote) {
    if (fold === 'upper' && name !== name.toUpperCase()) {
      needQuote = true;
    } else if (fold === 'lower' && name !== name.toLowerCase()) {
      needQuote = true;
    }
  }

  if (!needQuote) {
    return name;
  }

  if (quoteStyle === 'backtick') {
    return `\`${name.replace(/`/g, '``')}\``;
  }
  if (quoteStyle === 'bracket') {
    return `[${name.replace(/\]/g, ']]')}]`;
  }
  return `"${name.replace(/"/g, '""')}"`;
}

/** 将左侧树拖拽的对象按目标编辑器上下文与方言规则格式化为待插入的 SQL 标识符 */
export function formatDraggedObjectForEditor(
  payload: TreeObjectDragPayload,
  target: {
    info: QuoteDialectInfo;
    database?: string;
    schema?: string;
    shiftKey?: boolean;
  },
): string {
  const q = (ident: string) => quoteIdentifierAuto(ident, target.info);
  const name = payload.name?.trim();
  if (!name) return '';

  if (payload.kind === 'database' || payload.kind === 'schema') {
    return q(name);
  }

  if (payload.kind === 'column') {
    if (target.shiftKey && payload.table) {
      return `${q(payload.table)}.${q(name)}`;
    }
    return q(name);
  }

  // 表 / 视图 / 物化视图 / 函数 / 存储过程 / 触发器
  const targetSchema = (target.schema ?? '').trim();
  const payloadSchema = (payload.schema ?? '').trim();
  const targetDB = (target.database ?? '').trim();
  const payloadDB = (payload.database ?? '').trim();
  const supportsSchema = target.info.supportsSchema ?? resolveFallbackStyle(target.info.driver).supportsSchema;

  if (supportsSchema && payloadSchema) {
    const sameSchema =
      targetSchema !== ''
        ? payloadSchema.toLowerCase() === targetSchema.toLowerCase()
        : payloadSchema.toLowerCase() === 'public' || payloadSchema.toLowerCase() === 'dbo';
    if (target.shiftKey || !sameSchema) {
      return `${q(payloadSchema)}.${q(name)}`;
    }
    return q(name);
  }

  if (!supportsSchema && payloadDB && payloadDB !== 'main') {
    const sameDB = !targetDB || payloadDB.toLowerCase() === targetDB.toLowerCase();
    if (target.shiftKey || !sameDB) {
      return `${q(payloadDB)}.${q(name)}`;
    }
  }

  return q(name);
}

/** 序列化树对象到 DataTransfer（同时写自定义结构化载荷与 text/plain 兜底） */
export function setTreeObjectDragData(
  dt: DataTransfer,
  payload: TreeObjectDragPayload,
  dialectSpec?: DialectSpec | null,
): void {
  dt.effectAllowed = 'copy';
  dt.setData(DBSTUDIO_DRAG_MIME, JSON.stringify(payload));
  const fallbackText = quoteIdentifierAuto(
    payload.name,
    resolveQuoteDialectInfo(payload.driver, null, dialectSpec),
  );
  dt.setData('text/plain', fallbackText);
}

/** 从 DataTransfer 解析树对象拖拽载荷 */
export function parseTreeObjectDragData(dt: DataTransfer | null): TreeObjectDragPayload | null {
  if (!dt) return null;
  const raw = dt.getData(DBSTUDIO_DRAG_MIME);
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as TreeObjectDragPayload;
    if (parsed && typeof parsed.name === 'string' && typeof parsed.kind === 'string') {
      return parsed;
    }
  } catch {
    // 忽略非法载荷
  }
  return null;
}
