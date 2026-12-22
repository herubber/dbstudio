package compare

import (
	"context"
	"fmt"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

const (
	// dmlCommitBatchSize 单个数据库事务提交批次大小（兼顾吞吐、锁持有时长、中断响应与精确进度上报）
	dmlCommitBatchSize = 200
	// dmlMultiInsertMaxRows 单条 Multi-Row INSERT 合并行数上限
	dmlMultiInsertMaxRows = 100
	// dmlMultiDeleteMaxKeys 单条 DELETE ... WHERE pk IN (...) 合并主键上限
	dmlMultiDeleteMaxKeys = 100
	// dmlMultiSQLMaxBytes 单条合并 SQL 估算最大字节数（256KB，防止大字段/宽表撑爆数据库 max_allowed_packet）
	dmlMultiSQLMaxBytes = 256 * 1024
)

// dmlExecItem 一条待执行的标准化逻辑 DML 项（可无缝合并为批量 SQL 提速，报错时自动降级单行 SAVEPOINT 精确定位）
type dmlExecItem struct {
	tableIdx    int
	schema      string
	table       string
	kind        string // insert | update | delete
	columns     []string
	pkCols      []string
	singleSQL   string
	insertRow   []core.Value // 仅 insert：用于同表连续 Multi-Row 批插合并
	singlePKVal *core.Value  // 仅单列非 NULL 主键 delete：用于同表连续 DELETE IN (...) 合并
	patchRec    *PatchRecord // 可选：本条真实 COMMIT 成功后写入 .dbpatch 的紧凑变更记录
	undoSQL     string       // 可选：小批量预览/兼容旧接口的逆向 SQL
}

// dialectSupportsMultiRowInsert 判断目标方言是否原生支持 INSERT INTO t (...) VALUES (...), (...) 语法
func dialectSupportsMultiRowInsert(d core.DialectId) bool {
	switch d.Family() {
	case core.FamilyPGLike, core.FamilyMySQLLike, core.FamilySQLite, core.FamilyTSQL:
		return true
	default:
		// Oracle 11g/19c 及部分老版本国产 Oracle 兼容库不支持多元组 VALUES (...), (...)，保守走单行更安全
		return false
	}
}

// buildMultiRowInsertSQL 将同表连续多行合并为单条 Multi-Row INSERT 语句
func buildMultiRowInsertSQL(d core.DialectId, schema, table string, cols []string, rows [][]core.Value) string {
	tblRef := quoteTableForDialect(schema, table, d)
	qCols := make([]string, len(cols))
	for i, c := range cols {
		qCols[i] = dialect.QuoteIdent(c, d, core.QuoteAlways)
	}
	var b strings.Builder
	b.Grow(len(rows)*80 + 128)
	fmt.Fprintf(&b, "INSERT INTO %s (%s) VALUES ", tblRef, strings.Join(qCols, ", "))
	for rIdx, row := range rows {
		if rIdx > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for cIdx, v := range row {
			if cIdx > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pipeline.FormatValueSQLLiteral(v, d))
		}
		b.WriteByte(')')
	}
	return b.String()
}

// buildBatchDeleteInSQL 将同表单列非 NULL 主键的连续删除合并为 DELETE FROM t WHERE pk IN (...)
func buildBatchDeleteInSQL(d core.DialectId, schema, table, pkCol string, pkVals []core.Value) string {
	tblRef := quoteTableForDialect(schema, table, d)
	qPK := dialect.QuoteIdent(pkCol, d, core.QuoteAlways)
	var b strings.Builder
	b.Grow(len(pkVals)*24 + 64)
	fmt.Fprintf(&b, "DELETE FROM %s WHERE %s IN (", tblRef, qPK)
	for i, v := range pkVals {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(pipeline.FormatValueSQLLiteral(v, d))
	}
	b.WriteByte(')')
	return b.String()
}

// dmlExecGroup 事务内的一次物理执行单元（1 条批量合并 SQL，或 1 条独立单行 SQL）
type dmlExecGroup struct {
	sql   string
	items []dmlExecItem
}

