package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestOpenAPIExportAndSystemEndpoints(t *testing.T) {
	srv := NewServer(ServerConfig{
		BasePath: "/dbstudio/",
		WebFS: fstest.MapFS{
			"index.html": {Data: []byte("<html><body>DBStudio</body></html>")},
		},
	})

	// 1. 验证 OpenAPI 3.1 契约可导出且包含核心路由
	specBytes, err := srv.OpenAPIJSON()
	if err != nil {
		t.Fatalf("导出 OpenAPI 失败: %v", err)
	}
	var spec map[string]any
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		t.Fatalf("OpenAPI JSON 非法: %v", err)
	}
	paths, _ := spec["paths"].(map[string]any)
	if _, ok := paths["/api/v1/system/info"]; !ok {
		t.Fatalf("OpenAPI 缺少 /api/v1/system/info 路径")
	}

	// 2. 验证反代前缀重定向与双路径访问
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	redirResp, err := client.Get(ts.URL + "/dbstudio")
	if err != nil {
		t.Fatalf("请求 /dbstudio 失败: %v", err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusPermanentRedirect || redirResp.Header.Get("Location") != "/dbstudio/" {
		t.Fatalf("期望 308 -> /dbstudio/，实际 status=%d location=%q", redirResp.StatusCode, redirResp.Header.Get("Location"))
	}

	for _, urlPath := range []string{"/api/v1/system/info", "/dbstudio/api/v1/system/info"} {
		resp, err := http.Get(ts.URL + urlPath)
		if err != nil {
			t.Fatalf("请求 %s 失败: %v", urlPath, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("请求 %s 状态码错误: %d", urlPath, resp.StatusCode)
		}
		var body struct {
			ProtocolVersion int    `json:"protocol_version"`
			BasePath        string `json:"base_path"`
			Build           struct {
				Name string `json:"name"`
			} `json:"build"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("解析 %s JSON 失败: %v", urlPath, err)
		}
		if body.Build.Name != "DBStudio" || body.ProtocolVersion != WSProtocolVersion || body.BasePath != "/dbstudio" {
			t.Fatalf("响应字段不符合预期: %+v", body)
		}
	}
}

func TestWebSocketHelloAndPing(t *testing.T) {
	srv := NewServer(ServerConfig{})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS 连接失败: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	// 发送 system.hello
	helloReq := WSEnvelope{
		Type:    "system.hello",
		ID:      "req-1",
		TS:      time.Now().UnixMilli(),
		Payload: json.RawMessage(`{"protocol_version":1,"client":"test"}`),
	}
	b, _ := json.Marshal(helloReq)
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("发送 hello 失败: %v", err)
	}

	_, rawResp, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("读取 hello.ok 失败: %v", err)
	}
	var ack WSEnvelope
	if err := json.Unmarshal(rawResp, &ack); err != nil {
		t.Fatalf("解析 hello.ok 失败: %v", err)
	}
	if ack.Type != "system.hello.ok" || ack.ID != "req-1" {
		t.Fatalf("握手响应异常: %+v", ack)
	}

	// 发送 system.ping
	pingReq := WSEnvelope{Type: "system.ping", ID: "req-2", TS: 123456}
	b, _ = json.Marshal(pingReq)
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("发送 ping 失败: %v", err)
	}
	_, rawPong, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("读取 pong 失败: %v", err)
	}
	var pong WSEnvelope
	if err := json.Unmarshal(rawPong, &pong); err != nil {
		t.Fatalf("解析 pong 失败: %v", err)
	}
	if pong.Type != "system.pong" || pong.ID != "req-2" {
		t.Fatalf("心跳响应异常: %+v", pong)
	}
}

func TestConnectionsSessionsAndTxAPI(t *testing.T) {
	st, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开临时配置库失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, st, 5*time.Second)
	defer mgr.CloseAll(context.Background())

	srv := NewServer(ServerConfig{
		Store:    st,
		Drivers:  reg,
		Sessions: mgr,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 查询 47 方言目录
	resp, err := http.Get(ts.URL + "/api/v1/dialects")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/dialects 失败: err=%v resp=%v", err, resp)
	}
	var dialectResp struct {
		Dialects []map[string]any `json:"dialects"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&dialectResp)
	_ = resp.Body.Close()
	if len(dialectResp.Dialects) != 47 {
		t.Fatalf("期望 47 方言，实际 %d", len(dialectResp.Dialects))
	}

	// 2. 新建 SQLite 连接
	saveBody := `{"name":"API 测试库","driver":"sqlite","file_path":":memory:","group":"测试"}`
	resp, err = http.Post(ts.URL+"/api/v1/connections", "application/json", bytes.NewBufferString(saveBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/connections 失败: err=%v status=%v", err, resp)
	}
	var saved struct {
		ConnID string `json:"conn_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&saved)
	_ = resp.Body.Close()
	if saved.ConnID == "" {
		t.Fatalf("未返回 conn_id")
	}

	// 3. 测试连接连通性
	testReq := `{"driver":"sqlite","file_path":":memory:","name":"tmp"}`
	resp, err = http.Post(ts.URL+"/api/v1/connections/test", "application/json", bytes.NewBufferString(testReq))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/connections/test 失败: err=%v", err)
	}
	_ = resp.Body.Close()

	// 4. 打开会话 + 事务 begin/savepoint/commit
	openReq := `{"session_id":"api-s1","conn_id":"` + saved.ConnID + `","mode":"persistent"}`
	resp, err = http.Post(ts.URL+"/api/v1/sessions/open", "application/json", bytes.NewBufferString(openReq))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/sessions/open 失败: err=%v", err)
	}
	_ = resp.Body.Close()

	for _, ep := range []string{"/tx/begin", "/tx/savepoint", "/tx/commit"} {
		body := `{}`
		if ep == "/tx/savepoint" {
			body = `{"name":"sp_api"}`
		}
		resp, err = http.Post(ts.URL+"/api/v1/sessions/api-s1"+ep, "application/json", bytes.NewBufferString(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s 失败: err=%v status=%v", ep, err, resp)
		}
		_ = resp.Body.Close()
	}

	// 5. 删除连接应自动清理关联会话
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/connections/"+saved.ConnID, nil)
	resp, err = http.DefaultClient.Do(delReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE connection 失败: err=%v", err)
	}
	var delBody struct {
		Deleted          bool     `json:"deleted"`
		ClosedSessionIDs []string `json:"closed_session_ids"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&delBody)
	_ = resp.Body.Close()
	if !delBody.Deleted || len(delBody.ClosedSessionIDs) != 1 || delBody.ClosedSessionIDs[0] != "api-s1" {
		t.Fatalf("删除连接未自动关闭关联会话: %+v", delBody)
	}
}

func TestCatalogStreamingQueryAndEditEndToEnd(t *testing.T) {
	st, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开临时配置库失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	reg := driver.NewDefaultRegistry()
	mgr := session.NewManager(reg, st, 5*time.Second)
	defer mgr.CloseAll(context.Background())

	srv := NewServer(ServerConfig{Store: st, Drivers: reg, Sessions: mgr})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 打开内存 SQLite 会话
	openReq := `{"session_id":"e2e-q1","mode":"persistent","profile":{"name":"mem","driver":"sqlite","file_path":":memory:"}}`
	resp, err := http.Post(ts.URL+"/api/v1/sessions/open", "application/json", bytes.NewBufferString(openReq))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("open session 失败: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	// 2. 通过 WS 执行 DDL 建表 + INSERT + SELECT 流式查询
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/v1"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("WS 连接失败: %v", err)
	}
	defer func() { _ = wsConn.CloseNow() }()

	runWSQuery := func(qid, sqlText string) (gotMeta bool, rowsCount int, status string) {
		req := WSEnvelope{
			Type: "query.start",
			ID:   "req-" + qid,
			TS:   time.Now().UnixMilli(),
			Payload: json.RawMessage(`{"query_id":"` + qid + `","session_id":"e2e-q1","sql":` +
				strconvQuote(sqlText) + `,"chunk_size":2}`),
		}
		b, _ := json.Marshal(req)
		if err := wsConn.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatalf("发送 query.start 失败: %v", err)
		}
		for {
			_, raw, err := wsConn.Read(ctx)
			if err != nil {
				t.Fatalf("读取 WS 帧失败: %v", err)
			}
			var env WSEnvelope
			_ = json.Unmarshal(raw, &env)
			switch env.Type {
			case "query.meta":
				gotMeta = true
			case "query.chunk":
				var p struct {
					Rows [][]any `json:"rows"`
				}
				_ = json.Unmarshal(env.Payload, &p)
				rowsCount += len(p.Rows)
			case "query.done":
				var p struct {
					Status string `json:"status"`
				}
				_ = json.Unmarshal(env.Payload, &p)
				return gotMeta, rowsCount, p.Status
			}
		}
	}

	_, _, st1 := runWSQuery("q-ddl", "CREATE TABLE notes (id INTEGER PRIMARY KEY, title TEXT NOT NULL)")
	_, _, st2 := runWSQuery("q-ins1", "INSERT INTO notes (id, title) VALUES (1, 'Hello'), (2, 'World'), (3, 'DBStudio')")
	gotMeta, rowCnt, st3 := runWSQuery("q-sel", "SELECT id, title FROM notes ORDER BY id")
	if st1 != "ok" || st2 != "ok" || st3 != "ok" || !gotMeta || rowCnt != 3 {
		t.Fatalf("WS 流式查询结果异常: st=%s/%s/%s meta=%v rows=%d", st1, st2, st3, gotMeta, rowCnt)
	}

	// 3. HTTP 目录自省验证
	resp, err = http.Get(ts.URL + "/api/v1/sessions/e2e-q1/tables/notes")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET table schema 失败: err=%v resp=%v", err, resp)
	}
	var tbl struct {
		PrimaryKey []string `json:"primary_key"`
		Columns    []any    `json:"columns"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tbl)
	_ = resp.Body.Close()
	if len(tbl.PrimaryKey) != 1 || tbl.PrimaryKey[0] != "id" || len(tbl.Columns) != 2 {
		t.Fatalf("目录表模型异常: %+v", tbl)
	}

	// 4. HTTP 补全与分页验证
	compReq := `{"session_id":"e2e-q1","sql":"SELECT n. FROM notes n","cursor_pos":9}`
	resp, err = http.Post(ts.URL+"/api/v1/query/complete", "application/json", bytes.NewBufferString(compReq))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/query/complete 失败: err=%v", err)
	}
	var compResp struct {
		Context string `json:"context"`
		Items   []any  `json:"items"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&compResp)
	_ = resp.Body.Close()
	if compResp.Context != "column_of_alias" || len(compResp.Items) < 2 {
		t.Fatalf("补全结果异常: %+v", compResp)
	}

	// 5. HTTP 乐观锁编辑全链路（begin -> apply）
	beginReq := `{"session_id":"e2e-q1","sql":"SELECT id, title FROM notes"}`
	resp, err = http.Post(ts.URL+"/api/v1/query/edit/begin", "application/json", bytes.NewBufferString(beginReq))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/query/edit/begin 失败: err=%v", err)
	}
	_ = resp.Body.Close()

	applyReq := `{"session_id":"e2e-q1","table":"notes","optimistic":true,"changes":[{"op":"update","keys":{"id":1},"old_values":{"title":"Hello"},"new_values":{"title":"Updated"}}]}`
	resp, err = http.Post(ts.URL+"/api/v1/query/edit/apply", "application/json", bytes.NewBufferString(applyReq))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/query/edit/apply 失败: err=%v status=%v", err, resp)
	}
	_ = resp.Body.Close()
}

