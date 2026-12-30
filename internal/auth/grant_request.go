package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	// GrantRequestIDPrefix 短链审批单唯一前缀
	GrantRequestIDPrefix = "grt_"
	// DefaultGrantRequestTTL 单条待审权限申请单默认有效期（30 分钟，兼顾从容审批与短期安全窗口）
	DefaultGrantRequestTTL = 30 * time.Minute
	// MinGrantRequestTTLSeconds 允许请求方自定义申请单有效期的下限（5 分钟）
	MinGrantRequestTTLSeconds = 300
	// MaxGrantRequestTTLSeconds 允许请求方自定义申请单有效期的上限（60 分钟）
	MaxGrantRequestTTLSeconds = 3600
	// GrantTombstoneRetention 自然过期申请单在有界内存墓碑池中的只读摘要保留时长（24 小时）
	GrantTombstoneRetention = 24 * time.Hour
	// MaxGrantTombstones 只读过期墓碑池全局硬上限（总内存 < 800KB）
	MaxGrantTombstones = 256
	// MaxGlobalGrantRequests 纯内存活跃审批池全局硬上限（零 SQLite I/O，防内存膨胀）
	MaxGlobalGrantRequests = 128
	// MaxPerIPActiveGrants 单 IP 同时未过期申请单硬上限（防单 IP 刷满挤占其他管理员活跃审批单）
	MaxPerIPActiveGrants = 16
	// GrantRequestRateLimitPerMin 单 IP 每分钟创建审批单速率上限
	GrantRequestRateLimitPerMin = 6
	// MaxGrantConnHints 单次申请单最多携带的连接匹配提示条数
	MaxGrantConnHints = 16
)

// 无歧义小写字符表（剔除 0/o/1/i/l，共 31 字符；12 位随机码提供 ~59.5 bits 密码学随机熵）
const grantCodeAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// GrantConnHint Agent 提交的连接级权限提示（创建时不查库，防未登录连接名枚举；人类登录后在浏览器端智能匹配真实连接）
type GrantConnHint struct {
	Match         string `json:"match" doc:"目标连接提示（可填 conn_id、精确连接名或默认库名，如 app_dev）"`
	Level         string `json:"level" enum:"denied,read_only,read_write" doc:"期望访问级别"`
	MaskSensitive *bool  `json:"mask_sensitive,omitempty" doc:"可选：是否开启敏感数据脱敏（指针防 JSON 零值误关脱敏；缺省时 read_only 默认 true）"`
}

// CreateGrantRequestInput 外部 AI Agent 预填细粒度令牌权限申请单入参（强制锁死 scope_mode=mcp_only）
type CreateGrantRequestInput struct {
	Name             string                              `json:"name,omitempty" doc:"可选：建议令牌名称（≤64 字，留空自动填充默认名）"`
	AgentName        string                              `json:"agent_name,omitempty" doc:"可选：发起申请的 Agent/客户端名（≤48 字，如 Claude Code / T3 Code）"`
	Reason           string                              `json:"reason" doc:"必填：向管理员说明本次权限申请的业务用途（≤280 字，纯文本展示）"`
	Intent           string                              `json:"intent,omitempty" enum:"new,upgrade,renew" doc:"可选申请意图：new(新建令牌) | upgrade(携带现有未吊销 Bearer dbs_pat_ 原地增量扩容) | renew(续期)"`
	Preset           string                              `json:"preset,omitempty" doc:"可选一键预设：readonly_analyst | er_architect | app_developer | backup_inspector | dba_release"`
	Scopes           []string                            `json:"scopes,omitempty" doc:"期望勾选的原子 Scope 列表（db:read / workspace:write / schema:migrate / db:write / ops:backup / ops:sync / dba:control / admin:connections）"`
	DefaultAccess    string                              `json:"default_access,omitempty" enum:"denied,read_only,read_write" doc:"未单独配置连接的默认级别（默认 read_only）"`
	DefaultMask      *bool                               `json:"default_mask,omitempty" doc:"默认级别下是否开启敏感脱敏（默认 true）"`
	EnvRules         map[string]storage.ConnAccessPolicy `json:"env_rules,omitempty" doc:"可选：按环境标签（dev/test/uat/staging/prod/untagged）批量规则"`
	ConnHints        []GrantConnHint                     `json:"conn_hints,omitempty" doc:"可选：按连接名/库名预填的细粒度权限提示（≤16 条，人类登录后自动匹配真实连接）"`
	AllowDestructive bool                                `json:"allow_destructive,omitempty" doc:"是否申请解锁硬件破坏锁（默认 false；申请为 true 时管理员须手动二次确认解锁）"`
	TTLDays          int                                 `json:"ttl_days,omitempty" doc:"建议有效天数（强制钳制 1..365，默认 30；禁止 Agent 预设永不过期）"`
	ExpiresInSeconds int                                 `json:"expires_in_seconds,omitempty" doc:"可选：本审批链接有效秒数（默认 1800 秒即 30 分钟，服务端钳制在 300..3600 秒）"`
}

