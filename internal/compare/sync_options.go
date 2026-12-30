package compare

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
)

// TemporalColumnRule 针对单表/单列的精细时间比对覆盖规则（留空字段继承全局 CompareOptions）
type TemporalColumnRule struct {
	Table            string   `json:"table,omitempty"` // 目标表名；留空或 "*" 匹配全部表
	Column           string   `json:"column"`          // 目标列名；"*" 匹配该表全部时间列
	Precision        string   `json:"precision,omitempty" enum:"microsecond,millisecond,second,exact,"`
	TZMode           string   `json:"tz_mode,omitempty" enum:"utc_instant,assume_tz,wall_clock,"`
	NaiveTimezone    string   `json:"naive_timezone,omitempty"`
	OffsetMinutes    *int     `json:"offset_minutes,omitempty"`    // 源端相对目标端的固定偏移（分钟），如 -480 表示 source - 8h == target
	AllowZeroOffset  *bool    `json:"allow_zero_offset,omitempty"` // 当 OffsetMinutes != 0 时，是否同时允许原瞬间(0 偏移)判等（兼容同列混有正常行与历史偏移行）
	ToleranceSeconds *int     `json:"tolerance_seconds,omitempty"` // 允许误差范围（秒，>=0），如 5 表示 ±5s 内判等
	NullSentinels    []string `json:"null_sentinels,omitempty"`    // 哨兵空时间日期前缀（如 0001-01-01 / 1900-01-01），命中时视为等价于 NULL
}

// CompareOptions 异构数据语义等价比对配置（消除 MSSQL/PG/Kingbase/Oracle 跨库假差异）
type CompareOptions struct {
	// TemporalSemanticEqual 默认开启：将时间解析为绝对瞬间并按 TemporalPrecision 截断比对
	TemporalSemanticEqual *bool `json:"temporal_semantic_equal,omitempty"`
	// TemporalPrecision 时间截断精度：microsecond（默认，适配 7 位 vs 6 位小数）| millisecond | second | exact
	TemporalPrecision string `json:"temporal_precision,omitempty" enum:"microsecond,millisecond,second,exact,"`
	// TemporalTZMode 跨库时间时区比对策略：
	//   "" / "utc_instant"（默认）: 统一按 UTC 绝对瞬间比对；
	//   "assume_tz": 将无时区时间按 NaiveTimezone 解释后再按 UTC 瞬间比对（适配 MSSQL datetime2 ↔ PG/Kingbase timestamptz）；
	//   "wall_clock": 忽略时区偏移，仅比较两端本地日历墙钟字面时间。
	TemporalTZMode string `json:"temporal_tz_mode,omitempty" enum:"utc_instant,assume_tz,wall_clock,"`
	// NaiveTimezone 当 TemporalTZMode == "assume_tz" 时，无时区时间假定的时区（默认 "+08:00"，支持 ±HH:MM / UTC / Local / IANA）
	NaiveTimezone string `json:"naive_timezone,omitempty"`
	// TemporalOffsetMinutes 全局固定时间偏移（分钟，默认 0）：按 (source + offset) 与 target 比对，仅用于比对判等不改写写入值
	TemporalOffsetMinutes int `json:"temporal_offset_minutes,omitempty"`
	// TemporalAllowZeroOffset 当 TemporalOffsetMinutes != 0 时，是否同时接受 0 偏移（原瞬间相等），用于兼容同库/同列混有正常行与历史偏移行的场景
	TemporalAllowZeroOffset bool `json:"temporal_allow_zero_offset,omitempty"`
	// TemporalToleranceSeconds 全局允许时间误差范围（秒，默认 0）：按 |(source + offset) - target| <= tolerance 判等
	TemporalToleranceSeconds int `json:"temporal_tolerance_seconds,omitempty"`
	// TemporalNullSentinels 全局哨兵默认时间等价 NULL 清单（如 ["0001-01-01", "1900-01-01"]）：命中的时间值与 NULL 互判相等
	TemporalNullSentinels []string `json:"temporal_null_sentinels,omitempty"`
	// TemporalOverrides 针对单表/单列的精细时间比对覆盖规则（优先级：精确表+精确列 > 精确表+* > *+精确列 > *+* > 全局）
	TemporalOverrides []TemporalColumnRule `json:"temporal_overrides,omitempty"`
	// TreatEmptyAsNull 将空串 "" 与 NULL 视为等价（适配 Kingbase Oracle 模式 / Oracle / DM8）
	TreatEmptyAsNull bool `json:"treat_empty_as_null,omitempty"`
	// NormalizeLineEndings 忽略 \r\n 与 \n 换行符差异
	NormalizeLineEndings bool `json:"normalize_line_endings,omitempty"`
	// TrimTrailingSpaces 忽略字符串末尾空格差异（适配 CHAR/NCHAR 定长补空）
	TrimTrailingSpaces bool `json:"trim_trailing_spaces,omitempty"`
	// ApplyTransformsBeforeCompare 比对前先对源端行应用列级值变换（如 \ -> / 或 time_shift），避免历史数据被误判为 UPDATE
	ApplyTransformsBeforeCompare bool `json:"apply_transforms_before_compare,omitempty"`
}

