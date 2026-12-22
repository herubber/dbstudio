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

	"github.com/go-sql-driver/mysql"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

type mysqlConn struct {
	dialectId core.DialectId
	cfg       *mysql.Config
	tunnel    *SSHTunnel
	db        *sql.DB
	conn      *sql.Conn
	connID    uint64 // MySQL 服务端 CONNECTION_ID()，用于真取消 KILL QUERY
	mu        sync.Mutex
	cancelF   context.CancelFunc
}

func openMySQL(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	spec := dialect.SpecFor(profile.Driver)
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := profile.Port
	if port <= 0 {
		port = spec.DefaultPort
		if port <= 0 {
			port = 3306
		}
	}

	tunnel, err := OpenSSHTunnel(ctx, profile.SSH)
	if err != nil {
		return nil, err
	}

	tlsCfg, err := BuildTLSConfig(profile.SSL, host)
	if err != nil {
		_ = tunnel.Close()
		return nil, err
	}

	cfg := mysql.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(host, strconv.Itoa(port))
	cfg.User = profile.Username
	cfg.Passwd = profile.Password
	cfg.DBName = profile.Database
	cfg.AllowNativePasswords = true
	cfg.AllowCleartextPasswords = true
	cfg.ParseTime = false // 保持原始时间串无损进 Temporal，避免驱动时区错位
	cfg.Timeout = 15 * time.Second
	cfg.CheckConnLiveness = true

	if tlsCfg != nil {
		cfg.TLS = tlsCfg
		if profile.SSL != nil && profile.SSL.Mode == core.SSLPrefer {
			cfg.AllowFallbackToPlaintext = true
		}
	}
	if tunnel != nil {
		cfg.DialFunc = tunnel.DialContext
	}
	if len(profile.Params) > 0 {
		cfg.Params = make(map[string]string, len(profile.Params))
		for k, v := range profile.Params {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			cfg.Params[k] = v
		}
	}

	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		_ = tunnel.Close()
		return nil, core.NewError(core.CodeBadRequest, "构建 MySQL 连接配置失败", err)
	}

	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		_ = tunnel.Close()
		return nil, mapMySQLErr(err, true)
	}
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		_ = db.Close()
		_ = tunnel.Close()
		return nil, mapMySQLErr(err, true)
	}

	// 记录服务端线程 ID，供后续 KILL QUERY 真取消（分析型如部分 Doris 兼容失败时忽略）
	var threadID uint64
	_ = conn.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&threadID)

	return &mysqlConn{
		dialectId: profile.Driver,
		cfg:       cfg,
		tunnel:    tunnel,
		db:        db,
		conn:      conn,
		connID:    threadID,
	}, nil
}

func (c *mysqlConn) Dialect() core.DialectId { return c.dialectId }

func (c *mysqlConn) Capabilities() core.Capabilities {
	spec := dialect.SpecFor(c.dialectId)
	if spec.AnalysisOnly {
		caps := core.AnalyticReadonlyCapabilities()
		caps.StreamingCancel = c.connID > 0
		return caps
	}
	caps := core.DefaultCapabilities()
	caps.Sequences = false
	caps.StreamingCancel = c.connID > 0
	// TiDB 不支持 MySQL 存储过程/函数；其余 MySQL/MariaDB/OceanBase/PolarDB 支持沙箱插桩单步模式
	if c.dialectId == core.DialectTiDB {
		caps.Routines = false
		caps.RoutineDebugMode = "none"
		caps.RoutineOutput = false
	} else {
		caps.RoutineDebugMode = "instrumented"
		caps.RoutineOutput = true
	}
	return caps
}

func (c *mysqlConn) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := c.conn.QueryRowContext(ctx, "SELECT VERSION()").Scan(&ver); err != nil {
		return "", mapMySQLErr(err, false)
	}
	return ver, nil
}

func (c *mysqlConn) Ping(ctx context.Context) error {
	if err := c.conn.PingContext(ctx); err != nil {
		return mapMySQLErr(err, true)
	}
	return nil
}

func (c *mysqlConn) Query(ctx context.Context, query string, args ...any) (Cursor, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)

	rows, err := c.conn.QueryContext(qctx, query, args...)
	if err != nil {
		c.clearActiveCancel()
		cancel()
		return nil, mapMySQLErr(err, false)
	}
	return newSQLCursor(rows, decodeMySQLCell, func(e error) error {
		return mapMySQLErr(e, false)
	}, func() {
		c.clearActiveCancel()
		cancel()
	})
}

func (c *mysqlConn) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel()
		cancel()
	}()

	res, err := c.conn.ExecContext(qctx, query, args...)
	if err != nil {
		return ExecResult{}, mapMySQLErr(err, false)
	}
	affected, _ := res.RowsAffected()
	lastID, _ := res.LastInsertId()
	return ExecResult{AffectedRows: affected, LastInsertID: lastID}, nil
}

