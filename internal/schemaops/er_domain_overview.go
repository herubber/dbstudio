package schemaops

import (
	"fmt"
	"html"
	"math"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/storage"
)

type domainOverviewCluster struct {
	ID            string
	Index         int
	Title         string
	Description   string
	Color         string
	Tables        []SavedERNode
	GuardrailCnt  int
	TotalRows     int64
	HasRows       bool
	HasAuditTable bool
	OrigX, OrigY  float64
}

type domainAggEdge struct {
	FromIdx      int
	ToIdx        int
	TotalCount   int
	FKCount      int
	LogicalCount int
	Label        string
}

// RenderERDomainOverviewSVG 渲染 L0 领域鸟瞰总览图（zoom_level="domain"）：
// 将数十张表按 groupZone（无分组时按表名前缀自动聚类）折叠为高层业务域模块卡片，
// 聚合展示跨模块协作关系粗箭头、核心代表表、防呆红线数与体量热力角标，帮助非技术人员 30 秒建立全局心智地图。
func RenderERDomainOverviewSVG(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	opts SVGRenderOptions,
) string {
	th := resolveSVGTheme(opts.Theme)
	esc := html.EscapeString
	if len(payload.Nodes) == 0 {
		return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="520" height="140"><rect width="100%%" height="100%%" fill="%s"/><text x="24" y="76" fill="%s" font-size="13" font-family="%s">Empty ER Diagram</text></svg>`, th.bg, th.subText, svgFontSans)
	}

	isBusiness := strings.EqualFold(strings.TrimSpace(opts.AudienceMode), "business") ||
		strings.EqualFold(strings.TrimSpace(payload.Options.AudienceMode), "business")
	showRowCounts := opts.ShowRowCounts || payload.Options.ShowRowCounts
	showGuardrails := opts.ShowGuardrails || payload.Options.ShowGuardrails || isBusiness

	nodeByID := make(map[string]SavedERNode, len(payload.Nodes))
	nodeDegree := make(map[string]int, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n
	}
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		nodeDegree[e.Source]++
		nodeDegree[e.Target]++
	}

	// 1. 构建业务域聚类（优先 groupZone，兼容空间回退；完全无分组时按表名前缀自动聚合）
	clusters := buildDomainOverviewClusters(payload, nodeByID)
	nodeToCluster := make(map[string]int, len(payload.Nodes))
	for ci := range clusters {
		c := &clusters[ci]
		c.Index = ci + 1
		// 按关联度从高到低排核心代表表
		sort.SliceStable(c.Tables, func(i, j int) bool {
			di, dj := nodeDegree[c.Tables[i].ID], nodeDegree[c.Tables[j].ID]
			if di != dj {
				return di > dj
			}
			return c.Tables[i].Entity.Table < c.Tables[j].Entity.Table
		})
		for _, n := range c.Tables {
			nodeToCluster[n.ID] = ci
			c.GuardrailCnt += len(ExtractTableGuardrails(n.Entity))
			if n.Entity.EstimatedRows != nil {
				c.TotalRows += *n.Entity.EstimatedRows
				c.HasRows = true
			}
			if isAuditAppendOnlyTable(n.Entity) {
				c.HasAuditTable = true
			}
		}
	}

	// 2. 聚合跨模块关系边并自动提炼大白话协作短语
	type pairKey struct{ a, b int }
	type pairAcc struct {
		fkCount   int
		logCount  int
		hintFreq  map[string]int
		hintOrder []string
	}
	aggMap := make(map[pairKey]*pairAcc)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		ci, ok1 := nodeToCluster[e.Source]
		cj, ok2 := nodeToCluster[e.Target]
		if !ok1 || !ok2 || ci == cj {
			continue
		}
		pk := pairKey{a: ci, b: cj}
		acc := aggMap[pk]
		if acc == nil {
			acc = &pairAcc{hintFreq: make(map[string]int)}
			aggMap[pk] = acc
		}
		if e.Data.Origin == "fk" {
			acc.fkCount++
		} else {
			acc.logCount++
		}
		hint := extractDomainEdgeHint(e, nodeByID[e.Source].Entity, nodeByID[e.Target].Entity)
		if hint != "" {
			if acc.hintFreq[hint] == 0 {
				acc.hintOrder = append(acc.hintOrder, hint)
			}
			acc.hintFreq[hint]++
		}
	}

	// 合并互逆方向为净主方向（保留净关联总数，避免两模块间画出两条互相打架的重叠箭头）
	var aggEdges []domainAggEdge
	visitedPair := make(map[pairKey]bool)
	for pk, acc := range aggMap {
		if visitedPair[pk] {
			continue
		}
		rev := pairKey{a: pk.b, b: pk.a}
		revAcc := aggMap[rev]
		visitedPair[pk] = true
		visitedPair[rev] = true

		fromIdx, toIdx := pk.a, pk.b
		totalFK := acc.fkCount
		totalLog := acc.logCount
		mergedFreq := make(map[string]int)
		var mergedOrder []string
		addHints := func(a *pairAcc) {
			if a == nil {
				return
			}
			for _, h := range a.hintOrder {
				if mergedFreq[h] == 0 {
					mergedOrder = append(mergedOrder, h)
				}
				mergedFreq[h] += a.hintFreq[h]
			}
		}
		addHints(acc)
		if revAcc != nil {
			totalFK += revAcc.fkCount
			totalLog += revAcc.logCount
			addHints(revAcc)
			if (revAcc.fkCount + revAcc.logCount) > (acc.fkCount + acc.logCount) {
				fromIdx, toIdx = pk.b, pk.a
			}
		}
		total := totalFK + totalLog
		// 选出频次最高的 1 个协作短语，拼接关联计数
		sort.SliceStable(mergedOrder, func(i, j int) bool {
			return mergedFreq[mergedOrder[i]] > mergedFreq[mergedOrder[j]]
		})
		lbl := fmt.Sprintf("%d 条关联", total)
		if len(mergedOrder) > 0 {
			lbl = fmt.Sprintf("%s (%d)", ClipDisplayText(mergedOrder[0], 22), total)
		}
		aggEdges = append(aggEdges, domainAggEdge{
			FromIdx:      fromIdx,
			ToIdx:        toIdx,
			TotalCount:   total,
			FKCount:      totalFK,
			LogicalCount: totalLog,
			Label:        lbl,
		})
	}
	sort.SliceStable(aggEdges, func(i, j int) bool {
		if aggEdges[i].FromIdx != aggEdges[j].FromIdx {
			return aggEdges[i].FromIdx < aggEdges[j].FromIdx
		}
		return aggEdges[i].ToIdx < aggEdges[j].ToIdx
	})

	// 3. 零碰撞规整网格排版（每行 3~4 块，充足列距与行距用于容纳跨模块聚合粗箭头与防标签叠压）
	const (
		outerPadX = 64.0
		bannerH   = 96.0
		cardW     = 336.0
		gapX      = 136.0
		gapY      = 144.0
	)
	perRow := 3
	if len(clusters) == 4 || len(clusters) >= 7 {
		perRow = 4
	} else if len(clusters) <= 2 {
		perRow = max(1, len(clusters))
	}

	type domainBox struct {
		cluster  domainOverviewCluster
		row, col int
		x, y     float64
		w, h     float64
		descLns  []string
		topTbls  []string
	}
	boxes := make([]domainBox, len(clusters))
	// 先计算每张模块卡片的精确高度，按行取等高整齐对齐
	rowMaxH := make(map[int]float64)
	for i, c := range clusters {
		rIdx := i / perRow
		cIdx := i % perRow
		var descLns []string
		if strings.TrimSpace(c.Description) != "" {
			wrapped := WrapDisplayText(strings.TrimSpace(c.Description), 44)
			if len(wrapped) > 2 {
				wrapped = []string{wrapped[0], ClipDisplayText(strings.Join(wrapped[1:], ""), 44)}
			}
			descLns = wrapped
		}
		maxShowTbls := min(len(c.Tables), 4)
		topTbls := make([]string, 0, maxShowTbls)
		for ti := 0; ti < maxShowTbls; ti++ {
			ent := c.Tables[ti].Entity
			if isBusiness && strings.TrimSpace(ent.Comment) != "" {
				topTbls = append(topTbls, BusinessDisplayLabel(ent.Comment, ent.Table))
			} else {
				topTbls = append(topTbls, ent.Table)
			}
		}
		h := 46.0 // 标题栏
		if len(descLns) > 0 {
			h += float64(len(descLns))*16.0 + 10.0
		}
		h += 18.0 + float64(max(1, len(topTbls)))*18.0 // 核心代表表列表
		h += 34.0                                      // 底部指标徽标栏
		if h > rowMaxH[rIdx] {
			rowMaxH[rIdx] = h
		}
		boxes[i] = domainBox{
			cluster: c,
			row:     rIdx,
			col:     cIdx,
			w:       cardW,
			h:       h,
			descLns: descLns,
			topTbls: topTbls,
		}
	}

	rowY := make(map[int]float64)
	rowBottom := make(map[int]float64)
	curY := bannerH + 34.0
	totalRows := (len(clusters) + perRow - 1) / perRow
	for r := 0; r < totalRows; r++ {
		rowY[r] = curY
		rowBottom[r] = curY + rowMaxH[r]
		curY += rowMaxH[r] + gapY
	}
	for i := range boxes {
		b := &boxes[i]
		b.x = outerPadX + float64(b.col)*(cardW+gapX)
		b.y = rowY[b.row]
		b.h = rowMaxH[b.row] // 同行卡片等高，视觉更齐整
	}

	// 检测底层是否需要预留 U 形跨卡绕行空间
	extraBottom := 56.0
	for _, ae := range aggEdges {
		sb, tb := boxes[ae.FromIdx], boxes[ae.ToIdx]
		if sb.row == tb.row && absIntDelta(sb.col, tb.col) > 1 {
			extraBottom = 104.0
			break
		}
	}

	svgW := math.Max(820.0, outerPadX*2+float64(perRow)*cardW+float64(max(0, perRow-1))*gapX)
	svgH := math.Ceil(rowBottom[totalRows-1] + extraBottom)

	// 统计全局 KPI
	totalGuardrails := 0
	for _, c := range clusters {
		totalGuardrails += c.GuardrailCnt
	}

	var lines []string
	lines = append(lines,
		fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f">`, svgW, svgH, svgW, svgH),
		`<defs>`,
		fmt.Sprintf(`  <marker id="dom-arr-fk" markerWidth="10" markerHeight="10" refX="9" refY="3.5" orient="auto"><path d="M0,0 L0,7 L9,3.5 z" fill="%s"/></marker>`, th.edgeFK),
		fmt.Sprintf(`  <marker id="dom-arr-log" markerWidth="10" markerHeight="10" refX="9" refY="3.5" orient="auto"><path d="M0,0 L0,7 L9,3.5 z" fill="%s"/></marker>`, th.edgeCustom),
		`</defs>`,
		fmt.Sprintf(`<rect width="100%%" height="100%%" fill="%s"/>`, th.bg),
	)

	// 顶部鸟瞰总览横幅
	titleTxt := defaultIfEmpty(rec.Name, "ER 架构模型") + " — L0 领域鸟瞰总览"
	subKPI := fmt.Sprintf("%d 大业务域模块  ·  %d 张数据表  ·  %d 组跨模块协作  ·  %d 条数据库防呆红线",
		len(clusters), len(payload.Nodes), len(aggEdges), totalGuardrails)
	lines = append(lines,
		fmt.Sprintf(`<rect x="%.0f" y="18" width="%.0f" height="76" rx="12" fill="%s" stroke="%s" stroke-width="1.2"/>`, outerPadX, svgW-outerPadX*2, th.headerFill, th.cardStroke),
		fmt.Sprintf(`<text x="%.0f" y="45" fill="%s" font-size="16" font-weight="700" font-family="%s">%s</text>`, outerPadX+20, th.titleText, svgFontSans, esc(ClipDisplayText(titleTxt, int((svgW-outerPadX*2-40)/9.5)))),
		fmt.Sprintf(`<text x="%.0f" y="67" fill="%s" font-size="11.5" font-family="%s">%s</text>`, outerPadX+20, th.subText, svgFontSans, esc(subKPI)),
		fmt.Sprintf(`<text x="%.0f" y="84" fill="%s" font-size="10" font-family="%s">阅读引导：先通过本图 30 秒掌握业务模块划分与协作方向，再切入各专题子视图与分步故事板查看表内细节</text>`, outerPadX+20, th.mutedText, svgFontSans),
	)

	// 4. 渲染跨模块聚合协作粗箭头（先画线再画卡，避免压挡卡片文字）
	underArcByRow := make(map[int]int)
	corridorTrack := make(map[int]int)
	type lblRect struct{ x, y, w, h float64 }
	var placedLabels []lblRect

	for _, ae := range aggEdges {
		sb, tb := boxes[ae.FromIdx], boxes[ae.ToIdx]
		stroke := th.edgeFK
		marker := "url(#dom-arr-fk)"
		dash := ""
		if ae.FKCount == 0 {
			stroke = th.edgeCustom
			marker = "url(#dom-arr-log)"
			dash = ` stroke-dasharray="7 4"`
		}
		strokeW := math.Min(4.2, 1.8+float64(ae.TotalCount)*0.35)

		var pathD string
		var mx, my float64
		if sb.row == tb.row && absIntDelta(sb.col, tb.col) == 1 {
			// 同行相邻模块：直接水平曲线连接
			x1, y1 := sb.x+sb.w, sb.y+sb.h*0.5
			x2, y2 := tb.x, tb.y+tb.h*0.5
			if sb.col > tb.col {
				x1, x2 = sb.x, tb.x+tb.w
			}
			cx := (x1 + x2) / 2
			pathD = fmt.Sprintf("M %.1f %.1f C %.1f %.1f, %.1f %.1f, %.1f %.1f", x1, y1, cx, y1, cx, y2, x2, y2)
			mx, my = cx, (y1+y2)/2-7
		} else if sb.row == tb.row && absIntDelta(sb.col, tb.col) > 1 {
			// 同行非相邻模块：走本行底部圆角正交 U 形通道，绝不横穿中间模块
			idx := underArcByRow[sb.row]
			underArcByRow[sb.row] = idx + 1
			x1, y1 := sb.x+sb.w*0.5, sb.y+sb.h
			x2, y2 := tb.x+tb.w*0.5, tb.y+tb.h
			chanY := rowBottom[sb.row] + 24.0 + float64(idx)*20.0
			r := 12.0
			dirX := 1.0
			if x2 < x1 {
				dirX = -1.0
			}
			pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f",
				x1, y1, x1, chanY-r, x1, chanY, x1+dirX*r, chanY, x2-dirX*r, chanY, x2, chanY, x2, chanY-r, x2, y2)
			mx, my = (x1+x2)/2, chanY-5
		} else if sb.col == tb.col && absIntDelta(sb.row, tb.row) == 1 {
			// 同列相邻行：直接垂直曲线连接
			x1, y1 := sb.x+sb.w*0.5, sb.y+sb.h
			x2, y2 := tb.x+tb.w*0.5, tb.y
			if sb.row > tb.row {
				y1, y2 = sb.y, tb.y+tb.h
			}
			cy := (y1 + y2) / 2
			pathD = fmt.Sprintf("M %.1f %.1f C %.1f %.1f, %.1f %.1f, %.1f %.1f", x1, y1, x1, cy, x2, cy, x2, y2)
			mx, my = x1, cy
		} else {
			// 跨行异列或隔行：走行间水平走廊正交折线（5 条独立轨道，每轨 22px 间距防标签互相压盖）
			upperRow := min(sb.row, tb.row)
			tk := corridorTrack[upperRow]
			corridorTrack[upperRow] = tk + 1
			corY := rowBottom[upperRow] + 24.0 + float64(tk%5)*22.0
			x1, y1 := sb.x+sb.w*0.5, sb.y+sb.h
			x2, y2 := tb.x+tb.w*0.5, tb.y
			if sb.row > tb.row {
				y1 = sb.y
				y2 = tb.y + tb.h
			}
			pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f", x1, y1, x1, corY, x2, corY, x2, y2)
			// 让标签落在靠起点 1/3 处或中点错峰，避免全挤在走廊正中
			frac := 0.5
			switch tk % 3 {
			case 1:
				frac = 0.36
			case 2:
				frac = 0.64
			}
			mx, my = x1+(x2-x1)*frac, corY-5
		}

		lines = append(lines, fmt.Sprintf(`<path d="%s" fill="none" stroke="%s" stroke-width="%.1f" stroke-opacity="0.88"%s marker-end="%s"/>`, pathD, stroke, strokeW, dash, marker))
		if ae.Label != "" {
			pw := math.Max(48.0, float64(DisplayWidth(ae.Label))*5.8+14.0)
			ph := 18.0
			candX, candY := mx, my
			offsets := [][2]float64{
				{0, 0}, {0, -21}, {0, 21}, {-64, 0}, {64, 0},
				{-64, -21}, {64, -21}, {-64, 21}, {64, 21}, {0, -42}, {0, 42},
			}
			for _, off := range offsets {
				tx := mx + off[0]
				ty := my + off[1]
				rc := lblRect{x: tx - pw/2, y: ty - ph + 4, w: pw, h: ph}
				hit := false
				for _, prev := range placedLabels {
					if rc.x < prev.x+prev.w+8 && rc.x+rc.w+8 > prev.x && rc.y < prev.y+prev.h+5 && rc.y+rc.h+5 > prev.y {
						hit = true
						break
					}
				}
				if !hit {
					candX, candY = tx, ty
					placedLabels = append(placedLabels, rc)
					break
				}
			}
			lines = append(lines,
				fmt.Sprintf(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="9" fill="%s" stroke="%s" stroke-opacity="0.5" stroke-width="1"/>`, candX-pw/2, candY-ph+4, pw, ph, th.edgeLabelBg, stroke),
				fmt.Sprintf(`<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="9.5" font-weight="600" font-family="%s">%s</text>`, candX, candY-0.5, stroke, svgFontSans, esc(ae.Label)),
			)
		}
	}

	// 5. 渲染每张 L0 业务域模块卡片（自动剥离标题前导 ①-⑳ 序号，复用真实序号作为圆标，彻底消除「1 ①」重复与错序）
	for _, b := range boxes {
		c := b.cluster
		pal := svgPaletteForTheme(c.Color, th.isLight)
		cleanTitle := strings.TrimSpace(reGroupTableCountSuffix.ReplaceAllString(c.Title, ""))
		badgeNum, stripped := parseAndStripLeadingDomainOrdinal(cleanTitle)
		if stripped != "" {
			cleanTitle = stripped
		}
		if badgeNum <= 0 {
			badgeNum = c.Index
		}
		if cleanTitle == "" {
			cleanTitle = c.Title
		}
		lines = append(lines,
			fmt.Sprintf(`<g class="er-domain-card" data-domain-id="%s" transform="translate(%.0f,%.0f)">`, esc(c.ID), b.x, b.y),
			fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="12" fill="%s" stroke="%s" stroke-width="1.8"/>`, b.w, b.h, th.cardFill, pal.stroke),
			fmt.Sprintf(`  <rect width="%.0f" height="42" rx="12" fill="%s"/>`, b.w, pal.fill),
			fmt.Sprintf(`  <rect width="%.0f" height="4" rx="2" fill="%s"/>`, b.w, pal.stroke),
			fmt.Sprintf(`  <circle cx="22" cy="23" r="11" fill="%s"/>`, pal.stroke),
			fmt.Sprintf(`  <text x="22" y="27" text-anchor="middle" fill="#ffffff" font-size="11.5" font-weight="700" font-family="%s">%d</text>`, svgFontSans, badgeNum),
		)
		cntPill := fmt.Sprintf("%d 表", len(c.Tables))
		cntW := math.Max(36.0, float64(DisplayWidth(cntPill))*6.2+12.0)
		titleBudget := max(14, int((b.w-52-cntW)/7.6))
		lines = append(lines,
			fmt.Sprintf(`  <text x="40" y="27" fill="%s" font-size="13" font-weight="700" font-family="%s">%s</text>`, th.titleText, svgFontSans, esc(ClipDisplayText(cleanTitle, titleBudget))),
			fmt.Sprintf(`  <rect x="%.1f" y="13" width="%.1f" height="19" rx="9.5" fill="%s" fill-opacity="0.22" stroke="%s" stroke-width="1"/>`, b.w-cntW-12, cntW, pal.stroke, pal.stroke),
			fmt.Sprintf(`  <text x="%.1f" y="26" text-anchor="middle" fill="%s" font-size="10" font-weight="700" font-family="%s">%s</text>`, b.w-cntW/2-12, pal.text, svgFontSans, esc(cntPill)),
		)

		cy := 50.0
		if len(b.descLns) > 0 {
			for _, ln := range b.descLns {
				lines = append(lines, fmt.Sprintf(`  <text x="16" y="%.0f" fill="%s" font-size="10.5" font-family="%s">%s</text>`, cy+11, th.subText, svgFontSans, esc(ln)))
				cy += 16.0
			}
			cy += 8.0
		}

		// 核心代表表列表
		lines = append(lines, fmt.Sprintf(`  <text x="16" y="%.0f" fill="%s" font-size="9.5" font-weight="700" font-family="%s">核心数据表：</text>`, cy+10, th.mutedText, svgFontSans))
		cy += 16.0
		for ti, tn := range b.topTbls {
			suffix := ""
			if ti == len(b.topTbls)-1 && len(c.Tables) > len(b.topTbls) {
				suffix = fmt.Sprintf("  （等共 %d 张表）", len(c.Tables))
			}
			lines = append(lines, fmt.Sprintf(`  <text x="20" y="%.0f" fill="%s" font-size="10.5" font-family="%s">• %s</text>`, cy+12, th.colText, svgFontSans, esc(ClipDisplayText(tn+suffix, 42))))
			cy += 18.0
		}

		// 底部指标胶囊栏（防呆红线数 + 体量热力角标）
		footY := b.h - 28.0
		lines = append(lines, fmt.Sprintf(`  <line x1="12" y1="%.0f" x2="%.0f" y2="%.0f" stroke="%s" stroke-opacity="0.35" stroke-width="0.9"/>`, footY-4, b.w-12, footY-4, th.cardStroke))
		bx := 14.0
		if showGuardrails && c.GuardrailCnt > 0 {
			gTxt := fmt.Sprintf("防呆红线 %d 条", c.GuardrailCnt)
			gw := float64(DisplayWidth(gTxt))*5.8 + 24.0
			lines = append(lines,
				fmt.Sprintf(`  <rect x="%.1f" y="%.1f" width="%.1f" height="18" rx="9" fill="#f59e0b" fill-opacity="0.16" stroke="#f59e0b" stroke-width="0.9"/>`, bx, footY, gw),
				fmt.Sprintf(`  <path d="M%.1f,%.1f L%.1f,%.1f L%.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f L%.1f,%.1f Z" fill="#f59e0b" fill-opacity="0.35" stroke="#f59e0b" stroke-width="0.9"/>`,
					bx+11, footY+4, bx+15, footY+5.5, bx+15, footY+9, bx+15, footY+11.5, bx+13, footY+13, bx+11, footY+13.8, bx+9, footY+13, bx+7, footY+11.5, bx+7, footY+9, bx+7, footY+5.5),
				fmt.Sprintf(`  <text x="%.1f" y="%.1f" fill="#f59e0b" font-size="9.5" font-weight="700" font-family="%s">%s</text>`, bx+19, footY+12.5, svgFontSans, esc(gTxt)),
			)
			bx += gw + 8.0
		}
		if showRowCounts && (c.HasRows || c.HasAuditTable) {
			var rTxt, rCol string
			if c.HasRows {
				rTxt = "体量 " + FormatRowCountChinese(c.TotalRows)
				if c.TotalRows >= 100000 {
					rTxt += "·大表域"
					rCol = "#ef4444"
				} else if c.HasAuditTable {
					rTxt += "·审计域"
					rCol = "#a855f7"
				} else if c.TotalRows <= 100 {
					rTxt += "·轻配置"
					rCol = "#06b6d4"
				} else {
					rCol = "#3b82f6"
				}
			} else {
				rTxt = "只追加·审计域"
				rCol = "#a855f7"
			}
			rw := float64(DisplayWidth(rTxt))*5.8 + 16.0
			if bx+rw <= b.w-10 {
				lines = append(lines,
					fmt.Sprintf(`  <rect x="%.1f" y="%.1f" width="%.1f" height="18" rx="9" fill="%s" fill-opacity="0.16" stroke="%s" stroke-width="0.9"/>`, bx, footY, rw, rCol, rCol),
					fmt.Sprintf(`  <text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="9.5" font-weight="700" font-family="%s">%s</text>`, bx+rw/2, footY+12.5, rCol, svgFontSans, esc(rTxt)),
				)
			}
		}

		lines = append(lines, `</g>`)
	}

	lines = append(lines, `</svg>`)
	return strings.Join(lines, "\n")
}

