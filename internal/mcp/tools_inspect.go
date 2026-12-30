package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

const maxCompactDescribeTables = 50

// CompactIndexDigest 紧凑模式下的高价值索引摘要（保留条件部分索引 WHERE 与操作符类 OpClass）
type CompactIndexDigest struct {
	Name      string   `json:"name"`
	Unique    bool     `json:"unique,omitempty"`
	Columns   []string `json:"columns"`
	IndexType string   `json:"index_type,omitempty"`
	OpClass   string   `json:"op_class,omitempty"`
	Where     string   `json:"where,omitempty"`
}

// CompactTableDigest 紧凑模式下的单表高密度结构（兼顾极低 Token 消耗与 0 约束遗漏）
type CompactTableDigest struct {
	Schema        string               `json:"schema,omitempty"`
	Table         string               `json:"table"`
	Kind          catalog.TableKind    `json:"kind,omitempty"`
	Comment       string               `json:"comment,omitempty"`
	EstimatedRows *int64               `json:"estimated_rows,omitempty"`
	PrimaryKey    []string             `json:"primary_key,omitempty"`
	Columns       []string             `json:"columns"`
	Indexes       []CompactIndexDigest `json:"indexes,omitempty"`
	ForeignKeys   []string             `json:"foreign_keys,omitempty"`
	Checks        []catalog.CheckDef   `json:"checks,omitempty"`
	Partition     string               `json:"partition,omitempty"`
}

func (s *Server) handleDescribeTable(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "describe_table", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	singleTbl := argStr(args, "table")
	batchTbls := argStrSlice(args, "tables")
	mode := strings.ToLower(argStr(args, "mode"))
	sch := argStr(args, "schema")

	// 单表且未指定 compact 时：100% 保持原版完整 TableSchema + 权威 CREATE TABLE DDL 输出
	if singleTbl != "" && len(batchTbls) == 0 && mode != "compact" {
		return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
			ts, err := s.catalog.IntrospectTable(ctx, sessID, sch, singleTbl)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			ddl := ""
			if ts != nil {
				plan := schemaops.EmitCreateTable(*ts, schemaops.EmitOptions{Dialect: meta.Dialect})
				ddl = strings.Join(plan.Statements, ";\n")
			}
			return toolJSON(map[string]any{
				"dialect": meta.Dialect,
				"schema":  ts,
				"ddl":     ddl,
			})
		})
	}

	// 批量或整模式紧凑高密度自省
	return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
		allSummaries, _ := s.catalog.ListTables(ctx, sessID, sch)
		summaryByLower := make(map[string]catalog.TableSummary, len(allSummaries))
		for _, sm := range allSummaries {
			summaryByLower[strings.ToLower(sm.Name)] = sm
			if sm.Schema != "" {
				summaryByLower[strings.ToLower(sm.Schema+"."+sm.Name)] = sm
			}
		}

		var targets []string
		var remaining []string
		if singleTbl != "" {
			targets = append(targets, singleTbl)
		}
		for _, t := range batchTbls {
			if t != "" {
				targets = append(targets, t)
			}
		}
		if len(targets) == 0 {
			for _, sm := range allSummaries {
				targets = append(targets, sm.Name)
			}
		}
		if len(targets) > maxCompactDescribeTables {
			remaining = targets[maxCompactDescribeTables:]
			targets = targets[:maxCompactDescribeTables]
		}

		// 按 schema 分组启用批量目录自省加速（PG/Kingbase/MySQL 单批 5~6 次 SQL 拉齐 50 表）
		bySch := make(map[string][]string)
		var schOrder []string
		for _, rawName := range targets {
			tSch := sch
			tName := rawName
			if dot := strings.IndexByte(rawName, '.'); dot > 0 {
				tSch = rawName[:dot]
				tName = rawName[dot+1:]
			}
			if _, exists := bySch[tSch]; !exists {
				schOrder = append(schOrder, tSch)
			}
			bySch[tSch] = append(bySch[tSch], tName)
		}

		digests := make([]CompactTableDigest, 0, len(targets))
		var warnings []string
		for _, tSch := range schOrder {
			names := bySch[tSch]
			tsList, bErr := s.catalog.IntrospectTablesBatch(ctx, sessID, tSch, names)
			if bErr != nil {
				warnings = append(warnings, fmt.Sprintf("批量自省模式 %q 出错: %v", tSch, bErr))
				continue
			}
			gotSet := make(map[string]bool, len(tsList))
			for _, ts := range tsList {
				gotSet[strings.ToLower(ts.Name)] = true
				sm, hasSM := summaryByLower[strings.ToLower(ts.Schema+"."+ts.Name)]
				if !hasSM {
					sm = summaryByLower[strings.ToLower(ts.Name)]
				}
				digests = append(digests, buildCompactTableDigest(ts, sm))
			}
			for _, want := range names {
				if !gotSet[strings.ToLower(want)] {
					warnings = append(warnings, fmt.Sprintf("未找到表 %s", want))
				}
			}
		}

		resp := map[string]any{
			"dialect":     meta.Dialect,
			"mode":        "compact",
			"table_count": len(digests),
			"tables":      digests,
		}
		if len(remaining) > 0 {
			resp["truncated"] = true
			resp["remaining_count"] = len(remaining)
			resp["remaining_tables"] = remaining
		}
		if len(warnings) > 0 {
			resp["warnings"] = warnings
		}
		return toolJSON(resp)
	})
}

