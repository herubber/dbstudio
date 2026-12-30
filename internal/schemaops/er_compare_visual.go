package schemaops

import (
	"encoding/base64"
	"fmt"
	"html"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
)

// ExportERCompareOptions 双 ER 图 / 跨版本对比视觉产物导出参数
type ExportERCompareOptions struct {
	Format            string // svg | png | docx | markdown
	Theme             string // dark(默认) | light
	OnlyDiffs         bool   // 可选：视觉图中仅展示有差异的表（隐藏 identical 表，大图更聚焦）
	OutputPath        string
	AllowLocalOutput  bool
	OmitInlineContent bool
	MaxPixelWidth     int
}

// ExportERCompareDiff 将双 ER 图或跨版本对比结果导出为视觉 Diff 图（SVG/PNG）、Markdown 或 Word 变更评审单（DOCX）
func ExportERCompareDiff(cmp ERDiagramCompareResult, opts ExportERCompareOptions) (ERExportResult, error) {
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "svg"
	}
	if strings.TrimSpace(opts.OutputPath) != "" && !opts.AllowLocalOutput {
		return ERExportResult{}, core.NewError(core.CodeForbidden, "当前上下文禁止将导出产物写入服务端本地路径 output_path", nil)
	}

	leftPart := sanitizeFilenamePart(cmp.Left.Diagram.Name)
	rightPart := sanitizeFilenamePart(cmp.Right.Diagram.Name)
	if leftPart == "" {
		leftPart = "left"
	}
	if rightPart == "" {
		rightPart = "right"
	}
	baseName := fmt.Sprintf("er_diff_%s_vs_%s", leftPart, rightPart)
	if runes := []rune(baseName); len(runes) > 64 {
		baseName = string(runes[:64])
	}

	writeOptional := func(targetPath string, data []byte) (string, error) {
		p := strings.TrimSpace(targetPath)
		if p == "" {
			return "", nil
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return "", core.NewError(core.CodeInternal, "创建导出目录失败: "+err.Error(), err)
		}
		if err := os.WriteFile(abs, data, 0o644); err != nil {
			return "", core.NewError(core.CodeInternal, "写入导出文件失败: "+err.Error(), err)
		}
		return abs, nil
	}

	finalize := func(res ERExportResult, raw []byte) ERExportResult {
		res.SizeBytes = len(raw)
		res.SHA256 = computeBytesSHA256(raw)
		if opts.OmitInlineContent && res.SavedPath != "" {
			res.Content = ""
			res.BinaryBase64 = ""
			res.ContentOmitted = true
		}
		return res
	}

	title := fmt.Sprintf("%s vs %s 差异对比", cmp.Left.Diagram.Name, cmp.Right.Diagram.Name)

	switch format {
	case "svg":
		svg := RenderERCompareDiffSVG(cmp, opts.Theme, opts.OnlyDiffs)
		raw := []byte(svg)
		saved, err := writeOptional(opts.OutputPath, raw)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalize(ERExportResult{
			Name:      title,
			Format:    "svg",
			MimeType:  "image/svg+xml",
			Dialect:   cmp.Dialect,
			Filename:  baseName + ".svg",
			Content:   svg,
			SavedPath: saved,
		}, raw), nil

	case "png":
		svg := RenderERCompareDiffSVG(cmp, opts.Theme, opts.OnlyDiffs)
		pngBytes, _, rErr := tryRasterizeSVGToPNG(svg, opts.MaxPixelWidth)
		if rErr == nil && len(pngBytes) > 8 {
			saved, wErr := writeOptional(opts.OutputPath, pngBytes)
			if wErr != nil {
				return ERExportResult{}, wErr
			}
			return finalize(ERExportResult{
				Name:        title,
				Format:      "png",
				MimeType:    "image/png",
				Dialect:     cmp.Dialect,
				Filename:    baseName + ".png",
				ImageBase64: base64.StdEncoding.EncodeToString(pngBytes),
				SavedPath:   saved,
			}, pngBytes), nil
		}
		fallbackOut := strings.TrimSpace(opts.OutputPath)
		if strings.HasSuffix(strings.ToLower(fallbackOut), ".png") {
			fallbackOut = fallbackOut[:len(fallbackOut)-4] + ".svg"
		}
		rawSVG := []byte(svg)
		saved, wErr := writeOptional(fallbackOut, rawSVG)
		if wErr != nil {
			return ERExportResult{}, wErr
		}
		return finalize(ERExportResult{
			Name:      title,
			Format:    "svg",
			MimeType:  "image/svg+xml",
			Dialect:   cmp.Dialect,
			Filename:  baseName + ".svg",
			Content:   svg,
			SavedPath: saved,
			Warnings:  []string{"宿主机未启用 SVG->PNG 栅格化工具，已优雅降级为矢量 Diff SVG。" + pngRasterizerInstallHint()},
		}, rawSVG), nil

	case "markdown":
		md := RenderERCompareDiffMarkdown(cmp)
		raw := []byte(md)
		saved, err := writeOptional(opts.OutputPath, raw)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalize(ERExportResult{
			Name:      title,
			Format:    "markdown",
			MimeType:  "text/markdown",
			Dialect:   cmp.Dialect,
			Filename:  baseName + ".md",
			Content:   md,
			SavedPath: saved,
		}, raw), nil

	case "docx":
		raw, err := RenderERCompareDiffDOCX(cmp)
		if err != nil {
			return ERExportResult{}, err
		}
		saved, err := writeOptional(opts.OutputPath, raw)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalize(ERExportResult{
			Name:         title,
			Format:       "docx",
			MimeType:     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			Dialect:      cmp.Dialect,
			Filename:     baseName + "_review.docx",
			BinaryBase64: base64.StdEncoding.EncodeToString(raw),
			SavedPath:    saved,
		}, raw), nil

	default:
		return ERExportResult{}, core.NewError(core.CodeBadRequest, "不支持的对比导出格式: "+format+"（支持 svg / png / docx / markdown）", nil)
	}
}

