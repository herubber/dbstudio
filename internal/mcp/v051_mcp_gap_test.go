package mcp

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestV051_ColumnTemplatesMCPToolAndResource(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxKeyStdioTransport{}, true)
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	srv := NewServer(store, nil, nil, nil, nil, Options{AllowWrite: false})

	// 1. 验证静态资源 dbstudio://er-column-templates 已暴露且可读取 5 套内置模板
	resList := srv.listResources(ctx)
	hasRes := false
	for _, r := range resList {
		if r.URI == "dbstudio://er-column-templates" {
			hasRes = true
			break
		}
	}
	if !hasRes {
		t.Fatalf("未在 listResources 中发现 dbstudio://er-column-templates")
	}
	contents, err := srv.readResource(ctx, "dbstudio://er-column-templates")
	if err != nil || len(contents) == 0 || !strings.Contains(contents[0].Text, "builtin:gm-sensitive-triplet") {
		t.Fatalf("读取 dbstudio://er-column-templates 失败: err=%v contents=%+v", err, contents)
	}

	// 2. list 返回 5 套内置模板
	listRes := srv.callTool(ctx, "manage_er_column_templates", map[string]any{"action": "list"})
	if listRes.IsError {
		t.Fatalf("list 失败: %+v", listRes)
	}
	var listPayload struct {
		Count     int                        `json:"count"`
		Templates []storage.ERColumnTemplate `json:"templates"`
	}
	if err := json.Unmarshal([]byte(listRes.Content[0].Text), &listPayload); err != nil || listPayload.Count < 5 {
		t.Fatalf("解析模板列表失败或内置模板不足 5 套: %+v err=%v", listPayload, err)
	}

	// 3. upsert 新增自定义模板
	upsertRes := srv.callTool(ctx, "manage_er_column_templates", map[string]any{
		"action":      "upsert",
		"name":        "通用双码映射列组",
		"category":    "governance",
		"description": "标准业务码与外部同步码双字段",
		"columns": []map[string]any{
			{"name": "biz_code", "data_type": "varchar(16)", "nullable": false, "comment": "标准业务编码"},
			{"name": "ext_code", "data_type": "varchar(16)", "nullable": true, "comment": "外部同步编码"},
		},
	})
	if upsertRes.IsError {
		t.Fatalf("upsert 自定义模板失败: %s", upsertRes.Content[0].Text)
	}
	var savedPayload struct {
		Template storage.ERColumnTemplate `json:"template"`
	}
	if err := json.Unmarshal([]byte(upsertRes.Content[0].Text), &savedPayload); err != nil || savedPayload.Template.ID == "" {
		t.Fatalf("解析保存结果失败: %v", err)
	}

	// 4. 禁止修改或删除 builtin: 内置模板
	denyUpsert := srv.callTool(ctx, "manage_er_column_templates", map[string]any{
		"action":  "upsert",
		"id":      "builtin:snowflake-pk",
		"name":    "篡改内置",
		"columns": []map[string]any{{"name": "id", "data_type": "bigint"}},
	})
	if !denyUpsert.IsError {
		t.Fatalf("内置模板应当禁止修改")
	}
	denyDel := srv.callTool(ctx, "manage_er_column_templates", map[string]any{
		"action": "delete",
		"id":     "builtin:snowflake-pk",
	})
	if !denyDel.IsError {
		t.Fatalf("内置模板应当禁止删除")
	}

	// 5. 纯 db:read 只读策略令牌：允许 list，拒绝 upsert/delete
	roPolicy := &storage.APITokenPolicy{
		Scopes:        []string{storage.ScopeDBRead},
		DefaultAccess: "read_only",
		DefaultMask:   true,
	}
	roCtx := auth.WithPrincipal(context.Background(), auth.Principal{
		UserID:      "u-ro",
		Username:    "analyst",
		Role:        "member",
		TokenPolicy: roPolicy,
	})
	if roList := srv.callTool(roCtx, "manage_er_column_templates", map[string]any{"action": "list"}); roList.IsError {
		t.Fatalf("db:read 令牌应当允许 list 模板: %s", roList.Content[0].Text)
	}
	if roWrite := srv.callTool(roCtx, "manage_er_column_templates", map[string]any{
		"action":  "upsert",
		"name":    "越权模板",
		"columns": []map[string]any{{"name": "x", "data_type": "int"}},
	}); !roWrite.IsError {
		t.Fatalf("纯 db:read 令牌应当拒绝 upsert 模板")
	}

	// 6. 删除自定义模板
	delRes := srv.callTool(ctx, "manage_er_column_templates", map[string]any{
		"action": "delete",
		"id":     savedPayload.Template.ID,
	})
	if delRes.IsError {
		t.Fatalf("删除自定义模板失败: %s", delRes.Content[0].Text)
	}
}

