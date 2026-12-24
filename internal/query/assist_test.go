package query

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

func openTestSQLiteSession(t *testing.T, initSQL ...string) (*session.Manager, *catalog.Service, *Completer, string) {
	t.Helper()
	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, nil, 5*time.Second)
	t.Cleanup(func() { mgr.CloseAll(context.Background()) })

	cat := catalog.NewService(mgr)
	comp := NewCompleter(mgr, cat)

	prof := &core.ConnectionProfile{
		Name:     "test-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: ":memory:",
	}
	res, err := mgr.Open(context.Background(), session.OpenOptions{
		Profile: prof,
		Mode:    session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("open sqlite session failed: %v", err)
	}
	t.Cleanup(func() { mgr.Close(context.Background(), res.SessionID) })

	for _, sql := range initSQL {
		if err := mgr.WithConn(context.Background(), res.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			_, e := conn.ExecPlain(context.Background(), sql)
			return e
		}); err != nil {
			t.Fatalf("init sql failed (%s): %v", sql, err)
		}
	}
	return mgr, cat, comp, res.SessionID
}

func TestExtractQueryScopeBidirectionalAndCTE(t *testing.T) {
	sql := `
		WITH active_users (uid, uname) AS (
			SELECT id, name FROM users WHERE status = 1
		),
		order_totals AS (
			SELECT user_id, SUM(amount) AS total_amt FROM orders GROUP BY user_id
		)
		SELECT au.uid, ot.total_amt
		FROM active_users au
		JOIN order_totals ot ON au.uid = ot.user_id
		JOIN profiles p ON p.user_id = au.uid
	`
	scope := ExtractQueryScope(core.DialectPostgres, sql)

	if !scope.IsCTE("active_users") || !scope.IsCTE("order_totals") {
		t.Fatalf("expected CTE names detected, got %+v", scope.CTENames)
	}
	if cols, ok := scope.ResolveVirtualColumns("au"); !ok || len(cols) != 2 || cols[0] != "uid" {
		t.Fatalf("expected alias au -> [uid, uname], got %v (%v)", cols, ok)
	}
	if cols, ok := scope.ResolveVirtualColumns("ot"); !ok || len(cols) != 2 || cols[1] != "total_amt" {
		t.Fatalf("expected alias ot -> [user_id, total_amt], got %v (%v)", cols, ok)
	}
	if ref, ok := scope.ResolveTable("p"); !ok || ref.Table != "profiles" {
		t.Fatalf("expected alias p -> profiles, got %+v (%v)", ref, ok)
	}
}

