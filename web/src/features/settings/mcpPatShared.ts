import type {
  ConnAccessPolicy,
  ConnectionProfile,
} from '@/shared/api/types';

export type TokenScopeKey =
  | 'db:read'
  | 'workspace:write'
  | 'schema:migrate'
  | 'db:write'
  | 'ops:backup'
  | 'ops:sync'
  | 'dba:control'
  | 'admin:connections';

export const ATOMIC_SCOPES: Array<{
  key: TokenScopeKey;
  label: string;
  shortLabel: string;
  desc: string;
  risk: 'low' | 'mid' | 'high';
}> = [
  { key: 'db:read', label: '查库与诊断 (db:read)', shortLabel: '查库诊断', desc: '只读查数、自省、执行计划、画像、比对、历史检索与只读 ER 浏览', risk: 'low' },
  { key: 'workspace:write', label: '本地画布与片段 (workspace:write)', shortLabel: 'ER 建模/片段', desc: '创建/修改/回滚本地 ER 图、场景用例与 SQL 片段收藏夹（不动业务库）', risk: 'low' },
  { key: 'schema:migrate', label: '结构迁移 (schema:migrate)', shortLabel: '结构迁移', desc: '建库/建模式、结构化改表、编译过程、ER 落库与结构差异同步', risk: 'mid' },
  { key: 'db:write', label: 'SQL 写入与沙盒 (db:write)', shortLabel: 'SQL 写入/沙盒', desc: '执行 DML/DDL、事务回滚沙盒验算与参数化试跑存储过程', risk: 'high' },
  { key: 'ops:backup', label: '受管逻辑备份 (ops:backup)', shortLabel: '逻辑备份', desc: '支持纯只读从库巡检备份 (.dbbak) 与备份管理（无需业务库写权限）', risk: 'low' },
  { key: 'ops:sync', label: '恢复与跨库同步 (ops:sync)', shortLabel: '恢复与同步', desc: '备份恢复、流式跨库传输与双端数据同步', risk: 'high' },
  { key: 'dba:control', label: 'DBA 应急止血 (dba:control)', shortLabel: 'DBA 止血', desc: '取消慢查询与终止阻塞死锁会话（独立于写表权限）', risk: 'mid' },
  { key: 'admin:connections', label: '连接资产管理 (admin:connections)', shortLabel: '连接管理', desc: '新建/修改加密连接与临时测活（仅管理员账号可生效）', risk: 'high' },
];

export const VALID_SCOPE_SET = new Set<string>(ATOMIC_SCOPES.map((s) => s.key));

export interface PatPresetDef {
  id: string;
  name: string;
  badge: string;
  desc: string;
  scopes: TokenScopeKey[];
  defaultAccess: 'denied' | 'read_only' | 'read_write';
  defaultMask: boolean;
  allowDestructive: boolean;
  envRules: Record<string, ConnAccessPolicy>;
}

export const PAT_PRESETS: PatPresetDef[] = [
  {
    id: 'readonly_analyst',
    name: '只读分析师',
    badge: '最安全',
    desc: '全库只读 + 自动脱敏，零写风险',
    scopes: ['db:read'],
    defaultAccess: 'read_only',
    defaultMask: true,
    allowDestructive: false,
    envRules: { prod: { level: 'read_only', mask_sensitive: true } },
  },
  {
    id: 'er_architect',
    name: 'ER 架构师',
    badge: '建模推荐',
    desc: '只读查库脱敏 + 自由建 ER 图与场景用例',
    scopes: ['db:read', 'workspace:write'],
    defaultAccess: 'read_only',
    defaultMask: true,
    allowDestructive: false,
    envRules: { prod: { level: 'read_only', mask_sensitive: true } },
  },
  {
    id: 'app_developer',
    name: '应用开发',
    badge: '研发日常',
    desc: 'dev/test 读写+改表+沙盒，uat/prod 强制只读脱敏，锁死 DROP/删表',
    scopes: ['db:read', 'workspace:write', 'schema:migrate', 'db:write'],
    defaultAccess: 'read_only',
    defaultMask: true,
    allowDestructive: false,
    envRules: {
      dev: { level: 'read_write', mask_sensitive: false },
      test: { level: 'read_write', mask_sensitive: false },
      uat: { level: 'read_only', mask_sensitive: true },
      prod: { level: 'read_only', mask_sensitive: true },
    },
  },
  {
    id: 'backup_inspector',
    name: '只读备份巡检',
    badge: '从库专用',
    desc: '仅开放查库与 .dbbak 逻辑备份，零业务库写权限',
    scopes: ['db:read', 'ops:backup'],
    defaultAccess: 'read_only',
    defaultMask: false,
    allowDestructive: false,
    envRules: {},
  },
  {
    id: 'dba_release',
    name: 'DBA 发布与应急',
    badge: '全运维',
    desc: '含备份/同步/DBA 杀慢查，prod 默认只读脱敏，破坏锁默认关闭',
    scopes: ['db:read', 'workspace:write', 'schema:migrate', 'db:write', 'ops:backup', 'ops:sync', 'dba:control'],
    defaultAccess: 'read_only',
    defaultMask: true,
    allowDestructive: false,
    envRules: {
      dev: { level: 'read_write', mask_sensitive: false },
      test: { level: 'read_write', mask_sensitive: false },
      uat: { level: 'read_write', mask_sensitive: true },
      prod: { level: 'read_only', mask_sensitive: true },
    },
  },
];

