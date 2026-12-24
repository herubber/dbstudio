package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/session"
)

type SessionIDPath struct {
	SessionID string `path:"session_id" doc:"应用侧会话唯一 ID"`
}

type SessionsListResponse struct {
	Body struct {
		Sessions []session.SessionSummary `json:"sessions" nullable:"false"`
	}
}

type OpenSessionRequest struct {
	Body struct {
		SessionID     string                  `json:"session_id,omitempty" doc:"可选：页签指定会话 ID（刷新/重连时用于同 ID 收养）"`
		ConnID        string                  `json:"conn_id,omitempty" doc:"已保存的连接 ID"`
		Profile       *core.ConnectionProfile `json:"profile,omitempty" doc:"可选：未保存配置直连"`
		Mode          session.SessionMode     `json:"mode,omitempty" enum:"persistent,ephemeral,maintenance" doc:"会话生命周期模式"`
		Database      string                  `json:"database,omitempty" doc:"可选：覆盖目标数据库"`
		Schema        string                  `json:"schema,omitempty" doc:"可选：目标默认模式名（PG/Kingbase/Oracle/DM 建连后自动同步搜索路径）"`
		OwnerClientID string                  `json:"owner_client_id,omitempty" doc:"归属 WS 客户端 ID（用于断连清理与防抢占）"`
	}
}

type OpenSessionResponse struct {
	Body session.OpenResult
}

type CloseSessionResponse struct {
	Body struct {
		Closed bool `json:"closed"`
	}
}

type CloseScopeRequest struct {
	Body struct {
		ConnID         string `json:"conn_id" doc:"目标连接 ID"`
		Database       string `json:"database,omitempty" doc:"可选：仅关闭绑定到该库的会话"`
		OnlyDisposable bool   `json:"only_disposable,omitempty" doc:"true 仅释放瞬态/维护/宽限期孤儿会话，保护活跃事务"`
	}
}

type CloseScopeResponse struct {
	Body struct {
		ClosedSessionIDs []string `json:"closed_session_ids" nullable:"false"`
	}
}

type RebindSessionRequest struct {
	SessionID string `path:"session_id"`
	Body      struct {
		Database string `json:"database" doc:"要切换的目标数据库名"`
	}
}

type SetSessionSchemaRequest struct {
	SessionID string `path:"session_id"`
	Body      struct {
		Schema string `json:"schema" doc:"要切换的目标模式名（为空时重置）"`
	}
}

type SessionSummaryResponse struct {
	Body session.SessionSummary
}

type TxResponse struct {
	Body session.TxSnapshot
}

type SavepointRequest struct {
	SessionID string `path:"session_id"`
	Body      struct {
		Name string `json:"name,omitempty" doc:"保存点名称（留空则自动生成 sp_N）"`
	}
}

type AutocommitRequest struct {
	SessionID string `path:"session_id"`
	Body      struct {
		Enabled bool `json:"enabled" doc:"是否开启自动提交"`
	}
}

