package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// 8 大正交原子能力 Scope（GitHub Fine-Grained PAT 风格）
const (
	ScopeDBRead           = "db:read"           // 目录自省、只读 SQL、执行计划、画像、影响面、只读比对、方言诊断、本人 SQL 历史
	ScopeWorkspaceWrite   = "workspace:write"   // 本地无损资产：ER 2.0 画布增删改/回滚、场景用例、SQL 片段收藏夹
	ScopeSchemaMigrate    = "schema:migrate"    // 正向结构演进：建库/模式、ER 落库、结构比对同步、结构化改表、过程编译
	ScopeDBWrite          = "db:write"          // 自由 SQL 执行与开发试跑：execute_sql、事务回滚沙盒、存储过程试跑
	ScopeOpsBackup        = "ops:backup"        // 源库零写入的受管 .dbbak 备份创建、列表、预检与删除
	ScopeOpsSync          = "ops:sync"          // 受管恢复、跨库流式传输、数据比对同步应用
	ScopeDBAControl       = "dba:control"       // 线上应急会话干预：终止/取消慢查询与阻塞会话
	ScopeAdminConnections = "admin:connections" // 新建/更新加密连接配置及未保存主机测活（仅管理员令牌有效）
)

// AllTokenScopes 全量规范顺序的 8 大原子 Scope
var AllTokenScopes = []string{
	ScopeDBRead,
	ScopeWorkspaceWrite,
	ScopeSchemaMigrate,
	ScopeDBWrite,
	ScopeOpsBackup,
	ScopeOpsSync,
	ScopeDBAControl,
	ScopeAdminConnections,
}

// ValidTokenScope 判断字符串是否为合法原子 Scope
func ValidTokenScope(s string) bool {
	switch strings.TrimSpace(s) {
	case ScopeDBRead, ScopeWorkspaceWrite, ScopeSchemaMigrate, ScopeDBWrite,
		ScopeOpsBackup, ScopeOpsSync, ScopeDBAControl, ScopeAdminConnections:
		return true
	}
	return false
}

// ConnAccessPolicy 单个数据库连接或环境分组的 API / MCP 令牌访问级别与脱敏策略
type ConnAccessPolicy struct {
	Level         string `json:"level" enum:"denied,read_only,read_write" doc:"访问级别：denied 禁止 | read_only 只读 | read_write 读写"`
	MaskSensitive bool   `json:"mask_sensitive,omitempty" doc:"是否强制对查询/画像/比对输出的行数据执行敏感脱敏"`
}

// APITokenPolicy 持久化 API / MCP 令牌的细粒度权限策略（V2 8 原子 Scope + 环境规则 + 100% 兼容 V1 旧令牌）
type APITokenPolicy struct {
	PolicyVersion    int                         `json:"policy_version,omitempty" doc:"策略代数：2 为细粒度 Scope 模型；缺省/0 按 V1 策略无损自动映射"`
	Preset           string                      `json:"preset,omitempty" doc:"可选 UI 角色预设标识：readonly_analyst | er_architect | app_developer | backup_inspector | release_dba | custom"`
	ScopeMode        string                      `json:"scope_mode" enum:"mcp_only,full_api" doc:"令牌适用入口：mcp_only 仅限 /mcp（默认推荐，封堵 REST/WS 旁路）| full_api 允许受控访问 REST API"`
	Scopes           []string                    `json:"scopes,omitempty" doc:"V2 正交原子能力 Scope 列表（db:read / workspace:write / schema:migrate / db:write / ops:backup / ops:sync / dba:control / admin:connections）"`
	AllowDestructive bool                        `json:"allow_destructive,omitempty" doc:"硬件级破坏性操作总锁（V2 默认 false，强制拦截 DROP/TRUNCATE/删列/覆盖删表/数据删除）"`
	DefaultAccess    string                      `json:"default_access" enum:"denied,read_only,read_write" doc:"未单独配置连接的默认级别（默认 denied 白名单制）"`
	DefaultMask      bool                        `json:"default_mask,omitempty" doc:"默认级别下是否强制敏感数据脱敏"`
	EnvRules         map[string]ConnAccessPolicy `json:"env_rules,omitempty" doc:"按连接 env_tag (dev/test/uat/staging/prod/untagged) 批量授权与脱敏规则"`
	ConnPolicies     map[string]ConnAccessPolicy `json:"conn_policies,omitempty" doc:"按 conn_id 定制的最高优先级细粒度权限与脱敏策略"`

	// V1 历史兼容字段（Normalize 时双向同步，确保旧令牌与老调用方零破坏）
	AllowERWrite    bool `json:"allow_er_write" doc:"兼容字段：对应 workspace:write（是否允许创建/修改本地 ER 画布与片段）"`
	AllowConnManage bool `json:"allow_conn_manage,omitempty" doc:"兼容字段：对应 admin:connections（是否允许新建/更新连接配置）"`
}

