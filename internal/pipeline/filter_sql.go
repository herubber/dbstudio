package pipeline

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
)

// ImportRowFilter 流式导入行级条件过滤规则（在内存恒定 O(1) 阶段即时筛选）
type ImportRowFilter struct {
	SourceColumn string `json:"source_column"`
	Operator     string `json:"operator" enum:"eq,neq,contains,not_contains,gt,gte,lt,lte,is_empty,not_empty"`
	Value        string `json:"value,omitempty"`
}

// ImportOrderEdge 目标表间外键依赖边（Table 引用 RefTable，因此 RefTable 必须优先导入）
type ImportOrderEdge struct {
	Table          string `json:"table"`
	RefTable       string `json:"ref_table"`
	ConstraintName string `json:"constraint_name,omitempty"`
}

// ImportOrderPlan 多表导入前的外键拓扑顺序规划结果
type ImportOrderPlan struct {
	OrderedTables []string          `json:"ordered_tables" nullable:"false"`
	HasCycle      bool              `json:"has_cycle"`
	Edges         []ImportOrderEdge `json:"edges" nullable:"false"`
	Warnings      []string          `json:"warnings" nullable:"false"`
}

// BatchImportItem 多表/多 Sheet 批量导入中的单个映射项
type BatchImportItem struct {
	UploadID     string                `json:"upload_id"`
	Format       string                `json:"format" enum:"csv,tsv,json,ndjson,xlsx"`
	Sheet        string                `json:"sheet,omitempty"`
	Table        string                `json:"table"`
	Mappings     []ColumnMapping       `json:"mappings,omitempty"`
	StartRow     int64                 `json:"start_row,omitempty"`
	MaxRows      int64                 `json:"max_rows,omitempty"`
	FilterLogic  string                `json:"filter_logic,omitempty" enum:"and,or,"`
	Filters      []ImportRowFilter     `json:"filters,omitempty"`
	ConflictMode string                `json:"conflict_mode,omitempty" enum:"insert,skip,upsert,"`
	ConflictKeys []string              `json:"conflict_keys,omitempty"`
	Transforms   []ColumnTransformRule `json:"transforms,omitempty"`
}

// BatchImportRequest 多表/多 Sheet 批量导入请求（自动按外键依赖拓扑排序，支持冲突写入策略、列变换与后置 SQL）
type BatchImportRequest struct {
	ConnID          string                `json:"conn_id"`
	Database        string                `json:"database,omitempty"`
	Schema          string                `json:"schema,omitempty"`
	Items           []BatchImportItem     `json:"items"`
	AutoOrderFK     bool                  `json:"auto_order_fk,omitempty"`
	DisableFKChecks bool                  `json:"disable_fk_checks,omitempty"`
	ConflictMode    string                `json:"conflict_mode,omitempty" enum:"insert,skip,upsert,"`
	Transforms      []ColumnTransformRule `json:"transforms,omitempty"`
	PostSQL         string                `json:"post_sql,omitempty"`
	TruncateFirst   bool                  `json:"truncate_first,omitempty"`
	SkipErrors      bool                  `json:"skip_errors,omitempty"`
}

