package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/herubber/dbstudio/internal/core"
)

// Store 本地加密配置与元数据仓库（纯 Go SQLite + AES-256-GCM）
type Store struct {
	mu             sync.RWMutex
	db             *sql.DB
	box            *SecretBox
	keyDesc        string
	dataDir        string
	dbPath         string
	mcpAuditWrites atomic.Uint64
}

// secretBundle 统一打包加密落盘的全部敏感字段，绝不明文写入 SQLite
type secretBundle struct {
	Password      string `json:"password,omitempty"`
	SSLClientKey  string `json:"ssl_client_key,omitempty"`
	SSHSecret     string `json:"ssh_secret,omitempty"`
	SSHPassphrase string `json:"ssh_passphrase,omitempty"`
}

// DefaultDataDir 返回默认本地配置目录（支持 DBSTUDIO_DATA_DIR 覆盖）
func DefaultDataDir() string {
	if v := strings.TrimSpace(os.Getenv("DBSTUDIO_DATA_DIR")); v != "" {
		return v
	}
	cfgDir, err := os.UserConfigDir()
	if err == nil && cfgDir != "" {
		return filepath.Join(cfgDir, "dbstudio")
	}
	return filepath.Join(".", ".dbstudio")
}

// Open 初始化或打开本地加密 SQLite 仓库
func Open(dataDir string, kp KeyProvider) (*Store, error) {
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, core.NewError(core.CodeInternal, "创建本地数据目录失败", err)
	}
	if kp == nil {
		kp = ResolveDefaultKeyProvider(dataDir)
	}
	key, err := kp.LoadOrCreate()
	if err != nil {
		return nil, err
	}
	box, err := NewSecretBox(key)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "初始化加密器失败", err)
	}

	dbPath := filepath.Join(dataDir, "dbstudio.db")
	dsn := dbPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "打开本地 SQLite 配置库失败", err)
	}
	db.SetMaxOpenConns(1)

	s := &Store{
		db:      db,
		box:     box,
		keyDesc: kp.Describe(),
		dataDir: dataDir,
		dbPath:  dbPath,
	}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	slog.Info("本地加密配置库就绪", "path", dbPath, "key_mode", s.keyDesc)
	return s, nil
}

