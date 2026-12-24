package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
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

	// 允许保存新连接，且返回体绝不泄露明文密码
	rawSave, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "save_connection",
			"arguments": map[string]any{
				"name":     "mcp-created-pg",
				"driver":   "postgres",
				"host":     "10.0.0.8",
				"port":     5432,
				"username": "postgres",
				"password": "NeverLeakThisPassword",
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
