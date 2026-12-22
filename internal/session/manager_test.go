package session

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestSessionLifecycleOrphanAdoptAndScopeClose(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开本地仓库失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	saved, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "local-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: ":memory:",
	})
	if err != nil {
		t.Fatalf("保存连接失败: %v", err)
	}

	reg := driver.NewDefaultRegistry()
	mgr := NewManager(reg, st, 250*time.Millisecond)
	defer mgr.CloseAll(ctx)

	// 1. 打开持久业务会话 + 瞬态导航树会话
	persist, err := mgr.Open(ctx, OpenOptions{
		SessionID:     "tab-1",
		ConnID:        saved.ConnID,
		Mode:          ModePersistent,
		OwnerClientID: "ws-client-A",
	})
	if err != nil || persist.Adopted {
		t.Fatalf("打开持久会话失败: res=%+v err=%v", persist, err)
	}

	_, err = mgr.Open(ctx, OpenOptions{
		SessionID:     "nav-1",
		ConnID:        saved.ConnID,
		Mode:          ModeEphemeral,
		OwnerClientID: "ws-client-A",
	})
	if err != nil {
		t.Fatalf("打开瞬态会话失败: %v", err)
	}

	// 2. 在持久会话内开启事务 + 建表写入，然后模拟 WS 断连
	if err := mgr.WithConn(ctx, "tab-1", func(conn driver.Conn, _ SessionSummary) error {
		_, err := conn.ExecPlain(ctx, "CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT)")
		return err
	}); err != nil {
		t.Fatalf("建表失败: %v", err)
	}

	txSnap, err := mgr.BeginTx(ctx, "tab-1")
	if err != nil || txSnap.State != TxActive {
		t.Fatalf("开启事务失败: snap=%+v err=%v", txSnap, err)
	}
	if _, err := mgr.Savepoint(ctx, "tab-1", "sp1"); err != nil {
		t.Fatalf("设置保存点失败: %v", err)
	}

	// 活跃会话被另一端重复打开应返回 CONFLICT
	_, dupErr := mgr.Open(ctx, OpenOptions{SessionID: "tab-1", ConnID: saved.ConnID, OwnerClientID: "ws-client-B"})
	var dbErr *core.DbError
	if !errors.As(dupErr, &dbErr) || dbErr.Code != core.CodeConflict {
		t.Fatalf("活跃会话重复打开应报 CONFLICT，实际: %v", dupErr)
	}

	// 3. 模拟 WS 断连：瞬态会话 nav-1 立即关闭，持久会话 tab-1 进入宽限期
	closedCount, orphanedCount := mgr.OnClientDisconnect(ctx, "ws-client-A")
	if closedCount != 1 || orphanedCount != 1 {
		t.Fatalf("断连分流计数异常: closed=%d orphaned=%d", closedCount, orphanedCount)
	}

	// 4. 宽限期内客户端重连，以同 ID 收养 tab-1，事务状态与保存点必须完整恢复
	adopted, err := mgr.Open(ctx, OpenOptions{
		SessionID:     "tab-1",
		ConnID:        saved.ConnID,
		OwnerClientID: "ws-client-B",
	})
	if err != nil || !adopted.Adopted || adopted.Tx.State != TxActive || len(adopted.Tx.Savepoints) != 1 {
		t.Fatalf("收养会话快照异常: res=%+v err=%v", adopted, err)
	}

	// 5. 测试 CloseByScope(onlyDisposable=true) 绝不误杀活跃事务会话
	killed := mgr.CloseByScope(ctx, saved.ConnID, "", true)
	if len(killed) != 0 {
		t.Fatalf("onlyDisposable=true 不应杀掉活跃业务会话: %v", killed)
	}

	// 6. 再次断连并等待超过 TTL，验证自动清扫回滚回收
	mgr.OnClientDisconnect(ctx, "ws-client-B")
	time.Sleep(300 * time.Millisecond)
	swept := mgr.SweepExpired(ctx)
	if swept != 1 {
		t.Fatalf("期望清扫 1 条过期孤儿会话，实际: %d", swept)
	}
	if len(mgr.ListSessions()) != 0 {
		t.Fatalf("清扫后应无剩余会话: %+v", mgr.ListSessions())
	}
}

func TestClassifyTxStatement(t *testing.T) {
	if got := ClassifyTxStatement(core.DialectMySQL, "-- 注释\nSTART TRANSACTION"); got.Kind != TxEffectBegin {
		t.Fatalf("MySQL START TRANSACTION 分类失败: %+v", got)
	}
	if got := ClassifyTxStatement(core.DialectOracle, "BEGIN do_work(); END;"); got.Kind != TxEffectNone {
		t.Fatalf("Oracle BEGIN 匿名块不应误判为事务开始: %+v", got)
	}
	if got := ClassifyTxStatement(core.DialectSQLServer, "ROLLBACK TRANSACTION sp1"); got.Kind != TxEffectRollbackTo || got.Name != "sp1" {
		t.Fatalf("T-SQL ROLLBACK TRANSACTION sp1 分类失败: %+v", got)
	}
	if got := ClassifyTxStatement(core.DialectKingbase, "/* 块注释 */ ROLLBACK TO SAVEPOINT s2"); got.Kind != TxEffectRollbackTo || got.Name != "s2" {
		t.Fatalf("Kingbase ROLLBACK TO SAVEPOINT 分类失败: %+v", got)
	}
}

func TestIdleReconnectOnlyWhenTxIdle(t *testing.T) {
	ctx := context.Background()
	reg := driver.NewDefaultRegistry()
	mgr := NewManager(reg, nil, time.Minute)
	mgr.idlePingThreshold = 5 * time.Millisecond
	defer mgr.CloseAll(ctx)

	dbFile := filepath.Join(t.TempDir(), "reconnect.sqlite")
	res, err := mgr.Open(ctx, OpenOptions{
		SessionID:     "tab-reconn",
		OwnerClientID: "ws-1",
		Mode:          ModePersistent,
		Profile: &core.ConnectionProfile{
			Name:     "reconn-sqlite",
			Driver:   core.DialectSQLite,
			FilePath: dbFile,
		},
	})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}

	// 同客户端幂等 Open 应直接成功而非 409
	again, err := mgr.Open(ctx, OpenOptions{
		SessionID:     res.SessionID,
		OwnerClientID: "ws-1",
		Mode:          ModePersistent,
	})
	if err != nil || !again.Adopted {
		t.Fatalf("同客户端幂等收养应成功: err=%v res=%+v", err, again)
	}

	// 模拟底层物理连接在空闲后断开（直接关闭底层 conn）
	ent, err := mgr.getEntry(res.SessionID)
	if err != nil {
		t.Fatalf("获取会话条目失败: %v", err)
	}
	_ = ent.conn.Close()
	time.Sleep(15 * time.Millisecond)

	// 在 TxIdle 空闲态下调用 WithConn 应自动探活并无感重连成功
	err = mgr.WithConn(ctx, res.SessionID, func(conn driver.Conn, _ SessionSummary) error {
		return conn.Ping(ctx)
	})
	if err != nil {
		t.Fatalf("非事务态空闲断链后应自动无感重连成功，实际失败: %v", err)
	}
}
