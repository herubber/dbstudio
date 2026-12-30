package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/mcp"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestSinglePasswordAuthWithBasePathAndMCPHTTP(t *testing.T) {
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

	srv := NewServer(ServerConfig{
		BasePath:      "/dbstudio",
		Store:         store,
		Drivers:       drivers,
		Sessions:      sessions,
		Auth:          authSvc,
		EnableMCPHTTP: true,
		MCPAllowWrite: false,
	})
	h := srv.Handler()

	// 1. 未登录时：/api/v1/auth/status 与 /api/v1/health 放行
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/auth/status", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) || !strings.Contains(rec.Body.String(), `"authenticated":false`) {
		t.Fatalf("auth/status 响应异常 (%d): %s", rec.Code, rec.Body.String())
	}

	// 2. 未登录访问受保护接口与 /ws/v1、/mcp 均应返回 401
	for _, target := range []string{"/dbstudio/api/v1/connections", "/dbstudio/ws/v1", "/dbstudio/mcp"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest(http.MethodGet, target, nil))
		if r.Code != http.StatusUnauthorized {
			t.Fatalf("未登录访问 %s 期望 401，实际 %d", target, r.Code)
		}
	}

	// 3. 登录签发 Cookie（Path 必须精确适配 /dbstudio/）
	loginBody := bytes.NewBufferString(`{"password":"admin-pass-2026"}`)
	loginReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/login", loginBody)
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("登录失败 (%d): %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != auth.CookieName || cookies[0].Path != "/dbstudio/" || !cookies[0].HttpOnly {
		t.Fatalf("登录 Cookie 属性异常: %+v", cookies)
	}

	// 4. 携带 Cookie 访问业务接口应返回 200
	connReq := httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/connections", nil)
	connReq.AddCookie(cookies[0])
	connRec := httptest.NewRecorder()
	h.ServeHTTP(connRec, connReq)
	if connRec.Code != http.StatusOK {
		t.Fatalf("携带 Cookie 访问 /connections 期望 200，实际 %d: %s", connRec.Code, connRec.Body.String())
	}

	// 5. 签发 Bearer Token 并通过 Authorization 访问 Streamable HTTP /mcp
	tokReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/api-token", bytes.NewBufferString(`{"ttl_days":7}`))
	tokReq.Header.Set("Content-Type", "application/json")
	tokReq.AddCookie(cookies[0])
	tokRec := httptest.NewRecorder()
	h.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("签发 Bearer Token 失败 (%d): %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokResp)
	if tokResp.Token == "" {
		t.Fatalf("未返回有效 Token: %s", tokRec.Body.String())
	}

	mcpReq := httptest.NewRequest(http.MethodPost, "/dbstudio/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Authorization", "Bearer "+tokResp.Token)
	mcpRec := httptest.NewRecorder()
	h.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK || !strings.Contains(mcpRec.Body.String(), `"id":1`) {
		t.Fatalf("携带 Bearer Token 访问 /mcp 失败 (%d): %s", mcpRec.Code, mcpRec.Body.String())
	}

	// 6. 验证全站安全响应头
	if connRec.Header().Get("X-Content-Type-Options") != "nosniff" || connRec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("缺少基础安全响应头: %+v", connRec.Header())
	}

	// 7. 验证多账号隔离、私有连接归属、普通成员禁读本地 SQLite、磁盘空间接口与 CSWSH 拦截
	createUserReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/users", bytes.NewBufferString(`{"username":"bob","display_name":"Bob","password":"bob-pass","role":"member"}`))
	createUserReq.Header.Set("Content-Type", "application/json")
	createUserReq.AddCookie(cookies[0])
	createUserRec := httptest.NewRecorder()
	h.ServeHTTP(createUserRec, createUserReq)
	if createUserRec.Code != http.StatusOK {
		t.Fatalf("管理员创建成员失败 (%d): %s", createUserRec.Code, createUserRec.Body.String())
	}

	// 成员登录
	bobLoginReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/auth/login", bytes.NewBufferString(`{"username":"bob","password":"bob-pass"}`))
	bobLoginReq.Header.Set("Content-Type", "application/json")
	bobLoginRec := httptest.NewRecorder()
	h.ServeHTTP(bobLoginRec, bobLoginReq)
	if bobLoginRec.Code != http.StatusOK || len(bobLoginRec.Result().Cookies()) == 0 {
		t.Fatalf("成员登录失败 (%d): %s", bobLoginRec.Code, bobLoginRec.Body.String())
	}
	bobCookie := bobLoginRec.Result().Cookies()[0]

	// 成员不能访问管理员接口（用户列表、MCP 信息）
	for _, adminPath := range []string{"/dbstudio/api/v1/auth/users", "/dbstudio/api/v1/mcp/info"} {
		req := httptest.NewRequest(http.MethodGet, adminPath, nil)
		req.AddCookie(bobCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("普通成员访问 %s 期望 403，实际 %d", adminPath, rec.Code)
		}
	}

	// 成员允许新建个人私有连接（即使传 shared 也自动降为 private）
	bobConnReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/connections", bytes.NewBufferString(`{"name":"bob-pg","driver":"postgres","host":"10.0.0.9","port":5432,"visibility":"shared"}`))
	bobConnReq.Header.Set("Content-Type", "application/json")
	bobConnReq.AddCookie(bobCookie)
	bobConnRec := httptest.NewRecorder()
	h.ServeHTTP(bobConnRec, bobConnReq)
	if bobConnRec.Code != http.StatusOK || !strings.Contains(bobConnRec.Body.String(), `"visibility":"private"`) {
		t.Fatalf("普通成员创建私有连接异常 (%d): %s", bobConnRec.Code, bobConnRec.Body.String())
	}

	// 成员禁止连接服务端本地 SQLite 文件路径
	badSQLiteReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/connections", bytes.NewBufferString(`{"name":"steal","driver":"sqlite","file_path":"/tmp/test.db"}`))
	badSQLiteReq.Header.Set("Content-Type", "application/json")
	badSQLiteReq.AddCookie(bobCookie)
	badSQLiteRec := httptest.NewRecorder()
	h.ServeHTTP(badSQLiteRec, badSQLiteReq)
	if badSQLiteRec.Code != http.StatusForbidden {
		t.Fatalf("普通成员尝试连接本地 SQLite 文件期望 403，实际 %d: %s", badSQLiteRec.Code, badSQLiteRec.Body.String())
	}

	// 服务端磁盘空间探测接口（普通成员脱敏路径）
	diskReq := httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/system/storage", nil)
	diskReq.AddCookie(bobCookie)
	diskRec := httptest.NewRecorder()
	h.ServeHTTP(diskRec, diskReq)
	if diskRec.Code != http.StatusOK || !strings.Contains(diskRec.Body.String(), `"free_bytes"`) {
		t.Fatalf("磁盘空间接口响应异常 (%d): %s", diskRec.Code, diskRec.Body.String())
	}

	// CSWSH 跨站 WebSocket 劫持必须被拦截返回 403
	evilWSReq := httptest.NewRequest(http.MethodGet, "/dbstudio/ws/v1", nil)
	evilWSReq.Host = "dbstudio.example.com:8443"
	evilWSReq.Header.Set("Origin", "https://evil.example.com")
	evilWSReq.AddCookie(bobCookie)
	evilWSRec := httptest.NewRecorder()
	h.ServeHTTP(evilWSRec, evilWSReq)
	if evilWSRec.Code != http.StatusForbidden {
		t.Fatalf("跨站 Origin WebSocket 请求期望 403，实际 %d", evilWSRec.Code)
	}

	// 8. 验证 MultipartReader 纯流式上传接口正常落盘
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "sample.csv")
	if err != nil {
		t.Fatalf("构造 multipart 失败: %v", err)
	}
	_, _ = fw.Write([]byte("id,name\n1,alice\n2,bob\n"))
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/pipeline/upload", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.AddCookie(cookies[0])
	upRec := httptest.NewRecorder()
	h.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK || !strings.Contains(upRec.Body.String(), `"upload_id":"up-`) {
		t.Fatalf("纯流式上传失败 (%d): %s", upRec.Code, upRec.Body.String())
	}

	// 9. 验证 HTTP /mcp 多账号严格隔离：普通成员 Bob 持 Cookie 调 /mcp 绝不能看到管理员的私有连接或私密 ER 图
	adminPrivConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:          "admin-secret-pg",
		Driver:        core.DialectPostgres,
		Host:          "10.1.1.1",
		Port:          5432,
		OwnerUserID:   auth.BuiltinAdminID,
		OwnerUsername: "admin",
		Visibility:    "private",
	})
	if err != nil {
		t.Fatalf("保存管理员私有连接失败: %v", err)
	}
	adminPrivER, err := store.SaveERDiagram(t.Context(), storage.SavedERDiagram{
		SavedERDiagramSummary: storage.SavedERDiagramSummary{
			Name:          "管理员核心机密架构图",
			ConnID:        adminPrivConn.ConnID,
			ConnName:      adminPrivConn.Name,
			OwnerUserID:   auth.BuiltinAdminID,
			OwnerUsername: "admin",
		},
		PayloadJSON: `{"version":1,"nodes":[],"edges":[]}`,
	})
	if err != nil {
		t.Fatalf("保存管理员 ER 图失败: %v", err)
	}

	// Bob 通过 /mcp 调 list_connections，结果必须包含自己的 bob-pg 且绝不包含 admin-secret-pg
	bobMCPConnReq := httptest.NewRequest(http.MethodPost, "/dbstudio/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"list_connections"}}`))
	bobMCPConnReq.Header.Set("Content-Type", "application/json")
	bobMCPConnReq.AddCookie(bobCookie)
	bobMCPConnRec := httptest.NewRecorder()
	h.ServeHTTP(bobMCPConnRec, bobMCPConnReq)
	if bobMCPConnRec.Code != http.StatusOK || !strings.Contains(bobMCPConnRec.Body.String(), "bob-pg") || strings.Contains(bobMCPConnRec.Body.String(), "admin-secret-pg") {
		t.Fatalf("HTTP /mcp 连接列表多账号隔离失败 (%d): %s", bobMCPConnRec.Code, bobMCPConnRec.Body.String())
	}

	// Bob 通过 /mcp 调 list_er_diagrams / get_er_diagram 必须无法看到或读取管理员私密 ER 图
	bobMCPERReq := httptest.NewRequest(http.MethodPost, "/dbstudio/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"get_er_diagram","arguments":{"diagram_id":"`+adminPrivER.ID+`"}}}`))
	bobMCPERReq.Header.Set("Content-Type", "application/json")
	bobMCPERReq.AddCookie(bobCookie)
	bobMCPERRec := httptest.NewRecorder()
	h.ServeHTTP(bobMCPERRec, bobMCPERReq)
	if !strings.Contains(bobMCPERRec.Body.String(), `"isError":true`) {
		t.Fatalf("普通成员通过 /mcp 访问管理员私有连接 ER 图必须被拦截: %s", bobMCPERRec.Body.String())
	}

	// 10. 防凭据外带回归：普通成员 Bob 借管理员共享连接调 POST /api/v1/connections/test 篡改 host 必须返回 403
	sharedPG, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:          "team-shared-pg",
		Driver:        core.DialectPostgres,
		Host:          "10.20.30.40",
		Port:          5432,
		Username:      "pg",
		Password:      "SharedSecret!",
		Visibility:    "shared",
		OwnerUserID:   auth.BuiltinAdminID,
		OwnerUsername: "admin",
	})
	if err != nil {
		t.Fatalf("保存共享连接失败: %v", err)
	}
	hijackBody, _ := json.Marshal(map[string]any{
		"conn_id": sharedPG.ConnID,
		"name":    "team-shared-pg",
		"driver":  "postgres",
		"host":    "attacker.evil.local",
		"port":    5432,
	})
	hijackReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/connections/test", bytes.NewReader(hijackBody))
	hijackReq.Header.Set("Content-Type", "application/json")
	hijackReq.AddCookie(bobCookie)
	hijackRec := httptest.NewRecorder()
	h.ServeHTTP(hijackRec, hijackReq)
	if hijackRec.Code != http.StatusForbidden {
		t.Fatalf("普通成员借共享连接改 host 测试必须返回 403，实际 %d: %s", hijackRec.Code, hijackRec.Body.String())
	}

	// 11. 验证无状态 /api/v1/schema/er/render 与 /api/v1/schema/er/layout 及 /api/v1/mcp/info(skill_markdown)
	renderBody := `{"name":"test-er","format":"svg","theme":"light","include_legend":true,"payload":{"version":1,"nodes":[{"id":"t1","position":{"x":40,"y":40},"accentColor":"blue","entity":{"id":"t1","table":"t1","is_draft":true,"columns":[{"name":"id","data_type":"bigint","nullable":false,"is_primary_key":true,"is_foreign_key":false}]}}],"edges":[],"options":{"showComments":true,"hideIsolated":false,"notation":"crowsfoot"}}}`
	renderReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/schema/er/render", bytes.NewBufferString(renderBody))
	renderReq.Header.Set("Content-Type", "application/json")
	renderReq.AddCookie(cookies[0])
	renderRec := httptest.NewRecorder()
	h.ServeHTTP(renderRec, renderReq)
	if renderRec.Code != http.StatusOK || !strings.Contains(renderRec.Body.String(), "<svg") || !strings.Contains(renderRec.Body.String(), "#f8fafc") {
		t.Fatalf("无状态 /api/v1/schema/er/render 失败 (%d): %s", renderRec.Code, renderRec.Body.String())
	}

	layoutBody := `{"mode":"auto","payload":{"version":1,"nodes":[{"id":"t1","position":{"x":0,"y":0},"entity":{"id":"t1","table":"t1","columns":[{"name":"id","data_type":"int","nullable":false,"is_primary_key":true,"is_foreign_key":false}]}}],"edges":[],"options":{"showComments":true,"hideIsolated":false}}}`
	layoutReq := httptest.NewRequest(http.MethodPost, "/dbstudio/api/v1/schema/er/layout", bytes.NewBufferString(layoutBody))
	layoutReq.Header.Set("Content-Type", "application/json")
	layoutReq.AddCookie(cookies[0])
	layoutRec := httptest.NewRecorder()
	h.ServeHTTP(layoutRec, layoutReq)
	if layoutRec.Code != http.StatusOK || !strings.Contains(layoutRec.Body.String(), `"diagnostics"`) {
		t.Fatalf("无状态 /api/v1/schema/er/layout 失败 (%d): %s", layoutRec.Code, layoutRec.Body.String())
	}

	mcpInfoReq := httptest.NewRequest(http.MethodGet, "/dbstudio/api/v1/mcp/info", nil)
	mcpInfoReq.AddCookie(cookies[0])
	mcpInfoRec := httptest.NewRecorder()
	h.ServeHTTP(mcpInfoRec, mcpInfoReq)
	if mcpInfoRec.Code != http.StatusOK || !strings.Contains(mcpInfoRec.Body.String(), "dbstudio-mcp") {
		t.Fatalf("/api/v1/mcp/info 应返回内嵌 skill_markdown (%d): %s", mcpInfoRec.Code, mcpInfoRec.Body.String())
	}
}

