package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/herubber/dbstudio/internal/api"
	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/config"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/mcp"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func main() {
	initLogger()

	// 无参数时默认进入 serve 模式，方便双击或直接运行单二进制；顶层 -h/--help/-v/--version 优先命中
	subcmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && len(args[0]) > 0 {
		switch args[0] {
		case "-h", "--help", "help":
			subcmd = "help"
			args = args[1:]
		case "-v", "--version", "version":
			subcmd = "version"
			args = args[1:]
		default:
			if args[0][0] != '-' {
				subcmd = args[0]
				args = args[1:]
			}
		}
	}

	var exitCode int
	switch subcmd {
	case "serve":
		exitCode = runServe(args)
	case "openapi":
		exitCode = runOpenAPI(args)
	case "tui":
		fmt.Fprintln(os.Stderr, "DBStudio TUI 模式将在 Phase 10 接入，当前请使用 `dbstudio serve` 启动 Web 工作台。")
		exitCode = 0
	case "task-trigger":
		exitCode = runTaskTrigger(args)
	case "sync":
		exitCode = runSync(args)
	case "mcp":
		exitCode = runMCP(args)
	case "version", "--version", "-v":
		info := core.GetBuildInfo()
		fmt.Printf("%s %s (%s, %s, %s/%s, %s)\n",
			info.Name, info.Version, info.Commit, info.BuildTime, info.OS, info.Arch, info.GoVersion)
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n\n", subcmd)
		printUsage()
		exitCode = 2
	}
	os.Exit(exitCode)
}