// TableSyncRule 单表级精细化增量比对与同步覆盖策略
type TableSyncRule struct {
	Table         string   `json:"table"`
	SyncMode      string   `json:"sync_mode,omitempty" enum:"insert_only,upsert,full_sync,skip,"`
	SourceWhere   string   `json:"source_where,omitempty"`
	TargetWhere   string   `json:"target_where,omitempty"`
	IgnoreColumns []string `json:"ignore_columns,omitempty"`
	MatchKeys     []string `json:"match_keys,omitempty"` // 可选自定义业务匹配键（覆盖默认主键，支持无主键表或外部文件比对）
}

// DataDiffExportRequest 全量数据差异明细导出请求（供切流前人工复核双端变更与并行期新增记录）
type DataDiffExportRequest struct {
	Source       EndpointRef                    `json:"source"`
	Target       EndpointRef                    `json:"target"`
	Tables       []string                       `json:"tables,omitempty"`
	Options      CompareOptions                 `json:"options,omitempty"`
	TableRules   []TableSyncRule                `json:"table_rules,omitempty"`
	Transforms   []pipeline.ColumnTransformRule `json:"transforms,omitempty"`
	Format       string                         `json:"format" enum:"csv,xlsx"`
	ProfileID    string                         `json:"profile_id,omitempty"`
	SinceExpr    string                         `json:"since_expr,omitempty"`
	LastSyncAtMs int64                          `json:"last_sync_at_ms,omitempty"`
}

func (o CompareOptions) temporalEnabled() bool {
	if o.TemporalSemanticEqual == nil {
		return true
	}
	return *o.TemporalSemanticEqual
}

func (o CompareOptions) normalizedTemporalTZMode() string {
	switch strings.ToLower(strings.TrimSpace(o.TemporalTZMode)) {
	case "assume_tz":
		return "assume_tz"
	case "wall_clock":
		return "wall_clock"
	default:
		return "utc_instant"
	}
}

func (o CompareOptions) resolvedNaiveLocation() *time.Location {
	tz := strings.TrimSpace(o.NaiveTimezone)
	if tz == "" {
		if o.normalizedTemporalTZMode() == "assume_tz" {
			return time.FixedZone("+08:00", 8*3600)
		}
		return time.UTC
	}
	return resolveTimezoneLocation(tz)
}

// resolveTimezoneLocation 零外部 tzdata 依赖解析时区（兼容固定偏移 ±HH:MM / ±HHMM / ±HH、UTC、Local 与常见 IANA 名称）
func resolveTimezoneLocation(tz string) *time.Location {
	s := strings.TrimSpace(tz)
	if s == "" || strings.EqualFold(s, "utc") || strings.EqualFold(s, "z") || strings.EqualFold(s, "gmt") {
		return time.UTC
	}
	if strings.EqualFold(s, "local") {
		return time.Local
	}
	// 解析固定偏移：+08:00 / -05:00 / +0800 / +08 / +05:30
	if loc, ok := parseFixedOffsetTZ(s); ok {
		return loc
	}
	if loc, err := time.LoadLocation(s); err == nil {
		return loc
	}
	// 离线/精简信创系统可能缺少外部 zoneinfo，内置常见东八区/亚太/欧美静态回退
	switch strings.ToLower(s) {
	case "asia/shanghai", "asia/chongqing", "asia/hong_kong", "asia/taipei", "asia/singapore", "prc", "cst":
		return time.FixedZone("+08:00", 8*3600)
	case "asia/tokyo", "asia/seoul":
		return time.FixedZone("+09:00", 9*3600)
	default:
		return time.UTC
	}
}

func parseFixedOffsetTZ(s string) (*time.Location, bool) {
	if len(s) < 2 || (s[0] != '+' && s[0] != '-') {
		return nil, false
	}
	sign := 1
	if s[0] == '-' {
		sign = -1
	}
	body := s[1:]
	var hours, mins int
	if strings.Contains(body, ":") {
		parts := strings.Split(body, ":")
		if len(parts) != 2 {
			return nil, false
		}
		h, err1 := parseSmallInt(parts[0])
		m, err2 := parseSmallInt(parts[1])
		if err1 != nil || err2 != nil {
			return nil, false
		}
		hours, mins = h, m
	} else if len(body) == 4 {
		h, err1 := parseSmallInt(body[:2])
		m, err2 := parseSmallInt(body[2:])
		if err1 != nil || err2 != nil {
			return nil, false
		}
		hours, mins = h, m
	} else if len(body) == 1 || len(body) == 2 {
		h, err := parseSmallInt(body)
		if err != nil {
			return nil, false
		}
		hours = h
	} else {
		return nil, false
	}
	if hours > 14 || mins > 59 {
		return nil, false
	}
	offset := sign * (hours*3600 + mins*60)
	label := fmt.Sprintf("%c%02d:%02d", s[0], hours, mins)
	return time.FixedZone(label, offset), true
}