func TestPolicyTokensAndRemoteMCPProxy(t *testing.T) {
	dataDir := t.TempDir()
	store, err := storage.Open(dataDir, nil)
	if err != nil {
		t.Fatalf("打开临时配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, 30*time.Second)
	defer sessions.CloseAll(t.Context())

	authSvc, err := auth.NewService(store, auth.Config{
		EnvPassword: "AdminStrongPassword!",
		FailDelay:   -1,
	})
	if err != nil {
		t.Fatalf("初始化鉴权服务失败: %v", err)
	}

	// 初始 EnableMCPHTTP=false，验证可通过 PUT /api/v1/mcp/settings 热开启
	srv := NewServer(ServerConfig{
		Store:         store,
		Drivers:       drivers,
		Sessions:      sessions,
		Auth:          authSvc,
		EnableMCPHTTP: false,
		MCPAllowWrite: false,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 准备 3 个 SQLite 连接（放入独立于 dataDir 的业务临时目录）：dev（可读写）、prod（只读+脱敏）、secret（禁止访问）
	bizDir := t.TempDir()
	devDB := bizDir + "/dev.db"
	prodDB := bizDir + "/prod.db"
	secDB := bizDir + "/secret.db"

	devConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "dev-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: devDB,
		EnvTag:   "dev",
	})
	if err != nil {
		t.Fatalf("保存 dev 连接失败: %v", err)
	}
	prodConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "prod-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: prodDB,
		EnvTag:   "prod",
		ReadOnly: true, // 连接级只读硬锁
	})
	if err != nil {
		t.Fatalf("保存 prod 连接失败: %v", err)
	}
	secConn, err := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "secret-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: secDB,
	})
	if err != nil {
		t.Fatalf("保存 secret 连接失败: %v", err)
	}

	// 先往 prod 库写入一行含手机号与密码的真实测试数据
	prodSess, err := sessions.Open(t.Context(), session.OpenOptions{ConnID: prodConn.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("打开 prod 会话失败: %v", err)
	}
	_ = sessions.WithConn(t.Context(), prodSess.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		_, _ = c.ExecPlain(t.Context(), `CREATE TABLE sys_user (id INTEGER PRIMARY KEY, phone TEXT, password_hash TEXT)`)
		_, _ = c.ExecPlain(t.Context(), `INSERT INTO sys_user VALUES (1, '13812345678', 'scrypt$secret')`)
		return nil
	})
	sessions.Close(t.Context(), prodSess.SessionID)

	// 管理员登录
	loginReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/login", strings.NewReader(`{"password":"AdminStrongPassword!"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginResp, err := http.DefaultClient.Do(loginReq)
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("管理员登录失败: %v", err)
	}
	cookies := loginResp.Cookies()
	_ = loginResp.Body.Close()

	// 热开启 HTTP /mcp
	toggleReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/mcp/settings", strings.NewReader(`{"http_enabled":true}`))
	toggleReq.Header.Set("Content-Type", "application/json")
	toggleReq.AddCookie(cookies[0])
	toggleResp, err := http.DefaultClient.Do(toggleReq)
	if err != nil || toggleResp.StatusCode != http.StatusOK {
		t.Fatalf("热开启 HTTP /mcp 失败: %v", err)
	}
	_ = toggleResp.Body.Close()

	// 签发分级权限 API 令牌：mcp_only + dev(read_write) + prod(read_only + mask_sensitive) + secret(默认 denied)
	tokenReqBody, _ := json.Marshal(map[string]any{
		"name":     "ai-agent-tiered",
		"ttl_days": 30,
		"policy": map[string]any{
			"scope_mode":     "mcp_only",
			"default_access": "denied",
			"allow_er_write": true,
			"conn_policies": map[string]any{
				devConn.ConnID:  map[string]any{"level": "read_write", "mask_sensitive": false},
				prodConn.ConnID: map[string]any{"level": "read_only", "mask_sensitive": true},
			},
		},
	})
	issueReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/tokens", bytes.NewReader(tokenReqBody))
	issueReq.Header.Set("Content-Type", "application/json")
	issueReq.AddCookie(cookies[0])
	issueResp, err := http.DefaultClient.Do(issueReq)
	if err != nil || issueResp.StatusCode != http.StatusOK {
		t.Fatalf("签发分级令牌失败: %v", err)
	}
	var issued struct {
		Token  string                 `json:"token"`
		Record storage.APITokenRecord `json:"record"`
	}
	_ = json.NewDecoder(issueResp.Body).Decode(&issued)
	_ = issueResp.Body.Close()
	if !strings.HasPrefix(issued.Token, auth.APITokenPrefix) {
		t.Fatalf("期望令牌前缀 %s，实际 %s", auth.APITokenPrefix, issued.Token)
	}

	// 1. 验证 mcp_only 网关硬隔离：持此令牌访问普通 REST /api/v1/connections 必须被 403 拦截
	restBypassReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/connections", nil)
	restBypassReq.Header.Set("Authorization", "Bearer "+issued.Token)
	restBypassResp, err := http.DefaultClient.Do(restBypassReq)
	if err != nil || restBypassResp.StatusCode != http.StatusForbidden {
		t.Fatalf("mcp_only 令牌访问 REST API 必须返回 403，实际 %v", restBypassResp)
	}
	_ = restBypassResp.Body.Close()

	// 2. 通过 ServeRemoteProxy 桥接测试全链路（不传 /mcp 后缀验证自动归一化）
	rpcLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_connections"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"execute_sql","arguments":{"conn_id":"` + devConn.ConnID + `","sql":"CREATE TABLE t_dev(id INT); INSERT INTO t_dev VALUES (42);"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"execute_sql","arguments":{"conn_id":"` + prodConn.ConnID + `","sql":"DELETE FROM sys_user"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"run_readonly_sql","arguments":{"conn_id":"` + prodConn.ConnID + `","sql":"SELECT phone, password_hash FROM sys_user"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_tables","arguments":{"conn_id":"` + secConn.ConnID + `"}}}`,
	}, "\n") + "\n"

	var proxyOut bytes.Buffer
	if err := mcp.ServeRemoteProxy(t.Context(), strings.NewReader(rpcLines), &proxyOut, mcp.RemoteProxyOptions{
		RemoteURL:   ts.URL,
		BearerToken: issued.Token,
	}); err != nil {
		t.Fatalf("ServeRemoteProxy 执行失败: %v", err)
	}

	outLines := strings.Split(strings.TrimSpace(proxyOut.String()), "\n")
	if len(outLines) != 6 {
		t.Fatalf("期望 6 条代理响应，实际 %d: %s", len(outLines), proxyOut.String())
	}
	// id=1 tools/list 应包含 execute_sql（因为 dev 有 read_write），但不包含 save_connection（allow_conn_manage=false）
	if !strings.Contains(outLines[0], `"execute_sql"`) || strings.Contains(outLines[0], `"save_connection"`) {
		t.Fatalf("动态 tools/list 裁剪不符合预期: %s", outLines[0])
	}
	// id=2 list_connections 只能看到 dev 和 prod，绝不能看到 secret
	if !strings.Contains(outLines[1], devConn.ConnID) || !strings.Contains(outLines[1], prodConn.ConnID) || strings.Contains(outLines[1], secConn.ConnID) {
		t.Fatalf("list_connections 连接级白名单过滤异常: %s", outLines[1])
	}
	// id=3 dev 库允许写操作（即便全局 MCPAllowWrite=false！）
	if strings.Contains(outLines[2], `"isError":true`) || !strings.Contains(outLines[2], `\"executed_count\": 2`) {
		t.Fatalf("dev 连接写 SQL 应放行成功，实际: %s", outLines[2])
	}
	// id=4 prod 库写操作必须被拒绝
	if !strings.Contains(outLines[3], `"isError":true`) {
		t.Fatalf("prod 只读连接写 SQL 必须被拦截: %s", outLines[3])
	}
	// id=5 prod 库查询结果必须自动脱敏手机号与密码列
	if strings.Contains(outLines[4], "13812345678") || strings.Contains(outLines[4], "scrypt$secret") || !strings.Contains(outLines[4], "[REDACTED]") {
		t.Fatalf("prod 连接查询结果未按策略强制脱敏: %s", outLines[4])
	}
	// id=6 未授权 secret 连接必须被拒绝
	if !strings.Contains(outLines[5], `"isError":true`) {
		t.Fatalf("denied 连接访问必须被拦截: %s", outLines[5])
	}

	// 3. 吊销令牌后再次调用必须立即 401
	revReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/tokens/"+issued.Record.ID+"/revoke", nil)
	revReq.AddCookie(cookies[0])
	revResp, err := http.DefaultClient.Do(revReq)
	if err != nil || revResp.StatusCode != http.StatusOK {
		t.Fatalf("吊销令牌失败: %v", err)
	}
	_ = revResp.Body.Close()

	var afterRevoke bytes.Buffer
	_ = mcp.ServeRemoteProxy(t.Context(), strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"ping"}`+"\n"), &afterRevoke, mcp.RemoteProxyOptions{
		RemoteURL:   ts.URL,
		BearerToken: issued.Token,
	})
	if !strings.Contains(afterRevoke.String(), "401") {
		t.Fatalf("吊销后令牌应立即返回 401 错误，实际: %s", afterRevoke.String())
	}
}
