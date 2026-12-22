package driver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	dm "gitee.com/chunanyong/dm"

	"github.com/herubber/dbstudio/internal/core"
)

// dmConn 达梦 DM8 纯 Go 原生驱动封装（基于 gitee.com/chunanyong/dm，零 CGO、三架构静态可编）
type dmConn struct {
	dialect      core.DialectId
	db           *sql.DB
	conn         *sql.Conn
	tunnel       *SSHTunnel
	closeForward func()
	mu           sync.Mutex
	activeCancel context.CancelFunc
	closed       bool
}

func openDM(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := profile.Port
	if port <= 0 {
		port = 5236
	}

	tunnel, err := OpenSSHTunnel(ctx, profile.SSH)
	if err != nil {
		return nil, err
	}
	var closeForward func()
	dialHost, dialPort := host, port
	if tunnel != nil {
		lh, lp, cf, fErr := tunnel.StartLocalForward(net.JoinHostPort(host, strconv.Itoa(port)))
		if fErr != nil {
			_ = tunnel.Close()
			return nil, fErr
		}
		dialHost, dialPort, closeForward = lh, lp, cf
	}

	user := strings.TrimSpace(profile.Username)
	if user == "" {
		user = "SYSDBA"
	}

	q := url.Values{}
	q.Set("appName", "DBStudio")
	q.Set("connectTimeout", "15000")
	if dbName := strings.TrimSpace(profile.Database); dbName != "" {
		q.Set("schema", dbName)
	}
	for k, v := range profile.Params {
		if strings.TrimSpace(k) != "" {
			q.Set(k, v)
		}
	}

	dsn := fmt.Sprintf("dm://%s:%s@%s:%d?%s",
		url.QueryEscape(user),
		url.QueryEscape(profile.Password),
		dialHost,
		dialPort,
		q.Encode(),
	)

	db, err := sql.Open("dm", dsn)
	if err != nil {
		if closeForward != nil {
			closeForward()
		}
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, core.NewError(core.CodeConnFailed, "初始化达梦 DM8 驱动失败: "+err.Error(), err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	sc, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		if closeForward != nil {
			closeForward()
		}
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, mapDMError(err, "连接达梦 DM8 失败")
	}
	if err := sc.PingContext(ctx); err != nil {
		_ = sc.Close()
		_ = db.Close()
		if closeForward != nil {
			closeForward()
		}
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, mapDMError(err, "达梦 DM8 连通性校验失败")
	}

	return &dmConn{
		dialect:      profile.Driver,
		db:           db,
		conn:         sc,
		tunnel:       tunnel,
		closeForward: closeForward,
	}, nil
}

func (c *dmConn) Dialect() core.DialectId { return c.dialect }

func (c *dmConn) Capabilities() core.Capabilities {
	caps := core.DefaultCapabilities()
	caps.RoutineDebugMode = "native"
	caps.RoutineOutput = true
	return caps
}

func (c *dmConn) Ping(ctx context.Context) error {
	return mapDMError(c.conn.PingContext(ctx), "达梦 DM8 Ping 失败")
}

func (c *dmConn) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := c.conn.QueryRowContext(ctx, "SELECT BANNER FROM V$VERSION LIMIT 1").Scan(&ver); err == nil && strings.TrimSpace(ver) != "" {
		return strings.TrimSpace(ver), nil
	}
	if err := c.conn.QueryRowContext(ctx, "SELECT ID_CODE()").Scan(&ver); err == nil && strings.TrimSpace(ver) != "" {
		return "DM8 " + strings.TrimSpace(ver), nil
	}
	return "DM8 (Pure Go)", nil
}

func (c *dmConn) Query(ctx context.Context, sqlText string, args ...any) (Cursor, error) {
	qCtx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.activeCancel = cancel
	c.mu.Unlock()
	rows, err := c.conn.QueryContext(qCtx, sqlText, args...)
	if err != nil {
		cancel()
		return nil, mapDMError(err, "达梦 DM8 查询失败")
	}
	return newSQLCursor(rows, decodeDMValue, func(e error) error {
		return mapDMError(e, "读取达梦 DM8 结果集失败")
	}, func() {
		cancel()
		c.mu.Lock()
		c.activeCancel = nil
		c.mu.Unlock()
	})
}

