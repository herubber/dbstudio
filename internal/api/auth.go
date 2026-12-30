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

// MCPSettingsUpdateHTTPRequest 管理员动态热更新 HTTP MCP 挂载开关与默认策略请求
type MCPSettingsUpdateHTTPRequest struct {
	Body struct {
		HTTPEnabled  *bool `json:"http_enabled,omitempty" doc:"是否开启 Streamable HTTP /mcp 服务端点（热生效，无需重启）"`
		AllowWrite   *bool `json:"allow_write,omitempty" doc:"未携带分级策略令牌时的默认数据库写开关（建议保持 false，改用分级权限令牌授权）"`
		AllowERWrite *bool `json:"allow_er_write,omitempty" doc:"未携带分级策略令牌时的默认 ER 图画布建模开关"`
	}
}

// AuthCreatePolicyTokenHTTPRequest 创建持久化分级权限 API / MCP 令牌请求
type AuthCreatePolicyTokenHTTPRequest struct {
	Body auth.CreatePolicyTokenInput
}

// AuthUpdatePolicyTokenHTTPRequest 原地扩容/续期已有未吊销 API 令牌请求体
type AuthUpdatePolicyTokenHTTPRequest struct {
	TokenID string `path:"token_id" doc:"目标 API 令牌 ID"`
	Body    auth.UpdatePolicyTokenInput
}

// AuthCreatePolicyTokenHTTPResponse 创建分级权限令牌响应（明文 Token 仅返回一次）
type AuthCreatePolicyTokenHTTPResponse struct {
	Body struct {
		Token  string                 `json:"token" doc:"一次性明文令牌（dbs_pat_...，请立即复制妥善保存）"`
		Record storage.APITokenRecord `json:"record" doc:"已持久化的令牌元数据与分级策略"`
	}
}

// AuthPolicyTokensListHTTPResponse 持久化 API / MCP 令牌列表响应
type AuthPolicyTokensListHTTPResponse struct {
	Body struct {
		Tokens []storage.APITokenRecord `json:"tokens" nullable:"false"`
	}
}

// AuthPolicyTokenHTTPResponse 单条持久化 API 令牌响应
type AuthPolicyTokenHTTPResponse struct {
	Body storage.APITokenRecord
}

// AuthTokenIDPath 令牌 ID 路径参数
type AuthTokenIDPath struct {
	TokenID string `path:"token_id"`
}

// MCPAuditListRequest MCP 操作审计日志查询参数
type MCPAuditListRequest struct {
	TokenID   string `query:"token_id" doc:"按令牌 ID 过滤"`
	ToolName  string `query:"tool_name" doc:"按工具名过滤"`
	ConnID    string `query:"conn_id" doc:"按连接 ID 过滤"`
	Status    string `query:"status" enum:",ok,error,denied" doc:"按调用状态过滤"`
	RiskLevel string `query:"risk_level" enum:",read,workspace,write,destructive,denied" doc:"按风险级别过滤"`
	Query     string `query:"q" doc:"关键字检索（工具名/令牌名/对象/SQL指纹/错误码）"`
	Limit     int    `query:"limit" default:"100" doc:"返回条数上限（默认 100，最大 300）"`
}

// MCPAuditListResponse MCP 操作审计日志列表响应
type MCPAuditListResponse struct {
	Body struct {
		Audits []storage.MCPAuditRecord `json:"audits" nullable:"false"`
	}
}

