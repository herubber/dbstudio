package query

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/session"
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
	ItemType     CompletionItemKind = "type"
	ItemSnippet  CompletionItemKind = "snippet"
)

// CompletionItem 单条补全候选（适配 CodeMirror 6 富文本卡片、Snippet 占位与版本门控置灰）
type CompletionItem struct {
	Label       string                 `json:"label"`
	InsertText  string                 `json:"insert_text"`
	Kind        CompletionItemKind     `json:"kind"`
	Detail      string                 `json:"detail,omitempty"`
	Doc         string                 `json:"doc,omitempty"`
	SortScore   int                    `json:"sort_score"`
	Snippet     bool                   `json:"snippet,omitempty"`
	Signature   string                 `json:"signature,omitempty"`
	Returns     string                 `json:"returns,omitempty"`
	Category    string                 `json:"category,omitempty"`
	Example     string                 `json:"example,omitempty"`
	Pitfall     string                 `json:"pitfall,omitempty"`
	Deprecated  bool                   `json:"deprecated,omitempty"`
	VersionNote string                 `json:"version_note,omitempty"`
	Params      []dialect.FuncParamDoc `json:"params,omitempty"`
}

// CompletionRequest 补全请求参数
type CompletionRequest struct {
	SessionID string         `json:"session_id"`
	SQL       string         `json:"sql"`
	CursorPos int            `json:"cursor_pos"` // UTF-8 字节偏移
	Schema    string         `json:"schema,omitempty"`
	QuoteMode core.QuoteMode `json:"quote_mode,omitempty"`
	Limit     int            `json:"limit,omitempty"`
}

// CompletionResponse 补全响应结果
type CompletionResponse struct {
	Context   CompletionContext `json:"context"`
	Prefix    string            `json:"prefix"`
	Items     []CompletionItem  `json:"items" nullable:"false"`
	ElapsedMs int64             `json:"elapsed_ms"`
}

// EditorContextSnapshot 前端编辑器初始化时一次性拉取的会话运行时上下文快照
type EditorContextSnapshot struct {
	SessionID          string                     `json:"session_id"`
	Dialect            core.DialectId             `json:"dialect"`
	Database           string                     `json:"database"`
	ServerVersion      string                     `json:"server_version,omitempty"`
	ServerVersionShort string                     `json:"server_version_short,omitempty"`
	Introspected       bool                       `json:"introspected"`
	LiveFunctions      []catalog.LiveFunctionInfo `json:"live_functions" nullable:"false"`
	LiveKeywords       []string                   `json:"live_keywords" nullable:"false"`
	Routines           []catalog.RoutineInfo      `json:"routines" nullable:"false"`
	ForeignKeys        []catalog.ForeignKeyEdge   `json:"foreign_keys" nullable:"false"`
	TablesCount        int                        `json:"tables_count"`
}

type cursorAnalysis struct {
	ctx           CompletionContext
	alias         string
	prefix        string // 用于过滤匹配的纯前缀（不含引导引号）
	replacePrefix string // 用于编辑器替换的前缀（若含未闭合引号如 `"Di` 则一并替换，避免双重引号）
	isJoin        bool   // 紧跟 JOIN 后（外键关联表置顶）
	isOn          bool   // 紧跟 JOIN ... ON 后（自动生成外键连接条件）
	isCall        bool   // 紧跟 CALL / EXEC / EXECUTE 后（存储过程置顶）
	insertTable   string // 处于 INSERT INTO <table> (|) 列清单中
}

type cachedEntry[T any] struct {
	at   time.Time
	data T
}

