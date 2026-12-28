package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

var (
	dsnCredRe      = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^@\s/]+)(@)`)
	kvSecretRe     = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|passphrase|client_key)\s*=\s*([^\s;,&'"]+)`)
	unixAbsPathRe  = regexp.MustCompile(`(?:/[A-Za-z0-9._-]+){2,}`)
	winAbsPathRe   = regexp.MustCompile(`\b[A-Za-z]:\\(?:[^\\\s"':]+\\)+[^\\\s"':]+`)
	dialectAliases = map[string]string{
		"pg":         "postgres",
		"postgresql": "postgres",
		"dameng":     "dm",
		"dm8":        "dm",
		"sqlserver":  "mssql",
		"sql_server": "mssql",
		"mariadb":    "mariadb",
		"maria":      "mariadb",
		"kingbase8":  "kingbase",
		"kingbasees": "kingbase",
		"gauss":      "opengauss",
		"gaussdb":    "opengauss",
		"sqlite3":    "sqlite",
		"oracle19c":  "oracle",
		"oracledb":   "oracle",
		"clickhouse": "clickhouse",
		"tidb":       "tidb",
		"oceanbase":  "oceanbase_mysql",
		"ob":         "oceanbase_mysql",
		"doris":      "doris",
		"starrocks":  "starrocks",
		"duck":       "duckdb",
		"snowflake":  "snowflake",
		"cockroach":  "cockroachdb",
		"timescale":  "timescaledb",
		"greenplum":  "greenplum",
		"polardb":    "polardb_mysql",
		"highgo":     "highgo",
		"vastbase":   "vastbase",
		"gbase":      "gbase8s",
		"shentong":   "oscar",
		"tdengine":   "tdengine",
		"informix":   "informix",
		"db2":        "db2",
		"firebird":   "firebird",
		"sybase":     "sybase",
		"trino":      "trino",
		"presto":     "presto",
		"hive":       "hive",
		"impala":     "impala",
		"redshift":   "redshift",
		"bigquery":   "bigquery",
		"yugabyte":   "yugabytedb",
		"citus":      "citus",
		"monetdb":    "monetdb",
		"vertica":    "vertica",
		"hana":       "hana",
		"saphana":    "hana",
		"maxcompute": "maxcompute",
		"odps":       "maxcompute",
		"databend":   "databend",
	}
)

