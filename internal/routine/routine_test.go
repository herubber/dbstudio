package routine

import (
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
)

func TestBuildTemplateVersionAwareness(t *testing.T) {
	// PG 9.6 不支持 CREATE PROCEDURE，应自动降级生成 FUNCTION 并附带版本提示
	pg9 := BuildTemplate(core.DialectPostgres, "PostgreSQL 9.6.24", catalog.KindProcedure, "public", "sp_demo")
	if !strings.Contains(pg9.Source, "CREATE OR REPLACE FUNCTION") {
		t.Fatalf("PG 9.6 应降级为 FUNCTION 模板，实际: %s", pg9.Source)
	}
	if len(pg9.VersionNotes) == 0 || !strings.Contains(pg9.VersionNotes[0], "9") {
		t.Fatalf("PG 9.6 应输出版本差异提示，实际: %v", pg9.VersionNotes)
	}

	// PG 16 支持 CREATE OR REPLACE PROCEDURE
	pg16 := BuildTemplate(core.DialectPostgres, "PostgreSQL 16.4", catalog.KindProcedure, "public", "sp_demo")
	if !strings.Contains(pg16.Source, "CREATE OR REPLACE PROCEDURE") {
		t.Fatalf("PG 16 应生成 PROCEDURE 模板，实际: %s", pg16.Source)
	}

	// MSSQL 2014 (< 2016 SP1) 不支持 CREATE OR ALTER
	ms14 := BuildTemplate(core.DialectSQLServer, "Microsoft SQL Server 2014 - 12.0.2000", catalog.KindProcedure, "dbo", "sp_calc")
	if strings.Contains(ms14.Source, "CREATE OR ALTER") {
		t.Fatalf("SQL Server 2014 不应生成 CREATE OR ALTER，实际: %s", ms14.Source)
	}

	// MSSQL 2022 支持 CREATE OR ALTER
	ms22 := BuildTemplate(core.DialectSQLServer, "Microsoft SQL Server 2022 (RTM)", catalog.KindProcedure, "dbo", "sp_calc")
	if !strings.Contains(ms22.Source, "CREATE OR ALTER PROCEDURE") {
		t.Fatalf("SQL Server 2022 应生成 CREATE OR ALTER，实际: %s", ms22.Source)
	}

	// MySQL 模板应带 DELIMITER
	my := BuildTemplate(core.DialectMySQL, "8.0.39", catalog.KindProcedure, "app", "sp_sum")
	if !strings.Contains(my.Source, "DELIMITER $$") {
		t.Fatalf("MySQL 模板应包含 DELIMITER，实际: %s", my.Source)
	}

	// Oracle 与达梦模板应包含 DBMS_OUTPUT
	ora := BuildTemplate(core.DialectOracle, "Oracle Database 23ai", catalog.KindProcedure, "HR", "SP_TEST")
	if !strings.Contains(ora.Source, "DBMS_OUTPUT.PUT_LINE") {
		t.Fatalf("Oracle 模板应包含 DBMS_OUTPUT，实际: %s", ora.Source)
	}
}

func TestPositionAndPGDiagnosticMapping(t *testing.T) {
	src := "CREATE OR REPLACE FUNCTION demo(a int)\nRETURNS int LANGUAGE plpgsql AS $$\nBEGIN\n  x := 1;\n  RETURN a;\nEND;\n$$;"
	// 测试按字符偏移换算行列
	line, col := positionToLineCol(src, 40)
	if line != 2 || col != 1 {
		t.Fatalf("期望第 2 行第 1 列，实际 line=%d col=%d", line, col)
	}

	// 测试 PL/pgSQL 体内相对行号映射到完整源码行号
	diags := extractCompileDiagnostics(core.DialectPostgres, src, query.StatementSpan{SQL: src, StartLine: 1}, &core.DbError{
		Code:     core.CodeDBServer,
		SQLState: "42601",
		Message:  `"x" is not a known variable`,
		Where:    "PL/pgSQL function demo(integer) line 2 at assignment",
		Line:     2,
	})
	if len(diags) != 1 {
		t.Fatalf("应返回 1 条诊断，实际 %d", len(diags))
	}
	// AS $$ 在第 2 行，体内第 1 行是第 3 行 (BEGIN)，体内第 2 行是第 4 行 (x := 1;)
	if diags[0].Line != 4 {
		t.Fatalf("期望映射到第 4 行，实际第 %d 行", diags[0].Line)
	}
}

func TestFormatParamLiteral(t *testing.T) {
	if got := formatParamLiteral(core.DialectPostgres, ParamInput{Name: "a", Type: "integer", Value: "42"}); got != "42" {
		t.Fatalf("整数参数格式化异常: %s", got)
	}
	if got := formatParamLiteral(core.DialectPostgres, ParamInput{Name: "s", Type: "text", Value: "O'Reilly"}); got != "'O''Reilly'" {
		t.Fatalf("字符串单引号转义异常: %s", got)
	}
	if got := formatParamLiteral(core.DialectSQLServer, ParamInput{Name: "@name", Type: "nvarchar", Value: "中文"}); got != "N'中文'" {
		t.Fatalf("MSSQL NVARCHAR 应带 N 前缀: %s", got)
	}
	if got := formatParamLiteral(core.DialectMySQL, ParamInput{Name: "p", Type: "int", IsNull: true}); got != "NULL" {
		t.Fatalf("NULL 参数应渲染为 NULL: %s", got)
	}
	if got := formatParamLiteral(core.DialectPostgres, ParamInput{Name: "p", Type: "int", Value: "1; DROP TABLE t;"}); got != "'1; DROP TABLE t;'" {
		t.Fatalf("非法数值输入应降级为转义字符串以防注入: %s", got)
	}
}

func TestSplitRoutineCompileStatements(t *testing.T) {
	ora := "CREATE OR REPLACE PROCEDURE sp_a AS\nBEGIN\n  NULL;\n  NULL;\nEND;\n/"
	if sp := splitRoutineCompileStatements(core.DialectOracle, ora); len(sp) != 1 || !strings.Contains(sp[0].SQL, "END;") {
		t.Fatalf("Oracle PL/SQL 应保留为单条完整语句: %+v", sp)
	}
	ms := "CREATE OR ALTER PROCEDURE dbo.sp_a AS\nBEGIN\n  DECLARE @x INT = 1;\n  SELECT @x;\nEND;\nGO\n"
	if sp := splitRoutineCompileStatements(core.DialectSQLServer, ms); len(sp) != 1 || !strings.Contains(sp[0].SQL, "SELECT @x;") {
		t.Fatalf("MSSQL T-SQL 应保留为单条完整语句: %+v", sp)
	}
	sq := "CREATE TRIGGER t1 AFTER INSERT ON items BEGIN UPDATE items SET updated = 1 WHERE id = NEW.id; END;"
	if sp := splitRoutineCompileStatements(core.DialectSQLite, sq); len(sp) != 1 {
		t.Fatalf("SQLite 触发器应保留为单条语句: %+v", sp)
	}
	my := "DROP PROCEDURE IF EXISTS sp_a;\nDELIMITER $$\nCREATE PROCEDURE sp_a()\nBEGIN\n  SET @x = 1;\n  SELECT @x;\nEND$$\nDELIMITER ;"
	if sp := splitRoutineCompileStatements(core.DialectMySQL, my); len(sp) != 2 || !strings.Contains(sp[1].SQL, "SELECT @x;") {
		t.Fatalf("MySQL 带 DELIMITER 应切分为 2 条完整语句: %+v", sp)
	}
}
