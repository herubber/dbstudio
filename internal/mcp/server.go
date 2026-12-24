package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// Options MCP Server 运行策略配置
type Options struct {
	AllowWrite         bool     // 是否显式放行写工具（save_connection / execute_sql），默认 false（只读安全模式）
	AllowedConnections []string // 可选：仅暴露指定的 conn_id 白名单（为空表示允许全部已保存连接）
}

// Server DBStudio 纯 Go 内置 MCP Server（同时支持 stdio 与 Streamable HTTP）
type Server struct {
	store      *storage.Store
	sessions   *session.Manager
	catalog    *catalog.Service
	dba        *dba.Service
	routines   *routine.Service
	allowWrite bool
	allowedMap map[string]struct{}
}

// NewServer 构造 DBStudio MCP Server
func NewServer(
	store *storage.Store,
	sessions *session.Manager,
	cat *catalog.Service,
	dbaSvc *dba.Service,
	rtSvc *routine.Service,
	opts Options,
) *Server {
	var allowed map[string]struct{}
	if len(opts.AllowedConnections) > 0 {
		allowed = make(map[string]struct{}, len(opts.AllowedConnections))
		for _, id := range opts.AllowedConnections {
			if t := strings.TrimSpace(id); t != "" {
				allowed[t] = struct{}{}
			}
		}
	}
	return &Server{
		store:      store,
		sessions:   sessions,
		catalog:    cat,
		dba:        dbaSvc,
		routines:   rtSvc,
		allowWrite: opts.AllowWrite,
		allowedMap: allowed,
	}
}

// AllowWrite 返回当前实例是否允许写操作工具
func (s *Server) AllowWrite() bool {
	return s.allowWrite
}

func (s *Server) isConnectionAllowed(connID string) bool {
	if len(s.allowedMap) == 0 {
		return true
	}
	_, ok := s.allowedMap[strings.TrimSpace(connID)]
	return ok
}

// ServeStdio 以标准 MCP stdio 模式运行（每行一条 JSON-RPC 2.0 报文，日志必须只输出到 stderr）
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	// 支持最大 8MB 单条报文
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
		respBytes, hasResp := s.HandleMessage(ctx, line)
		if !hasResp {
			continue
		}
		if _, err := w.Write(append(respBytes, '\n')); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// ServeHTTP 提供标准 MCP Streamable HTTP 端点（POST /mcp 处理 JSON-RPC 报文，GET 返回只读能力摘要）
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("MCP-Protocol-Version", SupportedProtocolVersion)

	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":             "dbstudio-mcp",
			"version":          core.Version,
			"protocol_version": SupportedProtocolVersion,
			"allow_write":      s.allowWrite,
			"transport":        "streamable-http",
		})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, "读取请求体失败", http.StatusBadRequest)
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		http.Error(w, "请求体不能为空", http.StatusBadRequest)
		return
	}

	// 支持 JSON-RPC 批量数组或单个对象
	if trimmed[0] == '[' {
		var rawItems []json.RawMessage
		if err := json.Unmarshal(trimmed, &rawItems); err != nil {
			s.writeRPCError(w, nil, errCodeParseError, "无效的 JSON 批量报文")
			return
		}
		responses := make([]json.RawMessage, 0, len(rawItems))
		for _, item := range rawItems {
			if respBytes, ok := s.HandleMessage(r.Context(), item); ok {
				responses = append(responses, json.RawMessage(respBytes))
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(responses)
		return
	}

	respBytes, hasResp := s.HandleMessage(r.Context(), trimmed)
	if !hasResp {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(respBytes)
}

func (s *Server) writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &JSONRPCError{Code: code, Message: msg},
	}
	_ = json.NewEncoder(w).Encode(resp)
}