// GrantTargetTokenSnapshot 携带未吊销 Bearer dbs_pat_ 发起扩容/续期时，仅向已登录人类审批页呈现的目标令牌现状快照
type GrantTargetTokenSnapshot struct {
	ID                  string                  `json:"id"`
	Name                string                  `json:"name"`
	TokenPrefix         string                  `json:"token_prefix"`
	OwnerUserID         string                  `json:"owner_user_id"`
	OwnerUsername       string                  `json:"owner_username"`
	ExpiresAtMs         int64                   `json:"expires_at_ms"`
	Expired             bool                    `json:"expired"`
	Revoked             bool                    `json:"revoked"`
	CanInPlaceUpdate    bool                    `json:"can_in_place_update"`
	InPlaceDeniedReason string                  `json:"in_place_denied_reason,omitempty"`
	CurrentPolicy       *storage.APITokenPolicy `json:"current_policy,omitempty"`
}

// GrantRequestRecord 归一化后的内存待审批申请单快照
type GrantRequestRecord struct {
	RequestID        string                              `json:"request_id"`
	Status           string                              `json:"status,omitempty" enum:"active,expired"`
	Intent           string                              `json:"intent,omitempty" enum:"new,upgrade,renew"`
	TargetTokenID    string                              `json:"target_token_id,omitempty"`
	TargetToken      *GrantTargetTokenSnapshot           `json:"target_token,omitempty"`
	Name             string                              `json:"name"`
	AgentName        string                              `json:"agent_name,omitempty"`
	Reason           string                              `json:"reason"`
	Preset           string                              `json:"preset,omitempty"`
	Scopes           []string                            `json:"scopes" nullable:"false"`
	DefaultAccess    string                              `json:"default_access" enum:"denied,read_only,read_write"`
	DefaultMask      bool                                `json:"default_mask"`
	EnvRules         map[string]storage.ConnAccessPolicy `json:"env_rules,omitempty"`
	ConnHints        []GrantConnHint                     `json:"conn_hints" nullable:"false"`
	AllowDestructive bool                                `json:"allow_destructive"`
	TTLDays          int                                 `json:"ttl_days"`
	RequesterIP      string                              `json:"requester_ip,omitempty"`
	RiskFlags        []string                            `json:"risk_flags" nullable:"false"`
	Warnings         []string                            `json:"warnings,omitempty"`
	CreatedAtMs      int64                               `json:"created_at_ms"`
	ExpiresAtMs      int64                               `json:"expires_at_ms"`
	ExpiresInSeconds int64                               `json:"expires_in_seconds"`
	ApproveURL       string                              `json:"approve_url,omitempty"`
}

type grantPresetTemplate struct {
	ID            string
	Scopes        []string
	DefaultAccess string
	DefaultMask   bool
	EnvRules      map[string]storage.ConnAccessPolicy
}

var grantPresetCatalog = map[string]grantPresetTemplate{
	"readonly_analyst": {
		ID:            "readonly_analyst",
		Scopes:        []string{storage.ScopeDBRead},
		DefaultAccess: "read_only",
		DefaultMask:   true,
		EnvRules: map[string]storage.ConnAccessPolicy{
			"prod": {Level: "read_only", MaskSensitive: true},
		},
	},
	"er_architect": {
		ID:            "er_architect",
		Scopes:        []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite},
		DefaultAccess: "read_only",
		DefaultMask:   true,
		EnvRules: map[string]storage.ConnAccessPolicy{
			"prod": {Level: "read_only", MaskSensitive: true},
		},
	},
	"app_developer": {
		ID:            "app_developer",
		Scopes:        []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite, storage.ScopeSchemaMigrate, storage.ScopeDBWrite},
		DefaultAccess: "read_only",
		DefaultMask:   true,
		EnvRules: map[string]storage.ConnAccessPolicy{
			"dev":  {Level: "read_write", MaskSensitive: false},
			"test": {Level: "read_write", MaskSensitive: false},
			"uat":  {Level: "read_only", MaskSensitive: true},
			"prod": {Level: "read_only", MaskSensitive: true},
		},
	},
	"backup_inspector": {
		ID:            "backup_inspector",
		Scopes:        []string{storage.ScopeDBRead, storage.ScopeOpsBackup},
		DefaultAccess: "read_only",
		DefaultMask:   false,
		EnvRules:      map[string]storage.ConnAccessPolicy{},
	},
	"dba_release": {
		ID:            "dba_release",
		Scopes:        []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite, storage.ScopeSchemaMigrate, storage.ScopeDBWrite, storage.ScopeOpsBackup, storage.ScopeOpsSync, storage.ScopeDBAControl},
		DefaultAccess: "read_only",
		DefaultMask:   true,
		EnvRules: map[string]storage.ConnAccessPolicy{
			"dev":  {Level: "read_write", MaskSensitive: false},
			"test": {Level: "read_write", MaskSensitive: false},
			"uat":  {Level: "read_write", MaskSensitive: true},
			"prod": {Level: "read_only", MaskSensitive: true},
		},
	},
}

