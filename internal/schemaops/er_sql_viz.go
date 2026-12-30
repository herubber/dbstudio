package schemaops

import (
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/storage"
)

// VisualizeSQLOnERRequest 将 SQL 语句及真实执行计划（EXPLAIN / EXPLAIN ANALYZE）叠加渲染到 ER 子图上的入参
type VisualizeSQLOnERRequest struct {
	DiagramID         string `json:"diagram_id"`
	SQL               string `json:"sql"`
	ConnID            string `json:"conn_id,omitempty"`       // 可选：留空自动沿用 ER 图绑定连接
	Database          string `json:"database,omitempty"`      // 可选：留空自动沿用 ER 图归属数据库
	Analyze           bool   `json:"analyze,omitempty"`       // 可选：是否执行内核只读事务包裹的真实 EXPLAIN ANALYZE
	TimeoutMs         int    `json:"timeout_ms,omitempty"`    // 默认 3000ms，上限 15000ms
	Format            string `json:"format,omitempty"`        // png(默认) | svg | json
	Theme             string `json:"theme,omitempty"`         // dark(默认) | light
	AudienceMode      string `json:"audience_mode,omitempty"` // developer(默认) | business
	OutputPath        string `json:"output_path,omitempty"`
	AllowLocalOutput  bool   `json:"-"`
	OmitInlineContent bool   `json:"-"`
	MaxPixelWidth     int    `json:"max_pixel_width,omitempty"`
}

// SQLERPathStep 执行计划/SQL 路径上的单步表扫描节点摘要
type SQLERPathStep struct {
	Order         int     `json:"order"`
	NodeID        string  `json:"node_id,omitempty"`
	Table         string  `json:"table"`
	Operation     string  `json:"operation"`
	IndexName     string  `json:"index_name,omitempty"`
	EstimatedRows int64   `json:"estimated_rows,omitempty"`
	ActualRows    int64   `json:"actual_rows,omitempty"`
	ActualTimeMs  float64 `json:"actual_time_ms,omitempty"`
	CostPct       float64 `json:"cost_pct,omitempty"`
	RiskLevel     string  `json:"risk_level"` // low(索引命中) | medium | high(全表扫高风险)
	Filter        string  `json:"filter,omitempty"`
}

// VisualizeSQLOnERResult SQL 路径叠加 ER 图分析结果与可视化导出产物
type VisualizeSQLOnERResult struct {
	DiagramID       string          `json:"diagram_id"`
	DiagramName     string          `json:"diagram_name"`
	Dialect         string          `json:"dialect"`
	ExplainExecuted bool            `json:"explain_executed"`
	Analyze         bool            `json:"analyze"`
	MatchedTables   []string        `json:"matched_tables" nullable:"false"`
	UnmatchedTables []string        `json:"unmatched_tables,omitempty"`
	HighRiskCount   int             `json:"high_risk_count"`
	PathSteps       []SQLERPathStep `json:"path_steps" nullable:"false"`
	Warnings        []string        `json:"warnings,omitempty"`
	Export          *ERExportResult `json:"export,omitempty"`
}

