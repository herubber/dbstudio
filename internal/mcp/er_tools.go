package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/storage"
)

func (s *Server) listERTools() []Tool {
	return s.listERToolsWithCaps(s.AllowWrite(), s.AllowERWrite(), true)
}

func (s *Server) listERToolsWithCaps(allowSchemaMigrate, allowERWrite, allowDBRead bool) []Tool {
	tools := make([]Tool, 0, 14)
	if allowDBRead || allowERWrite {
		tools = append(tools,
			Tool{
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
			Tool{
				Name:        "get_er_diagram",
				Description: "读取指定 ER 图的分级语义视图（默认 view=compact，含关键列、连线、分组、批注、专题子视图 views[] 摘要、跨库外部表来源字段 source_conn_id/source_database 及节点包围盒 {x,y,width,height}）。可用于审阅既有画布、核对 updated_at_ms 乐观锁、排查孤立表或附带 9 项规范体检(include_lint=true)。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":          map[string]any{"type": "string", "description": "ER 图 ID（来自 list_er_diagrams 或 create_er_diagram）"},
						"view":                map[string]any{"type": "string", "enum": []string{"summary", "compact", "full"}, "description": "视图详细程度：summary（超精简拓扑）、compact（默认，含关键列与坐标包围盒）、full（全量列）"},
						"include_diagnostics": map[string]any{"type": "boolean", "description": "可选：是否附带几何碰撞/分组溢出/孤立表体检报告（默认 false）"},
						"include_lint":        map[string]any{"type": "boolean", "description": "可选：是否附带 9 项表设计规范体检报告（缺主键/缺注释/外键类型不兼容/外键缺索引/命名规范/冗余前缀索引等，默认 false）"},
					},
					"required": []string{"diagram_id"},
				},
			},
			Tool{
				Name:        "export_er_diagram",
				Description: "将指定 ER 图导出为多格式产物（只读）：mermaid、svg（离线矢量图）、png（多模态视觉自检 + visual_audit）、ddl（47 方言权威建表/规划外键）、markdown（架构设计与全量字典）、html（100% 离线单文件交互式架构包）、xlsx（4 工作表原生交付级 Excel 数据字典）、docx（A4 横向原生 Word 架构设计说明书，含分域字段表、索引约束、枚举字典与场景用例示例数据）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":           map[string]any{"type": "string", "description": "ER 图 ID"},
						"format":               map[string]any{"type": "string", "enum": []string{"mermaid", "svg", "png", "ddl", "markdown", "html", "xlsx", "docx"}, "description": "导出格式（默认 mermaid；png 用于多模态视觉自检；html 为离线交互包；xlsx/docx 为交付级 Excel/Word 数据字典）"},
						"target_dialect":       map[string]any{"type": "string", "description": "可选（format=ddl 生效）：目标数据库方言 ID（如 postgres/mysql/sqlite/dm/kingbase/mssql/oracle），留空沿用图方言"},
						"ddl_scope":            map[string]any{"type": "string", "enum": []string{"draft_only", "all"}, "description": "可选（format=ddl 生效）：draft_only（默认，仅导出设计态草稿表与 planned_fk）或 all（导出全部表与外键）"},
						"theme":                map[string]any{"type": "string", "enum": []string{"dark", "light"}, "description": "可选（format=svg/png/html 生效）：dark（默认）或 light（浅色文档打印版）"},
						"include_legend":       map[string]any{"type": "boolean", "description": "可选（format=svg/png/html 生效）：是否在底部附带全语义矢量图例栏（默认 false）"},
						"scenario_id":          map[string]any{"type": "string", "description": "可选：按指定业务场景 ID 或标题切片导出聚焦子图（与 view_id 二选一；仅保留该场景关联表、内部边、附着枚举卡与交集分组框，自动紧凑排版）"},
						"view_id":              map[string]any{"type": "string", "description": "可选：按指定单模型专题子视图（Saved Lens）ID 或精确名称切片导出（与 scenario_id 二选一；默认保留子视图手调坐标，无专属坐标时自动紧凑排版）"},
						"compact_slice_layout": map[string]any{"type": "boolean", "description": "可选（配合 scenario_id / view_id 生效）：是否自动紧凑重排消除大图空白带（scenario_id 默认 true；view_id 无手调坐标默认 true、有手调坐标默认 false）"},
						"include_visual_audit": map[string]any{"type": "boolean", "description": "可选（format=svg/png 生效）：是否返回画布宽高比、碰撞对、分组标题栏遮挡、边框跨压、分组溢出等视觉几何自检报告（format=png 时默认 true）"},
						"max_pixel_width":      map[string]any{"type": "integer", "description": "可选（format=png 生效）：光栅化最大像素宽度（默认 1800）"},
						"output_path":          map[string]any{"type": "string", "description": "可选：将导出产物直接保存到本机指定文件路径（本地 stdio 与 dbstudio mcp --remote 代理模式均直接落盘到客户端本机并省略大文本，大幅省 Token；原生远程 HTTP 无代理时自动转为安全下载票据）"},
						"delivery":             map[string]any{"type": "string", "enum": []string{"auto", "inline", "ticket"}, "description": "可选投递模式：auto（默认，本地写盘后省文本、远程 HTTP 超 160KB 自动转安全临时下载票据防截断省 Token）| inline（强制内联文本，受 512KB 硬限保护）| ticket（强制生成短期高熵下载链接）"},
					},
					"required": []string{"diagram_id"},
				},
			},
			Tool{
				Name:        "list_er_scenarios",
				Description: "列出指定 ER 图的一等业务场景用例（scenarios，含 steps[] 分步故事板）及实时防漂移校验报告（自动核查绑定表/列、步骤聚焦表/列、示例数据列与枚举码值、Markdown [[table.col]] 行内引用是否与当前画布发生漂移）。只读零副作用。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":     map[string]any{"type": "string", "description": "ER 图 ID（必填）"},
						"include_detail": map[string]any{"type": "boolean", "description": "可选：是否包含完整 markdown 正文、steps 与 sample_datasets 数据行（默认 true；仅看目录与漂移体检报告可传 false 省 Token）"},
					},
					"required": []string{"diagram_id"},
				},
			},
			Tool{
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
		)
		colTplActions := []string{"list"}
		colTplDesc := "查询 DBStudio 全局字段域与标准列组模板（含 5 套只读 builtin: 模板如雪花主键、审计四件套、国密三件套，及团队自定义列组；当前上下文仅开放只读 list）。"
		if allowERWrite {
			colTplActions = []string{"list", "upsert", "delete"}
			colTplDesc = "管理 DBStudio 全局字段域与标准列组模板（仅操作本地配置库，不动业务库）：支持 list（查询内置 5 套 builtin: 与团队自定义列组规范，建草稿表前建议先查对齐团队字段域）、upsert（新建或按 id 更新自定义列组模板，支持 {prefix}/{label} 占位符与 add_index 盲索引标记）、delete（删除自定义模板；内置 builtin: 只读不可改删）。"
		}
		tools = append(tools, Tool{
			Name:        "manage_er_column_templates",
			Description: colTplDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":          map[string]any{"type": "string", "enum": colTplActions, "description": "操作类型（默认 list）"},
					"category":        map[string]any{"type": "string", "enum": []string{"pk", "audit", "governance", "security", "custom"}, "description": "可选：list 时按分类过滤；upsert 时设置模板分类（默认 custom）"},
					"id":              map[string]any{"type": "string", "description": "可选（upsert 更新指定自定义模板 ID；delete 必填；禁止修改/删除 builtin: 前缀模板）"},
					"name":            map[string]any{"type": "string", "description": "模板名称（action=upsert 必填，如：行政区划双码列组）"},
					"description":     map[string]any{"type": "string", "description": "可选：模板用途说明"},
					"supports_prefix": map[string]any{"type": "boolean", "description": "可选：模板列名/注释是否包含 {prefix}/{label} 动态前缀占位符"},
					"columns": map[string]any{
						"type":        "array",
						"description": "列定义清单（action=upsert 必填，至少 1 列）",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name":           map[string]any{"type": "string"},
								"data_type":      map[string]any{"type": "string"},
								"nullable":       map[string]any{"type": "boolean"},
								"is_primary_key": map[string]any{"type": "boolean"},
								"unique":         map[string]any{"type": "boolean"},
								"auto_increment": map[string]any{"type": "boolean"},
								"default_expr":   map[string]any{"type": "string"},
								"comment":        map[string]any{"type": "string"},
								"semantic_tags":  map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"encrypted", "blind_index", "masked", "immutable", "business_key"}}},
								"add_index":      map[string]any{"type": "boolean", "description": "插入列时是否自动顺带创建普通二级索引"},
							},
							"required": []string{"name", "data_type"},
						},
					},
				},
			},
		})
	}
	if allowDBRead {
		tools = append(tools,
			Tool{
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
			Tool{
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
		)
	}

	if allowERWrite {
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
						"column_tags": map[string]any{
							"type":        "array",
							"description": "可选：为任意表（实表/外部表/草稿表）的指定列标注安全语义徽标（encrypted/blind_index/masked/immutable/business_key）",
							"items":       schemaops.ERColumnTagPatchSchema(),
						},
						"scenarios": map[string]any{
							"type":        "array",
							"description": "可选：创建 ER 图时一并写入的一等业务场景用例与多表联动示例数据（激活时前端右侧抽屉懒渲染并开启画布聚光灯）",
							"items":       schemaops.ERScenarioItemSchema(),
						},
						"views": map[string]any{
							"type":        "array",
							"description": "可选：创建 ER 图时一并定义的单模型专题子视图（Saved Lenses），底层与全量画布 100% 共享表结构，传表名/跨库自然键即可",
							"items":       ERViewInputSchema(),
						},
						"align_layout_from_diagram_id": map[string]any{"type": "string", "description": "可选：参考同构 ER 图 ID（同名表与同名分组直接继承坐标与色系，新增差异表排入右侧空白预留区，适合多微服务/演进图对齐）"},
						"sync_metadata_from": map[string]any{
							"type":        "object",
							"description": "可选：从参考同构 ER 图按严格目标表闭包自动继承共享元数据（绝不向目标图加表，且仅同步所引用表 100% 落在目标画布内的共享场景，防脏同步）",
							"properties": map[string]any{
								"diagram_id": map[string]any{"type": "string", "description": "参考源 ER 图 ID（必填）"},
								"include":    map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"column_tags", "enum_cards", "scenarios"}}, "description": "要同步的维度列表（留空默认全选三项）"},
								"overwrite":  map[string]any{"type": "boolean", "description": "目标已有同名项时是否覆盖（默认 false，增量合并）"},
							},
							"required": []string{"diagram_id"},
						},
						"avoid_overlaps": map[string]any{"type": "boolean", "description": "可选：是否启用 2D 零碰撞标注空位探测与自由便签分区归位（默认 true）"},
						"layout_mode":    map[string]any{"type": "string", "enum": []string{"auto", "grid", "manual"}, "description": "排版模式：auto（默认：分组+LR 拓扑分层+自动包框）、grid（紧凑瀑布流）、manual（纯手动坐标）"},
						"options":        EROptionsSchema(),
						"return_view":    map[string]any{"type": "string", "enum": []string{"minimal", "summary", "compact", "full"}, "description": "可选：返回 summary 视图详略级别（默认 compact）"},
						"include_bounds": map[string]any{"type": "boolean", "description": "可选：0 碰撞时是否在 diagnostics 中仍附带全量元素包围盒（默认 false 省 Token）"},
						"dry_run":        map[string]any{"type": "boolean", "description": "可选：true 时仅计算布局与返回几何/模型/场景体检报告，不落库"},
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
						"upsert_draft_tables":          map[string]any{"type": "array", "items": DraftTableItemSchema(true), "description": "可选：新增或按表名更新草稿表（支持 columns 覆盖或 upsert_columns/remove_columns 增量改列）"},
						"remove_tables":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：按表名/ID 移除表节点（自动级联清理悬挂边与分组引用）"},
						"move_or_style_nodes":          map[string]any{"type": "array", "items": NodeStyleItemSchema(), "description": "可选：仅调整表节点 position / place / width / collapsed / accent_color"},
						"column_tags":                  map[string]any{"type": "array", "items": schemaops.ERColumnTagPatchSchema(), "description": "可选：为任意表（实表/外部表/草稿表）的列批量打标或清除安全语义徽标"},
						"upsert_relations":             map[string]any{"type": "array", "items": RelationItemSchema(), "description": "可选：按 id 或自然键幂等增改弱关联/规划外键/批注线"},
						"remove_relation_ids":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：要删除的连线 ID 列表"},
						"upsert_annotations":           map[string]any{"type": "array", "items": AnnotationItemSchema(), "description": "可选：按 id 或标题幂等增改分组框/泳道/便签/徽章/枚举卡"},
						"remove_annotation_ids":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：要删除的标注 ID 或分组标题列表"},
						"upsert_scenarios":             map[string]any{"type": "array", "items": schemaops.ERScenarioItemSchema(), "description": "可选：按 id 或标题幂等增改业务场景用例与联动示例数据"},
						"remove_scenario_ids":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：按场景 ID 或标题删除场景用例"},
						"upsert_views":                 map[string]any{"type": "array", "items": ERViewInputSchema(), "description": "可选：按 id 或视图名幂等增改单模型专题子视图（Saved Lenses），支持传表名/跨库自然键与可选专属坐标"},
						"remove_view_ids":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：按子视图 ID 或精确名称移除专题子视图"},
						"align_layout_from_diagram_id": map[string]any{"type": "string", "description": "可选：参考同构 ER 图 ID 对齐同名表坐标"},
						"sync_metadata_from": map[string]any{
							"type":        "object",
							"description": "可选：从参考同构 ER 图按严格目标表闭包增量同步共享 column_tags / enum_cards / scenarios（仅同步所引用表 100% 存在于目标图的场景，绝不脏同步源图专属表或场景）",
							"properties": map[string]any{
								"diagram_id": map[string]any{"type": "string", "description": "参考源 ER 图 ID（必填）"},
								"include":    map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"column_tags", "enum_cards", "scenarios"}}, "description": "要同步的维度列表（留空默认全选三项）"},
								"overwrite":  map[string]any{"type": "boolean", "description": "目标已有同名项时是否覆盖（默认 false，增量合并）"},
							},
							"required": []string{"diagram_id"},
						},
						"avoid_overlaps": map[string]any{"type": "boolean", "description": "可选：新增/附着标注是否自动探测 0 碰撞空位（默认 true）"},
						"relayout":       map[string]any{"type": "boolean", "description": "可选：true 时对未显式固定坐标的节点重新自动排版"},
						"layout_mode":    map[string]any{"type": "string", "enum": []string{"auto", "grid", "manual"}, "description": "与 relayout=true 配合使用的排版模式"},
						"options":        EROptionsSchema(),
						"return_view":    map[string]any{"type": "string", "enum": []string{"minimal", "summary", "compact", "full"}, "description": "可选：返回 summary 视图详略级别（MCP 默认 minimal 省 Token）"},
						"include_bounds": map[string]any{"type": "boolean", "description": "可选：0 碰撞时是否在 diagnostics 中仍附带元素包围盒（默认 false）"},
						"dry_run":        map[string]any{"type": "boolean", "description": "可选：true 时仅预览变更与碰撞体检，不落库"},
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
			Tool{
				Name:        "upsert_er_scenarios",
				Description: "【本地场景文档 · 零乐观锁冲突】批量新增或按 ID/标题幂等更新 ER 图的一等业务场景用例（scenarios，支持多对多表/聚焦列绑定、GFM Markdown + [[table.col]] 行内引用、多表联动 sample_datasets 示例数据）。底层独立表存储，绝不改动主画布 updated_at_ms 乐观锁，且每次写入自动返回防漂移体检报告。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id": map[string]any{"type": "string", "description": "目标 ER 图 ID（必填）"},
						"scenarios": map[string]any{
							"type":        "array",
							"description": "待新增或幂等更新的场景用例数组（dry_run=true 且留空时表示对库内现有全部场景执行防漂移体检）",
							"items":       schemaops.ERScenarioItemSchema(),
						},
						"dry_run": map[string]any{"type": "boolean", "description": "可选：true 时仅对画布做表/列/枚举防漂移校验，不落盘"},
					},
					"required": []string{"diagram_id"},
				},
			},
			Tool{
				Name:        "delete_er_scenarios",
				Description: "【本地场景文档 · 不动业务库】批量删除指定 ER 图下的业务场景用例（支持传入场景 ID 或场景标题）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":   map[string]any{"type": "string", "description": "目标 ER 图 ID"},
						"scenario_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "要删除的场景 ID 或精确标题列表"},
					},
					"required": []string{"diagram_id", "scenario_ids"},
				},
			},
		)
	}

	if allowSchemaMigrate {
		tools = append(tools, Tool{
			Name:        "apply_er_ddl",
			Description: "【结构迁移 · schema:migrate】将 ER 图主库中的未落库草稿表、规划外键或指定漂移表按 47 方言权威 DDL 安全落库执行，并在成功后默认自动回刷转正草稿表（跨库外部只读引用表自动跳过，绝不混入主库脚本）。支持默认 scope=safe_additive、explicit_selection 精确勾选表/外键子集（后端自动按依赖拓扑重算 DDL，剥离指向未勾选草稿父表的悬空外键）、dry_run 演练及后绑定连接；若 all_sync 包含删列/重建等破坏性操作且令牌 allow_destructive=false，服务端自动拦截。",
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
		wantDiag := argBool(args, "include_diagnostics")
		wantLint := argBool(args, "include_lint")
		if wantDiag || wantLint {
			if payload, pErr := schemaops.ParseSavedERPayload(rec.PayloadJSON); pErr == nil {
				if wantDiag {
					resp["diagnostics"] = schemaops.AnalyzeERDiagnostics(payload, 0, nil, nil)
				}
				if wantLint {
					resp["lint"] = schemaops.LintERPayload(payload, schemaops.ERLintOptions{
						Driver: core.DialectId(rec.Driver),
					})
				}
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
		fmtLower := strings.ToLower(argStr(args, "format"))
		scenarioID := strings.TrimSpace(argStr(args, "scenario_id"))
		viewID := strings.TrimSpace(argStr(args, "view_id"))
		var scenarios []storage.ERScenario
		if fmtLower == "markdown" || fmtLower == "html" || fmtLower == "docx" || fmtLower == "xlsx" || scenarioID != "" || viewID != "" {
			scenarios, _ = s.store.ListERScenarios(ctx, rec.ID, access, true)
		}
		isBinaryOffice := fmtLower == "xlsx" || fmtLower == "docx"
		allowLocalOut := IsStdioContext(ctx)
		requestedOutPath := strings.TrimSpace(argStr(args, "output_path"))
		delivery := strings.ToLower(strings.TrimSpace(argStr(args, "delivery")))
		if delivery == "" {
			delivery = "auto"
		}
		var compactSlicePtr *bool
		if _, exists := args["compact_slice_layout"]; exists {
			v := argBool(args, "compact_slice_layout")
			compactSlicePtr = &v
		}
		includeAudit := argBoolDefault(args, "include_visual_audit", fmtLower == "png")

		// 远端 HTTP 模式不把 output_path 透传给服务端本地写盘（防止写服务端磁盘），而是自动转 ticket 投递；
		// 本地 stdio 导出二进制 Office 文档且未传 output_path 时自动写入本地临时目录，绝不把大块 ZIP Base64 灌入模型上下文。
		localWritePath := ""
		if allowLocalOut {
			localWritePath = requestedOutPath
			if isBinaryOffice && localWritePath == "" {
				ext := ".xlsx"
				if fmtLower == "docx" {
					ext = ".docx"
				}
				tmpDir := filepath.Join(os.TempDir(), "dbstudio-exports")
				localWritePath = filepath.Join(tmpDir, fmt.Sprintf("%s_%d%s", rec.ID, os.Getpid(), ext))
			}
		}
		omitLocalInline := allowLocalOut && localWritePath != "" && (delivery != "inline" || isBinaryOffice)

		out, err := schemaops.ExportERDiagram(rec, schemaops.ExportERDiagramOptions{
			Format:             fmtLower,
			TargetDialect:      targetDialect,
			DDLScope:           argStr(args, "ddl_scope"),
			Theme:              argStr(args, "theme"),
			IncludeLegend:      argBool(args, "include_legend"),
			Scenarios:          scenarios,
			ScenarioID:         scenarioID,
			ViewID:             viewID,
			CompactSliceLayout: compactSlicePtr,
			OutputPath:         localWritePath,
			AllowLocalOutput:   allowLocalOut,
			OmitInlineContent:  omitLocalInline,
			IncludeVisualAudit: includeAudit,
			MaxPixelWidth:      argInt(args, "max_pixel_width", 1800),
		})
		if err != nil {
			return s.toolDbError(ctx, err), true
		}

		// 远端 HTTP 模式（含原生 Streamable HTTP 与 --remote 代理）大产物/二进制 Office 文档/显式 ticket 自动走磁盘临时下载票据：
		// 彻底规避 512KB JSON 转义截断与数十万上下文 Token 消耗。
		wantTicket := false
		if !allowLocalOut && s.downloads != nil {
			if isBinaryOffice || delivery == "ticket" {
				wantTicket = true
			} else if delivery == "auto" {
				if requestedOutPath != "" {
					wantTicket = true
				} else if out.Format != "png" && len(out.Content) > DefaultInlineExportThresholdBytes {
					wantTicket = true
				}
			}
		}

		if wantTicket {
			var rawPayload []byte
			if out.Format == "png" && out.ImageBase64 != "" {
				if dec, dErr := base64.StdEncoding.DecodeString(out.ImageBase64); dErr == nil {
					rawPayload = dec
				}
			} else if out.BinaryBase64 != "" {
				if dec, dErr := base64.StdEncoding.DecodeString(out.BinaryBase64); dErr == nil {
					rawPayload = dec
				}
			}
			if len(rawPayload) == 0 {
				rawPayload = []byte(out.Content)
			}
			maxReads := 3
			if IsRemoteClientContext(ctx) {
				maxReads = 1
			}
			info, tErr := s.downloads.Put(out.Filename, out.MimeType, rawPayload, maxReads, access.UserID)
			if tErr != nil {
				return s.toolDbError(ctx, core.NewError(core.CodeInternal, tErr.Error(), tErr)), true
			}
			baseURL := ""
			if s.resolvePublicBaseURL != nil {
				baseURL = strings.TrimRight(strings.TrimSpace(s.resolvePublicBaseURL(ctx)), "/")
			}
			dlURL := "/mcp/downloads/" + info.Ticket
			if baseURL != "" {
				dlURL = baseURL + dlURL
			}
			curlFlag := "-fsSL"
			if isLikelySelfSignedURL(dlURL) {
				curlFlag = "-fsSLk"
			}
			out.Content = ""
			out.ImageBase64 = ""
			out.BinaryBase64 = ""
			out.ContentOmitted = true
			out.SizeBytes = int(info.SizeBytes)
			out.SHA256 = info.SHA256
			out.DownloadTicket = info.Ticket
			out.DownloadURL = dlURL
			out.DownloadExpiresInSeconds = info.ExpiresInSeconds
			targetFile := out.Filename
			if requestedOutPath != "" {
				targetFile = requestedOutPath
			}
			out.DownloadCommand = fmt.Sprintf("curl %s '%s' -o '%s'", curlFlag, dlURL, targetFile)
			if requestedOutPath != "" && !IsRemoteClientContext(ctx) {
				out.Warnings = append(out.Warnings, fmt.Sprintf("当前为远端 HTTP 直连模式，服务端不会写入本机 %q；已生成 5 分钟有效高熵下载票据，可执行 download_command 一键落盘，或改用 dbstudio mcp --remote 自动本机直写。", requestedOutPath))
			}
			return toolJSON(out), true
		}

		if out.Format == "png" && out.ImageBase64 != "" {
			imgB64 := out.ImageBase64
			out.ImageBase64 = ""
			metaRes := toolJSON(out)
			blocks := make([]ContentBlock, 0, 2)
			blocks = append(blocks, ContentBlock{
				Type:     "image",
				Data:     imgB64,
				MimeType: "image/png",
			})
			blocks = append(blocks, metaRes.Content...)
			return CallToolResult{Content: blocks}, true
		}
		return toolJSON(out), true

	case "list_er_scenarios":
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		did := argStr(args, "diagram_id")
		if did == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		includeDetail := argBoolDefault(args, "include_detail", true)
		items, report, err := s.schemaOps.ListERScenariosWithValidation(ctx, did, includeDetail, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		return toolJSON(map[string]any{
			"diagram_id": did,
			"count":      len(items),
			"scenarios":  items,
			"validation": report,
		}), true

	case "upsert_er_scenarios":
		_, allowERW, _ := s.effectiveWriteCapabilities(ctx)
		if !allowERW {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文未授予 ER 图本地写权限", nil)), true
		}
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		var req struct {
			DiagramID string               `json:"diagram_id"`
			Scenarios []storage.ERScenario `json:"scenarios"`
			DryRun    bool                 `json:"dry_run"`
		}
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err)), true
		}
		if strings.TrimSpace(req.DiagramID) == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)), true
		}
		res, err := s.schemaOps.UpsertERScenarios(ctx, req.DiagramID, req.Scenarios, req.DryRun, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		if !res.DryRun && s.store != nil {
			if rec, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access); gErr == nil {
				s.notifyERChanged(ERChangeEvent{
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
		return toolJSON(res), true

	case "delete_er_scenarios":
		_, allowERW, _ := s.effectiveWriteCapabilities(ctx)
		if !allowERW {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文未授予 ER 图本地写权限", nil)), true
		}
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil)), true
		}
		var req struct {
			DiagramID   string   `json:"diagram_id"`
			ScenarioIDs []string `json:"scenario_ids"`
		}
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err)), true
		}
		if strings.TrimSpace(req.DiagramID) == "" || len(req.ScenarioIDs) == 0 {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id 或 scenario_ids", nil)), true
		}
		removed, ts, err := s.schemaOps.DeleteERScenarios(ctx, req.DiagramID, req.ScenarioIDs, access)
		if err != nil {
			return s.toolDbError(ctx, err), true
		}
		if removed > 0 && s.store != nil {
			if rec, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access); gErr == nil {
				s.notifyERChanged(ERChangeEvent{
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
		return toolJSON(map[string]any{
			"diagram_id":              req.DiagramID,
			"deleted_count":           removed,
			"scenarios_updated_at_ms": ts,
		}), true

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

	case "manage_er_column_templates":
		action := strings.ToLower(strings.TrimSpace(argStr(args, "action")))
		if action == "" {
			action = "list"
		}
		switch action {
		case "list":
			if err := s.requireScope(ctx, "manage_er_column_templates", storage.ScopeDBRead, storage.ScopeWorkspaceWrite); err != nil {
				return s.toolDbError(ctx, err), true
			}
			var items []storage.ERColumnTemplate
			var err error
			if s.store != nil {
				items, err = s.store.ListERColumnTemplates(ctx, access)
				if err != nil {
					return s.toolDbError(ctx, err), true
				}
			} else {
				items = storage.BuiltinERColumnTemplates()
			}
			wantCat := strings.ToLower(strings.TrimSpace(argStr(args, "category")))
			if wantCat != "" {
				filtered := make([]storage.ERColumnTemplate, 0, len(items))
				for _, it := range items {
					if strings.EqualFold(it.Category, wantCat) {
						filtered = append(filtered, it)
					}
				}
				items = filtered
			}
			return toolJSON(map[string]any{
				"count":     len(items),
				"templates": items,
			}), true

		case "upsert":
			if err := s.requireScope(ctx, "manage_er_column_templates", storage.ScopeWorkspaceWrite); err != nil {
				return s.toolDbError(ctx, err), true
			}
			if s.store == nil {
				return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
			}
			var req storage.ERColumnTemplate
			if err := decodeToolArgs(args, &req); err != nil {
				return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析标准列组模板参数失败: "+err.Error(), err)), true
			}
			saved, err := s.store.UpsertERColumnTemplate(ctx, req, access)
			if err != nil {
				return s.toolDbError(ctx, err), true
			}
			return toolJSON(map[string]any{
				"status":   "saved",
				"template": saved,
			}), true

		case "delete":
			if err := s.requireScope(ctx, "manage_er_column_templates", storage.ScopeWorkspaceWrite); err != nil {
				return s.toolDbError(ctx, err), true
			}
			if s.store == nil {
				return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil)), true
			}
			id := strings.TrimSpace(argStr(args, "id"))
			if id == "" {
				return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "删除标准列组模板时缺少参数 id", nil)), true
			}
			if err := s.store.DeleteERColumnTemplate(ctx, id, access); err != nil {
				return s.toolDbError(ctx, err), true
			}
			return toolJSON(map[string]any{
				"status":  "deleted",
				"deleted": true,
				"id":      id,
			}), true

		default:
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "未知 action: "+action+"（支持 list / upsert / delete）", nil)), true
		}

	case "create_er_diagram":
		_, allowERW, _ := s.effectiveWriteCapabilities(ctx)
		if !allowERW {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文未授予 ER 图本地画布写权限", nil)), true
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
		_, allowERW, _ := s.effectiveWriteCapabilities(ctx)
		if !allowERW {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文未授予 ER 图本地画布写权限", nil)), true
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
		if strings.TrimSpace(req.ReturnView) == "" {
			req.ReturnView = "minimal"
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
		_, allowERW, _ := s.effectiveWriteCapabilities(ctx)
		if !allowERW {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文未授予 ER 图本地画布写权限", nil)), true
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
		_, allowERW, _ := s.effectiveWriteCapabilities(ctx)
		if !allowERW {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文未授予 ER 图本地画布写权限", nil)), true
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
		if err := s.requireScope(ctx, "apply_er_ddl", storage.ScopeSchemaMigrate); err != nil {
			return s.toolDbError(ctx, err), true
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
		targetCID := strings.TrimSpace(req.ConnID)
		if targetCID == "" && s.store != nil {
			if rec, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access); gErr == nil {
				targetCID = strings.TrimSpace(rec.ConnID)
			}
		}
		if targetCID != "" {
			if _, _, cErr := s.checkConnAccess(ctx, targetCID, true); cErr != nil {
				return s.toolDbError(ctx, cErr), true
			}
		} else {
			caps := s.resolveCapabilities(ctx)
			if !caps.SchemaMigrate {
				return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前上下文缺少 schema:migrate 权限，禁止将 ER 图 DDL 落库执行", nil)), true
			}
		}
		if !req.DryRun && strings.EqualFold(strings.TrimSpace(req.Scope), "all_sync") {
			if diffRep, dErr := s.schemaOps.DiffERWithDB(ctx, req.DiagramID, access); dErr == nil {
				for _, td := range diffRep.TableDiffs {
					if td.HasDestructive || td.RequiresRebuild {
						if err := s.checkDestructiveAllowed(ctx, "apply_er_ddl(scope=all_sync) 包含删列或整表重建等破坏性漂移表 "+td.Table); err != nil {
							return s.toolDbError(ctx, err), true
						}
						break
					}
				}
			}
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
	case json.Number:
		if iv, err := x.Int64(); err == nil {
			return iv
		}
		if fv, err := x.Float64(); err == nil {
			return int64(fv)
		}
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	}
	return fallback
}
