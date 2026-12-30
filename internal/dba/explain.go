package dba

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

// ExplainRequest SQL 执行计划分析请求
type ExplainRequest struct {
	SessionID string `json:"session_id,omitempty"` // 优先复用当前查询页签会话（保留临时表/事务上下文）
	ConnID    string `json:"conn_id,omitempty"`    // 未传 session_id 时临时建连
	Database  string `json:"database,omitempty"`
	SQL       string `json:"sql"`
	Analyze   bool   `json:"analyze,omitempty"`    // true = EXPLAIN ANALYZE 真实执行采样（自动包裹内核只读事务与回滚护栏）
	TimeoutMs int    `json:"timeout_ms,omitempty"` // 可选执行超时毫秒数（Analyze 模式下默认 3000ms，上限 30000ms）
}

// PlanNode 跨方言统一归一化后的执行计划树节点（兼用于树视图与成本/耗时火焰条）
type PlanNode struct {
	ID            string     `json:"id"`
	Operation     string     `json:"operation"`
	Relation      string     `json:"relation,omitempty"`
	IndexName     string     `json:"index_name,omitempty"`
	Cost          float64    `json:"cost"`
	CostPct       float64    `json:"cost_pct"`
	ActualTimeMs  float64    `json:"actual_time_ms"`
	TimePct       float64    `json:"time_pct"`
	EstimatedRows int64      `json:"estimated_rows"`
	ActualRows    int64      `json:"actual_rows"`
	Filter        string     `json:"filter,omitempty"`
	Extra         string     `json:"extra,omitempty"`
	RiskLevel     string     `json:"risk_level,omitempty" enum:",high,medium,low"`
	Children      []PlanNode `json:"children" nullable:"false"`
}

// PlanDiagnostic 静态反模式规则诊断项
type PlanDiagnostic struct {
	Code       string `json:"code"`
	Severity   string `json:"severity" enum:"high,medium,low"`
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	Suggestion string `json:"suggestion"`
	Relation   string `json:"relation,omitempty"`
}

// ExplainReport 执行计划综合诊断报告
type ExplainReport struct {
	Dialect     string           `json:"dialect"`
	Analyze     bool             `json:"analyze"`
	TotalCost   float64          `json:"total_cost"`
	TotalTimeMs float64          `json:"total_time_ms"`
	Root        PlanNode         `json:"root"`
	Diagnostics []PlanDiagnostic `json:"diagnostics" nullable:"false"`
	Warnings    []string         `json:"warnings,omitempty"`
	RawOutput   string           `json:"raw_output"`
	DurationMs  int64            `json:"duration_ms"`
}