export function computeEffectiveConnLevel(
  conn: ConnectionProfile,
  defaultAccess: 'denied' | 'read_only' | 'read_write',
  defaultMask: boolean,
  envRules: Record<string, ConnAccessPolicy>,
  connOverrides: Record<string, { level: 'inherit' | 'denied' | 'read_only' | 'read_write'; mask: boolean }>,
): { level: 'denied' | 'read_only' | 'read_write'; mask: boolean } {
  const cid = conn.conn_id ?? '';
  const ov = connOverrides[cid];
  let level: 'denied' | 'read_only' | 'read_write' = defaultAccess;
  let mask = defaultMask;
  if (ov && ov.level !== 'inherit') {
    level = ov.level;
    mask = ov.mask;
  } else {
    const tag = (conn.env_tag || 'untagged').toLowerCase();
    const er = envRules[tag];
    if (er) {
      level = er.level;
      mask = Boolean(er.mask_sensitive);
    }
  }
  if (conn.read_only && level === 'read_write') {
    level = 'read_only';
  }
  return { level, mask };
}

/** 按服务端双重动态裁剪公式实时估算当前策略暴露给 AI 的 MCP 工具数（总池 46 工具） */
export function estimateExposedMCPTools(
  scopes: Set<TokenScopeKey>,
  isAdmin: boolean,
  conns: ConnectionProfile[],
  defaultAccess: 'denied' | 'read_only' | 'read_write',
  defaultMask: boolean,
  envRules: Record<string, ConnAccessPolicy>,
  connOverrides: Record<string, { level: 'inherit' | 'denied' | 'read_only' | 'read_write'; mask: boolean }>,
): { exposed: number; total: number; readableConns: number; writableConns: number; unmaskedConns: number } {
  let readableConns = 0;
  let writableConns = 0;
  let unmaskedConns = 0;
  for (const c of conns) {
    const eff = computeEffectiveConnLevel(c, defaultAccess, defaultMask, envRules, connOverrides);
    if (eff.level !== 'denied') {
      readableConns += 1;
      if (!eff.mask) unmaskedConns += 1;
    }
    if (eff.level === 'read_write') writableConns += 1;
  }
  const hasRead = conns.length === 0 ? defaultAccess !== 'denied' : readableConns > 0;
  const hasUnmasked = conns.length === 0 ? defaultAccess !== 'denied' && !defaultMask : unmaskedConns > 0;
  const hasWrite = conns.length === 0 ? defaultAccess === 'read_write' : writableConns > 0;

  const dbRead = scopes.has('db:read');
  const wsWrite = scopes.has('workspace:write');
  const schemaMig = scopes.has('schema:migrate');
  const dbWrite = scopes.has('db:write');
  const opsBackup = scopes.has('ops:backup');
  const opsSync = scopes.has('ops:sync');
  const dbaCtrl = scopes.has('dba:control');
  const adminConn = isAdmin && scopes.has('admin:connections');

  let n = 0;
  if (dbRead || adminConn) n += 1; // list_connections
  if ((dbRead && hasRead) || adminConn) n += 1; // test_connection
  if (dbRead && hasRead) n += 8; // list_databases..explain_sql
  if (dbRead) n += 2; // list_sync_profiles + search_sql_history
  if (dbRead && hasRead) n += 5; // profile_table, sample_entity_graph, analyze_column_impact, dba_inspect, compare_endpoints
  if (dbRead || wsWrite) n += 1; // manage_snippets
  if (dbRead || schemaMig || dbWrite) n += 1; // diagnose_sql
  if (dbRead || wsWrite) n += 5; // list/get/export/list_scenarios/list_revisions ER
  if (dbRead) n += 2; // infer_er_relations, diff_er_with_db
  if (wsWrite) n += 6; // create/update/delete/rollback ER + upsert/delete scenarios
  if (schemaMig && hasWrite) n += 4; // create_database_or_schema, apply_er_ddl, alter_table_schema, compile_routine
  if (dbWrite && hasWrite) n += 3; // execute_sql, test_sql_in_rollback_tx, test_routine
  if (dbaCtrl && hasRead) n += 1; // dba_terminate_session
  if (adminConn) n += 1; // save_connection
  const showBackup = opsBackup && hasUnmasked;
  const showSync = opsSync && hasWrite;
  const showCmpSync = (opsSync || schemaMig) && hasWrite;
  if (showBackup) n += 2; // backup_database, manage_backups
  if (showSync) n += 2; // restore_database, transfer_data
  if (showCmpSync) n += 1; // apply_compare_sync
  if (showBackup || showSync) n += 1; // manage_jobs
  return { exposed: n, total: 47, readableConns, writableConns, unmaskedConns };
}

