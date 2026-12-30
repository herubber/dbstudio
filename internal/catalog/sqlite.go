package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
)

type sqliteProvider struct{}

func (sqliteProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	rows, err := queryAllRows(ctx, conn, "PRAGMA database_list")
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 1); name != "" {
			out = append(out, DatabaseInfo{Name: name})
		}
	}
	return out, nil
}

func (sqliteProvider) ListSchemas(_ context.Context, _ driver.Conn) ([]SchemaInfo, error) {
	return []SchemaInfo{}, nil
}

func (sqliteProvider) ListTables(ctx context.Context, conn driver.Conn, _ string) ([]TableSummary, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT name, type
		FROM sqlite_master
		WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%'
		ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	out := make([]TableSummary, 0, len(rows))
	for _, r := range rows {
		name := valStr(r, 0)
		if name == "" {
			continue
		}
		kind := KindTable
		if strings.EqualFold(valStr(r, 1), "view") {
			kind = KindView
		}
		out = append(out, TableSummary{Name: name, Kind: kind})
	}
	return out, nil
}

func (sqliteProvider) IntrospectTable(ctx context.Context, conn driver.Conn, _, table string) (*TableSchema, error) {
	table = strings.TrimSpace(table)
	if table == "" {
		return nil, core.NewError(core.CodeBadRequest, "表名不能为空", nil)
	}

	masterRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT type, COALESCE(sql, '') FROM sqlite_master
		WHERE type IN ('table', 'view') AND name = '%s'
	`, escSQL(table)))
	if err != nil {
		return nil, err
	}
	if len(masterRows) == 0 {
		return nil, core.NewError(core.CodeNotFound, "表不存在: "+table, nil)
	}
	kind := KindTable
	if strings.EqualFold(valStr(masterRows[0], 0), "view") {
		kind = KindView
	}
	rawCreateOrig := valStr(masterRows[0], 1)
	rawCreateSQL := strings.ToUpper(rawCreateOrig)
	hasAutoIncKeyword := strings.Contains(rawCreateSQL, "AUTOINCREMENT")

	ts := initEmptyTableSchema("", table, kind)
	quoted := dialect.QuoteIdent(table, core.DialectSQLite, core.QuoteAlways)

	// 1. 列与主键序（优先 PRAGMA table_xinfo 以识别 SQLite 3.31+ 生成列，旧版自动回退 table_info）
	colRows, err := queryAllRows(ctx, conn, fmt.Sprintf("PRAGMA table_xinfo(%s)", quoted))
	if err != nil {
		colRows, err = queryAllRows(ctx, conn, fmt.Sprintf("PRAGMA table_info(%s)", quoted))
		if err != nil {
			return nil, err
		}
	}
	type pkItem struct {
		ord  int
		name string
	}
	var pkItems []pkItem
	for _, r := range colRows {
		// table_xinfo 第 6 列 hidden: 0=普通列, 1=内部隐藏列, 2=VIRTUAL 生成列, 3=STORED 生成列
		hidden := 0
		if len(r) > 6 {
			if hp := valInt64Ptr(r, 6); hp != nil {
				hidden = int(*hp)
			}
		}
		if hidden == 1 {
			continue
		}
		ord := 0
		if p := valInt64Ptr(r, 0); p != nil {
			ord = int(*p) + 1
		}
		name := valStr(r, 1)
		dataType := valStr(r, 2)
		notNull := valBool(r, 3)
		defPtr := valStrPtr(r, 4)
		pkOrd := 0
		if p := valInt64Ptr(r, 5); p != nil {
			pkOrd = int(*p)
		}
		isPK := pkOrd > 0
		if isPK {
			pkItems = append(pkItems, pkItem{ord: pkOrd, name: name})
		}
		genExpr := ""
		genStored := false
		if hidden == 2 || hidden == 3 {
			genExpr = extractSQLiteGeneratedExpr(rawCreateOrig, name)
			genStored = hidden == 3
			defPtr = nil
		}
		autoInc := isPK && hasAutoIncKeyword && strings.EqualFold(strings.TrimSpace(dataType), "INTEGER")
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:            name,
			Ordinal:         ord,
			DataType:        dataType,
			Nullable:        !notNull && !isPK,
			DefaultExpr:     defPtr,
			AutoIncrement:   autoInc,
			IsPrimaryKey:    isPK,
			GeneratedExpr:   genExpr,
			GeneratedStored: genStored,
		})
	}
	// 按 pkOrd 排序还原复合主键列序
	for i := 0; i < len(pkItems); i++ {
		for j := i + 1; j < len(pkItems); j++ {
			if pkItems[j].ord < pkItems[i].ord {
				pkItems[i], pkItems[j] = pkItems[j], pkItems[i]
			}
		}
	}
	for _, p := range pkItems {
		ts.PrimaryKey = append(ts.PrimaryKey, p.name)
	}

	// 2. 索引（PRAGMA index_list + PRAGMA index_info + sqlite_master 解析 WHERE 条件谓词）
	idxWhereMap := make(map[string]string)
	if masterIdxRows, err := queryAllRows(ctx, conn, fmt.Sprintf(
		"SELECT name, COALESCE(sql, '') FROM sqlite_master WHERE type = 'index' AND tbl_name = '%s'",
		escSQL(table),
	)); err == nil {
		for _, mr := range masterIdxRows {
			if nm := valStr(mr, 0); nm != "" {
				if pred := extractSQLiteIndexWhere(valStr(mr, 1)); pred != "" {
					idxWhereMap[strings.ToLower(nm)] = pred
				}
			}
		}
	}
	if idxList, err := queryAllRows(ctx, conn, fmt.Sprintf("PRAGMA index_list(%s)", quoted)); err == nil {
		for _, r := range idxList {
			idxName := valStr(r, 1)
			origin := valStr(r, 3) // c=CREATE INDEX, u=UNIQUE constraint, pk=PRIMARY KEY
			if idxName == "" || origin == "pk" {
				continue
			}
			unique := valBool(r, 2)
			infoRows, err := queryAllRows(ctx, conn, fmt.Sprintf("PRAGMA index_info(%s)", dialect.QuoteIdent(idxName, core.DialectSQLite, core.QuoteAlways)))
			if err != nil {
				continue
			}
			cols := make([]string, 0, len(infoRows))
			for _, ir := range infoRows {
				if cn := valStr(ir, 2); cn != "" {
					cols = append(cols, cn)
				}
			}
			if len(cols) > 0 {
				ts.Indexes = append(ts.Indexes, IndexDef{
					Name:    idxName,
					Columns: cols,
					Unique:  unique,
					Where:   idxWhereMap[strings.ToLower(idxName)],
				})
			}
		}
	}

	// 3. 外键（PRAGMA foreign_key_list）
	if fkRows, err := queryAllRows(ctx, conn, fmt.Sprintf("PRAGMA foreign_key_list(%s)", quoted)); err == nil {
		fkOrder := make([]string, 0)
		fkMap := make(map[string]*ForeignKeyDef)
		for _, r := range fkRows {
			id := valStr(r, 0)
			fkName := fmt.Sprintf("fk_%s_%s", table, id)
			fk, ok := fkMap[id]
			if !ok {
				fk = &ForeignKeyDef{
					Name:       fkName,
					Columns:    []string{},
					RefTable:   valStr(r, 2),
					RefColumns: []string{},
					OnUpdate:   valStr(r, 5),
					OnDelete:   valStr(r, 6),
				}
				fkMap[id] = fk
				fkOrder = append(fkOrder, id)
			}
			fk.Columns = append(fk.Columns, valStr(r, 3))
			fk.RefColumns = append(fk.RefColumns, valStr(r, 4))
		}
		for _, id := range fkOrder {
			ts.ForeignKeys = append(ts.ForeignKeys, *fkMap[id])
		}
	}

	// 4. 触发器
	if trigRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT name, COALESCE(sql, '') FROM sqlite_master
		WHERE type = 'trigger' AND tbl_name = '%s'
		ORDER BY name
	`, escSQL(table))); err == nil {
		for _, r := range trigRows {
			if name := valStr(r, 0); name != "" {
				ts.Triggers = append(ts.Triggers, TriggerDef{Name: name, SQL: valStr(r, 1)})
			}
		}
	}

	// 5. CHECK 检查约束（从 sqlite_master CREATE TABLE 原文词法提取表级与列级 CHECK）
	if kind == KindTable && rawCreateOrig != "" {
		ts.Checks = extractSQLiteChecks(rawCreateOrig, table)
	}

	return ts, nil
}

