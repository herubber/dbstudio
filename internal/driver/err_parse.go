package driver

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	reLineGeneric = regexp.MustCompile(`(?i)(?:\bat\s+line\s+|\bline\s+|第\s*)(\d+)`)
	reColGeneric  = regexp.MustCompile(`(?i)(?:\bcolumn\s+|\bcol\s+|第\s*\d+\s*行[,，\s]*第\s*)(\d+)`)
	reOraCode     = regexp.MustCompile(`(?i)\b(?:ORA|PLS|SP2)-(\d{4,6})\b`)
	reDMCode      = regexp.MustCompile(`(?i)Error\s+(-?\d{3,6})\b`)
)

// parseLineColFromMessage 从各数据库方言错误/上下文文本中容错提取 1-based 行号与列号
func parseLineColFromMessage(texts ...string) (line int, col int) {
	for _, t := range texts {
		if strings.TrimSpace(t) == "" {
			continue
		}
		if line == 0 {
			if m := reLineGeneric.FindStringSubmatch(t); len(m) == 2 {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					line = v
				}
			}
		}
		if col == 0 {
			if m := reColGeneric.FindStringSubmatch(t); len(m) == 2 {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					col = v
				}
			}
		}
		if line > 0 && col > 0 {
			break
		}
	}
	return line, col
}

// parseOracleVendorCode 提取 ORA-/PLS- 错误编号
func parseOracleVendorCode(msg string) int {
	if m := reOraCode.FindStringSubmatch(msg); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	return 0
}

// parseDMVendorCode 提取达梦 DM8 错误编号（如 Error -2106）
func parseDMVendorCode(msg string) int {
	if m := reDMCode.FindStringSubmatch(msg); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			return v
		}
	}
	return 0
}
