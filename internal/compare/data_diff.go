package compare

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dbstudio/internal/catalog"
	"dbstudio/internal/core"
	"dbstudio/internal/dialect"
	"dbstudio/internal/driver"
	"dbstudio/internal/job"
	"dbstudio/internal/pipeline"
	"dbstudio/internal/session"
)

// DataCompareRequest 第 1 步数据比对请求（支持异构库 / 文件 / .dbbak 统一比对、异构宽松语义、逐表过滤与列变换）
type DataCompareRequest struct {
	Source       EndpointRef                    `json:"source"`
	Target       EndpointRef                    `json:"target"`
	Tables       []string                       `json:"tables,omitempty"`
	MaxDiffRows  int                            `json:"max_diff_rows,omitempty"` // 每张表返回到前端的差异明细预览上限（默认 500，最大 5000）
	Options      CompareOptions                 `json:"options,omitempty"`
	TableRules   []TableSyncRule                `json:"table_rules,omitempty"`
	Transforms   []pipeline.ColumnTransformRule `json:"transforms,omitempty"`
	ProfileID    string                         `json:"profile_id,omitempty"`      // 可选：关联方案 ID（用于解析 {{last_sync_at}}）
	SinceExpr    string                         `json:"since_expr,omitempty"`      // 可选：替换 WHERE 中的 {{since}}
	LastSyncAtMs int64                          `json:"last_sync_at_ms,omitempty"` // 可选：直接指定 {{last_sync_at}} 毫秒时间戳
	Concurrency  int                            `json:"concurrency,omitempty"`     // 可选：多表并发度（默认 3，范围 1~4；仅双端为非 SQLite 数据库时生效）
}

// ColumnDiffStat 单表全量扫描汇总的高频差异列聚合归因（不限于前端预览截断上限）
type ColumnDiffStat struct {
	Column                    string           `json:"column"`
	DiffCount                 int64            `json:"diff_count"`
	TopReason                 string           `json:"top_reason"` // tz_offset | tz_shifted | temporal_precision | temporal_drift | empty_vs_null | trailing_spaces | line_endings | separator_diff | whitespace_diff | value_changed
	ReasonCounts              map[string]int64 `json:"reason_counts,omitempty"`
	SuggestedOffsetMinutes    int              `json:"suggested_offset_minutes,omitempty"`    // 当检测到 tz_shifted 时自动给出的精确偏移分钟数（如 -480）
	SuggestedToleranceSeconds int              `json:"suggested_tolerance_seconds,omitempty"` // 当检测到 temporal_drift 时自动给出的建议误差秒数
	SampleSource              any              `json:"sample_source,omitempty"`
	SampleTarget              any              `json:"sample_target,omitempty"`
}

// DataRowDiff 单行数据差异详情（供前端单元格级高亮展示、逐行勾选与在线修改）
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
	Table              string           `json:"table"`
	SyncMode           string           `json:"sync_mode,omitempty"`
	PrimaryKey         []string         `json:"primary_key" nullable:"false"`
	CommonColumns      []string         `json:"common_columns" nullable:"false"`
	IgnoredColumns     []string         `json:"ignored_columns" nullable:"false"`
	RuleWarnings       []string         `json:"rule_warnings" nullable:"false"`
	ColumnDiffStats    []ColumnDiffStat `json:"column_diff_stats" nullable:"false"`
	SourceRows         int64            `json:"source_rows"`
	TargetRows         int64            `json:"target_rows"`
	IdenticalRows      int64            `json:"identical_rows"`
	InsertCount        int64            `json:"insert_count"`
	UpdateCount        int64            `json:"update_count"`
	DeleteCount        int64            `json:"delete_count"`
	TargetOnlyRetained int64            `json:"target_only_retained"`
	AppliedTransforms  int              `json:"applied_transforms"`
	Truncated          bool             `json:"truncated"`
	SkippedReason      string           `json:"skipped_reason,omitempty"`
	Diffs              []DataRowDiff    `json:"diffs" nullable:"false"`
}

// DataCompareReport 数据比对总报告
type DataCompareReport struct {
	SourceDialect  string          `json:"source_dialect"`
	TargetDialect  string          `json:"target_dialect"`
	TargetReadOnly bool            `json:"target_read_only,omitempty"`
	Tables         []DataTableDiff `json:"tables" nullable:"false"`
	TotalInsert    int64           `json:"total_insert"`
	TotalUpdate    int64           `json:"total_update"`
	TotalDelete    int64           `json:"total_delete"`
	DurationMs     int64           `json:"duration_ms"`
}