// --- 4 级确定性连接智能匹配引擎（纯函数，支持纯 TS 单测） ---

export interface GrantConnHintInput {
  match: string;
  level: 'denied' | 'read_only' | 'read_write';
  mask_sensitive?: boolean;
}

export type ConnHintMatchTier = 'exact' | 'database_unique' | 'ambiguous' | 'fuzzy_manual' | 'missing';

export interface MatchedGrantConnHint {
  index: number;
  hint: GrantConnHintInput;
  tier: ConnHintMatchTier;
  /** 仅 Tier 1（精确 ID/名称）或 Tier 2（唯一默认库名）自动预选；Tier 3 模糊候选绝不自动赋写权限 */
  autoBoundConnId: string | null;
  candidates: ConnectionProfile[];
  /** 若目标连接已启用底层 read_only 硬锁而申请为 read_write，标记钳制告警 */
  clampedByReadOnlyLock: boolean;
  message: string;
}

export function matchGrantConnHints(
  hints: GrantConnHintInput[],
  connections: ConnectionProfile[],
): MatchedGrantConnHint[] {
  return hints.map((hint, index) => {
    const raw = (hint.match || '').trim();
    const low = raw.toLowerCase();
    if (!low) {
      return {
        index,
        hint,
        tier: 'missing',
        autoBoundConnId: null,
        candidates: [],
        clampedByReadOnlyLock: false,
        message: '连接提示为空，请手动选择或忽略',
      };
    }

    // Tier 1：按 conn_id 或精确唯一名称命中 -> 自动绑定（绿标）
    const exactHit = connections.find(
      (c) => (c.conn_id ?? '').toLowerCase() === low || (c.name || '').trim().toLowerCase() === low,
    );
    if (exactHit && exactHit.conn_id) {
      const clamped = Boolean(exactHit.read_only) && hint.level === 'read_write';
      return {
        index,
        hint,
        tier: 'exact',
        autoBoundConnId: exactHit.conn_id,
        candidates: [exactHit],
        clampedByReadOnlyLock: clamped,
        message: clamped
          ? `已精确匹配「${exactHit.name}」，但该连接开启了只读硬锁，实际将降级为只读`
          : `已精确匹配连接「${exactHit.name}」`,
      };
    }

    // Tier 2：按默认库名 database 忽略大小写相等匹配
    const dbHits = connections.filter((c) => (c.database || '').trim().toLowerCase() === low);
    if (dbHits.length === 1 && dbHits[0]?.conn_id) {
      const hit = dbHits[0];
      const boundId = hit.conn_id ?? null;
      const clamped = Boolean(hit.read_only) && hint.level === 'read_write';
      return {
        index,
        hint,
        tier: 'database_unique',
        autoBoundConnId: boundId,
        candidates: [hit],
        clampedByReadOnlyLock: clamped,
        message: clamped
          ? `按默认库名匹配到「${hit.name}」，受只读硬锁保护将降级为只读`
          : `按默认库名 (${hit.database}) 唯一匹配到「${hit.name}」，请核对`,
      };
    }
    if (dbHits.length > 1) {
      return {
        index,
        hint,
        tier: 'ambiguous',
        autoBoundConnId: null,
        candidates: dbHits,
        clampedByReadOnlyLock: false,
        message: `库名「${raw}」命中 ${dbHits.length} 条连接，请手动指派目标连接或忽略`,
      };
    }

    // Tier 3：模糊子串候选（name / database / host），绝不自动赋写权限
    const fuzzyHits = connections.filter((c) => {
      const hay = `${c.name || ''} ${c.database || ''} ${c.host || ''}`.toLowerCase();
      return hay.includes(low);
    });
    if (fuzzyHits.length > 0) {
      return {
        index,
        hint,
        tier: 'fuzzy_manual',
        autoBoundConnId: null,
        candidates: fuzzyHits,
        clampedByReadOnlyLock: false,
        message: `发现 ${fuzzyHits.length} 个相似连接候选（为防误授权，请人工确认选择）`,
      };
    }

    // Tier 4：完全未命中
    return {
      index,
      hint,
      tier: 'missing',
      autoBoundConnId: null,
      candidates: [],
      clampedByReadOnlyLock: false,
      message: `未找到名为「${raw}」的连接，可手动指派已有连接、联动新建连接或忽略此项`,
    };
  });
}

