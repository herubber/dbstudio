package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

const maxERRevisionsPerDiagram = 20

// SavedERDiagramSummary 已保存 ER 关系图摘要（用于对象树与打开列表，不含大图快照载荷以保持低延迟）
type SavedERDiagramSummary struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	Description          string `json:"description,omitempty"`
	ConnID               string `json:"conn_id,omitempty"`
	ConnName             string `json:"conn_name,omitempty"`
	Driver               string `json:"driver,omitempty"`
	Database             string `json:"database,omitempty"`
	Schema               string `json:"schema,omitempty"`
	NodeCount            int    `json:"node_count"`
	EdgeCount            int    `json:"edge_count"`
	ScenarioCount        int    `json:"scenario_count,omitempty"`
	ScenariosUpdatedAtMs int64  `json:"scenarios_updated_at_ms,omitempty"`
	OwnerUserID          string `json:"owner_user_id,omitempty"`
	OwnerUsername        string `json:"owner_username,omitempty"`
	CreatedAtMs          int64  `json:"created_at_ms"`
	UpdatedAtMs          int64  `json:"updated_at_ms"`
}

// SavedERDiagram 完整已保存 ER 关系图记录（含表节点快照、拖拽坐标、物理外键与自定义连线 JSON）
type SavedERDiagram struct {
	SavedERDiagramSummary
	PayloadJSON string `json:"payload_json"`
}

