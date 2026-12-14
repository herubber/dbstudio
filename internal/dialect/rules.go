package dialect

import (
	"embed"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/herubber/dbstudio/internal/core"
)

//go:embed data/rules/*.yaml
var embeddedRules embed.FS

// TypeRule 单个原生类型到规范类型的映射规则（供数据搬运/恢复/比对共享）
type TypeRule struct {
	NativeType     string `yaml:"native_type" json:"native_type"`
	Regex          bool   `yaml:"regex" json:"regex"`
	NormalizedType string `yaml:"normalized_type" json:"normalized_type"`
	PassThrough    bool   `yaml:"pass_through" json:"pass_through"`
	ImportExpr     string `yaml:"import_expr" json:"import_expr,omitempty"`

	compiledRe *regexp.Regexp
	exactSet   []string
}

// TypeRuleSet 某个方言血缘的类型规则集合
type TypeRuleSet struct {
	Dialect  string     `yaml:"dialect"`
	Rules    []TypeRule `yaml:"rules"`
	Fallback *TypeRule  `yaml:"fallback"`
}

var (
	ruleCacheMu sync.RWMutex
	ruleCache   = make(map[string]*TypeRuleSet)
)

func ruleKey(id core.DialectId) string {
	switch id.Family() {
	case core.FamilyMySQLLike:
		return "mysql"
	case core.FamilyPGLike:
		return "postgres"
	case core.FamilyTSQL:
		return "tsql"
	default:
		return ""
	}
}

// RulesFor 加载并缓存目标方言的类型规则集；无专属规则文件时返回 nil
func RulesFor(id core.DialectId) *TypeRuleSet {
	key := ruleKey(id)
	if key == "" {
		return nil
	}

	ruleCacheMu.RLock()
	if cached, ok := ruleCache[key]; ok {
		ruleCacheMu.RUnlock()
		return cached
	}
	ruleCacheMu.RUnlock()

	raw, err := embeddedRules.ReadFile("data/rules/" + key + ".yaml")
	if err != nil {
		return nil
	}
	var set TypeRuleSet
	if err := yaml.Unmarshal(raw, &set); err != nil {
		return nil
	}
	for i := range set.Rules {
		compileRule(&set.Rules[i])
	}
	if set.Fallback != nil {
		compileRule(set.Fallback)
	}

	ruleCacheMu.Lock()
	ruleCache[key] = &set
	ruleCacheMu.Unlock()
	return &set
}

func compileRule(r *TypeRule) {
	if r.Regex {
		r.compiledRe, _ = regexp.Compile("(?i)" + r.NativeType)
		return
	}
	parts := strings.Split(r.NativeType, "|")
	for _, p := range parts {
		trimmed := strings.ToLower(strings.TrimSpace(p))
		if trimmed != "" {
			r.exactSet = append(r.exactSet, trimmed)
		}
	}
}

// Match 按规则顺序（优先正则/精确，其次剥离括号参数前缀）匹配数据库原生类型串
func (rs *TypeRuleSet) Match(nativeType string) *TypeRule {
	if rs == nil {
		return nil
	}
	lower := strings.ToLower(strings.TrimSpace(nativeType))
	base := lower
	if idx := strings.IndexByte(lower, '('); idx > 0 {
		base = strings.TrimSpace(lower[:idx])
	}

	for i := range rs.Rules {
		r := &rs.Rules[i]
		if r.Regex {
			if r.compiledRe != nil && r.compiledRe.MatchString(lower) {
				return r
			}
			continue
		}
		for _, candidate := range r.exactSet {
			if lower == candidate || base == candidate {
				return r
			}
		}
	}
	return rs.Fallback
}
