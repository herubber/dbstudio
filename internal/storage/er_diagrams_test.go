package storage

import (
	"context"
	"testing"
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
