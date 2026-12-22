package query

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
)

// ExecSummary 单条语句执行完成后的精确统计摘要（Navicat 风格摘要 + 消息双页签数据源）
type ExecSummary struct {
	QueryID       string              `json:"query_id"`
	SQL           string              `json:"sql"`
	Status        string              `json:"status" enum:"ok,error,cancelled"`
	HasResult     bool                `json:"has_result"`
	RowsFetched   int64               `json:"rows_fetched"`
	AffectedRows  int64               `json:"affected_rows"`
	QueryMs       int64               `json:"query_ms"`
	FetchMs       int64               `json:"fetch_ms"`
	TotalMs       int64               `json:"total_ms"`
	Truncated     bool                `json:"truncated,omitempty"`
	Tx            *session.TxSnapshot `json:"tx,omitempty"`
	TxChanged     bool                `json:"tx_changed,omitempty"`
	CacheInvalid  bool                `json:"cache_invalidated,omitempty"`
	ErrorMessage  string              `json:"error_message,omitempty"`
	WarningsCount int                 `json:"warnings_count,omitempty"`
}

// StreamRequest 流式查询或执行请求
type StreamRequest struct {
	QueryID   string            `json:"query_id,omitempty"`
	SessionID string            `json:"session_id"`
	SQL       string            `json:"sql"`
	Params    map[string]string `json:"params,omitempty"`
	ChunkSize int               `json:"chunk_size,omitempty"` // 默认 500
	MaxRows   int64             `json:"max_rows,omitempty"`   // 0 表示不限制（由前端或停止按钮控制）
}

// PageRequest 分页查询请求（仅限 SELECT/WITH）
type PageRequest struct {
	SessionID string            `json:"session_id"`
	SQL       string            `json:"sql"`
	Params    map[string]string `json:"params,omitempty"`
	Page      int               `json:"page"`      // 1-based，默认 1
	PageSize  int               `json:"page_size"` // 默认 200，上限 5000
}

// PageResponse 分页查询结果
type PageResponse struct {
	Columns  []driver.ColumnMeta `json:"columns" nullable:"false"`
	Rows     [][]any             `json:"rows" nullable:"false"`
	Page     int                 `json:"page"`
	PageSize int                 `json:"page_size"`
	HasMore  bool                `json:"has_more"`
	QueryMs  int64               `json:"query_ms"`
	FetchMs  int64               `json:"fetch_ms"`
}

// StreamSink 与传输层解耦的流式事件消费接口（Web WS / TUI / 测试各自实现）
type StreamSink interface {
	OnMeta(queryID string, cols []driver.ColumnMeta, queryMs int64)
	OnChunk(queryID string, rows [][]any, totalFetched int64)
	OnDone(summary ExecSummary)
	OnError(queryID string, err *core.DbError)
}

type activeQuery struct {
	sessionID string
	cancel    context.CancelFunc
}

// Runner 统一查询执行与取消管理器（独立取消表，绝不阻塞会话锁）
type Runner struct {
	sessions  *session.Manager
	completer *Completer

	mu     sync.Mutex
	active map[string]activeQuery
}

func NewRunner(sessions *session.Manager, completer *Completer) *Runner {
	return &Runner{
		sessions:  sessions,
		completer: completer,
		active:    make(map[string]activeQuery),
	}
}

// CancelQuery 按 query_id 触发驱动级真取消（与会话执行锁完全解耦）
func (r *Runner) CancelQuery(ctx context.Context, queryID string) bool {
	r.mu.Lock()
	aq, ok := r.active[queryID]
	r.mu.Unlock()
	if !ok {
		return false
	}
	// 先发驱动级真取消（MySQL KILL QUERY / PG CancelRequest / MSSQL Attention），再触发本地 ctx
	_ = r.sessions.CancelActiveQuery(ctx, aq.sessionID)
	aq.cancel()
	return true
}

