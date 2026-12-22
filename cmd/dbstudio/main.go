package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/herubber/dbstudio/internal/api"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func main() {
	initLogger()

	// 无参数时默认进入 serve 模式，方便双击或直接运行单二进制
	subcmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		subcmd = args[0]
		args = args[1:]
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
	defaultAddr := envOr("DBSTUDIO_ADDR", "127.0.0.1:8520")
	defaultBase := os.Getenv("DBSTUDIO_BASE_PATH")
	defaultDataDir := storage.DefaultDataDir()
	addr := fs.String("addr", defaultAddr, "HTTP 监听地址")
	basePath := fs.String("base-path", defaultBase, "反向代理虚拟路径前缀（如 /dbstudio）")
	dataDir := fs.String("data-dir", defaultDataDir, "本地加密配置库数据目录")
	_ = fs.Parse(args)
	if *addr == "" {
		*addr = defaultAddr
	}
	if *dataDir == "" {
		*dataDir = defaultDataDir
	}

	store, err := storage.Open(*dataDir, nil)
	if err != nil {
		slog.Error("初始化本地配置库失败", "error", err)
		return 1
	}
	defer func() { _ = store.Close() }()

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, store, -1)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sessions.StartSweeper(ctx)

	srv := api.NewServer(api.ServerConfig{
		BasePath: *basePath,
		Store:    store,
		Drivers:  drivers,
		Sessions: sessions,
	})
	if dbaSvc := srv.DBAService(); dbaSvc != nil {
		dbaSvc.StartScheduler(ctx)
	}
	if dbgSvc := srv.DebuggerService(); dbgSvc != nil {
		dbgSvc.StartSweeper(ctx)
	}
	httpServer := &http.Server{
		Addr:              *addr,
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

	normalized := api.NormalizeBasePath(*basePath)
	if normalized != "" {
		slog.Info("DBStudio 启动成功", "url", fmt.Sprintf("http://%s%s/", *addr, normalized), "base_path", normalized)
	} else {
		slog.Info("DBStudio 启动成功", "url", fmt.Sprintf("http://%s/", *addr))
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
	defaultDataDir := storage.DefaultDataDir()
	dataDir := fs.String("data-dir", defaultDataDir, "本地加密配置库数据目录")
	taskID := fs.String("task-id", "", "要触发执行的定期任务 ID")
	listOnly := fs.Bool("list", false, "列出全部已配置的定期任务及对应 Crontab 命令")
	_ = fs.Parse(args)
	if *dataDir == "" {
		*dataDir = defaultDataDir
	}

	store, err := storage.Open(*dataDir, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开本地配置库失败: %v\n", err)
		return 1
	}
	defer func() { _ = store.Close() }()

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

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func printUsage() {
	fmt.Println(`DBStudio — 新一代跨平台通用数据库查询分析与运维工具

用法:
  dbstudio [子命令] [参数]

子命令:
  serve         启动 Web 服务端（默认，监听 127.0.0.1:8520）
  sync          增量数据比对与同步触发器（默认 --dry-run 只读，显式 --apply 写入，适配 Crontab）
  task-trigger  定期任务单次触发器（供系统 crontab / systemd timer 无常驻调用）
  tui           启动终端 TUI 客户端（Phase 10 接入）
  openapi       导出 OpenAPI 3.1 JSON 契约
  version       打印版本与平台信息`)
}
