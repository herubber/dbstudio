import { useState } from 'react';
import {
  AlertTriangle,
  BookmarkPlus,
  Check,
  GitCommitHorizontal,
  Loader2,
  RotateCcw,
  Undo2,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { extractApiError } from '@/shared/api/types';
import { useWorkbenchStore, type WorkbenchTab } from '@/entities/workbench/store';
import { toast } from '@/shared/ui/Toast';

interface TxToolbarProps {
  tab: WorkbenchTab;
}

/** 显式事务控制条（开始 / 提交 / 回滚 / 保存点 / 自动提交开关） */
export function TxToolbar({ tab }: TxToolbarProps) {
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const [busy, setBusy] = useState(false);

  const disabled = tab.sessionStatus !== 'open' || busy;
  const inTx = tab.tx.state !== 'idle';
  const isAborted = tab.tx.state === 'aborted';
  const supportsTx = tab.capabilities?.transactions !== false;
  const supportsSavepoint = supportsTx;

  if (!supportsTx) {
    return (
      <span className="text-[11px] text-[var(--text-muted)] px-1.5" title="当前方言不支持显式事务">
        无事务支持
      </span>
    );
  }

  const runTxOp = async (
    label: string,
    fn: () => Promise<{ data?: WorkbenchTab['tx']; error?: unknown }>,
  ) => {
    if (disabled) return;
    setBusy(true);
    try {
      const { data, error } = await fn();
      if (error || !data) {
        toast.error(`${label}失败`, extractApiError(error));
        return;
      }
      updateTab(tab.id, { tx: data, adoptedBanner: false });
      toast.success(`${label}成功`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="inline-flex items-center gap-1 border-l border-[var(--border-subtle)] pl-2 ml-1">
      {!inTx ? (
        <button
          type="button"
          disabled={disabled}
          onClick={() =>
            runTxOp('开始事务', () =>
              apiClient.POST('/api/v1/sessions/{session_id}/tx/begin', {
                params: { path: { session_id: tab.sessionId } },
              }),
            )
          }
          className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
          title="开始显式事务 (BEGIN)"
        >
          {busy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <GitCommitHorizontal className="w-3.5 h-3.5 text-[var(--accent-primary)]" />}
          <span>开启事务</span>
        </button>
      ) : (
        <>
          <span
            className={`inline-flex items-center gap-1 px-2 py-0.5 rounded-full text-[11px] font-medium ${
              isAborted
                ? 'bg-red-500/20 text-[var(--accent-danger)] border border-red-500/40'
                : 'bg-amber-500/20 text-[var(--accent-warning)] border border-amber-500/40'
            }`}
            title={isAborted ? '事务已出错中止，需回滚后才能继续执行' : '当前会话存在未提交事务'}
          >
            <span className={`w-1.5 h-1.5 rounded-full ${isAborted ? 'bg-[var(--accent-danger)]' : 'bg-[var(--accent-warning)] animate-pulse'}`} />
            {isAborted ? '事务异常' : `事务中 (${tab.tx.pending_ops})`}
          </span>

          <button
            type="button"
            disabled={disabled || isAborted}
            onClick={() =>
              runTxOp('提交事务', () =>
                apiClient.POST('/api/v1/sessions/{session_id}/tx/commit', {
                  params: { path: { session_id: tab.sessionId } },
                }),
              )
            }
            className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs bg-[var(--accent-success)]/18 text-[var(--accent-success)] border border-[var(--accent-success)]/40 hover:bg-[var(--accent-success)]/28 disabled:opacity-40 cursor-pointer font-medium"
            title="提交事务 (COMMIT)"
          >
            <Check className="w-3.5 h-3.5" />
            提交
          </button>

          <button
            type="button"
            disabled={disabled}
            onClick={() =>
              runTxOp('回滚事务', () =>
                apiClient.POST('/api/v1/sessions/{session_id}/tx/rollback', {
                  params: { path: { session_id: tab.sessionId } },
                }),
              )
            }
            className="inline-flex items-center gap-1 px-2 py-1 rounded text-xs bg-[var(--accent-danger)]/16 text-[var(--accent-danger)] border border-[var(--accent-danger)]/40 hover:bg-[var(--accent-danger)]/26 disabled:opacity-40 cursor-pointer font-medium"
            title="回滚事务 (ROLLBACK)"
          >
            <RotateCcw className="w-3.5 h-3.5" />
            回滚
          </button>

          {supportsSavepoint && (
            <>
              <button
                type="button"
                disabled={disabled || isAborted}
                onClick={() =>
                  runTxOp('创建保存点', () =>
                    apiClient.POST('/api/v1/sessions/{session_id}/tx/savepoint', {
                      params: { path: { session_id: tab.sessionId } },
                      body: {},
                    }),
                  )
                }
                className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] disabled:opacity-40 cursor-pointer"
                title="创建事务保存点 (SAVEPOINT)"
              >
                <BookmarkPlus className="w-3.5 h-3.5" />
              </button>

              {tab.tx.savepoints.length > 0 && (
                <button
                  type="button"
                  disabled={disabled}
                  onClick={() => {
                    const lastSp = tab.tx.savepoints[tab.tx.savepoints.length - 1]!;
                    void runTxOp(`回滚到保存点 ${lastSp}`, () =>
                      apiClient.POST('/api/v1/sessions/{session_id}/tx/rollback-to', {
                        params: { path: { session_id: tab.sessionId } },
                        body: { name: lastSp },
                      }),
                    );
                  }}
                  className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[11px] border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)] cursor-pointer"
                  title={`回滚至最近保存点：${tab.tx.savepoints[tab.tx.savepoints.length - 1]}`}
                >
                  <Undo2 className="w-3 h-3" />
                  {tab.tx.savepoints[tab.tx.savepoints.length - 1]}
                </button>
              )}
            </>
          )}
        </>
      )}

      <button
        type="button"
        disabled={disabled || inTx}
        onClick={() =>
          runTxOp(tab.tx.autocommit ? '关闭自动提交' : '开启自动提交', () =>
            apiClient.POST('/api/v1/sessions/{session_id}/tx/autocommit', {
              params: { path: { session_id: tab.sessionId } },
              body: { enabled: !tab.tx.autocommit },
            }),
          )
        }
        className={`px-1.5 py-0.5 rounded text-[11px] border cursor-pointer disabled:opacity-40 ${
          tab.tx.autocommit
            ? 'border-[var(--border-subtle)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
            : 'border-[var(--accent-warning)]/50 text-[var(--accent-warning)] bg-[var(--accent-warning)]/10'
        }`}
        title="切换会话自动提交模式（活动事务中锁定）"
      >
        {tab.tx.autocommit ? '自动提交' : '手动提交'}
      </button>
    </div>
  );
}

