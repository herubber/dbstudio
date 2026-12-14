package pipeline

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

var typeLenRe = regexp.MustCompile(`\(\s*(\d+)(?:\s*,\s*(\d+))?\s*\)`)

// TranslateTableSchema 将源表权威模型映射为目标方言的精准表模型，绝不静默丢弃精度告警
func TranslateTableSchema(
	src catalog.TableSchema,
	srcDialect core.DialectId,
	dstDialect core.DialectId,
	targetSchema string,
	targetTable string,
) (catalog.TableSchema, []string) {
	dst := src
	if targetSchema != "" {
		dst.Schema = targetSchema
	}
	if targetTable != "" {
		dst.Name = targetTable
	}
	if dstDialect.Family() == core.FamilySQLite {
		dst.Schema = ""
	}
	// 非 MySQL 系清空 MySQL 专属存储引擎与字符集字段
	if dstDialect.Family() != core.FamilyMySQLLike {
		dst.Engine = ""
		dst.Charset = ""
		dst.Collation = ""
	}

	var warnings []string
	sameFamily := srcDialect.Family() == dstDialect.Family()

	dst.Columns = make([]catalog.ColumnDef, len(src.Columns))
	for i, col := range src.Columns {
		c := col
		if !sameFamily {
			mapped, warn := MapColumnType(col.DataType, srcDialect, dstDialect)
			c.DataType = mapped
			if warn != "" {
				warnings = append(warnings, fmt.Sprintf("列 %s.%s: %s", dst.Name, col.Name, warn))
			}
			// 跨方言迁移时清理方言专属函数默认值或提示
			if c.DefaultExpr != nil {
				c.DefaultExpr = translateDefaultExpr(c.DefaultExpr, dstDialect)
			}
		}
		dst.Columns[i] = c
	}

	dst.PrimaryKey = append([]string{}, src.PrimaryKey...)
	dst.Indexes = make([]catalog.IndexDef, len(src.Indexes))
	for i, idx := range src.Indexes {
		cp := idx
		cp.Columns = append([]string{}, idx.Columns...)
		dst.Indexes[i] = cp
	}
	dst.ForeignKeys = make([]catalog.ForeignKeyDef, len(src.ForeignKeys))
	for i, fk := range src.ForeignKeys {
		cp := fk
		cp.Columns = append([]string{}, fk.Columns...)
		cp.RefColumns = append([]string{}, fk.RefColumns...)
		if targetSchema != "" && dstDialect.Family() != core.FamilySQLite {
			cp.RefSchema = targetSchema
		} else if dstDialect.Family() == core.FamilySQLite {
			cp.RefSchema = ""
		}
		dst.ForeignKeys[i] = cp
	}
	dst.Checks = append([]catalog.CheckDef{}, src.Checks...)
	dst.Triggers = nil // 触发器由独立源码恢复管道处理，不混入建表模型

	return dst, warnings
}

