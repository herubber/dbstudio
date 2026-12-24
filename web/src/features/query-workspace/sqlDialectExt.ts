import {
  sql,
  MySQL,
  PostgreSQL,
  MSSQL,
  SQLite,
  StandardSQL,
  SQLDialect,
} from '@codemirror/lang-sql';
import { HighlightStyle, syntaxHighlighting } from '@codemirror/language';
import { EditorView } from '@codemirror/view';
import { tags as t } from '@lezer/highlight';
import type { Extension } from '@codemirror/state';
import type { ThemeMode } from '@/entities/workbench/store';
import type { EditorContextSnapshot, EvaluatedDialectPack } from './dialectKnowledge';

/** 将 47 种 DBStudio 方言映射至最贴合的 CodeMirror 6 SQL 词法方言（兜底用） */
export function resolveCodeMirrorDialect(driver: string): SQLDialect {
  const d = (driver || '').toLowerCase();
  if (
    d.includes('mysql') ||
    d === 'mariadb' ||
    d === 'tidb' ||
    d === 'doris' ||
    d === 'starrocks' ||
    d === 'selectdb' ||
    d === 'clickhouse' ||
    d === 'gbase8a'
  ) {
    return MySQL;
  }
  if (
    d.includes('postgres') ||
    d.includes('kingbase') ||
    d.includes('gauss') ||
    d === 'mogdb' ||
    d === 'vastbase' ||
    d === 'highgo' ||
    d === 'uxdb' ||
    d === 'antdb' ||
    d === 'ivorysql' ||
    d === 'polardb-pg' ||
    d === 'tdsql-pg' ||
    d === 'gbase8c'
  ) {
    return PostgreSQL;
  }
  if (d === 'sqlserver' || d === 'sybase' || d === 'azure-sql') {
    return MSSQL;
  }
  if (d === 'sqlite' || d === 'duckdb') {
    return SQLite;
  }
  return StandardSQL;
}

/** 缓存动态构建的精确方言对象，避免重复解析大词表 */
const dynamicDialectCache = new Map<string, SQLDialect>();

/**
 * 基于真实方言知识包 + 活体自省关键字，0ms 动态构建 CodeMirror 6 精准词法方言：
 * 47 种数据库（含达梦/金仓/openGauss/Doris/ClickHouse/Oracle/T-SQL）各享专属关键字、类型与函数高亮。
 */
export function buildDynamicSqlDialect(
  driver: string,
  pack?: EvaluatedDialectPack | null,
  editorCtx?: EditorContextSnapshot | null,
): SQLDialect {
  if (!pack) {
    return resolveCodeMirrorDialect(driver);
  }
  const liveKwCount = editorCtx?.live_keywords?.length ?? 0;
  const liveFnCount = editorCtx?.live_functions?.length ?? 0;
  const cacheKey = `${pack.pack_key}|${pack.etag}|${liveKwCount}|${liveFnCount}`;
  const cached = dynamicDialectCache.get(cacheKey);
  if (cached) return cached;

  const kwSet = new Set<string>();
  for (const kw of pack.keywords) kwSet.add(kw.toLowerCase());
  for (const kw of editorCtx?.live_keywords ?? []) kwSet.add(kw.toLowerCase());

  const typeSet = new Set<string>();
  for (const dt of pack.data_types) typeSet.add(dt.toLowerCase());

  const builtinSet = new Set<string>();
  for (const fn of pack.functions) {
    if (!fn.is_deprecated_or_unsupported) {
      builtinSet.add(fn.name.toLowerCase());
    }
  }
  for (const lf of editorCtx?.live_functions ?? []) {
    builtinSet.add(lf.name.toLowerCase());
  }

  let identifierQuotes = '"';
  if (pack.quote_style === 'backtick') identifierQuotes = '`';
  else if (pack.quote_style === 'bracket') identifierQuotes = '[]';

  const dLower = driver.toLowerCase();
  const isMySQLFamily = pack.quote_style === 'backtick' || dLower.includes('mysql') || dLower === 'mariadb';
  const isPGFamily = pack.pack_key === 'postgres' || pack.pack_key === 'kingbase' || pack.pack_key === 'opengauss' || pack.pack_key === 'gaussdb';

  const customDialect = SQLDialect.define({
    keywords: Array.from(kwSet).join(' '),
    types: Array.from(typeSet).join(' '),
    builtin: Array.from(builtinSet).join(' '),
    identifierQuotes,
    hashComments: isMySQLFamily,
    slashComments: true,
    backslashEscapes: isMySQLFamily,
    doubleDollarQuotedStrings: isPGFamily,
    operatorChars: '*+-%<>!=&|~^/:@',
  });

  if (dynamicDialectCache.size > 32) {
    dynamicDialectCache.clear();
  }
  dynamicDialectCache.set(cacheKey, customDialect);
  return customDialect;
}

