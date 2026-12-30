package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	// maxMCPToolResponseBytes 全局单次 MCP 工具响应载荷上限（64KB），防止大库元数据或长输出撑爆 Agent 上下文
	maxMCPToolResponseBytes = 64 * 1024
	maxCompareDataAutoRows  = 200_000
)

var coreDBAVariableKeywords = []string{
	"version", "encoding", "charset", "character_set", "collation", "lc_collate", "lc_ctype",
	"time_zone", "timezone", "max_connections", "shared_buffers", "innodb_buffer_pool_size",
	"work_mem", "lock_timeout", "innodb_lock_wait_timeout", "statement_timeout",
	"autocommit", "transaction_isolation", "tx_isolation", "default_transaction_isolation",
	"lower_case_table_names", "sql_mode", "compatible_mode", "ora_input_emptystr_isnull",
	"enable_ci", "case_sensitive", "search_path", "wal_level", "binlog_format",
}

func formatBudgetLabel(maxBytes int) string {
	if maxBytes >= 1024*1024 {
		return fmt.Sprintf("%.1fMB", float64(maxBytes)/(1024*1024))
	}
	return fmt.Sprintf("%dKB", maxBytes/1024)
}

func enforceToolResultBudget(res CallToolResult, maxBytes int) CallToolResult {
	return enforceToolResultBudgetForTool("", res, maxBytes)
}

func enforceToolResultBudgetForTool(toolName string, res CallToolResult, maxBytes int) CallToolResult {
	if maxBytes <= 0 || len(res.Content) == 0 {
		return res
	}
	total := 0
	for _, b := range res.Content {
		if b.Type == "text" {
			total += len(b.Text)
		}
	}
	if total <= maxBytes {
		return res
	}

	// 对结构化大产物导出（HTML/SVG/Markdown/DDL/数据字典/视觉对比/SQL叠加图），严禁直接按字节硬截断破坏闭合标签（如砍断 </html> 或非法 JSON）；
	// 改为返回合法闭合的结构化错误 JSON，明确引导通过 output_path / delivery="ticket" / scenario_id / view_id 获取完整产物。
	if toolName == "export_er_diagram" || toolName == "export_data_dictionary" || toolName == "diff_er_diagrams" || toolName == "visualize_sql_on_er" {
		errOut := toolJSON(map[string]any{
			"error": map[string]any{
				"code":    "EXPORT_TOO_LARGE_FOR_INLINE",
				"message": fmt.Sprintf("%s 内联返回体（%d 字节）超出上下文硬上限（%s），为防止截断损坏文件结构已拒绝半截输出", toolName, total, formatBudgetLabel(maxBytes)),
				"hint":    "请改用：1) 传入 output_path 直接落盘（本地 stdio 与 dbstudio mcp --remote 均支持本机直写，零 Token 消耗）；2) 远端原生 HTTP 模式传入 delivery=\"ticket\" 获取短期下载链接；3) 通过 tables / scenario_id / view_id / include_ddl=false 缩小范围。",
			},
		})
		errOut.IsError = true
		return errOut
	}

	// 若文本主体本身是 JSON，绝不可按字节硬切腰斩为非法 JSON，改为返回 100% 合法闭合的结构化 JSON 截断信封，
	// 携带原始字节数、按工具定制的缩小范围提示与前 4KB 预览片段。
	label := formatBudgetLabel(maxBytes)
	for _, b := range res.Content {
		if b.Type != "text" {
			continue
		}
		trimmed := strings.TrimSpace(b.Text)
		if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
			previewLimit := 3072
			if previewLimit > len(b.Text) {
				previewLimit = len(b.Text)
			}
			for previewLimit > 0 && !utf8.RuneStart(b.Text[previewLimit]) {
				previewLimit--
			}
			hint := buildBudgetNarrowHint(toolName)
			env := map[string]any{
				"truncated":    true,
				"error_code":   "RESPONSE_TOO_LARGE_FOR_INLINE",
				"tool":         toolName,
				"total_bytes":  total,
				"limit_bytes":  maxBytes,
				"budget_label": label,
				"hint":         hint,
				"preview":      b.Text[:previewLimit],
			}
			// 尝试提取顶层关键统计摘要键（如 count / summary / stats / validation / score），方便 Agent 无需重查即可规划分批参数
			var top map[string]any
			if err := json.Unmarshal([]byte(trimmed), &top); err == nil {
				meta := map[string]any{}
				for _, k := range []string{"diagram_id", "count", "in_sync", "total_statement_count", "summary_text", "stats", "validation", "summary"} {
					if v, ok := top[k]; ok {
						meta[k] = v
					}
				}
				if len(meta) > 0 {
					env["metadata"] = meta
				}
			}
			wrapped := toolJSON(env)
			// 保留原有非文本块（如 image）
			for _, orig := range res.Content {
				if orig.Type != "text" {
					wrapped.Content = append([]ContentBlock{orig}, wrapped.Content...)
				}
			}
			return wrapped
		}
	}

	budget := maxBytes
	clipped := make([]ContentBlock, 0, len(res.Content))
	for _, b := range res.Content {
		if b.Type != "text" {
			clipped = append(clipped, b)
			continue
		}
		if budget <= 0 {
			break
		}
		if len(b.Text) <= budget {
			clipped = append(clipped, b)
			budget -= len(b.Text)
			continue
		}
		cut := budget
		for cut > 0 && !utf8.RuneStart(b.Text[cut]) {
			cut--
		}
		suffix := fmt.Sprintf("\n\n...[truncated_by_%s_budget: 原始输出 %d 字节已超出 %s 上下文保护阈值，请通过 tables / search / limit / where 缩小查询范围]", strings.ToLower(label), len(b.Text), label)
		clipped = append(clipped, ContentBlock{
			Type: "text",
			Text: b.Text[:cut] + suffix,
		})
		budget = 0
	}
	res.Content = clipped
	return res
}

