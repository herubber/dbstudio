package pipeline

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
)

// ColumnTransformRule 通用列级值变换规则（同时复用于比对同步、离线文件导入、批量导入与在线传输）
type ColumnTransformRule struct {
	Table  string `json:"table,omitempty" doc:"目标表名；留空或 * 表示匹配全部表"`
	Column string `json:"column" doc:"列名；* 表示匹配该表全部文本列"`
	Op     string `json:"op" enum:"replace,regex_replace,trim,empty_to_null,prefix,suffix,time_shift" doc:"变换动作（time_shift 用于对时间列施加固定平移，如 -8h / +8h / -480m）"`
	From   string `json:"from,omitempty" doc:"匹配子串或正则表达式（replace / regex_replace 使用）"`
	To     string `json:"to,omitempty" doc:"替换文本、前后缀内容或 time_shift 偏移量（如 -8h / +30m / -480）"`
}

type compiledSingleRule struct {
	op       string
	from     string
	to       string
	re       *regexp.Regexp
	shiftDur time.Duration
}

// CompiledRowTransforms 针对单张表与固定列顺序预编译的 O(1) 下标变换器，零热点分配
type CompiledRowTransforms struct {
	byCol [][]compiledSingleRule
	count int
}

// CompileRowTransforms 为指定表名和列清单预编译匹配的列变换规则
func CompileRowTransforms(tableName string, cols []string, rules []ColumnTransformRule) (*CompiledRowTransforms, error) {
	out := &CompiledRowTransforms{
		byCol: make([][]compiledSingleRule, len(cols)),
	}
	if len(rules) == 0 || len(cols) == 0 {
		return out, nil
	}
	tblLow := strings.ToLower(strings.TrimSpace(tableName))

	for _, r := range rules {
		rt := strings.ToLower(strings.TrimSpace(r.Table))
		if rt != "" && rt != "*" && rt != tblLow {
			continue
		}
		rc := strings.ToLower(strings.TrimSpace(r.Column))
		if rc == "" {
			continue
		}
		op := strings.ToLower(strings.TrimSpace(r.Op))
		if op == "" {
			continue
		}
		cr := compiledSingleRule{
			op:   op,
			from: r.From,
			to:   r.To,
		}
		if op == "regex_replace" {
			re, err := regexp.Compile(r.From)
			if err != nil {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("列变换正则表达式无效 (%s.%s): %v", r.Table, r.Column, err), err)
			}
			cr.re = re
		}
		if op == "time_shift" {
			dur, err := parseTimeShiftDuration(r.To)
			if err != nil {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("列变换时间偏移量无效 (%s.%s): %v（支持如 -8h / +8h / -480m / -480）", r.Table, r.Column, err), err)
			}
			cr.shiftDur = dur
		}
		for i, col := range cols {
			if rc == "*" || strings.ToLower(strings.TrimSpace(col)) == rc {
				out.byCol[i] = append(out.byCol[i], cr)
				out.count++
			}
		}
	}
	return out, nil
}

// RuleCount 返回该表实际命中的列变换规则总次数
func (ct *CompiledRowTransforms) RuleCount() int {
	if ct == nil {
		return 0
	}
	return ct.count
}

// ApplyRow 对整行值应用列变换（返回新切片，不污染原切片）
func (ct *CompiledRowTransforms) ApplyRow(row []core.Value) []core.Value {
	if ct == nil || ct.count == 0 || len(row) == 0 {
		return row
	}
	out := make([]core.Value, len(row))
	copy(out, row)
	for i := 0; i < len(out) && i < len(ct.byCol); i++ {
		if len(ct.byCol[i]) == 0 {
			continue
		}
		v := out[i]
		for _, r := range ct.byCol[i] {
			v = applySingleTransform(v, r)
		}
		out[i] = v
	}
	return out
}

