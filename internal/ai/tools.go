package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ToolTrace 记录一次 AI 自动调用只读工具的输入与输出摘要（前端可折叠审查，全过程透明可控）
type ToolTrace struct {
	ToolName  string `json:"tool_name"`
	Arguments string `json:"arguments"`
	Summary   string `json:"summary"`
	Blocked   bool   `json:"blocked,omitempty"`
}

// buildConnectionAssistTools 声明无需绑定已有数据库会话即可使用的建连提案工具
func buildConnectionAssistTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "propose_connection",
			Description: "当用户希望新建或添加数据库连接时调用此工具，生成结构化连接草稿供前端弹窗预填并由用户人工确认保存（禁止包含密码）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":      map[string]any{"type": "string", "description": "建议的连接显示名称"},
					"driver":    map[string]any{"type": "string", "description": "驱动方言 ID，如 postgres/mysql/mariadb/mssql/oracle/sqlite/dm/kingbase/opengauss/clickhouse"},
					"host":      map[string]any{"type": "string", "description": "数据库主机 IP 或域名"},
					"port":      map[string]any{"type": "integer", "description": "数据库端口"},
					"username":  map[string]any{"type": "string", "description": "数据库用户名"},
					"database":  map[string]any{"type": "string", "description": "默认数据库名或服务名"},
					"file_path": map[string]any{"type": "string", "description": "SQLite 文件路径"},
					"ssl_mode":  map[string]any{"type": "string", "description": "SSL 模式：disable/prefer/require/verify-ca/verify-full"},
					"group":     map[string]any{"type": "string", "description": "分组名称（如 生产/测试/开发）"},
					"ssh_host":  map[string]any{"type": "string", "description": "可选 SSH 跳板机地址"},
					"ssh_port":  map[string]any{"type": "integer", "description": "可选 SSH 端口（默认 22）"},
					"ssh_user":  map[string]any{"type": "string", "description": "可选 SSH 用户名"},
					"ssh_auth":  map[string]any{"type": "string", "description": "可选 SSH 认证方式：password 或 key"},
					"summary":   map[string]any{"type": "string", "description": "一句中文摘要"},
				},
				"required": []string{"driver"},
			},
		},
	}
}

