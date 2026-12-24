//go:build !unix

package sysinfo

// DiskUsage 描述指定目录所在文件系统的磁盘容量与剩余空间
type DiskUsage struct {
	Path        string  `json:"path" doc:"探测目录路径（非管理员展示为脱敏标识）"`
	TotalBytes  uint64  `json:"total_bytes" doc:"文件系统总容量（字节）"`
	FreeBytes   uint64  `json:"free_bytes" doc:"普通用户可用剩余空间（字节）"`
	UsedBytes   uint64  `json:"used_bytes" doc:"已使用空间（字节）"`
	UsedPercent float64 `json:"used_percent" doc:"磁盘使用率（0~100）"`
	Available   bool    `json:"available" doc:"是否成功采集到磁盘容量"`
}

// GetDiskUsage 非 Unix 平台安全降级实现（保持纯 Go CGO_ENABLED=0 交叉编译）
func GetDiskUsage(targetPath string) DiskUsage {
	return DiskUsage{Path: targetPath, Available: false}
}
