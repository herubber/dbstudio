package schemaops

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

func TestLintERPayload_AllRulesAndAntiFalsePositive(t *testing.T) {
	payload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			// 1. 干净的主表（有 PK、有完整注释、有 B-Tree 唯一索引 + 复合索引，短唯一索引不误报冗余前缀）
			{
				ID: "public.sys_org",
				Entity: ERNode{
					ID:      "public.sys_org",
					Schema:  "public",
					Table:   "sys_org",
					Comment: "组织架构主表",
					Columns: []ERColumn{
						{Name: "id", DataType: "bigint", IsPrimaryKey: true, Nullable: false, Comment: "主键"},
						{Name: "org_code", DataType: "varchar(64)", Nullable: false, Comment: "组织编码"},
						{Name: "tenant_id", DataType: "bigint", Nullable: false, Comment: "租户ID"},
						{Name: "tags", DataType: "bigint[]", Nullable: true, Comment: "关联标签ID数组"},
					},
					Indexes: []catalog.IndexDef{
						{Name: "uk_org_code", Columns: []string{"org_code"}, Unique: true},
						{Name: "idx_org_code_tenant", Columns: []string{"org_code", "tenant_id"}, Unique: false},
					},
				},
			},
			// 2. 子表：含多项反模式与边界条件
			{
				ID: "public.order_item",
				Entity: ERNode{
					ID:      "public.order_item",
					Schema:  "public",
					Table:   "order_item",
					Comment: "", // 缺表注释 -> MISSING_TABLE_COMMENT
					Columns: []ERColumn{
						// 文本大字段做主键 -> LOB_PRIMARY_KEY
						{Name: "pk_blob", DataType: "text", IsPrimaryKey: true, Nullable: false, Comment: "大文本主键"},
						// 外键字段类型不兼容（bigint vs varchar）-> FK_TYPE_MISMATCH
						{Name: "org_id", DataType: "varchar(32)", Nullable: false, Comment: ""},
						// 外键字段类型兼容但子表窄位宽（varchar(16) vs varchar(64)）且仅带 WHERE 部分索引（不算完整覆盖）
						{Name: "org_code_ref", DataType: "varchar(16)", Nullable: false, Comment: ""},
						// PG 数组 vs 标量 -> FK_TYPE_MISMATCH（防数组误判为同族）
						{Name: "tags_ref", DataType: "bigint", Nullable: true, Comment: "标量引用数组"},
						// 保留字命名 -> NAMING_CONVENTION
						{Name: "select", DataType: "int", Nullable: true, Comment: "保留字列"},
					},
					Indexes: []catalog.IndexDef{
						// 带 WHERE 谓词的部分索引不能视为完整外键前置索引
						{Name: "idx_partial_code", Columns: []string{"org_code_ref"}, Where: "is_del = 0"},
						// 非唯一短索引 + 相同前置长索引 -> REDUNDANT_PREFIX_INDEX
						{Name: "idx_short", Columns: []string{"org_id"}},
						{Name: "idx_long", Columns: []string{"org_id", "org_code_ref"}},
					},
				},
			},
			// 3. 缺主键 + 仅挂批注连线的孤立表（批注连线不应掩盖孤立状态）
			{
				ID: "public.BadCamelTable",
				Entity: ERNode{
					ID:      "public.BadCamelTable",
					Schema:  "public",
					Table:   "BadCamelTable",
					Comment: "混合命名且缺主键的孤立表",
					Columns: []ERColumn{
						{Name: "camelCol", DataType: "varchar(32)", Nullable: true, Comment: "驼峰列"},
					},
				},
			},
			// 4. 空列草稿表 -> error 级 ISOLATED_OR_EMPTY_TABLE
			{
				ID: "draft:empty_draft",
				Entity: ERNode{
					ID:      "draft:empty_draft",
					Schema:  "public",
					Table:   "empty_draft",
					IsDraft: true,
					Columns: nil,
				},
			},
			// 5. 外部只读引用表（缺主键/缺注释，但必须免扣健康分）
			{
				ID: "ext:c2:otherdb:public.ext_audit",
				Entity: ERNode{
					ID:             "ext:c2:otherdb:public.ext_audit",
					Schema:         "public",
					Table:          "ext_audit",
					SourceConnID:   "c2",
					SourceDatabase: "otherdb",
					Columns: []ERColumn{
						{Name: "raw_id", DataType: "varchar(64)", Nullable: true},
					},
				},
			},
		},
		Edges: []SavedEREdge{
			// 不兼容类型外键（varchar -> bigint）
			{
				ID: "fk-1", Source: "public.order_item", Target: "public.sys_org",
				Data: SavedEREdgeData{Origin: "fk", SourceColumn: "org_id", TargetColumn: "id"},
			},
			// 窄位宽外键 + 仅部分索引覆盖 -> 应同时报窄位宽 warning 和 UNINDEXED_FOREIGN_KEY
			{
				ID: "fk-2", Source: "public.order_item", Target: "public.sys_org",
				Data: SavedEREdgeData{Origin: "fk", SourceColumn: "org_code_ref", TargetColumn: "org_code"},
			},
			// 标量 vs PG 数组外键 -> FK_TYPE_MISMATCH
			{
				ID: "fk-3", Source: "public.order_item", Target: "public.sys_org",
				Data: SavedEREdgeData{Origin: "fk", SourceColumn: "tags_ref", TargetColumn: "tags"},
			},
			// 批注连线（绝不应消除 BadCamelTable 的孤立告警）
			{
				ID: "anno-e1", Source: "anno-enum-1", Target: "public.BadCamelTable",
				Data: SavedEREdgeData{Origin: "annotation"},
			},
		},
	}

	report := LintERPayload(payload, ERLintOptions{Driver: core.DialectPostgres})

	if report.Summary.CheckedTables != 4 {
		t.Fatalf("expected 4 non-external checked tables, got %d", report.Summary.CheckedTables)
	}
	if report.Summary.ExternalTableCount != 1 {
		t.Fatalf("expected 1 external table, got %d", report.Summary.ExternalTableCount)
	}

	hasIssue := func(ruleID, table, col, severity string) bool {
		for _, iss := range report.Issues {
			if iss.RuleID != ruleID {
				continue
			}
			if table != "" && iss.Table != table {
				continue
			}
			if col != "" && iss.Column != col {
				continue
			}
			if severity != "" && iss.Severity != severity {
				continue
			}
			return true
		}
		return false
	}

	// 1. 必中项验证（iss.Table 为带 schema 的完整表名，保留字命名按 info 提示）
	checks := []struct {
		desc     string
		ruleID   string
		table    string
		col      string
		severity string
	}{
		{"空列草稿表 error", "ISOLATED_OR_EMPTY_TABLE", "public.empty_draft", "", "error"},
		{"缺主键 error", "NO_PRIMARY_KEY", "public.BadCamelTable", "", "error"},
		{"大字段主键 warning", "LOB_PRIMARY_KEY", "public.order_item", "pk_blob", "warning"},
		{"缺表注释 warning", "MISSING_TABLE_COMMENT", "public.order_item", "", "warning"},
		{"按表聚合缺列注释 warning", "MISSING_COLUMN_COMMENTS", "public.order_item", "", "warning"},
		{"保留字列 info", "NAMING_CONVENTION", "public.order_item", "select", "info"},
		{"冗余前缀索引 info", "REDUNDANT_PREFIX_INDEX", "public.order_item", "", "info"},
		{"仅挂批注线的孤立表 info", "ISOLATED_OR_EMPTY_TABLE", "public.BadCamelTable", "", "info"},
		{"类型不兼容外键 error", "FK_TYPE_MISMATCH", "public.order_item", "org_id", "error"},
		{"数组与标量外键不兼容 error", "FK_TYPE_MISMATCH", "public.order_item", "tags_ref", "error"},
		{"子表窄位宽 warning", "FK_TYPE_MISMATCH", "public.order_item", "org_code_ref", "warning"},
		{"仅带 WHERE 部分索引的外键降级为 info 提示", "UNINDEXED_FK_PARTIAL_ONLY", "public.order_item", "org_code_ref", "info"},
		{"完全无索引的外键报 warning", "UNINDEXED_FOREIGN_KEY", "public.order_item", "tags_ref", "warning"},
	}
	if report.IntegrityScore < 0 || report.IntegrityScore > 100 || report.DocScore < 0 || report.DocScore > 100 || report.IndexScore < 0 || report.IndexScore > 100 {
		t.Errorf("sub-scores out of [0,100]: integrity=%d doc=%d index=%d", report.IntegrityScore, report.DocScore, report.IndexScore)
	}
	for _, ck := range checks {
		if !hasIssue(ck.ruleID, ck.table, ck.col, ck.severity) {
			t.Errorf("missing expected lint issue [%s] (rule=%s table=%s col=%s sev=%s); got issues: %+v",
				ck.desc, ck.ruleID, ck.table, ck.col, ck.severity, report.Issues)
		}
	}

	// 2. 防误报护栏验证
	// sys_org 的短唯一索引 uk_org_code 绝不可误报为冗余前缀索引
	if hasIssue("REDUNDANT_PREFIX_INDEX", "public.sys_org", "", "") {
		t.Errorf("false positive: unique prefix index uk_org_code on sys_org should not be flagged as redundant")
	}
	// order_item 的缺列注释应按表聚合为单条记录，包含 org_id 与 org_code_ref
	colCommentIssues := 0
	for _, iss := range report.Issues {
		if iss.RuleID == "MISSING_COLUMN_COMMENTS" && iss.Table == "public.order_item" {
			colCommentIssues++
			if len(iss.Columns) != 2 {
				t.Errorf("expected 2 aggregated missing-comment columns on order_item, got %v", iss.Columns)
			}
		}
	}
	if colCommentIssues != 1 {
		t.Errorf("expected exactly 1 aggregated MISSING_COLUMN_COMMENTS issue for order_item, got %d", colCommentIssues)
	}

	// 3. 验证外部只读表免扣分：单独跑只有外部表与干净表时健康分保持 100
	cleanWithExt := SavedERPayload{
		Version: 1,
		Nodes:   []SavedERNode{payload.Nodes[0], payload.Nodes[4]},
		Edges:   []SavedEREdge{{ID: "rel1", Source: "public.sys_org", Target: "ext:c2:otherdb:public.ext_audit", Data: SavedEREdgeData{Origin: "custom", RelationKind: "logical"}}},
	}
	cleanReport := LintERPayload(cleanWithExt, ERLintOptions{Driver: core.DialectPostgres})
	if cleanReport.Score != 100 {
		t.Errorf("external read-only table should not deduct health score; got score=%d issues=%+v", cleanReport.Score, cleanReport.Issues)
	}

	// 4. 验证 MySQL 族 UNSIGNED 符号不一致报错
	mysqlPayload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{
				ID: "t_parent",
				Entity: ERNode{
					ID: "t_parent", Table: "t_parent", Comment: "父表",
					Columns: []ERColumn{{Name: "id", DataType: "bigint unsigned", IsPrimaryKey: true, Comment: "ID"}},
				},
			},
			{
				ID: "t_child",
				Entity: ERNode{
					ID: "t_child", Table: "t_child", Comment: "子表",
					Columns: []ERColumn{
						{Name: "id", DataType: "bigint unsigned", IsPrimaryKey: true, Comment: "ID"},
						{Name: "parent_id", DataType: "bigint", Comment: "有符号外键"},
					},
					Indexes: []catalog.IndexDef{{Name: "idx_pid", Columns: []string{"parent_id"}}},
				},
			},
		},
		Edges: []SavedEREdge{
			{ID: "fk-m", Source: "t_child", Target: "t_parent", Data: SavedEREdgeData{Origin: "fk", SourceColumn: "parent_id", TargetColumn: "id"}},
		},
	}
	mysqlReport := LintERPayload(mysqlPayload, ERLintOptions{Driver: core.DialectMySQL})
	foundUnsignedErr := false
	for _, iss := range mysqlReport.Issues {
		if iss.RuleID == "FK_TYPE_MISMATCH" && iss.Severity == "error" && strings.Contains(iss.Message, "UNSIGNED") {
			foundUnsignedErr = true
			break
		}
	}
	if !foundUnsignedErr {
		t.Errorf("expected MySQL UNSIGNED mismatch error, got issues: %+v", mysqlReport.Issues)
	}
}

