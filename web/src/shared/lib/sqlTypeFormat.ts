/** 智能简写 PG/Kingbase/ANSI 等冗长类型名（悬停仍保留原始完整数据库类型名） */
export function formatCompactDataType(rawType: string): string {
  const s = (rawType || '').trim();
  if (!s) return '';
  return s
    .replace(/^character\s+varying\b/i, 'varchar')
    .replace(/^character\b/i, 'char')
    .replace(/^timestamp(\s*\(\d+\))?\s+without\s+time\s+zone\b/i, (_m, prec) => `timestamp${prec ?? ''}`)
    .replace(/^timestamp(\s*\(\d+\))?\s+with\s+time\s+zone\b/i, (_m, prec) => `timestamptz${prec ?? ''}`)
    .replace(/^time(\s*\(\d+\))?\s+without\s+time\s+zone\b/i, (_m, prec) => `time${prec ?? ''}`)
    .replace(/^time(\s*\(\d+\))?\s+with\s+time\s+zone\b/i, (_m, prec) => `timetz${prec ?? ''}`)
    .replace(/^double\s+precision\b/i, 'double');
}
