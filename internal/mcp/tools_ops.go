package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/auth"
	"github.com/herubber/dbstudio/internal/compare"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	maxActiveHeavyOpsJobs = 3
	defaultOpsWaitSeconds = 10
	maxOpsWaitSeconds     = 30
	maxUndoPreviewSQL     = 15
)

var (
	logPhonePattern = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	logEmailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	logIDCardPat    = regexp.MustCompile(`\b\d{6}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`)
)

// listOpsToolsWithCaps 按细粒度原子 Scope（ops:backup / ops:sync / schema:migrate）与可见连接能力双重精准裁剪运维工具
func (s *Server) listOpsToolsWithCaps(caps effectiveCapabilities) []Tool {
	endpointSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"conn_id":  map[string]any{"type": "string", "description": "已保存数据库连接 ID"},
			"database": map[string]any{"type": "string", "description": "可选数据库名"},
			"schema":   map[string]any{"type": "string", "description": "可选模式名"},
		},
		"required": []string{"conn_id"},
	}

	tools := make([]Tool, 0, 6)
	showBackup := caps.OpsBackup && caps.HasUnmaskedReadableConn
	showSync := caps.OpsSync && caps.HasWritableConn
	showCompareSync := (caps.OpsSync || caps.SchemaMigrate) && caps.HasWritableConn

	if showBackup {
		tools = append(tools,
			Tool{
				Name:        "backup_database",
				Description: "【受管逻辑备份 · ops:backup · 源库只读】对指定连接/库/表创建一致性 .dbbak 强语义逻辑备份（支持纯只读从库巡检备份，无需业务库写权限），原子持久化至服务端受管备份仓（<dataDir>/backups）并返回 backup_id（源连接开启 mask_sensitive=true 时自动拒绝防明文绕过脱敏；自带磁盘安全水位实时熔断与 wait_seconds 智能短等待）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":             map[string]any{"type": "string", "description": "源数据库连接 ID"},
						"database":            map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":              map[string]any{"type": "string", "description": "可选模式名"},
						"tables":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仅备份指定表清单（留空备份整个库/模式）"},
						"include_views":       map[string]any{"type": "boolean", "description": "可选：是否包含视图源码（默认 false）"},
						"include_routines":    map[string]any{"type": "boolean", "description": "可选：是否包含存储过程/函数/触发器源码（默认 false）"},
						"consistent_snapshot": map[string]any{"type": "boolean", "description": "可选：是否开启一致性读快照（默认 true）"},
						"compression":         map[string]any{"type": "string", "enum": []string{"zstd", "zstd_best", "gzip", "none"}, "description": "可选压缩档位（默认 zstd）"},
						"wait_seconds":        map[string]any{"type": "integer", "description": "可选：智能短等待秒数（默认 10，范围 0~30；超时不中断后台任务并返回 job_id）"},
					},
					"required": []string{"conn_id"},
				},
			},
			Tool{
				Name:        "manage_backups",
				Description: "【受管备份管理 · ops:backup · list/inspect/delete】列出、预检（表清单/行数/方言/大小）或删除服务端持久化受管 .dbbak 备份（严格按发起主体与源连接实时权限隔离，源连接为 denied 或开启 mask_sensitive 时自动隐藏/拒绝）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"action":    map[string]any{"type": "string", "enum": []string{"list", "inspect", "delete"}, "description": "操作类型：list | inspect | delete"},
						"backup_id": map[string]any{"type": "string", "description": "受管备份 ID（inspect / delete 必填，格式 bak-...）"},
						"conn_id":   map[string]any{"type": "string", "description": "可选（list 过滤）：按源连接 ID 筛选"},
						"limit":     map[string]any{"type": "integer", "description": "可选（list 上限，默认 50，最大 200）"},
					},
					"required": []string{"action"},
				},
			},
		)
	}

	if showSync {
		tools = append(tools,
			Tool{
				Name:        "restore_database",
				Description: "【受管备份恢复 · ops:sync · 目标库写操作】从受管 backup_id 执行同构或跨方言逻辑恢复（自动外键拓扑排序与循环外键延后补建；支持 dry_run=true 先预览目标 DDL；drop_if_exists 默认 false 且开启须令牌允许并传 allow_destructive=true；目标 env_tag=prod 时须传 confirm_prod_write=true；支持 wait_seconds 智能短等待）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"backup_id":          map[string]any{"type": "string", "description": "受管备份 ID（来自 backup_database / manage_backups / apply_compare_sync 的 pre_backup_id）"},
						"target_conn_id":     map[string]any{"type": "string", "description": "目标写入连接 ID（须授权 read_write 且未启用连接级 read_only 硬锁）"},
						"target_database":    map[string]any{"type": "string", "description": "可选目标数据库名"},
						"target_schema":      map[string]any{"type": "string", "description": "可选目标模式名"},
						"tables":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仅恢复指定子表集合"},
						"drop_if_exists":     map[string]any{"type": "boolean", "description": "恢复前按外键逆序 DROP 目标旧表（默认 false；开启须同时传 allow_destructive=true）"},
						"skip_errors":        map[string]any{"type": "boolean", "description": "可选：单条错误跳过继续（默认 false）"},
						"allow_destructive":  map[string]any{"type": "boolean", "description": "显式确认执行破坏性删表动作（配合 drop_if_exists=true）"},
						"confirm_prod_write": map[string]any{"type": "boolean", "description": "目标连接标记 env_tag=prod 时的强制二次确认开关（防源/目填反）"},
						"dry_run":            map[string]any{"type": "boolean", "description": "可选：true 时仅预览目标方言建表 DDL 与恢复行数计划，不写入目标库"},
						"wait_seconds":       map[string]any{"type": "integer", "description": "可选：智能短等待秒数（默认 10，范围 0~30）"},
					},
					"required": []string{"backup_id", "target_conn_id"},
				},
			},
			Tool{
				Name:        "transfer_data",
				Description: "【跨库/同库流式传输与表克隆 · ops:sync】在独立物理连接间流式迁移整库、多表或单表改名克隆（支持仅结构 include_data=false 或含数据 insert/skip/upsert；源开启 mask_sensitive=true 时仅放行纯结构迁移防明文两跳洗白；drop_if_exists 须令牌允许并传 allow_destructive=true；目标 prod 须 confirm_prod_write=true；支持 wait_seconds 短等待）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"source_conn_id":      map[string]any{"type": "string", "description": "源连接 ID"},
						"source_database":     map[string]any{"type": "string", "description": "可选源数据库名"},
						"source_schema":       map[string]any{"type": "string", "description": "可选源模式名"},
						"target_conn_id":      map[string]any{"type": "string", "description": "目标写入连接 ID"},
						"target_database":     map[string]any{"type": "string", "description": "可选目标数据库名"},
						"target_schema":       map[string]any{"type": "string", "description": "可选目标模式名"},
						"tables":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选源表清单（留空迁移整个模式；配合 target_table 改名时须仅含 1 张表）"},
						"target_table":        map[string]any{"type": "string", "description": "可选：单表克隆并改名时的目标表名（tables 须仅包含 1 张源表）"},
						"include_data":        map[string]any{"type": "boolean", "description": "是否同时传输表数据（默认 true；false 仅迁移表结构）"},
						"conflict_mode":       map[string]any{"type": "string", "enum": []string{"insert", "skip", "upsert"}, "description": "冲突写入策略（默认 insert）"},
						"conflict_keys":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：skip/upsert 冲突键列名（留空自动取主键）"},
						"drop_if_exists":      map[string]any{"type": "boolean", "description": "传输前 DROP 目标旧表（默认 false；开启须同时传 allow_destructive=true）"},
						"skip_errors":         map[string]any{"type": "boolean", "description": "可选：跳过单条错误继续（默认 false）"},
						"allow_destructive":   map[string]any{"type": "boolean", "description": "显式确认破坏性删表动作"},
						"confirm_prod_write":  map[string]any{"type": "boolean", "description": "目标 env_tag=prod 时的强制二次确认开关"},
						"consistent_snapshot": map[string]any{"type": "boolean", "description": "可选：源库读一致性快照（默认 false）"},
						"wait_seconds":        map[string]any{"type": "integer", "description": "可选：智能短等待秒数（默认 10，范围 0~30）"},
					},
					"required": []string{"source_conn_id", "target_conn_id"},
				},
			},
		)
	}

	if showCompareSync {
		kinds := []string{"schema", "data"}
		if !showSync {
			kinds = []string{"schema"}
		}
		tools = append(tools, Tool{
			Name:        "apply_compare_sync",
			Description: "【双端比对差异应用同步 · schema:migrate / ops:sync】与 compare_endpoints 镜像对应：内部实时运行权威 Diff 并正向生成同步 DDL/流式 DML（绝不接受手拼 SQL）。schema 模式默认自动跳过所有 destructive(DROP) 项；data 模式默认仅 INSERT+UPDATE、自动前置受管备份（pre_backup_id）、带大表无 WHERE 熔断，完成后返回审计摘要与前 15 条 LIFO 回滚 SQL 预览。支持 dry_run=true 先预览。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":               map[string]any{"type": "string", "enum": kinds, "description": "同步类型：schema（结构同步）或 data（数据流式同步）"},
					"source":             endpointSchema,
					"target":             endpointSchema,
					"tables":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选表名过滤清单"},
					"object_ids":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选（kind=schema）：仅同步指定差异对象 ID（如 table:sys_user / view:v_active）"},
					"include_views":      map[string]any{"type": "boolean", "description": "可选（kind=schema）：是否包含视图"},
					"include_routines":   map[string]any{"type": "boolean", "description": "可选（kind=schema）：是否包含函数/存储过程/触发器"},
					"table_rules":        map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "可选（kind=data）：逐表过滤/忽略列/匹配键规则（同 compare_endpoints）"},
					"include_insert":     map[string]any{"type": "boolean", "description": "可选（kind=data）：是否同步新增行（默认 true）"},
					"include_update":     map[string]any{"type": "boolean", "description": "可选（kind=data）：是否同步变更行（默认 true）"},
					"include_delete":     map[string]any{"type": "boolean", "description": "可选（kind=data）：是否同步删除目标多余行（默认 false；开启须令牌允许并传 allow_destructive=true）"},
					"backup_before_sync": map[string]any{"type": "boolean", "description": "可选（kind=data）：同步前自动为目标涉及表创建受管 .dbbak 备份（默认 true）"},
					"stop_on_error":      map[string]any{"type": "boolean", "description": "可选（kind=schema）：遇错即停（默认 true）"},
					"allow_destructive":  map[string]any{"type": "boolean", "description": "显式放行 destructive(DROP) DDL 或 data 删除动作（默认 false）"},
					"confirm_prod_write": map[string]any{"type": "boolean", "description": "目标 env_tag=prod 时的强制二次确认开关"},
					"dry_run":            map[string]any{"type": "boolean", "description": "可选：true 时仅预览待执行 DDL/DML 计划，不修改目标库"},
					"wait_seconds":       map[string]any{"type": "integer", "description": "可选（kind=data）：智能短等待秒数（默认 10，范围 0~30）"},
				},
				"required": []string{"kind", "source", "target"},
			},
		})
	}

	if showBackup || showSync {
		tools = append(tools, Tool{
			Name:        "manage_jobs",
			Description: "【后台长任务管控 · ops:backup / ops:sync · list/get/cancel/delete】查询、跟踪进度、取消或清理备份/恢复/传输/数据同步等后台任务（严格按发起主体与关联源/目连接权限双重隔离；list 自动剥离长日志防截断；注意：本地 stdio 进程内任务随管道关闭自动结束，跨会话长任务建议使用 HTTP /mcp 或 --remote）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":    map[string]any{"type": "string", "enum": []string{"list", "get", "cancel", "delete"}, "description": "操作类型：list | get | cancel | delete"},
					"job_id":    map[string]any{"type": "string", "description": "任务 ID（get / cancel / delete 必填）"},
					"status":    map[string]any{"type": "string", "enum": []string{"", "pending", "running", "completed", "failed", "cancelled"}, "description": "可选（list 过滤）：按状态筛选"},
					"limit":     map[string]any{"type": "integer", "description": "可选（list 上限，默认 30，最大 100）"},
					"tail_logs": map[string]any{"type": "integer", "description": "可选（get 返回尾部日志行数，默认 30，最大 100）"},
				},
				"required": []string{"action"},
			},
		})
	}

	return tools
}