func parseSmallInt(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("invalid digit")
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}

func (o CompareOptions) temporalTruncateDuration() time.Duration {
	switch strings.ToLower(strings.TrimSpace(o.TemporalPrecision)) {
	case "exact":
		return 0
	case "second":
		return time.Second
	case "millisecond":
		return time.Millisecond
	default:
		// 默认微秒（6 位小数），直接消除 MSSQL datetimeoffset(7) vs PG/Kingbase timestamptz(6) 尾位差
		return time.Microsecond
	}
}

// resolveColumnCompareOptions 按表名与列顺序预编译每列生效的 CompareOptions（O(1) 热路径查表，零每行分配）
func resolveColumnCompareOptions(global CompareOptions, tableName string, colNames []string) []CompareOptions {
	out := make([]CompareOptions, len(colNames))
	for i := range out {
		out[i] = global
	}
	if len(global.TemporalOverrides) == 0 || len(colNames) == 0 {
		return out
	}
	tblLow := strings.ToLower(strings.TrimSpace(tableName))

	// 计算每条覆盖规则对某列的匹配优先级：0=不匹配, 1=*+*, 2=*+col, 3=table+*, 4=table+col
	for i, colName := range colNames {
		colLow := strings.ToLower(strings.TrimSpace(colName))
		// 按优先级由低到高依次叠加，保证精确表+精确列最高优先级且可局部继承低优先级字段
		for prio := 1; prio <= 4; prio++ {
			for _, ov := range global.TemporalOverrides {
				rt := strings.ToLower(strings.TrimSpace(ov.Table))
				rc := strings.ToLower(strings.TrimSpace(ov.Column))
				if rc == "" {
					continue
				}
				tWild := rt == "" || rt == "*"
				cWild := rc == "*"
				if !tWild && rt != tblLow {
					continue
				}
				if !cWild && rc != colLow {
					continue
				}
				p := 1
				if !tWild && !cWild {
					p = 4
				} else if !tWild && cWild {
					p = 3
				} else if tWild && !cWild {
					p = 2
				}
				if p != prio {
					continue
				}
				eff := out[i]
				// 显式配了某列的时间覆盖规则时，默认启用时间语义比对
				tTrue := true
				eff.TemporalSemanticEqual = &tTrue
				if strings.TrimSpace(ov.Precision) != "" {
					eff.TemporalPrecision = ov.Precision
				}
				if strings.TrimSpace(ov.TZMode) != "" {
					eff.TemporalTZMode = ov.TZMode
				}
				if strings.TrimSpace(ov.NaiveTimezone) != "" {
					eff.NaiveTimezone = ov.NaiveTimezone
				}
				if ov.OffsetMinutes != nil {
					eff.TemporalOffsetMinutes = *ov.OffsetMinutes
				}
				if ov.AllowZeroOffset != nil {
					eff.TemporalAllowZeroOffset = *ov.AllowZeroOffset
				}
				if ov.ToleranceSeconds != nil && *ov.ToleranceSeconds >= 0 {
					eff.TemporalToleranceSeconds = *ov.ToleranceSeconds
				}
				if len(ov.NullSentinels) > 0 {
					eff.TemporalNullSentinels = ov.NullSentinels
				}
				out[i] = eff
			}
		}
	}
	return out
}

func resolveTableRuleMap(rules []TableSyncRule) map[string]TableSyncRule {
	m := make(map[string]TableSyncRule, len(rules))
	for _, r := range rules {
		key := strings.ToLower(strings.TrimSpace(r.Table))
		if key != "" {
			m[key] = r
		}
	}
	return m
}

// resolveTableSyncFlags 计算单张表生效的 (insert, update, delete, skip) 开关
func resolveTableSyncFlags(syncMode string, globalIns, globalUpd, globalDel bool) (ins, upd, del, skipped bool) {
	switch strings.ToLower(strings.TrimSpace(syncMode)) {
	case "skip":
		return false, false, false, true
	case "insert_only":
		return true, false, false, false
	case "upsert":
		return true, true, false, false
	case "full_sync":
		return true, true, true, false
	default:
		return globalIns, globalUpd, globalDel, false
	}
}

