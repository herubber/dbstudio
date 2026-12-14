package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// TaskPayload 定期任务执行配置载荷（备份计划、定时 SQL 脚本或定时增量同步方案）
type TaskPayload struct {
	Tables             []string `json:"tables,omitempty"`
	OutputDir          string   `json:"output_dir,omitempty"`
	IncludeViews       bool     `json:"include_views,omitempty"`
	IncludeRoutines    bool     `json:"include_routines,omitempty"`
	ConsistentSnapshot bool     `json:"consistent_snapshot,omitempty"`
	SQL                string   `json:"sql,omitempty"`
	SyncProfileID      string   `json:"sync_profile_id,omitempty"` // 绑定的增量迁移方案 ID（kind == sync_profile）
	SyncDryRun         bool     `json:"sync_dry_run,omitempty"`    // 仅试跑只读比对不写入
	SyncSinceExpr      string   `json:"sync_since_expr,omitempty"` // 可选时间窗口替换（如 -24h / -7d 替换 {{since}}）
}

// ScheduledTask 定期任务持久化定义（同时服务内置 Cron 引擎与 CLI task-trigger）
type ScheduledTask struct {
	ID             string      `json:"id,omitempty"`
	Name           string      `json:"name"`
	Kind           string      `json:"kind" enum:"backup,sql_script,sync_profile"`
	CronExpr       string      `json:"cron_expr"`
	Enabled        bool        `json:"enabled"`
	ConnID         string      `json:"conn_id,omitempty"`
	Database       string      `json:"database,omitempty"`
	Schema         string      `json:"schema,omitempty"`
	Payload        TaskPayload `json:"payload"`
	RetentionCount int         `json:"retention_count"`
	LastRunAtMs    int64       `json:"last_run_at_ms,omitempty"`
	LastStatus     string      `json:"last_status,omitempty"`
	LastMessage    string      `json:"last_message,omitempty"`
	UpdatedAtMs    int64       `json:"updated_at_ms,omitempty"`
}

// TaskRunRecord 定期任务单次运行历史留痕
type TaskRunRecord struct {
	ID           string `json:"id"`
	TaskID       string `json:"task_id"`
	TaskName     string `json:"task_name"`
	TriggerBy    string `json:"trigger_by"`
	Status       string `json:"status" enum:"running,completed,failed"`
	StartedAtMs  int64  `json:"started_at_ms"`
	FinishedAtMs int64  `json:"finished_at_ms"`
	DurationMs   int64  `json:"duration_ms"`
	ArtifactPath string `json:"artifact_path,omitempty"`
	Message      string `json:"message,omitempty"`
}

// ListScheduledTasks 返回全部定期任务配置
func (s *Store) ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, kind, cron_expr, enabled, conn_id, database_name, schema_name,
		       payload_json, retention_count, last_run_at, last_status, last_message, updated_at
		FROM scheduled_tasks ORDER BY updated_at DESC`)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "读取定期任务列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ScheduledTask, 0)
	for rows.Next() {
		var t ScheduledTask
		var enabled int
		var payloadJSON string
		if err := rows.Scan(
			&t.ID, &t.Name, &t.Kind, &t.CronExpr, &enabled, &t.ConnID, &t.Database, &t.Schema,
			&payloadJSON, &t.RetentionCount, &t.LastRunAtMs, &t.LastStatus, &t.LastMessage, &t.UpdatedAtMs,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "解析定期任务记录失败", err)
		}
		t.Enabled = enabled != 0
		_ = json.Unmarshal([]byte(payloadJSON), &t.Payload)
		out = append(out, t)
	}
	return out, nil
}

// GetScheduledTask 按 ID 获取单个定期任务
func (s *Store) GetScheduledTask(ctx context.Context, id string) (*ScheduledTask, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var t ScheduledTask
	var enabled int
	var payloadJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, kind, cron_expr, enabled, conn_id, database_name, schema_name,
		       payload_json, retention_count, last_run_at, last_status, last_message, updated_at
		FROM scheduled_tasks WHERE id = ?`, id).Scan(
		&t.ID, &t.Name, &t.Kind, &t.CronExpr, &enabled, &t.ConnID, &t.Database, &t.Schema,
		&payloadJSON, &t.RetentionCount, &t.LastRunAtMs, &t.LastStatus, &t.LastMessage, &t.UpdatedAtMs,
	)
	if err == sql.ErrNoRows {
		return nil, core.NewError(core.CodeNotFound, "定期任务不存在: "+id, nil)
	}
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询定期任务失败", err)
	}
	t.Enabled = enabled != 0
	_ = json.Unmarshal([]byte(payloadJSON), &t.Payload)
	return &t, nil
}