// groupDMLItemsForBatch 将同事务批次内的连续可合并项压缩为少量高吞吐批量 SQL，同时严格维持逻辑顺序
func groupDMLItemsForBatch(dial core.DialectId, items []dmlExecItem) []dmlExecGroup {
	if len(items) == 0 {
		return nil
	}
	canMultiInsert := dialectSupportsMultiRowInsert(dial)
	groups := make([]dmlExecGroup, 0, len(items))

	i := 0
	for i < len(items) {
		it := items[i]

		// 1) 同表连续 INSERT 合并为 Multi-Row INSERT（受行数上限 + 256KB 估算字节双阈值约束）
		if canMultiInsert && it.kind == "insert" && len(it.insertRow) > 0 && len(it.columns) == len(it.insertRow) {
			j := i + 1
			estBytes := len(it.singleSQL)
			if estBytes == 0 {
				estBytes = estimateRowSQLBytes(it.insertRow)
			}
			for j < len(items) && (j-i) < dmlMultiInsertMaxRows {
				nxt := items[j]
				if nxt.kind != "insert" ||
					nxt.tableIdx != it.tableIdx ||
					nxt.table != it.table ||
					nxt.schema != it.schema ||
					len(nxt.insertRow) != len(it.columns) {
					break
				}
				nxtBytes := len(nxt.singleSQL)
				if nxtBytes == 0 {
					nxtBytes = estimateRowSQLBytes(nxt.insertRow)
				}
				if estBytes+nxtBytes > dmlMultiSQLMaxBytes {
					break
				}
				estBytes += nxtBytes
				j++
			}
			if j-i > 1 {
				rows := make([][]core.Value, j-i)
				for k := i; k < j; k++ {
					rows[k-i] = items[k].insertRow
				}
				groups = append(groups, dmlExecGroup{
					sql:   buildMultiRowInsertSQL(dial, it.schema, it.table, it.columns, rows),
					items: items[i:j],
				})
				i = j
				continue
			}
		}

		// 2) 同表连续单列非 NULL 主键 DELETE 合并为 DELETE FROM t WHERE pk IN (...)
		if it.kind == "delete" && len(it.pkCols) == 1 && it.singlePKVal != nil && it.singlePKVal.Kind != core.KindNull {
			j := i + 1
			estBytes := len(it.singleSQL) + 16
			for j < len(items) && (j-i) < dmlMultiDeleteMaxKeys {
				nxt := items[j]
				if nxt.kind != "delete" ||
					nxt.tableIdx != it.tableIdx ||
					nxt.table != it.table ||
					nxt.schema != it.schema ||
					len(nxt.pkCols) != 1 ||
					nxt.pkCols[0] != it.pkCols[0] ||
					nxt.singlePKVal == nil ||
					nxt.singlePKVal.Kind == core.KindNull {
					break
				}
				nxtBytes := 24
				if nxt.singlePKVal.Kind == core.KindText {
					nxtBytes = len(nxt.singlePKVal.Str) + 8
				}
				if estBytes+nxtBytes > dmlMultiSQLMaxBytes {
					break
				}
				estBytes += nxtBytes
				j++
			}
			if j-i > 1 {
				pks := make([]core.Value, j-i)
				for k := i; k < j; k++ {
					pks[k-i] = *items[k].singlePKVal
				}
				groups = append(groups, dmlExecGroup{
					sql:   buildBatchDeleteInSQL(dial, it.schema, it.table, it.pkCols[0], pks),
					items: items[i:j],
				})
				i = j
				continue
			}
		}

		// 3) 其余语句（UPDATE / 复合主键 DELETE / Oracle 单行 INSERT）保持单条，按批内事务统一提交
		sqlText := it.singleSQL
		if sqlText == "" && it.kind == "insert" && len(it.insertRow) > 0 {
			sqlText = buildInsertDML(dial, it.schema, it.table, it.columns, it.insertRow)
		}
		groups = append(groups, dmlExecGroup{
			sql:   sqlText,
			items: items[i : i+1],
		})
		i++
	}
	return groups
}

func estimateRowSQLBytes(row []core.Value) int {
	total := 32
	for _, v := range row {
		switch v.Kind {
		case core.KindText, core.KindDecimal:
			total += len(v.Str) + 6
		case core.KindBytes:
			total += len(v.Bytes)*2 + 12
		case core.KindTemporal:
			total += len(v.Temporal.Raw) + 6
		default:
			total += 16
		}
	}
	return total
}

type dmlFailRecord struct {
	item dmlExecItem
	err  error
}

