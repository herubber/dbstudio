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
