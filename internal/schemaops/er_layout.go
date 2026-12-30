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

// ERGroupBorderIssue 前景元素（表/枚举卡/便签/徽章）压住分组标题栏或骑墙跨压分组边框线的几何缺陷
type ERGroupBorderIssue struct {
	GroupID    string `json:"group_id"`
	GroupTitle string `json:"group_title"`
	ElementID  string `json:"element_id"`
	Kind       string `json:"kind"` // header_collision | border_crossing
	Suggestion string `json:"suggestion"`
}

// ERDiagnostics 创建/更新后反馈给 Agent 的全维度几何与模型质量体检报告
type ERDiagnostics struct {
	CanvasWidth           float64                `json:"canvas_width"`
	CanvasHeight          float64                `json:"canvas_height"`
	AspectRatio           float64                `json:"aspect_ratio"`
	TruncatedTables       int                    `json:"truncated_tables,omitempty"`
	IsolatedTables        []string               `json:"isolated_tables" nullable:"false"`
	TablesWithoutPK       []string               `json:"tables_without_pk" nullable:"false"`
	Overlaps              []EROverlapIssue       `json:"overlaps" nullable:"false"`
	GroupOverflows        []ERGroupOverflowIssue `json:"group_overflows" nullable:"false"`
	GroupHeaderCollisions []ERGroupBorderIssue   `json:"group_header_collisions" nullable:"false"`
	BorderCrossings       []ERGroupBorderIssue   `json:"border_crossings" nullable:"false"`
	Warnings              []string               `json:"warnings" nullable:"false"`
	Skipped               []string               `json:"skipped" nullable:"false"`
	NodeBounds            []ERRect               `json:"node_bounds" nullable:"false"`
	AnnotationBounds      []ERRect               `json:"annotation_bounds" nullable:"false"`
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

// WrapDisplayText 按 CJK 双宽感知与英文标识符边界优先策略将多行文本按 maxUnits 软折行，
// 既避免中文被生硬截断，又防止把 account_org_id / authVerifier 等英文标识符从中间劈断。
func WrapDisplayText(text string, maxUnits int) []string {
	if maxUnits < 4 {
		maxUnits = 4
	}
	rawLines := strings.Split(text, "\n")
	out := make([]string, 0, len(rawLines))
	for _, raw := range rawLines {
		if raw == "" {
			out = append(out, "")
			continue
		}
		if DisplayWidth(raw) <= maxUnits {
			out = append(out, raw)
			continue
		}
		runes := []rune(raw)
		n := len(runes)
		start := 0
		for start < n {
			curW := 0
			end := start
			for end < n {
				rw := 1
				if isWideRune(runes[end]) {
					rw = 2
				}
				if curW > 0 && curW+rw > maxUnits {
					break
				}
				curW += rw
				end++
			}
			if end >= n {
				out = append(out, strings.TrimSpace(string(runes[start:end])))
				break
			}
			// 若断行点正切在 ASCII 字母/数字/下划线单词中间，向前 14 个字符内寻找安全分隔符边界
			splitAt := end
			if isASCIIWordRune(runes[end-1]) && isASCIIWordRune(runes[end]) {
				best := -1
				backUnits := 0
				for k := end - 1; k > start && backUnits <= 14; k-- {
					r := runes[k]
					if isWideRune(r) {
						backUnits += 2
						// CJK 与 ASCII 边界可直接安全折行
						best = k + 1
						break
					}
					backUnits++
					if isPreferredWrapBreakRune(r) {
						best = k + 1
						break
					}
				}
				if best > start && best < end {
					splitAt = best
				}
			}
			seg := strings.TrimRight(string(runes[start:splitAt]), " \t")
			out = append(out, seg)
			start = splitAt
			for start < n && (runes[start] == ' ' || runes[start] == '\t') {
				start++
			}
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func isPreferredWrapBreakRune(r rune) bool {
	switch r {
	case ' ', '\t', '·', ',', '，', '；', ';', '、', '/', '|', '=', '(', '（', '-', ':':
		return true
	default:
		return false
	}
}

func isWideRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hangul, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		(r >= 0xFF00 && r <= 0xFFEF) ||
		(r >= 0x3000 && r <= 0x303F)
}

var boilerplateAuditColumns = map[string]bool{
	"is_del": true, "is_deleted": true, "del_flag": true, "deleted": true,
	"deleted_at": true, "delete_time": true, "delete_by": true, "deleted_by": true,
	"insert_time": true, "create_time": true, "created_at": true, "gmt_create": true,
	"update_time": true, "updated_at": true, "gmt_modified": true,
	"create_by": true, "created_by": true, "creator": true, "creator_id": true,
	"update_by": true, "updated_by": true, "updater": true, "updater_id": true,
	"operator": true, "operator_id": true,
	"version": true, "revision": true, "opt_lock": true,
}

// IsBoilerplateAuditColumn 判断列名是否属于常规审计/软删/乐观锁模板字段（大白话业务视图中可安全折叠，主键/外键/连线列绝不折叠）
func IsBoilerplateAuditColumn(colName string) bool {
	return boilerplateAuditColumns[strings.ToLower(strings.TrimSpace(colName))]
}

// BusinessDisplayLabel 提取中文/业务注释的主短句用于大白话视图展示，空注释时回退到物理名
func BusinessDisplayLabel(comment, fallback string) string {
	c := strings.TrimSpace(comment)
	if c == "" {
		return fallback
	}
	// 取首个句号/换行/分号前的主释义，保持卡片清爽易读
	for _, sep := range []string{"\n", "。", "；", ";"} {
		if idx := strings.Index(c, sep); idx > 0 {
			c = strings.TrimSpace(c[:idx])
		}
	}
	if c == "" {
		return fallback
	}
	return c
}

// VisibleEntityColumns 返回表卡片在当前视图模式（常规/仅关键列）下展示的列集合及被折叠列数
func VisibleEntityColumns(entity ERNode, compactColumns bool, linkedCols map[string]bool) ([]ERColumn, int) {
	vis, hid, _ := VisibleEntityColumnsForAudience(entity, compactColumns, "developer", linkedCols)
	return vis, hid
}

// VisibleEntityColumnsForAudience 按受众模式（developer / business）返回可见列、总隐藏列数及隐藏审计列数
func VisibleEntityColumnsForAudience(entity ERNode, compactColumns bool, audienceMode string, linkedCols map[string]bool) (visible []ERColumn, hiddenTotal int, hiddenAudit int) {
	isBusiness := strings.EqualFold(strings.TrimSpace(audienceMode), "business")
	sourceCols := entity.Columns
	if isBusiness {
		nonAudit := make([]ERColumn, 0, len(entity.Columns))
		for _, c := range entity.Columns {
			if !c.IsPrimaryKey && !c.IsForeignKey && !linkedCols[strings.ToLower(c.Name)] && IsBoilerplateAuditColumn(c.Name) {
				hiddenAudit++
				continue
			}
			nonAudit = append(nonAudit, c)
		}
		if len(nonAudit) > 0 {
			sourceCols = nonAudit
		} else {
			hiddenAudit = 0
		}
	}

	if !compactColumns {
		return sourceCols, hiddenAudit, hiddenAudit
	}
	filtered := make([]ERColumn, 0, len(sourceCols))
	for _, c := range sourceCols {
		// 业务大白话视图下，除 PK/FK/连线列外同步保留带安全语义徽标（密/盲/脱/定/键）的核心业务字段
		keepSemantic := isBusiness && len(c.SemanticTags) > 0
		if c.IsPrimaryKey || c.IsForeignKey || linkedCols[strings.ToLower(c.Name)] || keepSemantic {
			filtered = append(filtered, c)
		}
	}
	if len(filtered) == 0 && len(sourceCols) > 0 {
		limit := min(len(sourceCols), 4)
		filtered = sourceCols[:limit]
	}
	hidden := len(entity.Columns) - len(filtered)
	if hidden < 0 {
		hidden = 0
	}
	return filtered, hidden, hiddenAudit
}

// EstimateERCardSize 唯一权威的表卡片宽高估算函数（同时供排版引擎、碰撞检测与纯 Go SVG 共享，计入备注、业务模式与紧凑折叠提示行）
func EstimateERCardSize(node SavedERNode, opts SavedEROptions, linkedCols map[string]bool) (width float64, height float64, colY map[string]float64) {
	isBusiness := strings.EqualFold(strings.TrimSpace(opts.AudienceMode), "business")
	w := float64(node.Width)
	if w < 180 {
		if opts.ShowComments || isBusiness {
			w = defaultCardWidthComments
		} else {
			w = defaultCardWidthCompact
		}
	}
	colY = make(map[string]float64, len(node.Entity.Columns))
	if node.Collapsed {
		return w, 34, colY
	}
	visibleCols, hiddenCount, _ := VisibleEntityColumnsForAudience(node.Entity, opts.CompactColumns, opts.AudienceMode, linkedCols)
	curY := 34.0 // 卡片标题栏
	if isBusiness {
		// 业务大白话视图：表头显示中文业务名，紧跟 20px 物理表名副标签带，字段单行主显中文含义（25px）
		curY += 20.0
		for _, c := range visibleCols {
			colY[strings.ToLower(c.Name)] = curY + 12.5
			curY += 25.0
		}
	} else {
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
	}
	if hiddenCount > 0 {
		curY += 22.0 // 「已折叠 N 个普通/审计列」底部提示栏
	}
	if opts.ShowGuardrails {
		if gs := ExtractTableGuardrails(node.Entity); len(gs) > 0 {
			shown := min(len(gs), 2)
			curY += 18.0 + float64(shown)*15.0 + 4.0
		}
	}
	h := math.Max(52.0, curY+8.0)
	return w, h, colY
}

// computeEnumCardLayout 统一计算枚举字典卡的自适应宽度（[248, 380]）、每行最多 2 行的软折行结果与总高度，
// 确保布局包围盒 EstimateAnnotationSize 与 SVG/PNG 渲染 100% 几何一致。
func computeEnumCardLayout(a SavedERAnnotation) (width float64, height float64, rowLines [][]string) {
	w := float64(a.Width)
	// 若未显式指定宽度或仍为旧版默认 248px，根据当前标题/目标列/码值与中文说明自适应拓宽至 [248, 380]
	if w < 236 || w == 248 {
		estW := 248.0
		hdrUnits := DisplayWidth(defaultIfEmpty(a.Data.Title, "枚举字典")) + DisplayWidth(a.Data.TargetColumn)
		if hdrW := math.Ceil(float64(hdrUnits)*6.6 + 56.0); hdrW > estW {
			estW = hdrW
		}
		for _, it := range a.Data.EnumItems {
			codeU := min(DisplayWidth(it.Code), 24)
			lbl := it.Label
			if it.Note != "" {
				lbl += " · " + it.Note
			}
			lblU := min(DisplayWidth(lbl), 42)
			rowW := math.Ceil(float64(codeU)*6.6 + float64(lblU)*6.0 + 40.0)
			if rowW > estW {
				estW = rowW
			}
		}
		if estW > 380 {
			estW = 380
		}
		w = estW
	}

	availPx := math.Max(140.0, w-34.0)
	maxCodeUnits := max(10, int((availPx*0.44)/6.6))
	rowLines = make([][]string, len(a.Data.EnumItems))
	rowsH := 0.0
	for i, it := range a.Data.EnumItems {
		lbl := it.Label
		if it.Note != "" {
			lbl += " · " + it.Note
		}
		codeTxt := ClipDisplayText(it.Code, maxCodeUnits)
		usedCodePx := float64(DisplayWidth(codeTxt)) * 6.6
		remLblPx := math.Max(64.0, availPx-usedCodePx)
		maxLblUnits := max(8, int(remLblPx/6.0))
		wrapped := WrapDisplayText(lbl, maxLblUnits)
		if len(wrapped) == 0 {
			wrapped = []string{""}
		} else if len(wrapped) > 2 {
			wrapped = []string{wrapped[0], ClipDisplayText(strings.Join(wrapped[1:], ""), maxLblUnits)}
		}
		rowLines[i] = wrapped
		if len(wrapped) >= 2 {
			rowsH += 36.0
		} else {
			rowsH += 22.0
		}
	}
	if len(a.Data.EnumItems) == 0 {
		rowsH = 22.0
	}
	estH := 34.0 + rowsH + 10.0
	h := float64(a.Height)
	if h < estH {
		h = estH
	}
	return w, h, rowLines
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
		ew, eh, _ := computeEnumCardLayout(a)
		return ew, eh
	default: // textNote
		fs := 13.0
		switch strings.ToLower(strings.TrimSpace(a.Data.FontSize)) {
		case "sm":
			fs = 11
		case "lg":
			fs = 16
		case "xl":
			fs = 20
		}
		unitPx := fs * 0.56
		if unitPx < 6.8 {
			unitPx = 6.8
		}
		maxAutoW := 520.0
		if a.Data.Variant == "text" {
			// 画布大标题横幅允许自适应拓宽至 960px，避免中文标题被折行或省略号截断
			maxAutoW = 960.0
		}
		if w < 100 {
			maxLineUnits := 0
			for _, ln := range strings.Split(a.Data.Text, "\n") {
				if du := DisplayWidth(ln); du > maxLineUnits {
					maxLineUnits = du
				}
			}
			estW := math.Ceil(float64(maxLineUnits)*unitPx) + 28.0
			if estW < 240 {
				estW = 240
			}
			if estW > maxAutoW {
				estW = maxAutoW
			}
			w = estW
		}
		if h < 44 {
			maxUnitsPerLine := int(math.Floor((w - 24.0) / unitPx))
			if maxUnitsPerLine < 10 {
				maxUnitsPerLine = 10
			}
			wrapped := WrapDisplayText(a.Data.Text, maxUnitsPerLine)
			lineStep := fs + 5.5
			if lineStep < 18 {
				lineStep = 18
			}
			est := float64(len(wrapped))*lineStep + 26.0
			if a.Data.Variant == "text" {
				est = float64(len(wrapped))*lineStep + 18.0
			}
			if est < 52 {
				est = 52
			}
			h = math.Ceil(est)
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
		TruncatedTables:       truncatedTables,
		IsolatedTables:        []string{},
		TablesWithoutPK:       []string{},
		Overlaps:              []EROverlapIssue{},
		GroupOverflows:        []ERGroupOverflowIssue{},
		GroupHeaderCollisions: []ERGroupBorderIssue{},
		BorderCrossings:       []ERGroupBorderIssue{},
		Warnings:              warnings,
		Skipped:               skipped,
		NodeBounds:            []ERRect{},
		AnnotationBounds:      []ERRect{},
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
		if a.Type == "enumCard" && len(a.Data.EnumItems) == 0 {
			diag.Warnings = append(diag.Warnings, fmt.Sprintf("枚举字典卡 %q (%s) 的 enum_items 为空，可能因误覆盖或尚未填写码值导致渲染为空白卡", defaultIfEmpty(a.Data.Title, a.ID), a.ID))
		}
		if a.Type != "groupZone" {
			fgRects = append(fgRects, r)
		} else {
			if len(a.Data.Members) == 0 {
				diag.Warnings = append(diag.Warnings, fmt.Sprintf("分组框 %q (%s) 未关联任何 members 成员表", defaultIfEmpty(a.Data.Title, a.ID), a.ID))
			}
			// 检测窄分组框标题栏内左标题与右描述是否拥挤
			if strings.TrimSpace(a.Data.Description) != "" {
				titleX := 26.0
				if strings.EqualFold(a.Data.ZoneStyle, "lane") {
					titleX = 16.0
				}
				titlePx := float64(DisplayWidth(defaultIfEmpty(a.Data.Title, "业务分组"))) * 6.8
				remPx := r.Width - titleX - 12.0 - titlePx - 14.0
				if remPx < 72.0 {
					diag.Warnings = append(diag.Warnings, fmt.Sprintf("分组框 %q 宽度 (%.0fpx) 较窄，标题栏剩余 %.0fpx 不足展示右侧描述，SVG/PNG 导出时将自动隐藏右侧描述防撞字", defaultIfEmpty(a.Data.Title, a.ID), r.Width, math.Max(0, remPx)))
				}
			}
			if len(a.Data.Members) > 0 {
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

	// 前景元素与 groupZone 顶部 34px 标题栏压盖及四周边框骑墙跨压检测
	for _, a := range payload.Annotations {
		if a.Type != "groupZone" {
			continue
		}
		gr := rectByID[a.ID]
		headerRect := ERRect{ID: a.ID, X: gr.X, Y: gr.Y, Width: gr.Width, Height: 34}
		for _, fg := range fgRects {
			// 1. 顶部标题栏热区压盖检测（无论是否属于该组，任何前景元素都不应压住 34px 分组标题栏）
			how := math.Min(fg.X+fg.Width, headerRect.X+headerRect.Width) - math.Max(fg.X, headerRect.X)
			hoh := math.Min(fg.Y+fg.Height, headerRect.Y+headerRect.Height) - math.Max(fg.Y, headerRect.Y)
			if how > 2 && hoh > 2 && len(diag.GroupHeaderCollisions) < 25 {
				moveDown := math.Ceil((headerRect.Y + headerRect.Height + 10) - fg.Y)
				moveUp := math.Ceil((fg.Y + fg.Height) - (headerRect.Y - 12))
				diag.GroupHeaderCollisions = append(diag.GroupHeaderCollisions, ERGroupBorderIssue{
					GroupID:    a.ID,
					GroupTitle: a.Data.Title,
					ElementID:  fg.ID,
					Kind:       "header_collision",
					Suggestion: fmt.Sprintf("元素 %s 压住了分组 %q 的标题栏，建议下移 %.0fpx（y=%.0f）放入内容区，或上移 %.0fpx（y=%.0f）移出分组外",
						fg.ID, a.Data.Title, moveDown, math.Round(headerRect.Y+headerRect.Height+10), moveUp, math.Round(headerRect.Y-fg.Height-12)),
				})
				continue
			}

			// 2. 分组边框骑墙跨压检测：与分组框相交但既未完全内含也未完全外置
			ix := math.Min(fg.X+fg.Width, gr.X+gr.Width) - math.Max(fg.X, gr.X)
			iy := math.Min(fg.Y+fg.Height, gr.Y+gr.Height) - math.Max(fg.Y, gr.Y)
			if ix > 2 && iy > 2 {
				fullyInside := fg.X >= gr.X+4 && fg.Y >= gr.Y+30 &&
					fg.X+fg.Width <= gr.X+gr.Width-4 && fg.Y+fg.Height <= gr.Y+gr.Height-4
				if !fullyInside && len(diag.BorderCrossings) < 25 {
					diag.BorderCrossings = append(diag.BorderCrossings, ERGroupBorderIssue{
						GroupID:    a.ID,
						GroupTitle: a.Data.Title,
						ElementID:  fg.ID,
						Kind:       "border_crossing",
						Suggestion: fmt.Sprintf("元素 %s 骑墙跨压了分组 %q 边框（分组范围 x=[%.0f,%.0f], y=[%.0f,%.0f]），请完全收进分组内容区或完全移出边框 16px 外",
							fg.ID, a.Data.Title, gr.X, gr.X+gr.Width, gr.Y+36, gr.Y+gr.Height),
					})
				}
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

// PlaceAnnotationsCollisionFree 为附着型标注（enumCard / 带 attach_to 的便签）与无坐标自由标注执行 2D 零碰撞空位探测与分区归位：
// 1. 同表挂接多张枚举卡时，每确定一张立即动态累加到障碍物表，彻底杜绝多枚举卡叠在同一位置；
// 2. 探测候选位严格禁止误入非锚定表所属的其他 groupZone 包围盒（防跨业务域串门）；
// 3. 字段级 attach_to="table.col" 自动对齐到目标字段行 Y 坐标，连线最短最直；
// 4. 无坐标且无 attach_to 的自由大标题（variant="text"）自动置于画布顶部居中，自由便签/图形自动按多列瀑布排入底部空白带，根除 (0,0) 堆叠。
func PlaceAnnotationsCollisionFree(
	payload *SavedERPayload,
	pinnedAnnos map[string]bool,
	relPlaceAnno map[string]RelativePlacement,
	attachTargetByAnno map[string][2]string, // annoID -> [targetNodeID, targetCol]
	primaryDatabase, defaultSchema string,
	avoidOverlaps bool,
) {
	if payload == nil || len(payload.Annotations) == 0 {
		return
	}

	linkedByNode := CollectLinkedColumnsByNode(payload.Edges)
	obstacles := make([]ERRect, 0, len(payload.Nodes)+len(payload.Annotations))
	tableRectByID := make(map[string]ERRect, len(payload.Nodes))
	tableColYByID := make(map[string]map[string]float64, len(payload.Nodes))

	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	trackBounds := func(r ERRect) {
		minX = math.Min(minX, r.X)
		minY = math.Min(minY, r.Y)
		maxX = math.Max(maxX, r.X+r.Width)
		maxY = math.Max(maxY, r.Y+r.Height)
	}

	for _, n := range payload.Nodes {
		w, h, colY := EstimateERCardSize(n, payload.Options, linkedByNode[n.ID])
		r := ERRect{ID: n.ID, Kind: "table", Label: n.Entity.Table, X: n.Position.X, Y: n.Position.Y, Width: w, Height: h}
		obstacles = append(obstacles, r)
		tableRectByID[n.ID] = r
		tableColYByID[n.ID] = colY
		trackBounds(r)
	}

	// 记录所有 groupZone 包围盒及成员归属，用于防止附着枚举卡跨组串门
	type groupBox struct {
		id      string
		rect    ERRect
		members map[string]bool
	}
	var groups []groupBox
	for _, a := range payload.Annotations {
		w, h := EstimateAnnotationSize(a)
		r := ERRect{ID: a.ID, Kind: a.Type, X: a.Position.X, Y: a.Position.Y, Width: w, Height: h}
		if a.Type == "groupZone" {
			mSet := make(map[string]bool, len(a.Data.Members))
			for _, m := range a.Data.Members {
				mSet[m] = true
			}
			groups = append(groups, groupBox{id: a.ID, rect: r, members: mSet})
			if len(mSet) > 0 || pinnedAnnos[a.ID] {
				trackBounds(r)
			}
			continue
		}
		// 已显式指定绝对 Position（且非待解析相对定位）的标注直接作为固定障碍物保护
		_, hasRel := relPlaceAnno[a.ID]
		if pinnedAnnos[a.ID] && !hasRel {
			obstacles = append(obstacles, r)
			trackBounds(r)
		}
	}

	if math.IsInf(minX, 1) {
		minX, minY, maxX, maxY = 60, 60, 860, 420
	}

	rectsConflict := func(a, b ERRect, pad float64) bool {
		return a.X < b.X+b.Width+pad &&
			a.X+a.Width+pad > b.X &&
			a.Y < b.Y+b.Height+pad &&
			a.Y+a.Height+pad > b.Y
	}

	isSlotFree := func(cand ERRect, ownerTableID string) bool {
		for _, obs := range obstacles {
			if obs.ID == cand.ID {
				continue
			}
			if rectsConflict(cand, obs, 18) {
				return false
			}
		}
		// 对 groupZone 执行严格几何纪律：
		// - 非锚定表所属的外部业务域分组：严禁跨组误入（保持 14px 外边距）；
		// - 锚定表所属的同组 groupZone：强制执行「二选一不骑墙定律」——要么完全落入内容区（避开顶部 34px 标题栏 + 四边 10px 留白），要么完全置于分组框 16px 以外。
		for _, g := range groups {
			if ownerTableID != "" && g.members[ownerTableID] {
				fullyInside := cand.X >= g.rect.X+10 &&
					cand.Y >= g.rect.Y+36 &&
					cand.X+cand.Width <= g.rect.X+g.rect.Width-10 &&
					cand.Y+cand.Height <= g.rect.Y+g.rect.Height-10
				fullyOutside := !rectsConflict(cand, g.rect, 16)
				if !fullyInside && !fullyOutside {
					return false
				}
				continue
			}
			if rectsConflict(cand, g.rect, 14) {
				return false
			}
		}
		return true
	}

	resolver := func(raw string) string {
		id, _ := resolveAnyElementIDWithScope(*payload, primaryDatabase, defaultSchema, raw)
		return id
	}

	// 第一遍：放置所有带相对定位（place / attach_to）的标注
	for i := range payload.Annotations {
		a := &payload.Annotations[i]
		if a.Type == "groupZone" {
			continue
		}
		place, hasRel := relPlaceAnno[a.ID]
		if !hasRel {
			continue
		}
		selfW, selfH := EstimateAnnotationSize(*a)
		rectMap := BuildElementRectMap(*payload)
		basePos, okBase := ResolveRelativePosition(place, selfW, selfH, rectMap, resolver)
		if !okBase {
			basePos = ERPosition{X: math.Round(maxX + 48), Y: math.Round(minY)}
		}

		attachInfo := attachTargetByAnno[a.ID]
		targetNodeID := attachInfo[0]
		targetCol := strings.ToLower(strings.TrimSpace(attachInfo[1]))
		if targetNodeID == "" {
			targetNodeID = resolver(place.Near)
		}

		// 若绑定了具体列，将首选 Y 对齐到该字段行，使贝塞尔附着线最短且水平
		anchorY := basePos.Y
		if tRect, okT := tableRectByID[targetNodeID]; okT && targetCol != "" {
			if cy, okC := tableColYByID[targetNodeID][targetCol]; okC {
				aligned := math.Round(tRect.Y + cy - math.Min(28, selfH/3))
				if strings.EqualFold(place.Side, "right") || strings.EqualFold(place.Side, "left") || place.Side == "" {
					basePos.Y = aligned
					anchorY = aligned
				}
			}
		}

		chosen := basePos
		if avoidOverlaps {
			baseCand := ERRect{ID: a.ID, Kind: a.Type, X: basePos.X, Y: basePos.Y, Width: selfW, Height: selfH}
			if !isSlotFree(baseCand, targetNodeID) {
				var candidates []ERPosition
				gap := place.Gap
				if gap <= 0 {
					gap = 44
				}
				if tRect, okT := tableRectByID[targetNodeID]; okT {
					// 1. 紧邻目标表的四向候选位（优先对齐字段行 Y）
					candidates = append(candidates,
						ERPosition{X: math.Round(tRect.X + tRect.Width + gap), Y: anchorY},
						ERPosition{X: math.Round(tRect.X + tRect.Width + gap), Y: math.Round(tRect.Y)},
						ERPosition{X: math.Round(tRect.X), Y: math.Round(tRect.Y + tRect.Height + 36)},
						ERPosition{X: math.Round(tRect.X - gap - selfW), Y: anchorY},
						ERPosition{X: math.Round(tRect.X - gap - selfW), Y: math.Round(tRect.Y)},
						ERPosition{X: math.Round(tRect.X), Y: math.Round(tRect.Y - 36 - selfH)},
					)
					// 2. 若目标表在某个 groupZone 内，探测该 groupZone 的右/左/下外侧近邻空隙（既贴近本组又不撞组内邻表）
					for _, g := range groups {
						if g.members[targetNodeID] {
							gr := g.rect
							candidates = append(candidates,
								ERPosition{X: math.Round(gr.X + gr.Width + 32), Y: anchorY},
								ERPosition{X: math.Round(gr.X - 32 - selfW), Y: anchorY},
								ERPosition{X: math.Round(tRect.X), Y: math.Round(gr.Y + gr.Height + 28)},
							)
						}
					}
					// 3. 围绕首选点向外螺旋步进扫描（保证 100% 必能找到 0 碰撞空位）
					for ring := 1; ring <= 10; ring++ {
						stepX := float64(ring) * 140.0
						stepY := float64(ring) * 86.0
						for dyMul := -ring; dyMul <= ring; dyMul++ {
							y := math.Round(anchorY + float64(dyMul)*86.0)
							candidates = append(candidates,
								ERPosition{X: math.Round(tRect.X + tRect.Width + gap + stepX), Y: y},
								ERPosition{X: math.Round(tRect.X - gap - selfW - stepX), Y: y},
							)
						}
						candidates = append(candidates,
							ERPosition{X: math.Round(tRect.X), Y: math.Round(tRect.Y + tRect.Height + 36 + stepY)},
						)
					}
				} else {
					for ring := 1; ring <= 10; ring++ {
						candidates = append(candidates,
							ERPosition{X: math.Round(basePos.X + float64(ring)*160), Y: basePos.Y},
							ERPosition{X: basePos.X, Y: math.Round(basePos.Y + float64(ring)*110)},
						)
					}
				}

				bestScore := math.Inf(1)
				foundFree := false
				refCX := basePos.X + selfW/2
				refCY := anchorY + selfH/2
				if tRect, okT := tableRectByID[targetNodeID]; okT {
					refCX = tRect.X + tRect.Width/2
				}
				for _, pt := range candidates {
					cand := ERRect{ID: a.ID, Kind: a.Type, X: pt.X, Y: pt.Y, Width: selfW, Height: selfH}
					if !isSlotFree(cand, targetNodeID) {
						continue
					}
					dist := math.Abs((pt.X+selfW/2)-refCX) + math.Abs((pt.Y+selfH/2)-refCY)*1.15
					if dist < bestScore {
						bestScore = dist
						chosen = pt
						foundFree = true
					}
				}
				if !foundFree {
					chosen = ERPosition{X: math.Round(maxX + 56), Y: math.Round(minY)}
				}
			}
		}

		a.Position = chosen
		placedRect := ERRect{ID: a.ID, Kind: a.Type, X: chosen.X, Y: chosen.Y, Width: selfW, Height: selfH}
		obstacles = append(obstacles, placedRect)
		trackBounds(placedRect)
	}

	// 第二遍：将既无显式坐标、又无 attach_to/place 的自由标注从 (0,0) 分区归位
	var freeTitles []int
	var freeNotes []int
	for i := range payload.Annotations {
		a := &payload.Annotations[i]
		if a.Type == "groupZone" || pinnedAnnos[a.ID] {
			continue
		}
		if _, hasRel := relPlaceAnno[a.ID]; hasRel {
			continue
		}
		if a.Position.X == 0 && a.Position.Y == 0 {
			if a.Type == "textNote" && a.Data.Variant == "text" {
				freeTitles = append(freeTitles, i)
			} else {
				freeNotes = append(freeNotes, i)
			}
		} else {
			w, h := EstimateAnnotationSize(*a)
			r := ERRect{ID: a.ID, Kind: a.Type, X: a.Position.X, Y: a.Position.Y, Width: w, Height: h}
			obstacles = append(obstacles, r)
			trackBounds(r)
		}
	}

	// 2a. 自由大标题（variant="text"）置于画布正上方居中
	curTopY := minY - 28.0
	canvasCenterX := (minX + maxX) / 2.0
	for _, idx := range freeTitles {
		a := &payload.Annotations[idx]
		w, h := EstimateAnnotationSize(*a)
		curTopY -= h
		pos := ERPosition{
			X: math.Round(canvasCenterX - w/2.0),
			Y: math.Round(curTopY),
		}
		cand := ERRect{ID: a.ID, Kind: a.Type, X: pos.X, Y: pos.Y, Width: w, Height: h}
		for !isSlotFree(cand, "") {
			cand.Y -= 32
		}
		a.Position = ERPosition{X: cand.X, Y: cand.Y}
		curTopY = cand.Y - 20.0
		obstacles = append(obstacles, cand)
		trackBounds(cand)
	}

	// 2b. 自由便签 / 徽章 / 未附着枚举卡按多列紧凑瀑布排入画布底部空白带
	if len(freeNotes) > 0 {
		bandMaxRight := math.Max(maxX, minX+960.0)
		curX := minX
		curY := maxY + 56.0
		rowMaxH := 0.0
		for _, idx := range freeNotes {
			a := &payload.Annotations[idx]
			w, h := EstimateAnnotationSize(*a)
			if curX > minX && curX+w > bandMaxRight {
				curX = minX
				curY += rowMaxH + 32.0
				rowMaxH = 0
			}
			cand := ERRect{ID: a.ID, Kind: a.Type, X: math.Round(curX), Y: math.Round(curY), Width: w, Height: h}
			for !isSlotFree(cand, "") {
				cand.Y += 44.0
			}
			a.Position = ERPosition{X: cand.X, Y: cand.Y}
			obstacles = append(obstacles, cand)
			trackBounds(cand)
			if h > rowMaxH {
				rowMaxH = h
			}
			curX = cand.X + w + 36.0
		}
	}
}

// AutoFixOverlaps 最小扰动局部防重叠微调：在不打乱人工排好表骨架的前提下，
// 优先重算成员分组框、推开重叠的表卡片，并对碰撞/压标题/骑墙的标注（enumCard/textNote/shapeBadge）做局部螺旋空位归位。
func AutoFixOverlaps(payload *SavedERPayload, primaryDatabase, defaultSchema string) int {
	if payload == nil {
		return 0
	}
	moved := 0
	nodeIdxByID := make(map[string]int, len(payload.Nodes))
	for i, n := range payload.Nodes {
		nodeIdxByID[n.ID] = i
	}
	annoIdxByID := make(map[string]int, len(payload.Annotations))
	for i, a := range payload.Annotations {
		annoIdxByID[a.ID] = i
	}

	// 1. 先迭代推开彼此重叠的表卡片（含组内因大白话/防呆增高而纵向碰头的表），确保每张表落定后再算分组包框
	for pass := 0; pass < 12; pass++ {
		rectByID := BuildElementRectMap(*payload)
		passMoved := false
		for i := 0; i < len(payload.Nodes); i++ {
			for j := i + 1; j < len(payload.Nodes); j++ {
				ra := rectByID[payload.Nodes[i].ID]
				rb := rectByID[payload.Nodes[j].ID]
				ow := math.Min(ra.X+ra.Width, rb.X+rb.Width) - math.Max(ra.X, rb.X)
				oh := math.Min(ra.Y+ra.Height, rb.Y+rb.Height) - math.Max(ra.Y, rb.Y)
				if ow <= 2 || oh <= 2 {
					continue
				}
				// 选择相对偏下或偏右的那张表做最小幅度平移
				moverIdx := j
				fixedRect := ra
				moverRect := rb
				if rb.Y < ra.Y || (math.Abs(rb.Y-ra.Y) <= 10 && rb.X < ra.X) {
					moverIdx = i
					fixedRect = rb
					moverRect = ra
				}
				// 按较小推开距离选择向下或向右（注释/防呆增高场景优先向下推开保留列对齐）
				dy := math.Ceil((fixedRect.Y + fixedRect.Height + 28.0) - moverRect.Y)
				dx := math.Ceil((fixedRect.X + fixedRect.Width + 32.0) - moverRect.X)
				if dy <= dx*1.25 {
					payload.Nodes[moverIdx].Position.Y = math.Round(moverRect.Y + dy)
				} else {
					payload.Nodes[moverIdx].Position.X = math.Round(moverRect.X + dx)
				}
				moved++
				passMoved = true
				rectByID = BuildElementRectMap(*payload)
			}
		}
		if !passMoved {
			break
		}
	}

	// 2. 重算所有分组框包框，并对发生跨组压盖（含压住下方分组 36px 标题栏）的非嵌套分组做刚性整体下推
	AutoFitGroupZones(payload, nil)
	moved += separateOverlappingGroupZones(payload)
	AutoFitGroupZones(payload, nil)

	// 3. 收集所有发生碰撞、压标题栏或骑墙跨压的非 groupZone 标注，仅重排这些“问题标注”，保护其余未冲突标注
	diag := AnalyzeERDiagnostics(*payload, 0, nil, nil)
	offendingAnnos := make(map[string]bool)
	for _, ov := range diag.Overlaps {
		if idx, ok := annoIdxByID[ov.NodeA]; ok && payload.Annotations[idx].Type != "groupZone" {
			offendingAnnos[ov.NodeA] = true
		}
		if idx, ok := annoIdxByID[ov.NodeB]; ok && payload.Annotations[idx].Type != "groupZone" {
			offendingAnnos[ov.NodeB] = true
		}
	}
	for _, hc := range diag.GroupHeaderCollisions {
		if idx, ok := annoIdxByID[hc.ElementID]; ok && payload.Annotations[idx].Type != "groupZone" {
			offendingAnnos[hc.ElementID] = true
		}
	}
	for _, bc := range diag.BorderCrossings {
		if idx, ok := annoIdxByID[bc.ElementID]; ok && payload.Annotations[idx].Type != "groupZone" {
			offendingAnnos[bc.ElementID] = true
		}
	}

	if len(offendingAnnos) > 0 {
		pinnedAnnos := make(map[string]bool, len(payload.Annotations))
		relPlaceAnno := make(map[string]RelativePlacement)
		attachTargetByAnno := make(map[string][2]string)

		// 反查附着批注边
		attachedTableByAnno := make(map[string]string)
		for _, e := range payload.Edges {
			if e.Data.Origin != "annotation" {
				continue
			}
			if _, ok := nodeIdxByID[e.Target]; ok {
				attachedTableByAnno[e.Source] = e.Target
			} else if _, ok := nodeIdxByID[e.Source]; ok {
				attachedTableByAnno[e.Target] = e.Source
			}
		}

		for i := range payload.Annotations {
			a := &payload.Annotations[i]
			if a.Type == "groupZone" {
				continue
			}
			if !offendingAnnos[a.ID] {
				pinnedAnnos[a.ID] = true
				continue
			}
			moved++
			if tgtID, ok := attachedTableByAnno[a.ID]; ok {
				attachTargetByAnno[a.ID] = [2]string{tgtID, a.Data.TargetColumn}
				relPlaceAnno[a.ID] = RelativePlacement{Near: tgtID, Side: "right", Gap: 44}
			} else {
				a.Position = ERPosition{X: 0, Y: 0}
			}
		}
		PlaceAnnotationsCollisionFree(payload, pinnedAnnos, relPlaceAnno, attachTargetByAnno, primaryDatabase, defaultSchema, true)
		AutoFitGroupZones(payload, nil)
		// 标注重新归位后若撑大所属分组，再复核一次刚性分组防压盖，确保零 header_collision
		if extra := separateOverlappingGroupZones(payload); extra > 0 {
			moved += extra
			AutoFitGroupZones(payload, nil)
		}
	}

	return moved
}

// separateOverlappingGroupZones 检测彼此重叠的非嵌套分组框，将偏下分组连同其成员表及附着标注整体下推，避免组内卡片增高后压垮下方域。
func separateOverlappingGroupZones(payload *SavedERPayload) int {
	if payload == nil {
		return 0
	}
	var groupIdxs []int
	for i, a := range payload.Annotations {
		if a.Type == "groupZone" && len(a.Data.Members) > 0 {
			groupIdxs = append(groupIdxs, i)
		}
	}
	if len(groupIdxs) < 2 {
		return 0
	}

	nodeIdxByID := make(map[string]int, len(payload.Nodes))
	for i, n := range payload.Nodes {
		nodeIdxByID[n.ID] = i
	}
	annoIdxByID := make(map[string]int, len(payload.Annotations))
	for i, a := range payload.Annotations {
		annoIdxByID[a.ID] = i
	}
	// 建立表 -> 附着标注列表索引，整体平移分组时附着枚举卡/便签同步跟随
	attachedAnnosByTable := make(map[string][]int)
	for _, e := range payload.Edges {
		if e.Data.Origin != "annotation" {
			continue
		}
		if _, okT := nodeIdxByID[e.Target]; okT {
			if aIdx, okA := annoIdxByID[e.Source]; okA && payload.Annotations[aIdx].Type != "groupZone" {
				attachedAnnosByTable[e.Target] = append(attachedAnnosByTable[e.Target], aIdx)
			}
		} else if _, okS := nodeIdxByID[e.Source]; okS {
			if aIdx, okA := annoIdxByID[e.Target]; okA && payload.Annotations[aIdx].Type != "groupZone" {
				attachedAnnosByTable[e.Source] = append(attachedAnnosByTable[e.Source], aIdx)
			}
		}
	}

	memberSets := make(map[int]map[string]bool, len(groupIdxs))
	for _, gi := range groupIdxs {
		ms := make(map[string]bool, len(payload.Annotations[gi].Data.Members))
		for _, m := range payload.Annotations[gi].Data.Members {
			ms[m] = true
		}
		memberSets[gi] = ms
	}
	isSubsetMembers := func(sub, sup map[string]bool) bool {
		if len(sub) == 0 || len(sub) > len(sup) {
			return false
		}
		for k := range sub {
			if !sup[k] {
				return false
			}
		}
		return true
	}

	moved := 0
	for pass := 0; pass < 10; pass++ {
		AutoFitGroupZones(payload, nil)
		// 按分组顶部 Y 升序（同 Y 按 X）扫描，确保级联下推单向收敛
		sort.SliceStable(groupIdxs, func(i, j int) bool {
			ai, aj := payload.Annotations[groupIdxs[i]], payload.Annotations[groupIdxs[j]]
			if math.Abs(ai.Position.Y-aj.Position.Y) > 12 {
				return ai.Position.Y < aj.Position.Y
			}
			return ai.Position.X < aj.Position.X
		})
		passMoved := false
		for i := 0; i < len(groupIdxs); i++ {
			gi := groupIdxs[i]
			ga := payload.Annotations[gi]
			wa, ha := EstimateAnnotationSize(ga)
			for j := i + 1; j < len(groupIdxs); j++ {
				gj := groupIdxs[j]
				if isSubsetMembers(memberSets[gi], memberSets[gj]) || isSubsetMembers(memberSets[gj], memberSets[gi]) {
					continue
				}
				gb := payload.Annotations[gj]
				wb, hb := EstimateAnnotationSize(gb)
				ow := math.Min(ga.Position.X+wa, gb.Position.X+wb) - math.Max(ga.Position.X, gb.Position.X)
				oh := math.Min(ga.Position.Y+ha, gb.Position.Y+hb) - math.Max(ga.Position.Y, gb.Position.Y)
				if ow <= 4 || oh <= 4 {
					continue
				}
				// 预留 44px 跨组安全间距（彻底清空下方分组 36px 标题栏 + 视觉留白）
				dy := math.Ceil((ga.Position.Y + ha + 44.0) - gb.Position.Y)
				if dy <= 0 {
					continue
				}
				// 将下方分组 gj 的所有成员表与归属附着标注同步整体下推 dy
				shiftedNode := make(map[int]bool)
				shiftedAnno := make(map[int]bool)
				for _, mid := range gb.Data.Members {
					if ni, ok := nodeIdxByID[mid]; ok && !shiftedNode[ni] {
						payload.Nodes[ni].Position.Y = math.Round(payload.Nodes[ni].Position.Y + dy)
						shiftedNode[ni] = true
						for _, ai := range attachedAnnosByTable[mid] {
							if !shiftedAnno[ai] {
								payload.Annotations[ai].Position.Y = math.Round(payload.Annotations[ai].Position.Y + dy)
								shiftedAnno[ai] = true
							}
						}
					} else if ai, ok := annoIdxByID[mid]; ok && payload.Annotations[ai].Type != "groupZone" && !shiftedAnno[ai] {
						payload.Annotations[ai].Position.Y = math.Round(payload.Annotations[ai].Position.Y + dy)
						shiftedAnno[ai] = true
					}
				}
				payload.Annotations[gj].Position.Y = math.Round(gb.Position.Y + dy)
				moved++
				passMoved = true
				break
			}
			if passMoved {
				break
			}
		}
		if !passMoved {
			break
		}
	}
	return moved
}

// cloneSavedERPayloadForExport 深拷贝画布快照以供无副作用导出排版（绝不污染原持久化画布坐标）
func cloneSavedERPayloadForExport(p SavedERPayload) SavedERPayload {
	out := p
	out.Nodes = make([]SavedERNode, len(p.Nodes))
	copy(out.Nodes, p.Nodes)
	out.Edges = make([]SavedEREdge, len(p.Edges))
	copy(out.Edges, p.Edges)
	out.Annotations = make([]SavedERAnnotation, len(p.Annotations))
	for i, a := range p.Annotations {
		cp := a
		if len(a.Data.Members) > 0 {
			cp.Data.Members = append([]string(nil), a.Data.Members...)
		}
		if len(a.Data.EnumItems) > 0 {
			cp.Data.EnumItems = append([]EREnumItem(nil), a.Data.EnumItems...)
		}
		out.Annotations[i] = cp
	}
	return out
}

// PreparePayloadForVisualExport 将导出时的有效视图开关（audience_mode / show_guardrails / show_row_counts）同步写入临时画布副本，
// 确保 SVG 渲染与 visual_audit 碰撞检测严格共用同一卡片高度基准；当业务视图展开安全列或防呆红线导致卡片增高发生压盖时，
// 自动在副本上做零副作用局部下推（不改动主画布保存坐标）。
func PreparePayloadForVisualExport(
	payload SavedERPayload,
	audienceMode string,
	showGuardrails, showRowCounts bool,
	primaryDB, defaultSch string,
) SavedERPayload {
	out := cloneSavedERPayloadForExport(payload)
	effAud := strings.TrimSpace(audienceMode)
	if effAud != "" {
		out.Options.AudienceMode = effAud
	}
	if showGuardrails {
		out.Options.ShowGuardrails = true
	}
	if showRowCounts {
		out.Options.ShowRowCounts = true
	}
	isBusiness := strings.EqualFold(strings.TrimSpace(out.Options.AudienceMode), "business")
	if isBusiness || out.Options.ShowGuardrails {
		diag := AnalyzeERDiagnostics(out, 0, nil, nil)
		if len(diag.Overlaps) > 0 || len(diag.GroupOverflows) > 0 || len(diag.GroupHeaderCollisions) > 0 || len(diag.BorderCrossings) > 0 {
			AutoFixOverlaps(&out, primaryDB, defaultSch)
			for i := range out.Edges {
				OptimizeEdgeHandles(&out.Edges[i], out, "auto", "auto")
			}
		}
	}
	return out
}
