package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/storage"
)

func (s *Server) listERTools() []Tool {
	tools := []Tool{
		{
			Name:        "list_er_diagrams",
			Description: "列出 DBStudio 中当前可见的已保存 ER 关系图摘要（含线上库图与无连接设计草案图）。支持按 conn_id / database / schema / keyword / standalone_only 过滤。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":         map[string]any{"type": "string", "description": "可选：按连接 ID 过滤"},
					"database":        map[string]any{"type": "string", "description": "可选：按数据库名过滤"},
					"schema":          map[string]any{"type": "string", "description": "可选：按模式名过滤"},
					"keyword":         map[string]any{"type": "string", "description": "可选：按图名称/描述/库名搜索"},
					"standalone_only": map[string]any{"type": "boolean", "description": "可选：仅列出未绑定数据库连接的独立设计草案图"},
				},
			},
		},
		{
			Name:        "get_er_diagram",
			Description: "读取指定 ER 图的分级语义视图（默认 view=compact，含关键列、连线、分组、批注、跨库外部表来源字段 source_conn_id/source_database 及节点包围盒 {x,y,width,height}）。可用于审阅既有画布、核对 updated_at_ms 乐观锁或排查孤立表。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id":          map[string]any{"type": "string", "description": "ER 图 ID（来自 list_er_diagrams 或 create_er_diagram）"},
					"view":                map[string]any{"type": "string", "enum": []string{"summary", "compact", "full"}, "description": "视图详细程度：summary（超精简拓扑）、compact（默认，含关键列与坐标包围盒）、full（全量列）"},
					"include_diagnostics": map[string]any{"type": "boolean", "description": "可选：是否附带几何碰撞/分组溢出/孤立表体检报告（默认 false）"},
				},
				"required": []string{"diagram_id"},
			},
		},
		{
			Name:        "export_er_diagram",
			Description: "将指定 ER 图导出为多格式产物（只读）：mermaid（自动洗净跨库实体名为 db__table）、svg（纯矢量离线图，含跨库来源徽标/折线/草稿表）、ddl（47 方言权威建表与规划外键，自动跳过业务弱关联及跨库外部只读引用表）、markdown（分组+Mermaid+关系矩阵+枚举字典+带来源标注数据字典）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id":     map[string]any{"type": "string", "description": "ER 图 ID"},
					"format":         map[string]any{"type": "string", "enum": []string{"mermaid", "svg", "ddl", "markdown"}, "description": "导出格式（默认 mermaid）"},
					"target_dialect": map[string]any{"type": "string", "description": "可选（format=ddl 生效）：目标数据库方言 ID（如 postgres/mysql/sqlite/dm/kingbase/mssql/oracle），留空沿用图方言"},
					"ddl_scope":      map[string]any{"type": "string", "enum": []string{"draft_only", "all"}, "description": "可选（format=ddl 生效）：draft_only（默认，仅导出设计态草稿表与 planned_fk）或 all（导出全部表与外键）"},
					"theme":          map[string]any{"type": "string", "enum": []string{"dark", "light"}, "description": "可选（format=svg 生效）：SVG 主题，dark（默认）或 light（浅色文档打印版）"},
					"include_legend": map[string]any{"type": "boolean", "description": "可选（format=svg 生效）：是否在底部附带全语义矢量图例栏（默认 false）"},
				},
				"required": []string{"diagram_id"},
			},
		},
		{
			Name:        "infer_er_relations",
			Description: "基于表名前缀/单复数词干、主键匹配、注释线索与类型族兼容，确定性推荐候选隐式业务关联（只读，不修改图或库；对已包含跨库外部引用表的 ER 图同样支持跨库弱关联推理，返回值可直接用于 upsert_relations）。可传 diagram_id 对画布推理，或传 conn_id/database/schema 直接自省库推理。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id":     map[string]any{"type": "string", "description": "可选：对已有 ER 图推理候选隐式关联（与 conn_id 二选一）"},
					"conn_id":        map[string]any{"type": "string", "description": "可选：直接对数据库连接在线自省推理"},
					"database":       map[string]any{"type": "string", "description": "可选数据库名"},
					"schema":         map[string]any{"type": "string", "description": "可选模式名"},
					"tables":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：限定参与推理的表清单"},
					"min_confidence": map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}, "description": "最低置信度阈值（默认 medium）"},
				},
			},
		},
		{
			Name:        "diff_er_with_db",
			Description: "将已保存 ER 设计蓝图（草稿表、真实表快照与 planned_fk 规划外键）与绑定主库逐表比对，返回未建草稿表、可转正草稿表、结构漂移表（含 has_destructive / requires_rebuild 风险标记）、待建规划外键清单及 47 方言权威对齐 DDL，并自动跳过跨库外部只读引用表（列入 skipped_external_tables）。只读零副作用。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id": map[string]any{"type": "string", "description": "已绑定数据库连接的 ER 图 ID"},
				},
				"required": []string{"diagram_id"},
			},
		},
		{
			Name:        "list_er_revisions",
			Description: "列出指定 ER 图的历史修订快照列表（每次更新或回滚前系统自动保留，最多最近 20 版，供回滚恢复使用）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id": map[string]any{"type": "string", "description": "ER 图 ID"},
					"limit":      map[string]any{"type": "integer", "description": "最多返回条数（默认 20）"},
				},
				"required": []string{"diagram_id"},
			},
		},
	}

	if s.allowERWrite {
		tools = append(tools,
			Tool{
				Name:        "create_er_diagram",
				Description: "【本地画布建模 · 不动业务库】创建（或基于 clone_from_id 克隆）ER 关系图并自动排版与质量体检。支持：① 主库自省真实表及物理外键（支持 schema.table）；② 通过 external_tables 跨库/跨连接引入只读外部引用表（可做主库新设计+上游外部表混合图，或省略顶层 conn_id 做多微服务平等跨库全景图）；③ 设计态未落库草稿表 draft_tables；④ 业务弱关联(logical)与规划外键(planned_fk，跨库边自动降级为 logical)；⑤ 重名防歧义自然键引用（db.table / conn_name.db.table / local.table）；⑥ 分组框/横向泳道/枚举字典卡/表头色标与 dry_run 体检。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":              map[string]any{"type": "string", "description": "ER 图名称（必填）"},
						"description":       map[string]any{"type": "string", "description": "可选：ER 图业务用途描述"},
						"conn_id":           map[string]any{"type": "string", "description": "可选：绑定的主数据库连接 ID（纯设计图或无主库跨连接全景图可留空）"},
						"database":          map[string]any{"type": "string", "description": "可选：主数据库名"},
						"schema":            map[string]any{"type": "string", "description": "可选：默认模式名"},
						"driver":            map[string]any{"type": "string", "description": "可选：目标数据库方言 ID（无连接设计图建议填写如 postgres/mysql，供后续导出 DDL）"},
						"clone_from_id":     map[string]any{"type": "string", "description": "可选：从已有 ER 图 ID 克隆副本后再叠加本次修改"},
						"introspect_all":    map[string]any{"type": "boolean", "description": "可选：是否自省主库该模式全部物理表（默认：仅当有 conn_id 且未指定表/外部表/草稿/克隆时为 true）"},
						"introspect_tables": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：按需自省主库指定真实表清单（支持 schema.table 跨模式写法）"},
						"external_tables": map[string]any{
							"type":        "array",
							"description": "可选：跨库/跨连接只读外部引用表源列表（不参与主库 DDL 落库；与主库同源时自动归一化为主库表；introspect_all 默认 false 防误拉大库）",
							"items":       ExternalTableSourceItemSchema(),
						},
						"include_physical_fks": map[string]any{"type": "boolean", "description": "可选：是否包含数据库真实物理外键（默认 true）"},
						"draft_tables": map[string]any{
							"type":        "array",
							"description": "可选：设计态/未落库草稿表列表",
							"items":       DraftTableItemSchema(false),
						},
						"relations": map[string]any{
							"type":        "array",
							"description": "可选：业务弱关联(logical)/规划外键(planned_fk)/批注连线列表",
							"items":       RelationItemSchema(),
						},
						"annotations": map[string]any{
							"type":        "array",
							"description": "可选：分组框(groupZone，支持 zone_style=lane 泳道)/便签(textNote)/徽章(shapeBadge)/枚举字典卡(enumCard，支持 attach_to=\"表.列\")",
							"items":       AnnotationItemSchema(),
						},
						"node_styles": map[string]any{
							"type":        "array",
							"description": "可选：为自省表指定坐标/相对位置/宽/折叠态/表头色标",
							"items":       NodeStyleItemSchema(),
						},
						"layout_mode": map[string]any{"type": "string", "enum": []string{"auto", "grid", "manual"}, "description": "排版模式：auto（默认：分组+LR 拓扑分层+自动包框）、grid（紧凑瀑布流）、manual（纯手动坐标）"},
						"options":     EROptionsSchema(),
						"dry_run":     map[string]any{"type": "boolean", "description": "可选：true 时仅计算布局与返回几何/模型体检报告，不落库"},
					},
					"required": []string{"name"},
				},
			},
			Tool{
				Name:        "update_er_diagram",
				Description: "【本地画布建模 · 不动业务库】对已有 ER 图执行面向自然键的幂等增量修补，默认 100% 保留已有节点的拖拽坐标（仅 relayout=true 时重排），保存前自动备份历史修订。支持：add_external_tables 增量引入跨库/跨连接外部引用表、refresh_from_db 增量回源刷新画布已有主库及多源外部表（绝不拉入无关表冲爆专题图，且保护保留缺失表快照）、增删改草稿表/连线/分组/批注（跨库重名自动提示候选消歧）、乐观锁 expected_updated_at_ms 及 dry_run 演练。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":             map[string]any{"type": "string", "description": "要修改的 ER 图 ID（必填）"},
						"expected_updated_at_ms": map[string]any{"type": "integer", "description": "可选乐观锁：传入上次读取到的 updated_at_ms，若已被人工或其他 Agent 修改则返回冲突提示"},
						"change_summary":         map[string]any{"type": "string", "description": "可选：本次修改摘要（写入修订历史）"},
						"name":                   map[string]any{"type": "string", "description": "可选：新名称"},
						"description":            map[string]any{"type": "string", "description": "可选：新描述"},
						"conn_id":                map[string]any{"type": "string", "description": "可选：将独立设计草案后绑定到指定数据库连接 ID"},
						"database":               map[string]any{"type": "string", "description": "可选：更新/后绑定目标数据库名"},
						"schema":                 map[string]any{"type": "string", "description": "可选：更新/后绑定目标模式名"},
						"driver":                 map[string]any{"type": "string", "description": "可选：更新目标方言 ID"},
						"refresh_from_db":        map[string]any{"type": "boolean", "description": "可选：true 时仅增量回源刷新画布已有表（支持主库及多源外部表，绝不拉入无关表，自动转正已建库草稿表并保护保留缺失表快照）"},
						"add_introspect_tables":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：增量自省并加入画布的主库真实表清单（支持 schema.table）"},
						"add_external_tables": map[string]any{
							"type":        "array",
							"description": "可选：增量引入跨库/跨连接只读外部引用表源列表（自动按源缝合同源物理外键）",
							"items":       ExternalTableSourceItemSchema(),
						},
						"upsert_draft_tables":   map[string]any{"type": "array", "items": DraftTableItemSchema(true), "description": "可选：新增或按表名更新草稿表（支持 columns 覆盖或 upsert_columns/remove_columns 增量改列）"},
						"remove_tables":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：按表名/ID 移除表节点（自动级联清理悬挂边与分组引用）"},
						"move_or_style_nodes":   map[string]any{"type": "array", "items": NodeStyleItemSchema(), "description": "可选：仅调整表节点 position / place / width / collapsed / accent_color"},
						"upsert_relations":      map[string]any{"type": "array", "items": RelationItemSchema(), "description": "可选：按 id 或自然键幂等增改弱关联/规划外键/批注线"},
						"remove_relation_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：要删除的连线 ID 列表"},
						"upsert_annotations":    map[string]any{"type": "array", "items": AnnotationItemSchema(), "description": "可选：按 id 或标题幂等增改分组框/泳道/便签/徽章/枚举卡"},
						"remove_annotation_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：要删除的标注 ID 或分组标题列表"},
						"relayout":              map[string]any{"type": "boolean", "description": "可选：true 时对未显式固定坐标的节点重新自动排版"},
						"layout_mode":           map[string]any{"type": "string", "enum": []string{"auto", "grid", "manual"}, "description": "与 relayout=true 配合使用的排版模式"},
						"options":               EROptionsSchema(),
						"dry_run":               map[string]any{"type": "boolean", "description": "可选：true 时仅预览变更与碰撞体检，不落库"},
					},
					"required": []string{"diagram_id"},
				},
			},
			Tool{
				Name:        "delete_er_diagram",
				Description: "【本地画布建模 · 不动业务库】删除指定的已保存 ER 关系图及其修订历史（支持 expected_updated_at_ms 乐观锁防误删）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":             map[string]any{"type": "string", "description": "要删除的 ER 图 ID"},
						"expected_updated_at_ms": map[string]any{"type": "integer", "description": "可选乐观锁时间戳"},
					},
					"required": []string{"diagram_id"},
				},
			},
			Tool{
				Name:        "rollback_er_diagram",
				Description: "【本地画布建模 · 不动业务库】将指定 ER 图回滚到某个历史修订快照（来自 list_er_revisions）；回滚前系统会自动留档当前版本，绝不丢数据。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":             map[string]any{"type": "string", "description": "ER 图 ID"},
						"revision_id":            map[string]any{"type": "string", "description": "目标历史修订 ID"},
						"expected_updated_at_ms": map[string]any{"type": "integer", "description": "可选乐观锁时间戳"},
					},
					"required": []string{"diagram_id", "revision_id"},
				},
			},
		)
	}

	if s.allowWrite {
		tools = append(tools, Tool{
			Name:        "apply_er_ddl",
			Description: "【写操作 · 需 --allow-write】将 ER 图主库中的未落库草稿表、规划外键或指定漂移表按 47 方言权威 DDL 安全落库执行，并在成功后默认自动回刷转正草稿表（跨库外部只读引用表自动跳过，绝不混入主库脚本）。支持默认 scope=safe_additive、explicit_selection 精确勾选表/外键子集（后端自动按依赖拓扑重算 DDL，剥离指向未勾选草稿父表的悬空外键）、dry_run 演练及后绑定连接。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id":           map[string]any{"type": "string", "description": "ER 图 ID（必填）"},
					"conn_id":              map[string]any{"type": "string", "description": "可选：为未绑连接的草案图后绑定目标连接 ID"},
					"database":             map[string]any{"type": "string", "description": "可选：指定/后绑定目标数据库名"},
					"schema":               map[string]any{"type": "string", "description": "可选：指定/后绑定目标模式名"},
					"scope":                map[string]any{"type": "string", "enum": []string{"safe_additive", "all_sync"}, "description": "落库范围（未开启 explicit_selection 时生效）：safe_additive（默认，仅创建未建草稿表与待建规划外键，安全不删列）或 all_sync（含已有表结构对齐）"},
					"tables":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：按表名过滤（与 scope 配合使用）"},
					"explicit_selection":   map[string]any{"type": "boolean", "description": "可选：设为 true 时严格按 selected_table_ids 与 selected_fk_edge_ids 精确执行并由后端重算拓扑依赖 DDL（自动剥离未勾选父表外键防失败）"},
					"selected_table_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选（配合 explicit_selection=true）：显式勾选要落库的 table_id 列表（来自 diff_er_with_db）"},
					"selected_fk_edge_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选（配合 explicit_selection=true）：显式勾选要创建的 planned_fk edge_id 列表（来自 diff_er_with_db）"},
					"dry_run":              map[string]any{"type": "boolean", "description": "可选：true 时仅输出计划执行的 DDL 与跳过的漂移清单，不执行（默认 false）"},
					"auto_refresh":         map[string]any{"type": "boolean", "description": "可选：落库成功后是否自动 refresh_from_db 转正草稿表（默认 true）"},
				},
				"required": []string{"diagram_id"},
			},
		})
	}
	return tools
}