func initLogger() {
	level := slog.LevelInfo
	if os.Getenv("DBSTUDIO_LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	envFile := fs.String("env-file", "", "可选：指定 .env 文件路径（支持逗号分隔多个，如 .env,.env.secret；留空自动加载当前/程序/配置目录的 .env 与 .env.secret）")
	configPath := fs.String("config", "", "可选：YAML 配置文件路径（优先级：CLI 参数 > OS 环境变量 > .env.secret > .env > YAML 配置 > 默认值）")
	addr := fs.String("addr", "", "HTTP 监听地址（默认 127.0.0.1:8520）")
	basePath := fs.String("base-path", "", "反向代理虚拟路径前缀（如 /dbstudio）")
	dataDir := fs.String("data-dir", "", "本地加密配置库数据目录")
	trustedProxies := fs.String("trusted-proxies", "", "可信反向代理网段/IP（逗号分隔，默认 127.0.0.1/8,::1/128）")
	adminUsername := fs.String("admin-username", "", "内置默认管理员用户名（默认 admin）")
	authPassword := fs.String("auth-password", "", "可选：启用内置管理员密码（高优先级锁定）")
	authPasswordHash := fs.String("auth-password-hash", "", "可选：预生成的 scrypt 管理员密码哈希")
	authSessionTTL := fs.String("auth-session-ttl", "", "登录会话有效期（如 24h、7d、30d）")
	maxUploadMB := fs.Int64("max-upload-mb", -999, "单次上传文件上限 MB（默认 512；设为 0 表示仅按磁盘安全水位保护）")
	minFreeDiskMB := fs.Int64("min-free-disk-mb", -999, "允许上传与受管备份的最低剩余磁盘空间安全线 MB（上传默认 200，备份最低 512）")
	enableMCPHTTP := fs.Bool("enable-mcp-http", false, "可选：在 /mcp 挂载 Streamable HTTP MCP 端点（同步开放免登录自发现 /mcphow、/llms.txt 与 /SKILL.md）")
	mcpAllowWrite := fs.Bool("mcp-allow-write", false, "可选：允许 HTTP MCP 端点执行数据库写与运维工具（建连/建库/写 SQL/沙盒/受管备份恢复/传输/比对同步，默认只读）")
	mcpAllowERWrite := fs.Bool("mcp-allow-er-write", true, "可选：允许 HTTP MCP 端点创建/修改/删除 ER 图本地画布（默认开启，传 --mcp-allow-er-write=false 关闭）")
	_ = fs.Parse(args)

	// 追踪用户是否显式传了 CLI Flag（以支持严格分层覆盖：CLI > OS Env > .env.secret > .env > YAML > Default）
	setFlags := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	// 在读取任何 DBSTUDIO_* 环境变量与 YAML 配置前，先加载 .env / .env.secret（不覆盖宿主已有环境变量）
	explicitEnvFile := pickStr(setFlags["env-file"], *envFile, os.Getenv("DBSTUDIO_ENV_FILE"), "", "")
	initialCfgHint := pickStr(setFlags["config"], *configPath, os.Getenv("DBSTUDIO_CONFIG"), "", "")
	envRes, err := config.LoadEnvFiles(config.EnvLoadOptions{
		ExplicitFiles: explicitEnvFile,
		ConfigPath:    initialCfgHint,
	})
	if err != nil {
		slog.Error("加载环境变量文件失败", "error", err)
		return 2
	}
	// 允许在 .env 中通过 DBSTUDIO_LOG_LEVEL 调整日志级别
	initLogger()
	if len(envRes.LoadedFiles) > 0 {
		slog.Info("已加载环境变量文件", "files", strings.Join(envRes.LoadedFiles, ","), "applied_keys", envRes.AppliedKeys)
	}

	effConfigPath := pickStr(setFlags["config"], *configPath, os.Getenv("DBSTUDIO_CONFIG"), "", "")
	fileCfg, err := config.Load(effConfigPath)
	if err != nil {
		slog.Error("加载配置文件失败", "error", err)
		return 2
	}

	effAddr := pickStr(setFlags["addr"], *addr, os.Getenv("DBSTUDIO_ADDR"), fileCfg.Server.Addr, "127.0.0.1:8520")
	effBasePath := pickStr(setFlags["base-path"], *basePath, os.Getenv("DBSTUDIO_BASE_PATH"), fileCfg.Server.BasePath, "")
	effDataDir := pickStr(setFlags["data-dir"], *dataDir, os.Getenv("DBSTUDIO_DATA_DIR"), fileCfg.Server.DataDir, storage.DefaultDataDir())
	effAdminUser := pickStr(setFlags["admin-username"], *adminUsername, os.Getenv("DBSTUDIO_ADMIN_USERNAME"), fileCfg.Auth.AdminUsername, "admin")
	effAuthPwd := pickStr(setFlags["auth-password"], *authPassword, os.Getenv("DBSTUDIO_AUTH_PASSWORD"), fileCfg.Auth.Password, "")
	effAuthHash := pickStr(setFlags["auth-password-hash"], *authPasswordHash, os.Getenv("DBSTUDIO_AUTH_PASSWORD_HASH"), fileCfg.Auth.PasswordHash, "")
	effAuthTTL := pickStr(setFlags["auth-session-ttl"], *authSessionTTL, os.Getenv("DBSTUDIO_AUTH_SESSION_TTL"), fileCfg.Auth.SessionTTL, "7d")

	effTrusted := fileCfg.Server.TrustedProxies
	if rawProxy := pickStr(setFlags["trusted-proxies"], *trustedProxies, os.Getenv("DBSTUDIO_TRUSTED_PROXIES"), "", ""); rawProxy != "" {
		effTrusted = splitCSV(rawProxy)
	}

	effMaxUpload := fileCfg.Upload.MaxUploadMB
	if envV := strings.TrimSpace(os.Getenv("DBSTUDIO_MAX_UPLOAD_MB")); envV != "" {
		if parsed, pErr := strconv.ParseInt(envV, 10, 64); pErr == nil && parsed >= 0 {
			effMaxUpload = parsed
		}
	}
	if setFlags["max-upload-mb"] && *maxUploadMB >= 0 {
		effMaxUpload = *maxUploadMB
	}
	// ServerConfig 中 <=0 默认 512，显式 -1 表示无大小限制
	cfgMaxUpload := effMaxUpload
	if effMaxUpload == 0 {
		cfgMaxUpload = -1
	}

	effMinFreeDisk := fileCfg.Upload.MinFreeDiskMB
	if envV := strings.TrimSpace(os.Getenv("DBSTUDIO_MIN_FREE_DISK_MB")); envV != "" {
		if parsed, pErr := strconv.ParseInt(envV, 10, 64); pErr == nil && parsed > 0 {
			effMinFreeDisk = parsed
		}
	}
	if setFlags["min-free-disk-mb"] && *minFreeDiskMB > 0 {
		effMinFreeDisk = *minFreeDiskMB
	}

	effMCPHTTP := fileCfg.MCP.HTTPEnabled || parseEnvBool("DBSTUDIO_ENABLE_MCP_HTTP") || (setFlags["enable-mcp-http"] && *enableMCPHTTP)
	effMCPWrite := fileCfg.MCP.AllowWrite || parseEnvBool("DBSTUDIO_MCP_ALLOW_WRITE") || (setFlags["mcp-allow-write"] && *mcpAllowWrite)
	effMCPERWrite := fileCfg.MCP.EffectiveAllowERWrite()
	if envV, ok := parseEnvBoolOptional("DBSTUDIO_MCP_ALLOW_ER_WRITE"); ok {
		effMCPERWrite = envV
	}
	if setFlags["mcp-allow-er-write"] {
		effMCPERWrite = *mcpAllowERWrite
	}
	if effMCPWrite {
		effMCPERWrite = true
	}

	store, err := storage.Open(effDataDir, nil)
	if err != nil {
		slog.Error("初始化本地配置库失败", "error", err)
		return 1
	}
	defer func() { _ = store.Close() }()

	ttlDur, err := parseFriendlyDuration(effAuthTTL)
	if err != nil {
		slog.Error("解析会话有效期失败", "value", effAuthTTL, "error", err)
		return 2
	}
	authSvc, err := auth.NewService(store, auth.Config{
		EnvPassword:     effAuthPwd,
		EnvPasswordHash: effAuthHash,
		AdminUsername:   effAdminUser,
		SessionTTL:      ttlDur,
		TrustedProxies:  effTrusted,
		MaxFailSoft:     fileCfg.Auth.MaxFailSoft,
		MaxFailMedium:   fileCfg.Auth.MaxFailMedium,
		MaxFailHard:     fileCfg.Auth.MaxFailHard,
	})
	if err != nil {
		slog.Error("初始化统一认证服务失败", "error", err)
		return 1
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sessions.StartSweeper(ctx)

	srv := api.NewServer(api.ServerConfig{
		BasePath:          effBasePath,
		Store:             store,
		Drivers:           drivers,
		Sessions:          sessions,
		Auth:              authSvc,
		EnableMCPHTTP:     effMCPHTTP,
		MCPAllowWrite:     effMCPWrite,
		MCPDisableERWrite: !effMCPERWrite,
		MaxUploadMB:       cfgMaxUpload,
		MinFreeDiskMB:     effMinFreeDisk,
		AllowLocalPaths:   fileCfg.Auth.AllowLocalPaths,
	})
	if dbaSvc := srv.DBAService(); dbaSvc != nil {
		dbaSvc.StartScheduler(ctx)
	}
	if dbgSvc := srv.DebuggerService(); dbgSvc != nil {
		dbgSvc.StartSweeper(ctx)
	}
	httpServer := &http.Server{
		Addr:              effAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		<-ctx.Done()
		slog.Info("收到退出信号，正在优雅关闭 DBStudio 服务与全部数据库会话...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
		sessions.CloseAll(shutdownCtx)
	}()

	normalized := api.NormalizeBasePath(effBasePath)
	if normalized != "" {
		slog.Info("DBStudio 启动成功", "url", fmt.Sprintf("http://%s%s/", effAddr, normalized), "base_path", normalized, "config", effConfigPath)
	} else {
		slog.Info("DBStudio 启动成功", "url", fmt.Sprintf("http://%s/", effAddr), "config", effConfigPath)
	}

	if authSvc.IsEnabled(ctx) {
		slog.Info("已启用访问认证与防爆破保护", "mode", authSvc.Status(ctx, "").Mode, "trusted_proxies", strings.Join(effTrusted, ","), "session_ttl", ttlDur.String())
	}
	if effMCPHTTP {
		slog.Info("已挂载 Streamable HTTP MCP 端点", "path", normalized+"/mcp", "allow_write", effMCPWrite, "allow_er_write", effMCPERWrite)
	}
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("HTTP 服务异常退出", "error", err)
		return 1
	}
	return 0
}

func runOpenAPI(args []string) int {
	fs := flag.NewFlagSet("openapi", flag.ExitOnError)
	out := fs.String("out", "", "输出路径（留空则打印到 stdout）")
	_ = fs.Parse(args)

	srv := api.NewServer(api.ServerConfig{})
	spec, err := srv.OpenAPIJSON()
	if err != nil {
		fmt.Fprintf(os.Stderr, "导出 OpenAPI 失败: %v\n", err)
		return 1
	}
	if *out == "" {
		_, _ = os.Stdout.Write(spec)
		_, _ = os.Stdout.Write([]byte("\n"))
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "创建目录失败: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*out, append(spec, '\n'), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "写入 %s 失败: %v\n", *out, err)
		return 1
	}
	slog.Info("已导出 OpenAPI 3.1 契约", "path", *out, "bytes", len(spec))
	return 0
}

func runTaskTrigger(args []string) int {
	fs := flag.NewFlagSet("task-trigger", flag.ExitOnError)
	envFile := fs.String("env-file", "", "可选：指定 .env 文件路径（支持逗号分隔多个；留空自动发现 .env 与 .env.secret）")
	dataDir := fs.String("data-dir", "", "本地加密配置库数据目录")
	taskID := fs.String("task-id", "", "要触发执行的定期任务 ID")
	listOnly := fs.Bool("list", false, "列出全部已配置的定期任务及对应 Crontab 命令")
	_ = fs.Parse(args)

	if err := loadCLIEnvFiles(*envFile); err != nil {
		fmt.Fprintf(os.Stderr, "加载环境变量文件失败: %v\n", err)
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" {
		*dataDir = storage.DefaultDataDir()
	}

	store, err := storage.Open(*dataDir, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开本地配置库失败: %v\n", err)
		return 1
	}
	defer func() { _ = store.Close() }()
	driver.SetProtectedDataDir(*dataDir)

	ctx := context.Background()
	if *listOnly || *taskID == "" {
		tasks, lErr := store.ListScheduledTasks(ctx)
		if lErr != nil {
			fmt.Fprintf(os.Stderr, "读取任务列表失败: %v\n", lErr)
			return 1
		}
		if len(tasks) == 0 {
			fmt.Println("当前未配置任何定期任务。请通过 Web 工作台「DBA 运维 → 定期任务」创建。")
			return 0
		}
		exe, _ := os.Executable()
		if exe == "" {
			exe = "dbstudio"
		}
		for _, t := range tasks {
			state := "启用"
			if !t.Enabled {
				state = "停用"
			}
			fmt.Printf("[%s] %s (%s) | Cron: %s | 状态: %s\n", t.ID, t.Name, t.Kind, t.CronExpr, state)
			fmt.Printf("  Crontab 示例: %s %s task-trigger --data-dir %q --task-id %s\n", t.CronExpr, exe, *dataDir, t.ID)
		}
		if *taskID == "" && !*listOnly {
			fmt.Fprintln(os.Stderr, "\n提示：请通过 --task-id <id> 指定要触发执行的任务。")
			return 2
		}
		return 0
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	defer sessions.CloseAll(context.Background())

	cat := catalog.NewService(sessions)
	jobMgr := job.NewManager(*dataDir)
	defer jobMgr.Shutdown()
	pipe := pipeline.NewService(sessions, cat, jobMgr, *dataDir)
	cmpSvc := compare.NewService(sessions, cat, jobMgr)
	cmpSvc.SetPipeline(pipe)
	dbaSvc := dba.NewService(store, sessions, jobMgr, pipe, *dataDir)
	dbaSvc.SetCompare(cmpSvc)

	rec, runErr := dbaSvc.TriggerTask(ctx, *taskID, "cli-crontab")
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] 任务 %s 执行失败（耗时 %dms）：%v\n", *taskID, rec.DurationMs, runErr)
		return 1
	}
	fmt.Printf("[OK] 任务 %s (%s) 执行成功，耗时 %dms：%s\n", rec.TaskID, rec.TaskName, rec.DurationMs, rec.Message)
	return 0
}

func runMCP(args []string) int {
	// 无锁子命令分流：dbstudio mcp tools / skill / install-skill / help 无需打开本地配置库，秒级响应
	if len(args) > 0 {
		switch args[0] {
		case "skill":
			return runMCPSkill(args[1:])
		case "install-skill":
			return runMCPInstallSkill(args[1:])
		case "tools":
			return runMCPTools(args[1:])
		case "help", "--help", "-h":
			printMCPUsage()
			return 0
		}
	}

	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	fs.Usage = printMCPUsage
	envFile := fs.String("env-file", "", "可选：指定 .env 文件路径（支持逗号分隔多个；留空自动发现 .env 与 .env.secret）")
	remoteURL := fs.String("remote", "", "可选：远程代理模式，将本机 stdio 透明转发至运行中的 DBStudio HTTP /mcp（如 http://127.0.0.1:8520，无需访问本地 data/ 目录）")
	tokenFlag := fs.String("token", "", "可选（配合 --remote）：直接指定 Bearer API 令牌（推荐改用 --token-env 防进程参数泄露）")
	tokenEnv := fs.String("token-env", "DBSTUDIO_API_TOKEN", "可选（配合 --remote）：从中读取 Bearer API 令牌的环境变量名（默认 DBSTUDIO_API_TOKEN）")
	remoteTimeout := fs.Duration("timeout", 120*time.Second, "可选（配合 --remote）：单次远程 MCP 请求超时时长")
	insecureTLS := fs.Bool("insecure-skip-verify", false, "可选（配合 --remote）：跳过自签名 HTTPS 证书校验")
	dataDir := fs.String("data-dir", "", "本地加密配置库数据目录")
	allowWrite := fs.Bool("allow-write", false, "显式解锁全部写与运维工具（建连/建库/结构化改表/编译试跑过程/写 SQL/回滚沙盒/ER 落库/DBA 止血/受管备份恢复/传输/比对同步/后台任务），默认只读安全模式")
	allowERWrite := fs.Bool("allow-er-write", true, "允许创建/修改/删除 ER 图本地画布（不动业务数据库；默认开启，传 --allow-er-write=false 关闭）")
	connsCSV := fs.String("connections", "", "可选：仅暴露逗号分隔的连接 ID 白名单（留空暴露全部）")
	_ = fs.Parse(args)

	if err := loadCLIEnvFiles(*envFile); err != nil {
		fmt.Fprintf(os.Stderr, "加载环境变量文件失败: %v\n", err)
		return 2
	}

	// 远程无锁透明代理模式：不触碰本地 data/ 目录，完美解决独立服务账号 0700 隔离与跨机/Docker 共享连接
	effRemote := strings.TrimSpace(*remoteURL)
	if effRemote == "" {
		effRemote = strings.TrimSpace(os.Getenv("DBSTUDIO_MCP_REMOTE"))
	}
	if effRemote != "" {
		tok := strings.TrimSpace(*tokenFlag)
		if tok == "" && strings.TrimSpace(*tokenEnv) != "" {
			tok = strings.TrimSpace(os.Getenv(strings.TrimSpace(*tokenEnv)))
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := mcp.ServeRemoteProxy(ctx, os.Stdin, os.Stdout, mcp.RemoteProxyOptions{
			RemoteURL:          effRemote,
			BearerToken:        tok,
			Timeout:            *remoteTimeout,
			InsecureSkipVerify: *insecureTLS,
		}); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(os.Stderr, "MCP 远程代理异常退出: %v\n", err)
			return 1
		}
		return 0
	}
	if strings.TrimSpace(*dataDir) == "" {
		*dataDir = storage.DefaultDataDir()
	}

	store, err := storage.Open(*dataDir, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开本地配置库失败: %v\n", err)
		return 1
	}
	defer func() { _ = store.Close() }()
	driver.SetProtectedDataDir(*dataDir)

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)
	defer sessions.CloseAll(context.Background())

	catSvc := catalog.NewService(sessions)
	compSvc := query.NewCompleter(sessions, catSvc)
	jobMgr := job.NewManager(*dataDir)
	defer jobMgr.Shutdown()
	pipeSvc := pipeline.NewService(sessions, catSvc, jobMgr, *dataDir)
	pipeSvc.SetStore(store)
	cmpSvc := compare.NewService(sessions, catSvc, jobMgr)
	cmpSvc.SetPipeline(pipeSvc)
	cmpSvc.SetStore(store)
	dbaSvc := dba.NewService(store, sessions, jobMgr, pipeSvc, *dataDir)
	dbaSvc.SetCompare(cmpSvc)
	rtSvc := routine.NewService(sessions, catSvc, compSvc)

	var allowed []string
	if strings.TrimSpace(*connsCSV) != "" {
		for _, part := range strings.Split(*connsCSV, ",") {
			if t := strings.TrimSpace(part); t != "" {
				allowed = append(allowed, t)
			}
		}
	}

	mcpSrv := mcp.NewServer(store, sessions, catSvc, dbaSvc, rtSvc, mcp.Options{
		AllowWrite:         *allowWrite,
		DisableERWrite:     !*allowERWrite,
		AllowLocalPaths:    true, // 本机 stdio 模式直接由宿主用户运行
		Drivers:            drivers,
		Jobs:               jobMgr,
		Pipeline:           pipeSvc,
		Compare:            cmpSvc,
		AllowedConnections: allowed,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := mcpSrv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "MCP stdio 服务异常退出: %v\n", err)
		return 1
	}
	return 0
}

