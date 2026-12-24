package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

// ConnectionDraft AI 或本地规则解析出的数据库连接草稿（供前端预览并一键预填新建连接表单）
type ConnectionDraft struct {
	Name     string            `json:"name" doc:"建议连接名称"`
	Driver   string            `json:"driver" doc:"识别出的 DBStudio 方言/驱动 ID"`
	Host     string            `json:"host,omitempty" doc:"数据库主机地址"`
	Port     int               `json:"port,omitempty" doc:"数据库端口"`
	Username string            `json:"username,omitempty" doc:"登录用户名"`
	Password string            `json:"password,omitempty" doc:"仅本地规则解析时可直接填入；云端 AI 模式永不外发或回传密码"`
	Database string            `json:"database,omitempty" doc:"默认数据库 / 服务名"`
	FilePath string            `json:"file_path,omitempty" doc:"SQLite 等嵌入式库文件路径"`
	SSLMode  string            `json:"ssl_mode,omitempty" doc:"建议 SSL 模式（disable/prefer/require/verify-ca/verify-full）"`
	SSH      *core.SSHConfig   `json:"ssh,omitempty" doc:"识别出的 SSH 跳板机隧道配置"`
	Params   map[string]string `json:"params,omitempty" doc:"附加驱动参数"`
	Group    string            `json:"group,omitempty" doc:"建议分组名称"`
	Color    string            `json:"color,omitempty" doc:"建议颜色标签"`
	Source   string            `json:"source" enum:"rule,llm" doc:"解析来源：rule 本地零网络规则 / llm AI 自然语言理解"`
	Summary  string            `json:"summary,omitempty" doc:"解析摘要说明"`
	Warnings []string          `json:"warnings" nullable:"false" doc:"需要人工核对或补填的提示"`
}

// ParseConnectionRequest 智能解析连接串或自然语言描述的请求
type ParseConnectionRequest struct {
	ProviderID string `json:"provider_id,omitempty"`
	Input      string `json:"input" doc:"JDBC/DSN 连接串或自然语言描述"`
	UseAI      bool   `json:"use_ai,omitempty" doc:"本地规则无法识别时是否调用已配置 AI 模型解析（默认 true）"`
}

// ParseConnectionResponse 智能连接解析响应
type ParseConnectionResponse struct {
	Draft ConnectionDraft `json:"draft"`
}

