package compare

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

const undoSQLInlineMaxRows = 2000

// DataRowPatchItem 单条可视化勾选/手工修改后的精确数据变更项
type DataRowPatchItem struct {
	Kind           string   `json:"kind" enum:"insert,update,delete"`
	KeyValues      []any    `json:"key_values" nullable:"false"`
	RowValues      []any    `json:"row_values,omitempty"`      // 待写入的目标行完整值（按 Columns 顺序）
	TargetRow      []any    `json:"target_row,omitempty"`      // 可选：目标库原有行值（用于自动生成逆向回滚与 .dbpatch）
	ChangedColumns []string `json:"changed_columns,omitempty"` // UPDATE 时仅更新这些列（支持字段级三向裁决）
}

// DataTablePatch 单张表的精确行变更集合
type DataTablePatch struct {
	Table      string             `json:"table"`
	Schema     string             `json:"schema,omitempty"`
	PrimaryKey []string           `json:"primary_key" nullable:"false"`
	Columns    []string           `json:"columns" nullable:"false"`
	Rows       []DataRowPatchItem `json:"rows" nullable:"false"`
}

// TableRowOverride 在全量流式同步任务中叠加前端可视化裁决的行级排除与手工覆写
type TableRowOverride struct {
	Table        string             `json:"table"`
	ExcludedKeys [][]any            `json:"excluded_keys,omitempty"` // 取消勾选跳过同步的主键元组列表
	PatchedRows  []DataRowPatchItem `json:"patched_rows,omitempty"`  // 手工改值或单独勾选删除的精确行覆写
}

// DataRowPatchRequest 可视化精确行 DML 预览与提交执行请求
type DataRowPatchRequest struct {
	Target           EndpointRef      `json:"target"`
	Tables           []DataTablePatch `json:"tables"`
	SkipErrors       bool             `json:"skip_errors,omitempty"`
	DisableFKChecks  bool             `json:"disable_fk_checks,omitempty"`
	BackupBeforeSync bool             `json:"backup_before_sync,omitempty"`
	PostSQL          string           `json:"post_sql,omitempty"`
	ProfileID        string           `json:"profile_id,omitempty"` // 可选：精确行提交成功后自动回写方案高水位线
}

// DataRowPatchPreviewResult 精确行预览结果（含同步 SQL 与自动生成的逆向回滚 Undo SQL）
type DataRowPatchPreviewResult struct {
	Statements     []string `json:"statements" nullable:"false"`
	UndoStatements []string `json:"undo_statements" nullable:"false"`
	InsertCount    int      `json:"insert_count"`
	UpdateCount    int      `json:"update_count"`
	DeleteCount    int      `json:"delete_count"`
	Warnings       []string `json:"warnings" nullable:"false"`
}

// DataRowPatchTableAudit 精确行提交后的单表审计结果
type DataRowPatchTableAudit struct {
	Table         string `json:"table"`
	AppliedInsert int    `json:"applied_insert"`
	AppliedUpdate int    `json:"applied_update"`
	AppliedDelete int    `json:"applied_delete"`
	FailedCount   int    `json:"failed_count"`
}

// DataRowPatchApplyResult 精确行同步执行结果（同步反馈 + 逆向回滚脚本 + 前置备份/变更包文件名）
type DataRowPatchApplyResult struct {
	AppliedInsert  int                      `json:"applied_insert"`
	AppliedUpdate  int                      `json:"applied_update"`
	AppliedDelete  int                      `json:"applied_delete"`
	FailedCount    int                      `json:"failed_count"`
	DurationMs     int64                    `json:"duration_ms"`
	BackupArtifact string                   `json:"backup_artifact,omitempty"`
	PatchArtifact  string                   `json:"patch_artifact,omitempty"`
	UndoArtifact   string                   `json:"undo_artifact,omitempty"`
	Tables         []DataRowPatchTableAudit `json:"tables" nullable:"false"`
	UndoStatements []string                 `json:"undo_statements" nullable:"false"`
	Warnings       []string                 `json:"warnings" nullable:"false"`
	Errors         []string                 `json:"errors" nullable:"false"`
}

type compiledTablePatchPlan struct {
	schemaName  string
	tableName   string
	columns     []string
	pkCols      []string
	pkIdx       []int
	hasSelfFK   bool
	fkParents   []string
	insUpdItems []dmlExecItem
	delItems    []dmlExecItem
	insCount    int
	updCount    int
	delCount    int
}