func runMCPSkill(args []string) int {
	fs := flag.NewFlagSet("mcp skill", flag.ExitOnError)
	outPath := fs.String("out", "", "可选：将 SKILL.md 写入指定文件路径（留空则输出到 stdout）")
	_ = fs.Parse(args)
	md := mcp.SkillMarkdown()
	if strings.TrimSpace(*outPath) == "" {
		_, _ = os.Stdout.WriteString(md)
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "创建目录失败: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*outPath, []byte(md), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "写入 %s 失败: %v\n", *outPath, err)
		return 1
	}
	fmt.Printf("[OK] 已导出 DBStudio MCP SKILL.md 至 %s\n", *outPath)
	return 0
}

func runMCPInstallSkill(args []string) int {
	fs := flag.NewFlagSet("mcp install-skill", flag.ExitOnError)
	target := fs.String("target", "all", "安装目标：all（默认，仅写入本机已存在客户端）| claude | codex | gemini | antigravity | cursor | opencode")
	customDir := fs.String("dir", "", "可选：自定义 skills 根目录（将写入 <dir>/dbstudio-mcp/SKILL.md）")
	listOnly := fs.Bool("list", false, "仅探测并列出各客户端目录及安装状态，不修改磁盘")
	uninstall := fs.Bool("uninstall", false, "卸载已安装的 dbstudio-mcp SKILL.md")
	force := fs.Bool("force", false, "强制覆盖已被本地手工修改过的 SKILL.md")
	_ = fs.Parse(args)

	results, err := mcp.InstallSkill(mcp.SkillInstallOptions{
		Target:    *target,
		CustomDir: *customDir,
		Force:     *force,
		Uninstall: *uninstall,
		ListOnly:  *listOnly,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "执行失败: %v\n", err)
		return 1
	}
	actionCount := 0
	for _, r := range results {
		fmt.Printf("[%-11s] %-18s %s — %s\n", r.Agent, r.Status, r.TargetFile, r.Message)
		if r.Status == "installed" || r.Status == "updated" || r.Status == "unchanged" || r.Status == "uninstalled" {
			actionCount++
		}
	}
	if !*listOnly && !*uninstall && actionCount == 0 {
		fmt.Println("提示：未检测到已安装的 AI Agent 宿主目录。可通过 --target claude|codex|gemini|antigravity|cursor|opencode 或 --dir <路径> 显式指定目标。")
	}
	return 0
}

