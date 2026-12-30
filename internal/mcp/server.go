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
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERChangeEvent MCP 变更 ER 图后的通知载荷（供 Streamable HTTP 触发 WebSocket 实时刷新）
type ERChangeEvent struct {
	Action      string `json:"action"`          // created | updated | deleted | rolled_back
	Scope       string `json:"scope,omitempty"` // canvas(默认) | scenarios | all
	DiagramID   string `json:"diagram_id"`
	Name        string `json:"name,omitempty"`
	ConnID      string `json:"conn_id,omitempty"`
	OwnerUserID string `json:"owner_user_id,omitempty"`
	UpdatedAtMs int64  `json:"updated_at_ms,omitempty"`
}

// Options MCP Server 运行策略配置
type Options struct {
	AllowWrite           bool                             // 是否显式放行数据库/连接写工具（save_connection / create_database_or_schema / execute_sql / apply_er_ddl），默认 false（业务库只读安全模式）
	DisableERWrite       bool                             // 是否显式关闭 ER 图本地画布写工具（默认 false = 默认允许创建/修改/删除/回滚 ER 图，不动业务库）
	AllowLocalPaths      bool                             // 是否允许普通成员在多账号模式下使用服务端本地 SQLite/PEM 文件路径（默认 false）
	AllowedConnections   []string                         // 可选：仅暴露指定的 conn_id 白名单（为空表示允许全部可见连接）
	Drivers              *driver.Registry                 // 可选：数据库驱动注册表（用于 test_connection 与 save_connection 测活，为空时自动创建默认注册表）
	Jobs                 *job.Manager                     // 可选：共享外部注入的后台任务中心（备份/恢复/传输/数据同步统一调度）
	Pipeline             *pipeline.Service                // 可选：共享外部注入的 7 合 1 数据搬运与受管备份服务
	SchemaOps            *schemaops.Service               // 可选：共享外部注入的 SchemaOps 领域服务（为空时自动基于 sessions/catalog/store 构造）
	Compare              *compare.Service                 // 可选：共享外部注入的结构与数据比对服务（为空时自动基于 sessions/catalog 构造）
	EnforceMultiUser     func(ctx context.Context) bool   // 可选：返回当前是否启用多账号认证（供 HTTP /mcp 精准隔离成员私有连接与 ER 图）
	DynamicAllowWrite    func(ctx context.Context) bool   // 可选：运行时动态读取全局默认数据库写开关
	DynamicAllowERWrite  func(ctx context.Context) bool   // 可选：运行时动态读取全局默认 ER 画布写开关
	DataDir              string                           // 可选：服务端数据目录（用于 0700 临时导出下载票据池，零常驻堆内存）
	ResolvePublicBaseURL func(ctx context.Context) string // 可选：从当前 HTTP 请求可信推导公网/反代基址（如 https://host:8443/dbstudio）
	OnERChanged          func(ev ERChangeEvent)           // 可选：ER 图落库变更后的通知回调（用于向 Web 端广播刷新）
}

