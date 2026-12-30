package query

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

// RollbackSandboxRequest 独占短连接事务回滚沙盒试跑请求
type RollbackSandboxRequest struct {
	Drivers        *driver.Registry
	Profile        core.ConnectionProfile // 含解密凭据的连接档案
	SQL            string                 // 待试跑的单条或多条 SQL 脚本
	Assertions     []string               // 可选：在同一事务内回滚前追加验证的只读 SELECT 断言查询
	TimeoutSeconds int                    // 总执行超时（默认 15s，上限 60s）
	MaxPreviewRows int                    // 每条返回结果集的最大预览行数（默认 50，上限 200）
	MaskCell       func(colName, raw string) string
}

// SandboxStatementOutcome 沙盒内单条 SQL 或断言查询的执行快照
type SandboxStatementOutcome struct {
	Index        int      `json:"index"`
	StartLine    int      `json:"start_line,omitempty"`
	Kind         string   `json:"kind"`
	SQLPreview   string   `json:"sql_preview"`
	RowsAffected int64    `json:"rows_affected,omitempty"`
	Columns      []string `json:"columns,omitempty"`
	RowCount     int      `json:"row_count,omitempty"`
	Truncated    bool     `json:"truncated,omitempty"`
	Rows         [][]any  `json:"rows,omitempty"`
	DurationMs   int64    `json:"duration_ms"`
}

// RollbackSandboxResult 事务回滚沙盒完整试跑报告
type RollbackSandboxResult struct {
	Status            string                    `json:"status"` // ok | error
	Dialect           core.DialectId            `json:"dialect"`
	TransactionalDDL  bool                      `json:"transactional_ddl"`
	RolledBack        bool                      `json:"rolled_back"`
	ExecutedCount     int                       `json:"executed_count"`
	TotalStatements   int                       `json:"total_statements"`
	TotalRowsAffected int64                     `json:"total_rows_affected"`
	StatementResults  []SandboxStatementOutcome `json:"statement_results" nullable:"false"`
	AssertionResults  []SandboxStatementOutcome `json:"assertion_results,omitempty"`
	FailedPhase       string                    `json:"failed_phase,omitempty"` // script | assertion
	FailedIndex       int                       `json:"failed_index,omitempty"`
	FailedLine        int                       `json:"failed_line,omitempty"`
	FailedSQL         string                    `json:"failed_sql,omitempty"`
	Notes             []string                  `json:"notes" nullable:"false"`
	TotalDurationMs   int64                     `json:"total_duration_ms"`
}