func (c *dmConn) SwitchDatabase(ctx context.Context, database string) error {
	db := strings.TrimSpace(database)
	if db == "" {
		return nil
	}
	_, err := c.conn.ExecContext(ctx, fmt.Sprintf(`SET SCHEMA "%s"`, strings.ReplaceAll(db, `"`, `""`)))
	return mapDMError(err, "达梦 DM8 切换模式失败")
}

func (c *dmConn) Cancel(_ context.Context) error {
	c.mu.Lock()
	fn := c.activeCancel
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (c *dmConn) Exec(ctx context.Context, sqlText string, args ...any) (ExecResult, error) {
	res, err := c.conn.ExecContext(ctx, sqlText, args...)
	if err != nil {
		return ExecResult{}, mapDMError(err, "达梦 DM8 执行语句失败")
	}
	aff, _ := res.RowsAffected()
	return ExecResult{AffectedRows: aff}, nil
}

func (c *dmConn) ExecPlain(ctx context.Context, sqlText string) (ExecResult, error) {
	return c.Exec(ctx, sqlText)
}

// EnableDBMSOutput 启用达梦 DM8 当前会话的 DBMS_OUTPUT 缓冲区
func (c *dmConn) EnableDBMSOutput(ctx context.Context) error {
	_, err := c.conn.ExecContext(ctx, "BEGIN DBMS_OUTPUT.ENABLE(1000000); END;")
	return err
}

// DrainDBMSOutput 排干达梦 DM8 当前会话的 DBMS_OUTPUT 日志行
func (c *dmConn) DrainDBMSOutput(ctx context.Context, maxLines int) ([]string, error) {
	if maxLines <= 0 {
		maxLines = 1000
	}
	out := make([]string, 0)
	for len(out) < maxLines {
		var line string
		var status int64
		_, err := c.conn.ExecContext(ctx,
			"BEGIN DBMS_OUTPUT.GET_LINE(?, ?); END;",
			sql.Out{Dest: &line},
			sql.Out{Dest: &status},
		)
		if err != nil {
			return out, err
		}
		if status != 0 {
			break
		}
		out = append(out, line)
	}
	return out, nil
}

func (c *dmConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	var firstErr error
	if c.conn != nil {
		firstErr = c.conn.Close()
	}
	if c.db != nil {
		if err := c.db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if c.closeForward != nil {
		c.closeForward()
	}
	if c.tunnel != nil {
		_ = c.tunnel.Close()
	}
	return firstErr
}

func decodeDMValue(col ColumnMeta, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	switch v := raw.(type) {
	case *dm.DmClob:
		if v == nil || !v.Valid {
			return core.NullValue()
		}
		ln, err := v.GetLength()
		if err != nil || ln <= 0 {
			return core.TextValue("")
		}
		if ln > 1<<20 {
			ln = 1 << 20
		}
		s, err := v.ReadString(1, int(ln))
		if err != nil {
			return core.TextValue("")
		}
		return core.TextValue(s)
	case *dm.DmBlob:
		if v == nil || !v.Valid {
			return core.NullValue()
		}
		ln, err := v.GetLength()
		if err != nil || ln <= 0 {
			return core.BytesValue([]byte{})
		}
		if ln > 2<<20 {
			ln = 2 << 20
		}
		buf := make([]byte, ln)
		n, err := v.Read(buf)
		if err != nil && n == 0 {
			return core.BytesValue([]byte{})
		}
		return core.BytesValue(buf[:n])
	default:
		return decodeGenericValue(col, raw)
	}
}

func mapDMError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "达梦 DM8 操作超时", err)
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	rawMsg := strings.TrimSpace(err.Error())
	line, col := parseLineColFromMessage(rawMsg)
	return &core.DbError{
		Code:       core.CodeDBServer,
		VendorCode: parseDMVendorCode(rawMsg),
		Message:    fmt.Sprintf("%s: %s", fallback, rawMsg),
		Line:       line,
		ColNum:     col,
		Cause:      err,
	}
}