// DataSyncRequest 第 2 步数据同步请求（用于预览 DML 脚本或提交后台流式增量同步任务，支持叠加前端行级排除/手工覆写）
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
	RowOverrides     []TableRowOverride             `json:"row_overrides,omitempty"` // 可选：前端预览界面勾选排除或手工修改的行级覆写
	DisableFKChecks  bool                           `json:"disable_fk_checks,omitempty"`
	BackupBeforeSync bool                           `json:"backup_before_sync,omitempty"`
	PostSQL          string                         `json:"post_sql,omitempty"`
	ProfileID        string                         `json:"profile_id,omitempty"`      // 可选：同步成功后自动回写高水位线 (last_sync_at)
	SinceExpr        string                         `json:"since_expr,omitempty"`      // 可选：替换 WHERE 中的 {{since}}
	LastSyncAtMs     int64                          `json:"last_sync_at_ms,omitempty"` // 可选：替换 WHERE 中的 {{last_sync_at}}
}

// DataSyncPreviewResult 同步 DML 脚本预览结果
type DataSyncPreviewResult struct {
	Statements []string `json:"statements" nullable:"false"`
	TotalCount int      `json:"total_count"`
	Truncated  bool     `json:"truncated"`
	Warnings   []string `json:"warnings" nullable:"false"`
}

// tableComparePlan 解析好双端公共列（大小写严格分离）、匹配键、逐表增量策略、列变换器与三源读取信息的执行计划
type tableComparePlan struct {
	tableName     string
	syncMode      string
	sourceWhere   string
	targetWhere   string
	srcSchema     catalog.TableSchema
	dstSchema     catalog.TableSchema
	srcPKCols     []string
	dstPKCols     []string
	srcCommonCols []string
	dstCommonCols []string
	ignoredCols   []string
	ruleWarnings  []string
	pkIdxInCols   []int // 主键/匹配键在 commonCols 中的位置索引
	nonPKIdx      []int // 非主键且未被忽略的列在 commonCols 中的位置索引
	transforms    *pipeline.CompiledRowTransforms
	hasSelfFK     bool

	// file 源专用
	fileMappings   []pipeline.ColumnMapping
	fileTargetDefs []catalog.ColumnDef

	// dbbak 源/目标专用
	srcBakEntry  *pipeline.BackupTableEntry
	dstBakEntry  *pipeline.BackupTableEntry
	srcBakColIdx []int
	dstBakColIdx []int
}

func (p tableComparePlan) applyTransformsForWrite(srcRow []core.Value, opts CompareOptions) []core.Value {
	if opts.ApplyTransformsBeforeCompare || p.transforms == nil || p.transforms.RuleCount() == 0 {
		return srcRow
	}
	return p.transforms.ApplyRow(srcRow)
}

func (p tableComparePlan) targetColumnDefs() ([]catalog.ColumnDef, []catalog.ColumnDef) {
	byLower := make(map[string]catalog.ColumnDef, len(p.dstSchema.Columns))
	for _, c := range p.dstSchema.Columns {
		byLower[strings.ToLower(c.Name)] = c
	}
	colDefs := make([]catalog.ColumnDef, len(p.dstCommonCols))
	for i, c := range p.dstCommonCols {
		colDefs[i] = byLower[strings.ToLower(c)]
	}
	pkDefs := make([]catalog.ColumnDef, len(p.dstPKCols))
	for i, pk := range p.dstPKCols {
		pkDefs[i] = byLower[strings.ToLower(pk)]
	}
	return colDefs, pkDefs
}

// compiledTableOverride 将前端传回的行级排除清单和手工改值覆写编译为 O(1) 主键查找表
type compiledTableOverride struct {
	excluded     map[string]bool
	patched      map[string]DataRowPatchItem
	colPosByLow  map[string]int
	colDefs      []catalog.ColumnDef
	pkDefs       []catalog.ColumnDef
	hasAnyDelete bool
}

func compileRowOverrides(overrides []TableRowOverride, plans []tableComparePlan, opts CompareOptions) map[string]*compiledTableOverride {
	if len(overrides) == 0 {
		return nil
	}
	planByLower := make(map[string]tableComparePlan, len(plans))
	for _, p := range plans {
		planByLower[strings.ToLower(p.tableName)] = p
	}
	out := make(map[string]*compiledTableOverride, len(overrides))
	for _, ov := range overrides {
		low := strings.ToLower(strings.TrimSpace(ov.Table))
		p, ok := planByLower[low]
		if !ok {
			continue
		}
		colDefs, pkDefs := p.targetColumnDefs()
		colPos := make(map[string]int, len(p.dstCommonCols))
		for i, c := range p.dstCommonCols {
			colPos[strings.ToLower(c)] = i
		}
		co := &compiledTableOverride{
			excluded:    make(map[string]bool, len(ov.ExcludedKeys)),
			patched:     make(map[string]DataRowPatchItem, len(ov.PatchedRows)),
			colPosByLow: colPos,
			colDefs:     colDefs,
			pkDefs:      pkDefs,
		}
		for _, kVals := range ov.ExcludedKeys {
			co.excluded[canonicalWireTupleKey(kVals, pkDefs, opts)] = true
		}
		for _, pr := range ov.PatchedRows {
			key := canonicalWireTupleKey(pr.KeyValues, pkDefs, opts)
			co.patched[key] = pr
			if strings.EqualFold(pr.Kind, "delete") {
				co.hasAnyDelete = true
			}
		}
		out[low] = co
	}
	return out
}

