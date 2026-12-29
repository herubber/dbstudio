package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestERDiagramCRUDAndRenamePreservesPayload(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	payload := `{"version":1,"nodes":[{"id":"public.users","position":{"x":40,"y":60}}],"edges":[]}`

	created, err := st.SaveERDiagram(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{
			Name:        "订单核心模型",
			Description: "含用户与订单逻辑关系",
			ConnID:      "conn-pg-1",
			ConnName:    "Prod PG",
			Driver:      "postgres",
			Database:    "shop",
			Schema:      "public",
			NodeCount:   2,
			EdgeCount:   1,
		},
		PayloadJSON: payload,
	})
	if err != nil {
		t.Fatalf("SaveERDiagram create failed: %v", err)
	}
	if created.ID == "" || created.Name != "订单核心模型" {
		t.Fatalf("unexpected created record: %+v", created)
	}

	// 按作用域过滤列出
	list, err := st.ListERDiagrams(ctx, ERDiagramFilter{
		ConnID:   "conn-pg-1",
		Database: "SHOP",
		Schema:   "PUBLIC",
	})
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("ListERDiagrams by scope mismatch: list=%+v err=%v", list, err)
	}

	// 仅重命名（PayloadJSON 留空）必须完整保留原画布快照、节点数与连线数
	renamed, err := st.SaveERDiagram(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{
			ID:   created.ID,
			Name: "订单与会员 ER 图",
		},
	})
	if err != nil {
		t.Fatalf("SaveERDiagram rename failed: %v", err)
	}
	if renamed.Name != "订单与会员 ER 图" || renamed.PayloadJSON != payload || renamed.NodeCount != 2 || renamed.EdgeCount != 1 {
		t.Fatalf("rename did not preserve payload/meta: %+v", renamed)
	}

	got, err := st.GetERDiagram(ctx, created.ID)
	if err != nil || got.Name != "订单与会员 ER 图" || got.PayloadJSON != payload {
		t.Fatalf("GetERDiagram mismatch: got=%+v err=%v", got, err)
	}

	if err := st.DeleteERDiagram(ctx, created.ID); err != nil {
		t.Fatalf("DeleteERDiagram failed: %v", err)
	}
	if _, err := st.GetERDiagram(ctx, created.ID); err == nil {
		t.Fatalf("expected not found after delete")
	}
}

func TestERDiagramOptimisticLockRevisionsAndMultiUserIsolation(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	// 准备：管理员私有连接 + 团队共享连接
	adminPrivate, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "admin-private-db",
		Driver:        core.DialectSQLite,
		FilePath:      dir + "/admin.db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "private",
	})
	if err != nil {
		t.Fatalf("save admin private conn failed: %v", err)
	}
	sharedConn, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "team-shared-db",
		Driver:        core.DialectSQLite,
		FilePath:      dir + "/shared.db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "shared",
	})
	if err != nil {
		t.Fatalf("save shared conn failed: %v", err)
	}

	adminAccess := ERDiagramAccessContext{UserID: "builtin-admin", Username: "admin", IsAdmin: true, IncludeAll: false}
	aliceAccess := ERDiagramAccessContext{UserID: "u-alice", Username: "alice", IsAdmin: false, IncludeAll: false}
	bobAccess := ERDiagramAccessContext{UserID: "u-bob", Username: "bob", IsAdmin: false, IncludeAll: false}

	// 1. 管理员在私有连接下建 ER 图
	privER, err := st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{
			Name:     "管理员私密模型",
			ConnID:   adminPrivate.ConnID,
			ConnName: adminPrivate.Name,
		},
		PayloadJSON: `{"version":1,"nodes":[],"edges":[]}`,
	}, adminAccess, SaveERDiagramOptions{})
	if err != nil {
		t.Fatalf("create private ER failed: %v", err)
	}

	// 普通成员不可见、不可读、不可删他人私有连接 ER 图
	aliceList, err := st.ListERDiagramsForAccess(ctx, ERDiagramFilter{}, aliceAccess)
	if err != nil || len(aliceList) != 0 {
		t.Fatalf("alice should not see admin private ER: list=%+v err=%v", aliceList, err)
	}
	if _, err := st.GetERDiagramForAccess(ctx, privER.ID, aliceAccess); err == nil {
		t.Fatalf("alice must be forbidden from reading admin private ER")
	}
	if err := st.DeleteERDiagramForAccess(ctx, privER.ID, aliceAccess, 0); err == nil {
		t.Fatalf("alice must be forbidden from deleting admin private ER")
	}

	// 2. Alice 在共享连接下建 ER 图，Bob 可读但不可覆盖/删除
	sharedER, err := st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{
			Name:      "共享业务模型 v1",
			ConnID:    sharedConn.ConnID,
			ConnName:  sharedConn.Name,
			NodeCount: 1,
		},
		PayloadJSON: `{"version":1,"nodes":[{"id":"users"}],"edges":[]}`,
	}, aliceAccess, SaveERDiagramOptions{})
	if err != nil {
		t.Fatalf("alice create shared ER failed: %v", err)
	}
	if _, err := st.GetERDiagramForAccess(ctx, sharedER.ID, bobAccess); err != nil {
		t.Fatalf("bob should be able to read shared conn ER: %v", err)
	}
	if _, err := st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{ID: sharedER.ID, Name: "被篡改"},
	}, bobAccess, SaveERDiagramOptions{}); err == nil {
		t.Fatalf("bob must not overwrite alice's ER diagram")
	}

	// 3. 乐观锁冲突检测 + 自动修订留档 + 安全回滚
	v2, err := st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{ID: sharedER.ID, Name: "共享业务模型 v2", NodeCount: 2},
		PayloadJSON:           `{"version":1,"nodes":[{"id":"users"},{"id":"orders"}],"edges":[]}`,
	}, aliceAccess, SaveERDiagramOptions{
		ExpectedUpdatedAtMs: sharedER.UpdatedAtMs,
		ChangeSummary:       "新增 orders 表",
	})
	if err != nil {
		t.Fatalf("save v2 failed: %v", err)
	}
	// 用旧时间戳再次写入必须触发 CONFLICT
	_, err = st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{ID: sharedER.ID, Name: "过时写入"},
	}, aliceAccess, SaveERDiagramOptions{ExpectedUpdatedAtMs: sharedER.UpdatedAtMs})
	if err == nil {
		t.Fatalf("expected optimistic lock conflict")
	}
	var dbErr *core.DbError
	if !errors.As(err, &dbErr) || dbErr.Code != core.CodeConflict {
		t.Fatalf("expected CodeConflict, got %v", err)
	}

	revs, err := st.ListERDiagramRevisions(ctx, sharedER.ID, aliceAccess, 10)
	if err != nil || len(revs) != 1 || revs[0].Name != "共享业务模型 v1" {
		t.Fatalf("unexpected revisions: %+v err=%v", revs, err)
	}

	restored, err := st.RollbackERDiagram(ctx, sharedER.ID, revs[0].ID, aliceAccess, v2.UpdatedAtMs)
	if err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	if restored.Name != "共享业务模型 v1" || restored.NodeCount != 1 {
		t.Fatalf("unexpected restored record: %+v", restored)
	}
	// 回滚前也自动留档了 v2，因此现在应有 2 条修订
	revsAfter, err := st.ListERDiagramRevisions(ctx, sharedER.ID, aliceAccess, 10)
	if err != nil || len(revsAfter) != 2 {
		t.Fatalf("expected 2 revisions after rollback, got %+v err=%v", revsAfter, err)
	}
}