// ---- 统一安全闸门与辅助函数 ----

func (s *Server) checkHeavyJobConcurrency() error {
	if s.jobs == nil {
		return core.NewError(core.CodeInternal, "后台任务中心未初始化", nil)
	}
	if active := s.jobs.ActiveHeavyCount(); active >= maxActiveHeavyOpsJobs {
		e := core.NewError(core.CodeBadRequest, fmt.Sprintf("当前已有 %d 个运行中的重型数据搬运/备份任务（上限 %d），请稍候或先通过 manage_jobs 查询/取消", active, maxActiveHeavyOpsJobs), nil)
		e.Hint = "调用 manage_jobs(action=\"list\", status=\"running\") 查看活跃任务进度"
		return e
	}
	return nil
}

// checkOpsSourceAccess 校验备份/传输/比对同步源端连接权限与「源端脱敏防两跳洗白」硬红线
func (s *Server) checkOpsSourceAccess(ctx context.Context, connID string, exportsData bool) (core.ConnectionProfile, error) {
	prof, mask, err := s.checkConnAccess(ctx, connID, false)
	if err != nil {
		return core.ConnectionProfile{}, err
	}
	if exportsData && mask {
		e := core.NewError(core.CodeForbidden, fmt.Sprintf(
			"源连接 %q (%s) 已启用敏感数据脱敏 (mask_sensitive=true)，禁止作为明文备份、含数据跨库传输或数据同步源（防止经由非脱敏库两跳绕过脱敏保护）",
			prof.Name, connID,
		), nil)
		e.Hint = "若仅需迁移表结构，请将 include_data 设为 false 或使用 apply_compare_sync(kind=\"schema\")；若确需备份/搬运真实数据，请由管理员为该连接签发关闭脱敏的专用迁移令牌"
		return core.ConnectionProfile{}, e
	}
	return prof, nil
}