// PreviewDataRowPatch 预览用户勾选并可能手工改值后的精确 DML 及逆向回滚 Undo SQL（自动按目标库外键拓扑序排列）
func (s *Service) PreviewDataRowPatch(ctx context.Context, req DataRowPatchRequest) (*DataRowPatchPreviewResult, error) {
	if req.Target.NormalizedKind() != "database" || strings.TrimSpace(req.Target.ConnID) == "" {
		return nil, core.NewError(core.CodeBadRequest, "目标端必须为可写入的数据库连接", nil)
	}
	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	defer closeDst()

	compiled, hasCycle, warnings, err := s.compileDataRowPatchPlans(ctx, dstSess, req.Target.Schema, req.Tables)
	if err != nil {
		return nil, err
	}
	if hasCycle {
		warnings = append(warnings, "检测到涉及表存在跨表循环外键依赖，执行时将自动多轮收敛重试；如数据量较大建议勾选「临时关闭外键检查」")
	}

	res := &DataRowPatchPreviewResult{
		Statements:     []string{},
		UndoStatements: []string{},
		Warnings:       warnings,
	}
	for _, p := range compiled {
		for _, it := range p.insUpdItems {
			res.Statements = append(res.Statements, it.singleSQL)
		}
		res.InsertCount += p.insCount
		res.UpdateCount += p.updCount
	}
	// DELETE 按外键子表优先（逆序）
	for i := len(compiled) - 1; i >= 0; i-- {
		for _, it := range compiled[i].delItems {
			res.Statements = append(res.Statements, it.singleSQL)
		}
		res.DeleteCount += compiled[i].delCount
	}
	// Undo 逆向顺序：先正序重插被删父表、还原修改，再逆序删除新插子表
	for _, p := range compiled {
		for _, it := range p.delItems {
			if it.undoSQL != "" {
				res.UndoStatements = append(res.UndoStatements, it.undoSQL)
			}
		}
		for _, it := range p.insUpdItems {
			if it.kind == "update" && it.undoSQL != "" {
				res.UndoStatements = append(res.UndoStatements, it.undoSQL)
			}
		}
	}
	for i := len(compiled) - 1; i >= 0; i-- {
		for _, it := range compiled[i].insUpdItems {
			if it.kind == "insert" && it.undoSQL != "" {
				res.UndoStatements = append(res.UndoStatements, it.undoSQL)
			}
		}
	}
	return res, nil
}

// ApplyDataRowPatch 同步执行精确行变更（兼容单测与轻量调用，复用同一批量/外键拓扑/多轮收敛引擎）
func (s *Service) ApplyDataRowPatch(ctx context.Context, req DataRowPatchRequest) (*DataRowPatchApplyResult, error) {
	return s.applyDataRowPatchInternal(ctx, req, nil)
}

// StartDataRowPatchJob 异步提交可视化精确行同步至 Job Center：
// Multi-Row 批插 + 批量 DELETE IN + 实时推流进度 + 外键拓扑与自引用/循环外键多轮收敛 +
// 统一落盘分片结构化变更包 .dbpatch（支持一键精确回滚/重放/导出 SQL），小批量（≤2000 行）额外保留轻量 Undo.sql。
func (s *Service) StartDataRowPatchJob(req DataRowPatchRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if req.Target.NormalizedKind() != "database" || strings.TrimSpace(req.Target.ConnID) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "目标端必须为可写入的数据库连接", nil)
	}
	totalRows := 0
	for _, t := range req.Tables {
		totalRows += len(t.Rows)
	}
	if totalRows == 0 {
		return job.Record{}, core.NewError(core.CodeBadRequest, "未提供任何待执行的表变更记录", nil)
	}

	title := fmt.Sprintf("精确行同步 (%d 表 · %d 条)", len(req.Tables), totalRows)
	rec := s.jobs.SubmitWithMeta(job.KindDataSync, title, job.SubmitMeta{
		TargetConnID: req.Target.ConnID,
	}, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("初始化目标库连接并计算外键拓扑写入顺序")
		res, execErr := s.applyDataRowPatchInternal(ctx, req, rep)

		// 小批量（≤2000 条）顺带持久化轻量 Undo.sql 以便快速在编辑器打开审阅；大批量统一由分片 .dbpatch 承载防卡死
		if res != nil && len(res.UndoStatements) > 0 && len(res.UndoStatements) <= undoSQLInlineMaxRows {
			if artDir, aErr := s.jobs.ArtifactDir(rep.JobID()); aErr == nil {
				undoName := fmt.Sprintf("undo_rollback_%s.sql", time.Now().Format("20060102_150405"))
				undoPath := filepath.Join(artDir, undoName)
				script := formatUndoRollbackScript(res, req.Target.Database, req.Target.Schema)
				if wErr := os.WriteFile(undoPath, []byte(script), 0o600); wErr == nil {
					res.UndoArtifact = undoName
					rep.AddArtifact("undo_sql", undoPath, undoName)
					rep.Log("已顺带生成轻量逆向回滚脚本：%s（含 %d 条精确 Undo 语句）", undoName, len(res.UndoStatements))
				}
			}
		}

		if execErr != nil {
			if res != nil && (res.AppliedInsert+res.AppliedUpdate+res.AppliedDelete) > 0 {
				rep.Warn(fmt.Sprintf("任务中断前已提交 +%d / ~%d / -%d 条，已自动生成对应变更包供一键精确回滚",
					res.AppliedInsert, res.AppliedUpdate, res.AppliedDelete))
			}
			return execErr
		}
		rep.Log("精确行同步全部完成（%dms）：+%d 新增 · ~%d 变更 · -%d 删除 · %d 失败",
			res.DurationMs, res.AppliedInsert, res.AppliedUpdate, res.AppliedDelete, res.FailedCount)
		return nil
	})
	return rec, nil
}