func runMCPTools(args []string) int {
	fs := flag.NewFlagSet("mcp tools", flag.ExitOnError)
	allowWrite := fs.Bool("allow-write", false, "同时列出启用 --allow-write 后的全部业务库写工具")
	allowERWrite := fs.Bool("allow-er-write", true, "是否包含 ER 图本地画布建模工具（默认 true）")
	asJSON := fs.Bool("json", false, "以完整 JSON（含工具入参 Schema、Prompts 与资源清单）输出，供 AI Agent 直接解析")
	_ = fs.Parse(args)

	cat := mcp.DescribeCapabilities(mcp.Options{
		AllowWrite:     *allowWrite,
		DisableERWrite: !*allowERWrite,
	})
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(cat)
		return 0
	}

	fmt.Printf("DBStudio MCP 能力清单 (%s | 协议 %s)\n", cat.Version, cat.ProtocolVersion)
	fmt.Printf("策略: allow_write=%v, allow_er_write=%v\n\n", cat.AllowWrite, cat.AllowERWrite)
	fmt.Printf("【可用工具 (%d 个)】\n", len(cat.Tools))
	for _, t := range cat.Tools {
		fmt.Printf("  - %-26s %s\n", t.Name, t.Description)
	}
	fmt.Printf("\n【内置 Prompts (%d 个)】\n", len(cat.Prompts))
	for _, p := range cat.Prompts {
		fmt.Printf("  - %-22s %s\n", p.Name, p.Description)
	}
	fmt.Printf("\n【静态资源 (%d 个)】\n", len(cat.Resources))
	for _, r := range cat.Resources {
		fmt.Printf("  - %-28s %s\n", r.URI, r.Description)
	}
	if !*allowWrite {
		fmt.Println("\n提示：追加 `--allow-write` 可查看建连/建库/写 SQL/回滚沙盒/ER 落库与受管备份/恢复/流式传输/双端比对同步/后台任务工具；追加 `--json` 可输出完整参数 Schema。")
	}
	return 0
}

