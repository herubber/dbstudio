package dialect

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

// DbVersion 归一化后的数据库版本号（按 Major.Minor.Patch 可比）
type DbVersion struct {
	Major int `json:"major"`
	Minor int `json:"minor"`
	Patch int `json:"patch"`
}

// Compare 比较两个版本号：v < other 返回 -1，相等返回 0，v > other 返回 1
func (v DbVersion) Compare(other DbVersion) int {
	if v.Major != other.Major {
		if v.Major < other.Major {
			return -1
		}
		return 1
	}
	if v.Minor != other.Minor {
		if v.Minor < other.Minor {
			return -1
		}
		return 1
	}
	if v.Patch != other.Patch {
		if v.Patch < other.Patch {
			return -1
		}
		return 1
	}
	return 0
}

// VersionCompatStatus 版本兼容性状态枚举
type VersionCompatStatus string

const (
	CompatSupported     VersionCompatStatus = "supported"
	CompatRequiresNewer VersionCompatStatus = "requires_newer"
	CompatDeprecated    VersionCompatStatus = "deprecated"
)

// VersionCompat 函数/关键字在当前服务器版本下的兼容性评估结果
type VersionCompat struct {
	Status          VersionCompatStatus `json:"status" enum:"supported,requires_newer,deprecated"`
	Since           string              `json:"since,omitempty"`
	Current         string              `json:"current,omitempty"`
	SinceDeprecated string              `json:"since_deprecated,omitempty"`
}

var (
	reTiDBVer     = regexp.MustCompile(`(?i)TiDB[- ]v?(\d+)(?:\.(\d+))?(?:\.(\d+))?`)
	reKingbaseVR  = regexp.MustCompile(`(?i)V0*(\d+)R0*(\d+)(?:C0*(\d+))?`)
	reMSSQLYear   = regexp.MustCompile(`\b(200[58]|201[24679]|202[25])\b`)
	reOracleTag   = regexp.MustCompile(`(?i)\b(\d{1,2})(?:c|g|i|ai)\b`)
	reDMVer       = regexp.MustCompile(`(?i)\bV(\d+)(?:\.(\d+))?`)
	reFirstSemver = regexp.MustCompile(`(\d+)(?:\.(\d+))?(?:\.(\d+))?`)
)

// ParseServerVersion 按方言规则将数据库原始版本字符串解析为可比较的 DbVersion
func ParseServerVersion(id core.DialectId, raw string) (DbVersion, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DbVersion{}, false
	}
	// TiDB 形如 "8.0.11-TiDB-v7.5.1"：优先提取 TiDB 本体版本
	if id == core.DialectTiDB {
		if v, ok := extractSemverByRe(reTiDBVer, s); ok {
			return v, true
		}
	}
	// 人大金仓 KingbaseES 形如 "KingbaseES V008R006C008B0014"
	if id == core.DialectKingbase || id == core.DialectKingbaseOracle {
		if v, ok := extractSemverByRe(reKingbaseVR, s); ok {
			return v, true
		}
	}
	// SQL Server：把年份（2012~2025）与内核号（11.x~17.x）统一归一化为年份
	if id.Family() == core.FamilyTSQL {
		if v, ok := parseMSSQLVersion(s); ok {
			return v, true
		}
	}
	// Oracle / 达梦：支持 "19c" / "23ai" / "11g" / "V8" / "19.3.0.0"
	if id.Family() == core.FamilyOracleLike {
		if v, ok := parseOracleLikeVersion(s); ok {
			return v, true
		}
	}
	return extractSemverByRe(reFirstSemver, s)
}

// ParseVersionConstraint 解析知识包中的版本约束串（如 "8.0"、"16"、"2017"、"19c"、"3.35"）
func ParseVersionConstraint(id core.DialectId, spec string) (DbVersion, bool) {
	s := strings.TrimSuffix(strings.TrimSpace(spec), "+")
	if s == "" {
		return DbVersion{}, false
	}
	if id.Family() == core.FamilyTSQL {
		if v, ok := parseMSSQLVersion(s); ok {
			return v, true
		}
	}
	if id.Family() == core.FamilyOracleLike {
		if v, ok := parseOracleLikeVersion(s); ok {
			return v, true
		}
	}
	return extractSemverByRe(reFirstSemver, s)
}

func extractSemverByRe(re *regexp.Regexp, s string) (DbVersion, bool) {
	m := re.FindStringSubmatch(s)
	if len(m) < 2 {
		return DbVersion{}, false
	}
	maj, err := strconv.Atoi(m[1])
	if err != nil {
		return DbVersion{}, false
	}
	var min, pat int
	if len(m) > 2 && m[2] != "" {
		min, _ = strconv.Atoi(m[2])
	}
	if len(m) > 3 && m[3] != "" {
		pat, _ = strconv.Atoi(m[3])
	}
	return DbVersion{Major: maj, Minor: min, Patch: pat}, true
}

