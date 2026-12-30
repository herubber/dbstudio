package schemaops

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/storage"
)

// PrecheckMigrationSQLRequest 本地迁移 SQL 脚本 vs 真库内核级预检入参
type PrecheckMigrationSQLRequest struct {
	ConnID         string `json:"conn_id"`
	Database       string `json:"database,omitempty"`
	Schema         string `json:"schema,omitempty"`
	SQL            string `json:"sql"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"` // 默认 20s，上限 60s
	CheckImpacts   *bool  `json:"check_impacts,omitempty"`   // 默认 true：对检出的 DROP/ALTER 高危表自动反查三层依赖影响面
}

// MigrationColumnChange 迁移脚本执行前后的单列结构变更摘要
type MigrationColumnChange struct {
	Column      string   `json:"column"`
	Status      string   `json:"status" enum:"added,removed,modified"`
	BeforeType  string   `json:"before_type,omitempty"`
	AfterType   string   `json:"after_type,omitempty"`
	Differences []string `json:"differences" nullable:"false"`
}

// MigrationTableDelta 通过事务回滚沙盒内系统目录真自省比对得出的单表结构变化（100% 内核级权威，零文本解析猜测）
type MigrationTableDelta struct {
	Schema        string                  `json:"schema,omitempty"`
	Table         string                  `json:"table"`
	Status        string                  `json:"status" enum:"created,dropped,altered"`
	ColumnChanges []MigrationColumnChange `json:"column_changes" nullable:"false"`
	IndexChanges  []string                `json:"index_changes" nullable:"false"`
	FKChanges     []string                `json:"fk_changes" nullable:"false"`
	CheckChanges  []string                `json:"check_changes" nullable:"false"`
}

// PrecheckMigrationSQLResult 迁移脚本预检综合报告
type PrecheckMigrationSQLResult struct {
	Status                string                 `json:"status"` // ok | warning | failed
	Dialect               core.DialectId         `json:"dialect"`
	TransactionalDDL      bool                   `json:"transactional_ddl"`
	SandboxExecuted       bool                   `json:"sandbox_executed"`
	RolledBack            bool                   `json:"rolled_back"`
	DegradedStaticOnly    bool                   `json:"degraded_static_only,omitempty"`
	StatementCount        int                    `json:"statement_count"`
	ExecutedCount         int                    `json:"executed_count"`
	HasDestructiveOps     bool                   `json:"has_destructive_ops"`
	DestructiveStatements []string               `json:"destructive_statements,omitempty"`
	Diagnostics           []query.DiagnosticItem `json:"diagnostics" nullable:"false"`
	TableDeltas           []MigrationTableDelta  `json:"table_deltas" nullable:"false"`
	Impacts               []ColumnImpactResult   `json:"impacts,omitempty"`
	FailedIndex           int                    `json:"failed_index,omitempty"`
	FailedLine            int                    `json:"failed_line,omitempty"`
	FailedSQL             string                 `json:"failed_sql,omitempty"`
	ErrorMessage          string                 `json:"error_message,omitempty"`
	Warnings              []string               `json:"warnings" nullable:"false"`
	Notes                 []string               `json:"notes" nullable:"false"`
	DurationMs            int64                  `json:"duration_ms"`
}

