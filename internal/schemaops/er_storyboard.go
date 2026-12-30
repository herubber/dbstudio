package schemaops

import (
	"bytes"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/gif"
	"image/png"
	"math"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/storage"
)

// StoryboardRenderOptions 故事板连环画渲染控制选项（支持单步全宽聚焦与 GIF 帧进度条）
type StoryboardRenderOptions struct {
	Theme             string // dark(默认) | light
	AudienceMode      string // developer(默认) | business
	StepIndex         int    // 可选 1-based：>0 时仅渲染该单步全宽高清聚焦大图（1080px），否则 2xN 连环画全景
	ShowProgressStrip bool   // 为动态 GIF 帧在底部绘制当前进度条（Step k / N）
	TotalStepCount    int    // 与 StepIndex 配合，展示原始总步数
}

// RenderERScenarioStoryboardSVG 将业务场景用例的 steps[] 与 row_highlights 渲染为适合小白与业务评审方的分步故事板连环画矢量图。
func RenderERScenarioStoryboardSVG(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	sc storage.ERScenario,
	theme string,
	audienceMode string,
) string {
	return RenderERScenarioStoryboardSVGWithOptions(rec, payload, sc, StoryboardRenderOptions{
		Theme:        theme,
		AudienceMode: audienceMode,
	})
}

