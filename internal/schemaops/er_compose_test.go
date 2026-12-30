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

func TestERCrossDBAIComposeDisambiguationAndSecurity(t *testing.T) {
	svc, st, sessions, orderConnID := setupERTestEnv(t)
	ctx := context.Background()
	adminAccess := storage.ERDiagramAccessContext{UserID: "builtin-admin", Username: "admin", IsAdmin: true, IncludeAll: true}

	// 准备第 2 个外部业务库（用户中心 SQLite，故意也含同名表 users + accounts）以及第 3 个管理员私有库
	dir := t.TempDir()
	userConn, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "user-center",
		Driver:        core.DialectSQLite,
		FilePath:      filepath.Join(dir, "user_center.db"),
		Database:      "user_db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "shared",
	})
	if err != nil {
		t.Fatalf("save userConn: %v", err)
	}
	privateConn, err := st.SaveConnection(ctx, core.ConnectionProfile{
		Name:          "secret-finance",
		Driver:        core.DialectSQLite,
		FilePath:      filepath.Join(dir, "finance.db"),
		Database:      "fin_db",
		OwnerUserID:   "builtin-admin",
		OwnerUsername: "admin",
		Visibility:    "private",
	})
	if err != nil {
		t.Fatalf("save privateConn: %v", err)
	}

	uOpen, err := sessions.Open(ctx, session.OpenOptions{ConnID: userConn.ConnID, Mode: session.ModeEphemeral})
	if err != nil {
		t.Fatalf("open user sqlite: %v", err)
	}
	err = sessions.WithConn(ctx, uOpen.SessionID, func(c driver.Conn, _ session.SessionSummary) error {
		for _, ddl := range []string{
			`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, mobile TEXT NOT NULL)`,
			`CREATE TABLE profiles (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER NOT NULL REFERENCES users(id))`,
		} {
			if _, e := c.Exec(ctx, ddl); e != nil {
				return e
			}
		}
		return nil
	})
	sessions.Close(ctx, uOpen.SessionID)
	if err != nil {
		t.Fatalf("init user sqlite: %v", err)
	}

	// 1. 前置强鉴权（含 dry_run=true）：普通成员越权访问管理员私有外部连接必须报 FORBIDDEN
	aliceAccess := storage.ERDiagramAccessContext{UserID: "u-alice", Username: "alice", IsAdmin: false, IncludeAll: false}
	_, err = svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "越权探测干跑",
		DryRun: true,
		ExternalTables: []ERExternalTableSourceInput{
			{ConnID: privateConn.ConnID, Database: "fin_db", Tables: []string{"ledger"}},
		},
	}, aliceAccess)
	if err == nil || !strings.Contains(err.Error(), "无权访问") {
		t.Fatalf("dry_run 必须前置拦截越权外部连接访问，got err=%v", err)
	}

	// 2. 混合跨库构图：主库 (users, orders) + 外部库 (user_db.users, user_db.profiles) + 同主库源归一化 + 重名歧义拦截 + 自然键消歧 + 跨库 planned_fk 强制降级
	res, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:             "订单联动用户中心跨库方案",
		ConnID:           orderConnID,
		Database:         "order_db",
		IntrospectTables: []string{"users", "orders"},
		ExternalTables: []ERExternalTableSourceInput{
			// 故意传入一条与主库相同的源，应自动归一化而不生成双节点
			{ConnID: orderConnID, Database: "order_db", Tables: []string{"orders"}},
			// 外部用户中心库（含与主库同名的 users 表）
			{ConnID: userConn.ConnID, Database: "user_db", Tables: []string{"users", "profiles"}},
		},
		Relations: []ERRelationInput{
			{
				// 裸表名 "users" 存在主库与 user_db 重名歧义，必须拒绝瞎猜并写入 skipped 提示
				Source:       "orders",
				Target:       "users",
				SourceColumn: "user_id",
				TargetColumn: "id",
				RelationKind: "logical",
			},
			{
				// 使用明确自然键 user_db.users + 故意标 planned_fk，应精准命中并强制降级为 logical
				Source:       "local.orders",
				Target:       "user_db.users",
				SourceColumn: "user_id",
				TargetColumn: "id",
				RelationKind: "planned_fk",
				Cardinality:  "N:1",
				Note:         "跨库关联用户中心",
			},
		},
	}, adminAccess)
	if err != nil {
		t.Fatalf("ComposeERDiagram cross-db failed: %v", err)
	}
	if res.Stats.ExternalTables != 2 || res.Stats.TotalTables != 4 {
		t.Fatalf("expected 4 total tables (2 primary + 2 external, no duplicate normalized orders), stats=%+v", res.Stats)
	}
	// 验证同源外部物理外键 profiles -> users 已自动提取
	if res.Stats.PhysicalFKs != 1 {
		t.Fatalf("expected 1 intra-external physical FK (profiles->users), stats=%+v", res.Stats)
	}
	// 验证裸表名 "users" 歧义被拦截且给出明确候选建议
	foundAmbiguous := false
	for _, s := range res.Diagnostics.Skipped {
		if strings.Contains(s, "重名歧义") && strings.Contains(s, "user_db.users") {
			foundAmbiguous = true
		}
	}
	if !foundAmbiguous {
		t.Fatalf("expected ambiguous bare table name to be rejected with candidates, skipped=%+v", res.Diagnostics.Skipped)
	}
	// 验证跨库 planned_fk 已强制降级为 logical（0 条 planned_fk，1 条 logical）
	if res.Stats.PlannedFKs != 0 || res.Stats.LogicalRelations != 1 {
		t.Fatalf("expected cross-db planned_fk to downgrade to logical, stats=%+v", res.Stats)
	}

	// 3. 无顶层 conn_id 独立跨连接全景图：不得自动吸附为主库，且外部表新增草稿表不会篡改同名外部表
	pano, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name: "微服务平等跨库全景",
		ExternalTables: []ERExternalTableSourceInput{
			{ConnID: userConn.ConnID, Database: "user_db", Tables: []string{"users"}},
		},
		DraftTables: []ERDraftTableInput{
			{
				Table:   "users",
				Comment: "本地草稿表不应覆盖外部 user_db.users",
				Columns: []ERDraftColumnInput{{Name: "id", DataType: "INTEGER", IsPrimaryKey: true}},
			},
		},
	}, adminAccess)
	if err != nil {
		t.Fatalf("ComposeERDiagram independent panorama failed: %v", err)
	}
	if pano.Diagram.ConnID != "" {
		t.Fatalf("无顶层 conn_id 跨库全景图不应自动吸附主连接，got conn_id=%q", pano.Diagram.ConnID)
	}
	if pano.Stats.TotalTables != 2 || pano.Stats.ExternalTables != 1 || pano.Stats.DraftTables != 1 {
		t.Fatalf("主库同名草稿表不得覆盖外部只读引用表，stats=%+v", pano.Stats)
	}

	// 4. 跨库隐式关联推理：对已保存的跨库图运行 InferERRelations，应推理出带 [user_db] 来源徽标说明的候选弱关联
	infRes, err := svc.InferERRelations(ctx, InferERRelationsRequest{
		DiagramID: res.Diagram.ID,
	}, adminAccess)
	if err != nil {
		t.Fatalf("InferERRelations on cross-db diagram failed: %v", err)
	}
	foundCrossBadgeReason := false
	for _, c := range infRes.Candidates {
		if strings.Contains(c.Reason, "[") && strings.Contains(c.TargetTable, "ext:") {
			foundCrossBadgeReason = true
		}
	}
	if !foundCrossBadgeReason {
		t.Fatalf("expected cross-db inferred candidate reason to include source badge, cands=%+v", infRes.Candidates)
	}
}

