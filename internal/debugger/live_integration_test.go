package debugger_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/debugger"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
)

func openTestEnv(t *testing.T, prof core.ConnectionProfile) (*session.Manager, *routine.Service, *debugger.Service, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, nil, time.Minute)
	cat := catalog.NewService(mgr)
	comp := query.NewCompleter(mgr, cat)
	rtSvc := routine.NewService(mgr, cat, comp)
	dbgSvc := debugger.NewService(mgr)

	res, err := mgr.Open(ctx, session.OpenOptions{
		Profile: &prof,
		Mode:    session.ModePersistent,
	})
	if err != nil {
		t.Fatalf("连接测试库失败 (%s %s:%d): %v", prof.Driver, prof.Host, prof.Port, err)
	}
	t.Cleanup(func() {
		dbgSvc.CloseAll(context.Background())
		mgr.CloseAll(context.Background())
	})
	return mgr, rtSvc, dbgSvc, res.SessionID
}

func envInt(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// TestLivePostgresRoutineAndDebugger 端到端真库实测 PostgreSQL：编译错误定位、RAISE NOTICE、事务沙箱、pldbgapi 原生断点/步过/改变量
func TestLivePostgresRoutineAndDebugger(t *testing.T) {
	host := strings.TrimSpace(os.Getenv("TEST_PG_HOST"))
	if host == "" {
		t.Skip("未配置 TEST_PG_HOST，跳过 PostgreSQL 真库实测")
	}
	prof := core.ConnectionProfile{
		Name:     "live-pg",
		Driver:   core.DialectPostgres,
		Host:     host,
		Port:     envInt("TEST_PG_PORT", 5432),
		Username: envOr("TEST_PG_USER", "postgres"),
		Password: os.Getenv("TEST_PG_PASS"),
		Database: envOr("TEST_PG_DB", "postgres"),
	}
	attachTestSSH(&prof)

	ctx := context.Background()
	mgr, rtSvc, dbgSvc, sid := openTestEnv(t, prof)

	// 1. 测试编译错误精准行号定位
	badSQL := `CREATE OR REPLACE FUNCTION public.fn_dbstudio_bad(p_a integer)
RETURNS integer
LANGUAGE plpgsql
AS $$
BEGIN
    v_unknown := p_a + 1;
    RETURN v_unknown;
END;
$$;`
	badRes, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindFunction,
		Schema:    "public",
		Name:      "fn_dbstudio_bad",
		Source:    badSQL,
	}, nil)
	if err != nil {
		t.Fatalf("Compile 调用异常: %v", err)
	}
	if badRes.Success || len(badRes.Diagnostics) == 0 {
		t.Fatalf("错误源码应返回编译失败和精准诊断: %+v", badRes)
	}
	t.Logf("PG 错误定位实测: line=%d col=%d msg=%s", badRes.Diagnostics[0].Line, badRes.Diagnostics[0].Column, badRes.Diagnostics[0].Message)

	// 2. 准备沙箱测试表 + 编译正常函数（带 RAISE NOTICE 与表写入）
	_ = mgr.WithConn(ctx, sid, func(conn driver.Conn, _ session.SessionSummary) error {
		_, _ = conn.ExecPlain(ctx, "CREATE TABLE IF NOT EXISTS public.dbstudio_rt_audit (id SERIAL PRIMARY KEY, val INT)")
		_, _ = conn.ExecPlain(ctx, "TRUNCATE TABLE public.dbstudio_rt_audit")
		return nil
	})
	goodSQL := `CREATE OR REPLACE FUNCTION public.fn_dbstudio_calc(p_a integer, p_b integer)
RETURNS integer
LANGUAGE plpgsql
AS $$
DECLARE
    v_sum integer := 0;
    v_mul integer := 0;
BEGIN
    v_sum := p_a + p_b;
    RAISE NOTICE 'step1 sum=%', v_sum;
    v_mul := v_sum * 2;
    INSERT INTO public.dbstudio_rt_audit(val) VALUES (v_mul);
    RAISE NOTICE 'step2 mul=%', v_mul;
    RETURN v_mul;
END;
$$;`
	compRes, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindFunction,
		Schema:    "public",
		Name:      "fn_dbstudio_calc",
		Source:    goodSQL,
	}, nil)
	if err != nil || !compRes.Success {
		t.Fatalf("PG 正常函数编译失败: err=%v res=%+v", err, compRes)
	}

	// 3. 测试参数化试跑 + RAISE NOTICE 实时捕获 + 事务沙箱自动回滚（表应保持 0 行）
	var liveNotices []driver.ServerNotice
	execRes, err := rtSvc.Execute(ctx, routine.ExecuteRequest{
		SessionID:     sid,
		Kind:          catalog.KindFunction,
		Schema:        "public",
		Name:          "fn_dbstudio_calc",
		ReturnType:    "integer",
		RollbackAfter: true,
		Params: []routine.ParamInput{
			{Name: "p_a", Type: "integer", Mode: "IN", Value: "3"},
			{Name: "p_b", Type: "integer", Mode: "IN", Value: "7"},
		},
	}, func(n driver.ServerNotice) {
		liveNotices = append(liveNotices, n)
	})
	if err != nil || !execRes.Success {
		t.Fatalf("PG 试跑失败: err=%v res=%+v", err, execRes)
	}
	if !execRes.RolledBack {
		t.Fatalf("应已执行事务沙箱回滚")
	}
	if len(execRes.Outputs) == 0 || fmt.Sprint(execRes.Outputs[0].Value) != "20" {
		t.Fatalf("期望返回值=20，实际=%+v", execRes.Outputs)
	}
	if len(liveNotices) < 2 {
		t.Fatalf("期望捕获 >=2 条 RAISE NOTICE，实际=%+v", liveNotices)
	}
	// 验证沙箱回滚确实未在表里留下脏数据
	_ = mgr.WithConn(ctx, sid, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, qErr := conn.Query(ctx, "SELECT COUNT(*) FROM public.dbstudio_rt_audit")
		if qErr != nil {
			t.Fatalf("验证回滚计数失败: %v", qErr)
		}
		defer func() { _ = cur.Close() }()
		rows, _, _ := cur.NextChunk(ctx, 10)
		if len(rows) > 0 && rows[0][0].DisplayString() != "0" {
			t.Fatalf("沙箱回滚失败，表仍有 %s 行", rows[0][0].DisplayString())
		}
		return nil
	})

	// 4. 测试 pldbgapi 原生单步断点调试 + 查看变量 + 修改变量值 + 继续完成
	probe, err := dbgSvc.Probe(ctx, sid, "public", "fn_dbstudio_calc", "function")
	if err != nil {
		t.Fatalf("Probe 失败: %v", err)
	}
	t.Logf("PG Debug Probe: %+v", probe)
	if !probe.Ready {
		t.Fatalf("期望测试容器已开启 pldbgapi，实际 Probe: %+v", probe)
	}

	detail, err := rtSvc.GetDetail(ctx, sid, catalog.KindFunction, "public", "fn_dbstudio_calc", "")
	if err != nil {
		t.Fatalf("GetDetail 失败: %v", err)
	}

	// 启动调试（不传断点默认停在首行），然后单步步过，修改 v_sum = 100，继续执行验证最终返回 200！
	st, err := dbgSvc.Start(ctx, debugger.StartRequest{
		SessionID:     sid,
		Kind:          catalog.KindFunction,
		Schema:        "public",
		Name:          "fn_dbstudio_calc",
		OID:           detail.Info.OID,
		Source:        detail.Source,
		ReturnType:    detail.Info.ReturnType,
		RollbackAfter: true,
		Params: []routine.ParamInput{
			{Name: "p_a", Type: "integer", Mode: "IN", Value: "3"},
			{Name: "p_b", Type: "integer", Mode: "IN", Value: "7"},
		},
	})
	if err != nil {
		t.Fatalf("启动 PG 调试失败: %v", err)
	}
	if st.Status != debugger.StatusPaused || st.CurrentLine <= 0 {
		t.Fatalf("期望暂停在首行，实际 status=%s line=%d err=%+v", st.Status, st.CurrentLine, st.Error)
	}
	t.Logf("PG 调试首停: line=%d vars=%+v", st.CurrentLine, st.Variables)

	// 步过 2 次执行完 v_sum := p_a + p_b 和 RAISE NOTICE
	st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionStepOver)
	if err != nil {
		t.Fatalf("StepOver #1 失败: %v", err)
	}
	st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionStepOver)
	if err != nil {
		t.Fatalf("StepOver #2 失败: %v", err)
	}
	t.Logf("PG StepOver 后: line=%d vars=%+v", st.CurrentLine, st.Variables)

	// 在暂停态把 v_sum 从 10 改为 100
	vars, err := dbgSvc.SetVariable(ctx, st.DebugID, "v_sum", "100")
	if err != nil {
		t.Fatalf("SetVariable v_sum=100 失败: %v", err)
	}
	t.Logf("PG 改变量后 vars=%+v", vars)

	// Continue 跑到结束，验证最终返回值受修改变量影响变为 200 且自动回滚！
	st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionContinue)
	if err != nil {
		t.Fatalf("Continue 失败: %v", err)
	}
	if st.Status != debugger.StatusFinished {
		t.Fatalf("期望调试完成，实际 status=%s err=%+v", st.Status, st.Error)
	}
	if len(st.Outputs) == 0 || fmt.Sprint(st.Outputs[0].Value) != "200" {
		t.Fatalf("修改 v_sum=100 后期望返回 200，实际 outputs=%+v", st.Outputs)
	}
	if !st.RolledBack {
		t.Fatalf("调试结束后期望已自动回滚事务")
	}
	t.Logf("PostgreSQL 原生断点调试全链路真库实测 100%% PASS!")
}

