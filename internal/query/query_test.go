package query

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

func TestSplitSQLAndClassifyAndParams(t *testing.T) {
	// 1. PG 美元引号函数体 + 前导注释保留 + 尾随纯注释过滤
	pgScript := `
-- 创建测试函数
CREATE FUNCTION f() RETURNS int AS $$
BEGIN
  RETURN 1;
END;
$$ LANGUAGE plpgsql;
SELECT 1::int, 'a;b' AS s;
-- 纯尾随注释不应产生空语句
`
	spans := SplitSQL(core.DialectPostgres, pgScript)
	if len(spans) != 2 {
		t.Fatalf("期望切出 2 条语句，实际 %d: %+v", len(spans), spans)
	}
	if !strings.Contains(spans[0].SQL, "-- 创建测试函数") || !strings.Contains(spans[0].SQL, "RETURN 1;") {
		t.Fatalf("第1条 PG 函数语句切分异常: %q", spans[0].SQL)
	}

	// 2. MySQL DELIMITER
	mysqlScript := "DELIMITER //\nCREATE PROCEDURE p() BEGIN SELECT 1; END //\nDELIMITER ;\nSELECT 2;"
	mSpans := SplitSQL(core.DialectMySQL, mysqlScript)
	if len(mSpans) != 2 {
		t.Fatalf("MySQL DELIMITER 切分异常: %+v", mSpans)
	}

	// 3. MSSQL GO 批分隔与 EXEC 结果集分类
	tsqlScript := "SELECT 1\nGO\nEXEC sp_helpindex 'orders'\nGO"
	tSpans := SplitSQL(core.DialectSQLServer, tsqlScript)
	if len(tSpans) != 2 {
		t.Fatalf("MSSQL GO 切分异常: %+v", tSpans)
	}
	execMeta := ClassifyStatement(core.DialectSQLServer, tSpans[1].SQL)
	if !execMeta.MayReturnRows || execMeta.Pageable {
		t.Fatalf("EXEC 必须走流式查询且不可分页: %+v", execMeta)
	}

	// 4. 命名参数提取与替换（排除 PG ::type、时间字面量和字符串内冒号）
	paramSQL := `SELECT '12:30:00', id::text FROM users WHERE status = :status AND age >= {{min_age}} AND tag = ':ignored'`
	params := ExtractNamedParams(core.DialectPostgres, paramSQL)
	if len(params) != 2 || params[0] != "status" || params[1] != "min_age" {
		t.Fatalf("参数提取异常: %v", params)
	}
	replaced := SubstituteNamedParams(core.DialectPostgres, paramSQL, map[string]string{
		"status":  "O'Brien",
		"min_age": "18",
	})
	if !strings.Contains(replaced, "status = 'O''Brien'") || !strings.Contains(replaced, "age >= 18") || !strings.Contains(replaced, "':ignored'") {
		t.Fatalf("参数替换异常: %s", replaced)
	}

	// 5. 表引用提取（支持 MSSQL 方括号）
	refs := ExtractTableRefs(core.DialectSQLServer, "SELECT * FROM [dbo].[users] u JOIN [dbo].[orders] AS o ON u.id = o.user_id")
	if len(refs) != 2 || refs[0].Schema != "dbo" || refs[0].Table != "users" || refs[0].Alias != "u" || refs[1].Alias != "o" {
		t.Fatalf("表引用提取异常: %+v", refs)
	}
}

type memSink struct {
	cols   []driver.ColumnMeta
	rows   [][]any
	done   *ExecSummary
	lastDb *core.DbError
}

func (m *memSink) OnMeta(_ string, cols []driver.ColumnMeta, _ int64) { m.cols = cols }
func (m *memSink) OnChunk(_ string, rows [][]any, _ int64)            { m.rows = append(m.rows, rows...) }
func (m *memSink) OnDone(s ExecSummary)                               { cp := s; m.done = &cp }
func (m *memSink) OnError(_ string, err *core.DbError)                { m.lastDb = err }