func buildDomainOverviewClusters(payload SavedERPayload, nodeByID map[string]SavedERNode) []domainOverviewCluster {
	var groups []SavedERAnnotation
	for _, a := range payload.Annotations {
		if a.Type == "groupZone" {
			groups = append(groups, a)
		}
	}
	paletteCycle := []string{"blue", "emerald", "purple", "amber", "cyan", "rose", "slate"}

	if len(groups) > 0 {
		// 若分组标题自带 ①..⑳ 显式业务序号则优先按语义序号升序排布（确保 ①→②→…→⑧ 自然对齐），其余按画布从上到下、从左到右排列
		sort.SliceStable(groups, func(i, j int) bool {
			oi, _ := parseAndStripLeadingDomainOrdinal(groups[i].Data.Title)
			oj, _ := parseAndStripLeadingDomainOrdinal(groups[j].Data.Title)
			if oi > 0 && oj > 0 && oi != oj {
				return oi < oj
			}
			if (oi > 0) != (oj > 0) {
				return oi > 0
			}
			if math.Abs(groups[i].Position.Y-groups[j].Position.Y) > 120 {
				return groups[i].Position.Y < groups[j].Position.Y
			}
			return groups[i].Position.X < groups[j].Position.X
		})
		assigned := make(map[string]bool, len(payload.Nodes))
		var out []domainOverviewCluster
		for idx, g := range groups {
			var members []SavedERNode
			for _, mid := range g.Data.Members {
				if n, ok := nodeByID[mid]; ok && !assigned[n.ID] {
					assigned[n.ID] = true
					members = append(members, n)
				}
			}
			// 兼容手画无 Members 的分组框：按中心点空间落入兜底
			if len(members) == 0 && g.Width > 0 && g.Height > 0 {
				for _, n := range payload.Nodes {
					if assigned[n.ID] {
						continue
					}
					cx := n.Position.X + 120
					cy := n.Position.Y + 60
					if cx >= g.Position.X && cx <= g.Position.X+float64(g.Width) &&
						cy >= g.Position.Y && cy <= g.Position.Y+float64(g.Height) {
						assigned[n.ID] = true
						members = append(members, n)
					}
				}
			}
			if len(members) == 0 {
				continue
			}
			col := g.Data.Color
			if col == "" || col == "none" {
				col = paletteCycle[idx%len(paletteCycle)]
			}
			out = append(out, domainOverviewCluster{
				ID:          g.ID,
				Title:       defaultIfEmpty(strings.TrimSpace(g.Data.Title), fmt.Sprintf("业务域 %d", idx+1)),
				Description: strings.TrimSpace(g.Data.Description),
				Color:       col,
				Tables:      members,
				OrigX:       g.Position.X,
				OrigY:       g.Position.Y,
			})
		}
		var ungrouped []SavedERNode
		for _, n := range payload.Nodes {
			if !assigned[n.ID] {
				ungrouped = append(ungrouped, n)
			}
		}
		if len(ungrouped) > 0 {
			out = append(out, domainOverviewCluster{
				ID:          "domain-ungrouped",
				Title:       "公共 / 未分组表",
				Description: "尚未归属特定业务分组框的数据表",
				Color:       "slate",
				Tables:      ungrouped,
			})
		}
		if len(out) > 0 {
			return out
		}
	}

	// 无 groupZone 时按表名前缀自动聚成业务模块（如 sys_* / biz_* / auth_*）
	byPrefix := make(map[string][]SavedERNode)
	var prefixOrder []string
	for _, n := range payload.Nodes {
		tbl := strings.ToLower(strings.TrimSpace(n.Entity.Table))
		pfx := "core"
		if us := strings.IndexByte(tbl, '_'); us > 0 && us <= 10 {
			pfx = tbl[:us]
		}
		if _, ok := byPrefix[pfx]; !ok {
			prefixOrder = append(prefixOrder, pfx)
		}
		byPrefix[pfx] = append(byPrefix[pfx], n)
	}
	sort.Strings(prefixOrder)
	out := make([]domainOverviewCluster, 0, len(prefixOrder))
	for i, pfx := range prefixOrder {
		out = append(out, domainOverviewCluster{
			ID:     "domain-" + pfx,
			Title:  strings.ToUpper(pfx) + " 业务模块",
			Color:  paletteCycle[i%len(paletteCycle)],
			Tables: byPrefix[pfx],
		})
	}
	return out
}