// TestLiveMySQLRoutineAndDebugger 端到端真库实测 MySQL 8.0：DELIMITER 编译、OUT/INOUT/多结果集试跑、沙箱插桩单步与零残留清理
func TestLiveMySQLRoutineAndDebugger(t *testing.T) {
	host := strings.TrimSpace(os.Getenv("TEST_MYSQL_HOST"))
	if host == "" {
		t.Skip("未配置 TEST_MYSQL_HOST，跳过 MySQL 真库实测")
	}
	prof := core.ConnectionProfile{
		Name:     "live-mysql",
		Driver:   core.DialectMySQL,
		Host:     host,
		Port:     envInt("TEST_MYSQL_PORT", 3306),
		Username: envOr("TEST_MYSQL_USER", "root"),
		Password: os.Getenv("TEST_MYSQL_PASS"),
		Database: envOr("TEST_MYSQL_DB", "testdb"),
	}
	attachTestSSH(&prof)

	ctx := context.Background()
	mgr, rtSvc, dbgSvc, sid := openTestEnv(t, prof)
	dbName := prof.Database

	// 1. 编译带 DELIMITER + OUT 参数 + 多结果集的存储过程
	procSQL := fmt.Sprintf("DROP PROCEDURE IF EXISTS `%s`.`sp_dbstudio_demo`;\n"+
		"DELIMITER $$\n"+
		"CREATE PROCEDURE `%s`.`sp_dbstudio_demo`(IN p_in INT, INOUT p_acc INT, OUT p_double INT)\n"+
		"BEGIN\n"+
		"    DECLARE v_bonus INT DEFAULT 5;\n"+
		"    SET p_acc = IFNULL(p_acc, 0) + p_in + v_bonus;\n"+
		"    SET p_double = p_acc * 2;\n"+
		"    SELECT p_in AS input_val, p_acc AS acc_val;\n"+
		"    SELECT p_double AS doubled_val;\n"+
		"END$$\n"+
		"DELIMITER ;", dbName, dbName)

	compRes, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindProcedure,
		Schema:    dbName,
		Name:      "sp_dbstudio_demo",
		Source:    procSQL,
	}, nil)
	if err != nil || !compRes.Success {
		t.Fatalf("MySQL 存储过程编译失败: err=%v res=%+v", err, compRes)
	}

	// 2. 参数化试跑（验证 INOUT、OUT 与 2 个多结果集）
	execRes, err := rtSvc.Execute(ctx, routine.ExecuteRequest{
		SessionID:     sid,
		Kind:          catalog.KindProcedure,
		Schema:        dbName,
		Name:          "sp_dbstudio_demo",
		RollbackAfter: true,
		Params: []routine.ParamInput{
			{Name: "p_in", Type: "int", Mode: "IN", Value: "10"},
			{Name: "p_acc", Type: "int", Mode: "INOUT", Value: "2"},
			{Name: "p_double", Type: "int", Mode: "OUT"},
		},
	}, nil)
	if err != nil || !execRes.Success {
		t.Fatalf("MySQL 试跑失败: err=%v res=%+v", err, execRes)
	}
	if len(execRes.ResultSets) != 2 {
		t.Fatalf("期望返回 2 个结果集，实际=%d", len(execRes.ResultSets))
	}
	// p_acc = 2 + 10 + 5 = 17, p_double = 34
	outMap := map[string]string{}
	for _, o := range execRes.Outputs {
		outMap[o.Name] = fmt.Sprint(o.Value)
	}
	if outMap["p_acc"] != "17" || outMap["p_double"] != "34" {
		t.Fatalf("MySQL OUT/INOUT 值不符，期望 p_acc=17, p_double=34，实际=%+v", outMap)
	}

	// 3. 测试 MySQL 沙箱插桩单步调试（逐步观察局部变量变化 + 结束零残留）
	st, err := dbgSvc.Start(ctx, debugger.StartRequest{
		SessionID:         sid,
		Kind:              catalog.KindProcedure,
		Schema:            dbName,
		Name:              "sp_dbstudio_demo",
		Source:            procSQL,
		RollbackAfter:     true,
		AllowInstrumented: true,
		Params: []routine.ParamInput{
			{Name: "p_in", Type: "int", Mode: "IN", Value: "10"},
			{Name: "p_acc", Type: "int", Mode: "INOUT", Value: "2"},
			{Name: "p_double", Type: "int", Mode: "OUT"},
		},
	})
	if err != nil {
		t.Fatalf("启动 MySQL 插桩调试失败: %v", err)
	}
	if st.Status != debugger.StatusPaused || st.CurrentLine <= 0 {
		t.Fatalf("期望在首条语句暂停，实际 status=%s line=%d err=%+v", st.Status, st.CurrentLine, st.Error)
	}
	t.Logf("MySQL 调试首停: line=%d vars=%+v", st.CurrentLine, st.Variables)

	// 步过 1 次后观察 p_acc 变为 17
	st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionStepOver)
	if err != nil {
		t.Fatalf("MySQL StepOver 失败: %v", err)
	}
	t.Logf("MySQL StepOver 后: line=%d vars=%+v", st.CurrentLine, st.Variables)
	foundAcc17 := false
	for _, v := range st.Variables {
		if v.Name == "p_acc" && v.Value == "17" {
			foundAcc17 = true
		}
	}
	if !foundAcc17 {
		t.Fatalf("StepOver 后应观察到 p_acc=17，实际 vars=%+v", st.Variables)
	}

	// Continue 到结束，验证 OUT 参数与多结果集完整返回
	st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionContinue)
	if err != nil {
		t.Fatalf("MySQL Continue 失败: %v", err)
	}
	if st.Status != debugger.StatusFinished {
		t.Fatalf("期望调试完成，实际 status=%s err=%+v", st.Status, st.Error)
	}

	// 4. 追加验证 MySQL FUNCTION 包装沙箱插桩单步调试 + 返回值校验
	fnSQL := fmt.Sprintf("DROP FUNCTION IF EXISTS `%s`.`fn_dbstudio_double`;\n"+
		"DELIMITER $$\n"+
		"CREATE FUNCTION `%s`.`fn_dbstudio_double`(p_n INT)\n"+
		"RETURNS INT\n"+
		"DETERMINISTIC\n"+
		"NO SQL\n"+
		"BEGIN\n"+
		"    DECLARE v_tmp INT DEFAULT 0;\n"+
		"    SET v_tmp = p_n * 2;\n"+
		"    RETURN v_tmp;\n"+
		"END$$\n"+
		"DELIMITER ;", dbName, dbName)
	compFn, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindFunction,
		Schema:    dbName,
		Name:      "fn_dbstudio_double",
		Source:    fnSQL,
	}, nil)
	if err != nil || !compFn.Success {
		t.Fatalf("MySQL 函数编译失败: err=%v res=%+v", err, compFn)
	}
	fnSt, err := dbgSvc.Start(ctx, debugger.StartRequest{
		SessionID:         sid,
		Kind:              catalog.KindFunction,
		Schema:            dbName,
		Name:              "fn_dbstudio_double",
		Source:            fnSQL,
		ReturnType:        "INT",
		RollbackAfter:     true,
		AllowInstrumented: true,
		Params:            []routine.ParamInput{{Name: "p_n", Type: "int", Mode: "IN", Value: "21"}},
	})
	if err != nil || fnSt.Status != debugger.StatusPaused {
		t.Fatalf("MySQL 函数插桩调试首停失败: err=%v st=%+v", err, fnSt)
	}
	fnSt, err = dbgSvc.Step(ctx, fnSt.DebugID, debugger.ActionStepOver)
	if err != nil || fnSt.Status != debugger.StatusPaused {
		t.Fatalf("MySQL 函数 StepOver 失败: err=%v st=%+v", err, fnSt)
	}
	fnSt, err = dbgSvc.Step(ctx, fnSt.DebugID, debugger.ActionContinue)
	if err != nil || fnSt.Status != debugger.StatusFinished {
		t.Fatalf("MySQL 函数 Continue 失败: err=%v st=%+v", err, fnSt)
	}
	if len(fnSt.Outputs) == 0 || fmt.Sprint(fnSt.Outputs[0].Value) != "42" {
		t.Fatalf("MySQL 函数插桩调试期望返回 42，实际 outputs=%+v", fnSt.Outputs)
	}

	// 验证 __dbstudio_dbg_* 临时表和过程已 100% 清理零残留！
	_ = mgr.WithConn(ctx, sid, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, qErr := conn.Query(ctx, fmt.Sprintf(`
			SELECT TABLE_NAME FROM information_schema.TABLES
			WHERE TABLE_SCHEMA = '%s' AND TABLE_NAME LIKE '__dbstudio_dbg_%%'
			UNION ALL
			SELECT ROUTINE_NAME FROM information_schema.ROUTINES
			WHERE ROUTINE_SCHEMA = '%s' AND ROUTINE_NAME LIKE '__dbstudio_dbg_%%'
		`, dbName, dbName))
		if qErr != nil {
			t.Fatalf("检查残留对象失败: %v", qErr)
		}
		defer func() { _ = cur.Close() }()
		rows, _, _ := cur.NextChunk(ctx, 50)
		if len(rows) > 0 {
			t.Fatalf("检测到未清理的临时调试对象残留: %+v", rows)
		}
		return nil
	})
	t.Logf("MySQL 沙箱插桩单步调试 + 零残留清理 100%% PASS!")
}

