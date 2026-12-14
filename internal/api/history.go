package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

type ListHistoryRequest struct {
	Keyword string `query:"q" doc:"按 SQL 文本、连接名或库名过滤"`
	Limit   int    `query:"limit" default:"100"`
}

type ListHistoryResponse struct {
	Body struct {
		Items []storage.SQLHistoryEntry `json:"items" nullable:"false"`
	}
}

type ClearHistoryResponse struct {
	Body struct {
		Cleared bool `json:"cleared"`
	}
}

type ListSnippetsRequest struct {
	Keyword string `query:"q" doc:"按标题、分组或 SQL 内容过滤"`
}

type ListSnippetsResponse struct {
	Body struct {
		Items []storage.SQLSnippet `json:"items" nullable:"false"`
	}
}

type SaveSnippetRequest struct {
	Body storage.SQLSnippet
}

type SaveSnippetResponse struct {
	Body storage.SQLSnippet
}

type SnippetIDPath struct {
	SnippetID string `path:"snippet_id"`
}

type DeleteSnippetResponse struct {
	Body struct {
		Deleted bool `json:"deleted"`
	}
}

func (s *Server) registerHistoryRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listSQLHistory",
		Method:      http.MethodGet,
		Path:        "/api/v1/history",
		Summary:     "查询近期 SQL 执行历史记录",
		Tags:        []string{"History"},
	}, func(ctx context.Context, req *ListHistoryRequest) (*ListHistoryResponse, error) {
		resp := &ListHistoryResponse{}
		if s.store == nil {
			resp.Body.Items = []storage.SQLHistoryEntry{}
			return resp, nil
		}
		items, err := s.store.ListSQLHistory(ctx, req.Keyword, req.Limit)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp.Body.Items = items
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "clearSQLHistory",
		Method:      http.MethodDelete,
		Path:        "/api/v1/history",
		Summary:     "清空全部 SQL 执行历史",
		Tags:        []string{"History"},
	}, func(ctx context.Context, _ *struct{}) (*ClearHistoryResponse, error) {
		if s.store != nil {
			if err := s.store.ClearSQLHistory(ctx); err != nil {
				return nil, mapHumaError(err)
			}
		}
		resp := &ClearHistoryResponse{}
		resp.Body.Cleared = true
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listSnippets",
		Method:      http.MethodGet,
		Path:        "/api/v1/snippets",
		Summary:     "列出已收藏的常用 SQL 片段",
		Tags:        []string{"Snippets"},
	}, func(ctx context.Context, req *ListSnippetsRequest) (*ListSnippetsResponse, error) {
		resp := &ListSnippetsResponse{}
		if s.store == nil {
			resp.Body.Items = []storage.SQLSnippet{}
			return resp, nil
		}
		items, err := s.store.ListSnippets(ctx, req.Keyword)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp.Body.Items = items
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "saveSnippet",
		Method:      http.MethodPost,
		Path:        "/api/v1/snippets",
		Summary:     "新建或更新 SQL 收藏片段",
		Tags:        []string{"Snippets"},
	}, func(ctx context.Context, req *SaveSnippetRequest) (*SaveSnippetResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		saved, err := s.store.SaveSnippet(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SaveSnippetResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteSnippet",
		Method:      http.MethodDelete,
		Path:        "/api/v1/snippets/{snippet_id}",
		Summary:     "删除指定 SQL 收藏片段",
		Tags:        []string{"Snippets"},
	}, func(ctx context.Context, req *SnippetIDPath) (*DeleteSnippetResponse, error) {
		if s.store != nil {
			if err := s.store.DeleteSnippet(ctx, req.SnippetID); err != nil {
				return nil, mapHumaError(err)
			}
		}
		resp := &DeleteSnippetResponse{}
		resp.Body.Deleted = true
		return resp, nil
	})
}