// RenderERScenarioStoryboardSVGWithOptions 支持单步全宽高清聚焦（step_index=1..N）、反面教材红盾拦截卡（step_kind=blocked）与动态进度条的故事板渲染器
func RenderERScenarioStoryboardSVGWithOptions(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	sc storage.ERScenario,
	opts StoryboardRenderOptions,
) string {
	isLight := strings.EqualFold(strings.TrimSpace(opts.Theme), "light")
	isBusiness := strings.EqualFold(strings.TrimSpace(opts.AudienceMode), "business")

	bg := "#0d1117"
	panelBg := "#161b22"
	panelHdrBg := "#1e293b"
	blockedHdrBg := "#2d161b"
	blockedBoxBg := "#1f1215"
	miniCanvasBg := "#0f172a"
	tableHdrBg := "#1e2530"
	textMain := "#e6edf3"
	textSub := "#94a3b8"
	border := "#30363d"
	if isLight {
		bg = "#f8fafc"
		panelBg = "#ffffff"
		panelHdrBg = "#f1f5f9"
		blockedHdrBg = "#fee2e2"
		blockedBoxBg = "#fef2f2"
		miniCanvasBg = "#f8fafc"
		tableHdrBg = "#e2e8f0"
		textMain = "#0f172a"
		textSub = "#475569"
		border = "#cbd5e1"
	}

	allSteps := normalizeStoryboardSteps(sc)
	totalSteps := len(allSteps)
	if opts.TotalStepCount > totalSteps {
		totalSteps = opts.TotalStepCount
	}

	// 计算每张示例数据集每一行「首次被 added 插入」的步骤下标（0-based）：
	// 在早于该步骤的前置基线步（如 Step 0 初始数据基线）中自动隐藏尚未诞生的未来行，确保时间因果演进 100% 严谨。
	firstAddedStep := make(map[int]map[int]int)
	for sIdx, s := range allSteps {
		for _, rh := range s.RowHighlights {
			if strings.EqualFold(strings.TrimSpace(rh.Kind), "added") {
				if firstAddedStep[rh.DatasetIndex] == nil {
					firstAddedStep[rh.DatasetIndex] = make(map[int]int)
				}
				if prev, exists := firstAddedStep[rh.DatasetIndex][rh.RowIndex]; !exists || sIdx < prev {
					firstAddedStep[rh.DatasetIndex][rh.RowIndex] = sIdx
				}
			}
		}
	}

	// 单步聚焦过滤（1-based）
	singleStepMode := false
	stepOffset := 0
	steps := allSteps
	if opts.StepIndex > 0 {
		idx := opts.StepIndex - 1
		if idx >= len(allSteps) {
			idx = len(allSteps) - 1
		}
		if idx < 0 {
			idx = 0
		}
		steps = []storage.ERScenarioStep{allSteps[idx]}
		stepOffset = idx
		singleStepMode = true
	}

	nodeByID := make(map[string]SavedERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n
	}
	resolveNode := func(ref string) (SavedERNode, bool) {
		if nid, _ := resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, ref); nid != "" {
			if n, ok := nodeByID[nid]; ok {
				return n, true
			}
		}
		return SavedERNode{}, false
	}

	outerPadX := 32.0
	bannerH := 86.0
	gapX := 24.0
	gapY := 24.0
	panelW := 740.0
	maxColsPerDS := 5
	maxRowsPerDS := 5
	maxDSPerStep := 2
	maxTopoPerRow := 3
	if singleStepMode {
		panelW = 1080.0
		maxColsPerDS = 8
		maxRowsPerDS = 8
		maxDSPerStep = 3
		maxTopoPerRow = 4
	}
	cols := 2
	if len(steps) == 1 {
		cols = 1
	}

	type renderedPanel struct {
		x, y, w, h float64
		isBlocked  bool
		svgBody    string
	}
	panels := make([]renderedPanel, 0, len(steps))
	esc := html.EscapeString

	for localIdx, st := range steps {
		realStepNo := stepOffset + localIdx + 1
		isBlocked := strings.EqualFold(strings.TrimSpace(st.StepKind), "blocked")
		var pb strings.Builder
		curY := 0.0

		// 1. 步骤标题区（支持反面教材红色防呆盾牌头 + 普通蓝色序号头）
		noteWrapWidth := max(80, int((panelW-68)/6.8))
		noteLines := WrapDisplayText(strings.TrimSpace(st.Note), noteWrapWidth)
		if len(noteLines) > 2 {
			noteLines = []string{noteLines[0], ClipDisplayText(strings.Join(noteLines[1:], ""), noteWrapWidth)}
		}
		if len(noteLines) == 1 && noteLines[0] == "" {
			noteLines = nil
		}
		hdrH := 44.0 + float64(len(noteLines))*17.0
		hdrFill := panelHdrBg
		badgeFill := "#0ea5e9"
		if isBlocked {
			hdrFill = blockedHdrBg
			badgeFill = "#ef4444"
		}
		fmt.Fprintf(&pb, `  <rect width="%.0f" height="%.0f" rx="10" fill="%s"/>`+"\n", panelW, hdrH, hdrFill)
		fmt.Fprintf(&pb, `  <circle cx="24" cy="22" r="12" fill="%s"/>`+"\n", badgeFill)
		fmt.Fprintf(&pb, `  <text x="24" y="26.5" text-anchor="middle" fill="#ffffff" font-size="12" font-weight="700" font-family="%s">%d</text>`+"\n", svgFontSans, realStepNo)

		titleBudget := max(48, int((panelW-220)/7.6))
		if !isBlocked {
			titleBudget = max(56, int((panelW-70)/7.6))
		}
		fmt.Fprintf(&pb, `  <text x="46" y="26" fill="%s" font-size="13.5" font-weight="700" font-family="%s">%s</text>`+"\n", textMain, svgFontSans, esc(ClipDisplayText(defaultIfEmpty(st.Title, fmt.Sprintf("步骤 %d", realStepNo)), titleBudget)))

		if isBlocked {
			// 右上角纯矢量红色防呆盾牌徽章（零 Emoji 豆腐块）
			pillW := 152.0
			pillX := panelW - pillW - 14.0
			fmt.Fprintf(&pb, `  <rect x="%.1f" y="10" width="%.1f" height="22" rx="11" fill="#ef4444" fill-opacity="0.22" stroke="#ef4444" stroke-width="1.2"/>`+"\n", pillX, pillW)
			fmt.Fprintf(&pb, `  <path d="M%.1f,14.5 L%.1f,16.5 L%.1f,20.8 C%.1f,23.5 %.1f,25.5 %.1f,26.5 C%.1f,25.5 %.1f,23.5 %.1f,20.8 L%.1f,16.5 Z" fill="#ef4444" fill-opacity="0.35" stroke="#ef4444" stroke-width="1.1"/>`+"\n",
				pillX+14, pillX+19, pillX+19, pillX+19, pillX+16.5, pillX+14, pillX+11.5, pillX+9, pillX+9, pillX+9)
			fmt.Fprintf(&pb, `  <text x="%.1f" y="24.5" fill="#ef4444" font-size="10" font-weight="700" font-family="%s">已被数据库物理拦截</text>`+"\n", pillX+25, svgFontSans)
		}

		for ni, nl := range noteLines {
			fmt.Fprintf(&pb, `  <text x="46" y="%.0f" fill="%s" font-size="11" font-family="%s">%s</text>`+"\n", 46.0+float64(ni)*17.0, textSub, svgFontSans, esc(nl))
		}
		curY = hdrH + 12.0

		// 2. 迷你 ER 聚光灯拓扑画布
		focusRefs := st.FocusTables
		if len(focusRefs) == 0 {
			for _, b := range sc.Bindings {
				focusRefs = append(focusRefs, b.Target)
			}
		}
		if len(focusRefs) == 0 {
			for _, ds := range sc.SampleDatasets {
				focusRefs = append(focusRefs, ds.Table)
			}
		}
		seenFocus := make(map[string]bool)
		var uniqueRefs []string
		for _, r := range focusRefs {
			low := strings.ToLower(strings.TrimSpace(r))
			if low != "" && !seenFocus[low] {
				seenFocus[low] = true
				uniqueRefs = append(uniqueRefs, r)
			}
		}
		maxTopoCards := 6
		if singleStepMode {
			maxTopoCards = 8
		}
		if len(uniqueRefs) > maxTopoCards {
			uniqueRefs = uniqueRefs[:maxTopoCards]
		}
		if len(uniqueRefs) > 0 {
			perRow := min(len(uniqueRefs), maxTopoPerRow)
			rowsCnt := (len(uniqueRefs) + perRow - 1) / perRow
			miniBoxW := math.Min(236.0, (panelW-28.0-float64(perRow-1)*24.0)/float64(perRow))
			miniBoxH := 58.0
			topoH := float64(rowsCnt)*miniBoxH + float64(max(0, rowsCnt-1))*16.0 + 24.0
			fmt.Fprintf(&pb, `  <rect x="14" y="%.0f" width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1"/>`+"\n", curY, panelW-28.0, topoH, miniCanvasBg, border)

			type miniCardPos struct {
				nodeID string
				x, y   float64
			}
			posByNodeID := make(map[string]miniCardPos)
			startX := 26.0
			cardAccent := "#38bdf8"
			if isBlocked {
				cardAccent = "#ef4444"
			}
			for idx, ref := range uniqueRefs {
				row := idx / perRow
				col := idx % perRow
				cx := startX + float64(col)*(miniBoxW+24.0)
				cy := curY + 12.0 + float64(row)*(miniBoxH+16.0)

				node, hasNode := resolveNode(ref)
				mainTitle := ref
				subTitle := ""
				if hasNode {
					posByNodeID[node.ID] = miniCardPos{nodeID: node.ID, x: cx, y: cy}
					if isBusiness {
						mainTitle = BusinessDisplayLabel(node.Entity.Comment, node.Entity.Table)
						subTitle = node.Entity.Table
					} else {
						mainTitle = node.Entity.Table
						subTitle = BusinessDisplayLabel(node.Entity.Comment, "")
					}
				}
				var fCols []string
				for k, v := range st.FocusColumns {
					if strings.EqualFold(k, ref) || (hasNode && (strings.EqualFold(k, node.Entity.Table) || strings.EqualFold(k, node.ID))) {
						fCols = v
						break
					}
				}
				if len(fCols) > 0 {
					subTitle = "聚焦: " + strings.Join(fCols[:min(len(fCols), 3)], ", ")
				}

				fmt.Fprintf(&pb, `  <rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" rx="7" fill="%s" stroke="%s" stroke-width="1.4"/>`+"\n", cx, cy, miniBoxW, miniBoxH, panelBg, cardAccent)
				fmt.Fprintf(&pb, `  <rect x="%.0f" y="%.0f" width="%.0f" height="4" rx="2" fill="%s"/>`+"\n", cx, cy, miniBoxW, cardAccent)
				fmt.Fprintf(&pb, `  <text x="%.0f" y="%.0f" fill="%s" font-size="11.5" font-weight="700" font-family="%s">%s</text>`+"\n", cx+10, cy+25, textMain, svgFontSans, esc(ClipDisplayText(mainTitle, int((miniBoxW-18)/6.8))))
				if subTitle != "" {
					fmt.Fprintf(&pb, `  <text x="%.0f" y="%.0f" fill="%s" font-size="9.5" font-family="%s">%s</text>`+"\n", cx+10, cy+44, textSub, svgFontMono, esc(ClipDisplayText(subTitle, int((miniBoxW-18)/5.8))))
				}
			}

			for _, e := range payload.Edges {
				if e.Data.Origin == "annotation" {
					continue
				}
				p1, ok1 := posByNodeID[e.Source]
				p2, ok2 := posByNodeID[e.Target]
				if !ok1 || !ok2 || e.Source == e.Target {
					continue
				}
				x1, y1 := p1.x+miniBoxW, p1.y+miniBoxH/2
				x2, y2 := p2.x, p2.y+miniBoxH/2
				if p1.x > p2.x {
					x1, x2 = p1.x, p2.x+miniBoxW
				}
				fmt.Fprintf(&pb, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1.5" stroke-dasharray="4 3" marker-end="url(#sb-arrow)"/>`+"\n", x1, y1, x2, y2, cardAccent)
			}
			curY += topoH + 14.0
		}

		// 3A. 若为反面教材拦截步骤（step_kind == "blocked"），渲染醒目的红色防呆拦截凭证卡片
		if isBlocked {
			ruleTxt := defaultIfEmpty(strings.TrimSpace(st.BlockedRule), "数据库物理约束")
			errLines := WrapDisplayText(defaultIfEmpty(strings.TrimSpace(st.BlockedError), "违规写入触发数据库内核约束并已自动回滚拒绝"), max(68, int((panelW-76)/6.4)))
			if len(errLines) > 3 {
				errLines = append(errLines[:2], ClipDisplayText(strings.Join(errLines[2:], ""), max(68, int((panelW-76)/6.4))))
			}
			boxW := panelW - 28.0
			boxH := 64.0 + float64(len(errLines))*17.0 + 18.0
			fmt.Fprintf(&pb, `  <rect x="14" y="%.0f" width="%.0f" height="%.0f" rx="8" fill="%s" stroke="#ef4444" stroke-width="1.5"/>`+"\n", curY, boxW, boxH, blockedBoxBg)
			// 左侧纯矢量红色盾牌 + X 标志
			fmt.Fprintf(&pb, `  <path d="M36,%.1f L46,%.1f L46,%.1f C46,%.1f 41,%.1f 36,%.1f C31,%.1f 26,%.1f 26,%.1f L26,%.1f Z" fill="#ef4444" fill-opacity="0.22" stroke="#ef4444" stroke-width="1.6"/>`+"\n",
				curY+14, curY+18, curY+26, curY+32, curY+36, curY+38, curY+36, curY+32, curY+26, curY+18)
			fmt.Fprintf(&pb, `  <line x1="32" y1="%.1f" x2="40" y2="%.1f" stroke="#ef4444" stroke-width="2" stroke-linecap="round"/>`+"\n", curY+21, curY+29)
			fmt.Fprintf(&pb, `  <line x1="40" y1="%.1f" x2="32" y2="%.1f" stroke="#ef4444" stroke-width="2" stroke-linecap="round"/>`+"\n", curY+21, curY+29)

			fmt.Fprintf(&pb, `  <text x="58" y="%.0f" fill="#ef4444" font-size="12" font-weight="700" font-family="%s">防呆红线生效：违规操作被数据库物理拒签（零脏数据落库）</text>`+"\n", curY+25, svgFontSans)
			fmt.Fprintf(&pb, `  <text x="58" y="%.0f" fill="%s" font-size="10.5" font-weight="600" font-family="%s">命中规则：%s</text>`+"\n", curY+45, textMain, svgFontMono, esc(ClipDisplayText(ruleTxt, max(48, int((boxW-120)/6.4)))))
			ey := curY + 66.0
			for _, eln := range errLines {
				fmt.Fprintf(&pb, `  <text x="58" y="%.0f" fill="%s" font-size="10" font-family="%s">%s</text>`+"\n", ey, textSub, svgFontMono, esc(eln))
				ey += 17.0
			}
			curY += boxH + 12.0
		}

		// 3B. 示例数据行级变更 Diff 卡片（反面步骤无数据变更时自动跳过冗余空表）
		if !isBlocked || len(st.HighlightDatasets) > 0 || len(st.RowHighlights) > 0 {
			dsIndices := collectStepDatasetIndices(st, len(sc.SampleDatasets))
			if isBlocked && len(st.HighlightDatasets) == 0 && len(st.RowHighlights) == 0 {
				dsIndices = nil
			}
			if len(dsIndices) > maxDSPerStep {
				dsIndices = dsIndices[:maxDSPerStep]
			}
			hlMap := make(map[int]map[int]storage.ERScenarioRowHighlight)
			for _, rh := range st.RowHighlights {
				if hlMap[rh.DatasetIndex] == nil {
					hlMap[rh.DatasetIndex] = make(map[int]storage.ERScenarioRowHighlight)
				}
				hlMap[rh.DatasetIndex][rh.RowIndex] = rh
			}

			for _, di := range dsIndices {
				if di < 0 || di >= len(sc.SampleDatasets) {
					continue
				}
				ds := sc.SampleDatasets[di]
				if len(ds.Rows) == 0 {
					continue
				}
				dsLabel := ds.Table
				var dsNode *SavedERNode
				if node, ok := resolveNode(ds.Table); ok {
					cpNode := node
					dsNode = &cpNode
					if isBusiness && strings.TrimSpace(node.Entity.Comment) != "" {
						dsLabel = BusinessDisplayLabel(node.Entity.Comment, ds.Table) + " (" + node.Entity.Table + ")"
					}
				}
				if strings.TrimSpace(ds.Caption) != "" {
					dsLabel += " — " + strings.TrimSpace(ds.Caption)
				}
				fmt.Fprintf(&pb, `  <text x="16" y="%.0f" fill="%s" font-size="11.5" font-weight="600" font-family="%s">%s</text>`+"\n", curY+11, textMain, svgFontSans, esc(ClipDisplayText(dsLabel, int((panelW-36)/6.5))))
				curY += 19.0

				allCols := collectSampleDatasetColumns(ds)
				if len(allCols) > maxColsPerDS {
					allCols = allCols[:maxColsPerDS]
				}
				tblW := panelW - 28.0
				badgeColW := 68.0
				colW := (tblW - badgeColW) / float64(max(1, len(allCols)))

				// 过滤掉在当前步骤之后才首次 added 诞生的未来行，确保 Step 0 初始基线绝不剧透后续新增数据
				curStepZeroIdx := realStepNo - 1
				var visibleRowIdxs []int
				for ri := range ds.Rows {
					if addedAt, hasAdded := firstAddedStep[di][ri]; hasAdded && addedAt > curStepZeroIdx {
						continue
					}
					visibleRowIdxs = append(visibleRowIdxs, ri)
				}
				maxRowsShow := min(len(visibleRowIdxs), maxRowsPerDS)
				rowStepH := 24.0
				if singleStepMode {
					rowStepH = 26.0
				}
				displayRowSlots := max(1, maxRowsShow)
				tblH := 26.0 + float64(displayRowSlots)*rowStepH
				fmt.Fprintf(&pb, `  <rect x="14" y="%.0f" width="%.0f" height="%.0f" rx="6" fill="%s" stroke="%s" stroke-width="1"/>`+"\n", curY, tblW, tblH, miniCanvasBg, border)
				fmt.Fprintf(&pb, `  <rect x="14" y="%.0f" width="%.0f" height="26" rx="6" fill="%s"/>`+"\n", curY, tblW, tableHdrBg)
				fmt.Fprintf(&pb, `  <text x="22" y="%.0f" fill="%s" font-size="10" font-weight="700" font-family="%s">状态</text>`+"\n", curY+17, textSub, svgFontSans)
				for ci, cn := range allCols {
					cx := 14.0 + badgeColW + float64(ci)*colW + 6.0
					hdrLabel := cn
					hdrFont := svgFontMono
					if isBusiness && dsNode != nil {
						if colDef, okC := findERColumnDef(dsNode.Entity.Columns, cn); okC && strings.TrimSpace(colDef.Comment) != "" {
							hdrLabel = BusinessDisplayLabel(colDef.Comment, cn)
							hdrFont = svgFontSans
						}
					}
					fmt.Fprintf(&pb, `  <text x="%.1f" y="%.0f" fill="%s" font-size="10" font-weight="700" font-family="%s">%s</text>`+"\n", cx, curY+17, textMain, hdrFont, esc(ClipDisplayText(hdrLabel, max(6, int((colW-10)/6.0)))))
				}

				rowY := curY + 26.0
				if maxRowsShow == 0 {
					fmt.Fprintf(&pb, `  <line x1="14" y1="%.0f" x2="%.0f" y2="%.0f" stroke="%s" stroke-width="0.7" stroke-opacity="0.5"/>`+"\n", rowY, 14.0+tblW, rowY, border)
					fmt.Fprintf(&pb, `  <text x="%.1f" y="%.0f" text-anchor="middle" fill="%s" font-size="10" font-family="%s">（当前步骤该表暂无记录 / 初始基线为空）</text>`+"\n", 14.0+tblW/2, rowY+17, textSub, svgFontSans)
				}
				for vi := 0; vi < maxRowsShow; vi++ {
					ri := visibleRowIdxs[vi]
					row := ds.Rows[ri]
					rh, hasHL := hlMap[di][ri]
					rowBg := ""
					badgeTxt := "基线"
					badgeCol := textSub
					strikeAttr := ""
					changedSet := make(map[string]bool)
					if hasHL {
						for _, cc := range rh.ChangedColumns {
							changedSet[strings.ToLower(strings.TrimSpace(cc))] = true
						}
						switch strings.ToLower(rh.Kind) {
						case "added":
							badgeTxt = "+新增"
							badgeCol = "#10b981"
							if isLight {
								rowBg = "#ecfdf5"
							} else {
								rowBg = "rgba(16,185,129,0.16)"
							}
						case "modified":
							badgeTxt = "~变更"
							badgeCol = "#f59e0b"
							if isLight {
								rowBg = "#fffbeb"
							} else {
								rowBg = "rgba(245,158,11,0.16)"
							}
						case "deprecated":
							badgeTxt = "-废弃"
							badgeCol = "#94a3b8"
							strikeAttr = ` text-decoration="line-through"`
							if isLight {
								rowBg = "#f1f5f9"
							} else {
								rowBg = "rgba(148,163,184,0.14)"
							}
						}
					}
					if rowBg != "" {
						fmt.Fprintf(&pb, `  <rect x="15" y="%.0f" width="%.0f" height="%.0f" fill="%s"/>`+"\n", rowY, tblW-2.0, rowStepH-1, rowBg)
					}
					fmt.Fprintf(&pb, `  <line x1="14" y1="%.0f" x2="%.0f" y2="%.0f" stroke="%s" stroke-width="0.7" stroke-opacity="0.5"/>`+"\n", rowY, 14.0+tblW, rowY, border)
					fmt.Fprintf(&pb, `  <text x="22" y="%.0f" fill="%s" font-size="10" font-weight="700" font-family="%s">%s</text>`+"\n", rowY+17, badgeCol, svgFontSans, esc(badgeTxt))

					for ci, cn := range allCols {
						cx := 14.0 + badgeColW + float64(ci)*colW + 6.0
						valStr := lookupRowCellDisplay(row, cn)
						cellFill := textMain
						cellWeight := "400"
						if changedSet[strings.ToLower(cn)] {
							cellFill = "#f59e0b"
							cellWeight = "700"
						} else if strings.ToLower(rh.Kind) == "deprecated" {
							cellFill = textSub
						}
						fmt.Fprintf(&pb, `  <text x="%.1f" y="%.0f" fill="%s" font-size="10" font-weight="%s" font-family="%s"%s>%s</text>`+"\n",
							cx, rowY+17, cellFill, cellWeight, svgFontMono, strikeAttr, esc(ClipDisplayText(valStr, max(6, int((colW-10)/6.0)))))
					}
					rowY += rowStepH
				}
				curY += tblH + 12.0

				var rowNotes []string
				for vi := 0; vi < maxRowsShow; vi++ {
					ri := visibleRowIdxs[vi]
					if rh, ok := hlMap[di][ri]; ok && strings.TrimSpace(rh.Note) != "" {
						rowNotes = append(rowNotes, fmt.Sprintf("第%d行：%s", vi+1, strings.TrimSpace(rh.Note)))
					}
				}
				if len(rowNotes) > 0 {
					noteTxt := strings.Join(rowNotes, "  |  ")
					fmt.Fprintf(&pb, `  <polygon points="21,%.1f 25,%.1f 21,%.1f 17,%.1f" fill="#38bdf8"/>`+"\n", curY-2.5, curY+1.0, curY+4.5, curY+1.0)
					fmt.Fprintf(&pb, `  <text x="30" y="%.0f" fill="#38bdf8" font-size="10.5" font-family="%s">注：%s</text>`+"\n", curY+4, svgFontSans, esc(ClipDisplayText(noteTxt, int((panelW-54)/6.2))))
					curY += 18.0
				}
			}
		}

		panelH := math.Max(180.0, curY+12.0)
		panels = append(panels, renderedPanel{
			w:         panelW,
			h:         panelH,
			isBlocked: isBlocked,
			svgBody:   pb.String(),
		})
	}

	colY := make([]float64, cols)
	for i := range colY {
		colY[i] = bannerH + 26.0
	}
	for i := range panels {
		col := i % cols
		panels[i].x = outerPadX + float64(col)*(panelW+gapX)
		panels[i].y = colY[col]
		colY[col] += panels[i].h + gapY
	}
	maxBottom := bannerH + 240.0
	for _, y := range colY {
		if y > maxBottom {
			maxBottom = y
		}
	}

	progressH := 0.0
	if opts.ShowProgressStrip && totalSteps > 1 {
		progressH = 42.0
	}

	svgW := outerPadX*2 + float64(cols)*panelW + float64(max(0, cols-1))*gapX
	svgH := math.Ceil(maxBottom + 24.0 + progressH)

	var out strings.Builder
	fmt.Fprintf(&out, `<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f">`+"\n", svgW, svgH, svgW, svgH)
	out.WriteString(`<defs><marker id="sb-arrow" markerWidth="8" markerHeight="8" refX="7" refY="3" orient="auto"><path d="M0,0 L0,6 L7,3 z" fill="#38bdf8"/></marker></defs>` + "\n")
	fmt.Fprintf(&out, `<rect width="100%%" height="100%%" fill="%s"/>`+"\n", bg)

	// 顶部故事板总览横幅
	fmt.Fprintf(&out, `<rect x="%.0f" y="18" width="%.0f" height="68" rx="10" fill="%s" stroke="%s" stroke-width="1"/>`+"\n", outerPadX, svgW-outerPadX*2, panelHdrBg, border)
	bannerTitle := "故事板：" + sc.Title
	if singleStepMode {
		bannerTitle = fmt.Sprintf("故事板聚焦 [第 %d / %d 步]：%s", stepOffset+1, totalSteps, sc.Title)
	}
	fmt.Fprintf(&out, `<text x="%.0f" y="44" fill="%s" font-size="16" font-weight="700" font-family="%s">%s</text>`+"\n", outerPadX+18, textMain, svgFontSans, esc(ClipDisplayText(bannerTitle, int((svgW-outerPadX*2-40)/9.5))))
	modeBadge := "研发视图"
	if isBusiness {
		modeBadge = "大白话业务视图"
	}
	fmt.Fprintf(&out, `<text x="%.0f" y="68" fill="%s" font-size="11.5" font-family="%s">模型：%s  |  共 %d 步演练  |  %s  |  图例：[+新增] 绿  [~变更] 黄  [-废弃] 灰删除线  [物理拦截] 红盾</text>`+"\n",
		outerPadX+18, textSub, svgFontSans, esc(rec.Name), totalSteps, modeBadge)

	for _, p := range panels {
		strokeCol := border
		strokeW := "1.3"
		if p.isBlocked {
			strokeCol = "#ef4444"
			strokeW = "2.0"
		}
		fmt.Fprintf(&out, `<g transform="translate(%.0f,%.0f)">`+"\n", p.x, p.y)
		fmt.Fprintf(&out, `  <rect width="%.0f" height="%.0f" rx="10" fill="%s" stroke="%s" stroke-width="%s"/>`+"\n", p.w, p.h, panelBg, strokeCol, strokeW)
		out.WriteString(p.svgBody)
		out.WriteString("</g>\n")
	}

	// 动态演示帧底部进度条（供 storyboard_gif 每帧显示 Step 1 -> 2 -> ... -> N 播放进度）
	if opts.ShowProgressStrip && totalSteps > 1 {
		barY := svgH - 34.0
		barW := svgW - outerPadX*2
		segGap := 8.0
		segW := (barW - segGap*float64(totalSteps-1)) / float64(totalSteps)
		curStepIdx := stepOffset
		for i := 0; i < totalSteps; i++ {
			sx := outerPadX + float64(i)*(segW+segGap)
			fill := border
			if i == curStepIdx {
				fill = "#0ea5e9"
				if i < len(allSteps) && strings.EqualFold(allSteps[i].StepKind, "blocked") {
					fill = "#ef4444"
				}
			} else if i < curStepIdx {
				fill = "#10b981"
			}
			fmt.Fprintf(&out, `<rect x="%.1f" y="%.1f" width="%.1f" height="8" rx="4" fill="%s"/>`+"\n", sx, barY, segW, fill)
		}
		fmt.Fprintf(&out, `<text x="%.0f" y="%.0f" fill="%s" font-size="10.5" font-family="%s">自动演示进度：第 %d / %d 步</text>`+"\n",
			outerPadX, barY+24, textSub, svgFontSans, curStepIdx+1, totalSteps)
	}

	out.WriteString("</svg>")
	return out.String()
}

func normalizeStoryboardSteps(sc storage.ERScenario) []storage.ERScenarioStep {
	if len(sc.Steps) > 0 {
		return sc.Steps
	}
	focus := make([]string, 0, len(sc.Bindings))
	for _, b := range sc.Bindings {
		focus = append(focus, b.Target)
	}
	if len(focus) == 0 {
		for _, ds := range sc.SampleDatasets {
			focus = append(focus, ds.Table)
		}
	}
	hlIdx := make([]int, 0, len(sc.SampleDatasets))
	for i := range sc.SampleDatasets {
		hlIdx = append(hlIdx, i)
	}
	return []storage.ERScenarioStep{
		{
			Title:             defaultIfEmpty(sc.Title, "业务场景数据流转总览"),
			Note:              fmt.Sprintf("涉及 %d 张核心表与 %d 组示例数据记录", len(focus), len(sc.SampleDatasets)),
			FocusTables:       focus,
			HighlightDatasets: hlIdx,
		},
	}
}

// RenderERScenarioStoryboardGIF 纯 Go 零 CGO 逐帧渲染分步故事板循环动图（GIF）：
// 按 Step 1 → N 生成全宽高清帧并统一画布尺寸防跳动，直接产出可在聊天/文档/PPT 播放的轻量化演示动图。
func RenderERScenarioStoryboardGIF(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	sc storage.ERScenario,
	theme string,
	audienceMode string,
	maxPixelWidth int,
) ([]byte, int, error) {
	allSteps := normalizeStoryboardSteps(sc)
	frameCount := len(allSteps)
	if frameCount > 10 {
		frameCount = 10
	}
	if maxPixelWidth <= 0 || maxPixelWidth > 1400 {
		maxPixelWidth = 1200
	}

	decodedFrames := make([]image.Image, 0, frameCount)
	maxW, maxH := 0, 0
	for i := 0; i < frameCount; i++ {
		svg := RenderERScenarioStoryboardSVGWithOptions(rec, payload, sc, StoryboardRenderOptions{
			Theme:             theme,
			AudienceMode:      audienceMode,
			StepIndex:         i + 1,
			ShowProgressStrip: frameCount > 1,
			TotalStepCount:    frameCount,
		})
		pngBytes, _, err := tryRasterizeSVGToPNG(svg, maxPixelWidth)
		if err != nil {
			return nil, 0, err
		}
		img, err := png.Decode(bytes.NewReader(pngBytes))
		if err != nil {
			return nil, 0, fmt.Errorf("解码故事板第 %d 帧 PNG 失败: %w", i+1, err)
		}
		b := img.Bounds()
		if b.Dx() > maxW {
			maxW = b.Dx()
		}
		if b.Dy() > maxH {
			maxH = b.Dy()
		}
		decodedFrames = append(decodedFrames, img)
	}
	if len(decodedFrames) == 0 || maxW <= 0 || maxH <= 0 {
		return nil, 0, fmt.Errorf("无可用故事板帧用于编码 GIF")
	}

	bgCol := color.RGBA{R: 0x0d, G: 0x11, B: 0x17, A: 0xff}
	if strings.EqualFold(strings.TrimSpace(theme), "light") {
		bgCol = color.RGBA{R: 0xf8, G: 0xfa, B: 0xfc, A: 0xff}
	}

	outGIF := &gif.GIF{
		LoopCount: 0, // 无限循环播放
		Config: image.Config{
			ColorModel: color.Palette(palette.Plan9),
			Width:      maxW,
			Height:     maxH,
		},
	}
	canvasRect := image.Rect(0, 0, maxW, maxH)
	for _, img := range decodedFrames {
		palImg := image.NewPaletted(canvasRect, palette.Plan9)
		draw.Draw(palImg, canvasRect, &image.Uniform{C: bgCol}, image.Point{}, draw.Src)
		b := img.Bounds()
		dstRect := image.Rect(0, 0, b.Dx(), b.Dy())
		draw.Draw(palImg, dstRect, img, b.Min, draw.Src)
		outGIF.Image = append(outGIF.Image, palImg)
		outGIF.Delay = append(outGIF.Delay, 260) // 每步停留 2.6 秒
		outGIF.Disposal = append(outGIF.Disposal, gif.DisposalNone)
	}

	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, outGIF); err != nil {
		return nil, 0, fmt.Errorf("编码故事板 GIF 失败: %w", err)
	}
	return buf.Bytes(), len(decodedFrames), nil
}

func collectStepDatasetIndices(st storage.ERScenarioStep, totalDS int) []int {
	seen := make(map[int]bool)
	var out []int
	push := func(idx int) {
		if idx >= 0 && idx < totalDS && !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	for _, idx := range st.HighlightDatasets {
		push(idx)
	}
	for _, rh := range st.RowHighlights {
		push(rh.DatasetIndex)
	}
	if len(out) == 0 && totalDS > 0 {
		push(0)
	}
	sort.Ints(out)
	return out
}

func lookupRowCellDisplay(row map[string]any, col string) string {
	if v, ok := row[col]; ok {
		return formatSampleCellValue(v)
	}
	for k, v := range row {
		if strings.EqualFold(k, col) {
			return formatSampleCellValue(v)
		}
	}
	return "NULL"
}