func printMCPUsage() {
	exe, _ := os.Executable()
	if exe == "" {
		exe = "dbstudio"
	}
	fmt.Printf(`DBStudio MCP Server — 47 方言数据库运维、备份同步与专业 ER 2.0 建模协议服务

用法:
  dbstudio mcp [运行参数]                       启动标准 stdio MCP Server（默认只读库 + 可写本地 ER 画布）
  dbstudio mcp tools [--allow-write] [--json]   无锁列出全部可用 MCP 工具、Prompts 与参数 Schema
  dbstudio mcp skill [--out <path>]             打印或导出内嵌权威 SKILL.md（供任意 AI Agent 理解全流程）
  dbstudio mcp install-skill [选项]             一键安装或升级 SKILL.md 到本机已存在的 AI 客户端目录

运行参数（stdio 本地直连模式）:
  --data-dir <dir>           本地加密配置库数据目录（默认 %s；受管备份持久存放于 <data-dir>/backups）
  --allow-er-write=true      允许创建/修改/删除/回滚本地 ER 画布与场景用例（默认开启，绝不动业务库）
  --allow-write              显式解锁业务库写与运维闭环工具（共 49 工具全集）：
                             • 结构与过程：create_database_or_schema / alter_table_schema / compile_routine / apply_er_ddl
                             • 数据与沙盒：execute_sql / test_sql_in_rollback_tx / test_routine
                             • 备份与同步：backup_database / manage_backups / restore_database / transfer_data / apply_compare_sync / manage_jobs
                             • 止血与建连：dba_terminate_session / save_connection
                             （HTTP /mcp 下支持 GitHub 风格 8 大原子 Scope、按环境/连接规则与 allow_destructive 硬件破坏锁精细授权，无需一刀切）
  --connections <id1,id2>    可选：仅暴露指定的连接 ID 白名单（跨库 ER 与备份/任务均受此白名单约束）

远程代理模式（共享常驻 dbstudio serve / Docker / 远程服务器连接、分级令牌与跨会话长任务，零本地目录访问）:
  --remote <url>             远端 DBStudio 地址（如 http://127.0.0.1:8520 或 https://host:8443/dbstudio/mcp）
  --token-env <ENV>          读取 Bearer API 令牌（dbs_pat_...）的环境变量名（默认 DBSTUDIO_API_TOKEN）
  --timeout <dur>            单次远程调用超时（默认 120s）
  --insecure-skip-verify     跳过自签名 HTTPS 证书校验

免登录在线自发现、短链预填审批与大产物下载票据端点（当 dbstudio serve 开启 HTTP /mcp 时自动开放，关闭时返回 404）:
  GET  /mcphow 或 /llms.txt          当前实例精简 MCP 接入指南（含 /mcp URL、短链权限申请 API 示例与工具索引）
  GET  /SKILL.md 或 /skill           单二进制内嵌权威 SKILL.md（可直接 curl -fsSLO 同步至本地 skills 目录）
  POST /api/v1/mcp/grant-requests    AI Agent 提交最小权限 JSON 申请单，换取 <70 字符短审批链接（30 分钟有效；附带现有 Bearer dbs_pat_ 支持同归属人原地扩容/续期）
  GET  /mcp/downloads/{ticket}       export_er_diagram / export_data_dictionary 大产物（离线 HTML/Excel .xlsx/Word .docx/SVG/PNG）5 分钟短期高熵安全下载票据（--remote 代理自动拦截 output_path 本机流式直写并校验 SHA-256）

install-skill 常用选项:
  --list                     仅探测本机各 Agent Skill 目录与安装状态
  --target <name>            all(默认) | claude | codex | gemini | antigravity | cursor | opencode
  --dir <path>               自定义 skills 根目录（写入 <dir>/dbstudio-mcp/SKILL.md）
  --force / --uninstall      强制覆盖本地手改版本 / 卸载

AI Agent 快速接入示例（T3 Code / Claude Code / Codex / Cursor）:
  1. 安装技能指引:  %q mcp install-skill
  2. 查看完整能力:  %q mcp tools --allow-write --json
  3. MCP stdio 配置:
     command: %q
     args:    ["mcp"]                     # 默认安全模式（业务库只读 + ER 建模可写）
     args:    ["mcp", "--allow-write"]    # 开启建连/建库/写 SQL/沙盒/受管备份恢复/传输/比对同步/ER 落库
  4. 常驻服务模式建议开启 HTTP /mcp 后，使用 --remote 或 Streamable HTTP 直连，
     支持按连接分级读写/脱敏令牌（dbs_pat_），并确保长耗时备份/同步任务独立于单次会话运行。
`, storage.DefaultDataDir(), exe, exe, exe)
}

