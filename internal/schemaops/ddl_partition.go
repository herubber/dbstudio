package schemaops

import (
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
)

// isPGKernel 判断方言底层是否为 PostgreSQL 内核（含人大金仓 Oracle 兼容模式与 PolarDB-O，均原生支持 PG 声明式分区与表空间语法）
func isPGKernel(id core.DialectId) bool {
	return id.Family() == core.FamilyPGLike || id == core.DialectKingbaseOracle || id == core.DialectPolarDBO
}

func isPGVectorIndexType(idxType string) bool {
	switch strings.ToUpper(strings.TrimSpace(idxType)) {
	case "HNSW", "IVFFLAT", "DISKANN", "VCHORDRQ", "VCHORDG", "IVFPQ", "VECTOR":
		return true
	default:
		return false
	}
}

// formatMySQLVectorIndex 按 MariaDB / TiDB / OceanBase-MySQL 真实方言语法生成向量索引 DDL
func formatMySQLVectorIndex(idxName, tblRef string, idx catalog.IndexDef, opts EmitOptions) string {
	colsExpr := formatIndexKeys(idx.Columns, opts)
	op := strings.TrimSpace(idx.OpClass)
	switch opts.Dialect {
	case core.DialectMariaDB:
		var b strings.Builder
		fmt.Fprintf(&b, "CREATE VECTOR INDEX %s ON %s (%s)", idxName, tblRef, colsExpr)
		for _, p := range idx.WithParams {
			k := strings.ToUpper(strings.TrimSpace(p.Key))
			v := strings.TrimSpace(p.Value)
			if k != "" && v != "" {
				fmt.Fprintf(&b, " %s=%s", k, v)
			}
		}
		if op != "" {
			fmt.Fprintf(&b, " DISTANCE=%s", strings.ToLower(op))
		}
		return b.String()
	case core.DialectTiDB:
		fn := strings.ToUpper(op)
		if fn == "" || fn == "COSINE" {
			fn = "VEC_COSINE_DISTANCE"
		} else if fn == "L2" || fn == "EUCLIDEAN" {
			fn = "VEC_L2_DISTANCE"
		}
		return fmt.Sprintf("CREATE VECTOR INDEX %s ON %s ((%s(%s))) USING HNSW", idxName, tblRef, fn, colsExpr)
	default:
		// OceanBase-MySQL 及其他兼容扩展
		var optsList []string
		if op != "" {
			optsList = append(optsList, fmt.Sprintf("distance=%s", strings.ToLower(op)))
		}
		hasType := false
		for _, p := range idx.WithParams {
			k := strings.TrimSpace(p.Key)
			v := strings.TrimSpace(p.Value)
			if k != "" && v != "" {
				if strings.EqualFold(k, "type") {
					hasType = true
				}
				optsList = append(optsList, fmt.Sprintf("%s=%s", k, v))
			}
		}
		if !hasType {
			optsList = append(optsList, "type=hnsw")
		}
		return fmt.Sprintf("CREATE VECTOR INDEX %s ON %s (%s) WITH (%s)", idxName, tblRef, colsExpr, strings.Join(optsList, ", "))
	}
}

