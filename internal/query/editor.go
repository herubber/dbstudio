package query

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

// EditCandidate 多表 JOIN 查询时供用户确认的候选可编辑表
type EditCandidate struct {
	Schema     string   `json:"schema,omitempty"`
	Table      string   `json:"table"`
	Alias      string   `json:"alias,omitempty"`
	PrimaryKey []string `json:"primary_key" nullable:"false"`
}

// EditPlanResult 进入结果网格编辑模式前的分析方案
type EditPlanResult struct {
	Editable       bool                `json:"editable"`
	ReadOnlyReason string              `json:"readonly_reason,omitempty"`
	MultiTable     bool                `json:"multi_table"`
	Candidates     []EditCandidate     `json:"candidates" nullable:"false"`
	Schema         string              `json:"schema,omitempty"`
	Table          string              `json:"table,omitempty"`
	PrimaryKey     []string            `json:"primary_key" nullable:"false"`
	Columns        []catalog.ColumnDef `json:"columns" nullable:"false"`
}

// EditOpKind 网格行级变更类型
type EditOpKind string

const (
	EditInsert EditOpKind = "insert"
	EditUpdate EditOpKind = "update"
	EditDelete EditOpKind = "delete"
)

// RowChange 单行编辑变更指令（支持乐观锁原值校验）
type RowChange struct {
	Op        EditOpKind     `json:"op" enum:"insert,update,delete"`
	Keys      map[string]any `json:"keys,omitempty" doc:"主键或行定位列的原始值（update/delete 必填）"`
	OldValues map[string]any `json:"old_values,omitempty" doc:"被修改列的原值（用于乐观锁防并发覆盖）"`
	NewValues map[string]any `json:"new_values,omitempty" doc:"新增行全列或修改行的新值"`
}

// EditBatchRequest 编辑预览或应用请求
type EditBatchRequest struct {
	SessionID  string         `json:"session_id"`
	Schema     string         `json:"schema,omitempty"`
	Table      string         `json:"table"`
	QuoteMode  core.QuoteMode `json:"quote_mode,omitempty"`
	Optimistic bool           `json:"optimistic,omitempty" doc:"true 时在 WHERE 条件附加被改列原值做乐观锁校验"`
	Changes    []RowChange    `json:"changes"`
}

// EditPreviewResult 生成的变更 SQL 预览列表
type EditPreviewResult struct {
	Statements []string `json:"statements" nullable:"false"`
}

// EditApplyResult 应用结果（含实际受影响行数与事务状态快照）
type EditApplyResult struct {
	AppliedCount int                 `json:"applied_count"`
	AffectedRows int64               `json:"affected_rows"`
	Statements   []string            `json:"statements" nullable:"false"`
	Tx           *session.TxSnapshot `json:"tx,omitempty"`
}

// Editor 基于真实系统目录主键与乐观锁的结果网格编辑引擎
type Editor struct {
	sessions *session.Manager
	catalog  *catalog.Service
}

func NewEditor(sessions *session.Manager, cat *catalog.Service) *Editor {
	return &Editor{sessions: sessions, catalog: cat}
}

// BeginEdit 解析当前结果集对应 SQL，判定只读原因或提取权威主键/多表候选清单
func (e *Editor) BeginEdit(ctx context.Context, sessionID, sql, schemaHint, tableHint string) (EditPlanResult, error) {
	plan := EditPlanResult{
		Candidates: []EditCandidate{},
		PrimaryKey: []string{},
		Columns:    []catalog.ColumnDef{},
	}

	var (
		dial core.DialectId
		caps core.Capabilities
	)
	if err := e.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		dial = meta.Dialect
		caps = conn.Capabilities()
		return nil
	}); err != nil {
		return plan, err
	}

	if !caps.Editable {
		plan.ReadOnlyReason = "当前数据源为只读或分析型引擎，不支持结果网格直接编辑"
		return plan, nil
	}

	// 检测聚合/DISTINCT/UNION/GROUP BY 等天然只读 SQL 特征
	if reason := detectReadOnlyQueryReason(dial, sql); reason != "" {
		plan.ReadOnlyReason = reason
		return plan, nil
	}

	refs := ExtractTableRefs(dial, sql)
	if len(refs) == 0 {
		plan.ReadOnlyReason = "无法从查询语句识别目标数据表，请检查是否为无表表达式查询"
		return plan, nil
	}

	// 多表 JOIN 且尚未确认目标表 → 采集每张候选表的权威主键，交由前端确认
	if len(refs) > 1 && strings.TrimSpace(tableHint) == "" {
		plan.MultiTable = true
		for _, ref := range refs {
			sch := ref.Schema
			if sch == "" {
				sch = schemaHint
			}
			pk := []string{}
			if ts, err := e.catalog.IntrospectTable(ctx, sessionID, sch, ref.Table); err == nil && ts != nil {
				pk = ts.PrimaryKey
			}
			plan.Candidates = append(plan.Candidates, EditCandidate{
				Schema:     sch,
				Table:      ref.Table,
				Alias:      ref.Alias,
				PrimaryKey: pk,
			})
		}
		return plan, nil
	}

	// 定位目标表（若传入 tableHint 必须在 SQL 候选表之内，防止越权篡改无关表）
	targetRef := refs[0]
	if hint := strings.TrimSpace(tableHint); hint != "" {
		matched := false
		for _, ref := range refs {
			if strings.EqualFold(ref.Table, hint) || strings.EqualFold(ref.FullName(), hint) {
				targetRef = ref
				matched = true
				break
			}
		}
		if !matched {
			return plan, core.NewError(core.CodeBadRequest, "目标表不在当前查询的 FROM/JOIN 表清单中: "+hint, nil)
		}
	}

	targetSchema := targetRef.Schema
	if targetSchema == "" {
		targetSchema = schemaHint
	}

	ts, err := e.catalog.IntrospectTable(ctx, sessionID, targetSchema, targetRef.Table)
	if err != nil {
		return plan, err
	}
	if ts.Kind != catalog.KindTable {
		plan.ReadOnlyReason = fmt.Sprintf("对象 %s 为视图/物化视图，不支持直接网格编辑", ts.Name)
		return plan, nil
	}

	plan.Editable = true
	plan.Schema = ts.Schema
	plan.Table = ts.Name
	plan.PrimaryKey = ts.PrimaryKey
	plan.Columns = ts.Columns
	return plan, nil
}