// ParseConnection 优先走纯本地零网络规则解析（毫秒级、密码不离本机）；未命中再按需走脱敏后的 AI 自然语言解析
func (s *Service) ParseConnection(ctx context.Context, req ParseConnectionRequest) (*ParseConnectionResponse, error) {
	raw := strings.TrimSpace(req.Input)
	if raw == "" {
		return nil, core.NewError(core.CodeBadRequest, "请输入 JDBC/DSN 连接串或自然语言描述", nil)
	}

	if draft, ok := parseConnectionByRule(raw); ok {
		finalizeDraftDefaults(draft)
		return &ParseConnectionResponse{Draft: *draft}, nil
	}

	// 若明确禁用 AI，返回明确错误提示
	if !req.UseAI && s.store == nil {
		return nil, core.NewError(core.CodeBadRequest, "未能通过本地规则识别该连接串格式，请检查语法或启用 AI 自然语言解析", nil)
	}

	prof, err := s.resolveProvider(ctx, req.ProviderID)
	if err != nil {
		return nil, core.NewError(
			core.CodeBadRequest,
			"未能用本地规则识别该连接描述，且当前未配置可用 AI 供应商（请粘贴标准 JDBC/DSN 串，或在「AI 设置」中添加模型供应商）",
			err,
		)
	}

	safePrompt, redacted := redactSecretsForConnPrompt(raw)
	sysPrompt := `你是 DBStudio 的数据库连接配置解析器。请把用户的自然语言描述解析为严格 JSON 对象（不要输出任何 Markdown 解释文字，只输出单个 JSON 对象）。
允许的字段：
{
  "name": "建议的连接显示名称",
  "driver": "postgres|mysql|mariadb|sqlserver|oracle|sqlite|dm|kingbase|kingbase-oracle|opengauss|gaussdb|mogdb|vastbase|highgo|oscar|gbase8a|gbase8s|gbase8c|clickhouse|tidb|oceanbase-mysql|oceanbase-oracle|polardb-mysql|polardb-pg|polardb-o|doris|starrocks|db2|sybase|hana|informix|hive|snowflake|trino|generic-odbc",
  "host": "主机名或 IP",
  "port": 5432,
  "username": "用户名",
  "database": "数据库名或服务名",
  "file_path": "仅 sqlite/duckdb 使用",
  "ssl_mode": "disable|prefer|require|verify-ca|verify-full",
  "group": "可选分组如 生产/测试/开发",
  "color": "可选色标如 #ef4444(生产) #f59e0b(测试) #10b981(开发)",
  "ssh": {
    "enabled": true,
    "host": "跳板机地址",
    "port": 22,
    "username": "SSH用户名",
    "auth": "password|key"
  },
  "params": {},
  "summary": "一句中文摘要",
  "warnings": ["需要用户补填密码或确认的事项"]
}
要求：
1. 绝对不要编造或输出 password/secret 字段。
2. 根据常见中文简称准确映射 driver：如 达梦->dm，人大金仓/金仓->kingbase，高斯/openGauss->opengauss，SQL Server/MSSQL->sqlserver，PG/PostgreSQL->postgres，瀚高->highgo，海量->vastbase，神通->oscar，南大通用->gbase8a。
3. 未明确给出端口时，按目标方言补齐默认端口。`

	resp, callErr := completeOnce(ctx, prof, []LLMMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: safePrompt},
	}, nil)
	if callErr != nil {
		return nil, callErr
	}

	draft, parseErr := extractDraftFromJSONText(resp.Content)
	if parseErr != nil {
		return nil, core.NewError(core.CodeInternal, "AI 返回的连接草稿 JSON 格式异常："+parseErr.Error(), parseErr)
	}
	draft.Source = "llm"
	draft.Password = ""
	if draft.SSH != nil {
		draft.SSH.Secret = ""
		draft.SSH.Passphrase = ""
	}
	if redacted {
		draft.Warnings = append(draft.Warnings, "出于隐私安全，文本中的疑似密码片段已在发送给 AI 前自动脱敏，请在连接表单中手动填写密码。")
	} else {
		draft.Warnings = append(draft.Warnings, "请核对自动识别的主机/端口/驱动，并在保存前补填登录密码与测试连通性。")
	}
	finalizeDraftDefaults(draft)
	return &ParseConnectionResponse{Draft: *draft}, nil
}

// parseConnectionByRule 纯离线规则解析主流 JDBC / URI / libpq KV / Go MySQL DSN / ADO.NET 连接串
func parseConnectionByRule(raw string) (*ConnectionDraft, bool) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "`\"'")
	if s == "" || strings.Contains(s, "\n") {
		return nil, false
	}

	// 1. JDBC 连接串
	if strings.HasPrefix(strings.ToLower(s), "jdbc:") {
		return parseJDBCURL(s)
	}
	// 2. 标准 URI scheme://...
	if strings.Contains(s, "://") {
		return parseStandardURI(s)
	}
	// 3. Go MySQL DSN: user:pass@tcp(host:port)/dbname?params
	if m := goMySQLDSNRe.FindStringSubmatch(s); len(m) == 6 {
		port, _ := strconv.Atoi(m[4])
		draft := &ConnectionDraft{
			Driver:   "mysql",
			Username: m[1],
			Password: m[2],
			Host:     m[3],
			Port:     port,
			Database: strings.TrimPrefix(m[5], "/"),
			Source:   "rule",
			Summary:  "已通过本地规则识别 MySQL Go DSN 连接串",
			Warnings: []string{},
		}
		if qIdx := strings.IndexByte(draft.Database, '?'); qIdx >= 0 {
			qStr := draft.Database[qIdx+1:]
			draft.Database = draft.Database[:qIdx]
			applyQueryParams(draft, qStr)
		}
		return draft, true
	}
	// 4. ADO.NET / SQL Server 分号键值对（Server=...;Database=...;User Id=...）
	if strings.Contains(s, "=") && strings.Contains(s, ";") {
		if d, ok := parseSemicolonKV(s); ok {
			return d, true
		}
	}
	// 5. libpq 空格键值对（host=... port=... user=... dbname=...）
	if strings.Contains(s, "=") && strings.Contains(strings.ToLower(s), "host=") {
		if d, ok := parseLibpqKV(s); ok {
			return d, true
		}
	}
	return nil, false
}

