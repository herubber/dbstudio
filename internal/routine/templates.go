package routine

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

// BuildTemplate 按方言与数据库版本号生成符合该方言最佳实践的存储过程/函数/触发器模板
func BuildTemplate(id core.DialectId, serverVersion string, kind catalog.RoutineKind, schema, name string) TemplateResult {
	if strings.TrimSpace(name) == "" {
		switch kind {
		case catalog.KindProcedure:
			name = "sp_new_procedure"
		case catalog.KindTrigger:
			name = "trg_new_trigger"
		default:
			name = "fn_new_function"
		}
	}
	qualified := dialect.QuoteQualified(schema, name, "", id, core.QuoteAuto)
	notes := BuildVersionNotes(id, serverVersion)

	var src string
	switch id.Family() {
	case core.FamilyPGLike:
		src = buildPGTemplate(id, serverVersion, kind, qualified, name)
	case core.FamilyMySQLLike:
		src = buildMySQLTemplate(id, serverVersion, kind, qualified, name)
	case core.FamilyOracleLike:
		src = buildOracleDMTemplate(id, kind, qualified, name)
	case core.FamilyTSQL:
		src = buildMSSQLTemplate(serverVersion, kind, qualified, name)
	case core.FamilySQLite:
		src = buildSQLiteTemplate(kind, name)
	case core.FamilyClickHouse:
		src = buildClickHouseTemplate(kind, qualified)
	default:
		src = fmt.Sprintf("-- 当前方言 %s 使用标准 SQL 程序体模板\nCREATE OR REPLACE %s %s()\nAS\nBEGIN\n    -- 在此编写业务逻辑\nEND;\n",
			id, strings.ToUpper(string(kind)), qualified)
	}

	return TemplateResult{
		Source:       src,
		Dialect:      string(id),
		VersionNotes: notes,
	}
}

// BuildVersionNotes 根据方言与服务端版本号生成准确的能力与版本差异提示
func BuildVersionNotes(id core.DialectId, serverVersion string) []string {
	notes := make([]string, 0, 3)
	verLower := strings.ToLower(serverVersion)
	switch id.Family() {
	case core.FamilyPGLike:
		major := extractMajorVersion(serverVersion, `(?i)(?:PostgreSQL|KingbaseES|openGauss|GaussDB)[^\d]*(\d+)`)
		if major > 0 && major < 11 {
			notes = append(notes, fmt.Sprintf("检测到 PG 兼容内核版本 %d（< 11）：不支持 CREATE PROCEDURE / CALL，请使用 FUNCTION 代替。", major))
		} else {
			notes = append(notes, "支持 PL/pgSQL 函数与存储过程（CALL）；支持 RAISE NOTICE 实时日志输出与 pldbgapi/dbe_pldebugger 原生断点调试。")
		}
		if id == core.DialectKingbase || strings.Contains(verLower, "kingbase") {
			notes = append(notes, "KingbaseES 同时兼容 PG PL/pgSQL 与 Oracle PL/SQL 模式，断点调试支持 pldbgapi 扩展。")
		} else if id == core.DialectOpenGauss || id == core.DialectVastbase || id == core.DialectMogDB || strings.Contains(verLower, "opengauss") {
			notes = append(notes, "openGauss 生态原生支持 dbe_pldebugger 系统调试接口。")
		}
	case core.FamilyMySQLLike:
		if id == core.DialectTiDB {
			notes = append(notes, "TiDB 当前版本不支持 MySQL 存储过程与自定义函数。")
		} else {
			notes = append(notes, "MySQL/MariaDB 编译时会自动处理 DELIMITER；注意 DDL 语句会触发隐式提交，沙箱回滚仅对纯 DML 生效。")
			notes = append(notes, "MySQL 内核无原生断点协议，调试器采用显式授权的沙箱插桩单步模式（结束自动清理临时副本）。")
			if strings.Contains(verLower, "5.7") || strings.Contains(verLower, "5.6") {
				notes = append(notes, "检测到 MySQL 5.x：创建 FUNCTION 若开启 binlog 需声明 DETERMINISTIC / READS SQL DATA。")
			}
		}
	case core.FamilyOracleLike:
		if id == core.DialectDM {
			notes = append(notes, "达梦 DM8 支持 PL/SQL 存储过程、DBMS_OUTPUT 实时拉取、ALL_ERRORS 精准编译报错与原生调试。")
		} else {
			notes = append(notes, "Oracle 支持 CREATE OR REPLACE 编译后自动拉取 ALL_ERRORS 精确行列号、DBMS_OUTPUT 输出与 DBMS_DEBUG 双会话单步调试。")
		}
	case core.FamilyTSQL:
		major := extractMajorVersion(serverVersion, `(?i)SQL Server\s+(\d{4})`)
		if major > 0 && major < 2016 {
			notes = append(notes, fmt.Sprintf("检测到 SQL Server %d（< 2016 SP1）：不支持 CREATE OR ALTER，请使用 ALTER 或先 DROP 再 CREATE。", major))
		} else {
			notes = append(notes, "支持 CREATE OR ALTER（SQL Server 2016 SP1+）、OUTPUT 参数与多结果集试跑、PRINT 实时消息捕获。")
		}
		notes = append(notes, "微软官方自 SSMS 18 起已废弃 T-SQL 远程调试协议，推荐使用事务沙箱回滚 + PRINT 实时日志排查。")
	case core.FamilySQLite:
		notes = append(notes, "SQLite 引擎不支持服务端存储过程，仅支持 TRIGGER（触发器）。")
	case core.FamilyClickHouse:
		notes = append(notes, "ClickHouse 仅支持表达式型 SQL User Defined Function（CREATE OR REPLACE FUNCTION name AS (x) -> expr）。")
	}
	return notes
}