func TestRunnerCompleterAndOptimisticEditorOnSQLite(t *testing.T) {
	ctx := context.Background()
	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, nil, 5*time.Second)
	defer mgr.CloseAll(ctx)

	cat := catalog.NewService(mgr)
	comp := NewCompleter(mgr, cat)
	runner := NewRunner(mgr, comp)
	editor := NewEditor(mgr, cat)

	opened, err := mgr.Open(ctx, session.OpenOptions{
		Profile: &core.ConnectionProfile{
			Name:     "qry-sqlite",
			Driver:   core.DialectSQLite,
			FilePath: ":memory:",
		},
		Mode: session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}
	sid := opened.SessionID

	// 1. 建表与插入测试数据（验证 DDL 自动触发补全缓存失效）
	for _, stmt := range []string{
		"CREATE TABLE products (id INTEGER PRIMARY KEY, name TEXT NOT NULL, price INTEGER NOT NULL)",
		"INSERT INTO products (id, name, price) VALUES (1, 'Alpha', 100)",
		"INSERT INTO products (id, name, price) VALUES (2, 'Beta', 200)",
		"INSERT INTO products (id, name, price) VALUES (3, 'Gamma', 300)",
	} {
		sum := runner.ExecuteStream(ctx, StreamRequest{SessionID: sid, SQL: stmt}, nil)
		if sum.Status != "ok" {
			t.Fatalf("执行 %q 失败: %+v", stmt, sum)
		}
	}

	// 2. 流式查询
	sink := &memSink{}
	sum := runner.ExecuteStream(ctx, StreamRequest{
		SessionID: sid,
		SQL:       "SELECT id, name, price FROM products WHERE price >= :min ORDER BY id",
		Params:    map[string]string{"min": "100"},
		ChunkSize: 2,
	}, sink)
	if sum.Status != "ok" || !sum.HasResult || sum.RowsFetched != 3 || len(sink.rows) != 3 {
		t.Fatalf("流式查询结果异常: sum=%+v rows=%d", sum, len(sink.rows))
	}

	// 3. 分页查询（pageSize=2，第 1 页应有 has_more=true，第 2 页 has_more=false）
	p1, err := runner.ExecutePage(ctx, PageRequest{SessionID: sid, SQL: "SELECT * FROM products ORDER BY id", Page: 1, PageSize: 2})
	if err != nil || len(p1.Rows) != 2 || !p1.HasMore {
		t.Fatalf("第1页分页结果异常: p1=%+v err=%v", p1, err)
	}
	p2, err := runner.ExecutePage(ctx, PageRequest{SessionID: sid, SQL: "SELECT * FROM products ORDER BY id", Page: 2, PageSize: 2})
	if err != nil || len(p2.Rows) != 1 || p2.HasMore {
		t.Fatalf("第2页分页结果异常: p2=%+v err=%v", p2, err)
	}

	// 3b. 无 FROM 标量查询 `select 1, 2;` 与自带 LIMIT 查询在分页模式与流式模式下均应正常返回
	pScalar, err := runner.ExecutePage(ctx, PageRequest{SessionID: sid, SQL: "select 1, 2;", Page: 1, PageSize: 50})
	if err != nil || len(pScalar.Columns) != 2 || len(pScalar.Rows) != 1 || pScalar.HasMore {
		t.Fatalf("select 1, 2 分页模式执行异常: resp=%+v err=%v", pScalar, err)
	}
	pLimited, err := runner.ExecutePage(ctx, PageRequest{SessionID: sid, SQL: "SELECT * FROM products ORDER BY id LIMIT 2", Page: 1, PageSize: 1})
	if err != nil || len(pLimited.Rows) != 1 || !pLimited.HasMore {
		t.Fatalf("自带 LIMIT 查询游标切片分页异常: resp=%+v err=%v", pLimited, err)
	}
	scalarSink := &memSink{}
	scalarSum := runner.ExecuteStream(ctx, StreamRequest{SessionID: sid, SQL: "select 1, 2;"}, scalarSink)
	if scalarSum.Status != "ok" || !scalarSum.HasResult || len(scalarSink.cols) != 2 || len(scalarSink.rows) != 1 {
		t.Fatalf("select 1, 2 流式模式执行异常: sum=%+v cols=%d rows=%d", scalarSum, len(scalarSink.cols), len(scalarSink.rows))
	}

	// 4. 方言智能补全（验证 alias. 上下文命中真实列 + FROM 尾随空格上下文命中真实表）
	cAlias, err := comp.Complete(ctx, CompletionRequest{
		SessionID: sid,
		SQL:       "SELECT p. FROM products p",
		CursorPos: len("SELECT p."),
	})
	if err != nil || cAlias.Context != CtxColumnOfAlias || len(cAlias.Items) < 3 {
		t.Fatalf("alias. 补全异常: %+v err=%v", cAlias, err)
	}
	cFromSpace, err := comp.Complete(ctx, CompletionRequest{
		SessionID: sid,
		SQL:       "SELECT * FROM ",
		CursorPos: len("SELECT * FROM "),
	})
	if err != nil || cFromSpace.Context != CtxTableRef || cFromSpace.Prefix != "" {
		t.Fatalf("FROM 尾随空格补全异常: %+v err=%v", cFromSpace, err)
	}
	foundProducts := false
	for _, it := range cFromSpace.Items {
		if it.Label == "products" && it.Kind == ItemTable {
			foundProducts = true
		}
	}
	if !foundProducts {
		t.Fatalf("FROM 尾随空格未返回真实表 products: %+v", cFromSpace.Items)
	}

	// 5. 基于权威真实主键的网格编辑 + 乐观锁冲突检测
	plan, err := editor.BeginEdit(ctx, sid, "SELECT id, name, price FROM products", "", "")
	if err != nil || !plan.Editable || len(plan.PrimaryKey) != 1 || plan.PrimaryKey[0] != "id" {
		t.Fatalf("编辑方案异常: %+v err=%v", plan, err)
	}

	// 正常乐观锁更新（原值 price=100 匹配）
	applyRes, err := editor.Apply(ctx, EditBatchRequest{
		SessionID:  sid,
		Table:      "products",
		Optimistic: true,
		Changes: []RowChange{
			{
				Op:        EditUpdate,
				Keys:      map[string]any{"id": 1},
				OldValues: map[string]any{"price": 100},
				NewValues: map[string]any{"price": 150},
			},
		},
	})
	if err != nil || applyRes.AppliedCount != 1 || applyRes.AffectedRows != 1 {
		t.Fatalf("乐观锁正常更新失败: res=%+v err=%v", applyRes, err)
	}

	// 使用陈旧原值 price=100 再次更新应触发乐观锁冲突 CodeConflict
	_, conflictErr := editor.Apply(ctx, EditBatchRequest{
		SessionID:  sid,
		Table:      "products",
		Optimistic: true,
		Changes: []RowChange{
			{
				Op:        EditUpdate,
				Keys:      map[string]any{"id": 1},
				OldValues: map[string]any{"price": 100},
				NewValues: map[string]any{"price": 999},
			},
		},
	})
	var dbErr *core.DbError
	if !errors.As(conflictErr, &dbErr) || dbErr.Code != core.CodeConflict {
		t.Fatalf("期望乐观锁冲突 CodeConflict，实际: %v", conflictErr)
	}

	// 验证聚合只读判定
	roPlan, err := editor.BeginEdit(ctx, sid, "SELECT COUNT(*) FROM products GROUP BY name", "", "")
	if err != nil || roPlan.Editable || roPlan.ReadOnlyReason == "" {
		t.Fatalf("GROUP BY 查询应判定只读: %+v err=%v", roPlan, err)
	}
}

func TestAnalyzeCursorContextQuotedAndUnicode(t *testing.T) {
	// 1. 未闭合双引号前缀 `"Di`：过滤词应为 Di，替换前缀应为 `"Di`，上下文为 CtxTableRef
	a1 := analyzeCursorContext(`SELECT * FROM "Di`, false)
	if a1.ctx != CtxTableRef || a1.prefix != "Di" || a1.replacePrefix != `"Di` {
		t.Fatalf("未闭合引号表名上下文解析异常: %+v", a1)
	}
	// 2. 中文标识符前缀
	a2 := analyzeCursorContext(`SELECT * FROM "Bak_RoleSecurity_批`, false)
	if a2.ctx != CtxTableRef || a2.prefix != "Bak_RoleSecurity_批" || a2.replacePrefix != `"Bak_RoleSecurity_批` {
		t.Fatalf("中文表名前缀上下文解析异常: %+v", a2)
	}
	// 3. FROM 空格后直接补全
	a3 := analyzeCursorContext(`SELECT * FROM `, false)
	if a3.ctx != CtxTableRef || a3.prefix != "" {
		t.Fatalf("FROM 空格后上下文解析异常: %+v", a3)
	}
}