func formatUndoRollbackScript(res *DataRowPatchApplyResult, db, schema string) string {
	var b strings.Builder
	b.WriteString("-- ============================================================\n")
	b.WriteString("-- DBStudio 精确行同步逆向回滚脚本 (Undo SQL)\n")
	b.WriteString(fmt.Sprintf("-- 生成时间: %s\n", time.Now().Format("2006-01-02 15:04:05")))
	if db != "" || schema != "" {
		b.WriteString(fmt.Sprintf("-- 目标库: %s%s\n", db, func() string {
			if schema != "" {
				return " / " + schema
			}
			return ""
		}()))
	}
	b.WriteString(fmt.Sprintf("-- 覆盖范围: 撤销本次已真实提交的 +%d 新增 / ~%d 变更 / -%d 删除（共 %d 条逆向语句）\n",
		res.AppliedInsert, res.AppliedUpdate, res.AppliedDelete, len(res.UndoStatements)))
	b.WriteString("-- 说明: 语句已按外键安全逆序排列（先恢复被删父表与还原变更，再逆序删除新插子表）\n")
	b.WriteString("-- ============================================================\n\n")
	for _, st := range res.UndoStatements {
		b.WriteString(st)
		b.WriteString(";\n")
	}
	return b.String()
}

func (s *Service) applyDataRowPatchInternal(
	ctx context.Context,
	req DataRowPatchRequest,
	rep *job.Reporter,
) (*DataRowPatchApplyResult, error) {
	start := time.Now()
	if req.Target.NormalizedKind() != "database" || strings.TrimSpace(req.Target.ConnID) == "" {
		return nil, core.NewError(core.CodeBadRequest, "目标端必须为可写入的数据库连接", nil)
	}
	if len(req.Tables) == 0 {
		return nil, core.NewError(core.CodeBadRequest, "未提供任何待执行的表变更记录", nil)
	}

	logInfo := func(format string, args ...any) {
		if rep != nil {
			rep.Log(format, args...)
		}
	}
	logWarn := func(msg string) {
		if rep != nil {
			rep.Warn(msg)
		}
	}

	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	defer closeDst()

	compiled, hasCycle, warnings, err := s.compileDataRowPatchPlans(ctx, dstSess, req.Target.Schema, req.Tables)
	if err != nil {
		return nil, err
	}
	for _, w := range warnings {
		logWarn(w)
	}

	totalStmts := int64(0)
	orderNames := make([]string, 0, len(compiled))
	for _, p := range compiled {
		totalStmts += int64(len(p.insUpdItems) + len(p.delItems))
		orderNames = append(orderNames, p.tableName)
	}
	if len(orderNames) > 0 {
		logInfo("外键拓扑执行顺序（父表→子表）：%s", strings.Join(orderNames, " → "))
	}
	if hasCycle {
		msg := "检测到目标表间存在跨表循环外键依赖，将自动启用跨表多轮收敛重试"
		warnings = append(warnings, msg)
		logWarn(msg)
	}

	result := &DataRowPatchApplyResult{
		Tables:         make([]DataRowPatchTableAudit, 0, len(compiled)),
		UndoStatements: []string{},
		Warnings:       warnings,
		Errors:         []string{},
	}

	auditSummary := &job.AuditSummary{
		TargetDialect: string(dstSess.Dialect),
		Tables:        make([]job.TableSyncAudit, 0, len(compiled)),
		PostSQL:       []job.PostSQLAudit{},
	}

	if rep != nil {
		rep.SetTables(0, len(compiled))
		rep.SetRows(0, totalStmts)
	}

	// 1. 可选：执行前自动备份目标涉及表（.dbbak），挂载至当前任务多产物列表中
	if req.BackupBeforeSync && s.pipeline != nil && s.jobs != nil {
		bakTables := make([]string, 0, len(compiled))
		for _, p := range compiled {
			if len(p.insUpdItems) > 0 || len(p.delItems) > 0 {
				bakTables = append(bakTables, p.tableName)
			}
		}
		if len(bakTables) > 0 {
			if rep != nil {
				rep.SetStage(fmt.Sprintf("写入前自动备份目标涉及表 (%d 张 .dbbak)...", len(bakTables)))
				bakPath, bakName, bErr := s.pipeline.RunBackupToArtifact(ctx, pipeline.BackupRequest{
					ConnID:             req.Target.ConnID,
					Database:           req.Target.Database,
					Schema:             req.Target.Schema,
					Tables:             bakTables,
					ConsistentSnapshot: true,
				}, rep, "pre_row_patch_backup")
				if bErr != nil {
					return result, core.NewError(core.CodeInternal, "同步前自动备份目标表失败，已中止写入", bErr)
				}
				result.BackupArtifact = bakName
				auditSummary.BackupArtifact = bakName
				rep.AddArtifact("backup", bakPath, bakName)
				logInfo("同步前目标表备份已完成：%s", bakName)
			} else {
				bakRec, bErr := s.pipeline.StartBackup(pipeline.BackupRequest{
					ConnID:             req.Target.ConnID,
					Database:           req.Target.Database,
					Schema:             req.Target.Schema,
					Tables:             bakTables,
					ConsistentSnapshot: true,
				})
				if bErr != nil {
					return result, core.NewError(core.CodeInternal, "提交同步前目标库备份失败，已中止写入", bErr)
				}
				for {
					cur, ok := s.jobs.Get(bakRec.ID)
					if !ok {
						return result, core.NewError(core.CodeInternal, "前置备份任务记录丢失", nil)
					}
					if cur.Status == job.StatusCompleted {
						_, artName, _ := s.jobs.ArtifactInfo(bakRec.ID)
						result.BackupArtifact = artName
						auditSummary.BackupArtifact = artName
						break
					}
					if cur.Status == job.StatusFailed || cur.Status == job.StatusCancelled {
						return result, core.NewError(core.CodeInternal, "同步前目标库备份失败，已中止写入: "+cur.ErrorMessage, nil)
					}
					select {
					case <-ctx.Done():
						s.jobs.Cancel(bakRec.ID)
						return result, ctx.Err()
					case <-time.After(80 * time.Millisecond):
					}
				}
			}
		}
	}

	// 初始化分片结构化变更归档包 (.dbpatch)（仅在后台任务模式落盘）
	var patchWriter *PatchArchiveWriter
	var patchPath, patchName string
	if rep != nil && s.jobs != nil {
		if artDir, aErr := s.jobs.ArtifactDir(rep.JobID()); aErr == nil {
			patchName = fmt.Sprintf("sync_patch_%s.dbpatch", time.Now().Format("20060102_150405"))
			patchPath = filepath.Join(artDir, patchName)
			pw, pwErr := NewPatchArchiveWriter(
				patchPath,
				"row_patch",
				string(dstSess.Dialect),
				string(dstSess.Dialect),
				dstSess.Dialect,
				req.Target,
				hasCycle,
			)
			if pwErr != nil {
				logWarn(fmt.Sprintf("初始化增量变更归档包失败（不影响同步执行）：%v", pwErr))
			} else {
				patchWriter = pw
				for i := range compiled {
					p := &compiled[i]
					tIdx := pw.RegisterTable(p.schemaName, p.tableName, p.columns, p.pkCols, p.pkIdx, p.hasSelfFK, p.fkParents)
					for j := range p.insUpdItems {
						p.insUpdItems[j].tableIdx = tIdx
						if p.insUpdItems[j].patchRec != nil {
							p.insUpdItems[j].patchRec.T = tIdx
						}
					}
					for j := range p.delItems {
						p.delItems[j].tableIdx = tIdx
						if p.delItems[j].patchRec != nil {
							p.delItems[j].patchRec.T = tIdx
						}
					}
				}
			}
		}
	}

	// 2. 可选：在目标写入连接临时关闭外键检查（带 nil 安全与自动恢复）
	restoreFK := func() {}
	if req.DisableFKChecks {
		_ = s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			restoreFK = pipeline.ToggleSessionFKChecks(ctx, conn, dstSess.Dialect, true, rep)
			return nil
		})
		defer func() {
			_ = s.sessions.WithConn(context.Background(), dstSess.SessionID, func(_ driver.Conn, _ session.SessionSummary) error {
				restoreFK()
				return nil
			})
		}()
	}

	auditByTable := make(map[string]*DataRowPatchTableAudit, len(compiled))
	jobAuditByTable := make(map[string]*job.TableSyncAudit, len(compiled))
	tableOrderIndex := make(map[string]int, len(compiled))
	for i, p := range compiled {
		low := strings.ToLower(p.tableName)
		tableOrderIndex[low] = i
		result.Tables = append(result.Tables, DataRowPatchTableAudit{Table: p.tableName})
		auditByTable[low] = &result.Tables[len(result.Tables)-1]
		auditSummary.Tables = append(auditSummary.Tables, job.TableSyncAudit{
			Table:    p.tableName,
			SyncMode: "row_patch",
			Status:   "ok",
		})
		jobAuditByTable[low] = &auditSummary.Tables[len(auditSummary.Tables)-1]
	}

	// 仅在小批量模式保留内存 UndoStatements；大批量由 .dbpatch 分片零内存承载
	collectInlineUndo := totalStmts <= undoSQLInlineMaxRows
	appliedUndoDelByTbl := make([][]string, len(compiled))
	appliedUndoUpdByTbl := make([][]string, len(compiled))
	appliedUndoInsByTbl := make([][]string, len(compiled))

	var doneStmts int64
	onCommitted := func(committed []dmlExecItem) error {
		var patchRecs []PatchRecord
		if patchWriter != nil {
			patchRecs = make([]PatchRecord, 0, len(committed))
		}
		for _, it := range committed {
			low := strings.ToLower(it.table)
			ta := auditByTable[low]
			ja := jobAuditByTable[low]
			idx := tableOrderIndex[low]
			switch it.kind {
			case "insert":
				if ta != nil {
					ta.AppliedInsert++
				}
				if ja != nil {
					ja.InsertCount++
				}
				result.AppliedInsert++
				auditSummary.TotalInserted++
				if collectInlineUndo && it.undoSQL != "" {
					appliedUndoInsByTbl[idx] = append(appliedUndoInsByTbl[idx], it.undoSQL)
				}
			case "update":
				if ta != nil {
					ta.AppliedUpdate++
				}
				if ja != nil {
					ja.UpdateCount++
				}
				result.AppliedUpdate++
				auditSummary.TotalUpdated++
				if collectInlineUndo && it.undoSQL != "" {
					appliedUndoUpdByTbl[idx] = append(appliedUndoUpdByTbl[idx], it.undoSQL)
				}
			case "delete":
				if ta != nil {
					ta.AppliedDelete++
				}
				if ja != nil {
					ja.DeleteCount++
				}
				result.AppliedDelete++
				auditSummary.TotalDeleted++
				if collectInlineUndo && it.undoSQL != "" {
					appliedUndoDelByTbl[idx] = append(appliedUndoDelByTbl[idx], it.undoSQL)
				}
			}
			if patchWriter != nil && it.patchRec != nil {
				patchRecs = append(patchRecs, *it.patchRec)
			}
			doneStmts++
		}
		if patchWriter != nil && len(patchRecs) > 0 {
			if pErr := patchWriter.RecordBatch(patchRecs); pErr != nil {
				logWarn(fmt.Sprintf("写入变更包分片警告：%v", pErr))
			}
		}
		if rep != nil {
			rep.SetRows(doneStmts, totalStmts)
		}
		return nil
	}
	onFailed := func(it dmlExecItem, cause error) {
		low := strings.ToLower(it.table)
		if ta := auditByTable[low]; ta != nil {
			ta.FailedCount++
		}
		if ja := jobAuditByTable[low]; ja != nil {
			ja.FailedCount++
			ja.Status = "failed"
			if ja.Message == "" && cause != nil {
				ja.Message = cause.Error()
			}
		}
		result.FailedCount++
		auditSummary.TotalFailed++
		if cause != nil && len(result.Errors) < 100 {
			result.Errors = append(result.Errors, fmt.Sprintf("表 %s (%s): %v", it.table, it.kind, cause))
		}
		doneStmts++
		if rep != nil {
			rep.SetRows(doneStmts, totalStmts)
		}
	}

	finalizeResult := func(partial bool) {
		if patchWriter != nil {
			rowsSaved, cErr := patchWriter.Close(partial)
			patchWriter = nil
			if cErr != nil {
				logWarn(fmt.Sprintf("封包增量变更归档失败：%v", cErr))
			} else if rowsSaved > 0 {
				result.PatchArtifact = patchName
				if rep != nil {
					rep.AddArtifact("patch", patchPath, patchName)
					rep.Log("已生成紧凑分片增量变更包：%s（含 %d 条已提交记录，支持一键精确回滚 / 正向重放 / 按需导出 SQL）", patchName, rowsSaved)
				}
			}
		}
		if collectInlineUndo {
			undo := make([]string, 0, result.AppliedInsert+result.AppliedUpdate+result.AppliedDelete)
			for i := range compiled {
				dels := appliedUndoDelByTbl[i]
				for j := len(dels) - 1; j >= 0; j-- {
					undo = append(undo, dels[j])
				}
				undo = append(undo, appliedUndoUpdByTbl[i]...)
			}
			for i := len(compiled) - 1; i >= 0; i-- {
				ins := appliedUndoInsByTbl[i]
				for j := len(ins) - 1; j >= 0; j-- {
					undo = append(undo, ins[j])
				}
			}
			result.UndoStatements = undo
		}
		result.DurationMs = time.Since(start).Milliseconds()
		auditSummary.DurationMs = result.DurationMs
		if rep != nil {
			rep.SetRows(doneStmts, totalStmts)
			rep.SetAuditSummary(auditSummary)
		}
	}

	// 第 1 阶段：按外键父表优先顺序批量分事务执行 INSERT / UPDATE（Multi-Row 批插 + 自引用/循环外键多轮收敛）
	var crossCycleInsUpd []dmlExecItem
	for idx, p := range compiled {
		if ctx.Err() != nil {
			finalizeResult(true)
			return result, ctx.Err()
		}
		if len(p.insUpdItems) == 0 {
			if rep != nil {
				rep.SetTables(idx+1, len(compiled))
			}
			continue
		}
		tStart := time.Now()
		if rep != nil {
			rep.SetStage(fmt.Sprintf("批量写入表 (%d/%d): %s（+%d / ~%d）", idx+1, len(compiled), p.tableName, p.insCount, p.updCount))
		}
		deferFK := !req.DisableFKChecks && (p.hasSelfFK || hasCycle)
		retryable, execErr := s.execWriteItemsChunked(
			ctx, dstSess.SessionID, dstSess.Dialect, p.insUpdItems, req.SkipErrors, deferFK, rep, onCommitted, onFailed,
		)
		if execErr != nil {
			if ja := jobAuditByTable[strings.ToLower(p.tableName)]; ja != nil {
				ja.Status = "failed"
				ja.Message = execErr.Error()
				ja.DurationMs += time.Since(tStart).Milliseconds()
			}
			result.Errors = append(result.Errors, fmt.Sprintf("表 %s 写入失败: %v", p.tableName, execErr))
			finalizeResult(true)
			return result, execErr
		}
		if len(retryable) > 0 {
			if hasCycle {
				crossCycleInsUpd = append(crossCycleInsUpd, retryable...)
			} else {
				remErr := s.convergeDeferredWriteItems(
					ctx, dstSess.SessionID, dstSess.Dialect, retryable, req.SkipErrors, rep, onCommitted, onFailed,
					fmt.Sprintf("表 %s 自引用外键", p.tableName),
				)
				if remErr != nil {
					if ja := jobAuditByTable[strings.ToLower(p.tableName)]; ja != nil {
						ja.Status = "failed"
						ja.Message = remErr.Error()
						ja.DurationMs += time.Since(tStart).Milliseconds()
					}
					result.Errors = append(result.Errors, remErr.Error())
					finalizeResult(true)
					return result, remErr
				}
			}
		}
		if ja := jobAuditByTable[strings.ToLower(p.tableName)]; ja != nil {
			ja.DurationMs += time.Since(tStart).Milliseconds()
		}
		if rep != nil {
			rep.SetTables(idx+1, len(compiled))
		}
	}

	// 跨表循环外键多轮收敛（INSERT / UPDATE）
	if len(crossCycleInsUpd) > 0 {
		if rep != nil {
			rep.SetStage(fmt.Sprintf("跨表循环外键多轮收敛重试（待收敛 %d 条）...", len(crossCycleInsUpd)))
		}
		if cErr := s.convergeDeferredWriteItems(
			ctx, dstSess.SessionID, dstSess.Dialect, crossCycleInsUpd, req.SkipErrors, rep, onCommitted, onFailed,
			"跨表循环外键",
		); cErr != nil {
			result.Errors = append(result.Errors, cErr.Error())
			finalizeResult(true)
			return result, cErr
		}
	}

	// 第 2 阶段：按外键子表优先（逆序）批量分事务执行 DELETE（支持批量 DELETE IN 与自引用/循环外键多轮收敛）
	var crossCycleDel []dmlExecItem
	for i := len(compiled) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			finalizeResult(true)
			return result, ctx.Err()
		}
		p := compiled[i]
		if len(p.delItems) == 0 {
			continue
		}
		tStart := time.Now()
		if rep != nil {
			rep.SetStage(fmt.Sprintf("逆序批量删除表：%s（-%d 条）", p.tableName, p.delCount))
		}
		deferFK := !req.DisableFKChecks && (p.hasSelfFK || hasCycle)
		retryable, execErr := s.execWriteItemsChunked(
			ctx, dstSess.SessionID, dstSess.Dialect, p.delItems, req.SkipErrors, deferFK, rep, onCommitted, onFailed,
		)
		if execErr != nil {
			if ja := jobAuditByTable[strings.ToLower(p.tableName)]; ja != nil {
				ja.Status = "failed"
				ja.Message = execErr.Error()
				ja.DurationMs += time.Since(tStart).Milliseconds()
			}
			result.Errors = append(result.Errors, fmt.Sprintf("表 %s 删除失败: %v", p.tableName, execErr))
			finalizeResult(true)
			return result, execErr
		}
		if len(retryable) > 0 {
			if hasCycle {
				crossCycleDel = append(crossCycleDel, retryable...)
			} else {
				remErr := s.convergeDeferredWriteItems(
					ctx, dstSess.SessionID, dstSess.Dialect, retryable, req.SkipErrors, rep, onCommitted, onFailed,
					fmt.Sprintf("表 %s 自引用外键删除", p.tableName),
				)
				if remErr != nil {
					result.Errors = append(result.Errors, remErr.Error())
					finalizeResult(true)
					return result, remErr
				}
			}
		}
		if ja := jobAuditByTable[strings.ToLower(p.tableName)]; ja != nil {
			ja.DurationMs += time.Since(tStart).Milliseconds()
		}
	}

	if len(crossCycleDel) > 0 {
		if rep != nil {
			rep.SetStage(fmt.Sprintf("跨表循环外键删除多轮收敛（待收敛 %d 条）...", len(crossCycleDel)))
		}
		if cErr := s.convergeDeferredWriteItems(
			ctx, dstSess.SessionID, dstSess.Dialect, crossCycleDel, req.SkipErrors, rep, onCommitted, onFailed,
			"跨表循环外键删除",
		); cErr != nil {
			result.Errors = append(result.Errors, cErr.Error())
			finalizeResult(true)
			return result, cErr
		}
	}

	// 第 3 阶段：执行后置 SQL 钩子
	if strings.TrimSpace(req.PostSQL) != "" {
		if rep != nil {
			rep.SetStage("执行后置 SQL 钩子...")
		}
		var postAudits []job.PostSQLAudit
		pErr := s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			var e error
			postAudits, e = pipeline.ExecPostSQLHooks(ctx, conn, req.PostSQL, req.SkipErrors, rep)
			return e
		})
		auditSummary.PostSQL = postAudits
		if pErr != nil {
			result.Errors = append(result.Errors, "后置 SQL 执行失败: "+pErr.Error())
			finalizeResult(true)
			return result, pErr
		}
	}

	finalizeResult(false)
	if strings.TrimSpace(req.ProfileID) != "" && result.FailedCount == 0 && s.store != nil &&
		(result.AppliedInsert+result.AppliedUpdate+result.AppliedDelete) > 0 {
		_ = s.store.UpdateSyncProfileWatermark(context.Background(), req.ProfileID, start.UnixMilli())
	}
	return result, nil
}