func applySingleTransform(v core.Value, r compiledSingleRule) core.Value {
	if v.Kind == core.KindNull {
		return v
	}
	if r.op == "time_shift" {
		return applyTimeShiftTransform(v, r.shiftDur)
	}
	// 其余为字符串类值变换（数值/布尔/二进制保持原强类型）
	if v.Kind != core.KindText {
		return v
	}
	s := v.Str
	switch r.op {
	case "replace":
		if r.from != "" {
			s = strings.ReplaceAll(s, r.from, r.to)
		}
		return core.TextValue(s)
	case "regex_replace":
		if r.re != nil {
			s = r.re.ReplaceAllString(s, r.to)
		}
		return core.TextValue(s)
	case "trim":
		return core.TextValue(strings.TrimSpace(s))
	case "empty_to_null":
		if strings.TrimSpace(s) == "" {
			return core.NullValue()
		}
		return v
	case "prefix":
		if r.to != "" && !strings.HasPrefix(s, r.to) {
			return core.TextValue(r.to + s)
		}
		return v
	case "suffix":
		if r.to != "" && !strings.HasSuffix(s, r.to) {
			return core.TextValue(s + r.to)
		}
		return v
	default:
		return v
	}
}

// parseTimeShiftDuration 解析时间偏移表达式：支持 Go 时长（-8h / +1h30m / -480m / +30s）或纯整数分钟（-480 / +480）
func parseTimeShiftDuration(expr string) (time.Duration, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return 0, fmt.Errorf("偏移量不能为空")
	}
	if mins, err := strconv.Atoi(s); err == nil {
		return time.Duration(mins) * time.Minute, nil
	}
	return time.ParseDuration(s)
}

func applyTimeShiftTransform(v core.Value, shift time.Duration) core.Value {
	if shift == 0 {
		return v
	}
	switch v.Kind {
	case core.KindTemporal:
		if v.Temporal.Sentinel != 0 {
			return v
		}
		if shifted, ok := shiftTemporalString(v.Temporal.Raw, shift); ok {
			return core.TemporalValueOf(shifted, v.Temporal.SubKind, 0)
		}
		return v
	case core.KindText:
		if shifted, ok := shiftTemporalString(v.Str, shift); ok {
			return core.TextValue(shifted)
		}
		return v
	default:
		return v
	}
}

func shiftTemporalString(raw string, shift time.Duration) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	// 折叠 MSSQL "2026-12-03 10:00:00 +08:00" 时区前空格
	norm := s
	if idx := strings.LastIndexAny(norm, "+-"); idx > 10 {
		prefix := strings.TrimRight(norm[:idx], " ")
		if len(prefix) != idx {
			norm = prefix + norm[idx:]
		}
	} else if strings.HasSuffix(norm, " Z") || strings.HasSuffix(norm, " z") {
		norm = strings.TrimRight(norm[:len(norm)-1], " ") + "Z"
	}

	tzLayouts := []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00:00",
		"2006-01-02 15:04:05.999999999-07:00:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999-0700",
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05-07",
	}
	for _, layout := range tzLayouts {
		if parsed, err := time.Parse(layout, norm); err == nil {
			out := parsed.Add(shift)
			if strings.Contains(norm, "T") {
				return out.Format(time.RFC3339Nano), true
			}
			return out.Format("2006-01-02 15:04:05.999999999-07:00"), true
		}
	}
	naiveLayouts := []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, layout := range naiveLayouts {
		if parsed, err := time.ParseInLocation(layout, norm, time.UTC); err == nil {
			out := parsed.Add(shift)
			if strings.Contains(norm, "T") {
				return out.Format("2006-01-02T15:04:05.999999999"), true
			}
			return out.Format("2006-01-02 15:04:05.999999999"), true
		}
	}
	return "", false
}

// ValidateSQLFragment 供 pipeline 与 compare 共同复用的 WHERE/ORDER BY 安全片段校验
func ValidateSQLFragment(frag, fieldName string) error {
	return validateSQLFragment(frag, fieldName)
}

// ToggleSessionFKChecks 导出给 compare 同步阶段复用的会话级外键检查开关
func ToggleSessionFKChecks(ctx context.Context, conn driver.Conn, d core.DialectId, disable bool, rep *job.Reporter) func() {
	return toggleSessionFKChecks(ctx, conn, d, disable, rep)
}

