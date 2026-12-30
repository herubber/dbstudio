package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestRemoteProxy_ExportERDiagramTicketAndLocalSave(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	// 保存一张 ER 图用于导出
	payload := schemaops.SavedERPayload{
		Version: 1,
		Nodes: []schemaops.SavedERNode{
			{
				ID: "public.sys_user", Position: schemaops.ERPosition{X: 80, Y: 80}, Width: 260,
				Entity: schemaops.ERNode{
					ID: "public.sys_user", Schema: "public", Table: "sys_user",
					Columns: []schemaops.ERColumn{{Name: "id", DataType: "bigint", IsPrimaryKey: true}},
				},
			},
		},
	}
	pJSON, _ := schemaops.MarshalSavedERPayload(payload)
	saved, err := store.SaveERDiagram(ctx, storage.SavedERDiagram{
		SavedERDiagramSummary: storage.SavedERDiagramSummary{Name: "远程导出测试图", Driver: "postgres", NodeCount: 1},
		PayloadJSON:           pJSON,
	})
	if err != nil {
		t.Fatalf("保存 ER 图失败: %v", err)
	}

	var ts *httptest.Server
	srv := NewServer(store, nil, nil, nil, nil, Options{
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

	// 1. 验证 --remote 代理拦截 export_er_diagram(output_path) 后流式写入本机文件且省略大文本
	localOut := filepath.Join(t.TempDir(), "sub", "arch.html")
	rpcReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "export_er_diagram",
			"arguments": map[string]any{
				"diagram_id":  saved.ID,
				"format":      "html",
				"output_path": localOut,
			},
		},
	})

	respBytes, hasResp := forwardRemoteMCPMessage(ctx, ts.Client(), ts.URL+"/mcp", "", rpcReq)
	if !hasResp {
		t.Fatalf("期望返回 JSON-RPC 响应")
	}
	var rpcResp struct {
		Result CallToolResult `json:"result"`
		Error  *JSONRPCError  `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &rpcResp); err != nil || rpcResp.Error != nil || rpcResp.Result.IsError {
		t.Fatalf("--remote 代理落盘失败: err=%v resp=%s", err, string(respBytes))
	}
	var outObj map[string]any
	if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &outObj); err != nil {
		t.Fatalf("解析工具 JSON 失败: %v", err)
	}
	if outObj["saved_locally_by_remote_proxy"] != true || outObj["saved_path"] != localOut {
		t.Fatalf("未回填本机代理落盘路径: %+v", outObj)
	}
	if contentStr, _ := outObj["content"].(string); contentStr != "" {
		t.Fatalf("本机落盘后应当省略大体积 content 节省 Token，实际长度 %d", len(contentStr))
	}
	rawDisk, err := os.ReadFile(localOut)
	if err != nil || !strings.Contains(string(rawDisk), "</html>") {
		t.Fatalf("本机落盘 HTML 不完整: err=%v len=%d", err, len(rawDisk))
	}

	// 2. 验证下载票据响应头必须强制 attachment + CSP sandbox + nosniff
	info, err := srv.downloads.Put("test.html", "text/html; charset=utf-8", []byte("<html><body>ok</body></html>"), 1, "u1")
	if err != nil {
		t.Fatalf("写入票据失败: %v", err)
	}
	dlResp, err := ts.Client().Get(ts.URL + "/mcp/downloads/" + info.Ticket)
	if err != nil {
		t.Fatalf("下载票据请求失败: %v", err)
	}
	_ = dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		t.Fatalf("首次下载期望 200，实际 %d", dlResp.StatusCode)
	}
	if !strings.Contains(dlResp.Header.Get("Content-Disposition"), "attachment;") ||
		dlResp.Header.Get("Content-Security-Policy") != "sandbox" ||
		dlResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("下载端点缺少强制防同源 XSS 安全响应头: %+v", dlResp.Header)
	}
	// 单次消费后再次 GET 必须 404
	dlResp2, err := ts.Client().Get(ts.URL + "/mcp/downloads/" + info.Ticket)
	if err != nil {
		t.Fatalf("二次下载请求失败: %v", err)
	}
	_ = dlResp2.Body.Close()
	if dlResp2.StatusCode != http.StatusNotFound {
		t.Fatalf("单次票据消费后二次下载期望 404，实际 %d", dlResp2.StatusCode)
	}

	// 3. 验证 enforceToolResultBudgetForTool 对 export_er_diagram 严禁硬砍半截 HTML
	hugeHTML := strings.Repeat("<div>hello</div>", 40000)
	clipped := enforceToolResultBudgetForTool("export_er_diagram", CallToolResult{
		Content: []ContentBlock{{Type: "text", Text: hugeHTML}},
	}, 512*1024)
	if !clipped.IsError || !strings.Contains(clipped.Content[0].Text, "EXPORT_TOO_LARGE_FOR_INLINE") {
		t.Fatalf("export_er_diagram 超预算应返回闭合错误 JSON 而非硬切半截文本: %+v", clipped)
	}
}
