package query

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

// HoverRequest 编辑器悬停文档请求
type HoverRequest struct {
	SessionID string `json:"session_id"`
	SQL       string `json:"sql"`
	CursorPos int    `json:"cursor_pos"` // UTF-8 字节偏移
	Schema    string `json:"schema,omitempty"`
}

// HoverResponse 编辑器悬停结构化富文本卡片响应
type HoverResponse struct {
	Found       bool                   `json:"found"`
	Kind        string                 `json:"kind,omitempty"` // column | table | view | routine | function | keyword | cte
	Title       string                 `json:"title,omitempty"`
	Subtitle    string                 `json:"subtitle,omitempty"`
	Summary     string                 `json:"summary,omitempty"`
	Signature   string                 `json:"signature,omitempty"`
	Returns     string                 `json:"returns,omitempty"`
	Example     string                 `json:"example,omitempty"`
	Pitfall     string                 `json:"pitfall,omitempty"`
	VersionNote string                 `json:"version_note,omitempty"`
	Deprecated  bool                   `json:"deprecated,omitempty"`
	Badges      []string               `json:"badges,omitempty"`
	Params      []dialect.FuncParamDoc `json:"params,omitempty"`
	Details     []string               `json:"details,omitempty"`
}

// DiagnosticSeverity 静态诊断严重级别
type DiagnosticSeverity string

const (
	DiagError   DiagnosticSeverity = "error"
	DiagWarning DiagnosticSeverity = "warning"
	DiagInfo    DiagnosticSeverity = "info"
	DiagHint    DiagnosticSeverity = "hint"
)

// DiagnosticItem 单条静态诊断项（按 UTF-8 字节区间定位）
type DiagnosticItem struct {
	From     int                `json:"from"` // UTF-8 字节起始偏移
	To       int                `json:"to"`   // UTF-8 字节结束偏移
	Severity DiagnosticSeverity `json:"severity" enum:"error,warning,info,hint"`
	Code     string             `json:"code"` // UNCLOSED_QUOTE | UNCLOSED_PAREN | DANGEROUS_DML | VERSION_INCOMPAT | DEPRECATED_FUNC | UNKNOWN_TABLE | UNKNOWN_COLUMN | EXPAND_STAR
	Message  string             `json:"message"`
}

// DiagnoseRequest 轻量静态诊断请求
type DiagnoseRequest struct {
	SessionID string `json:"session_id"`
	SQL       string `json:"sql"`
	Schema    string `json:"schema,omitempty"`
}

// DiagnoseResponse 轻量静态诊断响应
type DiagnoseResponse struct {
	Diagnostics []DiagnosticItem `json:"diagnostics" nullable:"false"`
}

// ExpandStarRequest 一键展开 `SELECT *` / `alias.*` 请求
type ExpandStarRequest struct {
	SessionID string         `json:"session_id"`
	SQL       string         `json:"sql"`
	CursorPos int            `json:"cursor_pos"` // UTF-8 字节偏移
	Schema    string         `json:"schema,omitempty"`
	QuoteMode core.QuoteMode `json:"quote_mode,omitempty"`
}

// ExpandStarResponse 一键展开列清单响应（返回精确字节替换区间）
type ExpandStarResponse struct {
	Expanded    bool   `json:"expanded"`
	ReplaceFrom int    `json:"replace_from"`
	ReplaceTo   int    `json:"replace_to"`
	Replacement string `json:"replacement"`
	ColumnCount int    `json:"column_count"`
	Message     string `json:"message,omitempty"`
}