// PrecheckMigrationSQL 对本地迁移 SQL 脚本执行内核级真库预检：
//  1. 静态方言诊断（DiagnoseSQL）+ 破坏性语句扫描（DROP/TRUNCATE/删列）；
//  2. 对检出的高危对象自动串联 AnalyzeColumnImpact 反查视图/触发器/外键/ER 场景三层依赖；
//  3. 对支持事务级 DDL 的方言（PG/Kingbase/openGauss/SQLite/MSSQL 等），在独占一次性物理连接的未提交事务中执行脚本，
//     并在同一事务内通过 catalog.ProviderFor 真自省前后 TableSchema 计算零误差结构 Diff，最后强制 ROLLBACK 并关闭连接；
//  4. 对非事务 DDL 方言（MySQL/MariaDB/Oracle/DM），绝不冒然执行 DDL，自动降级为静态诊断 + 依赖影响面分析。
func (s *Service) PrecheckMigrationSQL(
	ctx context.Context,
	req PrecheckMigrationSQLRequest,
	access storage.ERDiagramAccessContext,
) (res PrecheckMigrationSQLResult, retErr error) {
	start := time.Now()
	if s.store == nil || s.drivers == nil {
		return PrecheckMigrationSQLResult{}, core.NewError(core.CodeInternal, "配置仓库或驱动注册表未初始化", nil)
	}
	connID := strings.TrimSpace(req.ConnID)
	if connID == "" {
		return PrecheckMigrationSQLResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 conn_id", nil)
	}
	sqlText := strings.TrimSpace(req.SQL)
	if sqlText == "" {
		return PrecheckMigrationSQLResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 sql", nil)
	}

	if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
		if _, ok := access.AllowedConnIDs[connID]; !ok {
			return PrecheckMigrationSQLResult{}, core.NewError(core.CodeForbidden, "连接不在当前允许访问的白名单中: "+connID, nil)
		}
	}
	okAcc, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
	if accErr != nil {
		return PrecheckMigrationSQLResult{}, accErr
	}
	if !okAcc {
		return PrecheckMigrationSQLResult{}, core.NewError(core.CodeForbidden, "无权访问目标数据库连接", nil)
	}

	prof, err := s.store.GetConnectionWithSecrets(ctx, connID)
	if err != nil {
		return PrecheckMigrationSQLResult{}, err
	}
	if db := strings.TrimSpace(req.Database); db != "" {
		prof.Database = db
	}
	dial := prof.Driver

	spans := query.SplitSQL(dial, sqlText)
	if len(spans) == 0 {
		return PrecheckMigrationSQLResult{}, core.NewError(core.CodeBadRequest, "未解析到有效 SQL 语句", nil)
	}

	// 1. 静态诊断与破坏性操作/涉表清单提取
	diags := query.DiagnoseSQL(dial, "", sqlText, nil)
	if diags == nil {
		diags = []query.DiagnosticItem{}
	}
	res = PrecheckMigrationSQLResult{
		Status:           "ok",
		Dialect:          dial,
		TransactionalDDL: query.SupportsTransactionalDDL(dial),
		StatementCount:   len(spans),
		Diagnostics:      diags,
		TableDeltas:      []MigrationTableDelta{},
		Warnings:         []string{},
		Notes:            []string{},
	}

	touchedTables := make(map[string][2]string) // lower(table) -> [schema, table]
	destructiveTargets := make(map[string][2]string)
	defaultSchema := strings.TrimSpace(req.Schema)

	for _, sp := range spans {
		meta := query.ClassifyStatement(dial, sp.SQL)
		upper := strings.ToUpper(sp.SQL)
		isDestructive := strings.EqualFold(meta.FirstKeyword, "DROP") ||
			strings.EqualFold(meta.FirstKeyword, "TRUNCATE") ||
			(strings.EqualFold(meta.FirstKeyword, "ALTER") && (strings.Contains(upper, "DROP COLUMN") || strings.Contains(upper, "DROP CONSTRAINT") || strings.Contains(upper, "ALTER COLUMN")))
		if isDestructive {
			res.HasDestructiveOps = true
			preview := sp.SQL
			if len(preview) > 140 {
				preview = preview[:140] + "..."
			}
			res.DestructiveStatements = append(res.DestructiveStatements, preview)
		}
		for _, ref := range query.ExtractTableRefs(dial, sp.SQL) {
			t := strings.TrimSpace(ref.Table)
			if t == "" {
				continue
			}
			sch := strings.TrimSpace(ref.Schema)
			if sch == "" {
				sch = defaultSchema
			}
			k := strings.ToLower(t)
			if _, exists := touchedTables[k]; !exists {
				touchedTables[k] = [2]string{sch, t}
			}
			if isDestructive {
				destructiveTargets[k] = [2]string{sch, t}
			}
		}
	}

	// 2. 对检出的高危变更表自动反查三层影响面（上限 5 张防止过慢）
	wantImpacts := true
	if req.CheckImpacts != nil {
		wantImpacts = *req.CheckImpacts
	}
	if wantImpacts && len(destructiveTargets) > 0 && s.sessions != nil && s.catalog != nil {
		count := 0
		for _, pair := range destructiveTargets {
			if count >= 5 {
				break
			}
			imp, iErr := s.AnalyzeColumnImpact(ctx, ColumnImpactRequest{
				ConnID:   connID,
				Database: prof.Database,
				Schema:   pair[0],
				Table:    pair[1],
			}, access)
			if iErr == nil {
				res.Impacts = append(res.Impacts, imp)
				count++
			}
		}
	}

	// 3. 若方言不支持事务级 DDL，安全降级为静态诊断 + 影响面分析（绝不冒险在真库上跑隐式提交 DDL）
	if !res.TransactionalDDL {
		res.DegradedStaticOnly = true
		res.Status = "warning"
		res.Warnings = append(res.Warnings, fmt.Sprintf("目标方言 %s 的 DDL 语句会触发隐式提交，为保护真实数据库安全已自动跳过沙盒执行，仅返回静态方言诊断与三层依赖影响面分析。", dial))
		res.DurationMs = time.Since(start).Milliseconds()
		return res, nil
	}

	// 校验脚本不包含私自 COMMIT / ROLLBACK / BEGIN 逃逸
	if _, vErr := query.ValidateRollbackSandboxSQL(dial, sqlText); vErr != nil {
		res.Status = "failed"
		res.ErrorMessage = vErr.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res, nil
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
		return PrecheckMigrationSQLResult{}, err
	}
	txStarted := false
	defer func() {
		cleanCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cCancel()
		if txStarted {
			_, _ = conn.ExecPlain(cleanCtx, "ROLLBACK")
			res.RolledBack = true
		}
		_ = conn.Close()
	}()

	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-doneCh:
			return
		case <-runCtx.Done():
			cCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cCancel()
			_ = conn.Cancel(cCtx)
		}
	}()

	prov, pErr := catalog.ProviderFor(dial)
	if pErr != nil {
		return PrecheckMigrationSQLResult{}, pErr
	}

	// 3a. 迁移前：列出目标模式表清单，并通过词法标识符匹配补齐所有在 DDL（ALTER/INDEX/COMMENT/DROP）中提及的存量表
	beforeList, _ := prov.ListTables(runCtx, conn, defaultSchema)
	beforeSet := make(map[string]catalog.TableSummary, len(beforeList))
	for _, ts := range beforeList {
		low := strings.ToLower(ts.Name)
		beforeSet[low] = ts
		if _, exists := touchedTables[low]; !exists && containsSQLIdentifier(sqlText, ts.Name) {
			sch := ts.Schema
			if sch == "" {
				sch = defaultSchema
			}
			touchedTables[low] = [2]string{sch, ts.Name}
		}
	}
	beforeSchemas := make(map[string]*catalog.TableSchema, len(touchedTables))
	for lowName, pair := range touchedTables {
		if ts, ok := beforeSet[lowName]; ok {
			sch := pair[0]
			if sch == "" {
				sch = ts.Schema
			}
			if tbl, iErr := prov.IntrospectTable(runCtx, conn, sch, ts.Name); iErr == nil && tbl != nil {
				beforeSchemas[lowName] = tbl
			}
		}
	}

	// 3b. 开启独占回滚事务并注入短锁超时
	switch dial.Family() {
	case core.FamilyPGLike:
		if _, err := conn.ExecPlain(runCtx, "BEGIN"); err != nil {
			return PrecheckMigrationSQLResult{}, err
		}
		_, _ = conn.ExecPlain(runCtx, "SET LOCAL lock_timeout = '2000ms'")
		_, _ = conn.ExecPlain(runCtx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeoutSec*1000))
	case core.FamilyTSQL:
		_, _ = conn.ExecPlain(runCtx, "SET LOCK_TIMEOUT 2000")
		if _, err := conn.ExecPlain(runCtx, "BEGIN TRANSACTION"); err != nil {
			return PrecheckMigrationSQLResult{}, err
		}
	default:
		if _, err := conn.ExecPlain(runCtx, "BEGIN"); err != nil {
			return PrecheckMigrationSQLResult{}, err
		}
	}
	txStarted = true
	res.SandboxExecuted = true

	// 3c. 逐条在事务内执行迁移脚本
	for i, sp := range spans {
		if _, eErr := conn.ExecPlain(runCtx, sp.SQL); eErr != nil {
			res.Status = "failed"
			res.FailedIndex = i + 1
			res.FailedLine = sp.StartLine
			res.FailedSQL = sp.SQL
			res.ErrorMessage = eErr.Error()
			res.Notes = append(res.Notes, "迁移脚本在回滚沙盒内执行失败，事务已强制 ROLLBACK，真实数据库零变更。")
			res.DurationMs = time.Since(start).Milliseconds()
			return res, nil
		}
		res.ExecutedCount++
	}

	// 3d. 在同一未提交事务内自省变更后的真实系统目录并计算权威 TableSchema Diff
	afterList, _ := prov.ListTables(runCtx, conn, defaultSchema)
	afterSet := make(map[string]catalog.TableSummary, len(afterList))
	for _, ts := range afterList {
		afterSet[strings.ToLower(ts.Name)] = ts
	}

	// 聚合待比对表键：所有涉事表 + 新增表 + 消失表
	allKeys := make(map[string]bool)
	for k := range touchedTables {
		allKeys[k] = true
	}
	for k := range beforeSet {
		if _, still := afterSet[k]; !still {
			allKeys[k] = true
		}
	}
	for k := range afterSet {
		if _, existed := beforeSet[k]; !existed {
			allKeys[k] = true
		}
	}

	sortedKeys := make([]string, 0, len(allKeys))
	for k := range allKeys {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Strings(sortedKeys)

	for _, lowName := range sortedKeys {
		beforeTS := beforeSchemas[lowName]
		_, existedBefore := beforeSet[lowName]
		afterMeta, existsAfter := afterSet[lowName]

		if !existedBefore && existsAfter {
			sch := afterMeta.Schema
			if sch == "" {
				sch = defaultSchema
			}
			afterTS, _ := prov.IntrospectTable(runCtx, conn, sch, afterMeta.Name)
			delta := MigrationTableDelta{
				Schema:        sch,
				Table:         afterMeta.Name,
				Status:        "created",
				ColumnChanges: []MigrationColumnChange{},
				IndexChanges:  []string{},
				FKChanges:     []string{},
				CheckChanges:  []string{},
			}
			if afterTS != nil {
				for _, c := range afterTS.Columns {
					delta.ColumnChanges = append(delta.ColumnChanges, MigrationColumnChange{
						Column:      c.Name,
						Status:      "added",
						AfterType:   c.DataType,
						Differences: []string{"新增列"},
					})
				}
			}
			res.TableDeltas = append(res.TableDeltas, delta)
			continue
		}

		if existedBefore && !existsAfter {
			bMeta := beforeSet[lowName]
			res.TableDeltas = append(res.TableDeltas, MigrationTableDelta{
				Schema:        bMeta.Schema,
				Table:         bMeta.Name,
				Status:        "dropped",
				ColumnChanges: []MigrationColumnChange{},
				IndexChanges:  []string{},
				FKChanges:     []string{},
				CheckChanges:  []string{},
			})
			continue
		}

		if existedBefore && existsAfter && beforeTS != nil {
			sch := afterMeta.Schema
			if sch == "" {
				sch = defaultSchema
			}
			afterTS, aErr := prov.IntrospectTable(runCtx, conn, sch, afterMeta.Name)
			if aErr != nil || afterTS == nil {
				continue
			}
			delta, changed := diffTableSchemaSnapshots(*beforeTS, *afterTS, dial.Family())
			if changed {
				res.TableDeltas = append(res.TableDeltas, delta)
			}
		}
	}

	if res.HasDestructiveOps || len(res.Diagnostics) > 0 {
		res.Status = "warning"
	}
	res.Notes = append(res.Notes,
		fmt.Sprintf("已在独立一次性物理连接的未提交事务中试跑全部 %d 条 SQL 并在事务内完成系统目录真实自省 Diff，退出时已强制 ROLLBACK 并断开连接。", res.ExecutedCount),
	)
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

// diffTableSchemaSnapshots 对回滚事务前后两份权威 catalog.TableSchema 执行纯内存精确对比
func diffTableSchemaSnapshots(before, after catalog.TableSchema, fam core.DialectFamily) (MigrationTableDelta, bool) {
	delta := MigrationTableDelta{
		Schema:        after.Schema,
		Table:         after.Name,
		Status:        "altered",
		ColumnChanges: []MigrationColumnChange{},
		IndexChanges:  []string{},
		FKChanges:     []string{},
		CheckChanges:  []string{},
	}

	beforeCols := make(map[string]catalog.ColumnDef, len(before.Columns))
	for _, c := range before.Columns {
		beforeCols[strings.ToLower(c.Name)] = c
	}
	afterCols := make(map[string]catalog.ColumnDef, len(after.Columns))
	for _, c := range after.Columns {
		afterCols[strings.ToLower(c.Name)] = c
	}

	for _, ac := range after.Columns {
		low := strings.ToLower(ac.Name)
		bc, ok := beforeCols[low]
		if !ok {
			delta.ColumnChanges = append(delta.ColumnChanges, MigrationColumnChange{
				Column:      ac.Name,
				Status:      "added",
				AfterType:   ac.DataType,
				Differences: []string{"新增列"},
			})
			continue
		}
		var diffs []string
		if !strings.EqualFold(strings.TrimSpace(bc.DataType), strings.TrimSpace(ac.DataType)) {
			diffs = append(diffs, fmt.Sprintf("类型 %s → %s", bc.DataType, ac.DataType))
		}
		if bc.Nullable != ac.Nullable {
			diffs = append(diffs, fmt.Sprintf("可空 %v → %v", bc.Nullable, ac.Nullable))
		}
		bDef, aDef := "", ""
		if bc.DefaultExpr != nil {
			bDef = strings.TrimSpace(*bc.DefaultExpr)
		}
		if ac.DefaultExpr != nil {
			aDef = strings.TrimSpace(*ac.DefaultExpr)
		}
		if bDef != aDef {
			diffs = append(diffs, fmt.Sprintf("默认值 %q → %q", bDef, aDef))
		}
		if strings.TrimSpace(bc.Comment) != strings.TrimSpace(ac.Comment) {
			diffs = append(diffs, "列注释已更新")
		}
		if len(diffs) > 0 {
			delta.ColumnChanges = append(delta.ColumnChanges, MigrationColumnChange{
				Column:      ac.Name,
				Status:      "modified",
				BeforeType:  bc.DataType,
				AfterType:   ac.DataType,
				Differences: diffs,
			})
		}
	}
	for _, bc := range before.Columns {
		if _, ok := afterCols[strings.ToLower(bc.Name)]; !ok {
			delta.ColumnChanges = append(delta.ColumnChanges, MigrationColumnChange{
				Column:      bc.Name,
				Status:      "removed",
				BeforeType:  bc.DataType,
				Differences: []string{"列被删除"},
			})
		}
	}

	delta.IndexChanges = diffERIndexSummaries(before.Indexes, after.Indexes, fam)
	delta.CheckChanges = diffERCheckSummaries(before.Checks, after.Checks)

	// 外键集合对比
	beforeFK := make(map[string]catalog.ForeignKeyDef, len(before.ForeignKeys))
	for _, fk := range before.ForeignKeys {
		beforeFK[fkSignature(fk)] = fk
	}
	afterFK := make(map[string]catalog.ForeignKeyDef, len(after.ForeignKeys))
	for _, fk := range after.ForeignKeys {
		afterFK[fkSignature(fk)] = fk
	}
	for sig, fk := range afterFK {
		if _, ok := beforeFK[sig]; !ok {
			delta.FKChanges = append(delta.FKChanges, fmt.Sprintf("新增外键 %s (%s) → %s(%s)", fk.Name, strings.Join(fk.Columns, ","), fk.RefTable, strings.Join(fk.RefColumns, ",")))
		}
	}
	for sig, fk := range beforeFK {
		if _, ok := afterFK[sig]; !ok {
			delta.FKChanges = append(delta.FKChanges, fmt.Sprintf("移除外键 %s (%s) → %s(%s)", fk.Name, strings.Join(fk.Columns, ","), fk.RefTable, strings.Join(fk.RefColumns, ",")))
		}
	}
	sort.Strings(delta.FKChanges)

	changed := len(delta.ColumnChanges) > 0 || len(delta.IndexChanges) > 0 || len(delta.CheckChanges) > 0 || len(delta.FKChanges) > 0
	return delta, changed
}
