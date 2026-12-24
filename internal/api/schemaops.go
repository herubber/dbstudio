package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/storage"
)

type TableDesignPreviewRequest struct {
	Body struct {
		SessionID      string              `json:"session_id"`
		Mode           string              `json:"mode" enum:"create,alter" doc:"create 新建表，alter 修改已有表"`
		OriginalSchema string              `json:"original_schema,omitempty"`
		OriginalTable  string              `json:"original_table,omitempty"`
		Desired        catalog.TableSchema `json:"desired"`
		QuoteMode      core.QuoteMode      `json:"quote_mode,omitempty"`
	}
}

type DDLPlanResponse struct {
	Body schemaops.DDLPlan
}

type ApplyDDLRequest struct {
	Body struct {
		SessionID  string   `json:"session_id"`
		Statements []string `json:"statements"`
	}
}

type ApplyDDLHTTPResponse struct {
	Body schemaops.ApplyDDLResult
}

type ObjectOpPreviewRequest struct {
	Body struct {
		SessionID string             `json:"session_id"`
		Action    string             `json:"action" enum:"create_database,drop_database,create_schema,drop_schema,rename_table,truncate_table,duplicate_table_structure,drop_object"`
		Kind      catalog.ObjectKind `json:"kind,omitempty"`
		Schema    string             `json:"schema,omitempty"`
		Name      string             `json:"name"`
		NewName   string             `json:"new_name,omitempty"`
		Charset   string             `json:"charset,omitempty"`
		Collation string             `json:"collation,omitempty"`
		Cascade   bool               `json:"cascade,omitempty"`
	}
}

type QuickSQLRequest struct {
	Body struct {
		SessionID    string `json:"session_id"`
		Schema       string `json:"schema,omitempty"`
		Table        string `json:"table"`
		TemplateKind string `json:"template_kind" enum:"select,insert,update,delete,create"`
	}
}

type QuickSQLResponse struct {
	Body struct {
		SQL string `json:"sql"`
	}
}

type ERDiagramRequest struct {
	Body struct {
		SessionID string   `json:"session_id"`
		Schema    string   `json:"schema,omitempty"`
		Tables    []string `json:"tables,omitempty"`
	}
}

type ERDiagramResponse struct {
	Body schemaops.ERDiagram
}

type ListSavedERDiagramsRequest struct {
	ConnID   string `query:"conn_id" doc:"可选：按连接 ID 过滤"`
	Database string `query:"database" doc:"可选：按数据库名过滤"`
	Schema   string `query:"schema" doc:"可选：按模式名过滤"`
	Keyword  string `query:"q" doc:"可选：按名称、备注、库名或模式名搜索"`
}

type ListSavedERDiagramsResponse struct {
	Body struct {
		Items []storage.SavedERDiagramSummary `json:"items" nullable:"false"`
	}
}

type SavedERDiagramIDPath struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
}

type SaveERDiagramRequest struct {
	Body struct {
		ID          string `json:"id,omitempty" doc:"可选：传入已有 ID 时执行覆盖更新或重命名"`
		Name        string `json:"name" doc:"ER 图保存名称"`
		Description string `json:"description,omitempty" doc:"可选：ER 图用途说明"`
		ConnID      string `json:"conn_id,omitempty" doc:"归属连接 ID"`
		ConnName    string `json:"conn_name,omitempty" doc:"归属连接名称"`
		Driver      string `json:"driver,omitempty" doc:"数据库方言"`
		Database    string `json:"database,omitempty" doc:"归属数据库名"`
		Schema      string `json:"schema,omitempty" doc:"归属模式名"`
		NodeCount   int    `json:"node_count,omitempty" doc:"表节点数量"`
		EdgeCount   int    `json:"edge_count,omitempty" doc:"连线数量（含物理外键与自定义连线）"`
		PayloadJSON string `json:"payload_json,omitempty" doc:"ER 画布快照 JSON（仅重命名时可留空以保留原画布）"`
	}
}

type SavedERDiagramResponse struct {
	Body storage.SavedERDiagram
}

type DeleteSavedERDiagramResponse struct {
	Body struct {
		Deleted bool `json:"deleted"`
	}
}

type DictionaryExportRequest struct {
	Body struct {
		SessionID string   `json:"session_id"`
		Schema    string   `json:"schema,omitempty"`
		Format    string   `json:"format" enum:"markdown,html"`
		Tables    []string `json:"tables,omitempty"`
	}
}

type DictionaryExportResponse struct {
	Body schemaops.DictionaryResult
}

