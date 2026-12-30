package dialect

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/herubber/dbstudio/internal/core"
)

//go:embed knowledge/*.json
var embeddedKnowledge embed.FS

// FuncParamDoc 单个函数参数文档（供 SignatureHelp 参数高亮与 Hover 卡片渲染）
type FuncParamDoc struct {
	Name     string `json:"name"`
	Desc     string `json:"desc,omitempty"`
	Optional bool   `json:"optional,omitempty"`
}

// FuncOverload 函数的一个重载签名与占位插入模板
type FuncOverload struct {
	Signature  string         `json:"signature"`
	InsertText string         `json:"insert_text"`
	Returns    string         `json:"returns,omitempty"`
	Params     []FuncParamDoc `json:"params" nullable:"false"`
}

// FunctionDoc 方言知识包中的结构化函数条目
type FunctionDoc struct {
	Name       string         `json:"name"`
	Category   string         `json:"category"`
	Summary    string         `json:"summary"`
	Overloads  []FuncOverload `json:"overloads" nullable:"false"`
	Since      string         `json:"since,omitempty"`
	Deprecated string         `json:"deprecated,omitempty"`
	Example    string         `json:"example,omitempty"`
	Pitfall    string         `json:"pitfall,omitempty"`
}

// DialectSnippet 方言感知 SQL 语法模板（支持 Tab 跳转参数占位）
type DialectSnippet struct {
	Prefix     string `json:"prefix"`
	Label      string `json:"label"`
	InsertText string `json:"insert_text"`
	Doc        string `json:"doc,omitempty"`
}

type rawKnowledgePack struct {
	Dialect          string           `json:"dialect,omitempty"`
	Extends          string           `json:"extends,omitempty"`
	Remove           []string         `json:"remove,omitempty"`
	Keywords         []string         `json:"keywords,omitempty"`
	ReservedKeywords []string         `json:"reserved_keywords,omitempty"`
	DataTypes        []string         `json:"data_types,omitempty"`
	Snippets         []DialectSnippet `json:"snippets,omitempty"`
	Functions        []FunctionDoc    `json:"functions,omitempty"`
}

// KnowledgePack 继承合并后的完整只读方言知识包（进程级内存缓存）
type KnowledgePack struct {
	PackKey          string                  `json:"pack_key"`
	Keywords         []string                `json:"keywords" nullable:"false"`
	ReservedKeywords []string                `json:"reserved_keywords" nullable:"false"`
	DataTypes        []string                `json:"data_types" nullable:"false"`
	Snippets         []DialectSnippet        `json:"snippets" nullable:"false"`
	Functions        []FunctionDoc           `json:"functions" nullable:"false"`
	funcIndex        map[string]*FunctionDoc // O(1) 忽略大小写索引
	kwSet            map[string]struct{}
	reservedSet      map[string]struct{}
	contentHash      string
}

// EvaluatedFunctionDoc 经服务器版本评估后的函数视图（直接下发前端）
type EvaluatedFunctionDoc struct {
	FunctionDoc
	Compat                    VersionCompat `json:"compat"`
	VersionNote               string        `json:"version_note,omitempty"`
	IsDeprecatedOrUnsupported bool          `json:"is_deprecated_or_unsupported"`
}

// EvaluatedDialectPack 面向前端编辑器的完整方言知识包（0ms 驱动高亮 / SignatureHelp / Hover / 速查抽屉）
type EvaluatedDialectPack struct {
	Dialect            core.DialectId         `json:"dialect"`
	DialectName        string                 `json:"dialect_name"`
	PackKey            string                 `json:"pack_key"`
	QuoteStyle         QuoteStyle             `json:"quote_style"`
	UnquotedFold       CaseFold               `json:"unquoted_fold"`
	ConcatOp           string                 `json:"concat_op"`
	ServerVersion      string                 `json:"server_version,omitempty"`
	ServerVersionShort string                 `json:"server_version_short,omitempty"`
	ETag               string                 `json:"etag"`
	Keywords           []string               `json:"keywords" nullable:"false"`
	ReservedKeywords   []string               `json:"reserved_keywords" nullable:"false"`
	DataTypes          []string               `json:"data_types" nullable:"false"`
	Snippets           []DialectSnippet       `json:"snippets" nullable:"false"`
	Functions          []EvaluatedFunctionDoc `json:"functions" nullable:"false"`
}

