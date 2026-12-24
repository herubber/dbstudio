package ai

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/storage"
)

func TestParseConnectionByRule(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		driver   string
		host     string
		port     int
		database string
		username string
	}{
		{
			name:     "PostgreSQL URI",
			input:    "postgres://alice:pw123@10.0.1.20:5432/orders?sslmode=require",
			driver:   "postgres",
			host:     "10.0.1.20",
			port:     5432,
			database: "orders",
			username: "alice",
		},
		{
			name:     "JDBC MySQL",
			input:    "jdbc:mysql://192.168.1.50:3307/shop?useSSL=true&user=root",
			driver:   "mysql",
			host:     "192.168.1.50",
			port:     3307,
			database: "shop",
			username: "root",
		},
		{
			name:     "JDBC SQL Server",
			input:    "jdbc:sqlserver://db.corp.local:1433;databaseName=ERP;user=sa;password=test;encrypt=true",
			driver:   "sqlserver",
			host:     "db.corp.local",
			port:     1433,
			database: "ERP",
			username: "sa",
		},
		{
			name:     "JDBC Oracle Thin",
			input:    "jdbc:oracle:thin:scott/tiger@//10.2.3.4:1521/ORCLPDB1",
			driver:   "oracle",
			host:     "10.2.3.4",
			port:     1521,
			database: "ORCLPDB1",
			username: "scott",
		},
		{
			name:     "JDBC 达梦 DM",
			input:    "jdbc:dm://10.1.1.8:5236/DAMENG?user=SYSDBA",
			driver:   "dm",
			host:     "10.1.1.8",
			port:     5236,
			database: "DAMENG",
			username: "SYSDBA",
		},
		{
			name:     "JDBC 人大金仓 Kingbase",
			input:    "jdbc:kingbase8://10.0.1.15:54321/demo_kdb?user=system",
			driver:   "kingbase",
			host:     "10.0.1.15",
			port:     54321,
			database: "demo_kdb",
			username: "system",
		},
		{
			name:     "Go MySQL DSN",
			input:    "appuser:secret@tcp(127.0.0.1:3306)/billing?charset=utf8mb4",
			driver:   "mysql",
			host:     "127.0.0.1",
			port:     3306,
			database: "billing",
			username: "appuser",
		},
		{
			name:     "libpq KV",
			input:    "host=10.10.0.1 port=5432 user=pgadmin dbname=analytics sslmode=verify-full",
			driver:   "postgres",
			host:     "10.10.0.1",
			port:     5432,
			database: "analytics",
			username: "pgadmin",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := parseConnectionByRule(tc.input)
			if !ok {
				t.Fatalf("应识别连接串: %s", tc.input)
			}
			finalizeDraftDefaults(d)
			if d.Driver != tc.driver || d.Host != tc.host || d.Port != tc.port || d.Database != tc.database || d.Username != tc.username {
				t.Fatalf("解析字段不符:\n  got:  %+v\n  want: driver=%s host=%s port=%d db=%s user=%s",
					d, tc.driver, tc.host, tc.port, tc.database, tc.username)
			}
		})
	}
}

func TestRedactSecretsForConnPrompt(t *testing.T) {
	raw := "帮我连 10.0.1.5 端口 5432 PostgreSQL 用户 admin 密码是 TopSecret999! 库名 prod"
	safe, redacted := redactSecretsForConnPrompt(raw)
	if !redacted {
		t.Fatalf("应当检测到并脱敏密码")
	}
	if strings.Contains(safe, "TopSecret999!") {
		t.Fatalf("脱敏后仍残留明文密码: %s", safe)
	}
}

func TestAntigravityCLIMockExecution(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mock shell 脚本测试仅在类 Unix 环境执行")
	}
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "agy")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  echo "agy 1.2.3-mock"
  exit 0
fi
echo '{"result":"SELECT 1;","usage":{"input_tokens":12,"output_tokens":4}}'
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatalf("写入 mock agy 失败: %v", err)
	}

	ctx := context.Background()
	// 安全校验：禁止把任意非 agy 二进制路径当作 agy 执行
	if badSt := CheckAgyCLI(ctx, "/bin/sh"); badSt.Installed {
		t.Fatalf("安全白名单必须拦截非 agy 可执行文件 /bin/sh")
	}

	st := CheckAgyCLI(ctx, mockBin)
	if !st.Installed || st.Version != "agy 1.2.3-mock" {
		t.Fatalf("CheckAgyCLI 结果异常: %+v", st)
	}

	resp, err := completeOnce(ctx, storage.AIProviderProfile{
		Vendor:     "antigravity_cli",
		BaseURL:    mockBin,
		TimeoutSec: 10,
	}, []LLMMessage{{Role: "user", Content: "ping"}}, nil)
	if err != nil {
		t.Fatalf("调用 mock agy 失败: %v", err)
	}
	if resp.Content != "SELECT 1;" || resp.PromptTokens != 12 || resp.OutputTokens != 4 {
		t.Fatalf("mock agy 响应解析异常: %+v", resp)
	}
}