// Hover 解析光标所在符号（表/视图/别名/列/外键/存储过程/CTE/内置及扩展函数）并返回结构化悬停卡片
func (c *Completer) Hover(ctx context.Context, req HoverRequest) (HoverResponse, error) {
	sess, ok := c.sessions.GetSummary(req.SessionID)
	if !ok {
		return HoverResponse{}, core.NewError(core.CodeNotFound, "会话不存在: "+req.SessionID, nil)
	}
	if strings.TrimSpace(req.Schema) == "" {
		req.Schema = sess.Schema
	}
	dial := sess.Dialect

	pos := clampBytePos(req.SQL, req.CursorPos)
	qual, word := extractWordAndQualifierAt(req.SQL, pos)
	if word == "" {
		return HoverResponse{Found: false}, nil
	}

	stmtSQL := req.SQL
	if sp, found := FindStatementAtOffset(dial, req.SQL, pos); found {
		stmtSQL = sp.SQL
	}
	scope := ExtractQueryScope(dial, stmtSQL)
	fks := c.getForeignKeysCached(ctx, req.SessionID, req.Schema)

	// 1. 限定名 `alias.col` 或 `schema.table`
	if qual != "" {
		if vcols, ok := scope.ResolveVirtualColumns(qual); ok {
			for _, vc := range vcols {
				if strings.EqualFold(vc, word) {
					return HoverResponse{
						Found:    true,
						Kind:     "cte",
						Title:    qual + "." + vc,
						Subtitle: "CTE / 派生子查询虚拟列",
						Summary:  fmt.Sprintf("来自当前语句内定义的公共表表达式或派生子查询 `%s`。", qual),
					}, nil
				}
			}
		}
		if ref, found := scope.ResolveTable(qual); found {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			if resp, hit := c.hoverColumn(ctx, req.SessionID, sch, ref.Table, word, fks); hit {
				return resp, nil
			}
		}
		// 可能是 `schema.table`
		if resp, hit := c.hoverTable(ctx, req.SessionID, qual, word); hit {
			return resp, nil
		}
	}

	// 2. 作用域内表别名本身（如鼠标悬停在 `u` 上展示实际表 `users` 的结构摘要）
	if ref, found := scope.ResolveTable(word); found {
		sch := ref.Schema
		if sch == "" {
			sch = req.Schema
		}
		if resp, hit := c.hoverTable(ctx, req.SessionID, sch, ref.Table); hit {
			if ref.Alias != "" && strings.EqualFold(ref.Alias, word) {
				resp.Subtitle = fmt.Sprintf("表别名 %s → %s", ref.Alias, ref.FullName())
			}
			return resp, nil
		}
	}

	// 3. CTE 名称本身
	if vcols, ok := scope.ResolveVirtualColumns(word); ok {
		return HoverResponse{
			Found:    true,
			Kind:     "cte",
			Title:    word,
			Subtitle: fmt.Sprintf("CTE 公共表表达式（%d 列）", len(vcols)),
			Details:  []string{"输出列: " + strings.Join(vcols, ", ")},
		}, nil
	}

	// 4. 作用域内的裸列名
	for _, ref := range scope.Tables {
		sch := ref.Schema
		if sch == "" {
			sch = req.Schema
		}
		if resp, hit := c.hoverColumn(ctx, req.SessionID, sch, ref.Table, word, fks); hit {
			return resp, nil
		}
	}

	// 5. 当前库表或视图
	if resp, hit := c.hoverTable(ctx, req.SessionID, req.Schema, word); hit {
		return resp, nil
	}

	// 6. 当前库存储过程 / 自定义函数
	for _, rt := range c.getRoutinesCached(ctx, req.SessionID, req.Schema) {
		if strings.EqualFold(rt.Name, word) {
			var params []dialect.FuncParamDoc
			for _, p := range rt.Params {
				desc := strings.TrimSpace(p.Mode + " " + p.Type)
				params = append(params, dialect.FuncParamDoc{Name: p.Name, Desc: desc})
			}
			sig := rt.Signature
			if sig == "" {
				sig = rt.Name + "()"
			}
			return HoverResponse{
				Found:     true,
				Kind:      "routine",
				Title:     rt.Name,
				Subtitle:  fmt.Sprintf("用户%s · %s", routineKindLabel(rt.Kind), rt.Schema),
				Signature: sig,
				Returns:   rt.ReturnType,
				Summary:   rt.Comment,
				Params:    params,
			}, nil
		}
	}

	// 7. 内置方言函数文档（带当前版本兼容性评估、示例与避坑提示）
	if fn := dialect.FindFunctionDoc(dial, word); fn != nil {
		var parsedVer *dialect.DbVersion
		if sess.ServerVersion != "" {
			if v, ok := dialect.ParseServerVersion(dial, sess.ServerVersion); ok {
				parsedVer = &v
			}
		}
		compat := dialect.CheckVersionCompat(dial, parsedVer, fn.Since, fn.Deprecated)
		vnote := dialect.FormatVersionNote(dial, compat)
		var sig, ret string
		var params []dialect.FuncParamDoc
		if len(fn.Overloads) > 0 {
			sig = fn.Overloads[0].Signature
			ret = fn.Overloads[0].Returns
			params = fn.Overloads[0].Params
		}
		var badges []string
		if fn.Category != "" {
			badges = append(badges, fn.Category)
		}
		if fn.Since != "" {
			badges = append(badges, dialect.DialectShortName(dial)+" "+fn.Since+"+")
		}
		return HoverResponse{
			Found:       true,
			Kind:        "function",
			Title:       fn.Name,
			Subtitle:    dialect.DialectShortName(dial) + " 内置函数",
			Summary:     fn.Summary,
			Signature:   sig,
			Returns:     ret,
			Example:     fn.Example,
			Pitfall:     fn.Pitfall,
			VersionNote: vnote,
			Deprecated:  compat.Status != dialect.CompatSupported,
			Badges:      badges,
			Params:      params,
		}, nil
	}

	// 8. 活体自省扩展函数
	live := c.getLiveCatalogCached(ctx, req.SessionID)
	for _, lf := range live.Functions {
		if strings.EqualFold(lf.Name, word) {
			return HoverResponse{
				Found:     true,
				Kind:      "function",
				Title:     lf.Name,
				Subtitle:  "活体自省函数" + suffixIfNonEmpty(" · ", lf.Schema),
				Signature: lf.Signature,
				Returns:   lf.ReturnType,
				Summary:   lf.Description,
			}, nil
		}
	}

	return HoverResponse{Found: false}, nil
}