// Explain 在目标会话或临时连接上执行方言专属 EXPLAIN，并归一化为树结构、火焰占比与静态反模式诊断。
// 当 Analyze=true 时，自动在非活跃事务连接上包裹数据库内核级 READ ONLY 事务并在结束时 ROLLBACK，辅以超时真取消。
func (s *Service) Explain(ctx context.Context, req ExplainRequest) (*ExplainReport, error) {
	start := time.Now()
	cleanSQL := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(req.SQL), ";"))
	if cleanSQL == "" {
		return nil, core.NewError(core.CodeBadRequest, "请提供需要分析执行计划的 SQL 语句", nil)
	}

	sid := strings.TrimSpace(req.SessionID)
	isEphemeral := false
	var cleanup func()
	if sid == "" {
		res, closeFn, err := s.openEphemeral(ctx, req.ConnID, req.Database)
		if err != nil {
			return nil, err
		}
		sid = res.SessionID
		isEphemeral = true
		cleanup = closeFn
		defer cleanup()
	}

	timeoutMs := req.TimeoutMs
	if req.Analyze && timeoutMs <= 0 {
		timeoutMs = 5000
	}
	if timeoutMs > 30000 {
		timeoutMs = 30000
	}

	execCtx := ctx
	var cancelExec context.CancelFunc
	if timeoutMs > 0 {
		execCtx, cancelExec = context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		defer cancelExec()
	}

	var report *ExplainReport
	var downgradeWarn string
	err := s.sessions.WithConn(execCtx, sid, func(conn driver.Conn, meta session.SessionSummary) error {
		// 超时驱动级真取消协程
		doneCh := make(chan struct{})
		defer close(doneCh)
		if timeoutMs > 0 {
			go func() {
				select {
				case <-doneCh:
					return
				case <-execCtx.Done():
					cCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cCancel()
					_ = conn.Cancel(cCtx)
				}
			}()
		}

		// 若请求 Analyze=true 且当前连接未处于用户显式事务中，施加数据库内核级只读事务护栏
		inUserTx := !isEphemeral && meta.Tx.State != "" && meta.Tx.State != session.TxIdle
		effAnalyze := req.Analyze
		if effAnalyze && !inUserTx {
			switch meta.Dialect.Family() {
			case core.FamilyPGLike:
				if _, bErr := conn.ExecPlain(execCtx, "BEGIN TRANSACTION READ ONLY"); bErr == nil {
					defer func() {
						rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
						defer rbCancel()
						_, _ = conn.ExecPlain(rbCtx, "ROLLBACK")
					}()
					if timeoutMs > 0 {
						_, _ = conn.ExecPlain(execCtx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeoutMs))
					}
				}
			case core.FamilyMySQLLike:
				if _, bErr := conn.ExecPlain(execCtx, "START TRANSACTION READ ONLY"); bErr == nil {
					defer func() {
						rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
						defer rbCancel()
						_, _ = conn.ExecPlain(rbCtx, "ROLLBACK")
					}()
				}
				if timeoutMs > 0 {
					_, _ = conn.ExecPlain(execCtx, fmt.Sprintf("SET SESSION max_execution_time = %d", timeoutMs))
				}
			case core.FamilySQLite:
				_, _ = conn.ExecPlain(execCtx, "PRAGMA query_only = ON")
				defer func() {
					rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer rbCancel()
					_, _ = conn.ExecPlain(rbCtx, "PRAGMA query_only = OFF")
				}()
			default:
				effAnalyze = false
				downgradeWarn = fmt.Sprintf("方言 %s 暂不支持零副作用内核只读 EXPLAIN ANALYZE，已安全降级为静态估算执行计划", meta.Dialect)
			}
		}

		var rErr error
		switch meta.Dialect.Family() {
		case core.FamilyPGLike:
			report, rErr = explainPostgres(execCtx, conn, meta.Dialect, cleanSQL, effAnalyze)
		case core.FamilyMySQLLike:
			report, rErr = explainMySQL(execCtx, conn, meta.Dialect, cleanSQL, effAnalyze)
		case core.FamilySQLite:
			report, rErr = explainSQLite(execCtx, conn, meta.Dialect, cleanSQL, effAnalyze)
		case core.FamilyTSQL:
			report, rErr = explainMSSQL(execCtx, conn, meta.Dialect, cleanSQL)
		case core.FamilyClickHouse:
			report, rErr = explainClickHouse(execCtx, conn, meta.Dialect, cleanSQL)
		case core.FamilyOracleLike:
			report, rErr = explainOracleDM(execCtx, conn, meta.Dialect, cleanSQL)
		default:
			report, rErr = explainGeneric(execCtx, conn, meta.Dialect, cleanSQL)
		}
		return rErr
	})
	if err != nil {
		return nil, err
	}
	if downgradeWarn != "" {
		report.Warnings = append(report.Warnings, downgradeWarn)
	}

	// 计算节点相对占比 + 运行跨方言静态反模式诊断规则
	computePercentages(&report.Root, report.TotalCost, report.TotalTimeMs)
	report.Diagnostics = runStaticDiagnostics(&report.Root, cleanSQL, report.Analyze)
	report.DurationMs = time.Since(start).Milliseconds()
	return report, nil
}

// ---- PostgreSQL / KingbaseES / openGauss ----

