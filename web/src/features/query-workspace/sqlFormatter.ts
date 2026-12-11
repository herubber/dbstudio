const MAJOR_CLAUSES = new Set([
  'SELECT', 'FROM', 'WHERE', 'GROUP', 'ORDER', 'HAVING', 'LIMIT', 'OFFSET',
  'VALUES', 'SET', 'UNION', 'EXCEPT', 'INTERSECT', 'INSERT', 'UPDATE', 'DELETE',
  'LEFT', 'RIGHT', 'INNER', 'OUTER', 'CROSS', 'FULL', 'JOIN', 'ON', 'RETURNING',
]);

const SUB_CLAUSES = new Set(['AND', 'OR']);

const UPPER_KEYWORDS = new Set([
  ...MAJOR_CLAUSES, ...SUB_CLAUSES, 'BY', 'INTO', 'AS', 'DISTINCT', 'ALL', 'CASE',
  'WHEN', 'THEN', 'ELSE', 'END', 'IN', 'IS', 'NOT', 'NULL', 'LIKE', 'ILIKE',
  'BETWEEN', 'EXISTS', 'ASC', 'DESC', 'CREATE', 'TABLE', 'ALTER', 'DROP', 'INDEX',
  'PRIMARY', 'KEY', 'FOREIGN', 'REFERENCES', 'DEFAULT', 'CONSTRAINT', 'WITH',
  'BEGIN', 'COMMIT', 'ROLLBACK', 'TRUNCATE', 'VIEW', 'DATABASE', 'SCHEMA',
]);

interface Token {
  type: 'word' | 'string' | 'comment' | 'punct' | 'ws';
  text: string;
}

function tokenizeSQL(sql: string): Token[] {
  const tokens: Token[] = [];
  const n = sql.length;
  let i = 0;
  while (i < n) {
    const ch = sql[i]!;
    if (/\s/.test(ch)) {
      let j = i + 1;
      while (j < n && /\s/.test(sql[j]!)) j++;
      tokens.push({ type: 'ws', text: sql.slice(i, j) });
      i = j;
      continue;
    }
    if (ch === '-' && sql[i + 1] === '-') {
      let j = i + 2;
      while (j < n && sql[j] !== '\n') j++;
      tokens.push({ type: 'comment', text: sql.slice(i, j) });
      i = j;
      continue;
    }
    if (ch === '/' && sql[i + 1] === '*') {
      let j = i + 2;
      while (j + 1 < n && !(sql[j] === '*' && sql[j + 1] === '/')) j++;
      j = Math.min(n, j + 2);
      tokens.push({ type: 'comment', text: sql.slice(i, j) });
      i = j;
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') {
      const q = ch;
      let j = i + 1;
      while (j < n) {
        if (sql[j] === '\\' && q === "'") {
          j += 2;
          continue;
        }
        if (sql[j] === q) {
          if (sql[j + 1] === q) {
            j += 2;
            continue;
          }
          j++;
          break;
        }
        j++;
      }
      tokens.push({ type: 'string', text: sql.slice(i, j) });
      i = j;
      continue;
    }
    if (/[A-Za-z0-9_$\u4e00-\u9fa5]/.test(ch)) {
      let j = i + 1;
      while (j < n && /[A-Za-z0-9_$\u4e00-\u9fa5]/.test(sql[j]!)) j++;
      tokens.push({ type: 'word', text: sql.slice(i, j) });
      i = j;
      continue;
    }
    tokens.push({ type: 'punct', text: ch });
    i++;
  }
  return tokens;
}

/**
 * 纯前端离线轻量 SQL 格式化美化器（零外部依赖、亚毫秒执行）：
 * - 完整保留单/双引号标识符、字符串字面量、注释与 :param 占位符；
 * - 标准化 SQL 关键字大写，并将核心子句、AND/OR 与括号子查询按 2 空格清晰排版。
 */
export function formatSQLText(raw: string): string {
  if (!raw.trim()) return raw;
  const tokens = tokenizeSQL(raw).filter((t) => t.type !== 'ws');
  const out: string[] = [];
  let indent = 0;
  let needSpace = false;

  const pad = () => '  '.repeat(Math.max(0, indent));
  const newline = (extraIndent = 0) => {
    out.push('\n' + '  '.repeat(Math.max(0, indent + extraIndent)));
    needSpace = false;
  };

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i]!;
    const prev = i > 0 ? tokens[i - 1] : null;
    const next = i + 1 < tokens.length ? tokens[i + 1] : null;

    if (tok.type === 'comment') {
      if (out.length > 0 && !out[out.length - 1]!.endsWith('\n')) newline();
      out.push(tok.text);
      newline();
      continue;
    }

    if (tok.type === 'punct') {
      if (tok.text === ';') {
        out.push(';');
        if (next) {
          out.push('\n\n' + pad());
        }
        needSpace = false;
        continue;
      }
      if (tok.text === ',') {
        out.push(', ');
        needSpace = false;
        continue;
      }
      if (tok.text === '(') {
        if (needSpace && prev?.type === 'word' && UPPER_KEYWORDS.has(prev.text.toUpperCase())) {
          out.push(' ');
        }
        out.push('(');
        if (next?.type === 'word' && next.text.toUpperCase() === 'SELECT') {
          indent++;
          newline();
        }
        needSpace = false;
        continue;
      }
      if (tok.text === ')') {
        if (indent > 0 && out.some((s) => s.includes('SELECT'))) {
          indent = Math.max(0, indent - 1);
        }
        out.push(')');
        needSpace = true;
        continue;
      }
      if (tok.text === '.' || tok.text === ':') {
        out.push(tok.text);
        needSpace = false;
        continue;
      }
      if (needSpace) out.push(' ');
      out.push(tok.text);
      needSpace = true;
      continue;
    }

    if (tok.type === 'word') {
      const upper = tok.text.toUpperCase();
      const prevUpper = prev?.type === 'word' ? prev.text.toUpperCase() : '';
      const isCompoundJoinSecond =
        upper === 'JOIN' && (prevUpper === 'LEFT' || prevUpper === 'RIGHT' || prevUpper === 'INNER' || prevUpper === 'OUTER' || prevUpper === 'CROSS' || prevUpper === 'FULL');
      const isOuterAfterDir = upper === 'OUTER' && (prevUpper === 'LEFT' || prevUpper === 'RIGHT' || prevUpper === 'FULL');

      if (MAJOR_CLAUSES.has(upper) && !isCompoundJoinSecond && !isOuterAfterDir && out.length > 0 && prev?.text !== '(') {
        newline();
      } else if (SUB_CLAUSES.has(upper) && out.length > 0) {
        newline(1);
      } else if (needSpace && prev?.text !== '.' && prev?.text !== ':') {
        out.push(' ');
      }

      out.push(UPPER_KEYWORDS.has(upper) && prev?.text !== '.' && prev?.text !== ':' ? upper : tok.text);
      needSpace = true;
      continue;
    }

    // string
    if (needSpace && prev?.text !== '.') out.push(' ');
    out.push(tok.text);
    needSpace = true;
  }

  return out.join('').trim();
}
