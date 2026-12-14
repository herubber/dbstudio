package query

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

// StatementSpan 分割出的单条独立 SQL 语句及其在原文中的精确位置
type StatementSpan struct {
	SQL       string `json:"sql"`
	Start     int    `json:"start"`      // UTF-8 字节起始偏移（含）
	End       int    `json:"end"`        // UTF-8 字节结束偏移（不含）
	StartLine int    `json:"start_line"` // 1-based 起始行号
	EndLine   int    `json:"end_line"`   // 1-based 结束行号
}

// StatementMeta 语句语义能力位（统一驱动查询路由、分页守卫、事务同步、缓存失效与 AI 只读护栏）
type StatementMeta struct {
	FirstKeyword    string `json:"first_keyword"`
	MayReturnRows   bool   `json:"may_return_rows"`  // 含 SELECT/WITH/SHOW/EXPLAIN/PRAGMA/EXEC/CALL/RETURNING
	Pageable        bool   `json:"pageable"`         // 仅纯 SELECT/WITH 可安全追加分页包裹
	IsDML           bool   `json:"is_dml"`           // INSERT/UPDATE/DELETE/MERGE/REPLACE
	IsDDL           bool   `json:"is_ddl"`           // CREATE/ALTER/DROP/TRUNCATE/RENAME/GRANT/REVOKE
	TouchesRoutines bool   `json:"touches_routines"` // 触发补全程序体/对象缓存失效
	IsReadOnly      bool   `json:"is_read_only"`     // 可放行于只读分析/AI 自动只读工具
}

// TableRef 顶层 FROM/JOIN 提取出的表引用
type TableRef struct {
	Schema string `json:"schema,omitempty"`
	Table  string `json:"table"`
	Alias  string `json:"alias,omitempty"`
}

// FullName 返回带可选 schema 的完整表名
func (r TableRef) FullName() string {
	if r.Schema != "" {
		return r.Schema + "." + r.Table
	}
	return r.Table
}

var (
	delimiterLineRe = regexp.MustCompile(`(?i)^delimiter\s+(\S+)[ \t]*(\r?\n|$)`)
	goBatchLineRe   = regexp.MustCompile(`(?i)^go(?:\s+\d+)?[ \t]*(\r?\n|$)`)
)

