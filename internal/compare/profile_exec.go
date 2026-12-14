package compare

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
)

// SyncProfileConfig 描述持久化在 SyncProfileRecord.ConfigJSON 中的结构化迁移方案配置
// 100% 兼容前端 CompareWorkspace.tsx 序列化的 JSON 结构与人工编写的 JSON 文件
type SyncProfileConfig struct {
	Name             string                         `json:"name,omitempty"`
	Source           EndpointRef                    `json:"source"`
	Target           EndpointRef                    `json:"target"`
	Tables           []string                       `json:"tables,omitempty"`
	TablesFilter     string                         `json:"tables_filter,omitempty"`
	Options          CompareOptions                 `json:"options,omitempty"`
	TableRules       []TableSyncRule                `json:"table_rules,omitempty"`
	Transforms       []pipeline.ColumnTransformRule `json:"transforms,omitempty"`
	IncludeInsert    *bool                          `json:"include_insert,omitempty"`
	IncludeUpdate    *bool                          `json:"include_update,omitempty"`
	IncludeDelete    *bool                          `json:"include_delete,omitempty"`
	SkipErrors       bool                           `json:"skip_errors,omitempty"`
	BackupBeforeSync bool                           `json:"backup_before_sync,omitempty"`
	DisableFKChecks  bool                           `json:"disable_fk_checks,omitempty"`
	PostSQL          string                         `json:"post_sql,omitempty"`
}

// ParseSyncProfileConfig 将方案 JSON 反序列化为 DataSyncRequest（支持临时表覆写与 {{since}} 动态时间窗口替换）
func ParseSyncProfileConfig(rawJSON string, tablesOverride []string, sinceExpr string, now time.Time) (DataSyncRequest, string, error) {
	return ParseSyncProfileConfigWithWatermark(rawJSON, tablesOverride, sinceExpr, 0, now)
}

// ParseSyncProfileConfigWithWatermark 将方案 JSON 反序列化为 DataSyncRequest，同时支持 {{since}} 与高水位线 {{last_sync_at}} 替换
func ParseSyncProfileConfigWithWatermark(rawJSON string, tablesOverride []string, sinceExpr string, lastSyncAtMs int64, now time.Time) (DataSyncRequest, string, error) {
	var cfg SyncProfileConfig
	if err := json.Unmarshal([]byte(rawJSON), &cfg); err != nil {
		return DataSyncRequest{}, "", core.NewError(core.CodeBadRequest, "解析增量迁移方案 JSON 失败", err)
	}

	tables := cfg.Tables
	if len(tables) == 0 && strings.TrimSpace(cfg.TablesFilter) != "" {
		for _, part := range strings.Split(cfg.TablesFilter, ",") {
			if t := strings.TrimSpace(part); t != "" {
				tables = append(tables, t)
			}
		}
	}
	if len(tablesOverride) > 0 {
		clean := make([]string, 0, len(tablesOverride))
		for _, t := range tablesOverride {
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				clean = append(clean, trimmed)
			}
		}
		if len(clean) > 0 {
			tables = clean
		}
	}

	rules, err := ResolveProfilePlaceholders(cfg.TableRules, sinceExpr, lastSyncAtMs, now)
	if err != nil {
		return DataSyncRequest{}, "", err
	}

	incIns := true
	if cfg.IncludeInsert != nil {
		incIns = *cfg.IncludeInsert
	}
	incUpd := true
	if cfg.IncludeUpdate != nil {
		incUpd = *cfg.IncludeUpdate
	}
	incDel := false
	if cfg.IncludeDelete != nil {
		incDel = *cfg.IncludeDelete
	}

	req := DataSyncRequest{
		Source:           cfg.Source,
		Target:           cfg.Target,
		Tables:           tables,
		IncludeInsert:    incIns,
		IncludeUpdate:    incUpd,
		IncludeDelete:    incDel,
		SkipErrors:       cfg.SkipErrors,
		Options:          cfg.Options,
		TableRules:       rules,
		Transforms:       cfg.Transforms,
		DisableFKChecks:  cfg.DisableFKChecks,
		BackupBeforeSync: cfg.BackupBeforeSync,
		PostSQL:          cfg.PostSQL,
		SinceExpr:        sinceExpr,
		LastSyncAtMs:     lastSyncAtMs,
	}
	return req, cfg.Name, nil
}