func (co *compiledTableOverride) resolveInsertOrUpdate(
	kind string,
	keyStr string,
	writeVals []core.Value,
	changedIdx []int,
) (skip bool, finalVals []core.Value, finalChanged []int) {
	if co == nil {
		return false, writeVals, changedIdx
	}
	if co.excluded[keyStr] {
		return true, nil, nil
	}
	pr, ok := co.patched[keyStr]
	if !ok {
		return false, writeVals, changedIdx
	}
	if len(pr.RowValues) == len(co.colDefs) {
		writeVals = coerceRowSlice(pr.RowValues, co.colDefs)
	}
	if kind == "update" && pr.ChangedColumns != nil {
		nextChanged := make([]int, 0, len(pr.ChangedColumns))
		for _, cn := range pr.ChangedColumns {
			if pos, exists := co.colPosByLow[strings.ToLower(strings.TrimSpace(cn))]; exists {
				nextChanged = append(nextChanged, pos)
			}
		}
		if len(nextChanged) == 0 {
			return true, nil, nil
		}
		changedIdx = nextChanged
	}
	return false, writeVals, changedIdx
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
	for _, ov := range req.RowOverrides {
		if len(ov.PatchedRows) > 0 {
			return true
		}
	}
	return false
}

// CompareData 第 1 步：三源统一流式数据比对（database / file / dbbak → database / dbbak，支持多表可控并发）
func (s *Service) CompareData(ctx context.Context, req DataCompareRequest) (*DataCompareReport, error) {
	return s.compareDataInternal(ctx, req, nil)
}

// StartDataCompareJob 提交异步可取消的数据比对任务至 Job Center（实时推流进度 + 一键停止 + 彻底告别反代超时）
func (s *Service) StartDataCompareJob(req DataCompareRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if err := validateCompareEndpoints(req.Source, req.Target, false); err != nil {
		return job.Record{}, err
	}
	title := "双向数据比对"
	if len(req.Tables) == 1 {
		title = fmt.Sprintf("数据比对 · %s", req.Tables[0])
	} else if len(req.Tables) > 1 {
		title = fmt.Sprintf("数据比对 (%d 张表)", len(req.Tables))
	}
	rec := s.jobs.Submit(job.KindDataCompare, title, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("初始化源端与目标端只读连接与表结构")
		report, err := s.compareDataInternal(ctx, req, rep)
		if err != nil {
			return err
		}
		artDir, err := s.jobs.ArtifactDir(rep.JobID())
		if err != nil {
			return err
		}
		fileName := fmt.Sprintf("data_compare_report_%s.json", time.Now().Format("20060102_150405"))
		filePath := filepath.Join(artDir, fileName)
		payload, err := json.Marshal(report)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filePath, payload, 0o600); err != nil {
			return err
		}
		rep.SetArtifact(filePath, fileName)
		rep.Log("比对完成（%dms）：共 %d 张表，+%d 新增 · ~%d 变更 · %d 目标独有",
			report.DurationMs, len(report.Tables), report.TotalInsert, report.TotalUpdate, report.TotalDelete)
		return nil
	})
	return rec, nil
}

