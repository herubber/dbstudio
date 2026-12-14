package dba

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// CronValidationResult Cron 表达式校验与未来触发时刻预测结果
type CronValidationResult struct {
	Valid    bool     `json:"valid"`
	Error    string   `json:"error,omitempty"`
	NextRuns []string `json:"next_runs" nullable:"false"`
}

// Service DBA 深度运维与定期任务调度统一服务
type Service struct {
	store    *storage.Store
	sessions *session.Manager
	jobs     *job.Manager
	pipeline *pipeline.Service
	compare  *compare.Service
	dataDir  string

	mu            sync.Mutex
	lastTriggered map[string]int64 // taskID -> 上次触发的分钟戳 (Unix / 60)，避免同一分钟重复触发
}

// SetCompare 注入比对与同步服务，使定期任务支持直接调度执行增量迁移方案 (sync_profile)
func (s *Service) SetCompare(cmp *compare.Service) {
	s.compare = cmp
}

// NewService 构造 DBA 运维与定期任务服务
func NewService(
	store *storage.Store,
	sessions *session.Manager,
	jobs *job.Manager,
	pipe *pipeline.Service,
	dataDir string,
) *Service {
	return &Service{
		store:         store,
		sessions:      sessions,
		jobs:          jobs,
		pipeline:      pipe,
		dataDir:       dataDir,
		lastTriggered: make(map[string]int64),
	}
}

func (s *Service) openEphemeral(ctx context.Context, connID, database string) (session.OpenResult, func(), error) {
	if strings.TrimSpace(connID) == "" {
		return session.OpenResult{}, nil, core.NewError(core.CodeBadRequest, "必须指定 conn_id", nil)
	}
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return session.OpenResult{}, nil, err
	}
	return res, func() {
		s.sessions.Close(context.Background(), res.SessionID)
	}, nil
}

// ---- 纯 Go 零三方库 5 段标准 Cron 表达式解析器（分 时 日 月 周） ----

type cronSchedule struct {
	minute map[int]bool // 0-59
	hour   map[int]bool // 0-23
	dom    map[int]bool // 1-31
	month  map[int]bool // 1-12
	dow    map[int]bool // 0-6 (0=周日, 支持7=周日)
}

// ValidateCron 校验 5 段标准 Cron（及 @hourly/@daily/@weekly 别名），返回未来 5 次触发时间
func ValidateCron(expr string) CronValidationResult {
	sched, err := parseCron(expr)
	if err != nil {
		return CronValidationResult{Valid: false, Error: err.Error(), NextRuns: []string{}}
	}
	next := sched.nextN(time.Now(), 5)
	out := make([]string, len(next))
	for i, t := range next {
		out[i] = t.Format("2006-01-02 15:04")
	}
	return CronValidationResult{Valid: true, NextRuns: out}
}

func parseCron(raw string) (*cronSchedule, error) {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "@hourly":
		s = "0 * * * *"
	case "@daily", "@midnight":
		s = "0 0 * * *"
	case "@weekly":
		s = "0 0 * * 0"
	case "@monthly":
		s = "0 0 1 * *"
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return nil, fmt.Errorf("Cron 表达式必须为 5 段（分 时 日 月 周），例如 '0 2 * * *' 或 '*/30 * * * *'")
	}
	minSet, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hourSet, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	domSet, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return nil, fmt.Errorf("日期段错误: %w", err)
	}
	monSet, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return nil, fmt.Errorf("月份段错误: %w", err)
	}
	dowSet, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return nil, fmt.Errorf("星期段错误: %w", err)
	}
	return &cronSchedule{
		minute: minSet,
		hour:   hourSet,
		dom:    domSet,
		month:  monSet,
		dow:    dowSet,
	}, nil
}

