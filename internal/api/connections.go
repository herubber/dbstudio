package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

type DialectsResponse struct {
	Body struct {
		Dialects []dialect.Spec `json:"dialects" nullable:"false" doc:"全部 47 个受支持数据库方言规格"`
	}
}

type ConnectionsListResponse struct {
	Body struct {
		Connections []core.ConnectionProfile `json:"connections" nullable:"false" doc:"已保存的连接列表（已脱敏）"`
	}
}

type SaveConnectionRequest struct {
	Body core.ConnectionProfile
}

type ConnectionResponse struct {
	Body core.ConnectionProfile
}

type ConnIDPath struct {
	ConnID string `path:"conn_id" doc:"连接配置唯一 ID"`
}

type DeleteConnectionResponse struct {
	Body struct {
		Deleted          bool     `json:"deleted"`
		ClosedSessionIDs []string `json:"closed_session_ids" nullable:"false" doc:"同步关闭的关联会话 ID"`
	}
}

type CloneConnectionRequest struct {
	ConnID string `path:"conn_id" doc:"源连接 ID"`
	Body   struct {
		Name string `json:"name,omitempty" doc:"可选：克隆后的新名称（留空则自动追加副本后缀）"`
	}
}

type TestConnectionRequest struct {
	Body core.ConnectionProfile
}

type TestConnectionResponse struct {
	Body core.ConnTestResult
}

type ImportConnectionsRequest struct {
	Body struct {
		Connections      []core.ConnectionProfile `json:"connections" doc:"待导入的脱敏连接列表"`
		RenameOnConflict bool                     `json:"rename_on_conflict,omitempty" doc:"重名时是否自动改名导入（否则跳过）"`
	}
}

type ImportConnectionsResponse struct {
	Body struct {
		Imported []core.ConnectionProfile `json:"imported" nullable:"false"`
		Skipped  []string                 `json:"skipped" nullable:"false"`
	}
}

func (s *Server) registerConnectionRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listDialects",
		Method:      http.MethodGet,
		Path:        "/api/v1/dialects",
		Summary:     "获取全部 47 个数据库方言与连接向导元数据",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, _ *struct{}) (*DialectsResponse, error) {
		resp := &DialectsResponse{}
		resp.Body.Dialects = dialect.AllSpecs()
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listConnections",
		Method:      http.MethodGet,
		Path:        "/api/v1/connections",
		Summary:     "列出所有已保存的数据库连接（自动脱敏）",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, _ *struct{}) (*ConnectionsListResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		list, err := s.store.ListConnections(ctx)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &ConnectionsListResponse{}
		resp.Body.Connections = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "saveConnection",
		Method:      http.MethodPost,
		Path:        "/api/v1/connections",
		Summary:     "新建或更新数据库连接配置（AES-256-GCM 加密凭据）",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, req *SaveConnectionRequest) (*ConnectionResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		saved, err := s.store.SaveConnection(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ConnectionResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteConnection",
		Method:      http.MethodDelete,
		Path:        "/api/v1/connections/{conn_id}",
		Summary:     "删除连接配置并自动按作用域释放全部关联会话",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, req *ConnIDPath) (*DeleteConnectionResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		if err := s.store.DeleteConnection(ctx, req.ConnID); err != nil {
			return nil, mapHumaError(err)
		}
		var closed []string
		if s.sessions != nil {
			closed = s.sessions.CloseByScope(ctx, req.ConnID, "", false)
		}
		if closed == nil {
			closed = []string{}
		}
		resp := &DeleteConnectionResponse{}
		resp.Body.Deleted = true
		resp.Body.ClosedSessionIDs = closed
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "cloneConnection",
		Method:      http.MethodPost,
		Path:        "/api/v1/connections/{conn_id}/clone",
		Summary:     "克隆连接配置（含加密凭据）",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, req *CloneConnectionRequest) (*ConnectionResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		cloned, err := s.store.CloneConnection(ctx, req.ConnID, req.Body.Name)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ConnectionResponse{Body: cloned}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "testConnection",
		Method:      http.MethodPost,
		Path:        "/api/v1/connections/test",
		Summary:     "测试数据库连通性、版本与驱动能力",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, req *TestConnectionRequest) (*TestConnectionResponse, error) {
		if s.drivers == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "驱动注册表未初始化", nil))
		}
		profile := req.Body.Clone()
		// 编辑已有连接测试时，若密码或私钥留空，自动补齐已加密保存的凭据
		if profile.ConnID != "" && s.store != nil {
			if stored, err := s.store.GetConnectionWithSecrets(ctx, profile.ConnID); err == nil {
				if profile.Password == "" {
					profile.Password = stored.Password
				}
				if profile.SSL != nil && profile.SSL.ClientKey == "" && stored.SSL != nil {
					profile.SSL.ClientKey = stored.SSL.ClientKey
				}
				if profile.SSH != nil && profile.SSH.Enabled && stored.SSH != nil {
					if profile.SSH.Secret == "" {
						profile.SSH.Secret = stored.SSH.Secret
					}
					if profile.SSH.Passphrase == "" {
						profile.SSH.Passphrase = stored.SSH.Passphrase
					}
				}
			}
		}

		testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := s.drivers.Test(testCtx, profile)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TestConnectionResponse{Body: *res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "importConnections",
		Method:      http.MethodPost,
		Path:        "/api/v1/connections/import",
		Summary:     "批量导入脱敏连接配置",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, req *ImportConnectionsRequest) (*ImportConnectionsResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		imported, skipped, err := s.store.ImportConnections(ctx, req.Body.Connections, req.Body.RenameOnConflict)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if imported == nil {
			imported = []core.ConnectionProfile{}
		}
		if skipped == nil {
			skipped = []string{}
		}
		resp := &ImportConnectionsResponse{}
		resp.Body.Imported = imported
		resp.Body.Skipped = skipped
		return resp, nil
	})
}
