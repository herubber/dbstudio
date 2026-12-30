package schemaops

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/gif"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

func int64Ptr(v int64) *int64 { return &v }

func TestV054_BusinessAutoPushGuardrailsHeatAndVisualAudit(t *testing.T) {
	// 构造两个纵向紧挨的分组：研发紧凑模式下 0 碰撞；切到大白话业务视图 + 防呆红线后，上方表多展开 6 个安全列 + 2 条防呆红线，
	// 验证 PreparePayloadForVisualExport 自动刚性下推下方分组且 visual_audit 与实际渲染 100% 一致（0 碰撞、0 溢出、0 骑墙、不污染原坐标）。
	topEntity := ERNode{
		ID:            "biz_account_profile",
		Table:         "biz_account_profile",
		Comment:       "账号安全扩展档案表",
		EstimatedRows: int64Ptr(665400),
		Columns: []ERColumn{
			{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "档案主键"},
			{Name: "cert_enc", DataType: "varchar(128)", Comment: "证件密文", SemanticTags: []string{"encrypted"}},
			{Name: "cert_index", DataType: "varchar(64)", Comment: "证件盲索引", SemanticTags: []string{"blind_index"}},
			{Name: "cert_mask", DataType: "varchar(32)", Comment: "证件脱敏值", SemanticTags: []string{"masked"}},
			{Name: "phone_enc", DataType: "varchar(128)", Comment: "手机号密文", SemanticTags: []string{"encrypted"}},
			{Name: "phone_index", DataType: "varchar(64)", Comment: "手机号盲索引", SemanticTags: []string{"blind_index"}},
			{Name: "real_name", DataType: "varchar(64)", Comment: "真实姓名", SemanticTags: []string{"immutable"}},
			{Name: "is_del", DataType: "smallint", Comment: "逻辑删除"},
			{Name: "insert_time", DataType: "timestamp", Comment: "创建时间"},
		},
		Indexes: []catalog.IndexDef{
			{Name: "uk_account_cert_alive", Unique: true, Columns: []string{"cert_index"}, Where: "is_del = 0"},
		},
		Checks: []catalog.CheckDef{
			{Name: "ck_no_self_approve", Expression: "applicant_id <> approver_id"},
		},
	}
	bottomEntity := ERNode{
		ID:            "audit_oper_log",
		Table:         "audit_oper_log",
		Comment:       "操作审计流水表",
		EstimatedRows: int64Ptr(12500),
		Columns: []ERColumn{
			{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "日志ID"},
			{Name: "user_id", DataType: "bigint", IsForeignKey: true, Comment: "操作人ID"},
		},
	}

	payload := SavedERPayload{
		Version: 1,
		Options: SavedEROptions{CompactColumns: true, ShowComments: true},
		Nodes: []SavedERNode{
			{ID: "biz_account_profile", Position: ERPosition{X: 80, Y: 90}, Entity: topEntity},
			{ID: "audit_oper_log", Position: ERPosition{X: 80, Y: 250}, Entity: bottomEntity},
		},
		Edges: []SavedEREdge{
			{ID: "e1", Source: "audit_oper_log", Target: "biz_account_profile", Data: SavedEREdgeData{Origin: "custom", RelationKind: "logical", SourceColumn: "user_id", TargetColumn: "id"}},
		},
		Annotations: []SavedERAnnotation{
			{ID: "grp-top", Type: "groupZone", Position: ERPosition{X: 46, Y: 42}, Width: 376, Height: 170, Data: SavedERAnnotationData{Title: "域一：账号身份域", Color: "blue", Members: []string{"biz_account_profile"}}},
			{ID: "grp-bot", Type: "groupZone", Position: ERPosition{X: 46, Y: 215}, Width: 376, Height: 170, Data: SavedERAnnotationData{Title: "域二：审计追踪域", Color: "purple", Members: []string{"audit_oper_log"}}},
		},
	}

	origBotY := payload.Nodes[1].Position.Y
	rawJSON, _ := MarshalSavedERPayload(payload)
	rec := storage.SavedERDiagram{
		SavedERDiagramSummary: storage.SavedERDiagramSummary{ID: "er-v054-biz", Name: "防重叠大白话测试", Driver: "postgres"},
		PayloadJSON:           rawJSON,
	}

	out, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:             "svg",
		AudienceMode:       "business",
		ShowGuardrails:     true,
		ShowRowCounts:      true,
		IncludeVisualAudit: true,
	})
	if err != nil {
		t.Fatalf("导出大白话+防呆+体量 SVG 失败: %v", err)
	}
	if payload.Nodes[1].Position.Y != origBotY {
		t.Fatalf("导出过程不应修改原画布坐标: got=%.0f want=%.0f", payload.Nodes[1].Position.Y, origBotY)
	}
	if out.VisualAudit == nil {
		t.Fatalf("缺少 visual_audit")
	}
	if len(out.VisualAudit.Overlaps) != 0 || len(out.VisualAudit.GroupOverflows) != 0 ||
		len(out.VisualAudit.GroupHeaderCollisions) != 0 || len(out.VisualAudit.BorderCrossings) != 0 {
		t.Fatalf("全图大白话自动防重叠下推后应 0 碰撞 0 压盖，实际: %+v", out.VisualAudit)
	}
	for _, want := range []string{"防呆红线 (", "禁止自申自批", "存活数据防重", "66.5万行·大表", "1.2万行·审计"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("大白话+防呆+体量 SVG 缺少关键内容 %q", want)
		}
	}
}

