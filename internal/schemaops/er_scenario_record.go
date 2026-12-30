package schemaops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/storage"
)

// RecordScenarioWatchTable 场景录制监控的目标表及其可选过滤条件
type RecordScenarioWatchTable struct {
	Schema string   `json:"schema,omitempty"`
	Table  string   `json:"table"`
	Where  string   `json:"where,omitempty"`   // 可选只读 WHERE 条件（不含 WHERE 关键字，用于聚焦特定业务单据）
	PKCols []string `json:"pk_cols,omitempty"` // 可选手动指定主键列（留空自动通过 catalog 自省主键）
	Limit  int      `json:"limit,omitempty"`   // 每表最大抓取行数（默认 15，上限 50）
}

// RecordScenarioDMLStep 在回滚沙盒中试跑的一步业务 DML 操作（支持 expect_error=true 反面教材物理拦截录制）
type RecordScenarioDMLStep struct {
	Title            string `json:"title"`
	Note             string `json:"note,omitempty"`
	SQL              string `json:"sql"`
	ExpectError      bool   `json:"expect_error,omitempty"`      // 可选：true 表示反面教材步骤，预期被数据库 CHECK/唯一索引/外键约束物理拦截
	GuardrailSummary string `json:"guardrail_summary,omitempty"` // 可选（expect_error=true 时生效）：面向业务方的大白话防呆红线解读
}

// RecordScenarioDiffRequest 场景行级变更 Diff 录制入参（支持「真库回滚沙盒自动录制」与「离线前后快照对比」两种模式）
type RecordScenarioDiffRequest struct {
	DiagramID      string                            `json:"diagram_id,omitempty"`
	Title          string                            `json:"title,omitempty"`
	Category       string                            `json:"category,omitempty"`
	ConnID         string                            `json:"conn_id,omitempty"`
	Database       string                            `json:"database,omitempty"`
	Schema         string                            `json:"schema,omitempty"`
	WatchTables    []RecordScenarioWatchTable        `json:"watch_tables,omitempty"`
	DMLSteps       []RecordScenarioDMLStep           `json:"dml_steps,omitempty"`
	BeforeDatasets []storage.ERScenarioSampleDataset `json:"before_datasets,omitempty"` // 离线快照模式：变更前数据集（如 sample_entity_graph 结果）
	AfterDatasets  []storage.ERScenarioSampleDataset `json:"after_datasets,omitempty"`  // 离线快照模式：变更后数据集
	PKByTable      map[string][]string               `json:"pk_by_table,omitempty"`     // 离线快照模式：按表名指定主键列
	SaveToDiagram  bool                              `json:"save_to_diagram,omitempty"` // true 时直接写入 diagram_id 的 scenarios 表
	TimeoutSeconds int                               `json:"timeout_seconds,omitempty"`
	MaskSensitive  bool                              `json:"-"`
	Sanitize       func(colName, raw string) string  `json:"-"`
}

// RecordScenarioDiffResult 场景行级变更录制结果（直接产出兼容 upsert_er_scenarios 的完整 ERScenario）
type RecordScenarioDiffResult struct {
	Mode               string             `json:"mode"` // rollback_sandbox | snapshot_diff
	RolledBack         bool               `json:"rolled_back,omitempty"`
	SavedToDiagram     bool               `json:"saved_to_diagram,omitempty"`
	AddedRowCount      int                `json:"added_row_count"`
	ModifiedRowCount   int                `json:"modified_row_count"`
	DeprecatedRowCount int                `json:"deprecated_row_count"`
	BlockedStepCount   int                `json:"blocked_step_count,omitempty"`
	Scenario           storage.ERScenario `json:"scenario"`
	Notes              []string           `json:"notes" nullable:"false"`
	DurationMs         int64              `json:"duration_ms"`
}