// VisualizeSQLOnER 提取 SQL 涉表与可选真实执行计划（PlanNode 树），将执行顺序 ①→②→③、命中索引与全表扫描高风险直接叠加渲染到 ER 切片图。
func (s *Service) VisualizeSQLOnER(
	ctx context.Context,
	req VisualizeSQLOnERRequest,
	access storage.ERDiagramAccessContext,
) (VisualizeSQLOnERResult, error) {
	if s.store == nil {
		return VisualizeSQLOnERResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	did := strings.TrimSpace(req.DiagramID)
	if did == "" {
		return VisualizeSQLOnERResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)
	}
	sqlText := strings.TrimSpace(req.SQL)
	if sqlText == "" {
		return VisualizeSQLOnERResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 sql", nil)
	}
	if strings.TrimSpace(req.OutputPath) != "" && !req.AllowLocalOutput {
		return VisualizeSQLOnERResult{}, core.NewError(core.CodeForbidden, "当前上下文禁止将导出产物写入服务端本地路径 output_path", nil)
	}

	rec, err := s.store.GetERDiagramForAccess(ctx, did, access)
	if err != nil {
		return VisualizeSQLOnERResult{}, err
	}
	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		return VisualizeSQLOnERResult{}, core.NewError(core.CodeInternal, err.Error(), err)
	}

	dial := core.DialectId(strings.TrimSpace(rec.Driver))
	if !dial.IsValid() {
		dial = core.DialectPostgres
	}
	if ok, reason := query.ValidateReadOnlySQL(dial, sqlText); !ok {
		return VisualizeSQLOnERResult{}, core.NewError(core.CodeForbidden, "visualize_sql_on_er 仅支持只读 SELECT/WITH 查询: "+reason, nil)
	}

	connID := strings.TrimSpace(req.ConnID)
	if connID == "" {
		connID = strings.TrimSpace(rec.ConnID)
	}
	dbName := strings.TrimSpace(req.Database)
	if dbName == "" {
		dbName = strings.TrimSpace(rec.Database)
	}

	res := VisualizeSQLOnERResult{
		DiagramID:     rec.ID,
		DiagramName:   rec.Name,
		Dialect:       string(dial),
		Analyze:       req.Analyze,
		MatchedTables: []string{},
		PathSteps:     []SQLERPathStep{},
	}

	// 1. 若连接可用且注入了 Explainer，优先执行内核只读 EXPLAIN / EXPLAIN ANALYZE
	var planRoot *SQLPlanNode
	if s.explainer != nil && connID != "" {
		canUseConn := true
		if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
			if _, ok := access.AllowedConnIDs[connID]; !ok {
				canUseConn = false
			}
		}
		if canUseConn {
			if okAcc, aErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll); aErr != nil || !okAcc {
				canUseConn = false
			}
		}
		if canUseConn {
			timeoutMs := req.TimeoutMs
			if timeoutMs <= 0 {
				timeoutMs = 3000
			}
			if timeoutMs > 15000 {
				timeoutMs = 15000
			}
			root, expDial, warns, expErr := s.explainer(ctx, connID, dbName, sqlText, req.Analyze, timeoutMs)
			if expErr == nil && root != nil {
				planRoot = root
				res.ExplainExecuted = true
				if strings.TrimSpace(expDial) != "" {
					res.Dialect = expDial
				}
				res.Warnings = append(res.Warnings, warns...)
			} else if expErr != nil {
				res.Warnings = append(res.Warnings, "在线 EXPLAIN 执行未成功（已自动降级为静态 SQL 表路径叠加）："+expErr.Error())
			}
		}
	}

	// 2. 从 PlanNode 树（后序：叶子扫描 -> 关联）或静态 SQL 表引用提取有序路径步骤
	rawSteps := make([]SQLERPathStep, 0)
	seenTblInPlan := make(map[string]bool)
	if planRoot != nil {
		var walk func(n *SQLPlanNode)
		walk = func(n *SQLPlanNode) {
			if n == nil {
				return
			}
			for i := range n.Children {
				walk(&n.Children[i])
			}
			rel := strings.TrimSpace(n.Relation)
			if rel == "" {
				return
			}
			risk := strings.ToLower(strings.TrimSpace(n.RiskLevel))
			op := defaultIfEmpty(n.Operation, "Table Scan")
			opLow := strings.ToLower(op)
			isSeqScan := strings.Contains(opLow, "seq scan") || strings.Contains(opLow, "full") || strings.Contains(opLow, "table scan")
			isTinyTable := (n.ActualRows > 0 && n.ActualRows <= 100) || (n.ActualRows == 0 && n.EstimatedRows > 0 && n.EstimatedRows <= 100)
			if isSeqScan && isTinyTable && n.IndexName == "" {
				// 1~100 行极小表优化器必然选择顺扫，降级为低风险避免误导业务/研发方
				risk = "low"
				if !strings.Contains(op, "小表") {
					op += " (小表)"
				}
			} else if risk == "" {
				if isSeqScan {
					if n.IndexName == "" {
						risk = "high"
					} else {
						risk = "medium"
					}
				} else if n.IndexName != "" || strings.Contains(opLow, "index") {
					risk = "low"
				} else {
					risk = "medium"
				}
			}
			seenTblInPlan[strings.ToLower(stripTableSchema(rel))] = true
			rawSteps = append(rawSteps, SQLERPathStep{
				Order:         len(rawSteps) + 1,
				Table:         rel,
				Operation:     op,
				IndexName:     strings.TrimSpace(n.IndexName),
				EstimatedRows: n.EstimatedRows,
				ActualRows:    n.ActualRows,
				ActualTimeMs:  n.ActualTimeMs,
				CostPct:       n.CostPct,
				RiskLevel:     risk,
				Filter:        strings.TrimSpace(n.Filter),
			})
		}
		walk(planRoot)
	}

	// 补全静态 SQL 中提取到但 PlanNode 未直接命名的表（如离线模式或 CTE/子查询）
	for _, ref := range query.ExtractTableRefs(dial, sqlText) {
		tbl := strings.TrimSpace(ref.Table)
		if tbl == "" {
			continue
		}
		if seenTblInPlan[strings.ToLower(tbl)] {
			continue
		}
		seenTblInPlan[strings.ToLower(tbl)] = true
		full := tbl
		if strings.TrimSpace(ref.Schema) != "" {
			full = strings.TrimSpace(ref.Schema) + "." + tbl
		}
		rawSteps = append(rawSteps, SQLERPathStep{
			Order:     len(rawSteps) + 1,
			Table:     full,
			Operation: "SQL Reference",
			RiskLevel: "low",
		})
	}

	// 3. 将路径表名映射到 ER 画布节点
	matchedNodeIDs := make(map[string]bool)
	stepByNodeID := make(map[string]SQLERPathStep)
	for i := range rawSteps {
		st := &rawSteps[i]
		nid, _ := resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, st.Table)
		if nid == "" {
			// 剥离 schema 再尝试一次
			nid, _ = resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, stripTableSchema(st.Table))
		}
		if nid != "" {
			st.NodeID = nid
			if !matchedNodeIDs[nid] {
				matchedNodeIDs[nid] = true
				res.MatchedTables = append(res.MatchedTables, nid)
				stepByNodeID[nid] = *st
			}
		} else {
			res.UnmatchedTables = append(res.UnmatchedTables, st.Table)
		}
		if st.RiskLevel == "high" {
			res.HighRiskCount++
		}
	}
	res.PathSteps = rawSteps

	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "png"
	}
	if format == "json" {
		return res, nil
	}

	if len(matchedNodeIDs) == 0 {
		res.Warnings = append(res.Warnings, "SQL 中涉及的表均未匹配到当前 ER 图节点，已跳过图像渲染。")
		return res, nil
	}

	// 4. 构建匹配子图快照并自动紧凑排布，渲染叠加执行计划徽标的 SVG / PNG
	sliced := sliceERPayloadForNodes(payload, matchedNodeIDs)
	effAud := strings.TrimSpace(req.AudienceMode)
	if effAud == "" {
		effAud = payload.Options.AudienceMode
	}
	svg := RenderSQLPathOnERSVG(rec, sliced, sqlText, res.PathSteps, stepByNodeID, req.Theme, effAud, res.ExplainExecuted)

	baseName := sanitizeFilenamePart(rec.Name)
	if baseName == "" {
		baseName = "er_diagram"
	}
	baseName += "_sql_path"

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

	if format == "svg" {
		raw := []byte(svg)
		saved, wErr := writeOptional(req.OutputPath, raw)
		if wErr != nil {
			return VisualizeSQLOnERResult{}, wErr
		}
		exp := &ERExportResult{
			DiagramID: rec.ID,
			Name:      rec.Name + " SQL 执行路径图",
			Format:    "svg",
			MimeType:  "image/svg+xml",
			Dialect:   res.Dialect,
			Filename:  baseName + ".svg",
			SizeBytes: len(raw),
			SHA256:    computeBytesSHA256(raw),
			Content:   svg,
			SavedPath: saved,
		}
		if req.OmitInlineContent && saved != "" {
			exp.Content = ""
			exp.ContentOmitted = true
		}
		res.Export = exp
		return res, nil
	}

	// 默认 format == "png"
	pngBytes, _, rErr := tryRasterizeSVGToPNG(svg, req.MaxPixelWidth)
	if rErr == nil && len(pngBytes) > 8 {
		saved, wErr := writeOptional(req.OutputPath, pngBytes)
		if wErr != nil {
			return VisualizeSQLOnERResult{}, wErr
		}
		exp := &ERExportResult{
			DiagramID:   rec.ID,
			Name:        rec.Name + " SQL 执行路径图",
			Format:      "png",
			MimeType:    "image/png",
			Dialect:     res.Dialect,
			Filename:    baseName + ".png",
			SizeBytes:   len(pngBytes),
			SHA256:      computeBytesSHA256(pngBytes),
			ImageBase64: base64.StdEncoding.EncodeToString(pngBytes),
			SavedPath:   saved,
		}
		res.Export = exp
		return res, nil
	}

	// 优雅降级为 SVG
	fallbackOut := strings.TrimSpace(req.OutputPath)
	if strings.HasSuffix(strings.ToLower(fallbackOut), ".png") {
		fallbackOut = fallbackOut[:len(fallbackOut)-4] + ".svg"
	}
	rawSVG := []byte(svg)
	saved, wErr := writeOptional(fallbackOut, rawSVG)
	if wErr != nil {
		return VisualizeSQLOnERResult{}, wErr
	}
	exp := &ERExportResult{
		DiagramID: rec.ID,
		Name:      rec.Name + " SQL 执行路径图",
		Format:    "svg",
		MimeType:  "image/svg+xml",
		Dialect:   res.Dialect,
		Filename:  baseName + ".svg",
		SizeBytes: len(rawSVG),
		SHA256:    computeBytesSHA256(rawSVG),
		Content:   svg,
		SavedPath: saved,
		Warnings:  []string{"宿主机未启用 SVG->PNG 栅格化工具，已优雅降级为矢量 SQL 路径 SVG。" + pngRasterizerInstallHint()},
	}
	if req.OmitInlineContent && saved != "" {
		exp.Content = ""
		exp.ContentOmitted = true
	}
	res.Export = exp
	return res, nil
}

