package driver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	go_ora "github.com/sijms/go-ora/v2"

	"github.com/herubber/dbstudio/internal/core"
)

// oracleConn 纯 Go Oracle 原生驱动连接封装（基于 go-ora/v2，免 Instant Client，零 CGO）
// 同时覆盖 Oracle 11g~23c、OceanBase Oracle 模式、PolarDB-O
type oracleConn struct {
	dialect      core.DialectId
	db           *sql.DB
	conn         *sql.Conn
	tunnel       *SSHTunnel
	closeForward func()
	mu           sync.Mutex
	activeCancel context.CancelFunc
	closed       bool
}

func openOracle(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := profile.Port
	if port <= 0 {
		port = 1521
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

	service := strings.TrimSpace(profile.Database)
	opts := map[string]string{
		"CONNECTION TIMEOUT": "15",
	}
	for k, v := range profile.Params {
		kl := strings.ToLower(strings.TrimSpace(k))
		switch kl {
		case "sid":
			opts["SID"] = v
			if service == "" {
				service = ""
			}
		case "service_name", "service":
			service = v
		case "role", "dba_privilege":
			opts["DBA PRIVILEGE"] = strings.ToUpper(strings.TrimSpace(v))
		default:
			opts[k] = v
		}
	}
	// 未指定 SID 且未填服务名时默认使用常见 ORCL / FREEPDB1（支持 SID= 语法）
	if service == "" && opts["SID"] == "" {
		service = "ORCL"
	}
	if strings.HasPrefix(strings.ToUpper(service), "SID:") {
		opts["SID"] = strings.TrimSpace(service[4:])
		service = ""
	}
	if profile.SSL != nil && profile.SSL.Mode != "" && profile.SSL.Mode != core.SSLDisable {
		opts["SSL"] = "enable"
		if profile.SSL.Mode == core.SSLPrefer || profile.SSL.Mode == core.SSLRequire {
			opts["SSL VERIFY"] = "false"
		} else {
			opts["SSL VERIFY"] = "true"
		}
	}

	dsn := go_ora.BuildUrl(dialHost, dialPort, service, profile.Username, profile.Password, opts)
	db, err := sql.Open("oracle", dsn)
	if err != nil {
		if closeForward != nil {
			closeForward()
		}
		if tunnel != nil {
			_ = tunnel.Close()
		}
		return nil, core.NewError(core.CodeConnFailed, "初始化 Oracle 驱动失败: "+err.Error(), err)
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
		return nil, mapOracleError(err, "连接 Oracle 失败")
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
		return nil, mapOracleError(err, "Oracle 连通性校验失败")
	}

	return &oracleConn{
		dialect:      profile.Driver,
		db:           db,
		conn:         sc,
		tunnel:       tunnel,
		closeForward: closeForward,
	}, nil
}

func (c *oracleConn) Dialect() core.DialectId { return c.dialect }

func (c *oracleConn) Capabilities() core.Capabilities {
	caps := core.DefaultCapabilities()
	caps.RoutineDebugMode = "native"
	caps.RoutineOutput = true
	return caps
}

func (c *oracleConn) Ping(ctx context.Context) error {
	return mapOracleError(c.conn.PingContext(ctx), "Oracle Ping 失败")
}

func (c *oracleConn) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := c.conn.QueryRowContext(ctx, "SELECT BANNER FROM V$VERSION WHERE ROWNUM = 1").Scan(&ver); err == nil && strings.TrimSpace(ver) != "" {
		return strings.TrimSpace(ver), nil
	}
	if err := c.conn.QueryRowContext(ctx, "SELECT VERSION FROM PRODUCT_COMPONENT_VERSION WHERE ROWNUM = 1").Scan(&ver); err == nil && strings.TrimSpace(ver) != "" {
		return "Oracle " + strings.TrimSpace(ver), nil
	}
	return "Oracle (go-ora)", nil
}

func (c *oracleConn) Query(ctx context.Context, sqlText string, args ...any) (Cursor, error) {
	qCtx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	c.activeCancel = cancel
	c.mu.Unlock()
	rows, err := c.conn.QueryContext(qCtx, sqlText, args...)
	if err != nil {
		cancel()
		return nil, mapOracleError(err, "Oracle 查询失败")
	}
	return newSQLCursor(rows, decodeOracleValue, func(e error) error {
		return mapOracleError(e, "读取 Oracle 结果集失败")
	}, func() {
		cancel()
		c.mu.Lock()
		c.activeCancel = nil
		c.mu.Unlock()
	})
}

