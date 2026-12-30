package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
)

type CreateMCPGrantRequestHTTPInput struct {
	Body auth.CreateGrantRequestInput
}

type CreateMCPGrantRequestHTTPResponse struct {
	Body struct {
		RequestID        string   `json:"request_id" doc:"12 位高熵审批短码（grt_xxxxxxxxxxxx）"`
		Intent           string   `json:"intent" enum:"new,upgrade,renew" doc:"归一化后的申请意图（携带未吊销现令牌时自动为 upgrade）"`
		UpgradeBound     bool     `json:"upgrade_bound" doc:"是否已安全绑定请求头携带的现有未吊销 dbs_pat_（true 时人类登录可一键原地扩容/续期，客户端免更换 Token）"`
		ApproveURL       string   `json:"approve_url" doc:"发给人类管理员点击的极短 Web 审批链接（总长 < 70 字符，登录后自动预填勾选）"`
		ExpiresAtMs      int64    `json:"expires_at_ms" doc:"过期时间戳（毫秒）"`
		ExpiresInSeconds int64    `json:"expires_in_seconds" doc:"剩余有效秒数（默认 1800 秒即 30 分钟，可请求 300..3600 秒）"`
		RiskFlags        []string `json:"risk_flags" nullable:"false" doc:"命中的高危风险标记（非空时管理员须在审批页逐项手动确认）"`
		Warnings         []string `json:"warnings,omitempty" doc:"被自动忽略或钳制的字段告警"`
		Instructions     string   `json:"instructions" doc:"面向 Agent 的下一步操作提示"`
	}
}

type MCPGrantIDPath struct {
	RequestID string `path:"request_id" doc:"待审批申请单 ID（grt_xxxxxxxxxxxx）"`
}

type GetMCPGrantRequestHTTPResponse struct {
	Body auth.GrantRequestRecord
}

type DeleteMCPGrantRequestHTTPResponse struct {
	Body struct {
		Deleted   bool   `json:"deleted"`
		RequestID string `json:"request_id"`
	}
}

// registerMCPGrantRoutes 注册 AI Agent 短链权限申请与人类登录后审批确认端点（纯内存有界池，零 SQLite I/O）
func (s *Server) registerMCPGrantRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "mcp-create-grant-request",
		Method:      http.MethodPost,
		Path:        "/api/v1/mcp/grant-requests",
		Summary:     "外部 AI Agent 提交最小权限 JSON 申请单，换取 <70 字符极短 Web 审批链接（跟随 HTTP /mcp 开关，零数据库查询防连接名枚举）",
		Tags:        []string{"mcp"},
	}, func(ctx context.Context, input *CreateMCPGrantRequestHTTPInput) (*CreateMCPGrantRequestHTTPResponse, error) {
		if !s.isMCPHTTPEnabled(ctx) {
			return nil, huma.Error404NotFound("MCP HTTP 端点未启用")
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		r := httpRequestFromContext(ctx)
		// 若调用方在 Authorization 头携带了现有未吊销的 dbs_pat_，服务端安全绑定 TargetTokenID 支持同归属人原地扩容/续期
		rawBearer := ""
		if r != nil {
			if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
				rawBearer = strings.TrimSpace(authz[7:])
			}
		}
		rec, err := s.auth.CreateGrantRequestWithToken(ctx, s.clientIP(r), rawBearer, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}

		approveURL := s.buildGrantApproveURL(r, rec.RequestID)
		resp := &CreateMCPGrantRequestHTTPResponse{}
		resp.Body.RequestID = rec.RequestID
		resp.Body.Intent = rec.Intent
		resp.Body.UpgradeBound = rec.TargetTokenID != ""
		resp.Body.ApproveURL = approveURL
		resp.Body.ExpiresAtMs = rec.ExpiresAtMs
		resp.Body.ExpiresInSeconds = rec.ExpiresInSeconds
		resp.Body.RiskFlags = rec.RiskFlags
		resp.Body.Warnings = rec.Warnings
		if rec.TargetTokenID != "" {
			resp.Body.Instructions = "已识别到您当前使用的现有 dbs_pat_ 令牌。请将 approve_url 发送给原令牌归属人在浏览器打开并登录确认：点击「原地更新现有令牌」后新权限立即热生效，客户端无需更换令牌配置。"
		} else {
			resp.Body.Instructions = "请直接将 approve_url 发送给用户在浏览器打开并登录确认。管理员审阅无误点击「确认签发」后，将得到一次性 dbs_pat_ 令牌与已填好令牌的 MCP 配置；严禁向用户索要 DBStudio 登录密码。"
		}
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "mcp-get-grant-request",
		Method:      http.MethodGet,
		Path:        "/api/v1/mcp/grant-requests/{request_id}",
		Summary:     "读取指定待审批 AI 权限申请单详情（仅限已登录人类浏览器会话，拒绝一切 API 令牌调用）",
		Tags:        []string{"mcp"},
	}, func(ctx context.Context, req *MCPGrantIDPath) (*GetMCPGrantRequestHTTPResponse, error) {
		if !s.isMCPHTTPEnabled(ctx) {
			return nil, huma.Error404NotFound("MCP HTTP 端点未启用")
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		rec, err := s.auth.GetGrantRequestWithContext(ctx, principalFromContext(ctx), req.RequestID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		rec.ApproveURL = s.buildGrantApproveURL(httpRequestFromContext(ctx), rec.RequestID)
		return &GetMCPGrantRequestHTTPResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "mcp-delete-grant-request",
		Method:      http.MethodDelete,
		Path:        "/api/v1/mcp/grant-requests/{request_id}",
		Summary:     "拒绝并立即销毁指定的 AI 权限申请单（仅限已登录人类浏览器会话）",
		Tags:        []string{"mcp"},
	}, func(ctx context.Context, req *MCPGrantIDPath) (*DeleteMCPGrantRequestHTTPResponse, error) {
		if !s.isMCPHTTPEnabled(ctx) {
			return nil, huma.Error404NotFound("MCP HTTP 端点未启用")
		}
		if s.auth == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "鉴权服务未初始化", nil))
		}
		if err := s.auth.DeleteGrantRequest(ctx, principalFromContext(ctx), s.clientIP(httpRequestFromContext(ctx)), req.RequestID); err != nil {
			return nil, mapHumaError(err)
		}
		resp := &DeleteMCPGrantRequestHTTPResponse{}
		resp.Body.Deleted = true
		resp.Body.RequestID = strings.TrimSpace(req.RequestID)
		return resp, nil
	})
}

// buildGrantApproveURL 复用同源可信 Host + BasePath 推导机制拼装短链，彻底免疫 Host Header Injection
func (s *Server) buildGrantApproveURL(r *http.Request, requestID string) string {
	opts := s.resolvePublicGuideOptions(r)
	baseRoot := strings.TrimSuffix(opts.MCPEndpointURL, "/mcp")
	if baseRoot == "" {
		return "/?grant=" + requestID
	}
	return baseRoot + "/?grant=" + requestID
}
