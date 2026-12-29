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
	ConnID         string `query:"conn_id" doc:"可选：按连接 ID 过滤"`
	Database       string `query:"database" doc:"可选：按数据库名过滤"`
	Schema         string `query:"schema" doc:"可选：按模式名过滤"`
	Keyword        string `query:"q" doc:"可选：按名称、备注、库名或模式名搜索"`
	StandaloneOnly bool   `query:"standalone_only" doc:"可选：仅列出未绑定数据库连接的独立设计草案 ER 图"`
}

type ListSavedERDiagramsResponse struct {
	Body struct {
		Items []storage.SavedERDiagramSummary `json:"items" nullable:"false"`
	}
}

type SavedERDiagramIDPath struct {
	DiagramID           string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
	ExpectedUpdatedAtMs int64  `query:"expected_updated_at_ms" doc:"可选乐观锁时间戳"`
}

type SaveERDiagramRequest struct {
	Body struct {
		ID                  string `json:"id,omitempty" doc:"可选：传入已有 ID 时执行覆盖更新或重命名"`
		ExpectedUpdatedAtMs int64  `json:"expected_updated_at_ms,omitempty" doc:"可选乐观锁：更新已有图时校验最新时间戳防静默覆盖"`
		ChangeSummary       string `json:"change_summary,omitempty" doc:"可选：写入历史修订的变更摘要"`
		Name                string `json:"name" doc:"ER 图保存名称"`
		Description         string `json:"description,omitempty" doc:"可选：ER 图用途说明"`
		ConnID              string `json:"conn_id,omitempty" doc:"归属连接 ID"`
		ConnName            string `json:"conn_name,omitempty" doc:"归属连接名称"`
		Driver              string `json:"driver,omitempty" doc:"数据库方言"`
		Database            string `json:"database,omitempty" doc:"归属数据库名"`
		Schema              string `json:"schema,omitempty" doc:"归属模式名"`
		NodeCount           int    `json:"node_count,omitempty" doc:"表节点数量"`
		EdgeCount           int    `json:"edge_count,omitempty" doc:"连线数量（含物理外键与自定义连线）"`
		PayloadJSON         string `json:"payload_json,omitempty" doc:"ER 画布快照 JSON（仅重命名时可留空以保留原画布）"`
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

type ComposeERDiagramHTTPRequest struct {
	Body schemaops.ComposeERRequest
}

type PatchERDiagramHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"要修补的已保存 ER 图 ID"`
	Body      schemaops.PatchERRequest
}

type ERComposeHTTPResponse struct {
	Body schemaops.ERComposeResult
}

type ApplyERDDLHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
	Body      schemaops.ApplyERDDLRequest
}

type ApplyERDDLHTTPResponse struct {
	Body schemaops.ApplyERDDLResult
}

type ExportERDiagramHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"要导出的已保存 ER 图 ID"`
	Body      struct {
		Format        string `json:"format" enum:"mermaid,svg,ddl,markdown" doc:"导出格式"`
		TargetDialect string `json:"target_dialect,omitempty" doc:"format=ddl 时的目标方言 ID"`
		DDLScope      string `json:"ddl_scope,omitempty" enum:"draft_only,all" doc:"DDL 导出范围"`
	}
}

type ExportERDiagramHTTPResponse struct {
	Body schemaops.ERExportResult
}

type DiffERWithDBHTTPResponse struct {
	Body schemaops.ERDBDiffResult
}

type InferERRelationsHTTPRequest struct {
	Body schemaops.InferERRelationsRequest
}

type InferERRelationsHTTPResponse struct {
	Body schemaops.InferERRelationsResult
}

type ListERRevisionsHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图 ID"`
	Limit     int    `query:"limit" default:"20" doc:"最多返回修订条数"`
}

type ListERRevisionsHTTPResponse struct {
	Body struct {
		Items []storage.ERDiagramRevisionSummary `json:"items" nullable:"false"`
	}
}

type RollbackERDiagramHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图 ID"`
	Body      struct {
		RevisionID          string `json:"revision_id" doc:"目标历史修订 ID"`
		ExpectedUpdatedAtMs int64  `json:"expected_updated_at_ms,omitempty" doc:"可选乐观锁时间戳"`
	}
}