func normalizeConnPolicyLevel(lvl string) string {
	switch strings.TrimSpace(lvl) {
	case "read_only", "read_write":
		return strings.TrimSpace(lvl)
	default:
		return "denied"
	}
}

func normalizeEnvTagKey(tag string) string {
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "dev", "test", "uat", "staging", "prod", "untagged":
		return strings.ToLower(strings.TrimSpace(tag))
	default:
		return ""
	}
}

// Normalize 归一化策略缺省值、过滤非法枚举，并完成 V1 旧令牌到 V2 Scope 集合的无损内存升级
func (p APITokenPolicy) Normalize() APITokenPolicy {
	out := p
	if out.ScopeMode != "full_api" {
		out.ScopeMode = "mcp_only"
	}
	out.DefaultAccess = normalizeConnPolicyLevel(out.DefaultAccess)

	if len(p.EnvRules) > 0 {
		cleanEnv := make(map[string]ConnAccessPolicy, len(p.EnvRules))
		for k, v := range p.EnvRules {
			ek := normalizeEnvTagKey(k)
			if ek == "" {
				continue
			}
			cleanEnv[ek] = ConnAccessPolicy{
				Level:         normalizeConnPolicyLevel(v.Level),
				MaskSensitive: v.MaskSensitive,
			}
		}
		out.EnvRules = cleanEnv
	} else {
		out.EnvRules = nil
	}

	if len(p.ConnPolicies) > 0 {
		clean := make(map[string]ConnAccessPolicy, len(p.ConnPolicies))
		for k, v := range p.ConnPolicies {
			cid := strings.TrimSpace(k)
			if cid == "" {
				continue
			}
			clean[cid] = ConnAccessPolicy{
				Level:         normalizeConnPolicyLevel(v.Level),
				MaskSensitive: v.MaskSensitive,
			}
		}
		out.ConnPolicies = clean
	} else {
		out.ConnPolicies = nil
	}

	// 判断是 V1 历史策略还是 V2 细粒度策略
	isV2 := out.PolicyVersion >= 2 || len(out.Scopes) > 0
	scopeSet := make(map[string]bool, len(AllTokenScopes))
	if !isV2 {
		// V1 存量旧令牌 100% 无损推导：保留全部原有行为语义，免重签平滑运行
		scopeSet[ScopeDBRead] = true
		if out.AllowERWrite {
			scopeSet[ScopeWorkspaceWrite] = true
		}
		if out.AllowConnManage {
			scopeSet[ScopeAdminConnections] = true
		}
		hasWriteCfg := out.DefaultAccess == "read_write"
		if !hasWriteCfg {
			for _, cp := range out.EnvRules {
				if cp.Level == "read_write" {
					hasWriteCfg = true
					break
				}
			}
		}
		if !hasWriteCfg {
			for _, cp := range out.ConnPolicies {
				if cp.Level == "read_write" {
					hasWriteCfg = true
					break
				}
			}
		}
		if hasWriteCfg {
			scopeSet[ScopeSchemaMigrate] = true
			scopeSet[ScopeDBWrite] = true
			scopeSet[ScopeOpsBackup] = true
			scopeSet[ScopeOpsSync] = true
			// V1 旧令牌未引入 AllowDestructive 硬件锁，按原语义放行（由参数级护栏控制）
			out.AllowDestructive = true
		}
	} else {
		out.PolicyVersion = 2
		for _, sc := range out.Scopes {
			t := strings.TrimSpace(sc)
			if ValidTokenScope(t) {
				scopeSet[t] = true
			}
		}
	}

	// 按规范固定顺序输出去重后的 Scopes，确保序列化结果确定且易读
	normScopes := make([]string, 0, len(scopeSet))
	for _, sc := range AllTokenScopes {
		if scopeSet[sc] {
			normScopes = append(normScopes, sc)
		}
	}
	out.Scopes = normScopes
	out.AllowERWrite = scopeSet[ScopeWorkspaceWrite]
	out.AllowConnManage = scopeSet[ScopeAdminConnections]
	return out
}