var allPackKeys = []string{
	"mysql", "postgres", "sqlserver", "oracle", "sqlite", "clickhouse",
	"mariadb", "tidb", "oceanbase-mysql", "doris", "starrocks",
	"kingbase", "opengauss", "gaussdb", "dm",
	"oceanbase-oracle", "kingbase-oracle",
	"hive", "snowflake", "trino",
}

var (
	knowledgeMu      sync.RWMutex
	knowledgeCache   = make(map[string]*KnowledgePack)
	externalDirPath  string
	externalRawPacks = make(map[string]*rawKnowledgePack)
)

// LoadExternalKnowledgeDir 加载可选的用户自定义方言差分包目录（<dataDir>/knowledge/*.json）。
// 允许用户或企业内网在不重编二进制的前提下热扩展自有方言函数、关键字与模板。
func LoadExternalKnowledgeDir(dir string) error {
	dir = strings.TrimSpace(dir)
	knowledgeMu.Lock()
	defer knowledgeMu.Unlock()

	externalDirPath = dir
	externalRawPacks = make(map[string]*rawKnowledgePack)
	knowledgeCache = make(map[string]*KnowledgePack)
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		key := strings.ToLower(strings.TrimSuffix(ent.Name(), ".json"))
		rawBytes, rErr := os.ReadFile(filepath.Join(dir, ent.Name()))
		if rErr != nil {
			continue
		}
		var rp rawKnowledgePack
		if uErr := json.Unmarshal(rawBytes, &rp); uErr != nil {
			continue
		}
		externalRawPacks[key] = &rp
	}
	return nil
}

// PackKeyFor 将 47 种方言映射为最匹配的方言知识包 Key（精确差分包优先，其次按血缘基座兜底）
func PackKeyFor(id core.DialectId) string {
	switch id {
	case core.DialectMariaDB:
		return "mariadb"
	case core.DialectTiDB:
		return "tidb"
	case core.DialectOceanBaseMySQL:
		return "oceanbase-mysql"
	case core.DialectDoris, core.DialectSelectDB:
		return "doris"
	case core.DialectStarRocks:
		return "starrocks"
	case core.DialectKingbase:
		return "kingbase"
	case core.DialectOpenGauss, core.DialectMogDB, core.DialectVastbase, core.DialectGBase8c:
		return "opengauss"
	case core.DialectGaussDB:
		return "gaussdb"
	case core.DialectDM, core.DialectOscar:
		return "dm"
	case core.DialectOceanBaseOracle:
		return "oceanbase-oracle"
	case core.DialectKingbaseOracle, core.DialectPolarDBO:
		return "kingbase-oracle"
	case core.DialectHive:
		return "hive"
	case core.DialectSnowflake:
		return "snowflake"
	case core.DialectTrino:
		return "trino"
	}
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
		return "postgres"
	}
}

// KnowledgePackFor 返回指定方言继承合并后的完整只读知识包（线程安全缓存）
func KnowledgePackFor(id core.DialectId) *KnowledgePack {
	// 若存在外部按精确 DialectId 命名的热扩展包，优先以精确 ID 作为缓存键
	exactKey := strings.ToLower(string(id))
	key := PackKeyFor(id)

	knowledgeMu.RLock()
	if _, hasExactExt := externalRawPacks[exactKey]; hasExactExt {
		key = exactKey
	}
	if cached, ok := knowledgeCache[key]; ok {
		knowledgeMu.RUnlock()
		return cached
	}
	knowledgeMu.RUnlock()

	knowledgeMu.Lock()
	defer knowledgeMu.Unlock()
	if cached, ok := knowledgeCache[key]; ok {
		return cached
	}
	pack := resolveKnowledgePackLocked(key, 0)
	if pack == nil {
		pack = resolveKnowledgePackLocked("postgres", 0)
	}
	if pack == nil {
		pack = &KnowledgePack{
			PackKey:          key,
			Keywords:         []string{},
			ReservedKeywords: []string{},
			DataTypes:        []string{},
			Snippets:         []DialectSnippet{},
			Functions:        []FunctionDoc{},
			funcIndex:        map[string]*FunctionDoc{},
			kwSet:            map[string]struct{}{},
			reservedSet:      map[string]struct{}{},
		}
	}
	knowledgeCache[key] = pack
	return pack
}