// BuildExportSQL 按方言将结构化部分导出参数安全拼装为可执行 SELECT 语句
func BuildExportSQL(req ExportRequest, d core.DialectId) (string, error) {
	if custom := strings.TrimSpace(req.SQL); custom != "" {
		return custom, nil
	}
	table := strings.TrimSpace(req.Table)
	if table == "" {
		return "", core.NewError(core.CodeBadRequest, "导出必须提供 table 或 sql", nil)
	}

	whereClause := strings.TrimSpace(req.WhereClause)
	if whereClause != "" {
		// 兼容用户习惯性输入前缀 WHERE
		if len(whereClause) >= 6 && strings.EqualFold(whereClause[:6], "where ") {
			whereClause = strings.TrimSpace(whereClause[6:])
		}
		if err := validateSQLFragment(whereClause, "WHERE 过滤条件"); err != nil {
			return "", err
		}
	}

	orderBy := strings.TrimSpace(req.OrderBy)
	if orderBy != "" {
		if len(orderBy) >= 9 && strings.EqualFold(orderBy[:9], "order by ") {
			orderBy = strings.TrimSpace(orderBy[9:])
		}
		if err := validateSQLFragment(orderBy, "ORDER BY 排序子句"); err != nil {
			return "", err
		}
	}

	colExpr := "*"
	if len(req.Columns) > 0 {
		quoted := make([]string, 0, len(req.Columns))
		for _, c := range req.Columns {
			c = strings.TrimSpace(c)
			if c == "" {
				continue
			}
			quoted = append(quoted, dialect.QuoteIdent(c, d, core.QuoteAuto))
		}
		if len(quoted) > 0 {
			colExpr = strings.Join(quoted, ", ")
		}
	}

	tblRef := dialect.QuoteQualified(req.Schema, table, "", d, core.QuoteAuto)
	if d.Family() == core.FamilySQLite {
		tblRef = dialect.QuoteIdent(table, d, core.QuoteAuto)
	}

	var sb strings.Builder
	if req.Limit > 0 && d.Family() == core.FamilyTSQL {
		fmt.Fprintf(&sb, "SELECT TOP %d %s FROM %s", req.Limit, colExpr, tblRef)
	} else {
		fmt.Fprintf(&sb, "SELECT %s FROM %s", colExpr, tblRef)
	}
	if whereClause != "" {
		sb.WriteString(" WHERE ")
		sb.WriteString(whereClause)
	}
	if orderBy != "" {
		sb.WriteString(" ORDER BY ")
		sb.WriteString(orderBy)
	}
	if req.Limit > 0 {
		switch d.Family() {
		case core.FamilyTSQL:
			// 已在 SELECT TOP N 中处理
		case core.FamilyOracleLike:
			fmt.Fprintf(&sb, " FETCH FIRST %d ROWS ONLY", req.Limit)
		default:
			fmt.Fprintf(&sb, " LIMIT %d", req.Limit)
		}
	}
	return sb.String(), nil
}

// validateSQLFragment 防止 WHERE / ORDER BY 子句出现多语句分号或块注释注入
func validateSQLFragment(frag, fieldName string) error {
	inSingle := false
	inDouble := false
	for i := 0; i < len(frag); i++ {
		ch := frag[i]
		if ch == '\'' && !inDouble {
			if inSingle && i+1 < len(frag) && frag[i+1] == '\'' {
				i++
				continue
			}
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble {
			continue
		}
		if ch == ';' {
			return core.NewError(core.CodeBadRequest, fieldName+"不能包含多语句分号 ';'", nil)
		}
		if ch == '-' && i+1 < len(frag) && frag[i+1] == '-' {
			return core.NewError(core.CodeBadRequest, fieldName+"不能包含行注释 '--'", nil)
		}
		if ch == '/' && i+1 < len(frag) && frag[i+1] == '*' {
			return core.NewError(core.CodeBadRequest, fieldName+"不能包含块注释 '/*'", nil)
		}
	}
	if inSingle || inDouble {
		return core.NewError(core.CodeBadRequest, fieldName+"存在未闭合的引号", nil)
	}
	return nil
}

// MatchesImportFilters 按 AND/OR 规则在流式解析阶段判定单行是否满足筛选条件
func MatchesImportFilters(rowByLower map[string]string, filters []ImportRowFilter, logic string) bool {
	if len(filters) == 0 {
		return true
	}
	isOr := strings.EqualFold(strings.TrimSpace(logic), "or")
	activeCount := 0
	for _, f := range filters {
		col := strings.ToLower(strings.TrimSpace(f.SourceColumn))
		if col == "" {
			continue
		}
		activeCount++
		matched := evalImportRowFilter(rowByLower[col], f.Operator, f.Value)
		if isOr && matched {
			return true
		}
		if !isOr && !matched {
			return false
		}
	}
	if activeCount == 0 {
		return true
	}
	return !isOr
}

func evalImportRowFilter(cellVal, op, target string) bool {
	trimmed := strings.TrimSpace(cellVal)
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "", "eq":
		return trimmed == strings.TrimSpace(target)
	case "neq":
		return trimmed != strings.TrimSpace(target)
	case "contains":
		return strings.Contains(strings.ToLower(cellVal), strings.ToLower(target))
	case "not_contains":
		return !strings.Contains(strings.ToLower(cellVal), strings.ToLower(target))
	case "is_empty":
		return trimmed == "" || strings.EqualFold(trimmed, "null")
	case "not_empty":
		return trimmed != "" && !strings.EqualFold(trimmed, "null")
	case "gt", "gte", "lt", "lte":
		cmp := compareCellValues(trimmed, strings.TrimSpace(target))
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "gt":
			return cmp > 0
		case "gte":
			return cmp >= 0
		case "lt":
			return cmp < 0
		case "lte":
			return cmp <= 0
		}
	}
	return true
}

