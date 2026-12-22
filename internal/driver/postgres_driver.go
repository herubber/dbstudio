package driver

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

type postgresConn struct {
	dialectId core.DialectId
	conn      *pgx.Conn
	tunnel    *SSHTunnel
	oidNames  map[uint32]string // 国产 PG 系（Kingbase/openGauss 等）扩展类型 OID → typname 映射
	mu        sync.Mutex
	cancelF   context.CancelFunc
	noticeMu  sync.RWMutex
	noticeFn  NoticeHandler
}

func openPostgres(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	spec := dialect.SpecFor(profile.Driver)
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := profile.Port
	if port <= 0 {
		port = spec.DefaultPort
		if port <= 0 {
			port = 5432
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

	cfg, err := pgx.ParseConfig("")
	if err != nil {
		_ = tunnel.Close()
		return nil, core.NewError(core.CodeInternal, "初始化 PG 配置失败", err)
	}
	// 清空 pgx.ParseConfig("") 默认附带的 localhost:5432 Fallbacks，防止远程库连不通时错误回退拨号本机 5432 端口
	cfg.Fallbacks = nil
	cfg.Host = host
	cfg.Port = uint16(port)
	cfg.User = profile.Username
	cfg.Password = profile.Password
	cfg.Database = strings.TrimSpace(profile.Database)
	if cfg.Database == "" && len(spec.MaintenanceDatabases) > 0 {
		cfg.Database = spec.MaintenanceDatabases[0]
	}
	cfg.ConnectTimeout = 15 * time.Second
	// 默认采用 SimpleProtocol 兼容老版 PG 9.6、KingbaseES V8R6 及各类国产 PG 兼容代理（含 PGBouncer）
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	if profile.SSL != nil && profile.SSL.Mode != "" && profile.SSL.Mode != core.SSLDisable {
		cfg.TLSConfig = tlsCfg
		if profile.SSL.Mode == core.SSLPrefer {
			// Prefer 模式：TLS 握手失败时允许降级明文
			plainFallback := cfg.Config.Copy()
			plainFallback.TLSConfig = nil
			cfg.Fallbacks = []*pgconn.FallbackConfig{{
				Host:      cfg.Host,
				Port:      cfg.Port,
				TLSConfig: nil,
			}}
			_ = plainFallback
		}
	} else {
		cfg.TLSConfig = nil
	}

	if tunnel != nil {
		cfg.DialFunc = tunnel.DialContext
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["application_name"] = "DBStudio"
	for k, v := range profile.Params {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		cfg.RuntimeParams[k] = v
	}

	pgc := &postgresConn{
		dialectId: profile.Driver,
		tunnel:    tunnel,
		oidNames:  make(map[uint32]string),
	}
	// 注册服务端 NOTICE/INFO/DEBUG/WARNING 实时回调，用于过程运行日志与调试输出
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		if n == nil {
			return
		}
		pgc.noticeMu.RLock()
		fn := pgc.noticeFn
		pgc.noticeMu.RUnlock()
		if fn == nil {
			return
		}
		msg, _ := decodePGText(n.Message)
		detail, _ := decodePGText(n.Detail)
		where, _ := decodePGText(n.Where)
		line, _ := parseLineColFromMessage(where, msg)
		fn(ServerNotice{
			Severity: n.Severity,
			Code:     n.Code,
			Message:  msg,
			Detail:   detail,
			Where:    where,
			Line:     line,
		})
	}

	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		_ = tunnel.Close()
		return nil, mapPGErr(err, true)
	}
	pgc.conn = conn
	// 国产 PG 系（KingbaseES/openGauss/Vastbase 等）常为 Oracle 兼容类型分配自定义 OID，
	// 建连时轻量预热系统扩展类型表，使列元信息与 9 态解码 100% 精准。
	if profile.Driver != core.DialectPostgres {
		pgc.loadCustomOIDs(ctx)
	}
	return pgc, nil
}

func (c *postgresConn) loadCustomOIDs(ctx context.Context) {
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := c.conn.Query(qctx, `
		SELECT oid, typname FROM pg_catalog.pg_type
		WHERE typname IN (
			'date', 'time', 'timetz', 'timestamp', 'timestamptz', 'datetime', 'smalldatetime',
			'oradate', 'dsinterval', 'yminterval', 'number', 'numeric', 'decimal', 'money',
			'tinyint', 'int1', 'bit', 'blob', 'clob', 'raw', 'bytea', 'bfile'
		)
	`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		raws := rows.RawValues()
		if len(raws) < 2 || raws[0] == nil || raws[1] == nil {
			continue
		}
		if oid, parseErr := strconv.ParseUint(string(raws[0]), 10, 32); parseErr == nil {
			c.oidNames[uint32(oid)] = strings.ToLower(string(raws[1]))
		}
	}
}

func (c *postgresConn) Dialect() core.DialectId { return c.dialectId }

func (c *postgresConn) SetNoticeHandler(fn NoticeHandler) {
	c.noticeMu.Lock()
	c.noticeFn = fn
	c.noticeMu.Unlock()
}

func (c *postgresConn) Capabilities() core.Capabilities {
	caps := core.DefaultCapabilities()
	caps.RoutineDebugMode = "native"
	caps.RoutineOutput = true
	return caps
}

func (c *postgresConn) ServerVersion(ctx context.Context) (string, error) {
	var ver string
	if err := c.conn.QueryRow(ctx, "SELECT version()").Scan(&ver); err != nil {
		return "", mapPGErr(err, false)
	}
	return ver, nil
}

func (c *postgresConn) Ping(ctx context.Context) error {
	if err := c.conn.Ping(ctx); err != nil {
		return mapPGErr(err, true)
	}
	return nil
}

func (c *postgresConn) Query(ctx context.Context, query string, args ...any) (Cursor, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)

	var (
		rows pgx.Rows
		err  error
	)
	if len(args) > 0 {
		// 带参数查询自动切换扩展协议
		rows, err = c.conn.Query(qctx, query, append([]any{pgx.QueryExecModeExec}, args...)...)
	} else {
		rows, err = c.conn.Query(qctx, query)
	}
	if err != nil {
		c.clearActiveCancel()
		cancel()
		return nil, mapPGErr(err, false)
	}

	return newPGCursor(rows, c.conn.TypeMap(), c.oidNames, func() {
		c.clearActiveCancel()
		cancel()
	}), nil
}

