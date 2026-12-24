import { hoverTooltip, type EditorView, type Tooltip } from '@codemirror/view';
import type { Extension } from '@codemirror/state';
import { apiClient } from '@/shared/api/client';
import {
  lookupCallableDoc,
  renderRichDocCard,
  utf16ToUtf8Bytes,
  type EditorContextSnapshot,
  type EvaluatedDialectPack,
} from './dialectKnowledge';

export interface HoverHelpSource {
  getSessionId: () => string;
  isSessionOpen: () => boolean;
  getSchema: () => string;
  getPack: () => EvaluatedDialectPack | null;
  getEditorContext: () => EditorContextSnapshot | null;
}

function wordBoundsAt(docText: string, pos: number): { from: number; to: number; word: string } | null {
  const isIdent = (ch: string) => /[A-Za-z0-9_$\u4e00-\u9fa5@]/.test(ch);
  let from = pos;
  while (from > 0 && isIdent(docText[from - 1])) from--;
  let to = pos;
  while (to < docText.length && isIdent(docText[to])) to++;
  if (from === to) return null;
  return { from, to, word: docText.slice(from, to) };
}

/** 高频纯 SQL 子句关键字：悬停时无需打后端 /api/v1/query/hover，避免无谓查库与网络抖动 */
const SKIP_HOVER_KEYWORDS = new Set([
  'SELECT', 'FROM', 'WHERE', 'AND', 'OR', 'NOT', 'IN', 'IS', 'NULL', 'TRUE', 'FALSE',
  'AS', 'ON', 'BY', 'JOIN', 'LEFT', 'RIGHT', 'INNER', 'OUTER', 'FULL', 'CROSS', 'NATURAL',
  'GROUP', 'ORDER', 'HAVING', 'LIMIT', 'OFFSET', 'FETCH', 'NEXT', 'ONLY', 'ROWS', 'ASC', 'DESC',
  'UNION', 'INTERSECT', 'EXCEPT', 'ALL', 'DISTINCT', 'INTO', 'VALUES', 'SET', 'UPDATE',
  'DELETE', 'INSERT', 'CREATE', 'ALTER', 'DROP', 'TABLE', 'VIEW', 'INDEX', 'SCHEMA',
  'DATABASE', 'CASE', 'WHEN', 'THEN', 'ELSE', 'END', 'LIKE', 'ILIKE', 'BETWEEN', 'EXISTS',
  'WITH', 'RECURSIVE', 'BEGIN', 'COMMIT', 'ROLLBACK', 'EXPLAIN', 'ANALYZE', 'RETURNING',
]);

/**
 * 上下文富文本 Hover 扩展（双轨零延迟）：
 * - 已连库时优先调后端 `/api/v1/query/hover` 解析表/视图/别名/列/外键指向/CTE/存储过程/内置函数；
 * - 未连库或后端未命中时，0ms 本地读取方言知识包展示函数签名、中文用法、示例与避坑卡片。
 */
export function buildSqlHoverTooltip(source: HoverHelpSource): Extension {
  return hoverTooltip(
    async (view: EditorView, pos: number): Promise<Tooltip | null> => {
      const docText = view.state.doc.toString();
      const bounds = wordBoundsAt(docText, pos);
      if (!bounds || bounds.word.length < 2) return null;

      const upperWord = bounds.word.toUpperCase();
      // 跳过纯数字字面量及常见非函数 SQL 保留字（无函数文档时直接返回，节省网络和数据库锁）
      if (/^\d+$/.test(bounds.word)) return null;

      const pack = source.getPack();
      const editorCtx = source.getEditorContext();

      if (SKIP_HOVER_KEYWORDS.has(upperWord)) {
        const callable = lookupCallableDoc(pack, editorCtx, bounds.word);
        if (!callable) return null;
      }

      // 若已连接会话，请求服务端语义 Hover（含真实表结构、外键指向与存储过程签名）
      if (source.isSessionOpen() && source.getSessionId()) {
        try {
          const { data, error } = await apiClient.POST('/api/v1/query/hover', {
            body: {
              session_id: source.getSessionId(),
              sql: docText,
              cursor_pos: utf16ToUtf8Bytes(docText, pos),
              schema: source.getSchema() || undefined,
            },
          });
          if (!error && data && data.found) {
            return {
              pos: bounds.from,
              end: bounds.to,
              above: true,
              create: () => ({
                dom: renderRichDocCard({
                  title: data.title || bounds.word,
                  subtitle: data.subtitle,
                  signature: data.signature,
                  returns: data.returns,
                  summary: data.summary,
                  badges: data.badges,
                  params: data.params,
                  details: data.details,
                  example: data.example,
                  pitfall: data.pitfall,
                  versionNote: data.version_note,
                  deprecated: data.deprecated,
                }),
              }),
            };
          }
        } catch {
          // 网络抖动时静默降级至本地 0ms 方言知识包
        }
      }

      // 本地 0ms 知识包兜底（函数 / 存储过程 / 活体自省扩展 / 数据类型）
      const callable = lookupCallableDoc(pack, editorCtx, bounds.word);
      if (callable) {
        const ov = callable.overloads[0];
        return {
          pos: bounds.from,
          end: bounds.to,
          above: true,
          create: () => ({
            dom: renderRichDocCard({
              title: callable.name,
              subtitle: callable.subtitle,
              signature: ov?.signature,
              returns: ov?.returns,
              summary: callable.summary,
              badges: callable.badges,
              params: ov?.params,
              example: callable.example,
              pitfall: callable.pitfall,
              versionNote: callable.versionNote,
              deprecated: callable.deprecated,
            }),
          }),
        };
      }

      const upper = bounds.word.toUpperCase();
      if (pack?.data_types?.includes(upper)) {
        return {
          pos: bounds.from,
          end: bounds.to,
          above: true,
          create: () => ({
            dom: renderRichDocCard({
              title: upper,
              subtitle: `${pack.dialect_name} 数据类型`,
              badges: ['DATA TYPE'],
            }),
          }),
        };
      }

      return null;
    },
    { hoverTime: 260 },
  );
}
