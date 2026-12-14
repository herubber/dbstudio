package compare

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/pipeline"
)

// CellRuleTestRequest 单元格级规则实时试算请求（纯内存执行，零数据库 IO，100% 复用正式比对与列变换引擎）
type CellRuleTestRequest struct {
	Table       string                         `json:"table"`
	Column      string                         `json:"column"`
	SourceValue any                            `json:"source_value,omitempty"`
	TargetValue any                            `json:"target_value,omitempty"`
	Options     CompareOptions                 `json:"options,omitempty"`
	Transforms  []pipeline.ColumnTransformRule `json:"transforms,omitempty"`
}

// CellRuleTestResult 单元格级规则实时试算响应
type CellRuleTestResult struct {
	Equal                     bool           `json:"equal"`
	TransformedSource         any            `json:"transformed_source,omitempty"`
	TransformApplied          bool           `json:"transform_applied"`
	Reason                    string         `json:"reason,omitempty"`
	Explanation               string         `json:"explanation"`
	SuggestedOffsetMinutes    int            `json:"suggested_offset_minutes,omitempty"`
	SuggestedToleranceSeconds int            `json:"suggested_tolerance_seconds,omitempty"`
	EffectiveOptions          CompareOptions `json:"effective_options"`
	DetectedTemporal          bool           `json:"detected_temporal"`
	DetectedSeparatorDiff     bool           `json:"detected_separator_diff"`
}

