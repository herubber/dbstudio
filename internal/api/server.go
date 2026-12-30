package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/debugger"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/mcp"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
	"github.com/herubber/dbstudio/internal/webembed"
)

// ServerConfig 服务端运行配置与依赖注入
type ServerConfig struct {
	BasePath          string             // 反代虚拟前缀（归一化为 "" 或 "/prefix"）
	WebFS             fs.FS              // 可选：显式注入静态前端文件系统（为空则自动解析 webembed）
	Store             *storage.Store     // 本地加密配置仓库
	Drivers           *driver.Registry   // 数据库驱动注册表
	Sessions          *session.Manager   // 应用侧会话管理器
	Catalog           *catalog.Service   // 可选：为空且 Sessions 非空时自动构造
	Completer         *query.Completer   // 可选：为空且 Sessions 非空时自动构造
	Runner            *query.Runner      // 可选：为空且 Sessions 非空时自动构造
	Editor            *query.Editor      // 可选：为空且 Sessions 非空时自动构造
	SchemaOps         *schemaops.Service // 可选：为空且 Sessions 非空时自动构造
	Jobs              *job.Manager       // 可选：统一后台任务中心
	Pipeline          *pipeline.Service  // 可选：7 合 1 数据搬运引擎
	Compare           *compare.Service   // 可选：双向结构与数据比对引擎
	DBA               *dba.Service       // 可选：深度 DBA 运维与定期任务调度服务
	AI                *ai.Service        // 可选：多供应商 AI 网关与智能体服务
	Routines          *routine.Service   // 可选：存储过程/函数编写、编译诊断与参数试跑引擎
	Debugger          *debugger.Service  // 可选：双连接存储过程断点调试器服务
	Auth              *auth.Service      // 可选：统一认证与多账号服务（为空时按本地设置自动初始化）
	EnableMCPHTTP     bool               // 是否在 /mcp 挂载 Streamable HTTP MCP 端点
	MCPAllowWrite     bool               // /mcp 端点是否显式允许数据库写工具（默认只读）
	MCPDisableERWrite bool               // /mcp 端点是否显式禁用 ER 图本地画布写工具（默认 false 即允许）
	MaxUploadMB       int64              // 单次上传大小上限（MB，<=0 默认 512；显式 -1 表示无大小限制仅按磁盘水位保护）
	MinFreeDiskMB     int64              // 上传前最低磁盘剩余安全线（MB，<=0 默认 200）
	AllowLocalPaths   bool               // 是否允许普通成员使用服务端本地 SQLite/PEM 文件路径（默认 false）
}

// Server 极薄传输层容器，统一承载 OpenAPI HTTP 控制面、WS 流通道与内嵌前端托管
type Server struct {
	cfg            ServerConfig
	store          *storage.Store
	drivers        *driver.Registry
	sessions       *session.Manager
	catalog        *catalog.Service
	completer      *query.Completer
	runner         *query.Runner
	editor         *query.Editor
	schemaOps      *schemaops.Service
	jobs           *job.Manager
	pipeline       *pipeline.Service
	compare        *compare.Service
	dba            *dba.Service
	ai             *ai.Service
	routines       *routine.Service
	debugger       *debugger.Service
	auth           *auth.Service
	mcpSrv         *mcp.Server
	mcpHTTPEnabled atomic.Bool
	wsHub          *wsBroadcastHub
	mux            *http.ServeMux
	humaAPI        huma.API
	handler        http.Handler
}

// NormalizeBasePath 将反代前缀归一化："/dbstudio/" / "dbstudio" -> "/dbstudio"；空 / "." / "/" -> ""
func NormalizeBasePath(raw string) string {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" || trimmed == "." {
		return ""
	}
	return "/" + trimmed
}