func (s *Service) compileDataRowPatchPlans(
	ctx context.Context,
	dstSess session.OpenResult,
	defaultSchema string,
	patches []DataTablePatch,
) ([]compiledTablePatchPlan, bool, []string, error) {
	warnings := []string{}
	schemas := make([]catalog.TableSchema, 0, len(patches))
	compiledByLower := make(map[string]compiledTablePatchPlan, len(patches))

	for _, tp := range patches {
		tblName := strings.TrimSpace(tp.Table)
		if tblName == "" || len(tp.Rows) == 0 {
			continue
		}
		schName := strings.TrimSpace(tp.Schema)
		if schName == "" {
			schName = defaultSchema
		}

		ts, err := s.catalog.IntrospectTable(ctx, dstSess.SessionID, schName, tblName)
		if err != nil || ts == nil {
			return nil, false, warnings, core.NewError(core.CodeBadRequest, fmt.Sprintf("目标库中未找到表 %q 或自省失败", tblName), err)
		}
		schemas = append(schemas, *ts)

		colDefByLower := make(map[string]catalog.ColumnDef, len(ts.Columns))
		for _, c := range ts.Columns {
			colDefByLower[strings.ToLower(c.Name)] = c
		}

		// 对齐目标列真实大小写与列定义
		realCols := make([]string, len(tp.Columns))
		colDefs := make([]catalog.ColumnDef, len(tp.Columns))
		colPosByLower := make(map[string]int, len(tp.Columns))
		for i, c := range tp.Columns {
			low := strings.ToLower(strings.TrimSpace(c))
			if dc, ok := colDefByLower[low]; ok {
				realCols[i] = dc.Name
				colDefs[i] = dc
			} else {
				realCols[i] = c
			}
			colPosByLower[low] = i
		}

		pkCols := tp.PrimaryKey
		if len(pkCols) == 0 {
			pkCols = resolveMatchKeyNames(nil, ts)
		}
		if len(pkCols) == 0 {
			return nil, false, warnings, core.NewError(core.CodeBadRequest, fmt.Sprintf("表 %q 缺少主键或匹配键，无法精确生成变更语句", ts.Name), nil)
		}
		realPKCols := make([]string, len(pkCols))
		pkDefs := make([]catalog.ColumnDef, len(pkCols))
		pkIdxInCols := make([]int, len(pkCols))
		for i, pk := range pkCols {
			low := strings.ToLower(strings.TrimSpace(pk))
			if dc, ok := colDefByLower[low]; ok {
				realPKCols[i] = dc.Name
				pkDefs[i] = dc
			} else {
				realPKCols[i] = pk
			}
			if pos, ok := colPosByLower[low]; ok {
				pkIdxInCols[i] = pos
			} else {
				pkIdxInCols[i] = -1
			}
		}

		fkParents := extractFKParentNames(ts)
		plan := compiledTablePatchPlan{
			schemaName: ts.Schema,
			tableName:  ts.Name,
			columns:    realCols,
			pkCols:     realPKCols,
			pkIdx:      pkIdxInCols,
			hasSelfFK:  tableHasSelfFK(ts),
			fkParents:  fkParents,
		}

		for rIdx, rowItem := range tp.Rows {
			kind := strings.ToLower(strings.TrimSpace(rowItem.Kind))
			pkVals := coerceRowSlice(rowItem.KeyValues, pkDefs)
			if len(pkVals) != len(realPKCols) {
				fallbackSrc := rowItem.RowValues
				if len(fallbackSrc) == 0 {
					fallbackSrc = rowItem.TargetRow
				}
				pkVals = make([]core.Value, len(realPKCols))
				for i, pos := range pkIdxInCols {
					if pos >= 0 && pos < len(fallbackSrc) {
						pkVals[i] = pipeline.CoerceWireValueToCore(fallbackSrc[pos], pkDefs[i])
					} else {
						pkVals[i] = core.NullValue()
					}
				}
			}

			switch kind {
			case "insert":
				if len(rowItem.RowValues) != len(realCols) {
					warnings = append(warnings, fmt.Sprintf("表 %s 第 %d 条新增行字段数与列定义不匹配，已跳过", ts.Name, rIdx+1))
					continue
				}
				vals := coerceRowSlice(rowItem.RowValues, colDefs)
				insPKVals := make([]core.Value, len(realPKCols))
				for i, pos := range pkIdxInCols {
					if pos >= 0 && pos < len(vals) {
						insPKVals[i] = vals[pos]
					} else {
						insPKVals[i] = pkVals[i]
					}
				}
				pr := BuildInsertPatchRecordWithPK(0, vals, insPKVals)
				plan.insUpdItems = append(plan.insUpdItems, dmlExecItem{
					schema:    ts.Schema,
					table:     ts.Name,
					kind:      "insert",
					columns:   realCols,
					pkCols:    realPKCols,
					singleSQL: buildInsertDML(dstSess.Dialect, ts.Schema, ts.Name, realCols, vals),
					insertRow: vals,
					patchRec:  &pr,
					undoSQL:   buildDeleteDML(dstSess.Dialect, ts.Schema, ts.Name, realPKCols, insPKVals),
				})
				plan.insCount++

			case "update":
				if len(rowItem.RowValues) != len(realCols) {
					warnings = append(warnings, fmt.Sprintf("表 %s 第 %d 条变更行字段数与列定义不匹配，已跳过", ts.Name, rIdx+1))
					continue
				}
				vals := coerceRowSlice(rowItem.RowValues, colDefs)
				changedIdx := make([]int, 0, len(rowItem.ChangedColumns))
				seenCh := make(map[int]bool)
				for _, cn := range rowItem.ChangedColumns {
					if pos, ok := colPosByLower[strings.ToLower(strings.TrimSpace(cn))]; ok && !seenCh[pos] {
						seenCh[pos] = true
						changedIdx = append(changedIdx, pos)
					}
				}
				if len(changedIdx) == 0 {
					warnings = append(warnings, fmt.Sprintf("表 %s 第 %d 条变更行无待更新列，已跳过", ts.Name, rIdx+1))
					continue
				}
				var undoSQL string
				var oldVals []core.Value
				if len(rowItem.TargetRow) == len(realCols) {
					oldVals = coerceRowSlice(rowItem.TargetRow, colDefs)
					undoSQL = buildUpdateDMLWithPKVals(dstSess.Dialect, ts.Schema, ts.Name, realCols, realPKCols, pkVals, changedIdx, oldVals)
				}
				pr := BuildUpdatePatchRecord(0, pkVals, changedIdx, oldVals, vals)
				plan.insUpdItems = append(plan.insUpdItems, dmlExecItem{
					schema:    ts.Schema,
					table:     ts.Name,
					kind:      "update",
					columns:   realCols,
					pkCols:    realPKCols,
					singleSQL: buildUpdateDMLWithPKVals(dstSess.Dialect, ts.Schema, ts.Name, realCols, realPKCols, pkVals, changedIdx, vals),
					patchRec:  &pr,
					undoSQL:   undoSQL,
				})
				plan.updCount++

			case "delete":
				var undoSQL string
				var oldVals []core.Value
				if len(rowItem.TargetRow) == len(realCols) {
					oldVals = coerceRowSlice(rowItem.TargetRow, colDefs)
					undoSQL = buildInsertDML(dstSess.Dialect, ts.Schema, ts.Name, realCols, oldVals)
				}
				var spk *core.Value
				if len(pkVals) == 1 && pkVals[0].Kind != core.KindNull {
					v := pkVals[0]
					spk = &v
				}
				pr := BuildDeletePatchRecord(0, pkVals, oldVals)
				plan.delItems = append(plan.delItems, dmlExecItem{
					schema:      ts.Schema,
					table:       ts.Name,
					kind:        "delete",
					columns:     realCols,
					pkCols:      realPKCols,
					singleSQL:   buildDeleteDML(dstSess.Dialect, ts.Schema, ts.Name, realPKCols, pkVals),
					singlePKVal: spk,
					patchRec:    &pr,
					undoSQL:     undoSQL,
				})
				plan.delCount++

			default:
				warnings = append(warnings, fmt.Sprintf("表 %s 忽略未知动作类型: %q", ts.Name, rowItem.Kind))
			}
		}

		compiledByLower[strings.ToLower(ts.Name)] = plan
	}

	// 按目标库外键依赖拓扑排序（保留 hasCycle 标记，启用跨表循环外键多轮收敛）
	orderedSchemas, hasCycle := pipeline.TopoSortTables(schemas)
	orderedPlans := make([]compiledTablePatchPlan, 0, len(orderedSchemas))
	seen := make(map[string]bool, len(orderedSchemas))
	for _, ts := range orderedSchemas {
		low := strings.ToLower(ts.Name)
		if p, ok := compiledByLower[low]; ok && !seen[low] {
			seen[low] = true
			orderedPlans = append(orderedPlans, p)
		}
	}
	return orderedPlans, hasCycle, warnings, nil
}