// Completer 方言感知深度智能补全与编辑器辅助引擎（内置 10min TTL 会话级元数据缓存，DDL/切库精准失效）
type Completer struct {
	sessions *session.Manager
	catalog  *catalog.Service
	ttl      time.Duration

	mu       sync.RWMutex
	tables   map[string]cachedEntry[[]catalog.TableSummary]
	columns  map[string]cachedEntry[[]catalog.ColumnDef]
	routines map[string]cachedEntry[[]catalog.RoutineInfo]
	live     map[string]cachedEntry[catalog.LiveCatalogSnapshot]
	fks      map[string]cachedEntry[[]catalog.ForeignKeyEdge]
}

func NewCompleter(sessions *session.Manager, cat *catalog.Service) *Completer {
	return &Completer{
		sessions: sessions,
		catalog:  cat,
		ttl:      10 * time.Minute,
		tables:   make(map[string]cachedEntry[[]catalog.TableSummary]),
		columns:  make(map[string]cachedEntry[[]catalog.ColumnDef]),
		routines: make(map[string]cachedEntry[[]catalog.RoutineInfo]),
		live:     make(map[string]cachedEntry[catalog.LiveCatalogSnapshot]),
		fks:      make(map[string]cachedEntry[[]catalog.ForeignKeyEdge]),
	}
}

// InvalidateSession 失效指定会话的全部补全与自省缓存（切库、关闭会话或执行 DDL 时调用）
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
	for k := range c.fks {
		if strings.HasPrefix(k, prefix) {
			delete(c.fks, k)
		}
	}
	delete(c.live, sessionID)
	c.mu.Unlock()
}

// GetEditorContext 拉取或刷新当前会话的编辑器活体自省上下文快照（0ms 供前端高亮/签名/Hover/速查抽屉使用）
func (c *Completer) GetEditorContext(ctx context.Context, sessionID, schema string, refresh bool) (EditorContextSnapshot, error) {
	sess, ok := c.sessions.GetSummary(sessionID)
	if !ok {
		return EditorContextSnapshot{}, core.NewError(core.CodeNotFound, "会话不存在: "+sessionID, nil)
	}
	if refresh {
		c.InvalidateSession(sessionID)
	}

	live := c.getLiveCatalogCached(ctx, sessionID)
	routines := c.getRoutinesCached(ctx, sessionID, schema)
	fks := c.getForeignKeysCached(ctx, sessionID, schema)
	tables := c.getTablesCached(ctx, sessionID, schema)

	var shortVer string
	if sess.ServerVersion != "" {
		if v, parsed := dialect.ParseServerVersion(sess.Dialect, sess.ServerVersion); parsed {
			shortVer = v.DisplayShort(sess.Dialect)
		}
	}

	return EditorContextSnapshot{
		SessionID:          sessionID,
		Dialect:            sess.Dialect,
		Database:           sess.Database,
		ServerVersion:      sess.ServerVersion,
		ServerVersionShort: shortVer,
		Introspected:       len(live.Functions) > 0 || len(live.Keywords) > 0,
		LiveFunctions:      nonNilSlice(live.Functions),
		LiveKeywords:       nonNilSlice(live.Keywords),
		Routines:           nonNilSlice(routines),
		ForeignKeys:        nonNilSlice(fks),
		TablesCount:        len(tables),
	}, nil
}