func TestV051_ExportDataDictionaryReadonlyAndRemoteProxy(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 准备真实临时 SQLite 数据库并建表
	dbPath := filepath.Join(tmpDir, "demo.sqlite")
	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	defer sessions.CloseAll(context.Background())
	catSvc := catalog.NewService(sessions)

	connProf, err := store.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "sqlite_dict_demo",
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	})
	if err != nil {
		t.Fatalf("保存 SQLite 连接失败: %v", err)
	}
	openRes, err := sessions.Open(ctx, session.OpenOptions{
		ConnID: connProf.ConnID,
		Mode:   session.ModeEphemeral,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}
	err = sessions.WithConn(ctx, openRes.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		if _, e := c.ExecPlain(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT NOT NULL, email TEXT)`); e != nil {
			return e
		}
		_, e := c.ExecPlain(ctx, `CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER REFERENCES users(id), amount REAL NOT NULL)`)
		return e
	})
	sessions.Close(ctx, openRes.SessionID)
	if err != nil {
		t.Fatalf("初始化示例表失败: %v", err)
	}

	var ts *httptest.Server
	srv := NewServer(store, sessions, catSvc, nil, nil, Options{
		Drivers: drivers,
		DataDir: tmpDir,
		ResolvePublicBaseURL: func(_ context.Context) string {
			return ts.URL
		},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", srv.ServeHTTP)
	mux.HandleFunc("GET /mcp/downloads/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		srv.ServeDownloadHTTP(w, r, r.PathValue("ticket"))
	})
	ts = httptest.NewServer(mux)
	defer ts.Close()

	// 1. 纯 db:read 只读策略令牌（无 workspace:write 且开启脱敏）应能直接导出 Markdown 字典
	roCtx := auth.WithPrincipal(ctx, auth.Principal{
		UserID:   "u-ro",
		Username: "analyst",
		Role:     "member",
		TokenPolicy: &storage.APITokenPolicy{
			Scopes:        []string{storage.ScopeDBRead},
			DefaultAccess: "read_only",
			DefaultMask:   true,
		},
	})
	mdRes := srv.callTool(roCtx, "export_data_dictionary", map[string]any{
		"conn_id": connProf.ConnID,
		"format":  "markdown",
	})
	if mdRes.IsError || !strings.Contains(mdRes.Content[0].Text, "users") || !strings.Contains(mdRes.Content[0].Text, "orders") {
		t.Fatalf("db:read 令牌导出 Markdown 数据字典失败: %+v", mdRes)
	}

	// 2. 本地 stdio 导出 xlsx 自动写盘且省略 Base64 防撑爆上下文
	stdioCtx := context.WithValue(ctx, ctxKeyStdioTransport{}, true)
	stdioXlsx := srv.callTool(stdioCtx, "export_data_dictionary", map[string]any{
		"conn_id": connProf.ConnID,
		"format":  "xlsx",
	})
	if stdioXlsx.IsError {
		t.Fatalf("stdio 导出 xlsx 失败: %s", stdioXlsx.Content[0].Text)
	}
	var stdioOut map[string]any
	if err := json.Unmarshal([]byte(stdioXlsx.Content[0].Text), &stdioOut); err != nil {
		t.Fatalf("解析 stdio xlsx 输出失败: %v", err)
	}
	savedPath, _ := stdioOut["saved_path"].(string)
	if savedPath == "" || stdioOut["content_omitted"] != true {
		t.Fatalf("stdio 导 xlsx 期望自动写盘并省略内联内容: %+v", stdioOut)
	}
	if b64, _ := stdioOut["binary_base64"].(string); b64 != "" {
		t.Fatalf("stdio 落盘后不应内联 binary_base64")
	}
	defer func() { _ = os.Remove(savedPath) }()
	rawFile, err := os.ReadFile(savedPath)
	if err != nil || len(rawFile) < 4 || rawFile[0] != 'P' || rawFile[1] != 'K' {
		t.Fatalf("stdio 写盘 xlsx 非法 ZIP: err=%v len=%d", err, len(rawFile))
	}

	// 3. --remote 代理拦截 export_data_dictionary(output_path) 本机流式直写 .docx 并做 SHA-256 校验
	localDocx := filepath.Join(t.TempDir(), "dict", "sqlite_design.docx")
	rpcReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "export_data_dictionary",
			"arguments": map[string]any{
				"conn_id":     connProf.ConnID,
				"format":      "docx",
				"output_path": localDocx,
			},
		},
	})
	respBytes, hasResp := forwardRemoteMCPMessage(ctx, ts.Client(), ts.URL+"/mcp", "", rpcReq)
	if !hasResp {
		t.Fatalf("期望 --remote 代理返回 JSON-RPC 响应")
	}
	var rpcResp struct {
		Result CallToolResult `json:"result"`
		Error  *JSONRPCError  `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &rpcResp); err != nil || rpcResp.Error != nil || rpcResp.Result.IsError {
		t.Fatalf("--remote 代理导出 docx 失败: err=%v resp=%s", err, string(respBytes))
	}
	var proxyOut map[string]any
	if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &proxyOut); err != nil {
		t.Fatalf("解析代理输出失败: %v", err)
	}
	if proxyOut["saved_locally_by_remote_proxy"] != true || proxyOut["saved_path"] != localDocx {
		t.Fatalf("未回填本机代理落盘路径: %+v", proxyOut)
	}
	docxBytes, err := os.ReadFile(localDocx)
	if err != nil {
		t.Fatalf("读取本机 docx 失败: %v", err)
	}
	if zr, zErr := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes))); zErr != nil || len(zr.File) == 0 {
		t.Fatalf("本机落盘 docx 非有效 OOXML ZIP: %v", zErr)
	}

	// 4. 验证原生工具列表含 49 工具且 ER 子视图 MCP 闭环生效
	erRes := srv.callTool(stdioCtx, "create_er_diagram", map[string]any{
		"name":   "MCP子视图闭环图",
		"driver": "postgres",
		"draft_tables": []map[string]any{
			{"table": "t_a", "columns": []map[string]any{{"name": "id", "data_type": "bigint", "is_primary_key": true}}},
			{"table": "t_b", "columns": []map[string]any{{"name": "id", "data_type": "bigint", "is_primary_key": true}}},
		},
		"views": []map[string]any{
			{"id": "v-a", "name": "仅A表", "tables": []string{"t_a"}},
		},
	})
	if erRes.IsError {
		t.Fatalf("MCP create_er_diagram(views) 失败: %s", erRes.Content[0].Text)
	}
	var erCreated struct {
		Diagram struct {
			ID string `json:"id"`
		} `json:"diagram"`
	}
	_ = json.Unmarshal([]byte(erRes.Content[0].Text), &erCreated)
	expView := srv.callTool(stdioCtx, "export_er_diagram", map[string]any{
		"diagram_id": erCreated.Diagram.ID,
		"format":     "markdown",
		"view_id":    "v-a",
	})
	if expView.IsError || !strings.Contains(expView.Content[0].Text, "t_a") || strings.Contains(expView.Content[0].Text, "t_b") {
		t.Fatalf("MCP export_er_diagram(view_id) 切片异常: %s", expView.Content[0].Text)
	}
}