// ResolveProfilePlaceholders 统一替换逐表 WHERE 中的 {{since}} 与 {{last_sync_at}} 动态时间占位符
func ResolveProfilePlaceholders(rules []TableSyncRule, sinceExpr string, lastSyncAtMs int64, now time.Time) ([]TableSyncRule, error) {
	if len(rules) == 0 {
		return rules, nil
	}
	resolvedSince := ResolveSinceExpression(sinceExpr, now)
	resolvedWM := ""
	if lastSyncAtMs > 0 {
		resolvedWM = time.UnixMilli(lastSyncAtMs).Format("2006-01-02 15:04:05")
	} else if resolvedSince != "" {
		// 首次运行尚未记录高水位线时，优雅回退至 sinceExpr（如 -24h），保证无缝冷启动
		resolvedWM = resolvedSince
	}

	out := make([]TableSyncRule, len(rules))
	for i, r := range rules {
		if strings.Contains(r.SourceWhere, "{{last_sync_at}}") || strings.Contains(r.TargetWhere, "{{last_sync_at}}") {
			if resolvedWM == "" {
				return nil, core.NewError(
					core.CodeBadRequest,
					fmt.Sprintf("表 %s 的 WHERE 条件使用了 {{last_sync_at}}，但当前方案尚未记录上次同步时间；请先完成一次全量/窗口同步，或手动设置方案高水位线 / 传入 --since 兜底值", r.Table),
					nil,
				)
			}
			r.SourceWhere = strings.ReplaceAll(r.SourceWhere, "{{last_sync_at}}", resolvedWM)
			r.TargetWhere = strings.ReplaceAll(r.TargetWhere, "{{last_sync_at}}", resolvedWM)
		}
		if resolvedSince != "" {
			r.SourceWhere = strings.ReplaceAll(r.SourceWhere, "{{since}}", resolvedSince)
			r.TargetWhere = strings.ReplaceAll(r.TargetWhere, "{{since}}", resolvedSince)
		}
		out[i] = r
	}
	return out, nil
}

// resolveRequestPlaceholders 在数据比对/同步/导出接口执行前自动解析请求中的 {{since}} 与 {{last_sync_at}}（自动按 ProfileID 查本地仓库水位线）
func (s *Service) resolveRequestPlaceholders(
	ctx context.Context,
	rules []TableSyncRule,
	profileID, sinceExpr string,
	lastSyncAtMs int64,
) ([]TableSyncRule, error) {
	if len(rules) == 0 {
		return rules, nil
	}
	needLookup := false
	for _, r := range rules {
		if strings.Contains(r.SourceWhere, "{{last_sync_at}}") || strings.Contains(r.TargetWhere, "{{last_sync_at}}") {
			needLookup = true
			break
		}
	}
	if needLookup && lastSyncAtMs <= 0 && strings.TrimSpace(profileID) != "" && s.store != nil {
		if prof, err := s.store.GetSyncProfile(ctx, profileID); err == nil {
			lastSyncAtMs = prof.LastSyncAtMs
		}
	}
	return ResolveProfilePlaceholders(rules, sinceExpr, lastSyncAtMs, time.Now())
}

// ResolveSinceExpression 将相对时间窗口（如 "-24h" / "-7d" / "-30m"）换算为标准本地时间戳，非相对格式原样返回
func ResolveSinceExpression(expr string, now time.Time) string {
	s := strings.TrimSpace(expr)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "-") {
		body := strings.TrimSpace(s[1:])
		// 兼容 "-7d"（Go time.ParseDuration 原生不支持 d 单位）
		if strings.HasSuffix(strings.ToLower(body), "d") {
			if days, err := strconv.Atoi(body[:len(body)-1]); err == nil && days >= 0 {
				return now.Add(-time.Duration(days) * 24 * time.Hour).Format("2006-01-02 15:04:05")
			}
		}
		if dur, err := time.ParseDuration(body); err == nil && dur >= 0 {
			return now.Add(-dur).Format("2006-01-02 15:04:05")
		}
	}
	return s
}

