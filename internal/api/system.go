package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/sysinfo"
)

// StorageStatusResponse 服务端数据/上传目录磁盘剩余空间与上传限额状态
type StorageStatusResponse struct {
	Body struct {
		Disk          sysinfo.DiskUsage `json:"disk"`
		MaxUploadMB   int64             `json:"max_upload_mb" doc:"单次上传上限（MB，0 表示仅按磁盘安全水位保护）"`
		MinFreeDiskMB int64             `json:"min_free_disk_mb" doc:"允许上传的最低磁盘剩余安全线（MB）"`
	}
}

// HealthResponse 健康检查响应体
type HealthResponse struct {
	Body struct {
		Status    string `json:"status" example:"ok" doc:"服务健康状态"`
		Timestamp int64  `json:"timestamp" doc:"服务端 UTC 毫秒时间戳"`
	}
}

// SystemInfoResponse 系统运行与能力元信息响应体
type SystemInfoResponse struct {
	Body struct {
		Build           core.BuildInfo `json:"build" doc:"版本与构建平台信息"`
		ProtocolVersion int            `json:"protocol_version" example:"1" doc:"WS 流协议版本号"`
		BasePath        string         `json:"base_path" doc:"服务端配置的反代虚拟前缀（空表示根路径）"`
		Modes           []string       `json:"modes" nullable:"false" doc:"当前二进制支持的运行形态"`
		Features        []string       `json:"features" nullable:"false" doc:"当前阶段已启用的核心能力域"`
	}
}

func (s *Server) registerSystemRoutes() {
	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getHealth",
		Method:      http.MethodGet,
		Path:        "/api/v1/health",
		Summary:     "服务健康检查",
		Tags:        []string{"System"},
	}, func(ctx context.Context, _ *struct{}) (*HealthResponse, error) {
		resp := &HealthResponse{}
		resp.Body.Status = "ok"
		resp.Body.Timestamp = time.Now().UnixMilli()
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getSystemInfo",
		Method:      http.MethodGet,
		Path:        "/api/v1/system/info",
		Summary:     "获取系统版本、平台架构与能力清单",
		Tags:        []string{"System"},
	}, func(ctx context.Context, _ *struct{}) (*SystemInfoResponse, error) {
		resp := &SystemInfoResponse{}
		resp.Body.Build = core.GetBuildInfo()
		resp.Body.ProtocolVersion = WSProtocolVersion
		resp.Body.BasePath = s.cfg.BasePath
		resp.Body.Modes = []string{"serve", "tui", "cli"}
		resp.Body.Features = []string{
			"openapi-v3.1",
			"ws-stream-v1",
			"embed-web",
			"base-path-adaptive",
			"dialects-47",
			"encrypted-storage",
			"session-grace-period",
			"explicit-transactions",
			"catalog-introspection",
			"streaming-query-cancel",
			"dialect-completion",
			"optimistic-grid-edit",
		}
		return resp, nil
	})

	huma.Register(s.humaAPI, huma.Operation{
		OperationID: "getSystemStorage",
		Method:      http.MethodGet,
		Path:        "/api/v1/system/storage",
		Summary:     "查询服务端数据与上传目录所在磁盘剩余空间及单次上传限额",
		Tags:        []string{"System"},
	}, func(ctx context.Context, _ *struct{}) (*StorageStatusResponse, error) {
		dataDir := ""
		if s.store != nil {
			dataDir = s.store.DataDir()
		}
		if dataDir == "" {
			dataDir = "."
		}
		usage := sysinfo.GetDiskUsage(dataDir)
		// 非管理员隐藏宿主机真实绝对路径，仅保留容量与使用率数据
		if !principalFromContext(ctx).IsAdmin() {
			usage.Path = "数据与上传暂存盘"
		}
		resp := &StorageStatusResponse{}
		resp.Body.Disk = usage
		resp.Body.MaxUploadMB = s.maxUploadMB()
		resp.Body.MinFreeDiskMB = s.minFreeDiskMB()
		return resp, nil
	})
}