func extractDomainEdgeHint(e SavedEREdge, src, tgt ERNode) string {
	if note := strings.TrimSpace(e.Data.Note); note != "" {
		return BusinessDisplayLabel(note, note)
	}
	pairs := EdgeColumnPairs(e.Data)
	if len(pairs) > 0 {
		sc := strings.TrimSpace(pairs[0].SourceColumn)
		if sc != "" {
			if col, ok := findERColumnDef(src.Columns, sc); ok && strings.TrimSpace(col.Comment) != "" {
				lbl := BusinessDisplayLabel(col.Comment, sc)
				if !strings.HasPrefix(lbl, "按") {
					return "按" + ClipDisplayText(lbl, 10) + "关联"
				}
				return lbl
			}
			low := strings.ToLower(sc)
			switch {
			case strings.Contains(low, "region"):
				return "按区域编码关联"
			case strings.Contains(low, "org") || strings.Contains(low, "tenant"):
				return "按组织/机构隔离"
			case strings.Contains(low, "user") || strings.Contains(low, "person") || strings.Contains(low, "staff"):
				return "按人员/账号关联"
			case strings.Contains(low, "role") || strings.Contains(low, "perm"):
				return "按权限授权关联"
			case strings.Contains(low, "app"):
				return "按应用隔离关联"
			}
		}
	}
	if strings.TrimSpace(tgt.Comment) != "" {
		return "引用" + ClipDisplayText(BusinessDisplayLabel(tgt.Comment, tgt.Table), 10)
	}
	return ""
}

// parseAndStripLeadingDomainOrdinal 识别分组标题开头的带圈序号 ①-⑳（U+2460..U+2473），返回其 1-based 序号及去除前缀后的干净标题
func parseAndStripLeadingDomainOrdinal(title string) (int, string) {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return 0, ""
	}
	runes := []rune(trimmed)
	first := runes[0]
	if first >= '①' && first <= '⑳' {
		ord := int(first-'①') + 1
		rest := strings.TrimLeft(string(runes[1:]), " \t.、:：-—")
		return ord, rest
	}
	return 0, trimmed
}
