package compare

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"dbstudio/internal/catalog"
	"dbstudio/internal/core"
	"dbstudio/internal/dialect"
	"dbstudio/internal/driver"
	"dbstudio/internal/job"
	"dbstudio/internal/pipeline"
	"dbstudio/internal/session"
)

// DataCompareRequest 第 1 步数据比对请求（单表或多表主键有序流式归并比对，支持异构宽松语义、逐表过滤与列变换）
type DataCompareRequest struct {
	Source      EndpointRef                    `json:"source"`
	Target      EndpointRef                    `json:"target"`
	Tables      []string                       `json:"tables,omitempty"`
	MaxDiffRows int                            `json:"max_diff_rows,omitempty"` // 每张表返回到前端的差异明细预览上限（默认 500，最大 5000）
	Options     CompareOptions                 `json:"options,omitempty"`
	TableRules  []TableSyncRule                `json:"table_rules,omitempty"`
	Transforms  []pipeline.ColumnTransformRule `json:"transforms,omitempty"`
}

// DataRowDiff 单行数据差异详情（供前端单元格级高亮展示与审阅）
type DataRowDiff struct {
	Kind           string   `json:"kind" enum:"insert,update,delete"`
	KeyValues      []any    `json:"key_values" nullable:"false"`
	SourceRow      []any    `json:"source_row,omitempty"`
	TargetRow      []any    `json:"target_row,omitempty"`
	ChangedColumns []string `json:"changed_columns" nullable:"false"`
	PreviewSQL     string   `json:"preview_sql,omitempty"`
}

// DataTableDiff 单表数据比对统计与差异明细
type DataTableDiff struct {
	Table              string        `json:"table"`
	SyncMode           string        `json:"sync_mode,omitempty"`
	PrimaryKey         []string      `json:"primary_key" nullable:"false"`
	CommonColumns      []string      `json:"common_columns" nullable:"false"`
	IgnoredColumns     []string      `json:"ignored_columns" nullable:"false"`
	SourceRows         int64         `json:"source_rows"`
	TargetRows         int64         `json:"target_rows"`
	IdenticalRows      int64         `json:"identical_rows"`
	InsertCount        int64         `json:"insert_count"`
	UpdateCount        int64         `json:"update_count"`
	DeleteCount        int64         `json:"delete_count"`
	TargetOnlyRetained int64         `json:"target_only_retained"`
	AppliedTransforms  int           `json:"applied_transforms"`
	Truncated          bool          `json:"truncated"`
	SkippedReason      string        `json:"skipped_reason,omitempty"`
	Diffs              []DataRowDiff `json:"diffs" nullable:"false"`
}

// DataCompareReport 数据比对总报告
type DataCompareReport struct {
	SourceDialect string          `json:"source_dialect"`
	TargetDialect string          `json:"target_dialect"`
	Tables        []DataTableDiff `json:"tables" nullable:"false"`
	TotalInsert   int64           `json:"total_insert"`
	TotalUpdate   int64           `json:"total_update"`
	TotalDelete   int64           `json:"total_delete"`
	DurationMs    int64           `json:"duration_ms"`
}

// DataSyncRequest 第 2 步数据同步请求（用于预览 DML 脚本或提交后台流式增量同步任务）
type DataSyncRequest struct {
	Source           EndpointRef                    `json:"source"`
	Target           EndpointRef                    `json:"target"`
	Tables           []string                       `json:"tables"`
	IncludeInsert    bool                           `json:"include_insert"`
	IncludeUpdate    bool                           `json:"include_update"`
	IncludeDelete    bool                           `json:"include_delete"`
	MaxPreviewSQL    int                            `json:"max_preview_sql,omitempty"` // 预览脚本最大语句数（默认 1000）
	SkipErrors       bool                           `json:"skip_errors,omitempty"`
	Options          CompareOptions                 `json:"options,omitempty"`
	TableRules       []TableSyncRule                `json:"table_rules,omitempty"`
	Transforms       []pipeline.ColumnTransformRule `json:"transforms,omitempty"`
	DisableFKChecks  bool                           `json:"disable_fk_checks,omitempty"`
	BackupBeforeSync bool                           `json:"backup_before_sync,omitempty"`
	PostSQL          string                         `json:"post_sql,omitempty"`
}

// DataSyncPreviewResult 同步 DML 脚本预览结果
type DataSyncPreviewResult struct {
	Statements []string `json:"statements" nullable:"false"`
	TotalCount int      `json:"total_count"`
	Truncated  bool     `json:"truncated"`
	Warnings   []string `json:"warnings" nullable:"false"`
}

// tableComparePlan 解析好双端公共列、主键索引、逐表增量策略与列变换器的表比对执行计划
type tableComparePlan struct {
	tableName   string
	syncMode    string
	sourceWhere string
	targetWhere string
	srcSchema   catalog.TableSchema
	dstSchema   catalog.TableSchema
	pkCols      []string
	commonCols  []string
	ignoredCols []string
	pkIdxInCols []int // 主键在 commonCols 中的位置索引
	nonPKIdx    []int // 非主键且未被忽略的列在 commonCols 中的位置索引
	transforms  *pipeline.CompiledRowTransforms
	hasSelfFK   bool
}

func (p tableComparePlan) applyTransformsForWrite(srcRow []core.Value, opts CompareOptions) []core.Value {
	if opts.ApplyTransformsBeforeCompare || p.transforms == nil || p.transforms.RuleCount() == 0 {
		return srcRow
	}
	return p.transforms.ApplyRow(srcRow)
}

func hasAnyActiveSyncAction(req DataSyncRequest) bool {
	if req.IncludeInsert || req.IncludeUpdate || req.IncludeDelete {
		return true
	}
	for _, r := range req.TableRules {
		m := strings.ToLower(strings.TrimSpace(r.SyncMode))
		if m == "insert_only" || m == "upsert" || m == "full_sync" {
			return true
		}
	}
	return false
}