// NewServer 构造并初始化路由、OpenAPI 3.1 文档与静态前端回退
func NewServer(cfg ServerConfig) *Server {
	cfg.BasePath = NormalizeBasePath(cfg.BasePath)
	mux := http.NewServeMux()

	humaCfg := huma.DefaultConfig("DBStudio API", core.Version)
	humaCfg.Info.Description = "DBStudio 控制面 OpenAPI 3.1 契约（前后端唯一类型源）"
	humaCfg.OpenAPIPath = "/api/openapi"
	humaCfg.DocsPath = "/api/docs"
	humaCfg.SchemasPath = "/api/schemas"
	// 禁用 Huma 自动注入 $schema 字段的默认 Hook：
	// 1) 保持 API 响应 JSON 精简无冗余字段；
	// 2) 避免与数据库领域字段 Schema (表所属模式) 发生反射命名冲突。
	humaCfg.CreateHooks = nil
	humaCfg.Transformers = nil

	humaAPI := humago.New(mux, humaCfg)
	catSvc := cfg.Catalog
	compSvc := cfg.Completer
	runSvc := cfg.Runner
	editSvc := cfg.Editor
	opsSvc := cfg.SchemaOps
	jobMgr := cfg.Jobs
	pipeSvc := cfg.Pipeline
	cmpSvc := cfg.Compare
	dbaSvc := cfg.DBA
	aiSvc := cfg.AI
	routineSvc := cfg.Routines
	dbgSvc := cfg.Debugger
	dataDir := ""
	if cfg.Store != nil {
		dataDir = cfg.Store.DataDir()
		driver.SetProtectedDataDir(dataDir)
		_ = dialect.LoadExternalKnowledgeDir(filepath.Join(dataDir, "knowledge"))
	}
	if jobMgr == nil && cfg.Sessions != nil {
		jobMgr = job.NewManager(dataDir)
	}
	if cfg.Sessions != nil {
		if catSvc == nil {
			catSvc = catalog.NewService(cfg.Sessions)
		}
		if compSvc == nil {
			compSvc = query.NewCompleter(cfg.Sessions, catSvc)
		}
		if runSvc == nil {
			runSvc = query.NewRunner(cfg.Sessions, compSvc)
		}
		if editSvc == nil {
			editSvc = query.NewEditor(cfg.Sessions, catSvc)
		}
		if opsSvc == nil {
			opsSvc = schemaops.NewService(cfg.Sessions, catSvc, compSvc)
		}
		if cfg.Store != nil {
			opsSvc.SetStore(cfg.Store)
		}
		if cfg.Drivers != nil {
			opsSvc.SetDrivers(cfg.Drivers)
		}
		if pipeSvc == nil && jobMgr != nil {
			pipeSvc = pipeline.NewService(cfg.Sessions, catSvc, jobMgr, dataDir)
		}
		if pipeSvc != nil {
			if cfg.Store != nil {
				pipeSvc.SetStore(cfg.Store)
			}
			minFree := cfg.MinFreeDiskMB
			if minFree < 512 {
				minFree = 512
			}
			pipeSvc.SetMinFreeDiskMB(minFree)
		}
		if cmpSvc == nil {
			cmpSvc = compare.NewService(cfg.Sessions, catSvc, jobMgr)
			if pipeSvc != nil {
				cmpSvc.SetPipeline(pipeSvc)
			}
			if cfg.Store != nil {
				cmpSvc.SetStore(cfg.Store)
			}
		}
		if dbaSvc == nil {
			dbaSvc = dba.NewService(cfg.Store, cfg.Sessions, jobMgr, pipeSvc, dataDir)
			if cmpSvc != nil {
				dbaSvc.SetCompare(cmpSvc)
			}
		}
		if opsSvc != nil && dbaSvc != nil {
			opsSvc.SetSQLExplainer(adaptDBAExplainer(dbaSvc))
		}
		if aiSvc == nil {
			aiSvc = ai.NewService(cfg.Store, cfg.Sessions, catSvc, dbaSvc)
		}
		if routineSvc == nil {
			routineSvc = routine.NewService(cfg.Sessions, catSvc, compSvc)
		}
		if dbgSvc == nil {
			dbgSvc = debugger.NewService(cfg.Sessions)
		}
	}

	wsHub := newWSBroadcastHub()
	if cfg.Store != nil {
		wsHub.connOwnerLookup = func(connID string) (bool, string) {
			prof, err := cfg.Store.GetConnection(context.Background(), connID)
			if err != nil {
				return false, ""
			}
			return prof.Visibility == "private", prof.OwnerUserID
		}
	}
	if jobMgr != nil {
		jobMgr.Subscribe(func(rec job.Record) {
			wsHub.broadcastJob(rec)
		})
	}
	if dbgSvc != nil {
		dbgSvc.Subscribe(debugger.EventSink{
			OnState: func(st debugger.DebugState) {
				wsHub.broadcast("debug.state", st)
			},
			OnOutput: func(ev debugger.DebugOutputEvent) {
				wsHub.broadcast("debug.output", ev)
			},
		})
	}

	authSvc := cfg.Auth
	if authSvc == nil {
		if autoAuth, err := auth.NewService(cfg.Store, auth.Config{}); err == nil {
			authSvc = autoAuth
		}
	}
	if aiSvc != nil {
		if opsSvc != nil {
			aiSvc.SetSchemaOps(opsSvc)
		}
		aiSvc.SetAccessAndHooks(
			func(ctx context.Context) bool {
				return authSvc != nil && authSvc.IsEnabled(ctx)
			},
			func(action, diagramID, name, connID, ownerUserID string, updatedAtMs int64) {
				wsHub.broadcastERChanged(ERUpdatedWSEvent{
					Action:      action,
					DiagramID:   diagramID,
					Name:        name,
					ConnID:      connID,
					OwnerUserID: ownerUserID,
					UpdatedAtMs: updatedAtMs,
				})
			},
		)
	}
	s := &Server{
		cfg:       cfg,
		store:     cfg.Store,
		drivers:   cfg.Drivers,
		sessions:  cfg.Sessions,
		catalog:   catSvc,
		completer: compSvc,
		runner:    runSvc,
		editor:    editSvc,
		schemaOps: opsSvc,
		jobs:      jobMgr,
		pipeline:  pipeSvc,
		compare:   cmpSvc,
		dba:       dbaSvc,
		ai:        aiSvc,
		routines:  routineSvc,
		debugger:  dbgSvc,
		auth:      authSvc,
		wsHub:     wsHub,
		mux:       mux,
		humaAPI:   humaAPI,
	}

	if cfg.Sessions != nil {
		s.mcpSrv = mcp.NewServer(cfg.Store, cfg.Sessions, catSvc, dbaSvc, routineSvc, mcp.Options{
			AllowWrite:      cfg.MCPAllowWrite,
			DisableERWrite:  cfg.MCPDisableERWrite,
			AllowLocalPaths: cfg.AllowLocalPaths,
			Drivers:         cfg.Drivers,
			Jobs:            jobMgr,
			Pipeline:        pipeSvc,
			SchemaOps:       opsSvc,
			Compare:         cmpSvc,
			EnforceMultiUser: func(ctx context.Context) bool {
				return authSvc != nil && authSvc.IsEnabled(ctx)
			},
			DynamicAllowWrite: func(ctx context.Context) bool {
				return s.isMCPAllowWrite(ctx)
			},
			DynamicAllowERWrite: func(ctx context.Context) bool {
				return s.isMCPAllowERWrite(ctx)
			},
			DataDir: func() string {
				if cfg.Store != nil {
					return cfg.Store.DataDir()
				}
				return ""
			}(),
			ResolvePublicBaseURL: func(ctx context.Context) string {
				opts := s.resolvePublicGuideOptions(httpRequestFromContext(ctx))
				return strings.TrimSuffix(opts.MCPEndpointURL, "/mcp")
			},
			OnERChanged: func(ev mcp.ERChangeEvent) {
				wsHub.broadcastERChanged(ERUpdatedWSEvent{
					Action:      ev.Action,
					Scope:       ev.Scope,
					DiagramID:   ev.DiagramID,
					Name:        ev.Name,
					ConnID:      ev.ConnID,
					OwnerUserID: ev.OwnerUserID,
					UpdatedAtMs: ev.UpdatedAtMs,
				})
			},
		})
	}

	s.refreshMCPHTTPEnabled(context.Background())

	s.registerSystemRoutes()
	s.registerAuthRoutes()
	s.registerMCPGrantRoutes()
	s.registerDialectRoutes()
	s.registerConnectionRoutes()
	s.registerSessionRoutes()
	s.registerCatalogRoutes()
	s.registerQueryRoutes()
	s.registerRoutineRoutes()
	s.registerDebugRoutes()
	s.registerSchemaOpsRoutes()
	s.registerHistoryRoutes()
	s.registerPipelineRoutes()
	s.registerCompareRoutes()
	s.registerDBARoutes()
	s.registerAIRoutes()
	mux.HandleFunc("GET /ws/v1", s.handleWS)
	mux.HandleFunc("/mcp", s.handleMCPHTTP)
	mux.HandleFunc("GET /mcp/downloads/{ticket}", s.handleMCPDownloadHTTP)
	mux.HandleFunc("HEAD /mcp/downloads/{ticket}", s.handleMCPDownloadHTTP)
	s.registerPublicMCPDiscoveryRoutes()
	s.registerStaticFallback()

	s.handler = wrapBasePath(cfg.BasePath, s.withAuth(mux))
	return s
}

