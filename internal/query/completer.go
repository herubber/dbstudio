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
	Truncated bool              `json:"truncated,omitempty"` // true 表示结果被 Limit 截断，前端继续打字时应重新请求
	ElapsedMs int64             `json:"elapsed_ms"`
}

// EditorContextSnapshot 前端编辑器初始化时一次性拉取的会话运行时上下文快照
type EditorContextSnapshot struct {
	SessionID          string                     `json:"session_id"`
	Dialect            core.DialectId             `json:"dialect"`
	Database           string                     `json:"database"`
	Schema             string                     `json:"schema,omitempty"`
	ServerVersion      string                     `json:"server_version,omitempty"`
	ServerVersionShort string                     `json:"server_version_short,omitempty"`
	Introspected       bool                       `json:"introspected"`
	LiveFunctions      []catalog.LiveFunctionInfo `json:"live_functions" nullable:"false"`
	LiveKeywords       []string                   `json:"live_keywords" nullable:"false"`
	Routines           []catalog.RoutineInfo      `json:"routines" nullable:"false"`
	ForeignKeys        []catalog.ForeignKeyEdge   `json:"foreign_keys" nullable:"false"`
	Schemas            []string                   `json:"schemas" nullable:"false"`
	TablesCount        int                        `json:"tables_count"`
}

type cursorAnalysis struct {
	ctx             CompletionContext
	qualifierSchema string // 三段式 `schema.table.` 中的 schema
	alias           string // `alias.` / `schema.` / `table.` 紧邻限定符
	prefix          string // 用于过滤匹配的纯前缀（不含引导引号）
	replacePrefix   string // 用于编辑器替换的前缀（若含未闭合引号如 `"Di` 则一并替换，避免双重引号）
	isJoin          bool   // 紧跟 JOIN 后（外键关联表置顶）
	isOn            bool   // 紧跟 JOIN ... ON 后（自动生成外键连接条件）
	isCall          bool   // 紧跟 CALL / EXEC / EXECUTE 后（存储过程置顶）
	insertTable     string // 处于 INSERT INTO <table> (|) 列清单中
	afterSelectStar bool   // 处于 `SELECT * |` 或 `SELECT a.* |` 之后（最高优推荐 FROM）
	afterSelectItem bool   // 处于 `SELECT col |` / `SELECT func() |` 之后（置顶 FROM / AS）
	afterTableRef   bool   // 处于 `FROM tbl [alias] |` / `JOIN tbl |` / `UPDATE tbl |` 之后（置顶子句关键字）
	afterJoinTable  bool   // 刚写完 JOIN 表名（未写 ON）：最高优推荐 ON / USING
	afterUpdateTbl  bool   // 刚写完 UPDATE 表名（未写 SET）：最高优推荐 SET
	afterWhereExpr  bool   // 处于 `WHERE a = 1 |` 条件值之后（提权 AND / OR / ORDER BY / GROUP BY / LIMIT）
	expectKeyword   string // 紧跟强配对前置词（如 ORDER/GROUP -> BY，LEFT/INNER -> JOIN，INSERT -> INTO，DELETE -> FROM，IS -> NULL）
}

type cachedEntry[T any] struct {
	at       time.Time
	negative bool
	data     T
}

// inflightCall 用于对相同元数据 key 的并发查库去重（零外部依赖 singleflight）
type inflightCall struct {
	done chan struct{}
	val  any
}

type inflightGroup struct {
	mu    sync.Mutex
	calls map[string]*inflightCall
}

func (g *inflightGroup) do(key string, fn func() any) any {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*inflightCall)
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		<-c.done
		return c.val
	}
	c := &inflightCall{done: make(chan struct{})}
	g.calls[key] = c
	g.mu.Unlock()

	c.val = fn()
	close(c.done)

	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
	return c.val
}

// Completer 方言感知深度智能补全与编辑器辅助引擎（内置 10min TTL 会话级元数据缓存 + 并发去重 + 15s 负缓存，DDL/切库精准失效）
type Completer struct {
	sessions *session.Manager
	catalog  *catalog.Service
	ttl      time.Duration
	negTTL   time.Duration

	mu        sync.RWMutex
	tables    map[string]cachedEntry[[]catalog.TableSummary]
	columns   map[string]cachedEntry[[]catalog.ColumnDef]
	routines  map[string]cachedEntry[[]catalog.RoutineInfo]
	live      map[string]cachedEntry[catalog.LiveCatalogSnapshot]
	fks       map[string]cachedEntry[[]catalog.ForeignKeyEdge]
	schemas   map[string]cachedEntry[[]catalog.SchemaInfo]
	databases map[string]cachedEntry[[]catalog.DatabaseInfo]

	flight inflightGroup
}