func compareCellValues(a, b string) int {
	fa, errA := strconv.ParseFloat(a, 64)
	fb, errB := strconv.ParseFloat(b, 64)
	if errA == nil && errB == nil {
		if fa < fb {
			return -1
		}
		if fa > fb {
			return 1
		}
		return 0
	}
	return strings.Compare(a, b)
}

// PlanImportOrder 自省目标库中多张表的外键关系，返回「父表优先、子表在后」的推荐导入顺序
func (s *Service) PlanImportOrder(
	ctx context.Context,
	connID, database, schema string,
	tables []string,
) (ImportOrderPlan, error) {
	plan := ImportOrderPlan{
		OrderedTables: []string{},
		Edges:         []ImportOrderEdge{},
		Warnings:      []string{},
	}
	if strings.TrimSpace(connID) == "" || len(tables) == 0 {
		return plan, nil
	}

	sess, closeSess, err := s.openDedicatedSession(ctx, connID, database)
	if err != nil {
		return plan, err
	}
	defer closeSess()

	// 去重并保持原大小写
	seen := make(map[string]bool)
	uniqueTables := make([]string, 0, len(tables))
	for _, t := range tables {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		if !seen[low] {
			seen[low] = true
			uniqueTables = append(uniqueTables, t)
		}
	}

	schemas := make([]catalog.TableSchema, 0, len(uniqueTables))
	inBatch := make(map[string]bool, len(uniqueTables))
	for _, t := range uniqueTables {
		inBatch[strings.ToLower(t)] = true
	}

	for _, name := range uniqueTables {
		ts, iErr := s.catalog.IntrospectTable(ctx, sess.SessionID, schema, name)
		if iErr != nil || ts == nil {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("表 %q 在目标库中未找到或无法自省，将按原始顺序排在末尾", name))
			schemas = append(schemas, catalog.TableSchema{Schema: schema, Name: name})
			continue
		}
		schemas = append(schemas, *ts)
		for _, fk := range ts.ForeignKeys {
			if fk.RefTable == "" || strings.EqualFold(fk.RefTable, ts.Name) {
				continue
			}
			if inBatch[strings.ToLower(fk.RefTable)] {
				plan.Edges = append(plan.Edges, ImportOrderEdge{
					Table:          ts.Name,
					RefTable:       fk.RefTable,
					ConstraintName: fk.Name,
				})
			} else {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("表 %q 存在外键引用库中既有表 %q（未在本次批量队列中，请确保父表数据已就绪）", ts.Name, fk.RefTable))
			}
		}
	}

	ordered, hasCycle := TopoSortTables(schemas)
	plan.HasCycle = hasCycle
	for _, ts := range ordered {
		plan.OrderedTables = append(plan.OrderedTables, ts.Name)
	}
	if hasCycle {
		plan.Warnings = append(plan.Warnings, "检测到表间存在循环外键引用，建议开启「导入期间临时关闭外键约束检查」")
	}
	return plan, nil
}

