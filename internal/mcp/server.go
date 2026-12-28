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

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERChangeEvent MCP 变更 ER 图后的通知载荷（供 Streamable HTTP 触发 WebSocket 实时刷新）
type ERChangeEvent struct {
	Action      string `json:"action"` // created | updated | deleted | rolled_back
	DiagramID   string `json:"diagram_id"`
	Name        string `json:"name,omitempty"`
	ConnID      string `json:"conn_id,omitempty"`
	OwnerUserID string `json:"owner_user_id,omitempty"`
	UpdatedAtMs int64  `json:"updated_at_ms,omitempty"`
}

// Options MCP Server 运行策略配置
type Options struct {
	AllowWrite         bool                           // 是否显式放行数据库/连接写工具（save_connection / create_database_or_schema / execute_sql / apply_er_ddl），默认 false（业务库只读安全模式）
	DisableERWrite     bool                           // 是否显式关闭 ER 图本地画布写工具（默认 false = 默认允许创建/修改/删除/回滚 ER 图，不动业务库）
	AllowLocalPaths    bool                           // 是否允许普通成员在多账号模式下使用服务端本地 SQLite/PEM 文件路径（默认 false）
	AllowedConnections []string                       // 可选：仅暴露指定的 conn_id 白名单（为空表示允许全部可见连接）
	Drivers            *driver.Registry               // 可选：数据库驱动注册表（用于 test_connection 与 save_connection 测活，为空时自动创建默认注册表）
	SchemaOps          *schemaops.Service             // 可选：共享外部注入的 SchemaOps 领域服务（为空时自动基于 sessions/catalog/store 构造）
	EnforceMultiUser   func(ctx context.Context) bool // 可选：返回当前是否启用多账号认证（供 HTTP /mcp 精准隔离成员私有连接与 ER 图）
	OnERChanged        func(ev ERChangeEvent)         // 可选：ER 图落库变更后的通知回调（用于向 Web 端广播刷新）
}

// Server DBStudio 纯 Go 内置 MCP Server（同时支持 stdio 与 Streamable HTTP）
type Server struct {
	store            *storage.Store
	drivers          *driver.Registry
	sessions         *session.Manager
	catalog          *catalog.Service
	dba              *dba.Service
	routines         *routine.Service
	schemaOps        *schemaops.Service
	allowWrite       bool
	allowERWrite     bool
	allowLocalPaths  bool
	allowedMap       map[string]struct{}
	enforceMultiUser func(ctx context.Context) bool
	onERChanged      func(ev ERChangeEvent)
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
	opsSvc := opts.SchemaOps
	if opsSvc == nil && (sessions != nil || store != nil) {
		opsSvc = schemaops.NewService(sessions, cat, nil)
		opsSvc.SetStore(store)
	}
	drvReg := opts.Drivers
	if drvReg == nil {
		drvReg = driver.NewDefaultRegistry()
	}
	allowER := opts.AllowWrite || !opts.DisableERWrite
	return &Server{
		store:            store,
		drivers:          drvReg,
		sessions:         sessions,
		catalog:          cat,
		dba:              dbaSvc,
		routines:         rtSvc,
		schemaOps:        opsSvc,
		allowWrite:       opts.AllowWrite,
		allowERWrite:     allowER,
		allowLocalPaths:  opts.AllowLocalPaths,
		allowedMap:       allowed,
		enforceMultiUser: opts.EnforceMultiUser,
		onERChanged:      opts.OnERChanged,
	}
}

// AllowWrite 返回当前实例是否允许数据库/连接写操作工具
func (s *Server) AllowWrite() bool {
	return s.allowWrite
}

// AllowERWrite 返回当前实例是否允许 ER 图画布创建/修改/删除/回滚工具
func (s *Server) AllowERWrite() bool {
	return s.allowERWrite
}

// CapabilityCatalog 静态可自省的 MCP 能力清单（供 dbstudio mcp tools 无锁输出给任意 CLI/T3 Code Agent）
type CapabilityCatalog struct {
	Name            string     `json:"name"`
	Version         string     `json:"version"`
	ProtocolVersion string     `json:"protocol_version"`
	AllowWrite      bool       `json:"allow_write"`
	AllowERWrite    bool       `json:"allow_er_write"`
	Instructions    string     `json:"instructions"`
	Tools           []Tool     `json:"tools"`
	Prompts         []Prompt   `json:"prompts"`
	Resources       []Resource `json:"resources"`
}