// HasScope 判断当前策略是否授权了指定原子 Scope
func (p APITokenPolicy) HasScope(scope string) bool {
	norm := p.Normalize()
	target := strings.TrimSpace(scope)
	for _, sc := range norm.Scopes {
		if sc == target {
			return true
		}
	}
	return false
}

// HasAnyScope 判断当前策略是否至少包含给定原子 Scope 之一
func (p APITokenPolicy) HasAnyScope(scopes ...string) bool {
	norm := p.Normalize()
	for _, want := range scopes {
		for _, sc := range norm.Scopes {
			if sc == want {
				return true
			}
		}
	}
	return false
}

// HasAnyWriteScope 判断该令牌是否具备任意数据库写类原子能力（schema:migrate / db:write / ops:sync）
func (p APITokenPolicy) HasAnyWriteScope() bool {
	return p.HasAnyScope(ScopeSchemaMigrate, ScopeDBWrite, ScopeOpsSync)
}

// EffectiveConnAccess 计算该令牌对指定数据库连接的最终有效级别与脱敏要求（4 层漏斗：Default → EnvRules → ConnPolicies → 连接 ReadOnly 硬锁）
func (p APITokenPolicy) EffectiveConnAccess(conn core.ConnectionProfile) (level string, mask bool) {
	norm := p.Normalize()
	level = norm.DefaultAccess
	mask = norm.DefaultMask

	if len(norm.EnvRules) > 0 {
		envKey := normalizeEnvTagKey(conn.EnvTag)
		if envKey == "" {
			envKey = "untagged"
		}
		if ep, ok := norm.EnvRules[envKey]; ok {
			level = ep.Level
			mask = ep.MaskSensitive
		}
	}

	if cp, ok := norm.ConnPolicies[strings.TrimSpace(conn.ConnID)]; ok {
		level = cp.Level
		mask = cp.MaskSensitive
	}
	if conn.ReadOnly && level == "read_write" {
		level = "read_only"
	}
	return level, mask
}

// HasAnyReadableConn 判断该策略在给定连接集合上是否至少有一个非 denied 的可读连接
func (p APITokenPolicy) HasAnyReadableConn(conns []core.ConnectionProfile) bool {
	for _, c := range conns {
		if lvl, _ := p.EffectiveConnAccess(c); lvl != "denied" {
			return true
		}
	}
	return false
}

// HasAnyUnmaskedReadableConn 判断该策略在给定连接集合上是否至少有一个未开启敏感脱敏的可读连接（用于精确裁剪 ops:backup）
func (p APITokenPolicy) HasAnyUnmaskedReadableConn(conns []core.ConnectionProfile) bool {
	for _, c := range conns {
		if lvl, mask := p.EffectiveConnAccess(c); lvl != "denied" && !mask {
			return true
		}
	}
	return false
}

// HasAnyConnWriteAccess 判断该策略在当前可见连接集合上是否至少拥有一个可写连接
func (p APITokenPolicy) HasAnyConnWriteAccess(conns []core.ConnectionProfile) bool {
	for _, c := range conns {
		lvl, _ := p.EffectiveConnAccess(c)
		if lvl == "read_write" {
			return true
		}
	}
	return false
}

// APITokenRecord 持久化 API / MCP 令牌元数据（绝不包含明文与哈希）
type APITokenRecord struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	TokenPrefix   string         `json:"token_prefix"`
	OwnerUserID   string         `json:"owner_user_id"`
	OwnerUsername string         `json:"owner_username"`
	Policy        APITokenPolicy `json:"policy"`
	ExpiresAtMs   int64          `json:"expires_at_ms"`
	RevokedAtMs   int64          `json:"revoked_at_ms,omitempty"`
	LastUsedAtMs  int64          `json:"last_used_at_ms,omitempty"`
	LastUsedIP    string         `json:"last_used_ip,omitempty"`
	CreatedAtMs   int64          `json:"created_at_ms"`
}