// checkOpsTargetWriteAccess 校验目标库写权限（含连接只读硬锁、分级令牌 read_write）与 prod 生产环境防源/目填反二次确认
func (s *Server) checkOpsTargetWriteAccess(
	ctx context.Context,
	connID string,
	confirmProd bool,
	actionLabel string,
	sourceSummary string,
) (core.ConnectionProfile, bool, error) {
	prof, mask, err := s.checkConnAccess(ctx, connID, true)
	if err != nil {
		return core.ConnectionProfile{}, false, err
	}
	if strings.EqualFold(strings.TrimSpace(prof.EnvTag), "prod") && !confirmProd {
		e := core.NewError(core.CodeForbidden, fmt.Sprintf(
			"目标连接 %q (%s) 标记为生产环境 (env_tag=prod)，%s 已被安全护栏拦截，防止源/目方向填反误写生产库",
			prof.Name, connID, actionLabel,
		), nil)
		e.Hint = fmt.Sprintf("请向用户核对方向（源端: %s → 生产目标库: %s [%s]），确认无误后显式传 confirm_prod_write=true 重试", sourceSummary, prof.Name, connID)
		return core.ConnectionProfile{}, false, e
	}
	return prof, mask, nil
}

func (s *Server) currentSubmitMeta(ctx context.Context) job.SubmitMeta {
	access := s.accessContext(ctx)
	return job.SubmitMeta{
		OwnerUserID:   access.UserID,
		OwnerUsername: access.Username,
	}
}

func (s *Server) isPolicyScopedContext(ctx context.Context) bool {
	p, ok := auth.PrincipalFromContext(ctx)
	return ok && p.TokenPolicy != nil
}

// canAccessManagedBackup 校验主体是否有权列出/预检/恢复/删除指定受管备份：
// 1. 账号维：多账号或策略令牌下仅限本人创建的备份（策略令牌即使由 Admin 签发亦受降权沙盒约束）；
// 2. 连接维 + 脱敏维：实时校验 bak.SourceConnID 未被 denied 且未开启 mask_sensitive（防止借历史明文备份洗白）。
func (s *Server) canAccessManagedBackup(ctx context.Context, bak storage.ManagedBackupRecord) (bool, string) {
	access := s.accessContext(ctx)
	policyScoped := s.isPolicyScopedContext(ctx)
	if policyScoped {
		if bak.OwnerUserID != access.UserID {
			return false, "无权访问他人或非当前主体归属的受管备份"
		}
	} else if !access.IncludeAll && !access.IsAdmin {
		if bak.OwnerUserID != access.UserID {
			return false, "无权访问他人创建的受管备份"
		}
	}
	if strings.TrimSpace(bak.SourceConnID) != "" {
		_, mask, err := s.checkConnAccess(ctx, bak.SourceConnID, false)
		if err != nil {
			return false, fmt.Sprintf("备份源连接 %s 当前不可访问或已被令牌策略禁止", bak.SourceConnID)
		}
		if mask {
			return false, fmt.Sprintf("备份源连接 %s 已启用敏感数据脱敏 (mask_sensitive=true)，禁止读取或恢复其明文备份（防跨库脱敏旁路）", bak.SourceConnID)
		}
	}
	return true, ""
}

