package compare

import (
	"context"
	"fmt"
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

// DataRowPatchItem 单条可视化勾选/手工修改后的精确数据变更项
type DataRowPatchItem struct {
	Kind           string   `json:"kind" enum:"insert,update,delete"`
	KeyValues      []any    `json:"key_values" nullable:"false"`
	RowValues      []any    `json:"row_values,omitempty"`      // 待写入的目标行完整值（按 Columns 顺序）
	TargetRow      []any    `json:"target_row,omitempty"`      // 可选：目标库原有行值（用于自动生成逆向回滚 Undo SQL）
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

// DataRowPatchApplyResult 精确行同步执行结果（毫秒级同步反馈 + 逆向回滚脚本 + 前置备份文件名）
type DataRowPatchApplyResult struct {
	AppliedInsert  int                      `json:"applied_insert"`
	AppliedUpdate  int                      `json:"applied_update"`
	AppliedDelete  int                      `json:"applied_delete"`
	FailedCount    int                      `json:"failed_count"`
	DurationMs     int64                    `json:"duration_ms"`
	BackupArtifact string                   `json:"backup_artifact,omitempty"`
	Tables         []DataRowPatchTableAudit `json:"tables" nullable:"false"`
	UndoStatements []string                 `json:"undo_statements" nullable:"false"`
	Warnings       []string                 `json:"warnings" nullable:"false"`
	Errors         []string                 `json:"errors" nullable:"false"`
}

type compiledTablePatchPlan struct {
	schemaName  string
	tableName   string
	hasSelfFK   bool
	insUpdStmts []string
	insCount    int
	updCount    int
	delStmts    []string
	delCount    int
	undoInsDel  []string // 撤销新增（DELETE）
	undoUpd     []string // 撤销变更（UPDATE 还原旧值）
	undoDelIns  []string // 撤销删除（INSERT 重插旧行）
}

// PreviewDataRowPatch 预览用户勾选并可能手工改值后的精确 DML 及逆向回滚 Undo SQL
func (s *Service) PreviewDataRowPatch(ctx context.Context, req DataRowPatchRequest) (*DataRowPatchPreviewResult, error) {
	if req.Target.NormalizedKind() != "database" || strings.TrimSpace(req.Target.ConnID) == "" {
		return nil, core.NewError(core.CodeBadRequest, "目标端必须为可写入的数据库连接", nil)
	}
	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	defer closeDst()

	compiled, warnings, err := s.compileDataRowPatchPlans(ctx, dstSess, req.Target.Schema, req.Tables)
	if err != nil {
		return nil, err
	}

	res := &DataRowPatchPreviewResult{
		Statements:     []string{},
		UndoStatements: []string{},
		Warnings:       warnings,
	}
	for _, p := range compiled {
		res.Statements = append(res.Statements, p.insUpdStmts...)
		res.InsertCount += p.insCount
		res.UpdateCount += p.updCount
	}
	// DELETE 按外键子表优先（逆序）
	for i := len(compiled) - 1; i >= 0; i-- {
		res.Statements = append(res.Statements, compiled[i].delStmts...)
		res.DeleteCount += compiled[i].delCount
	}
	// Undo 逆向顺序：先正序重插被删父表、还原修改，再逆序删除新插子表
	for _, p := range compiled {
		res.UndoStatements = append(res.UndoStatements, p.undoDelIns...)
		res.UndoStatements = append(res.UndoStatements, p.undoUpd...)
	}
	for i := len(compiled) - 1; i >= 0; i-- {
		res.UndoStatements = append(res.UndoStatements, compiled[i].undoInsDel...)
	}
	return res, nil
}

// ApplyDataRowPatch 所见即所得执行用户勾选并微调过的精确行变更（含前置 .dbbak 备份、SAVEPOINT 容错、外键拓扑序与逆向 Undo SQL）
func (s *Service) ApplyDataRowPatch(ctx context.Context, req DataRowPatchRequest) (*DataRowPatchApplyResult, error) {
	start := time.Now()
	if req.Target.NormalizedKind() != "database" || strings.TrimSpace(req.Target.ConnID) == "" {
		return nil, core.NewError(core.CodeBadRequest, "目标端必须为可写入的数据库连接", nil)
	}
	if len(req.Tables) == 0 {
		return nil, core.NewError(core.CodeBadRequest, "未提供任何待执行的表变更记录", nil)
	}

	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	defer closeDst()

	compiled, warnings, err := s.compileDataRowPatchPlans(ctx, dstSess, req.Target.Schema, req.Tables)
	if err != nil {
		return nil, err
	}

	result := &DataRowPatchApplyResult{
		Tables:         make([]DataRowPatchTableAudit, 0, len(compiled)),
		UndoStatements: []string{},
		Warnings:       warnings,
		Errors:         []string{},
	}

	// 可选：执行前自动备份目标涉及表（.dbbak），挂载到独立归档任务方便下载
	if req.BackupBeforeSync && s.pipeline != nil && s.jobs != nil {
		bakTables := make([]string, 0, len(compiled))
		for _, p := range compiled {
			if len(p.insUpdStmts) > 0 || len(p.delStmts) > 0 {
				bakTables = append(bakTables, p.tableName)
			}
		}
		if len(bakTables) > 0 {
			bakRec, bErr := s.pipeline.StartBackup(pipeline.BackupRequest{
				ConnID:             req.Target.ConnID,
				Database:           req.Target.Database,
				Schema:             req.Target.Schema,
				Tables:             bakTables,
				ConsistentSnapshot: true,
			})
			if bErr != nil {
				return nil, core.NewError(core.CodeInternal, "提交同步前目标库备份失败，已中止写入", bErr)
			}
			// 阻塞等待备份完成以保证写入前快照落盘
			for {
				cur, ok := s.jobs.Get(bakRec.ID)
				if !ok {
					return nil, core.NewError(core.CodeInternal, "前置备份任务记录丢失", nil)
				}
				if cur.Status == job.StatusCompleted {
					_, artName, _ := s.jobs.ArtifactInfo(bakRec.ID)
					result.BackupArtifact = artName
					break
				}
				if cur.Status == job.StatusFailed || cur.Status == job.StatusCancelled {
					return nil, core.NewError(core.CodeInternal, "同步前目标库备份失败，已中止写入: "+cur.ErrorMessage, nil)
				}
				select {
				case <-ctx.Done():
					s.jobs.Cancel(bakRec.ID)
					return nil, ctx.Err()
				case <-time.After(80 * time.Millisecond):
				}
			}
		}
	}

	// 可选：在目标写入连接临时关闭外键检查
	restoreFK := func() {}
	if req.DisableFKChecks {
		_ = s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			restoreFK = pipeline.ToggleSessionFKChecks(ctx, conn, dstSess.Dialect, true, nil)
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
	for _, p := range compiled {
		result.Tables = append(result.Tables, DataRowPatchTableAudit{Table: p.tableName})
		auditByTable[strings.ToLower(p.tableName)] = &result.Tables[len(result.Tables)-1]
	}

	// 第 1 阶段：按外键父表优先顺序执行 INSERT / UPDATE
	for _, p := range compiled {
		if len(p.insUpdStmts) == 0 {
			continue
		}
		ta := auditByTable[strings.ToLower(p.tableName)]
		applied, failed, retryable, execErr := s.execDMLBatchEnhanced(
			ctx, dstSess.SessionID, dstSess.Dialect, p.insUpdStmts, req.SkipErrors, p.hasSelfFK && !req.DisableFKChecks, nil,
		)
		if execErr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("表 %s 写入失败: %v", p.tableName, execErr))
			result.DurationMs = time.Since(start).Milliseconds()
			return result, execErr
		}
		// 自引用外键多轮收敛重试
		if len(retryable) > 0 {
			pending := retryable
			for round := 1; round <= 5 && len(pending) > 0; round++ {
				n, f, nextPending, rErr := s.execDMLBatchEnhanced(
					ctx, dstSess.SessionID, dstSess.Dialect, pending, req.SkipErrors, true, nil,
				)
				applied += n
				failed += f
				if rErr != nil {
					result.Errors = append(result.Errors, fmt.Sprintf("表 %s 自引用外键重试失败: %v", p.tableName, rErr))
					result.DurationMs = time.Since(start).Milliseconds()
					return result, rErr
				}
				if len(nextPending) == len(pending) {
					if !req.SkipErrors {
						errMsg := fmt.Sprintf("表 %s 自引用外键仍有 %d 条无法满足约束（建议开启临时关闭外键检查）", p.tableName, len(nextPending))
						result.Errors = append(result.Errors, errMsg)
						result.DurationMs = time.Since(start).Milliseconds()
						return result, core.NewError(core.CodeDBServer, errMsg, nil)
					}
					failed += int64(len(nextPending))
					break
				}
				pending = nextPending
			}
		}

		// 精确区分 insert 与 update 成功数（无失败时直接精确计数，有失败按实际 applied 归因）
		if failed == 0 {
			ta.AppliedInsert = p.insCount
			ta.AppliedUpdate = p.updCount
		} else {
			if int(applied) <= p.insCount {
				ta.AppliedInsert = int(applied)
			} else {
				ta.AppliedInsert = p.insCount
				ta.AppliedUpdate = int(applied) - p.insCount
			}
			ta.FailedCount += int(failed)
		}
		result.AppliedInsert += ta.AppliedInsert
		result.AppliedUpdate += ta.AppliedUpdate
		result.FailedCount += int(failed)
	}

	// 第 2 阶段：按外键子表优先（逆序）执行 DELETE
	for i := len(compiled) - 1; i >= 0; i-- {
		p := compiled[i]
		if len(p.delStmts) == 0 {
			continue
		}
		ta := auditByTable[strings.ToLower(p.tableName)]
		applied, failed, _, execErr := s.execDMLBatchEnhanced(
			ctx, dstSess.SessionID, dstSess.Dialect, p.delStmts, req.SkipErrors, false, nil,
		)
		if execErr != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("表 %s 删除失败: %v", p.tableName, execErr))
			result.DurationMs = time.Since(start).Milliseconds()
			return result, execErr
		}
		ta.AppliedDelete = int(applied)
		ta.FailedCount += int(failed)
		result.AppliedDelete += int(applied)
		result.FailedCount += int(failed)
	}

	// 第 3 阶段：执行后置 SQL 钩子
	if strings.TrimSpace(req.PostSQL) != "" {
		pErr := s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			_, e := pipeline.ExecPostSQLHooks(ctx, conn, req.PostSQL, req.SkipErrors, nil)
			return e
		})
		if pErr != nil {
			result.Errors = append(result.Errors, "后置 SQL 执行失败: "+pErr.Error())
			result.DurationMs = time.Since(start).Milliseconds()
			return result, pErr
		}
	}

	// 汇总逆向回滚 Undo SQL（按先恢复删、还原改、再删新增顺序）
	for _, p := range compiled {
		result.UndoStatements = append(result.UndoStatements, p.undoDelIns...)
		result.UndoStatements = append(result.UndoStatements, p.undoUpd...)
	}
	for i := len(compiled) - 1; i >= 0; i-- {
		result.UndoStatements = append(result.UndoStatements, compiled[i].undoInsDel...)
	}
	result.DurationMs = time.Since(start).Milliseconds()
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
) ([]compiledTablePatchPlan, []string, error) {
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
			return nil, warnings, core.NewError(core.CodeBadRequest, fmt.Sprintf("目标库中未找到表 %q 或自省失败", tblName), err)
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
			return nil, warnings, core.NewError(core.CodeBadRequest, fmt.Sprintf("表 %q 缺少主键或匹配键，无法精确生成变更语句", ts.Name), nil)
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

		plan := compiledTablePatchPlan{
			schemaName: ts.Schema,
			tableName:  ts.Name,
			hasSelfFK:  tableHasSelfFK(ts),
		}

		for rIdx, rowItem := range tp.Rows {
			kind := strings.ToLower(strings.TrimSpace(rowItem.Kind))
			pkVals := coerceRowSlice(rowItem.KeyValues, pkDefs)
			if len(pkVals) != len(realPKCols) {
				// 尝试从 RowValues / TargetRow 按 pkIdxInCols 回退提取主键值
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
				plan.insUpdStmts = append(plan.insUpdStmts, buildInsertDML(dstSess.Dialect, ts.Schema, ts.Name, realCols, vals))
				plan.insCount++
				// 逆向 Undo：删除刚插入的主键行
				insPKVals := make([]core.Value, len(realPKCols))
				for i, pos := range pkIdxInCols {
					if pos >= 0 && pos < len(vals) {
						insPKVals[i] = vals[pos]
					} else {
						insPKVals[i] = pkVals[i]
					}
				}
				plan.undoInsDel = append(plan.undoInsDel, buildDeleteDML(dstSess.Dialect, ts.Schema, ts.Name, realPKCols, insPKVals))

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
					// 若用户把本行全部变更字段都裁决为「保留目标值」，安全跳过
					warnings = append(warnings, fmt.Sprintf("表 %s 第 %d 条变更行无待更新列，已跳过", ts.Name, rIdx+1))
					continue
				}
				plan.insUpdStmts = append(plan.insUpdStmts, buildUpdateDMLWithPKVals(dstSess.Dialect, ts.Schema, ts.Name, realCols, realPKCols, pkVals, changedIdx, vals))
				plan.updCount++
				// 逆向 Undo：用 TargetRow 原值还原被修改的列
				if len(rowItem.TargetRow) == len(realCols) {
					oldVals := coerceRowSlice(rowItem.TargetRow, colDefs)
					plan.undoUpd = append(plan.undoUpd, buildUpdateDMLWithPKVals(dstSess.Dialect, ts.Schema, ts.Name, realCols, realPKCols, pkVals, changedIdx, oldVals))
				}

			case "delete":
				plan.delStmts = append(plan.delStmts, buildDeleteDML(dstSess.Dialect, ts.Schema, ts.Name, realPKCols, pkVals))
				plan.delCount++
				// 逆向 Undo：用 TargetRow 原值重新插入被删行
				if len(rowItem.TargetRow) == len(realCols) {
					oldVals := coerceRowSlice(rowItem.TargetRow, colDefs)
					plan.undoDelIns = append(plan.undoDelIns, buildInsertDML(dstSess.Dialect, ts.Schema, ts.Name, realCols, oldVals))
				}

			default:
				warnings = append(warnings, fmt.Sprintf("表 %s 忽略未知动作类型: %q", ts.Name, rowItem.Kind))
			}
		}

		compiledByLower[strings.ToLower(ts.Name)] = plan
	}

	// 按目标库外键依赖拓扑排序
	orderedSchemas, _ := pipeline.TopoSortTables(schemas)
	orderedPlans := make([]compiledTablePatchPlan, 0, len(orderedSchemas))
	seen := make(map[string]bool, len(orderedSchemas))
	for _, ts := range orderedSchemas {
		low := strings.ToLower(ts.Name)
		if p, ok := compiledByLower[low]; ok && !seen[low] {
			seen[low] = true
			orderedPlans = append(orderedPlans, p)
		}
	}
	return orderedPlans, warnings, nil
}

func coerceRowSlice(raw []any, defs []catalog.ColumnDef) []core.Value {
	if len(raw) == 0 {
		return nil
	}
	out := make([]core.Value, len(raw))
	for i, item := range raw {
		var def catalog.ColumnDef
		if i < len(defs) {
			def = defs[i]
		}
		out[i] = pipeline.CoerceWireValueToCore(item, def)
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
		sets[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(cols[ci], d, core.QuoteAuto), pipeline.FormatValueSQLLiteral(newRow[ci], d))
	}
	conds := make([]string, len(pkCols))
	for i, pk := range pkCols {
		v := pkVals[i]
		if v.Kind == core.KindNull {
			conds[i] = fmt.Sprintf("%s IS NULL", dialect.QuoteIdent(pk, d, core.QuoteAuto))
		} else {
			conds[i] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(pk, d, core.QuoteAuto), pipeline.FormatValueSQLLiteral(v, d))
		}
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s", tblRef, strings.Join(sets, ", "), strings.Join(conds, " AND "))
}
