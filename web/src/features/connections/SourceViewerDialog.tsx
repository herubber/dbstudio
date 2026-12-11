import { useEffect, useRef } from 'react';
import { EditorState } from '@codemirror/state';
import { EditorView, lineNumbers } from '@codemirror/view';
import { Copy, FilePlus2 } from 'lucide-react';
import { Modal } from '@/shared/ui/Modal';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { buildEditorTheme, buildSqlLanguageExtension } from '@/features/query-workspace/sqlDialectExt';
import { openNewQueryTab } from './sessionActions';
import { useQuery } from '@tanstack/react-query';
import { apiClient } from '@/shared/api/client';
import { extractApiError } from '@/shared/api/types';

/** 只读 CodeMirror 6 源码查看弹窗（视图 / 函数 / 存储过程 / 触发器 DDL 展示） */
export function SourceViewerDialog() {
  const viewer = useWorkbenchStore((s) => s.sourceViewer);
  const closeViewer = useWorkbenchStore((s) => s.closeSourceViewer);
  const theme = useWorkbenchStore((s) => s.theme);
  const tabs = useWorkbenchStore((s) => s.tabs);
  const activeTabId = useWorkbenchStore((s) => s.activeTabId);

  const containerRef = useRef<HTMLDivElement | null>(null);
  const viewRef = useRef<EditorView | null>(null);

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
    enabled: viewer.open,
  });

  useEffect(() => {
    if (!viewer.open) return;
    // 等待 Radix Portal 挂载 DOM
    const timer = window.setTimeout(() => {
      if (!containerRef.current) return;
      viewRef.current?.destroy();
      const state = EditorState.create({
        doc: viewer.sql,
        extensions: [
          lineNumbers(),
          EditorState.readOnly.of(true),
          EditorView.editable.of(false),
          EditorView.lineWrapping,
          buildSqlLanguageExtension(viewer.dialect),
          buildEditorTheme(theme),
        ],
      });
      viewRef.current = new EditorView({
        state,
        parent: containerRef.current,
      });
    }, 0);

    return () => {
      window.clearTimeout(timer);
      viewRef.current?.destroy();
      viewRef.current = null;
    };
  }, [viewer.open, viewer.sql, viewer.dialect, theme]);

  const handleCopy = async () => {
    const ok = await safeCopyText(viewer.sql);
    if (ok) toast.success('已复制到剪贴板');
    else toast.error('浏览器限制写入剪贴板，可点击「发送到新查询页签」或手动选中复制');
  };

  const handleSendToQuery = () => {
    const activeTab = tabs.find((t) => t.id === activeTabId);
    const conns = connsQuery.data ?? [];
    const targetConn =
      (activeTab ? conns.find((c) => c.conn_id === activeTab.connId) : undefined) ??
      conns.find((c) => c.driver === viewer.dialect) ??
      conns[0];

    if (!targetConn) {
      toast.warning('暂无可用连接', '请先新建数据库连接后再发送到查询页签');
      return;
    }
    openNewQueryTab(targetConn, activeTab?.database ?? targetConn.database ?? '', activeTab?.schema ?? '', viewer.sql);
    closeViewer();
    toast.info('已在新查询页签打开源码');
  };

  return (
    <Modal
      open={viewer.open}
      onOpenChange={(open) => {
        if (!open) closeViewer();
      }}
      title={viewer.title || '对象定义源码'}
      description={`方言：${viewer.dialect || 'sql'} · 只读视图`}
      widthClass="max-w-4xl"
    >
      <div className="flex flex-col gap-3">
        <div
          ref={containerRef}
          className="h-[52vh] min-h-[260px] rounded-lg border border-[var(--border-subtle)] overflow-hidden"
        />
        <div className="flex items-center justify-end gap-2">
          <button
            type="button"
            onClick={handleCopy}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-xs cursor-pointer"
          >
            <Copy className="w-3.5 h-3.5" />
            复制全文
          </button>
          <button
            type="button"
            onClick={handleSendToQuery}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-xs font-medium cursor-pointer"
          >
            <FilePlus2 className="w-3.5 h-3.5" />
            发送到新查询页签
          </button>
        </div>
      </div>
    </Modal>
  );
}