// canAccessJobRecord 校验主体对后台任务的访问权（OwnerUserID × 关联源/目连接），并返回是否需脱敏日志字面量
func (s *Server) canAccessJobRecord(ctx context.Context, rec job.Record) (allowed bool, maskLogs bool) {
	access := s.accessContext(ctx)
	policyScoped := s.isPolicyScopedContext(ctx)
	if policyScoped {
		// 即使由管理员签发，携带 TokenPolicy 即进入严格降权沙盒：绝不穿透查看他人或无主任务
		if rec.OwnerUserID == "" || rec.OwnerUserID != access.UserID {
			return false, false
		}
	} else if !access.IncludeAll && !access.IsAdmin {
		if rec.OwnerUserID != access.UserID {
			return false, false
		}
	}

	for _, cid := range []string{rec.SourceConnID, rec.TargetConnID} {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		_, mask, err := s.checkConnAccess(ctx, cid, false)
		if err != nil {
			return false, false
		}
		if mask {
			maskLogs = true
		}
	}
	return true, maskLogs
}

func sanitizeJobTextForMask(s string) string {
	if s == "" {
		return s
	}
	out := logIDCardPat.ReplaceAllString(s, "[MASKED_ID]")
	out = logPhonePattern.ReplaceAllString(out, "[MASKED_PHONE]")
	out = logEmailPattern.ReplaceAllString(out, "[MASKED_EMAIL]")
	return out
}

func clampOpsWaitSeconds(args map[string]any) int {
	sec := argInt(args, "wait_seconds", defaultOpsWaitSeconds)
	if sec < 0 {
		return 0
	}
	if sec > maxOpsWaitSeconds {
		return maxOpsWaitSeconds
	}
	return sec
}

// waitJobBounded 在 [0, 30] 秒内智能短等待任务终态；超时绝不取消后台任务，平滑返回最新进度与轮询指引
func (s *Server) waitJobBounded(ctx context.Context, jobID string, waitSec int) (job.Record, bool) {
	if s.jobs == nil {
		return job.Record{ID: jobID}, false
	}
	return s.jobs.Wait(ctx, jobID, time.Duration(waitSec)*time.Second)
}

func buildOpsJobPayload(rec job.Record, completed bool, maskLogs bool) map[string]any {
	errMsg := rec.ErrorMessage
	if maskLogs {
		errMsg = sanitizeJobTextForMask(errMsg)
	}
	warnings := rec.Warnings
	if len(warnings) > 30 {
		warnings = warnings[:30]
	}
	if maskLogs && len(warnings) > 0 {
		cleaned := make([]string, len(warnings))
		for i, w := range warnings {
			cleaned[i] = sanitizeJobTextForMask(w)
		}
		warnings = cleaned
	}

	out := map[string]any{
		"completed":     completed,
		"job_id":        rec.ID,
		"kind":          rec.Kind,
		"title":         rec.Title,
		"status":        rec.Status,
		"progress_pct":  rec.ProgressPct,
		"rows_done":     rec.RowsDone,
		"rows_total":    rec.RowsTotal,
		"tables_done":   rec.TablesDone,
		"tables_total":  rec.TablesTotal,
		"current_stage": rec.CurrentStage,
	}
	if rec.SourceConnID != "" {
		out["source_conn_id"] = rec.SourceConnID
	}
	if rec.TargetConnID != "" {
		out["target_conn_id"] = rec.TargetConnID
	}
	if rec.BackupID != "" {
		out["backup_id"] = rec.BackupID
	}
	if errMsg != "" {
		out["error_message"] = errMsg
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	if rec.AuditSummary != nil {
		out["audit_summary"] = rec.AuditSummary
	}
	if !completed {
		out["poll_hint"] = fmt.Sprintf("后台任务仍在执行中（未中断）。请稍后调用 manage_jobs(action=\"get\", job_id=%q) 查询最新进度，或传 action=\"cancel\" 主动中止。", rec.ID)
	}
	return out
}

// ---- 工具 1：backup_database ----

func (s *Server) handleBackupDatabase(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "backup_database", storage.ScopeOpsBackup); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.pipeline == nil || s.jobs == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "数据搬运或后台任务服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	if _, err := s.checkOpsSourceAccess(ctx, connID, true); err != nil {
		return s.toolDbError(ctx, err)
	}
	if err := s.checkHeavyJobConcurrency(); err != nil {
		return s.toolDbError(ctx, err)
	}

	req := pipeline.BackupRequest{
		ConnID:             connID,
		Database:           argStr(args, "database"),
		Schema:             argStr(args, "schema"),
		Tables:             argStrSlice(args, "tables"),
		IncludeViews:       argBool(args, "include_views"),
		IncludeRoutines:    argBool(args, "include_routines"),
		ConsistentSnapshot: argBoolDefault(args, "consistent_snapshot", true),
		Compression:        argStr(args, "compression"),
	}
	meta := s.currentSubmitMeta(ctx)
	rec, err := s.pipeline.StartManagedBackup(req, meta, "manual")
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	waitSec := clampOpsWaitSeconds(args)
	finalRec, done := s.waitJobBounded(ctx, rec.ID, waitSec)
	payload := buildOpsJobPayload(finalRec, done, false)
	if done && finalRec.Status == job.StatusCompleted && finalRec.BackupID != "" && s.store != nil {
		if bak, gErr := s.store.GetManagedBackup(ctx, finalRec.BackupID); gErr == nil {
			payload["backup"] = bak
		}
	}
	return toolJSON(payload)
}

// ---- 工具 2：manage_backups ----