func (c *postgresConn) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel()
		cancel()
	}()

	var (
		tag pgconn.CommandTag
		err error
	)
	if len(args) > 0 {
		tag, err = c.conn.Exec(qctx, query, append([]any{pgx.QueryExecModeExec}, args...)...)
	} else {
		tag, err = c.conn.Exec(qctx, query)
	}
	if err != nil {
		return ExecResult{}, mapPGErr(err, false)
	}
	return ExecResult{AffectedRows: tag.RowsAffected()}, nil
}

func (c *postgresConn) ExecPlain(ctx context.Context, query string) (ExecResult, error) {
	qctx, cancel := context.WithCancel(ctx)
	c.setActiveCancel(cancel)
	defer func() {
		c.clearActiveCancel()
		cancel()
	}()

	results, err := c.conn.PgConn().Exec(qctx, query).ReadAll()
	if err != nil {
		return ExecResult{}, mapPGErr(err, false)
	}
	var total int64
	for _, r := range results {
		total += r.CommandTag.RowsAffected()
	}
	return ExecResult{AffectedRows: total}, nil
}

func (c *postgresConn) SwitchDatabase(_ context.Context, _ string) error {
	// PostgreSQL / KingbaseES 协议不支持单物理连接内切库，由 SessionManager 透明重开会话完成
	return core.NewError(core.CodeUnsupported, "PostgreSQL 族不支持单连接内切库，请通过会话层重连切换", nil)
}

// Cancel 发送 PG 协议级 CancelRequest（自动复用 ConnConfig.DialFunc/SSH 隧道），不阻塞会话锁；
// 注意：CancelRequest 成功后服务端会返回 57014 且保持原物理连接健康可复用，切勿同时取消客户端 ctx（否则 pgx 会直接关闭底层连接）。
func (c *postgresConn) Cancel(ctx context.Context) error {
	cancelCtx, cancelTimeout := context.WithTimeout(ctx, 5*time.Second)
	defer cancelTimeout()
	if err := c.conn.PgConn().CancelRequest(cancelCtx); err == nil {
		return nil
	}

	c.mu.Lock()
	activeCancel := c.cancelF
	c.mu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}
	return nil
}

