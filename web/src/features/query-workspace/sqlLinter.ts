import { linter, type Diagnostic } from '@codemirror/lint';
import type { EditorView } from '@codemirror/view';
import type { Extension } from '@codemirror/state';
import { apiClient } from '@/shared/api/client';
import { utf8BytesToUtf16 } from './dialectKnowledge';

export interface SqlLinterSource {
  isEnabled: () => boolean;
  getSessionId: () => string;
  isSessionOpen: () => boolean;
  getSchema: () => string;
  onDiagnosticsChange?: (summary: { errors: number; warnings: number; infos: number }) => void;
  onExpandStar?: (view: EditorView, posUtf16: number) => Promise<void>;
}

/**
 * 轻量防抖跨方言静态诊断 Linter：
 * - 检查未闭合括号/引号、无 WHERE 高危 UPDATE/DELETE、低版本不兼容函数、未知表
 * - 为 `SELECT *` / `alias.*` 提供一键 Quick Fix 按钮，原地展开为完整列清单
 */
export function buildSqlLinter(source: SqlLinterSource): Extension {
  return linter(
    async (view: EditorView): Promise<Diagnostic[]> => {
      if (!source.isEnabled() || !source.isSessionOpen() || !source.getSessionId()) {
        source.onDiagnosticsChange?.({ errors: 0, warnings: 0, infos: 0 });
        return [];
      }
      const docText = view.state.doc.toString();
      if (!docText.trim()) {
        source.onDiagnosticsChange?.({ errors: 0, warnings: 0, infos: 0 });
        return [];
      }

      try {
        const { data, error } = await apiClient.POST('/api/v1/query/diagnose', {
          body: {
            session_id: source.getSessionId(),
            sql: docText,
            schema: source.getSchema() || undefined,
          },
        });
        if (error || !data || !data.diagnostics) {
          return [];
        }

        let errors = 0;
        let warnings = 0;
        let infos = 0;
        const docLen = docText.length;
        const out: Diagnostic[] = [];

        for (const d of data.diagnostics) {
          const from = Math.max(0, Math.min(docLen, utf8BytesToUtf16(docText, d.from)));
          const to = Math.max(from, Math.min(docLen, utf8BytesToUtf16(docText, d.to)));
          const severity: Diagnostic['severity'] =
            d.severity === 'error'
              ? 'error'
              : d.severity === 'warning'
                ? 'warning'
                : d.severity === 'hint'
                  ? 'hint'
                  : 'info';

          if (severity === 'error') errors++;
          else if (severity === 'warning') warnings++;
          else if (severity === 'info') infos++;

          const item: Diagnostic = {
            from,
            to: to > from ? to : Math.min(docLen, from + 1),
            severity,
            source: 'DBStudio',
            message: d.message,
          };

          if (d.code === 'EXPAND_STAR' && source.onExpandStar) {
            const expandCb = source.onExpandStar;
            item.actions = [
              {
                name: '展开完整列清单',
                apply: (v) => {
                  void expandCb(v, from);
                },
              },
            ];
          }
          out.push(item);
        }

        source.onDiagnosticsChange?.({ errors, warnings, infos });
        return out;
      } catch {
        return [];
      }
    },
    { delay: 550 },
  );
}
