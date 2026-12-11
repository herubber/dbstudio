import { sql, MySQL, PostgreSQL, MSSQL, SQLite, StandardSQL, type SQLDialect } from '@codemirror/lang-sql';
import { HighlightStyle, syntaxHighlighting } from '@codemirror/language';
import { EditorView } from '@codemirror/view';
import { tags as t } from '@lezer/highlight';
import type { Extension } from '@codemirror/state';
import type { ThemeMode } from '@/entities/workbench/store';

/** 将 47 种 DBStudio 方言映射至最贴合的 CodeMirror 6 SQL 词法方言 */
export function resolveCodeMirrorDialect(driver: string): SQLDialect {
  const d = (driver || '').toLowerCase();
  if (
    d.includes('mysql') ||
    d === 'mariadb' ||
    d === 'tidb' ||
    d === 'doris' ||
    d === 'starrocks' ||
    d === 'clickhouse' ||
    d === 'polardb-mysql' ||
    d === 'tdsql-mysql' ||
    d === 'gbase8a'
  ) {
    return MySQL;
  }
  if (
    d.includes('postgres') ||
    d.includes('kingbase') ||
    d.includes('gauss') ||
    d === 'greenplum' ||
    d === 'cockroachdb' ||
    d === 'highgo' ||
    d === 'vastbase' ||
    d === 'uxdb' ||
    d === 'polardb-pg' ||
    d === 'tdsql-pg'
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

/** 构造与 CSS Design Tokens 联动的 CodeMirror 6 暗/浅主题扩展（100% 本地样式） */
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
        borderRadius: '6px',
        boxShadow: '0 10px 28px rgba(0,0,0,0.3)',
        color: 'var(--text-primary)',
      },
      '.cm-tooltip-autocomplete > ul > li': {
        padding: '3px 8px',
        fontSize: '12px',
      },
      '.cm-tooltip-autocomplete > ul > li[aria-selected]': {
        backgroundColor: 'var(--bg-active)',
        color: 'var(--text-primary)',
      },
      '.cm-completionDetail': {
        color: 'var(--text-secondary)',
        fontStyle: 'normal',
        marginLeft: '8px',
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

export function buildSqlLanguageExtension(driver: string): Extension {
  return sql({
    dialect: resolveCodeMirrorDialect(driver),
    upperCaseKeywords: true,
  });
}
