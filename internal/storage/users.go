package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// UserRole 极简两级用户角色（admin 管理员 / member 普通成员）
type UserRole string

const (
	RoleAdmin  UserRole = "admin"
	RoleMember UserRole = "member"
)

// UserRecord 多账号用户记录（PasswordHash 永不输出到 JSON）
type UserRecord struct {
	ID            string   `json:"id"`
	Username      string   `json:"username"`
	DisplayName   string   `json:"display_name,omitempty"`
	Role          UserRole `json:"role" enum:"admin,member"`
	PasswordHash  string   `json:"-"`
	Disabled      bool     `json:"disabled"`
	TokenVersion  int64    `json:"token_version"`
	CreatedAtMs   int64    `json:"created_at_ms"`
	UpdatedAtMs   int64    `json:"updated_at_ms"`
	LastLoginAtMs int64    `json:"last_login_at_ms,omitempty"`
}

// AuthAuditEntry 登录与安全操作审计日志条目
type AuthAuditEntry struct {
	ID          string `json:"id"`
	Event       string `json:"event"` // login_ok | login_fail | locked | unlock | password_changed | user_created | user_updated | user_deleted
	Username    string `json:"username,omitempty"`
	ClientIP    string `json:"client_ip,omitempty"`
	Detail      string `json:"detail,omitempty"`
	CreatedAtMs int64  `json:"created_at_ms"`
}

const maxAuthAuditRows = 500

func normalizeUsername(u string) string {
	return strings.ToLower(strings.TrimSpace(u))
}