// StartBatchImport 提交多表/多 Sheet 批量流式导入任务，自动按目标库外键拓扑排序（逆序清空、正序灌入）
func (s *Service) StartBatchImport(req BatchImportRequest) (job.Record, error) {
	if strings.TrimSpace(req.ConnID) == "" {
		return job.Record{}, core.NewError(core.CodeBadRequest, "批量导入必须指定目标连接", nil)
	}
	if len(req.Items) == 0 {
		return job.Record{}, core.NewError(core.CodeBadRequest, "批量导入至少需要 1 个文件/工作表项", nil)
	}
	// 预先校验全部文件存在
	resolvedPaths := make([]string, len(req.Items))
	for i, it := range req.Items {
		if strings.TrimSpace(it.Table) == "" {
			return job.Record{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 个导入项缺少目标表名", i+1), nil)
		}
		fp, err := s.resolveUploadPath(it.UploadID)
		if err != nil {
			return job.Record{}, err
		}
		resolvedPaths[i] = fp
	}

	title := fmt.Sprintf("批量导入 (%d 表)", len(req.Items))
	rec := s.jobs.SubmitWithMeta(job.KindImport, title, job.SubmitMeta{TargetConnID: req.ConnID}, func(ctx context.Context, rep *job.Reporter) error {
		rep.SetStage("连接目标库并分析外键依赖顺序")
		sess, closeSess, err := s.openDedicatedSession(ctx, req.ConnID, req.Database)
		if err != nil {
			return err
		}
		defer closeSess()

		type preparedItem struct {
			item     BatchImportItem
			filePath string
			schema   *catalog.TableSchema
		}
		prepared := make([]preparedItem, 0, len(req.Items))
		tableSchemas := make([]catalog.TableSchema, 0, len(req.Items))
		seenSchema := make(map[string]bool)

		for i, it := range req.Items {
			ts, iErr := s.catalog.IntrospectTable(ctx, sess.SessionID, req.Schema, it.Table)
			if iErr != nil {
				return core.NewError(core.CodeBadRequest, fmt.Sprintf("自省目标表 %q 失败", it.Table), iErr)
			}
			prepared = append(prepared, preparedItem{item: it, filePath: resolvedPaths[i], schema: ts})
			low := strings.ToLower(ts.Name)
			if !seenSchema[low] {
				seenSchema[low] = true
				tableSchemas = append(tableSchemas, *ts)
			}
		}

		// 外键拓扑重排：父表优先导入，子表在后
		orderRank := make(map[string]int, len(tableSchemas))
		if req.AutoOrderFK {
			orderedSchemas, hasCycle := TopoSortTables(tableSchemas)
			if hasCycle {
				rep.Warn("检测到循环外键引用；若写入受阻，建议勾选「临时关闭外键约束检查」")
			}
			names := make([]string, len(orderedSchemas))
			for idx, ts := range orderedSchemas {
				orderRank[strings.ToLower(ts.Name)] = idx
				names[idx] = ts.Name
			}
			rep.Log("已按外键依赖自动优化导入顺序：%s", strings.Join(names, " → "))
			// 稳定排序 prepared
			for i := 1; i < len(prepared); i++ {
				for j := i; j > 0 && orderRank[strings.ToLower(prepared[j].item.Table)] < orderRank[strings.ToLower(prepared[j-1].item.Table)]; j-- {
					prepared[j], prepared[j-1] = prepared[j-1], prepared[j]
				}
			}
		}

		rep.SetTables(0, len(prepared))
		var totalWritten int64

		return s.sessions.WithConn(ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			if req.DisableFKChecks {
				restoreFK := toggleSessionFKChecks(ctx, conn, sess.Dialect, true, rep)
				defer restoreFK()
			}

			// 若勾选清空目标表，按子表 → 父表（逆序）清空，避免外键阻止清空父表
			if req.TruncateFirst {
				rep.SetStage("按外键逆序清空目标表")
				cleared := make(map[string]bool)
				for i := len(prepared) - 1; i >= 0; i-- {
					tbl := prepared[i].item.Table
					low := strings.ToLower(tbl)
					if cleared[low] {
						continue
					}
					cleared[low] = true
					for _, st := range schemaops.EmitTruncateTable(req.Schema, tbl, schemaops.EmitOptions{Dialect: sess.Dialect}) {
						if _, tErr := conn.ExecPlain(ctx, st); tErr != nil {
							if req.SkipErrors {
								rep.Warn(fmt.Sprintf("清空表 %s 失败（已跳过）：%v", tbl, tErr))
							} else {
								return tErr
							}
						}
					}
				}
			}

			for idx, p := range prepared {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				rep.SetStage(fmt.Sprintf("导入表 (%d/%d): %s", idx+1, len(prepared), p.item.Table))

				mappings := p.item.Mappings
				if len(mappings) == 0 {
					// 若未显式传映射，自动按同名列智能匹配
					srcCols, _, _, _, _, sErr := readImportSample(p.filePath, p.item.Format, p.item.Sheet, 1)
					if sErr != nil {
						return sErr
					}
					mappings = buildAutoMappings(srcCols, p.schema.Columns)
				}

				effConflict := p.item.ConflictMode
				if strings.TrimSpace(effConflict) == "" {
					effConflict = req.ConflictMode
				}
				mergedTransforms := make([]ColumnTransformRule, 0, len(req.Transforms)+len(p.item.Transforms))
				mergedTransforms = append(mergedTransforms, req.Transforms...)
				mergedTransforms = append(mergedTransforms, p.item.Transforms...)

				singleReq := ImportRequest{
					UploadID:     p.item.UploadID,
					Format:       p.item.Format,
					Sheet:        p.item.Sheet,
					ConnID:       req.ConnID,
					Database:     req.Database,
					Schema:       req.Schema,
					Table:        p.item.Table,
					Mappings:     mappings,
					StartRow:     p.item.StartRow,
					MaxRows:      p.item.MaxRows,
					FilterLogic:  p.item.FilterLogic,
					Filters:      p.item.Filters,
					ConflictMode: effConflict,
					ConflictKeys: p.item.ConflictKeys,
					Transforms:   mergedTransforms,
					SkipErrors:   req.SkipErrors,
				}
				stats, impErr := executeSingleTableImport(ctx, conn, sess.Dialect, p.filePath, p.schema, singleReq, rep, &totalWritten)
				if impErr != nil {
					return impErr
				}
				rep.SetTables(idx+1, len(prepared))
				rep.Log("表 %s 导入完成：读取 %d 行，筛选跳过 %d 行，写入 %d 行（失败跳过 %d 行）",
					p.item.Table, stats.ReadRows, stats.FilteredRows, stats.WrittenRows, stats.FailedRows)
			}
			rep.SetRows(totalWritten, totalWritten)
			if strings.TrimSpace(req.PostSQL) != "" {
				rep.SetStage("执行后置 SQL 钩子")
				if _, pErr := ExecPostSQLHooks(ctx, conn, req.PostSQL, req.SkipErrors, rep); pErr != nil {
					return pErr
				}
			}
			return nil
		})
	})
	return rec, nil
}

