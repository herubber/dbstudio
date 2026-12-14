package dialect

import (
	"strings"
	"unicode"

	"github.com/herubber/dbstudio/internal/core"
)

// needsQuoting 按目标方言规则判定标识符在 Auto 模式下是否需要加引号
func needsQuoting(name string, spec Spec) bool {
	if name == "" {
		return true
	}
	if IsReservedKeyword(spec.ID, name) {
		return true
	}
	for i, r := range name {
		if i == 0 && r >= '0' && r <= '9' {
			return true
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return true
		}
	}
	switch spec.UnquotedFold {
	case FoldUpper:
		return name != strings.ToUpper(name)
	case FoldLower:
		return name != strings.ToLower(name)
	default:
		return false
	}
}

// QuoteIdent 按指定方言与引号模式对单个标识符加引号，并正确转义内部引号字符
func QuoteIdent(name string, id core.DialectId, mode core.QuoteMode) string {
	if name == "" {
		return ""
	}
	if mode == "" {
		mode = core.QuoteAuto
	}
	spec := SpecFor(id)
	var need bool
	switch mode {
	case core.QuoteNever:
		need = false
	case core.QuoteAlways:
		need = true
	default:
		need = needsQuoting(name, spec)
	}
	if !need {
		return name
	}
	switch spec.QuoteStyle {
	case QuoteBacktick:
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	case QuoteBracket:
		return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
	default:
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	}
}

// QuoteQualified 对 [schema.]table[.column] 三段式名称分别按方言加引号
func QuoteQualified(schema, table, column string, id core.DialectId, mode core.QuoteMode) string {
	parts := make([]string, 0, 3)
	if schema != "" {
		parts = append(parts, QuoteIdent(schema, id, mode))
	}
	if table != "" {
		parts = append(parts, QuoteIdent(table, id, mode))
	}
	if column != "" {
		parts = append(parts, QuoteIdent(column, id, mode))
	}
	return strings.Join(parts, ".")
}

// EscapeStringLiteral 将字符串值转义为 SQL 单引号字面量（单引号加倍）
func EscapeStringLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