func extractFKParentNames(ts *catalog.TableSchema) []string {
	if ts == nil || len(ts.ForeignKeys) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]string, 0, len(ts.ForeignKeys))
	for _, fk := range ts.ForeignKeys {
		ref := strings.TrimSpace(fk.RefTable)
		if ref == "" || strings.EqualFold(ref, ts.Name) {
			continue
		}
		low := strings.ToLower(ref)
		if !seen[low] {
			seen[low] = true
			out = append(out, ref)
		}
	}
	return out
}

func coerceRowSlice(raw []any, defs []catalog.ColumnDef) []core.Value {
	if len(raw) == 0 {
		return nil
	}
	out := make([]core.Value, len(raw))
	for i, rv := range raw {
		var def catalog.ColumnDef
		if i < len(defs) {
			def = defs[i]
		}
		out[i] = pipeline.CoerceWireValueToCore(rv, def)
	}
	return out
}

func buildUpdateDMLWithPKVals(
	d core.DialectId,
	schema, table string,
	cols, pkCols []string,
	pkVals []core.Value,
	changedIdx []int,
	newRow []core.Value,
) string {
	tblRef := quoteTableForDialect(schema, table, d)
	sets := make([]string, len(changedIdx))
	for i, ci := range changedIdx {
		sets[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(cols[ci], d, core.QuoteAlways), pipeline.FormatValueSQLLiteral(newRow[ci], d))
	}
	conds := make([]string, len(pkCols))
	for i, pk := range pkCols {
		v := pkVals[i]
		if v.Kind == core.KindNull {
			conds[i] = fmt.Sprintf("%s IS NULL", dialect.QuoteIdent(pk, d, core.QuoteAlways))
		} else {
			conds[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(pk, d, core.QuoteAlways), pipeline.FormatValueSQLLiteral(v, d))
		}
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s", tblRef, strings.Join(sets, ", "), strings.Join(conds, " AND "))
}