func parseCronField(field string, minVal, maxVal int, allowSevenAsZero bool) (map[int]bool, error) {
	set := make(map[int]bool)
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("包含空项")
		}
		step := 1
		rangeExpr := part
		if strings.Contains(part, "/") {
			seg := strings.Split(part, "/")
			if len(seg) != 2 {
				return nil, fmt.Errorf("非法步长 %q", part)
			}
			rangeExpr = seg[0]
			st, err := strconv.Atoi(seg[1])
			if err != nil || st <= 0 {
				return nil, fmt.Errorf("步长必须为正整数: %q", seg[1])
			}
			step = st
		}

		start, end := minVal, maxVal
		switch {
		case rangeExpr == "*":
			// 全范围
		case strings.Contains(rangeExpr, "-"):
			bounds := strings.Split(rangeExpr, "-")
			if len(bounds) != 2 {
				return nil, fmt.Errorf("非法范围 %q", rangeExpr)
			}
			a, err1 := strconv.Atoi(bounds[0])
			b, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("非法数字范围 %q", rangeExpr)
			}
			if allowSevenAsZero && a == 7 {
				a = 0
			}
			if allowSevenAsZero && b == 7 {
				b = 6
			}
			if a < minVal || b > maxVal || a > b {
				return nil, fmt.Errorf("数值越界 %q（允许 %d..%d）", rangeExpr, minVal, maxVal)
			}
			start, end = a, b
		default:
			v, err := strconv.Atoi(rangeExpr)
			if err != nil {
				return nil, fmt.Errorf("非法数字 %q", rangeExpr)
			}
			if allowSevenAsZero && v == 7 {
				v = 0
			}
			if v < minVal || v > maxVal {
				return nil, fmt.Errorf("数值 %d 越界（允许 %d..%d）", v, minVal, maxVal)
			}
			start = v
			if !strings.Contains(part, "/") {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			set[v] = true
		}
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("未匹配任何有效时间值")
	}
	return set, nil
}

func (c *cronSchedule) matches(t time.Time) bool {
	return c.minute[t.Minute()] &&
		c.hour[t.Hour()] &&
		c.dom[t.Day()] &&
		c.month[int(t.Month())] &&
		c.dow[int(t.Weekday())]
}

func (c *cronSchedule) nextN(from time.Time, count int) []time.Time {
	out := make([]time.Time, 0, count)
	cur := from.Truncate(time.Minute).Add(time.Minute)
	// 最多向前扫描 366 天防止极端不可达日期（如 2 月 31 日）死循环
	limit := cur.Add(366 * 24 * time.Hour)
	for len(out) < count && cur.Before(limit) {
		if c.matches(cur) {
			out = append(out, cur)
		}
		cur = cur.Add(time.Minute)
	}
	return out
}

// ---- 定期任务 CRUD 与后台 Cron 调度引擎 ----

func (s *Service) ListTasks(ctx context.Context) ([]storage.ScheduledTask, error) {
	if s.store == nil {
		return []storage.ScheduledTask{}, nil
	}
	return s.store.ListScheduledTasks(ctx)
}

func (s *Service) SaveTask(ctx context.Context, task storage.ScheduledTask) (storage.ScheduledTask, error) {
	if s.store == nil {
		return storage.ScheduledTask{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	if task.Kind != "backup" && task.Kind != "sql_script" && task.Kind != "sync_profile" {
		return storage.ScheduledTask{}, core.NewError(core.CodeBadRequest, "任务类型必须为 backup、sql_script 或 sync_profile", nil)
	}
	if _, err := parseCron(task.CronExpr); err != nil {
		return storage.ScheduledTask{}, core.NewError(core.CodeBadRequest, "Cron 表达式无效: "+err.Error(), err)
	}
	if task.Kind == "sql_script" && strings.TrimSpace(task.Payload.SQL) == "" {
		return storage.ScheduledTask{}, core.NewError(core.CodeBadRequest, "SQL 定时任务必须填写执行的 SQL 脚本", nil)
	}
	if task.Kind == "sync_profile" && strings.TrimSpace(task.Payload.SyncProfileID) == "" {
		return storage.ScheduledTask{}, core.NewError(core.CodeBadRequest, "定时增量同步任务必须选择已保存的增量迁移方案 (Sync Profile)", nil)
	}
	return s.store.SaveScheduledTask(ctx, task)
}

func (s *Service) DeleteTask(ctx context.Context, taskID string) error {
	if s.store == nil {
		return core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	return s.store.DeleteScheduledTask(ctx, taskID)
}

func (s *Service) ListTaskRuns(ctx context.Context, taskID string, limit int) ([]storage.TaskRunRecord, error) {
	if s.store == nil {
		return []storage.TaskRunRecord{}, nil
	}
	return s.store.ListTaskRuns(ctx, taskID, limit)
}

// StartScheduler 启动内置分钟级 Cron 后台调度协程（随 ctx 取消优雅退出）
func (s *Service) StartScheduler(ctx context.Context) {
	if s.store == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.tickOnce(ctx, now)
			}
		}
	}()
}

func (s *Service) tickOnce(ctx context.Context, now time.Time) {
	tasks, err := s.store.ListScheduledTasks(ctx)
	if err != nil {
		return
	}
	minSlot := now.Unix() / 60
	for _, t := range tasks {
		if !t.Enabled {
			continue
		}
		sched, err := parseCron(t.CronExpr)
		if err != nil || !sched.matches(now) {
			continue
		}
		s.mu.Lock()
		if s.lastTriggered[t.ID] == minSlot {
			s.mu.Unlock()
			continue
		}
		s.lastTriggered[t.ID] = minSlot
		s.mu.Unlock()

		taskID := t.ID
		go func() {
			if _, runErr := s.TriggerTask(context.Background(), taskID, "scheduler"); runErr != nil {
				slog.Warn("定期任务执行失败", "task_id", taskID, "error", runErr)
			}
		}()
	}
}