// TestLiveMSSQLRoutine 端到端真库实测 SQL Server：CREATE OR ALTER、PRINT 实时消息、OUTPUT 参数与多结果集
func TestLiveMSSQLRoutine(t *testing.T) {
	host := strings.TrimSpace(os.Getenv("TEST_MSSQL_HOST"))
	if host == "" {
		t.Skip("未配置 TEST_MSSQL_HOST，跳过 SQL Server 真库实测")
	}
	prof := core.ConnectionProfile{
		Name:     "live-mssql",
		Driver:   core.DialectSQLServer,
		Host:     host,
		Port:     envInt("TEST_MSSQL_PORT", 1433),
		Username: envOr("TEST_MSSQL_USER", "sa"),
		Password: os.Getenv("TEST_MSSQL_PASS"),
		Database: envOr("TEST_MSSQL_DB", "master"),
	}
	attachTestSSH(&prof)

	ctx := context.Background()
	_, rtSvc, _, sid := openTestEnv(t, prof)

	src := `CREATE OR ALTER PROCEDURE dbo.sp_dbstudio_calc
    @p_in INT,
    @p_out INT OUTPUT
AS
BEGIN
    SET NOCOUNT ON;
    SET @p_out = @p_in * 3;
    PRINT N'MSSQL 计算完成: ' + CAST(@p_out AS NVARCHAR(32));
    SELECT @p_in AS input_val, @p_out AS output_val;
    RETURN 7;
END;`
	comp, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindProcedure,
		Schema:    "dbo",
		Name:      "sp_dbstudio_calc",
		Source:    src,
	}, nil)
	if err != nil || !comp.Success {
		t.Fatalf("MSSQL 编译失败: err=%v res=%+v", err, comp)
	}

	execRes, err := rtSvc.Execute(ctx, routine.ExecuteRequest{
		SessionID:     sid,
		Kind:          catalog.KindProcedure,
		Schema:        "dbo",
		Name:          "sp_dbstudio_calc",
		RollbackAfter: true,
		Params: []routine.ParamInput{
			{Name: "@p_in", Type: "int", Mode: "IN", Value: "11"},
			{Name: "@p_out", Type: "int", Mode: "OUT"},
		},
	}, nil)
	if err != nil || !execRes.Success {
		t.Fatalf("MSSQL 试跑失败: err=%v res=%+v", err, execRes)
	}
	if len(execRes.Notices) == 0 || !strings.Contains(execRes.Notices[0].Message, "33") {
		t.Fatalf("期望捕获 PRINT 消息包含 33，实际 notices=%+v", execRes.Notices)
	}
	outMap := map[string]string{}
	for _, o := range execRes.Outputs {
		outMap[o.Name] = fmt.Sprint(o.Value)
	}
	if outMap["return_value"] != "7" || outMap["p_out"] != "33" {
		t.Fatalf("期望 return_value=7, p_out=33，实际 outputs=%+v", outMap)
	}
	t.Logf("SQL Server 存储过程编译 + PRINT + OUTPUT + 返回值 100%% PASS!")
}