const (
	settingMCPHTTPEnabled = "mcp.http_enabled.v1"
	settingMCPAllowWrite  = "mcp.allow_write.v1"
	settingMCPAllowER     = "mcp.allow_er_write.v1"
)

func (s *Server) refreshMCPHTTPEnabled(ctx context.Context) {
	if s.mcpSrv == nil {
		s.mcpHTTPEnabled.Store(false)
		return
	}
	enabled := s.cfg.EnableMCPHTTP
	if s.store != nil {
		if raw, ok, err := s.store.GetSetting(ctx, settingMCPHTTPEnabled); err == nil && ok && raw != "" {
			enabled = strings.EqualFold(strings.TrimSpace(raw), "true") || strings.TrimSpace(raw) == "1"
		}
	}
	s.mcpHTTPEnabled.Store(enabled)
}

func (s *Server) setMCPHTTPEnabledCache(enabled bool) {
	if s.mcpSrv == nil {
		s.mcpHTTPEnabled.Store(false)
		return
	}
	s.mcpHTTPEnabled.Store(enabled)
}

// isMCPHTTPEnabled 走内存原子变量读取，确保 /mcphow、/SKILL.md 与 /mcp 关闭态拦截 100% 零 SQLite I/O
func (s *Server) isMCPHTTPEnabled(_ context.Context) bool {
	return s.mcpSrv != nil && s.mcpHTTPEnabled.Load()
}

