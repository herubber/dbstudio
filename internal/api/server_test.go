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

	"dbstudio/internal/driver"
	"dbstudio/internal/session"
	"dbstudio/internal/storage"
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