// Complete 执行方言感知深度智能补全（双向作用域 + 版本门控 + 外键 JOIN + 存储过程签名 + 语法模板）
func (c *Completer) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	start := time.Now()
	if req.Limit <= 0 || req.Limit > 200 {
		req.Limit = 80
	}
	quoteMode := req.QuoteMode
	if quoteMode == "" {
		quoteMode = core.QuoteAuto
	}

	sess, ok := c.sessions.GetSummary(req.SessionID)
	if !ok {
		return CompletionResponse{}, core.NewError(core.CodeNotFound, "会话不存在: "+req.SessionID, nil)
	}
	dial := sess.Dialect
	var parsedVer *dialect.DbVersion
	if sess.ServerVersion != "" {
		if v, vok := dialect.ParseServerVersion(dial, sess.ServerVersion); vok {
			parsedVer = &v
		}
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
	prefixSQL := req.SQL[:pos]
	if sp, found := FindStatementAtOffset(dial, req.SQL, pos); found {
		stmtSQL = sp.SQL
		startIdx := sp.Start
		if startIdx < 0 {
			startIdx = 0
		}
		if startIdx > pos {
			startIdx = pos
		}
		prefixSQL = req.SQL[startIdx:pos]
	}

	analysis := analyzeCursorContext(prefixSQL, dial.Family() == core.FamilyMySQLLike)
	scope := ExtractQueryScope(dial, stmtSQL)
	pack := dialect.KnowledgePackFor(dial)
	prefixLower := strings.ToLower(analysis.prefix)

	var items []CompletionItem
	seen := make(map[string]bool)
	addItem := func(it CompletionItem) {
		if prefixLower != "" && !strings.Contains(strings.ToLower(it.Label), prefixLower) {
			return
		}
		// 精确前缀匹配加分（非弃用项生效，确保低版本/弃用项始终沉底）
		if !it.Deprecated && prefixLower != "" && strings.HasPrefix(strings.ToLower(it.Label), prefixLower) {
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
			if col.IsPrimaryKey {
				detail = "PK · " + detail
			}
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

	addVirtualColumns := func(alias string, baseScore int) bool {
		vcols, exists := scope.ResolveVirtualColumns(alias)
		if !exists {
			return false
		}
		for _, col := range vcols {
			addItem(CompletionItem{
				Label:      col,
				InsertText: dialect.QuoteIdent(col, dial, quoteMode),
				Kind:       ItemColumn,
				Detail:     alias + " · CTE/派生列",
				SortScore:  baseScore,
			})
		}
		return true
	}

	addAllScopeColumns := func(baseScore int) {
		for alias, vcols := range scope.VirtualCols {
			for _, col := range vcols {
				addItem(CompletionItem{
					Label:      col,
					InsertText: dialect.QuoteIdent(col, dial, quoteMode),
					Kind:       ItemColumn,
					Detail:     alias + " · CTE/派生列",
					SortScore:  baseScore + 2,
				})
			}
		}
		for _, ref := range scope.Tables {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			label := ref.Table
			if ref.Alias != "" {
				label = ref.Alias + " (" + ref.Table + ")"
			}
			addColumnsOf(sch, ref.Table, label, baseScore)
		}
	}

	addTables := func(schema string, baseScore int, boostFK bool) {
		// 先添加当前语句已定义的 CTE 名称
		for cte := range scope.CTENames {
			addItem(CompletionItem{
				Label:      cte,
				InsertText: dialect.QuoteIdent(cte, dial, quoteMode),
				Kind:       ItemView,
				Detail:     "CTE 公共表表达式",
				SortScore:  baseScore - 4,
			})
		}
		// 若处于 JOIN 上下文，优先把与当前作用域表有外键关系的关联表置顶
		fkRelated := make(map[string]string)
		if boostFK && len(scope.Tables) > 0 {
			fks := c.getForeignKeysCached(ctx, req.SessionID, schema)
			for _, ref := range scope.Tables {
				for _, e := range fks {
					if strings.EqualFold(e.FromTable, ref.Table) {
						fkRelated[strings.ToLower(e.ToTable)] = fmt.Sprintf("FK 关联: %s.%s → %s.%s", e.FromTable, e.FromCol, e.ToTable, e.ToCol)
					} else if strings.EqualFold(e.ToTable, ref.Table) {
						fkRelated[strings.ToLower(e.FromTable)] = fmt.Sprintf("FK 关联: %s.%s → %s.%s", e.FromTable, e.FromCol, e.ToTable, e.ToCol)
					}
				}
			}
		}
		tbls := c.getTablesCached(ctx, req.SessionID, schema)
		for _, t := range tbls {
			kind := ItemTable
			if t.Kind != catalog.KindTable {
				kind = ItemView
			}
			score := baseScore
			detail := string(t.Kind)
			doc := t.Comment
			if fkHint, isFK := fkRelated[strings.ToLower(t.Name)]; isFK {
				score = baseScore - 8
				detail = "FK 关联表 · " + detail
				if doc != "" {
					doc = fkHint + "\n" + doc
				} else {
					doc = fkHint
				}
			}
			addItem(CompletionItem{
				Label:      t.Name,
				InsertText: dialect.QuoteIdent(t.Name, dial, quoteMode),
				Kind:       kind,
				Detail:     detail,
				Doc:        doc,
				SortScore:  score,
			})
		}
	}

	addForeignKeyJoinConditions := func() {
		if len(scope.Tables) < 2 {
			return
		}
		fks := c.getForeignKeysCached(ctx, req.SessionID, req.Schema)
		if len(fks) == 0 {
			return
		}
		// 刚加入 JOIN 的最后一张表与前面任意表的外键配对置顶
		lastRef := scope.Tables[len(scope.Tables)-1]
		lastAlias := lastRef.Alias
		if lastAlias == "" {
			lastAlias = dialect.QuoteIdent(lastRef.Table, dial, quoteMode)
		}
		for _, prev := range scope.Tables[:len(scope.Tables)-1] {
			prevAlias := prev.Alias
			if prevAlias == "" {
				prevAlias = dialect.QuoteIdent(prev.Table, dial, quoteMode)
			}
			for _, e := range fks {
				var expr string
				if strings.EqualFold(e.FromTable, lastRef.Table) && strings.EqualFold(e.ToTable, prev.Table) {
					expr = fmt.Sprintf("%s.%s = %s.%s",
						lastAlias, dialect.QuoteIdent(e.FromCol, dial, quoteMode),
						prevAlias, dialect.QuoteIdent(e.ToCol, dial, quoteMode))
				} else if strings.EqualFold(e.ToTable, lastRef.Table) && strings.EqualFold(e.FromTable, prev.Table) {
					expr = fmt.Sprintf("%s.%s = %s.%s",
						prevAlias, dialect.QuoteIdent(e.FromCol, dial, quoteMode),
						lastAlias, dialect.QuoteIdent(e.ToCol, dial, quoteMode))
				}
				if expr != "" {
					addItem(CompletionItem{
						Label:      expr,
						InsertText: expr,
						Kind:       ItemSnippet,
						Category:   "fk_join",
						Detail:     "外键自动关联条件",
						Doc:        fmt.Sprintf("基于外键约束自动推荐：%s.%s → %s.%s", e.FromTable, e.FromCol, e.ToTable, e.ToCol),
						SortScore:  1,
					})
				}
			}
		}
	}

	addRoutines := func(baseScore int, proceduresOnly bool) {
		for _, rt := range c.getRoutinesCached(ctx, req.SessionID, req.Schema) {
			if rt.Kind == catalog.KindTrigger {
				continue
			}
			if proceduresOnly && rt.Kind != catalog.KindProcedure {
				continue
			}
			insertText, isSnippet := buildRoutineInsertSnippet(dial, quoteMode, rt)
			sig := rt.Signature
			if sig == "" {
				sig = rt.Name + "()"
			}
			var params []dialect.FuncParamDoc
			for _, p := range rt.Params {
				desc := p.Type
				if p.Mode != "" && !strings.EqualFold(p.Mode, "IN") {
					desc = p.Mode + " " + desc
				}
				params = append(params, dialect.FuncParamDoc{Name: p.Name, Desc: strings.TrimSpace(desc)})
			}
			addItem(CompletionItem{
				Label:      rt.Name,
				InsertText: insertText,
				Kind:       ItemRoutine,
				Detail:     sig,
				Doc:        rt.Comment,
				SortScore:  baseScore,
				Snippet:    isSnippet,
				Signature:  sig,
				Returns:    rt.ReturnType,
				Category:   string(rt.Kind),
				Params:     params,
			})
		}
	}

	addFunctionsAndRoutines := func(baseScore int) {
		addRoutines(baseScore-6, false)

		// 离线方言知识包函数（带版本门控、重载参数、中文文档、示例与避坑）
		for _, fn := range pack.Functions {
			compat := dialect.CheckVersionCompat(dial, parsedVer, fn.Since, fn.Deprecated)
			vnote := dialect.FormatVersionNote(dial, compat)
			isDep := compat.Status != dialect.CompatSupported

			sig := fn.Name + "()"
			insertText := fn.Name + "()"
			var returns string
			var params []dialect.FuncParamDoc
			if len(fn.Overloads) > 0 {
				ov := fn.Overloads[0]
				if ov.Signature != "" {
					sig = ov.Signature
				}
				if ov.InsertText != "" {
					insertText = ov.InsertText
				}
				returns = ov.Returns
				params = ov.Params
			}
			score := baseScore
			if isDep {
				score = 200 // 低版本或弃用函数保留但沉底置灰
			}
			addItem(CompletionItem{
				Label:       fn.Name,
				InsertText:  insertText,
				Kind:        ItemFunction,
				Detail:      sig,
				Doc:         fn.Summary,
				SortScore:   score,
				Snippet:     strings.Contains(insertText, "${"),
				Signature:   sig,
				Returns:     returns,
				Category:    fn.Category,
				Example:     fn.Example,
				Pitfall:     fn.Pitfall,
				Deprecated:  isDep,
				VersionNote: vnote,
				Params:      params,
			})
		}

		// 活体自省扩展函数（如 PostGIS / pgcrypto / 当前实例独有函数），自动去重叠加
		live := c.getLiveCatalogCached(ctx, req.SessionID)
		for _, lf := range live.Functions {
			sig := lf.Signature
			if sig == "" {
				sig = lf.Name + "(...)"
			}
			insertText := lf.Name + "()"
			if strings.Contains(sig, "(") && !strings.HasSuffix(sig, "()") {
				insertText = lf.Name + "(${1:arg})"
			}
			addItem(CompletionItem{
				Label:      lf.Name,
				InsertText: insertText,
				Kind:       ItemFunction,
				Detail:     sig,
				Doc:        lf.Description,
				SortScore:  baseScore + 4,
				Snippet:    strings.Contains(insertText, "${"),
				Signature:  sig,
				Returns:    lf.ReturnType,
				Category:   lf.Category,
			})
		}
	}

	addSnippets := func(baseScore int) {
		for _, sn := range pack.Snippets {
			addItem(CompletionItem{
				Label:      sn.Prefix,
				InsertText: sn.InsertText,
				Kind:       ItemSnippet,
				Detail:     sn.Label,
				Doc:        sn.Doc,
				SortScore:  baseScore,
				Snippet:    true,
				Category:   "snippet",
			})
		}
	}

	addKeywords := func(baseScore int) {
		for _, kw := range pack.Keywords {
			addItem(CompletionItem{
				Label:      kw,
				InsertText: kw,
				Kind:       ItemKeyword,
				Detail:     pack.PackKey + " keyword",
				SortScore:  baseScore,
			})
		}
		live := c.getLiveCatalogCached(ctx, req.SessionID)
		for _, kw := range live.Keywords {
			addItem(CompletionItem{
				Label:      kw,
				InsertText: kw,
				Kind:       ItemKeyword,
				Detail:     "instance keyword",
				SortScore:  baseScore + 2,
			})
		}
	}

	// 按上下文优先级组装候选
	switch {
	case analysis.isCall:
		addRoutines(5, true)
		addRoutines(15, false)
		// 同时提供系统存储过程（如 SQL Server sp_* / Oracle DBMS_*）
		live := c.getLiveCatalogCached(ctx, req.SessionID)
		for _, lf := range live.Functions {
			if lf.Category == "procedure" || lf.Category == "system" {
				addItem(CompletionItem{
					Label:      lf.Name,
					InsertText: lf.Name,
					Kind:       ItemRoutine,
					Detail:     lf.Signature,
					Doc:        lf.Description,
					SortScore:  25,
					Category:   lf.Category,
				})
			}
		}

	case analysis.insertTable != "":
		addColumnsOf(req.Schema, analysis.insertTable, analysis.insertTable, 8)
		addKeywords(70)

	case analysis.ctx == CtxColumnOfAlias:
		if addVirtualColumns(analysis.alias, 8) {
			// CTE/派生表别名命中
		} else if ref, found := scope.ResolveTable(analysis.alias); found {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			addColumnsOf(sch, ref.Table, ref.Table, 10)
		} else {
			// 若 alias 不是作用域表别名，可能是 schema.table（如 public.）
			addTables(analysis.alias, 15, false)
		}

	case analysis.ctx == CtxTableRef || analysis.ctx == CtxDDLTarget:
		addTables(req.Schema, 10, analysis.isJoin)
		addKeywords(80)

	case analysis.ctx == CtxFuncArg:
		addAllScopeColumns(10)
		addFunctionsAndRoutines(30)

	case analysis.ctx == CtxColumnExpr:
		if analysis.isOn {
			addForeignKeyJoinConditions()
		}
		addAllScopeColumns(10)
		addFunctionsAndRoutines(38)
		addKeywords(72)

	case analysis.ctx == CtxKeywordOnly:
		addSnippets(12)
		addKeywords(18)

	default: // Fallback
		addAllScopeColumns(10)
		addTables(req.Schema, 30, false)
		addFunctionsAndRoutines(45)
		addSnippets(55)
		addKeywords(72)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Deprecated != items[j].Deprecated {
			return !items[i].Deprecated
		}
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

	respPrefix := analysis.replacePrefix
	if respPrefix == "" {
		respPrefix = analysis.prefix
	}
	return CompletionResponse{
		Context:   analysis.ctx,
		Prefix:    respPrefix,
		Items:     items,
		ElapsedMs: time.Since(start).Milliseconds(),
	}, nil
}

func buildRoutineInsertSnippet(dial core.DialectId, qm core.QuoteMode, rt catalog.RoutineInfo) (string, bool) {
	qName := dialect.QuoteIdent(rt.Name, dial, qm)
	if len(rt.Params) == 0 {
		if dial.Family() == core.FamilyTSQL && rt.Kind == catalog.KindProcedure {
			return qName, false
		}
		return qName + "()", false
	}
	parts := make([]string, 0, len(rt.Params))
	for i, p := range rt.Params {
		pName := p.Name
		if pName == "" {
			pName = fmt.Sprintf("arg%d", i+1)
		}
		parts = append(parts, fmt.Sprintf("${%d:%s}", i+1, pName))
	}
	if dial.Family() == core.FamilyTSQL && rt.Kind == catalog.KindProcedure {
		return qName + " " + strings.Join(parts, ", "), true
	}
	return fmt.Sprintf("%s(%s)", qName, strings.Join(parts, ", ")), true
}

func isUnicodeIdentRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$'
}

// analyzeCursorContext 纯词法判定光标前 7 类补全上下文与细化语义位（JOIN / ON / CALL / INSERT 列）
func analyzeCursorContext(prefixSQL string, hashComment bool) cursorAnalysis {
	end := len(prefixSQL)
	i := end
	for i > 0 {
		r, size := utf8.DecodeLastRuneInString(prefixSQL[:i])
		if !isUnicodeIdentRune(r) {
			break
		}
		i -= size
	}
	currentWord := prefixSQL[i:end]
	replacePrefix := currentWord
	trimEnd := prefixSQL[:i]

	if len(trimEnd) > 0 {
		lastCh := trimEnd[len(trimEnd)-1]
		if lastCh == '"' || lastCh == '`' || lastCh == '[' {
			replacePrefix = trimEnd[len(trimEnd)-1:] + currentWord
			trimEnd = trimEnd[:len(trimEnd)-1]
		}
	}

	mk := func(ctx CompletionContext, alias string) cursorAnalysis {
		return cursorAnalysis{
			ctx:           ctx,
			alias:         alias,
			prefix:        currentWord,
			replacePrefix: replacePrefix,
		}
	}

	toks := lexSQLTokens(trimEnd, hashComment)
	if len(toks) == 0 {
		return mk(CtxKeywordOnly, "")
	}

	last := toks[len(toks)-1]

	// 1. 最高优先级：`alias.` / `schema.` 成员补全
	if last.text == "." && len(toks) >= 2 && toks[len(toks)-2].isWord {
		return mk(CtxColumnOfAlias, toks[len(toks)-2].raw())
	}

	// 2. 存储过程调用：`CALL |` / `EXEC |` / `EXECUTE |`
	if last.isWord {
		u := strings.ToUpper(last.raw())
		if u == "CALL" || u == "EXEC" || u == "EXECUTE" {
			res := mk(CtxFuncArg, "")
			res.isCall = true
			return res
		}
	}

	// 3. `INSERT INTO <table> (|` 列清单位置检测
	if tbl := detectInsertColumnTable(toks); tbl != "" {
		res := mk(CtxColumnExpr, "")
		res.insertTable = tbl
		return res
	}

	// 4. 函数参数上下文：未闭合的 `func(`（跳过 FROM/IN/VALUES/AS 等子句括号）
	if inOpenFuncCall(toks) {
		return mk(CtxFuncArg, "")
	}

	// 5. 反向扫描最近的关键子句词
	for k := len(toks) - 1; k >= 0; k-- {
		if !toks[k].isWord {
			continue
		}
		kw := strings.ToUpper(toks[k].raw())
		switch kw {
		case "FROM", "JOIN", "INTO", "UPDATE", "DESC", "DESCRIBE":
			res := mk(CtxTableRef, "")
			if kw == "JOIN" {
				res.isJoin = true
			}
			return res
		case "TABLE", "VIEW":
			if k > 0 && toks[k-1].isWord {
				prev := strings.ToUpper(toks[k-1].raw())
				if prev == "ALTER" || prev == "DROP" || prev == "TRUNCATE" || prev == "RENAME" {
					return mk(CtxDDLTarget, "")
				}
			}
			return mk(CtxTableRef, "")
		case "ON":
			res := mk(CtxColumnExpr, "")
			res.isOn = true
			return res
		case "SELECT", "WHERE", "SET", "HAVING", "BY", "AND", "OR", "WHEN", "THEN", "ELSE", "CASE", "RETURNING":
			return mk(CtxColumnExpr, "")
		case "CREATE", "ALTER", "DROP", "WITH", "UNION", "EXCEPT", "INTERSECT", "BEGIN", "COMMIT", "ROLLBACK", "EXPLAIN":
			return mk(CtxKeywordOnly, "")
		}
	}

	return mk(CtxFallback, "")
}

func inOpenFuncCall(toks []lexTok) bool {
	depth := 0
	for k := len(toks) - 1; k >= 0; k-- {
		if toks[k].text == ")" {
			depth++
		} else if toks[k].text == "(" {
			if depth == 0 {
				if k > 0 && toks[k-1].isWord {
					prev := strings.ToUpper(toks[k-1].raw())
					switch prev {
					case "IN", "EXISTS", "VALUES", "FROM", "JOIN", "AS", "SELECT", "WHERE", "AND", "OR", "ON", "OVER", "INTO":
						return false
					default:
						// 排除 `INSERT INTO tbl (` 的列清单
						if k >= 2 && toks[k-2].isWord && strings.ToUpper(toks[k-2].raw()) == "INTO" {
							return false
						}
						return true
					}
				}
				return false
			}
			depth--
		}
	}
	return false
}

func detectInsertColumnTable(toks []lexTok) string {
	depth := 0
	for k := len(toks) - 1; k >= 0; k-- {
		if toks[k].text == ")" {
			depth++
		} else if toks[k].text == "(" {
			if depth == 0 {
				// 匹配 `INTO [schema.]table (`
				if k >= 2 && toks[k-1].isWord {
					tbl := toks[k-1].raw()
					p := k - 2
					if p >= 2 && toks[p].text == "." && toks[p-1].isWord {
						p -= 2
					}
					if p >= 0 && toks[p].isWord && strings.ToUpper(toks[p].raw()) == "INTO" {
						return tbl
					}
				}
				return ""
			}
			depth--
		}
	}
	return ""
}

func (c *Completer) getTablesCached(ctx context.Context, sessionID, schema string) []catalog.TableSummary {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.tables[key]
	c.mu.RUnlock()
	if ok && time.Since(ent.at) < c.ttl {
		return ent.data
	}
	data, err := c.catalog.ListTables(ctx, sessionID, schema)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	c.tables[key] = cachedEntry[[]catalog.TableSummary]{at: time.Now(), data: data}
	c.mu.Unlock()
	return data
}

func (c *Completer) getColumnsCached(ctx context.Context, sessionID, schema, table string) []catalog.ColumnDef {
	if table == "" {
		return nil
	}
	key := sessionID + "|" + strings.ToLower(schema) + "|" + strings.ToLower(table)
	c.mu.RLock()
	ent, ok := c.columns[key]
	c.mu.RUnlock()
	if ok && time.Since(ent.at) < c.ttl {
		return ent.data
	}
	ts, err := c.catalog.IntrospectTable(ctx, sessionID, schema, table)
	if err != nil || ts == nil {
		return nil
	}
	c.mu.Lock()
	c.columns[key] = cachedEntry[[]catalog.ColumnDef]{at: time.Now(), data: ts.Columns}
	c.mu.Unlock()
	return ts.Columns
}

func (c *Completer) getRoutinesCached(ctx context.Context, sessionID, schema string) []catalog.RoutineInfo {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.routines[key]
	c.mu.RUnlock()
	if ok && time.Since(ent.at) < c.ttl {
		return ent.data
	}
	data, err := c.catalog.ListRoutines(ctx, sessionID, schema)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	c.routines[key] = cachedEntry[[]catalog.RoutineInfo]{at: time.Now(), data: data}
	c.mu.Unlock()
	return data
}

func (c *Completer) getLiveCatalogCached(ctx context.Context, sessionID string) catalog.LiveCatalogSnapshot {
	c.mu.RLock()
	ent, ok := c.live[sessionID]
	c.mu.RUnlock()
	if ok && time.Since(ent.at) < c.ttl {
		return ent.data
	}
	data, err := c.catalog.IntrospectLiveCatalog(ctx, sessionID)
	if err != nil {
		return catalog.LiveCatalogSnapshot{Functions: []catalog.LiveFunctionInfo{}, Keywords: []string{}}
	}
	c.mu.Lock()
	c.live[sessionID] = cachedEntry[catalog.LiveCatalogSnapshot]{at: time.Now(), data: data}
	c.mu.Unlock()
	return data
}

func (c *Completer) getForeignKeysCached(ctx context.Context, sessionID, schema string) []catalog.ForeignKeyEdge {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.fks[key]
	c.mu.RUnlock()
	if ok && time.Since(ent.at) < c.ttl {
		return ent.data
	}
	data, err := c.catalog.ListForeignKeyEdges(ctx, sessionID, schema)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	c.fks[key] = cachedEntry[[]catalog.ForeignKeyEdge]{at: time.Now(), data: data}
	c.mu.Unlock()
	return data
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
