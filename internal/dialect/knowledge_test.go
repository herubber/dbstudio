package dialect

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestAll47DialectsHaveValidKnowledgePack(t *testing.T) {
	for _, id := range core.AllDialects {
		pack := KnowledgePackFor(id)
		if pack == nil {
			t.Fatalf("dialect %s returned nil pack", id)
		}
		if len(pack.Keywords) < 50 {
			t.Errorf("dialect %s (%s) keywords too few: %d", id, pack.PackKey, len(pack.Keywords))
		}
		if len(pack.Functions) < 30 {
			t.Errorf("dialect %s (%s) functions too few: %d", id, pack.PackKey, len(pack.Functions))
		}
		if len(pack.Snippets) < 5 {
			t.Errorf("dialect %s (%s) snippets too few: %d", id, pack.PackKey, len(pack.Snippets))
		}
	}
}

func TestInheritanceAndDialectSpecificFunctions(t *testing.T) {
	// 达梦继承 Oracle 并包含自有函数或 Oracle 基准函数
	dmPack := KnowledgePackFor(core.DialectDM)
	if dmPack.PackKey != "dm" {
		t.Fatalf("expected dm pack, got %s", dmPack.PackKey)
	}
	if FindFunctionDoc(core.DialectDM, "NVL") == nil {
		t.Errorf("DM should inherit Oracle NVL")
	}

	// Doris 继承 MySQL 且包含专属函数
	dorisPack := KnowledgePackFor(core.DialectDoris)
	if dorisPack.PackKey != "doris" {
		t.Fatalf("expected doris pack, got %s", dorisPack.PackKey)
	}
	if FindFunctionDoc(core.DialectDoris, "CONCAT") == nil {
		t.Errorf("Doris should inherit MySQL CONCAT")
	}

	// 清洗效果验证：纯运算符 AND / DIV 不应混入 MySQL 函数库
	if FindFunctionDoc(core.DialectMySQL, "AND") != nil {
		t.Errorf("AND operator should not exist in MySQL functions")
	}
	if FindFunctionDoc(core.DialectMySQL, "DIV") != nil {
		t.Errorf("DIV operator should not exist in MySQL functions")
	}
}

func TestVersionParsingAndCompatGating(t *testing.T) {
	cases := []struct {
		dialect core.DialectId
		raw     string
		short   string
	}{
		{core.DialectMySQL, "5.7.44-log", "5.7"},
		{core.DialectMySQL, "8.0.36", "8.0"},
		{core.DialectTiDB, "8.0.11-TiDB-v7.5.1", "7.5"},
		{core.DialectPostgres, "PostgreSQL 16.4 on x86_64", "16.4"},
		{core.DialectKingbase, "KingbaseES V008R006C008B0014", "V8R6"},
		{core.DialectSQLServer, "Microsoft SQL Server 2019 (RTM) - 15.0.2000.5", "2019"},
		{core.DialectSQLServer, "13.0.5026.0", "2016"},
		{core.DialectOracle, "Oracle Database 19c Enterprise Edition Release 19.0.0.0.0", "19"},
		{core.DialectDM, "DM Database Server 64 V8", "8"},
		{core.DialectSQLite, "3.45.2", "3.45.2"},
	}

	for _, tc := range cases {
		v, ok := ParseServerVersion(tc.dialect, tc.raw)
		if !ok {
			t.Fatalf("ParseServerVersion(%s, %q) failed", tc.dialect, tc.raw)
		}
		if got := v.DisplayShort(tc.dialect); got != tc.short {
			t.Errorf("DisplayShort(%s, %q) = %q, want %q", tc.dialect, tc.raw, got, tc.short)
		}
	}

	// MySQL 5.7 调用 8.0 窗口函数 ROW_NUMBER / DENSE_RANK 应触发 RequiresNewer
	eval57 := EvaluatePackForVersion(core.DialectMySQL, "5.7.44")
	var foundDenseRank *EvaluatedFunctionDoc
	for i := range eval57.Functions {
		if eval57.Functions[i].Name == "DENSE_RANK" {
			foundDenseRank = &eval57.Functions[i]
			break
		}
	}
	if foundDenseRank == nil {
		t.Fatal("DENSE_RANK missing from mysql pack")
	}
	if foundDenseRank.Compat.Status != CompatRequiresNewer || !foundDenseRank.IsDeprecatedOrUnsupported {
		t.Errorf("MySQL 5.7 DENSE_RANK expected requires_newer, got %+v", foundDenseRank.Compat)
	}
	if foundDenseRank.VersionNote == "" {
		t.Errorf("expected non-empty VersionNote for unsupported MySQL 5.7 DENSE_RANK")
	}

	// MySQL 8.0.36 下应完全支持
	eval80 := EvaluatePackForVersion(core.DialectMySQL, "8.0.36")
	for i := range eval80.Functions {
		if eval80.Functions[i].Name == "DENSE_RANK" {
			if eval80.Functions[i].Compat.Status != CompatSupported {
				t.Errorf("MySQL 8.0 DENSE_RANK expected supported, got %+v", eval80.Functions[i].Compat)
			}
		}
	}
}

func TestExternalKnowledgeHotOverlay(t *testing.T) {
	dir := t.TempDir()
	customJSON := `{
		"extends": "mysql",
		"functions": [
			{
				"name": "CUSTOM_CORP_HASH",
				"category": "crypto",
				"summary": "企业自定义哈希函数",
				"overloads": [
					{"signature": "CUSTOM_CORP_HASH(val)", "insert_text": "CUSTOM_CORP_HASH(${1:val})", "params": [{"name": "val", "desc": "输入值"}]}
				]
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "mysql.json"), []byte(customJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadExternalKnowledgeDir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = LoadExternalKnowledgeDir("") }()

	fn := FindFunctionDoc(core.DialectMySQL, "custom_corp_hash")
	if fn == nil || fn.Summary != "企业自定义哈希函数" {
		t.Fatalf("expected external overlay function, got %+v", fn)
	}
}