// RecordScenarioDiff 自动录制业务操作前后的表行级 Diff，直接产出带 steps[].row_highlights 与 sample_datasets 的 ER 2.0 场景对象。
// - 模式 1（离线快照对比）：传入 before_datasets + after_datasets，纯内存按主键对齐计算 added/modified/deprecated，零数据库写权限要求；
// - 模式 2（回滚沙盒自动录制）：传入 conn_id + watch_tables + dml_steps，在独立物理连接未提交事务内逐步试跑 DML 并前后抓数，退出强制 ROLLBACK，真实库零污染。
func (s *Service) RecordScenarioDiff(
	ctx context.Context,
	req RecordScenarioDiffRequest,
	access storage.ERDiagramAccessContext,
) (RecordScenarioDiffResult, error) {
	start := time.Now()
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "场景演练：业务状态流转行级 Diff"
	}
	cat := strings.TrimSpace(req.Category)
	if cat == "" {
		cat = "use_case"
	}

	// 模式 1：纯内存快照对比（适合只读连接或前后两次 sample_entity_graph 结果）
	if len(req.BeforeDatasets) > 0 || len(req.AfterDatasets) > 0 {
		sc, added, mod, dep := BuildScenarioFromSnapshotDiff(title, cat, req.BeforeDatasets, req.AfterDatasets, req.PKByTable)
		res := RecordScenarioDiffResult{
			Mode:               "snapshot_diff",
			AddedRowCount:      added,
			ModifiedRowCount:   mod,
			DeprecatedRowCount: dep,
			Scenario:           sc,
			Notes:              []string{"已按主键/业务键对齐前后数据集快照并自动生成 added/modified/deprecated 行级变更高亮。"},
			DurationMs:         time.Since(start).Milliseconds(),
		}
		if req.SaveToDiagram && strings.TrimSpace(req.DiagramID) != "" {
			if _, err := s.UpsertERScenariosWithOptions(ctx, req.DiagramID, []storage.ERScenario{sc}, false, false, access); err != nil {
				return res, err
			}
			res.SavedToDiagram = true
		}
		return res, nil
	}

	// 模式 2：真库回滚沙盒分步试跑 DML 录制
	if s.store == nil || s.drivers == nil {
		return RecordScenarioDiffResult{}, core.NewError(core.CodeInternal, "配置仓库或驱动注册表未初始化", nil)
	}
	connID := strings.TrimSpace(req.ConnID)
	dbName := strings.TrimSpace(req.Database)
	defaultSch := strings.TrimSpace(req.Schema)
	if connID == "" && strings.TrimSpace(req.DiagramID) != "" {
		if rec, gErr := s.store.GetERDiagramForAccess(ctx, req.DiagramID, access); gErr == nil {
			connID = rec.ConnID
			if dbName == "" {
				dbName = rec.Database
			}
			if defaultSch == "" {
				defaultSch = rec.Schema
			}
		}
	}
	if connID == "" {
		return RecordScenarioDiffResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 conn_id（或传 before_datasets + after_datasets 走离线快照对比模式）", nil)
	}
	if len(req.WatchTables) == 0 {
		return RecordScenarioDiffResult{}, core.NewError(core.CodeBadRequest, "回滚沙盒录制模式必须指定 watch_tables 监控表列表", nil)
	}
	if len(req.DMLSteps) == 0 {
		return RecordScenarioDiffResult{}, core.NewError(core.CodeBadRequest, "回滚沙盒录制模式必须指定至少 1 个 dml_steps 操作步骤", nil)
	}

	if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
		if _, ok := access.AllowedConnIDs[connID]; !ok {
			return RecordScenarioDiffResult{}, core.NewError(core.CodeForbidden, "连接不在当前允许访问的白名单中: "+connID, nil)
		}
	}
	okAcc, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
	if accErr != nil {
		return RecordScenarioDiffResult{}, accErr
	}
	if !okAcc {
		return RecordScenarioDiffResult{}, core.NewError(core.CodeForbidden, "无权访问目标数据库连接", nil)
	}

	prof, err := s.store.GetConnectionWithSecrets(ctx, connID)
	if err != nil {
		return RecordScenarioDiffResult{}, err
	}
	if dbName != "" {
		prof.Database = dbName
	}
	dial := prof.Driver

	// 校验所有步骤 SQL 均通过回滚沙盒安全闸门（防 COMMIT / ROLLBACK 逃逸）
	for i, st := range req.DMLSteps {
		if _, vErr := query.ValidateRollbackSandboxSQL(dial, st.SQL); vErr != nil {
			return RecordScenarioDiffResult{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("dml_steps[%d] (%s) 校验失败: %s", i, st.Title, vErr.Error()), vErr)
		}
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 20
	}
	if timeoutSec > 60 {
		timeoutSec = 60
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	conn, err := s.drivers.Open(runCtx, prof)
	if err != nil {
		return RecordScenarioDiffResult{}, err
	}
	txStarted := false
	rolledBack := false
	defer func() {
		cleanCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cCancel()
		if txStarted {
			_, _ = conn.ExecPlain(cleanCtx, "ROLLBACK")
			rolledBack = true
		}
		_ = conn.Close()
	}()

	prov, _ := catalog.ProviderFor(dial)

	// 自动补全每张监控表的主键列
	pkByTable := make(map[string][]string, len(req.WatchTables))
	for _, wt := range req.WatchTables {
		sch := strings.TrimSpace(wt.Schema)
		if sch == "" {
			sch = defaultSch
		}
		pks := wt.PKCols
		if len(pks) == 0 && prov != nil {
			if ts, iErr := prov.IntrospectTable(runCtx, conn, sch, wt.Table); iErr == nil && ts != nil {
				for _, c := range ts.Columns {
					if c.IsPrimaryKey {
						pks = append(pks, c.Name)
					}
				}
			}
		}
		pkByTable[strings.ToLower(strings.TrimSpace(wt.Table))] = pks
	}

	// 开启独占可回滚事务
	switch dial.Family() {
	case core.FamilyPGLike:
		if _, err := conn.ExecPlain(runCtx, "BEGIN"); err != nil {
			return RecordScenarioDiffResult{}, err
		}
		_, _ = conn.ExecPlain(runCtx, "SET LOCAL lock_timeout = '2000ms'")
		_, _ = conn.ExecPlain(runCtx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeoutSec*1000))
	case core.FamilyMySQLLike:
		_, _ = conn.ExecPlain(runCtx, "SET SESSION innodb_lock_wait_timeout = 2")
		if _, err := conn.ExecPlain(runCtx, "START TRANSACTION"); err != nil {
			return RecordScenarioDiffResult{}, err
		}
	case core.FamilyTSQL:
		_, _ = conn.ExecPlain(runCtx, "SET LOCK_TIMEOUT 2000")
		if _, err := conn.ExecPlain(runCtx, "BEGIN TRANSACTION"); err != nil {
			return RecordScenarioDiffResult{}, err
		}
	default:
		if _, err := conn.ExecPlain(runCtx, "BEGIN"); err != nil {
			return RecordScenarioDiffResult{}, err
		}
	}
	txStarted = true

	captureSnapshot := func() ([]storage.ERScenarioSampleDataset, error) {
		out := make([]storage.ERScenarioSampleDataset, 0, len(req.WatchTables))
		for _, wt := range req.WatchTables {
			sch := strings.TrimSpace(wt.Schema)
			if sch == "" {
				sch = defaultSch
			}
			lim := wt.Limit
			if lim <= 0 {
				lim = 15
			}
			if lim > 50 {
				lim = 50
			}
			qt := dialect.QuoteIdent(wt.Table, dial, core.QuoteAuto)
			if sch != "" && dial.Family() != core.FamilySQLite {
				qt = dialect.QuoteIdent(sch, dial, core.QuoteAuto) + "." + qt
			}
			baseSQL := "SELECT * FROM " + qt
			if w := strings.TrimSpace(wt.Where); w != "" {
				// 防止 WHERE 注入多语句
				if strings.Contains(w, ";") {
					return nil, core.NewError(core.CodeBadRequest, "watch_tables.where 禁止包含分号", nil)
				}
				baseSQL += " WHERE " + w
			}
			if pks := pkByTable[strings.ToLower(strings.TrimSpace(wt.Table))]; len(pks) > 0 {
				quotedPKs := make([]string, len(pks))
				for i, pk := range pks {
					quotedPKs[i] = dialect.QuoteIdent(pk, dial, core.QuoteAuto)
				}
				baseSQL += " ORDER BY " + strings.Join(quotedPKs, ", ")
			}
			sqlQ := applyDialectRowLimit(dial, baseSQL, lim)
			cur, qErr := conn.Query(runCtx, sqlQ)
			if qErr != nil {
				return nil, qErr
			}
			cols := cur.Columns()
			colNames := make([]string, len(cols))
			for ci, c := range cols {
				colNames[ci] = c.Name
			}
			chunk, _, nErr := cur.NextChunk(runCtx, lim)
			_ = cur.Close()
			if nErr != nil {
				return nil, nErr
			}
			rows := make([]map[string]any, 0, len(chunk))
			for _, r := range chunk {
				m := make(map[string]any, len(colNames))
				for ci, v := range r {
					if ci >= len(colNames) {
						break
					}
					if v.Kind == core.KindNull {
						m[colNames[ci]] = nil
					} else {
						val := v.DisplayString()
						if req.MaskSensitive {
							if req.Sanitize != nil {
								val = req.Sanitize(colNames[ci], val)
							} else {
								val = defaultProfileSanitizer(colNames[ci], val)
							}
						}
						m[colNames[ci]] = val
					}
				}
				rows = append(rows, m)
			}
			tblRef := wt.Table
			if sch != "" && dial.Family() != core.FamilySQLite {
				tblRef = sch + "." + wt.Table
			}
			out = append(out, storage.ERScenarioSampleDataset{
				Table:   tblRef,
				Caption: wt.Table + " 状态快照",
				Rows:    rows,
			})
		}
		return out, nil
	}

	// 抓拍初始 T0
	prevSnap, err := captureSnapshot()
	if err != nil {
		return RecordScenarioDiffResult{}, err
	}

	// 合并后的最终 sample_datasets（保留所有监控表的最终行 + 被物理删除的旧行）与分步步骤
	finalDatasets := cloneSampleDatasets(prevSnap)
	rowKeyToIndex := make([]map[string]int, len(finalDatasets))
	for di, ds := range finalDatasets {
		pks := pkByTable[strings.ToLower(stripTableSchema(ds.Table))]
		rowKeyToIndex[di] = make(map[string]int, len(ds.Rows))
		for ri, row := range ds.Rows {
			rowKeyToIndex[di][buildRowPKSignature(row, pks)] = ri
		}
	}

	steps := make([]storage.ERScenarioStep, 0, len(req.DMLSteps)+1)
	initFocus := make([]string, 0, len(finalDatasets))
	for _, ds := range finalDatasets {
		initFocus = append(initFocus, ds.Table)
	}
	steps = append(steps, storage.ERScenarioStep{
		Title:       "0. 初始数据基线",
		Note:        "业务操作执行前各关联表数据基线快照",
		FocusTables: initFocus,
	})

	totalAdded, totalMod, totalDep, totalBlocked := 0, 0, 0, 0
	var mdBuf strings.Builder
	fmt.Fprintf(&mdBuf, "### %s\n\n通过 DBStudio 事务回滚沙盒自动录制（真实数据库零变更）。\n\n", title)

	for stepIdx, dml := range req.DMLSteps {
		spans := query.SplitSQL(dial, dml.SQL)

		// 反面教材防呆拦截演练（expect_error=true）：套用 SAVEPOINT 独立试跑违规 SQL，捕获真实数据库拒签约束并回滚该子步
		if dml.ExpectError {
			spName := fmt.Sprintf("dbs_sc_blk_%d", stepIdx+1)
			if dial.Family() == core.FamilyTSQL {
				_, _ = conn.ExecPlain(runCtx, "SAVE TRANSACTION "+spName)
			} else {
				_, _ = conn.ExecPlain(runCtx, "SAVEPOINT "+spName)
			}
			var blockedErr error
			for _, sp := range spans {
				if _, eErr := conn.ExecPlain(runCtx, sp.SQL); eErr != nil {
					blockedErr = eErr
					break
				}
			}
			// 无论是否报错均回滚到子保存点，保持外层事务健康继续后续步骤
			if dial.Family() == core.FamilyTSQL {
				_, _ = conn.ExecPlain(runCtx, "ROLLBACK TRANSACTION "+spName)
			} else {
				_, _ = conn.ExecPlain(runCtx, "ROLLBACK TO SAVEPOINT "+spName)
				if dial.Family() != core.FamilyOracleLike {
					_, _ = conn.ExecPlain(runCtx, "RELEASE SAVEPOINT "+spName)
				}
			}
			if blockedErr == nil {
				return RecordScenarioDiffResult{}, core.NewError(
					core.CodeBadRequest,
					fmt.Sprintf("反面教材步骤 %d (%s) 预期被数据库物理拦截，但违规 SQL 却意外执行成功！请检查目标表的 CHECK / 唯一索引 / 外键约束是否生效。", stepIdx+1, dml.Title),
					nil,
				)
			}

			ruleName, errSummary := extractBlockedGuardrailInfo(blockedErr)
			stTitle := strings.TrimSpace(dml.Title)
			if stTitle == "" {
				stTitle = fmt.Sprintf("反面拦截 %d：违规写入已被数据库拒签", stepIdx+1)
			}
			stNote := strings.TrimSpace(dml.GuardrailSummary)
			if stNote == "" {
				stNote = strings.TrimSpace(dml.Note)
			}
			if stNote == "" {
				stNote = fmt.Sprintf("违规操作触发物理约束 [%s]，已被数据库内核当场拦截，零脏数据落库。", ruleName)
			}
			var focusTbls []string
			seenT := make(map[string]bool)
			for _, ref := range query.ExtractTableRefs(dial, dml.SQL) {
				if ref.Table != "" && !seenT[strings.ToLower(ref.Table)] {
					seenT[strings.ToLower(ref.Table)] = true
					focusTbls = append(focusTbls, ref.Table)
				}
			}
			if len(focusTbls) == 0 {
				for _, ds := range finalDatasets {
					focusTbls = append(focusTbls, ds.Table)
				}
			}
			st := storage.ERScenarioStep{
				Title:        stTitle,
				Note:         stNote,
				StepKind:     "blocked",
				BlockedRule:  ruleName,
				BlockedError: errSummary,
				FocusTables:  focusTbls,
			}
			steps = append(steps, st)
			totalBlocked++
			fmt.Fprintf(&mdBuf, "#### [防呆拦截] %s\n\n> **已被数据库物理拦截**：规则 `%s` — %s\n\n%s\n\n```sql\n%s\n```\n\n",
				stTitle, ruleName, errSummary, stNote, strings.TrimSpace(dml.SQL))
			continue
		}

		for _, sp := range spans {
			if _, eErr := conn.ExecPlain(runCtx, sp.SQL); eErr != nil {
				return RecordScenarioDiffResult{}, core.NewError(core.CodeInternal, fmt.Sprintf("执行步骤 %d (%s) SQL 失败: %s", stepIdx+1, dml.Title, eErr.Error()), eErr)
			}
		}
		curSnap, sErr := captureSnapshot()
		if sErr != nil {
			return RecordScenarioDiffResult{}, sErr
		}

		st := storage.ERScenarioStep{
			Title:        strings.TrimSpace(dml.Title),
			Note:         strings.TrimSpace(dml.Note),
			FocusColumns: map[string][]string{},
		}
		if st.Title == "" {
			st.Title = fmt.Sprintf("步骤 %d", stepIdx+1)
		}
		focusTblSet := make(map[string]bool)
		hlDSSet := make(map[int]bool)

		for di := range curSnap {
			pks := pkByTable[strings.ToLower(stripTableSchema(curSnap[di].Table))]
			prevMap := indexRowsByPK(prevSnap[di].Rows, pks)
			curMap := indexRowsByPK(curSnap[di].Rows, pks)

			// 检查新增与修改
			for _, curRow := range curSnap[di].Rows {
				sig := buildRowPKSignature(curRow, pks)
				prevRow, existed := prevMap[sig]
				if !existed {
					// 新增行：追加到 finalDatasets[di]
					rowIdx, okIdx := rowKeyToIndex[di][sig]
					if !okIdx {
						rowIdx = len(finalDatasets[di].Rows)
						finalDatasets[di].Rows = append(finalDatasets[di].Rows, curRow)
						rowKeyToIndex[di][sig] = rowIdx
					} else {
						finalDatasets[di].Rows[rowIdx] = curRow
					}
					st.RowHighlights = append(st.RowHighlights, storage.ERScenarioRowHighlight{
						DatasetIndex: di,
						RowIndex:     rowIdx,
						Kind:         "added",
						Note:         "新增记录",
					})
					focusTblSet[curSnap[di].Table] = true
					hlDSSet[di] = true
					totalAdded++
					continue
				}

				changedCols, diffDesc, softDeleted := diffTwoDataRows(prevRow, curRow)
				if len(changedCols) > 0 {
					rowIdx, okIdx := rowKeyToIndex[di][sig]
					if !okIdx {
						rowIdx = len(finalDatasets[di].Rows)
						finalDatasets[di].Rows = append(finalDatasets[di].Rows, curRow)
						rowKeyToIndex[di][sig] = rowIdx
					} else {
						finalDatasets[di].Rows[rowIdx] = curRow
					}
					kind := "modified"
					if softDeleted {
						kind = "deprecated"
					}
					st.RowHighlights = append(st.RowHighlights, storage.ERScenarioRowHighlight{
						DatasetIndex:   di,
						RowIndex:       rowIdx,
						Kind:           kind,
						ChangedColumns: changedCols,
						Note:           diffDesc,
					})
					focusTblSet[curSnap[di].Table] = true
					hlDSSet[di] = true
					st.FocusColumns[curSnap[di].Table] = mergeUniqueStrings(st.FocusColumns[curSnap[di].Table], changedCols)
					finalDatasets[di].HighlightColumns = mergeUniqueStrings(finalDatasets[di].HighlightColumns, changedCols)
					if softDeleted {
						totalDep++
					} else {
						totalMod++
					}
				}
			}

			// 检查被物理删除的行
			for sig := range prevMap {
				if _, still := curMap[sig]; !still {
					if rowIdx, okIdx := rowKeyToIndex[di][sig]; okIdx {
						st.RowHighlights = append(st.RowHighlights, storage.ERScenarioRowHighlight{
							DatasetIndex: di,
							RowIndex:     rowIdx,
							Kind:         "deprecated",
							Note:         "记录已删除",
						})
						focusTblSet[curSnap[di].Table] = true
						hlDSSet[di] = true
						totalDep++
					}
				}
			}
		}

		for t := range focusTblSet {
			st.FocusTables = append(st.FocusTables, t)
		}
		sort.Strings(st.FocusTables)
		for di := range hlDSSet {
			st.HighlightDatasets = append(st.HighlightDatasets, di)
		}
		sort.Ints(st.HighlightDatasets)
		if len(st.FocusColumns) == 0 {
			st.FocusColumns = nil
		}
		steps = append(steps, st)

		fmt.Fprintf(&mdBuf, "#### %s\n", st.Title)
		if st.Note != "" {
			fmt.Fprintf(&mdBuf, "%s\n\n", st.Note)
		}
		fmt.Fprintf(&mdBuf, "```sql\n%s\n```\n\n", strings.TrimSpace(dml.SQL))
		prevSnap = curSnap
	}

	// 显式立即回滚以准确反映 rolledBack
	_, _ = conn.ExecPlain(runCtx, "ROLLBACK")
	txStarted = false
	rolledBack = true

	bindings := make([]storage.ERScenarioBinding, 0, len(finalDatasets))
	for _, ds := range finalDatasets {
		bindings = append(bindings, storage.ERScenarioBinding{
			Target:  ds.Table,
			Columns: ds.HighlightColumns,
			Role:    "录制监控表",
		})
	}

	sc := storage.ERScenario{
		Title:          title,
		Category:       cat,
		Tags:           []string{"auto-recorded"},
		Bindings:       bindings,
		Markdown:       mdBuf.String(),
		SampleDatasets: finalDatasets,
		Steps:          steps,
	}

	res := RecordScenarioDiffResult{
		Mode:               "rollback_sandbox",
		RolledBack:         rolledBack,
		AddedRowCount:      totalAdded,
		ModifiedRowCount:   totalMod,
		DeprecatedRowCount: totalDep,
		BlockedStepCount:   totalBlocked,
		Scenario:           sc,
		Notes: []string{
			fmt.Sprintf("已在独立回滚沙盒中试跑 %d 步业务 DML，自动识别 +%d 新增 / ~%d 修改 / -%d 废弃行级变更及 %d 步数据库物理拦截（防呆红线验证），退出前已强制 ROLLBACK。", len(req.DMLSteps), totalAdded, totalMod, totalDep, totalBlocked),
		},
		DurationMs: time.Since(start).Milliseconds(),
	}

	if req.SaveToDiagram && strings.TrimSpace(req.DiagramID) != "" {
		if _, err := s.UpsertERScenariosWithOptions(ctx, req.DiagramID, []storage.ERScenario{sc}, false, false, access); err != nil {
			return res, err
		}
		res.SavedToDiagram = true
	}
	return res, nil
}

