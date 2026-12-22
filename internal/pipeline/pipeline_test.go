package pipeline

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func waitJobDone(t *testing.T, jm *job.Manager, id string) job.Record {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rec, ok := jm.Get(id)
		if ok && (rec.Status == job.StatusCompleted || rec.Status == job.StatusFailed || rec.Status == job.StatusCancelled) {
			return rec
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待任务 %s 完成超时", id)
	return job.Record{}
}

func TestTopoSortAndTypeTranslation(t *testing.T) {
	// 1. 外键拓扑排序：child -> parent 应把 parent 排前面
	child := catalog.TableSchema{
		Name: "orders",
		ForeignKeys: []catalog.ForeignKeyDef{
			{Name: "fk_user", Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}},
		},
	}
	parent := catalog.TableSchema{Name: "users"}
	ordered, hasCycle := TopoSortTables([]catalog.TableSchema{child, parent})
	if hasCycle || len(ordered) != 2 || ordered[0].Name != "users" || ordered[1].Name != "orders" {
		t.Fatalf("外键拓扑排序异常: hasCycle=%v ordered=%+v", hasCycle, ordered)
	}

	// 2. MySQL -> Kingbase / PG 跨方言类型翻译
	src := catalog.TableSchema{
		Name:   "metrics",
		Engine: "InnoDB",
		Columns: []catalog.ColumnDef{
			{Name: "id", DataType: "BIGINT", AutoIncrement: true, IsPrimaryKey: true},
			{Name: "active", DataType: "TINYINT(1)"},
			{Name: "payload", DataType: "JSON"},
			{Name: "raw_data", DataType: "LONGBLOB"},
		},
	}
	dst, _ := TranslateTableSchema(src, core.DialectMySQL, core.DialectKingbase, "public", "metrics")
	if dst.Engine != "" || dst.Columns[1].DataType != "BOOLEAN" || dst.Columns[2].DataType != "JSONB" || dst.Columns[3].DataType != "BYTEA" {
		t.Fatalf("MySQL → Kingbase 类型映射不符预期: %+v", dst.Columns)
	}
}

