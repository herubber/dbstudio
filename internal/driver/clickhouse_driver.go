package driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// clickhouseConn 纯 Go 零外部依赖 ClickHouse 原生 HTTP 流式驱动：
// - 采用 JSONCompactEachRowWithNamesAndTypes 实现 O(1) 内存流式逐行解码
// - 原生支持 TLS、进程内 SSH 隧道（http.Transport.DialContext）与 query_id 驱动级真取消
type clickhouseConn struct {
	dialect       core.DialectId
	baseURL       string
	username      string
	password      string
	database      string
	client        *http.Client
	tunnel        *SSHTunnel
	mu            sync.Mutex
	activeQueryID string
	closed        bool
}

func openClickHouse(ctx context.Context, profile core.ConnectionProfile) (Conn, error) {
	host := strings.TrimSpace(profile.Host)
	if host == "" {
		host = "127.0.0.1"
	}
	port := profile.Port
	if port <= 0 {
		port = 8123
	}

	tlsCfg, err := BuildTLSConfig(profile.SSL, host)
	if err != nil {
		return nil, err
	}
	tunnel, err := OpenSSHTunnel(ctx, profile.SSH)
	if err != nil {
		return nil, err
	}

	scheme := "http"
	if tlsCfg != nil {
		scheme = "https"
	}
	transport := &http.Transport{
		TLSClientConfig:       tlsCfg,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	if tunnel != nil {
		transport.DialContext = tunnel.DialContext
	} else {
		d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		transport.DialContext = d.DialContext
	}

	user := strings.TrimSpace(profile.Username)
	if user == "" {
		user = "default"
	}
	dbName := strings.TrimSpace(profile.Database)
	if dbName == "" {
		dbName = "default"
	}

	conn := &clickhouseConn{
		dialect:  profile.Driver,
		baseURL:  fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, strconv.Itoa(port))),
		username: user,
		password: profile.Password,
		database: dbName,
		client:   &http.Client{Transport: transport},
		tunnel:   tunnel,
	}
	if err := conn.Ping(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *clickhouseConn) Dialect() core.DialectId { return c.dialect }

func (c *clickhouseConn) Capabilities() core.Capabilities {
	caps := core.AnalyticReadonlyCapabilities()
	caps.StreamingCancel = true
	caps.ServerCursors = true
	return caps
}

func (c *clickhouseConn) buildURL(queryID string, includeFormat bool) string {
	q := url.Values{}
	if c.database != "" {
		q.Set("database", c.database)
	}
	if queryID != "" {
		q.Set("query_id", queryID)
	}
	if includeFormat {
		q.Set("default_format", "JSONCompactEachRowWithNamesAndTypes")
		q.Set("output_format_json_quote_64bit_integers", "1")
	}
	return c.baseURL + "/?" + q.Encode()
}

func (c *clickhouseConn) applyAuth(req *http.Request) {
	if c.username != "" {
		req.Header.Set("X-ClickHouse-User", c.username)
	}
	if c.password != "" {
		req.Header.Set("X-ClickHouse-Key", c.password)
	}
}

