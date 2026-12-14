package compare

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func boolPtr(v bool) *bool { return &v }

func TestHeterogeneousSemanticValueEquality(t *testing.T) {
	// 1. MSSQL datetimeoffset(7) +08:00 vs KingbaseES timestamptz(6) UTC -> 默认 microsecond 精度应同时兼容截断与四舍五入
	mssqlTS := core.TemporalValueOf("2026-12-03 10:00:00.1234567 +08:00", "timestamptz", 0)
	kbTS := core.TemporalValueOf("2026-12-03T02:00:00.123456Z", "timestamptz", 0)
	kbTSRounded := core.TemporalValueOf("2026-12-03 10:00:00.123457+08", "timestamptz", 0)
	kbPGText := core.TextValue("2026-12-03 02:00:00.123456+00")

	if !valuesEqualWithOptions(mssqlTS, kbTS, CompareOptions{}) {
		t.Fatalf("默认微秒精度下 MSSQL datetimeoffset(7)+08:00 与 Kingbase 截断 timestamptz(6) UTC 应相等")
	}
	if !valuesEqualWithOptions(mssqlTS, kbTSRounded, CompareOptions{}) {
		t.Fatalf("默认微秒精度下 MSSQL datetimeoffset(7) .1234567 与 Kingbase 四舍五入 .123457 应相等")
	}
	// 公元 1 年历史 LMT 秒级时区偏移（如 PG/Kingbase Asia/Shanghai +07:36:42 vs MSSQL 0001-01-01T00:00:00Z）
	if !valuesEqualWithOptions(
		core.TemporalValueOf("0001-01-01T00:00:00Z", "timestamptz", 0),
		core.TemporalValueOf("0001-01-01 07:36:42+07:36:42", "timestamptz", 0),
		CompareOptions{},
	) {
		t.Fatalf("历史 LMT 秒级时区偏移 (+07:36:42) 与 UTC 零点应语义等价")
	}
	if !valuesEqualWithOptions(mssqlTS, kbPGText, CompareOptions{TemporalPrecision: "microsecond"}) {
		t.Fatalf("跨 Temporal 与文本时间串在微秒精度下应相等")
	}
	if valuesEqualWithOptions(mssqlTS, kbTS, CompareOptions{TemporalPrecision: "exact"}) {
		t.Fatalf("exact 精确模式下 7 位小数与 6 位小数不应相等")
	}
	if valuesEqualWithOptions(mssqlTS, kbTS, CompareOptions{TemporalSemanticEqual: boolPtr(false)}) {
		t.Fatalf("关闭时间语义等价后不同格式原文不应相等")
	}

	// 秒级截断精度验证
	t1 := core.TemporalValueOf("2026-12-03 10:00:00.999", "timestamp", 0)
	t2 := core.TemporalValueOf("2026-12-03 10:00:00.001", "timestamp", 0)
	if !valuesEqualWithOptions(t1, t2, CompareOptions{TemporalPrecision: "second"}) {
		t.Fatalf("second 精度截断应判等")
	}
	if valuesEqualWithOptions(t1, t2, CompareOptions{TemporalPrecision: "millisecond"}) {
		t.Fatalf("millisecond 精度下 .999 与 .001 不应判等")
	}

	// 2. TreatEmptyAsNull（Kingbase Oracle 模式 / Oracle / DM8）
	if valuesEqualWithOptions(core.TextValue(""), core.NullValue(), CompareOptions{}) {
		t.Fatalf("未开启 treat_empty_as_null 时空串与 NULL 不应相等")
	}
	if !valuesEqualWithOptions(core.TextValue(""), core.NullValue(), CompareOptions{TreatEmptyAsNull: true}) {
		t.Fatalf("开启 treat_empty_as_null 后空串与 NULL 应相等")
	}

	// 3. 换行符与尾部空白容错
	if !valuesEqualWithOptions(core.TextValue("line1\r\nline2"), core.TextValue("line1\nline2"), CompareOptions{NormalizeLineEndings: true}) {
		t.Fatalf("开启 normalize_line_endings 后 CRLF 与 LF 应相等")
	}
	if !valuesEqualWithOptions(core.TextValue("abc   "), core.TextValue("abc"), CompareOptions{TrimTrailingSpaces: true}) {
		t.Fatalf("开启 trim_trailing_spaces 后尾随空格应忽略")
	}
}

