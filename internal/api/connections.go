package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/storage"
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
		actor := principalFromContext(ctx)
		authOn := s.auth != nil && s.auth.IsEnabled(ctx)
		list, err := s.store.ListConnectionsForUser(ctx, actor.UserID, !authOn)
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
		Summary:     "新建或更新数据库连接配置（AES-256-GCM 加密凭据，支持团队共享与个人私有隔离）",
		Tags:        []string{"Connections"},
	}, func(ctx context.Context, req *SaveConnectionRequest) (*ConnectionResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		actor := principalFromContext(ctx)
		prof := req.Body.Clone()
		if err := s.validateConnectionWritePermission(ctx, actor, &prof); err != nil {
			return nil, mapHumaError(err)
		}
		saved, err := s.store.SaveConnection(ctx, prof)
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
		actor := principalFromContext(ctx)
		if !actor.IsAdmin() {
			existing, gErr := s.store.GetConnection(ctx, req.ConnID)
			if gErr != nil {
				return nil, mapHumaError(gErr)
			}
			if existing.Visibility != "private" || existing.OwnerUserID != actor.UserID {
				return nil, mapHumaError(core.NewError(core.CodeForbidden, "普通成员仅可删除自己的个人私有连接，团队共享连接需管理员操作", nil))
			}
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
		actor := principalFromContext(ctx)
		if !actor.IsAdmin() {
			existing, gErr := s.store.GetConnection(ctx, req.ConnID)
			if gErr != nil {
				return nil, mapHumaError(gErr)
			}
			if existing.Visibility != "private" || existing.OwnerUserID != actor.UserID {
				return nil, mapHumaError(core.NewError(core.CodeForbidden, "普通成员仅可克隆自己的私有连接（禁止克隆团队共享凭据）", nil))
			}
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
		actor := principalFromContext(ctx)
		profile := req.Body.Clone()
		if err := s.validateConnectionLocalPaths(actor, profile); err != nil {
			return nil, mapHumaError(err)
		}
		// 编辑已有连接测试时，若密码或私钥留空，安全补齐已加密保存的凭据（策略令牌即使由管理员签发亦强制禁止篡改主机/端口外带凭据）
		if profile.ConnID != "" && s.store != nil {
			authOn := s.auth != nil && s.auth.IsEnabled(ctx)
			if err := s.store.MergeSavedSecretsForTestWithPolicy(ctx, &profile, actor.UserID, actor.IsAdmin(), authOn, actor.TokenPolicy != nil); err != nil {
				return nil, mapHumaError(err)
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
		actor := principalFromContext(ctx)
		conns := make([]core.ConnectionProfile, 0, len(req.Body.Connections))
		for _, item := range req.Body.Connections {
			cp := item.Clone()
			if err := s.validateConnectionLocalPaths(actor, cp); err != nil {
				return nil, mapHumaError(err)
			}
			if !actor.IsAdmin() {
				cp.Visibility = "private"
				cp.OwnerUserID = actor.UserID
				cp.OwnerUsername = actor.Username
			} else if cp.Visibility == "" {
				cp.Visibility = "shared"
				cp.OwnerUserID = actor.UserID
				cp.OwnerUsername = actor.Username
			}
			conns = append(conns, cp)
		}
		imported, skipped, err := s.store.ImportConnections(ctx, conns, req.Body.RenameOnConflict)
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

// validateConnectionWritePermission 校验新建/编辑连接的可见性归属与本地路径安全限制（委托 storage 统一守卫）
func (s *Server) validateConnectionWritePermission(ctx context.Context, actor auth.Principal, prof *core.ConnectionProfile) error {
	authOn := s.auth != nil && s.auth.IsEnabled(ctx)
	return s.store.CheckConnectionWritePermission(ctx, prof, actor.UserID, actor.Username, actor.IsAdmin(), authOn, s.cfg.AllowLocalPaths)
}

// validateConnectionLocalPaths 在启用多用户认证时禁止普通成员使用宿主机本地文件路径（委托 storage 统一守卫）
func (s *Server) validateConnectionLocalPaths(actor auth.Principal, prof core.ConnectionProfile) error {
	authOn := s.auth != nil && s.auth.IsEnabled(context.Background())
	// 携带策略 API 令牌时一律视为受限沙盒（即便由管理员签发也禁止借本地路径探测宿主机文件）
	effectiveAdmin := actor.IsAdmin() && actor.TokenPolicy == nil
	return storage.ValidateConnectionLocalPaths(prof, effectiveAdmin, authOn || actor.TokenPolicy != nil, s.cfg.AllowLocalPaths)
}
