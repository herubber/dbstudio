package schemaops

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
)

const (
	defaultCardWidthComments = 308
	defaultCardWidthCompact  = 256
	defaultGroupPadX         = 34
	defaultGroupPadTop       = 48 // 预留顶部标题栏高度 (30px) + 内边距
	defaultGroupPadBottom    = 32
)

// ERRect 通用画布元素二维包围盒（唯一权威几何单位）
type ERRect struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"` // table | groupZone | textNote | shapeBadge
	Label  string  `json:"label,omitempty"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// EROverlapIssue 画布中检测到的两个非分组元素的像素碰撞问题
type EROverlapIssue struct {
	NodeA         string  `json:"node_a"`
	NodeB         string  `json:"node_b"`
	OverlapWidth  float64 `json:"overlap_width"`
	OverlapHeight float64 `json:"overlap_height"`
	Suggestion    string  `json:"suggestion"`
}

// ERGroupOverflowIssue 表节点超出其所属分组框边界的视觉溢出问题
type ERGroupOverflowIssue struct {
	GroupID    string `json:"group_id"`
	GroupTitle string `json:"group_title"`
	MemberID   string `json:"member_id"`
	Suggestion string `json:"suggestion"`
}

// ERDiagnostics 创建/更新后反馈给 Agent 的全维度几何与模型质量体检报告
type ERDiagnostics struct {
	CanvasWidth      float64                `json:"canvas_width"`
	CanvasHeight     float64                `json:"canvas_height"`
	AspectRatio      float64                `json:"aspect_ratio"`
	TruncatedTables  int                    `json:"truncated_tables,omitempty"`
	IsolatedTables   []string               `json:"isolated_tables" nullable:"false"`
	TablesWithoutPK  []string               `json:"tables_without_pk" nullable:"false"`
	Overlaps         []EROverlapIssue       `json:"overlaps" nullable:"false"`
	GroupOverflows   []ERGroupOverflowIssue `json:"group_overflows" nullable:"false"`
	Warnings         []string               `json:"warnings" nullable:"false"`
	Skipped          []string               `json:"skipped" nullable:"false"`
	NodeBounds       []ERRect               `json:"node_bounds" nullable:"false"`
	AnnotationBounds []ERRect               `json:"annotation_bounds" nullable:"false"`
}

// RelativePlacement 供外部 Agent 使用的语义相对定位语法（零心算像素）
type RelativePlacement struct {
	Near string  `json:"near"`          // 参考表名、节点 ID 或标注 ID
	Side string  `json:"side"`          // right | left | above | below
	Gap  float64 `json:"gap,omitempty"` // 间距像素（默认 64）
}

// DisplayWidth 计算字符串在等宽/UI 字体下的近似显示宽度单位（CJK/全角字符计 2，ASCII 计 1）
func DisplayWidth(s string) int {
	w := 0
	for _, r := range s {
		if isWideRune(r) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

// ClipDisplayText 按 CJK 双宽感知安全截断文本，绝不把 UTF-8 多字节汉字截碎
func ClipDisplayText(s string, maxUnits int) string {
	if maxUnits <= 1 || DisplayWidth(s) <= maxUnits {
		return s
	}
	var b strings.Builder
	cur := 0
	limit := maxUnits - 1 // 留 1 单位给省略号
	for _, r := range s {
		rw := 1
		if isWideRune(r) {
			rw = 2
		}
		if cur+rw > limit {
			break
		}
		b.WriteRune(r)
		cur += rw
	}
	return b.String() + "…"
}

func isWideRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hangul, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		(r >= 0xFF00 && r <= 0xFFEF) ||
		(r >= 0x3000 && r <= 0x303F)
}

// VisibleEntityColumns 返回表卡片在当前视图模式（常规/仅关键列）下展示的列集合及被折叠列数
func VisibleEntityColumns(entity ERNode, compactColumns bool, linkedCols map[string]bool) ([]ERColumn, int) {
	if !compactColumns {
		return entity.Columns, 0
	}
	filtered := make([]ERColumn, 0, len(entity.Columns))
	for _, c := range entity.Columns {
		if c.IsPrimaryKey || c.IsForeignKey || linkedCols[strings.ToLower(c.Name)] {
			filtered = append(filtered, c)
		}
	}
	if len(filtered) == 0 && len(entity.Columns) > 0 {
		limit := min(len(entity.Columns), 4)
		filtered = entity.Columns[:limit]
	}
	hidden := len(entity.Columns) - len(filtered)
	if hidden < 0 {
		hidden = 0
	}
	return filtered, hidden
}

// EstimateERCardSize 唯一权威的表卡片宽高估算函数（同时供排版引擎、碰撞检测与纯 Go SVG 共享，计入备注与紧凑折叠提示行）
func EstimateERCardSize(node SavedERNode, opts SavedEROptions, linkedCols map[string]bool) (width float64, height float64, colY map[string]float64) {
	w := float64(node.Width)
	if w < 180 {
		if opts.ShowComments {
			w = defaultCardWidthComments
		} else {
			w = defaultCardWidthCompact
		}
	}
	colY = make(map[string]float64, len(node.Entity.Columns))
	if node.Collapsed {
		return w, 34, colY
	}
	visibleCols, hiddenCount := VisibleEntityColumns(node.Entity, opts.CompactColumns, linkedCols)
	curY := 34.0 // 卡片标题栏
	if opts.ShowComments && strings.TrimSpace(node.Entity.Comment) != "" {
		curY += 22.0
	}
	for _, c := range visibleCols {
		rowH := 23.0
		if opts.ShowComments && strings.TrimSpace(c.Comment) != "" {
			rowH = 36.0
		}
		colY[strings.ToLower(c.Name)] = curY + 12.0
		curY += rowH
	}
	if hiddenCount > 0 {
		curY += 22.0 // 「已折叠 N 个普通列」底部提示栏
	}
	h := math.Max(52.0, curY+8.0)
	return w, h, colY
}

// EstimateAnnotationSize 返回标注节点（分组框/便签/图形/枚举字典卡）的规范宽高
func EstimateAnnotationSize(a SavedERAnnotation) (float64, float64) {
	w := float64(a.Width)
	h := float64(a.Height)
	switch a.Type {
	case "groupZone":
		if w < 180 {
			w = 440
		}
		if h < 120 {
			h = 300
		}
	case "shapeBadge":
		if w < 90 {
			w = 164
		}
		if h < 42 {
			h = 58
			if a.Data.Shape == "cylinder" {
				h = 72
			}
		}
	case "enumCard":
		if w < 236 {
			w = 248
		}
		rowCount := len(a.Data.EnumItems)
		if rowCount < 1 {
			rowCount = 1
		}
		est := 34.0 + float64(rowCount)*22.0 + 12.0
		if h < est {
			h = est
		}
	default: // textNote
		if w < 100 {
			w = 240
		}
		if h < 44 {
			lines := strings.Count(a.Data.Text, "\n") + 1
			est := float64(lines)*22.0 + 28.0
			if est < 76 {
				est = 76
			}
			h = est
		}
	}
	return w, h
}

// CollectLinkedColumnsByNode 统计每张表参与连线的列名集合（用于 compactColumns 可见列判定）
func CollectLinkedColumnsByNode(edges []SavedEREdge) map[string]map[string]bool {
	res := make(map[string]map[string]bool)
	add := func(nodeID, col string) {
		c := strings.TrimSpace(col)
		if nodeID == "" || c == "" {
			return
		}
		if res[nodeID] == nil {
			res[nodeID] = make(map[string]bool)
		}
		res[nodeID][strings.ToLower(c)] = true
	}
	for _, e := range edges {
		for _, p := range EdgeColumnPairs(e.Data) {
			add(e.Source, p.SourceColumn)
			add(e.Target, p.TargetColumn)
		}
		add(e.Source, parseHandleColumn(e.SourceHandle))
		add(e.Target, parseHandleColumn(e.TargetHandle))
	}
	return res
}

func parseHandleColumn(handleID string) string {
	if strings.HasPrefix(handleID, "col-l:") {
		return handleID[6:]
	}
	if strings.HasPrefix(handleID, "col-r:") {
		return handleID[6:]
	}
	return ""
}

// ComputeAutoLayout 执行高质量混合排版：
// - "manual"：不重排，仅保持现有坐标（新无坐标节点补齐网格）；
// - "grid"：多列紧凑瀑布流（适合百表少外键大库）；
// - "auto"（默认）：若存在带 Members 的分组框，先按分组块执行组内 LR 拓扑分层并自动撑大包裹分组框，未分组表置于分组下方/右侧；无分组时执行全局 LR 拓扑分层 + 底部孤立表紧凑网格。
// pinnedIDs 中的节点绝对坐标会被原样保留（支持「自动排版打底 + 显式坐标覆盖」）。
func ComputeAutoLayout(payload *SavedERPayload, mode string, pinnedIDs map[string]bool) {
	if payload == nil || len(payload.Nodes) == 0 {
		return
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	linkedByNode := CollectLinkedColumnsByNode(payload.Edges)
	nodeIndex := make(map[string]int, len(payload.Nodes))
	nodeSize := make(map[string][2]float64, len(payload.Nodes))
	for i := range payload.Nodes {
		n := &payload.Nodes[i]
		if n.Width < 180 {
			if payload.Options.ShowComments {
				n.Width = defaultCardWidthComments
			} else {
				n.Width = defaultCardWidthCompact
			}
		}
		w, h, _ := EstimateERCardSize(*n, payload.Options, linkedByNode[n.ID])
		nodeIndex[n.ID] = i
		nodeSize[n.ID] = [2]float64{w, h}
	}

	if mode == "manual" {
		// 仅对未固定且落在 (0,0) 的多个节点补齐不重叠网格
		unpinnedZero := make([]string, 0)
		for _, n := range payload.Nodes {
			if !pinnedIDs[n.ID] && n.Position.X == 0 && n.Position.Y == 0 {
				unpinnedZero = append(unpinnedZero, n.ID)
			}
		}
		if len(unpinnedZero) > 1 {
			placeGridSlice(payload, unpinnedZero, nodeIndex, nodeSize, 48, 48, 0)
		}
		AutoFitGroupZones(payload, pinnedIDs)
		return
	}

	// 计算自动排版起始 X 坐标：若已有显式固定坐标（pinned）的节点，自动排版整体向右避让，防止自动区域撞上人工/显式指定节点
	baseOriginX := 60.0
	baseOriginY := 60.0
	if len(pinnedIDs) > 0 {
		maxPinnedRight := 0.0
		hasPinned := false
		for _, n := range payload.Nodes {
			if pinnedIDs[n.ID] {
				sz := nodeSize[n.ID]
				right := n.Position.X + sz[0]
				if !hasPinned || right > maxPinnedRight {
					maxPinnedRight = right
					hasPinned = true
				}
			}
		}
		if hasPinned && maxPinnedRight+96.0 > baseOriginX {
			baseOriginX = math.Round(maxPinnedRight + 96.0)
		}
	}

	if mode == "grid" {
		ids := make([]string, 0, len(payload.Nodes))
		for _, n := range payload.Nodes {
			if !pinnedIDs[n.ID] {
				ids = append(ids, n.ID)
			}
		}
		sort.Strings(ids)
		placeGridSlice(payload, ids, nodeIndex, nodeSize, baseOriginX, baseOriginY, 0)
		AutoFitGroupZones(payload, pinnedIDs)
		return
	}

	// auto 模式：优先检查是否有声明 Members 的分组框
	groupedMemberSet := make(map[string]bool)
	groupOrder := make([]int, 0)
	for i, a := range payload.Annotations {
		if a.Type == "groupZone" && len(a.Data.Members) > 0 {
			groupOrder = append(groupOrder, i)
			for _, m := range a.Data.Members {
				if _, exists := nodeIndex[m]; exists {
					groupedMemberSet[m] = true
				}
			}
		}
	}

	if len(groupOrder) > 0 {
		// 按业务分组块逐块 LR 拓扑排布（每行最多放 2 个分组框，避免整图过宽）
		curX := baseOriginX
		curY := baseOriginY
		rowMaxH := 0.0
		groupsPerRow := 2
		if len(groupOrder) == 1 {
			groupsPerRow = 1
		}
		for gPos, annIdx := range groupOrder {
			ann := payload.Annotations[annIdx]
			memberTables := make([]string, 0, len(ann.Data.Members))
			seenM := make(map[string]bool)
			for _, m := range ann.Data.Members {
				if _, ok := nodeIndex[m]; ok && !seenM[m] && !pinnedIDs[m] {
					memberTables = append(memberTables, m)
					seenM[m] = true
				}
			}
			if len(memberTables) == 0 {
				continue
			}
			boxW, boxH := layoutLayeredLR(payload, memberTables, nodeIndex, nodeSize, curX+defaultGroupPadX, curY+defaultGroupPadTop)
			groupW := boxW + defaultGroupPadX*2
			groupH := boxH + defaultGroupPadTop + defaultGroupPadBottom
			if groupH > rowMaxH {
				rowMaxH = groupH
			}
			if (gPos+1)%groupsPerRow == 0 {
				curX = baseOriginX
				curY += rowMaxH + 72.0
				rowMaxH = 0
			} else {
				curX += groupW + 72.0
			}
		}
		// 放置未分组表
		ungrouped := make([]string, 0)
		for _, n := range payload.Nodes {
			if !groupedMemberSet[n.ID] && !pinnedIDs[n.ID] {
				ungrouped = append(ungrouped, n.ID)
			}
		}
		if len(ungrouped) > 0 {
			startY := curY
			if rowMaxH > 0 {
				startY += rowMaxH + 72.0
			}
			layoutConnectedAndIsolated(payload, ungrouped, nodeIndex, nodeSize, baseOriginX, startY)
		}
		AutoFitGroupZones(payload, pinnedIDs)
		return
	}

	// 无分组框：全局 LR 拓扑分层 + 底部孤立表紧凑网格
	unpinned := make([]string, 0, len(payload.Nodes))
	for _, n := range payload.Nodes {
		if !pinnedIDs[n.ID] {
			unpinned = append(unpinned, n.ID)
		}
	}
	layoutConnectedAndIsolated(payload, unpinned, nodeIndex, nodeSize, baseOriginX, baseOriginY)
	AutoFitGroupZones(payload, pinnedIDs)
}

func layoutConnectedAndIsolated(
	payload *SavedERPayload,
	ids []string,
	nodeIndex map[string]int,
	nodeSize map[string][2]float64,
	originX, originY float64,
) {
	if len(ids) == 0 {
		return
	}
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	connectedSet := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		if idSet[e.Source] && idSet[e.Target] && e.Source != e.Target {
			connectedSet[e.Source] = true
			connectedSet[e.Target] = true
		}
	}
	connected := make([]string, 0, len(connectedSet))
	isolated := make([]string, 0, len(ids))
	for _, id := range ids {
		if connectedSet[id] {
			connected = append(connected, id)
		} else {
			isolated = append(isolated, id)
		}
	}
	sort.Strings(connected)
	sort.Strings(isolated)

	nextY := originY
	if len(connected) > 0 {
		_, h := layoutLayeredLR(payload, connected, nodeIndex, nodeSize, originX, originY)
		nextY = originY + h + 72.0
	}
	if len(isolated) > 0 {
		placeGridSlice(payload, isolated, nodeIndex, nodeSize, originX, nextY, 0)
	}
}

// layoutLayeredLR 按从左到右有向拓扑分层（主表/被引用表靠左或子表靠左取决于关系流向：target 被引用核心表在左、source 引用子表在右，便于阅读「核心实体 -> 明细表」且完美契合左右字段锚点）
func layoutLayeredLR(
	payload *SavedERPayload,
	ids []string,
	nodeIndex map[string]int,
	nodeSize map[string][2]float64,
	originX, originY float64,
) (totalW, totalH float64) {
	if len(ids) == 0 {
		return 0, 0
	}
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}

	// 构建主表(target) -> 子表(source) 的分层依赖，让核心主表位于左侧第 0 层，依赖它的子表逐层向右展开
	adj := make(map[string][]string, len(ids))
	inDeg := make(map[string]int, len(ids))
	for _, id := range ids {
		inDeg[id] = 0
	}
	seenPair := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		if !idSet[e.Source] || !idSet[e.Target] || e.Source == e.Target {
			continue
		}
		pairKey := e.Target + "->" + e.Source
		if seenPair[pairKey] {
			continue
		}
		seenPair[pairKey] = true
		adj[e.Target] = append(adj[e.Target], e.Source)
		inDeg[e.Source]++
	}

	// Kahn 拓扑分层（有环时按剩余入度最小破环，保证永不死循环）
	layerOf := make(map[string]int, len(ids))
	visited := make(map[string]bool, len(ids))
	for len(visited) < len(ids) {
		ready := make([]string, 0)
		for _, id := range ids {
			if !visited[id] && inDeg[id] == 0 {
				ready = append(ready, id)
			}
		}
		if len(ready) == 0 {
			// 有环：挑入度最小且字典序最小的未访问节点破环
			bestID := ""
			bestDeg := math.MaxInt
			for _, id := range ids {
				if visited[id] {
					continue
				}
				if inDeg[id] < bestDeg || (inDeg[id] == bestDeg && id < bestID) {
					bestDeg = inDeg[id]
					bestID = id
				}
			}
			if bestID == "" {
				break
			}
			ready = append(ready, bestID)
		}
		sort.Strings(ready)
		for _, u := range ready {
			visited[u] = true
			for _, v := range adj[u] {
				if visited[v] {
					continue
				}
				if layerOf[u]+1 > layerOf[v] {
					layerOf[v] = layerOf[u] + 1
				}
				inDeg[v]--
			}
		}
	}

	// 折叠过深长链，控制最大列数不超过 5 列，防止横向无限拉长
	maxLayer := 0
	for _, l := range layerOf {
		if l > maxLayer {
			maxLayer = l
		}
	}
	if maxLayer > 4 {
		for id, l := range layerOf {
			layerOf[id] = l % 5
		}
		maxLayer = 4
	}

	buckets := make([][]string, maxLayer+1)
	for _, id := range ids {
		l := layerOf[id]
		buckets[l] = append(buckets[l], id)
	}

	const gapX = 96.0
	const gapY = 54.0
	curX := originX
	maxY := originY

	for _, col := range buckets {
		if len(col) == 0 {
			continue
		}
		sort.Strings(col)
		curY := originY
		colMaxW := 0.0
		for _, id := range col {
			idx := nodeIndex[id]
			sz := nodeSize[id]
			payload.Nodes[idx].Position = ERPosition{
				X: math.Round(curX),
				Y: math.Round(curY),
			}
			if sz[0] > colMaxW {
				colMaxW = sz[0]
			}
			curY += sz[1] + gapY
		}
		if curY-gapY > maxY {
			maxY = curY - gapY
		}
		curX += colMaxW + gapX
	}

	totalW = math.Max(0, curX-gapX-originX)
	totalH = math.Max(0, maxY-originY)
	return totalW, totalH
}

func placeGridSlice(
	payload *SavedERPayload,
	ids []string,
	nodeIndex map[string]int,
	nodeSize map[string][2]float64,
	originX, originY float64,
	maxCols int,
) (totalW, totalH float64) {
	if len(ids) == 0 {
		return 0, 0
	}
	colCount := maxCols
	if colCount <= 0 {
		colCount = int(math.Ceil(math.Sqrt(float64(len(ids)))))
		if colCount < 2 {
			colCount = min(2, len(ids))
		}
		if colCount > 4 {
			colCount = 4
		}
	}
	colPitch := float64(defaultCardWidthComments) + 72.0
	if !payload.Options.ShowComments {
		colPitch = float64(defaultCardWidthCompact) + 64.0
	}
	colY := make([]float64, colCount)
	for i := range colY {
		colY[i] = originY
	}
	maxRight := originX
	maxBottom := originY
	for _, id := range ids {
		// 瀑布流：每次选当前最矮的一列，减少底部参差不齐
		bestCol := 0
		for c := 1; c < colCount; c++ {
			if colY[c] < colY[bestCol] {
				bestCol = c
			}
		}
		x := originX + float64(bestCol)*colPitch
		y := colY[bestCol]
		idx := nodeIndex[id]
		sz := nodeSize[id]
		payload.Nodes[idx].Position = ERPosition{X: math.Round(x), Y: math.Round(y)}
		colY[bestCol] = y + sz[1] + 48.0
		if x+sz[0] > maxRight {
			maxRight = x + sz[0]
		}
		if y+sz[1] > maxBottom {
			maxBottom = y + sz[1]
		}
	}
	return maxRight - originX, maxBottom - originY
}

// AutoFitGroupZones 为带 Members 且未固定坐标的业务分组框自动计算外接包围盒，彻底消灭表卡片溢出分组框
func AutoFitGroupZones(payload *SavedERPayload, pinnedAnnotationIDs map[string]bool) {
	if payload == nil || len(payload.Annotations) == 0 {
		return
	}
	rectByID := BuildElementRectMap(*payload)
	for i := range payload.Annotations {
		a := &payload.Annotations[i]
		if a.Type != "groupZone" || len(a.Data.Members) == 0 || pinnedAnnotationIDs[a.ID] {
			continue
		}
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		matched := 0
		for _, m := range a.Data.Members {
			r, ok := rectByID[m]
			if !ok {
				continue
			}
			matched++
			minX = math.Min(minX, r.X)
			minY = math.Min(minY, r.Y)
			maxX = math.Max(maxX, r.X+r.Width)
			maxY = math.Max(maxY, r.Y+r.Height)
		}
		if matched == 0 {
			continue
		}
		a.Position = ERPosition{
			X: math.Round(minX - defaultGroupPadX),
			Y: math.Round(minY - defaultGroupPadTop),
		}
		a.Width = int(math.Round((maxX - minX) + defaultGroupPadX*2))
		a.Height = int(math.Round((maxY - minY) + defaultGroupPadTop + defaultGroupPadBottom))
	}
}

// ResolveRelativePosition 根据参考元素包围盒计算相对定位坐标（place: { near, side, gap }）
func ResolveRelativePosition(place RelativePlacement, selfW, selfH float64, rectByID map[string]ERRect, resolveID func(string) string) (ERPosition, bool) {
	refKey := strings.TrimSpace(place.Near)
	if refKey == "" {
		return ERPosition{}, false
	}
	refID := refKey
	if resolveID != nil {
		if mapped := resolveID(refKey); mapped != "" {
			refID = mapped
		}
	}
	ref, ok := rectByID[refID]
	if !ok {
		return ERPosition{}, false
	}
	gap := place.Gap
	if gap <= 0 {
		gap = 64
	}
	switch strings.ToLower(strings.TrimSpace(place.Side)) {
	case "left":
		return ERPosition{X: math.Round(ref.X - gap - selfW), Y: math.Round(ref.Y)}, true
	case "above", "top":
		return ERPosition{X: math.Round(ref.X), Y: math.Round(ref.Y - gap - selfH)}, true
	case "below", "bottom":
		return ERPosition{X: math.Round(ref.X), Y: math.Round(ref.Y + ref.Height + gap)}, true
	default: // right
		return ERPosition{X: math.Round(ref.X + ref.Width + gap), Y: math.Round(ref.Y)}, true
	}
}

// OptimizeEdgeHandles 为连线解析并优化左右/四向 Handle（side="auto" 时根据两端中心 X/Y 自动选择不横穿卡片的出口与入口）
func OptimizeEdgeHandles(edge *SavedEREdge, payload SavedERPayload, srcSide, tgtSide string) {
	if edge == nil {
		return
	}
	rectByID := BuildElementRectMap(payload)
	srcRect, hasSrc := rectByID[edge.Source]
	tgtRect, hasTgt := rectByID[edge.Target]

	srcIsTable := hasSrc && srcRect.Kind == "table"
	tgtIsTable := hasTgt && tgtRect.Kind == "table"

	pairs := EdgeColumnPairs(edge.Data)
	firstSrcCol := ""
	firstTgtCol := ""
	if len(pairs) > 0 {
		firstSrcCol = pairs[0].SourceColumn
		firstTgtCol = pairs[0].TargetColumn
	}

	pickSide := func(explicit string, isTable bool, from, to ERRect, isSource bool) string {
		e := strings.ToLower(strings.TrimSpace(explicit))
		if isTable {
			if e == "l" || e == "left" {
				return "l"
			}
			if e == "r" || e == "right" {
				return "r"
			}
			// auto：若源在目标右侧则左出右进，否则右出左进
			fromCX := from.X + from.Width/2
			toCX := to.X + to.Width/2
			if isSource {
				if fromCX > toCX+40 {
					return "l"
				}
				return "r"
			}
			if fromCX > toCX+40 {
				return "r"
			}
			return "l"
		}
		// 标注节点四向锚点
		switch e {
		case "t", "top", "above":
			return "anno-t"
		case "b", "bottom", "below":
			return "anno-b"
		case "l", "left":
			return "anno-l"
		case "r", "right":
			return "anno-r"
		}
		dx := (to.X + to.Width/2) - (from.X + from.Width/2)
		dy := (to.Y + to.Height/2) - (from.Y + from.Height/2)
		if !isSource {
			dx, dy = -dx, -dy
		}
		if math.Abs(dx) >= math.Abs(dy) {
			if dx >= 0 {
				return "anno-r"
			}
			return "anno-l"
		}
		if dy >= 0 {
			return "anno-b"
		}
		return "anno-t"
	}

	if srcIsTable {
		side := pickSide(srcSide, true, srcRect, tgtRect, true)
		if firstSrcCol != "" {
			edge.SourceHandle = fmt.Sprintf("col-%s:%s", side, firstSrcCol)
		} else {
			edge.SourceHandle = "tbl-" + side
		}
	} else if hasSrc {
		edge.SourceHandle = pickSide(srcSide, false, srcRect, tgtRect, true)
	}

	if tgtIsTable {
		side := pickSide(tgtSide, true, srcRect, tgtRect, false)
		if firstTgtCol != "" {
			edge.TargetHandle = fmt.Sprintf("col-%s:%s", side, firstTgtCol)
		} else {
			edge.TargetHandle = "tbl-" + side
		}
	} else if hasTgt {
		edge.TargetHandle = pickSide(tgtSide, false, srcRect, tgtRect, false)
	}
}

// BuildElementRectMap 汇总画布上全部表节点与标注节点的权威二维包围盒
func BuildElementRectMap(payload SavedERPayload) map[string]ERRect {
	linkedByNode := CollectLinkedColumnsByNode(payload.Edges)
	out := make(map[string]ERRect, len(payload.Nodes)+len(payload.Annotations))
	for _, n := range payload.Nodes {
		w, h, _ := EstimateERCardSize(n, payload.Options, linkedByNode[n.ID])
		out[n.ID] = ERRect{
			ID:     n.ID,
			Kind:   "table",
			Label:  n.Entity.Table,
			X:      n.Position.X,
			Y:      n.Position.Y,
			Width:  w,
			Height: h,
		}
	}
	for _, a := range payload.Annotations {
		w, h := EstimateAnnotationSize(a)
		lbl := a.Data.Title
		if lbl == "" {
			lbl = ClipDisplayText(strings.ReplaceAll(a.Data.Text, "\n", " "), 24)
		}
		out[a.ID] = ERRect{
			ID:     a.ID,
			Kind:   a.Type,
			Label:  lbl,
			X:      a.Position.X,
			Y:      a.Position.Y,
			Width:  w,
			Height: h,
		}
	}
	return out
}

// AnalyzeERDiagnostics 对完整画布快照执行几何碰撞、分组溢出、孤立表与主键完整性体检
func AnalyzeERDiagnostics(payload SavedERPayload, truncatedTables int, warnings, skipped []string) ERDiagnostics {
	diag := ERDiagnostics{
		TruncatedTables:  truncatedTables,
		IsolatedTables:   []string{},
		TablesWithoutPK:  []string{},
		Overlaps:         []EROverlapIssue{},
		GroupOverflows:   []ERGroupOverflowIssue{},
		Warnings:         warnings,
		Skipped:          skipped,
		NodeBounds:       []ERRect{},
		AnnotationBounds: []ERRect{},
	}
	if diag.Warnings == nil {
		diag.Warnings = []string{}
	}
	if diag.Skipped == nil {
		diag.Skipped = []string{}
	}

	rectByID := BuildElementRectMap(payload)
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)

	// 收集所有前景可碰撞元素（表卡片 + textNote + shapeBadge；groupZone 是背景容器不参与前景碰撞）
	fgRects := make([]ERRect, 0, len(payload.Nodes)+len(payload.Annotations))
	connected := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		connected[e.Source] = true
		connected[e.Target] = true
	}

	for _, n := range payload.Nodes {
		r := rectByID[n.ID]
		diag.NodeBounds = append(diag.NodeBounds, r)
		fgRects = append(fgRects, r)
		minX = math.Min(minX, r.X)
		minY = math.Min(minY, r.Y)
		maxX = math.Max(maxX, r.X+r.Width)
		maxY = math.Max(maxY, r.Y+r.Height)

		if !connected[n.ID] {
			diag.IsolatedTables = append(diag.IsolatedTables, n.ID)
		}
		hasPK := false
		for _, c := range n.Entity.Columns {
			if c.IsPrimaryKey {
				hasPK = true
				break
			}
		}
		if !hasPK {
			diag.TablesWithoutPK = append(diag.TablesWithoutPK, n.ID)
		}
	}

	for _, a := range payload.Annotations {
		r := rectByID[a.ID]
		diag.AnnotationBounds = append(diag.AnnotationBounds, r)
		minX = math.Min(minX, r.X)
		minY = math.Min(minY, r.Y)
		maxX = math.Max(maxX, r.X+r.Width)
		maxY = math.Max(maxY, r.Y+r.Height)
		if a.Type != "groupZone" {
			fgRects = append(fgRects, r)
		} else if len(a.Data.Members) > 0 {
			// 检测声明成员是否溢出分组框边界
			for _, m := range a.Data.Members {
				mr, ok := rectByID[m]
				if !ok {
					continue
				}
				if mr.X < r.X+4 || mr.Y < r.Y+28 || mr.X+mr.Width > r.X+r.Width-4 || mr.Y+mr.Height > r.Y+r.Height-4 {
					diag.GroupOverflows = append(diag.GroupOverflows, ERGroupOverflowIssue{
						GroupID:    a.ID,
						GroupTitle: a.Data.Title,
						MemberID:   m,
						Suggestion: fmt.Sprintf("可增大分组 %q 尺寸或对分组启用 auto_fit（移除显式宽高覆盖）", a.Data.Title),
					})
				}
			}
		}
	}

	if !math.IsInf(minX, 1) && !math.IsInf(maxX, -1) {
		diag.CanvasWidth = math.Round(maxX - minX)
		diag.CanvasHeight = math.Round(maxY - minY)
		if diag.CanvasHeight > 0 {
			diag.AspectRatio = math.Round((diag.CanvasWidth/diag.CanvasHeight)*100) / 100
		}
	}

	// 前景元素两两像素碰撞检测（最多报告前 25 对防止极端情况刷屏）
	for i := 0; i < len(fgRects) && len(diag.Overlaps) < 25; i++ {
		a := fgRects[i]
		for j := i + 1; j < len(fgRects) && len(diag.Overlaps) < 25; j++ {
			b := fgRects[j]
			ow := math.Min(a.X+a.Width, b.X+b.Width) - math.Max(a.X, b.X)
			oh := math.Min(a.Y+a.Height, b.Y+b.Height) - math.Max(a.Y, b.Y)
			if ow > 2 && oh > 2 {
				suggest := fmt.Sprintf("建议将 %s 向右移 %.0fpx（x=%.0f）或向下移 %.0fpx（y=%.0f）",
					b.ID, math.Ceil(ow+32), math.Round(a.X+a.Width+32), math.Ceil(oh+32), math.Round(a.Y+a.Height+32))
				diag.Overlaps = append(diag.Overlaps, EROverlapIssue{
					NodeA:         a.ID,
					NodeB:         b.ID,
					OverlapWidth:  math.Round(ow),
					OverlapHeight: math.Round(oh),
					Suggestion:    suggest,
				})
			}
		}
	}

	if truncatedTables > 0 {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("该模式表数量超过单次自省上限，已截断 %d 张表；可通过 introspect_tables 显式指定目标子集", truncatedTables))
	}
	if diag.AspectRatio > 4.5 || (diag.AspectRatio > 0 && diag.AspectRatio < 0.22) {
		diag.Warnings = append(diag.Warnings, fmt.Sprintf("画布宽高比 %.2f 较极端，建议切换 layout_mode=grid 或按业务域增加分组框", diag.AspectRatio))
	}

	return diag
}