// CompareData 第 1 步：流式主键有序归并比对单表或多表数据（O(1) 窗口内存）
func (s *Service) CompareData(ctx context.Context, req DataCompareRequest) (*DataCompareReport, error) {
	start := time.Now()
	maxDiff := req.MaxDiffRows
	if maxDiff <= 0 {
		maxDiff = 500
	}
	if maxDiff > 5000 {
		maxDiff = 5000
	}

	srcSess, closeSrc, err := s.openEphemeral(ctx, req.Source)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "连接源库失败: "+err.Error(), err)
	}
	defer closeSrc()

	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "连接目标库失败: "+err.Error(), err)
	}
	defer closeDst()

	plans, skipped, err := s.buildDataComparePlans(ctx, srcSess, dstSess, req.Source.Schema, req.Target.Schema, req.Tables, req.TableRules, req.Transforms)
	if err != nil {
		return nil, err
	}

	report := &DataCompareReport{
		SourceDialect: string(srcSess.Dialect),
		TargetDialect: string(dstSess.Dialect),
		Tables:        make([]DataTableDiff, 0, len(plans)+len(skipped)),
	}
	report.Tables = append(report.Tables, skipped...)

	for _, p := range plans {
		td := DataTableDiff{
			Table:             p.tableName,
			SyncMode:          p.syncMode,
			PrimaryKey:        p.pkCols,
			CommonColumns:     p.commonCols,
			IgnoredColumns:    p.ignoredCols,
			AppliedTransforms: p.transforms.RuleCount(),
			Diffs:             []DataRowDiff{},
		}
		err = s.streamMergeTableDiff(ctx, srcSess, dstSess, p, req.Options, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
			switch kind {
			case "identical":
				td.SourceRows++
				td.TargetRows++
				td.IdenticalRows++
			case "insert":
				td.SourceRows++
				td.InsertCount++
				if len(td.Diffs) < maxDiff {
					writeVals := p.applyTransformsForWrite(srcRow, req.Options)
					td.Diffs = append(td.Diffs, DataRowDiff{
						Kind:           "insert",
						KeyValues:      extractWireValues(srcRow, p.pkIdxInCols),
						SourceRow:      rowToWireJSON(writeVals),
						ChangedColumns: p.commonCols,
						PreviewSQL:     buildInsertDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, writeVals),
					})
				} else {
					td.Truncated = true
				}
			case "delete":
				td.TargetRows++
				td.DeleteCount++
				if p.syncMode != "full_sync" {
					td.TargetOnlyRetained++
				}
				if len(td.Diffs) < maxDiff {
					td.Diffs = append(td.Diffs, DataRowDiff{
						Kind:           "delete",
						KeyValues:      extractWireValues(dstRow, p.pkIdxInCols),
						TargetRow:      rowToWireJSON(dstRow),
						ChangedColumns: []string{},
						PreviewSQL:     buildDeleteDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.pkCols, extractValues(dstRow, p.pkIdxInCols)),
					})
				} else {
					td.Truncated = true
				}
			case "update":
				td.SourceRows++
				td.TargetRows++
				td.UpdateCount++
				if len(td.Diffs) < maxDiff {
					changedNames := make([]string, len(changedIdx))
					for i, ci := range changedIdx {
						changedNames[i] = p.commonCols[ci]
					}
					writeVals := p.applyTransformsForWrite(srcRow, req.Options)
					td.Diffs = append(td.Diffs, DataRowDiff{
						Kind:           "update",
						KeyValues:      extractWireValues(srcRow, p.pkIdxInCols),
						SourceRow:      rowToWireJSON(writeVals),
						TargetRow:      rowToWireJSON(dstRow),
						ChangedColumns: changedNames,
						PreviewSQL:     buildUpdateDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, p.pkCols, p.pkIdxInCols, changedIdx, writeVals),
					})
				} else {
					td.Truncated = true
				}
			}
			return nil
		})
		if err != nil {
			td.SkippedReason = "比对中断: " + err.Error()
		}
		report.TotalInsert += td.InsertCount
		report.TotalUpdate += td.UpdateCount
		report.TotalDelete += td.DeleteCount
		report.Tables = append(report.Tables, td)
	}

	report.DurationMs = time.Since(start).Milliseconds()
	return report, nil
}

