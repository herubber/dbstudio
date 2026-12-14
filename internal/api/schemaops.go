package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/schemaops"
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