// GrantRequestStore 纯内存有界审批申请单存储（支持 TTL 过期、24h 只读过期墓碑、单 IP 速率限制与单 IP 活跃配额防挤占）
type GrantRequestStore struct {
	mu                 sync.Mutex
	items              map[string]GrantRequestRecord
	tombstones         map[string]GrantRequestRecord
	ipTimestamps       map[string][]time.Time
	nowFn              func() time.Time
	ttl                time.Duration
	tombstoneRetention time.Duration
	maxGlobal          int
	maxTombstones      int
	maxPerIP           int
	ratePerMin         int
}

// NewGrantRequestStore 构造默认规格的纯内存审批申请单存储
func NewGrantRequestStore() *GrantRequestStore {
	return &GrantRequestStore{
		items:              make(map[string]GrantRequestRecord),
		tombstones:         make(map[string]GrantRequestRecord),
		ipTimestamps:       make(map[string][]time.Time),
		nowFn:              time.Now,
		ttl:                DefaultGrantRequestTTL,
		tombstoneRetention: GrantTombstoneRetention,
		maxGlobal:          MaxGlobalGrantRequests,
		maxTombstones:      MaxGrantTombstones,
		maxPerIP:           MaxPerIPActiveGrants,
		ratePerMin:         GrantRequestRateLimitPerMin,
	}
}

