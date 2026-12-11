package pipeline

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"dbstudio/internal/core"
	"dbstudio/internal/dialect"
	"dbstudio/internal/driver"
)

// FormatValuePlainText 将 9 态 core.Value 转为 CSV / Excel / 文本展示串（零浮点科学计数精度破坏）
func FormatValuePlainText(v core.Value) string {
	switch v.Kind {
	case core.KindNull:
		return ""
	case core.KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case core.KindInt64:
		return strconv.FormatInt(v.I64, 10)
	case core.KindUint64:
		return strconv.FormatUint(v.U64, 10)
	case core.KindFloat64:
		return strconv.FormatFloat(v.F64, 'g', -1, 64)
	case core.KindDecimal:
		return v.Str
	case core.KindTemporal:
		if v.Temporal.Sentinel < 0 {
			return "-infinity"
		}
		if v.Temporal.Sentinel > 0 {
			return "infinity"
		}
		return v.Temporal.Raw
	case core.KindBytes:
		return "0x" + hex.EncodeToString(v.Bytes)
	default:
		return v.Str
	}
}

// FormatValueSQLLiteral 将 9 态 core.Value 精确渲染为目标方言 SQL 字面量（供批量 INSERT、导出 SQL 与异构写入）
func FormatValueSQLLiteral(v core.Value, dstDialect core.DialectId) string {
	fam := dstDialect.Family()
	switch v.Kind {
	case core.KindNull:
		return "NULL"
	case core.KindBool:
		if fam == core.FamilyTSQL || fam == core.FamilySQLite {
			if v.Bool {
				return "1"
			}
			return "0"
		}
		if v.Bool {
			return "TRUE"
		}
		return "FALSE"
	case core.KindInt64:
		return strconv.FormatInt(v.I64, 10)
	case core.KindUint64:
		return strconv.FormatUint(v.U64, 10)
	case core.KindFloat64:
		return strconv.FormatFloat(v.F64, 'g', -1, 64)
	case core.KindDecimal:
		s := strings.TrimSpace(v.Str)
		if s == "" {
			return "NULL"
		}
		return s
	case core.KindTemporal:
		raw := v.Temporal.Raw
		if v.Temporal.Sentinel < 0 {
			raw = "-infinity"
		} else if v.Temporal.Sentinel > 0 {
			raw = "infinity"
		}
		return dialect.EscapeStringLiteral(raw)
	case core.KindBytes:
		hexStr := hex.EncodeToString(v.Bytes)
		switch fam {
		case core.FamilyPGLike:
			return fmt.Sprintf(`E'\\x%s'::bytea`, hexStr)
		case core.FamilyTSQL:
			return "0x" + hexStr
		default:
			// MySQL 与 SQLite 均支持 X'...' 十六进制 BLOB 字面量
			return fmt.Sprintf("X'%s'", hexStr)
		}
	default:
		if fam == core.FamilyTSQL {
			return "N" + dialect.EscapeStringLiteral(v.Str)
		}
		return dialect.EscapeStringLiteral(v.Str)
	}
}

// batchTableWriter 跨方言高速多行批量写入器（每批 200 行合并为单条多值 INSERT，每 20 批提交一次事务）
type batchTableWriter struct {
	conn       driver.Conn
	dialectID  core.DialectId
	tableRef   string
	colListSQL string
	batchSize  int
	skipErrors bool

	buf        [][]core.Value
	written    int64
	failed     int64
	batchCount int
	inTx       bool
	onWarn     func(string)
}

func newBatchTableWriter(
	conn driver.Conn,
	dialectID core.DialectId,
	schema string,
	table string,
	columns []string,
	skipErrors bool,
	onWarn func(string),
) *batchTableWriter {
	tblRef := dialect.QuoteQualified(schema, table, "", dialectID, core.QuoteAuto)
	if dialectID.Family() == core.FamilySQLite {
		tblRef = dialect.QuoteIdent(table, dialectID, core.QuoteAuto)
	}
	qCols := make([]string, len(columns))
	for i, c := range columns {
		qCols[i] = dialect.QuoteIdent(c, dialectID, core.QuoteAuto)
	}
	return &batchTableWriter{
		conn:       conn,
		dialectID:  dialectID,
		tableRef:   tblRef,
		colListSQL: strings.Join(qCols, ", "),
		batchSize:  200,
		skipErrors: skipErrors,
		buf:        make([][]core.Value, 0, 200),
		onWarn:     onWarn,
	}
}

func (bw *batchTableWriter) AddRow(ctx context.Context, row []core.Value) error {
	bw.buf = append(bw.buf, row)
	if len(bw.buf) >= bw.batchSize {
		return bw.Flush(ctx)
	}
	return nil
}