// emitPGCreatePartitionChild 生成 PG / Kingbase 声明式分区子表（CREATE [UNLOGGED] TABLE ... PARTITION OF ...）
func emitPGCreatePartitionChild(schema catalog.TableSchema, opts EmitOptions) DDLPlan {
	plan := DDLPlan{
		Statements: []string{},
		Warnings:   []string{},
	}
	part := schema.Partition
	if part == nil || strings.TrimSpace(part.ParentTable) == "" {
		return plan
	}

	tblRef := qTable(schema.Schema, schema.Name, opts)
	parentSchema := strings.TrimSpace(part.ParentSchema)
	if parentSchema == "" {
		parentSchema = schema.Schema
	}
	parentRef := qTable(parentSchema, strings.TrimSpace(part.ParentTable), opts)

	boundClause := formatPGPartitionBound(
		part.BoundKind,
		part.RangeFrom,
		part.RangeTo,
		part.ListValues,
		part.HashModulus,
		part.HashRemainder,
		part.BoundExpr,
	)
	if boundClause == "" {
		boundClause = "DEFAULT"
		plan.Warnings = append(plan.Warnings, "未指定具体分区边界，已默认生成 DEFAULT 默认分区，请核对边界条件")
	}

	// 可选子表局部表级约束（检查约束 / 外键约束）
	var childConstraints []string
	for _, chk := range schema.Checks {
		expr := strings.TrimSpace(chk.Expression)
		if expr == "" {
			continue
		}
		if strings.TrimSpace(chk.Name) != "" {
			childConstraints = append(childConstraints, fmt.Sprintf("  CONSTRAINT %s CHECK (%s)", qIdent(chk.Name, opts), expr))
		} else {
			childConstraints = append(childConstraints, fmt.Sprintf("  CHECK (%s)", expr))
		}
	}
	for _, fk := range schema.ForeignKeys {
		if len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
			continue
		}
		childConstraints = append(childConstraints, "  "+formatForeignKeyConstraint(fk, opts))
	}

	var b strings.Builder
	if schema.Unlogged {
		b.WriteString("CREATE UNLOGGED TABLE ")
	} else {
		b.WriteString("CREATE TABLE ")
	}
	fmt.Fprintf(&b, "%s PARTITION OF %s", tblRef, parentRef)
	if len(childConstraints) > 0 {
		fmt.Fprintf(&b, " (\n%s\n)", strings.Join(childConstraints, ",\n"))
	}
	fmt.Fprintf(&b, " %s", boundClause)
	if withClause := formatPGStorageParamsClause(schema.StorageParams); withClause != "" {
		b.WriteByte(' ')
		b.WriteString(withClause)
	}
	if tsName := strings.TrimSpace(schema.Tablespace); tsName != "" {
		fmt.Fprintf(&b, " TABLESPACE %s", qIdent(tsName, opts))
	}

	plan.Statements = append(plan.Statements, b.String())

	if strings.TrimSpace(schema.Comment) != "" {
		plan.Statements = append(plan.Statements, fmt.Sprintf(
			"COMMENT ON TABLE %s IS '%s'", tblRef, escapeSQLText(schema.Comment),
		))
	}
	for _, idx := range schema.Indexes {
		if idx.Primary || len(idx.Columns) == 0 {
			continue
		}
		plan.Statements = append(plan.Statements, formatCreateIndexStmts(schema.Schema, schema.Name, idx, opts)...)
	}
	return plan
}

// formatPGCreatePartitionChildStmt 生成单个子分区的 CREATE TABLE ... PARTITION OF ... 语句
func formatPGCreatePartitionChildStmt(parentSchema, parentTable string, unlogged bool, child catalog.PartitionChildDef, opts EmitOptions) string {
	childName := strings.TrimSpace(child.Name)
	if childName == "" {
		return ""
	}
	childSchema := strings.TrimSpace(child.Schema)
	if childSchema == "" {
		childSchema = parentSchema
	}
	boundClause := formatPGPartitionBound(
		child.BoundKind,
		child.RangeFrom,
		child.RangeTo,
		child.ListValues,
		child.HashModulus,
		child.HashRemainder,
		child.BoundExpr,
	)
	if boundClause == "" {
		return ""
	}
	childRef := qTable(childSchema, childName, opts)
	parentRef := qTable(parentSchema, parentTable, opts)

	var b strings.Builder
	if unlogged {
		b.WriteString("CREATE UNLOGGED TABLE ")
	} else {
		b.WriteString("CREATE TABLE ")
	}
	fmt.Fprintf(&b, "%s PARTITION OF %s %s", childRef, parentRef, boundClause)
	if tsName := strings.TrimSpace(child.Tablespace); tsName != "" {
		fmt.Fprintf(&b, " TABLESPACE %s", qIdent(tsName, opts))
	}
	return b.String()
}