func (s *Server) handleManageBackups(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "manage_backups", storage.ScopeOpsBackup, storage.ScopeOpsSync); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.store == nil || s.pipeline == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "受管备份仓或搬运引擎未初始化", nil))
	}
	action := strings.ToLower(argStr(args, "action"))
	switch action {
	case "list":
		access := s.accessContext(ctx)
		includeAll := (access.IncludeAll || access.IsAdmin) && !s.isPolicyScopedContext(ctx)
		connFilter := argStr(args, "conn_id")
		limit := argInt(args, "limit", 50)
		if limit <= 0 || limit > 200 {
			limit = 50
		}
		all, err := s.store.ListManagedBackups(ctx, access.UserID, includeAll, connFilter, limit)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		visible := make([]storage.ManagedBackupRecord, 0, len(all))
		for _, bak := range all {
			if ok, _ := s.canAccessManagedBackup(ctx, bak); ok {
				visible = append(visible, bak)
			}
		}
		return toolJSON(map[string]any{
			"count":   len(visible),
			"backups": visible,
		})

	case "inspect":
		bid := argStr(args, "backup_id")
		if bid == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "inspect 操作必须指定 backup_id", nil))
		}
		bak, err := s.store.GetManagedBackup(ctx, bid)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		if ok, reason := s.canAccessManagedBackup(ctx, bak); !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, reason, nil))
		}
		insp, err := s.pipeline.InspectManagedBackup(bid)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"backup":  bak,
			"inspect": insp,
		})

	case "delete":
		bid := argStr(args, "backup_id")
		if bid == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "delete 操作必须指定 backup_id", nil))
		}
		bak, err := s.store.GetManagedBackup(ctx, bid)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		if ok, reason := s.canAccessManagedBackup(ctx, bak); !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, reason, nil))
		}
		if err := s.pipeline.DeleteManagedBackupFile(bid); err != nil {
			return s.toolDbError(ctx, err)
		}
		deleted, err := s.store.DeleteManagedBackup(ctx, bid)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"backup_id": bid,
			"deleted":   deleted,
		})

	default:
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "不支持的 action（可选：list / inspect / delete）", nil))
	}
}

// ---- 工具 3：restore_database ----

func (s *Server) handleRestoreDatabase(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "restore_database", storage.ScopeOpsSync); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.store == nil || s.pipeline == nil || s.jobs == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "受管备份仓或任务引擎未初始化", nil))
	}

	bid := argStr(args, "backup_id")
	targetConnID := argStr(args, "target_conn_id")
	if bid == "" || targetConnID == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "restore_database 必须指定 backup_id 与 target_conn_id", nil))
	}

	bak, err := s.store.GetManagedBackup(ctx, bid)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if ok, reason := s.canAccessManagedBackup(ctx, bak); !ok {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, reason, nil))
	}

	dropIfExists := argBool(args, "drop_if_exists")
	allowDestructive := argBool(args, "allow_destructive")
	confirmProd := argBool(args, "confirm_prod_write")
	dryRun := argBool(args, "dry_run")

	req := pipeline.RestoreRequest{
		TargetConnID:   targetConnID,
		TargetDatabase: argStr(args, "target_database"),
		TargetSchema:   argStr(args, "target_schema"),
		Tables:         argStrSlice(args, "tables"),
		DropIfExists:   dropIfExists,
		SkipErrors:     argBool(args, "skip_errors"),
	}

	if dryRun {
		if _, _, err := s.checkConnAccess(ctx, targetConnID, false); err != nil {
			return s.toolDbError(ctx, err)
		}
		preview, err := s.pipeline.PreviewManagedRestore(ctx, bid, req)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"dry_run": true,
			"backup":  bak,
			"plan":    preview,
		})
	}

	if dropIfExists {
		if err := s.checkDestructiveAllowed(ctx, "restore_database 启用 drop_if_exists 覆盖目标表"); err != nil {
			return s.toolDbError(ctx, err)
		}
		if !allowDestructive {
			e := core.NewError(core.CodeForbidden, "已启用 drop_if_exists=true（将先按外键逆序 DROP 目标旧表），须同时显式传入 allow_destructive=true 确认", nil)
			e.Hint = "建议先调用 dry_run=true 预览将受影响的表清单与目标 DDL，再经确认后执行"
			return s.toolDbError(ctx, e)
		}
	}

	srcDesc := fmt.Sprintf("备份 %s (源连接 %s)", bak.BackupID, bak.SourceConnID)
	_, targetMask, err := s.checkOpsTargetWriteAccess(ctx, targetConnID, confirmProd, "恢复受管备份", srcDesc)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if err := s.checkHeavyJobConcurrency(); err != nil {
		return s.toolDbError(ctx, err)
	}

	meta := s.currentSubmitMeta(ctx)
	meta.SourceConnID = bak.SourceConnID
	meta.TargetConnID = targetConnID
	meta.BackupID = bid

	rec, err := s.pipeline.StartManagedRestore(bid, req, meta)
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	finalRec, done := s.waitJobBounded(ctx, rec.ID, clampOpsWaitSeconds(args))
	return toolJSON(buildOpsJobPayload(finalRec, done, targetMask))
}

// ---- 工具 4：transfer_data ----

