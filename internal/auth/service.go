package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/scrypt"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	// CookieName 浏览器端登录态 Cookie 名称
	CookieName = "dbstudio_auth"

	// APITokenPrefix 有状态分级策略 API/MCP 令牌固定前缀
	APITokenPrefix = "dbs_pat_"

	// BuiltinAdminID 内置默认管理员标识（用于兼容单密码与环境变量密码）
	BuiltinAdminID = "builtin-admin"

	settingAuthConfig = "auth.password_config.v1"
	settingAuthSecret = "auth.hmac_secret.v1"

	defaultSessionTTL = 7 * 24 * time.Hour
	rateWindow        = 15 * time.Minute
	maxRateBuckets    = 4096
)

// Config 统一认证、多账号与防暴力破解初始化参数
type Config struct {
	EnvPassword     string        // 启动参数/环境变量明文密码（仅驻留内存哈希）
	EnvPasswordHash string        // 启动参数/环境变量 scrypt 哈希
	AdminUsername   string        // 内置管理员用户名（默认 admin）
	SessionTTL      time.Duration // 会话有效期（<=0 默认 7 天）
	TrustedProxies  []string      // 可信反向代理网段/IP（默认 127.0.0.1/8, ::1/128）
	MaxFailSoft     int           // 软锁定阈值（默认 5 次 -> 锁 1 分钟）
	MaxFailMedium   int           // 中锁定阈值（默认 10 次 -> 锁 5 分钟）
	MaxFailHard     int           // 重锁定阈值（默认 15 次 -> 锁 30 分钟）
	FailDelay       time.Duration // 每次失败的人工延迟（默认 350ms；<0 禁用延迟，供单测加速）
}

// Principal 当前请求已认证用户身份主体（可选携带持久化 API/MCP 分级权限策略）
type Principal struct {
	UserID      string                  `json:"user_id"`
	Username    string                  `json:"username"`
	DisplayName string                  `json:"display_name"`
	Role        storage.UserRole        `json:"role" enum:"admin,member"`
	TokenID     string                  `json:"token_id,omitempty" doc:"当前请求若通过持久化 API 令牌认证，记录令牌 ID"`
	TokenName   string                  `json:"token_name,omitempty" doc:"当前请求若通过持久化 API 令牌认证，记录令牌名称"`
	ClientIP    string                  `json:"-"`
	TokenPolicy *storage.APITokenPolicy `json:"token_policy,omitempty" doc:"持久化 API 令牌绑定的细粒度访问与脱敏策略"`
}

// IsAdmin 返回当前主体是否拥有管理员权限
func (p Principal) IsAdmin() bool {
	return p.Role == storage.RoleAdmin
}

type ctxKeyPrincipal struct{}

// WithPrincipal 将已认证身份主体注入上下文，供 HTTP API 与 MCP Server 跨包共享
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKeyPrincipal{}, p)
}

// PrincipalFromContext 从上下文提取身份主体；若未注入（如本地 stdio / 内部调用）返回 false
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(ctxKeyPrincipal{}).(Principal)
	return p, ok
}

// LocalAdminPrincipal 构造本地单机/stdio 管理员身份主体
func LocalAdminPrincipal(username string) Principal {
	u := strings.TrimSpace(username)
	if u == "" {
		u = "admin"
	}
	return Principal{
		UserID:      BuiltinAdminID,
		Username:    u,
		DisplayName: "本地管理员",
		Role:        storage.RoleAdmin,
	}
}

// Status 对外暴露的当前鉴权状态（绝不含密码/哈希/密钥）
type Status struct {
	Enabled           bool       `json:"enabled" doc:"是否已启用访问认证"`
	Authenticated     bool       `json:"authenticated" doc:"当前请求是否已通过认证"`
	ManagedByEnv      bool       `json:"managed_by_env" doc:"内置管理员密码是否由启动参数/环境变量锁定"`
	RequireUsername   bool       `json:"require_username" doc:"登录页是否需要输入用户名（仅内置单密码时为 false，存在多账号时自动为 true）"`
	Mode              string     `json:"mode" enum:"disabled,env,web,multi_user" doc:"当前认证模式"`
	SessionTTLSeconds int64      `json:"session_ttl_seconds" doc:"单次登录会话有效期（秒）"`
	User              *Principal `json:"user,omitempty" doc:"当前已登录用户身份摘要"`
}

// LockoutEntry 当前处于防爆破锁定状态的条目（供管理员审计与一键解封）
type LockoutEntry struct {
	Key           string `json:"key" doc:"锁定键（ip:<地址> 或 user:<账号>）"`
	Kind          string `json:"kind" enum:"ip,user"`
	Target        string `json:"target"`
	FailCount     int    `json:"fail_count"`
	RemainingSecs int    `json:"remaining_secs"`
	LockedUntilMs int64  `json:"locked_until_ms"`
}

// CreateUserInput 管理员新建用户入参
type CreateUserInput struct {
	Username    string           `json:"username"`
	DisplayName string           `json:"display_name,omitempty"`
	Password    string           `json:"password"`
	Role        storage.UserRole `json:"role" enum:"admin,member"`
}

// UpdateUserInput 管理员更新用户入参
type UpdateUserInput struct {
	DisplayName *string           `json:"display_name,omitempty"`
	Role        *storage.UserRole `json:"role,omitempty" enum:"admin,member"`
	Disabled    *bool             `json:"disabled,omitempty"`
	NewPassword *string           `json:"new_password,omitempty"`
}

type persistedAuthConfig struct {
	Enabled      bool   `json:"enabled"`
	PasswordHash string `json:"password_hash,omitempty"`
	Version      int64  `json:"version"`
	UpdatedAtMs  int64  `json:"updated_at_ms"`
}

type tokenPayload struct {
	UID  string `json:"uid,omitempty"` // 用户 ID（旧单密码令牌为空，兼容映射至 builtin-admin）
	User string `json:"u,omitempty"`   // 用户名
	Role string `json:"r,omitempty"`   // 角色
	Ver  int64  `json:"v"`             // 令牌版本号（改密/禁用/踢出后立即失效）
	Iat  int64  `json:"iat"`
	Exp  int64  `json:"exp"`
	Typ  string `json:"t"` // "web" | "api"
}

type failBucket struct {
	failures  []time.Time
	lockedTil time.Time
	lastSeen  time.Time
}

// Service 统一多账号、自适应单密码与四维防爆破核心服务
type Service struct {
	store          *storage.Store
	sessionTTL     time.Duration
	adminUsername  string
	trustedProxies []netip.Prefix
	maxFailSoft    int
	maxFailMedium  int
	maxFailHard    int
	failDelay      time.Duration

	mu           sync.RWMutex
	managedByEnv bool
	envHash      string
	envVersion   int64
	hmacSecret   []byte

	rateMu     sync.Mutex
	buckets    map[string]*failBucket
	grantStore *GrantRequestStore
}