func explainPostgres(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string, analyze bool) (*ExplainReport, error) {
	prefix := "EXPLAIN (FORMAT JSON, VERBOSE) "
	if analyze {
		prefix = "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON, VERBOSE) "
	}
	rows, _, err := queryAllRows(ctx, conn, prefix+sqlText, 100)
	if err != nil {
		return nil, err
	}
	var rawBuf strings.Builder
	for _, r := range rows {
		if len(r) > 0 {
			rawBuf.WriteString(pipeline.FormatValuePlainText(r[0]))
			rawBuf.WriteByte('\n')
		}
	}
	rawJSON := strings.TrimSpace(rawBuf.String())

	var arr []map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &arr); err != nil || len(arr) == 0 {
		// 兼容部分国产 PG 定制版非标准 JSON 回退文本树
		root := PlanNode{ID: "n1", Operation: "PG Execution Plan", Extra: rawJSON, Children: []PlanNode{}}
		return &ExplainReport{Dialect: string(d), Analyze: analyze, Root: root, RawOutput: rawJSON}, nil
	}

	top := arr[0]
	planObj, _ := top["Plan"].(map[string]any)
	seq := 0
	root := parsePGPlanNode(planObj, &seq)
	totalCost := root.Cost
	totalTime := floatFromAny(top["Execution Time"])
	if totalTime <= 0 {
		totalTime = root.ActualTimeMs
	}
	return &ExplainReport{
		Dialect:     string(d),
		Analyze:     analyze,
		TotalCost:   totalCost,
		TotalTimeMs: totalTime,
		Root:        root,
		RawOutput:   rawJSON,
	}, nil
}

func parsePGPlanNode(m map[string]any, seq *int) PlanNode {
	*seq++
	node := PlanNode{
		ID:            fmt.Sprintf("pg-%d", *seq),
		Operation:     strFromAny(m["Node Type"]),
		Relation:      strFromAny(m["Relation Name"]),
		IndexName:     strFromAny(m["Index Name"]),
		Cost:          floatFromAny(m["Total Cost"]),
		ActualTimeMs:  floatFromAny(m["Actual Total Time"]),
		EstimatedRows: int64(floatFromAny(m["Plan Rows"])),
		ActualRows:    int64(floatFromAny(m["Actual Rows"])),
		Filter:        firstNonEmpty(strFromAny(m["Filter"]), strFromAny(m["Index Cond"]), strFromAny(m["Hash Cond"]), strFromAny(m["Join Filter"])),
		Children:      []PlanNode{},
	}
	if node.Operation == "" {
		node.Operation = "Plan"
	}
	var extras []string
	if alias := strFromAny(m["Alias"]); alias != "" && alias != node.Relation {
		extras = append(extras, "alias="+alias)
	}
	if sortKey, ok := m["Sort Key"].([]any); ok && len(sortKey) > 0 {
		parts := make([]string, 0, len(sortKey))
		for _, k := range sortKey {
			parts = append(parts, strFromAny(k))
		}
		extras = append(extras, "Sort Key: "+strings.Join(parts, ", "))
	}
	if sharedHit := int64(floatFromAny(m["Shared Hit Blocks"])); sharedHit > 0 {
		extras = append(extras, fmt.Sprintf("Buffers Hit=%d", sharedHit))
	}
	if sharedRead := int64(floatFromAny(m["Shared Read Blocks"])); sharedRead > 0 {
		extras = append(extras, fmt.Sprintf("Disk Read=%d", sharedRead))
	}
	node.Extra = strings.Join(extras, " · ")

	if plans, ok := m["Plans"].([]any); ok {
		for _, ch := range plans {
			if cm, ok := ch.(map[string]any); ok {
				node.Children = append(node.Children, parsePGPlanNode(cm, seq))
			}
		}
	}
	return node
}

// ---- MySQL / MariaDB / TiDB / OceanBase ----