func (g *GrantRequestStore) now() time.Time {
	if g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

// Create 校验并存入一条待审批的权限申请单（纯内存操作，绝不访问业务数据库或连接表）
func (g *GrantRequestStore) Create(clientIP string, in CreateGrantRequestInput) (GrantRequestRecord, error) {
	return g.CreateWithTarget(clientIP, in, "")
}

// CreateWithTarget 校验并存入一条待审批申请单；targetTokenID 仅由服务端在校验请求头未吊销 Bearer dbs_pat_ 后安全传入
func (g *GrantRequestStore) CreateWithTarget(clientIP string, in CreateGrantRequestInput, targetTokenID string) (GrantRequestRecord, error) {
	now := g.now()
	ipKey := strings.TrimSpace(clientIP)
	if ipKey == "" {
		ipKey = "unknown"
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.pruneExpiredLocked(now)

	// 1. 单 IP 每分钟创建速率滑窗限流（防刷接口 DoS）
	windowStart := now.Add(-time.Minute)
	recent := g.ipTimestamps[ipKey][:0]
	for _, ts := range g.ipTimestamps[ipKey] {
		if ts.After(windowStart) {
			recent = append(recent, ts)
		}
	}
	if len(recent) >= g.ratePerMin {
		g.ipTimestamps[ipKey] = recent
		return GrantRequestRecord{}, core.NewError(
			core.CodeTooManyReqs,
			fmt.Sprintf("请求过于频繁：单 IP 每分钟最多创建 %d 条权限申请单，请稍后重试", g.ratePerMin),
			nil,
		)
	}

	// 2. 规范化校验输入（零数据库 I/O，不暴露任何连接名侧信道）
	rec, err := normalizeGrantRequestInput(in, ipKey, now, g.ttl, strings.TrimSpace(targetTokenID))
	if err != nil {
		return GrantRequestRecord{}, err
	}

	// 3. 单 IP 活跃配额保护：先淘汰同 IP 最早一条，绝不允许恶意 IP 刷满挤掉其他正常 IP 的活跃审批单
	ipActiveIDs := make([]string, 0, g.maxPerIP+1)
	for id, item := range g.items {
		if item.RequesterIP == ipKey {
			ipActiveIDs = append(ipActiveIDs, id)
		}
	}
	if len(ipActiveIDs) >= g.maxPerIP {
		sort.Slice(ipActiveIDs, func(i, j int) bool {
			return g.items[ipActiveIDs[i]].CreatedAtMs < g.items[ipActiveIDs[j]].CreatedAtMs
		})
		for len(ipActiveIDs) >= g.maxPerIP {
			delete(g.items, ipActiveIDs[0])
			ipActiveIDs = ipActiveIDs[1:]
		}
	}

	// 4. 全局上限保护：若全池仍满，优先淘汰当前活跃数最多的 IP 的最旧条目（再退化淘汰全局最旧）
	if len(g.items) >= g.maxGlobal {
		g.evictOneLocked()
	}

	id, genErr := generateGrantRequestID()
	if genErr != nil {
		return GrantRequestRecord{}, core.NewError(core.CodeInternal, "生成高熵审批短码失败", genErr)
	}
	rec.RequestID = id
	g.items[id] = rec
	g.ipTimestamps[ipKey] = append(recent, now)

	// 顺手清理超过 5 分钟无活动的 IP 速率桶，防 map 无限增长
	if len(g.ipTimestamps) > 512 {
		for k, list := range g.ipTimestamps {
			if len(list) == 0 || list[len(list)-1].Before(now.Add(-5*time.Minute)) {
				delete(g.ipTimestamps, k)
			}
		}
	}
	return cloneGrantRecord(rec, now), nil
}

// Get 按 request_id 读取未过期的活跃申请单（供签发前强核验使用，绝不返回已过期墓碑）
func (g *GrantRequestStore) Get(requestID string) (GrantRequestRecord, error) {
	id := strings.TrimSpace(requestID)
	if !isValidGrantRequestID(id) {
		return GrantRequestRecord{}, core.NewError(core.CodeNotFound, "权限申请单不存在、已过期或已被处理", nil)
	}
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneExpiredLocked(now)

	rec, ok := g.items[id]
	if !ok {
		return GrantRequestRecord{}, core.NewError(core.CodeNotFound, "权限申请单不存在、已过期或已被处理", nil)
	}
	cp := cloneGrantRecord(rec, now)
	cp.Status = "active"
	return cp, nil
}

// GetWithExpiredSummary 读取活跃申请单，若已自然过期仍在 24h 只读墓碑池内则返回 status="expired" 的只读摘要（供人类浏览器查看并一键转手动预填）
func (g *GrantRequestStore) GetWithExpiredSummary(requestID string) (GrantRequestRecord, error) {
	id := strings.TrimSpace(requestID)
	if !isValidGrantRequestID(id) {
		return GrantRequestRecord{}, core.NewError(core.CodeNotFound, "权限申请单不存在、已过期或已被处理", nil)
	}
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneExpiredLocked(now)

	if rec, ok := g.items[id]; ok {
		cp := cloneGrantRecord(rec, now)
		cp.Status = "active"
		return cp, nil
	}
	if tomb, ok := g.tombstones[id]; ok {
		cp := cloneGrantRecord(tomb, now)
		cp.Status = "expired"
		cp.ExpiresInSeconds = 0
		return cp, nil
	}
	return GrantRequestRecord{}, core.NewError(core.CodeNotFound, "权限申请单不存在、已过期或已被处理", nil)
}

// Consume 原子消费并彻底删除指定活跃申请单（签发成功或拒绝时调用，确保绝不二次复用也不落入过期墓碑）
func (g *GrantRequestStore) Consume(requestID string) (GrantRequestRecord, bool) {
	id := strings.TrimSpace(requestID)
	if !isValidGrantRequestID(id) {
		return GrantRequestRecord{}, false
	}
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneExpiredLocked(now)

	rec, ok := g.items[id]
	if !ok {
		return GrantRequestRecord{}, false
	}
	delete(g.items, id)
	delete(g.tombstones, id)
	return cloneGrantRecord(rec, now), true
}

func (g *GrantRequestStore) pruneExpiredLocked(now time.Time) {
	nowMs := now.UnixMilli()
	retMs := g.tombstoneRetention.Milliseconds()
	if retMs <= 0 {
		retMs = GrantTombstoneRetention.Milliseconds()
	}
	for id, rec := range g.items {
		if rec.ExpiresAtMs <= nowMs {
			delete(g.items, id)
			if g.tombstones != nil && g.maxTombstones > 0 {
				tomb := rec
				tomb.Status = "expired"
				g.tombstones[id] = tomb
			}
		}
	}
	for id, tomb := range g.tombstones {
		if nowMs-tomb.ExpiresAtMs > retMs {
			delete(g.tombstones, id)
		}
	}
	for len(g.tombstones) > g.maxTombstones && g.maxTombstones > 0 {
		var oldestID string
		var oldestExp int64 = 1<<63 - 1
		for id, tomb := range g.tombstones {
			if tomb.ExpiresAtMs < oldestExp {
				oldestExp = tomb.ExpiresAtMs
				oldestID = id
			}
		}
		if oldestID == "" {
			break
		}
		delete(g.tombstones, oldestID)
	}
}

func (g *GrantRequestStore) evictOneLocked() {
	if len(g.items) == 0 {
		return
	}
	// 优先驱逐占坑最多的 IP 的最早条目，防止单/少数 IP 挤掉正常用户
	countByIP := make(map[string]int)
	for _, rec := range g.items {
		countByIP[rec.RequesterIP]++
	}
	maxIPCount := 0
	for _, c := range countByIP {
		if c > maxIPCount {
			maxIPCount = c
		}
	}
	var victimID string
	var victimCreated int64 = 1<<63 - 1
	for id, rec := range g.items {
		if maxIPCount > 1 && countByIP[rec.RequesterIP] < maxIPCount {
			continue
		}
		if rec.CreatedAtMs < victimCreated {
			victimCreated = rec.CreatedAtMs
			victimID = id
		}
	}
	if victimID != "" {
		delete(g.items, victimID)
	}
}

func cloneGrantRecord(rec GrantRequestRecord, now time.Time) GrantRequestRecord {
	cp := rec
	cp.Scopes = append([]string{}, rec.Scopes...)
	cp.RiskFlags = append([]string{}, rec.RiskFlags...)
	if len(rec.Warnings) > 0 {
		cp.Warnings = append([]string{}, rec.Warnings...)
	}
	if len(rec.EnvRules) > 0 {
		cp.EnvRules = make(map[string]storage.ConnAccessPolicy, len(rec.EnvRules))
		for k, v := range rec.EnvRules {
			cp.EnvRules[k] = v
		}
	}
	cp.ConnHints = make([]GrantConnHint, len(rec.ConnHints))
	for i, h := range rec.ConnHints {
		ch := h
		if h.MaskSensitive != nil {
			b := *h.MaskSensitive
			ch.MaskSensitive = &b
		}
		cp.ConnHints[i] = ch
	}
	rem := (cp.ExpiresAtMs - now.UnixMilli()) / 1000
	if rem < 0 {
		rem = 0
	}
	cp.ExpiresInSeconds = rem
	return cp
}

func generateGrantRequestID() (string, error) {
	const codeLen = 12
	const alphabetLen = len(grantCodeAlphabet)
	// 拒绝采样阈值为 alphabetLen 的最大整数倍，消除模偏差
	const maxUnbiased = (256 / alphabetLen) * alphabetLen

	out := make([]byte, codeLen)
	buf := make([]byte, 32)
	filled := 0
	for filled < codeLen {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) >= maxUnbiased {
				continue
			}
			out[filled] = grantCodeAlphabet[int(b)%alphabetLen]
			filled++
			if filled == codeLen {
				break
			}
		}
	}
	return GrantRequestIDPrefix + string(out), nil
}