func (c *Completer) hoverColumn(ctx context.Context, sessionID, schema, table, colName string, fks []catalog.ForeignKeyEdge) (HoverResponse, bool) {
	cols := c.getColumnsCached(ctx, sessionID, schema, table)
	for _, col := range cols {
		if !strings.EqualFold(col.Name, colName) {
			continue
		}
		var badges []string
		if col.IsPrimaryKey {
			badges = append(badges, "PRIMARY KEY")
		}
		if col.AutoIncrement {
			badges = append(badges, "AUTO_INCREMENT")
		}
		if !col.Nullable {
			badges = append(badges, "NOT NULL")
		} else {
			badges = append(badges, "NULLABLE")
		}
		var details []string
		if col.DefaultExpr != nil && *col.DefaultExpr != "" {
			details = append(details, "默认值: "+*col.DefaultExpr)
		}
		for _, e := range fks {
			if strings.EqualFold(e.FromTable, table) && strings.EqualFold(e.FromCol, col.Name) {
				details = append(details, fmt.Sprintf("外键引用: → %s.%s", e.ToTable, e.ToCol))
				badges = append(badges, "FK")
			}
		}
		return HoverResponse{
			Found:    true,
			Kind:     "column",
			Title:    table + "." + col.Name,
			Subtitle: col.DataType,
			Summary:  col.Comment,
			Badges:   badges,
			Details:  details,
		}, true
	}
	return HoverResponse{}, false
}

func (c *Completer) hoverTable(ctx context.Context, sessionID, schema, tableName string) (HoverResponse, bool) {
	tbls := c.getTablesCached(ctx, sessionID, schema)
	var matched *catalog.TableSummary
	for i := range tbls {
		if strings.EqualFold(tbls[i].Name, tableName) {
			matched = &tbls[i]
			break
		}
	}
	if matched == nil {
		return HoverResponse{}, false
	}
	cols := c.getColumnsCached(ctx, sessionID, schema, matched.Name)
	var badges []string
	badges = append(badges, strings.ToUpper(string(matched.Kind)))
	if matched.Engine != "" {
		badges = append(badges, matched.Engine)
	}
	if matched.EstimatedRows != nil {
		badges = append(badges, fmt.Sprintf("~%d 行", *matched.EstimatedRows))
	}
	var details []string
	maxPreview := 10
	if len(cols) < maxPreview {
		maxPreview = len(cols)
	}
	for i := 0; i < maxPreview; i++ {
		col := cols[i]
		pkMark := ""
		if col.IsPrimaryKey {
			pkMark = " [PK]"
		}
		line := fmt.Sprintf("%s: %s%s", col.Name, col.DataType, pkMark)
		if col.Comment != "" {
			line += " — " + col.Comment
		}
		details = append(details, line)
	}
	if len(cols) > maxPreview {
		details = append(details, fmt.Sprintf("... 共 %d 列", len(cols)))
	}
	kind := "table"
	if matched.Kind != catalog.KindTable {
		kind = "view"
	}
	return HoverResponse{
		Found:    true,
		Kind:     kind,
		Title:    matched.Name,
		Subtitle: fmt.Sprintf("%s（%d 列）", matched.Kind, len(cols)),
		Summary:  matched.Comment,
		Badges:   badges,
		Details:  details,
	}, true
}

