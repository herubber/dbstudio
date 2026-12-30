//go:build (linux || darwin) && (amd64 || arm64 || loong64)

package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/herubber/dbstudio/internal/core"
)

// ODBC 3.x 标准 ABI 常量（零 CGO，纯 Go purego 动态弱加载 libodbc）
const (
	sqlHandleEnv  int16 = 1
	sqlHandleDbc  int16 = 2
	sqlHandleStmt int16 = 3

	sqlSuccess         int16   = 0
	sqlSuccessWithInfo int16   = 1
	sqlNoData          int16   = 100
	sqlAttrODBCVersion int32   = 200
	sqlOVODBC3         uintptr = 3
	sqlNTS             int16   = -3
	sqlDriverNoPrompt  uint16  = 0
	sqlCChar           int16   = 1
	sqlNullData        int64   = -1
	sqlDBMSName        uint16  = 17
	sqlDBMSVer         uint16  = 18
)

type odbcLib struct {
	libName       string
	allocHandle   func(handleType int16, inputHandle uintptr, outputHandle *uintptr) int16
	freeHandle    func(handleType int16, handle uintptr) int16
	setEnvAttr    func(envHandle uintptr, attr int32, value uintptr, strLen int32) int16
	driverConnect func(dbc uintptr, hwnd uintptr, inConn *byte, inLen int16, outConn *byte, outMax int16, outLen *int16, completion uint16) int16
	disconnect    func(dbc uintptr) int16
	execDirect    func(stmt uintptr, sqlText *byte, textLen int32) int16
	numResultCols func(stmt uintptr, colCount *int16) int16
	describeCol   func(stmt uintptr, colNum uint16, colName *byte, bufLen int16, nameLen *int16, dataType *int16, colSize *uint64, decDigits *int16, nullable *int16) int16
	fetch         func(stmt uintptr) int16
	getData       func(stmt uintptr, colNum uint16, targetType int16, targetVal *byte, bufLen int64, ind *int64) int16
	rowCount      func(stmt uintptr, rowCount *int64) int16
	cancel        func(stmt uintptr) int16
	getInfo       func(dbc uintptr, infoType uint16, infoVal *byte, bufLen int16, strLen *int16) int16
	getDiagRec    func(handleType int16, handle uintptr, recNum int16, sqlState *byte, nativeErr *int32, msgText *byte, bufLen int16, textLen *int16) int16
}

var (
	odbcOnce    sync.Once
	odbcLoaded  *odbcLib
	odbcLoadErr error
)

func loadODBC() (*odbcLib, error) {
	odbcOnce.Do(func() {
		candidates := []string{}
		if custom := strings.TrimSpace(os.Getenv("DBSTUDIO_ODBC_LIB")); custom != "" {
			candidates = append(candidates, custom)
		}
		if runtime.GOOS == "darwin" {
			candidates = append(candidates, "libodbc.2.dylib", "libodbc.dylib", "/opt/homebrew/lib/libodbc.dylib", "/usr/local/lib/libodbc.dylib")
		} else {
			candidates = append(candidates, "libodbc.so.2", "libodbc.so", "libodbc.so.1")
		}

		var handle uintptr
		var chosen string
		var lastErr error
		for _, name := range candidates {
			h, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if err == nil && h != 0 {
				handle = h
				chosen = name
				break
			}
			lastErr = err
		}
		if handle == 0 {
			odbcLoadErr = fmt.Errorf("未在本机检测到 unixODBC 运行库（%v）；如需连接 ODBC 驱动数据库（GBase/神通/DB2/Informix/Sybase 等），请安装 unixODBC（如 apt install unixodbc 或 yum install unixODBC）并配置对应驱动，或设置 DBSTUDIO_ODBC_LIB", lastErr)
			return
		}

		lib := &odbcLib{libName: chosen}
		purego.RegisterLibFunc(&lib.allocHandle, handle, "SQLAllocHandle")
		purego.RegisterLibFunc(&lib.freeHandle, handle, "SQLFreeHandle")
		purego.RegisterLibFunc(&lib.setEnvAttr, handle, "SQLSetEnvAttr")
		purego.RegisterLibFunc(&lib.driverConnect, handle, "SQLDriverConnect")
		purego.RegisterLibFunc(&lib.disconnect, handle, "SQLDisconnect")
		purego.RegisterLibFunc(&lib.execDirect, handle, "SQLExecDirect")
		purego.RegisterLibFunc(&lib.numResultCols, handle, "SQLNumResultCols")
		purego.RegisterLibFunc(&lib.describeCol, handle, "SQLDescribeCol")
		purego.RegisterLibFunc(&lib.fetch, handle, "SQLFetch")
		purego.RegisterLibFunc(&lib.getData, handle, "SQLGetData")
		purego.RegisterLibFunc(&lib.rowCount, handle, "SQLRowCount")
		purego.RegisterLibFunc(&lib.cancel, handle, "SQLCancel")
		purego.RegisterLibFunc(&lib.getInfo, handle, "SQLGetInfo")
		purego.RegisterLibFunc(&lib.getDiagRec, handle, "SQLGetDiagRec")
		odbcLoaded = lib
	})
	return odbcLoaded, odbcLoadErr
}

