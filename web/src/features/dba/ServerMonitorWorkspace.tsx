import { useEffect, useMemo, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Activity,
  AlertTriangle,
  CalendarClock,
  CheckCircle2,
  Copy,
  History,
  KeyRound,
  Loader2,
  Lock,
  Play,
  Plus,
  RefreshCw,
  Search,
  Server,
  Sliders,
  StopCircle,
  Trash2,
  Users,
  XCircle,
} from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import {
  extractApiError,
  type CronValidationResult,
  type ScheduledTask,
} from '@/shared/api/types';
import { safeCopyText } from '@/shared/lib/clipboard';
import { confirmAction, toast } from '@/shared/ui/Toast';
import { type WorkbenchTab } from '@/entities/workbench/store';

interface Props {
  tab: WorkbenchTab;
}

type MonitorSubTab = 'activity' | 'users' | 'variables' | 'tasks';

/**
 * 深度 DBA 运维与定期任务工作室：
 * 1) 实时会话与锁监控（支持自动刷新、阻塞链告警、取消查询 / 强杀阻塞会话）
 * 2) 用户 / 角色与权限矩阵
 * 3) 服务器运行参数与变量检索
 * 4) 定期任务与备份计划（.dbbak 定时备份 + 保留份数自动清理 / 定时 SQL / Cron 预测 / Crontab CLI 复制）
 */
