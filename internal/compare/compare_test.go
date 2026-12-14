package compare

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func setupCompareEnv(t *testing.T) (*Service, *storage.Store, *session.Manager, *job.Manager) {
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

	return NewService(sessMgr, cat, jobMgr), st, sessMgr, jobMgr
}

func saveAndExecSQLite(t *testing.T, st *storage.Store, sessMgr *session.Manager, name string, stmts []string) string {
	t.Helper()
	dbFile := filepath.Join(t.TempDir(), name+".db")
	ctx := context.Background()
	prof, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     name,
		Driver:   core.DialectSQLite,
		FilePath: dbFile,
	})
	if err != nil {
		t.Fatalf("保存连接失败: %v", err)
	}
	res, err := sessMgr.Open(ctx, session.OpenOptions{ConnID: prof.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("打开连接失败: %v", err)
	}
	defer sessMgr.Close(ctx, res.SessionID)

	if err := sessMgr.WithConn(ctx, res.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, s := range stmts {
			if _, e := conn.ExecPlain(ctx, s); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("初始化测试库 %s 失败: %v", name, err)
	}
	return prof.ConnID
}

func TestSchemaCompareAndTwoStepSync(t *testing.T) {
	svc, st, sessMgr, _ := setupCompareEnv(t)
	ctx := context.Background()

	srcID := saveAndExecSQLite(t, st, sessMgr, "src", []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, email TEXT)`,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, amount NUMERIC, FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE VIEW v_users AS SELECT id, name FROM users`,
	})
	dstID := saveAndExecSQLite(t, st, sessMgr, "dst", []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE legacy_logs (id INTEGER PRIMARY KEY, msg TEXT)`,
	})

	// 第 1 步：结构比对
	rep, err := svc.CompareSchema(ctx, SchemaCompareRequest{
		Source:       EndpointRef{ConnID: srcID},
		Target:       EndpointRef{ConnID: dstID},
		IncludeViews: true,
	})
	if err != nil {
		t.Fatalf("结构比对失败: %v", err)
	}
	if rep.Summary.Create != 2 || rep.Summary.Alter != 1 || rep.Summary.Drop != 1 {
		t.Fatalf("差异统计不符预期: %+v", rep.Summary)
	}

	// 验证高危删表 legacy_logs 默认不勾选，安全的新建/加列默认勾选
	var safeStmts []string
	for _, item := range rep.Items {
		if item.Name == "legacy_logs" {
			if item.Risk != RiskDestructive || item.DefaultSelected {
				t.Fatalf("多余删表应标记 destructive 且默认不勾选: %+v", item)
			}
			continue
		}
		if item.DefaultSelected {
			safeStmts = append(safeStmts, item.Statements...)
		}
	}
	if len(safeStmts) == 0 {
		t.Fatalf("应产出安全同步 DDL")
	}

	// 第 2 步：应用勾选的安全同步语句
	applyRes, err := svc.ApplySchemaSync(ctx, SchemaSyncApplyRequest{
		Target:     EndpointRef{ConnID: dstID},
		Statements: safeStmts,
		StopOnErr:  true,
	})
	if err != nil {
		t.Fatalf("结构同步执行失败: %v", err)
	}
	if applyRes.FailedCount != 0 || applyRes.ExecutedCount != len(safeStmts) {
		t.Fatalf("执行计数异常: %+v", applyRes)
	}

	// 再次比对：users / orders / v_users 全部收敛为 identical，仅剩未勾选的 legacy_logs
	rep2, err := svc.CompareSchema(ctx, SchemaCompareRequest{
		Source:       EndpointRef{ConnID: srcID},
		Target:       EndpointRef{ConnID: dstID},
		IncludeViews: true,
	})
	if err != nil {
		t.Fatalf("复检比对失败: %v", err)
	}
	if rep2.Summary.Create != 0 || rep2.Summary.Alter != 0 || rep2.Summary.Identical != 3 || rep2.Summary.Drop != 1 {
		t.Fatalf("同步后未收敛: %+v", rep2.Summary)
	}
}

func TestDataCompareStreamMergeAndSyncJob(t *testing.T) {
	svc, st, sessMgr, jobMgr := setupCompareEnv(t)
	ctx := context.Background()

	srcID := saveAndExecSQLite(t, st, sessMgr, "data_src", []string{
		`CREATE TABLE products (id INTEGER PRIMARY KEY, title TEXT, price NUMERIC)`,
		`CREATE TABLE no_pk_notes (msg TEXT)`,
		`INSERT INTO products VALUES (1, '键盘', 299.00), (2, '鼠标Pro', 199.5), (3, '显示器', 1899)`,
		`INSERT INTO no_pk_notes VALUES ('hello')`,
	})
	dstID := saveAndExecSQLite(t, st, sessMgr, "data_dst", []string{
		`CREATE TABLE products (id INTEGER PRIMARY KEY, title TEXT, price NUMERIC)`,
		`CREATE TABLE no_pk_notes (msg TEXT)`,
		`INSERT INTO products VALUES (1, '键盘', 299), (2, '鼠标旧款', 120), (4, '已下架商品', 99)`,
		`INSERT INTO no_pk_notes VALUES ('world')`,
	})

	// 1. 数据比对：id=1 语义一致(299.00==299)，id=2 更新，id=3 新增，id=4 删除；no_pk_notes 应安全跳过并告警
	rep, err := svc.CompareData(ctx, DataCompareRequest{
		Source: EndpointRef{ConnID: srcID},
		Target: EndpointRef{ConnID: dstID},
	})
	if err != nil {
		t.Fatalf("数据比对失败: %v", err)
	}
	if rep.TotalInsert != 1 || rep.TotalUpdate != 1 || rep.TotalDelete != 1 {
		t.Fatalf("数据比对统计异常: insert=%d update=%d delete=%d", rep.TotalInsert, rep.TotalUpdate, rep.TotalDelete)
	}

	var foundNoPKSkip, foundProducts bool
	for _, tb := range rep.Tables {
		if tb.Table == "no_pk_notes" && tb.SkippedReason != "" {
			foundNoPKSkip = true
		}
		if tb.Table == "products" {
			foundProducts = true
			if tb.IdenticalRows != 1 || len(tb.Diffs) != 3 {
				t.Fatalf("products 差异明细异常: %+v", tb)
			}
		}
	}
	if !foundNoPKSkip || !foundProducts {
		t.Fatalf("表覆盖不完整: noPK=%v products=%v", foundNoPKSkip, foundProducts)
	}

	// 2. 预览 DML 脚本
	prev, err := svc.PreviewDataSyncSQL(ctx, DataSyncRequest{
		Source:        EndpointRef{ConnID: srcID},
		Target:        EndpointRef{ConnID: dstID},
		Tables:        []string{"products"},
		IncludeInsert: true,
		IncludeUpdate: true,
		IncludeDelete: true,
	})
	if err != nil || prev.TotalCount != 3 || len(prev.Statements) != 3 {
		t.Fatalf("DML 预览异常: err=%v prev=%+v", err, prev)
	}

	// 3. 提交后台流式同步任务到 Job Center 并等待收敛
	rec, err := svc.StartDataSyncJob(DataSyncRequest{
		Source:        EndpointRef{ConnID: srcID},
		Target:        EndpointRef{ConnID: dstID},
		Tables:        []string{"products"},
		IncludeInsert: true,
		IncludeUpdate: true,
		IncludeDelete: true,
	})
	if err != nil {
		t.Fatalf("提交同步任务失败: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := jobMgr.Get(rec.ID)
		if ok && (cur.Status == job.StatusCompleted || cur.Status == job.StatusFailed) {
			if cur.Status != job.StatusCompleted {
				t.Fatalf("同步任务失败: %s", cur.ErrorMessage)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 4. 复检：差异应完全归零，3 行全部一致！
	rep2, err := svc.CompareData(ctx, DataCompareRequest{
		Source: EndpointRef{ConnID: srcID},
		Target: EndpointRef{ConnID: dstID},
		Tables: []string{"products"},
	})
	if err != nil {
		t.Fatalf("复检比对失败: %v", err)
	}
	if rep2.TotalInsert != 0 || rep2.TotalUpdate != 0 || rep2.TotalDelete != 0 || rep2.Tables[0].IdenticalRows != 3 {
		t.Fatalf("同步后数据未完全收敛: %+v", rep2)
	}
}

func TestSQLGlotPluginGracefulProbe(t *testing.T) {
	p := NewSQLGlotPlugin()
	st := p.Status(context.Background())
	// 无论本机是否装了 python sqlglot，探测都必须快速返回且不 panic
	if !st.Available && st.Reason == "" {
		t.Fatalf("未安装 sqlglot 时应给出降级提示原因")
	}
}
