package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/schemaops"
)

func (s *Server) listPrompts() []Prompt {
	return []Prompt{
		{
			Name:        "er-full-lifecycle",
			Description: "全流程闭环工作流：从零建连/建库/建表到 ER 建模、落库转正与架构文档导出（也支持从已有连接/库/表任意中间环节切入）",
			Arguments: []PromptArgument{
				{Name: "goal", Description: "业务场景或建库建表建模目标", Required: false},
				{Name: "conn_id", Description: "可选：已有连接 ID（留空则自动列出当前可见连接）", Required: false},
				{Name: "database", Description: "可选：目标数据库名", Required: false},
				{Name: "schema", Description: "可选：目标模式名", Required: false},
			},
		},
		{
			Name:        "er-from-codebase",
			Description: "结合项目代码（ORM/Entity/SQL）与线上实库自省，生成带业务弱关联、分层泳道与枚举字典的完整 ER 关系图",
			Arguments: []PromptArgument{
				{Name: "conn_id", Description: "可选：数据库连接 ID", Required: false},
				{Name: "database", Description: "可选：数据库名", Required: false},
				{Name: "schema", Description: "可选：模式名", Required: false},
				{Name: "focus", Description: "可选：聚焦的业务模块或表前缀", Required: false},
			},
		},
		{
			Name:        "er-design-blueprint",
			Description: "需求设计阶段纯离线 ER 蓝图建模（无需提前建库，支持草稿表、planned_fk、logical 弱关联、枚举卡、碰撞体检与 DDL 导出）",
			Arguments: []PromptArgument{
				{Name: "domain", Description: "业务领域名称（如：订单与清结算系统）", Required: false},
				{Name: "dialect", Description: "可选：目标数据库方言 ID（如 postgres / mysql / dm / sqlite）", Required: false},
			},
		},
		{
			Name:        "er-cross-db-architecture",
			Description: "跨微服务 / 跨数据库 / 数仓分层 ER 架构方案设计（通过 external_tables 引入多库只读引用表 + 主库草稿表 + 业务弱关联 + 横向泳道）",
			Arguments: []PromptArgument{
				{Name: "goal", Description: "跨库架构或微服务联调设计目标（如：订单库联动用户中心与支付库设计方案）", Required: false},
				{Name: "primary_conn_id", Description: "可选：需要新建表落库的主连接 ID（纯全景梳理可留空）", Required: false},
				{Name: "primary_database", Description: "可选：主数据库名", Required: false},
			},
		},
		{
			Name:        "er-audit-and-polish",
			Description: "对已有 ER 图执行几何碰撞体检、隐式关联推理、与实库漂移巡检、局部精修并导出多格式交付物",
			Arguments: []PromptArgument{
				{Name: "diagram_id", Description: "已保存的 ER 图 ID（留空则先调用 list_er_diagrams）", Required: false},
			},
		},
	}
}

