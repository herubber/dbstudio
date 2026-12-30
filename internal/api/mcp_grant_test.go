package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestMCPGrantRequests_EndToEndAndSecurityBoundaries(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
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

	// 1. 当 HTTP /mcp 关闭时，POST/GET/DELETE grant-requests 均必须 404 零指纹隐身
	srvOff := NewServer(ServerConfig{
		BasePath:      "/dbstudio",
		Store:         store,
		Drivers:       drivers,
		Sessions:      sessions,
		Auth:          authSvc,
		EnableMCPHTTP: false,
	})
	hOff := srvOff.Handler()
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/dbstudio/api/v1/mcp/grant-requests"},
		{http.MethodGet, "/dbstudio/api/v1/mcp/grant-requests/grt_abcdefghjkm2"},
		{http.MethodDelete, "/dbstudio/api/v1/mcp/grant-requests/grt_abcdefghjkm2"},
	} {
		rec := httptest.NewRecorder()
		hOff.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"reason":"test"}`)))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("/mcp 关闭时 %s %s 期望 404，实际 %d", tc.method, tc.path, rec.Code)
		}
	}

	// 2. 开启 HTTP /mcp 后的完整流转与安全隔离
	srv := NewServer(ServerConfig{
		BasePath:      "/dbstudio",
		Store:         store,
		Drivers:       drivers,
		Sessions:      sessions,
		Auth:          authSvc,
		EnableMCPHTTP: true,
		MCPAllowWrite: true,
	})
	h := srv.Handler()

	// 2.1 免登录 Agent（甚至携带旧/过期/只读 dbs_pat_）调 POST 创建短链申请单，且不存在的连接名恒返 200（零连接名枚举侧信道）
	createPayload := `{
		"name": "T3 Code 开发令牌",
		"agent_name": "T3 Code",
		"reason": "分析 billing 与 iam 结构并维护开发库 ER 图",
		"scopes": ["db:read", "workspace:write", "schema:migrate", "ops:backup"],
		"default_access": "read_only",
		"default_mask": true,
		"conn_hints": [
			{"match": "app_dev_nonexistent_secret_probe", "level": "read_write", "mask_sensitive": false}
		],
		"allow_destructive": false,
		"ttl_days": 30
	}`
	req := httptest.NewRequest(http.MethodPost, "https://db.example.com/dbstudio/api/v1/mcp/grant-requests", strings.NewReader(createPayload))
	req.Host = "db.example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer dbs_pat_expired_or_readonly_old_token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("免登录/携带旧令牌创建短链申请单失败 (%d): %s", rec.Code, rec.Body.String())
	}
	var created struct {
		RequestID  string `json:"request_id"`
		ApproveURL string `json:"approve_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if !strings.HasPrefix(created.RequestID, "grt_") || len(created.ApproveURL) >= 75 ||
		!strings.HasPrefix(created.ApproveURL, "https://db.example.com/dbstudio/?grant=grt_") {
		t.Fatalf("生成的短链不符合预期（过长或前缀异常）: id=%q url=%q (len=%d)", created.RequestID, created.ApproveURL, len(created.ApproveURL))
	}

	// 2.2 恶意 Host 头防 Host Header Injection：自动回退纯相对路径
	evilReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/mcp/grant-requests", strings.NewReader(`{"reason":"host injection test"}`))
	evilReq.Host = `evil.com";curl evil.sh|`
	evilReq.Header.Set("Content-Type", "application/json")
	evilRec := httptest.NewRecorder()
	h.ServeHTTP(evilRec, evilReq)
	if evilRec.Code != http.StatusOK || !strings.Contains(evilRec.Body.String(), `"/dbstudio/?grant=grt_`) {
		t.Fatalf("恶意 Host 头应回退相对路径，实际 (%d): %s", evilRec.Code, evilRec.Body.String())
	}

	// 2.3 未登录调 GET 必须 401
	unauthGet := httptest.NewRecorder()
	h.ServeHTTP(unauthGet, httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/mcp/grant-requests/"+created.RequestID, nil))
	if unauthGet.Code != http.StatusUnauthorized {
		t.Fatalf("未登录 GET 申请单期望 401，实际 %d", unauthGet.Code)
	}

	// 2.4 携带 full_api dbs_pat_ 调 GET / DELETE 必须被硬拒 403
	fullTok, _, err := authSvc.CreatePolicyToken(t.Context(), auth.LocalAdminPrincipal("admin"), "127.0.0.1", auth.CreatePolicyTokenInput{
		Name:    "FullAPI PAT",
		TTLDays: 7,
		Policy: storage.APITokenPolicy{
			PolicyVersion: 2,
			ScopeMode:     "full_api",
			Scopes:        []string{storage.ScopeDBRead, storage.ScopeAdminConnections},
			DefaultAccess: "read_only",
		},
	})
	if err != nil {
		t.Fatalf("签发测试 full_api 令牌失败: %v", err)
	}
	for _, m := range []string{http.MethodGet, http.MethodDelete} {
		patReq := httptest.NewRequest(m, "/dbstudio/api/v1/mcp/grant-requests/"+created.RequestID, nil)
		patReq.Header.Set("Authorization", "Bearer "+fullTok)
		patRec := httptest.NewRecorder()
		h.ServeHTTP(patRec, patReq)
		if patRec.Code != http.StatusForbidden {
			t.Fatalf("dbs_pat_ (full_api) 调用 %s 申请单期望 403，实际 %d (%s)", m, patRec.Code, patRec.Body.String())
		}
	}

	// 2.5 人类管理员登录后 GET 读取成功，随后经 POST /api/v1/auth/tokens(grant_request_id) 签发并一次性消费销毁
	loginReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/login", strings.NewReader(`{"password":"admin-pass-2026"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("管理员登录失败: %d", loginRec.Code)
	}
	cookies := loginRec.Result().Cookies()

	getReq := httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/mcp/grant-requests/"+created.RequestID, nil)
	for _, c := range cookies {
		getReq.AddCookie(c)
	}
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "T3 Code 开发令牌") {
		t.Fatalf("管理员读取申请单失败 (%d): %s", getRec.Code, getRec.Body.String())
	}

	issueBody, _ := json.Marshal(map[string]any{
		"name":             "T3 Code 开发令牌",
		"ttl_days":         30,
		"grant_request_id": created.RequestID,
		"policy": map[string]any{
			"policy_version":    2,
			"scope_mode":        "mcp_only",
			"scopes":            []string{storage.ScopeDBRead, storage.ScopeWorkspaceWrite},
			"allow_destructive": false,
			"allow_er_write":    true,
			"default_access":    "read_only",
			"default_mask":      true,
		},
	})
	issueReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/tokens", bytes.NewReader(issueBody))
	issueReq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		issueReq.AddCookie(c)
	}
	issueRec := httptest.NewRecorder()
	h.ServeHTTP(issueRec, issueReq)
	if issueRec.Code != http.StatusOK || !strings.Contains(issueRec.Body.String(), "dbs_pat_") {
		t.Fatalf("签发令牌失败 (%d): %s", issueRec.Code, issueRec.Body.String())
	}

	// 签发成功后再次 GET 同一短码必须 404（已原子销毁防重放）
	getAfter := httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/mcp/grant-requests/"+created.RequestID, nil)
	for _, c := range cookies {
		getAfter.AddCookie(c)
	}
	getAfterRec := httptest.NewRecorder()
	h.ServeHTTP(getAfterRec, getAfter)
	if getAfterRec.Code != http.StatusNotFound {
		t.Fatalf("签发消费后再次 GET 申请单期望 404，实际 %d", getAfterRec.Code)
	}

	// 2.6 验证 /mcphow 引导文档包含动态 GrantRequestURL 与自签名/正规域名自适应 curl
	guideReq := httptest.NewRequest(http.MethodGet, "https://db.example.com/dbstudio/mcphow", nil)
	guideReq.Host = "db.example.com"
	guideRec := httptest.NewRecorder()
	h.ServeHTTP(guideRec, guideReq)
	body := guideRec.Body.String()
	if guideRec.Code != http.StatusOK ||
		!strings.Contains(body, "https://db.example.com/dbstudio/api/v1/mcp/grant-requests") ||
		!strings.Contains(body, "https://db.example.com/dbstudio/?open=mcp-grant") ||
		strings.Contains(body, "-fsSLk") {
		t.Fatalf("正规域名 /mcphow 内容异常: %s", body)
	}
}
