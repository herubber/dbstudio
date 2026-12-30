package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	// ConnectTimeout 锁外建连默认超时上限（严守两级锁红线，防卡死连接拖垮全服）
	ConnectTimeout = 15 * time.Second
	// DefaultOrphanTTL WS 断连后持久业务会话的默认宽限期（5 分钟，环境变量 DBSTUDIO_SESSION_TTL_SECS 可覆写）
	DefaultOrphanTTL = 300 * time.Second
	// DefaultIdlePingThreshold 非事务空闲会话触发底层物理连接探活与无感重连的默认阈值
	DefaultIdlePingThreshold = 90 * time.Second
)

// SessionMode 显式区分三类会话生命周期（从 Day 1 解耦维护连接、瞬态弹窗与持久业务页签）
type SessionMode string

const (
	ModePersistent  SessionMode = "persistent"  // 查询/表数据/设计表页签：WS 断连进宽限期可收养
	ModeEphemeral   SessionMode = "ephemeral"   // 对象树单库浏览/临时弹窗：WS 断连即刻回收，永不僵尸占库
	ModeMaintenance SessionMode = "maintenance" // 连接级维护库浏览/监控：优先连维护库不占业务库，断连即毁
)

// OpenOptions 会话打开请求选项
type OpenOptions struct {
	SessionID     string                  // 可选：客户端指定（用于刷新后同 ID 收养），留空则服务端生成
	ConnID        string                  // 已保存连接 ID（与 Profile 二选一）
	Profile       *core.ConnectionProfile // 可选：未保存配置直连（优先于 ConnID）
	Mode          SessionMode             // 缺省为 persistent
	Database      string                  // 可选：覆盖目标数据库名
	Schema        string                  // 可选：目标默认模式名（支持会话搜索路径的方言将自动切换）
	OwnerClientID string                  // 可选：当前所属 WS 客户端标识
	RequireWrite  bool                    // 可选：是否要求对该连接具备写权限（用于策略令牌会话层兜底校验）
}

// OpenResult 会话打开/收养返回快照
type OpenResult struct {
	SessionID     string            `json:"session_id"`
	ConnID        string            `json:"conn_id,omitempty"`
	Mode          SessionMode       `json:"mode"`
	Dialect       core.DialectId    `json:"dialect"`
	Database      string            `json:"database"`
	Schema        string            `json:"schema,omitempty"`
	ServerVersion string            `json:"server_version"`
	Capabilities  core.Capabilities `json:"capabilities"`
	Adopted       bool              `json:"adopted"`
	Tx            TxSnapshot        `json:"tx"`
}

// SessionSummary 用于列表查看与运维诊断的会话摘要
type SessionSummary struct {
	SessionID     string         `json:"session_id"`
	ConnID        string         `json:"conn_id,omitempty"`
	Mode          SessionMode    `json:"mode"`
	Dialect       core.DialectId `json:"dialect"`
	Database      string         `json:"database"`
	Schema        string         `json:"schema,omitempty"`
	ServerVersion string         `json:"server_version,omitempty"`
	Orphaned      bool           `json:"orphaned"`
	OrphanUntilMs int64          `json:"orphan_until_ms,omitempty"`
	Tx            TxSnapshot     `json:"tx"`
	CreatedAtMs   int64          `json:"created_at_ms"`
}

// sessionEntry 单个应用侧会话句柄，采用「条目短锁 metaMu + 物理执行锁 execMu」两级分离设计
type sessionEntry struct {
	id            string
	connID        string
	mode          SessionMode
	dialect       core.DialectId
	serverVersion string
	capabilities  core.Capabilities
	profile       core.ConnectionProfile // 含解密凭据，仅驻留服务端内存用于 PG 族透明重连切库
	createdAt     time.Time

	// metaMu 极短临界区（禁止在锁内做任何 IO）：保护数据库名、模式名、孤儿截止时间、事务快照与归属客户端
	metaMu          sync.Mutex
	currentDatabase string
	currentSchema   string
	ownerClientID   string
	orphanUntil     *time.Time
	tx              TxSnapshot
	closed          bool

	// execMu 序列化单条物理连接上的数据库 IO（查询/事务/切库）；取消查询不获取此锁
	execMu     sync.Mutex
	conn       driver.Conn
	lastUsedAt time.Time
}

func (e *sessionEntry) isDisposable() bool {
	if e.mode != ModePersistent {
		return true
	}
	e.metaMu.Lock()
	orphaned := e.orphanUntil != nil
	e.metaMu.Unlock()
	return orphaned
}

func (e *sessionEntry) summary() SessionSummary {
	e.metaMu.Lock()
	defer e.metaMu.Unlock()
	return e.summaryLocked()
}

// Manager 应用侧数据库会话管理器（全局短锁 + 每会话独立锁 + 锁外建连 + 断连宽限期收养）
type Manager struct {
	drivers           *driver.Registry
	store             *storage.Store
	ttl               time.Duration
	idlePingThreshold time.Duration

	mu          sync.Mutex
	sessions    map[string]*sessionEntry
	opening     map[string]struct{}
	deadClients map[string]time.Time // 记录近期已断开的 WS 客户端 ID，消灭飞行中 Open 永久僵尸竞态
}