// Diagnose 执行轻量、跨 47 方言极低误报的 SQL 静态诊断
func (c *Completer) Diagnose(ctx context.Context, req DiagnoseRequest) (DiagnoseResponse, error) {
	sess, ok := c.sessions.GetSummary(req.SessionID)
	if !ok {
		return DiagnoseResponse{}, core.NewError(core.CodeNotFound, "会话不存在: "+req.SessionID, nil)
	}
	if strings.TrimSpace(req.Schema) == "" {
		req.Schema = sess.Schema
	}
	// 读取已缓存的表集合（仅利用缓存，避免诊断接口在敲字时阻塞查询数据库）
	knownTables := c.snapshotKnownTableSet(req.SessionID, req.Schema)
	return DiagnoseResponse{
		Diagnostics: DiagnoseSQL(sess.Dialect, sess.ServerVersion, req.SQL, knownTables),
	}, nil
}

// DiagnoseSQL 无状态纯函数 SQL 静态词法与方言版本诊断（同时支持前端会话实时校验与 MCP 离线/在线诊断）
func DiagnoseSQL(dial core.DialectId, serverVersion, sqlText string, knownTables map[string]bool) []DiagnosticItem {
	if dial == "" {
		dial = core.DialectPostgres
	}
	hashComment := dial.Family() == core.FamilyMySQLLike

	var parsedVer *dialect.DbVersion
	if strings.TrimSpace(serverVersion) != "" {
		if v, vok := dialect.ParseServerVersion(dial, serverVersion); vok {
			parsedVer = &v
		}
	}

	diags := []DiagnosticItem{}
	if strings.TrimSpace(sqlText) == "" {
		return diags
	}

	// 1. 全局未闭合引号与未闭合圆括号检查（零误报）
	allToks, unclosedPos, unclosedCh := lexSQLTokensWithOffsets(sqlText, hashComment)
	if unclosedPos >= 0 {
		msg := fmt.Sprintf("存在未闭合的引号 %q", unclosedCh)
		if unclosedCh == '*' {
			msg = "存在未闭合的块注释 /* ... */"
		}
		end := unclosedPos + 1
		if end > len(sqlText) {
			end = len(sqlText)
		}
		diags = append(diags, DiagnosticItem{
			From:     unclosedPos,
			To:       end,
			Severity: DiagError,
			Code:     "UNCLOSED_QUOTE",
			Message:  msg,
		})
		return diags
	}

	var parenStack []posTok
	for _, t := range allToks {
		if t.text == "(" {
			parenStack = append(parenStack, t)
		} else if t.text == ")" {
			if len(parenStack) == 0 {
				diags = append(diags, DiagnosticItem{
					From:     t.start,
					To:       t.end,
					Severity: DiagError,
					Code:     "UNCLOSED_PAREN",
					Message:  "多余的右括号 ')'，缺少匹配的左括号",
				})
			} else {
				parenStack = parenStack[:len(parenStack)-1]
			}
		}
	}
	for _, openTok := range parenStack {
		diags = append(diags, DiagnosticItem{
			From:     openTok.start,
			To:       openTok.end,
			Severity: DiagError,
			Code:     "UNCLOSED_PAREN",
			Message:  "左括号 '(' 未闭合",
		})
	}

	// 2. 逐条语句检查：高危无 WHERE DML、版本不兼容函数、未知表/列、SELECT * 可展开提示
	spans := SplitSQL(dial, sqlText)
	for _, sp := range spans {
		toks, _, _ := lexSQLTokensWithOffsets(sp.SQL, hashComment)
		if len(toks) == 0 {
			continue
		}
		scope := ExtractQueryScope(dial, sp.SQL)
		firstKW := ""
		if toks[0].isWord {
			firstKW = toks[0].upper()
		}

		// 2a. 无 WHERE 的 UPDATE / DELETE 高危警告
		if firstKW == "UPDATE" || firstKW == "DELETE" {
			hasWhere := false
			for _, t := range toks {
				if t.isWord && !t.quoted && t.upper() == "WHERE" {
					hasWhere = true
					break
				}
			}
			if !hasWhere {
				diags = append(diags, DiagnosticItem{
					From:     sp.Start + toks[0].start,
					To:       sp.Start + toks[0].end,
					Severity: DiagWarning,
					Code:     "DANGEROUS_DML",
					Message:  fmt.Sprintf("高危操作：%s 语句缺少 WHERE 条件，执行将影响整张表全部数据", firstKW),
				})
			}
		}

		// 2b. 函数版本兼容 / 弃用告警（仅检测 `ident(` 函数调用形态，绝不误伤同名列名）
		for i := 0; i+1 < len(toks); i++ {
			if !toks[i].isWord || toks[i].quoted || toks[i+1].text != "(" {
				continue
			}
			// 跳过 `tbl.func(` 或 `INTO tbl(`
			if i > 0 && (toks[i-1].text == "." || (toks[i-1].isWord && toks[i-1].upper() == "INTO")) {
				continue
			}
			fn := dialect.FindFunctionDoc(dial, toks[i].raw())
			if fn == nil {
				continue
			}
			compat := dialect.CheckVersionCompat(dial, parsedVer, fn.Since, fn.Deprecated)
			if compat.Status == dialect.CompatRequiresNewer {
				diags = append(diags, DiagnosticItem{
					From:     sp.Start + toks[i].start,
					To:       sp.Start + toks[i].end,
					Severity: DiagWarning,
					Code:     "VERSION_INCOMPAT",
					Message:  fmt.Sprintf("函数 %s %s，在当前实例上执行可能报错", fn.Name, dialect.FormatVersionNote(dial, compat)),
				})
			} else if compat.Status == dialect.CompatDeprecated {
				diags = append(diags, DiagnosticItem{
					From:     sp.Start + toks[i].start,
					To:       sp.Start + toks[i].end,
					Severity: DiagInfo,
					Code:     "DEPRECATED_FUNC",
					Message:  fmt.Sprintf("函数 %s %s%s", fn.Name, dialect.FormatVersionNote(dial, compat), suffixIfNonEmpty(" — ", fn.Summary)),
				})
			}
		}

		// 2c. SELECT * / alias.* 可一键展开提示（要求作用域至少有 1 张表或 CTE，避免 `SELECT 1 * 2` 误报）
		if firstKW == "SELECT" || firstKW == "WITH" {
			if len(scope.Tables) > 0 || len(scope.VirtualCols) > 0 {
				if starFrom, starTo, ok := findSelectStarSpan(toks); ok {
					diags = append(diags, DiagnosticItem{
						From:     sp.Start + starFrom,
						To:       sp.Start + starTo,
						Severity: DiagHint,
						Code:     "EXPAND_STAR",
						Message:  "可一键展开为明确列清单（Alt+E 或点击 Quick Fix）",
					})
				}
			}
		}

		// 2d. 仅当表清单已缓存时检查未知无 schema 物理表（过滤系统表/CTE/DUAL 防误报）
		if len(knownTables) > 0 {
			for i := 0; i+1 < len(toks); i++ {
				if !toks[i].isWord || toks[i].quoted {
					continue
				}
				kw := toks[i].upper()
				if kw != "FROM" && kw != "JOIN" && kw != "UPDATE" {
					continue
				}
				if kw == "FROM" && isInsideFuncFrom(toks, i) {
					continue
				}
				next := toks[i+1]
				if !next.isWord || next.text == "(" {
					continue
				}
				// 带 schema.table 跨模式引用不做本地单 schema 误报
				if i+2 < len(toks) && toks[i+2].text == "." {
					continue
				}
				tblName := next.raw()
				tblLower := strings.ToLower(tblName)
				if tblLower == "dual" || scope.IsCTE(tblName) || aliasStopWords[strings.ToUpper(tblName)] {
					continue
				}
				if !knownTables[tblLower] {
					diags = append(diags, DiagnosticItem{
						From:     sp.Start + next.start,
						To:       sp.Start + next.end,
						Severity: DiagInfo,
						Code:     "UNKNOWN_TABLE",
						Message:  fmt.Sprintf("当前缓存中未找到表或视图 `%s`（若刚新建表，可点击状态栏刷新元数据）", tblName),
					})
				}
			}
		}
	}

	if len(diags) > 40 {
		diags = diags[:40]
	}
	return diags
}

