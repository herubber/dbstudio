package compare

import (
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
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

type testCompareHarness struct {
	ctx      context.Context
	tmp      string
	store    *storage.Store
	sessions *session.Manager
	cat      *catalog.Service
	jobs     *job.Manager
	pipe     *pipeline.Service
	cmp      *Service
}

func newTestCompareHarness(t *testing.T) *testCompareHarness {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()

	store, err := storage.Open(filepath.Join(tmp, "cfg"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, store, 0)
	t.Cleanup(func() { sessions.CloseAll(context.Background()) })

	cat := catalog.NewService(sessions)
	jobs := job.NewManager(filepath.Join(tmp, "jobs"))
	t.Cleanup(func() { jobs.Shutdown() })

	pipe := pipeline.NewService(sessions, cat, jobs, filepath.Join(tmp, "pipe"))
	cmp := NewService(sessions, cat, jobs)
	cmp.SetPipeline(pipe)
	cmp.SetStore(store)

	return &testCompareHarness{
		ctx:      ctx,
		tmp:      tmp,
		store:    store,
		sessions: sessions,
		cat:      cat,
		jobs:     jobs,
		pipe:     pipe,
		cmp:      cmp,
	}
}

func (h *testCompareHarness) addSQLiteDB(t *testing.T, name string, initStmts ...string) string {
	t.Helper()
	dbPath := filepath.Join(h.tmp, name+".sqlite")
	prof, err := h.store.SaveConnection(h.ctx, core.ConnectionProfile{
		Name:     name,
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := h.sessions.Open(h.ctx, session.OpenOptions{ConnID: prof.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatal(err)
	}
	defer h.sessions.Close(h.ctx, sess.SessionID)

	if err := h.sessions.WithConn(h.ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, sqlText := range initStmts {
			if _, e := conn.ExecPlain(h.ctx, sqlText); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("初始化库 %s 失败: %v", name, err)
	}
	return prof.ConnID
}

func (h *testCompareHarness) queryRows(t *testing.T, connID, sqlText string) [][]string {
	t.Helper()
	sess, err := h.sessions.Open(h.ctx, session.OpenOptions{ConnID: connID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatal(err)
	}
	defer h.sessions.Close(h.ctx, sess.SessionID)

	var out [][]string
	if err := h.sessions.WithConn(h.ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, qErr := conn.Query(h.ctx, sqlText)
		if qErr != nil {
			return qErr
		}
		defer func() { _ = cur.Close() }()
		for {
			chunk, more, nErr := cur.NextChunk(h.ctx, 100)
			if nErr != nil {
				return nErr
			}
			for _, row := range chunk {
				line := make([]string, len(row))
				for i, v := range row {
					line[i] = v.DisplayString()
				}
				out = append(out, line)
			}
			if !more {
				return nil
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (h *testCompareHarness) waitJobArtifact(t *testing.T, jobID string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		rec, ok := h.jobs.Get(jobID)
		if !ok {
			t.Fatalf("任务 %s 丢失", jobID)
		}
		if rec.Status == job.StatusCompleted {
			p, _, has := h.jobs.ArtifactInfo(jobID)
			if !has {
				t.Fatalf("任务 %s 未产出文件", jobID)
			}
			return p
		}
		if rec.Status == job.StatusFailed {
			t.Fatalf("任务 %s 失败: %s", jobID, rec.ErrorMessage)
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("等待任务 %s 超时", jobID)
	return ""
}

// TestUnifiedCompare_FileToDB_FilterAndCustomMatchKey 验证：
// CSV 文件通过可视化条件筛选 + 自定义业务键 (match_keys) 与目标库比对，精准识别新增/变更/目标独有
func TestUnifiedCompare_FileToDB_FilterAndCustomMatchKey(t *testing.T) {
	h := newTestCompareHarness(t)
	dstConn := h.addSQLiteDB(t, "dst_orders",
		`CREATE TABLE orders (code TEXT, title TEXT, amount INTEGER, status TEXT)`,
		`INSERT INTO orders VALUES ('ORD-1', '旧标题', 100, 'active')`,
		`INSERT INTO orders VALUES ('ORD-2', '未变化', 200, 'active')`,
		`INSERT INTO orders VALUES ('ORD-9', '目标库独有', 999, 'active')`,
	)

	csvContent := "code,title,amount,status\n" +
		"ORD-1,新标题,150,active\n" +
		"ORD-2,未变化,200,active\n" +
		"ORD-3,文件新增,300,active\n" +
		"ORD-4,被条件过滤,400,draft\n"
	upID, _, _, err := h.pipe.SaveUpload("orders.csv", strings.NewReader(csvContent))
	if err != nil {
		t.Fatal(err)
	}

	rep, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{
			Kind:        "file",
			UploadID:    upID,
			Format:      "csv",
			TargetTable: "orders",
			FilterLogic: "and",
			Filters: []pipeline.ImportRowFilter{
				{SourceColumn: "status", Operator: "eq", Value: "active"},
			},
		},
		Target: EndpointRef{Kind: "database", ConnID: dstConn},
		TableRules: []TableSyncRule{
			{Table: "orders", MatchKeys: []string{"code"}},
		},
	})
	if err != nil {
		t.Fatalf("文件比对失败: %v", err)
	}
	if len(rep.Tables) != 1 {
		t.Fatalf("预期 1 张表，实际 %d", len(rep.Tables))
	}
	tb := rep.Tables[0]
	if tb.SkippedReason != "" {
		t.Fatalf("不应跳过: %s", tb.SkippedReason)
	}
	if tb.IdenticalRows != 1 || tb.InsertCount != 1 || tb.UpdateCount != 1 || tb.DeleteCount != 1 {
		t.Fatalf("文件比对计数异常: identical=%d ins=%d upd=%d del=%d", tb.IdenticalRows, tb.InsertCount, tb.UpdateCount, tb.DeleteCount)
	}
}

// TestUnifiedCompare_DBBakToDB_And_DBBakToDBBak 验证 .dbbak ↔ 数据库与 .dbbak ↔ .dbbak 只读比对
func TestUnifiedCompare_DBBakToDB_And_DBBakToDBBak(t *testing.T) {
	h := newTestCompareHarness(t)
	dbConn := h.addSQLiteDB(t, "bak_src",
		`CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT, qty INTEGER)`,
		`INSERT INTO items VALUES (1, 'A', 10), (2, 'B', 20)`,
	)

	// 导出 T0 备份
	bak0Job, err := h.pipe.StartBackup(pipeline.BackupRequest{ConnID: dbConn})
	if err != nil {
		t.Fatal(err)
	}
	bak0Path := h.waitJobArtifact(t, bak0Job.ID)
	f0, _ := os.Open(bak0Path)
	up0, _, _, err := h.pipe.SaveUpload("t0.dbbak", f0)
	_ = f0.Close()
	if err != nil {
		t.Fatal(err)
	}

	// 修改目标库为 T1 状态
	sess, _ := h.sessions.Open(h.ctx, session.OpenOptions{ConnID: dbConn, Mode: session.ModeEphemeral})
	_ = h.sessions.WithConn(h.ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		_, _ = conn.ExecPlain(h.ctx, `UPDATE items SET qty = 25 WHERE id = 2`)
		_, _ = conn.ExecPlain(h.ctx, `INSERT INTO items VALUES (3, 'C', 30)`)
		return nil
	})
	h.sessions.Close(h.ctx, sess.SessionID)

	// 导出 T1 备份
	bak1Job, err := h.pipe.StartBackup(pipeline.BackupRequest{ConnID: dbConn})
	if err != nil {
		t.Fatal(err)
	}
	bak1Path := h.waitJobArtifact(t, bak1Job.ID)
	f1, _ := os.Open(bak1Path)
	up1, _, _, err := h.pipe.SaveUpload("t1.dbbak", f1)
	_ = f1.Close()
	if err != nil {
		t.Fatal(err)
	}

	// 1) .dbbak(T0) → 实时库(T1)
	rep1, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "dbbak", UploadID: up0},
		Target: EndpointRef{Kind: "database", ConnID: dbConn},
	})
	if err != nil {
		t.Fatalf(".dbbak → DB 比对失败: %v", err)
	}
	if rep1.TargetReadOnly {
		t.Fatalf("目标为数据库时 TargetReadOnly 应为 false")
	}
	if rep1.TotalInsert != 0 || rep1.TotalUpdate != 1 || rep1.TotalDelete != 1 {
		t.Fatalf(".dbbak(T0)→DB(T1) 统计错误: +%d ~%d -%d", rep1.TotalInsert, rep1.TotalUpdate, rep1.TotalDelete)
	}

	// 2) .dbbak(T0) ↔ .dbbak(T1) 只读比对
	rep2, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "dbbak", UploadID: up0},
		Target: EndpointRef{Kind: "dbbak", UploadID: up1},
	})
	if err != nil {
		t.Fatalf(".dbbak ↔ .dbbak 比对失败: %v", err)
	}
	if !rep2.TargetReadOnly {
		t.Fatalf("目标为 .dbbak 时 TargetReadOnly 必须为 true")
	}
	if rep2.TotalInsert != 0 || rep2.TotalUpdate != 1 || rep2.TotalDelete != 1 {
		t.Fatalf(".dbbak↔.dbbak 统计错误: +%d ~%d -%d", rep2.TotalInsert, rep2.TotalUpdate, rep2.TotalDelete)
	}

	// 3) 校验不能写入 .dbbak 目标端
	if _, wErr := h.cmp.StartDataSyncJob(DataSyncRequest{
		Source:        EndpointRef{Kind: "dbbak", UploadID: up0},
		Target:        EndpointRef{Kind: "dbbak", UploadID: up1},
		Tables:        []string{"items"},
		IncludeInsert: true,
	}); wErr == nil {
		t.Fatalf("向只读 .dbbak 目标发起写入同步应返回错误")
	}
}

// TestDataRowPatch_PreviewApplyAndUndo 验证可视化逐行勾选 + 手工改值 + 字段三向裁决 + 精准执行 + 逆向回滚 Undo SQL 完整闭环
func TestDataRowPatch_PreviewApplyAndUndo(t *testing.T) {
	h := newTestCompareHarness(t)
	dstConn := h.addSQLiteDB(t, "patch_dst",
		`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT, role TEXT, note TEXT)`,
		`INSERT INTO users VALUES (1, 'Alice', 'admin', '目标保留备注')`,
		`INSERT INTO users VALUES (2, 'Bob', 'user', '保留不动')`,
		`INSERT INTO users VALUES (9, 'OldGhost', 'guest', '勾选删除我')`,
		`INSERT INTO users VALUES (10, 'KeepMe', 'vip', '未勾选不可删')`,
	)

	// 模拟用户在差异网格中的精确裁决：
	// - id=3 新增，且手工把 role 改为 'editor'；
	// - id=1 变更，但仅更新 name='Alice_Edited'，选择保留目标原值 note（不放在 changed_columns 中）；
	// - id=9 目标独有，但用户单独勾选执行 DELETE；
	// - id=2、id=10 未勾选，不提交
	patchReq := DataRowPatchRequest{
		Target:           EndpointRef{Kind: "database", ConnID: dstConn},
		BackupBeforeSync: true,
		Tables: []DataTablePatch{
			{
				Table:      "users",
				PrimaryKey: []string{"id"},
				Columns:    []string{"id", "name", "role", "note"},
				Rows: []DataRowPatchItem{
					{
						Kind:      "insert",
						KeyValues: []any{3},
						RowValues: []any{3, "Charlie", "editor", nil},
					},
					{
						Kind:           "update",
						KeyValues:      []any{1},
						RowValues:      []any{1, "Alice_Edited", "admin", "源端新备注"},
						TargetRow:      []any{1, "Alice", "admin", "目标保留备注"},
						ChangedColumns: []string{"name"}, // 字段级三向裁决：只改 name，保留 note！
					},
					{
						Kind:      "delete",
						KeyValues: []any{9},
						TargetRow: []any{9, "OldGhost", "guest", "勾选删除我"},
					},
				},
			},
		},
	}

	preview, err := h.cmp.PreviewDataRowPatch(h.ctx, patchReq)
	if err != nil {
		t.Fatalf("PreviewDataRowPatch 失败: %v", err)
	}
	if preview.InsertCount != 1 || preview.UpdateCount != 1 || preview.DeleteCount != 1 {
		t.Fatalf("预览统计不符: +%d ~%d -%d", preview.InsertCount, preview.UpdateCount, preview.DeleteCount)
	}
	if len(preview.UndoStatements) != 3 {
		t.Fatalf("应生成 3 条逆向 Undo SQL，实际 %d 条: %v", len(preview.UndoStatements), preview.UndoStatements)
	}

	res, err := h.cmp.ApplyDataRowPatch(h.ctx, patchReq)
	if err != nil {
		t.Fatalf("ApplyDataRowPatch 失败: %v", err)
	}
	if res.AppliedInsert != 1 || res.AppliedUpdate != 1 || res.AppliedDelete != 1 || res.FailedCount != 0 {
		t.Fatalf("执行计数异常: %+v", res)
	}
	if res.BackupArtifact == "" {
		t.Fatalf("勾选 BackupBeforeSync 后应生成前置 .dbbak 备份")
	}

	rows := h.queryRows(t, dstConn, `SELECT id, name, role, note FROM users ORDER BY id`)
	if len(rows) != 4 {
		t.Fatalf("预期剩余 4 行 (1,2,3,10)，实际 %v", rows)
	}
	// id=1: name 已改为 Alice_Edited，note 仍保持 '目标保留备注'
	if rows[0][1] != "Alice_Edited" || rows[0][3] != "目标保留备注" {
		t.Fatalf("id=1 字段级裁决未生效: %v", rows[0])
	}
	// id=3: 新增且 note 为 NULL
	if rows[2][0] != "3" || rows[2][2] != "editor" || rows[2][3] != "NULL" {
		t.Fatalf("id=3 手工编辑值未生效: %v", rows[2])
	}
	// id=10 完好保留，id=9 已删除
	if rows[3][0] != "10" {
		t.Fatalf("id=10 未勾选应保留，实际 %v", rows[3])
	}

	// 回放自动生成的 UndoStatements，验证 100% 无损回滚！
	sess, _ := h.sessions.Open(h.ctx, session.OpenOptions{ConnID: dstConn, Mode: session.ModeEphemeral})
	err = h.sessions.WithConn(h.ctx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for _, st := range res.UndoStatements {
			if _, e := conn.ExecPlain(h.ctx, st); e != nil {
				return e
			}
		}
		return nil
	})
	h.sessions.Close(h.ctx, sess.SessionID)
	if err != nil {
		t.Fatalf("回放 Undo SQL 失败: %v", err)
	}
	rolledBack := h.queryRows(t, dstConn, `SELECT id, name, role, note FROM users ORDER BY id`)
	if len(rolledBack) != 4 || rolledBack[0][1] != "Alice" || rolledBack[2][0] != "9" || rolledBack[3][0] != "10" {
		t.Fatalf("Undo SQL 未能完整还原初始状态: %v", rolledBack)
	}
}

// TestSourceWhereBatchPKLookup_NoFalseInsert 验证底座加固 3：
// 仅配 source_where 且留空 target_where 时，走目标主键 IN 分批点查，老行被修改时精准判为 UPDATE 而非撞主键 INSERT
func TestSourceWhereBatchPKLookup_NoFalseInsert(t *testing.T) {
	h := newTestCompareHarness(t)
	srcConn := h.addSQLiteDB(t, "win_src",
		`CREATE TABLE docs (id INTEGER PRIMARY KEY, title TEXT, updated_at TEXT)`,
		`INSERT INTO docs VALUES (1, '历史未改', '2025-01-01')`,
		`INSERT INTO docs VALUES (2, '老单据已改', '2026-12-10')`,
		`INSERT INTO docs VALUES (3, '今日新增', '2026-12-11')`,
	)
	dstConn := h.addSQLiteDB(t, "win_dst",
		`CREATE TABLE docs (id INTEGER PRIMARY KEY, title TEXT, updated_at TEXT)`,
		`INSERT INTO docs VALUES (1, '历史未改', '2025-01-01')`,
		`INSERT INTO docs VALUES (2, '老单据旧值', '2024-06-01')`, // 注意目标库时间戳是旧的！
		`INSERT INTO docs VALUES (99, '并行期新单', '2026-12-11')`,
	)

	rep, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcConn},
		Target: EndpointRef{Kind: "database", ConnID: dstConn},
		TableRules: []TableSyncRule{
			{Table: "docs", SourceWhere: "updated_at >= '2026-12-10'"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tb := rep.Tables[0]
	if tb.InsertCount != 1 || tb.UpdateCount != 1 || tb.DeleteCount != 0 {
		t.Fatalf("源端窗口主键点查结果不符：预期 +1(id=3) ~1(id=2) -0，实际 +%d ~%d -%d", tb.InsertCount, tb.UpdateCount, tb.DeleteCount)
	}
}

// TestStreamSyncWithRowOverrides 验证全量流式同步叠加前端行级排除清单与手工覆写
func TestStreamSyncWithRowOverrides(t *testing.T) {
	h := newTestCompareHarness(t)
	srcConn := h.addSQLiteDB(t, "ov_src",
		`CREATE TABLE t1 (id INTEGER PRIMARY KEY, v TEXT)`,
		`INSERT INTO t1 VALUES (1, 'src1'), (2, 'src2'), (3, 'src3')`,
	)
	dstConn := h.addSQLiteDB(t, "ov_dst",
		`CREATE TABLE t1 (id INTEGER PRIMARY KEY, v TEXT)`,
		`INSERT INTO t1 VALUES (1, 'dst1'), (9, 'dst9')`,
	)

	rec, err := h.cmp.RunDataSyncBlocking(h.ctx, DataSyncRequest{
		Source:        EndpointRef{Kind: "database", ConnID: srcConn},
		Target:        EndpointRef{Kind: "database", ConnID: dstConn},
		Tables:        []string{"t1"},
		IncludeInsert: true,
		IncludeUpdate: true,
		IncludeDelete: false,
		RowOverrides: []TableRowOverride{
			{
				Table:        "t1",
				ExcludedKeys: [][]any{{2}}, // 跳过 id=2 不插入
				PatchedRows: []DataRowPatchItem{
					{Kind: "insert", KeyValues: []any{3}, RowValues: []any{3, "custom3"}}, // id=3 改写为 custom3
					{Kind: "delete", KeyValues: []any{9}},                                  // 全局未开删，但单独勾删 id=9
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("带 RowOverrides 流式同步失败: %v", err)
	}
	if rec.AuditSummary == nil || rec.AuditSummary.TotalInserted != 1 || rec.AuditSummary.TotalUpdated != 1 || rec.AuditSummary.TotalDeleted != 1 {
		t.Fatalf("审计汇总异常: %+v", rec.AuditSummary)
	}
	rows := h.queryRows(t, dstConn, `SELECT id, v FROM t1 ORDER BY id`)
	if len(rows) != 2 || rows[0][1] != "src1" || rows[1][0] != "3" || rows[1][1] != "custom3" {
		t.Fatalf("RowOverrides 最终落库结果不符: %v", rows)
	}
}

// TestParseSyncProfileConfig_SincePlaceholder 验证方案解析、{{since}} 相对窗口替换与表覆写
func TestParseSyncProfileConfig_SincePlaceholder(t *testing.T) {
	raw := `{
		"name": "每日增量",
		"source": {"conn_id": "c1", "database": "d1"},
		"target": {"conn_id": "c2", "database": "d2"},
		"tables_filter": "t1, t2",
		"table_rules": [
			{"table": "t1", "sync_mode": "upsert", "source_where": "updated_at >= '{{since}}'"}
		],
		"include_insert": true,
		"include_update": true,
		"include_delete": false
	}`
	fixedNow := time.Date(2026, 12, 11, 10, 0, 0, 0, time.Local)
	req, name, err := ParseSyncProfileConfig(raw, []string{"t1"}, "-24h", fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if name != "每日增量" || len(req.Tables) != 1 || req.Tables[0] != "t1" {
		t.Fatalf("方案名或表覆写解析失败: name=%s tables=%v", name, req.Tables)
	}
	wantWhere := "updated_at >= '2026-12-10 10:00:00'"
	if req.TableRules[0].SourceWhere != wantWhere {
		t.Fatalf("{{since}} 替换不符: got %q want %q", req.TableRules[0].SourceWhere, wantWhere)
	}
	if got := ResolveSinceExpression("-7d", fixedNow); got != "2026-12-04 10:00:00" {
		t.Fatalf("-7d 换算错误: got %q", got)
	}
}
