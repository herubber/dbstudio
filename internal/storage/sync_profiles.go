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

// SyncProfileRecord 可复用生产增量迁移与割接方案预设（存储源/目标配置、逐表策略、宽松比对、列变换、后置 SQL 与高水位线）
type SyncProfileRecord struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	ConfigJSON   string `json:"config_json"`
	LastSyncAtMs int64  `json:"last_sync_at_ms,omitempty"` // 上次同步成功时的启动毫秒时间戳（供 {{last_sync_at}} 自动记忆使用）
	CreatedAtMs  int64  `json:"created_at_ms"`
	UpdatedAtMs  int64  `json:"updated_at_ms"`
}

// ListSyncProfiles 按最近更新时间倒序列出全部已保存增量迁移方案
func (s *Store) ListSyncProfiles(ctx context.Context) ([]SyncProfileRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, config_json, last_sync_at, created_at, updated_at
		FROM sync_profiles
		ORDER BY updated_at DESC, name ASC
	`)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询增量迁移方案失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := []SyncProfileRecord{}
	for rows.Next() {
		var r SyncProfileRecord
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &r.ConfigJSON, &r.LastSyncAtMs, &r.CreatedAtMs, &r.UpdatedAtMs); err != nil {
			return nil, core.NewError(core.CodeInternal, "读取增量迁移方案失败", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetSyncProfile 按 ID 读取单个增量迁移方案
func (s *Store) GetSyncProfile(ctx context.Context, id string) (SyncProfileRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var r SyncProfileRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, config_json, last_sync_at, created_at, updated_at
		FROM sync_profiles
		WHERE id = ?
	`, strings.TrimSpace(id)).Scan(&r.ID, &r.Name, &r.Description, &r.ConfigJSON, &r.LastSyncAtMs, &r.CreatedAtMs, &r.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return SyncProfileRecord{}, core.NewError(core.CodeNotFound, "增量迁移方案不存在: "+id, nil)
	}
	if err != nil {
		return SyncProfileRecord{}, core.NewError(core.CodeInternal, "读取增量迁移方案失败", err)
	}
	return r, nil
}

// SaveSyncProfile 新建或更新增量迁移方案预设（更新时传入 LastSyncAtMs == 0 自动保留原水位线，传入 <0 显式清空）
func (s *Store) SaveSyncProfile(ctx context.Context, rec SyncProfileRecord) (SyncProfileRecord, error) {
	rec.Name = strings.TrimSpace(rec.Name)
	if rec.Name == "" {
		return SyncProfileRecord{}, core.NewError(core.CodeBadRequest, "迁移方案名称不能为空", nil)
	}
	if strings.TrimSpace(rec.ConfigJSON) == "" {
		rec.ConfigJSON = "{}"
	}
	now := time.Now().UnixMilli()
	isUpdate := strings.TrimSpace(rec.ID) != ""
	if !isUpdate {
		rec.ID = "syncp-" + uuid.NewString()[:12]
		rec.CreatedAtMs = now
	} else if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = now
	}
	rec.UpdatedAtMs = now

	s.mu.Lock()
	defer s.mu.Unlock()

	if isUpdate && rec.LastSyncAtMs == 0 {
		var prevWM int64
		if err := s.db.QueryRowContext(ctx, `SELECT last_sync_at FROM sync_profiles WHERE id = ?`, rec.ID).Scan(&prevWM); err == nil {
			rec.LastSyncAtMs = prevWM
		}
	} else if rec.LastSyncAtMs < 0 {
		rec.LastSyncAtMs = 0
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sync_profiles (id, name, description, config_json, last_sync_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			config_json = excluded.config_json,
			last_sync_at = excluded.last_sync_at,
			updated_at = excluded.updated_at
	`, rec.ID, rec.Name, rec.Description, rec.ConfigJSON, rec.LastSyncAtMs, rec.CreatedAtMs, rec.UpdatedAtMs)
	if err != nil {
		return SyncProfileRecord{}, core.NewError(core.CodeInternal, "保存增量迁移方案失败", err)
	}
	return rec, nil
}

// UpdateSyncProfileWatermark 原子更新指定迁移方案的高水位线时间戳（syncAtMs <= 0 表示重置清空）
func (s *Store) UpdateSyncProfileWatermark(ctx context.Context, id string, syncAtMs int64) error {
	if syncAtMs < 0 {
		syncAtMs = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `
		UPDATE sync_profiles SET last_sync_at = ?, updated_at = ?
		WHERE id = ?
	`, syncAtMs, time.Now().UnixMilli(), strings.TrimSpace(id))
	if err != nil {
		return core.NewError(core.CodeInternal, "更新迁移方案高水位线失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeNotFound, "增量迁移方案不存在: "+id, nil)
	}
	return nil
}

// DeleteSyncProfile 删除指定增量迁移方案
func (s *Store) DeleteSyncProfile(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM sync_profiles WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return core.NewError(core.CodeInternal, "删除增量迁移方案失败", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.NewError(core.CodeNotFound, "增量迁移方案不存在: "+id, nil)
	}
	return nil
}