func parseMSSQLVersion(s string) (DbVersion, bool) {
	if m := reMSSQLYear.FindStringSubmatch(s); len(m) == 2 {
		yr, _ := strconv.Atoi(m[1])
		return DbVersion{Major: yr}, true
	}
	v, ok := extractSemverByRe(reFirstSemver, s)
	if !ok {
		return DbVersion{}, false
	}
	// 内核号转年份：11->2012, 12->2014, 13->2016, 14->2017, 15->2019, 16->2022, 17->2025
	kernelToYear := map[int]int{
		9:  2005,
		10: 2008,
		11: 2012,
		12: 2014,
		13: 2016,
		14: 2017,
		15: 2019,
		16: 2022,
		17: 2025,
	}
	if yr, exists := kernelToYear[v.Major]; exists {
		return DbVersion{Major: yr, Minor: v.Minor, Patch: v.Patch}, true
	}
	return v, true
}

func parseOracleLikeVersion(s string) (DbVersion, bool) {
	if m := reOracleTag.FindStringSubmatch(s); len(m) == 2 {
		maj, _ := strconv.Atoi(m[1])
		return DbVersion{Major: maj}, true
	}
	if m := reDMVer.FindStringSubmatch(s); len(m) >= 2 {
		maj, _ := strconv.Atoi(m[1])
		var min int
		if len(m) > 2 && m[2] != "" {
			min, _ = strconv.Atoi(m[2])
		}
		return DbVersion{Major: maj, Minor: min}, true
	}
	return extractSemverByRe(reFirstSemver, s)
}

// DisplayShort 返回适合状态栏与版本告警徽章展示的简洁版本号
func (v DbVersion) DisplayShort(id core.DialectId) string {
	switch id.Family() {
	case core.FamilyTSQL:
		if v.Major >= 2000 {
			return strconv.Itoa(v.Major)
		}
	case core.FamilyOracleLike:
		if v.Minor == 0 {
			return strconv.Itoa(v.Major)
		}
		return fmt.Sprintf("%d.%d", v.Major, v.Minor)
	case core.FamilyPGLike:
		if (id == core.DialectKingbase || id == core.DialectKingbaseOracle) && v.Major == 8 {
			return fmt.Sprintf("V%dR%d", v.Major, v.Minor)
		}
		if v.Minor == 0 && v.Major >= 10 {
			return strconv.Itoa(v.Major)
		}
	}
	if id == core.DialectSQLite && v.Patch > 0 {
		return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	}
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}

// CheckVersionCompat 评估单个条目（函数/特性）在当前服务器版本下的兼容性
func CheckVersionCompat(id core.DialectId, current *DbVersion, since, deprecated string) VersionCompat {
	since = strings.TrimSpace(since)
	deprecated = strings.TrimSpace(deprecated)

	if current == nil {
		if deprecated != "" {
			return VersionCompat{
				Status:          CompatDeprecated,
				SinceDeprecated: deprecated,
			}
		}
		return VersionCompat{Status: CompatSupported}
	}

	if since != "" {
		if minVer, ok := ParseVersionConstraint(id, since); ok && current.Compare(minVer) < 0 {
			return VersionCompat{
				Status:  CompatRequiresNewer,
				Since:   since,
				Current: current.DisplayShort(id),
			}
		}
	}

	if deprecated != "" {
		if depVer, ok := ParseVersionConstraint(id, deprecated); ok {
			if current.Compare(depVer) >= 0 {
				return VersionCompat{
					Status:          CompatDeprecated,
					SinceDeprecated: deprecated,
				}
			}
		} else {
			return VersionCompat{
				Status:          CompatDeprecated,
				SinceDeprecated: deprecated,
			}
		}
	}

	return VersionCompat{Status: CompatSupported}
}

// FormatVersionNote 生成面向补全菜单和诊断波浪线的中文版本提示语
func FormatVersionNote(id core.DialectId, compat VersionCompat) string {
	label := DialectShortName(id)
	switch compat.Status {
	case CompatRequiresNewer:
		return fmt.Sprintf("需 %s %s+（当前 %s）", label, compat.Since, compat.Current)
	case CompatDeprecated:
		if compat.SinceDeprecated != "" && !strings.EqualFold(compat.SinceDeprecated, "deprecated") {
			return fmt.Sprintf("已弃用（%s %s 起）", label, compat.SinceDeprecated)
		}
		return "已弃用函数"
	default:
		return ""
	}
}

// DialectShortName 返回简洁方言名称（用于状态栏与告警标签）
func DialectShortName(id core.DialectId) string {
	if sp := SpecFor(id); sp.Label != "" {
		return sp.Label
	}
	return string(id)
}