func buildPGTemplate(id core.DialectId, serverVersion string, kind catalog.RoutineKind, qualified, name string) string {
	major := extractMajorVersion(serverVersion, `(?i)(?:PostgreSQL|KingbaseES|openGauss|GaussDB)[^\d]*(\d+)`)
	if kind == catalog.KindProcedure && (major == 0 || major >= 11) {
		return fmt.Sprintf(`CREATE OR REPLACE PROCEDURE %s(
    IN p_input INTEGER,
    INOUT p_total INTEGER DEFAULT 0
)
LANGUAGE plpgsql
AS $$
DECLARE
    v_step INTEGER := 1;
BEGIN
    RAISE NOTICE '开始执行过程 %s: p_input=%%, p_total=%%', p_input, p_total;
    p_total := COALESCE(p_total, 0) + COALESCE(p_input, 0) + v_step;
    RAISE NOTICE '计算完成: p_total=%%', p_total;
END;
$$;
`, qualified, name)
	}
	if kind == catalog.KindTrigger {
		return fmt.Sprintf(`-- 第一步：创建触发器函数
CREATE OR REPLACE FUNCTION %s_fn()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    -- 在此编写触发逻辑，例如：NEW.updated_at := NOW();
    RETURN NEW;
END;
$$;

-- 第二步：绑定到目标表（请替换 your_table）
-- CREATE TRIGGER %s
--     BEFORE UPDATE ON your_table
--     FOR EACH ROW
--     EXECUTE FUNCTION %s_fn();
`, qualified, name, qualified)
	}
	_ = id
	return fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s(
    p_a INTEGER,
    p_b INTEGER DEFAULT 1
)
RETURNS INTEGER
LANGUAGE plpgsql
AS $$
DECLARE
    v_sum INTEGER;
BEGIN
    v_sum := COALESCE(p_a, 0) + COALESCE(p_b, 0);
    RAISE NOTICE '函数 %s 计算结果: v_sum=%%', v_sum;
    RETURN v_sum;
END;
$$;
`, qualified, name)
}

func buildMySQLTemplate(id core.DialectId, serverVersion string, kind catalog.RoutineKind, qualified, name string) string {
	_ = id
	_ = serverVersion
	if kind == catalog.KindProcedure {
		return fmt.Sprintf(`DROP PROCEDURE IF EXISTS %s;
DELIMITER $$
CREATE PROCEDURE %s(
    IN p_input INT,
    OUT p_result INT
)
BEGIN
    DECLARE v_factor INT DEFAULT 2;
    SET p_result = IFNULL(p_input, 0) * v_factor;
    SELECT p_input AS input_val, p_result AS output_val;
END$$
DELIMITER ;
`, qualified, qualified)
	}
	if kind == catalog.KindTrigger {
		return fmt.Sprintf(`DROP TRIGGER IF EXISTS %s;
DELIMITER $$
CREATE TRIGGER %s
BEFORE INSERT ON your_table
FOR EACH ROW
BEGIN
    -- 示例：SET NEW.created_at = NOW();
END$$
DELIMITER ;
`, qualified, qualified)
	}
	return fmt.Sprintf(`DROP FUNCTION IF EXISTS %s;
DELIMITER $$
CREATE FUNCTION %s(
    p_a INT,
    p_b INT
)
RETURNS INT
DETERMINISTIC
NO SQL
BEGIN
    DECLARE v_sum INT DEFAULT 0;
    SET v_sum = IFNULL(p_a, 0) + IFNULL(p_b, 0);
    RETURN v_sum;
END$$
DELIMITER ;
`, qualified, qualified)
}

func buildOracleDMTemplate(id core.DialectId, kind catalog.RoutineKind, qualified, name string) string {
	_ = id
	if kind == catalog.KindProcedure {
		return fmt.Sprintf(`CREATE OR REPLACE PROCEDURE %s (
    p_input  IN  NUMBER,
    p_result OUT NUMBER
) AS
    v_step NUMBER := 10;
BEGIN
    p_result := NVL(p_input, 0) + v_step;
    DBMS_OUTPUT.PUT_LINE('过程 %s 执行完成, p_result=' || p_result);
END;
`, qualified, name)
	}
	if kind == catalog.KindTrigger {
		return fmt.Sprintf(`CREATE OR REPLACE TRIGGER %s
BEFORE INSERT OR UPDATE ON your_table
FOR EACH ROW
BEGIN
    -- 在此编写触发逻辑，例如：:NEW.UPDATED_AT := SYSDATE;
    NULL;
END;
`, qualified)
	}
	return fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s (
    p_a IN NUMBER,
    p_b IN NUMBER DEFAULT 1
) RETURN NUMBER AS
    v_sum NUMBER;
BEGIN
    v_sum := NVL(p_a, 0) + NVL(p_b, 0);
    DBMS_OUTPUT.PUT_LINE('函数 %s 计算结果=' || v_sum);
    RETURN v_sum;
END;
`, qualified, name)
}