// CreateAPIToken 保存新签发的持久化策略令牌记录（仅持久化 SHA-256 哈希）
func (s *Store) CreateAPIToken(ctx context.Context, rec APITokenRecord, tokenHash string) (APITokenRecord, error) {
	name := strings.TrimSpace(rec.Name)
	if name == "" {
		return APITokenRecord{}, core.NewError(core.CodeBadRequest, "API 令牌名称不能为空", nil)
	}
	hash := strings.TrimSpace(tokenHash)
	if hash == "" {
		return APITokenRecord{}, core.NewError(core.CodeInternal, "令牌哈希不能为空", nil)
	}
	now := time.Now().UnixMilli()
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = "pat-" + uuid.NewString()[:12]
	}
	rec.Name = name
	rec.Policy = rec.Policy.Normalize()
	if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = now
	}
	policyBytes, err := json.Marshal(rec.Policy)
	if err != nil {
		return APITokenRecord{}, core.NewError(core.CodeInternal, "序列化令牌权限策略失败", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO api_tokens (
			id, name, token_prefix, token_hash, owner_user_id, owner_username,
			policy_json, expires_at, revoked_at, last_used_at, last_used_ip, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 0, '', ?)
	`, rec.ID, rec.Name, rec.TokenPrefix, hash, rec.OwnerUserID, rec.OwnerUsername,
		string(policyBytes), rec.ExpiresAtMs, rec.CreatedAtMs)
	if err != nil {
		return APITokenRecord{}, core.NewError(core.CodeInternal, "保存 API 令牌失败", err)
	}
	return rec, nil
}

// ListAPITokens 列出 API 令牌（includeAll=true 供管理员查看全量，否则仅返回本人名下令牌）
func (s *Store) ListAPITokens(ctx context.Context, ownerUserID string, includeAll bool) ([]APITokenRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		rows *sql.Rows
		err  error
	)
	if includeAll {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, name, token_prefix, owner_user_id, owner_username, policy_json,
			       expires_at, revoked_at, last_used_at, last_used_ip, created_at
			FROM api_tokens
			ORDER BY CASE WHEN revoked_at = 0 THEN 0 ELSE 1 END, created_at DESC
		`)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, name, token_prefix, owner_user_id, owner_username, policy_json,
			       expires_at, revoked_at, last_used_at, last_used_ip, created_at
			FROM api_tokens
			WHERE owner_user_id = ?
			ORDER BY CASE WHEN revoked_at = 0 THEN 0 ELSE 1 END, created_at DESC
		`, strings.TrimSpace(ownerUserID))
	}
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 API 令牌列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]APITokenRecord, 0)
	for rows.Next() {
		r, scanErr := scanAPITokenRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetAPITokenByID 按主键 ID 查询持久化 API 令牌记录（不包含明文和哈希）
func (s *Store) GetAPITokenByID(ctx context.Context, id string) (APITokenRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.getAPITokenByIDLocked(ctx, id)
}

// UpdateAPITokenPolicyAndExpiry 同归属人原地热更新未吊销令牌的权限策略、名称与过期时间（客户端无需更换 dbs_pat_ 即刻生效）
func (s *Store) UpdateAPITokenPolicyAndExpiry(
	ctx context.Context,
	id, ownerUserID, name string,
	policy APITokenPolicy,
	expiresAtMs int64,
) (APITokenRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.getAPITokenByIDLocked(ctx, id)
	if err != nil {
		return APITokenRecord{}, err
	}
	if rec.OwnerUserID != strings.TrimSpace(ownerUserID) {
		return APITokenRecord{}, core.NewError(core.CodeForbidden, "原地扩容/续期仅允许令牌原归属人操作，跨账号请签发新令牌", nil)
	}
	if rec.RevokedAtMs > 0 {
		return APITokenRecord{}, core.NewError(core.CodeConflict, "该 API 令牌已被吊销，禁止复活或原地更新，请签发新令牌", nil)
	}

	nextName := strings.TrimSpace(name)
	if nextName == "" {
		nextName = rec.Name
	}
	normPolicy := policy.Normalize()
	policyBytes, err := json.Marshal(normPolicy)
	if err != nil {
		return APITokenRecord{}, core.NewError(core.CodeInternal, "序列化更新后的令牌权限策略失败", err)
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE api_tokens
		SET name = ?, policy_json = ?, expires_at = ?
		WHERE id = ? AND owner_user_id = ? AND revoked_at = 0
	`, nextName, string(policyBytes), expiresAtMs, rec.ID, rec.OwnerUserID)
	if err != nil {
		return APITokenRecord{}, core.NewError(core.CodeInternal, "更新 API 令牌策略失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return APITokenRecord{}, core.NewError(core.CodeConflict, "令牌状态已变化（可能已被吊销或删除），原地更新失败", nil)
	}

	rec.Name = nextName
	rec.Policy = normPolicy
	rec.ExpiresAtMs = expiresAtMs
	return rec, nil
}

