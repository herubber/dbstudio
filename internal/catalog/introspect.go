package catalog

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// formatRoutineSignature 将参数列表格式化为人类可读的调用签名，如 `sp_demo(IN id int, OUT msg varchar)`
func formatRoutineSignature(name string, params []RoutineParam) string {
	if len(params) == 0 {
		return name + "()"
	}
	parts := make([]string, 0, len(params))
	for _, p := range params {
		var seg []string
		if p.Mode != "" && !strings.EqualFold(p.Mode, "IN") {
			seg = append(seg, strings.ToUpper(p.Mode))
		}
		if p.Name != "" {
			seg = append(seg, p.Name)
		}
		if p.Type != "" {
			seg = append(seg, p.Type)
		}
		parts = append(parts, strings.Join(seg, " "))
	}
	return fmt.Sprintf("%s(%s)", name, strings.Join(parts, ", "))
}

// parsePGRoutineArgs 解析 pg_get_function_arguments 返回的参数串
func parsePGRoutineArgs(argsRaw string) []RoutineParam {
	argsRaw = strings.TrimSpace(argsRaw)
	if argsRaw == "" {
		return nil
	}
	items := splitTopLevelCommas(argsRaw)
	out := make([]RoutineParam, 0, len(items))
	for idx, raw := range items {
		seg := strings.TrimSpace(raw)
		if seg == "" {
			continue
		}
		// 提取并剥离 DEFAULT 表达式，保留模式/名称/类型与默认值
		var defExpr string
		if di := strings.Index(strings.ToUpper(seg), " DEFAULT "); di > 0 {
			defExpr = strings.TrimSpace(seg[di+len(" DEFAULT "):])
			seg = strings.TrimSpace(seg[:di])
		}
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		mode := "IN"
		switch strings.ToUpper(fields[0]) {
		case "IN", "OUT", "INOUT", "VARIADIC":
			mode = strings.ToUpper(fields[0])
			fields = fields[1:]
		}
		if len(fields) == 0 {
			continue
		}
		var name, typ string
		if len(fields) == 1 {
			name = fmt.Sprintf("arg%d", idx+1)
			typ = fields[0]
		} else {
			name = strings.Trim(fields[0], `"`)
			typ = strings.Join(fields[1:], " ")
		}
		out = append(out, RoutineParam{Name: name, Type: typ, Mode: mode, DefaultExpr: defExpr})
	}
	return out
}

func splitTopLevelCommas(s string) []string {
	var parts []string
	depth := 0
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			inQuote = !inQuote
		case '(':
			if !inQuote {
				depth++
			}
		case ')':
			if !inQuote && depth > 0 {
				depth--
			}
		case ',':
			if !inQuote && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if start < len(s) {
		parts = append(parts, s[start:])
	}
	return parts
}

func isValidSQLIdent(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i, r := range s {
		if i == 0 && !(unicode.IsLetter(r) || r == '_') {
			return false
		}
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			return false
		}
	}
	return true
}

func truncateRunes(s string, max int) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) <= max {
		return string(rs)
	}
	return string(rs[:max]) + "..."
}

// IntrospectLiveCatalog 按方言执行轻量、权限容错的运行时活体自省：
// 采集当前精确版本的官方关键字、已装扩展函数与系统存储过程，所有子查询失败均静默降级。
func IntrospectLiveCatalog(ctx context.Context, conn driver.Conn, dial core.DialectId) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{
		Functions: []LiveFunctionInfo{},
		Keywords:  []string{},
	}
	switch dial {
	case core.DialectDoris, core.DialectStarRocks, core.DialectSelectDB:
		return introspectDorisFamily(ctx, conn)
	case core.DialectKingbaseOracle, core.DialectPolarDBO:
		return introspectPG(ctx, conn)
	}
	switch dial.Family() {
	case core.FamilyPGLike:
		return introspectPG(ctx, conn)
	case core.FamilyMySQLLike:
		return introspectMySQL(ctx, conn)
	case core.FamilyTSQL:
		return introspectTSQL(ctx, conn)
	case core.FamilySQLite:
		return introspectSQLite(ctx, conn)
	case core.FamilyClickHouse:
		return introspectClickHouse(ctx, conn)
	case core.FamilyOracleLike:
		return introspectOracleLike(ctx, conn)
	default:
		return out
	}
}