// MapColumnType 通过方言规则库先归一为规范逻辑类型，再映射为目标方言的原生类型
func MapColumnType(nativeType string, srcDialect, dstDialect core.DialectId) (string, string) {
	raw := strings.TrimSpace(nativeType)
	if raw == "" {
		return defaultTextType(dstDialect), ""
	}
	norm := normalizeType(raw, srcDialect)
	p1, p2 := extractTypeParams(raw)

	switch dstDialect.Family() {
	case core.FamilyMySQLLike:
		switch norm {
		case "bool":
			return "TINYINT(1)", ""
		case "smallint":
			return "SMALLINT", ""
		case "int":
			return "INT", ""
		case "bigint":
			return "BIGINT", ""
		case "decimal":
			if p1 != "" && p2 != "" {
				return fmt.Sprintf("DECIMAL(%s,%s)", p1, p2), ""
			}
			return "DECIMAL(20,6)", ""
		case "float":
			return "DOUBLE", ""
		case "varchar":
			if p1 != "" {
				return fmt.Sprintf("VARCHAR(%s)", p1), ""
			}
			return "VARCHAR(255)", ""
		case "text":
			return "LONGTEXT", ""
		case "blob":
			return "LONGBLOB", ""
		case "date":
			return "DATE", ""
		case "time":
			return "TIME", ""
		case "timestamp":
			return "DATETIME", ""
		case "json":
			return "JSON", ""
		case "uuid":
			return "CHAR(36)", ""
		default:
			return "TEXT", fmt.Sprintf("类型 %q 降级映射为 TEXT", raw)
		}

	case core.FamilyPGLike:
		switch norm {
		case "bool":
			return "BOOLEAN", ""
		case "smallint":
			return "SMALLINT", ""
		case "int":
			return "INTEGER", ""
		case "bigint":
			return "BIGINT", ""
		case "decimal":
			if p1 != "" && p2 != "" {
				return fmt.Sprintf("NUMERIC(%s,%s)", p1, p2), ""
			}
			return "NUMERIC", ""
		case "float":
			return "DOUBLE PRECISION", ""
		case "varchar":
			if p1 != "" {
				return fmt.Sprintf("VARCHAR(%s)", p1), ""
			}
			return "VARCHAR(255)", ""
		case "text":
			return "TEXT", ""
		case "blob":
			return "BYTEA", ""
		case "date":
			return "DATE", ""
		case "time":
			return "TIME", ""
		case "timestamp":
			return "TIMESTAMP", ""
		case "json":
			return "JSONB", ""
		case "uuid":
			return "UUID", ""
		default:
			return "TEXT", fmt.Sprintf("类型 %q 降级映射为 TEXT", raw)
		}

	case core.FamilyTSQL:
		switch norm {
		case "bool":
			return "BIT", ""
		case "smallint":
			return "SMALLINT", ""
		case "int":
			return "INT", ""
		case "bigint":
			return "BIGINT", ""
		case "decimal":
			if p1 != "" && p2 != "" {
				return fmt.Sprintf("DECIMAL(%s,%s)", p1, p2), ""
			}
			return "DECIMAL(20,6)", ""
		case "float":
			return "FLOAT", ""
		case "varchar":
			if p1 != "" {
				return fmt.Sprintf("NVARCHAR(%s)", p1), ""
			}
			return "NVARCHAR(255)", ""
		case "text":
			return "NVARCHAR(MAX)", ""
		case "blob":
			return "VARBINARY(MAX)", ""
		case "date":
			return "DATE", ""
		case "time":
			return "TIME", ""
		case "timestamp":
			return "DATETIME2", ""
		case "json":
			return "NVARCHAR(MAX)", "JSON 类型在 SQL Server 中以 NVARCHAR(MAX) 存储"
		case "uuid":
			return "UNIQUEIDENTIFIER", ""
		default:
			return "NVARCHAR(MAX)", fmt.Sprintf("类型 %q 降级映射为 NVARCHAR(MAX)", raw)
		}

	case core.FamilySQLite:
		switch norm {
		case "bool", "smallint", "int", "bigint":
			return "INTEGER", ""
		case "float":
			return "REAL", ""
		case "decimal":
			return "NUMERIC", ""
		case "blob":
			return "BLOB", ""
		default:
			return "TEXT", ""
		}

	default:
		return raw, ""
	}
}

func normalizeType(raw string, srcDialect core.DialectId) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	// MySQL 惯例 TINYINT(1) 表示布尔列，优先于通用 tinyint 整数规则
	if srcDialect.Family() == core.FamilyMySQLLike && (low == "tinyint(1)" || low == "bool" || low == "boolean") {
		return "bool"
	}
	// 1. 优先查询内嵌方言 YAML 类型规则
	if rs := dialect.RulesFor(srcDialect); rs != nil {
		if rule := rs.Match(raw); rule != nil && rule.NormalizedType != "" {
			return canonicalFromNormalized(rule.NormalizedType)
		}
	}
	return canonicalFromNormalized(raw)
}

