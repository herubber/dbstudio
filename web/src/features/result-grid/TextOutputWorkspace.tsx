import { useEffect, useRef } from 'react';
import { Compartment, EditorState } from '@codemirror/state';
import { EditorView, highlightActiveLine, keymap, lineNumbers } from '@codemirror/view';
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands';
import { searchKeymap } from '@codemirror/search';
import { CheckSquare, Copy, Download, FileCode2 } from 'lucide-react';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { buildEditorTheme, buildSqlLanguageExtension } from '@/features/query-workspace/sqlDialectExt';
import { downloadTextFile } from './cellFormat';

interface TextOutputWorkspaceProps {
  tab: WorkbenchTab;
}

/**
 * 纯文本/JSON/CSV/SQL 输出编辑器页签（不占数据库连接）：
 * 当浏览器内网 HTTP 环境限制剪贴板权限，或需要对导出结果做搜索/筛选/局部复制时使用。
 */
export function TextOutputWorkspace({ tab }: TextOutputWorkspaceProps) {
  const theme = useWorkbenchStore((s) => s.theme);
  const updateTab = useWorkbenchStore((s) => s.updateTab);

  const hostRef = useRef<HTMLDivElement | null>(null);
  const viewRef = useRef<EditorView | null>(null);
  const themeComp = useRef(new Compartment());

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    const extensions = [
      lineNumbers(),
      highlightActiveLine(),
      history(),
      EditorView.lineWrapping,
      keymap.of([...searchKeymap, ...historyKeymap, ...defaultKeymap]),
      themeComp.current.of(buildEditorTheme(theme)),
      EditorView.updateListener.of((u) => {
        if (u.docChanged) {
          updateTab(tab.id, { sql: u.state.doc.toString() });
        }
      }),
    ];
    if (tab.textFormat === 'sql') {
      extensions.push(buildSqlLanguageExtension('sql'));
    }

    const view = new EditorView({
      state: EditorState.create({ doc: tab.sql, extensions }),
      parent: host,
    });
    viewRef.current = view;
    return () => {
      view.destroy();
      viewRef.current = null;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab.id]);

  useEffect(() => {
    const view = viewRef.current;
    if (!view) return;
    view.dispatch({ effects: themeComp.current.reconfigure(buildEditorTheme(theme)) });
  }, [theme]);

  const handleSelectAll = () => {
    const view = viewRef.current;
    if (!view) return;
    view.focus();
    view.dispatch({ selection: { anchor: 0, head: view.state.doc.length } });
  };

  const handleCopyAll = async () => {
    const ok = await safeCopyText(tab.sql);
    if (ok) {
      toast.success('已复制全文到剪贴板');
    } else {
      handleSelectAll();
      toast.warning('浏览器限制自动写入剪贴板', '已为您全选内容，请直接按 Ctrl+C 复制');
    }
  };

  const handleDownload = () => {
    const ext = tab.textFormat || 'txt';
    const base = tab.title.replace(/[^\w\u4e00-\u9fa5.-]+/g, '_');
    const filename = base.endsWith(`.${ext}`) ? base : `${base}.${ext}`;
    downloadTextFile(filename, tab.sql);
    toast.success(`已下载 ${filename}`);
  };

  const lineCount = tab.sql ? tab.sql.split('\n').length : 0;

  return (
    <div className="h-full flex flex-col bg-[var(--bg-canvas)]">
      <div className="flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)] text-xs shrink-0">
        <div className="flex items-center gap-2 text-[var(--text-secondary)]">
          <FileCode2 className="w-4 h-4 text-[var(--accent-primary)]" />
          <span className="font-medium text-[var(--text-primary)]">{tab.title}</span>
          <span className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] text-[10px] uppercase">
            {tab.textFormat || 'text'}
          </span>
          <span className="text-[11px] text-[var(--text-muted)]">
            {lineCount} 行 · {tab.sql.length.toLocaleString()} 字符 · Ctrl+F 搜索
          </span>
        </div>

        <div className="flex items-center gap-1.5">
          <button
            type="button"
            onClick={handleSelectAll}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <CheckSquare className="w-3.5 h-3.5" />
            全选
          </button>
          <button
            type="button"
            onClick={() => void handleCopyAll()}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
          >
            <Copy className="w-3.5 h-3.5" />
            复制全文
          </button>
          <button
            type="button"
            onClick={handleDownload}
            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Download className="w-3.5 h-3.5" />
            下载文件
          </button>
        </div>
      </div>

      <div ref={hostRef} className="flex-1 min-h-0 overflow-hidden" />
    </div>
  );
}
