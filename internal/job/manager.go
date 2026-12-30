package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// Kind 后台搬运与运维任务类型
type Kind string

const (
	KindExport        Kind = "export"
	KindImport        Kind = "import"
	KindCopy          Kind = "copy"
	KindBackup        Kind = "backup"
	KindRestore       Kind = "restore"
	KindTransfer      Kind = "transfer"
	KindDataSync      Kind = "data_sync"
	KindDataCompare   Kind = "data_compare"
	KindPatchReplay   Kind = "patch_replay"
	KindPatchRollback Kind = "patch_rollback"
)

// Status 任务生命周期状态
type Status string

const (
	StatusPending   Status = "pending"
	StatusRunning   Status = "running"
	StatusCompleted Status = "completed"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// TableSyncAudit 单表同步/搬运审计统计项
type TableSyncAudit struct {
	Table          string `json:"table"`
	SyncMode       string `json:"sync_mode,omitempty"`
	InsertCount    int64  `json:"insert_count"`
	UpdateCount    int64  `json:"update_count"`
	DeleteCount    int64  `json:"delete_count"`
	TargetRetained int64  `json:"target_retained"`
	SkippedCount   int64  `json:"skipped_count"`
	FailedCount    int64  `json:"failed_count"`
	DurationMs     int64  `json:"duration_ms"`
	Status         string `json:"status"` // ok | skipped | failed
	Message        string `json:"message,omitempty"`
}

// PostSQLAudit 后置 SQL 钩子执行明细
type PostSQLAudit struct {
	SQL        string `json:"sql"`
	Status     string `json:"status"` // ok | failed
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// AuditSummary 迁移/同步任务结构化审计摘要（供 Job Center 展示及一键导出 JSON/Markdown 报告）
type AuditSummary struct {
	SourceDialect  string           `json:"source_dialect,omitempty"`
	TargetDialect  string           `json:"target_dialect,omitempty"`
	BackupArtifact string           `json:"backup_artifact,omitempty"`
	TotalInserted  int64            `json:"total_inserted"`
	TotalUpdated   int64            `json:"total_updated"`
	TotalDeleted   int64            `json:"total_deleted"`
	TotalRetained  int64            `json:"total_retained"`
	TotalFailed    int64            `json:"total_failed"`
	DurationMs     int64            `json:"duration_ms"`
	Tables         []TableSyncAudit `json:"tables" nullable:"false"`
	PostSQL        []PostSQLAudit   `json:"post_sql" nullable:"false"`
}

// ArtifactRef 任务持久化产物条目（支持前置 .dbbak 备份、.dbpatch 变更包、回滚 SQL 等多产物共存，互不覆盖）
type ArtifactRef struct {
	Kind string `json:"kind" enum:"backup,patch,undo_sql,report,export,file"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Record 对外暴露的统一任务快照（OpenAPI 与 WS 推送共用唯一模型）
type Record struct {
	ID            string        `json:"id"`
	Kind          Kind          `json:"kind" enum:"export,import,copy,backup,restore,transfer,data_sync,data_compare,patch_replay,patch_rollback"`
	Title         string        `json:"title"`
	OwnerUserID   string        `json:"owner_user_id,omitempty"`
	OwnerUsername string        `json:"owner_username,omitempty"`
	SourceConnID  string        `json:"source_conn_id,omitempty"`
	TargetConnID  string        `json:"target_conn_id,omitempty"`
	BackupID      string        `json:"backup_id,omitempty"`
	Status        Status        `json:"status" enum:"pending,running,completed,failed,cancelled"`
	ProgressPct   int           `json:"progress_pct"`
	RowsDone      int64         `json:"rows_done"`
	RowsTotal     int64         `json:"rows_total"`
	RowsPerSec    int64         `json:"rows_per_sec"`
	TablesDone    int           `json:"tables_done"`
	TablesTotal   int           `json:"tables_total"`
	CurrentStage  string        `json:"current_stage,omitempty"`
	ArtifactName  string        `json:"artifact_name,omitempty"`
	ArtifactSize  int64         `json:"artifact_size,omitempty"`
	Artifacts     []ArtifactRef `json:"artifacts,omitempty"`
	ErrorMessage  string        `json:"error_message,omitempty"`
	Warnings      []string      `json:"warnings" nullable:"false"`
	Logs          []string      `json:"logs" nullable:"false"`
	AuditSummary  *AuditSummary `json:"audit_summary,omitempty"`
	CreatedAtMs   int64         `json:"created_at_ms"`
	StartedAtMs   int64         `json:"started_at_ms,omitempty"`
	FinishedAtMs  int64         `json:"finished_at_ms,omitempty"`
}

// Reporter 传递给业务执行函数的进度与日志上报句柄（内建 180ms 广播节流且并发安全，防高频事件淹没 WS）
type Reporter struct {
	mgr       *Manager
	jobID     string
	startedAt time.Time
	mu        sync.Mutex
	lastEmit  time.Time
}

func (r *Reporter) Log(format string, args ...any) {
	line := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	r.mgr.mutate(r.jobID, true, func(rec *Record) {
		if len(rec.Logs) >= 300 {
			rec.Logs = rec.Logs[len(rec.Logs)-299:]
		}
		rec.Logs = append(rec.Logs, line)
	})
}

func (r *Reporter) Warn(msg string) {
	r.mgr.mutate(r.jobID, true, func(rec *Record) {
		if len(rec.Warnings) < 200 {
			rec.Warnings = append(rec.Warnings, msg)
		}
	})
}

func (r *Reporter) SetStage(stage string) {
	r.mgr.mutate(r.jobID, true, func(rec *Record) {
		rec.CurrentStage = stage
	})
}

func (r *Reporter) SetTables(done, total int) {
	r.mgr.mutate(r.jobID, true, func(rec *Record) {
		rec.TablesDone = done
		rec.TablesTotal = total
		if total > 0 && rec.RowsTotal <= 0 {
			pct := done * 100 / total
			if pct > 99 {
				pct = 99
			}
			rec.ProgressPct = pct
		}
	})
}

func (r *Reporter) SetRows(done, total int64) {
	now := time.Now()
	r.mu.Lock()
	force := now.Sub(r.lastEmit) >= 180*time.Millisecond
	if force {
		r.lastEmit = now
	}
	r.mu.Unlock()
	elapsed := now.Sub(r.startedAt).Seconds()
	var rps int64
	if elapsed > 0.05 {
		rps = int64(float64(done) / elapsed)
	}
	r.mgr.mutate(r.jobID, force, func(rec *Record) {
		rec.RowsDone = done
		if total > 0 {
			rec.RowsTotal = total
			pct := int(done * 100 / total)
			if pct > 99 {
				pct = 99
			}
			rec.ProgressPct = pct
		}
		rec.RowsPerSec = rps
	})
}

func (r *Reporter) JobID() string {
	return r.jobID
}

// SetBackupID 将任务产出的持久化受管备份 ID 写回任务快照，供调用方与前端一步关联恢复
func (r *Reporter) SetBackupID(backupID string) {
	bid := strings.TrimSpace(backupID)
	if bid == "" {
		return
	}
	r.mgr.mutate(r.jobID, true, func(rec *Record) {
		rec.BackupID = bid
	})
}

func (r *Reporter) SetArtifact(filePath, downloadName string) {
	r.AddArtifact(inferArtifactKind(downloadName), filePath, downloadName)
}

// AddArtifact 向任务追加一个持久化产物（同时更新主产物字段以兼容旧调用，多产物并存互不覆盖）
func (r *Reporter) AddArtifact(kind, filePath, downloadName string) {
	var size int64
	if st, err := os.Stat(filePath); err == nil {
		size = st.Size()
	}
	if kind == "" {
		kind = inferArtifactKind(downloadName)
	}
	r.mgr.addArtifactPath(r.jobID, kind, filePath, downloadName, size)
}

func inferArtifactKind(name string) string {
	low := filepath.Ext(name)
	switch low {
	case ".dbbak":
		return "backup"
	case ".dbpatch":
		return "patch"
	case ".sql":
		return "undo_sql"
	case ".json":
		return "report"
	case ".xlsx", ".csv", ".tsv":
		return "export"
	default:
		return "file"
	}
}

func (r *Reporter) SetAuditSummary(summary *AuditSummary) {
	if summary == nil {
		return
	}
	if summary.Tables == nil {
		summary.Tables = []TableSyncAudit{}
	}
	if summary.PostSQL == nil {
		summary.PostSQL = []PostSQLAudit{}
	}
	cp := *summary
	cp.Tables = append([]TableSyncAudit{}, summary.Tables...)
	cp.PostSQL = append([]PostSQLAudit{}, summary.PostSQL...)
	r.mgr.mutate(r.jobID, true, func(rec *Record) {
		rec.AuditSummary = &cp
	})
}

// SubmitMeta 任务提交时原子绑定的归属与关联连接元数据（消除 Submit 后异步 SetOwner 的竞态窗口）
type SubmitMeta struct {
	OwnerUserID   string
	OwnerUsername string
	SourceConnID  string
	TargetConnID  string
	BackupID      string
}

type jobEntry struct {
	rec           Record
	artifactPath  string
	artifactFiles map[string]string
	cancel        context.CancelFunc
	done          chan struct{}
}

// EventListener 用于对接 WS 广播层实时推送任务快照
type EventListener func(rec Record)

// Manager 统一后台任务中心：支持多任务并发、实时进度推流、真取消、产物安全隔离与自动清理
type Manager struct {
	artifactRoot string
	maxHistory   int

	mu        sync.RWMutex
	jobs      map[string]*jobEntry
	listeners map[string]EventListener
}

func NewManager(dataDir string) *Manager {
	root := filepath.Join(dataDir, "artifacts")
	if dataDir == "" {
		root = filepath.Join(os.TempDir(), "dbstudio-artifacts")
	}
	_ = os.MkdirAll(root, 0o700)
	return &Manager{
		artifactRoot: root,
		maxHistory:   200,
		jobs:         make(map[string]*jobEntry),
		listeners:    make(map[string]EventListener),
	}
}

func (m *Manager) ArtifactDir(jobID string) (string, error) {
	dir := filepath.Join(m.artifactRoot, jobID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", core.NewError(core.CodeInternal, "创建任务产物目录失败", err)
	}
	return dir, nil
}

// Subscribe 注册任务更新广播回调，返回注销函数
func (m *Manager) Subscribe(fn EventListener) func() {
	id := uuid.NewString()
	m.mu.Lock()
	m.listeners[id] = fn
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.listeners, id)
		m.mu.Unlock()
	}
}

// Submit 提交并异步执行一个后台任务，立即返回初始任务快照
func (m *Manager) Submit(kind Kind, title string, run func(ctx context.Context, rep *Reporter) error) Record {
	return m.SubmitWithMeta(kind, title, SubmitMeta{}, run)
}

// SubmitWithMeta 提交并异步执行一个后台任务，同时原子绑定发起主体与关联源/目标连接元数据
func (m *Manager) SubmitWithMeta(kind Kind, title string, meta SubmitMeta, run func(ctx context.Context, rep *Reporter) error) Record {
	id := "job-" + uuid.NewString()[:12]
	now := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})

	rec := Record{
		ID:            id,
		Kind:          kind,
		Title:         title,
		OwnerUserID:   strings.TrimSpace(meta.OwnerUserID),
		OwnerUsername: strings.TrimSpace(meta.OwnerUsername),
		SourceConnID:  strings.TrimSpace(meta.SourceConnID),
		TargetConnID:  strings.TrimSpace(meta.TargetConnID),
		BackupID:      strings.TrimSpace(meta.BackupID),
		Status:        StatusPending,
		Warnings:      []string{},
		Logs:          []string{fmt.Sprintf("[%s] 任务已创建：%s", now.Format("15:04:05"), title)},
		CreatedAtMs:   now.UnixMilli(),
	}

	m.mu.Lock()
	m.jobs[id] = &jobEntry{rec: rec, artifactFiles: make(map[string]string), cancel: cancel, done: doneCh}
	m.pruneOldLocked()
	m.mu.Unlock()

	m.broadcast(cloneRecord(rec))

	go func() {
		defer close(doneCh)
		start := time.Now()
		rep := &Reporter{mgr: m, jobID: id, startedAt: start}
		m.mutate(id, true, func(r *Record) {
			r.Status = StatusRunning
			r.StartedAtMs = start.UnixMilli()
			r.CurrentStage = "正在初始化"
		})
		slog.Info("后台任务开始执行", "job_id", id, "kind", kind, "title", title)

		err := run(ctx, rep)
		finished := time.Now()
		elapsedDur := finished.Sub(start).Round(time.Millisecond)

		var finalSnap Record
		var lastStage string
		var diagLine string
		var dbErr *core.DbError
		if err != nil {
			_ = errors.As(err, &dbErr)
			diagLine = formatDbErrorDiagnostic(dbErr)
		}

		m.mutate(id, true, func(r *Record) {
			r.FinishedAtMs = finished.UnixMilli()
			lastStage = strings.TrimSpace(r.CurrentStage)
			elapsed := finished.Sub(start).Seconds()
			if elapsed > 0.01 && r.RowsDone > 0 {
				r.RowsPerSec = int64(float64(r.RowsDone) / elapsed)
			}
			switch {
			case err == nil:
				r.Status = StatusCompleted
				r.ProgressPct = 100
				r.CurrentStage = "已完成"
				r.Logs = append(r.Logs, fmt.Sprintf("[%s] 任务完成（共处理 %d 行，耗时 %s）", finished.Format("15:04:05"), r.RowsDone, elapsedDur))
			case ctx.Err() != nil:
				r.Status = StatusCancelled
				r.CurrentStage = "已取消"
				r.ErrorMessage = "用户已主动中止任务"
				r.Logs = append(r.Logs, fmt.Sprintf("[%s] 任务已被用户取消（中止前阶段：%s）", finished.Format("15:04:05"), lastStage))
			default:
				r.Status = StatusFailed
				if lastStage != "" && lastStage != "执行失败" {
					r.CurrentStage = fmt.Sprintf("执行失败（%s）", lastStage)
				} else {
					r.CurrentStage = "执行失败"
				}
				r.ErrorMessage = err.Error()
				if lastStage != "" && lastStage != "执行失败" {
					r.Logs = append(r.Logs, fmt.Sprintf("[%s] 任务失败（阶段：%s）：%s", finished.Format("15:04:05"), lastStage, err.Error()))
				} else {
					r.Logs = append(r.Logs, fmt.Sprintf("[%s] 任务失败：%s", finished.Format("15:04:05"), err.Error()))
				}
				if diagLine != "" {
					r.Logs = append(r.Logs, fmt.Sprintf("[%s] 错误诊断：%s", finished.Format("15:04:05"), diagLine))
				}
			}
			finalSnap = cloneRecord(*r)
		})

		// 释放任务锁后向服务端终端输出结构化日志，确保终端可直接获取完整排障线索
		switch finalSnap.Status {
		case StatusCompleted:
			slog.Info("后台任务执行完成",
				"job_id", id,
				"kind", kind,
				"title", title,
				"rows_done", finalSnap.RowsDone,
				"tables_done", finalSnap.TablesDone,
				"tables_total", finalSnap.TablesTotal,
				"elapsed", elapsedDur.String(),
			)
		case StatusCancelled:
			slog.Warn("后台任务已取消",
				"job_id", id,
				"kind", kind,
				"title", title,
				"stage", lastStage,
				"rows_done", finalSnap.RowsDone,
				"elapsed", elapsedDur.String(),
			)
		case StatusFailed:
			logAttrs := []any{
				"job_id", id,
				"kind", kind,
				"title", title,
				"stage", lastStage,
				"tables_done", finalSnap.TablesDone,
				"tables_total", finalSnap.TablesTotal,
				"rows_done", finalSnap.RowsDone,
				"elapsed", elapsedDur.String(),
				"error", err.Error(),
			}
			if dbErr != nil {
				logAttrs = append(logAttrs, "code", dbErr.Code)
				if dbErr.VendorCode != 0 {
					logAttrs = append(logAttrs, "vendor_code", dbErr.VendorCode)
				}
				if dbErr.SQLState != "" {
					logAttrs = append(logAttrs, "sql_state", dbErr.SQLState)
				}
				if dbErr.Detail != "" {
					logAttrs = append(logAttrs, "detail", dbErr.Detail)
				}
				if dbErr.Hint != "" {
					logAttrs = append(logAttrs, "hint", dbErr.Hint)
				}
				if dbErr.Schema != "" {
					logAttrs = append(logAttrs, "schema", dbErr.Schema)
				}
				if dbErr.Table != "" {
					logAttrs = append(logAttrs, "table", dbErr.Table)
				}
				if dbErr.Column != "" {
					logAttrs = append(logAttrs, "column", dbErr.Column)
				}
			}
			slog.Error("后台任务执行失败", logAttrs...)
		}
	}()

	return cloneRecord(rec)
}

// Cancel 中止运行中的任务
func (m *Manager) Cancel(jobID string) bool {
	m.mu.Lock()
	ent, ok := m.jobs[jobID]
	var cancel context.CancelFunc
	if ok && (ent.rec.Status == StatusPending || ent.rec.Status == StatusRunning) {
		cancel = ent.cancel
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

// Delete 删除已结束的任务记录并清理磁盘产物
func (m *Manager) Delete(jobID string) bool {
	m.mu.Lock()
	ent, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return false
	}
	if ent.rec.Status == StatusPending || ent.rec.Status == StatusRunning {
		ent.cancel()
	}
	delete(m.jobs, jobID)
	m.mu.Unlock()

	_ = os.RemoveAll(filepath.Join(m.artifactRoot, jobID))
	return true
}

// List 按创建时间倒序返回所有任务
func (m *Manager) List() []Record {
	m.mu.RLock()
	out := make([]Record, 0, len(m.jobs))
	for _, ent := range m.jobs {
		out = append(out, cloneRecord(ent.rec))
	}
	m.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAtMs > out[j].CreatedAtMs
	})
	return out
}

// Get 获取单个任务详情
func (m *Manager) Get(jobID string) (Record, bool) {
	m.mu.RLock()
	ent, ok := m.jobs[jobID]
	if !ok {
		m.mu.RUnlock()
		return Record{}, false
	}
	cp := cloneRecord(ent.rec)
	m.mu.RUnlock()
	return cp, true
}

// ArtifactInfo 返回某任务主可下载产物的文件路径与下载文件名
func (m *Manager) ArtifactInfo(jobID string) (filePath, downloadName string, ok bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ent, exists := m.jobs[jobID]
	if !exists || ent.artifactPath == "" {
		return "", "", false
	}
	return ent.artifactPath, ent.rec.ArtifactName, true
}

// ArtifactInfoByName 按指定产物文件名返回任务附属产物的安全磁盘路径（防路径穿越）
func (m *Manager) ArtifactInfoByName(jobID, name string) (filePath, downloadName string, ok bool) {
	if name == "" {
		return m.ArtifactInfo(jobID)
	}
	cleanName := filepath.Base(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	ent, exists := m.jobs[jobID]
	if !exists {
		return "", "", false
	}
	if p, found := ent.artifactFiles[cleanName]; found && p != "" {
		return p, cleanName, true
	}
	if ent.rec.ArtifactName == cleanName && ent.artifactPath != "" {
		return ent.artifactPath, ent.rec.ArtifactName, true
	}
	return "", "", false
}

// SetOwner 为刚提交的任务绑定发起用户归属（用于多账号隔离与审计）
func (m *Manager) SetOwner(jobID, userID, username string) {
	if strings.TrimSpace(jobID) == "" || strings.TrimSpace(userID) == "" {
		return
	}
	m.mutate(jobID, true, func(r *Record) {
		r.OwnerUserID = strings.TrimSpace(userID)
		r.OwnerUsername = strings.TrimSpace(username)
	})
}

// SetConnScope 为任务绑定关联的源/目标连接 ID，供分级令牌跨界隔离与审计校验
func (m *Manager) SetConnScope(jobID, sourceConnID, targetConnID string) {
	if strings.TrimSpace(jobID) == "" {
		return
	}
	src := strings.TrimSpace(sourceConnID)
	dst := strings.TrimSpace(targetConnID)
	if src == "" && dst == "" {
		return
	}
	m.mutate(jobID, false, func(r *Record) {
		if src != "" {
			r.SourceConnID = src
		}
		if dst != "" {
			r.TargetConnID = dst
		}
	})
}

// ActiveHeavyCount 返回当前处于运行/排队中的重型数据搬运与备份任务总数（用于并发限流）
func (m *Manager) ActiveHeavyCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cnt := 0
	for _, ent := range m.jobs {
		if ent.rec.Status == StatusPending || ent.rec.Status == StatusRunning {
			cnt++
		}
	}
	return cnt
}

// Wait 有限时长等待指定任务结束（超时仅返回当前快照，绝不取消后台任务），返回 (最新快照, 是否已终态)
func (m *Manager) Wait(ctx context.Context, jobID string, timeout time.Duration) (Record, bool) {
	m.mu.RLock()
	ent, ok := m.jobs[jobID]
	if !ok {
		m.mu.RUnlock()
		return Record{}, false
	}
	doneCh := ent.done
	snap := cloneRecord(ent.rec)
	m.mu.RUnlock()

	if snap.Status != StatusPending && snap.Status != StatusRunning {
		return snap, true
	}
	if timeout <= 0 || doneCh == nil {
		return snap, false
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-doneCh:
		rec, exists := m.Get(jobID)
		if !exists {
			return snap, true
		}
		return rec, true
	case <-timer.C:
		rec, exists := m.Get(jobID)
		if !exists {
			return snap, false
		}
		return rec, rec.Status != StatusPending && rec.Status != StatusRunning
	case <-ctx.Done():
		rec, exists := m.Get(jobID)
		if !exists {
			return snap, false
		}
		return rec, rec.Status != StatusPending && rec.Status != StatusRunning
	}
}

// ListForUser 按多账号权限过滤列出任务（管理员或免登录场景看全员，普通成员仅看本人任务）
func (m *Manager) ListForUser(userID string, isAdmin bool) []Record {
	all := m.List()
	if isAdmin || strings.TrimSpace(userID) == "" {
		return all
	}
	out := make([]Record, 0, len(all))
	for _, r := range all {
		if r.OwnerUserID == userID {
			out = append(out, r)
		}
	}
	return out
}

// CanAccess 判断指定用户是否有权查看、取消或下载该任务产物
func (m *Manager) CanAccess(jobID, userID string, isAdmin bool) bool {
	if isAdmin || strings.TrimSpace(userID) == "" {
		return true
	}
	rec, ok := m.Get(jobID)
	if !ok {
		return false
	}
	return rec.OwnerUserID == userID
}

// Shutdown 服务优雅退出时取消所有运行中任务
func (m *Manager) Shutdown() {
	m.mu.Lock()
	cancels := make([]context.CancelFunc, 0)
	for _, ent := range m.jobs {
		if ent.rec.Status == StatusPending || ent.rec.Status == StatusRunning {
			cancels = append(cancels, ent.cancel)
		}
	}
	m.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (m *Manager) setArtifactPath(jobID, filePath, name string, size int64) {
	m.addArtifactPath(jobID, inferArtifactKind(name), filePath, name, size)
}

func (m *Manager) addArtifactPath(jobID, kind, filePath, name string, size int64) {
	cleanName := filepath.Base(name)
	m.mu.Lock()
	ent, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return
	}
	if ent.artifactFiles == nil {
		ent.artifactFiles = make(map[string]string)
	}
	ent.artifactFiles[cleanName] = filePath
	ent.artifactPath = filePath
	ent.rec.ArtifactName = cleanName
	ent.rec.ArtifactSize = size
	replaced := false
	for i := range ent.rec.Artifacts {
		if ent.rec.Artifacts[i].Name == cleanName {
			ent.rec.Artifacts[i] = ArtifactRef{Kind: kind, Name: cleanName, Size: size}
			replaced = true
			break
		}
	}
	if !replaced {
		ent.rec.Artifacts = append(ent.rec.Artifacts, ArtifactRef{Kind: kind, Name: cleanName, Size: size})
	}
	snap := cloneRecord(ent.rec)
	m.mu.Unlock()
	m.broadcast(snap)
}

func (m *Manager) mutate(jobID string, emit bool, fn func(*Record)) {
	m.mu.Lock()
	ent, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return
	}
	fn(&ent.rec)
	var snap Record
	if emit {
		snap = cloneRecord(ent.rec)
	}
	m.mu.Unlock()
	if emit {
		m.broadcast(snap)
	}
}

func (m *Manager) broadcast(rec Record) {
	m.mu.RLock()
	fns := make([]EventListener, 0, len(m.listeners))
	for _, fn := range m.listeners {
		fns = append(fns, fn)
	}
	m.mu.RUnlock()
	for _, fn := range fns {
		fn(rec)
	}
}

func (m *Manager) pruneOldLocked() {
	if len(m.jobs) <= m.maxHistory {
		return
	}
	var finished []*jobEntry
	for _, ent := range m.jobs {
		if ent.rec.Status != StatusPending && ent.rec.Status != StatusRunning {
			finished = append(finished, ent)
		}
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].rec.CreatedAtMs < finished[j].rec.CreatedAtMs
	})
	for len(m.jobs) > m.maxHistory && len(finished) > 0 {
		victim := finished[0]
		finished = finished[1:]
		delete(m.jobs, victim.rec.ID)
		_ = os.RemoveAll(filepath.Join(m.artifactRoot, victim.rec.ID))
	}
}

func cloneRecord(r Record) Record {
	cp := r
	cp.Warnings = append([]string{}, r.Warnings...)
	cp.Logs = append([]string{}, r.Logs...)
	if len(r.Artifacts) > 0 {
		cp.Artifacts = append([]ArtifactRef{}, r.Artifacts...)
	}
	if r.AuditSummary != nil {
		ac := *r.AuditSummary
		ac.Tables = append([]TableSyncAudit{}, r.AuditSummary.Tables...)
		ac.PostSQL = append([]PostSQLAudit{}, r.AuditSummary.PostSQL...)
		cp.AuditSummary = &ac
	}
	return cp
}

// formatDbErrorDiagnostic 提取 DbError 的数据库诊断元数据（错误码/SQLState/详情/对象），辅助快速定位失败原因
func formatDbErrorDiagnostic(dbErr *core.DbError) string {
	if dbErr == nil {
		return ""
	}
	parts := make([]string, 0, 8)
	if dbErr.Code != "" {
		parts = append(parts, fmt.Sprintf("code=%s", dbErr.Code))
	}
	if dbErr.VendorCode != 0 {
		parts = append(parts, fmt.Sprintf("vendor_code=%d", dbErr.VendorCode))
	}
	if dbErr.SQLState != "" {
		parts = append(parts, fmt.Sprintf("sql_state=%s", dbErr.SQLState))
	}
	if dbErr.Schema != "" {
		parts = append(parts, fmt.Sprintf("schema=%s", dbErr.Schema))
	}
	if dbErr.Table != "" {
		parts = append(parts, fmt.Sprintf("table=%s", dbErr.Table))
	}
	if dbErr.Column != "" {
		parts = append(parts, fmt.Sprintf("column=%s", dbErr.Column))
	}
	if dbErr.Constraint != "" {
		parts = append(parts, fmt.Sprintf("constraint=%s", dbErr.Constraint))
	}
	if dbErr.Detail != "" {
		parts = append(parts, fmt.Sprintf("detail=%s", dbErr.Detail))
	}
	if dbErr.Hint != "" {
		parts = append(parts, fmt.Sprintf("hint=%s", dbErr.Hint))
	}
	// 仅保留超过基础 code 的有效诊断信息，避免无额外上下文时重复刷屏
	if len(parts) <= 1 {
		return ""
	}
	return strings.Join(parts, " | ")
}
