package driver

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/golang-sql/sqlexp"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

type mssqlConn struct {
	dialectId core.DialectId
	tunnel    *SSHTunnel
	db        *sql.DB
	conn      *sql.Conn
	mu        sync.Mutex
	cancelF   context.CancelFunc
	noticeMu  sync.RWMutex
	noticeFn  NoticeHandler
}

func openMSSQL(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	spec := dialect.SpecFor(profile.Driver)
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := profile.Port
	if port <= 0 {
		port = spec.DefaultPort
		if port <= 0 {
			port = 1433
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

	// 以 msdsn.Parse 获取驱动完整默认参数（含 Protocols=["tcp"]、PacketSize 等），再以强类型字段覆写
	cfg, err := msdsn.Parse("sqlserver://127.0.0.1")
	if err != nil {
		_ = tunnel.Close()
		return nil, core.NewError(core.CodeInternal, "初始化 SQL Server 配置失败", err)
	}
	cfg.Host = host
	cfg.Port = uint64(port)
	cfg.Database = profile.Database
	cfg.User = profile.Username
	cfg.Password = profile.Password
	cfg.AppName = "DBStudio"
	cfg.DialTimeout = 15 * time.Second
	cfg.DisableRetry = true // 工具类客户端禁用静默重试，防止事务或状态失真

	// SSL 模式精准映射至 TDS 加密级别
	if profile.SSL == nil || profile.SSL.Mode == "" || profile.SSL.Mode == core.SSLDisable {
		cfg.Encryption = msdsn.EncryptionDisabled
		cfg.TrustServerCertificate = true
	} else {
		cfg.TLSConfig = tlsCfg
		switch profile.SSL.Mode {
		case core.SSLPrefer:
			cfg.Encryption = msdsn.EncryptionOff
			cfg.TrustServerCertificate = true
		case core.SSLRequire:
			cfg.Encryption = msdsn.EncryptionRequired
			cfg.TrustServerCertificate = true
		case core.SSLVerifyCA, core.SSLVerifyFull:
			cfg.Encryption = msdsn.EncryptionRequired
			cfg.TrustServerCertificate = false
		}
	}

	if len(profile.Params) > 0 {
		cfg.Parameters = make(map[string]string, len(profile.Params))
		for k, v := range profile.Params {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			cfg.Parameters[k] = v
		}
	}

	connector := mssql.NewConnectorConfig(cfg)
	if tunnel != nil {
		connector.Dialer = tunnel
	}

	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		_ = tunnel.Close()
		return nil, mapMSSQLErr(err, true)
	}
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		_ = db.Close()
		_ = tunnel.Close()
		return nil, mapMSSQLErr(err, true)
	}

	return &mssqlConn{
		dialectId: profile.Driver,
		tunnel:    tunnel,
		db:        db,
		conn:      conn,
	}, nil
}

func (c *mssqlConn) Dialect() core.DialectId { return c.dialectId }

func (c *mssqlConn) SetNoticeHandler(fn NoticeHandler) {
	c.noticeMu.Lock()
	c.noticeFn = fn
	c.noticeMu.Unlock()
}

func (c *mssqlConn) Capabilities() core.Capabilities {
	caps := core.DefaultCapabilities()
	caps.RoutineDebugMode = "none"
	caps.RoutineOutput = true
	return caps
}

func (c *mssqlConn) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := c.conn.QueryRowContext(ctx, "SELECT @@VERSION").Scan(&ver); err != nil {
		return "", mapMSSQLErr(err, false)
	}
	// @@VERSION 多行，取首行精简展示
	if idx := strings.IndexByte(ver, '\n'); idx > 0 {
		ver = strings.TrimSpace(ver[:idx])
	}
	return ver, nil
}

func (c *mssqlConn) Ping(ctx context.Context) error {
	if err := c.conn.PingContext(ctx); err != nil {
		return mapMSSQLErr(err, true)
	}
	return nil
}

func (c *mssqlConn) Query(ctx context.Context, query string, args ...any) (Cursor, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)

	rows, err := c.conn.QueryContext(qctx, query, args...)
	if err != nil {
		c.clearActiveCancel()
		cancel()
		return nil, mapMSSQLErr(err, false)
	}
	return newSQLCursor(rows, decodeMSSQLCell, func(e error) error {
		return mapMSSQLErr(e, false)
	}, func() {
		c.clearActiveCancel()
		cancel()
	})
}

func (c *mssqlConn) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel()
		cancel()
	}()

	res, err := c.conn.ExecContext(qctx, query, args...)
	if err != nil {
		return ExecResult{}, mapMSSQLErr(err, false)
	}
	affected, _ := res.RowsAffected()
	return ExecResult{AffectedRows: affected}, nil
}

func (c *mssqlConn) ExecPlain(ctx context.Context, query string) (ExecResult, error) {
	// 无参 ExecContext 在 go-mssqldb 中走原生 TDS SQLBatch（非 sp_executesql），完美支持事务/#临时表/DDL/SET SHOWPLAN
	return c.Exec(ctx, query)
}

