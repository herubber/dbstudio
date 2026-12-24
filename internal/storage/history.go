package storage

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// SQLHistoryEntry SQL 执行历史记录条目（按用户隔离并支持管理员审计）
type SQLHistoryEntry struct {
	ID            string `json:"id"`
	ConnID        string `json:"conn_id,omitempty"`
	ConnName      string `json:"conn_name,omitempty"`
	Dialect       string `json:"dialect,omitempty"`
	Database      string `json:"database,omitempty"`
	SQL           string `json:"sql"`
	Status        string `json:"status"`
	DurationMs    int64  `json:"duration_ms"`
	RowsAffected  int64  `json:"rows_affected"`
	ErrorMessage  string `json:"error_message,omitempty"`
	OwnerUserID   string `json:"owner_user_id,omitempty"`
	OwnerUsername string `json:"owner_username,omitempty"`
	ExecutedAtMs  int64  `json:"executed_at_ms"`
}

// SQLSnippet 用户收藏的常用 SQL 片段（按用户隔离）
type SQLSnippet struct {
	ID            string `json:"id,omitempty"`
	Title         string `json:"title"`
	Category      string `json:"category,omitempty"`
	Dialect       string `json:"dialect,omitempty"`
	SQL           string `json:"sql"`
	Description   string `json:"description,omitempty"`
	OwnerUserID   string `json:"owner_user_id,omitempty"`
	OwnerUsername string `json:"owner_username,omitempty"`
	UpdatedAtMs   int64  `json:"updated_at_ms,omitempty"`
}

const maxHistoryRows = 2000

// AppendSQLHistory 追加一条 SQL 执行历史，并自动裁剪超出上限的旧记录
func (s *Store) AppendSQLHistory(ctx context.Context, entry SQLHistoryEntry) error {
	sqlText := strings.TrimSpace(entry.SQL)
	if sqlText == "" {
		return nil
	}
	if entry.ID == "" {
		entry.ID = "his-" + uuid.NewString()
	}
	if entry.ExecutedAtMs == 0 {
		entry.ExecutedAtMs = time.Now().UnixMilli()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sql_history (id, conn_id, conn_name, dialect, database_name, sql_text, status, duration_ms, rows_affected, error_message, owner_user_id, owner_username, executed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, entry.ID, entry.ConnID, entry.ConnName, entry.Dialect, entry.Database, sqlText, entry.Status, entry.DurationMs, entry.RowsAffected, entry.ErrorMessage, entry.OwnerUserID, entry.OwnerUsername, entry.ExecutedAtMs)
	if err != nil {
		return core.NewError(core.CodeInternal, "写入 SQL 执行历史失败", err)
	}

	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM sql_history WHERE id IN (
			SELECT id FROM sql_history ORDER BY executed_at DESC LIMIT -1 OFFSET ?
		)
	`, maxHistoryRows)
	return nil
}

// ListSQLHistory 查询全量 SQL 历史（兼容单机/免登录模式）
func (s *Store) ListSQLHistory(ctx context.Context, keyword string, limit int) ([]SQLHistoryEntry, error) {
	return s.ListSQLHistoryForUser(ctx, keyword, limit, "", true)
}

// ListSQLHistoryForUser 按用户归属过滤查询最近执行的 SQL 历史（includeAll=true 时管理员可看全员）
func (s *Store) ListSQLHistoryForUser(ctx context.Context, keyword string, limit int, ownerUserID string, includeAll bool) ([]SQLHistoryEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	kw := strings.TrimSpace(keyword)
	uid := strings.TrimSpace(ownerUserID)
	var clauses []string
	var args []any

	if !includeAll && uid != "" {
		clauses = append(clauses, "owner_user_id = ?")
		args = append(args, uid)
	}
	if kw != "" {
		like := "%" + kw + "%"
		clauses = append(clauses, "(sql_text LIKE ? OR conn_name LIKE ? OR database_name LIKE ? OR owner_username LIKE ?)")
		args = append(args, like, like, like, like)
	}

	query := `SELECT id, conn_id, conn_name, dialect, database_name, sql_text, status, duration_ms, rows_affected, error_message, owner_user_id, owner_username, executed_at FROM sql_history`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY executed_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 SQL 历史失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]SQLHistoryEntry, 0)
	for rows.Next() {
		var e SQLHistoryEntry
		if err := rows.Scan(&e.ID, &e.ConnID, &e.ConnName, &e.Dialect, &e.Database, &e.SQL, &e.Status, &e.DurationMs, &e.RowsAffected, &e.ErrorMessage, &e.OwnerUserID, &e.OwnerUsername, &e.ExecutedAtMs); err != nil {
			return nil, core.NewError(core.CodeInternal, "扫描 SQL 历史失败", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ClearSQLHistory 清空全部执行历史
func (s *Store) ClearSQLHistory(ctx context.Context) error {
	return s.ClearSQLHistoryForUser(ctx, "", true)
}

// ClearSQLHistoryForUser 按用户清空执行历史（非管理员仅清空本人历史）
func (s *Store) ClearSQLHistoryForUser(ctx context.Context, ownerUserID string, clearAll bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	uid := strings.TrimSpace(ownerUserID)
	var err error
	if clearAll || uid == "" {
		_, err = s.db.ExecContext(ctx, `DELETE FROM sql_history`)
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM sql_history WHERE owner_user_id = ?`, uid)
	}
	if err != nil {
		return core.NewError(core.CodeInternal, "清空 SQL 历史失败", err)
	}
	return nil
}

