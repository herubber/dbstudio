package driver

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	// 纯 Go SQLite 驱动（零 CGO，原生支持 linux/amd64、arm64、loong64）
	_ "modernc.org/sqlite"

	"github.com/herubber/dbstudio/internal/core"
)

var (
	protectedDirMu   sync.RWMutex
	protectedDataDir string
)

// SetProtectedDataDir 登记 DBStudio 自身内部配置库目录，禁止通过 SQLite 驱动打开读写内部敏感表
func SetProtectedDataDir(dir string) {
	d := strings.TrimSpace(dir)
	if d == "" {
		return
	}
	if abs, err := filepath.Abs(d); err == nil {
		d = abs
	}
	if realPath, err := filepath.EvalSymlinks(d); err == nil {
		d = realPath
	}
	protectedDirMu.Lock()
	protectedDataDir = filepath.Clean(d)
	protectedDirMu.Unlock()
}

func isProtectedSQLitePath(rawDSN string) bool {
	s := strings.TrimSpace(rawDSN)
	if s == "" || s == ":memory:" {
		return false
	}
	s = strings.TrimPrefix(s, "file:")
	if q := strings.IndexByte(s, '?'); q >= 0 {
		s = s[:q]
	}
	if s == "" || s == ":memory:" {
		return false
	}
	abs, err := filepath.Abs(s)
	if err != nil {
		return false
	}
	resolved := filepath.Clean(abs)
	if realPath, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = filepath.Clean(realPath)
	}
	protectedDirMu.RLock()
	pdir := protectedDataDir
	protectedDirMu.RUnlock()
	if pdir != "" {
		if rel, err := filepath.Rel(pdir, resolved); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
			return true
		}
	}
	return false
}

type sqliteConn struct {
	db      *sql.DB
	conn    *sql.Conn
	mu      sync.Mutex
	cancelF context.CancelFunc
}

func openSQLite(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	dsn := strings.TrimSpace(profile.FilePath)
	if dsn == "" {
		dsn = strings.TrimSpace(profile.Database)
	}
	if dsn == "" {
		return nil, core.NewError(core.CodeBadRequest, "SQLite 连接缺少文件路径（file_path）", nil)
	}
	if isProtectedSQLitePath(dsn) {
		return nil, core.NewError(core.CodeForbidden, "安全拦截：禁止通过 SQLite 连接打开 DBStudio 内部配置库目录内的文件", nil)
	}

	// 追加 busy_timeout 减少并发写入时的立即锁冲突
	if dsn != ":memory:" && !strings.Contains(dsn, "_pragma=busy_timeout") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn = dsn + sep + "_pragma=busy_timeout(5000)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "打开 SQLite 数据库失败", err)
	}
	// 单条独占物理连接，确保事务、临时表与 PRAGMA 亲和
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, core.NewError(core.CodeConnFailed, "获取 SQLite 独占连接失败", err)
	}
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		_ = db.Close()
		return nil, core.NewError(core.CodeConnFailed, "SQLite 连通性探测失败", err)
	}

	return &sqliteConn{db: db, conn: conn}, nil
}

func (c *sqliteConn) Dialect() core.DialectId { return core.DialectSQLite }

func (c *sqliteConn) Capabilities() core.Capabilities {
	caps := core.DefaultCapabilities()
	caps.Routines = false
	caps.Sequences = false
	return caps
}

func (c *sqliteConn) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := c.conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		return "", mapSQLiteErr(err)
	}
	return "SQLite " + ver, nil
}

func (c *sqliteConn) Ping(ctx context.Context) error {
	if err := c.conn.PingContext(ctx); err != nil {
		return mapSQLiteErr(err)
	}
	return nil
}

func (c *sqliteConn) Query(ctx context.Context, query string, args ...any) (Cursor, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)

	rows, err := c.conn.QueryContext(qctx, query, args...)
	if err != nil {
		c.clearActiveCancel(cancel)
		cancel()
		return nil, mapSQLiteErr(err)
	}
	return newSQLCursor(rows, decodeSQLiteCell, mapSQLiteErr, func() {
		c.clearActiveCancel(cancel)
		cancel()
	})
}

func (c *sqliteConn) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel(cancel)
		cancel()
	}()

	res, err := c.conn.ExecContext(qctx, query, args...)
	if err != nil {
		return ExecResult{}, mapSQLiteErr(err)
	}
	affected, _ := res.RowsAffected()
	lastID, _ := res.LastInsertId()
	return ExecResult{AffectedRows: affected, LastInsertID: lastID}, nil
}

func (c *sqliteConn) ExecPlain(ctx context.Context, query string) (ExecResult, error) {
	return c.Exec(ctx, query)
}

func (c *sqliteConn) SwitchDatabase(_ context.Context, _ string) error {
	return core.NewError(core.CodeUnsupported, "SQLite 为单文件数据库，不支持切换库", nil)
}

func (c *sqliteConn) Cancel(_ context.Context) error {
	c.mu.Lock()
	cancel := c.cancelF
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (c *sqliteConn) Close() error {
	_ = c.Cancel(context.Background())
	err1 := c.conn.Close()
	err2 := c.db.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

func (c *sqliteConn) setActiveCancel(fn context.CancelFunc) {
	c.mu.Lock()
	c.cancelF = fn
	c.mu.Unlock()
}

func (c *sqliteConn) clearActiveCancel(fn context.CancelFunc) {
	c.mu.Lock()
	c.cancelF = nil
	c.mu.Unlock()
	_ = fn
}

func decodeSQLiteCell(col ColumnMeta, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	// SQLite 动态类型：[]byte 直接保留原始二进制，其余交由通用解码器
	if b, ok := raw.([]byte); ok {
		cp := make([]byte, len(b))
		copy(cp, b)
		return core.BytesValue(cp)
	}
	return decodeGenericValue(col, raw)
}

func mapSQLiteErr(err error) error {
	if err == nil {
		return nil
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "SQLite 查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "SQLite 操作超时", err)
	}
	return core.NewError(core.CodeDBServer, err.Error(), err)
}
