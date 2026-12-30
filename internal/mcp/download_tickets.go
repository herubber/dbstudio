package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

func isLikelySelfSignedURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") {
		return true
	}
	return net.ParseIP(host) != nil
}

const (
	// DownloadTicketPrefix 临时导出文件高熵票据前缀（256-bit 随机熵）
	DownloadTicketPrefix = "dl_"
	// DefaultDownloadTicketTTL 临时导出下载票据有效期（5 分钟）
	DefaultDownloadTicketTTL = 5 * time.Minute
	// MaxDownloadTickets 磁盘临时导出票据并发数量硬上限
	MaxDownloadTickets = 64
	// MaxDownloadDiskBytes 临时导出磁盘目录总占用硬上限（128MB，防并发大导出打满磁盘/内存）
	MaxDownloadDiskBytes int64 = 128 << 20
	// DefaultInlineExportThresholdBytes 原生 HTTP MCP 自动切换票据投递的默认阈值（160KB，避免大 HTML/SVG 撑爆 Agent 上下文并触发 512KB 预算墙）
	DefaultInlineExportThresholdBytes = 160 * 1024
)

// DownloadTicketInfo 创建临时导出下载票据后返回的元数据
type DownloadTicketInfo struct {
	Ticket           string `json:"ticket"`
	Filename         string `json:"filename"`
	MimeType         string `json:"mime_type"`
	SizeBytes        int64  `json:"size_bytes"`
	SHA256           string `json:"sha256"`
	ExpiresAtMs      int64  `json:"expires_at_ms"`
	ExpiresInSeconds int64  `json:"expires_in_seconds"`
}

type downloadTicketEntry struct {
	Ticket         string
	TempFile       string
	Filename       string
	MimeType       string
	SizeBytes      int64
	SHA256         string
	OwnerUserID    string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	RemainingReads int
}

// DownloadTicketStore 有界磁盘临时导出票据存储（零常驻堆内存，防 OOM 与路径穿越）
type DownloadTicketStore struct {
	mu         sync.Mutex
	dir        string
	entries    map[string]*downloadTicketEntry
	totalBytes int64
	ttl        time.Duration
	maxItems   int
	maxBytes   int64
	nowFn      func() time.Time
}

// NewDownloadTicketStore 初始化 0700 临时导出目录并清理历史残留文件
func NewDownloadTicketStore(dataDir string) *DownloadTicketStore {
	var dir string
	if strings.TrimSpace(dataDir) != "" {
		dir = filepath.Join(strings.TrimSpace(dataDir), "tmp", "mcp_downloads")
		_ = os.MkdirAll(dir, 0o700)
	} else {
		dir = filepath.Join(os.TempDir(), "dbstudio-mcp-downloads")
		_ = os.MkdirAll(dir, 0o700)
	}
	// 启动清扫历史残留临时文件
	if ents, err := os.ReadDir(dir); err == nil {
		for _, de := range ents {
			if !de.IsDir() && strings.HasPrefix(de.Name(), DownloadTicketPrefix) && strings.HasSuffix(de.Name(), ".bin") {
				_ = os.Remove(filepath.Join(dir, de.Name()))
			}
		}
	}
	return &DownloadTicketStore{
		dir:      dir,
		entries:  make(map[string]*downloadTicketEntry),
		ttl:      DefaultDownloadTicketTTL,
		maxItems: MaxDownloadTickets,
		maxBytes: MaxDownloadDiskBytes,
		nowFn:    time.Now,
	}
}

func (s *DownloadTicketStore) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func generateHighEntropyDownloadTicket() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return DownloadTicketPrefix + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func sanitizeDownloadHeaderFilename(raw string) string {
	clean := strings.TrimSpace(filepath.Base(raw))
	clean = strings.Map(func(r rune) rune {
		if r < 0x20 || r == '"' || r == '\\' || r == ';' || r == '/' {
			return '_'
		}
		return r
	}, clean)
	if clean == "" || clean == "." || clean == ".." {
		return "dbstudio_export.dat"
	}
	return clean
}