// NewManager 创建会话管理器；ttl <= 0 时读取环境变量或使用默认 300s
func NewManager(drivers *driver.Registry, store *storage.Store, ttl time.Duration) *Manager {
	if ttl < 0 {
		ttl = resolveTTLFromEnv()
	}
	return &Manager{
		drivers:           drivers,
		store:             store,
		ttl:               ttl,
		idlePingThreshold: DefaultIdlePingThreshold,
		sessions:          make(map[string]*sessionEntry),
		opening:           make(map[string]struct{}),
		deadClients:       make(map[string]time.Time),
	}
}

func resolveTTLFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("DBSTUDIO_SESSION_TTL_SECS"))
	if raw == "" {
		return DefaultOrphanTTL
	}
	secs, err := strconv.Atoi(raw)
	if err != nil || secs < 0 {
		return DefaultOrphanTTL
	}
	return time.Duration(secs) * time.Second
}

// StartSweeper 启动后台宽限期过期清扫循环，随 ctx 取消优雅退出
func (m *Manager) StartSweeper(ctx context.Context) {
	interval := m.ttl / 4
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.SweepExpired(context.Background())
			}
		}
	}()
}

// Open 打开新会话或收养处于宽限期的同 ID 会话（建连严格在全局锁外执行并施加 15s 超时）
func (m *Manager) Open(ctx context.Context, opts OpenOptions) (OpenResult, error) {
	mode := opts.Mode
	if mode == "" {
		mode = ModePersistent
	}
	sid := strings.TrimSpace(opts.SessionID)
	if sid == "" {
		sid = "sess-" + uuid.NewString()
	}

	// 1. 快速路径：同锁检查是否可收养或正被占用/建连中（收养前必须先校验策略令牌对目标连接的权限，防越权收养宽限期会话）
	m.mu.Lock()
	if existing, ok := m.sessions[sid]; ok {
		existingConnID := existing.connID
		m.mu.Unlock()
		if err := m.enforceContextPolicy(ctx, opts, existingConnID); err != nil {
			return OpenResult{}, err
		}
		m.mu.Lock()
		if existing, ok = m.sessions[sid]; ok {
			existing.metaMu.Lock()
			if existing.orphanUntil == nil {
				// 同一个客户端重复确认（如心跳重检或幂等收养）直接返回当前会话，不同客户端则拒绝抢占
				if opts.OwnerClientID != "" && existing.ownerClientID == opts.OwnerClientID {
					res := OpenResult{
						SessionID:     existing.id,
						ConnID:        existing.connID,
						Mode:          existing.mode,
						Dialect:       existing.dialect,
						Database:      existing.currentDatabase,
						Schema:        existing.currentSchema,
						ServerVersion: existing.serverVersion,
						Capabilities:  existing.capabilities,
						Adopted:       true,
						Tx:            existing.tx.clone(),
					}
					existing.metaMu.Unlock()
					m.mu.Unlock()
					return res, nil
				}
				existing.metaMu.Unlock()
				m.mu.Unlock()
				return OpenResult{}, core.NewError(core.CodeConflict, "会话正在使用中，禁止重复打开: "+sid, nil)
			}
			// 收养：原子取消宽限期并归属新客户端
			existing.orphanUntil = nil
			existing.ownerClientID = opts.OwnerClientID
			res := OpenResult{
				SessionID:     existing.id,
				ConnID:        existing.connID,
				Mode:          existing.mode,
				Dialect:       existing.dialect,
				Database:      existing.currentDatabase,
				Schema:        existing.currentSchema,
				ServerVersion: existing.serverVersion,
				Capabilities:  existing.capabilities,
				Adopted:       true,
				Tx:            existing.tx.clone(),
			}
			existing.metaMu.Unlock()
			m.mu.Unlock()
			slog.Info("已收养宽限期会话", "session_id", sid, "tx_state", res.Tx.State)
			return res, nil
		}
	}
	if _, busy := m.opening[sid]; busy {
		m.mu.Unlock()
		return OpenResult{}, core.NewError(core.CodeConflict, "该会话正在建立连接中: "+sid, nil)
	}
	m.opening[sid] = struct{}{}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.opening, sid)
		m.mu.Unlock()
	}()

	// 1.5 锁外建连前执行策略令牌领域层兜底校验（封堵未保存 Profile 直连与 REST 旁路）
	if err := m.enforceContextPolicy(ctx, opts, opts.ConnID); err != nil {
		return OpenResult{}, err
	}

	// 2. 锁外读取连接配置（含解密凭据）
	profile, err := m.resolveProfile(ctx, opts)
	if err != nil {
		return OpenResult{}, err
	}

	// 3. 锁外建连（带 15s 超时；maintenance 模式自动按方言维护库候选尝试，不占业务库）
	connCtx, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()

	conn, actualDB, err := m.connectWithMode(connCtx, profile, mode, opts.Database)
	if err != nil {
		return OpenResult{}, err
	}
	ver, _ := conn.ServerVersion(connCtx)

	// 多 Schema 方言建连时，如指定了默认模式则自动同步会话搜索路径（不阻断建连）
	actualSchema := strings.TrimSpace(opts.Schema)
	if actualSchema != "" {
		if sqlText := dialect.SpecFor(conn.Dialect()).SwitchSchemaSQL(actualSchema); sqlText != "" {
			if _, schErr := conn.ExecPlain(connCtx, sqlText); schErr != nil {
				slog.Warn("建连初始化默认 Schema 失败", "session_id", sid, "schema", actualSchema, "error", schErr)
			}
		}
	}

	entry := &sessionEntry{
		id:              sid,
		connID:          profile.ConnID,
		mode:            mode,
		dialect:         conn.Dialect(),
		serverVersion:   ver,
		capabilities:    conn.Capabilities(),
		profile:         profile.Clone(),
		createdAt:       time.Now(),
		currentDatabase: actualDB,
		currentSchema:   actualSchema,
		ownerClientID:   opts.OwnerClientID,
		tx:              defaultTxSnapshot(),
		conn:            conn,
		lastUsedAt:      time.Now(),
	}

	// 4. 线性化登记：校验 WS 客户端是否在建连飞行期间已经断开（彻底消灭飞行中僵尸连接竞态）
	m.mu.Lock()
	clientAlreadyDead := opts.OwnerClientID != "" && m.isClientDeadLocked(opts.OwnerClientID)
	if clientAlreadyDead {
		if mode != ModePersistent || m.ttl == 0 {
			m.mu.Unlock()
			_ = conn.Close()
			return OpenResult{}, core.NewError(core.CodeCancelled, "客户端在建连期间已断开，瞬态会话已自动回收", nil)
		}
		until := time.Now().Add(m.ttl)
		entry.orphanUntil = &until
	}
	m.sessions[sid] = entry
	m.mu.Unlock()

	return OpenResult{
		SessionID:     entry.id,
		ConnID:        entry.connID,
		Mode:          entry.mode,
		Dialect:       entry.dialect,
		Database:      actualDB,
		Schema:        actualSchema,
		ServerVersion: ver,
		Capabilities:  entry.capabilities,
		Adopted:       false,
		Tx:            entry.tx.clone(),
	}, nil
}