// TestCellRule 使用与全库流式比对完全一致的后端语义与变换引擎，即时试算一对源/目单元格是否判等
func (s *Service) TestCellRule(req CellRuleTestRequest) (*CellRuleTestResult, error) {
	colName := strings.TrimSpace(req.Column)
	if colName == "" {
		colName = "_col"
	}
	tableName := strings.TrimSpace(req.Table)

	srcVal, srcTemporal := wireAnyToCompareValue(req.SourceValue)
	dstVal, dstTemporal := wireAnyToCompareValue(req.TargetValue)

	// 1. 若有列变换规则且开启「比对前应用变换」，按正式引擎一致顺序先对源值执行变换
	evalSrc := srcVal
	transformApplied := false
	if len(req.Transforms) > 0 && req.Options.ApplyTransformsBeforeCompare {
		compiled, err := pipeline.CompileRowTransforms(tableName, []string{colName}, req.Transforms)
		if err != nil {
			return nil, err
		}
		if compiled.RuleCount() > 0 {
			appliedRow := compiled.ApplyRow([]core.Value{srcVal})
			evalSrc = appliedRow[0]
			transformApplied = !valuesEqualStrictText(srcVal, evalSrc)
		}
	}

	// 2. 解析该列最终生效的 CompareOptions（自动合并单表/单列 temporal_overrides）
	colOpts := resolveColumnCompareOptions(req.Options, tableName, []string{colName})[0]
	equal := valuesEqualWithOptions(evalSrc, dstVal, colOpts)

	// 3. 检测通用路径分隔符差异（仅作前端试算引导，绝不硬编码任何业务列名）
	srcPlain := pipeline.FormatValuePlainText(srcVal)
	dstPlain := pipeline.FormatValuePlainText(dstVal)
	sepDiff := srcVal.Kind == core.KindText && dstVal.Kind == core.KindText &&
		srcPlain != dstPlain &&
		(strings.Contains(srcPlain, `\`) || strings.Contains(dstPlain, `\`)) &&
		strings.ReplaceAll(srcPlain, `\`, `/`) == strings.ReplaceAll(dstPlain, `\`, `/`)

	res := &CellRuleTestResult{
		Equal:                 equal,
		TransformedSource:     evalSrc.ToWireJSON(),
		TransformApplied:      transformApplied,
		EffectiveOptions:      colOpts,
		DetectedTemporal:      srcTemporal || dstTemporal,
		DetectedSeparatorDiff: sepDiff,
	}

	if equal {
		if transformApplied {
			res.Explanation = "应用列变换后，源端预览值与目标端在当前规则下判等通过。"
		} else if len(colOpts.TemporalNullSentinels) > 0 &&
			(srcVal.Kind == core.KindNull || dstVal.Kind == core.KindNull) &&
			srcVal.Kind != dstVal.Kind {
			res.Explanation = fmt.Sprintf("判等通过（哨兵空时间 %s 已视为等价于 NULL）。", strings.Join(colOpts.TemporalNullSentinels, ", "))
		} else if colOpts.TemporalOffsetMinutes != 0 && colOpts.TemporalAllowZeroOffset {
			res.Explanation = fmt.Sprintf("判等通过（已启用 %s 偏移并同时兼容 0 偏移混合行）。", formatOffsetMinutesLabel(colOpts.TemporalOffsetMinutes))
		} else if colOpts.TemporalOffsetMinutes != 0 {
			res.Explanation = fmt.Sprintf("判等通过（源端按 %s 偏移后与目标端一致）。", formatOffsetMinutesLabel(colOpts.TemporalOffsetMinutes))
		} else if colOpts.TemporalToleranceSeconds > 0 {
			res.Explanation = fmt.Sprintf("判等通过（双端时间差在允许误差 ±%ds 内）。", colOpts.TemporalToleranceSeconds)
		} else {
			res.Explanation = "双端值在当前语义规则下判等通过。"
		}
		return res, nil
	}

	diag := diagnoseCellDiffDetail(evalSrc, dstVal, colOpts)
	res.Reason = diag.reason
	res.SuggestedOffsetMinutes = diag.suggestedOffsetMin
	res.SuggestedToleranceSeconds = diag.suggestedTolSec
	res.Explanation = explainCellDiffDiagnosis(diag, colOpts)
	return res, nil
}

func explainCellDiffDiagnosis(diag cellDiffDiagnosis, opts CompareOptions) string {
	switch diag.reason {
	case "offset_over_shifted":
		return fmt.Sprintf(
			"两端原始时间瞬间本来就相等（差 0 秒），但因当前列生效了 %s 固定偏移反而被推成了不等！建议勾选「同时兼容 0 偏移（混合新老行）」，或把偏移收窄为仅覆盖异常列。",
			formatOffsetMinutesLabel(opts.TemporalOffsetMinutes),
		)
	case "tz_shifted":
		return fmt.Sprintf(
			"两端均带时区，但 UTC 瞬间固定相差 %s（典型如历史迁移双重时区偏移）。建议配置固定偏移 %s（若同列混有正常行请一并勾选「同时兼容 0 偏移」）。",
			formatOffsetMinutesLabel(diag.suggestedOffsetMin),
			formatOffsetMinutesLabel(diag.suggestedOffsetMin),
		)
	case "tz_offset":
		return "疑似时区解释差异（无时区列或墙钟/UTC 模式不一致），可尝试调整时区策略（UTC 瞬间 / 按指定时区解释 / 仅墙钟）。"
	case "temporal_precision":
		return "存在亚秒级小数位精度差异（< 1 秒），可调整时间截断精度（微秒 / 毫秒 / 秒）。"
	case "temporal_drift":
		return fmt.Sprintf("存在小幅时间偏差（约 %d 秒），若属合理误差可设置允许误差容差 ±%ds。", diag.suggestedTolSec, diag.suggestedTolSec)
	case "separator_diff":
		return `检测到反斜杠 (\) 与正斜杠 (/) 分隔符差异，可添加列变换 replace (\ → /) 并开启「比对前应用变换」。`
	case "temporal_sentinel_null":
		return "一端为 NULL、另一端为默认哨兵时间（如 0001-01-01 / 1900-01-01），配置「哨兵时间等价 NULL」即可消除此假差异。"
	case "empty_vs_null":
		return "一端为 NULL、另一端为空字符串，开启「空串等价 NULL」即可判等。"
	case "line_endings":
		return "文本内容一致，仅换行符（CRLF vs LF）不同，开启「忽略换行符差异」即可判等。"
	case "trailing_spaces":
		return "文本内容一致，仅末尾空格数量不同，开启「忽略末尾空格」即可判等。"
	case "whitespace_diff":
		return "仅首尾空白不同，可添加列变换 trim 并开启「比对前应用变换」。"
	default:
		return "在当前比对规则下双端值仍不相等，可继续调整时间/文本语义或列变换规则试算。"
	}
}

func formatOffsetMinutesLabel(mins int) string {
	if mins == 0 {
		return "0m"
	}
	sign := "+"
	abs := mins
	if mins < 0 {
		sign = "-"
		abs = -mins
	}
	if abs%60 == 0 {
		return fmt.Sprintf("%s%dh (%d分钟)", sign, abs/60, mins)
	}
	return fmt.Sprintf("%s%dm", sign, abs)
}

func wireAnyToCompareValue(raw any) (core.Value, bool) {
	if raw == nil {
		return core.NullValue(), false
	}
	switch v := raw.(type) {
	case bool:
		return core.BoolValue(v), false
	case int:
		return core.Int64Value(int64(v)), false
	case int64:
		return core.Int64Value(v), false
	case float64:
		if math.Trunc(v) == v && v >= math.MinInt64 && v <= math.MaxInt64 {
			return core.Int64Value(int64(v)), false
		}
		return core.Float64Value(v), false
	case json.Number:
		if i64, err := v.Int64(); err == nil {
			return core.Int64Value(i64), false
		}
		if f64, err := v.Float64(); err == nil {
			return core.Float64Value(f64), false
		}
		return core.TextValue(v.String()), false
	case string:
		trimmed := strings.TrimSpace(v)
		if len(trimmed) >= 10 && trimmed[4] == '-' && trimmed[7] == '-' {
			if _, hasTZ, ok := parseTemporalInstant(trimmed); ok {
				sub := "timestamp"
				if hasTZ {
					sub = "timestamptz"
				}
				return core.TemporalValueOf(trimmed, sub, 0), true
			}
		}
		return core.TextValue(v), false
	default:
		b, err := json.Marshal(v)
		if err == nil {
			return core.TextValue(string(b)), false
		}
		return core.TextValue(fmt.Sprintf("%v", v)), false
	}
}

func valuesEqualStrictText(a, b core.Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	return pipeline.FormatValuePlainText(a) == pipeline.FormatValuePlainText(b)
}