func TestExportEROffice_XLSXAndDOCXValidity(t *testing.T) {
	payload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{
				ID: "billing.sys_user",
				Entity: ERNode{
					ID:      "billing.sys_user",
					Schema:  "billing",
					Table:   "sys_user",
					Comment: "用户主表 & <国密> 样本\n第二行说明",
					Columns: []ERColumn{
						{Name: "id", DataType: "bigint", IsPrimaryKey: true, Nullable: false, Comment: "64位雪花主键"},
						{Name: "status", DataType: "smallint", Nullable: false, DefaultExpr: "-1", Comment: "状态默认值测试（负数绝不加单引号）"},
						{Name: "formula_like", DataType: "varchar(64)", Nullable: true, DefaultExpr: "=SUM(A1:A2)", Comment: "纯文本防公式注入测试"},
						{Name: "mobile_cipher", DataType: "varchar(512)", Nullable: true, Comment: "手机号密文", SemanticTags: []string{"encrypted"}},
						{Name: "mobile_blind_idx", DataType: "varchar(64)", Nullable: true, Comment: "手机号盲索引", SemanticTags: []string{"blind_index"}},
					},
					Indexes: []catalog.IndexDef{
						{Name: "idx_mobile_blind", Columns: []string{"mobile_blind_idx"}, Where: "status >= 0"},
					},
					Checks: []catalog.CheckDef{
						{Name: "ck_status", Expression: "status IN (-1, 0, 1)"},
					},
				},
			},
			{
				ID: "billing.sys_membership",
				Entity: ERNode{
					ID:      "billing.sys_membership",
					Schema:  "billing",
					Table:   "sys_membership",
					Comment: "组织任职关系表",
					Columns: []ERColumn{
						{Name: "id", DataType: "bigint", IsPrimaryKey: true, Nullable: false, Comment: "主键"},
						{Name: "user_id", DataType: "bigint", IsForeignKey: true, Nullable: false, Comment: "用户ID"},
					},
					Indexes: []catalog.IndexDef{{Name: "idx_uid", Columns: []string{"user_id"}}},
				},
			},
		},
		Annotations: []SavedERAnnotation{
			{
				ID: "grp-1", Type: "groupZone",
				Data: SavedERAnnotationData{Title: "① 身份核心域", Members: []string{"billing.sys_user", "billing.sys_membership"}},
			},
			{
				ID: "enum-1", Type: "enumCard",
				Data: SavedERAnnotationData{
					Title: "用户状态枚举",
					EnumItems: []EREnumItem{
						{Code: "0", Label: "停用"},
						{Code: "1", Label: "正常"},
					},
				},
			},
		},
		Edges: []SavedEREdge{
			{
				ID: "fk-m-u", Source: "billing.sys_membership", Target: "billing.sys_user",
				Data: SavedEREdgeData{Origin: "fk", SourceColumn: "user_id", TargetColumn: "id", FKName: "fk_membership_user"},
			},
		},
	}

	scenarios := []storage.ERScenario{
		{
			ID:       "scn-1",
			Title:    "核心用例：国密敏感字段检索",
			Category: "use_case",
			Tags:     []string{"国密", "安全"},
			Markdown: "### 业务背景\n按 [[sys_user.mobile_blind_idx]] 精确命中。",
			Bindings: []storage.ERScenarioBinding{
				{Target: "billing.sys_user", Columns: []string{"id", "mobile_cipher", "mobile_blind_idx"}, Role: "用户主表"},
			},
			SampleDatasets: []storage.ERScenarioSampleDataset{
				{
					Table:            "billing.sys_user",
					Caption:          "脱敏示例数据",
					HighlightColumns: []string{"mobile_blind_idx"},
					Rows: []map[string]any{
						{"id": "925563146779615234", "status": 1, "mobile_blind_idx": "sm3_abc123"},
					},
				},
			},
			Steps: []storage.ERScenarioStep{
				{Title: "1. 计算 SM3 盲索引", FocusTables: []string{"billing.sys_user"}, Note: "密文不可直接 LIKE，走盲索引等值检索"},
			},
		},
	}

	// 1. 测试 .xlsx 导出并严检 OOXML 结构不变量
	xlsxRes, err := RenderERPayload(RenderERPayloadRequest{
		Name:      "billing_v2",
		Driver:    "kingbase",
		Database:  "app_dev",
		Schema:    "billing",
		Format:    "xlsx",
		Payload:   payload,
		Scenarios: scenarios,
	})
	if err != nil {
		t.Fatalf("RenderERPayload xlsx failed: %v", err)
	}
	if xlsxRes.BinaryBase64 == "" || xlsxRes.ImageBase64 != "" {
		t.Fatalf("xlsx must populate BinaryBase64 only; binary=%d image=%d", len(xlsxRes.BinaryBase64), len(xlsxRes.ImageBase64))
	}
	xlsxBytes, err := base64.StdEncoding.DecodeString(xlsxRes.BinaryBase64)
	if err != nil {
		t.Fatalf("decode xlsx base64 failed: %v", err)
	}
	zrXlsx, err := zip.NewReader(bytes.NewReader(xlsxBytes), int64(len(xlsxBytes)))
	if err != nil {
		t.Fatalf("xlsx is not valid zip: %v", err)
	}
	xlsxFiles := make(map[string]string, len(zrXlsx.File))
	for _, f := range zrXlsx.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s failed: %v", f.Name, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		xlsxFiles[f.Name] = string(raw)
		// 每个 XML/RELS 条目必须严格通过 encoding/xml 语法校验
		dec := xml.NewDecoder(bytes.NewReader(raw))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("xlsx entry %s invalid XML: %v", f.Name, err)
			}
		}
	}

	// 验证 styles.xml 严格保留前 2 个系统 fill（none + gray125）
	stylesXML := xlsxFiles["xl/styles.xml"]
	if !strings.Contains(stylesXML, `patternType="none"`) || !strings.Contains(stylesXML, `patternType="gray125"`) {
		t.Fatalf("xlsx styles.xml must reserve fills[0]=none and fills[1]=gray125")
	}

	// 验证 4 个工作表均严格满足 <sheetViews> 在 <cols> 之前、<cols> 在 <sheetData> 之前，且绝不含公式标签 <f>
	for _, sheetPath := range []string{
		"xl/worksheets/sheet1.xml",
		"xl/worksheets/sheet2.xml",
		"xl/worksheets/sheet3.xml",
		"xl/worksheets/sheet4.xml",
	} {
		xmlStr, ok := xlsxFiles[sheetPath]
		if !ok {
			t.Fatalf("missing expected worksheet %s", sheetPath)
		}
		iViews := strings.Index(xmlStr, "<sheetViews>")
		iCols := strings.Index(xmlStr, "<cols>")
		iData := strings.Index(xmlStr, "<sheetData>")
		if !(iViews > 0 && iCols > iViews && iData > iCols) {
			t.Fatalf("%s violates OOXML element order: views=%d cols=%d data=%d", sheetPath, iViews, iCols, iData)
		}
		if strings.Contains(xmlStr, "<f>") || strings.Contains(xmlStr, "<f ") {
			t.Fatalf("%s must not contain Excel formula tag <f>", sheetPath)
		}
	}
	// sheet2 字段明细中应原样保存 -1 与 =SUM(A1:A2) 为 inlineStr 纯文本（绝不篡改 -1 为 '-1）
	sheet2 := xlsxFiles["xl/worksheets/sheet2.xml"]
	if !strings.Contains(sheet2, `<t xml:space="preserve">-1</t>`) || strings.Contains(sheet2, `<t xml:space="preserve">&apos;-1</t>`) {
		t.Errorf("sheet2 default value -1 should stay plain inlineStr text without leading apostrophe")
	}
	if !strings.Contains(sheet2, `<t xml:space="preserve">=SUM(A1:A2)</t>`) {
		t.Errorf("sheet2 formula-like string should be stored verbatim in inlineStr")
	}

	// 2. 测试 .docx 导出并严检 WordprocessingML 结构不变量
	docxRes, err := RenderERPayload(RenderERPayloadRequest{
		Name:      "billing_v2",
		Driver:    "kingbase",
		Database:  "app_dev",
		Schema:    "billing",
		Format:    "docx",
		Payload:   payload,
		Scenarios: scenarios,
	})
	if err != nil {
		t.Fatalf("RenderERPayload docx failed: %v", err)
	}
	if docxRes.BinaryBase64 == "" || docxRes.ImageBase64 != "" {
		t.Fatalf("docx must populate BinaryBase64 only")
	}
	docxBytes, err := base64.StdEncoding.DecodeString(docxRes.BinaryBase64)
	if err != nil {
		t.Fatalf("decode docx base64 failed: %v", err)
	}
	zrDocx, err := zip.NewReader(bytes.NewReader(docxBytes), int64(len(docxBytes)))
	if err != nil {
		t.Fatalf("docx is not valid zip: %v", err)
	}
	docxFiles := make(map[string]string, len(zrDocx.File))
	for _, f := range zrDocx.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open docx entry %s failed: %v", f.Name, err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		docxFiles[f.Name] = string(raw)
		dec := xml.NewDecoder(bytes.NewReader(raw))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("docx entry %s invalid XML: %v", f.Name, err)
			}
		}
	}
	docXML, ok := docxFiles["word/document.xml"]
	if !ok {
		t.Fatalf("missing word/document.xml in docx")
	}
	if _, ok := docxFiles["word/styles.xml"]; !ok {
		t.Fatalf("missing word/styles.xml in docx")
	}
	if strings.Contains(docXML, "<w:tc></w:tc>") {
		t.Fatalf("docx must never contain empty <w:tc></w:tc> cell without <w:p/>")
	}
	if !strings.Contains(docXML, `w:orient="landscape"`) || !strings.Contains(docXML, `<w:tblHeader/>`) {
		t.Fatalf("docx should use landscape page layout and repeatable table header")
	}
	if !strings.Contains(docXML, "核心用例：国密敏感字段检索") || !strings.Contains(docXML, "925563146779615234") {
		t.Fatalf("docx should include scenario title and sample dataset values")
	}
	if !strings.Contains(docXML, "<w:br/>") {
		t.Fatalf("docx should convert multi-line comments into <w:br/> line breaks")
	}
}

