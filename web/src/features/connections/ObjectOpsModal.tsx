import { useEffect, useState } from 'react';
import { AlertTriangle, Check, Code2, Loader2 } from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError, type DDLPlan } from '@/shared/api/types';
import { Modal } from '@/shared/ui/Modal';
import { toast } from '@/shared/ui/Toast';

export type ObjectOpAction =
  | 'create_database'
  | 'drop_database'
  | 'create_schema'
  | 'drop_schema'
  | 'rename_table'
  | 'truncate_table'
  | 'duplicate_table_structure'
  | 'drop_object';

export interface ObjectOpTarget {
  sessionId: string;
  driver: string;
  action: ObjectOpAction;
  kind?: 'table' | 'view' | 'mview' | 'function' | 'procedure' | 'trigger';
  schema?: string;
  name: string;
  title: string;
  danger?: boolean;
  /** 当服务端瞬态会话因 WS 闪断已过期时自动重建并返回新 sessionId */
  reopenSession?: () => Promise<string | null>;
  onSuccess: () => void;
}

function isSessionExpiredErr(error: unknown): boolean {
  const text = extractApiError(error, '').toLowerCase();
  return (
    text.includes('会话不存在') ||
    text.includes('会话已关闭') ||
    text.includes('session not found') ||
    text.includes('session closed')
  );
}