// ProbeODBC 零副作用探测当前主机是否可弱加载 unixODBC 动态库（供健康检查与单测使用）
func ProbeODBC() ODBCProbeResult {
	lib, err := loadODBC()
	if err != nil {
		return ODBCProbeResult{Available: false, Reason: err.Error()}
	}
	return ODBCProbeResult{Available: true, Library: lib.libName}
}

type odbcConn struct {
	dialect    core.DialectId
	lib        *odbcLib
	env        uintptr
	dbc        uintptr
	mu         sync.Mutex
	activeStmt uintptr
	closed     bool
}

func openODBC(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	lib, err := loadODBC()
	if err != nil {
		return nil, core.NewError(core.CodeUnsupported, err.Error(), err)
	}
	connStr := buildODBCConnString(profile)
	if strings.TrimSpace(connStr) == "" {
		return nil, core.NewError(core.CodeBadRequest, "ODBC 连接缺少 DSN 或连接串（请在主机/DSN栏填写 DSN 名或完整 DRIVER={...};SERVER=... 连接串）", nil)
	}

	var env uintptr
	if rc := lib.allocHandle(sqlHandleEnv, 0, &env); !odbcOK(rc) {
		return nil, core.NewError(core.CodeConnFailed, "分配 ODBC 环境句柄失败", nil)
	}
	if rc := lib.setEnvAttr(env, sqlAttrODBCVersion, sqlOVODBC3, 0); !odbcOK(rc) {
		lib.freeHandle(sqlHandleEnv, env)
		return nil, core.NewError(core.CodeConnFailed, "设置 ODBC 3.x 版本属性失败", nil)
	}
	var dbc uintptr
	if rc := lib.allocHandle(sqlHandleDbc, env, &dbc); !odbcOK(rc) {
		lib.freeHandle(sqlHandleEnv, env)
		return nil, core.NewError(core.CodeConnFailed, "分配 ODBC 连接句柄失败", nil)
	}

	inBytes := append([]byte(connStr), 0)
	outBuf := make([]byte, 1024)
	var outLen int16
	rc := lib.driverConnect(dbc, 0, &inBytes[0], sqlNTS, &outBuf[0], int16(len(outBuf)), &outLen, sqlDriverNoPrompt)
	runtime.KeepAlive(inBytes)
	runtime.KeepAlive(outBuf)
	if !odbcOK(rc) {
		msg := lib.diagMessage(sqlHandleDbc, dbc)
		lib.freeHandle(sqlHandleDbc, dbc)
		lib.freeHandle(sqlHandleEnv, env)
		return nil, core.NewError(core.CodeConnFailed, "ODBC 建连失败: "+msg, nil)
	}

	return &odbcConn{
		dialect: profile.Driver,
		lib:     lib,
		env:     env,
		dbc:     dbc,
	}, nil
}

func (c *odbcConn) Dialect() core.DialectId { return c.dialect }

func (c *odbcConn) Capabilities() core.Capabilities {
	caps := core.DefaultCapabilities()
	caps.Explain = false
	caps.ExplainAnalyze = false
	return caps
}

func (c *odbcConn) Ping(ctx context.Context) error {
	_, err := c.ServerVersion(ctx)
	return err
}

func (c *odbcConn) ServerVersion(_ context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return "", core.NewError(core.CodeConnFailed, "ODBC 连接已关闭", nil)
	}
	name := c.getInfoString(sqlDBMSName)
	ver := c.getInfoString(sqlDBMSVer)
	if name == "" && ver == "" {
		return "ODBC (" + c.lib.libName + ")", nil
	}
	return strings.TrimSpace(name + " " + ver), nil
}

func (c *odbcConn) getInfoString(infoType uint16) string {
	buf := make([]byte, 256)
	var outLen int16
	rc := c.lib.getInfo(c.dbc, infoType, &buf[0], int16(len(buf)), &outLen)
	runtime.KeepAlive(buf)
	if !odbcOK(rc) || outLen <= 0 {
		return ""
	}
	n := int(outLen)
	if n > len(buf) {
		n = len(buf)
	}
	return strings.TrimRight(string(buf[:n]), "\x00 ")
}