// toggleSessionFKChecks 按方言临时关闭当前会话外键约束检查，返回恢复函数
func toggleSessionFKChecks(ctx context.Context, conn driver.Conn, d core.DialectId, disable bool, rep *job.Reporter) func() {
	if !disable {
		return func() {}
	}
	logInfo := func(format string, args ...any) {
		if rep != nil {
			rep.Log(format, args...)
		}
	}
	logWarn := func(msg string) {
		if rep != nil {
			rep.Warn(msg)
		}
	}
	switch d.Family() {
	case core.FamilyMySQLLike:
		if _, err := conn.ExecPlain(ctx, "SET FOREIGN_KEY_CHECKS = 0"); err == nil {
			logInfo("已在当前会话临时关闭外键检查 (SET FOREIGN_KEY_CHECKS = 0)")
			return func() {
				_, _ = conn.ExecPlain(context.Background(), "SET FOREIGN_KEY_CHECKS = 1")
			}
		} else {
			logWarn(fmt.Sprintf("临时关闭 MySQL 外键检查失败：%v", err))
		}
	case core.FamilySQLite:
		if _, err := conn.ExecPlain(ctx, "PRAGMA foreign_keys = OFF"); err == nil {
			logInfo("已在当前会话临时关闭外键检查 (PRAGMA foreign_keys = OFF)")
			return func() {
				_, _ = conn.ExecPlain(context.Background(), "PRAGMA foreign_keys = ON")
			}
		} else {
			logWarn(fmt.Sprintf("临时关闭 SQLite 外键检查失败：%v", err))
		}
	case core.FamilyPGLike:
		if _, err := conn.ExecPlain(ctx, "SET session_replication_role = 'replica'"); err == nil {
			logInfo("已在当前会话临时关闭外键触发器检查 (session_replication_role = replica)")
			return func() {
				_, _ = conn.ExecPlain(context.Background(), "SET session_replication_role = 'origin'")
			}
		} else {
			// 无 superuser 权限时尝试延迟可推迟约束检查，仍安全降级为拓扑+多轮收敛
			_, _ = conn.ExecPlain(ctx, "SET CONSTRAINTS ALL DEFERRED")
			logWarn(fmt.Sprintf("当前 PG/Kingbase 账号无权限切换 session_replication_role，已回退为外键拓扑顺序+多轮收敛写入：%v", err))
		}
	default:
		logWarn("当前数据库方言不支持会话级临时关闭外键检查，将严格依赖外键拓扑顺序+多轮收敛写入")
	}
	return func() {}
}
