package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
)

type DatabasesResponse struct {
	Body struct {
		Databases []catalog.DatabaseInfo `json:"databases" nullable:"false"`
	}
}

type SchemasResponse struct {
	Body struct {
		Schemas []catalog.SchemaInfo `json:"schemas" nullable:"false"`
	}
}

type TablespacesResponse struct {
	Body struct {
		Tablespaces []catalog.TablespaceInfo `json:"tablespaces" nullable:"false"`
	}
}

type SessionFeaturesResponse struct {
	Body catalog.SessionFeatures
}

type SessionSchemaQuery struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Schema    string `query:"schema" doc:"可选模式名（PG/Kingbase/MSSQL 等）"`
}

type TablesResponse struct {
	Body struct {
		Tables []catalog.TableSummary `json:"tables" nullable:"false"`
	}
}

type TableIntrospectRequest struct {
	SessionID string `path:"session_id" doc:"会话 ID"`
	Table     string `path:"table" doc:"表或视图名称"`
	Schema    string `query:"schema" doc:"可选模式名"`
}

type TableSchemaResponse struct {
	Body catalog.TableSchema
}

type RoutinesResponse struct {
	Body struct {
		Routines []catalog.RoutineInfo `json:"routines" nullable:"false"`
	}
}

type ForeignKeysResponse struct {
	Body struct {
		Edges []catalog.ForeignKeyEdge `json:"edges" nullable:"false"`
	}
}

type ObjectSourceRequest struct {
	SessionID string             `path:"session_id" doc:"会话 ID"`
	Kind      catalog.ObjectKind `query:"kind" required:"true" enum:"table,view,mview,function,procedure,trigger" doc:"对象类型"`
	Name      string             `query:"name" required:"true" doc:"对象名称"`
	Schema    string             `query:"schema" doc:"可选模式名"`
}

type ObjectSourceResponse struct {
	Body struct {
		Kind   catalog.ObjectKind `json:"kind"`
		Schema string             `json:"schema,omitempty"`
		Name   string             `json:"name"`
		SQL    string             `json:"sql"`
	}
}

type BrowseCatalogHTTPRequest struct {
	Body catalog.BrowseRequest
}

type BrowseCatalogHTTPResponse struct {
	Body catalog.BrowseResult
}

func (s *Server) registerCatalogRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "browseCatalog",
		Method:      http.MethodPost,
		Path:        "/api/v1/catalog/browse",
		Summary:     "按连接 ID 速查库/模式/表/列联动元数据（用于数据搬运、比对等下拉提示）",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *BrowseCatalogHTTPRequest) (*BrowseCatalogHTTPResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		res, err := s.catalog.Browse(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &BrowseCatalogHTTPResponse{Body: res}, nil
	})
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listDatabases",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/databases",
		Summary:     "列出当前连接下的全部数据库",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionIDPath) (*DatabasesResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		list, err := s.catalog.ListDatabases(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &DatabasesResponse{}
		resp.Body.Databases = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listSchemas",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/schemas",
		Summary:     "列出当前数据库下的全部用户模式",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionIDPath) (*SchemasResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		list, err := s.catalog.ListSchemas(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &SchemasResponse{}
		resp.Body.Schemas = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listTablespaces",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/tablespaces",
		Summary:     "列出当前实例可用表空间（PG / Kingbase / Oracle / 达梦 等）",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionIDPath) (*TablespacesResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		list, err := s.catalog.ListTablespaces(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &TablespacesResponse{}
		resp.Body.Tablespaces = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getSessionFeatures",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/features",
		Summary:     "运行时活体探测会话支持的向量扩展、GIS 空间类型、索引算法与操作符类",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionIDPath) (*SessionFeaturesResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		feat, err := s.catalog.DetectFeatures(ctx, req.SessionID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SessionFeaturesResponse{Body: feat}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listTables",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/tables",
		Summary:     "列出表、视图与物化视图摘要",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionSchemaQuery) (*TablesResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		list, err := s.catalog.ListTables(ctx, req.SessionID, req.Schema)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &TablesResponse{}
		resp.Body.Tables = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listForeignKeys",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/foreign-keys",
		Summary:     "按模式批量采集全部表间物理外键关系边（供 ER 拖拽发现入向关联表）",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionSchemaQuery) (*ForeignKeysResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		list, err := s.catalog.ListForeignKeyEdges(ctx, req.SessionID, req.Schema)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if list == nil {
			list = []catalog.ForeignKeyEdge{}
		}
		resp := &ForeignKeysResponse{}
		resp.Body.Edges = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "introspectTable",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/tables/{table}",
		Summary:     "直查系统目录获取权威表结构模型（列/主键/索引/外键/检查/触发器）",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *TableIntrospectRequest) (*TableSchemaResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		ts, err := s.catalog.IntrospectTable(ctx, req.SessionID, req.Schema, req.Table)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &TableSchemaResponse{Body: *ts}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listRoutines",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/routines",
		Summary:     "列出函数、存储过程与触发器目录",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *SessionSchemaQuery) (*RoutinesResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		list, err := s.catalog.ListRoutines(ctx, req.SessionID, req.Schema)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &RoutinesResponse{}
		resp.Body.Routines = list
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getObjectSource",
		Method:      http.MethodGet,
		Path:        "/api/v1/sessions/{session_id}/source",
		Summary:     "获取单对象数据库精确原文源码",
		Tags:        []string{"Catalog"},
	}, func(ctx context.Context, req *ObjectSourceRequest) (*ObjectSourceResponse, error) {
		if s.catalog == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "目录服务未初始化", nil))
		}
		sqlText, err := s.catalog.GetObjectSource(ctx, req.SessionID, req.Kind, req.Schema, req.Name)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &ObjectSourceResponse{}
		resp.Body.Kind = req.Kind
		resp.Body.Schema = req.Schema
		resp.Body.Name = req.Name
		resp.Body.SQL = sqlText
		return resp, nil
	})
}
