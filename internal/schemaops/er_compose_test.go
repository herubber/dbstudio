package schemaops

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func setupERTestEnv(t *testing.T) (*Service, *storage.Store, *session.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := storage.Open(dir, nil)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	dbFile := filepath.Join(dir, "biz.db")
	conn, err := st.SaveConnection(context.Background(), core.ConnectionProfile{
		Name:     "biz-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: dbFile,
	})
	if err != nil {
		t.Fatalf("save conn: %v", err)
	}

	drivers := driver.NewDefaultRegistry()
	sessions := session.NewManager(drivers, st, -1)
	t.Cleanup(func() { sessions.CloseAll(context.Background()) })

	openRes, err := sessions.Open(context.Background(), session.OpenOptions{
		ConnID: conn.ConnID,
		Mode:   session.ModeEphemeral,
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	err = sessions.WithConn(context.Background(), openRes.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		ddls := []string{
			`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL UNIQUE, nickname TEXT)`,
			`CREATE TABLE orders (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL, total_cents INTEGER NOT NULL DEFAULT 0)`,
		}
		for _, d := range ddls {
			if _, e := c.Exec(context.Background(), d); e != nil {
				return e
			}
		}
		return nil
	})
	sessions.Close(context.Background(), openRes.SessionID)
	if err != nil {
		t.Fatalf("init sqlite schema: %v", err)
	}

	cat := catalog.NewService(sessions)
	svc := NewService(sessions, cat, nil)
	svc.SetStore(st)
	return svc, st, sessions, conn.ConnID
}

func TestComposePatchExportInferAndDiffERFullLifecycle(t *testing.T) {
	svc, st, sessions, connID := setupERTestEnv(t)
	ctx := context.Background()
	access := storage.ERDiagramAccessContext{UserID: "builtin-admin", Username: "admin", IsAdmin: true, IncludeAll: true}
	nullableFalse := false
	bend := 0.15

	// 1. Dry-run 混合三态构图：线上自省表 (users, orders) + 设计态草稿表 (order_items) + 弱关联 + 规划外键 + 分组 members + 相对定位便签 + 故意拼错列名验证提示
	dryRes, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:             "电商核心模型",
		Description:      "线上真实表 + 新需求草稿表混合设计",
		ConnID:           connID,
		IntrospectTables: []string{"users", "orders"},
		DraftTables: []ERDraftTableInput{
			{
				Table:   "order_items",
				Comment: "订单明细（待落库草稿）",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, AutoIncrement: true},
					{Name: "order_id", DataType: "INTEGER", Nullable: &nullableFalse, Comment: "所属订单"},
					{Name: "sku_code", DataType: "TEXT", Nullable: &nullableFalse, Unique: true, DefaultExpr: "'UNKNOWN'"},
				},
			},
		},
		Relations: []ERRelationInput{
			{
				Source:       "orders",
				Target:       "users",
				SourceColumn: "user_id",
				TargetColumn: "id",
				RelationKind: "logical",
				Cardinality:  "N:1",
				Note:         "业务弱关联下单人",
				PathType:     "smoothstep",
				BendOffset:   &bend,
			},
			{
				Source:       "order_items",
				Target:       "orders",
				SourceColumn: "order_id",
				TargetColumn: "id",
				RelationKind: "planned_fk",
				Cardinality:  "N:1",
				Note:         "规划落库外键",
				OnDelete:     "CASCADE",
			},
			{
				// 故意拼错列名检验防幻觉提示（uid -> user_id）
				Source:       "orders",
				Target:       "users",
				SourceColumn: "user_idd",
				TargetColumn: "id",
				RelationKind: "logical",
				Note:         "拼写演练",
			},
		},
		Annotations: []ERAnnotationInput{
			{
				Type:        "groupZone",
				Title:       "交易核心域",
				Description: "订单与明细",
				Members:     []string{"orders", "order_items"},
				Color:       "purple",
			},
			{
				Type:     "textNote",
				Text:     "orders.user_id 由应用层维护一致性，不建物理外键",
				AttachTo: "orders",
				Color:    "amber",
			},
		},
		DryRun: true,
	}, access)
	if err != nil {
		t.Fatalf("dry-run compose failed: %v", err)
	}
	if !dryRes.DryRun || dryRes.Stats.RealTables != 2 || dryRes.Stats.DraftTables != 1 {
		t.Fatalf("unexpected dry-run stats: %+v", dryRes.Stats)
	}
	foundSuggestion := false
	for _, w := range dryRes.Diagnostics.Warnings {
		if strings.Contains(w, "user_id") {
			foundSuggestion = true
		}
	}
	if !foundSuggestion {
		t.Fatalf("expected closest column warning for user_idd, got %+v", dryRes.Diagnostics.Warnings)
	}
	// dry-run 绝不落库
	savedList, _ := st.ListERDiagrams(ctx, storage.ERDiagramFilter{})
	if len(savedList) != 0 {
		t.Fatalf("dry_run must not persist diagram")
	}

	// 2. 正式落库（去掉错误拼写线，显式测试相对定位 place 与手动坐标覆盖）
	created, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:             "电商核心模型",
		ConnID:           connID,
		IntrospectTables: []string{"users", "orders"},
		DraftTables: []ERDraftTableInput{
			{
				Table:   "order_items",
				Comment: "订单明细草稿",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, AutoIncrement: true},
					{Name: "order_id", DataType: "INTEGER", Nullable: &nullableFalse},
					{Name: "sku_code", DataType: "TEXT", Nullable: &nullableFalse, Unique: true, DefaultExpr: "'UNKNOWN'"},
				},
				Place: &RelativePlacement{Near: "orders", Side: "right", Gap: 80},
			},
		},
		Relations: []ERRelationInput{
			{Source: "orders", Target: "users", SourceColumn: "user_id", TargetColumn: "id", RelationKind: "logical", Note: "弱关联"},
			{Source: "order_items", Target: "orders", SourceColumn: "order_id", TargetColumn: "id", RelationKind: "planned_fk", OnDelete: "CASCADE"},
		},
		Annotations: []ERAnnotationInput{
			{Type: "groupZone", Title: "交易域", Members: []string{"orders", "order_items"}, Color: "blue"},
		},
		NodeStyles: []ERNodeStyleInput{
			{Table: "users", Position: &ERPosition{X: 80, Y: 100}, Width: 320},
		},
	}, access)
	if err != nil {
		t.Fatalf("compose failed: %v", err)
	}
	if len(created.Diagnostics.Overlaps) != 0 {
		t.Fatalf("expected zero overlaps on well-placed diagram, got %+v", created.Diagnostics.Overlaps)
	}
	if len(created.Diagnostics.GroupOverflows) != 0 {
		t.Fatalf("expected auto-fit groupZone zero overflow, got %+v", created.Diagnostics.GroupOverflows)
	}

	rec, err := st.GetERDiagram(ctx, created.Diagram.ID)
	if err != nil {
		t.Fatalf("get saved ER: %v", err)
	}

	// 3. 测试 4 种导出格式（DDL 必须跳过 logical 弱关联、仅导草稿表并保留 AUTOINCREMENT/DEFAULT/UNIQUE）
	ddlExp, err := ExportERDiagram(rec, ExportERDiagramOptions{Format: "ddl", TargetDialect: core.DialectPostgres, DDLScope: "draft_only"})
	if err != nil {
		t.Fatalf("export ddl failed: %v", err)
	}
	if !strings.Contains(ddlExp.Content, "CREATE TABLE") || !strings.Contains(ddlExp.Content, "order_items") || !strings.Contains(ddlExp.Content, "FOREIGN KEY") {
		t.Fatalf("ddl export missing expected statements:\n%s", ddlExp.Content)
	}
	if strings.Contains(ddlExp.Content, "user_id") {
		t.Fatalf("logical weak relation should NOT be emitted as physical FK DDL:\n%s", ddlExp.Content)
	}

	mmdExp, err := ExportERDiagram(rec, ExportERDiagramOptions{Format: "mermaid"})
	if err != nil || !strings.Contains(mmdExp.Content, "erDiagram") || !strings.Contains(mmdExp.Content, "..") {
		t.Fatalf("mermaid export mismatch:\n%s", mmdExp.Content)
	}

	svgExp, err := ExportERDiagram(rec, ExportERDiagramOptions{Format: "svg"})
	if err != nil || !strings.Contains(svgExp.Content, "<svg") || !strings.Contains(svgExp.Content, "[草稿]") || !strings.Contains(svgExp.Content, "#10b981") {
		t.Fatalf("svg export missing draft badge or planned_fk stroke:\n%s", svgExp.Content)
	}

	mdExp, err := ExportERDiagram(rec, ExportERDiagramOptions{Format: "markdown"})
	if err != nil || !strings.Contains(mdExp.Content, "业务弱关联") || !strings.Contains(mdExp.Content, "```mermaid") || !strings.Contains(mdExp.Content, "数据字典") {
		t.Fatalf("markdown export mismatch:\n%s", mdExp.Content)
	}

	// 4. 测试确定性隐式关联推理（在仅有实库无外键的库中应高置信度检出 orders.user_id -> users.id）
	inferRes, err := svc.InferERRelations(ctx, InferERRelationsRequest{ConnID: connID}, access)
	if err != nil {
		t.Fatalf("infer relations failed: %v", err)
	}
	foundInfer := false
	for _, c := range inferRes.Candidates {
		if c.SourceTable == "orders" && c.TargetTable == "users" && c.Confidence == "high" {
			foundInfer = true
		}
	}
	if !foundInfer {
		t.Fatalf("expected high-confidence inferred orders.user_id -> users.id, got %+v", inferRes.Candidates)
	}

	// 5. 测试二期 DiffERWithDB：order_items 应报告 uncreated_draft 并直出 SQLite 建表 DDL
	diff1, err := svc.DiffERWithDB(ctx, created.Diagram.ID, access)
	if err != nil {
		t.Fatalf("diff with db failed: %v", err)
	}
	if diff1.InSync || len(diff1.TableDiffs) == 0 || diff1.TableDiffs[0].Status != "uncreated_draft" {
		t.Fatalf("expected uncreated_draft in diff report, got %+v", diff1)
	}

	// 6. 测试权威 PreviewForeignKeyDDL（SQLite 不支持 ALTER TABLE ADD FK，必须返回整表重建 RequiresRebuild=true）
	openRes, _ := sessions.Open(ctx, session.OpenOptions{ConnID: connID, Mode: session.ModeEphemeral})
	fkPlan, err := svc.PreviewForeignKeyDDL(ctx, PreviewERForeignKeyRequest{
		SessionID:   openRes.SessionID,
		SourceTable: "orders",
		TargetTable: "users",
		ColumnPairs: []ERColumnPair{{SourceColumn: "user_id", TargetColumn: "id"}},
		FKName:      "fk_orders_user",
	})
	sessions.Close(ctx, openRes.SessionID)
	if err != nil {
		t.Fatalf("preview fk ddl failed: %v", err)
	}
	if !fkPlan.RequiresRebuild || len(fkPlan.Statements) == 0 {
		t.Fatalf("sqlite FK preview must trigger safe rebuild plan, got %+v", fkPlan)
	}

	// 7. 把草稿表真正建到库里后，执行 PatchERDiagram(refresh_from_db: true) 验证草稿自动转正且保留原有 users 手工坐标 (80, 100)
	openRes2, _ := sessions.Open(ctx, session.OpenOptions{ConnID: connID, Mode: session.ModeEphemeral})
	_ = sessions.WithConn(ctx, openRes2.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		_, e := c.Exec(ctx, `CREATE TABLE order_items (id INTEGER PRIMARY KEY AUTOINCREMENT, order_id INTEGER NOT NULL, sku_code TEXT NOT NULL)`)
		return e
	})
	sessions.Close(ctx, openRes2.SessionID)

	patched, err := svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID:           created.Diagram.ID,
		ExpectedUpdatedAtMs: created.Diagram.UpdatedAtMs,
		RefreshFromDB:       true,
	}, access)
	if err != nil {
		t.Fatalf("patch refresh_from_db failed: %v", err)
	}
	if patched.Stats.DraftTables != 0 || patched.Stats.RealTables != 3 {
		t.Fatalf("expected draft table promoted to real table, stats=%+v", patched.Stats)
	}
	// 验证手工坐标保留
	for _, b := range patched.Diagnostics.NodeBounds {
		if b.ID == "users" && (b.X != 80 || b.Y != 100) {
			t.Fatalf("expected users manual position (80,100) preserved, got (%.0f,%.0f)", b.X, b.Y)
		}
	}
}