func TestBasePathIndexHTMLInjectionAndRedirect(t *testing.T) {
	mockWeb := fstest.MapFS{
		"index.html":    {Data: []byte(`<!doctype html><html><head><title>DBStudio</title></head><body><script src="./assets/app.js"></script></body></html>`)},
		"assets/app.js": {Data: []byte(`console.log("ok");`)},
	}

	// 场景 1：显式配置 --base-path /dbstudio，既支持直接带前缀请求，也支持 Nginx 剥离前缀后转发到 "/"
	srvWithBase := NewServer(ServerConfig{BasePath: "/dbstudio", WebFS: mockWeb})

	// 1a) 访问 /dbstudio（无末尾斜杠）应 308 重定向到 /dbstudio/
	recRedir := httptest.NewRecorder()
	srvWithBase.Handler().ServeHTTP(recRedir, httptest.NewRequest(http.MethodGet, "/dbstudio", nil))
	if recRedir.Code != http.StatusPermanentRedirect || recRedir.Header().Get("Location") != "/dbstudio/" {
		t.Fatalf("访问 /dbstudio 应重定向至 /dbstudio/，实际 code=%d loc=%q", recRedir.Code, recRedir.Header().Get("Location"))
	}

	// 1b) Nginx 剥离前缀转发到达 "/" 时，index.html 必须注入 <base href="/dbstudio/" /> 与 window.__DBSTUDIO_BASE__
	recStripped := httptest.NewRecorder()
	srvWithBase.Handler().ServeHTTP(recStripped, httptest.NewRequest(http.MethodGet, "/", nil))
	body1 := recStripped.Body.String()
	if recStripped.Code != http.StatusOK ||
		!strings.Contains(body1, `<base href="/dbstudio/" />`) ||
		!strings.Contains(body1, `window.__DBSTUDIO_BASE__="/dbstudio"`) {
		t.Fatalf("剥离前缀转发时未正确注入 base 标签: code=%d body=%s", recStripped.Code, body1)
	}

	// 1c) 静态资源 /dbstudio/assets/app.js 正常 200
	recAsset := httptest.NewRecorder()
	srvWithBase.Handler().ServeHTTP(recAsset, httptest.NewRequest(http.MethodGet, "/dbstudio/assets/app.js", nil))
	if recAsset.Code != http.StatusOK || !strings.Contains(recAsset.Body.String(), `console.log("ok")`) {
		t.Fatalf("带前缀静态资源请求失败: code=%d body=%s", recAsset.Code, recAsset.Body.String())
	}

	// 场景 2：未配置 --base-path，但反代传入 X-Forwarded-Prefix: /dbstudio 时自动注入
	srvAuto := NewServer(ServerConfig{WebFS: mockWeb})
	reqHdr := httptest.NewRequest(http.MethodGet, "/", nil)
	reqHdr.Header.Set("X-Forwarded-Prefix", "/dbstudio")
	recHdr := httptest.NewRecorder()
	srvAuto.Handler().ServeHTTP(recHdr, reqHdr)
	body2 := recHdr.Body.String()
	if !strings.Contains(body2, `<base href="/dbstudio/" />`) || !strings.Contains(body2, `window.__DBSTUDIO_BASE__="/dbstudio"`) {
		t.Fatalf("通过 X-Forwarded-Prefix 自动识别前缀失败: body=%s", body2)
	}

	// 场景 3：不存在的静态资源（.js / assets/*）必须返回 404，严禁 SPA fallback 返回 text/html
	for _, missing := range []string{"/assets/not-found.js", "/dbstudio/assets/not-found.js", "/vendor.css"} {
		recMiss := httptest.NewRecorder()
		srvAuto.Handler().ServeHTTP(recMiss, httptest.NewRequest(http.MethodGet, missing, nil))
		if recMiss.Code != http.StatusNotFound {
			t.Fatalf("缺失静态资源 %s 应返回 404，实际 code=%d ct=%q", missing, recMiss.Code, recMiss.Header().Get("Content-Type"))
		}
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