// ERDiagramRevisionSummary ER 图历史修订摘要（用于修订列表与回滚选择）
type ERDiagramRevisionSummary struct {
	ID            string `json:"id"`
	DiagramID     string `json:"diagram_id"`
	RevisionNo    int    `json:"revision_no"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	NodeCount     int    `json:"node_count"`
	EdgeCount     int    `json:"edge_count"`
	ActorUsername string `json:"actor_username,omitempty"`
	ChangeSummary string `json:"change_summary,omitempty"`
	CreatedAtMs   int64  `json:"created_at_ms"`
}

// ERDiagramRevision ER 图完整历史修订记录
type ERDiagramRevision struct {
	ERDiagramRevisionSummary
	PayloadJSON string `json:"payload_json"`
}

// ERDiagramFilter 列表过滤条件
type ERDiagramFilter struct {
	ConnID         string
	Database       string
	Schema         string
	Keyword        string
	StandaloneOnly bool // 仅返回未绑定数据库连接的设计草案 ER 图
}

// ERDiagramAccessContext ER 图多账号访问与权限校验上下文
type ERDiagramAccessContext struct {
	UserID            string // 当前登录用户 ID（为空且 IncludeAll=true 表示单机免登录或内部全权调用）
	Username          string // 当前操作者用户名（用于记录修订作者）
	IsAdmin           bool   // 是否管理员
	IncludeAll        bool   // 单机未开认证或内部全权读取时跳过多账号隔离
	AllowedConnIDs    map[string]struct{}
	RestrictConnScope bool // 若为 true 且 AllowedConnIDs 非空，仅允许访问白名单连接（及无连接设计草案图）
}

// SaveERDiagramOptions 保存 ER 图扩展选项（乐观锁、修订说明与另存为场景克隆）
type SaveERDiagramOptions struct {
	ExpectedUpdatedAtMs  int64  // >0 时开启乐观锁：要求库内 updated_at 与该值一致，否则返回 CONFLICT
	ChangeSummary        string // 写入修订历史的变更说明
	ActorUsername        string // 本次变更操作者（覆盖默认的 OwnerUsername）
	SkipRevision         bool   // true 时不写入修订历史
	CloneScenariosFromID string // 可选：新建/另存为时从源 ER 图一并克隆全部独立场景用例
}

// ListERDiagrams 按最近更新时间倒序列出全部已保存的 ER 关系图摘要（单机/全权兼容接口）
func (s *Store) ListERDiagrams(ctx context.Context, filter ERDiagramFilter) ([]SavedERDiagramSummary, error) {
	return s.ListERDiagramsForAccess(ctx, filter, ERDiagramAccessContext{IncludeAll: true, IsAdmin: true})
}

// ListERDiagramsForAccess 按多账号可见性与连接白名单过滤列出 ER 关系图摘要
func (s *Store) ListERDiagramsForAccess(ctx context.Context, filter ERDiagramFilter, access ERDiagramAccessContext) ([]SavedERDiagramSummary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var clauses []string
	var args []any
	if filter.StandaloneOnly {
		clauses = append(clauses, "COALESCE(e.conn_id, '') = ''")
	} else if v := strings.TrimSpace(filter.ConnID); v != "" {
		clauses = append(clauses, "e.conn_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Database); v != "" {
		clauses = append(clauses, "LOWER(e.database_name) = LOWER(?)")
		args = append(args, v)
	}
	if v := strings.TrimSpace(filter.Schema); v != "" {
		clauses = append(clauses, "LOWER(e.schema_name) = LOWER(?)")
		args = append(args, v)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		like := "%" + kw + "%"
		clauses = append(clauses, "(e.name LIKE ? OR e.description LIKE ? OR e.conn_name LIKE ? OR e.database_name LIKE ? OR e.schema_name LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	// 多账号隔离条件：
	// 1. 若绑定了存在的连接：不能访问他人 private 连接（无论角色，严格与 connections 一致）；
	// 2. 若未绑定连接（独立设计草案图）或绑定连接已删：仅本人创建、历史无归属或管理员可见。
	if !access.IncludeAll {
		uid := strings.TrimSpace(access.UserID)
		if access.IsAdmin {
			clauses = append(clauses, `(
				COALESCE(e.conn_id, '') = ''
				OR c.conn_id IS NULL
				OR c.visibility != 'private'
				OR c.owner_user_id = ?
			)`)
			args = append(args, uid)
		} else {
			clauses = append(clauses, `(
				(COALESCE(e.conn_id, '') = '' AND (COALESCE(e.owner_user_id, '') = '' OR e.owner_user_id = ?))
				OR (COALESCE(e.conn_id, '') != '' AND c.conn_id IS NOT NULL AND (c.visibility != 'private' OR c.owner_user_id = ?))
				OR (COALESCE(e.conn_id, '') != '' AND c.conn_id IS NULL AND (COALESCE(e.owner_user_id, '') = '' OR e.owner_user_id = ?))
			)`)
			args = append(args, uid, uid, uid)
		}
	}

	q := `SELECT e.id, e.name, e.description, e.conn_id, e.conn_name, e.driver, e.database_name, e.schema_name,
	             e.node_count, e.edge_count, e.scenario_count, e.scenarios_updated_at,
	             e.owner_user_id, e.owner_username, e.created_at, e.updated_at
	      FROM er_diagrams e
	      LEFT JOIN connections c ON c.conn_id = e.conn_id`
	if len(clauses) > 0 {
		q += " WHERE " + strings.Join(clauses, " AND ")
	}
	q += " ORDER BY e.updated_at DESC, e.name ASC"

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
			&r.Database, &r.Schema, &r.NodeCount, &r.EdgeCount, &r.ScenarioCount, &r.ScenariosUpdatedAtMs,
			&r.OwnerUserID, &r.OwnerUsername, &r.CreatedAtMs, &r.UpdatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "读取已保存 ER 图记录失败", err)
		}
		if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 && strings.TrimSpace(r.ConnID) != "" {
			if _, ok := access.AllowedConnIDs[strings.TrimSpace(r.ConnID)]; !ok {
				continue
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetERDiagram 按 ID 读取单个已保存 ER 关系图完整记录（单机/全权兼容接口）
func (s *Store) GetERDiagram(ctx context.Context, id string) (SavedERDiagram, error) {
	return s.GetERDiagramForAccess(ctx, id, ERDiagramAccessContext{IncludeAll: true, IsAdmin: true})
}

// GetERDiagramForAccess 在多账号与白名单约束下读取单个已保存 ER 关系图
func (s *Store) GetERDiagramForAccess(ctx context.Context, id string, access ERDiagramAccessContext) (SavedERDiagram, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, err := s.getERDiagramLocked(ctx, id)
	if err != nil {
		return SavedERDiagram{}, err
	}
	if err := s.checkERAccessLocked(ctx, rec, access, false); err != nil {
		return SavedERDiagram{}, err
	}
	return rec, nil
}

// SaveERDiagram 新建、覆盖更新或重命名已保存 ER 关系图（单机/全权兼容接口）
func (s *Store) SaveERDiagram(ctx context.Context, rec SavedERDiagram) (SavedERDiagram, error) {
	return s.SaveERDiagramWithOptions(ctx, rec, ERDiagramAccessContext{IncludeAll: true, IsAdmin: true}, SaveERDiagramOptions{})
}

// SaveERDiagramWithOptions 在多账号权限、乐观锁与自动修订留档保护下保存 ER 关系图。
// 更新时若 PayloadJSON 留空，则自动沿用原画布快照（支持在左侧对象树直接快速重命名）。
func (s *Store) SaveERDiagramWithOptions(
	ctx context.Context,
	rec SavedERDiagram,
	access ERDiagramAccessContext,
	opts SaveERDiagramOptions,
) (SavedERDiagram, error) {
	rec.Name = strings.TrimSpace(rec.Name)
	if rec.Name == "" {
		return SavedERDiagram{}, core.NewError(core.CodeBadRequest, "ER 图保存名称不能为空", nil)
	}

	now := time.Now().UnixMilli()
	rec.ID = strings.TrimSpace(rec.ID)
	isUpdate := rec.ID != ""

	s.mu.Lock()
	defer s.mu.Unlock()

	var existing SavedERDiagram
	if isUpdate {
		ex, err := s.getERDiagramLocked(ctx, rec.ID)
		if err != nil {
			var dbErr *core.DbError
			if errors.As(err, &dbErr) && dbErr.Code == core.CodeNotFound {
				if opts.ExpectedUpdatedAtMs > 0 {
					return SavedERDiagram{}, core.NewError(core.CodeNotFound, "已保存的 ER 图不存在或已被删除: "+rec.ID, nil)
				}
				isUpdate = false
			} else {
				return SavedERDiagram{}, err
			}
		} else {
			existing = ex
			// 校验对原 ER 图的写权限
			if err := s.checkERAccessLocked(ctx, existing, access, true); err != nil {
				return SavedERDiagram{}, err
			}
			// 乐观锁校验（防浏览器与 MCP 或多 Agent 并发静默覆盖）
			if opts.ExpectedUpdatedAtMs > 0 && existing.UpdatedAtMs != opts.ExpectedUpdatedAtMs {
				conflictErr := core.NewError(core.CodeConflict, "ER 图已被其他会话修改，请刷新后重试", nil)
				conflictErr.Detail = fmt.Sprintf("expected_updated_at_ms=%d, current_updated_at_ms=%d", opts.ExpectedUpdatedAtMs, existing.UpdatedAtMs)
				conflictErr.Hint = "可重新读取最新 ER 图后合并变更，或另存为副本"
				return SavedERDiagram{}, conflictErr
			}

			rec.CreatedAtMs = existing.CreatedAtMs
			rec.ScenarioCount = existing.ScenarioCount
			rec.ScenariosUpdatedAtMs = existing.ScenariosUpdatedAtMs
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
			if existing.OwnerUserID != "" {
				rec.OwnerUserID = existing.OwnerUserID
				rec.OwnerUsername = existing.OwnerUsername
			}
		}
	}

	// 校验目标绑定连接的权限与白名单（拦截将图转移到无权/非白名单连接的越权行为）
	if targetConn := strings.TrimSpace(rec.ConnID); targetConn != "" {
		if err := s.checkConnAllowedLocked(ctx, targetConn, access); err != nil {
			return SavedERDiagram{}, err
		}
	}

	// 校验画布中新增或变更的节点级外部引用连接 source_conn_id，彻底堵死手工篡改快照越权探测他人私有库
	if newExtConns := diffNewPayloadSourceConnIDs(existing.PayloadJSON, rec.PayloadJSON, rec.ConnID); len(newExtConns) > 0 {
		for _, extCID := range newExtConns {
			if err := s.checkConnAllowedLocked(ctx, extCID, access); err != nil {
				return SavedERDiagram{}, err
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
		if rec.OwnerUserID == "" && access.UserID != "" {
			rec.OwnerUserID = access.UserID
		}
		if rec.OwnerUsername == "" && access.Username != "" {
			rec.OwnerUsername = access.Username
		}
	}

	// 确保每次保存的 UpdatedAtMs 严格单调递增，避免同一毫秒连续两次写入导致乐观锁误判
	if isUpdate && now <= existing.UpdatedAtMs {
		now = existing.UpdatedAtMs + 1
	}
	rec.UpdatedAtMs = now

	// 覆盖更新前自动将上一版本快照写入修订历史表（支持随时查看历史与一键回滚）
	if isUpdate && !opts.SkipRevision && strings.TrimSpace(existing.PayloadJSON) != "" {
		actor := strings.TrimSpace(opts.ActorUsername)
		if actor == "" {
			actor = strings.TrimSpace(access.Username)
		}
		if actor == "" {
			actor = existing.OwnerUsername
		}
		summary := strings.TrimSpace(opts.ChangeSummary)
		if summary == "" {
			summary = "更新前自动快照"
		}
		if err := s.appendERRevisionLocked(ctx, existing, actor, summary); err != nil {
			return SavedERDiagram{}, err
		}
	}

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
	if !isUpdate && strings.TrimSpace(opts.CloneScenariosFromID) != "" && strings.TrimSpace(opts.CloneScenariosFromID) != rec.ID {
		srcID := strings.TrimSpace(opts.CloneScenariosFromID)
		if srcRec, sErr := s.getERDiagramLocked(ctx, srcID); sErr == nil {
			if s.checkERAccessLocked(ctx, srcRec, access, false) == nil {
				if cnt, ts, cErr := s.cloneERScenariosLocked(ctx, srcID, rec.ID, now); cErr == nil && cnt > 0 {
					rec.ScenarioCount = cnt
					rec.ScenariosUpdatedAtMs = ts
				}
			}
		}
	}
	return rec, nil
}

// DeleteERDiagram 删除指定的已保存 ER 关系图（单机/全权兼容接口）
func (s *Store) DeleteERDiagram(ctx context.Context, id string) error {
	return s.DeleteERDiagramForAccess(ctx, id, ERDiagramAccessContext{IncludeAll: true, IsAdmin: true}, 0)
}

// DeleteERDiagramForAccess 在权限与可选乐观锁保护下删除指定的已保存 ER 关系图及其修订历史
func (s *Store) DeleteERDiagramForAccess(ctx context.Context, id string, access ERDiagramAccessContext, expectedUpdatedAtMs int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.getERDiagramLocked(ctx, id)
	if err != nil {
		return err
	}
	if err := s.checkERAccessLocked(ctx, existing, access, true); err != nil {
		return err
	}
	if expectedUpdatedAtMs > 0 && existing.UpdatedAtMs != expectedUpdatedAtMs {
		conflictErr := core.NewError(core.CodeConflict, "ER 图在删除前已被修改，请确认最新版本后再删除", nil)
		conflictErr.Detail = fmt.Sprintf("expected_updated_at_ms=%d, current_updated_at_ms=%d", expectedUpdatedAtMs, existing.UpdatedAtMs)
		return conflictErr
	}

	res, err := s.db.ExecContext(ctx, `DELETE FROM er_diagrams WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return core.NewError(core.CodeInternal, "删除 ER 图失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeNotFound, "已保存的 ER 图不存在: "+id, nil)
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM er_diagram_revisions WHERE diagram_id = ?`, strings.TrimSpace(id))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM er_diagram_scenarios WHERE diagram_id = ?`, strings.TrimSpace(id))
	return nil
}

