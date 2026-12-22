package compare

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/job"
)

func waitJobRecordDone(t *testing.T, h *testCompareHarness, jobID string) job.Record {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		rec, ok := h.jobs.Get(jobID)
		if ok && (rec.Status == job.StatusCompleted || rec.Status == job.StatusFailed || rec.Status == job.StatusCancelled) {
			return rec
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待任务 %s 超时", jobID)
	return job.Record{}
}

// TestPatchArchive_MultiRowBatch_FKOrder_ExactRollbackAndForwardReplay 全链路验证：
// 1) 蓝色全量流式同步：Multi-Row 批插（>200 行跨分批边界）+ 自引用外键 + 父子表拓扑 + 前置 .dbbak 备份与 .dbpatch 多产物共存；
// 2) .dbpatch 预检 + 按需流式导出正向/回滚 SQL（含预览 limit 截断）；
// 3) .dbpatch 精确 LIFO 逆向回滚（批量 DELETE IN + 强外键逆序还原）使目标库 100% 恢复初始状态；
// 4) .dbpatch 正向重新执行（重放）再次 100% 收敛至源库状态；
// 5) .dbpatch 局部单表回滚（仅回滚子表 emp，父表 dept 保持不动）。
func TestPatchArchive_MultiRowBatch_FKOrder_ExactRollbackAndForwardReplay(t *testing.T) {
	h := newTestCompareHarness(t)

	// 构造源库与目标库（含强外键约束：dept 自引用 + emp 依赖 dept）
	srcStmts := []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE dept (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES dept(id), name TEXT)`,
		`CREATE TABLE emp (id INTEGER PRIMARY KEY, dept_id INTEGER NOT NULL REFERENCES dept(id), name TEXT)`,
		`INSERT INTO dept VALUES (1, NULL, '总公司_改名')`,
		`INSERT INTO dept VALUES (2, 1, '研发中心')`,
		`INSERT INTO dept VALUES (3, 2, '基础架构组')`,
		`INSERT INTO emp VALUES (1, 1, '老员工_更新')`,
	}
	// 塞入 240 条新增员工，跨过 Multi-Row INSERT(100) 与事务提交批次(200) 边界
	for i := 10; i < 250; i++ {
		deptID := 1 + (i % 3)
		srcStmts = append(srcStmts, fmt.Sprintf(`INSERT INTO emp VALUES (%d, %d, '批量员工_%d')`, i, deptID, i))
	}
	srcID := h.addSQLiteDB(t, "patch_src", srcStmts...)

	dstID := h.addSQLiteDB(t, "patch_dst",
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE dept (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES dept(id), name TEXT)`,
		`CREATE TABLE emp (id INTEGER PRIMARY KEY, dept_id INTEGER NOT NULL REFERENCES dept(id), name TEXT)`,
		`INSERT INTO dept VALUES (1, NULL, '总公司_旧名')`,
		`INSERT INTO emp VALUES (1, 1, '老员工_原名')`,
		`INSERT INTO emp VALUES (999, 1, '待删多余员工')`,
	)

	// 第 1 步：启动蓝色全量流式同步（同时开启前置 .dbbak 备份 + INSERT/UPDATE/DELETE）
	syncRec, err := h.cmp.StartDataSyncJob(DataSyncRequest{
		Source:           EndpointRef{Kind: "database", ConnID: srcID},
		Target:           EndpointRef{Kind: "database", ConnID: dstID},
		Tables:           []string{"emp", "dept"}, // 故意子表排前检验拓扑排序
		IncludeInsert:    true,
		IncludeUpdate:    true,
		IncludeDelete:    true,
		BackupBeforeSync: true,
		ExpectedRows:     245,
	})
	if err != nil {
		t.Fatalf("启动全量流式同步失败: %v", err)
	}
	syncDone := waitJobRecordDone(t, h, syncRec.ID)
	if syncDone.Status != job.StatusCompleted {
		t.Fatalf("全量流式同步失败: status=%s err=%s logs=%v", syncDone.Status, syncDone.ErrorMessage, syncDone.Logs)
	}

	// 验证多产物并存（.dbbak 与 .dbpatch 互不覆盖！）
	var backupArt, patchArt string
	for _, a := range syncDone.Artifacts {
		if a.Kind == "backup" {
			backupArt = a.Name
		}
		if a.Kind == "patch" {
			patchArt = a.Name
		}
	}
	if backupArt == "" || patchArt == "" {
		t.Fatalf("预期同时生成 backup (.dbbak) 与 patch (.dbpatch) 双产物，实际 Artifacts=%+v", syncDone.Artifacts)
	}

	// 验证同步后源/目标 0 差异
	diffAfterSync, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
		Tables: []string{"dept", "emp"},
	})
	if err != nil {
		t.Fatalf("同步后比对失败: %v", err)
	}
	if diffAfterSync.TotalInsert != 0 || diffAfterSync.TotalUpdate != 0 || diffAfterSync.TotalDelete != 0 {
		t.Fatalf("同步后应与源库 0 差异，实际: +%d ~%d -%d", diffAfterSync.TotalInsert, diffAfterSync.TotalUpdate, diffAfterSync.TotalDelete)
	}

	// 第 2 步：预检 .dbpatch 并验证压缩率与清单准确度
	insp, err := h.cmp.InspectPatchArchive(PatchInspectRequest{JobID: syncRec.ID, ArtifactName: patchArt})
	if err != nil {
		t.Fatalf("预检 .dbpatch 失败: %v", err)
	}
	if insp.TotalInsert != 242 || insp.TotalUpdate != 2 || insp.TotalDelete != 1 || insp.TotalRows != 245 || insp.Partial {
		t.Fatalf(".dbpatch 清单统计异常: %+v", insp)
	}
	if insp.FileSizeBytes <= 0 || insp.FileSizeBytes > 32*1024 {
		t.Fatalf("245 条记录 zstd 压缩后体积应非常小，实际 %d bytes", insp.FileSizeBytes)
	}

	// 验证按需流式导出 SQL（含全量回滚与前 10 条抽样）
	var rollbackSQLBuf bytes.Buffer
	expCnt, totalMatched, truncated, _, err := h.cmp.ExportPatchSQL(
		PatchInspectRequest{JobID: syncRec.ID, ArtifactName: patchArt},
		"rollback", nil, core.DialectSQLite, "", 0, &rollbackSQLBuf,
	)
	if err != nil || expCnt != 245 || totalMatched != 245 || truncated {
		t.Fatalf("导出全量回滚 SQL 异常: err=%v exp=%d total=%d trunc=%v", err, expCnt, totalMatched, truncated)
	}
	rbSQL := strings.ToLower(rollbackSQLBuf.String())
	if !strings.Contains(rbSQL, `insert into "emp"`) || !strings.Contains(rbSQL, `delete from "emp"`) || !strings.Contains(rbSQL, "总公司_旧名") {
		t.Fatalf("回滚 SQL 缺少预期逆向语句:\n%s", rbSQL[:min(len(rbSQL), 600)])
	}
	var sampleBuf bytes.Buffer
	sCnt, sTotal, sTrunc, _, err := h.cmp.ExportPatchSQL(
		PatchInspectRequest{JobID: syncRec.ID, ArtifactName: patchArt},
		"forward", nil, core.DialectSQLite, "", 10, &sampleBuf,
	)
	if err != nil || sCnt != 10 || sTotal != 245 || !sTrunc {
		t.Fatalf("抽样导出 SQL 截断断言失败: err=%v cnt=%d total=%d trunc=%v", err, sCnt, sTotal, sTrunc)
	}

	// 第 3 步：基于 .dbpatch 执行一键后台精确回滚（严格 LIFO + 批量 DELETE IN + 强外键校验）
	rbRec, err := h.cmp.StartPatchApplyJob(PatchApplyRequest{
		JobID:        syncRec.ID,
		ArtifactName: patchArt,
		Target:       EndpointRef{Kind: "database", ConnID: dstID},
		Direction:    "rollback",
	})
	if err != nil {
		t.Fatalf("启动精确回滚任务失败: %v", err)
	}
	rbDone := waitJobRecordDone(t, h, rbRec.ID)
	if rbDone.Status != job.StatusCompleted {
		t.Fatalf("精确回滚失败: status=%s err=%s logs=%v", rbDone.Status, rbDone.ErrorMessage, rbDone.Logs)
	}
	if rbDone.RowsDone != 245 {
		t.Fatalf("预期回滚处理 245 行，实际 %d", rbDone.RowsDone)
	}

	// 验证目标库已 100% 回到同步前初始状态（dept 剩 1 行 '总公司_旧名'，emp 剩 id=1 '老员工_原名' 与 id=999 '待删多余员工'）
	diffAfterRB, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
		Tables: []string{"dept", "emp"},
	})
	if err != nil {
		t.Fatalf("回滚后比对失败: %v", err)
	}
	if diffAfterRB.TotalInsert != 242 || diffAfterRB.TotalUpdate != 2 || diffAfterRB.TotalDelete != 1 {
		t.Fatalf("回滚后应完全恢复同步前差异 (+242 ~2 -1)，实际: +%d ~%d -%d", diffAfterRB.TotalInsert, diffAfterRB.TotalUpdate, diffAfterRB.TotalDelete)
	}

	// 第 4 步：基于同一份 .dbpatch 执行正向重放，再次完整收敛至源库状态
	rpRec, err := h.cmp.StartPatchApplyJob(PatchApplyRequest{
		JobID:        syncRec.ID,
		ArtifactName: patchArt,
		Target:       EndpointRef{Kind: "database", ConnID: dstID},
		Direction:    "forward",
	})
	if err != nil {
		t.Fatalf("启动正向重放任务失败: %v", err)
	}
	rpDone := waitJobRecordDone(t, h, rpRec.ID)
	if rpDone.Status != job.StatusCompleted {
		t.Fatalf("正向重放失败: status=%s err=%s logs=%v", rpDone.Status, rpDone.ErrorMessage, rpDone.Logs)
	}
	diffAfterRP, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
		Tables: []string{"dept", "emp"},
	})
	if err != nil || diffAfterRP.TotalInsert != 0 || diffAfterRP.TotalUpdate != 0 || diffAfterRP.TotalDelete != 0 {
		t.Fatalf("正向重放后应再次与源库 0 差异: err=%v diff=+%d ~%d -%d", err, diffAfterRP.TotalInsert, diffAfterRP.TotalUpdate, diffAfterRP.TotalDelete)
	}

	// 第 5 步：验证局部单表回滚（仅回滚 emp，保持 dept 不动）
	partRB, err := h.cmp.StartPatchApplyJob(PatchApplyRequest{
		JobID:        syncRec.ID,
		ArtifactName: patchArt,
		Target:       EndpointRef{Kind: "database", ConnID: dstID},
		Direction:    "rollback",
		Tables:       []string{"emp"},
	})
	if err != nil {
		t.Fatalf("启动单表回滚失败: %v", err)
	}
	partRBDone := waitJobRecordDone(t, h, partRB.ID)
	if partRBDone.Status != job.StatusCompleted {
		t.Fatalf("单表回滚失败: status=%s err=%s", partRBDone.Status, partRBDone.ErrorMessage)
	}
	diffAfterPart, err := h.cmp.CompareData(h.ctx, DataCompareRequest{
		Source: EndpointRef{Kind: "database", ConnID: srcID},
		Target: EndpointRef{Kind: "database", ConnID: dstID},
		Tables: []string{"dept", "emp"},
	})
	if err != nil {
		t.Fatalf("局部回滚后比对失败: %v", err)
	}
	for _, tb := range diffAfterPart.Tables {
		if strings.EqualFold(tb.Table, "dept") && (tb.InsertCount != 0 || tb.UpdateCount != 0 || tb.DeleteCount != 0) {
			t.Fatalf("单表回滚 emp 不应影响父表 dept，实际 dept 差异: +%d ~%d -%d", tb.InsertCount, tb.UpdateCount, tb.DeleteCount)
		}
		if strings.EqualFold(tb.Table, "emp") && (tb.InsertCount != 240 || tb.UpdateCount != 1 || tb.DeleteCount != 1) {
			t.Fatalf("单表回滚 emp 后应恢复 emp 初始差异 (+240 ~1 -1)，实际: +%d ~%d -%d", tb.InsertCount, tb.UpdateCount, tb.DeleteCount)
		}
	}
}