// buildERAssistTools 声明 ER 语义读取（助力无外键 NL2SQL）与本地画布建模工具
func buildERAssistTools(canCompose bool) []ToolDef {
	tools := []ToolDef{
		{
			Name:        "get_er_semantics",
			Description: "读取当前数据库连接/模式（或指定 diagram_id）已保存 ER 图里的表关系语义（尤其包含无物理外键的业务弱关联与业务批注），显著提升多表 JOIN 与业务理解准确率（只读安全操作）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id": map[string]any{"type": "string", "description": "可选：指定 ER 图 ID；留空自动匹配当前连接/数据库/模式下的最新 ER 图"},
				},
			},
		},
		{
			Name:        "list_er_diagrams",
			Description: "列出当前可见的已保存 ER 关系图清单（只读）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"keyword": map[string]any{"type": "string", "description": "可选搜索关键词"},
				},
			},
		},
		{
			Name:        "infer_er_relations",
			Description: "基于表名前缀/单复数词干、主键匹配、注释线索与类型族兼容，确定性推荐候选隐式业务关联（只读，不改图或库）。可传 diagram_id 推理画布，或留空直接对当前连接/模式自省推理。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id":     map[string]any{"type": "string", "description": "可选：对已有 ER 图推理候选关联"},
					"schema":         map[string]any{"type": "string", "description": "可选：覆盖当前模式名"},
					"tables":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：限定表清单"},
					"min_confidence": map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}},
				},
			},
		},
		{
			Name:        "diff_er_with_db",
			Description: "将已保存 ER 设计蓝图（草稿表、实表快照与 planned_fk 规划外键）与绑定数据库当前实库逐表比对，返回未建草稿表、结构漂移与权威对齐 DDL（只读零副作用）。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"diagram_id": map[string]any{"type": "string", "description": "ER 图 ID（必填）"},
				},
				"required": []string{"diagram_id"},
			},
		},
	}
	if canCompose {
		tools = append(tools,
			Tool{
				Name:        "create_er_diagram",
				Description: "新建并自动排版保存单库或跨库 ER 关系图（仅写本地画布，绝不改动业务数据库）。支持自省主库表、通过 external_tables 引入其他连接/其他数据库的只读外部引用表（省略顶层 conn_id 可建多微服务平等跨库全景图）、定义设计态草稿表 draft_tables、标注跨库/同库业务弱关联(logical)与规划外键(planned_fk)、分组泳道/枚举字典卡 annotations、表头色标与鸦足记法。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":              map[string]any{"type": "string", "description": "ER 图名称"},
						"description":       map[string]any{"type": "string", "description": "用途说明"},
						"conn_id":           map[string]any{"type": "string", "description": "可选：绑定的主连接 ID（纯设计图或无主库跨连接全景图可留空）"},
						"database":          map[string]any{"type": "string", "description": "可选：主数据库名"},
						"schema":            map[string]any{"type": "string", "description": "可选：主默认模式名"},
						"driver":            map[string]any{"type": "string", "description": "可选：目标数据库方言 ID"},
						"introspect_all":    map[string]any{"type": "boolean", "description": "是否自省主库当前模式全部物理表"},
						"introspect_tables": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：指定自省的主库表清单"},
						"external_tables":   map[string]any{"type": "array", "items": schemaops.ERExternalTableSourceItemSchema(), "description": "可选：跨库/跨连接外部只读引用表源列表（同实例跨库可留空 conn_id；introspect_all 默认 false 防误拉大库）"},
						"draft_tables":      map[string]any{"type": "array", "items": schemaops.ERDraftTableItemSchema(false), "description": "可选：设计阶段草稿表列表"},
						"relations":         map[string]any{"type": "array", "items": schemaops.ERRelationItemSchema(), "description": "可选：业务弱关联(logical)或规划外键(planned_fk)；跨库表建议用 <db>.<table> 或 local.<table> 消歧"},
						"annotations":       map[string]any{"type": "array", "items": schemaops.ERAnnotationItemSchema(), "description": "可选：分组框/横向泳道/枚举卡/便签/图形"},
						"node_styles":       map[string]any{"type": "array", "items": schemaops.ERNodeStyleItemSchema(), "description": "可选：表坐标/色标/宽/折叠态"},
						"layout_mode":       map[string]any{"type": "string", "enum": []string{"auto", "grid", "manual"}},
						"options":           schemaops.EROptionsSchema(),
						"dry_run":           map[string]any{"type": "boolean", "description": "可选：true 时仅预览排版与体检报告，不落库"},
					},
					"required": []string{"name"},
				},
			}.toToolDef(),
			ToolDef{
				Name:        "update_er_diagram",
				Description: "增量修改已有 ER 关系图（默认保留已有坐标，不动业务数据库）。可增删改草稿表、通过 add_external_tables 引入跨库外部只读引用表、增量 refresh_from_db、增改弱关联/分组泳道/枚举卡/色标或调整节点位置。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"diagram_id":            map[string]any{"type": "string", "description": "已有 ER 图 ID"},
						"change_summary":        map[string]any{"type": "string", "description": "可选：修订摘要"},
						"name":                  map[string]any{"type": "string"},
						"refresh_from_db":       map[string]any{"type": "boolean", "description": "可选：true 时仅增量回源刷新画布已有表（含多源外部表）"},
						"add_introspect_tables": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"add_external_tables":   map[string]any{"type": "array", "items": schemaops.ERExternalTableSourceItemSchema()},
						"upsert_draft_tables":   map[string]any{"type": "array", "items": schemaops.ERDraftTableItemSchema(true)},
						"remove_tables":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"move_or_style_nodes":   map[string]any{"type": "array", "items": schemaops.ERNodeStyleItemSchema()},
						"upsert_relations":      map[string]any{"type": "array", "items": schemaops.ERRelationItemSchema()},
						"remove_relation_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"upsert_annotations":    map[string]any{"type": "array", "items": schemaops.ERAnnotationItemSchema()},
						"remove_annotation_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"relayout":              map[string]any{"type": "boolean"},
						"options":               schemaops.EROptionsSchema(),
						"dry_run":               map[string]any{"type": "boolean"},
					},
					"required": []string{"diagram_id"},
				},
			},
		)
	}
	return tools
}

