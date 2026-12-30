package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RemoteProxyOptions 本地 stdio 到远端 Streamable HTTP /mcp 的无锁透明代理参数
type RemoteProxyOptions struct {
	RemoteURL          string        // 远端 DBStudio 地址（如 http://127.0.0.1:8520 或 https://db.example.com/mcp）
	BearerToken        string        // 可选：API 令牌（如 dbs_pat_...）
	Timeout            time.Duration // 单次 RPC 请求超时（默认 120s）
	InsecureSkipVerify bool          // 是否跳过自签名 HTTPS 证书校验（默认 false）
}

// NormalizeRemoteMCPURL 将用户输入的服务根地址或 /mcp 地址归一化为精确的 Streamable HTTP /mcp URL
func NormalizeRemoteMCPURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("远端 MCP 地址不能为空")
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "http://" + trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("无效的远端 MCP URL %q", raw)
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/mcp") {
		p += "/mcp"
	}
	u.Path = p
	return u.String(), nil
}

// ServeRemoteProxy 运行无本地配置库依赖的 stdio ↔ Streamable HTTP MCP 透明桥接代理。
// 解决 DBStudio 以独立系统用户（0700 数据目录）、Docker 容器或远程服务器常驻运行时的本地 AI Agent 共享接入问题；
// 并针对 export_er_diagram(output_path) 提供透明客户端本机流式落盘（零大文本上下文 Token 消耗）。
func ServeRemoteProxy(ctx context.Context, r io.Reader, w io.Writer, opts RemoteProxyOptions) error {
	targetURL, err := NormalizeRemoteMCPURL(opts.RemoteURL)
	if err != nil {
		return err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if opts.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		respLine, hasResp := forwardRemoteMCPMessage(ctx, client, targetURL, strings.TrimSpace(opts.BearerToken), line)
		if !hasResp || len(respLine) == 0 {
			continue
		}
		if _, wErr := w.Write(append(bytes.TrimRight(respLine, "\r\n"), '\n')); wErr != nil {
			return wErr
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// interceptRemoteExportOutputPath 在发往远端前拦截 export_er_diagram(output_path)：
// 将本机目标路径锁死在代理本地变量（绝不相信远端响应返回的路径），同时将请求改写为 delivery="ticket" 换取极轻量下载票据。
func interceptRemoteExportOutputPath(payload []byte) (rewritten []byte, localOutputPath string) {
	var envelope map[string]any
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return payload, ""
	}
	if m, _ := envelope["method"].(string); m != "tools/call" {
		return payload, ""
	}
	params, ok := envelope["params"].(map[string]any)
	if !ok {
		return payload, ""
	}
	if name, _ := params["name"].(string); name != "export_er_diagram" && name != "export_data_dictionary" && name != "diff_er_diagrams" && name != "visualize_sql_on_er" {
		return payload, ""
	}
	args, ok := params["arguments"].(map[string]any)
	if !ok {
		return payload, ""
	}
	rawOut, _ := args["output_path"].(string)
	outPath := strings.TrimSpace(rawOut)
	if outPath == "" {
		return payload, ""
	}
	// 删除 output_path 并强制走服务端临时票据流式下发，避免远端拒绝或返回 500KB 内联 JSON
	delete(args, "output_path")
	args["delivery"] = "ticket"
	params["arguments"] = args
	envelope["params"] = params
	b, err := json.Marshal(envelope)
	if err != nil {
		return payload, ""
	}
	return b, outPath
}

func resolveDownloadURLAgainstTarget(targetMCPURL, rawDownloadURL string) (string, error) {
	dl := strings.TrimSpace(rawDownloadURL)
	if dl == "" {
		return "", fmt.Errorf("远端导出响应缺少 download_url")
	}
	base, err := url.Parse(targetMCPURL)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(dl)
	if err != nil {
		return "", err
	}
	resolved := base.ResolveReference(ref)
	// 安全护栏：限制票据下载只能回连同一远端主机，杜绝 SSRF 跳转至其他内网地址
	if !strings.EqualFold(resolved.Host, base.Host) {
		return "", fmt.Errorf("远端返回的 download_url 主机 (%s) 与已配置远端主机 (%s) 不一致，已出于安全拒绝下载", resolved.Host, base.Host)
	}
	return resolved.String(), nil
}

func completeRemoteExportDownload(
	ctx context.Context,
	client *http.Client,
	targetMCPURL, token, localOutPath string,
	rawResp []byte,
) []byte {
	var rpcResp struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  *CallToolResult `json:"result,omitempty"`
		Error   *JSONRPCError   `json:"error,omitempty"`
	}
	if err := json.Unmarshal(rawResp, &rpcResp); err != nil || rpcResp.Error != nil || rpcResp.Result == nil || rpcResp.Result.IsError {
		return rawResp
	}
	if len(rpcResp.Result.Content) == 0 || rpcResp.Result.Content[0].Type != "text" {
		return rawResp
	}
	var payloadMap map[string]any
	if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &payloadMap); err != nil {
		return rawResp
	}
	rawDLURL, _ := payloadMap["download_url"].(string)
	if strings.TrimSpace(rawDLURL) == "" {
		return rawResp
	}
	expectedSHA, _ := payloadMap["sha256"].(string)

	dlURL, err := resolveDownloadURLAgainstTarget(targetMCPURL, rawDLURL)
	if err != nil {
		payloadMap["remote_save_error"] = err.Error()
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		payloadMap["remote_save_error"] = "构造下载请求失败: " + err.Error()
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-DBStudio-Remote-Client", "1")

	resp, err := client.Do(req)
	if err != nil {
		payloadMap["remote_save_error"] = "流式下载远端导出产物失败: " + err.Error()
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		payloadMap["remote_save_error"] = fmt.Sprintf("远端下载票据返回异常状态码 %d", resp.StatusCode)
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}

	// 严格使用调用前在本机锁定的 localOutPath 落盘（如 PNG 降级成 SVG 则按约定后缀微调）
	finalOut := localOutPath
	if fmtStr, _ := payloadMap["format"].(string); strings.EqualFold(fmtStr, "svg") && strings.HasSuffix(strings.ToLower(finalOut), ".png") {
		finalOut = finalOut[:len(finalOut)-4] + ".svg"
	}
	absPath, err := filepath.Abs(finalOut)
	if err != nil {
		absPath = finalOut
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		payloadMap["remote_save_error"] = "创建本机输出目录失败: " + err.Error()
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}

	tmpPath := absPath + ".dbstudio.tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		payloadMap["remote_save_error"] = "打开本机输出文件失败: " + err.Error()
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}
	h := sha256.New()
	written, cpErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, MaxDownloadDiskBytes))
	closeErr := f.Close()
	if cpErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if cpErr != nil {
			payloadMap["remote_save_error"] = "写入本机导出文件失败: " + cpErr.Error()
		} else {
			payloadMap["remote_save_error"] = "关闭本机导出文件失败: " + closeErr.Error()
		}
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(expectedSHA, actualSHA) {
		_ = os.Remove(tmpPath)
		payloadMap["remote_save_error"] = fmt.Sprintf("下载文件 SHA-256 校验失败（期望 %s，实际 %s）", expectedSHA, actualSHA)
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}
	if err := os.Rename(tmpPath, absPath); err != nil {
		_ = os.Remove(tmpPath)
		payloadMap["remote_save_error"] = "落盘重命名失败: " + err.Error()
		return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, true)
	}

	payloadMap["saved_path"] = absPath
	payloadMap["size_bytes"] = written
	payloadMap["sha256"] = actualSHA
	payloadMap["saved_locally_by_remote_proxy"] = true
	delete(payloadMap, "download_command")
	delete(payloadMap, "download_ticket")
	delete(payloadMap, "download_url")
	delete(payloadMap, "download_expires_in_seconds")
	return repackRemoteToolPayload(rpcResp.JSONRPC, rpcResp.ID, rpcResp.Result, payloadMap, false)
}