func (s *Service) compareDataInternal(ctx context.Context, req DataCompareRequest, rep *job.Reporter) (*DataCompareReport, error) {
	start := time.Now()
	maxDiff := req.MaxDiffRows
	if maxDiff <= 0 {
		maxDiff = 500
	}
	if maxDiff > 5000 {
		maxDiff = 5000
	}

	env, cleanup, err := s.openUnifiedCompareEnv(ctx, req.Source, req.Target)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	resolvedRules, rErr := s.resolveRequestPlaceholders(ctx, req.TableRules, req.ProfileID, req.SinceExpr, req.LastSyncAtMs)
	if rErr != nil {
		return nil, rErr
	}

	if rep != nil {
		rep.SetStage("并行拉取双端表结构并生成比对计划")
	}
	plans, skipped, err := s.buildUnifiedComparePlans(ctx, env, req.Tables, resolvedRules, req.Transforms)
	if err != nil {
		return nil, err
	}

	report := &DataCompareReport{
		SourceDialect:  env.srcLabel,
		TargetDialect:  env.dstLabel,
		TargetReadOnly: env.dstKind != "database",
		Tables:         make([]DataTableDiff, 0, len(plans)+len(skipped)),
	}
	report.Tables = append(report.Tables, skipped...)
	if rep != nil {
		rep.SetTables(0, len(plans))
		if len(skipped) > 0 {
			rep.Log("计划就绪：待比对 %d 张表，跳过 %d 张表", len(plans), len(skipped))
		} else {
			rep.Log("计划就绪：待比对 %d 张表", len(plans))
		}
	}

	if len(plans) == 0 {
		report.DurationMs = time.Since(start).Milliseconds()
		return report, nil
	}

	workers := req.Concurrency
	if workers <= 0 {
		workers = 3
	}
	if workers > 4 {
		workers = 4
	}
	canParallel := env.srcKind == "database" && env.dstKind == "database" &&
		env.srcDialect != core.DialectSQLite && env.dstDialect != core.DialectSQLite &&
		len(plans) > 1 && workers > 1
	if !canParallel {
		workers = 1
	} else if len(plans) < workers {
		workers = len(plans)
	}

	results := make([]DataTableDiff, len(plans))
	var scannedRows atomic.Int64
	var doneTables atomic.Int32
	var activeMu sync.Mutex
	activeTables := make(map[int]string, workers)

	updateActiveStage := func() {
		if rep == nil {
			return
		}
		activeMu.Lock()
		names := make([]string, 0, len(activeTables))
		for _, n := range activeTables {
			names = append(names, n)
		}
		activeMu.Unlock()
		sort.Strings(names)
		done := int(doneTables.Load())
		if len(names) > 0 {
			rep.SetStage(fmt.Sprintf("正在比对 (%d/%d)：%s", done, len(plans), strings.Join(names, ", ")))
		} else {
			rep.SetStage(fmt.Sprintf("已完成 %d/%d 张表比对", done, len(plans)))
		}
	}

	runOnePlan := func(idx int, workerEnv *unifiedCompareEnv) {
		p := plans[idx]
		if rep != nil {
			activeMu.Lock()
			activeTables[idx] = p.tableName
			activeMu.Unlock()
			updateActiveStage()
		}
		td := s.compareSingleTablePlan(ctx, workerEnv, p, req.Options, maxDiff, func(delta int64) {
			total := scannedRows.Add(delta)
			if rep != nil {
				rep.SetRows(total, 0)
			}
		})
		results[idx] = td
		if rep != nil {
			done := int(doneTables.Add(1))
			activeMu.Lock()
			delete(activeTables, idx)
			activeMu.Unlock()
			rep.SetTables(done, len(plans))
			updateActiveStage()
			if td.SkippedReason != "" {
				rep.Warn(fmt.Sprintf("表 %s：%s", td.Table, td.SkippedReason))
			} else if td.InsertCount > 0 || td.UpdateCount > 0 || td.DeleteCount > 0 {
				rep.Log("表 %s 完成（+%d / ~%d / 目标独有 %d / 一致 %d）",
					td.Table, td.InsertCount, td.UpdateCount, td.DeleteCount, td.IdenticalRows)
			}
		}
	}

	if workers == 1 {
		for idx := range plans {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			runOnePlan(idx, env)
		}
	} else {
		if rep != nil {
			rep.Log("启用 %d 路并发流式扫描，提升多表比对速度", workers)
		}
		jobsCh := make(chan int, len(plans))
		for i := range plans {
			jobsCh <- i
		}
		close(jobsCh)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			workerIdx := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				wEnv := env
				if workerIdx > 0 {
					extraEnv, extraClose, oErr := s.openUnifiedCompareEnv(ctx, req.Source, req.Target)
					if oErr != nil {
						// 额外短连接打开失败时优雅退化，由主 worker 继续消费队列，不中断比对
						return
					}
					defer extraClose()
					wEnv = extraEnv
				}
				for idx := range jobsCh {
					if ctx.Err() != nil {
						return
					}
					runOnePlan(idx, wEnv)
				}
			}()
		}
		wg.Wait()
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	for _, td := range results {
		report.TotalInsert += td.InsertCount
		report.TotalUpdate += td.UpdateCount
		report.TotalDelete += td.DeleteCount
		report.Tables = append(report.Tables, td)
	}

	report.DurationMs = time.Since(start).Milliseconds()
	return report, nil
}