func (s *Server) handleTransferData(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "transfer_data", storage.ScopeOpsSync); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.pipeline == nil || s.jobs == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "数据搬运或后台任务引擎未初始化", nil))
	}

	srcConnID := argStr(args, "source_conn_id")
	dstConnID := argStr(args, "target_conn_id")
	if srcConnID == "" || dstConnID == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "transfer_data 必须指定 source_conn_id 与 target_conn_id", nil))
	}

	includeData := argBoolDefault(args, "include_data", true)
	dropIfExists := argBool(args, "drop_if_exists")
	allowDestructive := argBool(args, "allow_destructive")
	confirmProd := argBool(args, "confirm_prod_write")
	tables := argStrSlice(args, "tables")
	targetTable := argStr(args, "target_table")

	if dropIfExists {
		if err := s.checkDestructiveAllowed(ctx, "transfer_data 启用 drop_if_exists 覆盖目标旧表"); err != nil {
			return s.toolDbError(ctx, err)
		}
		if !allowDestructive {
			e := core.NewError(core.CodeForbidden, "已启用 drop_if_exists=true（将先 DROP 目标旧表），须同时显式传入 allow_destructive=true 确认", nil)
			e.Hint = "如仅需增量写入已有表，可将 drop_if_exists 设为 false 并设置 conflict_mode=\"upsert\" 或 \"skip\""
			return s.toolDbError(ctx, e)
		}
	}

	srcProf, err := s.checkOpsSourceAccess(ctx, srcConnID, includeData)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	srcDesc := fmt.Sprintf("%s (%s)", srcProf.Name, srcConnID)
	_, targetMask, err := s.checkOpsTargetWriteAccess(ctx, dstConnID, confirmProd, "跨库流式传输", srcDesc)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if err := s.checkHeavyJobConcurrency(); err != nil {
		return s.toolDbError(ctx, err)
	}

	conflictMode := strings.ToLower(argStr(args, "conflict_mode"))
	if conflictMode == "" {
		conflictMode = "insert"
	}
	// 严禁透传 PostSQL，消除隐式裸 SQL 注入面
	req := pipeline.TransferRequest{
		SourceConnID:       srcConnID,
		SourceDatabase:     argStr(args, "source_database"),
		SourceSchema:       argStr(args, "source_schema"),
		Tables:             tables,
		TargetConnID:       dstConnID,
		TargetDatabase:     argStr(args, "target_database"),
		TargetSchema:       argStr(args, "target_schema"),
		IncludeData:        includeData,
		DropIfExists:       dropIfExists,
		ConflictMode:       conflictMode,
		ConflictKeys:       argStrSlice(args, "conflict_keys"),
		ConsistentSnapshot: argBool(args, "consistent_snapshot"),
		SkipErrors:         argBool(args, "skip_errors"),
	}

	meta := s.currentSubmitMeta(ctx)
	rec, err := s.pipeline.StartTransferWithMeta(req, targetTable, meta)
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	finalRec, done := s.waitJobBounded(ctx, rec.ID, clampOpsWaitSeconds(args))
	return toolJSON(buildOpsJobPayload(finalRec, done, targetMask))
}

// ---- 工具 5：apply_compare_sync ----

func (s *Server) handleApplyCompareSync(ctx context.Context, args map[string]any) CallToolResult {
	if s.compare == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "比对服务未初始化", nil))
	}

	kind := strings.ToLower(argStr(args, "kind"))
	if kind != "schema" && kind != "data" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "kind 必须为 schema 或 data", nil))
	}
	if kind == "schema" {
		if err := s.requireScope(ctx, "apply_compare_sync(schema)", storage.ScopeSchemaMigrate, storage.ScopeOpsSync); err != nil {
			return s.toolDbError(ctx, err)
		}
	} else {
		if err := s.requireScope(ctx, "apply_compare_sync(data)", storage.ScopeOpsSync); err != nil {
			return s.toolDbError(ctx, err)
		}
	}

	srcMap, _ := args["source"].(map[string]any)
	tgtMap, _ := args["target"].(map[string]any)
	srcConnID := argStr(srcMap, "conn_id")
	tgtConnID := argStr(tgtMap, "conn_id")
	if srcConnID == "" || tgtConnID == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "source.conn_id 与 target.conn_id 均为必填参数", nil))
	}

	// 强制锁定两端为真实数据库连接，杜绝通过 file/dbbak 旁路绕过连接权限与脱敏护栏
	srcRef := compare.EndpointRef{
		Kind:     "database",
		ConnID:   srcConnID,
		Database: argStr(srcMap, "database"),
		Schema:   argStr(srcMap, "schema"),
	}
	tgtRef := compare.EndpointRef{
		Kind:     "database",
		ConnID:   tgtConnID,
		Database: argStr(tgtMap, "database"),
		Schema:   argStr(tgtMap, "schema"),
	}

	tables := argStrSlice(args, "tables")
	allowDestructive := argBool(args, "allow_destructive")
	confirmProd := argBool(args, "confirm_prod_write")
	dryRun := argBool(args, "dry_run")

	if kind == "schema" {
		return s.handleApplySchemaCompareSync(ctx, args, srcRef, tgtRef, tables, allowDestructive, confirmProd, dryRun)
	}
	return s.handleApplyDataCompareSync(ctx, args, srcRef, tgtRef, tables, allowDestructive, confirmProd, dryRun)
}

func (s *Server) handleApplySchemaCompareSync(
	ctx context.Context,
	args map[string]any,
	srcRef, tgtRef compare.EndpointRef,
	tables []string,
	allowDestructive, confirmProd, dryRun bool,
) CallToolResult {
	srcProf, err := s.checkOpsSourceAccess(ctx, srcRef.ConnID, false)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if dryRun {
		if _, _, err := s.checkConnAccess(ctx, tgtRef.ConnID, false); err != nil {
			return s.toolDbError(ctx, err)
		}
	} else {
		srcDesc := fmt.Sprintf("%s (%s)", srcProf.Name, srcRef.ConnID)
		if _, _, err := s.checkOpsTargetWriteAccess(ctx, tgtRef.ConnID, confirmProd, "结构比对同步", srcDesc); err != nil {
			return s.toolDbError(ctx, err)
		}
	}

	if allowDestructive && !dryRun {
		if err := s.checkDestructiveAllowed(ctx, "apply_compare_sync(schema) 启用 allow_destructive 执行 DROP 语句"); err != nil {
			return s.toolDbError(ctx, err)
		}
	}
	rep, err := s.compare.CompareSchema(ctx, compare.SchemaCompareRequest{
		Source:          srcRef,
		Target:          tgtRef,
		Tables:          tables,
		IncludeViews:    argBool(args, "include_views"),
		IncludeRoutines: argBool(args, "include_routines"),
		IncludeDrops:    allowDestructive,
	})
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	objFilter := make(map[string]bool)
	for _, oid := range argStrSlice(args, "object_ids") {
		if t := strings.ToLower(strings.TrimSpace(oid)); t != "" {
			objFilter[t] = true
		}
	}

	var (
		plannedStmts       []string
		plannedItems       []map[string]any
		skippedDestructive []map[string]any
	)
	for _, it := range rep.Items {
		if it.Action == compare.ActionIdentical || len(it.Statements) == 0 {
			continue
		}
		if len(objFilter) > 0 && !objFilter[strings.ToLower(it.ID)] && !objFilter[strings.ToLower(it.Name)] {
			continue
		}
		if it.Risk == compare.RiskDestructive && !allowDestructive {
			skippedDestructive = append(skippedDestructive, map[string]any{
				"id":         it.ID,
				"name":       it.Name,
				"action":     it.Action,
				"summary":    it.Summary,
				"statements": it.Statements,
			})
			continue
		}
		plannedItems = append(plannedItems, map[string]any{
			"id":         it.ID,
			"name":       it.Name,
			"action":     it.Action,
			"risk":       it.Risk,
			"summary":    it.Summary,
			"statements": it.Statements,
		})
		plannedStmts = append(plannedStmts, it.Statements...)
	}

	if dryRun || len(plannedStmts) == 0 {
		return toolJSON(map[string]any{
			"kind":                "schema",
			"dry_run":             dryRun,
			"source_dialect":      rep.SourceDialect,
			"target_dialect":      rep.TargetDialect,
			"planned_count":       len(plannedStmts),
			"planned_items":       plannedItems,
			"planned_statements":  plannedStmts,
			"skipped_destructive": skippedDestructive,
		})
	}

	applyRes, err := s.compare.ApplySchemaSync(ctx, compare.SchemaSyncApplyRequest{
		Target:     tgtRef,
		Statements: plannedStmts,
		StopOnErr:  argBoolDefault(args, "stop_on_error", true),
	})
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	return toolJSON(map[string]any{
		"kind":                "schema",
		"dry_run":             false,
		"source_dialect":      rep.SourceDialect,
		"target_dialect":      rep.TargetDialect,
		"applied_items":       plannedItems,
		"skipped_destructive": skippedDestructive,
		"result":              applyRes,
	})
}

