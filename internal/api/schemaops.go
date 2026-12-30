package api

import (
	"context"
	"net/http"
	"strings"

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
		ID                   string `json:"id,omitempty" doc:"可选：传入已有 ID 时执行覆盖更新或重命名"`
		CloneScenariosFromID string `json:"clone_scenarios_from_id,omitempty" doc:"可选：另存为新图时同步克隆源 ER 图的全部业务场景用例"`
		ExpectedUpdatedAtMs  int64  `json:"expected_updated_at_ms,omitempty" doc:"可选乐观锁：更新已有图时校验最新时间戳防静默覆盖"`
		ChangeSummary        string `json:"change_summary,omitempty" doc:"可选：写入历史修订的变更摘要"`
		Name                 string `json:"name" doc:"ER 图保存名称"`
		Description          string `json:"description,omitempty" doc:"可选：ER 图用途说明"`
		ConnID               string `json:"conn_id,omitempty" doc:"归属连接 ID"`
		ConnName             string `json:"conn_name,omitempty" doc:"归属连接名称"`
		Driver               string `json:"driver,omitempty" doc:"数据库方言"`
		Database             string `json:"database,omitempty" doc:"归属数据库名"`
		Schema               string `json:"schema,omitempty" doc:"归属模式名"`
		NodeCount            int    `json:"node_count,omitempty" doc:"表节点数量"`
		EdgeCount            int    `json:"edge_count,omitempty" doc:"连线数量（含物理外键与自定义连线）"`
		PayloadJSON          string `json:"payload_json,omitempty" doc:"ER 画布快照 JSON（仅重命名时可留空以保留原画布）"`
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
		Format             string `json:"format" enum:"mermaid,svg,png,ddl,markdown,html,deck_html,xlsx,docx,storyboard_svg,storyboard_png,storyboard_gif" doc:"导出格式"`
		ZoomLevel          string `json:"zoom_level,omitempty" enum:"table,domain" doc:"视图层级：table(默认表级明细) | domain(L0 领域鸟瞰总览图)"`
		TargetDialect      string `json:"target_dialect,omitempty" doc:"format=ddl 时的目标方言 ID"`
		DDLScope           string `json:"ddl_scope,omitempty" enum:"draft_only,all" doc:"DDL 导出范围"`
		Theme              string `json:"theme,omitempty" enum:"dark,light" doc:"SVG/PNG/HTML/Deck/故事板导出主题"`
		AudienceMode       string `json:"audience_mode,omitempty" enum:"developer,business" doc:"受众视图模式：developer(研发技术视图) | business(大白话业务视图)"`
		ShowGuardrails     bool   `json:"show_guardrails,omitempty" doc:"是否在表卡片中自动提炼展示数据库防呆红线（CHECK / 部分唯一索引 / 不可变列）"`
		ShowRowCounts      bool   `json:"show_row_counts,omitempty" doc:"是否在表头叠加实时估算行数与冷热分层角标（大表/配置/审计）"`
		StepIndex          int    `json:"step_index,omitempty" doc:"可选（storyboard_svg/png 生效，1-based）：导出单步全宽高清聚焦大图"`
		IncludeLegend      bool   `json:"include_legend,omitempty" doc:"是否在底部附带全语义矢量图例"`
		IncludeVisualAudit bool   `json:"include_visual_audit,omitempty" doc:"是否附带几何与视觉自检报告"`
		ScenarioID         string `json:"scenario_id,omitempty" doc:"可选：按指定业务场景 ID 或标题切片导出聚焦子图或故事板"`
		ViewID             string `json:"view_id,omitempty" doc:"可选：按指定单模型专题子视图 ID 或名称切片导出"`
	}
}

type LintERPayloadHTTPRequest struct {
	Body struct {
		DiagramID string                    `json:"diagram_id,omitempty" doc:"可选：按已保存 ER 图 ID 执行体检"`
		Driver    string                    `json:"driver,omitempty" doc:"目标数据库方言 ID（留空默认 postgres）"`
		Payload   *schemaops.SavedERPayload `json:"payload,omitempty" doc:"可选：无状态实时画布快照（优先于 diagram_id，支持未保存画布实时体检）"`
	}
}

