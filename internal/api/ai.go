package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

type AIProvidersListResponse struct {
	Body struct {
		Providers []storage.AIProviderProfile `json:"providers" nullable:"false"`
	}
}

type SaveAIProviderHTTPRequest struct {
	Body storage.AIProviderProfile
}

type AIProviderHTTPResponse struct {
	Body storage.AIProviderProfile
}

type AIProviderIDPath struct {
	ProviderID string `path:"provider_id"`
}

type AIProviderTestHTTPResponse struct {
	Body ai.ProviderTestResult
}

type AIChatHTTPRequest struct {
	Body ai.ChatAgentRequest
}

type AIChatHTTPResponse struct {
	Body ai.ChatAgentResponse
}

type AINL2SQLHTTPRequest struct {
	Body ai.NL2SQLRequest
}

type AIOptimizePlanHTTPRequest struct {
	Body ai.OptimizePlanRequest
}

type AIConvertObjectHTTPRequest struct {
	Body ai.ConvertObjectRequest
}

type AIAssistSQLHTTPRequest struct {
	Body ai.AssistSQLRequest
}

type AIParseConnectionHTTPRequest struct {
	Body ai.ParseConnectionRequest
}

type AIParseConnectionHTTPResponse struct {
	Body ai.ParseConnectionResponse
}

type AgyCLIStatusHTTPRequest struct {
	BinPath string `query:"bin_path" doc:"可选自定义 agy 可执行文件绝对路径"`
}

type AgyCLIStatusHTTPResponse struct {
	Body ai.AgyCLIStatus
}

func (s *Server) registerAIRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-providers-list",
		Method:      http.MethodGet,
		Path:        "/api/v1/ai/providers",
		Summary:     "列出已配置的 AI 模型供应商（脱敏，不含明文 API Key）",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, _ *struct{}) (*AIProvidersListResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		list, err := s.ai.ListProviders(ctx)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &AIProvidersListResponse{}
		resp.Body.Providers = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-providers-save",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/providers",
		Summary:     "新增或更新 AI 供应商配置（API Key 经 AES-256-GCM 加密落盘）",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *SaveAIProviderHTTPRequest) (*AIProviderHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		saved, err := s.ai.SaveProvider(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIProviderHTTPResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-providers-delete",
		Method:      http.MethodDelete,
		Path:        "/api/v1/ai/providers/{provider_id}",
		Summary:     "删除 AI 供应商配置（仅管理员）",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, req *AIProviderIDPath) (*struct{}, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		if err := s.ai.DeleteProvider(ctx, req.ProviderID); err != nil {
			return nil, mapHumaError(err)
		}
		return nil, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-providers-test",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/providers/test",
		Summary:     "测试 AI 模型供应商 Base URL / Key / 模型连通性（仅管理员）",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *SaveAIProviderHTTPRequest) (*AIProviderTestHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		return &AIProviderTestHTTPResponse{Body: s.ai.TestProvider(ctx, input.Body)}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-chat",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/chat",
		Summary:     "多轮 AI 数据库对话与受控只读 Function Calling 工具闭环",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AIChatHTTPRequest) (*AIChatHTTPResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		rep, err := s.ai.Chat(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIChatHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-nl2sql",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/nl2sql",
		Summary:     "自然语言生成目标方言精准 SQL",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AINL2SQLHTTPRequest) (*AIChatHTTPResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		rep, err := s.ai.GenerateSQL(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIChatHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-optimize-plan",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/optimize-plan",
		Summary:     "基于执行计划报告生成 AI 索引与 SQL 改写优化方案",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AIOptimizePlanHTTPRequest) (*AIChatHTTPResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		rep, err := s.ai.OptimizePlan(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIChatHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-convert-object",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/convert-object",
		Summary:     "异构存储过程 / 函数 / 触发器 / 视图 AI 跨方言转换",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AIConvertObjectHTTPRequest) (*AIChatHTTPResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		rep, err := s.ai.ConvertObject(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIChatHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-assist-sql",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/assist",
		Summary:     "SQL 释义 / 报错自动修复 / FIM 光标续写补全",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AIAssistSQLHTTPRequest) (*AIChatHTTPResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		rep, err := s.ai.AssistSQL(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIChatHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-parse-connection",
		Method:      http.MethodPost,
		Path:        "/api/v1/ai/parse-connection",
		Summary:     "智能解析 JDBC/DSN 连接串或自然语言描述，输出结构化连接草稿",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AIParseConnectionHTTPRequest) (*AIParseConnectionHTTPResponse, error) {
		if s.ai == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "AI 网关未初始化", nil))
		}
		rep, err := s.ai.ParseConnection(ctx, input.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AIParseConnectionHTTPResponse{Body: *rep}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "ai-agy-status",
		Method:      http.MethodGet,
		Path:        "/api/v1/ai/agy/status",
		Summary:     "探测服务端宿主机 Antigravity CLI (agy) 安装与版本状态（仅管理员）",
		Tags:        []string{"ai"},
	}, func(ctx context.Context, input *AgyCLIStatusHTTPRequest) (*AgyCLIStatusHTTPResponse, error) {
		if _, err := requireAdmin(ctx); err != nil {
			return nil, err
		}
		return &AgyCLIStatusHTTPResponse{Body: ai.CheckAgyCLI(ctx, input.BinPath)}, nil
	})
}