func isValidGrantRequestID(id string) bool {
	if !strings.HasPrefix(id, GrantRequestIDPrefix) {
		return false
	}
	suffix := strings.TrimPrefix(id, GrantRequestIDPrefix)
	if len(suffix) != 12 {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if !strings.ContainsRune(grantCodeAlphabet, rune(suffix[i])) {
			return false
		}
	}
	return true
}

func normalizeGrantRequestInput(in CreateGrantRequestInput, ipKey string, now time.Time, defaultTTL time.Duration, targetTokenID string) (GrantRequestRecord, error) {
	name := sanitizeGrantText(in.Name, 64)
	if name == "" {
		name = "AI Agent 访问令牌"
	}
	agentName := sanitizeGrantText(in.AgentName, 48)
	reason := sanitizeGrantText(in.Reason, 280)
	if reason == "" {
		return GrantRequestRecord{}, core.NewError(core.CodeBadRequest, "缺少必需字段 reason（请简述权限申请的业务用途，便于管理员审阅）", nil)
	}

	var warnings []string

	// 解析审批窗口有效期（默认 30 分钟；请求方显式传入时钳制在 5 分钟..60 分钟）
	ttl := defaultTTL
	if ttl <= 0 {
		ttl = DefaultGrantRequestTTL
	}
	if in.ExpiresInSeconds > 0 {
		reqSec := in.ExpiresInSeconds
		if reqSec < MinGrantRequestTTLSeconds {
			reqSec = MinGrantRequestTTLSeconds
			warnings = append(warnings, fmt.Sprintf("expires_in_seconds 已钳制至下限 %d 秒", MinGrantRequestTTLSeconds))
		} else if reqSec > MaxGrantRequestTTLSeconds {
			reqSec = MaxGrantRequestTTLSeconds
			warnings = append(warnings, fmt.Sprintf("expires_in_seconds 已钳制至上限 %d 秒（60 分钟）", MaxGrantRequestTTLSeconds))
		}
		ttl = time.Duration(reqSec) * time.Second
	}

	// 解析申请意图：未绑定有效旧令牌时强制为 new
	intent := strings.ToLower(strings.TrimSpace(in.Intent))
	switch intent {
	case "new", "upgrade", "renew":
	case "":
		if targetTokenID != "" {
			intent = "upgrade"
		} else {
			intent = "new"
		}
	default:
		warnings = append(warnings, fmt.Sprintf("无效 intent=%q，已自动识别", in.Intent))
		if targetTokenID != "" {
			intent = "upgrade"
		} else {
			intent = "new"
		}
	}
	if targetTokenID == "" && intent != "new" {
		intent = "new"
		warnings = append(warnings, "未检测到有效且未吊销的现有 Bearer dbs_pat_ 令牌，已按新建令牌申请处理")
	}

	// 1. 解析可选预设（兼容 release_dba -> dba_release）
	presetKey := strings.ToLower(strings.TrimSpace(in.Preset))
	if presetKey == "release_dba" {
		presetKey = "dba_release"
	}
	var tpl grantPresetTemplate
	hasPreset := false
	if presetKey != "" && presetKey != "custom" {
		if found, ok := grantPresetCatalog[presetKey]; ok {
			tpl = found
			hasPreset = true
		} else {
			warnings = append(warnings, fmt.Sprintf("未识别的 preset=%q，已按自定义权限处理", presetKey))
			presetKey = "custom"
		}
	}

	// 2. 归一化原子 Scopes
	scopeSet := make(map[string]bool)
	if len(in.Scopes) > 0 {
		for _, raw := range in.Scopes {
			sc := strings.ToLower(strings.TrimSpace(raw))
			if sc == "" {
				continue
			}
			if !storage.ValidTokenScope(sc) {
				warnings = append(warnings, fmt.Sprintf("已自动忽略未知 Scope: %q", raw))
				continue
			}
			scopeSet[sc] = true
		}
	} else if hasPreset {
		for _, sc := range tpl.Scopes {
			scopeSet[sc] = true
		}
	}
	if len(scopeSet) == 0 {
		scopeSet[storage.ScopeDBRead] = true
	}
	scopes := make([]string, 0, len(scopeSet))
	for _, sc := range storage.AllTokenScopes {
		if scopeSet[sc] {
			scopes = append(scopes, sc)
		}
	}

	// 3. 归一化默认访问级别与脱敏策略（缺省最小权限：read_only + mask=true）
	defAccess := strings.ToLower(strings.TrimSpace(in.DefaultAccess))
	switch defAccess {
	case "denied", "read_only", "read_write":
	case "":
		if hasPreset {
			defAccess = tpl.DefaultAccess
		} else {
			defAccess = "read_only"
		}
	default:
		warnings = append(warnings, fmt.Sprintf("无效 default_access=%q，已回退为 read_only", in.DefaultAccess))
		defAccess = "read_only"
	}

	defMask := true
	if in.DefaultMask != nil {
		defMask = *in.DefaultMask
	} else if hasPreset {
		defMask = tpl.DefaultMask
	}

	// 4. 归一化环境批量规则
	envRules := make(map[string]storage.ConnAccessPolicy)
	if hasPreset {
		for k, v := range tpl.EnvRules {
			envRules[k] = v
		}
	}
	for rawEnv, rule := range in.EnvRules {
		envKey := strings.ToLower(strings.TrimSpace(rawEnv))
		switch envKey {
		case "dev", "test", "uat", "staging", "prod", "untagged":
		default:
			warnings = append(warnings, fmt.Sprintf("已忽略无效环境标签 env_rules[%q]", rawEnv))
			continue
		}
		lv := normalizeConnLevel(rule.Level)
		if lv == "" {
			warnings = append(warnings, fmt.Sprintf("环境规则 %q 级别 %q 无效，已回退为 read_only", envKey, rule.Level))
			lv = "read_only"
		}
		envRules[envKey] = storage.ConnAccessPolicy{
			Level:         lv,
			MaskSensitive: rule.MaskSensitive,
		}
	}
	if len(envRules) == 0 {
		envRules = nil
	}

	// 5. 归一化连接匹配提示（不查库，仅校验长度/条数与安全默认值）
	if len(in.ConnHints) > MaxGrantConnHints {
		return GrantRequestRecord{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("conn_hints 条数超过上限（最多 %d 条）", MaxGrantConnHints), nil)
	}
	connHints := make([]GrantConnHint, 0, len(in.ConnHints))
	seenHint := make(map[string]bool, len(in.ConnHints))
	for _, h := range in.ConnHints {
		m := sanitizeGrantText(h.Match, 128)
		if m == "" {
			continue
		}
		low := strings.ToLower(m)
		if seenHint[low] {
			continue
		}
		seenHint[low] = true
		lv := normalizeConnLevel(h.Level)
		if lv == "" {
			warnings = append(warnings, fmt.Sprintf("连接提示 %q 级别 %q 无效，已回退为 read_only", m, h.Level))
			lv = "read_only"
		}
		var maskPtr *bool
		if h.MaskSensitive != nil {
			b := *h.MaskSensitive
			maskPtr = &b
		} else {
			// 安全缺省：显式未传 mask_sensitive 时，read_only 强制默认 true，read_write 继承 default_mask
			fallback := defMask
			if lv == "read_only" {
				fallback = true
			}
			maskPtr = &fallback
		}
		connHints = append(connHints, GrantConnHint{
			Match:         m,
			Level:         lv,
			MaskSensitive: maskPtr,
		})
	}

	// 6. 有效天数强制钳制 1..365（默认 30 天，绝不允许外部申请单默认永不过期）
	ttlDays := in.TTLDays
	if ttlDays <= 0 {
		ttlDays = 30
	}
	if ttlDays > 365 {
		ttlDays = 365
		warnings = append(warnings, "申请单有效天数已钳制至上限 365 天（管理员可在审批页按需手动调整）")
	}

	// 7. 服务端统一计算高危风险标记（供前端红色二次确认强拦截）
	riskFlags := computeGrantRiskFlags(scopes, defAccess, envRules, connHints, in.AllowDestructive)

	createdMs := now.UnixMilli()
	expiresMs := now.Add(ttl).UnixMilli()
	return GrantRequestRecord{
		Status:           "active",
		Intent:           intent,
		TargetTokenID:    targetTokenID,
		Name:             name,
		AgentName:        agentName,
		Reason:           reason,
		Preset:           presetKey,
		Scopes:           scopes,
		DefaultAccess:    defAccess,
		DefaultMask:      defMask,
		EnvRules:         envRules,
		ConnHints:        connHints,
		AllowDestructive: in.AllowDestructive,
		TTLDays:          ttlDays,
		RequesterIP:      ipKey,
		RiskFlags:        riskFlags,
		Warnings:         warnings,
		CreatedAtMs:      createdMs,
		ExpiresAtMs:      expiresMs,
		ExpiresInSeconds: int64(ttl.Seconds()),
	}, nil
}

