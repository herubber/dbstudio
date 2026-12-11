import { useEffect, useRef } from 'react';
import { Compartment, EditorState, Prec } from '@codemirror/state';
import {
  EditorView,
  drawSelection,
  highlightActiveLine,
  highlightActiveLineGutter,
  keymap,
  lineNumbers,
  placeholder,
} from '@codemirror/view';
import {
  defaultKeymap,
  history,
  historyKeymap,
  indentLess,
  indentMore,
  insertTab,
  toggleComment,
} from '@codemirror/commands';
import {
  acceptCompletion,
  autocompletion,
  closeBrackets,
  closeBracketsKeymap,
  completionKeymap,
  completionStatus,
  type Completion,
  type CompletionContext,
  type CompletionResult,
} from '@codemirror/autocomplete';
import { bracketMatching, foldGutter, foldKeymap, indentOnInput, indentUnit } from '@codemirror/language';
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search';
import { apiClient } from '@/shared/api/client';
import type { ThemeMode } from '@/entities/workbench/store';
import { buildEditorTheme, buildSqlLanguageExtension } from './sqlDialectExt';

const utf8Encoder = new TextEncoder();

/** 计算 JS UTF-16 偏移量对应的 UTF-8 字节偏移（兼容中文注释与多字节表名） */
export function utf16OffsetToUtf8Bytes(text: string, utf16Pos: number): number {
  return utf8Encoder.encode(text.slice(0, utf16Pos)).length;
}

export interface EditorSelectionSnapshot {
  cursorUtf16: number;
  cursorBytes: number;
  selectedText: string;
  selectedLength: number;
  line: number;
  col: number;
}

interface SqlEditorProps {
  value: string;
  driver: string;
  theme: ThemeMode;
  sessionId: string;
  sessionOpen: boolean;
  schema: string;
  onChange: (nextValue: string) => void;
  onSelectionChange?: (snap: EditorSelectionSnapshot) => void;
  onRunAll: () => void;
  onRunCurrent: () => void;
  onFormat?: () => void;
}

const LOCAL_FALLBACK_KEYWORDS = [
  'SELECT', 'FROM', 'WHERE', 'JOIN', 'LEFT JOIN', 'INNER JOIN', 'RIGHT JOIN',
  'ON', 'GROUP BY', 'ORDER BY', 'HAVING', 'LIMIT', 'OFFSET', 'DISTINCT',
  'INSERT INTO', 'VALUES', 'UPDATE', 'SET', 'DELETE FROM', 'CREATE TABLE',
  'ALTER TABLE', 'DROP TABLE', 'BEGIN', 'COMMIT', 'ROLLBACK', 'WITH', 'AS',
  'AND', 'OR', 'NOT', 'IN', 'IS NULL', 'IS NOT NULL', 'LIKE', 'BETWEEN', 'CASE', 'WHEN', 'THEN', 'END',
];

const CLAUSE_SPACE_RE = /\b(FROM|JOIN|UPDATE|INTO|TABLE|SELECT|WHERE|ON|SET|BY|AND|OR)\s+$/i;

function mapCompletionType(kind: string): string {
  switch (kind) {
    case 'table':
      return 'class';
    case 'view':
      return 'interface';
    case 'column':
      return 'property';
    case 'function':
    case 'routine':
      return 'function';
    case 'schema':
      return 'namespace';
    case 'keyword':
      return 'keyword';
    default:
      return 'text';
  }
}

/**
 * 基于 CodeMirror 6 的零 Web Worker 方言感知 SQL 编辑器：
 * - 100% 本地离线运行，支持暗/浅双主题与 47 方言语法高亮
 * - 实时挂接后端 7 类上下文智能补全（含 UTF-8 偏移精准对齐）
 * - 支持 Ctrl/Cmd+Enter 运行、Ctrl+Shift+R 运行当前语句、Ctrl+/ 注释
 */