/** 根据最终即将签发的策略实时计算高危红线项（R1~R3 强制需人工逐项勾选红色确认框） */
export interface GrantHighRiskItem {
  id: 'destructive' | 'prod_risk' | 'default_write';
  title: string;
  detail: string;
}

export function evaluateGrantHighRisks(params: {
  allowDestructive: boolean;
  defaultAccess: 'denied' | 'read_only' | 'read_write';
  envRules: Record<string, ConnAccessPolicy>;
  connOverrides: Record<string, { level: 'inherit' | 'denied' | 'read_only' | 'read_write'; mask: boolean }>;
  connections: ConnectionProfile[];
}): GrantHighRiskItem[] {
  const risks: GrantHighRiskItem[] = [];
  if (params.allowDestructive) {
    risks.push({
      id: 'destructive',
      title: '解锁硬件破坏锁 (allow_destructive=true)',
      detail: '允许 AI 执行 DROP / TRUNCATE / 无 WHERE 全表 DELETE / 删列 / 覆盖删表与数据同步删除',
    });
  }
  const prodEnv = params.envRules.prod;
  let prodDanger = Boolean(
    prodEnv && (prodEnv.level === 'read_write' || (prodEnv.level !== 'denied' && !prodEnv.mask_sensitive)),
  );
  if (!prodDanger) {
    for (const c of params.connections) {
      if ((c.env_tag || '').toLowerCase() !== 'prod') continue;
      const cid = c.conn_id ?? '';
      const ov = params.connOverrides[cid];
      if (ov && ov.level !== 'inherit') {
        if (ov.level === 'read_write' || (ov.level !== 'denied' && !ov.mask)) {
          prodDanger = true;
          break;
        }
      }
    }
  }
  if (prodDanger) {
    risks.push({
      id: 'prod_risk',
      title: '生产环境 (prod) 放开写入或关闭敏感脱敏',
      detail: '将允许 AI 对标记为 prod 的生产库执行写操作或直接读取未脱敏敏感字段',
    });
  }
  if (params.defaultAccess === 'read_write') {
    risks.push({
      id: 'default_write',
      title: '默认所有未列明连接均可读写 (default_access=read_write)',
      detail: '后续新增的所有非只读硬锁数据库连接也将自动获得写权限，不符合最小权限原则',
    });
  }
  return risks;
}

