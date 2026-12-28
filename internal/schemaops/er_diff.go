package schemaops

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERTableDiffItem ER 设计蓝图与线上真实库的单表漂移项
type ERTableDiffItem struct {
	TableID         string   `json:"table_id"`
	IsDraft         bool     `json:"is_draft"`
	Status          string   `json:"status" enum:"uncreated_draft,promotable_draft,drifted,missing_in_db"`
	Summary         string   `json:"summary"`
	SyncStatements  []string `json:"sync_statements" nullable:"false"`
	Warnings        []string `json:"warnings,omitempty"`
	RequiresRebuild bool     `json:"requires_rebuild,omitempty"`
}

// ERPlannedFKDiffItem 设计态规划外键的落库状态项
type ERPlannedFKDiffItem struct {
	EdgeID         string         `json:"edge_id"`
	Source         string         `json:"source"`
	Target         string         `json:"target"`
	ColumnPairs    []ERColumnPair `json:"column_pairs"`
	Status         string         `json:"status" enum:"pending,fulfilled,source_uncreated"`
	SyncStatements []string       `json:"sync_statements,omitempty"`
}

// ERDBDiffResult ER 图设计蓝图 vs 线上实库漂移巡检报告（二期核心：正反向闭环）
type ERDBDiffResult struct {
	DiagramID         string                `json:"diagram_id"`
	DiagramName       string                `json:"diagram_name"`
	ConnID            string                `json:"conn_id"`
	Database          string                `json:"database,omitempty"`
	Schema            string                `json:"schema,omitempty"`
	Dialect           string                `json:"dialect"`
	InSync            bool                  `json:"in_sync"`
	TableDiffs        []ERTableDiffItem     `json:"table_diffs" nullable:"false"`
	PlannedFKDiffs    []ERPlannedFKDiffItem `json:"planned_fk_diffs" nullable:"false"`
	AllSyncStatements []string              `json:"all_sync_statements" nullable:"false"`
	SummaryText       string                `json:"summary_text"`
}