func buildMSSQLTemplate(serverVersion string, kind catalog.RoutineKind, qualified, name string) string {
	major := extractMajorVersion(serverVersion, `(?i)SQL Server\s+(\d{4})`)
	createKw := "CREATE OR ALTER"
	if major > 0 && major < 2016 {
		createKw = "CREATE"
	}
	if kind == catalog.KindProcedure {
		return fmt.Sprintf(`%s PROCEDURE %s
    @p_input INT,
    @p_result INT OUTPUT
AS
BEGIN
    SET NOCOUNT ON;
    DECLARE @v_factor INT = 2;
    SET @p_result = ISNULL(@p_input, 0) * @v_factor;
    PRINT N'过程 %s 计算完成，结果=' + CAST(@p_result AS NVARCHAR(32));
    SELECT @p_input AS input_val, @p_result AS output_val;
    RETURN 0;
END;
`, createKw, qualified, name)
	}
	if kind == catalog.KindTrigger {
		return fmt.Sprintf(`%s TRIGGER %s
ON dbo.your_table
AFTER INSERT, UPDATE
AS
BEGIN
    SET NOCOUNT ON;
    -- 在此编写触发器逻辑
END;
`, createKw, qualified)
	}
	return fmt.Sprintf(`%s FUNCTION %s (
    @p_a INT,
    @p_b INT
)
RETURNS INT
AS
BEGIN
    DECLARE @v_sum INT;
    SET @v_sum = ISNULL(@p_a, 0) + ISNULL(@p_b, 0);
    RETURN @v_sum;
END;
`, createKw, qualified)
}

func buildSQLiteTemplate(kind catalog.RoutineKind, name string) string {
	if kind == catalog.KindTrigger {
		return fmt.Sprintf(`CREATE TRIGGER IF NOT EXISTS "%s"
AFTER INSERT ON "your_table"
FOR EACH ROW
BEGIN
    -- 在此编写触发逻辑
    SELECT 1;
END;
`, name)
	}
	return fmt.Sprintf("-- SQLite 不支持服务端存储过程/SQL 函数，仅支持 TRIGGER（触发器）\nCREATE TRIGGER IF NOT EXISTS \"%s\"\nAFTER INSERT ON \"your_table\"\nFOR EACH ROW\nBEGIN\n    SELECT 1;\nEND;\n", name)
}

func buildClickHouseTemplate(kind catalog.RoutineKind, qualified string) string {
	if kind != catalog.KindFunction {
		return fmt.Sprintf("-- ClickHouse 仅支持 SQL UDF 函数\nCREATE OR REPLACE FUNCTION %s AS (a, b) -> a + b;\n", qualified)
	}
	return fmt.Sprintf("CREATE OR REPLACE FUNCTION %s AS (a, b) -> a + b;\n", qualified)
}

func extractMajorVersion(ver, pattern string) int {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return 0
	}
	if m := re.FindStringSubmatch(ver); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 0
}