export function SqlEditor({
  value,
  driver,
  theme,
  sessionId,
  sessionOpen,
  schema,
  onChange,
  onSelectionChange,
  onRunAll,
  onRunCurrent,
  onFormat,
}: SqlEditorProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const viewRef = useRef<EditorView | null>(null);

  const langCompartment = useRef(new Compartment());
  const themeCompartment = useRef(new Compartment());

  // 用 ref 保持最新回调与会话参数，避免重建 EditorView
  const propsRef = useRef({
    sessionId,
    sessionOpen,
    schema,
    onChange,
    onSelectionChange,
    onRunAll,
    onRunCurrent,
    onFormat,
  });
  propsRef.current = {
    sessionId,
    sessionOpen,
    schema,
    onChange,
    onSelectionChange,
    onRunAll,
    onRunCurrent,
    onFormat,
  };

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;

    const sqlCompletionSource = async (ctx: CompletionContext): Promise<CompletionResult | null> => {
      const { sessionId: sid, sessionOpen: isOpen, schema: curSchema } = propsRef.current;

      const beforeToken = ctx.matchBefore(/[A-Za-z0-9_$\u4e00-\u9fa5."`[\]]+$/);
      const linePrefix = ctx.state.doc.sliceString(Math.max(0, ctx.pos - 80), ctx.pos);
      const afterClauseSpace = CLAUSE_SPACE_RE.test(linePrefix);

      if (!ctx.explicit && (!beforeToken || beforeToken.from === beforeToken.to) && !afterClauseSpace) {
        return null;
      }

      // 会话尚未连通时，提供本地 SQL 关键字兜底提示，避免完全空白
      if (!isOpen || !sid) {
        const word = ctx.matchBefore(/[A-Za-z_]+$/);
        if (!ctx.explicit && (!word || word.from === word.to)) return null;
        const prefixLower = (word?.text ?? '').toLowerCase();
        const opts: Completion[] = LOCAL_FALLBACK_KEYWORDS.filter((kw) =>
          kw.toLowerCase().startsWith(prefixLower),
        ).map((kw) => ({
          label: kw,
          type: 'keyword',
          detail: '本地关键字（连接后解锁表/列智能补全）',
          apply: kw,
        }));
        return opts.length > 0 ? { from: word ? word.from : ctx.pos, options: opts } : null;
      }

      const fullDoc = ctx.state.doc.toString();
      const cursorBytes = utf16OffsetToUtf8Bytes(fullDoc, ctx.pos);

      const { data, error } = await apiClient.POST('/api/v1/query/complete', {
        body: {
          session_id: sid,
          sql: fullDoc,
          cursor_pos: cursorBytes,
          schema: curSchema || undefined,
          limit: 80,
        },
      });
      if (error || !data || !data.items || data.items.length === 0) {
        return null;
      }

      const from = Math.max(0, ctx.pos - (data.prefix?.length ?? 0));
      const options: Completion[] = data.items.map((item) => ({
        label: item.label,
        type: mapCompletionType(item.kind),
        detail: item.detail || item.kind,
        info: item.doc || undefined,
        apply: item.insert_text || item.label,
        boost: item.sort_score,
      }));

      return {
        from,
        options,
        validFor: /^[A-Za-z0-9_$\u4e00-\u9fa5"`[]*$/,
      };
    };

    // 智能 Tab / Shift+Tab 协同：
    // 1) 补全菜单激活时：Tab 直接确认采纳补全（与 Enter 并行）；
    // 2) 选中了任意文本（哪怕只选中单行的部分内容）：Tab / Shift+Tab 触发整行/多行整体缩进与反缩进，绝不误删选中内容；
    // 3) 无选区单光标：Tab 插入缩进空格，Shift+Tab 反缩进当前行。
    const smartTabCommand = (view: EditorView): boolean => {
      if (completionStatus(view.state) === 'active') {
        if (acceptCompletion(view)) return true;
      }
      const hasAnySelection = view.state.selection.ranges.some((r) => !r.empty);
      if (hasAnySelection) {
        return indentMore(view);
      }
      return insertTab(view);
    };

    const runShortcutKeymap = Prec.highest(
      keymap.of([
        {
          key: 'Tab',
          run: smartTabCommand,
        },
        {
          key: 'Shift-Tab',
          run: indentLess,
        },
        {
          key: 'Mod-Enter',
          run: () => {
            propsRef.current.onRunAll();
            return true;
          },
        },
        {
          // 兼容 Navicat 习惯：Ctrl+R / Cmd+R 运行选中或全部 SQL，同时拦截浏览器刷新（防止误刷重置左侧树）
          key: 'Mod-r',
          preventDefault: true,
          run: () => {
            propsRef.current.onRunAll();
            return true;
          },
        },
        {
          key: 'Mod-Shift-r',
          preventDefault: true,
          run: () => {
            propsRef.current.onRunCurrent();
            return true;
          },
        },
        {
          key: 'F9',
          run: () => {
            propsRef.current.onRunAll();
            return true;
          },
        },
        {
          key: 'Mod-Shift-Enter',
          run: () => {
            propsRef.current.onRunCurrent();
            return true;
          },
        },
        {
          key: 'Shift-Alt-f',
          run: () => {
            if (propsRef.current.onFormat) {
              propsRef.current.onFormat();
              return true;
            }
            return false;
          },
        },
        {
          key: 'Mod-/',
          run: toggleComment,
        },
      ]),
    );

    const emitSelection = (view: EditorView) => {
      const cb = propsRef.current.onSelectionChange;
      if (!cb) return;
      const sel = view.state.selection.main;
      const docStr = view.state.doc.toString();
      const lineInfo = view.state.doc.lineAt(sel.head);
      const selectedText = sel.empty ? '' : view.state.sliceDoc(sel.from, sel.to);
      cb({
        cursorUtf16: sel.head,
        cursorBytes: utf16OffsetToUtf8Bytes(docStr, sel.head),
        selectedText,
        selectedLength: selectedText.length,
        line: lineInfo.number,
        col: sel.head - lineInfo.from + 1,
      });
    };

    const state = EditorState.create({
      doc: value,
      extensions: [
        lineNumbers(),
        highlightActiveLineGutter(),
        history(),
        foldGutter(),
        drawSelection(),
        indentUnit.of('  '),
        indentOnInput(),
        bracketMatching(),
        closeBrackets(),
        highlightActiveLine(),
        highlightSelectionMatches(),
        placeholder('-- 输入 SQL，Ctrl+Enter / Ctrl+R / F9 运行（有选中时仅运行选中内容），Ctrl+Shift+Enter 运行当前语句，Ctrl+Space 智能提示'),
        autocompletion({
          override: [sqlCompletionSource],
          activateOnTyping: true,
          maxRenderedOptions: 40,
        }),
        runShortcutKeymap,
        keymap.of([
          ...closeBracketsKeymap,
          ...completionKeymap,
          ...searchKeymap,
          ...foldKeymap,
          ...historyKeymap,
          ...defaultKeymap,
        ]),
        langCompartment.current.of(buildSqlLanguageExtension(driver)),
        themeCompartment.current.of(buildEditorTheme(theme)),
        EditorView.updateListener.of((update) => {
          if (update.docChanged) {
            propsRef.current.onChange(update.state.doc.toString());
          }
          if (update.selectionSet || update.docChanged) {
            emitSelection(update.view);
          }
        }),
      ],
    });

    const view = new EditorView({ state, parent: host });
    viewRef.current = view;
    emitSelection(view);

    return () => {
      view.destroy();
      viewRef.current = null;
    };
    // 仅在首次挂载时创建 EditorView；外部文档/主题/方言变化通过下方轻量 effect 同步
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // 同步外部 SQL 内容变更（如切换页签或外部插入语句）
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    const current = view.state.doc.toString();
    if (current !== value) {
      view.dispatch({
        changes: { from: 0, to: current.length, insert: value },
      });
    }
  }, [value]);

  // 动态切换方言语法高亮
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    view.dispatch({
      effects: langCompartment.current.reconfigure(buildSqlLanguageExtension(driver)),
    });
  }, [driver]);

  // 动态切换暗/浅主题
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    view.dispatch({
      effects: themeCompartment.current.reconfigure(buildEditorTheme(theme)),
    });
  }, [theme]);

  return <div ref={hostRef} className="h-full w-full overflow-hidden" />;
}