func explainMySQL(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string, analyze bool) (*ExplainReport, error) {
	// MySQL 8.0+ ANALYZE 返回树形文本；普通 EXPLAIN 优先 FORMAT=JSON
	if analyze {
		rows, _, err := queryAllRows(ctx, conn, "EXPLAIN ANALYZE "+sqlText, 200)
		if err == nil && len(rows) > 0 {
			var lines []string
			for _, r := range rows {
				if len(r) > 0 {
					lines = append(lines, pipeline.FormatValuePlainText(r[0]))
				}
			}
			raw := strings.Join(lines, "\n")
			root := parseIndentedTextTree(raw, "MySQL Analyze")
			return &ExplainReport{
				Dialect:     string(d),
				Analyze:     true,
				TotalCost:   root.Cost,
				TotalTimeMs: root.ActualTimeMs,
				Root:        root,
				RawOutput:   raw,
			}, nil
		}
	}

	rows, cols, err := queryAllRows(ctx, conn, "EXPLAIN FORMAT=JSON "+sqlText, 100)
	if err == nil && len(rows) > 0 && len(rows[0]) > 0 {
		rawJSON := strings.TrimSpace(pipeline.FormatValuePlainText(rows[0][0]))
		var obj map[string]any
		if json.Unmarshal([]byte(rawJSON), &obj) == nil {
			seq := 0
			qb, _ := obj["query_block"].(map[string]any)
			root := parseMySQLQueryBlock(qb, &seq)
			return &ExplainReport{
				Dialect:   string(d),
				Analyze:   false,
				TotalCost: root.Cost,
				Root:      root,
				RawOutput: rawJSON,
			}, nil
		}
	}

	// 降级标准表格 EXPLAIN（兼容所有 MySQL 5.6 / TiDB / Doris 变种）
	rows, cols, err = queryAllRows(ctx, conn, "EXPLAIN "+sqlText, 200)
	if err != nil {
		return nil, err
	}
	colIdx := make(map[string]int, len(cols))
	for i, c := range cols {
		colIdx[strings.ToLower(c.Name)] = i
	}
	cell := func(row []core.Value, name string) string {
		if idx, ok := colIdx[name]; ok && idx < len(row) {
			return pipeline.FormatValuePlainText(row[idx])
		}
		return ""
	}
	root := PlanNode{ID: "my-root", Operation: "MySQL Query Plan", Children: []PlanNode{}}
	var rawLines []string
	for i, r := range rows {
		tbl := cell(r, "table")
		accType := cell(r, "type")
		key := cell(r, "key")
		extra := cell(r, "extra")
		estRows, _ := strconv.ParseInt(cell(r, "rows"), 10, 64)
		op := strings.TrimSpace(accType)
		if op == "" {
			op = "TABLE ACCESS"
		}
		root.Children = append(root.Children, PlanNode{
			ID:            fmt.Sprintf("my-%d", i+1),
			Operation:     op,
			Relation:      tbl,
			IndexName:     key,
			EstimatedRows: estRows,
			Extra:         extra,
			Children:      []PlanNode{},
		})
		rawLines = append(rawLines, fmt.Sprintf("table=%s type=%s key=%s rows=%d extra=%s", tbl, accType, key, estRows, extra))
	}
	return &ExplainReport{
		Dialect:   string(d),
		Analyze:   false,
		Root:      root,
		RawOutput: strings.Join(rawLines, "\n"),
	}, nil
}