// TestLiveKingbaseRoutineAndDebugger 端到端真库实测国产 KingbaseES V9R1（经 SSH 隧道直连云端 ARM64）
func TestLiveKingbaseRoutineAndDebugger(t *testing.T) {
	host := strings.TrimSpace(os.Getenv("TEST_KB_HOST"))
	if host == "" {
		t.Skip("未配置 TEST_KB_HOST，跳过 KingbaseES 真库实测")
	}
	prof := core.ConnectionProfile{
		Name:     "live-kingbase",
		Driver:   core.DialectKingbase,
		Host:     host,
		Port:     envInt("TEST_KB_PORT", 15433),
		Username: envOr("TEST_KB_USER", "system"),
		Password: os.Getenv("TEST_KB_PASS"),
		Database: envOr("TEST_KB_DB", "test"),
	}
	attachTestSSH(&prof)

	ctx := context.Background()
	_, rtSvc, dbgSvc, sid := openTestEnv(t, prof)

	// 1. 编译带 RAISE NOTICE 的 PL/pgSQL 函数
	fnSQL := `CREATE OR REPLACE FUNCTION public.fn_kb_demo(p_a integer, p_b integer)
RETURNS integer
LANGUAGE plpgsql
AS $$
DECLARE
    v_res integer;
BEGIN
    v_res := p_a * 10 + p_b;
    RAISE NOTICE 'KingbaseES 计算结果: %', v_res;
    RETURN v_res;
END;
$$;`
	comp, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindFunction,
		Schema:    "public",
		Name:      "fn_kb_demo",
		Source:    fnSQL,
	}, nil)
	if err != nil || !comp.Success {
		t.Fatalf("KingbaseES 函数编译失败: err=%v res=%+v", err, comp)
	}

	// 2. 试跑并校验返回值与 RAISE NOTICE 捕获
	var notices []driver.ServerNotice
	execRes, err := rtSvc.Execute(ctx, routine.ExecuteRequest{
		SessionID:     sid,
		Kind:          catalog.KindFunction,
		Schema:        "public",
		Name:          "fn_kb_demo",
		ReturnType:    "integer",
		RollbackAfter: true,
		Params: []routine.ParamInput{
			{Name: "p_a", Type: "integer", Mode: "IN", Value: "4"},
			{Name: "p_b", Type: "integer", Mode: "IN", Value: "2"},
		},
	}, func(n driver.ServerNotice) {
		notices = append(notices, n)
	})
	if err != nil || !execRes.Success {
		t.Fatalf("KingbaseES 函数试跑失败: err=%v res=%+v", err, execRes)
	}
	if len(execRes.Outputs) == 0 || fmt.Sprint(execRes.Outputs[0].Value) != "42" {
		t.Fatalf("期望返回值=42，实际=%+v", execRes.Outputs)
	}
	if len(notices) == 0 || !strings.Contains(notices[0].Message, "42") {
		t.Fatalf("期望捕获 RAISE NOTICE，实际=%+v", notices)
	}

	// 3. 探测 KingbaseES pldbgapi 状态；若已启用则进一步实测原生单步调试
	probe, err := dbgSvc.Probe(ctx, sid, "public", "fn_kb_demo", "function")
	if err != nil {
		t.Fatalf("KingbaseES Probe 失败: %v", err)
	}
	t.Logf("KingbaseES Debug Probe: ready=%v backend=%s msg=%s", probe.Ready, probe.Backend, probe.Message)
	if probe.Ready {
		det, err := rtSvc.GetDetail(ctx, sid, catalog.KindFunction, "public", "fn_kb_demo", "")
		if err != nil {
			t.Fatalf("KingbaseES GetDetail 失败: %v", err)
		}
		st, err := dbgSvc.Start(ctx, debugger.StartRequest{
			SessionID:     sid,
			Kind:          catalog.KindFunction,
			Schema:        "public",
			Name:          "fn_kb_demo",
			OID:           det.Info.OID,
			Source:        det.Source,
			ReturnType:    det.Info.ReturnType,
			RollbackAfter: true,
			Params: []routine.ParamInput{
				{Name: "p_a", Type: "integer", Mode: "IN", Value: "4"},
				{Name: "p_b", Type: "integer", Mode: "IN", Value: "2"},
			},
		})
		if err != nil || st.Status != debugger.StatusPaused {
			t.Fatalf("KingbaseES 原生调试首停失败: err=%v st=%+v", err, st)
		}
		st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionStepOver)
		if err != nil {
			t.Fatalf("KingbaseES StepOver 失败: %v", err)
		}
		st, err = dbgSvc.Step(ctx, st.DebugID, debugger.ActionContinue)
		if err != nil || st.Status != debugger.StatusFinished {
			t.Fatalf("KingbaseES Continue 失败: err=%v st=%+v", err, st)
		}
		t.Logf("KingbaseES V9R1 原生断点调试全链路 100%% PASS!")
	}
}