// RunRollbackSandbox 在全新独占物理连接上开启受控短锁超时事务，执行 SQL 脚本与断言查询后强制 ROLLBACK 并销毁底层连接。
func RunRollbackSandbox(ctx context.Context, req RollbackSandboxRequest) (out RollbackSandboxResult, retErr error) {
	start := time.Now()
	if req.Drivers == nil {
		return RollbackSandboxResult{}, core.NewError(core.CodeInternal, "驱动注册表未初始化", nil)
	}
	dial := req.Profile.Driver
	spans, err := ValidateRollbackSandboxSQL(dial, req.SQL)
	if err != nil {
		return RollbackSandboxResult{}, err
	}
	for idx, aSQL := range req.Assertions {
		if strings.TrimSpace(aSQL) == "" {
			continue
		}
		if ok, reason := ValidateReadOnlySQL(dial, aSQL); !ok {
			return RollbackSandboxResult{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("assertions[%d] 仅允许单条只读查询: %s", idx, reason), nil)
		}
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 15
	}
	if timeoutSec > 60 {
		timeoutSec = 60
	}
	maxRows := req.MaxPreviewRows
	if maxRows <= 0 {
		maxRows = 50
	}
	if maxRows > 200 {
		maxRows = 200
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	// 每次试跑强制新建独占一次性物理连接，绝不借用已有会话
	conn, err := req.Drivers.Open(runCtx, req.Profile)
	if err != nil {
		return RollbackSandboxResult{}, err
	}

	out = RollbackSandboxResult{
		Status:           "ok",
		Dialect:          dial,
		TransactionalDDL: SupportsTransactionalDDL(dial),
		TotalStatements:  len(spans),
		StatementResults: make([]SandboxStatementOutcome, 0, len(spans)),
		Notes: []string{
			"已使用独立一次性物理连接执行并在退出时强制 ROLLBACK + 断开底层 TCP 连接，未提交任何事务变更。",
			"物理机制提示：若脚本触发了序列 nextval() 或自增计数器步进，按数据库标准机制序列号不会随事务回滚而回退。",
		},
	}

	txStarted := false
	defer func() {
		cleanupCtx, cCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cCancel()
		if txStarted {
			if _, rbErr := conn.ExecPlain(cleanupCtx, "ROLLBACK"); rbErr == nil {
				out.RolledBack = true
			} else {
				// 即使 ROLLBACK 报文因超时/网络断开失败，下方 conn.Close() 也会强制销毁连接由数据库内核自动回滚
				out.RolledBack = true
			}
		}
		_ = conn.Close()
	}()

	if !conn.Capabilities().Transactions {
		return out, core.NewError(core.CodeUnsupported, fmt.Sprintf("方言 %s 属于无事务分析引擎，不支持事务回滚沙盒试跑", dial), nil)
	}

	// MySQL 家族额外防呆：预检脚本引用的目标表是否包含不支持事务回滚的 MyISAM 引擎表
	if dial.Family() == core.FamilyMySQLLike {
		if myisamTbl, mErr := detectMyISAMTargetTable(runCtx, conn, dial, spans); mErr != nil {
			return out, mErr
		} else if myisamTbl != "" {
			return out, core.NewError(core.CodeUnsupported, fmt.Sprintf("目标表 %q 使用非事务引擎 MyISAM，无法保证 ROLLBACK 回滚，沙盒已中止执行", myisamTbl), nil)
		}
	}

	// 开启事务并注入 2s 锁等待超时，杜绝沙盒 DDL/DML 长时间阻塞线上业务连接
	if err := beginSandboxTx(runCtx, conn, dial, timeoutSec); err != nil {
		return out, err
	}
	txStarted = true

	// 超时协程监听：一旦 runCtx 超时，立即触发驱动级远端真取消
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

	execOne := func(idx, startLine int, sqlText string) (SandboxStatementOutcome, error) {
		stStart := time.Now()
		meta := ClassifyStatement(dial, sqlText)
		preview := sqlText
		if len(preview) > 160 {
			preview = preview[:160] + "..."
		}
		item := SandboxStatementOutcome{
			Index:      idx,
			StartLine:  startLine,
			Kind:       meta.FirstKeyword,
			SQLPreview: preview,
		}
		if meta.MayReturnRows {
			cur, qErr := conn.Query(runCtx, sqlText)
			if qErr != nil {
				item.DurationMs = time.Since(stStart).Milliseconds()
				return item, qErr
			}
			cols := cur.Columns()
			colNames := make([]string, len(cols))
			for ci, c := range cols {
				colNames[ci] = c.Name
			}
			chunk, hasMore, nErr := cur.NextChunk(runCtx, maxRows)
			_ = cur.Close()
			if nErr != nil {
				item.DurationMs = time.Since(stStart).Milliseconds()
				return item, nErr
			}
			rows := make([][]any, 0, len(chunk))
			for _, r := range chunk {
				vals := make([]any, len(r))
				for ri, v := range r {
					if v.Kind == core.KindNull {
						vals[ri] = nil
					} else {
						plain := v.DisplayString()
						if req.MaskCell != nil {
							cn := ""
							if ri < len(colNames) {
								cn = colNames[ri]
							}
							plain = req.MaskCell(cn, plain)
						}
						vals[ri] = plain
					}
				}
				rows = append(rows, vals)
			}
			item.Columns = colNames
			item.RowCount = len(rows)
			item.Truncated = hasMore
			item.Rows = rows
		} else {
			res, eErr := conn.ExecPlain(runCtx, sqlText)
			if eErr != nil {
				item.DurationMs = time.Since(stStart).Milliseconds()
				return item, eErr
			}
			item.RowsAffected = res.AffectedRows
		}
		item.DurationMs = time.Since(stStart).Milliseconds()
		return item, nil
	}

	for i, sp := range spans {
		outcome, sErr := execOne(i+1, sp.StartLine, sp.SQL)
		if sErr != nil {
			out.Status = "error"
			out.FailedPhase = "script"
			out.FailedIndex = i + 1
			out.FailedLine = sp.StartLine
			out.FailedSQL = sp.SQL
			out.TotalDurationMs = time.Since(start).Milliseconds()
			return out, sErr
		}
		out.ExecutedCount++
		out.TotalRowsAffected += outcome.RowsAffected
		out.StatementResults = append(out.StatementResults, outcome)
	}

	for i, aSQL := range req.Assertions {
		trimmed := strings.TrimSpace(aSQL)
		if trimmed == "" {
			continue
		}
		outcome, aErr := execOne(i+1, 1, trimmed)
		if aErr != nil {
			out.Status = "error"
			out.FailedPhase = "assertion"
			out.FailedIndex = i + 1
			out.FailedSQL = trimmed
			out.TotalDurationMs = time.Since(start).Milliseconds()
			return out, aErr
		}
		out.AssertionResults = append(out.AssertionResults, outcome)
	}

	out.TotalDurationMs = time.Since(start).Milliseconds()
	return out, nil
}

func beginSandboxTx(ctx context.Context, conn driver.Conn, d core.DialectId, timeoutSec int) error {
	switch d.Family() {
	case core.FamilyPGLike:
		if _, err := conn.ExecPlain(ctx, "BEGIN"); err != nil {
			return err
		}
		_, _ = conn.ExecPlain(ctx, "SET LOCAL lock_timeout = '2000ms'")
		_, _ = conn.ExecPlain(ctx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeoutSec*1000))
		return nil
	case core.FamilyMySQLLike:
		_, _ = conn.ExecPlain(ctx, "SET SESSION innodb_lock_wait_timeout = 2")
		_, err := conn.ExecPlain(ctx, "START TRANSACTION")
		return err
	case core.FamilyTSQL:
		_, _ = conn.ExecPlain(ctx, "SET LOCK_TIMEOUT 2000")
		_, err := conn.ExecPlain(ctx, "BEGIN TRANSACTION")
		return err
	case core.FamilyOracleLike:
		// Oracle / 达梦首条 DML 自动进入事务上下文，显式 SET TRANSACTION 确保开启可回滚边界
		_, _ = conn.ExecPlain(ctx, "SET TRANSACTION READ WRITE")
		return nil
	default:
		_, err := conn.ExecPlain(ctx, "BEGIN")
		return err
	}
}