type PreviewERForeignKeyHTTPRequest struct {
	Body schemaops.PreviewERForeignKeyRequest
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

type RenderERPayloadHTTPRequest struct {
	Body schemaops.RenderERPayloadRequest
}

type LayoutERPayloadHTTPRequest struct {
	Body schemaops.LayoutERPayloadRequest
}

type LayoutERPayloadHTTPResponse struct {
	Body schemaops.LayoutERPayloadResult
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
		Summary:     "列出当前用户可见的已保存 ER 关系图摘要（支持按连接/库/模式/关键词/独立草案过滤）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ListSavedERDiagramsRequest) (*ListSavedERDiagramsResponse, error) {
		resp := &ListSavedERDiagramsResponse{}
		if s.store == nil {
			resp.Body.Items = []storage.SavedERDiagramSummary{}
			return resp, nil
		}
		items, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{
			ConnID:         req.ConnID,
			Database:       req.Database,
			Schema:         req.Schema,
			Keyword:        req.Keyword,
			StandaloneOnly: req.StandaloneOnly,
		}, s.erAccessContext(ctx))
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
		Summary:     "获取指定已保存 ER 关系图的完整画布与连线快照（含多账号隔离校验）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SavedERDiagramIDPath) (*SavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		rec, err := s.store.GetERDiagramForAccess(ctx, req.DiagramID, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &SavedERDiagramResponse{Body: rec}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "saveERDiagram",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved",
		Summary:     "命名保存、覆盖更新或重命名 ER 关系图（支持多账号校验、乐观锁与自动修订留档）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SaveERDiagramRequest) (*SavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		actor := principalFromContext(ctx)
		isUpdate := req.Body.ID != ""
		saved, err := s.store.SaveERDiagramWithOptions(ctx, storage.SavedERDiagram{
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
		}, s.erAccessContext(ctx), storage.SaveERDiagramOptions{
			ExpectedUpdatedAtMs: req.Body.ExpectedUpdatedAtMs,
			ChangeSummary:       req.Body.ChangeSummary,
			ActorUsername:       actor.Username,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		if s.wsHub != nil {
			action := "created"
			if isUpdate {
				action = "updated"
			}
			s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
				Action:      action,
				DiagramID:   saved.ID,
				Name:        saved.Name,
				ConnID:      saved.ConnID,
				OwnerUserID: saved.OwnerUserID,
				UpdatedAtMs: saved.UpdatedAtMs,
			})
		}
		return &SavedERDiagramResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteSavedERDiagram",
		Method:      http.MethodDelete,
		Path:        "/api/v1/schema/er/saved/{diagram_id}",
		Summary:     "删除指定的已保存 ER 关系图（含多账号权限与可选乐观锁保护）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SavedERDiagramIDPath) (*DeleteSavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		access := s.erAccessContext(ctx)
		existing, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access)
		if gErr != nil {
			return nil, mapHumaError(gErr)
		}
		if err := s.store.DeleteERDiagramForAccess(ctx, req.DiagramID, access, req.ExpectedUpdatedAtMs); err != nil {
			return nil, mapHumaError(err)
		}
		if s.wsHub != nil {
			s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
				Action:      "deleted",
				DiagramID:   req.DiagramID,
				Name:        existing.Name,
				ConnID:      existing.ConnID,
				OwnerUserID: existing.OwnerUserID,
			})
		}
		resp := &DeleteSavedERDiagramResponse{}
		resp.Body.Deleted = true
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "composeERDiagram",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/compose",
		Summary:     "语义化创建（或克隆）ER 图：融合自省表、设计草稿表、弱关联与自动排版，返回碰撞与模型体检报告",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ComposeERDiagramHTTPRequest) (*ERComposeHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.ComposeERDiagram(ctx, req.Body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		if !res.DryRun && s.wsHub != nil {
			s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
				Action:      "created",
				DiagramID:   res.Diagram.ID,
				Name:        res.Diagram.Name,
				ConnID:      res.Diagram.ConnID,
				OwnerUserID: res.Diagram.OwnerUserID,
				UpdatedAtMs: res.Diagram.UpdatedAtMs,
			})
		}
		return &ERComposeHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "patchERDiagram",
		Method:      http.MethodPatch,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/compose",
		Summary:     "对已有 ER 图执行幂等语义增量修补（默认保留手工坐标，支持草稿表/弱关联/相对定位与乐观锁）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *PatchERDiagramHTTPRequest) (*ERComposeHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		body := req.Body
		body.DiagramID = req.DiagramID
		res, err := s.schemaOps.PatchERDiagram(ctx, body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		if !res.DryRun && s.wsHub != nil {
			s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
				Action:      "updated",
				DiagramID:   res.Diagram.ID,
				Name:        res.Diagram.Name,
				ConnID:      res.Diagram.ConnID,
				OwnerUserID: res.Diagram.OwnerUserID,
				UpdatedAtMs: res.Diagram.UpdatedAtMs,
			})
		}
		return &ERComposeHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "exportERDiagram",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/export",
		Summary:     "将已保存 ER 图导出为 Mermaid、离线矢量 SVG、47 方言权威 DDL 或架构设计 Markdown 文档",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ExportERDiagramHTTPRequest) (*ExportERDiagramHTTPResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		rec, err := s.store.GetERDiagramForAccess(ctx, req.DiagramID, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		out, err := schemaops.ExportERDiagram(rec, schemaops.ExportERDiagramOptions{
			Format:        req.Body.Format,
			TargetDialect: core.DialectId(req.Body.TargetDialect),
			DDLScope:      req.Body.DDLScope,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ExportERDiagramHTTPResponse{Body: out}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "diffERWithDB",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/diff-db",
		Summary:     "对比 ER 设计蓝图与线上真实数据库结构漂移，返回未建草稿表、结构差异与对齐 DDL",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *SavedERDiagramIDPath) (*DiffERWithDBHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.DiffERWithDB(ctx, req.DiagramID, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DiffERWithDBHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "applyERDDL",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/apply-ddl",
		Summary:     "将 ER 图中用户勾选的草稿表、规划外键或漂移对齐 DDL 安全落库执行，并自动转正已建草稿表",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ApplyERDDLHTTPRequest) (*ApplyERDDLHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		body := req.Body
		body.DiagramID = req.DiagramID
		res, err := s.schemaOps.ApplyERDDL(ctx, body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		if s.wsHub != nil && !res.DryRun && res.UpdatedAtMs > 0 {
			s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
				Action:      "updated",
				DiagramID:   res.DiagramID,
				Name:        res.DiagramName,
				ConnID:      res.ConnID,
				OwnerUserID: res.OwnerUserID,
				UpdatedAtMs: res.UpdatedAtMs,
			})
		}
		return &ApplyERDDLHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "inferERRelations",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/infer",
		Summary:     "基于确定性启发式规则推荐候选隐式弱关联（支持指定已保存 ER 图或在线数据库连接）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *InferERRelationsHTTPRequest) (*InferERRelationsHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.InferERRelations(ctx, req.Body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &InferERRelationsHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listERRevisions",
		Method:      http.MethodGet,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/revisions",
		Summary:     "查询指定 ER 关系图的历史修订快照列表（最近 20 版）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ListERRevisionsHTTPRequest) (*ListERRevisionsHTTPResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		items, err := s.store.ListERDiagramRevisions(ctx, req.DiagramID, s.erAccessContext(ctx), req.Limit)
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &ListERRevisionsHTTPResponse{}
		resp.Body.Items = items
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "rollbackERDiagram",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/rollback",
		Summary:     "将 ER 关系图安全回滚至指定历史修订版本（回滚前自动留档当前版本）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *RollbackERDiagramHTTPRequest) (*SavedERDiagramResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		restored, err := s.store.RollbackERDiagram(ctx, req.DiagramID, req.Body.RevisionID, s.erAccessContext(ctx), req.Body.ExpectedUpdatedAtMs)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if s.wsHub != nil {
			s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
				Action:      "rolled_back",
				DiagramID:   restored.ID,
				Name:        restored.Name,
				ConnID:      restored.ConnID,
				OwnerUserID: restored.OwnerUserID,
				UpdatedAtMs: restored.UpdatedAtMs,
			})
		}
		return &SavedERDiagramResponse{Body: restored}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "previewERForeignKeyDDL",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/fk/preview",
		Summary:     "通过后端 47 方言权威 DdlEmitter 为单条 ER 自定义连线生成添加物理外键 DDL（兼容 SQLite 整表重建）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *PreviewERForeignKeyHTTPRequest) (*DDLPlanResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		plan, err := s.schemaOps.PreviewForeignKeyDDL(ctx, req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &DDLPlanResponse{Body: plan}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "renderERPayload",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/render",
		Summary:     "无状态实时渲染当前 ER 画布为离线矢量 SVG（支持暗色/浅色与矢量图例）、Mermaid、47 方言权威 DDL 或架构设计 Markdown（支持未保存与编辑中画布）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *RenderERPayloadHTTPRequest) (*ExportERDiagramHTTPResponse, error) {
		out, err := schemaops.RenderERPayload(req.Body)
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ExportERDiagramHTTPResponse{Body: out}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "layoutERPayload",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/layout",
		Summary:     "无状态调用后端权威 ER 混合排版引擎（自动分层 + 分组包框 + 边锚点优化 + 碰撞体检）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *LayoutERPayloadHTTPRequest) (*LayoutERPayloadHTTPResponse, error) {
		res := schemaops.LayoutERPayload(req.Body)
		return &LayoutERPayloadHTTPResponse{Body: res}, nil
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
