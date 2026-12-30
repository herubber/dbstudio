package storage

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

var managedBackupIDPattern = regexp.MustCompile(`^bak-[a-z0-9]{12,32}$`)

// IsValidManagedBackupID 校验受管备份 ID 严格白名单格式，从语法层彻底杜绝路径穿越
func IsValidManagedBackupID(id string) bool {
	return managedBackupIDPattern.MatchString(strings.TrimSpace(id))
}

// ManagedBackupRecord 持久化受管 .dbbak 备份元数据（存储于 SQLite，跨 Web / stdio / MCP 互通）
type ManagedBackupRecord struct {
	BackupID       string `json:"backup_id"`
	Filename       string `json:"filename"`
	SourceConnID   string `json:"source_conn_id"`
	SourceDatabase string `json:"source_database,omitempty"`
	SourceSchema   string `json:"source_schema,omitempty"`
	SourceDialect  string `json:"source_dialect,omitempty"`
	OwnerUserID    string `json:"owner_user_id,omitempty"`
	OwnerUsername  string `json:"owner_username,omitempty"`
	SizeBytes      int64  `json:"size_bytes"`
	TableCount     int    `json:"table_count"`
	TotalRows      int64  `json:"total_rows"`
	Compression    string `json:"compression,omitempty"`
	TriggerKind    string `json:"trigger_kind,omitempty"` // manual | pre_sync
	JobID          string `json:"job_id,omitempty"`
	CreatedAtMs    int64  `json:"created_at_ms"`
}

// SaveManagedBackup 写入或更新一条受管备份元数据记录
func (s *Store) SaveManagedBackup(ctx context.Context, rec ManagedBackupRecord) (ManagedBackupRecord, error) {
	rec.BackupID = strings.TrimSpace(rec.BackupID)
	if !IsValidManagedBackupID(rec.BackupID) {
		return ManagedBackupRecord{}, core.NewError(core.CodeBadRequest, "非法的受管备份 ID 格式: "+rec.BackupID, nil)
	}
	if strings.TrimSpace(rec.Filename) == "" {
		rec.Filename = rec.BackupID + ".dbbak"
	}
	if strings.TrimSpace(rec.TriggerKind) == "" {
		rec.TriggerKind = "manual"
	}
	if strings.TrimSpace(rec.Compression) == "" {
		rec.Compression = "zstd"
	}
	if rec.CreatedAtMs <= 0 {
		rec.CreatedAtMs = time.Now().UnixMilli()
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO managed_backups (
			backup_id, filename, source_conn_id, source_database, source_schema, source_dialect,
			owner_user_id, owner_username, size_bytes, table_count, total_rows,
			compression, trigger_kind, job_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(backup_id) DO UPDATE SET
			filename = excluded.filename,
			source_conn_id = excluded.source_conn_id,
			source_database = excluded.source_database,
			source_schema = excluded.source_schema,
			source_dialect = excluded.source_dialect,
			owner_user_id = excluded.owner_user_id,
			owner_username = excluded.owner_username,
			size_bytes = excluded.size_bytes,
			table_count = excluded.table_count,
			total_rows = excluded.total_rows,
			compression = excluded.compression,
			trigger_kind = excluded.trigger_kind,
			job_id = excluded.job_id,
			created_at = excluded.created_at
	`,
		rec.BackupID, rec.Filename, rec.SourceConnID, rec.SourceDatabase, rec.SourceSchema, rec.SourceDialect,
		rec.OwnerUserID, rec.OwnerUsername, rec.SizeBytes, rec.TableCount, rec.TotalRows,
		rec.Compression, rec.TriggerKind, rec.JobID, rec.CreatedAtMs,
	)
	if err != nil {
		return ManagedBackupRecord{}, core.NewError(core.CodeInternal, "保存受管备份元数据失败", err)
	}
	return rec, nil
}

// GetManagedBackup 按 backup_id 查询单条受管备份记录
func (s *Store) GetManagedBackup(ctx context.Context, backupID string) (ManagedBackupRecord, error) {
	bid := strings.TrimSpace(backupID)
	if !IsValidManagedBackupID(bid) {
		return ManagedBackupRecord{}, core.NewError(core.CodeBadRequest, "非法的受管备份 ID 格式: "+bid, nil)
	}
	var rec ManagedBackupRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT backup_id, filename, source_conn_id, source_database, source_schema, source_dialect,
		       owner_user_id, owner_username, size_bytes, table_count, total_rows,
		       compression, trigger_kind, job_id, created_at
		FROM managed_backups
		WHERE backup_id = ?
	`, bid).Scan(
		&rec.BackupID, &rec.Filename, &rec.SourceConnID, &rec.SourceDatabase, &rec.SourceSchema, &rec.SourceDialect,
		&rec.OwnerUserID, &rec.OwnerUsername, &rec.SizeBytes, &rec.TableCount, &rec.TotalRows,
		&rec.Compression, &rec.TriggerKind, &rec.JobID, &rec.CreatedAtMs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedBackupRecord{}, core.NewError(core.CodeNotFound, "受管备份不存在: "+bid, nil)
	}
	if err != nil {
		return ManagedBackupRecord{}, core.NewError(core.CodeInternal, "读取受管备份元数据失败", err)
	}
	return rec, nil
}

// ListManagedBackups 按归属与可选连接过滤列出受管备份（按创建时间倒序）
func (s *Store) ListManagedBackups(ctx context.Context, ownerUserID string, includeAll bool, sourceConnID string, limit int) ([]ManagedBackupRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var (
		conds []string
		args  []any
	)
	if !includeAll && strings.TrimSpace(ownerUserID) != "" {
		conds = append(conds, "owner_user_id = ?")
		args = append(args, strings.TrimSpace(ownerUserID))
	}
	if cid := strings.TrimSpace(sourceConnID); cid != "" {
		conds = append(conds, "source_conn_id = ?")
		args = append(args, cid)
	}
	query := `
		SELECT backup_id, filename, source_conn_id, source_database, source_schema, source_dialect,
		       owner_user_id, owner_username, size_bytes, table_count, total_rows,
		       compression, trigger_kind, job_id, created_at
		FROM managed_backups
	`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询受管备份列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ManagedBackupRecord, 0)
	for rows.Next() {
		var rec ManagedBackupRecord
		if err := rows.Scan(
			&rec.BackupID, &rec.Filename, &rec.SourceConnID, &rec.SourceDatabase, &rec.SourceSchema, &rec.SourceDialect,
			&rec.OwnerUserID, &rec.OwnerUsername, &rec.SizeBytes, &rec.TableCount, &rec.TotalRows,
			&rec.Compression, &rec.TriggerKind, &rec.JobID, &rec.CreatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "扫描受管备份记录失败", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// DeleteManagedBackup 删除受管备份元数据记录（返回是否命中删除）
func (s *Store) DeleteManagedBackup(ctx context.Context, backupID string) (bool, error) {
	bid := strings.TrimSpace(backupID)
	if !IsValidManagedBackupID(bid) {
		return false, core.NewError(core.CodeBadRequest, "非法的受管备份 ID 格式: "+bid, nil)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM managed_backups WHERE backup_id = ?`, bid)
	if err != nil {
		return false, core.NewError(core.CodeInternal, "删除受管备份记录失败", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
