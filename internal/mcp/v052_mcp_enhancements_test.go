package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestV052_BudgetValidJSONEnvelopeAndScenarioPatchAndNewTools(t *testing.T) {
	ctx := context.Background()
	h := newOpsTestHarness(t, true)
	seedSQLiteForPATTest(t, h, h.devConn.ConnID, `
		CREATE TABLE orgs (id INTEGER PRIMARY KEY, name TEXT, is_del INTEGER DEFAULT 0);
		CREATE TABLE members (id INTEGER PRIMARY KEY, org_id INTEGER, status INTEGER, is_del INTEGER DEFAULT 0);
		INSERT INTO orgs VALUES (1, '总院', 0);
		INSERT INTO members VALUES (10, 1, 1, 0), (11, 888, 9, 0);
	`)

	// 1. 验证 64KB 预算保护绝不破坏 JSON 结构（返回 100% 合法 JSON 信封）
	hugePayload, _ := json.Marshal(map[string]any{
		"diagram_id": "er-big",
		"count":      999,
		"blob":       strings.Repeat("这是一段非常长的中文说明内容_", 3500),
	})
	clipped := enforceToolResultBudgetForTool("list_er_scenarios", CallToolResult{
		Content: []ContentBlock{{Type: "text", Text: string(hugePayload)}},
	}, 64*1024)
	var envelope map[string]any
	if err := json.Unmarshal([]byte(clipped.Content[0].Text), &envelope); err != nil {
		t.Fatalf("超 64KB 截断后必须保持合法 JSON，解析报错: %v", err)
	}
	if truncated, _ := envelope["truncated"].(bool); !truncated {
		t.Fatalf("期望 truncated=true，实际: %+v", envelope)
	}
	if code, _ := envelope["error_code"].(string); code != "RESPONSE_TOO_LARGE_FOR_INLINE" {
		t.Fatalf("期望 error_code=RESPONSE_TOO_LARGE_FOR_INLINE，实际: %+v", envelope)
	}

	// 2. 验证 run_readonly_batch MCP 端到端
	batchRes := h.srv.callTool(ctx, "run_readonly_batch", map[string]any{
		"conn_id": h.devConn.ConnID,
		"queries": []map[string]any{
			{"name": "org_cnt", "sql": "SELECT COUNT(*) AS c FROM orgs"},
			{"name": "mem_cnt", "sql": "SELECT COUNT(*) AS c FROM members"},
		},
	})
	if batchRes.IsError || !strings.Contains(batchRes.Content[0].Text, `"succeeded_count": 2`) {
		t.Fatalf("run_readonly_batch 失败: %s", batchRes.Content[0].Text)
	}

	// 3. 创建 ER 图并测试 get_er_diagram(view="none") + upsert_er_scenarios(patch=true) + list_er_scenarios(scenario_ids)
	createRes := h.srv.callTool(ctx, "create_er_diagram", map[string]any{
		"name":           "v052-mcp-er",
		"conn_id":        h.devConn.ConnID,
		"introspect_all": true,
		"relations": []map[string]any{
			{"source": "members", "source_column": "org_id", "target": "orgs", "target_column": "id", "relation_kind": "logical"},
		},
		"annotations": []map[string]any{
			{
				"id":        "enum-status",
				"type":      "enumCard",
				"title":     "成员状态",
				"attach_to": "members.status",
				"enum_items": []map[string]any{
					{"code": "1", "label": "在籍"},
					{"code": "2", "label": "已离院"},
				},
			},
		},
		"scenarios": []map[string]any{
			{
				"title":    "场景A",
				"markdown": "保留原文：超过五万字的长篇业务规则说明",
				"bindings": []map[string]any{{"target": "members"}},
				"sample_datasets": []map[string]any{
					{"table": "members", "rows": []map[string]any{{"id": 10, "status": 1}}},
				},
				"steps": []map[string]any{
					{"title": "步骤1", "note": "原始步骤说明", "focus_tables": []string{"members"}},
				},
			},
			{
				"title":    "场景B",
				"markdown": "场景B说明",
			},
		},
	})
	if createRes.IsError {
		t.Fatalf("create_er_diagram 失败: %s", createRes.Content[0].Text)
	}
	var createdObj struct {
		Diagram struct {
			ID string `json:"id"`
		} `json:"diagram"`
	}
	_ = json.Unmarshal([]byte(createRes.Content[0].Text), &createdObj)
	did := createdObj.Diagram.ID

	// view="none" 仅拉元信息与 lint（零节点噪音）
	noneRes := h.srv.callTool(ctx, "get_er_diagram", map[string]any{
		"diagram_id":   did,
		"view":         "none",
		"include_lint": true,
	})
	if noneRes.IsError || !strings.Contains(noneRes.Content[0].Text, `"view_mode": "none"`) || !strings.Contains(noneRes.Content[0].Text, `"integrity_score"`) {
		t.Fatalf("get_er_diagram(view=none, include_lint=true) 不符合预期: %s", noneRes.Content[0].Text)
	}

	// upsert_er_scenarios(patch=true) 仅追加 row_highlights，验证旧 markdown 和 step.note 100% 保留！
	patchScRes := h.srv.callTool(ctx, "upsert_er_scenarios", map[string]any{
		"diagram_id": did,
		"patch":      true,
		"scenarios": []map[string]any{
			{
				"title": "场景A",
				"steps": []map[string]any{
					{
						"title": "步骤1",
						"row_highlights": []map[string]any{
							{"dataset_index": 0, "row_index": 0, "kind": "added", "note": "新下单"},
						},
					},
				},
			},
		},
	})
	if patchScRes.IsError {
		t.Fatalf("upsert_er_scenarios(patch=true) 失败: %s", patchScRes.Content[0].Text)
	}
	// scenario_ids 精准拉取单场景
	listOneRes := h.srv.callTool(ctx, "list_er_scenarios", map[string]any{
		"diagram_id":   did,
		"scenario_ids": []string{"场景A"},
	})
	if listOneRes.IsError {
		t.Fatalf("list_er_scenarios(scenario_ids) 失败: %s", listOneRes.Content[0].Text)
	}
	txt := listOneRes.Content[0].Text
	if !strings.Contains(txt, `"count": 1`) || !strings.Contains(txt, "保留原文") || !strings.Contains(txt, "原始步骤说明") || !strings.Contains(txt, "新下单") {
		t.Fatalf("patch=true + scenario_ids 过滤合并结果异常: %s", txt)
	}

	// 4. audit_er_data_integrity MCP 端到端
	auditRes := h.srv.callTool(ctx, "audit_er_data_integrity", map[string]any{
		"diagram_id": did,
	})
	if auditRes.IsError || !strings.Contains(auditRes.Content[0].Text, `"violated_checks": 2`) {
		t.Fatalf("audit_er_data_integrity 失败: %s", auditRes.Content[0].Text)
	}

	// 5. precheck_migration_sql MCP 端到端
	preRes := h.srv.callTool(ctx, "precheck_migration_sql", map[string]any{
		"conn_id": h.devConn.ConnID,
		"sql":     "ALTER TABLE members ADD COLUMN remark TEXT;",
	})
	if preRes.IsError || !strings.Contains(preRes.Content[0].Text, `"rolled_back": true`) || !strings.Contains(preRes.Content[0].Text, `"remark"`) {
		t.Fatalf("precheck_migration_sql 失败: %s", preRes.Content[0].Text)
	}

	// 6. export_er_diagram(storyboard_svg, audience_mode="business")
	sbRes := h.srv.callTool(ctx, "export_er_diagram", map[string]any{
		"diagram_id":    did,
		"format":        "storyboard_svg",
		"scenario_id":   "场景A",
		"audience_mode": "business",
	})
	if sbRes.IsError || !strings.Contains(sbRes.Content[0].Text, "故事板：场景A") {
		t.Fatalf("export_er_diagram(storyboard_svg) 失败: %s", sbRes.Content[0].Text)
	}

	// 7. visualize_sql_on_er(format="svg")
	vizRes := h.srv.callTool(ctx, "visualize_sql_on_er", map[string]any{
		"diagram_id": did,
		"sql":        "SELECT m.id, o.name FROM members m JOIN orgs o ON m.org_id = o.id",
		"format":     "svg",
	})
	if vizRes.IsError || !strings.Contains(vizRes.Content[0].Text, "SQL 执行路径叠加视图") {
		t.Fatalf("visualize_sql_on_er 失败: %s", vizRes.Content[0].Text)
	}

	// 8. diff_er_diagrams (自对比 + 导出 SVG)
	diffRes := h.srv.callTool(ctx, "diff_er_diagrams", map[string]any{
		"left_diagram_id":  did,
		"right_diagram_id": did,
		"export_format":    "svg",
	})
	if diffRes.IsError || !strings.Contains(diffRes.Content[0].Text, "ER 结构差异评审图") {
		t.Fatalf("diff_er_diagrams 失败: %s", diffRes.Content[0].Text)
	}

	// 9. 验证 remote_proxy 拦截新导出工具的 output_path
	rewritten, outPath := interceptRemoteExportOutputPath([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"diff_er_diagrams","arguments":{"left_diagram_id":"a","export_format":"docx","output_path":"/tmp/diff.docx"}}}`))
	if outPath != "/tmp/diff.docx" || !strings.Contains(string(rewritten), `"delivery":"ticket"`) {
		t.Fatalf("remote_proxy 应拦截 diff_er_diagrams(output_path): path=%s body=%s", outPath, string(rewritten))
	}
}