func repackRemoteToolPayload(jsonrpc string, id json.RawMessage, origRes *CallToolResult, payloadMap map[string]any, isErr bool) []byte {
	b, _ := json.MarshalIndent(payloadMap, "", "  ")
	res := *origRes
	res.IsError = isErr
	res.Content = append([]ContentBlock{{Type: "text", Text: string(b)}}, origRes.Content[1:]...)
	return marshalRPC(JSONRPCResponse{
		JSONRPC: jsonrpc,
		ID:      id,
		Result:  res,
	})
}

func forwardRemoteMCPMessage(ctx context.Context, client *http.Client, targetURL, token string, payload []byte) ([]byte, bool) {
	// 提取请求 id，以便在网络异常或 HTTP 401/403/404 时返回合法的 JSON-RPC Error 而非断流卡死宿主
	var probe struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(payload, &probe)
	isNotification := (len(bytes.TrimSpace(probe.ID)) == 0 || string(bytes.TrimSpace(probe.ID)) == "null") &&
		strings.HasPrefix(probe.Method, "notifications/")

	sendPayload, localOutPath := interceptRemoteExportOutputPath(payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(sendPayload))
	if err != nil {
		if isNotification {
			return nil, false
		}
		return marshalRPC(JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      probe.ID,
			Error:   &JSONRPCError{Code: -32603, Message: "构造远端 MCP 请求失败: " + err.Error()},
		}), true
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("MCP-Protocol-Version", SupportedProtocolVersion)
	req.Header.Set("X-DBStudio-Remote-Client", "1")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := client.Do(req)
	if err != nil {
		if isNotification {
			return nil, false
		}
		msg := fmt.Sprintf("连接远端 DBStudio MCP 服务 (%s) 失败: %v（请确认 dbstudio serve 正在运行且已开启 HTTP /mcp）", targetURL, err)
		return marshalRPC(JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      probe.ID,
			Error:   &JSONRPCError{Code: -32001, Message: msg},
		}), true
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, false
	}

	body, rErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rErr != nil {
		if isNotification {
			return nil, false
		}
		return marshalRPC(JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      probe.ID,
			Error:   &JSONRPCError{Code: -32002, Message: "读取远端 MCP 响应失败: " + rErr.Error()},
		}), true
	}

	if resp.StatusCode >= 400 {
		if isNotification {
			return nil, false
		}
		hint := strings.TrimSpace(string(body))
		if len(hint) > 300 {
			hint = hint[:300] + "..."
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			hint = "远端服务拒绝认证 (401)：请检查环境变量或 --token 传入的 API 令牌是否有效、未过期且未吊销"
		case http.StatusForbidden:
			hint = "远端服务拒绝访问 (403)：" + hint
		case http.StatusNotFound:
			hint = fmt.Sprintf("远端端点 %s 返回 404：请在 DBStudio Web「安全与 MCP」设置中开启 HTTP /mcp，或为 dbstudio serve 添加 --enable-mcp-http", targetURL)
		}
		return marshalRPC(JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      probe.ID,
			Error:   &JSONRPCError{Code: -32000 - resp.StatusCode, Message: hint},
		}), true
	}

	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, false
	}

	if localOutPath != "" {
		trimmed = completeRemoteExportDownload(ctx, client, targetURL, token, localOutPath, trimmed)
	}

	// 压缩为单行 JSON，严格契合 MCP stdio 每行一条报文的传输协议
	var compact bytes.Buffer
	if cErr := json.Compact(&compact, trimmed); cErr == nil {
		return compact.Bytes(), true
	}
	return trimmed, true
}