// ExecuteStream 流式执行单条 SQL，按语句语义自动路由至流式游标或非查询执行，同步事务与补全缓存
func (r *Runner) ExecuteStream(ctx context.Context, req StreamRequest, sink StreamSink) ExecSummary {
	qid := req.QueryID
	if qid == "" {
		qid = "q-" + uuid.NewString()
	}
	chunkSize := req.ChunkSize
	if chunkSize <= 0 || chunkSize > 5000 {
		chunkSize = 500
	}

	startAll := time.Now()
	summary := ExecSummary{
		QueryID: qid,
		SQL:     req.SQL,
		Status:  "ok",
	}

	qctx, cancel := context.WithCancel(ctx)
	r.mu.Lock()
	r.active[qid] = activeQuery{sessionID: req.SessionID, cancel: cancel}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.active, qid)
		r.mu.Unlock()
		cancel()
	}()

	err := r.sessions.WithConn(qctx, req.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		finalSQL := SubstituteNamedParams(meta.Dialect, req.SQL, req.Params)
		stmtMeta := ClassifyStatement(meta.Dialect, finalSQL)

		// 1. 可能返回结果集的语句（SELECT/WITH/SHOW/EXPLAIN/PRAGMA/EXEC/CALL/RETURNING）
		if stmtMeta.MayReturnRows {
			qStart := time.Now()
			cur, qErr := conn.Query(qctx, finalSQL)
			summary.QueryMs = time.Since(qStart).Milliseconds()
			if qErr != nil {
				txSnap, txChanged := r.sessions.SyncTxEffectAfterSQL(req.SessionID, finalSQL, qErr)
				if txChanged {
					summary.Tx = &txSnap
					summary.TxChanged = true
				}
				return qErr
			}
			defer func() { _ = cur.Close() }()

			cols := cur.Columns()
			// 零列结果（例如纯 DML 的 EXEC 存储过程）不挂空网格，与 DEVLOG 教训对齐
			if len(cols) > 0 {
				summary.HasResult = true
				if sink != nil {
					sink.OnMeta(qid, cols, summary.QueryMs)
				}
			}

			fetchStart := time.Now()
			for {
				rows, hasMore, nextErr := cur.NextChunk(qctx, chunkSize)
				if len(rows) > 0 {
					if req.MaxRows > 0 && summary.RowsFetched+int64(len(rows)) > req.MaxRows {
						remain := int(req.MaxRows - summary.RowsFetched)
						if remain < 0 {
							remain = 0
						}
						rows = rows[:remain]
						summary.Truncated = true
						hasMore = false
					}
					if len(rows) > 0 {
						summary.RowsFetched += int64(len(rows))
						if sink != nil {
							sink.OnChunk(qid, valuesRowsToWire(rows), summary.RowsFetched)
						}
					}
				}
				if nextErr != nil {
					summary.FetchMs = time.Since(fetchStart).Milliseconds()
					return nextErr
				}
				if !hasMore {
					break
				}
			}
			summary.FetchMs = time.Since(fetchStart).Milliseconds()
			summary.WarningsCount = len(cur.Warnings())

			if txSnap, txChanged := r.sessions.SyncTxEffectAfterSQL(req.SessionID, finalSQL, nil); txChanged {
				summary.Tx = &txSnap
				summary.TxChanged = true
			}
			return nil
		}

		// 2. 非结果集语句（DML / DDL / 事务控制 / SET / USE）走文本协议，确保事务与批语义完整
		qStart := time.Now()
		res, execErr := conn.ExecPlain(qctx, finalSQL)
		summary.QueryMs = time.Since(qStart).Milliseconds()
		summary.AffectedRows = res.AffectedRows

		if txSnap, txChanged := r.sessions.SyncTxEffectAfterSQL(req.SessionID, finalSQL, execErr); txChanged {
			summary.Tx = &txSnap
			summary.TxChanged = true
		}
		if execErr == nil && (stmtMeta.TouchesRoutines || stmtMeta.IsDDL) && r.completer != nil {
			r.completer.InvalidateSession(req.SessionID)
			summary.CacheInvalid = true
		}
		return execErr
	})

	summary.TotalMs = time.Since(startAll).Milliseconds()
	if err != nil {
		dbErr := toDbError(err)
		if dbErr.Code == core.CodeCancelled {
			summary.Status = "cancelled"
		} else {
			summary.Status = "error"
		}
		summary.ErrorMessage = dbErr.Error()
		if sink != nil {
			sink.OnError(qid, dbErr)
			sink.OnDone(summary)
		}
		return summary
	}

	if sink != nil {
		sink.OnDone(summary)
	}
	return summary
}