func (c *odbcConn) Query(ctx context.Context, sqlText string, _ ...any) (Cursor, error) {
	var stmt uintptr
	if rc := c.lib.allocHandle(sqlHandleStmt, c.dbc, &stmt); !odbcOK(rc) {
		return nil, core.NewError(core.CodeDBServer, "分配 ODBC 语句句柄失败", nil)
	}
	c.mu.Lock()
	c.activeStmt = stmt
	c.mu.Unlock()

	// 支持 ctx 取消触发驱动级 SQLCancel
	stopCancel := context.AfterFunc(ctx, func() {
		_ = c.lib.cancel(stmt)
	})

	sqlBytes := append([]byte(sqlText), 0)
	rc := c.lib.execDirect(stmt, &sqlBytes[0], int32(len(sqlText)))
	runtime.KeepAlive(sqlBytes)
	if !odbcOK(rc) && rc != sqlNoData {
		stopCancel()
		msg := c.lib.diagMessage(sqlHandleStmt, stmt)
		c.lib.freeHandle(sqlHandleStmt, stmt)
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, core.NewError(core.CodeCancelled, "ODBC 查询已取消", ctx.Err())
		}
		return nil, core.NewError(core.CodeDBServer, "ODBC 执行查询失败: "+msg, nil)
	}

	var colCnt int16
	c.lib.numResultCols(stmt, &colCnt)
	cols := make([]ColumnMeta, 0, max(0, int(colCnt)))
	for i := int16(1); i <= colCnt; i++ {
		nameBuf := make([]byte, 256)
		var nameLen, dataType, decDigits, nullable int16
		var colSize uint64
		c.lib.describeCol(stmt, uint16(i), &nameBuf[0], int16(len(nameBuf)), &nameLen, &dataType, &colSize, &decDigits, &nullable)
		runtime.KeepAlive(nameBuf)
		n := int(nameLen)
		if n < 0 {
			n = 0
		}
		if n > len(nameBuf) {
			n = len(nameBuf)
		}
		cols = append(cols, ColumnMeta{
			Name:       strings.TrimRight(string(nameBuf[:n]), "\x00"),
			NativeType: odbcTypeName(dataType),
			Nullable:   nullable != 0,
			Precision:  int64(colSize),
			Scale:      int64(decDigits),
		})
	}

	return &odbcCursor{
		lib:        c.lib,
		stmt:       stmt,
		cols:       cols,
		stopCancel: stopCancel,
		exhausted:  colCnt <= 0 || rc == sqlNoData,
	}, nil
}

func (c *odbcConn) Exec(ctx context.Context, sqlText string, _ ...any) (ExecResult, error) {
	var stmt uintptr
	if rc := c.lib.allocHandle(sqlHandleStmt, c.dbc, &stmt); !odbcOK(rc) {
		return ExecResult{}, core.NewError(core.CodeDBServer, "分配 ODBC 语句句柄失败", nil)
	}
	defer c.lib.freeHandle(sqlHandleStmt, stmt)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = c.lib.cancel(stmt)
	})
	defer stopCancel()

	sqlBytes := append([]byte(sqlText), 0)
	rc := c.lib.execDirect(stmt, &sqlBytes[0], int32(len(sqlText)))
	runtime.KeepAlive(sqlBytes)
	if !odbcOK(rc) && rc != sqlNoData {
		msg := c.lib.diagMessage(sqlHandleStmt, stmt)
		return ExecResult{}, core.NewError(core.CodeDBServer, "ODBC 执行失败: "+msg, nil)
	}
	var aff int64
	c.lib.rowCount(stmt, &aff)
	if aff < 0 {
		aff = 0
	}
	return ExecResult{AffectedRows: aff}, nil
}

func (c *odbcConn) ExecPlain(ctx context.Context, sqlText string) (ExecResult, error) {
	return c.Exec(ctx, sqlText)
}

func (c *odbcConn) SwitchDatabase(_ context.Context, _ string) error {
	return core.NewError(core.CodeUnsupported, "ODBC 通用连接不支持原地切库，将自动通过会话层重连切换", nil)
}

func (c *odbcConn) Cancel(_ context.Context) error {
	c.mu.Lock()
	st := c.activeStmt
	c.mu.Unlock()
	if st != 0 {
		_ = c.lib.cancel(st)
	}
	return nil
}

func (c *odbcConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.dbc != 0 {
		c.lib.disconnect(c.dbc)
		c.lib.freeHandle(sqlHandleDbc, c.dbc)
		c.dbc = 0
	}
	if c.env != 0 {
		c.lib.freeHandle(sqlHandleEnv, c.env)
		c.env = 0
	}
	return nil
}

type odbcCursor struct {
	lib        *odbcLib
	stmt       uintptr
	cols       []ColumnMeta
	stopCancel func() bool
	closed     bool
	exhausted  bool
}

