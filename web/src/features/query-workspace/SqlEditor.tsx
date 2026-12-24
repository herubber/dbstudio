import { forwardRef, useEffect, useImperativeHandle, useRef, useState } from 'react';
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
  nextSnippetField,
  prevSnippetField,
  snippet,
  snippetCompletion,
  type Completion,
  type CompletionContext,
  type CompletionResult,
} from '@codemirror/autocomplete';
import { bracketMatching, foldGutter, foldKeymap, indentOnInput, indentUnit } from '@codemirror/language';
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search';
import { apiClient } from '@/shared/api/client';
import type { DialectSpec } from '@/shared/api/types';
import { toast } from '@/shared/ui/Toast';
import type { ThemeMode } from '@/entities/workbench/store';
import {
  convertToCMSnippetTemplate,
  renderRichDocCard,
  utf16ToUtf8Bytes,
  utf8BytesToUtf16,
  type CompletionItemDTO,
  type EditorContextSnapshot,
  type EvaluatedDialectPack,
} from './dialectKnowledge';
import {
  DBSTUDIO_DRAG_MIME,
  formatDraggedObjectForEditor,
  parseTreeObjectDragData,
  resolveQuoteDialectInfo,
} from './sqlQuote';
import { buildEditorTheme, buildSqlLanguageExtension } from './sqlDialectExt';
import { buildSqlSignatureTooltip } from './sqlSignatureTooltip';
import { buildSqlHoverTooltip } from './sqlHoverTooltip';
import { buildSqlLinter } from './sqlLinter';

export { utf16ToUtf8Bytes as utf16OffsetToUtf8Bytes };

export interface EditorSelectionSnapshot {
  cursorUtf16: number;
  cursorBytes: number;
  selectedText: string;
  selectedLength: number;
  line: number;
  col: number;
}

export interface SqlEditorHandle {
  /** 在当前光标位置插入普通文本或带参数占位符的 Snippet 模板 */
  insertTemplate: (rawTemplate: string, isSnippet?: boolean) => void;
  /** 触发一键展开当前语句的 `SELECT *` / `alias.*` */
  expandStarAtCursor: () => Promise<void>;
  /** 聚焦编辑器 */
  focus: () => void;
}

interface SqlEditorProps {
  value: string;
  driver: string;
  theme: ThemeMode;
  sessionId: string;
  sessionOpen: boolean;
  database?: string;
  schema: string;
  dialectSpec?: DialectSpec | null;
  knowledgePack?: EvaluatedDialectPack | null;
  editorContext?: EditorContextSnapshot | null;
  lintEnabled?: boolean;
  onDiagnosticsChange?: (summary: { errors: number; warnings: number; infos: number }) => void;
  onChange: (nextValue: string) => void;
  onSelectionChange?: (snap: EditorSelectionSnapshot) => void;
  onRunAll: () => void;
  onRunCurrent: () => void;
  onFormat?: () => void;
  onToggleReference?: () => void;
}

/** 空格后应主动触发智能提示的高频上下文：子句词、SELECT *、表名延续、强配对关键字 */
const CLAUSE_SPACE_RE =
  /\b(FROM|JOIN|UPDATE|INTO|TABLE|SELECT|WHERE|ON|SET|BY|AND|OR|CALL|EXEC|EXECUTE|ORDER|GROUP|PARTITION|LEFT|RIGHT|INNER|FULL|CROSS|OUTER|NATURAL|DELETE|INSERT|IS)\s+$/i;
