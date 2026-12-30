package api

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/mcp"
)

// registerPublicMCPDiscoveryRoutes 注册免 Token 公共 MCP 接入引导与 Skill 自发现端点。
// 这些路径不在 /api/*、/ws/*、/mcp* 保护区下，天然经过 wrapBasePath 适配反代子路径，
// 并严格跟随 HTTP /mcp 开关状态热联动（关闭时统一返回 404，零指纹隐身，100% 零 SQLite I/O）。
func (s *Server) registerPublicMCPDiscoveryRoutes() {
	s.mux.HandleFunc("GET /mcphow", s.handleMCPGuide)
	s.mux.HandleFunc("GET /mcphow/", s.handleMCPGuide)
	s.mux.HandleFunc("GET /llms.txt", s.handleMCPGuide)

	s.mux.HandleFunc("GET /SKILL.md", s.handleMCPSkill)
	s.mux.HandleFunc("GET /skill", s.handleMCPSkill)
	s.mux.HandleFunc("GET /skill/", s.handleMCPSkill)
	s.mux.HandleFunc("GET /skill.md", s.handleMCPSkill)
}

// handleMCPGuide 输出当前实例的免认证 MCP 快速对接指南（同时符合 llms.txt 规范）。
// 使用 text/plain; charset=utf-8 确保在全站 nosniff 下浏览器直接页内预览不触发下载，Agent 零损耗直读。
func (s *Server) handleMCPGuide(w http.ResponseWriter, r *http.Request) {
	if !s.isMCPHTTPEnabled(r.Context()) {
		http.NotFound(w, r)
		return
	}
	opts := s.resolvePublicGuideOptions(r)
	body := mcp.RenderPublicGuideMarkdown(opts)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

// handleMCPSkill 原样输出单二进制内嵌的权威 SKILL.md（保留首行 YAML frontmatter 与尾部 SHA-256 指纹），
// 支持 curl -fsSLO 原名落盘且与 dbstudio mcp install-skill 升级指纹校验完全一致。
func (s *Server) handleMCPSkill(w http.ResponseWriter, r *http.Request) {
	if !s.isMCPHTTPEnabled(r.Context()) {
		http.NotFound(w, r)
		return
	}
	body := mcp.SkillMarkdown()

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `inline; filename="SKILL.md"`)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
}

// isTrustedProxyRequest 判断当前 HTTP 请求直连来源是否属于可信反代（仅可信反代才允许采信 X-Forwarded-* 头）
func (s *Server) isTrustedProxyRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if s.auth != nil {
		return s.auth.IsTrustedProxyAddr(r.RemoteAddr)
	}
	return auth.IsLoopbackRemoteAddr(r.RemoteAddr)
}

// resolveTrustedBasePath 仅基于服务端配置 BasePath 或可信反代的 X-Forwarded-Prefix 推导路径前缀
func (s *Server) resolveTrustedBasePath(r *http.Request) string {
	if s.cfg.BasePath != "" {
		return s.cfg.BasePath
	}
	if !s.isTrustedProxyRequest(r) {
		return ""
	}
	return resolveEffectiveBasePath("", r)
}

// resolvePublicGuideOptions 基于反代信任链与严格 Host 白名单推导公共引导页的端点 URL。
// 若 Host 非法（防 Host Header Injection 导致向 Agent 代码块注入 Shell 命令），自动回退纯相对路径。
func (s *Server) resolvePublicGuideOptions(r *http.Request) mcp.PublicGuideOptions {
	base := s.resolveTrustedBasePath(r)
	relMCP := base + "/mcp"
	relSkill := base + "/SKILL.md"
	relGrant := base + "/api/v1/mcp/grant-requests"
	relManualGrant := base + "/?open=mcp-grant"
	if base == "" {
		relManualGrant = "/?open=mcp-grant"
	}

	if r == nil {
		return mcp.PublicGuideOptions{
			MCPEndpointURL:  relMCP,
			SkillURL:        relSkill,
			GrantRequestURL: relGrant,
			ManualGrantURL:  relManualGrant,
		}
	}

	trusted := s.isTrustedProxyRequest(r)

	// 1. 协议推导：仅可信反代采信 X-Forwarded-Proto
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if trusted {
		if rawProto := firstForwardedToken(r.Header.Get("X-Forwarded-Proto")); rawProto != "" {
			switch strings.ToLower(rawProto) {
			case "http", "https":
				scheme = strings.ToLower(rawProto)
			}
		}
	}

	// 2. Host 推导：仅可信反代优先采信 X-Forwarded-Host，否则取 r.Host，并经过严格语法白名单校验
	rawHost := strings.TrimSpace(r.Host)
	if trusted {
		if xfHost := firstForwardedToken(r.Header.Get("X-Forwarded-Host")); xfHost != "" {
			rawHost = xfHost
		}
	}
	cleanHost, isIPOrLocalhost, ok := validatePublicHost(rawHost)
	if !ok {
		return mcp.PublicGuideOptions{
			MCPEndpointURL:  relMCP,
			SkillURL:        relSkill,
			GrantRequestURL: relGrant,
			ManualGrantURL:  relManualGrant,
		}
	}

	origin := scheme + "://" + cleanHost
	return mcp.PublicGuideOptions{
		MCPEndpointURL:        origin + relMCP,
		SkillURL:              origin + relSkill,
		GrantRequestURL:       origin + relGrant,
		ManualGrantURL:        origin + relManualGrant,
		IsSelfSignedCandidate: scheme == "https" && isIPOrLocalhost,
	}
}

func firstForwardedToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.IndexByte(raw, ','); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}

// validatePublicHost 严格校验 Host（支持域名、IPv4、[IPv6] 与可选端口），
// 彻底拦截空格、换行、引号、反引号、路径符与 Shell 元字符。
func validatePublicHost(raw string) (clean string, isIPOrLocalhost bool, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 255 {
		return "", false, false
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == ':' || c == '[' || c == ']' {
			continue
		}
		return "", false, false
	}

	hostPart := raw
	if strings.HasPrefix(raw, "[") {
		// IPv6 字面量：[::1] 或 [::1]:8520
		if strings.HasSuffix(raw, "]") {
			hostPart = raw[1 : len(raw)-1]
		} else {
			h, p, err := net.SplitHostPort(raw)
			if err != nil || !isValidPort(p) {
				return "", false, false
			}
			hostPart = h
		}
		addr, err := netip.ParseAddr(hostPart)
		if err != nil || !addr.Is6() {
			return "", false, false
		}
		return raw, true, true
	}

	// IPv4 或域名，最多出现一个冒号用于端口分隔
	if strings.Count(raw, ":") == 1 {
		h, p, err := net.SplitHostPort(raw)
		if err != nil || !isValidPort(p) {
			return "", false, false
		}
		hostPart = h
	} else if strings.Contains(raw, ":") {
		return "", false, false
	}

	if addr, err := netip.ParseAddr(hostPart); err == nil {
		return raw, addr.Is4(), addr.Is4()
	}

	if !isValidHostname(hostPart) {
		return "", false, false
	}
	lower := strings.ToLower(hostPart)
	return raw, lower == "localhost" || strings.HasSuffix(lower, ".localhost"), true
}

func isValidPort(p string) bool {
	if p == "" || len(p) > 5 {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func isValidHostname(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, lb := range labels {
		if lb == "" || len(lb) > 63 || strings.HasPrefix(lb, "-") || strings.HasSuffix(lb, "-") {
			return false
		}
		for i := 0; i < len(lb); i++ {
			c := lb[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

// writeMCPAuthRequired 对已启用的 /mcp 端点输出未授权响应，同时在 RFC 8288 Link 头与 JSON detail 中指路 /mcphow，
// 且严禁附加 WWW-Authenticate 头（避免误触发严格 MCP 客户端的 OAuth 2.1 弹窗流程）。
func (s *Server) writeMCPAuthRequired(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	base := s.resolveTrustedBasePath(r)
	guidePath := base + "/mcphow"
	grantPath := base + "/api/v1/mcp/grant-requests"
	w.Header().Set("Link", "<"+guidePath+">; rel=\"help\"")
	writeJSONUnauthorized(w, status, code, msg+"；请先阅读 "+guidePath+"，或调用 POST "+grantPath+" 预填最小权限申请单换取短审批链接交由用户在 Web 登录确认签发")
}

// attachIndexDiscoveryLinks 当 HTTP /mcp 启用时，在 Web 首页响应中附加标准 Link 头，
// 使仅获得首页 URL 的外部 Agent 也能零猜测发现 /mcphow 与 /SKILL.md。
func (s *Server) attachIndexDiscoveryLinks(w http.ResponseWriter, r *http.Request) {
	if !s.isMCPHTTPEnabled(r.Context()) {
		return
	}
	base := s.resolveTrustedBasePath(r)
	w.Header().Add("Link", "<"+base+"/mcphow>; rel=\"help\", <"+base+"/SKILL.md>; rel=\"describedby\"")
}