func TestERApplyDDLSafeAdditiveAndRichVisualRender(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "apply_visual.db")

	st, err := storage.Open(tmpDir, nil)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	savedConn, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:     "apply-sqlite",
		Driver:   core.DialectSQLite,
		FilePath: dbFile,
	})
	if err != nil {
		t.Fatalf("save conn: %v", err)
	}
	reg := driver.NewDefaultRegistry()
	sessions := session.NewManager(reg, st, 0)
	defer sessions.CloseAll(ctx)
	cat := catalog.NewService(sessions)
	svc := NewService(sessions, cat, nil)
	svc.SetStore(st)

	// 预先在实库建一张带额外线上列 extra_live_col 的真实表 accounts
	o1, err := sessions.Open(ctx, session.OpenOptions{ConnID: savedConn.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	_ = sessions.WithConn(ctx, o1.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		_, e := c.Exec(ctx, `CREATE TABLE accounts (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL, extra_live_col TEXT)`)
		return e
	})
	sessions.Close(ctx, o1.SessionID)

	access := storage.ERDiagramAccessContext{UserID: "admin", Username: "admin", IsAdmin: true, IncludeAll: true}

	// 1. 先创建一张无连接纯设计态 ER 图，含草稿表 orders、横向泳道、枚举卡（字段级 attach_to="orders.status"）、圆柱徽章与鸦足记法
	created, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "订单域专业视觉蓝图",
		Driver: "sqlite",
		DraftTables: []ERDraftTableInput{
			{
				Table:       "orders",
				Comment:     "订单主表",
				AccentColor: "emerald",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, AutoIncrement: true},
					{Name: "account_id", DataType: "INTEGER"},
					{Name: "status", DataType: "INTEGER", Comment: "订单状态"},
				},
			},
			{
				// 刻意模拟只记录了 id/email 的旧快照（缺少线上列 extra_live_col）
				Table:   "accounts",
				Comment: "账户表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "INTEGER", IsPrimaryKey: true},
					{Name: "email", DataType: "TEXT"},
				},
			},
		},
		Relations: []ERRelationInput{
			{Source: "orders", Target: "accounts", SourceColumn: "account_id", TargetColumn: "id", RelationKind: "logical", Cardinality: "N:1", Note: "归属账户"},
		},
		Annotations: []ERAnnotationInput{
			{Type: "groupZone", Title: "交易核心泳道", ZoneStyle: "lane", Color: "blue", Members: []string{"orders", "accounts"}},
			{
				Type:     "enumCard",
				Title:    "订单状态枚举",
				Color:    "purple",
				AttachTo: "orders.status",
				EnumItems: []EREnumItem{
					{Code: "0", Label: "待支付"},
					{Code: "1", Label: "已支付"},
				},
			},
			{Type: "shapeBadge", Shape: "cylinder", Icon: "service", Text: "Redis 缓存", Color: "cyan", Place: &RelativePlacement{Near: "orders", Side: "right", Gap: 80}},
		},
		Options: &SavedEROptions{ShowComments: true, EdgeLabelMode: "compact", Notation: "crowsfoot"},
	}, access)
	if err != nil {
		t.Fatalf("compose standalone rich ER failed: %v", err)
	}
	if created.Stats.EnumCards != 1 {
		t.Fatalf("expected 1 enum card, got %+v", created.Stats)
	}

	// 验证字段级 attach_to="orders.status" 自动锚定到 col-*:status 且 RenderERSVGWithOptions / Markdown 输出完整
	rec, err := st.GetERDiagramForAccess(ctx, created.Diagram.ID, access)
	if err != nil {
		t.Fatalf("get saved er: %v", err)
	}
	payload, _ := ParseSavedERPayload(rec.PayloadJSON)
	hasStatusHandle := false
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" && strings.HasSuffix(e.TargetHandle, ":status") {
			hasStatusHandle = true
		}
	}
	if !hasStatusHandle {
		t.Fatalf("expected enumCard attach_to=orders.status to bind target handle col-*:status, edges=%+v", payload.Edges)
	}

	lightSVG := RenderERSVGWithOptions(payload, SVGRenderOptions{Theme: "light", IncludeLegend: true})
	if !strings.Contains(lightSVG, "#f8fafc") || !strings.Contains(lightSVG, "订单状态枚举") || !strings.Contains(lightSVG, "多端(N)") || !strings.Contains(lightSVG, "Redis 缓存") {
		t.Fatalf("light SVG with legend & crowsfoot & enumCard incomplete:\n%s", lightSVG)
	}

	mdOut, err := RenderERPayload(RenderERPayloadRequest{Name: rec.Name, Format: "markdown", Payload: payload})
	if err != nil || !strings.Contains(mdOut.Content, "业务枚举与状态码字典") || !strings.Contains(mdOut.Content, "待支付") {
		t.Fatalf("markdown export missing enum dictionary section:\n%s", mdOut.Content)
	}

	// 验证 LayoutERPayload 无状态后端重排
	laid := LayoutERPayload(LayoutERPayloadRequest{Mode: "auto", Payload: payload})
	if len(laid.Payload.Nodes) != 2 {
		t.Fatalf("layout er payload lost nodes")
	}

	// 2. 先 dry_run 后绑连接演练 ApplyERDDL(safe_additive)：应仅创建 orders，并跳过已存在表 accounts 的漂移（绝不删 extra_live_col！）
	dryRes, err := svc.ApplyERDDL(ctx, ApplyERDDLRequest{
		DiagramID: created.Diagram.ID,
		ConnID:    savedConn.ConnID,
		DryRun:    true,
	}, access)
	if err != nil {
		t.Fatalf("apply_er_ddl dry_run failed: %v", err)
	}
	if !dryRes.DryRun || len(dryRes.Statements) == 0 || len(dryRes.SkippedDriftDiffs) == 0 {
		t.Fatalf("expected dry_run to emit orders DDL and skip accounts drift: %+v", dryRes)
	}

	// 3. 真正落库执行 ApplyERDDL(safe_additive, auto_refresh=true)
	applyRes, err := svc.ApplyERDDL(ctx, ApplyERDDLRequest{
		DiagramID: created.Diagram.ID,
		ConnID:    savedConn.ConnID,
		DryRun:    false,
	}, access)
	if err != nil {
		t.Fatalf("apply_er_ddl execute failed: %v", err)
	}
	if applyRes.ExecutedCount == 0 || !applyRes.Refreshed || applyRes.Diagram == nil {
		t.Fatalf("expected executed DDL and auto-refreshed diagram, got %+v", applyRes)
	}
	if applyRes.Diagram.Stats.DraftTables != 0 || applyRes.Diagram.Stats.RealTables != 2 {
		t.Fatalf("expected both tables promoted to real tables, stats=%+v", applyRes.Diagram.Stats)
	}

	// 核实线上 accounts 表的 extra_live_col 毫发无损！
	o2, _ := sessions.Open(ctx, session.OpenOptions{ConnID: savedConn.ConnID, Mode: session.ModeEphemeral})
	tsAcc, err := cat.IntrospectTable(ctx, o2.SessionID, "", "accounts")
	sessions.Close(ctx, o2.SessionID)
	if err != nil || tsAcc == nil {
		t.Fatalf("introspect accounts after apply failed: %v", err)
	}
	foundLiveCol := false
	for _, c := range tsAcc.Columns {
		if c.Name == "extra_live_col" {
			foundLiveCol = true
		}
	}
	if !foundLiveCol {
		t.Fatalf("safe_additive 护栏失效：线上列 extra_live_col 被意外破坏！cols=%+v", tsAcc.Columns)
	}
}

