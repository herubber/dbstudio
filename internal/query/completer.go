package query

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"dbstudio/internal/catalog"
	"dbstudio/internal/core"
	"dbstudio/internal/dialect"
	"dbstudio/internal/session"
)

// CompletionContext 七类补全上下文（优先级由高到低）
type CompletionContext string

const (
	CtxColumnOfAlias CompletionContext = "column_of_alias"
	CtxTableRef      CompletionContext = "table_ref"
	CtxDDLTarget     CompletionContext = "ddl_target"
	CtxFuncArg       CompletionContext = "func_arg"
	CtxColumnExpr    CompletionContext = "column_expr"
	CtxKeywordOnly   CompletionContext = "keyword_only"
	CtxFallback      CompletionContext = "fallback"
)

// CompletionItemKind 补全候选项类别
type CompletionItemKind string

const (
	ItemColumn   CompletionItemKind = "column"
	ItemTable    CompletionItemKind = "table"
	ItemView     CompletionItemKind = "view"
	ItemSchema   CompletionItemKind = "schema"
	ItemFunction CompletionItemKind = "function"
	ItemRoutine  CompletionItemKind = "routine"
	ItemKeyword  CompletionItemKind = "keyword"
)

// CompletionItem 单条补全候选（适配 CodeMirror 6 与 TUI 自动补全）
type CompletionItem struct {
	Label      string             `json:"label"`
	InsertText string             `json:"insert_text"`
	Kind       CompletionItemKind `json:"kind"`
	Detail     string             `json:"detail,omitempty"`
	Doc        string             `json:"doc,omitempty"`
	SortScore  int                `json:"sort_score"`
}

// CompletionRequest 补全请求参数
type CompletionRequest struct {
	SessionID string         `json:"session_id"`
	SQL       string         `json:"sql"`
	CursorPos int            `json:"cursor_pos"` // 字节偏移
	Schema    string         `json:"schema,omitempty"`
	QuoteMode core.QuoteMode `json:"quote_mode,omitempty"`
	Limit     int            `json:"limit,omitempty"`
}

// CompletionResponse 补全响应结果
type CompletionResponse struct {
	Context     CompletionContext `json:"context"`
	Prefix      string            `json:"prefix"`
	Items       []CompletionItem  `json:"items" nullable:"false"`
	ElapsedMs   int64             `json:"elapsed_ms"`
}

type cursorAnalysis struct {
	ctx    CompletionContext
	alias  string
	prefix string
}

type cachedEntry[T any] struct {
	at   time.Time
	data T
}

// Completer 方言感知智能补全引擎（内置 60s TTL 会话级元数据缓存，DDL 执行后自动精准失效）
type Completer struct {
	sessions *session.Manager
	catalog  *catalog.Service
	ttl      time.Duration

	mu       sync.RWMutex
	tables   map[string]cachedEntry[[]catalog.TableSummary]
	columns  map[string]cachedEntry[[]catalog.ColumnDef]
	routines map[string]cachedEntry[[]catalog.RoutineInfo]
}

func NewCompleter(sessions *session.Manager, cat *catalog.Service) *Completer {
	return &Completer{
		sessions: sessions,
		catalog:  cat,
		ttl:      60 * time.Second,
		tables:   make(map[string]cachedEntry[[]catalog.TableSummary]),
		columns:  make(map[string]cachedEntry[[]catalog.ColumnDef]),
		routines: make(map[string]cachedEntry[[]catalog.RoutineInfo]),
	}
}

// InvalidateSession 失效指定会话的全部补全缓存（切库、关闭会话或执行 DDL 时调用）
func (c *Completer) InvalidateSession(sessionID string) {
	if sessionID == "" {
		return
	}
	prefix := sessionID + "|"
	c.mu.Lock()
	for k := range c.tables {
		if strings.HasPrefix(k, prefix) {
			delete(c.tables, k)
		}
	}
	for k := range c.columns {
		if strings.HasPrefix(k, prefix) {
			delete(c.columns, k)
		}
	}
	for k := range c.routines {
		if strings.HasPrefix(k, prefix) {
			delete(c.routines, k)
		}
	}
	c.mu.Unlock()
}