func (s *Server) isMCPAllowWrite(ctx context.Context) bool {
	if s.store != nil {
		if raw, ok, err := s.store.GetSetting(ctx, settingMCPAllowWrite); err == nil && ok && raw != "" {
			return strings.EqualFold(strings.TrimSpace(raw), "true") || strings.TrimSpace(raw) == "1"
		}
	}
	return s.cfg.MCPAllowWrite
}

func (s *Server) isMCPAllowERWrite(ctx context.Context) bool {
	if s.isMCPAllowWrite(ctx) {
		return true
	}
	if s.store != nil {
		if raw, ok, err := s.store.GetSetting(ctx, settingMCPAllowER); err == nil && ok && raw != "" {
			return strings.EqualFold(strings.TrimSpace(raw), "true") || strings.TrimSpace(raw) == "1"
		}
	}
	return !s.cfg.MCPDisableERWrite
}

func (s *Server) handleMCPHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.isMCPHTTPEnabled(r.Context()) || s.mcpSrv == nil {
		http.NotFound(w, r)
		return
	}
	s.mcpSrv.ServeHTTP(w, r)
}

func (s *Server) handleMCPDownloadHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.isMCPHTTPEnabled(r.Context()) || s.mcpSrv == nil {
		http.NotFound(w, r)
		return
	}
	s.mcpSrv.ServeDownloadHTTP(w, r, r.PathValue("ticket"))
}

// Handler 返回可直接交给 http.Server 的最终处理器
func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) maxUploadMB() int64 {
	if s.cfg.MaxUploadMB < 0 {
		return 0
	}
	if s.cfg.MaxUploadMB == 0 {
		return 512
	}
	return s.cfg.MaxUploadMB
}

func (s *Server) minFreeDiskMB() int64 {
	if s.cfg.MinFreeDiskMB <= 0 {
		return 200
	}
	return s.cfg.MinFreeDiskMB
}

// DBAService 返回内部 DBA 运维与定期任务调度服务（供 serve 启动后台 Cron 调度协程）
func (s *Server) DBAService() *dba.Service {
	return s.dba
}

// DebuggerService 返回内部存储过程调试器服务（供 serve 启动空闲回收与优雅关闭）
func (s *Server) DebuggerService() *debugger.Service {
	return s.debugger
}

// OpenAPIJSON 导出格式化后的 OpenAPI 3.1 JSON 契约字节流
func (s *Server) OpenAPIJSON() ([]byte, error) {
	return json.MarshalIndent(s.humaAPI.OpenAPI(), "", "  ")
}

