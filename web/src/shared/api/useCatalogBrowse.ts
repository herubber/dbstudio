import { useCallback, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from './client';
import { extractApiError, type BrowseCatalogResult } from './types';

export interface CatalogBrowseParams {
  connId: string;
  database?: string;
  schema?: string;
  table?: string;
  enabled?: boolean;
}

/**
 * 统一目录联动速查 Hook：
 * 按 conn_id 免交互会话拉取库 / 模式 / 表 / 列元数据，支持 TanStack Query 缓存与手动强制刷新。
 */
export function useCatalogBrowse({
  connId,
  database = '',
  schema = '',
  table = '',
  enabled = true,
}: CatalogBrowseParams) {
  const queryClient = useQueryClient();
  const [refreshNonce, setRefreshNonce] = useState(0);

  const queryKey = ['catalog-browse', connId, database.trim(), schema.trim(), table.trim(), refreshNonce] as const;

  const query = useQuery<BrowseCatalogResult>({
    queryKey,
    enabled: Boolean(enabled && connId),
    staleTime: 25_000,
    retry: 0,
    queryFn: async () => {
      const { data, error } = await apiClient.POST('/api/v1/catalog/browse', {
        body: {
          conn_id: connId,
          database: database.trim() || undefined,
          schema: schema.trim() || undefined,
          table: table.trim() || undefined,
          refresh: refreshNonce > 0,
        },
      });
      if (error || !data) {
        throw new Error(extractApiError(error, '拉取数据库元数据失败'));
      }
      return data;
    },
  });

  const refresh = useCallback(() => {
    setRefreshNonce((n) => n + 1);
    void queryClient.invalidateQueries({ queryKey: ['catalog-browse', connId] });
  }, [connId, queryClient]);

  return {
    ...query,
    databases: query.data?.databases ?? [],
    schemas: query.data?.schemas ?? [],
    tables: query.data?.tables ?? [],
    columns: query.data?.columns ?? [],
    supportsSchema: query.data?.supports_schema ?? false,
    defaultDatabase: query.data?.default_database ?? '',
    defaultSchema: query.data?.default_schema ?? '',
    dialect: query.data?.dialect ?? '',
    refresh,
  };
}