// Put 将导出产物以纯服务端随机文件名落盘，返回 256-bit 高熵短期下载票据
func (s *DownloadTicketStore) Put(filename, mimeType string, data []byte, maxReads int, ownerUserID string) (DownloadTicketInfo, error) {
	if maxReads <= 0 {
		maxReads = 3
	}
	if maxReads > 10 {
		maxReads = 10
	}
	if int64(len(data)) > s.maxBytes {
		return DownloadTicketInfo{}, fmt.Errorf("导出产物大小 (%d 字节) 超出临时下载单文件上限", len(data))
	}
	ticket, err := generateHighEntropyDownloadTicket()
	if err != nil {
		return DownloadTicketInfo{}, fmt.Errorf("生成下载票据失败: %w", err)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return DownloadTicketInfo{}, fmt.Errorf("准备临时导出目录失败: %w", err)
	}

	// 文件名 100% 由服务端高熵随机码决定，绝不拼接客户端任何路径字符
	tempFile := filepath.Join(s.dir, ticket+".bin")
	if err := os.WriteFile(tempFile, data, 0o600); err != nil {
		return DownloadTicketInfo{}, fmt.Errorf("写入临时导出文件失败: %w", err)
	}

	sum := sha256.Sum256(data)
	shaHex := hex.EncodeToString(sum[:])
	safeFilename := sanitizeDownloadHeaderFilename(filename)
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	}

	now := s.now()
	exp := now.Add(s.ttl)

	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneExpiredLocked(now)
	// 若总条目或总磁盘占用超限，按最早创建时间淘汰并删除磁盘文件
	for len(s.entries) >= s.maxItems || (s.totalBytes+int64(len(data)) > s.maxBytes && len(s.entries) > 0) {
		s.evictOldestLocked()
	}

	s.entries[ticket] = &downloadTicketEntry{
		Ticket:         ticket,
		TempFile:       tempFile,
		Filename:       safeFilename,
		MimeType:       strings.TrimSpace(mimeType),
		SizeBytes:      int64(len(data)),
		SHA256:         shaHex,
		OwnerUserID:    strings.TrimSpace(ownerUserID),
		CreatedAt:      now,
		ExpiresAt:      exp,
		RemainingReads: maxReads,
	}
	s.totalBytes += int64(len(data))

	return DownloadTicketInfo{
		Ticket:           ticket,
		Filename:         safeFilename,
		MimeType:         strings.TrimSpace(mimeType),
		SizeBytes:        int64(len(data)),
		SHA256:           shaHex,
		ExpiresAtMs:      exp.UnixMilli(),
		ExpiresInSeconds: int64(s.ttl.Seconds()),
	}, nil
}

// ServeHTTP 按高熵短期票据流式下发导出文件，强制 attachment + sandbox 防同源 XSS
func (s *DownloadTicketStore) ServeHTTP(w http.ResponseWriter, r *http.Request, ticket string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	t := strings.TrimSpace(ticket)
	if !strings.HasPrefix(t, DownloadTicketPrefix) || len(t) < 20 {
		http.NotFound(w, r)
		return
	}

	now := s.now()
	s.mu.Lock()
	s.pruneExpiredLocked(now)
	ent, ok := s.entries[t]
	if !ok || now.After(ent.ExpiresAt) || ent.RemainingReads <= 0 {
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	// 先打开文件句柄再决定是否从池中摘除并 unlink（Linux/macOS 支持打开后安全 unlink，Windows 在关闭后再删）
	f, err := os.Open(ent.TempFile)
	if err != nil {
		delete(s.entries, t)
		s.totalBytes -= ent.SizeBytes
		if s.totalBytes < 0 {
			s.totalBytes = 0
		}
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}

	filename := ent.Filename
	mimeType := ent.MimeType
	shaHex := ent.SHA256
	tempPath := ent.TempFile
	removeAfterClose := false
	if r.Method == http.MethodGet {
		ent.RemainingReads--
		if ent.RemainingReads <= 0 {
			delete(s.entries, t)
			s.totalBytes -= ent.SizeBytes
			if s.totalBytes < 0 {
				s.totalBytes = 0
			}
			removeAfterClose = true
		}
	}
	s.mu.Unlock()

	defer func() {
		_ = f.Close()
		if removeAfterClose {
			_ = os.Remove(tempPath)
		}
	}()

	// 强制附件下载 + CSP sandbox + nosniff，杜绝交互式 HTML 导出物在 DBStudio 同源下内联执行脚本窃取管理员会话
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if shaHex != "" {
		w.Header().Set("X-Content-SHA256", shaHex)
	}
	if stat, sErr := f.Stat(); sErr == nil {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, f)
}

func (s *DownloadTicketStore) pruneExpiredLocked(now time.Time) {
	for k, ent := range s.entries {
		if now.After(ent.ExpiresAt) || ent.RemainingReads <= 0 {
			delete(s.entries, k)
			s.totalBytes -= ent.SizeBytes
			_ = os.Remove(ent.TempFile)
		}
	}
	if s.totalBytes < 0 {
		s.totalBytes = 0
	}
}

func (s *DownloadTicketStore) evictOldestLocked() {
	if len(s.entries) == 0 {
		return
	}
	list := make([]*downloadTicketEntry, 0, len(s.entries))
	for _, ent := range s.entries {
		list = append(list, ent)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	victim := list[0]
	delete(s.entries, victim.Ticket)
	s.totalBytes -= victim.SizeBytes
	if s.totalBytes < 0 {
		s.totalBytes = 0
	}
	_ = os.Remove(victim.TempFile)
}