func (s *Service) compareSingleTablePlan(
	ctx context.Context,
	env *unifiedCompareEnv,
	p tableComparePlan,
	opts CompareOptions,
	maxDiff int,
	onRowsDelta func(delta int64),
) DataTableDiff {
	warnList := p.ruleWarnings
	if warnList == nil {
		warnList = []string{}
	}
	td := DataTableDiff{
		Table:             p.tableName,
		SyncMode:          p.syncMode,
		PrimaryKey:        p.dstPKCols,
		CommonColumns:     p.dstCommonCols,
		IgnoredColumns:    p.ignoredCols,
		RuleWarnings:      warnList,
		ColumnDiffStats:   []ColumnDiffStat{},
		AppliedTransforms: p.transforms.RuleCount(),
		Diffs:             []DataRowDiff{},
	}
	type colStatAcc struct {
		count           int64
		reasonCounts    map[string]int64
		offsetMinCounts map[int]int64
		maxDriftSec     int
		hasSample       bool
		sampleSrc       any
		sampleDst       any
	}
	colAcc := make(map[int]*colStatAcc)
	colOpts := resolveColumnCompareOptions(opts, p.tableName, p.dstCommonCols)
	var localTick int64

	err := s.streamUnifiedTableDiff(ctx, env, p, opts, true, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
		localTick++
		if localTick >= 200 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if onRowsDelta != nil {
				onRowsDelta(localTick)
			}
			localTick = 0
		}
		switch kind {
		case "identical":
			td.SourceRows++
			td.TargetRows++
			td.IdenticalRows++
		case "insert":
			td.SourceRows++
			td.InsertCount++
			if len(td.Diffs) < maxDiff {
				writeVals := p.applyTransformsForWrite(srcRow, opts)
				td.Diffs = append(td.Diffs, DataRowDiff{
					Kind:           "insert",
					KeyValues:      extractWireValues(srcRow, p.pkIdxInCols),
					SourceRow:      rowToWireJSON(writeVals),
					ChangedColumns: p.dstCommonCols,
					PreviewSQL:     buildInsertDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, writeVals),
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
					PreviewSQL:     buildDeleteDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstPKCols, extractValues(dstRow, p.pkIdxInCols)),
				})
			} else {
				td.Truncated = true
			}
		case "update":
			td.SourceRows++
			td.TargetRows++
			td.UpdateCount++
			// 全量扫描期间以 O(列数) 内存累加高频变更列聚合归因（不受 maxDiff 截断影响）
			for _, ci := range changedIdx {
				acc, ok := colAcc[ci]
				if !ok {
					acc = &colStatAcc{
						reasonCounts:    make(map[string]int64, 2),
						offsetMinCounts: make(map[int]int64, 2),
					}
					colAcc[ci] = acc
				}
				acc.count++
				diag := diagnoseCellDiffDetail(srcRow[ci], dstRow[ci], colOpts[ci])
				acc.reasonCounts[diag.reason]++
				if diag.suggestedOffsetMin != 0 {
					acc.offsetMinCounts[diag.suggestedOffsetMin]++
				}
				if diag.suggestedTolSec > acc.maxDriftSec {
					acc.maxDriftSec = diag.suggestedTolSec
				}
				if !acc.hasSample {
					acc.hasSample = true
					acc.sampleSrc = srcRow[ci].ToWireJSON()
					acc.sampleDst = dstRow[ci].ToWireJSON()
				}
			}
			if len(td.Diffs) < maxDiff {
				changedNames := make([]string, len(changedIdx))
				for i, ci := range changedIdx {
					changedNames[i] = p.dstCommonCols[ci]
				}
				writeVals := p.applyTransformsForWrite(srcRow, opts)
				td.Diffs = append(td.Diffs, DataRowDiff{
					Kind:           "update",
					KeyValues:      extractWireValues(srcRow, p.pkIdxInCols),
					SourceRow:      rowToWireJSON(writeVals),
					TargetRow:      rowToWireJSON(dstRow),
					ChangedColumns: changedNames,
					PreviewSQL:     buildUpdateDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, p.dstPKCols, p.pkIdxInCols, changedIdx, writeVals),
				})
			} else {
				td.Truncated = true
			}
		}
		return nil
	})
	if localTick > 0 && onRowsDelta != nil {
		onRowsDelta(localTick)
	}
	if len(colAcc) > 0 {
		stats := make([]ColumnDiffStat, 0, len(colAcc))
		for ci, acc := range colAcc {
			topReason := "value_changed"
			var topCnt int64
			for r, cnt := range acc.reasonCounts {
				if cnt > topCnt || (cnt == topCnt && r < topReason) {
					topCnt = cnt
					topReason = r
				}
			}
			var bestOffsetMin int
			var bestOffsetCnt int64
			for off, cnt := range acc.offsetMinCounts {
				if cnt > bestOffsetCnt {
					bestOffsetCnt = cnt
					bestOffsetMin = off
				}
			}
			st := ColumnDiffStat{
				Column:       p.dstCommonCols[ci],
				DiffCount:    acc.count,
				TopReason:    topReason,
				ReasonCounts: acc.reasonCounts,
				SampleSource: acc.sampleSrc,
				SampleTarget: acc.sampleDst,
			}
			if topReason == "tz_shifted" && bestOffsetMin != 0 {
				st.SuggestedOffsetMinutes = bestOffsetMin
			}
			if topReason == "temporal_drift" && acc.maxDriftSec > 0 {
				st.SuggestedToleranceSeconds = acc.maxDriftSec
			}
			stats = append(stats, st)
		}
		sort.Slice(stats, func(i, j int) bool {
			if stats[i].DiffCount != stats[j].DiffCount {
				return stats[i].DiffCount > stats[j].DiffCount
			}
			return stats[i].Column < stats[j].Column
		})
		td.ColumnDiffStats = stats
	}
	if err != nil {
		td.SkippedReason = "比对中断: " + err.Error()
	}
	return td
}