func introspectPG(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}

	// 1. 当前精确版本关键字（PG 9.0+ / KingbaseES / openGauss 均原生支持）
	if rows, err := queryAllRows(ctx, conn, "SELECT word FROM pg_catalog.pg_get_keywords()"); err == nil {
		seen := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			w := strings.ToUpper(strings.TrimSpace(valStr(r, 0)))
			if len(w) >= 2 && isValidSQLIdent(w) {
				if _, dup := seen[w]; !dup {
					seen[w] = struct{}{}
					out.Keywords = append(out.Keywords, w)
				}
			}
		}
		sort.Strings(out.Keywords)
	}

	// 2. 已安装扩展（PostGIS / pg_trgm / pgcrypto / pgvector 等）与带文档的公开系统函数
	verNum := pgServerVersionNum(ctx, conn)
	kindExpr := "CASE WHEN p.proisagg THEN 'aggregate' WHEN p.proiswindow THEN 'window' ELSE 'scalar' END"
	if verNum >= 110000 {
		kindExpr = "CASE p.prokind WHEN 'a' THEN 'aggregate' WHEN 'w' THEN 'window' WHEN 'p' THEN 'procedure' ELSE 'scalar' END"
	}
	sql := fmt.Sprintf(`
		SELECT DISTINCT ON (lower(p.proname), pg_catalog.pg_get_function_identity_arguments(p.oid))
		       p.proname,
		       n.nspname,
		       pg_catalog.pg_get_function_identity_arguments(p.oid) AS args,
		       COALESCE(pg_catalog.pg_get_function_result(p.oid), '') AS ret,
		       COALESCE(pg_catalog.obj_description(p.oid, 'pg_proc'), '') AS doc,
		       %s AS cat
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname NOT IN ('information_schema', 'pg_toast')
		  AND n.nspname NOT LIKE 'pg_temp%%'
		  AND p.proname NOT LIKE '\_%%' ESCAPE '\'
		  AND p.prorettype <> 'trigger'::regtype
		  AND p.prorettype <> 'internal'::regtype
		  AND p.prorettype <> 'cstring'::regtype
		  AND (n.nspname <> 'pg_catalog' OR pg_catalog.obj_description(p.oid, 'pg_proc') IS NOT NULL)
		ORDER BY lower(p.proname), pg_catalog.pg_get_function_identity_arguments(p.oid)
		LIMIT 1200
	`, kindExpr)

	if rows, err := queryAllRows(ctx, conn, sql); err == nil {
		for _, r := range rows {
			name := strings.TrimSpace(valStr(r, 0))
			if !isValidSQLIdent(name) || isPGNoiseFunc(name) {
				continue
			}
			args := strings.TrimSpace(valStr(r, 2))
			if strings.Contains(args, "internal") || strings.Contains(args, "cstring") {
				continue
			}
			out.Functions = append(out.Functions, LiveFunctionInfo{
				Name:        name,
				Schema:      strings.TrimSpace(valStr(r, 1)),
				Signature:   fmt.Sprintf("%s(%s)", name, args),
				ReturnType:  strings.TrimSpace(valStr(r, 3)),
				Description: truncateRunes(valStr(r, 4), 180),
				Category:    strings.TrimSpace(valStr(r, 5)),
			})
		}
	}
	return out
}

