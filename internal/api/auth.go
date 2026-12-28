package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/mcp"
	"github.com/herubber/dbstudio/internal/storage"
)

type ctxKeyHTTPRequest struct{}

// AuthStatusHTTPResponse 鉴权状态响应
type AuthStatusHTTPResponse struct {
	Body auth.Status
}

// AuthLoginHTTPRequest 登录请求（单密码模式可省略 username；多账号模式需传 username + password）
type AuthLoginHTTPRequest struct {
	Body struct {
		Username string `json:"username,omitempty" doc:"登录用户名（单密码模式下可留空）"`
		Password string `json:"password" doc:"访问密码"`
	}
}

// AuthLoginHTTPResponse 登录响应（同时下发 HttpOnly Cookie）
type AuthLoginHTTPResponse struct {
	SetCookie http.Cookie `header:"Set-Cookie"`
	Body      struct {
		Authenticated bool            `json:"authenticated"`
		ExpiresAtMs   int64           `json:"expires_at_ms"`
		User          *auth.Principal `json:"user,omitempty"`
	}
}

// AuthLogoutHTTPResponse 退出登录响应（清除 Cookie）
type AuthLogoutHTTPResponse struct {
	SetCookie http.Cookie `header:"Set-Cookie"`
	Body      struct {
		OK bool `json:"ok"`
	}
}

// AuthUpdatePasswordHTTPRequest 修改当前登录用户密码（或首次开启单密码保护）
type AuthUpdatePasswordHTTPRequest struct {
	Body struct {
		CurrentPassword string `json:"current_password,omitempty" doc:"当前密码（首次开启时可留空）"`
		NewPassword     string `json:"new_password" doc:"新密码（至少 4 位）"`
	}
}

// AuthDisablePasswordHTTPRequest 关闭 Web 端单密码验证请求
type AuthDisablePasswordHTTPRequest struct {
	Body struct {
		CurrentPassword string `json:"current_password" doc:"当前访问密码"`
	}
}

// AuthIssueTokenHTTPRequest 签发远程 CLI / MCP Bearer Token 请求
type AuthIssueTokenHTTPRequest struct {
	Body struct {
		TTLDays int `json:"ttl_days,omitempty" doc:"令牌有效天数（默认 30 天，最大 365 天）"`
	}
}

// AuthIssueTokenHTTPResponse 签发 Bearer Token 响应
type AuthIssueTokenHTTPResponse struct {
	Body struct {
		Token       string `json:"token"`
		ExpiresAtMs int64  `json:"expires_at_ms"`
	}
}

// AuthUsersListResponse 管理员查询用户列表响应
type AuthUsersListResponse struct {
	Body struct {
		Users        []storage.UserRecord `json:"users" nullable:"false"`
		BuiltinAdmin string               `json:"builtin_admin"`
		ManagedByEnv bool                 `json:"managed_by_env"`
	}
}

// AuthCreateUserHTTPRequest 管理员创建用户请求
type AuthCreateUserHTTPRequest struct {
	Body auth.CreateUserInput
}

// AuthUserHTTPResponse 单个用户记录响应
type AuthUserHTTPResponse struct {
	Body storage.UserRecord
}

// AuthUserIDPath 用户 ID 路径参数
type AuthUserIDPath struct {
	UserID string `path:"user_id"`
}

// AuthUpdateUserHTTPRequest 管理员更新用户请求
type AuthUpdateUserHTTPRequest struct {
	UserID string `path:"user_id"`
	Body   auth.UpdateUserInput
}

// AuthAuditsHTTPRequest 查询登录审计与锁定列表参数
type AuthAuditsHTTPRequest struct {
	Limit int `query:"limit" default:"80"`
}

// AuthAuditsHTTPResponse 登录审计日志与活跃防爆破锁定条目响应
type AuthAuditsHTTPResponse struct {
	Body struct {
		Audits   []storage.AuthAuditEntry `json:"audits" nullable:"false"`
		Lockouts []auth.LockoutEntry      `json:"lockouts" nullable:"false"`
	}
}

// AuthUnlockHTTPRequest 管理员解除防爆破锁定请求
type AuthUnlockHTTPRequest struct {
	Body struct {
		Key string `json:"key,omitempty" doc:"要解除的锁定键（如 ip:1.2.3.4 或 user:admin；留空解除全部）"`
	}
}

