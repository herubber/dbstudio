package schemaops

import (
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/storage"
)

func TestER_SemanticTagsPersistAndExport(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc := NewService(nil, nil, nil)
	svc.SetStore(store)
	access := storage.ERDiagramAccessContext{IncludeAll: true}

	// 1. 创建含语义徽标（草稿列直接填 + column_tags 批量打标，含非法标签自动白名单过滤）
	res, err := svc.ComposeERDiagram(t.Context(), ComposeERRequest{
		Name:   "安全语义测试图",
		Driver: "postgres",
		DraftTables: []ERDraftTableInput{
			{
				Table: "sys_user",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true},
					{Name: "phone_cipher", DataType: "varchar(256)", SemanticTags: []string{"encrypted", "invalid_tag", "encrypted"}},
					{Name: "phone_bidx", DataType: "varchar(64)"},
				},
			},
		},
		ColumnTags: []ERColumnTagPatch{
			{Table: "sys_user", Column: "phone_bidx", Tags: []string{"blind_index", "business_key"}},
		},
	}, access)
	if err != nil {
		t.Fatalf("创建 ER 图失败: %v", err)
	}

	rec, err := store.GetERDiagramForAccess(t.Context(), res.Diagram.ID, access)
	if err != nil {
		t.Fatalf("读取图失败: %v", err)
	}
	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		t.Fatalf("解析 payload 失败: %v", err)
	}

	// 验证白名单过滤与打标生效
	cols := payload.Nodes[0].Entity.Columns
	if len(cols[1].SemanticTags) != 1 || cols[1].SemanticTags[0] != "encrypted" {
		t.Fatalf("phone_cipher 语义标签白名单过滤异常: %+v", cols[1].SemanticTags)
	}
	if len(cols[2].SemanticTags) != 2 || cols[2].SemanticTags[0] != "blind_index" || cols[2].SemanticTags[1] != "business_key" {
		t.Fatalf("phone_bidx column_tags 批量打标异常: %+v", cols[2].SemanticTags)
	}

	// 验证 refresh_from_db 回源保护逻辑：preserveColumnSemanticTags 保留已有标签
	freshCols := []ERColumn{
		{Name: "id", DataType: "bigint"},
		{Name: "phone_cipher", DataType: "varchar(512)"},
		{Name: "phone_bidx", DataType: "varchar(64)"},
	}
	preserveColumnSemanticTags(cols, freshCols)
	if len(freshCols[1].SemanticTags) != 1 || freshCols[1].SemanticTags[0] != "encrypted" {
		t.Fatalf("回源刷新未保留 phone_cipher 语义标签: %+v", freshCols[1].SemanticTags)
	}

	// 验证 SVG 挂 data-node-id 与渲染语义微标，Markdown 含中文语义标签
	svg := RenderERSVGWithOptions(payload, SVGRenderOptions{Theme: "dark"})
	if !strings.Contains(svg, `data-node-id="sys_user"`) || !strings.Contains(svg, ">密<") || !strings.Contains(svg, ">盲<") {
		t.Fatalf("SVG 缺少 data-node-id 或字段安全语义微标")
	}
	md := RenderERDesignMarkdown(rec, payload)
	if !strings.Contains(md, "[密文存储]") || !strings.Contains(md, "[盲索引]") {
		t.Fatalf("Markdown 数据字典缺少字段安全语义中文标注")
	}
}