func TestV054_L0DomainOverviewInteractiveHTMLAndDeck(t *testing.T) {
	ctx := context.Background()
	svc, _, _, prof, access := setupV052TestEnv(t)

	created, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:          "企业架构演示模型",
		Description:   "用于向业务方与评审方宣讲的分层核心架构",
		ConnID:        prof.ConnID,
		IntrospectAll: boolPtr(true),
		Relations: []ERRelationInput{
			{Source: "biz_member", SourceColumn: "org_id", Target: "sys_org", TargetColumn: "id", RelationKind: "logical", Note: "按所属机构归属隔离"},
		},
		Annotations: []ERAnnotationInput{
			{ID: "grp-org", Type: "groupZone", Title: "域一：组织机构主数据 (1 表)", Description: "组织机构与多租户主数据", Color: "blue", Members: []string{"sys_org"}},
			{ID: "grp-member", Type: "groupZone", Title: "域二：成员服务档案 (1 表)", Description: "成员建档与等级管理", Color: "emerald", Members: []string{"biz_member"}},
		},
		Views: []ERViewInput{
			{Name: "核心机构与成员专题", Description: "聚焦机构与成员基础档案归属关系", Tables: []string{"sys_org", "biz_member"}},
		},
		Scenarios: []storage.ERScenario{
			{
				Title: "成员建档与违规拦截演练",
				Bindings: []storage.ERScenarioBinding{
					{Target: "biz_member", Columns: []string{"org_id", "member_tier"}},
					{Target: "sys_org", Columns: []string{"org_name"}},
				},
				SampleDatasets: []storage.ERScenarioSampleDataset{
					{Table: "biz_member", Rows: []map[string]any{{"id": 101, "org_id": 1, "full_name": "示例成员A", "member_tier": 1}}},
				},
				Steps: []storage.ERScenarioStep{
					{
						Title:             "1. 正常建档注册",
						Note:              "新增示例成员A注册档案",
						FocusTables:       []string{"biz_member", "sys_org"},
						HighlightDatasets: []int{0},
						RowHighlights:     []storage.ERScenarioRowHighlight{{DatasetIndex: 0, RowIndex: 0, Kind: "added", Note: "建档成功"}},
					},
					{
						Title:        "2. 违规重复提交被数据库拦截",
						Note:         "相同证件号无法在存活态重复建档",
						StepKind:     "blocked",
						BlockedRule:  "uk_member_cert_alive",
						BlockedError: "SQLState=23505 | duplicate key value violates unique constraint",
						FocusTables:  []string{"biz_member"},
					},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("ComposeERDiagram 失败: %v", err)
	}
	rec, _ := svc.store.GetERDiagramForAccess(ctx, created.Diagram.ID, access)
	scenarios, _ := svc.store.ListERScenarios(ctx, rec.ID, access, true)

	// 1. L0 领域鸟瞰总览图 + 在线目录行数自动回填（ExportERDiagramWithContext）
	domExp, err := svc.ExportERDiagramWithContext(ctx, rec, ExportERDiagramOptions{
		Format:         "svg",
		ZoomLevel:      "domain",
		AudienceMode:   "business",
		ShowGuardrails: true,
		ShowRowCounts:  true,
	}, access)
	if err != nil {
		t.Fatalf("导出 L0 领域鸟瞰图失败: %v", err)
	}
	if !strings.HasSuffix(domExp.Filename, "_domain.svg") {
		t.Fatalf("L0 鸟瞰文件名应含 _domain.svg: %s", domExp.Filename)
	}
	for _, want := range []string{"L0 领域鸟瞰总览", "er-domain-card", "按所属机构归属隔离 (1)", "体量 4行"} {
		if !strings.Contains(domExp.Content, want) {
			t.Fatalf("L0 领域鸟瞰图缺少预期内容 %q", want)
		}
	}

	// 2. 离线交互式 HTML：验证内置「研发 ⇄ 大白话」秒切、「▶ 自动播放」、红盾拦截卡且 0 外网 CDN
	htmlExp, err := svc.ExportERDiagramWithContext(ctx, rec, ExportERDiagramOptions{
		Format:         "html",
		AudienceMode:   "business",
		ShowGuardrails: true,
		ShowRowCounts:  true,
		Scenarios:      scenarios,
	}, access)
	if err != nil {
		t.Fatalf("导出离线交互 HTML 失败: %v", err)
	}
	for _, want := range []string{"id=\"btnAudience\"", "id=\"svgDevDark\"", "id=\"svgBizDark\"", "▶ 自动播放", "blocked-alert"} {
		if !strings.Contains(htmlExp.Content, want) {
			t.Fatalf("离线交互式 HTML 缺少预期特性 %q", want)
		}
	}
	cleanHTML := strings.ReplaceAll(htmlExp.Content, "http://www.w3.org/2000/svg", "")
	if strings.Contains(cleanHTML, "https://") || strings.Contains(cleanHTML, "http://") {
		t.Fatalf("离线 HTML 违反零外网 CDN 红线！")
	}

	// 3. 一键架构宣讲 Deck (format="deck_html")：串联 L0/L1/L2/L3 + 键盘翻页 + 自动播放 + 0 外网 CDN
	deckExp, err := svc.ExportERDiagramWithContext(ctx, rec, ExportERDiagramOptions{
		Format:         "deck_html",
		AudienceMode:   "business",
		ShowGuardrails: true,
		ShowRowCounts:  true,
		Scenarios:      scenarios,
	}, access)
	if err != nil {
		t.Fatalf("导出架构宣讲 Deck 失败: %v", err)
	}
	if !strings.HasSuffix(deckExp.Filename, "_architecture_deck.html") {
		t.Fatalf("Deck 文件名异常: %s", deckExp.Filename)
	}
	for _, want := range []string{"L0 鸟瞰总览", "L1 专题子图", "L2 场景故事板", "L3 质量与红线成绩单", "▶ 自动播放", "ArrowRight", "@media print", "已被数据库物理拦截"} {
		if !strings.Contains(deckExp.Content, want) {
			t.Fatalf("架构宣讲 Deck 缺少核心页面或交互 %q", want)
		}
	}
	cleanDeck := strings.ReplaceAll(deckExp.Content, "http://www.w3.org/2000/svg", "")
	if strings.Contains(cleanDeck, "https://") || strings.Contains(cleanDeck, "http://") {
		t.Fatalf("宣讲 Deck 违反零外网 CDN 红线！")
	}

	// 4. 单步聚焦大图（step_index=2 聚焦红盾拦截步）+ 纯 Go 动态 GIF（storyboard_gif）
	step2Exp, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:       "storyboard_svg",
		AudienceMode: "business",
		ScenarioID:   scenarios[0].ID,
		StepIndex:    2,
		Scenarios:    scenarios,
	})
	if err != nil {
		t.Fatalf("单步聚焦故事板导出失败: %v", err)
	}
	if !strings.HasSuffix(step2Exp.Filename, "_storyboard_step2.svg") {
		t.Fatalf("单步聚焦文件名应含 _step2: %s", step2Exp.Filename)
	}
	for _, want := range []string{"故事板聚焦 [第 2 / 2 步]", "已被数据库物理拦截", "uk_member_cert_alive"} {
		if !strings.Contains(step2Exp.Content, want) {
			t.Fatalf("单步红盾聚焦故事板缺少内容 %q", want)
		}
	}

	gifExp, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:       "storyboard_gif",
		AudienceMode: "business",
		ScenarioID:   scenarios[0].ID,
		Scenarios:    scenarios,
	})
	if err != nil {
		t.Fatalf("storyboard_gif 导出失败: %v", err)
	}
	if gifExp.Format == "storyboard_gif" {
		rawGIF, dErr := base64.StdEncoding.DecodeString(gifExp.BinaryBase64)
		if dErr != nil || !bytes.HasPrefix(rawGIF, []byte("GIF8")) {
			t.Fatalf("storyboard_gif 载荷不是合法 GIF: err=%v len=%d", dErr, len(rawGIF))
		}
		decoded, gErr := gif.DecodeAll(bytes.NewReader(rawGIF))
		if gErr != nil || len(decoded.Image) != 2 {
			t.Fatalf("storyboard_gif 帧解码异常: err=%v frames=%d", gErr, len(decoded.Image))
		}
	}
}