// DescribeCapabilities 无锁返回给定策略下的全部 MCP 工具、Prompts 与静态资源清单（不打开数据库配置库）
func DescribeCapabilities(opts Options) CapabilityCatalog {
	srv := NewServer(nil, nil, nil, nil, nil, opts)
	return CapabilityCatalog{
		Name:            "dbstudio-mcp",
		Version:         core.Version,
		ProtocolVersion: SupportedProtocolVersion,
		AllowWrite:      srv.allowWrite,
		AllowERWrite:    srv.allowERWrite,
		Instructions:    srv.serverInstructions(),
		Tools:           srv.listTools(),
		Prompts:         srv.listPrompts(),
		Resources:       srv.listResources(context.Background()),
	}
}

func (s *Server) isConnectionAllowed(connID string) bool {
	if len(s.allowedMap) == 0 {
		return true
	}
	_, ok := s.allowedMap[strings.TrimSpace(connID)]
	return ok
}

// accessContext 解析当前请求的多账号权限与连接白名单约束：
// - HTTP 开启认证时：严格基于 auth.PrincipalFromContext(ctx) 执行多账号隔离（禁止越权看/改他人私有连接及 ER 图）；
// - 本地 stdio 或未开启认证时：映射为本机管理员，同时仍严格执行 --connections 白名单。
func (s *Server) accessContext(ctx context.Context) storage.ERDiagramAccessContext {
	restrict := len(s.allowedMap) > 0
	multiUserOn := s.enforceMultiUser != nil && s.enforceMultiUser(ctx)
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		return storage.ERDiagramAccessContext{
			UserID:            p.UserID,
			Username:          p.Username,
			IsAdmin:           p.IsAdmin(),
			IncludeAll:        !multiUserOn,
			AllowedConnIDs:    s.allowedMap,
			RestrictConnScope: restrict,
		}
	}
	local := auth.LocalAdminPrincipal("mcp-local")
	return storage.ERDiagramAccessContext{
		UserID:            local.UserID,
		Username:          local.Username,
		IsAdmin:           true,
		IncludeAll:        !multiUserOn,
		AllowedConnIDs:    s.allowedMap,
		RestrictConnScope: restrict,
	}
}

func (s *Server) notifyERChanged(ev ERChangeEvent) {
	if s.onERChanged != nil {
		s.onERChanged(ev)
	}
}