func (s *Server) registerSchemaOpsRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "previewTableDesign",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/table/preview",
		Summary:     "根据权威 TableSchema 预览建表/改表（含 SQLite 整表重建）DDL 与风险提示",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *TableDesignPreviewRequest) (*DDLPlanResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		plan, err := s.schemaOps.PreviewTableDesign(
			ctx,
			req.Body.SessionID,
			req.Body.Mode,
			req.Body.OriginalSchema,
			req.Body.OriginalTable,
			req.Body.Desired,
			req.Body.QuoteMode,
		)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DDLPlanResponse{Body: plan}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "applyDDL",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/ddl/apply",
		Summary:     "执行已预览确认的 DDL 语句列表并自动失效会话补全缓存",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ApplyDDLRequest) (*ApplyDDLHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.ApplyDDLStatements(ctx, req.Body.SessionID, req.Body.Statements)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ApplyDDLHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "previewObjectOp",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/object/preview",
		Summary:     "生成库/模式/表/视图/例程运维操作（新建/重命名/清空/复制结构/删除）的预览 DDL",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ObjectOpPreviewRequest) (*DDLPlanResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		plan, err := s.schemaOps.PreviewObjectOp(
			ctx,
			req.Body.SessionID,
			req.Body.Action,
			req.Body.Kind,
			req.Body.Schema,
			req.Body.Name,
			req.Body.NewName,
			req.Body.Charset,
			req.Body.Collation,
			req.Body.Cascade,
		)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DDLPlanResponse{Body: plan}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "quickTableSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/table/quick-sql",
		Summary:     "基于表结构一键生成 SELECT / INSERT / UPDATE / DELETE / CREATE DDL 模板",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *QuickSQLRequest) (*QuickSQLResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		sqlText, err := s.schemaOps.QuickTableSQL(ctx, req.Body.SessionID, req.Body.Schema, req.Body.Table, req.Body.TemplateKind)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &QuickSQLResponse{}
		resp.Body.SQL = sqlText
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getERDiagram",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er",
		Summary:     "批量自省表结构与外键关系，生成离线 ER 图节点与关系边",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ERDiagramRequest) (*ERDiagramResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		er, err := s.schemaOps.GetERDiagram(ctx, req.Body.SessionID, req.Body.Schema, req.Body.Tables)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ERDiagramResponse{Body: er}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listSavedERDiagrams",
		Method:      http.MethodGet,
		Path:        "/api/v1/schema/er/saved",
		Summary:     "列出已保存的 ER 关系图摘要（支持按连接/库/模式/关键词过滤）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ListSavedERDiagramsRequest) (*ListSavedERDiagramsResponse, error) {
		resp := &ListSavedERDiagramsResponse{}
		if s.store == nil {
			resp.Body.Items = []storage.SavedERDiagramSummary{}
			return resp, nil
		}
		items, err := s.store.ListERDiagrams(ctx, storage.ERDiagramFilter{
			ConnID:   req.ConnID,
			Database: req.Database,
			Schema:   req.Schema,
			Keyword:  req.Keyword,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp.Body.Items = items
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getSavedERDiagram",
		Method:      http.MethodGet,
		Path:        "/api/v1/schema/er/saved/{diagram_id}",
		Summary:     "获取指定已保存 ER 关系图的完整画布与连线快照",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SavedERDiagramIDPath) (*SavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		rec, err := s.store.GetERDiagram(ctx, req.DiagramID)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SavedERDiagramResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "saveERDiagram",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved",
		Summary:     "命名保存、覆盖更新或重命名 ER 关系图",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SaveERDiagramRequest) (*SavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		actor := principalFromContext(ctx)
		saved, err := s.store.SaveERDiagram(ctx, storage.SavedERDiagram{
			SavedERDiagramSummary: storage.SavedERDiagramSummary{
				ID:            req.Body.ID,
				Name:          req.Body.Name,
				Description:   req.Body.Description,
				ConnID:        req.Body.ConnID,
				ConnName:      req.Body.ConnName,
				Driver:        req.Body.Driver,
				Database:      req.Body.Database,
				Schema:        req.Body.Schema,
				NodeCount:     req.Body.NodeCount,
				EdgeCount:     req.Body.EdgeCount,
				OwnerUserID:   actor.UserID,
				OwnerUsername: actor.Username,
			},
			PayloadJSON: req.Body.PayloadJSON,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SavedERDiagramResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteSavedERDiagram",
		Method:      http.MethodDelete,
		Path:        "/api/v1/schema/er/saved/{diagram_id}",
		Summary:     "删除指定的已保存 ER 关系图",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SavedERDiagramIDPath) (*DeleteSavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		if err := s.store.DeleteERDiagram(ctx, req.DiagramID); err != nil {
			return nil, mapHumaError(err)
		}
		resp := &DeleteSavedERDiagramResponse{}
		resp.Body.Deleted = true
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "exportDictionary",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/dictionary",
		Summary:     "批量自省并导出 Markdown 或 100% 离线自包含 HTML 数据字典",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *DictionaryExportRequest) (*DictionaryExportResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.ExportDictionary(ctx, req.Body.SessionID, req.Body.Schema, req.Body.Format, req.Body.Tables)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DictionaryExportResponse{Body: res}, nil
	})
}