// enforceContextPolicy 在领域会话打开与收养前统一兜底校验 API 策略令牌的连接作用域与读写级别
func (m *Manager) enforceContextPolicy(ctx context.Context, opts OpenOptions, targetConnID string) error {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || p.TokenPolicy == nil {
		return nil
	}
	pol := p.TokenPolicy.Normalize()
	if opts.Profile != nil {
		return core.NewError(core.CodeForbidden, "策略 API 令牌禁止使用未保存的临时连接配置直连（请使用已授权的 conn_id）", nil)
	}
	if !pol.HasAnyScope(storage.ScopeDBRead, storage.ScopeOpsBackup, storage.ScopeOpsSync, storage.ScopeDBAControl, storage.ScopeSchemaMigrate, storage.ScopeDBWrite) {
		return core.NewError(core.CodeForbidden, "当前 API 令牌未授予任何数据库访问 Scope", nil)
	}
	cid := strings.TrimSpace(targetConnID)
	if cid == "" {
		return core.NewError(core.CodeForbidden, "策略 API 令牌打开会话必须绑定已保存的 conn_id", nil)
	}
	if m.store == nil {
		if pol.DefaultAccess == "denied" {
			return core.NewError(core.CodeForbidden, "当前 API 令牌未授权访问连接: "+cid, nil)
		}
		if opts.RequireWrite && pol.DefaultAccess != "read_write" {
			return core.NewError(core.CodeForbidden, "当前 API 令牌对该连接仅具只读权限", nil)
		}
		return nil
	}
	prof, err := m.store.GetConnection(ctx, cid)
	if err != nil {
		return err
	}
	lvl, _ := pol.EffectiveConnAccess(prof)
	if lvl == "denied" {
		return core.NewError(core.CodeForbidden, fmt.Sprintf("当前 API 令牌未授权访问连接 %q (%s)", prof.Name, cid), nil)
	}
	if opts.RequireWrite && lvl != "read_write" {
		return core.NewError(core.CodeForbidden, fmt.Sprintf("当前 API 令牌对连接 %q (%s) 不具备写权限", prof.Name, cid), nil)
	}
	return nil
}