func (c *postgresConn) Close() error {
	c.mu.Lock()
	activeCancel := c.cancelF
	c.cancelF = nil
	c.mu.Unlock()
	if activeCancel != nil {
		activeCancel()
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err1 := c.conn.Close(closeCtx)
	err2 := c.tunnel.Close()
	return errors.Join(err1, err2)
}

func (c *postgresConn) setActiveCancel(fn context.CancelFunc) {
	c.mu.Lock()
	c.cancelF = fn
	c.mu.Unlock()
}

func (c *postgresConn) clearActiveCancel() {
	c.mu.Lock()
	c.cancelF = nil
	c.mu.Unlock()
}

// ---- PG 流式游标（精确保留 NUMERIC、±infinity 时间哨兵、bytea 与未知类型原文） ----

type pgCursor struct {
	rows      pgx.Rows
	cols      []ColumnMeta
	oids      []uint32
	onClose   func()
	warnings  []ConversionWarning
	closed    bool
	exhausted bool
}

func newPGCursor(rows pgx.Rows, tm *pgtype.Map, customOIDs map[uint32]string, onClose func()) *pgCursor {
	fds := rows.FieldDescriptions()
	cols := make([]ColumnMeta, len(fds))
	oids := make([]uint32, len(fds))
	for i, fd := range fds {
		oids[i] = fd.DataTypeOID
		typeName := fmt.Sprintf("oid(%d)", fd.DataTypeOID)
		if dt, ok := tm.TypeForOID(fd.DataTypeOID); ok {
			typeName = dt.Name
		} else if name, ok := customOIDs[fd.DataTypeOID]; ok {
			typeName = name
		}
		cols[i] = ColumnMeta{
			Name:       fd.Name,
			NativeType: typeName,
			Nullable:   true,
		}
	}
	return &pgCursor{
		rows:    rows,
		cols:    cols,
		oids:    oids,
		onClose: onClose,
	}
}

func (c *pgCursor) Columns() []ColumnMeta { return c.cols }

func (c *pgCursor) Warnings() []ConversionWarning { return c.warnings }

func (c *pgCursor) NextChunk(ctx context.Context, maxRows int) ([][]core.Value, bool, error) {
	if c.closed || c.exhausted {
		return nil, false, nil
	}
	if maxRows <= 0 {
		maxRows = 500
	}

	batch := make([][]core.Value, 0, min(maxRows, 1024))
	for len(batch) < maxRows {
		if err := ctx.Err(); err != nil {
			_ = c.Close()
			return batch, false, core.NewError(core.CodeCancelled, "PostgreSQL 查询已取消", err)
		}
		if !c.rows.Next() {
			c.exhausted = true
			if err := c.rows.Err(); err != nil {
				_ = c.Close()
				return batch, false, mapPGErr(err, false)
			}
			_ = c.Close()
			return batch, false, nil
		}

		// 直接读取原始字段字节（SimpleProtocol 下恒为精确文本格式，扩展协议亦可安全回退）
		rawVals := c.rows.RawValues()
		row := make([]core.Value, len(c.cols))
		for i := range c.cols {
			var raw []byte
			if i < len(rawVals) {
				raw = rawVals[i]
			}
			if raw == nil {
				row[i] = core.NullValue()
				continue
			}
			row[i] = decodePGField(c.oids[i], c.cols[i].NativeType, raw)
		}
		batch = append(batch, row)
	}
	return batch, true, nil
}

func (c *pgCursor) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	c.rows.Close()
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}

// decodePGField 按 PG OID 将文本协议原始字节无损映射为 9 态 core.Value
func decodePGField(oid uint32, nativeType string, raw []byte) core.Value {
	if oid == pgtype.ByteaOID {
		// PG hex 格式：\x4142...
		if len(raw) >= 2 && raw[0] == '\\' && (raw[1] == 'x' || raw[1] == 'X') {
			decoded := make([]byte, (len(raw)-2)/2)
			if _, err := fmt.Sscanf(string(raw[2:]), "%x", &decoded); err == nil {
				return core.BytesValue(decoded)
			}
		}
		cp := make([]byte, len(raw))
		copy(cp, raw)
		return core.BytesValue(cp)
	}

	s := string(raw)
	switch oid {
	case pgtype.BoolOID:
		return core.BoolValue(s == "t" || s == "true" || s == "1")
	case pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.OIDOID:
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return core.Int64Value(v)
		}
		return core.TextValue(s)
	case pgtype.Float4OID, pgtype.Float8OID:
		switch strings.ToLower(s) {
		case "nan":
			return core.Float64Value(math.NaN())
		case "infinity", "+infinity":
			return core.Float64Value(math.Inf(1))
		case "-infinity":
			return core.Float64Value(math.Inf(-1))
		default:
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return core.Float64Value(f)
			}
			return core.TextValue(s)
		}
	case pgtype.NumericOID:
		return core.DecimalValue(s)
	case pgtype.DateOID:
		return core.TemporalValueOf(s, "date", parsePGSentinel(s))
	case pgtype.TimeOID, pgtype.TimetzOID:
		return core.TemporalValueOf(s, "time", 0)
	case pgtype.TimestampOID:
		return core.TemporalValueOf(s, "datetime", parsePGSentinel(s))
	case pgtype.TimestamptzOID:
		return core.TemporalValueOf(s, "timestamptz", parsePGSentinel(s))
	case pgtype.IntervalOID:
		return core.TemporalValueOf(s, "interval", 0)
	case pgtype.InetOID, pgtype.CIDROID:
		if p, err := netip.ParsePrefix(s); err == nil {
			return core.TextValue(p.String())
		}
		return core.TextValue(s)
	default:
		// 兼容 KingbaseES / openGauss / Vastbase 等国产 PG 扩展 OID 类型名
		lower := strings.ToLower(nativeType)
		switch {
		case lower == "date" || lower == "oradate":
			return core.TemporalValueOf(s, "date", parsePGSentinel(s))
		case lower == "time" || lower == "timetz":
			return core.TemporalValueOf(s, "time", 0)
		case lower == "timestamptz" || strings.Contains(lower, "timestamptz"):
			return core.TemporalValueOf(s, "timestamptz", parsePGSentinel(s))
		case strings.Contains(lower, "timestamp") || strings.Contains(lower, "datetime"):
			return core.TemporalValueOf(s, "datetime", parsePGSentinel(s))
		case strings.Contains(lower, "interval"):
			return core.TemporalValueOf(s, "interval", 0)
		case lower == "number" || lower == "numeric" || lower == "decimal" || strings.Contains(lower, "money"):
			return core.DecimalValue(s)
		case lower == "tinyint" || lower == "int1":
			if v, err := strconv.ParseInt(s, 10, 64); err == nil {
				return core.Int64Value(v)
			}
			return core.TextValue(s)
		case lower == "blob" || lower == "raw" || lower == "bytea":
			if len(raw) >= 2 && raw[0] == '\\' && (raw[1] == 'x' || raw[1] == 'X') {
				decoded := make([]byte, (len(raw)-2)/2)
				if _, err := fmt.Sscanf(string(raw[2:]), "%x", &decoded); err == nil {
					return core.BytesValue(decoded)
				}
			}
			cp := make([]byte, len(raw))
			copy(cp, raw)
			return core.BytesValue(cp)
		default:
			return core.TextValue(s)
		}
	}
}