func NewCompleter(sessions *session.Manager, cat *catalog.Service) *Completer {
	return &Completer{
		sessions:  sessions,
		catalog:   cat,
		ttl:       10 * time.Minute,
		negTTL:    15 * time.Second,
		tables:    make(map[string]cachedEntry[[]catalog.TableSummary]),
		columns:   make(map[string]cachedEntry[[]catalog.ColumnDef]),
		routines:  make(map[string]cachedEntry[[]catalog.RoutineInfo]),
		live:      make(map[string]cachedEntry[catalog.LiveCatalogSnapshot]),
		fks:       make(map[string]cachedEntry[[]catalog.ForeignKeyEdge]),
		schemas:   make(map[string]cachedEntry[[]catalog.SchemaInfo]),
		databases: make(map[string]cachedEntry[[]catalog.DatabaseInfo]),
	}
}

func (c *Completer) isFresh(at time.Time, negative bool) bool {
	if negative {
		return time.Since(at) < c.negTTL
	}
	return time.Since(at) < c.ttl
}

// InvalidateSession 失效指定会话的全部补全与自省缓存（切库、切模式、关闭会话或执行 DDL 时调用）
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
	delete(c.schemas, sessionID)
	delete(c.databases, sessionID)
	c.mu.Unlock()
}

// GetEditorContext 拉取或刷新当前会话的编辑器活体自省上下文快照（供前端高亮/签名/Hover/速查抽屉使用并预热补全缓存）
func (c *Completer) GetEditorContext(ctx context.Context, sessionID, schema string, refresh bool) (EditorContextSnapshot, error) {
	sess, ok := c.sessions.GetSummary(sessionID)
	if !ok {
		return EditorContextSnapshot{}, core.NewError(core.CodeNotFound, "会话不存在: "+sessionID, nil)
	}
	if strings.TrimSpace(schema) == "" {
		schema = sess.Schema
	}
	if refresh {
		c.InvalidateSession(sessionID)
	}

	live := c.getLiveCatalogCached(ctx, sessionID)
	routines := c.getRoutinesCached(ctx, sessionID, schema)
	fks := c.getForeignKeysCached(ctx, sessionID, schema)
	tables := c.getTablesCached(ctx, sessionID, schema)

	spec := dialect.SpecFor(sess.Dialect)
	schemaNames := []string{}
	if spec.SupportsSchema {
		for _, sc := range c.getSchemasCached(ctx, sessionID) {
			schemaNames = append(schemaNames, sc.Name)
		}
	} else if sess.Dialect != core.DialectSQLite {
		// MySQL/ClickHouse 等库预热跨库列表，后续补全 0 DB IO
		_ = c.getDatabasesCached(ctx, sessionID)
	}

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
		Schema:             schema,
		ServerVersion:      sess.ServerVersion,
		ServerVersionShort: shortVer,
		Introspected:       len(live.Functions) > 0 || len(live.Keywords) > 0,
		LiveFunctions:      nonNilSlice(live.Functions),
		LiveKeywords:       nonNilSlice(live.Keywords),
		Routines:           nonNilSlice(routines),
		ForeignKeys:        nonNilSlice(fks),
		Schemas:            schemaNames,
		TablesCount:        len(tables),
	}, nil
}