// ExecutePage 按目标方言自动包裹分页子句执行跳页查询（多取 1 行精确判定 has_more）
func (r *Runner) ExecutePage(ctx context.Context, req PageRequest) (PageResponse, error) {
	page := req.Page
	if page <= 0 {
		page = 1
	}
	pageSize := req.PageSize
	if pageSize <= 0 {
		pageSize = 200
	}
	if pageSize > 5000 {
		pageSize = 5000
	}

	resp := PageResponse{
		Columns:  []driver.ColumnMeta{},
		Rows:     [][]any{},
		Page:     page,
		PageSize: pageSize,
	}

	err := r.sessions.WithConn(ctx, req.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		finalSQL := SubstituteNamedParams(meta.Dialect, req.SQL, req.Params)
		stmtMeta := ClassifyStatement(meta.Dialect, finalSQL)
		if !stmtMeta.Pageable {
			return core.NewError(core.CodeBadRequest, "仅纯 SELECT / WITH 查询支持分页模式（EXEC/CALL/DML 请使用流式模式）", nil)
		}

		offset := (page - 1) * pageSize
		pagedSQL, ok := dialect.SpecFor(meta.Dialect).Paginate(finalSQL, offset, pageSize+1)

		// 优先使用原生方言分页改写；对无 FROM 标量查询（如 SELECT 1, 2;）、已自带 LIMIT/TOP/OFFSET 或不支持改写的场景自动降级游标切片
		var (
			cur       driver.Cursor
			usedSlice bool
		)
		if ok {
			qStart := time.Now()
			c, qErr := conn.Query(ctx, pagedSQL)
			resp.QueryMs = time.Since(qStart).Milliseconds()
			if qErr == nil {
				cur = c
			} else if ctx.Err() != nil {
				return qErr
			} else {
				// 改写 SQL 在极端方言写法下失败（如 Oracle 外层 ROWNUM 遇到重复无名列）时，透明回退原 SQL 游标切片
				usedSlice = true
			}
		} else {
			usedSlice = true
		}

		if usedSlice {
			qStart := time.Now()
			c, qErr := conn.Query(ctx, finalSQL)
			resp.QueryMs = time.Since(qStart).Milliseconds()
			if qErr != nil {
				return qErr
			}
			cur = c
		}
		defer func() { _ = cur.Close() }()

		resp.Columns = cur.Columns()
		if resp.Columns == nil {
			resp.Columns = []driver.ColumnMeta{}
		}

		fetchStart := time.Now()
		var collected [][]core.Value
		if !usedSlice {
			for {
				chunk, hasMore, err := cur.NextChunk(ctx, pageSize+1)
				if err != nil {
					return err
				}
				collected = append(collected, chunk...)
				if len(collected) > pageSize || !hasMore {
					break
				}
			}
		} else {
			// 游标流式切片：丢弃前 offset 行，采集最多 pageSize+1 行即主动关闭游标
			skipped := 0
			batchSize := min(max(pageSize+1, 200), 1000)
			for {
				chunk, hasMore, err := cur.NextChunk(ctx, batchSize)
				if err != nil {
					return err
				}
				for _, row := range chunk {
					if skipped < offset {
						skipped++
						continue
					}
					collected = append(collected, row)
					if len(collected) > pageSize {
						break
					}
				}
				if len(collected) > pageSize || !hasMore {
					break
				}
			}
		}
		resp.FetchMs = time.Since(fetchStart).Milliseconds()

		if len(collected) > pageSize {
			resp.HasMore = true
			collected = collected[:pageSize]
		}
		resp.Rows = valuesRowsToWire(collected)
		return nil
	})
	return resp, err
}

func valuesRowsToWire(rows [][]core.Value) [][]any {
	out := make([][]any, len(rows))
	for i, row := range rows {
		wireRow := make([]any, len(row))
		for j, cell := range row {
			wireRow[j] = cell.ToWireJSON()
		}
		out[i] = wireRow
	}
	return out
}

func toDbError(err error) *core.DbError {
	if err == nil {
		return nil
	}
	var dbErr *core.DbError
	if errors.As(err, &dbErr) {
		return dbErr
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.CodeCancelled, "查询已取消", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.CodeTimeout, "查询执行超时", err)
	}
	return core.NewError(core.CodeDBServer, err.Error(), err)
}