// HandleMessage 处理单条 JSON-RPC 2.0 报文；若为通知（无 id）则返回 (nil, false)
func (s *Server) HandleMessage(ctx context.Context, raw []byte) ([]byte, bool) {
	var req JSONRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		out, _ := json.Marshal(JSONRPCResponse{
			JSONRPC: "2.0",
			Error:   &JSONRPCError{Code: errCodeParseError, Message: "JSON 解析失败: " + err.Error()},
		})
		return out, true
	}

	isNotification := len(bytes.TrimSpace(req.ID)) == 0 || string(bytes.TrimSpace(req.ID)) == "null"
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		if isNotification {
			return nil, false
		}
		return marshalRPC(JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &JSONRPCError{Code: errCodeInvalidRequest, Message: "仅支持 JSON-RPC 2.0"},
		}), true
	}

	// 通知类方法无需返回响应
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil, false
	}

	var result any
	var rpcErr *JSONRPCError

	switch req.Method {
	case "initialize":
		var initParams struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &initParams)
		protoVer := SupportedProtocolVersion
		if initParams.ProtocolVersion == "2024-11-05" || initParams.ProtocolVersion == "2025-03-26" {
			protoVer = initParams.ProtocolVersion
		}
		result = map[string]any{
			"protocolVersion": protoVer,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "dbstudio",
				"version": core.Version,
			},
			"instructions": s.serverInstructions(),
		}

	case "ping":
		result = map[string]any{}

	case "tools/list":
		result = map[string]any{
			"tools": s.listTools(),
		}

	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			rpcErr = &JSONRPCError{Code: errCodeInvalidParams, Message: "缺少有效的 tools/call 参数"}
		} else {
			result = s.callTool(ctx, strings.TrimSpace(p.Name), p.Arguments)
		}

	case "resources/list":
		result = map[string]any{
			"resources": s.listResources(),
		}

	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.URI) == "" {
			rpcErr = &JSONRPCError{Code: errCodeInvalidParams, Message: "缺少资源 URI"}
		} else {
			contents, err := s.readResource(ctx, strings.TrimSpace(p.URI))
			if err != nil {
				rpcErr = &JSONRPCError{Code: errCodeInvalidParams, Message: err.Error()}
			} else {
				result = map[string]any{"contents": contents}
			}
		}

	default:
		rpcErr = &JSONRPCError{Code: errCodeMethodNotFound, Message: fmt.Sprintf("未支持的 MCP 方法: %s", req.Method)}
	}

	if isNotification {
		return nil, false
	}
	return marshalRPC(JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  result,
		Error:   rpcErr,
	}), true
}

func (s *Server) serverInstructions() string {
	mode := "只读安全模式（仅允许查询连接清单、元数据自省、执行计划与受限只读 SELECT 查询）"
	if s.allowWrite {
		mode = "读写模式（已显式启用 --allow-write，允许保存连接与执行受控写 SQL）"
	}
	return "DBStudio MCP Server：统一访问 DBStudio 本地加密配置的 47 方言数据库连接（自动复用内置 SSH 隧道与 SSL 配置，绝不暴露明文密码）。当前权限模式：" + mode + "。"
}

func (s *Server) listResources() []Resource {
	return []Resource{
		{
			URI:         "dbstudio://connections",
			Name:        "已保存数据库连接（脱敏）",
			Description: "列出 DBStudio 中配置的所有数据库连接元数据（不含密码与私钥）",
			MimeType:    "application/json",
		},
		{
			URI:         "dbstudio://dialects",
			Name:        "支持的 47 数据库方言清单",
			Description: "列出 DBStudio 内置的全部数据库方言标识、分组及默认端口",
			MimeType:    "application/json",
		},
	}
}

func (s *Server) readResource(ctx context.Context, uri string) ([]ResourceContent, error) {
	switch uri {
	case "dbstudio://connections":
		conns, err := s.filteredConnections(ctx)
		if err != nil {
			return nil, err
		}
		b, _ := json.MarshalIndent(conns, "", "  ")
		return []ResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}}, nil

	case "dbstudio://dialects":
		all := dialect.AllSpecs()
		items := make([]map[string]any, 0, len(all))
		for _, d := range all {
			items = append(items, map[string]any{
				"id":           d.ID,
				"label":        d.Label,
				"category":     d.Category,
				"family":       d.Family,
				"default_port": d.DefaultPort,
			})
		}
		b, _ := json.MarshalIndent(items, "", "  ")
		return []ResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}}, nil

	default:
		return nil, fmt.Errorf("未知资源 URI: %s", uri)
	}
}

func marshalRPC(resp JSONRPCResponse) []byte {
	b, _ := json.Marshal(resp)
	return b
}
