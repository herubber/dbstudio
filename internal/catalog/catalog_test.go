package catalog

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestSQLiteCatalogIntrospection(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, st, 5*time.Second)
	defer mgr.CloseAll(ctx)
	svc := NewService(mgr)

	res, err := mgr.Open(ctx, session.OpenOptions{
		Profile: &core.ConnectionProfile{
			Name:     "cat-sqlite",
			Driver:   core.DialectSQLite,
			FilePath: ":memory:",
		},
		Mode: session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}
	sid := res.SessionID

	// 创建含主键、外键、索引、视图、触发器的测试对象
	ddls := []string{
		`CREATE TABLE orgs (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL)`,
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY,
			org_id INTEGER NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
			email TEXT NOT NULL DEFAULT '',
			age INTEGER CHECK (age >= 0)
		)`,
		`CREATE UNIQUE INDEX idx_users_email ON users(email)`,
		`CREATE VIEW active_users AS SELECT id, email FROM users`,
		`CREATE TRIGGER trg_users_ins AFTER INSERT ON users BEGIN SELECT 1; END`,
	}
	if err := mgr.WithConn(ctx, sid, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, ddl := range ddls {
			if _, err := conn.ExecPlain(ctx, ddl); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("初始化测试结构失败: %v", err)
	}

	dbs, err := svc.ListDatabases(ctx, sid)
	if err != nil || len(dbs) == 0 {
		t.Fatalf("ListDatabases 失败: dbs=%+v err=%v", dbs, err)
	}

	tables, err := svc.ListTables(ctx, sid, "")
	if err != nil || len(tables) != 3 {
		t.Fatalf("期望 3 个表/视图（orgs/users/active_users），实际: %+v err=%v", tables, err)
	}

	ts, err := svc.IntrospectTable(ctx, sid, "", "users")
	if err != nil {
		t.Fatalf("IntrospectTable(users) 失败: %v", err)
	}
	if len(ts.Columns) != 4 || len(ts.PrimaryKey) != 1 || ts.PrimaryKey[0] != "id" {
		t.Fatalf("列或主键自省异常: cols=%d pk=%v", len(ts.Columns), ts.PrimaryKey)
	}
	if len(ts.Indexes) != 1 || !ts.Indexes[0].Unique || ts.Indexes[0].Name != "idx_users_email" {
		t.Fatalf("索引自省异常: %+v", ts.Indexes)
	}
	if len(ts.ForeignKeys) != 1 || ts.ForeignKeys[0].RefTable != "orgs" || ts.ForeignKeys[0].OnDelete != "CASCADE" {
		t.Fatalf("外键自省异常: %+v", ts.ForeignKeys)
	}
	if len(ts.Triggers) != 1 || ts.Triggers[0].Name != "trg_users_ins" {
		t.Fatalf("触发器自省异常: %+v", ts.Triggers)
	}

	src, err := svc.GetObjectSource(ctx, sid, ObjectView, "", "active_users")
	if err != nil || !strings.Contains(src, "CREATE VIEW active_users") {
		t.Fatalf("GetObjectSource(view) 异常: src=%q err=%v", src, err)
	}
}

func TestNormalizePGFormatType(t *testing.T) {
	if got := normalizePGFormatType("character varying(50 char)"); got != "character varying(50)" {
		t.Fatalf("Kingbase char 后缀归一失败: %q", got)
	}
	if got := normalizePGFormatType("character(10 byte)"); got != "character(10)" {
		t.Fatalf("Kingbase byte 后缀归一失败: %q", got)
	}
}

// TestRealDatabasesCatalogMatrix 真实四库目录自省矩阵测试（自动读取本地 testenv/local.env）
func TestRealDatabasesCatalogMatrix(t *testing.T) {
	env := loadLocalEnvForCatalog()
	if len(env) == 0 {
		t.Skip("未配置真库环境变量，跳过真库目录自省测试")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, nil, 5*time.Second)
	defer mgr.CloseAll(ctx)
	svc := NewService(mgr)

	cases := []struct {
		name    string
		profile core.ConnectionProfile
		enabled bool
	}{
		{
			name:    "MySQL",
			enabled: env["TEST_MYSQL_HOST"] != "",
			profile: core.ConnectionProfile{
				Name: "cat-mysql", Driver: core.DialectMySQL,
				Host: env["TEST_MYSQL_HOST"], Port: parsePortOr(env["TEST_MYSQL_PORT"], 3306),
				Username: env["TEST_MYSQL_USER"], Password: env["TEST_MYSQL_PASSWORD"], Database: env["TEST_MYSQL_DB"],
			},
		},
		{
			name:    "PostgreSQL",
			enabled: env["TEST_PG_HOST"] != "",
			profile: core.ConnectionProfile{
				Name: "cat-pg", Driver: core.DialectPostgres,
				Host: env["TEST_PG_HOST"], Port: parsePortOr(env["TEST_PG_PORT"], 5432),
				Username: env["TEST_PG_USER"], Password: env["TEST_PG_PASSWORD"], Database: env["TEST_PG_DB"],
			},
		},
		{
			name:    "KingbaseES",
			enabled: env["TEST_KINGBASE_HOST"] != "",
			profile: core.ConnectionProfile{
				Name: "cat-kb", Driver: core.DialectKingbase,
				Host: env["TEST_KINGBASE_HOST"], Port: parsePortOr(env["TEST_KINGBASE_PORT"], 54321),
				Username: env["TEST_KINGBASE_USER"], Password: env["TEST_KINGBASE_PASSWORD"], Database: env["TEST_KINGBASE_DB"],
			},
		},
		{
			name:    "SQLServer",
			enabled: env["TEST_MSSQL_HOST"] != "",
			profile: core.ConnectionProfile{
				Name: "cat-mssql", Driver: core.DialectSQLServer,
				Host: env["TEST_MSSQL_HOST"], Port: parsePortOr(env["TEST_MSSQL_PORT"], 1433),
				Username: env["TEST_MSSQL_USER"], Password: env["TEST_MSSQL_PASSWORD"], Database: env["TEST_MSSQL_DB"],
			},
		},
	}

	for _, tc := range cases {
		if !tc.enabled {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			p := tc.profile
			opened, err := mgr.Open(ctx, session.OpenOptions{Profile: &p, Mode: session.ModeEphemeral})
			if err != nil {
				t.Fatalf("%s 建连失败: %v", tc.name, err)
			}
			defer mgr.Close(ctx, opened.SessionID)

			dbs, err := svc.ListDatabases(ctx, opened.SessionID)
			if err != nil || len(dbs) == 0 {
				t.Fatalf("%s ListDatabases 失败: len=%d err=%v", tc.name, len(dbs), err)
			}
			schemas, err := svc.ListSchemas(ctx, opened.SessionID)
			if err != nil {
				t.Fatalf("%s ListSchemas 失败: %v", tc.name, err)
			}
			tables, err := svc.ListTables(ctx, opened.SessionID, "")
			if err != nil {
				t.Fatalf("%s ListTables 失败: %v", tc.name, err)
			}
			routines, err := svc.ListRoutines(ctx, opened.SessionID, "")
			if err != nil {
				t.Fatalf("%s ListRoutines 失败: %v", tc.name, err)
			}
			t.Logf("%s 目录自省成功: dbs=%d schemas=%d tables=%d routines=%d",
				tc.name, len(dbs), len(schemas), len(tables), len(routines))

			// 若存在至少一张真实基表，实测一次 IntrospectTable 确认无 SQL/类型兼容错误
			for _, tbl := range tables {
				if tbl.Kind == KindTable {
					ts, err := svc.IntrospectTable(ctx, opened.SessionID, tbl.Schema, tbl.Name)
					if err != nil {
						t.Fatalf("%s IntrospectTable(%s.%s) 失败: %v", tc.name, tbl.Schema, tbl.Name, err)
					}
					if len(ts.Columns) == 0 {
						t.Fatalf("%s 表 %s 列清单为空", tc.name, tbl.Name)
					}
					t.Logf("%s 表 %s 自省成功: cols=%d pk=%v idx=%d fk=%d trig=%d",
						tc.name, tbl.Name, len(ts.Columns), ts.PrimaryKey, len(ts.Indexes), len(ts.ForeignKeys), len(ts.Triggers))
					break
				}
			}
		})
	}
}

func loadLocalEnvForCatalog() map[string]string {
	res := make(map[string]string)
	candidates := []string{
		filepath.Join("..", "..", "testenv", "local.env"),
	}
	if custom := strings.TrimSpace(os.Getenv("DBSTUDIO_TEST_ENV")); custom != "" {
		candidates = append([]string{custom}, candidates...)
	}
	for _, p := range candidates {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok {
				res[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		_ = f.Close()
		if len(res) > 0 {
			break
		}
	}
	return res
}

func parsePortOr(raw string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return n
	}
	return fallback
}

func TestSQLitePartialIndexIntrospection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 先测纯解析函数对字符串字面量与嵌套括号的稳健性
	cases := []struct {
		sql  string
		want string
	}{
		{
			sql:  `CREATE UNIQUE INDEX "uk_active_email" ON "users" ("email") WHERE deleted_at IS NULL`,
			want: "deleted_at IS NULL",
		},
		{
			sql:  `CREATE INDEX idx_note ON items ("where_col") WHERE (status = 'where' AND score > 0);`,
			want: "(status = 'where' AND score > 0)",
		},
		{
			sql:  `CREATE INDEX idx_plain ON users (name)`,
			want: "",
		},
	}
	for _, tc := range cases {
		if got := extractSQLiteIndexWhere(tc.sql); got != tc.want {
			t.Fatalf("extractSQLiteIndexWhere(%q) = %q, want %q", tc.sql, got, tc.want)
		}
	}

	// 再测真实 SQLite 内存库自省还原条件索引 WHERE 谓词
	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, nil, 0)
	svc := NewService(mgr)

	opened, err := mgr.Open(ctx, session.OpenOptions{
		Profile: &core.ConnectionProfile{Name: "mem-idx", Driver: core.DialectSQLite, FilePath: ":memory:"},
		Mode:    session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer mgr.Close(ctx, opened.SessionID)

	err = mgr.WithConn(ctx, opened.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, stmt := range []string{
			`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL, deleted_at TEXT)`,
			`CREATE UNIQUE INDEX uk_users_active_email ON users (email) WHERE deleted_at IS NULL`,
		} {
			if _, e := conn.ExecPlain(ctx, stmt); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("初始化 SQLite 测试表失败: %v", err)
	}

	ts, err := svc.IntrospectTable(ctx, opened.SessionID, "", "users")
	if err != nil {
		t.Fatalf("IntrospectTable 失败: %v", err)
	}
	if len(ts.Indexes) != 1 {
		t.Fatalf("期望自省出 1 个二级索引，实际 %+v", ts.Indexes)
	}
	if ts.Indexes[0].Name != "uk_users_active_email" || !ts.Indexes[0].Unique || ts.Indexes[0].Where != "deleted_at IS NULL" {
		t.Fatalf("条件索引自省结果不符预期: %+v", ts.Indexes[0])
	}
}

func TestPGPartitionAndStorageParsers(t *testing.T) {
	// 1. 存储参数解析
	opts := parsePGStorageOptions("fillfactor=80\x1fautovacuum_enabled=true")
	if len(opts) != 2 || opts[0].Key != "fillfactor" || opts[0].Value != "80" || opts[1].Key != "autovacuum_enabled" || opts[1].Value != "true" {
		t.Fatalf("parsePGStorageOptions 结果不符: %+v", opts)
	}

	// 2. 分区键解析
	strat, expr := parsePGPartitionKeyDef("RANGE (insert_time)")
	if strat != "RANGE" || expr != "insert_time" {
		t.Fatalf("parsePGPartitionKeyDef(RANGE) = (%q, %q)", strat, expr)
	}
	strat2, expr2 := parsePGPartitionKeyDef("HASH (tenant_id, date_trunc('month', created_at))")
	if strat2 != "HASH" || expr2 != "tenant_id, date_trunc('month', created_at)" {
		t.Fatalf("parsePGPartitionKeyDef(HASH) = (%q, %q)", strat2, expr2)
	}

	// 3. 分区边界解析（RANGE / LIST / HASH / DEFAULT）
	kind, rf, rt, lv, hm, hr := parsePGPartitionBound("FOR VALUES FROM ('2026-01-01 00:00:00') TO ('2026-02-01 00:00:00')")
	if kind != "range" || rf != "'2026-01-01 00:00:00'" || rt != "'2026-02-01 00:00:00'" {
		t.Fatalf("RANGE 解析不符: kind=%q from=%q to=%q", kind, rf, rt)
	}

	kind, rf, rt, lv, hm, hr = parsePGPartitionBound("FOR VALUES IN ('CN', 'US', 'TO (test)')")
	if kind != "list" || lv != "'CN', 'US', 'TO (test)'" {
		t.Fatalf("LIST 解析不符: kind=%q list=%q", kind, lv)
	}

	kind, rf, rt, lv, hm, hr = parsePGPartitionBound("FOR VALUES WITH (modulus 4, remainder 2)")
	if kind != "hash" || hm != 4 || hr != 2 {
		t.Fatalf("HASH 解析不符: kind=%q mod=%d rem=%d", kind, hm, hr)
	}

	kind, _, _, _, _, _ = parsePGPartitionBound("DEFAULT")
	if kind != "default" {
		t.Fatalf("DEFAULT 解析不符: kind=%q", kind)
	}
}

func TestSQLiteGeneratedColumnIntrospection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, nil, 0)
	svc := NewService(mgr)

	opened, err := mgr.Open(ctx, session.OpenOptions{
		Profile: &core.ConnectionProfile{Name: "mem-gen", Driver: core.DialectSQLite, FilePath: ":memory:"},
		Mode:    session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer mgr.Close(ctx, opened.SessionID)

	err = mgr.WithConn(ctx, opened.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		_, e := conn.ExecPlain(ctx, `CREATE TABLE orders (
			id INTEGER PRIMARY KEY,
			price REAL NOT NULL,
			qty INTEGER NOT NULL,
			total REAL GENERATED ALWAYS AS (price * qty) STORED,
			tag TEXT GENERATED ALWAYS AS ('#' || CAST(id AS TEXT)) VIRTUAL
		)`)
		return e
	})
	if err != nil {
		t.Fatalf("创建 SQLite 生成列表失败: %v", err)
	}

	ts, err := svc.IntrospectTable(ctx, opened.SessionID, "", "orders")
	if err != nil {
		t.Fatalf("IntrospectTable 失败: %v", err)
	}
	var foundTotal, foundTag bool
	for _, c := range ts.Columns {
		if c.Name == "total" {
			foundTotal = true
			if c.GeneratedExpr != "price * qty" || !c.GeneratedStored {
				t.Fatalf("STORED 生成列自省不符: %+v", c)
			}
		}
		if c.Name == "tag" {
			foundTag = true
			if c.GeneratedExpr != "'#' || CAST(id AS TEXT)" || c.GeneratedStored {
				t.Fatalf("VIRTUAL 生成列自省不符: %+v", c)
			}
		}
	}
	if !foundTotal || !foundTag {
		t.Fatalf("未完整自省出生成列: %+v", ts.Columns)
	}
}