func canonicalFromNormalized(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	switch {
	case strings.Contains(low, "bool") || low == "bit" || low == "tinyint(1)":
		return "bool"
	case strings.Contains(low, "uuid") || strings.Contains(low, "uniqueidentifier"):
		return "uuid"
	case strings.Contains(low, "json"):
		return "json"
	case strings.Contains(low, "bigint") || low == "int8" || strings.Contains(low, "bigserial"):
		return "bigint"
	case strings.Contains(low, "smallint") || low == "int2" || strings.Contains(low, "tinyint"):
		return "smallint"
	case strings.Contains(low, "int") || strings.Contains(low, "serial"):
		return "int"
	case strings.Contains(low, "decimal") || strings.Contains(low, "numeric") || strings.Contains(low, "number") || strings.Contains(low, "money"):
		return "decimal"
	case strings.Contains(low, "float") || strings.Contains(low, "double") || strings.Contains(low, "real"):
		return "float"
	case strings.Contains(low, "blob") || strings.Contains(low, "bytea") || strings.Contains(low, "binary") || low == "raw":
		return "blob"
	case strings.Contains(low, "timestamp") || strings.Contains(low, "datetime"):
		return "timestamp"
	case low == "date" || strings.HasPrefix(low, "date"):
		return "date"
	case strings.HasPrefix(low, "time"):
		return "time"
	case strings.Contains(low, "text") || strings.Contains(low, "clob"):
		return "text"
	case strings.Contains(low, "char") || strings.Contains(low, "string"):
		return "varchar"
	default:
		return "text"
	}
}

func extractTypeParams(raw string) (string, string) {
	m := typeLenRe.FindStringSubmatch(raw)
	if len(m) >= 3 {
		return m[1], m[2]
	}
	if len(m) >= 2 {
		return m[1], ""
	}
	return "", ""
}

func defaultTextType(d core.DialectId) string {
	if d.Family() == core.FamilyTSQL {
		return "NVARCHAR(MAX)"
	}
	return "TEXT"
}

func translateDefaultExpr(expr *string, dst core.DialectId) *string {
	if expr == nil {
		return nil
	}
	s := strings.TrimSpace(*expr)
	low := strings.ToLower(s)
	// PG 序列默认值在异构目标库改由自增属性接管，避免带入 nextval(...)
	if strings.Contains(low, "nextval(") {
		return nil
	}
	if low == "now()" || low == "getdate()" || low == "sysdate" || low == "current_timestamp()" {
		v := "CURRENT_TIMESTAMP"
		if dst.Family() == core.FamilyTSQL {
			v = "GETDATE()"
		}
		return &v
	}
	// 剥离 PG 类型强制后缀 ::character varying 等
	if idx := strings.Index(s, "::"); idx > 0 {
		trimmed := strings.TrimSpace(s[:idx])
		return &trimmed
	}
	return expr
}

// TopoSortTables 使用 Kahn 算法按外键依赖拓扑排序（被引用主表排在前面，子表排在后面）；
// 若存在循环外键依赖，返回 hasCycle=true 并保留剩余表供调用方「先建表导数，后补外键」。
func TopoSortTables(tables []catalog.TableSchema) (ordered []catalog.TableSchema, hasCycle bool) {
	byName := make(map[string]int, len(tables))
	for i, ts := range tables {
		byName[strings.ToLower(ts.Name)] = i
	}

	inDegree := make([]int, len(tables))
	dependents := make([][]int, len(tables)) // parentIdx -> childIdx 列表

	for childIdx, ts := range tables {
		seenParent := make(map[int]bool)
		for _, fk := range ts.ForeignKeys {
			parentIdx, ok := byName[strings.ToLower(fk.RefTable)]
			if !ok || parentIdx == childIdx || seenParent[parentIdx] {
				continue
			}
			seenParent[parentIdx] = true
			dependents[parentIdx] = append(dependents[parentIdx], childIdx)
			inDegree[childIdx]++
		}
	}

	queue := make([]int, 0, len(tables))
	for i, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, i)
		}
	}

	ordered = make([]catalog.TableSchema, 0, len(tables))
	visited := make([]bool, len(tables))
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited[cur] = true
		ordered = append(ordered, tables[cur])
		for _, child := range dependents[cur] {
			inDegree[child]--
			if inDegree[child] == 0 {
				queue = append(queue, child)
			}
		}
	}

	if len(ordered) < len(tables) {
		hasCycle = true
		for i, ts := range tables {
			if !visited[i] {
				ordered = append(ordered, ts)
			}
		}
	}
	return ordered, hasCycle
}