// PreviewDataSyncSQL 生成勾选表、逐表策略与行级覆写生效后的目标方言同步 DML 脚本预览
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
	if err := validateCompareEndpoints(req.Source, req.Target, true); err != nil {
		return nil, err
	}

	env, cleanup, err := s.openUnifiedCompareEnv(ctx, req.Source, req.Target)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	resolvedRules, rErr := s.resolveRequestPlaceholders(ctx, req.TableRules, req.ProfileID, req.SinceExpr, req.LastSyncAtMs)
	if rErr != nil {
		return nil, rErr
	}
	plans, skipped, err := s.buildUnifiedComparePlans(ctx, env, req.Tables, resolvedRules, req.Transforms)
	if err != nil {
		return nil, err
	}
	ovMap := compileRowOverrides(req.RowOverrides, plans, req.Options)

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
		ov := ovMap[strings.ToLower(p.tableName)]
		allowIndividualDel := ov != nil && ov.hasAnyDelete
		if isSkip || (!doIns && !doUpd && !doDel && !allowIndividualDel) {
			continue
		}
		_ = s.streamUnifiedTableDiff(ctx, env, p, req.Options, doDel || allowIndividualDel, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
			switch kind {
			case "insert":
				if doIns {
					kStr := canonicalTupleKey(srcRow, p.pkIdxInCols, req.Options)
					writeVals := p.applyTransformsForWrite(srcRow, req.Options)
					skip, finalVals, _ := ov.resolveInsertOrUpdate("insert", kStr, writeVals, nil)
					if skip {
						return nil
					}
					res.TotalCount++
					if len(res.Statements) < maxStmts {
						res.Statements = append(res.Statements, buildInsertDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, finalVals))
					} else {
						res.Truncated = true
					}
				}
			case "update":
				if doUpd {
					kStr := canonicalTupleKey(srcRow, p.pkIdxInCols, req.Options)
					writeVals := p.applyTransformsForWrite(srcRow, req.Options)
					skip, finalVals, finalChanged := ov.resolveInsertOrUpdate("update", kStr, writeVals, changedIdx)
					if skip {
						return nil
					}
					res.TotalCount++
					if len(res.Statements) < maxStmts {
						res.Statements = append(res.Statements, buildUpdateDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, p.dstPKCols, p.pkIdxInCols, finalChanged, finalVals))
					} else {
						res.Truncated = true
					}
				}
			case "delete":
				kStr := canonicalTupleKey(dstRow, p.pkIdxInCols, req.Options)
				shouldDel := doDel
				if ov != nil {
					if ov.excluded[kStr] {
						shouldDel = false
					} else if pr, ok := ov.patched[kStr]; ok && strings.EqualFold(pr.Kind, "delete") {
						shouldDel = true
					}
				}
				if shouldDel {
					res.TotalCount++
					if len(res.Statements)+len(deleteStmts) < maxStmts {
						deleteStmts = append(deleteStmts, buildDeleteDML(env.dstDialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstPKCols, extractValues(dstRow, p.pkIdxInCols)))
					} else {
						res.Truncated = true
					}
				}
			}
			return nil
		})
	}
	for i := len(deleteStmts) - 1; i >= 0; i-- {
		if len(res.Statements) < maxStmts {
			res.Statements = append(res.Statements, deleteStmts[i])
		} else {
			res.Truncated = true
		}
	}
	return res, nil
}