// DiffERWithDB 对比已保存 ER 图（含设计草稿表与规划外键）和目标数据库连接实库现状，输出差异清单与 47 方言权威对齐 DDL
func (s *Service) DiffERWithDB(
	ctx context.Context,
	diagramID string,
	access storage.ERDiagramAccessContext,
) (ERDBDiffResult, error) {
	if s.store == nil {
		return ERDBDiffResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	rec, err := s.store.GetERDiagramForAccess(ctx, diagramID, access)
	if err != nil {
		return ERDBDiffResult{}, err
	}
	return s.diffERRecordWithDB(ctx, rec, access)
}

func (s *Service) diffERRecordWithDB(
	ctx context.Context,
	rec storage.SavedERDiagram,
	access storage.ERDiagramAccessContext,
) (ERDBDiffResult, error) {
	connID := strings.TrimSpace(rec.ConnID)
	if connID == "" {
		return ERDBDiffResult{}, core.NewError(core.CodeBadRequest, "该 ER 图未绑定数据库连接，无法执行与线上实库的漂移比对（可先通过 update_er_diagram 或 apply_er_ddl 传入 conn_id 绑定目标库）", nil)
	}
	if access.RestrictConnScope {
		if _, ok := access.AllowedConnIDs[connID]; !ok {
			return ERDBDiffResult{}, core.NewError(core.CodeForbidden, "连接不在当前允许访问的白名单中: "+connID, nil)
		}
	}
	okAccess, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
	if accErr != nil {
		return ERDBDiffResult{}, accErr
	}
	if !okAccess {
		return ERDBDiffResult{}, core.NewError(core.CodeForbidden, "无权访问该 ER 图绑定的私有数据库连接", nil)
	}

	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		return ERDBDiffResult{}, core.NewError(core.CodeInternal, err.Error(), err)
	}

	openRes, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: rec.Database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return ERDBDiffResult{}, core.NewError(core.CodeConnFailed, "连接数据库执行漂移比对失败: "+err.Error(), err)
	}
	defer s.sessions.Close(context.Background(), openRes.SessionID)

	emitOpts, _, err := s.resolveEmitOptions(ctx, openRes.SessionID, core.QuoteAuto)
	if err != nil {
		return ERDBDiffResult{}, err
	}

	nodeByID := make(map[string]ERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n.Entity
	}

	// 逐表查询线上真实结构（兼容未填 Schema 的草稿表，自动回退按图默认 Schema/Database 探测）
	liveByID := make(map[string]*catalog.TableSchema, len(payload.Nodes))
	for _, n := range payload.Nodes {
		sch := strings.TrimSpace(n.Entity.Schema)
		if sch == "" {
			sch = strings.TrimSpace(rec.Schema)
		}
		ts, tErr := s.catalog.IntrospectTable(ctx, openRes.SessionID, sch, n.Entity.Table)
		if (tErr != nil || ts == nil) && sch != "" {
			ts, tErr = s.catalog.IntrospectTable(ctx, openRes.SessionID, "", n.Entity.Table)
		}
		if tErr == nil && ts != nil {
			liveByID[n.ID] = ts
		}
	}

	res := ERDBDiffResult{
		DiagramID:         rec.ID,
		DiagramName:       rec.Name,
		ConnID:            connID,
		Database:          rec.Database,
		Schema:            rec.Schema,
		Dialect:           string(emitOpts.Dialect),
		TableDiffs:        []ERTableDiffItem{},
		PlannedFKDiffs:    []ERPlannedFKDiffItem{},
		AllSyncStatements: []string{},
	}

	uncreatedSet := make(map[string]bool)
	ordered := topoSortERNodes(payload.Nodes, payload.Edges)
	for _, n := range ordered {
		live := liveByID[n.ID]
		desiredNode := n.Entity
		if desiredNode.Schema == "" && rec.Schema != "" && emitOpts.Dialect.Family() != core.FamilySQLite && emitOpts.Dialect.Family() != core.FamilyMySQLLike {
			desiredNode.Schema = rec.Schema
		}
		desiredTS := ERNodeToTableSchema(desiredNode, payload.Edges, nodeByID, true)
		if live == nil {
			if n.Entity.IsDraft {
				plan := EmitCreateTable(desiredTS, emitOpts)
				uncreatedSet[n.ID] = true
				res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
					TableID:        n.ID,
					IsDraft:        true,
					Status:         "uncreated_draft",
					Summary:        fmt.Sprintf("草稿表 %s 尚未在数据库中创建（含 %d 列）", n.ID, len(desiredTS.Columns)),
					SyncStatements: plan.Statements,
					Warnings:       plan.Warnings,
				})
				res.AllSyncStatements = append(res.AllSyncStatements, plan.Statements...)
			} else {
				res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
					TableID:        n.ID,
					IsDraft:        false,
					Status:         "missing_in_db",
					Summary:        fmt.Sprintf("画布中的真实表 %s 在数据库中已不存在（可能已被删除或重命名）", n.ID),
					SyncStatements: []string{},
				})
			}
			continue
		}

		// 表在库中已存在：比较结构漂移（用 ERNode 还原的期望表结构 vs 实库 TableSchema）
		// 为避免仅因未在 ER 节点显式录入旧索引/检查约束产生噪音，若节点不是草稿且未改列，聚焦列/主键/规划外键比对
		compareDesired := desiredTS
		if !n.Entity.IsDraft && len(n.Entity.Indexes) == 0 {
			compareDesired.Indexes = live.Indexes
		}
		if !n.Entity.IsDraft && len(n.Entity.Checks) == 0 {
			compareDesired.Checks = live.Checks
		}
		// 保留实库已有物理外键避免误删
		compareDesired.ForeignKeys = mergeFKDefs(live.ForeignKeys, desiredTS.ForeignKeys)

		plan := EmitAlterTable(*live, compareDesired, emitOpts)
		if n.Entity.IsDraft {
			summary := fmt.Sprintf("草稿表 %s 已在数据库中存在，可执行 refresh_from_db 自动转正", n.ID)
			if len(plan.Statements) > 0 {
				summary += fmt.Sprintf("（另有 %d 条结构对齐语句）", len(plan.Statements))
			}
			res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
				TableID:         n.ID,
				IsDraft:         true,
				Status:          "promotable_draft",
				Summary:         summary,
				SyncStatements:  plan.Statements,
				Warnings:        plan.Warnings,
				RequiresRebuild: plan.RequiresRebuild,
			})
			res.AllSyncStatements = append(res.AllSyncStatements, plan.Statements...)
		} else if len(plan.Statements) > 0 {
			res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
				TableID:         n.ID,
				IsDraft:         false,
				Status:          "drifted",
				Summary:         fmt.Sprintf("表 %s 与线上结构存在差异（生成 %d 条对齐语句）", n.ID, len(plan.Statements)),
				SyncStatements:  plan.Statements,
				Warnings:        plan.Warnings,
				RequiresRebuild: plan.RequiresRebuild,
			})
			res.AllSyncStatements = append(res.AllSyncStatements, plan.Statements...)
		}
	}

	// 检查全部 planned_fk 的落库状态
	for _, e := range payload.Edges {
		if e.Data.Origin != "custom" || !strings.EqualFold(e.Data.RelationKind, "planned_fk") {
			continue
		}
		pairs := EdgeColumnPairs(e.Data)
		item := ERPlannedFKDiffItem{
			EdgeID:      e.ID,
			Source:      e.Source,
			Target:      e.Target,
			ColumnPairs: pairs,
		}
		if uncreatedSet[e.Source] {
			item.Status = "source_uncreated"
			res.PlannedFKDiffs = append(res.PlannedFKDiffs, item)
			continue
		}
		liveSrc := liveByID[e.Source]
		tgtNode, hasTgt := nodeByID[e.Target]
		if liveSrc == nil || !hasTgt {
			item.Status = "pending"
			res.PlannedFKDiffs = append(res.PlannedFKDiffs, item)
			continue
		}
		if hasLiveFK(liveSrc.ForeignKeys, tgtNode, pairs) {
			item.Status = "fulfilled"
		} else {
			item.Status = "pending"
			// 为单独展示该条待建外键生成预览 DDL
			var srcCols, tgtCols []string
			for _, p := range pairs {
				if p.SourceColumn != "" && p.TargetColumn != "" {
					srcCols = append(srcCols, p.SourceColumn)
					tgtCols = append(tgtCols, p.TargetColumn)
				}
			}
			if len(srcCols) > 0 {
				fkName := strings.TrimSpace(e.Data.FKName)
				if fkName == "" {
					fkName = fmt.Sprintf("fk_%s_%s", sanitizeIdentPart(liveSrc.Name), sanitizeIdentPart(strings.Join(srcCols, "_")))
				}
				after := *liveSrc
				after.ForeignKeys = append(append([]catalog.ForeignKeyDef{}, liveSrc.ForeignKeys...), catalog.ForeignKeyDef{
					Name:       fkName,
					Columns:    srcCols,
					RefSchema:  tgtNode.Schema,
					RefTable:   tgtNode.Table,
					RefColumns: tgtCols,
					OnDelete:   e.Data.OnDelete,
					OnUpdate:   e.Data.OnUpdate,
				})
				fkPlan := EmitAlterTable(*liveSrc, after, emitOpts)
				item.SyncStatements = fkPlan.Statements
			}
		}
		res.PlannedFKDiffs = append(res.PlannedFKDiffs, item)
	}

	pendingFK := 0
	for _, f := range res.PlannedFKDiffs {
		if f.Status != "fulfilled" {
			pendingFK++
		}
	}
	res.InSync = len(res.TableDiffs) == 0 && pendingFK == 0
	if res.InSync {
		res.SummaryText = fmt.Sprintf("ER 图「%s」与线上数据库 100%% 同步，无待建表或结构漂移。", rec.Name)
	} else {
		res.SummaryText = fmt.Sprintf("检出 %d 项表差异、%d 条待落库规划外键，共生成 %d 条目标方言（%s）对齐 DDL。",
			len(res.TableDiffs), pendingFK, len(res.AllSyncStatements), emitOpts.Dialect)
	}
	return res, nil
}

