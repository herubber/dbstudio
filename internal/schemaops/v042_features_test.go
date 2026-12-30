package schemaops

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestDDLEmitter_V042ChecksPartialIndexAndSQLiteRebuild(t *testing.T) {
	// 1. SQLite 同数量 CHECK 表达式变更必须触发整表重建（修复旧版只比较长度漏检 Bug）
	before := catalog.TableSchema{
		Name: "sys_user",
		Kind: catalog.KindTable,
		Columns: []catalog.ColumnDef{
			{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, Nullable: false},
			{Name: "status", DataType: "INTEGER", Nullable: false},
		},
		PrimaryKey: []string{"id"},
		Checks:     []catalog.CheckDef{{Name: "ck_status", Expression: "status IN (0, 1)"}},
	}
	after := before
	after.Checks = []catalog.CheckDef{{Name: "ck_status", Expression: "status IN (0, 1, 2)"}}

	planSQLite := EmitAlterTable(before, after, EmitOptions{Dialect: core.DialectSQLite})
	if !planSQLite.RequiresRebuild {
		t.Fatalf("SQLite 同数量 CHECK 表达式变化必须触发 RequiresRebuild，实际 false，statements=%v", planSQLite.Statements)
	}

	// 2. MySQL / Oracle 族不支持部分唯一索引：必须硬阻断而非静默生成全表 UNIQUE 锁死业务
	afterPartial := before
	afterPartial.Indexes = []catalog.IndexDef{
		{Name: "uk_phone_active", Columns: []string{"status"}, Unique: true, Where: "status = 0"},
	}
	planMySQL := EmitAlterTable(before, afterPartial, EmitOptions{Dialect: core.DialectMySQL})
	if len(planMySQL.BlockingErrors) == 0 {
		t.Fatalf("MySQL 部分唯一索引必须写入 BlockingErrors 阻断，实际为空，statements=%v", planMySQL.Statements)
	}
	for _, st := range planMySQL.Statements {
		if strings.Contains(strings.ToUpper(st), "UK_PHONE_ACTIVE") {
			t.Fatalf("MySQL 部分唯一索引被阻断后不应再生成 CREATE UNIQUE INDEX 语句: %s", st)
		}
	}

	// 3. PG / KingbaseES 支持 CHECK NOT VALID 与 OpClass + WHERE 部分唯一索引
	afterPG := before
	afterPG.Checks = []catalog.CheckDef{
		{Name: "ck_status", Expression: "status IN (0, 1)"},
		{Name: "ck_status_pos", Expression: "status >= 0", NotValid: true},
	}
	afterPG.Indexes = []catalog.IndexDef{
		{Name: "idx_status_pat", Columns: []string{"status"}, Unique: true, OpClass: "varchar_pattern_ops", Where: "status = 0", Concurrently: true},
	}
	planPG := EmitAlterTable(before, afterPG, EmitOptions{Dialect: core.DialectPostgres})
	joinedPG := strings.Join(planPG.Statements, "\n")
	if len(planPG.BlockingErrors) != 0 {
		t.Fatalf("PG 合法部分唯一索引不应被阻断: %v", planPG.BlockingErrors)
	}
	if !strings.Contains(joinedPG, "NOT VALID") || !strings.Contains(joinedPG, "CONCURRENTLY") || !strings.Contains(joinedPG, "varchar_pattern_ops") || !strings.Contains(joinedPG, "WHERE status = 0") {
		t.Fatalf("PG DDL 缺少 NOT VALID / CONCURRENTLY / OpClass / WHERE: %s", joinedPG)
	}
}

