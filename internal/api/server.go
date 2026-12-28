package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"strings"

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
	cfg       ServerConfig
	store     *storage.Store
	drivers   *driver.Registry
	sessions  *session.Manager
	catalog   *catalog.Service
	completer *query.Completer
	runner    *query.Runner
	editor    *query.Editor
	schemaOps *schemaops.Service
	jobs      *job.Manager
	pipeline  *pipeline.Service
	compare   *compare.Service
	dba       *dba.Service
	ai        *ai.Service
	routines  *routine.Service
	debugger  *debugger.Service
	auth      *auth.Service
	mcpSrv    *mcp.Server
	wsHub     *wsBroadcastHub
	mux       *http.ServeMux
	humaAPI   huma.API
	handler   http.Handler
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
		if pipeSvc == nil && jobMgr != nil {
			pipeSvc = pipeline.NewService(cfg.Sessions, catSvc, jobMgr, dataDir)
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
	var mcpSrv *mcp.Server
	if cfg.EnableMCPHTTP && cfg.Sessions != nil {
		mcpSrv = mcp.NewServer(cfg.Store, cfg.Sessions, catSvc, dbaSvc, routineSvc, mcp.Options{
			AllowWrite:      cfg.MCPAllowWrite,
			DisableERWrite:  cfg.MCPDisableERWrite,
			AllowLocalPaths: cfg.AllowLocalPaths,
			Drivers:         cfg.Drivers,
			SchemaOps:       opsSvc,
			EnforceMultiUser: func(ctx context.Context) bool {
				return authSvc != nil && authSvc.IsEnabled(ctx)
			},
			OnERChanged: func(ev mcp.ERChangeEvent) {
				wsHub.broadcastERChanged(ERUpdatedWSEvent{
					Action:      ev.Action,
					DiagramID:   ev.DiagramID,
					Name:        ev.Name,
					ConnID:      ev.ConnID,
					OwnerUserID: ev.OwnerUserID,
					UpdatedAtMs: ev.UpdatedAtMs,
				})
			},
		})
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
		mcpSrv:    mcpSrv,
		wsHub:     wsHub,
		mux:       mux,
		humaAPI:   humaAPI,
	}

	s.registerSystemRoutes()
	s.registerAuthRoutes()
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
	if mcpSrv != nil {
		mux.Handle("/mcp", mcpSrv)
	}
	s.registerStaticFallback()

	s.handler = wrapBasePath(cfg.BasePath, s.withAuth(mux))
	return s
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
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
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
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
			http.NotFound(w, r)
			return
		}
		cleaned := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleaned == "" || cleaned == "." || cleaned == "index.html" {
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
		// 对 /assets/* 或明确带静态文件扩展名的未命中请求直接返回 404，
		// 绝不回退返回 index.html（避免浏览器报隐晦的 MIME type text/html 错误掩盖真实路径问题）。
		if isStaticAssetPath(cleaned) {
			http.NotFound(w, r)
			return
		}
		// 其余无扩展名 SPA 前端路由回退至 index.html（同样注入反代子路径基址）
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
		".json", ".xml", ".txt", ".pdf", ".zip":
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