var (
	goMySQLDSNRe   = regexp.MustCompile(`^([^:@/]+)(?::([^@]*))?@tcp\(([^:()]+):(\d+)\)/([^\s]+)$`)
	oracleThinAtRe = regexp.MustCompile(`(?i)^jdbc:oracle:thin:(?:([^/@]*)(?:/([^@]*))?)?@(?:\/\/)?([^:/?#]+)(?::(\d+))?(?:[/:]([^?;\s]+))?(?:\?(.*))?$`)
)

func parseJDBCURL(raw string) (*ConnectionDraft, bool) {
	lower := strings.ToLower(raw)

	// Oracle Thin 特殊形态：jdbc:oracle:thin:@//host:1521/ORCL 或 jdbc:oracle:thin:user/pass@host:1521:ORCL
	if strings.HasPrefix(lower, "jdbc:oracle:") {
		if m := oracleThinAtRe.FindStringSubmatch(raw); len(m) >= 6 {
			port, _ := strconv.Atoi(m[4])
			d := &ConnectionDraft{
				Driver:   "oracle",
				Username: m[1],
				Password: m[2],
				Host:     m[3],
				Port:     port,
				Database: m[5],
				Source:   "rule",
				Summary:  "已通过本地规则识别 Oracle JDBC Thin 连接串",
				Warnings: []string{},
			}
			if len(m) > 6 && m[6] != "" {
				applyQueryParams(d, m[6])
			}
			return d, true
		}
	}

	// SQL Server JDBC: jdbc:sqlserver://host:1433;databaseName=db;user=sa;password=xxx
	if strings.HasPrefix(lower, "jdbc:sqlserver://") {
		rest := raw[len("jdbc:sqlserver://"):]
		parts := strings.Split(rest, ";")
		hostPort := parts[0]
		host, port := splitHostPortDefault(hostPort, 1433)
		d := &ConnectionDraft{
			Driver:   "sqlserver",
			Host:     host,
			Port:     port,
			Source:   "rule",
			Params:   map[string]string{},
			Summary:  "已通过本地规则识别 SQL Server JDBC 连接串",
			Warnings: []string{},
		}
		for _, kv := range parts[1:] {
			eq := strings.IndexByte(kv, '=')
			if eq <= 0 {
				continue
			}
			k := strings.TrimSpace(kv[:eq])
			v := strings.TrimSpace(kv[eq+1:])
			switch strings.ToLower(k) {
			case "databasename", "database":
				d.Database = v
			case "user", "username":
				d.Username = v
			case "password":
				d.Password = v
			case "encrypt":
				if strings.EqualFold(v, "true") {
					d.SSLMode = "require"
				} else if strings.EqualFold(v, "false") {
					d.SSLMode = "disable"
				}
			default:
				if k != "" {
					d.Params[k] = v
				}
			}
		}
		return d, true
	}

	// SQLite JDBC: jdbc:sqlite:/path/to/file.db
	if strings.HasPrefix(lower, "jdbc:sqlite:") {
		fp := strings.TrimSpace(raw[len("jdbc:sqlite:"):])
		return &ConnectionDraft{
			Driver:   "sqlite",
			FilePath: fp,
			Source:   "rule",
			Summary:  "已通过本地规则识别 SQLite JDBC 连接串",
			Warnings: []string{},
		}, true
	}

	// 其余标准 JDBC: 去掉前缀 jdbc: 后按标准 URI 解析
	trimmed := raw[5:]
	return parseStandardURI(trimmed)
}

