package schemaops

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERTableDiffItem ER 设计蓝图与线上真实库的单表漂移项
type ERTableDiffItem struct {
	TableID         string   `json:"table_id"`
	Schema          string   `json:"schema,omitempty"`
	Table           string   `json:"table,omitempty"`
	IsDraft         bool     `json:"is_draft"`
	Status          string   `json:"status" enum:"uncreated_draft,promotable_draft,drifted,missing_in_db"`
	Summary         string   `json:"summary"`
	StatementCount  int      `json:"statement_count,omitempty"` // 即使 include_ddl=false 省略明细也保留语句计数
	SyncStatements  []string `json:"sync_statements" nullable:"false"`
	Warnings        []string `json:"warnings,omitempty"`
	RequiresRebuild bool     `json:"requires_rebuild,omitempty"`
	HasDestructive  bool     `json:"has_destructive,omitempty"` // 是否包含删列/改类型/删约束/整表重建等高危操作（前端据此默认不勾选）
}

// DiffERWithDBOptions 控制 ER 图 vs 实库漂移比对的过滤、DDL 开关与工程化迁移脚本/沙盒验算能力
type DiffERWithDBOptions struct {
	Tables               []string `json:"tables,omitempty"`                // 可选：限定参与比对的表名或 table_id 子集
	IncludeDDL           *bool    `json:"include_ddl,omitempty"`           // 可选：默认 true；设 false 仅返回漂移清单与计数省 Token
	EmitMigrationScript  bool     `json:"emit_migration_script,omitempty"` // 可选：生成带头注释与事务边界的标准增量迁移脚本（如 V001__sync_er.sql）
	MigrationVersion     string   `json:"migration_version,omitempty"`     // 可选：迁移脚本版本号（默认时间戳）
	MigrationDescription string   `json:"migration_description,omitempty"` // 可选：迁移脚本业务说明
	VerifyInSandbox      bool     `json:"verify_in_sandbox,omitempty"`     // 可选：在独占事务回滚沙盒中真库试跑迁移 DDL 验证零报错（绝不提交）
	SafeAdditiveOnly     bool     `json:"safe_additive_only,omitempty"`    // 可选：生成脚本或沙盒验算时仅包含非破坏性增量 DDL
}

// ERPlannedFKDiffItem 设计态规划外键的落库状态项
type ERPlannedFKDiffItem struct {
	EdgeID          string         `json:"edge_id"`
	FKName          string         `json:"fk_name,omitempty"`
	Source          string         `json:"source"`
	Target          string         `json:"target"`
	ColumnPairs     []ERColumnPair `json:"column_pairs"`
	Status          string         `json:"status" enum:"pending,fulfilled,source_uncreated"`
	SyncStatements  []string       `json:"sync_statements,omitempty"`
	Warnings        []string       `json:"warnings,omitempty"`
	RequiresRebuild bool           `json:"requires_rebuild,omitempty"`
}

// ERDBDiffResult ER 图设计蓝图 vs 线上实库漂移巡检报告（二期核心：正反向闭环）
type ERDBDiffResult struct {
	DiagramID             string                  `json:"diagram_id"`
	DiagramName           string                  `json:"diagram_name"`
	ConnID                string                  `json:"conn_id"`
	ConnName              string                  `json:"conn_name,omitempty"`
	Database              string                  `json:"database,omitempty"`
	Schema                string                  `json:"schema,omitempty"`
	Dialect               string                  `json:"dialect"`
	InSync                bool                    `json:"in_sync"`
	TableDiffs            []ERTableDiffItem       `json:"table_diffs" nullable:"false"`
	PlannedFKDiffs        []ERPlannedFKDiffItem   `json:"planned_fk_diffs" nullable:"false"`
	AllSyncStatements     []string                `json:"all_sync_statements" nullable:"false"`
	TotalStatementCount   int                     `json:"total_statement_count,omitempty"`
	DDLOmitted            bool                    `json:"ddl_omitted,omitempty"`
	MigrationFilename     string                  `json:"migration_filename,omitempty"`
	MigrationScript       string                  `json:"migration_script,omitempty"`
	SandboxVerification   *ERMigrationSandboxInfo `json:"sandbox_verification,omitempty"`
	SkippedExternalTables []string                `json:"skipped_external_tables,omitempty"`
	SummaryText           string                  `json:"summary_text"`
}