func parseEnvBool(key string) bool {
	v, _ := parseEnvBoolOptional(key)
	return v
}

func parseEnvBoolOptional(key string) (bool, bool) {
	raw, exists := os.LookupEnv(key)
	if !exists {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func parseFriendlyDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return 7 * 24 * time.Hour, nil
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("无效的天数时长: %s", raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("无效的时长格式: %s", raw)
	}
	return d, nil
}

func pickStr(flagSet bool, flagVal, envVal, fileVal, fallback string) string {
	if flagSet {
		return strings.TrimSpace(flagVal)
	}
	if strings.TrimSpace(envVal) != "" {
		return strings.TrimSpace(envVal)
	}
	if strings.TrimSpace(fileVal) != "" {
		return strings.TrimSpace(fileVal)
	}
	return fallback
}

func splitCSV(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func loadCLIEnvFiles(explicitFlag string) error {
	explicit := strings.TrimSpace(explicitFlag)
	if explicit == "" {
		explicit = strings.TrimSpace(os.Getenv("DBSTUDIO_ENV_FILE"))
	}
	_, err := config.LoadEnvFiles(config.EnvLoadOptions{
		ExplicitFiles: explicit,
	})
	if err != nil {
		return err
	}
	initLogger()
	return nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func printUsage() {
	fmt.Println(`DBStudio — 新一代跨平台通用数据库查询分析、ER 2.0 建模与运维工具（47 方言单二进制）

用法:
  dbstudio [子命令] [参数]

子命令:
  serve         启动 Web 服务端（默认 127.0.0.1:8520；开启 --enable-mcp-http 同步开放 /mcp 与免登录 /mcphow、/SKILL.md）
  mcp           启动内置 MCP Server（stdio / --remote 远程代理，含查库、沙盒、受管备份恢复、传输同步、ER 2.0 建模）
  sync          增量数据比对与同步触发器（默认 --dry-run 只读，显式 --apply 写入，适配 Crontab）
  task-trigger  定期任务单次触发器（供系统 crontab / systemd timer 无常驻调用）
  tui           启动终端 TUI 客户端（Phase 10 接入）
  openapi       导出 OpenAPI 3.1 JSON 契约
  version       打印版本与平台信息

AI Agent / T3 Code 快速发现与接入:
  dbstudio mcp --help                   查看 MCP 模式、写与备份同步权限护栏、远程代理与自发现端点
  dbstudio mcp tools [--allow-write]    列出全部可用 MCP 工具、Prompts 与资源（加 --json 输出完整 Schema）
  dbstudio mcp skill                    输出内嵌权威 SKILL.md 使用手册
  dbstudio mcp install-skill            一键安装 SKILL.md 到本机已存在的 Claude / Codex / T3 Code(Gemini) / Cursor / OpenCode
  dbstudio serve --help                 查看 Web 服务端、反代前缀、认证与 HTTP /mcp 挂载参数`)
}
