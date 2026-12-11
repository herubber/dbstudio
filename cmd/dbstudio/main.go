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

	"dbstudio/internal/api"
	"dbstudio/internal/core"
	"dbstudio/internal/driver"
	"dbstudio/internal/session"
	"dbstudio/internal/storage"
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
		fmt.Fprintln(os.Stderr, "定期任务触发器将在 Phase 7 接入。")
		exitCode = 0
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
  tui           启动终端 TUI 客户端（Phase 10 接入）
  task-trigger  定期任务触发器（Phase 7 接入）
  openapi       导出 OpenAPI 3.1 JSON 契约
  version       打印版本与平台信息`)
}