func (m *Manager) resolveProfile(ctx context.Context, opts OpenOptions) (core.ConnectionProfile, error) {
	if opts.Profile != nil {
		p := opts.Profile.Clone()
		// 若携带了 conn_id，必须经过统一防凭据借壳外带守卫补齐凭据，严禁篡改目标主机/端口外带库内加密密码
		if p.ConnID != "" && m.store != nil {
			userID := ""
			isAdmin := true
			authOn := false
			policyRestricted := false
			if actor, ok := auth.PrincipalFromContext(ctx); ok {
				userID = actor.UserID
				isAdmin = actor.IsAdmin()
				authOn = true
				policyRestricted = actor.TokenPolicy != nil
			}
			if err := m.store.MergeSavedSecretsForTestWithPolicy(ctx, &p, userID, isAdmin, authOn, policyRestricted); err != nil {
				return core.ConnectionProfile{}, err
			}
		}
		return p, nil
	}
	if opts.ConnID == "" {
		return core.ConnectionProfile{}, core.NewError(core.CodeBadRequest, "打开会话必须提供 conn_id 或 profile", nil)
	}
	if m.store == nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	return m.store.GetConnectionWithSecrets(ctx, opts.ConnID)
}

func (m *Manager) connectWithMode(
	ctx context.Context,
	profile core.ConnectionProfile,
	mode SessionMode,
	overrideDB string,
) (driver.Conn, string, error) {
	targetDB := strings.TrimSpace(overrideDB)
	if targetDB != "" {
		p := profile.Clone()
		p.Database = targetDB
		conn, err := m.drivers.Open(ctx, p)
		return conn, targetDB, err
	}

	// 维护模式，或未指定任何默认数据库且方言定义了多候选系统库（如 Kingbase: kingbase/test/template1/postgres），
	// 自动按候选列表逐一探测，避免因服务器不存在第一个默认库名而直接报错。
	spec := dialect.SpecFor(profile.Driver)
	if mode == ModeMaintenance || (strings.TrimSpace(profile.Database) == "" && len(spec.MaintenanceDatabases) > 1) {
		candidates := buildMaintenanceCandidates(spec, profile.Database)
		var lastErr error
		for _, cand := range candidates {
			p := profile.Clone()
			p.Database = cand
			conn, err := m.drivers.Open(ctx, p)
			if err == nil {
				return conn, cand, nil
			}
			lastErr = err
			// 若是明确参数错或认证/超时错，避免无意义盲试下一个候选库
			if isFatalAuthOrCancel(err) {
				return nil, "", err
			}
		}
		if lastErr != nil {
			return nil, "", lastErr
		}
	}

	conn, err := m.drivers.Open(ctx, profile)
	if err != nil {
		return nil, "", err
	}
	actualDB := strings.TrimSpace(profile.Database)
	if actualDB == "" && profile.Driver.Family() == core.FamilyPGLike {
		spec := dialect.SpecFor(profile.Driver)
		if len(spec.MaintenanceDatabases) > 0 {
			actualDB = spec.MaintenanceDatabases[0]
		}
	}
	return conn, actualDB, nil
}

func buildMaintenanceCandidates(spec dialect.Spec, profileDB string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(spec.MaintenanceDatabases)+1)
	for _, db := range spec.MaintenanceDatabases {
		if _, ok := seen[db]; !ok {
			seen[db] = struct{}{}
			out = append(out, db)
		}
	}
	if profileDB != "" {
		if _, ok := seen[profileDB]; !ok {
			out = append(out, profileDB)
		}
	}
	if len(out) == 0 {
		out = append(out, "")
	}
	return out
}

func isFatalAuthOrCancel(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		if dbErr.SQLState == "28P01" || dbErr.SQLState == "28000" || dbErr.VendorCode == 1045 || dbErr.VendorCode == 18456 {
			return true
		}
	}
	return false
}

// Close 显式关闭指定会话（立即取消在途查询 + 回滚活动事务，绝不进宽限期）
func (m *Manager) Close(ctx context.Context, sessionID string) bool {
	m.mu.Lock()
	entry, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	m.finalizeClose(ctx, entry)
	return true
}

// CloseByScope 按连接 ID（及可选库名）批量关闭会话；
// onlyDisposable=true 时仅关闭瞬态/维护/宽限期孤儿会话，严格保护其他活跃业务页签的未提交事务。
func (m *Manager) CloseByScope(ctx context.Context, connID, database string, onlyDisposable bool) []string {
	var targets []*sessionEntry
	m.mu.Lock()
	for sid, entry := range m.sessions {
		if entry.connID != connID {
			continue
		}
		if database != "" {
			entry.metaMu.Lock()
			curDB := entry.currentDatabase
			entry.metaMu.Unlock()
			if !strings.EqualFold(curDB, database) {
				continue
			}
		}
		if onlyDisposable && !entry.isDisposable() {
			continue
		}
		delete(m.sessions, sid)
		targets = append(targets, entry)
	}
	m.mu.Unlock()

	closedIDs := make([]string, 0, len(targets))
	for _, entry := range targets {
		m.finalizeClose(ctx, entry)
		closedIDs = append(closedIDs, entry.id)
	}
	return closedIDs
}