func (s *Server) registerSessionRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listSessions",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions",
		Summary:     "列出当前所有活跃与宽限期数据库会话",
		Tags:        []string{"Sessions"},
	}, func(ctx context.Context, _ *struct{}) (*SessionsListResponse, error) {
		resp := &SessionsListResponse{}
		if s.sessions != nil {
			resp.Body.Sessions = s.sessions.ListSessions()
		} else {
			resp.Body.Sessions = []session.SessionSummary{}
		}
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "openSession",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/open",
		Summary:     "打开新数据库会话或收养宽限期会话（支持 persistent/ephemeral/maintenance）",
		Tags:        []string{"Sessions"},
	}, func(ctx context.Context, req *OpenSessionRequest) (*OpenSessionResponse, error) {
		if s.sessions == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "会话管理器未初始化", nil))
		}
		actor := principalFromContext(ctx)
		if req.Body.Profile != nil {
			if err := s.validateConnectionLocalPaths(actor, *req.Body.Profile); err != nil {
				return nil, mapHumaError(err)
			}
		} else if req.Body.ConnID != "" && s.store != nil && !actor.IsAdmin() {
			if stored, gErr := s.store.GetConnection(ctx, req.Body.ConnID); gErr == nil {
				if stored.Visibility == "private" && stored.OwnerUserID != actor.UserID {
					return nil, mapHumaError(core.NewError(core.CodeForbidden, "无权连接他人的个人私有连接", nil))
				}
			}
		}
		res, err := s.sessions.Open(ctx, session.OpenOptions{
			SessionID:     req.Body.SessionID,
			ConnID:        req.Body.ConnID,
			Profile:       req.Body.Profile,
			Mode:          req.Body.Mode,
			Database:      req.Body.Database,
			Schema:        req.Body.Schema,
			OwnerClientID: req.Body.OwnerClientID,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &OpenSessionResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "closeSession",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/close",
		Summary:     "显式关闭指定会话（立即取消在途查询并回滚活动事务）",
		Tags:        []string{"Sessions"},
	}, func(ctx context.Context, req *SessionIDPath) (*CloseSessionResponse, error) {
		resp := &CloseSessionResponse{}
		if s.sessions != nil {
			resp.Body.Closed = s.sessions.Close(ctx, req.SessionID)
		}
		if s.completer != nil {
			s.completer.InvalidateSession(req.SessionID)
		}
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "closeSessionsByScope",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/close-scope",
		Summary:     "按连接或连接+数据库作用域批量关闭会话",
		Tags:        []string{"Sessions"},
	}, func(ctx context.Context, req *CloseScopeRequest) (*CloseScopeResponse, error) {
		var closed []string
		if s.sessions != nil {
			closed = s.sessions.CloseByScope(ctx, req.Body.ConnID, req.Body.Database, req.Body.OnlyDisposable)
		}
		if s.completer != nil {
			for _, sid := range closed {
				s.completer.InvalidateSession(sid)
			}
		}
		if closed == nil {
			closed = []string{}
		}
		resp := &CloseScopeResponse{}
		resp.Body.ClosedSessionIDs = closed
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "rebindSessionDatabase",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/rebind",
		Summary:     "页签内无缝切换数据库（MySQL/MSSQL 原地 USE，PG/Kingbase 透明重连替换）",
		Tags:        []string{"Sessions"},
	}, func(ctx context.Context, req *RebindSessionRequest) (*SessionSummaryResponse, error) {
		if s.sessions == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "会话管理器未初始化", nil))
		}
		snap, err := s.sessions.RebindDatabase(ctx, req.SessionID, req.Body.Database)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if s.completer != nil {
			s.completer.InvalidateSession(req.SessionID)
		}
		return &SessionSummaryResponse{Body: snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "setSessionSchema",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/schema",
		Summary:     "空闲态切换当前会话默认模式（PG/Kingbase 同步 search_path，Oracle/DM 同步 CURRENT_SCHEMA）",
		Tags:        []string{"Sessions"},
	}, func(ctx context.Context, req *SetSessionSchemaRequest) (*SessionSummaryResponse, error) {
		if s.sessions == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "会话管理器未初始化", nil))
		}
		snap, err := s.sessions.SetSchema(ctx, req.SessionID, req.Body.Schema)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if s.completer != nil {
			s.completer.InvalidateSession(req.SessionID)
		}
		return &SessionSummaryResponse{Body: snap}, nil
	})

	// ---- 显式事务控制路由 ----

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "txBegin",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/tx/begin",
		Summary:     "开始显式事务",
		Tags:        []string{"Transactions"},
	}, func(ctx context.Context, req *SessionIDPath) (*TxResponse, error) {
		snap, err := s.sessions.BeginTx(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TxResponse{Body: snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "txCommit",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/tx/commit",
		Summary:     "提交当前事务",
		Tags:        []string{"Transactions"},
	}, func(ctx context.Context, req *SessionIDPath) (*TxResponse, error) {
		snap, err := s.sessions.CommitTx(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TxResponse{Body: snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "txRollback",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/tx/rollback",
		Summary:     "回滚当前事务",
		Tags:        []string{"Transactions"},
	}, func(ctx context.Context, req *SessionIDPath) (*TxResponse, error) {
		snap, err := s.sessions.RollbackTx(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TxResponse{Body: snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "txSavepoint",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/tx/savepoint",
		Summary:     "创建事务保存点",
		Tags:        []string{"Transactions"},
	}, func(ctx context.Context, req *SavepointRequest) (*TxResponse, error) {
		snap, err := s.sessions.Savepoint(ctx, req.SessionID, req.Body.Name)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TxResponse{Body: snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "txRollbackTo",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/tx/rollback-to",
		Summary:     "回滚至指定事务保存点",
		Tags:        []string{"Transactions"},
	}, func(ctx context.Context, req *SavepointRequest) (*TxResponse, error) {
		snap, err := s.sessions.RollbackTo(ctx, req.SessionID, req.Body.Name)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TxResponse{Body: snap}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "txSetAutocommit",
		Method:      http.MethodPost,
		Path:        "/api/v1/sessions/{session_id}/tx/autocommit",
		Summary:     "切换会话自动提交模式",
		Tags:        []string{"Transactions"},
	}, func(ctx context.Context, req *AutocommitRequest) (*TxResponse, error) {
		snap, err := s.sessions.SetAutocommit(ctx, req.SessionID, req.Body.Enabled)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TxResponse{Body: snap}, nil
	})
}