// buildSchemaDiscoveryTools 声明受多账号权限保护的跨连接/跨库只读 Schema 探查工具（零业务行数据、零凭据暴露，支撑跨库 ER 方案设计）
func buildSchemaDiscoveryTools() []ToolDef {
	return []ToolDef{
		{
			Name:        "list_connections",
			Description: "列出当前账号有权访问的数据库连接摘要（严格脱敏，仅返回 conn_id/name/driver/database/group，不含密码或主机地址；用于跨连接 ER 拼图探查）",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "list_databases",
			Description: "列出指定数据库连接（留空用当前连接）下的数据库名列表（只读 Schema 探查，零业务行数据）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id": map[string]any{"type": "string", "description": "可选：连接 ID（来自 list_connections；留空用当前连接）"},
				},
			},
		},
		{
			Name:        "list_tables",
			Description: "列出指定连接/数据库/模式下的所有表和视图名及注释（只读安全操作；留空 conn_id/database 默认查当前会话）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "可选：目标连接 ID（跨连接只读 Schema 探查）"},
					"database": map[string]any{"type": "string", "description": "可选：目标数据库名（跨库只读 Schema 探查）"},
					"schema":   map[string]any{"type": "string", "description": "可选模式名（留空用目标库默认模式）"},
				},
			},
		},
		{
			Name:        "describe_table",
			Description: "查看指定表的完整列定义、数据类型、是否可空、主键、索引和外键约束（只读安全操作；支持可选 conn_id/database 跨库查表结构）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"table":    map[string]any{"type": "string", "description": "要查询的表名"},
					"conn_id":  map[string]any{"type": "string", "description": "可选：目标连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选：目标数据库名"},
					"schema":   map[string]any{"type": "string", "description": "可选模式名"},
				},
				"required": []string{"table"},
			},
		},
	}
}

type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
}

func (t Tool) toToolDef() ToolDef {
	return ToolDef{Name: t.Name, Description: t.Description, Parameters: t.Parameters}
}

// buildDatabaseTools 声明仅限当前打开数据库会话的执行计划与受限只读查数工具（严禁跨连接查行数据）
func buildDatabaseTools(privacyMode string) []ToolDef {
	tools := []ToolDef{
		{
			Name:        "explain_sql",
			Description: "对只读 SQL 运行非破坏性 EXPLAIN 执行计划分析并返回算子树与静态反模式诊断",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sql": map[string]any{"type": "string", "description": "需要分析执行计划的 SQL 语句"},
				},
				"required": []string{"sql"},
			},
		},
	}

	// schema_only 隐私模式下不暴露行级查询工具，从协议层杜绝数据行出境
	if privacyMode != "schema_only" {
		tools = append(tools, ToolDef{
			Name:        "run_readonly_sql",
			Description: "执行严格受限的只读查询（仅允许当前会话单条 SELECT/WITH/SHOW/PRAGMA，最多返回 15 行且自动隐私脱敏；禁止任何写语句）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sql": map[string]any{"type": "string", "description": "只读 SELECT 查询语句"},
				},
				"required": []string{"sql"},
			},
		})
	}
	return tools
}

// IsReadOnlySQL 词法级严格只读安全闸门：拦截任何写操作、DDL、多语句分号注入与写锁子句（供 AI 与 MCP 共享复用）
func IsReadOnlySQL(raw string) (bool, string) {
	return isReadOnlySQL(raw)
}

// isReadOnlySQL 词法级严格只读安全闸门：拦截任何写操作、DDL、多语句分号注入与写锁子句
func isReadOnlySQL(raw string) (bool, string) {
	// 剥离前导空白与 SQL 注释
	s := stripLeadingComments(raw)
	if s == "" {
		return false, "SQL 为空"
	}
	// 禁止在只读工具中通过分号堆叠多条语句
	trimmed := strings.TrimSuffix(strings.TrimSpace(s), ";")
	if hasUnquotedSemicolon(trimmed) {
		return false, "只读工具仅允许单条查询语句，已拦截含分号的多语句请求"
	}

	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false, "SQL 为空"
	}
	first := strings.ToUpper(fields[0])
	switch first {
	case "SELECT", "WITH", "SHOW", "EXPLAIN", "PRAGMA", "DESCRIBE", "DESC":
	default:
		return false, fmt.Sprintf("安全闸门拦截：禁止通过只读工具执行 %s 写操作，请改由用户在编辑器人工审批执行", first)
	}

	// 即便以 WITH 开头，也禁止 CTE 夹带任意词边界写关键字（防 (DELETE ...)、换行/Tab 绕过）
	if match := forbiddenWriteKeywordRe.FindString(trimmed); match != "" {
		return false, fmt.Sprintf("安全闸门拦截：检测到写关键字 %s，禁止自动执行，请交由人工确认", strings.ToUpper(match))
	}
	return true, ""
}

