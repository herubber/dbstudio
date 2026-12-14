import { useMemo, useState } from 'react';
import { BookOpen, Code2, Cpu, Search, Sparkles, X } from 'lucide-react';
import type { EditorContextSnapshot, EvaluatedDialectPack } from './dialectKnowledge';

interface DialectReferenceDrawerProps {
  open: boolean;
  onClose: () => void;
  pack: EvaluatedDialectPack | null;
  editorCtx: EditorContextSnapshot | null;
  onInsertSnippet: (rawTemplate: string, isSnippet: boolean) => void;
}

type FilterTab = 'all' | 'snippets' | 'routines' | 'aggregate' | 'window' | 'datetime' | 'string' | 'json' | 'math' | 'live';

const FILTER_TABS: { id: FilterTab; label: string }[] = [
  { id: 'all', label: '全部函数' },
  { id: 'snippets', label: '语法模板' },
  { id: 'routines', label: '存储过程/UDF' },
  { id: 'string', label: '字符串' },
  { id: 'datetime', label: '日期时间' },
  { id: 'aggregate', label: '聚合' },
  { id: 'window', label: '窗口' },
  { id: 'json', label: 'JSON' },
  { id: 'math', label: '数学' },
  { id: 'live', label: '活体自省' },
];

/**
 * 方言函数 / 存储过程 / SQL 语法模板速查抽屉（Alt+K）：
 * 支持按当前连接的精确方言与服务器版本检索，点击条目即以参数占位符形式插入光标处。
 */