// NewService 初始化统一认证与防爆破服务
func NewService(store *storage.Store, cfg Config) (*Service, error) {
	ttl := cfg.SessionTTL
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	adminUser := strings.TrimSpace(cfg.AdminUsername)
	if adminUser == "" {
		adminUser = "admin"
	}
	soft := cfg.MaxFailSoft
	if soft <= 0 {
		soft = 5
	}
	med := cfg.MaxFailMedium
	if med <= soft {
		med = soft * 2
	}
	hard := cfg.MaxFailHard
	if hard <= med {
		hard = med + 5
	}
	failDelay := cfg.FailDelay
	if failDelay == 0 {
		failDelay = 350 * time.Millisecond
	} else if failDelay < 0 {
		failDelay = 0
	}

	proxySpecs := cfg.TrustedProxies
	if len(proxySpecs) == 0 {
		proxySpecs = []string{"127.0.0.1/8", "::1/128"}
	}
	prefixes := parseTrustedPrefixes(proxySpecs)

	svc := &Service{
		store:          store,
		sessionTTL:     ttl,
		adminUsername:  adminUser,
		trustedProxies: prefixes,
		maxFailSoft:    soft,
		maxFailMedium:  med,
		maxFailHard:    hard,
		failDelay:      failDelay,
		buckets:        make(map[string]*failBucket),
		grantStore:     NewGrantRequestStore(),
	}

	if h := strings.TrimSpace(cfg.EnvPasswordHash); h != "" {
		if !isValidHashFormat(h) {
			return nil, core.NewError(core.CodeBadRequest, "DBSTUDIO_AUTH_PASSWORD_HASH 格式无效（应为 scrypt$...）", nil)
		}
		svc.managedByEnv = true
		svc.envHash = h
		svc.envVersion = stableHashVersion(h)
	} else if p := cfg.EnvPassword; p != "" {
		hashed, err := HashPassword(p)
		if err != nil {
			return nil, err
		}
		svc.managedByEnv = true
		svc.envHash = hashed
		svc.envVersion = stableHashVersion(p)
	}

	secret, err := svc.loadOrCreateHMACSecret(context.Background())
	if err != nil {
		return nil, err
	}
	svc.hmacSecret = secret
	return svc, nil
}

// SessionTTL 返回当前会话有效期
func (s *Service) SessionTTL() time.Duration {
	return s.sessionTTL
}

// AdminUsername 返回内置默认管理员用户名
func (s *Service) AdminUsername() string {
	return s.adminUsername
}

