package core

import "maps"

// QuoteMode 标识符自动加引号策略
type QuoteMode string

const (
	QuoteAuto   QuoteMode = "auto"
	QuoteAlways QuoteMode = "always"
	QuoteNever  QuoteMode = "never"
)

// SSLMode TLS 传输加密级别
type SSLMode string

const (
	SSLDisable    SSLMode = "disable"
	SSLPrefer     SSLMode = "prefer"
	SSLRequire    SSLMode = "require"
	SSLVerifyCA   SSLMode = "verify-ca"
	SSLVerifyFull SSLMode = "verify-full"
)

// SSLConfig 数据库 SSL/TLS 连接选项
type SSLConfig struct {
	Mode       SSLMode `json:"mode" enum:"disable,prefer,require,verify-ca,verify-full" doc:"SSL 模式"`
	CA         string  `json:"ca,omitempty" doc:"CA 证书 PEM 内容或本机路径"`
	ClientCert string  `json:"client_cert,omitempty" doc:"客户端证书 PEM 内容或路径"`
	ClientKey  string  `json:"client_key,omitempty" doc:"客户端私钥 PEM 内容或路径（读取时脱敏）"`
}

// SSHAuthMode SSH 隧道认证方式
type SSHAuthMode string

const (
	SSHAuthPassword SSHAuthMode = "password"
	SSHAuthKey      SSHAuthMode = "key"
)

// SSHConfig 进程内纯 Go SSH 隧道配置（零外部 ssh 二进制依赖）
type SSHConfig struct {
	Enabled    bool        `json:"enabled" doc:"是否启用 SSH 隧道"`
	Host       string      `json:"host" doc:"SSH 跳板机地址"`
	Port       int         `json:"port,omitempty" doc:"SSH 端口，默认 22"`
	Username   string      `json:"username" doc:"SSH 登录用户名"`
	Auth       SSHAuthMode `json:"auth" enum:"password,key" doc:"认证方式"`
	Secret     string      `json:"secret,omitempty" doc:"密码或私钥内容/路径（列表接口永不回传）"`
	Passphrase string      `json:"passphrase,omitempty" doc:"私钥口令（列表接口永不回传）"`
}

// ConnectionProfile 数据库连接配置（支持全 47 方言、分组/色标、SSL、SSH 与附加参数）
type ConnectionProfile struct {
	ConnID              string            `json:"conn_id,omitempty" doc:"服务端分配的连接唯一 ID"`
	Name                string            `json:"name" doc:"连接显示名称（不可重名）"`
	Driver              DialectId         `json:"driver" doc:"方言/驱动标识"`
	Host                string            `json:"host,omitempty" doc:"数据库主机"`
	Port                int               `json:"port,omitempty" doc:"数据库端口"`
	Username            string            `json:"username,omitempty" doc:"登录用户名"`
	Password            string            `json:"password,omitempty" doc:"登录密码（列表接口永不回传明文）"`
	HasPassword         bool              `json:"has_password,omitempty" doc:"是否已保存密码（供前端编辑态展示占位）"`
	Database            string            `json:"database,omitempty" doc:"默认数据库/服务名"`
	FilePath            string            `json:"file_path,omitempty" doc:"SQLite 文件路径"`
	Params              map[string]string `json:"params,omitempty" doc:"附加驱动参数键值对"`
	SSL                 *SSLConfig        `json:"ssl,omitempty" doc:"SSL/TLS 加密配置"`
	SSH                 *SSHConfig        `json:"ssh,omitempty" doc:"SSH 隧道配置"`
	IdentifierQuoteMode QuoteMode         `json:"identifier_quote_mode,omitempty" enum:"auto,always,never" doc:"标识符引号策略"`
	Group               string            `json:"group,omitempty" doc:"连接分组名称"`
	Color               string            `json:"color,omitempty" doc:"颜色标签（如 #ef4444 生产）"`
	EnvTag              string            `json:"env_tag,omitempty" enum:",dev,test,uat,staging,prod" doc:"环境标签（dev/test/uat/staging/prod）"`
	ReadOnly            bool              `json:"read_only,omitempty" doc:"连接级只读安全硬锁（开启后禁止通过 MCP/自动化工具对该连接执行写操作）"`
	Visibility          string            `json:"visibility,omitempty" enum:"shared,private" doc:"可见性：shared 团队共享 / private 个人私有"`
	OwnerUserID         string            `json:"owner_user_id,omitempty" doc:"所属用户 ID（私有连接及审计归属）"`
	OwnerUsername       string            `json:"owner_username,omitempty" doc:"所属用户名"`
	CreatedAt           int64             `json:"created_at,omitempty" doc:"创建时间戳（毫秒）"`
	UpdatedAt           int64             `json:"updated_at,omitempty" doc:"更新时间戳（毫秒）"`
}