func TestERDiagramExternalSourceConnPermissionGuard(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()

	adminPrivate, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "secret-admin-db",
		Driver:        core.DialectSQLite,
		FilePath:      dir + "/secret.db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "private",
	})
	if err != nil {
		t.Fatalf("save admin private conn failed: %v", err)
	}
	sharedA, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "shared-a",
		Driver:        core.DialectSQLite,
		FilePath:      dir + "/a.db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "shared",
	})
	if err != nil {
		t.Fatalf("save sharedA failed: %v", err)
	}
	sharedB, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "shared-b",
		Driver:        core.DialectSQLite,
		FilePath:      dir + "/b.db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "shared",
	})
	if err != nil {
		t.Fatalf("save sharedB failed: %v", err)
	}

	aliceAccess := ERDiagramAccessContext{UserID: "u-alice", Username: "alice", IsAdmin: false, IncludeAll: false}

	// 普通成员尝试在 payload 中植入管理员私有连接 source_conn_id 必须被拦截
	maliciousPayload := `{"version":1,"nodes":[{"id":"ext:` + adminPrivate.ConnID + `:main:users","position":{"x":10,"y":20},"entity":{"id":"ext:` + adminPrivate.ConnID + `:main:users","table":"users","source_conn_id":"` + adminPrivate.ConnID + `","source_database":"main","columns":[]}}],"edges":[]}`
	_, err = st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{
			Name:   "恶意跨连借壳探测",
			ConnID: sharedA.ConnID,
		},
		PayloadJSON: maliciousPayload,
	}, aliceAccess, SaveERDiagramOptions{})
	if err == nil {
		t.Fatalf("expected forbidden when embedding unauthorized external source_conn_id")
	}
	var dbErr *core.DbError
	if !errors.As(err, &dbErr) || dbErr.Code != core.CodeForbidden {
		t.Fatalf("expected CodeForbidden, got %v", err)
	}

	// 植入自己可见的共享连接 source_conn_id 则允许保存
	validExtPayload := `{"version":1,"nodes":[{"id":"ext:` + sharedB.ConnID + `:main:accounts","position":{"x":10,"y":20},"entity":{"id":"ext:` + sharedB.ConnID + `:main:accounts","table":"accounts","source_conn_id":"` + sharedB.ConnID + `","source_database":"main","columns":[]}}],"edges":[]}`
	saved, err := st.SaveERDiagramWithOptions(ctx, SavedERDiagram{
		SavedERDiagramSummary: SavedERDiagramSummary{
			Name:   "合法跨库全景图",
			ConnID: sharedA.ConnID,
		},
		PayloadJSON: validExtPayload,
	}, aliceAccess, SaveERDiagramOptions{})
	if err != nil || saved.ID == "" {
		t.Fatalf("expected valid external shared source_conn_id to succeed, err=%v", err)
	}
}