func TestProductionIncrementalCutoverEndToEnd(t *testing.T) {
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
	pipeSvc := pipeline.NewService(sessions, cat, jm, tmp)
	cmpSvc := NewService(sessions, cat, jm)
	cmpSvc.SetPipeline(pipeSvc)

	srcConn, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "OldOA", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "src.db")})
	if err != nil {
		t.Fatal(err)
	}
	dstConn, err := store.SaveConnection(ctx, core.ConnectionProfile{Name: "NewOA", Driver: core.DialectSQLite, FilePath: filepath.Join(tmp, "dst.db")})
	if err != nil {
		t.Fatal(err)
	}

	execAll := func(connID string, stmts []string) {
		openRes, oErr := sessions.Open(ctx, session.OpenOptions{ConnID: connID, Mode: session.ModeEphemeral})
		if oErr != nil {
			t.Fatal(oErr)
		}
		defer sessions.Close(ctx, openRes.SessionID)
		_ = sessions.WithConn(ctx, openRes.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
			for _, st := range stmts {
				if _, e := c.ExecPlain(ctx, st); e != nil {
					t.Fatalf("SQL 初始化失败 (%s): %v", st, e)
				}
			}
			return nil
		})
	}

	ddl := []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE Security (id INTEGER PRIMARY KEY, role_name TEXT NOT NULL)`,
		`CREATE TABLE WorkOrders (id INTEGER PRIMARY KEY, title TEXT NOT NULL, status TEXT, remark TEXT, update_time TEXT)`,
		`CREATE TABLE Attachments (id INTEGER PRIMARY KEY, file_path TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE Departments (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES Departments(id), name TEXT NOT NULL)`,
	}
	execAll(srcConn.ConnID, append(ddl,
		`INSERT INTO Security VALUES (1, 'old_admin')`,
		// id=1 状态改为 approved；id=2 仅 update_time 变化应被 ignore_columns 忽略；id=3 是新单据
		`INSERT INTO WorkOrders VALUES (1, '请假单', 'approved', '', '2026-12-03 10:00:00')`,
		`INSERT INTO WorkOrders VALUES (2, '报销单', 'pending', '', '2026-12-08 09:00:00')`,
		`INSERT INTO WorkOrders VALUES (3, '采购单', 'open', NULL, '2026-12-09 12:00:00')`,
		// 老附件 id=10 在源库是反斜杠，目标库已转为正斜杠，变换后比对应 0 假 UPDATE；id=11 是增量新附件
		`INSERT INTO Attachments VALUES (10, 'uploads\2026\old.pdf', '2026-12-01')`,
		`INSERT INTO Attachments VALUES (11, 'uploads\2026\new.pdf', '2026-12-05')`,
		// 树形自引用：故意让子部门 id=1 的 parent_id 指向 id=2（排序后 id=1 会排在 id=2 之前，验证多轮收敛！）
		`INSERT INTO Departments VALUES (2, NULL, '总公司')`,
		`INSERT INTO Departments VALUES (1, 2, '研发部')`,
	))
	execAll(dstConn.ConnID, append(ddl,
		`INSERT INTO Security VALUES (1, 'new_rbac_admin')`,
		// 目标库并行期：id=1 仍是 pending；id=2 remark=NULL（与源库 '' 在 TreatEmptyAsNull 下等价）；id=999 是并行期新系统新增单据，绝对不能删！
		`INSERT INTO WorkOrders VALUES (1, '请假单', 'pending', NULL, '2026-12-03 10:00:00')`,
		`INSERT INTO WorkOrders VALUES (2, '报销单', 'pending', NULL, '2026-12-03 08:00:00')`,
		`INSERT INTO WorkOrders VALUES (999, '新系统并行单据', 'open', NULL, '2026-12-09 18:00:00')`,
		`INSERT INTO Attachments VALUES (10, 'uploads/2026/old.pdf', '2026-12-01')`,
	))

	opts := CompareOptions{
		TreatEmptyAsNull:             true,
		ApplyTransformsBeforeCompare: true,
	}
	rules := []TableSyncRule{
		{Table: "Security", SyncMode: "skip"},
		{Table: "WorkOrders", SyncMode: "upsert", IgnoreColumns: []string{"update_time"}},
		{Table: "Attachments", SyncMode: "insert_only", SourceWhere: "created_at >= '2026-12-01'"},
		{Table: "Departments", SyncMode: "upsert"},
	}
	transforms := []pipeline.ColumnTransformRule{
		{Table: "*", Column: "file_path", Op: "replace", From: `\`, To: `/`},
	}

	// 1. 第 1 步：只读增量比对验证
	rep, err := cmpSvc.CompareData(ctx, DataCompareRequest{
		Source:     EndpointRef{ConnID: srcConn.ConnID},
		Target:     EndpointRef{ConnID: dstConn.ConnID},
		Options:    opts,
		TableRules: rules,
		Transforms: transforms,
	})
	if err != nil {
		t.Fatalf("CompareData 失败: %v", err)
	}
	byTbl := make(map[string]DataTableDiff, len(rep.Tables))
	for _, td := range rep.Tables {
		byTbl[td.Table] = td
	}
	if byTbl["Security"].SkippedReason == "" {
		t.Fatalf("Security 应按策略跳过: %+v", byTbl["Security"])
	}
	if byTbl["WorkOrders"].InsertCount != 1 || byTbl["WorkOrders"].UpdateCount != 1 || byTbl["WorkOrders"].TargetOnlyRetained != 1 {
		t.Fatalf("WorkOrders 增量差异不符预期（期望 ins=1 upd=1 retained=1，忽略 id=2 update_time 假差异）: %+v", byTbl["WorkOrders"])
	}
	if byTbl["Attachments"].InsertCount != 1 || byTbl["Attachments"].UpdateCount != 0 {
		t.Fatalf("Attachments 比对前变换后应为 ins=1 upd=0（无反斜杠假差异）: %+v", byTbl["Attachments"])
	}

	// 2. 第 2 步：导出全量差异复核表 (.xlsx)
	expJob, err := cmpSvc.StartDataDiffExportJob(DataDiffExportRequest{
		Source:     EndpointRef{ConnID: srcConn.ConnID},
		Target:     EndpointRef{ConnID: dstConn.ConnID},
		Options:    opts,
		TableRules: rules,
		Transforms: transforms,
		Format:     "xlsx",
	})
	if err != nil {
		t.Fatalf("提交差异复核表导出失败: %v", err)
	}
	expRec := waitJobFinished(t, jm, expJob.ID)
	if expRec.Status != job.StatusCompleted || expRec.RowsDone < 5 {
		t.Fatalf("差异复核表导出异常: %+v", expRec)
	}

	// 3. 第 3 步：执行增量同步（开启同步前自动 .dbbak 备份 + 后置 VACUUM 钩子）
	syncJob, err := cmpSvc.StartDataSyncJob(DataSyncRequest{
		Source:           EndpointRef{ConnID: srcConn.ConnID},
		Target:           EndpointRef{ConnID: dstConn.ConnID},
		IncludeInsert:    true,
		IncludeUpdate:    true,
		IncludeDelete:    false,
		Options:          opts,
		TableRules:       rules,
		Transforms:       transforms,
		BackupBeforeSync: true,
		PostSQL:          "VACUUM;",
	})
	if err != nil {
		t.Fatalf("提交增量同步任务失败: %v", err)
	}
	syncRec := waitJobFinished(t, jm, syncJob.ID)
	if syncRec.Status != job.StatusCompleted {
		t.Fatalf("增量同步任务未成功: %+v", syncRec)
	}
	if syncRec.AuditSummary == nil || syncRec.AuditSummary.BackupArtifact == "" || len(syncRec.AuditSummary.PostSQL) != 1 || syncRec.AuditSummary.PostSQL[0].Status != "ok" {
		t.Fatalf("审计摘要或前置备份/后置 VACUUM 异常: %+v", syncRec.AuditSummary)
	}

	// 4. 严格校验目标库最终数据状态
	openDst, err := sessions.Open(ctx, session.OpenOptions{ConnID: dstConn.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Close(ctx, openDst.SessionID)
	queryScalar := func(sql string) string {
		var out string
		_ = sessions.WithConn(ctx, openDst.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
			cur, qErr := c.Query(ctx, sql)
			if qErr != nil {
				t.Fatalf("查询目标库失败 (%s): %v", sql, qErr)
			}
			defer func() { _ = cur.Close() }()
			rows, _, _ := cur.NextChunk(ctx, 1)
			if len(rows) > 0 {
				out = pipeline.FormatValuePlainText(rows[0][0])
			}
			return nil
		})
		return out
	}

	if got := queryScalar("SELECT role_name FROM Security WHERE id = 1"); got != "new_rbac_admin" {
		t.Fatalf("锁定跳过表 Security 被意外修改: %q", got)
	}
	if got := queryScalar("SELECT status FROM WorkOrders WHERE id = 1"); got != "approved" {
		t.Fatalf("WorkOrders id=1 未更新为 approved: %q", got)
	}
	if got := queryScalar("SELECT title FROM WorkOrders WHERE id = 999"); got != "新系统并行单据" {
		t.Fatalf("并行期目标库独有单据 id=999 被误删: %q", got)
	}
	if got := queryScalar("SELECT file_path FROM Attachments WHERE id = 11"); got != "uploads/2026/new.pdf" {
		t.Fatalf("新附件写入路径未完成反斜杠转正斜杠变换: %q", got)
	}
	if got := queryScalar("SELECT COUNT(*) FROM Departments"); got != "2" {
		t.Fatalf("自引用外键树形表 Departments 应写入 2 行，实际 %q", got)
	}
}

func waitJobFinished(t *testing.T, jm *job.Manager, id string) job.Record {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if rec, ok := jm.Get(id); ok && (rec.Status == job.StatusCompleted || rec.Status == job.StatusFailed || rec.Status == job.StatusCancelled) {
			return rec
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待任务 %s 完成超时", id)
	return job.Record{}
}