func computeGrantRiskFlags(
	scopes []string,
	defAccess string,
	envRules map[string]storage.ConnAccessPolicy,
	connHints []GrantConnHint,
	allowDestructive bool,
) []string {
	var flags []string
	if allowDestructive {
		flags = append(flags, "destructive_unlocked")
	}
	prodRisk := false
	if pr, ok := envRules["prod"]; ok {
		if pr.Level == "read_write" || (pr.Level != "denied" && !pr.MaskSensitive) {
			prodRisk = true
		}
	}
	for _, h := range connHints {
		if strings.Contains(strings.ToLower(h.Match), "prod") {
			if h.Level == "read_write" || (h.Level != "denied" && h.MaskSensitive != nil && !*h.MaskSensitive) {
				prodRisk = true
				break
			}
		}
	}
	if prodRisk {
		flags = append(flags, "prod_write_or_unmasked")
	}
	if defAccess == "read_write" {
		flags = append(flags, "default_read_write")
	}
	for _, sc := range scopes {
		if sc == storage.ScopeAdminConnections || sc == storage.ScopeOpsSync || sc == storage.ScopeDBAControl {
			flags = append(flags, "privileged_scope")
			break
		}
	}
	if flags == nil {
		flags = []string{}
	}
	return flags
}

func normalizeConnLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "denied", "read_only", "read_write":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