export function DialectReferenceDrawer({
  open,
  onClose,
  pack,
  editorCtx,
  onInsertSnippet,
}: DialectReferenceDrawerProps) {
  const [query, setQuery] = useState('');
  const [tab, setTab] = useState<FilterTab>('all');

  const qLower = query.trim().toLowerCase();

  const filteredSnippets = useMemo(() => {
    if (!pack?.snippets) return [];
    if (tab !== 'snippets' && tab !== 'all') return [];
    return pack.snippets.filter(
      (s) =>
        !qLower ||
        s.prefix.toLowerCase().includes(qLower) ||
        s.label.toLowerCase().includes(qLower) ||
        (s.doc || '').toLowerCase().includes(qLower),
    );
  }, [pack, tab, qLower]);

  const filteredRoutines = useMemo(() => {
    if (!editorCtx?.routines) return [];
    if (tab !== 'routines') return [];
    return editorCtx.routines.filter(
      (r) =>
        r.kind !== 'trigger' &&
        (!qLower ||
          r.name.toLowerCase().includes(qLower) ||
          (r.signature || '').toLowerCase().includes(qLower) ||
          (r.comment || '').toLowerCase().includes(qLower)),
    );
  }, [editorCtx, tab, qLower]);

  const filteredLiveFns = useMemo(() => {
    if (!editorCtx?.live_functions) return [];
    if (tab !== 'live') return [];
    return editorCtx.live_functions
      .filter(
        (f) =>
          !qLower ||
          f.name.toLowerCase().includes(qLower) ||
          (f.description || '').toLowerCase().includes(qLower) ||
          (f.schema || '').toLowerCase().includes(qLower),
      )
      .slice(0, 120);
  }, [editorCtx, tab, qLower]);

  const filteredFunctions = useMemo(() => {
    if (!pack?.functions) return [];
    if (tab === 'snippets' || tab === 'routines' || tab === 'live') return [];
    return pack.functions
      .filter((fn) => {
        if (tab !== 'all' && fn.category.toLowerCase() !== tab) return false;
        if (!qLower) return true;
        return (
          fn.name.toLowerCase().includes(qLower) ||
          fn.summary.toLowerCase().includes(qLower) ||
          (fn.example || '').toLowerCase().includes(qLower) ||
          (fn.overloads?.[0]?.signature || '').toLowerCase().includes(qLower)
        );
      })
      .slice(0, 120);
  }, [pack, tab, qLower]);

  if (!open) return null;

  const verText = editorCtx?.server_version_short || pack?.server_version_short || '';

  return (
    <div
      className="flex h-full w-80 shrink-0 flex-col border-l text-xs"
      style={{
        backgroundColor: 'var(--bg-surface)',
        borderColor: 'var(--border-subtle)',
        color: 'var(--text-primary)',
      }}
    >
      {/* 顶栏 */}
      <div
        className="flex items-center justify-between border-b px-3 py-2"
        style={{ borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex items-center gap-1.5 font-semibold">
          <BookOpen className="h-3.5 w-3.5 text-blue-400" />
          <span>方言语法速查</span>
          {pack && (
            <span
              className="rounded px-1.5 py-0.5 text-[10px] font-medium"
              style={{ backgroundColor: 'var(--bg-elevated)', color: 'var(--text-secondary)' }}
            >
              {pack.dialect_name}
              {verText ? ` ${verText}` : ''}
            </span>
          )}
        </div>
        <button
          type="button"
          onClick={onClose}
          className="rounded p-0.5 hover:bg-white/10"
          title="关闭速查抽屉 (Alt+K)"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      </div>

      {/* 搜索框 */}
      <div className="border-b p-2" style={{ borderColor: 'var(--border-subtle)' }}>
        <div
          className="flex items-center gap-1.5 rounded border px-2 py-1"
          style={{ backgroundColor: 'var(--bg-canvas)', borderColor: 'var(--border-strong)' }}
        >
          <Search className="h-3.5 w-3.5 shrink-0 opacity-60" />
          <input
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="搜函数名、中文用途、语法模板..."
            className="w-full bg-transparent text-xs outline-none"
            autoFocus
          />
          {query && (
            <button type="button" onClick={() => setQuery('')} className="opacity-60 hover:opacity-100">
              <X className="h-3 w-3" />
            </button>
          )}
        </div>

        {/* 分类胶囊 */}
        <div className="mt-2 flex flex-wrap gap-1">
          {FILTER_TABS.map((t) => {
            const active = tab === t.id;
            return (
              <button
                key={t.id}
                type="button"
                onClick={() => setTab(t.id)}
                className="rounded px-1.5 py-0.5 text-[10.5px] transition-colors"
                style={{
                  backgroundColor: active ? 'var(--accent-primary)' : 'var(--bg-elevated)',
                  color: active ? '#ffffff' : 'var(--text-secondary)',
                }}
              >
                {t.label}
              </button>
            );
          })}
        </div>
      </div>

      {/* 结果列表 */}
      <div className="flex-1 space-y-1.5 overflow-y-auto p-2">
        {tab === 'snippets' &&
          filteredSnippets.map((sn) => (
            <div
              key={sn.prefix}
              className="rounded border p-2 transition-colors hover:border-blue-500/60"
              style={{ backgroundColor: 'var(--bg-canvas)', borderColor: 'var(--border-subtle)' }}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 font-mono font-semibold text-emerald-400">
                  <Sparkles className="h-3 w-3" />
                  <span>{sn.prefix}</span>
                </div>
                <button
                  type="button"
                  onClick={() => onInsertSnippet(sn.insert_text, true)}
                  className="rounded bg-blue-600/80 px-1.5 py-0.5 text-[10px] text-white hover:bg-blue-500"
                >
                  插入
                </button>
              </div>
              <div className="mt-1 text-[11px] font-medium">{sn.label}</div>
              {sn.doc && <div className="mt-0.5 text-[10.5px] opacity-70">{sn.doc}</div>}
            </div>
          ))}

        {tab === 'routines' &&
          (filteredRoutines.length > 0 ? (
            filteredRoutines.map((rt) => (
              <div
                key={`${rt.schema}.${rt.name}.${rt.signature}`}
                className="rounded border p-2 transition-colors hover:border-blue-500/60"
                style={{ backgroundColor: 'var(--bg-canvas)', borderColor: 'var(--border-subtle)' }}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-mono font-semibold text-purple-400">{rt.name}</span>
                  <button
                    type="button"
                    onClick={() => {
                      const placeholders = (rt.params ?? [])
                        .map((p, idx) => `\${${idx + 1}:${p.name}}`)
                        .join(', ');
                      onInsertSnippet(`${rt.name}(${placeholders})`, (rt.params?.length ?? 0) > 0);
                    }}
                    className="shrink-0 rounded bg-blue-600/80 px-1.5 py-0.5 text-[10px] text-white hover:bg-blue-500"
                  >
                    插入
                  </button>
                </div>
                <div className="mt-1 truncate font-mono text-[10.5px] text-sky-400">
                  {rt.signature || `${rt.name}()`}
                  {rt.return_type ? ` → ${rt.return_type}` : ''}
                </div>
                {rt.comment && <div className="mt-0.5 text-[10.5px] opacity-75">{rt.comment}</div>}
              </div>
            ))
          ) : (
            <div className="py-6 text-center opacity-60">当前库暂无用户存储过程或自定义函数</div>
          ))}

        {tab === 'live' &&
          (filteredLiveFns.length > 0 ? (
            filteredLiveFns.map((lf, idx) => (
              <div
                key={`${lf.name}-${idx}`}
                className="rounded border p-2 transition-colors hover:border-blue-500/60"
                style={{ backgroundColor: 'var(--bg-canvas)', borderColor: 'var(--border-subtle)' }}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1 truncate font-mono font-semibold text-cyan-400">
                    <Cpu className="h-3 w-3 shrink-0" />
                    <span className="truncate">{lf.name}</span>
                  </div>
                  <button
                    type="button"
                    onClick={() => onInsertSnippet(`${lf.name}(\${1:arg})`, true)}
                    className="shrink-0 rounded bg-blue-600/80 px-1.5 py-0.5 text-[10px] text-white hover:bg-blue-500"
                  >
                    插入
                  </button>
                </div>
                {lf.signature && (
                  <div className="mt-1 truncate font-mono text-[10.5px] opacity-80">{lf.signature}</div>
                )}
                {lf.description && <div className="mt-0.5 text-[10.5px] opacity-70">{lf.description}</div>}
              </div>
            ))
          ) : (
            <div className="py-6 text-center opacity-60">当前实例未发现额外活体自省扩展函数</div>
          ))}

        {filteredFunctions.map((fn) => {
          const ov = fn.overloads?.[0];
          return (
            <div
              key={fn.name}
              className="rounded border p-2 transition-colors hover:border-blue-500/60"
              style={{
                backgroundColor: 'var(--bg-canvas)',
                borderColor: 'var(--border-subtle)',
                opacity: fn.is_deprecated_or_unsupported ? 0.65 : 1,
              }}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-1.5">
                  <Code2 className="h-3 w-3 shrink-0 text-purple-400" />
                  <span
                    className={`truncate font-mono font-semibold ${fn.is_deprecated_or_unsupported ? 'line-through' : ''}`}
                  >
                    {fn.name}
                  </span>
                  {fn.since && (
                    <span className="shrink-0 rounded bg-white/10 px-1 text-[9.5px] opacity-80">
                      {fn.since}+
                    </span>
                  )}
                </div>
                <button
                  type="button"
                  onClick={() => onInsertSnippet(ov?.insert_text || `${fn.name}()`, (ov?.insert_text || '').includes('${'))}
                  className="shrink-0 rounded bg-blue-600/80 px-1.5 py-0.5 text-[10px] text-white hover:bg-blue-500"
                >
                  插入
                </button>
              </div>
              {fn.version_note && (
                <div className="mt-1 text-[10px] text-amber-400">⚠ {fn.version_note}</div>
              )}
              {ov?.signature && (
                <div className="mt-1 truncate font-mono text-[10.5px] text-sky-400">
                  {ov.signature}
                  {ov.returns ? ` → ${ov.returns}` : ''}
                </div>
              )}
              {fn.summary && <div className="mt-0.5 text-[11px] opacity-85">{fn.summary}</div>}
              {fn.pitfall && (
                <div className="mt-1 rounded bg-red-500/10 px-1.5 py-1 text-[10px] text-red-300">
                  💡 {fn.pitfall}
                </div>
              )}
            </div>
          );
        })}

        {tab === 'all' && filteredFunctions.length === 0 && filteredSnippets.length === 0 && (
          <div className="py-8 text-center opacity-60">未匹配到相关函数或模板</div>
        )}
      </div>

      {/* 底部统计条 */}
      <div
        className="flex items-center justify-between border-t px-3 py-1.5 text-[10.5px] opacity-75"
        style={{ borderColor: 'var(--border-subtle)' }}
      >
        <span>内置 {pack?.functions?.length ?? 0} 函数 · {pack?.snippets?.length ?? 0} 模板</span>
        <span>
          自省 {editorCtx?.live_functions?.length ?? 0} 扩展 · {editorCtx?.routines?.filter((r) => r.kind !== 'trigger').length ?? 0} 过程
        </span>
      </div>
    </div>
  );
}
