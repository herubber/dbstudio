package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestRoutineAndDebugHTTPContractsWithSQLite(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("打开临时配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, store, time.Minute)
	defer mgr.CloseAll(context.Background())

	srv := NewServer(ServerConfig{
		Store:    store,
		Drivers:  reg,
		Sessions: mgr,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 校验所有 Routine / Debugger OpenAPI 契约路由已注册
	specBytes, err := srv.OpenAPIJSON()
	if err != nil {
		t.Fatalf("导出 OpenAPI 失败: %v", err)
	}
	specText := string(specBytes)
	for _, wantPath := range []string{
		"/api/v1/sessions/{session_id}/routines/detail",
		"/api/v1/sessions/{session_id}/routines/template",
		"/api/v1/sessions/{session_id}/routines/compile",
		"/api/v1/sessions/{session_id}/routines/execute",
		"/api/v1/sessions/{session_id}/debug/probe",
		"/api/v1/debug/sessions",
		"/api/v1/debug/sessions/{debug_id}/step",
		"/api/v1/debug/sessions/{debug_id}/breakpoints",
		"/api/v1/debug/sessions/{debug_id}/variables",
	} {
		if !strings.Contains(specText, wantPath) {
			t.Fatalf("OpenAPI 契约缺少路径: %s", wantPath)
		}
	}

	// 2. 打开真实 SQLite 文件会话（放在独立于 DBStudio 内部配置目录之外的业务库目录）
	dbFile := filepath.Join(t.TempDir(), "demo.sqlite")
	openRes, err := mgr.Open(context.Background(), session.OpenOptions{
		Profile: &core.ConnectionProfile{
			Name:     "test-sqlite",
			Driver:   core.DialectSQLite,
			FilePath: dbFile,
		},
	})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}
	sid := openRes.SessionID

	// 建测试表
	_ = mgr.WithConn(context.Background(), sid, func(conn driver.Conn, _ session.SessionSummary) error {
		_, err := conn.ExecPlain(context.Background(), "CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT, updated INTEGER DEFAULT 0)")
		return err
	})

	// 3. 测试模板生成接口
	tplReq := bytes.NewBufferString(`{"kind":"trigger","name":"trg_items_ins"}`)
	resp, err := http.Post(ts.URL+"/api/v1/sessions/"+sid+"/routines/template", "application/json", tplReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("template 接口异常: err=%v status=%v", err, resp)
	}
	var tplOut struct {
		Source       string   `json:"source"`
		VersionNotes []string `json:"version_notes"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tplOut)
	_ = resp.Body.Close()
	if !strings.Contains(tplOut.Source, "CREATE TRIGGER") {
		t.Fatalf("SQLite 模板应含 CREATE TRIGGER: %s", tplOut.Source)
	}

	// 4. 测试编译触发器接口（成功路径）
	compBody := map[string]any{
		"kind":   "trigger",
		"name":   "trg_items_ins",
		"source": `CREATE TRIGGER trg_items_ins AFTER INSERT ON items BEGIN UPDATE items SET updated = 1 WHERE id = NEW.id; END;`,
	}
	b, _ := json.Marshal(compBody)
	resp, err = http.Post(ts.URL+"/api/v1/sessions/"+sid+"/routines/compile", "application/json", bytes.NewReader(b))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("compile 接口异常: err=%v status=%v", err, resp)
	}
	var compOut struct {
		Success bool   `json:"success"`
		Status  string `json:"status"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&compOut)
	_ = resp.Body.Close()
	if !compOut.Success || compOut.Status != "VALID" {
		t.Fatalf("SQLite 触发器编译应成功: %+v", compOut)
	}

	// 5. 测试详情拉取接口
	resp, err = http.Get(ts.URL + "/api/v1/sessions/" + sid + "/routines/detail?kind=trigger&name=trg_items_ins")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("detail 接口异常: err=%v status=%v", err, resp)
	}
	var detOut struct {
		Source string `json:"source"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&detOut)
	_ = resp.Body.Close()
	if !strings.Contains(detOut.Source, "trg_items_ins") {
		t.Fatalf("detail 返回源码异常: %s", detOut.Source)
	}

	// 6. 测试调试能力 Probe 优雅降级（SQLite 应清晰返回 mode=none）
	resp, err = http.Get(ts.URL + "/api/v1/sessions/" + sid + "/debug/probe?kind=trigger&name=trg_items_ins")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("debug probe 接口异常: err=%v status=%v", err, resp)
	}
	var probeOut struct {
		Supported bool   `json:"supported"`
		Mode      string `json:"mode"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&probeOut)
	_ = resp.Body.Close()
	if probeOut.Supported || probeOut.Mode != "none" {
		t.Fatalf("SQLite Probe 应优雅降级为 mode=none: %+v", probeOut)
	}
}