func parseStandardURI(raw string) (*ConnectionDraft, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return nil, false
	}
	drv := mapSchemeToDriver(u.Scheme)
	if drv == "" {
		return nil, false
	}
	if drv == "sqlite" {
		fp := u.Path
		if u.Host != "" {
			fp = u.Host + fp
		}
		return &ConnectionDraft{
			Driver:   "sqlite",
			FilePath: fp,
			Source:   "rule",
			Summary:  "已通过本地规则识别 SQLite 连接串",
			Warnings: []string{},
		}, true
	}

	host := u.Hostname()
	if host == "" {
		return nil, false
	}
	port, _ := strconv.Atoi(u.Port())
	user := ""
	pass := ""
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	d := &ConnectionDraft{
		Driver:   drv,
		Host:     host,
		Port:     port,
		Username: user,
		Password: pass,
		Database: dbName,
		Source:   "rule",
		Summary:  fmt.Sprintf("已通过本地规则识别 %s 连接串", drv),
		Warnings: []string{},
	}
	if u.RawQuery != "" {
		applyQueryParams(d, u.RawQuery)
	}
	return d, true
}

func parseSemicolonKV(raw string) (*ConnectionDraft, bool) {
	parts := strings.Split(raw, ";")
	kv := make(map[string]string, len(parts))
	for _, p := range parts {
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(p[:eq]))
		v := strings.TrimSpace(p[eq+1:])
		if k != "" {
			kv[k] = v
		}
	}
	srv := firstNonEmpty(kv["server"], kv["data source"], kv["host"])
	if srv == "" {
		return nil, false
	}
	// ADO.NET 常用 Server=host,1433
	srv = strings.Replace(srv, ",", ":", 1)
	host, port := splitHostPortDefault(srv, 1433)
	drv := "sqlserver"
	if kv["port"] != "" {
		if p, err := strconv.Atoi(kv["port"]); err == nil {
			port = p
		}
	}
	if dHint := mapSchemeToDriver(kv["driver"]); dHint != "" {
		drv = dHint
	}
	return &ConnectionDraft{
		Driver:   drv,
		Host:     host,
		Port:     port,
		Username: firstNonEmpty(kv["user id"], kv["uid"], kv["user"], kv["username"]),
		Password: firstNonEmpty(kv["password"], kv["pwd"]),
		Database: firstNonEmpty(kv["database"], kv["initial catalog"], kv["dbname"]),
		Source:   "rule",
		Summary:  "已通过本地规则识别分号键值连接串",
		Warnings: []string{},
	}, true
}

func parseLibpqKV(raw string) (*ConnectionDraft, bool) {
	fields := strings.Fields(raw)
	kv := make(map[string]string, len(fields))
	for _, f := range fields {
		eq := strings.IndexByte(f, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(f[:eq]))
		v := strings.Trim(strings.TrimSpace(f[eq+1:]), `"'`)
		kv[k] = v
	}
	if kv["host"] == "" {
		return nil, false
	}
	port, _ := strconv.Atoi(kv["port"])
	d := &ConnectionDraft{
		Driver:   "postgres",
		Host:     kv["host"],
		Port:     port,
		Username: firstNonEmpty(kv["user"], kv["username"]),
		Password: kv["password"],
		Database: firstNonEmpty(kv["dbname"], kv["database"]),
		SSLMode:  normalizeSSLMode(kv["sslmode"]),
		Source:   "rule",
		Summary:  "已通过本地规则识别 PostgreSQL libpq 连接串",
		Warnings: []string{},
	}
	return d, true
}