// PreviewDataSyncSQL 生成勾选表与逐表策略生效的同步 DML 脚本预览（供用户复制到编辑器审查）
func (s *Service) PreviewDataSyncSQL(ctx context.Context, req DataSyncRequest) (*DataSyncPreviewResult, error) {
	maxStmts := req.MaxPreviewSQL
	if maxStmts <= 0 {
		maxStmts = 1000
	}
	if maxStmts > 10000 {
		maxStmts = 10000
	}
	if !hasAnyActiveSyncAction(req) {
		return &DataSyncPreviewResult{Statements: []string{}, Warnings: []string{"未勾选任何同步动作（新增/修改/删除）"}}, nil
	}

	srcSess, closeSrc, err := s.openEphemeral(ctx, req.Source)
	if err != nil {
		return nil, err
	}
	defer closeSrc()
	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	defer closeDst()

	plans, skipped, err := s.buildDataComparePlans(ctx, srcSess, dstSess, req.Source.Schema, req.Target.Schema, req.Tables, req.TableRules, req.Transforms)
	if err != nil {
		return nil, err
	}

	res := &DataSyncPreviewResult{
		Statements: []string{},
		Warnings:   []string{},
	}
	for _, sk := range skipped {
		res.Warnings = append(res.Warnings, fmt.Sprintf("跳过表 %s：%s", sk.Table, sk.SkippedReason))
	}

	// 插入/更新按外键主表优先顺序；删除按子表优先逆序
	var deleteStmts []string
	for _, p := range plans {
		doIns, doUpd, doDel, isSkip := resolveTableSyncFlags(p.syncMode, req.IncludeInsert, req.IncludeUpdate, req.IncludeDelete)
		if isSkip || (!doIns && !doUpd && !doDel) {
			continue
		}
		_ = s.streamMergeTableDiff(ctx, srcSess, dstSess, p, req.Options, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
			switch kind {
			case "insert":
				if doIns {
					res.TotalCount++
					if len(res.Statements) < maxStmts {
						writeVals := p.applyTransformsForWrite(srcRow, req.Options)
						res.Statements = append(res.Statements, buildInsertDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, writeVals))
					} else {
						res.Truncated = true
					}
				}
			case "update":
				if doUpd {
					res.TotalCount++
					if len(res.Statements) < maxStmts {
						writeVals := p.applyTransformsForWrite(srcRow, req.Options)
						res.Statements = append(res.Statements, buildUpdateDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, p.pkCols, p.pkIdxInCols, changedIdx, writeVals))
					} else {
						res.Truncated = true
					}
				}
			case "delete":
				if doDel {
					res.TotalCount++
					if len(res.Statements)+len(deleteStmts) < maxStmts {
						deleteStmts = append(deleteStmts, buildDeleteDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.pkCols, extractValues(dstRow, p.pkIdxInCols)))
					} else {
						res.Truncated = true
					}
				}
			}
			return nil
		})
	}
	// 将删除语句反转（子表先删、主表后删）追加到末尾
	for i := len(deleteStmts) - 1; i >= 0; i-- {
		if len(res.Statements) < maxStmts {
			res.Statements = append(res.Statements, deleteStmts[i])
		} else {
			res.Truncated = true
		}
	}
	return res, nil
}