// ListERDiagramRevisions 列出指定 ER 图的历史修订快照（按版本号倒序）
func (s *Store) ListERDiagramRevisions(ctx context.Context, diagramID string, access ERDiagramAccessContext, limit int) ([]ERDiagramRevisionSummary, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	existing, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return nil, err
	}
	if err := s.checkERAccessLocked(ctx, existing, access, false); err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, diagram_id, revision_no, name, description, node_count, edge_count, actor_username, change_summary, created_at
		FROM er_diagram_revisions
		WHERE diagram_id = ?
		ORDER BY revision_no DESC
		LIMIT ?
	`, strings.TrimSpace(diagramID), limit)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 ER 图修订历史失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := []ERDiagramRevisionSummary{}
	for rows.Next() {
		var r ERDiagramRevisionSummary
		if err := rows.Scan(
			&r.ID, &r.DiagramID, &r.RevisionNo, &r.Name, &r.Description,
			&r.NodeCount, &r.EdgeCount, &r.ActorUsername, &r.ChangeSummary, &r.CreatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "读取 ER 图修订记录失败", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetERDiagramRevision 读取指定 ER 图的某条历史修订完整快照（含 payload_json，供跨版本对比与评审导出使用）
func (s *Store) GetERDiagramRevision(ctx context.Context, diagramID, revisionID string, access ERDiagramAccessContext) (ERDiagramRevision, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	existing, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return ERDiagramRevision{}, err
	}
	if err := s.checkERAccessLocked(ctx, existing, access, false); err != nil {
		return ERDiagramRevision{}, err
	}

	var rev ERDiagramRevision
	err = s.db.QueryRowContext(ctx, `
		SELECT id, diagram_id, revision_no, name, description, node_count, edge_count, payload_json, actor_username, change_summary, created_at
		FROM er_diagram_revisions
		WHERE diagram_id = ? AND id = ?
	`, existing.ID, strings.TrimSpace(revisionID)).Scan(
		&rev.ID, &rev.DiagramID, &rev.RevisionNo, &rev.Name, &rev.Description,
		&rev.NodeCount, &rev.EdgeCount, &rev.PayloadJSON, &rev.ActorUsername, &rev.ChangeSummary, &rev.CreatedAtMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ERDiagramRevision{}, core.NewError(core.CodeNotFound, "指定的历史修订不存在: "+revisionID, nil)
	}
	if err != nil {
		return ERDiagramRevision{}, core.NewError(core.CodeInternal, "读取 ER 图历史修订失败", err)
	}
	return rev, nil
}

// RollbackERDiagram 将指定 ER 图回滚到某个历史修订快照（回滚前会自动保留当前版本，绝不丢数据）
func (s *Store) RollbackERDiagram(
	ctx context.Context,
	diagramID string,
	revisionID string,
	access ERDiagramAccessContext,
	expectedUpdatedAtMs int64,
) (SavedERDiagram, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return SavedERDiagram{}, err
	}
	if err := s.checkERAccessLocked(ctx, existing, access, true); err != nil {
		return SavedERDiagram{}, err
	}
	if expectedUpdatedAtMs > 0 && existing.UpdatedAtMs != expectedUpdatedAtMs {
		conflictErr := core.NewError(core.CodeConflict, "ER 图已被其他会话修改，请刷新后重试回滚", nil)
		conflictErr.Detail = fmt.Sprintf("expected_updated_at_ms=%d, current_updated_at_ms=%d", expectedUpdatedAtMs, existing.UpdatedAtMs)
		return SavedERDiagram{}, conflictErr
	}

	var rev ERDiagramRevision
	err = s.db.QueryRowContext(ctx, `
		SELECT id, diagram_id, revision_no, name, description, node_count, edge_count, payload_json, actor_username, change_summary, created_at
		FROM er_diagram_revisions
		WHERE diagram_id = ? AND id = ?
	`, strings.TrimSpace(diagramID), strings.TrimSpace(revisionID)).Scan(
		&rev.ID, &rev.DiagramID, &rev.RevisionNo, &rev.Name, &rev.Description,
		&rev.NodeCount, &rev.EdgeCount, &rev.PayloadJSON, &rev.ActorUsername, &rev.ChangeSummary, &rev.CreatedAtMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedERDiagram{}, core.NewError(core.CodeNotFound, "指定的历史修订不存在: "+revisionID, nil)
	}
	if err != nil {
		return SavedERDiagram{}, core.NewError(core.CodeInternal, "读取历史修订失败", err)
	}

	actor := strings.TrimSpace(access.Username)
	if actor == "" {
		actor = existing.OwnerUsername
	}
	if err := s.appendERRevisionLocked(ctx, existing, actor, fmt.Sprintf("回滚至 v%d 前自动备份", rev.RevisionNo)); err != nil {
		return SavedERDiagram{}, err
	}

	now := time.Now().UnixMilli()
	if now <= existing.UpdatedAtMs {
		now = existing.UpdatedAtMs + 1
	}
	restored := existing
	restored.Name = rev.Name
	restored.Description = rev.Description
	restored.NodeCount = rev.NodeCount
	restored.EdgeCount = rev.EdgeCount
	restored.PayloadJSON = rev.PayloadJSON
	restored.UpdatedAtMs = now

	_, err = s.db.ExecContext(ctx, `
		UPDATE er_diagrams
		SET name = ?, description = ?, node_count = ?, edge_count = ?, payload_json = ?, updated_at = ?
		WHERE id = ?
	`, restored.Name, restored.Description, restored.NodeCount, restored.EdgeCount, restored.PayloadJSON, restored.UpdatedAtMs, restored.ID)
	if err != nil {
		return SavedERDiagram{}, core.NewError(core.CodeInternal, "回滚 ER 图失败", err)
	}
	return restored, nil
}

func (s *Store) getERDiagramLocked(ctx context.Context, id string) (SavedERDiagram, error) {
	var r SavedERDiagram
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, conn_id, conn_name, driver, database_name, schema_name,
		       node_count, edge_count, scenario_count, scenarios_updated_at,
		       payload_json, owner_user_id, owner_username, created_at, updated_at
		FROM er_diagrams
		WHERE id = ?
	`, strings.TrimSpace(id)).Scan(
		&r.ID, &r.Name, &r.Description, &r.ConnID, &r.ConnName, &r.Driver,
		&r.Database, &r.Schema, &r.NodeCount, &r.EdgeCount, &r.ScenarioCount, &r.ScenariosUpdatedAtMs,
		&r.PayloadJSON, &r.OwnerUserID, &r.OwnerUsername, &r.CreatedAtMs, &r.UpdatedAtMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SavedERDiagram{}, core.NewError(core.CodeNotFound, "已保存的 ER 图不存在: "+id, nil)
	}
	if err != nil {
		return SavedERDiagram{}, core.NewError(core.CodeInternal, "读取已保存 ER 图失败", err)
	}
	return r, nil
}