// QueryMulti 专为 T-SQL 存储过程 EXEC 设计：使用 sqlexp.ReturnMessage 捕获全部结果集、PRINT 消息与受影响行数
func (c *mssqlConn) QueryMulti(ctx context.Context, query string, maxRowsPerSet int) ([]ResultSetData, int64, []ServerNotice, error) {
	if maxRowsPerSet <= 0 {
		maxRowsPerSet = 500
	}
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel()
		cancel()
	}()

	var retMsg sqlexp.ReturnMessage
	rows, err := c.conn.QueryContext(qctx, query, &retMsg)
	if err != nil {
		return nil, 0, nil, mapMSSQLErr(err, false)
	}
	defer func() { _ = rows.Close() }()

	c.noticeMu.RLock()
	noticeFn := c.noticeFn
	c.noticeMu.RUnlock()

	sets := make([]ResultSetData, 0)
	notices := make([]ServerNotice, 0)
	var affected int64

	for {
		msg := retMsg.Message(qctx)
		if msg == nil {
			break
		}
		switch m := msg.(type) {
		case sqlexp.MsgNotice:
			msgText := ""
			lineNo := 0
			if m.Message != nil {
				if me, ok := m.Message.(mssql.Error); ok {
					msgText = me.Message
					lineNo = int(me.LineNo)
				} else {
					msgText = m.Message.String()
				}
			}
			n := ServerNotice{
				Severity: "PRINT",
				Message:  msgText,
				Line:     lineNo,
			}
			notices = append(notices, n)
			if noticeFn != nil {
				noticeFn(n)
			}
		case sqlexp.MsgRowsAffected:
			affected += m.Count
		case sqlexp.MsgNextResultSet:
			colTypes, ctErr := rows.ColumnTypes()
			if ctErr == nil && len(colTypes) > 0 {
				rs, readErr := drainSQLResultSet(rows, colTypes, decodeMSSQLCell, maxRowsPerSet)
				if readErr != nil {
					return sets, affected, notices, mapMSSQLErr(readErr, false)
				}
				sets = append(sets, rs)
			}
		case sqlexp.MsgError:
			return sets, affected, notices, mapMSSQLErr(m.Error, false)
		}
	}
	if err := rows.Err(); err != nil {
		return sets, affected, notices, mapMSSQLErr(err, false)
	}
	return sets, affected, notices, nil
}

func (c *mssqlConn) SwitchDatabase(ctx context.Context, database string) error {
	sqlStmt := dialect.SpecFor(c.dialectId).SwitchDatabaseSQL(database)
	if sqlStmt == "" {
		return core.NewError(core.CodeUnsupported, "当前方言不支持连接内切库", nil)
	}
	_, err := c.ExecPlain(ctx, sqlStmt)
	return err
}

// Cancel 触发活跃查询 context 取消，go-mssqldb 原生向服务端发送 TDS Attention 并排干响应，连接可复用
func (c *mssqlConn) Cancel(_ context.Context) error {
	c.mu.Lock()
	activeCancel := c.cancelF
	c.mu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}
	return nil
}

func (c *mssqlConn) Close() error {
	_ = c.Cancel(context.Background())
	err1 := c.conn.Close()
	err2 := c.db.Close()
	err3 := c.tunnel.Close()
	return errors.Join(err1, err2, err3)
}

func (c *mssqlConn) setActiveCancel(fn context.CancelFunc) {
	c.mu.Lock()
	c.cancelF = fn
	c.mu.Unlock()
}

func (c *mssqlConn) clearActiveCancel() {
	c.mu.Lock()
	c.cancelF = nil
	c.mu.Unlock()
}

func decodeMSSQLCell(col ColumnMeta, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	upperType := strings.ToUpper(col.NativeType)
	if upperType == "UNIQUEIDENTIFIER" {
		if b, ok := raw.([]byte); ok && len(b) == 16 {
			var uid mssql.UniqueIdentifier
			copy(uid[:], b)
			return core.TextValue(uid.String())
		}
	}
	return decodeGenericValue(col, raw)
}

func mapMSSQLErr(err error, connecting bool) error {
	if err == nil {
		return nil
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "SQL Server 查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "SQL Server 操作超时", err)
	}
	// 严格保留 SQL Server 服务端错误码（如 5030 独占锁失败、2627 主键冲突、547 外键冲突），绝不误报成连接失败
	var msErr mssql.Error
	if errors.As(err, &msErr) {
		diags := make([]core.CompileDiagnostic, 0, len(msErr.All))
		for _, sub := range msErr.All {
			diags = append(diags, core.CompileDiagnostic{
				Line:     int(sub.LineNo),
				Severity: "error",
				Code:     strings.TrimSpace(sub.ProcName),
				Message:  sub.Message,
			})
		}
		return &core.DbError{
			Code:          core.CodeDBServer,
			VendorCode:    int(msErr.Number),
			Message:       msErr.Message,
			Detail:        msErr.ProcName,
			Line:          int(msErr.LineNo),
			CompileErrors: diags,
			Cause:         err,
		}
	}
	if connecting {
		return core.NewError(core.CodeConnFailed, "连接 SQL Server 失败: "+err.Error(), err)
	}
	return core.NewError(core.CodeDBServer, err.Error(), err)
}