const SELECT_STAR_SPACE_RE = /(?:^|[\s,(])(?:\*|[A-Za-z0-9_$\u4e00-\u9fa5"`[\]]+\.\*)\s+$/;
const AFTER_TABLE_SPACE_RE =
  /\b(?:FROM|JOIN|UPDATE)\s+(?:["`\[]?[A-Za-z0-9_$\u4e00-\u9fa5]+["`\]]?\.)?["`\[]?[A-Za-z0-9_$\u4e00-\u9fa5]+["`\]]?(?:\s+(?:AS\s+)?["`\[]?[A-Za-z0-9_$\u4e00-\u9fa5]+["`\]]?)?\s+$/i;

function shouldTriggerCompletionAfterSpace(linePrefix: string): boolean {
  return (
    CLAUSE_SPACE_RE.test(linePrefix) ||
    SELECT_STAR_SPACE_RE.test(linePrefix) ||
    AFTER_TABLE_SPACE_RE.test(linePrefix)
  );
}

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
    case 'type':
      return 'type';
    case 'snippet':
      return 'constant';
    case 'keyword':
      return 'keyword';
    default:
      return 'text';
  }
}

/** 后端 sort_score 越小越优（1..200），CodeMirror 6 boost 越大越优（-99..99），必须正确翻转映射 */
function scoreToCMBoost(sortScore: number, deprecated?: boolean): number {
  if (deprecated) return -95;
  return Math.max(-90, Math.min(99, 85 - sortScore));
}

function buildCompletionOptionFromDTO(item: CompletionItemDTO): Completion {
  const hasRichCard = Boolean(
    item.signature || item.doc || item.example || item.pitfall || item.version_note || (item.params && item.params.length > 0),
  );
  const infoFn = hasRichCard
    ? () =>
        renderRichDocCard({
          title: item.label,
          subtitle: item.category || item.kind,
          signature: item.signature,
          returns: item.returns,
          summary: item.doc,
          params: item.params,
          example: item.example,
          pitfall: item.pitfall,
          versionNote: item.version_note,
          deprecated: item.deprecated,
        })
    : undefined;

  const base: Completion = {
    label: item.label,
    type: mapCompletionType(item.kind),
    detail: item.version_note ? `⚠ ${item.version_note}` : item.detail || item.kind,
    info: infoFn,
    boost: scoreToCMBoost(item.sort_score, item.deprecated),
  };

  // 将附加元信息挂到不可枚举/扩展属性上，供 addToOptions 渲染置灰与徽章
  const tagged = base as Completion & { _deprecated?: boolean; _versionNote?: string };
  tagged._deprecated = item.deprecated;
  tagged._versionNote = item.version_note;

  const rawInsert = item.insert_text || item.label;
  if (item.snippet || rawInsert.includes('${')) {
    return Object.assign(
      snippetCompletion(convertToCMSnippetTemplate(rawInsert), base),
      { _deprecated: item.deprecated, _versionNote: item.version_note },
    );
  }
  base.apply = rawInsert;
  return base;
}

/** 未连库或离线时，直接基于方言知识包提供 0ms 本地函数/关键字/数据类型/语法模板补全 */
function buildOfflineKnowledgeCompletions(pack: EvaluatedDialectPack | null, prefix: string): Completion[] {
  const prefixLower = prefix.toLowerCase();
  const out: Completion[] = [];

  if (!pack) {
    for (const kw of ['SELECT', 'FROM', 'WHERE', 'JOIN', 'LEFT JOIN', 'GROUP BY', 'ORDER BY', 'LIMIT', 'INSERT INTO', 'UPDATE', 'DELETE FROM']) {
      if (!prefixLower || kw.toLowerCase().includes(prefixLower)) {
        out.push({ label: kw, type: 'keyword', detail: 'SQL 关键字', apply: kw, boost: 10 });
      }
    }
    return out;
  }

  for (const sn of pack.snippets ?? []) {
    if (!prefixLower || sn.prefix.toLowerCase().includes(prefixLower) || sn.label.toLowerCase().includes(prefixLower)) {
      out.push(
        snippetCompletion(convertToCMSnippetTemplate(sn.insert_text), {
          label: sn.prefix,
          type: 'constant',
          detail: sn.label,
          info: () => renderRichDocCard({ title: sn.prefix, subtitle: '方言语法模板', summary: sn.doc, example: sn.insert_text }),
          boost: sn.prefix.toLowerCase().startsWith(prefixLower) ? 60 : 40,
        }),
      );
    }
  }

  for (const fn of pack.functions ?? []) {
    if (prefixLower && !fn.name.toLowerCase().includes(prefixLower)) continue;
    const ov = fn.overloads?.[0];
    const insertRaw = ov?.insert_text || `${fn.name}()`;
    const base: Completion = {
      label: fn.name,
      type: 'function',
      detail: fn.version_note ? `⚠ ${fn.version_note}` : ov?.signature || `${fn.name}()`,
      info: () =>
        renderRichDocCard({
          title: fn.name,
          subtitle: `${pack.dialect_name} 内置函数`,
          signature: ov?.signature,
          returns: ov?.returns,
          summary: fn.summary,
          params: ov?.params,
          example: fn.example,
          pitfall: fn.pitfall,
          versionNote: fn.version_note,
          deprecated: fn.is_deprecated_or_unsupported,
        }),
      boost: fn.is_deprecated_or_unsupported ? -95 : fn.name.toLowerCase().startsWith(prefixLower) ? 45 : 20,
    };
    const comp = insertRaw.includes('${')
      ? snippetCompletion(convertToCMSnippetTemplate(insertRaw), base)
      : { ...base, apply: insertRaw };
    Object.assign(comp, { _deprecated: fn.is_deprecated_or_unsupported, _versionNote: fn.version_note });
    out.push(comp);
  }

  for (const kw of pack.keywords ?? []) {
    if (prefixLower && !kw.toLowerCase().includes(prefixLower)) continue;
    out.push({
      label: kw,
      type: 'keyword',
      detail: `${pack.pack_key} keyword`,
      apply: kw,
      boost: kw.toLowerCase().startsWith(prefixLower) ? 15 : 0,
    });
  }

  return out.slice(0, 80);
}

/**
 * 基于 CodeMirror 6 的零 Web Worker 方言感知 SQL 编辑器（全面升级版）：
 * - 47 方言精准动态语法高亮（含活体自省关键字与扩展函数）
 * - 离线/在线双轨智能补全：双向作用域、CTE、外键 JOIN/ON、存储过程签名、版本门控置灰、Snippet Tab 跳转、富文本函数卡片
 * - 0ms 本地嵌套函数参数签名浮窗（Signature Tooltip）与上下文富文本 Hover 卡片
 * - 防抖轻量跨方言静态诊断波浪线 + `SELECT *` 一键展开 Quick Fix（Alt+E）
 */
export const SqlEditor = forwardRef<SqlEditorHandle, SqlEditorProps>(function SqlEditor(
  {
    value,
    driver,
    theme,
    sessionId,
    sessionOpen,
    database = '',
    schema,
    dialectSpec,
    knowledgePack,
    editorContext,
    lintEnabled = true,
    onDiagnosticsChange,
    onChange,
    onSelectionChange,
    onRunAll,
    onRunCurrent,
    onFormat,
    onToggleReference,
  },
  ref,
) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const viewRef = useRef<EditorView | null>(null);
  const [isDragOver, setIsDragOver] = useState(false);

  // 记录编辑器自身最近一次发出的文本与在途补全请求，避免自身输入回流触发全量 doc.toString() 对比及旧请求竞态
  const lastEmittedValueRef = useRef<string>(value);
  const lastSelKeyRef = useRef<string>('');
  const completeAbortRef = useRef<AbortController | null>(null);

  const langCompartment = useRef(new Compartment());
  const themeCompartment = useRef(new Compartment());

  const propsRef = useRef({
    driver,
    sessionId,
    sessionOpen,
    database,
    schema,
    dialectSpec: dialectSpec ?? null,
    knowledgePack: knowledgePack ?? null,
    editorContext: editorContext ?? null,
    lintEnabled,
    onDiagnosticsChange,
    onChange,
    onSelectionChange,
    onRunAll,
    onRunCurrent,
    onFormat,
    onToggleReference,
  });
  propsRef.current = {
    driver,
    sessionId,
    sessionOpen,
    database,
    schema,
    dialectSpec: dialectSpec ?? null,
    knowledgePack: knowledgePack ?? null,
    editorContext: editorContext ?? null,
    lintEnabled,
    onDiagnosticsChange,
    onChange,
    onSelectionChange,
    onRunAll,
    onRunCurrent,
    onFormat,
    onToggleReference,
  };

  const expandStarInView = async (view: EditorView, posUtf16?: number) => {
    const { sessionId: sid, sessionOpen: isOpen, schema: curSchema } = propsRef.current;
    if (!isOpen || !sid) {
      toast.warning('请先连接数据库后再展开 SELECT *');
      return;
    }
    const docText = view.state.doc.toString();
    const head = posUtf16 ?? view.state.selection.main.head;
    const { data, error } = await apiClient.POST('/api/v1/query/expand-star', {
      body: {
        session_id: sid,
        sql: docText,
        cursor_pos: utf16ToUtf8Bytes(docText, head),
        schema: curSchema || undefined,
      },
    });
    if (error || !data) {
      toast.error('展开 SELECT * 失败');
      return;
    }
    if (!data.expanded) {
      toast.info(data.message || '未找到可展开的 * 或 alias.*');
      return;
    }
    const from = utf8BytesToUtf16(docText, data.replace_from);
    const to = utf8BytesToUtf16(docText, data.replace_to);
    view.dispatch({
      changes: { from, to, insert: data.replacement },
      selection: { anchor: from + data.replacement.length },
    });
    view.focus();
    toast.success(`已展开 ${data.column_count} 个字段`);
  };

  useImperativeHandle(ref, () => ({
    insertTemplate(rawTemplate: string, isSnippet = true) {
      const view = viewRef.current;
      if (!view) return;
      const { from, to } = view.state.selection.main;
      if (isSnippet || rawTemplate.includes('${')) {
        const cmTpl = convertToCMSnippetTemplate(rawTemplate);
        snippet(cmTpl)(view, null, from, to);
      } else {
        view.dispatch({
          changes: { from, to, insert: rawTemplate },
          selection: { anchor: from + rawTemplate.length },
        });
      }
      view.focus();
    },
    async expandStarAtCursor() {
      const view = viewRef.current;
      if (!view) return;
      await expandStarInView(view);
    },
    focus() {
      viewRef.current?.focus();
    },
  }));

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;

    const sqlCompletionSource = async (ctx: CompletionContext): Promise<CompletionResult | null> => {
      const { sessionId: sid, sessionOpen: isOpen, schema: curSchema, knowledgePack: pack } = propsRef.current;

      const beforeToken = ctx.matchBefore(/[A-Za-z0-9_$\u4e00-\u9fa5."`[\]]+$/);
      const linePrefix = ctx.state.doc.sliceString(Math.max(0, ctx.pos - 120), ctx.pos);
      const afterClauseSpace = shouldTriggerCompletionAfterSpace(linePrefix);

      if (!ctx.explicit && (!beforeToken || beforeToken.from === beforeToken.to) && !afterClauseSpace) {
        return null;
      }

      // 离线/未连库时：0ms 使用当前方言离线知识包（函数/签名/中文说明/语法模板/关键字）
      if (!isOpen || !sid) {
        const word = ctx.matchBefore(/[A-Za-z_]+$/);
        if (!ctx.explicit && (!word || word.from === word.to)) return null;
        const opts = buildOfflineKnowledgeCompletions(pack, word?.text ?? '');
        return opts.length > 0 ? { from: word ? word.from : ctx.pos, options: opts } : null;
      }

      // 取消上一条未返回的补全请求，彻底防止快速打字时请求堆积阻塞后端会话锁
      completeAbortRef.current?.abort();
      const controller = new AbortController();
      completeAbortRef.current = controller;

      const fullDoc = ctx.state.doc.toString();
      const cursorBytes = utf16ToUtf8Bytes(fullDoc, ctx.pos);

      let data: { prefix?: string; items?: CompletionItemDTO[]; truncated?: boolean } | undefined;
      let error: unknown;
      try {
        const res = await apiClient.POST('/api/v1/query/complete', {
          body: {
            session_id: sid,
            sql: fullDoc,
            cursor_pos: cursorBytes,
            schema: curSchema || undefined,
            limit: 80,
          },
          signal: controller.signal,
        });
        data = res.data;
        error = res.error;
      } catch (err) {
        if ((err as { name?: string })?.name === 'AbortError' || controller.signal.aborted) {
          return null;
        }
        error = err;
      }

      if (controller.signal.aborted || ctx.aborted) {
        return null;
      }

      if (error || !data || !data.items || data.items.length === 0) {
        // 后端异常时优雅退回本地 0ms 方言知识包
        const word = ctx.matchBefore(/[A-Za-z_]+$/);
        if (word && word.from < word.to) {
          const fallback = buildOfflineKnowledgeCompletions(pack, word.text);
          if (fallback.length > 0) return { from: word.from, options: fallback };
        }
        return null;
      }

      const from = Math.max(0, ctx.pos - (data.prefix?.length ?? 0));
      const options: Completion[] = data.items.map(buildCompletionOptionFromDTO);

      // 关键：仅当结果未被后端 Limit 截断时启用 validFor 本地极速过滤；
      // 若已被截断（如前 80 条未包含全量表/字段/关键字），不设 validFor 以便继续打字时重新精准请求。
      return {
        from,
        options,
        ...(data.truncated ? {} : { validFor: /^[A-Za-z0-9_$\u4e00-\u9fa5"`[]*$/ }),
      };
    };

    // 智能 Tab / Shift+Tab 协同：
    // 1) 补全菜单激活时：Tab 直接确认采纳补全；
    // 2) 处于 Snippet 参数占位模式时：Tab / Shift+Tab 在参数占位符间流畅跳转；
    // 3) 有选区时：整行缩进/反缩进，绝不误删选中内容；
    // 4) 无选区单光标：插入缩进。
    const smartTabCommand = (view: EditorView): boolean => {
      if (completionStatus(view.state) === 'active') {
        if (acceptCompletion(view)) return true;
      }
      if (nextSnippetField(view)) return true;
      const hasAnySelection = view.state.selection.ranges.some((r) => !r.empty);
      if (hasAnySelection) {
        return indentMore(view);
      }
      return insertTab(view);
    };

    const smartShiftTabCommand = (view: EditorView): boolean => {
      if (prevSnippetField(view)) return true;
      return indentLess(view);
    };

    const runShortcutKeymap = Prec.highest(
      keymap.of([
        { key: 'Tab', run: smartTabCommand },
        { key: 'Shift-Tab', run: smartShiftTabCommand },
        {
          key: 'Mod-Enter',
          run: () => {
            propsRef.current.onRunAll();
            return true;
          },
        },
        {
          // 兼容 Navicat 习惯：Ctrl+R / Cmd+R 运行选中或全部 SQL，同时拦截浏览器刷新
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
          // Alt+E 一键展开 SELECT * / alias.*
          key: 'Alt-e',
          preventDefault: true,
          run: (view) => {
            void expandStarInView(view);
            return true;
          },
        },
        {
          // Alt+K 切换方言函数/语法模板速查抽屉
          key: 'Alt-k',
          preventDefault: true,
          run: () => {
            if (propsRef.current.onToggleReference) {
              propsRef.current.onToggleReference();
              return true;
            }
            return false;
          },
        },
        { key: 'Mod-/', run: toggleComment },
      ]),
    );

    const emitSelection = (view: EditorView) => {
      const cb = propsRef.current.onSelectionChange;
      if (!cb) return;
      const sel = view.state.selection.main;
      const selKey = `${sel.from}:${sel.to}:${view.state.doc.length}`;
      if (selKey === lastSelKeyRef.current) return;
      lastSelKeyRef.current = selKey;

      const lineInfo = view.state.doc.lineAt(sel.head);
      const selectedText = sel.empty ? '' : view.state.sliceDoc(sel.from, sel.to);
      // 仅切片光标之前的文本计算 UTF-8 字节偏移，避免每次光标移动执行全量 doc.toString()
      const prefixText = view.state.doc.sliceString(0, sel.head);
      cb({
        cursorUtf16: sel.head,
        cursorBytes: utf16ToUtf8Bytes(prefixText, prefixText.length),
        selectedText,
        selectedLength: selectedText.length,
        line: lineInfo.number,
        col: sel.head - lineInfo.from + 1,
      });
    };

    // 支持从左侧对象树拖拽表/视图/列/模式/库/函数到编辑面板精确落点，按目标方言自动决定是否加引号
    const dragDropHandlers = EditorView.domEventHandlers({
      dragover(event, view) {
        if (!event.dataTransfer?.types.includes(DBSTUDIO_DRAG_MIME)) {
          return false;
        }
        event.preventDefault();
        event.dataTransfer.dropEffect = 'copy';
        setIsDragOver(true);
        const pos = view.posAtCoords({ x: event.clientX, y: event.clientY });
        if (pos !== null && pos !== view.state.selection.main.head) {
          view.dispatch({ selection: { anchor: pos } });
        }
        return true;
      },
      dragleave(event) {
        const nextTarget = event.relatedTarget as Node | null;
        if (!nextTarget || !host.contains(nextTarget)) {
          setIsDragOver(false);
        }
        return false;
      },
      drop(event, view) {
        const payload = parseTreeObjectDragData(event.dataTransfer);
        setIsDragOver(false);
        if (!payload) {
          return false;
        }
        event.preventDefault();
        event.stopPropagation();

        const {
          driver: targetDriver,
          database: targetDB,
          schema: targetSchema,
          dialectSpec: spec,
          knowledgePack: pack,
        } = propsRef.current;
        const info = resolveQuoteDialectInfo(targetDriver, pack, spec);
        const insertText = formatDraggedObjectForEditor(payload, {
          info,
          database: targetDB,
          schema: targetSchema,
          shiftKey: event.shiftKey,
        });
        if (!insertText) return true;

        const dropPos =
          view.posAtCoords({ x: event.clientX, y: event.clientY }) ?? view.state.selection.main.head;
        view.dispatch({
          changes: { from: dropPos, to: dropPos, insert: insertText },
          selection: { anchor: dropPos + insertText.length },
          scrollIntoView: true,
        });
        view.focus();
        return true;
      },
    });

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
        placeholder(
          '-- 输入 SQL（Ctrl+Enter / Ctrl+R 运行，Ctrl+Space 智能提示，Alt+E 展开 SELECT *，Alt+K 打开方言函数速查）',
        ),
        autocompletion({
          override: [sqlCompletionSource],
          activateOnTyping: true,
          maxRenderedOptions: 45,
          optionClass: (c) => ((c as Completion & { _deprecated?: boolean })._deprecated ? 'cm-completion-deprecated' : ''),
        }),
        buildSqlSignatureTooltip({
          getPack: () => propsRef.current.knowledgePack,
          getEditorContext: () => propsRef.current.editorContext,
        }),
        buildSqlHoverTooltip({
          getSessionId: () => propsRef.current.sessionId,
          isSessionOpen: () => propsRef.current.sessionOpen,
          getSchema: () => propsRef.current.schema,
          getPack: () => propsRef.current.knowledgePack,
          getEditorContext: () => propsRef.current.editorContext,
        }),
        buildSqlLinter({
          isEnabled: () => propsRef.current.lintEnabled,
          getSessionId: () => propsRef.current.sessionId,
          isSessionOpen: () => propsRef.current.sessionOpen,
          getSchema: () => propsRef.current.schema,
          onDiagnosticsChange: (sum) => propsRef.current.onDiagnosticsChange?.(sum),
          onExpandStar: (v, pos) => expandStarInView(v, pos),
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
        langCompartment.current.of(
          buildSqlLanguageExtension(driver, propsRef.current.knowledgePack, propsRef.current.editorContext),
        ),
        themeCompartment.current.of(buildEditorTheme(theme)),
        dragDropHandlers,
        EditorView.updateListener.of((update) => {
          if (update.docChanged) {
            const nextText = update.state.doc.toString();
            lastEmittedValueRef.current = nextText;
            propsRef.current.onChange(nextText);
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
      completeAbortRef.current?.abort();
      view.destroy();
      viewRef.current = null;
    };
    // 编辑器实例在页签生命周期内稳定存在，语言与主题通过 Compartment 热更新
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // 同步外部受控 value（如格式化 SQL、AI 写回、打开历史记录）；忽略自身输入回流以消除冗余全量字符串比较
  useEffect(() => {
    if (value === lastEmittedValueRef.current) return;
    const view = viewRef.current;
    if (!view) return;
    lastEmittedValueRef.current = value;
    const cur = view.state.doc.toString();
    if (cur !== value) {
      view.dispatch({
        changes: { from: 0, to: cur.length, insert: value },
      });
    }
  }, [value]);

  // 知识包、活体自省上下文或方言变化时，0ms 热重配精确词法高亮
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    view.dispatch({
      effects: langCompartment.current.reconfigure(
        buildSqlLanguageExtension(driver, knowledgePack, editorContext),
      ),
    });
  }, [driver, knowledgePack, editorContext]);

  // 暗/浅主题热切换
  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    view.dispatch({
      effects: themeCompartment.current.reconfigure(buildEditorTheme(theme)),
    });
  }, [theme]);

  return (
    <div
      className={`relative h-full w-full overflow-hidden text-[13px] transition-shadow ${
        isDragOver ? 'ring-2 ring-inset ring-[var(--accent-primary)] bg-[var(--accent-primary)]/5' : ''
      }`}
    >
      <div ref={hostRef} className="h-full w-full overflow-hidden" />
      {isDragOver && (
        <div className="pointer-events-none absolute bottom-2 right-3 z-20 px-2.5 py-1 rounded-md bg-[var(--accent-primary)] text-white text-[11px] font-medium shadow-lg">
          松手插入对象名（按住 Shift 插入完整限定名）
        </div>
      )}
    </div>
  );
});
