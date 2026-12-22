package driver

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// sqlCellDecoder 由具体驱动按列元数据将 database/sql 原始扫描值转换为强语义 core.Value
type sqlCellDecoder func(col ColumnMeta, raw any) core.Value

// sqlCursor 复用的 database/sql 流式游标（SQLite / MySQL / MSSQL 共用）
type sqlCursor struct {
	rows      *sql.Rows
	cols      []ColumnMeta
	decode    sqlCellDecoder
	mapErr    func(error) error
	onClose   func()
	warnings  []ConversionWarning
	closed    bool
	exhausted bool
}

func newSQLCursor(
	rows *sql.Rows,
	decode sqlCellDecoder,
	mapErr func(error) error,
	onClose func(),
) (*sqlCursor, error) {
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		_ = rows.Close()
		if onClose != nil {
			onClose()
		}
		if mapErr != nil {
			return nil, mapErr(err)
		}
		return nil, err
	}

	cols := make([]ColumnMeta, len(colTypes))
	for i, ct := range colTypes {
		nullable, ok := ct.Nullable()
		if !ok {
			nullable = true
		}
		length, _ := ct.Length()
		prec, scale, _ := ct.DecimalSize()
		cols[i] = ColumnMeta{
			Name:       ct.Name(),
			NativeType: ct.DatabaseTypeName(),
			Nullable:   nullable,
			Length:     length,
			Precision:  prec,
			Scale:      scale,
		}
	}

	return &sqlCursor{
		rows:    rows,
		cols:    cols,
		decode:  decode,
		mapErr:  mapErr,
		onClose: onClose,
	}, nil
}

func (c *sqlCursor) Columns() []ColumnMeta {
	return c.cols
}

func (c *sqlCursor) Warnings() []ConversionWarning {
	return c.warnings
}

func (c *sqlCursor) NextChunk(ctx context.Context, maxRows int) ([][]core.Value, bool, error) {
	if c.closed || c.exhausted {
		return nil, false, nil
	}
	if maxRows <= 0 {
		maxRows = 500
	}

	colCount := len(c.cols)
	holders := make([]any, colCount)
	ptrs := make([]any, colCount)
	for i := range holders {
		ptrs[i] = &holders[i]
	}

	batch := make([][]core.Value, 0, min(maxRows, 1024))
	for len(batch) < maxRows {
		if err := ctx.Err(); err != nil {
			_ = c.Close()
			if c.mapErr != nil {
				return batch, false, c.mapErr(err)
			}
			return batch, false, core.NewError(core.CodeCancelled, "查询已取消", err)
		}

		if !c.rows.Next() {
			c.exhausted = true
			if err := c.rows.Err(); err != nil {
				_ = c.Close()
				if c.mapErr != nil {
					return batch, false, c.mapErr(err)
				}
				return batch, false, err
			}
			_ = c.Close()
			return batch, false, nil
		}

		if err := c.rows.Scan(ptrs...); err != nil {
			_ = c.Close()
			if c.mapErr != nil {
				return batch, false, c.mapErr(err)
			}
			return batch, false, err
		}

		row := make([]core.Value, colCount)
		for i := range colCount {
			row[i] = c.decode(c.cols[i], holders[i])
			holders[i] = nil
		}
		batch = append(batch, row)
	}

	return batch, true, nil
}

func (c *sqlCursor) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	err := c.rows.Close()
	if c.onClose != nil {
		c.onClose()
	}
	return err
}

// drainSQLResultSet 将当前 *sql.Rows 结果集安全拉取为 ResultSetData（最多 maxRows 行，防 OOM）
func drainSQLResultSet(rows *sql.Rows, colTypes []*sql.ColumnType, decode sqlCellDecoder, maxRows int) (ResultSetData, error) {
	if maxRows <= 0 {
		maxRows = 500
	}
	cols := make([]ColumnMeta, len(colTypes))
	for i, ct := range colTypes {
		nullable, ok := ct.Nullable()
		if !ok {
			nullable = true
		}
		length, _ := ct.Length()
		prec, scale, _ := ct.DecimalSize()
		cols[i] = ColumnMeta{
			Name:       ct.Name(),
			NativeType: ct.DatabaseTypeName(),
			Nullable:   nullable,
			Length:     length,
			Precision:  prec,
			Scale:      scale,
		}
	}
	colCount := len(cols)
	holders := make([]any, colCount)
	ptrs := make([]any, colCount)
	for i := range holders {
		ptrs[i] = &holders[i]
	}
	outRows := make([][]core.Value, 0)
	truncated := false
	for rows.Next() {
		if len(outRows) >= maxRows {
			truncated = true
			continue // 排干剩余行以确保后续 NextResultSet 可正常推进
		}
		if err := rows.Scan(ptrs...); err != nil {
			return ResultSetData{}, err
		}
		row := make([]core.Value, colCount)
		for i := range colCount {
			row[i] = decode(cols[i], holders[i])
			holders[i] = nil
		}
		outRows = append(outRows, row)
	}
	return ResultSetData{
		Columns:   cols,
		Rows:      outRows,
		Truncated: truncated,
	}, nil
}

