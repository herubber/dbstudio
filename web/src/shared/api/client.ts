import createClient, { type Middleware } from 'openapi-fetch';
import type { paths } from './schema';
import { resolveBasePath } from './basePath';

type UnauthorizedListener = () => void;
const unauthorizedListeners = new Set<UnauthorizedListener>();

/** 订阅全局 401 未认证事件（供单密码锁屏门禁实时响应会话失效） */
export function onApiUnauthorized(fn: UnauthorizedListener): () => void {
  unauthorizedListeners.add(fn);
  return () => unauthorizedListeners.delete(fn);
}

const authGuardMiddleware: Middleware = {
  async onResponse({ request, response }) {
    if (response.status === 401 && !request.url.includes('/api/v1/auth/')) {
      unauthorizedListeners.forEach((fn) => fn());
    }
    return response;
  },
};

/**
 * 全站唯一强类型 HTTP 控制面客户端（类型由 docs/openapi.json 自动生成）
 */
export const apiClient = createClient<paths>({
  baseUrl: resolveBasePath() || '/',
  credentials: 'same-origin',
});

apiClient.use(authGuardMiddleware);