func loadRawPackLocked(key string) *rawKnowledgePack {
	var base *rawKnowledgePack
	if data, err := embeddedKnowledge.ReadFile("knowledge/" + key + ".json"); err == nil {
		var rp rawKnowledgePack
		if json.Unmarshal(data, &rp) == nil {
			base = &rp
		}
	}
	ext := externalRawPacks[key]
	if base == nil && ext == nil {
		return nil
	}
	if base == nil {
		return ext
	}
	if ext == nil {
		return base
	}
	// 合并内置包 + 外部热扩展覆盖包
	merged := *base
	if ext.Extends != "" {
		merged.Extends = ext.Extends
	}
	merged.Remove = append(append([]string{}, base.Remove...), ext.Remove...)
	merged.Keywords = append(append([]string{}, base.Keywords...), ext.Keywords...)
	merged.ReservedKeywords = append(append([]string{}, base.ReservedKeywords...), ext.ReservedKeywords...)
	merged.DataTypes = append(append([]string{}, base.DataTypes...), ext.DataTypes...)
	merged.Snippets = append(append([]DialectSnippet{}, base.Snippets...), ext.Snippets...)
	merged.Functions = append(append([]FunctionDoc{}, base.Functions...), ext.Functions...)
	return &merged
}

func resolveKnowledgePackLocked(key string, depth int) *KnowledgePack {
	if depth > 8 {
		return nil
	}
	raw := loadRawPackLocked(key)
	if raw == nil {
		return nil
	}

	kws := make(map[string]struct{})
	reserved := make(map[string]struct{})
	types := make(map[string]struct{})
	snippets := make(map[string]DialectSnippet)
	funcs := make(map[string]FunctionDoc)

	if raw.Extends != "" {
		if parent := resolveKnowledgePackLocked(raw.Extends, depth+1); parent != nil {
			for _, w := range parent.Keywords {
				kws[w] = struct{}{}
			}
			for _, w := range parent.ReservedKeywords {
				reserved[w] = struct{}{}
			}
			for _, t := range parent.DataTypes {
				types[t] = struct{}{}
			}
			for _, sn := range parent.Snippets {
				snippets[sn.Prefix] = sn
			}
			for _, fn := range parent.Functions {
				funcs[strings.ToUpper(fn.Name)] = fn
			}
		}
	}

	for _, w := range raw.Keywords {
		if u := strings.ToUpper(strings.TrimSpace(w)); u != "" {
			kws[u] = struct{}{}
		}
	}
	for _, w := range raw.ReservedKeywords {
		if u := strings.ToUpper(strings.TrimSpace(w)); u != "" {
			reserved[u] = struct{}{}
		}
	}
	for _, t := range raw.DataTypes {
		if u := strings.ToUpper(strings.TrimSpace(t)); u != "" {
			types[u] = struct{}{}
		}
	}
	for _, sn := range raw.Snippets {
		if strings.TrimSpace(sn.Prefix) != "" {
			snippets[sn.Prefix] = sn
		}
	}
	for _, fn := range raw.Functions {
		if fn.Overloads == nil {
			fn.Overloads = []FuncOverload{}
		}
		for i := range fn.Overloads {
			if fn.Overloads[i].Params == nil {
				fn.Overloads[i].Params = []FuncParamDoc{}
			}
		}
		funcs[strings.ToUpper(fn.Name)] = fn
	}
	for _, rm := range raw.Remove {
		delete(funcs, strings.ToUpper(strings.TrimSpace(rm)))
	}
	enrichVectorAndGISKnowledge(key, types, snippets, funcs)

	kwList := sortedSetKeys(kws)
	resList := sortedSetKeys(reserved)
	typeList := sortedSetKeys(types)

	snipList := make([]DialectSnippet, 0, len(snippets))
	for _, sn := range snippets {
		snipList = append(snipList, sn)
	}
	sort.Slice(snipList, func(i, j int) bool {
		return snipList[i].Prefix < snipList[j].Prefix
	})

	fnList := make([]FunctionDoc, 0, len(funcs))
	for _, fn := range funcs {
		fnList = append(fnList, fn)
	}
	sort.Slice(fnList, func(i, j int) bool {
		return strings.ToUpper(fnList[i].Name) < strings.ToUpper(fnList[j].Name)
	})

	fnIdx := make(map[string]*FunctionDoc, len(fnList))
	for i := range fnList {
		fnIdx[strings.ToUpper(fnList[i].Name)] = &fnList[i]
	}

	// 计算稳定内容指纹，用于 HTTP ETag 304 强缓存
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%d|%d|%d|%d|%s", key, len(kwList), len(typeList), len(snipList), len(fnList), externalDirPath)
	for _, fn := range fnList {
		_, _ = h.Write([]byte(fn.Name))
		_, _ = h.Write([]byte(fn.Since))
		_, _ = h.Write([]byte(fn.Deprecated))
	}
	hash := hex.EncodeToString(h.Sum(nil))[:16]

	return &KnowledgePack{
		PackKey:          key,
		Keywords:         kwList,
		ReservedKeywords: resList,
		DataTypes:        typeList,
		Snippets:         snipList,
		Functions:        fnList,
		funcIndex:        fnIdx,
		kwSet:            kws,
		reservedSet:      reserved,
		contentHash:      hash,
	}
}

func sortedSetKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// FindFunctionDoc 按名称（忽略大小写）O(1) 查找内置函数文档
func FindFunctionDoc(id core.DialectId, name string) *FunctionDoc {
	pack := KnowledgePackFor(id)
	return pack.funcIndex[strings.ToUpper(strings.TrimSpace(name))]
}

// KeywordsFor 返回指定方言精准合并后的关键字列表
func KeywordsFor(id core.DialectId) []string {
	return KnowledgePackFor(id).Keywords
}

// IsDialectKeyword 判断词是否为指定方言的关键字
func IsDialectKeyword(id core.DialectId, word string) bool {
	_, ok := KnowledgePackFor(id).kwSet[strings.ToUpper(strings.TrimSpace(word))]
	return ok
}

// IsReservedKeyword 判断词是否为指定方言的保留字（用于 QuoteAuto 精准判断是否需要加引号，避免给 id/name 等普通字段误套引号）
func IsReservedKeyword(id core.DialectId, word string) bool {
	_, ok := KnowledgePackFor(id).reservedSet[strings.ToUpper(strings.TrimSpace(word))]
	return ok
}

// EvaluatePackForVersion 结合目标服务器版本生成完整前端方言知识包（含版本门控标记与 ETag）
func EvaluatePackForVersion(id core.DialectId, serverVersion string) EvaluatedDialectPack {
	pack := KnowledgePackFor(id)
	spec := SpecFor(id)

	var parsedVer *DbVersion
	var shortVer string
	if strings.TrimSpace(serverVersion) != "" {
		if v, ok := ParseServerVersion(id, serverVersion); ok {
			parsedVer = &v
			shortVer = v.DisplayShort(id)
		}
	}

	evalFns := make([]EvaluatedFunctionDoc, 0, len(pack.Functions))
	for _, fn := range pack.Functions {
		compat := CheckVersionCompat(id, parsedVer, fn.Since, fn.Deprecated)
		note := FormatVersionNote(id, compat)
		evalFns = append(evalFns, EvaluatedFunctionDoc{
			FunctionDoc:               fn,
			Compat:                    compat,
			VersionNote:               note,
			IsDeprecatedOrUnsupported: compat.Status != CompatSupported,
		})
	}

	etag := fmt.Sprintf(`"%s-%s-%s"`, pack.PackKey, shortVer, pack.contentHash)
	if shortVer == "" {
		etag = fmt.Sprintf(`"%s-any-%s"`, pack.PackKey, pack.contentHash)
	}

	return EvaluatedDialectPack{
		Dialect:            id,
		DialectName:        spec.Label,
		PackKey:            pack.PackKey,
		QuoteStyle:         spec.QuoteStyle,
		UnquotedFold:       spec.UnquotedFold,
		ConcatOp:           spec.ConcatOp,
		ServerVersion:      strings.TrimSpace(serverVersion),
		ServerVersionShort: shortVer,
		ETag:               etag,
		Keywords:           pack.Keywords,
		ReservedKeywords:   pack.ReservedKeywords,
		DataTypes:          pack.DataTypes,
		Snippets:           pack.Snippets,
		Functions:          evalFns,
	}
}

// DialectCompactProfile 面向 MCP Resource (dbstudio://dialects/{dialect}) 的超轻量方言核心摘要（< 3KB，防 360KB 全包爆上下文）
type DialectCompactProfile struct {
	Dialect       core.DialectId     `json:"dialect"`
	Label         string             `json:"label"`
	Family        core.DialectFamily `json:"family"`
	PackKey       string             `json:"pack_key"`
	QuoteStyle    QuoteStyle         `json:"quote_style"`
	UnquotedFold  CaseFold           `json:"unquoted_fold"`
	ConcatOp      string             `json:"concat_op"`
	DataTypes     []string           `json:"data_types"`
	Snippets      []DialectSnippet   `json:"snippets"`
	FunctionCount int                `json:"function_count"`
	TopPitfalls   []FunctionDoc      `json:"top_pitfalls,omitempty"`
}