// MCPInfoHTTPResponse MCP 接入配置引导信息响应
type MCPInfoHTTPResponse struct {
	Body struct {
		ExecutablePath string `json:"executable_path" doc:"当前 dbstudio 二进制绝对路径"`
		DataDir        string `json:"data_dir" doc:"当前本地加密配置库目录"`
		HTTPEnabled    bool   `json:"http_enabled" doc:"当前 serve 实例是否启用了 Streamable HTTP /mcp"`
		HTTPEndpoint   string `json:"http_endpoint" doc:"相对站点根的 MCP HTTP 端点路径"`
		AllowWrite     bool   `json:"allow_write" doc:"当前 HTTP MCP 是否放行数据库写工具（execute_sql/save_connection）"`
		AllowERWrite   bool   `json:"allow_er_write" doc:"当前 HTTP MCP 是否放行 ER 图本地画布建模写工具"`
		AuthEnabled    bool   `json:"auth_enabled" doc:"是否已启用访问认证"`
		SkillMarkdown  string `json:"skill_markdown" doc:"内嵌权威 DBStudio MCP SKILL.md 全文（供外部 Agent 一键复制或安装）"`
	}
}

// withAuth 统一安全响应头、可信身份上下文注入与认证拦截中间件（位于 wrapBasePath 内层，自动适配反代子路径）
func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 全站基础安全响应头（防 MIME 嗅探、防点击劫持、防敏感 Referrer 泄露）
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")

		ctx := context.WithValue(r.Context(), ctxKeyHTTPRequest{}, r)
		r = r.WithContext(ctx)

		p := r.URL.Path
		isProtectedArea := strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ws/") || p == "/mcp" || strings.HasPrefix(p, "/mcp/")
		if !isProtectedArea {
			next.ServeHTTP(w, r)
			return
		}

		// 始终放行的健康检查与登录控制接口
		if isAuthPublicPath(r.Method, p) {
			next.ServeHTTP(w, r)
			return
		}

		authEnabled := s.auth != nil && s.auth.IsEnabled(ctx)
		if !authEnabled {
			// 安全护栏：未启用认证时，/mcp HTTP 端点仅允许本机环回访问，避免公网裸奔
			if (p == "/mcp" || strings.HasPrefix(p, "/mcp/")) && !s.isLoopbackRequest(r) {
				writeJSONUnauthorized(w, http.StatusForbidden, "FORBIDDEN", "远程访问 /mcp 端点请先启用访问认证，并在请求头携带 Authorization: Bearer <token>")
				return
			}
			localPrincipal := auth.Principal{
				UserID:      auth.BuiltinAdminID,
				Username:    "local",
				DisplayName: "本地管理员",
				Role:        storage.RoleAdmin,
			}
			if s.auth != nil {
				localPrincipal.Username = s.auth.AdminUsername()
			}
			r = r.WithContext(auth.WithPrincipal(ctx, localPrincipal))
			next.ServeHTTP(w, r)
			return
		}

		token := auth.ExtractTokenFromRequest(r)
		principal, ok := s.auth.Authenticate(ctx, token)
		if !ok {
			writeJSONUnauthorized(w, http.StatusUnauthorized, string(core.CodeUnauthorized), "当前会话未登录或已过期，请重新验证身份")
			return
		}
		r = r.WithContext(auth.WithPrincipal(ctx, principal))
		next.ServeHTTP(w, r)
	})
}

func isAuthPublicPath(method, p string) bool {
	if method == http.MethodGet && (p == "/api/v1/health" || p == "/api/v1/auth/status") {
		return true
	}
	if method == http.MethodPost && (p == "/api/v1/auth/login" || p == "/api/v1/auth/logout") {
		return true
	}
	return false
}

func (s *Server) isLoopbackRequest(r *http.Request) bool {
	ipStr := s.clientIP(r)
	ip := net.ParseIP(ipStr)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) clientIP(r *http.Request) string {
	if s.auth != nil {
		return s.auth.ExtractClientIP(r)
	}
	return auth.ExtractClientIP(r)
}

func principalFromContext(ctx context.Context) auth.Principal {
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		return p
	}
	return auth.LocalAdminPrincipal("admin")
}

func (s *Server) erAccessContext(ctx context.Context) storage.ERDiagramAccessContext {
	actor := principalFromContext(ctx)
	authOn := s.auth != nil && s.auth.IsEnabled(ctx)
	return storage.ERDiagramAccessContext{
		UserID:     actor.UserID,
		Username:   actor.Username,
		IsAdmin:    actor.IsAdmin(),
		IncludeAll: !authOn,
	}
}

func requireAdmin(ctx context.Context) (auth.Principal, error) {
	p := principalFromContext(ctx)
	if !p.IsAdmin() {
		return p, mapHumaError(core.NewError(core.CodeForbidden, "该操作仅限管理员执行", nil))
	}
	return p, nil
}