/** 统一对象运维 DDL 预览与安全确认弹窗（新建库/模式、重命名/复制/清空/删除对象） */
export function ObjectOpsModal({
  target,
  onClose,
}: {
  target: ObjectOpTarget | null;
  onClose: () => void;
}) {
  const [activeSessionId, setActiveSessionId] = useState('');
  const [nameInput, setNameInput] = useState('');
  const [charset, setCharset] = useState('utf8mb4');
  const [cascade, setCascade] = useState(false);
  const [plan, setPlan] = useState<DDLPlan | null>(null);
  const [loading, setLoading] = useState(false);
  const [applying, setApplying] = useState(false);

  const needsNameInput =
    target?.action === 'create_database' ||
    target?.action === 'create_schema' ||
    target?.action === 'rename_table' ||
    target?.action === 'duplicate_table_structure';

  const isCreateDB = target?.action === 'create_database';
  const isDropSchema = target?.action === 'drop_schema';

  useEffect(() => {
    if (!target) {
      setActiveSessionId('');
      setPlan(null);
      return;
    }
    setActiveSessionId(target.sessionId);
    if (target.action === 'rename_table') setNameInput(target.name);
    else if (target.action === 'duplicate_table_structure') setNameInput(`${target.name}_copy`);
    else setNameInput('');
    setCharset(target.driver.includes('mysql') ? 'utf8mb4' : 'UTF8');
    setCascade(false);
    setPlan(null);

    // 无需填写新名称的操作直接生成预览 DDL
    if (
      target.action === 'drop_database' ||
      target.action === 'drop_schema' ||
      target.action === 'truncate_table' ||
      target.action === 'drop_object'
    ) {
      void loadPreview(target, '', '', false, target.sessionId);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target]);

  const loadPreview = async (
    t: ObjectOpTarget,
    inputVal: string,
    cs: string,
    casc: boolean,
    explicitSid?: string,
  ): Promise<{ plan: DDLPlan; sessionId: string } | null> => {
    const reqName =
      t.action === 'create_database' || t.action === 'create_schema' ? inputVal.trim() : t.name;
    const reqNewName =
      t.action === 'rename_table' || t.action === 'duplicate_table_structure' ? inputVal.trim() : undefined;

    if (!reqName) {
      toast.warning('名称不能为空');
      return null;
    }
    if ((t.action === 'rename_table' || t.action === 'duplicate_table_structure') && !reqNewName) {
      toast.warning('新表名不能为空');
      return null;
    }

    const callPreview = (sid: string) =>
      apiClient.POST('/api/v1/schema/object/preview', {
        body: {
          session_id: sid,
          action: t.action,
          kind: t.kind,
          schema: t.schema || undefined,
          name: reqName,
          new_name: reqNewName,
          charset: t.action === 'create_database' ? cs.trim() || undefined : undefined,
          cascade: casc,
        },
      });

    setLoading(true);
    try {
      let sid = explicitSid || activeSessionId || t.sessionId;
      let res = await callPreview(sid);
      if (res.error && isSessionExpiredErr(res.error) && t.reopenSession) {
        const nextSid = await t.reopenSession();
        if (nextSid) {
          sid = nextSid;
          setActiveSessionId(nextSid);
          res = await callPreview(nextSid);
        }
      }
      if (res.error || !res.data) {
        toast.error('生成 DDL 失败', extractApiError(res.error));
        return null;
      }
      setPlan(res.data);
      return { plan: res.data, sessionId: sid };
    } finally {
      setLoading(false);
    }
  };

  const handleApply = async () => {
    if (!target) return;
    const previewRes = await loadPreview(target, nameInput, charset, cascade);
    if (!previewRes || previewRes.plan.statements.length === 0) return;

    setApplying(true);
    try {
      let sid = previewRes.sessionId;
      let res = await apiClient.POST('/api/v1/schema/ddl/apply', {
        body: {
          session_id: sid,
          statements: previewRes.plan.statements,
        },
      });
      if (res.error && isSessionExpiredErr(res.error) && target.reopenSession) {
        const nextSid = await target.reopenSession();
        if (nextSid) {
          sid = nextSid;
          setActiveSessionId(nextSid);
          res = await apiClient.POST('/api/v1/schema/ddl/apply', {
            body: {
              session_id: nextSid,
              statements: previewRes.plan.statements,
            },
          });
        }
      }
      if (res.error) {
        toast.error('执行 DDL 失败', extractApiError(res.error));
        return;
      }
      toast.success(`${target.title}成功`);
      target.onSuccess();
      onClose();
    } finally {
      setApplying(false);
    }
  };

  return (
    <Modal
      open={target !== null}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      title={target?.title ?? '对象运维'}
      description="先确认生成的精确 DDL 语句，再安全落库执行"
      widthClass="max-w-xl"
    >
      {target && (
        <div className="space-y-3 text-xs">
          {needsNameInput && (
            <label className="block space-y-1">
              <span className="text-[var(--text-secondary)]">
                {target.action === 'create_database'
                  ? '新数据库名'
                  : target.action === 'create_schema'
                    ? '新模式名'
                    : target.action === 'rename_table'
                      ? '重命名后的新表名'
                      : '复制出的新表名'}
              </span>
              <input
                autoFocus
                type="text"
                value={nameInput}
                onChange={(e) => setNameInput(e.target.value)}
                placeholder="输入合法标识符名称"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code focus:outline-none focus:border-[var(--accent-primary)]"
              />
            </label>
          )}

          {isCreateDB && (
            <label className="block space-y-1">
              <span className="text-[var(--text-secondary)]">字符集（可选）</span>
              <input
                type="text"
                value={charset}
                onChange={(e) => setCharset(e.target.value)}
                placeholder="如 utf8mb4 / UTF8"
                className="w-full px-2.5 py-1.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
            </label>
          )}

          {isDropSchema && (
            <label className="inline-flex items-center gap-2 cursor-pointer text-[var(--accent-warning)]">
              <input
                type="checkbox"
                checked={cascade}
                onChange={(e) => {
                  const next = e.target.checked;
                  setCascade(next);
                  void loadPreview(target, nameInput, charset, next);
                }}
              />
              CASCADE 级联删除该模式下的全部对象
            </label>
          )}

          {plan?.warnings && plan.warnings.length > 0 && (
            <div className="p-2.5 rounded-lg border border-red-500/40 bg-red-500/12 text-[var(--accent-danger)] space-y-1">
              <div className="font-semibold flex items-center gap-1.5">
                <AlertTriangle className="w-4 h-4 shrink-0" />
                风险提示
              </div>
              {plan.warnings.map((w, i) => (
                <div key={i}>• {w}</div>
              ))}
            </div>
          )}

          <div className="space-y-1">
            <div className="flex items-center justify-between text-[11px] text-[var(--text-secondary)]">
              <span>待执行 DDL 预览</span>
              <button
                type="button"
                disabled={loading}
                onClick={() => void loadPreview(target, nameInput, charset, cascade)}
                className="inline-flex items-center gap-1 text-[var(--accent-primary)] hover:underline cursor-pointer"
              >
                <Code2 className="w-3 h-3" />
                刷新预览
              </button>
            </div>
            <pre className="p-2.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-canvas)] font-mono-code text-xs whitespace-pre-wrap break-all max-h-48 overflow-auto">
              {loading
                ? '-- 正在生成 DDL...'
                : plan && plan.statements.length > 0
                  ? plan.statements.join(';\n\n') + ';'
                  : '-- 填写上方参数后点击「刷新预览」或直接执行'}
            </pre>
          </div>

          <div className="flex justify-end gap-2 pt-2 border-t border-[var(--border-subtle)]">
            <button
              type="button"
              onClick={onClose}
              className="px-3 py-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              取消
            </button>
            <button
              type="button"
              disabled={applying}
              onClick={() => void handleApply()}
              className={`inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded text-white font-medium cursor-pointer disabled:opacity-45 ${
                target.danger
                  ? 'bg-[var(--accent-danger)] hover:opacity-90'
                  : 'bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)]'
              }`}
            >
              {applying ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Check className="w-3.5 h-3.5" />}
              {target.danger ? '确认执行高危操作' : '确认执行'}
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}