func applyQueryParams(d *ConnectionDraft, rawQuery string) {
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		return
	}
	for k, list := range vals {
		if len(list) == 0 {
			continue
		}
		v := list[0]
		switch strings.ToLower(k) {
		case "user", "username":
			if d.Username == "" {
				d.Username = v
			}
		case "password", "pwd":
			if d.Password == "" {
				d.Password = v
			}
		case "sslmode", "ssl-mode":
			d.SSLMode = normalizeSSLMode(v)
		case "usessl":
			if strings.EqualFold(v, "true") {
				d.SSLMode = "require"
			} else if strings.EqualFold(v, "false") {
				d.SSLMode = "disable"
			}
		default:
			if d.Params == nil {
				d.Params = map[string]string{}
			}
			d.Params[k] = v
		}
	}
}

func mapSchemeToDriver(scheme string) string {
	s := strings.ToLower(strings.TrimSpace(scheme))
	s = strings.TrimPrefix(s, "jdbc:")
	// 处理如 mysql+pymysql、postgresql+psycopg2
	if plus := strings.IndexByte(s, '+'); plus > 0 {
		s = s[:plus]
	}
	switch s {
	case "postgres", "postgresql", "pg", "pgx":
		return "postgres"
	case "mysql", "mysql8":
		return "mysql"
	case "mariadb":
		return "mariadb"
	case "sqlserver", "mssql":
		return "sqlserver"
	case "oracle", "ora":
		return "oracle"
	case "sqlite", "sqlite3":
		return "sqlite"
	case "dm", "dm8", "dameng":
		return "dm"
	case "kingbase", "kingbase8", "kingbasees", "kdb":
		return "kingbase"
	case "kingbase-oracle", "kingbase_oracle":
		return "kingbase-oracle"
	case "opengauss":
		return "opengauss"
	case "gaussdb":
		return "gaussdb"
	case "mogdb":
		return "mogdb"
	case "highgo":
		return "highgo"
	case "vastbase":
		return "vastbase"
	case "oscar", "shentong":
		return "oscar"
	case "gbase", "gbase8a":
		return "gbase8a"
	case "gbase8s":
		return "gbase8s"
	case "gbase8c":
		return "gbase8c"
	case "clickhouse":
		return "clickhouse"
	case "tidb":
		return "tidb"
	case "oceanbase", "oceanbase-mysql", "oceanbase_mysql":
		return "oceanbase-mysql"
	case "oceanbase-oracle", "oceanbase_oracle":
		return "oceanbase-oracle"
	case "polardb", "polardb-mysql", "polardb_mysql":
		return "polardb-mysql"
	case "polardb-pg", "polardb_pg":
		return "polardb-pg"
	case "polardb-o", "polardb_o":
		return "polardb-o"
	case "doris":
		return "doris"
	case "starrocks":
		return "starrocks"
	case "snowflake":
		return "snowflake"
	case "trino", "presto":
		return "trino"
	case "hive", "impala":
		return "hive"
	case "db2":
		return "db2"
	case "hana":
		return "hana"
	case "informix":
		return "informix"
	case "sybase":
		return "sybase"
	case "teradata":
		return "teradata"
	case "odbc", "generic-odbc":
		return "generic-odbc"
	default:
		if core.DialectId(s).IsValid() {
			return s
		}
		return ""
	}
}

func splitHostPortDefault(hp string, fallbackPort int) (string, int) {
	hp = strings.TrimSpace(hp)
	if idx := strings.LastIndexByte(hp, ':'); idx > 0 && !strings.Contains(hp[idx+1:], "]") {
		if p, err := strconv.Atoi(hp[idx+1:]); err == nil && p > 0 {
			return strings.Trim(hp[:idx], "[]"), p
		}
	}
	return strings.Trim(hp, "[]"), fallbackPort
}

func normalizeSSLMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "disable", "false", "0", "off", "none":
		return "disable"
	case "prefer", "allow":
		return "prefer"
	case "require", "true", "1", "on":
		return "require"
	case "verify-ca":
		return "verify-ca"
	case "verify-full":
		return "verify-full"
	default:
		return ""
	}
}