// Complete 执行方言感知智能补全
func (c *Completer) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	start := time.Now()
	if req.Limit <= 0 || req.Limit > 200 {
		req.Limit = 80
	}
	quoteMode := req.QuoteMode
	if quoteMode == "" {
		quoteMode = core.QuoteAuto
	}

	// 获取会话方言信息
	var dial core.DialectId
	for _, s := range c.sessions.ListSessions() {
		if s.SessionID == req.SessionID {
			dial = s.Dialect
			break
		}
	}
	if dial == "" {
		return CompletionResponse{}, core.NewError(core.CodeNotFound, "会话不存在: "+req.SessionID, nil)
	}

	pos := req.CursorPos
	if pos < 0 {
		pos = 0
	}
	if pos > len(req.SQL) {
		pos = len(req.SQL)
	}

	// 定位光标所在语句，避免多语句文件中其他语句的表别名串台
	stmtSQL := req.SQL
	relPos := pos
	if sp, ok := FindStatementAtOffset(dial, req.SQL, pos); ok {
		stmtSQL = sp.SQL
		relPos = pos - sp.Start
		if relPos < 0 {
			relPos = 0
		}
		if relPos > len(stmtSQL) {
			relPos = len(stmtSQL)
		}
	}

	analysis := analyzeCursorContext(stmtSQL[:relPos], dial.Family() == core.FamilyMySQLLike)
	refs := ExtractTableRefs(dial, stmtSQL)
	prefixLower := strings.ToLower(analysis.prefix)

	var items []CompletionItem
	seen := make(map[string]bool)
	addItem := func(it CompletionItem) {
		if prefixLower != "" && !strings.Contains(strings.ToLower(it.Label), prefixLower) {
			return
		}
		// 精确前缀匹配加分，让首字母命中的项排最前
		if prefixLower != "" && strings.HasPrefix(strings.ToLower(it.Label), prefixLower) {
			it.SortScore -= 20
		}
		key := string(it.Kind) + "|" + strings.ToLower(it.Label)
		if seen[key] {
			return
		}
		seen[key] = true
		items = append(items, it)
	}

	addColumnsOf := func(schema, table, aliasLabel string, baseScore int) {
		cols := c.getColumnsCached(ctx, req.SessionID, schema, table)
		for _, col := range cols {
			detail := col.DataType
			if aliasLabel != "" {
				detail = aliasLabel + " · " + detail
			}
			addItem(CompletionItem{
				Label:      col.Name,
				InsertText: dialect.QuoteIdent(col.Name, dial, quoteMode),
				Kind:       ItemColumn,
				Detail:     detail,
				Doc:        col.Comment,
				SortScore:  baseScore,
			})
		}
	}

	addTables := func(schema string, baseScore int) {
		tbls := c.getTablesCached(ctx, req.SessionID, schema)
		for _, t := range tbls {
			kind := ItemTable
			if t.Kind != catalog.KindTable {
				kind = ItemView
			}
			addItem(CompletionItem{
				Label:      t.Name,
				InsertText: dialect.QuoteIdent(t.Name, dial, quoteMode),
				Kind:       kind,
				Detail:     string(t.Kind),
				Doc:        t.Comment,
				SortScore:  baseScore,
			})
		}
	}

	addFunctionsAndRoutines := func(baseScore int) {
		for _, fn := range dialect.FunctionsFor(dial) {
			addItem(CompletionItem{
				Label:      fn.Name,
				InsertText: fn.Name + "()",
				Kind:       ItemFunction,
				Detail:     fn.Detail,
				Doc:        fn.Note,
				SortScore:  baseScore,
			})
		}
		for _, rt := range c.getRoutinesCached(ctx, req.SessionID, req.Schema) {
			if rt.Kind == catalog.KindTrigger {
				continue
			}
			addItem(CompletionItem{
				Label:      rt.Name,
				InsertText: dialect.QuoteIdent(rt.Name, dial, quoteMode) + "()",
				Kind:       ItemRoutine,
				Detail:     string(rt.Kind),
				SortScore:  baseScore - 5,
			})
		}
	}

	addKeywords := func(baseScore int) {
		for _, kw := range dialect.AllKeywords() {
			addItem(CompletionItem{
				Label:      kw,
				InsertText: kw,
				Kind:       ItemKeyword,
				Detail:     "keyword",
				SortScore:  baseScore,
			})
		}
	}

	switch analysis.ctx {
	case CtxColumnOfAlias:
		matched := false
		for _, ref := range refs {
			if strings.EqualFold(ref.Alias, analysis.alias) || strings.EqualFold(ref.Table, analysis.alias) {
				sch := ref.Schema
				if sch == "" {
					sch = req.Schema
				}
				addColumnsOf(sch, ref.Table, ref.Table, 10)
				matched = true
			}
		}
		// 若 alias 不是 FROM 别名，可能是 schema.table（如 public.）
		if !matched {
			addTables(analysis.alias, 15)
		}

	case CtxTableRef, CtxDDLTarget:
		addTables(req.Schema, 10)
		addKeywords(80)

	case CtxFuncArg:
		for _, ref := range refs {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			addColumnsOf(sch, ref.Table, ref.Table, 10)
		}
		addFunctionsAndRoutines(30)

	case CtxColumnExpr:
		for _, ref := range refs {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			addColumnsOf(sch, ref.Table, ref.Table, 10)
		}
		addFunctionsAndRoutines(40)
		addKeywords(70)

	case CtxKeywordOnly:
		addKeywords(10)

	default: // Fallback
		for _, ref := range refs {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			addColumnsOf(sch, ref.Table, ref.Table, 10)
		}
		addTables(req.Schema, 30)
		addFunctionsAndRoutines(50)
		addKeywords(70)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].SortScore != items[j].SortScore {
			return items[i].SortScore < items[j].SortScore
		}
		return strings.ToLower(items[i].Label) < strings.ToLower(items[j].Label)
	})
	if len(items) > req.Limit {
		items = items[:req.Limit]
	}
	if items == nil {
		items = []CompletionItem{}
	}

	return CompletionResponse{
		Context:   analysis.ctx,
		Prefix:    analysis.prefix,
		Items:     items,
		ElapsedMs: time.Since(start).Milliseconds(),
	}, nil
}