// OnClientDisconnect 处理 WS 连接断开事件：
// - ephemeral/maintenance 瞬态会话立即关闭；
// - persistent 业务会话按 TTL 转入 orphaned 宽限期（TTL=0 则立即关闭）；
// - 同时记录 clientID 防飞行中 Open 竞态。
func (m *Manager) OnClientDisconnect(ctx context.Context, clientID string) (closedCount, orphanedCount int) {
	if clientID == "" {
		return 0, 0
	}
	now := time.Now()
	var toClose []*sessionEntry

	m.mu.Lock()
	m.deadClients[clientID] = now.Add(2 * time.Minute)
	m.pruneDeadClientsLocked(now)

	for sid, entry := range m.sessions {
		entry.metaMu.Lock()
		owned := entry.ownerClientID == clientID
		if !owned {
			entry.metaMu.Unlock()
			continue
		}
		if entry.mode != ModePersistent || m.ttl == 0 {
			entry.metaMu.Unlock()
			delete(m.sessions, sid)
			toClose = append(toClose, entry)
		} else {
			until := now.Add(m.ttl)
			entry.orphanUntil = &until
			entry.ownerClientID = ""
			orphanedCount++
			entry.metaMu.Unlock()
		}
	}
	m.mu.Unlock()

	for _, entry := range toClose {
		m.finalizeClose(ctx, entry)
		closedCount++
	}
	return closedCount, orphanedCount
}

// SweepExpired 淘汰全部宽限期已过期的孤儿会话（与 Open 收养同持 m.mu 严格线性化，无竞态）
func (m *Manager) SweepExpired(ctx context.Context) int {
	now := time.Now()
	var expired []*sessionEntry

	m.mu.Lock()
	m.pruneDeadClientsLocked(now)
	for sid, entry := range m.sessions {
		entry.metaMu.Lock()
		isExpired := entry.orphanUntil != nil && !now.Before(*entry.orphanUntil)
		entry.metaMu.Unlock()
		if isExpired {
			delete(m.sessions, sid)
			expired = append(expired, entry)
		}
	}
	m.mu.Unlock()

	for _, entry := range expired {
		slog.Info("宽限期到期，自动回收孤儿会话", "session_id", entry.id)
		m.finalizeClose(ctx, entry)
	}
	return len(expired)
}

func (m *Manager) isClientDeadLocked(clientID string) bool {
	exp, ok := m.deadClients[clientID]
	return ok && time.Now().Before(exp)
}

func (m *Manager) pruneDeadClientsLocked(now time.Time) {
	for id, exp := range m.deadClients {
		if !now.Before(exp) {
			delete(m.deadClients, id)
		}
	}
}

func (m *Manager) finalizeClose(ctx context.Context, entry *sessionEntry) {
	// 1. 不等待 execMu，优先发出驱动级真取消打断可能卡住的慢查询
	cancelCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_ = entry.conn.Cancel(cancelCtx)
	cancel()

	// 2. 获取会话执行锁后若仍有未提交事务则执行 3s 超时回滚，最后关闭物理连接
	entry.execMu.Lock()
	defer entry.execMu.Unlock()

	entry.metaMu.Lock()
	inTx := entry.tx.State != TxIdle
	entry.closed = true
	entry.metaMu.Unlock()

	if inTx && entry.capabilities.Transactions {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = entry.conn.ExecPlain(rbCtx, "ROLLBACK")
		rbCancel()
	}
	_ = entry.conn.Close()
}

// ListSessions 列出当前所有在管会话摘要
func (m *Manager) ListSessions() []SessionSummary {
	m.mu.Lock()
	entries := make([]*sessionEntry, 0, len(m.sessions))
	for _, e := range m.sessions {
		entries = append(entries, e)
	}
	m.mu.Unlock()

	out := make([]SessionSummary, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.summary())
	}
	return out
}

