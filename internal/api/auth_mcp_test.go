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
}
