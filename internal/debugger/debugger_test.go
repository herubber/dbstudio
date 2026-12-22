package debugger

import (
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/routine"
)

func TestComputePGBodyOffset(t *testing.T) {
	full := `CREATE OR REPLACE FUNCTION public.calc(p_a integer, p_b integer)
 RETURNS integer
 LANGUAGE plpgsql
AS $function$
DECLARE
    v_sum integer := 0;
BEGIN
    v_sum := p_a + p_b;
    RETURN v_sum;
END;
$function$`

	body := "\nDECLARE\n    v_sum integer := 0;\nBEGIN\n    v_sum := p_a + p_b;\n    RETURN v_sum;\nEND;\n"
	offset := computePGBodyOffset(full, body)
	// full 第 4 行结尾是 AS $function$，紧跟换行，body[0]='\n' 在第 4 行末尾 -> body 第 2 行(DECLARE) 应映射到第 5 行
	// 因此 offset 应为 4（bodyLine 2 + 4 - 1 = 5）
	if offset != 4 {
		t.Fatalf("期望 bodyOffset=4，实际=%d", offset)
	}
	// 验证 body 第 5 行 (v_sum := p_a + p_b;) -> 5 + 4 - 1 = 第 8 行
	editorLine := 5 + offset - 1
	lines := strings.Split(full, "\n")
	if !strings.Contains(lines[editorLine-1], "v_sum := p_a + p_b;") {
		t.Fatalf("行号映射不匹配，第 %d 行内容为: %q", editorLine, lines[editorLine-1])
	}
}

func TestInstrumentMySQLProcedureAndFunction(t *testing.T) {
	procSrc := `DROP PROCEDURE IF EXISTS app.sp_demo;
DELIMITER $$
CREATE PROCEDURE app.sp_demo(IN p_x INT, OUT p_y INT)
BEGIN
    DECLARE v_tmp INT DEFAULT 10;
    DECLARE v_sum INT DEFAULT 0;
    SET v_sum = p_x + v_tmp;
    IF v_sum > 20 THEN
        SET p_y = v_sum * 2;
    ELSE
        SET p_y = v_sum;
    END IF;
END$$
DELIMITER ;`

	ddl, vars, err := instrumentMySQLRoutine(
		procSrc,
		"`app`.`__dbstudio_dbg_run_abc`",
		"`app`.`__dbstudio_dbg_step_abc`",
		false,
		[]routine.ParamInput{
			{Name: "p_x", Type: "int", Mode: "IN"},
			{Name: "p_y", Type: "int", Mode: "OUT"},
		},
		"",
	)
	if err != nil {
		t.Fatalf("插桩存储过程失败: %v", err)
	}
	// 验证 DECLARE 区域之前没有插入 CALL
	declPos := strings.Index(ddl, "DECLARE v_sum")
	firstCallPos := strings.Index(ddl, "CALL `app`.`__dbstudio_dbg_step_abc`")
	if firstCallPos < 0 || firstCallPos < declPos {
		t.Fatalf("探针 CALL 不应出现在 DECLARE 之前:\n%s", ddl)
	}
	// 验证提取了 4 个变量（p_x, p_y, v_tmp, v_sum）
	if len(vars) != 4 {
		t.Fatalf("期望提取 4 个变量，实际 %d: %+v", len(vars), vars)
	}
	// 验证 ELSE 前未被插入 CALL
	if strings.Contains(ddl, "CALL `app`.`__dbstudio_dbg_step_abc`(10,") {
		t.Fatalf("不应在 ELSE 行前插桩:\n%s", ddl)
	}

	// 测试 MySQL FUNCTION 包装成带 OUT __dbstudio_ret 的存储过程
	fnSrc := `CREATE FUNCTION app.fn_double(p_n INT)
RETURNS INT
DETERMINISTIC
BEGIN
    DECLARE v_r INT;
    SET v_r = p_n * 2;
    RETURN v_r;
END`
	fnDDL, _, err := instrumentMySQLRoutine(
		fnSrc,
		"`app`.`__dbstudio_dbg_run_fn`",
		"`app`.`__dbstudio_dbg_step_fn`",
		true,
		[]routine.ParamInput{{Name: "p_n", Type: "int", Mode: "IN"}},
		"INT",
	)
	if err != nil {
		t.Fatalf("插桩自定义函数失败: %v", err)
	}
	if !strings.Contains(fnDDL, "OUT __dbstudio_ret INT") || !strings.Contains(fnDDL, "SET __dbstudio_ret = v_r;") || !strings.Contains(fnDDL, "LEAVE __dbstudio_fn_body;") {
		t.Fatalf("FUNCTION 包装改写不符合预期:\n%s", fnDDL)
	}
}

func TestParseMySQLVarsJSONAndOracleVarExtract(t *testing.T) {
	vars := parseMySQLVarsJSON(`{"p_x": 15, "v_tmp": 10, "p_y": null}`, []mysqlVarDecl{
		{Name: "p_x", Type: "INT", Class: "A"},
		{Name: "p_y", Type: "INT", Class: "A"},
		{Name: "v_tmp", Type: "INT", Class: "L"},
	})
	if len(vars) != 3 {
		t.Fatalf("期望 3 个变量，实际 %d", len(vars))
	}
	foundNull := false
	for _, v := range vars {
		if v.Name == "p_y" && v.IsNull {
			foundNull = true
		}
	}
	if !foundNull {
		t.Fatalf("p_y 应标记 IsNull=true: %+v", vars)
	}

	oraSrc := `CREATE OR REPLACE PROCEDURE SP_DEMO(p_in IN NUMBER, p_out OUT NUMBER) AS
  v_step NUMBER := 5;
  v_msg  VARCHAR2(100);
BEGIN
  p_out := p_in + v_step;
END;`
	names := extractOracleVarNames(oraSrc, []routine.ParamInput{{Name: "p_in"}, {Name: "p_out"}})
	if len(names) != 4 {
		t.Fatalf("期望提取 4 个 Oracle 变量名，实际 %d: %v", len(names), names)
	}
}