// StartDataSyncJob 将数据差异同步提交到 Job Center 后台流式执行（支持前置 .dbbak 备份、逐表策略、列变换、自引用外键多轮收敛、后置 SQL 与结构化审计摘要）
func (s *Service) StartDataSyncJob(req DataSyncRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if strings.TrimSpace(req.Source.ConnID) == "" || strings.TrimSpace(req.Target.ConnID) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "必须指定源连接与目标连接", nil)
	}
	if !hasAnyActiveSyncAction(req) {
		return job.Record{}, core.NewError(core.CodeBadRequest, "至少需要勾选一项同步动作（新增/修改/删除）或配置有效表策略", nil)
	}

	title := "数据比对同步"
	if len(req.Tables) == 1 {
		title = "数据同步 · " + req.Tables[0]
	} else if len(req.Tables) > 1 {
		title = fmt.Sprintf("数据同步 · %d 张表", len(req.Tables))
	}

	rec := s.jobs.Submit(job.KindDataSync, title, func(ctx context.Context, rep *job.Reporter) error {
		jobStart := time.Now()
		rep.SetStage("建立源端与目标端独立同步连接")
		srcSess, closeSrc, err := s.openEphemeral(ctx, req.Source)
		if err != nil {
			return err
		}
		defer closeSrc()
		dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
		if err != nil {
			return err
		}
		defer closeDst()

		writeSess, closeWrite, err := s.openEphemeral(ctx, req.Target)
		if err != nil {
			return err
		}
		defer closeWrite()

		plans, skipped, err := s.buildDataComparePlans(ctx, srcSess, dstSess, req.Source.Schema, req.Target.Schema, req.Tables, req.TableRules, req.Transforms)
		if err != nil {
			return err
		}

		audit := job.AuditSummary{
			SourceDialect: string(srcSess.Dialect),
			TargetDialect: string(dstSess.Dialect),
			Tables:        make([]job.TableSyncAudit, 0, len(plans)+len(skipped)),
			PostSQL:       []job.PostSQLAudit{},
		}
		for _, sk := range skipped {
			rep.Warn(fmt.Sprintf("跳过表 %s：%s", sk.Table, sk.SkippedReason))
			audit.Tables = append(audit.Tables, job.TableSyncAudit{
				Table:    sk.Table,
				SyncMode: sk.SyncMode,
				Status:   "skipped",
				Message:  sk.SkippedReason,
			})
		}
		if len(plans) == 0 {
			audit.DurationMs = time.Since(jobStart).Milliseconds()
			rep.SetAuditSummary(&audit)
			rep.Log("没有可同步的具主键公共表")
			return nil
		}

		// 可选：同步前自动对目标涉及表执行 .dbbak 备份，作为割接回滚保险丝
		if req.BackupBeforeSync {
			if s.pipeline == nil {
				rep.Warn("未注入数据搬运引擎，无法执行同步前自动备份")
			} else {
				bakTables := make([]string, 0, len(plans))
				for _, p := range plans {
					doIns, doUpd, doDel, isSkip := resolveTableSyncFlags(p.syncMode, req.IncludeInsert, req.IncludeUpdate, req.IncludeDelete)
					if !isSkip && (doIns || doUpd || doDel) {
						bakTables = append(bakTables, p.dstSchema.Name)
					}
				}
				if len(bakTables) > 0 {
					rep.SetStage(fmt.Sprintf("同步前自动备份目标库 %d 张表 (.dbbak)", len(bakTables)))
					bakPath, bakName, bErr := s.pipeline.RunBackupToArtifact(ctx, pipeline.BackupRequest{
						ConnID:             req.Target.ConnID,
						Database:           req.Target.Database,
						Schema:             req.Target.Schema,
						Tables:             bakTables,
						ConsistentSnapshot: true,
					}, rep, "pre_sync_backup")
					if bErr != nil {
						return core.NewError(core.CodeInternal, "同步前自动备份目标表失败，已中止同步以保护目标库", bErr)
					}
					audit.BackupArtifact = bakName
					rep.SetArtifact(bakPath, bakName)
					rep.Log("已完成同步前目标库备份：%s", bakName)
				}
			}
		}

		// 可选：在目标写入连接上临时关闭外键检查（兼容自引用/循环外键）
		restoreFK := func() {}
		if req.DisableFKChecks {
			_ = s.sessions.WithConn(ctx, writeSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
				restoreFK = pipeline.ToggleSessionFKChecks(ctx, conn, writeSess.Dialect, true, rep)
				return nil
			})
			defer func() {
				_ = s.sessions.WithConn(context.Background(), writeSess.SessionID, func(_ driver.Conn, _ session.SessionSummary) error {
					restoreFK()
					return nil
				})
			}()
		}

		rep.SetTables(0, len(plans))
		var totalApplied int64
		auditByTable := make(map[string]*job.TableSyncAudit, len(plans))
		for _, p := range plans {
			mode := p.syncMode
			if mode == "" {
				mode = "global"
			}
			audit.Tables = append(audit.Tables, job.TableSyncAudit{
				Table:    p.tableName,
				SyncMode: mode,
				Status:   "ok",
			})
			auditByTable[strings.ToLower(p.tableName)] = &audit.Tables[len(audit.Tables)-1]
		}

		// 第 1 阶段：按外键主表优先顺序流式执行 INSERT / UPDATE（同时统计并行期保留的目标独有行）
		needDeletePlans := make([]tableComparePlan, 0)
		for idx, p := range plans {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			doIns, doUpd, doDel, isSkip := resolveTableSyncFlags(p.syncMode, req.IncludeInsert, req.IncludeUpdate, req.IncludeDelete)
			ta := auditByTable[strings.ToLower(p.tableName)]
			if isSkip || (!doIns && !doUpd && !doDel) {
				ta.Status = "skipped"
				ta.Message = "当前表策略未启用任何写入动作"
				rep.SetTables(idx+1, len(plans))
				continue
			}
			if doDel {
				needDeletePlans = append(needDeletePlans, p)
			}
			if !doIns && !doUpd {
				continue
			}

			tStart := time.Now()
			rep.SetStage(fmt.Sprintf("同步新增/变更 (%d/%d): %s", idx+1, len(plans), p.tableName))
			var batch []string
			var deferredSelfFK []string
			var insCnt, updCnt, retainedCnt, failedCnt int64

			flushBatch := func() error {
				if len(batch) == 0 {
					return nil
				}
				n, f, retryable, fErr := s.execDMLBatchEnhanced(ctx, writeSess.SessionID, writeSess.Dialect, batch, req.SkipErrors, p.hasSelfFK && !req.DisableFKChecks, rep)
				batch = batch[:0]
				totalApplied += n
				failedCnt += f
				if len(retryable) > 0 {
					deferredSelfFK = append(deferredSelfFK, retryable...)
				}
				rep.SetRows(totalApplied, 0)
				return fErr
			}

			mErr := s.streamMergeTableDiff(ctx, srcSess, dstSess, p, req.Options, func(kind string, srcRow, _ []core.Value, changedIdx []int) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				switch kind {
				case "insert":
					if doIns {
						writeVals := p.applyTransformsForWrite(srcRow, req.Options)
						batch = append(batch, buildInsertDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, writeVals))
						insCnt++
					}
				case "update":
					if doUpd {
						writeVals := p.applyTransformsForWrite(srcRow, req.Options)
						batch = append(batch, buildUpdateDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, p.pkCols, p.pkIdxInCols, changedIdx, writeVals))
						updCnt++
					}
				case "delete":
					if !doDel {
						retainedCnt++
					}
				}
				if len(batch) >= 200 {
					return flushBatch()
				}
				return nil
			})
			if mErr != nil {
				ta.Status = "failed"
				ta.Message = mErr.Error()
				audit.DurationMs = time.Since(jobStart).Milliseconds()
				rep.SetAuditSummary(&audit)
				return mErr
			}
			if err := flushBatch(); err != nil {
				ta.Status = "failed"
				ta.Message = err.Error()
				audit.DurationMs = time.Since(jobStart).Milliseconds()
				rep.SetAuditSummary(&audit)
				return err
			}

			// 自引用外键多轮收敛重试（例如树形 Department.ParentId -> Department.Id 父子节点乱序插入）
			if len(deferredSelfFK) > 0 {
				rep.Log("表 %s 检测到自引用外键约束，启动多轮依赖收敛重试（待重试 %d 条）", p.tableName, len(deferredSelfFK))
				pending := deferredSelfFK
				for round := 1; round <= 5 && len(pending) > 0; round++ {
					n, _, nextPending, rErr := s.execDMLBatchEnhanced(ctx, writeSess.SessionID, writeSess.Dialect, pending, req.SkipErrors, true, rep)
					totalApplied += n
					if rErr != nil {
						return rErr
					}
					if len(nextPending) == len(pending) {
						// 本轮无收敛，按 skipErrors 处理或报错
						if !req.SkipErrors {
							return core.NewError(core.CodeDBServer, fmt.Sprintf("表 %s 自引用外键多轮重试仍剩 %d 条无法满足约束（建议开启「临时关闭外键检查」）", p.tableName, len(nextPending)), nil)
						}
						failedCnt += int64(len(nextPending))
						rep.Warn(fmt.Sprintf("表 %s 自引用外键重试未收敛，跳过 %d 条记录", p.tableName, len(nextPending)))
						break
					}
					pending = nextPending
				}
			}

			ta.InsertCount = insCnt
			ta.UpdateCount = updCnt
			ta.TargetRetained = retainedCnt
			ta.FailedCount = failedCnt
			ta.DurationMs += time.Since(tStart).Milliseconds()
			audit.TotalInserted += insCnt
			audit.TotalUpdated += updCnt
			audit.TotalRetained += retainedCnt
			audit.TotalFailed += failedCnt

			rep.Log("表 %s：新增 %d 行，更新 %d 行，目标独有保留 %d 行（失败 %d 行）", p.tableName, insCnt, updCnt, retainedCnt, failedCnt)
			if len(needDeletePlans) == 0 {
				rep.SetTables(idx+1, len(plans))
			}
		}

		// 第 2 阶段：对显式允许 DELETE 的表按外键子表优先（逆序）流式执行 DELETE
		if len(needDeletePlans) > 0 {
			for i := len(needDeletePlans) - 1; i >= 0; i-- {
				p := needDeletePlans[i]
				if ctx.Err() != nil {
					return ctx.Err()
				}
				tStart := time.Now()
				ta := auditByTable[strings.ToLower(p.tableName)]
				doneIdx := len(needDeletePlans) - i
				rep.SetStage(fmt.Sprintf("同步删除多余行 (%d/%d): %s", doneIdx, len(needDeletePlans), p.tableName))
				var batch []string
				var delCnt, failedCnt int64
				flushBatch := func() error {
					if len(batch) == 0 {
						return nil
					}
					n, f, _, fErr := s.execDMLBatchEnhanced(ctx, writeSess.SessionID, writeSess.Dialect, batch, req.SkipErrors, false, rep)
					batch = batch[:0]
					totalApplied += n
					failedCnt += f
					rep.SetRows(totalApplied, 0)
					return fErr
				}

				mErr := s.streamMergeTableDiff(ctx, srcSess, dstSess, p, req.Options, func(kind string, _, dstRow []core.Value, _ []int) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if kind == "delete" {
						batch = append(batch, buildDeleteDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.pkCols, extractValues(dstRow, p.pkIdxInCols)))
						delCnt++
						if len(batch) >= 200 {
							return flushBatch()
						}
					}
					return nil
				})
				if mErr != nil {
					ta.Status = "failed"
					ta.Message = mErr.Error()
					audit.DurationMs = time.Since(jobStart).Milliseconds()
					rep.SetAuditSummary(&audit)
					return mErr
				}
				if err := flushBatch(); err != nil {
					ta.Status = "failed"
					ta.Message = err.Error()
					audit.DurationMs = time.Since(jobStart).Milliseconds()
					rep.SetAuditSummary(&audit)
					return err
				}
				ta.DeleteCount = delCnt
				ta.FailedCount += failedCnt
				ta.DurationMs += time.Since(tStart).Milliseconds()
				audit.TotalDeleted += delCnt
				audit.TotalFailed += failedCnt
				rep.Log("表 %s：删除目标多余 %d 行", p.tableName, delCnt)
				rep.SetTables(doneIdx, len(needDeletePlans))
			}
		}

		// 第 3 阶段：执行后置 SQL 钩子（如重置序列 setval / VACUUM ANALYZE）
		if strings.TrimSpace(req.PostSQL) != "" {
			rep.SetStage("执行后置 SQL 钩子")
			var postAudits []job.PostSQLAudit
			pErr := s.sessions.WithConn(ctx, writeSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
				var e error
				postAudits, e = pipeline.ExecPostSQLHooks(ctx, conn, req.PostSQL, req.SkipErrors, rep)
				return e
			})
			audit.PostSQL = postAudits
			if pErr != nil {
				audit.DurationMs = time.Since(jobStart).Milliseconds()
				rep.SetAuditSummary(&audit)
				return pErr
			}
		}

		audit.DurationMs = time.Since(jobStart).Milliseconds()
		rep.SetAuditSummary(&audit)
		return nil
	})
	return rec, nil
}

