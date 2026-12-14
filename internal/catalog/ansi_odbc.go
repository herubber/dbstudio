package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// ansiODBCProvider 通用 ANSI INFORMATION_SCHEMA 系统目录自省（服务通用 ODBC、神通、GBase8s、DB2、Trino、Snowflake 等）
type ansiODBCProvider struct{}

func (ansiODBCProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	rows, err := queryAllRows(ctx, conn, "SELECT DISTINCT CATALOG_NAME FROM INFORMATION_SCHEMA.SCHEMATA ORDER BY CATALOG_NAME")
	if err == nil && len(rows) > 0 {
		out := make([]DatabaseInfo, 0, len(rows))
		for _, r := range rows {
			if n := valStr(r, 0); n != "" {
				out = append(out, DatabaseInfo{Name: n})
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return []DatabaseInfo{{Name: "default"}}, nil
}

func (ansiODBCProvider) ListSchemas(ctx context.Context, conn driver.Conn) ([]SchemaInfo, error) {
	rows, err := queryAllRows(ctx, conn, "SELECT SCHEMA_NAME FROM INFORMATION_SCHEMA.SCHEMATA ORDER BY SCHEMA_NAME")
	if err != nil {
		return []SchemaInfo{}, nil
	}
	out := make([]SchemaInfo, 0, len(rows))
	for _, r := range rows {
		if n := valStr(r, 0); n != "" {
			out = append(out, SchemaInfo{Name: n})
		}
	}
	return out, nil
}

func (ansiODBCProvider) ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error) {
	where := ""
	if strings.TrimSpace(schema) != "" {
		where = fmt.Sprintf(" WHERE TABLE_SCHEMA = '%s'", escSQL(schema))
	}
	rows, err := queryAllRows(ctx, conn, "SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE FROM INFORMATION_SCHEMA.TABLES"+where+" ORDER BY TABLE_NAME")
	if err != nil {
		return nil, err
	}
	out := make([]TableSummary, 0, len(rows))
	for _, r := range rows {
		kind := KindTable
		if strings.Contains(strings.ToUpper(valStr(r, 2)), "VIEW") {
			kind = KindView
		}
		out = append(out, TableSummary{
			Schema: valStr(r, 0),
			Name:   valStr(r, 1),
			Kind:   kind,
		})
	}
	return out, nil
}

func (ansiODBCProvider) IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error) {
	ts := initEmptyTableSchema(schema, table, KindTable)
	where := fmt.Sprintf("TABLE_NAME = '%s'", escSQL(table))
	if strings.TrimSpace(schema) != "" {
		where = fmt.Sprintf("TABLE_SCHEMA = '%s' AND %s", escSQL(schema), where)
	}
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT ORDINAL_POSITION, COLUMN_NAME, DATA_TYPE, IS_NULLABLE, COLUMN_DEFAULT
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE %s
		ORDER BY ORDINAL_POSITION`, where))
	if err != nil {
		return nil, err
	}
	for i, r := range rows {
		ord := i + 1
		if op := valInt64Ptr(r, 0); op != nil && *op > 0 {
			ord = int(*op)
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:        valStr(r, 1),
			Ordinal:     ord,
			DataType:    valStr(r, 2),
			Nullable:    !strings.EqualFold(valStr(r, 3), "NO"),
			DefaultExpr: valStrPtr(r, 4),
		})
	}
	return ts, nil
}

func (ansiODBCProvider) ListRoutines(_ context.Context, _ driver.Conn, _ string) ([]RoutineInfo, error) {
	return []RoutineInfo{}, nil
}

func (ansiODBCProvider) GetObjectSource(_ context.Context, _ driver.Conn, _ ObjectKind, _, name string) (string, error) {
	return "", core.NewError(core.CodeUnsupported, "通用 ODBC 通道不支持自动反查对象 DDL 源码: "+name, nil)
}
