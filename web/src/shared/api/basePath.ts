declare global {
  interface Window {
    __DBSTUDIO_BASE__?: string;
  }
}

const STORAGE_KEY = 'dbstudio.basePath';

function normalizePrefix(raw: string | undefined | null): string {
  if (!raw) return '';
  const trimmed = raw.trim().replace(/^\/+|\/+$/g, '');
  return trimmed ? `/${trimmed}` : '';
}

/**
 * 运行时三级解析反代公共前缀：
 * 1. localStorage 手动覆写（调试/定制用）
 * 2. window.__DBSTUDIO_BASE__ 宿主页面注入
 * 3. location.pathname 自动推断（兼容挂载任意子路径 /foo/dbstudio/）
 */
export function resolveBasePath(): string {
  try {
    const stored = window.localStorage.getItem(STORAGE_KEY);
    if (stored !== null) {
      return normalizePrefix(stored);
    }
  } catch {
    // 隐私模式或禁用存储时忽略
  }

  if (typeof window.__DBSTUDIO_BASE__ === 'string') {
    return normalizePrefix(window.__DBSTUDIO_BASE__);
  }

  const pathname = window.location.pathname || '/';
  const dir = pathname.endsWith('/') ? pathname : pathname.slice(0, pathname.lastIndexOf('/') + 1);
  return normalizePrefix(dir);
}

/** 构造带反代前缀的 WebSocket 绝对地址 */
export function buildWebSocketURL(path = '/ws/v1'): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  const base = resolveBasePath();
  const normalizedPath = path.startsWith('/') ? path : `/${path}`;
  return `${proto}//${window.location.host}${base}${normalizedPath}`;
}