// HashPassword 使用纯 Go scrypt 生成带 16 字节随机盐的密码哈希串
func HashPassword(password string) (string, error) {
	if len(password) < 1 {
		return "", core.NewError(core.CodeBadRequest, "密码不能为空", nil)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", core.NewError(core.CodeInternal, "生成密码随机盐失败", err)
	}
	const (
		n      = 16384
		r      = 8
		p      = 1
		keyLen = 32
	)
	dk, err := scrypt.Key([]byte(password), salt, n, r, p, keyLen)
	if err != nil {
		return "", core.NewError(core.CodeInternal, "计算密码哈希失败", err)
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s", n, r, p, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPasswordHash 恒定时间校验密码与 scrypt 哈希是否匹配
func VerifyPasswordHash(password, encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	n, err1 := strconv.Atoi(parts[1])
	r, err2 := strconv.Atoi(parts[2])
	p, err3 := strconv.Atoi(parts[3])
	salt, err4 := hex.DecodeString(parts[4])
	expected, err5 := hex.DecodeString(parts[5])
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || len(expected) == 0 {
		return false
	}
	actual, err := scrypt.Key([]byte(password), salt, n, r, p, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

func isValidHashFormat(encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false
	}
	if _, err := strconv.Atoi(parts[1]); err != nil {
		return false
	}
	if _, err := strconv.Atoi(parts[2]); err != nil {
		return false
	}
	if _, err := strconv.Atoi(parts[3]); err != nil {
		return false
	}
	if _, err := hex.DecodeString(parts[4]); err != nil {
		return false
	}
	if _, err := hex.DecodeString(parts[5]); err != nil {
		return false
	}
	return true
}

func stableHashVersion(seed string) int64 {
	sum := sha256.Sum256([]byte("dbstudio-env-auth-ver:" + seed))
	var v int64
	for i := 0; i < 7; i++ {
		v = (v << 8) | int64(sum[i])
	}
	if v <= 0 {
		v = 1
	}
	return v
}

func (s *Service) loadOrCreateHMACSecret(ctx context.Context) ([]byte, error) {
	if s.store != nil {
		if raw, ok, err := s.store.GetSetting(ctx, settingAuthSecret); err == nil && ok && raw != "" {
			if decoded, decErr := base64.RawURLEncoding.DecodeString(raw); decErr == nil && len(decoded) >= 32 {
				return decoded, nil
			}
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, core.NewError(core.CodeInternal, "初始化鉴权签名密钥失败", err)
	}
	if s.store != nil {
		_ = s.store.SetSetting(ctx, settingAuthSecret, base64.RawURLEncoding.EncodeToString(buf))
	}
	return buf, nil
}

func (s *Service) builtinAdminState(ctx context.Context) (enabled bool, managedByEnv bool, hash string, ver int64) {
	s.mu.RLock()
	if s.managedByEnv {
		h, v := s.envHash, s.envVersion
		s.mu.RUnlock()
		return true, true, h, v
	}
	s.mu.RUnlock()

	cfg, ok := s.loadWebConfig(ctx)
	if !ok || !cfg.Enabled || cfg.PasswordHash == "" {
		return false, false, "", cfg.Version
	}
	return true, false, cfg.PasswordHash, cfg.Version
}

func (s *Service) hasMultiUsers(ctx context.Context) bool {
	if s.store == nil {
		return false
	}
	n, err := s.store.CountEnabledUsers(ctx)
	return err == nil && n > 0
}

func (s *Service) loadWebConfig(ctx context.Context) (persistedAuthConfig, bool) {
	if s.store == nil {
		return persistedAuthConfig{}, false
	}
	raw, ok, err := s.store.GetSetting(ctx, settingAuthConfig)
	if err != nil || !ok || raw == "" {
		return persistedAuthConfig{}, false
	}
	var cfg persistedAuthConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return persistedAuthConfig{}, false
	}
	return cfg, true
}

func (s *Service) saveWebConfig(ctx context.Context, cfg persistedAuthConfig) error {
	if s.store == nil {
		return core.NewError(core.CodeInternal, "本地配置仓库未初始化，无法持久化密码设置", nil)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return core.NewError(core.CodeInternal, "序列化密码配置失败", err)
	}
	return s.store.SetSetting(ctx, settingAuthConfig, string(raw))
}

// IsEnabled 返回当前是否启用了任意形式的登录验证（单密码或多账号）
func (s *Service) IsEnabled(ctx context.Context) bool {
	builtinOn, _, _, _ := s.builtinAdminState(ctx)
	if builtinOn {
		return true
	}
	return s.hasMultiUsers(ctx)
}

// Status 返回当前服务鉴权状态与当前令牌所属用户身份
func (s *Service) Status(ctx context.Context, token string) Status {
	builtinOn, byEnv, _, _ := s.builtinAdminState(ctx)
	multiOn := s.hasMultiUsers(ctx)
	enabled := builtinOn || multiOn

	mode := "disabled"
	if multiOn {
		mode = "multi_user"
	} else if byEnv {
		mode = "env"
	} else if builtinOn {
		mode = "web"
	}

	if !enabled {
		localAdmin := s.defaultLocalPrincipal()
		return Status{
			Enabled:           false,
			Authenticated:     true,
			ManagedByEnv:      false,
			RequireUsername:   false,
			Mode:              mode,
			SessionTTLSeconds: int64(s.sessionTTL.Seconds()),
			User:              &localAdmin,
		}
	}

	p, ok := s.Authenticate(ctx, token)
	var userPtr *Principal
	if ok {
		userPtr = &p
	}
	return Status{
		Enabled:           true,
		Authenticated:     ok,
		ManagedByEnv:      byEnv,
		RequireUsername:   multiOn,
		Mode:              mode,
		SessionTTLSeconds: int64(s.sessionTTL.Seconds()),
		User:              userPtr,
	}
}

func (s *Service) defaultLocalPrincipal() Principal {
	return Principal{
		UserID:      BuiltinAdminID,
		Username:    s.adminUsername,
		DisplayName: "本地管理员",
		Role:        storage.RoleAdmin,
	}
}

// VerifyToken 校验客户端携带的会话令牌是否有效（未启用认证时恒返回 true）
func (s *Service) VerifyToken(ctx context.Context, token string) bool {
	_, ok := s.Authenticate(ctx, token)
	return ok
}

// Authenticate 解析并验证令牌，返回实时校验后的用户主体（自动核查禁用态、令牌版本与有状态策略令牌）
func (s *Service) Authenticate(ctx context.Context, token string) (Principal, bool) {
	return s.AuthenticateWithIP(ctx, token, "")
}

// AuthenticateWithIP 解析并验证令牌（支持记录有状态 API 令牌最近访问 IP 与节流刷新使用时间）
func (s *Service) AuthenticateWithIP(ctx context.Context, token, clientIP string) (Principal, bool) {
	trimmed := strings.TrimSpace(token)
	// 优先处理有状态分级策略令牌：即使单机未开启登录密码，显式携带 dbs_pat_ 也必须严格执行其降权策略与吊销校验
	if strings.HasPrefix(trimmed, APITokenPrefix) {
		return s.authenticatePolicyToken(ctx, trimmed, clientIP)
	}

	if !s.IsEnabled(ctx) {
		return s.defaultLocalPrincipal(), true
	}
	p, ok := s.parseSignedToken(trimmed)
	if !ok {
		return Principal{}, false
	}

	uid := strings.TrimSpace(p.UID)
	// 兼容旧单密码令牌（无 uid）与内置管理员令牌
	if uid == "" || uid == BuiltinAdminID {
		enabled, _, _, ver := s.builtinAdminState(ctx)
		if !enabled || p.Ver != ver {
			return Principal{}, false
		}
		return Principal{
			UserID:      BuiltinAdminID,
			Username:    s.adminUsername,
			DisplayName: "系统管理员",
			Role:        storage.RoleAdmin,
		}, true
	}

	if s.store == nil {
		return Principal{}, false
	}
	u, err := s.store.GetUserByID(ctx, uid)
	if err != nil || u.Disabled || u.TokenVersion != p.Ver {
		return Principal{}, false
	}
	return Principal{
		UserID:      u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
	}, true
}

func (s *Service) authenticatePolicyToken(ctx context.Context, rawToken, clientIP string) (Principal, bool) {
	if s.store == nil {
		return Principal{}, false
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	hashHex := hex.EncodeToString(sum[:])
	rec, err := s.store.GetAPITokenByHash(ctx, hashHex)
	if err != nil {
		return Principal{}, false
	}
	now := time.Now().UnixMilli()
	if rec.RevokedAtMs > 0 {
		return Principal{}, false
	}
	if rec.ExpiresAtMs > 0 && rec.ExpiresAtMs <= now {
		return Principal{}, false
	}

	policy := rec.Policy.Normalize()
	var out Principal
	if rec.OwnerUserID == "" || rec.OwnerUserID == BuiltinAdminID {
		out = Principal{
			UserID:      BuiltinAdminID,
			Username:    s.adminUsername,
			DisplayName: "系统管理员",
			Role:        storage.RoleAdmin,
			TokenID:     rec.ID,
			TokenName:   rec.Name,
			ClientIP:    clientIP,
			TokenPolicy: &policy,
		}
	} else {
		u, uErr := s.store.GetUserByID(ctx, rec.OwnerUserID)
		if uErr != nil || u.Disabled {
			return Principal{}, false
		}
		if u.Role != storage.RoleAdmin {
			policy = stripAdminConnScope(policy)
		}
		out = Principal{
			UserID:      u.ID,
			Username:    u.Username,
			DisplayName: u.DisplayName,
			Role:        u.Role,
			TokenID:     rec.ID,
			TokenName:   rec.Name,
			ClientIP:    clientIP,
			TokenPolicy: &policy,
		}
	}

	s.store.TouchAPITokenUsage(ctx, rec.ID, rec.LastUsedAtMs, rec.LastUsedIP, clientIP)
	return out, true
}

func stripAdminConnScope(pol storage.APITokenPolicy) storage.APITokenPolicy {
	pol.AllowConnManage = false
	if len(pol.Scopes) > 0 {
		kept := make([]string, 0, len(pol.Scopes))
		for _, sc := range pol.Scopes {
			if sc != storage.ScopeAdminConnections {
				kept = append(kept, sc)
			}
		}
		pol.Scopes = kept
	}
	return pol.Normalize()
}

// Login 向下兼容单密码登录入口（自动以内置管理员用户名登录）
func (s *Service) Login(ctx context.Context, clientIP, password string) (string, time.Time, error) {
	tok, exp, _, err := s.LoginWithUser(ctx, clientIP, "", password)
	return tok, exp, err
}

// LoginWithUser 统一登录入口（兼容单密码省略用户名与多账号账号+密码；内建 IP+账号双维度防爆破与审计）
func (s *Service) LoginWithUser(ctx context.Context, clientIP, username, password string) (string, time.Time, Principal, error) {
	builtinOn, _, builtinHash, builtinVer := s.builtinAdminState(ctx)
	multiOn := s.hasMultiUsers(ctx)
	if !builtinOn && !multiOn {
		p := s.defaultLocalPrincipal()
		exp := time.Now().Add(s.sessionTTL)
		tok, err := s.signPrincipalToken(p, builtinVer, exp, "web")
		return tok, exp, p, err
	}

	uname := strings.TrimSpace(username)
	if uname == "" {
		if multiOn {
			return "", time.Time{}, Principal{}, core.NewError(core.CodeBadRequest, "请输入登录用户名", nil)
		}
		uname = s.adminUsername
	}
	normUser := strings.ToLower(uname)
	ipKey := "ip:" + normalizeIPKey(clientIP)
	userKey := "user:" + normUser

	// 双维度防爆破检查：IP 或账号任一处于锁定状态立即拒绝
	if waitIP := s.checkLockout(ipKey); waitIP > 0 {
		s.audit(ctx, "locked", uname, clientIP, fmt.Sprintf("来源 IP 处于防爆破锁定中（剩余 %d 秒）", waitIP))
		return "", time.Time{}, Principal{}, core.NewError(
			core.CodeTooManyReqs,
			fmt.Sprintf("登录失败次数过多，来源 IP 已临时锁定，请 %d 秒后再试", waitIP),
			nil,
		)
	}
	if waitUser := s.checkLockout(userKey); waitUser > 0 {
		s.audit(ctx, "locked", uname, clientIP, fmt.Sprintf("账号处于防爆破锁定中（剩余 %d 秒）", waitUser))
		return "", time.Time{}, Principal{}, core.NewError(
			core.CodeTooManyReqs,
			fmt.Sprintf("该账号连续登录失败次数过多，已临时锁定 %d 秒，请联系管理员解封或稍后重试", waitUser),
			nil,
		)
	}

	// 1. 优先查 users 表（支持管理员创建与自定义账号）
	var matchedPrincipal Principal
	var matchedVer int64
	var authOK bool
	var disabledReason string

	if s.store != nil {
		if u, err := s.store.GetUserByUsername(ctx, uname); err == nil {
			if u.Disabled {
				disabledReason = "该账号已被管理员禁用"
			} else if VerifyPasswordHash(password, u.PasswordHash) {
				authOK = true
				matchedPrincipal = Principal{
					UserID:      u.ID,
					Username:    u.Username,
					DisplayName: u.DisplayName,
					Role:        u.Role,
				}
				matchedVer = u.TokenVersion
				s.store.TouchUserLogin(ctx, u.ID)
			}
		}
	}

	// 2. 若未命中 users 表，且用户名匹配内置管理员且启用了内置密码，校验内置密码
	if !authOK && disabledReason == "" && builtinOn && strings.EqualFold(uname, s.adminUsername) {
		if VerifyPasswordHash(password, builtinHash) {
			authOK = true
			matchedPrincipal = Principal{
				UserID:      BuiltinAdminID,
				Username:    s.adminUsername,
				DisplayName: "系统管理员",
				Role:        storage.RoleAdmin,
			}
			matchedVer = builtinVer
		}
	}

	if !authOK {
		// 统一失败延迟，阻断高速撞库与用户名存在性时序探测
		if s.failDelay > 0 {
			time.Sleep(s.failDelay)
		}
		lockIP := s.recordFailure(ipKey)
		lockUser := s.recordFailure(userKey)
		if disabledReason != "" {
			s.audit(ctx, "login_fail", uname, clientIP, disabledReason)
			return "", time.Time{}, Principal{}, core.NewError(core.CodeUnauthorized, disabledReason, nil)
		}
		if lockIP > 0 || lockUser > 0 {
			wait := max(lockIP, lockUser)
			s.audit(ctx, "locked", uname, clientIP, fmt.Sprintf("密码连续错误触发防爆破锁定（%d 秒）", wait))
			return "", time.Time{}, Principal{}, core.NewError(
				core.CodeTooManyReqs,
				fmt.Sprintf("密码连续错误次数过多，已触发防爆破保护锁定 %d 秒", wait),
				nil,
			)
		}
		s.audit(ctx, "login_fail", uname, clientIP, "用户名或密码不正确")
		msg := "访问密码不正确"
		if multiOn {
			msg = "用户名或密码不正确"
		}
		return "", time.Time{}, Principal{}, core.NewError(core.CodeUnauthorized, msg, nil)
	}

	// 登录成功：清除该 IP 与账号的失败计数
	s.clearFailures(ipKey)
	s.clearFailures(userKey)
	s.audit(ctx, "login_ok", matchedPrincipal.Username, clientIP, fmt.Sprintf("登录成功（角色：%s）", matchedPrincipal.Role))

	exp := time.Now().Add(s.sessionTTL)
	tok, err := s.signPrincipalToken(matchedPrincipal, matchedVer, exp, "web")
	if err != nil {
		return "", time.Time{}, Principal{}, err
	}
	return tok, exp, matchedPrincipal, nil
}

// UpdatePassword 启用或修改内置单密码（若当前登录的是普通/多账号用户，则修改该用户自己的密码）
func (s *Service) UpdatePassword(ctx context.Context, currentPassword, newPassword string) (string, time.Time, error) {
	return s.ChangeOwnPassword(ctx, Principal{
		UserID:      BuiltinAdminID,
		Username:    s.adminUsername,
		DisplayName: "系统管理员",
		Role:        storage.RoleAdmin,
	}, "", currentPassword, newPassword)
}

// ChangeOwnPassword 修改当前登录用户自己的密码（并刷新当前令牌、令旧会话立即失效）
func (s *Service) ChangeOwnPassword(ctx context.Context, actor Principal, clientIP, currentPassword, newPassword string) (string, time.Time, error) {
	if len(strings.TrimSpace(newPassword)) < 4 {
		return "", time.Time{}, core.NewError(core.CodeBadRequest, "新密码长度至少为 4 位", nil)
	}

	// 内置管理员账号：修改 Web 单密码配置
	if actor.UserID == "" || actor.UserID == BuiltinAdminID {
		enabled, byEnv, oldHash, oldVer := s.builtinAdminState(ctx)
		if byEnv {
			return "", time.Time{}, core.NewError(core.CodeConflict, "当前管理员密码由启动参数或环境变量锁定管理，无法在页面修改", nil)
		}
		if enabled && !VerifyPasswordHash(currentPassword, oldHash) {
			return "", time.Time{}, core.NewError(core.CodeUnauthorized, "当前密码不正确", nil)
		}
		newHash, err := HashPassword(newPassword)
		if err != nil {
			return "", time.Time{}, err
		}
		newVer := oldVer + 1
		if newVer <= 0 {
			newVer = 1
		}
		cfg := persistedAuthConfig{
			Enabled:      true,
			PasswordHash: newHash,
			Version:      newVer,
			UpdatedAtMs:  time.Now().UnixMilli(),
		}
		if err := s.saveWebConfig(ctx, cfg); err != nil {
			return "", time.Time{}, err
		}
		s.audit(ctx, "password_changed", s.adminUsername, clientIP, "已更新内置管理员访问密码")
		p := Principal{
			UserID:      BuiltinAdminID,
			Username:    s.adminUsername,
			DisplayName: "系统管理员",
			Role:        storage.RoleAdmin,
		}
		exp := time.Now().Add(s.sessionTTL)
		tok, err := s.signPrincipalToken(p, newVer, exp, "web")
		return tok, exp, err
	}

	// 数据库用户表中的账号
	if s.store == nil {
		return "", time.Time{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	u, err := s.store.GetUserByID(ctx, actor.UserID)
	if err != nil {
		return "", time.Time{}, err
	}
	if !VerifyPasswordHash(currentPassword, u.PasswordHash) {
		return "", time.Time{}, core.NewError(core.CodeUnauthorized, "当前密码不正确", nil)
	}
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return "", time.Time{}, err
	}
	u.PasswordHash = newHash
	u.TokenVersion++
	if _, err := s.store.UpdateUser(ctx, u); err != nil {
		return "", time.Time{}, err
	}
	s.audit(ctx, "password_changed", u.Username, clientIP, "用户自助修改登录密码")
	p := Principal{
		UserID:      u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		Role:        u.Role,
	}
	exp := time.Now().Add(s.sessionTTL)
	tok, err := s.signPrincipalToken(p, u.TokenVersion, exp, "web")
	return tok, exp, err
}

// DisablePassword 关闭 Web 端单密码验证（多账号存在或环境变量锁定时不允许直接关闭）
func (s *Service) DisablePassword(ctx context.Context, currentPassword string) error {
	enabled, byEnv, oldHash, oldVer := s.builtinAdminState(ctx)
	if byEnv {
		return core.NewError(core.CodeConflict, "当前访问密码由启动参数或环境变量锁定管理，无法在页面关闭", nil)
	}
	if s.hasMultiUsers(ctx) {
		return core.NewError(core.CodeConflict, "当前存在已启用的多账号用户，请先删除或禁用其他成员后再关闭登录验证", nil)
	}
	if !enabled {
		return nil
	}
	if !VerifyPasswordHash(currentPassword, oldHash) {
		return core.NewError(core.CodeUnauthorized, "当前密码不正确", nil)
	}
	cfg := persistedAuthConfig{
		Enabled:     false,
		Version:     oldVer + 1,
		UpdatedAtMs: time.Now().UnixMilli(),
	}
	return s.saveWebConfig(ctx, cfg)
}

// IssueAPIToken 为当前已认证用户签发用于 CLI / 远程 Streamable HTTP MCP 的 Bearer Token
func (s *Service) IssueAPIToken(ctx context.Context, ttl time.Duration) (string, time.Time, error) {
	return s.IssueAPITokenFor(ctx, s.defaultLocalPrincipal(), ttl)
}

// IssueAPITokenFor 为指定身份签发 Bearer Token
func (s *Service) IssueAPITokenFor(ctx context.Context, p Principal, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	var ver int64 = 1
	if p.UserID == "" || p.UserID == BuiltinAdminID {
		_, _, _, ver = s.builtinAdminState(ctx)
		p = Principal{
			UserID:      BuiltinAdminID,
			Username:    s.adminUsername,
			DisplayName: "系统管理员",
			Role:        storage.RoleAdmin,
		}
	} else if s.store != nil {
		if u, err := s.store.GetUserByID(ctx, p.UserID); err == nil {
			ver = u.TokenVersion
		}
	}
	exp := time.Now().Add(ttl)
	tok, err := s.signPrincipalToken(p, ver, exp, "api")
	return tok, exp, err
}

// ---- 管理员多账号管理能力 ----

func (s *Service) ListUsers(ctx context.Context) ([]storage.UserRecord, error) {
	if s.store == nil {
		return []storage.UserRecord{}, nil
	}
	return s.store.ListUsers(ctx)
}

func (s *Service) CreateUser(ctx context.Context, actor Principal, clientIP string, in CreateUserInput) (storage.UserRecord, error) {
	if !actor.IsAdmin() {
		return storage.UserRecord{}, core.NewError(core.CodeForbidden, "仅管理员可创建用户", nil)
	}
	if s.store == nil {
		return storage.UserRecord{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	uname := strings.TrimSpace(in.Username)
	if strings.EqualFold(uname, s.adminUsername) {
		return storage.UserRecord{}, core.NewError(core.CodeConflict, fmt.Sprintf("用户名「%s」为系统内置管理员保留名，请更换其他用户名", s.adminUsername), nil)
	}
	if len(strings.TrimSpace(in.Password)) < 4 {
		return storage.UserRecord{}, core.NewError(core.CodeBadRequest, "初始密码长度至少为 4 位", nil)
	}
	hash, err := HashPassword(in.Password)
	if err != nil {
		return storage.UserRecord{}, err
	}
	role := in.Role
	if role != storage.RoleAdmin {
		role = storage.RoleMember
	}
	created, err := s.store.CreateUser(ctx, storage.UserRecord{
		Username:     uname,
		DisplayName:  strings.TrimSpace(in.DisplayName),
		Role:         role,
		PasswordHash: hash,
	})
	if err != nil {
		return storage.UserRecord{}, err
	}
	s.audit(ctx, "user_created", actor.Username, clientIP, fmt.Sprintf("创建用户 %s（角色：%s）", created.Username, created.Role))
	return created, nil
}

func (s *Service) UpdateUser(ctx context.Context, actor Principal, clientIP, userID string, in UpdateUserInput) (storage.UserRecord, error) {
	if !actor.IsAdmin() {
		return storage.UserRecord{}, core.NewError(core.CodeForbidden, "仅管理员可修改用户信息", nil)
	}
	if s.store == nil {
		return storage.UserRecord{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		return storage.UserRecord{}, err
	}
	if in.DisplayName != nil {
		u.DisplayName = strings.TrimSpace(*in.DisplayName)
	}
	if in.Role != nil && (*in.Role == storage.RoleAdmin || *in.Role == storage.RoleMember) {
		if u.ID == actor.UserID && *in.Role != storage.RoleAdmin {
			return storage.UserRecord{}, core.NewError(core.CodeConflict, "不能将当前登录的管理员自己降级为普通成员", nil)
		}
		u.Role = *in.Role
	}
	if in.Disabled != nil {
		if u.ID == actor.UserID && *in.Disabled {
			return storage.UserRecord{}, core.NewError(core.CodeConflict, "不能禁用当前正在登录的管理员自己", nil)
		}
		if *in.Disabled != u.Disabled {
			u.Disabled = *in.Disabled
			u.TokenVersion++ // 禁用立即踢出已登录会话
		}
	}
	if in.NewPassword != nil && strings.TrimSpace(*in.NewPassword) != "" {
		if len(strings.TrimSpace(*in.NewPassword)) < 4 {
			return storage.UserRecord{}, core.NewError(core.CodeBadRequest, "新密码长度至少为 4 位", nil)
		}
		h, hErr := HashPassword(*in.NewPassword)
		if hErr != nil {
			return storage.UserRecord{}, hErr
		}
		u.PasswordHash = h
		u.TokenVersion++ // 重置密码立即踢出旧会话
	}
	updated, err := s.store.UpdateUser(ctx, u)
	if err != nil {
		return storage.UserRecord{}, err
	}
	s.audit(ctx, "user_updated", actor.Username, clientIP, fmt.Sprintf("更新用户 %s（角色：%s，禁用：%v）", updated.Username, updated.Role, updated.Disabled))
	return updated, nil
}

func (s *Service) DeleteUser(ctx context.Context, actor Principal, clientIP, userID string) error {
	if !actor.IsAdmin() {
		return core.NewError(core.CodeForbidden, "仅管理员可删除用户", nil)
	}
	if s.store == nil {
		return core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	if strings.TrimSpace(userID) == actor.UserID {
		return core.NewError(core.CodeConflict, "不能删除当前正在登录的管理员账号", nil)
	}
	u, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteUser(ctx, u.ID); err != nil {
		return err
	}
	s.audit(ctx, "user_deleted", actor.Username, clientIP, fmt.Sprintf("删除用户 %s", u.Username))
	return nil
}

func (s *Service) ListAudits(ctx context.Context, limit int) ([]storage.AuthAuditEntry, error) {
	if s.store == nil {
		return []storage.AuthAuditEntry{}, nil
	}
	return s.store.ListAuthAudits(ctx, limit)
}

// ListLockouts 返回当前处于防爆破锁定状态的全部 IP / 账号条目
func (s *Service) ListLockouts() []LockoutEntry {
	now := time.Now()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()

	out := make([]LockoutEntry, 0)
	for key, b := range s.buckets {
		if now.Before(b.lockedTil) {
			kind := "ip"
			target := strings.TrimPrefix(key, "ip:")
			if strings.HasPrefix(key, "user:") {
				kind = "user"
				target = strings.TrimPrefix(key, "user:")
			}
			rem := int(b.lockedTil.Sub(now).Seconds())
			if rem < 1 {
				rem = 1
			}
			out = append(out, LockoutEntry{
				Key:           key,
				Kind:          kind,
				Target:        target,
				FailCount:     len(b.failures),
				RemainingSecs: rem,
				LockedUntilMs: b.lockedTil.UnixMilli(),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RemainingSecs > out[j].RemainingSecs })
	return out
}

// UnlockKey 管理员手动解除指定 IP/账号（或留空解除全部）的防爆破锁定
func (s *Service) UnlockKey(ctx context.Context, actor Principal, clientIP, key string) {
	k := strings.TrimSpace(key)
	s.rateMu.Lock()
	if k == "" || k == "*" {
		s.buckets = make(map[string]*failBucket)
	} else {
		delete(s.buckets, k)
	}
	s.rateMu.Unlock()
	target := k
	if target == "" {
		target = "全部锁定项"
	}
	s.audit(ctx, "unlock", actor.Username, clientIP, "管理员手动解除防爆破锁定: "+target)
}

func (s *Service) audit(ctx context.Context, event, username, clientIP, detail string) {
	if s.store == nil {
		return
	}
	s.store.AppendAuthAudit(ctx, storage.AuthAuditEntry{
		Event:    event,
		Username: username,
		ClientIP: clientIP,
		Detail:   detail,
	})
}

func (s *Service) signPrincipalToken(p Principal, ver int64, exp time.Time, typ string) (string, error) {
	payload := tokenPayload{
		UID:  p.UserID,
		User: p.Username,
		Role: string(p.Role),
		Ver:  ver,
		Iat:  time.Now().Unix(),
		Exp:  exp.Unix(),
		Typ:  typ,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", core.NewError(core.CodeInternal, "签发会话令牌失败", err)
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(raw)
	sig := s.computeMAC(payloadB64)
	return payloadB64 + "." + sig, nil
}

func (s *Service) parseSignedToken(token string) (tokenPayload, bool) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return tokenPayload{}, false
	}
	dot := strings.IndexByte(tok, '.')
	if dot <= 0 || dot >= len(tok)-1 {
		return tokenPayload{}, false
	}
	payloadB64 := tok[:dot]
	sig := tok[dot+1:]
	expectedSig := s.computeMAC(payloadB64)
	if subtle.ConstantTimeCompare([]byte(sig), []byte(expectedSig)) != 1 {
		return tokenPayload{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return tokenPayload{}, false
	}
	var p tokenPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return tokenPayload{}, false
	}
	if time.Now().Unix() > p.Exp {
		return tokenPayload{}, false
	}
	return p, true
}

func (s *Service) computeMAC(data string) string {
	s.mu.RLock()
	secret := s.hmacSecret
	s.mu.RUnlock()
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(data))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Service) checkLockout(key string) int {
	now := time.Now()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	b, ok := s.buckets[key]
	if !ok {
		return 0
	}
	if now.Before(b.lockedTil) {
		sec := int(b.lockedTil.Sub(now).Seconds())
		if sec < 1 {
			sec = 1
		}
		return sec
	}
	return 0
}

// recordFailure 记录一次失败并在触达软/中/重三档阈值时应用阶梯锁定，返回触发锁定秒数（0 表示未锁）
func (s *Service) recordFailure(key string) int {
	now := time.Now()
	cutoff := now.Add(-rateWindow)

	s.rateMu.Lock()
	defer s.rateMu.Unlock()

	if len(s.buckets) >= maxRateBuckets {
		s.evictRateBucketsLocked(now, cutoff)
	}
	b, ok := s.buckets[key]
	if !ok {
		b = &failBucket{}
		s.buckets[key] = b
	}
	kept := b.failures[:0]
	for _, ts := range b.failures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	b.failures = kept
	b.lastSeen = now

	var lockDur time.Duration
	switch {
	case len(b.failures) >= s.maxFailHard:
		lockDur = 30 * time.Minute
	case len(b.failures) >= s.maxFailMedium:
		lockDur = 5 * time.Minute
	case len(b.failures) >= s.maxFailSoft:
		lockDur = 1 * time.Minute
	}
	if lockDur > 0 {
		b.lockedTil = now.Add(lockDur)
		return int(lockDur.Seconds())
	}
	return 0
}

func (s *Service) evictRateBucketsLocked(now, cutoff time.Time) {
	for k, b := range s.buckets {
		if now.After(b.lockedTil) && b.lastSeen.Before(cutoff) {
			delete(s.buckets, k)
		}
	}
	// 若仍超上限，淘汰最久未活跃的一半条目防 OOM
	if len(s.buckets) >= maxRateBuckets {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(s.buckets))
		for k, b := range s.buckets {
			all = append(all, kv{k: k, t: b.lastSeen})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		drop := len(all) / 2
		for i := 0; i < drop; i++ {
			delete(s.buckets, all[i].k)
		}
	}
}

func (s *Service) clearFailures(key string) {
	s.rateMu.Lock()
	delete(s.buckets, key)
	s.rateMu.Unlock()
}

// ExtractClientIP 基于可信反代信任链安全提取真实客户端 IP（防伪造 X-Forwarded-For 绕过限流）
func (s *Service) ExtractClientIP(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	remoteIP := parseRemoteIP(r.RemoteAddr)
	if !s.isTrustedProxy(remoteIP) {
		// 非可信反代直连：完全忽略客户端可能伪造的 X-Forwarded-For / X-Real-IP
		if remoteIP.IsValid() {
			return remoteIP.String()
		}
		return strings.TrimSpace(r.RemoteAddr)
	}

	// 可信反代（如本机 Nginx / Caddy）：从右往左剥离可信代理，取最右侧首个真实公网/来源 IP
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			addr, err := netip.ParseAddr(cand)
			if err != nil {
				continue
			}
			addr = addr.Unmap()
			if !s.isTrustedProxy(addr) {
				return addr.String()
			}
		}
		// 若全链路都在可信网段（如内网调试），回退取最右侧有效 IP
		for i := len(parts) - 1; i >= 0; i-- {
			if addr, err := netip.ParseAddr(strings.TrimSpace(parts[i])); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, err := netip.ParseAddr(xri); err == nil {
			return addr.Unmap().String()
		}
	}
	if remoteIP.IsValid() {
		return remoteIP.String()
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// IsTrustedProxyAddr 判断直连对端地址（如 r.RemoteAddr）是否属于配置的可信反代网段
func (s *Service) IsTrustedProxyAddr(remoteAddr string) bool {
	if s == nil {
		return IsLoopbackRemoteAddr(remoteAddr)
	}
	return s.isTrustedProxy(parseRemoteIP(remoteAddr))
}

// IsLoopbackRemoteAddr 判断 r.RemoteAddr 是否为本机环回地址（auth 服务未注入时的默认反代信任基线）
func IsLoopbackRemoteAddr(remoteAddr string) bool {
	addr := parseRemoteIP(remoteAddr)
	return addr.IsValid() && addr.Unmap().IsLoopback()
}

func (s *Service) isTrustedProxy(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, pfx := range s.trustedProxies {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func parseTrustedPrefixes(specs []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(specs))
	for _, raw := range specs {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if pfx, err := netip.ParsePrefix(t); err == nil {
			out = append(out, pfx)
			continue
		}
		if addr, err := netip.ParseAddr(t); err == nil {
			addr = addr.Unmap()
			bits := 32
			if addr.Is6() {
				bits = 128
			}
			out = append(out, netip.PrefixFrom(addr, bits))
		}
	}
	return out
}

func parseRemoteIP(remoteAddr string) netip.Addr {
	ra := strings.TrimSpace(remoteAddr)
	if ra == "" {
		return netip.Addr{}
	}
	if host, _, err := net.SplitHostPort(ra); err == nil {
		ra = host
	}
	if addr, err := netip.ParseAddr(strings.Trim(ra, "[]")); err == nil {
		return addr.Unmap()
	}
	return netip.Addr{}
}

func normalizeIPKey(ip string) string {
	t := strings.TrimSpace(ip)
	if t == "" {
		return "unknown"
	}
	return t
}

// ExtractTokenFromRequest 按优先级从 HTTP 请求提取令牌：Authorization Bearer > Cookie
func ExtractTokenFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); authz != "" {
		if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
			return strings.TrimSpace(authz[7:])
		}
	}
	if ck, err := r.Cookie(CookieName); err == nil && ck != nil {
		return strings.TrimSpace(ck.Value)
	}
	return ""
}

// CreatePolicyTokenInput 创建持久化分级权限 API / MCP 令牌入参
type CreatePolicyTokenInput struct {
	Name           string                 `json:"name" doc:"令牌备注名称（如 T3 Code / Kingbase 开发巡检）"`
	TTLDays        int                    `json:"ttl_days,omitempty" doc:"有效天数（默认 90 天，0 表示永不过期，最大 3650 天）"`
	NeverExpires   bool                   `json:"never_expires,omitempty" doc:"是否永不过期"`
	Policy         storage.APITokenPolicy `json:"policy" doc:"令牌绑定的分级访问与脱敏策略"`
	GrantRequestID string                 `json:"grant_request_id,omitempty" doc:"可选：关联的 AI 预填短链申请单 ID（签发成功后原子消费销毁，防二次复用）"`
}

// CreatePolicyToken 为当前已登录用户签发持久化分级权限 API/MCP 令牌（明文仅返回一次，库内仅存 SHA-256）
func (s *Service) CreatePolicyToken(ctx context.Context, actor Principal, clientIP string, in CreatePolicyTokenInput) (string, storage.APITokenRecord, error) {
	if s.store == nil {
		return "", storage.APITokenRecord{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	if actor.TokenPolicy != nil {
		return "", storage.APITokenRecord{}, core.NewError(core.CodeForbidden, "禁止使用 API 令牌再次签发新令牌，请通过浏览器登录会话操作", nil)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return "", storage.APITokenRecord{}, core.NewError(core.CodeBadRequest, "请输入令牌备注名称", nil)
	}
	grantID := strings.TrimSpace(in.GrantRequestID)
	if grantID != "" && s.grantStore != nil {
		// 先核验申请单仍有效，防止已消费/过期短链被重复提交签发
		if _, gErr := s.grantStore.Get(grantID); gErr != nil {
			return "", storage.APITokenRecord{}, core.NewError(core.CodeConflict, "关联的 AI 权限申请单已过期或已被处理，请重新发起申请", gErr)
		}
	}
	policy := in.Policy.Normalize()
	if !actor.IsAdmin() {
		policy = stripAdminConnScope(policy)
	}

	// 权限交集校验：禁止普通成员将无权访问的他人私有连接写入令牌策略
	authOn := s.IsEnabled(ctx)
	for cid := range policy.ConnPolicies {
		ok, err := s.store.CanUserAccessConnection(ctx, cid, actor.UserID, !authOn)
		if err != nil {
			return "", storage.APITokenRecord{}, err
		}
		if !ok {
			return "", storage.APITokenRecord{}, core.NewError(core.CodeForbidden, "无权为他人私有数据库连接签发访问策略: "+cid, nil)
		}
	}

	var expiresAtMs int64
	if !in.NeverExpires {
		days := in.TTLDays
		if days <= 0 {
			days = 90
		}
		if days > 3650 {
			days = 3650
		}
		expiresAtMs = time.Now().Add(time.Duration(days) * 24 * time.Hour).UnixMilli()
	}

	rawRand := make([]byte, 24)
	if _, err := rand.Read(rawRand); err != nil {
		return "", storage.APITokenRecord{}, core.NewError(core.CodeInternal, "生成高熵随机令牌失败", err)
	}
	id := "pat-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	shortTag := id[4:10]
	secretHex := hex.EncodeToString(rawRand)
	plainToken := fmt.Sprintf("%s%s_%s", APITokenPrefix, shortTag, secretHex)
	prefix := plainToken
	if len(prefix) > 19 {
		prefix = prefix[:19] + "..."
	}
	sum := sha256.Sum256([]byte(plainToken))
	hashHex := hex.EncodeToString(sum[:])

	ownerID := actor.UserID
	if ownerID == "" {
		ownerID = BuiltinAdminID
	}
	ownerName := actor.Username
	if ownerName == "" {
		ownerName = s.adminUsername
	}

	rec, err := s.store.CreateAPIToken(ctx, storage.APITokenRecord{
		ID:            id,
		Name:          name,
		TokenPrefix:   prefix,
		OwnerUserID:   ownerID,
		OwnerUsername: ownerName,
		Policy:        policy,
		ExpiresAtMs:   expiresAtMs,
		CreatedAtMs:   time.Now().UnixMilli(),
	}, hashHex)
	if err != nil {
		return "", storage.APITokenRecord{}, err
	}
	auditDetail := fmt.Sprintf("签发分级 API 令牌 %q (%s, scope=%s)", rec.Name, rec.ID, rec.Policy.ScopeMode)
	if grantID != "" && s.grantStore != nil {
		if consumed, ok := s.grantStore.Consume(grantID); ok {
			auditDetail += fmt.Sprintf(" [via grant=%s req_ip=%s]", consumed.RequestID, consumed.RequesterIP)
		}
	}
	s.audit(ctx, "token_created", ownerName, clientIP, auditDetail)
	return plainToken, rec, nil
}

// UpdatePolicyTokenInput 同归属人原地扩容/续期现有未吊销 API 令牌入参
type UpdatePolicyTokenInput struct {
	Name           string                 `json:"name,omitempty" doc:"可选：更新令牌备注名（留空保持原名）"`
	TTLDays        int                    `json:"ttl_days,omitempty" doc:"可选：从当前时间起重新计算有效天数（>0 更新过期时间；0 保持不变除非 never_expires=true）"`
	NeverExpires   bool                   `json:"never_expires,omitempty" doc:"是否设为永不过期"`
	KeepExpiry     bool                   `json:"keep_expiry,omitempty" doc:"是否保持原过期时间不变"`
	Policy         storage.APITokenPolicy `json:"policy" doc:"更新后的完整分级访问与脱敏策略"`
	GrantRequestID string                 `json:"grant_request_id,omitempty" doc:"可选：关联的 AI 预填短链申请单 ID（原地更新成功后原子消费销毁）"`
}

// UpdatePolicyToken 同归属人原地热更新未吊销令牌的权限策略与有效期（客户端免重配 dbs_pat_ 即刻生效，绝不允许跨账号或复活已吊销令牌）
func (s *Service) UpdatePolicyToken(ctx context.Context, actor Principal, clientIP, tokenID string, in UpdatePolicyTokenInput) (storage.APITokenRecord, error) {
	if s.store == nil {
		return storage.APITokenRecord{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	if actor.TokenPolicy != nil {
		return storage.APITokenRecord{}, core.NewError(core.CodeForbidden, "禁止使用 API 令牌修改令牌策略，请通过浏览器登录会话操作", nil)
	}
	tid := strings.TrimSpace(tokenID)
	if tid == "" {
		return storage.APITokenRecord{}, core.NewError(core.CodeBadRequest, "缺少目标令牌 ID", nil)
	}

	grantID := strings.TrimSpace(in.GrantRequestID)
	if grantID != "" && s.grantStore != nil {
		if _, gErr := s.grantStore.Get(grantID); gErr != nil {
			return storage.APITokenRecord{}, core.NewError(core.CodeConflict, "关联的 AI 权限申请单已过期或已被处理，请重新发起申请或改用手动调整", gErr)
		}
	}

	existing, err := s.store.GetAPITokenByID(ctx, tid)
	if err != nil {
		return storage.APITokenRecord{}, err
	}
	ownerID := actor.UserID
	if ownerID == "" {
		ownerID = BuiltinAdminID
	}
	if existing.OwnerUserID != ownerID {
		return storage.APITokenRecord{}, core.NewError(core.CodeForbidden, "原地扩容/续期仅允许令牌原归属人操作，跨账号请签发新令牌", nil)
	}
	if existing.RevokedAtMs > 0 {
		return storage.APITokenRecord{}, core.NewError(core.CodeConflict, "原令牌已被吊销，禁止复活或原地扩容，请签发新令牌", nil)
	}

	policy := in.Policy.Normalize()
	if !actor.IsAdmin() {
		policy = stripAdminConnScope(policy)
	}
	authOn := s.IsEnabled(ctx)
	for cid := range policy.ConnPolicies {
		ok, cErr := s.store.CanUserAccessConnection(ctx, cid, actor.UserID, !authOn)
		if cErr != nil {
			return storage.APITokenRecord{}, cErr
		}
		if !ok {
			return storage.APITokenRecord{}, core.NewError(core.CodeForbidden, "无权为他人私有数据库连接授权: "+cid, nil)
		}
	}

	expiresAtMs := existing.ExpiresAtMs
	if !in.KeepExpiry {
		if in.NeverExpires {
			expiresAtMs = 0
		} else if in.TTLDays > 0 {
			days := in.TTLDays
			if days > 3650 {
				days = 3650
			}
			expiresAtMs = time.Now().Add(time.Duration(days) * 24 * time.Hour).UnixMilli()
		}
	}

	oldScopes := strings.Join(existing.Policy.Normalize().Scopes, ",")
	newScopes := strings.Join(policy.Scopes, ",")

	updated, err := s.store.UpdateAPITokenPolicyAndExpiry(ctx, existing.ID, ownerID, in.Name, policy, expiresAtMs)
	if err != nil {
		return storage.APITokenRecord{}, err
	}
	auditDetail := fmt.Sprintf(
		"原地更新 API 令牌 %q (%s) 策略：scopes=[%s]->[%s], destructive=%v->%v, conns=%d->%d",
		updated.Name, updated.ID, oldScopes, newScopes,
		existing.Policy.AllowDestructive, updated.Policy.AllowDestructive,
		len(existing.Policy.ConnPolicies), len(updated.Policy.ConnPolicies),
	)
	if grantID != "" && s.grantStore != nil {
		if consumed, ok := s.grantStore.Consume(grantID); ok {
			auditDetail += fmt.Sprintf(" [via grant=%s req_ip=%s]", consumed.RequestID, consumed.RequesterIP)
		}
	}
	s.audit(ctx, "token_policy_updated", actor.Username, clientIP, auditDetail)
	return updated, nil
}

// ListPolicyTokens 列出可见的持久化 API 令牌（管理员看全量，成员看自己名下）
func (s *Service) ListPolicyTokens(ctx context.Context, actor Principal) ([]storage.APITokenRecord, error) {
	if s.store == nil {
		return []storage.APITokenRecord{}, nil
	}
	ownerID := actor.UserID
	if ownerID == "" {
		ownerID = BuiltinAdminID
	}
	return s.store.ListAPITokens(ctx, ownerID, actor.IsAdmin())
}

// RevokePolicyToken 吊销指定持久化 API 令牌
func (s *Service) RevokePolicyToken(ctx context.Context, actor Principal, clientIP, tokenID string) (storage.APITokenRecord, error) {
	if s.store == nil {
		return storage.APITokenRecord{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	if actor.TokenPolicy != nil {
		return storage.APITokenRecord{}, core.NewError(core.CodeForbidden, "禁止通过 API 令牌吊销令牌", nil)
	}
	ownerID := actor.UserID
	if ownerID == "" {
		ownerID = BuiltinAdminID
	}
	rec, err := s.store.RevokeAPIToken(ctx, tokenID, ownerID, actor.IsAdmin())
	if err != nil {
		return storage.APITokenRecord{}, err
	}
	s.audit(ctx, "token_revoked", actor.Username, clientIP, fmt.Sprintf("吊销 API 令牌 %q (%s)", rec.Name, rec.ID))
	return rec, nil
}

// DeletePolicyToken 删除指定持久化 API 令牌记录
func (s *Service) DeletePolicyToken(ctx context.Context, actor Principal, clientIP, tokenID string) error {
	if s.store == nil {
		return core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	if actor.TokenPolicy != nil {
		return core.NewError(core.CodeForbidden, "禁止通过 API 令牌删除令牌", nil)
	}
	ownerID := actor.UserID
	if ownerID == "" {
		ownerID = BuiltinAdminID
	}
	if err := s.store.DeleteAPIToken(ctx, tokenID, ownerID, actor.IsAdmin()); err != nil {
		return err
	}
	s.audit(ctx, "token_deleted", actor.Username, clientIP, fmt.Sprintf("删除 API 令牌记录 (%s)", tokenID))
	return nil
}

// ExtractClientIP 兼容静态调用入口（使用默认环回可信代理规则）
func ExtractClientIP(r *http.Request) string {
	defaultSvc := &Service{trustedProxies: parseTrustedPrefixes([]string{"127.0.0.1/8", "::1/128"})}
	return defaultSvc.ExtractClientIP(r)
}