func (c *oracleConn) SwitchDatabase(ctx context.Context, database string) error {
	db := strings.TrimSpace(database)
	if db == "" {
		return nil
	}
	_, err := c.conn.ExecContext(ctx, fmt.Sprintf(`ALTER SESSION SET CURRENT_SCHEMA = "%s"`, strings.ReplaceAll(db, `"`, `""`)))
	return mapOracleError(err, "Oracle 切换当前模式失败")
}

func (c *oracleConn) Cancel(_ context.Context) error {
	c.mu.Lock()
	fn := c.activeCancel
	c.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}

func (c *oracleConn) Exec(ctx context.Context, sqlText string, args ...any) (ExecResult, error) {
	res, err := c.conn.ExecContext(ctx, sqlText, args...)
	if err != nil {
		return ExecResult{}, mapOracleError(err, "Oracle 执行语句失败")
	}
	aff, _ := res.RowsAffected()
	return ExecResult{AffectedRows: aff}, nil
}

func (c *oracleConn) ExecPlain(ctx context.Context, sqlText string) (ExecResult, error) {
	return c.Exec(ctx, sqlText)
}

// EnableDBMSOutput 启用当前 Oracle 会话的 DBMS_OUTPUT 缓冲区
func (c *oracleConn) EnableDBMSOutput(ctx context.Context) error {
	_, err := c.conn.ExecContext(ctx, "BEGIN DBMS_OUTPUT.ENABLE(1000000); END;")
	return err
}

// DrainDBMSOutput 排干并返回当前会话缓冲区内的所有 DBMS_OUTPUT 日志行
func (c *oracleConn) DrainDBMSOutput(ctx context.Context, maxLines int) ([]string, error) {
	if maxLines <= 0 {
		maxLines = 1000
	}
	out := make([]string, 0)
	for len(out) < maxLines {
		var line string
		var status int64
		_, err := c.conn.ExecContext(ctx,
			"BEGIN DBMS_OUTPUT.GET_LINE(:1, :2); END;",
			go_ora.Out{Dest: &line, Size: 32767},
			go_ora.Out{Dest: &status},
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

func (c *oracleConn) Close() error {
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

func decodeOracleValue(col ColumnMeta, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	upper := strings.ToUpper(col.NativeType)
	switch v := raw.(type) {
	case go_ora.Clob:
		if !v.Valid {
			return core.NullValue()
		}
		return core.TextValue(v.String)
	case *go_ora.Clob:
		if v == nil || !v.Valid {
			return core.NullValue()
		}
		return core.TextValue(v.String)
	case go_ora.NClob:
		if !v.Valid {
			return core.NullValue()
		}
		return core.TextValue(v.String)
	case go_ora.Blob:
		if !v.Valid {
			return core.NullValue()
		}
		cp := append([]byte(nil), v.Data...)
		return core.BytesValue(cp)
	case *go_ora.Blob:
		if v == nil || !v.Valid {
			return core.NullValue()
		}
		cp := append([]byte(nil), v.Data...)
		return core.BytesValue(cp)
	case go_ora.TimeStamp:
		return core.TemporalValueOf(time.Time(v).Format("2006-01-02 15:04:05.999999999"), "datetime", 0)
	case string:
		if strings.Contains(upper, "NUMBER") || isDecimalType(upper) {
			return core.DecimalValue(v)
		}
		return decodeGenericValue(col, v)
	case []byte:
		if strings.Contains(upper, "RAW") || strings.Contains(upper, "BLOB") || strings.Contains(upper, "BFILE") {
			cp := append([]byte(nil), v...)
			return core.BytesValue(cp)
		}
		return decodeGenericValue(col, v)
	default:
		return decodeGenericValue(col, raw)
	}
}

func mapOracleError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "Oracle 操作超时", err)
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	rawMsg := strings.TrimSpace(err.Error())
	line, col := parseLineColFromMessage(rawMsg)
	return &core.DbError{
		Code:       core.CodeDBServer,
		VendorCode: parseOracleVendorCode(rawMsg),
		Message:    fmt.Sprintf("%s: %s", fallback, rawMsg),
		Line:       line,
		ColNum:     col,
		Cause:      err,
	}
}
