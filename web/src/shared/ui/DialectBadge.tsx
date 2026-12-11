interface DialectVisual {
  short: string;
  color: string;
}

const DIALECT_VISUALS: Record<string, DialectVisual> = {
  mysql: { short: 'MY', color: '#0ea5e9' },
  mariadb: { short: 'MA', color: '#0284c7' },
  postgres: { short: 'PG', color: '#3b82f6' },
  kingbase: { short: 'KB', color: '#ef4444' },
  'kingbase-oracle': { short: 'KO', color: '#dc2626' },
  opengauss: { short: 'OG', color: '#f97316' },
  gaussdb: { short: 'GD', color: '#ea580c' },
  sqlserver: { short: 'MS', color: '#ec4899' },
  oracle: { short: 'OR', color: '#f43f5e' },
  dm: { short: 'DM', color: '#e11d48' },
  sqlite: { short: 'SL', color: '#10b981' },
  clickhouse: { short: 'CH', color: '#eab308' },
  tidb: { short: 'TI', color: '#ef4444' },
  'oceanbase-mysql': { short: 'OB', color: '#06b6d4' },
  'oceanbase-oracle': { short: 'OB', color: '#0891b2' },
  doris: { short: 'DR', color: '#8b5cf6' },
  starrocks: { short: 'SR', color: '#7c3aed' },
  oscar: { short: 'OS', color: '#14b8a6' },
  gbase8s: { short: 'G8', color: '#6366f1' },
  gbase8a: { short: 'G8', color: '#6366f1' },
};

/** 47 方言本地矢量短码徽标（零外部图标 CDN） */
export function DialectBadge({ driver, size = 'sm' }: { driver: string; size?: 'xs' | 'sm' }) {
  const v = DIALECT_VISUALS[driver] ?? {
    short: driver.slice(0, 2).toUpperCase(),
    color: '#64748b',
  };
  const cls =
    size === 'xs'
      ? 'w-4 h-4 text-[9px] rounded'
      : 'w-5 h-5 text-[10px] rounded';

  return (
    <span
      className={`${cls} inline-flex items-center justify-center font-bold text-white shrink-0 select-none`}
      style={{ backgroundColor: v.color }}
      title={driver}
    >
      {v.short}
    </span>
  );
}