func TestERCrossDBExternalNodeAndExplicitSelectionApplyDDL(t *testing.T) {
	svc, st, sessions, primaryConnID := setupERTestEnv(t)
	ctx := context.Background()
	access := storage.ERDiagramAccessContext{UserID: "builtin-admin", Username: "admin", IsAdmin: true, IncludeAll: true}

	// 1. 构造含主库表 (users)、跨库外部只读引用表 (ext:conn-user:user_db:profiles) 以及两张有依赖关系的草稿表 (categories <- products) 的画布
	extID := MakeExternalNodeID("conn-ext-1", "user_db", "", "profiles")
	payload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{
				ID:       "users",
				Position: ERPosition{X: 40, Y: 40},
				Entity: ERNode{
					ID:    "users",
					Table: "users",
					Columns: []ERColumn{
						{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, AutoIncrement: true},
						{Name: "email", DataType: "TEXT", Nullable: false, Unique: true},
						{Name: "nickname", DataType: "TEXT", Nullable: true},
					},
				},
			},
			{
				ID:       extID,
				Position: ERPosition{X: 420, Y: 40},
				Entity: ERNode{
					ID:             extID,
					Table:          "profiles",
					SourceConnID:   "conn-ext-1",
					SourceConnName: "用户中心",
					SourceDriver:   "mysql",
					SourceDatabase: "user_db",
					Columns: []ERColumn{
						{Name: "id", DataType: "BIGINT", IsPrimaryKey: true},
						{Name: "user_id", DataType: "BIGINT"},
					},
				},
			},
			{
				ID:       "categories",
				Position: ERPosition{X: 40, Y: 320},
				Entity: ERNode{
					ID:      "categories",
					Table:   "categories",
					IsDraft: true,
					Columns: []ERColumn{
						{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, AutoIncrement: true},
						{Name: "name", DataType: "TEXT", Nullable: false},
					},
				},
			},
			{
				ID:       "products",
				Position: ERPosition{X: 420, Y: 320},
				Entity: ERNode{
					ID:      "products",
					Table:   "products",
					IsDraft: true,
					Columns: []ERColumn{
						{Name: "id", DataType: "INTEGER", IsPrimaryKey: true, AutoIncrement: true},
						{Name: "category_id", DataType: "INTEGER", Nullable: false},
						{Name: "title", DataType: "TEXT", Nullable: false},
					},
				},
			},
		},
		Edges: []SavedEREdge{
			{
				ID:     "fk-plan-prod-cat",
				Source: "products",
				Target: "categories",
				Data: SavedEREdgeData{
					Origin:       "custom",
					RelationKind: "planned_fk",
					SourceColumn: "category_id",
					TargetColumn: "id",
					ColumnPairs:  []ERColumnPair{{SourceColumn: "category_id", TargetColumn: "id"}},
					Cardinality:  "N:1",
				},
			},
			{
				ID:     "rel-ext-logical",
				Source: extID,
				Target: "users",
				Data: SavedEREdgeData{
					Origin:       "custom",
					RelationKind: "logical",
					SourceColumn: "user_id",
					TargetColumn: "id",
					ColumnPairs:  []ERColumnPair{{SourceColumn: "user_id", TargetColumn: "id"}},
					Cardinality:  "1:1",
					Note:         "跨库关联用户",
				},
			},
		},
		Options: SavedEROptions{ShowComments: true, EdgeLabelMode: "compact"},
	}

	// 2. 验证 Mermaid、DDL、SVG 对外部只读引用表的无污染处理
	mmd := RenderERMermaid(payload)
	if !strings.Contains(mmd, "user_db__profiles") || strings.Contains(mmd, "ext_conn_ext") {
		t.Fatalf("Mermaid 实体名未清洗外部命名空间前缀:\n%s", mmd)
	}
	ddlStmts, ddlWarns := RenderERDDL(payload, core.DialectSQLite, "all")
	for _, s := range ddlStmts {
		if strings.Contains(strings.ToLower(s), "profiles") {
			t.Fatalf("RenderERDDL 不应包含外部只读引用表 profiles: %s", s)
		}
	}
	if len(ddlWarns) == 0 || !strings.Contains(ddlWarns[len(ddlWarns)-1], "已跳过") {
		t.Fatalf("RenderERDDL 应给出跳过外部引用表的提示: %+v", ddlWarns)
	}
	svg := RenderERSVGWithOptions(payload, SVGRenderOptions{Theme: "light", IncludeLegend: true})
	if !strings.Contains(svg, "[用户中心/user_db] profiles") {
		t.Fatalf("SVG 表头未渲染跨库来源徽标")
	}

	// 保存该跨库混合 ER 图
	rawJSON, err := MarshalSavedERPayload(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	saved, err := st.SaveERDiagram(ctx, storage.SavedERDiagram{
		SavedERDiagramSummary: storage.SavedERDiagramSummary{
			Name:      "跨库专题与精准勾选落库",
			ConnID:    primaryConnID,
			ConnName:  "biz-sqlite",
			Driver:    string(core.DialectSQLite),
			Database:  "main",
			NodeCount: 4,
			EdgeCount: 2,
		},
		PayloadJSON: rawJSON,
	})
	if err != nil {
		t.Fatalf("save diagram: %v", err)
	}

	// 3. DiffERWithDB：必须跳过外部只读引用表（列入 SkippedExternalTables），且不将其误判为 missing_in_db
	diff, err := svc.DiffERWithDB(ctx, saved.ID, access)
	if err != nil {
		t.Fatalf("DiffERWithDB failed: %v", err)
	}
	if len(diff.SkippedExternalTables) != 1 || !strings.Contains(diff.SkippedExternalTables[0], "profiles") {
		t.Fatalf("expected skipped external table profiles, got %+v", diff.SkippedExternalTables)
	}
	for _, td := range diff.TableDiffs {
		if td.TableID == extID {
			t.Fatalf("外部引用表不应出现在 TableDiffs 中: %+v", td)
		}
	}

	// 4. 精确勾选执行：仅勾选子表 products、不勾选未建父表 categories，后端应自动剥离悬空内联外键，建表成功并自动转正 products，且不冲爆专题图（orders 绝不被拉进画布！）
	applyRes, err := svc.ApplyERDDL(ctx, ApplyERDDLRequest{
		DiagramID:         saved.ID,
		ExplicitSelection: true,
		SelectedTableIDs:  []string{"products"},
		SelectedFKEdgeIDs: []string{},
	}, access)
	if err != nil {
		t.Fatalf("ApplyERDDL explicit selection failed: %v", err)
	}
	if applyRes.ExecutedCount == 0 || !applyRes.Refreshed || applyRes.Diagram == nil {
		t.Fatalf("expected executed and auto-refreshed diagram, got %+v", applyRes)
	}
	// 验证：products 已转正，categories 仍是草稿，原库中的 orders 未被拉进专题图，外部表 profiles 完好保留！
	foundProductsReal, foundCategoriesDraft, foundExtProfile, foundUnrelatedOrders := false, false, false, false
	for _, tn := range applyRes.Diagram.Tables {
		switch tn.ID {
		case "products":
			foundProductsReal = !tn.IsDraft
		case "categories":
			foundCategoriesDraft = tn.IsDraft
		case extID:
			foundExtProfile = !tn.IsDraft && tn.SourceDatabase == "user_db"
		case "orders":
			foundUnrelatedOrders = true
		}
	}
	if !foundProductsReal || !foundCategoriesDraft || !foundExtProfile || foundUnrelatedOrders {
		t.Fatalf("刷新结果不符合专题图保护预期: productsReal=%v categoriesDraft=%v extProfile=%v unrelatedOrders=%v",
			foundProductsReal, foundCategoriesDraft, foundExtProfile, foundUnrelatedOrders)
	}

	// 确认 BuildERDiagram 已完整透出 ERNode.ForeignKeys（支撑前端 O(V) 任意顺序双向缝合）
	o, err := sessions.Open(ctx, session.OpenOptions{ConnID: primaryConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	defer sessions.Close(ctx, o.SessionID)
	_ = sessions.WithConn(ctx, o.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		_, e := c.Exec(ctx, `CREATE TABLE child_fk_test (id INTEGER PRIMARY KEY, user_id INTEGER REFERENCES users(id))`)
		return e
	})
	diagSingle, err := svc.GetERDiagram(ctx, o.SessionID, "", []string{"child_fk_test"})
	if err != nil || len(diagSingle.Nodes) != 1 || len(diagSingle.Nodes[0].ForeignKeys) != 1 {
		t.Fatalf("expected ERNode.ForeignKeys to retain outgoing FK even on single-table introspect, got %+v err=%v", diagSingle, err)
	}
}
