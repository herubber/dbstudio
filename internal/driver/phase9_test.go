package driver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/herubber/dbstudio/internal/core"
)

// TestAll47DialectsHaveRegisteredDriver 确保全量 47 种数据库方言均有合法驱动路由（零遗漏）
func TestAll47DialectsHaveRegisteredDriver(t *testing.T) {
	reg := NewDefaultRegistry()
	for _, id := range core.AllDialects {
		reg.mu.RLock()
		_, byD := reg.byDialect[id]
		_, byF := reg.byFamily[id.Family()]
		reg.mu.RUnlock()
		if !byD && !byF {
			t.Fatalf("方言 %s (family=%s) 缺少注册驱动", id, id.Family())
		}
	}
}

// TestClickHouseHTTPStreamingDriverEndToEnd 通过本地 httptest 真实 HTTP 服务验证 ClickHouse 流式游标、9 态解码与真取消
func TestClickHouseHTTPStreamingDriverEndToEnd(t *testing.T) {
	var killed atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ping" {
			_, _ = w.Write([]byte("Ok.\n"))
			return
		}
		if r.Header.Get("X-ClickHouse-User") != "analytics" || r.Header.Get("X-ClickHouse-Key") != "secret" {
			http.Error(w, "Authentication failed", http.StatusUnauthorized)
			return
		}
		bodyBytes, _ := io.ReadAll(r.Body)
		q := strings.TrimSpace(string(bodyBytes))
		if strings.HasPrefix(strings.ToUpper(q), "KILL QUERY") {
			killed.Store(true)
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.EqualFold(q, "SELECT 1") {
			_, _ = w.Write([]byte("[\"1\"]\n[\"UInt8\"]\n[1]\n"))
			return
		}
		if strings.EqualFold(q, "SELECT version()") {
			_, _ = w.Write([]byte("[\"version()\"]\n[\"String\"]\n[\"24.8.3.1\"]\n"))
			return
		}
		if strings.HasPrefix(strings.ToUpper(q), "INSERT INTO") {
			w.Header().Set("X-ClickHouse-Summary", `{"written_rows":"2"}`)
			w.WriteHeader(http.StatusOK)
			return
		}
		// 返回包含 Int64 / UInt64 / Decimal / Nullable / Date / Array 的多类型行
		payload := strings.Join([]string{
			`["id","big_u","price","note","dt","tags"]`,
			`["Int64","UInt64","Decimal(10, 2)","Nullable(String)","Date","Array(String)"]`,
			`["1001","18446744073709551610","99.95",null,"2026-12-11",["olap","cn"]]`,
			`["1002","42","0.50","达梦与ClickHouse","2026-12-12",["fast"]]`,
		}, "\n") + "\n"
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	ctx := context.Background()

	reg := NewDefaultRegistry()
	conn, err := reg.Open(ctx, core.ConnectionProfile{
		Name:     "CH-Mock",
		Driver:   core.DialectClickHouse,
		Host:     u.Hostname(),
		Port:     port,
		Username: "analytics",
		Password: "secret",
		Database: "default",
	})
	if err != nil {
		t.Fatalf("打开 ClickHouse HTTP 连接失败: %v", err)
	}
	defer func() { _ = conn.Close() }()

	ver, err := conn.ServerVersion(ctx)
	if err != nil || !strings.Contains(ver, "24.8.3.1") {
		t.Fatalf("ClickHouse 版本串异常: ver=%q err=%v", ver, err)
	}

	cur, err := conn.Query(ctx, "SELECT * FROM events")
	if err != nil {
		t.Fatalf("ClickHouse 流式查询失败: %v", err)
	}
	defer func() { _ = cur.Close() }()

	rows, hasMore, err := cur.NextChunk(ctx, 10)
	if err != nil || hasMore || len(rows) != 2 {
		t.Fatalf("ClickHouse 流式读取异常: len=%d hasMore=%v err=%v", len(rows), hasMore, err)
	}
	if rows[0][0].Kind != core.KindInt64 || rows[0][0].I64 != 1001 {
		t.Fatalf("Int64 解码不符: %+v", rows[0][0])
	}
	if rows[0][1].Kind != core.KindUint64 || rows[0][1].U64 != 18446744073709551610 {
		t.Fatalf("UInt64 无损解码不符: %+v", rows[0][1])
	}
	if rows[0][2].Kind != core.KindDecimal || rows[0][2].Str != "99.95" {
		t.Fatalf("Decimal 无损解码不符: %+v", rows[0][2])
	}
	if rows[0][3].Kind != core.KindNull {
		t.Fatalf("Nullable NULL 解码不符: %+v", rows[0][3])
	}
	if rows[0][4].Kind != core.KindTemporal || rows[0][4].Temporal.Raw != "2026-12-11" {
		t.Fatalf("Date 解码不符: %+v", rows[0][4])
	}
	var arr []string
	if err := json.Unmarshal([]byte(rows[0][5].Str), &arr); err != nil || len(arr) != 2 {
		t.Fatalf("Array JSON 文本解码不符: %+v", rows[0][5])
	}

	res, err := conn.Exec(ctx, "INSERT INTO events VALUES (1),(2)")
	if err != nil || res.AffectedRows != 2 {
		t.Fatalf("ClickHouse Exec Summary 影响行数异常: res=%+v err=%v", res, err)
	}

	// 验证并发 Cancel 会向 ClickHouse 发出真实 KILL QUERY
	if err := conn.Cancel(ctx); err != nil || !killed.Load() {
		t.Fatalf("ClickHouse 驱动级真取消未触发 KILL QUERY: killed=%v err=%v", killed.Load(), err)
	}
}

func TestODBCBridgeProbeAndConnStringBuilder(t *testing.T) {
	st := ProbeODBC()
	if !st.Available && st.Reason == "" {
		t.Fatalf("未装 unixODBC 时 ProbeODBC 应给出清晰安装指引")
	}

	s1 := buildODBCConnString(core.ConnectionProfile{
		Host:     "MY_GBASE_DSN",
		Username: "gbasedbt",
		Password: "pw",
	})
	if !strings.Contains(s1, "DSN=MY_GBASE_DSN") || !strings.Contains(s1, "UID=gbasedbt") {
		t.Fatalf("DSN 拼接异常: %s", s1)
	}

	s2 := buildODBCConnString(core.ConnectionProfile{
		Host:     "10.0.0.8",
		Port:     9088,
		Database: "bizdb",
		Username: "u",
		Password: "p",
		Params:   map[string]string{"odbc_driver": "GBase ODBC DRIVER"},
	})
	if !strings.Contains(s2, "DRIVER={GBase ODBC DRIVER}") || !strings.Contains(s2, "SERVER=10.0.0.8") || !strings.Contains(s2, "PORT=9088") {
		t.Fatalf("DRIVER 连接串拼接异常: %s", s2)
	}
}