func TestERVisualAudit_HeaderCollisionBorderCrossingAndChineseTextWrap(t *testing.T) {
	// 1. 中文长便签自适应宽度不再写死 240px 导致 16 字即截断
	longBanner := SavedERAnnotation{
		ID:   "note-banner",
		Type: "textNote",
		Data: SavedERAnnotationData{
			Variant: "text",
			Text:    "核心平台架构 v2.0 全量 ER 2.0 架构总览图（含多租户组织与分类编码体系）",
			Color:   "blue",
		},
	}
	w, h := EstimateAnnotationSize(longBanner)
	if w <= 300 {
		t.Fatalf("中文大标题自适应宽度应大于 300px，实际 w=%.0f h=%.0f", w, h)
	}

	// 2. 检测前景枚举卡压住 groupZone 标题栏与骑墙跨压边框
	payload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{
				ID: "public.sys_org", Position: ERPosition{X: 100, Y: 100}, Width: 260,
				Entity: ERNode{ID: "public.sys_org", Schema: "public", Table: "sys_org", Columns: []ERColumn{{Name: "id", DataType: "bigint", IsPrimaryKey: true}}},
			},
		},
		Annotations: []SavedERAnnotation{
			{
				ID: "grp-1", Type: "groupZone", Position: ERPosition{X: 60, Y: 50}, Width: 420, Height: 260,
				Data: SavedERAnnotationData{Title: "组织域", Members: []string{"public.sys_org"}},
			},
			// 压住分组顶部 34px 标题栏
			{
				ID: "enum-hit-header", Type: "enumCard", Position: ERPosition{X: 120, Y: 55}, Width: 248, Height: 90,
				Data: SavedERAnnotationData{Title: "状态码", EnumItems: []EREnumItem{{Code: "0", Label: "正常"}}},
			},
			// 骑墙跨压分组右边框 (480)
			{
				ID: "enum-cross-border", Type: "enumCard", Position: ERPosition{X: 400, Y: 120}, Width: 248, Height: 90,
				Data: SavedERAnnotationData{Title: "类别码", EnumItems: []EREnumItem{{Code: "1", Label: "企业"}}},
			},
		},
	}
	diag := AnalyzeERDiagnostics(payload, 0, nil, nil)
	if len(diag.GroupHeaderCollisions) == 0 {
		t.Fatalf("应当检出 enum-hit-header 压住分组标题栏，实际 GroupHeaderCollisions 为空")
	}
	if len(diag.BorderCrossings) == 0 {
		t.Fatalf("应当检出 enum-cross-border 骑墙跨压分组边框，实际 BorderCrossings 为空")
	}
}

