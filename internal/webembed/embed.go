package webembed

import (
	"embed"
	"io/fs"
	"os"
)

//go:embed all:dist
var embeddedDist embed.FS

// ResolveFS 返回前端静态资源文件系统：
// 1. 优先读取环境变量 DBSTUDIO_WEB_DIST（便于开发态或外部覆写静态目录）；
// 2. 否则返回编译期内嵌的 dist 目录（单二进制开箱即用）。
// 当检测到有效 index.html 时返回 (fsys, true)。
func ResolveFS() (fs.FS, bool) {
	if dir := os.Getenv("DBSTUDIO_WEB_DIST"); dir != "" {
		fsys := os.DirFS(dir)
		if hasIndex(fsys) {
			return fsys, true
		}
	}
	sub, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return nil, false
	}
	if hasIndex(sub) {
		return sub, true
	}
	return nil, false
}

func hasIndex(fsys fs.FS) bool {
	f, err := fsys.Open("index.html")
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