func isPGNoiseFunc(name string) bool {
	lower := strings.ToLower(name)
	for _, suf := range []string{"_in", "_out", "_recv", "_send", "_typmodin", "_typmodout", "_analyze", "_handler", "_validator"} {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

func introspectMySQL(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	// MySQL 8.0+ 精确关键字表（5.7 无此表，自动容错跳过）
	if rows, err := queryAllRows(ctx, conn, "SELECT WORD FROM information_schema.KEYWORDS ORDER BY WORD"); err == nil {
		for _, r := range rows {
			w := strings.ToUpper(strings.TrimSpace(valStr(r, 0)))
			if len(w) >= 2 && isValidSQLIdent(w) {
				out.Keywords = append(out.Keywords, w)
			}
		}
	}
	return out
}

func introspectDorisFamily(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	if rows, err := queryAllRows(ctx, conn, "SHOW BUILTIN FUNCTIONS"); err == nil {
		seen := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			name := strings.TrimSpace(valStr(r, 0))
			if !isValidSQLIdent(name) {
				continue
			}
			u := strings.ToUpper(name)
			if _, dup := seen[u]; dup {
				continue
			}
			seen[u] = struct{}{}
			out.Functions = append(out.Functions, LiveFunctionInfo{
				Name:        name,
				Signature:   name + "(...)",
				Description: "当前实例内置函数（活体自省）",
				Category:    "scalar",
			})
		}
	}
	return out
}

func introspectTSQL(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	sql := `
		SELECT TOP 350 o.name, RTRIM(o.type), s.name
		FROM sys.all_objects o
		JOIN sys.schemas s ON o.schema_id = s.schema_id
		WHERE o.is_ms_shipped = 1
		  AND o.type IN ('P', 'FN', 'IF', 'TF')
		  AND (o.name LIKE 'sp\_%' ESCAPE '\' OR o.name LIKE 'fn\_%' ESCAPE '\')
		ORDER BY o.name
	`
	if rows, err := queryAllRows(ctx, conn, sql); err == nil {
		for _, r := range rows {
			name := strings.TrimSpace(valStr(r, 0))
			if name == "" {
				continue
			}
			otype := strings.ToUpper(strings.TrimSpace(valStr(r, 1)))
			cat := "system"
			sig := name + "(...)"
			desc := "SQL Server 系统函数（活体自省）"
			if otype == "P" {
				cat = "procedure"
				sig = "EXEC " + name
				desc = "SQL Server 系统存储过程（活体自省）"
			}
			out.Functions = append(out.Functions, LiveFunctionInfo{
				Name:        name,
				Schema:      strings.TrimSpace(valStr(r, 2)),
				Signature:   sig,
				Description: desc,
				Category:    cat,
			})
		}
	}
	return out
}

func introspectSQLite(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	if rows, err := queryAllRows(ctx, conn, "PRAGMA function_list"); err == nil {
		seen := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			name := strings.TrimSpace(valStr(r, 0))
			if !isValidSQLIdent(name) {
				continue
			}
			u := strings.ToUpper(name)
			if _, dup := seen[u]; dup {
				continue
			}
			seen[u] = struct{}{}
			ftype := strings.TrimSpace(valStr(r, 2))
			cat := "scalar"
			if ftype == "w" {
				cat = "window"
			} else if ftype == "v" {
				cat = "table"
			}
			narg, _ := strconv.Atoi(strings.TrimSpace(valStr(r, 4)))
			sig := name + "(...)"
			switch narg {
			case 0:
				sig = name + "()"
			case 1:
				sig = name + "(x)"
			case 2:
				sig = name + "(x, y)"
			case 3:
				sig = name + "(x, y, z)"
			}
			out.Functions = append(out.Functions, LiveFunctionInfo{
				Name:        name,
				Signature:   sig,
				Description: "SQLite 当前实例内置/扩展函数（PRAGMA function_list）",
				Category:    cat,
			})
		}
	}
	return out
}

func introspectClickHouse(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	if rows, err := queryAllRows(ctx, conn, "SELECT keyword FROM system.keywords ORDER BY keyword"); err == nil {
		for _, r := range rows {
			w := strings.ToUpper(strings.TrimSpace(valStr(r, 0)))
			if len(w) >= 2 && isValidSQLIdent(w) {
				out.Keywords = append(out.Keywords, w)
			}
		}
	}
	if rows, err := queryAllRows(ctx, conn, `
		SELECT name, is_aggregate, COALESCE(description, '')
		FROM system.functions
		ORDER BY name
		LIMIT 1000
	`); err == nil {
		for _, r := range rows {
			name := strings.TrimSpace(valStr(r, 0))
			if !isValidSQLIdent(name) {
				continue
			}
			cat := "scalar"
			if valBool(r, 1) {
				cat = "aggregate"
			}
			out.Functions = append(out.Functions, LiveFunctionInfo{
				Name:        name,
				Signature:   name + "(...)",
				Description: truncateRunes(valStr(r, 2), 180),
				Category:    cat,
			})
		}
	}
	return out
}