// valuesEqualWithOptions 异构语义等价比较核心（支持时间 UTC 瞬间+精度截断、空串=NULL、换行/尾空容错）
func valuesEqualWithOptions(a, b core.Value, opts CompareOptions) bool {
	if opts.TreatEmptyAsNull {
		if isEmptyOrNull(a, opts.TrimTrailingSpaces) && isEmptyOrNull(b, opts.TrimTrailingSpaces) {
			return true
		}
	}
	if len(opts.TemporalNullSentinels) > 0 {
		if isNullOrTemporalSentinel(a, opts.TemporalNullSentinels) && isNullOrTemporalSentinel(b, opts.TemporalNullSentinels) {
			return true
		}
	}
	if a.Kind == core.KindNull && b.Kind == core.KindNull {
		return true
	}
	if a.Kind == core.KindNull || b.Kind == core.KindNull {
		return false
	}

	// 1. 时间语义等价（支持双端均为 KindTemporal，或一端 KindTemporal 一端时间文本，或配置了显式偏移/误差的时间文本列）
	if opts.temporalEnabled() &&
		(a.Kind == core.KindTemporal || b.Kind == core.KindTemporal ||
			opts.TemporalOffsetMinutes != 0 || opts.TemporalToleranceSeconds > 0) {
		if eq, handled := compareTemporalSemantic(a, b, opts); handled {
			return eq
		}
	}

	if a.Kind == b.Kind {
		switch a.Kind {
		case core.KindBool:
			return a.Bool == b.Bool
		case core.KindInt64:
			return a.I64 == b.I64
		case core.KindUint64:
			return a.U64 == b.U64
		case core.KindFloat64:
			return math.Abs(a.F64-b.F64) <= 1e-12
		case core.KindDecimal:
			return normalizeDecimalString(a.Str) == normalizeDecimalString(b.Str)
		case core.KindBytes:
			return bytes.Equal(a.Bytes, b.Bytes)
		case core.KindTemporal:
			return a.Temporal.Sentinel == b.Temporal.Sentinel && a.Temporal.Raw == b.Temporal.Raw
		default:
			return normalizeCompareText(a.Str, opts) == normalizeCompareText(b.Str, opts)
		}
	}

	// 2. 跨方言类型兼容比对：布尔 vs 0/1 整数（MySQL TINYINT(1) / SQLite INTEGER vs PG BOOLEAN）
	if a.Kind == core.KindBool && (b.Kind == core.KindInt64 || b.Kind == core.KindUint64) {
		return (a.Bool && (b.I64 == 1 || b.U64 == 1)) || (!a.Bool && b.I64 == 0 && b.U64 == 0)
	}
	if b.Kind == core.KindBool && (a.Kind == core.KindInt64 || a.Kind == core.KindUint64) {
		return (b.Bool && (a.I64 == 1 || a.U64 == 1)) || (!b.Bool && a.I64 == 0 && a.U64 == 0)
	}
	// 跨方言布尔 vs 文本 'true'/'false'/'1'/'0'
	if a.Kind == core.KindBool && b.Kind == core.KindText {
		if bv, ok := parseLooseBool(b.Str); ok {
			return a.Bool == bv
		}
	}
	if b.Kind == core.KindBool && a.Kind == core.KindText {
		if av, ok := parseLooseBool(a.Str); ok {
			return b.Bool == av
		}
	}
	// 3. 跨方言数值等价：如 Int64(100) vs Decimal("100.00") vs Float64(100)
	if af, aOK := asNumericFloat(a); aOK {
		if bf, bOK := asNumericFloat(b); bOK {
			return math.Abs(af-bf) <= 1e-12
		}
	}

	return normalizeCompareText(pipeline.FormatValuePlainText(a), opts) ==
		normalizeCompareText(pipeline.FormatValuePlainText(b), opts)
}

func isNullOrTemporalSentinel(v core.Value, sentinels []string) bool {
	if v.Kind == core.KindNull {
		return true
	}
	raw := extractTemporalRaw(v)
	if raw == "" {
		return false
	}
	var parsedDateLocal, parsedDateUTC string
	if parsed, _, ok := parseTemporalInstant(raw); ok {
		parsedDateLocal = parsed.Format("2006-01-02")
		parsedDateUTC = parsed.UTC().Format("2006-01-02")
	}
	for _, s := range sentinels {
		pat := strings.TrimSpace(s)
		if pat == "" {
			continue
		}
		if raw == pat || strings.HasPrefix(raw, pat) {
			return true
		}
		if parsedDateLocal != "" && (parsedDateLocal == pat || parsedDateUTC == pat) {
			return true
		}
	}
	return false
}

func isCommonNullSentinelDate(v core.Value) (string, bool) {
	for _, d := range []string{"0001-01-01", "1900-01-01", "1970-01-01"} {
		if isNullOrTemporalSentinel(v, []string{d}) && v.Kind != core.KindNull {
			return d, true
		}
	}
	return "", false
}

func isEmptyOrNull(v core.Value, trimSpaces bool) bool {
	if v.Kind == core.KindNull {
		return true
	}
	if v.Kind == core.KindText {
		if trimSpaces {
			return strings.TrimSpace(v.Str) == ""
		}
		return v.Str == ""
	}
	return false
}