func TestER_ScenarioStepsValidationRemapAndOfflineHTMLXSSSafe(t *testing.T) {
	store, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("打开仓库失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	svc := NewService(nil, nil, nil)
	svc.SetStore(store)
	access := storage.ERDiagramAccessContext{IncludeAll: true}

	// 故意在图名、表注释、场景标题与 Markdown 里注入经典 XSS 载荷
	xssPayload := `</script><script>alert("xss")</script><img src=x onerror=alert(1)>`

	res, err := svc.ComposeERDiagram(t.Context(), ComposeERRequest{
		Name:   "分类演进演练 " + xssPayload,
		Driver: "postgres",
		DraftTables: []ERDraftTableInput{
			{
				Table:   "biz_node",
				Comment: "分类节点 " + xssPayload,
				Columns: []ERDraftColumnInput{
					{Name: "node_code", DataType: "varchar(20)", IsPrimaryKey: true, SemanticTags: []string{"business_key"}},
					{Name: "source_tag", DataType: "varchar(16)"},
					{Name: "status", DataType: "smallint"},
				},
			},
			{
				Table: "biz_node_alias",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true},
					{Name: "node_code", DataType: "varchar(20)"},
				},
			},
		},
		Relations: []ERRelationInput{
			{Source: "biz_node_alias", SourceColumn: "node_code", Target: "biz_node", TargetColumn: "node_code", RelationKind: "planned_fk"},
		},
		Scenarios: []storage.ERScenario{
			{
				Title:    "节点合并演进 " + xssPayload,
				Category: "migration",
				Bindings: []storage.ERScenarioBinding{
					{Target: "biz_node", Columns: []string{"node_code", "source_tag"}, Role: "主表"},
				},
				Markdown: "当 [[biz_node.source_tag]] 为 `LOCAL` 时：\n\n" + xssPayload,
				SampleDatasets: []storage.ERScenarioSampleDataset{
					{
						Table:            "biz_node",
						Caption:          "变更示例",
						HighlightColumns: []string{"node_code", "source_tag"},
						Rows: []map[string]any{
							{"node_code": "NODE-1099", "source_tag": "LOCAL", "status": 1},
						},
					},
				},
				Steps: []storage.ERScenarioStep{
					{
						Title:             "1. 创建临时节点",
						Note:              "先行创建待标准化临时节点",
						FocusTables:       []string{"biz_node"},
						FocusColumns:      map[string][]string{"biz_node": {"source_tag", "nonexistent_col"}},
						HighlightDatasets: []int{0},
					},
					{
						Title:       "2. 标准映射转正",
						FocusTables: []string{"biz_node", "biz_node_alias"},
					},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("创建图失败: %v", err)
	}

	// 1. 验证 steps[] 防漂移校验能精准检出 nonexistent_col
	items, valRep, err := svc.ListERScenariosWithValidation(t.Context(), res.Diagram.ID, true, access)
	if err != nil {
		t.Fatalf("查询场景失败: %v", err)
	}
	if len(items) != 1 || len(items[0].Steps) != 2 {
		t.Fatalf("场景或 steps 持久化异常: %+v", items)
	}
	foundStepColWarn := false
	for _, r := range valRep.Results {
		for _, iss := range r.Issues {
			if iss.Location == "steps[0]" && iss.Code == "MISSING_COLUMN" {
				foundStepColWarn = true
			}
		}
	}
	if !foundStepColWarn {
		t.Fatalf("期望 ValidateERScenarios 检出 steps[0] 缺失列漂移，实际: %+v", valRep)
	}

	// 2. 验证草稿转正表名重映射同步更新 steps[].FocusTables 与 FocusColumns
	if err := store.RemapERScenarioTables(t.Context(), res.Diagram.ID, map[string]string{
		"biz_node": "public.biz_node",
	}); err != nil {
		t.Fatalf("RemapERScenarioTables 失败: %v", err)
	}
	afterRemap, err := store.ListERScenarios(t.Context(), res.Diagram.ID, access, true)
	if err != nil || len(afterRemap) != 1 {
		t.Fatalf("重映射后读取场景失败: %v", err)
	}
	if afterRemap[0].Steps[0].FocusTables[0] != "public.biz_node" {
		t.Fatalf("steps[0].FocusTables 未完成转正重映射: %+v", afterRemap[0].Steps[0].FocusTables)
	}
	if _, ok := afterRemap[0].Steps[0].FocusColumns["public.biz_node"]; !ok {
		t.Fatalf("steps[0].FocusColumns 未完成转正重映射: %+v", afterRemap[0].Steps[0].FocusColumns)
	}

	// 3. 验证离线交互式单文件 HTML 导出：100% 离线零 CDN + 严格 XSS 防护 + 含完整交互结构
	rec, _ := store.GetERDiagramForAccess(t.Context(), res.Diagram.ID, access)
	out, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:        "html",
		Theme:         "dark",
		IncludeLegend: true,
		Scenarios:     afterRemap,
	})
	if err != nil {
		t.Fatalf("导出离线 HTML 失败: %v", err)
	}
	if out.Format != "html" || !strings.HasSuffix(out.Filename, "_interactive.html") {
		t.Fatalf("HTML 导出元信息异常: format=%s filename=%s", out.Format, out.Filename)
	}
	// 红线 8：零外网 CDN 扫描（除 SVG XML 命名空间 http://www.w3.org/2000/svg 外，绝不允许任何外链）
	sanitizedForCDNCheck := strings.ReplaceAll(out.Content, "http://www.w3.org/2000/svg", "")
	for _, forbidden := range []string{"http://", "https://", "fonts.googleapis", "unpkg.com", "jsdelivr.net", "cdnjs."} {
		if strings.Contains(strings.ToLower(sanitizedForCDNCheck), forbidden) {
			t.Fatalf("离线 HTML 违反零外网 CDN 红线，发现外链关键字 %q", forbidden)
		}
	}
	// XSS 防护断言：不能出现任何未转义的 </script><script>alert 或 <img src=x onerror=
	if strings.Contains(out.Content, `</script><script>alert`) || strings.Contains(out.Content, `<img src=x onerror=`) {
		t.Fatalf("离线 HTML 存在未转义 XSS 载荷风险！")
	}
	// 核心交互元素断言
	for _, must := range []string{`id="er-data"`, `spotlight-isolate`, `btnIsolate`, `分步演练`, `data-node-id=`, `data-edge-id=`} {
		if !strings.Contains(out.Content, must) {
			t.Fatalf("离线 HTML 缺少预期交互结构 %q", must)
		}
	}
}

func TestSavedERPayload_LockAndBundleRoundTrip(t *testing.T) {
	orig := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{
				ID:       "public.sys_org",
				Position: ERPosition{X: 120, Y: 80},
				Locked:   true,
				BundleID: "bundle-org-1",
				Entity:   ERNode{ID: "public.sys_org", Table: "sys_org", Columns: []ERColumn{{Name: "id", DataType: "bigint", IsPrimaryKey: true}}},
			},
		},
		Annotations: []SavedERAnnotation{
			{
				ID:       "anno-enum-1",
				Type:     "enumCard",
				Position: ERPosition{X: 440, Y: 80},
				Width:    240,
				Height:   120,
				Locked:   false,
				BundleID: "bundle-org-1",
				Data:     SavedERAnnotationData{Title: "组织类型", Color: "purple"},
			},
		},
		Edges: []SavedEREdge{},
		Options: SavedEROptions{
			ShowComments:   false,
			CompactColumns: true,
			LayoutLocked:   true,
		},
	}

	raw, err := MarshalSavedERPayload(orig)
	if err != nil {
		t.Fatalf("序列化 SavedERPayload 失败: %v", err)
	}
	parsed, err := ParseSavedERPayload(raw)
	if err != nil {
		t.Fatalf("反序列化 SavedERPayload 失败: %v", err)
	}
	if !parsed.Options.LayoutLocked {
		t.Fatalf("options.layoutLocked 往返丢失")
	}
	if len(parsed.Nodes) != 1 || !parsed.Nodes[0].Locked || parsed.Nodes[0].BundleID != "bundle-org-1" {
		t.Fatalf("表节点 locked/bundleId 往返异常: %+v", parsed.Nodes)
	}
	if len(parsed.Annotations) != 1 || parsed.Annotations[0].BundleID != "bundle-org-1" {
		t.Fatalf("标注节点 bundleId 往返异常: %+v", parsed.Annotations)
	}
}