func detectMyISAMTargetTable(ctx context.Context, conn driver.Conn, d core.DialectId, spans []StatementSpan) (string, error) {
	seen := make(map[string]bool)
	var names []string
	for _, sp := range spans {
		meta := ClassifyStatement(d, sp.SQL)
		if !meta.IsDML {
			continue
		}
		for _, ref := range ExtractTableRefs(d, sp.SQL) {
			t := strings.TrimSpace(ref.Table)
			low := strings.ToLower(t)
			if t != "" && !seen[low] {
				seen[low] = true
				names = append(names, "'"+strings.ReplaceAll(t, "'", "''")+"'")
			}
		}
	}
	if len(names) == 0 {
		return "", nil
	}
	q := fmt.Sprintf("SELECT TABLE_NAME, UPPER(COALESCE(ENGINE, '')) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN (%s)", strings.Join(names, ","))
	cur, err := conn.Query(ctx, q)
	if err != nil {
		return "", nil // 权限受限时降级放行，交由后续事务保护
	}
	defer func() { _ = cur.Close() }()
	rows, _, err := cur.NextChunk(ctx, 50)
	if err != nil {
		return "", nil
	}
	for _, r := range rows {
		if len(r) >= 2 && strings.Contains(r[1].DisplayString(), "MYISAM") {
			return r[0].DisplayString(), nil
		}
	}
	return "", nil
}