func mergeFKDefs(live, desired []catalog.ForeignKeyDef) []catalog.ForeignKeyDef {
	out := append([]catalog.ForeignKeyDef{}, live...)
	seen := make(map[string]bool)
	for _, fk := range live {
		seen[fkSignature(fk)] = true
	}
	for _, fk := range desired {
		sig := fkSignature(fk)
		if !seen[sig] {
			seen[sig] = true
			out = append(out, fk)
		}
	}
	return out
}

func fkSignature(fk catalog.ForeignKeyDef) string {
	return strings.ToLower(fmt.Sprintf("%s->%s:%s",
		strings.Join(fk.Columns, ","), fk.RefTable, strings.Join(fk.RefColumns, ",")))
}

func hasLiveFK(liveFKs []catalog.ForeignKeyDef, tgtNode ERNode, pairs []ERColumnPair) bool {
	var sc, tc []string
	for _, p := range pairs {
		sc = append(sc, strings.ToLower(strings.TrimSpace(p.SourceColumn)))
		tc = append(tc, strings.ToLower(strings.TrimSpace(p.TargetColumn)))
	}
	want := fmt.Sprintf("%s->%s:%s", strings.Join(sc, ","), strings.ToLower(tgtNode.Table), strings.Join(tc, ","))
	for _, fk := range liveFKs {
		if fkSignature(fk) == want {
			return true
		}
	}
	return false
}