const darkHighlight = HighlightStyle.define([
  { tag: [t.keyword, t.controlKeyword, t.operatorKeyword], color: '#ff7b72', fontWeight: '600' },
  { tag: [t.string, t.special(t.string)], color: '#a5d6ff' },
  { tag: [t.number, t.bool, t.null], color: '#79c0ff' },
  { tag: [t.comment, t.lineComment, t.blockComment], color: '#7d8590', fontStyle: 'italic' },
  { tag: [t.function(t.variableName), t.standard(t.name)], color: '#d2a8ff' },
  { tag: [t.typeName, t.className], color: '#ffa657' },
  { tag: [t.operator, t.punctuation], color: '#c9d1d9' },
  { tag: [t.variableName, t.propertyName], color: '#e6edf3' },
]);

const lightHighlight = HighlightStyle.define([
  { tag: [t.keyword, t.controlKeyword, t.operatorKeyword], color: '#cf222e', fontWeight: '600' },
  { tag: [t.string, t.special(t.string)], color: '#0a3069' },
  { tag: [t.number, t.bool, t.null], color: '#0550ae' },
  { tag: [t.comment, t.lineComment, t.blockComment], color: '#6e7781', fontStyle: 'italic' },
  { tag: [t.function(t.variableName), t.standard(t.name)], color: '#8250df' },
  { tag: [t.typeName, t.className], color: '#953800' },
  { tag: [t.operator, t.punctuation], color: '#24292f' },
  { tag: [t.variableName, t.propertyName], color: '#1f2328' },
]);