func (s *Store) KeyModeDescription() string { return s.keyDesc }
func (s *Store) DataDir() string            { return s.dataDir }

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS connections (
			conn_id     TEXT PRIMARY KEY,
			name        TEXT NOT NULL,
			name_norm   TEXT NOT NULL UNIQUE,
			driver      TEXT NOT NULL,
			group_name  TEXT NOT NULL DEFAULT '',
			color       TEXT NOT NULL DEFAULT '',
			config_json TEXT NOT NULL,
			secret_enc  TEXT NOT NULL DEFAULT '',
			created_at  INTEGER NOT NULL,
			updated_at  INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_connections_group ON connections(group_name, name)`,
		`CREATE TABLE IF NOT EXISTS sql_history (
			id            TEXT PRIMARY KEY,
			conn_id       TEXT NOT NULL DEFAULT '',
			conn_name     TEXT NOT NULL DEFAULT '',
			dialect       TEXT NOT NULL DEFAULT '',
			database_name TEXT NOT NULL DEFAULT '',
			sql_text      TEXT NOT NULL,
			status        TEXT NOT NULL DEFAULT 'ok',
			duration_ms   INTEGER NOT NULL DEFAULT 0,
			rows_affected INTEGER NOT NULL DEFAULT 0,
			error_message TEXT NOT NULL DEFAULT '',
			executed_at   INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sql_history_time ON sql_history(executed_at DESC)`,
		`CREATE TABLE IF NOT EXISTS sql_snippets (
			id          TEXT PRIMARY KEY,
			title       TEXT NOT NULL,
			category    TEXT NOT NULL DEFAULT '',
			dialect     TEXT NOT NULL DEFAULT '',
			sql_text    TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			updated_at  INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS scheduled_tasks (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL,
			kind            TEXT NOT NULL,
			cron_expr       TEXT NOT NULL,
			enabled         INTEGER NOT NULL DEFAULT 1,
			conn_id         TEXT NOT NULL,
			database_name   TEXT NOT NULL DEFAULT '',
			schema_name     TEXT NOT NULL DEFAULT '',
			payload_json    TEXT NOT NULL DEFAULT '{}',
			retention_count INTEGER NOT NULL DEFAULT 7,
			last_run_at     INTEGER NOT NULL DEFAULT 0,
			last_status     TEXT NOT NULL DEFAULT '',
			last_message    TEXT NOT NULL DEFAULT '',
			updated_at      INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS task_runs (
			id            TEXT PRIMARY KEY,
			task_id       TEXT NOT NULL,
			task_name     TEXT NOT NULL DEFAULT '',
			trigger_by    TEXT NOT NULL DEFAULT 'scheduler',
			status        TEXT NOT NULL,
			started_at    INTEGER NOT NULL,
			finished_at   INTEGER NOT NULL DEFAULT 0,
			duration_ms   INTEGER NOT NULL DEFAULT 0,
			artifact_path TEXT NOT NULL DEFAULT '',
			message       TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_task_runs_task_time ON task_runs(task_id, started_at DESC)`,
		`CREATE TABLE IF NOT EXISTS ai_providers (
			id            TEXT PRIMARY KEY,
			name          TEXT NOT NULL,
			vendor        TEXT NOT NULL,
			base_url      TEXT NOT NULL,
			model         TEXT NOT NULL,
			privacy_mode  TEXT NOT NULL DEFAULT 'schema_only',
			temperature   REAL NOT NULL DEFAULT 0.2,
			max_tokens    INTEGER NOT NULL DEFAULT 2048,
			timeout_sec   INTEGER NOT NULL DEFAULT 60,
			is_default    INTEGER NOT NULL DEFAULT 0,
			api_key_enc   TEXT NOT NULL DEFAULT '',
			updated_at    INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sync_profiles (
			id           TEXT PRIMARY KEY,
			name         TEXT NOT NULL,
			description  TEXT NOT NULL DEFAULT '',
			config_json  TEXT NOT NULL,
			last_sync_at INTEGER NOT NULL DEFAULT 0,
			created_at   INTEGER NOT NULL,
			updated_at   INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sync_profiles_updated ON sync_profiles(updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS app_settings (
			key        TEXT PRIMARY KEY,
			value_enc  TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS users (
			id            TEXT PRIMARY KEY,
			username      TEXT NOT NULL,
			username_norm TEXT NOT NULL UNIQUE,
			display_name  TEXT NOT NULL DEFAULT '',
			role          TEXT NOT NULL DEFAULT 'member',
			password_hash TEXT NOT NULL,
			disabled      INTEGER NOT NULL DEFAULT 0,
			token_version INTEGER NOT NULL DEFAULT 1,
			created_at    INTEGER NOT NULL,
			updated_at    INTEGER NOT NULL,
			last_login_at INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS auth_audit_logs (
			id         TEXT PRIMARY KEY,
			event      TEXT NOT NULL,
			username   TEXT NOT NULL DEFAULT '',
			client_ip  TEXT NOT NULL DEFAULT '',
			detail     TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_auth_audit_time ON auth_audit_logs(created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS er_diagrams (
			id             TEXT PRIMARY KEY,
			name           TEXT NOT NULL,
			description    TEXT NOT NULL DEFAULT '',
			conn_id        TEXT NOT NULL DEFAULT '',
			conn_name      TEXT NOT NULL DEFAULT '',
			driver         TEXT NOT NULL DEFAULT '',
			database_name  TEXT NOT NULL DEFAULT '',
			schema_name    TEXT NOT NULL DEFAULT '',
			node_count     INTEGER NOT NULL DEFAULT 0,
			edge_count     INTEGER NOT NULL DEFAULT 0,
			payload_json   TEXT NOT NULL DEFAULT '{}',
			owner_user_id  TEXT NOT NULL DEFAULT '',
			owner_username TEXT NOT NULL DEFAULT '',
			created_at     INTEGER NOT NULL,
			updated_at     INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_er_diagrams_scope ON er_diagrams(conn_id, database_name, schema_name, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_er_diagrams_updated ON er_diagrams(updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS er_diagram_revisions (
			id             TEXT PRIMARY KEY,
			diagram_id     TEXT NOT NULL,
			revision_no    INTEGER NOT NULL,
			name           TEXT NOT NULL,
			description    TEXT NOT NULL DEFAULT '',
			node_count     INTEGER NOT NULL DEFAULT 0,
			edge_count     INTEGER NOT NULL DEFAULT 0,
			payload_json   TEXT NOT NULL DEFAULT '{}',
			actor_username TEXT NOT NULL DEFAULT '',
			change_summary TEXT NOT NULL DEFAULT '',
			created_at     INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_er_revisions_diagram ON er_diagram_revisions(diagram_id, revision_no DESC)`,
		`CREATE TABLE IF NOT EXISTS api_tokens (
			id             TEXT PRIMARY KEY,
			name           TEXT NOT NULL,
			token_prefix   TEXT NOT NULL,
			token_hash     TEXT NOT NULL UNIQUE,
			owner_user_id  TEXT NOT NULL,
			owner_username TEXT NOT NULL DEFAULT '',
			policy_json    TEXT NOT NULL DEFAULT '{}',
			expires_at     INTEGER NOT NULL DEFAULT 0,
			revoked_at     INTEGER NOT NULL DEFAULT 0,
			last_used_at   INTEGER NOT NULL DEFAULT 0,
			last_used_ip   TEXT NOT NULL DEFAULT '',
			created_at     INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_owner ON api_tokens(owner_user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens(token_hash)`,
		`CREATE TABLE IF NOT EXISTS er_diagram_scenarios (
			id                   TEXT PRIMARY KEY,
			diagram_id           TEXT NOT NULL,
			sort_order           INTEGER NOT NULL DEFAULT 0,
			title                TEXT NOT NULL,
			category             TEXT NOT NULL DEFAULT 'use_case',
			tags_json            TEXT NOT NULL DEFAULT '[]',
			bindings_json        TEXT NOT NULL DEFAULT '[]',
			markdown             TEXT NOT NULL DEFAULT '',
			sample_datasets_json TEXT NOT NULL DEFAULT '[]',
			steps_json           TEXT NOT NULL DEFAULT '[]',
			created_at           INTEGER NOT NULL,
			updated_at           INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_er_scenarios_diagram ON er_diagram_scenarios(diagram_id, sort_order ASC, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS managed_backups (
			backup_id       TEXT PRIMARY KEY,
			filename        TEXT NOT NULL,
			source_conn_id  TEXT NOT NULL DEFAULT '',
			source_database TEXT NOT NULL DEFAULT '',
			source_schema   TEXT NOT NULL DEFAULT '',
			source_dialect  TEXT NOT NULL DEFAULT '',
			owner_user_id   TEXT NOT NULL DEFAULT '',
			owner_username  TEXT NOT NULL DEFAULT '',
			size_bytes      INTEGER NOT NULL DEFAULT 0,
			table_count     INTEGER NOT NULL DEFAULT 0,
			total_rows      INTEGER NOT NULL DEFAULT 0,
			compression     TEXT NOT NULL DEFAULT 'zstd',
			trigger_kind    TEXT NOT NULL DEFAULT 'manual',
			job_id          TEXT NOT NULL DEFAULT '',
			created_at      INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_managed_backups_owner ON managed_backups(owner_user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_managed_backups_conn ON managed_backups(source_conn_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS mcp_audit_logs (
			id              TEXT PRIMARY KEY,
			token_id        TEXT NOT NULL DEFAULT '',
			token_name      TEXT NOT NULL DEFAULT '',
			actor_user_id   TEXT NOT NULL DEFAULT '',
			actor_username  TEXT NOT NULL DEFAULT '',
			transport       TEXT NOT NULL DEFAULT 'http',
			client_ip       TEXT NOT NULL DEFAULT '',
			tool_name       TEXT NOT NULL,
			scope_required  TEXT NOT NULL DEFAULT '',
			conn_id         TEXT NOT NULL DEFAULT '',
			database_name   TEXT NOT NULL DEFAULT '',
			target_object   TEXT NOT NULL DEFAULT '',
			sql_fingerprint TEXT NOT NULL DEFAULT '',
			risk_level      TEXT NOT NULL DEFAULT 'read',
			status          TEXT NOT NULL DEFAULT 'ok',
			error_code      TEXT NOT NULL DEFAULT '',
			duration_ms     INTEGER NOT NULL DEFAULT 0,
			created_at      INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_audit_time ON mcp_audit_logs(created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_audit_token ON mcp_audit_logs(token_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_mcp_audit_conn ON mcp_audit_logs(conn_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS er_column_templates (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL,
			category        TEXT NOT NULL DEFAULT 'general',
			description     TEXT NOT NULL DEFAULT '',
			supports_prefix INTEGER NOT NULL DEFAULT 0,
			columns_json    TEXT NOT NULL DEFAULT '[]',
			owner_user_id   TEXT NOT NULL DEFAULT '',
			owner_username  TEXT NOT NULL DEFAULT '',
			created_at      INTEGER NOT NULL,
			updated_at      INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_er_col_tpl_owner ON er_column_templates(owner_user_id, updated_at DESC)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return core.NewError(core.CodeInternal, "初始化本地配置表失败", err)
		}
	}
	// 幂等兼容老库升级：补齐高水位线列与多账号归属/可见性列
	migrations := [][3]string{
		{"sync_profiles", "last_sync_at", "INTEGER NOT NULL DEFAULT 0"},
		{"connections", "owner_user_id", "TEXT NOT NULL DEFAULT ''"},
		{"connections", "owner_username", "TEXT NOT NULL DEFAULT ''"},
		{"connections", "visibility", "TEXT NOT NULL DEFAULT 'shared'"},
		{"sql_history", "owner_user_id", "TEXT NOT NULL DEFAULT ''"},
		{"sql_history", "owner_username", "TEXT NOT NULL DEFAULT ''"},
		{"sql_snippets", "owner_user_id", "TEXT NOT NULL DEFAULT ''"},
		{"sql_snippets", "owner_username", "TEXT NOT NULL DEFAULT ''"},
		{"er_diagrams", "scenario_count", "INTEGER NOT NULL DEFAULT 0"},
		{"er_diagrams", "scenarios_updated_at", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range migrations {
		if err := s.ensureColumn(m[0], m[1], m[2]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ensureColumn(table, column, colDef string) error {
	rows, err := s.db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return core.NewError(core.CodeInternal, "检查配置表结构失败", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue any
			pk        int
		)
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); scanErr == nil {
			if strings.EqualFold(name, column) {
				return nil
			}
		}
	}
	if _, err := s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, colDef)); err != nil {
		return core.NewError(core.CodeInternal, fmt.Sprintf("升级配置表 %s.%s 失败", table, column), err)
	}
	return nil
}

func normalizeConnName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// ListConnections 返回全部已保存连接（已脱敏，不含任何明文密码或私钥）
func (s *Store) ListConnections(ctx context.Context) ([]core.ConnectionProfile, error) {
	return s.ListConnectionsForUser(ctx, "", true)
}

// ListConnectionsForUser 按多账号可见性列出连接：
// - 所有用户可见团队共享连接 (visibility='shared') + 自己的私有连接 (owner_user_id=userID)；
// - 任何人（包括未过滤场景外）绝不可看到他人私有连接，单机/全量场景 (userID=="") 返回全部。
func (s *Store) ListConnectionsForUser(ctx context.Context, userID string, includeAllPrivate bool) ([]core.ConnectionProfile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		rows *sql.Rows
		err  error
	)
	uid := strings.TrimSpace(userID)
	if uid == "" && includeAllPrivate {
		rows, err = s.db.QueryContext(ctx, `
			SELECT conn_id, name, driver, group_name, color, config_json, secret_enc, created_at, updated_at, owner_user_id, owner_username, visibility
			FROM connections
			ORDER BY visibility ASC, group_name ASC, name ASC
		`)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT conn_id, name, driver, group_name, color, config_json, secret_enc, created_at, updated_at, owner_user_id, owner_username, visibility
			FROM connections
			WHERE visibility != 'private' OR owner_user_id = ?
			ORDER BY visibility ASC, group_name ASC, name ASC
		`, uid)
	}
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "读取连接列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]core.ConnectionProfile, 0)
	for rows.Next() {
		p, err := s.scanConnection(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetConnection 获取单个连接（脱敏版，供前端展示）
func (s *Store) GetConnection(ctx context.Context, connID string) (core.ConnectionProfile, error) {
	p, err := s.getConnectionInternal(ctx, connID, false)
	return p, err
}

// CanUserAccessConnection 判断指定用户是否可访问目标连接（遵守共享/私有隔离规则）。
// includeAllPrivate=true 仅用于未开启认证的单机模式或本地 stdio 模式。
func (s *Store) CanUserAccessConnection(ctx context.Context, connID, userID string, includeAllPrivate bool) (bool, error) {
	cid := strings.TrimSpace(connID)
	if cid == "" {
		return true, nil
	}
	if includeAllPrivate {
		return true, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	var vis, ownerID string
	err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM connections WHERE conn_id = ?`, cid).Scan(&vis, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, core.NewError(core.CodeNotFound, "连接配置不存在: "+cid, err)
	}
	if err != nil {
		return false, core.NewError(core.CodeInternal, "查询连接可见性失败", err)
	}
	if vis == "private" && strings.TrimSpace(ownerID) != strings.TrimSpace(userID) {
		return false, nil
	}
	return true, nil
}

// GetConnectionWithSecrets 获取含解密后凭据的完整连接配置（仅限服务端建连使用）
func (s *Store) GetConnectionWithSecrets(ctx context.Context, connID string) (core.ConnectionProfile, error) {
	return s.getConnectionInternal(ctx, connID, true)
}

func (s *Store) getConnectionInternal(ctx context.Context, connID string, includeSecrets bool) (core.ConnectionProfile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.db.QueryRowContext(ctx, `
		SELECT conn_id, name, driver, group_name, color, config_json, secret_enc, created_at, updated_at, owner_user_id, owner_username, visibility
		FROM connections WHERE conn_id = ?
	`, connID)
	p, err := s.scanConnection(row, includeSecrets)
	if errors.Is(err, sql.ErrNoRows) {
		return core.ConnectionProfile{}, core.NewError(core.CodeNotFound, "连接配置不存在: "+connID, err)
	}
	return p, err
}

// SaveConnection 新建或更新连接配置：
// - 强制同名冲突拦截（根治 BUG-T1 同名重复节点）
// - 更新时若密码/SSH 密钥/私钥为空，自动保留原已加密凭据，避免前端编辑非敏感字段误清密码
func (s *Store) SaveConnection(ctx context.Context, input core.ConnectionProfile) (core.ConnectionProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	name := strings.TrimSpace(input.Name)
	if name == "" {
		return core.ConnectionProfile{}, core.NewError(core.CodeBadRequest, "连接名称不能为空", nil)
	}
	if !input.Driver.IsValid() {
		return core.ConnectionProfile{}, core.NewError(core.CodeBadRequest, "不支持的数据库方言: "+string(input.Driver), nil)
	}

	now := time.Now().UnixMilli()
	nameNorm := normalizeConnName(name)
	connID := strings.TrimSpace(input.ConnID)
	isUpdate := connID != ""

	var (
		existingSecrets secretBundle
		createdAt       = now
	)
	if isUpdate {
		var oldSecretEnc string
		err := s.db.QueryRowContext(ctx, `SELECT secret_enc, created_at FROM connections WHERE conn_id = ?`, connID).
			Scan(&oldSecretEnc, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			// 指定了新 ID 但库中不存在，按新建处理
			isUpdate = false
			createdAt = now
		} else if err != nil {
			return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "查询原连接配置失败", err)
		} else if oldSecretEnc != "" {
			if plain, decErr := s.box.Decrypt(oldSecretEnc); decErr == nil {
				_ = json.Unmarshal(plain, &existingSecrets)
			}
		}
	} else {
		connID = uuid.NewString()
	}

	// 同名查重（排除自身 conn_id）
	var dupID string
	err := s.db.QueryRowContext(ctx, `SELECT conn_id FROM connections WHERE name_norm = ? AND conn_id <> ?`, nameNorm, connID).
		Scan(&dupID)
	if err == nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeConflict, fmt.Sprintf("已存在同名连接「%s」，请更换名称", name), nil)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "校验连接重名失败", err)
	}

	// 合并敏感字段（更新时留空即继承旧密文）
	secrets := secretBundle{
		Password: input.Password,
	}
	if secrets.Password == "" && isUpdate {
		secrets.Password = existingSecrets.Password
	}
	if input.SSL != nil {
		secrets.SSLClientKey = input.SSL.ClientKey
		if secrets.SSLClientKey == "" && isUpdate {
			secrets.SSLClientKey = existingSecrets.SSLClientKey
		}
	}
	if input.SSH != nil && input.SSH.Enabled {
		secrets.SSHSecret = input.SSH.Secret
		if secrets.SSHSecret == "" && isUpdate {
			secrets.SSHSecret = existingSecrets.SSHSecret
		}
		secrets.SSHPassphrase = input.SSH.Passphrase
		if secrets.SSHPassphrase == "" && isUpdate {
			secrets.SSHPassphrase = existingSecrets.SSHPassphrase
		}
	}

	secretJSON, err := json.Marshal(secrets)
	if err != nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "序列化敏感字段失败", err)
	}
	secretEnc, err := s.box.Encrypt(secretJSON)
	if err != nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "加密敏感字段失败", err)
	}

	// 写入 config_json 的对象强制脱敏，确保明文永不落入非加密列
	stored := input.Sanitized()
	stored.ConnID = connID
	stored.Name = name
	stored.HasPassword = secrets.Password != ""
	if stored.Visibility != "private" {
		stored.Visibility = "shared"
	}
	if stored.IdentifierQuoteMode == "" {
		stored.IdentifierQuoteMode = core.QuoteAuto
	}
	stored.CreatedAt = createdAt
	stored.UpdatedAt = now

	cfgBytes, err := json.Marshal(stored)
	if err != nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "序列化连接配置失败", err)
	}

	if isUpdate {
		_, err = s.db.ExecContext(ctx, `
			UPDATE connections
			SET name = ?, name_norm = ?, driver = ?, group_name = ?, color = ?, config_json = ?, secret_enc = ?, updated_at = ?,
			    owner_user_id = CASE WHEN ? != '' THEN ? ELSE owner_user_id END,
			    owner_username = CASE WHEN ? != '' THEN ? ELSE owner_username END,
			    visibility = ?
			WHERE conn_id = ?
		`, name, nameNorm, string(stored.Driver), stored.Group, stored.Color, string(cfgBytes), secretEnc, now,
			stored.OwnerUserID, stored.OwnerUserID, stored.OwnerUsername, stored.OwnerUsername, stored.Visibility, connID)
	} else {
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO connections (conn_id, name, name_norm, driver, group_name, color, config_json, secret_enc, created_at, updated_at, owner_user_id, owner_username, visibility)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, connID, name, nameNorm, string(stored.Driver), stored.Group, stored.Color, string(cfgBytes), secretEnc, createdAt, now, stored.OwnerUserID, stored.OwnerUsername, stored.Visibility)
	}
	if err != nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "保存连接配置失败", err)
	}
	return stored, nil
}

// DeleteConnection 删除指定连接配置
func (s *Store) DeleteConnection(ctx context.Context, connID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.ExecContext(ctx, `DELETE FROM connections WHERE conn_id = ?`, connID)
	if err != nil {
		return core.NewError(core.CodeInternal, "删除连接配置失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeNotFound, "连接配置不存在: "+connID, nil)
	}
	return nil
}

// CloneConnection 克隆一个已有连接（含其加密凭据），若未指定新名称则自动追加「(副本)」后缀避让重名
func (s *Store) CloneConnection(ctx context.Context, connID, newName string) (core.ConnectionProfile, error) {
	orig, err := s.GetConnectionWithSecrets(ctx, connID)
	if err != nil {
		return core.ConnectionProfile{}, err
	}
	targetName := strings.TrimSpace(newName)
	if targetName == "" {
		targetName = s.pickUniqueName(ctx, orig.Name+" (副本)")
	}
	cloned := orig.Clone()
	cloned.ConnID = ""
	cloned.Name = targetName
	return s.SaveConnection(ctx, cloned)
}

func (s *Store) pickUniqueName(ctx context.Context, base string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	candidate := base
	for i := 2; i < 1000; i++ {
		var exists string
		err := s.db.QueryRowContext(ctx, `SELECT conn_id FROM connections WHERE name_norm = ?`, normalizeConnName(candidate)).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate
		}
		candidate = fmt.Sprintf("%s %d", base, i)
	}
	return base + " " + uuid.NewString()[:6]
}

// ImportConnections 批量导入脱敏连接清单（自动跳过或按重名后缀导入，返回实际新增数量与跳过提示）
func (s *Store) ImportConnections(ctx context.Context, profiles []core.ConnectionProfile, renameOnConflict bool) (imported []core.ConnectionProfile, skipped []string, err error) {
	for _, p := range profiles {
		cp := p.Sanitized()
		cp.ConnID = ""
		saved, saveErr := s.SaveConnection(ctx, cp)
		if saveErr != nil {
			var dbErr *core.DbError
			if errors.As(saveErr, &dbErr) && dbErr.Code == core.CodeConflict {
				if renameOnConflict {
					cp.Name = s.pickUniqueName(ctx, cp.Name+" (导入)")
					saved, saveErr = s.SaveConnection(ctx, cp)
				} else {
					skipped = append(skipped, cp.Name)
					continue
				}
			}
		}
		if saveErr != nil {
			return imported, skipped, saveErr
		}
		imported = append(imported, saved)
	}
	return imported, skipped, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func (s *Store) scanConnection(sc rowScanner, includeSecrets bool) (core.ConnectionProfile, error) {
	var (
		connID, name, drv, groupName, color, cfgJSON, secretEnc string
		ownerUserID, ownerUsername, visibility                  string
		createdAt, updatedAt                                    int64
	)
	if err := sc.Scan(&connID, &name, &drv, &groupName, &color, &cfgJSON, &secretEnc, &createdAt, &updatedAt, &ownerUserID, &ownerUsername, &visibility); err != nil {
		return core.ConnectionProfile{}, err
	}

	var p core.ConnectionProfile
	if err := json.Unmarshal([]byte(cfgJSON), &p); err != nil {
		return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "解析连接配置 JSON 失败", err)
	}
	p.ConnID = connID
	p.Name = name
	p.Driver = core.DialectId(drv)
	p.Group = groupName
	p.Color = color
	p.OwnerUserID = ownerUserID
	p.OwnerUsername = ownerUsername
	if visibility != "private" {
		visibility = "shared"
	}
	p.Visibility = visibility
	p.CreatedAt = createdAt
	p.UpdatedAt = updatedAt

	if secretEnc != "" {
		plain, err := s.box.Decrypt(secretEnc)
		if err != nil {
			return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "解密连接凭据失败（请检查主密码或密钥文件是否匹配）", err)
		}
		var sb secretBundle
		if err := json.Unmarshal(plain, &sb); err != nil {
			return core.ConnectionProfile{}, core.NewError(core.CodeInternal, "解析解密后的凭据结构失败", err)
		}
		p.HasPassword = sb.Password != ""
		if includeSecrets {
			p.Password = sb.Password
			if p.SSL != nil {
				p.SSL.ClientKey = sb.SSLClientKey
			}
			if p.SSH != nil {
				p.SSH.Secret = sb.SSHSecret
				p.SSH.Passphrase = sb.SSHPassphrase
			}
		}
	}
	if !includeSecrets {
		p = p.Sanitized()
	}
	return p, nil
}