func buildBudgetNarrowHint(toolName string) string {
	switch toolName {
	case "list_er_scenarios":
		return "请先设 include_detail=false 获取场景 ID 目录，再通过 scenario_ids=[\"scn-...\"] 按单/少数场景精准拉取全文。"
	case "get_er_diagram":
		return "请改用 view=\"summary\" 或 view=\"none\"（仅看 include_lint / include_diagnostics，且默认 lint_detail=\"compact\" 已折叠长缺注释列）。"
	case "diff_er_with_db":
		return "请先传 include_ddl=false 查看全部漂移表清单与语句计数，再通过 tables=[\"表名\"] 分批拉取具体 DDL。"
	case "describe_table":
		return "请改用 mode=\"compact\" 或通过 tables=[\"表1\",\"表2\"] 分批自省。"
	case "run_readonly_sql", "run_readonly_batch":
		return "请减小 limit、仅选择必要字段或增加 WHERE 条件分批查询。"
	default:
		return "请通过 tables / scenario_ids / view / include_detail=false / include_ddl=false / limit / search 等过滤参数缩小单次返回体积。"
	}
}

func (s *Server) listPlatformReadToolsWithCaps(caps effectiveCapabilities) []Tool {
	tools := make([]Tool, 0, 6)
	if caps.DBRead && caps.HasReadableConn {
		tools = append(tools,
			Tool{
				Name:        "export_data_dictionary",
				Description: "【免建 ER 图直出交付级数据字典 · db:read】直接自省指定真实数据库/模式的全部物理表（或指定 tables 子集，单次上限 200 表，仅读系统目录元数据、零业务行数据接触、无需 workspace:write），一键导出 4 种交付级数据字典：xlsx（4 工作表原生 Excel 字典）、docx（A4 横向原生 Word 架构说明书）、html（100% 离线带目录搜索 HTML）、markdown。二进制文档与大文件在远端 HTTP 自动走短期下载票据，本地 stdio 与 --remote 传 output_path 均直接本机落盘零 Token。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":     map[string]any{"type": "string", "description": "连接 ID（必填，来自 list_connections）"},
						"database":    map[string]any{"type": "string", "description": "可选数据库名（留空使用连接默认库）"},
						"schema":      map[string]any{"type": "string", "description": "可选模式名（如 public / billing / iam）"},
						"tables":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：限定导出的表名清单（留空自动导出当前模式全部非子分区物理表，单次上限 200 表）"},
						"format":      map[string]any{"type": "string", "enum": []string{"xlsx", "docx", "html", "markdown"}, "description": "导出格式（默认 markdown；xlsx/docx 为政企交付级原生 Excel/Word 字典）"},
						"output_path": map[string]any{"type": "string", "description": "可选：将导出产物直接保存到本机指定文件路径（本地 stdio 与 dbstudio mcp --remote 均直接本机落盘省 Token；原生远程 HTTP 自动转为安全下载票据）"},
						"delivery":    map[string]any{"type": "string", "enum": []string{"auto", "inline", "ticket"}, "description": "可选投递模式：auto（默认，二进制/大文件远端自动转票据、本地写盘省文本）| inline（强制内联文本）| ticket（强制生成短期高熵下载链接）"},
					},
					"required": []string{"conn_id"},
				},
			},
			Tool{
				Name:        "profile_table",
				Description: "对单表执行零全表扫描的数据画像与自动脱敏采样（只读）：1 次调用返回近似/精确行数、各列 NULL 率、低基数枚举/状态列的 DISTINCT 频次分布 Top 值、数值/时间字段的极值范围（优先走 B-Tree 最左索引探针）以及 3~5 行自动脱敏样例（密码/密文彻底红抹，手机号/身份证/邮箱自动打码）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":      map[string]any{"type": "string", "description": "连接 ID"},
						"database":     map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":       map[string]any{"type": "string", "description": "可选模式名（table 也支持 schema.table 写法）"},
						"table":        map[string]any{"type": "string", "description": "目标表名（必填）"},
						"sample_limit": map[string]any{"type": "integer", "description": "可选：内存画像有界采样上限（默认 1000，上限 2000）"},
						"sample_rows":  map[string]any{"type": "integer", "description": "可选：返回脱敏样例行数（默认 5，范围 0..15）"},
					},
					"required": []string{"conn_id", "table"},
				},
			},
			Tool{
				Name:        "sample_entity_graph",
				Description: "【跨表顺藤摸瓜脱敏采样 · db:read】给定锚点表与主键值（如 sys_user.id=1001），自动沿物理外键及可选 ER 图逻辑弱关联边做 1~2 跳分层 BFS 批量 IN 查询，返回关联多表行并全自动确定性脱敏（保留跨表同值联动高亮），直出兼容 ER 2.0 upsert_er_scenarios 的 sample_datasets！内置无索引反向大表自动熔断、环路去重与 8 秒保护超时，适合跨表排障与反哺 ER 场景示例数据。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":           map[string]any{"type": "string", "description": "连接 ID（必填）"},
						"database":          map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":            map[string]any{"type": "string", "description": "可选模式名"},
						"diagram_id":        map[string]any{"type": "string", "description": "可选：关联 ER 图 ID（自动叠加画布中的 logical 业务弱关联边与 column_tags 安全脱敏徽标）"},
						"anchor_table":      map[string]any{"type": "string", "description": "锚点起始表名（必填，支持 schema.table）"},
						"anchor_key":        map[string]any{"type": "object", "description": "锚点记录主键/业务键映射（必填，支持复合键，如 {\"id\": \"925563146779615234\"}；注意：超出 JS 安全整数 2^53-1 的 64 位雪花 ID 强烈建议传字符串防止客户端浮点截断）"},
						"max_hops":          map[string]any{"type": "integer", "description": "最大关联跳数（默认 1，硬上限 2）"},
						"direction":         map[string]any{"type": "string", "enum": []string{"both", "outbound_only"}, "description": "遍历方向：both（默认：出向查父表 + 入向查有索引子表）| outbound_only（仅沿外键查父表）"},
						"per_table_limit":   map[string]any{"type": "integer", "description": "每张表最多返回关联行数（默认 5，硬上限 20）"},
						"omit_empty_tables": map[string]any{"type": "boolean", "description": "是否省略 0 行空关联表且不让其占用 12 表采样配额（默认 true；遍历证据仍完整保留在 traversed_edges 中）"},
						"include_tables":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仅采样指定白名单关联表"},
						"exclude_tables":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：排除不需要采样的表（如大日志表）"},
					},
					"required": []string{"conn_id", "anchor_table", "anchor_key"},
				},
			},
			Tool{
				Name:        "analyze_column_impact",
				Description: "变更影响面全景反查（只读）：修改、重命名或删除某张表或某列前，1 次调用反查三层依赖 —— ① 物理层（入向子表外键、出向外键、含部分索引 WHERE 的索引、CHECK 约束、生成列）；② 代码层（依赖它的视图/物化视图/触发器/函数/存储过程，PG/Kingbase 直查 pg_depend 目录级精确依赖）；③ 文档层（所有引用了它的 ER 画布弱关联、枚举卡与 scenarios 业务场景用例）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
						"database": map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":   map[string]any{"type": "string", "description": "可选模式名"},
						"table":    map[string]any{"type": "string", "description": "目标表名（必填，支持 schema.table）"},
						"column":   map[string]any{"type": "string", "description": "可选：目标列名（留空时分析整表级删除/重命名影响面）"},
					},
					"required": []string{"conn_id", "table"},
				},
			},
			Tool{
				Name:        "dba_inspect",
				Description: "3 合 1 只读 DBA 运维诊断：一次调用按需获取数据库的实时活跃会话与锁等待链 (activity)、核心运行参数/排序规则/兼容模式 (variables) 以及账号角色权限矩阵 (users)。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
						"database": map[string]any{"type": "string", "description": "可选数据库名"},
						"aspects": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string", "enum": []string{"activity", "variables", "users"}},
							"description": "要检查的维度列表（留空默认同时返回 activity + 核心 variables）",
						},
						"search": map[string]any{"type": "string", "description": "可选：过滤参数名/用户名/会话 SQL 的关键词（如 collate / lock / timeout / app）"},
					},
					"required": []string{"conn_id"},
				},
			},
			Tool{
				Name:        "compare_endpoints",
				Description: "跨 Schema / 跨库 / 跨连接（开发 vs UAT vs 生产，或同库两套微服务 Schema）只读结构比对与数据比对（零写操作）。kind=schema 精确比对列、类型、默认值、索引(WHERE/OpClass)、外键与 CHECK 差异并生成对齐 DDL；kind=data 按主键或 match_keys 比对字典/配置表行级差异并归因（时区/空串 vs NULL/精度漂移），自动受敏感脱敏与大表防全扫保护。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"kind": map[string]any{"type": "string", "enum": []string{"schema", "data"}, "description": "比对类型：schema（结构比对，默认）或 data（表数据行级比对）"},
						"source": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"conn_id":  map[string]any{"type": "string", "description": "源数据库连接 ID"},
								"database": map[string]any{"type": "string", "description": "可选：源数据库名"},
								"schema":   map[string]any{"type": "string", "description": "可选：源模式名（如 billing）"},
							},
							"required": []string{"conn_id"},
						},
						"target": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"conn_id":  map[string]any{"type": "string", "description": "目标数据库连接 ID（同连接跨库/跨模式可传相同 conn_id）"},
								"database": map[string]any{"type": "string", "description": "可选：目标数据库名"},
								"schema":   map[string]any{"type": "string", "description": "可选：目标模式名（如 iam）"},
							},
							"required": []string{"conn_id"},
						},
						"tables":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：限定参与比对的表名清单（留空自动比对双端可见表）"},
						"only_diffs":       map[string]any{"type": "boolean", "description": "可选（kind=schema）：默认 true 仅返回有差异的对象明细（summary 仍含 identical 计数），省 Token"},
						"include_views":    map[string]any{"type": "boolean", "description": "可选（kind=schema）：是否比对视图（默认 false）"},
						"include_routines": map[string]any{"type": "boolean", "description": "可选（kind=schema）：是否比对函数/存储过程/触发器（默认 false）"},
						"include_drops":    map[string]any{"type": "boolean", "description": "可选（kind=schema）：是否包含目标端多余对象的 DROP 项（默认 true）"},
						"max_diff_rows":    map[string]any{"type": "integer", "description": "可选（kind=data）：每张表最多返回的差异明细行数（默认 25，上限 50）"},
						"table_rules": map[string]any{
							"type":        "array",
							"description": "可选（kind=data）：按表指定过滤条件 source_where/target_where、忽略列 ignore_columns 或自定义匹配键 match_keys",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"table":          map[string]any{"type": "string"},
									"source_where":   map[string]any{"type": "string"},
									"target_where":   map[string]any{"type": "string"},
									"ignore_columns": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
									"match_keys":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								},
								"required": []string{"table"},
							},
						},
					},
					"required": []string{"source", "target"},
				},
			},
		)
	}

	if caps.DBRead || caps.WorkspaceWrite {
		snippetActions := []string{"list"}
		snippetDesc := "查询 DBStudio 人机共享 SQL 代码片段收藏夹（当前上下文仅开放只读 list）。"
		if caps.WorkspaceWrite {
			snippetActions = []string{"list", "save", "delete"}
			snippetDesc = "管理 DBStudio 人机共享 SQL 代码片段收藏夹（仅操作本地配置库，不动业务数据库）：支持 list（搜索已有巡检/诊断 SQL）、save（将排障/跨表一致性巡检 SQL 直接沉淀进用户的 Web 查询台收藏夹供浏览器一键点运行，同标题自动幂等更新）、delete（删除指定片段）。"
		}
		tools = append(tools, Tool{
			Name:        "manage_snippets",
			Description: snippetDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": snippetActions, "description": "操作类型（默认 list）"},
					"keyword":     map[string]any{"type": "string", "description": "可选（action=list）：按标题、SQL、分类或说明过滤"},
					"id":          map[string]any{"type": "string", "description": "可选（action=save 更新指定 ID；action=delete 必填）"},
					"title":       map[string]any{"type": "string", "description": "片段标题（action=save 必填，如：巡检：孤儿组织闭包节点）"},
					"category":    map[string]any{"type": "string", "description": "可选分类名（如 数据巡检 / 权限排查）"},
					"dialect":     map[string]any{"type": "string", "description": "可选适用方言 ID（如 postgres / kingbase / mysql）"},
					"sql":         map[string]any{"type": "string", "description": "SQL 正文（action=save 必填）"},
					"description": map[string]any{"type": "string", "description": "可选用途与使用说明"},
				},
			},
		})
	}

	if caps.DBRead || caps.SchemaMigrate || caps.DBWrite {
		tools = append(tools, Tool{
			Name:        "diagnose_sql",
			Description: "SQL 静态词法预检 + 47 方言函数/踩坑按需检索（只读，零执行风险）。可离线传 dialect（如 kingbase/dm/postgres/mysql）或传 conn_id 在线关联真实表清单，检查未闭合引号/括号、无 WHERE 的高危 UPDATE/DELETE、函数版本不兼容与未知表；传 lookup_keyword 或 pitfalls_only=true 可检索该方言 Top-15 函数签名、语法模板与国产库踩坑提示（< 8KB）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":        map[string]any{"type": "string", "description": "可选：关联已保存连接 ID（自动获取方言、服务端版本与当前库表清单以检查 UNKNOWN_TABLE）"},
					"database":       map[string]any{"type": "string", "description": "可选（配合 conn_id）：目标数据库名"},
					"schema":         map[string]any{"type": "string", "description": "可选（配合 conn_id）：目标模式名"},
					"dialect":        map[string]any{"type": "string", "description": "可选（无 conn_id 离线诊断时必填）：47 方言标识，如 kingbase/kingbase-oracle/dm/opengauss/oceanbase-mysql/postgres/mysql"},
					"server_version": map[string]any{"type": "string", "description": "可选：目标数据库版本串（用于评估函数版本兼容性）"},
					"sql":            map[string]any{"type": "string", "description": "可选：待执行静态预检的 SQL 脚本"},
					"lookup_keyword": map[string]any{"type": "string", "description": "可选：按函数名/分类/关键字检索该方言的函数签名、示例与踩坑说明（如 json / regexp / date / upsert）"},
					"pitfalls_only":  map[string]any{"type": "boolean", "description": "可选：仅检索包含方言踩坑提示 (pitfall) 或弃用警告的条目"},
				},
			},
		})
	}
	return tools
}

