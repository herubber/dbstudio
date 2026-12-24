package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/storage"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := HashPassword("s3cr3t-Pass!")
	if err != nil {
		t.Fatalf("HashPassword 失败: %v", err)
	}
	if !VerifyPasswordHash("s3cr3t-Pass!", hash) {
		t.Fatalf("正确密码应当校验通过")
	}
	if VerifyPasswordHash("wrong-pass", hash) {
		t.Fatalf("错误密码不应校验通过")
	}
}

func TestWebPasswordLifecycleAndTokenInvalidation(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc, err := NewService(store, Config{SessionTTL: time.Hour, FailDelay: -1})
	if err != nil {
		t.Fatalf("初始化鉴权服务失败: %v", err)
	}
	ctx := context.Background()

	if svc.IsEnabled(ctx) {
		t.Fatalf("默认应为关闭状态")
	}
	if !svc.VerifyToken(ctx, "") {
		t.Fatalf("未启用密码时应直接放行")
	}

	tok1, _, err := svc.UpdatePassword(ctx, "", "pass1234")
	if err != nil {
		t.Fatalf("启用密码失败: %v", err)
	}
	if !svc.IsEnabled(ctx) || !svc.VerifyToken(ctx, tok1) {
		t.Fatalf("启用后刚签发令牌应有效")
	}
	if st := svc.Status(ctx, tok1); st.RequireUsername || !st.Authenticated {
		t.Fatalf("纯单密码模式下不应要求用户名: %+v", st)
	}

	tokLogin, _, err := svc.Login(ctx, "127.0.0.1", "pass1234")
	if err != nil || !svc.VerifyToken(ctx, tokLogin) {
		t.Fatalf("正确密码登录失败: %v", err)
	}

	// 修改密码后旧令牌立即失效
	tok2, _, err := svc.UpdatePassword(ctx, "pass1234", "newpass5678")
	if err != nil {
		t.Fatalf("修改密码失败: %v", err)
	}
	if svc.VerifyToken(ctx, tok1) || svc.VerifyToken(ctx, tokLogin) {
		t.Fatalf("修改密码后旧版本令牌必须立即失效")
	}
	if !svc.VerifyToken(ctx, tok2) {
		t.Fatalf("新版本令牌应有效")
	}

	if err := svc.DisablePassword(ctx, "wrong"); err == nil {
		t.Fatalf("错误密码不应允许关闭保护")
	}
	if err := svc.DisablePassword(ctx, "newpass5678"); err != nil {
		t.Fatalf("关闭密码保护失败: %v", err)
	}
	if svc.IsEnabled(ctx) {
		t.Fatalf("关闭后应恢复未启用状态")
	}
}