// Preview 生成目标方言的 DML 预览语句（带乐观锁原值条件），不执行
func (e *Editor) Preview(ctx context.Context, req EditBatchRequest) (EditPreviewResult, error) {
	dial, err := e.sessionDialect(ctx, req.SessionID)
	if err != nil {
		return EditPreviewResult{}, err
	}
	stmts, err := BuildEditStatements(dial, req)
	if err != nil {
		return EditPreviewResult{}, err
	}
	return EditPreviewResult{Statements: stmts}, nil
}

// Apply 执行网格变更批次并做乐观锁受影响行数校验：
// 若当前不在外部显式事务中，则自动以临时事务包裹整个批次，任一行冲突即原子回滚。
func (e *Editor) Apply(ctx context.Context, req EditBatchRequest) (EditApplyResult, error) {
	result := EditApplyResult{Statements: []string{}}
	if len(req.Changes) == 0 {
		return result, nil
	}

	err := e.sessions.WithConn(ctx, req.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		if !conn.Capabilities().Editable {
			return core.NewError(core.CodeUnsupported, "当前连接不支持网格编辑", nil)
		}
		stmts, err := BuildEditStatements(meta.Dialect, req)
		if err != nil {
			return err
		}
		result.Statements = stmts

		wrapAutoTx := meta.Tx.State == session.TxIdle && conn.Capabilities().Transactions
		if wrapAutoTx {
			if beginSQL, ok := session.TxControlSQL(meta.Dialect, "BEGIN", ""); ok {
				if _, err := conn.ExecPlain(ctx, beginSQL); err != nil {
					return err
				}
			}
		}

		rollbackIfWrapped := func() {
			if wrapAutoTx {
				_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
			}
		}

		for idx, stmt := range stmts {
			execRes, execErr := conn.ExecPlain(ctx, stmt)
			if execErr != nil {
				rollbackIfWrapped()
				return execErr
			}
			op := req.Changes[idx].Op
			if (op == EditUpdate || op == EditDelete) && execRes.AffectedRows == 0 {
				rollbackIfWrapped()
				return core.NewError(
					core.CodeConflict,
					fmt.Sprintf("第 %d 条变更触发乐观锁冲突（匹配 0 行，数据可能已被其他会话修改或删除），请刷新后重试", idx+1),
					nil,
				)
			}
			result.AppliedCount++
			result.AffectedRows += execRes.AffectedRows
		}

		if wrapAutoTx {
			if _, err := conn.ExecPlain(ctx, "COMMIT"); err != nil {
				rollbackIfWrapped()
				return err
			}
		} else {
			// 若在用户显式事务内，同步递增 pending_ops
			for _, stmt := range stmts {
				txSnap, _ := e.sessions.SyncTxEffectAfterSQL(req.SessionID, stmt, nil)
				result.Tx = &txSnap
			}
		}
		return nil
	})
	return result, err
}