// Clone 深拷贝连接配置，防止并发修改或污染缓存
func (p ConnectionProfile) Clone() ConnectionProfile {
	cp := p
	if p.Params != nil {
		cp.Params = maps.Clone(p.Params)
	}
	if p.SSL != nil {
		sslCopy := *p.SSL
		cp.SSL = &sslCopy
	}
	if p.SSH != nil {
		sshCopy := *p.SSH
		cp.SSH = &sshCopy
	}
	return cp
}

// Sanitized 返回脱敏后的连接副本，确保密码、SSH 密钥和客户端私钥绝不回传给前端或导出文件
func (p ConnectionProfile) Sanitized() ConnectionProfile {
	cp := p.Clone()
	if cp.Password != "" {
		cp.HasPassword = true
		cp.Password = ""
	}
	if cp.SSL != nil {
		cp.SSL.ClientKey = ""
	}
	if cp.SSH != nil {
		cp.SSH.Secret = ""
		cp.SSH.Passphrase = ""
	}
	return cp
}

// Capabilities 驱动/会话能力清单，直接驱动 Web 与 TUI 降级开关
type Capabilities struct {
	Editable         bool   `json:"editable" doc:"是否支持结果网格直接编辑"`
	Transactions     bool   `json:"transactions" doc:"是否支持显式事务控制"`
	Explain          bool   `json:"explain" doc:"是否支持 EXPLAIN"`
	ExplainAnalyze   bool   `json:"explain_analyze" doc:"是否支持 EXPLAIN ANALYZE"`
	Routines         bool   `json:"routines" doc:"是否支持存储过程/函数"`
	RoutineDebugMode string `json:"routine_debug_mode,omitempty" enum:"native,instrumented,none" doc:"存储过程调试模式：native 原生断点 / instrumented 沙箱插桩 / none 不支持"`
	RoutineOutput    bool   `json:"routine_output,omitempty" doc:"是否支持过程日志实时输出（RAISE NOTICE / DBMS_OUTPUT / PRINT）"`
	Views            bool   `json:"views" doc:"是否支持视图"`
	Sequences        bool   `json:"sequences" doc:"是否支持序列"`
	StreamingCancel  bool   `json:"streaming_cancel" doc:"是否支持驱动级真取消长查询"`
	ServerCursors    bool   `json:"server_cursors" doc:"是否支持流式游标"`
}

// DefaultCapabilities 标准 OLTP 关系库默认全能力
func DefaultCapabilities() Capabilities {
	return Capabilities{
		Editable:         true,
		Transactions:     true,
		Explain:          true,
		ExplainAnalyze:   true,
		Routines:         true,
		RoutineDebugMode: "none",
		RoutineOutput:    false,
		Views:            true,
		Sequences:        true,
		StreamingCancel:  true,
		ServerCursors:    true,
	}
}

// AnalyticReadonlyCapabilities 分析型只读库默认降级能力（ClickHouse/Doris/StarRocks 等）
func AnalyticReadonlyCapabilities() Capabilities {
	return Capabilities{
		Editable:         false,
		Transactions:     false,
		Explain:          true,
		ExplainAnalyze:   false,
		Routines:         false,
		RoutineDebugMode: "none",
		RoutineOutput:    false,
		Views:            true,
		Sequences:        false,
		StreamingCancel:  false,
		ServerCursors:    false,
	}
}

// ConnTestResult 连接连通性探测结果
type ConnTestResult struct {
	ServerVersion string       `json:"server_version" doc:"数据库服务端版本串"`
	Dialect       DialectId    `json:"dialect" doc:"识别/确认后的方言标识"`
	Capabilities  Capabilities `json:"capabilities" doc:"能力清单"`
	LatencyMs     int64        `json:"latency_ms" doc:"建连与探测总耗时（毫秒）"`
}