func (c *mysqlConn) ExecPlain(ctx context.Context, query string) (ExecResult, error) {
	// 无参数调用在 go-sql-driver/mysql 中直接走文本 COM_QUERY 协议，支持 BEGIN/COMMIT/USE/DDL
	return c.Exec(ctx, query)
}

// QueryMulti 专为存储过程 CALL 多结果集设计：遍历全部 NextResultSet 并解码为强语义 ResultSetData
func (c *mysqlConn) QueryMulti(ctx context.Context, query string, maxRowsPerSet int) ([]ResultSetData, int64, []ServerNotice, error) {
	if maxRowsPerSet <= 0 {
		maxRowsPerSet = 500
	}
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel()
		cancel()
	}()

	rows, err := c.conn.QueryContext(qctx, query)
	if err != nil {
		return nil, 0, nil, mapMySQLErr(err, false)
	}
	defer func() { _ = rows.Close() }()

	sets := make([]ResultSetData, 0)
	for {
		colTypes, ctErr := rows.ColumnTypes()
		if ctErr != nil {
			return sets, 0, nil, mapMySQLErr(ctErr, false)
		}
		if len(colTypes) > 0 {
			rs, readErr := drainSQLResultSet(rows, colTypes, decodeMySQLCell, maxRowsPerSet)
			if readErr != nil {
				return sets, 0, nil, mapMySQLErr(readErr, false)
			}
			sets = append(sets, rs)
		}
		if !rows.NextResultSet() {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return sets, 0, nil, mapMySQLErr(err, false)
	}
	return sets, 0, nil, nil
}

func (c *mysqlConn) SwitchDatabase(ctx context.Context, database string) error {
	sqlStmt := dialect.SpecFor(c.dialectId).SwitchDatabaseSQL(database)
	if sqlStmt == "" {
		return core.NewError(core.CodeUnsupported, "当前方言不支持连接内切库", nil)
	}
	_, err := c.ExecPlain(ctx, sqlStmt)
	return err
}

// Cancel 使用同配置（复用同一 SSH 隧道）另建短连接发送 KILL QUERY <conn_id> 真取消；
// 注意：优先通过服务端 KILL QUERY 优雅中止查询（服务端会回 1317 且保持原物理连接健康可复用），
// 仅在无法发 KILL QUERY 时才取消客户端 ctx 强制断开。
func (c *mysqlConn) Cancel(ctx context.Context) error {
	if c.connID > 0 {
		killCfg := c.cfg.Clone()
		killCfg.DBName = ""
		killCfg.Timeout = 5 * time.Second
		connector, err := mysql.NewConnector(killCfg)
		if err == nil {
			killDB := sql.OpenDB(connector)
			defer func() { _ = killDB.Close() }()
			killCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if _, killErr := killDB.ExecContext(killCtx, fmt.Sprintf("KILL QUERY %d", c.connID)); killErr == nil {
				return nil
			}
		}
	}

	c.mu.Lock()
	activeCancel := c.cancelF
	c.mu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}
	return nil
}

func (c *mysqlConn) Close() error {
	c.mu.Lock()
	activeCancel := c.cancelF
	c.cancelF = nil
	c.mu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}
	err1 := c.conn.Close()
	err2 := c.db.Close()
	err3 := c.tunnel.Close()
	return errors.Join(err1, err2, err3)
}

func (c *mysqlConn) setActiveCancel(fn context.CancelFunc) {
	c.mu.Lock()
	c.cancelF = fn
	c.mu.Unlock()
}

func (c *mysqlConn) clearActiveCancel() {
	c.mu.Lock()
	c.cancelF = nil
	c.mu.Unlock()
}

func decodeMySQLCell(col ColumnMeta, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	// MySQL BIT(1) 在驱动中常以单字节 []byte 返回；长度 >1 保留为 Bytes
	if b, ok := raw.([]byte); ok && strings.EqualFold(col.NativeType, "BIT") && len(b) == 1 {
		return core.BoolValue(b[0] != 0)
	}
	return decodeGenericValue(col, raw)
}

func mapMySQLErr(err error, connecting bool) error {
	if err == nil {
		return nil
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "MySQL 查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "MySQL 操作超时", err)
	}
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		code := core.CodeDBServer
		if me.Number == 1317 { // ER_QUERY_INTERRUPTED
			code = core.CodeCancelled
		}
		line, col := parseLineColFromMessage(me.Message)
		return &core.DbError{
			Code:       code,
			VendorCode: int(me.Number),
			SQLState:   string(me.SQLState[:]),
			Message:    me.Message,
			Line:       line,
			ColNum:     col,
			Cause:      err,
		}
	}
	if connecting {
		return core.NewError(core.CodeConnFailed, "连接 MySQL 失败: "+err.Error(), err)
	}
	return core.NewError(core.CodeDBServer, err.Error(), err)
}