func introspectOracleLike(ctx context.Context, conn driver.Conn) LiveCatalogSnapshot {
	out := LiveCatalogSnapshot{Functions: []LiveFunctionInfo{}, Keywords: []string{}}
	sql := `
		SELECT OBJECT_NAME, PROCEDURE_NAME, OWNER
		FROM ALL_PROCEDURES
		WHERE OWNER IN ('SYS', USER) AND PROCEDURE_NAME IS NOT NULL
		  AND OBJECT_NAME LIKE 'DBMS\_%' ESCAPE '\'
		  AND ROWNUM <= 300
	`
	if rows, err := queryAllRows(ctx, conn, sql); err == nil {
		seen := make(map[string]struct{}, len(rows))
		for _, r := range rows {
			pkg := strings.TrimSpace(valStr(r, 0))
			proc := strings.TrimSpace(valStr(r, 1))
			if pkg == "" || proc == "" {
				continue
			}
			full := pkg + "." + proc
			u := strings.ToUpper(full)
			if _, dup := seen[u]; dup {
				continue
			}
			seen[u] = struct{}{}
			out.Functions = append(out.Functions, LiveFunctionInfo{
				Name:        full,
				Schema:      strings.TrimSpace(valStr(r, 2)),
				Signature:   full + "(...)",
				Description: "系统内置包过程（活体自省）",
				Category:    "system",
			})
		}
	}
	return out
}

// ListForeignKeyEdges 按方言批量采集当前 schema 下全部表间外键关系边（零 N+1 查询）
func ListForeignKeyEdges(ctx context.Context, conn driver.Conn, dial core.DialectId, schema string) []ForeignKeyEdge {
	out := []ForeignKeyEdge{}
	switch dial {
	case core.DialectKingbaseOracle, core.DialectPolarDBO:
		return listPGForeignKeys(ctx, conn, schema)
	}
	switch dial.Family() {
	case core.FamilyPGLike:
		return listPGForeignKeys(ctx, conn, schema)
	case core.FamilyMySQLLike:
		return listMySQLForeignKeys(ctx, conn, schema)
	case core.FamilyTSQL:
		return listTSQLForeignKeys(ctx, conn, schema)
	case core.FamilySQLite:
		return listSQLiteForeignKeys(ctx, conn)
	case core.FamilyOracleLike:
		return listOracleForeignKeys(ctx, conn, schema)
	default:
		return out
	}
}

func listPGForeignKeys(ctx context.Context, conn driver.Conn, schema string) []ForeignKeyEdge {
	schExpr := "current_schema()"
	if strings.TrimSpace(schema) != "" {
		schExpr = "'" + escSQL(schema) + "'"
	}
	sql := fmt.Sprintf(`
		SELECT c.relname AS from_tbl,
		       a1.attname AS from_col,
		       rc.relname AS to_tbl,
		       a2.attname AS to_col
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_class rc ON rc.oid = con.confrelid
		JOIN pg_catalog.pg_attribute a1 ON a1.attrelid = con.conrelid AND a1.attnum = con.conkey[1]
		JOIN pg_catalog.pg_attribute a2 ON a2.attrelid = con.confrelid AND a2.attnum = con.confkey[1]
		WHERE con.contype = 'f' AND n.nspname = %s
		ORDER BY c.relname, a1.attname
		LIMIT 500
	`, schExpr)
	return collectFKEdges(ctx, conn, sql)
}

func listMySQLForeignKeys(ctx context.Context, conn driver.Conn, schema string) []ForeignKeyEdge {
	dbExpr := "DATABASE()"
	if strings.TrimSpace(schema) != "" {
		dbExpr = "'" + escSQL(schema) + "'"
	}
	sql := fmt.Sprintf(`
		SELECT TABLE_NAME, COLUMN_NAME, REFERENCED_TABLE_NAME, REFERENCED_COLUMN_NAME
		FROM information_schema.KEY_COLUMN_USAGE
		WHERE BINARY TABLE_SCHEMA = %s AND REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY TABLE_NAME, COLUMN_NAME
		LIMIT 500
	`, dbExpr)
	return collectFKEdges(ctx, conn, sql)
}