func (sqliteProvider) ListRoutines(ctx context.Context, conn driver.Conn, _ string) ([]RoutineInfo, error) {
	rows, err := queryAllRows(ctx, conn, `
		SELECT name FROM sqlite_master WHERE type = 'trigger' ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	out := make([]RoutineInfo, 0, len(rows))
	for _, r := range rows {
		if name := valStr(r, 0); name != "" {
			out = append(out, RoutineInfo{Name: name, Kind: KindTrigger})
		}
	}
	return out, nil
}

func (sqliteProvider) GetObjectSource(ctx context.Context, conn driver.Conn, kind ObjectKind, _, name string) (string, error) {
	var typ string
	switch kind {
	case ObjectTable:
		typ = "table"
	case ObjectView:
		typ = "view"
	case ObjectTrigger:
		typ = "trigger"
	default:
		return "", core.NewError(core.CodeUnsupported, "SQLite 不支持查看该对象源码: "+string(kind), nil)
	}
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT sql FROM sqlite_master WHERE type = '%s' AND name = '%s' AND sql IS NOT NULL
	`, typ, escSQL(name)))
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", core.NewError(core.CodeNotFound, "对象不存在: "+name, nil)
	}
	return valStr(rows[0], 0), nil
}

// extractSQLiteIndexWhere 从 SQLite CREATE INDEX 语句中提取顶层 WHERE 条件谓词（跳过字符串与括号嵌套）
func extractSQLiteIndexWhere(sql string) string {
	s := strings.TrimSpace(sql)
	if s == "" {
		return ""
	}
	depth := 0
	inQuote := byte(0)
	isWordChar := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if inQuote == '[' {
				if ch == ']' {
					inQuote = 0
				}
			} else if ch == inQuote {
				if i+1 < len(s) && s[i+1] == inQuote {
					i++
				} else {
					inQuote = 0
				}
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' || ch == '[' {
			inQuote = ch
			continue
		}
		if ch == '(' {
			depth++
			continue
		}
		if ch == ')' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && i+5 <= len(s) && strings.EqualFold(s[i:i+5], "WHERE") {
			prevOK := i == 0 || !isWordChar(s[i-1])
			nextOK := i+5 == len(s) || !isWordChar(s[i+5])
			if prevOK && nextOK {
				return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s[i+5:]), ";"))
			}
		}
	}
	return ""
}