// SplitSQLStatements 引号与注释感知的多语句分号拆分器（供后置 SQL 钩子使用）
func SplitSQLStatements(script string) []string {
	var out []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	inLineComment := false
	inBlockComment := false

	for i := 0; i < len(script); i++ {
		ch := script[i]
		next := byte(0)
		if i+1 < len(script) {
			next = script[i+1]
		}

		if inLineComment {
			cur.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			cur.WriteByte(ch)
			if ch == '*' && next == '/' {
				cur.WriteByte(next)
				i++
				inBlockComment = false
			}
			continue
		}
		if !inSingle && !inDouble {
			if ch == '-' && next == '-' {
				cur.WriteByte(ch)
				cur.WriteByte(next)
				i++
				inLineComment = true
				continue
			}
			if ch == '/' && next == '*' {
				cur.WriteByte(ch)
				cur.WriteByte(next)
				i++
				inBlockComment = true
				continue
			}
		}
		if ch == '\'' && !inDouble {
			cur.WriteByte(ch)
			if inSingle && next == '\'' {
				cur.WriteByte(next)
				i++
				continue
			}
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			cur.WriteByte(ch)
			inDouble = !inDouble
			continue
		}
		if ch == ';' && !inSingle && !inDouble {
			if stmt := strings.TrimSpace(cur.String()); stmt != "" {
				out = append(out, stmt)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if stmt := strings.TrimSpace(cur.String()); stmt != "" {
		out = append(out, stmt)
	}
	return out
}

// isNonTransactionalSQL 判断语句是否禁止在显式事务块内执行（如 PG/Kingbase 的 VACUUM / CONCURRENTLY）
func isNonTransactionalSQL(stmt string) bool {
	trimmed := strings.TrimSpace(stmt)
	// 跳过前置行注释
	for strings.HasPrefix(trimmed, "--") {
		if idx := strings.IndexByte(trimmed, '\n'); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[idx+1:])
		} else {
			return false
		}
	}
	upper := strings.ToUpper(trimmed)
	for _, prefix := range []string{
		"VACUUM",
		"CLUSTER",
		"REINDEX",
		"ALTER SYSTEM",
		"CREATE DATABASE",
		"DROP DATABASE",
		"CREATE TABLESPACE",
		"DROP TABLESPACE",
	} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	if strings.Contains(upper, " CONCURRENTLY ") {
		return true
	}
	return false
}

// ExecPostSQLHooks 在迁移/导入/传输完成后执行多语句后置 SQL 钩子（自动隔离 VACUUM 等非事务语句）
func ExecPostSQLHooks(
	ctx context.Context,
	conn driver.Conn,
	postSQL string,
	skipErrors bool,
	rep *job.Reporter,
) ([]job.PostSQLAudit, error) {
	stmts := SplitSQLStatements(postSQL)
	if len(stmts) == 0 {
		return nil, nil
	}
	results := make([]job.PostSQLAudit, 0, len(stmts))
	for idx, st := range stmts {
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		start := time.Now()
		nonTx := isNonTransactionalSQL(st)
		if rep != nil {
			modeHint := ""
			if nonTx {
				modeHint = "（独立非事务执行）"
			}
			rep.Log("执行后置 SQL (%d/%d)%s：%s", idx+1, len(stmts), modeHint, truncateLogSQL(st, 160))
		}
		_, err := conn.ExecPlain(ctx, st)
		dur := time.Since(start).Milliseconds()
		audit := job.PostSQLAudit{
			SQL:        st,
			DurationMs: dur,
			Status:     "ok",
		}
		if err != nil {
			audit.Status = "failed"
			audit.Error = err.Error()
			results = append(results, audit)
			if !skipErrors {
				return results, core.NewError(core.CodeDBServer, fmt.Sprintf("后置 SQL 第 %d 条执行失败: %v", idx+1, err), err)
			}
			if rep != nil {
				rep.Warn(fmt.Sprintf("后置 SQL 第 %d 条失败（已跳过）: %v", idx+1, err))
			}
			continue
		}
		results = append(results, audit)
	}
	return results, nil
}

func truncateLogSQL(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}
