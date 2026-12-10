import createClient from 'openapi-fetch';
import type { paths } from './schema';
import { resolveBasePath } from './basePath';

/**
 * 全站唯一强类型 HTTP 控制面客户端（类型由 docs/openapi.json 自动生成）
 */
export const apiClient = createClient<paths>({
  baseUrl: resolveBasePath() || '/',
});