// RenderERCompareDiffSVG 将双图/跨版本差异渲染为高对比度视觉评审图（绿增 / 黄改 / 红删 / 灰未变，列级变更逐行标色）
func RenderERCompareDiffSVG(cmp ERDiagramCompareResult, theme string, onlyDiffs bool) string {
	isLight := strings.EqualFold(strings.TrimSpace(theme), "light")
	bg := "#0d1117"
	cardBg := "#161b22"
	bannerBg := "#111827"
	textMain := "#e6edf3"
	textSub := "#94a3b8"
	borderMuted := "#30363d"
	if isLight {
		bg = "#f8fafc"
		cardBg = "#ffffff"
		bannerBg = "#f1f5f9"
		textMain = "#0f172a"
		textSub = "#475569"
		borderMuted = "#cbd5e1"
	}

	// 汇总待渲染卡片，优先排序：right_only(新增) -> different(修改) -> left_only(删除) -> identical(未变)
	type diffCard struct {
		td      ERDiagramTableDiff
		comment string
		lines   []struct {
			prefix string
			text   string
			color  string
		}
		w, h float64
		x, y float64
	}
	rightNodeByID := make(map[string]SavedERNode, len(cmp.Right.Payload.Nodes))
	for _, n := range cmp.Right.Payload.Nodes {
		rightNodeByID[n.ID] = n
	}
	leftNodeByID := make(map[string]SavedERNode, len(cmp.Left.Payload.Nodes))
	for _, n := range cmp.Left.Payload.Nodes {
		leftNodeByID[n.ID] = n
	}

	statusOrder := map[string]int{"right_only": 0, "different": 1, "left_only": 2, "identical": 3}
	var cards []diffCard
	for _, td := range cmp.TableDiffs {
		if onlyDiffs && td.Status == "identical" {
			continue
		}
		c := diffCard{td: td, w: 336}
		if rn, ok := rightNodeByID[td.RightNodeID]; ok {
			c.comment = strings.TrimSpace(rn.Entity.Comment)
		} else if ln, ok := leftNodeByID[td.LeftNodeID]; ok {
			c.comment = strings.TrimSpace(ln.Entity.Comment)
		}

		addLine := func(prefix, text, color string) {
			c.lines = append(c.lines, struct {
				prefix string
				text   string
				color  string
			}{prefix: prefix, text: text, color: color})
		}

		switch td.Status {
		case "right_only":
			if rn, ok := rightNodeByID[td.RightNodeID]; ok {
				maxShow := min(len(rn.Entity.Columns), 8)
				for _, col := range rn.Entity.Columns[:maxShow] {
					addLine("+", fmt.Sprintf("%s  %s", col.Name, formatCompactDataTypeGo(col.DataType)), "#10b981")
				}
				if len(rn.Entity.Columns) > maxShow {
					addLine("…", fmt.Sprintf("另有 %d 个新增字段", len(rn.Entity.Columns)-maxShow), "#10b981")
				}
			}
		case "left_only":
			if ln, ok := leftNodeByID[td.LeftNodeID]; ok {
				maxShow := min(len(ln.Entity.Columns), 6)
				for _, col := range ln.Entity.Columns[:maxShow] {
					addLine("-", fmt.Sprintf("%s  %s", col.Name, formatCompactDataTypeGo(col.DataType)), "#ef4444")
				}
				if len(ln.Entity.Columns) > maxShow {
					addLine("…", fmt.Sprintf("另有 %d 个已移除字段", len(ln.Entity.Columns)-maxShow), "#ef4444")
				}
			}
		case "different":
			for _, cd := range td.ColumnDiffs {
				switch cd.Status {
				case "added_right":
					addLine("+", fmt.Sprintf("%s (%s)", cd.Column, cd.RightType), "#10b981")
				case "only_left":
					addLine("-", fmt.Sprintf("%s (%s)", cd.Column, cd.LeftType), "#ef4444")
				default:
					detail := strings.Join(cd.Differences, "; ")
					if detail == "" {
						detail = fmt.Sprintf("%s → %s", cd.LeftType, cd.RightType)
					}
					addLine("~", fmt.Sprintf("%s: %s", cd.Column, detail), "#f59e0b")
				}
			}
			for _, ix := range td.IndexDiffs {
				addLine("IDX", ix, "#38bdf8")
			}
			for _, ck := range td.CheckDiffs {
				addLine("CHK", ck, "#a78bfa")
			}
			for _, fk := range td.FKDiffs {
				addLine("FK", fk, "#fb923c")
			}
			if len(c.lines) > 12 {
				extra := len(c.lines) - 11
				c.lines = c.lines[:11]
				addLine("…", fmt.Sprintf("其余 %d 项结构变更见 Word/Markdown 报告", extra), textSub)
			}
		default: // identical
			addLine("=", "结构、索引、外键与语义徽标完全一致", textSub)
		}

		hdrH := 38.0
		if c.comment != "" {
			hdrH += 18.0
		}
		c.h = math.Max(78.0, hdrH+float64(max(1, len(c.lines)))*20.0+14.0)
		cards = append(cards, c)
	}

	// 按差异状态分组稳定排序
	for i := 0; i < len(cards); i++ {
		for j := i + 1; j < len(cards); j++ {
			oi, oj := statusOrder[cards[i].td.Status], statusOrder[cards[j].td.Status]
			if oj < oi || (oj == oi && cards[j].td.TableName < cards[i].td.TableName) {
				cards[i], cards[j] = cards[j], cards[i]
			}
		}
	}

	const (
		padX    = 36.0
		bannerH = 82.0
		gapX    = 24.0
		gapY    = 22.0
		cardW   = 336.0
	)
	cols := 3
	if len(cards) <= 2 {
		cols = max(1, len(cards))
	} else if len(cards) >= 13 {
		cols = 4
	}
	colY := make([]float64, cols)
	for i := range colY {
		colY[i] = bannerH + 28.0
	}
	for i := range cards {
		best := 0
		for c := 1; c < cols; c++ {
			if colY[c] < colY[best] {
				best = c
			}
		}
		cards[i].x = padX + float64(best)*(cardW+gapX)
		cards[i].y = colY[best]
		colY[best] += cards[i].h + gapY
	}
	maxBottom := bannerH + 140.0
	for _, y := range colY {
		if y > maxBottom {
			maxBottom = y
		}
	}

	svgW := math.Max(780.0, padX*2+float64(cols)*cardW+float64(max(0, cols-1))*gapX)
	svgH := math.Ceil(maxBottom + 36.0)
	esc := html.EscapeString

	var lines []string
	lines = append(lines,
		fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f">`, svgW, svgH, svgW, svgH),
		fmt.Sprintf(`<rect width="100%%" height="100%%" fill="%s"/>`, bg),
		// 顶部对比总览横幅
		fmt.Sprintf(`<rect x="%.0f" y="18" width="%.0f" height="62" rx="10" fill="%s" stroke="%s" stroke-width="1"/>`, padX, svgW-padX*2, bannerBg, borderMuted),
		fmt.Sprintf(`<text x="%.0f" y="42" fill="%s" font-size="14" font-weight="700" font-family="%s">%s</text>`, padX+16, textMain, svgFontSans,
			esc(ClipDisplayText(fmt.Sprintf("ER 结构差异评审图：%s  →  %s", cmp.Left.Diagram.Name, cmp.Right.Diagram.Name), int((svgW-padX*2-32)/8.5)))),
		fmt.Sprintf(`<text x="%.0f" y="65" fill="%s" font-size="11.5" font-family="%s">总表数 %d  |  +新增 %d  |  ~修改 %d  |  -删除 %d  |  =一致 %d  |  场景差异 %d</text>`,
			padX+16, textSub, svgFontSans,
			cmp.Summary.TotalUniqueTables, cmp.Summary.RightOnlyTables, cmp.Summary.DifferentTables,
			cmp.Summary.LeftOnlyTables, cmp.Summary.IdenticalTables, cmp.Summary.ScenarioDiffCount),
	)

	if len(cards) == 0 {
		lines = append(lines,
			fmt.Sprintf(`<text x="%.0f" y="%.0f" text-anchor="middle" fill="#10b981" font-size="15" font-weight="600" font-family="%s">✓ 两张 ER 图表结构 100%% 一致，无任何差异项</text>`, svgW/2, bannerH+74, svgFontSans),
		)
	}

	for _, c := range cards {
		stroke := borderMuted
		hdrBg := "#1e293b"
		badgeText := "= 一致"
		badgeColor := "#64748b"
		dash := ""
		if isLight {
			hdrBg = "#f1f5f9"
		}
		switch c.td.Status {
		case "right_only":
			stroke = "#10b981"
			badgeText = "+ 新增"
			badgeColor = "#10b981"
			if isLight {
				hdrBg = "#ecfdf5"
			} else {
				hdrBg = "#064e3b"
			}
		case "different":
			stroke = "#f59e0b"
			badgeText = "~ 变更"
			badgeColor = "#f59e0b"
			if isLight {
				hdrBg = "#fffbeb"
			} else {
				hdrBg = "#451a03"
			}
		case "left_only":
			stroke = "#ef4444"
			dash = ` stroke-dasharray="6 3"`
			badgeText = "- 移除"
			badgeColor = "#ef4444"
			if isLight {
				hdrBg = "#fef2f2"
			} else {
				hdrBg = "#450a0a"
			}
		}

		lines = append(lines,
			fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, c.x, c.y),
			fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="9" fill="%s" stroke="%s" stroke-width="1.6"%s/>`, c.w, c.h, cardBg, stroke, dash),
			fmt.Sprintf(`  <rect width="%.0f" height="32" rx="9" fill="%s"/>`, c.w, hdrBg),
			fmt.Sprintf(`  <text x="12" y="21" fill="%s" font-size="12" font-weight="700" font-family="%s">%s</text>`, textMain, svgFontMono, esc(ClipDisplayText(c.td.TableName, 30))),
			fmt.Sprintf(`  <rect x="%.0f" y="7" width="54" height="18" rx="9" fill="%s" fill-opacity="0.22" stroke="%s" stroke-width="1"/>`, c.w-64, badgeColor, badgeColor),
			fmt.Sprintf(`  <text x="%.0f" y="19.5" text-anchor="middle" fill="%s" font-size="10" font-weight="700" font-family="%s">%s</text>`, c.w-37, badgeColor, svgFontSans, esc(badgeText)),
		)
		curY := 38.0
		if c.comment != "" {
			lines = append(lines, fmt.Sprintf(`  <text x="12" y="%.0f" fill="%s" font-size="10" font-family="%s">%s</text>`, curY+11, textSub, svgFontSans, esc(ClipDisplayText(c.comment, 44))))
			curY += 18.0
		}
		for _, ln := range c.lines {
			lines = append(lines,
				fmt.Sprintf(`  <text x="12" y="%.0f" fill="%s" font-size="10.5" font-weight="700" font-family="%s">%s</text>`, curY+13, ln.color, svgFontMono, esc(ln.prefix)),
				fmt.Sprintf(`  <text x="36" y="%.0f" fill="%s" font-size="10.5" font-family="%s">%s</text>`, curY+13, textMain, svgFontSans, esc(ClipDisplayText(ln.text, 40))),
			)
			curY += 20.0
		}
		lines = append(lines, `</g>`)
	}

	lines = append(lines, `</svg>`)
	return strings.Join(lines, "\n")
}

// RenderERCompareDiffMarkdown 生成结构化 ER 变更评审 Markdown 报告
func RenderERCompareDiffMarkdown(cmp ERDiagramCompareResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# ER 结构与场景变更评审单：%s → %s\n\n", cmp.Left.Diagram.Name, cmp.Right.Diagram.Name)
	fmt.Fprintf(&b, "- **基准版本（左）**：%s (`%s`)\n", cmp.Left.Diagram.Name, cmp.Left.Diagram.ID)
	fmt.Fprintf(&b, "- **目标版本（右）**：%s (`%s`)\n", cmp.Right.Diagram.Name, cmp.Right.Diagram.ID)
	fmt.Fprintf(&b, "- **目标方言**：`%s`\n", cmp.Dialect)
	fmt.Fprintf(&b, "- **统计总览**：总表数 %d | 新增 %d | 修改 %d | 移除 %d | 一致 %d | 场景差异 %d\n\n",
		cmp.Summary.TotalUniqueTables, cmp.Summary.RightOnlyTables, cmp.Summary.DifferentTables,
		cmp.Summary.LeftOnlyTables, cmp.Summary.IdenticalTables, cmp.Summary.ScenarioDiffCount)

	b.WriteString("## 1. 表级差异清单\n\n")
	b.WriteString("| 表名 | 状态 | 变更摘要 |\n|---|---|---|\n")
	for _, td := range cmp.TableDiffs {
		if td.Status == "identical" {
			continue
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", td.TableName, translateCompareStatusCN(td.Status), escapeMarkdownCell(td.Summary))
	}
	b.WriteByte('\n')

	b.WriteString("## 2. 字段、索引与外键变更明细\n\n")
	for _, td := range cmp.TableDiffs {
		if td.Status == "identical" {
			continue
		}
		fmt.Fprintf(&b, "### `%s`（%s）\n\n", td.TableName, translateCompareStatusCN(td.Status))
		if len(td.ColumnDiffs) > 0 {
			b.WriteString("| 列名 | 变更 | 左类型 | 右类型 | 差异详情 |\n|---|---|---|---|---|\n")
			for _, cd := range td.ColumnDiffs {
				fmt.Fprintf(&b, "| `%s` | %s | `%s` | `%s` | %s |\n",
					cd.Column, cd.Status, cd.LeftType, cd.RightType, escapeMarkdownCell(strings.Join(cd.Differences, "; ")))
			}
			b.WriteByte('\n')
		}
		for _, ix := range td.IndexDiffs {
			fmt.Fprintf(&b, "- **索引**：%s\n", ix)
		}
		for _, ck := range td.CheckDiffs {
			fmt.Fprintf(&b, "- **CHECK**：%s\n", ck)
		}
		for _, fk := range td.FKDiffs {
			fmt.Fprintf(&b, "- **外键**：%s\n", fk)
		}
		if len(td.AlignToRightSQL) > 0 {
			b.WriteString("\n```sql\n" + strings.Join(td.AlignToRightSQL, ";\n") + ";\n```\n\n")
		}
	}

	if len(cmp.ScenarioDiffs) > 0 {
		b.WriteString("## 3. 业务场景用例变更\n\n")
		for _, sd := range cmp.ScenarioDiffs {
			if sd.Status == "identical" {
				continue
			}
			fmt.Fprintf(&b, "- **%s**（%s）：%s\n", sd.Title, translateCompareStatusCN(sd.Status), strings.Join(sd.Differences, "；"))
		}
	}
	return b.String()
}

// RenderERCompareDiffDOCX 生成政企交付级 Word (.docx) ER 结构变更评审单
func RenderERCompareDiffDOCX(cmp ERDiagramCompareResult) ([]byte, error) {
	var body strings.Builder
	body.Grow(16384)

	writeDocxParagraph(&body, fmt.Sprintf("ER 结构变更评审单：%s → %s", cmp.Left.Diagram.Name, cmp.Right.Diagram.Name), "Title", true)
	metaRows := [][]string{
		{"基准版本（左）", cmp.Left.Diagram.Name, "目标版本（右）", cmp.Right.Diagram.Name},
		{"总表数 / 新增 / 修改", fmt.Sprintf("%d / +%d / ~%d", cmp.Summary.TotalUniqueTables, cmp.Summary.RightOnlyTables, cmp.Summary.DifferentTables), "移除 / 一致 / 场景差异", fmt.Sprintf("-%d / =%d / %d", cmp.Summary.LeftOnlyTables, cmp.Summary.IdenticalTables, cmp.Summary.ScenarioDiffCount)},
		{"目标方言", cmp.Dialect, "生成时间", time.Now().Format("2006-01-02 15:04:05")},
	}
	writeDocxTable(&body, []string{"项", "内容", "项", "内容"}, metaRows, []int{2400, 5179, 2400, 5179})

	writeDocxParagraph(&body, "1. 表级变更总览", "Heading1", false)
	overviewRows := make([][]string, 0)
	for _, td := range cmp.TableDiffs {
		if td.Status == "identical" {
			continue
		}
		overviewRows = append(overviewRows, []string{
			td.TableName,
			translateCompareStatusCN(td.Status),
			td.Summary,
			fmt.Sprintf("%d 列 / %d 索引 / %d 外键", len(td.ColumnDiffs), len(td.IndexDiffs), len(td.FKDiffs)),
		})
	}
	if len(overviewRows) == 0 {
		writeDocxParagraph(&body, "两张 ER 图结构完全一致，无表级差异项。", "Normal", false)
	} else {
		writeDocxTable(&body, []string{"表名", "变更状态", "摘要", "差异计数"}, overviewRows, []int{3400, 1800, 6958, 3000})
	}

	writeDocxParagraph(&body, "2. 差异表结构与对齐 SQL 明细", "Heading1", false)
	for _, td := range cmp.TableDiffs {
		if td.Status == "identical" {
			continue
		}
		writeDocxParagraph(&body, fmt.Sprintf("%s（%s）", td.TableName, translateCompareStatusCN(td.Status)), "Heading2", false)
		if len(td.ColumnDiffs) > 0 {
			cRows := make([][]string, 0, len(td.ColumnDiffs))
			for _, cd := range td.ColumnDiffs {
				cRows = append(cRows, []string{
					cd.Column,
					cd.Status,
					cd.LeftType,
					cd.RightType,
					strings.Join(cd.Differences, "；"),
				})
			}
			writeDocxTable(&body, []string{"列名", "变更", "左类型", "右类型", "差异说明"}, cRows, []int{2600, 1600, 2400, 2400, 6158})
		}
		for _, ix := range td.IndexDiffs {
			writeDocxParagraph(&body, "• 索引变更："+ix, "Normal", false)
		}
		for _, ck := range td.CheckDiffs {
			writeDocxParagraph(&body, "• CHECK 变更："+ck, "Normal", false)
		}
		for _, fk := range td.FKDiffs {
			writeDocxParagraph(&body, "• 外键变更："+fk, "Normal", false)
		}
		if len(td.AlignToRightSQL) > 0 {
			writeDocxParagraph(&body, "参考对齐 DDL（左 → 右）：", "Heading3", false)
			writeDocxParagraph(&body, strings.Join(td.AlignToRightSQL, ";\n")+";", "Normal", false)
		}
	}

	return packageDocxBody(body.String())
}

func translateCompareStatusCN(st string) string {
	switch st {
	case "right_only":
		return "新增（仅右侧）"
	case "left_only":
		return "移除（仅左侧）"
	case "different":
		return "已修改"
	default:
		return "一致"
	}
}
