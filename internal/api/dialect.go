package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

type GetDialectKnowledgeRequest struct {
	Dialect     core.DialectId `path:"dialect" doc:"数据库方言标识（47 种之一）"`
	Version     string         `query:"version" doc:"可选：当前连接实例的原始版本号，用于评估函数兼容与版本置灰"`
	IfNoneMatch string         `header:"If-None-Match"`
}

type GetDialectKnowledgeResponse struct {
	ETag         string `header:"ETag"`
	CacheControl string `header:"Cache-Control"`
	Status       int
	Body         dialect.EvaluatedDialectPack
}

func (s *Server) registerDialectRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getDialectKnowledge",
		Method:      http.MethodGet,
		Path:        "/api/v1/dialects/{dialect}/knowledge",
		Summary:     "获取指定方言的全量离线知识包（关键字/数据类型/函数文档/示例/避坑/模板/版本兼容评估）",
		Tags:        []string{"Dialect"},
	}, func(_ context.Context, req *GetDialectKnowledgeRequest) (*GetDialectKnowledgeResponse, error) {
		if !req.Dialect.IsValid() {
			return nil, mapHumaError(core.NewError(core.CodeBadRequest, "不支持的方言标识: "+string(req.Dialect), nil))
		}
		pack := dialect.EvaluatePackForVersion(req.Dialect, req.Version)
		resp := &GetDialectKnowledgeResponse{
			ETag:         pack.ETag,
			CacheControl: "public, max-age=3600",
			Status:       http.StatusOK,
			Body:         pack,
		}
		return resp, nil
	})
}