func parseMySQLQueryBlock(qb map[string]any, seq *int) PlanNode {
	*seq++
	costInfo, _ := qb["cost_info"].(map[string]any)
	node := PlanNode{
		ID:        fmt.Sprintf("myq-%d", *seq),
		Operation: "Query Block",
		Cost:      floatFromAny(costInfo["query_cost"]),
		Children:  []PlanNode{},
	}
	if tbl, ok := qb["table"].(map[string]any); ok {
		node.Children = append(node.Children, parseMySQLTableNode(tbl, seq))
	}
	if nl, ok := qb["nested_loop"].([]any); ok {
		for _, item := range nl {
			if im, ok := item.(map[string]any); ok {
				if tbl, ok := im["table"].(map[string]any); ok {
					node.Children = append(node.Children, parseMySQLTableNode(tbl, seq))
				}
			}
		}
	}
	if ord, ok := qb["ordering_operation"].(map[string]any); ok {
		sortNode := PlanNode{
			ID:        fmt.Sprintf("mys-%d", *seq),
			Operation: "Ordering (Filesort)",
			Extra:     fmt.Sprintf("using_filesort=%v, using_temporary=%v", ord["using_filesort"], ord["using_temporary_table"]),
			Children:  []PlanNode{},
		}
		if tbl, ok := ord["table"].(map[string]any); ok {
			sortNode.Children = append(sortNode.Children, parseMySQLTableNode(tbl, seq))
		}
		if nl, ok := ord["nested_loop"].([]any); ok {
			for _, item := range nl {
				if im, ok := item.(map[string]any); ok {
					if tbl, ok := im["table"].(map[string]any); ok {
						sortNode.Children = append(sortNode.Children, parseMySQLTableNode(tbl, seq))
					}
				}
			}
		}
		node.Children = append(node.Children, sortNode)
	}
	return node
}

func parseMySQLTableNode(tbl map[string]any, seq *int) PlanNode {
	*seq++
	ci, _ := tbl["cost_info"].(map[string]any)
	cost := floatFromAny(ci["prefix_cost"])
	if cost == 0 {
		cost = floatFromAny(ci["read_cost"]) + floatFromAny(ci["eval_cost"])
	}
	acc := strFromAny(tbl["access_type"])
	if acc == "" {
		acc = "SCAN"
	}
	var extras []string
	if tbl["using_index"] == true {
		extras = append(extras, "Using index")
	}
	if tbl["using_filesort"] == true {
		extras = append(extras, "Using filesort")
	}
	if tbl["using_temporary_table"] == true {
		extras = append(extras, "Using temporary")
	}
	return PlanNode{
		ID:            fmt.Sprintf("myt-%d", *seq),
		Operation:     acc,
		Relation:      strFromAny(tbl["table_name"]),
		IndexName:     strFromAny(tbl["key"]),
		Cost:          cost,
		EstimatedRows: int64(floatFromAny(tbl["rows_examined_per_scan"])),
		Filter:        strFromAny(tbl["attached_condition"]),
		Extra:         strings.Join(extras, " · "),
		Children:      []PlanNode{},
	}
}

// ---- SQLite ----

var sqliteScanRe = regexp.MustCompile(`(?i)\b(SCAN|SEARCH)\s+(?:TABLE\s+)?([^\s(]+)(?:.*?\bUSING\s+(?:COVERING\s+)?(?:AUTOMATIC\s+)?INDEX\s+([^\s(]+))?`)