func (s *Server) handleDiagnoseSQL(ctx context.Context, args map[string]any) CallToolResult {
	connID := argStr(args, "conn_id")
	if connID != "" {
		if err := s.requireScope(ctx, "diagnose_sql", storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
	} else {
		if err := s.requireScope(ctx, "diagnose_sql", storage.ScopeDBRead, storage.ScopeSchemaMigrate, storage.ScopeDBWrite); err != nil {
			return s.toolDbError(ctx, err)
		}
	}
	rawDial := strings.ToLower(argStr(args, "dialect"))
	serverVer := argStr(args, "server_version")
	sqlText := argStr(args, "sql")
	keyword := argStr(args, "lookup_keyword")
	pitfallsOnly := argBool(args, "pitfalls_only")
	sch := argStr(args, "schema")

	if sqlText == "" && keyword == "" && !pitfallsOnly {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "请至少提供 sql（静态预检）、lookup_keyword（方言函数检索）或 pitfalls_only=true 之一", nil))
	}

	var dial core.DialectId
	var knownTables map[string]bool

	if connID != "" {
		var openErr error
		_ = s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
			dial = meta.Dialect
			if serverVer == "" {
				serverVer = meta.ServerVersion
			}
			if sqlText != "" && s.catalog != nil {
				if tbls, lErr := s.catalog.ListTables(ctx, sessID, sch); lErr == nil && len(tbls) > 0 {
					knownTables = make(map[string]bool, len(tbls))
					for _, t := range tbls {
						knownTables[strings.ToLower(t.Name)] = true
					}
				}
			}
			return CallToolResult{}
		})
		if dial == "" {
			// withEphemeralSession 内部未命中权限或建连失败时重新触发标准错误返回
			if _, _, cErr := s.checkConnAccess(ctx, connID, false); cErr != nil {
				return s.toolDbError(ctx, cErr)
			}
			if openErr != nil {
				return s.toolDbError(ctx, openErr)
			}
			if s.store != nil {
				if prof, gErr := s.store.GetConnection(ctx, connID); gErr == nil {
					dial = prof.Driver
				}
			}
		}
	}

	if rawDial != "" && dial == "" {
		dial = core.DialectId(rawDial)
		if err := validateDialectOrHint(dial); err != nil {
			return s.toolDbError(ctx, err)
		}
	}
	if dial == "" {
		dial = core.DialectPostgres
	}

	resp := map[string]any{
		"dialect":            dial,
		"transactional_ddl":  query.SupportsTransactionalDDL(dial),
		"online_table_check": len(knownTables) > 0,
	}
	if serverVer != "" {
		resp["server_version"] = serverVer
	}
	if sqlText != "" {
		diags := query.DiagnoseSQL(dial, serverVer, sqlText, knownTables)
		isRO, roReason := query.ValidateReadOnlySQL(dial, sqlText)
		resp["diagnostics"] = diags
		resp["diagnostic_count"] = len(diags)
		resp["is_read_only"] = isRO
		if !isRO {
			resp["write_guard_note"] = roReason
		}
	}
	if keyword != "" || pitfallsOnly {
		resp["knowledge"] = dialect.SearchKnowledge(dial, serverVer, keyword, pitfallsOnly, 15)
	}
	return toolJSON(resp)
}