// execWriteItemsChunked 高性能批量分事务执行器：
// - 每 200 条一个事务提交点（兼顾高吞吐与可中断实时进度）
// - 事务内自动对同表 INSERT 合并 Multi-Row INSERT、对单列主键 DELETE 合并 DELETE IN (...)
// - 任何批量语句报错时，自动无缝降级为组内逐条 SAVEPOINT 执行，精准识别外键延迟重试行或跳过单条失败行
// - 严格仅在事务 COMMIT 成功后触发 onCommitted，确保 .dbpatch 变更包与真实落库状态 100% 一致
func (s *Service) execWriteItemsChunked(
	ctx context.Context,
	sessionID string,
	dial core.DialectId,
	items []dmlExecItem,
	skipErrors bool,
	deferOnFK bool,
	rep *job.Reporter,
	onCommitted func(committed []dmlExecItem) error,
	onFailed func(item dmlExecItem, err error),
) (retryable []dmlExecItem, err error) {
	for offset := 0; offset < len(items); offset += dmlCommitBatchSize {
		if ctx.Err() != nil {
			return retryable, ctx.Err()
		}
		end := offset + dmlCommitBatchSize
		if end > len(items) {
			end = len(items)
		}
		chunk := items[offset:end]
		groups := groupDMLItemsForBatch(dial, chunk)

		batchApplied := make([]dmlExecItem, 0, len(chunk))
		batchRetry := make([]dmlExecItem, 0)
		var batchFailed []dmlFailRecord

		chunkErr := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			beginSQL := "BEGIN"
			if dial.Family() == core.FamilyTSQL {
				beginSQL = "BEGIN TRANSACTION"
			}
			inTx := false
			if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
				inTx = true
			}
			// PG / Kingbase 只要在事务内做多行批量或容错/外键延迟，一律启用 SAVEPOINT，确保单条报错或批量降级时绝不破坏已成功的语句
			useSavepoint := inTx && dial.Family() == core.FamilyPGLike

			execSingleItem := func(it dmlExecItem) error {
				sqlText := it.singleSQL
				if sqlText == "" && it.kind == "insert" && len(it.insertRow) > 0 {
					sqlText = buildInsertDML(dial, it.schema, it.table, it.columns, it.insertRow)
				}
				if useSavepoint {
					if _, spErr := conn.ExecPlain(ctx, "SAVEPOINT dbstudio_dml"); spErr != nil {
						useSavepoint = false
					}
				}
				if _, e := conn.ExecPlain(ctx, sqlText); e != nil {
					if useSavepoint {
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK TO SAVEPOINT dbstudio_dml")
						_, _ = conn.ExecPlain(context.Background(), "RELEASE SAVEPOINT dbstudio_dml")
					} else if dial.Family() == core.FamilyPGLike && inTx && (skipErrors || deferOnFK) {
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
						batchApplied = batchApplied[:0]
						if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
							inTx = true
						} else {
							inTx = false
						}
					}
					if deferOnFK {
						batchRetry = append(batchRetry, it)
						return nil
					}
					if !skipErrors {
						if inTx {
							_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
						}
						return e
					}
					batchFailed = append(batchFailed, dmlFailRecord{item: it, err: e})
					if rep != nil {
						rep.Warn(fmt.Sprintf("跳过失败 DML (%s): %v", it.table, e))
					}
					return nil
				}
				if useSavepoint {
					_, _ = conn.ExecPlain(ctx, "RELEASE SAVEPOINT dbstudio_dml")
				}
				batchApplied = append(batchApplied, it)
				return nil
			}

			for gIdx, grp := range groups {
				if gIdx%8 == 0 && ctx.Err() != nil {
					if inTx {
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
					}
					return ctx.Err()
				}

				// 单条分组直接走单条执行路径
				if len(grp.items) == 1 {
					if err := execSingleItem(grp.items[0]); err != nil {
						return err
					}
					continue
				}

				// 批量合并分组：先用 SAVEPOINT 尝试一次性高频执行；若失败，无缝回滚本合并句并降级为组内逐条精准执行
				if useSavepoint {
					if _, spErr := conn.ExecPlain(ctx, "SAVEPOINT dbstudio_grp"); spErr != nil {
						useSavepoint = false
					}
				}
				if _, e := conn.ExecPlain(ctx, grp.sql); e == nil {
					if useSavepoint {
						_, _ = conn.ExecPlain(ctx, "RELEASE SAVEPOINT dbstudio_grp")
					}
					batchApplied = append(batchApplied, grp.items...)
					continue
				} else {
					if useSavepoint {
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK TO SAVEPOINT dbstudio_grp")
						_, _ = conn.ExecPlain(context.Background(), "RELEASE SAVEPOINT dbstudio_grp")
					} else if dial.Family() == core.FamilyPGLike && inTx {
						// 极端情况下不支持 SAVEPOINT 时回滚并重开事务，清空本批未提交列表
						_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
						batchApplied = batchApplied[:0]
						if _, bErr := conn.ExecPlain(ctx, beginSQL); bErr == nil {
							inTx = true
						} else {
							inTx = false
						}
					}
					// 若不允许跳过且不需要外键延迟收敛，直接降级逐条以精准定位是哪一条触发报错，并把其之前正常条也纳入或严格回滚
					// 注意：严格模式下(!skipErrors && !deferOnFK)整批都会回滚，降级逐条可以拿到最精确的单行报错表名和原因
					for _, single := range grp.items {
						if sErr := execSingleItem(single); sErr != nil {
							return sErr
						}
					}
				}
			}

			if inTx {
				if _, cErr := conn.ExecPlain(ctx, "COMMIT"); cErr != nil {
					return cErr
				}
			}
			return nil
		})

		if chunkErr != nil {
			return retryable, chunkErr
		}
		// 事务已真实 COMMIT，落盘变更包并更新计数/进度
		if len(batchApplied) > 0 && onCommitted != nil {
			if cErr := onCommitted(batchApplied); cErr != nil {
				return retryable, cErr
			}
		}
		for _, f := range batchFailed {
			if onFailed != nil {
				onFailed(f.item, f.err)
			}
		}
		retryable = append(retryable, batchRetry...)
	}
	return retryable, nil
}