// RunDataSyncBlocking 同步阻塞执行后台数据同步任务并等待结束（供 CLI `dbstudio sync` 与定期任务调度器复用）
func (s *Service) RunDataSyncBlocking(ctx context.Context, req DataSyncRequest) (job.Record, error) {
	rec, err := s.StartDataSyncJob(req)
	if err != nil {
		return job.Record{}, err
	}
	for {
		cur, ok := s.jobs.Get(rec.ID)
		if !ok {
			return job.Record{}, core.NewError(core.CodeInternal, "数据同步任务记录丢失", nil)
		}
		if cur.Status == job.StatusCompleted {
			return cur, nil
		}
		if cur.Status == job.StatusFailed || cur.Status == job.StatusCancelled {
			msg := cur.ErrorMessage
			if msg == "" {
				msg = "数据同步任务失败"
			}
			return cur, core.NewError(core.CodeDBServer, msg, nil)
		}
		select {
		case <-ctx.Done():
			s.jobs.Cancel(rec.ID)
			return cur, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// FormatCompareReportMarkdown 将只读比对报告渲染为可归档的 Markdown 摘要
func FormatCompareReportMarkdown(title string, rep *DataCompareReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s (Dry-Run 只读比对报告)\n\n", title)
	fmt.Fprintf(&sb, "- **方向**：`%s` → `%s`\n", rep.SourceDialect, rep.TargetDialect)
	fmt.Fprintf(&sb, "- **汇总**：`+%d` 新增 / `~%d` 变更 / `%d` 目标独有(默认保留) / 耗时 `%dms`\n\n",
		rep.TotalInsert, rep.TotalUpdate, rep.TotalDelete, rep.DurationMs)
	sb.WriteString("| 表名 | 策略 | 源行数 | 目行数 | 一致 | 新增 | 变更 | 目标独有 | 说明 |\n")
	sb.WriteString("|---|---|---:|---:|---:|---:|---:|---:|---|\n")
	for _, t := range rep.Tables {
		mode := t.SyncMode
		if mode == "" {
			mode = "default"
		}
		fmt.Fprintf(&sb, "| `%s` | %s | %d | %d | %d | %d | %d | %d | %s |\n",
			t.Table, mode, t.SourceRows, t.TargetRows, t.IdenticalRows, t.InsertCount, t.UpdateCount, t.DeleteCount, t.SkippedReason)
	}
	return sb.String()
}

// FormatSyncAuditMarkdown 将同步执行完成后的结构化审计摘要渲染为 Markdown 归档报告
func FormatSyncAuditMarkdown(title string, rec job.Record) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s (同步审计报告)\n\n", title)
	fmt.Fprintf(&sb, "- **任务 ID**：`%s` · **状态**：`%s`\n", rec.ID, rec.Status)
	if rec.AuditSummary != nil {
		a := rec.AuditSummary
		fmt.Fprintf(&sb, "- **方向**：`%s` → `%s` · **总耗时**：`%dms`\n", a.SourceDialect, a.TargetDialect, a.DurationMs)
		fmt.Fprintf(&sb, "- **执行汇总**：新增 `%d` / 更新 `%d` / 删除 `%d` / 目标保留 `%d` / 失败 `%d`\n",
			a.TotalInserted, a.TotalUpdated, a.TotalDeleted, a.TotalRetained, a.TotalFailed)
		if a.BackupArtifact != "" {
			fmt.Fprintf(&sb, "- **前置备份快照**：`%s`\n", a.BackupArtifact)
		}
		sb.WriteString("\n| 表名 | 策略 | 状态 | 新增 | 更新 | 删除 | 目标保留 | 失败 | 耗时(ms) | 备注 |\n")
		sb.WriteString("|---|---|---|---:|---:|---:|---:|---:|---:|---|\n")
		for _, t := range a.Tables {
			fmt.Fprintf(&sb, "| `%s` | %s | %s | %d | %d | %d | %d | %d | %d | %s |\n",
				t.Table, t.SyncMode, t.Status, t.InsertCount, t.UpdateCount, t.DeleteCount, t.TargetRetained, t.FailedCount, t.DurationMs, t.Message)
		}
		if len(a.PostSQL) > 0 {
			sb.WriteString("\n## 后置 SQL 执行结果\n\n")
			for i, p := range a.PostSQL {
				fmt.Fprintf(&sb, "%d. `%s` — %s (%dms) %s\n", i+1, p.Status, p.SQL, p.DurationMs, p.Error)
			}
		}
	}
	return sb.String()
}