func TestERScenario_RowHighlightsSliceExportAndCompareSnapshots(t *testing.T) {
	payload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{
				ID: "public.biz_node", Position: ERPosition{X: 60, Y: 60}, Width: 260,
				Entity: ERNode{
					ID: "public.biz_node", Schema: "public", Table: "biz_node",
					Columns: []ERColumn{
						{Name: "node_code", DataType: "varchar(32)", IsPrimaryKey: true, SemanticTags: []string{"business_key"}},
						{Name: "status", DataType: "smallint"},
						{Name: "merged_into", DataType: "varchar(32)"},
					},
				},
			},
			{
				ID: "public.biz_node_alias", Position: ERPosition{X: 1800, Y: 1600}, Width: 260,
				Entity: ERNode{
					ID: "public.biz_node_alias", Schema: "public", Table: "biz_node_alias",
					Columns: []ERColumn{
						{Name: "source_code", DataType: "varchar(32)", IsPrimaryKey: true},
						{Name: "node_code", DataType: "varchar(32)", IsForeignKey: true},
					},
				},
			},
			{
				ID: "public.unrelated_log", Position: ERPosition{X: 2400, Y: 2200}, Width: 260,
				Entity: ERNode{
					ID: "public.unrelated_log", Schema: "public", Table: "unrelated_log",
					Columns: []ERColumn{{Name: "id", DataType: "bigint", IsPrimaryKey: true}},
				},
			},
		},
		Edges: []SavedEREdge{
			{ID: "e1", Source: "public.biz_node_alias", Target: "public.biz_node", Data: SavedEREdgeData{Origin: "fk", SourceColumn: "node_code", TargetColumn: "node_code"}},
		},
	}

	sc := storage.ERScenario{
		ID:    "scn_node_merge",
		Title: "分类编码转正演练",
		Bindings: []storage.ERScenarioBinding{
			{Target: "biz_node", Columns: []string{"node_code", "status", "merged_into"}},
			{Target: "biz_node_alias", Columns: []string{"source_code", "node_code"}},
		},
		SampleDatasets: []storage.ERScenarioSampleDataset{
			{
				Table:            "biz_node",
				HighlightColumns: []string{"node_code", "status", "merged_into"},
				Rows: []map[string]any{
					{"node_code": "NODE-1099", "status": 1, "merged_into": "NODE-1001"},
				},
			},
		},
		Steps: []storage.ERScenarioStep{
			{
				Title:       "标准编码转正",
				FocusTables: []string{"biz_node"},
				RowHighlights: []storage.ERScenarioRowHighlight{
					{DatasetIndex: 0, RowIndex: 0, Kind: "modified", ChangedColumns: []string{"status", "merged_into"}, Note: "status 0->1 并写入 merged_into"},
					{DatasetIndex: 0, RowIndex: 9, Kind: "added"}, // 故意越界，用于测试校验捕获
				},
			},
		},
	}

	// 1. row_highlights 越界校验
	rep := ValidateERScenarios(payload, "app_dev", "public", []storage.ERScenario{sc})
	if rep.WarningCount != 1 {
		t.Fatalf("期望捕获 1 个 row_index 越界警告，实际 rep=%+v", rep)
	}

	// 2. scenario_id 单场景聚焦切片导出（紧凑排版后排除 unrelated_log，且 HTML 含 row_highlights 渲染逻辑）
	rec := storage.SavedERDiagram{SavedERDiagramSummary: storage.SavedERDiagramSummary{ID: "d1", Name: "全量图", Database: "app_dev", Schema: "public"}}
	compact := true
	exp, err := renderERPayloadCore(rec, payload, ExportERDiagramOptions{
		Format:             "html",
		Scenarios:          []storage.ERScenario{sc},
		ScenarioID:         "scn_node_merge",
		CompactSliceLayout: &compact,
	})
	if err != nil {
		t.Fatalf("单场景切片导出 HTML 失败: %v", err)
	}
	if strings.Contains(exp.Content, "unrelated_log") {
		t.Fatalf("单场景切片导出不应包含无关表 unrelated_log")
	}
	if !strings.Contains(exp.Content, "row-modified") || !strings.Contains(exp.Content, "cell-changed") {
		t.Fatalf("离线 HTML 导出缺少行级 Diff 高亮样式")
	}

	// 3. 双图快照纯内存对比
	rightPayload := payload
	rightPayload.Nodes = append([]SavedERNode{}, payload.Nodes[:2]...) // 右图无 unrelated_log，修改 biz_node 的 status 类型
	rightCols := append([]ERColumn{}, rightPayload.Nodes[0].Entity.Columns...)
	rightCols[1].DataType = "integer"
	rightPayload.Nodes[0].Entity.Columns = rightCols

	cmp := CompareERDiagramSnapshots(
		rec, payload, []storage.ERScenario{sc},
		storage.SavedERDiagram{SavedERDiagramSummary: storage.SavedERDiagramSummary{ID: "d2", Name: "对照图"}},
		rightPayload, []storage.ERScenario{sc},
		EmitOptions{Dialect: core.DialectPostgres},
	)
	if cmp.Summary.IdenticalTables != 1 || cmp.Summary.DifferentTables != 1 || cmp.Summary.LeftOnlyTables != 1 {
		t.Fatalf("双图对比统计不符预期: %+v", cmp.Summary)
	}
}

