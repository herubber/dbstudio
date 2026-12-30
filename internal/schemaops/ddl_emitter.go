package schemaops

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
)

// DDLPlan DDL 生成与风险评估结果（预览与执行共享同一权威数据源）
type DDLPlan struct {
	Statements      []string `json:"statements" nullable:"false"`
	Warnings        []string `json:"warnings" nullable:"false"`
	BlockingErrors  []string `json:"blocking_errors,omitempty"` // 不可静默降级的方言硬冲突（如不支持部分索引的方言建部分唯一索引）
	RequiresRebuild bool     `json:"requires_rebuild"`
}

// EmitOptions 控制 DDL 生成的方言版本与引号策略
type EmitOptions struct {
	Dialect          core.DialectId
	QuoteMode        core.QuoteMode
	ServerVersionNum int // PG/Kingbase 用于区分 PG 9.6 序列降级 vs PG 10+ IDENTITY（0 默认按高版本处理）
}

func qIdent(name string, opts EmitOptions) string {
	mode := opts.QuoteMode
	if mode == "" {
		mode = core.QuoteAuto
	}
	return dialect.QuoteIdent(name, opts.Dialect, mode)
}

func qTable(schema, table string, opts EmitOptions) string {
	mode := opts.QuoteMode
	if mode == "" {
		mode = core.QuoteAuto
	}
	// MySQL 与 SQLite 不带 PG 式 schema 前缀（MySQL schema 即库名，仅显式传时才拼）
	if opts.Dialect.Family() == core.FamilySQLite {
		return dialect.QuoteIdent(table, opts.Dialect, mode)
	}
	return dialect.QuoteQualified(schema, table, "", opts.Dialect, mode)
}

func qCols(cols []string, opts EmitOptions) string {
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		out = append(out, qIdent(c, opts))
	}
	return strings.Join(out, ", ")
}

func escapeSQLText(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

// EmitCreateTable 正向从权威 TableSchema 模型直出目标方言建表 DDL（含注释/索引/外键/检查约束/表空间/分区）
func EmitCreateTable(schema catalog.TableSchema, opts EmitOptions) DDLPlan {
	plan := DDLPlan{
		Statements: []string{},
		Warnings:   []string{},
	}
	fam := opts.Dialect.Family()
	tblRef := qTable(schema.Schema, schema.Name, opts)

	// PG / Kingbase（含金仓 Oracle 模式）声明式分区子表（CREATE [UNLOGGED] TABLE child PARTITION OF parent FOR VALUES ...）
	if isPGKernel(opts.Dialect) && schema.Partition != nil && strings.EqualFold(strings.TrimSpace(schema.Partition.Mode), "child") {
		return emitPGCreatePartitionChild(schema, opts)
	}

	// 收集主键列（优先使用 schema.PrimaryKey，其次兼容列上 IsPrimaryKey 标记）
	pkCols := resolvePrimaryKey(schema)
	singlePKCol := ""
	if len(pkCols) == 1 {
		singlePKCol = pkCols[0]
	}

	var colLines []string
	var postStmts []string

	for _, col := range schema.Columns {
		isInlineSinglePK := singlePKCol != "" && strings.EqualFold(col.Name, singlePKCol) &&
			(fam == core.FamilySQLite && col.AutoIncrement)
		colDef := formatColumnDef(col, opts, isInlineSinglePK)
		colLines = append(colLines, "  "+colDef)

		// PG / Kingbase / MSSQL / Oracle 列注释需独立语句
		if strings.TrimSpace(col.Comment) != "" {
			switch fam {
			case core.FamilyPGLike, core.FamilyOracleLike:
				postStmts = append(postStmts, fmt.Sprintf(
					"COMMENT ON COLUMN %s.%s IS '%s'",
					tblRef, qIdent(col.Name, opts), escapeSQLText(col.Comment),
				))
			case core.FamilyTSQL:
				sch := schema.Schema
				if sch == "" {
					sch = "dbo"
				}
				postStmts = append(postStmts, fmt.Sprintf(
					"EXEC sp_addextendedproperty N'MS_Description', N'%s', N'SCHEMA', N'%s', N'TABLE', N'%s', N'COLUMN', N'%s'",
					escapeSQLText(col.Comment), escapeSQLText(sch), escapeSQLText(schema.Name), escapeSQLText(col.Name),
				))
			}
		}
	}

	// 表级主键约束（SQLite 单列 AUTOINCREMENT 已内联到列定义）
	sqliteAutoincrementPK := fam == core.FamilySQLite && len(pkCols) == 1 && hasAutoIncCol(schema.Columns, pkCols[0])
	if len(pkCols) > 0 && !sqliteAutoincrementPK {
		colLines = append(colLines, fmt.Sprintf("  PRIMARY KEY (%s)", qCols(pkCols, opts)))
	}

	// 检查约束
	for _, chk := range schema.Checks {
		expr := strings.TrimSpace(chk.Expression)
		if expr == "" {
			continue
		}
		if strings.TrimSpace(chk.Name) != "" {
			colLines = append(colLines, fmt.Sprintf("  CONSTRAINT %s CHECK (%s)", qIdent(chk.Name, opts), expr))
		} else {
			colLines = append(colLines, fmt.Sprintf("  CHECK (%s)", expr))
		}
	}

	// 外键约束
	for _, fk := range schema.ForeignKeys {
		if len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
			continue
		}
		colLines = append(colLines, "  "+formatForeignKeyConstraint(fk, opts))
	}

	// 各方言表级后缀（引擎/字符集/排序规则/表注释/分区/存储参数/表空间）
	var suffixParts []string
	var pgChildStmts []string

	switch {
	case fam == core.FamilyMySQLLike:
		if strings.TrimSpace(schema.Engine) != "" {
			suffixParts = append(suffixParts, "ENGINE="+strings.TrimSpace(schema.Engine))
		}
		if strings.TrimSpace(schema.Charset) != "" {
			suffixParts = append(suffixParts, "DEFAULT CHARSET="+strings.TrimSpace(schema.Charset))
		}
		if strings.TrimSpace(schema.Collation) != "" {
			suffixParts = append(suffixParts, "COLLATE="+strings.TrimSpace(schema.Collation))
		}
		if strings.TrimSpace(schema.Tablespace) != "" {
			suffixParts = append(suffixParts, "TABLESPACE="+qIdent(strings.TrimSpace(schema.Tablespace), opts))
		}
		if strings.TrimSpace(schema.Comment) != "" {
			suffixParts = append(suffixParts, fmt.Sprintf("COMMENT='%s'", escapeSQLText(schema.Comment)))
		}
		if partClause := formatMySQLPartitionClause(schema.Partition, opts); partClause != "" {
			suffixParts = append(suffixParts, "\n"+partClause)
		}

	case isPGKernel(opts.Dialect):
		if schema.Partition != nil && strings.EqualFold(strings.TrimSpace(schema.Partition.Mode), "parent") {
			strat := strings.ToUpper(strings.TrimSpace(schema.Partition.Strategy))
			expr := strings.TrimSpace(schema.Partition.Expression)
			if strat != "" && expr != "" {
				suffixParts = append(suffixParts, fmt.Sprintf("PARTITION BY %s (%s)", strat, expr))
				// PG / Kingbase 主键与唯一约束必须包含所有分区键列，提前告警减少踩坑
				if warn := validatePGPartitionPK(pkCols, expr); warn != "" {
					plan.Warnings = append(plan.Warnings, warn)
				}
				for _, child := range schema.Partition.Partitions {
					if stmt := formatPGCreatePartitionChildStmt(schema.Schema, schema.Name, schema.Unlogged, child, opts); stmt != "" {
						pgChildStmts = append(pgChildStmts, stmt)
					}
				}
			}
		}
		if withClause := formatPGStorageParamsClause(schema.StorageParams); withClause != "" {
			suffixParts = append(suffixParts, withClause)
		}
		if tsName := strings.TrimSpace(schema.Tablespace); tsName != "" {
			suffixParts = append(suffixParts, "TABLESPACE "+qIdent(tsName, opts))
		}

	case fam == core.FamilyOracleLike:
		if tsName := strings.TrimSpace(schema.Tablespace); tsName != "" {
			suffixParts = append(suffixParts, "TABLESPACE "+qIdent(tsName, opts))
		}
		if partClause := formatOraclePartitionClause(schema.Partition, opts); partClause != "" {
			suffixParts = append(suffixParts, "\n"+partClause)
		}
	}

	var suffix string
	if len(suffixParts) > 0 {
		var sb strings.Builder
		for _, p := range suffixParts {
			if strings.HasPrefix(p, "\n") {
				sb.WriteString(p)
			} else {
				sb.WriteByte(' ')
				sb.WriteString(p)
			}
		}
		suffix = sb.String()
	}

	createPrefix := "CREATE TABLE"
	if isPGKernel(opts.Dialect) && schema.Unlogged {
		createPrefix = "CREATE UNLOGGED TABLE"
	}
	createSQL := fmt.Sprintf("%s %s (\n%s\n)%s", createPrefix, tblRef, strings.Join(colLines, ",\n"), suffix)
	plan.Statements = append(plan.Statements, createSQL)

	// 表注释（PG / Oracle / MSSQL）
	if strings.TrimSpace(schema.Comment) != "" {
		switch fam {
		case core.FamilyPGLike, core.FamilyOracleLike:
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"COMMENT ON TABLE %s IS '%s'", tblRef, escapeSQLText(schema.Comment),
			))
		case core.FamilyTSQL:
			sch := schema.Schema
			if sch == "" {
				sch = "dbo"
			}
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"EXEC sp_addextendedproperty N'MS_Description', N'%s', N'SCHEMA', N'%s', N'TABLE', N'%s'",
				escapeSQLText(schema.Comment), escapeSQLText(sch), escapeSQLText(schema.Name),
			))
		}
	}
	plan.Statements = append(plan.Statements, postStmts...)

	// 非主键二级索引
	for _, idx := range schema.Indexes {
		if idx.Primary || len(idx.Columns) == 0 {
			continue
		}
		idxStmts, idxWarns, idxBlocks := formatCreateIndexStmtsWithAudit(schema.Schema, schema.Name, idx, opts)
		plan.Statements = append(plan.Statements, idxStmts...)
		plan.Warnings = append(plan.Warnings, idxWarns...)
		plan.BlockingErrors = append(plan.BlockingErrors, idxBlocks...)
	}

	// PG / Kingbase 建分区主表时附带的初始子分区
	plan.Statements = append(plan.Statements, pgChildStmts...)

	return plan
}