func (s *Service) execDMLBatchEnhanced(
	ctx context.Context,
	sessionID string,
	dial core.DialectId,
	stmts []string,
	skipErrors bool,
	deferOnSelfFK bool,
	rep *job.Reporter,
) (applied int64, failed int64, retryable []string, err error) {
	err = s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		beginSQL := "BEGIN"
		if dial.Family() == core.FamilyTSQL {
			beginSQL = "BEGIN TRANSACTION"
		}
		inTx := false
		if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
			inTx = true
		}
		for _, st := range stmts {
			if _, e := conn.ExecPlain(ctx, st); e != nil {
				if dial.Family() == core.FamilyPGLike && inTx {
					_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
					if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
						inTx = true
					} else {
						inTx = false
					}
				}
				if deferOnSelfFK {
					retryable = append(retryable, st)
					continue
				}
				if !skipErrors {
					if inTx {
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
					}
					return e
				}
				failed++
				rep.Warn(fmt.Sprintf("跳过失败 DML：%v", e))
				continue
			}
			applied++
		}
		if inTx {
			if _, cErr := conn.ExecPlain(ctx, "COMMIT"); cErr != nil {
				return cErr
			}
		}
		return nil
	})
	return applied, failed, retryable, err
}

func (s *Service) buildDataComparePlans(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	srcSchema, dstSchema string,
	requestedTables []string,
	tableRules []TableSyncRule,
	transforms []pipeline.ColumnTransformRule,
) (plans []tableComparePlan, skipped []DataTableDiff, err error) {
	srcList, err := s.catalog.ListTables(ctx, srcSess.SessionID, srcSchema)
	if err != nil {
		return nil, nil, err
	}
	dstList, err := s.catalog.ListTables(ctx, dstSess.SessionID, dstSchema)
	if err != nil {
		return nil, nil, err
	}

	ruleMap := resolveTableRuleMap(tableRules)

	srcMap := make(map[string]string)
	for _, t := range srcList {
		if t.Kind == catalog.KindTable {
			srcMap[strings.ToLower(t.Name)] = t.Name
		}
	}
	dstMap := make(map[string]string)
	for _, t := range dstList {
		if t.Kind == catalog.KindTable {
			dstMap[strings.ToLower(t.Name)] = t.Name
		}
	}

	targetNames := make([]string, 0)
	if len(requestedTables) > 0 {
		for _, n := range requestedTables {
			if trimmed := strings.TrimSpace(n); trimmed != "" {
				targetNames = append(targetNames, trimmed)
			}
		}
	} else {
		for k, name := range srcMap {
			if _, ok := dstMap[k]; ok {
				targetNames = append(targetNames, name)
			}
		}
		sort.Strings(targetNames)
	}

	rawSchemas := make([]catalog.TableSchema, 0, len(targetNames))
	planByLower := make(map[string]tableComparePlan, len(targetNames))

	for _, name := range targetNames {
		low := strings.ToLower(name)
		rule := ruleMap[low]
		if strings.EqualFold(strings.TrimSpace(rule.SyncMode), "skip") {
			skipped = append(skipped, DataTableDiff{
				Table:          name,
				SyncMode:       "skip",
				PrimaryKey:     []string{},
				CommonColumns:  []string{},
				IgnoredColumns: []string{},
				SkippedReason:  "已按表策略锁定跳过 (skip)",
				Diffs:          []DataRowDiff{},
			})
			continue
		}

		// 校验按表增量过滤条件 WHERE 片段（严防分号与注释注入）
		srcWhere := cleanWherePrefix(rule.SourceWhere)
		if srcWhere != "" {
			if vErr := pipeline.ValidateSQLFragment(srcWhere, fmt.Sprintf("表 %s 源端过滤条件", name)); vErr != nil {
				return nil, nil, vErr
			}
		}
		dstWhere := cleanWherePrefix(rule.TargetWhere)
		if dstWhere != "" {
			if vErr := pipeline.ValidateSQLFragment(dstWhere, fmt.Sprintf("表 %s 目标端过滤条件", name)); vErr != nil {
				return nil, nil, vErr
			}
		}

		sName, sOK := srcMap[low]
		dName, dOK := dstMap[low]
		if !sOK || !dOK {
			reason := "仅在一端存在，请先执行结构比对建表后再做数据比对"
			skipped = append(skipped, DataTableDiff{
				Table:          name,
				SyncMode:       rule.SyncMode,
				PrimaryKey:     []string{},
				CommonColumns:  []string{},
				IgnoredColumns: []string{},
				SkippedReason:  reason,
				Diffs:          []DataRowDiff{},
			})
			continue
		}

		srcTS, sErr := s.catalog.IntrospectTable(ctx, srcSess.SessionID, srcSchema, sName)
		dstTS, dErr := s.catalog.IntrospectTable(ctx, dstSess.SessionID, dstSchema, dName)
		if sErr != nil || dErr != nil {
			skipped = append(skipped, DataTableDiff{
				Table:          sName,
				SyncMode:       rule.SyncMode,
				PrimaryKey:     []string{},
				CommonColumns:  []string{},
				IgnoredColumns: []string{},
				SkippedReason:  "读取表结构失败",
				Diffs:          []DataRowDiff{},
			})
			continue
		}

		pkCols := srcTS.PrimaryKey
		if len(pkCols) == 0 {
			for _, c := range srcTS.Columns {
				if c.IsPrimaryKey {
					pkCols = append(pkCols, c.Name)
				}
			}
		}
		if len(pkCols) == 0 {
			skipped = append(skipped, DataTableDiff{
				Table:          sName,
				SyncMode:       rule.SyncMode,
				PrimaryKey:     []string{},
				CommonColumns:  []string{},
				IgnoredColumns: []string{},
				SkippedReason:  "表缺少主键约束（为避免全表笛卡尔积内存溢出，数据比对要求具备主键）",
				Diffs:          []DataRowDiff{},
			})
			continue
		}

		dstColSet := make(map[string]string, len(dstTS.Columns))
		for _, c := range dstTS.Columns {
			dstColSet[strings.ToLower(c.Name)] = c.Name
		}

		pkValid := true
		for _, pk := range pkCols {
			if _, ok := dstColSet[strings.ToLower(pk)]; !ok {
				pkValid = false
				break
			}
		}
		if !pkValid {
			skipped = append(skipped, DataTableDiff{
				Table:          sName,
				SyncMode:       rule.SyncMode,
				PrimaryKey:     pkCols,
				CommonColumns:  []string{},
				IgnoredColumns: []string{},
				SkippedReason:  "目标表缺少对应主键列，请先完成结构同步",
				Diffs:          []DataRowDiff{},
			})
			continue
		}

		// 交集公共列
		commonCols := make([]string, 0, len(srcTS.Columns))
		colIndex := make(map[string]int, len(srcTS.Columns))
		for _, c := range srcTS.Columns {
			if _, ok := dstColSet[strings.ToLower(c.Name)]; ok {
				colIndex[strings.ToLower(c.Name)] = len(commonCols)
				commonCols = append(commonCols, c.Name)
			}
		}

		pkIdx := make([]int, len(pkCols))
		pkLookup := make(map[int]bool, len(pkCols))
		for i, pk := range pkCols {
			idx := colIndex[strings.ToLower(pk)]
			pkIdx[i] = idx
			pkLookup[idx] = true
		}

		ignoreSet := make(map[string]bool, len(rule.IgnoreColumns))
		for _, ic := range rule.IgnoreColumns {
			if t := strings.ToLower(strings.TrimSpace(ic)); t != "" {
				ignoreSet[t] = true
			}
		}
		ignoredActual := make([]string, 0, len(ignoreSet))
		nonPK := make([]int, 0, len(commonCols)-len(pkIdx))
		for i, colName := range commonCols {
			if pkLookup[i] {
				continue
			}
			if ignoreSet[strings.ToLower(colName)] {
				ignoredActual = append(ignoredActual, colName)
				continue
			}
			nonPK = append(nonPK, i)
		}

		compiledTx, txErr := pipeline.CompileRowTransforms(sName, commonCols, transforms)
		if txErr != nil {
			return nil, nil, txErr
		}

		hasSelfFK := false
		for _, fk := range dstTS.ForeignKeys {
			if strings.EqualFold(fk.RefTable, dstTS.Name) {
				hasSelfFK = true
				break
			}
		}

		rawSchemas = append(rawSchemas, *srcTS)
		planByLower[low] = tableComparePlan{
			tableName:   sName,
			syncMode:    strings.ToLower(strings.TrimSpace(rule.SyncMode)),
			sourceWhere: srcWhere,
			targetWhere: dstWhere,
			srcSchema:   *srcTS,
			dstSchema:   *dstTS,
			pkCols:      pkCols,
			commonCols:  commonCols,
			ignoredCols: ignoredActual,
			pkIdxInCols: pkIdx,
			nonPKIdx:    nonPK,
			transforms:  compiledTx,
			hasSelfFK:   hasSelfFK,
		}
	}

	// 按外键依赖拓扑排序，保证主表优先于子表
	ordered, _ := pipeline.TopoSortTables(rawSchemas)
	plans = make([]tableComparePlan, 0, len(ordered))
	for _, ts := range ordered {
		if p, ok := planByLower[strings.ToLower(ts.Name)]; ok {
			plans = append(plans, p)
		}
	}
	return plans, skipped, nil
}

