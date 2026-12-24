package dialect

import (
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestSpecCoversAll47Dialects(t *testing.T) {
	specs := AllSpecs()
	if len(specs) != 47 {
		t.Fatalf("期望 47 个方言规格，实际 %d", len(specs))
	}
	for _, s := range specs {
		if s.Label == "" || s.Category == "" {
			t.Fatalf("方言 %s 缺少显示名或分类", s.ID)
		}
		if s.Family != s.ID.Family() {
			t.Fatalf("方言 %s 血缘不一致: spec=%s core=%s", s.ID, s.Family, s.ID.Family())
		}
	}
}

func TestQuoteIdentAndQualified(t *testing.T) {
	cases := []struct {
		name    string
		dialect core.DialectId
		mode    core.QuoteMode
		want    string
	}{
		{"SELECT", core.DialectMySQL, core.QuoteAuto, "`SELECT`"},
		{"order", core.DialectMySQL, core.QuoteAuto, "`order`"},
		{"users", core.DialectMySQL, core.QuoteAuto, "users"},
		{"users", core.DialectMySQL, core.QuoteAlways, "`users`"},
		{"SELECT", core.DialectMySQL, core.QuoteNever, "SELECT"},
		{"a`b", core.DialectMySQL, core.QuoteAlways, "`a``b`"},
		{"UserName", core.DialectPostgres, core.QuoteAuto, `"UserName"`},
		{"username", core.DialectPostgres, core.QuoteAuto, "username"},
		{"myCol", core.DialectOracle, core.QuoteAuto, `"myCol"`},
		{"MYCOL", core.DialectOracle, core.QuoteAuto, "MYCOL"},
		{"a]b", core.DialectSQLServer, core.QuoteAlways, "[a]]b]"},
		{"123abc", core.DialectKingbase, core.QuoteAuto, `"123abc"`},
	}
	for _, tc := range cases {
		got := QuoteIdent(tc.name, tc.dialect, tc.mode)
		if got != tc.want {
			t.Errorf("QuoteIdent(%q, %s, %s) = %q, want %q", tc.name, tc.dialect, tc.mode, got, tc.want)
		}
	}

	q := QuoteQualified("shop", "order", "amount", core.DialectMySQL, core.QuoteAuto)
	if q != "shop.`order`.amount" {
		t.Fatalf("QuoteQualified 异常: %q", q)
	}
}

func TestReservedKeywordQuotingForMSSQLOracleSQLite(t *testing.T) {
	cases := []struct {
		name    string
		dialect core.DialectId
		want    string
	}{
		// SQL Server 核心保留字（如业务表常见的 User）
		{"User", core.DialectSQLServer, "[User]"},
		{"File", core.DialectSQLServer, "[File]"},
		{"Top", core.DialectSQLServer, "[Top]"},
		{"Percent", core.DialectSQLServer, "[Percent]"},
		{"Plan", core.DialectSQLServer, "[Plan]"},
		{"Public", core.DialectSQLServer, "[Public]"},
		{"Rule", core.DialectSQLServer, "[Rule]"},
		{"Option", core.DialectSQLServer, "[Option]"},
		{"TopUser", core.DialectSQLServer, "TopUser"},
		// Oracle / DM 官方保留字
		{"USER", core.DialectOracle, `"USER"`},
		{"LEVEL", core.DialectOracle, `"LEVEL"`},
		{"COMMENT", core.DialectOracle, `"COMMENT"`},
		{"MODE", core.DialectOracle, `"MODE"`},
		{"SIZE", core.DialectOracle, `"SIZE"`},
		{"USER", core.DialectDM, `"USER"`},
		{"DOMAIN", core.DialectDM, `"DOMAIN"`},
		// SQLite 官方保留字
		{"abort", core.DialectSQLite, `"abort"`},
		{"vacuum", core.DialectSQLite, `"vacuum"`},
		{"pragma", core.DialectSQLite, `"pragma"`},
	}
	for _, tc := range cases {
		got := QuoteIdent(tc.name, tc.dialect, core.QuoteAuto)
		if got != tc.want {
			t.Errorf("QuoteIdent(%q, %s, auto) = %q, want %q", tc.name, tc.dialect, got, tc.want)
		}
	}

	if got := QuoteQualified("dbo", "User", "", core.DialectSQLServer, core.QuoteAuto); got != "dbo.[User]" {
		t.Fatalf("MSSQL dbo.User 自动引号异常: %q", got)
	}
	if got := QuoteQualified("dbo", "User", "", core.DialectSQLServer, core.QuoteAlways); got != "[dbo].[User]" {
		t.Fatalf("MSSQL dbo.User 强制引号异常: %q", got)
	}
}

func TestPaginationAllSyntaxes(t *testing.T) {
	got, ok := SpecFor(core.DialectMySQL).Paginate("SELECT * FROM t ORDER BY id;", 20, 51)
	if !ok || got != "SELECT * FROM t ORDER BY id LIMIT 51 OFFSET 20" {
		t.Fatalf("MySQL 分页异常: ok=%v got=%q", ok, got)
	}

	got, ok = SpecFor(core.DialectSQLServer).Paginate("SELECT * FROM t ORDER BY id", 20, 51)
	if !ok || got != "SELECT * FROM t ORDER BY id OFFSET 20 ROWS FETCH NEXT 51 ROWS ONLY" {
		t.Fatalf("MSSQL 分页异常: ok=%v got=%q", ok, got)
	}

	got, ok = SpecFor(core.DialectOracle).Paginate("SELECT * FROM emp", 10, 20)
	if !ok || !strings.Contains(got, "ROWNUM <= 30") || !strings.Contains(got, "> 10") {
		t.Fatalf("Oracle 分页异常: ok=%v got=%q", ok, got)
	}

	if _, ok := SpecFor(core.DialectSybase).Paginate("SELECT a FROM t", 5, 10); ok {
		t.Fatalf("Sybase TOP 不支持非零 offset，应返回 false")
	}

	got, ok = SpecFor(core.DialectGBase8s).Paginate("select * from t", 10, 20)
	if !ok || got != "SELECT SKIP 10 FIRST 20 * from t" {
		t.Fatalf("GBase 8s 分页异常: ok=%v got=%q", ok, got)
	}

	// 无 FROM 的标量查询（如 select 1, 2;）不做非法分页改写，返回 false 交由执行器游标切片
	if _, ok := SpecFor(core.DialectSQLServer).Paginate("select 1, 2;", 0, 201); ok {
		t.Fatalf("MSSQL 无 FROM 的 select 1, 2 不应拼接 OFFSET FETCH")
	}
	if _, ok := SpecFor(core.DialectKingbase).Paginate("select 1, 2;", 0, 201); ok {
		t.Fatalf("Kingbase 无 FROM 的 select 1, 2 不应强制分页改写")
	}
	// MSSQL 带 FROM 但缺少顶层 ORDER BY 时自动补 ORDER BY (SELECT NULL)
	got, ok = SpecFor(core.DialectSQLServer).Paginate("SELECT * FROM dbo.[User]", 0, 201)
	if !ok || got != "SELECT * FROM dbo.[User] ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 201 ROWS ONLY" {
		t.Fatalf("MSSQL 无 ORDER BY 分页补全异常: ok=%v got=%q", ok, got)
	}
	// 用户已自带 LIMIT 或 TOP 时不应二次拼接分页子句
	if _, ok := SpecFor(core.DialectPostgres).Paginate("SELECT * FROM t LIMIT 10", 0, 201); ok {
		t.Fatalf("已有顶层 LIMIT 时不应二次拼接 LIMIT")
	}
	if _, ok := SpecFor(core.DialectSQLServer).Paginate("SELECT TOP 10 * FROM dbo.t", 0, 201); ok {
		t.Fatalf("已有顶层 TOP 时不应拼接 OFFSET FETCH")
	}
}

func TestEmbeddedFunctionsAndRules(t *testing.T) {
	for _, d := range []core.DialectId{
		core.DialectMySQL, core.DialectKingbase, core.DialectSQLServer,
		core.DialectDM, core.DialectSQLite, core.DialectClickHouse,
	} {
		fns := FunctionsFor(d)
		if len(fns) < 20 {
			t.Fatalf("方言 %s 加载函数过少: %d", d, len(fns))
		}
	}

	pgRules := RulesFor(core.DialectKingbase)
	if pgRules == nil {
		t.Fatalf("Kingbase 应继承 postgres 类型规则")
	}
	if m := pgRules.Match("varchar(128)"); m == nil || m.NormalizedType != "text" {
		t.Fatalf("PG varchar(128) 匹配异常: %+v", m)
	}
	if m := pgRules.Match("_int4"); m == nil || m.NormalizedType != "array" {
		t.Fatalf("PG _int4 数组匹配异常: %+v", m)
	}
	if m := pgRules.Match("geography(Point,4326)"); m == nil || m.NormalizedType != "geo" {
		t.Fatalf("PG geography 正则匹配异常: %+v", m)
	}
}

func TestSwitchSchemaSQL(t *testing.T) {
	if got := SpecFor(core.DialectPostgres).SwitchSchemaSQL("analytics"); got != `SET search_path TO "analytics", public` {
		t.Errorf("PG SwitchSchemaSQL(analytics) = %q", got)
	}
	if got := SpecFor(core.DialectPostgres).SwitchSchemaSQL("public"); got != `SET search_path TO "public"` {
		t.Errorf("PG SwitchSchemaSQL(public) = %q", got)
	}
	if got := SpecFor(core.DialectKingbase).SwitchSchemaSQL("BizSchema"); got != `SET search_path TO "BizSchema", public` {
		t.Errorf("Kingbase SwitchSchemaSQL(BizSchema) = %q", got)
	}
	if got := SpecFor(core.DialectDM).SwitchSchemaSQL("APP_USER"); got != `ALTER SESSION SET CURRENT_SCHEMA = APP_USER` {
		t.Errorf("DM SwitchSchemaSQL(APP_USER) = %q", got)
	}
	if got := SpecFor(core.DialectOracle).SwitchSchemaSQL("AppUser"); got != `ALTER SESSION SET CURRENT_SCHEMA = "AppUser"` {
		t.Errorf("Oracle SwitchSchemaSQL(AppUser) = %q", got)
	}
	if got := SpecFor(core.DialectMySQL).SwitchSchemaSQL("shop"); got != "" {
		t.Errorf("MySQL 不应生成 SwitchSchemaSQL，实际 %q", got)
	}
	if got := SpecFor(core.DialectSQLServer).SwitchSchemaSQL("dbo"); got != "" {
		t.Errorf("SQLServer 不应生成会话级 SwitchSchemaSQL，实际 %q", got)
	}
}