func TestERScenariosCollisionFreeLayoutAndIsomorphicAlign(t *testing.T) {
	svc, st, _, primaryConnID := setupERTestEnv(t)
	ctx := context.Background()
	adminAccess := storage.ERDiagramAccessContext{UserID: "builtin-admin", Username: "admin", IsAdmin: true, IncludeAll: true}

	// 1. 构建带多分组、同一张表挂 2 张枚举卡、2 个无坐标自由便签/大标题，且一并写入结构化场景用例的 ER 图
	baseRes, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:             "SaaS 分类编码底座 v1",
		ConnID:           primaryConnID,
		IntrospectTables: []string{"users", "orders"},
		DraftTables: []ERDraftTableInput{
			{
				Table:       "biz_node",
				Comment:     "标准分类节点表",
				AccentColor: "emerald",
				Columns: []ERDraftColumnInput{
					{Name: "node_code", DataType: "varchar(16)", IsPrimaryKey: true, Comment: "节点编码"},
					{Name: "source_tag", DataType: "varchar(16)", Comment: "来源标识"},
					{Name: "status", DataType: "smallint", Comment: "启用状态"},
					{Name: "merged_into", DataType: "varchar(16)", Comment: "合并后继编码"},
				},
			},
			{
				Table:   "biz_node_alias",
				Comment: "标准与外部编码转正映射",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true},
					{Name: "source_code", DataType: "varchar(16)"},
					{Name: "node_code", DataType: "varchar(16)"},
				},
			},
		},
		Relations: []ERRelationInput{
			{
				Source:       "biz_node_alias",
				Target:       "biz_node",
				SourceColumn: "node_code",
				TargetColumn: "node_code",
				RelationKind: "logical",
				Cardinality:  "N:1",
				Note:         "映射指向生效节点",
			},
		},
		Annotations: []ERAnnotationInput{
			{
				Type:    "groupZone",
				Title:   "分类编码域",
				Color:   "emerald",
				Members: []string{"biz_node", "biz_node_alias"},
			},
			{
				Type:    "groupZone",
				Title:   "订单交易域",
				Color:   "blue",
				Members: []string{"users", "orders"},
			},
			// 同一张表挂两张枚举卡，必须零重叠且不得误闯「订单交易域」分组框
			{
				Type:     "enumCard",
				Title:    "节点来源 source_tag",
				AttachTo: "biz_node.source_tag",
				EnumItems: []EREnumItem{
					{Code: "STD", Label: "平台标准"},
					{Code: "EXT", Label: "外部同步"},
					{Code: "LOCAL", Label: "租户自建"},
				},
			},
			{
				Type:     "enumCard",
				Title:    "节点状态 status",
				AttachTo: "biz_node.status",
				EnumItems: []EREnumItem{
					{Code: "0", Label: "正常生效"},
					{Code: "1", Label: "已合并停用"},
				},
			},
			// 两个未指定坐标的自由标注：大标题应置顶居中，便签应排在底部空白区，绝不堆叠在 (0,0)
			{
				Type:    "textNote",
				Variant: "text",
				Text:    "IAM 组织与分类编码统一架构",
			},
			{
				Type: "textNote",
				Text: "自由设计说明便签 A",
			},
			{
				Type: "textNote",
				Text: "自由设计说明便签 B",
			},
		},
		Scenarios: []storage.ERScenario{
			{
				Title:    "用例：节点合并与历史流水追溯",
				Category: "use_case",
				Tags:     []string{"分类编码", "历史追溯"},
				Bindings: []storage.ERScenarioBinding{
					{Target: "biz_node", Columns: []string{"node_code", "source_tag", "status", "merged_into"}, Role: "主节点"},
					{Target: "biz_node_alias", Columns: []string{"source_code", "node_code"}, Role: "转正映射"},
				},
				Markdown: "当 [[biz_node.source_tag|来源标签]] 为 `LOCAL` 时，通过 [[biz_node_alias.node_code]] 转正。\n```sql\nSELECT ARRAY[[1,2]], 'x' ~ '[[:digit:]]';\n```",
				SampleDatasets: []storage.ERScenarioSampleDataset{
					{
						Table:            "biz_node",
						Caption:          "合并前后节点对比",
						HighlightColumns: []string{"node_code", "source_tag", "status"},
						Rows: []map[string]any{
							{"node_code": "NODE-1001", "source_tag": "STD", "status": 0, "merged_into": nil},
							{"node_code": "NODE-1099", "source_tag": "LOCAL", "status": 1, "merged_into": "NODE-1001"},
						},
					},
				},
			},
		},
	}, adminAccess)
	if err != nil {
		t.Fatalf("ComposeERDiagram failed: %v", err)
	}

	// 验证 0 碰撞且 0 分组溢出，且默认省略了冗余 NodeBounds 以省 Token
	if len(baseRes.Diagnostics.Overlaps) != 0 {
		t.Fatalf("expected 0 overlaps with PlaceAnnotationsCollisionFree, got: %+v", baseRes.Diagnostics.Overlaps)
	}
	if len(baseRes.Diagnostics.GroupOverflows) != 0 {
		t.Fatalf("expected 0 group overflows, got: %+v", baseRes.Diagnostics.GroupOverflows)
	}
	if len(baseRes.Diagnostics.NodeBounds) != 0 {
		t.Fatalf("expected NodeBounds to be omitted when 0 overlaps and IncludeBounds=false, got %d", len(baseRes.Diagnostics.NodeBounds))
	}
	if baseRes.Diagram.ScenarioCount != 1 || baseRes.ScenarioValidation == nil || baseRes.ScenarioValidation.OKCount != 1 {
		t.Fatalf("expected 1 valid scenario, count=%d val=%+v", baseRes.Diagram.ScenarioCount, baseRes.ScenarioValidation)
	}

	// 检查自由便签均未落在 (0,0)
	savedBase, err := st.GetERDiagramForAccess(ctx, baseRes.Diagram.ID, adminAccess)
	if err != nil {
		t.Fatalf("get saved base: %v", err)
	}
	basePayload, _ := ParseSavedERPayload(savedBase.PayloadJSON)
	for _, a := range basePayload.Annotations {
		if a.Position.X == 0 && a.Position.Y == 0 {
			t.Fatalf("标注 %s (%s) 不应掉落在 (0,0)", a.ID, a.Type)
		}
	}

	// 2. 独立更新场景绝不修改画布 UpdatedAtMs（零乐观锁冲突）
	canvasUpdatedBefore := savedBase.UpdatedAtMs
	upRes, err := svc.UpsertERScenarios(ctx, savedBase.ID, []storage.ERScenario{
		{
			Title:    "用例：节点合并与历史流水追溯", // 同名幂等更新
			Category: "use_case",
			Tags:     []string{"分类编码", "幂等更新"},
			Bindings: []storage.ERScenarioBinding{
				{Target: "biz_node", Columns: []string{"node_code", "source_tag"}, Role: "核心节点"},
			},
			Markdown: "更新后的文档说明 [[biz_node.node_code]]",
		},
	}, false, adminAccess)
	if err != nil {
		t.Fatalf("UpsertERScenarios failed: %v", err)
	}
	if upRes.Validation.Total != 1 || upRes.Validation.OKCount != 1 {
		t.Fatalf("expected idempotent update total=1 ok=1, got %+v", upRes.Validation)
	}
	afterScenarioUpsert, _ := st.GetERDiagramForAccess(ctx, savedBase.ID, adminAccess)
	if afterScenarioUpsert.UpdatedAtMs != canvasUpdatedBefore {
		t.Fatalf("场景独立更新不得修改画布 UpdatedAtMs: before=%d after=%d", canvasUpdatedBefore, afterScenarioUpsert.UpdatedAtMs)
	}

	// 3. 防漂移校验：注入非法枚举值、拼写错误列名与失效行内引用
	driftRes, err := svc.UpsertERScenarios(ctx, savedBase.ID, []storage.ERScenario{
		{
			Title: "漂移探测草稿",
			Bindings: []storage.ERScenarioBinding{
				{Target: "biz_node", Columns: []string{"sourc_tag"}}, // 故意少写 e
			},
			Markdown: "引用不存在的表 [[ghost_table.id]]",
			SampleDatasets: []storage.ERScenarioSampleDataset{
				{
					Table: "biz_node",
					Rows: []map[string]any{
						{"node_code": "100", "source_tag": "INVALID_CODE"},
					},
				},
			},
		},
	}, true, adminAccess)
	if err != nil {
		t.Fatalf("dry_run validate scenarios failed: %v", err)
	}
	if driftRes.Validation.WarningCount != 1 || len(driftRes.Validation.Results[0].Issues) < 3 {
		t.Fatalf("expected 3 drift warnings (missing col + broken inline ref + invalid enum), got %+v", driftRes.Validation)
	}

	// 4. 跨图同构对齐排版 (AlignLayoutFromDiagramID) + CloneFromID 场景自动克隆
	isoRes, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:                     "Billing 同构业务图",
		ConnID:                   primaryConnID,
		AlignLayoutFromDiagramID: savedBase.ID,
		IntrospectTables:         []string{"users", "orders"},
		DraftTables: []ERDraftTableInput{
			{
				Table:   "biz_node",
				Columns: []ERDraftColumnInput{{Name: "node_code", DataType: "varchar(16)", IsPrimaryKey: true}},
			},
			{
				Table:   "billing_invoice",
				Comment: "计费专属差异表",
				Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true}},
			},
		},
	}, adminAccess)
	if err != nil {
		t.Fatalf("isomorphic ComposeERDiagram failed: %v", err)
	}
	isoSaved, _ := st.GetERDiagramForAccess(ctx, isoRes.Diagram.ID, adminAccess)
	isoPayload, _ := ParseSavedERPayload(isoSaved.PayloadJSON)
	baseRegion, _ := findTableNode(basePayload, "biz_node")
	isoRegion, _ := findTableNode(isoPayload, "biz_node")
	if baseRegion.Position != isoRegion.Position || isoRegion.AccentColor != "emerald" {
		t.Fatalf("同构对齐未精确继承参考图坐标与色标: base=%+v iso=%+v", baseRegion, isoRegion)
	}
	if len(isoRes.Diagnostics.Overlaps) != 0 {
		t.Fatalf("同构对齐新增差异表不应产生碰撞: %+v", isoRes.Diagnostics.Overlaps)
	}

	clonedRes, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:        "克隆带场景副本",
		CloneFromID: savedBase.ID,
	}, adminAccess)
	if err != nil || clonedRes.Diagram.ScenarioCount != 1 {
		t.Fatalf("克隆图必须自动携带源图场景用例: count=%d err=%v", clonedRes.Diagram.ScenarioCount, err)
	}

	// 5. 验证 Markdown 导出包含场景用例章节与 PNG 视觉自检导出（无错误返回或优雅降级）
	scs, _ := st.ListERScenarios(ctx, savedBase.ID, adminAccess, true)
	mdExport, err := ExportERDiagram(afterScenarioUpsert, ExportERDiagramOptions{
		Format:    "markdown",
		Scenarios: scs,
	})
	if err != nil || !strings.Contains(mdExport.Content, "## 业务场景与用例解析") || !strings.Contains(mdExport.Content, "核心节点") {
		t.Fatalf("Markdown 导出未包含场景用例章节: err=%v content=%s", err, mdExport.Content)
	}

	pngExport, err := ExportERDiagram(afterScenarioUpsert, ExportERDiagramOptions{
		Format:             "png",
		IncludeVisualAudit: true,
	})
	if err != nil || pngExport.VisualAudit == nil || len(pngExport.VisualAudit.Overlaps) != 0 {
		t.Fatalf("PNG 视觉自检导出失败或缺少 visual_audit: err=%v audit=%+v", err, pngExport.VisualAudit)
	}
}