// BuildScenarioFromSnapshotDiff 纯函数比对前后两份 sample_datasets（如两次 sample_entity_graph 采样结果），直接生成 ERScenario 行级 Diff
func BuildScenarioFromSnapshotDiff(
	title, category string,
	before, after []storage.ERScenarioSampleDataset,
	pkByTable map[string][]string,
) (sc storage.ERScenario, addedCount, modCount, depCount int) {
	beforeByTbl := make(map[string]storage.ERScenarioSampleDataset, len(before))
	afterByTbl := make(map[string]storage.ERScenarioSampleDataset, len(after))
	var tblOrder []string
	seenTbl := make(map[string]bool)
	for _, ds := range before {
		k := strings.ToLower(strings.TrimSpace(ds.Table))
		beforeByTbl[k] = ds
		if !seenTbl[k] {
			seenTbl[k] = true
			tblOrder = append(tblOrder, ds.Table)
		}
	}
	for _, ds := range after {
		k := strings.ToLower(strings.TrimSpace(ds.Table))
		afterByTbl[k] = ds
		if !seenTbl[k] {
			seenTbl[k] = true
			tblOrder = append(tblOrder, ds.Table)
		}
	}

	mergedDatasets := make([]storage.ERScenarioSampleDataset, 0, len(tblOrder))
	var highlights []storage.ERScenarioRowHighlight
	focusCols := make(map[string][]string)
	var focusTables []string
	var hlDS []int

	for di, tblName := range tblOrder {
		k := strings.ToLower(strings.TrimSpace(tblName))
		bDS := beforeByTbl[k]
		aDS := afterByTbl[k]
		pks := pkByTable[tblName]
		if len(pks) == 0 {
			pks = pkByTable[k]
		}
		if len(pks) == 0 {
			pks = pkByTable[strings.ToLower(stripTableSchema(tblName))]
		}
		if len(pks) == 0 {
			// 自动启发常见主键列名 id
			pks = inferDefaultPKCols(bDS.Rows, aDS.Rows)
		}

		bMap := indexRowsByPK(bDS.Rows, pks)
		aMap := indexRowsByPK(aDS.Rows, pks)
		outDS := storage.ERScenarioSampleDataset{
			Table:            tblName,
			Caption:          defaultIfEmpty(aDS.Caption, bDS.Caption),
			HighlightColumns: append([]string(nil), aDS.HighlightColumns...),
			Rows:             make([]map[string]any, 0, len(aDS.Rows)+len(bDS.Rows)),
		}
		tableTouched := false

		for _, aRow := range aDS.Rows {
			sig := buildRowPKSignature(aRow, pks)
			rowIdx := len(outDS.Rows)
			outDS.Rows = append(outDS.Rows, aRow)
			bRow, existed := bMap[sig]
			if !existed {
				highlights = append(highlights, storage.ERScenarioRowHighlight{
					DatasetIndex: di,
					RowIndex:     rowIdx,
					Kind:         "added",
					Note:         "新增行",
				})
				addedCount++
				tableTouched = true
				continue
			}
			changedCols, diffDesc, softDel := diffTwoDataRows(bRow, aRow)
			if len(changedCols) > 0 {
				kind := "modified"
				if softDel {
					kind = "deprecated"
					depCount++
				} else {
					modCount++
				}
				highlights = append(highlights, storage.ERScenarioRowHighlight{
					DatasetIndex:   di,
					RowIndex:       rowIdx,
					Kind:           kind,
					ChangedColumns: changedCols,
					Note:           diffDesc,
				})
				focusCols[tblName] = mergeUniqueStrings(focusCols[tblName], changedCols)
				outDS.HighlightColumns = mergeUniqueStrings(outDS.HighlightColumns, changedCols)
				tableTouched = true
			}
		}

		for _, bRow := range bDS.Rows {
			sig := buildRowPKSignature(bRow, pks)
			if _, still := aMap[sig]; !still {
				rowIdx := len(outDS.Rows)
				outDS.Rows = append(outDS.Rows, bRow)
				highlights = append(highlights, storage.ERScenarioRowHighlight{
					DatasetIndex: di,
					RowIndex:     rowIdx,
					Kind:         "deprecated",
					Note:         "操作后记录已移除",
				})
				depCount++
				tableTouched = true
			}
		}

		if tableTouched {
			focusTables = append(focusTables, tblName)
			hlDS = append(hlDS, di)
		}
		mergedDatasets = append(mergedDatasets, outDS)
	}

	bindings := make([]storage.ERScenarioBinding, 0, len(mergedDatasets))
	for _, ds := range mergedDatasets {
		bindings = append(bindings, storage.ERScenarioBinding{
			Target:  ds.Table,
			Columns: ds.HighlightColumns,
		})
	}
	steps := []storage.ERScenarioStep{
		{
			Title:             "1. 业务变更行级 Diff",
			Note:              fmt.Sprintf("共捕获 +%d 新增、~%d 修改、-%d 废弃/删除记录", addedCount, modCount, depCount),
			FocusTables:       focusTables,
			FocusColumns:      focusCols,
			HighlightDatasets: hlDS,
			RowHighlights:     highlights,
		},
	}

	sc = storage.ERScenario{
		Title:          title,
		Category:       category,
		Tags:           []string{"snapshot-diff"},
		Bindings:       bindings,
		Markdown:       fmt.Sprintf("### %s\n\n前后快照比对结果：新增 **%d** 行，修改 **%d** 行，废弃/移除 **%d** 行。", title, addedCount, modCount, depCount),
		SampleDatasets: mergedDatasets,
		Steps:          steps,
	}
	return sc, addedCount, modCount, depCount
}