func sliceERPayloadForNodes(payload SavedERPayload, targetNodeIDs map[string]bool) SavedERPayload {
	sliced := SavedERPayload{
		Version:     payload.Version,
		Options:     payload.Options,
		Nodes:       make([]SavedERNode, 0, len(targetNodeIDs)),
		Edges:       make([]SavedEREdge, 0),
		Annotations: make([]SavedERAnnotation, 0),
	}
	for _, n := range payload.Nodes {
		if targetNodeIDs[n.ID] {
			sliced.Nodes = append(sliced.Nodes, n)
		}
	}
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			continue
		}
		if targetNodeIDs[e.Source] && targetNodeIDs[e.Target] {
			sliced.Edges = append(sliced.Edges, e)
		}
	}
	ComputeAutoLayout(&sliced, "auto", nil)
	for i := range sliced.Edges {
		OptimizeEdgeHandles(&sliced.Edges[i], sliced, "auto", "auto")
	}
	return sliced
}

// RenderSQLPathOnERSVG 渲染叠加 SQL 执行序号 ①→②→③、索引命中/全表扫描风险徽标与路径连线的 ER 切片矢量图
func RenderSQLPathOnERSVG(
	rec storage.SavedERDiagram,
	sliced SavedERPayload,
	sqlText string,
	steps []SQLERPathStep,
	stepByNodeID map[string]SQLERPathStep,
	theme string,
	audienceMode string,
	explainExecuted bool,
) string {
	th := resolveSVGTheme(theme)
	isBusiness := strings.EqualFold(strings.TrimSpace(audienceMode), "business")
	effOpts := sliced.Options
	if isBusiness {
		effOpts.AudienceMode = "business"
	}

	// 按执行顺序水平排开（每行最多 3 张表），确保 ①→②→③ 视觉流向一目了然且上方留出 34px 遥测胶囊空间
	orderedNodes := append([]SavedERNode(nil), sliced.Nodes...)
	sort.SliceStable(orderedNodes, func(i, j int) bool {
		oi, okI := stepByNodeID[orderedNodes[i].ID]
		oj, okJ := stepByNodeID[orderedNodes[j].ID]
		if okI && okJ {
			return oi.Order < oj.Order
		}
		return orderedNodes[i].ID < orderedNodes[j].ID
	})

	linkedByNode := CollectLinkedColumnsByNode(sliced.Edges)
	const (
		outerPadX   = 56.0
		bannerH     = 92.0
		pillReserve = 42.0
		gapX        = 88.0
		gapY        = 76.0
	)
	type cardBox struct {
		node     SavedERNode
		row, col int
		x, y     float64
		w, h     float64
		cols     []ERColumn
		step     SQLERPathStep
	}
	boxes := make([]cardBox, 0, len(orderedNodes))
	boxByID := make(map[string]cardBox, len(orderedNodes))
	rowBottom := make(map[int]float64)
	perRow := min(3, max(1, len(orderedNodes)))
	curX := outerPadX
	curY := bannerH + pillReserve + 18.0
	rowMaxH := 0.0
	maxRight := 920.0

	for idx, n := range orderedNodes {
		rIdx := idx / perRow
		cIdx := idx % perRow
		if idx > 0 && cIdx == 0 {
			curX = outerPadX
			curY += rowMaxH + gapY + pillReserve
			rowMaxH = 0
		}
		st := stepByNodeID[n.ID]
		w, h, _ := EstimateERCardSize(n, effOpts, linkedByNode[n.ID])
		if w < 360 {
			w = 360
		}
		// 若顶部遥测胶囊文案较长（长索引名 + 行数 + 耗时），按需自适应拓宽卡片至最多 460px，彻底杜绝耗时截断
		pillPreview := formatSQLTelemetryPillText(st)
		if needW := math.Ceil(float64(DisplayWidth(pillPreview))*5.5 + 32.0); needW > w {
			w = math.Min(460.0, needW)
		}
		vis, _, _ := VisibleEntityColumnsForAudience(n.Entity, true, effOpts.AudienceMode, linkedByNode[n.ID])
		// SQL 路径图卡片限高防过长，重点展示 PK/FK/连线/安全语义列
		if len(vis) > 8 {
			vis = vis[:8]
		}
		h = math.Max(92.0, 56.0+float64(len(vis))*23.0+12.0)
		b := cardBox{
			node: n,
			row:  rIdx,
			col:  cIdx,
			x:    curX,
			y:    curY,
			w:    w,
			h:    h,
			cols: vis,
			step: st,
		}
		boxes = append(boxes, b)
		boxByID[n.ID] = b
		if curY+h > rowBottom[rIdx] {
			rowBottom[rIdx] = curY + h
		}
		if h > rowMaxH {
			rowMaxH = h
		}
		if curX+w > maxRight {
			maxRight = curX + w
		}
		curX += w + gapX
	}

	// 检测是否存在同行跨卡边，若存在为底部预留弧线通道防贴边裁切
	extraBottom := 46.0
	for _, e := range sliced.Edges {
		sb, ok1 := boxByID[e.Source]
		tb, ok2 := boxByID[e.Target]
		if ok1 && ok2 && sb.row == tb.row && absIntDelta(sb.col, tb.col) > 1 {
			extraBottom = 96.0
			break
		}
	}

	svgW := math.Ceil(maxRight + outerPadX)
	svgH := math.Ceil(curY + rowMaxH + extraBottom)
	esc := html.EscapeString

	riskColor := func(risk string) string {
		switch strings.ToLower(risk) {
		case "high":
			return "#ef4444"
		case "medium":
			return "#f59e0b"
		default:
			return "#10b981"
		}
	}

	var lines []string
	lines = append(lines,
		fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f">`, svgW, svgH, svgW, svgH),
		`<defs>`,
		`  <marker id="sql-arr-ok" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="#10b981"/></marker>`,
		`  <marker id="sql-arr-med" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="#f59e0b"/></marker>`,
		`  <marker id="sql-arr-risk" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="#ef4444"/></marker>`,
		`</defs>`,
		fmt.Sprintf(`<rect width="100%%" height="100%%" fill="%s"/>`, th.bg),
	)

	// 顶部 SQL 横幅与图例
	oneLineSQL := strings.Join(strings.Fields(sqlText), " ")
	modeTag := "静态 SQL 表路径"
	if explainExecuted {
		modeTag = "内核 EXPLAIN 真实路径"
	}
	lines = append(lines,
		fmt.Sprintf(`<rect x="%.0f" y="16" width="%.0f" height="72" rx="10" fill="%s" stroke="%s" stroke-width="1"/>`, outerPadX, svgW-outerPadX*2, th.headerFill, th.cardStroke),
		fmt.Sprintf(`<text x="%.0f" y="40" fill="%s" font-size="14" font-weight="700" font-family="%s">SQL 执行路径叠加视图（%s）· %s</text>`, outerPadX+16, th.titleText, svgFontSans, modeTag, esc(rec.Name)),
		fmt.Sprintf(`<text x="%.0f" y="61" fill="%s" font-size="10.5" font-family="%s">%s</text>`, outerPadX+16, th.subText, svgFontMono, esc(ClipDisplayText(oneLineSQL, int((svgW-outerPadX*2-32)/6.2)))),
		fmt.Sprintf(`<text x="%.0f" y="79" fill="%s" font-size="10" font-family="%s">图例：● 绿边=索引命中/小表低风险   ● 黄边=中等扫描开销   ● 红边=全表扫描高风险   ①→②=执行计划访问顺序</text>`, outerPadX+16, th.mutedText, svgFontSans),
	)

	// 渲染表间关联边（智能避让绕行：同行非相邻走底部弧线通道、同列跨行走左侧外廊绕过顶部遥测胶囊，彻底杜绝穿卡/穿徽章）
	underArcCountByRow := make(map[int]int)
	leftChanCount := 0
	for _, e := range sliced.Edges {
		sb, ok1 := boxByID[e.Source]
		tb, ok2 := boxByID[e.Target]
		if !ok1 || !ok2 || e.Source == e.Target {
			continue
		}
		col := "#10b981"
		marker := "url(#sql-arr-ok)"
		if sb.step.RiskLevel == "high" || tb.step.RiskLevel == "high" {
			col = "#ef4444"
			marker = "url(#sql-arr-risk)"
		} else if sb.step.RiskLevel == "medium" || tb.step.RiskLevel == "medium" {
			col = "#f59e0b"
			marker = "url(#sql-arr-med)"
		}

		var pathD string
		var mx, my float64
		if sb.row == tb.row && absIntDelta(sb.col, tb.col) > 1 {
			// 同行非相邻卡片（如 ③ → ①）：采用圆角正交 U 形下通道，严格位于本行最底端下方，数学上保证 100% 不穿中间高卡 ②
			arcIdx := underArcCountByRow[sb.row]
			underArcCountByRow[sb.row] = arcIdx + 1
			x1, y1 := sb.x+sb.w*0.5, sb.y+sb.h
			x2, y2 := tb.x+tb.w*0.5, tb.y+tb.h
			chanY := rowBottom[sb.row] + 26.0 + float64(arcIdx)*20.0
			r := 12.0
			dirX := 1.0
			if x2 < x1 {
				dirX = -1.0
			}
			pathD = fmt.Sprintf(
				"M %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f",
				x1, y1,
				x1, chanY-r,
				x1, chanY, x1+dirX*r, chanY,
				x2-dirX*r, chanY,
				x2, chanY, x2, chanY-r,
				x2, y2,
			)
			mx, my = (x1+x2)/2, chanY-4
		} else if sb.row != tb.row && sb.col == tb.col {
			// 同列跨行卡片（如 ④ → ①）：采用左侧外廊圆角正交 C 通道，彻底绕过卡片与顶部遥测胶囊
			leftChanCount++
			chX := math.Max(14.0, sb.x-24.0-float64(leftChanCount-1)*12.0)
			x1, y1 := sb.x, sb.y+sb.h*0.5
			x2, y2 := tb.x, tb.y+tb.h*0.5
			r := 12.0
			dirY := 1.0
			if y2 < y1 {
				dirY = -1.0
			}
			pathD = fmt.Sprintf(
				"M %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f",
				x1, y1,
				chX+r, y1,
				chX, y1, chX, y1+dirY*r,
				chX, y2-dirY*r,
				chX, y2, chX+r, y2,
				x2, y2,
			)
			mx, my = chX+16, (y1+y2)/2
		} else if sb.row != tb.row && absIntDelta(sb.col, tb.col) > 1 {
			// 跨行跨多列（如 ④ → ③）：经行间水平走廊正交折线绕行，避免斜穿中间列卡片或顶部遥测胶囊
			upperRow := min(sb.row, tb.row)
			corridorY := rowBottom[upperRow] + 24.0
			if sb.row > tb.row {
				// 从下方卡片朝向目标侧边微退入列间距走廊，再上行至行间走廊水平到达目标底边
				outX := sb.x + sb.w + 16.0
				x1 := sb.x + sb.w
				if tb.col < sb.col {
					x1 = sb.x
					outX = sb.x - 16.0
				}
				y1 := sb.y + sb.h*0.35
				x2, y2 := tb.x+tb.w*0.5, tb.y+tb.h
				pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f", x1, y1, outX, y1, outX, corridorY, x2, corridorY, x2, y2)
				mx, my = (outX+x2)/2, corridorY-5
			} else {
				// 从上方卡片底边下行至行间走廊，再水平到达下方卡片朝向侧边（避开下方卡片顶部遥测胶囊）
				x1, y1 := sb.x+sb.w*0.5, sb.y+sb.h
				inX := tb.x - 16.0
				x2 := tb.x
				if tb.col < sb.col {
					x2 = tb.x + tb.w
					inX = tb.x + tb.w + 16.0
				}
				y2 := tb.y + tb.h*0.35
				pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f", x1, y1, x1, corridorY, inX, corridorY, inX, y2, x2, y2)
				mx, my = (x1+inX)/2, corridorY-5
			}
		} else {
			// 同行相邻或跨行相邻列：走面对侧水平锚点 S 曲线
			x1, y1 := sb.x+sb.w, sb.y+sb.h*0.5
			x2, y2 := tb.x, tb.y+tb.h*0.5
			if sb.col > tb.col {
				x1, x2 = sb.x, tb.x+tb.w
			}
			cx1 := (x1 + x2) / 2
			pathD = fmt.Sprintf("M %.1f %.1f C %.1f %.1f, %.1f %.1f, %.1f %.1f", x1, y1, cx1, y1, cx1, y2, x2, y2)
			mx, my = (x1+x2)/2, (y1+y2)/2-7
		}

		lines = append(lines, fmt.Sprintf(`<path d="%s" fill="none" stroke="%s" stroke-width="2.0" marker-end="%s"/>`, pathD, col, marker))
		lbl := formatSVGEdgeLabel(e.Data, "compact")
		if lbl != "" {
			pillW := math.Max(28.0, float64(DisplayWidth(lbl))*5.8+12.0)
			lines = append(lines,
				fmt.Sprintf(`<rect x="%.1f" y="%.1f" width="%.1f" height="15" rx="4" fill="%s"/>`, mx-pillW/2, my-11.5, pillW, th.edgeLabelBg),
				fmt.Sprintf(`<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="10" font-weight="600" font-family="%s">%s</text>`, mx, my, col, svgFontMono, esc(lbl)),
			)
		}
	}

	// 渲染每张匹配表卡片 + 顶部扫描遥测胶囊 + 顺序圆标
	for _, b := range boxes {
		col := riskColor(b.step.RiskLevel)
		// 上方遥测状态胶囊（卡片已自适应拓宽至 360~460px，完整展示索引名、行数与毫秒耗时）
		pillText := formatSQLTelemetryPillText(b.step)
		pillY := b.y - 30.0
		lines = append(lines,
			fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, b.x, pillY),
			fmt.Sprintf(`  <rect width="%.0f" height="23" rx="11.5" fill="%s" fill-opacity="0.18" stroke="%s" stroke-width="1.2"/>`, b.w, col, col),
			fmt.Sprintf(`  <text x="12" y="15" fill="%s" font-size="10" font-weight="700" font-family="%s">%s</text>`, col, svgFontSans, esc(ClipDisplayText(pillText, max(40, int((b.w-20)/5.4))))),
			`</g>`,
		)

		// 表卡片本体
		title := b.node.Entity.Table
		sub := BusinessDisplayLabel(b.node.Entity.Comment, "")
		if isBusiness {
			title = BusinessDisplayLabel(b.node.Entity.Comment, b.node.Entity.Table)
			sub = b.node.Entity.Table
		}
		lines = append(lines,
			fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, b.x, b.y),
			fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="9" fill="%s" stroke="%s" stroke-width="2"/>`, b.w, b.h, th.cardFill, col),
			fmt.Sprintf(`  <rect width="%.0f" height="32" rx="9" fill="%s"/>`, b.w, th.headerFill),
			fmt.Sprintf(`  <circle cx="16" cy="16" r="10" fill="%s"/>`, col),
			fmt.Sprintf(`  <text x="16" y="20" text-anchor="middle" fill="#ffffff" font-size="11" font-weight="700" font-family="%s">%d</text>`, svgFontSans, max(1, b.step.Order)),
			fmt.Sprintf(`  <text x="32" y="20" fill="%s" font-size="12" font-weight="700" font-family="%s">%s</text>`, th.titleText, svgFontSans, esc(ClipDisplayText(title, int((b.w-42)/7.0)))),
		)
		cy := 36.0
		if sub != "" {
			lines = append(lines,
				fmt.Sprintf(`  <rect y="32" width="%.0f" height="20" fill="%s"/>`, b.w, th.commentBandFill),
				fmt.Sprintf(`  <text x="12" y="45" fill="%s" font-size="9.5" font-family="%s">%s</text>`, th.subText, svgFontSans, esc(ClipDisplayText(sub, int((b.w-24)/6.0)))),
			)
			cy += 20
		}
		leftMaxChars := max(26, int((b.w-24)*0.58/6.2))
		rightMaxChars := max(18, int((b.w-24)*0.40/5.8))
		for _, c := range b.cols {
			prefix := ""
			if c.IsPrimaryKey {
				prefix = "PK "
			} else if c.IsForeignKey {
				prefix = "FK "
			}
			leftTxt := prefix + c.Name
			leftFont := svgFontMono
			rightTxt := formatCompactDataTypeGo(c.DataType)
			if isBusiness {
				leftTxt = prefix + BusinessDisplayLabel(c.Comment, c.Name)
				leftFont = svgFontSans
				rightTxt = c.Name
			}
			lines = append(lines,
				fmt.Sprintf(`  <text x="12" y="%.0f" fill="%s" font-size="10.5" font-family="%s">%s</text>`, cy+15, th.colText, leftFont, esc(ClipDisplayText(leftTxt, leftMaxChars))),
				fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="9.5" font-family="%s">%s</text>`, b.w-10, cy+15, th.mutedText, svgFontMono, esc(ClipDisplayText(rightTxt, rightMaxChars))),
			)
			cy += 23
		}
		lines = append(lines, `</g>`)
	}

	lines = append(lines, `</svg>`)
	return strings.Join(lines, "\n")
}

func formatSQLTelemetryPillText(step SQLERPathStep) string {
	pillText := step.Operation
	if step.IndexName != "" {
		pillText += " [" + step.IndexName + "]"
	}
	if step.ActualRows > 0 {
		pillText += fmt.Sprintf(" · %d 行", step.ActualRows)
		if step.ActualTimeMs > 0 {
			pillText += fmt.Sprintf(" (%.2fms)", step.ActualTimeMs)
		}
	} else if step.EstimatedRows > 0 {
		pillText += fmt.Sprintf(" · ~%d 行", step.EstimatedRows)
	}
	if step.RiskLevel == "high" {
		pillText = "⚠ " + pillText
	}
	return pillText
}

func absIntDelta(a, b int) int {
	if a > b {
		return a - b
	}
	return b - a
}