// TriggerTask 同步执行一次指定的定期任务（统一服务于 Web 手动触发、内置调度器与 CLI `dbstudio task-trigger`）
func (s *Service) TriggerTask(ctx context.Context, taskID, triggerBy string) (storage.TaskRunRecord, error) {
	if s.store == nil {
		return storage.TaskRunRecord{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	task, err := s.store.GetScheduledTask(ctx, taskID)
	if err != nil {
		return storage.TaskRunRecord{}, err
	}
	if triggerBy == "" {
		triggerBy = "manual"
	}

	start := time.Now()
	runRec := storage.TaskRunRecord{
		ID:          "run-" + uuid.NewString()[:10],
		TaskID:      task.ID,
		TaskName:    task.Name,
		TriggerBy:   triggerBy,
		Status:      "running",
		StartedAtMs: start.UnixMilli(),
		Message:     "任务执行中...",
	}
	_ = s.store.RecordTaskRun(ctx, runRec)

	var artifactPath string
	var msg string
	var execErr error

	switch task.Kind {
	case "backup":
		artifactPath, msg, execErr = s.executeBackupTask(ctx, *task)
	case "sql_script":
		msg, execErr = s.executeSQLTask(ctx, *task)
	case "sync_profile":
		artifactPath, msg, execErr = s.executeSyncProfileTask(ctx, *task)
	default:
		execErr = core.NewError(core.CodeBadRequest, "不支持的任务类型: "+task.Kind, nil)
	}

	finished := time.Now()
	runRec.FinishedAtMs = finished.UnixMilli()
	runRec.DurationMs = finished.Sub(start).Milliseconds()
	runRec.ArtifactPath = artifactPath
	if execErr != nil {
		runRec.Status = "failed"
		runRec.Message = execErr.Error()
	} else {
		runRec.Status = "completed"
		runRec.Message = msg
	}
	_ = s.store.RecordTaskRun(ctx, runRec)
	return runRec, execErr
}

func (s *Service) executeBackupTask(ctx context.Context, task storage.ScheduledTask) (string, string, error) {
	if s.pipeline == nil || s.jobs == nil {
		return "", "", core.NewError(core.CodeInternal, "备份管道未初始化", nil)
	}
	jobRec, err := s.pipeline.StartBackup(pipeline.BackupRequest{
		ConnID:             task.ConnID,
		Database:           task.Database,
		Schema:             task.Schema,
		Tables:             task.Payload.Tables,
		IncludeViews:       task.Payload.IncludeViews,
		IncludeRoutines:    task.Payload.IncludeRoutines,
		ConsistentSnapshot: task.Payload.ConsistentSnapshot,
	})
	if err != nil {
		return "", "", err
	}

	// 轮询等待内部备份管道结束
	for {
		cur, ok := s.jobs.Get(jobRec.ID)
		if !ok {
			return "", "", core.NewError(core.CodeInternal, "备份任务记录丢失", nil)
		}
		if cur.Status == job.StatusCompleted {
			jobRec = cur
			break
		}
		if cur.Status == job.StatusFailed || cur.Status == job.StatusCancelled {
			return "", "", core.NewError(core.CodeDBServer, firstNonEmpty(cur.ErrorMessage, "备份任务失败"), nil)
		}
		select {
		case <-ctx.Done():
			s.jobs.Cancel(jobRec.ID)
			return "", "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}

	artPath, artName, ok := s.jobs.ArtifactInfo(jobRec.ID)
	if !ok {
		return "", "", core.NewError(core.CodeInternal, "未生成 .dbbak 备份产物", nil)
	}

	outDir := strings.TrimSpace(task.Payload.OutputDir)
	if outDir == "" {
		base := s.dataDir
		if base == "" {
			base = storage.DefaultDataDir()
		}
		outDir = filepath.Join(base, "scheduled-backups", task.ID)
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return "", "", core.NewError(core.CodeInternal, "创建备份归档目录失败", err)
	}

	dstPath := filepath.Join(outDir, artName)
	if err := copyFile(artPath, dstPath); err != nil {
		return "", "", core.NewError(core.CodeInternal, "保存备份归档文件失败", err)
	}

	// 执行保留策略滚动清理
	removed := pruneOldBackups(outDir, task.RetentionCount)
	msg := fmt.Sprintf("备份完成：%d 张表 / %d 行 → %s", jobRec.TablesDone, jobRec.RowsDone, dstPath)
	if removed > 0 {
		msg += fmt.Sprintf("（按保留策略已自动清理 %d 份过期备份）", removed)
	}
	return dstPath, msg, nil
}

func (s *Service) executeSQLTask(ctx context.Context, task storage.ScheduledTask) (string, error) {
	sess, closeSess, err := s.openEphemeral(ctx, task.ConnID, task.Database)
	if err != nil {
		return "", err
	}
	defer closeSess()

	stmts := query.SplitSQL(sess.Dialect, task.Payload.SQL)
	if len(stmts) == 0 {
		return "无可执行 SQL 语句", nil
	}

	var totalAffected int64
	var execCount int
	err = s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, st := range stmts {
			res, e := conn.ExecPlain(ctx, st.SQL)
			if e != nil {
				return e
			}
			totalAffected += res.AffectedRows
			execCount++
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("成功执行 %d 条 SQL 语句（共影响 %d 行）", execCount, totalAffected), nil
}

func (s *Service) executeSyncProfileTask(ctx context.Context, task storage.ScheduledTask) (string, string, error) {
	if s.compare == nil {
		return "", "", core.NewError(core.CodeInternal, "数据同步引擎未注入定期任务服务", nil)
	}
	prof, err := s.store.GetSyncProfile(ctx, task.Payload.SyncProfileID)
	if err != nil {
		return "", "", err
	}
	syncStart := time.Now()
	syncReq, _, err := compare.ParseSyncProfileConfigWithWatermark(
		prof.ConfigJSON, task.Payload.Tables, task.Payload.SyncSinceExpr, prof.LastSyncAtMs, syncStart,
	)
	if err != nil {
		return "", "", err
	}
	syncReq.ProfileID = prof.ID
	if task.Payload.SyncDryRun {
		rep, cErr := s.compare.CompareData(ctx, compare.DataCompareRequest{
			Source:      syncReq.Source,
			Target:      syncReq.Target,
			Tables:      syncReq.Tables,
			MaxDiffRows: 50,
			Options:     syncReq.Options,
			TableRules:  syncReq.TableRules,
			Transforms:  syncReq.Transforms,
		})
		if cErr != nil {
			return "", "", cErr
		}
		return "", fmt.Sprintf("试跑比对完成 [%s]：%d 张表，+%d 新增 / ~%d 变更 / %d 目标独有（Dry-Run 未写入）",
			prof.Name, len(rep.Tables), rep.TotalInsert, rep.TotalUpdate, rep.TotalDelete), nil
	}

	jobRec, err := s.compare.RunDataSyncBlocking(ctx, syncReq)
	if err != nil {
		return "", "", err
	}
	// 若同步全部成功无失败行，确保回写方案高水位线（兼容未向 compare.Service 注入 store 的测试实例）
	if jobRec.AuditSummary == nil || jobRec.AuditSummary.TotalFailed == 0 {
		_ = s.store.UpdateSyncProfileWatermark(ctx, prof.ID, syncStart.UnixMilli())
	}
	artPath := ""
	if p, _, ok := s.jobs.ArtifactInfo(jobRec.ID); ok {
		artPath = p
	}
	if jobRec.AuditSummary != nil {
		a := jobRec.AuditSummary
		return artPath, fmt.Sprintf("增量同步完成 [%s]：+%d 新增 / ~%d 变更 / -%d 删除 / %d 保留 / %d 失败",
			prof.Name, a.TotalInserted, a.TotalUpdated, a.TotalDeleted, a.TotalRetained, a.TotalFailed), nil
	}
	return artPath, fmt.Sprintf("增量同步完成 [%s]（任务 %s）", prof.Name, jobRec.ID), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	_, err = io.Copy(out, in)
	return err
}

func pruneOldBackups(dir string, keep int) int {
	if keep <= 0 {
		return 0
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	type fItem struct {
		path string
		mod  time.Time
	}
	var backups []fItem
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".dbbak") {
			continue
		}
		info, iErr := e.Info()
		if iErr != nil {
			continue
		}
		backups = append(backups, fItem{path: filepath.Join(dir, e.Name()), mod: info.ModTime()})
	}
	if len(backups) <= keep {
		return 0
	}
	// 最新排前，保留前 keep 个，删除尾部旧文件
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].mod.After(backups[j].mod)
	})
	removed := 0
	for _, old := range backups[keep:] {
		if os.Remove(old.path) == nil {
			removed++
		}
	}
	return removed
}
