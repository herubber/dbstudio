package query

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
)

const (
	// MaxReadOnlyBatchQueries 单次批量只读巡检最多允许执行的 SQL 条数
	MaxReadOnlyBatchQueries = 12
)

// ReadOnlyBatchItem 批量只读巡检中的单条命名查询
type ReadOnlyBatchItem struct {
	Name  string `json:"name"`
	SQL   string `json:"sql"`
	Limit int    `json:"limit,omitempty"` // 单条查询最大返回行数（默认 50，上限 500）
}

// ReadOnlyBatchRequest 单只读事务批量巡检入参
type ReadOnlyBatchRequest struct {
	Dialect        core.DialectId
	Queries        []ReadOnlyBatchItem
	DefaultLimit   int
	TimeoutSeconds int
	MaskCell       func(colName, raw string) string
}

// ReadOnlyBatchItemResult 批量巡检单条查询的执行结果
type ReadOnlyBatchItemResult struct {
	Name       string   `json:"name"`
	Status     string   `json:"status"` // ok | error
	Columns    []string `json:"columns,omitempty"`
	RowCount   int      `json:"row_count"`
	Truncated  bool     `json:"truncated,omitempty"`
	Rows       [][]any  `json:"rows,omitempty"`
	DurationMs int64    `json:"duration_ms"`
	Error      string   `json:"error,omitempty"`
}

// ReadOnlyBatchResult 批量只读巡检汇总报告
type ReadOnlyBatchResult struct {
	Dialect         core.DialectId            `json:"dialect"`
	ReadOnlyTx      bool                      `json:"read_only_tx"`
	TotalQueries    int                       `json:"total_queries"`
	SucceededCount  int                       `json:"succeeded_count"`
	FailedCount     int                       `json:"failed_count"`
	TotalDurationMs int64                     `json:"total_duration_ms"`
	Masked          bool                      `json:"masked,omitempty"`
	Results         []ReadOnlyBatchItemResult `json:"results" nullable:"false"`
}