// TestPatchArchive_MultiRowFallbackOnConflictAndSkipErrors 验证 Multi-Row 批插混入冲突毒丸行时，
// 自动无缝降级单行执行保住同批其余正常行，且 .dbpatch 严格只记录真实 COMMIT 成功的行。
func TestPatchArchive_MultiRowFallbackOnConflictAndSkipErrors(t *testing.T) {
	h := newTestCompareHarness(t)
	dstID := h.addSQLiteDB(t, "fallback_dst",
		`CREATE TABLE items (id INTEGER PRIMARY KEY, code TEXT UNIQUE, title TEXT)`,
		`INSERT INTO items VALUES (1, 'DUP_CODE', '已有记录')`,
	)

	// 构造 15 条批量插入，其中第 5 条触发 UNIQUE(code) 冲突，验证 Multi-Row 自动降级保住其余 14 条
	rows := make([]DataRowPatchItem, 0, 15)
	for i := 2; i <= 16; i++ {
		code := fmt.Sprintf("CODE_%d", i)
		if i == 6 {
			code = "DUP_CODE" // 毒丸行
		}
		rows = append(rows, DataRowPatchItem{
			Kind:      "insert",
			KeyValues: []any{i},
			RowValues: []any{i, code, fmt.Sprintf("标题_%d", i)},
		})
	}

	rec, err := h.cmp.StartDataRowPatchJob(DataRowPatchRequest{
		Target:     EndpointRef{Kind: "database", ConnID: dstID},
		SkipErrors: true,
		Tables: []DataTablePatch{
			{
				Table:      "items",
				PrimaryKey: []string{"id"},
				Columns:    []string{"id", "code", "title"},
				Rows:       rows,
			},
		},
	})
	if err != nil {
		t.Fatalf("提交容错批量插入失败: %v", err)
	}
	done := waitJobRecordDone(t, h, rec.ID)
	if done.Status != job.StatusCompleted {
		t.Fatalf("遇错跳过模式应完成任务，实际 status=%s err=%s", done.Status, done.ErrorMessage)
	}
	if done.AuditSummary == nil || done.AuditSummary.TotalInserted != 14 || done.AuditSummary.TotalFailed != 1 {
		t.Fatalf("预期成功 14 行、跳过冲突 1 行，实际 AuditSummary=%+v", done.AuditSummary)
	}

	// 验证 .dbpatch 严格只记录了真实提交的 14 行（绝不包含冲突的毒丸行）
	insp, err := h.cmp.InspectPatchArchive(PatchInspectRequest{JobID: rec.ID})
	if err != nil {
		t.Fatalf("预检 .dbpatch 失败: %v", err)
	}
	if insp.TotalInsert != 14 || insp.TotalRows != 14 {
		t.Fatalf(".dbpatch 应仅含 14 条已提交记录，实际: %+v", insp)
	}
}