// formatPGPartitionBound 将结构化边界渲染为标准 PG / Kingbase 分区边界子句
func formatPGPartitionBound(kind, rangeFrom, rangeTo, listValues string, hashMod, hashRem int, rawExpr string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	switch k {
	case "default":
		return "DEFAULT"
	case "range":
		from := strings.TrimSpace(rangeFrom)
		to := strings.TrimSpace(rangeTo)
		if from != "" && to != "" {
			return fmt.Sprintf("FOR VALUES FROM (%s) TO (%s)", from, to)
		}
	case "list":
		vals := strings.TrimSpace(listValues)
		if vals != "" {
			return fmt.Sprintf("FOR VALUES IN (%s)", vals)
		}
	case "hash":
		if hashMod > 0 && hashRem >= 0 && hashRem < hashMod {
			return fmt.Sprintf("FOR VALUES WITH (MODULUS %d, REMAINDER %d)", hashMod, hashRem)
		}
	}

	raw := strings.TrimSpace(rawExpr)
	if raw == "" {
		return ""
	}
	upper := strings.ToUpper(raw)
	if upper == "DEFAULT" || strings.HasPrefix(upper, "FOR VALUES") {
		return raw
	}
	return "FOR VALUES " + raw
}

func formatPGStorageParamsClause(params []catalog.StorageParam) string {
	pairs := formatStorageParamPairs(params)
	if pairs == "" {
		return ""
	}
	return fmt.Sprintf("WITH (%s)", pairs)
}

func formatStorageParamPairs(params []catalog.StorageParam) string {
	out := make([]string, 0, len(params))
	for _, p := range params {
		k := strings.TrimSpace(p.Key)
		v := strings.TrimSpace(p.Value)
		if k == "" || v == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s = %s", k, v))
	}
	return strings.Join(out, ", ")
}

func diffStorageParams(before, after []catalog.StorageParam) (toSet []catalog.StorageParam, toReset []string) {
	bMap := make(map[string]string, len(before))
	for _, p := range before {
		if k := strings.ToLower(strings.TrimSpace(p.Key)); k != "" {
			bMap[k] = strings.TrimSpace(p.Value)
		}
	}
	aMap := make(map[string]string, len(after))
	for _, p := range after {
		kRaw := strings.TrimSpace(p.Key)
		vRaw := strings.TrimSpace(p.Value)
		if kRaw == "" || vRaw == "" {
			continue
		}
		kLow := strings.ToLower(kRaw)
		aMap[kLow] = vRaw
		if oldVal, ok := bMap[kLow]; !ok || !strings.EqualFold(oldVal, vRaw) {
			toSet = append(toSet, catalog.StorageParam{Key: kRaw, Value: vRaw})
		}
	}
	for _, p := range before {
		kRaw := strings.TrimSpace(p.Key)
		if kRaw == "" {
			continue
		}
		if _, ok := aMap[strings.ToLower(kRaw)]; !ok {
			toReset = append(toReset, kRaw)
		}
	}
	return toSet, toReset
}