// Complete 执行方言感知深度智能补全（双向作用域 + 子句延续 + Schema/跨库 + 版本门控 + 外键 JOIN + 存储过程签名 + 语法模板）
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
	if strings.TrimSpace(req.Schema) == "" {
		req.Schema = sess.Schema
	}
	dial := sess.Dialect
	spec := dialect.SpecFor(dial)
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

	// 定位光标所在语句，避免多语句文件中其他语句的表别名串台；同时正确识别分号后的新语句空白区
	stmtSQL := req.SQL
	prefixSQL := req.SQL[:pos]
	if sp, found := FindStatementAtOffset(dial, req.SQL, pos); found {
		if pos > sp.End && strings.Contains(req.SQL[sp.End:pos], ";") {
			// 光标落在上一条语句分号之后的新语句区域
			afterSemi := strings.LastIndexByte(req.SQL[:pos], ';')
			stmtSQL = ""
			prefixSQL = req.SQL[afterSemi+1 : pos]
		} else {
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

	addPriorityKeyword := func(kw, detail string, score int) {
		addItem(CompletionItem{
			Label:      kw,
			InsertText: kw,
			Kind:       ItemKeyword,
			Detail:     detail,
			SortScore:  score,
		})
	}

	addColumnsOf := func(schema, table, aliasLabel string, baseScore int) int {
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
		return len(cols)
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

	// 将当前作用域内已起别名的表别名与 CTE 名称加入候选项（方便多表查询敲 `u` -> `u.`）
	addScopeAliases := func(baseScore int) {
		for _, ref := range scope.Tables {
			if ref.Alias != "" {
				addItem(CompletionItem{
					Label:      ref.Alias,
					InsertText: dialect.QuoteIdent(ref.Alias, dial, quoteMode),
					Kind:       ItemTable,
					Detail:     "表别名 → " + ref.FullName(),
					SortScore:  baseScore,
				})
			}
		}
		for cte := range scope.CTENames {
			addItem(CompletionItem{
				Label:      cte,
				InsertText: dialect.QuoteIdent(cte, dial, quoteMode),
				Kind:       ItemView,
				Detail:     "CTE 别名",
				SortScore:  baseScore + 1,
			})
		}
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

	addSchemasOrDatabases := func(baseScore int) {
		if spec.SupportsSchema {
			for _, sc := range c.getSchemasCached(ctx, req.SessionID) {
				detail := "模式 (Schema)"
				if sc.Owner != "" {
					detail += " · " + sc.Owner
				}
				addItem(CompletionItem{
					Label:      sc.Name,
					InsertText: dialect.QuoteIdent(sc.Name, dial, quoteMode),
					Kind:       ItemSchema,
					Detail:     detail,
					Doc:        sc.Comment,
					SortScore:  baseScore,
				})
			}
			return
		}
		// MySQL/MariaDB/TiDB/ClickHouse/Doris 等：支持跨库 `db.table` 补全
		if dial != core.DialectSQLite {
			for _, db := range c.getDatabasesCached(ctx, req.SessionID) {
				score := baseScore + 4
				if strings.EqualFold(db.Name, sess.Database) {
					score = baseScore + 10
				}
				addItem(CompletionItem{
					Label:      db.Name,
					InsertText: dialect.QuoteIdent(db.Name, dial, quoteMode),
					Kind:       ItemSchema,
					Detail:     "数据库",
					Doc:        db.Comment,
					SortScore:  score,
				})
			}
		}
	}

	isKnownSchemaOrDB := func(name string) bool {
		if name == "" {
			return false
		}
		if spec.SupportsSchema {
			for _, sc := range c.getSchemasCached(ctx, req.SessionID) {
				if strings.EqualFold(sc.Name, name) {
					return true
				}
			}
			return false
		}
		if dial != core.DialectSQLite {
			for _, db := range c.getDatabasesCached(ctx, req.SessionID) {
				if strings.EqualFold(db.Name, name) {
					return true
				}
			}
		}
		return false
	}

	addTables := func(schema string, baseScore int, boostFK bool) int {
		added := 0
		// 先添加当前语句已定义的 CTE 名称（仅针对无指定跨 schema 场景）
		if schema == "" || strings.EqualFold(schema, req.Schema) {
			for cte := range scope.CTENames {
				addItem(CompletionItem{
					Label:      cte,
					InsertText: dialect.QuoteIdent(cte, dial, quoteMode),
					Kind:       ItemView,
					Detail:     "CTE 公共表表达式",
					SortScore:  baseScore - 4,
				})
				added++
			}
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
			added++
		}
		return added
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
				SortScore:  baseScore + 6,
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
		if analysis.qualifierSchema != "" {
			// 三段式 `schema.table.`：精准列出指定模式下的表列
			addColumnsOf(analysis.qualifierSchema, analysis.alias, analysis.qualifierSchema+"."+analysis.alias, 8)
		} else if addVirtualColumns(analysis.alias, 8) {
			// CTE / 派生表别名命中
		} else if ref, found := scope.ResolveTable(analysis.alias); found {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			addColumnsOf(sch, ref.Table, ref.Table, 10)
		} else if isKnownSchemaOrDB(analysis.alias) {
			// 明确命中已知 Schema 或跨库 Database（如 `public.` / `other_db.`）
			addTables(analysis.alias, 10, false)
		} else {
			// 兜底：先尝试把 alias 当作当前 schema 下的裸表名查列（适配先敲 `SELECT users.|` 再补 FROM）
			colCount := 0
			if c.isKnownTableName(ctx, req.SessionID, req.Schema, analysis.alias) {
				colCount = addColumnsOf(req.Schema, analysis.alias, analysis.alias, 12)
			}
			// 若非当前 schema 表，再尝试按 schema/db 名拉表（受 15s 负缓存保护，不反复打库）
			if colCount == 0 {
				addTables(analysis.alias, 15, false)
			}
		}

	case analysis.expectKeyword != "":
		// 强配对关键字（如 `ORDER |` -> BY、`LEFT |` -> JOIN、`DELETE |` -> FROM、`IS |` -> NULL）
		switch analysis.expectKeyword {
		case "BY":
			addPriorityKeyword("BY", "排序 / 分组子句", 1)
		case "JOIN":
			addPriorityKeyword("JOIN", "关联表子句", 1)
			addPriorityKeyword("OUTER JOIN", "外连接子句", 3)
		case "FROM":
			addPriorityKeyword("FROM", "指定目标表", 1)
		case "INTO":
			addPriorityKeyword("INTO", "插入目标表", 1)
			addPriorityKeyword("IGNORE INTO", "忽略冲突插入", 4)
		case "NULL":
			addPriorityKeyword("NULL", "空值判断", 1)
			addPriorityKeyword("NOT NULL", "非空判断", 2)
			addPriorityKeyword("TRUE", "布尔真", 5)
			addPriorityKeyword("FALSE", "布尔假", 6)
		}
		addKeywords(60)

	case analysis.afterSelectStar:
		// `SELECT * |` 或 `SELECT u.* |`：最高优推荐 FROM，绝不被上百个函数淹没
		addPriorityKeyword("FROM", "指定查询数据源表", 1)
		addPriorityKeyword("INTO", "写入目标表/变量", 8)
		addPriorityKeyword("WHERE", "过滤条件子句", 12)
		addPriorityKeyword("UNION", "合并结果集", 16)
		addPriorityKeyword("UNION ALL", "合并结果集（不去重）", 17)
		addKeywords(65)

	case analysis.afterTableRef:
		// `SELECT * FROM users |` / `JOIN orders o |` / `UPDATE users |`：表名已写完，优先推荐后续子句
		if analysis.afterJoinTable {
			addPriorityKeyword("ON", "JOIN 关联条件", 1)
			addPriorityKeyword("USING", "同名列关联", 3)
		}
		if analysis.afterUpdateTbl {
			addPriorityKeyword("SET", "更新字段赋值", 1)
		}
		addPriorityKeyword("WHERE", "条件过滤子句", 4)
		addPriorityKeyword("LEFT JOIN", "左外连接", 6)
		addPriorityKeyword("INNER JOIN", "内连接", 7)
		addPriorityKeyword("JOIN", "连接表", 8)
		addPriorityKeyword("RIGHT JOIN", "右外连接", 9)
		addPriorityKeyword("FULL JOIN", "全外连接", 10)
		addPriorityKeyword("CROSS JOIN", "交叉连接", 11)
		addPriorityKeyword("GROUP BY", "分组聚合子句", 12)
		addPriorityKeyword("ORDER BY", "排序子句", 13)
		addPriorityKeyword("HAVING", "分组后过滤", 14)
		addPriorityKeyword("LIMIT", "限制返回行数", 15)
		addPriorityKeyword("OFFSET", "跳过前 N 行", 16)
		addPriorityKeyword("AS", "指定表别名", 18)
		addPriorityKeyword("UNION", "合并查询结果", 20)
		addPriorityKeyword("UNION ALL", "合并查询结果（不去重）", 21)
		addKeywords(72)

	case analysis.ctx == CtxTableRef || analysis.ctx == CtxDDLTarget:
		addTables(req.Schema, 10, analysis.isJoin)
		addSchemasOrDatabases(16)
		addKeywords(80)

	case analysis.ctx == CtxFuncArg:
		addScopeAliases(8)
		addAllScopeColumns(10)
		addFunctionsAndRoutines(30)
		addKeywords(72)

	case analysis.ctx == CtxColumnExpr:
		if analysis.isOn {
			addForeignKeyJoinConditions()
		}
		if analysis.afterSelectItem {
			// `SELECT id |` / `SELECT COUNT(*) |`：优先给 FROM 与 AS，同时保留列/函数以支持继续写表达式
			addPriorityKeyword("FROM", "指定查询数据源表", 1)
			addPriorityKeyword("AS", "指定列别名", 2)
			addPriorityKeyword("OVER", "窗口函数定义", 6)
			addPriorityKeyword("WHEN", "CASE 分支", 12)
			addPriorityKeyword("END", "结束 CASE", 13)
			addScopeAliases(18)
			addAllScopeColumns(22)
			addFunctionsAndRoutines(48)
			addKeywords(76)
		} else if analysis.afterWhereExpr {
			// `WHERE a = 1 |`：优先推荐逻辑连接与后续子句，同时保留列和函数
			addPriorityKeyword("AND", "逻辑与条件", 4)
			addPriorityKeyword("OR", "逻辑或条件", 5)
			addPriorityKeyword("ORDER BY", "排序子句", 7)
			addPriorityKeyword("GROUP BY", "分组聚合子句", 8)
			addPriorityKeyword("HAVING", "分组后过滤", 9)
			addPriorityKeyword("LIMIT", "限制返回行数", 10)
			addPriorityKeyword("OFFSET", "分页偏移", 11)
			addPriorityKeyword("UNION", "合并查询结果", 12)
			addScopeAliases(16)
			addAllScopeColumns(18)
			addFunctionsAndRoutines(45)
			addKeywords(75)
		} else {
			addScopeAliases(8)
			addAllScopeColumns(10)
			// 在列/条件表达式起始位置保留高频关键字，避免被大量函数挤出前 80 条
			addPriorityKeyword("DISTINCT", "去重查询", 24)
			addPriorityKeyword("CASE", "条件分支表达式", 25)
			addPriorityKeyword("NOT", "逻辑取反", 26)
			addPriorityKeyword("EXISTS", "存在性子查询", 27)
			addPriorityKeyword("NULL", "空值字面量", 28)
			addPriorityKeyword("TRUE", "布尔真", 29)
			addPriorityKeyword("FALSE", "布尔假", 30)
			addFunctionsAndRoutines(38)
			addKeywords(72)
		}

	case analysis.ctx == CtxKeywordOnly:
		addPriorityKeyword("SELECT", "查询语句", 5)
		addPriorityKeyword("WITH", "CTE 公共表表达式", 7)
		addPriorityKeyword("INSERT INTO", "插入数据", 8)
		addPriorityKeyword("UPDATE", "更新数据", 9)
		addPriorityKeyword("DELETE FROM", "删除数据", 10)
		addSnippets(12)
		addKeywords(18)

	default: // Fallback
		addScopeAliases(9)
		addAllScopeColumns(10)
		addTables(req.Schema, 26, false)
		addSchemasOrDatabases(32)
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
	truncated := false
	if len(items) > req.Limit {
		items = items[:req.Limit]
		truncated = true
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
		Truncated: truncated,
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

// analyzeCursorContext 纯词法判定光标前 7 类补全上下文与细化语义位（含 SELECT * FROM / 子句延续 / 三段式 schema.table. / JOIN ON / CALL / INSERT 列）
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

	hasTrailingWS := len(trimEnd) > 0 && isASCIIWS(trimEnd[len(trimEnd)-1])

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

	// 1. 最高优先级：`schema.table.` / `alias.` / `schema.` 成员补全
	if last.text == "." && len(toks) >= 2 && toks[len(toks)-2].isWord {
		res := mk(CtxColumnOfAlias, toks[len(toks)-2].raw())
		if len(toks) >= 4 && toks[len(toks)-3].text == "." && toks[len(toks)-4].isWord {
			res.qualifierSchema = toks[len(toks)-4].raw()
		}
		return res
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

	// 5. 强配对双词关键字检测（如 `ORDER |` -> BY、`LEFT |` -> JOIN、`DELETE |` -> FROM、`INSERT |` -> INTO、`IS |` -> NULL）
	if last.isWord && (hasTrailingWS || currentWord != "") {
		switch strings.ToUpper(last.raw()) {
		case "ORDER", "GROUP", "PARTITION":
			res := mk(CtxKeywordOnly, "")
			res.expectKeyword = "BY"
			return res
		case "LEFT", "RIGHT", "INNER", "FULL", "CROSS", "OUTER", "NATURAL":
			res := mk(CtxKeywordOnly, "")
			res.expectKeyword = "JOIN"
			return res
		case "DELETE":
			res := mk(CtxKeywordOnly, "")
			res.expectKeyword = "FROM"
			return res
		case "INSERT":
			res := mk(CtxKeywordOnly, "")
			res.expectKeyword = "INTO"
			return res
		case "IS":
			res := mk(CtxKeywordOnly, "")
			res.expectKeyword = "NULL"
			return res
		}
	}

	// 6. 反向扫描最近的关键子句词（仅在同括号层级或外层有效）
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
			// 检测表名是否已经输入完毕（例如 `SELECT * FROM users |`、`SELECT * FROM users w|`、`JOIN orders o |`）
			if (kw == "FROM" || kw == "JOIN" || kw == "UPDATE") && (hasTrailingWS || currentWord != "") {
				tail := toks[k+1:]
				if hasCompletedTableRef(tail) {
					res.afterTableRef = true
					if kw == "JOIN" {
						res.afterJoinTable = true
					} else if kw == "UPDATE" {
						res.afterUpdateTbl = true
					}
				}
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
			if (hasTrailingWS || currentWord != "") && hasCompletedWherePredicate(toks[k+1:]) {
				res.afterWhereExpr = true
			}
			return res
		case "SELECT":
			res := mk(CtxColumnExpr, "")
			if hasTrailingWS || currentWord != "" {
				tail := toks[k+1:]
				if isSelectStarEnd(toks, k) {
					res.afterSelectStar = true
				} else if isSelectItemEnd(tail) {
					res.afterSelectItem = true
				}
			}
			return res
		case "WHERE", "HAVING":
			res := mk(CtxColumnExpr, "")
			if (hasTrailingWS || currentWord != "") && hasCompletedWherePredicate(toks[k+1:]) {
				res.afterWhereExpr = true
			}
			return res
		case "SET", "BY", "AND", "OR", "WHEN", "THEN", "ELSE", "CASE", "RETURNING":
			res := mk(CtxColumnExpr, "")
			if (kw == "AND" || kw == "OR") && (hasTrailingWS || currentWord != "") && hasCompletedWherePredicate(toks[k+1:]) {
				res.afterWhereExpr = true
			}
			return res
		case "CREATE", "ALTER", "DROP", "WITH", "UNION", "EXCEPT", "INTERSECT", "BEGIN", "COMMIT", "ROLLBACK", "EXPLAIN":
			return mk(CtxKeywordOnly, "")
		}
	}

	return mk(CtxFallback, "")
}

// isSelectStarEnd 判定 `SELECT ... *` 或 `SELECT ... alias.*` 是否处于通配符末尾（排除 `SELECT a *` 算术乘号）
func isSelectStarEnd(toks []lexTok, selectIdx int) bool {
	if len(toks)-1 <= selectIdx {
		return false
	}
	lastIdx := len(toks) - 1
	if toks[lastIdx].text != "*" {
		return false
	}
	prev := toks[lastIdx-1]
	if prev.text == "," || prev.text == "." {
		return true
	}
	if prev.isWord {
		u := strings.ToUpper(prev.raw())
		return u == "SELECT" || u == "DISTINCT" || u == "ALL" || u == "TOP"
	}
	return false
}

// isSelectItemEnd 判定 SELECT 后是否刚结束了一个投影项（例如 `SELECT id |` 或 `SELECT COUNT(*) |`），而不是逗号或运算符后
func isSelectItemEnd(tail []lexTok) bool {
	if len(tail) == 0 {
		return false
	}
	last := tail[len(tail)-1]
	if last.text == ")" {
		return true
	}
	if !last.isWord {
		return false
	}
	u := strings.ToUpper(last.raw())
	switch u {
	case "DISTINCT", "ALL", "AS", "TOP", "CASE", "WHEN", "THEN", "ELSE", "AND", "OR", "NOT",
		"IN", "IS", "LIKE", "ILIKE", "BETWEEN", "OVER", "BY", "CAST", "INTERVAL":
		return false
	}
	// 排除 MSSQL `SELECT TOP 10 |` 中刚写完行数还未写投影列的情况
	if len(tail) >= 2 && tail[len(tail)-2].isWord && strings.EqualFold(tail[len(tail)-2].raw(), "TOP") {
		return false
	}
	return true
}

// hasCompletedTableRef 判定 FROM/JOIN/UPDATE 后是否已写完至少一张完整表引用（末尾不能是逗号、点号或修饰词）
func hasCompletedTableRef(tail []lexTok) bool {
	if len(tail) == 0 {
		return false
	}
	last := tail[len(tail)-1]
	if last.text == "," || last.text == "." || last.text == "(" {
		return false
	}
	if last.text == ")" {
		return true
	}
	if !last.isWord {
		return false
	}
	u := strings.ToUpper(last.raw())
	switch u {
	case "ONLY", "LATERAL", "AS", "INNER", "LEFT", "RIGHT", "FULL", "CROSS", "OUTER", "NATURAL":
		return false
	}
	return true
}

// hasCompletedWherePredicate 判定 WHERE/HAVING/ON/AND/OR 之后是否已形成至少一个完整条件（如 `id = 1` / `name IS NOT NULL`）
func hasCompletedWherePredicate(tail []lexTok) bool {
	if len(tail) < 2 {
		return false
	}
	last := tail[len(tail)-1]
	// 末尾是运算符或左括号时，显然还在等待右值
	switch last.text {
	case "=", "<", ">", "!", "+", "-", "*", "/", "|", "(", ",", ".":
		return false
	}
	if last.isWord {
		u := strings.ToUpper(last.raw())
		switch u {
		case "AND", "OR", "NOT", "IN", "IS", "LIKE", "ILIKE", "BETWEEN", "EXISTS", "CASE", "WHEN", "THEN", "ELSE":
			return false
		}
	}
	for _, t := range tail[:len(tail)-1] {
		if t.text == "=" || t.text == "<" || t.text == ">" {
			return true
		}
		if t.isWord {
			u := strings.ToUpper(t.raw())
			if u == "IN" || u == "IS" || u == "LIKE" || u == "ILIKE" || u == "BETWEEN" || u == "EXISTS" {
				return true
			}
		}
	}
	return false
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

func (c *Completer) isKnownTableName(ctx context.Context, sessionID, schema, name string) bool {
	if name == "" {
		return false
	}
	tbls := c.getTablesCached(ctx, sessionID, schema)
	for _, t := range tbls {
		if strings.EqualFold(t.Name, name) {
			return true
		}
	}
	return false
}

func (c *Completer) getSchemasCached(ctx context.Context, sessionID string) []catalog.SchemaInfo {
	c.mu.RLock()
	ent, ok := c.schemas[sessionID]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("schemas|"+sessionID, func() any {
		data, err := c.catalog.ListSchemas(ctx, sessionID)
		c.mu.Lock()
		if err != nil {
			c.schemas[sessionID] = cachedEntry[[]catalog.SchemaInfo]{at: time.Now(), negative: true}
			c.mu.Unlock()
			return []catalog.SchemaInfo(nil)
		}
		c.schemas[sessionID] = cachedEntry[[]catalog.SchemaInfo]{at: time.Now(), data: data}
		c.mu.Unlock()
		return data
	})
	if list, ok := res.([]catalog.SchemaInfo); ok {
		return list
	}
	return nil
}

func (c *Completer) getDatabasesCached(ctx context.Context, sessionID string) []catalog.DatabaseInfo {
	c.mu.RLock()
	ent, ok := c.databases[sessionID]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("dbs|"+sessionID, func() any {
		data, err := c.catalog.ListDatabases(ctx, sessionID)
		c.mu.Lock()
		if err != nil {
			c.databases[sessionID] = cachedEntry[[]catalog.DatabaseInfo]{at: time.Now(), negative: true}
			c.mu.Unlock()
			return []catalog.DatabaseInfo(nil)
		}
		c.databases[sessionID] = cachedEntry[[]catalog.DatabaseInfo]{at: time.Now(), data: data}
		c.mu.Unlock()
		return data
	})
	if list, ok := res.([]catalog.DatabaseInfo); ok {
		return list
	}
	return nil
}

func (c *Completer) getTablesCached(ctx context.Context, sessionID, schema string) []catalog.TableSummary {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.tables[key]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("tables|"+key, func() any {
		data, err := c.catalog.ListTables(ctx, sessionID, schema)
		c.mu.Lock()
		if err != nil {
			c.tables[key] = cachedEntry[[]catalog.TableSummary]{at: time.Now(), negative: true}
			c.mu.Unlock()
			return []catalog.TableSummary(nil)
		}
		c.tables[key] = cachedEntry[[]catalog.TableSummary]{at: time.Now(), negative: len(data) == 0 && schema != "", data: data}
		c.mu.Unlock()
		return data
	})
	if list, ok := res.([]catalog.TableSummary); ok {
		return list
	}
	return nil
}

func (c *Completer) getColumnsCached(ctx context.Context, sessionID, schema, table string) []catalog.ColumnDef {
	if table == "" {
		return nil
	}
	key := sessionID + "|" + strings.ToLower(schema) + "|" + strings.ToLower(table)
	c.mu.RLock()
	ent, ok := c.columns[key]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("cols|"+key, func() any {
		ts, err := c.catalog.IntrospectTable(ctx, sessionID, schema, table)
		c.mu.Lock()
		if err != nil || ts == nil {
			// 短 TTL 负缓存，避免用户打半截表名时每敲一个字都穿透查库
			c.columns[key] = cachedEntry[[]catalog.ColumnDef]{at: time.Now(), negative: true}
			c.mu.Unlock()
			return []catalog.ColumnDef(nil)
		}
		c.columns[key] = cachedEntry[[]catalog.ColumnDef]{at: time.Now(), data: ts.Columns}
		c.mu.Unlock()
		return ts.Columns
	})
	if list, ok := res.([]catalog.ColumnDef); ok {
		return list
	}
	return nil
}

func (c *Completer) getRoutinesCached(ctx context.Context, sessionID, schema string) []catalog.RoutineInfo {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.routines[key]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("routines|"+key, func() any {
		data, err := c.catalog.ListRoutines(ctx, sessionID, schema)
		c.mu.Lock()
		if err != nil {
			c.routines[key] = cachedEntry[[]catalog.RoutineInfo]{at: time.Now(), negative: true}
			c.mu.Unlock()
			return []catalog.RoutineInfo(nil)
		}
		c.routines[key] = cachedEntry[[]catalog.RoutineInfo]{at: time.Now(), data: data}
		c.mu.Unlock()
		return data
	})
	if list, ok := res.([]catalog.RoutineInfo); ok {
		return list
	}
	return nil
}

func (c *Completer) getLiveCatalogCached(ctx context.Context, sessionID string) catalog.LiveCatalogSnapshot {
	c.mu.RLock()
	ent, ok := c.live[sessionID]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("live|"+sessionID, func() any {
		data, err := c.catalog.IntrospectLiveCatalog(ctx, sessionID)
		c.mu.Lock()
		if err != nil {
			empty := catalog.LiveCatalogSnapshot{Functions: []catalog.LiveFunctionInfo{}, Keywords: []string{}}
			c.live[sessionID] = cachedEntry[catalog.LiveCatalogSnapshot]{at: time.Now(), negative: true, data: empty}
			c.mu.Unlock()
			return empty
		}
		c.live[sessionID] = cachedEntry[catalog.LiveCatalogSnapshot]{at: time.Now(), data: data}
		c.mu.Unlock()
		return data
	})
	if snap, ok := res.(catalog.LiveCatalogSnapshot); ok {
		return snap
	}
	return catalog.LiveCatalogSnapshot{Functions: []catalog.LiveFunctionInfo{}, Keywords: []string{}}
}

func (c *Completer) getForeignKeysCached(ctx context.Context, sessionID, schema string) []catalog.ForeignKeyEdge {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.fks[key]
	c.mu.RUnlock()
	if ok && c.isFresh(ent.at, ent.negative) {
		return ent.data
	}
	res := c.flight.do("fks|"+key, func() any {
		data, err := c.catalog.ListForeignKeyEdges(ctx, sessionID, schema)
		c.mu.Lock()
		if err != nil {
			c.fks[key] = cachedEntry[[]catalog.ForeignKeyEdge]{at: time.Now(), negative: true}
			c.mu.Unlock()
			return []catalog.ForeignKeyEdge(nil)
		}
		c.fks[key] = cachedEntry[[]catalog.ForeignKeyEdge]{at: time.Now(), data: data}
		c.mu.Unlock()
		return data
	})
	if list, ok := res.([]catalog.ForeignKeyEdge); ok {
		return list
	}
	return nil
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
