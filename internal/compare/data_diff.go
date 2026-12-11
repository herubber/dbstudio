package compare

import (
	"bytes"
	"context"
	"fmt"
	"math"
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

// DataCompareRequest 第 1 步数据比对请求（单表或多表主键有序流式归并比对）
type DataCompareRequest struct {
	Source      EndpointRef `json:"source"`
	Target      EndpointRef `json:"target"`
	Tables      []string    `json:"tables,omitempty"`
	MaxDiffRows int         `json:"max_diff_rows,omitempty"` // 每张表返回到前端的差异明细预览上限（默认 500，最大 5000）
}

// DataRowDiff 单行数据差异详情（供前端单元格级高亮展示与审阅）
type DataRowDiff struct {
	Kind           string         `json:"kind" enum:"insert,update,delete"`
	KeyValues      []any          `json:"key_values" nullable:"false"`
	SourceRow      []any          `json:"source_row,omitempty"`
	TargetRow      []any          `json:"target_row,omitempty"`
	ChangedColumns []string       `json:"changed_columns" nullable:"false"`
	PreviewSQL     string         `json:"preview_sql,omitempty"`
}

// DataTableDiff 单表数据比对统计与差异明细
type DataTableDiff struct {
	Table           string        `json:"table"`
	PrimaryKey      []string      `json:"primary_key" nullable:"false"`
	CommonColumns   []string      `json:"common_columns" nullable:"false"`
	SourceRows      int64         `json:"source_rows"`
	TargetRows      int64         `json:"target_rows"`
	IdenticalRows   int64         `json:"identical_rows"`
	InsertCount     int64         `json:"insert_count"`
	UpdateCount     int64         `json:"update_count"`
	DeleteCount     int64         `json:"delete_count"`
	Truncated       bool          `json:"truncated"`
	SkippedReason   string        `json:"skipped_reason,omitempty"`
	Diffs           []DataRowDiff `json:"diffs" nullable:"false"`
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

// DataSyncRequest 第 2 步数据同步请求（用于预览 DML 脚本或提交后台流式同步任务）
type DataSyncRequest struct {
	Source        EndpointRef `json:"source"`
	Target        EndpointRef `json:"target"`
	Tables        []string    `json:"tables"`
	IncludeInsert bool        `json:"include_insert"`
	IncludeUpdate bool        `json:"include_update"`
	IncludeDelete bool        `json:"include_delete"`
	MaxPreviewSQL int         `json:"max_preview_sql,omitempty"` // 预览脚本最大语句数（默认 1000）
	SkipErrors    bool        `json:"skip_errors,omitempty"`
}

// DataSyncPreviewResult 同步 DML 脚本预览结果
type DataSyncPreviewResult struct {
	Statements []string `json:"statements" nullable:"false"`
	TotalCount int      `json:"total_count"`
	Truncated  bool     `json:"truncated"`
	Warnings   []string `json:"warnings" nullable:"false"`
}

// tableComparePlan 解析好双端公共列与主键索引的表比对执行计划
type tableComparePlan struct {
	tableName   string
	srcSchema   catalog.TableSchema
	dstSchema   catalog.TableSchema
	pkCols      []string
	commonCols  []string
	pkIdxInCols []int // 主键在 commonCols 中的位置索引
	nonPKIdx    []int // 非主键列在 commonCols 中的位置索引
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

	plans, skipped, err := s.buildDataComparePlans(ctx, srcSess, dstSess, req.Source.Schema, req.Target.Schema, req.Tables)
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
			Table:         p.tableName,
			PrimaryKey:    p.pkCols,
			CommonColumns: p.commonCols,
			Diffs:         []DataRowDiff{},
		}
		err = s.streamMergeTableDiff(ctx, srcSess, dstSess, p, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
			switch kind {
			case "identical":
				td.SourceRows++
				td.TargetRows++
				td.IdenticalRows++
			case "insert":
				td.SourceRows++
				td.InsertCount++
				if len(td.Diffs) < maxDiff {
					td.Diffs = append(td.Diffs, DataRowDiff{
						Kind:           "insert",
						KeyValues:      extractWireValues(srcRow, p.pkIdxInCols),
						SourceRow:      rowToWireJSON(srcRow),
						ChangedColumns: p.commonCols,
						PreviewSQL:     buildInsertDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, srcRow),
					})
				} else {
					td.Truncated = true
				}
			case "delete":
				td.TargetRows++
				td.DeleteCount++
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
					td.Diffs = append(td.Diffs, DataRowDiff{
						Kind:           "update",
						KeyValues:      extractWireValues(srcRow, p.pkIdxInCols),
						SourceRow:      rowToWireJSON(srcRow),
						TargetRow:      rowToWireJSON(dstRow),
						ChangedColumns: changedNames,
						PreviewSQL:     buildUpdateDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, p.pkCols, p.pkIdxInCols, changedIdx, srcRow),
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

// PreviewDataSyncSQL 生成勾选表与勾选动作的同步 DML 脚本预览（供用户复制到编辑器审查）
func (s *Service) PreviewDataSyncSQL(ctx context.Context, req DataSyncRequest) (*DataSyncPreviewResult, error) {
	maxStmts := req.MaxPreviewSQL
	if maxStmts <= 0 {
		maxStmts = 1000
	}
	if maxStmts > 10000 {
		maxStmts = 10000
	}
	if !req.IncludeInsert && !req.IncludeUpdate && !req.IncludeDelete {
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

	plans, skipped, err := s.buildDataComparePlans(ctx, srcSess, dstSess, req.Source.Schema, req.Target.Schema, req.Tables)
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
		_ = s.streamMergeTableDiff(ctx, srcSess, dstSess, p, func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error {
			switch kind {
			case "insert":
				if req.IncludeInsert {
					res.TotalCount++
					if len(res.Statements) < maxStmts {
						res.Statements = append(res.Statements, buildInsertDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, srcRow))
					} else {
						res.Truncated = true
					}
				}
			case "update":
				if req.IncludeUpdate {
					res.TotalCount++
					if len(res.Statements) < maxStmts {
						res.Statements = append(res.Statements, buildUpdateDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, p.pkCols, p.pkIdxInCols, changedIdx, srcRow))
					} else {
						res.Truncated = true
					}
				}
			case "delete":
				if req.IncludeDelete {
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

// StartDataSyncJob 将数据差异同步提交到 Job Center 后台流式执行（分块事务提交 + 实时推流 + 支持真取消）
func (s *Service) StartDataSyncJob(req DataSyncRequest) (job.Record, error) {
	if s.jobs == nil {
		return job.Record{}, core.NewError(core.CodeInternal, "Job Center 未初始化", nil)
	}
	if strings.TrimSpace(req.Source.ConnID) == "" || strings.TrimSpace(req.Target.ConnID) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "必须指定源连接与目标连接", nil)
	}
	if !req.IncludeInsert && !req.IncludeUpdate && !req.IncludeDelete {
		return job.Record{}, core.NewError(core.CodeBadRequest, "至少需要勾选一项同步动作（新增/修改/删除）", nil)
	}

	title := "数据比对同步"
	if len(req.Tables) == 1 {
		title = "数据同步 · " + req.Tables[0]
	} else if len(req.Tables) > 1 {
		title = fmt.Sprintf("数据同步 · %d 张表", len(req.Tables))
	}

	rec := s.jobs.Submit(job.KindDataSync, title, func(ctx context.Context, rep *job.Reporter) error {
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

		// 再开一条独立的写连接给目标库执行 DML，避免与目标读游标争用同一会话 opMu 锁
		writeSess, closeWrite, err := s.openEphemeral(ctx, req.Target)
		if err != nil {
			return err
		}
		defer closeWrite()

		plans, skipped, err := s.buildDataComparePlans(ctx, srcSess, dstSess, req.Source.Schema, req.Target.Schema, req.Tables)
		if err != nil {
			return err
		}
		for _, sk := range skipped {
			rep.Warn(fmt.Sprintf("跳过表 %s：%s", sk.Table, sk.SkippedReason))
		}
		if len(plans) == 0 {
			rep.Log("没有可同步的具主键公共表")
			return nil
		}

		rep.SetTables(0, len(plans))
		var totalApplied int64

		// 第 1 阶段：按外键主表优先顺序流式执行 INSERT / UPDATE
		if req.IncludeInsert || req.IncludeUpdate {
			for idx, p := range plans {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				rep.SetStage(fmt.Sprintf("同步新增/变更 (%d/%d): %s", idx+1, len(plans), p.tableName))
				var batch []string
				flushBatch := func() error {
					if len(batch) == 0 {
						return nil
					}
					n, fErr := s.execDMLBatch(ctx, writeSess.SessionID, writeSess.Dialect, batch, req.SkipErrors, rep)
					batch = batch[:0]
					totalApplied += n
					rep.SetRows(totalApplied, 0)
					return fErr
				}

				var insCnt, updCnt int64
				mErr := s.streamMergeTableDiff(ctx, srcSess, dstSess, p, func(kind string, srcRow, _ []core.Value, changedIdx []int) error {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if kind == "insert" && req.IncludeInsert {
						batch = append(batch, buildInsertDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, srcRow))
						insCnt++
					} else if kind == "update" && req.IncludeUpdate {
						batch = append(batch, buildUpdateDML(dstSess.Dialect, p.dstSchema.Schema, p.dstSchema.Name, p.commonCols, p.pkCols, p.pkIdxInCols, changedIdx, srcRow))
						updCnt++
					}
					if len(batch) >= 200 {
						return flushBatch()
					}
					return nil
				})
				if mErr != nil {
					return mErr
				}
				if err := flushBatch(); err != nil {
					return err
				}
				rep.Log("表 %s：新增 %d 行，更新 %d 行", p.tableName, insCnt, updCnt)
				if !req.IncludeDelete {
					rep.SetTables(idx+1, len(plans))
				}
			}
		}

		// 第 2 阶段：若勾选删除，按外键子表优先（逆序）流式执行 DELETE
		if req.IncludeDelete {
			for i := len(plans) - 1; i >= 0; i-- {
				p := plans[i]
				if ctx.Err() != nil {
					return ctx.Err()
				}
				doneIdx := len(plans) - i
				rep.SetStage(fmt.Sprintf("同步删除多余行 (%d/%d): %s", doneIdx, len(plans), p.tableName))
				var batch []string
				flushBatch := func() error {
					if len(batch) == 0 {
						return nil
					}
					n, fErr := s.execDMLBatch(ctx, writeSess.SessionID, writeSess.Dialect, batch, req.SkipErrors, rep)
					batch = batch[:0]
					totalApplied += n
					rep.SetRows(totalApplied, 0)
					return fErr
				}

				var delCnt int64
				mErr := s.streamMergeTableDiff(ctx, srcSess, dstSess, p, func(kind string, _, dstRow []core.Value, _ []int) error {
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
					return mErr
				}
				if err := flushBatch(); err != nil {
					return err
				}
				rep.Log("表 %s：删除目标多余 %d 行", p.tableName, delCnt)
				rep.SetTables(doneIdx, len(plans))
			}
		}

		return nil
	})
	return rec, nil
}

func (s *Service) execDMLBatch(
	ctx context.Context,
	sessionID string,
	dial core.DialectId,
	stmts []string,
	skipErrors bool,
	rep *job.Reporter,
) (int64, error) {
	var applied int64
	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		beginSQL := "BEGIN"
		if dial.Family() == core.FamilyTSQL {
			beginSQL = "BEGIN TRANSACTION"
		}
		inTx := false
		if _, err := conn.ExecPlain(ctx, beginSQL); err == nil {
			inTx = true
		}
		for _, st := range stmts {
			if _, e := conn.ExecPlain(ctx, st); e != nil {
				if !skipErrors {
					if inTx {
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
					}
					return e
				}
				rep.Warn(fmt.Sprintf("跳过失败 DML：%v", e))
				if dial.Family() == core.FamilyPGLike && inTx {
					_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
					if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
						inTx = true
					} else {
						inTx = false
					}
				}
				continue
			}
			applied++
		}
		if inTx {
			if _, err := conn.ExecPlain(ctx, "COMMIT"); err != nil {
				return err
			}
		}
		return nil
	})
	return applied, err
}

func (s *Service) buildDataComparePlans(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	srcSchema, dstSchema string,
	requestedTables []string,
) (plans []tableComparePlan, skipped []DataTableDiff, err error) {
	srcList, err := s.catalog.ListTables(ctx, srcSess.SessionID, srcSchema)
	if err != nil {
		return nil, nil, err
	}
	dstList, err := s.catalog.ListTables(ctx, dstSess.SessionID, dstSchema)
	if err != nil {
		return nil, nil, err
	}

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
		sName, sOK := srcMap[low]
		dName, dOK := dstMap[low]
		if !sOK || !dOK {
			reason := "仅在一端存在，请先执行结构比对建表后再做数据比对"
			skipped = append(skipped, DataTableDiff{
				Table:         name,
				PrimaryKey:    []string{},
				CommonColumns: []string{},
				SkippedReason: reason,
				Diffs:         []DataRowDiff{},
			})
			continue
		}

		srcTS, sErr := s.catalog.IntrospectTable(ctx, srcSess.SessionID, srcSchema, sName)
		dstTS, dErr := s.catalog.IntrospectTable(ctx, dstSess.SessionID, dstSchema, dName)
		if sErr != nil || dErr != nil {
			skipped = append(skipped, DataTableDiff{
				Table:         sName,
				PrimaryKey:    []string{},
				CommonColumns: []string{},
				SkippedReason: "读取表结构失败",
				Diffs:         []DataRowDiff{},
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
				Table:         sName,
				PrimaryKey:    []string{},
				CommonColumns: []string{},
				SkippedReason: "表缺少主键约束（为避免全表笛卡尔积内存溢出，数据比对要求具备主键）",
				Diffs:         []DataRowDiff{},
			})
			continue
		}

		dstColSet := make(map[string]string, len(dstTS.Columns))
		for _, c := range dstTS.Columns {
			dstColSet[strings.ToLower(c.Name)] = c.Name
		}

		// 检查全部主键列在目标表均存在
		pkValid := true
		for _, pk := range pkCols {
			if _, ok := dstColSet[strings.ToLower(pk)]; !ok {
				pkValid = false
				break
			}
		}
		if !pkValid {
			skipped = append(skipped, DataTableDiff{
				Table:         sName,
				PrimaryKey:    pkCols,
				CommonColumns: []string{},
				SkippedReason: "目标表缺少对应主键列，请先完成结构同步",
				Diffs:         []DataRowDiff{},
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
		nonPK := make([]int, 0, len(commonCols)-len(pkIdx))
		for i := range commonCols {
			if !pkLookup[i] {
				nonPK = append(nonPK, i)
			}
		}

		rawSchemas = append(rawSchemas, *srcTS)
		planByLower[low] = tableComparePlan{
			tableName:   sName,
			srcSchema:   *srcTS,
			dstSchema:   *dstTS,
			pkCols:      pkCols,
			commonCols:  commonCols,
			pkIdxInCols: pkIdx,
			nonPKIdx:    nonPK,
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

// streamMergeTableDiff 双端按主键 ORDER BY 流式归并对比，O(1) 内存复杂度
func (s *Service) streamMergeTableDiff(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	plan tableComparePlan,
	emit func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error,
) error {
	srcSQL := buildOrderedSelectSQL(srcSess.Dialect, plan.srcSchema.Schema, plan.srcSchema.Name, plan.commonCols, plan.pkCols)
	dstSQL := buildOrderedSelectSQL(dstSess.Dialect, plan.dstSchema.Schema, plan.dstSchema.Name, plan.commonCols, plan.pkCols)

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
							if !valuesEqualForDiff(sRow[ci], dRow[ci]) {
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

func buildOrderedSelectSQL(d core.DialectId, schema, table string, cols, pkCols []string) string {
	tblRef := quoteTableForDialect(schema, table, d)
	qCols := make([]string, len(cols))
	for i, c := range cols {
		qCols[i] = dialect.QuoteIdent(c, d, core.QuoteAuto)
	}
	qPK := make([]string, len(pkCols))
	for i, c := range pkCols {
		qPK[i] = dialect.QuoteIdent(c, d, core.QuoteAuto) + " ASC"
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
	if a.Kind == core.KindNull && b.Kind == core.KindNull {
		return true
	}
	if a.Kind == core.KindNull || b.Kind == core.KindNull {
		return false
	}
	if a.Kind == b.Kind {
		switch a.Kind {
		case core.KindBool:
			return a.Bool == b.Bool
		case core.KindInt64:
			return a.I64 == b.I64
		case core.KindUint64:
			return a.U64 == b.U64
		case core.KindFloat64:
			return math.Abs(a.F64-b.F64) <= 1e-12
		case core.KindDecimal:
			return normalizeDecimalString(a.Str) == normalizeDecimalString(b.Str)
		case core.KindBytes:
			return bytes.Equal(a.Bytes, b.Bytes)
		case core.KindTemporal:
			return a.Temporal.Sentinel == b.Temporal.Sentinel && a.Temporal.Raw == b.Temporal.Raw
		default:
			return a.Str == b.Str
		}
	}
	// 跨方言类型兼容比对：布尔 vs 0/1 整数（MySQL TINYINT(1) / SQLite INTEGER vs PG BOOLEAN）
	if a.Kind == core.KindBool && (b.Kind == core.KindInt64 || b.Kind == core.KindUint64) {
		return (a.Bool && (b.I64 == 1 || b.U64 == 1)) || (!a.Bool && b.I64 == 0 && b.U64 == 0)
	}
	if b.Kind == core.KindBool && (a.Kind == core.KindInt64 || a.Kind == core.KindUint64) {
		return (b.Bool && (a.I64 == 1 || a.U64 == 1)) || (!b.Bool && a.I64 == 0 && a.U64 == 0)
	}
	// 跨方言数值等价：如 Int64(100) vs Decimal("100.00") vs Float64(100)
	if af, aOK := asNumericFloat(a); aOK {
		if bf, bOK := asNumericFloat(b); bOK {
			return math.Abs(af-bf) <= 1e-12
		}
	}
	return pipeline.FormatValuePlainText(a) == pipeline.FormatValuePlainText(b)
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