// SplitSQL 按方言词法规则将 SQL 脚本文本分割为多条独立语句：
// - 正确跳过单/双/反引号、MSSQL 方括号、PG 美元引号 ($$...$$ / $tag$...$tag$)
// - 正确跳过 -- / /* */ / MySQL # 注释
// - 支持 MySQL DELIMITER、MSSQL 独行 GO、Oracle/psql 独行 /
// - 过滤纯注释空片段，但保留有效语句的前导注释（供摘要页签展示业务说明）
func SplitSQL(id core.DialectId, input string) []StatementSpan {
	hashComment := id.Family() == core.FamilyMySQLLike
	dollarQuote := id.Family() == core.FamilyPGLike

	var out []StatementSpan
	delimiter := ";"
	n := len(input)
	bufStart := 0
	var cur strings.Builder

	inSingle := false
	inDouble := false
	inBacktick := false
	inBracket := false
	inLineComment := false
	inBlockComment := false
	dollarTag := ""

	isOutside := func() bool {
		return !inSingle && !inDouble && !inBacktick && !inBracket && !inLineComment && !inBlockComment && dollarTag == ""
	}

	lineStartBefore := func(pos int) bool {
		for k := pos - 1; k >= 0 && input[k] != '\n'; k-- {
			if input[k] != ' ' && input[k] != '\t' && input[k] != '\r' {
				return false
			}
		}
		return true
	}

	lineEndAfter := func(pos int) bool {
		for k := pos + 1; k < n && input[k] != '\n'; k++ {
			if input[k] != ' ' && input[k] != '\t' && input[k] != '\r' {
				return false
			}
		}
		return true
	}

	flush := func(nextStart int) {
		raw := cur.String()
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && strings.TrimSpace(StripComments(trimmed, hashComment)) != "" {
			lead := 0
			for lead < len(raw) && isASCIIWS(raw[lead]) {
				lead++
			}
			trail := len(raw)
			for trail > lead && isASCIIWS(raw[trail-1]) {
				trail--
			}
			absStart := bufStart + lead
			absEnd := bufStart + trail
			out = append(out, StatementSpan{
				SQL:       trimmed,
				Start:     absStart,
				End:       absEnd,
				StartLine: 1 + strings.Count(input[:absStart], "\n"),
				EndLine:   1 + strings.Count(input[:absEnd], "\n"),
			})
		}
		cur.Reset()
		bufStart = nextStart
	}

	for i := 0; i < n; i++ {
		ch := input[i]
		var next byte
		if i+1 < n {
			next = input[i+1]
		}

		if isOutside() {
			// 语句边界上的 DELIMITER <delim> 指令
			if strings.TrimSpace(cur.String()) == "" && lineStartBefore(i) {
				if m := delimiterLineRe.FindStringSubmatchIndex(input[i:]); m != nil {
					delimiter = input[i+m[2] : i+m[3]]
					nextPos := i + m[1]
					cur.Reset()
					bufStart = nextPos
					i = nextPos - 1
					continue
				}
			}

			// MSSQL 独行 GO 批分隔
			if ch != '\n' && lineStartBefore(i) {
				if m := goBatchLineRe.FindStringIndex(input[i:]); m != nil {
					nextPos := i + m[1]
					flush(nextPos)
					i = nextPos - 1
					continue
				}
				// Oracle / psql 独行 /
				if ch == '/' && next != '*' && lineEndAfter(i) {
					flush(i + 1)
					continue
				}
			}

			// 匹配当前自定义或默认语句终止符（如 ; 或 //）
			if delimiter != "" && strings.HasPrefix(input[i:], delimiter) {
				nextPos := i + len(delimiter)
				flush(nextPos)
				i = nextPos - 1
				continue
			}
		}

		if inLineComment {
			cur.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			cur.WriteByte(ch)
			if ch == '*' && next == '/' {
				cur.WriteByte(next)
				i++
				inBlockComment = false
			}
			continue
		}
		if dollarTag != "" {
			if strings.HasPrefix(input[i:], dollarTag) {
				cur.WriteString(dollarTag)
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if inSingle {
			cur.WriteByte(ch)
			if ch == '\\' && hashComment && i+1 < n {
				cur.WriteByte(next)
				i++
				continue
			}
			if ch == '\'' {
				if next == '\'' {
					cur.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			cur.WriteByte(ch)
			if ch == '"' {
				if next == '"' {
					cur.WriteByte(next)
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}
		if inBacktick {
			cur.WriteByte(ch)
			if ch == '`' {
				if next == '`' {
					cur.WriteByte(next)
					i++
				} else {
					inBacktick = false
				}
			}
			continue
		}
		if inBracket {
			cur.WriteByte(ch)
			if ch == ']' {
				if next == ']' {
					cur.WriteByte(next)
					i++
				} else {
					inBracket = false
				}
			}
			continue
		}

		// 进入注释或引号状态
		if ch == '-' && next == '-' {
			inLineComment = true
			cur.WriteByte(ch)
			cur.WriteByte(next)
			i++
			continue
		}
		if hashComment && ch == '#' {
			inLineComment = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '/' && next == '*' {
			inBlockComment = true
			cur.WriteByte(ch)
			cur.WriteByte(next)
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '`' {
			inBacktick = true
			cur.WriteByte(ch)
			continue
		}
		if ch == '[' && id.Family() == core.FamilyTSQL {
			inBracket = true
			cur.WriteByte(ch)
			continue
		}
		if dollarQuote && ch == '$' {
			if tag, ok := matchDollarTag(input[i:]); ok {
				dollarTag = tag
				cur.WriteString(tag)
				i += len(tag) - 1
				continue
			}
		}

		cur.WriteByte(ch)
	}

	flush(n)
	return out
}

// FindStatementAtOffset 根据编辑器光标字节偏移精准定位当前所在语句（Ctrl+Shift+R 运行当前语句）
func FindStatementAtOffset(id core.DialectId, input string, offset int) (StatementSpan, bool) {
	spans := SplitSQL(id, input)
	if len(spans) == 0 {
		return StatementSpan{}, false
	}
	if offset < 0 {
		offset = 0
	}
	for _, sp := range spans {
		if offset >= sp.Start && offset <= sp.End {
			return sp, true
		}
	}
	// 光标落在两条语句间的空白或分号后时，取光标前最近的一条语句
	var prev *StatementSpan
	for i := range spans {
		if spans[i].End <= offset {
			prev = &spans[i]
		} else {
			break
		}
	}
	if prev != nil {
		return *prev, true
	}
	return spans[0], true
}

// ClassifyStatement 分析单条 SQL 的语义能力位（严禁按简单 isSelect 前缀误杀 EXEC/CALL/CTE）
func ClassifyStatement(id core.DialectId, sql string) StatementMeta {
	cleaned := StripComments(sql, id.Family() == core.FamilyMySQLLike)
	tokens := scanWordTokens(cleaned)
	if len(tokens) == 0 {
		return StatementMeta{}
	}

	first := strings.ToUpper(tokens[0])
	meta := StatementMeta{FirstKeyword: first}

	switch first {
	case "SELECT", "TABLE", "VALUES":
		meta.MayReturnRows = true
		meta.Pageable = true
		meta.IsReadOnly = true
	case "WITH":
		// CTE 既可能是 WITH ... SELECT，也可能是 WITH ... INSERT/UPDATE/DELETE
		meta.MayReturnRows = true
		meta.IsReadOnly = true
		meta.Pageable = true
		for _, tok := range tokens[1:] {
			u := strings.ToUpper(tok)
			if u == "INSERT" || u == "UPDATE" || u == "DELETE" || u == "MERGE" {
				meta.IsDML = true
				meta.IsReadOnly = false
				meta.Pageable = false
				break
			}
		}
	case "SHOW", "EXPLAIN", "DESC", "DESCRIBE", "PRAGMA":
		meta.MayReturnRows = true
		meta.IsReadOnly = true
	case "EXEC", "EXECUTE", "CALL":
		// 存储过程可能产出结果集（如 MSSQL EXEC sp_helpindex），必须走流式查询通道且不可分页包裹
		meta.MayReturnRows = true
		meta.Pageable = false
	case "INSERT", "UPDATE", "DELETE", "MERGE", "REPLACE":
		meta.IsDML = true
		// PG/SQLite 支持 RETURNING 子句返回结果行
		for _, tok := range tokens[1:] {
			if strings.EqualFold(tok, "RETURNING") || strings.EqualFold(tok, "OUTPUT") {
				meta.MayReturnRows = true
				break
			}
		}
	case "CREATE", "ALTER", "DROP", "TRUNCATE", "RENAME", "GRANT", "REVOKE", "COMMENT":
		meta.IsDDL = true
		// 宽匹配：只要 DDL 涉及表/视图/函数/过程/触发器/模式，即触发补全缓存失效
		for _, tok := range tokens[1:] {
			u := strings.ToUpper(tok)
			if u == "TABLE" || u == "VIEW" || u == "FUNCTION" || u == "PROCEDURE" || u == "TRIGGER" || u == "SCHEMA" {
				meta.TouchesRoutines = true
				break
			}
		}
	}
	return meta
}

// ExtractNamedParams 提取 SQL 中的命名参数名（:param 与 {{param}}，自动跳过引号、注释、PG ::type 与时间字面量）
func ExtractNamedParams(id core.DialectId, sql string) []string {
	hashComment := id.Family() == core.FamilyMySQLLike
	var out []string
	seen := make(map[string]bool)

	walkSQLOutsideStrings(sql, hashComment, func(i int) int {
		// 1. {{param}} 形态
		if strings.HasPrefix(sql[i:], "{{") {
			end := strings.Index(sql[i+2:], "}}")
			if end > 0 {
				name := strings.TrimSpace(sql[i+2 : i+2+end])
				if isValidParamName(name) && !seen[name] {
					seen[name] = true
					out = append(out, name)
				}
				return i + 2 + end + 2
			}
		}
		// 2. :param 形态（排除 ::type、前一个字符为字母数字或冒号、后跟纯数字时间如 12:30）
		if sql[i] == ':' {
			if i > 0 && (sql[i-1] == ':' || isIdentChar(sql[i-1])) {
				return i + 1
			}
			if i+1 < len(sql) && (sql[i+1] == ':' || sql[i+1] == '=') {
				return i + 2
			}
			if i+1 < len(sql) && isParamStart(sql[i+1]) {
				j := i + 1
				for j < len(sql) && isIdentChar(sql[j]) {
					j++
				}
				name := sql[i+1 : j]
				if !seen[name] {
					seen[name] = true
					out = append(out, name)
				}
				return j
			}
		}
		return i + 1
	})
	return out
}

// SubstituteNamedParams 将命名参数按类型安全替换为目标方言字面量（null/布尔/数值直写，文本自动单引号转义）
func SubstituteNamedParams(id core.DialectId, sql string, params map[string]string) string {
	if len(params) == 0 {
		return sql
	}
	hashComment := id.Family() == core.FamilyMySQLLike
	var b strings.Builder
	b.Grow(len(sql) + 32)
	last := 0

	walkSQLOutsideStrings(sql, hashComment, func(i int) int {
		if strings.HasPrefix(sql[i:], "{{") {
			end := strings.Index(sql[i+2:], "}}")
			if end > 0 {
				name := strings.TrimSpace(sql[i+2 : i+2+end])
				if val, ok := params[name]; ok {
					b.WriteString(sql[last:i])
					b.WriteString(formatParamLiteral(val))
					last = i + 2 + end + 2
					return last
				}
			}
		}
		if sql[i] == ':' {
			if i > 0 && (sql[i-1] == ':' || isIdentChar(sql[i-1])) {
				return i + 1
			}
			if i+1 < len(sql) && (sql[i+1] == ':' || sql[i+1] == '=') {
				return i + 2
			}
			if i+1 < len(sql) && isParamStart(sql[i+1]) {
				j := i + 1
				for j < len(sql) && isIdentChar(sql[j]) {
					j++
				}
				name := sql[i+1 : j]
				if val, ok := params[name]; ok {
					b.WriteString(sql[last:i])
					b.WriteString(formatParamLiteral(val))
					last = j
					return j
				}
			}
		}
		return i + 1
	})
	b.WriteString(sql[last:])
	return b.String()
}

func formatParamLiteral(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "null") {
		return "NULL"
	}
	if strings.EqualFold(trimmed, "true") || strings.EqualFold(trimmed, "false") {
		return strings.ToUpper(trimmed)
	}
	if _, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return trimmed
	}
	if _, err := strconv.ParseFloat(trimmed, 64); err == nil && !strings.ContainsAny(trimmed, "nNiI") {
		return trimmed
	}
	return dialect.EscapeStringLiteral(raw)
}

// ExtractTableRefs 词法提取顶层 FROM / JOIN / UPDATE / INTO 的表引用与别名（跳过子查询与注释）
func ExtractTableRefs(id core.DialectId, sql string) []TableRef {
	tokens := lexSQLTokens(sql, id.Family() == core.FamilyMySQLLike)
	var refs []TableRef
	depth := 0

	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.text == "(" {
			depth++
			continue
		}
		if tok.text == ")" {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || !tok.isWord {
			continue
		}

		upper := strings.ToUpper(tok.raw())
		if upper != "FROM" && upper != "JOIN" && upper != "UPDATE" && upper != "INTO" {
			continue
		}

		// 读取表名（支持 schema.table 甚至 catalog.schema.table）
		idx := i + 1
		for idx < len(tokens) {
			if tokens[idx].text == "(" {
				break // 派生表/子查询跳过
			}
			if !tokens[idx].isWord {
				break
			}
			firstWord := tokens[idx].raw()
			if isClauseStopWord(firstWord) {
				break
			}

			parts := []string{firstWord}
			nextIdx := idx + 1
			for nextIdx+1 < len(tokens) && tokens[nextIdx].text == "." && tokens[nextIdx+1].isWord {
				parts = append(parts, tokens[nextIdx+1].raw())
				nextIdx += 2
			}

			ref := TableRef{}
			if len(parts) == 1 {
				ref.Table = parts[0]
			} else {
				ref.Schema = parts[len(parts)-2]
				ref.Table = parts[len(parts)-1]
			}

			// 可选别名：[AS] alias
			if nextIdx < len(tokens) && tokens[nextIdx].isWord {
				cand := tokens[nextIdx].raw()
				if strings.EqualFold(cand, "AS") && nextIdx+1 < len(tokens) && tokens[nextIdx+1].isWord {
					ref.Alias = tokens[nextIdx+1].raw()
					nextIdx += 2
				} else if !isClauseStopWord(cand) {
					ref.Alias = cand
					nextIdx++
				}
			}

			refs = append(refs, ref)

			// FROM a, b 逗号连接多表
			if upper == "FROM" && nextIdx < len(tokens) && tokens[nextIdx].text == "," {
				idx = nextIdx + 1
				continue
			}
			i = nextIdx - 1
			break
		}
	}
	return refs
}

func isClauseStopWord(w string) bool {
	switch strings.ToUpper(w) {
	case "WHERE", "ON", "JOIN", "INNER", "LEFT", "RIGHT", "FULL", "CROSS", "OUTER", "NATURAL",
		"GROUP", "ORDER", "HAVING", "LIMIT", "OFFSET", "FETCH", "UNION", "INTERSECT", "EXCEPT",
		"SET", "VALUES", "SELECT", "USING", "WINDOW", "FOR", "INTO", "RETURNING", "QUALIFY":
		return true
	}
	return false
}

// StripComments 剥离 SQL 注释（保留引号内字符串原样）
func StripComments(sql string, hashComment bool) string {
	var b strings.Builder
	b.Grow(len(sql))
	n := len(sql)
	inSingle, inDouble, inBacktick := false, false, false
	for i := 0; i < n; i++ {
		c := sql[i]
		var next byte
		if i+1 < n {
			next = sql[i+1]
		}
		if inSingle {
			b.WriteByte(c)
			if c == '\'' {
				if next == '\'' {
					b.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			b.WriteByte(c)
			if c == '"' {
				if next == '"' {
					b.WriteByte(next)
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}
		if inBacktick {
			b.WriteByte(c)
			if c == '`' {
				inBacktick = false
			}
			continue
		}
		if c == '-' && next == '-' {
			for i < n && sql[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
			continue
		}
		if hashComment && c == '#' {
			for i < n && sql[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
			continue
		}
		if c == '/' && next == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			i++
			b.WriteByte(' ')
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '`':
			inBacktick = true
		}
		b.WriteByte(c)
	}
	return b.String()
}

type lexTok struct {
	text   string
	isWord bool
}

func (t lexTok) raw() string {
	s := t.text
	if len(s) >= 2 {
		if (s[0] == '`' && s[len(s)-1] == '`') ||
			(s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '[' && s[len(s)-1] == ']') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func lexSQLTokens(sql string, hashComment bool) []lexTok {
	var out []lexTok
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		if isASCIIWS(c) {
			i++
			continue
		}
		if c == '-' && i+1 < n && sql[i+1] == '-' {
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		if hashComment && c == '#' {
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		if c == '\'' {
			i++
			for i < n {
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '`' || c == '"' || c == '[' {
			endCh := c
			if c == '[' {
				endCh = ']'
			}
			start := i
			i++
			for i < n {
				if sql[i] == endCh {
					if i+1 < n && sql[i+1] == endCh {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			out = append(out, lexTok{text: sql[start:i], isWord: true})
			continue
		}
		if isIdentOrUnicodeStart(sql[i:]) {
			start := i
			for i < n {
				r := rune(sql[i])
				if r < 128 {
					if isIdentChar(sql[i]) {
						i++
						continue
					}
					break
				}
				// 支持中文表名/列名等 Unicode 标识符
				i++
			}
			out = append(out, lexTok{text: sql[start:i], isWord: true})
			continue
		}
		out = append(out, lexTok{text: sql[i : i+1], isWord: false})
		i++
	}
	return out
}

func scanWordTokens(sql string) []string {
	toks := lexSQLTokens(sql, false)
	out := make([]string, 0, len(toks))
	for _, t := range toks {
		if t.isWord {
			out = append(out, t.raw())
		}
	}
	return out
}

func walkSQLOutsideStrings(sql string, hashComment bool, visit func(i int) int) {
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		if c == '-' && i+1 < n && sql[i+1] == '-' {
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		if hashComment && c == '#' {
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < n {
				if sql[i] == '\\' && hashComment && q == '\'' {
					i += 2
					continue
				}
				if sql[i] == q {
					if i+1 < n && sql[i+1] == q {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		next := visit(i)
		if next <= i {
			next = i + 1
		}
		i = next
	}
}

func matchDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	if s[1] == '$' {
		return "$$", true
	}
	if !isParamStart(s[1]) {
		return "", false
	}
	for i := 2; i < len(s) && i < 64; i++ {
		if s[i] == '$' {
			return s[:i+1], true
		}
		if !isIdentChar(s[i]) {
			return "", false
		}
	}
	return "", false
}

func isASCIIWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func isParamStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentChar(c byte) bool {
	return isParamStart(c) || (c >= '0' && c <= '9')
}

func isIdentOrUnicodeStart(s string) bool {
	if len(s) == 0 {
		return false
	}
	if s[0] < 128 {
		return isIdentChar(s[0])
	}
	for _, r := range s {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
	}
	return false
}

func isValidParamName(s string) bool {
	if len(s) == 0 || !isParamStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentChar(s[i]) {
			return false
		}
	}
	return true
}