var forbiddenWriteKeywordRe = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|DROP|ALTER|TRUNCATE|CREATE|GRANT|REVOKE|MERGE|CALL|EXEC|EXECUTE)\b`)

func stripLeadingComments(s string) string {
	for {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, "--") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = s[idx+1:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s, "*/"); idx >= 0 {
				s = s[idx+2:]
				continue
			}
			return ""
		}
		return s
	}
}

func hasUnquotedSemicolon(s string) bool {
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if ch == ';' && !inSingle && !inDouble {
			return true
		}
	}
	return false
}

// executeTool 在当前受控数据库会话与隐私脱敏规则下执行单个 Function Call
func (s *Service) executeTool(
	ctx context.Context,
	tc ToolCall,
	req ChatAgentRequest,
	sessID string,
	defaultSchema string,
	privacyMode string,
) (resultJSON string, trace ToolTrace, erAction *ERDiagramActionResult) {
	trace = ToolTrace{
		ToolName:  tc.Name,
		Arguments: tc.Arguments,
	}
	if tc.Name == "propose_connection" {
		var rawArgs map[string]any
		_ = json.Unmarshal([]byte(tc.Arguments), &rawArgs)
		draft := draftFromToolArgs(rawArgs)
		trace.Summary = fmt.Sprintf("已生成连接草稿：%s (%s://%s:%d/%s)，等待用户在表单确认保存",
			draft.Name, draft.Driver, draft.Host, draft.Port, draft.Database)
		return toJSONString(map[string]any{
			"status": "draft_ready",
			"draft":  draft,
			"note":   "已将连接草稿卡片发送给前端，请提示用户点击「填入并创建连接」补填密码并保存。",
		}), trace, nil
	}

	// ER 语义读取与本地画布建模工具（支持绑定当前连接或独立设计态）
	switch tc.Name {
	case "list_er_diagrams":
		if s.store == nil {
			trace.Summary = "本地配置仓库未初始化"
			return `{"error":"store unavailable"}`, trace, nil
		}
		var kwArgs struct {
			Keyword string `json:"keyword"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &kwArgs)
		list, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{Keyword: kwArgs.Keyword}, s.erAccessContext(ctx))
		if err != nil {
			trace.Summary = "读取 ER 图列表失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = fmt.Sprintf("返回 %d 张可见 ER 图", len(list))
		return toJSONString(map[string]any{"count": len(list), "diagrams": list}), trace, nil

	case "get_er_semantics":
		if s.store == nil {
			trace.Summary = "本地配置仓库未初始化"
			return `{"error":"store unavailable"}`, trace, nil
		}
		var gArgs struct {
			DiagramID string `json:"diagram_id"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &gArgs)
		access := s.erAccessContext(ctx)
		targetID := strings.TrimSpace(gArgs.DiagramID)
		if targetID == "" {
			list, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{
				ConnID:   req.ConnID,
				Database: req.Database,
				Schema:   req.Schema,
			}, access)
			if err == nil && len(list) == 0 && req.ConnID != "" {
				list, err = s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{ConnID: req.ConnID}, access)
			}
			if err != nil || len(list) == 0 {
				trace.Summary = "当前库暂无已保存的 ER 图语义"
				return `{"found":false,"note":"当前连接/模式下尚无已保存的 ER 关系图"}`, trace, nil
			}
			targetID = list[0].ID
		}
		rec, err := s.store.GetERDiagramForAccess(ctx, targetID, access)
		if err != nil {
			trace.Summary = "读取 ER 图语义失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		view := schemaops.SummarizeERDiagram(rec, "summary")
		trace.Summary = fmt.Sprintf("已加载 ER 图「%s」：%d 表 / %d 关系 / %d 分组批注", view.Name, len(view.Tables), len(view.Relations), len(view.Annotations))
		return toJSONString(map[string]any{"found": true, "semantics": view}), trace, nil

	case "infer_er_relations":
		if s.schemaOps == nil {
			trace.Summary = "结构运维服务未初始化"
			return `{"error":"schemaops unavailable"}`, trace, nil
		}
		var infReq schemaops.InferERRelationsRequest
		_ = json.Unmarshal([]byte(tc.Arguments), &infReq)
		if infReq.DiagramID == "" && infReq.ConnID == "" && req.ConnID != "" {
			infReq.ConnID = req.ConnID
			if infReq.Database == "" {
				infReq.Database = req.Database
			}
			if infReq.Schema == "" {
				infReq.Schema = req.Schema
			}
		}
		res, err := s.schemaOps.InferERRelations(ctx, infReq, s.erAccessContext(ctx))
		if err != nil {
			trace.Summary = "隐式弱关联推理失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = fmt.Sprintf("扫描 %d 张表，推荐 %d 条候选隐式关联", res.TableCount, len(res.Candidates))
		return toJSONString(res), trace, nil

	case "diff_er_with_db":
		if s.schemaOps == nil {
			trace.Summary = "结构运维服务未初始化"
			return `{"error":"schemaops unavailable"}`, trace, nil
		}
		var dArgs struct {
			DiagramID string `json:"diagram_id"`
		}
		_ = json.Unmarshal([]byte(tc.Arguments), &dArgs)
		if strings.TrimSpace(dArgs.DiagramID) == "" {
			trace.Summary = "缺少 diagram_id 参数"
			return `{"error":"缺少必需参数 diagram_id"}`, trace, nil
		}
		res, err := s.schemaOps.DiffERWithDB(ctx, strings.TrimSpace(dArgs.DiagramID), s.erAccessContext(ctx))
		if err != nil {
			trace.Summary = "漂移巡检失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = res.SummaryText
		return toJSONString(res), trace, nil

	case "create_er_diagram":
		if s.schemaOps == nil {
			trace.Summary = "ER 图编排服务未初始化"
			return `{"error":"schemaops unavailable"}`, trace, nil
		}
		var composeReq schemaops.ComposeERRequest
		if err := json.Unmarshal([]byte(tc.Arguments), &composeReq); err != nil {
			trace.Summary = "参数解析失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		// 若仅传了 external_tables 且未显式指定主库表/草稿表，保留无主连接独立跨库全景图，仅帮留空 conn_id 的同实例跨库项回填当前连接
		onlyExternalPanorama := composeReq.ConnID == "" &&
			len(composeReq.ExternalTables) > 0 &&
			len(composeReq.IntrospectTables) == 0 &&
			(composeReq.IntrospectAll == nil || !*composeReq.IntrospectAll) &&
			len(composeReq.DraftTables) == 0
		if onlyExternalPanorama {
			for i := range composeReq.ExternalTables {
				if strings.TrimSpace(composeReq.ExternalTables[i].ConnID) == "" && req.ConnID != "" {
					composeReq.ExternalTables[i].ConnID = req.ConnID
				}
			}
		} else {
			if composeReq.ConnID == "" && req.ConnID != "" && (len(composeReq.IntrospectTables) > 0 || (composeReq.IntrospectAll != nil && *composeReq.IntrospectAll) || len(composeReq.DraftTables) == 0) {
				composeReq.ConnID = req.ConnID
			}
			if composeReq.ConnID != "" && composeReq.ConnID == req.ConnID {
				if composeReq.Database == "" {
					composeReq.Database = req.Database
				}
				if composeReq.Schema == "" {
					composeReq.Schema = req.Schema
				}
			}
		}
		if composeReq.Driver == "" {
			composeReq.Driver = req.Dialect
		}
		res, err := s.schemaOps.ComposeERDiagram(ctx, composeReq, s.erAccessContext(ctx))
		if err != nil {
			trace.Summary = "创建 ER 图失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		if !res.DryRun && s.onERChanged != nil {
			s.onERChanged("created", res.Diagram.ID, res.Diagram.Name, res.Diagram.ConnID, res.Diagram.OwnerUserID, res.Diagram.UpdatedAtMs)
		}
		act := &ERDiagramActionResult{
			Action:    "created",
			DiagramID: res.Diagram.ID,
			Name:      res.Diagram.Name,
			ConnID:    res.Diagram.ConnID,
			Database:  res.Diagram.Database,
			Schema:    res.Diagram.Schema,
			NodeCount: res.Diagram.NodeCount,
			EdgeCount: res.Diagram.EdgeCount,
			Summary:   strings.Join(res.Changes, "；"),
		}
		trace.Summary = fmt.Sprintf("已创建 ER 图「%s」(%s)：%d 表 / %d 关系", res.Diagram.Name, res.Diagram.ID, res.Diagram.NodeCount, res.Diagram.EdgeCount)
		return toJSONString(res), trace, act

	case "update_er_diagram":
		if s.schemaOps == nil {
			trace.Summary = "ER 图编排服务未初始化"
			return `{"error":"schemaops unavailable"}`, trace, nil
		}
		var patchReq schemaops.PatchERRequest
		if err := json.Unmarshal([]byte(tc.Arguments), &patchReq); err != nil {
			trace.Summary = "参数解析失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		res, err := s.schemaOps.PatchERDiagram(ctx, patchReq, s.erAccessContext(ctx))
		if err != nil {
			trace.Summary = "修改 ER 图失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		if !res.DryRun && s.onERChanged != nil {
			s.onERChanged("updated", res.Diagram.ID, res.Diagram.Name, res.Diagram.ConnID, res.Diagram.OwnerUserID, res.Diagram.UpdatedAtMs)
		}
		act := &ERDiagramActionResult{
			Action:    "updated",
			DiagramID: res.Diagram.ID,
			Name:      res.Diagram.Name,
			ConnID:    res.Diagram.ConnID,
			Database:  res.Diagram.Database,
			Schema:    res.Diagram.Schema,
			NodeCount: res.Diagram.NodeCount,
			EdgeCount: res.Diagram.EdgeCount,
			Summary:   strings.Join(res.Changes, "；"),
		}
		trace.Summary = fmt.Sprintf("已更新 ER 图「%s」：%d 表 / %d 关系", res.Diagram.Name, res.Diagram.NodeCount, res.Diagram.EdgeCount)
		return toJSONString(res), trace, act
	}

	// 受多账号权限保护的跨连接/跨库只读 Schema 探查工具（零业务行数据，无需先绑定当前单一会话）
	var args map[string]string
	_ = json.Unmarshal([]byte(tc.Arguments), &args)
	if args == nil {
		args = map[string]string{}
	}

	switch tc.Name {
	case "list_connections":
		if s.store == nil {
			trace.Summary = "本地配置仓库未初始化"
			return `{"error":"store unavailable"}`, trace, nil
		}
		access := s.erAccessContext(ctx)
		conns, err := s.store.ListConnectionsForUser(ctx, access.UserID, access.IncludeAll)
		if err != nil {
			trace.Summary = "读取连接列表失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		slim := make([]map[string]any, 0, len(conns))
		for _, c := range conns {
			slim = append(slim, map[string]any{
				"conn_id":  c.ConnID,
				"name":     c.Name,
				"driver":   c.Driver,
				"database": c.Database,
				"group":    c.Group,
			})
		}
		trace.Summary = fmt.Sprintf("返回 %d 个可见连接摘要（已脱敏）", len(slim))
		return toJSONString(map[string]any{"count": len(slim), "connections": slim}), trace, nil

	case "list_databases":
		if s.sessions == nil || s.catalog == nil || s.store == nil {
			trace.Summary = "元数据服务未初始化"
			return `{"error":"catalog unavailable"}`, trace, nil
		}
		targetConnID := strings.TrimSpace(args["conn_id"])
		if targetConnID == "" {
			targetConnID = strings.TrimSpace(req.ConnID)
		}
		if targetConnID == "" {
			trace.Summary = "缺少 conn_id 参数"
			return `{"error":"当前未绑定连接，请先通过 list_connections 获取并传入 conn_id"}`, trace, nil
		}
		access := s.erAccessContext(ctx)
		okAcc, accErr := s.store.CanUserAccessConnection(ctx, targetConnID, access.UserID, access.IncludeAll)
		if accErr != nil {
			trace.Summary = "校验连接权限失败: " + accErr.Error()
			return toJSONString(map[string]any{"error": accErr.Error()}), trace, nil
		}
		if !okAcc {
			trace.Blocked = true
			trace.Summary = "无权访问目标私有数据库连接"
			return `{"error":"无权访问目标私有数据库连接"}`, trace, nil
		}
		prof, gErr := s.store.GetConnection(ctx, targetConnID)
		if gErr != nil {
			trace.Summary = "读取连接失败: " + gErr.Error()
			return toJSONString(map[string]any{"error": gErr.Error()}), trace, nil
		}
		if prof.Driver == core.DialectSQLite {
			trace.Summary = "SQLite 单库（main）"
			return toJSONString(map[string]any{"databases": []map[string]any{{"name": "main"}}}), trace, nil
		}
		openRes, oErr := s.sessions.Open(ctx, session.OpenOptions{
			ConnID: targetConnID,
			Mode:   session.ModeMaintenance,
		})
		if oErr != nil {
			trace.Summary = "连接目标实例失败: " + oErr.Error()
			return toJSONString(map[string]any{"error": oErr.Error()}), trace, nil
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)
		dbs, err := s.catalog.ListDatabases(ctx, openRes.SessionID)
		if err != nil {
			trace.Summary = "读取数据库列表失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = fmt.Sprintf("返回 %d 个数据库", len(dbs))
		return toJSONString(map[string]any{"databases": dbs}), trace, nil

	case "list_tables":
		targetConnID := strings.TrimSpace(args["conn_id"])
		targetDB := strings.TrimSpace(args["database"])
		sch := strings.TrimSpace(args["schema"])
		useCurrentSess := sessID != "" &&
			(targetConnID == "" || strings.EqualFold(targetConnID, req.ConnID)) &&
			(targetDB == "" || strings.EqualFold(targetDB, req.Database))

		if useCurrentSess {
			if sch == "" {
				sch = defaultSchema
			}
			tbls, err := s.catalog.ListTables(ctx, sessID, sch)
			if err != nil {
				trace.Summary = "读取表列表失败: " + err.Error()
				return toJSONString(map[string]any{"error": err.Error()}), trace, nil
			}
			if len(tbls) > 120 {
				tbls = tbls[:120]
			}
			trace.Summary = fmt.Sprintf("返回 %d 个表/视图对象", len(tbls))
			return toJSONString(map[string]any{"tables": tbls}), trace, nil
		}

		// 跨连接/跨库只读 Schema 探查（严守 CanUserAccessConnection 鉴权 + ModeEphemeral 短命会话）
		if targetConnID == "" {
			targetConnID = strings.TrimSpace(req.ConnID)
		}
		if targetConnID == "" || s.store == nil || s.sessions == nil || s.catalog == nil {
			trace.Blocked = true
			trace.Summary = "未绑定数据库连接，无法读取表列表"
			return `{"error":"请传入 conn_id 或先选择数据库连接"}`, trace, nil
		}
		access := s.erAccessContext(ctx)
		okAcc, accErr := s.store.CanUserAccessConnection(ctx, targetConnID, access.UserID, access.IncludeAll)
		if accErr != nil || !okAcc {
			trace.Blocked = true
			trace.Summary = "无权访问目标私有数据库连接"
			return `{"error":"无权访问目标私有数据库连接"}`, trace, nil
		}
		openRes, oErr := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   targetConnID,
			Database: targetDB,
			Mode:     session.ModeEphemeral,
		})
		if oErr != nil {
			trace.Summary = "连接目标库失败: " + oErr.Error()
			return toJSONString(map[string]any{"error": oErr.Error()}), trace, nil
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)
		tbls, err := s.catalog.ListTables(ctx, openRes.SessionID, sch)
		if err != nil {
			trace.Summary = "跨库读取表列表失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		if len(tbls) > 120 {
			tbls = tbls[:120]
		}
		trace.Summary = fmt.Sprintf("跨库返回 %d 个表/视图对象", len(tbls))
		return toJSONString(map[string]any{"tables": tbls}), trace, nil

	case "describe_table":
		tbl := strings.TrimSpace(args["table"])
		if tbl == "" {
			trace.Summary = "缺少 table 参数"
			return `{"error":"table 参数不能为空"}`, trace, nil
		}
		targetConnID := strings.TrimSpace(args["conn_id"])
		targetDB := strings.TrimSpace(args["database"])
		sch := strings.TrimSpace(args["schema"])
		useCurrentSess := sessID != "" &&
			(targetConnID == "" || strings.EqualFold(targetConnID, req.ConnID)) &&
			(targetDB == "" || strings.EqualFold(targetDB, req.Database))

		if useCurrentSess {
			if sch == "" {
				sch = defaultSchema
			}
			ts, err := s.catalog.IntrospectTable(ctx, sessID, sch, tbl)
			if err != nil {
				trace.Summary = fmt.Sprintf("读取表 %s 结构失败: %v", tbl, err)
				return toJSONString(map[string]any{"error": err.Error()}), trace, nil
			}
			trace.Summary = fmt.Sprintf("表 %s：%d 列 / %d 索引 / %d 外键", ts.Name, len(ts.Columns), len(ts.Indexes), len(ts.ForeignKeys))
			return toJSONString(ts), trace, nil
		}

		if targetConnID == "" {
			targetConnID = strings.TrimSpace(req.ConnID)
		}
		if targetConnID == "" || s.store == nil || s.sessions == nil || s.catalog == nil {
			trace.Blocked = true
			trace.Summary = "未绑定数据库连接，无法读取表结构"
			return `{"error":"请传入 conn_id 或先选择数据库连接"}`, trace, nil
		}
		access := s.erAccessContext(ctx)
		okAcc, accErr := s.store.CanUserAccessConnection(ctx, targetConnID, access.UserID, access.IncludeAll)
		if accErr != nil || !okAcc {
			trace.Blocked = true
			trace.Summary = "无权访问目标私有数据库连接"
			return `{"error":"无权访问目标私有数据库连接"}`, trace, nil
		}
		openRes, oErr := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   targetConnID,
			Database: targetDB,
			Mode:     session.ModeEphemeral,
		})
		if oErr != nil {
			trace.Summary = "连接目标库失败: " + oErr.Error()
			return toJSONString(map[string]any{"error": oErr.Error()}), trace, nil
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)
		ts, err := s.catalog.IntrospectTable(ctx, openRes.SessionID, sch, tbl)
		if err != nil {
			trace.Summary = fmt.Sprintf("跨库读取表 %s 结构失败: %v", tbl, err)
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = fmt.Sprintf("跨库表 %s：%d 列 / %d 索引 / %d 外键", ts.Name, len(ts.Columns), len(ts.Indexes), len(ts.ForeignKeys))
		return toJSONString(ts), trace, nil
	}

	if sessID == "" {
		trace.Blocked = true
		trace.Summary = "未绑定数据库连接，无法调用当前会话查询/执行计划工具"
		return `{"error":"未选择数据库连接"}`, trace, nil
	}

	switch tc.Name {

	case "explain_sql":
		sqlText := strings.TrimSpace(args["sql"])
		if ok, reason := isReadOnlySQL(sqlText); !ok {
			trace.Blocked = true
			trace.Summary = reason
			return toJSONString(map[string]any{"error": reason}), trace, nil
		}
		if s.dba == nil {
			trace.Summary = "DBA 执行计划服务未启用"
			return `{"error":"explain service unavailable"}`, trace, nil
		}
		rep, err := s.dba.Explain(ctx, dba.ExplainRequest{
			SessionID: sessID,
			SQL:       sqlText,
			Analyze:   false,
		})
		if err != nil {
			trace.Summary = "EXPLAIN 失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = fmt.Sprintf("分析完成：检出 %d 项反模式建议", len(rep.Diagnostics))
		return toJSONString(map[string]any{
			"total_cost":  rep.TotalCost,
			"diagnostics": rep.Diagnostics,
			"raw_output":  truncateStr(rep.RawOutput, 2000),
		}), trace, nil

	case "run_readonly_sql":
		if privacyMode == "schema_only" {
			trace.Blocked = true
			trace.Summary = "当前隐私策略为「仅传表结构 (schema_only)」，已拦截行级查询"
			return `{"error":"当前配置禁止传输业务数据行 (privacy_mode=schema_only)"}`, trace, nil
		}
		sqlText := strings.TrimSpace(args["sql"])
		if ok, reason := isReadOnlySQL(sqlText); !ok {
			trace.Blocked = true
			trace.Summary = reason
			return toJSONString(map[string]any{"error": reason}), trace, nil
		}
		maxRows := 5
		if privacyMode == "full" {
			maxRows = 15
		}
		var colNames []string
		var safeRows [][]string
		err := s.sessions.WithConn(ctx, sessID, func(conn driver.Conn, _ session.SessionSummary) error {
			cur, qErr := conn.Query(ctx, sqlText)
			if qErr != nil {
				return qErr
			}
			defer func() { _ = cur.Close() }()
			cols := cur.Columns()
			colNames = make([]string, len(cols))
			for i, c := range cols {
				colNames[i] = c.Name
			}
			chunk, _, nErr := cur.NextChunk(ctx, maxRows)
			if nErr != nil {
				return nErr
			}
			safeRows = make([][]string, 0, len(chunk))
			for _, r := range chunk {
				line := make([]string, len(r))
				for i, v := range r {
					cn := ""
					if i < len(colNames) {
						cn = colNames[i]
					}
					if v.Kind == core.KindNull {
						line[i] = "NULL"
					} else {
						line[i] = SanitizeCell(privacyMode, cn, pipeline.FormatValuePlainText(v))
					}
				}
				safeRows = append(safeRows, line)
			}
			return nil
		})
		if err != nil {
			trace.Summary = "只读查询执行失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace, nil
		}
		trace.Summary = fmt.Sprintf("返回 %d 行（隐私级别：%s）", len(safeRows), privacyMode)
		return toJSONString(map[string]any{
			"columns":      colNames,
			"rows":         safeRows,
			"privacy_mode": privacyMode,
		}), trace, nil

	default:
		trace.Blocked = true
		trace.Summary = "未知工具: " + tc.Name
		return `{"error":"unknown tool"}`, trace, nil
	}
}

func toJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