func writeJSONUnauthorized(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "urn:dbstudio:error:" + code,
		"title":  code,
		"status": status,
		"detail": detail,
	})
}

func httpRequestFromContext(ctx context.Context) *http.Request {
	if r, ok := ctx.Value(ctxKeyHTTPRequest{}).(*http.Request); ok {
		return r
	}
	return nil
}

func (s *Server) buildAuthCookie(r *http.Request, value string, expires time.Time, maxAge int) http.Cookie {
	cookiePath := "/"
	if base := resolveEffectiveBasePath(s.cfg.BasePath, r); base != "" {
		cookiePath = base + "/"
	}
	secure := false
	if r != nil {
		if r.TLS != nil {
			secure = true
		} else if proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); strings.HasPrefix(proto, "https") {
			secure = true
		}
	}
	return http.Cookie{
		Name:     auth.CookieName,
		Value:    value,
		Path:     cookiePath,
		Expires:  expires,
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	}
}

func (s *Server) registerAuthRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-status",
		Method:      http.MethodGet,
		Path:        "/api/v1/auth/status",
		Summary:     "查询当前认证模式（关闭/单密码/多账号）与已登录用户身份",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, _ *struct{}) (*AuthStatusHTTPResponse, error) {
		if s.auth == nil {
			return &AuthStatusHTTPResponse{Body: auth.Status{
				Enabled:       false,
				Authenticated: true,
				Mode:          "disabled",
			}}, nil
		}
		tok := auth.ExtractTokenFromRequest(httpRequestFromContext(ctx))
		return &AuthStatusHTTPResponse{Body: s.auth.Status(ctx, tok)}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-login",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/login",
		Summary:     "统一登录（兼容单密码省略用户名与多账号登录，带四维防爆破保护）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthLoginHTTPRequest) (*AuthLoginHTTPResponse, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		r := httpRequestFromContext(ctx)
		ip := s.clientIP(r)
		tok, exp, user, err := s.auth.LoginWithUser(ctx, ip, input.Body.Username, input.Body.Password)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AuthLoginHTTPResponse{
			SetCookie: s.buildAuthCookie(r, tok, exp, int(time.Until(exp).Seconds())),
		}
		resp.Body.Authenticated = true
		resp.Body.ExpiresAtMs = exp.UnixMilli()
		resp.Body.User = &user
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-logout",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/logout",
		Summary:     "退出登录并清除浏览器会话 Cookie",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, _ *struct{}) (*AuthLogoutHTTPResponse, error) {
		r := httpRequestFromContext(ctx)
		resp := &AuthLogoutHTTPResponse{
			SetCookie: s.buildAuthCookie(r, "", time.Unix(0, 0), -1),
		}
		resp.Body.OK = true
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-update-password",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/password",
		Summary:     "修改当前账号登录密码或首次开启单密码保护",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthUpdatePasswordHTTPRequest) (*AuthLoginHTTPResponse, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		r := httpRequestFromContext(ctx)
		actor := principalFromContext(ctx)
		tok, exp, err := s.auth.ChangeOwnPassword(ctx, actor, s.clientIP(r), input.Body.CurrentPassword, input.Body.NewPassword)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AuthLoginHTTPResponse{
			SetCookie: s.buildAuthCookie(r, tok, exp, int(time.Until(exp).Seconds())),
		}
		resp.Body.Authenticated = true
		resp.Body.ExpiresAtMs = exp.UnixMilli()
		resp.Body.User = &actor
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-disable-password",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/disable",
		Summary:     "关闭 Web 端单密码验证（仅限管理员且无其他启用成员时）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthDisablePasswordHTTPRequest) (*AuthLogoutHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		if err := s.auth.DisablePassword(ctx, input.Body.CurrentPassword); err != nil {
			return nil, mapHumaError(err)
		}
		r := httpRequestFromContext(ctx)
		resp := &AuthLogoutHTTPResponse{
			SetCookie: s.buildAuthCookie(r, "", time.Unix(0, 0), -1),
		}
		resp.Body.OK = true
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-issue-api-token",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/api-token",
		Summary:     "签发用于 CLI 或远程 Streamable HTTP MCP 客户端的 Bearer Token",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthIssueTokenHTTPRequest) (*AuthIssueTokenHTTPResponse, error) {
		actor, err := requireAdmin(ctx)
		if err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		days := input.Body.TTLDays
		if days <= 0 {
			days = 30
		}
		if days > 365 {
			days = 365
		}
		tok, exp, err := s.auth.IssueAPITokenFor(ctx, actor, time.Duration(days)*24*time.Hour)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AuthIssueTokenHTTPResponse{}
		resp.Body.Token = tok
		resp.Body.ExpiresAtMs = exp.UnixMilli()
		return resp, nil
	})

	// ---- 管理员多账号管理与防爆破审计 ----

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-list-users",
		Method:      http.MethodGet,
		Path:        "/api/v1/auth/users",
		Summary:     "列出全部多账号用户（仅管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, _ *struct{}) (*AuthUsersListResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		users, err := s.auth.ListUsers(ctx)
		if err != nil {
			return nil, mapHumaError(err)
		}
		st := s.auth.Status(ctx, "")
		resp := &AuthUsersListResponse{}
		resp.Body.Users = users
		resp.Body.BuiltinAdmin = s.auth.AdminUsername()
		resp.Body.ManagedByEnv = st.ManagedByEnv
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-create-user",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/users",
		Summary:     "创建新的成员或管理员账号（仅管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthCreateUserHTTPRequest) (*AuthUserHTTPResponse, error) {
		actor, err := requireAdmin(ctx)
		if err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		created, err := s.auth.CreateUser(ctx, actor, s.clientIP(httpRequestFromContext(ctx)), input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AuthUserHTTPResponse{Body: created}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-update-user",
		Method:      http.MethodPut,
		Path:        "/api/v1/auth/users/{user_id}",
		Summary:     "更新用户角色、展示名、禁用态或重置密码（仅管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthUpdateUserHTTPRequest) (*AuthUserHTTPResponse, error) {
		actor, err := requireAdmin(ctx)
		if err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		updated, err := s.auth.UpdateUser(ctx, actor, s.clientIP(httpRequestFromContext(ctx)), input.UserID, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AuthUserHTTPResponse{Body: updated}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-delete-user",
		Method:      http.MethodDelete,
		Path:        "/api/v1/auth/users/{user_id}",
		Summary:     "删除指定成员账号（仅管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, req *AuthUserIDPath) (*struct{}, error) {
		actor, err := requireAdmin(ctx)
		if err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		if err := s.auth.DeleteUser(ctx, actor, s.clientIP(httpRequestFromContext(ctx)), req.UserID); err != nil {
			return nil, mapHumaError(err)
		}
		return nil, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-list-audits",
		Method:      http.MethodGet,
		Path:        "/api/v1/auth/audits",
		Summary:     "查询登录安全审计日志与当前防爆破锁定条目（仅管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, req *AuthAuditsHTTPRequest) (*AuthAuditsHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		audits, err := s.auth.ListAudits(ctx, req.Limit)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AuthAuditsHTTPResponse{}
		resp.Body.Audits = audits
		resp.Body.Lockouts = s.auth.ListLockouts()
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-unlock",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/unlock",
		Summary:     "手动解除指定 IP/账号（或全部）的防爆破锁定（仅管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthUnlockHTTPRequest) (*struct{}, error) {
		actor, err := requireAdmin(ctx)
		if err != nil {
			return nil, err
		}
		if s.auth != nil {
			s.auth.UnlockKey(ctx, actor, s.clientIP(httpRequestFromContext(ctx)), input.Body.Key)
		}
		return nil, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "mcp-info",
		Method:      http.MethodGet,
		Path:        "/api/v1/mcp/info",
		Summary:     "获取 DBStudio 内置 MCP Server 接入配置元信息（仅管理员）",
		Tags:        []string{"mcp"},
	}, func(ctx context.Context, _ *struct{}) (*MCPInfoHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		exe, _ := os.Executable()
		if exe == "" {
			exe = "dbstudio"
		}
		dataDir := ""
		if s.store != nil {
			dataDir = s.store.DataDir()
		}
		base := resolveEffectiveBasePath(s.cfg.BasePath, httpRequestFromContext(ctx))
		resp := &MCPInfoHTTPResponse{}
		resp.Body.ExecutablePath = exe
		resp.Body.DataDir = dataDir
		resp.Body.HTTPEnabled = s.mcpSrv != nil
		resp.Body.HTTPEndpoint = base + "/mcp"
		resp.Body.AllowWrite = s.mcpSrv != nil && s.mcpSrv.AllowWrite()
		resp.Body.AllowERWrite = s.mcpSrv != nil && s.mcpSrv.AllowERWrite()
		resp.Body.AuthEnabled = s.auth != nil && s.auth.IsEnabled(ctx)
		resp.Body.SkillMarkdown = mcp.SkillMarkdown()
		return resp, nil
	})
}
