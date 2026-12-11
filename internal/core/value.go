package core

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// ValueKind 定义全系统（查询/网格编辑/备份恢复/传输/数据对比）共享的 9 态强语义值类型
type ValueKind uint8

const (
	KindNull ValueKind = iota
	KindInt64
	KindUint64   // 保留 MySQL BIGINT UNSIGNED 精确无符号语义，禁止静默回绕
	KindFloat64  // NaN / ±Inf 在序列化层安全编码，不让 JSON 失败
	KindDecimal  // 精确十进制字符串，杜绝 PG NUMERIC / MSSQL DECIMAL 精度截断
	KindBool
	KindText
	KindTemporal // 携带日期/时间子类型及 PG ±infinity 哨兵信息
	KindBytes    // 原始二进制，传输层显式 base64 编码，禁止 UTF-8 lossy 损坏
)

// String 返回值类型稳定标识名
func (k ValueKind) String() string {
	switch k {
	case KindNull:
		return "null"
	case KindInt64:
		return "int64"
	case KindUint64:
		return "uint64"
	case KindFloat64:
		return "float64"
	case KindDecimal:
		return "decimal"
	case KindBool:
		return "bool"
	case KindText:
		return "text"
	case KindTemporal:
		return "temporal"
	case KindBytes:
		return "bytes"
	default:
		return "unknown"
	}
}

// TemporalValue 表示时间类字段的精确语义
type TemporalValue struct {
	Raw      string `json:"raw"`                // ISO-8601 或标准时间文本
	SubKind  string `json:"sub_kind,omitempty"` // date | time | datetime | timestamptz | interval
	Sentinel int8   `json:"sentinel,omitempty"` // 0=正常, -1=-infinity, +1=+infinity
}

// Value 单元格统一值容器（紧凑结构，避免堆上过度装箱）
type Value struct {
	Kind     ValueKind
	I64      int64
	U64      uint64
	F64      float64
	Bool     bool
	Str      string
	Temporal TemporalValue
	Bytes    []byte
}

func NullValue() Value                { return Value{Kind: KindNull} }
func Int64Value(v int64) Value        { return Value{Kind: KindInt64, I64: v} }
func Uint64Value(v uint64) Value      { return Value{Kind: KindUint64, U64: v} }
func Float64Value(v float64) Value    { return Value{Kind: KindFloat64, F64: v} }
func DecimalValue(s string) Value     { return Value{Kind: KindDecimal, Str: s} }
func BoolValue(v bool) Value          { return Value{Kind: KindBool, Bool: v} }
func TextValue(s string) Value        { return Value{Kind: KindText, Str: s} }
func BytesValue(b []byte) Value       { return Value{Kind: KindBytes, Bytes: b} }
func TemporalValueOf(raw, subKind string, sentinel int8) Value {
	return Value{
		Kind: KindTemporal,
		Temporal: TemporalValue{
			Raw:      raw,
			SubKind:  subKind,
			Sentinel: sentinel,
		},
	}
}

func (v Value) IsNull() bool { return v.Kind == KindNull }

// DisplayString 返回适合人类阅读/TUI/日志展示的文本（二进制转长度预览）
func (v Value) DisplayString() string {
	switch v.Kind {
	case KindNull:
		return "NULL"
	case KindInt64:
		return strconv.FormatInt(v.I64, 10)
	case KindUint64:
		return strconv.FormatUint(v.U64, 10)
	case KindFloat64:
		if math.IsNaN(v.F64) {
			return "NaN"
		}
		if math.IsInf(v.F64, 1) {
			return "Infinity"
		}
		if math.IsInf(v.F64, -1) {
			return "-Infinity"
		}
		return strconv.FormatFloat(v.F64, 'g', -1, 64)
	case KindDecimal, KindText:
		return v.Str
	case KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case KindTemporal:
		return v.Temporal.Raw
	case KindBytes:
		return fmt.Sprintf("<BLOB %d bytes>", len(v.Bytes))
	default:
		return ""
	}
}

// JS 安全整数边界（2^53 - 1），超出时以字符串传递防前端 IEEE-754 精度丢失
const maxJSSafeInt int64 = (1 << 53) - 1

// WireBytes 二进制单元格线上传输包装（与普通文本严格区分）
type WireBytes struct {
	Base64 string `json:"$bytes"`
	Length int    `json:"len"`
}

// ToWireJSON 将 Value 转换为适合前端表格直接消费且不丢精度的 JSON 值
func (v Value) ToWireJSON() any {
	switch v.Kind {
	case KindNull:
		return nil
	case KindInt64:
		if v.I64 > maxJSSafeInt || v.I64 < -maxJSSafeInt {
			return strconv.FormatInt(v.I64, 10)
		}
		return v.I64
	case KindUint64:
		if v.U64 > uint64(maxJSSafeInt) {
			return strconv.FormatUint(v.U64, 10)
		}
		return v.U64
	case KindFloat64:
		if math.IsNaN(v.F64) {
			return "NaN"
		}
		if math.IsInf(v.F64, 1) {
			return "Infinity"
		}
		if math.IsInf(v.F64, -1) {
			return "-Infinity"
		}
		return v.F64
	case KindDecimal, KindText:
		return v.Str
	case KindBool:
		return v.Bool
	case KindTemporal:
		return v.Temporal.Raw
	case KindBytes:
		return WireBytes{
			Base64: base64.StdEncoding.EncodeToString(v.Bytes),
			Length: len(v.Bytes),
		}
	default:
		return nil
	}
}

// MarshalJSON 实现标准 JSON 编码，默认输出前端安全载荷
func (v Value) MarshalJSON() ([]byte, error) {
	return json.Marshal(v.ToWireJSON())
}
