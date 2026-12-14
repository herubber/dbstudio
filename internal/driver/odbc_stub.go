//go:build !((linux || darwin) && (amd64 || arm64 || loong64))

package driver

import (
	"context"

	"github.com/herubber/dbstudio/internal/core"
)

// ProbeODBC 非 Linux/macOS (amd64/arm64/loong64) 平台的静态安全占位
func ProbeODBC() ODBCProbeResult {
	return ODBCProbeResult{
		Available: false,
		Reason:    "当前编译目标平台暂未启用 purego unixODBC 桥（主流、国产原生驱动均完全可用）",
	}
}

func openODBC(_ context.Context, profile core.ConnectionProfile) (Conn, error) {
	return nil, core.NewError(
		core.CodeUnsupported,
		"当前平台暂未启用通用 ODBC 桥（请使用原生纯 Go 驱动或在 Linux/macOS amd64/arm64/loong64 运行）: "+string(profile.Driver),
		nil,
	)
}