func cleanWherePrefix(w string) string {
	w = strings.TrimSpace(w)
	if len(w) >= 6 && strings.EqualFold(w[:6], "where ") {
		w = strings.TrimSpace(w[6:])
	}
	return w
}

// pkStreamReader O(1) 内存流式块读取器，逐行吐出按主键有序排列的游标记录
type pkStreamReader struct {
	cur     driver.Cursor
	buf     [][]core.Value
	pos     int
	exhaust bool
}

func (r *pkStreamReader) next(ctx context.Context) ([]core.Value, bool, error) {
	for r.pos >= len(r.buf) {
		if r.exhaust {
			return nil, false, nil
		}
		chunk, hasMore, err := r.cur.NextChunk(ctx, 500)
		if err != nil {
			return nil, false, err
		}
		r.buf = chunk
		r.pos = 0
		if !hasMore {
			r.exhaust = true
		}
		if len(r.buf) == 0 && r.exhaust {
			return nil, false, nil
		}
	}
	row := r.buf[r.pos]
	r.pos++
	return row, true, nil
}

// streamMergeTableDiff 双端按主键 ORDER BY 流式归并对比，O(1) 内存复杂度（支持按表 WHERE 窗口、比对前源端列变换与异构语义等价）
func (s *Service) streamMergeTableDiff(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	plan tableComparePlan,
	opts CompareOptions,
	emit func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error,
) error {
	srcSQL := buildOrderedSelectSQL(srcSess.Dialect, plan.srcSchema.Schema, plan.srcSchema.Name, plan.commonCols, plan.pkCols, plan.sourceWhere)
	dstSQL := buildOrderedSelectSQL(dstSess.Dialect, plan.dstSchema.Schema, plan.dstSchema.Name, plan.commonCols, plan.pkCols, plan.targetWhere)

	applySrcTransform := func(row []core.Value) []core.Value {
		if opts.ApplyTransformsBeforeCompare && plan.transforms != nil && plan.transforms.RuleCount() > 0 {
			return plan.transforms.ApplyRow(row)
		}
		return row
	}

	return s.sessions.WithConn(ctx, srcSess.SessionID, func(srcConn driver.Conn, _ session.SessionSummary) error {
		srcCur, err := srcConn.Query(ctx, srcSQL)
		if err != nil {
			return err
		}
		defer func() { _ = srcCur.Close() }()

		return s.sessions.WithConn(ctx, dstSess.SessionID, func(dstConn driver.Conn, _ session.SessionSummary) error {
			dstCur, err := dstConn.Query(ctx, dstSQL)
			if err != nil {
				return err
			}
			defer func() { _ = dstCur.Close() }()

			sr := &pkStreamReader{cur: srcCur}
			dr := &pkStreamReader{cur: dstCur}

			sRow, sHas, err := sr.next(ctx)
			if err != nil {
				return err
			}
			if sHas {
				sRow = applySrcTransform(sRow)
			}
			dRow, dHas, err := dr.next(ctx)
			if err != nil {
				return err
			}

			for sHas || dHas {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				switch {
				case sHas && !dHas:
					if err := emit("insert", sRow, nil, nil); err != nil {
						return err
					}
					sRow, sHas, err = sr.next(ctx)
					if err != nil {
						return err
					}
					if sHas {
						sRow = applySrcTransform(sRow)
					}
				case !sHas && dHas:
					if err := emit("delete", nil, dRow, nil); err != nil {
						return err
					}
					dRow, dHas, err = dr.next(ctx)
					if err != nil {
						return err
					}
				default:
					cmp := comparePKTuples(sRow, dRow, plan.pkIdxInCols)
					if cmp < 0 {
						if err := emit("insert", sRow, nil, nil); err != nil {
							return err
						}
						sRow, sHas, err = sr.next(ctx)
						if err != nil {
							return err
						}
						if sHas {
							sRow = applySrcTransform(sRow)
						}
					} else if cmp > 0 {
						if err := emit("delete", nil, dRow, nil); err != nil {
							return err
						}
						dRow, dHas, err = dr.next(ctx)
						if err != nil {
							return err
						}
					} else {
						var changed []int
						for _, ci := range plan.nonPKIdx {
							if !valuesEqualWithOptions(sRow[ci], dRow[ci], opts) {
								changed = append(changed, ci)
							}
						}
						if len(changed) == 0 {
							if err := emit("identical", sRow, dRow, nil); err != nil {
								return err
							}
						} else {
							if err := emit("update", sRow, dRow, changed); err != nil {
								return err
							}
						}
						sRow, sHas, err = sr.next(ctx)
						if err != nil {
							return err
						}
						if sHas {
							sRow = applySrcTransform(sRow)
						}
						dRow, dHas, err = dr.next(ctx)
						if err != nil {
							return err
						}
					}
				}
			}
			return nil
		})
	})
}

