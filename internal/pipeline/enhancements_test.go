package pipeline

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"io"
	"os"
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

func TestBuildExportSQLAndValidation(t *testing.T) {
	// 1. PG/Kingbase 部分列 + WHERE + ORDER BY + LIMIT
	sqlPG, err := BuildExportSQL(ExportRequest{
		Schema:      "public",
		Table:       "orders",
		Columns:     []string{"id", "amount"},
		WhereClause: "WHERE amount >= 100 AND status = 'paid'",
		OrderBy:     "ORDER BY id DESC",
		Limit:       50,
	}, core.DialectKingbase)
	if err != nil {
		t.Fatalf("BuildExportSQL PG 失败: %v", err)
	}
	if !strings.Contains(sqlPG, `WHERE amount >= 100 AND status = 'paid' ORDER BY id DESC LIMIT 50`) || !strings.Contains(sqlPG, "amount") || !strings.Contains(sqlPG, "orders") {
		t.Fatalf("生成 PG SQL 不符预期: %s", sqlPG)
	}

	// 2. MSSQL 应自动改用 SELECT TOP N
	sqlMS, err := BuildExportSQL(ExportRequest{
		Schema: "dbo",
		Table:  "orders",
		Limit:  20,
	}, core.DialectSQLServer)
	if err != nil {
		t.Fatalf("BuildExportSQL MSSQL 失败: %v", err)
	}
	if !strings.HasPrefix(sqlMS, "SELECT TOP 20 * FROM dbo.orders") {
		t.Fatalf("生成 MSSQL SQL 不符预期: %s", sqlMS)
	}

	// 3. Oracle/DM8 应自动改用 FETCH FIRST N ROWS ONLY
	sqlOra, err := BuildExportSQL(ExportRequest{
		Table: "orders",
		Limit: 10,
	}, core.DialectDM)
	if err != nil || !strings.HasSuffix(sqlOra, "FETCH FIRST 10 ROWS ONLY") {
		t.Fatalf("生成 DM8 SQL 不符预期: sql=%s err=%v", sqlOra, err)
	}

	// 4. 分号与注释注入应拦截，但引号内分号应放行
	if _, err := BuildExportSQL(ExportRequest{Table: "orders", WhereClause: "1=1; DROP TABLE orders"}, core.DialectMySQL); err == nil {
		t.Fatalf("未拦截 WHERE 分号多语句注入")
	}
	if _, err := BuildExportSQL(ExportRequest{Table: "orders", WhereClause: "note = 'a;b'"}, core.DialectMySQL); err != nil {
		t.Fatalf("误拦截单引号内的合法分号: %v", err)
	}
}