// analyzeCursorContext 纯词法判定光标前 7 类补全上下文（零重型 AST，亚毫秒级）
func analyzeCursorContext(prefixSQL string, hashComment bool) cursorAnalysis {
	// 检测光标紧邻的正在输入的半截词
	currentWord := ""
	trimEnd := prefixSQL
	if len(prefixSQL) > 0 && isIdentChar(prefixSQL[len(prefixSQL)-1]) {
		i := len(prefixSQL)
		for i > 0 && isIdentChar(prefixSQL[i-1]) {
			i--
		}
		currentWord = prefixSQL[i:]
		trimEnd = prefixSQL[:i]
	}

	toks := lexSQLTokens(trimEnd, hashComment)
	if len(toks) == 0 {
		return cursorAnalysis{ctx: CtxKeywordOnly, prefix: currentWord}
	}

	last := toks[len(toks)-1]
	// 1. alias. 之后
	if last.text == "." && len(toks) >= 2 && toks[len(toks)-2].isWord {
		return cursorAnalysis{
			ctx:    CtxColumnOfAlias,
			alias:  toks[len(toks)-2].raw(),
			prefix: currentWord,
		}
	}

	// 2. 函数左括号 fn( 之后
	if last.text == "(" && len(toks) >= 2 && toks[len(toks)-2].isWord {
		prevUpper := strings.ToUpper(toks[len(toks)-2].raw())
		if !isClauseStopWord(prevUpper) && prevUpper != "IN" && prevUpper != "VALUES" {
			return cursorAnalysis{ctx: CtxFuncArg, prefix: currentWord}
		}
	}

	// 3. 回溯最近的关键字上下文
	for i := len(toks) - 1; i >= 0; i-- {
		if !toks[i].isWord {
			if toks[i].text == ";" {
				return cursorAnalysis{ctx: CtxKeywordOnly, prefix: currentWord}
			}
			continue
		}
		w := strings.ToUpper(toks[i].raw())
		switch w {
		case "FROM", "JOIN", "UPDATE", "INTO", "DESC", "DESCRIBE":
			return cursorAnalysis{ctx: CtxTableRef, prefix: currentWord}
		case "TABLE":
			if i > 0 {
				prev := strings.ToUpper(toks[i-1].raw())
				if prev == "ALTER" || prev == "DROP" || prev == "TRUNCATE" {
					return cursorAnalysis{ctx: CtxDDLTarget, prefix: currentWord}
				}
			}
		case "SELECT", "WHERE", "ON", "HAVING", "SET", "AND", "OR":
			return cursorAnalysis{ctx: CtxColumnExpr, prefix: currentWord}
		case "BY":
			if i > 0 {
				prev := strings.ToUpper(toks[i-1].raw())
				if prev == "GROUP" || prev == "ORDER" {
					return cursorAnalysis{ctx: CtxColumnExpr, prefix: currentWord}
				}
			}
		}
	}

	return cursorAnalysis{ctx: CtxFallback, prefix: currentWord}
}

func (c *Completer) getTablesCached(ctx context.Context, sessionID, schema string) []catalog.TableSummary {
	key := sessionID + "|" + schema
	now := time.Now()
	c.mu.RLock()
	if ent, ok := c.tables[key]; ok && now.Sub(ent.at) < c.ttl {
		c.mu.RUnlock()
		return ent.data
	}
	c.mu.RUnlock()

	qctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	list, err := c.catalog.ListTables(qctx, sessionID, schema)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	c.tables[key] = cachedEntry[[]catalog.TableSummary]{at: now, data: list}
	c.mu.Unlock()
	return list
}

func (c *Completer) getColumnsCached(ctx context.Context, sessionID, schema, table string) []catalog.ColumnDef {
	key := sessionID + "|" + schema + "|" + strings.ToLower(table)
	now := time.Now()
	c.mu.RLock()
	if ent, ok := c.columns[key]; ok && now.Sub(ent.at) < c.ttl {
		c.mu.RUnlock()
		return ent.data
	}
	c.mu.RUnlock()

	qctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	ts, err := c.catalog.IntrospectTable(qctx, sessionID, schema, table)
	if err != nil || ts == nil {
		return nil
	}
	c.mu.Lock()
	c.columns[key] = cachedEntry[[]catalog.ColumnDef]{at: now, data: ts.Columns}
	c.mu.Unlock()
	return ts.Columns
}

func (c *Completer) getRoutinesCached(ctx context.Context, sessionID, schema string) []catalog.RoutineInfo {
	key := sessionID + "|" + schema
	now := time.Now()
	c.mu.RLock()
	if ent, ok := c.routines[key]; ok && now.Sub(ent.at) < c.ttl {
		c.mu.RUnlock()
		return ent.data
	}
	c.mu.RUnlock()

	qctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	list, err := c.catalog.ListRoutines(qctx, sessionID, schema)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	c.routines[key] = cachedEntry[[]catalog.RoutineInfo]{at: now, data: list}
	c.mu.Unlock()
	return list
}
