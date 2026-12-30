package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

func TestERColumnTemplates_BuiltinReadonlyAndMultiUserIsolation(t *testing.T) {
	st, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	alice := ERDiagramAccessContext{UserID: "u-alice", Username: "alice"}
	bob := ERDiagramAccessContext{UserID: "u-bob", Username: "bob"}
	admin := ERDiagramAccessContext{UserID: "u-admin", Username: "admin", IsAdmin: true}

	// 1. 初始列表包含 5 套只读内置模板（含国密敏感字段三件套）
	initial, err := st.ListERColumnTemplates(ctx, alice)
	if err != nil {
		t.Fatalf("ListERColumnTemplates failed: %v", err)
	}
	if len(initial) != 5 {
		t.Fatalf("expected 5 builtin templates, got %d", len(initial))
	}
	hasGM := false
	for _, tpl := range initial {
		if tpl.ID == "builtin:gm-sensitive-triplet" && tpl.Builtin && tpl.SupportsPrefix && len(tpl.Columns) == 3 {
			hasGM = true
		}
	}
	if !hasGM {
		t.Fatalf("expected builtin:gm-sensitive-triplet with 3 columns and SupportsPrefix=true")
	}

	// 2. 内置只读模板严禁修改或删除
	_, err = st.UpsertERColumnTemplate(ctx, ERColumnTemplate{
		ID:      "builtin:snowflake-pk",
		Name:    "试图篡改内置模板",
		Columns: []ERColumnTemplateColumn{{Name: "id", DataType: "bigint"}},
	}, admin)
	var dbErr *core.DbError
	if !errors.As(err, &dbErr) || dbErr.Code != core.CodeForbidden {
		t.Fatalf("expected Forbidden when editing builtin template, got: %v", err)
	}
	err = st.DeleteERColumnTemplate(ctx, "builtin:snowflake-pk", admin)
	if !errors.As(err, &dbErr) || dbErr.Code != core.CodeForbidden {
		t.Fatalf("expected Forbidden when deleting builtin template, got: %v", err)
	}

	// 3. Alice 创建自定义模板：Alice 可见可改，Bob 不可见且无权改/删，Admin 可见可删
	created, err := st.UpsertERColumnTemplate(ctx, ERColumnTemplate{
		Name:        "通用双码映射组",
		Category:    "custom",
		Description: "标准业务码 + 外部扩展码",
		Columns: []ERColumnTemplateColumn{
			{Name: "biz_code", DataType: "varchar(16)", Nullable: false, Comment: "标准业务编码", AddIndex: true},
			{Name: "ext_code", DataType: "varchar(16)", Nullable: true, Comment: "外部扩展编码"},
		},
	}, alice)
	if err != nil {
		t.Fatalf("Alice create template failed: %v", err)
	}
	if created.ID == "" || created.Builtin || created.OwnerUserID != "u-alice" {
		t.Fatalf("unexpected created template: %+v", created)
	}

	aliceList, _ := st.ListERColumnTemplates(ctx, alice)
	bobList, _ := st.ListERColumnTemplates(ctx, bob)
	adminList, _ := st.ListERColumnTemplates(ctx, admin)
	if len(aliceList) != 6 || len(bobList) != 5 || len(adminList) != 6 {
		t.Fatalf("unexpected user isolation counts: alice=%d bob=%d admin=%d", len(aliceList), len(bobList), len(adminList))
	}

	// Bob 越权修改/删除必须报 Forbidden
	_, err = st.UpsertERColumnTemplate(ctx, ERColumnTemplate{
		ID:      created.ID,
		Name:    "Bob 试图覆盖",
		Columns: created.Columns,
	}, bob)
	if !errors.As(err, &dbErr) || dbErr.Code != core.CodeForbidden {
		t.Fatalf("expected Forbidden when Bob edits Alice's template, got: %v", err)
	}
	err = st.DeleteERColumnTemplate(ctx, created.ID, bob)
	if !errors.As(err, &dbErr) || dbErr.Code != core.CodeForbidden {
		t.Fatalf("expected Forbidden when Bob deletes Alice's template, got: %v", err)
	}

	// Alice 更新自身模板后，Admin 删除成功
	updated, err := st.UpsertERColumnTemplate(ctx, ERColumnTemplate{
		ID:      created.ID,
		Name:    "通用双码映射组 v2",
		Columns: created.Columns,
	}, alice)
	if err != nil || updated.Name != "通用双码映射组 v2" {
		t.Fatalf("Alice update failed: %+v err=%v", updated, err)
	}
	if err := st.DeleteERColumnTemplate(ctx, created.ID, admin); err != nil {
		t.Fatalf("Admin delete failed: %v", err)
	}
	afterDelete, _ := st.ListERColumnTemplates(ctx, alice)
	if len(afterDelete) != 5 {
		t.Fatalf("expected back to 5 builtin templates after delete, got %d", len(afterDelete))
	}
}
