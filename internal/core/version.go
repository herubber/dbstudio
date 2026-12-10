package core

import "runtime"

// 构建期通过 -ldflags 注入的元信息
var (
	Version   = "0.1.0-dev"
	Commit    = "dev"
	BuildTime = "unknown"
)

// BuildInfo 描述当前运行实例的版本与平台环境
type BuildInfo struct {
	Name      string `json:"name" doc:"服务名称"`
	Version   string `json:"version" doc:"语义化版本号"`
	Commit    string `json:"commit" doc:"Git 短提交号"`
	BuildTime string `json:"build_time" doc:"UTC 构建时间"`
	GoVersion string `json:"go_version" doc:"Go 运行时版本"`
	OS        string `json:"os" doc:"操作系统"`
	Arch      string `json:"arch" doc:"CPU 架构（amd64/arm64/loong64 等）"`
}

// GetBuildInfo 返回当前构建与平台元信息
func GetBuildInfo() BuildInfo {
	return BuildInfo{
		Name:      "DBStudio",
		Version:   Version,
		Commit:    Commit,
		BuildTime: BuildTime,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
}