func cloneSampleDatasets(in []storage.ERScenarioSampleDataset) []storage.ERScenarioSampleDataset {
	out := make([]storage.ERScenarioSampleDataset, len(in))
	for i, ds := range in {
		rows := make([]map[string]any, len(ds.Rows))
		for ri, r := range ds.Rows {
			cp := make(map[string]any, len(r))
			for k, v := range r {
				cp[k] = v
			}
			rows[ri] = cp
		}
		out[i] = storage.ERScenarioSampleDataset{
			Table:            ds.Table,
			Caption:          ds.Caption,
			HighlightColumns: append([]string(nil), ds.HighlightColumns...),
			Rows:             rows,
		}
	}
	return out
}

func stripTableSchema(raw string) string {
	if dot := strings.LastIndexByte(raw, '.'); dot >= 0 && dot+1 < len(raw) {
		return raw[dot+1:]
	}
	return raw
}

func inferDefaultPKCols(beforeRows, afterRows []map[string]any) []string {
	sample := beforeRows
	if len(sample) == 0 {
		sample = afterRows
	}
	if len(sample) == 0 {
		return nil
	}
	for k := range sample[0] {
		if strings.EqualFold(k, "id") {
			return []string{k}
		}
	}
	return nil
}

func buildRowPKSignature(row map[string]any, pks []string) string {
	if len(pks) > 0 {
		parts := make([]string, len(pks))
		foundAny := false
		for i, pk := range pks {
			for k, v := range row {
				if strings.EqualFold(k, pk) {
					parts[i] = fmt.Sprint(v)
					foundAny = true
					break
				}
			}
		}
		if foundAny {
			return "pk::" + strings.Join(parts, "|")
		}
	}
	b, _ := json.Marshal(row)
	return "raw::" + string(b)
}