// ApplyERDDLRequest 将 ER 图设计态草稿表与规划外键安全落库到目标数据库的请求参数
type ApplyERDDLRequest struct {
	DiagramID   string   `json:"diagram_id"`
	ConnID      string   `json:"conn_id,omitempty"`      // 可选：为独立设计草案后绑定目标连接 ID
	Database    string   `json:"database,omitempty"`     // 可选：覆盖/绑定目标数据库名
	Schema      string   `json:"schema,omitempty"`       // 可选：覆盖/绑定目标模式名
	Scope       string   `json:"scope,omitempty"`        // safe_additive（默认，仅新建草稿表与规划外键，不自动执行漂移改表）| all_sync（含已有表漂移对齐）
	Tables      []string `json:"tables,omitempty"`       // 可选：仅落库指定表（支持裸表名或完整 table_id）
	DryRun      bool     `json:"dry_run,omitempty"`      // true 时仅返回待执行 DDL 与跳过的漂移清单，零副作用
	AutoRefresh *bool    `json:"auto_refresh,omitempty"` // 默认 true：落库成功后自动执行 refresh_from_db 将草稿表转正为实表
}

// ApplyERDDLUnitResult 单组落库单元（建表 / 规划外键 / 漂移对齐）的执行反馈
type ApplyERDDLUnitResult struct {
	Kind       string   `json:"kind"` // create_draft_table | add_planned_fk | alter_table
	Target     string   `json:"target"`
	Statements []string `json:"statements"`
	Status     string   `json:"status"` // ok | failed | skipped
	Error      string   `json:"error,omitempty"`
}

// ApplyERDDLResult ER 图设计蓝图落库执行报告
type ApplyERDDLResult struct {
	DiagramID         string                 `json:"diagram_id"`
	DiagramName       string                 `json:"diagram_name"`
	ConnID            string                 `json:"conn_id"`
	Database          string                 `json:"database,omitempty"`
	Schema            string                 `json:"schema,omitempty"`
	Dialect           string                 `json:"dialect"`
	Scope             string                 `json:"scope"`
	DryRun            bool                   `json:"dry_run"`
	ExecutedCount     int                    `json:"executed_count"`
	TotalStatements   int                    `json:"total_statements"`
	Statements        []string               `json:"statements" nullable:"false"`
	UnitResults       []ApplyERDDLUnitResult `json:"unit_results,omitempty"`
	SkippedDriftDiffs []ERTableDiffItem      `json:"skipped_drift_diffs" nullable:"false"`
	Warnings          []string               `json:"warnings,omitempty"`
	Refreshed         bool                   `json:"refreshed,omitempty"`
	PromotedTables    []string               `json:"promoted_tables,omitempty"`
	Diagram           *ERSemanticView        `json:"diagram,omitempty"`
	UpdatedAtMs       int64                  `json:"updated_at_ms,omitempty"`
	OwnerUserID       string                 `json:"owner_user_id,omitempty"`
}

