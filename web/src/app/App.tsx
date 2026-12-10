import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Activity, Database, Moon, RefreshCw, Sun, Terminal } from 'lucide-react';
import { apiClient } from '@/shared/api/client';
import { resolveBasePath } from '@/shared/api/basePath';
import { streamWS, type WSStatus } from '@/shared/api/wsClient';

export function App() {
  const [theme, setTheme] = useState<'dark' | 'light'>('dark');
  const [wsStatus, setWsStatus] = useState<WSStatus>('closed');
  const [wsLatencyMs, setWsLatencyMs] = useState<number | null>(null);

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
  }, [theme]);

  useEffect(() => {
    const offStatus = streamWS.onStatus((next) => {
      setWsStatus(next);
      if (next === 'open') {
        streamWS.send('system.ping', undefined, 'ping-init');
      }
    });
    const offMsg = streamWS.onMessage((env) => {
      if (env.type === 'system.pong') {
        const payload = env.payload as { client_ts?: number } | undefined;
        if (payload?.client_ts) {
          setWsLatencyMs(Math.max(0, Date.now() - payload.client_ts));
        }
      }
    });
    streamWS.connect();
    return () => {
      offStatus();
      offMsg();
    };
  }, []);

  const infoQuery = useQuery({
    queryKey: ['system', 'info'],
    queryFn: async () => {
      const { data, error } = await apiClient.GET('/api/v1/system/info');
      if (error || !data) {
        throw new Error('获取系统信息失败');
      }
      return data;
    },
  });

  const build = infoQuery.data?.build;

  return (
    <div className="min-h-screen flex flex-col bg-[var(--bg-canvas)] text-[var(--text-primary)]">
      <header className="h-12 px-4 flex items-center justify-between border-b border-[var(--border-subtle)] bg-[var(--bg-surface)]">
        <div className="flex items-center gap-2.5">
          <Database className="w-5 h-5 text-[var(--accent-primary)]" />
          <span className="font-semibold tracking-tight">DBStudio</span>
          <span className="text-xs px-2 py-0.5 rounded bg-[var(--bg-elevated)] text-[var(--text-secondary)]">
            {build ? `${build.version} · ${build.os}/${build.arch}` : 'Phase 0 基座'}
          </span>
        </div>

        <div className="flex items-center gap-3 text-xs">
          <span className="flex items-center gap-1.5 text-[var(--text-secondary)]">
            <span
              className="w-2 h-2 rounded-full"
              style={{
                backgroundColor:
                  wsStatus === 'open'
                    ? 'var(--accent-success)'
                    : wsStatus === 'connecting'
                      ? 'var(--accent-warning)'
                      : 'var(--accent-danger)',
              }}
            />
            WS: {wsStatus}
            {wsLatencyMs !== null && wsStatus === 'open' ? ` (${wsLatencyMs}ms)` : ''}
          </span>

          <button
            type="button"
            onClick={() => setTheme((prev) => (prev === 'dark' ? 'light' : 'dark'))}
            className="p-1.5 rounded border border-[var(--border-subtle)] hover:bg-[var(--bg-elevated)] cursor-pointer"
            title="切换明暗主题"
          >
            {theme === 'dark' ? <Sun className="w-4 h-4" /> : <Moon className="w-4 h-4" />}
          </button>
        </div>
      </header>

      <main className="flex-1 flex items-center justify-center p-6">
        <section className="w-full max-w-2xl rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)] p-6 space-y-5 shadow-sm">
          <div className="flex items-start justify-between gap-4">
            <div>
              <h1 className="text-xl font-semibold">DBStudio Next — Phase 0 契约与单二进制基座就绪</h1>
              <p className="mt-1 text-sm text-[var(--text-secondary)]">
                OpenAPI 3.1 自动生成前端强类型 SDK + 单一 WebSocket 实时流 + 纯 Go 静态嵌入架构
              </p>
            </div>
            <button
              type="button"
              onClick={() => {
                void infoQuery.refetch();
                streamWS.send('system.ping', undefined, `ping-${Date.now()}`);
              }}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs rounded-md border border-[var(--border-subtle)] hover:bg-[var(--bg-elevated)] cursor-pointer"
            >
              <RefreshCw className="w-3.5 h-3.5" />
              探测
            </button>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-sm">
            <div className="p-3.5 rounded-lg bg-[var(--bg-elevated)] border border-[var(--border-subtle)]">
              <div className="text-xs text-[var(--text-secondary)] flex items-center gap-1.5">
                <Activity className="w-3.5 h-3.5 text-[var(--accent-primary)]" />
                HTTP OpenAPI 控制面
              </div>
              <div className="mt-2 font-mono text-xs space-y-1">
                <div>状态：{infoQuery.isLoading ? '加载中...' : infoQuery.isError ? '异常' : '已连接 (强类型 SDK)'}</div>
                <div>Go 运行时：{build?.go_version ?? '-'}</div>
                <div>反代前缀：{resolveBasePath() || '/'}</div>
              </div>
            </div>

            <div className="p-3.5 rounded-lg bg-[var(--bg-elevated)] border border-[var(--border-subtle)]">
              <div className="text-xs text-[var(--text-secondary)] flex items-center gap-1.5">
                <Terminal className="w-3.5 h-3.5 text-[var(--accent-success)]" />
                多形态与能力域
              </div>
              <div className="mt-2 font-mono text-xs space-y-1">
                <div>支持形态：{infoQuery.data?.modes?.join(' / ') ?? '-'}</div>
                <div>流协议版本：v{infoQuery.data?.protocol_version ?? 1}</div>
                <div>已启用特性：{infoQuery.data?.features?.length ?? 0} 项</div>
              </div>
            </div>
          </div>
        </section>
      </main>
    </div>
  );
}