/** 宽限期收养未提交事务提醒条 */
export function AdoptedTxBanner({ tab }: { tab: WorkbenchTab }) {
  const updateTab = useWorkbenchStore((s) => s.updateTab);
  const [busy, setBusy] = useState(false);

  if (!tab.adoptedBanner || tab.tx.state === 'idle') return null;

  const act = async (kind: 'commit' | 'rollback') => {
    setBusy(true);
    try {
      const path =
        kind === 'commit'
          ? ('/api/v1/sessions/{session_id}/tx/commit' as const)
          : ('/api/v1/sessions/{session_id}/tx/rollback' as const);
      const { data, error } = await apiClient.POST(path, {
        params: { path: { session_id: tab.sessionId } },
      });
      if (error || !data) {
        toast.error(kind === 'commit' ? '提交失败' : '回滚失败', extractApiError(error));
        return;
      }
      updateTab(tab.id, { tx: data, adoptedBanner: false });
      toast.success(kind === 'commit' ? '已提交收养的事务' : '已回滚收养的事务');
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex items-center justify-between gap-2 px-3 py-1.5 bg-amber-500/15 border-b border-amber-500/40 text-xs">
      <div className="flex items-center gap-2 text-[var(--accent-warning)]">
        <AlertTriangle className="w-4 h-4 shrink-0" />
        <span>
          已自动收养刷新前的未提交事务（待提交操作 {tab.tx.pending_ops} 项），请选择继续操作、立即提交或回滚。
        </span>
      </div>
      <div className="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          disabled={busy}
          onClick={() => updateTab(tab.id, { adoptedBanner: false })}
          className="px-2 py-0.5 rounded border border-[var(--border-strong)] hover:bg-[var(--bg-hover)] text-[var(--text-primary)] cursor-pointer"
        >
          继续编辑
        </button>
        <button
          type="button"
          disabled={busy}
          onClick={() => act('commit')}
          className="px-2 py-0.5 rounded bg-[var(--accent-success)] text-white hover:opacity-90 cursor-pointer"
        >
          立即提交
        </button>
        <button
          type="button"
          disabled={busy}
          onClick={() => act('rollback')}
          className="px-2 py-0.5 rounded bg-[var(--accent-danger)] text-white hover:opacity-90 cursor-pointer"
        >
          立即回滚
        </button>
      </div>
    </div>
  );
}