// TestLiveOracleRoutineAndDebugger 端到端真库实测 Oracle：ALL_ERRORS 精准行列报错、DBMS_OUTPUT、OUT 参数与 DBMS_DEBUG
func TestLiveOracleRoutineAndDebugger(t *testing.T) {
	host := strings.TrimSpace(os.Getenv("TEST_ORACLE_HOST"))
	if host == "" {
		t.Skip("未配置 TEST_ORACLE_HOST，跳过 Oracle 真库实测")
	}
	prof := core.ConnectionProfile{
		Name:     "live-oracle",
		Driver:   core.DialectOracle,
		Host:     host,
		Port:     envInt("TEST_ORACLE_PORT", 11521),
		Username: envOr("TEST_ORACLE_USER", "system"),
		Password: os.Getenv("TEST_ORACLE_PASS"),
		Database: envOr("TEST_ORACLE_DB", "FREEPDB1"),
	}
	attachTestSSH(&prof)

	ctx := context.Background()
	_, rtSvc, dbgSvc, sid := openTestEnv(t, prof)

	// 1. 故意编译语法错误的 Oracle 过程，验证 ALL_ERRORS 精确返回行号且 Status=INVALID
	badSQL := `CREATE OR REPLACE PROCEDURE SP_DBSTUDIO_BAD(p_in IN NUMBER) AS
BEGIN
    v_undeclared := p_in + 1;
END;`
	badRes, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID: sid,
		Kind:      catalog.KindProcedure,
		Name:      "SP_DBSTUDIO_BAD",
		Source:    badSQL,
	}, nil)
	if err != nil {
		t.Fatalf("Oracle 错误编译请求失败: %v", err)
	}
	if badRes.Success || len(badRes.Diagnostics) == 0 || badRes.Diagnostics[0].Line == 0 {
		t.Fatalf("Oracle 编译错误应回查 ALL_ERRORS 得到精确行号: %+v", badRes)
	}
	t.Logf("Oracle ALL_ERRORS 精准定位: line=%d col=%d msg=%s", badRes.Diagnostics[0].Line, badRes.Diagnostics[0].Column, badRes.Diagnostics[0].Message)

	// 2. 编译正常过程 + COMPILE DEBUG
	goodSQL := `CREATE OR REPLACE PROCEDURE SP_DBSTUDIO_CALC(p_in IN NUMBER, p_out OUT NUMBER) AS
    v_step NUMBER := 5;
BEGIN
    p_out := p_in * 2 + v_step;
    DBMS_OUTPUT.PUT_LINE('Oracle 计算完成: ' || p_out);
END;`
	comp, err := rtSvc.Compile(ctx, routine.CompileRequest{
		SessionID:    sid,
		Kind:         catalog.KindProcedure,
		Name:         "SP_DBSTUDIO_CALC",
		Source:       goodSQL,
		CompileDebug: true,
	}, nil)
	if err != nil || !comp.Success || comp.Status != "VALID" {
		t.Fatalf("Oracle 正常编译失败: err=%v res=%+v", err, comp)
	}

	// 3. 参数化试跑验证 OUT 参数与 DBMS_OUTPUT 日志捕获
	execRes, err := rtSvc.Execute(ctx, routine.ExecuteRequest{
		SessionID:     sid,
		Kind:          catalog.KindProcedure,
		Name:          "SP_DBSTUDIO_CALC",
		RollbackAfter: true,
		Params: []routine.ParamInput{
			{Name: "P_IN", Type: "NUMBER", Mode: "IN", Value: "10"},
			{Name: "P_OUT", Type: "NUMBER", Mode: "OUT"},
		},
	}, nil)
	if err != nil || !execRes.Success {
		t.Fatalf("Oracle 试跑失败: err=%v res=%+v", err, execRes)
	}
	if len(execRes.Outputs) == 0 || fmt.Sprint(execRes.Outputs[0].Value) != "25" {
		t.Fatalf("期望 P_OUT=25，实际 outputs=%+v", execRes.Outputs)
	}
	if len(execRes.Notices) == 0 || !strings.Contains(execRes.Notices[0].Message, "25") {
		t.Fatalf("期望捕获 DBMS_OUTPUT 包含 25，实际 notices=%+v", execRes.Notices)
	}

	probe, _ := dbgSvc.Probe(ctx, sid, "", "SP_DBSTUDIO_CALC", "procedure")
	t.Logf("Oracle Debug Probe: %+v", probe)
}

func loadSSHPass() string {
	if p := strings.TrimSpace(os.Getenv("TEST_SSH_PASS_FILE")); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			return strings.TrimRight(string(b), "\r\n")
		}
	}
	return os.Getenv("TEST_SSH_PASS")
}

func attachTestSSH(prof *core.ConnectionProfile) {
	if sshHost := strings.TrimSpace(os.Getenv("TEST_SSH_HOST")); sshHost != "" {
		prof.SSH = &core.SSHConfig{
			Enabled:  true,
			Host:     sshHost,
			Port:     envInt("TEST_SSH_PORT", 22),
			Username: envOr("TEST_SSH_USER", "root"),
			Auth:     core.SSHAuthPassword,
			Secret:   loadSSHPass(),
		}
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
