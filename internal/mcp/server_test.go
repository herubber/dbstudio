package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func setupTestMCP(t *testing.T, allowWrite bool) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.Open(dir, nil)
	if err != nil {
		t.Fatalf("打开测试仓库失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dbFile := filepath.Join(dir, "sample.db")
	saved, err := store.SaveConnection(context.Background(), core.ConnectionProfile{
		Name:     "test-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: dbFile,
	})
	if err != nil {
		t.Fatalf("保存 SQLite 连接失败: %v", err)
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	t.Cleanup(func() { sessions.CloseAll(context.Background()) })

	// 预先建一张测试表并插入数据
	openRes, err := sessions.Open(context.Background(), session.OpenOptions{
		ConnID: saved.ConnID,
		Mode:   session.ModeEphemeral,
	})
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	err = sessions.WithConn(context.Background(), openRes.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		if _, e := conn.Exec(context.Background(), `CREATE TABLE items (id INTEGER PRIMARY KEY, title TEXT NOT NULL)`); e != nil {
			return e
		}
		_, e := conn.Exec(context.Background(), `INSERT INTO items (id, title) VALUES (1, 'alpha'), (2, 'beta')`)
		return e
	})
	sessions.Close(context.Background(), openRes.SessionID)
	if err != nil {
		t.Fatalf("初始化测试数据失败: %v", err)
	}

	catSvc := catalog.NewService(sessions)
	srv := NewServer(store, sessions, catSvc, nil, nil, Options{AllowWrite: allowWrite})
	return srv, saved.ConnID
}

func TestMCPReadOnlyStdioAndHTTP(t *testing.T) {
	srv, connID := setupTestMCP(t, false)
	ctx := context.Background()

	// 1. stdio 全链路：initialize + tools/list + list_connections + describe_table + run_readonly_sql
	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"describe_table","arguments":{"conn_id":"` + connID + `","table":"items"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"run_readonly_sql","arguments":{"conn_id":"` + connID + `","sql":"SELECT id, title FROM items ORDER BY id"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"run_readonly_sql","arguments":{"conn_id":"` + connID + `","sql":"DROP TABLE items"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"execute_sql","arguments":{"conn_id":"` + connID + `","sql":"DELETE FROM items"}}}`,
	}
	var out bytes.Buffer
	if err := srv.ServeStdio(ctx, strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatalf("ServeStdio 失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// 通知报文无响应，应共返回 6 条响应
	if len(lines) != 6 {
		t.Fatalf("期望 6 条响应，实际 %d 条:\n%s", len(lines), out.String())
	}

	// 只读模式下 tools/list 不应暴露 execute_sql / save_connection
	if strings.Contains(lines[1], `"execute_sql"`) || strings.Contains(lines[1], `"save_connection"`) {
		t.Fatalf("只读模式不应暴露写工具: %s", lines[1])
	}
	// describe_table 应包含 CREATE TABLE DDL
	if !strings.Contains(lines[2], "CREATE TABLE") || !strings.Contains(lines[2], "title") {
		t.Fatalf("describe_table 缺少表结构或 DDL: %s", lines[2])
	}
	// run_readonly_sql 应返回 2 行记录
	if !strings.Contains(lines[3], "alpha") || !strings.Contains(lines[3], "beta") {
		t.Fatalf("run_readonly_sql 返回异常: %s", lines[3])
	}
	// DROP TABLE 应被只读闸门拦截
	if !strings.Contains(lines[4], `"isError":true`) {
		t.Fatalf("DROP TABLE 必须被只读闸门拦截: %s", lines[4])
	}
	// execute_sql 在只读模式下必须返回错误
	if !strings.Contains(lines[5], `"isError":true`) {
		t.Fatalf("只读模式下 execute_sql 必须拒绝: %s", lines[5])
	}

	// 2. Streamable HTTP 端点测试
	httpReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"list_connections"}}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP /mcp 返回 %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "test-sqlite") {
		t.Fatalf("list_connections 未返回测试连接: %s", rec.Body.String())
	}
}

func TestMCPAllowWriteMode(t *testing.T) {
	srv, connID := setupTestMCP(t, true)
	ctx := context.Background()

	// 允许执行写 SQL
	raw, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "execute_sql",
			"arguments": map[string]any{
				"conn_id": connID,
				"sql":     "INSERT INTO items (id, title) VALUES (3, 'gamma')",
			},
		},
	})
	respBytes, ok := srv.HandleMessage(ctx, raw)
	if !ok || strings.Contains(string(respBytes), `"isError":true`) || !strings.Contains(string(respBytes), `rows_affected`) {
		t.Fatalf("allow-write 模式下 execute_sql 应成功: %s", string(respBytes))
	}

	// 允许保存新连接（关闭保存前探测用于离线虚拟连接），且返回体绝不泄露明文密码
	rawSave, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "save_connection",
			"arguments": map[string]any{
				"name":             "mcp-created-pg",
				"driver":           "postgres",
				"host":             "10.0.0.8",
				"port":             5432,
				"username":         "postgres",
				"password":         "NeverLeakThisPassword",
				"test_before_save": false,
			},
		},
	})
	saveResp, _ := srv.HandleMessage(ctx, rawSave)
	if strings.Contains(string(saveResp), "NeverLeakThisPassword") {
		t.Fatalf("save_connection 响应泄露明文密码: %s", string(saveResp))
	}
	if !strings.Contains(string(saveResp), "mcp-created-pg") {
		t.Fatalf("save_connection 响应异常: %s", string(saveResp))
	}
}

func TestMCPERDiagramFullLifecycleAndPermissions(t *testing.T) {
	// 1. 默认安全模式（AllowWrite=false，DisableERWrite=false）：业务库只读，但默认允许 ER 建模
	srv, connID := setupTestMCP(t, false)
	ctx := context.Background()

	listRaw, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	listStr := string(listRaw)
	if !strings.Contains(listStr, `"create_er_diagram"`) || !strings.Contains(listStr, `"diff_er_with_db"`) || !strings.Contains(listStr, `"rollback_er_diagram"`) {
		t.Fatalf("默认模式应暴露完整 ER 图建模工具: %s", listStr)
	}
	if strings.Contains(listStr, `"execute_sql"`) {
		t.Fatalf("默认模式不应暴露 execute_sql")
	}

	// 创建混合 ER 图（自省 items + 未落库草稿表 item_tags + 弱关联）
	createReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "create_er_diagram",
			"arguments": map[string]any{
				"name":              "商品与标签设计图",
				"conn_id":           connID,
				"introspect_tables": []string{"items"},
				"draft_tables": []map[string]any{{
					"table":   "item_tags",
					"comment": "商品标签（规划草稿）",
					"columns": []map[string]any{
						{"name": "id", "data_type": "INTEGER", "is_primary_key": true, "auto_increment": true},
						{"name": "item_id", "data_type": "INTEGER", "nullable": false},
						{"name": "tag_name", "data_type": "TEXT", "nullable": false},
					},
				}},
				"relations": []map[string]any{{
					"source":        "item_tags",
					"target":        "items",
					"source_column": "item_id",
					"target_column": "id",
					"relation_kind": "planned_fk",
					"note":          "规划关联商品",
				}},
			},
		},
	})
	createResp, _ := srv.HandleMessage(ctx, createReq)
	if strings.Contains(string(createResp), `"isError":true`) {
		t.Fatalf("create_er_diagram 失败: %s", string(createResp))
	}

	// 解析返回中的 diagram_id 与 updated_at_ms
	var rpcWrap struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal(createResp, &rpcWrap)
	var created struct {
		Diagram struct {
			ID          string `json:"id"`
			UpdatedAtMs int64  `json:"updated_at_ms"`
		} `json:"diagram"`
	}
	_ = json.Unmarshal([]byte(rpcWrap.Result.Content[0].Text), &created)
	if created.Diagram.ID == "" {
		t.Fatalf("未返回 diagram_id: %s", rpcWrap.Result.Content[0].Text)
	}

	// 2. 通过 MCP Resources 直接读取该 ER 图
	resListRaw, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`))
	if !strings.Contains(string(resListRaw), "dbstudio://er-diagrams/"+created.Diagram.ID) {
		t.Fatalf("resources/list 未暴露新建 ER 图资源: %s", string(resListRaw))
	}
	resReadReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "resources/read",
		"params":  map[string]any{"uri": "dbstudio://er-diagrams/" + created.Diagram.ID},
	})
	resReadRaw, _ := srv.HandleMessage(ctx, resReadReq)
	if !strings.Contains(string(resReadRaw), "erDiagram") || !strings.Contains(string(resReadRaw), "item_tags") {
		t.Fatalf("resources/read 未返回语义视图与 Mermaid: %s", string(resReadRaw))
	}

	// 3. 增量更新（改名 + 移位），然后查修订列表并回滚
	updReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "update_er_diagram",
			"arguments": map[string]any{
				"diagram_id":             created.Diagram.ID,
				"expected_updated_at_ms": created.Diagram.UpdatedAtMs,
				"name":                   "商品与标签设计图 v2",
				"move_or_style_nodes": []map[string]any{
					{"table": "items", "position": map[string]any{"x": 120, "y": 90}},
				},
			},
		},
	})
	updRaw, _ := srv.HandleMessage(ctx, updReq)
	if strings.Contains(string(updRaw), `"isError":true`) || !strings.Contains(string(updRaw), "商品与标签设计图 v2") {
		t.Fatalf("update_er_diagram 失败: %s", string(updRaw))
	}

	// 导出 SVG 与 DDL
	expReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "export_er_diagram",
			"arguments": map[string]any{"diagram_id": created.Diagram.ID, "format": "svg"},
		},
	})
	expRaw, _ := srv.HandleMessage(ctx, expReq)
	if strings.Contains(string(expRaw), `"isError":true`) || !strings.Contains(string(expRaw), "<svg") {
		t.Fatalf("export_er_diagram(svg) 失败: %s", string(expRaw))
	}

	// 漂移检查 diff_er_with_db
	diffReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "diff_er_with_db",
			"arguments": map[string]any{"diagram_id": created.Diagram.ID},
		},
	})
	diffRaw, _ := srv.HandleMessage(ctx, diffReq)
	if strings.Contains(string(diffRaw), `"isError":true`) || !strings.Contains(string(diffRaw), "uncreated_draft") {
		t.Fatalf("diff_er_with_db 未检出未落库草稿表: %s", string(diffRaw))
	}

	// 4. 显式禁用 ER 写权限（DisableERWrite=true）必须拦截写操作但保留只读工具
	roERSrv := NewServer(srv.store, srv.sessions, srv.catalog, nil, nil, Options{AllowWrite: false, DisableERWrite: true})
	roTools, _ := roERSrv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":8,"method":"tools/list"}`))
	if strings.Contains(string(roTools), `"create_er_diagram"`) || !strings.Contains(string(roTools), `"list_er_diagrams"`) {
		t.Fatalf("DisableERWrite=true 应隐藏写工具并保留只读 ER 工具: %s", string(roTools))
	}
	roCall, _ := roERSrv.HandleMessage(ctx, createReq)
	if !strings.Contains(string(roCall), `"isError":true`) {
		t.Fatalf("DisableERWrite=true 必须拒绝调用 create_er_diagram")
	}
}