// StartDataSyncJob 将数据差异同步提交到 Job Center 后台流式执行（统一支持 database / file / dbbak → database，支持前置 .dbbak 备份、行级覆写、SAVEPOINT 容错、自引用外键收敛、后置 SQL 与结构化审计摘要）
func (s *Service) StartDataSyncJob(req DataSyncRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if err := validateCompareEndpoints(req.Source, req.Target, true); err != nil {
		return job.Record{}, err
	}
	if !hasAnyActiveSyncAction(req) {
		return job.Record{}, core.NewError(core.CodeBadRequest, "至少需要勾选一项同步动作（新增/修改/删除）或配置有效表策略", nil)
	}

	title := "数据比对同步"
	if req.Source.NormalizedKind() == "file" && strings.TrimSpace(req.Source.TargetTable) != "" {
		title = "文件比对同步 · " + req.Source.TargetTable
	} else if req.Source.NormalizedKind() == "dbbak" {
		title = "备份比对同步 (.dbbak)"
	} else if len(req.Tables) == 1 {
		title = "数据同步 · " + req.Tables[0]
	} else if len(req.Tables) > 1 {
		title = fmt.Sprintf("数据同步 · %d 张表", len(req.Tables))
	}

	rec := s.jobs.Submit(job.KindDataSync, title, func(ctx context.Context, rep *job.Reporter) error {
		jobStart := time.Now()
		rep.SetStage("初始化源端与目标端独立同步连接")
		env, cleanup, err := s.openUnifiedCompareEnv(ctx, req.Source, req.Target)
		if err != nil {
			return err
		}
		defer cleanup()

		writeSess, closeWrite, err := s.openEphemeral(ctx, req.Target)
		if err != nil {
			return err
		}
		defer closeWrite()

		resolvedRules, rErr := s.resolveRequestPlaceholders(ctx, req.TableRules, req.ProfileID, req.SinceExpr, req.LastSyncAtMs)
		if rErr != nil {
			return rErr
		}
		plans, skipped, err := s.buildUnifiedComparePlans(ctx, env, req.Tables, resolvedRules, req.Transforms)
		if err != nil {
			return err
		}
		ovMap := compileRowOverrides(req.RowOverrides, plans, req.Options)

		audit := job.AuditSummary{
			SourceDialect: env.srcLabel,
			TargetDialect: env.dstLabel,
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
			rep.Log("没有可同步的公共表")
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
					ov := ovMap[strings.ToLower(p.tableName)]
					if !isSkip && (doIns || doUpd || doDel || (ov != nil && ov.hasAnyDelete)) {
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
			ov := ovMap[strings.ToLower(p.tableName)]
			allowIndividualDel := ov != nil && ov.hasAnyDelete
			ta := auditByTable[strings.ToLower(p.tableName)]
			if isSkip || (!doIns && !doUpd && !doDel && !allowIndividualDel) {
				ta.Status = "skipped"
				ta.Message = "当前表策略未启用任何写入动作"
				rep.SetTables(idx+1, len(plans))
				continue
			}
			if doDel || allowIndividualDel {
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

			// 仅当后续不需要扫描删除、且源端不是单侧窗口数据库时可省去不必要的全表扫目标独有
			needTargetOnlyCount := env.srcKind == "database"
			mErr := s.streamUnifiedTableDiff(ctx, env, p, req.Options, needTargetOnlyCount, func(kind string, srcRow, _ []core.Value, changedIdx []int) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				switch kind {
				case "insert":
					if doIns {
						kStr := canonicalTupleKey(srcRow, p.pkIdxInCols, req.Options)
						writeVals := p.applyTransformsForWrite(srcRow, req.Options)
						skip, finalVals, _ := ov.resolveInsertOrUpdate("insert", kStr, writeVals, nil)
						if skip {
							return nil
						}
						batch = append(batch, buildInsertDML(writeSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, finalVals))
						insCnt++
					}
				case "update":
					if doUpd {
						kStr := canonicalTupleKey(srcRow, p.pkIdxInCols, req.Options)
						writeVals := p.applyTransformsForWrite(srcRow, req.Options)
						skip, finalVals, finalChanged := ov.resolveInsertOrUpdate("update", kStr, writeVals, changedIdx)
						if skip {
							return nil
						}
						batch = append(batch, buildUpdateDML(writeSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstCommonCols, p.dstPKCols, p.pkIdxInCols, finalChanged, finalVals))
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

		// 第 2 阶段：对显式允许 DELETE（或存在单行手工勾选删除）的表按外键子表优先（逆序）流式执行 DELETE
		if len(needDeletePlans) > 0 {
			for i := len(needDeletePlans) - 1; i >= 0; i-- {
				p := needDeletePlans[i]
				if ctx.Err() != nil {
					return ctx.Err()
				}
				tStart := time.Now()
				ta := auditByTable[strings.ToLower(p.tableName)]
				ov := ovMap[strings.ToLower(p.tableName)]
				_, _, doDel, _ := resolveTableSyncFlags(p.syncMode, req.IncludeInsert, req.IncludeUpdate, req.IncludeDelete)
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

				mErr := s.streamUnifiedTableDiff(ctx, env, p, req.Options, true, func(kind string, _, dstRow []core.Value, _ []int) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if kind == "delete" {
						kStr := canonicalTupleKey(dstRow, p.pkIdxInCols, req.Options)
						shouldDel := doDel
						if ov != nil {
							if ov.excluded[kStr] {
								shouldDel = false
							} else if pr, ok := ov.patched[kStr]; ok && strings.EqualFold(pr.Kind, "delete") {
								shouldDel = true
							}
						}
						if shouldDel {
							batch = append(batch, buildDeleteDML(writeSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.dstPKCols, extractValues(dstRow, p.pkIdxInCols)))
							delCnt++
							if len(batch) >= 200 {
								return flushBatch()
							}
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
		// 同步成功且无失败行时，若关联了迁移方案则自动记录本次同步起点作为最新高水位线 (Watermark)
		if strings.TrimSpace(req.ProfileID) != "" && audit.TotalFailed == 0 && s.store != nil {
			if wErr := s.store.UpdateSyncProfileWatermark(context.Background(), req.ProfileID, jobStart.UnixMilli()); wErr == nil {
				rep.Log("已自动更新方案高水位线 last_sync_at = %s", jobStart.Format("2006-01-02 15:04:05"))
			}
		}
		return nil
	})
	return rec, nil
}

// execDMLBatchEnhanced 批内事务执行 DML：
// - PG / KingbaseES 在容错（skipErrors 或自引用外键重试）模式下自动启用 SAVEPOINT 精准隔离单条失败，
//   绝不再整批 ROLLBACK 误回滚同批前序已成功语句！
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
		useSavepoint := inTx && dial.Family() == core.FamilyPGLike && (skipErrors || deferOnSelfFK)

		for _, st := range stmts {
			if useSavepoint {
				if _, spErr := conn.ExecPlain(ctx, "SAVEPOINT dbstudio_dml"); spErr != nil {
					useSavepoint = false
				}
			}
			if _, e := conn.ExecPlain(ctx, st); e != nil {
				if useSavepoint {
					_, _ = conn.ExecPlain(context.Background(), "ROLLBACK TO SAVEPOINT dbstudio_dml")
					_, _ = conn.ExecPlain(context.Background(), "RELEASE SAVEPOINT dbstudio_dml")
				} else if dial.Family() == core.FamilyPGLike && inTx && (skipErrors || deferOnSelfFK) {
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
				if rep != nil {
					rep.Warn(fmt.Sprintf("跳过失败 DML：%v", e))
				}
				continue
			}
			if useSavepoint {
				_, _ = conn.ExecPlain(ctx, "RELEASE SAVEPOINT dbstudio_dml")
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

func cleanWherePrefix(w string) string {
	w = strings.TrimSpace(w)
	if len(w) >= 6 && strings.EqualFold(w[:6], "where ") {
		w = strings.TrimSpace(w[6:])
	}
	return w
}

// pkStreamReader O(1) 内存流式块读取器，逐行吐出游标记录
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

// streamMergeTableDiff 双端按主键 ORDER BY 流式归并对比，O(1) 内存复杂度（双端列名大小写严格分离，支持按表 WHERE 窗口、比对前源端列变换与异构语义等价）
func (s *Service) streamMergeTableDiff(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	plan tableComparePlan,
	opts CompareOptions,
	emit func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error,
) error {
	srcSQL := buildOrderedSelectSQL(srcSess.Dialect, plan.srcSchema.Schema, plan.srcSchema.Name, plan.srcCommonCols, plan.srcPKCols, plan.sourceWhere)
	dstSQL := buildOrderedSelectSQL(dstSess.Dialect, plan.dstSchema.Schema, plan.dstSchema.Name, plan.dstCommonCols, plan.dstPKCols, plan.targetWhere)
	colOpts := resolveColumnCompareOptions(opts, plan.tableName, plan.dstCommonCols)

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
							if !valuesEqualWithOptions(sRow[ci], dRow[ci], colOpts[ci]) {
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
	pkVals := extractValues(srcRow, pkIdx)
	return buildUpdateDMLWithPKVals(d, schema, table, cols, pkCols, pkVals, changedIdx, srcRow)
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
