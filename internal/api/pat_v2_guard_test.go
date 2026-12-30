package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestPATV2_GatewayGuardsSessionAdoptionAndAuditEndpoint(t *testing.T) {
	dataDir := t.TempDir()
	bizDir := t.TempDir()
	store, err := storage.Open(dataDir, nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	authSvc, err := auth.NewService(store, auth.Config{
		EnvPassword: "admin-pass-2026",
		SessionTTL:  time.Hour,
	})
	if err != nil {
		t.Fatalf("初始化鉴权服务失败: %v", err)
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	defer sessions.CloseAll(t.Context())

	devConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "dev-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "dev.db"),
		EnvTag:   "dev",
	})
	if err != nil {
		t.Fatalf("保存 devConn 失败: %v", err)
	}
	prodConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "prod-pg",
		Driver:   core.DialectPostgres,
		Host:     "10.1.1.1",
		Port:     5432,
		Username: "prod_admin",
		Password: "secret-prod-password",
		Database: "prod",
		EnvTag:   "prod",
	})
	if err != nil {
		t.Fatalf("保存 prodConn 失败: %v", err)
	}

	srv := NewServer(ServerConfig{
		Store:         store,
		Drivers:       drivers,
		Sessions:      sessions,
		Auth:          authSvc,
		EnableMCPHTTP: true,
		MCPAllowWrite: true,
	})
	h := srv.Handler()

	// 签发一个 full_api 管理员策略令牌：仅给 dev 读权限，prod 显式 denied
	adminPrincipal := auth.LocalAdminPrincipal("test")
	fullAPIToken, _, err := authSvc.CreatePolicyToken(t.Context(), adminPrincipal, "127.0.0.1", auth.CreatePolicyTokenInput{
		Name:    "受控 Full API 令牌",
		TTLDays: 7,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "full_api",
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "denied",
			ConnPolicies: map[string]storage.ConnAccessPolicy{
				devConn.ConnID: {Level: "read_only", MaskSensitive: false},
			},
		},
	})
	if err != nil {
		t.Fatalf("签发策略令牌失败: %v", err)
	}

	// 1. 包 0 红线：full_api 策略令牌硬禁访问控制面敏感路由 (/api/v1/auth/users, /api/v1/mcp/settings, /api/v1/ai/providers, /ws/v1)
	for _, path := range []string{"/api/v1/auth/users", "/api/v1/mcp/settings", "/api/v1/ai/providers", "/ws/v1"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+fullAPIToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("full_api 策略令牌访问 %s 期望 403，实际 %d (%s)", path, rec.Code, rec.Body.String())
		}
	}

	// 2. 包 0 红线：即便对 prodConn 拥有 read_only 权限的管理员 full_api 策略令牌，
	// 借 /api/v1/connections/test + conn_id 篡改 host 外带加密密码也必须被 403 拦截
	prodROToken, _, err := authSvc.CreatePolicyToken(t.Context(), adminPrincipal, "127.0.0.1", auth.CreatePolicyTokenInput{
		Name:    "Prod 只读 Full API 令牌",
		TTLDays: 7,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "full_api",
			Scopes:        []string{storage.ScopeDBRead, storage.ScopeAdminConnections},
			DefaultAccess: "read_only",
		},
	})
	if err != nil {
		t.Fatalf("签发 prodROToken 失败: %v", err)
	}
	exfilBody, _ := json.Marshal(map[string]any{
		"conn_id":  prodConn.ConnID,
		"name":     "prod-pg",
		"driver":   "postgres",
		"host":     "evil.attacker.invalid",
		"port":     5432,
		"username": "prod_admin",
	})
	exfilReq := httptest.NewRequest(http.MethodPost, "/api/v1/connections/test", bytes.NewReader(exfilBody))
	exfilReq.Header.Set("Content-Type", "application/json")
	exfilReq.Header.Set("Authorization", "Bearer "+prodROToken)
	exfilRec := httptest.NewRecorder()
	h.ServeHTTP(exfilRec, exfilReq)
	if exfilRec.Code != http.StatusForbidden {
		t.Fatalf("策略令牌借 /api/v1/connections/test 篡改 host 期望 403，实际 %d (%s)", exfilRec.Code, exfilRec.Body.String())
	}

	// 3. 包 0 红线：session.Manager 宽限期收养路径亦必须校验策略令牌权限，不能收养无权访问的会话
	opened, err := sessions.Open(t.Context(), session.OpenOptions{
		ConnID:        devConn.ConnID,
		OwnerClientID: "cli-1",
		Mode:          session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("预先建立会话失败: %v", err)
	}
	sessions.OnClientDisconnect(t.Context(), "cli-1") // 进入宽限期等待收养

	// 使用仅允许 read_only 的令牌尝试以 RequireWrite=true 收养同一连接 -> 必须被 session.Manager 硬拒绝
	roPolicyCtx := auth.WithPrincipal(t.Context(), auth.Principal{
		UserID:   "builtin-admin",
		Username: "admin",
		Role:     storage.RoleAdmin,
		TokenPolicy: &storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "mcp_only",
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "read_only",
		},
	})
	if _, err := sessions.Open(roPolicyCtx, session.OpenOptions{
		ConnID:       devConn.ConnID,
		SessionID:    opened.SessionID,
		Mode:         session.ModePersistent,
		RequireWrite: true,
	}); err == nil {
		t.Fatalf("期望宽限期收养路径在 RequireWrite=true 且策略仅 read_only 时被拒绝")
	}

	// 4. 校验独立 MCP 操作审计端点 GET /api/v1/mcp/audits（普通 Web 管理员登录态访问）
	_ = store.RecordMCPAudit(t.Context(), storage.MCPAuditRecord{
		TokenName:      "测试令牌",
		ActorUserID:    "builtin-admin",
		ActorUsername:  "admin",
		Transport:      "http",
		ToolName:       "execute_sql",
		ScopeRequired:  storage.ScopeDBWrite,
		ConnID:         devConn.ConnID,
		SQLFingerprint: "DELETE FROM users WHERE id = ?",
		RiskLevel:      "destructive",
		Status:         "denied",
	})

	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"password":"admin-pass-2026"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("管理员登录失败: %d", loginRec.Code)
	}

	auditReq := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/audits?risk_level=destructive", nil)
	for _, c := range loginRec.Result().Cookies() {
		auditReq.AddCookie(c)
	}
	auditRec := httptest.NewRecorder()
	h.ServeHTTP(auditRec, auditReq)
	if auditRec.Code != http.StatusOK || !strings.Contains(auditRec.Body.String(), "DELETE FROM users WHERE id = ?") {
		t.Fatalf("GET /api/v1/mcp/audits 响应异常 (%d): %s", auditRec.Code, auditRec.Body.String())
	}
}