// ExpandStar 将光标所在语句中的 `SELECT *` 或 `alias.*` 展开为带方言引号的完整列清单
func (c *Completer) ExpandStar(ctx context.Context, req ExpandStarRequest) (ExpandStarResponse, error) {
	sess, ok := c.sessions.GetSummary(req.SessionID)
	if !ok {
		return ExpandStarResponse{}, core.NewError(core.CodeNotFound, "会话不存在: "+req.SessionID, nil)
	}
	if strings.TrimSpace(req.Schema) == "" {
		req.Schema = sess.Schema
	}
	dial := sess.Dialect
	quoteMode := req.QuoteMode
	if quoteMode == "" {
		quoteMode = core.QuoteAuto
	}

	pos := clampBytePos(req.SQL, req.CursorPos)
	sp, found := FindStatementAtOffset(dial, req.SQL, pos)
	if !found {
		return ExpandStarResponse{Expanded: false, Message: "未定位到光标所在的 SQL 语句"}, nil
	}
	toks, _, _ := lexSQLTokensWithOffsets(sp.SQL, dial.Family() == core.FamilyMySQLLike)
	if len(toks) == 0 {
		return ExpandStarResponse{Expanded: false, Message: "语句为空"}, nil
	}
	scope := ExtractQueryScope(dial, sp.SQL)
	if len(scope.Tables) == 0 && len(scope.VirtualCols) == 0 {
		return ExpandStarResponse{Expanded: false, Message: "未在当前语句中找到可展开的表或 CTE"}, nil
	}

	// 优先寻找最靠近光标的 `alias.*` 或 `*`
	relCursor := pos - sp.Start
	starFrom, starTo, targetAlias, hit := findNearestSelectStar(toks, relCursor)
	if !hit {
		return ExpandStarResponse{Expanded: false, Message: "当前 SELECT 语句中未发现可展开的 `*` 或 `alias.*`"}, nil
	}

	var expandedCols []string
	appendCols := func(prefix string, colNames []string) {
		for _, cn := range colNames {
			qCol := dialect.QuoteIdent(cn, dial, quoteMode)
			if prefix != "" {
				expandedCols = append(expandedCols, prefix+"."+qCol)
			} else {
				expandedCols = append(expandedCols, qCol)
			}
		}
	}

	if targetAlias != "" {
		if vcols, ok := scope.ResolveVirtualColumns(targetAlias); ok {
			appendCols(targetAlias, vcols)
		} else if ref, ok := scope.ResolveTable(targetAlias); ok {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			cols := c.getColumnsCached(ctx, req.SessionID, sch, ref.Table)
			names := make([]string, 0, len(cols))
			for _, col := range cols {
				names = append(names, col.Name)
			}
			appendCols(targetAlias, names)
		}
	} else {
		needQualifier := len(scope.Tables)+len(scope.CTENames) > 1
		for _, ref := range scope.Tables {
			sch := ref.Schema
			if sch == "" {
				sch = req.Schema
			}
			cols := c.getColumnsCached(ctx, req.SessionID, sch, ref.Table)
			names := make([]string, 0, len(cols))
			for _, col := range cols {
				names = append(names, col.Name)
			}
			prefix := ""
			if needQualifier {
				if ref.Alias != "" {
					prefix = ref.Alias
				} else {
					prefix = dialect.QuoteIdent(ref.Table, dial, quoteMode)
				}
			}
			appendCols(prefix, names)
		}
		if len(expandedCols) == 0 {
			for cte, vcols := range scope.VirtualCols {
				prefix := ""
				if needQualifier {
					prefix = cte
				}
				appendCols(prefix, vcols)
			}
		}
	}

	if len(expandedCols) == 0 {
		return ExpandStarResponse{Expanded: false, Message: "未能加载目标表的列信息，请确认表存在并已连接"}, nil
	}

	// 列数较多时优雅换行排版，少量列单行输出
	replacement := strings.Join(expandedCols, ", ")
	if len(expandedCols) > 5 {
		replacement = "\n  " + strings.Join(expandedCols, ",\n  ") + "\n"
	}
	return ExpandStarResponse{
		Expanded:    true,
		ReplaceFrom: sp.Start + starFrom,
		ReplaceTo:   sp.Start + starTo,
		Replacement: replacement,
		ColumnCount: len(expandedCols),
	}, nil
}