func (s *Server) handleDBAInspect(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "dba_inspect", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.dba == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "DBA 监控服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	_, maskSensitive, err := s.checkConnAccess(ctx, connID, false)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	dbName := argStr(args, "database")
	search := strings.ToLower(argStr(args, "search"))
	aspects := argStrSlice(args, "aspects")
	if len(aspects) == 0 {
		aspects = []string{"activity", "variables"}
	}
	want := make(map[string]bool, len(aspects))
	for _, a := range aspects {
		want[strings.ToLower(a)] = true
	}

	out := map[string]any{
		"conn_id": connID,
	}
	if maskSensitive {
		out["masked"] = true
	}
	var warnings []string

	if want["activity"] {
		act, aErr := s.dba.ListActivity(ctx, connID, dbName)
		if aErr != nil {
			warnings = append(warnings, "读取活跃会话失败: "+aErr.Error())
		} else if act != nil {
			filtered := make([]dba.ActivitySession, 0, len(act.Sessions))
			for _, sess := range act.Sessions {
				if maskSensitive && sess.Query != "" {
					sess.Query = ai.SanitizeCell("masked_sample", "sql_query", sess.Query)
				}
				if search != "" {
					hay := strings.ToLower(sess.User + " " + sess.Database + " " + sess.State + " " + sess.WaitEvent + " " + sess.Query)
					if !strings.Contains(hay, search) {
						continue
					}
				}
				filtered = append(filtered, sess)
				if len(filtered) >= 80 {
					break
				}
			}
			act.Sessions = filtered
			out["activity"] = act
		}
	}

	if want["variables"] {
		varsRes, vErr := s.dba.ListVariables(ctx, connID, dbName, search)
		if vErr != nil {
			warnings = append(warnings, "读取运行变量失败: "+vErr.Error())
		} else if varsRes != nil {
			out["dialect"] = varsRes.Dialect
			if search == "" && len(varsRes.Variables) > 35 {
				curated := make([]dba.ServerVariable, 0, 32)
				for _, v := range varsRes.Variables {
					low := strings.ToLower(v.Name)
					for _, kw := range coreDBAVariableKeywords {
						if strings.Contains(low, kw) {
							curated = append(curated, v)
							break
						}
					}
					if len(curated) >= 40 {
						break
					}
				}
				if len(curated) > 0 {
					varsRes.Variables = curated
				} else {
					varsRes.Variables = varsRes.Variables[:30]
				}
				out["variables_curated"] = true
			} else if len(varsRes.Variables) > 100 {
				varsRes.Variables = varsRes.Variables[:100]
			}
			out["variables"] = varsRes.Variables
		}
	}

	if want["users"] {
		usrRes, uErr := s.dba.ListUsers(ctx, connID, dbName)
		if uErr != nil {
			warnings = append(warnings, "读取账号权限矩阵失败: "+uErr.Error())
		} else if usrRes != nil {
			out["dialect"] = usrRes.Dialect
			if search != "" {
				filtered := make([]dba.UserRoleEntry, 0, len(usrRes.Users))
				for _, u := range usrRes.Users {
					if strings.Contains(strings.ToLower(u.Name+" "+u.Host+" "+u.Privileges), search) {
						filtered = append(filtered, u)
					}
				}
				usrRes.Users = filtered
			}
			if len(usrRes.Users) > 100 {
				usrRes.Users = usrRes.Users[:100]
			}
			out["users"] = usrRes
		}
	}

	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	return toolJSON(out)
}

