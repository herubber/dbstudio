package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// FileConfig DBStudio 可选 YAML 配置文件（优先级：CLI 参数 > 环境变量 > 配置文件 > 默认值）
type FileConfig struct {
	Server ServerSection `yaml:"server"`
	Auth   AuthSection   `yaml:"auth"`
	Upload UploadSection `yaml:"upload"`
	MCP    MCPSection    `yaml:"mcp"`
}

// ServerSection HTTP 服务基础监听与路径配置
type ServerSection struct {
	Addr           string   `yaml:"addr"`
	BasePath       string   `yaml:"base_path"`
	DataDir        string   `yaml:"data_dir"`
	TrustedProxies []string `yaml:"trusted_proxies"` // 可信反向代理 CIDR/IP（默认 127.0.0.1/8, ::1/128）
}

// AuthSection 认证、会话与防暴力破解配置
type AuthSection struct {
	Password        string `yaml:"password"`          // 可选：明文初始/锁定密码（更推荐 password_hash 或环境变量）
	PasswordHash    string `yaml:"password_hash"`     // 可选：scrypt 密码哈希
	AdminUsername   string `yaml:"admin_username"`    // 默认内置管理员用户名（默认 admin）
	SessionTTL      string `yaml:"session_ttl"`       // 会话有效期（默认 7d）
	AllowLocalPaths bool   `yaml:"allow_local_paths"` // 是否允许普通成员使用宿主机本地文件路径（默认 false）
	MaxFailSoft     int    `yaml:"max_fail_soft"`     // 15 分钟内软锁定阈值（默认 5 次锁 1 分钟）
	MaxFailMedium   int    `yaml:"max_fail_medium"`   // 15 分钟内中锁定阈值（默认 10 次锁 5 分钟）
	MaxFailHard     int    `yaml:"max_fail_hard"`     // 15 分钟内重锁定阈值（默认 15 次锁 30 分钟）
}

// UploadSection 文件上传与磁盘水位保护配置
type UploadSection struct {
	MaxUploadMB   int64 `yaml:"max_upload_mb"`    // 单次上传大小上限（MB，默认 512；设为 0 表示仅按磁盘剩余空间保护）
	MinFreeDiskMB int64 `yaml:"min_free_disk_mb"` // 上传前要求的最低剩余磁盘空间（MB，默认 200）
}

// MCPSection 内置 Streamable HTTP MCP 端点配置
type MCPSection struct {
	HTTPEnabled  bool  `yaml:"http_enabled"`
	AllowWrite   bool  `yaml:"allow_write"`
	AllowERWrite *bool `yaml:"allow_er_write"` // 是否允许 MCP 创建/修改/删除 ER 图（仅写本地画布，不动业务库；未显式配置时默认 true）
}

// EffectiveAllowERWrite 返回生效的 ER 图写权限（配置显式设置优先，默认 true；若启用了 AllowWrite 则始终放行）
func (m MCPSection) EffectiveAllowERWrite() bool {
	if m.AllowWrite {
		return true
	}
	if m.AllowERWrite != nil {
		return *m.AllowERWrite
	}
	return true
}

// Default 返回带安全默认值的配置结构体
func Default() FileConfig {
	return FileConfig{
		Server: ServerSection{
			Addr:           "127.0.0.1:8520",
			TrustedProxies: []string{"127.0.0.1/8", "::1/128"},
		},
		Auth: AuthSection{
			AdminUsername: "admin",
			SessionTTL:    "7d",
			MaxFailSoft:   5,
			MaxFailMedium: 10,
			MaxFailHard:   15,
		},
		Upload: UploadSection{
			MaxUploadMB:   512,
			MinFreeDiskMB: 200,
		},
	}
}

// Load 读取指定 YAML 配置文件并与默认值合并；path 为空时返回默认配置
func Load(path string) (FileConfig, error) {
	cfg := Default()
	p := strings.TrimSpace(path)
	if p == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return cfg, fmt.Errorf("读取配置文件 %s 失败: %w", p, err)
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("解析 YAML 配置文件 %s 失败: %w", p, err)
	}
	if strings.TrimSpace(cfg.Server.Addr) == "" {
		cfg.Server.Addr = "127.0.0.1:8520"
	}
	if len(cfg.Server.TrustedProxies) == 0 {
		cfg.Server.TrustedProxies = []string{"127.0.0.1/8", "::1/128"}
	}
	if strings.TrimSpace(cfg.Auth.AdminUsername) == "" {
		cfg.Auth.AdminUsername = "admin"
	}
	if strings.TrimSpace(cfg.Auth.SessionTTL) == "" {
		cfg.Auth.SessionTTL = "7d"
	}
	if cfg.Upload.MinFreeDiskMB <= 0 {
		cfg.Upload.MinFreeDiskMB = 200
	}
	return cfg, nil
}