func (s *Server) getPrompt(ctx context.Context, name string, rawArgs map[string]any) (GetPromptResult, error) {
	strArg := func(k string) string {
		if rawArgs == nil {
			return ""
		}
		v, ok := rawArgs[k]
		if !ok || v == nil {
			return ""
		}
		if sv, ok := v.(string); ok {
			return strings.TrimSpace(sv)
		}
		return strings.TrimSpace(fmt.Sprint(v))
	}

	// 动态附带当前可见前 10 个脱敏连接，减少模型额外摸索轮次
	connSnippet := s.formatVisibleConnectionsSnippet(ctx, 10)
	permNotice := s.formatPermissionNotice()

	switch name {
	case "er-full-lifecycle":
		goal := strArg("goal")
		connID := strArg("conn_id")
		dbName := strArg("database")
		schName := strArg("schema")

		var sb strings.Builder
		sb.WriteString("请使用 DBStudio MCP 工具完成端到端数据库建模/运维闭环任务。\n\n")
		sb.WriteString(permNotice + "\n\n")
		if goal != "" {
			sb.WriteString("【业务目标】" + goal + "\n")
		}
		if connID != "" || dbName != "" || schName != "" {
			sb.WriteString(fmt.Sprintf("【已给定上下文】conn_id=%q database=%q schema=%q\n", connID, dbName, schName))
		}
		sb.WriteString("\n【标准执行路由（可从任意中间环节切入）】\n")
		sb.WriteString("1. 探查现有资产：先调用 `list_connections` / `list_er_diagrams` 确认已有连接与图纸，避免重复创建；如需核验连接状态，调用 `test_connection(conn_id)`。\n")
		if s.allowWrite {
			sb.WriteString("2. 建连与建库（按需）：如需新连接，调用 `save_connection`（默认自动测活）；如需新建库/模式，调用 `create_database_or_schema(dry_run=true)` 预览后再执行（PG 建库自动走维护库，SQLite/Oracle/达梦会自动返回准确引导）。\n")
		} else {
			sb.WriteString("2. 当前为只读数据库模式：无法修改连接或执行建库/建表，可直接跳到步骤 3 进行纯设计态 ER 蓝图建模并导出 DDL 交由用户执行。\n")
		}
		sb.WriteString("3. 构图与演练：先用 `create_er_diagram(dry_run=true)` 融合在线自省表 (`introspect_tables`)、跨库上游只读引用表 (`external_tables`) 与未落库草稿表 (`draft_tables`)、弱关联 (`relation_kind=\"logical\"`)、规划外键 (`planned_fk`)、分组框 (`groupZone`) 与枚举卡 (`enumCard`)，检查返回的 `diagnostics`（碰撞/越界/孤立表/重名歧义/拼错列）无误后再 `dry_run=false` 落盘。\n")
		if s.allowWrite {
			sb.WriteString("4. 安全落库与自动转正：对包含草稿表或规划外键的 ER 图，先调用 `diff_er_with_db` / `apply_er_ddl(diagram_id, dry_run=true)` 核对安全增量 DDL（默认 `scope=\"safe_additive\"`，自动跳过跨库外部引用表；亦可传 `explicit_selection=true` + `selected_table_ids` + `selected_fk_edge_ids` 精确子集落库），确认后 `dry_run=false` 一键落库并自动 `refresh_from_db` 转正草稿表。\n")
			sb.WriteString("5. 补充 SQL 或验证：如需批量执行自定义 DDL/种子数据，调用 `execute_sql`（支持按方言拆多语句并逐条反馈），完成后用 `run_readonly_sql` 验证。\n")
		}
		sb.WriteString("6. 交付产物：按需调用 `export_er_diagram` 导出 `mermaid` / `svg` / `ddl` / `markdown`（含数据字典与枚举字典），并向用户汇总关键表数、关系数与 Web 端实时可查看的 ER 图名称。\n")
		if connSnippet != "" {
			sb.WriteString("\n" + connSnippet)
		}
		return GetPromptResult{
			Description: "DBStudio 全流程数据库建连/建库/建模/落库闭环 SOP",
			Messages: []PromptMessage{{
				Role:    "user",
				Content: ContentBlock{Type: "text", Text: sb.String()},
			}},
		}, nil

	case "er-from-codebase":
		connID := strArg("conn_id")
		dbName := strArg("database")
		schName := strArg("schema")
		focus := strArg("focus")

		var sb strings.Builder
		sb.WriteString("请结合当前代码库（ORM 模型/DTO/SQL 迁移/枚举常量）与 DBStudio 数据库实库自省，构建一张面向研发与评审的高质量 ER 关系图。\n\n")
		sb.WriteString(permNotice + "\n\n")
		if connID != "" || dbName != "" || schName != "" || focus != "" {
			sb.WriteString(fmt.Sprintf("【目标范围】conn_id=%q database=%q schema=%q focus=%q\n\n", connID, dbName, schName, focus))
		}
		sb.WriteString("【推荐步骤】\n")
		sb.WriteString("1. 调用 `list_tables` 摸清实库表清单；对重点表可按需调用 `describe_table`。\n")
		sb.WriteString("2. 调用 `infer_er_relations` 获取确定性候选隐式关联（如 `user_id -> users.id`），并与项目代码中的实体关联、服务调用、软外键交叉印证。\n")
		sb.WriteString("3. 调用 `create_er_diagram`：\n")
		sb.WriteString("   - 实库已存在的表走 `introspect_tables`（保留全部权威列与物理外键）；微服务跨库上游表走 `external_tables` 只读引入并用 `<db>.<table>` 自然键引用；\n")
		sb.WriteString("   - 业务代码维护但数据库无外键的关系，添加为 `relation_kind: \"logical\"` 并注明 `cardinality` 与 `note`；\n")
		sb.WriteString("   - 按领域用 `groupZone`（可选 `zone_style: \"lane\"` 横向分层泳道）将核心表归组，给核心表设置表头色标 `accent_color`；\n")
		sb.WriteString("   - 将关键状态码/类型字典提取为 `enumCard` 并用 `attach_to: \"表名.列名\"` 锚定到对应字段。\n")
		sb.WriteString("4. 检查返回的 `diagnostics`：若存在节点重叠或分组溢出，通过 `update_er_diagram` 微调 `move_or_style_nodes` 或开启 `relayout: true`。\n")
		sb.WriteString("5. 用 `export_er_diagram(format=\"markdown\")` 输出架构设计说明书供团队评审。\n")
		if connSnippet != "" {
			sb.WriteString("\n" + connSnippet)
		}
		return GetPromptResult{
			Description: "结合代码与实库自省生成含业务弱关联与枚举字典的 ER 图",
			Messages: []PromptMessage{{
				Role:    "user",
				Content: ContentBlock{Type: "text", Text: sb.String()},
			}},
		}, nil

	case "er-design-blueprint":
		domain := strArg("domain")
		targetDialect := strArg("dialect")
		if targetDialect == "" {
			targetDialect = "postgres"
		}

		var sb strings.Builder
		sb.WriteString("请在需求设计阶段创建一张纯设计态 ER 蓝图（无需预先绑定数据库连接，随时可后绑并一键落库）。\n\n")
		sb.WriteString(permNotice + "\n\n")
		if domain != "" {
			sb.WriteString("【业务领域】" + domain + "\n")
		}
		sb.WriteString("【目标方言】" + targetDialect + "（可随时导出为 DBStudio 支持的 47 种方言 DDL）\n\n")
		sb.WriteString("【建模规范】\n")
		sb.WriteString("1. 调用 `create_er_diagram(dry_run=true)`：\n")
		sb.WriteString("   - 不传 `conn_id`，传入 `driver: \"" + targetDialect + "\"`；\n")
		sb.WriteString("   - 通过 `draft_tables` 定义全部核心表（主键、类型、可空、默认值、注释、索引与 `accent_color` 色标）；\n")
		sb.WriteString("   - 强一致约束标为 `relation_kind: \"planned_fk\"`（导出 DDL 时会自动生成权威外键），跨服务/高并发弱关联标为 `relation_kind: \"logical\"`（仅画布与文档展示，不生成物理外键）；\n")
		sb.WriteString("   - 用 `groupZone` 分清业务域，用 `enumCard`（`attach_to: \"table.col\"`）沉淀状态机枚举；\n")
		sb.WriteString("   - 可设 `options.notation: \"crowsfoot\"` 开启专业鸦足记法。\n")
		sb.WriteString("2. 审核 `diagnostics` 确认零重叠、零拼错列名、零意外孤立表后，以 `dry_run=false` 保存。\n")
		sb.WriteString("3. 调用 `export_er_diagram` 分别产出 `ddl` 与 `markdown` 评审文档。\n")
		return GetPromptResult{
			Description: "设计阶段纯离线 ER 蓝图建模 SOP",
			Messages: []PromptMessage{{
				Role:    "user",
				Content: ContentBlock{Type: "text", Text: sb.String()},
			}},
		}, nil

	case "er-cross-db-architecture":
		goal := strArg("goal")
		primaryConnID := strArg("primary_conn_id")
		primaryDB := strArg("primary_database")
		var sb strings.Builder
		sb.WriteString("请使用 DBStudio MCP 工具构建一张高可读性的跨数据库 / 跨微服务 ER 架构设计图。\n\n")
		sb.WriteString(permNotice + "\n\n")
		if goal != "" {
			sb.WriteString("【跨库设计目标】" + goal + "\n")
		}
		if primaryConnID != "" || primaryDB != "" {
			sb.WriteString(fmt.Sprintf("【主落库作用域】primary_conn_id=%q primary_database=%q\n", primaryConnID, primaryDB))
		}
		sb.WriteString("\n【跨库 ER 构图最佳实践 SOP】\n")
		sb.WriteString("1. 摸清多库资产：依次调用 `list_connections` → `list_databases` → `list_tables` 确认各业务库表清单（严禁凭记忆猜表名）。\n")
		sb.WriteString("2. 确定图纸模式：\n")
		sb.WriteString("   - **混合落库设计图**：存在明确待新建表的主库时，顶层传 `conn_id`/`database`，本库实表用 `introspect_tables`、本库新表用 `draft_tables`，其他库依赖表通过 `external_tables` 只读引入（后续 `apply_er_ddl` 只操作主库，自动跳过外部引用表）。\n")
		sb.WriteString("   - **平等全景架构图**：纯梳理多微服务/数仓多库关系无需落库时，省略顶层 `conn_id`，全部来源表通过多组 `external_tables` 引入（每组显式传 `conn_id` 与 `database`）。\n")
		sb.WriteString("3. 自然键防歧义规范：\n")
		sb.WriteString("   - 在 `relations`、`annotations.members`、`node_styles`、`attach_to` 中，跨库表优先使用 `<db>.<table>`（不同连接连库名也相同时用 `<conn_name>.<db>.<table>`），主库表重名时用 `<primary_db>.<table>` 或 `local.<table>`。\n")
		sb.WriteString("   - 跨库关系一律设为 `relation_kind: \"logical\"`（业务弱关联，紫色虚线），并按微服务或数仓分层建 `groupZone`（推荐 `zone_style: \"lane\"` 横向泳道）。\n")
		sb.WriteString("4. 查漏与演练：先 `create_er_diagram(dry_run=true)` 过碰撞与重名歧义检查，落盘后可调用 `infer_er_relations(diagram_id)` 补全遗漏跨库弱关联，最后用 `export_er_diagram(format=\"markdown\")` 输出架构设计评审文档。\n")
		if connSnippet != "" {
			sb.WriteString("\n" + connSnippet)
		}
		return GetPromptResult{
			Description: "跨微服务 / 跨数据库 ER 架构方案设计 SOP",
			Messages: []PromptMessage{{
				Role:    "user",
				Content: ContentBlock{Type: "text", Text: sb.String()},
			}},
		}, nil

	case "er-audit-and-polish":
		diagramID := strArg("diagram_id")
		var sb strings.Builder
		sb.WriteString("请对已保存的 DBStudio ER 图执行全面体检、漂移核对、视觉精修并产出交付报告。\n\n")
		sb.WriteString(permNotice + "\n\n")
		if diagramID != "" {
			sb.WriteString("【目标 ER 图 ID】" + diagramID + "\n")
			if s.store != nil {
				if rec, err := s.store.GetERDiagramForAccess(ctx, diagramID, s.accessContext(ctx)); err == nil {
					view := schemaops.SummarizeERDiagram(rec, "summary")
					if b, mErr := json.MarshalIndent(view, "", "  "); mErr == nil {
						sb.WriteString("\n【当前图纸精简拓扑快照】\n```json\n" + string(b) + "\n```\n")
					}
				}
			}
		} else {
			sb.WriteString("请先调用 `list_er_diagrams` 定位要体检的 ER 图 ID。\n")
		}
		sb.WriteString("\n【体检与精修清单】\n")
		sb.WriteString("1. 调用 `get_er_diagram(diagram_id, view=\"compact\", include_diagnostics=true)`，记录 `updated_at_ms` 乐观锁与几何碰撞/越界/孤立表问题。\n")
		sb.WriteString("2. 若已绑定连接，调用 `diff_er_with_db(diagram_id)` 核查主库草稿表与实库的结构漂移（关注 `has_destructive` 高危项）及待落库规划外键（跨库外部引用表会自动跳过并列于 `skipped_external_tables`）。\n")
		sb.WriteString("3. 调用 `infer_er_relations(diagram_id=...)` 排查遗漏的隐式业务关联。\n")
		sb.WriteString("4. 使用 `update_er_diagram`（传入 `expected_updated_at_ms` 与清晰的 `change_summary`）增量修正坐标、分组、色标、枚举卡或补全关系（不会破坏已有人工排版，修改前系统自动留档可随时 `rollback_er_diagram`）。\n")
		sb.WriteString("5. 确认 `diagnostics` 零碰撞后，按需调用 `export_er_diagram` 输出最终交付物。\n")
		return GetPromptResult{
			Description: "已有 ER 图几何体检、漂移巡检与视觉精修 SOP",
			Messages: []PromptMessage{{
				Role:    "user",
				Content: ContentBlock{Type: "text", Text: sb.String()},
			}},
		}, nil

	default:
		return GetPromptResult{}, fmt.Errorf("未知 Prompt 模板: %s", name)
	}
}