func (s *Server) handleCompareEndpoints(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "compare_endpoints", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.compare == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构与数据比对服务未初始化", nil))
	}
	kind := strings.ToLower(argStr(args, "kind"))
	if kind == "" {
		kind = "schema"
	}
	if kind != "schema" && kind != "data" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "参数 kind 仅支持 schema 或 data", nil))
	}

	srcMap, _ := args["source"].(map[string]any)
	tgtMap, _ := args["target"].(map[string]any)
	srcCID := argStr(srcMap, "conn_id")
	tgtCID := argStr(tgtMap, "conn_id")
	if srcCID == "" || tgtCID == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "source.conn_id 与 target.conn_id 均不能为空", nil))
	}
	// 双端独立连接级权限与白名单校验（严格锁定为 database 端点，彻底封堵 file/dbbak 本地路径越权）
	_, srcMask, sErr := s.checkConnAccess(ctx, srcCID, false)
	if sErr != nil {
		return s.toolDbError(ctx, sErr)
	}
	_, tgtMask, tErr := s.checkConnAccess(ctx, tgtCID, false)
	if tErr != nil {
		return s.toolDbError(ctx, tErr)
	}
	needMask := srcMask || tgtMask

	srcRef := compare.EndpointRef{
		Kind:     "database",
		ConnID:   srcCID,
		Database: argStr(srcMap, "database"),
		Schema:   argStr(srcMap, "schema"),
	}
	tgtRef := compare.EndpointRef{
		Kind:     "database",
		ConnID:   tgtCID,
		Database: argStr(tgtMap, "database"),
		Schema:   argStr(tgtMap, "schema"),
	}
	tables := argStrSlice(args, "tables")

	if kind == "schema" {
		rep, err := s.compare.CompareSchema(ctx, compare.SchemaCompareRequest{
			Source:          srcRef,
			Target:          tgtRef,
			Tables:          tables,
			IncludeViews:    argBool(args, "include_views"),
			IncludeRoutines: argBool(args, "include_routines"),
			IncludeDrops:    argBoolDefault(args, "include_drops", true),
		})
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		onlyDiffs := argBoolDefault(args, "only_diffs", true)
		if onlyDiffs && rep != nil {
			diffs := make([]compare.SchemaDiffItem, 0, len(rep.Items))
			for _, it := range rep.Items {
				if it.Action != compare.ActionIdentical {
					diffs = append(diffs, it)
				}
			}
			rep.Items = diffs
		}
		return toolJSON(rep)
	}

	// kind == "data"：解析规则 + 大表全扫熔断保护 + 差异样本强制脱敏
	var req compare.DataCompareRequest
	_ = decodeToolArgs(args, &req)
	req.Source = srcRef
	req.Target = tgtRef
	req.Tables = tables
	maxRows := argInt(args, "max_diff_rows", 25)
	if maxRows <= 0 {
		maxRows = 25
	}
	if maxRows > 50 {
		maxRows = 50
	}
	req.MaxDiffRows = maxRows

	if bigTbl, bErr := s.guardCompareLargeTables(ctx, srcRef, tables, req.TableRules); bErr != nil {
		return s.toolDbError(ctx, bErr)
	} else if bigTbl != "" {
		e := core.NewError(core.CodeBadRequest, fmt.Sprintf("数据比对安全熔断：表 %q 预估行数超过 %d 行且未配置过滤条件，已阻止盲目全表扫描", bigTbl, maxCompareDataAutoRows), nil)
		e.Hint = "请在 table_rules 中为该大表指定 source_where / target_where（如按时间或业务子集过滤），或在 tables 中仅指定字典/配置表清单"
		return s.toolDbError(ctx, e)
	}

	rep, err := s.compare.CompareData(ctx, req)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if needMask && rep != nil {
		sanitizeDataCompareReport(rep)
	}
	return toolJSON(map[string]any{
		"masked": needMask,
		"report": rep,
	})
}