// SaveScheduledTask 新增或更新定期任务
func (s *Store) SaveScheduledTask(ctx context.Context, t ScheduledTask) (ScheduledTask, error) {
	if strings.TrimSpace(t.Name) == "" {
		return ScheduledTask{}, core.NewError(core.CodeBadRequest, "任务名称不能为空", nil)
	}
	if t.Kind != "sync_profile" && strings.TrimSpace(t.ConnID) == "" {
		return ScheduledTask{}, core.NewError(core.CodeBadRequest, "必须选择目标连接", nil)
	}
	if t.ID == "" {
		t.ID = "tsk-" + uuid.NewString()[:10]
	}
	if t.RetentionCount < 0 {
		t.RetentionCount = 0
	}
	t.UpdatedAtMs = time.Now().UnixMilli()

	payloadBytes, _ := json.Marshal(t.Payload)
	enabled := 0
	if t.Enabled {
		enabled = 1
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO scheduled_tasks (
			id, name, kind, cron_expr, enabled, conn_id, database_name, schema_name,
			payload_json, retention_count, last_run_at, last_status, last_message, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name,
			kind=excluded.kind,
			cron_expr=excluded.cron_expr,
			enabled=excluded.enabled,
			conn_id=excluded.conn_id,
			database_name=excluded.database_name,
			schema_name=excluded.schema_name,
			payload_json=excluded.payload_json,
			retention_count=excluded.retention_count,
			updated_at=excluded.updated_at`,
		t.ID, t.Name, t.Kind, t.CronExpr, enabled, t.ConnID, t.Database, t.Schema,
		string(payloadBytes), t.RetentionCount, t.LastRunAtMs, t.LastStatus, t.LastMessage, t.UpdatedAtMs,
	)
	if err != nil {
		return ScheduledTask{}, core.NewError(core.CodeInternal, "保存定期任务失败", err)
	}
	return t, nil
}

// DeleteScheduledTask 删除定期任务及其运行记录
func (s *Store) DeleteScheduledTask(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM task_runs WHERE task_id = ?`, id)
	_, err := s.db.ExecContext(ctx, `DELETE FROM scheduled_tasks WHERE id = ?`, id)
	if err != nil {
		return core.NewError(core.CodeInternal, "删除定期任务失败", err)
	}
	return nil
}

// RecordTaskRun 保存任务运行记录并同步更新任务最近运行摘要
func (s *Store) RecordTaskRun(ctx context.Context, rec TaskRunRecord) error {
	if rec.ID == "" {
		rec.ID = "run-" + uuid.NewString()[:10]
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO task_runs (id, task_id, task_name, trigger_by, status, started_at, finished_at, duration_ms, artifact_path, message)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status=excluded.status,
			finished_at=excluded.finished_at,
			duration_ms=excluded.duration_ms,
			artifact_path=excluded.artifact_path,
			message=excluded.message`,
		rec.ID, rec.TaskID, rec.TaskName, rec.TriggerBy, rec.Status,
		rec.StartedAtMs, rec.FinishedAtMs, rec.DurationMs, rec.ArtifactPath, rec.Message,
	)
	if err != nil {
		return core.NewError(core.CodeInternal, "记录任务运行历史失败", err)
	}

	_, _ = s.db.ExecContext(ctx, `
		UPDATE scheduled_tasks SET last_run_at = ?, last_status = ?, last_message = ? WHERE id = ?`,
		rec.StartedAtMs, rec.Status, rec.Message, rec.TaskID,
	)
	// 单任务保留最近 100 条运行历史，避免 SQLite 无限膨胀
	_, _ = s.db.ExecContext(ctx, `
		DELETE FROM task_runs WHERE task_id = ? AND id NOT IN (
			SELECT id FROM task_runs WHERE task_id = ? ORDER BY started_at DESC LIMIT 100
		)`, rec.TaskID, rec.TaskID)
	return nil
}

// ListTaskRuns 返回指定任务最近的运行历史
func (s *Store) ListTaskRuns(ctx context.Context, taskID string, limit int) ([]TaskRunRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, task_name, trigger_by, status, started_at, finished_at, duration_ms, artifact_path, message
		FROM task_runs WHERE task_id = ? ORDER BY started_at DESC LIMIT ?`, taskID, limit)
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询任务运行历史失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]TaskRunRecord, 0)
	for rows.Next() {
		var r TaskRunRecord
		if err := rows.Scan(
			&r.ID, &r.TaskID, &r.TaskName, &r.TriggerBy, &r.Status,
			&r.StartedAtMs, &r.FinishedAtMs, &r.DurationMs, &r.ArtifactPath, &r.Message,
		); err != nil {
			return nil, core.NewError(core.CodeInternal, "解析任务运行历史失败", err)
		}
		out = append(out, r)
	}
	return out, nil
}
