import { describe, expect, it } from 'bun:test';
import type { ConnectionProfile } from '@/shared/api/types';
import {
  evaluateGrantHighRisks,
  matchGrantConnHints,
  parseLocalGrantJSON,
} from './mcpPatShared';

const sampleConns: ConnectionProfile[] = [
  { conn_id: 'c-1', name: 'app_dev', driver: 'kingbase', database: 'app_dev', env_tag: 'dev', read_only: false },
  { conn_id: 'c-2', name: 'app_prod_ro', driver: 'kingbase', database: 'app_prod', env_tag: 'prod', read_only: true },
  { conn_id: 'c-3', name: 'erp_alpha', driver: 'postgres', database: 'shared_biz', env_tag: 'dev', read_only: false },
  { conn_id: 'c-4', name: 'erp_beta', driver: 'postgres', database: 'shared_biz', env_tag: 'uat', read_only: false },
  { conn_id: 'c-5', name: 'analytics_warehouse', driver: 'postgres', database: 'dwh_main', env_tag: 'uat', read_only: false },
];

describe('matchGrantConnHints 4 级确定性匹配引擎', () => {
  it('Tier 1 精确匹配名称或 ID 并识别只读硬锁钳制', () => {
    const res = matchGrantConnHints(
      [
        { match: 'APP_DEV', level: 'read_write', mask_sensitive: false },
        { match: 'c-2', level: 'read_write', mask_sensitive: false },
      ],
      sampleConns,
    );
    expect(res[0]?.tier).toBe('exact');
    expect(res[0]?.autoBoundConnId).toBe('c-1');
    expect(res[0]?.clampedByReadOnlyLock).toBe(false);

    expect(res[1]?.tier).toBe('exact');
    expect(res[1]?.autoBoundConnId).toBe('c-2');
    expect(res[1]?.clampedByReadOnlyLock).toBe(true);
  });

  it('Tier 2 默认库名唯一命中自动预选，多命中标记消歧绝不盲选', () => {
    const res = matchGrantConnHints(
      [
        { match: 'dwh_main', level: 'read_only', mask_sensitive: true },
        { match: 'shared_biz', level: 'read_write', mask_sensitive: false },
      ],
      sampleConns,
    );
    expect(res[0]?.tier).toBe('database_unique');
    expect(res[0]?.autoBoundConnId).toBe('c-5');

    expect(res[1]?.tier).toBe('ambiguous');
    expect(res[1]?.autoBoundConnId).toBeNull();
    expect(res[1]?.candidates.length).toBe(2);
  });

  it('Tier 3 模糊候选绝不自动赋写权限，Tier 4 未命中返回 missing', () => {
    const res = matchGrantConnHints(
      [
        { match: 'analytics', level: 'read_write', mask_sensitive: false },
        { match: 'no_such_db', level: 'read_only', mask_sensitive: true },
      ],
      sampleConns,
    );
    expect(res[0]?.tier).toBe('fuzzy_manual');
    expect(res[0]?.autoBoundConnId).toBeNull();
    expect(res[0]?.candidates[0]?.conn_id).toBe('c-5');

    expect(res[1]?.tier).toBe('missing');
    expect(res[1]?.autoBoundConnId).toBeNull();
  });
});

describe('evaluateGrantHighRisks 与 parseLocalGrantJSON', () => {
  it('准确识别 R1~R3 高危项并支持带 markdown 围栏的离线 JSON 预填解析', () => {
    const parsed = parseLocalGrantJSON(`\`\`\`json
    {
      "name": "测试离线预填",
      "reason": "排查问题",
      "scopes": ["db:read", "invalid_scope", "schema:migrate"],
      "default_access": "read_write",
      "allow_destructive": true,
      "conn_hints": [{"match": "app_dev", "level": "read_only"}],
      "ttl_days": 999
    }
    \`\`\``);
    expect(parsed.scopes).toEqual(['db:read', 'schema:migrate']);
    expect(parsed.ttl_days).toBe(365);
    expect(parsed.conn_hints[0]?.mask_sensitive).toBe(true);
    expect(parsed.warnings.length).toBeGreaterThan(0);

    const risks = evaluateGrantHighRisks({
      allowDestructive: parsed.allow_destructive,
      defaultAccess: parsed.default_access,
      envRules: { prod: { level: 'read_write', mask_sensitive: false } },
      connOverrides: {},
      connections: sampleConns,
    });
    expect(risks.map((r) => r.id)).toEqual(['destructive', 'prod_risk', 'default_write']);
  });
});