func TestCompleterForeignKeyJoinAndHoverAndExpandStar(t *testing.T) {
	_, _, comp, sid := openTestSQLiteSession(t,
		`PRAGMA foreign_keys = ON;`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL, full_name TEXT);`,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), amount REAL);`,
	)

	// 1. 活体自省上下文快照应包含 SQLite PRAGMA function_list 与外键边
	ectx, err := comp.GetEditorContext(context.Background(), sid, "", true)
	if err != nil {
		t.Fatalf("GetEditorContext error: %v", err)
	}
	if !ectx.Introspected || len(ectx.LiveFunctions) == 0 {
		t.Errorf("expected SQLite PRAGMA function_list live functions, got %d", len(ectx.LiveFunctions))
	}
	if len(ectx.ForeignKeys) != 1 || ectx.ForeignKeys[0].FromTable != "orders" || ectx.ForeignKeys[0].ToTable != "users" {
		t.Errorf("expected FK orders.user_id -> users.id, got %+v", ectx.ForeignKeys)
	}

	// 2. 外键感知智能 JOIN ... ON 条件推荐
	joinSQL := "SELECT * FROM orders o JOIN users u ON "
	cResp, err := comp.Complete(context.Background(), CompletionRequest{
		SessionID: sid,
		SQL:       joinSQL,
		CursorPos: len(joinSQL),
	})
	if err != nil {
		t.Fatalf("Complete JOIN ON error: %v", err)
	}
	if len(cResp.Items) == 0 || !strings.Contains(cResp.Items[0].InsertText, "o.user_id = u.id") {
		t.Errorf("expected top suggestion 'o.user_id = u.id', got %+v", cResp.Items[:min(3, len(cResp.Items))])
	}

	// 3. 双向作用域：`SELECT | FROM users u`（光标在 FROM 之前）照样能补全 u 的列
	bidirSQL := "SELECT  FROM users u"
	bResp, err := comp.Complete(context.Background(), CompletionRequest{
		SessionID: sid,
		SQL:       bidirSQL,
		CursorPos: 7,
	})
	if err != nil {
		t.Fatalf("Complete bidirectional error: %v", err)
	}
	foundEmail := false
	for _, it := range bResp.Items {
		if it.Label == "email" && it.Kind == ItemColumn {
			foundEmail = true
			break
		}
	}
	if !foundEmail {
		t.Errorf("expected 'email' column in bidirectional SELECT | FROM users u")
	}

	// 4. Hover 列（含外键指向）与 Hover 内置函数
	hoverSQL := "SELECT o.user_id, COALESCE(u.email, '') FROM orders o JOIN users u ON o.user_id = u.id"
	hCol, err := comp.Hover(context.Background(), HoverRequest{
		SessionID: sid,
		SQL:       hoverSQL,
		CursorPos: strings.Index(hoverSQL, "user_id") + 2,
	})
	if err != nil || !hCol.Found || hCol.Kind != "column" {
		t.Fatalf("expected column hover, got %+v (err=%v)", hCol, err)
	}
	if !strings.Contains(strings.Join(hCol.Details, ";"), "users.id") {
		t.Errorf("expected FK target users.id in column hover details, got %+v", hCol.Details)
	}

	hFn, err := comp.Hover(context.Background(), HoverRequest{
		SessionID: sid,
		SQL:       hoverSQL,
		CursorPos: strings.Index(hoverSQL, "COALESCE") + 2,
	})
	if err != nil || !hFn.Found || hFn.Kind != "function" {
		t.Fatalf("expected function hover for COALESCE, got %+v (err=%v)", hFn, err)
	}

	// 5. 静态诊断：无 WHERE 高危 DELETE + SELECT * 可展开提示 + 未知表
	diagSQL := "DELETE FROM orders;\nSELECT * FROM users;\nSELECT * FROM non_exist_tbl;"
	dResp, err := comp.Diagnose(context.Background(), DiagnoseRequest{
		SessionID: sid,
		SQL:       diagSQL,
	})
	if err != nil {
		t.Fatalf("Diagnose error: %v", err)
	}
	codes := map[string]bool{}
	for _, d := range dResp.Diagnostics {
		codes[d.Code] = true
	}
	for _, want := range []string{"DANGEROUS_DML", "EXPAND_STAR", "UNKNOWN_TABLE"} {
		if !codes[want] {
			t.Errorf("expected diagnostic code %s, got %+v", want, dResp.Diagnostics)
		}
	}

	// 6. 一键展开 SELECT *（含光标位于文本最末尾 pos == len(sql) 边界回归）
	expSQL := "SELECT * FROM users"
	eResp, err := comp.ExpandStar(context.Background(), ExpandStarRequest{
		SessionID: sid,
		SQL:       expSQL,
		CursorPos: len(expSQL),
	})
	if err != nil || !eResp.Expanded || eResp.ColumnCount != 3 {
		t.Fatalf("expected expanded 3 columns, got %+v (err=%v)", eResp, err)
	}
	replaced := expSQL[:eResp.ReplaceFrom] + eResp.Replacement + expSQL[eResp.ReplaceTo:]
	if replaced != "SELECT id, email, full_name FROM users" {
		t.Errorf("unexpected expanded SQL: %q", replaced)
	}
}