// BuildEditStatements 纯函数构造目标方言 DML 语句清单（易单测、零数据库 IO）
func BuildEditStatements(dial core.DialectId, req EditBatchRequest) ([]string, error) {
	if strings.TrimSpace(req.Table) == "" {
		return nil, core.NewError(core.CodeBadRequest, "编辑目标表名不能为空", nil)
	}
	qm := req.QuoteMode
	if qm == "" {
		qm = core.QuoteAlways
	}
	qualifiedTable := dialect.QuoteQualified(req.Schema, req.Table, "", dial, qm)
	stmts := make([]string, 0, len(req.Changes))

	for i, ch := range req.Changes {
		switch ch.Op {
		case EditInsert:
			if len(ch.NewValues) == 0 {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 条新增行缺少字段值", i+1), nil)
			}
			cols := sortedKeys(ch.NewValues)
			qCols := make([]string, len(cols))
			vals := make([]string, len(cols))
			for j, col := range cols {
				qCols[j] = dialect.QuoteIdent(col, dial, qm)
				vals[j] = formatEditSQLLiteral(dial, ch.NewValues[col])
			}
			stmts = append(stmts, fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
				qualifiedTable, strings.Join(qCols, ", "), strings.Join(vals, ", ")))

		case EditUpdate:
			if len(ch.Keys) == 0 {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 条更新缺少行定位键（keys）", i+1), nil)
			}
			if len(ch.NewValues) == 0 {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 条更新缺少新值（new_values）", i+1), nil)
			}
			setCols := sortedKeys(ch.NewValues)
			setParts := make([]string, len(setCols))
			for j, col := range setCols {
				setParts[j] = fmt.Sprintf("%s = %s", dialect.QuoteIdent(col, dial, qm), formatEditSQLLiteral(dial, ch.NewValues[col]))
			}
			whereParts := buildWherePredicates(dial, qm, ch.Keys, ch.OldValues, req.Optimistic)
			stmts = append(stmts, fmt.Sprintf("UPDATE %s SET %s WHERE %s",
				qualifiedTable, strings.Join(setParts, ", "), strings.Join(whereParts, " AND ")))

		case EditDelete:
			if len(ch.Keys) == 0 {
				return nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("第 %d 条删除缺少行定位键（keys）", i+1), nil)
			}
			whereParts := buildWherePredicates(dial, qm, ch.Keys, ch.OldValues, req.Optimistic)
			stmts = append(stmts, fmt.Sprintf("DELETE FROM %s WHERE %s",
				qualifiedTable, strings.Join(whereParts, " AND ")))

		default:
			return nil, core.NewError(core.CodeBadRequest, "未知编辑操作类型: "+string(ch.Op), nil)
		}
	}
	return stmts, nil
}

func buildWherePredicates(dial core.DialectId, qm core.QuoteMode, keys, oldValues map[string]any, optimistic bool) []string {
	seen := make(map[string]bool)
	parts := make([]string, 0, len(keys)+len(oldValues))
	appendCol := func(col string, val any) {
		lower := strings.ToLower(col)
		if seen[lower] {
			return
		}
		seen[lower] = true
		qCol := dialect.QuoteIdent(col, dial, qm)
		if val == nil {
			parts = append(parts, qCol+" IS NULL")
		} else {
			parts = append(parts, fmt.Sprintf("%s = %s", qCol, formatEditSQLLiteral(dial, val)))
		}
	}
	for _, k := range sortedKeys(keys) {
		appendCol(k, keys[k])
	}
	if optimistic {
		for _, k := range sortedKeys(oldValues) {
			appendCol(k, oldValues[k])
		}
	}
	return parts
}

func formatEditSQLLiteral(dial core.DialectId, v any) string {
	if v == nil {
		return "NULL"
	}
	switch val := v.(type) {
	case bool:
		if dial.Family() == core.FamilyTSQL || dial.Family() == core.FamilyMySQLLike || dial.Family() == core.FamilySQLite {
			if val {
				return "1"
			}
			return "0"
		}
		if val {
			return "TRUE"
		}
		return "FALSE"
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(val, 10)
	case int:
		return strconv.Itoa(val)
	case string:
		return dialect.EscapeStringLiteral(val)
	case map[string]any:
		// 识别前端传回的 WireBytes {"$bytes": "<base64>"}
		if b64, ok := val["$bytes"].(string); ok {
			if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
				hexStr := hex.EncodeToString(raw)
				switch dial.Family() {
				case core.FamilyPGLike:
					return fmt.Sprintf(`'\x%s'::bytea`, hexStr)
				case core.FamilyTSQL:
					return "0x" + hexStr
				default:
					return fmt.Sprintf("X'%s'", hexStr)
				}
			}
		}
		return dialect.EscapeStringLiteral(fmt.Sprint(val))
	default:
		return dialect.EscapeStringLiteral(fmt.Sprint(val))
	}
}

func detectReadOnlyQueryReason(dial core.DialectId, sql string) string {
	toks := lexSQLTokens(sql, dial.Family() == core.FamilyMySQLLike)
	depth := 0
	for i := 0; i < len(toks); i++ {
		if toks[i].text == "(" {
			depth++
			continue
		}
		if toks[i].text == ")" {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || !toks[i].isWord {
			continue
		}
		u := strings.ToUpper(toks[i].raw())
		switch u {
		case "UNION", "INTERSECT", "EXCEPT":
			return "包含集合运算（UNION/INTERSECT/EXCEPT）的查询结果为只读"
		case "DISTINCT":
			return "包含 DISTINCT 去重的查询结果为只读"
		case "GROUP":
			if i+1 < len(toks) && strings.EqualFold(toks[i+1].raw(), "BY") {
				return "包含 GROUP BY 分组聚合的查询结果为只读"
			}
		}
	}
	return ""
}

func (e *Editor) sessionDialect(ctx context.Context, sessionID string) (core.DialectId, error) {
	var dial core.DialectId
	err := e.sessions.WithConn(ctx, sessionID, func(_ driver.Conn, meta session.SessionSummary) error {
		dial = meta.Dialect
		return nil
	})
	return dial, err
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}
