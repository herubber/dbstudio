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

// SavedERDiagramSummary 已保存 ER 关系图摘要（用于对象树与打开列表，不含大图快照载荷以保持低延迟）
type SavedERDiagramSummary struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	ConnID        string `json:"conn_id,omitempty"`
	ConnName      string `json:"conn_name,omitempty"`
	Driver        string `json:"driver,omitempty"`
	Database      string `json:"database,omitempty"`
	Schema        string `json:"schema,omitempty"`
	NodeCount     int    `json:"node_count"`
	EdgeCount     int    `json:"edge_count"`
	OwnerUserID   string `json:"owner_user_id,omitempty"`
	OwnerUsername string `json:"owner_username,omitempty"`
	CreatedAtMs   int64  `json:"created_at_ms"`
	UpdatedAtMs   int64  `json:"updated_at_ms"`
}

// SavedERDiagram 完整已保存 ER 关系图记录（含表节点快照、拖拽坐标、物理外键与自定义连线 JSON）
type SavedERDiagram struct {
	SavedERDiagramSummary
	PayloadJSON string `json:"payload_json"`
}

// ERDiagramFilter 列表过滤条件
type ERDiagramFilter struct {
	ConnID   string
	Database string
	Schema   string
	Keyword  string
}

// ListERDiagrams 按最近更新时间倒序列出已保存的 ER 关系图摘要（支持按连接/库/模式/关键词过滤）
func (s *Store) ListERDiagrams(ctx context.Context, filter ERDiagramFilter) ([]SavedERDiagramSummary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var clauses []string
	var args []any
	if v := strings.TrimSpace(filter.ConnID); v != "" {
		clauses = append(clauses, "conn_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Database); v != "" {
		clauses = append(clauses, "LOWER(database_name) = LOWER(?)")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Schema); v != "" {
		clauses = append(clauses, "LOWER(schema_name) = LOWER(?)")
		args = append(args, v)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		like := "%" + kw + "%"
		clauses = append(clauses, "(name LIKE ? OR description LIKE ? OR conn_name LIKE ? OR database_name LIKE ? OR schema_name LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	q := `SELECT id, name, description, conn_id, conn_name, driver, database_name, schema_name,
	             node_count, edge_count, owner_user_id, owner_username, created_at, updated_at
	      FROM er_diagrams`
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY updated_at DESC, name ASC"

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询已保存 ER 图列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := []SavedERDiagramSummary{}
	for rows.Next() {
		var r SavedERDiagramSummary
		if err := rows.Scan(
			&r.ID, &r.Name, &r.Description, &r.ConnID, &r.ConnName, &r.Driver,
			&r.Database, &r.Schema, &r.NodeCount, &r.EdgeCount,
			&r.OwnerUserID, &r.OwnerUsername, &r.CreatedAtMs, &r.UpdatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "读取已保存 ER 图记录失败", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetERDiagram 按 ID 读取单个已保存 ER 关系图完整记录
func (s *Store) GetERDiagram(ctx context.Context, id string) (SavedERDiagram, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var r SavedERDiagram
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, conn_id, conn_name, driver, database_name, schema_name,
		       node_count, edge_count, payload_json, owner_user_id, owner_username, created_at, updated_at
		FROM er_diagrams
		WHERE id = ?
	`, strings.TrimSpace(id)).Scan(
		&r.ID, &r.Name, &r.Description, &r.ConnID, &r.ConnName, &r.Driver,
		&r.Database, &r.Schema, &r.NodeCount, &r.EdgeCount, &r.PayloadJSON,
		&r.OwnerUserID, &r.OwnerUsername, &r.CreatedAtMs, &r.UpdatedAtMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedERDiagram{}, core.NewError(core.CodeNotFound, "已保存的 ER 图不存在: "+id, nil)
	}
	if err != nil {
		return SavedERDiagram{}, core.NewError(core.CodeInternal, "读取已保存 ER 图失败", err)
	}
	return r, nil
}

// SaveERDiagram 新建、覆盖更新或重命名已保存 ER 关系图。
// 更新时若 PayloadJSON 留空，则自动沿用原画布快照（支持在左侧对象树直接快速重命名）。
func (s *Store) SaveERDiagram(ctx context.Context, rec SavedERDiagram) (SavedERDiagram, error) {
	rec.Name = strings.TrimSpace(rec.Name)
	if rec.Name == "" {
		return SavedERDiagram{}, core.NewError(core.CodeBadRequest, "ER 图保存名称不能为空", nil)
	}

	now := time.Now().UnixMilli()
	rec.ID = strings.TrimSpace(rec.ID)
	isUpdate := rec.ID != ""

	s.mu.Lock()
	defer s.mu.Unlock()

	if isUpdate {
		var existing SavedERDiagram
		err := s.db.QueryRowContext(ctx, `
			SELECT id, name, description, conn_id, conn_name, driver, database_name, schema_name,
			       node_count, edge_count, payload_json, owner_user_id, owner_username, created_at, updated_at
			FROM er_diagrams WHERE id = ?
		`, rec.ID).Scan(
			&existing.ID, &existing.Name, &existing.Description, &existing.ConnID, &existing.ConnName, &existing.Driver,
			&existing.Database, &existing.Schema, &existing.NodeCount, &existing.EdgeCount, &existing.PayloadJSON,
			&existing.OwnerUserID, &existing.OwnerUsername, &existing.CreatedAtMs, &existing.UpdatedAtMs,
		)
		if errors.Is(err, sql.ErrNoRows) {
			isUpdate = false
		} else if err != nil {
			return SavedERDiagram{}, core.NewError(core.CodeInternal, "读取原 ER 图失败", err)
		} else {
			rec.CreatedAtMs = existing.CreatedAtMs
			if strings.TrimSpace(rec.PayloadJSON) == "" {
				rec.PayloadJSON = existing.PayloadJSON
				if rec.NodeCount == 0 {
					rec.NodeCount = existing.NodeCount
				}
				if rec.EdgeCount == 0 {
					rec.EdgeCount = existing.EdgeCount
				}
			}
			if rec.ConnID == "" {
				rec.ConnID = existing.ConnID
			}
			if rec.ConnName == "" {
				rec.ConnName = existing.ConnName
			}
			if rec.Driver == "" {
				rec.Driver = existing.Driver
			}
			if rec.Database == "" {
				rec.Database = existing.Database
			}
			if rec.Schema == "" {
				rec.Schema = existing.Schema
			}
			if rec.OwnerUserID == "" {
				rec.OwnerUserID = existing.OwnerUserID
			}
			if rec.OwnerUsername == "" {
				rec.OwnerUsername = existing.OwnerUsername
			}
		}
	}

	if !isUpdate {
		if rec.ID == "" {
			rec.ID = "er-" + uuid.NewString()[:12]
		}
		if rec.CreatedAtMs <= 0 {
			rec.CreatedAtMs = now
		}
		if strings.TrimSpace(rec.PayloadJSON) == "" {
			rec.PayloadJSON = "{}"
		}
	}
	rec.UpdatedAtMs = now

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO er_diagrams (
			id, name, description, conn_id, conn_name, driver, database_name, schema_name,
			node_count, edge_count, payload_json, owner_user_id, owner_username, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			conn_id = excluded.conn_id,
			conn_name = excluded.conn_name,
			driver = excluded.driver,
			database_name = excluded.database_name,
			schema_name = excluded.schema_name,
			node_count = excluded.node_count,
			edge_count = excluded.edge_count,
			payload_json = excluded.payload_json,
			updated_at = excluded.updated_at
	`, rec.ID, rec.Name, rec.Description, rec.ConnID, rec.ConnName, rec.Driver,
		rec.Database, rec.Schema, rec.NodeCount, rec.EdgeCount, rec.PayloadJSON,
		rec.OwnerUserID, rec.OwnerUsername, rec.CreatedAtMs, rec.UpdatedAtMs)
	if err != nil {
		return SavedERDiagram{}, core.NewError(core.CodeInternal, "保存 ER 图失败", err)
	}
	return rec, nil
}

// DeleteERDiagram 删除指定的已保存 ER 关系图
func (s *Store) DeleteERDiagram(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM er_diagrams WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return core.NewError(core.CodeInternal, "删除 ER 图失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeNotFound, "已保存的 ER 图不存在: "+id, nil)
	}
	return nil
}