func (s *Server) registerStaticFallback() {
	webFS := s.cfg.WebFS
	if webFS == nil {
		if resolved, ok := webembed.ResolveFS(); ok {
			webFS = resolved
		}
	}
	if webFS == nil {
		s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") || strings.HasPrefix(r.URL.Path, "/.well-known/") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("DBStudio Web 前端尚未构建：请执行 make build 或 pnpm --dir web dev"))
		})
		return
	}

	fileServer := http.FileServerFS(webFS)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") || strings.HasPrefix(r.URL.Path, "/.well-known/") {
			http.NotFound(w, r)
			return
		}
		cleaned := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleaned == "" || cleaned == "." || cleaned == "index.html" {
			s.attachIndexDiscoveryLinks(w, r)
			serveIndexHTML(w, r, webFS, s.cfg.BasePath)
			return
		}
		if f, err := webFS.Open(cleaned); err == nil {
			info, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !info.IsDir() {
				if strings.HasPrefix(cleaned, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// 对 /assets/* 或明确带静态文件扩展名（含 .md）的未命中请求直接返回 404，
		// 绝不回退返回 index.html（防止把 HTML 污染写进 curl 下载的 .md 文件或掩盖真实路径问题）。
		if isStaticAssetPath(cleaned) {
			http.NotFound(w, r)
			return
		}
		// 其余无扩展名 SPA 前端路由回退至 index.html（同样注入反代子路径基址）
		s.attachIndexDiscoveryLinks(w, r)
		serveIndexHTML(w, r, webFS, s.cfg.BasePath)
	})
}

func isStaticAssetPath(cleaned string) bool {
	if strings.HasPrefix(cleaned, "assets/") {
		return true
	}
	ext := strings.ToLower(path.Ext(cleaned))
	switch ext {
	case ".js", ".mjs", ".cjs", ".css", ".map", ".wasm",
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".avif",
		".woff", ".woff2", ".ttf", ".eot", ".otf",
		".json", ".xml", ".txt", ".md", ".pdf", ".zip":
		return true
	}
	return false
}

// serveIndexHTML 输出 index.html，并在配置了 --base-path 或反代透传 X-Forwarded-Prefix 时动态注入
// <base href="/prefix/" /> 与 window.__DBSTUDIO_BASE__，确保浏览器即使访问无末尾斜杠的 /dbstudio
// 也能正确解析相对路径 ./assets/*.js、API 与 WebSocket 地址，避免 404。
func serveIndexHTML(w http.ResponseWriter, r *http.Request, webFS fs.FS, cfgBase string) {
	indexBytes, err := fs.ReadFile(webFS, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if base := resolveEffectiveBasePath(cfgBase, r); base != "" {
		baseJSON, _ := json.Marshal(base)
		inject := `<base href="` + base + `/" /><script>window.__DBSTUDIO_BASE__=` + string(baseJSON) + `;</script>`
		html := string(indexBytes)
		if idx := strings.Index(strings.ToLower(html), "<head>"); idx >= 0 {
			pos := idx + len("<head>")
			html = html[:pos] + "\n    " + inject + html[pos:]
			indexBytes = []byte(html)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(indexBytes)
}

// resolveEffectiveBasePath 优先取服务端显式配置的 BasePath，其次自动识别反代透传的 X-Forwarded-Prefix
func resolveEffectiveBasePath(cfgBase string, r *http.Request) string {
	if cfgBase != "" {
		return cfgBase
	}
	if r == nil {
		return ""
	}
	for _, hdr := range []string{"X-Forwarded-Prefix", "X-Script-Name", "X-Proxy-Prefix"} {
		if raw := strings.TrimSpace(r.Header.Get(hdr)); raw != "" {
			// 多层反代可能用逗号拼接，取最外层首个前缀并做字符安全过滤
			if comma := strings.IndexByte(raw, ','); comma >= 0 {
				raw = raw[:comma]
			}
			norm := NormalizeBasePath(raw)
			if isSafeBasePath(norm) {
				return norm
			}
		}
	}
	return ""
}

func isSafeBasePath(p string) bool {
	if p == "" || !strings.HasPrefix(p, "/") {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// wrapBasePath 同时兼容「网关保留前缀转发」和「网关剥离前缀转发」两种反代配置
func wrapBasePath(basePath string, inner http.Handler) http.Handler {
	if basePath == "" {
		return inner
	}
	prefixWithSlash := basePath + "/"
	stripped := http.StripPrefix(basePath, inner)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == basePath {
			http.Redirect(w, r, prefixWithSlash, http.StatusPermanentRedirect)
			return
		}
		if strings.HasPrefix(r.URL.Path, prefixWithSlash) {
			stripped.ServeHTTP(w, r)
			return
		}
		inner.ServeHTTP(w, r)
	})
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
