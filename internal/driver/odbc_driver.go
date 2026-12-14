package driver

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
)

// ODBCProbeResult 本机 unixODBC/ODBC 驱动管理器弱加载探测状态
type ODBCProbeResult struct {
	Available bool   `json:"available"`
	Library   string `json:"library,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// buildODBCConnString 将 ConnectionProfile 组装为标准 ODBC DriverConnect 连接串：
// 1) 若 params["dsn"] 或 host 含 "="（完整连接串，如 "DRIVER={...};SERVER=...;"），直接使用并按需补全 UID/PWD；
// 2) 若 host 为系统 odbc.ini 配置的数据源名，自动组装 "DSN=...;UID=...;PWD=..."；
// 3) 若提供 driver_name + host/port，组装 "DRIVER={...};SERVER=...;PORT=...;DATABASE=...;UID=...;PWD=..."。
func buildODBCConnString(p core.ConnectionProfile) string {
	if raw := strings.TrimSpace(p.Params["dsn"]); raw != "" {
		return appendODBCAuthIfMissing(raw, p.Username, p.Password)
	}
	if raw := strings.TrimSpace(p.Params["connection_string"]); raw != "" {
		return appendODBCAuthIfMissing(raw, p.Username, p.Password)
	}
	host := strings.TrimSpace(p.Host)
	if strings.Contains(host, "=") {
		return appendODBCAuthIfMissing(host, p.Username, p.Password)
	}

	var parts []string
	if drv := strings.TrimSpace(p.Params["odbc_driver"]); drv != "" {
		if !strings.HasPrefix(drv, "{") {
			drv = "{" + drv + "}"
		}
		parts = append(parts, "DRIVER="+drv)
		if host != "" {
			parts = append(parts, "SERVER="+host)
		}
		if p.Port > 0 {
			parts = append(parts, fmt.Sprintf("PORT=%d", p.Port))
		}
		if strings.TrimSpace(p.Database) != "" {
			parts = append(parts, "DATABASE="+strings.TrimSpace(p.Database))
		}
	} else if host != "" {
		parts = append(parts, "DSN="+host)
		if strings.TrimSpace(p.Database) != "" {
			parts = append(parts, "DATABASE="+strings.TrimSpace(p.Database))
		}
	}

	if strings.TrimSpace(p.Username) != "" {
		parts = append(parts, "UID="+strings.TrimSpace(p.Username))
	}
	if p.Password != "" {
		parts = append(parts, "PWD="+p.Password)
	}
	for k, v := range p.Params {
		kl := strings.ToLower(strings.TrimSpace(k))
		if kl == "dsn" || kl == "connection_string" || kl == "odbc_driver" || kl == "" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%s", k, v))
	}
	return strings.Join(parts, ";")
}

func appendODBCAuthIfMissing(connStr, user, pass string) string {
	upper := strings.ToUpper(connStr)
	s := strings.TrimRight(strings.TrimSpace(connStr), ";")
	if strings.TrimSpace(user) != "" && !strings.Contains(upper, "UID=") && !strings.Contains(upper, "USER=") {
		s += ";UID=" + strings.TrimSpace(user)
	}
	if pass != "" && !strings.Contains(upper, "PWD=") && !strings.Contains(upper, "PASSWORD=") {
		s += ";PWD=" + pass
	}
	return s
}