func (s *Server) handleApplyDataCompareSync(
	ctx context.Context,
	args map[string]any,
	srcRef, tgtRef compare.EndpointRef,
	tables []string,
	allowDestructive, confirmProd, dryRun bool,
) CallToolResult {
	srcProf, err := s.checkOpsSourceAccess(ctx, srcRef.ConnID, true)
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	includeInsert := argBoolDefault(args, "include_insert", true)
	includeUpdate := argBoolDefault(args, "include_update", true)
	includeDelete := argBool(args, "include_delete")
	if includeDelete {
		if !dryRun {
			if err := s.checkDestructiveAllowed(ctx, "apply_compare_sync(data) 启用 include_delete 删除目标库多余行"); err != nil {
				return s.toolDbError(ctx, err)
			}
		}
		if !allowDestructive {
			e := core.NewError(core.CodeForbidden, "已启用 include_delete=true（将删除目标库多余行），须同时显式传入 allow_destructive=true 确认", nil)
			e.Hint = "建议先调用 dry_run=true 预览将删除的语句数量，确认无误后再执行"
			return s.toolDbError(ctx, e)
		}
	}

	var rules []compare.TableSyncRule
	if rawRules, ok := args["table_rules"]; ok && rawRules != nil {
		if b, mErr := json.Marshal(rawRules); mErr == nil {
			_ = json.Unmarshal(b, &rules)
		}
	}

	// 大表无 WHERE 自动安全熔断（复用 compare_endpoints 同一护栏）
	if guardErr, err := s.guardCompareLargeTables(ctx, srcRef, tables, rules); err != nil {
		return s.toolDbError(ctx, err)
	} else if guardErr != "" {
		e := core.NewError(core.CodeBadRequest, guardErr, nil)
		e.Hint = "请通过 tables 指定明确表集，并在 table_rules 中补充 source_where / target_where 条件后再同步"
		return s.toolDbError(ctx, e)
	}

	// 严禁设置 PostSQL，消除隐式裸 SQL 注入面
	syncReq := compare.DataSyncRequest{
		Source:           srcRef,
		Target:           tgtRef,
		Tables:           tables,
		IncludeInsert:    includeInsert,
		IncludeUpdate:    includeUpdate,
		IncludeDelete:    includeDelete,
		TableRules:       rules,
		BackupBeforeSync: argBoolDefault(args, "backup_before_sync", true),
		MaxPreviewSQL:    30,
	}

	if dryRun {
		_, targetMask, err := s.checkConnAccess(ctx, tgtRef.ConnID, false)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		prev, err := s.compare.PreviewDataSyncSQL(ctx, syncReq)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		out := map[string]any{
			"kind":               "data",
			"dry_run":            true,
			"total_statements":   prev.TotalCount,
			"truncated":          prev.Truncated,
			"warnings":           prev.Warnings,
			"backup_before_sync": syncReq.BackupBeforeSync,
		}
		if targetMask {
			out["statements_redacted"] = true
			out["notice"] = "目标连接启用了敏感脱敏，预览 SQL 字面量已隐去，仅展示语句总计"
		} else {
			out["preview_statements"] = prev.Statements
		}
		return toolJSON(out)
	}

	if s.jobs == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "后台任务中心未初始化", nil))
	}
	srcDesc := fmt.Sprintf("%s (%s)", srcProf.Name, srcRef.ConnID)
	_, targetMask, err := s.checkOpsTargetWriteAccess(ctx, tgtRef.ConnID, confirmProd, "数据比对同步", srcDesc)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if err := s.checkHeavyJobConcurrency(); err != nil {
		return s.toolDbError(ctx, err)
	}

	meta := s.currentSubmitMeta(ctx)
	meta.SourceConnID = srcRef.ConnID
	meta.TargetConnID = tgtRef.ConnID

	rec, err := s.compare.StartDataSyncJobWithMeta(syncReq, meta)
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	finalRec, done := s.waitJobBounded(ctx, rec.ID, clampOpsWaitSeconds(args))
	payload := buildOpsJobPayload(finalRec, done, targetMask)
	if finalRec.BackupID != "" {
		payload["pre_backup_id"] = finalRec.BackupID
	}

	// 若同步已完成且生成了 .dbpatch，且目标连接未开启敏感脱敏，提取前 15 条 LIFO 逆向回滚 SQL 摘要
	if done && finalRec.Status == job.StatusCompleted {
		if targetMask {
			payload["undo_preview_redacted"] = true
		} else if patchName := findPatchArtifactName(finalRec); patchName != "" {
			var undoBuf bytes.Buffer
			if exported, total, trunc, _, pErr := s.compare.ExportPatchSQL(
				compare.PatchInspectRequest{JobID: finalRec.ID, ArtifactName: patchName},
				"rollback", nil, "", "", maxUndoPreviewSQL, &undoBuf,
			); pErr == nil && exported > 0 {
				payload["undo_preview_sql"] = strings.TrimSpace(undoBuf.String())
				payload["undo_total_rows"] = total
				payload["undo_truncated"] = trunc
			}
		}
	}
	return toolJSON(payload)
}

