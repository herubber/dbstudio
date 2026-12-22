package pipeline

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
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

// BatchWriterOptions 跨方言批量写入器配置（支持普通插入、冲突跳过、存在即更新）
type BatchWriterOptions struct {
	Schema       string
	Table        string
	Columns      []string
	ConflictMode string   // "" | "insert" | "skip" | "upsert"
	ConflictKeys []string // 冲突键（主键或唯一键列）
	SkipErrors   bool
	OnWarn       func(string)
}

// batchTableWriter 跨方言高速多行批量写入器（每批 200 行合并，每 20 批提交一次事务；支持原生 UPSERT / 冲突跳过）
type batchTableWriter struct {
	conn         driver.Conn
	dialectID    core.DialectId
	schema       string
	table        string
	tableRef     string
	columns      []string
	colListSQL   string
	conflictMode string
	conflictKeys []string
	batchSize    int
	skipErrors   bool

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
	return newBatchTableWriterWithOpts(conn, dialectID, BatchWriterOptions{
		Schema:     schema,
		Table:      table,
		Columns:    columns,
		SkipErrors: skipErrors,
		OnWarn:     onWarn,
	})
}

func newBatchTableWriterWithOpts(
	conn driver.Conn,
	dialectID core.DialectId,
	opts BatchWriterOptions,
) *batchTableWriter {
	tblRef := dialect.QuoteQualified(opts.Schema, opts.Table, "", dialectID, core.QuoteAlways)
	if dialectID.Family() == core.FamilySQLite {
		tblRef = dialect.QuoteIdent(opts.Table, dialectID, core.QuoteAlways)
	}
	qCols := make([]string, len(opts.Columns))
	for i, c := range opts.Columns {
		qCols[i] = dialect.QuoteIdent(c, dialectID, core.QuoteAlways)
	}
	mode := strings.ToLower(strings.TrimSpace(opts.ConflictMode))
	if mode == "" {
		mode = "insert"
	}
	batchSize := 200
	if (mode == "skip" || mode == "upsert") && (dialectID.Family() == core.FamilyTSQL || dialectID.Family() == core.FamilyOracleLike) {
		// MERGE INTO 语句较长，适当缩小每批行数以控制单条 SQL 体积
		batchSize = 50
	}
	return &batchTableWriter{
		conn:         conn,
		dialectID:    dialectID,
		schema:       opts.Schema,
		table:        opts.Table,
		tableRef:     tblRef,
		columns:      append([]string{}, opts.Columns...),
		colListSQL:   strings.Join(qCols, ", "),
		conflictMode: mode,
		conflictKeys: append([]string{}, opts.ConflictKeys...),
		batchSize:    batchSize,
		skipErrors:   opts.SkipErrors,
		buf:          make([][]core.Value, 0, batchSize),
		onWarn:       opts.OnWarn,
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
	sqlText := BuildBatchWriteSQL(bw.dialectID, bw.schema, bw.table, bw.columns, rows, bw.conflictMode, bw.conflictKeys)
	_, err := bw.conn.ExecPlain(ctx, sqlText)
	return err
}

// BuildBatchWriteSQL 按目标方言生成多行 INSERT / 冲突跳过 / 原生 UPSERT (ON CONFLICT / ON DUPLICATE KEY / MERGE INTO) SQL
func BuildBatchWriteSQL(
	d core.DialectId,
	schema string,
	table string,
	columns []string,
	rows [][]core.Value,
	conflictMode string,
	conflictKeys []string,
) string {
	tblRef := dialect.QuoteQualified(schema, table, "", d, core.QuoteAlways)
	if d.Family() == core.FamilySQLite {
		tblRef = dialect.QuoteIdent(table, d, core.QuoteAlways)
	}
	qCols := make([]string, len(columns))
	for i, c := range columns {
		qCols[i] = dialect.QuoteIdent(c, d, core.QuoteAlways)
	}
	colListSQL := strings.Join(qCols, ", ")
	mode := strings.ToLower(strings.TrimSpace(conflictMode))
	if mode == "" {
		mode = "insert"
	}

	// 过滤出实际在写入列中的冲突键，并识别非键更新列
	colLowerToOrig := make(map[string]string, len(columns))
	for _, c := range columns {
		colLowerToOrig[strings.ToLower(strings.TrimSpace(c))] = c
	}
	validKeys := make([]string, 0, len(conflictKeys))
	keySet := make(map[string]bool, len(conflictKeys))
	for _, k := range conflictKeys {
		low := strings.ToLower(strings.TrimSpace(k))
		if orig, ok := colLowerToOrig[low]; ok && !keySet[low] {
			keySet[low] = true
			validKeys = append(validKeys, orig)
		}
	}
	nonKeyCols := make([]string, 0, len(columns))
	for _, c := range columns {
		if !keySet[strings.ToLower(strings.TrimSpace(c))] {
			nonKeyCols = append(nonKeyCols, c)
		}
	}

	fam := d.Family()
	// SQL Server & Oracle/DM8 冲突写入使用标准 MERGE INTO
	if (mode == "skip" || mode == "upsert") && len(validKeys) > 0 && (fam == core.FamilyTSQL || fam == core.FamilyOracleLike) {
		return buildMergeWriteSQL(d, tblRef, columns, qCols, rows, validKeys, nonKeyCols, mode == "upsert")
	}

	var b strings.Builder
	b.Grow(len(rows)*96 + 128)

	if mode == "skip" && fam == core.FamilyMySQLLike {
		fmt.Fprintf(&b, "INSERT IGNORE INTO %s (%s) VALUES ", tblRef, colListSQL)
	} else if mode == "skip" && fam == core.FamilySQLite && len(validKeys) == 0 {
		fmt.Fprintf(&b, "INSERT OR IGNORE INTO %s (%s) VALUES ", tblRef, colListSQL)
	} else {
		fmt.Fprintf(&b, "INSERT INTO %s (%s) VALUES ", tblRef, colListSQL)
	}

	for rIdx, row := range rows {
		if rIdx > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for cIdx, v := range row {
			if cIdx > 0 {
				b.WriteString(", ")
			}
			b.WriteString(FormatValueSQLLiteral(v, d))
		}
		b.WriteByte(')')
	}

	switch mode {
	case "skip":
		if fam == core.FamilyPGLike || (fam == core.FamilySQLite && len(validKeys) > 0) {
			if len(validKeys) > 0 {
				qKeys := make([]string, len(validKeys))
				for i, k := range validKeys {
					qKeys[i] = dialect.QuoteIdent(k, d, core.QuoteAlways)
				}
				fmt.Fprintf(&b, " ON CONFLICT (%s) DO NOTHING", strings.Join(qKeys, ", "))
			} else {
				b.WriteString(" ON CONFLICT DO NOTHING")
			}
		}
	case "upsert":
		switch fam {
		case core.FamilyPGLike, core.FamilySQLite:
			if len(validKeys) > 0 {
				qKeys := make([]string, len(validKeys))
				for i, k := range validKeys {
					qKeys[i] = dialect.QuoteIdent(k, d, core.QuoteAlways)
				}
				if len(nonKeyCols) == 0 {
					fmt.Fprintf(&b, " ON CONFLICT (%s) DO NOTHING", strings.Join(qKeys, ", "))
				} else {
					sets := make([]string, len(nonKeyCols))
					for i, c := range nonKeyCols {
						qc := dialect.QuoteIdent(c, d, core.QuoteAlways)
						sets[i] = fmt.Sprintf("%s = EXCLUDED.%s", qc, qc)
					}
					fmt.Fprintf(&b, " ON CONFLICT (%s) DO UPDATE SET %s", strings.Join(qKeys, ", "), strings.Join(sets, ", "))
				}
			}
		case core.FamilyMySQLLike:
			updCols := nonKeyCols
			if len(updCols) == 0 {
				updCols = columns
			}
			sets := make([]string, len(updCols))
			for i, c := range updCols {
				qc := dialect.QuoteIdent(c, d, core.QuoteAlways)
				sets[i] = fmt.Sprintf("%s = VALUES(%s)", qc, qc)
			}
			fmt.Fprintf(&b, " ON DUPLICATE KEY UPDATE %s", strings.Join(sets, ", "))
		}
	}
	return b.String()
}

func buildMergeWriteSQL(
	d core.DialectId,
	tblRef string,
	columns []string,
	qCols []string,
	rows [][]core.Value,
	validKeys []string,
	nonKeyCols []string,
	doUpdate bool,
) string {
	var b strings.Builder
	fam := d.Family()

	onConds := make([]string, len(validKeys))
	for i, k := range validKeys {
		qk := dialect.QuoteIdent(k, d, core.QuoteAlways)
		onConds[i] = fmt.Sprintf("T.%s = S.%s", qk, qk)
	}
	srcInsertVals := make([]string, len(qCols))
	for i, qc := range qCols {
		srcInsertVals[i] = "S." + qc
	}

	if fam == core.FamilyTSQL {
		fmt.Fprintf(&b, "MERGE INTO %s AS T USING (VALUES ", tblRef)
		for rIdx, row := range rows {
			if rIdx > 0 {
				b.WriteString(", ")
			}
			b.WriteByte('(')
			for cIdx := range columns {
				if cIdx > 0 {
					b.WriteString(", ")
				}
				if cIdx < len(row) {
					b.WriteString(FormatValueSQLLiteral(row[cIdx], d))
				} else {
					b.WriteString("NULL")
				}
			}
			b.WriteByte(')')
		}
		fmt.Fprintf(&b, ") AS S (%s) ON (%s)", strings.Join(qCols, ", "), strings.Join(onConds, " AND "))
	} else {
		// Oracle / DM8：使用 SELECT ... FROM DUAL UNION ALL 构造源集，避免表别名 AS 报错
		fmt.Fprintf(&b, "MERGE INTO %s T USING (", tblRef)
		for rIdx, row := range rows {
			if rIdx > 0 {
				b.WriteString(" UNION ALL ")
			}
			b.WriteString("SELECT ")
			for cIdx, qc := range qCols {
				if cIdx > 0 {
					b.WriteString(", ")
				}
				lit := "NULL"
				if cIdx < len(row) {
					lit = FormatValueSQLLiteral(row[cIdx], d)
				}
				fmt.Fprintf(&b, "%s AS %s", lit, qc)
			}
			b.WriteString(" FROM DUAL")
		}
		fmt.Fprintf(&b, ") S ON (%s)", strings.Join(onConds, " AND "))
	}

	if doUpdate && len(nonKeyCols) > 0 {
		sets := make([]string, len(nonKeyCols))
		for i, c := range nonKeyCols {
			qc := dialect.QuoteIdent(c, d, core.QuoteAlways)
			sets[i] = fmt.Sprintf("T.%s = S.%s", qc, qc)
		}
		fmt.Fprintf(&b, " WHEN MATCHED THEN UPDATE SET %s", strings.Join(sets, ", "))
	}
	fmt.Fprintf(&b, " WHEN NOT MATCHED THEN INSERT (%s) VALUES (%s)", strings.Join(qCols, ", "), strings.Join(srcInsertVals, ", "))
	if fam == core.FamilyTSQL {
		b.WriteByte(';')
	}
	return b.String()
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