// Server DBStudio 纯 Go 内置 MCP Server（同时支持 stdio 与 Streamable HTTP）
type Server struct {
	store                *storage.Store
	drivers              *driver.Registry
	sessions             *session.Manager
	catalog              *catalog.Service
	dba                  *dba.Service
	routines             *routine.Service
	jobs                 *job.Manager
	pipeline             *pipeline.Service
	schemaOps            *schemaops.Service
	compare              *compare.Service
	downloads            *DownloadTicketStore
	allowWrite           bool
	allowERWrite         bool
	allowLocalPaths      bool
	allowedMap           map[string]struct{}
	enforceMultiUser     func(ctx context.Context) bool
	dynamicAllowWrite    func(ctx context.Context) bool
	dynamicAllowERWrite  func(ctx context.Context) bool
	resolvePublicBaseURL func(ctx context.Context) string
	onERChanged          func(ev ERChangeEvent)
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
	drvReg := opts.Drivers
	if drvReg == nil {
		drvReg = driver.NewDefaultRegistry()
	}
	opsSvc := opts.SchemaOps
	if opsSvc == nil && (sessions != nil || store != nil) {
		opsSvc = schemaops.NewService(sessions, cat, nil)
		opsSvc.SetStore(store)
	}
	if opsSvc != nil {
		opsSvc.SetDrivers(drvReg)
		if dbaSvc != nil {
			opsSvc.SetSQLExplainer(adaptDBAExplainer(dbaSvc))
		}
	}
	cmpSvc := opts.Compare
	if cmpSvc == nil && sessions != nil && cat != nil {
		cmpSvc = compare.NewService(sessions, cat, opts.Jobs)
		if opts.Pipeline != nil {
			cmpSvc.SetPipeline(opts.Pipeline)
		}
		if store != nil {
			cmpSvc.SetStore(store)
		}
	}
	allowER := opts.AllowWrite || !opts.DisableERWrite
	return &Server{
		store:                store,
		drivers:              drvReg,
		sessions:             sessions,
		catalog:              cat,
		dba:                  dbaSvc,
		routines:             rtSvc,
		jobs:                 opts.Jobs,
		pipeline:             opts.Pipeline,
		schemaOps:            opsSvc,
		compare:              cmpSvc,
		downloads:            NewDownloadTicketStore(opts.DataDir),
		allowWrite:           opts.AllowWrite,
		allowERWrite:         allowER,
		allowLocalPaths:      opts.AllowLocalPaths,
		allowedMap:           allowed,
		enforceMultiUser:     opts.EnforceMultiUser,
		dynamicAllowWrite:    opts.DynamicAllowWrite,
		dynamicAllowERWrite:  opts.DynamicAllowERWrite,
		resolvePublicBaseURL: opts.ResolvePublicBaseURL,
		onERChanged:          opts.OnERChanged,
	}
}

func (s *Server) baseAllowWrite(ctx context.Context) bool {
	if s.dynamicAllowWrite != nil {
		return s.dynamicAllowWrite(ctx)
	}
	return s.allowWrite
}

func (s *Server) baseAllowERWrite(ctx context.Context) bool {
	if s.baseAllowWrite(ctx) {
		return true
	}
	if s.dynamicAllowERWrite != nil {
		return s.dynamicAllowERWrite(ctx)
	}
	return s.allowERWrite
}

// effectiveWriteCapabilities 兼容旧调用点：基于 V2 8 大原子 Scope 汇总数据库写、本地画布写与连接管理能力
func (s *Server) effectiveWriteCapabilities(ctx context.Context) (allowDBWrite, allowERWrite, allowConnManage bool) {
	caps := s.resolveCapabilities(ctx)
	allowDBWrite = (caps.SchemaMigrate || caps.DBWrite || caps.OpsSync) && caps.HasWritableConn
	return allowDBWrite, caps.WorkspaceWrite, caps.AdminConnections
}

// AllowWrite 返回当前实例默认是否允许数据库/连接写操作工具
func (s *Server) AllowWrite() bool {
	return s.baseAllowWrite(context.Background())
}

