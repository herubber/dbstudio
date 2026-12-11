package job

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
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