// sanitizeGrantText 剔除控制字符、零宽字符与 BiDi 双向欺骗字符，并将空白归一，按 rune 截断
func sanitizeGrantText(raw string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(raw))
	prevSpace := false
	count := 0
	for _, r := range raw {
		if isInvisibleOrBidiRune(r) {
			continue
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			if b.Len() > 0 && !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
				count++
			}
		} else {
			b.WriteRune(r)
			prevSpace = false
			count++
		}
		if maxRunes > 0 && count >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func isInvisibleOrBidiRune(r rune) bool {
	if (r >= 0x200B && r <= 0x200F) ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2060 && r <= 0x206F) ||
		r == 0xFEFF {
		return true
	}
	return false
}

// CreateGrantRequest 为外部 AI Agent 创建一条纯内存有界短链权限申请单（免登录，不触碰数据库）
func (s *Service) CreateGrantRequest(clientIP string, in CreateGrantRequestInput) (GrantRequestRecord, error) {
	return s.CreateGrantRequestWithToken(context.Background(), clientIP, "", in)
}

// CreateGrantRequestWithToken 创建短链权限申请单；若请求头携带存在且未吊销的现有 dbs_pat_（允许自然过期，绝不允许已吊销），
// 仅在服务端内部安全绑定 TargetTokenID 供人类登录后执行同归属人原地扩容/续期，绝不对外暴露令牌详情或允许匿名探测。
func (s *Service) CreateGrantRequestWithToken(ctx context.Context, clientIP, rawBearerToken string, in CreateGrantRequestInput) (GrantRequestRecord, error) {
	if s.grantStore == nil {
		return GrantRequestRecord{}, core.NewError(core.CodeInternal, "权限申请单服务未初始化", nil)
	}
	targetTokenID := ""
	tok := strings.TrimSpace(rawBearerToken)
	if strings.HasPrefix(tok, APITokenPrefix) && s.store != nil {
		sum := sha256.Sum256([]byte(tok))
		if rec, err := s.store.GetAPITokenByHash(ctx, hex.EncodeToString(sum[:])); err == nil && rec.RevokedAtMs == 0 {
			targetTokenID = rec.ID
		}
	}
	return s.grantStore.CreateWithTarget(clientIP, in, targetTokenID)
}