// structuredToolError 返回给 LLM/Agent 的统一机器可读错误载荷（完整保留数据库诊断字段并自动脱敏）
type structuredToolError struct {
	IsError    bool   `json:"is_error"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	SQLState   string `json:"sql_state,omitempty"`
	VendorCode int    `json:"vendor_code,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Hint       string `json:"hint,omitempty"`
	Schema     string `json:"schema,omitempty"`
	Table      string `json:"table,omitempty"`
	Column     string `json:"column,omitempty"`
	Constraint string `json:"constraint,omitempty"`
	Line       int    `json:"line,omitempty"`
	Position   int    `json:"position,omitempty"`
	Where      string `json:"where,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
}

// extractRichDbError 沿 Unwrap 链归并整条错误链上的 *core.DbError 字段，确保深层驱动解析出的 SQLState/Detail/Hint/Constraint 不被外层包装遮蔽
func extractRichDbError(err error) *core.DbError {
	if err == nil {
		return nil
	}
	var chain []*core.DbError
	cur := err
	for cur != nil {
		if dbErr, ok := cur.(*core.DbError); ok && dbErr != nil {
			chain = append(chain, dbErr)
		}
		cur = errors.Unwrap(cur)
	}
	if len(chain) == 0 {
		var target *core.DbError
		if errors.As(err, &target) && target != nil {
			cp := *target
			return &cp
		}
		return &core.DbError{
			Code:    core.CodeInternal,
			Message: err.Error(),
		}
	}

	// 外层提供上下文 Message，内层深挖数据库原生诊断字段
	merged := *chain[0]
	for i := 1; i < len(chain); i++ {
		inner := chain[i]
		if merged.Code == "" || merged.Code == core.CodeInternal {
			if inner.Code != "" {
				merged.Code = inner.Code
			}
		}
		if merged.SQLState == "" && inner.SQLState != "" {
			merged.SQLState = inner.SQLState
		}
		if merged.VendorCode == 0 && inner.VendorCode != 0 {
			merged.VendorCode = inner.VendorCode
		}
		if merged.Detail == "" && inner.Detail != "" {
			merged.Detail = inner.Detail
		}
		if merged.Hint == "" && inner.Hint != "" {
			merged.Hint = inner.Hint
		}
		if merged.Schema == "" && inner.Schema != "" {
			merged.Schema = inner.Schema
		}
		if merged.Table == "" && inner.Table != "" {
			merged.Table = inner.Table
		}
		if merged.Column == "" && inner.Column != "" {
			merged.Column = inner.Column
		}
		if merged.Constraint == "" && inner.Constraint != "" {
			merged.Constraint = inner.Constraint
		}
		if merged.Line == 0 && inner.Line != 0 {
			merged.Line = inner.Line
		}
		if merged.Position == 0 && inner.Position != 0 {
			merged.Position = inner.Position
		}
		if merged.Where == "" && inner.Where != "" {
			merged.Where = inner.Where
		}
		if !merged.Retryable && inner.Retryable {
			merged.Retryable = true
		}
		if merged.Message == "" && inner.Message != "" {
			merged.Message = inner.Message
		}
	}
	if merged.Message == "" {
		merged.Message = err.Error()
	}
	if merged.Code == "" {
		merged.Code = core.CodeInternal
	}
	return &merged
}

// sanitizeErrorString 抹除错误文本中的明文密码/凭据，在非管理员多账号模式下同时遮罩宿主机绝对文件路径
func sanitizeErrorString(raw string, maskHostPaths bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = dsnCredRe.ReplaceAllString(s, "${1}***${3}")
	s = kvSecretRe.ReplaceAllString(s, "${1}=***")
	if maskHostPaths {
		s = winAbsPathRe.ReplaceAllString(s, "<server-path>")
		s = unixAbsPathRe.ReplaceAllStringFunc(s, func(match string) string {
			// 保留常见 HTTP API 路径与 SQL/URI 片段，只遮罩文件系统路径
			if strings.HasPrefix(match, "/api/") || strings.HasPrefix(match, "/mcp") || strings.HasPrefix(match, "/ws/") {
				return match
			}
			return "<server-path>"
		})
	}
	return s
}

func (s *Server) shouldMaskHostPaths(ctx context.Context) bool {
	access := s.accessContext(ctx)
	return !access.IncludeAll && !access.IsAdmin
}

// buildStructuredError 将任意错误组装为脱敏后的结构化错误对象
func (s *Server) buildStructuredError(ctx context.Context, err error, extraHints ...string) structuredToolError {
	rich := extractRichDbError(err)
	if rich == nil {
		return structuredToolError{IsError: true, Code: string(core.CodeInternal), Message: "未知错误"}
	}
	mask := s.shouldMaskHostPaths(ctx)
	hint := sanitizeErrorString(rich.Hint, mask)
	for _, h := range extraHints {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if hint == "" {
			hint = h
		} else if !strings.Contains(hint, h) {
			hint += "；" + h
		}
	}
	return structuredToolError{
		IsError:    true,
		Code:       string(rich.Code),
		Message:    sanitizeErrorString(rich.Message, mask),
		SQLState:   rich.SQLState,
		VendorCode: rich.VendorCode,
		Detail:     sanitizeErrorString(rich.Detail, mask),
		Hint:       hint,
		Schema:     rich.Schema,
		Table:      rich.Table,
		Column:     rich.Column,
		Constraint: rich.Constraint,
		Line:       rich.Line,
		Position:   rich.Position,
		Where:      sanitizeErrorString(rich.Where, mask),
		Retryable:  rich.Retryable,
	}
}

// toolDbError 返回带有完整结构化数据库诊断字段的 MCP 工具错误（IsError=true）
func (s *Server) toolDbError(ctx context.Context, err error, extraHints ...string) CallToolResult {
	se := s.buildStructuredError(ctx, err, extraHints...)
	res := toolJSON(se)
	res.IsError = true
	return res
}

// suggestDialectID 当 Agent 传入未知数据库方言 ID 时，按别名映射与编辑距离推荐准确的 47 方言 ID
func suggestDialectID(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		return ""
	}
	if mapped, ok := dialectAliases[norm]; ok {
		if hasKnownDialect(core.DialectId(mapped)) {
			return mapped
		}
	}
	specs := dialect.AllSpecs()
	bestID := ""
	bestDist := 999
	for _, sp := range specs {
		cand := strings.ToLower(string(sp.ID))
		if strings.Contains(cand, norm) || strings.Contains(norm, cand) {
			return string(sp.ID)
		}
		d := levenshteinDist(norm, cand)
		if d < bestDist {
			bestDist = d
			bestID = string(sp.ID)
		}
		// 也比对 Label（如 "Dameng" / "Kingbase"）
		lbl := strings.ToLower(sp.Label)
		if strings.Contains(lbl, norm) {
			return string(sp.ID)
		}
	}
	if bestDist <= 3 {
		return bestID
	}
	return ""
}

// validateDialectOrHint 校验方言 ID 是否为 DBStudio 47 方言之一；不存在时返回含精确建议 ID 的错误
func validateDialectOrHint(raw core.DialectId) error {
	id := core.DialectId(strings.ToLower(strings.TrimSpace(string(raw))))
	if id == "" {
		return core.NewError(core.CodeBadRequest, "缺少数据库方言标识 driver", nil)
	}
	if hasKnownDialect(id) {
		return nil
	}
	e := core.NewError(core.CodeBadRequest, fmt.Sprintf("不支持的数据库方言 ID: %q", raw), nil)
	if sug := suggestDialectID(string(raw)); sug != "" {
		e.Hint = fmt.Sprintf("您是否指的是 %q？可通过读取资源 dbstudio://dialects 查看全部 47 个受支持方言 ID", sug)
	} else {
		e.Hint = "请先读取 MCP 资源 dbstudio://dialects 获取准确的方言 ID（如 postgres / mysql / sqlite / dm / kingbase / mssql / oracle）"
	}
	return e
}

func hasKnownDialect(id core.DialectId) bool {
	for _, sp := range dialect.AllSpecs() {
		if sp.ID == id {
			return true
		}
	}
	return false
}

func levenshteinDist(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}