func TestXLSXMultiSheetAndLocalUploadsAndPartialImport(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 构造项目 upload 目录并注入 DBSTUDIO_UPLOAD_DIR，同时验证路径穿越防护
	projectUploadDir := filepath.Join(tmp, "project-upload")
	if err := os.MkdirAll(filepath.Join(projectUploadDir, "batch1"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBSTUDIO_UPLOAD_DIR", projectUploadDir)

	// 手工写入一个含 2 个 Sheet、sharedStrings、稀疏列与日期序列值的标准 .xlsx 文件
	xlsxPath := filepath.Join(projectUploadDir, "batch1", "sales.xlsx")
	createTestMultiSheetXLSX(t, xlsxPath)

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

	// 1. 扫描本地 upload 目录应发现 batch1/sales.xlsx
	localRes := svc.ListLocalUploads("import")
	var found *LocalUploadFile
	for i := range localRes.Files {
		if localRes.Files[i].Filename == "sales.xlsx" {
			found = &localRes.Files[i]
			break
		}
	}
	if found == nil || found.Format != "xlsx" || found.RelPath != "batch1/sales.xlsx" {
		t.Fatalf("未扫描到项目 upload 目录中的 sales.xlsx: %+v", localRes)
	}

	// 路径穿越尝试必须被拒绝
	badID := "local:0:" + base64.RawURLEncoding.EncodeToString([]byte("../../etc/passwd"))
	if _, err := svc.resolveUploadPath(badID); err == nil {
		t.Fatalf("路径穿越 upload_id 未被拦截")
	}

	// 2. 准备目标 SQLite 表（含额外批次常量列 batch_tag 与可空 remark）
	dbPath := filepath.Join(tmp, "target.db")
	connProf, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "Tgt", Driver: core.DialectSQLite, FilePath: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	openSess, err := sessions.Open(ctx, session.OpenOptions{ConnID: connProf.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatal(err)
	}
	_ = sessions.WithConn(ctx, openSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		_, e := conn.ExecPlain(ctx, `CREATE TABLE orders_imp (
			id INTEGER PRIMARY KEY,
			customer TEXT NOT NULL,
			amount REAL,
			order_date TEXT,
			remark TEXT,
			batch_tag TEXT NOT NULL
		)`)
		if e != nil {
			t.Fatal(e)
		}
		return nil
	})
	sessions.Close(ctx, openSess.SessionID)

	// 3. 预检第二个工作表 OrdersSheet，应识别双 Sheet、日期还原与目标列元数据
	prev, err := svc.PreviewImport(ctx, found.UploadID, found.Filename, "xlsx", "OrdersSheet", connProf.ConnID, "", "", "orders_imp")
	if err != nil {
		t.Fatalf("预检多 Sheet XLSX 失败: %v", err)
	}
	if len(prev.Sheets) != 2 || prev.SelectedSheet != "OrdersSheet" || prev.EstimatedRows != 4 || len(prev.TargetColumns) != 6 {
		t.Fatalf("XLSX 预检元信息不符预期: sheets=%v sel=%q est=%d tgtCols=%d", prev.Sheets, prev.SelectedSheet, prev.EstimatedRows, len(prev.TargetColumns))
	}
	if prev.SampleRows[0][3] != "2026-01-01" {
		t.Fatalf("Excel 序列日期未还原为 2026-01-01，实际 %q", prev.SampleRows[0][3])
	}

	// 4. 部分导入：筛选 amount >= 200 且 customer 不含 test，从第 1 行起最多导 2 行，附加固定常量 batch_tag = 'B2026'
	impJob, err := svc.StartImport(ImportRequest{
		UploadID: found.UploadID,
		Format:   "xlsx",
		Sheet:    "OrdersSheet",
		ConnID:   connProf.ConnID,
		Table:    "orders_imp",
		Mappings: []ColumnMapping{
			{Mode: "column", SourceColumn: "id", TargetColumn: "id", NullIfEmpty: true},
			{Mode: "column", SourceColumn: "customer", TargetColumn: "customer", NullIfEmpty: true},
			{Mode: "column", SourceColumn: "amount", TargetColumn: "amount", NullIfEmpty: true},
			{Mode: "column", SourceColumn: "order_date", TargetColumn: "order_date", NullIfEmpty: true},
			{Mode: "column", SourceColumn: "remark", TargetColumn: "remark", NullIfEmpty: true},
			{Mode: "constant", TargetColumn: "batch_tag", ConstantValue: "B2026"},
			{Mode: "skip", SourceColumn: "ignored_col", TargetColumn: ""},
		},
		StartRow:    1,
		MaxRows:     2,
		FilterLogic: "and",
		Filters: []ImportRowFilter{
			{SourceColumn: "amount", Operator: "gte", Value: "200"},
			{SourceColumn: "customer", Operator: "not_contains", Value: "test"},
		},
	})
	if err != nil {
		t.Fatalf("提交部分导入任务失败: %v", err)
	}
	rec := waitJobDone(t, jm, impJob.ID)
	if rec.Status != job.StatusCompleted || rec.RowsDone != 2 {
		t.Fatalf("部分导入结果不符预期（期望写入 2 行）: %+v", rec)
	}

	// 5. 部分导出（列裁剪 + WHERE + LIMIT）并验证导出结果行数与列数
	expJob, err := svc.StartExport(ExportRequest{
		ConnID:      connProf.ConnID,
		Table:       "orders_imp",
		Columns:     []string{"customer", "batch_tag"},
		WhereClause: "batch_tag = 'B2026'",
		OrderBy:     "id ASC",
		Limit:       1,
		Format:      "xlsx",
	})
	if err != nil {
		t.Fatalf("提交部分导出失败: %v", err)
	}
	expRec := waitJobDone(t, jm, expJob.ID)
	if expRec.Status != job.StatusCompleted || expRec.RowsDone != 1 {
		t.Fatalf("部分导出异常: %+v", expRec)
	}
	expPath, _, _ := jm.ArtifactInfo(expJob.ID)
	wb, err := OpenXLSX(expPath)
	if err != nil {
		t.Fatalf("用 XLSXReader 回读刚导出的 XLSX 失败: %v", err)
	}
	defer func() { _ = wb.Close() }()
	var rowsRead [][]string
	_, err = wb.StreamSheet("", func(row []string) error {
		rowsRead = append(rowsRead, row)
		return nil
	})
	if err != nil || len(rowsRead) != 2 || len(rowsRead[0]) != 2 || rowsRead[1][1] != "B2026" {
		t.Fatalf("导出的 XLSX 回读内容不符预期: rows=%+v err=%v", rowsRead, err)
	}
}

func TestBatchImportForeignKeyTopoOrder(t *testing.T) {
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

	dbPath := filepath.Join(tmp, "fk.db")
	connProf, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "FKDB", Driver: core.DialectSQLite, FilePath: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	openSess, err := sessions.Open(ctx, session.OpenOptions{ConnID: connProf.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatal(err)
	}
	_ = sessions.WithConn(ctx, openSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, st := range []string{
			`PRAGMA foreign_keys = ON`,
			`CREATE TABLE departments (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
			`CREATE TABLE employees (id INTEGER PRIMARY KEY, dept_id INTEGER NOT NULL REFERENCES departments(id), name TEXT NOT NULL)`,
			`CREATE TABLE tasks (id INTEGER PRIMARY KEY, emp_id INTEGER NOT NULL REFERENCES employees(id), title TEXT NOT NULL)`,
			// 预置旧数据以验证 TruncateFirst 逆序清空不会撞外键
			`INSERT INTO departments VALUES (99, '旧部门')`,
			`INSERT INTO employees VALUES (99, 99, '旧员工')`,
			`INSERT INTO tasks VALUES (99, 99, '旧任务')`,
		} {
			if _, e := conn.ExecPlain(ctx, st); e != nil {
				t.Fatalf("初始化外键库失败 (%s): %v", st, e)
			}
		}
		return nil
	})
	sessions.Close(ctx, openSess.SessionID)

	// 1. 故意以「孙表 → 子表 → 父表」最差逆序调用 PlanImportOrder
	plan, err := svc.PlanImportOrder(ctx, connProf.ConnID, "", "", []string{"tasks", "employees", "departments"})
	if err != nil {
		t.Fatalf("PlanImportOrder 失败: %v", err)
	}
	if len(plan.OrderedTables) != 3 ||
		plan.OrderedTables[0] != "departments" ||
		plan.OrderedTables[1] != "employees" ||
		plan.OrderedTables[2] != "tasks" ||
		len(plan.Edges) != 2 {
		t.Fatalf("外键拓扑规划结果不符预期: %+v", plan)
	}

	// 2. 上传 3 份 CSV 并以逆序提交 StartBatchImport（开启 AutoOrderFK + TruncateFirst）
	upDept, _, _, _ := svc.SaveUpload("departments.csv", strings.NewReader("id,name\n1,研发部\n2,产品部\n"))
	upEmp, _, _, _ := svc.SaveUpload("employees.csv", strings.NewReader("id,dept_id,name\n10,1,张三\n11,2,李四\n"))
	upTask, _, _, _ := svc.SaveUpload("tasks.csv", strings.NewReader("id,emp_id,title\n100,10,实现拓扑排序\n101,11,验收交互\n"))

	batchJob, err := svc.StartBatchImport(BatchImportRequest{
		ConnID:        connProf.ConnID,
		AutoOrderFK:   true,
		TruncateFirst: true,
		Items: []BatchImportItem{
			{UploadID: upTask, Format: "csv", Table: "tasks"},
			{UploadID: upEmp, Format: "csv", Table: "employees"},
			{UploadID: upDept, Format: "csv", Table: "departments"},
		},
	})
	if err != nil {
		t.Fatalf("提交批量导入失败: %v", err)
	}
	rec := waitJobDone(t, jm, batchJob.ID)
	if rec.Status != job.StatusCompleted || rec.RowsDone != 6 || rec.TablesDone != 3 {
		t.Fatalf("批量外键拓扑导入失败: %+v", rec)
	}

	// 3. 顺带验证目录速查 Browse 接口与缓存
	browseRes, err := cat.Browse(ctx, catalog.BrowseRequest{
		ConnID: connProf.ConnID,
		Table:  "employees",
	})
	if err != nil || len(browseRes.Tables) < 3 || len(browseRes.Columns) != 3 {
		t.Fatalf("Catalog Browse 返回不符预期: %+v err=%v", browseRes, err)
	}
}

func createTestMultiSheetXLSX(t *testing.T, outPath string) {
	t.Helper()
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zw := zip.NewWriter(f)
	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
</Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>
  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
  <Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Summary" sheetId="1" r:id="rId1"/>
    <sheet name="OrdersSheet" sheetId="2" r:id="rId2"/>
  </sheets>
</workbook>`,
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="5" uniqueCount="5">
  <si><t>Alice</t></si>
  <si><t>test_user</t></si>
  <si><t>Bob</t></si>
  <si><t>Charlie</t></si>
  <si><r><t>重要</t></r><r><t>客户</t></r></si>
</sst>`,
		"xl/styles.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <cellXfs count="2">
    <xf numFmtId="0"/>
    <xf numFmtId="14"/>
  </cellXfs>
</styleSheet>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1"><c r="A1" t="inlineStr"><is><t>note</t></is></c></row>
  <row r="2"><c r="A2" t="inlineStr"><is><t>hello</t></is></c></row>
</sheetData></worksheet>`,
		// Excel 序列日期 46023 = 2026-01-01
		"xl/worksheets/sheet2.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
  <row r="1">
    <c r="A1" t="inlineStr"><is><t>id</t></is></c>
    <c r="B1" t="inlineStr"><is><t>customer</t></is></c>
    <c r="C1" t="inlineStr"><is><t>amount</t></is></c>
    <c r="D1" t="inlineStr"><is><t>order_date</t></is></c>
    <c r="E1" t="inlineStr"><is><t>remark</t></is></c>
    <c r="F1" t="inlineStr"><is><t>ignored_col</t></is></c>
  </row>
  <row r="2">
    <c r="A2"><v>1</v></c>
    <c r="B2" t="s"><v>0</v></c>
    <c r="C2"><v>350.5</v></c>
    <c r="D2" s="1"><v>46023</v></c>
    <c r="E2" t="s"><v>4</v></c>
    <c r="F2" t="inlineStr"><is><t>x</t></is></c>
  </row>
  <row r="3">
    <c r="A3"><v>2</v></c>
    <c r="B3" t="s"><v>1</v></c>
    <c r="C3"><v>500</v></c>
    <c r="D3" s="1"><v>46024</v></c>
  </row>
  <row r="4">
    <c r="A4"><v>3</v></c>
    <c r="B4" t="s"><v>2</v></c>
    <c r="C4"><v>120</v></c>
    <c r="D4" s="1"><v>46025</v></c>
  </row>
  <row r="5">
    <c r="A5"><v>4</v></c>
    <c r="B5" t="s"><v>3</v></c>
    <c r="C5"><v>880</v></c>
    <c r="D5" s="1"><v>46026</v></c>
    <c r="F5" t="inlineStr"><is><t>skip_me</t></is></c>
  </row>
</sheetData></worksheet>`,
	}
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