func (s *Store) checkERAccessLocked(ctx context.Context, rec SavedERDiagram, access ERDiagramAccessContext, requireWrite bool) error {
	cid := strings.TrimSpace(rec.ConnID)
	// 先校验 MCP 连接白名单（即便单机 IncludeAll 也要服从显式白名单）
	if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 && cid != "" {
		if _, ok := access.AllowedConnIDs[cid]; !ok {
			return core.NewError(core.CodeForbidden, "该 ER 图归属连接不在当前允许访问的连接白名单内", nil)
		}
	}
	if access.IncludeAll {
		return nil
	}

	uid := strings.TrimSpace(access.UserID)
	if cid != "" {
		var vis, connOwner string
		err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM connections WHERE conn_id = ?`, cid).Scan(&vis, &connOwner)
		if err == nil {
			// 严禁访问他人的私有连接关联 ER 图（与 connections 隔离口径 100% 一致）
			if vis == "private" && strings.TrimSpace(connOwner) != uid {
				return core.NewError(core.CodeForbidden, "无权访问他人私有连接关联的 ER 图", nil)
			}
		} else if errors.Is(err, sql.ErrNoRows) {
			// 关联连接已被删除时，按图自身归属校验
			if !access.IsAdmin && strings.TrimSpace(rec.OwnerUserID) != "" && strings.TrimSpace(rec.OwnerUserID) != uid {
				return core.NewError(core.CodeForbidden, "无权访问该 ER 图", nil)
			}
		} else {
			return core.NewError(core.CodeInternal, "校验 ER 图关联连接权限失败", err)
		}
	} else {
		// 独立设计草案图：本人、历史无归属或管理员可见
		if !access.IsAdmin && strings.TrimSpace(rec.OwnerUserID) != "" && strings.TrimSpace(rec.OwnerUserID) != uid {
			return core.NewError(core.CodeForbidden, "无权访问他人创建的独立设计 ER 图", nil)
		}
	}

	// 写/删保护：普通成员不得覆盖或删除其他成员创建的 ER 图（可读取或另存副本）
	if requireWrite && !access.IsAdmin {
		owner := strings.TrimSpace(rec.OwnerUserID)
		if owner != "" && owner != uid {
			return core.NewError(core.CodeForbidden, "仅创建者或管理员可修改或删除此 ER 图（可另存为副本编辑）", nil)
		}
	}
	return nil
}

func (s *Store) checkConnAllowedLocked(ctx context.Context, connID string, access ERDiagramAccessContext) error {
	cid := strings.TrimSpace(connID)
	if cid == "" {
		return nil
	}
	if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
		if _, ok := access.AllowedConnIDs[cid]; !ok {
			return core.NewError(core.CodeForbidden, "目标连接 "+cid+" 不在当前允许访问的白名单中", nil)
		}
	}
	if access.IncludeAll {
		return nil
	}
	var vis, ownerID string
	err := s.db.QueryRowContext(ctx, `SELECT visibility, owner_user_id FROM connections WHERE conn_id = ?`, cid).Scan(&vis, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return core.NewError(core.CodeNotFound, "绑定连接不存在: "+cid, nil)
	}
	if err != nil {
		return core.NewError(core.CodeInternal, "查询目标连接可见性失败", err)
	}
	if vis == "private" && strings.TrimSpace(ownerID) != strings.TrimSpace(access.UserID) {
		return core.NewError(core.CodeForbidden, "无权将 ER 图绑定到他人私有连接", nil)
	}
	return nil
}

// extractPayloadSourceConnIDs 从 ER 快照 JSON 中轻量提取所有非空节点级 source_conn_id（避免 storage 依赖 schemaops 形成环）
func extractPayloadSourceConnIDs(payloadJSON string) map[string]bool {
	trimmed := strings.TrimSpace(payloadJSON)
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	var slim struct {
		Nodes []struct {
			Entity struct {
				SourceConnID string `json:"source_conn_id"`
			} `json:"entity"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(trimmed), &slim); err != nil {
		return nil
	}
	out := make(map[string]bool)
	for _, n := range slim.Nodes {
		if cid := strings.TrimSpace(n.Entity.SourceConnID); cid != "" {
			out[cid] = true
		}
	}
	return out
}