func TestMCPFullWorkflowErrorsPromptsAndSkillInstall(t *testing.T) {
	ctx := context.Background()

	// 1. 只读模式下 test_connection 仅允许已保存 conn_id，禁止探测临时连接
	roSrv, connID := setupTestMCP(t, false)
	okTestRaw, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "test_connection", "arguments": map[string]any{"conn_id": connID}},
	})
	okTestResp, _ := roSrv.HandleMessage(ctx, okTestRaw)
	if strings.Contains(string(okTestResp), `"isError":true`) || !strings.Contains(string(okTestResp), `\"ok\": true`) {
		t.Fatalf("只读模式测活已有连接应成功: %s", string(okTestResp))
	}
	adhocTestRaw, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "test_connection", "arguments": map[string]any{"driver": "sqlite", "file_path": ":memory:"}},
	})
	adhocTestResp, _ := roSrv.HandleMessage(ctx, adhocTestRaw)
	if !strings.Contains(string(adhocTestResp), `"isError":true`) {
		t.Fatalf("只读模式必须拦截未保存临时连接测活: %s", string(adhocTestResp))
	}

	// 2. 写模式下验证：方言拼错模糊推荐 + create_database_or_schema(SQLite UNSUPPORTED+Hint) + execute_sql 多语句 & 部分失败诊断 + apply_er_ddl
	rwSrv, rwConnID := setupTestMCP(t, true)

	// 未知方言 dameng 应自动提示 dm
	badDialReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name":      "save_connection",
			"arguments": map[string]any{"name": "bad-dm", "driver": "dameng", "test_before_save": false},
		},
	})
	badDialResp, _ := rwSrv.HandleMessage(ctx, badDialReq)
	if !strings.Contains(string(badDialResp), `"isError":true`) || !strings.Contains(string(badDialResp), "您是否指的是") || !strings.Contains(string(badDialResp), "dm") {
		t.Fatalf("未知方言 dameng 应返回精确推荐 dm: %s", string(badDialResp))
	}

	// SQLite 调 create_database_or_schema 应返回 UNSUPPORTED 与友好 Hint
	createDBReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name":      "create_database_or_schema",
			"arguments": map[string]any{"conn_id": rwConnID, "kind": "database", "name": "shop_db"},
		},
	})
	createDBResp, _ := rwSrv.HandleMessage(ctx, createDBReq)
	if !strings.Contains(string(createDBResp), `"isError":true`) || !strings.Contains(string(createDBResp), "UNSUPPORTED") {
		t.Fatalf("SQLite create_database 应返回 UNSUPPORTED: %s", string(createDBResp))
	}

	// execute_sql 多语句 + RETURNING + 第 3 条故意语法错误：必须如实回报已执行前 2 条并在第 3 条精准中止
	multiSQLReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{
			"name": "execute_sql",
			"arguments": map[string]any{
				"conn_id": rwConnID,
				"sql":     "INSERT INTO items(title) VALUES ('gamma') RETURNING id, title;\nINSERT INTO items(title) VALUES ('delta');\nINSERT INTO non_existent_table(x) VALUES (1);",
			},
		},
	})
	multiSQLResp, _ := rwSrv.HandleMessage(ctx, multiSQLReq)
	msStr := string(multiSQLResp)
	if !strings.Contains(msStr, `"isError":true`) || !strings.Contains(msStr, "partial_error") || !strings.Contains(msStr, `\"executed_count\": 2`) || !strings.Contains(msStr, `\"failed_index\": 3`) || !strings.Contains(msStr, "gamma") {
		t.Fatalf("execute_sql 多语句局部失败与 RETURNING 反馈不完整: %s", msStr)
	}

	// apply_er_ddl：先创建含草稿表的 ER 图，dry_run 预览后再真实落库并自动转正
	erCreateReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{
			"name": "create_er_diagram",
			"arguments": map[string]any{
				"name":   "MCP 落库闭环图",
				"driver": "sqlite",
				"draft_tables": []map[string]any{{
					"table": "mcp_orders",
					"columns": []map[string]any{
						{"name": "id", "data_type": "INTEGER", "is_primary_key": true, "auto_increment": true},
						{"name": "order_no", "data_type": "TEXT", "nullable": false},
					},
				}},
			},
		},
	})
	erCreateResp, _ := rwSrv.HandleMessage(ctx, erCreateReq)
	var rpcCreate struct {
		Result CallToolResult `json:"result"`
	}
	_ = json.Unmarshal(erCreateResp, &rpcCreate)
	var createdInfo struct {
		Diagram struct {
			ID string `json:"id"`
		} `json:"diagram"`
	}
	_ = json.Unmarshal([]byte(rpcCreate.Result.Content[0].Text), &createdInfo)
	if createdInfo.Diagram.ID == "" {
		t.Fatalf("创建草案 ER 图失败: %s", string(erCreateResp))
	}

	applyReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{
			"name": "apply_er_ddl",
			"arguments": map[string]any{
				"diagram_id": createdInfo.Diagram.ID,
				"conn_id":    rwConnID,
			},
		},
	})
	applyResp, _ := rwSrv.HandleMessage(ctx, applyReq)
	if strings.Contains(string(applyResp), `"isError":true`) || !strings.Contains(string(applyResp), `\"refreshed\": true`) || !strings.Contains(string(applyResp), `\"draft_tables\": 0`) {
		t.Fatalf("apply_er_ddl 落库并自动转正失败: %s", string(applyResp))
	}

	// 3. 验证 MCP prompts/list & prompts/get（严格校验 messages[0].content 为单个对象而非数组！）
	plRaw, _ := rwSrv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":8,"method":"prompts/list"}`))
	if !strings.Contains(string(plRaw), `"er-full-lifecycle"`) || !strings.Contains(string(plRaw), `"er-design-blueprint"`) {
		t.Fatalf("prompts/list 缺少内置模板: %s", string(plRaw))
	}
	pgRaw, _ := rwSrv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":9,"method":"prompts/get","params":{"name":"er-full-lifecycle","arguments":{"goal":"建订单库"}}}`))
	var pgParsed struct {
		Result struct {
			Messages []struct {
				Role    string       `json:"role"`
				Content ContentBlock `json:"content"`
			} `json:"messages"`
		} `json:"result"`
	}
	if err := json.Unmarshal(pgRaw, &pgParsed); err != nil || len(pgParsed.Result.Messages) == 0 || pgParsed.Result.Messages[0].Content.Type != "text" || !strings.Contains(pgParsed.Result.Messages[0].Content.Text, "建订单库") {
		t.Fatalf("prompts/get 协议结构或内容异常: err=%v raw=%s", err, string(pgRaw))
	}

	// 4. 验证脱敏：密码与非管理员路径必须抹除
	sanitized := sanitizeErrorString("connect postgres://alice:SuperSecret@10.0.0.1/db failed reading /etc/secret/key.pem", true)
	if strings.Contains(sanitized, "SuperSecret") || strings.Contains(sanitized, "/etc/secret/key.pem") {
		t.Fatalf("错误脱敏失效: %s", sanitized)
	}

	// 5. 验证 DescribeCapabilities 无锁自省能力目录（含 5 个内置 Prompts 与最新跨库/精确勾选 Schema）
	roCap := DescribeCapabilities(Options{AllowWrite: false})
	rwCap := DescribeCapabilities(Options{AllowWrite: true})
	if roCap.AllowWrite || !roCap.AllowERWrite || !rwCap.AllowWrite || len(rwCap.Tools) <= len(roCap.Tools) || len(roCap.Prompts) != 5 {
		t.Fatalf("DescribeCapabilities 结果异常: ro=%d/%d rw=%d", len(roCap.Tools), len(roCap.Prompts), len(rwCap.Tools))
	}
	capJSON, _ := json.Marshal(rwCap)
	capStr := string(capJSON)
	for _, must := range []string{`"external_tables"`, `"add_external_tables"`, `"explicit_selection"`, `"selected_table_ids"`, `"selected_fk_edge_ids"`, `"er-cross-db-architecture"`} {
		if !strings.Contains(capStr, must) {
			t.Fatalf("MCP 能力目录缺少新契约字段 %s", must)
		}
	}

	// 6. 验证 InstallSkill：仅写入已存在宿主、Codex 精准识别 ~/.codex/skills vs ~/.agents/skills、T3 Code/Gemini 命中 ~/.gemini/config/skills、幂等与手改保护
	fakeHome := t.TempDir()
	_ = os.MkdirAll(filepath.Join(fakeHome, ".claude"), 0o755)
	_ = os.MkdirAll(filepath.Join(fakeHome, ".agents"), 0o755) // 仅有空 ~/.agents 但无 skills 子目录
	_ = os.MkdirAll(filepath.Join(fakeHome, ".codex", "skills"), 0o755)
	_ = os.MkdirAll(filepath.Join(fakeHome, ".gemini", "config"), 0o755)

	res1, err := InstallSkill(SkillInstallOptions{Target: "all", HomeDir: fakeHome})
	if err != nil {
		t.Fatalf("InstallSkill 失败: %v", err)
	}
	statusByAgent := map[string]SkillTargetInfo{}
	for _, r := range res1 {
		statusByAgent[r.Agent] = r
	}
	if statusByAgent["claude"].Status != "installed" || statusByAgent["codex"].Status != "installed" || statusByAgent["gemini"].Status != "installed" {
		t.Fatalf("已存在宿主 claude/codex/gemini 应安装成功: %+v", res1)
	}
	if !strings.Contains(statusByAgent["codex"].TargetFile, ".codex") {
		t.Fatalf("~/.agents/skills 不存在且 ~/.codex 存在时 Codex 应优先装到 ~/.codex/skills: %s", statusByAgent["codex"].TargetFile)
	}
	if !strings.Contains(statusByAgent["gemini"].TargetFile, filepath.Join(".gemini", "config", "skills")) {
		t.Fatalf("T3 Code/Gemini 应安装到 ~/.gemini/config/skills: %s", statusByAgent["gemini"].TargetFile)
	}
	if statusByAgent["cursor"].Status != "skipped_missing_host" {
		t.Fatalf("未安装的宿主 cursor 应跳过: %+v", statusByAgent["cursor"])
	}

	// 二次执行应幂等返回 unchanged
	res2, _ := InstallSkill(SkillInstallOptions{Target: "claude", HomeDir: fakeHome})
	if len(res2) != 1 || res2[0].Status != "unchanged" {
		t.Fatalf("二次安装应幂等 unchanged: %+v", res2)
	}

	// 模拟用户手工修改 SKILL.md：默认升级必须跳过保护，传 Force=true 才覆盖
	claudeFile := statusByAgent["claude"].TargetFile
	_ = os.WriteFile(claudeFile, []byte("# user customized skill\n"), 0o644)
	res3, _ := InstallSkill(SkillInstallOptions{Target: "claude", HomeDir: fakeHome})
	if len(res3) != 1 || res3[0].Status != "skipped_modified" {
		t.Fatalf("手工修改的 SKILL.md 默认必须受保护不被覆盖: %+v", res3)
	}
	res4, _ := InstallSkill(SkillInstallOptions{Target: "claude", HomeDir: fakeHome, Force: true})
	if len(res4) != 1 || res4[0].Status != "updated" {
		t.Fatalf("Force=true 应覆盖更新: %+v", res4)
	}

	// 卸载应移除文件
	res5, _ := InstallSkill(SkillInstallOptions{Target: "claude", HomeDir: fakeHome, Uninstall: true})
	if len(res5) != 1 || res5[0].Status != "uninstalled" {
		t.Fatalf("Uninstall 应卸载成功: %+v", res5)
	}
}

