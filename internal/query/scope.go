package query

import (
	"strings"
	"unicode"

	"github.com/herubber/dbstudio/internal/core"
)

// posTok 带精确 UTF-8 字节起止偏移的 SQL 词法单元（供双向作用域、诊断波浪线与 SELECT * 展开复用）
type posTok struct {
	text   string
	start  int
	end    int
	isWord bool
	quoted bool
}

func (t posTok) raw() string {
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

func (t posTok) upper() string {
	return strings.ToUpper(t.raw())
}

// lexSQLTokensWithOffsets 对 SQL 文本执行容错词法扫描并保留精确字节偏移，同时报告未闭合引号信息
func lexSQLTokensWithOffsets(sql string, hashComment bool) (tokens []posTok, unclosedQuotePos int, unclosedQuoteChar byte) {
	unclosedQuotePos = -1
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
			start := i
			i += 2
			closed := false
			for i+1 < n {
				if sql[i] == '*' && sql[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				if unclosedQuotePos < 0 {
					unclosedQuotePos = start
					unclosedQuoteChar = '*'
				}
				break
			}
			continue
		}
		if c == '\'' {
			start := i
			i++
			closed := false
			for i < n {
				if sql[i] == '\\' && hashComment && i+1 < n {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed && unclosedQuotePos < 0 {
				unclosedQuotePos = start
				unclosedQuoteChar = '\''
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
			closed := false
			for i < n {
				if sql[i] == endCh {
					if i+1 < n && sql[i+1] == endCh {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed && unclosedQuotePos < 0 {
				unclosedQuotePos = start
				unclosedQuoteChar = c
			}
			tokens = append(tokens, posTok{text: sql[start:i], start: start, end: i, isWord: true, quoted: true})
			continue
		}
		if isIdentOrUnicodeStart(sql[i:]) {
			start := i
			for i < n {
				if sql[i] < 128 {
					if isIdentChar(sql[i]) || sql[i] == '$' || sql[i] == '@' {
						i++
						continue
					}
					break
				}
				// Unicode 字符（中文标识符等）
				i++
			}
			tokens = append(tokens, posTok{text: sql[start:i], start: start, end: i, isWord: true})
			continue
		}
		tokens = append(tokens, posTok{text: sql[i : i+1], start: i, end: i + 1, isWord: false})
		i++
	}
	return tokens, unclosedQuotePos, unclosedQuoteChar
}

// QueryScope 整条语句的双向作用域解析结果（支持 CTE / 派生子查询 / FROM·JOIN / UPDATE·DELETE·INSERT）
type QueryScope struct {
	Tables      []TableRef          // 语句引用的全部物理表/视图（保留声明顺序）
	VirtualCols map[string][]string // 小写 CTE 名或派生子查询别名 -> 虚拟列清单
	CTENames    map[string]bool     // 小写 CTE 名称集合
}

// ResolveTable 按别名或表名查找作用域中的物理表引用
func (s *QueryScope) ResolveTable(aliasOrTable string) (TableRef, bool) {
	if s == nil || aliasOrTable == "" {
		return TableRef{}, false
	}
	for _, ref := range s.Tables {
		if ref.Alias != "" && strings.EqualFold(ref.Alias, aliasOrTable) {
			return ref, true
		}
	}
	for _, ref := range s.Tables {
		if strings.EqualFold(ref.Table, aliasOrTable) {
			return ref, true
		}
	}
	return TableRef{}, false
}

// ResolveVirtualColumns 查找 CTE 或派生子查询别名对应的虚拟列列表
func (s *QueryScope) ResolveVirtualColumns(alias string) ([]string, bool) {
	if s == nil || alias == "" {
		return nil, false
	}
	cols, ok := s.VirtualCols[strings.ToLower(alias)]
	return cols, ok && len(cols) > 0
}

// IsCTE 判断表名是否为当前语句内定义的 CTE（避免诊断层误报「未知表」）
func (s *QueryScope) IsCTE(name string) bool {
	if s == nil {
		return false
	}
	return s.CTENames[strings.ToLower(name)]
}

var aliasStopWords = map[string]bool{
	"ON": true, "USING": true, "WHERE": true, "GROUP": true, "ORDER": true, "HAVING": true,
	"LIMIT": true, "OFFSET": true, "FETCH": true, "UNION": true, "INTERSECT": true, "EXCEPT": true,
	"JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true, "CROSS": true,
	"OUTER": true, "NATURAL": true, "STRAIGHT_JOIN": true, "SET": true, "VALUES": true,
	"SELECT": true, "FROM": true, "INTO": true, "AND": true, "OR": true, "WHEN": true,
	"THEN": true, "ELSE": true, "END": true, "RETURNING": true, "WINDOW": true, "FOR": true,
	"QUALIFY": true, "SETTINGS": true, "FORMAT": true, "PREWHERE": true, "FINAL": true,
}

// ExtractQueryScope 对整条 SQL 语句做宽容双向作用域提取（跨 47 方言零误报）
func ExtractQueryScope(id core.DialectId, stmtSQL string) *QueryScope {
	hashComment := id.Family() == core.FamilyMySQLLike
	toks, _, _ := lexSQLTokensWithOffsets(stmtSQL, hashComment)

	scope := &QueryScope{
		Tables:      []TableRef{},
		VirtualCols: make(map[string][]string),
		CTENames:    make(map[string]bool),
	}
	if len(toks) == 0 {
		return scope
	}

	// 1. 解析前置 CTE：WITH [RECURSIVE] name [(c1, c2)] AS (SELECT ...) [, name2 AS (...)]
	parseCTEs(toks, scope)

	// 2. 提取 FROM / JOIN / UPDATE / DELETE FROM / INSERT INTO 引用的真实表与派生子查询
	seen := make(map[string]bool)
	addRef := func(ref TableRef) {
		if ref.Table == "" {
			return
		}
		if scope.IsCTE(ref.Table) && ref.Schema == "" {
			// 若 CTE 被起别名 `FROM cte_name c`，同步映射虚拟列到新别名
			if ref.Alias != "" {
				if cols, ok := scope.VirtualCols[strings.ToLower(ref.Table)]; ok {
					scope.VirtualCols[strings.ToLower(ref.Alias)] = cols
				}
			}
			return
		}
		key := strings.ToLower(ref.Schema + "|" + ref.Table + "|" + ref.Alias)
		if seen[key] {
			return
		}
		seen[key] = true
		scope.Tables = append(scope.Tables, ref)
	}

	n := len(toks)
	for i := 0; i < n; i++ {
		if !toks[i].isWord || toks[i].quoted {
			continue
		}
		kw := toks[i].upper()
		switch kw {
		case "FROM", "JOIN", "UPDATE", "INTO":
			// 跳过 SELECT ... FROM 以外的 `EXTRACT(YEAR FROM col)` / `TRIM(x FROM s)` / `SUBSTRING(s FROM 1)`
			if kw == "FROM" && isInsideFuncFrom(toks, i) {
				continue
			}
			j := i + 1
			// 跳过 DELETE FROM / INSERT [IGNORE] INTO 之外的修饰词如 ONLY / LOW_PRIORITY
			if j < n && toks[j].isWord && !toks[j].quoted && (toks[j].upper() == "ONLY" || toks[j].upper() == "LATERAL") {
				j++
			}
			// 派生子查询：FROM (SELECT ...) [AS] alias
			if j < n && toks[j].text == "(" {
				closeIdx := findMatchingParen(toks, j)
				if closeIdx > j {
					subCols := extractProjectedColumns(toks[j+1 : closeIdx])
					alias, _ := readOptionalAlias(toks, closeIdx+1)
					if alias != "" && len(subCols) > 0 {
						scope.VirtualCols[strings.ToLower(alias)] = subCols
					}
				}
				continue
			}

			// FROM 后可跟逗号分隔多表：`FROM users u, orders o`
			for j < n {
				ref, nextIdx, ok := readTableRef(toks, j)
				if !ok {
					break
				}
				addRef(ref)
				j = nextIdx
				if kw == "FROM" && j < n && toks[j].text == "," {
					j++
					continue
				}
				break
			}
		}
	}

	return scope
}

func parseCTEs(toks []posTok, scope *QueryScope) {
	if len(toks) == 0 || !toks[0].isWord || toks[0].upper() != "WITH" {
		return
	}
	i := 1
	if i < len(toks) && toks[i].isWord && toks[i].upper() == "RECURSIVE" {
		i++
	}
	for i < len(toks) {
		if !toks[i].isWord {
			break
		}
		cteName := toks[i].raw()
		i++

		var explicitCols []string
		if i < len(toks) && toks[i].text == "(" {
			closeIdx := findMatchingParen(toks, i)
			if closeIdx < 0 {
				break
			}
			for k := i + 1; k < closeIdx; k++ {
				if toks[k].isWord {
					explicitCols = append(explicitCols, toks[k].raw())
				}
			}
			i = closeIdx + 1
		}

		if i >= len(toks) || !toks[i].isWord || toks[i].upper() != "AS" {
			break
		}
		i++
		// 跳过可选 MATERIALIZED / NOT MATERIALIZED
		if i < len(toks) && toks[i].isWord && toks[i].upper() == "NOT" {
			i++
		}
		if i < len(toks) && toks[i].isWord && toks[i].upper() == "MATERIALIZED" {
			i++
		}
		if i >= len(toks) || toks[i].text != "(" {
			break
		}
		closeIdx := findMatchingParen(toks, i)
		if closeIdx < 0 {
			break
		}
		scope.CTENames[strings.ToLower(cteName)] = true
		cols := explicitCols
		if len(cols) == 0 {
			cols = extractProjectedColumns(toks[i+1 : closeIdx])
		}
		if len(cols) > 0 {
			scope.VirtualCols[strings.ToLower(cteName)] = cols
		}
		i = closeIdx + 1
		if i < len(toks) && toks[i].text == "," {
			i++
			continue
		}
		break
	}
}

// extractProjectedColumns 从 SELECT ... FROM 投影区提取每个输出列的对外名称（优先 AS 别名，其次末段列名）
func extractProjectedColumns(toks []posTok) []string {
	start := -1
	for i, t := range toks {
		if t.isWord && !t.quoted && t.upper() == "SELECT" {
			start = i + 1
			break
		}
	}
	if start < 0 || start >= len(toks) {
		return nil
	}
	if toks[start].isWord && !toks[start].quoted && (toks[start].upper() == "DISTINCT" || toks[start].upper() == "ALL") {
		start++
	}
	// 定位顶层 FROM
	end := len(toks)
	depth := 0
	for i := start; i < len(toks); i++ {
		if toks[i].text == "(" {
			depth++
		} else if toks[i].text == ")" && depth > 0 {
			depth--
		} else if depth == 0 && toks[i].isWord && !toks[i].quoted && toks[i].upper() == "FROM" {
			end = i
			break
		}
	}
	if end <= start {
		return nil
	}

	var cols []string
	seen := make(map[string]bool)
	segStart := start
	depth = 0
	emit := func(seg []posTok) {
		if len(seg) == 0 {
			return
		}
		// 若是 * 或 alias.*，无法静态展开为列名，直接跳过
		if seg[len(seg)-1].text == "*" {
			return
		}
		// 1. 优先识别末尾 `AS alias`
		if len(seg) >= 2 && seg[len(seg)-1].isWord && seg[len(seg)-2].isWord && !seg[len(seg)-2].quoted && seg[len(seg)-2].upper() == "AS" {
			name := seg[len(seg)-1].raw()
			if !seen[strings.ToLower(name)] {
				seen[strings.ToLower(name)] = true
				cols = append(cols, name)
			}
			return
		}
		// 2. 隐式别名 `expr alias`（如 `COUNT(*) cnt` 或 `u.name user_name`）
		if len(seg) >= 2 && seg[len(seg)-1].isWord && (seg[len(seg)-2].text == ")" || seg[len(seg)-2].isWord) {
			cand := seg[len(seg)-1].raw()
			if !aliasStopWords[strings.ToUpper(cand)] {
				if !seen[strings.ToLower(cand)] {
					seen[strings.ToLower(cand)] = true
					cols = append(cols, cand)
				}
				return
			}
		}
		// 3. 裸列或 `alias.col`
		last := seg[len(seg)-1]
		if last.isWord && !aliasStopWords[last.upper()] {
			name := last.raw()
			if !seen[strings.ToLower(name)] {
				seen[strings.ToLower(name)] = true
				cols = append(cols, name)
			}
		}
	}

	for i := start; i < end; i++ {
		if toks[i].text == "(" {
			depth++
		} else if toks[i].text == ")" && depth > 0 {
			depth--
		} else if depth == 0 && toks[i].text == "," {
			emit(toks[segStart:i])
			segStart = i + 1
		}
	}
	emit(toks[segStart:end])
	return cols
}

func findMatchingParen(toks []posTok, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(toks); i++ {
		if toks[i].text == "(" {
			depth++
		} else if toks[i].text == ")" {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func isInsideFuncFrom(toks []posTok, fromIdx int) bool {
	depth := 0
	for i := fromIdx - 1; i >= 0; i-- {
		if toks[i].text == ")" {
			depth++
		} else if toks[i].text == "(" {
			if depth == 0 {
				if i > 0 && toks[i-1].isWord {
					fn := toks[i-1].upper()
					return fn == "EXTRACT" || fn == "TRIM" || fn == "SUBSTRING" || fn == "SUBSTR" || fn == "OVERLAY"
				}
				return false
			}
			depth--
		}
	}
	return false
}

func readTableRef(toks []posTok, i int) (TableRef, int, bool) {
	n := len(toks)
	if i >= n || !toks[i].isWord {
		return TableRef{}, i, false
	}
	if !toks[i].quoted && aliasStopWords[toks[i].upper()] {
		return TableRef{}, i, false
	}

	var parts []string
	parts = append(parts, toks[i].raw())
	j := i + 1
	// 支持 schema.table 或 catalog.schema.table
	for j+1 < n && toks[j].text == "." && toks[j+1].isWord {
		parts = append(parts, toks[j+1].raw())
		j += 2
	}

	var ref TableRef
	if len(parts) == 1 {
		ref.Table = parts[0]
	} else {
		ref.Schema = parts[len(parts)-2]
		ref.Table = parts[len(parts)-1]
	}

	alias, nextIdx := readOptionalAlias(toks, j)
	ref.Alias = alias
	return ref, nextIdx, true
}

func readOptionalAlias(toks []posTok, i int) (string, int) {
	n := len(toks)
	if i >= n {
		return "", i
	}
	if toks[i].isWord && !toks[i].quoted && toks[i].upper() == "AS" {
		if i+1 < n && toks[i+1].isWord {
			return toks[i+1].raw(), i + 2
		}
		return "", i
	}
	if toks[i].isWord {
		if !toks[i].quoted && aliasStopWords[toks[i].upper()] {
			return "", i
		}
		// 排除数字常量或纯符号
		r0 := rune(toks[i].raw()[0])
		if unicode.IsDigit(r0) {
			return "", i
		}
		return toks[i].raw(), i + 1
	}
	return "", i
}
