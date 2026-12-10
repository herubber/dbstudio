package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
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