func explainSQLite(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string, analyze bool) (*ExplainReport, error) {
	rows, _, err := queryAllRows(ctx, conn, "EXPLAIN QUERY PLAN "+sqlText, 200)
	if err != nil {
		return nil, err
	}

	type eqpRow struct {
		id     int64
		parent int64
		detail string
	}
	items := make([]eqpRow, 0, len(rows))
	var rawLines []string
	for _, r := range rows {
		if len(r) < 4 {
			continue
		}
		id, _ := strconv.ParseInt(pipeline.FormatValuePlainText(r[0]), 10, 64)
		parent, _ := strconv.ParseInt(pipeline.FormatValuePlainText(r[1]), 10, 64)
		detail := pipeline.FormatValuePlainText(r[3])
		items = append(items, eqpRow{id: id, parent: parent, detail: detail})
		rawLines = append(rawLines, fmt.Sprintf("[%d <- %d] %s", id, parent, detail))
	}

	nodeMap := make(map[int64]*PlanNode, len(items))
	for _, it := range items {
		op := "STEP"
		rel := ""
		idxName := ""
		upper := strings.ToUpper(it.detail)
		switch {
		case strings.Contains(upper, "USE TEMP B-TREE"):
			op = "USE TEMP B-TREE"
		case strings.Contains(upper, "COMPOUND"):
			op = "COMPOUND"
		case strings.Contains(upper, "MATERIALIZE"):
			op = "MATERIALIZE"
		case strings.Contains(upper, "SCALAR SUBQUERY"):
			op = "SCALAR SUBQUERY"
		default:
			if m := sqliteScanRe.FindStringSubmatch(it.detail); len(m) >= 3 {
				op = strings.ToUpper(m[1])
				rel = strings.Trim(m[2], "`\"[]")
				if len(m) >= 4 {
					idxName = strings.Trim(m[3], "`\"[]")
				}
			}
		}
		nodeMap[it.id] = &PlanNode{
			ID:        fmt.Sprintf("sq-%d", it.id),
			Operation: op,
			Relation:  rel,
			IndexName: idxName,
			Cost:      1,
			Extra:     it.detail,
			Children:  []PlanNode{},
		}
	}

	// 按 id/parent 组装真正层级树
	root := PlanNode{
		ID:        "sq-root",
		Operation: "SQLite Query Plan",
		Cost:      float64(max(1, len(items))),
		Children:  []PlanNode{},
	}
	var build func(parentID int64) []PlanNode
	build = func(parentID int64) []PlanNode {
		out := []PlanNode{}
		for _, it := range items {
			if it.parent == parentID {
				n := *nodeMap[it.id]
				n.Children = build(it.id)
				out = append(out, n)
			}
		}
		return out
	}
	root.Children = build(0)

	var actualTime float64
	if analyze {
		// SQLite 无原生 EXPLAIN ANALYZE，在用户显式勾选 Analyze 且语句为只读 SELECT 时通过真实计时采样行数
		upperSQL := strings.ToUpper(strings.TrimSpace(sqlText))
		if strings.HasPrefix(upperSQL, "SELECT") || strings.HasPrefix(upperSQL, "WITH") {
			t0 := time.Now()
			if sampleRows, _, sErr := queryAllRows(ctx, conn, sqlText, 10000); sErr == nil {
				actualTime = float64(time.Since(t0).Microseconds()) / 1000.0
				root.ActualTimeMs = actualTime
				root.ActualRows = int64(len(sampleRows))
			}
		}
	}

	return &ExplainReport{
		Dialect:     string(d),
		Analyze:     analyze,
		TotalCost:   root.Cost,
		TotalTimeMs: actualTime,
		Root:        root,
		RawOutput:   strings.Join(rawLines, "\n"),
	}, nil
}

// ---- SQL Server ----

func explainMSSQL(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string) (*ExplainReport, error) {
	_, _ = conn.ExecPlain(ctx, "SET SHOWPLAN_TEXT ON")
	defer func() { _, _ = conn.ExecPlain(context.Background(), "SET SHOWPLAN_TEXT OFF") }()

	rows, _, err := queryAllRows(ctx, conn, sqlText, 200)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, r := range rows {
		if len(r) > 0 {
			lines = append(lines, pipeline.FormatValuePlainText(r[0]))
		}
	}
	raw := strings.Join(lines, "\n")
	root := parseIndentedTextTree(raw, "SQL Server Showplan")
	return &ExplainReport{
		Dialect:   string(d),
		Analyze:   false,
		Root:      root,
		RawOutput: raw,
	}, nil
}

func explainClickHouse(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string) (*ExplainReport, error) {
	rows, _, err := queryAllRows(ctx, conn, "EXPLAIN PLAN actions = 1 "+sqlText, 200)
	if err != nil {
		rows, _, err = queryAllRows(ctx, conn, "EXPLAIN "+sqlText, 200)
		if err != nil {
			return nil, err
		}
	}
	var lines []string
	for _, r := range rows {
		if len(r) > 0 {
			lines = append(lines, pipeline.FormatValuePlainText(r[0]))
		}
	}
	raw := strings.Join(lines, "\n")
	return &ExplainReport{
		Dialect:   string(d),
		Root:      parseIndentedTextTree(raw, "ClickHouse Explain Plan"),
		RawOutput: raw,
	}, nil
}

