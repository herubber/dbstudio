package catalog

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// clickhouseProvider ClickHouse 权威系统目录 Provider（直查 system.databases / system.tables / system.columns）
type clickhouseProvider struct{}

func (clickhouseProvider) currentDB(ctx context.Context, conn driver.Conn, schema string) string {
	if s := strings.TrimSpace(schema); s != "" {
		return s
	}
	if rows, err := queryAllRows(ctx, conn, "SELECT currentDatabase()"); err == nil && len(rows) > 0 {
		if d := strings.TrimSpace(valStr(rows[0], 0)); d != "" {
			return d
		}
	}
	return "default"
}

func (clickhouseProvider) ListDatabases(ctx context.Context, conn driver.Conn) ([]DatabaseInfo, error) {
	rows, err := queryAllRows(ctx, conn, "SELECT name, engine FROM system.databases ORDER BY name")
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, DatabaseInfo{Name: valStr(r, 0)})
	}
	return out, nil
}

func (clickhouseProvider) ListSchemas(_ context.Context, _ driver.Conn) ([]SchemaInfo, error) {
	return []SchemaInfo{}, nil
}

func (p clickhouseProvider) ListTables(ctx context.Context, conn driver.Conn, schema string) ([]TableSummary, error) {
	db := escSQL(p.currentDB(ctx, conn, schema))
	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT name, engine, comment, total_rows, total_bytes
		FROM system.tables
		WHERE database = '%s'
		ORDER BY name`, db))
	if err != nil {
		return nil, err
	}
	out := make([]TableSummary, 0, len(rows))
	for _, r := range rows {
		eng := valStr(r, 1)
		kind := KindTable
		switch eng {
		case "View", "LiveView", "WindowView":
			kind = KindView
		case "MaterializedView":
			kind = KindMView
		}
		out = append(out, TableSummary{
			Schema:        db,
			Name:          valStr(r, 0),
			Kind:          kind,
			Engine:        eng,
			Comment:       valStr(r, 2),
			EstimatedRows: valInt64Ptr(r, 3),
		})
	}
	return out, nil
}

func (p clickhouseProvider) IntrospectTable(ctx context.Context, conn driver.Conn, schema, table string) (*TableSchema, error) {
	db := escSQL(p.currentDB(ctx, conn, schema))
	tbl := escSQL(table)
	ts := initEmptyTableSchema(db, table, KindTable)

	if tRows, err := queryAllRows(ctx, conn, fmt.Sprintf(`SELECT engine, comment FROM system.tables WHERE database = '%s' AND name = '%s' LIMIT 1`, db, tbl)); err == nil && len(tRows) > 0 {
		ts.Engine = valStr(tRows[0], 0)
		ts.Comment = valStr(tRows[0], 1)
		if ts.Engine == "View" {
			ts.Kind = KindView
		} else if ts.Engine == "MaterializedView" {
			ts.Kind = KindMView
		}
	}

	rows, err := queryAllRows(ctx, conn, fmt.Sprintf(`
		SELECT position, name, type, default_expression, comment, is_in_primary_key, is_in_sorting_key
		FROM system.columns
		WHERE database = '%s' AND table = '%s'
		ORDER BY position`, db, tbl))
	if err != nil {
		return nil, err
	}

	sortCols := make([]string, 0)
	for i, r := range rows {
		name := valStr(r, 1)
		dtype := valStr(r, 2)
		isPK := valBool(r, 5)
		isSort := valBool(r, 6)
		ord := i + 1
		if op := valInt64Ptr(r, 0); op != nil && *op > 0 {
			ord = int(*op)
		}
		ts.Columns = append(ts.Columns, ColumnDef{
			Name:         name,
			Ordinal:      ord,
			DataType:     dtype,
			Nullable:     strings.HasPrefix(dtype, "Nullable("),
			DefaultExpr:  valStrPtr(r, 3),
			Comment:      valStr(r, 4),
			IsPrimaryKey: isPK,
		})
		if isPK {
			ts.PrimaryKey = append(ts.PrimaryKey, name)
		}
		if isSort {
			sortCols = append(sortCols, name)
		}
	}
	if len(sortCols) > 0 {
		ts.Indexes = append(ts.Indexes, IndexDef{
			Name:      "ORDER_BY",
			Columns:   sortCols,
			IndexType: "MergeTree SortingKey",
		})
	}
	return ts, nil
}

func (clickhouseProvider) ListRoutines(ctx context.Context, conn driver.Conn, _ string) ([]RoutineInfo, error) {
	rows, err := queryAllRows(ctx, conn, "SELECT name FROM system.functions WHERE origin = 'SQLUserDefined' ORDER BY name")
	if err != nil {
		return []RoutineInfo{}, nil
	}
	out := make([]RoutineInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, RoutineInfo{Name: valStr(r, 0), Kind: KindFunction})
	}
	return out, nil
}

func (p clickhouseProvider) GetObjectSource(ctx context.Context, conn driver.Conn, _ ObjectKind, schema, name string) (string, error) {
	db := p.currentDB(ctx, conn, schema)
	q := fmt.Sprintf("SHOW CREATE TABLE `%s`.`%s`", strings.ReplaceAll(db, "`", "``"), strings.ReplaceAll(name, "`", "``"))
	rows, err := queryAllRows(ctx, conn, q)
	if err != nil || len(rows) == 0 {
		return "", core.NewError(core.CodeNotFound, "无法获取 ClickHouse 对象源码: "+name, err)
	}
	return strings.TrimSpace(valStr(rows[0], 0)), nil
}