// validatePGPartitionPK 检查 PG/Kingbase 分区主表主键是否包含全部分区键列
func validatePGPartitionPK(pkCols []string, partExpr string) string {
	if len(pkCols) == 0 {
		return ""
	}
	expr := strings.TrimSpace(partExpr)
	if expr == "" {
		return ""
	}
	// 表达式分区键无法直接作为标准主键列，给出温和提醒
	if strings.ContainsAny(expr, "()") {
		return "PostgreSQL / 金仓分区表的主键与唯一约束必须包含所有分区键；使用表达式分区时请注意不要与主键冲突"
	}
	pkSet := make(map[string]bool, len(pkCols))
	for _, col := range pkCols {
		pkSet[strings.ToLower(strings.TrimSpace(col))] = true
	}
	var missing []string
	for _, rawKey := range strings.Split(expr, ",") {
		col := strings.Trim(strings.TrimSpace(rawKey), "\"`[]")
		if col == "" {
			continue
		}
		// 仅取首 token（兼容附带操作符类如 col varchar_pattern_ops）
		fields := strings.Fields(col)
		if len(fields) > 0 {
			col = strings.Trim(fields[0], "\"`[]")
		}
		if col != "" && !pkSet[strings.ToLower(col)] {
			missing = append(missing, col)
		}
	}
	if len(missing) > 0 {
		return fmt.Sprintf("PostgreSQL / 金仓要求分区主表的主键必须包含所有分区键列（当前主键缺少：%s）", strings.Join(missing, ", "))
	}
	return ""
}

func emitPGAlterPartitions(parentRef, parentSchema, parentName string, before, after catalog.TableSchema, opts EmitOptions) (stmts []string, warns []string) {
	bMode := ""
	if before.Partition != nil {
		bMode = strings.ToLower(strings.TrimSpace(before.Partition.Mode))
	}
	aMode := ""
	if after.Partition != nil {
		aMode = strings.ToLower(strings.TrimSpace(after.Partition.Mode))
	}

	if bMode != aMode {
		warns = append(warns, "PostgreSQL / 金仓不支持通过 ALTER TABLE 直接切换普通表与分区表形态，如需改造请新建分区主表后迁移数据")
		return nil, warns
	}
	if aMode != "parent" || before.Partition == nil || after.Partition == nil {
		return nil, nil
	}

	if !strings.EqualFold(strings.TrimSpace(before.Partition.Strategy), strings.TrimSpace(after.Partition.Strategy)) ||
		!strings.EqualFold(strings.TrimSpace(before.Partition.Expression), strings.TrimSpace(after.Partition.Expression)) {
		warns = append(warns, "PostgreSQL / 金仓不支持直接修改已有分区主表的分区策略或分区键，请新建分区主表后迁移数据")
	}

	childKey := func(c catalog.PartitionChildDef) string {
		sch := strings.TrimSpace(c.Schema)
		if sch == "" {
			sch = parentSchema
		}
		return strings.ToLower(sch + "." + strings.TrimSpace(c.Name))
	}

	beforeMap := make(map[string]catalog.PartitionChildDef, len(before.Partition.Partitions))
	for _, c := range before.Partition.Partitions {
		if strings.TrimSpace(c.Name) != "" {
			beforeMap[childKey(c)] = c
		}
	}
	afterMap := make(map[string]catalog.PartitionChildDef, len(after.Partition.Partitions))
	for _, c := range after.Partition.Partitions {
		if strings.TrimSpace(c.Name) != "" {
			afterMap[childKey(c)] = c
		}
	}

	// 1. 移除的已有子分区 → 安全执行 DETACH PARTITION（不删表数据）
	for _, oldChild := range before.Partition.Partitions {
		if strings.TrimSpace(oldChild.Name) == "" {
			continue
		}
		k := childKey(oldChild)
		if _, exists := afterMap[k]; !exists {
			cSch := strings.TrimSpace(oldChild.Schema)
			if cSch == "" {
				cSch = parentSchema
			}
			cRef := qTable(cSch, oldChild.Name, opts)
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DETACH PARTITION %s", parentRef, cRef))
			warns = append(warns, fmt.Sprintf("将从主表安全卸载子分区 %q（DETACH 后变为独立普通表，原有数据保留；如需彻底删除请手工执行 DROP TABLE）", oldChild.Name))
		}
	}

	// 2. 新增的子分区 → CREATE TABLE ... PARTITION OF ...；已有子分区改表空间 → SET TABLESPACE
	for _, newChild := range after.Partition.Partitions {
		if strings.TrimSpace(newChild.Name) == "" {
			continue
		}
		k := childKey(newChild)
		if oldChild, existed := beforeMap[k]; !existed {
			if stmt := formatPGCreatePartitionChildStmt(parentSchema, parentName, after.Unlogged, newChild, opts); stmt != "" {
				stmts = append(stmts, stmt)
			}
		} else {
			oldTS := strings.TrimSpace(oldChild.Tablespace)
			newTS := strings.TrimSpace(newChild.Tablespace)
			if !strings.EqualFold(oldTS, newTS) && newTS != "" {
				cSch := strings.TrimSpace(newChild.Schema)
				if cSch == "" {
					cSch = parentSchema
				}
				cRef := qTable(cSch, newChild.Name, opts)
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s SET TABLESPACE %s", cRef, qIdent(newTS, opts)))
			}
		}
	}
	return stmts, warns
}

