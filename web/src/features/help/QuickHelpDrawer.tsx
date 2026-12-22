import { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  BookOpen,
  CheckCircle2,
  Copy,
  HelpCircle,
  Search,
  X,
} from 'lucide-react';
import { useWorkbenchStore } from '@/entities/workbench/store';
import { safeCopyText } from '@/shared/lib/clipboard';
import { toast } from '@/shared/ui/Toast';
import { HELP_CATEGORIES, HELP_TOPICS, type HelpCategory, type HelpTopic } from './helpTopics';

interface QuickHelpButtonProps {
  topicId: string;
  label?: string;
  title?: string;
  className?: string;
}

/** 可嵌入任意复杂工作区/设置项旁的上下文快捷帮助直达按钮 */
export function QuickHelpButton({
  topicId,
  label,
  title = '查看快捷帮助与对比说明',
  className = '',
}: QuickHelpButtonProps) {
  const openQuickHelp = useWorkbenchStore((s) => s.openQuickHelp);
  return (
    <button
      type="button"
      onClick={(e) => {
        e.stopPropagation();
        openQuickHelp(topicId);
      }}
      title={title}
      className={`inline-flex items-center gap-1 text-[11px] text-sky-400 hover:text-sky-300 hover:underline cursor-pointer ${className}`}
    >
      <HelpCircle className="w-3.5 h-3.5 shrink-0" />
      {label && <span>{label}</span>}
    </button>
  );
}