func normalizeCompareText(s string, opts CompareOptions) string {
	if opts.NormalizeLineEndings {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
	}
	if opts.TrimTrailingSpaces {
		s = strings.TrimRight(s, " \t")
	}
	return s
}

func parseLooseBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "t", "1":
		return true, true
	case "false", "f", "0":
		return false, true
	default:
		return false, false
	}
}

// compareTemporalSemantic 跨方言时间语义比对，支持三种通用模式：
// 1) utc_instant（默认）：统一按 UTC 瞬间比对，解决 MSSQL datetimeoffset(7)+08:00 与 PG/Kingbase timestamptz(6) 假差异；
// 2) assume_tz：将无时区值按 NaiveTimezone 解释后再换算 UTC 瞬间，解决 MSSQL datetime2 与 PG/Kingbase timestamptz 差 8 小时问题；
// 3) wall_clock：忽略双方时区偏移，仅比较本地墙钟日历时间。
func compareTemporalSemantic(a, b core.Value, opts CompareOptions) (equal bool, handled bool) {
	if a.Kind == core.KindTemporal && b.Kind == core.KindTemporal {
		if a.Temporal.Sentinel != 0 || b.Temporal.Sentinel != 0 {
			return a.Temporal.Sentinel == b.Temporal.Sentinel, true
		}
	}
	aRaw := extractTemporalRaw(a)
	bRaw := extractTemporalRaw(b)
	if aRaw == "" || bRaw == "" {
		return false, false
	}
	mode := opts.normalizedTemporalTZMode()
	naiveLoc := time.UTC
	if mode == "assume_tz" {
		naiveLoc = opts.resolvedNaiveLocation()
	}
	at, aHasTZ, aOK := parseTemporalInstantInLocation(aRaw, naiveLoc)
	bt, bHasTZ, bOK := parseTemporalInstantInLocation(bRaw, naiveLoc)
	if !aOK || !bOK {
		return false, false
	}

	switch mode {
	case "wall_clock":
		at = projectWallClockUTC(at)
		bt = projectWallClockUTC(bt)
	case "assume_tz":
		at = at.UTC()
		bt = bt.UTC()
	default:
		// 当双端均携带时区偏移或一端有时区一端无时区时统一折算到 UTC 瞬间；双端均无时区时同按 wall-clock 截断比较。
		if aHasTZ || bHasTZ {
			at = at.UTC()
			bt = bt.UTC()
		}
	}

	// 应用精确固定偏移与允许误差范围：
	// - 当 TemporalOffsetMinutes == 0：直接判 |source - target| <= tol（或精度截断/四舍五入判等）
	// - 当 TemporalOffsetMinutes != 0：检查 (source + offset) 与 target 判等；
	//   若同时开启 TemporalAllowZeroOffset，则双离散点（+offset 或 +0）任一命中即判等，
	//   既兼容同列混有历史偏移行与正常行，又绝不吞掉其他时差的真实修改。
	if opts.TemporalOffsetMinutes != 0 {
		shifted := at.Add(time.Duration(opts.TemporalOffsetMinutes) * time.Minute)
		if matchTemporalPair(shifted, bt, opts) {
			return true, true
		}
		if opts.TemporalAllowZeroOffset && matchTemporalPair(at, bt, opts) {
			return true, true
		}
		return false, true
	}

	return matchTemporalPair(at, bt, opts), true
}

func matchTemporalPair(at, bt time.Time, opts CompareOptions) bool {
	if opts.TemporalToleranceSeconds > 0 {
		diff := at.Sub(bt)
		if diff < 0 {
			diff = -diff
		}
		return diff <= time.Duration(opts.TemporalToleranceSeconds)*time.Second
	}

	trunc := opts.temporalTruncateDuration()
	if trunc > 0 {
		// 同时兼容异构迁移中「截断(Truncate)」与「四舍五入(Round)」两种小数位落盘方式：
		// 例如 MSSQL datetimeoffset(7) .1214336 写入 PG/Kingbase timestamptz(6) 会四舍五入为 .121434
		return at.Truncate(trunc).Equal(bt.Truncate(trunc)) || at.Round(trunc).Equal(bt.Round(trunc))
	}
	return at.Equal(bt)
}

func projectWallClockUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

type cellDiffDiagnosis struct {
	reason             string
	suggestedOffsetMin int // 当 reason == "tz_shifted" 时，source + offset == target 所需的精确分钟差（如 -480）
	suggestedTolSec    int // 当 reason == "temporal_drift" 时，观测到的向上取整秒差
}

// diagnoseCellDiffReason 保留便捷返回主因标签（兼容已有单测）
func diagnoseCellDiffReason(a, b core.Value, opts CompareOptions) string {
	return diagnoseCellDiffDetail(a, b, opts).reason
}