// ERMigrationSandboxInfo 增量迁移脚本在事务回滚沙盒中的真库验算摘要
type ERMigrationSandboxInfo struct {
	Executed        bool     `json:"executed"`
	Passed          bool     `json:"passed"`
	RolledBack      bool     `json:"rolled_back"`
	ExecutedCount   int      `json:"executed_count"`
	TotalStatements int      `json:"total_statements"`
	DurationMs      int64    `json:"duration_ms"`
	FailedIndex     int      `json:"failed_index,omitempty"`
	FailedSQL       string   `json:"failed_sql,omitempty"`
	ErrorMessage    string   `json:"error_message,omitempty"`
	Notes           []string `json:"notes,omitempty"`
}

// DiffERWithDB 对比已保存 ER 图（含设计草稿表与规划外键）和目标数据库连接实库现状，输出差异清单与 47 方言权威对齐 DDL
func (s *Service) DiffERWithDB(
	ctx context.Context,
	diagramID string,
	access storage.ERDiagramAccessContext,
) (ERDBDiffResult, error) {
	return s.DiffERWithDBWithOptions(ctx, diagramID, DiffERWithDBOptions{}, access)
}

// DiffERWithDBWithOptions 支持按表过滤、按需省略 DDL 明细、工程化增量迁移脚本输出及回滚沙盒一键验算
func (s *Service) DiffERWithDBWithOptions(
	ctx context.Context,
	diagramID string,
	opts DiffERWithDBOptions,
	access storage.ERDiagramAccessContext,
) (ERDBDiffResult, error) {
	if s.store == nil {
		return ERDBDiffResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	rec, err := s.store.GetERDiagramForAccess(ctx, diagramID, access)
	if err != nil {
		return ERDBDiffResult{}, err
	}
	res, err := s.diffERRecordWithDB(ctx, rec, access)
	if err != nil {
		return ERDBDiffResult{}, err
	}
	return s.applyDiffERWithDBOptions(ctx, rec, res, opts), nil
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
	if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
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
	externalIDs := make(map[string]bool)
	var skippedExternal []string
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n.Entity
		if IsExternalRefNode(n.Entity) {
			externalIDs[n.ID] = true
			badge := FormatNodeSourceBadge(n.Entity, connID)
			if badge != "" {
				skippedExternal = append(skippedExternal, fmt.Sprintf("[%s] %s", badge, n.Entity.Table))
			} else {
				skippedExternal = append(skippedExternal, n.Entity.Table)
			}
		}
	}

	// 逐表查询主库线上真实结构（跳过外部库只读引用表，兼容未填 Schema 的草稿表自动回退按图默认 Schema 探测）
	liveByID := make(map[string]*catalog.TableSchema, len(payload.Nodes))
	for _, n := range payload.Nodes {
		if externalIDs[n.ID] {
			continue
		}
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
		DiagramID:             rec.ID,
		DiagramName:           rec.Name,
		ConnID:                connID,
		ConnName:              rec.ConnName,
		Database:              rec.Database,
		Schema:                rec.Schema,
		Dialect:               string(emitOpts.Dialect),
		TableDiffs:            []ERTableDiffItem{},
		PlannedFKDiffs:        []ERPlannedFKDiffItem{},
		AllSyncStatements:     []string{},
		SkippedExternalTables: skippedExternal,
	}

	// 仅保留两端均属于主库的边，防止指向外部引用表的边进入主库建表/外键 DDL
	primaryEdges := make([]SavedEREdge, 0, len(payload.Edges))
	for _, e := range payload.Edges {
		if externalIDs[e.Source] || externalIDs[e.Target] {
			continue
		}
		primaryEdges = append(primaryEdges, e)
	}

	uncreatedSet := make(map[string]bool)
	ordered := topoSortERNodes(payload.Nodes, primaryEdges)
	for _, n := range ordered {
		if externalIDs[n.ID] {
			continue
		}
		live := liveByID[n.ID]
		desiredNode := n.Entity
		if desiredNode.Schema == "" && rec.Schema != "" && emitOpts.Dialect.Family() != core.FamilySQLite && emitOpts.Dialect.Family() != core.FamilyMySQLLike {
			desiredNode.Schema = rec.Schema
		}
		desiredTS := ERNodeToTableSchema(desiredNode, primaryEdges, nodeByID, true)
		if live == nil {
			if n.Entity.IsDraft {
				plan := EmitCreateTable(desiredTS, emitOpts)
				uncreatedSet[n.ID] = true
				res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
					TableID:        n.ID,
					Schema:         desiredNode.Schema,
					Table:          desiredNode.Table,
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
					Schema:         desiredNode.Schema,
					Table:          desiredNode.Table,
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
		destructive := plan.RequiresRebuild || hasDestructiveDDLStatements(plan.Statements)
		if n.Entity.IsDraft {
			summary := fmt.Sprintf("草稿表 %s 已在数据库中存在，可执行转正", n.ID)
			if len(plan.Statements) > 0 {
				summary += fmt.Sprintf("（另有 %d 条结构对齐语句）", len(plan.Statements))
			}
			res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
				TableID:         n.ID,
				Schema:          live.Schema,
				Table:           live.Name,
				IsDraft:         true,
				Status:          "promotable_draft",
				Summary:         summary,
				SyncStatements:  plan.Statements,
				Warnings:        plan.Warnings,
				RequiresRebuild: plan.RequiresRebuild,
				HasDestructive:  destructive,
			})
			res.AllSyncStatements = append(res.AllSyncStatements, plan.Statements...)
		} else if len(plan.Statements) > 0 {
			res.TableDiffs = append(res.TableDiffs, ERTableDiffItem{
				TableID:         n.ID,
				Schema:          live.Schema,
				Table:           live.Name,
				IsDraft:         false,
				Status:          "drifted",
				Summary:         fmt.Sprintf("表 %s 与线上结构存在差异（生成 %d 条对齐语句）", n.ID, len(plan.Statements)),
				SyncStatements:  plan.Statements,
				Warnings:        plan.Warnings,
				RequiresRebuild: plan.RequiresRebuild,
				HasDestructive:  destructive,
			})
			res.AllSyncStatements = append(res.AllSyncStatements, plan.Statements...)
		}
	}

	// 检查全部主库内 planned_fk 的落库状态
	for _, e := range primaryEdges {
		if e.Data.Origin != "custom" || !strings.EqualFold(e.Data.RelationKind, "planned_fk") {
			continue
		}
		pairs := EdgeColumnPairs(e.Data)
		item := ERPlannedFKDiffItem{
			EdgeID:      e.ID,
			FKName:      strings.TrimSpace(e.Data.FKName),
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
				item.FKName = fkName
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
				item.Warnings = fkPlan.Warnings
				item.RequiresRebuild = fkPlan.RequiresRebuild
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

// FormatIncrementalMigrationScript 将 DdlEmitter 产出的增量 DDL 列表包装为工程化标准迁移脚本（含元信息头与事务护栏）
func FormatIncrementalMigrationScript(
	diagramName string,
	dialect core.DialectId,
	schema string,
	version string,
	description string,
	stmts []string,
) (filename string, script string) {
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = time.Now().Format("20060102150405")
	}
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = "sync_" + sanitizeFilenamePart(diagramName)
		if desc == "sync_" {
			desc = "sync_er_schema"
		}
	}
	safeDesc := sanitizeFilenamePart(desc)
	if safeDesc == "" {
		safeDesc = "sync_er_schema"
	}
	if !strings.HasPrefix(strings.ToUpper(ver), "V") {
		filename = fmt.Sprintf("V%s__%s.sql", ver, safeDesc)
	} else {
		filename = fmt.Sprintf("%s__%s.sql", ver, safeDesc)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "-- ============================================================================\n")
	fmt.Fprintf(&b, "-- DBStudio Incremental Migration Script (Generated via DdlEmitter)\n")
	fmt.Fprintf(&b, "-- Diagram : %s\n", diagramName)
	fmt.Fprintf(&b, "-- Dialect : %s\n", dialect)
	if strings.TrimSpace(schema) != "" {
		fmt.Fprintf(&b, "-- Schema  : %s\n", schema)
	}
	fmt.Fprintf(&b, "-- Version : %s\n", ver)
	fmt.Fprintf(&b, "-- Created : %s\n", time.Now().Format(time.RFC3339))
	fmt.Fprintf(&b, "-- Statements: %d\n", len(stmts))
	fmt.Fprintf(&b, "-- ============================================================================\n\n")
	if len(stmts) == 0 {
		b.WriteString("-- 当前筛选范围内无可执行的增量 DDL 语句。\n")
		return filename, b.String()
	}

	useTx := query.SupportsTransactionalDDL(dialect)
	if useTx {
		if dialect.Family() == core.FamilyTSQL {
			b.WriteString("BEGIN TRANSACTION;\n\n")
		} else {
			b.WriteString("BEGIN;\n\n")
		}
	} else {
		fmt.Fprintf(&b, "-- 注意：目标方言 %s 的 DDL 会隐式提交，请逐条审阅后执行。\n\n", dialect)
	}

	for i, st := range stmts {
		clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(st), ";"))
		if clean == "" {
			continue
		}
		fmt.Fprintf(&b, "-- [%d/%d]\n%s;\n\n", i+1, len(stmts), clean)
	}

	if useTx {
		if dialect.Family() == core.FamilyTSQL {
			b.WriteString("COMMIT TRANSACTION;\n")
		} else {
			b.WriteString("COMMIT;\n")
		}
	}
	return filename, b.String()
}