// SummarizeDialectProfile 生成指定方言的精简核心契约与高频踩坑函数概览
func SummarizeDialectProfile(id core.DialectId) DialectCompactProfile {
	pack := KnowledgePackFor(id)
	spec := SpecFor(id)
	var pitfalls []FunctionDoc
	for _, fn := range pack.Functions {
		if strings.TrimSpace(fn.Pitfall) != "" {
			pitfalls = append(pitfalls, FunctionDoc{
				Name:       fn.Name,
				Category:   fn.Category,
				Summary:    fn.Summary,
				Since:      fn.Since,
				Deprecated: fn.Deprecated,
				Example:    fn.Example,
				Pitfall:    fn.Pitfall,
				Overloads:  []FuncOverload{},
			})
			if len(pitfalls) >= 15 {
				break
			}
		}
	}
	types := pack.DataTypes
	if len(types) > 45 {
		types = types[:45]
	}
	snips := pack.Snippets
	if len(snips) > 15 {
		snips = snips[:15]
	}
	return DialectCompactProfile{
		Dialect:       id,
		Label:         spec.Label,
		Family:        id.Family(),
		PackKey:       pack.PackKey,
		QuoteStyle:    spec.QuoteStyle,
		UnquotedFold:  spec.UnquotedFold,
		ConcatOp:      spec.ConcatOp,
		DataTypes:     types,
		Snippets:      snips,
		FunctionCount: len(pack.Functions),
		TopPitfalls:   pitfalls,
	}
}

// KnowledgeSearchResult 按关键词受控检索方言函数与模板结果（封顶 ≤ 8KB）
type KnowledgeSearchResult struct {
	Dialect      core.DialectId         `json:"dialect"`
	DialectName  string                 `json:"dialect_name"`
	Keyword      string                 `json:"keyword,omitempty"`
	TotalMatches int                    `json:"total_matches"`
	Functions    []EvaluatedFunctionDoc `json:"functions" nullable:"false"`
	Snippets     []DialectSnippet       `json:"snippets,omitempty"`
}

// SearchKnowledge 按关键词或踩坑过滤在目标方言知识库中精确检索 Top-N 函数与语法模板
func SearchKnowledge(id core.DialectId, serverVersion, keyword string, pitfallsOnly bool, limit int) KnowledgeSearchResult {
	if limit <= 0 {
		limit = 15
	}
	if limit > 25 {
		limit = 25
	}
	eval := EvaluatePackForVersion(id, serverVersion)
	kw := strings.ToLower(strings.TrimSpace(keyword))

	type scoredFn struct {
		fn    EvaluatedFunctionDoc
		score int
	}
	var hits []scoredFn
	for _, fn := range eval.Functions {
		if pitfallsOnly && strings.TrimSpace(fn.Pitfall) == "" && !fn.IsDeprecatedOrUnsupported {
			continue
		}
		score := 0
		if kw == "" {
			if strings.TrimSpace(fn.Pitfall) != "" {
				score = 10
			} else {
				score = 1
			}
		} else {
			nameLow := strings.ToLower(fn.Name)
			if nameLow == kw {
				score = 100
			} else if strings.HasPrefix(nameLow, kw) {
				score = 70
			} else if strings.Contains(nameLow, kw) {
				score = 50
			} else if strings.Contains(strings.ToLower(fn.Category), kw) {
				score = 35
			} else if strings.Contains(strings.ToLower(fn.Pitfall), kw) {
				score = 30
			} else if strings.Contains(strings.ToLower(fn.Summary), kw) || strings.Contains(strings.ToLower(fn.Example), kw) {
				score = 20
			}
		}
		if score > 0 {
			hits = append(hits, scoredFn{fn: fn, score: score})
		}
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].fn.Name < hits[j].fn.Name
	})

	total := len(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	outFns := make([]EvaluatedFunctionDoc, 0, len(hits))
	for _, h := range hits {
		outFns = append(outFns, h.fn)
	}

	var outSnips []DialectSnippet
	if kw != "" {
		for _, sn := range eval.Snippets {
			if strings.Contains(strings.ToLower(sn.Prefix), kw) ||
				strings.Contains(strings.ToLower(sn.Label), kw) ||
				strings.Contains(strings.ToLower(sn.Doc), kw) ||
				strings.Contains(strings.ToLower(sn.InsertText), kw) {
				outSnips = append(outSnips, sn)
				if len(outSnips) >= 8 {
					break
				}
			}
		}
	}

	return KnowledgeSearchResult{
		Dialect:      id,
		DialectName:  eval.DialectName,
		Keyword:      keyword,
		TotalMatches: total,
		Functions:    outFns,
		Snippets:     outSnips,
	}
}
