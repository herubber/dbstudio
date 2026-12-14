package storage

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// SQLHistoryEntry SQL 执行历史记录条目（供历史回溯与快速重跑）
type SQLHistoryEntry struct {
	ID           string `json:"id"`
	ConnID       string `json:"conn_id,omitempty"`
	ConnName     string `json:"conn_name,omitempty"`
	Dialect      string `json:"dialect,omitempty"`
	Database     string `json:"database,omitempty"`
	SQL          string `json:"sql"`
	Status       string `json:"status"`
	DurationMs   int64  `json:"duration_ms"`
	RowsAffected int64  `json:"rows_affected"`
	ErrorMessage string `json:"error_message,omitempty"`
	ExecutedAtMs int64  `json:"executed_at_ms"`
}

// SQLSnippet 用户收藏的常用 SQL 片段
type SQLSnippet struct {
	ID          string `json:"id,omitempty"`
	Title       string `json:"title"`
	Category    string `json:"category,omitempty"`
	Dialect     string `json:"dialect,omitempty"`
	SQL         string `json:"sql"`
	Description string `json:"description,omitempty"`
	UpdatedAtMs int64  `json:"updated_at_ms,omitempty"`
}

const maxHistoryRows = 2000

// AppendSQLHistory 追加一条 SQL 执行历史，并自动裁剪超出 2000 条的旧记录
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
		INSERT INTO sql_history (id, conn_id, conn_name, dialect, database_name, sql_text, status, duration_ms, rows_affected, error_message, executed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, entry.ID, entry.ConnID, entry.ConnName, entry.Dialect, entry.Database, sqlText, entry.Status, entry.DurationMs, entry.RowsAffected, entry.ErrorMessage, entry.ExecutedAtMs)
	if err != nil {
		return core.NewError(core.CodeInternal, "写入 SQL 执行历史失败", err)
	}

	// 自动清理超过上限的历史记录，防止本地配置库膨胀
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM sql_history WHERE id IN (
			SELECT id FROM sql_history ORDER BY executed_at DESC LIMIT -1 OFFSET ?
		)
	`, maxHistoryRows)
	return nil
}

// ListSQLHistory 按关键词/连接过滤查询最近执行的 SQL 历史
func (s *Store) ListSQLHistory(ctx context.Context, keyword string, limit int) ([]SQLHistoryEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	kw := strings.TrimSpace(keyword)
	var query string
	var args []any
	if kw != "" {
		like := "%" + kw + "%"
		query = `
			SELECT id, conn_id, conn_name, dialect, database_name, sql_text, status, duration_ms, rows_affected, error_message, executed_at
			FROM sql_history
			WHERE sql_text LIKE ? OR conn_name LIKE ? OR database_name LIKE ?
			ORDER BY executed_at DESC
			LIMIT ?
		`
		args = []any{like, like, like, limit}
	} else {
		query = `
			SELECT id, conn_id, conn_name, dialect, database_name, sql_text, status, duration_ms, rows_affected, error_message, executed_at
			FROM sql_history
			ORDER BY executed_at DESC
			LIMIT ?
		`
		args = []any{limit}
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 SQL 历史失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]SQLHistoryEntry, 0)
	for rows.Next() {
		var e SQLHistoryEntry
		if err := rows.Scan(&e.ID, &e.ConnID, &e.ConnName, &e.Dialect, &e.Database, &e.SQL, &e.Status, &e.DurationMs, &e.RowsAffected, &e.ErrorMessage, &e.ExecutedAtMs); err != nil {
			return nil, core.NewError(core.CodeInternal, "扫描 SQL 历史失败", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ClearSQLHistory 清空执行历史
func (s *Store) ClearSQLHistory(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sql_history`); err != nil {
		return core.NewError(core.CodeInternal, "清空 SQL 历史失败", err)
	}
	return nil
}

// ListSnippets 列出所有常用 SQL 收藏片段
func (s *Store) ListSnippets(ctx context.Context, keyword string) ([]SQLSnippet, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	kw := strings.TrimSpace(keyword)
	var query string
	var args []any
	if kw != "" {
		like := "%" + kw + "%"
		query = `
			SELECT id, title, category, dialect, sql_text, description, updated_at
			FROM sql_snippets
			WHERE title LIKE ? OR sql_text LIKE ? OR category LIKE ? OR description LIKE ?
			ORDER BY updated_at DESC
		`
		args = []any{like, like, like, like}
	} else {
		query = `
			SELECT id, title, category, dialect, sql_text, description, updated_at
			FROM sql_snippets
			ORDER BY updated_at DESC
		`
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 SQL 收藏夹失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]SQLSnippet, 0)
	for rows.Next() {
		var item SQLSnippet
		if err := rows.Scan(&item.ID, &item.Title, &item.Category, &item.Dialect, &item.SQL, &item.Description, &item.UpdatedAtMs); err != nil {
			return nil, core.NewError(core.CodeInternal, "扫描 SQL 收藏夹失败", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// SaveSnippet 新建或更新 SQL 收藏片段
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
		INSERT INTO sql_snippets (id, title, category, dialect, sql_text, description, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			category = excluded.category,
			dialect = excluded.dialect,
			sql_text = excluded.sql_text,
			description = excluded.description,
			updated_at = excluded.updated_at
	`, item.ID, item.Title, item.Category, item.Dialect, item.SQL, item.Description, item.UpdatedAtMs)
	if err != nil {
		return SQLSnippet{}, core.NewError(core.CodeInternal, "保存 SQL 收藏片段失败", err)
	}
	return item, nil
}

// DeleteSnippet 删除指定 SQL 收藏片段
func (s *Store) DeleteSnippet(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sql_snippets WHERE id = ?`, id); err != nil {
		return core.NewError(core.CodeInternal, "删除 SQL 收藏片段失败", err)
	}
	return nil
}