func (bw *batchTableWriter) Flush(ctx context.Context) error {
	if len(bw.buf) == 0 {
		return nil
	}
	if !bw.inTx {
		if _, err := bw.conn.ExecPlain(ctx, beginTxSQL(bw.dialectID)); err == nil {
			bw.inTx = true
		}
	}

	batch := bw.buf
	bw.buf = bw.buf[:0]

	if err := bw.execBatch(ctx, batch); err != nil {
		if !bw.skipErrors {
			bw.rollbackQuiet(ctx)
			return err
		}
		// 跳过错误模式：若批量失败，降级逐行重试以便精确定位并跳过问题行
		if bw.dialectID.Family() == core.FamilyPGLike && bw.inTx {
			// PG 事务内出错需回滚后重开事务
			bw.rollbackQuiet(ctx)
			if _, bErr := bw.conn.ExecPlain(ctx, beginTxSQL(bw.dialectID)); bErr == nil {
				bw.inTx = true
			}
		}
		for idx, single := range batch {
			if sErr := bw.execBatch(ctx, [][]core.Value{single}); sErr != nil {
				bw.failed++
				if bw.dialectID.Family() == core.FamilyPGLike && bw.inTx {
					bw.rollbackQuiet(ctx)
					if _, bErr := bw.conn.ExecPlain(ctx, beginTxSQL(bw.dialectID)); bErr == nil {
						bw.inTx = true
					}
				}
				if bw.onWarn != nil && bw.failed <= 30 {
					bw.onWarn(fmt.Sprintf("跳过第 %d 批次内第 %d 行：%v", bw.batchCount+1, idx+1, sErr))
				}
			} else {
				bw.written++
			}
		}
	} else {
		bw.written += int64(len(batch))
	}

	bw.batchCount++
	if bw.inTx && bw.batchCount%20 == 0 {
		if _, err := bw.conn.ExecPlain(ctx, "COMMIT"); err != nil {
			return err
		}
		bw.inTx = false
	}
	return nil
}

func (bw *batchTableWriter) Close(ctx context.Context) error {
	if err := bw.Flush(ctx); err != nil {
		return err
	}
	if bw.inTx {
		_, err := bw.conn.ExecPlain(ctx, "COMMIT")
		bw.inTx = false
		return err
	}
	return nil
}

func (bw *batchTableWriter) rollbackQuiet(ctx context.Context) {
	if bw.inTx {
		_, _ = bw.conn.ExecPlain(ctx, "ROLLBACK")
		bw.inTx = false
	}
}

func (bw *batchTableWriter) execBatch(ctx context.Context, rows [][]core.Value) error {
	var b strings.Builder
	b.Grow(len(rows) * 96)
	fmt.Fprintf(&b, "INSERT INTO %s (%s) VALUES ", bw.tableRef, bw.colListSQL)
	for rIdx, row := range rows {
		if rIdx > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for cIdx, v := range row {
			if cIdx > 0 {
				b.WriteString(", ")
			}
			b.WriteString(FormatValueSQLLiteral(v, bw.dialectID))
		}
		b.WriteByte(')')
	}
	_, err := bw.conn.ExecPlain(ctx, b.String())
	return err
}

func beginTxSQL(d core.DialectId) string {
	if d.Family() == core.FamilyTSQL {
		return "BEGIN TRANSACTION"
	}
	return "BEGIN"
}

// beginConsistentSnapshot 在源物理连接上开启跨表一致性只读快照事务，返回快照描述与结束释放函数
func beginConsistentSnapshot(ctx context.Context, conn driver.Conn) (mode string, release func()) {
	noop := func() {}
	switch conn.Dialect().Family() {
	case core.FamilyPGLike:
		if _, err := conn.ExecPlain(ctx, "BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"); err == nil {
			return "PG/Kingbase REPEATABLE READ READ ONLY", func() {
				_, _ = conn.ExecPlain(context.Background(), "COMMIT")
			}
		}
	case core.FamilyMySQLLike:
		_, _ = conn.ExecPlain(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ")
		if _, err := conn.ExecPlain(ctx, "START TRANSACTION WITH CONSISTENT SNAPSHOT"); err == nil {
			return "MySQL CONSISTENT SNAPSHOT", func() {
				_, _ = conn.ExecPlain(context.Background(), "COMMIT")
			}
		}
	case core.FamilySQLite:
		if _, err := conn.ExecPlain(ctx, "BEGIN DEFERRED"); err == nil {
			return "SQLite DEFERRED SNAPSHOT", func() {
				_, _ = conn.ExecPlain(context.Background(), "COMMIT")
			}
		}
	}
	return "非快照直读", noop
}
