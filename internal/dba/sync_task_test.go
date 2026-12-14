package dba

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// TestScheduledTask_SyncProfile_DryRunAndApply 验证定期任务绑定 Sync Profile 的 Dry-Run 与真实增量同步执行闭环
func TestScheduledTask_SyncProfile_DryRunAndApply(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	store, err := storage.Open(filepath.Join(tmp, "cfg"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, store, 0)
	defer sessions.CloseAll(context.Background())

	cat := catalog.NewService(sessions)
	jobs := job.NewManager(filepath.Join(tmp, "jobs"))
	defer jobs.Shutdown()
	pipe := pipeline.NewService(sessions, cat, jobs, filepath.Join(tmp, "pipe"))
	cmp := compare.NewService(sessions, cat, jobs)
	cmp.SetPipeline(pipe)

	dbaSvc := NewService(store, sessions, jobs, pipe, tmp)
	dbaSvc.SetCompare(cmp)

	// 初始化源库与目标库
	srcProf, _ := store.SaveConnection(ctx, core.ConnectionProfile{
		Name: "src", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "src.sqlite"),
	})
	dstProf, _ := store.SaveConnection(ctx, core.ConnectionProfile{
		Name: "dst", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "dst.sqlite"),
	})

	execInit := func(connID string, stmts ...string) {
		s, e := sessions.Open(ctx, session.OpenOptions{ConnID: connID, Mode: session.ModeEphemeral})
		if e != nil {
			t.Fatal(e)
		}
		defer sessions.Close(ctx, s.SessionID)
		if err := sessions.WithConn(ctx, s.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
			for _, st := range stmts {
				if _, exErr := c.ExecPlain(ctx, st); exErr != nil {
					return exErr
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	execInit(srcProf.ConnID,
		`CREATE TABLE kv (id INTEGER PRIMARY KEY, val TEXT)`,
		`INSERT INTO kv VALUES (1, 'v1_new'), (2, 'v2_add')`,
	)
	execInit(dstProf.ConnID,
		`CREATE TABLE kv (id INTEGER PRIMARY KEY, val TEXT)`,
		`INSERT INTO kv VALUES (1, 'v1_old')`,
	)

	cfgBytes, _ := json.Marshal(map[string]any{
		"source":         map[string]any{"conn_id": srcProf.ConnID},
		"target":         map[string]any{"conn_id": dstProf.ConnID},
		"tables":         []string{"kv"},
		"include_insert": true,
		"include_update": true,
		"include_delete": false,
	})
	syncProf, err := store.SaveSyncProfile(ctx, storage.SyncProfileRecord{
		Name:       "定时同步测试方案",
		ConfigJSON: string(cfgBytes),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-Run 定时任务
	dryTask, err := dbaSvc.SaveTask(ctx, storage.ScheduledTask{
		Name:     "试跑增量同步",
		Kind:     "sync_profile",
		CronExpr: "0 2 * * *",
		Enabled:  true,
		Payload: storage.TaskPayload{
			SyncProfileID: syncProf.ID,
			SyncDryRun:    true,
		},
	})
	if err != nil {
		t.Fatalf("保存 sync_profile 任务失败: %v", err)
	}
	dryRun, err := dbaSvc.TriggerTask(ctx, dryTask.ID, "test")
	if err != nil {
		t.Fatalf("触发 Dry-Run 任务失败: %v", err)
	}
	if !strings.Contains(dryRun.Message, "+1 新增") || !strings.Contains(dryRun.Message, "~1 变更") {
		t.Fatalf("Dry-Run 摘要不符: %s", dryRun.Message)
	}

	// 2. 真实执行同步任务
	applyTask, err := dbaSvc.SaveTask(ctx, storage.ScheduledTask{
		Name:     "正式增量同步",
		Kind:     "sync_profile",
		CronExpr: "0 3 * * *",
		Enabled:  true,
		Payload: storage.TaskPayload{
			SyncProfileID: syncProf.ID,
			SyncDryRun:    false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	applyRun, err := dbaSvc.TriggerTask(ctx, applyTask.ID, "cli-crontab")
	if err != nil {
		t.Fatalf("触发 Apply 任务失败: %v", err)
	}
	if !strings.Contains(applyRun.Message, "+1 新增") || !strings.Contains(applyRun.Message, "~1 变更") {
		t.Fatalf("Apply 摘要不符: %s", applyRun.Message)
	}
}
