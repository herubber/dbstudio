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