// GetAPITokenByHash 按 SHA-256 哈希精确查询 API 令牌记录
func (s *Store) GetAPITokenByHash(ctx context.Context, tokenHash string) (APITokenRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, token_prefix, owner_user_id, owner_username, policy_json,
		       expires_at, revoked_at, last_used_at, last_used_ip, created_at
		FROM api_tokens
		WHERE token_hash = ?
	`, strings.TrimSpace(tokenHash))
	rec, err := scanAPITokenRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return APITokenRecord{}, core.NewError(core.CodeUnauthorized, "无效的 API 令牌", nil)
	}
	return rec, err
}

// TouchAPITokenUsage 节流更新令牌最近使用时间与来源 IP（距离上次刷新 <60s 且 IP 未变时跳过写盘，避免高频 MCP 调用锁竞争）
func (s *Store) TouchAPITokenUsage(ctx context.Context, id string, prevUsedAtMs int64, prevIP, currentIP string) {
	now := time.Now().UnixMilli()
	ip := strings.TrimSpace(currentIP)
	if prevUsedAtMs > 0 && now-prevUsedAtMs < 60_000 && prevIP == ip {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?`, now, ip, strings.TrimSpace(id))
}

// RevokeAPIToken 立即吊销指定 API 令牌（本人或管理员可操作）
func (s *Store) RevokeAPIToken(ctx context.Context, id, actorUserID string, isAdmin bool) (APITokenRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.getAPITokenByIDLocked(ctx, id)
	if err != nil {
		return APITokenRecord{}, err
	}
	if !isAdmin && rec.OwnerUserID != strings.TrimSpace(actorUserID) {
		return APITokenRecord{}, core.NewError(core.CodeForbidden, "无权吊销他人的 API 令牌", nil)
	}
	if rec.RevokedAtMs > 0 {
		return rec, nil
	}
	now := time.Now().UnixMilli()
	if _, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ? WHERE id = ?`, now, rec.ID); err != nil {
		return APITokenRecord{}, core.NewError(core.CodeInternal, "吊销 API 令牌失败", err)
	}
	rec.RevokedAtMs = now
	return rec, nil
}

// DeleteAPIToken 彻底删除指定 API 令牌记录（本人或管理员可操作）
func (s *Store) DeleteAPIToken(ctx context.Context, id, actorUserID string, isAdmin bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := s.getAPITokenByIDLocked(ctx, id)
	if err != nil {
		return err
	}
	if !isAdmin && rec.OwnerUserID != strings.TrimSpace(actorUserID) {
		return core.NewError(core.CodeForbidden, "无权删除他人的 API 令牌", nil)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id = ?`, rec.ID); err != nil {
		return core.NewError(core.CodeInternal, "删除 API 令牌失败", err)
	}
	return nil
}

func (s *Store) getAPITokenByIDLocked(ctx context.Context, id string) (APITokenRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, token_prefix, owner_user_id, owner_username, policy_json,
		       expires_at, revoked_at, last_used_at, last_used_ip, created_at
		FROM api_tokens
		WHERE id = ?
	`, strings.TrimSpace(id))
	rec, err := scanAPITokenRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return APITokenRecord{}, core.NewError(core.CodeNotFound, "API 令牌不存在: "+id, nil)
	}
	return rec, err
}

func scanAPITokenRow(sc rowScanner) (APITokenRecord, error) {
	var (
		r          APITokenRecord
		policyJSON string
	)
	if err := sc.Scan(
		&r.ID, &r.Name, &r.TokenPrefix, &r.OwnerUserID, &r.OwnerUsername, &policyJSON,
		&r.ExpiresAtMs, &r.RevokedAtMs, &r.LastUsedAtMs, &r.LastUsedIP, &r.CreatedAtMs,
	); err != nil {
		return APITokenRecord{}, err
	}
	if strings.TrimSpace(policyJSON) != "" {
		_ = json.Unmarshal([]byte(policyJSON), &r.Policy)
	}
	r.Policy = r.Policy.Normalize()
	return r, nil
}