func formatMySQLPartitionClause(part *catalog.TablePartitionDef, opts EmitOptions) string {
	if part == nil || !strings.EqualFold(strings.TrimSpace(part.Mode), "parent") {
		return ""
	}
	strat := strings.ToUpper(strings.TrimSpace(part.Strategy))
	expr := strings.TrimSpace(part.Expression)
	if strat == "" || expr == "" {
		return ""
	}

	header := fmt.Sprintf("PARTITION BY %s (%s)", strat, expr)
	if strings.Contains(strat, "HASH") || strings.Contains(strat, "KEY") {
		if part.PartitionNum > 0 {
			return fmt.Sprintf("%s PARTITIONS %d", header, part.PartitionNum)
		}
		return header
	}

	var defs []string
	for _, c := range part.Partitions {
		if def := formatMySQLSinglePartitionDef(strat, c, opts); def != "" {
			defs = append(defs, "  "+def)
		}
	}
	if len(defs) == 0 {
		return header
	}
	return fmt.Sprintf("%s (\n%s\n)", header, strings.Join(defs, ",\n"))
}

func formatMySQLSinglePartitionDef(strategy string, c catalog.PartitionChildDef, opts EmitOptions) string {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		return ""
	}
	strat := strings.ToUpper(strings.TrimSpace(strategy))
	var clause string
	switch {
	case strings.HasPrefix(strat, "RANGE"):
		bound := strings.TrimSpace(c.RangeTo)
		if strings.EqualFold(c.BoundKind, "default") || strings.EqualFold(bound, "MAXVALUE") {
			clause = "VALUES LESS THAN MAXVALUE"
		} else if bound != "" {
			clause = fmt.Sprintf("VALUES LESS THAN (%s)", bound)
		} else if raw := strings.TrimSpace(c.BoundExpr); raw != "" {
			if strings.HasPrefix(strings.ToUpper(raw), "VALUES") {
				clause = raw
			} else {
				clause = fmt.Sprintf("VALUES LESS THAN (%s)", raw)
			}
		}
	case strings.HasPrefix(strat, "LIST"):
		vals := strings.TrimSpace(c.ListValues)
		if vals == "" {
			vals = strings.TrimSpace(c.BoundExpr)
		}
		if vals != "" {
			if strings.HasPrefix(strings.ToUpper(vals), "VALUES") {
				clause = vals
			} else {
				clause = fmt.Sprintf("VALUES IN (%s)", vals)
			}
		}
	}
	if clause == "" {
		return ""
	}
	return fmt.Sprintf("PARTITION %s %s", qIdent(name, opts), clause)
}