func (s *Service) applyDiffERWithDBOptions(
	ctx context.Context,
	rec storage.SavedERDiagram,
	res ERDBDiffResult,
	opts DiffERWithDBOptions,
) ERDBDiffResult {
	// 1. 按可选 tables 过滤
	if len(opts.Tables) > 0 {
		want := make(map[string]bool, len(opts.Tables))
		for _, raw := range opts.Tables {
			t := strings.ToLower(strings.TrimSpace(raw))
			if t == "" {
				continue
			}
			want[t] = true
			if dot := strings.LastIndexByte(t, '.'); dot >= 0 && dot+1 < len(t) {
				want[t[dot+1:]] = true
			}
		}
		matchTbl := func(tableID, schema, table string) bool {
			if want[strings.ToLower(strings.TrimSpace(tableID))] || want[strings.ToLower(strings.TrimSpace(table))] {
				return true
			}
			if schema != "" && want[strings.ToLower(schema+"."+table)] {
				return true
			}
			return false
		}
		filteredTables := make([]ERTableDiffItem, 0, len(res.TableDiffs))
		allStmts := make([]string, 0)
		for _, td := range res.TableDiffs {
			if matchTbl(td.TableID, td.Schema, td.Table) {
				filteredTables = append(filteredTables, td)
				allStmts = append(allStmts, td.SyncStatements...)
			}
		}
		filteredFKs := make([]ERPlannedFKDiffItem, 0, len(res.PlannedFKDiffs))
		for _, fk := range res.PlannedFKDiffs {
			if want[strings.ToLower(fk.Source)] || want[strings.ToLower(fk.Target)] {
				filteredFKs = append(filteredFKs, fk)
			} else if dot := strings.LastIndexByte(fk.Source, '.'); dot >= 0 && want[strings.ToLower(fk.Source[dot+1:])] {
				filteredFKs = append(filteredFKs, fk)
			}
		}
		res.TableDiffs = filteredTables
		res.PlannedFKDiffs = filteredFKs
		res.AllSyncStatements = allStmts
	}

	// 补齐每张表与全局的语句计数
	totalCount := 0
	for i := range res.TableDiffs {
		res.TableDiffs[i].StatementCount = len(res.TableDiffs[i].SyncStatements)
		totalCount += res.TableDiffs[i].StatementCount
	}
	res.TotalStatementCount = len(res.AllSyncStatements)
	if res.TotalStatementCount == 0 && totalCount > 0 {
		res.TotalStatementCount = totalCount
	}

	// 2. 收集用于迁移脚本或沙盒验算的目标 DDL 列表
	collectMigrationStatements := func() []string {
		var out []string
		for _, td := range res.TableDiffs {
			if opts.SafeAdditiveOnly && (td.HasDestructive || td.RequiresRebuild || td.Status == "missing_in_db") {
				continue
			}
			out = append(out, td.SyncStatements...)
		}
		for _, fk := range res.PlannedFKDiffs {
			if fk.Status == "pending" {
				if opts.SafeAdditiveOnly && fk.RequiresRebuild {
					continue
				}
				out = append(out, fk.SyncStatements...)
			}
		}
		return out
	}

	if opts.EmitMigrationScript || opts.VerifyInSandbox {
		migStmts := collectMigrationStatements()
		dial := core.DialectId(strings.TrimSpace(res.Dialect))
		if !dial.IsValid() {
			dial = core.DialectPostgres
		}
		if opts.EmitMigrationScript {
			fname, script := FormatIncrementalMigrationScript(
				res.DiagramName,
				dial,
				res.Schema,
				opts.MigrationVersion,
				opts.MigrationDescription,
				migStmts,
			)
			res.MigrationFilename = fname
			res.MigrationScript = script
		}
		if opts.VerifyInSandbox {
			info := &ERMigrationSandboxInfo{
				TotalStatements: len(migStmts),
			}
			if len(migStmts) == 0 {
				info.Executed = false
				info.Passed = true
				info.RolledBack = true
				info.Notes = []string{"无待验证的增量 DDL 语句，已视为通过。"}
			} else if !query.SupportsTransactionalDDL(dial) {
				info.Executed = false
				info.Passed = false
				info.Notes = []string{fmt.Sprintf("方言 %s 的 DDL 会触发隐式提交，不支持在回滚沙盒中试跑 DDL，已安全跳过执行。", dial)}
			} else if s.drivers == nil || s.store == nil {
				info.Executed = false
				info.Passed = false
				info.ErrorMessage = "驱动注册表或配置仓库未注入，无法启动回滚沙盒"
			} else {
				prof, pErr := s.store.GetConnectionWithSecrets(ctx, rec.ConnID)
				if pErr != nil {
					info.Executed = false
					info.Passed = false
					info.ErrorMessage = "读取目标连接凭据失败: " + pErr.Error()
				} else {
					if strings.TrimSpace(rec.Database) != "" {
						prof.Database = strings.TrimSpace(rec.Database)
					}
					sqlScript := strings.Join(migStmts, ";\n") + ";"
					sbRes, sbErr := query.RunRollbackSandbox(ctx, query.RollbackSandboxRequest{
						Drivers:        s.drivers,
						Profile:        prof,
						SQL:            sqlScript,
						TimeoutSeconds: 20,
					})
					info.Executed = true
					info.RolledBack = sbRes.RolledBack
					info.ExecutedCount = sbRes.ExecutedCount
					info.DurationMs = sbRes.TotalDurationMs
					info.Notes = sbRes.Notes
					if sbErr != nil {
						info.Passed = false
						info.FailedIndex = sbRes.FailedIndex
						info.FailedSQL = sbRes.FailedSQL
						info.ErrorMessage = sbErr.Error()
					} else {
						info.Passed = true
					}
				}
			}
			res.SandboxVerification = info
		}
	}

	// 3. 若显式指定 include_ddl=false，省略语句体以大幅压缩 64KB 预算内返回体积
	if opts.IncludeDDL != nil && !*opts.IncludeDDL {
		for i := range res.TableDiffs {
			res.TableDiffs[i].SyncStatements = []string{}
		}
		for i := range res.PlannedFKDiffs {
			res.PlannedFKDiffs[i].SyncStatements = nil
		}
		res.AllSyncStatements = []string{}
		res.DDLOmitted = true
	}

	return res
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

// hasDestructiveDDLStatements 检测 DDL 语句中是否包含删列、改类型、删约束或删表等高危变更
func hasDestructiveDDLStatements(stmts []string) bool {
	for _, s := range stmts {
		u := strings.ToUpper(s)
		if strings.Contains(u, "DROP COLUMN") ||
			strings.Contains(u, "DROP CONSTRAINT") ||
			strings.Contains(u, "DROP TABLE") ||
			strings.Contains(u, "ALTER COLUMN") ||
			strings.Contains(u, "MODIFY COLUMN") ||
			strings.Contains(u, "CHANGE COLUMN") {
			return true
		}
	}
	return false
}

// ApplyERDDLRequest 将 ER 图设计态草稿表与规划外键安全落库到目标数据库的请求参数
type ApplyERDDLRequest struct {
	DiagramID         string   `json:"diagram_id"`
	ConnID            string   `json:"conn_id,omitempty"`            // 可选：为独立设计草案后绑定目标连接 ID
	Database          string   `json:"database,omitempty"`           // 可选：覆盖/绑定目标数据库名
	Schema            string   `json:"schema,omitempty"`             // 可选：覆盖/绑定目标模式名
	Scope             string   `json:"scope,omitempty"`              // safe_additive（默认，仅新建草稿表与规划外键，不自动执行漂移改表）| all_sync（含已有表漂移对齐）
	Tables            []string `json:"tables,omitempty"`             // 可选：仅落库指定表（支持裸表名或完整 table_id）
	ExplicitSelection bool     `json:"explicit_selection,omitempty"` // true 时严格按 selected_table_ids 与 selected_fk_edge_ids 精确执行并按子集拓扑重算 DDL
	SelectedTableIDs  []string `json:"selected_table_ids,omitempty"`
	SelectedFKEdgeIDs []string `json:"selected_fk_edge_ids,omitempty"`
	DryRun            bool     `json:"dry_run,omitempty"`      // true 时仅返回待执行 DDL 与跳过的漂移清单，零副作用
	AutoRefresh       *bool    `json:"auto_refresh,omitempty"` // 默认 true：落库成功后自动执行 refresh_from_db 将草稿表转正为实表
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

	if req.ExplicitSelection || len(req.SelectedTableIDs) > 0 || len(req.SelectedFKEdgeIDs) > 0 {
		// 精确勾选执行模式：按用户最终勾选的子集重新通过 DdlEmitter 计算权威 DDL（避免未勾选草稿父表导致内联外键执行失败）
		selTables := make(map[string]bool, len(req.SelectedTableIDs))
		for _, id := range req.SelectedTableIDs {
			if k := strings.ToLower(strings.TrimSpace(id)); k != "" {
				selTables[k] = true
			}
		}
		selEdges := make(map[string]bool, len(req.SelectedFKEdgeIDs))
		for _, id := range req.SelectedFKEdgeIDs {
			if k := strings.TrimSpace(id); k != "" {
				selEdges[k] = true
			}
		}

		payload, pErr := ParseSavedERPayload(targetRec.PayloadJSON)
		if pErr != nil {
			return ApplyERDDLResult{}, core.NewError(core.CodeInternal, pErr.Error(), pErr)
		}
		diffByTable := make(map[string]ERTableDiffItem, len(diff.TableDiffs))
		uncreatedAll := make(map[string]bool)
		for _, td := range diff.TableDiffs {
			diffByTable[strings.ToLower(td.TableID)] = td
			if td.Status == "uncreated_draft" {
				uncreatedAll[strings.ToLower(td.TableID)] = true
			}
		}
		nodeByID := make(map[string]ERNode, len(payload.Nodes))
		externalIDs := make(map[string]bool)
		for _, n := range payload.Nodes {
			nodeByID[n.ID] = n.Entity
			if IsExternalRefNode(n.Entity) {
				externalIDs[n.ID] = true
			}
		}

		// 确定本次勾选后在库中最终存在的表集合（已存在实表 + 本次勾选新建的草稿表）
		willExist := make(map[string]bool)
		for _, n := range payload.Nodes {
			if externalIDs[n.ID] {
				continue
			}
			low := strings.ToLower(n.ID)
			td, hasDiff := diffByTable[low]
			if !hasDiff {
				willExist[low] = true
				continue
			}
			switch td.Status {
			case "promotable_draft", "drifted":
				willExist[low] = true
			case "uncreated_draft":
				if selTables[low] {
					willExist[low] = true
				}
			}
		}

		// 过滤可安全纳入内联 CREATE TABLE 的规划外键边（仅保留源/目标均有效且目标本次将存在，且若源表未建则尊重边勾选状态）
		safeEdgesForCreate := make([]SavedEREdge, 0, len(payload.Edges))
		for _, e := range payload.Edges {
			if externalIDs[e.Source] || externalIDs[e.Target] {
				continue
			}
			if e.Data.Origin == "custom" && strings.EqualFold(e.Data.RelationKind, "planned_fk") {
				if !willExist[strings.ToLower(e.Target)] {
					if selTables[strings.ToLower(e.Source)] {
						warnings = append(warnings, fmt.Sprintf("新建表 %s 时已跳过指向未勾选父表 %s 的外键约束", e.Source, e.Target))
					}
					continue
				}
				// 如果前端显式勾选了外键列表，并且该外键原本出现在 diff.PlannedFKDiffs 中但未被勾选，则不内联
				if req.ExplicitSelection && len(diff.PlannedFKDiffs) > 0 {
					inDiffList := false
					for _, fd := range diff.PlannedFKDiffs {
						if fd.EdgeID == e.ID {
							inDiffList = true
							break
						}
					}
					if inDiffList && !selEdges[e.ID] {
						continue
					}
				}
			}
			safeEdgesForCreate = append(safeEdgesForCreate, e)
		}

		emitOpts := EmitOptions{
			Dialect:   core.DialectId(diff.Dialect),
			QuoteMode: core.QuoteAuto,
		}
		createdInThisRun := make(map[string]bool)
		ordered := topoSortERNodes(payload.Nodes, safeEdgesForCreate)
		for _, n := range ordered {
			if externalIDs[n.ID] {
				continue
			}
			low := strings.ToLower(n.ID)
			if !selTables[low] {
				if td, ok := diffByTable[low]; ok && (td.Status == "drifted" || td.Status == "promotable_draft") {
					skippedDrifts = append(skippedDrifts, td)
				}
				continue
			}
			td, ok := diffByTable[low]
			if !ok {
				continue
			}
			switch td.Status {
			case "uncreated_draft":
				desiredNode := n.Entity
				if desiredNode.Schema == "" && targetRec.Schema != "" && emitOpts.Dialect.Family() != core.FamilySQLite && emitOpts.Dialect.Family() != core.FamilyMySQLLike {
					desiredNode.Schema = targetRec.Schema
				}
				desiredTS := ERNodeToTableSchema(desiredNode, safeEdgesForCreate, nodeByID, true)
				plan := EmitCreateTable(desiredTS, emitOpts)
				if len(plan.Statements) > 0 {
					units = append(units, execUnit{
						kind:   "create_draft_table",
						target: td.TableID,
						stmts:  plan.Statements,
					})
					createdInThisRun[low] = true
				}
				warnings = append(warnings, plan.Warnings...)
			case "promotable_draft", "drifted":
				if len(td.SyncStatements) > 0 {
					units = append(units, execUnit{
						kind:   "alter_table",
						target: td.TableID,
						stmts:  td.SyncStatements,
					})
					warnings = append(warnings, td.Warnings...)
				}
			case "missing_in_db":
				warnings = append(warnings, td.Summary)
			}
		}

		for _, fk := range diff.PlannedFKDiffs {
			if !selEdges[fk.EdgeID] {
				continue
			}
			if fk.Status != "pending" || len(fk.SyncStatements) == 0 {
				continue
			}
			// 源表已新建时其外键已内联，不重复执行；目标表若本次仍未建则跳过并告警
			if createdInThisRun[strings.ToLower(fk.Source)] {
				continue
			}
			if !willExist[strings.ToLower(fk.Target)] {
				warnings = append(warnings, fmt.Sprintf("跳过规划外键 %s -> %s：目标表尚未在库中创建且未在本次勾选", fk.Source, fk.Target))
				continue
			}
			units = append(units, execUnit{
				kind:   "add_planned_fk",
				target: fmt.Sprintf("%s -> %s", fk.Source, fk.Target),
				stmts:  fk.SyncStatements,
			})
		}
	} else {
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
	}

	if len(diff.SkippedExternalTables) > 0 {
		warnings = append(warnings, fmt.Sprintf("已跳过 %d 张外部库只读引用表（不纳入主库落库）", len(diff.SkippedExternalTables)))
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
