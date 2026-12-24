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
	"github.com/herubber/dbstudio/internal/session"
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

// buildDatabaseTools 声明暴露给 LLM 的受控只读 Function Calling 工具
func buildDatabaseTools(privacyMode string) []ToolDef {
	tools := []ToolDef{
		{
			Name:        "list_tables",
			Description: "列出当前数据库/模式下的所有表和视图名及注释（只读安全操作）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"schema": map[string]any{"type": "string", "description": "可选模式名（留空用当前默认模式）"},
				},
			},
		},
		{
			Name:        "describe_table",
			Description: "查看指定表的完整列定义、数据类型、是否可空、主键、索引和外键约束（只读安全操作）",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"table":  map[string]any{"type": "string", "description": "要查询的表名"},
					"schema": map[string]any{"type": "string", "description": "可选模式名"},
				},
				"required": []string{"table"},
			},
		},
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
			Description: "执行严格受限的只读查询（仅允许 SELECT/WITH/SHOW/PRAGMA，最多返回 15 行且自动隐私脱敏；禁止任何写语句）",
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
	sessID string,
	defaultSchema string,
	privacyMode string,
) (resultJSON string, trace ToolTrace) {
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
		}), trace
	}
	if sessID == "" {
		trace.Blocked = true
		trace.Summary = "未绑定数据库连接，无法调用数据库元数据工具"
		return `{"error":"未选择数据库连接"}`, trace
	}

	var args map[string]string
	_ = json.Unmarshal([]byte(tc.Arguments), &args)
	if args == nil {
		args = map[string]string{}
	}

	switch tc.Name {
	case "list_tables":
		sch := args["schema"]
		if sch == "" {
			sch = defaultSchema
		}
		tbls, err := s.catalog.ListTables(ctx, sessID, sch)
		if err != nil {
			trace.Summary = "读取表列表失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace
		}
		if len(tbls) > 120 {
			tbls = tbls[:120]
		}
		trace.Summary = fmt.Sprintf("返回 %d 个表/视图对象", len(tbls))
		return toJSONString(map[string]any{"tables": tbls}), trace

	case "describe_table":
		tbl := strings.TrimSpace(args["table"])
		if tbl == "" {
			trace.Summary = "缺少 table 参数"
			return `{"error":"table 参数不能为空"}`, trace
		}
		sch := args["schema"]
		if sch == "" {
			sch = defaultSchema
		}
		ts, err := s.catalog.IntrospectTable(ctx, sessID, sch, tbl)
		if err != nil {
			trace.Summary = fmt.Sprintf("读取表 %s 结构失败: %v", tbl, err)
			return toJSONString(map[string]any{"error": err.Error()}), trace
		}
		trace.Summary = fmt.Sprintf("表 %s：%d 列 / %d 索引 / %d 外键", ts.Name, len(ts.Columns), len(ts.Indexes), len(ts.ForeignKeys))
		return toJSONString(ts), trace

	case "explain_sql":
		sqlText := strings.TrimSpace(args["sql"])
		if ok, reason := isReadOnlySQL(sqlText); !ok {
			trace.Blocked = true
			trace.Summary = reason
			return toJSONString(map[string]any{"error": reason}), trace
		}
		if s.dba == nil {
			trace.Summary = "DBA 执行计划服务未启用"
			return `{"error":"explain service unavailable"}`, trace
		}
		rep, err := s.dba.Explain(ctx, dba.ExplainRequest{
			SessionID: sessID,
			SQL:       sqlText,
			Analyze:   false,
		})
		if err != nil {
			trace.Summary = "EXPLAIN 失败: " + err.Error()
			return toJSONString(map[string]any{"error": err.Error()}), trace
		}
		trace.Summary = fmt.Sprintf("分析完成：检出 %d 项反模式建议", len(rep.Diagnostics))
		return toJSONString(map[string]any{
			"total_cost":  rep.TotalCost,
			"diagnostics": rep.Diagnostics,
			"raw_output":  truncateStr(rep.RawOutput, 2000),
		}), trace

	case "run_readonly_sql":
		if privacyMode == "schema_only" {
			trace.Blocked = true
			trace.Summary = "当前隐私策略为「仅传表结构 (schema_only)」，已拦截行级查询"
			return `{"error":"当前配置禁止传输业务数据行 (privacy_mode=schema_only)"}`, trace
		}
		sqlText := strings.TrimSpace(args["sql"])
		if ok, reason := isReadOnlySQL(sqlText); !ok {
			trace.Blocked = true
			trace.Summary = reason
			return toJSONString(map[string]any{"error": reason}), trace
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
			return toJSONString(map[string]any{"error": err.Error()}), trace
		}
		trace.Summary = fmt.Sprintf("返回 %d 行（隐私级别：%s）", len(safeRows), privacyMode)
		return toJSONString(map[string]any{
			"columns":      colNames,
			"rows":         safeRows,
			"privacy_mode": privacyMode,
		}), trace

	default:
		trace.Blocked = true
		trace.Summary = "未知工具: " + tc.Name
		return `{"error":"unknown tool"}`, trace
	}
}

func toJSONString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