// convergeDeferredWriteItems 对自引用外键或跨表循环外键暂存项执行最多 5 轮多轮收敛重试
func (s *Service) convergeDeferredWriteItems(
	ctx context.Context,
	sessionID string,
	dial core.DialectId,
	pending []dmlExecItem,
	skipErrors bool,
	rep *job.Reporter,
	onCommitted func(committed []dmlExecItem) error,
	onFailed func(item dmlExecItem, err error),
	label string,
) error {
	for round := 1; round <= 5 && len(pending) > 0; round++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rep != nil {
			rep.Log("%s 第 %d 轮外键收敛重试（待处理 %d 条）", label, round, len(pending))
		}
		nextPending, rErr := s.execWriteItemsChunked(
			ctx, sessionID, dial, pending, skipErrors, true, rep, onCommitted, onFailed,
		)
		if rErr != nil {
			return fmt.Errorf("%s 第 %d 轮重试失败: %w", label, round, rErr)
		}
		if len(nextPending) == 0 {
			return nil
		}
		if len(nextPending) == len(pending) {
			if skipErrors {
				for _, it := range nextPending {
					if onFailed != nil {
						onFailed(it, fmt.Errorf("%s 无法满足外键约束（建议先同步父表或勾选临时关闭外键检查）", label))
					}
				}
				if rep != nil {
					rep.Warn(fmt.Sprintf("%s 仍有 %d 条无法满足外键约束，已按「遇错跳过」记录失败并继续", label, len(nextPending)))
				}
				return nil
			}
			// 非 defer 模式探测首条获取精确数据库原始外键报错信息
			_, sampleErr := s.execWriteItemsChunked(
				ctx, sessionID, dial, nextPending[:1], false, false, rep, onCommitted, onFailed,
			)
			detail := ""
			if sampleErr != nil {
				detail = "：" + sampleErr.Error()
			}
			return core.NewError(
				core.CodeDBServer,
				fmt.Sprintf("%s 仍有 %d 条无法满足外键约束（请确认父表记录已同步，或在执行确认弹窗勾选「临时关闭外键检查」）%s", label, len(nextPending), detail),
				sampleErr,
			)
		}
		pending = nextPending
	}
	if len(pending) > 0 {
		if skipErrors {
			for _, it := range pending {
				if onFailed != nil {
					onFailed(it, fmt.Errorf("%s 超过最大收敛轮次", label))
				}
			}
			return nil
		}
		return core.NewError(
			core.CodeDBServer,
			fmt.Sprintf("%s 超过最大收敛轮次，剩余 %d 条未能写入（建议勾选「临时关闭外键检查」）", label, len(pending)),
			nil,
		)
	}
	return nil
}