func (c *clickhouseConn) Ping(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/ping", nil)
	if err != nil {
		return err
	}
	c.applyAuth(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return core.NewError(core.CodeConnFailed, "连接 ClickHouse HTTP 接口失败: "+err.Error(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return core.NewError(core.CodeConnFailed, fmt.Sprintf("ClickHouse Ping 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))), nil)
	}
	// 同时验证账号密码与默认库鉴权（/ping 不验鉴权，必须走一次 SELECT 1）
	cur, err := c.Query(ctx, "SELECT 1")
	if err != nil {
		return err
	}
	_ = cur.Close()
	return nil
}

func (c *clickhouseConn) ServerVersion(ctx context.Context) (string, error) {
	cur, err := c.Query(ctx, "SELECT version()")
	if err != nil {
		return "", err
	}
	defer func() { _ = cur.Close() }()
	rows, _, err := cur.NextChunk(ctx, 1)
	if err != nil || len(rows) == 0 || len(rows[0]) == 0 {
		return "ClickHouse (HTTP)", nil
	}
	return "ClickHouse " + rows[0][0].Str, nil
}

func (c *clickhouseConn) cancelQueryID(qid string) {
	if qid == "" {
		return
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	killSQL := fmt.Sprintf("KILL QUERY WHERE query_id = '%s' ASYNC", strings.ReplaceAll(qid, "'", "''"))
	req, err := http.NewRequestWithContext(cancelCtx, http.MethodPost, c.buildURL("", false), strings.NewReader(killSQL))
	if err != nil {
		return
	}
	c.applyAuth(req)
	if resp, err := c.client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func (c *clickhouseConn) Query(ctx context.Context, sqlText string, _ ...any) (Cursor, error) {
	qid := "dbs-ch-" + uuid.NewString()[:12]
	c.mu.Lock()
	c.activeQueryID = qid
	c.mu.Unlock()
	trimmed := strings.TrimSuffix(strings.TrimSpace(sqlText), ";")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.buildURL(qid, true), strings.NewReader(trimmed))
	if err != nil {
		return nil, err
	}
	c.applyAuth(req)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			go c.cancelQueryID(qid)
			return nil, core.NewError(core.CodeCancelled, "ClickHouse 查询已取消", err)
		}
		return nil, core.NewError(core.CodeConnFailed, "请求 ClickHouse 失败: "+err.Error(), err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		return nil, &core.DbError{
			Code:    core.CodeDBServer,
			Message: strings.TrimSpace(string(body)),
		}
	}

	br := bufio.NewReaderSize(resp.Body, 64*1024)
	namesLine, err := readJSONLine(br)
	if err == io.EOF {
		// 非结果集语句（如 CREATE/INSERT/DROP）返回空 HTTP Body
		_ = resp.Body.Close()
		return &clickhouseCursor{cols: []ColumnMeta{}, closed: true, exhausted: true}, nil
	}
	if err != nil {
		_ = resp.Body.Close()
		return nil, core.NewError(core.CodeInternal, "解析 ClickHouse 列名头失败: "+err.Error(), err)
	}
	typesLine, err := readJSONLine(br)
	if err != nil {
		_ = resp.Body.Close()
		return nil, core.NewError(core.CodeInternal, "解析 ClickHouse 列类型头失败: "+err.Error(), err)
	}

	var colNames []string
	var colTypes []string
	if err := json.Unmarshal(namesLine, &colNames); err != nil {
		_ = resp.Body.Close()
		return nil, core.NewError(core.CodeInternal, "反序列化 ClickHouse 列名失败: "+err.Error(), err)
	}
	if err := json.Unmarshal(typesLine, &colTypes); err != nil {
		_ = resp.Body.Close()
		return nil, core.NewError(core.CodeInternal, "反序列化 ClickHouse 列类型失败: "+err.Error(), err)
	}

	cols := make([]ColumnMeta, len(colNames))
	for i, name := range colNames {
		nt := ""
		if i < len(colTypes) {
			nt = colTypes[i]
		}
		cols[i] = ColumnMeta{
			Name:       name,
			NativeType: nt,
			Nullable:   strings.HasPrefix(nt, "Nullable("),
		}
	}

	return &clickhouseCursor{
		conn:    c,
		queryID: qid,
		body:    resp.Body,
		reader:  br,
		cols:    cols,
	}, nil
}

func (c *clickhouseConn) Exec(ctx context.Context, sqlText string, _ ...any) (ExecResult, error) {
	qid := "dbs-ch-" + uuid.NewString()[:12]
	trimmed := strings.TrimSuffix(strings.TrimSpace(sqlText), ";")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.buildURL(qid, false), strings.NewReader(trimmed))
	if err != nil {
		return ExecResult{}, err
	}
	c.applyAuth(req)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")

	resp, err := c.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			go c.cancelQueryID(qid)
			return ExecResult{}, core.NewError(core.CodeCancelled, "ClickHouse 语句已取消", err)
		}
		return ExecResult{}, core.NewError(core.CodeConnFailed, "ClickHouse 执行失败: "+err.Error(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return ExecResult{}, &core.DbError{
			Code:    core.CodeDBServer,
			Message: strings.TrimSpace(string(body)),
		}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	// ClickHouse HTTP 响应头 X-ClickHouse-Summary 含 written_rows JSON
	var aff int64
	if sum := resp.Header.Get("X-ClickHouse-Summary"); sum != "" {
		var m map[string]string
		if json.Unmarshal([]byte(sum), &m) == nil {
			aff, _ = strconv.ParseInt(m["written_rows"], 10, 64)
		}
	}
	return ExecResult{AffectedRows: aff}, nil
}

func (c *clickhouseConn) ExecPlain(ctx context.Context, sqlText string) (ExecResult, error) {
	return c.Exec(ctx, sqlText)
}

func (c *clickhouseConn) SwitchDatabase(ctx context.Context, database string) error {
	db := strings.TrimSpace(database)
	if db == "" {
		return nil
	}
	c.mu.Lock()
	prev := c.database
	c.database = db
	c.mu.Unlock()
	cur, err := c.Query(ctx, "SELECT 1")
	if err != nil {
		c.mu.Lock()
		c.database = prev
		c.mu.Unlock()
		return err
	}
	_ = cur.Close()
	return nil
}

func (c *clickhouseConn) Cancel(_ context.Context) error {
	c.mu.Lock()
	qid := c.activeQueryID
	c.mu.Unlock()
	if qid != "" {
		c.cancelQueryID(qid)
	}
	return nil
}

func (c *clickhouseConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
	if c.tunnel != nil {
		_ = c.tunnel.Close()
	}
	return nil
}

// clickhouseCursor 流式逐行 JSONCompact 解码游标
type clickhouseCursor struct {
	conn      *clickhouseConn
	queryID   string
	body      io.ReadCloser
	reader    *bufio.Reader
	cols      []ColumnMeta
	closed    bool
	exhausted bool
}

func (cur *clickhouseCursor) Columns() []ColumnMeta         { return cur.cols }
func (cur *clickhouseCursor) Warnings() []ConversionWarning { return nil }

func (cur *clickhouseCursor) NextChunk(ctx context.Context, maxRows int) ([][]core.Value, bool, error) {
	if cur.closed || cur.exhausted {
		return nil, false, nil
	}
	if maxRows <= 0 {
		maxRows = 500
	}
	batch := make([][]core.Value, 0, min(maxRows, 1024))
	for len(batch) < maxRows {
		if err := ctx.Err(); err != nil {
			if cur.conn != nil {
				go cur.conn.cancelQueryID(cur.queryID)
			}
			_ = cur.Close()
			return batch, false, core.NewError(core.CodeCancelled, "ClickHouse 查询已取消", err)
		}
		line, err := readJSONLine(cur.reader)
		if err == io.EOF {
			cur.exhausted = true
			_ = cur.Close()
			return batch, false, nil
		}
		if err != nil {
			_ = cur.Close()
			return batch, false, core.NewError(core.CodeDBServer, "读取 ClickHouse 流式行失败: "+err.Error(), err)
		}

		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		var rawArr []any
		if err := dec.Decode(&rawArr); err != nil {
			_ = cur.Close()
			return batch, false, core.NewError(core.CodeDBServer, "解码 ClickHouse 行数据失败: "+err.Error(), err)
		}
		row := make([]core.Value, len(cur.cols))
		for i, col := range cur.cols {
			if i < len(rawArr) {
				row[i] = decodeClickHouseCell(col.NativeType, rawArr[i])
			} else {
				row[i] = core.NullValue()
			}
		}
		batch = append(batch, row)
	}
	return batch, true, nil
}

func (cur *clickhouseCursor) Close() error {
	if cur.closed {
		return nil
	}
	cur.closed = true
	if cur.body != nil {
		return cur.body.Close()
	}
	return nil
}

func readJSONLine(br *bufio.Reader) ([]byte, error) {
	for {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			return trimmed, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func unwrapCHType(nt string) string {
	s := strings.TrimSpace(nt)
	for {
		if strings.HasPrefix(s, "Nullable(") && strings.HasSuffix(s, ")") {
			s = s[len("Nullable(") : len(s)-1]
			continue
		}
		if strings.HasPrefix(s, "LowCardinality(") && strings.HasSuffix(s, ")") {
			s = s[len("LowCardinality(") : len(s)-1]
			continue
		}
		return s
	}
}

func decodeClickHouseCell(nativeType string, raw any) core.Value {
	if raw == nil {
		return core.NullValue()
	}
	base := unwrapCHType(nativeType)
	switch v := raw.(type) {
	case bool:
		return core.BoolValue(v)
	case json.Number:
		s := v.String()
		if strings.HasPrefix(base, "Decimal") {
			return core.DecimalValue(s)
		}
		if strings.HasPrefix(base, "UInt") {
			if u, err := strconv.ParseUint(s, 10, 64); err == nil {
				return core.Uint64Value(u)
			}
		}
		if strings.HasPrefix(base, "Int") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return core.Int64Value(i)
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return core.Float64Value(f)
		}
		return core.TextValue(s)
	case string:
		switch {
		case strings.HasPrefix(base, "UInt64") || strings.HasPrefix(base, "UInt128") || strings.HasPrefix(base, "UInt256"):
			if u, err := strconv.ParseUint(v, 10, 64); err == nil {
				return core.Uint64Value(u)
			}
			return core.DecimalValue(v)
		case strings.HasPrefix(base, "Int64") || strings.HasPrefix(base, "Int128") || strings.HasPrefix(base, "Int256"):
			if i, err := strconv.ParseInt(v, 10, 64); err == nil {
				return core.Int64Value(i)
			}
			return core.DecimalValue(v)
		case strings.HasPrefix(base, "Decimal"):
			return core.DecimalValue(v)
		case base == "Date" || base == "Date32":
			return core.TemporalValueOf(v, "date", 0)
		case strings.HasPrefix(base, "DateTime"):
			return core.TemporalValueOf(v, "datetime", 0)
		default:
			return core.TextValue(v)
		}
	default:
		// Array / Tuple / Map / JSON 统一渲染为紧凑 JSON 文本保留完整结构
		b, err := json.Marshal(v)
		if err != nil {
			return core.TextValue(fmt.Sprint(v))
		}
		return core.TextValue(string(b))
	}
}
