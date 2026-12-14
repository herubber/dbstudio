package pipeline

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestBuildBatchWriteSQLAllDialects(t *testing.T) {
	cols := []string{"id", "name", "file_path"}
	rows := [][]core.Value{
		{core.Int64Value(1), core.TextValue("Alice"), core.TextValue("a/b.png")},
	}
	keys := []string{"id"}

	// 1. KingbaseES / PostgreSQL: ON CONFLICT DO NOTHING / DO UPDATE SET
	pgSkip := BuildBatchWriteSQL(core.DialectKingbase, "public", "docs", cols, rows, "skip", keys)
	if !strings.Contains(pgSkip, "ON CONFLICT") || !strings.Contains(pgSkip, "DO NOTHING") {
		t.Fatalf("Kingbase skip SQL 异常: %s", pgSkip)
	}
	pgUpsert := BuildBatchWriteSQL(core.DialectKingbase, "public", "docs", cols, rows, "upsert", keys)
	if !strings.Contains(pgUpsert, "DO UPDATE SET") || !strings.Contains(pgUpsert, "EXCLUDED") {
		t.Fatalf("Kingbase upsert SQL 异常: %s", pgUpsert)
	}

	// 2. MySQL / TiDB: INSERT IGNORE & ON DUPLICATE KEY UPDATE
	mySkip := BuildBatchWriteSQL(core.DialectMySQL, "", "docs", cols, rows, "skip", keys)
	if !strings.HasPrefix(mySkip, "INSERT IGNORE INTO") {
		t.Fatalf("MySQL skip SQL 异常: %s", mySkip)
	}
	myUpsert := BuildBatchWriteSQL(core.DialectMySQL, "", "docs", cols, rows, "upsert", keys)
	if !strings.Contains(myUpsert, "ON DUPLICATE KEY UPDATE") || !strings.Contains(myUpsert, "VALUES(") {
		t.Fatalf("MySQL upsert SQL 异常: %s", myUpsert)
	}

	// 3. SQL Server: MERGE INTO ... AS T USING (VALUES ...) AS S ...;
	msUpsert := BuildBatchWriteSQL(core.DialectSQLServer, "dbo", "docs", cols, rows, "upsert", keys)
	if !strings.Contains(msUpsert, "MERGE INTO") || !strings.Contains(msUpsert, "WHEN MATCHED THEN UPDATE SET") || !strings.HasSuffix(msUpsert, ";") {
		t.Fatalf("MSSQL upsert MERGE SQL 异常: %s", msUpsert)
	}

	// 4. Oracle / DM8: MERGE INTO ... T USING (SELECT ... FROM DUAL) S
	dmUpsert := BuildBatchWriteSQL(core.DialectDM, "", "docs", cols, rows, "upsert", keys)
	if !strings.Contains(dmUpsert, "MERGE INTO") || !strings.Contains(dmUpsert, "FROM DUAL") || !strings.Contains(dmUpsert, "WHEN NOT MATCHED THEN INSERT") {
		t.Fatalf("DM8 upsert MERGE SQL 异常: %s", dmUpsert)
	}
}