func (s *Server) formatPermissionNotice() string {
	dbLine := "- 数据库权限：**只读安全模式**（仅允许元数据自省、测活已有连接、执行计划与只读 SELECT；不可新建连接、建库、写 SQL 或直接落库 DDL）"
	if s.allowWrite {
		dbLine = "- 数据库权限：**完整读写模式（--allow-write）**（允许 `save_connection`、`test_connection`、`create_database_or_schema`、`execute_sql`、`apply_er_ddl`）"
	}
	erLine := "- ER 画布权限：**允许建模**（`create/update/delete/rollback_er_diagram` 仅写入 DBStudio 本地画布，绝不改动业务库）"
	if !s.allowERWrite {
		erLine = "- ER 画布权限：**只读浏览**（当前禁用了 ER 画布写入）"
	}
	return "【当前会话权限边界】\n" + dbLine + "\n" + erLine
}

func (s *Server) formatVisibleConnectionsSnippet(ctx context.Context, maxItems int) string {
	conns, err := s.filteredConnections(ctx)
	if err != nil || len(conns) == 0 {
		return "【当前可见连接】暂无已保存连接。"
	}
	limit := len(conns)
	if limit > maxItems {
		limit = maxItems
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("【当前可见数据库连接（共 %d 个，展示前 %d 个）】\n", len(conns), limit))
	for i := 0; i < limit; i++ {
		c := conns[i]
		target := c.Database
		if c.Driver == "sqlite" && c.FilePath != "" {
			target = c.FilePath
		}
		sb.WriteString(fmt.Sprintf("- conn_id=`%s` | name=%q | driver=%s | db=%q\n", c.ConnID, c.Name, c.Driver, target))
	}
	return sb.String()
}