// decodeGenericValue 将常见的 database/sql 值安全转换为 core.Value（供各驱动作为基础回退）
func decodeGenericValue(col ColumnMeta, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	upperType := strings.ToUpper(col.NativeType)

	switch v := raw.(type) {
	case int64:
		if upperType == "BOOL" || upperType == "BOOLEAN" || upperType == "BIT" {
			return core.BoolValue(v != 0)
		}
		return core.Int64Value(v)
	case int32:
		return core.Int64Value(int64(v))
	case int16:
		return core.Int64Value(int64(v))
	case int8:
		return core.Int64Value(int64(v))
	case int:
		return core.Int64Value(int64(v))
	case uint64:
		return core.Uint64Value(v)
	case uint32:
		return core.Uint64Value(uint64(v))
	case float64:
		return core.Float64Value(v)
	case float32:
		return core.Float64Value(float64(v))
	case bool:
		return core.BoolValue(v)
	case time.Time:
		sub := "datetime"
		switch {
		case strings.Contains(upperType, "DATE") && !strings.Contains(upperType, "TIME"):
			return core.TemporalValueOf(v.Format("2006-01-02"), "date", 0)
		case strings.Contains(upperType, "OFFSET") || strings.Contains(upperType, "TZ"):
			return core.TemporalValueOf(v.Format(time.RFC3339Nano), "timestamptz", 0)
		default:
			return core.TemporalValueOf(v.Format("2006-01-02 15:04:05.999999999"), sub, 0)
		}
	case []byte:
		return decodeBytesByNativeType(upperType, v)
	case string:
		if isDecimalType(upperType) {
			return core.DecimalValue(v)
		}
		if sub, ok := temporalSubKind(upperType); ok {
			return core.TemporalValueOf(v, sub, 0)
		}
		return core.TextValue(v)
	default:
		return core.TextValue(fmt.Sprint(v))
	}
}

// decodeBytesByNativeType 针对 MySQL/MSSQL 文本扫描 []byte 按原生类型精确归类
func decodeBytesByNativeType(upperType string, b []byte) core.Value {
	if isBinaryType(upperType) {
		cp := make([]byte, len(b))
		copy(cp, b)
		return core.BytesValue(cp)
	}
	s := string(b)
	switch {
	case isDecimalType(upperType):
		return core.DecimalValue(s)
	case strings.Contains(upperType, "UNSIGNED") && strings.Contains(upperType, "INT"):
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return core.Uint64Value(u)
		}
		return core.TextValue(s)
	case strings.Contains(upperType, "INT") || upperType == "YEAR":
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return core.Int64Value(i)
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return core.Uint64Value(u)
		}
		return core.TextValue(s)
	case upperType == "FLOAT" || upperType == "DOUBLE" || upperType == "REAL":
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) {
			return core.Float64Value(f)
		}
		return core.TextValue(s)
	case upperType == "BOOL" || upperType == "BOOLEAN":
		return core.BoolValue(s == "1" || strings.EqualFold(s, "true"))
	default:
		if sub, ok := temporalSubKind(upperType); ok {
			return core.TemporalValueOf(s, sub, 0)
		}
		return core.TextValue(s)
	}
}

func isDecimalType(upperType string) bool {
	return strings.Contains(upperType, "DECIMAL") ||
		strings.Contains(upperType, "NUMERIC") ||
		strings.Contains(upperType, "MONEY")
}

func isBinaryType(upperType string) bool {
	return strings.Contains(upperType, "BLOB") ||
		strings.Contains(upperType, "BINARY") ||
		upperType == "IMAGE" ||
		upperType == "BYTEA" ||
		upperType == "BIT"
}

func temporalSubKind(upperType string) (string, bool) {
	switch {
	case upperType == "DATE":
		return "date", true
	case upperType == "TIME":
		return "time", true
	case strings.Contains(upperType, "DATETIMEOFFSET") || strings.Contains(upperType, "TIMESTAMPTZ"):
		return "timestamptz", true
	case strings.Contains(upperType, "DATETIME") || strings.Contains(upperType, "TIMESTAMP"):
		return "datetime", true
	default:
		return "", false
	}
}