export function ServerMonitorWorkspace({ tab }: Props) {
  const queryClient = useQueryClient();
  const [subTab, setSubTab] = useState<MonitorSubTab>(tab.dbaInitialTab ?? 'activity');
  const [connId, setConnId] = useState(tab.connId || '');
  const [database, setDatabase] = useState(tab.database || '');
  const [autoRefreshSec, setAutoRefreshSec] = useState(0);
  const [varSearch, setVarSearch] = useState('');
  const [userSearch, setUserSearch] = useState('');

  // 定期任务表单状态
  const [editingTask, setEditingTask] = useState<Partial<ScheduledTask> | null>(null);
  const [cronPreview, setCronPreview] = useState<CronValidationResult | null>(null);
  const [runningTaskId, setRunningTaskId] = useState<string | null>(null);
  const [viewingRunsTaskId, setViewingRunsTaskId] = useState<string | null>(null);

  const connsQuery = useQuery({
    queryKey: ['connections'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/connections');
      if (error || !data) throw new Error(extractApiError(error));
      return data.connections;
    },
  });

  const conns = connsQuery.data ?? [];

  useEffect(() => {
    if (!connId && conns.length > 0) {
      const first = conns[0]!;
      setConnId(first.conn_id!);
      if (!database && first.database) setDatabase(first.database);
    }
  }, [conns, connId, database]);

  // 1. 实时会话与锁
  const activityQuery = useQuery({
    queryKey: ['dba-activity', connId, database],
    queryFn: async () => {
      const { data, error } = await apiClient.POST('/api/v1/dba/activity', {
        body: { conn_id: connId, database: database || undefined },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: Boolean(connId) && subTab === 'activity',
    refetchInterval: autoRefreshSec > 0 && subTab === 'activity' ? autoRefreshSec * 1000 : false,
  });

  // 2. 用户与权限矩阵
  const usersQuery = useQuery({
    queryKey: ['dba-users', connId, database],
    queryFn: async () => {
      const { data, error } = await apiClient.POST('/api/v1/dba/users', {
        body: { conn_id: connId, database: database || undefined },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: Boolean(connId) && subTab === 'users',
  });

  // 3. 服务器运行参数变量
  const varsQuery = useQuery({
    queryKey: ['dba-variables', connId, database, varSearch],
    queryFn: async () => {
      const { data, error } = await apiClient.POST('/api/v1/dba/variables', {
        body: { conn_id: connId, database: database || undefined, search: varSearch || undefined },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data;
    },
    enabled: Boolean(connId) && subTab === 'variables',
  });

  // 4. 定期任务与运行历史
  const tasksQuery = useQuery({
    queryKey: ['scheduled-tasks'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/tasks');
      if (error || !data) throw new Error(extractApiError(error));
      return data.tasks;
    },
    enabled: subTab === 'tasks',
  });

  const syncProfilesQuery = useQuery({
    queryKey: ['sync-profiles'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/compare/profiles');
      if (error || !data) throw new Error(extractApiError(error));
      return data.profiles;
    },
    enabled: subTab === 'tasks',
  });

  const runsQuery = useQuery({
    queryKey: ['scheduled-task-runs', viewingRunsTaskId],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/tasks/{task_id}/runs', {
        params: { path: { task_id: viewingRunsTaskId! }, query: { limit: 30 } },
      });
      if (error || !data) throw new Error(extractApiError(error));
      return data.runs;
    },
    enabled: Boolean(viewingRunsTaskId) && subTab === 'tasks',
  });

  // Cron 实时校验预测
  useEffect(() => {
    const expr = editingTask?.cron_expr?.trim();
    if (!expr) {
      setCronPreview(null);
      return;
    }
    const timer = window.setTimeout(async () => {
      const { data } = await apiClient.POST('/api/v1/tasks/validate-cron', {
        body: { cron_expr: expr },
      });
      if (data) setCronPreview(data);
    }, 250);
    return () => window.clearTimeout(timer);
  }, [editingTask?.cron_expr]);

  const filteredUsers = useMemo(() => {
    const list = usersQuery.data?.users ?? [];
    const q = userSearch.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (u) =>
        u.name.toLowerCase().includes(q) ||
        (u.host ?? '').toLowerCase().includes(q) ||
        (u.privileges ?? '').toLowerCase().includes(q),
    );
  }, [usersQuery.data, userSearch]);

  const handleTerminate = async (pid: string, mode: 'cancel' | 'terminate') => {
    const ok = await confirmAction({
      title: mode === 'cancel' ? `取消查询 (PID ${pid})` : `强制终止会话 (PID ${pid})`,
      message:
        mode === 'cancel'
          ? `确认向数据库发送取消指令中断会话 ${pid} 当前正在执行的查询？`
          : `确认强制断开数据库会话 ${pid}？未提交事务将被回滚。`,
      confirmText: mode === 'cancel' ? '确认取消查询' : '确认强杀会话',
      danger: mode === 'terminate',
    });
    if (!ok) return;
    const { error } = await apiClient.POST('/api/v1/dba/activity/terminate', {
      body: { conn_id: connId, database: database || undefined, pid, mode },
    });
    if (error) {
      toast.error('操作失败', extractApiError(error));
      return;
    }
    toast.success(mode === 'cancel' ? `已向 PID ${pid} 发送取消查询指令` : `已终止会话 PID ${pid}`);
    void activityQuery.refetch();
  };

  const openNewTaskForm = () => {
    setEditingTask({
      name: '每日核心库自动备份',
      kind: 'backup',
      cron_expr: '0 2 * * *',
      enabled: true,
      conn_id: connId || conns[0]?.conn_id || '',
      database,
      retention_count: 7,
      payload: {
        consistent_snapshot: true,
        include_views: true,
        include_routines: true,
        output_dir: '',
        sql: '',
      },
    });
  };

  const handleSaveTask = async () => {
    if (!editingTask) return;
    if (!editingTask.name?.trim()) {
      toast.warning('请填写任务名称');
      return;
    }
    if (editingTask.kind === 'sync_profile') {
      if (!editingTask.payload?.sync_profile_id) {
        toast.warning('请选择要绑定的增量迁移方案 (Sync Profile)');
        return;
      }
    } else if (!editingTask.conn_id) {
      toast.warning('请选择目标连接');
      return;
    }
    const { error } = await apiClient.POST('/api/v1/tasks', {
      body: {
        id: editingTask.id || undefined,
        name: editingTask.name.trim(),
        kind: (editingTask.kind ?? 'backup') as 'backup' | 'sql_script' | 'sync_profile',
        cron_expr: editingTask.cron_expr?.trim() || '0 2 * * *',
        enabled: editingTask.enabled ?? true,
        conn_id: editingTask.kind === 'sync_profile' ? editingTask.conn_id || undefined : editingTask.conn_id,
        database: editingTask.database || undefined,
        schema: editingTask.schema || undefined,
        retention_count: editingTask.retention_count ?? 7,
        payload: editingTask.payload ?? {},
      },
    });
    if (error) {
      toast.error('保存定期任务失败', extractApiError(error));
      return;
    }
    toast.success('已保存定期任务计划');
    setEditingTask(null);
    await queryClient.invalidateQueries({ queryKey: ['scheduled-tasks'] });
  };

  const handleRunTaskNow = async (task: ScheduledTask) => {
    if (!task.id) return;
    setRunningTaskId(task.id);
    try {
      const { data, error } = await apiClient.POST('/api/v1/tasks/{task_id}/run', {
        params: { path: { task_id: task.id } },
      });
      if (error || !data) {
        toast.error(`任务「${task.name}」执行失败`, extractApiError(error));
      } else {
        toast.success(`任务「${task.name}」执行完成 (${data.duration_ms}ms)`, data.message);
      }
      await queryClient.invalidateQueries({ queryKey: ['scheduled-tasks'] });
      if (viewingRunsTaskId === task.id) {
        await queryClient.invalidateQueries({ queryKey: ['scheduled-task-runs', task.id] });
      }
    } finally {
      setRunningTaskId(null);
    }
  };

  const handleDeleteTask = async (task: ScheduledTask) => {
    if (!task.id) return;
    const ok = await confirmAction({
      title: '删除定期任务',
      message: `确认删除定期任务「${task.name}」及其运行历史？`,
      confirmText: '确认删除',
      danger: true,
    });
    if (!ok) return;
    const { error } = await apiClient.DELETE('/api/v1/tasks/{task_id}', {
      params: { path: { task_id: task.id } },
    });
    if (error) {
      toast.error('删除失败', extractApiError(error));
      return;
    }
    if (viewingRunsTaskId === task.id) setViewingRunsTaskId(null);
    await queryClient.invalidateQueries({ queryKey: ['scheduled-tasks'] });
    toast.info('已删除定期任务');
  };

  const copyCrontabLine = async (task: ScheduledTask) => {
    const cmd = `${task.cron_expr} /usr/local/bin/dbstudio task-trigger --task-id ${task.id}`;
    await safeCopyText(cmd);
    toast.success('已复制系统 Crontab 触发命令行', cmd);
  };

  return (
    <div className="h-full flex flex-col overflow-hidden bg-[var(--bg-canvas)] text-xs">
      {/* 顶栏：4 模块切换 + 连接上下文选择 */}
      <div className="shrink-0 flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-surface)]">
        <div className="inline-flex rounded-md border border-[var(--border-subtle)] overflow-hidden">
          {(
            [
              { id: 'activity', label: '会话与锁监控', icon: Activity },
              { id: 'users', label: '用户与权限', icon: Users },
              { id: 'variables', label: '参数与变量', icon: Sliders },
              { id: 'tasks', label: '定期任务 / 备份计划', icon: CalendarClock },
            ] as const
          ).map((item, idx) => {
            const Icon = item.icon;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => setSubTab(item.id)}
                className={`inline-flex items-center gap-1.5 px-3 py-1 cursor-pointer ${
                  idx > 0 ? 'border-l border-[var(--border-subtle)]' : ''
                } ${
                  subTab === item.id
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)] font-medium'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                }`}
              >
                <Icon className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                {item.label}
              </button>
            );
          })}
        </div>

        <div className="flex items-center gap-2">
          {subTab !== 'tasks' && (
            <>
              <Server className="w-3.5 h-3.5 text-[var(--text-muted)]" />
              <select
                aria-label="目标数据库连接"
                value={connId}
                onChange={(e) => {
                  setConnId(e.target.value);
                  const found = conns.find((c) => c.conn_id === e.target.value);
                  setDatabase(found?.database ?? '');
                }}
                className="px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] max-w-[200px]"
              >
                {conns.map((c) => (
                  <option key={c.conn_id} value={c.conn_id}>
                    {c.name} ({c.driver})
                  </option>
                ))}
              </select>
              <input
                value={database}
                onChange={(e) => setDatabase(e.target.value)}
                placeholder="库名（可选）"
                className="w-28 px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
              />
            </>
          )}
        </div>
      </div>

      {/* ---- 子页签 1：实时会话与锁监控 ---- */}
      {subTab === 'activity' && (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          <div className="shrink-0 flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
            <div className="flex items-center gap-3">
              <span>当前会话：{activityQuery.data?.sessions.length ?? 0}</span>
              <span
                className={
                  (activityQuery.data?.locks.length ?? 0) > 0
                    ? 'text-[var(--accent-danger)] font-semibold'
                    : 'text-[var(--text-secondary)]'
                }
              >
                锁等待：{activityQuery.data?.locks.length ?? 0}
              </span>
              {activityQuery.data?.note && (
                <span className="text-[var(--text-muted)]">{activityQuery.data.note}</span>
              )}
            </div>

            <div className="flex items-center gap-2">
              <label className="inline-flex items-center gap-1 text-[var(--text-secondary)]">
                自动刷新
                <select
                  value={autoRefreshSec}
                  onChange={(e) => setAutoRefreshSec(Number(e.target.value))}
                  className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                >
                  <option value={0}>手动</option>
                  <option value={3}>每 3 秒</option>
                  <option value={5}>每 5 秒</option>
                  <option value={10}>每 10 秒</option>
                </select>
              </label>
              <button
                type="button"
                onClick={() => void activityQuery.refetch()}
                className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
              >
                <RefreshCw className={`w-3 h-3 ${activityQuery.isFetching ? 'animate-spin' : ''}`} />
                刷新
              </button>
            </div>
          </div>

          {(activityQuery.data?.locks.length ?? 0) > 0 && (
            <div className="shrink-0 px-3 py-2 bg-red-500/10 border-b border-red-500/30 text-[11px] space-y-1">
              <div className="font-semibold text-[var(--accent-danger)] flex items-center gap-1.5">
                <Lock className="w-3.5 h-3.5" /> 检测到锁等待阻塞链（共 {activityQuery.data!.locks.length} 条）
              </div>
              {activityQuery.data!.locks.slice(0, 6).map((lk, i) => (
                <div key={i} className="font-mono-code text-[var(--text-secondary)]">
                  被阻塞 PID {lk.blocked_pid} ← 阻塞源 PID {lk.blocking_pid || '?'} · {lk.lock_type} {lk.relation} ({lk.mode})
                </div>
              ))}
            </div>
          )}

          <div className="flex-1 overflow-auto">
            {activityQuery.isError ? (
              <div className="p-6 text-center text-[var(--accent-danger)]">
                采集会话失败：{extractApiError(activityQuery.error)}
              </div>
            ) : (
              <table className="w-full border-collapse text-[11px]">
                <thead className="sticky top-0 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)] text-left text-[var(--text-secondary)]">
                  <tr>
                    <th className="px-2.5 py-1.5 w-20">PID</th>
                    <th className="px-2.5 py-1.5 w-28">用户</th>
                    <th className="px-2.5 py-1.5 w-28">数据库</th>
                    <th className="px-2.5 py-1.5 w-28">状态 / 等待</th>
                    <th className="px-2.5 py-1.5 w-20 text-right">时长(s)</th>
                    <th className="px-2.5 py-1.5">当前 SQL</th>
                    <th className="px-2.5 py-1.5 w-28 text-right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {(activityQuery.data?.sessions ?? []).map((s) => {
                    const isBlocked = Boolean(s.blocked_by);
                    const canKill = /^\d+$/.test(s.pid);
                    return (
                      <tr
                        key={`${s.pid}-${s.client_addr}`}
                        className={`border-b border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/40 ${
                          isBlocked ? 'bg-red-500/8' : ''
                        }`}
                      >
                        <td className="px-2.5 py-1.5 font-mono-code font-semibold">
                          {s.pid}
                          {isBlocked && (
                            <span className="ml-1 px-1 rounded bg-red-500/20 text-red-400 text-[10px]">
                              ←{s.blocked_by}
                            </span>
                          )}
                        </td>
                        <td className="px-2.5 py-1.5 truncate max-w-[120px]">{s.user || '-'}</td>
                        <td className="px-2.5 py-1.5 font-mono-code truncate max-w-[120px]">{s.database || '-'}</td>
                        <td className="px-2.5 py-1.5">
                          <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)]">{s.state || '-'}</span>
                          {s.wait_event && (
                            <span className="ml-1 text-[var(--accent-warning)]">{s.wait_event}</span>
                          )}
                        </td>
                        <td className="px-2.5 py-1.5 text-right font-mono-code">{s.duration_sec}</td>
                        <td className="px-2.5 py-1.5 font-mono-code max-w-[460px] truncate" title={s.query}>
                          {s.query || <span className="text-[var(--text-muted)]">(空闲)</span>}
                        </td>
                        <td className="px-2.5 py-1.5 text-right whitespace-nowrap space-x-1">
                          {canKill && (
                            <>
                              <button
                                type="button"
                                onClick={() => void handleTerminate(s.pid, 'cancel')}
                                className="px-1.5 py-0.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[var(--accent-warning)] cursor-pointer"
                                title="取消当前查询"
                              >
                                取消
                              </button>
                              <button
                                type="button"
                                onClick={() => void handleTerminate(s.pid, 'terminate')}
                                className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded bg-red-500/15 text-[var(--accent-danger)] hover:bg-red-500/25 cursor-pointer"
                                title="强制断开会话"
                              >
                                <StopCircle className="w-3 h-3" /> 强杀
                              </button>
                            </>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            )}
          </div>
        </div>
      )}

      {/* ---- 子页签 2：用户与权限矩阵 ---- */}
      {subTab === 'users' && (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          <div className="shrink-0 flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
            <div className="flex items-center gap-2">
              <div className="relative">
                <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
                <input
                  value={userSearch}
                  onChange={(e) => setUserSearch(e.target.value)}
                  placeholder="过滤用户名 / Host / 角色..."
                  className="pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] w-56"
                />
              </div>
              {usersQuery.data?.note && <span className="text-[var(--text-muted)]">{usersQuery.data.note}</span>}
            </div>
            <button
              type="button"
              onClick={() => void usersQuery.refetch()}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <RefreshCw className={`w-3 h-3 ${usersQuery.isFetching ? 'animate-spin' : ''}`} /> 刷新
            </button>
          </div>
          <div className="flex-1 overflow-auto">
            <table className="w-full border-collapse text-[11px]">
              <thead className="sticky top-0 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)] text-left text-[var(--text-secondary)]">
                <tr>
                  <th className="px-3 py-1.5">用户 / 角色名</th>
                  <th className="px-3 py-1.5">主机 / 范围</th>
                  <th className="px-3 py-1.5 text-center">超管</th>
                  <th className="px-3 py-1.5 text-center">可登录</th>
                  <th className="px-3 py-1.5 text-center">建库权限</th>
                  <th className="px-3 py-1.5 text-center">建角色 / 授权</th>
                  <th className="px-3 py-1.5 text-center">锁定状态</th>
                  <th className="px-3 py-1.5">附加权限说明</th>
                </tr>
              </thead>
              <tbody>
                {filteredUsers.map((u, idx) => (
                  <tr key={`${u.name}-${u.host}-${idx}`} className="border-b border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/40">
                    <td className="px-3 py-1.5 font-mono-code font-medium flex items-center gap-1.5">
                      <KeyRound className="w-3 h-3 text-[var(--accent-primary)]" />
                      {u.name}
                    </td>
                    <td className="px-3 py-1.5 font-mono-code text-[var(--text-secondary)]">{u.host || '-'}</td>
                    <td className="px-3 py-1.5 text-center"><BoolPill val={u.superuser} highlight /></td>
                    <td className="px-3 py-1.5 text-center"><BoolPill val={u.can_login} /></td>
                    <td className="px-3 py-1.5 text-center"><BoolPill val={u.create_db} /></td>
                    <td className="px-3 py-1.5 text-center"><BoolPill val={u.create_role} /></td>
                    <td className="px-3 py-1.5 text-center">
                      {u.locked ? (
                        <span className="px-1.5 py-0.2 rounded bg-red-500/20 text-red-400">已锁定</span>
                      ) : (
                        <span className="text-[var(--text-muted)]">正常</span>
                      )}
                    </td>
                    <td className="px-3 py-1.5 text-[var(--text-secondary)]">{u.privileges || '-'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* ---- 子页签 3：服务器运行参数与变量 ---- */}
      {subTab === 'variables' && (
        <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
          <div className="shrink-0 flex items-center justify-between gap-2 px-3 py-1.5 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 text-[11px]">
            <div className="relative">
              <Search className="w-3.5 h-3.5 absolute left-2 top-1/2 -translate-y-1/2 text-[var(--text-muted)]" />
              <input
                value={varSearch}
                onChange={(e) => setVarSearch(e.target.value)}
                placeholder="检索参数名或说明（如 max_connections / journal / memory）..."
                className="pl-7 pr-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] w-80"
              />
            </div>
            <span className="text-[var(--text-muted)]">共 {varsQuery.data?.variables.length ?? 0} 项参数</span>
          </div>
          <div className="flex-1 overflow-auto">
            <table className="w-full border-collapse text-[11px]">
              <thead className="sticky top-0 bg-[var(--bg-surface)] border-b border-[var(--border-subtle)] text-left text-[var(--text-secondary)]">
                <tr>
                  <th className="px-3 py-1.5 w-64">参数名称</th>
                  <th className="px-3 py-1.5 w-64">当前值</th>
                  <th className="px-3 py-1.5">说明</th>
                  <th className="px-3 py-1.5 w-16 text-right">复制</th>
                </tr>
              </thead>
              <tbody>
                {(varsQuery.data?.variables ?? []).map((v) => (
                  <tr key={v.name} className="border-b border-[var(--border-subtle)]/60 hover:bg-[var(--bg-hover)]/40">
                    <td className="px-3 py-1.5 font-mono-code font-medium text-[var(--accent-primary)]">{v.name}</td>
                    <td className="px-3 py-1.5 font-mono-code break-all">{v.value}</td>
                    <td className="px-3 py-1.5 text-[var(--text-secondary)]">{v.description || '-'}</td>
                    <td className="px-3 py-1.5 text-right">
                      <button
                        type="button"
                        onClick={() => {
                          void safeCopyText(`${v.name} = ${v.value}`);
                          toast.info(`已复制 ${v.name}`);
                        }}
                        className="p-1 rounded hover:bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                        title="复制参数名与值"
                      >
                        <Copy className="w-3 h-3" />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* ---- 子页签 4：定期任务与备份计划管理器 ---- */}
      {subTab === 'tasks' && (
        <div className="flex-1 min-h-0 flex overflow-hidden">
          <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
            <div className="shrink-0 flex items-center justify-between px-3 py-2 border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40">
              <div className="text-[11px] text-[var(--text-secondary)]">
                支持内置 Cron 自动调度，亦可复制 CLI 命令（<code className="font-mono-code">dbstudio task-trigger --task-id ...</code>）接入系统 Crontab 无常驻运行。
              </div>
              <button
                type="button"
                onClick={openNewTaskForm}
                className="inline-flex items-center gap-1.5 px-3 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer shrink-0"
              >
                <Plus className="w-3.5 h-3.5" /> 新建定期任务
              </button>
            </div>

            <div className="flex-1 overflow-y-auto p-3 space-y-2.5">
              {/* 新建 / 编辑任务表单卡片 */}
              {editingTask && (
                <div className="p-3.5 rounded-lg border border-[var(--accent-primary)]/60 bg-[var(--bg-surface)] space-y-3">
                  <div className="flex items-center justify-between">
                    <span className="font-semibold text-xs">
                      {editingTask.id ? `编辑定期任务 (${editingTask.id})` : '新建定期任务 / 备份计划'}
                    </span>
                    <button
                      type="button"
                      onClick={() => setEditingTask(null)}
                      className="text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      收起
                    </button>
                  </div>

                  <div className="grid grid-cols-3 gap-2.5">
                    <label className="space-y-1">
                      <span className="text-[var(--text-secondary)]">任务名称 *</span>
                      <input
                        aria-label="任务名称"
                        value={editingTask.name ?? ''}
                        onChange={(e) => setEditingTask({ ...editingTask, name: e.target.value })}
                        className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                      />
                    </label>
                    <label className="space-y-1">
                      <span className="text-[var(--text-secondary)]">任务类型</span>
                      <select
                        value={editingTask.kind ?? 'backup'}
                        onChange={(e) =>
                          setEditingTask({
                            ...editingTask,
                            kind: e.target.value as 'backup' | 'sql_script' | 'sync_profile',
                          })
                        }
                        className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                      >
                        <option value="backup">.dbbak 一致性自动备份</option>
                        <option value="sql_script">定时 SQL 运维/清理脚本</option>
                        <option value="sync_profile">定时增量同步方案 (Sync Profile)</option>
                      </select>
                    </label>
                    {editingTask.kind === 'sync_profile' ? (
                      <label className="space-y-1">
                        <span className="text-[var(--text-secondary)]">绑定增量迁移方案 *</span>
                        <select
                          value={editingTask.payload?.sync_profile_id ?? ''}
                          onChange={(e) =>
                            setEditingTask({
                              ...editingTask,
                              payload: { ...editingTask.payload, sync_profile_id: e.target.value },
                            })
                          }
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                        >
                          <option value="">-- 请选择已保存方案 --</option>
                          {(syncProfilesQuery.data ?? []).map((p) => (
                            <option key={p.id} value={p.id}>
                              {p.name}
                            </option>
                          ))}
                        </select>
                      </label>
                    ) : (
                      <label className="space-y-1">
                        <span className="text-[var(--text-secondary)]">目标连接 *</span>
                        <select
                          value={editingTask.conn_id ?? ''}
                          onChange={(e) => setEditingTask({ ...editingTask, conn_id: e.target.value })}
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)]"
                        >
                          {conns.map((c) => (
                            <option key={c.conn_id} value={c.conn_id}>
                              {c.name} ({c.driver})
                            </option>
                          ))}
                        </select>
                      </label>
                    )}
                  </div>

                  <div className="grid grid-cols-4 gap-2.5">
                    <label className="space-y-1 col-span-2">
                      <span className="text-[var(--text-secondary)]">5 段 Cron 表达式（分 时 日 月 周）</span>
                      <input
                        aria-label="Cron 表达式"
                        value={editingTask.cron_expr ?? ''}
                        onChange={(e) => setEditingTask({ ...editingTask, cron_expr: e.target.value })}
                        placeholder="0 2 * * * 或 */30 * * * *"
                        className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                      />
                    </label>
                    <label className="space-y-1">
                      <span className="text-[var(--text-secondary)]">数据库名（可选）</span>
                      <input
                        value={editingTask.database ?? ''}
                        onChange={(e) => setEditingTask({ ...editingTask, database: e.target.value })}
                        className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                      />
                    </label>
                    <label className="space-y-1">
                      <span className="text-[var(--text-secondary)]">备份保留份数</span>
                      <input
                        type="number"
                        min={0}
                        max={365}
                        value={editingTask.retention_count ?? 7}
                        onChange={(e) => setEditingTask({ ...editingTask, retention_count: Number(e.target.value) || 0 })}
                        className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                      />
                    </label>
                  </div>

                  {cronPreview && (
                    <div
                      className={`px-2.5 py-1.5 rounded text-[11px] ${
                        cronPreview.valid
                          ? 'bg-emerald-500/10 border border-emerald-500/30 text-[var(--accent-success)]'
                          : 'bg-red-500/10 border border-red-500/30 text-[var(--accent-danger)]'
                      }`}
                    >
                      {cronPreview.valid ? (
                        <span>
                          Cron 合法 · 近期预计触发：{cronPreview.next_runs.slice(0, 3).join(' | ')}
                        </span>
                      ) : (
                        <span>Cron 校验失败：{cronPreview.error}</span>
                      )}
                    </div>
                  )}

                  {editingTask.kind === 'sql_script' ? (
                    <label className="block space-y-1">
                      <span className="text-[var(--text-secondary)]">定时执行 SQL 脚本 *</span>
                      <textarea
                        rows={4}
                        value={editingTask.payload?.sql ?? ''}
                        onChange={(e) =>
                          setEditingTask({
                            ...editingTask,
                            payload: { ...editingTask.payload, sql: e.target.value },
                          })
                        }
                        placeholder="例如：DELETE FROM audit_logs WHERE created_at < CURRENT_DATE - INTERVAL '90 days';"
                        className="w-full p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                      />
                    </label>
                  ) : editingTask.kind === 'sync_profile' ? (
                    <div className="grid grid-cols-2 gap-2.5 items-end">
                      <label className="space-y-1">
                        <span className="text-[var(--text-secondary)]">动态时间窗口 {'{{since}}'}（如 -24h / -7d / 留空用方案原值）</span>
                        <input
                          value={editingTask.payload?.sync_since_expr ?? ''}
                          onChange={(e) =>
                            setEditingTask({
                              ...editingTask,
                              payload: { ...editingTask.payload, sync_since_expr: e.target.value },
                            })
                          }
                          placeholder="例如：-24h 或 -7d"
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                        />
                      </label>
                      <div className="flex items-center gap-4 pb-1">
                        <label className="inline-flex items-center gap-1 cursor-pointer">
                          <input
                            type="checkbox"
                            checked={Boolean(editingTask.payload?.sync_dry_run)}
                            onChange={(e) =>
                              setEditingTask({
                                ...editingTask,
                                payload: { ...editingTask.payload, sync_dry_run: e.target.checked },
                              })
                            }
                          />
                          仅试跑只读比对 (Dry-Run)
                        </label>
                        <label className="inline-flex items-center gap-1 cursor-pointer">
                          <input
                            type="checkbox"
                            checked={editingTask.enabled ?? true}
                            onChange={(e) => setEditingTask({ ...editingTask, enabled: e.target.checked })}
                          />
                          启用调度
                        </label>
                      </div>
                    </div>
                  ) : (
                    <div className="grid grid-cols-2 gap-2.5 items-end">
                      <label className="space-y-1">
                        <span className="text-[var(--text-secondary)]">备份归档目录（留空存入 DBStudio 默认归档目录）</span>
                        <input
                          value={editingTask.payload?.output_dir ?? ''}
                          onChange={(e) =>
                            setEditingTask({
                              ...editingTask,
                              payload: { ...editingTask.payload, output_dir: e.target.value },
                            })
                          }
                          placeholder="/data/backups/dbstudio"
                          className="w-full px-2 py-1 rounded border border-[var(--border-subtle)] bg-[var(--bg-input)] font-mono-code"
                        />
                      </label>
                      <div className="flex items-center gap-4 pb-1">
                        <label className="inline-flex items-center gap-1 cursor-pointer">
                          <input
                            type="checkbox"
                            checked={editingTask.payload?.consistent_snapshot ?? true}
                            onChange={(e) =>
                              setEditingTask({
                                ...editingTask,
                                payload: { ...editingTask.payload, consistent_snapshot: e.target.checked },
                              })
                            }
                          />
                          一致性快照读
                        </label>
                        <label className="inline-flex items-center gap-1 cursor-pointer">
                          <input
                            type="checkbox"
                            checked={editingTask.enabled ?? true}
                            onChange={(e) => setEditingTask({ ...editingTask, enabled: e.target.checked })}
                          />
                          启用调度
                        </label>
                      </div>
                    </div>
                  )}

                  <div className="flex justify-end gap-2">
                    <button
                      type="button"
                      onClick={() => setEditingTask(null)}
                      className="px-3 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleSaveTask()}
                      className="px-3.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white font-medium cursor-pointer"
                    >
                      保存计划
                    </button>
                  </div>
                </div>
              )}

              {/* 任务清单 */}
              {(tasksQuery.data ?? []).length === 0 && !editingTask ? (
                <div className="py-16 text-center text-[var(--text-muted)] space-y-2">
                  <CalendarClock className="w-10 h-10 mx-auto opacity-40" />
                  <div>尚未创建任何定期任务（点击右上角「新建定期任务」配置自动备份或定时清理 SQL）</div>
                </div>
              ) : (
                (tasksQuery.data ?? []).map((t) => {
                  const connName = conns.find((c) => c.conn_id === t.conn_id)?.name ?? t.conn_id;
                  const isRunning = runningTaskId === t.id;
                  return (
                    <div
                      key={t.id}
                      className="p-3 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] space-y-2"
                    >
                      <div className="flex items-start justify-between gap-2">
                        <div className="space-y-0.5 min-w-0">
                          <div className="flex items-center gap-2 flex-wrap">
                            <span className="font-semibold text-xs">{t.name}</span>
                            <span className="px-1.5 py-0.2 rounded bg-[var(--bg-elevated)] text-[10px]">
                              {t.kind === 'backup'
                                ? '.dbbak 备份'
                                : t.kind === 'sync_profile'
                                  ? '定时增量同步'
                                  : '定时 SQL'}
                            </span>
                            <span className="font-mono-code text-[11px] text-[var(--accent-primary)]">
                              {t.cron_expr}
                            </span>
                            <span
                              className={`px-1.5 py-0.2 rounded text-[10px] ${
                                t.enabled
                                  ? 'bg-emerald-500/18 text-emerald-400'
                                  : 'bg-[var(--bg-elevated)] text-[var(--text-muted)]'
                              }`}
                            >
                              {t.enabled ? '调度中' : '已停用'}
                            </span>
                          </div>
                          <div className="text-[11px] text-[var(--text-secondary)]">
                            {t.kind === 'sync_profile' ? (
                              <>
                                方案：
                                {(syncProfilesQuery.data ?? []).find((p) => p.id === t.payload?.sync_profile_id)?.name ??
                                  t.payload?.sync_profile_id ??
                                  '-'}
                                {t.payload?.sync_since_expr ? ` · 窗口 ${t.payload.sync_since_expr}` : ''}
                                {t.payload?.sync_dry_run ? ' · Dry-Run' : ''}
                              </>
                            ) : (
                              <>
                                连接：{connName}
                                {t.database ? ` / ${t.database}` : ''}
                                {t.kind === 'backup' && ` · 保留最近 ${t.retention_count} 份`}
                              </>
                            )}
                          </div>
                          {t.last_message && (
                            <div className="text-[11px] flex items-center gap-1.5 text-[var(--text-muted)]">
                              {t.last_status === 'completed' ? (
                                <CheckCircle2 className="w-3.5 h-3.5 text-[var(--accent-success)] shrink-0" />
                              ) : t.last_status === 'failed' ? (
                                <XCircle className="w-3.5 h-3.5 text-[var(--accent-danger)] shrink-0" />
                              ) : (
                                <AlertTriangle className="w-3.5 h-3.5 text-[var(--accent-warning)] shrink-0" />
                              )}
                              <span className="truncate" title={t.last_message}>
                                {t.last_message}
                              </span>
                            </div>
                          )}
                        </div>

                        <div className="flex items-center gap-1 shrink-0">
                          <button
                            type="button"
                            disabled={isRunning}
                            onClick={() => void handleRunTaskNow(t)}
                            className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-[var(--accent-primary)] hover:bg-[var(--accent-primary-hover)] text-white text-[11px] cursor-pointer disabled:opacity-45"
                          >
                            {isRunning ? <Loader2 className="w-3 h-3 animate-spin" /> : <Play className="w-3 h-3 fill-current" />}
                            立即运行
                          </button>
                          <button
                            type="button"
                            onClick={() => setViewingRunsTaskId(viewingRunsTaskId === t.id ? null : t.id!)}
                            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                            title="查看运行历史记录"
                          >
                            <History className="w-3 h-3" /> 历史
                          </button>
                          <button
                            type="button"
                            onClick={() => void copyCrontabLine(t)}
                            className="inline-flex items-center gap-1 px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                            title="复制系统 Crontab CLI 命令"
                          >
                            <Copy className="w-3 h-3" /> Crontab
                          </button>
                          <button
                            type="button"
                            onClick={() => setEditingTask(t)}
                            className="px-2 py-1 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-hover)] text-[11px] cursor-pointer"
                          >
                            编辑
                          </button>
                          <button
                            type="button"
                            onClick={() => void handleDeleteTask(t)}
                            className="p-1 rounded hover:bg-[var(--bg-hover)] text-[var(--text-muted)] hover:text-[var(--accent-danger)] cursor-pointer"
                            title="删除任务"
                          >
                            <Trash2 className="w-3.5 h-3.5" />
                          </button>
                        </div>
                      </div>
                    </div>
                  );
                })
              )}
            </div>
          </div>

          {/* 右侧运行历史详情面板 */}
          {viewingRunsTaskId && (
            <div className="w-[360px] shrink-0 border-l border-[var(--border-subtle)] bg-[var(--bg-surface)] flex flex-col overflow-hidden">
              <div className="flex items-center justify-between px-3 py-2 border-b border-[var(--border-subtle)] font-semibold">
                <span>运行历史 ({runsQuery.data?.length ?? 0})</span>
                <button
                  type="button"
                  onClick={() => setViewingRunsTaskId(null)}
                  className="text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  关闭
                </button>
              </div>
              <div className="flex-1 overflow-y-auto p-2.5 space-y-2">
                {(runsQuery.data ?? []).length === 0 ? (
                  <div className="py-10 text-center text-[var(--text-muted)]">暂无运行记录</div>
                ) : (
                  (runsQuery.data ?? []).map((r) => (
                    <div key={r.id} className="p-2 rounded border border-[var(--border-subtle)] bg-[var(--bg-canvas)] space-y-1 text-[11px]">
                      <div className="flex items-center justify-between">
                        <span
                          className={`font-semibold ${
                            r.status === 'completed'
                              ? 'text-[var(--accent-success)]'
                              : r.status === 'failed'
                                ? 'text-[var(--accent-danger)]'
                                : 'text-[var(--accent-primary)]'
                          }`}
                        >
                          {r.status === 'completed' ? '成功' : r.status === 'failed' ? '失败' : '运行中'}
                        </span>
                        <span className="font-mono-code text-[10px] text-[var(--text-muted)]">
                          {new Date(r.started_at_ms).toLocaleString()} · {r.duration_ms}ms
                        </span>
                      </div>
                      <div className="text-[10px] text-[var(--text-muted)]">触发来源：{r.trigger_by}</div>
                      {r.message && <div className="break-all text-[var(--text-secondary)]">{r.message}</div>}
                    </div>
                  ))
                )}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function BoolPill({ val, highlight }: { val: boolean; highlight?: boolean }) {
  if (!val) return <span className="text-[var(--text-muted)]">-</span>;
  return (
    <span
      className={`px-1.5 py-0.2 rounded text-[10px] font-medium ${
        highlight ? 'bg-amber-500/20 text-amber-400' : 'bg-emerald-500/18 text-emerald-400'
      }`}
    >
      ✓
    </span>
  );
}
