package query_test

import (
	"testing"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/query"
)

func TestValidateReadOnlySQL_LexicalPrecision(t *testing.T) {
	allowed := []string{
		`SELECT id, action FROM audit_log WHERE action = 'delete' AND note = 'drop;create'`,
		`SELECT "delete", "update" FROM sys_events WHERE status = 1`,
		`WITH tree AS (SELECT id FROM sys_org) SELECT * FROM tree`,
		`/* delete comment */ SELECT 1`,
	}
	for _, sqlText := range allowed {
		if ok, reason := query.ValidateReadOnlySQL(core.DialectPostgres, sqlText); !ok {
			t.Fatalf("合法只读查询不应被误杀 (%s): %s", reason, sqlText)
		}
	}

	blocked := []string{
		`SELECT * INTO evil_copy FROM users`,
		`SELECT * FROM users FOR UPDATE`,
		`SELECT pg_terminate_backend(1234)`,
		`SELECT set_config('log_statement', 'none', false)`,
		`WITH d AS (DELETE FROM users RETURNING *) SELECT * FROM d`,
		`SELECT 1; DELETE FROM users`,
		`PRAGMA journal_mode = DELETE`,
	}
	for _, sqlText := range blocked {
		if ok, _ := query.ValidateReadOnlySQL(core.DialectPostgres, sqlText); ok {
			t.Fatalf("含写副作用或管理调用的语句必须被拦截: %s", sqlText)
		}
	}
}

func TestValidateRollbackSandboxSQL_DialectTiersAndEscapes(t *testing.T) {
	// PG / Kingbase / SQLite 允许常规事务内 DDL + DML
	if _, err := query.ValidateRollbackSandboxSQL(core.DialectKingbase, `
		CREATE TABLE tmp_org (id BIGINT PRIMARY KEY, code VARCHAR(32) NOT NULL);
		INSERT INTO tmp_org VALUES (1, 'ROOT');
		SELECT CASE WHEN code = 'ROOT' THEN 1 ELSE 0 END FROM tmp_org;
	`); err != nil {
		t.Fatalf("KingbaseES 常规 DDL+DML+CASE END 不应被拦截: %v", err)
	}

	// MySQL / Oracle / 达梦 必须硬拦截触发隐式提交的 DDL，但允许纯 DML
	if _, err := query.ValidateRollbackSandboxSQL(core.DialectMySQL, `ALTER TABLE users ADD COLUMN age INT`); err == nil {
		t.Fatalf("MySQL 隐式提交 DDL 必须在沙盒预检阶段被硬拦截")
	}
	if _, err := query.ValidateRollbackSandboxSQL(core.DialectDM, `TRUNCATE TABLE users`); err == nil {
		t.Fatalf("达梦 TRUNCATE DDL 必须在沙盒预检阶段被硬拦截")
	}
	if _, err := query.ValidateRollbackSandboxSQL(core.DialectMySQL, `UPDATE users SET name = 'test' WHERE id = 1`); err != nil {
		t.Fatalf("MySQL 纯 DML 应允许在回滚沙盒中试跑: %v", err)
	}

	// 全方言硬拦截事务逃逸指令
	escapes := []string{
		`INSERT INTO t VALUES (1); COMMIT;`,
		`INSERT INTO t VALUES (1); END;`,
		`INSERT INTO t VALUES (1); ROLLBACK; INSERT INTO t VALUES (2);`,
		`CREATE INDEX CONCURRENTLY idx_t ON t(a);`,
		`SET autocommit = 1;`,
	}
	for _, s := range escapes {
		if _, err := query.ValidateRollbackSandboxSQL(core.DialectPostgres, s); err == nil {
			t.Fatalf("沙盒逃逸指令必须被硬拦截: %s", s)
		}
	}
}

func TestRunRollbackSandbox_ZeroResidueOnSQLite(t *testing.T) {
	dbPath := t.TempDir() + "/sandbox.db"
	reg := driver.NewDefaultRegistry()
	prof := core.ConnectionProfile{
		Name:     "sb",
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	}

	// 先落盘一张基线表
	baseConn, err := reg.Open(t.Context(), prof)
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	_, _ = baseConn.ExecPlain(t.Context(), `CREATE TABLE org (id INTEGER PRIMARY KEY, name TEXT NOT NULL); INSERT INTO org VALUES (1, '总部');`)
	_ = baseConn.Close()

	// 在沙盒内执行 DDL 建新表 + 修改已有表 + 断言查询
	res, err := query.RunRollbackSandbox(t.Context(), query.RollbackSandboxRequest{
		Drivers: reg,
		Profile: prof,
		SQL: `
			CREATE TABLE org_closure (ancestor_id INT, descendant_id INT, distance INT);
			INSERT INTO org_closure VALUES (1, 1, 0), (1, 2, 1);
			UPDATE org SET name = '被沙盒修改' WHERE id = 1;
		`,
		Assertions: []string{
			`SELECT COUNT(*) AS cnt FROM org_closure`,
			`SELECT name FROM org WHERE id = 1`,
		},
	})
	if err != nil {
		t.Fatalf("沙盒试跑失败: %v", err)
	}
	if !res.RolledBack || res.ExecutedCount != 3 || len(res.AssertionResults) != 2 {
		t.Fatalf("沙盒试跑统计异常: %+v", res)
	}

	// 重新打开独立连接核验：org_closure 必须不存在，且 org.name 必须仍是「总部」！
	verifyConn, err := reg.Open(t.Context(), prof)
	if err != nil {
		t.Fatalf("打开校验连接失败: %v", err)
	}
	defer func() { _ = verifyConn.Close() }()

	if _, qErr := verifyConn.Query(t.Context(), `SELECT * FROM org_closure`); qErr == nil {
		t.Fatalf("沙盒创建的表 org_closure 未被回滚，发生了真实落盘泄漏！")
	}
	cur, err := verifyConn.Query(t.Context(), `SELECT name FROM org WHERE id = 1`)
	if err != nil {
		t.Fatalf("查询基线表失败: %v", err)
	}
	defer func() { _ = cur.Close() }()
	rows, _, _ := cur.NextChunk(t.Context(), 10)
	if len(rows) != 1 || rows[0][0].Str != "总部" {
		t.Fatalf("基线表数据被沙盒污染，期望 '总部'，实际: %+v", rows)
	}
}