func indexRowsByPK(rows []map[string]any, pks []string) map[string]map[string]any {
	m := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		m[buildRowPKSignature(r, pks)] = r
	}
	return m
}

func diffTwoDataRows(before, after map[string]any) (changedCols []string, summary string, softDeleted bool) {
	keysSet := make(map[string]bool, len(before)+len(after))
	for k := range before {
		keysSet[k] = true
	}
	for k := range after {
		keysSet[k] = true
	}
	keys := make([]string, 0, len(keysSet))
	for k := range keysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var notes []string
	for _, k := range keys {
		bv, bOK := before[k]
		av, aOK := after[k]
		bs := formatDiffVal(bv, bOK)
		as := formatDiffVal(av, aOK)
		if bs == as {
			continue
		}
		changedCols = append(changedCols, k)
		low := strings.ToLower(k)
		if (low == "is_del" || low == "is_deleted" || low == "del_flag") && (bs == "0" || bs == "false") && (as == "1" || as == "true") {
			softDeleted = true
		}
		if (low == "deleted_at" || low == "delete_time") && bs == "NULL" && as != "NULL" {
			softDeleted = true
		}
		if len(notes) < 3 {
			notes = append(notes, fmt.Sprintf("%s: %s → %s", k, ClipDisplayText(bs, 32), ClipDisplayText(as, 32)))
		}
	}
	if len(changedCols) > 3 {
		notes = append(notes, fmt.Sprintf("等共 %d 列变更", len(changedCols)))
	}
	return changedCols, strings.Join(notes, "；"), softDeleted
}

