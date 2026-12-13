import type { CompareColumnMeta, DialectQuoteMeta } from '@/shared/api/types';

/** 常见 SQL 保留字（用于自动加引号判定与 WHERE 词法分析避开关键字） */
const COMMON_SQL_KEYWORDS = new Set([
  'select', 'from', 'where', 'and', 'or', 'not', 'in', 'is', 'null', 'like', 'ilike',
  'between', 'exists', 'case', 'when', 'then', 'else', 'end', 'true', 'false', 'as',
  'order', 'by', 'group', 'having', 'limit', 'offset', 'asc', 'desc', 'distinct',
  'key', 'section', 'user', 'group', 'table', 'index', 'status', 'type', 'level',
  'date', 'time', 'timestamp', 'year', 'month', 'day', 'value', 'values', 'default',
  'cast', 'coalesce', 'now', 'current_timestamp', 'current_date', 'getdate', 'sysdate',
  'dateadd', 'datediff', 'interval', 'extract', 'lower', 'upper', 'trim', 'length',
]);

/** 严格按后端 dialect.Spec 规则决定是否需要给标识符加方言引号 */
export function needsDialectQuoting(name: string, meta?: DialectQuoteMeta): boolean {
  if (!name) return false;
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return true;
  if (COMMON_SQL_KEYWORDS.has(name.toLowerCase())) return true;
  const fold = meta?.unquoted_fold ?? 'preserve';
  if (fold === 'lower' && name !== name.toLowerCase()) return true;
  if (fold === 'upper' && name !== name.toUpperCase()) return true;
  return false;
}

/** 按指定方言引号风格包裹标识符（PG/Kingbase/Oracle 用 ""，MSSQL 用 []，MySQL 用 ``） */
export function quoteIdentForDialect(
  name: string,
  meta?: DialectQuoteMeta,
  forceAlways = false,
): string {
  if (!name) return '';
  if (!forceAlways && !needsDialectQuoting(name, meta)) {
    return name;
  }
  const style = meta?.quote_style ?? 'double_quote';
  if (style === 'backtick') {
    return `\`${name.replace(/`/g, '``')}\``;
  }
  if (style === 'bracket') {
    return `[${name.replace(/\]/g, ']]')}]`;
  }
  return `"${name.replace(/"/g, '""')}"`;
}

export interface UnquotedIdentIssue {
  raw: string;
  canonical: string;
  quoted: string;
  start: number;
  end: number;
}

/**
 * 扫描 WHERE 表达式中未加引号但实际需要引号保护的列名（尤其 PG/Kingbase 混合大小写列、Oracle 小写列）。
 * 词法安全：自动跳过单引号字符串字面量、{{...}} 占位符与已被双引号/反引号/方括号包裹的标识符。
 */
export function detectUnquotedMixedCaseColumns(
  expr: string,
  columns: CompareColumnMeta[],
  meta?: DialectQuoteMeta,
  side: 'source' | 'target' = 'source',
): UnquotedIdentIssue[] {
  if (!expr.trim() || columns.length === 0) return [];
  const fold = meta?.unquoted_fold ?? 'preserve';
  if (fold === 'preserve') return [];

  const colByLower = new Map<string, string>();
  for (const c of columns) {
    const actualName =
      side === 'source' ? c.source_name || c.name : c.target_name || c.name;
    if (!actualName) continue;
    // 仅检测在当前方言下裸写会被错误大小写折叠的列
    const needsFoldProtection =
      (fold === 'lower' && actualName !== actualName.toLowerCase()) ||
      (fold === 'upper' && actualName !== actualName.toUpperCase());
    if (needsFoldProtection) {
      colByLower.set(actualName.toLowerCase(), actualName);
    }
  }
  if (colByLower.size === 0) return [];

  const issues: UnquotedIdentIssue[] = [];
  let i = 0;
  const n = expr.length;
  while (i < n) {
    const ch = expr[i]!;
    // 跳过单引号字符串字面量 '...'
    if (ch === "'") {
      i++;
      while (i < n) {
        if (expr[i] === "'" && expr[i + 1] === "'") {
          i += 2;
        } else if (expr[i] === "'") {
          i++;
          break;
        } else {
          i++;
        }
      }
      continue;
    }
    // 跳过已加引号的标识符 "..." / `...` / [...]
    if (ch === '"' || ch === '`') {
      const close = ch;
      i++;
      while (i < n) {
        if (expr[i] === close && expr[i + 1] === close) {
          i += 2;
        } else if (expr[i] === close) {
          i++;
          break;
        } else {
          i++;
        }
      }
      continue;
    }
    if (ch === '[') {
      i++;
      while (i < n && expr[i] !== ']') i++;
      if (i < n) i++;
      continue;
    }
    // 跳过 {{since}} / {{last_sync_at}} 占位符
    if (ch === '{' && expr[i + 1] === '{') {
      const end = expr.indexOf('}}', i + 2);
      i = end >= 0 ? end + 2 : n;
      continue;
    }
    // 扫描裸标识符
    if (/[A-Za-z_]/.test(ch)) {
      const start = i;
      i++;
      while (i < n && /[A-Za-z0-9_]/.test(expr[i]!)) i++;
      const word = expr.slice(start, i);
      // 后面紧跟 '(' 说明是函数调用（如 COALESCE(...)），不视为列名
      let look = i;
      while (look < n && expr[look] === ' ') look++;
      if (expr[look] === '(') continue;

      const canonical = colByLower.get(word.toLowerCase());
      if (canonical) {
        issues.push({
          raw: word,
          canonical,
          quoted: quoteIdentForDialect(canonical, meta, true),
          start,
          end: i,
        });
      }
      continue;
    }
    i++;
  }
  return issues;
}