type LintERPayloadHTTPResponse struct {
	Body schemaops.ERLintReport
}

type ListERColumnTemplatesHTTPResponse struct {
	Body struct {
		Templates []storage.ERColumnTemplate `json:"templates" nullable:"false"`
	}
}

type UpsertERColumnTemplateHTTPRequest struct {
	Body storage.ERColumnTemplate
}

type UpsertERColumnTemplateHTTPResponse struct {
	Body storage.ERColumnTemplate
}

type DeleteERColumnTemplateHTTPRequest struct {
	ID string `path:"id" doc:"自定义标准列组模板 ID"`
}

type ListERScenariosHTTPRequest struct {
	DiagramID     string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
	IncludeDetail bool   `query:"include_detail" default:"true" doc:"是否返回完整 Markdown 正文与示例数据行（默认 true）"`
}

type ListERScenariosHTTPResponse struct {
	Body struct {
		Scenarios  []storage.ERScenario                 `json:"scenarios" nullable:"false"`
		Validation schemaops.ERScenarioValidationReport `json:"validation"`
	}
}

type UpsertERScenariosHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
	Body      struct {
		Scenarios []storage.ERScenario `json:"scenarios" doc:"待新增或按 ID/标题幂等更新的业务场景用例列表"`
		DryRun    bool                 `json:"dry_run,omitempty" doc:"true 时仅做防漂移校验，不落盘"`
		Patch     bool                 `json:"patch,omitempty" doc:"true 时按 ID/标题局部合并（未传的 markdown 等字段原样保留）"`
	}
}

type UpsertERScenariosHTTPResponse struct {
	Body schemaops.ERScenarioUpsertResult
}

type DeleteERScenarioHTTPRequest struct {
	DiagramID  string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
	ScenarioID string `path:"scenario_id" doc:"要删除的场景用例 ID"`
}

type DeleteERScenarioHTTPResponse struct {
	Body struct {
		DeletedCount         int   `json:"deleted_count"`
		ScenariosUpdatedAtMs int64 `json:"scenarios_updated_at_ms"`
	}
}

type ValidateERScenariosHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图唯一 ID"`
	Body      struct {
		Scenarios []storage.ERScenario `json:"scenarios,omitempty" doc:"可选：待校验的场景草稿；留空则校验库中已保存的全部场景"`
	}
}

type ValidateERScenariosHTTPResponse struct {
	Body schemaops.ERScenarioValidationReport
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
		Format    string   `json:"format" enum:"markdown,html,xlsx,docx"`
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

type CompareERDiagramsHTTPRequest struct {
	Body schemaops.CompareERDiagramsRequest
}

type CompareERDiagramsHTTPResponse struct {
	Body schemaops.ERDiagramCompareResult
}

type ExportERCompareDiffHTTPRequest struct {
	Body struct {
		LeftDiagramID   string `json:"left_diagram_id"`
		RightDiagramID  string `json:"right_diagram_id,omitempty"`
		LeftRevisionID  string `json:"left_revision_id,omitempty"`
		RightRevisionID string `json:"right_revision_id,omitempty"`
		TargetDialect   string `json:"target_dialect,omitempty"`
		Format          string `json:"format" enum:"svg,png,docx,markdown"`
		Theme           string `json:"theme,omitempty" enum:"dark,light"`
		OnlyDiffs       bool   `json:"only_diffs,omitempty"`
	}
}

type AuditERDataHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图 ID"`
	Body      schemaops.AuditERDataRequest
}

type AuditERDataHTTPResponse struct {
	Body schemaops.AuditERDataResult
}

type VisualizeSQLOnERHTTPRequest struct {
	DiagramID string `path:"diagram_id" doc:"已保存 ER 图 ID"`
	Body      schemaops.VisualizeSQLOnERRequest
}

type VisualizeSQLOnERHTTPResponse struct {
	Body schemaops.VisualizeSQLOnERResult
}

type RecordScenarioDiffHTTPRequest struct {
	Body schemaops.RecordScenarioDiffRequest
}

