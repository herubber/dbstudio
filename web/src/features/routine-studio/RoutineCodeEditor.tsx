import { forwardRef, useEffect, useImperativeHandle, useRef } from 'react';
import {
  Compartment,
  EditorState,
  Prec,
  RangeSet,
  StateEffect,
  StateField,
  type Range,
} from '@codemirror/state';
import {
  Decoration,
  type DecorationSet,
  EditorView,
  GutterMarker,
  drawSelection,
  gutter,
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
import { closeBrackets, closeBracketsKeymap } from '@codemirror/autocomplete';
import { bracketMatching, foldGutter, foldKeymap, indentOnInput, indentUnit } from '@codemirror/language';
import { setDiagnostics, lintGutter, type Diagnostic } from '@codemirror/lint';
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search';
import type { ThemeMode } from '@/entities/workbench/store';
import type { CompileDiagnostic } from '@/shared/api/types';
import { buildEditorTheme, buildSqlLanguageExtension } from '@/features/query-workspace/sqlDialectExt';

export interface RoutineCodeEditorHandle {
  scrollToLine: (line: number, col?: number) => void;
  focus: () => void;
}

interface RoutineCodeEditorProps {
  value: string;
  driver: string;
  theme: ThemeMode;
  breakpoints: number[];
  activeLine: number;
  diagnostics: CompileDiagnostic[];
  readOnly?: boolean;
  onChange: (next: string) => void;
  onToggleBreakpoint: (line: number) => void;
  onCompileShortcut?: () => void;
  onContinueShortcut?: () => void;
  onStepOverShortcut?: () => void;
  onStepIntoShortcut?: () => void;
  onStepOutShortcut?: () => void;
  onStopDebugShortcut?: () => void;
}

class BreakpointMarker extends GutterMarker {
  override toDOM() {
    const el = document.createElement('span');
    el.className = 'dbstudio-bp-dot';
    el.title = '点击取消断点';
    return el;
  }
}

class ActiveLineMarker extends GutterMarker {
  override toDOM() {
    const el = document.createElement('span');
    el.className = 'dbstudio-active-arrow';
    el.textContent = '▶';
    el.title = '当前调试暂停行';
    return el;
  }
}

const bpMarker = new BreakpointMarker();
const activeArrowMarker = new ActiveLineMarker();

const setBreakpointsEffect = StateEffect.define<number[]>();
const setActiveLineEffect = StateEffect.define<number>();

const breakpointField = StateField.define<RangeSet<GutterMarker>>({
  create: () => RangeSet.empty,
  update(set, tr) {
    let next = set.map(tr.changes);
    for (const ef of tr.effects) {
      if (ef.is(setBreakpointsEffect)) {
        const ranges: Range<GutterMarker>[] = [];
        const doc = tr.state.doc;
        for (const ln of ef.value) {
          if (ln >= 1 && ln <= doc.lines) {
            ranges.push(bpMarker.range(doc.line(ln).from));
          }
        }
        next = RangeSet.of(ranges, true);
      }
    }
    return next;
  },
});

const activeLineDecorField = StateField.define<DecorationSet>({
  create: () => Decoration.none,
  update(decos, tr) {
    let next = decos.map(tr.changes);
    for (const ef of tr.effects) {
      if (ef.is(setActiveLineEffect)) {
        const ln = ef.value;
        if (ln >= 1 && ln <= tr.state.doc.lines) {
          const lineObj = tr.state.doc.line(ln);
          next = Decoration.set([
            Decoration.line({ class: 'cm-debug-active-line' }).range(lineObj.from),
          ]);
        } else {
          next = Decoration.none;
        }
      }
    }
    return next;
  },
  provide: (f) => EditorView.decorations.from(f),
});

const activeLineGutterField = StateField.define<RangeSet<GutterMarker>>({
  create: () => RangeSet.empty,
  update(set, tr) {
    let next = set.map(tr.changes);
    for (const ef of tr.effects) {
      if (ef.is(setActiveLineEffect)) {
        const ln = ef.value;
        if (ln >= 1 && ln <= tr.state.doc.lines) {
          next = RangeSet.of([activeArrowMarker.range(tr.state.doc.line(ln).from)], true);
        } else {
          next = RangeSet.empty;
        }
      }
    }
    return next;
  },
});

const routineExtraTheme = EditorView.baseTheme({
  '.cm-breakpoint-gutter': {
    width: '18px',
    cursor: 'pointer',
    userSelect: 'none',
  },
  '.cm-breakpoint-gutter .cm-gutterElement': {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    padding: '0 2px',
  },
  '.dbstudio-bp-dot': {
    display: 'inline-block',
    width: '10px',
    height: '10px',
    borderRadius: '9999px',
    backgroundColor: '#ef4444',
    boxShadow: '0 0 0 1px rgba(239, 68, 68, 0.35)',
  },
  '.dbstudio-active-arrow': {
    color: '#f59e0b',
    fontSize: '10px',
    lineHeight: '1',
    fontWeight: '700',
  },
  '.cm-debug-active-line': {
    backgroundColor: 'rgba(245, 158, 11, 0.20) !important',
    borderLeft: '2px solid #f59e0b',
  },
});

/**
 * 面向存储过程与函数的增强型 CodeMirror 6 IDE 编辑器：
 * 支持红点断点槽、当前调试暂停行高亮、编译诊断波浪线、代码块折叠与 IDE 快捷键
 */
export const RoutineCodeEditor = forwardRef<RoutineCodeEditorHandle, RoutineCodeEditorProps>(
  function RoutineCodeEditor(
    {
      value,
      driver,
      theme,
      breakpoints,
      activeLine,
      diagnostics,
      readOnly = false,
      onChange,
      onToggleBreakpoint,
      onCompileShortcut,
      onContinueShortcut,
      onStepOverShortcut,
      onStepIntoShortcut,
      onStepOutShortcut,
      onStopDebugShortcut,
    },
    ref,
  ) {
    const containerRef = useRef<HTMLDivElement | null>(null);
    const viewRef = useRef<EditorView | null>(null);
    const themeCompRef = useRef(new Compartment());
    const langCompRef = useRef(new Compartment());
    const readOnlyCompRef = useRef(new Compartment());
    const syncingRef = useRef(false);

    const callbacksRef = useRef({
      onChange,
      onToggleBreakpoint,
      onCompileShortcut,
      onContinueShortcut,
      onStepOverShortcut,
      onStepIntoShortcut,
      onStepOutShortcut,
      onStopDebugShortcut,
    });
    callbacksRef.current = {
      onChange,
      onToggleBreakpoint,
      onCompileShortcut,
      onContinueShortcut,
      onStepOverShortcut,
      onStepIntoShortcut,
      onStepOutShortcut,
      onStopDebugShortcut,
    };

    useImperativeHandle(ref, () => ({
      scrollToLine(line: number, col = 1) {
        const view = viewRef.current;
        if (!view || line < 1) return;
        const clamped = Math.min(line, view.state.doc.lines);
        const lineObj = view.state.doc.line(clamped);
        const pos = Math.min(lineObj.to, lineObj.from + Math.max(0, col - 1));
        view.dispatch({
          selection: { anchor: pos },
          effects: EditorView.scrollIntoView(pos, { y: 'center' }),
        });
        view.focus();
      },
      focus() {
        viewRef.current?.focus();
      },
    }));

    useEffect(() => {
      if (!containerRef.current) return;

      const bpGutter = gutter({
        class: 'cm-breakpoint-gutter',
        markers: (v) => {
          const activeSet = v.state.field(activeLineGutterField);
          const bpSet = v.state.field(breakpointField);
          // 当前暂停行优先展示箭头，其余行展示红点
          return activeSet.size > 0
            ? RangeSet.join([activeSet, bpSet])
            : bpSet;
        },
        initialSpacer: () => bpMarker,
        domEventHandlers: {
          mousedown(view, line) {
            const lineNo = view.state.doc.lineAt(line.from).number;
            callbacksRef.current.onToggleBreakpoint(lineNo);
            return true;
          },
        },
      });

      const shortcuts = Prec.highest(
        keymap.of([
          {
            key: 'Mod-s',
            run: () => {
              callbacksRef.current.onCompileShortcut?.();
              return true;
            },
          },
          {
            key: 'F5',
            run: () => {
              callbacksRef.current.onContinueShortcut?.();
              return true;
            },
          },
          {
            key: 'Shift-F5',
            run: () => {
              callbacksRef.current.onStopDebugShortcut?.();
              return true;
            },
          },
          {
            key: 'F10',
            run: () => {
              callbacksRef.current.onStepOverShortcut?.();
              return true;
            },
          },
          {
            key: 'F11',
            run: () => {
              callbacksRef.current.onStepIntoShortcut?.();
              return true;
            },
          },
          {
            key: 'Shift-F11',
            run: () => {
              callbacksRef.current.onStepOutShortcut?.();
              return true;
            },
          },
          {
            key: 'Mod-/',
            run: toggleComment,
          },
          {
            key: 'Tab',
            run: (v) => (v.state.selection.main.empty ? insertTab(v) : indentMore(v)),
          },
          {
            key: 'Shift-Tab',
            run: indentLess,
          },
        ]),
      );

      const state = EditorState.create({
        doc: value,
        extensions: [
          breakpointField,
          activeLineDecorField,
          activeLineGutterField,
          bpGutter,
          lineNumbers(),
          lintGutter(),
          foldGutter(),
          highlightActiveLine(),
          highlightActiveLineGutter(),
          drawSelection(),
          history(),
          indentOnInput(),
          indentUnit.of('    '),
          bracketMatching(),
          closeBrackets(),
          highlightSelectionMatches(),
          placeholder('-- 在此编写存储过程、函数或触发器源码；点击行号左侧红点槽可设置断点 --'),
          themeCompRef.current.of(buildEditorTheme(theme)),
          langCompRef.current.of(buildSqlLanguageExtension(driver)),
          readOnlyCompRef.current.of(EditorState.readOnly.of(readOnly)),
          routineExtraTheme,
          shortcuts,
          keymap.of([
            ...closeBracketsKeymap,
            ...defaultKeymap,
            ...historyKeymap,
            ...foldKeymap,
            ...searchKeymap,
          ]),
          EditorView.updateListener.of((update) => {
            if (update.docChanged && !syncingRef.current) {
              callbacksRef.current.onChange(update.state.doc.toString());
            }
          }),
        ],
      });

      const view = new EditorView({
        state,
        parent: containerRef.current,
      });
      viewRef.current = view;

      return () => {
        view.destroy();
        viewRef.current = null;
      };
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, []);

    // 同步外部文档变化
    useEffect(() => {
      const view = viewRef.current;
      if (!view) return;
      const cur = view.state.doc.toString();
      if (cur !== value) {
        syncingRef.current = true;
        view.dispatch({
          changes: { from: 0, to: cur.length, insert: value },
        });
        syncingRef.current = false;
      }
    }, [value]);

    // 同步暗/浅主题
    useEffect(() => {
      viewRef.current?.dispatch({
        effects: themeCompRef.current.reconfigure(buildEditorTheme(theme)),
      });
    }, [theme]);

    // 同步 SQL 方言语法高亮
    useEffect(() => {
      viewRef.current?.dispatch({
        effects: langCompRef.current.reconfigure(buildSqlLanguageExtension(driver)),
      });
    }, [driver]);

    // 同步只读状态（调试暂停期间防止误改源码导致行号漂移）
    useEffect(() => {
      viewRef.current?.dispatch({
        effects: readOnlyCompRef.current.reconfigure(EditorState.readOnly.of(readOnly)),
      });
    }, [readOnly]);

    // 同步断点标记
    useEffect(() => {
      viewRef.current?.dispatch({
        effects: setBreakpointsEffect.of(breakpoints),
      });
    }, [breakpoints, value]);

    // 同步当前调试暂停行并自动滚入视野
    useEffect(() => {
      const view = viewRef.current;
      if (!view) return;
      const effects: StateEffect<unknown>[] = [setActiveLineEffect.of(activeLine)];
      if (activeLine >= 1 && activeLine <= view.state.doc.lines) {
        effects.push(
          EditorView.scrollIntoView(view.state.doc.line(activeLine).from, { y: 'center' }),
        );
      }
      view.dispatch({ effects });
    }, [activeLine]);

    // 同步编译错误/警告波浪线
    useEffect(() => {
      const view = viewRef.current;
      if (!view) return;
      const doc = view.state.doc;
      const cmDiags: Diagnostic[] = [];
      for (const d of diagnostics) {
        const ln = d.line && d.line >= 1 ? Math.min(d.line, doc.lines) : 1;
        const lineObj = doc.line(ln);
        const colOffset = d.column && d.column > 1 ? Math.min(d.column - 1, lineObj.length) : 0;
        const from = lineObj.from + colOffset;
        const to = Math.max(from + 1, lineObj.to);
        cmDiags.push({
          from: Math.min(from, doc.length),
          to: Math.min(to, doc.length),
          severity:
            d.severity === 'warning' ? 'warning' : d.severity === 'info' ? 'info' : 'error',
          message: d.code ? `[${d.code}] ${d.message}` : d.message,
        });
      }
      view.dispatch(setDiagnostics(view.state, cmDiags));
    }, [diagnostics, value]);

    return (
      <div
        ref={containerRef}
        data-testid="routine-code-editor"
        className="h-full w-full overflow-hidden text-[13px]"
      />
    );
  },
);