func TestV054_RecordScenarioDiffExpectErrorBlockedStep(t *testing.T) {
	ctx := context.Background()
	svc, st, reg, _, access := setupV052TestEnv(t)

	// 新建一张带 CHECK (applicant_id <> approver_id) 物理防呆约束的审批表验证真库反面教材拦截录制
	dbPath := filepath.Join(t.TempDir(), "approval_guard.db")
	prof, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "sqlite-guard",
		Driver:   core.DialectSQLite,
		FilePath: dbPath,
	})
	if err != nil {
		t.Fatalf("保存连接失败: %v", err)
	}
	conn, err := reg.Open(ctx, core.ConnectionProfile{ConnID: prof.ConnID, Driver: core.DialectSQLite, FilePath: dbPath})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if _, err := conn.ExecPlain(ctx, `
		CREATE TABLE approval_ticket (
			id INTEGER PRIMARY KEY,
			applicant_id INTEGER NOT NULL,
			approver_id INTEGER,
			status TEXT NOT NULL,
			CHECK (approver_id IS NULL OR applicant_id <> approver_id)
		);
	`); err != nil {
		t.Fatalf("建表失败: %v", err)
	}
	_ = conn.Close()

	// 1. 正常步骤 + 反面自申自批拦截步骤 + 后续正常审批步骤（验证 SAVEPOINT 回滚后事务依然健康）
	res, err := svc.RecordScenarioDiff(ctx, RecordScenarioDiffRequest{
		ConnID: prof.ConnID,
		Title:  "禁止自申自批防呆红线实证演练",
		WatchTables: []RecordScenarioWatchTable{
			{Table: "approval_ticket", Where: "id = 1"},
		},
		DMLSteps: []RecordScenarioDMLStep{
			{
				Title: "1. 员工提交申请",
				SQL:   "INSERT INTO approval_ticket (id, applicant_id, approver_id, status) VALUES (1, 1001, NULL, 'PENDING');",
			},
			{
				Title:            "2. 违规尝试自己审批自己",
				SQL:              "UPDATE approval_ticket SET approver_id = 1001, status = 'APPROVED' WHERE id = 1;",
				ExpectError:      true,
				GuardrailSummary: "申请人 1001 试图自我审批，触发数据库 CHECK 物理约束当场拒签！",
			},
			{
				Title: "3. 主管正常审批通过",
				SQL:   "UPDATE approval_ticket SET approver_id = 2002, status = 'APPROVED' WHERE id = 1;",
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("含 expect_error 的场景录制失败: %v", err)
	}
	if !res.RolledBack || res.BlockedStepCount != 1 || res.AddedRowCount != 1 || res.ModifiedRowCount != 1 {
		t.Fatalf("录制计数或回滚状态异常: %+v", res)
	}
	if len(res.Scenario.Steps) != 4 || res.Scenario.Steps[2].StepKind != "blocked" || res.Scenario.Steps[2].BlockedRule == "" {
		t.Fatalf("反面步骤未正确记录为 blocked 红盾卡: %+v", res.Scenario.Steps)
	}

	// 2. 验证：若 expect_error=true 的 SQL 却意外执行成功，必须明确报错提醒防呆约束缺失
	_, err = svc.RecordScenarioDiff(ctx, RecordScenarioDiffRequest{
		ConnID:      prof.ConnID,
		WatchTables: []RecordScenarioWatchTable{{Table: "approval_ticket"}},
		DMLSteps: []RecordScenarioDMLStep{
			{
				Title:       "预期拦截但实际合法的 SQL",
				SQL:         "INSERT INTO approval_ticket (id, applicant_id, approver_id, status) VALUES (9, 1001, 2002, 'APPROVED');",
				ExpectError: true,
			},
		},
	}, access)
	if err == nil || !strings.Contains(err.Error(), "意外执行成功") {
		t.Fatalf("预期 expect_error 意外成功时返回明确告警，实际 err=%v", err)
	}

	// 3. 验证 v0.5.5 因果基线隐藏：Step 0 (step_index=1) 不应剧透 Step 1 才 added 插入的行，应显示“初始基线为空”
	recDummy := storage.SavedERDiagram{SavedERDiagramSummary: storage.SavedERDiagramSummary{ID: "er-causal", Name: "因果验证"}}
	step0SVG := RenderERScenarioStoryboardSVGWithOptions(recDummy, SavedERPayload{Version: 1}, res.Scenario, StoryboardRenderOptions{
		Theme:     "dark",
		StepIndex: 1,
	})
	if !strings.Contains(step0SVG, "初始基线为空") {
		t.Fatalf("Step 0 初始基线未隐藏后续步骤才 added 插入的行！")
	}
	step1SVG := RenderERScenarioStoryboardSVGWithOptions(recDummy, SavedERPayload{Version: 1}, res.Scenario, StoryboardRenderOptions{
		Theme:     "dark",
		StepIndex: 2,
	})
	if !strings.Contains(step1SVG, "1001") || !strings.Contains(step1SVG, "+新增") {
		t.Fatalf("Step 1 应展示刚新增的记录 1001！")
	}
}

func TestV055_StackedGroupTablesZeroHeaderCollisionAndL0OrdinalOrder(t *testing.T) {
	// 1. 复现 v0.5.4 实测场景：上方分组内有 2 张纵向叠放的表（上方表 + 下方多安全列+防呆表），
	// 组内表推开后紧接下方另一分组；验证修复后 group_header_collisions == 0！
	n1 := SavedERNode{
		ID:       "biz_identity_bind",
		Position: ERPosition{X: 100, Y: 90},
		Entity: ERNode{
			ID: "biz_identity_bind", Table: "biz_identity_bind", Comment: "外部身份绑定表",
			Columns: []ERColumn{
				{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"},
				{Name: "user_id", DataType: "bigint", IsForeignKey: true, Comment: "用户ID"},
				{Name: "subject_cipher", DataType: "varchar(128)", Comment: "主体密文", SemanticTags: []string{"encrypted"}},
				{Name: "subject_index", DataType: "varchar(64)", Comment: "主体盲索引", SemanticTags: []string{"blind_index"}},
			},
			Checks: []catalog.CheckDef{{Name: "ck_sub", Expression: "subject_cipher <> ''"}},
		},
	}
	n2 := SavedERNode{
		ID:       "biz_account_profile",
		Position: ERPosition{X: 100, Y: 230},
		Entity: ERNode{
			ID: "biz_account_profile", Table: "biz_account_profile", Comment: "账号安全档案表",
			Columns: []ERColumn{
				{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"},
				{Name: "cert_enc", DataType: "varchar(128)", Comment: "证件密文", SemanticTags: []string{"encrypted"}},
				{Name: "cert_idx", DataType: "varchar(64)", Comment: "证件盲索引", SemanticTags: []string{"blind_index"}},
				{Name: "cert_mask", DataType: "varchar(32)", Comment: "证件脱敏", SemanticTags: []string{"masked"}},
				{Name: "phone_enc", DataType: "varchar(128)", Comment: "手机密文", SemanticTags: []string{"encrypted"}},
				{Name: "phone_idx", DataType: "varchar(64)", Comment: "手机盲索引", SemanticTags: []string{"blind_index"}},
				{Name: "phone_mask", DataType: "varchar(32)", Comment: "手机脱敏", SemanticTags: []string{"masked"}},
			},
			Checks: []catalog.CheckDef{{Name: "ck_p", Expression: "cert_enc <> ''"}},
		},
	}
	n3 := SavedERNode{
		ID:       "biz_permission",
		Position: ERPosition{X: 100, Y: 430},
		Entity: ERNode{
			ID: "biz_permission", Table: "biz_permission", Comment: "权限字典表",
			Columns: []ERColumn{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}},
		},
	}
	p := SavedERPayload{
		Version: 1,
		Options: SavedEROptions{CompactColumns: true, ShowComments: true},
		Nodes:   []SavedERNode{n1, n2, n3},
		Annotations: []SavedERAnnotation{
			{ID: "g2", Type: "groupZone", Position: ERPosition{X: 66, Y: 42}, Width: 380, Height: 340, Data: SavedERAnnotationData{Title: "② 账号与外部身份 (2 表)", Color: "blue", Members: []string{"biz_identity_bind", "biz_account_profile"}}},
			{ID: "g4", Type: "groupZone", Position: ERPosition{X: 66, Y: 382}, Width: 380, Height: 160, Data: SavedERAnnotationData{Title: "④ 权限控制域 (1 表)", Color: "purple", Members: []string{"biz_permission"}}},
		},
	}
	raw, _ := MarshalSavedERPayload(p)
	rec := storage.SavedERDiagram{SavedERDiagramSummary: storage.SavedERDiagramSummary{ID: "er-stack", Name: "纵向叠放测试"}, PayloadJSON: raw}
	exp, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:             "svg",
		AudienceMode:       "business",
		ShowGuardrails:     true,
		IncludeVisualAudit: true,
	})
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	if exp.VisualAudit == nil || len(exp.VisualAudit.Overlaps) != 0 || len(exp.VisualAudit.GroupHeaderCollisions) != 0 || len(exp.VisualAudit.GroupOverflows) != 0 {
		t.Fatalf("期望组内叠放表在大白话+防呆模式下 0 碰撞 0 压标题栏，实际: %+v", exp.VisualAudit)
	}

	// 2. 验证 L0 鸟瞰图按 ①..⑧ 语义排序且彻底消除「1 ①」重复前缀
	pL0 := SavedERPayload{
		Version: 1,
		Nodes:   []SavedERNode{n1, n3},
		Annotations: []SavedERAnnotation{
			// 故意把 ⑧ 放在更靠上/靠左的位置，检验仍按语义序号排在 ② 之后
			{ID: "g8", Type: "groupZone", Position: ERPosition{X: 40, Y: 20}, Data: SavedERAnnotationData{Title: "⑧ 统一门户域 (1 表)", Color: "purple", Members: []string{"biz_permission"}}},
			{ID: "g2", Type: "groupZone", Position: ERPosition{X: 400, Y: 300}, Data: SavedERAnnotationData{Title: "② 账号与外部身份 (1 表)", Color: "blue", Members: []string{"biz_identity_bind"}}},
		},
	}
	l0SVG := RenderERDomainOverviewSVG(rec, pL0, SVGRenderOptions{Theme: "dark", AudienceMode: "business"})
	if strings.Contains(l0SVG, "② ") || strings.Contains(l0SVG, "⑧ ") {
		t.Fatalf("L0 鸟瞰图卡片标题应剥离前导带圈序号防止与左侧圆标重复")
	}
	idx2 := strings.Index(l0SVG, "账号与外部身份")
	idx8 := strings.Index(l0SVG, "统一门户域")
	if idx2 < 0 || idx8 < 0 || idx2 > idx8 {
		t.Fatalf("L0 鸟瞰图应按语义序号 ② 排在 ⑧ 之前: idx2=%d idx8=%d", idx2, idx8)
	}
}