// MCPInfoHTTPResponse MCP 接入配置引导信息响应
type MCPInfoHTTPResponse struct {
	Body struct {
		ExecutablePath string `json:"executable_path" doc:"当前 dbstudio 二进制绝对路径"`
		DataDir        string `json:"data_dir" doc:"当前本地加密配置库目录"`
		HTTPEnabled    bool   `json:"http_enabled" doc:"当前 serve 实例是否启用了 Streamable HTTP /mcp"`
		HTTPEndpoint   string `json:"http_endpoint" doc:"相对站点根的 MCP HTTP 端点路径"`
		GuideEndpoint  string `json:"guide_endpoint" doc:"相对站点根的免登录 MCP 对接指南路径（开启 /mcp 时可读）"`
		SkillEndpoint  string `json:"skill_endpoint" doc:"相对站点根的免登录权威 SKILL.md 路径（开启 /mcp 时可读）"`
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
		isMCPPath := p == "/mcp" || strings.HasPrefix(p, "/mcp/")
		// HTTP /mcp 关闭时提前返回 404，避免在 withAuth 层提前暴露 401/403 指纹，与公开引导页关闭态一致
		if isMCPPath && !s.isMCPHTTPEnabled(ctx) {
			http.NotFound(w, r)
			return
		}
		// 高熵短期导出下载票据端点（GET/HEAD /mcp/downloads/dl_...）：
		// 严格限定在 /mcp/ 边界内并跟随 HTTP /mcp 开关；以 256-bit 短期限次票据鉴权，
		// 响应头强制 attachment + CSP sandbox 防同源 XSS，使原生 HTTP MCP 与浏览器均可无痛下载大导出包。
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(p, "/mcp/downloads/") {
			next.ServeHTTP(w, r)
			return
		}
		// 短链权限申请单路由严格跟随 HTTP /mcp 开关启停：
		// - 关闭时统一返回 404 零指纹隐身；
		// - 开启时 POST /api/v1/mcp/grant-requests 允许匿名或携带旧/只读 dbs_pat_ 直接发起申请（8KB 硬限防 OOM），
		//   GET/DELETE 仍走下方人类浏览器会话严格鉴权并拒绝一切 dbs_pat_。
		if p == "/api/v1/mcp/grant-requests" || strings.HasPrefix(p, "/api/v1/mcp/grant-requests/") {
			if !s.isMCPHTTPEnabled(ctx) {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodPost && p == "/api/v1/mcp/grant-requests" {
				r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
				next.ServeHTTP(w, r)
				return
			}
		}
		isProtectedArea := strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ws/") || isMCPPath
		if !isProtectedArea {
			next.ServeHTTP(w, r)
			return
		}

		// 始终放行的健康检查与登录控制接口
		if isAuthPublicPath(r.Method, p) {
			next.ServeHTTP(w, r)
			return
		}

		rawToken := auth.ExtractTokenFromRequest(r)
		hasPolicyToken := strings.HasPrefix(strings.TrimSpace(rawToken), auth.APITokenPrefix)
		authEnabled := s.auth != nil && s.auth.IsEnabled(ctx)

		var (
			principal auth.Principal
			ok        bool
		)
		if hasPolicyToken {
			// 显式携带 dbs_pat_ 策略令牌：无论是否开启 Web 密码，一律按令牌哈希、吊销态与降权策略严格鉴权
			if s.auth == nil {
				writeJSONUnauthorized(w, http.StatusUnauthorized, string(core.CodeUnauthorized), "鉴权服务未初始化")
				return
			}
			principal, ok = s.auth.AuthenticateWithIP(ctx, rawToken, s.clientIP(r))
			if !ok {
				if isMCPPath {
					s.writeMCPAuthRequired(w, r, http.StatusUnauthorized, string(core.CodeUnauthorized), "API 令牌无效、已过期或已被吊销")
				} else {
					writeJSONUnauthorized(w, http.StatusUnauthorized, string(core.CodeUnauthorized), "API 令牌无效、已过期或已被吊销")
				}
				return
			}
		} else if !authEnabled {
			// 安全护栏：未启用认证且未带策略令牌时，/mcp HTTP 端点仅允许本机环回访问，避免公网裸奔
			if isMCPPath && !s.isLoopbackRequest(r) {
				s.writeMCPAuthRequired(w, r, http.StatusForbidden, "FORBIDDEN", "远程访问 /mcp 端点请先启用访问认证或携带分级 API 令牌 Authorization: Bearer dbs_pat_...")
				return
			}
			principal = auth.Principal{
				UserID:      auth.BuiltinAdminID,
				Username:    "local",
				DisplayName: "本地管理员",
				Role:        storage.RoleAdmin,
			}
			if s.auth != nil {
				principal.Username = s.auth.AdminUsername()
			}
		} else {
			principal, ok = s.auth.AuthenticateWithIP(ctx, rawToken, s.clientIP(r))
			if !ok {
				if isMCPPath {
					s.writeMCPAuthRequired(w, r, http.StatusUnauthorized, string(core.CodeUnauthorized), "访问 /mcp 需携带 Authorization: Bearer dbs_pat_... 分级权限令牌")
				} else {
					writeJSONUnauthorized(w, http.StatusUnauthorized, string(core.CodeUnauthorized), "当前会话未登录或已过期，请重新验证身份")
				}
				return
			}
		}

		// 分级策略令牌网关层硬隔离：
		// 1. 默认 scope_mode == "mcp_only" 时，物理拦截一切非 /mcp 的 REST API 与 WebSocket 旁路；
		// 2. 即使显式设为 "full_api"，亦严禁访问 WS、账号/令牌/MCP 设置、AI 网关、定时任务与调试器，并按路径强制校验原子 Scope。
		if principal.TokenPolicy != nil {
			pol := principal.TokenPolicy.Normalize()
			if pol.ScopeMode == "mcp_only" && !isMCPPath {
				writeJSONUnauthorized(w, http.StatusForbidden, "FORBIDDEN", "该 API 令牌作用域受限为 mcp_only，仅允许访问 /mcp 端点")
				return
			}
			if !isMCPPath {
				if denyReason := enforceFullAPITokenGuard(r.Method, p, principal, pol); denyReason != "" {
					writeJSONUnauthorized(w, http.StatusForbidden, "FORBIDDEN", denyReason)
					return
				}
			}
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
	out := storage.ERDiagramAccessContext{
		UserID:     actor.UserID,
		Username:   actor.Username,
		IsAdmin:    actor.IsAdmin(),
		IncludeAll: !authOn,
	}
	if actor.TokenPolicy != nil {
		out.RestrictConnScope = true
		allowed := make(map[string]struct{})
		if s.store != nil {
			if all, err := s.store.ListConnectionsForUser(ctx, actor.UserID, !authOn); err == nil {
				pol := actor.TokenPolicy.Normalize()
				for _, c := range all {
					if lvl, _ := pol.EffectiveConnAccess(c); lvl != "denied" {
						allowed[c.ConnID] = struct{}{}
					}
				}
			}
		}
		if len(allowed) == 0 {
			allowed["__none__"] = struct{}{}
		}
		out.AllowedConnIDs = allowed
	}
	return out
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

	// ---- 持久化分级权限 API / MCP 令牌管理 ----

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-list-policy-tokens",
		Method:      http.MethodGet,
		Path:        "/api/v1/auth/tokens",
		Summary:     "列出当前可见的持久化分级权限 API/MCP 令牌（管理员看全量，成员看本人）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, _ *struct{}) (*AuthPolicyTokensListHTTPResponse, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		items, err := s.auth.ListPolicyTokens(ctx, principalFromContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AuthPolicyTokensListHTTPResponse{}
		resp.Body.Tokens = items
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-create-policy-token",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/tokens",
		Summary:     "签发按连接分级权限与敏感数据脱敏的持久化 API/MCP 令牌（明文仅返回一次）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthCreatePolicyTokenHTTPRequest) (*AuthCreatePolicyTokenHTTPResponse, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		actor := principalFromContext(ctx)
		plain, rec, err := s.auth.CreatePolicyToken(ctx, actor, s.clientIP(httpRequestFromContext(ctx)), input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AuthCreatePolicyTokenHTTPResponse{}
		resp.Body.Token = plain
		resp.Body.Record = rec
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-update-policy-token",
		Method:      http.MethodPut,
		Path:        "/api/v1/auth/tokens/{token_id}",
		Summary:     "同归属人原地扩容/续期已有未吊销 API/MCP 令牌的权限策略与有效期（客户端免重配立即热生效）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, input *AuthUpdatePolicyTokenHTTPRequest) (*AuthPolicyTokenHTTPResponse, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		actor := principalFromContext(ctx)
		rec, err := s.auth.UpdatePolicyToken(ctx, actor, s.clientIP(httpRequestFromContext(ctx)), input.TokenID, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AuthPolicyTokenHTTPResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-revoke-policy-token",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/tokens/{token_id}/revoke",
		Summary:     "立即吊销指定的持久化 API/MCP 令牌（本人或管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, req *AuthTokenIDPath) (*AuthPolicyTokenHTTPResponse, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		rec, err := s.auth.RevokePolicyToken(ctx, principalFromContext(ctx), s.clientIP(httpRequestFromContext(ctx)), req.TokenID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AuthPolicyTokenHTTPResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auth-delete-policy-token",
		Method:      http.MethodDelete,
		Path:        "/api/v1/auth/tokens/{token_id}",
		Summary:     "删除指定的持久化 API/MCP 令牌记录（本人或管理员）",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, req *AuthTokenIDPath) (*struct{}, error) {
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		if err := s.auth.DeletePolicyToken(ctx, principalFromContext(ctx), s.clientIP(httpRequestFromContext(ctx)), req.TokenID); err != nil {
			return nil, mapHumaError(err)
		}
		return nil, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "mcp-list-audits",
		Method:      http.MethodGet,
		Path:        "/api/v1/mcp/audits",
		Summary:     "查询独立的 MCP 工具操作审计日志（管理员看全量，成员看本人名下令牌）",
		Tags:        []string{"mcp"},
	}, func(ctx context.Context, input *MCPAuditListRequest) (*MCPAuditListResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		actor := principalFromContext(ctx)
		authOn := s.auth != nil && s.auth.IsEnabled(ctx)
		items, err := s.store.ListMCPAudits(ctx, storage.MCPAuditFilter{
			ActorUserID: actor.UserID,
			IncludeAll:  !authOn || actor.IsAdmin(),
			TokenID:     input.TokenID,
			ToolName:    input.ToolName,
			ConnID:      input.ConnID,
			Status:      input.Status,
			RiskLevel:   input.RiskLevel,
			Query:       input.Query,
			Limit:       input.Limit,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &MCPAuditListResponse{}
		resp.Body.Audits = items
		return resp, nil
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
		return s.buildMCPInfoResponse(ctx), nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "mcp-update-settings",
		Method:      http.MethodPut,
		Path:        "/api/v1/mcp/settings",
		Summary:     "动态热开启/关闭 Streamable HTTP /mcp 端点及默认安全策略（仅管理员，无需重启）",
		Tags:        []string{"mcp"},
	}, func(ctx context.Context, input *MCPSettingsUpdateHTTPRequest) (*MCPInfoHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		boolStr := func(v bool) string {
			if v {
				return "true"
			}
			return "false"
		}
		if input.Body.HTTPEnabled != nil {
			if err := s.store.SetSetting(ctx, settingMCPHTTPEnabled, boolStr(*input.Body.HTTPEnabled)); err != nil {
				return nil, mapHumaError(err)
			}
			s.setMCPHTTPEnabledCache(*input.Body.HTTPEnabled)
		}
		if input.Body.AllowWrite != nil {
			if err := s.store.SetSetting(ctx, settingMCPAllowWrite, boolStr(*input.Body.AllowWrite)); err != nil {
				return nil, mapHumaError(err)
			}
		}
		if input.Body.AllowERWrite != nil {
			if err := s.store.SetSetting(ctx, settingMCPAllowER, boolStr(*input.Body.AllowERWrite)); err != nil {
				return nil, mapHumaError(err)
			}
		}
		return s.buildMCPInfoResponse(ctx), nil
	})
}

func (s *Server) buildMCPInfoResponse(ctx context.Context) *MCPInfoHTTPResponse {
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
	resp.Body.HTTPEnabled = s.isMCPHTTPEnabled(ctx)
	resp.Body.HTTPEndpoint = base + "/mcp"
	resp.Body.GuideEndpoint = base + "/mcphow"
	resp.Body.SkillEndpoint = base + "/SKILL.md"
	resp.Body.AllowWrite = s.isMCPAllowWrite(ctx)
	resp.Body.AllowERWrite = s.isMCPAllowERWrite(ctx)
	resp.Body.AuthEnabled = s.auth != nil && s.auth.IsEnabled(ctx)
	resp.Body.SkillMarkdown = mcp.SkillMarkdown()
	return resp
}

// enforceFullAPITokenGuard 对显式设置为 full_api 的策略令牌施加网关级硬禁区与原子 Scope 兜底校验，
// 防止通过 REST/WS 旁路绕过细粒度权限、盗刷 AI 网关、植入 Cron 定时任务或自我提权。
func enforceFullAPITokenGuard(method, p string, principal auth.Principal, pol storage.APITokenPolicy) string {
	// 1. 绝对硬禁区：任何 API 令牌一律不得访问
	if strings.HasPrefix(p, "/ws/") ||
		strings.HasPrefix(p, "/api/v1/auth/") ||
		strings.HasPrefix(p, "/api/v1/mcp/") ||
		strings.HasPrefix(p, "/api/v1/ai/") ||
		strings.HasPrefix(p, "/api/v1/tasks") ||
		strings.HasPrefix(p, "/api/v1/debug/") {
		return "禁止使用 API 令牌访问账号、令牌签发、MCP 设置、AI 网关、定时任务、调试器或 WebSocket 接口"
	}

	// 2. REST 写与敏感动作按原子 Scope 强约束
	isWriteMethod := method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions

	if strings.HasPrefix(p, "/api/v1/connections") {
		if p == "/api/v1/connections/test" {
			if !pol.HasAnyScope(storage.ScopeDBRead, storage.ScopeAdminConnections) {
				return "当前 API 令牌缺少 db:read 或 admin:connections 权限"
			}
			return ""
		}
		if isWriteMethod {
			if !principal.IsAdmin() || !pol.HasScope(storage.ScopeAdminConnections) {
				return "修改或删除数据库连接配置需要管理员签发的 admin:connections Scope"
			}
		}
		return ""
	}

	if p == "/api/v1/dba/activity/terminate" {
		if !pol.HasScope(storage.ScopeDBAControl) {
			return "终止数据库活跃会话需要 dba:control Scope"
		}
		return ""
	}

	if strings.HasPrefix(p, "/api/v1/pipeline/") {
		if p == "/api/v1/pipeline/backup" || p == "/api/v1/pipeline/backup/inspect" || p == "/api/v1/pipeline/export" {
			if !pol.HasScope(storage.ScopeOpsBackup) {
				return "执行备份、预检或导出操作需要 ops:backup Scope"
			}
			return ""
		}
		if !pol.HasScope(storage.ScopeOpsSync) {
			return "执行恢复、传输、复制或导入操作需要 ops:sync Scope"
		}
		return ""
	}

	if strings.HasPrefix(p, "/api/v1/compare/") && isWriteMethod {
		if strings.HasSuffix(p, "/apply") || strings.Contains(p, "/apply-") {
			if strings.HasPrefix(p, "/api/v1/compare/schema") {
				if !pol.HasScope(storage.ScopeSchemaMigrate) {
					return "应用结构比对同步需要 schema:migrate Scope"
				}
				return ""
			}
			if !pol.HasScope(storage.ScopeOpsSync) {
				return "应用数据比对同步或补丁重放需要 ops:sync Scope"
			}
			return ""
		}
		return ""
	}

	if strings.HasPrefix(p, "/api/v1/schema/") && isWriteMethod {
		if strings.Contains(p, "/er/") {
			if strings.Contains(p, "apply-ddl") {
				if !pol.HasScope(storage.ScopeSchemaMigrate) {
					return "将 ER 草稿表落库转正需要 schema:migrate Scope"
				}
				return ""
			}
			if !pol.HasScope(storage.ScopeWorkspaceWrite) {
				return "创建或修改本地 ER 图与场景用例需要 workspace:write Scope"
			}
			return ""
		}
		if strings.Contains(p, "apply") || strings.Contains(p, "execute") || strings.Contains(p, "drop") || strings.Contains(p, "truncate") || strings.Contains(p, "rename") || strings.Contains(p, "create") {
			if !pol.HasScope(storage.ScopeSchemaMigrate) {
				return "执行数据库结构变更需要 schema:migrate Scope"
			}
			return ""
		}
		return ""
	}

	if strings.HasPrefix(p, "/api/v1/snippets") && isWriteMethod {
		if !pol.HasScope(storage.ScopeWorkspaceWrite) {
			return "维护 SQL 代码片段收藏夹需要 workspace:write Scope"
		}
		return ""
	}

	if strings.HasPrefix(p, "/api/v1/sessions/") && isWriteMethod {
		if strings.Contains(p, "/routines/compile") {
			if !pol.HasScope(storage.ScopeSchemaMigrate) {
				return "编译存储过程/函数需要 schema:migrate Scope"
			}
			return ""
		}
		if strings.Contains(p, "/routines/execute") || strings.Contains(p, "/edit/") {
			if !pol.HasScope(storage.ScopeDBWrite) {
				return "执行存储过程或数据网格写入需要 db:write Scope"
			}
			return ""
		}
	}

	if strings.HasPrefix(p, "/api/v1/query/") && isWriteMethod && !strings.HasSuffix(p, "/diagnose") && !strings.HasSuffix(p, "/explain") {
		if !pol.HasScope(storage.ScopeDBWrite) {
			return "通过 REST 执行自由 SQL 需要 db:write Scope"
		}
	}

	return ""
}