func findSelectStarSpan(toks []posTok) (int, int, bool) {
	from, to, _, ok := findNearestSelectStar(toks, 0)
	return from, to, ok
}

func findNearestSelectStar(toks []posTok, relCursor int) (from, to int, alias string, ok bool) {
	type starCand struct {
		from, to int
		alias    string
		dist     int
	}
	var cands []starCand
	inSelectProj := false
	depth := 0
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.text == "(" {
			depth++
			continue
		}
		if t.text == ")" {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 {
			continue
		}
		if t.isWord && !t.quoted {
			u := t.upper()
			if u == "SELECT" {
				inSelectProj = true
				continue
			}
			if u == "FROM" {
				inSelectProj = false
				continue
			}
		}
		if !inSelectProj || t.text != "*" {
			continue
		}
		// 排除算术乘法 `a * b`（要求前一个 token 为 SELECT/DISTINCT/ALL/逗号/点号）
		if i == 0 {
			continue
		}
		prev := toks[i-1]
		if prev.text == "." && i >= 2 && toks[i-2].isWord {
			al := toks[i-2].raw()
			f := toks[i-2].start
			d := absInt(relCursor - f)
			cands = append(cands, starCand{from: f, to: t.end, alias: al, dist: d})
			continue
		}
		if prev.text == "," || (prev.isWord && (prev.upper() == "SELECT" || prev.upper() == "DISTINCT" || prev.upper() == "ALL")) {
			d := absInt(relCursor - t.start)
			cands = append(cands, starCand{from: t.start, to: t.end, alias: "", dist: d})
		}
	}
	if len(cands) == 0 {
		return 0, 0, "", false
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if c.dist < best.dist {
			best = c
		}
	}
	return best.from, best.to, best.alias, true
}