// diagnoseCellDiffDetail 对已确认存在差异的单元格进行细粒度通用归因：
// 精准区分 tz_offset（单端无时区/同墙钟假差异）与 tz_shifted（双端均带时区但实差固定整半小时/整小时，如历史迁移 -8h）
func diagnoseCellDiffDetail(a, b core.Value, opts CompareOptions) cellDiffDiagnosis {
	// 1. 空串 vs NULL
	if (a.Kind == core.KindNull && b.Kind == core.KindText && strings.TrimSpace(b.Str) == "") ||
		(b.Kind == core.KindNull && a.Kind == core.KindText && strings.TrimSpace(a.Str) == "") {
		return cellDiffDiagnosis{reason: "empty_vs_null"}
	}
	if a.Kind == core.KindNull || b.Kind == core.KindNull {
		// 识别经典哨兵默认空日期（0001-01-01 / 1900-01-01 / 1970-01-01）与 NULL 差异
		nonNull := a
		if a.Kind == core.KindNull {
			nonNull = b
		}
		if _, ok := isCommonNullSentinelDate(nonNull); ok {
			return cellDiffDiagnosis{reason: "temporal_sentinel_null"}
		}
		return cellDiffDiagnosis{reason: "value_changed"}
	}

	// 2. 时间类差异细粒度归因（tz_offset / tz_shifted / temporal_precision / temporal_drift）
	aRaw := extractTemporalRaw(a)
	bRaw := extractTemporalRaw(b)
	isTemporalPair := a.Kind == core.KindTemporal || b.Kind == core.KindTemporal ||
		(len(aRaw) >= 10 && len(bRaw) >= 10 && aRaw[4] == '-' && bRaw[4] == '-')
	if isTemporalPair {
		if at, aHasTZ, aOK := parseTemporalInstant(aRaw); aOK {
			if bt, bHasTZ, bOK := parseTemporalInstant(bRaw); bOK {
				wDiff := projectWallClockUTC(at).Sub(projectWallClockUTC(bt))
				absWDiff := wDiff
				if absWDiff < 0 {
					absWDiff = -absWDiff
				}
				uSigned := bt.UTC().Sub(at.UTC()) // source + uSigned == target
				absUDiff := uSigned
				if absUDiff < 0 {
					absUDiff = -absUDiff
				}

				// 2.0 优先检测「被非 0 固定偏移反向推成不等」：两端原时间在不加偏移下本已相等，却因生效了非 0 offset 导致判不等
				if opts.TemporalOffsetMinutes != 0 && !opts.TemporalAllowZeroOffset {
					zeroOpts := opts
					zeroOpts.TemporalOffsetMinutes = 0
					if eqWithoutOffset, handled := compareTemporalSemantic(a, b, zeroOpts); handled && eqWithoutOffset {
						return cellDiffDiagnosis{reason: "offset_over_shifted", suggestedOffsetMin: 0}
					}
				}

				// 2a. 墙钟几乎一致（<1s），但因一端无时区或时区标签不同导致 UTC 不等 → 调 assume_tz / wall_clock 即可消除
				if absWDiff < time.Second && (aHasTZ != bHasTZ || absUDiff >= time.Second) {
					return cellDiffDiagnosis{reason: "tz_offset"}
				}
				// 2b. 绝对瞬间几乎一致，但墙钟相差较大（例如开启 wall_clock 后比较 Z vs +08）→ 切回 utc_instant 即可消除
				if absUDiff < time.Second && absWDiff >= time.Second {
					return cellDiffDiagnosis{reason: "tz_offset"}
				}
				// 2c. 亚秒级精度差异（< 1s）
				if absUDiff < time.Second {
					return cellDiffDiagnosis{reason: "temporal_precision"}
				}
				// 2d. 固定整半小时/整小时的真实时差偏移（如历史双重时区扣减 15:51+08 vs 07:51+08，精确差 -480 分钟）
				if absUDiff >= 30*time.Minute && absUDiff <= 14*time.Hour+time.Second {
					rem := absUDiff % (30 * time.Minute)
					if rem < time.Second || (30*time.Minute-rem) < time.Second {
						offsetMin := int(math.Round(uSigned.Minutes()))
						if aHasTZ != bHasTZ {
							return cellDiffDiagnosis{reason: "tz_offset", suggestedOffsetMin: offsetMin}
						}
						return cellDiffDiagnosis{reason: "tz_shifted", suggestedOffsetMin: offsetMin}
					}
				}
				// 2e. 小幅时间漂移（1 秒 ~ 15 分钟，典型如双写延迟/时钟轻漂）
				if absUDiff >= time.Second && absUDiff <= 15*time.Minute {
					sec := int(math.Ceil(absUDiff.Seconds()))
					if sec < 1 {
						sec = 1
					}
					return cellDiffDiagnosis{reason: "temporal_drift", suggestedTolSec: sec}
				}
			}
		}
	}

	// 3. 文本类常见假差异归因（尾空格 / 换行符 / 分隔符方向 / 首尾空白）
	aStr := pipeline.FormatValuePlainText(a)
	bStr := pipeline.FormatValuePlainText(b)
	if aStr != bStr {
		if strings.TrimRight(aStr, " \t") == strings.TrimRight(bStr, " \t") {
			return cellDiffDiagnosis{reason: "trailing_spaces"}
		}
		aLF := strings.ReplaceAll(strings.ReplaceAll(aStr, "\r\n", "\n"), "\r", "\n")
		bLF := strings.ReplaceAll(strings.ReplaceAll(bStr, "\r\n", "\n"), "\r", "\n")
		if aLF == bLF {
			return cellDiffDiagnosis{reason: "line_endings"}
		}
		if strings.TrimSpace(aStr) == strings.TrimSpace(bStr) {
			return cellDiffDiagnosis{reason: "whitespace_diff"}
		}
		if (strings.Contains(aStr, `\`) || strings.Contains(bStr, `\`)) &&
			strings.ReplaceAll(aStr, `\`, `/`) == strings.ReplaceAll(bStr, `\`, `/`) {
			return cellDiffDiagnosis{reason: "separator_diff"}
		}
	}

	_ = opts
	return cellDiffDiagnosis{reason: "value_changed"}
}

func extractTemporalRaw(v core.Value) string {
	switch v.Kind {
	case core.KindTemporal:
		return strings.TrimSpace(v.Temporal.Raw)
	case core.KindText:
		return strings.TrimSpace(v.Str)
	default:
		return ""
	}
}

// parseTemporalInstant 解析常见跨数据库时间字符串（无时区默认按 UTC 解析）
func parseTemporalInstant(raw string) (t time.Time, hasTZ bool, ok bool) {
	return parseTemporalInstantInLocation(raw, time.UTC)
}

// parseTemporalInstantInLocation 解析常见跨数据库时间字符串（无时区时间使用 naiveLoc 解析）
func parseTemporalInstantInLocation(raw string, naiveLoc *time.Location) (t time.Time, hasTZ bool, ok bool) {
	if naiveLoc == nil {
		naiveLoc = time.UTC
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false, false
	}

	// 兼容 MSSQL datetimeoffset(7) 形如 "2026-12-03 10:00:00.1234567 +08:00"（日期时间与时区之间有空格）
	normalized := normalizeTemporalLayout(s)

	tzLayouts := []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00:00",
		"2006-01-02 15:04:05.999999999-07:00:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02T15:04:05.999999999-07:00:00",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05.999999999-07",
		"2006-01-02 15:04:05Z07:00:00",
		"2006-01-02 15:04:05-07:00:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05-0700",
		"2006-01-02 15:04:05-07",
	}
	for _, layout := range tzLayouts {
		if parsed, err := time.Parse(layout, normalized); err == nil {
			return parsed, true, true
		}
	}

	naiveLayouts := []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range naiveLayouts {
		if parsed, err := time.ParseInLocation(layout, normalized, naiveLoc); err == nil {
			return parsed, false, true
		}
	}
	return time.Time{}, false, false
}

// normalizeTemporalLayout 折叠 MSSQL "2026-12-03 10:00:00.1234567 +08:00" 或 "+08:00" 前的多余空格
func normalizeTemporalLayout(s string) string {
	// 处理尾部 " +08:00" / " -07:00" / " Z"
	if idx := strings.LastIndexAny(s, "+-"); idx > 10 {
		prefix := strings.TrimRight(s[:idx], " ")
		if len(prefix) != idx {
			s = prefix + s[idx:]
		}
	} else if strings.HasSuffix(s, " Z") || strings.HasSuffix(s, " z") {
		s = strings.TrimRight(s[:len(s)-1], " ") + "Z"
	}
	return s
}

// StartDataDiffExportJob 后台流式导出全量差异明细（CSV 或原生 Excel .xlsx），支持异构库 / 文件 / .dbbak 全部比对组合
func (s *Service) StartDataDiffExportJob(req DataDiffExportRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if err := validateCompareEndpoints(req.Source, req.Target, false); err != nil {
		return job.Record{}, err
	}
	fmtLower := strings.ToLower(strings.TrimSpace(req.Format))
	if fmtLower != "csv" && fmtLower != "xlsx" {
		fmtLower = "xlsx"
	}

	title := fmt.Sprintf("导出数据差异复核表 (%s)", strings.ToUpper(fmtLower))
	rec := s.jobs.SubmitWithMeta(job.KindExport, title, job.SubmitMeta{
		SourceConnID: req.Source.ConnID,
		TargetConnID: req.Target.ConnID,
	}, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("初始化源端与目标端只读数据源")
		env, cleanup, err := s.openUnifiedCompareEnv(ctx, req.Source, req.Target)
		if err != nil {
			return err
		}
		defer cleanup()

		resolvedRules, rErr := s.resolveRequestPlaceholders(ctx, req.TableRules, req.ProfileID, req.SinceExpr, req.LastSyncAtMs)
		if rErr != nil {
			return rErr
		}
		plans, skipped, err := s.buildUnifiedComparePlans(ctx, env, req.Tables, resolvedRules, req.Transforms)
		if err != nil {
			return err
		}
		for _, sk := range skipped {
			rep.Warn(fmt.Sprintf("跳过表 %s：%s", sk.Table, sk.SkippedReason))
		}

		artDir, err := s.jobs.ArtifactDir(rep.JobID())
		if err != nil {
			return err
		}
		fileName := fmt.Sprintf("data_diff_review_%s.%s", time.Now().Format("20060102_150405"), fmtLower)
		filePath := filepath.Join(artDir, fileName)

		outFile, err := os.Create(filePath)
		if err != nil {
			return err
		}
		defer func() { _ = outFile.Close() }()

		headers := []string{"表名", "表策略", "差异类型", "主键值", "变更列", "源端记录(JSON)", "目标端记录(JSON)", "建议同步SQL"}
		var writeRow func([]string) error
		var finish func() error

		if fmtLower == "csv" {
			_, _ = outFile.Write([]byte{0xEF, 0xBB, 0xBF})
			cw := csv.NewWriter(outFile)
			if err := cw.Write(headers); err != nil {
				return err
			}
			writeRow = cw.Write
			finish = func() error { cw.Flush(); return cw.Error() }
		} else {
			xw, xErr := pipeline.NewStreamXLSXWriter(outFile, "DiffReview")
			if xErr != nil {
				return xErr
			}
			if err := xw.WriteHeader(headers); err != nil {
				_ = xw.Close()
				return err
			}
			writeRow = func(cols []string) error {
				vals := make([]core.Value, len(cols))
				for i, c := range cols {
					vals[i] = core.TextValue(c)
				}
				return xw.WriteRow(vals)
			}
			finish = xw.Close
		}

		rep.SetTables(0, len(plans))
		var diffCount int64

		for idx, p := range plans {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rep.SetStage(fmt.Sprintf("扫描并导出差异 (%d/%d): %s", idx+1, len(plans), p.tableName))
			modeLabel := p.syncMode
			if modeLabel == "" {
				modeLabel = "default"
			}
			err = s.streamUnifiedTableDiff(ctx, env, p, req.Options, true, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
				if kind == "identical" {
					return nil
				}
				var kindCN, pkJSON, changedStr, srcJSON, dstJSON, sqlPreview string
				switch kind {
				case "insert":
					kindCN = "源端新增 (INSERT)"
					pkJSON = marshalRowCompact(p.dstPKCols, extractValues(srcRow, p.pkIdxInCols))
					changedStr = strings.Join(p.dstCommonCols, ", ")
					srcJSON = marshalRowCompact(p.dstCommonCols, srcRow)
					writeRowVals := p.applyTransformsForWrite(srcRow, req.Options)
					sqlPreview = buildInsertDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, writeRowVals)
				case "update":
					kindCN = "双端变更 (UPDATE)"
					pkJSON = marshalRowCompact(p.dstPKCols, extractValues(srcRow, p.pkIdxInCols))
					names := make([]string, len(changedIdx))
					for i, ci := range changedIdx {
						names[i] = p.dstCommonCols[ci]
					}
					changedStr = strings.Join(names, ", ")
					srcJSON = marshalRowCompact(p.dstCommonCols, srcRow)
					dstJSON = marshalRowCompact(p.dstCommonCols, dstRow)
					writeRowVals := p.applyTransformsForWrite(srcRow, req.Options)
					sqlPreview = buildUpdateDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, p.dstPKCols, p.pkIdxInCols, changedIdx, writeRowVals)
				case "delete":
					kindCN = "仅目标独有 (默认保留)"
					pkJSON = marshalRowCompact(p.dstPKCols, extractValues(dstRow, p.pkIdxInCols))
					dstJSON = marshalRowCompact(p.dstCommonCols, dstRow)
					sqlPreview = "-- 并行期目标库独有数据默认保留；如需删除请显式启用 DELETE"
				}
				if wErr := writeRow([]string{p.tableName, modeLabel, kindCN, pkJSON, changedStr, srcJSON, dstJSON, sqlPreview}); wErr != nil {
					return wErr
				}
				diffCount++
				if diffCount%200 == 0 {
					rep.SetRows(diffCount, 0)
				}
				return nil
			})
			if err != nil {
				return err
			}
			rep.SetTables(idx+1, len(plans))
		}

		if err := finish(); err != nil {
			return err
		}
		rep.SetRows(diffCount, diffCount)
		rep.Log("全量差异复核表导出完成：共 %d 条差异记录", diffCount)
		rep.SetArtifact(filePath, fileName)
		return nil
	})
	return rec, nil
}

func marshalRowCompact(cols []string, vals []core.Value) string {
	m := make(map[string]any, len(cols))
	for i, c := range cols {
		if i < len(vals) {
			m[c] = vals[i].ToWireJSON()
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}