/** 一键为 WHERE 中未加引号的混合大小写列名自动补齐目标方言引号 */
export function autoQuoteWhereColumns(
  expr: string,
  columns: CompareColumnMeta[],
  meta?: DialectQuoteMeta,
  side: 'source' | 'target' = 'source',
): string {
  const issues = detectUnquotedMixedCaseColumns(expr, columns, meta, side);
  if (issues.length === 0) return expr;
  let result = '';
  let cursor = 0;
  for (const iss of issues) {
    result += expr.slice(cursor, iss.start) + iss.quoted;
    cursor = iss.end;
  }
  result += expr.slice(cursor);
  return result;
}

/**
 * 从 WHERE 条件片段中提取被引用的已知列名（用于批量写入 WHERE 时智能跳过不含对应字段的表）。
 * 仅提取与全局已知列集合匹配的标识符（跳过字符串字面量、占位符与 SQL 保留字）。
 */
export function extractReferencedColumnsFromWhere(
  expr: string,
  knownColumnsLower: Set<string>,
): string[] {
  if (!expr.trim() || knownColumnsLower.size === 0) return [];
  const found = new Set<string>();
  let i = 0;
  const n = expr.length;
  while (i < n) {
    const ch = expr[i]!;
    if (ch === "'") {
      i++;
      while (i < n) {
        if (expr[i] === "'" && expr[i + 1] === "'") i += 2;
        else if (expr[i] === "'") {
          i++;
          break;
        } else i++;
      }
      continue;
    }
    if (ch === '{' && expr[i + 1] === '{') {
      const end = expr.indexOf('}}', i + 2);
      i = end >= 0 ? end + 2 : n;
      continue;
    }
    if (ch === '"' || ch === '`' || ch === '[') {
      const close = ch === '[' ? ']' : ch;
      const start = i + 1;
      i++;
      while (i < n && expr[i] !== close) i++;
      const ident = expr.slice(start, i).trim();
      if (i < n) i++;
      const low = ident.toLowerCase();
      if (low && knownColumnsLower.has(low)) found.add(low);
      continue;
    }
    if (/[A-Za-z_]/.test(ch)) {
      const start = i;
      i++;
      while (i < n && /[A-Za-z0-9_]/.test(expr[i]!)) i++;
      const word = expr.slice(start, i);
      let look = i;
      while (look < n && expr[look] === ' ') look++;
      if (expr[look] === '(') continue;
      const low = word.toLowerCase();
      if (!COMMON_SQL_KEYWORDS.has(low) && knownColumnsLower.has(low)) {
        found.add(low);
      }
      continue;
    }
    i++;
  }
  return Array.from(found);
}

/** 计算简单编辑距离并返回最相近的候选列名（用于手动输入/导入纠错建议） */
export function closestColumnSuggestion(input: string, candidates: string[]): string | null {
  const needle = input.trim().toLowerCase();
  if (!needle || candidates.length === 0) return null;
  const maxDist = needle.length <= 3 ? 1 : needle.length <= 5 ? 2 : 3;
  let best: string | null = null;
  let bestDist = maxDist + 1;
  for (const c of candidates) {
    const cl = c.toLowerCase();
    if (cl === needle) return c;
    const d = levenshtein(needle, cl);
    if (d < bestDist) {
      bestDist = d;
      best = c;
    }
  }
  return bestDist <= maxDist ? best : null;
}

function levenshtein(a: string, b: string): number {
  const m = a.length;
  const n = b.length;
  if (m === 0) return n;
  if (n === 0) return m;
  let prev = new Array<number>(n + 1);
  let curr = new Array<number>(n + 1);
  for (let j = 0; j <= n; j++) prev[j] = j;
  for (let i = 1; i <= m; i++) {
    curr[0] = i;
    for (let j = 1; j <= n; j++) {
      const cost = a[i - 1] === b[j - 1] ? 0 : 1;
      curr[j] = Math.min(prev[j]! + 1, curr[j - 1]! + 1, prev[j - 1]! + cost);
    }
    [prev, curr] = [curr, prev];
  }
  return prev[n]!;
}