func TestSavedERPayload_ViewsPruneAndRemap(t *testing.T) {
	payload := SavedERPayload{
		Version: 1,
		Nodes: []SavedERNode{
			{ID: "draft:t1", Entity: ERNode{ID: "draft:t1", Table: "t1", IsDraft: true}},
			{ID: "public.t2", Entity: ERNode{ID: "public.t2", Table: "t2"}},
			{ID: "public.t3", Entity: ERNode{ID: "public.t3", Table: "t3"}},
		},
		Views: []SavedERView{
			{
				ID:             "view-core",
				Name:           "核心视图",
				VisibleNodeIDs: []string{"draft:t1", "public.t2", "public.t3"},
				Positions: map[string]ERPosition{
					"draft:t1":  {X: 100, Y: 200},
					"public.t2": {X: 400, Y: 200},
					"public.t3": {X: 700, Y: 200},
				},
			},
		},
	}

	// JSON 往返保真
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	roundtrip, err := ParseSavedERPayload(string(raw))
	if err != nil || len(roundtrip.Views) != 1 || roundtrip.Views[0].Name != "核心视图" {
		t.Fatalf("roundtrip views mismatch: %+v err=%v", roundtrip.Views, err)
	}

	// 1. 删表清理
	PruneRemovedNodeIDsFromViews(&roundtrip, map[string]bool{"public.t3": true})
	if len(roundtrip.Views[0].VisibleNodeIDs) != 2 {
		t.Fatalf("expected 2 visible nodes after prune, got %v", roundtrip.Views[0].VisibleNodeIDs)
	}
	if _, exists := roundtrip.Views[0].Positions["public.t3"]; exists {
		t.Fatalf("expected pruned node position removed from view")
	}

	// 2. 草稿转正重映射
	RemapNodeIDsInViews(&roundtrip, map[string]string{"draft:t1": "public.t1"})
	foundNew := false
	for _, id := range roundtrip.Views[0].VisibleNodeIDs {
		if id == "draft:t1" {
			t.Fatalf("old draft id should be remapped")
		}
		if id == "public.t1" {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("expected remapped id public.t1 in visible_node_ids")
	}
	if pos, ok := roundtrip.Views[0].Positions["public.t1"]; !ok || pos.X != 100 || pos.Y != 200 {
		t.Fatalf("expected position migrated to public.t1, got %+v", roundtrip.Views[0].Positions)
	}
	if _, stillOld := roundtrip.Views[0].Positions["draft:t1"]; stillOld {
		t.Fatalf("old draft position key should be deleted after remap")
	}
}

func TestV051_ComposePatchAndSliceERViews(t *testing.T) {
	ctx := context.Background()
	st, err := storage.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	svc := NewService(nil, nil, nil)
	svc.SetStore(st)
	access := storage.ERDiagramAccessContext{UserID: "u1", Username: "admin", IsAdmin: true, IncludeAll: true}

	// 1. create_er_diagram 一步带入多个草稿表、分组框、附着枚举卡及专题子视图
	composed, err := svc.ComposeERDiagram(ctx, ComposeERRequest{
		Name:   "多子视图测试图",
		Driver: "postgres",
		DraftTables: []ERDraftTableInput{
			{
				Table: "sys_user", Comment: "用户表",
				Columns: []ERDraftColumnInput{
					{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"},
					{Name: "status", DataType: "smallint", Comment: "状态"},
				},
			},
			{
				Table: "sys_role", Comment: "角色表",
				Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}},
			},
			{
				Table: "biz_order", Comment: "订单表",
				Columns: []ERDraftColumnInput{{Name: "id", DataType: "bigint", IsPrimaryKey: true, Comment: "主键"}},
			},
		},
		Relations: []ERRelationInput{
			{Source: "sys_user", Target: "sys_role", SourceColumn: "id", TargetColumn: "id", RelationKind: "logical"},
		},
		Annotations: []ERAnnotationInput{
			{Type: "groupZone", Title: "IAM 域", Members: []string{"sys_user", "sys_role"}, Color: "blue"},
			{
				Type: "enumCard", Title: "用户状态枚举", AttachTo: "sys_user.status",
				EnumItems: []EREnumItem{{Code: "0", Label: "正常"}, {Code: "1", Label: "停用"}},
			},
		},
		Views: []ERViewInput{
			{
				ID:          "view-iam",
				Name:        "仅 IAM 鉴权",
				Description: "聚焦用户与角色子域",
				Tables:      []string{"sys_user", "sys_role"},
				Positions: map[string]ERPosition{
					"sys_user": {X: 120, Y: 160},
					"sys_role": {X: 520, Y: 160},
				},
			},
		},
	}, access)
	if err != nil {
		t.Fatalf("ComposeERDiagram failed: %v", err)
	}
	if composed.Stats.Views != 1 || len(composed.Summary.Views) != 1 {
		t.Fatalf("expected 1 view in stats/summary, got stats=%d views=%+v", composed.Stats.Views, composed.Summary.Views)
	}
	if composed.Summary.Views[0].ID != "view-iam" || composed.Summary.Views[0].TableCount != 2 || !composed.Summary.Views[0].HasCustomPos {
		t.Fatalf("unexpected view summary: %+v", composed.Summary.Views[0])
	}

	// 2. PatchERDiagram 增量新增第二个子视图并更新已有子视图
	patched, err := svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID: composed.Diagram.ID,
		UpsertViews: []ERViewInput{
			{Name: "仅订单域", Tables: []string{"biz_order"}},
		},
		ReturnView: "summary",
	}, access)
	if err != nil {
		t.Fatalf("PatchERDiagram upsert_views failed: %v", err)
	}
	if patched.Stats.Views != 2 || len(patched.Summary.Views) != 2 {
		t.Fatalf("expected 2 views after patch, got %+v", patched.Summary.Views)
	}

	// 3. 按 view_id 导出 Markdown 与 XLSX，应只含 IAM 2 张表（含附着枚举卡）且不包含 biz_order
	rec, err := st.GetERDiagramForAccess(ctx, composed.Diagram.ID, access)
	if err != nil {
		t.Fatalf("GetERDiagramForAccess failed: %v", err)
	}
	mdOut, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format: "markdown",
		ViewID: "view-iam",
	})
	if err != nil {
		t.Fatalf("ExportERDiagram(view_id) markdown failed: %v", err)
	}
	if mdOut.ViewID != "view-iam" {
		t.Fatalf("expected view_id=view-iam, got %q", mdOut.ViewID)
	}
	if !strings.Contains(mdOut.Content, "sys_user") || !strings.Contains(mdOut.Content, "sys_role") || !strings.Contains(mdOut.Content, "用户状态枚举") {
		t.Fatalf("view slice markdown missing expected tables/enum card")
	}
	if strings.Contains(mdOut.Content, "biz_order") {
		t.Fatalf("view slice markdown should NOT contain excluded table biz_order")
	}

	// 验证同时传 scenario_id 与 view_id 必须拒绝
	if _, err := ExportERDiagram(rec, ExportERDiagramOptions{
		Format:     "markdown",
		ScenarioID: "sc1",
		ViewID:     "view-iam",
	}); err == nil {
		t.Fatalf("expected error when both scenario_id and view_id are set")
	}

	// 验证带专属坐标的子视图切片不传 CompactSliceLayout 时应保留手调坐标
	parsedPayload, _ := ParseSavedERPayload(rec.PayloadJSON)
	slicedPayload, _, _, err := SliceERPayloadForView(parsedPayload, nil, rec.Database, rec.Schema, "view-iam", nil)
	if err != nil {
		t.Fatalf("SliceERPayloadForView failed: %v", err)
	}
	for _, n := range slicedPayload.Nodes {
		if n.Entity.Table == "sys_user" && (n.Position.X != 120 || n.Position.Y != 160) {
			t.Fatalf("expected custom position (120,160) preserved, got %+v", n.Position)
		}
	}

	// 4. 移除子视图
	patched2, err := svc.PatchERDiagram(ctx, PatchERRequest{
		DiagramID:     composed.Diagram.ID,
		RemoveViewIDs: []string{"仅订单域"},
		ReturnView:    "summary",
	}, access)
	if err != nil {
		t.Fatalf("PatchERDiagram remove_view_ids failed: %v", err)
	}
	if patched2.Stats.Views != 1 {
		t.Fatalf("expected 1 view remaining after remove, got %d", patched2.Stats.Views)
	}
}