func TestImportAndTransferConflictUpsertAndTransforms(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	store, err := storage.Open(filepath.Join(tmp, "cfg"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, store, 0)
	cat := catalog.NewService(sessions)
	jm := job.NewManager(tmp)
	svc := NewService(sessions, cat, jm, tmp)

	srcConn, _ := store.SaveConnection(ctx, core.ConnectionProfile{Name: "Src", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "src.db")})
	dstConn, _ := store.SaveConnection(ctx, core.ConnectionProfile{Name: "Dst", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "dst.db")})

	openAndExec := func(cid string, stmts []string) {
		o, err := sessions.Open(ctx, session.OpenOptions{ConnID: cid, Mode: session.ModeEphemeral})
		if err != nil {
			t.Fatal(err)
		}
		defer sessions.Close(ctx, o.SessionID)
		_ = sessions.WithConn(ctx, o.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
			for _, st := range stmts {
				if _, e := c.ExecPlain(ctx, st); e != nil {
					t.Fatal(e)
				}
			}
			return nil
		})
	}
	openAndExec(dstConn.ConnID, []string{
		`CREATE TABLE files (id INTEGER PRIMARY KEY, file_path TEXT, note TEXT)`,
		`INSERT INTO files VALUES (1, 'old/path.txt', 'keep_me')`,
	})
	openAndExec(srcConn.ConnID, []string{
		`CREATE TABLE files (id INTEGER PRIMARY KEY, file_path TEXT, note TEXT)`,
		`INSERT INTO files VALUES (1, 'uploads\updated.txt', '  trimmed  '), (2, 'uploads\brand_new.txt', '')`,
	})

	// 1. 离线 CSV 导入：conflict_mode=skip 应保留 id=1 原值并新增 id=3，同时应用路径变换与后置 SQL
	csvData := "id,file_path,note\n1,should\\not\\overwrite,x\n3,uploads\\from_csv.pdf,  hello  \n"
	upID, _, _, err := svc.SaveUpload("files.csv", strings.NewReader(csvData))
	if err != nil {
		t.Fatal(err)
	}
	impSkipJob, err := svc.StartImport(ImportRequest{
		UploadID:     upID,
		Format:       "csv",
		ConnID:       dstConn.ConnID,
		Table:        "files",
		ConflictMode: "skip",
		Mappings: []ColumnMapping{
			{Mode: "column", SourceColumn: "id", TargetColumn: "id"},
			{Mode: "column", SourceColumn: "file_path", TargetColumn: "file_path"},
			{Mode: "column", SourceColumn: "note", TargetColumn: "note"},
		},
		Transforms: []ColumnTransformRule{
			{Table: "*", Column: "file_path", Op: "replace", From: `\`, To: `/`},
			{Table: "files", Column: "note", Op: "trim"},
		},
		PostSQL: "VACUUM;",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := waitJobDone(t, jm, impSkipJob.ID); rec.Status != job.StatusCompleted {
		t.Fatalf("冲突跳过导入失败: %+v", rec)
	}

	// 2. 在线传输：目标表已存在且不勾选 DropIfExists，启用 conflict_mode=upsert + 列变换，应更新 id=1 并新增 id=2
	trJob, err := svc.StartTransfer(TransferRequest{
		SourceConnID: srcConn.ConnID,
		TargetConnID: dstConn.ConnID,
		Tables:       []string{"files"},
		IncludeData:  true,
		DropIfExists: false,
		ConflictMode: "upsert",
		Transforms: []ColumnTransformRule{
			{Table: "*", Column: "file_path", Op: "replace", From: `\`, To: `/`},
			{Table: "*", Column: "note", Op: "trim"},
			{Table: "*", Column: "note", Op: "empty_to_null"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := waitJobDone(t, jm, trJob.ID); rec.Status != job.StatusCompleted {
		t.Fatalf("在线传输 UPSERT 失败: %+v", rec)
	}

	// 校验最终目标库结果
	oDst, _ := sessions.Open(ctx, session.OpenOptions{ConnID: dstConn.ConnID, Mode: session.ModeEphemeral})
	defer sessions.Close(ctx, oDst.SessionID)
	_ = sessions.WithConn(ctx, oDst.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		cur, qErr := c.Query(ctx, "SELECT id, file_path, note FROM files ORDER BY id")
		if qErr != nil {
			t.Fatal(qErr)
		}
		defer func() { _ = cur.Close() }()
		rows, _, _ := cur.NextChunk(ctx, 10)
		if len(rows) != 3 {
			t.Fatalf("期望 3 行记录，实际 %d 行", len(rows))
		}
		if FormatValuePlainText(rows[0][1]) != "uploads/updated.txt" || FormatValuePlainText(rows[0][2]) != "trimmed" {
			t.Fatalf("id=1 UPSERT 与变换异常: %+v", rows[0])
		}
		if FormatValuePlainText(rows[1][1]) != "uploads/brand_new.txt" || !rows[1][2].IsNull() {
			t.Fatalf("id=2 empty_to_null 变换异常: %+v", rows[1])
		}
		if FormatValuePlainText(rows[2][1]) != "uploads/from_csv.pdf" || FormatValuePlainText(rows[2][2]) != "hello" {
			t.Fatalf("id=3 CSV 导入变换异常: %+v", rows[2])
		}
		return nil
	})
}