// EmitAlterTable 对比旧表模型 before 与新表模型 after，正向生成安全有序的改表 DDL（SQLite 不支持原地改表时自动生成安全整表重建方案）
func EmitAlterTable(before, after catalog.TableSchema, opts EmitOptions) DDLPlan {
	plan := DDLPlan{
		Statements: []string{},
		Warnings:   []string{},
	}
	fam := opts.Dialect.Family()
	if after.Schema == "" {
		after.Schema = before.Schema
	}
	if after.Name == "" {
		after.Name = before.Name
	}

	// 检测 SQLite 是否需要安全整表重建（改列类型/改可空/删列兼容/改主键/改外键/改检查约束）
	if fam == core.FamilySQLite && sqliteNeedsRebuild(before, after) {
		return emitSQLiteRebuild(before, after, opts)
	}

	curName := before.Name
	curRef := qTable(before.Schema, curName, opts)

	// 1. 若表改名，先重命名表
	if !strings.EqualFold(before.Name, after.Name) && after.Name != "" {
		plan.Statements = append(plan.Statements, EmitRenameTable(before.Schema, before.Name, after.Name, opts)...)
		curName = after.Name
		curRef = qTable(after.Schema, curName, opts)
	}

	// 2. 删除已移除或变更的旧外键、旧非主键索引、旧检查约束
	beforeFKs := indexFKs(before.ForeignKeys)
	afterFKs := indexFKs(after.ForeignKeys)
	for k, fk := range beforeFKs {
		if nfk, ok := afterFKs[k]; !ok || !fkEqual(fk, nfk) {
			plan.Statements = append(plan.Statements, emitDropFK(curRef, fk.Name, opts))
		}
	}

	beforeIdxs := indexIndexes(before.Indexes)
	afterIdxs := indexIndexes(after.Indexes)
	for k, idx := range beforeIdxs {
		if idx.Primary {
			continue
		}
		if nidx, ok := afterIdxs[k]; !ok || !idxEqual(idx, nidx, fam) {
			plan.Statements = append(plan.Statements, emitDropIndex(after.Schema, curName, idx.Name, opts))
		}
	}

	beforeChks := indexChecks(before.Checks)
	afterChks := indexChecks(after.Checks)
	hasCheckChange := false
	for k, chk := range beforeChks {
		if nchk, ok := afterChks[k]; !ok || !strings.EqualFold(strings.TrimSpace(chk.Expression), strings.TrimSpace(nchk.Expression)) {
			if chk.Name != "" {
				hasCheckChange = true
				plan.Statements = append(plan.Statements, emitDropCheck(curRef, chk.Name, opts))
			}
		}
	}

	// 3. 列变更：安全重命名识别 / 删除旧列 / 修改已有列 / 新增列
	beforeCols := make(map[string]catalog.ColumnDef, len(before.Columns))
	for _, c := range before.Columns {
		beforeCols[strings.ToLower(c.Name)] = c
	}
	afterCols := make(map[string]catalog.ColumnDef, len(after.Columns))
	for _, c := range after.Columns {
		afterCols[strings.ToLower(c.Name)] = c
	}
	renamedFrom, renamedOldSet := resolveColumnRenames(before, after)

	for _, oldCol := range before.Columns {
		oldKey := strings.ToLower(oldCol.Name)
		if renamedOldSet[oldKey] {
			continue
		}
		if _, exists := afterCols[oldKey]; !exists {
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"ALTER TABLE %s DROP COLUMN %s", curRef, qIdent(oldCol.Name, opts),
			))
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("将永久删除列 %q 及其数据", oldCol.Name))
		}
	}

	for _, newCol := range after.Columns {
		newKey := strings.ToLower(newCol.Name)
		if origName, isRenamed := renamedFrom[newKey]; isRenamed {
			oldCol := beforeCols[strings.ToLower(origName)]
			switch fam {
			case core.FamilyMySQLLike:
				// MySQL 用 CHANGE COLUMN 一步安全完成重命名与列属性/注释更新
				plan.Statements = append(plan.Statements, fmt.Sprintf(
					"ALTER TABLE %s CHANGE COLUMN %s %s",
					curRef, qIdent(oldCol.Name, opts), formatColumnDef(newCol, opts, false),
				))
			case core.FamilyTSQL:
				sch := after.Schema
				if strings.TrimSpace(sch) == "" {
					sch = "dbo"
				}
				plan.Statements = append(plan.Statements, fmt.Sprintf(
					"EXEC sp_rename N'%s.%s.%s', N'%s', N'COLUMN'",
					escapeSQLText(sch), escapeSQLText(curName), escapeSQLText(oldCol.Name), escapeSQLText(newCol.Name),
				))
				if colStructChanged(oldCol, newCol) {
					stmts, warns := emitAlterColumn(curRef, after.Schema, curName, oldCol, newCol, opts)
					plan.Statements = append(plan.Statements, stmts...)
					plan.Warnings = append(plan.Warnings, warns...)
				}
			default:
				plan.Statements = append(plan.Statements, fmt.Sprintf(
					"ALTER TABLE %s RENAME COLUMN %s TO %s",
					curRef, qIdent(oldCol.Name, opts), qIdent(newCol.Name, opts),
				))
				if colStructChanged(oldCol, newCol) {
					stmts, warns := emitAlterColumn(curRef, after.Schema, curName, oldCol, newCol, opts)
					plan.Statements = append(plan.Statements, stmts...)
					plan.Warnings = append(plan.Warnings, warns...)
				} else if oldCol.Comment != newCol.Comment && (fam == core.FamilyPGLike || fam == core.FamilyOracleLike) {
					plan.Statements = append(plan.Statements, fmt.Sprintf(
						"COMMENT ON COLUMN %s.%s IS '%s'", curRef, qIdent(newCol.Name, opts), escapeSQLText(newCol.Comment),
					))
				}
			}
			continue
		}

		oldCol, existed := beforeCols[newKey]
		if !existed {
			colDef := formatColumnDef(newCol, opts, false)
			if fam == core.FamilyTSQL {
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s ADD %s", curRef, colDef))
			} else {
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", curRef, colDef))
			}
			if strings.TrimSpace(newCol.Comment) != "" && (fam == core.FamilyPGLike || fam == core.FamilyOracleLike) {
				plan.Statements = append(plan.Statements, fmt.Sprintf(
					"COMMENT ON COLUMN %s.%s IS '%s'", curRef, qIdent(newCol.Name, opts), escapeSQLText(newCol.Comment),
				))
			}
			continue
		}

		// 已存在列：检查是否有实质变更
		if colStructChanged(oldCol, newCol) {
			stmts, warns := emitAlterColumn(curRef, after.Schema, curName, oldCol, newCol, opts)
			plan.Statements = append(plan.Statements, stmts...)
			plan.Warnings = append(plan.Warnings, warns...)
		} else if oldCol.Comment != newCol.Comment {
			switch fam {
			case core.FamilyMySQLLike:
				plan.Statements = append(plan.Statements, fmt.Sprintf(
					"ALTER TABLE %s MODIFY COLUMN %s", curRef, formatColumnDef(newCol, opts, false),
				))
			case core.FamilyPGLike, core.FamilyOracleLike:
				plan.Statements = append(plan.Statements, fmt.Sprintf(
					"COMMENT ON COLUMN %s.%s IS '%s'", curRef, qIdent(newCol.Name, opts), escapeSQLText(newCol.Comment),
				))
			}
		}
	}

	// 4. 主键变更
	oldPK := resolvePrimaryKey(before)
	newPK := resolvePrimaryKey(after)
	if !strSliceEqualFold(oldPK, newPK) {
		if len(oldPK) > 0 {
			switch fam {
			case core.FamilyMySQLLike:
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s DROP PRIMARY KEY", curRef))
			case core.FamilyPGLike:
				pkName := findPrimaryIndexName(before)
				if pkName == "" {
					pkName = curName + "_pkey"
				}
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", curRef, qIdent(pkName, opts)))
			case core.FamilyTSQL:
				pkName := findPrimaryIndexName(before)
				if pkName != "" {
					plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", curRef, qIdent(pkName, opts)))
				} else {
					plan.Warnings = append(plan.Warnings, "未识别到原 SQL Server 主键约束名，请核对旧主键约束后再重建")
				}
			}
		}
		if len(newPK) > 0 {
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"ALTER TABLE %s ADD PRIMARY KEY (%s)", curRef, qCols(newPK, opts),
			))
		}
	}

	// 5. 新增或变更后的检查约束、索引、外键
	for k, chk := range afterChks {
		if ochk, ok := beforeChks[k]; !ok || !strings.EqualFold(strings.TrimSpace(ochk.Expression), strings.TrimSpace(chk.Expression)) {
			if strings.TrimSpace(chk.Expression) != "" {
				hasCheckChange = true
				notValidSuffix := ""
				if chk.NotValid {
					if isPGKernel(opts.Dialect) {
						notValidSuffix = " NOT VALID"
						plan.Warnings = append(plan.Warnings, fmt.Sprintf("检查约束 %q 使用 NOT VALID 避免全表排他扫描，建议低峰期补跑 ALTER TABLE %s VALIDATE CONSTRAINT %s", chk.Name, curRef, qIdent(chk.Name, opts)))
					} else {
						plan.Warnings = append(plan.Warnings, fmt.Sprintf("当前方言 %s 不支持 CHECK NOT VALID，已按常规立即校验模式生成", opts.Dialect))
					}
				}
				if chk.Name != "" {
					plan.Statements = append(plan.Statements, fmt.Sprintf(
						"ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s)%s", curRef, qIdent(chk.Name, opts), chk.Expression, notValidSuffix,
					))
				} else {
					plan.Statements = append(plan.Statements, fmt.Sprintf(
						"ALTER TABLE %s ADD CHECK (%s)%s", curRef, chk.Expression, notValidSuffix,
					))
				}
			}
		}
	}
	if hasCheckChange && fam == core.FamilyMySQLLike && opts.Dialect != core.DialectMariaDB && opts.ServerVersionNum > 0 && opts.ServerVersionNum < 80016 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("目标 MySQL 版本号 (%d) 低于 8.0.16：内核会解析但静默忽略 CHECK 约束且不支持 DROP CHECK，建议升级至 MySQL 8.0.16+ 或使用触发器校验", opts.ServerVersionNum))
	}

	for k, idx := range afterIdxs {
		if idx.Primary || len(idx.Columns) == 0 {
			continue
		}
		if oidx, ok := beforeIdxs[k]; !ok || !idxEqual(oidx, idx, fam) {
			idxStmts, idxWarns, idxBlocks := formatCreateIndexStmtsWithAudit(after.Schema, curName, idx, opts)
			plan.Statements = append(plan.Statements, idxStmts...)
			plan.Warnings = append(plan.Warnings, idxWarns...)
			plan.BlockingErrors = append(plan.BlockingErrors, idxBlocks...)
		}
	}

	for k, fk := range afterFKs {
		if len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
			continue
		}
		if ofk, ok := beforeFKs[k]; !ok || !fkEqual(ofk, fk) {
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"ALTER TABLE %s ADD %s", curRef, formatForeignKeyConstraint(fk, opts),
			))
		}
	}

	// 6. 表注释 / 引擎 / 字符集 / 表空间 / 存储参数 / 分区变更
	if before.Comment != after.Comment {
		switch fam {
		case core.FamilyMySQLLike:
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"ALTER TABLE %s COMMENT = '%s'", curRef, escapeSQLText(after.Comment),
			))
		case core.FamilyPGLike, core.FamilyOracleLike:
			plan.Statements = append(plan.Statements, fmt.Sprintf(
				"COMMENT ON TABLE %s IS '%s'", curRef, escapeSQLText(after.Comment),
			))
		}
	}
	if fam == core.FamilyMySQLLike {
		if after.Engine != "" && !strings.EqualFold(before.Engine, after.Engine) {
			plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s ENGINE = %s", curRef, strings.TrimSpace(after.Engine)))
		}
		if (after.Charset != "" && !strings.EqualFold(before.Charset, after.Charset)) ||
			(after.Collation != "" && !strings.EqualFold(before.Collation, after.Collation)) {
			var csParts []string
			if strings.TrimSpace(after.Charset) != "" {
				csParts = append(csParts, "DEFAULT CHARSET="+strings.TrimSpace(after.Charset))
			}
			if strings.TrimSpace(after.Collation) != "" {
				csParts = append(csParts, "COLLATE="+strings.TrimSpace(after.Collation))
			}
			if len(csParts) > 0 {
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s %s", curRef, strings.Join(csParts, " ")))
			}
		}
	}

	// 表空间、UNLOGGED 与存储参数变更
	beforeTS := strings.TrimSpace(before.Tablespace)
	afterTS := strings.TrimSpace(after.Tablespace)
	switch {
	case isPGKernel(opts.Dialect):
		if !strings.EqualFold(beforeTS, afterTS) {
			targetTS := afterTS
			if targetTS == "" && beforeTS != "" {
				targetTS = "pg_default"
			}
			if targetTS != "" && !strings.EqualFold(beforeTS, targetTS) {
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s SET TABLESPACE %s", curRef, qIdent(targetTS, opts)))
			}
		}
		if before.Unlogged != after.Unlogged {
			if after.Unlogged {
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s SET UNLOGGED", curRef))
				plan.Warnings = append(plan.Warnings, "切换为 UNLOGGED 将重写表（短暂锁表），且实例异常崩溃时该表数据可能丢失")
			} else {
				plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s SET LOGGED", curRef))
				plan.Warnings = append(plan.Warnings, "切换为 LOGGED 将重写表并持有排他锁")
			}
		}
		setParams, resetKeys := diffStorageParams(before.StorageParams, after.StorageParams)
		if len(setParams) > 0 {
			plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s SET (%s)", curRef, formatStorageParamPairs(setParams)))
		}
		if len(resetKeys) > 0 {
			plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s RESET (%s)", curRef, strings.Join(resetKeys, ", ")))
		}
		// PG / Kingbase 分区主表子分区增量管理（挂载新增 / 安全 DETACH 卸载 / 子分区表空间变更）
		partStmts, partWarns := emitPGAlterPartitions(curRef, after.Schema, curName, before, after, opts)
		plan.Statements = append(plan.Statements, partStmts...)
		plan.Warnings = append(plan.Warnings, partWarns...)

	case fam == core.FamilyOracleLike:
		if afterTS != "" && !strings.EqualFold(beforeTS, afterTS) {
			plan.Statements = append(plan.Statements, fmt.Sprintf("ALTER TABLE %s MOVE TABLESPACE %s", curRef, qIdent(afterTS, opts)))
			plan.Warnings = append(plan.Warnings, "移动表空间（MOVE TABLESPACE）可能短时锁表，并在完成后需要重建受影响的普通索引")
		}
	case fam == core.FamilyMySQLLike:
		partStmts, partWarns := emitMySQLAlterPartitions(curRef, before, after, opts)
		plan.Statements = append(plan.Statements, partStmts...)
		plan.Warnings = append(plan.Warnings, partWarns...)
	}

	return plan
}

