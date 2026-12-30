package auth

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

func boolPtr(v bool) *bool { return &v }

func TestGrantRequestStore_TTLRateLimitAndPerIPFairness(t *testing.T) {
	now := time.Date(2026, 12, 29, 22, 0, 0, 0, time.UTC)
	gs := NewGrantRequestStore()
	gs.nowFn = func() time.Time { return now }
	gs.maxGlobal = 20
	gs.maxPerIP = 4
	gs.ratePerMin = 6

	// 1. 正常管理员 IP 创建 1 条待审单
	adminRec, err := gs.Create("10.0.0.10", CreateGrantRequestInput{
		Name:   "正常管理员单",
		Reason: "分析开发库结构",
		Scopes: []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite},
	})
	if err != nil {
		t.Fatalf("正常创建失败: %v", err)
	}
	if !strings.HasPrefix(adminRec.RequestID, GrantRequestIDPrefix) || len(adminRec.RequestID) != len(GrantRequestIDPrefix)+12 {
		t.Fatalf("短码格式不符预期: %q", adminRec.RequestID)
	}

	// 2. 单 IP 每分钟速率限制（超过 6 次返回 CodeTooManyReqs）
	for i := 0; i < 6; i++ {
		if _, err := gs.Create("198.51.100.99", CreateGrantRequestInput{
			Name:   fmt.Sprintf("spam-%d", i),
			Reason: "spam test",
		}); err != nil {
			t.Fatalf("第 %d 次创建不应触发限流: %v", i+1, err)
		}
	}
	if _, err := gs.Create("198.51.100.99", CreateGrantRequestInput{
		Name:   "spam-over",
		Reason: "should be rate limited",
	}); err == nil {
		t.Fatalf("第 7 次请求应触发 429 限流")
	} else {
		var dbErr *core.DbError
		if !errors.As(err, &dbErr) || dbErr.Code != core.CodeTooManyReqs {
			t.Fatalf("期望 CodeTooManyReqs，实际: %v", err)
		}
	}

	// 3. 验证单 IP 活跃上限防挤占：恶意 IP 跨分钟反复刷满仍最多占 maxPerIP(4) 条，绝不挤掉 10.0.0.10 的正常申请单
	for round := 1; round <= 5; round++ {
		now = now.Add(65 * time.Second)
		for i := 0; i < 5; i++ {
			_, _ = gs.Create("198.51.100.99", CreateGrantRequestInput{
				Name:   fmt.Sprintf("flood-%d-%d", round, i),
				Reason: "flood",
			})
		}
	}
	if _, err := gs.Get(adminRec.RequestID); err != nil {
		t.Fatalf("正常 IP 的活跃申请单被恶意 IP 刷满挤掉了: %v", err)
	}

	// 4. 默认 30 分钟 TTL 过期后活跃池不可审批，但 24h 只读过期墓碑仍可查摘要供转手动预填
	now = now.Add(31 * time.Minute)
	if _, err := gs.Get(adminRec.RequestID); err == nil {
		t.Fatalf("超过 30 分钟 TTL 后活跃池申请单应当过期不可直接消费")
	}
	tomb, tErr := gs.GetWithExpiredSummary(adminRec.RequestID)
	if tErr != nil || tomb.Status != "expired" || tomb.Name != "正常管理员单" {
		t.Fatalf("过期后 24h 墓碑应返回 status=expired 只读摘要，实际: err=%v rec=%+v", tErr, tomb)
	}
	now = now.Add(25 * time.Hour)
	if _, err := gs.GetWithExpiredSummary(adminRec.RequestID); err == nil {
		t.Fatalf("超过 24h 墓碑保留期后应当彻底回收")
	}
}