func (s *Server) callERTool(ctx context.Context, name string, args map[string]any) (CallToolResult, bool) {
	access := s.accessContext(ctx)

	switch name {
	case "list_er_diagrams":
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
		}
		list, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{
			ConnID:         argStr(args, "conn_id"),
			Database:       argStr(args, "database"),
			Schema:         argStr(args, "schema"),
			Keyword:        argStr(args, "keyword"),
			StandaloneOnly: argBool(args, "standalone_only"),
		}, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		return toolJSON(map[string]any{"count": len(list), "diagrams": list}), true

	case "get_er_diagram":
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		if did == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		rec, err := s.store.GetERDiagramForAccess(ctx, did, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		viewMode := argStr(args, "view")
		view := schemaops.SummarizeERDiagram(rec, viewMode)
		resp := map[string]any{"diagram": view}
		if argBool(args, "include_diagnostics") {
			if payload, pErr := schemaops.ParseSavedERPayload(rec.PayloadJSON); pErr == nil {
				resp["diagnostics"] = schemaops.AnalyzeERDiagnostics(payload, 0, nil, nil)
			}
		}
		return toolJSON(resp), true

	case "export_er_diagram":
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		if did == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		targetDialect := core.DialectId(argStr(args, "target_dialect"))
		if targetDialect != "" {
			if err := validateDialectOrHint(targetDialect); err != nil {
				return s.toolDbError(ctx, err), true
			}
		}
		rec, err := s.store.GetERDiagramForAccess(ctx, did, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		out, err := schemaops.ExportERDiagram(rec, schemaops.ExportERDiagramOptions{
			Format:        argStr(args, "format"),
			TargetDialect: targetDialect,
			DDLScope:      argStr(args, "ddl_scope"),
			Theme:         argStr(args, "theme"),
			IncludeLegend: argBool(args, "include_legend"),
		})
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		return toolJSON(out), true

	case "infer_er_relations":
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		var req schemaops.InferERRelationsRequest
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err)), true
		}
		res, err := s.schemaOps.InferERRelations(ctx, req, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		return toolJSON(res), true

	case "diff_er_with_db":
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		if did == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		res, err := s.schemaOps.DiffERWithDB(ctx, did, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		return toolJSON(res), true

	case "list_er_revisions":
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		if did == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		limit := argInt(args, "limit", 20)
		revs, err := s.store.ListERDiagramRevisions(ctx, did, access, limit)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		return toolJSON(map[string]any{"count": len(revs), "revisions": revs}), true

	case "create_er_diagram":
		if !s.allowERWrite {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 已显式禁用 ER 图写操作；请以 --allow-er-write=true 启动后重试", nil)), true
		}
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		var req schemaops.ComposeERRequest
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err)), true
		}
		if strings.TrimSpace(req.Driver) != "" {
			if err := validateDialectOrHint(core.DialectId(req.Driver)); err != nil {
				return s.toolDbError(ctx, err), true
			}
		}
		res, err := s.schemaOps.ComposeERDiagram(ctx, req, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		if !res.DryRun {
			s.notifyERChanged(ERChangeEvent{
				Action:      "created",
				DiagramID:   res.Diagram.ID,
				Name:        res.Diagram.Name,
				ConnID:      res.Diagram.ConnID,
				OwnerUserID: res.Diagram.OwnerUserID,
				UpdatedAtMs: res.Diagram.UpdatedAtMs,
			})
		}
		return toolJSON(res), true

	case "update_er_diagram":
		if !s.allowERWrite {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 已显式禁用 ER 图写操作；请以 --allow-er-write=true 启动后重试", nil)), true
		}
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		var req schemaops.PatchERRequest
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err)), true
		}
		if strings.TrimSpace(req.DiagramID) == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		if req.Driver != nil && strings.TrimSpace(*req.Driver) != "" {
			if err := validateDialectOrHint(core.DialectId(*req.Driver)); err != nil {
				return s.toolDbError(ctx, err), true
			}
		}
		res, err := s.schemaOps.PatchERDiagram(ctx, req, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		if !res.DryRun {
			s.notifyERChanged(ERChangeEvent{
				Action:      "updated",
				DiagramID:   res.Diagram.ID,
				Name:        res.Diagram.Name,
				ConnID:      res.Diagram.ConnID,
				OwnerUserID: res.Diagram.OwnerUserID,
				UpdatedAtMs: res.Diagram.UpdatedAtMs,
			})
		}
		return toolJSON(res), true

	case "delete_er_diagram":
		if !s.allowERWrite {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 已显式禁用 ER 图写操作；请以 --allow-er-write=true 启动后重试", nil)), true
		}
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		if did == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		existing, gErr := s.store.GetERDiagramForAccess(ctx, did, access)
		if gErr != nil {
			return s.toolDbError(ctx, gErr), true
		}
		expectedMs := argInt64(args, "expected_updated_at_ms", 0)
		if err := s.store.DeleteERDiagramForAccess(ctx, did, access, expectedMs); err != nil {
			return s.toolDbError(ctx, err), true
		}
		s.notifyERChanged(ERChangeEvent{
			Action:      "deleted",
			DiagramID:   did,
			Name:        existing.Name,
			ConnID:      existing.ConnID,
			OwnerUserID: existing.OwnerUserID,
		})
		return toolJSON(map[string]any{
			"deleted":    true,
			"diagram_id": did,
			"name":       existing.Name,
			"conn_id":    existing.ConnID,
			"database":   existing.Database,
			"schema":     existing.Schema,
		}), true

	case "rollback_er_diagram":
		if !s.allowERWrite {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 已显式禁用 ER 图写操作；请以 --allow-er-write=true 启动后重试", nil)), true
		}
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		rid := argStr(args, "revision_id")
		if did == "" || rid == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id 或 revision_id", nil)), true
		}
		expectedMs := argInt64(args, "expected_updated_at_ms", 0)
		restored, err := s.store.RollbackERDiagram(ctx, did, rid, access, expectedMs)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		s.notifyERChanged(ERChangeEvent{
			Action:      "rolled_back",
			DiagramID:   restored.ID,
			Name:        restored.Name,
			ConnID:      restored.ConnID,
			OwnerUserID: restored.OwnerUserID,
			UpdatedAtMs: restored.UpdatedAtMs,
		})
		return toolJSON(map[string]any{
			"status":      "rolled_back",
			"revision_id": rid,
			"diagram":     schemaops.SummarizeERDiagram(restored, "compact"),
		}), true

	case "apply_er_ddl":
		if !s.allowWrite {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 处于只读安全模式，禁止将 ER 图 DDL 落库执行；请以 --allow-write 启动后重试", nil)), true
		}
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		var req schemaops.ApplyERDDLRequest
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err)), true
		}
		if strings.TrimSpace(req.DiagramID) == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		res, err := s.schemaOps.ApplyERDDL(ctx, req, access)
		if err != nil {
			// 若已有部分 DDL 落库成功，返回局部进度 + 结构化数据库诊断，绝不吞掉已执行事实
			if res.ExecutedCount > 0 || len(res.UnitResults) > 0 {
				out := toolJSON(map[string]any{
					"is_error":            true,
					"status":              "partial_error",
					"diagram_id":          res.DiagramID,
					"conn_id":             res.ConnID,
					"dialect":             res.Dialect,
					"executed_count":      res.ExecutedCount,
					"total_statements":    res.TotalStatements,
					"unit_results":        res.UnitResults,
					"skipped_drift_diffs": res.SkippedDriftDiffs,
					"db_error":            s.buildStructuredError(ctx, err),
				})
				out.IsError = true
				return out, true
			}
			return s.toolDbError(ctx, err), true
		}
		if !res.DryRun && (res.Refreshed || res.UpdatedAtMs > 0) {
			s.notifyERChanged(ERChangeEvent{
				Action:      "updated",
				DiagramID:   res.DiagramID,
				Name:        res.DiagramName,
				ConnID:      res.ConnID,
				OwnerUserID: res.OwnerUserID,
				UpdatedAtMs: res.UpdatedAtMs,
			})
		}
		return toolJSON(res), true

	default:
		return CallToolResult{}, false
	}
}

func decodeToolArgs(args map[string]any, dst any) error {
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func argBool(args map[string]any, key string) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func argInt64(args map[string]any, key string, fallback int64) int64 {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	}
	return fallback
}