func TestCompleterSelectStarFromAndClauseContinuation(t *testing.T) {
	_, _, comp, sid := openTestSQLiteSession(t,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL, full_name TEXT);`,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), amount REAL);`,
	)

	assertTopLabel := func(sql string, wantLabel string) {
		t.Helper()
		resp, err := comp.Complete(context.Background(), CompletionRequest{
			SessionID: sid,
			SQL:       sql,
			CursorPos: len(sql),
		})
		if err != nil {
			t.Fatalf("Complete(%q) failed: %v", sql, err)
		}
		if len(resp.Items) == 0 {
			t.Fatalf("Complete(%q) returned 0 items", sql)
		}
		if !strings.EqualFold(resp.Items[0].Label, wantLabel) {
			top3 := make([]string, 0, 3)
			for i := 0; i < len(resp.Items) && i < 3; i++ {
				top3 = append(top3, resp.Items[i].Label)
			}
			t.Errorf("Complete(%q) top item = %q, want %q (top3=%v)", sql, resp.Items[0].Label, wantLabel, top3)
		}
	}

	// 1. 核心回归：SELECT * 之后按空格 / 输入 f / 输入 fr 必须高优推荐 FROM
	assertTopLabel("SELECT * ", "FROM")
	assertTopLabel("SELECT * f", "FROM")
	assertTopLabel("SELECT * fr", "FROM")
	assertTopLabel("SELECT u.* f", "FROM")
	assertTopLabel("SELECT id f", "FROM")

	// 2. 表名写完后的子句延续推荐：WHERE / ON / SET / BY / JOIN
	assertTopLabel("SELECT * FROM users ", "WHERE")
	assertTopLabel("SELECT * FROM users w", "WHERE")
	assertTopLabel("SELECT * FROM users u JOIN orders o ", "ON")
	assertTopLabel("UPDATE users ", "SET")
	assertTopLabel("SELECT * FROM users ORDER ", "BY")
	assertTopLabel("SELECT * FROM users LEFT ", "JOIN")
	assertTopLabel("DELETE ", "FROM")

	// 3. WHERE 表达式完结后推荐 AND / OR / ORDER BY / LIMIT
	assertTopLabel("SELECT * FROM users WHERE id = 1 ", "AND")

	// 4. 分号之后开启新语句，不应串台上一条语句的 FROM
	respAfterSemi, err := comp.Complete(context.Background(), CompletionRequest{
		SessionID: sid,
		SQL:       "SELECT * FROM users; ",
		CursorPos: len("SELECT * FROM users; "),
	})
	if err != nil {
		t.Fatalf("Complete after semicolon failed: %v", err)
	}
	if respAfterSemi.Context != CtxKeywordOnly || len(respAfterSemi.Items) == 0 || respAfterSemi.Items[0].Label != "SELECT" {
		t.Errorf("expected CtxKeywordOnly with top SELECT after semicolon, got ctx=%s items=%v", respAfterSemi.Context, respAfterSemi.Items[:min(3, len(respAfterSemi.Items))])
	}

	// 5. 未写 FROM 时输入 `SELECT users.` 回退查当前 schema 表列
	respBareDot, err := comp.Complete(context.Background(), CompletionRequest{
		SessionID: sid,
		SQL:       "SELECT users.",
		CursorPos: len("SELECT users."),
	})
	if err != nil {
		t.Fatalf("Complete bare table dot failed: %v", err)
	}
	foundEmail := false
	for _, it := range respBareDot.Items {
		if it.Label == "email" && it.Kind == ItemColumn {
			foundEmail = true
			break
		}
	}
	if !foundEmail {
		t.Errorf("expected column 'email' for 'SELECT users.', got %+v", respBareDot.Items)
	}

	// 6. 多表作用域别名补全：`SELECT | FROM users u` 应提示别名 u
	respAlias, err := comp.Complete(context.Background(), CompletionRequest{
		SessionID: sid,
		SQL:       "SELECT  FROM users u",
		CursorPos: 7,
	})
	if err != nil {
		t.Fatalf("Complete alias failed: %v", err)
	}
	foundAlias := false
	for _, it := range respAlias.Items {
		if it.Label == "u" {
			foundAlias = true
			break
		}
	}
	if !foundAlias {
		t.Errorf("expected table alias 'u' in SELECT list candidates")
	}

	// 7. Truncated 截断标记：Limit=2 时触发截断
	respTrunc, err := comp.Complete(context.Background(), CompletionRequest{
		SessionID: sid,
		SQL:       "SELECT ",
		CursorPos: len("SELECT "),
		Limit:     2,
	})
	if err != nil {
		t.Fatalf("Complete truncated failed: %v", err)
	}
	if !respTrunc.Truncated || len(respTrunc.Items) != 2 {
		t.Errorf("expected truncated=true with 2 items, got truncated=%v len=%d", respTrunc.Truncated, len(respTrunc.Items))
	}
}
