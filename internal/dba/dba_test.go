package dba

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func setupDBAEnv(t *testing.T) (*Service, *storage.Store, *session.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.Open(dir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := driver.NewDefaultRegistry()
	sessMgr := session.NewManager(reg, st, 5*time.Minute)
	t.Cleanup(func() { sessMgr.CloseAll(context.Background()) })

	cat := catalog.NewService(sessMgr)
	jobMgr := job.NewManager(dir)
	t.Cleanup(func() { jobMgr.Shutdown() })
	pipe := pipeline.NewService(sessMgr, cat, jobMgr, dir)

	dbFile := filepath.Join(dir, "dba_test.db")
	ctx := context.Background()
	prof, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "DBA-SQLite",
		Driver:   core.DialectSQLite,
		FilePath: dbFile,
	})
	if err != nil {
		t.Fatalf("保存测试连接失败: %v", err)
	}

	res, err := sessMgr.Open(ctx, session.OpenOptions{ConnID: prof.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("建连失败: %v", err)
	}
	defer sessMgr.Close(ctx, res.SessionID)
	_ = sessMgr.WithConn(ctx, res.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		_, _ = conn.ExecPlain(ctx, `CREATE TABLE orders (id INTEGER PRIMARY KEY, customer TEXT, total NUMERIC)`)
		_, _ = conn.ExecPlain(ctx, `INSERT INTO orders VALUES (1, '张总', 500), (2, '李总', 880)`)
		return nil
	})

	return NewService(st, sessMgr, jobMgr, pipe, dir), st, sessMgr, prof.ConnID
}

func TestExplainAndStaticDiagnostics(t *testing.T) {
	svc, _, _, connID := setupDBAEnv(t)
	ctx := context.Background()

	// 无索引模糊查询 + ORDER BY 应检出全表扫描、临时排序与前导通配符三大反模式
	rep, err := svc.Explain(ctx, ExplainRequest{
		ConnID:  connID,
		SQL:     "SELECT * FROM orders WHERE customer LIKE '%总' ORDER BY total DESC",
		Analyze: true,
	})
	if err != nil {
		t.Fatalf("Explain 执行失败: %v", err)
	}
	if len(rep.Root.Children) == 0 {
		t.Fatalf("期望解析出 SQLite 执行计划子节点: %+v", rep)
	}
	codes := make(map[string]bool)
	for _, d := range rep.Diagnostics {
		codes[d.Code] = true
	}
	if !codes["FULL_TABLE_SCAN"] || !codes["FILESORT_TEMP"] || !codes["LEADING_WILDCARD"] {
		t.Fatalf("静态诊断未完整命中反模式规则，实际诊断: %+v", rep.Diagnostics)
	}
	if rep.Root.ActualRows != 2 {
		t.Fatalf("Analyze 真实采样行数应为 2，实际 %d", rep.Root.ActualRows)
	}
}

func TestMonitorUsersAndVariablesSQLite(t *testing.T) {
	svc, _, _, connID := setupDBAEnv(t)
	ctx := context.Background()

	act, err := svc.ListActivity(ctx, connID, "")
	if err != nil || len(act.Sessions) == 0 {
		t.Fatalf("会话监控失败: err=%v act=%+v", err, act)
	}
	users, err := svc.ListUsers(ctx, connID, "")
	if err != nil || len(users.Users) == 0 {
		t.Fatalf("用户权限矩阵失败: err=%v users=%+v", err, users)
	}
	vars, err := svc.ListVariables(ctx, connID, "", "journal")
	if err != nil || len(vars.Variables) == 0 || !strings.Contains(vars.Variables[0].Name, "journal") {
		t.Fatalf("变量过滤查询失败: err=%v vars=%+v", err, vars)
	}
}

func TestCronValidationAndScheduledBackupRetention(t *testing.T) {
	svc, _, _, connID := setupDBAEnv(t)
	ctx := context.Background()

	okCron := ValidateCron("*/15 * * * *")
	if !okCron.Valid || len(okCron.NextRuns) != 5 {
		t.Fatalf("合法 Cron 校验失败: %+v", okCron)
	}
	badCron := ValidateCron("99 * * * *")
	if badCron.Valid || badCron.Error == "" {
		t.Fatalf("非法 Cron 应被拦截: %+v", badCron)
	}

	outDir := filepath.Join(t.TempDir(), "baks")
	saved, err := svc.SaveTask(ctx, storage.ScheduledTask{
		Name:           "每日核心库备份",
		Kind:           "backup",
		CronExpr:       "0 2 * * *",
		Enabled:        true,
		ConnID:         connID,
		RetentionCount: 1,
		Payload: storage.TaskPayload{
			OutputDir:          outDir,
			ConsistentSnapshot: true,
		},
	})
	if err != nil || saved.ID == "" {
		t.Fatalf("保存定期备份任务失败: err=%v", err)
	}

	// 连续触发 2 次（间隔 1.1s 确保文件名秒戳不同），验证 RetentionCount=1 自动滚动清理旧文件！
	run1, err := svc.TriggerTask(ctx, saved.ID, "cli-test")
	if err != nil || run1.Status != "completed" || run1.ArtifactPath == "" {
		t.Fatalf("第 1 次触发失败: err=%v run=%+v", err, run1)
	}
	time.Sleep(1100 * time.Millisecond)
	run2, err := svc.TriggerTask(ctx, saved.ID, "cli-test")
	if err != nil || run2.Status != "completed" {
		t.Fatalf("第 2 次触发失败: err=%v run=%+v", err, run2)
	}

	entries, _ := os.ReadDir(outDir)
	dbbakCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".dbbak") {
			dbbakCount++
		}
	}
	if dbbakCount != 1 {
		t.Fatalf("保留策略 RetentionCount=1 失效，实际残余 %d 份备份文件", dbbakCount)
	}

	runs, err := svc.ListTaskRuns(ctx, saved.ID, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("运行历史记录数不符: err=%v len=%d", err, len(runs))
	}
}