func (c *Completer) snapshotKnownTableSet(sessionID, schema string) map[string]bool {
	key := sessionID + "|" + strings.ToLower(schema)
	c.mu.RLock()
	ent, ok := c.tables[key]
	c.mu.RUnlock()
	if !ok || len(ent.data) == 0 {
		return nil
	}
	m := make(map[string]bool, len(ent.data))
	for _, t := range ent.data {
		m[strings.ToLower(t.Name)] = true
	}
	return m
}

func clampBytePos(s string, pos int) int {
	if pos <= 0 {
		return 0
	}
	if pos >= len(s) {
		return len(s)
	}
	for pos > 0 && !utf8.RuneStart(s[pos]) {
		pos--
	}
	return pos
}

func extractWordAndQualifierAt(sql string, offset int) (qualifier, word string) {
	if len(sql) == 0 {
		return "", ""
	}
	b := clampBytePos(sql, offset)
	// 若光标紧贴词右边界（如 `users|`），退 1 步落入词内
	if b == len(sql) && b > 0 {
		b--
		for b > 0 && !utf8.RuneStart(sql[b]) {
			b--
		}
	}
	start := b
	for start > 0 {
		r, sz := utf8.DecodeLastRuneInString(sql[:start])
		if !isUnicodeIdentRune(r) && r != '@' {
			break
		}
		start -= sz
	}
	end := b
	for end < len(sql) {
		r, sz := utf8.DecodeRuneInString(sql[end:])
		if !isUnicodeIdentRune(r) && r != '@' {
			break
		}
		end += sz
	}
	word = strings.TrimSpace(sql[start:end])
	if word == "" {
		return "", ""
	}

	left := start
	for left > 0 && (sql[left-1] == '`' || sql[left-1] == '"' || sql[left-1] == '[' || sql[left-1] == ']') {
		left--
	}
	if left > 0 && sql[left-1] == '.' {
		qEnd := left - 1
		for qEnd > 0 && (sql[qEnd-1] == '`' || sql[qEnd-1] == '"' || sql[qEnd-1] == ']') {
			qEnd--
		}
		qStart := qEnd
		for qStart > 0 {
			r, sz := utf8.DecodeLastRuneInString(sql[:qStart])
			if !isUnicodeIdentRune(r) {
				break
			}
			qStart -= sz
		}
		qualifier = strings.TrimSpace(sql[qStart:qEnd])
	}
	return qualifier, word
}

func routineKindLabel(k catalog.RoutineKind) string {
	switch k {
	case catalog.KindProcedure:
		return "存储过程"
	case catalog.KindTrigger:
		return "触发器"
	default:
		return "自定义函数"
	}
}

func suffixIfNonEmpty(prefix, s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return prefix + s
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