func formatDiffVal(v any, ok bool) string {
	if !ok || v == nil {
		return "NULL"
	}
	return fmt.Sprint(v)
}

func mergeUniqueStrings(base, extra []string) []string {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, s := range base {
		low := strings.ToLower(strings.TrimSpace(s))
		if low != "" && !seen[low] {
			seen[low] = true
			out = append(out, s)
		}
	}
	for _, s := range extra {
		low := strings.ToLower(strings.TrimSpace(s))
		if low != "" && !seen[low] {
			seen[low] = true
			out = append(out, s)
		}
	}
	return out
}

var (
	rePGConstraintQuote = regexp.MustCompile(`(?i)(?:constraint|index)\s+"([^"]+)"`)
	reSQLiteConstraint  = regexp.MustCompile(`(?i)(CHECK|UNIQUE|FOREIGN KEY|NOT NULL)\s+constraint\s+failed:\s*([^\n]+)`)
)

// extractBlockedGuardrailInfo 从结构化 core.DbError 或底层报错文本中提取触发拦截的约束名与简洁回执摘要
func extractBlockedGuardrailInfo(err error) (ruleName, errSummary string) {
	if err == nil {
		return "DB_CONSTRAINT", ""
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) && dbErr != nil {
		ruleName = strings.TrimSpace(dbErr.Constraint)
		parts := make([]string, 0, 3)
		if dbErr.SQLState != "" {
			parts = append(parts, "SQLState="+dbErr.SQLState)
		}
		if dbErr.Message != "" {
			parts = append(parts, strings.TrimSpace(dbErr.Message))
		}
		if dbErr.Detail != "" {
			parts = append(parts, strings.TrimSpace(dbErr.Detail))
		}
		errSummary = strings.Join(parts, " | ")
	}
	if errSummary == "" {
		errSummary = strings.TrimSpace(err.Error())
	}
	if ruleName == "" {
		if m := rePGConstraintQuote.FindStringSubmatch(errSummary); len(m) == 2 {
			ruleName = m[1]
		} else if m := reSQLiteConstraint.FindStringSubmatch(errSummary); len(m) == 3 {
			ruleName = strings.ToUpper(m[1]) + ": " + strings.TrimSpace(m[2])
		} else {
			low := strings.ToLower(errSummary)
			switch {
			case strings.Contains(low, "check constraint"):
				ruleName = "CHECK 物理约束"
			case strings.Contains(low, "unique") || strings.Contains(low, "duplicate key"):
				ruleName = "UNIQUE 唯一约束"
			case strings.Contains(low, "foreign key"):
				ruleName = "FOREIGN KEY 外键约束"
			case strings.Contains(low, "not null") || strings.Contains(low, "not-null"):
				ruleName = "NOT NULL 非空约束"
			default:
				ruleName = "数据库物理约束拦截"
			}
		}
	}
	return ruleName, ClipDisplayText(errSummary, 180)
}