// ListSnippets 列出所有常用 SQL 收藏片段（单机兼容）
func (s *Store) ListSnippets(ctx context.Context, keyword string) ([]SQLSnippet, error) {
	return s.ListSnippetsForUser(ctx, keyword, "", true)
}

// ListSnippetsForUser 按用户隔离列出 SQL 收藏片段（兼容历史无归属公共片段 owner_user_id=”）
func (s *Store) ListSnippetsForUser(ctx context.Context, keyword string, ownerUserID string, includeAll bool) ([]SQLSnippet, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	kw := strings.TrimSpace(keyword)
	uid := strings.TrimSpace(ownerUserID)
	var clauses []string
	var args []any

	if !includeAll && uid != "" {
		clauses = append(clauses, "(owner_user_id = ? OR owner_user_id = '')")
		args = append(args, uid)
	}
	if kw != "" {
		like := "%" + kw + "%"
		clauses = append(clauses, "(title LIKE ? OR sql_text LIKE ? OR category LIKE ? OR description LIKE ?)")
		args = append(args, like, like, like, like)
	}

	query := `SELECT id, title, category, dialect, sql_text, description, owner_user_id, owner_username, updated_at FROM sql_snippets`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY updated_at DESC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 SQL 收藏夹失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]SQLSnippet, 0)
	for rows.Next() {
		var item SQLSnippet
		if err := rows.Scan(&item.ID, &item.Title, &item.Category, &item.Dialect, &item.SQL, &item.Description, &item.OwnerUserID, &item.OwnerUsername, &item.UpdatedAtMs); err != nil {
			return nil, core.NewError(core.CodeInternal, "扫描 SQL 收藏夹失败", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// SaveSnippet 新建或更新 SQL 收藏片段（更新他人片段前由调用层做权限核查）
func (s *Store) SaveSnippet(ctx context.Context, item SQLSnippet) (SQLSnippet, error) {
	item.Title = strings.TrimSpace(item.Title)
	item.SQL = strings.TrimSpace(item.SQL)
	if item.Title == "" || item.SQL == "" {
		return SQLSnippet{}, core.NewError(core.CodeBadRequest, "片段标题与 SQL 内容不能为空", nil)
	}
	if item.ID == "" {
		item.ID = "snp-" + uuid.NewString()
	}
	item.UpdatedAtMs = time.Now().UnixMilli()

	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sql_snippets (id, title, category, dialect, sql_text, description, owner_user_id, owner_username, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			category = excluded.category,
			dialect = excluded.dialect,
			sql_text = excluded.sql_text,
			description = excluded.description,
			updated_at = excluded.updated_at
	`, item.ID, item.Title, item.Category, item.Dialect, item.SQL, item.Description, item.OwnerUserID, item.OwnerUsername, item.UpdatedAtMs)
	if err != nil {
		return SQLSnippet{}, core.NewError(core.CodeInternal, "保存 SQL 收藏片段失败", err)
	}
	return item, nil
}

// DeleteSnippet 删除指定 SQL 收藏片段
func (s *Store) DeleteSnippet(ctx context.Context, id string) error {
	return s.DeleteSnippetForUser(ctx, id, "", true)
}

// DeleteSnippetForUser 按归属权限删除 SQL 收藏片段
func (s *Store) DeleteSnippetForUser(ctx context.Context, id string, ownerUserID string, isAdmin bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	uid := strings.TrimSpace(ownerUserID)
	if isAdmin || uid == "" {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM sql_snippets WHERE id = ?`, id); err != nil {
			return core.NewError(core.CodeInternal, "删除 SQL 收藏片段失败", err)
		}
		return nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM sql_snippets WHERE id = ? AND owner_user_id = ?`, id, uid)
	if err != nil {
		return core.NewError(core.CodeInternal, "删除 SQL 收藏片段失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeForbidden, "无权删除他人或公共 SQL 片段", nil)
	}
	return nil
}
