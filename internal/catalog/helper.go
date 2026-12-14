package catalog

import (
	"context"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// queryAllRows 收集元数据查询的全部结果行（系统目录结果集小，统一关闭游标防连接占用）
func queryAllRows(ctx context.Context, conn driver.Conn, sql string) ([][]core.Value, error) {
	cur, err := conn.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close() }()

	var all [][]core.Value
	for {
		chunk, hasMore, err := cur.NextChunk(ctx, 1000)
		if err != nil {
			return nil, err
		}
		all = append(all, chunk...)
		if !hasMore {
			break
		}
	}
	return all, nil
}

func valStr(row []core.Value, idx int) string {
	if idx < 0 || idx >= len(row) || row[idx].IsNull() {
		return ""
	}
	v := row[idx]
	switch v.Kind {
	case core.KindText, core.KindDecimal:
		return v.Str
	case core.KindBytes:
		// MySQL information_schema 部分文本列（如 EVENT/STATEMENT）驱动可能按 bytes 返回
		return string(v.Bytes)
	default:
		return v.DisplayString()
	}
}

func valStrPtr(row []core.Value, idx int) *string {
	if idx < 0 || idx >= len(row) || row[idx].IsNull() {
		return nil
	}
	s := valStr(row, idx)
	return &s
}

func valInt64Ptr(row []core.Value, idx int) *int64 {
	if idx < 0 || idx >= len(row) || row[idx].IsNull() {
		return nil
	}
	v := row[idx]
	switch v.Kind {
	case core.KindInt64:
		n := v.I64
		return &n
	case core.KindUint64:
		n := int64(v.U64)
		return &n
	case core.KindFloat64:
		n := int64(v.F64)
		return &n
	default:
		if n, err := strconv.ParseInt(strings.TrimSpace(valStr(row, idx)), 10, 64); err == nil {
			return &n
		}
		return nil
	}
}

func valBool(row []core.Value, idx int) bool {
	if idx < 0 || idx >= len(row) || row[idx].IsNull() {
		return false
	}
	v := row[idx]
	switch v.Kind {
	case core.KindBool:
		return v.Bool
	case core.KindInt64:
		return v.I64 != 0
	case core.KindUint64:
		return v.U64 != 0
	default:
		s := strings.ToUpper(strings.TrimSpace(valStr(row, idx)))
		return s == "1" || s == "TRUE" || s == "T" || s == "YES" || s == "Y"
	}
}

func escSQL(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

// initEmptyTableSchema 确保全部切片非 nil，符合 OpenAPI nullable:"false" 契约
func initEmptyTableSchema(schema, name string, kind TableKind) *TableSchema {
	return &TableSchema{
		Schema:      schema,
		Name:        name,
		Kind:        kind,
		Columns:     []ColumnDef{},
		PrimaryKey:  []string{},
		Indexes:     []IndexDef{},
		ForeignKeys: []ForeignKeyDef{},
		Checks:      []CheckDef{},
		Triggers:    []TriggerDef{},
	}
}