func parsePGSentinel(s string) int8 {
	lower := strings.ToLower(strings.TrimSpace(s))
	switch lower {
	case "-infinity":
		return -1
	case "infinity", "+infinity":
		return 1
	default:
		return 0
	}
}

// decodePGText 自动将国产 PG 系（KingbaseES / openGauss）在认证阶段返回的 GBK/GB18030 字节无损转为 UTF-8
func decodePGText(s string) (string, bool) {
	if s == "" || (utf8.ValidString(s) && !strings.ContainsRune(s, '\uFFFD')) {
		return s, false
	}
	if !utf8.ValidString(s) {
		if decoded, err := simplifiedchinese.GB18030.NewDecoder().String(s); err == nil && utf8.ValidString(decoded) && !strings.ContainsRune(decoded, '\uFFFD') {
			return decoded, true
		}
	}
	return s, true
}

func mapPGErr(err error, connecting bool) error {
	if err == nil {
		return nil
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "PostgreSQL 查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "PostgreSQL 操作超时", err)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		code := core.CodeDBServer
		retryable := false
		switch pgErr.Code {
		case "57014": // query_canceled
			code = core.CodeCancelled
		case "25P02": // in_failed_sql_transaction
			code = core.CodeTxAborted
			retryable = false
		}
		msg, wasNonUTF8 := decodePGText(pgErr.Message)
		detail, _ := decodePGText(pgErr.Detail)
		hint, _ := decodePGText(pgErr.Hint)
		where, _ := decodePGText(pgErr.Where)
		line, col := parseLineColFromMessage(where, detail, msg)
		stillSuspect := !utf8.ValidString(msg) || strings.ContainsRune(msg, '\uFFFD')
		if stillSuspect && hint == "" {
			hint = "检测到非 UTF-8 错误字符（国产 PG 系服务端认证阶段可能返回 GBK 编码）"
		}
		return &core.DbError{
			Code:            code,
			SQLState:        pgErr.Code,
			Message:         msg,
			Detail:          detail,
			Hint:            hint,
			Schema:          pgErr.SchemaName,
			Table:           pgErr.TableName,
			Column:          pgErr.ColumnName,
			Constraint:      pgErr.ConstraintName,
			Line:            line,
			ColNum:          col,
			Position:        int(pgErr.Position),
			Where:           where,
			EncodingSuspect: wasNonUTF8 && stillSuspect,
			Retryable:       retryable,
			Cause:           err,
		}
	}

	rawMsg, wasNonUTF8 := decodePGText(err.Error())
	stillSuspect := !utf8.ValidString(rawMsg) || strings.ContainsRune(rawMsg, '\uFFFD')
	if connecting {
		e := core.NewError(core.CodeConnFailed, "连接 PostgreSQL/国产 PG 库失败: "+rawMsg, err)
		e.EncodingSuspect = wasNonUTF8 && stillSuspect
		if stillSuspect {
			e.Hint = "服务端返回消息含不可解码字节（可能为 GBK 编码认证拒登，请核对用户名/密码/库名）"
		}
		return e
	}
	return core.NewError(core.CodeDBServer, rawMsg, err)
}