// ServeStdio 以标准 MCP stdio 模式运行（每行一条 JSON-RPC 2.0 报文，日志必须只输出到 stderr）
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	// 本地 stdio 模式默认拥有本机管理员上下文
	if _, ok := auth.PrincipalFromContext(ctx); !ok {
		ctx = auth.WithPrincipal(ctx, auth.LocalAdminPrincipal("stdio"))
	}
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
			"allow_er_write":   s.allowERWrite,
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
				"prompts":   map[string]any{"listChanged": false},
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
			"resources": s.listResources(ctx),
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

	case "prompts/list":
		result = map[string]any{
			"prompts": s.listPrompts(),
		}

	case "prompts/get":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Name) == "" {
			rpcErr = &JSONRPCError{Code: errCodeInvalidParams, Message: "缺少有效的 prompts/get 名称"}
		} else {
			pr, err := s.getPrompt(ctx, strings.TrimSpace(p.Name), p.Arguments)
			if err != nil {
				rpcErr = &JSONRPCError{Code: errCodeInvalidParams, Message: err.Error()}
			} else {
				result = pr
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
	var sb strings.Builder
	sb.WriteString("DBStudio MCP Server（支持 47 方言，内置纯 Go SSH/SSL，绝不暴露明文密码）。\n")
	if s.allowWrite {
		sb.WriteString("【权限】数据库完整读写模式（--allow-write）：可 save_connection（默认先测活）、test_connection、create_database_or_schema、execute_sql（支持多语句与 RETURNING）、apply_er_ddl（默认 safe_additive 增量落库并自动转正草稿表）。\n")
	} else {
		sb.WriteString("【权限】数据库只读模式：允许 list_connections、test_connection(conn_id)、list_databases/schemas/tables、describe_table、list_routines、run_readonly_sql、explain_sql；不改动业务库。\n")
	}
	if s.allowERWrite {
		sb.WriteString("【ER 建模】本地画布已开启写权限（不动业务库）：支持在线自省 + 无连接草稿表 + logical 弱关联/planned_fk + 分层泳道/枚举卡/色标/鸦足记法；建议先 dry_run=true 体检碰撞与孤立表再落盘，增量改动用 update_er_diagram（带 expected_updated_at_ms），误操作可 rollback_er_diagram。\n")
	} else {
		sb.WriteString("【ER 建模】当前为 ER 只读浏览模式。\n")
	}
	sb.WriteString("【推荐起手】先调 list_connections / list_er_diagrams；查阅准确方言 ID 读资源 dbstudio://dialects；标准端到端流程可调用内置 Prompts（er-full-lifecycle / er-from-codebase / er-design-blueprint / er-audit-and-polish）。")
	return sb.String()
}

func (s *Server) listResources(ctx context.Context) []Resource {
	resources := []Resource{
		{
			URI:         "dbstudio://connections",
			Name:        "已保存数据库连接（脱敏）",
			Description: "列出当前主体可见的数据库连接元数据（不含密码与私钥）",
			MimeType:    "application/json",
		},
		{
			URI:         "dbstudio://dialects",
			Name:        "支持的 47 数据库方言清单",
			Description: "列出 DBStudio 内置的全部数据库方言标识、分组及默认端口",
			MimeType:    "application/json",
		},
		{
			URI:         "dbstudio://er-diagrams",
			Name:        "已保存 ER 关系图清单",
			Description: "列出当前可见的全部数据库与设计态草稿 ER 图摘要",
			MimeType:    "application/json",
		},
	}

	// 动态暴露最近 30 张可见 ER 图为可直读资源，便于支持 MCP Resources 的客户端直接 @ 引用上下文
	if s.store != nil {
		if list, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{}, s.accessContext(ctx)); err == nil {
			limit := min(len(list), 30)
			for i := 0; i < limit; i++ {
				item := list[i]
				scope := strings.Trim(strings.Join([]string{item.ConnName, item.Database, item.Schema}, "/"), "/")
				if scope == "" {
					scope = "独立设计草案"
				}
				resources = append(resources, Resource{
					URI:         "dbstudio://er-diagrams/" + item.ID,
					Name:        fmt.Sprintf("ER · %s", item.Name),
					Description: fmt.Sprintf("%s（%d 表 / %d 关系）", scope, item.NodeCount, item.EdgeCount),
					MimeType:    "application/json",
				})
			}
		}
	}
	return resources
}

func (s *Server) readResource(ctx context.Context, uri string) ([]ResourceContent, error) {
	switch {
	case uri == "dbstudio://connections":
		conns, err := s.filteredConnections(ctx)
		if err != nil {
			return nil, err
		}
		b, _ := json.MarshalIndent(conns, "", "  ")
		return []ResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}}, nil

	case uri == "dbstudio://dialects":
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

	case uri == "dbstudio://er-diagrams":
		if s.store == nil {
			return nil, fmt.Errorf("本地配置仓库未初始化")
		}
		list, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{}, s.accessContext(ctx))
		if err != nil {
			return nil, err
		}
		b, _ := json.MarshalIndent(list, "", "  ")
		return []ResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}}, nil

	case strings.HasPrefix(uri, "dbstudio://er-diagrams/"):
		if s.store == nil {
			return nil, fmt.Errorf("本地配置仓库未初始化")
		}
		diagramID := strings.TrimSpace(strings.TrimPrefix(uri, "dbstudio://er-diagrams/"))
		rec, err := s.store.GetERDiagramForAccess(ctx, diagramID, s.accessContext(ctx))
		if err != nil {
			return nil, err
		}
		view := schemaops.SummarizeERDiagram(rec, "compact")
		mmdRes, _ := schemaops.ExportERDiagram(rec, schemaops.ExportERDiagramOptions{Format: "mermaid"})
		b, _ := json.MarshalIndent(map[string]any{
			"semantic_view": view,
			"mermaid":       mmdRes.Content,
		}, "", "  ")
		return []ResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}}, nil

	default:
		return nil, fmt.Errorf("未知资源 URI: %s", uri)
	}
}

func marshalRPC(resp JSONRPCResponse) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(resp)
	return bytes.TrimRight(buf.Bytes(), "\n")
}