// EmitRenameTable 生成跨方言表重命名语句
func EmitRenameTable(schema, oldName, newName string, opts EmitOptions) []string {
	switch opts.Dialect.Family() {
	case core.FamilyMySQLLike:
		return []string{fmt.Sprintf("RENAME TABLE %s TO %s", qTable(schema, oldName, opts), qTable(schema, newName, opts))}
	case core.FamilyTSQL:
		src := oldName
		if schema != "" {
			src = schema + "." + oldName
		}
		return []string{fmt.Sprintf("EXEC sp_rename N'%s', N'%s'", escapeSQLText(src), escapeSQLText(newName))}
	default:
		// PG / Kingbase / SQLite / Oracle
		return []string{fmt.Sprintf("ALTER TABLE %s RENAME TO %s", qTable(schema, oldName, opts), qIdent(newName, opts))}
	}
}

// EmitTruncateTable 生成清空表数据语句（SQLite 自动使用 DELETE FROM）
func EmitTruncateTable(schema, table string, opts EmitOptions) []string {
	ref := qTable(schema, table, opts)
	if opts.Dialect.Family() == core.FamilySQLite {
		return []string{"DELETE FROM " + ref}
	}
	return []string{"TRUNCATE TABLE " + ref}
}

// EmitDropObject 生成删除表/视图/物化视图/函数/过程/触发器 DDL
func EmitDropObject(kind catalog.ObjectKind, schema, name string, opts EmitOptions) []string {
	ref := qTable(schema, name, opts)
	switch kind {
	case catalog.ObjectTable:
		return []string{"DROP TABLE " + ref}
	case catalog.ObjectView:
		return []string{"DROP VIEW " + ref}
	case catalog.ObjectMView:
		return []string{"DROP MATERIALIZED VIEW " + ref}
	case catalog.ObjectFunction:
		return []string{"DROP FUNCTION " + ref}
	case catalog.ObjectProcedure:
		return []string{"DROP PROCEDURE " + ref}
	case catalog.ObjectTrigger:
		return []string{"DROP TRIGGER " + ref}
	default:
		return []string{"DROP TABLE " + ref}
	}
}