func TestGrantRequest_InPlaceUpgradeSameOwnerAndCrossOwnerGuard(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc, err := NewService(store, Config{
		EnvPassword: "admin-pass-2026",
		SessionTTL:  time.Hour,
	})
	if err != nil {
		t.Fatalf("初始化认证服务失败: %v", err)
	}

	admin := LocalAdminPrincipal("admin")
	plain, origRec, err := svc.CreatePolicyToken(t.Context(), admin, "127.0.0.1", CreatePolicyTokenInput{
		Name:    "只读分析令牌",
		TTLDays: 30,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "read_only",
			DefaultMask:   true,
		},
	})
	if err != nil {
		t.Fatalf("创建初始令牌失败: %v", err)
	}

	// 1. 携带现有未吊销 Bearer dbs_pat_ 发起扩容短链申请
	grant, err := svc.CreateGrantRequestWithToken(t.Context(), "10.0.0.5", plain, CreateGrantRequestInput{
		Reason:           "需要新增 ER 画布维护权限",
		Scopes:           []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite},
		ExpiresInSeconds: 1800,
	})
	if err != nil {
		t.Fatalf("创建扩容申请单失败: %v", err)
	}
	if grant.TargetTokenID != origRec.ID || grant.Intent != "upgrade" {
		t.Fatalf("期望自动绑定原令牌 %s 且 intent=upgrade，实际 target=%q intent=%q", origRec.ID, grant.TargetTokenID, grant.Intent)
	}

	// 2. 其他账号读取时：绝不允许原地更新也不暴露原令牌策略
	other := Principal{UserID: "usr-other", Username: "bob", Role: storage.RoleMember}
	crossView, err := svc.GetGrantRequestWithContext(t.Context(), other, grant.RequestID)
	if err != nil || crossView.TargetToken == nil || crossView.TargetToken.CanInPlaceUpdate || crossView.TargetToken.CurrentPolicy != nil {
		t.Fatalf("跨账号访问扩容申请单必须禁用原地更新并隐藏原策略，实际: err=%v target=%+v", err, crossView.TargetToken)
	}

	// 3. 原归属人读取：允许原地更新并可见当前策略
	ownView, err := svc.GetGrantRequestWithContext(t.Context(), admin, grant.RequestID)
	if err != nil || ownView.TargetToken == nil || !ownView.TargetToken.CanInPlaceUpdate || ownView.TargetToken.CurrentPolicy == nil {
		t.Fatalf("原归属人应允许原地更新，实际: err=%v target=%+v", err, ownView.TargetToken)
	}

	// 4. 原归属人原地更新：原子消费申请单，且原 Token 立刻热生效新 Scope
	updated, err := svc.UpdatePolicyToken(t.Context(), admin, "127.0.0.1", origRec.ID, UpdatePolicyTokenInput{
		TTLDays:        60,
		GrantRequestID: grant.RequestID,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite},
			AllowERWrite:  true,
			DefaultAccess: "read_only",
			DefaultMask:   true,
		},
	})
	if err != nil {
		t.Fatalf("原地更新令牌失败: %v", err)
	}
	if len(updated.Policy.Scopes) != 2 {
		t.Fatalf("原地更新后 Scope 未生效: %+v", updated.Policy.Scopes)
	}
	if _, err := svc.GetGrantRequestWithContext(t.Context(), admin, grant.RequestID); err == nil {
		t.Fatalf("原地更新消费后短链应彻底销毁不可再读")
	}

	// 5. 原 plain token 直接鉴权立刻拿到最新策略
	p, ok := svc.AuthenticateWithIP(t.Context(), plain, "127.0.0.1")
	if !ok || p.TokenPolicy == nil || !p.TokenPolicy.HasScope(storage.ScopeWorkspaceWrite) {
		t.Fatalf("原地热更新后原令牌立即鉴权应已具备 workspace:write，实际 ok=%v policy=%+v", ok, p.TokenPolicy)
	}
}

func TestGrantRequest_NormalizationMaskDefaultRiskFlagsAndOneTimeConsume(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc, err := NewService(store, Config{
		EnvPassword: "admin-pass-2026",
		SessionTTL:  time.Hour,
	})
	if err != nil {
		t.Fatalf("初始化认证服务失败: %v", err)
	}

	// 1. 缺省 mask_sensitive 不因 Go bool 零值误关脱敏；自动过滤未知 Scope；兼容 release_dba；钳制 ttl_days；识别高危标记
	rec, err := svc.CreateGrantRequest("10.1.2.3", CreateGrantRequestInput{
		Name:             "研发\u202E令牌", // 含 BiDi 双向欺骗字符
		Reason:           "排查 app_dev 与生产差异",
		Preset:           "release_dba",
		Scopes:           []string{"db:read", "bogus:scope", "schema:migrate"},
		DefaultAccess:    "read_write",
		AllowDestructive: true,
		TTLDays:          9999,
		ConnHints: []GrantConnHint{
			{Match: "order_ro", Level: "read_only"}, // 省略 MaskSensitive -> 必须默认 true！
			{Match: "prod_main", Level: "read_write", MaskSensitive: boolPtr(false)},
		},
	})
	if err != nil {
		t.Fatalf("创建申请单失败: %v", err)
	}
	if strings.ContainsRune(rec.Name, '\u202E') {
		t.Fatalf("未清理 BiDi 控制字符: %q", rec.Name)
	}
	if rec.Preset != "dba_release" {
		t.Fatalf("未兼容归一化 release_dba -> dba_release，实际: %q", rec.Preset)
	}
	if rec.TTLDays != 365 {
		t.Fatalf("期望 ttl_days 钳制为 365，实际: %d", rec.TTLDays)
	}
	if len(rec.ConnHints) != 2 || rec.ConnHints[0].MaskSensitive == nil || !*rec.ConnHints[0].MaskSensitive {
		t.Fatalf("read_only 省略 mask_sensitive 时必须安全默认 true，实际: %+v", rec.ConnHints)
	}
	riskSet := make(map[string]bool)
	for _, rf := range rec.RiskFlags {
		riskSet[rf] = true
	}
	for _, want := range []string{"destructive_unlocked", "prod_write_or_unmasked", "default_read_write"} {
		if !riskSet[want] {
			t.Fatalf("缺少预期高危风险标记 %q，实际: %+v", want, rec.RiskFlags)
		}
	}

	// 2. 携带该 GrantRequestID 签发令牌后一次性消费销毁，二次复用必须返回 Conflict
	actor := LocalAdminPrincipal("admin")
	plain, _, err := svc.CreatePolicyToken(t.Context(), actor, "127.0.0.1", CreatePolicyTokenInput{
		Name:           "审批通过令牌",
		TTLDays:        30,
		GrantRequestID: rec.RequestID,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "read_only",
			DefaultMask:   true,
		},
	})
	if err != nil || !strings.HasPrefix(plain, APITokenPrefix) {
		t.Fatalf("关联申请单签发令牌失败: err=%v", err)
	}
	if _, err := svc.GetGrantRequest(actor, rec.RequestID); err == nil {
		t.Fatalf("签发成功后申请单应当已被原子销毁")
	}
	if _, _, err := svc.CreatePolicyToken(t.Context(), actor, "127.0.0.1", CreatePolicyTokenInput{
		Name:           "重放签发尝试",
		TTLDays:        30,
		GrantRequestID: rec.RequestID,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "read_only",
		},
	}); err == nil {
		t.Fatalf("二次复用已消费的 GrantRequestID 应当被拒绝")
	}
}