func buildOrderedSelectSQL(d core.DialectId, schema, table string, cols, pkCols []string, whereClause string) string {
	tblRef := quoteTableForDialect(schema, table, d)
	qCols := make([]string, len(cols))
	for i, c := range cols {
		qCols[i] = dialect.QuoteIdent(c, d, core.QuoteAuto)
	}
	qPK := make([]string, len(pkCols))
	for i, c := range pkCols {
		qPK[i] = dialect.QuoteIdent(c, d, core.QuoteAuto) + " ASC"
	}
	if strings.TrimSpace(whereClause) != "" {
		return fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY %s", strings.Join(qCols, ", "), tblRef, whereClause, strings.Join(qPK, ", "))
	}
	return fmt.Sprintf("SELECT %s FROM %s ORDER BY %s", strings.Join(qCols, ", "), tblRef, strings.Join(qPK, ", "))
}

func buildInsertDML(d core.DialectId, schema, table string, cols []string, row []core.Value) string {
	tblRef := quoteTableForDialect(schema, table, d)
	qCols := make([]string, len(cols))
	vals := make([]string, len(cols))
	for i, c := range cols {
		qCols[i] = dialect.QuoteIdent(c, d, core.QuoteAuto)
		vals[i] = pipeline.FormatValueSQLLiteral(row[i], d)
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", tblRef, strings.Join(qCols, ", "), strings.Join(vals, ", "))
}

func buildUpdateDML(d core.DialectId, schema, table string, cols, pkCols []string, pkIdx, changedIdx []int, srcRow []core.Value) string {
	tblRef := quoteTableForDialect(schema, table, d)
	sets := make([]string, len(changedIdx))
	for i, ci := range changedIdx {
		sets[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(cols[ci], d, core.QuoteAuto), pipeline.FormatValueSQLLiteral(srcRow[ci], d))
	}
	conds := make([]string, len(pkCols))
	for i, pk := range pkCols {
		v := srcRow[pkIdx[i]]
		if v.Kind == core.KindNull {
			conds[i] = fmt.Sprintf("%s IS NULL", dialect.QuoteIdent(pk, d, core.QuoteAuto))
		} else {
			conds[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(pk, d, core.QuoteAuto), pipeline.FormatValueSQLLiteral(v, d))
		}
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s", tblRef, strings.Join(sets, ", "), strings.Join(conds, " AND "))
}

func buildDeleteDML(d core.DialectId, schema, table string, pkCols []string, pkVals []core.Value) string {
	tblRef := quoteTableForDialect(schema, table, d)
	conds := make([]string, len(pkCols))
	for i, pk := range pkCols {
		v := pkVals[i]
		if v.Kind == core.KindNull {
			conds[i] = fmt.Sprintf("%s IS NULL", dialect.QuoteIdent(pk, d, core.QuoteAuto))
		} else {
			conds[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(pk, d, core.QuoteAuto), pipeline.FormatValueSQLLiteral(v, d))
		}
	}
	return fmt.Sprintf("DELETE FROM %s WHERE %s", tblRef, strings.Join(conds, " AND "))
}

func comparePKTuples(a, b []core.Value, pkIdx []int) int {
	for _, idx := range pkIdx {
		if c := compareSingleValueOrder(a[idx], b[idx]); c != 0 {
			return c
		}
	}
	return 0
}

func compareSingleValueOrder(a, b core.Value) int {
	if a.Kind == core.KindNull && b.Kind == core.KindNull {
		return 0
	}
	if a.Kind == core.KindNull {
		return -1
	}
	if b.Kind == core.KindNull {
		return 1
	}
	// 同为整数或数值时按数值排序，精准匹配 SQL ORDER BY 顺序
	if af, aOK := asNumericFloat(a); aOK {
		if bf, bOK := asNumericFloat(b); bOK {
			if a.Kind == core.KindInt64 && b.Kind == core.KindInt64 {
				switch {
				case a.I64 < b.I64:
					return -1
				case a.I64 > b.I64:
					return 1
				default:
					return 0
				}
			}
			if a.Kind == core.KindUint64 && b.Kind == core.KindUint64 {
				switch {
				case a.U64 < b.U64:
					return -1
				case a.U64 > b.U64:
					return 1
				default:
					return 0
				}
			}
			switch {
			case af < bf:
				return -1
			case af > bf:
				return 1
			default:
				return 0
			}
		}
	}
	as := pipeline.FormatValuePlainText(a)
	bs := pipeline.FormatValuePlainText(b)
	return strings.Compare(as, bs)
}

func valuesEqualForDiff(a, b core.Value) bool {
	return valuesEqualWithOptions(a, b, CompareOptions{})
}

func asNumericFloat(v core.Value) (float64, bool) {
	switch v.Kind {
	case core.KindInt64:
		return float64(v.I64), true
	case core.KindUint64:
		return float64(v.U64), true
	case core.KindFloat64:
		return v.F64, true
	case core.KindDecimal:
		f, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func normalizeDecimalString(s string) string {
	t := strings.TrimSpace(s)
	if !strings.Contains(t, ".") {
		return t
	}
	t = strings.TrimRight(t, "0")
	t = strings.TrimRight(t, ".")
	if t == "" || t == "-0" {
		return "0"
	}
	return t
}

func extractValues(row []core.Value, idxList []int) []core.Value {
	out := make([]core.Value, len(idxList))
	for i, idx := range idxList {
		out[i] = row[idx]
	}
	return out
}

func extractWireValues(row []core.Value, idxList []int) []any {
	out := make([]any, len(idxList))
	for i, idx := range idxList {
		out[i] = row[idx].ToWireJSON()
	}
	return out
}

func rowToWireJSON(row []core.Value) []any {
	out := make([]any, len(row))
	for i, v := range row {
		out[i] = v.ToWireJSON()
	}
	return out
}