func emitMySQLAlterPartitions(curRef string, before, after catalog.TableSchema, opts EmitOptions) (stmts []string, warns []string) {
	if before.Partition == nil || after.Partition == nil {
		return nil, nil
	}
	if !strings.EqualFold(before.Partition.Mode, "parent") || !strings.EqualFold(after.Partition.Mode, "parent") {
		return nil, nil
	}
	strat := strings.ToUpper(strings.TrimSpace(after.Partition.Strategy))
	if !strings.HasPrefix(strat, "RANGE") && !strings.HasPrefix(strat, "LIST") {
		return nil, nil
	}

	bSet := make(map[string]bool, len(before.Partition.Partitions))
	for _, c := range before.Partition.Partitions {
		if n := strings.TrimSpace(c.Name); n != "" {
			bSet[strings.ToLower(n)] = true
		}
	}
	aSet := make(map[string]bool, len(after.Partition.Partitions))
	for _, c := range after.Partition.Partitions {
		if n := strings.TrimSpace(c.Name); n != "" {
			aSet[strings.ToLower(n)] = true
		}
	}

	var toDrop []string
	for _, oldC := range before.Partition.Partitions {
		n := strings.TrimSpace(oldC.Name)
		if n != "" && !aSet[strings.ToLower(n)] {
			toDrop = append(toDrop, qIdent(n, opts))
			warns = append(warns, fmt.Sprintf("高危操作：MySQL DROP PARTITION 将永久删除分区 %q 内的全部数据", n))
		}
	}
	if len(toDrop) > 0 {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP PARTITION %s", curRef, strings.Join(toDrop, ", ")))
	}

	var toAdd []string
	for _, newC := range after.Partition.Partitions {
		n := strings.TrimSpace(newC.Name)
		if n != "" && !bSet[strings.ToLower(n)] {
			if def := formatMySQLSinglePartitionDef(strat, newC, opts); def != "" {
				toAdd = append(toAdd, def)
			}
		}
	}
	if len(toAdd) > 0 {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD PARTITION (\n  %s\n)", curRef, strings.Join(toAdd, ",\n  ")))
	}
	return stmts, warns
}

func formatOraclePartitionClause(part *catalog.TablePartitionDef, opts EmitOptions) string {
	if part == nil || !strings.EqualFold(strings.TrimSpace(part.Mode), "parent") {
		return ""
	}
	strat := strings.ToUpper(strings.TrimSpace(part.Strategy))
	expr := strings.TrimSpace(part.Expression)
	if strat == "" || expr == "" {
		return ""
	}
	header := fmt.Sprintf("PARTITION BY %s (%s)", strat, expr)
	if strat == "HASH" && len(part.Partitions) == 0 && part.PartitionNum > 0 {
		return fmt.Sprintf("%s PARTITIONS %d", header, part.PartitionNum)
	}
	var defs []string
	for _, c := range part.Partitions {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			continue
		}
		var item string
		switch strat {
		case "RANGE":
			bound := strings.TrimSpace(c.RangeTo)
			if strings.EqualFold(c.BoundKind, "default") || strings.EqualFold(bound, "MAXVALUE") {
				item = fmt.Sprintf("PARTITION %s VALUES LESS THAN (MAXVALUE)", qIdent(name, opts))
			} else if bound != "" {
				item = fmt.Sprintf("PARTITION %s VALUES LESS THAN (%s)", qIdent(name, opts), bound)
			}
		case "LIST":
			if strings.EqualFold(c.BoundKind, "default") {
				item = fmt.Sprintf("PARTITION %s VALUES (DEFAULT)", qIdent(name, opts))
			} else if vals := strings.TrimSpace(c.ListValues); vals != "" {
				item = fmt.Sprintf("PARTITION %s VALUES (%s)", qIdent(name, opts), vals)
			}
		case "HASH":
			item = fmt.Sprintf("PARTITION %s", qIdent(name, opts))
		}
		if item == "" {
			continue
		}
		if ts := strings.TrimSpace(c.Tablespace); ts != "" {
			item += " TABLESPACE " + qIdent(ts, opts)
		}
		defs = append(defs, "  "+item)
	}
	if len(defs) == 0 {
		return header
	}
	return fmt.Sprintf("%s (\n%s\n)", header, strings.Join(defs, ",\n"))
}