/** 全局离线快捷帮助抽屉：关键词检索 + 分类导航 + 真值对比表 + 避坑提示 + 一键复制配置 */
export function QuickHelpDrawer() {
  const open = useWorkbenchStore((s) => s.helpDrawerOpen);
  const topicId = useWorkbenchStore((s) => s.helpTopicId);
  const openQuickHelp = useWorkbenchStore((s) => s.openQuickHelp);
  const closeQuickHelp = useWorkbenchStore((s) => s.closeQuickHelp);

  const [query, setQuery] = useState('');
  const [selectedCat, setSelectedCat] = useState<HelpCategory | 'all'>('all');

  // 当外部通过上下文按钮直达某个主题时，重置搜索词与分类以便立即可见
  useEffect(() => {
    if (open && topicId) {
      setQuery('');
      setSelectedCat('all');
    }
  }, [open, topicId]);

  // ESC 关闭抽屉
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        closeQuickHelp();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, closeQuickHelp]);

  const filteredTopics = useMemo(() => {
    const q = query.trim().toLowerCase();
    return HELP_TOPICS.filter((t) => {
      if (selectedCat !== 'all' && t.category !== selectedCat) return false;
      if (!q) return true;
      const haystack = [
        t.title,
        t.summary,
        t.badge,
        ...t.keywords,
        ...t.keyTakeaways,
        ...(t.pitfalls ?? []),
      ]
        .join(' ')
        .toLowerCase();
      return haystack.includes(q);
    });
  }, [query, selectedCat]);

  const activeTopic: HelpTopic | undefined = useMemo(() => {
    if (filteredTopics.length === 0) return undefined;
    return filteredTopics.find((t) => t.id === topicId) ?? filteredTopics[0];
  }, [filteredTopics, topicId]);

  if (!open) return null;

  return (
    <div
      data-testid="quick-help-drawer"
      className="fixed inset-y-0 right-0 z-50 w-full max-w-[780px] bg-[var(--bg-surface)] border-l border-[var(--border-strong)] shadow-2xl flex flex-col"
    >
      {/* 头部标题与搜索栏 */}
      <div className="px-4 py-3 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/70 shrink-0 space-y-2.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <BookOpen className="w-4 h-4 text-sky-400" />
            <span className="text-sm font-semibold">DBStudio 快捷帮助中心</span>
            <span className="px-1.5 py-0.5 rounded text-[10px] bg-sky-500/15 text-sky-400">
              对比速查 · 全离线
            </span>
          </div>
          <div className="flex items-center gap-2">
            <span className="text-[11px] text-[var(--text-muted)] hidden sm:inline">
              快捷键 F1 开关
            </span>
            <button
              type="button"
              onClick={closeQuickHelp}
              className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
              title="关闭 (Esc)"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>

        {/* 关键词实时搜索 */}
        <div className="relative">
          <Search className="w-3.5 h-3.5 text-[var(--text-muted)] absolute left-2.5 top-1/2 -translate-y-1/2" />
          <input
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜索关键词：时区、墙钟、-480、time_shift、断点、Nginx 重连、回滚..."
            className="w-full pl-8 pr-3 py-1.5 text-xs rounded-md border border-[var(--border-subtle)] bg-[var(--bg-canvas)] text-[var(--text-primary)] focus:outline-none focus:border-[var(--accent-primary)]"
          />
        </div>

        {/* 分类筛选条 */}
        <div className="flex flex-wrap items-center gap-1">
          <button
            type="button"
            onClick={() => setSelectedCat('all')}
            className={`px-2 py-0.5 rounded text-[11px] cursor-pointer ${
              selectedCat === 'all'
                ? 'bg-[var(--accent-primary)] text-white font-medium'
                : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            }`}
          >
            全部 ({HELP_TOPICS.length})
          </button>
          {HELP_CATEGORIES.map((cat) => (
            <button
              key={cat.id}
              type="button"
              onClick={() => setSelectedCat(cat.id)}
              className={`px-2 py-0.5 rounded text-[11px] cursor-pointer ${
                selectedCat === cat.id
                  ? 'bg-[var(--accent-primary)] text-white font-medium'
                  : 'bg-[var(--bg-canvas)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
              }`}
            >
              {cat.label}
            </button>
          ))}
        </div>
      </div>

      {/* 主体：左主题目录 + 右对比详情 */}
      <div className="flex-1 min-h-0 flex overflow-hidden">
        {/* 左侧目录 */}
        <div className="w-[215px] shrink-0 border-r border-[var(--border-subtle)] overflow-y-auto p-2 space-y-1 bg-[var(--bg-canvas)]/50">
          {filteredTopics.length === 0 ? (
            <div className="text-xs text-[var(--text-muted)] px-2 py-4 text-center">
              未匹配到帮助主题
            </div>
          ) : (
            filteredTopics.map((t) => {
              const isSelected = activeTopic?.id === t.id;
              return (
                <button
                  key={t.id}
                  type="button"
                  onClick={() => openQuickHelp(t.id)}
                  className={`w-full text-left px-2.5 py-2 rounded-lg text-xs transition-colors cursor-pointer space-y-1 ${
                    isSelected
                      ? 'bg-[var(--accent-primary)]/15 text-[var(--text-primary)] border border-[var(--accent-primary)]/40 font-medium'
                      : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] border border-transparent'
                  }`}
                >
                  <div className="leading-snug">{t.title}</div>
                  <div className="text-[10px] text-[var(--text-muted)]">{t.badge}</div>
                </button>
              );
            })
          )}
        </div>

        {/* 右侧主题内容 */}
        <div className="flex-1 min-w-0 overflow-y-auto p-4 space-y-4">
          {activeTopic ? (
            <>
              <div className="space-y-1.5">
                <div className="flex items-center gap-2">
                  <h2 className="text-base font-bold text-[var(--text-primary)]">
                    {activeTopic.title}
                  </h2>
                  <span className="px-1.5 py-0.5 rounded text-[10px] font-medium bg-amber-500/15 text-amber-400">
                    {activeTopic.badge}
                  </span>
                </div>
                <p className="text-xs text-[var(--text-secondary)] leading-relaxed">
                  {activeTopic.summary}
                </p>
              </div>

              {/* 核心结论 */}
              <div className="p-3 rounded-lg bg-emerald-500/10 border border-emerald-500/25 space-y-1.5">
                <div className="text-xs font-semibold text-emerald-400 flex items-center gap-1.5">
                  <CheckCircle2 className="w-3.5 h-3.5" />
                  核心结论与选型要点
                </div>
                <ul className="space-y-1 text-xs text-[var(--text-primary)] leading-relaxed list-disc pl-4">
                  {activeTopic.keyTakeaways.map((item, idx) => (
                    <li key={idx}>{item}</li>
                  ))}
                </ul>
              </div>

              {/* 真值 / 维度对比表 */}
              {activeTopic.tables?.map((tbl, ti) => (
                <div key={ti} className="space-y-1.5">
                  {tbl.title && (
                    <div className="text-xs font-semibold text-[var(--text-primary)]">
                      {tbl.title}
                    </div>
                  )}
                  <div className="overflow-x-auto rounded-lg border border-[var(--border-subtle)]">
                    <table className="w-full border-collapse text-xs">
                      <thead className="bg-[var(--bg-elevated)]">
                        <tr>
                          {tbl.headers.map((h, hi) => (
                            <th
                              key={hi}
                              className="px-2.5 py-1.5 text-left font-semibold text-[var(--text-secondary)] border-b border-[var(--border-subtle)] whitespace-nowrap"
                            >
                              {h}
                            </th>
                          ))}
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-[var(--border-subtle)]/70">
                        {tbl.rows.map((row, ri) => (
                          <tr key={ri} className="hover:bg-[var(--bg-hover)]/60">
                            {row.map((cell, ci) => (
                              <td
                                key={ci}
                                className={`px-2.5 py-1.5 align-top leading-relaxed ${
                                  ci === 0 ? 'font-medium text-[var(--text-primary)]' : 'text-[var(--text-secondary)]'
                                }`}
                              >
                                {cell}
                              </td>
                            ))}
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>
              ))}

              {/* 避坑警示 */}
              {activeTopic.pitfalls && activeTopic.pitfalls.length > 0 && (
                <div className="p-3 rounded-lg bg-amber-500/10 border border-amber-500/30 space-y-1.5">
                  <div className="text-xs font-semibold text-amber-400 flex items-center gap-1.5">
                    <AlertTriangle className="w-3.5 h-3.5" />
                    常见避坑提示
                  </div>
                  <ul className="space-y-1 text-xs text-[var(--text-primary)] leading-relaxed list-disc pl-4">
                    {activeTopic.pitfalls.map((p, idx) => (
                      <li key={idx}>{p}</li>
                    ))}
                  </ul>
                </div>
              )}

              {/* 一键可复制配置 / SQL 示例 */}
              {activeTopic.snippets?.map((sn, si) => (
                <div key={si} className="space-y-1">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-semibold text-[var(--text-secondary)]">
                      {sn.title}
                    </span>
                    <button
                      type="button"
                      onClick={() => {
                        void safeCopyText(sn.code);
                        toast.success('已复制到剪贴板');
                      }}
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                    >
                      <Copy className="w-3 h-3" /> 复制
                    </button>
                  </div>
                  <pre className="p-2.5 rounded-lg bg-[var(--bg-canvas)] border border-[var(--border-subtle)] font-mono-code text-[11px] overflow-x-auto whitespace-pre leading-relaxed text-[var(--text-primary)]">
                    {sn.code}
                  </pre>
                </div>
              ))}
            </>
          ) : (
            <div className="text-xs text-[var(--text-muted)] py-8 text-center">
              请从左侧选择一个帮助主题，或在上方搜索关键词
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