// GetGrantRequest 读取待审批权限申请单（兼容旧签名，透传 Background 上下文）
func (s *Service) GetGrantRequest(actor Principal, requestID string) (GrantRequestRecord, error) {
	return s.GetGrantRequestWithContext(context.Background(), actor, requestID)
}

// GetGrantRequestWithContext 读取待审批权限申请单或 24h 只读过期墓碑（仅人类浏览器会话可调用，严禁 API 令牌读取），
// 并在绑定了扩容目标令牌时按同归属人安全铁律填充目标令牌现状快照。
func (s *Service) GetGrantRequestWithContext(ctx context.Context, actor Principal, requestID string) (GrantRequestRecord, error) {
	if actor.TokenPolicy != nil {
		return GrantRequestRecord{}, core.NewError(core.CodeForbidden, "禁止使用 API 令牌读取待审批申请单，请通过浏览器登录会话审阅", nil)
	}
	if s.grantStore == nil {
		return GrantRequestRecord{}, core.NewError(core.CodeInternal, "权限申请单服务未初始化", nil)
	}
	rec, err := s.grantStore.GetWithExpiredSummary(requestID)
	if err != nil {
		return GrantRequestRecord{}, err
	}
	if rec.TargetTokenID != "" && s.store != nil {
		if tok, tErr := s.store.GetAPITokenByID(ctx, rec.TargetTokenID); tErr == nil {
			actorID := actor.UserID
			if actorID == "" {
				actorID = BuiltinAdminID
			}
			nowMs := time.Now().UnixMilli()
			expired := tok.ExpiresAtMs > 0 && tok.ExpiresAtMs <= nowMs
			revoked := tok.RevokedAtMs > 0
			snap := &GrantTargetTokenSnapshot{
				ID:            tok.ID,
				Name:          tok.Name,
				TokenPrefix:   tok.TokenPrefix,
				OwnerUserID:   tok.OwnerUserID,
				OwnerUsername: tok.OwnerUsername,
				ExpiresAtMs:   tok.ExpiresAtMs,
				Expired:       expired,
				Revoked:       revoked,
			}
			switch {
			case revoked:
				snap.CanInPlaceUpdate = false
				snap.InPlaceDeniedReason = "原令牌已被吊销，不可原地恢复或扩容，已自动切换为签发新令牌"
			case tok.OwnerUserID != actorID:
				// 严禁跨账号原地更新或窥探他人令牌策略
				snap.CanInPlaceUpdate = false
				snap.InPlaceDeniedReason = fmt.Sprintf("原令牌归属账号 %q，与当前登录账号 %q 不同；为防跨账号越权，已禁用原地更新并切换为您名下签发新令牌", tok.OwnerUsername, actor.Username)
			default:
				snap.CanInPlaceUpdate = true
				pol := tok.Policy.Normalize()
				snap.CurrentPolicy = &pol
			}
			rec.TargetToken = snap
		}
	}
	return rec, nil
}

// DeleteGrantRequest 拒绝并销毁待审批权限申请单（仅人类浏览器会话可调用）
func (s *Service) DeleteGrantRequest(ctx context.Context, actor Principal, clientIP, requestID string) error {
	if actor.TokenPolicy != nil {
		return core.NewError(core.CodeForbidden, "禁止使用 API 令牌操作待审批申请单", nil)
	}
	if s.grantStore == nil {
		return core.NewError(core.CodeInternal, "权限申请单服务未初始化", nil)
	}
	rec, ok := s.grantStore.Consume(requestID)
	if !ok {
		return core.NewError(core.CodeNotFound, "权限申请单不存在、已过期或已被处理", nil)
	}
	s.audit(ctx, "grant_rejected", actor.Username, clientIP, fmt.Sprintf("拒绝并销毁 AI 权限申请单 %s (name=%q, req_ip=%s)", rec.RequestID, rec.Name, rec.RequesterIP))
	return nil
}