func (s *Server) guardCompareLargeTables(ctx context.Context, src compare.EndpointRef, tables []string, rules []compare.TableSyncRule) (string, error) {
	if s.sessions == nil || s.catalog == nil {
		return "", nil
	}
	hasWhere := make(map[string]bool, len(rules))
	for _, r := range rules {
		if strings.TrimSpace(r.SourceWhere) != "" || strings.TrimSpace(r.TargetWhere) != "" || strings.EqualFold(r.SyncMode, "skip") {
			hasWhere[strings.ToLower(strings.TrimSpace(r.Table))] = true
		}
	}
	wantSet := make(map[string]bool, len(tables))
	for _, t := range tables {
		wantSet[strings.ToLower(strings.TrimSpace(t))] = true
	}

	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   src.ConnID,
		Database: src.Database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return "", nil
	}
	defer s.sessions.Close(context.Background(), res.SessionID)

	list, err := s.catalog.ListTables(ctx, res.SessionID, src.Schema)
	if err != nil {
		return "", nil
	}
	for _, sm := range list {
		low := strings.ToLower(sm.Name)
		if len(wantSet) > 0 && !wantSet[low] {
			continue
		}
		if hasWhere[low] {
			continue
		}
		if sm.EstimatedRows != nil && *sm.EstimatedRows > maxCompareDataAutoRows {
			return sm.Name, nil
		}
	}
	return "", nil
}

