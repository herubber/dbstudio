//go:build unix

package sysinfo

import (
	"os"
	"path/filepath"
	"syscall"
)

// DiskUsage 描述指定目录所在文件系统的磁盘容量与剩余空间
type DiskUsage struct {
	Path        string  `json:"path" doc:"探测目录路径（非管理员展示为脱敏标识）"`
	TotalBytes  uint64  `json:"total_bytes" doc:"文件系统总容量（字节）"`
	FreeBytes   uint64  `json:"free_bytes" doc:"普通用户可用剩余空间（字节）"`
	UsedBytes   uint64  `json:"used_bytes" doc:"已使用空间（字节）"`
	UsedPercent float64 `json:"used_percent" doc:"磁盘使用率（0~100）"`
	Available   bool    `json:"available" doc:"是否成功采集到磁盘容量"`
}

// GetDiskUsage 探测目标目录（若不存在则向上回退至最近已存在父目录）所在磁盘的容量信息
func GetDiskUsage(targetPath string) DiskUsage {
	p := filepath.Clean(targetPath)
	for p != "" && p != "/" && p != "." {
		if _, err := os.Stat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	if p == "" {
		p = "."
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return DiskUsage{Path: targetPath, Available: false}
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bavail * bsize
	var used uint64
	if total >= free {
		used = total - free
	}
	pct := 0.0
	if total > 0 {
		pct = float64(used) * 100.0 / float64(total)
	}
	return DiskUsage{
		Path:        p,
		TotalBytes:  total,
		FreeBytes:   free,
		UsedBytes:   used,
		UsedPercent: pct,
		Available:   true,
	}
}