// diffNewPayloadSourceConnIDs 返回相较于旧快照新增的、且非主连接的外部节点 source_conn_id 列表
func diffNewPayloadSourceConnIDs(oldPayloadJSON, newPayloadJSON, primaryConnID string) []string {
	newSet := extractPayloadSourceConnIDs(newPayloadJSON)
	if len(newSet) == 0 {
		return nil
	}
	oldSet := extractPayloadSourceConnIDs(oldPayloadJSON)
	primary := strings.TrimSpace(primaryConnID)
	var out []string
	for cid := range newSet {
		if cid == primary {
			continue
		}
		if oldSet != nil && oldSet[cid] {
			continue
		}
		out = append(out, cid)
	}
	return out
}

func (s *Store) appendERRevisionLocked(ctx context.Context, snapshot SavedERDiagram, actor, summary string) error {
	var maxNo int
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision_no), 0) FROM er_diagram_revisions WHERE diagram_id = ?`, snapshot.ID).Scan(&maxNo)
	revID := "rev-" + uuid.NewString()[:12]
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO er_diagram_revisions (
			id, diagram_id, revision_no, name, description, node_count, edge_count,
			payload_json, actor_username, change_summary, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, revID, snapshot.ID, maxNo+1, snapshot.Name, snapshot.Description,
		snapshot.NodeCount, snapshot.EdgeCount, snapshot.PayloadJSON, actor, summary, now)
	if err != nil {
		return core.NewError(core.CodeInternal, "写入 ER 图修订历史失败", err)
	}
	// 仅保留最近 maxERRevisionsPerDiagram 条修订，控制 SQLite 体积
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM er_diagram_revisions
		WHERE diagram_id = ?
		  AND id NOT IN (
			SELECT id FROM er_diagram_revisions
			WHERE diagram_id = ?
			ORDER BY revision_no DESC
			LIMIT ?
		  )
	`, snapshot.ID, snapshot.ID, maxERRevisionsPerDiagram)
	return nil
}