// extractSQLiteGeneratedExpr 从 SQLite CREATE TABLE 原文中提取指定列的 GENERATED ALWAYS AS (...) 表达式
func extractSQLiteGeneratedExpr(createSQL, colName string) string {
	openIdx := strings.IndexByte(createSQL, '(')
	if openIdx < 0 {
		return ""
	}
	body, _, ok := extractParenGroup(createSQL, openIdx)
	if !ok {
		return ""
	}
	// 按顶层逗号切分各个列/约束定义
	var parts []string
	depth := 0
	inQuote := byte(0)
	start := 0
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if inQuote != 0 {
			if inQuote == '[' {
				if ch == ']' {
					inQuote = 0
				}
			} else if ch == inQuote {
				if i+1 < len(body) && body[i+1] == inQuote {
					i++
				} else {
					inQuote = 0
				}
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' || ch == '[' {
			inQuote = ch
			continue
		}
		switch ch {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(body[start:i]))
				start = i + 1
			}
		}
	}
	if tail := strings.TrimSpace(body[start:]); tail != "" {
		parts = append(parts, tail)
	}

	target := strings.ToLower(strings.TrimSpace(colName))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		// 提取首个标识符（支持 "col" / `col` / [col] / col）
		firstTok := ""
		switch seg[0] {
		case '"', '`':
			if end := strings.IndexByte(seg[1:], seg[0]); end >= 0 {
				firstTok = seg[1 : 1+end]
			}
		case '[':
			if end := strings.IndexByte(seg[1:], ']'); end >= 0 {
				firstTok = seg[1 : 1+end]
			}
		default:
			if f := strings.Fields(seg); len(f) > 0 {
				firstTok = f[0]
			}
		}
		if !strings.EqualFold(firstTok, target) {
			continue
		}
		up := strings.ToUpper(seg)
		asIdx := strings.Index(up, " AS ")
		if asIdx < 0 {
			asIdx = strings.Index(up, " AS(")
		}
		if asIdx < 0 {
			continue
		}
		rest := seg[asIdx+3:]
		pIdx := strings.IndexByte(rest, '(')
		if pIdx < 0 {
			continue
		}
		if expr, _, ok := extractParenGroup(rest, pIdx); ok {
			return expr
		}
	}
	return ""
}