type RecordScenarioDiffHTTPResponse struct {
	Body schemaops.RecordScenarioDiffResult
}

type PrecheckMigrationSQLHTTPRequest struct {
	Body schemaops.PrecheckMigrationSQLRequest
}

type PrecheckMigrationSQLHTTPResponse struct {
	Body schemaops.PrecheckMigrationSQLResult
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
			ExpectedUpdatedAtMs:  req.Body.ExpectedUpdatedAtMs,
			ChangeSummary:        req.Body.ChangeSummary,
			ActorUsername:        actor.Username,
			CloneScenariosFromID: req.Body.CloneScenariosFromID,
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
		access := s.erAccessContext(ctx)
		rec, err := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access)
		if err != nil {
			return nil, mapHumaError(err)
		}
		scenarios, _ := s.store.ListERScenarios(ctx, rec.ID, access, true)
		exportOpts := schemaops.ExportERDiagramOptions{
			Format:             req.Body.Format,
			ZoomLevel:          req.Body.ZoomLevel,
			TargetDialect:      core.DialectId(req.Body.TargetDialect),
			DDLScope:           req.Body.DDLScope,
			Theme:              req.Body.Theme,
			AudienceMode:       req.Body.AudienceMode,
			ShowGuardrails:     req.Body.ShowGuardrails,
			ShowRowCounts:      req.Body.ShowRowCounts,
			StepIndex:          req.Body.StepIndex,
			IncludeLegend:      req.Body.IncludeLegend,
			IncludeVisualAudit: req.Body.IncludeVisualAudit,
			ScenarioID:         req.Body.ScenarioID,
			ViewID:             req.Body.ViewID,
			Scenarios:          scenarios,
		}
		var out schemaops.ERExportResult
		if s.schemaOps != nil {
			out, err = s.schemaOps.ExportERDiagramWithContext(ctx, rec, exportOpts, access)
		} else {
			out, err = schemaops.ExportERDiagram(rec, exportOpts)
		}
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ExportERDiagramHTTPResponse{Body: out}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listERScenarios",
		Method:      http.MethodGet,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/scenarios",
		Summary:     "查询指定 ER 图的全部业务场景用例及实时防漂移校验报告",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ListERScenariosHTTPRequest) (*ListERScenariosHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		items, report, err := s.schemaOps.ListERScenariosWithValidation(ctx, req.DiagramID, req.IncludeDetail, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &ListERScenariosHTTPResponse{}
		resp.Body.Scenarios = items
		resp.Body.Validation = report
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "upsertERScenarios",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/scenarios",
		Summary:     "批量新增或幂等更新 ER 图业务场景用例与联动示例数据（与画布坐标独立存储，零乐观锁冲突）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *UpsertERScenariosHTTPRequest) (*UpsertERScenariosHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		access := s.erAccessContext(ctx)
		res, err := s.schemaOps.UpsertERScenariosWithOptions(ctx, req.DiagramID, req.Body.Scenarios, req.Body.DryRun, req.Body.Patch, access)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if !res.DryRun && s.wsHub != nil && s.store != nil {
			if rec, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access); gErr == nil {
				s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
					Action:      "updated",
					Scope:       "scenarios",
					DiagramID:   rec.ID,
					Name:        rec.Name,
					ConnID:      rec.ConnID,
					OwnerUserID: rec.OwnerUserID,
					UpdatedAtMs: res.ScenariosUpdatedAtMs,
				})
			}
		}
		return &UpsertERScenariosHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteERScenario",
		Method:      http.MethodDelete,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/scenarios/{scenario_id}",
		Summary:     "删除指定 ER 图下的单条业务场景用例",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *DeleteERScenarioHTTPRequest) (*DeleteERScenarioHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		access := s.erAccessContext(ctx)
		removed, ts, err := s.schemaOps.DeleteERScenarios(ctx, req.DiagramID, []string{req.ScenarioID}, access)
		if err != nil {
			return nil, mapHumaError(err)
		}
		if removed > 0 && s.wsHub != nil && s.store != nil {
			if rec, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access); gErr == nil {
				s.wsHub.broadcastERChanged(ERUpdatedWSEvent{
					Action:      "updated",
					Scope:       "scenarios",
					DiagramID:   rec.ID,
					Name:        rec.Name,
					ConnID:      rec.ConnID,
					OwnerUserID: rec.OwnerUserID,
					UpdatedAtMs: ts,
				})
			}
		}
		resp := &DeleteERScenarioHTTPResponse{}
		resp.Body.DeletedCount = removed
		resp.Body.ScenariosUpdatedAtMs = ts
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "validateERScenarios",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/scenarios/validate",
		Summary:     "对指定 ER 图的场景用例执行只读防漂移体检（检查表/列/枚举值/Markdown 行内引用漂移）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ValidateERScenariosHTTPRequest) (*ValidateERScenariosHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.UpsertERScenarios(ctx, req.DiagramID, req.Body.Scenarios, true, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ValidateERScenariosHTTPResponse{Body: res.Validation}, nil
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
		body := req.Body
		if body.DiagramID != "" && len(body.Scenarios) == 0 && s.store != nil {
			if scs, sErr := s.store.ListERScenarios(ctx, body.DiagramID, s.erAccessContext(ctx), true); sErr == nil {
				body.Scenarios = scs
			}
		}
		out, err := schemaops.RenderERPayload(body)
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
		OperationID: "compareERDiagrams",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/compare",
		Summary:     "纯快照毫秒级对比两张已保存 ER 图的表结构、索引、CHECK、外键、安全语义徽标与业务场景差异（零数据库连接开销，供双 ER 图并排视口联动 Diff 视图使用）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *CompareERDiagramsHTTPRequest) (*CompareERDiagramsHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.DiffERDiagrams(ctx, req.Body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &CompareERDiagramsHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "lintERPayload",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/lint",
		Summary:     "对当前 ER 画布或已保存 ER 图执行 9 条表设计规范体检（缺主键/缺注释/外键类型不兼容/外键缺索引/命名保留字/冗余前缀索引等），返回健康分与可定位告警清单",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *LintERPayloadHTTPRequest) (*LintERPayloadHTTPResponse, error) {
		var payload schemaops.SavedERPayload
		driver := core.DialectId(strings.TrimSpace(req.Body.Driver))
		if req.Body.Payload != nil {
			payload = *req.Body.Payload
		} else if strings.TrimSpace(req.Body.DiagramID) != "" {
			if s.store == nil {
				return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
			}
			rec, err := s.store.GetERDiagramForAccess(ctx, req.Body.DiagramID, s.erAccessContext(ctx))
			if err != nil {
				return nil, mapHumaError(err)
			}
			parsed, err := schemaops.ParseSavedERPayload(rec.PayloadJSON)
			if err != nil {
				return nil, mapHumaError(err)
			}
			payload = parsed
			if driver == "" {
				driver = core.DialectId(rec.Driver)
			}
		} else {
			return nil, mapHumaError(core.NewError(core.CodeBadRequest, "必须提供 payload 或 diagram_id", nil))
		}
		report := schemaops.LintERPayload(payload, schemaops.ERLintOptions{Driver: driver})
		return &LintERPayloadHTTPResponse{Body: report}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "listERColumnTemplates",
		Method:      http.MethodGet,
		Path:        "/api/v1/schema/er/column-templates",
		Summary:     "列出内置只读与当前用户自定义的标准列组模板（字段域、审计列组、国密三件套等）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, _ *struct{}) (*ListERColumnTemplatesHTTPResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		items, err := s.store.ListERColumnTemplates(ctx, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		resp := &ListERColumnTemplatesHTTPResponse{}
		resp.Body.Templates = items
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "upsertERColumnTemplate",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/column-templates",
		Summary:     "新建或按 ID 更新自定义标准列组模板（禁止改写内置只读模板）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *UpsertERColumnTemplateHTTPRequest) (*UpsertERColumnTemplateHTTPResponse, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		saved, err := s.store.UpsertERColumnTemplate(ctx, req.Body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &UpsertERColumnTemplateHTTPResponse{Body: saved}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "deleteERColumnTemplate",
		Method:      http.MethodDelete,
		Path:        "/api/v1/schema/er/column-templates/{id}",
		Summary:     "删除指定的自定义标准列组模板（仅创建者或管理员可删，内置模板受保护）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *DeleteERColumnTemplateHTTPRequest) (*struct{}, error) {
		if s.store == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "配置仓库未初始化", nil))
		}
		if err := s.store.DeleteERColumnTemplate(ctx, req.ID, s.erAccessContext(ctx)); err != nil {
			return nil, mapHumaError(err)
		}
		return &struct{}{}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "exportDictionary",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/dictionary",
		Summary:     "批量自省并导出 Markdown、离线自包含 HTML、原生 Excel (.xlsx) 或 Word (.docx) 数据字典",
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

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "exportERCompareDiff",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/compare/export",
		Summary:     "将双 ER 图或跨历史版本结构差异导出为视觉 Diff 图（SVG/PNG）、Markdown 或 Word 变更评审单（DOCX）",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *ExportERCompareDiffHTTPRequest) (*ExportERDiagramHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		cmp, err := s.schemaOps.DiffERDiagrams(ctx, schemaops.CompareERDiagramsRequest{
			LeftDiagramID:   req.Body.LeftDiagramID,
			RightDiagramID:  req.Body.RightDiagramID,
			LeftRevisionID:  req.Body.LeftRevisionID,
			RightRevisionID: req.Body.RightRevisionID,
			TargetDialect:   req.Body.TargetDialect,
		}, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		out, err := schemaops.ExportERCompareDiff(cmp, schemaops.ExportERCompareOptions{
			Format:    req.Body.Format,
			Theme:     req.Body.Theme,
			OnlyDiffs: req.Body.OnlyDiffs,
		})
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &ExportERDiagramHTTPResponse{Body: out}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "auditERDataIntegrity",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/audit-data",
		Summary:     "基于 ER 图弱关联边与枚举字典卡对真实数据库执行只读孤儿键与脏枚举值数据体检",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *AuditERDataHTTPRequest) (*AuditERDataHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		body := req.Body
		body.DiagramID = req.DiagramID
		res, err := s.schemaOps.AuditERDataIntegrity(ctx, body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &AuditERDataHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "visualizeSQLOnER",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/saved/{diagram_id}/visualize-sql",
		Summary:     "将只读 SQL 及执行计划（EXPLAIN / EXPLAIN ANALYZE）扫描顺序与风险直接叠加到 ER 切片图可视化",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *VisualizeSQLOnERHTTPRequest) (*VisualizeSQLOnERHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		body := req.Body
		body.DiagramID = req.DiagramID
		body.AllowLocalOutput = false
		body.OutputPath = ""
		res, err := s.schemaOps.VisualizeSQLOnER(ctx, body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &VisualizeSQLOnERHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "recordERScenarioDiff",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/er/scenarios/record-diff",
		Summary:     "基于前后快照对比或回滚沙盒分步试跑 DML 自动录制 ER 业务场景行级变更 Diff",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *RecordScenarioDiffHTTPRequest) (*RecordScenarioDiffHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.RecordScenarioDiff(ctx, req.Body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &RecordScenarioDiffHTTPResponse{Body: res}, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "precheckMigrationSQL",
		Method:      http.MethodPost,
		Path:        "/api/v1/schema/migration/precheck",
		Summary:     "对迁移 SQL 脚本执行静态诊断、三层依赖影响面分析与回滚沙盒内目录自省前后 Diff 预检",
		Tags:        []string{"SchemaOps"},
	}, func(ctx context.Context, req *PrecheckMigrationSQLHTTPRequest) (*PrecheckMigrationSQLHTTPResponse, error) {
		if s.schemaOps == nil {
			return nil, mapHumaError(core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		res, err := s.schemaOps.PrecheckMigrationSQL(ctx, req.Body, s.erAccessContext(ctx))
		if err != nil {
			return nil, mapHumaError(err)
		}
		return &PrecheckMigrationSQLHTTPResponse{Body: res}, nil
	})
}