func TestV051_RenderDictionaryBundleAllFormats(t *testing.T) {
	defZero := "0"
	tables := []catalog.TableSchema{
		{
			Schema:  "public",
			Name:    "sys_org",
			Comment: "组织机构表",
			Columns: []catalog.ColumnDef{
				{Name: "id", DataType: "bigint", Nullable: false, IsPrimaryKey: true, Comment: "主键ID"},
				{Name: "org_name", DataType: "varchar(128)", Nullable: false, Comment: "组织名称"},
				{Name: "is_del", DataType: "smallint", Nullable: false, DefaultExpr: &defZero, Comment: "逻辑删除"},
			},
			PrimaryKey: []string{"id"},
			Indexes: []catalog.IndexDef{
				{Name: "idx_sys_org_name", Columns: []string{"org_name"}, Unique: true, Where: "is_del = 0"},
			},
		},
	}

	for _, fmtName := range []string{"markdown", "html", "xlsx", "docx"} {
		res, err := RenderDictionaryBundle("app_core", "public", tables, ExportDictionaryOptions{
			Format:   fmtName,
			Dialect:  core.DialectPostgres,
			ConnName: "dev_pg",
		})
		if err != nil {
			t.Fatalf("RenderDictionaryBundle(%s) failed: %v", fmtName, err)
		}
		if res.TableCount != 1 || res.SizeBytes <= 0 || res.SHA256 == "" {
			t.Fatalf("RenderDictionaryBundle(%s) bad metadata: %+v", fmtName, res)
		}
		if fmtName == "xlsx" || fmtName == "docx" {
			raw, dErr := base64.StdEncoding.DecodeString(res.BinaryBase64)
			if dErr != nil || len(raw) < 4 || raw[0] != 'P' || raw[1] != 'K' {
				t.Fatalf("RenderDictionaryBundle(%s) invalid OOXML zip payload", fmtName)
			}
			zr, zErr := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if zErr != nil || len(zr.File) == 0 {
				t.Fatalf("RenderDictionaryBundle(%s) zip open failed: %v", fmtName, zErr)
			}
		} else {
			if !strings.Contains(res.Content, "sys_org") || !strings.Contains(res.Content, "组织机构表") {
				t.Fatalf("RenderDictionaryBundle(%s) missing table/comment content", fmtName)
			}
		}
	}
}