// extractSQLiteChecks 从 SQLite CREATE TABLE 语句中词法提取全部列级与表级 CHECK (...) 约束（跳过注释与字符串字面量）
func extractSQLiteChecks(createSQL, table string) []CheckDef {
	openIdx := strings.IndexByte(createSQL, '(')
	if openIdx < 0 {
		return []CheckDef{}
	}
	body, _, ok := extractParenGroup(createSQL, openIdx)
	if !ok {
		return []CheckDef{}
	}

	isWord := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
	}
	unquoteIdent := func(tok string) string {
		t := strings.TrimSpace(tok)
		if len(t) >= 2 {
			if (t[0] == '"' && t[len(t)-1] == '"') || (t[0] == '`' && t[len(t)-1] == '`') || (t[0] == '[' && t[len(t)-1] == ']') {
				return t[1 : len(t)-1]
			}
		}
		return t
	}

	out := make([]CheckDef, 0)
	seq := 0
	inQuote := byte(0)
	lastConstraintName := ""

	for i := 0; i < len(body); i++ {
		ch := body[i]
		if inQuote != 0 {
			if inQuote == '[' {
				if ch == ']' {
					inQuote = 0
				}
			} else if ch == inQuote {
				if i+1 < len(body) && body[i+1] == inQuote {
					i++
				} else {
					inQuote = 0
				}
			}
			continue
		}
		if ch == '-' && i+1 < len(body) && body[i+1] == '-' {
			for i < len(body) && body[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < len(body) && body[i+1] == '*' {
			i += 2
			for i+1 < len(body) && !(body[i] == '*' && body[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' || ch == '[' {
			inQuote = ch
			continue
		}
		if ch == ',' {
			lastConstraintName = ""
			continue
		}

		// 识别 CONSTRAINT <name>
		if i+10 <= len(body) && strings.EqualFold(body[i:i+10], "CONSTRAINT") {
			prevOK := i == 0 || !isWord(body[i-1])
			nextOK := i+10 < len(body) && !isWord(body[i+10])
			if prevOK && nextOK {
				j := i + 10
				for j < len(body) && (body[j] == ' ' || body[j] == '\t' || body[j] == '\r' || body[j] == '\n') {
					j++
				}
				if j < len(body) {
					if body[j] == '"' || body[j] == '`' || body[j] == '[' {
						endCh := body[j]
						if endCh == '[' {
							endCh = ']'
						}
						k := j + 1
						for k < len(body) && body[k] != endCh {
							k++
						}
						if k < len(body) {
							lastConstraintName = unquoteIdent(body[j : k+1])
							i = k
							continue
						}
					} else if isWord(body[j]) {
						k := j
						for k < len(body) && isWord(body[k]) {
							k++
						}
						lastConstraintName = body[j:k]
						i = k - 1
						continue
					}
				}
			}
		}

		// 识别 CHECK (...)
		if i+5 <= len(body) && strings.EqualFold(body[i:i+5], "CHECK") {
			prevOK := i == 0 || !isWord(body[i-1])
			nextOK := i+5 == len(body) || !isWord(body[i+5])
			if prevOK && nextOK {
				j := i + 5
				for j < len(body) && (body[j] == ' ' || body[j] == '\t' || body[j] == '\r' || body[j] == '\n') {
					j++
				}
				if j < len(body) && body[j] == '(' {
					if expr, endPos, okGrp := extractParenGroup(body, j); okGrp {
						seq++
						cname := lastConstraintName
						if cname == "" {
							cname = fmt.Sprintf("ck_%s_%d", table, seq)
						}
						out = append(out, CheckDef{
							Name:       cname,
							Expression: strings.TrimSpace(expr),
						})
						lastConstraintName = ""
						i = j + endPos - 1
						continue
					}
				}
			}
		}
	}
	return out
}
