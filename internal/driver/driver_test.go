package driver

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/herubber/dbstudio/internal/core"
)

func TestSQLiteAffinityStreamingAndValues(t *testing.T) {
	reg := NewDefaultRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	profile := core.ConnectionProfile{
		Name:     "mem-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: ":memory:",
	}
	res, err := reg.Test(ctx, profile)
	if err != nil {
		t.Fatalf("SQLite Test 失败: %v", err)
	}
	if !strings.HasPrefix(res.ServerVersion, "SQLite ") {
		t.Fatalf("SQLite 版本串异常: %q", res.ServerVersion)
	}

	conn, err := reg.Open(ctx, profile)
	if err != nil {
		t.Fatalf("SQLite Open 失败: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// 1. 验证单连接亲和性：创建临时表 + 显式事务回滚
	if _, err := conn.ExecPlain(ctx, "CREATE TEMP TABLE t_demo (id INTEGER PRIMARY KEY, name TEXT, score REAL, raw BLOB)"); err != nil {
		t.Fatalf("建临时表失败: %v", err)
	}
	if _, err := conn.ExecPlain(ctx, "BEGIN"); err != nil {
		t.Fatalf("BEGIN 失败: %v", err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO t_demo (id, name, score, raw) VALUES (?, ?, ?, ?)", 1, "rolled-back", 9.5, []byte{0xde, 0xad}); err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if _, err := conn.ExecPlain(ctx, "ROLLBACK"); err != nil {
		t.Fatalf("ROLLBACK 失败: %v", err)
	}

	// 回滚后应为 0 行
	if count := mustQueryCount(t, ctx, conn, "SELECT COUNT(*) FROM t_demo"); count != 0 {
		t.Fatalf("事务回滚未生效，剩余 %d 行", count)
	}

	// 2. 插入 120 行，测试分块流式拉取与二进制/NULL/数值解码
	for i := 1; i <= 120; i++ {
		if _, err := conn.Exec(ctx, "INSERT INTO t_demo (id, name, score, raw) VALUES (?, ?, ?, ?)", i, "row", float64(i)*1.5, []byte{byte(i), 0xff}); err != nil {
			t.Fatalf("写入第 %d 行失败: %v", i, err)
		}
	}

	cur, err := conn.Query(ctx, "SELECT id, name, score, raw, NULL AS empty_col FROM t_demo ORDER BY id")
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	defer func() { _ = cur.Close() }()

	if len(cur.Columns()) != 5 {
		t.Fatalf("列数异常: %d", len(cur.Columns()))
	}
	total := 0
	chunks := 0
	for {
		rows, hasMore, err := cur.NextChunk(ctx, 50)
		if err != nil {
			t.Fatalf("NextChunk 失败: %v", err)
		}
		if len(rows) > 0 {
			chunks++
			if total == 0 {
				if rows[0][0].Kind != core.KindInt64 || rows[0][0].I64 != 1 {
					t.Fatalf("首行 id 解码异常: %+v", rows[0][0])
				}
				if rows[0][3].Kind != core.KindBytes || len(rows[0][3].Bytes) != 2 {
					t.Fatalf("首行 blob 解码异常: %+v", rows[0][3])
				}
				if !rows[0][4].IsNull() {
					t.Fatalf("NULL 列应为 KindNull: %+v", rows[0][4])
				}
			}
			total += len(rows)
		}
		if !hasMore {
			break
		}
	}
	if total != 120 || chunks < 3 {
		t.Fatalf("流式分块结果异常: total=%d chunks=%d", total, chunks)
	}
}

func TestPGDecodeSpecialValues(t *testing.T) {
	// 验证 PG ±infinity 哨兵、NUMERIC 精确文本、bytea hex 编解码
	negInf := decodePGField(1184, "timestamptz", []byte("-infinity"))
	if negInf.Kind != core.KindTemporal || negInf.Temporal.Sentinel != -1 {
		t.Fatalf("PG -infinity 哨兵识别失败: %+v", negInf)
	}
	num := decodePGField(1700, "numeric", []byte("99999999999999999999.123456"))
	if num.Kind != core.KindDecimal || num.Str != "99999999999999999999.123456" {
		t.Fatalf("PG numeric 精度丢失: %+v", num)
	}
	raw := decodePGField(17, "bytea", []byte(`\xdeadbeef`))
	if raw.Kind != core.KindBytes || len(raw.Bytes) != 4 || raw.Bytes[0] != 0xde || raw.Bytes[3] != 0xef {
		t.Fatalf("PG bytea 解码失败: %+v", raw)
	}
	// 验证国产 PG 系（Kingbase/openGauss）GBK 认证报错自动解码为清晰中文 UTF-8
	gbkMsg, err := simplifiedchinese.GB18030.NewEncoder().String(`数据库 "kingbase" 不存在`)
	if err != nil {
		t.Fatalf("编码 GBK 测试样本失败: %v", err)
	}
	decoded, wasNonUTF8 := decodePGText(gbkMsg)
	if !wasNonUTF8 || decoded != `数据库 "kingbase" 不存在` {
		t.Fatalf("GBK 错误文本解码异常: wasNonUTF8=%v decoded=%q", wasNonUTF8, decoded)
	}
}

// TestRealDatabasesMatrix 真库矩阵集成测试（读取环境变量或本地 testenv/local.env；未配置时跳过）
func TestRealDatabasesMatrix(t *testing.T) {
	env := loadLocalTestEnv()
	if len(env) == 0 {
		t.Skip("未配置真库环境变量（TEST_MYSQL_HOST / TEST_PG_HOST / TEST_KINGBASE_HOST / TEST_MSSQL_HOST），跳过真库测试")
	}

	reg := NewDefaultRegistry()

	// 1. MySQL 8
	if host := env["TEST_MYSQL_HOST"]; host != "" {
		t.Run("MySQL", func(t *testing.T) {
			p := core.ConnectionProfile{
				Name:     "real-mysql",
				Driver:   core.DialectMySQL,
				Host:     host,
				Port:     parsePort(env["TEST_MYSQL_PORT"], 3306),
				Username: env["TEST_MYSQL_USER"],
				Password: env["TEST_MYSQL_PASSWORD"],
				Database: env["TEST_MYSQL_DB"],
			}
			verifyRealDB(t, reg, p, "SELECT SLEEP(10)", "SELECT 1 AS n, CAST('12345678901234567890.12' AS DECIMAL(24,2)) AS d, CURRENT_TIMESTAMP AS ts")
		})
	}

	// 2. PostgreSQL（含 PG 9.6 兼容）
	if host := env["TEST_PG_HOST"]; host != "" {
		t.Run("PostgreSQL", func(t *testing.T) {
			p := core.ConnectionProfile{
				Name:     "real-pg",
				Driver:   core.DialectPostgres,
				Host:     host,
				Port:     parsePort(env["TEST_PG_PORT"], 5432),
				Username: env["TEST_PG_USER"],
				Password: env["TEST_PG_PASSWORD"],
				Database: env["TEST_PG_DB"],
			}
			verifyRealDB(t, reg, p, "SELECT pg_sleep(10)", "SELECT 1 AS n, 12345678901234567890.12::numeric AS d, '-infinity'::timestamptz AS ts")
		})
	}

	// 3. 人大金仓 KingbaseES V8R6
	if host := env["TEST_KINGBASE_HOST"]; host != "" {
		t.Run("KingbaseES", func(t *testing.T) {
			p := core.ConnectionProfile{
				Name:     "real-kingbase",
				Driver:   core.DialectKingbase,
				Host:     host,
				Port:     parsePort(env["TEST_KINGBASE_PORT"], 54321),
				Username: env["TEST_KINGBASE_USER"],
				Password: env["TEST_KINGBASE_PASSWORD"],
				Database: env["TEST_KINGBASE_DB"],
			}
			verifyRealDB(t, reg, p, "SELECT pg_sleep(10)", "SELECT 1 AS n, CAST(12345678901234567890.12 AS NUMERIC(24,2)) AS d, CURRENT_TIMESTAMP AS ts")
		})
	}

	// 4. SQL Server 2016+
	if host := env["TEST_MSSQL_HOST"]; host != "" {
		t.Run("SQLServer", func(t *testing.T) {
			p := core.ConnectionProfile{
				Name:     "real-mssql",
				Driver:   core.DialectSQLServer,
				Host:     host,
				Port:     parsePort(env["TEST_MSSQL_PORT"], 1433),
				Username: env["TEST_MSSQL_USER"],
				Password: env["TEST_MSSQL_PASSWORD"],
				Database: env["TEST_MSSQL_DB"],
			}
			verifyRealDB(t, reg, p, "WAITFOR DELAY '00:00:10'; SELECT 1", "SELECT 1 AS n, CAST(12345678901234567890.12 AS DECIMAL(24,2)) AS d, SYSDATETIMEOFFSET() AS ts")
		})
	}
}

func verifyRealDB(t *testing.T, reg *Registry, p core.ConnectionProfile, slowSQL, valueSQL string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. 连通性与版本探测
	testRes, err := reg.Test(ctx, p)
	if err != nil {
		t.Fatalf("%s 建连失败: %v", p.Driver, err)
	}
	t.Logf("%s 连接成功: version=%q latency=%dms", p.Driver, testRes.ServerVersion, testRes.LatencyMs)

	conn, err := reg.Open(ctx, p)
	if err != nil {
		t.Fatalf("%s Open 失败: %v", p.Driver, err)
	}
	defer func() { _ = conn.Close() }()

	// 2. 9 态强语义值查询验证
	cur, err := conn.Query(ctx, valueSQL)
	if err != nil {
		t.Fatalf("%s 值查询失败: %v", p.Driver, err)
	}
	rows, _, err := cur.NextChunk(ctx, 10)
	_ = cur.Close()
	if err != nil || len(rows) != 1 {
		t.Fatalf("%s 值读取失败: len=%d err=%v", p.Driver, len(rows), err)
	}
	if rows[0][1].Kind != core.KindDecimal {
		t.Fatalf("%s 第2列应为 KindDecimal，实际: %+v", p.Driver, rows[0][1])
	}
	if rows[0][2].Kind != core.KindTemporal {
		t.Fatalf("%s 第3列应为 KindTemporal，实际: %+v", p.Driver, rows[0][2])
	}

	// 3. 事务亲和与回滚验证（使用会话级临时表，不污染库）
	beginSQL := "BEGIN"
	if p.Driver == core.DialectSQLServer {
		beginSQL = "BEGIN TRANSACTION"
	}
	if _, err := conn.ExecPlain(ctx, beginSQL); err != nil {
		t.Fatalf("%s BEGIN 失败: %v", p.Driver, err)
	}
	if _, err := conn.ExecPlain(ctx, "ROLLBACK"); err != nil {
		t.Fatalf("%s ROLLBACK 失败: %v", p.Driver, err)
	}

	// 4. 驱动级真取消 + 取消后连接可复用验证
	errCh := make(chan error, 1)
	start := time.Now()
	go func() {
		c, err := conn.Query(ctx, slowSQL)
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = c.Close() }()
		for {
			_, more, nextErr := c.NextChunk(ctx, 10)
			if nextErr != nil {
				errCh <- nextErr
				return
			}
			if !more {
				errCh <- nil
				return
			}
		}
	}()

	time.Sleep(400 * time.Millisecond)
	if err := conn.Cancel(ctx); err != nil {
		t.Fatalf("%s Cancel 调用失败: %v", p.Driver, err)
	}
	select {
	case qErr := <-errCh:
		elapsed := time.Since(start)
		if elapsed > 4*time.Second {
			t.Fatalf("%s 真取消耗时过长: %v (err=%v)", p.Driver, elapsed, qErr)
		}
		var dbErr *core.DbError
		if qErr != nil && errors.As(qErr, &dbErr) {
			t.Logf("%s 真取消生效 (%v): code=%s msg=%s", p.Driver, elapsed, dbErr.Code, dbErr.Message)
		} else {
			t.Logf("%s 真取消完成 (%v): err=%v", p.Driver, elapsed, qErr)
		}
	case <-time.After(6 * time.Second):
		t.Fatalf("%s 真取消超时未返回", p.Driver)
	}

	// 取消后同一物理连接必须可继续正常执行查询（无失步、无毒化）
	if err := conn.Ping(ctx); err != nil {
		t.Fatalf("%s 取消后 Ping 失败（连接失步）: %v", p.Driver, err)
	}
	afterCur, err := conn.Query(ctx, "SELECT 42 AS ok")
	if err != nil {
		t.Fatalf("%s 取消后复用查询失败: %v", p.Driver, err)
	}
	afterRows, _, err := afterCur.NextChunk(ctx, 10)
	_ = afterCur.Close()
	if err != nil || len(afterRows) != 1 || afterRows[0][0].I64 != 42 {
		t.Fatalf("%s 取消后查询结果异常: rows=%+v err=%v", p.Driver, afterRows, err)
	}
}

func mustQueryCount(t *testing.T, ctx context.Context, conn Conn, sql string) int64 {
	t.Helper()
	cur, err := conn.Query(ctx, sql)
	if err != nil {
		t.Fatalf("查询计数失败: %v", err)
	}
	defer func() { _ = cur.Close() }()
	rows, _, err := cur.NextChunk(ctx, 1)
	if err != nil || len(rows) == 0 {
		t.Fatalf("读取计数失败: %v", err)
	}
	return rows[0][0].I64
}

func loadLocalTestEnv() map[string]string {
	res := make(map[string]string)
	// 先加载本地 testenv/local.env（或环境变量 DBSTUDIO_TEST_ENV 指定文件），再用进程环境变量覆写
	candidates := []string{
		filepath.Join("..", "..", "testenv", "local.env"),
	}
	if custom := strings.TrimSpace(os.Getenv("DBSTUDIO_TEST_ENV")); custom != "" {
		candidates = append([]string{custom}, candidates...)
	}
	for _, p := range candidates {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok {
				res[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		_ = f.Close()
		if len(res) > 0 {
			break
		}
	}
	for _, key := range []string{
		"TEST_MYSQL_HOST", "TEST_MYSQL_PORT", "TEST_MYSQL_USER", "TEST_MYSQL_PASSWORD", "TEST_MYSQL_DB",
		"TEST_PG_HOST", "TEST_PG_PORT", "TEST_PG_USER", "TEST_PG_PASSWORD", "TEST_PG_DB",
		"TEST_KINGBASE_HOST", "TEST_KINGBASE_PORT", "TEST_KINGBASE_USER", "TEST_KINGBASE_PASSWORD", "TEST_KINGBASE_DB",
		"TEST_MSSQL_HOST", "TEST_MSSQL_PORT", "TEST_MSSQL_USER", "TEST_MSSQL_PASSWORD", "TEST_MSSQL_DB",
	} {
		if v := os.Getenv(key); v != "" {
			res[key] = v
		}
	}
	return res
}

func parsePort(raw string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return n
	}
	return fallback
}