/** 构造与 CSS Design Tokens 联动的 CodeMirror 6 暗/浅主题扩展（含富文本卡片、签名浮窗与版本置灰样式） */
export function buildEditorTheme(mode: ThemeMode): Extension {
  const isDark = mode === 'dark';
  const base = EditorView.theme(
    {
      '&': {
        backgroundColor: 'var(--bg-canvas)',
        color: 'var(--text-primary)',
        height: '100%',
      },
      '.cm-content': {
        caretColor: 'var(--accent-primary)',
        padding: '8px 0',
      },
      '.cm-cursor, .cm-dropCursor': {
        borderLeftColor: 'var(--accent-primary)',
        borderLeftWidth: '2px',
      },
      '&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection': {
        backgroundColor: isDark ? 'rgba(59, 130, 246, 0.32)' : 'rgba(37, 99, 235, 0.2)',
      },
      '.cm-gutters': {
        backgroundColor: 'var(--bg-surface)',
        color: 'var(--text-muted)',
        borderRight: '1px solid var(--border-subtle)',
        userSelect: 'none',
      },
      '.cm-activeLineGutter': {
        backgroundColor: 'var(--bg-elevated)',
        color: 'var(--text-primary)',
      },
      '.cm-activeLine': {
        backgroundColor: isDark ? 'rgba(255, 255, 255, 0.035)' : 'rgba(15, 23, 42, 0.035)',
      },
      '.cm-tooltip': {
        backgroundColor: 'var(--bg-surface)',
        border: '1px solid var(--border-strong)',
        borderRadius: '8px',
        boxShadow: isDark ? '0 14px 36px rgba(0,0,0,0.52)' : '0 12px 28px rgba(15,23,42,0.18)',
        color: 'var(--text-primary)',
      },
      '.cm-tooltip-autocomplete > ul': {
        maxHeight: '260px',
      },
      '.cm-tooltip-autocomplete > ul > li': {
        padding: '4px 10px',
        fontSize: '12px',
        display: 'flex',
        alignItems: 'center',
        gap: '6px',
      },
      '.cm-tooltip-autocomplete > ul > li[aria-selected]': {
        backgroundColor: 'var(--bg-active)',
        color: 'var(--text-primary)',
      },
      // 智能提示左侧语义矢量图标（统一暗/浅双主题与对象树色彩体系）
      '.cm-db-completion-icon': {
        width: '18px',
        height: '18px',
        borderRadius: '4px',
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        flexShrink: '0',
      },
      '.cm-db-completion-icon svg': {
        display: 'block',
      },
      '.cm-db-icon-pk': {
        color: isDark ? '#fbbf24' : '#d97706',
        backgroundColor: isDark ? 'rgba(245, 158, 11, 0.16)' : 'rgba(217, 119, 6, 0.13)',
      },
      '.cm-db-icon-column': {
        color: isDark ? '#38bdf8' : '#0284c7',
        backgroundColor: isDark ? 'rgba(56, 189, 248, 0.14)' : 'rgba(2, 132, 199, 0.12)',
      },
      '.cm-db-icon-table': {
        color: isDark ? '#60a5fa' : '#2563eb',
        backgroundColor: isDark ? 'rgba(59, 130, 246, 0.16)' : 'rgba(37, 99, 235, 0.12)',
      },
      '.cm-db-icon-view': {
        color: isDark ? '#34d399' : '#059669',
        backgroundColor: isDark ? 'rgba(16, 185, 129, 0.15)' : 'rgba(5, 150, 105, 0.12)',
      },
      '.cm-db-icon-schema': {
        color: isDark ? '#f59e0b' : '#b45309',
        backgroundColor: isDark ? 'rgba(245, 158, 11, 0.15)' : 'rgba(180, 83, 9, 0.12)',
      },
      '.cm-db-icon-function': {
        color: isDark ? '#c084fc' : '#7c3aed',
        backgroundColor: isDark ? 'rgba(168, 85, 247, 0.16)' : 'rgba(124, 58, 237, 0.12)',
      },
      '.cm-db-icon-routine': {
        color: isDark ? '#fb923c' : '#ea580c',
        backgroundColor: isDark ? 'rgba(249, 115, 22, 0.16)' : 'rgba(234, 88, 12, 0.12)',
      },
      '.cm-db-icon-keyword': {
        color: isDark ? '#f87171' : '#dc2626',
        backgroundColor: isDark ? 'rgba(239, 68, 68, 0.15)' : 'rgba(220, 38, 38, 0.11)',
      },
      '.cm-db-icon-type': {
        color: isDark ? '#fdba74' : '#c2410c',
        backgroundColor: isDark ? 'rgba(251, 146, 60, 0.15)' : 'rgba(194, 65, 12, 0.12)',
      },
      '.cm-db-icon-snippet': {
        color: isDark ? '#2dd4bf' : '#0d9488',
        backgroundColor: isDark ? 'rgba(45, 212, 191, 0.15)' : 'rgba(13, 148, 136, 0.12)',
      },
      '.cm-db-icon-text': {
        color: isDark ? '#94a3b8' : '#64748b',
        backgroundColor: isDark ? 'rgba(148, 163, 184, 0.14)' : 'rgba(100, 116, 139, 0.12)',
      },
      '.cm-completionDetail': {
        color: 'var(--text-secondary)',
        fontStyle: 'normal',
        marginLeft: 'auto',
        paddingLeft: '12px',
        fontSize: '11px',
        maxWidth: '240px',
        overflow: 'hidden',
        textOverflow: 'ellipsis',
        whiteSpace: 'nowrap',
      },
      // 低版本不支持或已弃用函数的沉底置灰视觉标注
      '.cm-completion-deprecated .cm-completionLabel': {
        textDecoration: 'line-through',
        opacity: '0.58',
      },
      '.cm-completion-deprecated .cm-db-completion-icon': {
        opacity: '0.5',
      },
      '.cm-completion-ver-badge': {
        fontSize: '10px',
        padding: '0 5px',
        borderRadius: '4px',
        backgroundColor: isDark ? 'rgba(245, 158, 11, 0.16)' : 'rgba(217, 119, 6, 0.14)',
        color: isDark ? '#fbbf24' : '#b45309',
        border: `1px solid ${isDark ? 'rgba(245, 158, 11, 0.35)' : 'rgba(217, 119, 6, 0.35)'}`,
        whiteSpace: 'nowrap',
      },
      '.cm-completionInfo': {
        padding: '0 !important',
        maxWidth: '400px',
        minWidth: '260px',
        maxHeight: '340px',
        overflowY: 'auto',
      },
      // 富文本函数/对象文档卡片（Hover + 补全侧边栏共用）
      '.db-doc-card': {
        padding: '10px 12px',
        fontSize: '12px',
        lineHeight: '1.5',
        color: 'var(--text-primary)',
        maxWidth: '420px',
      },
      '.db-doc-card-header': {
        display: 'flex',
        alignItems: 'baseline',
        justifyContent: 'space-between',
        gap: '8px',
        marginBottom: '6px',
      },
      '.db-doc-card-title': {
        fontWeight: '700',
        fontSize: '13px',
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
        color: isDark ? '#d2a8ff' : '#6d28d9',
      },
      '.db-doc-card-sub': {
        fontSize: '11px',
        color: 'var(--text-muted)',
      },
      '.db-doc-card-version-warn': {
        fontSize: '11px',
        padding: '3px 7px',
        borderRadius: '5px',
        marginBottom: '6px',
        backgroundColor: isDark ? 'rgba(245, 158, 11, 0.14)' : 'rgba(245, 158, 11, 0.12)',
        color: isDark ? '#fbbf24' : '#b45309',
        border: `1px solid ${isDark ? 'rgba(245, 158, 11, 0.35)' : 'rgba(217, 119, 6, 0.3)'}`,
      },
      '.db-doc-card-version-info': {
        fontSize: '11px',
        color: 'var(--text-secondary)',
        marginBottom: '6px',
      },
      '.db-doc-card-sig': {
        margin: '0 0 6px 0',
        padding: '5px 8px',
        borderRadius: '5px',
        backgroundColor: isDark ? 'rgba(255,255,255,0.05)' : 'rgba(15,23,42,0.05)',
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
        fontSize: '11.5px',
        whiteSpace: 'pre-wrap',
        wordBreak: 'break-word',
        color: isDark ? '#79c0ff' : '#0550ae',
      },
      '.db-doc-card-badges': {
        display: 'flex',
        flexWrap: 'wrap',
        gap: '4px',
        marginBottom: '6px',
      },
      '.db-doc-card-badge': {
        fontSize: '10px',
        padding: '1px 6px',
        borderRadius: '999px',
        backgroundColor: isDark ? 'rgba(59,130,246,0.16)' : 'rgba(37,99,235,0.1)',
        color: isDark ? '#93c5fd' : '#1d4ed8',
        fontWeight: '600',
      },
      '.db-doc-card-summary': {
        color: 'var(--text-primary)',
        marginBottom: '6px',
      },
      '.db-doc-card-section': {
        marginTop: '6px',
        paddingTop: '6px',
        borderTop: '1px solid var(--border-subtle)',
      },
      '.db-doc-card-label': {
        fontSize: '10.5px',
        fontWeight: '600',
        color: 'var(--text-muted)',
        marginBottom: '4px',
        textTransform: 'uppercase',
      },
      '.db-doc-card-params': {
        display: 'flex',
        flexDirection: 'column',
        gap: '3px',
      },
      '.db-doc-card-param-row': {
        display: 'flex',
        alignItems: 'baseline',
        gap: '6px',
        fontSize: '11.5px',
      },
      '.db-doc-card-param-name': {
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
        color: isDark ? '#ffa657' : '#953800',
        fontWeight: '600',
        flexShrink: '0',
      },
      '.db-doc-card-param-desc': {
        color: 'var(--text-secondary)',
      },
      '.db-doc-card-detail-line': {
        fontSize: '11.5px',
        color: 'var(--text-secondary)',
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
        lineHeight: '1.45',
      },
      '.db-doc-card-example': {
        margin: '0',
        padding: '5px 8px',
        borderRadius: '5px',
        backgroundColor: isDark ? 'rgba(16, 185, 129, 0.08)' : 'rgba(16, 185, 129, 0.08)',
        color: isDark ? '#a7f3d0' : '#065f46',
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
        fontSize: '11px',
        whiteSpace: 'pre-wrap',
        wordBreak: 'break-word',
      },
      '.db-doc-card-pitfall': {
        marginTop: '7px',
        padding: '5px 8px',
        borderRadius: '5px',
        fontSize: '11.5px',
        backgroundColor: isDark ? 'rgba(239, 68, 68, 0.12)' : 'rgba(220, 38, 38, 0.08)',
        color: isDark ? '#fca5a5' : '#b91c1c',
        border: `1px solid ${isDark ? 'rgba(239, 68, 68, 0.3)' : 'rgba(220, 38, 38, 0.25)'}`,
      },
      // SignatureHelp 实时参数浮窗
      '.db-sig-tooltip': {
        padding: '7px 10px',
        maxWidth: '480px',
        fontSize: '12px',
        lineHeight: '1.45',
      },
      '.db-sig-line': {
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, monospace',
        fontSize: '12px',
        whiteSpace: 'pre-wrap',
        wordBreak: 'break-word',
      },
      '.db-sig-active-param': {
        color: isDark ? '#fde047' : '#b45309',
        backgroundColor: isDark ? 'rgba(250, 204, 21, 0.16)' : 'rgba(245, 158, 11, 0.16)',
        fontWeight: '700',
        padding: '0 3px',
        borderRadius: '3px',
      },
      '.db-sig-param-doc': {
        marginTop: '4px',
        fontSize: '11.5px',
        color: 'var(--text-secondary)',
      },
      // Lint 诊断面板与动作按钮
      '.cm-diagnostic': {
        padding: '6px 10px',
        fontSize: '12px',
      },
      '.cm-diagnosticAction': {
        backgroundColor: 'var(--accent-primary)',
        color: '#ffffff',
        border: 'none',
        borderRadius: '4px',
        padding: '2px 8px',
        marginLeft: '8px',
        cursor: 'pointer',
        fontSize: '11px',
      },
      '.cm-panels': {
        backgroundColor: 'var(--bg-surface)',
        color: 'var(--text-primary)',
        borderColor: 'var(--border-subtle)',
      },
    },
    { dark: isDark },
  );

  return [base, syntaxHighlighting(isDark ? darkHighlight : lightHighlight)];
}

export function buildSqlLanguageExtension(
  driver: string,
  pack?: EvaluatedDialectPack | null,
  editorCtx?: EditorContextSnapshot | null,
): Extension {
  return sql({
    dialect: buildDynamicSqlDialect(driver, pack, editorCtx),
    upperCaseKeywords: true,
  });
}