func explainOracleDM(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string) (*ExplainReport, error) {
	if d == core.DialectDM {
		rows, _, err := queryAllRows(ctx, conn, "EXPLAIN "+sqlText, 200)
		if err != nil {
			return nil, err
		}
		var lines []string
		for _, r := range rows {
			if len(r) > 0 {
				lines = append(lines, pipeline.FormatValuePlainText(r[0]))
			}
		}
		raw := strings.Join(lines, "\n")
		return &ExplainReport{
			Dialect:   string(d),
			Root:      parseIndentedTextTree(raw, "DM8 Explain Plan"),
			RawOutput: raw,
		}, nil
	}
	if _, err := conn.ExecPlain(ctx, "EXPLAIN PLAN FOR "+sqlText); err != nil {
		return nil, err
	}
	rows, _, err := queryAllRows(ctx, conn, "SELECT PLAN_TABLE_OUTPUT FROM TABLE(DBMS_XPLAN.DISPLAY())", 200)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, r := range rows {
		if len(r) > 0 {
			lines = append(lines, pipeline.FormatValuePlainText(r[0]))
		}
	}
	raw := strings.Join(lines, "\n")
	return &ExplainReport{
		Dialect:   string(d),
		Root:      parseIndentedTextTree(raw, "Oracle Execution Plan"),
		RawOutput: raw,
	}, nil
}

func explainGeneric(ctx context.Context, conn driver.Conn, d core.DialectId, sqlText string) (*ExplainReport, error) {
	rows, _, err := queryAllRows(ctx, conn, "EXPLAIN "+sqlText, 200)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, r := range rows {
		parts := make([]string, len(r))
		for i, v := range r {
			parts[i] = pipeline.FormatValuePlainText(v)
		}
		lines = append(lines, strings.Join(parts, " | "))
	}
	raw := strings.Join(lines, "\n")
	return &ExplainReport{
		Dialect:   string(d),
		Root:      parseIndentedTextTree(raw, "Execution Plan"),
		RawOutput: raw,
	}, nil
}

func parseIndentedTextTree(raw, rootOp string) PlanNode {
	root := PlanNode{ID: "txt-root", Operation: rootOp, Children: []PlanNode{}}
	for idx, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		root.Children = append(root.Children, PlanNode{
			ID:        fmt.Sprintf("txt-%d", idx+1),
			Operation: trimmed,
			Extra:     line,
			Children:  []PlanNode{},
		})
	}
	return root
}

// ---- 百分比火焰条计算与静态反模式规则诊断 ----

func computePercentages(n *PlanNode, totalCost, totalTime float64) {
	if totalCost > 0 && n.Cost > 0 {
		n.CostPct = math.Min(100, math.Round(n.Cost/totalCost*1000)/10)
	}
	if totalTime > 0 && n.ActualTimeMs > 0 {
		n.TimePct = math.Min(100, math.Round(n.ActualTimeMs/totalTime*1000)/10)
	}
	for i := range n.Children {
		computePercentages(&n.Children[i], totalCost, totalTime)
	}
}

var leadingWildcardRe = regexp.MustCompile(`(?i)\bLIKE\s+'%`)