func TestMultiUserLifecycleAndBruteForceProtection(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc, err := NewService(store, Config{
		EnvPassword:   "admin-secret",
		MaxFailSoft:   3,
		MaxFailMedium: 6,
		MaxFailHard:   9,
		FailDelay:     -1,
	})
	if err != nil {
		t.Fatalf("初始化服务失败: %v", err)
	}
	ctx := context.Background()

	// 1. 仅内置单密码时不需要用户名
	if st := svc.Status(ctx, ""); !st.Enabled || st.RequireUsername || !st.ManagedByEnv {
		t.Fatalf("初始单密码状态异常: %+v", st)
	}

	adminActor := Principal{UserID: BuiltinAdminID, Username: "admin", Role: storage.RoleAdmin}
	member, err := svc.CreateUser(ctx, adminActor, "127.0.0.1", CreateUserInput{
		Username:    "alice",
		DisplayName: "Alice",
		Password:    "alice-1234",
		Role:        storage.RoleMember,
	})
	if err != nil {
		t.Fatalf("创建成员失败: %v", err)
	}

	// 2. 创建成员后自动切换为多账号模式（RequireUsername=true）
	if st := svc.Status(ctx, ""); !st.RequireUsername || st.Mode != "multi_user" {
		t.Fatalf("创建成员后应自动切换多账号模式: %+v", st)
	}

	// 3. 成员登录 & 校验身份
	mTok, _, mp, err := svc.LoginWithUser(ctx, "10.0.0.2", "alice", "alice-1234")
	if err != nil || mp.UserID != member.ID || mp.IsAdmin() {
		t.Fatalf("成员登录异常: %+v, err=%v", mp, err)
	}
	if p2, ok := svc.Authenticate(ctx, mTok); !ok || p2.Username != "alice" {
		t.Fatalf("成员令牌认证失败: %+v, ok=%v", p2, ok)
	}

	// 4. 禁用成员后旧令牌立即失效
	disabled := true
	if _, err := svc.UpdateUser(ctx, adminActor, "127.0.0.1", member.ID, UpdateUserInput{Disabled: &disabled}); err != nil {
		t.Fatalf("禁用成员失败: %v", err)
	}
	if _, ok := svc.Authenticate(ctx, mTok); ok {
		t.Fatalf("禁用成员后其旧令牌必须立即失效")
	}

	// 5. 分布式账号维度防爆破：不同 IP 连续撞 admin 3 次 -> admin 账号被锁定，换第 4 个 IP 仍拦截
	for i, ip := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
		if _, _, _, lErr := svc.LoginWithUser(ctx, ip, "admin", "bad"); lErr == nil {
			t.Fatalf("第 %d 次错误密码不应成功", i+1)
		}
	}
	if _, _, _, lErr := svc.LoginWithUser(ctx, "4.4.4.4", "admin", "admin-secret"); lErr == nil {
		t.Fatalf("账号维度防爆破必须拦截换 IP 继续尝试")
	}
	if len(svc.ListLockouts()) == 0 {
		t.Fatalf("应返回当前活跃防爆破锁定条目")
	}

	// 6. 管理员手动解封后立即恢复登录
	svc.UnlockKey(ctx, adminActor, "127.0.0.1", "user:admin")
	if _, _, _, lErr := svc.LoginWithUser(ctx, "4.4.4.4", "admin", "admin-secret"); lErr != nil {
		t.Fatalf("解封后 admin 应可正常登录: %v", lErr)
	}
	audits, err := svc.ListAudits(ctx, 20)
	if err != nil || len(audits) == 0 {
		t.Fatalf("应记录登录与管理审计日志: %v", err)
	}
}

func TestTrustedProxyRightmostClientIPExtraction(t *testing.T) {
	svc, err := NewService(nil, Config{
		TrustedProxies: []string{"127.0.0.1/8", "::1/128"},
		FailDelay:      -1,
	})
	if err != nil {
		t.Fatalf("初始化失败: %v", err)
	}

	// 场景 A：经由本机 Nginx (127.0.0.1) 反代，攻击者在左侧伪造 XFF: 9.9.9.9，代理在右侧追加真实公网 IP 203.0.113.7
	reqViaProxy := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqViaProxy.RemoteAddr = "127.0.0.1:54321"
	reqViaProxy.Header.Set("X-Forwarded-For", "9.9.9.9, 203.0.113.7")
	if got := svc.ExtractClientIP(reqViaProxy); got != "203.0.113.7" {
		t.Fatalf("经可信反代应取最右非信任真实 IP 203.0.113.7，实际拿到 %s", got)
	}

	// 场景 B：公网直连（非可信代理），攻击者伪造 XFF，必须完全忽略 XFF 取真实 RemoteAddr
	reqDirect := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqDirect.RemoteAddr = "198.51.100.8:40000"
	reqDirect.Header.Set("X-Forwarded-For", "1.2.3.4")
	reqDirect.Header.Set("X-Real-IP", "5.6.7.8")
	if got := svc.ExtractClientIP(reqDirect); got != "198.51.100.8" {
		t.Fatalf("非可信代理直连必须忽略伪造 XFF，期望 198.51.100.8，实际 %s", got)
	}
}