func findPatchArtifactName(rec job.Record) string {
	for _, a := range rec.Artifacts {
		if a.Kind == "patch" || strings.HasSuffix(strings.ToLower(a.Name), ".dbpatch") {
			return a.Name
		}
	}
	if strings.HasSuffix(strings.ToLower(rec.ArtifactName), ".dbpatch") {
		return rec.ArtifactName
	}
	return ""
}

// ---- 工具 6：manage_jobs ----

func (s *Server) handleManageJobs(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "manage_jobs", storage.ScopeOpsBackup, storage.ScopeOpsSync); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.jobs == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "后台任务中心未初始化", nil))
	}

	action := strings.ToLower(argStr(args, "action"))
	switch action {
	case "list":
		statusFilter := strings.ToLower(argStr(args, "status"))
		limit := argInt(args, "limit", 30)
		if limit <= 0 || limit > 100 {
			limit = 30
		}
		all := s.jobs.List()
		items := make([]map[string]any, 0, min(len(all), limit))
		for _, rec := range all {
			if statusFilter != "" && string(rec.Status) != statusFilter {
				continue
			}
			allowed, maskLogs := s.canAccessJobRecord(ctx, rec)
			if !allowed {
				continue
			}
			errMsg := rec.ErrorMessage
			if maskLogs {
				errMsg = sanitizeJobTextForMask(errMsg)
			}
			row := map[string]any{
				"job_id":        rec.ID,
				"kind":          rec.Kind,
				"title":         rec.Title,
				"status":        rec.Status,
				"progress_pct":  rec.ProgressPct,
				"rows_done":     rec.RowsDone,
				"tables_done":   rec.TablesDone,
				"tables_total":  rec.TablesTotal,
				"current_stage": rec.CurrentStage,
				"log_count":     len(rec.Logs),
				"created_at_ms": rec.CreatedAtMs,
			}
			if rec.SourceConnID != "" {
				row["source_conn_id"] = rec.SourceConnID
			}
			if rec.TargetConnID != "" {
				row["target_conn_id"] = rec.TargetConnID
			}
			if rec.BackupID != "" {
				row["backup_id"] = rec.BackupID
			}
			if errMsg != "" {
				row["error_message"] = errMsg
			}
			if rec.FinishedAtMs > 0 {
				row["finished_at_ms"] = rec.FinishedAtMs
			}
			items = append(items, row)
			if len(items) >= limit {
				break
			}
		}
		return toolJSON(map[string]any{
			"count": len(items),
			"jobs":  items,
		})

	case "get":
		jobID := argStr(args, "job_id")
		if jobID == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "get 操作必须指定 job_id", nil))
		}
		rec, ok := s.jobs.Get(jobID)
		if !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeNotFound, "任务不存在: "+jobID, nil))
		}
		allowed, maskLogs := s.canAccessJobRecord(ctx, rec)
		if !allowed {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "无权访问该后台任务", nil))
		}
		tail := argInt(args, "tail_logs", 30)
		if tail < 0 {
			tail = 0
		}
		if tail > 100 {
			tail = 100
		}
		logs := rec.Logs
		if len(logs) > tail {
			logs = logs[len(logs)-tail:]
		}
		if maskLogs {
			masked := make([]string, len(logs))
			for i, l := range logs {
				masked[i] = sanitizeJobTextForMask(l)
			}
			logs = masked
		}
		completed := rec.Status != job.StatusPending && rec.Status != job.StatusRunning
		out := buildOpsJobPayload(rec, completed, maskLogs)
		out["logs"] = logs
		out["total_log_lines"] = len(rec.Logs)
		out["created_at_ms"] = rec.CreatedAtMs
		if rec.StartedAtMs > 0 {
			out["started_at_ms"] = rec.StartedAtMs
		}
		if rec.FinishedAtMs > 0 {
			out["finished_at_ms"] = rec.FinishedAtMs
		}
		return toolJSON(out)

	case "cancel":
		jobID := argStr(args, "job_id")
		if jobID == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "cancel 操作必须指定 job_id", nil))
		}
		rec, ok := s.jobs.Get(jobID)
		if !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeNotFound, "任务不存在: "+jobID, nil))
		}
		if allowed, _ := s.canAccessJobRecord(ctx, rec); !allowed {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "无权取消该后台任务", nil))
		}
		return toolJSON(map[string]any{
			"job_id":    jobID,
			"cancelled": s.jobs.Cancel(jobID),
		})

	case "delete":
		jobID := argStr(args, "job_id")
		if jobID == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "delete 操作必须指定 job_id", nil))
		}
		rec, ok := s.jobs.Get(jobID)
		if !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeNotFound, "任务不存在: "+jobID, nil))
		}
		if allowed, _ := s.canAccessJobRecord(ctx, rec); !allowed {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "无权删除该后台任务", nil))
		}
		return toolJSON(map[string]any{
			"job_id":  jobID,
			"deleted": s.jobs.Delete(jobID),
		})

	default:
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "不支持的 action（可选：list / get / cancel / delete）", nil))
	}
}