var secretHintRe = regexp.MustCompile(`(?i)((?:密码|口令|password|passwd|pwd|secret|token)\s*(?:是|为|:|=|：)?\s*)([^\s,，;；"']+)`)

func redactSecretsForConnPrompt(raw string) (string, bool) {
	found := false
	out := secretHintRe.ReplaceAllStringFunc(raw, func(m string) string {
		sub := secretHintRe.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		found = true
		return sub[1] + "<REDACTED_SECRET>"
	})
	return out, found
}

func extractDraftFromJSONText(raw string) (*ConnectionDraft, error) {
	txt := strings.TrimSpace(raw)
	if start := strings.IndexByte(txt, '{'); start >= 0 {
		if end := strings.LastIndexByte(txt, '}'); end > start {
			txt = txt[start : end+1]
		}
	}
	var draft ConnectionDraft
	if err := json.Unmarshal([]byte(txt), &draft); err != nil {
		return nil, err
	}
	if draft.Warnings == nil {
		draft.Warnings = []string{}
	}
	return &draft, nil
}

func finalizeDraftDefaults(d *ConnectionDraft) {
	if d == nil {
		return
	}
	if mapped := mapSchemeToDriver(d.Driver); mapped != "" {
		d.Driver = mapped
	}
	if d.Driver == "" {
		d.Driver = "postgres"
		d.Warnings = append(d.Warnings, "未能明确识别数据库类型，已暂设为 PostgreSQL，请在弹窗中核对方言驱动。")
	}
	if d.Port <= 0 && d.Driver != "sqlite" && d.Driver != "duckdb" {
		if spec := dialect.SpecFor(core.DialectId(d.Driver)); spec.DefaultPort > 0 {
			d.Port = spec.DefaultPort
		}
	}
	if d.SSLMode != "" {
		d.SSLMode = normalizeSSLMode(d.SSLMode)
	}
	if d.SSH != nil {
		if d.SSH.Port <= 0 {
			d.SSH.Port = 22
		}
		if d.SSH.Auth == "" {
			d.SSH.Auth = core.SSHAuthPassword
		}
	}
	if strings.TrimSpace(d.Name) == "" {
		switch {
		case d.FilePath != "":
			d.Name = fmt.Sprintf("%s@%s", d.Driver, d.FilePath)
		case d.Host != "" && d.Database != "":
			d.Name = fmt.Sprintf("%s@%s/%s", d.Driver, d.Host, d.Database)
		case d.Host != "":
			d.Name = fmt.Sprintf("%s@%s", d.Driver, d.Host)
		default:
			d.Name = d.Driver + "-connection"
		}
	}
	if d.Warnings == nil {
		d.Warnings = []string{}
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func lastUserMessageContent(msgs []ChatMessageInput) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return strings.TrimSpace(msgs[i].Content)
		}
	}
	return ""
}

func draftFromToolArgs(args map[string]any) *ConnectionDraft {
	str := func(k string) string {
		if v, ok := args[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	draft := &ConnectionDraft{
		Name:     str("name"),
		Driver:   str("driver"),
		Host:     str("host"),
		Port:     anyToInt(args["port"]),
		Username: str("username"),
		Database: str("database"),
		FilePath: str("file_path"),
		SSLMode:  str("ssl_mode"),
		Group:    str("group"),
		Source:   "llm",
		Summary:  str("summary"),
		Warnings: []string{"AI 已为您生成连接草稿，请核对配置并手动填写密码后点击保存。"},
	}
	if sshHost := str("ssh_host"); sshHost != "" {
		sshAuth := core.SSHAuthPassword
		if strings.EqualFold(str("ssh_auth"), "key") {
			sshAuth = core.SSHAuthKey
		}
		draft.SSH = &core.SSHConfig{
			Enabled:  true,
			Host:     sshHost,
			Port:     anyToInt(args["ssh_port"]),
			Username: str("ssh_user"),
			Auth:     sshAuth,
		}
	}
	finalizeDraftDefaults(draft)
	return draft
}