func sanitizeDataCompareReport(rep *compare.DataCompareReport) {
	for ti := range rep.Tables {
		td := &rep.Tables[ti]
		for ci := range td.ColumnDiffStats {
			cs := &td.ColumnDiffStats[ci]
			if cs.SampleSource != nil {
				cs.SampleSource = ai.SanitizeCell("masked_sample", cs.Column, fmt.Sprint(cs.SampleSource))
			}
			if cs.SampleTarget != nil {
				cs.SampleTarget = ai.SanitizeCell("masked_sample", cs.Column, fmt.Sprint(cs.SampleTarget))
			}
		}
		for di := range td.Diffs {
			df := &td.Diffs[di]
			for ki, kv := range df.KeyValues {
				if kv != nil {
					colN := "key"
					if ki < len(td.PrimaryKey) {
						colN = td.PrimaryKey[ki]
					}
					df.KeyValues[ki] = ai.SanitizeCell("masked_sample", colN, fmt.Sprint(kv))
				}
			}
			for ri, sv := range df.SourceRow {
				if sv != nil {
					colN := ""
					if ri < len(td.CommonColumns) {
						colN = td.CommonColumns[ri]
					}
					df.SourceRow[ri] = ai.SanitizeCell("masked_sample", colN, fmt.Sprint(sv))
				}
			}
			for ri, tv := range df.TargetRow {
				if tv != nil {
					colN := ""
					if ri < len(td.CommonColumns) {
						colN = td.CommonColumns[ri]
					}
					df.TargetRow[ri] = ai.SanitizeCell("masked_sample", colN, fmt.Sprint(tv))
				}
			}
			if df.PreviewSQL != "" {
				df.PreviewSQL = "[MASKED: 敏感连接策略下已隐藏明文预览 DML]"
			}
		}
	}
}

func (s *Server) handleProfileTable(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "profile_table", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.schemaOps == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	if _, _, err := s.checkConnAccess(ctx, connID, false); err != nil {
		return s.toolDbError(ctx, err)
	}
	tbl := argStr(args, "table")
	if tbl == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 table", nil))
	}
	sampleRows := 5
	if _, hasKey := args["sample_rows"]; hasKey {
		sampleRows = argInt(args, "sample_rows", 5)
	}
	res, err := s.schemaOps.ProfileTable(ctx, schemaops.ProfileTableRequest{
		ConnID:         connID,
		Database:       argStr(args, "database"),
		Schema:         argStr(args, "schema"),
		Table:          tbl,
		SampleLimit:    argInt(args, "sample_limit", 1000),
		SampleRowCount: sampleRows,
		Sanitize: func(colName, raw string) string {
			return ai.SanitizeCell("masked_sample", colName, raw)
		},
	})
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	return toolJSON(res)
}

func (s *Server) handleSampleEntityGraph(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "sample_entity_graph", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.schemaOps == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	_, maskSensitive, err := s.checkConnAccess(ctx, connID, false)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	anchorTable := argStr(args, "anchor_table")
	if anchorTable == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 anchor_table", nil))
	}
	anchorKey, _ := args["anchor_key"].(map[string]any)
	if len(anchorKey) == 0 {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 anchor_key（请传入主键/业务键 JSON 对象，如 {\"id\": 1001}）", nil))
	}
	// 默认开启敏感字段确定性脱敏，策略令牌显式要求 mask_sensitive 时强制不可关闭
	shouldMask := true
	if maskSensitive {
		shouldMask = true
	}
	omitEmpty := argBoolDefault(args, "omit_empty_tables", true)
	res, err := s.schemaOps.SampleEntityGraph(ctx, schemaops.SampleEntityGraphRequest{
		ConnID:          connID,
		Database:        argStr(args, "database"),
		Schema:          argStr(args, "schema"),
		DiagramID:       argStr(args, "diagram_id"),
		AnchorTable:     anchorTable,
		AnchorKey:       anchorKey,
		MaxHops:         argInt(args, "max_hops", 1),
		Direction:       argStr(args, "direction"),
		PerTableLimit:   argInt(args, "per_table_limit", 5),
		IncludeTables:   argStrSlice(args, "include_tables"),
		ExcludeTables:   argStrSlice(args, "exclude_tables"),
		OmitEmptyTables: &omitEmpty,
		MaskSensitive:   shouldMask,
		AllowExternalConn: func(extConnID string) (bool, bool) {
			_, m, cErr := s.checkConnAccess(ctx, extConnID, false)
			return cErr == nil, m
		},
		Sanitize: func(colName, raw string) string {
			return ai.SanitizeCell("masked_sample", colName, raw)
		},
	}, s.accessContext(ctx))
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	return toolJSON(res)
}

func (s *Server) handleAnalyzeColumnImpact(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "analyze_column_impact", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.schemaOps == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	if _, _, err := s.checkConnAccess(ctx, connID, false); err != nil {
		return s.toolDbError(ctx, err)
	}
	tbl := argStr(args, "table")
	if tbl == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 table", nil))
	}
	res, err := s.schemaOps.AnalyzeColumnImpact(ctx, schemaops.ColumnImpactRequest{
		ConnID:   connID,
		Database: argStr(args, "database"),
		Schema:   argStr(args, "schema"),
		Table:    tbl,
		Column:   argStr(args, "column"),
	}, s.accessContext(ctx))
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	return toolJSON(res)
}

