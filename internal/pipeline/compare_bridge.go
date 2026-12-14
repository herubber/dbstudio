package pipeline

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
)

// FileStreamOptions 供外部引擎（如三源统一数据比对）复用流式文件读取的过滤参数
type FileStreamOptions struct {
	StartRow    int64
	MaxRows     int64
	FilterLogic string
	Filters     []ImportRowFilter
}

// FileStreamStats 流式文件读取统计
type FileStreamStats struct {
	ReadRows     int64
	FilteredRows int64
}

// ResolveUploadPath 解析前端上传暂存区 upload_id 或本地 local: 路径为可安全读取的绝对路径
func (s *Service) ResolveUploadPath(uploadID string) (string, error) {
	return s.resolveUploadPath(uploadID)
}

// NormalizeActiveMappings 清洗列映射列表，剔除 skip 项与无目标列项
func NormalizeActiveMappings(mappings []ColumnMapping) []ColumnMapping {
	return normalizeActiveMappings(mappings)
}

// InspectFileHeader 快速探测上传文件（CSV/TSV/JSON/NDJSON/XLSX）的表头列名、Sheet 列表与预估行数
func InspectFileHeader(filePath, format, sheet string) (cols []string, sheets []string, selectedSheet string, estRows int64, err error) {
	cols, _, estRows, sheets, selectedSheet, err = readImportSample(filePath, strings.ToLower(strings.TrimSpace(format)), sheet, 1)
	return cols, sheets, selectedSheet, estRows, err
}

// StreamFileRecords 复用导入引擎的流式解析器，按行筛选与列映射逐行吐出强语义 core.Value
func StreamFileRecords(
	filePath string,
	format string,
	sheet string,
	mappings []ColumnMapping,
	targetDefs []catalog.ColumnDef,
	opts FileStreamOptions,
	onRow func([]core.Value) error,
) (FileStreamStats, error) {
	var st singleImportStats
	err := streamImportRecords(filePath, strings.ToLower(strings.TrimSpace(format)), sheet, mappings, targetDefs, importStreamOptions{
		StartRow:    opts.StartRow,
		MaxRows:     opts.MaxRows,
		FilterLogic: opts.FilterLogic,
		Filters:     opts.Filters,
	}, &st, onRow)
	return FileStreamStats{
		ReadRows:     st.ReadRows,
		FilteredRows: st.FilteredRows,
	}, err
}

// CoerceWireValueToCore 将前端 JSON 载荷（或手工编辑值）按目标列元数据精准还原为 9 态 core.Value
// 注意：显式 nil 才还原为 NULL；文本空串 "" 保留为空串（除非列为数值/布尔/日期等无法承载空串的类型）
func CoerceWireValueToCore(raw any, def catalog.ColumnDef) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	norm := canonicalFromNormalized(def.DataType)

	switch v := raw.(type) {
	case core.Value:
		return v
	case bool:
		return core.BoolValue(v)
	case int:
		return core.Int64Value(int64(v))
	case int64:
		return core.Int64Value(v)
	case uint64:
		return core.Uint64Value(v)
	case float64:
		switch norm {
		case "int", "smallint", "bigint":
			return core.Int64Value(int64(v))
		case "decimal":
			return core.DecimalValue(strconv.FormatFloat(v, 'f', -1, 64))
		default:
			if v == float64(int64(v)) && norm != "float" {
				return core.Int64Value(int64(v))
			}
			return core.Float64Value(v)
		}
	case json.Number:
		s := v.String()
		if norm == "decimal" {
			return core.DecimalValue(s)
		}
		if i, err := v.Int64(); err == nil && norm != "float" {
			return core.Int64Value(i)
		}
		if f, err := v.Float64(); err == nil {
			return core.Float64Value(f)
		}
		return core.TextValue(s)
	case map[string]any:
		// 还原 core.WireBytes: {"$bytes": "<base64>", "len": N}
		if b64, ok := v["$bytes"].(string); ok {
			decoded, err := base64.StdEncoding.DecodeString(b64)
			if err == nil {
				return core.BytesValue(decoded)
			}
			return core.BytesValue([]byte(b64))
		}
		b, _ := json.Marshal(v)
		return core.TextValue(string(b))
	case string:
		trimmed := strings.TrimSpace(v)
		switch norm {
		case "bool":
			if trimmed == "" && def.Nullable {
				return core.NullValue()
			}
			low := strings.ToLower(trimmed)
			if low == "true" || low == "1" || low == "t" || low == "yes" {
				return core.BoolValue(true)
			}
			if low == "false" || low == "0" || low == "f" || low == "no" {
				return core.BoolValue(false)
			}
		case "int", "smallint", "bigint":
			if trimmed == "" && def.Nullable {
				return core.NullValue()
			}
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
				return core.Int64Value(n)
			}
			if u, err := strconv.ParseUint(trimmed, 10, 64); err == nil {
				return core.Uint64Value(u)
			}
		case "float":
			if trimmed == "" && def.Nullable {
				return core.NullValue()
			}
			if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
				return core.Float64Value(f)
			}
		case "decimal":
			if trimmed == "" && def.Nullable {
				return core.NullValue()
			}
			if trimmed != "" {
				return core.DecimalValue(trimmed)
			}
		case "date", "time", "datetime", "timestamp", "timestamptz":
			if trimmed == "" && def.Nullable {
				return core.NullValue()
			}
			if trimmed != "" {
				return core.TemporalValueOf(trimmed, norm, 0)
			}
		case "bytes":
			if trimmed == "" && def.Nullable {
				return core.NullValue()
			}
			if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
				return core.BytesValue(decoded)
			}
			return core.BytesValue([]byte(v))
		}
		return core.TextValue(v)
	default:
		return core.TextValue(fmt.Sprint(v))
	}
}