func buildCompactTableDigest(ts catalog.TableSchema, sm catalog.TableSummary) CompactTableDigest {
	cols := make([]string, 0, len(ts.Columns))
	for _, c := range ts.Columns {
		var parts []string
		parts = append(parts, c.Name, c.DataType)
		if c.IsPrimaryKey {
			parts = append(parts, "PK")
		}
		if !c.Nullable && !c.IsPrimaryKey {
			parts = append(parts, "NOT NULL")
		}
		if c.AutoIncrement {
			parts = append(parts, "AUTO_INC")
		}
		if c.GeneratedExpr != "" {
			mode := "VIRTUAL"
			if c.GeneratedStored {
				mode = "STORED"
			}
			parts = append(parts, fmt.Sprintf("GENERATED(%s)[%s]", c.GeneratedExpr, mode))
		} else if c.DefaultExpr != nil && strings.TrimSpace(*c.DefaultExpr) != "" {
			parts = append(parts, "DEFAULT "+strings.TrimSpace(*c.DefaultExpr))
		}
		line := strings.Join(parts, " ")
		if strings.TrimSpace(c.Comment) != "" {
			line += " -- " + strings.ReplaceAll(strings.TrimSpace(c.Comment), "\n", " ")
		}
		cols = append(cols, line)
	}

	idxs := make([]CompactIndexDigest, 0, len(ts.Indexes))
	for _, ix := range ts.Indexes {
		if ix.Primary {
			continue
		}
		idxs = append(idxs, CompactIndexDigest{
			Name:      ix.Name,
			Unique:    ix.Unique,
			Columns:   ix.Columns,
			IndexType: ix.IndexType,
			OpClass:   ix.OpClass,
			Where:     ix.Where,
		})
	}

	fks := make([]string, 0, len(ts.ForeignKeys))
	for _, fk := range ts.ForeignKeys {
		ref := fk.RefTable
		if fk.RefSchema != "" {
			ref = fk.RefSchema + "." + fk.RefTable
		}
		desc := fmt.Sprintf("%s(%s) -> %s(%s)", fk.Name, strings.Join(fk.Columns, ","), ref, strings.Join(fk.RefColumns, ","))
		if fk.OnDelete != "" && !strings.EqualFold(fk.OnDelete, "NO ACTION") {
			desc += " ON DELETE " + fk.OnDelete
		}
		if fk.OnUpdate != "" && !strings.EqualFold(fk.OnUpdate, "NO ACTION") {
			desc += " ON UPDATE " + fk.OnUpdate
		}
		fks = append(fks, desc)
	}

	cmt := ts.Comment
	if cmt == "" {
		cmt = sm.Comment
	}
	kind := ts.Kind
	if kind == "" {
		kind = sm.Kind
	}
	partStr := ""
	if ts.Partition != nil && ts.Partition.Strategy != "" {
		partStr = fmt.Sprintf("%s(%s)", ts.Partition.Strategy, ts.Partition.Expression)
		if len(ts.Partition.Partitions) > 0 {
			partStr += fmt.Sprintf(" [%d partitions]", len(ts.Partition.Partitions))
		} else if ts.Partition.PartitionNum > 0 {
			partStr += fmt.Sprintf(" [%d partitions]", ts.Partition.PartitionNum)
		}
	}

	return CompactTableDigest{
		Schema:        ts.Schema,
		Table:         ts.Name,
		Kind:          kind,
		Comment:       cmt,
		EstimatedRows: sm.EstimatedRows,
		PrimaryKey:    ts.PrimaryKey,
		Columns:       cols,
		Indexes:       idxs,
		ForeignKeys:   fks,
		Checks:        ts.Checks,
		Partition:     partStr,
	}
}

func (s *Server) handleTestSQLInRollbackTx(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "test_sql_in_rollback_tx", storage.ScopeDBWrite); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.store == nil || s.drivers == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "驱动或本地配置仓库未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	// 严格要求连接写权限（闸门 1：严禁向只读连接/生产只读硬锁暴露回滚沙盒）
	_, maskSensitive, err := s.checkConnAccess(ctx, connID, true)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	sqlText := argStr(args, "sql")
	if sqlText == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 sql", nil))
	}
	secretProf, err := s.store.GetConnectionWithSecrets(ctx, connID)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if dbOverride := argStr(args, "database"); dbOverride != "" {
		secretProf.Database = dbOverride
	}

	var maskFn func(col, val string) string
	if maskSensitive {
		maskFn = func(col, val string) string {
			return ai.SanitizeCell("masked_sample", col, val)
		}
	}

	res, runErr := query.RunRollbackSandbox(ctx, query.RollbackSandboxRequest{
		Drivers:        s.drivers,
		Profile:        secretProf,
		SQL:            sqlText,
		Assertions:     argStrSlice(args, "assertions"),
		TimeoutSeconds: argInt(args, "timeout_seconds", 15),
		MaxPreviewRows: 50,
		MaskCell:       maskFn,
	})
	if runErr != nil {
		out := toolJSON(map[string]any{
			"is_error":            true,
			"status":              "error",
			"dialect":             res.Dialect,
			"transactional_ddl":   res.TransactionalDDL,
			"rolled_back":         res.RolledBack,
			"executed_count":      res.ExecutedCount,
			"total_statements":    res.TotalStatements,
			"total_rows_affected": res.TotalRowsAffected,
			"failed_phase":        res.FailedPhase,
			"failed_index":        res.FailedIndex,
			"failed_line":         res.FailedLine,
			"failed_sql":          res.FailedSQL,
			"statement_results":   res.StatementResults,
			"assertion_results":   res.AssertionResults,
			"db_error":            s.buildStructuredError(ctx, runErr),
		})
		out.IsError = true
		return out
	}
	return toolJSON(res)
}

func argStrSlice(args map[string]any, key string) []string {
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch arr := v.(type) {
	case []string:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if t := strings.TrimSpace(item); t != "" {
				out = append(out, t)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if item == nil {
				continue
			}
			if t := strings.TrimSpace(fmt.Sprint(item)); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	return nil
}