// EmitCreateDatabase 生成跨方言建库语句（兼容 PG/Kingbase-Oracle/PolarDB-O 内核及 collation/TEMPLATE template0）
func EmitCreateDatabase(name, charset, collation string, opts EmitOptions) []string {
	qName := qIdent(name, opts)
	if isPGKernel(opts.Dialect) {
		sql := "CREATE DATABASE " + qName
		cs := strings.TrimSpace(charset)
		col := strings.TrimSpace(collation)
		if cs != "" {
			sql += fmt.Sprintf(" ENCODING '%s'", escapeSQLText(cs))
		}
		if col != "" {
			sql += fmt.Sprintf(" LC_COLLATE '%s' LC_CTYPE '%s' TEMPLATE template0", escapeSQLText(col), escapeSQLText(col))
		}
		return []string{sql}
	}
	switch opts.Dialect.Family() {
	case core.FamilyMySQLLike:
		sql := "CREATE DATABASE " + qName
		if strings.TrimSpace(charset) != "" {
			sql += " CHARACTER SET " + strings.TrimSpace(charset)
		}
		if strings.TrimSpace(collation) != "" {
			sql += " COLLATE " + strings.TrimSpace(collation)
		}
		return []string{sql}
	default:
		return []string{"CREATE DATABASE " + qName}
	}
}

// EmitDropDatabase 生成删库语句
func EmitDropDatabase(name string, opts EmitOptions) []string {
	return []string{"DROP DATABASE " + qIdent(name, opts)}
}

// EmitCreateSchema / EmitDropSchema 生成模式运维语句
func EmitCreateSchema(name string, opts EmitOptions) []string {
	return []string{"CREATE SCHEMA " + qIdent(name, opts)}
}

func EmitDropSchema(name string, cascade bool, opts EmitOptions) []string {
	sql := "DROP SCHEMA " + qIdent(name, opts)
	if cascade && isPGKernel(opts.Dialect) {
		sql += " CASCADE"
	}
	return []string{sql}
}