// RunReadOnlyBatch 在同一物理连接的单个数据库内核级 READ ONLY 事务内顺序执行最多 12 条只读 SQL 巡检，
// 自动对每条语句执行只读白名单预检、脱敏与 PG Savepoint 单句错误隔离（单条查询表不存在不会拖垮同批次其余查询）。
func RunReadOnlyBatch(ctx context.Context, conn driver.Conn, req ReadOnlyBatchRequest) (ReadOnlyBatchResult, error) {
	if conn == nil {
		return ReadOnlyBatchResult{}, core.NewError(core.CodeInternal, "数据库连接未初始化", nil)
	}
	if len(req.Queries) == 0 {
		return ReadOnlyBatchResult{}, core.NewError(core.CodeBadRequest, "queries 列表不能为空", nil)
	}
	if len(req.Queries) > MaxReadOnlyBatchQueries {
		return ReadOnlyBatchResult{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("单次批量只读巡检最多支持 %d 条查询，当前传入 %d 条", MaxReadOnlyBatchQueries, len(req.Queries)), nil)
	}

	dial := req.Dialect
	if !dial.IsValid() {
		dial = core.DialectPostgres
	}

	// 前置全量只读安全校验：任一条包含写操作/多语句均在开启事务前直接拒绝
	for i, q := range req.Queries {
		sqlText := strings.TrimSpace(q.SQL)
		if sqlText == "" {
			return ReadOnlyBatchResult{}, core.NewError(core.CodeBadRequest, fmt.Sprintf("queries[%d] (%s) 的 sql 不能为空", i, q.Name), nil)
		}
		if ok, reason := ValidateReadOnlySQL(dial, sqlText); !ok {
			return ReadOnlyBatchResult{}, core.NewError(core.CodeForbidden, fmt.Sprintf("queries[%d] (%s) 未通过只读校验: %s", i, q.Name, reason), nil)
		}
	}

	timeoutSec := req.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	if timeoutSec > 60 {
		timeoutSec = 60
	}
	defaultLimit := req.DefaultLimit
	if defaultLimit <= 0 {
		defaultLimit = 50
	}
	if defaultLimit > 500 {
		defaultLimit = 500
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	// 超时驱动级真取消护栏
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

	start := time.Now()
	out := ReadOnlyBatchResult{
		Dialect:      dial,
		TotalQueries: len(req.Queries),
		Masked:       req.MaskCell != nil,
		Results:      make([]ReadOnlyBatchItemResult, 0, len(req.Queries)),
	}

	// 按方言开启内核级只读事务护栏
	useSavepoint := false
	switch dial.Family() {
	case core.FamilyPGLike:
		if _, err := conn.ExecPlain(runCtx, "BEGIN TRANSACTION READ ONLY"); err == nil {
			out.ReadOnlyTx = true
			useSavepoint = true
			_, _ = conn.ExecPlain(runCtx, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", timeoutSec*1000))
			defer func() {
				rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer rbCancel()
				_, _ = conn.ExecPlain(rbCtx, "ROLLBACK")
			}()
		}
	case core.FamilyMySQLLike:
		if _, err := conn.ExecPlain(runCtx, "START TRANSACTION READ ONLY"); err == nil {
			out.ReadOnlyTx = true
			defer func() {
				rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer rbCancel()
				_, _ = conn.ExecPlain(rbCtx, "ROLLBACK")
			}()
		}
		_, _ = conn.ExecPlain(runCtx, fmt.Sprintf("SET SESSION max_execution_time = %d", timeoutSec*1000))
	case core.FamilySQLite:
		if _, err := conn.ExecPlain(runCtx, "PRAGMA query_only = ON"); err == nil {
			out.ReadOnlyTx = true
			defer func() {
				rbCtx, rbCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer rbCancel()
				_, _ = conn.ExecPlain(rbCtx, "PRAGMA query_only = OFF")
			}()
		}
	}

	for i, q := range req.Queries {
		qName := strings.TrimSpace(q.Name)
		if qName == "" {
			qName = fmt.Sprintf("query_%d", i+1)
		}
		lim := q.Limit
		if lim <= 0 {
			lim = defaultLimit
		}
		if lim > 500 {
			lim = 500
		}

		spName := fmt.Sprintf("dbs_ro_%d", i+1)
		if useSavepoint {
			_, _ = conn.ExecPlain(runCtx, "SAVEPOINT "+spName)
		}

		qStart := time.Now()
		item := ReadOnlyBatchItemResult{
			Name:   qName,
			Status: "ok",
		}
		cur, qErr := conn.Query(runCtx, strings.TrimSpace(q.SQL))
		if qErr != nil {
			if useSavepoint {
				_, _ = conn.ExecPlain(runCtx, "ROLLBACK TO SAVEPOINT "+spName)
				_, _ = conn.ExecPlain(runCtx, "RELEASE SAVEPOINT "+spName)
			}
			item.Status = "error"
			item.Error = qErr.Error()
			item.DurationMs = time.Since(qStart).Milliseconds()
			out.FailedCount++
			out.Results = append(out.Results, item)
			continue
		}

		cols := cur.Columns()
		colNames := make([]string, len(cols))
		for ci, c := range cols {
			colNames[ci] = c.Name
		}
		chunk, hasMore, nErr := cur.NextChunk(runCtx, lim)
		_ = cur.Close()
		if nErr != nil {
			if useSavepoint {
				_, _ = conn.ExecPlain(runCtx, "ROLLBACK TO SAVEPOINT "+spName)
				_, _ = conn.ExecPlain(runCtx, "RELEASE SAVEPOINT "+spName)
			}
			item.Status = "error"
			item.Error = nErr.Error()
			item.DurationMs = time.Since(qStart).Milliseconds()
			out.FailedCount++
			out.Results = append(out.Results, item)
			continue
		}

		if useSavepoint {
			_, _ = conn.ExecPlain(runCtx, "RELEASE SAVEPOINT "+spName)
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
		item.DurationMs = time.Since(qStart).Milliseconds()
		out.SucceededCount++
		out.Results = append(out.Results, item)
	}

	out.TotalDurationMs = time.Since(start).Milliseconds()
	return out, nil
}