/** 从离线粘贴的 JSON 申请单规范化解析出前端审批态（100% 同构于 POST /api/v1/mcp/grant-requests） */
export function parseLocalGrantJSON(rawText: string): {
  name: string;
  agent_name?: string;
  reason: string;
  preset?: string;
  scopes: TokenScopeKey[];
  default_access: 'denied' | 'read_only' | 'read_write';
  default_mask: boolean;
  env_rules: Record<string, ConnAccessPolicy>;
  conn_hints: GrantConnHintInput[];
  allow_destructive: boolean;
  ttl_days: number;
  warnings: string[];
} {
  let cleaned = rawText.trim();
  // 友好兼容用户直接整段复制带 ```json ... ``` 围栏的代码块
  const fenceMatch = cleaned.match(/^```(?:json)?\s*([\s\S]*?)\s*```$/i);
  if (fenceMatch && fenceMatch[1]) {
    cleaned = fenceMatch[1].trim();
  }
  const obj = JSON.parse(cleaned) as Record<string, unknown>;
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) {
    throw new Error('请输入合法的 JSON 对象（与 POST /api/v1/mcp/grant-requests 请求体同构）');
  }
  const warnings: string[] = [];
  const rawPreset = typeof obj.preset === 'string' ? obj.preset.trim().toLowerCase() : '';
  const normPreset = rawPreset === 'release_dba' ? 'dba_release' : rawPreset;
  const tpl = PAT_PRESETS.find((p) => p.id === normPreset);
  if (normPreset && normPreset !== 'custom' && !tpl) {
    warnings.push(`未识别的 preset="${normPreset}"，已按自定义权限处理`);
  }

  const scopes: TokenScopeKey[] = [];
  if (Array.isArray(obj.scopes) && obj.scopes.length > 0) {
    for (const item of obj.scopes) {
      if (typeof item !== 'string') continue;
      const sc = item.trim().toLowerCase();
      if (VALID_SCOPE_SET.has(sc)) {
        if (!scopes.includes(sc as TokenScopeKey)) scopes.push(sc as TokenScopeKey);
      } else if (sc) {
        warnings.push(`已忽略未知 Scope: "${item}"`);
      }
    }
  } else if (tpl) {
    scopes.push(...tpl.scopes);
  }
  if (scopes.length === 0) scopes.push('db:read');

  let defaultAccess: 'denied' | 'read_only' | 'read_write' = tpl?.defaultAccess ?? 'read_only';
  if (typeof obj.default_access === 'string') {
    const v = obj.default_access.trim().toLowerCase();
    if (v === 'denied' || v === 'read_only' || v === 'read_write') {
      defaultAccess = v;
    } else if (v) {
      warnings.push(`无效 default_access="${obj.default_access}"，已回退为 ${defaultAccess}`);
    }
  }
  const defaultMask =
    typeof obj.default_mask === 'boolean' ? obj.default_mask : (tpl?.defaultMask ?? true);

  const envRules: Record<string, ConnAccessPolicy> = { ...(tpl?.envRules ?? {}) };
  if (obj.env_rules && typeof obj.env_rules === 'object' && !Array.isArray(obj.env_rules)) {
    for (const [k, v] of Object.entries(obj.env_rules as Record<string, unknown>)) {
      const ek = k.trim().toLowerCase();
      if (!['dev', 'test', 'uat', 'staging', 'prod', 'untagged'].includes(ek)) {
        warnings.push(`已忽略无效环境规则 env_rules["${k}"]`);
        continue;
      }
      if (v && typeof v === 'object') {
        const rv = v as Record<string, unknown>;
        const lv = typeof rv.level === 'string' ? rv.level.trim().toLowerCase() : 'read_only';
        if (lv === 'denied' || lv === 'read_only' || lv === 'read_write') {
          envRules[ek] = {
            level: lv,
            mask_sensitive: typeof rv.mask_sensitive === 'boolean' ? rv.mask_sensitive : lv === 'read_only',
          };
        }
      }
    }
  }

  const connHints: GrantConnHintInput[] = [];
  if (Array.isArray(obj.conn_hints)) {
    for (const item of obj.conn_hints.slice(0, 16)) {
      if (!item || typeof item !== 'object') continue;
      const hi = item as Record<string, unknown>;
      const m = typeof hi.match === 'string' ? hi.match.trim().slice(0, 128) : '';
      if (!m) continue;
      const rawLv = typeof hi.level === 'string' ? hi.level.trim().toLowerCase() : 'read_only';
      const lv: 'denied' | 'read_only' | 'read_write' =
        rawLv === 'denied' || rawLv === 'read_only' || rawLv === 'read_write' ? rawLv : 'read_only';
      const mask =
        typeof hi.mask_sensitive === 'boolean'
          ? hi.mask_sensitive
          : lv === 'read_only'
            ? true
            : defaultMask;
      connHints.push({ match: m, level: lv, mask_sensitive: mask });
    }
  }

  let ttlDays = 30;
  if (typeof obj.ttl_days === 'number' && Number.isFinite(obj.ttl_days) && obj.ttl_days > 0) {
    ttlDays = Math.min(365, Math.max(1, Math.round(obj.ttl_days)));
  }

  return {
    name: (typeof obj.name === 'string' ? obj.name.trim() : '').slice(0, 64) || 'AI Agent 访问令牌',
    agent_name: typeof obj.agent_name === 'string' ? obj.agent_name.trim().slice(0, 48) : undefined,
    reason: (typeof obj.reason === 'string' ? obj.reason.trim() : '').slice(0, 280) || '离线 JSON 预填申请',
    preset: tpl ? tpl.id : undefined,
    scopes,
    default_access: defaultAccess,
    default_mask: defaultMask,
    env_rules: envRules,
    conn_hints: connHints,
    allow_destructive: Boolean(obj.allow_destructive),
    ttl_days: ttlDays,
    warnings,
  };
}