// EmitTableQuickSQL 根据真实表模型一键生成高频 SQL 模板（SELECT / INSERT / UPDATE / DELETE / CREATE）
func EmitTableQuickSQL(ts catalog.TableSchema, templateKind string, opts EmitOptions) string {
	tbl := qTable(ts.Schema, ts.Name, opts)
	cols := make([]string, 0, len(ts.Columns))
	nonPKCols := make([]string, 0, len(ts.Columns))
	pkSet := make(map[string]bool)
	for _, k := range resolvePrimaryKey(ts) {
		pkSet[strings.ToLower(k)] = true
	}
	for _, c := range ts.Columns {
		q := qIdent(c.Name, opts)
		cols = append(cols, q)
		if !pkSet[strings.ToLower(c.Name)] {
			nonPKCols = append(nonPKCols, q)
		}
	}
	if len(cols) == 0 {
		cols = []string{"*"}
	}

	buildWhere := func() string {
		pks := resolvePrimaryKey(ts)
		if len(pks) > 0 {
			parts := make([]string, 0, len(pks))
			for _, k := range pks {
				parts = append(parts, fmt.Sprintf("%s = :%s", qIdent(k, opts), k))
			}
			return strings.Join(parts, " AND ")
		}
		if len(ts.Columns) > 0 {
			c0 := ts.Columns[0].Name
			return fmt.Sprintf("%s = :%s", qIdent(c0, opts), c0)
		}
		return "1 = 0"
	}

	switch strings.ToLower(templateKind) {
	case "create", "ddl":
		plan := EmitCreateTable(ts, opts)
		return strings.Join(plan.Statements, ";\n\n") + ";"
	case "insert":
		vals := make([]string, 0, len(ts.Columns))
		for _, c := range ts.Columns {
			vals = append(vals, ":"+c.Name)
		}
		return fmt.Sprintf("INSERT INTO %s (\n  %s\n)\nVALUES (\n  %s\n);", tbl, strings.Join(cols, ",\n  "), strings.Join(vals, ",\n  "))
	case "update":
		targetCols := nonPKCols
		if len(targetCols) == 0 {
			targetCols = cols
		}
		sets := make([]string, 0, len(targetCols))
		for _, c := range targetCols {
			raw := strings.Trim(c, "\"`[]")
			sets = append(sets, fmt.Sprintf("  %s = :%s", c, raw))
		}
		return fmt.Sprintf("UPDATE %s\nSET\n%s\nWHERE %s;", tbl, strings.Join(sets, ",\n"), buildWhere())
	case "delete":
		return fmt.Sprintf("DELETE FROM %s\nWHERE %s;", tbl, buildWhere())
	default: // select
		limit := "LIMIT 200"
		prefix := "SELECT"
		if opts.Dialect.Family() == core.FamilyTSQL {
			prefix = "SELECT TOP 200"
			limit = ""
		}
		if limit != "" {
			return fmt.Sprintf("%s\n  %s\nFROM %s\n%s;", prefix, strings.Join(cols, ",\n  "), tbl, limit)
		}
		return fmt.Sprintf("%s\n  %s\nFROM %s;", prefix, strings.Join(cols, ",\n  "), tbl)
	}
}

// ---- 内部辅助 ----

func formatColumnDef(col catalog.ColumnDef, opts EmitOptions, sqliteInlinePK bool) string {
	fam := opts.Dialect.Family()
	name := qIdent(col.Name, opts)
	dt := strings.TrimSpace(col.DataType)
	if dt == "" {
		dt = "VARCHAR(255)"
	}

	// 生成列 / 计算列（GENERATED ALWAYS AS (...) STORED / VIRTUAL）
	if genExpr := strings.TrimSpace(col.GeneratedExpr); genExpr != "" {
		switch {
		case fam == core.FamilyTSQL:
			if col.GeneratedStored {
				return fmt.Sprintf("%s AS (%s) PERSISTED", name, genExpr)
			}
			return fmt.Sprintf("%s AS (%s)", name, genExpr)
		case isPGKernel(opts.Dialect):
			parts := []string{name, dt, fmt.Sprintf("GENERATED ALWAYS AS (%s) STORED", genExpr)}
			if !col.Nullable {
				parts = append(parts, "NOT NULL")
			}
			return strings.Join(parts, " ")
		case fam == core.FamilyOracleLike:
			parts := []string{name, dt, fmt.Sprintf("GENERATED ALWAYS AS (%s) VIRTUAL", genExpr)}
			if !col.Nullable {
				parts = append(parts, "NOT NULL")
			}
			return strings.Join(parts, " ")
		default:
			// MySQL 族 / SQLite / 其他 ANSI 方言
			storage := "VIRTUAL"
			if col.GeneratedStored {
				storage = "STORED"
			}
			parts := []string{name, dt, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", genExpr, storage)}
			if !col.Nullable {
				parts = append(parts, "NOT NULL")
			}
			if fam == core.FamilyMySQLLike && strings.TrimSpace(col.Comment) != "" {
				parts = append(parts, fmt.Sprintf("COMMENT '%s'", escapeSQLText(col.Comment)))
			}
			return strings.Join(parts, " ")
		}
	}

	// PG/Kingbase 自增列处理：PG 9.6 降级 SERIAL/BIGSERIAL；PG 10+ 优先 GENERATED BY DEFAULT AS IDENTITY
	if fam == core.FamilyPGLike && col.AutoIncrement {
		low := strings.ToLower(dt)
		if !strings.Contains(low, "serial") {
			if opts.ServerVersionNum > 0 && opts.ServerVersionNum < 100000 {
				if strings.Contains(low, "bigint") || low == "int8" {
					dt = "BIGSERIAL"
				} else if strings.Contains(low, "smallint") || low == "int2" {
					dt = "SMALLSERIAL"
				} else {
					dt = "SERIAL"
				}
			} else {
				dt = dt + " GENERATED BY DEFAULT AS IDENTITY"
			}
		}
	}

	// SQLite AUTOINCREMENT 必须是 INTEGER PRIMARY KEY AUTOINCREMENT
	if fam == core.FamilySQLite && sqliteInlinePK {
		return fmt.Sprintf("%s INTEGER PRIMARY KEY AUTOINCREMENT", name)
	}

	parts := []string{name, dt}

	if fam == core.FamilyTSQL && col.AutoIncrement && !strings.Contains(strings.ToLower(dt), "identity") {
		parts = append(parts, "IDENTITY(1,1)")
	}

	if !col.Nullable {
		parts = append(parts, "NOT NULL")
	}

	if col.DefaultExpr != nil && strings.TrimSpace(*col.DefaultExpr) != "" && !col.AutoIncrement {
		parts = append(parts, "DEFAULT "+strings.TrimSpace(*col.DefaultExpr))
	}

	if fam == core.FamilyMySQLLike {
		if col.AutoIncrement {
			parts = append(parts, "AUTO_INCREMENT")
		}
		if strings.TrimSpace(col.Comment) != "" {
			parts = append(parts, fmt.Sprintf("COMMENT '%s'", escapeSQLText(col.Comment)))
		}
	}

	return strings.Join(parts, " ")
}

func formatForeignKeyConstraint(fk catalog.ForeignKeyDef, opts EmitOptions) string {
	var b strings.Builder
	if strings.TrimSpace(fk.Name) != "" {
		fmt.Fprintf(&b, "CONSTRAINT %s ", qIdent(fk.Name, opts))
	}
	refTbl := qTable(fk.RefSchema, fk.RefTable, opts)
	fmt.Fprintf(&b, "FOREIGN KEY (%s) REFERENCES %s (%s)", qCols(fk.Columns, opts), refTbl, qCols(fk.RefColumns, opts))
	if od := strings.TrimSpace(fk.OnDelete); od != "" && !strings.EqualFold(od, "NO ACTION") {
		fmt.Fprintf(&b, " ON DELETE %s", strings.ToUpper(od))
	}
	if ou := strings.TrimSpace(fk.OnUpdate); ou != "" && !strings.EqualFold(ou, "NO ACTION") {
		fmt.Fprintf(&b, " ON UPDATE %s", strings.ToUpper(ou))
	}
	return b.String()
}

func formatIndexKey(raw string, opts EmitOptions) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// 表达式索引（如 LOWER(email)、(a + b) DESC）直接保留原样，避免被错误包引号
	if strings.ContainsAny(s, "()") {
		return s
	}
	fields := strings.Fields(s)
	if len(fields) == 1 {
		return qIdent(fields[0], opts)
	}
	// 支持 "col DESC" / "col ASC NULLS LAST" / "col vector_cosine_ops" / "col gist_geometry_ops_2d" 等修饰与操作符类
	colPart := qIdent(fields[0], opts)
	rest := make([]string, 0, len(fields)-1)
	for i := 1; i < len(fields); i++ {
		tok := fields[i]
		up := strings.ToUpper(tok)
		if up == "ASC" || up == "DESC" || up == "NULLS" || up == "FIRST" || up == "LAST" {
			rest = append(rest, up)
		} else {
			rest = append(rest, tok)
		}
	}
	return colPart + " " + strings.Join(rest, " ")
}

func formatIndexKeys(cols []string, opts EmitOptions) string {
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		if formatted := formatIndexKey(c, opts); formatted != "" {
			out = append(out, formatted)
		}
	}
	return strings.Join(out, ", ")
}