// ApplyERDDL 将 ER 图中的未落库草稿表与规划外键按安全护栏落地到真实数据库，并在成功后自动转正 ER 图草稿节点
func (s *Service) ApplyERDDL(
	ctx context.Context,
	req ApplyERDDLRequest,
	access storage.ERDiagramAccessContext,
) (ApplyERDDLResult, error) {
	if s.store == nil || s.sessions == nil {
		return ApplyERDDLResult{}, core.NewError(core.CodeInternal, "配置仓库或会话服务未初始化", nil)
	}
	rec, err := s.store.GetERDiagramForAccess(ctx, strings.TrimSpace(req.DiagramID), access)
	if err != nil {
		return ApplyERDDLResult{}, err
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "safe_additive"
	}
	if scope != "safe_additive" && scope != "all_sync" {
		return ApplyERDDLResult{}, core.NewError(core.CodeBadRequest, "不支持的 scope 参数: "+req.Scope+"（仅支持 safe_additive 或 all_sync）", nil)
	}

	// 允许在 apply_er_ddl 时为独立草案图后绑定目标连接/库/模式；dry_run 模式仅在内存副本探测，真正零副作用
	targetRec := rec
	bindingChanged := false
	if c := strings.TrimSpace(req.ConnID); c != "" && c != targetRec.ConnID {
		targetRec.ConnID = c
		bindingChanged = true
	}
	if d := strings.TrimSpace(req.Database); d != "" && d != targetRec.Database {
		targetRec.Database = d
		bindingChanged = true
	}
	if sch := strings.TrimSpace(req.Schema); sch != "" && sch != targetRec.Schema {
		targetRec.Schema = sch
		bindingChanged = true
	}

	diff, err := s.diffERRecordWithDB(ctx, targetRec, access)
	if err != nil {
		return ApplyERDDLResult{}, err
	}

	tableFilter := make(map[string]bool, len(req.Tables))
	for _, t := range req.Tables {
		if k := strings.ToLower(strings.TrimSpace(t)); k != "" {
			tableFilter[k] = true
		}
	}
	matchTable := func(tableID string) bool {
		if len(tableFilter) == 0 {
			return true
		}
		low := strings.ToLower(strings.TrimSpace(tableID))
		if tableFilter[low] {
			return true
		}
		if idx := strings.LastIndex(low, "."); idx >= 0 {
			return tableFilter[low[idx+1:]]
		}
		return false
	}

	type execUnit struct {
		kind   string
		target string
		stmts  []string
	}
	var units []execUnit
	var skippedDrifts []ERTableDiffItem
	var warnings []string

	for _, td := range diff.TableDiffs {
		if !matchTable(td.TableID) {
			continue
		}
		switch td.Status {
		case "uncreated_draft":
			if len(td.SyncStatements) > 0 {
				units = append(units, execUnit{
					kind:   "create_draft_table",
					target: td.TableID,
					stmts:  td.SyncStatements,
				})
			}
			warnings = append(warnings, td.Warnings...)
		case "promotable_draft", "drifted":
			if scope == "all_sync" && len(td.SyncStatements) > 0 {
				units = append(units, execUnit{
					kind:   "alter_table",
					target: td.TableID,
					stmts:  td.SyncStatements,
				})
				warnings = append(warnings, td.Warnings...)
			} else {
				skippedDrifts = append(skippedDrifts, td)
			}
		case "missing_in_db":
			warnings = append(warnings, td.Summary)
		}
	}

	for _, fk := range diff.PlannedFKDiffs {
		if fk.Status != "pending" || len(fk.SyncStatements) == 0 {
			continue
		}
		if !matchTable(fk.Source) {
			continue
		}
		units = append(units, execUnit{
			kind:   "add_planned_fk",
			target: fmt.Sprintf("%s -> %s", fk.Source, fk.Target),
			stmts:  fk.SyncStatements,
		})
	}

	if len(skippedDrifts) > 0 && scope == "safe_additive" {
		warnings = append(warnings, fmt.Sprintf("安全增量模式（safe_additive）已跳过 %d 张已存在表的结构漂移变更（见 skipped_drift_diffs），避免旧 ER 快照误删线上列；若确认需要同步请审阅后执行或显式指定 scope=all_sync", len(skippedDrifts)))
	}

	allStmts := make([]string, 0, len(units)*2)
	for _, u := range units {
		allStmts = append(allStmts, u.stmts...)
	}

	res := ApplyERDDLResult{
		DiagramID:         targetRec.ID,
		DiagramName:       targetRec.Name,
		ConnID:            targetRec.ConnID,
		Database:          targetRec.Database,
		Schema:            targetRec.Schema,
		Dialect:           diff.Dialect,
		Scope:             scope,
		DryRun:            req.DryRun,
		TotalStatements:   len(allStmts),
		Statements:        allStmts,
		SkippedDriftDiffs: skippedDrifts,
		Warnings:          warnings,
		OwnerUserID:       targetRec.OwnerUserID,
	}
	if res.SkippedDriftDiffs == nil {
		res.SkippedDriftDiffs = []ERTableDiffItem{}
	}

	if req.DryRun {
		return res, nil
	}

	// 真正落库前，如果传入了新连接绑定则先通过 PatchERDiagram 持久化绑定关系（含权限校验与版本留档）
	if bindingChanged {
		cid := targetRec.ConnID
		db := targetRec.Database
		sch := targetRec.Schema
		bindRes, bErr := s.PatchERDiagram(ctx, PatchERRequest{
			DiagramID:     rec.ID,
			ConnID:        &cid,
			Database:      &db,
			Schema:        &sch,
			ChangeSummary: fmt.Sprintf("绑定目标连接 %s 后执行 ER 落库", targetRec.ConnID),
		}, access)
		if bErr != nil {
			return res, bErr
		}
		res.UpdatedAtMs = bindRes.Diagram.UpdatedAtMs
	}

	// 按组执行 DDL（确保 SQLite 整表重建脚本成组原子执行）
	if len(units) > 0 {
		openRes, oErr := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   targetRec.ConnID,
			Database: targetRec.Database,
			Mode:     session.ModeEphemeral,
		})
		if oErr != nil {
			return res, oErr
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)

		res.UnitResults = make([]ApplyERDDLUnitResult, 0, len(units))
		for _, u := range units {
			if _, execErr := s.ApplyDDLStatements(ctx, openRes.SessionID, u.stmts); execErr != nil {
				res.UnitResults = append(res.UnitResults, ApplyERDDLUnitResult{
					Kind:       u.kind,
					Target:     u.target,
					Statements: u.stmts,
					Status:     "failed",
					Error:      execErr.Error(),
				})
				return res, execErr
			}
			res.ExecutedCount += len(u.stmts)
			res.UnitResults = append(res.UnitResults, ApplyERDDLUnitResult{
				Kind:       u.kind,
				Target:     u.target,
				Statements: u.stmts,
				Status:     "ok",
			})
		}
	}

	// 默认落库成功后自动执行 refresh_from_db 将已落库的草稿表转正为真实物理表
	autoRefresh := true
	if req.AutoRefresh != nil {
		autoRefresh = *req.AutoRefresh
	}
	hasPromotable := false
	for _, td := range diff.TableDiffs {
		if td.Status == "promotable_draft" || td.Status == "uncreated_draft" {
			hasPromotable = true
			break
		}
	}
	if autoRefresh && (res.ExecutedCount > 0 || hasPromotable) {
		patchRes, pErr := s.PatchERDiagram(ctx, PatchERRequest{
			DiagramID:     targetRec.ID,
			RefreshFromDB: true,
			ChangeSummary: fmt.Sprintf("apply_er_ddl 执行 %d 条 DDL 后自动回刷转正草稿表", res.ExecutedCount),
		}, access)
		if pErr == nil {
			res.Refreshed = true
			summaryCopy := patchRes.Summary
			res.Diagram = &summaryCopy
			res.UpdatedAtMs = patchRes.Diagram.UpdatedAtMs
			res.OwnerUserID = patchRes.Diagram.OwnerUserID
			for _, note := range patchRes.Changes {
				if strings.Contains(note, "转正") {
					res.PromotedTables = append(res.PromotedTables, note)
				}
			}
		} else {
			res.Warnings = append(res.Warnings, "DDL 已落库，但自动回刷转正 ER 图失败: "+pErr.Error())
		}
	}

	return res, nil
}
