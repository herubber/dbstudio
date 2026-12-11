import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Bookmark,
  CheckCircle2,
  Clock,
  Copy,
  FilePlus2,
  Plus,
  Search,
  Star,
  Trash2,
  X,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type SQLSnippet } from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { DialectBadge } from '@/shared/ui/DialectBadge';
import { Modal } from '@/shared/ui/Modal';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { openNewQueryTab } from '@/features/connections/sessionActions';

/** SQL 执行历史与常用 SQL 收藏夹侧滑抽屉 */
export function HistoryDrawer() {
  const open = useWorkbenchStore((s) => s.historyDrawerOpen);
  const setOpen = useWorkbenchStore((s) => s.setHistoryDrawerOpen);
  const tabs = useWorkbenchStore((s) => s.tabs);
  const activeTabId = useWorkbenchStore((s) => s.activeTabId);
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const queryClient = useQueryClient();

  const [tabMode, setTabMode] = useState<'history' | 'snippets'>('history');
  const [search, setSearch] = useState('');
  const [editingSnippet, setEditingSnippet] = useState<Partial<SQLSnippet> | null>(null);

  const historyQuery = useQuery({
    queryKey: ['sql-history', search],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/history', {
        params: { query: { q: search || undefined, limit: 150 } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data.items;
    },
    enabled: open && tabMode === 'history',
  });

  const snippetsQuery = useQuery({
    queryKey: ['sql-snippets', search],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/snippets', {
        params: { query: { q: search || undefined } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data.items;
    },
    enabled: open && tabMode === 'snippets',
  });

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
    enabled: open,
  });

  if (!open) return null;

  const insertIntoActiveOrNewTab = (sqlText: string, connId?: string, database?: string) => {
    const activeTab = tabs.find((t) => t.id === activeTabId);
    if (activeTab && (activeTab.kind === 'query' || activeTab.kind === 'table-data')) {
      const sep = activeTab.sql.trim() ? '\n\n' : '';
      updateTab(activeTab.id, { sql: `${activeTab.sql}${sep}${sqlText}` });
      toast.success('已插入当前查询编辑器');
      return;
    }
    const conns = connsQuery.data ?? [];
    const targetConn = conns.find((c) => c.conn_id === connId) ?? conns[0];
    if (!targetConn) {
      void safeCopyText(sqlText);
      toast.info('暂无连接，已复制到剪贴板');
      return;
    }
    openNewQueryTab(targetConn, database || targetConn.database || '', '', sqlText);
    setOpen(false);
    toast.success('已在新查询页签打开');
  };

  const handleClearHistory = async () => {
    const ok = await confirmAction({
      title: '清空 SQL 执行历史',
      message: '确认清空所有已记录的 SQL 执行历史？此操作不可撤销。',
      confirmText: '确认清空',
      danger: true,
    });
    if (!ok) return;
    await apiClient.DELETE('/api/v1/history');
    await queryClient.invalidateQueries({ queryKey: ['sql-history'] });
    toast.success('已清空历史记录');
  };

  const handleSaveSnippet = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editingSnippet?.title?.trim() || !editingSnippet?.sql?.trim()) {
      toast.warning('标题和 SQL 内容不能为空');
      return;
    }
    const { error } = await apiClient.POST('/api/v1/snippets', {
      body: {
        id: editingSnippet.id ?? '',
        title: editingSnippet.title.trim(),
        category: editingSnippet.category?.trim() ?? '',
        dialect: editingSnippet.dialect?.trim() ?? '',
        sql: editingSnippet.sql.trim(),
        description: editingSnippet.description?.trim() ?? '',
        updated_at_ms: Date.now(),
      },
    });
    if (error) {
      toast.error('保存收藏失败', extractApiError(error));
      return;
    }
    setEditingSnippet(null);
    await queryClient.invalidateQueries({ queryKey: ['sql-snippets'] });
    toast.success('已保存常用 SQL 片段');
  };

  const handleDeleteSnippet = async (id: string) => {
    const { error } = await apiClient.DELETE('/api/v1/snippets/{snippet_id}', {
      params: { path: { snippet_id: id } },
    });
    if (error) {
      toast.error('删除失败', extractApiError(error));
      return;
    }
    await queryClient.invalidateQueries({ queryKey: ['sql-snippets'] });
    toast.info('已删除收藏片段');
  };

  return (
    <>
      <div className="fixed inset-y-0 right-0 z-40 w-[460px] max-w-[94vw] flex flex-col border-l border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-2xl">
        <div className="flex items-center justify-between px-3.5 py-2.5 border-b border-[var(--border-subtle)]">
          <div className="inline-flex rounded-md border border-[var(--border-subtle)] overflow-hidden text-xs">
            <button
              type="button"
              onClick={() => setTabMode('history')}
              className={`inline-flex items-center gap-1.5 px-3 py-1 cursor-pointer ${
                tabMode === 'history'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              <Clock className="w-3.5 h-3.5" />
              执行历史
            </button>
            <button
              type="button"
              onClick={() => setTabMode('snippets')}
              className={`inline-flex items-center gap-1.5 px-3 py-1 border-l border-[var(--border-subtle)] cursor-pointer ${
                tabMode === 'snippets'
                  ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                  : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              <Bookmark className="w-3.5 h-3.5 text-[var(--accent-warning)]" />
              常用收藏
            </button>
          </div>

          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label="关闭历史抽屉"
            title="关闭历史抽屉"
            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        <div className="flex items-center gap-2 px-3 py-2 border-b border-[var(--border-subtle)]">
          <div className="relative flex-1">
            <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
            <input
              type="text"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={tabMode === 'history' ? '搜索历史 SQL / 连接 / 库名...' : '搜索收藏片段标题或内容...'}
              className="w-full pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] text-xs focus:outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
          {tabMode === 'history' ? (
            <button
              type="button"
              onClick={() => void handleClearHistory()}
              className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer shrink-0"
              title="清空全部历史"
            >
              <Trash2 className="w-3.5 h-3.5" />
              清空
            </button>
          ) : (
            <button
              type="button"
              onClick={() => setEditingSnippet({ title: '', category: '常用', sql: '' })}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded text-xs bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer shrink-0"
            >
              <Plus className="w-3.5 h-3.5" />
              新建片段
            </button>
          )}
        </div>

        <div className="flex-1 min-h-0 overflow-y-auto p-3 space-y-2">
          {tabMode === 'history' ? (
            (historyQuery.data ?? []).length === 0 ? (
              <div className="py-12 text-center text-xs text-[var(--text-muted)]">
                暂无 SQL 执行历史，运行任意 SQL 后将自动在此留痕
              </div>
            ) : (
              (historyQuery.data ?? []).map((item) => (
                <div
                  key={item.id}
                  className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:border-[var(--border-strong)] space-y-1.5"
                >
                  <div className="flex items-center justify-between gap-2 text-[11px]">
                    <div className="flex items-center gap-1.5 min-w-0">
                      {item.status === 'ok' ? (
                        <CheckCircle2 className="w-3.5 h-3.5 text-[var(--accent-success)] shrink-0" />
                      ) : (
                        <XCircle className="w-3.5 h-3.5 text-[var(--accent-danger)] shrink-0" />
                      )}
                      {item.dialect && <DialectBadge driver={item.dialect} size="xs" />}
                      <span className="truncate font-medium">
                        {item.conn_name || item.dialect || 'SQL'}
                        {item.database ? ` · ${item.database}` : ''}
                      </span>
                    </div>
                    <span className="text-[var(--text-muted)] font-mono-code shrink-0">
                      {item.duration_ms}ms · {new Date(item.executed_at_ms).toLocaleTimeString()}
                    </span>
                  </div>

                  <pre className="font-mono-code text-xs text-[var(--text-primary)] whitespace-pre-wrap break-all line-clamp-4 m-0">
                    {item.sql}
                  </pre>

                  <div className="flex items-center justify-end gap-1.5 pt-1">
                    <button
                      type="button"
                      onClick={() => insertIntoActiveOrNewTab(item.sql, item.conn_id, item.database)}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                    >
                      <FilePlus2 className="w-3 h-3 text-[var(--accent-primary)]" />
                      插入编辑器
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setEditingSnippet({
                          title: item.sql.slice(0, 28).replace(/\s+/g, ' '),
                          category: '历史收藏',
                          dialect: item.dialect,
                          sql: item.sql,
                        });
                        setTabMode('snippets');
                      }}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                    >
                      <Star className="w-3 h-3 text-[var(--accent-warning)]" />
                      收藏
                    </button>
                    <button
                      type="button"
                      onClick={async () => {
                        if (await safeCopyText(item.sql)) toast.success('已复制 SQL');
                      }}
                      className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                      title="复制"
                    >
                      <Copy className="w-3 h-3" />
                    </button>
                  </div>
                </div>
              ))
            )
          ) : (snippetsQuery.data ?? []).length === 0 ? (
            <div className="py-12 text-center text-xs text-[var(--text-muted)]">
              暂无收藏片段，点击「新建片段」或从历史记录一键收藏常用 SQL
            </div>
          ) : (
            (snippetsQuery.data ?? []).map((snp) => (
              <div
                key={snp.id || snp.title}
                className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] hover:border-[var(--border-strong)] space-y-1.5"
              >
                <div className="flex items-center justify-between gap-2 text-xs">
                  <div className="font-semibold truncate">{snp.title}</div>
                  {snp.category && (
                    <span className="px-1.5 py-0.5 rounded bg-[var(--bg-elevated)] text-[10px] text-[var(--text-secondary)] shrink-0">
                      {snp.category}
                    </span>
                  )}
                </div>
                {snp.description && (
                  <div className="text-[11px] text-[var(--text-secondary)]">{snp.description}</div>
                )}
                <pre className="font-mono-code text-xs text-[var(--text-primary)] whitespace-pre-wrap break-all line-clamp-4 m-0">
                  {snp.sql}
                </pre>
                <div className="flex items-center justify-end gap-1.5 pt-1">
                  <button
                    type="button"
                    onClick={() => insertIntoActiveOrNewTab(snp.sql)}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                  >
                    <FilePlus2 className="w-3 h-3 text-[var(--accent-primary)]" />
                    插入编辑器
                  </button>
                  <button
                    type="button"
                    onClick={() => setEditingSnippet(snp)}
                    className="px-2 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                  >
                    编辑
                  </button>
                  <button
                    type="button"
                    onClick={() => snp.id && void handleDeleteSnippet(snp.id)}
                    className="p-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--accent-danger)] cursor-pointer"
                    title="删除"
                  >
                    <Trash2 className="w-3 h-3" />
                  </button>
                </div>
              </div>
            ))
          )}
        </div>
      </div>

      <Modal
        open={editingSnippet !== null}
        onOpenChange={(isOpen) => {
          if (!isOpen) setEditingSnippet(null);
        }}
        title={editingSnippet?.id ? '编辑 SQL 收藏片段' : '新建 SQL 收藏片段'}
        widthClass="max-w-xl"
      >
        <form onSubmit={(e) => void handleSaveSnippet(e)} className="space-y-3 text-xs">
          <div className="grid grid-cols-12 gap-2">
            <label className="col-span-8 space-y-1">
              <span className="text-[var(--text-secondary)]">片段标题</span>
              <input
                type="text"
                required
                value={editingSnippet?.title ?? ''}
                onChange={(e) => setEditingSnippet((p) => ({ ...p, title: e.target.value }))}
                placeholder="如：查询慢 SQL Top 20"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
              />
            </label>
            <label className="col-span-4 space-y-1">
              <span className="text-[var(--text-secondary)]">分组</span>
              <input
                type="text"
                value={editingSnippet?.category ?? ''}
                onChange={(e) => setEditingSnippet((p) => ({ ...p, category: e.target.value }))}
                placeholder="常用 / 运维"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
              />
            </label>
          </div>
          <label className="block space-y-1">
            <span className="text-[var(--text-secondary)]">SQL 内容</span>
            <textarea
              required
              rows={7}
              value={editingSnippet?.sql ?? ''}
              onChange={(e) => setEditingSnippet((p) => ({ ...p, sql: e.target.value }))}
              className="w-full p-2.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
            />
          </label>
          <div className="flex justify-end gap-2">
            <button
              type="button"
              onClick={() => setEditingSnippet(null)}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="submit"
              className="px-3.5 py-1.5 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
            >
              保存片段
            </button>
          </div>
        </form>
      </Modal>
    </>
  );
}
