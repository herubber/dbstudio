package dialect

import (
	"embed"
	"encoding/json"
	"sort"
	"strings"
	"sync"

	"dbstudio/internal/core"
)

//go:embed data/functions/*.json
var embeddedFunctions embed.FS

// FunctionSig 补全与文档悬停所需的单个 SQL 函数签名
type FunctionSig struct {
	Name       string `json:"name"`
	InsertText string `json:"insert_text"`
	Detail     string `json:"detail"`
	Note       string `json:"note,omitempty"`
}

type rawFuncLib struct {
	Extends   string        `json:"extends"`
	Remove    []string      `json:"remove"`
	Functions []FunctionSig `json:"functions"`
}

var (
	funcCacheMu sync.RWMutex
	funcCache   = make(map[string][]FunctionSig)
)

func functionLibKey(id core.DialectId) string {
	switch id.Family() {
	case core.FamilyMySQLLike:
		return "mysql"
	case core.FamilyPGLike:
		return "postgres"
	case core.FamilyTSQL:
		return "sqlserver"
	case core.FamilyOracleLike:
		return "oracle"
	case core.FamilySQLite:
		return "sqlite"
	case core.FamilyClickHouse:
		return "clickhouse"
	default:
		return ""
	}
}

// FunctionsFor 返回指定方言继承解析后的全部函数签名（按名称排序，结果进程内缓存）
func FunctionsFor(id core.DialectId) []FunctionSig {
	key := functionLibKey(id)
	if key == "" {
		return nil
	}

	funcCacheMu.RLock()
	if cached, ok := funcCache[key]; ok {
		funcCacheMu.RUnlock()
		return cached
	}
	funcCacheMu.RUnlock()

	merged, ok := resolveFuncLib(key, 0)
	if !ok {
		return nil
	}
	out := make([]FunctionSig, 0, len(merged))
	for _, sig := range merged {
		out = append(out, sig)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToUpper(out[i].Name) < strings.ToUpper(out[j].Name)
	})

	funcCacheMu.Lock()
	funcCache[key] = out
	funcCacheMu.Unlock()
	return out
}

func resolveFuncLib(key string, depth int) (map[string]FunctionSig, bool) {
	if depth > 8 {
		return nil, false
	}
	raw, err := embeddedFunctions.ReadFile("data/functions/" + key + ".json")
	if err != nil {
		return nil, false
	}
	var lib rawFuncLib
	if err := json.Unmarshal(raw, &lib); err != nil {
		return nil, false
	}

	merged := make(map[string]FunctionSig, len(lib.Functions))
	if lib.Extends != "" {
		parent, ok := resolveFuncLib(lib.Extends, depth+1)
		if !ok {
			return nil, false
		}
		for k, v := range parent {
			merged[k] = v
		}
	}
	for _, fn := range lib.Functions {
		merged[strings.ToUpper(fn.Name)] = fn
	}
	for _, rm := range lib.Remove {
		delete(merged, strings.ToUpper(rm))
	}
	return merged, true
}
