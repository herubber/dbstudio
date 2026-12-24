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
	All     bool   `query:"all" doc:"仅管理员有效：是否查看全员 SQL 执行历史"`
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
		actor := principalFromContext(ctx)
		authOn := s.auth != nil && s.auth.IsEnabled(ctx)
		includeAll := !authOn || (actor.IsAdmin() && req.All)
		items, err := s.store.ListSQLHistoryForUser(ctx, req.Keyword, req.Limit, actor.UserID, includeAll)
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
		Summary:     "清空当前用户的 SQL 执行历史",
		Tags:        []string{"History"},
	}, func(ctx context.Context, _ *struct{}) (*ClearHistoryResponse, error) {
		if s.store != nil {
			actor := principalFromContext(ctx)
			authOn := s.auth != nil && s.auth.IsEnabled(ctx)
			if err := s.store.ClearSQLHistoryForUser(ctx, actor.UserID, !authOn); err != nil {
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
		Summary:     "列出当前用户已收藏的常用 SQL 片段",
		Tags:        []string{"Snippets"},
	}, func(ctx context.Context, req *ListSnippetsRequest) (*ListSnippetsResponse, error) {
		resp := &ListSnippetsResponse{}
		if s.store == nil {
			resp.Body.Items = []storage.SQLSnippet{}
			return resp, nil
		}
		actor := principalFromContext(ctx)
		authOn := s.auth != nil && s.auth.IsEnabled(ctx)
		items, err := s.store.ListSnippetsForUser(ctx, req.Keyword, actor.UserID, !authOn)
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
		Summary:     "新建或更新当前用户的 SQL 收藏片段",
		Tags:        []string{"Snippets"},
	}, func(ctx context.Context, req *SaveSnippetRequest) (*SaveSnippetResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		actor := principalFromContext(ctx)
		item := req.Body
		item.OwnerUserID = actor.UserID
		item.OwnerUsername = actor.Username
		saved, err := s.store.SaveSnippet(ctx, item)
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
			actor := principalFromContext(ctx)
			if err := s.store.DeleteSnippetForUser(ctx, req.SnippetID, actor.UserID, actor.IsAdmin()); err != nil {
				return nil, mapHumaError(err)
			}
		}
		resp := &DeleteSnippetResponse{}
		resp.Body.Deleted = true
		return resp, nil
	})
}
