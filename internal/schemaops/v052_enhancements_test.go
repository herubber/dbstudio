package schemaops

import (
	"archive/zip"
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func setupV052TestEnv(t *testing.T) (*Service, *storage.Store, *driver.Registry, core.ConnectionProfile, storage.ERDiagramAccessContext) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, st, 5*time.Minute)
	t.Cleanup(func() { sessions.CloseAll(context.Background()) })
	cat := catalog.NewService(sessions)

	svc := NewService(sessions, cat, nil)
	svc.SetStore(st)
	svc.SetDrivers(reg)

	dbPath := filepath.Join(tmpDir, "biz.db")
	prof, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "sqlite-v052",
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	})
	if err != nil {
		t.Fatalf("保存测试连接失败: %v", err)
	}

	// 初始化业务测试表（带软删列 is_del、孤儿键与脏枚举值）
	conn, err := reg.Open(ctx, core.ConnectionProfile{
		ConnID:   prof.ConnID,
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	})
	if err != nil {
		t.Fatalf("直连 SQLite 失败: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecPlain(ctx, `
		CREATE TABLE sys_org (
			id INTEGER PRIMARY KEY,
			org_name TEXT NOT NULL,
			is_del INTEGER DEFAULT 0
		);
		CREATE TABLE biz_member (
			id INTEGER PRIMARY KEY,
			org_id INTEGER NOT NULL,
			full_name TEXT NOT NULL,
			member_tier INTEGER NOT NULL,
			is_del INTEGER DEFAULT 0,
			insert_time TEXT,
			update_time TEXT,
			version INTEGER DEFAULT 1
		);
		INSERT INTO sys_org VALUES (1, '示例主组织', 0), (2, '已停用组织', 1);
		INSERT INTO biz_member VALUES
			(101, 1, '示例成员A', 1, 0, '2026-01-01', '2026-01-01', 1),
			(102, 999, '孤儿成员', 1, 0, '2026-01-01', '2026-01-01', 1),
			(103, 2, '软删成员不该误报', 99, 1, '2026-01-01', '2026-01-01', 1),
			(104, 1, '脏枚举成员', 88, 0, '2026-01-01', '2026-01-01', 1);
	`); err != nil {
		t.Fatalf("初始化业务测试库失败: %v", err)
	}

	access := storage.ERDiagramAccessContext{IncludeAll: true, IsAdmin: true, Username: "tester"}
	return svc, st, reg, prof, access
}

func TestV052_Phase1_AnnotationTruePatchEnumWidthGroupHeaderAndRelayout(t *testing.T) {
	ctx := context.Background()
	svc, _, _, _, access := setupV052TestEnv(t)

	// 1. 创建含枚举卡（长中文说明）、分组框（窄宽 + 描述）和自由便签的 ER 图
	created, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "企业成员域模型",
		Driver: "postgres",
		DraftTables: []ERDraftTableInput{
			{
				Table:   "biz_member",
				Comment: "成员基础档案表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键ID"},
					{Name: "member_tier", DataType: "smallint", Comment: "成员等级"},
					{Name: "is_del", DataType: "smallint", Comment: "逻辑删除标记"},
					{Name: "insert_time", DataType: "timestamp", Comment: "创建时间"},
					{Name: "update_time", DataType: "timestamp", Comment: "更新时间"},
				},
			},
			{
				Table:   "biz_plan",
				Comment: "服务计划主表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键ID"},
					{Name: "member_id", DataType: "bigint", IsForeignKey: true, Comment: "成员ID"},
				},
			},
		},
		Relations: []ERRelationInput{
			{Source: "biz_plan", SourceColumn: "member_id", Target: "biz_member", TargetColumn: "id", RelationKind: "logical"},
		},
		Annotations: []ERAnnotationInput{
			{
				ID:          "grp-service",
				Type:        "groupZone",
				Title:       "业务域一：会员与服务计划核心模块 (2 表)",
				Description: "涵盖成员档案、等级评定与服务计划的完整闭环管理域",
				Members:     []string{"biz_member", "biz_plan"},
			},
			{
				ID:       "enum-member-tier",
				Type:     "enumCard",
				Title:    "成员等级枚举",
				AttachTo: "biz_member.member_tier",
				EnumItems: []EREnumItem{
					{Code: "TIER_STANDARD", Label: "标准普通成员", Note: "满足基础准入条件且拥有默认配额权限"},
					{Code: "TIER_PRIORITY", Label: "优先高阶成员", Note: "支持专属服务配额与周期性巡检保障"},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("ComposeERDiagram 失败: %v", err)
	}

	// 2. 仅传 id + position 局部移动枚举卡 -> 验证 enum_items、title、target_column 100% 保留，绝不被抹成空白卡！
	patched, err := svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID: created.Diagram.ID,
		UpsertAnnotations: []ERAnnotationInput{
			{
				ID:       "enum-member-tier",
				Position: &ERPosition{X: 900, Y: 120},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("局部改坐标 PatchERDiagram 失败: %v", err)
	}
	rec, _ := svc.store.GetERDiagramForAccess(ctx, created.Diagram.ID, access)
	payload, _ := ParseSavedERPayload(rec.PayloadJSON)
	var enumCard *SavedERAnnotation
	for i := range payload.Annotations {
		if payload.Annotations[i].ID == "enum-member-tier" {
			enumCard = &payload.Annotations[i]
			break
		}
	}
	if enumCard == nil {
		t.Fatalf("找不到 enum-member-tier")
	}
	if len(enumCard.Data.EnumItems) != 2 || enumCard.Data.Title != "成员等级枚举" || enumCard.Data.TargetColumn != "member_tier" {
		t.Fatalf("局部改坐标后枚举卡字段丢失！got=%+v", enumCard.Data)
	}
	if enumCard.Width <= 248 {
		t.Fatalf("长中文枚举卡应自动解锁 248px 并拓宽，实际 width=%d", enumCard.Width)
	}

	// 3. 验证强制制造重叠后，auto_fix_overlaps=true 最小扰动推开恢复 0 碰撞
	_, err = svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID: created.Diagram.ID,
		MoveOrStyleNodes: []ERNodeStyleInput{
			{Table: "biz_member", Position: &ERPosition{X: 100, Y: 100}},
			{Table: "biz_plan", Position: &ERPosition{X: 140, Y: 130}},
		},
		AutoFixOverlaps: true,
	}, access)
	if err != nil {
		t.Fatalf("AutoFixOverlaps 失败: %v", err)
	}
	rec2, _ := svc.store.GetERDiagramForAccess(ctx, created.Diagram.ID, access)
	p2, _ := ParseSavedERPayload(rec2.PayloadJSON)
	diag2 := AnalyzeERDiagnostics(p2, 0, nil, nil)
	if len(diag2.Overlaps) != 0 {
		t.Fatalf("期望 auto_fix_overlaps 后 0 碰撞，实际仍有 %d 对碰撞: %+v", len(diag2.Overlaps), diag2.Overlaps)
	}

	// 4. 验证 relayout=true 联动归位存量枚举卡
	relRes, err := svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID: created.Diagram.ID,
		Relayout:  true,
	}, access)
	if err != nil {
		t.Fatalf("Relayout 失败: %v", err)
	}
	if len(relRes.Diagnostics.Overlaps) != 0 {
		t.Fatalf("relayout=true 联动重排存量枚举卡后应为 0 碰撞，实际: %+v", relRes.Diagnostics.Overlaps)
	}

	// 5. 验证窄分组框 SVG 不撞字（描述自动隐藏）+ 切片分组标题 "(2 表)" -> "(1 表)"
	narrowGroupPayload := SavedERPayload{
		Version: 1,
		Nodes:   p2.Nodes[:1],
		Annotations: []SavedERAnnotation{
			{
				ID: "grp-narrow", Type: "groupZone", Position: ERPosition{X: 40, Y: 40}, Width: 260, Height: 220,
				Data: SavedERAnnotationData{
					Title:       "业务域一：会员与服务计划核心模块 (2 表)",
					Description: "一段非常长且会在窄分组框撞字的说明文本",
					Color:       "blue",
					Members:     []string{p2.Nodes[0].ID},
				},
			},
		},
	}
	narrowSVG := RenderERSVGWithOptions(narrowGroupPayload, SVGRenderOptions{Theme: "dark"})
	if strings.Contains(narrowSVG, "撞字的说明文本") {
		t.Fatalf("窄分组框剩余宽度不足 72px 时应自动隐藏右侧描述防止撞字")
	}
	if adjusted := adjustSlicedGroupTitle("业务域一：核心服务 (4 表)", 1, 4); adjusted != "业务域一：核心服务 (1 表)" {
		t.Fatalf("切片分组表计数校正失败: %s", adjusted)
	}

	// 6. 验证空 enumCard 告警
	emptyEnumDiag := AnalyzeERDiagnostics(SavedERPayload{
		Version: 1,
		Annotations: []SavedERAnnotation{
			{ID: "enum-empty", Type: "enumCard", Position: ERPosition{X: 10, Y: 10}, Data: SavedERAnnotationData{Title: "空卡"}},
		},
	}, 0, nil, nil)
	foundEmptyWarn := false
	for _, w := range emptyEnumDiag.Warnings {
		if strings.Contains(w, "enum_items 为空") {
			foundEmptyWarn = true
		}
	}
	if !foundEmptyWarn {
		t.Fatalf("空 enumCard 未产出诊断告警: %+v", emptyEnumDiag.Warnings)
	}
	_ = patched
}

func TestV052_Phase2_RevisionDiffVisualExportMigrationPrecheckDataAuditAndRecordScenario(t *testing.T) {
	ctx := context.Background()
	svc, st, _, prof, access := setupV052TestEnv(t)

	// 1. 从真实 SQLite 自省建图并挂弱关联与枚举卡
	created, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:          "真实库测试图",
		ConnID:        prof.ConnID,
		IntrospectAll: boolPtr(true),
		Relations: []ERRelationInput{
			{Source: "biz_member", SourceColumn: "org_id", Target: "sys_org", TargetColumn: "id", RelationKind: "logical"},
		},
		Annotations: []ERAnnotationInput{
			{
				ID:       "enum-tier",
				Type:     "enumCard",
				Title:    "成员等级",
				AttachTo: "biz_member.member_tier",
				EnumItems: []EREnumItem{
					{Code: "1", Label: "标准"},
					{Code: "2", Label: "高阶"},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("自省建图失败: %v", err)
	}

	// 2. Patch 新增一张草稿表以触发修订历史版本，用于测试跨 revision_id 对比与视觉 Diff SVG/DOCX 导出
	_, err = svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID:     created.Diagram.ID,
		ChangeSummary: "新增服务记录草稿表",
		UpsertDraftTables: []ERDraftTableInput{
			{
				Table:   "biz_log",
				Comment: "日常业务日志表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, Comment: "主键"},
					{Name: "member_id", DataType: "INTEGER", Comment: "成员ID"},
					{Name: "note", DataType: "TEXT", Comment: "记录内容"},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("新增草稿表失败: %v", err)
	}

	revs, err := st.ListERDiagramRevisions(ctx, created.Diagram.ID, access, 10)
	if err != nil || len(revs) == 0 {
		t.Fatalf("应存在历史修订版本: err=%v len=%d", err, len(revs))
	}
	// 同图跨版本对比（rev[0] vs 最新版）
	cmp, err := svc.DiffERDiagrams(ctx, CompareERDiagramsRequest{
		LeftDiagramID:  created.Diagram.ID,
		LeftRevisionID: revs[0].ID,
	}, access)
	if err != nil {
		t.Fatalf("跨版本 DiffERDiagrams 失败: %v", err)
	}
	if cmp.Summary.RightOnlyTables != 1 {
		t.Fatalf("期望跨版本对比识别出 1 张新增表 biz_log，实际: %+v", cmp.Summary)
	}
	diffSVG, err := ExportERCompareDiff(cmp, ExportERCompareOptions{Format: "svg", OnlyDiffs: true})
	if err != nil || !strings.Contains(diffSVG.Content, "biz_log") || !strings.Contains(diffSVG.Content, "+ 新增") {
		t.Fatalf("视觉 Diff SVG 渲染不符合预期: err=%v", err)
	}
	diffDocx, err := ExportERCompareDiff(cmp, ExportERCompareOptions{Format: "docx"})
	if err != nil || diffDocx.BinaryBase64 == "" {
		t.Fatalf("视觉 Diff DOCX 导出失败: %v", err)
	}
	// 验证生成的 docx 是合法 ZIP
	rawDocx, err := RenderERCompareDiffDOCX(cmp)
	if err != nil {
		t.Fatalf("RenderERCompareDiffDOCX 失败: %v", err)
	}
	if _, err := zip.NewReader(bytes.NewReader(rawDocx), int64(len(rawDocx))); err != nil {
		t.Fatalf("生成的 Diff DOCX 不是合法 ZIP 包: %v", err)
	}

	// 3. B1: diff_er_with_db(include_ddl=false / emit_migration_script=true / verify_in_sandbox=true)
	incFalse := false
	slimDiff, err := svc.DiffERWithDBWithOptions(ctx, created.Diagram.ID, DiffERWithDBOptions{
		IncludeDDL: &incFalse,
	}, access)
	if err != nil {
		t.Fatalf("include_ddl=false 失败: %v", err)
	}
	if !slimDiff.DDLOmitted || len(slimDiff.AllSyncStatements) != 0 || slimDiff.TotalStatementCount == 0 {
		t.Fatalf("include_ddl=false 应省略语句体但保留计数: %+v", slimDiff)
	}

	migDiff, err := svc.DiffERWithDBWithOptions(ctx, created.Diagram.ID, DiffERWithDBOptions{
		EmitMigrationScript:  true,
		MigrationVersion:     "V002",
		MigrationDescription: "add_biz_log",
		VerifyInSandbox:      true,
	}, access)
	if err != nil {
		t.Fatalf("工程化迁移脚本 + 沙盒验算失败: %v", err)
	}
	if !strings.HasPrefix(migDiff.MigrationFilename, "V002__") || !strings.Contains(migDiff.MigrationScript, "CREATE TABLE") {
		t.Fatalf("迁移脚本生成异常: file=%s script=%s", migDiff.MigrationFilename, migDiff.MigrationScript)
	}
	if migDiff.SandboxVerification == nil || !migDiff.SandboxVerification.Passed || !migDiff.SandboxVerification.RolledBack {
		t.Fatalf("回滚沙盒验算应通过并强制回滚: %+v", migDiff.SandboxVerification)
	}

	// 4. B4: precheck_migration_sql（在回滚事务内执行建表+加列，返回真实目录自省 TableDeltas 且回滚零残留）
	preRes, err := svc.PrecheckMigrationSQL(ctx, PrecheckMigrationSQLRequest{
		ConnID: prof.ConnID,
		SQL: `
			CREATE TABLE biz_temp_audit (id INTEGER PRIMARY KEY, remark TEXT);
			ALTER TABLE biz_member ADD COLUMN contact_phone TEXT;
		`,
	}, access)
	if err != nil {
		t.Fatalf("PrecheckMigrationSQL 失败: %v", err)
	}
	if !preRes.SandboxExecuted || !preRes.RolledBack || preRes.ExecutedCount != 2 {
		t.Fatalf("PrecheckMigrationSQL 沙盒状态不符合预期: %+v", preRes)
	}
	foundCreated, foundAltered := false, false
	for _, d := range preRes.TableDeltas {
		if d.Table == "biz_temp_audit" && d.Status == "created" {
			foundCreated = true
		}
		if d.Table == "biz_member" && d.Status == "altered" && len(d.ColumnChanges) == 1 && d.ColumnChanges[0].Column == "contact_phone" {
			foundAltered = true
		}
	}
	if !foundCreated || !foundAltered {
		t.Fatalf("期望自省到 biz_temp_audit(created) 与 biz_member(altered: contact_phone)，实际: %+v", preRes.TableDeltas)
	}

	// 5. B3: audit_er_data_integrity（检出 org_id=999 孤儿键与 member_tier=88 脏枚举值，且自动忽略 is_del=1 软删行 id=103！）
	auditRes, err := svc.AuditERDataIntegrity(ctx, AuditERDataRequest{
		DiagramID: created.Diagram.ID,
	}, access)
	if err != nil {
		t.Fatalf("AuditERDataIntegrity 失败: %v", err)
	}
	if auditRes.ViolatedChecks != 2 {
		t.Fatalf("期望检出 1 条弱关联孤儿键 + 1 条枚举脏值（共 2 项违例），实际: %+v", auditRes)
	}
	if len(auditRes.EdgeChecks) != 1 || len(auditRes.EdgeChecks[0].SampleOrphans) != 1 || auditRes.EdgeChecks[0].SampleOrphans[0] != "999" {
		t.Fatalf("孤儿键应精准命中 999 并跳过软删行 2，实际: %+v", auditRes.EdgeChecks)
	}
	if len(auditRes.EnumChecks) != 1 || len(auditRes.EnumChecks[0].DirtyValues) != 1 || auditRes.EnumChecks[0].DirtyValues[0].Value != "88" {
		t.Fatalf("脏枚举应精准命中 88 并跳过软删行 99，实际: %+v", auditRes.EnumChecks)
	}

	// 6. A5: record_scenario_diff（真库回滚沙盒录制新增/修改/软删废弃 + 保存进 ER 图）
	recRes, err := svc.RecordScenarioDiff(ctx, RecordScenarioDiffRequest{
		DiagramID: created.Diagram.ID,
		Title:     "成员注册与注销状态流转录制",
		WatchTables: []RecordScenarioWatchTable{
			{Table: "biz_member", Where: "id IN (101, 200)"},
		},
		DMLSteps: []RecordScenarioDMLStep{
			{
				Title: "1. 新成员注册建档",
				Note:  "插入新成员 200",
				SQL:   "INSERT INTO biz_member (id, org_id, full_name, member_tier, is_del) VALUES (200, 1, '示例成员B', 2, 0);",
			},
			{
				Title: "2. 等级调整与成员软删",
				Note:  "101 升级成员等级，200 办理注销软删",
				SQL:   "UPDATE biz_member SET member_tier = 2 WHERE id = 101; UPDATE biz_member SET is_del = 1 WHERE id = 200;",
			},
		},
		SaveToDiagram: true,
	}, access)
	if err != nil {
		t.Fatalf("RecordScenarioDiff 失败: %v", err)
	}
	if !recRes.RolledBack || !recRes.SavedToDiagram || recRes.AddedRowCount != 1 || recRes.ModifiedRowCount != 1 || recRes.DeprecatedRowCount != 1 {
		t.Fatalf("场景录制 Diff 计数或回滚状态异常: %+v", recRes)
	}
}

func TestV052_Phase3_BusinessViewStoryboardAndSQLOnER(t *testing.T) {
	ctx := context.Background()
	svc, _, _, prof, access := setupV052TestEnv(t)

	// 注入模拟 EXPLAIN 适配器验证 SQL 路径叠加渲染（无需依赖真实 PG 语法）
	svc.SetSQLExplainer(func(ctx context.Context, connID, database, sqlText string, analyze bool, timeoutMs int) (*SQLPlanNode, string, []string, error) {
		return &SQLPlanNode{
			ID:        "n0",
			Operation: "Hash Join",
			Children: []SQLPlanNode{
				{
					ID:            "n1",
					Operation:     "Index Scan",
					Relation:      "sys_org",
					IndexName:     "pk_sys_org",
					EstimatedRows: 2,
					ActualRows:    2,
					ActualTimeMs:  0.12,
					RiskLevel:     "low",
				},
				{
					ID:            "n2",
					Operation:     "Seq Scan",
					Relation:      "biz_member",
					EstimatedRows: 45000,
					ActualRows:    45000,
					ActualTimeMs:  18.5,
					RiskLevel:     "high",
				},
			},
		}, "postgres", nil, nil
	})

	created, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "业务讲解模型",
		ConnID: prof.ConnID,
		DraftTables: []ERDraftTableInput{
			{
				Table:   "sys_org",
				Comment: "企业组织机构表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "机构ID"},
					{Name: "org_name", DataType: "varchar(64)", Comment: "机构名称"},
					{Name: "is_del", DataType: "smallint", Comment: "软删除标志"},
				},
			},
			{
				Table:   "biz_member",
				Comment: "成员注册档案表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "成员ID"},
					{Name: "org_id", DataType: "bigint", IsForeignKey: true, Comment: "所属机构"},
					{Name: "full_name", DataType: "varchar(64)", Comment: "成员姓名"},
					{Name: "insert_time", DataType: "timestamp", Comment: "入库时间"},
					{Name: "update_time", DataType: "timestamp", Comment: "更新时间"},
					{Name: "version", DataType: "int", Comment: "乐观锁版本号"},
				},
			},
		},
		Relations: []ERRelationInput{
			{Source: "biz_member", SourceColumn: "org_id", Target: "sys_org", TargetColumn: "id", RelationKind: "logical"},
		},
		Scenarios: []storage.ERScenario{
			{
				Title: "成员跨组织调转",
				Bindings: []storage.ERScenarioBinding{
					{Target: "biz_member", Columns: []string{"org_id"}},
					{Target: "sys_org", Columns: []string{"org_name"}},
				},
				SampleDatasets: []storage.ERScenarioSampleDataset{
					{
						Table: "biz_member",
						Rows: []map[string]any{
							{"id": 101, "org_id": 2, "full_name": "示例成员A"},
						},
					},
				},
				Steps: []storage.ERScenarioStep{
					{
						Title:             "1. 更新归属机构",
						Note:              "将示例成员的归属组织从 1 号切换至 2 号",
						FocusTables:       []string{"biz_member", "sys_org"},
						HighlightDatasets: []int{0},
						RowHighlights: []storage.ERScenarioRowHighlight{
							{DatasetIndex: 0, RowIndex: 0, Kind: "modified", ChangedColumns: []string{"org_id"}, Note: "org_id: 1 → 2"},
						},
					},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("创建图失败: %v", err)
	}

	rec, _ := svc.store.GetERDiagramForAccess(ctx, created.Diagram.ID, access)
	scenarios, _ := svc.store.ListERScenarios(ctx, created.Diagram.ID, access, true)

	// 1. A1 大白话业务视图 SVG：表头主显中文名，且折叠 insert_time/update_time/version 审计字段
	bizExp, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:       "svg",
		AudienceMode: "business",
	})
	if err != nil {
		t.Fatalf("业务视图导出失败: %v", err)
	}
	if !strings.Contains(bizExp.Content, "成员注册档案表") || !strings.Contains(bizExp.Content, "已折叠 3 个通用审计字段") {
		t.Fatalf("大白话业务视图未正确呈现中文主标题或折叠审计列")
	}

	// 2. A2 故事板连环画导出（storyboard_svg）
	sbExp, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:       "storyboard_svg",
		AudienceMode: "business",
		Scenarios:    scenarios,
	})
	if err != nil {
		t.Fatalf("故事板导出失败: %v", err)
	}
	if !strings.Contains(sbExp.Content, "故事板：成员跨组织调转") || !strings.Contains(sbExp.Content, "~变更") || !strings.Contains(sbExp.Content, "org_id: 1 → 2") {
		t.Fatalf("故事板 SVG 缺少步骤或行级变更高亮内容")
	}

	// 3. A3 SQL 执行计划叠加 ER 切片图（visualize_sql_on_er）
	vizRes, err := svc.VisualizeSQLOnER(ctx, VisualizeSQLOnERRequest{
		DiagramID:    created.Diagram.ID,
		SQL:          "SELECT e.full_name, o.org_name FROM biz_member e JOIN sys_org o ON e.org_id = o.id",
		Format:       "svg",
		AudienceMode: "business",
	}, access)
	if err != nil {
		t.Fatalf("VisualizeSQLOnER 失败: %v", err)
	}
	if !vizRes.ExplainExecuted || vizRes.HighRiskCount != 1 || len(vizRes.MatchedTables) != 2 {
		t.Fatalf("SQL 路径叠加分析摘要异常: %+v", vizRes)
	}
	if vizRes.Export == nil || !strings.Contains(vizRes.Export.Content, "Index Scan [pk_sys_org]") || !strings.Contains(vizRes.Export.Content, "⚠ Seq Scan") {
		t.Fatalf("SQL 路径叠加 SVG 未包含索引命中与全表扫描高风险遥测徽标")
	}
}

func boolPtr(b bool) *bool { return &b }

func TestV052_QA_BugFixesAndPolish(t *testing.T) {
	ctx := context.Background()
	svc, _, _, prof, access := setupV052TestEnv(t)

	// 1. Bug #1：中文长图名视觉 Diff 导出文件名按 rune 截断，严禁产生 UTF-8 乱码字节 (\uFFFD)
	leftRec := storage.SavedERDiagram{ID: "er-l", Name: "企业核心业务域与订单履约全周期数据架构设计蓝图V010"}
	rightRec := storage.SavedERDiagram{ID: "er-r", Name: "多租户统一账号权限安全审计与目录层级主数据模型V003"}
	cmp := CompareERDiagramSnapshots(
		leftRec, SavedERPayload{Version: 1}, nil,
		rightRec, SavedERPayload{Version: 1}, nil,
		EmitOptions{Dialect: core.DialectPostgres, QuoteMode: core.QuoteAuto},
	)
	for _, format := range []string{"svg", "docx", "markdown"} {
		exp, err := ExportERCompareDiff(cmp, ExportERCompareOptions{Format: format})
		if err != nil {
			t.Fatalf("ExportERCompareDiff(%s) 失败: %v", format, err)
		}
		if !utf8.ValidString(exp.Filename) || strings.ContainsRune(exp.Filename, '\uFFFD') {
			t.Fatalf("Diff 文件名存在 UTF-8 截断乱码: %q", exp.Filename)
		}
	}

	// 2. Polish #6：WrapDisplayText 保护英文标识符不断词
	wrapped := WrapDisplayText("用于多租户 account_org_id 与 authVerifier 字段关联校验", 22)
	joinedCheck := false
	for _, ln := range wrapped {
		if strings.Contains(ln, "account_org_id") {
			joinedCheck = true
		}
		if strings.HasSuffix(ln, "account_") || strings.HasSuffix(ln, "authVer") {
			t.Fatalf("英文标识符在行尾被强行截断: %#v", wrapped)
		}
	}
	if !joinedCheck {
		t.Fatalf("WrapDisplayText 拆分了 account_org_id: %#v", wrapped)
	}

	// 3. Polish #8b：diffTwoDataRows 完整保留 19 位时间戳不被截成 16 字符
	_, diffNote, _ := diffTwoDataRows(
		map[string]any{"id": 1, "expired_at": "2025-12-31 18:00:00"},
		map[string]any{"id": 1, "expired_at": "2026-06-30 23:59:59"},
	)
	if !strings.Contains(diffNote, "2025-12-31 18:00:00") || !strings.Contains(diffNote, "2026-06-30 23:59:59") {
		t.Fatalf("19 位时间戳被截断: %q", diffNote)
	}

	// 4. Bug #2 + Polish #7a/b/c：大白话业务视图 PK/FK 独立胶囊、保留安全语义列、故事板无 Emoji 豆腐块且表头汉化
	bizCreated, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "业务视图精修验证",
		Driver: "postgres",
		DraftTables: []ERDraftTableInput{
			{
				Table:   "biz_member",
				Comment: "成员基础档案表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键（64位雪花ID）"},
					{Name: "org_id", DataType: "bigint", IsForeignKey: true, Comment: "所属机构"},
					{Name: "cert_no", DataType: "varchar(128)", Comment: "证件号密文"},
					{Name: "remark", DataType: "text", Comment: "备注"},
					{Name: "insert_time", DataType: "timestamp", Comment: "创建时间"},
				},
			},
		},
		ColumnTags: []ERColumnTagPatch{
			{Table: "biz_member", Column: "cert_no", Tags: []string{"encrypted"}},
		},
		Scenarios: []storage.ERScenario{
			{
				Title: "成员证件加密建档",
				Bindings: []storage.ERScenarioBinding{
					{Target: "biz_member", Columns: []string{"org_id", "cert_no"}},
				},
				SampleDatasets: []storage.ERScenarioSampleDataset{
					{
						Table: "biz_member",
						Rows:  []map[string]any{{"id": 1, "org_id": 10, "cert_no": "***"}},
					},
				},
				Steps: []storage.ERScenarioStep{
					{
						Title:             "1. 建档入库",
						FocusTables:       []string{"biz_member"},
						HighlightDatasets: []int{0},
						RowHighlights: []storage.ERScenarioRowHighlight{
							{DatasetIndex: 0, RowIndex: 0, Kind: "added", Note: "写入加密档案"},
						},
					},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("创建测试图失败: %v", err)
	}
	bizRec, _ := svc.store.GetERDiagramForAccess(ctx, bizCreated.Diagram.ID, access)
	bizPayload, _ := ParseSavedERPayload(bizRec.PayloadJSON)
	// 紧凑模式 + business 视图必须保留含 semantic_tags 的 cert_no 列
	visCols, _, _ := VisibleEntityColumnsForAudience(bizPayload.Nodes[0].Entity, true, "business", nil)
	foundEncrypted := false
	for _, c := range visCols {
		if c.Name == "cert_no" {
			foundEncrypted = true
		}
	}
	if !foundEncrypted {
		t.Fatalf("business + compact 模式误折叠了带 encrypted 安全语义标签的 cert_no 列: %+v", visCols)
	}
	bizSVG, err := ExportERDiagram(bizRec, ExportERDiagramOptions{Format: "svg", AudienceMode: "business"})
	if err != nil {
		t.Fatalf("导出业务视图 SVG 失败: %v", err)
	}
	if strings.Contains(bizSVG.Content, "主主键") {
		t.Fatalf("业务视图仍存在黏连的“主主键”文案，应替换为独立 PK 胶囊徽标")
	}
	if !strings.Contains(bizSVG.Content, ">PK</text>") || !strings.Contains(bizSVG.Content, ">FK</text>") {
		t.Fatalf("业务视图缺少独立 PK/FK 胶囊徽标")
	}

	bizScenarios, _ := svc.store.ListERScenarios(ctx, bizRec.ID, access, true)
	sbOut, err := ExportERDiagram(bizRec, ExportERDiagramOptions{
		Format:       "storyboard_svg",
		AudienceMode: "business",
		Scenarios:    bizScenarios,
	})
	if err != nil {
		t.Fatalf("导出故事板 SVG 失败: %v", err)
	}
	if strings.Contains(sbOut.Content, "💡") {
		t.Fatalf("故事板仍包含会在 Linux rsvg-convert 渲染为豆腐块的 Emoji 💡")
	}
	if !strings.Contains(sbOut.Content, "注：第1行：写入加密档案") {
		t.Fatalf("故事板缺少纯矢量替代注释文案")
	}
	if !strings.Contains(sbOut.Content, ">所属机构</text>") || !strings.Contains(sbOut.Content, ">证件号密文</text>") {
		t.Fatalf("大白话业务视图故事板示例表表头未汉化为列中文注释")
	}

	// 5. Bug #3a/b + Polish #4：SQL 执行计划叠加图小表 Seq Scan 降级低风险、非相邻边走 U 形下通道且遥测胶囊完整显示耗时
	svc.SetSQLExplainer(func(ctx context.Context, connID, database, sqlText string, analyze bool, timeoutMs int) (*SQLPlanNode, string, []string, error) {
		return &SQLPlanNode{
			ID:        "n0",
			Operation: "Nested Loop",
			Children: []SQLPlanNode{
				{ID: "n1", Operation: "Seq Scan", Relation: "biz_catalog", EstimatedRows: 1, ActualRows: 1, ActualTimeMs: 0.01, RiskLevel: "high"},
				{ID: "n2", Operation: "Index Scan", Relation: "biz_node", IndexName: "idx_biz_node_catalog_code", EstimatedRows: 12, ActualRows: 12, ActualTimeMs: 0.04, RiskLevel: "low"},
				{ID: "n3", Operation: "Index Scan", Relation: "biz_node_mapping", IndexName: "idx_biz_node_mapping_src", EstimatedRows: 5, ActualRows: 5, ActualTimeMs: 0.02, RiskLevel: "low"},
				{ID: "n4", Operation: "Index Scan", Relation: "biz_node_alias", IndexName: "idx_biz_node_alias_cat", EstimatedRows: 3, ActualRows: 3, ActualTimeMs: 0.01, RiskLevel: "low"},
			},
		}, "postgres", nil, nil
	})
	sqlDiag, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "层级目录SQL叠加验证",
		ConnID: prof.ConnID,
		DraftTables: []ERDraftTableInput{
			{Table: "biz_catalog", Comment: "目录数据集", Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}}},
			{Table: "biz_node", Comment: "目录节点主表", Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}, {Name: "catalog_id", DataType: "bigint", IsForeignKey: true, Comment: "数据集ID"}}},
			{Table: "biz_node_mapping", Comment: "节点版本映射表", Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}, {Name: "catalog_id", DataType: "bigint", IsForeignKey: true, Comment: "数据集ID"}, {Name: "node_id", DataType: "bigint", IsForeignKey: true, Comment: "节点ID"}}},
			{Table: "biz_node_alias", Comment: "节点别名表", Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}, {Name: "catalog_id", DataType: "bigint", IsForeignKey: true, Comment: "数据集ID"}}},
		},
		Relations: []ERRelationInput{
			{Source: "biz_node", SourceColumn: "catalog_id", Target: "biz_catalog", TargetColumn: "id", RelationKind: "fk"},
			{Source: "biz_node_mapping", SourceColumn: "catalog_id", Target: "biz_catalog", TargetColumn: "id", RelationKind: "fk"},
			{Source: "biz_node_mapping", SourceColumn: "node_id", Target: "biz_node", TargetColumn: "id", RelationKind: "fk"},
			{Source: "biz_node_alias", SourceColumn: "catalog_id", Target: "biz_catalog", TargetColumn: "id", RelationKind: "fk"},
		},
	}, access)
	if err != nil {
		t.Fatalf("创建 SQL 叠加验证图失败: %v", err)
	}
	vizOut, err := svc.VisualizeSQLOnER(ctx, VisualizeSQLOnERRequest{
		DiagramID:    sqlDiag.Diagram.ID,
		SQL:          "SELECT * FROM biz_catalog d JOIN biz_node r ON r.catalog_id=d.id JOIN biz_node_mapping m ON m.catalog_id=d.id AND m.node_id=r.id JOIN biz_node_alias a ON a.catalog_id=d.id",
		Format:       "svg",
		AudienceMode: "business",
	}, access)
	if err != nil {
		t.Fatalf("VisualizeSQLOnER 失败: %v", err)
	}
	if vizOut.HighRiskCount != 0 {
		t.Fatalf("1 行小表 Seq Scan 应降级为 low 而非高风险，实际 HighRiskCount=%d steps=%+v", vizOut.HighRiskCount, vizOut.PathSteps)
	}
	if len(vizOut.PathSteps) == 0 || vizOut.PathSteps[0].Operation != "Seq Scan (小表)" || vizOut.PathSteps[0].RiskLevel != "low" {
		t.Fatalf("1 行小表 Seq Scan 降级标注异常: %+v", vizOut.PathSteps)
	}
	if vizOut.Export == nil || !strings.Contains(vizOut.Export.Content, "(0.01ms)") || !strings.Contains(vizOut.Export.Content, "(0.04ms)") {
		t.Fatalf("SQL 叠加图顶部遥测胶囊存在耗时截断")
	}
	// 验证非相邻同行边 (Card 3 -> Card 1) 走了圆角正交 U 形下通道 (含 Q 拐角命令) 而非穿透 Card 2
	if !strings.Contains(vizOut.Export.Content, " Q ") {
		t.Fatalf("非相邻跨卡连线未启用圆角正交绕行通道")
	}

	// 6. Polish #8a：audit_er_data_integrity 支持 ignore_values 过滤约定哨兵值（忽略孤儿键 999）
	auditDiag, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:          "孤儿哨兵忽略验证",
		ConnID:        prof.ConnID,
		IntrospectAll: boolPtr(true),
		Relations: []ERRelationInput{
			{Source: "biz_member", SourceColumn: "org_id", Target: "sys_org", TargetColumn: "id", RelationKind: "logical"},
		},
	}, access)
	if err != nil {
		t.Fatalf("自省建图失败: %v", err)
	}
	auditWithIgnore, err := svc.AuditERDataIntegrity(ctx, AuditERDataRequest{
		DiagramID:    auditDiag.Diagram.ID,
		IgnoreValues: []string{"999"},
	}, access)
	if err != nil {
		t.Fatalf("AuditERDataIntegrity(ignore_values) 失败: %v", err)
	}
	if auditWithIgnore.ViolatedChecks != 0 || len(auditWithIgnore.EdgeChecks) != 1 || auditWithIgnore.EdgeChecks[0].Status != "ok" {
		t.Fatalf("传入 ignore_values=[\"999\"] 后应跳过哨兵孤儿值，实际: %+v", auditWithIgnore)
	}
}