func (cur *odbcCursor) Columns() []ColumnMeta         { return cur.cols }
func (cur *odbcCursor) Warnings() []ConversionWarning { return nil }

func (cur *odbcCursor) NextChunk(ctx context.Context, maxRows int) ([][]core.Value, bool, error) {
	if cur.closed || cur.exhausted {
		return nil, false, nil
	}
	if maxRows <= 0 {
		maxRows = 500
	}
	batch := make([][]core.Value, 0, min(maxRows, 1024))
	valBuf := make([]byte, 64*1024)
	for len(batch) < maxRows {
		if err := ctx.Err(); err != nil {
			_ = cur.Close()
			return batch, false, core.NewError(core.CodeCancelled, "ODBC 查询已取消", err)
		}
		rc := cur.lib.fetch(cur.stmt)
		if rc == sqlNoData {
			cur.exhausted = true
			_ = cur.Close()
			return batch, false, nil
		}
		if !odbcOK(rc) {
			msg := cur.lib.diagMessage(sqlHandleStmt, cur.stmt)
			_ = cur.Close()
			return batch, false, core.NewError(core.CodeDBServer, "ODBC 读取行失败: "+msg, nil)
		}

		row := make([]core.Value, len(cur.cols))
		for i, col := range cur.cols {
			var ind int64
			grc := cur.lib.getData(cur.stmt, uint16(i+1), sqlCChar, &valBuf[0], int64(len(valBuf)), &ind)
			runtime.KeepAlive(valBuf)
			if !odbcOK(grc) || ind == sqlNullData {
				row[i] = core.NullValue()
				continue
			}
			n := int(ind)
			if n < 0 || n >= len(valBuf) {
				n = cStringLen(valBuf)
			}
			row[i] = decodeODBCString(col.NativeType, string(valBuf[:n]))
		}
		batch = append(batch, row)
	}
	return batch, true, nil
}

func (cur *odbcCursor) Close() error {
	if cur.closed {
		return nil
	}
	cur.closed = true
	if cur.stopCancel != nil {
		cur.stopCancel()
	}
	if cur.stmt != 0 {
		cur.lib.freeHandle(sqlHandleStmt, cur.stmt)
		cur.stmt = 0
	}
	return nil
}

func (l *odbcLib) diagMessage(handleType int16, handle uintptr) string {
	state := make([]byte, 16)
	msg := make([]byte, 1024)
	var nativeErr int32
	var textLen int16
	rc := l.getDiagRec(handleType, handle, 1, &state[0], &nativeErr, &msg[0], int16(len(msg)), &textLen)
	runtime.KeepAlive(state)
	runtime.KeepAlive(msg)
	if !odbcOK(rc) {
		return "未知 ODBC 驱动错误"
	}
	n := int(textLen)
	if n < 0 || n > len(msg) {
		n = cStringLen(msg)
	}
	st := strings.TrimRight(string(state[:min(5, len(state))]), "\x00")
	return fmt.Sprintf("[%s] %s", st, strings.TrimSpace(string(msg[:n])))
}

func odbcOK(rc int16) bool {
	return rc == sqlSuccess || rc == sqlSuccessWithInfo
}

func cStringLen(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return len(b)
}

func odbcTypeName(sqlType int16) string {
	switch sqlType {
	case -5:
		return "BIGINT"
	case 4:
		return "INTEGER"
	case 5:
		return "SMALLINT"
	case -6:
		return "TINYINT"
	case 2, 3:
		return "DECIMAL"
	case 6, 7, 8:
		return "DOUBLE"
	case -7:
		return "BOOLEAN"
	case 91:
		return "DATE"
	case 92:
		return "TIME"
	case 93:
		return "TIMESTAMP"
	case -2, -3, -4:
		return "VARBINARY"
	default:
		return "VARCHAR"
	}
}

func decodeODBCString(nativeType, raw string) core.Value {
	switch nativeType {
	case "BIGINT", "INTEGER", "SMALLINT", "TINYINT":
		if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil {
			return core.Int64Value(n)
		}
	case "DECIMAL":
		return core.DecimalValue(strings.TrimSpace(raw))
	case "DOUBLE":
		if f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
			return core.Float64Value(f)
		}
	case "BOOLEAN":
		s := strings.ToLower(strings.TrimSpace(raw))
		return core.BoolValue(s == "1" || s == "true" || s == "t")
	case "DATE":
		return core.TemporalValueOf(raw, "date", 0)
	case "TIME":
		return core.TemporalValueOf(raw, "time", 0)
	case "TIMESTAMP":
		return core.TemporalValueOf(raw, "datetime", 0)
	}
	return core.TextValue(raw)
}

// 静默引用 unsafe 避免极端情况下未使用检查
var _ = unsafe.Pointer(nil)