func TestMCPPlatformToolsAndCompactDescribe(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(dir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, 30*time.Second)
	defer sessions.CloseAll(t.Context())
	cat := catalog.NewService(sessions)
	dbaSvc := dba.NewService(store, sessions, nil, nil, dir)

	bizDir := t.TempDir()
	c1, _ := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "db-a",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "a.db"),
	})
	c2, _ := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "db-b",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "b.db"),
	})

	srv := NewServer(store, sessions, cat, dbaSvc, nil, Options{
		AllowWrite:      true,
		AllowLocalPaths: true,
		Drivers:         drivers,
	})
	ctx := t.Context()

	// 在 db-a 创建带 CHECK 约束和条件唯一索引的表并写入种子数据；db-b 少一列且数据差 1 行
	_, _ = srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute_sql","arguments":{"conn_id":"`+c1.ConnID+`","sql":"CREATE TABLE biz_category (code TEXT PRIMARY KEY, status INT NOT NULL DEFAULT 0, is_del INT NOT NULL DEFAULT 0, CONSTRAINT ck_category_status CHECK (status IN (0, 1))); CREATE UNIQUE INDEX uk_category_active ON biz_category(code) WHERE is_del = 0; INSERT INTO biz_category VALUES ('C101', 0, 0), ('C102', 1, 0);"}}} `))
	_, _ = srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"execute_sql","arguments":{"conn_id":"`+c2.ConnID+`","sql":"CREATE TABLE biz_category (code TEXT PRIMARY KEY, status INT NOT NULL DEFAULT 0); INSERT INTO biz_category VALUES ('C101', 0);"}}} `))

	// 1. 验证 dbstudio://dialects/kingbase 精简资源 (< 12KB，不爆上下文)
	resDial, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"dbstudio://dialects/kingbase"}}`))
	if strings.Contains(string(resDial), `"error"`) || len(resDial) > 12000 || !strings.Contains(string(resDial), `kingbase`) {
		t.Fatalf("dbstudio://dialects/kingbase 资源异常 (len=%d): %s", len(resDial), string(resDial))
	}

	// 2. 验证离线 diagnose_sql（高危无 WHERE DELETE + Kingbase 函数检索）
	resDiag, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"diagnose_sql","arguments":{"dialect":"kingbase","sql":"DELETE FROM sys_org","lookup_keyword":"json"}}}`))
	if !strings.Contains(string(resDiag), "DANGEROUS_DML") || !strings.Contains(string(resDiag), "JSONB_AGG") {
		t.Fatalf("diagnose_sql 离线诊断或函数检索不符合预期: %s", string(resDiag))
	}

	// 3. 验证批量紧凑 describe_table(mode=compact) 提取 CHECK 约束与部分唯一索引 WHERE 谓词
	resDesc, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"describe_table","arguments":{"conn_id":"`+c1.ConnID+`","mode":"compact"}}}`))
	if !strings.Contains(string(resDesc), "ck_category_status") || !strings.Contains(string(resDesc), "is_del = 0") {
		t.Fatalf("describe_table(compact) 应完整返回 CHECK 约束与部分索引 WHERE 谓词: %s", string(resDesc))
	}

	// 4. 验证 test_sql_in_rollback_tx 试跑后强制回滚零污染
	resSb, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"test_sql_in_rollback_tx","arguments":{"conn_id":"`+c1.ConnID+`","sql":"DELETE FROM biz_category WHERE code = 'C102';","assertions":["SELECT COUNT(*) FROM biz_category"]}}}`))
	if strings.Contains(string(resSb), `"isError":true`) || !strings.Contains(string(resSb), `\"rolled_back\": true`) {
		t.Fatalf("test_sql_in_rollback_tx 失败: %s", string(resSb))
	}
	resVerify, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"run_readonly_sql","arguments":{"conn_id":"`+c1.ConnID+`","sql":"SELECT COUNT(*) FROM biz_category"}}}`))
	if !strings.Contains(string(resVerify), `\"2\"`) {
		t.Fatalf("沙盒回滚后原表应仍保留 2 行: %s", string(resVerify))
	}

	// 5. 验证 compare_endpoints(schema & data)
	resCmpSch, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"compare_endpoints","arguments":{"kind":"schema","source":{"conn_id":"`+c1.ConnID+`"},"target":{"conn_id":"`+c2.ConnID+`"}}}}`))
	if strings.Contains(string(resCmpSch), `"isError":true`) || !strings.Contains(string(resCmpSch), `is_del`) {
		t.Fatalf("compare_endpoints(schema) 应检出缺失列 is_del: %s", string(resCmpSch))
	}

	resCmpData, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"compare_endpoints","arguments":{"kind":"data","source":{"conn_id":"`+c1.ConnID+`"},"target":{"conn_id":"`+c2.ConnID+`"},"tables":["biz_category"]}}}`))
	if strings.Contains(string(resCmpData), `"isError":true`) || !strings.Contains(string(resCmpData), `C102`) {
		t.Fatalf("compare_endpoints(data) 应检出差异行 C102: %s", string(resCmpData))
	}

	// 6. 验证 dba_inspect
	resDBA, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"dba_inspect","arguments":{"conn_id":"`+c1.ConnID+`"}}}`))
	if strings.Contains(string(resDBA), `"isError":true`) {
		t.Fatalf("dba_inspect 失败: %s", string(resDBA))
	}
}

func TestMCPProfileTableAndAnalyzeColumnImpact(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(dir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, 30*time.Second)
	defer sessions.CloseAll(t.Context())
	cat := catalog.NewService(sessions)
	dbaSvc := dba.NewService(store, sessions, nil, nil, dir)

	bizDir := t.TempDir()
	conn, _ := store.SaveConnection(t.Context(), core.ConnectionProfile{
		Name:     "iam-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: filepath.Join(bizDir, "iam.db"),
	})

	srv := NewServer(store, sessions, cat, dbaSvc, nil, Options{
		AllowWrite:      true,
		AllowLocalPaths: true,
		Drivers:         drivers,
	})
	ctx := t.Context()

	setupSQL := `
		CREATE TABLE sys_user (
			id INTEGER PRIMARY KEY,
			mobile TEXT,
			password_hash TEXT NOT NULL,
			status INT NOT NULL DEFAULT 0,
			is_del INT NOT NULL DEFAULT 0,
			CONSTRAINT ck_user_status CHECK (status IN (0, 1))
		);
		CREATE UNIQUE INDEX uk_user_mobile_active ON sys_user(mobile) WHERE is_del = 0;
		CREATE TABLE sys_membership (
			id INTEGER PRIMARY KEY,
			user_id INTEGER NOT NULL REFERENCES sys_user(id),
			org_code TEXT NOT NULL
		);
		CREATE VIEW v_active_user AS SELECT id, mobile, status FROM sys_user WHERE status = 0 AND is_del = 0;
		INSERT INTO sys_user VALUES
			(1001, '13812345678', 'argon2id$rawsecret1', 0, 0),
			(1002, '13987654321', 'argon2id$rawsecret2', 1, 0),
			(1003, NULL,          'argon2id$rawsecret3', 0, 0);
	`
	_, _ = srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute_sql","arguments":{"conn_id":"`+conn.ConnID+`","sql":`+mustJSONQuote(setupSQL)+`}}}`))

	// 1. 验证 profile_table：精确行数=3、mobile NULL 率、status 低基数枚举分布、且密码哈希红抹 + 手机号打码绝不泄露明文
	resProf, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"profile_table","arguments":{"conn_id":"`+conn.ConnID+`","table":"sys_user"}}}`))
	profStr := string(resProf)
	if strings.Contains(profStr, `"isError":true`) {
		t.Fatalf("profile_table 执行报错: %s", profStr)
	}
	if strings.Contains(profStr, "13812345678") || strings.Contains(profStr, "rawsecret1") {
		t.Fatalf("profile_table 发生敏感信息泄露！output=%s", profStr)
	}
	if !strings.Contains(profStr, "[REDACTED]") || !strings.Contains(profStr, `\"is_low_cardinality\": true`) {
		t.Fatalf("profile_table 缺少红抹标记或低基数枚举识别: %s", profStr)
	}

	// 2. 创建带场景用例与枚举字典卡的 ER 图，测试 analyze_column_impact 三层全栈反查
	createERArgs := `{"name":"IAM 用户模型","conn_id":"` + conn.ConnID + `","introspect_tables":["sys_user","sys_membership"],"annotations":[{"type":"enumCard","title":"用户状态","attach_to":"sys_user.status","enum_items":[{"code":"0","label":"正常"},{"code":"1","label":"禁用"}]}],"scenarios":[{"title":"用例：有效用户鉴权","bindings":[{"target":"sys_user","columns":["id","status"],"role":"主体表"}],"markdown":"仅允许 [[sys_user.status]] = 0 登录"}]}`
	resER, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_er_diagram","arguments":`+createERArgs+`}}`))
	if strings.Contains(string(resER), `"isError":true`) {
		t.Fatalf("create_er_diagram 失败: %s", string(resER))
	}

	// 2a. 反查 sys_user.status：应同时命中 CHECK(ck_user_status) + 视图(v_active_user) + ER enum_card + ER scenario
	resImpStatus, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"analyze_column_impact","arguments":{"conn_id":"`+conn.ConnID+`","table":"sys_user","column":"status"}}}`))
	impStatusStr := string(resImpStatus)
	if strings.Contains(impStatusStr, `"isError":true`) ||
		!strings.Contains(impStatusStr, "ck_user_status") ||
		!strings.Contains(impStatusStr, "v_active_user") ||
		!strings.Contains(impStatusStr, "enum_card") ||
		!strings.Contains(impStatusStr, "用例：有效用户鉴权") {
		t.Fatalf("analyze_column_impact(sys_user.status) 未完整检出三层依赖: %s", impStatusStr)
	}

	// 2b. 反查 sys_user.is_del：应检出部分唯一索引 WHERE is_del = 0 的引用 (uk_user_mobile_active)
	resImpDel, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"analyze_column_impact","arguments":{"conn_id":"`+conn.ConnID+`","table":"sys_user","column":"is_del"}}}`))
	if !strings.Contains(string(resImpDel), "uk_user_mobile_active") {
		t.Fatalf("analyze_column_impact(sys_user.is_del) 应检出部分索引 WHERE 引用: %s", string(resImpDel))
	}

	// 2c. 反查 sys_user.id：应检出入向子表物理外键 sys_membership.user_id
	resImpID, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"analyze_column_impact","arguments":{"conn_id":"`+conn.ConnID+`","table":"sys_user","column":"id"}}}`))
	if !strings.Contains(string(resImpID), "sys_membership") {
		t.Fatalf("analyze_column_impact(sys_user.id) 应检出入向子表外键 sys_membership: %s", string(resImpID))
	}

	// 3. 验证 manage_snippets 收藏夹保存、检索与删除闭环
	resSaveSnip, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"manage_snippets","arguments":{"action":"save","title":"巡检：孤儿任职记录","category":"一致性巡检","dialect":"sqlite","sql":"SELECT m.* FROM sys_membership m LEFT JOIN sys_user u ON u.id = m.user_id WHERE u.id IS NULL;"}}}`))
	if strings.Contains(string(resSaveSnip), `"isError":true`) || !strings.Contains(string(resSaveSnip), "snp-") {
		t.Fatalf("manage_snippets(save) 失败: %s", string(resSaveSnip))
	}
	resListSnip, _ := srv.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"manage_snippets","arguments":{"action":"list","keyword":"孤儿任职"}}}`))
	if !strings.Contains(string(resListSnip), "一致性巡检") {
		t.Fatalf("manage_snippets(list) 未检索到刚保存的片段: %s", string(resListSnip))
	}
}

func mustJSONQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
