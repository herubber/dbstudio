package job

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

func TestJobManagerLifecycleAndCancel(t *testing.T) {
	tmp := t.TempDir()
	mgr := NewManager(tmp)

	var notified atomic.Int32
	unsub := mgr.Subscribe(func(rec Record) {
		notified.Add(1)
	})
	defer unsub()

	// 1. 正常完成任务 + 产物登记
	rec := mgr.Submit(KindExport, "导出测试表", func(ctx context.Context, rep *Reporter) error {
		rep.SetStage("流式写出")
		rep.SetRows(500, 1000)
		dir, err := mgr.ArtifactDir(recIDPlaceholder(ctx))
		_ = dir
		_ = err
		rep.SetRows(1000, 1000)
		rep.Log("完成 1000 行")
		return nil
	})

	// 等待结束
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, ok := mgr.Get(rec.ID)
		if ok && got.Status == StatusCompleted {
			if got.RowsDone != 1000 || got.ProgressPct != 100 {
				t.Fatalf("任务完成状态异常: %+v", got)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if notified.Load() < 2 {
		t.Fatalf("WS 订阅事件应触发多次，实际 %d", notified.Load())
	}

	// 2. 产物路径生成与删除自动清理
	artDir, err := mgr.ArtifactDir(rec.ID)
	if err != nil {
		t.Fatalf("ArtifactDir 失败: %v", err)
	}
	artFile := filepath.Join(artDir, "out.csv")
	_ = os.WriteFile(artFile, []byte("a,b\n1,2\n"), 0o600)
	mgr.setArtifactPath(rec.ID, artFile, "out.csv", 8)
	if p, n, ok := mgr.ArtifactInfo(rec.ID); !ok || p != artFile || n != "out.csv" {
		t.Fatalf("ArtifactInfo 异常: %v %v %v", p, n, ok)
	}
	mgr.Delete(rec.ID)
	if _, statErr := os.Stat(artDir); !os.IsNotExist(statErr) {
		t.Fatalf("删除任务后应自动清理产物目录")
	}

	// 3. 验证真取消
	started := make(chan struct{})
	cancelRec := mgr.Submit(KindTransfer, "长传输测试", func(ctx context.Context, rep *Reporter) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	<-started
	if !mgr.Cancel(cancelRec.ID) {
		t.Fatalf("Cancel 应返回 true")
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr.Get(cancelRec.ID)
		if got.Status == StatusCancelled {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("任务取消超时未进入 cancelled 状态")
}

func recIDPlaceholder(_ context.Context) string { return "tmp" }

func TestJobFailurePreservesStageAndDiagnostics(t *testing.T) {
	mgr := NewManager(t.TempDir())
	rec := mgr.Submit(KindBackup, "逻辑备份 app_dbo (.dbbak)", func(_ context.Context, rep *Reporter) error {
		rep.SetTables(26, 55)
		rep.SetStage("正在备份表 (27/55): User")
		return fmt.Errorf("备份表 User 失败: %w", &core.DbError{
			Code:       core.CodeDBServer,
			VendorCode: 156,
			SQLState:   "42000",
			Message:    "关键字 'User' 附近有语法错误。",
		})
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, ok := mgr.Get(rec.ID)
		if ok && got.Status == StatusFailed {
			if !strings.Contains(got.CurrentStage, "正在备份表 (27/55): User") {
				t.Fatalf("失败后应保留出错前阶段，实际 CurrentStage=%q", got.CurrentStage)
			}
			if !strings.Contains(got.ErrorMessage, "备份表 User 失败") {
				t.Fatalf("ErrorMessage 应包含出错表上下文，实际 %q", got.ErrorMessage)
			}
			joined := strings.Join(got.Logs, "\n")
			if !strings.Contains(joined, "阶段：正在备份表 (27/55): User") {
				t.Fatalf("执行日志应包含失败阶段，实际:\n%s", joined)
			}
			if !strings.Contains(joined, "vendor_code=156") || !strings.Contains(joined, "sql_state=42000") {
				t.Fatalf("执行日志应包含结构化 DbError 诊断信息，实际:\n%s", joined)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待任务失败超时")
}