func listTSQLForeignKeys(ctx context.Context, conn driver.Conn, schema string) []ForeignKeyEdge {
	sch := strings.TrimSpace(schema)
	if sch == "" {
		sch = "dbo"
	}
	sql := fmt.Sprintf(`
		SELECT TOP 500
		       tp.name AS from_tbl, cp.name AS from_col,
		       tr.name AS to_tbl, cr.name AS to_col
		FROM sys.foreign_key_columns fkc
		JOIN sys.tables tp ON tp.object_id = fkc.parent_object_id
		JOIN sys.schemas sp ON sp.schema_id = tp.schema_id
		JOIN sys.columns cp ON cp.object_id = fkc.parent_object_id AND cp.column_id = fkc.parent_column_id
		JOIN sys.tables tr ON tr.object_id = fkc.referenced_object_id
		JOIN sys.columns cr ON cr.object_id = fkc.referenced_object_id AND cr.column_id = fkc.referenced_column_id
		WHERE sp.name = N'%s'
		ORDER BY tp.name, cp.name
	`, escSQL(sch))
	return collectFKEdges(ctx, conn, sql)
}

func listOracleForeignKeys(ctx context.Context, conn driver.Conn, schema string) []ForeignKeyEdge {
	ownerExpr := "USER"
	if strings.TrimSpace(schema) != "" {
		ownerExpr = "'" + escSQL(strings.ToUpper(schema)) + "'"
	}
	sql := fmt.Sprintf(`
		SELECT a.TABLE_NAME, a.COLUMN_NAME, c_pk.TABLE_NAME, b.COLUMN_NAME
		FROM ALL_CONS_COLUMNS a
		JOIN ALL_CONSTRAINTS c ON a.OWNER = c.OWNER AND a.CONSTRAINT_NAME = c.CONSTRAINT_NAME
		JOIN ALL_CONSTRAINTS c_pk ON c.R_OWNER = c_pk.OWNER AND c.R_CONSTRAINT_NAME = c_pk.CONSTRAINT_NAME
		JOIN ALL_CONS_COLUMNS b ON c_pk.OWNER = b.OWNER AND c_pk.CONSTRAINT_NAME = b.CONSTRAINT_NAME AND b.POSITION = a.POSITION
		WHERE c.CONSTRAINT_TYPE = 'R' AND a.OWNER = %s AND ROWNUM <= 500
	`, ownerExpr)
	return collectFKEdges(ctx, conn, sql)
}

func listSQLiteForeignKeys(ctx context.Context, conn driver.Conn) []ForeignKeyEdge {
	out := []ForeignKeyEdge{}
	tblRows, err := queryAllRows(ctx, conn, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name LIMIT 120")
	if err != nil {
		return out
	}
	for _, tr := range tblRows {
		tname := strings.TrimSpace(valStr(tr, 0))
		if tname == "" {
			continue
		}
		fkRows, fErr := queryAllRows(ctx, conn, fmt.Sprintf(`PRAGMA foreign_key_list("%s")`, strings.ReplaceAll(tname, `"`, `""`)))
		if fErr != nil {
			continue
		}
		for _, r := range fkRows {
			toTbl := strings.TrimSpace(valStr(r, 2))
			fromCol := strings.TrimSpace(valStr(r, 3))
			toCol := strings.TrimSpace(valStr(r, 4))
			if toTbl != "" && fromCol != "" {
				if toCol == "" {
					toCol = "id"
				}
				out = append(out, ForeignKeyEdge{
					FromTable: tname,
					FromCol:   fromCol,
					ToTable:   toTbl,
					ToCol:     toCol,
				})
			}
		}
	}
	return out
}

func collectFKEdges(ctx context.Context, conn driver.Conn, sql string) []ForeignKeyEdge {
	out := []ForeignKeyEdge{}
	rows, err := queryAllRows(ctx, conn, sql)
	if err != nil {
		return out
	}
	seen := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		ft := strings.TrimSpace(valStr(r, 0))
		fc := strings.TrimSpace(valStr(r, 1))
		tt := strings.TrimSpace(valStr(r, 2))
		tc := strings.TrimSpace(valStr(r, 3))
		if ft == "" || fc == "" || tt == "" || tc == "" {
			continue
		}
		key := strings.ToLower(ft + "|" + fc + "|" + tt + "|" + tc)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ForeignKeyEdge{
			FromTable: ft,
			FromCol:   fc,
			ToTable:   tt,
			ToCol:     tc,
		})
	}
	return out
}