func TestPipeline7In1FullFlow(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	store, err := storage.Open(filepath.Join(tmp, "cfg"), nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, store, 0)
	cat := catalog.NewService(sessions)
	jm := job.NewManager(tmp)
	svc := NewService(sessions, cat, jm, tmp)

	// 保存两个独立的真实 SQLite 文件库：源库 A 与目标库 B
	srcDB := filepath.Join(tmp, "src.db")
	dstDB := filepath.Join(tmp, "dst.db")
	srcConn, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "SrcSQLite", Driver: core.DialectSQLite, FilePath: srcDB})
	if err != nil {
		t.Fatalf("保存源连接失败: %v", err)
	}
	dstConn, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "DstSQLite", Driver: core.DialectSQLite, FilePath: dstDB})
	if err != nil {
		t.Fatalf("保存目标连接失败: %v", err)
	}

	// 在源库初始化带外键和 BLOB/Decimal/NULL 的两张表
	openSrc, err := sessions.Open(ctx, session.OpenOptions{ConnID: srcConn.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("连接源库失败: %v", err)
	}
	_ = sessions.WithConn(ctx, openSrc.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, sql := range []string{
			`CREATE TABLE categories (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
			`CREATE TABLE items (id INTEGER PRIMARY KEY, cat_id INTEGER NOT NULL REFERENCES categories(id), title TEXT NOT NULL, price NUMERIC, raw BLOB)`,
			`INSERT INTO categories VALUES (1, '数码'), (2, '办公')`,
			`INSERT INTO items VALUES (10, 1, '机械键盘', 299.50, X'deadbeef'), (11, 2, '人体工学椅', 1599.00, NULL)`,
		} {
			if _, e := conn.ExecPlain(ctx, sql); e != nil {
				t.Fatalf("初始化源库失败 (%s): %v", sql, e)
			}
		}
		return nil
	})
	sessions.Close(ctx, openSrc.SessionID)

	// 1. 导出 Excel .xlsx 与 CSV，验证纯 Go .xlsx 归档完整性
	xlsxJob, err := svc.StartExport(ExportRequest{ConnID: srcConn.ConnID, Table: "items", Format: "xlsx"})
	if err != nil {
		t.Fatalf("提交 XLSX 导出失败: %v", err)
	}
	xlsxRec := waitJobDone(t, jm, xlsxJob.ID)
	if xlsxRec.Status != job.StatusCompleted || xlsxRec.RowsDone != 2 {
		t.Fatalf("XLSX 导出异常: %+v", xlsxRec)
	}
	xlsxPath, _, ok := jm.ArtifactInfo(xlsxJob.ID)
	if !ok {
		t.Fatalf("XLSX 导出产物缺失")
	}
	zr, err := zip.OpenReader(xlsxPath)
	if err != nil || len(zr.File) < 5 {
		t.Fatalf("XLSX ZIP 结构无效: err=%v files=%d", err, len(zr.File))
	}
	_ = zr.Close()

	// 2. .dbbak 一致性快照备份 → 预检 → 恢复到空目标库 dst.db（验证外键顺序 + 9 态 BLOB 保真）
	bakJob, err := svc.StartBackup(BackupRequest{ConnID: srcConn.ConnID, ConsistentSnapshot: true})
	if err != nil {
		t.Fatalf("提交备份失败: %v", err)
	}
	bakRec := waitJobDone(t, jm, bakJob.ID)
	if bakRec.Status != job.StatusCompleted || bakRec.RowsDone != 4 {
		t.Fatalf("备份失败: %+v", bakRec)
	}
	bakPath, bakName, _ := jm.ArtifactInfo(bakJob.ID)

	bakFile, _ := os.Open(bakPath)
	upID, _, _, err := svc.SaveUpload(bakName, bakFile)
	_ = bakFile.Close()
	if err != nil {
		t.Fatalf("暂存备份包失败: %v", err)
	}
	insp, err := svc.InspectBackup(upID)
	if err != nil || len(insp.Tables) != 2 || insp.TotalRows != 4 {
		t.Fatalf("预检 .dbbak 失败: %+v err=%v", insp, err)
	}

	restJob, err := svc.StartRestore(RestoreRequest{UploadID: upID, TargetConnID: dstConn.ConnID, DropIfExists: true})
	if err != nil {
		t.Fatalf("提交恢复失败: %v", err)
	}
	restRec := waitJobDone(t, jm, restJob.ID)
	if restRec.Status != job.StatusCompleted || restRec.RowsDone != 4 {
		t.Fatalf("恢复失败: %+v", restRec)
	}

	// 验证目标库 BLOB 数据 100% 原样保真
	openDst, _ := sessions.Open(ctx, session.OpenOptions{ConnID: dstConn.ConnID, Mode: session.ModeEphemeral})
	var restoredHex string
	_ = sessions.WithConn(ctx, openDst.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, err := conn.Query(ctx, "SELECT raw FROM items WHERE id = 10")
		if err != nil {
			t.Fatalf("查询恢复后 BLOB 失败: %v", err)
		}
		defer func() { _ = cur.Close() }()
		rows, _, _ := cur.NextChunk(ctx, 1)
		if len(rows) > 0 {
			restoredHex = FormatValuePlainText(rows[0][0])
		}
		return nil
	})
	sessions.Close(ctx, openDst.SessionID)
	if restoredHex != "0xdeadbeef" {
		t.Fatalf("恢复后 BLOB 保真失败，期望 0xdeadbeef 实际 %q", restoredHex)
	}

	// 3. CSV 上传预检 + 流式导入（追加 2 条新分类）
	csvContent := "id,name\n3,影音\n4,配件\n"
	csvUpID, _, _, err := svc.SaveUpload("more_cats.csv", strings.NewReader(csvContent))
	if err != nil {
		t.Fatalf("暂存 CSV 失败: %v", err)
	}
	prev, err := svc.PreviewImport(ctx, csvUpID, "more_cats.csv", "csv", "", dstConn.ConnID, "", "", "categories")
	if err != nil || len(prev.AutoMappings) != 2 || prev.EstimatedRows != 2 || len(prev.TargetColumns) != 2 {
		t.Fatalf("导入预检异常: %+v err=%v", prev, err)
	}
	impJob, err := svc.StartImport(ImportRequest{
		UploadID: csvUpID,
		Format:   "csv",
		ConnID:   dstConn.ConnID,
		Table:    "categories",
		Mappings: prev.AutoMappings,
	})
	if err != nil {
		t.Fatalf("提交 CSV 导入失败: %v", err)
	}
	impRec := waitJobDone(t, jm, impJob.ID)
	if impRec.Status != job.StatusCompleted || impRec.RowsDone != 2 {
		t.Fatalf("CSV 导入失败: %+v", impRec)
	}

	// 4. 表复制（items -> items_copy）+ 跨库在线直传
	cpJob, err := svc.StartTableCopy(TableCopyRequest{
		SourceConnID: srcConn.ConnID,
		SourceTable:  "items",
		TargetConnID: dstConn.ConnID,
		TargetTable:  "items_copy",
		IncludeData:  true,
		DropIfExists: true,
	})
	if err != nil {
		t.Fatalf("提交表复制失败: %v", err)
	}
	cpRec := waitJobDone(t, jm, cpJob.ID)
	if cpRec.Status != job.StatusCompleted || cpRec.RowsDone != 2 {
		t.Fatalf("表复制失败: %+v", cpRec)
	}

	trJob, err := svc.StartTransfer(TransferRequest{
		SourceConnID: srcConn.ConnID,
		TargetConnID: dstConn.ConnID,
		Tables:       []string{"categories"},
		IncludeData:  true,
		DropIfExists: true,
	})
	if err != nil {
		t.Fatalf("提交在线传输失败: %v", err)
	}
	trRec := waitJobDone(t, jm, trJob.ID)
	if trRec.Status != job.StatusCompleted || trRec.RowsDone != 2 {
		t.Fatalf("在线传输失败: %+v", trRec)
	}
}

func TestReservedKeywordTableBackupRestoreAndMSSQLQuoting(t *testing.T) {
	// 1. 验证 MSSQL 机器执行表引用与批量写入 SQL 均强制加方括号，免疫 User/Order/Group 等保留字
	if ref := quoteExecTableRef("dbo", "User", core.DialectSQLServer); ref != "[dbo].[User]" {
		t.Fatalf("MSSQL 表引用应强制加方括号，实际 %q", ref)
	}
	msInsert := BuildBatchWriteSQL(
		core.DialectSQLServer, "dbo", "User",
		[]string{"Id", "User", "Order", "Group"},
		[][]core.Value{{core.Int64Value(1), core.TextValue("admin"), core.Int64Value(10), core.TextValue("ops")}},
		"insert", nil,
	)
	if !strings.Contains(msInsert, "INSERT INTO [dbo].[User] ([Id], [User], [Order], [Group])") {
		t.Fatalf("MSSQL INSERT 未对保留字表/列强制加引号: %s", msInsert)
	}
	msUpsert := BuildBatchWriteSQL(
		core.DialectSQLServer, "dbo", "User",
		[]string{"Id", "User", "Order"},
		[][]core.Value{{core.Int64Value(1), core.TextValue("admin"), core.Int64Value(10)}},
		"upsert", []string{"Id"},
	)
	if !strings.Contains(msUpsert, "MERGE INTO [dbo].[User] AS T") || !strings.Contains(msUpsert, "T.[User] = S.[User]") {
		t.Fatalf("MSSQL MERGE 未对保留字表/列强制加引号: %s", msUpsert)
	}

	// 2. 端到端验证：包含保留字表名与列名（User / Order / Group / Select）的完整备份与恢复
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := storage.Open(filepath.Join(tmp, "cfg"), nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, store, 0)
	cat := catalog.NewService(sessions)
	jm := job.NewManager(tmp)
	svc := NewService(sessions, cat, jm, tmp)

	srcConn, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "SrcKw", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "src.db")})
	if err != nil {
		t.Fatalf("保存源连接失败: %v", err)
	}
	dstConn, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "DstKw", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "dst.db")})
	if err != nil {
		t.Fatalf("保存目标连接失败: %v", err)
	}

	openSrc, err := sessions.Open(ctx, session.OpenOptions{ConnID: srcConn.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("连接源库失败: %v", err)
	}
	_ = sessions.WithConn(ctx, openSrc.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, st := range []string{
			`CREATE TABLE "User" ("Id" INTEGER PRIMARY KEY, "User" TEXT, "Order" INTEGER, "Group" TEXT, "Select" TEXT)`,
			`CREATE TABLE "Order" ("Id" INTEGER PRIMARY KEY, "User" TEXT)`,
			`INSERT INTO "User" VALUES (1, 'alice', 99, 'dev', 'ok')`,
			`INSERT INTO "Order" VALUES (100, 'alice')`,
		} {
			if _, e := conn.ExecPlain(ctx, st); e != nil {
				t.Fatalf("初始化保留字表失败 (%s): %v", st, e)
			}
		}
		return nil
	})
	sessions.Close(ctx, openSrc.SessionID)

	bkJob, err := svc.StartBackup(BackupRequest{ConnID: srcConn.ConnID})
	if err != nil {
		t.Fatalf("提交备份失败: %v", err)
	}
	bkRec := waitJobDone(t, jm, bkJob.ID)
	if bkRec.Status != job.StatusCompleted || bkRec.RowsDone != 2 {
		t.Fatalf("保留字表备份失败: %+v", bkRec)
	}

	bakPath, _, ok := jm.ArtifactInfo(bkJob.ID)
	if !ok {
		t.Fatalf("未生成备份文件")
	}
	f, err := os.Open(bakPath)
	if err != nil {
		t.Fatalf("打开备份文件失败: %v", err)
	}
	upID, _, _, err := svc.SaveUpload("kw.dbbak", f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("暂存备份失败: %v", err)
	}

	rsJob, err := svc.StartRestore(RestoreRequest{
		UploadID:     upID,
		TargetConnID: dstConn.ConnID,
		DropIfExists: true,
	})
	if err != nil {
		t.Fatalf("提交恢复失败: %v", err)
	}
	rsRec := waitJobDone(t, jm, rsJob.ID)
	if rsRec.Status != job.StatusCompleted || rsRec.RowsDone != 2 {
		t.Fatalf("保留字表恢复失败: %+v", rsRec)
	}
}