// WithConn 在会话独立执行锁内安全借出物理连接执行任意操作（供 catalog/query/pipeline 复用）
// 当会话处于非事务空闲态且长时间未活动时，自动探活并在底层 TCP 已断时无感重连（活跃事务态绝不静默重连以保护事务语义）。
func (m *Manager) WithConn(ctx context.Context, sessionID string, fn func(conn driver.Conn, meta SessionSummary) error) error {
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return err
	}
	entry.execMu.Lock()
	defer entry.execMu.Unlock()

	entry.metaMu.Lock()
	if entry.closed {
		entry.metaMu.Unlock()
		return core.NewError(core.CodeNotFound, "会话已关闭: "+sessionID, nil)
	}
	snap := entry.summaryLocked()
	prof := entry.profile.Clone()
	if entry.currentDatabase != "" {
		prof.Database = entry.currentDatabase
	}
	entry.metaMu.Unlock()

	threshold := m.idlePingThreshold
	if threshold <= 0 {
		threshold = DefaultIdlePingThreshold
	}
	if snap.Tx.State == TxIdle && !entry.lastUsedAt.IsZero() && time.Since(entry.lastUsedAt) >= threshold {
		pingCtx, pingCancel := context.WithTimeout(ctx, 5*time.Second)
		pingErr := entry.conn.Ping(pingCtx)
		pingCancel()
		if pingErr != nil {
			slog.Warn("检测到空闲数据库物理连接已断开，正在尝试无感重连",
				"session_id", sessionID, "dialect", snap.Dialect, "error", pingErr)
			dialCtx, dialCancel := context.WithTimeout(ctx, ConnectTimeout)
			newConn, actualDB, dialErr := m.connectWithMode(dialCtx, prof, entry.mode, entry.currentDatabase)
			if dialErr == nil {
				ver, _ := newConn.ServerVersion(dialCtx)
				// 若原本处于关闭 autocommit 的非事务态，重连后同步恢复 autocommit=false
				if !snap.Tx.Autocommit && newConn.Capabilities().Transactions {
					if offSQL, ok := TxControlSQL(newConn.Dialect(), "AUTOCOMMIT_OFF", ""); ok {
						_, _ = newConn.ExecPlain(dialCtx, offSQL)
					}
				}
				// 重连后同步恢复默认模式搜索路径
				if snap.Schema != "" {
					if schSQL := dialect.SpecFor(newConn.Dialect()).SwitchSchemaSQL(snap.Schema); schSQL != "" {
						_, _ = newConn.ExecPlain(dialCtx, schSQL)
					}
				}
				dialCancel()
				_ = entry.conn.Close()
				entry.conn = newConn
				entry.metaMu.Lock()
				if actualDB != "" {
					entry.currentDatabase = actualDB
				}
				if ver != "" {
					entry.serverVersion = ver
				}
				snap = entry.summaryLocked()
				entry.metaMu.Unlock()
				slog.Info("空闲数据库物理连接无感重连成功", "session_id", sessionID, "database", snap.Database)
			} else {
				dialCancel()
				slog.Warn("空闲数据库物理连接重连失败", "session_id", sessionID, "error", dialErr)
			}
		}
	}

	callErr := fn(entry.conn, snap)
	entry.lastUsedAt = time.Now()
	return callErr
}

func (e *sessionEntry) summaryLocked() SessionSummary {
	var orphanMs int64
	if e.orphanUntil != nil {
		orphanMs = e.orphanUntil.UnixMilli()
	}
	return SessionSummary{
		SessionID:     e.id,
		ConnID:        e.connID,
		Mode:          e.mode,
		Dialect:       e.dialect,
		Database:      e.currentDatabase,
		Schema:        e.currentSchema,
		ServerVersion: e.serverVersion,
		Orphaned:      e.orphanUntil != nil,
		OrphanUntilMs: orphanMs,
		Tx:            e.tx.clone(),
		CreatedAtMs:   e.createdAt.UnixMilli(),
	}
}

// GetSummary O(1) 获取指定会话的元信息快照（零 IO，不持物理连接锁）
func (m *Manager) GetSummary(sessionID string) (SessionSummary, bool) {
	m.mu.Lock()
	ent, ok := m.sessions[sessionID]
	m.mu.Unlock()
	if !ok {
		return SessionSummary{}, false
	}
	return ent.summary(), true
}

// DialAuxiliary 基于已有会话的凭据与当前数据库，在锁外派生一条独立的独占物理连接（供双连接调试器使用）
func (m *Manager) DialAuxiliary(ctx context.Context, sessionID string) (driver.Conn, SessionSummary, error) {
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return nil, SessionSummary{}, err
	}
	entry.metaMu.Lock()
	if entry.closed {
		entry.metaMu.Unlock()
		return nil, SessionSummary{}, core.NewError(core.CodeNotFound, "会话已关闭: "+sessionID, nil)
	}
	prof := entry.profile.Clone()
	if entry.currentDatabase != "" {
		prof.Database = entry.currentDatabase
	}
	summary := entry.summaryLocked()
	entry.metaMu.Unlock()

	dialCtx, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	conn, err := m.drivers.Open(dialCtx, prof)
	if err != nil {
		return nil, summary, err
	}
	return conn, summary, nil
}

// CancelActiveQuery 无锁触发会话当前查询的驱动级真取消
func (m *Manager) CancelActiveQuery(ctx context.Context, sessionID string) error {
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return err
	}
	return entry.conn.Cancel(ctx)
}

// RebindDatabase 切换会话当前绑定的数据库：
// - 活动事务期间拒绝切换（防误丢未提交变更）
// - MySQL / SQL Server 走单连接 USE 原地切换
// - PG / Kingbase 族在锁外建新连接后原子替换底层 Conn，前端保持同一 session_id 与 SQL 零丢失！
func (m *Manager) RebindDatabase(ctx context.Context, sessionID, database string) (SessionSummary, error) {
	database = strings.TrimSpace(database)
	if database == "" {
		return SessionSummary{}, core.NewError(core.CodeBadRequest, "目标数据库名不能为空", nil)
	}
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return SessionSummary{}, err
	}

	entry.metaMu.Lock()
	if entry.tx.State != TxIdle {
		entry.metaMu.Unlock()
		return SessionSummary{}, core.NewError(core.CodeConflict, "当前会话存在未提交事务，请先提交或回滚后再切换数据库", nil)
	}
	entry.metaMu.Unlock()

	if entry.dialect.Family() == core.FamilyPGLike {
		// PG/Kingbase 族透明重连切库：新连接建好后再原子替换，失败原连接完好无损
		newProfile := entry.profile.Clone()
		newProfile.Database = database
		connCtx, cancel := context.WithTimeout(ctx, ConnectTimeout)
		defer cancel()

		newConn, err := m.drivers.Open(connCtx, newProfile)
		if err != nil {
			return SessionSummary{}, err
		}

		entry.execMu.Lock()
		oldConn := entry.conn
		entry.conn = newConn
		entry.execMu.Unlock()

		entry.metaMu.Lock()
		entry.currentDatabase = database
		entry.currentSchema = ""
		entry.tx = defaultTxSnapshot()
		snap := entry.summaryLocked()
		entry.metaMu.Unlock()

		_ = oldConn.Close()
		return snap, nil
	}

	// MySQL / T-SQL 等支持单连接内 USE 切换的方言
	entry.execMu.Lock()
	defer entry.execMu.Unlock()

	if err := entry.conn.SwitchDatabase(ctx, database); err != nil {
		return SessionSummary{}, err
	}
	entry.metaMu.Lock()
	entry.currentDatabase = database
	entry.currentSchema = ""
	snap := entry.summaryLocked()
	entry.metaMu.Unlock()
	return snap, nil
}

