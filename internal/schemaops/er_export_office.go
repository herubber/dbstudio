package schemaops

import (
	"archive/zip"
	"bytes"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/herubber/dbstudio/internal/storage"
)

// sanitizeOfficeXMLText 清理 XML 1.0 非法控制字符并做标准 XML 实体转义（纯文本，绝不产生公式标签）
func sanitizeOfficeXMLText(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == '\t' || r == '\n' || r == '\r' || (r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || (r >= 0x10000 && r <= 0x10FFFF) {
			switch r {
			case '&':
				b.WriteString("&amp;")
			case '<':
				b.WriteString("&lt;")
			case '>':
				b.WriteString("&gt;")
			case '"':
				b.WriteString("&quot;")
			case '\'':
				b.WriteString("&apos;")
			default:
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func displayWidthRunes(s string) float64 {
	var w float64
	for _, r := range s {
		if r == '\n' || r == '\r' {
			break
		}
		if r > 0x7f {
			w += 2.05
		} else {
			w += 1.05
		}
	}
	return w
}

func xlsxColRef(colIdx int) string {
	colIdx++ // 1-based
	var buf [8]byte
	pos := len(buf)
	for colIdx > 0 {
		colIdx--
		pos--
		buf[pos] = byte('A' + (colIdx % 26))
		colIdx /= 26
	}
	return string(buf[pos:])
}

type xlsxSheetSpec struct {
	Name      string
	Headers   []string
	Rows      [][]string
	MinWidths []float64
	MaxWidths []float64
}

func buildGroupLookupForOffice(payload SavedERPayload) map[string]string {
	m := make(map[string]string, len(payload.Nodes))
	for _, a := range payload.Annotations {
		if a.Type != "groupZone" {
			continue
		}
		title := strings.TrimSpace(a.Data.Title)
		if title == "" {
			title = "业务域分组"
		}
		for _, mid := range a.Data.Members {
			if _, exists := m[mid]; !exists {
				m[mid] = title
			}
		}
	}
	return m
}

func formatSemanticTagsCN(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		if info, ok := ColumnSemanticTagMeta(t); ok {
			out = append(out, info.Label)
		} else {
			out = append(out, t)
		}
	}
	return strings.Join(out, " / ")
}

func formatTableSourceLabel(ent ERNode) string {
	if ent.IsDraft {
		return "设计态草稿表"
	}
	if IsExternalRefNode(ent) {
		parts := []string{}
		if ent.SourceConnName != "" {
			parts = append(parts, ent.SourceConnName)
		}
		if ent.SourceDatabase != "" {
			parts = append(parts, ent.SourceDatabase)
		}
		if len(parts) > 0 {
			return "外部只读引用 (" + strings.Join(parts, "/") + ")"
		}
		return "外部只读引用"
	}
	return "主库物理表"
}

func sortedNodesForOffice(payload SavedERPayload, groupByNode map[string]string) []SavedERNode {
	nodes := append([]SavedERNode(nil), payload.Nodes...)
	sort.SliceStable(nodes, func(i, j int) bool {
		gi := groupByNode[nodes[i].ID]
		gj := groupByNode[nodes[j].ID]
		if gi == "" {
			gi = "\uffff"
		}
		if gj == "" {
			gj = "\uffff"
		}
		if gi != gj {
			return gi < gj
		}
		return strings.ToLower(nodes[i].ID) < strings.ToLower(nodes[j].ID)
	})
	return nodes
}

func displayTableName(ent ERNode) string {
	if ent.Schema != "" {
		return ent.Schema + "." + ent.Table
	}
	return ent.Table
}

// RenderERDataDictionaryXLSX 使用纯 Go 标准库 archive/zip + OOXML 生成 4 工作表交付级 Excel 数据字典（零外部依赖，Excel/WPS/LibreOffice 100% 兼容）
func RenderERDataDictionaryXLSX(rec storage.SavedERDiagram, payload SavedERPayload, scenarios []storage.ERScenario) ([]byte, error) {
	groupByNode := buildGroupLookupForOffice(payload)
	nodes := sortedNodesForOffice(payload, groupByNode)
	nodeByID := make(map[string]SavedERNode, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	// Sheet 1: 表目录总览
	s1Rows := make([][]string, 0, len(nodes))
	for idx, n := range nodes {
		ent := n.Entity
		tagCols := 0
		for _, c := range ent.Columns {
			if len(c.SemanticTags) > 0 {
				tagCols++
			}
		}
		s1Rows = append(s1Rows, []string{
			strconv.Itoa(idx + 1),
			groupByNode[n.ID],
			ent.Schema,
			ent.Table,
			strings.TrimSpace(ent.Comment),
			strconv.Itoa(len(ent.Columns)),
			strconv.Itoa(len(ent.Indexes)),
			strconv.Itoa(len(ent.Checks)),
			strconv.Itoa(tagCols),
			formatTableSourceLabel(ent),
		})
	}

	// Sheet 2: 字段明细字典
	s2Rows := make([][]string, 0, len(nodes)*12)
	for _, n := range nodes {
		ent := n.Entity
		tName := displayTableName(ent)
		for idx, c := range ent.Columns {
			pkStr := ""
			if c.IsPrimaryKey {
				pkStr = "PK"
			}
			fkStr := ""
			if c.IsForeignKey {
				fkStr = "FK"
			}
			notNullStr := ""
			if !c.Nullable {
				notNullStr = "NOT NULL"
			}
			uniqStr := ""
			if c.Unique || c.IsPrimaryKey {
				uniqStr = "UNIQUE"
			}
			extra := c.DefaultExpr
			if c.AutoIncrement {
				if extra != "" {
					extra = "AUTO_INCREMENT; " + extra
				} else {
					extra = "AUTO_INCREMENT"
				}
			}
			if c.GeneratedExpr != "" {
				kind := "VIRTUAL"
				if c.GeneratedStored {
					kind = "STORED"
				}
				extra = fmt.Sprintf("GENERATED (%s) %s", c.GeneratedExpr, kind)
			}
			s2Rows = append(s2Rows, []string{
				tName,
				strconv.Itoa(idx + 1),
				c.Name,
				c.DataType,
				pkStr,
				fkStr,
				notNullStr,
				uniqStr,
				extra,
				formatSemanticTagsCN(c.SemanticTags),
				strings.TrimSpace(c.Comment),
			})
		}
	}

	// Sheet 3: 索引与约束（PK + 二级/部分唯一索引 + CHECK + 物理外键）
	s3Rows := make([][]string, 0, len(nodes)*4)
	for _, n := range nodes {
		ent := n.Entity
		tName := displayTableName(ent)
		var pkCols []string
		for _, c := range ent.Columns {
			if c.IsPrimaryKey {
				pkCols = append(pkCols, c.Name)
			}
		}
		if len(pkCols) > 0 {
			s3Rows = append(s3Rows, []string{tName, "PRIMARY KEY", "PRIMARY", strings.Join(pkCols, ", "), ""})
		}
		for _, ix := range ent.Indexes {
			kind := "INDEX"
			if ix.Unique {
				kind = "UNIQUE INDEX"
			}
			if strings.TrimSpace(ix.Where) != "" {
				kind = "PARTIAL " + kind
			}
			var details []string
			if ix.IndexType != "" {
				details = append(details, "USING "+strings.ToUpper(ix.IndexType))
			}
			if ix.OpClass != "" {
				details = append(details, "OpClass: "+ix.OpClass)
			}
			if strings.TrimSpace(ix.Where) != "" {
				details = append(details, "WHERE "+strings.TrimSpace(ix.Where))
			}
			if strings.TrimSpace(ix.Comment) != "" {
				details = append(details, strings.TrimSpace(ix.Comment))
			}
			s3Rows = append(s3Rows, []string{tName, kind, ix.Name, strings.Join(ix.Columns, ", "), strings.Join(details, " | ")})
		}
		for _, ck := range ent.Checks {
			s3Rows = append(s3Rows, []string{tName, "CHECK", ck.Name, "", strings.TrimSpace(ck.Expression)})
		}
		for _, fk := range ent.ForeignKeys {
			ref := fk.RefTable
			if fk.RefSchema != "" {
				ref = fk.RefSchema + "." + fk.RefTable
			}
			detail := fmt.Sprintf("REFERENCES %s(%s)", ref, strings.Join(fk.RefColumns, ", "))
			if fk.OnDelete != "" {
				detail += " ON DELETE " + fk.OnDelete
			}
			if fk.OnUpdate != "" {
				detail += " ON UPDATE " + fk.OnUpdate
			}
			s3Rows = append(s3Rows, []string{tName, "FOREIGN KEY", fk.Name, strings.Join(fk.Columns, ", "), detail})
		}
	}

	// Sheet 4: 业务枚举与关联矩阵（兼附业务场景目录）
	s4Rows := make([][]string, 0, len(payload.Edges)+len(payload.Annotations)*4+len(scenarios))
	for _, a := range payload.Annotations {
		if a.Type != "enumCard" {
			continue
		}
		for _, it := range a.Data.EnumItems {
			s4Rows = append(s4Rows, []string{
				"枚举字典",
				strings.TrimSpace(a.Data.Title),
				a.Data.TargetColumn,
				it.Code,
				it.Label,
				strings.TrimSpace(it.Note),
			})
		}
	}
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		srcName := e.Source
		if sn, ok := nodeByID[e.Source]; ok {
			srcName = displayTableName(sn.Entity)
		}
		tgtName := e.Target
		if tn, ok := nodeByID[e.Target]; ok {
			tgtName = displayTableName(tn.Entity)
		}
		kind := "物理外键"
		if e.Data.Origin != "fk" {
			if e.Data.RelationKind == "planned_fk" {
				kind = "规划外键"
			} else {
				kind = "业务弱关联"
			}
		}
		pairs := EdgeColumnPairs(e.Data)
		pairStrs := make([]string, 0, len(pairs))
		for _, p := range pairs {
			pairStrs = append(pairStrs, fmt.Sprintf("%s -> %s", p.SourceColumn, p.TargetColumn))
		}
		card := e.Data.Cardinality
		if card == "" {
			card = "N:1"
		}
		s4Rows = append(s4Rows, []string{
			"表间关系",
			kind + " (" + card + ")",
			srcName + " → " + tgtName,
			strings.Join(pairStrs, "; "),
			e.Data.FKName,
			strings.TrimSpace(e.Data.Note),
		})
	}
	for _, sc := range scenarios {
		targets := make([]string, 0, len(sc.Bindings))
		for _, b := range sc.Bindings {
			targets = append(targets, b.Target)
		}
		s4Rows = append(s4Rows, []string{
			"业务场景",
			sc.Title,
			strings.Join(targets, ", "),
			strings.Join(sc.Tags, ", "),
			fmt.Sprintf("%d 步 / %d 示例表", len(sc.Steps), len(sc.SampleDatasets)),
			strings.TrimSpace(sc.Category),
		})
	}

	sheets := []xlsxSheetSpec{
		{
			Name:      "表目录总览",
			Headers:   []string{"序号", "业务域分组", "模式(Schema)", "表名", "表中文注释", "字段数", "索引数", "CHECK数", "安全徽标列", "表来源"},
			Rows:      s1Rows,
			MinWidths: []float64{6, 18, 12, 24, 34, 8, 8, 9, 10, 18},
		},
		{
			Name:      "字段明细字典",
			Headers:   []string{"表名", "序号", "字段名", "数据类型", "PK", "FK", "非空", "唯一", "默认值/生成式", "安全语义徽标", "字段中文注释"},
			Rows:      s2Rows,
			MinWidths: []float64{24, 6, 20, 18, 5, 5, 10, 8, 18, 16, 36},
		},
		{
			Name:      "索引与约束",
			Headers:   []string{"表名", "类型", "约束/索引名", "涉及列", "定义详情 (WHERE / OpClass / CHECK / 引用)"},
			Rows:      s3Rows,
			MinWidths: []float64{24, 15, 26, 24, 46},
		},
		{
			Name:      "业务枚举与关联矩阵",
			Headers:   []string{"分类", "名称/关系类型", "锚定目标/关联表", "码值/列映射/标签", "业务含义/约束名", "补充说明"},
			Rows:      s4Rows,
			MinWidths: []float64{10, 22, 28, 26, 22, 32},
		},
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	// 1. [Content_Types].xml
	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for i := range sheets {
		fmt.Fprintf(&ct, "\n  <Override PartName=\"/xl/worksheets/sheet%d.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml\"/>", i+1)
	}
	ct.WriteString("\n</Types>")
	if err := writeZipEntry(zw, "[Content_Types].xml", ct.String()); err != nil {
		return nil, err
	}

	// 2. _rels/.rels
	if err := writeZipEntry(zw, "_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`); err != nil {
		return nil, err
	}

	// 3. xl/_rels/workbook.xml.rels & xl/workbook.xml
	var wbRels, wbSheets strings.Builder
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	wbSheets.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>`)
	for i, sh := range sheets {
		fmt.Fprintf(&wbRels, "\n  <Relationship Id=\"rId%d\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet\" Target=\"worksheets/sheet%d.xml\"/>", i+1, i+1)
		fmt.Fprintf(&wbSheets, "\n    <sheet name=\"%s\" sheetId=\"%d\" r:id=\"rId%d\"/>", sanitizeOfficeXMLText(sh.Name), i+1, i+1)
	}
	fmt.Fprintf(&wbRels, "\n  <Relationship Id=\"rId%d\" Type=\"http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles\" Target=\"styles.xml\"/>\n</Relationships>", len(sheets)+1)
	wbSheets.WriteString("\n  </sheets>\n</workbook>")

	if err := writeZipEntry(zw, "xl/_rels/workbook.xml.rels", wbRels.String()); err != nil {
		return nil, err
	}
	if err := writeZipEntry(zw, "xl/workbook.xml", wbSheets.String()); err != nil {
		return nil, err
	}

	// 4. xl/styles.xml（严格遵守 ECMA-376 fills[0]=none、fills[1]=gray125 保留槽位，自定义底色从 fillId=2 起）
	stylesXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <fonts count="2">
    <font><sz val="10"/><color rgb="FF1E293B"/><name val="微软雅黑"/></font>
    <font><b/><sz val="10"/><color rgb="FFFFFFFF"/><name val="微软雅黑"/></font>
  </fonts>
  <fills count="4">
    <fill><patternFill patternType="none"/></fill>
    <fill><patternFill patternType="gray125"/></fill>
    <fill><patternFill patternType="solid"><fgColor rgb="FF1E3A5F"/><bgColor indexed="64"/></patternFill></fill>
    <fill><patternFill patternType="solid"><fgColor rgb="FFF8FAFC"/><bgColor indexed="64"/></patternFill></fill>
  </fills>
  <borders count="2">
    <border><left/><right/><top/><bottom/><diagonal/></border>
    <border>
      <left style="thin"><color rgb="FFCBD5E1"/></left>
      <right style="thin"><color rgb="FFCBD5E1"/></right>
      <top style="thin"><color rgb="FFCBD5E1"/></top>
      <bottom style="thin"><color rgb="FFCBD5E1"/></bottom>
      <diagonal/>
    </border>
  </borders>
  <cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
  <cellXfs count="3">
    <xf numFmtId="0" fontId="0" fillId="0" borderId="1" xfId="0" applyBorder="1" applyAlignment="1"><alignment vertical="center" wrapText="1"/></xf>
    <xf numFmtId="0" fontId="1" fillId="2" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1" applyAlignment="1"><alignment horizontal="left" vertical="center" wrapText="1"/></xf>
    <xf numFmtId="0" fontId="0" fillId="3" borderId="1" xfId="0" applyFill="1" applyBorder="1" applyAlignment="1"><alignment vertical="center" wrapText="1"/></xf>
  </cellXfs>
</styleSheet>`
	if err := writeZipEntry(zw, "xl/styles.xml", stylesXML); err != nil {
		return nil, err
	}

	// 5. 各工作表 XML（严格遵守 ECMA-376 顺序：<sheetViews> -> <cols> -> <sheetData>）
	for idx, sh := range sheets {
		sheetXML := renderXLSXWorksheetXML(sh)
		if err := writeZipEntry(zw, fmt.Sprintf("xl/worksheets/sheet%d.xml", idx+1), sheetXML); err != nil {
			return nil, err
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func renderXLSXWorksheetXML(sh xlsxSheetSpec) string {
	colCount := len(sh.Headers)
	widths := make([]float64, colCount)
	for i, h := range sh.Headers {
		w := displayWidthRunes(h) + 4
		if i < len(sh.MinWidths) && sh.MinWidths[i] > w {
			w = sh.MinWidths[i]
		}
		widths[i] = w
	}
	for _, row := range sh.Rows {
		for i := 0; i < colCount && i < len(row); i++ {
			w := displayWidthRunes(row[i]) + 3
			if w > widths[i] {
				widths[i] = w
			}
		}
	}
	for i := range widths {
		maxW := 56.0
		if i < len(sh.MaxWidths) && sh.MaxWidths[i] > 0 {
			maxW = sh.MaxWidths[i]
		}
		if widths[i] > maxW {
			widths[i] = maxW
		}
		if widths[i] < 6 {
			widths[i] = 6
		}
	}

	var b strings.Builder
	b.Grow(4096 + len(sh.Rows)*256)
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetViews>
    <sheetView workbookViewId="0">
      <pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/>
    </sheetView>
  </sheetViews>
  <cols>`)
	for i, w := range widths {
		fmt.Fprintf(&b, "\n    <col min=\"%d\" max=\"%d\" width=\"%.1f\" customWidth=\"1\"/>", i+1, i+1, w)
	}
	b.WriteString("\n  </cols>\n  <sheetData>")

	// 表头行（样式 s="1"：深蓝底白字加粗）
	b.WriteString("\n    <row r=\"1\" ht=\"24\" customHeight=\"1\">")
	for i, h := range sh.Headers {
		fmt.Fprintf(&b, `<c r="%s1" s="1" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, xlsxColRef(i), sanitizeOfficeXMLText(h))
	}
	b.WriteString("</row>")

	// 数据行（纯 inlineStr 绝无公式注入，偶行浅灰斑马纹 s="2"）
	for rIdx, row := range sh.Rows {
		rowNum := rIdx + 2
		styleID := 0
		if rIdx%2 == 1 {
			styleID = 2
		}
		fmt.Fprintf(&b, "\n    <row r=\"%d\">", rowNum)
		for cIdx := 0; cIdx < colCount; cIdx++ {
			val := ""
			if cIdx < len(row) {
				val = row[cIdx]
			}
			fmt.Fprintf(&b, `<c r="%s%d" s="%d" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, xlsxColRef(cIdx), rowNum, styleID, sanitizeOfficeXMLText(val))
		}
		b.WriteString("</row>")
	}

	b.WriteString("\n  </sheetData>\n</worksheet>")
	return b.String()
}

// RenderERArchitectureDOCX 使用纯 Go 标准库 archive/zip + OOXML 生成 Word 架构设计说明书 (.docx)，
// 采用 A4 横向排版、显式 tblW/tblGrid、表头跨页重复、空单元格兜底 <w:p/> 与微软雅黑字体声明，兼容 Word/WPS/LibreOffice。
func RenderERArchitectureDOCX(rec storage.SavedERDiagram, payload SavedERPayload, scenarios []storage.ERScenario) ([]byte, error) {
	groupByNode := buildGroupLookupForOffice(payload)
	nodes := sortedNodesForOffice(payload, groupByNode)
	nodeByID := make(map[string]SavedERNode, len(nodes))
	totalCols := 0
	for _, n := range nodes {
		nodeByID[n.ID] = n
		totalCols += len(n.Entity.Columns)
	}
	relEdgeCount := 0
	for _, e := range payload.Edges {
		if e.Data.Origin != "annotation" {
			relEdgeCount++
		}
	}

	var body strings.Builder
	body.Grow(32768)

	// 封面主标题与元信息表
	title := strings.TrimSpace(rec.Name)
	if title == "" {
		title = "数据库 ER 架构与数据字典设计说明书"
	}
	writeDocxParagraph(&body, title, "Title", true)
	if strings.TrimSpace(rec.Description) != "" {
		writeDocxParagraph(&body, strings.TrimSpace(rec.Description), "Normal", false)
	}
	metaRows := [][]string{
		{"数据库 / 模式", strings.Trim(strings.Join([]string{rec.Database, rec.Schema}, " / "), " /"), "目标方言", rec.Driver},
		{"表实体总数", fmt.Sprintf("%d 张（共 %d 字段）", len(nodes), totalCols), "表间关系 / 场景", fmt.Sprintf("%d 条关联 · %d 个业务场景", relEdgeCount, len(scenarios))},
		{"生成工具", "DBStudio ER 2.0", "导出时间", time.Now().Format("2006-01-02 15:04:05")},
	}
	writeDocxTable(&body, []string{"项目", "值", "项目", "值"}, metaRows, []int{2400, 5179, 2400, 5179})

	// 1. 表目录总览
	writeDocxParagraph(&body, "1. 数据表目录总览", "Heading1", false)
	dirRows := make([][]string, 0, len(nodes))
	for i, n := range nodes {
		ent := n.Entity
		dirRows = append(dirRows, []string{
			strconv.Itoa(i + 1),
			groupByNode[n.ID],
			displayTableName(ent),
			strconv.Itoa(len(ent.Columns)),
			formatTableSourceLabel(ent),
			strings.TrimSpace(ent.Comment),
		})
	}
	writeDocxTable(&body,
		[]string{"序号", "业务域分组", "表名", "列数", "来源类型", "表中文注释"},
		dirRows,
		[]int{760, 2600, 3100, 820, 2200, 5678},
	)

	// 2. 分业务域表结构明细
	writeDocxParagraph(&body, "2. 分业务域数据表结构明细", "Heading1", false)
	lastGroup := "__init__"
	for idx, n := range nodes {
		ent := n.Entity
		grp := groupByNode[n.ID]
		if grp == "" {
			grp = "未分组 / 公共对象"
		}
		if grp != lastGroup {
			lastGroup = grp
			writeDocxParagraph(&body, "业务域："+grp, "Heading2", false)
		}
		tblHeading := fmt.Sprintf("2.%d %s", idx+1, displayTableName(ent))
		if strings.TrimSpace(ent.Comment) != "" {
			tblHeading += " — " + strings.TrimSpace(ent.Comment)
		}
		writeDocxParagraph(&body, tblHeading, "Heading3", false)

		colRows := make([][]string, 0, len(ent.Columns))
		for cIdx, c := range ent.Columns {
			flags := make([]string, 0, 4)
			if c.IsPrimaryKey {
				flags = append(flags, "PK")
			}
			if c.IsForeignKey {
				flags = append(flags, "FK")
			}
			if !c.Nullable {
				flags = append(flags, "NOT NULL")
			}
			if c.Unique && !c.IsPrimaryKey {
				flags = append(flags, "UNIQUE")
			}
			if c.AutoIncrement {
				flags = append(flags, "AUTO")
			}
			defStr := c.DefaultExpr
			if c.GeneratedExpr != "" {
				defStr = "AS (" + c.GeneratedExpr + ")"
			}
			colRows = append(colRows, []string{
				strconv.Itoa(cIdx + 1),
				c.Name,
				c.DataType,
				strings.Join(flags, ", "),
				defStr,
				formatSemanticTagsCN(c.SemanticTags),
				strings.TrimSpace(c.Comment),
			})
		}
		writeDocxTable(&body,
			[]string{"#", "字段名", "数据类型", "约束", "默认值/生成式", "安全语义", "字段中文注释"},
			colRows,
			[]int{600, 2300, 2100, 1750, 1850, 1550, 5008},
		)

		// 若该表有索引/CHECK/物理外键，紧跟紧凑约束子表
		var cRows [][]string
		for _, ix := range ent.Indexes {
			kind := "INDEX"
			if ix.Unique {
				kind = "UNIQUE"
			}
			if strings.TrimSpace(ix.Where) != "" {
				kind = "PARTIAL " + kind
			}
			desc := strings.Join(ix.Columns, ", ")
			if ix.OpClass != "" {
				desc += " [" + ix.OpClass + "]"
			}
			if strings.TrimSpace(ix.Where) != "" {
				desc += " WHERE " + strings.TrimSpace(ix.Where)
			}
			cRows = append(cRows, []string{kind, ix.Name, desc})
		}
		for _, ck := range ent.Checks {
			cRows = append(cRows, []string{"CHECK", ck.Name, strings.TrimSpace(ck.Expression)})
		}
		for _, fk := range ent.ForeignKeys {
			ref := fk.RefTable
			if fk.RefSchema != "" {
				ref = fk.RefSchema + "." + fk.RefTable
			}
			cRows = append(cRows, []string{
				"FOREIGN KEY",
				fk.Name,
				fmt.Sprintf("(%s) → %s(%s)", strings.Join(fk.Columns, ", "), ref, strings.Join(fk.RefColumns, ", ")),
			})
		}
		if len(cRows) > 0 {
			writeDocxParagraph(&body, "索引与约束清单：", "Normal", true)
			writeDocxTable(&body, []string{"类型", "名称", "定义 / 表达式"}, cRows, []int{1900, 3500, 9758})
		}
	}

	// 3. 表间关系与关联矩阵
	if relEdgeCount > 0 {
		writeDocxParagraph(&body, "3. 表间关系与关联矩阵", "Heading1", false)
		relRows := make([][]string, 0, relEdgeCount)
		for _, e := range payload.Edges {
			if e.Data.Origin == "annotation" {
				continue
			}
			srcName := e.Source
			if sn, ok := nodeByID[e.Source]; ok {
				srcName = displayTableName(sn.Entity)
			}
			tgtName := e.Target
			if tn, ok := nodeByID[e.Target]; ok {
				tgtName = displayTableName(tn.Entity)
			}
			kind := "物理外键"
			if e.Data.Origin != "fk" {
				if e.Data.RelationKind == "planned_fk" {
					kind = "规划外键"
				} else {
					kind = "业务弱关联"
				}
			}
			pairs := EdgeColumnPairs(e.Data)
			pList := make([]string, 0, len(pairs))
			for _, p := range pairs {
				pList = append(pList, p.SourceColumn+" → "+p.TargetColumn)
			}
			card := e.Data.Cardinality
			if card == "" {
				card = "N:1"
			}
			relRows = append(relRows, []string{srcName, tgtName, kind, card, strings.Join(pList, "; "), strings.TrimSpace(e.Data.Note)})
		}
		writeDocxTable(&body,
			[]string{"源表", "目标表", "关系类型", "基数", "字段映射", "业务说明"},
			relRows,
			[]int{2600, 2600, 1500, 900, 3600, 3958},
		)
	}

	// 4. 业务枚举字典
	var enumCards []SavedERAnnotation
	for _, a := range payload.Annotations {
		if a.Type == "enumCard" && len(a.Data.EnumItems) > 0 {
			enumCards = append(enumCards, a)
		}
	}
	if len(enumCards) > 0 {
		writeDocxParagraph(&body, "4. 业务枚举字典", "Heading1", false)
		eRows := make([][]string, 0, len(enumCards)*4)
		for _, a := range enumCards {
			for _, it := range a.Data.EnumItems {
				eRows = append(eRows, []string{strings.TrimSpace(a.Data.Title), a.Data.TargetColumn, it.Code, it.Label, strings.TrimSpace(it.Note)})
			}
		}
		writeDocxTable(&body,
			[]string{"枚举名称", "锚定字段", "码值", "业务含义", "说明"},
			eRows,
			[]int{2900, 2200, 2100, 3400, 4558},
		)
	}

	// 5. ER 2.0 一等业务场景用例与联动示例数据
	if len(scenarios) > 0 {
		writeDocxParagraph(&body, "5. 业务场景用例与联动示例数据", "Heading1", false)
		for sIdx, sc := range scenarios {
			writeDocxParagraph(&body, fmt.Sprintf("5.%d %s", sIdx+1, sc.Title), "Heading2", false)
			if len(sc.Tags) > 0 {
				writeDocxParagraph(&body, "标签："+strings.Join(sc.Tags, " · "), "Normal", false)
			}
			if len(sc.Bindings) > 0 {
				bRows := make([][]string, 0, len(sc.Bindings))
				for _, b := range sc.Bindings {
					bRows = append(bRows, []string{b.Target, b.Role, strings.Join(b.Columns, ", ")})
				}
				writeDocxTable(&body, []string{"关联表", "业务角色", "聚焦列"}, bRows, []int{3500, 3600, 8058})
			}
			if strings.TrimSpace(sc.Markdown) != "" {
				writeDocxParagraph(&body, strings.TrimSpace(sc.Markdown), "Normal", false)
			}
			for _, ds := range sc.SampleDatasets {
				if len(ds.Rows) == 0 {
					continue
				}
				caption := ds.Table
				if strings.TrimSpace(ds.Caption) != "" {
					caption += " — " + strings.TrimSpace(ds.Caption)
				}
				writeDocxParagraph(&body, "示例数据："+caption, "Normal", true)
				cols := collectSampleDatasetColumns(ds)
				if len(cols) == 0 {
					continue
				}
				dRows := make([][]string, 0, len(ds.Rows))
				for _, r := range ds.Rows {
					line := make([]string, len(cols))
					for i, k := range cols {
						line[i] = formatSampleCellValue(r[k])
					}
					dRows = append(dRows, line)
				}
				colW := 15158 / len(cols)
				widths := make([]int, len(cols))
				for i := range widths {
					widths[i] = colW
				}
				writeDocxTable(&body, cols, dRows, widths)
			}
		}
	}

	return packageDocxBody(body.String())
}

// packageDocxBody 将构建好的 OOXML <w:body> 内容打包为标准 A4 横向 .docx 字节流
func packageDocxBody(bodyXML string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	if err := writeZipEntry(zw, "[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
  <Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>
</Types>`); err != nil {
		return nil, err
	}

	if err := writeZipEntry(zw, "_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`); err != nil {
		return nil, err
	}

	if err := writeZipEntry(zw, "word/_rels/document.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`); err != nil {
		return nil, err
	}

	if err := writeZipEntry(zw, "word/styles.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:docDefaults>
    <w:rPrDefault>
      <w:rPr>
        <w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:eastAsia="微软雅黑" w:cs="Calibri"/>
        <w:sz w:val="19"/><w:szCs w:val="19"/>
        <w:color w:val="1E293B"/>
      </w:rPr>
    </w:rPrDefault>
  </w:docDefaults>
  <w:style w:type="paragraph" w:default="1" w:styleId="Normal">
    <w:name w:val="Normal"/>
    <w:pPr><w:spacing w:after="100" w:line="260" w:lineRule="auto"/></w:pPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Title">
    <w:name w:val="Title"/>
    <w:pPr><w:spacing w:before="120" w:after="180"/></w:pPr>
    <w:rPr><w:b/><w:sz w:val="36"/><w:color w:val="0F172A"/></w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Heading1">
    <w:name w:val="heading 1"/>
    <w:pPr><w:keepNext/><w:spacing w:before="240" w:after="120"/></w:pPr>
    <w:rPr><w:b/><w:sz w:val="28"/><w:color w:val="1E3A5F"/></w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Heading2">
    <w:name w:val="heading 2"/>
    <w:pPr><w:keepNext/><w:spacing w:before="180" w:after="90"/></w:pPr>
    <w:rPr><w:b/><w:sz w:val="24"/><w:color w:val="0369A1"/></w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Heading3">
    <w:name w:val="heading 3"/>
    <w:pPr><w:keepNext/><w:spacing w:before="140" w:after="70"/></w:pPr>
    <w:rPr><w:b/><w:sz w:val="21"/><w:color w:val="1E293B"/></w:rPr>
  </w:style>
</w:styles>`); err != nil {
		return nil, err
	}

	// A4 横向排版（16838 x 11906 twips，左右边距 840 twips，可用宽度 15158 twips）
	docXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>` + bodyXML + `
    <w:sectPr>
      <w:pgSz w:w="16838" w:h="11906" w:orient="landscape"/>
      <w:pgMar w:top="840" w:right="840" w:bottom="840" w:left="840" w:header="450" w:footer="450" w:gutter="0"/>
    </w:sectPr>
  </w:body>
</w:document>`
	if err := writeZipEntry(zw, "word/document.xml", docXML); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeZipEntry(zw *zip.Writer, name, content string) error {
	fw, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = fw.Write([]byte(content))
	return err
}

func writeDocxTextRuns(b *strings.Builder, text string, bold bool, colorHex string, fontSizeHalfPt int) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		b.WriteString("<w:r>")
		if bold || colorHex != "" || fontSizeHalfPt > 0 {
			b.WriteString("<w:rPr>")
			if bold {
				b.WriteString("<w:b/>")
			}
			if colorHex != "" {
				fmt.Fprintf(b, `<w:color w:val="%s"/>`, colorHex)
			}
			if fontSizeHalfPt > 0 {
				fmt.Fprintf(b, `<w:sz w:val="%d"/><w:szCs w:val="%d"/>`, fontSizeHalfPt, fontSizeHalfPt)
			}
			b.WriteString("</w:rPr>")
		}
		if i > 0 {
			b.WriteString("<w:br/>")
		}
		fmt.Fprintf(b, `<w:t xml:space="preserve">%s</w:t></w:r>`, sanitizeOfficeXMLText(line))
	}
}

func writeDocxParagraph(b *strings.Builder, text, styleID string, bold bool) {
	b.WriteString("\n    <w:p>")
	if styleID != "" {
		fmt.Fprintf(b, `<w:pPr><w:pStyle w:val="%s"/></w:pPr>`, styleID)
	}
	if text != "" {
		writeDocxTextRuns(b, text, bold, "", 0)
	}
	b.WriteString("</w:p>")
}

func writeDocxTable(b *strings.Builder, headers []string, rows [][]string, colWidths []int) {
	if len(headers) == 0 {
		return
	}
	totalW := 0
	for _, w := range colWidths {
		totalW += w
	}
	if totalW <= 0 {
		totalW = 15158
	}
	b.WriteString("\n    <w:tbl>")
	fmt.Fprintf(b, `<w:tblPr><w:tblW w:w="%d" w:type="dxa"/><w:tblLayout w:type="fixed"/><w:tblBorders>
      <w:top w:val="single" w:sz="4" w:space="0" w:color="CBD5E1"/>
      <w:left w:val="single" w:sz="4" w:space="0" w:color="CBD5E1"/>
      <w:bottom w:val="single" w:sz="4" w:space="0" w:color="CBD5E1"/>
      <w:right w:val="single" w:sz="4" w:space="0" w:color="CBD5E1"/>
      <w:insideH w:val="single" w:sz="4" w:space="0" w:color="E2E8F0"/>
      <w:insideV w:val="single" w:sz="4" w:space="0" w:color="E2E8F0"/>
    </w:tblBorders><w:tblCellMar>
      <w:top w:w="60" w:type="dxa"/><w:left w:w="100" w:type="dxa"/>
      <w:bottom w:w="60" w:type="dxa"/><w:right w:w="100" w:type="dxa"/>
    </w:tblCellMar></w:tblPr>`, totalW)

	b.WriteString("<w:tblGrid>")
	for i := range headers {
		w := 1800
		if i < len(colWidths) && colWidths[i] > 0 {
			w = colWidths[i]
		}
		fmt.Fprintf(b, `<w:gridCol w:w="%d"/>`, w)
	}
	b.WriteString("</w:tblGrid>")

	// 表头行（跨页自动重复表头 + 深蓝底白字加粗）
	b.WriteString("<w:tr><w:trPr><w:tblHeader/><w:cantSplit/></w:trPr>")
	for i, h := range headers {
		w := 1800
		if i < len(colWidths) && colWidths[i] > 0 {
			w = colWidths[i]
		}
		fmt.Fprintf(b, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/><w:shd w:val="clear" w:color="auto" w:fill="1E3A5F"/></w:tcPr><w:p><w:pPr><w:spacing w:before="20" w:after="20"/></w:pPr>`, w)
		writeDocxTextRuns(b, h, true, "FFFFFF", 18)
		b.WriteString("</w:p></w:tc>")
	}
	b.WriteString("</w:tr>")

	if len(rows) == 0 {
		// OOXML 铁律：表格至少有一行数据或占位提示，且每个 <w:tc> 必含 <w:p/>
		b.WriteString("<w:tr><w:trPr><w:cantSplit/></w:trPr>")
		for i := range headers {
			w := 1800
			if i < len(colWidths) && colWidths[i] > 0 {
				w = colWidths[i]
			}
			fmt.Fprintf(b, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/></w:tcPr><w:p>`, w)
			if i == 0 {
				writeDocxTextRuns(b, "（无）", false, "94A3B8", 17)
			}
			b.WriteString("</w:p></w:tc>")
		}
		b.WriteString("</w:tr>")
	} else {
		for rIdx, row := range rows {
			fillAttr := ""
			if rIdx%2 == 1 {
				fillAttr = `<w:shd w:val="clear" w:color="auto" w:fill="F8FAFC"/>`
			}
			b.WriteString("<w:tr><w:trPr><w:cantSplit/></w:trPr>")
			for cIdx := range headers {
				w := 1800
				if cIdx < len(colWidths) && colWidths[cIdx] > 0 {
					w = colWidths[cIdx]
				}
				val := ""
				if cIdx < len(row) {
					val = row[cIdx]
				}
				fmt.Fprintf(b, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/>%s</w:tcPr><w:p><w:pPr><w:spacing w:before="20" w:after="20"/></w:pPr>`, w, fillAttr)
				if val != "" {
					writeDocxTextRuns(b, val, false, "1E293B", 17)
				}
				b.WriteString("</w:p></w:tc>")
			}
			b.WriteString("</w:tr>")
		}
	}
	b.WriteString("</w:tbl>")
	// 表格后补一空行间距防紧贴下节标题
	b.WriteString("\n    <w:p><w:pPr><w:spacing w:after=\"80\"/></w:pPr></w:p>")
}

func collectSampleDatasetColumns(ds storage.ERScenarioSampleDataset) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 8)
	for _, hc := range ds.HighlightColumns {
		low := strings.ToLower(hc)
		if hc != "" && !seen[low] {
			seen[low] = true
			out = append(out, hc)
		}
	}
	if len(ds.Rows) > 0 {
		keys := make([]string, 0, len(ds.Rows[0]))
		for k := range ds.Rows[0] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			low := strings.ToLower(k)
			if !seen[low] {
				seen[low] = true
				out = append(out, k)
			}
		}
	}
	return out
}

func formatSampleCellValue(v any) string {
	if v == nil {
		return "NULL"
	}
	s := fmt.Sprint(v)
	if !utf8.ValidString(s) {
		return strings.ToValidUTF8(s, "?")
	}
	return s
}