// ListUsers 按角色与创建时间列出全部用户（不含密码哈希）
func (s *Store) ListUsers(ctx context.Context) ([]UserRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, username, display_name, role, password_hash, disabled, token_version, created_at, updated_at, last_login_at
		FROM users
		ORDER BY CASE WHEN role = 'admin' THEN 0 ELSE 1 END, created_at ASC
	`)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询用户列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]UserRecord, 0)
	for rows.Next() {
		u, err := scanUserRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetUserByID 按用户 ID 读取用户记录
func (s *Store) GetUserByID(ctx context.Context, id string) (UserRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.db.QueryRowContext(ctx, `
		SELECT id, username, display_name, role, password_hash, disabled, token_version, created_at, updated_at, last_login_at
		FROM users WHERE id = ?
	`, strings.TrimSpace(id))
	u, err := scanUserRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserRecord{}, core.NewError(core.CodeNotFound, "用户不存在", err)
	}
	return u, err
}

// GetUserByUsername 按用户名（不区分大小写）读取用户记录
func (s *Store) GetUserByUsername(ctx context.Context, username string) (UserRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := s.db.QueryRowContext(ctx, `
		SELECT id, username, display_name, role, password_hash, disabled, token_version, created_at, updated_at, last_login_at
		FROM users WHERE username_norm = ?
	`, normalizeUsername(username))
	u, err := scanUserRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UserRecord{}, core.NewError(core.CodeNotFound, "用户不存在", err)
	}
	return u, err
}

// CreateUser 创建新用户（强制用户名唯一）
func (s *Store) CreateUser(ctx context.Context, u UserRecord) (UserRecord, error) {
	uname := strings.TrimSpace(u.Username)
	norm := normalizeUsername(uname)
	if len(norm) < 2 || len(norm) > 48 {
		return UserRecord{}, core.NewError(core.CodeBadRequest, "用户名长度须在 2~48 个字符之间", nil)
	}
	if u.Role != RoleAdmin && u.Role != RoleMember {
		u.Role = RoleMember
	}
	if strings.TrimSpace(u.PasswordHash) == "" {
		return UserRecord{}, core.NewError(core.CodeBadRequest, "密码哈希不能为空", nil)
	}
	now := time.Now().UnixMilli()
	if strings.TrimSpace(u.ID) == "" {
		u.ID = "usr-" + uuid.NewString()[:12]
	}
	u.Username = uname
	if strings.TrimSpace(u.DisplayName) == "" {
		u.DisplayName = uname
	}
	if u.TokenVersion <= 0 {
		u.TokenVersion = 1
	}
	u.CreatedAtMs = now
	u.UpdatedAtMs = now

	s.mu.Lock()
	defer s.mu.Unlock()

	var dup string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE username_norm = ?`, norm).Scan(&dup)
	if err == nil {
		return UserRecord{}, core.NewError(core.CodeConflict, "用户名已存在: "+uname, nil)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return UserRecord{}, core.NewError(core.CodeInternal, "检查用户名重复失败", err)
	}

	disabledInt := 0
	if u.Disabled {
		disabledInt = 1
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO users (id, username, username_norm, display_name, role, password_hash, disabled, token_version, created_at, updated_at, last_login_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
	`, u.ID, u.Username, norm, u.DisplayName, string(u.Role), u.PasswordHash, disabledInt, u.TokenVersion, u.CreatedAtMs, u.UpdatedAtMs)
	if err != nil {
		return UserRecord{}, core.NewError(core.CodeInternal, "创建用户失败", err)
	}
	return u, nil
}

// UpdateUser 更新用户展示名、角色、禁用态、密码哈希与令牌版本号
func (s *Store) UpdateUser(ctx context.Context, u UserRecord) (UserRecord, error) {
	u.UpdatedAtMs = time.Now().UnixMilli()
	disabledInt := 0
	if u.Disabled {
		disabledInt = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.ExecContext(ctx, `
		UPDATE users
		SET display_name = ?, role = ?, password_hash = ?, disabled = ?, token_version = ?, updated_at = ?
		WHERE id = ?
	`, strings.TrimSpace(u.DisplayName), string(u.Role), u.PasswordHash, disabledInt, u.TokenVersion, u.UpdatedAtMs, u.ID)
	if err != nil {
		return UserRecord{}, core.NewError(core.CodeInternal, "更新用户信息失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return UserRecord{}, core.NewError(core.CodeNotFound, "用户不存在", nil)
	}
	return u, nil
}

// DeleteUser 删除指定用户
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return core.NewError(core.CodeInternal, "删除用户失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeNotFound, "用户不存在", nil)
	}
	return nil
}

// TouchUserLogin 记录最近一次成功登录时间戳
func (s *Store) TouchUserLogin(ctx context.Context, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, time.Now().UnixMilli(), strings.TrimSpace(id))
}

// CountEnabledUsers 统计当前未禁用的账号总数
func (s *Store) CountEnabledUsers(ctx context.Context) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM users WHERE disabled = 0`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// AppendAuthAudit 追加一条安全与登录审计记录（自动裁剪保留最近 500 条）
func (s *Store) AppendAuthAudit(ctx context.Context, entry AuthAuditEntry) {
	if s == nil {
		return
	}
	if entry.ID == "" {
		entry.ID = "aud-" + uuid.NewString()[:12]
	}
	if entry.CreatedAtMs == 0 {
		entry.CreatedAtMs = time.Now().UnixMilli()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO auth_audit_logs (id, event, username, client_ip, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, entry.ID, entry.Event, entry.Username, entry.ClientIP, entry.Detail, entry.CreatedAtMs)
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM auth_audit_logs WHERE id IN (
			SELECT id FROM auth_audit_logs ORDER BY created_at DESC LIMIT -1 OFFSET ?
		)
	`, maxAuthAuditRows)
}

// ListAuthAudits 按时间倒序查询近期安全审计日志
func (s *Store) ListAuthAudits(ctx context.Context, limit int) ([]AuthAuditEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, event, username, client_ip, detail, created_at
		FROM auth_audit_logs
		ORDER BY created_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询安全审计日志失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]AuthAuditEntry, 0)
	for rows.Next() {
		var e AuthAuditEntry
		if err := rows.Scan(&e.ID, &e.Event, &e.Username, &e.ClientIP, &e.Detail, &e.CreatedAtMs); err != nil {
			return nil, core.NewError(core.CodeInternal, "解析审计日志失败", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func scanUserRow(sc rowScanner) (UserRecord, error) {
	var (
		u           UserRecord
		roleStr     string
		disabledInt int
	)
	if err := sc.Scan(&u.ID, &u.Username, &u.DisplayName, &roleStr, &u.PasswordHash, &disabledInt, &u.TokenVersion, &u.CreatedAtMs, &u.UpdatedAtMs, &u.LastLoginAtMs); err != nil {
		return UserRecord{}, err
	}
	u.Role = UserRole(roleStr)
	if u.Role != RoleAdmin {
		u.Role = RoleMember
	}
	u.Disabled = disabledInt != 0
	return u, nil
}