// SetSchema 在会话空闲时切换当前默认模式（PG/Kingbase 自动同步 search_path，Oracle/DM 同步 CURRENT_SCHEMA）
func (m *Manager) SetSchema(ctx context.Context, sessionID, schema string) (SessionSummary, error) {
	schema = strings.TrimSpace(schema)
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return SessionSummary{}, err
	}

	entry.metaMu.Lock()
	if entry.tx.State != TxIdle {
		entry.metaMu.Unlock()
		return SessionSummary{}, core.NewError(core.CodeConflict, "当前会话存在未提交事务，请先提交或回滚后再切换模式", nil)
	}
	entry.metaMu.Unlock()

	if sqlText := dialect.SpecFor(entry.dialect).SwitchSchemaSQL(schema); sqlText != "" {
		entry.execMu.Lock()
		if entry.closed {
			entry.execMu.Unlock()
			return SessionSummary{}, core.NewError(core.CodeNotFound, "会话已关闭: "+sessionID, nil)
		}
		_, execErr := entry.conn.ExecPlain(ctx, sqlText)
		entry.lastUsedAt = time.Now()
		entry.execMu.Unlock()
		if execErr != nil {
			return SessionSummary{}, execErr
		}
	}

	entry.metaMu.Lock()
	entry.currentSchema = schema
	snap := entry.summaryLocked()
	entry.metaMu.Unlock()
	return snap, nil
}

// ---- 显式事务控制 API ----

func (m *Manager) BeginTx(ctx context.Context, sessionID string) (TxSnapshot, error) {
	return m.applyTxAction(ctx, sessionID, "BEGIN", "")
}

func (m *Manager) CommitTx(ctx context.Context, sessionID string) (TxSnapshot, error) {
	return m.applyTxAction(ctx, sessionID, "COMMIT", "")
}

func (m *Manager) RollbackTx(ctx context.Context, sessionID string) (TxSnapshot, error) {
	return m.applyTxAction(ctx, sessionID, "ROLLBACK", "")
}

func (m *Manager) Savepoint(ctx context.Context, sessionID, rawName string) (TxSnapshot, error) {
	name := SanitizeSavepointName(rawName)
	if name == "" {
		entry, err := m.getEntry(sessionID)
		if err != nil {
			return TxSnapshot{}, err
		}
		entry.metaMu.Lock()
		name = fmt.Sprintf("sp_%d", len(entry.tx.Savepoints)+1)
		entry.metaMu.Unlock()
	}
	return m.applyTxAction(ctx, sessionID, "SAVEPOINT", name)
}

func (m *Manager) RollbackTo(ctx context.Context, sessionID, rawName string) (TxSnapshot, error) {
	name := SanitizeSavepointName(rawName)
	if name == "" {
		return TxSnapshot{}, core.NewError(core.CodeBadRequest, "保存点名称无效", nil)
	}
	return m.applyTxAction(ctx, sessionID, "ROLLBACK_TO", name)
}

func (m *Manager) SetAutocommit(ctx context.Context, sessionID string, enabled bool) (TxSnapshot, error) {
	action := "AUTOCOMMIT_OFF"
	if enabled {
		action = "AUTOCOMMIT_ON"
	}
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return TxSnapshot{}, err
	}
	if !entry.capabilities.Transactions {
		return TxSnapshot{}, core.NewError(core.CodeUnsupported, "当前数据源不支持事务控制", nil)
	}

	entry.execMu.Lock()
	defer entry.execMu.Unlock()

	if stmt, ok := TxControlSQL(entry.dialect, action, ""); ok {
		if _, err := entry.conn.ExecPlain(ctx, stmt); err != nil {
			return TxSnapshot{}, err
		}
	}

	entry.metaMu.Lock()
	entry.tx.Autocommit = enabled
	snap := entry.tx.clone()
	entry.metaMu.Unlock()
	return snap, nil
}