func TestSampleEntityGraph_SQLiteMultiHopAndMasking(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "graph.db")

	store, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	sessMgr := session.NewManager(reg, store, 30*time.Second)
	defer sessMgr.CloseAll(ctx)
	cat := catalog.NewService(sessMgr)
	svc := NewService(sessMgr, cat, nil)
	svc.SetStore(store)

	connRec, err := store.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "sqlite-graph-test",
		Driver:   core.DialectSQLite,
		Database: dbFile,
	})
	if err != nil {
		t.Fatalf("保存测试连接失败: %v", err)
	}

	openRes, err := sessMgr.Open(ctx, session.OpenOptions{ConnID: connRec.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}
	defer sessMgr.Close(ctx, openRes.SessionID)

	initSQLs := []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE orgs (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, org_id INTEGER NOT NULL REFERENCES orgs(id), mobile TEXT, password_hash TEXT)`,
		`CREATE TABLE orders (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), amount INTEGER)`,
		`CREATE INDEX idx_orders_user_id ON orders(user_id)`,
		`INSERT INTO orgs (id, name) VALUES (10, '总部')`,
		`INSERT INTO users (id, org_id, mobile, password_hash) VALUES (1001, 10, '13812345678', 'secret_hash_xyz')`,
		`INSERT INTO orders (id, user_id, amount) VALUES (5001, 1001, 299)`,
	}
	if _, err := svc.ApplyDDLStatements(ctx, openRes.SessionID, initSQLs); err != nil {
		t.Fatalf("初始化测试表失败: %v", err)
	}

	res, err := svc.SampleEntityGraph(ctx, SampleEntityGraphRequest{
		SessionID:     openRes.SessionID,
		AnchorTable:   "users",
		AnchorKey:     map[string]any{"id": 1001},
		MaxHops:       1,
		Direction:     "both",
		PerTableLimit: 5,
		MaskSensitive: true,
	}, storage.ERDiagramAccessContext{IncludeAll: true, IsAdmin: true})
	if err != nil {
		t.Fatalf("SampleEntityGraph 执行失败: %v", err)
	}
	if res.TablesSampled != 3 || res.TotalRows != 3 {
		t.Fatalf("期望采样 3 表（users + 出向 orgs + 入向有索引 orders）共 3 行，实际 tables=%d rows=%d skipped=%+v",
			res.TablesSampled, res.TotalRows, res.SkippedEdges)
	}
	// 验证敏感列彻底脱敏（密码红抹、手机号打码）
	for _, ds := range res.SampleDatasets {
		if ds.Table == "users" {
			row := ds.Rows[0]
			if row["password_hash"] != "[REDACTED]" {
				t.Fatalf("password_hash 必须红抹为 [REDACTED]，实际: %v", row["password_hash"])
			}
			if row["mobile"] == "13812345678" {
				t.Fatalf("mobile 不应泄露明文手机号，实际: %v", row["mobile"])
			}
		}
	}
}

func TestV043_SnowflakePrecisionOmitEmptyMetaExemptAndSVGLabels(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "snowflake.db")

	store, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("打开配置库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	reg := driver.NewDefaultRegistry()
	sessMgr := session.NewManager(reg, store, 30*time.Second)
	defer sessMgr.CloseAll(ctx)
	cat := catalog.NewService(sessMgr)
	svc := NewService(sessMgr, cat, nil)
	svc.SetStore(store)

	connRec, err := store.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "sqlite-snowflake-test",
		Driver:   core.DialectSQLite,
		Database: dbFile,
	})
	if err != nil {
		t.Fatalf("保存测试连接失败: %v", err)
	}
	openRes, err := sessMgr.Open(ctx, session.OpenOptions{ConnID: connRec.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("打开 SQLite 会话失败: %v", err)
	}
	defer sessMgr.Close(ctx, openRes.SessionID)

	initSQLs := []string{
		`PRAGMA foreign_keys = ON`,
		`CREATE TABLE sys_user (
			id BIGINT PRIMARY KEY,
			pwd_hash VARCHAR(128),
			pwd_salt VARCHAR(64),
			pwd_iterations INTEGER,
			must_change_pwd BOOLEAN,
			credential_version INTEGER,
			shipping_status VARCHAR(32)
		)`,
		`CREATE TABLE empty_child (id BIGINT PRIMARY KEY, user_id BIGINT REFERENCES sys_user(id))`,
		`CREATE INDEX idx_empty_child_uid ON empty_child(user_id)`,
		`INSERT INTO sys_user VALUES (925563146779615234, '$2a$12$secret', 'salt_xyz', 600000, 0, 2, 'SHIPPED')`,
		`INSERT INTO sys_user VALUES (925563146779615235, '$2a$12$secret2', 'salt_abc', 600000, 1, 3, 'READY')`,
	}
	if _, err := svc.ApplyDDLStatements(ctx, openRes.SessionID, initSQLs); err != nil {
		t.Fatalf("初始化雪花测试表失败: %v", err)
	}

	// 1. 传入 json.Number 精确 19 位雪花 ID：成功命中、返回字符串防 JS 截断、过滤 0 行 empty_child、精准豁免元数据列
	res, err := svc.SampleEntityGraph(ctx, SampleEntityGraphRequest{
		SessionID:     openRes.SessionID,
		AnchorTable:   "sys_user",
		AnchorKey:     map[string]any{"id": json.Number("925563146779615234")},
		MaxHops:       1,
		Direction:     "both",
		PerTableLimit: 5,
		MaskSensitive: true,
	}, storage.ERDiagramAccessContext{IncludeAll: true, IsAdmin: true})
	if err != nil {
		t.Fatalf("雪花 ID 采样失败: %v", err)
	}
	if res.TablesSampled != 1 || len(res.SampleDatasets) != 1 {
		t.Fatalf("omit_empty_tables 默认 true 应过滤 0 行 empty_child，仅留 1 表，实际 tables=%d datasets=%d", res.TablesSampled, len(res.SampleDatasets))
	}
	row := res.SampleDatasets[0].Rows[0]
	if idStr, ok := row["id"].(string); !ok || idStr != "925563146779615234" {
		t.Fatalf("19 位雪花 ID 必须输出精确十进制字符串，实际: %T %v", row["id"], row["id"])
	}
	if row["pwd_hash"] != "[REDACTED]" || row["pwd_salt"] != "[REDACTED]" {
		t.Fatalf("真实密码哈希与盐必须红抹，实际: hash=%v salt=%v", row["pwd_hash"], row["pwd_salt"])
	}
	if row["pwd_iterations"] == "[REDACTED]" || row["credential_version"] == "[REDACTED]" || row["shipping_status"] != "SHIPPED" {
		t.Fatalf("非敏感元数据列与 shipping_status 不应被误杀，实际: %+v", row)
	}

	// 2. 传入已被浮点截断的大数字（0 行）应触发雪花截断专项诊断告警
	resMiss, err := svc.SampleEntityGraph(ctx, SampleEntityGraphRequest{
		SessionID:     openRes.SessionID,
		AnchorTable:   "sys_user",
		AnchorKey:     map[string]any{"id": float64(925563146779615200)},
		MaxHops:       1,
		MaskSensitive: true,
	}, storage.ERDiagramAccessContext{IncludeAll: true, IsAdmin: true})
	if err != nil {
		t.Fatalf("0 行诊断测试失败: %v", err)
	}
	if len(resMiss.Warnings) == 0 || !strings.Contains(strings.Join(resMiss.Warnings, " "), "IEEE-754") {
		t.Fatalf("疑似浮点截断 0 行应输出 IEEE-754 诊断提示，实际 warnings=%v", resMiss.Warnings)
	}

	// 3. profile_table 对相邻 19 位雪花 ID 的样本 Min/Max 必须精确无损
	prof, err := svc.ProfileTable(ctx, ProfileTableRequest{
		SessionID: openRes.SessionID,
		Table:     "sys_user",
	})
	if err != nil {
		t.Fatalf("ProfileTable 失败: %v", err)
	}
	for _, col := range prof.Columns {
		if col.Name == "id" {
			if col.MinValue != "925563146779615234" || col.MaxValue != "925563146779615235" {
				t.Fatalf("雪花 ID 精确 int64 Min/Max 失准: min=%q max=%q", col.MinValue, col.MaxValue)
			}
		}
	}

	// 4. SVG 平行双外键边标签零重叠 + 胶囊底板 + 长枚举码 enumCard 自适应拓宽
	svgPayload := SavedERPayload{
		Version: 1,
		Options: SavedEROptions{EdgeLabelMode: "compact"},
		Nodes: []SavedERNode{
			{
				ID: "a", Position: ERPosition{X: 60, Y: 60}, Width: 240,
				Entity: ERNode{ID: "a", Table: "biz_node", Columns: []ERColumn{
					{Name: "code", DataType: "varchar", IsPrimaryKey: true},
					{Name: "parent_code", DataType: "varchar"},
				}},
			},
			{
				ID: "b", Position: ERPosition{X: 460, Y: 80}, Width: 240,
				Entity: ERNode{ID: "b", Table: "biz_node_alias", Columns: []ERColumn{
					{Name: "source_code", DataType: "varchar", IsForeignKey: true},
					{Name: "target_code", DataType: "varchar", IsForeignKey: true},
				}},
			},
		},
		Edges: []SavedEREdge{
			{ID: "e1", Source: "b", Target: "a", SourceHandle: "col-l:source_code", TargetHandle: "col-r:code", Data: SavedEREdgeData{Origin: "fk", SourceColumn: "source_code", TargetColumn: "code"}},
			{ID: "e2", Source: "b", Target: "a", SourceHandle: "col-l:target_code", TargetHandle: "col-r:parent_code", Data: SavedEREdgeData{Origin: "fk", SourceColumn: "target_code", TargetColumn: "parent_code"}},
		},
		Annotations: []SavedERAnnotation{
			{
				ID: "enum-long", Type: "enumCard", Position: ERPosition{X: 780, Y: 60},
				Data: SavedERAnnotationData{
					Title: "长枚举码测试",
					Color: "blue",
					EnumItems: []EREnumItem{
						{Code: "VIRTUAL_PLACEHOLDER", Label: "虚拟占位分类节点"},
					},
				},
			},
		},
	}
	ew, _ := EstimateAnnotationSize(svgPayload.Annotations[0])
	if ew <= 248 {
		t.Fatalf("长枚举卡应自适应拓宽 > 248px，实际 %.0f", ew)
	}
	svg := RenderERSVGWithOptions(svgPayload, SVGRenderOptions{Theme: "dark"})
	if !strings.Contains(svg, `rx="4" fill="rgba(13,17,23,0.90)"`) {
		t.Fatalf("SVG 边标签缺少半透明圆角胶囊底板")
	}
	reLblY := regexp.MustCompile(`<text x="[^"]+" y="([0-9.]+)" text-anchor="middle" fill="#60a5fa" font-size="10"`)
	matches := reLblY.FindAllStringSubmatch(svg, -1)
	if len(matches) < 2 {
		t.Fatalf("期望渲染 2 条平行边标签，实际匹配 %d 条", len(matches))
	}
	y1, _ := strconv.ParseFloat(matches[0][1], 64)
	y2, _ := strconv.ParseFloat(matches[1][1], 64)
	if y1-y2 < 14 && y2-y1 < 14 {
		t.Fatalf("平行双外键边标签 Y 间距过近发生叠字: y1=%.1f y2=%.1f", y1, y2)
	}
}
