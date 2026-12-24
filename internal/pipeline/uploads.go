package pipeline

import (
	"encoding/base64"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// LocalUploadFile 项目 upload 目录或服务端暂存目录中的可直接选择导入/恢复的文件
type LocalUploadFile struct {
	UploadID    string `json:"upload_id"`
	Filename    string `json:"filename"`
	RelPath     string `json:"rel_path"`
	SourceLabel string `json:"source_label"`
	Format      string `json:"format"`
	Kind        string `json:"kind"` // import | backup
	SizeBytes   int64  `json:"size_bytes"`
	ModTime     string `json:"mod_time"`
}

// LocalUploadsResult 扫描项目 upload 目录及服务端暂存区的结果
type LocalUploadsResult struct {
	SearchDirs []string          `json:"search_dirs" nullable:"false"`
	Files      []LocalUploadFile `json:"files" nullable:"false"`
}

type uploadSearchRoot struct {
	Label string
	Dir   string
}

// resolveUploadRoots 按优先级收集受管扫描目录：环境变量 DBSTUDIO_UPLOAD_DIR、项目 ./upload、./uploads 及 dataDir/uploads
func (s *Service) resolveUploadRoots() []uploadSearchRoot {
	seen := make(map[string]bool)
	var roots []uploadSearchRoot
	add := func(label, dir string) {
		if strings.TrimSpace(dir) == "" {
			return
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		if seen[abs] {
			return
		}
		seen[abs] = true
		roots = append(roots, uploadSearchRoot{Label: label, Dir: abs})
	}

	if envDirs := strings.TrimSpace(os.Getenv("DBSTUDIO_UPLOAD_DIR")); envDirs != "" {
		for _, part := range filepath.SplitList(envDirs) {
			if p := strings.TrimSpace(part); p != "" {
				add("自定义上传目录", p)
			}
		}
	}

	if cwd, err := os.Getwd(); err == nil && cwd != "" {
		add("项目 ./upload", filepath.Join(cwd, "upload"))
		add("项目 ./uploads", filepath.Join(cwd, "uploads"))
	}

	if s.uploadDir != "" {
		add("已上传暂存区", s.uploadDir)
	}
	return roots
}

// ListLocalUploads 扫描项目 upload/uploads 目录与服务端暂存区中可用于导入或恢复的文件
func (s *Service) ListLocalUploads(kindFilter string) LocalUploadsResult {
	kindFilter = strings.ToLower(strings.TrimSpace(kindFilter))
	roots := s.resolveUploadRoots()
	res := LocalUploadsResult{
		SearchDirs: make([]string, 0, len(roots)),
		Files:      []LocalUploadFile{},
	}

	const maxFiles = 200
	const maxDepth = 3

	for rootIdx, root := range roots {
		res.SearchDirs = append(res.SearchDirs, root.Dir)
		info, err := os.Stat(root.Dir)
		if err != nil || !info.IsDir() {
			continue
		}

		_ = filepath.WalkDir(root.Dir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			rel, rErr := filepath.Rel(root.Dir, p)
			if rErr != nil {
				return nil
			}
			if d.IsDir() {
				if rel == "." {
					return nil
				}
				// 跳过隐藏目录与超深子目录
				if strings.HasPrefix(d.Name(), ".") || strings.Count(filepath.ToSlash(rel), "/") >= maxDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			format, kind, ok := detectLocalFileFormat(d.Name())
			if !ok {
				return nil
			}
			if kindFilter != "" && kindFilter != "all" && kind != kindFilter {
				return nil
			}
			fi, sErr := d.Info()
			if sErr != nil || !fi.Mode().IsRegular() {
				return nil
			}

			slashRel := filepath.ToSlash(rel)
			uploadID := encodeLocalUploadID(rootIdx, slashRel)
			res.Files = append(res.Files, LocalUploadFile{
				UploadID:    uploadID,
				Filename:    d.Name(),
				RelPath:     slashRel,
				SourceLabel: root.Label,
				Format:      format,
				Kind:        kind,
				SizeBytes:   fi.Size(),
				ModTime:     fi.ModTime().Format(time.RFC3339),
			})
			if len(res.Files) >= maxFiles {
				return fs.SkipAll
			}
			return nil
		})
	}

	sort.Slice(res.Files, func(i, j int) bool {
		return res.Files[i].ModTime > res.Files[j].ModTime
	})
	return res
}

func detectLocalFileFormat(filename string) (format string, kind string, ok bool) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filename), "."))
	switch ext {
	case "csv", "txt":
		return "csv", "import", true
	case "tsv":
		return "tsv", "import", true
	case "json":
		return "json", "import", true
	case "ndjson", "jsonl":
		return "ndjson", "import", true
	case "xlsx":
		return "xlsx", "import", true
	case "dbbak":
		return "dbbak", "backup", true
	default:
		return "", "", false
	}
}

func encodeLocalUploadID(rootIdx int, slashRel string) string {
	encoded := base64.RawURLEncoding.EncodeToString([]byte(slashRel))
	return fmt.Sprintf("local:%d:%s", rootIdx, encoded)
}

func (s *Service) resolveLocalUploadID(uploadID string) (string, error) {
	parts := strings.SplitN(uploadID, ":", 3)
	if len(parts) != 3 || parts[0] != "local" {
		return "", core.NewError(core.CodeBadRequest, "非法的本地文件 upload_id", nil)
	}
	rootIdx, err := strconv.Atoi(parts[1])
	if err != nil || rootIdx < 0 {
		return "", core.NewError(core.CodeBadRequest, "非法的本地目录索引", nil)
	}
	roots := s.resolveUploadRoots()
	if rootIdx >= len(roots) {
		return "", core.NewError(core.CodeNotFound, "本地扫描目录索引已失效，请重新刷新目录列表", nil)
	}
	rawRel, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", core.NewError(core.CodeBadRequest, "非法的本地文件路径编码", err)
	}
	relClean := filepath.Clean(filepath.FromSlash(string(rawRel)))
	if relClean == "." || relClean == "" || filepath.IsAbs(relClean) || strings.HasPrefix(relClean, "..") {
		return "", core.NewError(core.CodeBadRequest, "禁止路径穿越访问受管 upload 目录之外的文件", nil)
	}
	rootDir := roots[rootIdx].Dir
	candidate := filepath.Clean(filepath.Join(rootDir, relClean))
	verifyRel, err := filepath.Rel(rootDir, candidate)
	if err != nil || verifyRel == "." || strings.HasPrefix(verifyRel, "..") {
		return "", core.NewError(core.CodeBadRequest, "文件路径超出允许的 upload 目录范围", nil)
	}
	fi, err := os.Stat(candidate)
	if err != nil || !fi.Mode().IsRegular() {
		return "", core.NewError(core.CodeNotFound, "文件不存在或不是普通文件: "+string(rawRel), err)
	}
	// 二次真实路径校验（解析软链接），防止在 upload 目录内放置符号链接逃逸到受管目录之外
	if realRoot, err1 := filepath.EvalSymlinks(rootDir); err1 == nil {
		if realCand, err2 := filepath.EvalSymlinks(candidate); err2 == nil {
			if realRel, err3 := filepath.Rel(realRoot, realCand); err3 != nil || realRel == "." || strings.HasPrefix(realRel, "..") {
				return "", core.NewError(core.CodeForbidden, "安全拦截：禁止通过符号链接访问受管 upload 目录之外的文件", nil)
			}
		}
	}
	return candidate, nil
}