func (m *Manager) applyTxAction(ctx context.Context, sessionID, action, spName string) (TxSnapshot, error) {
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return TxSnapshot{}, err
	}
	if !entry.capabilities.Transactions {
		return TxSnapshot{}, core.NewError(core.CodeUnsupported, "当前数据源不支持事务控制", nil)
	}

	entry.execMu.Lock()
	defer entry.execMu.Unlock()

	if stmt, ok := TxControlSQL(entry.dialect, action, spName); ok {
		if _, err := entry.conn.ExecPlain(ctx, stmt); err != nil {
			var dbErr *core.DbError
			if errors.As(err, &dbErr) && dbErr.Code == core.CodeTxAborted {
				entry.metaMu.Lock()
				entry.tx.State = TxAborted
				entry.metaMu.Unlock()
			}
			return TxSnapshot{}, err
		}
	}

	entry.metaMu.Lock()
	switch action {
	case "BEGIN":
		entry.tx.State = TxActive
		entry.tx.PendingOps = 0
		entry.tx.Savepoints = []string{}
	case "COMMIT", "ROLLBACK":
		entry.tx.State = TxIdle
		entry.tx.PendingOps = 0
		entry.tx.Savepoints = []string{}
	case "SAVEPOINT":
		if entry.tx.State == TxIdle {
			entry.tx.State = TxActive
		}
		entry.tx.Savepoints = append(entry.tx.Savepoints, spName)
	case "ROLLBACK_TO":
		// 回滚到保存点后截断其之后的保存点，PG 异常事务可恢复为 Active
		if entry.tx.State == TxAborted {
			entry.tx.State = TxActive
		}
		for i := len(entry.tx.Savepoints) - 1; i >= 0; i-- {
			if entry.tx.Savepoints[i] == spName {
				entry.tx.Savepoints = entry.tx.Savepoints[:i+1]
				break
			}
		}
	}
	snap := entry.tx.clone()
	entry.metaMu.Unlock()
	return snap, nil
}

// SyncTxEffectAfterSQL 在编辑器直发 SQL 后同步事务状态快照（BEGIN/COMMIT/ROLLBACK/SAVEPOINT/DML）
func (m *Manager) SyncTxEffectAfterSQL(sessionID, sql string, execErr error) (TxSnapshot, bool) {
	entry, err := m.getEntry(sessionID)
	if err != nil {
		return TxSnapshot{}, false
	}
	effect := ClassifyTxStatement(entry.dialect, sql)

	entry.metaMu.Lock()
	defer entry.metaMu.Unlock()

	changed := false
	if execErr != nil {
		var dbErr *core.DbError
		if entry.dialect.Family() == core.FamilyPGLike && entry.tx.State == TxActive && errors.As(execErr, &dbErr) {
			entry.tx.State = TxAborted
			changed = true
		}
		return entry.tx.clone(), changed
	}

	switch effect.Kind {
	case TxEffectBegin:
		entry.tx.State = TxActive
		entry.tx.PendingOps = 0
		entry.tx.Savepoints = []string{}
		changed = true
	case TxEffectCommit, TxEffectRollback:
		entry.tx.State = TxIdle
		entry.tx.PendingOps = 0
		entry.tx.Savepoints = []string{}
		changed = true
	case TxEffectSavepoint:
		if effect.Name != "" {
			entry.tx.Savepoints = append(entry.tx.Savepoints, effect.Name)
			changed = true
		}
	case TxEffectRollbackTo:
		if entry.tx.State == TxAborted {
			entry.tx.State = TxActive
		}
		for i := len(entry.tx.Savepoints) - 1; i >= 0; i-- {
			if strings.EqualFold(entry.tx.Savepoints[i], effect.Name) {
				entry.tx.Savepoints = entry.tx.Savepoints[:i+1]
				break
			}
		}
		changed = true
	case TxEffectRelease:
		for i := len(entry.tx.Savepoints) - 1; i >= 0; i-- {
			if strings.EqualFold(entry.tx.Savepoints[i], effect.Name) {
				entry.tx.Savepoints = entry.tx.Savepoints[:i]
				break
			}
		}
		changed = true
	case TxEffectDML:
		if entry.tx.State == TxActive {
			entry.tx.PendingOps++
			changed = true
		}
	}
	return entry.tx.clone(), changed
}

// CloseAll 优雅关闭全部活跃与宽限期会话（服务退出时调用）
func (m *Manager) CloseAll(ctx context.Context) {
	m.mu.Lock()
	all := make([]*sessionEntry, 0, len(m.sessions))
	for sid, e := range m.sessions {
		all = append(all, e)
		delete(m.sessions, sid)
	}
	m.mu.Unlock()

	for _, e := range all {
		m.finalizeClose(ctx, e)
	}
}

func (m *Manager) getEntry(sessionID string) (*sessionEntry, error) {
	m.mu.Lock()
	entry, ok := m.sessions[sessionID]
	m.mu.Unlock()
	if !ok {
		return nil, core.NewError(core.CodeNotFound, "会话不存在或已过期: "+sessionID, nil)
	}
	return entry, nil
}