func (s *Server) handleManageSnippets(ctx context.Context, args map[string]any) CallToolResult {
	if s.store == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
	}
	access := s.accessContext(ctx)
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "list"
	}

	switch action {
	case "list":
		if err := s.requireScope(ctx, "manage_snippets", storage.ScopeDBRead, storage.ScopeWorkspaceWrite); err != nil {
			return s.toolDbError(ctx, err)
		}
		list, err := s.store.ListSnippetsForUser(ctx, argStr(args, "keyword"), access.UserID, access.IncludeAll)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		wantDial := strings.ToLower(argStr(args, "dialect"))
		wantCat := strings.ToLower(argStr(args, "category"))
		if wantDial != "" || wantCat != "" {
			filtered := make([]storage.SQLSnippet, 0, len(list))
			for _, it := range list {
				if wantDial != "" && !strings.EqualFold(it.Dialect, wantDial) {
					continue
				}
				if wantCat != "" && !strings.EqualFold(it.Category, wantCat) {
					continue
				}
				filtered = append(filtered, it)
			}
			list = filtered
		}
		return toolJSON(map[string]any{
			"count":    len(list),
			"snippets": list,
		})

	case "save":
		if err := s.requireScope(ctx, "manage_snippets", storage.ScopeWorkspaceWrite); err != nil {
			return s.toolDbError(ctx, err)
		}
		title := argStr(args, "title")
		sqlText := argStr(args, "sql")
		if title == "" || sqlText == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "保存 SQL 片段时 title 与 sql 不能为空", nil))
		}
		targetID := argStr(args, "id")
		existing, _ := s.store.ListSnippetsForUser(ctx, "", access.UserID, true)
		for _, ex := range existing {
			if targetID != "" && ex.ID == targetID {
				if !access.IncludeAll && !access.IsAdmin && ex.OwnerUserID != "" && ex.OwnerUserID != access.UserID {
					return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "无权覆盖修改他人的 SQL 片段", nil))
				}
				break
			}
			if targetID == "" && strings.EqualFold(ex.Title, title) && (access.IncludeAll || ex.OwnerUserID == access.UserID) {
				targetID = ex.ID
				break
			}
		}
		saved, err := s.store.SaveSnippet(ctx, storage.SQLSnippet{
			ID:            targetID,
			Title:         title,
			Category:      argStr(args, "category"),
			Dialect:       strings.ToLower(argStr(args, "dialect")),
			SQL:           sqlText,
			Description:   argStr(args, "description"),
			OwnerUserID:   access.UserID,
			OwnerUsername: access.Username,
		})
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"status":  "saved",
			"snippet": saved,
		})

	case "delete":
		if err := s.requireScope(ctx, "manage_snippets", storage.ScopeWorkspaceWrite); err != nil {
			return s.toolDbError(ctx, err)
		}
		id := argStr(args, "id")
		if id == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "删除 SQL 片段时缺少参数 id", nil))
		}
		if err := s.store.DeleteSnippetForUser(ctx, id, access.UserID, access.IsAdmin || access.IncludeAll); err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"status":  "deleted",
			"deleted": true,
			"id":      id,
		})

	default:
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "未知 action: "+action+"（支持 list / save / delete）", nil))
	}
}

// handleExportDataDictionary 免建 ER 图直接对真实数据库/模式批量自省导出 4 格式数据字典（xlsx/docx/html/markdown），
// 仅需 db:read 元数据权限，完全复用本地直写与远端高熵下载票据投递管线。
func (s *Server) handleExportDataDictionary(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "export_data_dictionary", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.schemaOps == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	if connID == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 conn_id", nil))
	}
	prof, _, cErr := s.checkConnAccess(ctx, connID, false)
	if cErr != nil {
		return s.toolDbError(ctx, cErr)
	}

	fmtLower := strings.ToLower(strings.TrimSpace(argStr(args, "format")))
	if fmtLower == "" {
		fmtLower = "markdown"
	}
	if fmtLower == "md" {
		fmtLower = "markdown"
	}
	isBinaryOffice := fmtLower == "xlsx" || fmtLower == "docx"
	allowLocalOut := IsStdioContext(ctx)
	requestedOutPath := strings.TrimSpace(argStr(args, "output_path"))
	delivery := strings.ToLower(strings.TrimSpace(argStr(args, "delivery")))
	if delivery == "" {
		delivery = "auto"
	}

	sch := argStr(args, "schema")
	tables := argStrSlice(args, "tables")
	access := s.accessContext(ctx)

	return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
		localWritePath := ""
		if allowLocalOut {
			localWritePath = requestedOutPath
			if isBinaryOffice && localWritePath == "" {
				ext := ".xlsx"
				if fmtLower == "docx" {
					ext = ".docx"
				}
				baseTag := strings.TrimSpace(meta.Database)
				if baseTag == "" {
					baseTag = connID
				}
				if sch != "" {
					baseTag += "_" + sch
				}
				tmpDir := filepath.Join(os.TempDir(), "dbstudio-exports")
				localWritePath = filepath.Join(tmpDir, fmt.Sprintf("%s_%d_dictionary%s", baseTag, os.Getpid(), ext))
			}
		}
		omitLocalInline := allowLocalOut && localWritePath != "" && (delivery != "inline" || isBinaryOffice)

		out, err := s.schemaOps.ExportDictionaryWithOptions(ctx, sessID, schemaops.ExportDictionaryOptions{
			Schema:            sch,
			Format:            fmtLower,
			Tables:            tables,
			Dialect:           meta.Dialect,
			ConnName:          prof.Name,
			OutputPath:        localWritePath,
			AllowLocalOutput:  allowLocalOut,
			OmitInlineContent: omitLocalInline,
		})
		if err != nil {
			return s.toolDbError(ctx, err)
		}

		wantTicket := false
		if !allowLocalOut && s.downloads != nil {
			if isBinaryOffice || delivery == "ticket" {
				wantTicket = true
			} else if delivery == "auto" {
				if requestedOutPath != "" {
					wantTicket = true
				} else if len(out.Content) > DefaultInlineExportThresholdBytes {
					wantTicket = true
				}
			}
		}

		if wantTicket {
			var rawPayload []byte
			if out.BinaryBase64 != "" {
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
				return s.toolDbError(ctx, core.NewError(core.CodeInternal, tErr.Error(), tErr))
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
			return toolJSON(out)
		}

		return toolJSON(out)
	})
}