func formatIndexKeysWithOpClass(cols []string, opClass string, opts EmitOptions) string {
	op := strings.TrimSpace(opClass)
	out := make([]string, 0, len(cols))
	for i, c := range cols {
		formatted := formatIndexKey(c, opts)
		if formatted == "" {
			continue
		}
		if i == 0 && op != "" && !strings.Contains(strings.ToLower(formatted), strings.ToLower(op)) {
			formatted = formatted + " " + op
		}
		out = append(out, formatted)
	}
	return strings.Join(out, ", ")
}

func formatCreateIndex(schema, table string, idx catalog.IndexDef, opts EmitOptions) string {
	fam := opts.Dialect.Family()
	idxName := qIdent(idx.Name, opts)
	tblRef := qTable(schema, table, opts)
	colsExpr := formatIndexKeys(idx.Columns, opts)
	idxType := strings.ToUpper(strings.TrimSpace(idx.IndexType))
	opClass := strings.TrimSpace(idx.OpClass)
	whereClause := strings.TrimSpace(idx.Where)
	comment := strings.TrimSpace(idx.Comment)

	switch {
	case isPGKernel(opts.Dialect):
		pgColsExpr := formatIndexKeysWithOpClass(idx.Columns, opClass, opts)
		var b strings.Builder
		b.WriteString("CREATE ")
		if idx.Unique && !isPGVectorIndexType(idxType) {
			b.WriteString("UNIQUE ")
		}
		b.WriteString("INDEX ")
		if idx.Concurrently {
			b.WriteString("CONCURRENTLY ")
		}
		fmt.Fprintf(&b, "%s ON %s", idxName, tblRef)
		if idxType != "" && idxType != "BTREE" {
			fmt.Fprintf(&b, " USING %s", strings.ToLower(idxType))
		}
		fmt.Fprintf(&b, " (%s)", pgColsExpr)
		if withClause := formatPGStorageParamsClause(idx.WithParams); withClause != "" {
			b.WriteByte(' ')
			b.WriteString(withClause)
		}
		if idxTS := strings.TrimSpace(idx.Tablespace); idxTS != "" {
			// PG 语法要求 TABLESPACE 必须位于 WITH 之后、WHERE 条件谓词之前
			fmt.Fprintf(&b, " TABLESPACE %s", qIdent(idxTS, opts))
		}
		if whereClause != "" {
			fmt.Fprintf(&b, " WHERE %s", whereClause)
		}
		return b.String()

	case fam == core.FamilyMySQLLike:
		if idxType == "VECTOR" || idxType == "HNSW" {
			return formatMySQLVectorIndex(idxName, tblRef, idx, opts)
		}
		var b strings.Builder
		b.WriteString("CREATE ")
		if idxType == "FULLTEXT" || idxType == "SPATIAL" {
			fmt.Fprintf(&b, "%s ", idxType)
		} else if idx.Unique {
			b.WriteString("UNIQUE ")
		}
		fmt.Fprintf(&b, "INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		if idxType == "HASH" || idxType == "RTREE" {
			fmt.Fprintf(&b, " USING %s", idxType)
		}
		if comment != "" {
			fmt.Fprintf(&b, " COMMENT '%s'", escapeSQLText(comment))
		}
		return b.String()

	case fam == core.FamilyTSQL:
		if idxType == "SPATIAL" {
			return fmt.Sprintf("CREATE SPATIAL INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		}
		if idxType == "VECTOR" {
			return fmt.Sprintf("CREATE VECTOR INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		}
		var b strings.Builder
		b.WriteString("CREATE ")
		if strings.Contains(idxType, "COLUMNSTORE") {
			if strings.HasPrefix(idxType, "CLUSTERED") {
				b.WriteString("CLUSTERED COLUMNSTORE ")
			} else {
				b.WriteString("NONCLUSTERED COLUMNSTORE ")
			}
		} else {
			if idx.Unique {
				b.WriteString("UNIQUE ")
			}
			if idxType == "CLUSTERED" {
				b.WriteString("CLUSTERED ")
			}
		}
		fmt.Fprintf(&b, "INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		if whereClause != "" {
			fmt.Fprintf(&b, " WHERE %s", whereClause)
		}
		return b.String()

	case fam == core.FamilyOracleLike:
		if idxType == "VECTOR" {
			var b strings.Builder
			fmt.Fprintf(&b, "CREATE VECTOR INDEX %s ON %s (%s) ORGANIZATION INMEMORY NEIGHBOR GRAPH", idxName, tblRef, colsExpr)
			if opClass != "" {
				fmt.Fprintf(&b, " DISTANCE %s", strings.ToUpper(opClass))
			}
			if pairs := formatStorageParamPairs(idx.WithParams); pairs != "" {
				fmt.Fprintf(&b, " WITH TARGET ACCURACY 95 PARAMETERS (%s)", pairs)
			}
			if idxTS := strings.TrimSpace(idx.Tablespace); idxTS != "" {
				fmt.Fprintf(&b, " TABLESPACE %s", qIdent(idxTS, opts))
			}
			return b.String()
		}
		if idxType == "SPATIAL" {
			var b strings.Builder
			fmt.Fprintf(&b, "CREATE INDEX %s ON %s (%s) INDEXTYPE IS MDSYS.SPATIAL_INDEX", idxName, tblRef, colsExpr)
			if idxTS := strings.TrimSpace(idx.Tablespace); idxTS != "" {
				fmt.Fprintf(&b, " TABLESPACE %s", qIdent(idxTS, opts))
			}
			return b.String()
		}
		var b strings.Builder
		b.WriteString("CREATE ")
		if idxType == "BITMAP" {
			b.WriteString("BITMAP ")
		} else if idx.Unique {
			b.WriteString("UNIQUE ")
		}
		fmt.Fprintf(&b, "INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		if idxType == "REVERSE" || idxType == "NORMAL/REV" {
			b.WriteString(" REVERSE")
		}
		if idxTS := strings.TrimSpace(idx.Tablespace); idxTS != "" {
			fmt.Fprintf(&b, " TABLESPACE %s", qIdent(idxTS, opts))
		}
		return b.String()

	default:
		// SQLite 及其他 ANSI 方言
		var b strings.Builder
		b.WriteString("CREATE ")
		if idx.Unique && !isPGVectorIndexType(idxType) {
			b.WriteString("UNIQUE ")
		}
		fmt.Fprintf(&b, "INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		if whereClause != "" {
			fmt.Fprintf(&b, " WHERE %s", whereClause)
		}
		return b.String()
	}
}

func dialectSupportsPartialIndex(d core.DialectId) bool {
	if isPGKernel(d) {
		return true
	}
	switch d.Family() {
	case core.FamilySQLite, core.FamilyTSQL:
		return true
	default:
		return false
	}
}

func formatCreateIndexStmtsWithAudit(schema, table string, idx catalog.IndexDef, opts EmitOptions) (stmts []string, warns []string, blocks []string) {
	whereClause := strings.TrimSpace(idx.Where)
	if whereClause != "" && !dialectSupportsPartialIndex(opts.Dialect) {
		if idx.Unique {
			blocks = append(blocks, fmt.Sprintf(
				"方言 %s 不支持部分唯一索引（WHERE %s）：若静默忽略 WHERE 将建成全表 UNIQUE 索引锁死软删除/条件唯一业务，已阻断！请改用虚拟生成列（GENERATED COLUMN）+ 普通 UNIQUE 索引方案",
				opts.Dialect, whereClause,
			))
			return nil, warns, blocks
		}
		warns = append(warns, fmt.Sprintf(
			"方言 %s 不支持条件/部分索引（WHERE %s），已忽略 WHERE 子句改为全表普通索引 %q，请核对存储与写入开销",
			opts.Dialect, whereClause, idx.Name,
		))
	}
	if idx.Concurrently && !isPGKernel(opts.Dialect) {
		warns = append(warns, fmt.Sprintf("方言 %s 不支持 CREATE INDEX CONCURRENTLY，已按常规建索引语法生成 %q", opts.Dialect, idx.Name))
	}
	if strings.TrimSpace(idx.OpClass) != "" && !isPGKernel(opts.Dialect) && opts.Dialect.Family() != core.FamilyOracleLike {
		warns = append(warns, fmt.Sprintf("方言 %s 不支持索引操作符类 op_class=%q，已自动忽略", opts.Dialect, idx.OpClass))
	}
	return formatCreateIndexStmts(schema, table, idx, opts), warns, blocks
}

func formatCreateIndexStmts(schema, table string, idx catalog.IndexDef, opts EmitOptions) []string {
	stmts := []string{formatCreateIndex(schema, table, idx, opts)}
	if opts.Dialect.Family() == core.FamilyPGLike && strings.TrimSpace(idx.Comment) != "" {
		idxRef := qIdent(idx.Name, opts)
		if strings.TrimSpace(schema) != "" {
			idxRef = qTable(schema, idx.Name, opts)
		}
		stmts = append(stmts, fmt.Sprintf("COMMENT ON INDEX %s IS '%s'", idxRef, escapeSQLText(idx.Comment)))
	}
	return stmts
}

func emitDropIndex(schema, table, idxName string, opts EmitOptions) string {
	switch opts.Dialect.Family() {
	case core.FamilyMySQLLike:
		return fmt.Sprintf("DROP INDEX %s ON %s", qIdent(idxName, opts), qTable(schema, table, opts))
	case core.FamilyTSQL:
		return fmt.Sprintf("DROP INDEX %s ON %s", qIdent(idxName, opts), qTable(schema, table, opts))
	default:
		if schema != "" && opts.Dialect.Family() == core.FamilyPGLike {
			return fmt.Sprintf("DROP INDEX %s", qTable(schema, idxName, opts))
		}
		return fmt.Sprintf("DROP INDEX %s", qIdent(idxName, opts))
	}
}

func emitDropFK(tblRef, fkName string, opts EmitOptions) string {
	if opts.Dialect.Family() == core.FamilyMySQLLike {
		return fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s", tblRef, qIdent(fkName, opts))
	}
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", tblRef, qIdent(fkName, opts))
}

func emitDropCheck(tblRef, chkName string, opts EmitOptions) string {
	if opts.Dialect.Family() == core.FamilyMySQLLike && opts.Dialect != core.DialectMariaDB {
		return fmt.Sprintf("ALTER TABLE %s DROP CHECK %s", tblRef, qIdent(chkName, opts))
	}
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", tblRef, qIdent(chkName, opts))
}

func emitAlterColumn(tblRef, schema, table string, oldCol, newCol catalog.ColumnDef, opts EmitOptions) ([]string, []string) {
	fam := opts.Dialect.Family()
	var stmts []string
	var warns []string
	qCol := qIdent(newCol.Name, opts)

	switch fam {
	case core.FamilyMySQLLike:
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s", tblRef, formatColumnDef(newCol, opts, false)))

	case core.FamilyPGLike:
		if !strings.EqualFold(strings.TrimSpace(oldCol.DataType), strings.TrimSpace(newCol.DataType)) {
			stmts = append(stmts, fmt.Sprintf(
				"ALTER TABLE %s ALTER COLUMN %s TYPE %s USING %s::%s",
				tblRef, qCol, newCol.DataType, qCol, newCol.DataType,
			))
		}
		if oldCol.Nullable != newCol.Nullable {
			if newCol.Nullable {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL", tblRef, qCol))
			} else {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL", tblRef, qCol))
			}
		}
		if !ptrStrEqual(oldCol.DefaultExpr, newCol.DefaultExpr) {
			if newCol.DefaultExpr == nil || strings.TrimSpace(*newCol.DefaultExpr) == "" {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT", tblRef, qCol))
			} else {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s", tblRef, qCol, strings.TrimSpace(*newCol.DefaultExpr)))
			}
		}
		if oldCol.Comment != newCol.Comment {
			stmts = append(stmts, fmt.Sprintf("COMMENT ON COLUMN %s.%s IS '%s'", tblRef, qCol, escapeSQLText(newCol.Comment)))
		}

	case core.FamilyTSQL:
		nullClause := "NULL"
		if !newCol.Nullable {
			nullClause = "NOT NULL"
		}
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s %s %s", tblRef, qCol, newCol.DataType, nullClause))
		if !ptrStrEqual(oldCol.DefaultExpr, newCol.DefaultExpr) {
			warns = append(warns, fmt.Sprintf("SQL Server 修改列 %q 默认值需先删除原默认约束，请核对后执行", newCol.Name))
		}
		_ = schema
		_ = table

	default:
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s MODIFY %s", tblRef, formatColumnDef(newCol, opts, false)))
	}

	return stmts, warns
}

func resolveColumnRenames(before, after catalog.TableSchema) (renamedFrom map[string]string, renamedOldSet map[string]bool) {
	beforeCols := make(map[string]catalog.ColumnDef, len(before.Columns))
	for _, c := range before.Columns {
		beforeCols[strings.ToLower(c.Name)] = c
	}
	renamedFrom = make(map[string]string)
	renamedOldSet = make(map[string]bool)
	for _, nc := range after.Columns {
		orig := strings.TrimSpace(nc.OriginalName)
		if orig == "" || strings.EqualFold(orig, nc.Name) {
			continue
		}
		origKey := strings.ToLower(orig)
		newKey := strings.ToLower(nc.Name)
		oldCol, ok := beforeCols[origKey]
		if !ok || renamedOldSet[origKey] {
			continue
		}
		// 若已有新列仍叫原名且未改名，则避免冲突
		renamedFrom[newKey] = oldCol.Name
		renamedOldSet[origKey] = true
	}
	return renamedFrom, renamedOldSet
}

func sqliteNeedsRebuild(before, after catalog.TableSchema) bool {
	if !strSliceEqualFold(resolvePrimaryKey(before), resolvePrimaryKey(after)) {
		return true
	}
	if !fksEqual(before.ForeignKeys, after.ForeignKeys) || !checksEqual(before.Checks, after.Checks) {
		return true
	}
	beforeCols := make(map[string]catalog.ColumnDef, len(before.Columns))
	for _, c := range before.Columns {
		beforeCols[strings.ToLower(c.Name)] = c
	}
	renamedFrom, renamedOldSet := resolveColumnRenames(before, after)
	for _, nc := range after.Columns {
		newKey := strings.ToLower(nc.Name)
		if origName, ok := renamedFrom[newKey]; ok {
			if oc, exists := beforeCols[strings.ToLower(origName)]; exists && colStructChanged(oc, nc) {
				return true
			}
			continue
		}
		if oc, ok := beforeCols[newKey]; ok {
			if colStructChanged(oc, nc) {
				return true
			}
		}
	}
	// SQLite 删除列在旧版或涉及索引约束时也统一走安全整表重建（重命名列不算删列）
	afterCols := make(map[string]bool, len(after.Columns))
	for _, c := range after.Columns {
		afterCols[strings.ToLower(c.Name)] = true
	}
	for _, oc := range before.Columns {
		oldKey := strings.ToLower(oc.Name)
		if renamedOldSet[oldKey] {
			continue
		}
		if !afterCols[oldKey] {
			return true
		}
	}
	return false
}

func emitSQLiteRebuild(before, after catalog.TableSchema, opts EmitOptions) DDLPlan {
	tmpName := "__dbstudio_rebuild_" + after.Name
	tmpSchema := after
	tmpSchema.Name = tmpName
	tmpSchema.Indexes = nil // 索引在重命名后再建，防同名冲突

	tmpPlan := EmitCreateTable(tmpSchema, opts)

	// 计算公共列及重命名列映射，安全搬迁既有数据不丢列
	beforeMap := make(map[string]string, len(before.Columns))
	for _, c := range before.Columns {
		beforeMap[strings.ToLower(c.Name)] = c.Name
	}
	renamedFrom, _ := resolveColumnRenames(before, after)
	var dstCols []string
	var srcCols []string
	for _, c := range after.Columns {
		key := strings.ToLower(c.Name)
		if origName, isRenamed := renamedFrom[key]; isRenamed {
			dstCols = append(dstCols, c.Name)
			srcCols = append(srcCols, origName)
		} else if origName, ok := beforeMap[key]; ok {
			dstCols = append(dstCols, c.Name)
			srcCols = append(srcCols, origName)
		}
	}

	stmts := []string{"PRAGMA foreign_keys = OFF"}
	stmts = append(stmts, tmpPlan.Statements...)
	if len(dstCols) > 0 {
		stmts = append(stmts, fmt.Sprintf(
			"INSERT INTO %s (%s) SELECT %s FROM %s",
			qIdent(tmpName, opts), qCols(dstCols, opts), qCols(srcCols, opts), qIdent(before.Name, opts),
		))
	}
	stmts = append(stmts, "DROP TABLE "+qIdent(before.Name, opts))
	stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME TO %s", qIdent(tmpName, opts), qIdent(after.Name, opts)))
	for _, idx := range after.Indexes {
		if idx.Primary || len(idx.Columns) == 0 {
			continue
		}
		stmts = append(stmts, formatCreateIndexStmts("", after.Name, idx, opts)...)
	}
	stmts = append(stmts, "PRAGMA foreign_keys = ON")

	return DDLPlan{
		Statements:      stmts,
		Warnings:        []string{"SQLite 不支持原地修改列/主键/外键，已自动生成事务安全的整表重建迁移脚本（保留全部公共列及重命名列数据）"},
		RequiresRebuild: true,
	}
}

func resolvePrimaryKey(ts catalog.TableSchema) []string {
	if len(ts.PrimaryKey) > 0 {
		return ts.PrimaryKey
	}
	var out []string
	for _, c := range ts.Columns {
		if c.IsPrimaryKey {
			out = append(out, c.Name)
		}
	}
	return out
}

func hasAutoIncCol(cols []catalog.ColumnDef, name string) bool {
	for _, c := range cols {
		if strings.EqualFold(c.Name, name) && c.AutoIncrement {
			return true
		}
	}
	return false
}

func colStructChanged(a, b catalog.ColumnDef) bool {
	return !strings.EqualFold(strings.TrimSpace(a.DataType), strings.TrimSpace(b.DataType)) ||
		a.Nullable != b.Nullable ||
		a.AutoIncrement != b.AutoIncrement ||
		!ptrStrEqual(a.DefaultExpr, b.DefaultExpr) ||
		!strings.EqualFold(strings.TrimSpace(a.GeneratedExpr), strings.TrimSpace(b.GeneratedExpr)) ||
		a.GeneratedStored != b.GeneratedStored
}

func ptrStrEqual(a, b *string) bool {
	sa, sb := "", ""
	if a != nil {
		sa = strings.TrimSpace(*a)
	}
	if b != nil {
		sb = strings.TrimSpace(*b)
	}
	return sa == sb
}

func strSliceEqualFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func indexFKs(list []catalog.ForeignKeyDef) map[string]catalog.ForeignKeyDef {
	m := make(map[string]catalog.ForeignKeyDef, len(list))
	for _, item := range list {
		key := strings.ToLower(item.Name)
		if key == "" {
			key = strings.ToLower(strings.Join(item.Columns, ",") + "->" + item.RefTable)
		}
		m[key] = item
	}
	return m
}

func fkEqual(a, b catalog.ForeignKeyDef) bool {
	return strSliceEqualFold(a.Columns, b.Columns) &&
		strings.EqualFold(a.RefTable, b.RefTable) &&
		strSliceEqualFold(a.RefColumns, b.RefColumns) &&
		strings.EqualFold(a.OnDelete, b.OnDelete) &&
		strings.EqualFold(a.OnUpdate, b.OnUpdate)
}

func indexIndexes(list []catalog.IndexDef) map[string]catalog.IndexDef {
	m := make(map[string]catalog.IndexDef, len(list))
	for _, item := range list {
		if item.Name != "" {
			m[strings.ToLower(item.Name)] = item
		}
	}
	return m
}

func normalizeIndexType(raw string, fam core.DialectFamily) string {
	t := strings.ToUpper(strings.TrimSpace(raw))
	switch fam {
	case core.FamilyPGLike, core.FamilyMySQLLike:
		if t == "" {
			return "BTREE"
		}
		return t
	case core.FamilyTSQL:
		if t == "" {
			return "NONCLUSTERED"
		}
		return t
	case core.FamilyOracleLike:
		if t == "" {
			return "NORMAL"
		}
		if t == "NORMAL/REV" {
			return "REVERSE"
		}
		return t
	case core.FamilySQLite:
		return ""
	default:
		return t
	}
}

func normalizeIndexWhere(raw string) string {
	s := strings.TrimSpace(raw)
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		wrapped := true
		inSingle := false
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if ch == '\'' {
				inSingle = !inSingle
				continue
			}
			if inSingle {
				continue
			}
			if ch == '(' {
				depth++
			} else if ch == ')' {
				depth--
				if depth == 0 && i < len(s)-1 {
					wrapped = false
					break
				}
			}
		}
		if !wrapped {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func idxEqual(a, b catalog.IndexDef, fam core.DialectFamily) bool {
	tsEqual := true
	if fam == core.FamilyPGLike || fam == core.FamilyOracleLike {
		tsEqual = strings.EqualFold(strings.TrimSpace(a.Tablespace), strings.TrimSpace(b.Tablespace))
	}
	setDiff, resetDiff := diffStorageParams(a.WithParams, b.WithParams)
	return a.Unique == b.Unique &&
		strSliceEqualFold(a.Columns, b.Columns) &&
		normalizeIndexType(a.IndexType, fam) == normalizeIndexType(b.IndexType, fam) &&
		strings.EqualFold(strings.TrimSpace(a.OpClass), strings.TrimSpace(b.OpClass)) &&
		len(setDiff) == 0 && len(resetDiff) == 0 &&
		normalizeIndexWhere(a.Where) == normalizeIndexWhere(b.Where) &&
		tsEqual &&
		strings.TrimSpace(a.Comment) == strings.TrimSpace(b.Comment)
}

func indexChecks(list []catalog.CheckDef) map[string]catalog.CheckDef {
	m := make(map[string]catalog.CheckDef, len(list))
	for _, item := range list {
		k := strings.ToLower(strings.TrimSpace(item.Name))
		if k == "" {
			k = normalizeIndexWhere(item.Expression)
		}
		m[k] = item
	}
	return m
}

func checksEqual(a, b []catalog.CheckDef) bool {
	am := indexChecks(a)
	bm := indexChecks(b)
	if len(am) != len(bm) {
		return false
	}
	for k, ca := range am {
		cb, ok := bm[k]
		if !ok {
			return false
		}
		if normalizeIndexWhere(ca.Expression) != normalizeIndexWhere(cb.Expression) {
			return false
		}
	}
	return true
}

func fksEqual(a, b []catalog.ForeignKeyDef) bool {
	am := indexFKs(a)
	bm := indexFKs(b)
	if len(am) != len(bm) {
		return false
	}
	for k, fa := range am {
		fb, ok := bm[k]
		if !ok || !fkEqual(fa, fb) {
			return false
		}
	}
	return true
}

func findPrimaryIndexName(ts catalog.TableSchema) string {
	for _, idx := range ts.Indexes {
		if idx.Primary && idx.Name != "" {
			return idx.Name
		}
	}
	return ""
}