// AllowERWrite 返回当前实例默认是否允许 ER 图画布创建/修改/删除/回滚工具
func (s *Server) AllowERWrite() bool {
	return s.baseAllowERWrite(context.Background())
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

// accessContext 解析当前请求的多账号权限、分级 API 令牌策略与连接白名单约束：
// - HTTP 开启认证或携带 dbs_pat_ 策略令牌时：严格基于 auth.PrincipalFromContext(ctx) 执行多账号隔离与连接白名单裁剪；
// - 本地 stdio 或未开启认证且无策略令牌时：映射为本机管理员，同时仍严格执行 --connections 白名单。
func (s *Server) accessContext(ctx context.Context) storage.ERDiagramAccessContext {
	restrict := len(s.allowedMap) > 0
	multiUserOn := s.enforceMultiUser != nil && s.enforceMultiUser(ctx)
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		allowed := s.allowedMap
		if p.TokenPolicy != nil {
			restrict = true
			allowed = make(map[string]struct{})
			if s.store != nil {
				if all, err := s.store.ListConnectionsForUser(ctx, p.UserID, !multiUserOn); err == nil {
					pol := p.TokenPolicy.Normalize()
					for _, c := range all {
						if !s.isConnectionAllowed(c.ConnID) {
							continue
						}
						if lvl, _ := pol.EffectiveConnAccess(c); lvl != "denied" {
							allowed[c.ConnID] = struct{}{}
						}
					}
				}
			}
			// 放置非空哨兵，确保全 denied 令牌在 storage 层严格拦截一切绑定连接的 ER 图
			if len(allowed) == 0 {
				allowed["__none__"] = struct{}{}
			}
		}
		return storage.ERDiagramAccessContext{
			UserID:            p.UserID,
			Username:          p.Username,
			IsAdmin:           p.IsAdmin(),
			IncludeAll:        !multiUserOn,
			AllowedConnIDs:    allowed,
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

type ctxKeyStdioTransport struct{}
type ctxKeyRemoteClient struct{}

// IsStdioContext 判断当前请求是否来自本地进程直连 stdio 通道（用于限制本地文件落盘能力，防止 HTTP 远程调用任意写服务端磁盘）
func IsStdioContext(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyStdioTransport{}).(bool)
	return v
}

// IsRemoteClientContext 判断当前 HTTP 请求是否由本机 `dbstudio mcp --remote` 透明代理发起
func IsRemoteClientContext(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyRemoteClient{}).(bool)
	return v
}

// ServeDownloadHTTP 处理 GET/HEAD /mcp/downloads/{ticket}，通过高熵短期票据流式下发大导出产物
func (s *Server) ServeDownloadHTTP(w http.ResponseWriter, r *http.Request, ticket string) {
	if s.downloads == nil {
		http.NotFound(w, r)
		return
	}
	s.downloads.ServeHTTP(w, r, ticket)
}

// ServeStdio 以标准 MCP stdio 模式运行（每行一条 JSON-RPC 2.0 报文，日志必须只输出到 stderr）
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	ctx = context.WithValue(ctx, ctxKeyStdioTransport{}, true)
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
		allowDBW, allowERW, _ := s.effectiveWriteCapabilities(r.Context())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":             "dbstudio-mcp",
			"version":          core.Version,
			"protocol_version": SupportedProtocolVersion,
			"allow_write":      allowDBW,
			"allow_er_write":   allowERW,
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

	reqCtx := r.Context()
	if strings.TrimSpace(r.Header.Get("X-DBStudio-Remote-Client")) == "1" {
		reqCtx = context.WithValue(reqCtx, ctxKeyRemoteClient{}, true)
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
			if respBytes, ok := s.HandleMessage(reqCtx, item); ok {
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

	respBytes, hasResp := s.HandleMessage(reqCtx, trimmed)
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
			"instructions": s.serverInstructionsForContext(ctx),
		}

	case "ping":
		result = map[string]any{}

	case "tools/list":
		result = map[string]any{
			"tools": s.listToolsForContext(ctx),
		}

	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		dec := json.NewDecoder(bytes.NewReader(req.Params))
		dec.UseNumber()
		if err := dec.Decode(&p); err != nil || strings.TrimSpace(p.Name) == "" {
			rpcErr = &JSONRPCError{Code: errCodeInvalidParams, Message: "缺少有效的 tools/call 参数"}
		} else {
			tName := strings.TrimSpace(p.Name)
			callStart := time.Now()
			res := s.callTool(ctx, tName, p.Arguments)
			s.recordMCPToolAudit(ctx, tName, p.Arguments, res, time.Since(callStart).Milliseconds())
			budget := maxMCPToolResponseBytes
			if tName == "export_er_diagram" || tName == "export_data_dictionary" || tName == "diff_er_diagrams" || tName == "visualize_sql_on_er" {
				// 矢量 SVG、离线交互式 HTML 与完整 Markdown/数据字典/视觉 Diff/SQL 叠加图允许最大 512KB；超 160KB 在 HTTP 模式下会自动切换票据下载，若仍超硬限绝不硬砍半截文件
				budget = 512 * 1024
			}
			result = enforceToolResultBudgetForTool(tName, res, budget)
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
	return s.serverInstructionsForContext(context.Background())
}

func (s *Server) serverInstructionsForContext(ctx context.Context) string {
	caps := s.resolveCapabilities(ctx)
	var sb strings.Builder
	sb.WriteString("DBStudio MCP Server（支持 47 方言，内置纯 Go SSH/SSL，绝不暴露明文密码；已启用细粒度 Scope 权限裁剪与独立操作审计）。\n")
	var granted []string
	if caps.DBRead {
		granted = append(granted, "db:read")
	}
	if caps.WorkspaceWrite {
		granted = append(granted, "workspace:write")
	}
	if caps.SchemaMigrate && caps.HasWritableConn {
		granted = append(granted, "schema:migrate")
	}
	if caps.DBWrite && caps.HasWritableConn {
		granted = append(granted, "db:write")
	}
	if caps.OpsBackup && caps.HasUnmaskedReadableConn {
		granted = append(granted, "ops:backup")
	}
	if caps.OpsSync && caps.HasWritableConn {
		granted = append(granted, "ops:sync")
	}
	if caps.DBAControl && caps.HasReadableConn {
		granted = append(granted, "dba:control")
	}
	if caps.AdminConnections {
		granted = append(granted, "admin:connections")
	}
	sb.WriteString("【有效 Scope】" + strings.Join(granted, ", "))
	if !caps.AllowDestructive {
		sb.WriteString("（破坏性总锁 allow_destructive=false 已生效，DROP/TRUNCATE/删列/数据删除将被硬件拦截）")
	}
	sb.WriteString("。\n")
	if caps.WorkspaceWrite {
		sb.WriteString("【ER 2.0 建模】本地画布已开启写权限（不动业务库）：支持在线自省 + 跨库外部表 + 草稿表 + 字段安全语义徽标 + 一等场景用例(含 steps[] 分步故事板) + 零碰撞布局；支持导出 SVG/PNG/离线交互式 HTML/Markdown。\n")
	}
	sb.WriteString("【推荐起手】先调 list_connections / list_er_diagrams；多表自省优先 describe_table(mode=\"compact\")；查阅方言规则读 dbstudio://dialects。")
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
			Description: "列出 DBStudio 内置的全部数据库方言标识、分组及默认端口（也可读取 dbstudio://dialects/<dialect> 获取单方言核心差异与高频踩坑）",
			MimeType:    "application/json",
		},
		{
			URI:         "dbstudio://er-diagrams",
			Name:        "已保存 ER 关系图清单",
			Description: "列出当前可见的全部数据库与设计态草稿 ER 图摘要",
			MimeType:    "application/json",
		},
		{
			URI:         "dbstudio://er-column-templates",
			Name:        "全局字段域与标准列组模板",
			Description: "列出内置 5 套只读标准列组（雪花主键、审计四件套、软删除乐观锁、多租户归属、国密三件套）及团队自定义标准字段域规范",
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

	case strings.HasPrefix(uri, "dbstudio://dialects/"):
		rawID := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(uri, "dbstudio://dialects/")))
		did := core.DialectId(rawID)
		if !did.IsValid() {
			return nil, fmt.Errorf("未知数据库方言标识 %q（可先读取 dbstudio://dialects 查看全部 47 种支持方言）", rawID)
		}
		prof := dialect.SummarizeDialectProfile(did)
		b, _ := json.MarshalIndent(prof, "", "  ")
		return []ResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}}, nil

	case uri == "dbstudio://er-column-templates":
		var items []storage.ERColumnTemplate
		var err error
		if s.store != nil {
			items, err = s.store.ListERColumnTemplates(ctx, s.accessContext(ctx))
			if err != nil {
				return nil, err
			}
		} else {
			items = storage.BuiltinERColumnTemplates()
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

func convertDBAPlanNode(n dba.PlanNode) schemaops.SQLPlanNode {
	out := schemaops.SQLPlanNode{
		ID:            n.ID,
		Operation:     n.Operation,
		Relation:      n.Relation,
		IndexName:     n.IndexName,
		Cost:          n.Cost,
		CostPct:       n.CostPct,
		ActualTimeMs:  n.ActualTimeMs,
		TimePct:       n.TimePct,
		EstimatedRows: n.EstimatedRows,
		ActualRows:    n.ActualRows,
		Filter:        n.Filter,
		Extra:         n.Extra,
		RiskLevel:     n.RiskLevel,
		Children:      make([]schemaops.SQLPlanNode, len(n.Children)),
	}
	for i, ch := range n.Children {
		out.Children[i] = convertDBAPlanNode(ch)
	}
	return out
}

func adaptDBAExplainer(d *dba.Service) schemaops.SQLExplainFunc {
	if d == nil {
		return nil
	}
	return func(ctx context.Context, connID, database, sqlText string, analyze bool, timeoutMs int) (*schemaops.SQLPlanNode, string, []string, error) {
		rep, err := d.Explain(ctx, dba.ExplainRequest{
			ConnID:    connID,
			Database:  database,
			SQL:       sqlText,
			Analyze:   analyze,
			TimeoutMs: timeoutMs,
		})
		if err != nil {
			return nil, "", nil, err
		}
		root := convertDBAPlanNode(rep.Root)
		return &root, rep.Dialect, rep.Warnings, nil
	}
}