func runStaticDiagnostics(root *PlanNode, sqlText string, analyzed bool) []PlanDiagnostic {
	diags := make([]PlanDiagnostic, 0)
	seen := make(map[string]bool)
	addDiag := func(d PlanDiagnostic) {
		key := d.Code + "|" + d.Relation
		if seen[key] {
			return
		}
		seen[key] = true
		diags = append(diags, d)
	}

	var walk func(n *PlanNode)
	walk = func(n *PlanNode) {
		opUp := strings.ToUpper(n.Operation)
		extUp := strings.ToUpper(n.Extra)

		// 规则 1：全表扫描（Seq Scan / ALL / SQLite SCAN）
		isFullScan := opUp == "SEQ SCAN" || opUp == "ALL" ||
			(opUp == "SCAN" && !strings.Contains(extUp, "USING COVERING INDEX") && !strings.Contains(extUp, "USING INDEX"))
		if isFullScan {
			n.RiskLevel = "high"
			rel := firstNonEmpty(n.Relation, "目标表")
			addDiag(PlanDiagnostic{
				Code:       "FULL_TABLE_SCAN",
				Severity:   "high",
				Title:      fmt.Sprintf("检测到全表扫描 (%s)", rel),
				Detail:     fmt.Sprintf("算子 %s 对表 %s 进行了顺序全表扫描%s。", n.Operation, rel, suffixIf("，过滤条件：", n.Filter)),
				Suggestion: fmt.Sprintf("检查 WHERE / JOIN 过滤列，为表 %s 创建高选择性 B-Tree 或联合索引，避免大表全盘 I/O。", rel),
				Relation:   n.Relation,
			})
		}

		// 规则 2：外部排序 / 临时表（Using filesort / Using temporary / USE TEMP B-TREE）
		if strings.Contains(opUp, "FILESORT") || strings.Contains(extUp, "USING FILESORT") ||
			strings.Contains(extUp, "USING TEMPORARY") || strings.Contains(opUp, "USE TEMP B-TREE") {
			if n.RiskLevel == "" {
				n.RiskLevel = "medium"
			}
			addDiag(PlanDiagnostic{
				Code:       "FILESORT_TEMP",
				Severity:   "medium",
				Title:      "检测到临时表排序 / Filesort",
				Detail:     fmt.Sprintf("算子 %s（%s）触发了额外排序或临时 B-Tree 构建。", n.Operation, firstNonEmpty(n.Extra, n.Relation)),
				Suggestion: "可将 ORDER BY / GROUP BY 列纳入联合索引最左前缀（遵循等值条件列在前、排序列在后），消除额外排序开销。",
				Relation:   n.Relation,
			})
		}

		// 规则 3：ANALYZE 估行偏差超过 10 倍
		if analyzed && n.EstimatedRows > 0 && n.ActualRows > 0 {
			ratio := float64(n.ActualRows) / float64(n.EstimatedRows)
			if ratio >= 10 || ratio <= 0.1 {
				if n.RiskLevel == "" {
					n.RiskLevel = "medium"
				}
				addDiag(PlanDiagnostic{
					Code:       "ESTIMATE_SKEW",
					Severity:   "medium",
					Title:      fmt.Sprintf("优化器估行严重失真 (%s)", firstNonEmpty(n.Relation, n.Operation)),
					Detail:     fmt.Sprintf("预估返回 %d 行，实际返回 %d 行（偏差 %.1fx），可能导致选错 Join 算法或索引。", n.EstimatedRows, n.ActualRows, math.Max(ratio, 1/ratio)),
					Suggestion: "建议执行 ANALYZE / ANALYZE TABLE 刷新表统计信息直方图。",
					Relation:   n.Relation,
				})
			}
		}

		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(root)

	// 规则 4：SQL 文本级静态反模式检测（LIKE '%...' 前导通配符）
	if leadingWildcardRe.MatchString(sqlText) {
		addDiag(PlanDiagnostic{
			Code:       "LEADING_WILDCARD",
			Severity:   "medium",
			Title:      "存在前导通配符 LIKE '%...'",
			Detail:     "以 '%' 开头的模糊匹配无法命中常规 B-Tree 索引。",
			Suggestion: "若需后缀或全文检索，建议改为前缀匹配、全文索引（PG pg_trgm GIN / MySQL FULLTEXT）或反向索引。",
		})
	}

	return diags
}

func queryAllRows(ctx context.Context, conn driver.Conn, sqlText string, maxRows int) ([][]core.Value, []driver.ColumnMeta, error) {
	cur, err := conn.Query(ctx, sqlText)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = cur.Close() }()
	cols := cur.Columns()
	out := make([][]core.Value, 0)
	for len(out) < maxRows {
		chunk, hasMore, cErr := cur.NextChunk(ctx, 200)
		if cErr != nil {
			return nil, nil, cErr
		}
		out = append(out, chunk...)
		if !hasMore {
			break
		}
	}
	return out, cols, nil
}

func strFromAny(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func floatFromAny(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	default:
		return 0
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func suffixIf(prefix, v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return prefix + v
}
