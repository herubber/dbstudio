package schemaops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	svgFontSans = "'PingFang SC','Noto Sans SC','Microsoft YaHei',system-ui,-apple-system,sans-serif"
	svgFontMono = "'JetBrains Mono','Fira Code',Consolas,'Courier New',monospace"
)

// ERVisualAudit ER 画布视觉与几何质量自检摘要（供多模态与纯文本 Agent 验收排版）
type ERVisualAudit struct {
	CanvasWidth           float64                `json:"canvas_width"`
	CanvasHeight          float64                `json:"canvas_height"`
	AspectRatio           float64                `json:"aspect_ratio"`
	TableCount            int                    `json:"table_count"`
	EdgeCount             int                    `json:"edge_count"`
	GroupCount            int                    `json:"group_count"`
	EnumCardCount         int                    `json:"enum_card_count"`
	Overlaps              []EROverlapIssue       `json:"overlaps" nullable:"false"`
	GroupOverflows        []ERGroupOverflowIssue `json:"group_overflows" nullable:"false"`
	GroupHeaderCollisions []ERGroupBorderIssue   `json:"group_header_collisions" nullable:"false"`
	BorderCrossings       []ERGroupBorderIssue   `json:"border_crossings" nullable:"false"`
	IsolatedTables        []string               `json:"isolated_tables" nullable:"false"`
	Rasterizer            string                 `json:"rasterizer,omitempty"`
	DegradedToSVG         bool                   `json:"degraded_to_svg,omitempty"`
}

// ERExportResult ER 图多格式导出结果
type ERExportResult struct {
	DiagramID                string         `json:"diagram_id,omitempty"`
	ScenarioID               string         `json:"scenario_id,omitempty"`
	ViewID                   string         `json:"view_id,omitempty"`
	Name                     string         `json:"name"`
	Format                   string         `json:"format" enum:"mermaid,svg,png,ddl,markdown,html,deck_html,xlsx,docx,storyboard_svg,storyboard_png,storyboard_gif"`
	MimeType                 string         `json:"mime_type,omitempty"`
	Dialect                  string         `json:"dialect,omitempty"`
	Filename                 string         `json:"filename"`
	SizeBytes                int            `json:"size_bytes,omitempty"`
	SHA256                   string         `json:"sha256,omitempty"`
	Content                  string         `json:"content"`
	ContentOmitted           bool           `json:"content_omitted,omitempty"`
	ImageBase64              string         `json:"image_base64,omitempty"`
	BinaryBase64             string         `json:"binary_base64,omitempty"` // 专用于 xlsx/docx 等非图像二进制文档导出（绝不混用 ImageBase64）
	SavedPath                string         `json:"saved_path,omitempty"`
	DownloadTicket           string         `json:"download_ticket,omitempty"`
	DownloadURL              string         `json:"download_url,omitempty"`
	DownloadCommand          string         `json:"download_command,omitempty"`
	DownloadExpiresInSeconds int64          `json:"download_expires_in_seconds,omitempty"`
	VisualAudit              *ERVisualAudit `json:"visual_audit,omitempty"`
	Statements               []string       `json:"statements,omitempty"` // format=ddl 时的独立语句数组
	Warnings                 []string       `json:"warnings,omitempty"`
}

// ExportERDiagramOptions ER 图导出参数
type ExportERDiagramOptions struct {
	Format             string               // mermaid | svg | png | ddl | markdown | html | deck_html | xlsx | docx | storyboard_svg | storyboard_png | storyboard_gif
	ZoomLevel          string               // table(默认，表级明细图) | domain(L0 领域鸟瞰总览图：折叠 groupZone 为业务域模块卡 + 聚合跨模块箭头)
	TargetDialect      core.DialectId       // format=ddl 时目标方言（留空使用图归属 driver，兜底 postgres）
	DDLScope           string               // draft_only(默认，仅导出草稿表+planned_fk) | all(全部表+外键)
	Theme              string               // svg/png/html/deck_html/storyboard 主题：dark(默认) | light
	AudienceMode       string               // developer(默认) | business(大白话业务视图：表头主显中文名，折叠通用审计列)
	ShowGuardrails     bool                 // 是否在表卡片中提炼渲染数据库防呆红线（CHECK / 部分唯一索引 / 不可变列）
	ShowRowCounts      bool                 // 是否在表头叠加真实数据体量与冷热分层角标（66.5万行·大表 / 1行·配置 / 只追加·审计）
	StepIndex          int                  // 可选（storyboard_svg / storyboard_png 生效，1-based）：仅导出单步全宽高清聚焦大图
	IncludeLegend      bool                 // svg/png/html 是否包含底部全语义矢量图例栏
	Scenarios          []storage.ERScenario // 可选：format=markdown/html/deck_html/docx/xlsx 或 scenario_id/view_id 切片时使用的业务场景与示例数据集
	ScenarioID         string               // 可选：单场景聚焦导出（支持场景 ID 或标题；仅保留关联表、内部边、附着枚举卡与交集分组框）
	ViewID             string               // 可选：按单模型专题子视图（Saved Lens）ID 或精确名称切片导出（与 ScenarioID 二选一）
	CompactSliceLayout *bool                // 可选：scenario_id/view_id 切片导出时是否自动紧凑重排（scenario_id 默认 true；view_id 无手调坐标默认 true，有手调坐标默认 false）
	OutputPath         string               // 可选：本地 stdio 模式落盘路径
	AllowLocalOutput   bool                 // 安全闸门：是否允许写本地 OutputPath
	OmitInlineContent  bool                 // 可选：已本地落盘后是否省略超大内联 content 以节省 Agent 上下文 Token
	IncludeVisualAudit bool                 // 是否附带几何与视觉自检报告
	MaxPixelWidth      int                  // format=png 时目标最大像素宽（默认 1800）
}

// SVGRenderOptions 后端纯矢量 SVG 渲染参数（同时供 MCP 导出、Web SVG 导出与前端 2x PNG 栅格化共用）
type SVGRenderOptions struct {
	Theme          string // dark(默认) | light
	AudienceMode   string // developer(默认) | business(大白话业务视图)
	ShowGuardrails bool
	ShowRowCounts  bool
	IncludeLegend  bool
}

// RenderERPayloadRequest 前端画布无状态实时渲染请求（零副作用，支持未保存与 dirty 画布导出最新产物）
type RenderERPayloadRequest struct {
	DiagramID          string               `json:"diagram_id,omitempty"`
	Name               string               `json:"name,omitempty"`
	Description        string               `json:"description,omitempty"`
	ConnName           string               `json:"conn_name,omitempty"`
	Database           string               `json:"database,omitempty"`
	Schema             string               `json:"schema,omitempty"`
	Driver             string               `json:"driver,omitempty"`
	Format             string               `json:"format" enum:"mermaid,svg,png,ddl,markdown,html,deck_html,xlsx,docx,storyboard_svg,storyboard_png,storyboard_gif"`
	ZoomLevel          string               `json:"zoom_level,omitempty" enum:"table,domain"`
	TargetDialect      string               `json:"target_dialect,omitempty"`
	DDLScope           string               `json:"ddl_scope,omitempty" enum:"draft_only,all"`
	Theme              string               `json:"theme,omitempty" enum:"dark,light"`
	AudienceMode       string               `json:"audience_mode,omitempty" enum:"developer,business"`
	ShowGuardrails     bool                 `json:"show_guardrails,omitempty"`
	ShowRowCounts      bool                 `json:"show_row_counts,omitempty"`
	StepIndex          int                  `json:"step_index,omitempty"`
	ScenarioID         string               `json:"scenario_id,omitempty"`
	IncludeLegend      bool                 `json:"include_legend,omitempty"`
	IncludeVisualAudit bool                 `json:"include_visual_audit,omitempty"`
	Scenarios          []storage.ERScenario `json:"scenarios,omitempty"`
	Payload            SavedERPayload       `json:"payload"`
}

// LayoutERPayloadRequest 前端画布无状态后端权威排布请求
type LayoutERPayloadRequest struct {
	Mode    string         `json:"mode,omitempty" enum:"auto,grid,manual"`
	Payload SavedERPayload `json:"payload"`
}

// LayoutERPayloadResult 后端权威排布结果（返回更新后坐标与几何体检报告）
type LayoutERPayloadResult struct {
	Payload     SavedERPayload `json:"payload"`
	Diagnostics ERDiagnostics  `json:"diagnostics"`
}

// PreviewERForeignKeyRequest 前端单条自定义连线预览/创建真实物理外键入参（走后端 DdlEmitter，彻底杜绝前端手拼 SQL）
type PreviewERForeignKeyRequest struct {
	SessionID    string         `json:"session_id"`
	SourceSchema string         `json:"source_schema,omitempty"`
	SourceTable  string         `json:"source_table"`
	TargetSchema string         `json:"target_schema,omitempty"`
	TargetTable  string         `json:"target_table"`
	ColumnPairs  []ERColumnPair `json:"column_pairs"`
	FKName       string         `json:"fk_name,omitempty"`
	OnDelete     string         `json:"on_delete,omitempty"`
	OnUpdate     string         `json:"on_update,omitempty"`
}

// ExportERDiagram 将已保存 ER 图导出为 Mermaid、纯 Go 离线矢量 SVG、47 方言权威 DDL 或架构设计 Markdown 文档
func ExportERDiagram(rec storage.SavedERDiagram, opts ExportERDiagramOptions) (ERExportResult, error) {
	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		return ERExportResult{}, core.NewError(core.CodeInternal, err.Error(), err)
	}
	res, err := renderERPayloadCore(rec, payload, opts)
	if err != nil {
		return ERExportResult{}, err
	}
	res.DiagramID = rec.ID
	return res, nil
}

// ExportERDiagramWithContext 结合服务会话在导出前按需从真库系统目录无锁回填表估算行数（reltuples / TABLE_ROWS），
// 让 show_row_counts=true 与 deck_html 对既有已保存 ER 图立即可见实时体量热力角标（零全表 COUNT(*) 扫描）。
func (s *Service) ExportERDiagramWithContext(
	ctx context.Context,
	rec storage.SavedERDiagram,
	opts ExportERDiagramOptions,
	access storage.ERDiagramAccessContext,
) (ERExportResult, error) {
	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		return ERExportResult{}, core.NewError(core.CodeInternal, err.Error(), err)
	}
	fmtLow := strings.ToLower(strings.TrimSpace(opts.Format))
	wantRows := opts.ShowRowCounts || payload.Options.ShowRowCounts || fmtLow == "deck_html"
	if wantRows && s != nil && s.sessions != nil && s.catalog != nil {
		missingAny := false
		for _, n := range payload.Nodes {
			if !n.Entity.IsDraft && n.Entity.EstimatedRows == nil {
				missingAny = true
				break
			}
		}
		if missingAny {
			_ = s.EnrichPayloadRowCounts(ctx, rec, &payload, access)
		}
	}
	res, err := renderERPayloadCore(rec, payload, opts)
	if err != nil {
		return ERExportResult{}, err
	}
	res.DiagramID = rec.ID
	return res, nil
}

// RenderERPayload 无状态直接渲染传入画布快照（Web 未保存/有未提交修改时也可实时导出最新 SVG/Mermaid/DDL/Markdown）
func RenderERPayload(req RenderERPayloadRequest) (ERExportResult, error) {
	p := req.Payload
	if p.Version <= 0 {
		p.Version = 1
	}
	if p.Nodes == nil {
		p.Nodes = []SavedERNode{}
	}
	if p.Edges == nil {
		p.Edges = []SavedEREdge{}
	}
	if p.Options.EdgeLabelMode == "" {
		p.Options.EdgeLabelMode = "compact"
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "er_diagram"
	}
	rec := storage.SavedERDiagram{
		SavedERDiagramSummary: storage.SavedERDiagramSummary{
			Name:        name,
			Description: strings.TrimSpace(req.Description),
			ConnName:    strings.TrimSpace(req.ConnName),
			Driver:      strings.TrimSpace(req.Driver),
			Database:    strings.TrimSpace(req.Database),
			Schema:      strings.TrimSpace(req.Schema),
		},
	}
	return renderERPayloadCore(rec, p, ExportERDiagramOptions{
		Format:             req.Format,
		ZoomLevel:          req.ZoomLevel,
		TargetDialect:      core.DialectId(strings.TrimSpace(req.TargetDialect)),
		DDLScope:           req.DDLScope,
		Theme:              req.Theme,
		AudienceMode:       req.AudienceMode,
		ShowGuardrails:     req.ShowGuardrails,
		ShowRowCounts:      req.ShowRowCounts,
		StepIndex:          req.StepIndex,
		ScenarioID:         req.ScenarioID,
		IncludeLegend:      req.IncludeLegend,
		Scenarios:          req.Scenarios,
		IncludeVisualAudit: req.IncludeVisualAudit,
	})
}

// LayoutERPayload 无状态执行后端权威混合排版 + 分组自动包框 + 2D 零碰撞标注探位 + 边锚点优化 + 几何体检
func LayoutERPayload(req LayoutERPayloadRequest) LayoutERPayloadResult {
	p := req.Payload
	if p.Version <= 0 {
		p.Version = 1
	}
	if p.Nodes == nil {
		p.Nodes = []SavedERNode{}
	}
	if p.Edges == nil {
		p.Edges = []SavedEREdge{}
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "auto"
	}
	ComputeAutoLayout(&p, mode, nil)
	AutoFitGroupZones(&p, nil)
	PlaceAnnotationsCollisionFree(&p, nil, nil, nil, "", "", true)
	AutoFitGroupZones(&p, nil)
	for i := range p.Edges {
		OptimizeEdgeHandles(&p.Edges[i], p, "auto", "auto")
	}
	diag := AnalyzeERDiagnostics(p, 0, nil, nil)
	return LayoutERPayloadResult{
		Payload:     p,
		Diagnostics: diag,
	}
}

var reGroupTableCountSuffix = regexp.MustCompile(`([(（]\s*)(\d+)(\s*(?:张)?表\s*[)）])`)

// adjustSlicedGroupTitle 当分组框在场景/子视图切片中仅包含部分成员表时，自动校正标题中形如 "(4 表)" / "（4张表）" 的数量显示
func adjustSlicedGroupTitle(title string, slicedCount, origCount int) string {
	if slicedCount <= 0 || slicedCount >= origCount || strings.TrimSpace(title) == "" {
		return title
	}
	return reGroupTableCountSuffix.ReplaceAllString(title, fmt.Sprintf("${1}%d${3}", slicedCount))
}

// SliceERPayloadForScenario 无副作用提取指定场景关联的局部子图（表、内部边、附着枚举卡/便签、成员求交后的分组框），
// 并在 compactLayout=true 时对 3~5 张核心表副本执行轻量紧凑排版，彻底消除从 30+ 表大图切片时的空白荒漠。
func SliceERPayloadForScenario(
	payload SavedERPayload,
	scenarios []storage.ERScenario,
	primaryDatabase, defaultSchema, scenarioIDOrTitle string,
	compactLayout bool,
) (SavedERPayload, []storage.ERScenario, *storage.ERScenario, error) {
	key := strings.TrimSpace(scenarioIDOrTitle)
	if key == "" {
		return payload, scenarios, nil, nil
	}
	var matched *storage.ERScenario
	for i := range scenarios {
		if strings.EqualFold(strings.TrimSpace(scenarios[i].ID), key) ||
			strings.EqualFold(strings.TrimSpace(scenarios[i].Title), key) {
			cp := scenarios[i]
			matched = &cp
			break
		}
	}
	if matched == nil {
		return SavedERPayload{}, nil, nil, core.NewError(core.CodeNotFound, fmt.Sprintf("未在当前 ER 图中找到指定场景 %q（可传 scenario_id 或精确标题）", key), nil)
	}

	targetNodeIDs := make(map[string]bool)
	addTableRef := func(raw string) {
		rawTrim := strings.TrimSpace(raw)
		if rawTrim == "" {
			return
		}
		if nid, _ := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, rawTrim); nid != "" {
			targetNodeIDs[nid] = true
		}
	}
	for _, b := range matched.Bindings {
		addTableRef(b.Target)
	}
	for _, ds := range matched.SampleDatasets {
		addTableRef(ds.Table)
	}
	for _, st := range matched.Steps {
		for _, ft := range st.FocusTables {
			addTableRef(ft)
		}
		for k := range st.FocusColumns {
			addTableRef(k)
		}
	}
	if len(targetNodeIDs) == 0 {
		return SavedERPayload{}, nil, nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("场景 %q 未绑定任何存在于当前画布中的数据表，无法切片导出", matched.Title), nil)
	}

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

	// 收集附着到目标表集合的一跳标注（enumCard / textNote / shapeBadge）
	attachedAnnoIDs := make(map[string]bool)
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			if targetNodeIDs[e.Source] {
				attachedAnnoIDs[e.Target] = true
			} else if targetNodeIDs[e.Target] {
				attachedAnnoIDs[e.Source] = true
			}
		}
	}
	for _, a := range payload.Annotations {
		if a.Type == "groupZone" {
			continue
		}
		if attachedAnnoIDs[a.ID] {
			sliced.Annotations = append(sliced.Annotations, a)
		}
	}

	// 保留目标表内部边 + 已纳入附着标注的引导边
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			if (targetNodeIDs[e.Source] && attachedAnnoIDs[e.Target]) ||
				(targetNodeIDs[e.Target] && attachedAnnoIDs[e.Source]) {
				sliced.Edges = append(sliced.Edges, e)
			}
			continue
		}
		if targetNodeIDs[e.Source] && targetNodeIDs[e.Target] {
			sliced.Edges = append(sliced.Edges, e)
		}
	}

	// 分组框取成员交集，空集剔除；非空集重置显式固定宽高以便重新贴合切片表集合
	for _, a := range payload.Annotations {
		if a.Type != "groupZone" {
			continue
		}
		var keptMembers []string
		for _, m := range a.Data.Members {
			if targetNodeIDs[m] {
				keptMembers = append(keptMembers, m)
			}
		}
		if len(keptMembers) == 0 {
			continue
		}
		cp := a
		cp.Data.Members = keptMembers
		cp.Data.Title = adjustSlicedGroupTitle(cp.Data.Title, len(keptMembers), len(a.Data.Members))
		cp.Width = 0
		cp.Height = 0
		sliced.Annotations = append(sliced.Annotations, cp)
	}

	if compactLayout {
		// 对切片副本跑轻量紧凑布局与防重叠标注探位
		ComputeAutoLayout(&sliced, "auto", nil)
		AutoFitGroupZones(&sliced, nil)
		attachTarget := make(map[string][2]string)
		relPlace := make(map[string]RelativePlacement)
		for _, a := range sliced.Annotations {
			if a.Type == "groupZone" {
				continue
			}
			var tgtNode string
			tgtCol := strings.TrimSpace(a.Data.TargetColumn)
			for _, e := range sliced.Edges {
				if e.Data.Origin == "annotation" && e.Source == a.ID && targetNodeIDs[e.Target] {
					tgtNode = e.Target
					break
				}
				if e.Data.Origin == "annotation" && e.Target == a.ID && targetNodeIDs[e.Source] {
					tgtNode = e.Source
					break
				}
			}
			if tgtNode != "" {
				attachTarget[a.ID] = [2]string{tgtNode, tgtCol}
				relPlace[a.ID] = RelativePlacement{Near: tgtNode, Side: "right", Gap: 44}
			}
		}
		PlaceAnnotationsCollisionFree(&sliced, nil, relPlace, attachTarget, primaryDatabase, defaultSchema, true)
		AutoFitGroupZones(&sliced, nil)
		for i := range sliced.Edges {
			OptimizeEdgeHandles(&sliced.Edges[i], sliced, "auto", "auto")
		}
	}

	return sliced, []storage.ERScenario{*matched}, matched, nil
}

// SliceERPayloadForView 无副作用提取指定专题子视图（Saved Lens）的可见表、附着标注、内部边与交集分组框，
// 并按子视图专属坐标 positions 渲染；当子视图未配置专属坐标时默认执行紧凑自动排版以消除空白带。
func SliceERPayloadForView(
	payload SavedERPayload,
	scenarios []storage.ERScenario,
	primaryDatabase, defaultSchema, viewIDOrName string,
	compactOverride *bool,
) (SavedERPayload, []storage.ERScenario, *SavedERView, error) {
	key := strings.TrimSpace(viewIDOrName)
	if key == "" {
		return payload, scenarios, nil, nil
	}
	var matched *SavedERView
	for i := range payload.Views {
		if strings.EqualFold(strings.TrimSpace(payload.Views[i].ID), key) ||
			strings.EqualFold(strings.TrimSpace(payload.Views[i].Name), key) {
			cp := payload.Views[i]
			matched = &cp
			break
		}
	}
	if matched == nil {
		return SavedERPayload{}, nil, nil, core.NewError(core.CodeNotFound, fmt.Sprintf("未在当前 ER 图中找到指定子视图 %q（可传 view_id 或精确视图名称）", key), nil)
	}

	visSet := make(map[string]bool, len(matched.VisibleNodeIDs))
	for _, id := range matched.VisibleNodeIDs {
		if t := strings.TrimSpace(id); t != "" {
			visSet[t] = true
		}
	}

	targetTableIDs := make(map[string]bool)
	sliced := SavedERPayload{
		Version:     payload.Version,
		Options:     payload.Options,
		Nodes:       make([]SavedERNode, 0, len(visSet)),
		Edges:       make([]SavedEREdge, 0),
		Annotations: make([]SavedERAnnotation, 0),
	}
	for _, n := range payload.Nodes {
		if !visSet[n.ID] {
			continue
		}
		cp := n
		if pos, ok := matched.Positions[n.ID]; ok {
			cp.Position = pos
		}
		sliced.Nodes = append(sliced.Nodes, cp)
		targetTableIDs[n.ID] = true
	}
	if len(sliced.Nodes) == 0 {
		return SavedERPayload{}, nil, nil, core.NewError(core.CodeBadRequest, fmt.Sprintf("子视图 %q 未包含任何存在于当前画布中的数据表，无法切片导出", matched.Name), nil)
	}

	// 纳入子视图显式勾选的非分组标注 + 附着在可见表上的一跳枚举卡/便签/徽章
	includedAnnoIDs := make(map[string]bool)
	for _, a := range payload.Annotations {
		if a.Type != "groupZone" && visSet[a.ID] {
			includedAnnoIDs[a.ID] = true
		}
	}
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			if targetTableIDs[e.Source] {
				includedAnnoIDs[e.Target] = true
			} else if targetTableIDs[e.Target] {
				includedAnnoIDs[e.Source] = true
			}
		}
	}
	for _, a := range payload.Annotations {
		if a.Type == "groupZone" {
			continue
		}
		if includedAnnoIDs[a.ID] {
			cp := a
			if pos, ok := matched.Positions[a.ID]; ok {
				cp.Position = pos
			}
			sliced.Annotations = append(sliced.Annotations, cp)
		}
	}

	// 保留两端均落在可见集合内的表关系边与附着批注边
	for _, e := range payload.Edges {
		if e.Data.Origin == "annotation" {
			if (targetTableIDs[e.Source] && includedAnnoIDs[e.Target]) ||
				(targetTableIDs[e.Target] && includedAnnoIDs[e.Source]) {
				sliced.Edges = append(sliced.Edges, e)
			}
			continue
		}
		if targetTableIDs[e.Source] && targetTableIDs[e.Target] {
			sliced.Edges = append(sliced.Edges, e)
		}
	}

	// 分组框取成员交集；仅保留交集非空的分组框
	hasCustomPos := len(matched.Positions) > 0
	shouldCompact := !hasCustomPos
	if compactOverride != nil {
		shouldCompact = *compactOverride
	}
	for _, a := range payload.Annotations {
		if a.Type != "groupZone" {
			continue
		}
		var keptMembers []string
		for _, m := range a.Data.Members {
			if targetTableIDs[m] || includedAnnoIDs[m] {
				keptMembers = append(keptMembers, m)
			}
		}
		if len(keptMembers) == 0 && !visSet[a.ID] {
			continue
		}
		cp := a
		cp.Data.Members = keptMembers
		cp.Data.Title = adjustSlicedGroupTitle(cp.Data.Title, len(keptMembers), len(a.Data.Members))
		if pos, ok := matched.Positions[a.ID]; ok {
			cp.Position = pos
		}
		if shouldCompact || len(keptMembers) < len(a.Data.Members) {
			cp.Width = 0
			cp.Height = 0
		}
		sliced.Annotations = append(sliced.Annotations, cp)
	}

	if shouldCompact {
		ComputeAutoLayout(&sliced, "auto", nil)
		AutoFitGroupZones(&sliced, nil)
		attachTarget := make(map[string][2]string)
		relPlace := make(map[string]RelativePlacement)
		for _, a := range sliced.Annotations {
			if a.Type == "groupZone" {
				continue
			}
			var tgtNode string
			tgtCol := strings.TrimSpace(a.Data.TargetColumn)
			for _, e := range sliced.Edges {
				if e.Data.Origin == "annotation" && e.Source == a.ID && targetTableIDs[e.Target] {
					tgtNode = e.Target
					break
				}
				if e.Data.Origin == "annotation" && e.Target == a.ID && targetTableIDs[e.Source] {
					tgtNode = e.Source
					break
				}
			}
			if tgtNode != "" {
				attachTarget[a.ID] = [2]string{tgtNode, tgtCol}
				relPlace[a.ID] = RelativePlacement{Near: tgtNode, Side: "right", Gap: 44}
			}
		}
		PlaceAnnotationsCollisionFree(&sliced, nil, relPlace, attachTarget, primaryDatabase, defaultSchema, true)
		AutoFitGroupZones(&sliced, nil)
		for i := range sliced.Edges {
			OptimizeEdgeHandles(&sliced.Edges[i], sliced, "auto", "auto")
		}
	} else {
		AutoFitGroupZones(&sliced, nil)
	}

	// 过滤关联业务场景：保留至少绑定了一张子视图可见表的场景，避免导出文档混入无关域用例
	var filteredScenarios []storage.ERScenario
	for _, sc := range scenarios {
		hit := false
		for _, b := range sc.Bindings {
			if nid, _ := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, b.Target); nid != "" && targetTableIDs[nid] {
				hit = true
				break
			}
		}
		if !hit {
			for _, ds := range sc.SampleDatasets {
				if nid, _ := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, ds.Table); nid != "" && targetTableIDs[nid] {
					hit = true
					break
				}
			}
		}
		if hit {
			filteredScenarios = append(filteredScenarios, sc)
		}
	}

	return sliced, filteredScenarios, matched, nil
}

func computeBytesSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func renderERPayloadCore(rec storage.SavedERDiagram, payload SavedERPayload, opts ExportERDiagramOptions) (ERExportResult, error) {
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "mermaid"
	}

	var slicedScenario *storage.ERScenario
	var slicedView *SavedERView
	hasScenarioSlice := strings.TrimSpace(opts.ScenarioID) != ""
	hasViewSlice := strings.TrimSpace(opts.ViewID) != ""
	if hasScenarioSlice && hasViewSlice {
		return ERExportResult{}, core.NewError(core.CodeBadRequest, "scenario_id 与 view_id 不能同时指定，请二选一", nil)
	}
	if hasScenarioSlice {
		compact := true
		if opts.CompactSliceLayout != nil {
			compact = *opts.CompactSliceLayout
		}
		var sErr error
		payload, opts.Scenarios, slicedScenario, sErr = SliceERPayloadForScenario(
			payload, opts.Scenarios, rec.Database, rec.Schema, opts.ScenarioID, compact,
		)
		if sErr != nil {
			return ERExportResult{}, sErr
		}
	} else if hasViewSlice {
		var vErr error
		payload, opts.Scenarios, slicedView, vErr = SliceERPayloadForView(
			payload, opts.Scenarios, rec.Database, rec.Schema, opts.ViewID, opts.CompactSliceLayout,
		)
		if vErr != nil {
			return ERExportResult{}, vErr
		}
	}

	baseName := sanitizeFilenamePart(rec.Name)
	if baseName == "" {
		baseName = "er_diagram"
	}
	if slicedScenario != nil {
		if part := sanitizeFilenamePart(slicedScenario.ID); part != "" {
			baseName += "_" + part
		}
	} else if slicedView != nil {
		if part := sanitizeFilenamePart(slicedView.Name); part != "" {
			baseName += "_" + part
		} else if part := sanitizeFilenamePart(slicedView.ID); part != "" {
			baseName += "_" + part
		}
	}
	if strings.TrimSpace(opts.OutputPath) != "" && !opts.AllowLocalOutput {
		return ERExportResult{}, core.NewError(core.CodeForbidden, "当前上下文禁止将导出产物写入服务端本地路径 output_path", nil)
	}

	finalizeResult := func(res ERExportResult, rawBytes []byte) ERExportResult {
		res.SizeBytes = len(rawBytes)
		res.SHA256 = computeBytesSHA256(rawBytes)
		if slicedScenario != nil {
			res.ScenarioID = slicedScenario.ID
		}
		if slicedView != nil {
			res.ViewID = slicedView.ID
		}
		if opts.OmitInlineContent && res.SavedPath != "" {
			res.Content = ""
			res.BinaryBase64 = ""
			res.ContentOmitted = true
		}
		return res
	}

	writeOptionalFile := func(targetPath string, data []byte) (string, error) {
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

	switch format {
	case "mermaid":
		mmd := RenderERMermaid(payload)
		raw := []byte(mmd)
		savedPath, err := writeOptionalFile(opts.OutputPath, raw)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:      rec.Name,
			Format:    "mermaid",
			MimeType:  "text/vnd.mermaid",
			Filename:  baseName + ".mmd",
			Content:   mmd,
			SavedPath: savedPath,
		}, raw), nil

	case "svg":
		var svg string
		var auditPayload SavedERPayload
		outBase := baseName
		if strings.EqualFold(strings.TrimSpace(opts.ZoomLevel), "domain") {
			svg = RenderERDomainOverviewSVG(rec, payload, SVGRenderOptions{
				Theme:          opts.Theme,
				AudienceMode:   opts.AudienceMode,
				ShowGuardrails: opts.ShowGuardrails,
				ShowRowCounts:  opts.ShowRowCounts,
				IncludeLegend:  opts.IncludeLegend,
			})
			auditPayload = payload
			outBase += "_domain"
		} else {
			renderPayload := PreparePayloadForVisualExport(payload, opts.AudienceMode, opts.ShowGuardrails, opts.ShowRowCounts, rec.Database, rec.Schema)
			svg = RenderERSVGWithOptions(renderPayload, SVGRenderOptions{
				Theme:          opts.Theme,
				AudienceMode:   opts.AudienceMode,
				ShowGuardrails: opts.ShowGuardrails,
				ShowRowCounts:  opts.ShowRowCounts,
				IncludeLegend:  opts.IncludeLegend,
			})
			auditPayload = renderPayload
		}
		raw := []byte(svg)
		savedPath, err := writeOptionalFile(opts.OutputPath, raw)
		if err != nil {
			return ERExportResult{}, err
		}
		var audit *ERVisualAudit
		if opts.IncludeVisualAudit {
			a := buildERVisualAudit(auditPayload, "svg", false)
			audit = &a
		}
		return finalizeResult(ERExportResult{
			Name:        rec.Name,
			Format:      "svg",
			MimeType:    "image/svg+xml",
			Filename:    outBase + ".svg",
			Content:     svg,
			SavedPath:   savedPath,
			VisualAudit: audit,
		}, raw), nil

	case "png":
		var svg string
		var auditPayload SavedERPayload
		outBase := baseName
		if strings.EqualFold(strings.TrimSpace(opts.ZoomLevel), "domain") {
			svg = RenderERDomainOverviewSVG(rec, payload, SVGRenderOptions{
				Theme:          opts.Theme,
				AudienceMode:   opts.AudienceMode,
				ShowGuardrails: opts.ShowGuardrails,
				ShowRowCounts:  opts.ShowRowCounts,
				IncludeLegend:  opts.IncludeLegend,
			})
			auditPayload = payload
			outBase += "_domain"
		} else {
			renderPayload := PreparePayloadForVisualExport(payload, opts.AudienceMode, opts.ShowGuardrails, opts.ShowRowCounts, rec.Database, rec.Schema)
			svg = RenderERSVGWithOptions(renderPayload, SVGRenderOptions{
				Theme:          opts.Theme,
				AudienceMode:   opts.AudienceMode,
				ShowGuardrails: opts.ShowGuardrails,
				ShowRowCounts:  opts.ShowRowCounts,
				IncludeLegend:  opts.IncludeLegend,
			})
			auditPayload = renderPayload
		}
		pngBytes, backend, rErr := tryRasterizeSVGToPNG(svg, opts.MaxPixelWidth)
		if rErr == nil && len(pngBytes) > 8 {
			savedPath, wErr := writeOptionalFile(opts.OutputPath, pngBytes)
			if wErr != nil {
				return ERExportResult{}, wErr
			}
			audit := buildERVisualAudit(auditPayload, backend, false)
			return finalizeResult(ERExportResult{
				Name:        rec.Name,
				Format:      "png",
				MimeType:    "image/png",
				Filename:    outBase + ".png",
				ImageBase64: base64.StdEncoding.EncodeToString(pngBytes),
				SavedPath:   savedPath,
				VisualAudit: &audit,
			}, pngBytes), nil
		}
		// 零 CGO 优雅降级：宿主机无任何光栅化工具时绝不抛错，退回矢量 SVG + 完整几何视觉自检报告
		fallbackOut := strings.TrimSpace(opts.OutputPath)
		if strings.HasSuffix(strings.ToLower(fallbackOut), ".png") {
			fallbackOut = fallbackOut[:len(fallbackOut)-4] + ".svg"
		}
		rawSVG := []byte(svg)
		savedPath, wErr := writeOptionalFile(fallbackOut, rawSVG)
		if wErr != nil {
			return ERExportResult{}, wErr
		}
		audit := buildERVisualAudit(auditPayload, "svg-fallback", true)
		reason := "未找到 resvg / rsvg-convert / 无头浏览器"
		if rErr != nil {
			reason = rErr.Error()
		}
		return finalizeResult(ERExportResult{
			Name:        rec.Name,
			Format:      "svg",
			MimeType:    "image/svg+xml",
			Filename:    outBase + ".svg",
			Content:     svg,
			SavedPath:   savedPath,
			VisualAudit: &audit,
			Warnings: []string{
				"宿主机未启用本地 SVG->PNG 栅格化环境（" + reason + "），已优雅降级为纯矢量 SVG 并附带完整几何视觉自检报告 visual_audit。" + pngRasterizerInstallHint(),
			},
		}, rawSVG), nil

	case "ddl":
		dial := opts.TargetDialect
		if dial == "" && rec.Driver != "" {
			dial = core.DialectId(rec.Driver)
		}
		if !dial.IsValid() {
			dial = core.DialectPostgres
		}
		scope := strings.ToLower(strings.TrimSpace(opts.DDLScope))
		if scope == "" {
			scope = "draft_only"
		}
		stmts, warns := RenderERDDL(payload, dial, scope)
		var content string
		var headerComments []string
		for _, w := range warns {
			if strings.HasPrefix(w, "已跳过") {
				headerComments = append(headerComments, "-- "+w)
			}
		}
		if len(stmts) > 0 {
			prefix := ""
			if len(headerComments) > 0 {
				prefix = strings.Join(headerComments, "\n") + "\n\n"
			}
			content = prefix + strings.Join(stmts, ";\n\n") + ";"
		} else {
			prefix := ""
			if len(headerComments) > 0 {
				prefix = strings.Join(headerComments, "\n") + "\n"
			}
			content = prefix + "-- 当前范围内无可导出的建表或规划外键 DDL（可将草稿表设为 is_draft 或将连线设为 planned_fk，或指定 ddl_scope=all）"
		}
		rawDDL := []byte(content)
		savedPath, err := writeOptionalFile(opts.OutputPath, rawDDL)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:       rec.Name,
			Format:     "ddl",
			MimeType:   "text/sql",
			Dialect:    string(dial),
			Filename:   baseName + "_" + string(dial) + ".sql",
			Content:    content,
			SavedPath:  savedPath,
			Statements: stmts,
			Warnings:   warns,
		}, rawDDL), nil

	case "markdown":
		md := RenderERDesignMarkdownWithScenarios(rec, payload, opts.Scenarios)
		rawMD := []byte(md)
		savedPath, err := writeOptionalFile(opts.OutputPath, rawMD)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:      rec.Name,
			Format:    "markdown",
			MimeType:  "text/markdown",
			Filename:  baseName + "_design.md",
			Content:   md,
			SavedPath: savedPath,
		}, rawMD), nil

	case "html":
		htmlDoc := RenderERInteractiveHTMLFull(rec, payload, opts.Scenarios, opts)
		rawHTML := []byte(htmlDoc)
		savedPath, err := writeOptionalFile(opts.OutputPath, rawHTML)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:      rec.Name,
			Format:    "html",
			MimeType:  "text/html; charset=utf-8",
			Filename:  baseName + "_interactive.html",
			Content:   htmlDoc,
			SavedPath: savedPath,
		}, rawHTML), nil

	case "deck_html":
		deckDoc := RenderERArchitectureDeckHTML(rec, payload, opts.Scenarios, opts)
		rawDeck := []byte(deckDoc)
		savedPath, err := writeOptionalFile(opts.OutputPath, rawDeck)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:      rec.Name + " 架构宣讲 Deck",
			Format:    "deck_html",
			MimeType:  "text/html; charset=utf-8",
			Filename:  baseName + "_architecture_deck.html",
			Content:   deckDoc,
			SavedPath: savedPath,
		}, rawDeck), nil

	case "storyboard_svg", "storyboard_png", "storyboard_gif":
		var targetSc *storage.ERScenario
		if slicedScenario != nil {
			targetSc = slicedScenario
		} else if len(opts.Scenarios) > 0 {
			cp := opts.Scenarios[0]
			targetSc = &cp
		}
		if targetSc == nil {
			return ERExportResult{}, core.NewError(core.CodeBadRequest, "导出分步故事板连环画 (storyboard_png / storyboard_svg / storyboard_gif) 需要该 ER 图至少包含 1 个业务场景用例（或通过 scenario_id 指定目标场景）", nil)
		}
		effAud := opts.AudienceMode
		if strings.TrimSpace(effAud) == "" {
			effAud = payload.Options.AudienceMode
		}
		if format == "storyboard_gif" {
			gifBytes, frameCnt, gErr := RenderERScenarioStoryboardGIF(rec, payload, *targetSc, opts.Theme, effAud, opts.MaxPixelWidth)
			if gErr == nil && len(gifBytes) > 16 {
				savedPath, wErr := writeOptionalFile(opts.OutputPath, gifBytes)
				if wErr != nil {
					return ERExportResult{}, wErr
				}
				return finalizeResult(ERExportResult{
					Name:         fmt.Sprintf("%s - %s (%d帧动图)", rec.Name, targetSc.Title, frameCnt),
					ScenarioID:   targetSc.ID,
					Format:       "storyboard_gif",
					MimeType:     "image/gif",
					Filename:     baseName + "_storyboard.gif",
					BinaryBase64: base64.StdEncoding.EncodeToString(gifBytes),
					SavedPath:    savedPath,
				}, gifBytes), nil
			}
			// 无光栅化工具时优雅降级为全步骤 SVG
			svg := RenderERScenarioStoryboardSVGWithOptions(rec, payload, *targetSc, StoryboardRenderOptions{
				Theme:        opts.Theme,
				AudienceMode: effAud,
			})
			fallbackOut := strings.TrimSpace(opts.OutputPath)
			if strings.HasSuffix(strings.ToLower(fallbackOut), ".gif") {
				fallbackOut = fallbackOut[:len(fallbackOut)-4] + ".svg"
			}
			rawSVG := []byte(svg)
			savedPath, wErr := writeOptionalFile(fallbackOut, rawSVG)
			if wErr != nil {
				return ERExportResult{}, wErr
			}
			return finalizeResult(ERExportResult{
				Name:       rec.Name + " - " + targetSc.Title,
				ScenarioID: targetSc.ID,
				Format:     "storyboard_svg",
				MimeType:   "image/svg+xml",
				Filename:   baseName + "_storyboard.svg",
				Content:    svg,
				SavedPath:  savedPath,
				Warnings:   []string{"宿主机未启用 SVG->PNG 栅格化工具，无法编码动态 GIF，已优雅降级为矢量故事板 SVG。" + pngRasterizerInstallHint()},
			}, rawSVG), nil
		}

		sbSuffix := "_storyboard"
		if opts.StepIndex > 0 {
			sbSuffix = fmt.Sprintf("_storyboard_step%d", opts.StepIndex)
		}
		svg := RenderERScenarioStoryboardSVGWithOptions(rec, payload, *targetSc, StoryboardRenderOptions{
			Theme:        opts.Theme,
			AudienceMode: effAud,
			StepIndex:    opts.StepIndex,
		})
		if format == "storyboard_svg" {
			raw := []byte(svg)
			savedPath, wErr := writeOptionalFile(opts.OutputPath, raw)
			if wErr != nil {
				return ERExportResult{}, wErr
			}
			return finalizeResult(ERExportResult{
				Name:       rec.Name + " - " + targetSc.Title,
				ScenarioID: targetSc.ID,
				Format:     "storyboard_svg",
				MimeType:   "image/svg+xml",
				Filename:   baseName + sbSuffix + ".svg",
				Content:    svg,
				SavedPath:  savedPath,
			}, raw), nil
		}
		maxW := opts.MaxPixelWidth
		if maxW <= 0 {
			maxW = 2000
		}
		pngBytes, _, rErr := tryRasterizeSVGToPNG(svg, maxW)
		if rErr == nil && len(pngBytes) > 8 {
			savedPath, wErr := writeOptionalFile(opts.OutputPath, pngBytes)
			if wErr != nil {
				return ERExportResult{}, wErr
			}
			return finalizeResult(ERExportResult{
				Name:        rec.Name + " - " + targetSc.Title,
				ScenarioID:  targetSc.ID,
				Format:      "storyboard_png",
				MimeType:    "image/png",
				Filename:    baseName + sbSuffix + ".png",
				ImageBase64: base64.StdEncoding.EncodeToString(pngBytes),
				SavedPath:   savedPath,
			}, pngBytes), nil
		}
		fallbackOut := strings.TrimSpace(opts.OutputPath)
		if strings.HasSuffix(strings.ToLower(fallbackOut), ".png") {
			fallbackOut = fallbackOut[:len(fallbackOut)-4] + ".svg"
		}
		rawSVG := []byte(svg)
		savedPath, wErr := writeOptionalFile(fallbackOut, rawSVG)
		if wErr != nil {
			return ERExportResult{}, wErr
		}
		return finalizeResult(ERExportResult{
			Name:       rec.Name + " - " + targetSc.Title,
			ScenarioID: targetSc.ID,
			Format:     "storyboard_svg",
			MimeType:   "image/svg+xml",
			Filename:   baseName + sbSuffix + ".svg",
			Content:    svg,
			SavedPath:  savedPath,
			Warnings:   []string{"宿主机未启用 SVG->PNG 栅格化工具，故事板已优雅降级为矢量 SVG。" + pngRasterizerInstallHint()},
		}, rawSVG), nil

	case "xlsx":
		rawXLSX, err := RenderERDataDictionaryXLSX(rec, payload, opts.Scenarios)
		if err != nil {
			return ERExportResult{}, err
		}
		savedPath, err := writeOptionalFile(opts.OutputPath, rawXLSX)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:         rec.Name,
			Format:       "xlsx",
			MimeType:     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
			Filename:     baseName + "_dictionary.xlsx",
			BinaryBase64: base64.StdEncoding.EncodeToString(rawXLSX),
			SavedPath:    savedPath,
		}, rawXLSX), nil

	case "docx":
		rawDOCX, err := RenderERArchitectureDOCX(rec, payload, opts.Scenarios)
		if err != nil {
			return ERExportResult{}, err
		}
		savedPath, err := writeOptionalFile(opts.OutputPath, rawDOCX)
		if err != nil {
			return ERExportResult{}, err
		}
		return finalizeResult(ERExportResult{
			Name:         rec.Name,
			Format:       "docx",
			MimeType:     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			Filename:     baseName + "_design.docx",
			BinaryBase64: base64.StdEncoding.EncodeToString(rawDOCX),
			SavedPath:    savedPath,
		}, rawDOCX), nil

	default:
		return ERExportResult{}, core.NewError(core.CodeBadRequest, "不支持的导出格式: "+format+"（支持 mermaid / svg / png / ddl / markdown / html / xlsx / docx / storyboard_svg / storyboard_png）", nil)
	}
}

// PreviewForeignKeyDDL 为指定表与字段映射通过权威 EmitAlterTable 生成物理外键 DDL（原生兼容 SQLite 整表重建与全部 47 方言）
func (s *Service) PreviewForeignKeyDDL(ctx context.Context, req PreviewERForeignKeyRequest) (DDLPlan, error) {
	if strings.TrimSpace(req.SourceTable) == "" || strings.TrimSpace(req.TargetTable) == "" {
		return DDLPlan{}, core.NewError(core.CodeBadRequest, "源表和目标表不能为空", nil)
	}
	var srcCols, tgtCols []string
	for _, p := range req.ColumnPairs {
		sc := strings.TrimSpace(p.SourceColumn)
		tc := strings.TrimSpace(p.TargetColumn)
		if sc != "" && tc != "" {
			srcCols = append(srcCols, sc)
			tgtCols = append(tgtCols, tc)
		}
	}
	if len(srcCols) == 0 {
		return DDLPlan{}, core.NewError(core.CodeBadRequest, "至少需要一对完整的源列与目标列映射", nil)
	}
	emitOpts, _, err := s.resolveEmitOptions(ctx, req.SessionID, core.QuoteAuto)
	if err != nil {
		return DDLPlan{}, err
	}
	before, err := s.catalog.IntrospectTable(ctx, req.SessionID, req.SourceSchema, req.SourceTable)
	if err != nil {
		return DDLPlan{}, err
	}
	fkName := strings.TrimSpace(req.FKName)
	if fkName == "" {
		fkName = fmt.Sprintf("fk_%s_%s", sanitizeIdentPart(req.SourceTable), sanitizeIdentPart(strings.Join(srcCols, "_")))
		if len(fkName) > 60 {
			fkName = fkName[:60]
		}
	}
	desired := *before
	desired.ForeignKeys = append(append([]catalog.ForeignKeyDef{}, before.ForeignKeys...), catalog.ForeignKeyDef{
		Name:       fkName,
		Columns:    srcCols,
		RefSchema:  strings.TrimSpace(req.TargetSchema),
		RefTable:   strings.TrimSpace(req.TargetTable),
		RefColumns: tgtCols,
		OnDelete:   strings.TrimSpace(req.OnDelete),
		OnUpdate:   strings.TrimSpace(req.OnUpdate),
	})
	return EmitAlterTable(*before, desired, emitOpts), nil
}

// RenderERDDL 严格遵守正向结构流水线（TableSchema -> EmitCreateTable/EmitAlterTable），绝不手拼 DDL
func RenderERDDL(payload SavedERPayload, dial core.DialectId, scope string) ([]string, []string) {
	nodeByID := make(map[string]ERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n.Entity
	}

	hasAnyDraft := false
	for _, n := range payload.Nodes {
		if n.Entity.IsDraft {
			hasAnyDraft = true
			break
		}
	}
	allTables := scope == "all" || !hasAnyDraft

	emitOpts := EmitOptions{
		Dialect:   dial,
		QuoteMode: core.QuoteAuto,
	}

	var stmts []string
	var warns []string
	var skippedExternal []string
	emittedTables := make(map[string]bool)

	ordered := topoSortERNodes(payload.Nodes, payload.Edges)
	for _, n := range ordered {
		// 外部库只读引用表严禁混入当前主库建表 DDL，防止污染目标库脚本
		if IsExternalRefNode(n.Entity) {
			skippedExternal = append(skippedExternal, n.Entity.Table)
			continue
		}
		if !allTables && !n.Entity.IsDraft {
			continue
		}
		ts := ERNodeToTableSchema(n.Entity, payload.Edges, nodeByID, true)
		plan := EmitCreateTable(ts, emitOpts)
		stmts = append(stmts, plan.Statements...)
		warns = append(warns, plan.Warnings...)
		emittedTables[n.ID] = true
	}

	if !allTables {
		bySrc := make(map[string][]SavedEREdge)
		for _, e := range payload.Edges {
			if e.Data.Origin == "custom" && strings.EqualFold(e.Data.RelationKind, "planned_fk") && !emittedTables[e.Source] {
				srcEnt, ok1 := nodeByID[e.Source]
				tgtEnt, ok2 := nodeByID[e.Target]
				if !ok1 || !ok2 || IsExternalRefNode(srcEnt) || IsExternalRefNode(tgtEnt) {
					continue
				}
				bySrc[e.Source] = append(bySrc[e.Source], e)
			}
		}
		srcIDs := make([]string, 0, len(bySrc))
		for sid := range bySrc {
			srcIDs = append(srcIDs, sid)
		}
		sort.Strings(srcIDs)
		for _, sid := range srcIDs {
			ent, ok := nodeByID[sid]
			if !ok {
				continue
			}
			beforeTS := ERNodeToTableSchema(ent, payload.Edges, nodeByID, false)
			afterTS := ERNodeToTableSchema(ent, payload.Edges, nodeByID, true)
			plan := EmitAlterTable(beforeTS, afterTS, emitOpts)
			stmts = append(stmts, plan.Statements...)
			warns = append(warns, plan.Warnings...)
		}
	}
	if len(skippedExternal) > 0 {
		warns = append(warns, fmt.Sprintf("已跳过 %d 张外部库只读引用表（不纳入主库 DDL）: %s", len(skippedExternal), strings.Join(skippedExternal, ", ")))
	}
	return stmts, warns
}

func topoSortERNodes(nodes []SavedERNode, edges []SavedEREdge) []SavedERNode {
	nodeMap := make(map[string]SavedERNode, len(nodes))
	inDeg := make(map[string]int, len(nodes))
	adj := make(map[string][]string, len(nodes))
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		nodeMap[n.ID] = n
		inDeg[n.ID] = 0
		ids = append(ids, n.ID)
	}
	for _, e := range edges {
		if e.Data.Origin == "annotation" || e.Source == e.Target {
			continue
		}
		if _, ok1 := nodeMap[e.Source]; !ok1 {
			continue
		}
		if _, ok2 := nodeMap[e.Target]; !ok2 {
			continue
		}
		adj[e.Target] = append(adj[e.Target], e.Source)
		inDeg[e.Source]++
	}
	sort.Strings(ids)
	visited := make(map[string]bool, len(nodes))
	out := make([]SavedERNode, 0, len(nodes))
	for len(out) < len(nodes) {
		var ready []string
		for _, id := range ids {
			if !visited[id] && inDeg[id] == 0 {
				ready = append(ready, id)
			}
		}
		if len(ready) == 0 {
			for _, id := range ids {
				if !visited[id] {
					ready = append(ready, id)
					break
				}
			}
		}
		for _, u := range ready {
			visited[u] = true
			out = append(out, nodeMap[u])
			for _, v := range adj[u] {
				inDeg[v]--
			}
		}
	}
	return out
}

// RenderERMermaid 导出标准 Mermaid erDiagram 源码（含实体列、PK/FK、注释与关系基数）
func RenderERMermaid(payload SavedERPayload) string {
	var b strings.Builder
	b.WriteString("erDiagram\n")

	cleanType := func(dt string) string {
		t := strings.TrimSpace(dt)
		if t == "" {
			return "string"
		}
		t = strings.ReplaceAll(t, " ", "_")
		t = strings.ReplaceAll(t, ",", "_")
		return t
	}
	cleanComment := func(c string) string {
		c = strings.ReplaceAll(strings.TrimSpace(c), `"`, `'`)
		c = strings.ReplaceAll(c, "\n", " ")
		return c
	}

	// 为全部节点预分配干净且无碰撞的 Mermaid 实体标识符（外来表优先用 <db>__<table>，碰撞时前置连接名）
	mmdIDByNode := make(map[string]string, len(payload.Nodes))
	usedMMD := make(map[string]int, len(payload.Nodes))
	for _, n := range payload.Nodes {
		var raw string
		if IsExternalRefNode(n.Entity) {
			parts := make([]string, 0, 3)
			if db := strings.TrimSpace(n.Entity.SourceDatabase); db != "" {
				parts = append(parts, db)
			}
			if sch := strings.TrimSpace(n.Entity.Schema); sch != "" {
				parts = append(parts, sch)
			}
			parts = append(parts, n.Entity.Table)
			raw = strings.Join(parts, "__")
			cand := sanitizeIdentPart(raw)
			if cand == "" {
				cand = "entity"
			}
			if usedMMD[strings.ToLower(cand)] > 0 && strings.TrimSpace(n.Entity.SourceConnName) != "" {
				cand = sanitizeIdentPart(strings.TrimSpace(n.Entity.SourceConnName) + "__" + raw)
			}
			low := strings.ToLower(cand)
			usedMMD[low]++
			if usedMMD[low] > 1 {
				cand = fmt.Sprintf("%s_%d", cand, usedMMD[low])
			}
			mmdIDByNode[n.ID] = cand
		} else {
			cand := sanitizeIdentPart(strings.ReplaceAll(n.ID, ".", "__"))
			if cand == "" {
				cand = "entity"
			}
			low := strings.ToLower(cand)
			usedMMD[low]++
			if usedMMD[low] > 1 {
				cand = fmt.Sprintf("%s_%d", cand, usedMMD[low])
			}
			mmdIDByNode[n.ID] = cand
		}
	}
	mmdID := func(id string) string {
		if v, ok := mmdIDByNode[id]; ok {
			return v
		}
		s := sanitizeIdentPart(strings.ReplaceAll(id, ".", "__"))
		if s == "" {
			return "entity"
		}
		return s
	}

	nodeMap := make(map[string]ERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeMap[n.ID] = n.Entity
		eid := mmdID(n.ID)
		tag := ""
		if n.Entity.IsDraft {
			tag = " [草稿]"
		} else if badge := FormatNodeSourceBadge(n.Entity, ""); badge != "" {
			tag = " [来源: " + badge + "]"
		}
		if n.Entity.Comment != "" || tag != "" {
			fmt.Fprintf(&b, "    %%%% %s%s %s\n", n.Entity.Table, tag, cleanComment(n.Entity.Comment))
		}
		fmt.Fprintf(&b, "    %s {\n", eid)
		for _, c := range n.Entity.Columns {
			var tags []string
			if c.IsPrimaryKey {
				tags = append(tags, "PK")
			}
			if c.IsForeignKey {
				tags = append(tags, "FK")
			}
			if c.Unique && !c.IsPrimaryKey {
				tags = append(tags, "UK")
			}
			tagStr := ""
			if len(tags) > 0 {
				tagStr = " " + strings.Join(tags, ",")
			}
			cmtStr := ""
			if c.Comment != "" {
				cmtStr = fmt.Sprintf(` "%s"`, cleanComment(c.Comment))
			}
			fmt.Fprintf(&b, "        %s %s%s%s\n", cleanType(c.DataType), sanitizeIdentPart(c.Name), tagStr, cmtStr)
		}
		b.WriteString("    }\n")
	}

	for _, e := range payload.Edges {
		srcEnt, ok1 := nodeMap[e.Source]
		_, ok2 := nodeMap[e.Target]
		if e.Data.Origin == "annotation" || !ok1 || !ok2 {
			continue
		}
		card := resolveEffectiveCardinality(e, srcEnt)
		relSym := "}o--||"
		switch card {
		case "1:1":
			relSym = "||--||"
		case "1:N":
			relSym = "||--o{"
		case "N:M":
			relSym = "}o--o{"
		}
		if e.Data.Origin == "custom" && !strings.EqualFold(e.Data.RelationKind, "planned_fk") {
			relSym = strings.ReplaceAll(relSym, "--", "..")
		}
		var labelParts []string
		if e.Data.Note != "" {
			labelParts = append(labelParts, cleanComment(e.Data.Note))
		}
		pairs := EdgeColumnPairs(e.Data)
		if len(pairs) > 0 {
			var ps []string
			for _, p := range pairs {
				ps = append(ps, fmt.Sprintf("%s->%s", p.SourceColumn, p.TargetColumn))
			}
			labelParts = append(labelParts, strings.Join(ps, ", "))
		}
		if e.Data.Origin == "fk" && len(labelParts) == 0 {
			labelParts = append(labelParts, "FK")
		} else if e.Data.Origin == "custom" && strings.EqualFold(e.Data.RelationKind, "planned_fk") {
			labelParts = append([]string{"[planned_fk]"}, labelParts...)
		}
		lbl := strings.Join(labelParts, " | ")
		if lbl == "" {
			lbl = "rel"
		}
		fmt.Fprintf(&b, "    %s %s %s : \"%s\"\n", mmdID(e.Source), relSym, mmdID(e.Target), lbl)
	}
	return b.String()
}

// RenderERDesignMarkdown 复用既有 RenderDictionaryMarkdown 产出完整架构设计说明文档（向后兼容入口）
func RenderERDesignMarkdown(rec storage.SavedERDiagram, payload SavedERPayload) string {
	return RenderERDesignMarkdownWithScenarios(rec, payload, nil)
}

// RenderERDesignMarkdownWithScenarios 产出包含分组、Mermaid、关系矩阵、枚举字典、业务场景用例与联动示例数据及全量数据字典的完整手册
func RenderERDesignMarkdownWithScenarios(rec storage.SavedERDiagram, payload SavedERPayload, scenarios []storage.ERScenario) string {
	var b strings.Builder
	stats := ComputeERStats(payload)

	fmt.Fprintf(&b, "# %s — ER 模型与数据设计文档\n\n", rec.Name)
	if rec.Description != "" {
		fmt.Fprintf(&b, "> %s\n\n", rec.Description)
	}
	var meta []string
	if rec.ConnName != "" {
		meta = append(meta, "连接: `"+rec.ConnName+"`")
	}
	if rec.Driver != "" {
		meta = append(meta, "方言: `"+rec.Driver+"`")
	}
	if rec.Database != "" {
		meta = append(meta, "数据库: `"+rec.Database+"`")
	}
	if rec.Schema != "" {
		meta = append(meta, "模式: `"+rec.Schema+"`")
	}
	meta = append(meta, fmt.Sprintf("表: %d（真实 %d / 草稿 %d）", stats.TotalTables, stats.RealTables, stats.DraftTables))
	meta = append(meta, fmt.Sprintf("关系: 物理外键 %d / 规划外键 %d / 业务弱关联 %d", stats.PhysicalFKs, stats.PlannedFKs, stats.LogicalRelations))
	if stats.EnumCards > 0 {
		meta = append(meta, fmt.Sprintf("枚举字典: %d", stats.EnumCards))
	}
	if len(scenarios) > 0 {
		meta = append(meta, fmt.Sprintf("场景用例: %d", len(scenarios)))
	}
	b.WriteString(strings.Join(meta, " | ") + "\n\n")

	var groups, enumCards, notes []SavedERAnnotation
	for _, a := range payload.Annotations {
		switch a.Type {
		case "groupZone":
			groups = append(groups, a)
		case "enumCard":
			enumCards = append(enumCards, a)
		default:
			notes = append(notes, a)
		}
	}

	// 1. 业务域分组说明
	if len(groups) > 0 {
		b.WriteString("## 业务域分组\n\n")
		for _, g := range groups {
			zoneTag := ""
			if g.Data.ZoneStyle == "lane" {
				zoneTag = " [分层泳道]"
			}
			fmt.Fprintf(&b, "- **%s**%s", g.Data.Title, zoneTag)
			if g.Data.Description != "" {
				fmt.Fprintf(&b, "：%s", g.Data.Description)
			}
			if len(g.Data.Members) > 0 {
				fmt.Fprintf(&b, "（包含：`%s`）", strings.Join(g.Data.Members, "`, `"))
			}
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}

	// 2. Mermaid 实体关系图
	b.WriteString("## ER 关系图（Mermaid）\n\n```mermaid\n")
	b.WriteString(RenderERMermaid(payload))
	b.WriteString("```\n\n")

	// 3. 关联关系总览
	nodeByID := make(map[string]ERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n.Entity
	}
	var tableEdges []SavedEREdge
	for _, e := range payload.Edges {
		if e.Data.Origin != "annotation" {
			tableEdges = append(tableEdges, e)
		}
	}
	if len(tableEdges) > 0 {
		b.WriteString("## 表间关系清单\n\n")
		b.WriteString("| 类型 | 源表 | 目标表 | 字段映射 | 基数 | 业务说明 / 约束 |\n")
		b.WriteString("|---|---|---|---|---|---|\n")
		for _, e := range tableEdges {
			kindLbl := "物理外键"
			if e.Data.Origin == "custom" {
				if strings.EqualFold(e.Data.RelationKind, "planned_fk") {
					kindLbl = "规划外键"
				} else {
					kindLbl = "业务弱关联"
				}
			}
			pairs := EdgeColumnPairs(e.Data)
			var pStrs []string
			for _, p := range pairs {
				pStrs = append(pStrs, fmt.Sprintf("`%s` → `%s`", p.SourceColumn, p.TargetColumn))
			}
			note := e.Data.Note
			if note == "" && e.Data.FKName != "" {
				note = e.Data.FKName
			}
			card := resolveEffectiveCardinality(e, nodeByID[e.Source])
			fmt.Fprintf(&b, "| %s | `%s` | `%s` | %s | %s | %s |\n",
				kindLbl, e.Source, e.Target, strings.Join(pStrs, "<br>"), card, escapeMarkdownCell(note))
		}
		b.WriteByte('\n')
	}

	// 4. 业务枚举与状态码字典（从画布 enumCard 自动汇总）
	if len(enumCards) > 0 {
		b.WriteString("## 业务枚举与状态码字典\n\n")
		for _, ec := range enumCards {
			title := defaultIfEmpty(ec.Data.Title, "枚举字典")
			if ec.Data.TargetColumn != "" {
				fmt.Fprintf(&b, "### %s（关联字段：`%s`）\n\n", title, ec.Data.TargetColumn)
			} else {
				fmt.Fprintf(&b, "### %s\n\n", title)
			}
			b.WriteString("| 码值 (Code) | 业务含义 (Label) | 备注 |\n")
			b.WriteString("|---|---|---|\n")
			for _, item := range ec.Data.EnumItems {
				fmt.Fprintf(&b, "| `%s` | %s | %s |\n",
					escapeMarkdownCell(item.Code),
					escapeMarkdownCell(item.Label),
					escapeMarkdownCell(item.Note))
			}
			b.WriteByte('\n')
		}
	}

	// 5. 设计批注与说明
	if len(notes) > 0 {
		b.WriteString("## 设计批注与说明\n\n")
		for _, a := range notes {
			txt := strings.TrimSpace(a.Data.Text)
			if txt == "" {
				continue
			}
			fmt.Fprintf(&b, "- %s\n", strings.ReplaceAll(txt, "\n", " / "))
		}
		b.WriteByte('\n')
	}

	// 5.5 业务场景与用例解析（含多对多绑定矩阵与联动结构化示例数据集）
	if len(scenarios) > 0 {
		renderScenariosMarkdownSection(&b, payload, rec.Database, rec.Schema, scenarios)
	}

	// 6. 复用既有 RenderDictionaryMarkdown 追加完整数据字典
	schemas := make([]catalog.TableSchema, 0, len(payload.Nodes))
	for _, n := range payload.Nodes {
		ts := ERNodeToTableSchema(n.Entity, payload.Edges, nodeByID, true)
		if n.Entity.IsDraft {
			if ts.Comment != "" {
				ts.Comment = "[设计草稿] " + ts.Comment
			} else {
				ts.Comment = "[设计草稿表]"
			}
		} else if badge := FormatNodeSourceBadge(n.Entity, rec.ConnID); badge != "" {
			prefix := "[外部引用: " + badge + "]"
			if ts.Comment != "" {
				ts.Comment = prefix + " " + ts.Comment
			} else {
				ts.Comment = prefix
			}
		}
		// 仅在 Markdown 数据字典展示中附加安全语义徽标标签，绝不影响 DDL COMMENT
		semByCol := make(map[string]string)
		for _, col := range n.Entity.Columns {
			if norm := NormalizeColumnSemanticTags(col.SemanticTags); len(norm) > 0 {
				var labels []string
				for _, code := range norm {
					if info, ok := ColumnSemanticTagMeta(code); ok {
						labels = append(labels, "["+info.Label+"]")
					}
				}
				if len(labels) > 0 {
					semByCol[strings.ToLower(col.Name)] = strings.Join(labels, "")
				}
			}
		}
		if len(semByCol) > 0 {
			for ci := range ts.Columns {
				if badge, ok := semByCol[strings.ToLower(ts.Columns[ci].Name)]; ok {
					if strings.TrimSpace(ts.Columns[ci].Comment) != "" {
						ts.Columns[ci].Comment = badge + " " + ts.Columns[ci].Comment
					} else {
						ts.Columns[ci].Comment = badge
					}
				}
			}
		}
		schemas = append(schemas, ts)
	}
	b.WriteString("---\n\n")
	b.WriteString(RenderDictionaryMarkdown(rec.Database, rec.Schema, schemas))
	return b.String()
}

// RenderERSVG 默认暗色无图例矢量 SVG 导出入口（向后兼容旧签名）
func RenderERSVG(payload SavedERPayload) string {
	return RenderERSVGWithOptions(payload, SVGRenderOptions{Theme: "dark", IncludeLegend: false})
}

type svgThemeColors struct {
	isLight         bool
	bg              string
	cardFill        string
	cardStroke      string
	headerFill      string
	draftHeaderFill string
	commentBandFill string
	titleText       string
	colText         string
	subText         string
	mutedText       string
	legendBg        string
	legendStroke    string
	edgeFK          string
	edgeCustom      string
	edgePlanned     string
	edgeAnno        string
	edgeLabelBg     string
}

func resolveSVGTheme(theme string) svgThemeColors {
	if strings.EqualFold(strings.TrimSpace(theme), "light") {
		return svgThemeColors{
			isLight:         true,
			bg:              "#f8fafc",
			cardFill:        "#ffffff",
			cardStroke:      "#cbd5e1",
			headerFill:      "#f1f5f9",
			draftHeaderFill: "#fef3c7",
			commentBandFill: "#f8fafc",
			titleText:       "#0f172a",
			colText:         "#1e293b",
			subText:         "#475569",
			mutedText:       "#64748b",
			legendBg:        "rgba(255,255,255,0.96)",
			legendStroke:    "#cbd5e1",
			edgeFK:          "#2563eb",
			edgeCustom:      "#9333ea",
			edgePlanned:     "#059669",
			edgeAnno:        "#0891b2",
			edgeLabelBg:     "rgba(255,255,255,0.92)",
		}
	}
	return svgThemeColors{
		isLight:         false,
		bg:              "#0d1117",
		cardFill:        "#161b22",
		cardStroke:      "#3d4a60",
		headerFill:      "#1e2530",
		draftHeaderFill: "#2a2315",
		commentBandFill: "#18202b",
		titleText:       "#e6edf3",
		colText:         "#c9d1d9",
		subText:         "#8b949e",
		mutedText:       "#64748b",
		legendBg:        "rgba(22,27,34,0.94)",
		legendStroke:    "#30363d",
		edgeFK:          "#60a5fa",
		edgeCustom:      "#a855f7",
		edgePlanned:     "#10b981",
		edgeAnno:        "#22d3ee",
		edgeLabelBg:     "rgba(13,17,23,0.90)",
	}
}

// RenderERSVGWithOptions 纯 Go 零依赖唯一权威矢量 SVG 渲染器：
// - 支持暗色/浅色双主题纯静态 Hex/RGBA、零 CSS 变量、离线中文字体栈（直接兼容离屏 Canvas 2x PNG 栅格化）
// - 支持 Crow's Foot 专业鸦足纯几何端点（不依赖 SVG2 属性）、双向批注连线、表头 8 色色标、枚举卡片、cylinder/queue/icon 与横向泳道
func RenderERSVGWithOptions(payload SavedERPayload, opts SVGRenderOptions) string {
	th := resolveSVGTheme(opts.Theme)
	if len(payload.Nodes) == 0 && len(payload.Annotations) == 0 {
		return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="480" height="140"><rect width="100%%" height="100%%" fill="%s"/><text x="24" y="76" fill="%s" font-size="13" font-family="%s">Empty ER Diagram</text></svg>`, th.bg, th.subText, svgFontSans)
	}

	linkedByNode := CollectLinkedColumnsByNode(payload.Edges)
	crowsFoot := strings.EqualFold(strings.TrimSpace(payload.Options.Notation), "crowsfoot")
	effAudience := strings.TrimSpace(opts.AudienceMode)
	if effAudience == "" {
		effAudience = strings.TrimSpace(payload.Options.AudienceMode)
	}
	isBusiness := strings.EqualFold(effAudience, "business")
	effOpts := payload.Options
	if isBusiness {
		effOpts.AudienceMode = "business"
	}
	if opts.ShowGuardrails {
		effOpts.ShowGuardrails = true
	}
	if opts.ShowRowCounts {
		effOpts.ShowRowCounts = true
	}

	type svgGeom struct {
		x, y, w, h      float64
		colY            map[string]float64
		visibleCols     []ERColumn
		hiddenCols      int
		hiddenAuditCols int
		isTable         bool
		entity          ERNode
	}
	geomMap := make(map[string]svgGeom, len(payload.Nodes)+len(payload.Annotations))

	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)

	multiSchema := false
	schemaSet := make(map[string]bool)
	for _, n := range payload.Nodes {
		if n.Entity.Schema != "" {
			schemaSet[strings.ToLower(n.Entity.Schema)] = true
		}
	}
	if len(schemaSet) > 1 {
		multiSchema = true
	}

	for _, n := range payload.Nodes {
		w, h, colY := EstimateERCardSize(n, effOpts, linkedByNode[n.ID])
		vis, hid, hidAudit := VisibleEntityColumnsForAudience(n.Entity, effOpts.CompactColumns, effOpts.AudienceMode, linkedByNode[n.ID])
		geomMap[n.ID] = svgGeom{
			x: n.Position.X, y: n.Position.Y, w: w, h: h,
			colY: colY, visibleCols: vis, hiddenCols: hid, hiddenAuditCols: hidAudit, isTable: true, entity: n.Entity,
		}
		minX = math.Min(minX, n.Position.X)
		minY = math.Min(minY, n.Position.Y)
		maxX = math.Max(maxX, n.Position.X+w)
		maxY = math.Max(maxY, n.Position.Y+h)
	}

	var groupAnnos, fgAnnos []SavedERAnnotation
	for _, a := range payload.Annotations {
		w, h := EstimateAnnotationSize(a)
		geomMap[a.ID] = svgGeom{x: a.Position.X, y: a.Position.Y, w: w, h: h}
		minX = math.Min(minX, a.Position.X)
		minY = math.Min(minY, a.Position.Y)
		maxX = math.Max(maxX, a.Position.X+w)
		maxY = math.Max(maxY, a.Position.Y+h)
		if a.Type == "groupZone" {
			groupAnnos = append(groupAnnos, a)
		} else {
			fgAnnos = append(fgAnnos, a)
		}
	}

	const pad = 48.0
	legendReserve := 0.0
	if opts.IncludeLegend {
		legendReserve = 52.0
	}
	shiftX := pad - minX
	shiftY := pad - minY
	svgW := math.Max(680, math.Ceil(maxX-minX+pad*2))
	svgH := math.Max(360, math.Ceil(maxY-minY+pad*2+legendReserve))

	esc := html.EscapeString
	var lines []string
	lines = append(lines,
		fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f">`, svgW, svgH, svgW, svgH),
		`<defs>`,
		fmt.Sprintf(`  <marker id="arrow-fk" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="%s"/></marker>`, th.edgeFK),
		fmt.Sprintf(`  <marker id="arrow-custom" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="%s"/></marker>`, th.edgeCustom),
		fmt.Sprintf(`  <marker id="arrow-planned" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="%s"/></marker>`, th.edgePlanned),
		fmt.Sprintf(`  <marker id="arrow-anno" markerWidth="10" markerHeight="10" refX="9" refY="3" orient="auto"><path d="M0,0 L0,6 L9,3 z" fill="%s"/></marker>`, th.edgeAnno),
		`</defs>`,
		fmt.Sprintf(`<rect width="100%%" height="100%%" fill="%s"/>`, th.bg),
	)

	// 1. 底层业务分组框与横向分层泳道（标题与右侧描述按真实像素互让，杜绝窄分组框撞字）
	for _, g := range groupAnnos {
		gm := geomMap[g.ID]
		pal := svgPaletteForTheme(g.Data.Color, th.isLight)
		isLane := strings.EqualFold(g.Data.ZoneStyle, "lane")
		dash := ""
		if !isLane && g.Data.BorderStyle == "dashed" {
			dash = ` stroke-dasharray="6 4"`
		}
		px, py := gm.x+shiftX, gm.y+shiftY
		titleX := 26.0
		defaultTitle := "业务分组"
		if isLane {
			titleX = 16.0
			defaultTitle = "业务分层泳道"
		}
		rawTitle := defaultIfEmpty(g.Data.Title, defaultTitle)
		innerHeaderW := math.Max(40.0, gm.w-titleX-12.0)
		maxTitleUnits := max(6, int(innerHeaderW/6.8))
		titleClipped := ClipDisplayText(rawTitle, maxTitleUnits)
		titleUsedPx := float64(DisplayWidth(titleClipped)) * 6.8
		descClipped := ""
		if strings.TrimSpace(g.Data.Description) != "" {
			remPx := innerHeaderW - titleUsedPx - 14.0
			if remPx >= 72.0 {
				descUnits := max(6, int(remPx/5.8))
				descClipped = ClipDisplayText(g.Data.Description, descUnits)
			}
		}

		lines = append(lines, fmt.Sprintf(`<g class="er-group" data-group-id="%s" transform="translate(%.0f,%.0f)">`, esc(g.ID), px, py))
		if isLane {
			lines = append(lines,
				fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.2"/>`, gm.w, gm.h, pal.groupFill, pal.stroke),
				fmt.Sprintf(`  <rect width="4" height="%.0f" rx="2" fill="%s"/>`, gm.h, pal.stroke),
				fmt.Sprintf(`  <rect x="4" width="%.0f" height="30" rx="6" fill="%s"/>`, math.Max(10, gm.w-4), pal.fill),
				fmt.Sprintf(`  <text x="16" y="19" fill="%s" font-size="12" font-weight="700" font-family="%s">%s</text>`, pal.text, svgFontSans, esc(titleClipped)),
			)
		} else {
			lines = append(lines,
				fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="12" fill="%s" stroke="%s" stroke-width="1.5"%s/>`, gm.w, gm.h, pal.groupFill, pal.stroke, dash),
				fmt.Sprintf(`  <rect width="%.0f" height="30" rx="12" fill="%s"/>`, gm.w, pal.fill),
				fmt.Sprintf(`  <circle cx="14" cy="15" r="4" fill="%s"/>`, pal.stroke),
				fmt.Sprintf(`  <text x="26" y="19" fill="%s" font-size="12" font-weight="600" font-family="%s">%s</text>`, pal.text, svgFontSans, esc(titleClipped)),
			)
		}
		if descClipped != "" {
			lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="19" text-anchor="end" fill="%s" font-size="10.5" font-family="%s">%s</text>`, gm.w-12, th.subText, svgFontSans, esc(descClipped)))
		}
		lines = append(lines, `</g>`)
	}

	// 统计同对节点的多条边，自动错峰折线中轴
	pairTotals := make(map[string]int)
	pairCur := make(map[string]int)
	pairKeyOf := func(a, b string) string {
		if a <= b {
			return a + "::" + b
		}
		return b + "::" + a
	}
	for _, e := range payload.Edges {
		pairTotals[pairKeyOf(e.Source, e.Target)]++
	}

	resolveAnchor := func(g svgGeom, handleID, colName, defaultSide string) (x, y float64, side string) {
		if !g.isTable {
			switch handleID {
			case "anno-t":
				return g.x + shiftX + g.w/2, g.y + shiftY, "top"
			case "anno-b":
				return g.x + shiftX + g.w/2, g.y + shiftY + g.h, "bottom"
			case "anno-l":
				return g.x + shiftX, g.y + shiftY + g.h/2, "left"
			case "anno-r":
				return g.x + shiftX + g.w, g.y + shiftY + g.h/2, "right"
			}
			if defaultSide == "left" {
				return g.x + shiftX, g.y + shiftY + g.h/2, "left"
			}
			return g.x + shiftX + g.w, g.y + shiftY + g.h/2, "right"
		}
		isLeft := false
		if strings.HasPrefix(handleID, "col-l:") || handleID == "tbl-l" {
			isLeft = true
		} else if strings.HasPrefix(handleID, "col-r:") || handleID == "tbl-r" {
			isLeft = false
		} else {
			isLeft = defaultSide == "left"
		}
		cy, ok := g.colY[strings.ToLower(colName)]
		if !ok {
			cy = 17
		}
		if isLeft {
			return g.x + shiftX, g.y + shiftY + cy, "left"
		}
		return g.x + shiftX + g.w, g.y + shiftY + cy, "right"
	}

	// 2. 中层连线（支持 smoothstep / bezier / Crow's Foot 纯几何端点 / 双向批注连线 / 平行边标签避让胶囊）
	type svgLabelBox struct {
		x, y, w, h float64
	}
	var placedEdgeLabels []svgLabelBox

	for _, e := range payload.Edges {
		sg, ok1 := geomMap[e.Source]
		tg, ok2 := geomMap[e.Target]
		if !ok1 || !ok2 {
			continue
		}
		pk := pairKeyOf(e.Source, e.Target)
		pIdx := pairCur[pk]
		pairCur[pk] = pIdx + 1
		pCount := pairTotals[pk]
		spread := 0.0
		if pCount > 1 {
			spread = float64(pIdx) - float64(pCount-1)/2.0
		}

		pairs := EdgeColumnPairs(e.Data)
		firstSrc, firstTgt := "", ""
		if len(pairs) > 0 {
			firstSrc = pairs[0].SourceColumn
			firstTgt = pairs[0].TargetColumn
		}
		if firstSrc == "" {
			firstSrc = parseHandleColumn(e.SourceHandle)
		}
		if firstTgt == "" {
			firstTgt = parseHandleColumn(e.TargetHandle)
		}

		x1, y1, sSide := resolveAnchor(sg, e.SourceHandle, firstSrc, "right")
		x2, y2, tSide := resolveAnchor(tg, e.TargetHandle, firstTgt, "left")

		isAnno := e.Data.Origin == "annotation"
		isCustom := e.Data.Origin == "custom"
		isPlanned := isCustom && strings.EqualFold(e.Data.RelationKind, "planned_fk")

		stroke := th.edgeFK
		marker := "url(#arrow-fk)"
		dash := ""
		if isAnno {
			stroke = th.edgeAnno
			marker = "url(#arrow-anno)"
			dash = ` stroke-dasharray="4 3"`
		} else if isPlanned {
			stroke = th.edgePlanned
			marker = "url(#arrow-planned)"
			dash = ` stroke-dasharray="6 3"`
		} else if isCustom {
			stroke = th.edgeCustom
			marker = "url(#arrow-custom)"
			dash = ` stroke-dasharray="6 3"`
		}

		pathType := strings.ToLower(strings.TrimSpace(e.Data.PathType))
		if pathType == "" {
			if isAnno {
				pathType = "bezier"
			} else {
				pathType = "smoothstep"
			}
		}

		useCrows := crowsFoot && !isAnno

		// 若启用 Crow's Foot 鸦足，适当将端点内收 13px，避免主线穿透三叉分叉口
		px1, py1 := x1, y1
		px2, py2 := x2, y2
		if useCrows {
			px1, py1 = x1+dirX(sSide)*12, y1+dirY(sSide)*12
			px2, py2 = x2+dirX(tSide)*12, y2+dirY(tSide)*12
		}

		var pathD string
		var lx, ly float64
		if pathType == "bezier" {
			offset := math.Max(40, math.Abs(px2-px1)*0.4) + spread*18 + e.Data.BendOffset*90
			cx1, cy1 := px1+dirX(sSide)*offset, py1+dirY(sSide)*offset
			cx2, cy2 := px2+dirX(tSide)*offset, py2+dirY(tSide)*offset
			pathD = fmt.Sprintf("M %.1f %.1f C %.1f %.1f, %.1f %.1f, %.1f %.1f", px1, py1, cx1, cy1, cx2, cy2, px2, py2)
			lx = (px1 + cx1 + cx2 + px2) / 4
			ly = (py1+cy1+cy2+py2)/4 - 6
		} else {
			stepPos := math.Max(0.16, math.Min(0.84, 0.5+spread*0.12+e.Data.BendOffset))
			stub := 20.0 + float64(pIdx)*6.0
			sx := px1 + dirX(sSide)*stub
			tx := px2 + dirX(tSide)*stub
			midX := px1 + (px2-px1)*stepPos
			if (sSide == "right" && sx > midX) || (sSide == "left" && sx < midX) {
				midX = sx
			}
			pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f",
				px1, py1, sx, py1, midX, py1, midX, py2, tx, py2, px2, py2)
			lx = midX
			if pCount > 1 && math.Abs(py2-py1) >= 36 {
				// 垂直折线段按序号分位错开，杜绝锚点 Y 差与 spread*14 相互抵消导致平行双外键叠字
				t := float64(pIdx+1) / float64(pCount+1)
				ly = py1 + (py2-py1)*t
			} else if pCount > 1 {
				ly = (py1+py2)/2 + spread*18
			} else {
				ly = (py1+py2)/2 - 6
			}
		}

		lines = append(lines, fmt.Sprintf(`<g class="er-edge" data-edge-id="%s" data-source="%s" data-target="%s" data-origin="%s">`, esc(e.ID), esc(e.Source), esc(e.Target), esc(e.Data.Origin)))
		if useCrows {
			lines = append(lines, fmt.Sprintf(`<path d="%s" fill="none" stroke="%s" stroke-width="1.6"%s/>`, pathD, stroke, dash))
			card := resolveEffectiveCardinality(e, sg.entity)
			srcSym, tgtSym := splitCardinalityEnds(card)
			lines = append(lines, drawCrowsFootEndpointSVG(x1, y1, sSide, srcSym, stroke))
			lines = append(lines, drawCrowsFootEndpointSVG(x2, y2, tSide, tgtSym, stroke))
		} else {
			lines = append(lines, fmt.Sprintf(`<path d="%s" fill="none" stroke="%s" stroke-width="1.6"%s marker-end="%s"/>`, pathD, stroke, dash, marker))
			// 批注双向连线：使用纯几何起始三角箭头（零 SVG2 依赖）
			if isAnno && e.Data.Bidirectional {
				lines = append(lines, drawArrowHeadAtAnchorSVG(x1, y1, sSide, stroke))
			}
		}

		lbl := formatSVGEdgeLabel(e.Data, payload.Options.EdgeLabelMode)
		if lbl != "" {
			pillW := math.Max(26.0, float64(DisplayWidth(lbl))*5.8+12.0)
			pillH := 15.0
			candY := ly
			for step := 0; step < 6; step++ {
				box := svgLabelBox{x: lx - pillW/2, y: candY - pillH + 3, w: pillW, h: pillH}
				conflict := false
				for _, prev := range placedEdgeLabels {
					if box.x < prev.x+prev.w+2 && box.x+box.w+2 > prev.x &&
						box.y < prev.y+prev.h+2 && box.y+box.h+2 > prev.y {
						conflict = true
						break
					}
				}
				if !conflict {
					placedEdgeLabels = append(placedEdgeLabels, box)
					break
				}
				// 交替上下步进 17px 错开碰撞标签
				dir := 1.0
				if step%2 == 1 {
					dir = -1.0
				}
				candY = ly + dir*float64(step/2+1)*17.0
				if step == 5 {
					placedEdgeLabels = append(placedEdgeLabels, svgLabelBox{x: lx - pillW/2, y: candY - pillH + 3, w: pillW, h: pillH})
				}
			}
			rectX := lx - pillW/2
			rectY := candY - pillH + 3
			lines = append(lines,
				fmt.Sprintf(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="4" fill="%s"/>`, rectX, rectY, pillW, pillH, th.edgeLabelBg),
				fmt.Sprintf(`<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="10" font-family="%s">%s</text>`, lx, candY, stroke, svgFontSans, esc(lbl)),
			)
		}
		lines = append(lines, `</g>`)
	}

	// 3. 表实体卡片（含 8 色表头色标、琥珀虚线草稿表、表/列注释与紧凑折叠行）
	for _, n := range payload.Nodes {
		g := geomMap[n.ID]
		px, py := g.x+shiftX, g.y+shiftY
		maxUnits := max(24, int(g.w/7.2))
		cardStroke := th.cardStroke
		cardDash := ""
		headerFill := th.headerFill
		accentBar := ""
		titleColor := th.titleText

		if ac := normalizeAccentColor(n.AccentColor); ac != "" {
			ap := svgPaletteForTheme(ac, th.isLight)
			accentBar = ap.stroke
			headerFill = ap.fill
			if !n.Entity.IsDraft {
				cardStroke = ap.stroke
			}
		}
		if n.Entity.IsDraft {
			cardStroke = "#f59e0b"
			cardDash = ` stroke-dasharray="6 3"`
			if accentBar == "" {
				headerFill = th.draftHeaderFill
			}
		} else if IsExternalRefNode(n.Entity) && accentBar == "" {
			cardStroke = "#06b6d4"
		}

		lines = append(lines,
			fmt.Sprintf(`<g class="er-node" data-node-id="%s" data-table="%s" data-x="%.0f" data-y="%.0f" data-w="%.0f" data-h="%.0f" transform="translate(%.0f,%.0f)">`, esc(n.ID), esc(n.Entity.Table), px, py, g.w, g.h, px, py),
			fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.3"%s/>`, g.w, g.h, th.cardFill, cardStroke, cardDash),
			fmt.Sprintf(`  <rect width="%.0f" height="30" rx="8" fill="%s"/>`, g.w, headerFill),
		)
		if accentBar != "" {
			lines = append(lines, fmt.Sprintf(`  <rect width="%.0f" height="3.5" rx="2" fill="%s"/>`, g.w, accentBar))
		}
		physTitle := n.Entity.Table
		if multiSchema && n.Entity.Schema != "" {
			physTitle = n.Entity.Schema + "." + n.Entity.Table
		}
		title := physTitle
		if isBusiness {
			title = BusinessDisplayLabel(n.Entity.Comment, physTitle)
		}
		if n.Entity.IsDraft {
			title = "[草稿] " + title
		} else if badge := FormatNodeSourceBadge(n.Entity, ""); badge != "" {
			title = "[" + badge + "] " + title
		}
		titleFontSize := "12"
		if isBusiness {
			titleFontSize = "12.5"
		}
		var heatBadge *ERTableHeatBadge
		heatReserveUnits := 0
		if effOpts.ShowRowCounts {
			heatBadge = ComputeTableHeatBadge(n.Entity)
			if heatBadge != nil {
				heatReserveUnits = DisplayWidth(heatBadge.Label) + 3
			}
		}
		titleMaxUnits := max(10, maxUnits-heatReserveUnits)
		lines = append(lines, fmt.Sprintf(`  <text x="12" y="20" fill="%s" font-size="%s" font-weight="600" font-family="%s">%s</text>`, titleColor, titleFontSize, svgFontSans, esc(ClipDisplayText(title, titleMaxUnits))))
		if heatBadge != nil {
			hbW := math.Max(42.0, float64(DisplayWidth(heatBadge.Label))*5.6+12.0)
			hbX := g.w - hbW - 8.0
			lines = append(lines,
				fmt.Sprintf(`  <rect x="%.1f" y="7" width="%.1f" height="16" rx="8" fill="%s" fill-opacity="0.20" stroke="%s" stroke-width="0.9"/>`, hbX, hbW, heatBadge.Color, heatBadge.Color),
				fmt.Sprintf(`  <text x="%.1f" y="18" text-anchor="middle" fill="%s" font-size="8.5" font-weight="700" font-family="%s">%s</text>`, hbX+hbW/2, heatBadge.Color, svgFontSans, esc(heatBadge.Label)),
			)
		}

		if !n.Collapsed {
			cy := 34.0
			if isBusiness {
				// 大白话业务视图：副标题栏弱化显示物理表名，字段行主显中文业务释义 + 安全徽标
				lines = append(lines,
					fmt.Sprintf(`  <rect y="30" width="%.0f" height="20" fill="%s"/>`, g.w, th.commentBandFill),
					fmt.Sprintf(`  <text x="12" y="43.5" fill="%s" font-size="9.5" font-family="%s">%s</text>`, th.mutedText, svgFontMono, esc(ClipDisplayText(physTitle, maxUnits+6))),
				)
				cy += 20
				for _, c := range g.visibleCols {
					bizCol := BusinessDisplayLabel(c.Comment, c.Name)
					normTags := NormalizeColumnSemanticTags(c.SemanticTags)
					tagSlotPx := 0.0
					if len(normTags) > 0 {
						shownTags := normTags
						if len(shownTags) > 2 {
							shownTags = shownTags[:2]
						}
						tagSlotPx = float64(len(shownTags))*16.0 + 4.0
					}
					// 用独立小圆角胶囊区分 PK/FK 角色，避免「主」直接粘贴在「主键」前出现「主主键」拥挤
					labelX := 12.0
					badgeSlotUnits := 0
					if c.IsPrimaryKey {
						lines = append(lines,
							fmt.Sprintf(`  <rect x="10" y="%.0f" width="20" height="14" rx="3" fill="#f59e0b" fill-opacity="0.20" stroke="#f59e0b" stroke-width="0.9"/>`, cy+5),
							fmt.Sprintf(`  <text x="20" y="%.0f" text-anchor="middle" fill="#f59e0b" font-size="8.5" font-weight="700" font-family="%s">PK</text>`, cy+15, svgFontMono),
						)
						labelX = 35.0
						badgeSlotUnits = 4
					} else if c.IsForeignKey {
						lines = append(lines,
							fmt.Sprintf(`  <rect x="10" y="%.0f" width="20" height="14" rx="3" fill="#a855f7" fill-opacity="0.20" stroke="#a855f7" stroke-width="0.9"/>`, cy+5),
							fmt.Sprintf(`  <text x="20" y="%.0f" text-anchor="middle" fill="#a855f7" font-size="8.5" font-weight="700" font-family="%s">FK</text>`, cy+15, svgFontMono),
						)
						labelX = 35.0
						badgeSlotUnits = 4
					}
					bizBudget := max(10, maxUnits-11-badgeSlotUnits-int(tagSlotPx/7.0))
					physBudget := max(8, int((g.w*0.35-tagSlotPx*0.3)/6.2))
					lines = append(lines,
						fmt.Sprintf(`  <text x="%.0f" y="%.0f" fill="%s" font-size="11" font-family="%s">%s</text>`, labelX, cy+16, th.colText, svgFontSans, esc(ClipDisplayText(bizCol, bizBudget))),
						fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="9.5" font-family="%s">%s</text>`, g.w-10-tagSlotPx, cy+16, th.mutedText, svgFontMono, esc(ClipDisplayText(c.Name, physBudget))),
					)
					if len(normTags) > 0 {
						shownTags := normTags
						if len(shownTags) > 2 {
							shownTags = shownTags[:2]
						}
						bx := g.w - 10 - float64(len(shownTags))*16.0 + 2
						for _, code := range shownTags {
							if info, ok := ColumnSemanticTagMeta(code); ok {
								lines = append(lines,
									fmt.Sprintf(`  <rect x="%.0f" y="%.0f" width="14" height="14" rx="3" fill="%s" fill-opacity="0.20" stroke="%s" stroke-width="0.9"/>`, bx, cy+5, info.Color, info.Color),
									fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="middle" fill="%s" font-size="8.5" font-weight="700" font-family="%s">%s</text>`, bx+7, cy+15, info.Color, svgFontSans, esc(info.ShortText)),
								)
								bx += 16
							}
						}
					}
					cy += 25.0
				}
			} else {
				if payload.Options.ShowComments && strings.TrimSpace(n.Entity.Comment) != "" {
					lines = append(lines,
						fmt.Sprintf(`  <rect y="30" width="%.0f" height="22" fill="%s"/>`, g.w, th.commentBandFill),
						fmt.Sprintf(`  <text x="12" y="45" fill="%s" font-size="10" font-family="%s">%s</text>`, th.subText, svgFontSans, esc(ClipDisplayText(n.Entity.Comment, maxUnits+4))),
					)
					cy += 22
				}
				for _, c := range g.visibleCols {
					rowH := 23.0
					if payload.Options.ShowComments && strings.TrimSpace(c.Comment) != "" {
						rowH = 36.0
					}
					prefix := ""
					if c.IsPrimaryKey {
						prefix = "PK "
					} else if c.IsForeignKey {
						prefix = "FK "
					}
					compactT := formatCompactDataTypeGo(c.DataType)
					normTags := NormalizeColumnSemanticTags(c.SemanticTags)
					tagSlotPx := 0.0
					if len(normTags) > 0 {
						shownTags := normTags
						if len(shownTags) > 2 {
							shownTags = shownTags[:2]
						}
						tagSlotPx = float64(len(shownTags))*16.0 + 4.0
					}
					nameBudget := max(12, maxUnits-14-int(tagSlotPx/7.0))
					typeBudget := max(10, int((g.w*0.44-tagSlotPx*0.3)/6.5))
					lines = append(lines,
						fmt.Sprintf(`  <text x="12" y="%.0f" fill="%s" font-size="11" font-family="%s">%s</text>`, cy+15, th.colText, svgFontMono, esc(ClipDisplayText(prefix+c.Name, nameBudget))),
						fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="10" font-family="%s">%s</text>`, g.w-10-tagSlotPx, cy+15, th.subText, svgFontMono, esc(ClipDisplayText(compactT, typeBudget))),
					)
					if len(normTags) > 0 {
						shownTags := normTags
						if len(shownTags) > 2 {
							shownTags = shownTags[:2]
						}
						bx := g.w - 10 - float64(len(shownTags))*16.0 + 2
						for _, code := range shownTags {
							if info, ok := ColumnSemanticTagMeta(code); ok {
								lines = append(lines,
									fmt.Sprintf(`  <rect x="%.0f" y="%.0f" width="14" height="14" rx="3" fill="%s" fill-opacity="0.20" stroke="%s" stroke-width="0.9"/>`, bx, cy+4, info.Color, info.Color),
									fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="middle" fill="%s" font-size="8.5" font-weight="700" font-family="%s">%s</text>`, bx+7, cy+14, info.Color, svgFontSans, esc(info.ShortText)),
								)
								bx += 16
							}
						}
					}
					if payload.Options.ShowComments && strings.TrimSpace(c.Comment) != "" {
						lines = append(lines, fmt.Sprintf(`  <text x="18" y="%.0f" fill="%s" font-size="9.5" font-family="%s">%s</text>`, cy+29, th.mutedText, svgFontSans, esc(ClipDisplayText(c.Comment, maxUnits+6))))
					}
					cy += rowH
				}
			}
			if g.hiddenCols > 0 {
				hiddenLabel := fmt.Sprintf("已折叠 %d 个普通列", g.hiddenCols)
				if isBusiness && g.hiddenAuditCols == g.hiddenCols {
					hiddenLabel = fmt.Sprintf("已折叠 %d 个通用审计字段", g.hiddenAuditCols)
				} else if isBusiness && g.hiddenAuditCols > 0 {
					hiddenLabel = fmt.Sprintf("已折叠 %d 个普通/审计列", g.hiddenCols)
				}
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="middle" fill="%s" font-size="10" font-family="%s">%s</text>`, g.w/2, cy+14, th.mutedText, svgFontSans, esc(hiddenLabel)))
				cy += 22.0
			}
			if effOpts.ShowGuardrails {
				if gs := ExtractTableGuardrails(n.Entity); len(gs) > 0 {
					shown := min(len(gs), 2)
					bandH := 18.0 + float64(shown)*15.0 + 4.0
					bandFill := "rgba(245,158,11,0.10)"
					bandStroke := "#f59e0b"
					if th.isLight {
						bandFill = "#fffbeb"
						bandStroke = "#d97706"
					}
					lines = append(lines,
						fmt.Sprintf(`  <line x1="0" y1="%.0f" x2="%.0f" y2="%.0f" stroke="%s" stroke-opacity="0.4" stroke-width="0.9"/>`, cy, g.w, cy, bandStroke),
						fmt.Sprintf(`  <rect x="1" y="%.0f" width="%.0f" height="%.0f" rx="4" fill="%s"/>`, cy+1, g.w-2, bandH-2, bandFill),
						// 纯矢量盾牌小图标（杜绝 Emoji 豆腐块）
						fmt.Sprintf(`  <path d="M14,%.1f L19,%.1f L19,%.1f C19,%.1f 16.5,%.1f 14,%.1f C11.5,%.1f 9,%.1f 9,%.1f L9,%.1f Z" fill="%s" fill-opacity="0.25" stroke="%s" stroke-width="1"/>`,
							cy+4.5, cy+6.2, cy+9.8, cy+12.2, cy+13.8, cy+14.5, cy+13.8, cy+12.2, cy+9.8, cy+6.2, bandStroke, bandStroke),
						fmt.Sprintf(`  <text x="24" y="%.0f" fill="%s" font-size="9.5" font-weight="700" font-family="%s">防呆红线 (%d)</text>`, cy+13, bandStroke, svgFontSans, len(gs)),
					)
					gy := cy + 18.0
					gMaxUnits := max(18, int((g.w-24)/5.8))
					for gi := 0; gi < shown; gi++ {
						txt := "• " + gs[gi].PlainText
						if gi == shown-1 && len(gs) > shown {
							txt += fmt.Sprintf(" (+%d条)", len(gs)-shown)
						}
						lines = append(lines, fmt.Sprintf(`  <text x="12" y="%.0f" fill="%s" font-size="9.2" font-family="%s">%s</text>`, gy+11, th.colText, svgFontSans, esc(ClipDisplayText(txt, gMaxUnits))))
						gy += 15.0
					}
				}
			}
		}
		lines = append(lines, `</g>`)
	}

	// 4. 顶层标注（文字说明 / 便签 / 徽章含 cylinder & queue & icon / 枚举字典卡）
	for _, a := range fgAnnos {
		g := geomMap[a.ID]
		px, py := g.x+shiftX, g.y+shiftY
		pal := svgPaletteForTheme(a.Data.Color, th.isLight)
		fs := 13.0
		switch a.Data.FontSize {
		case "sm":
			fs = 11
		case "lg":
			fs = 16
		case "xl":
			fs = 20
		}
		lines = append(lines, fmt.Sprintf(`<g class="er-anno" data-anno-id="%s" transform="translate(%.0f,%.0f)">`, esc(a.ID), px, py))
		switch a.Type {
		case "enumCard":
			_, _, rowLines := computeEnumCardLayout(a)
			hdrInnerW := math.Max(80.0, g.w-34.0)
			targetColTxt := ""
			targetColPx := 0.0
			if a.Data.TargetColumn != "" {
				targetColTxt = ClipDisplayText(a.Data.TargetColumn, 16)
				targetColPx = float64(DisplayWidth(targetColTxt))*5.8 + 10.0
			}
			titleBudget := max(8, int((hdrInnerW-targetColPx)/6.6))
			lines = append(lines,
				fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.3"/>`, g.w, g.h, th.cardFill, pal.stroke),
				fmt.Sprintf(`  <rect width="%.0f" height="30" rx="8" fill="%s"/>`, g.w, pal.fill),
				fmt.Sprintf(`  <polygon points="12,11 17,15 12,19 7,15" fill="%s"/>`, pal.stroke),
				fmt.Sprintf(`  <text x="23" y="19" fill="%s" font-size="11.5" font-weight="700" font-family="%s">%s</text>`, pal.text, svgFontSans, esc(ClipDisplayText(defaultIfEmpty(a.Data.Title, "枚举字典"), titleBudget))),
			)
			if targetColTxt != "" {
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="19" text-anchor="end" fill="%s" font-size="9.5" font-family="%s">%s</text>`, g.w-10, th.subText, svgFontMono, esc(targetColTxt)))
			}
			rowY := 34.0
			availPx := math.Max(140.0, g.w-34.0)
			maxCodeUnits := max(10, int((availPx*0.44)/6.6))
			for idx, item := range a.Data.EnumItems {
				if idx > 0 {
					lines = append(lines, fmt.Sprintf(`  <line x1="8" y1="%.0f" x2="%.0f" y2="%.0f" stroke="%s" stroke-opacity="0.25" stroke-width="0.8"/>`, rowY, g.w-8, rowY, pal.stroke))
				}
				codeTxt := ClipDisplayText(item.Code, maxCodeUnits)
				lines = append(lines,
					fmt.Sprintf(`  <text x="10" y="%.0f" fill="%s" font-size="10.5" font-weight="600" font-family="%s">%s</text>`, rowY+15, pal.text, svgFontMono, esc(codeTxt)),
				)
				wrapped := []string{item.Label}
				if idx < len(rowLines) && len(rowLines[idx]) > 0 {
					wrapped = rowLines[idx]
				}
				if len(wrapped) >= 2 {
					lines = append(lines,
						fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="10.5" font-family="%s">%s</text>`, g.w-10, rowY+14, th.colText, svgFontSans, esc(wrapped[0])),
						fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="10" font-family="%s">%s</text>`, g.w-10, rowY+28, th.subText, svgFontSans, esc(wrapped[1])),
					)
					rowY += 36
				} else {
					lines = append(lines,
						fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="10.5" font-family="%s">%s</text>`, g.w-10, rowY+15, th.colText, svgFontSans, esc(wrapped[0])),
					)
					rowY += 22
				}
			}

		case "shapeBadge":
			dash := ""
			if a.Data.BorderStyle == "dashed" {
				dash = ` stroke-dasharray="5 3"`
			}
			switch a.Data.Shape {
			case "diamond":
				pts := fmt.Sprintf("%.0f,2 %.0f,%.0f %.0f,%.0f 2,%.0f", g.w/2, g.w-2, g.h/2, g.w/2, g.h-2, g.h/2)
				lines = append(lines, fmt.Sprintf(`  <polygon points="%s" fill="%s" stroke="%s" stroke-width="1.5"%s/>`, pts, pal.fill, pal.stroke, dash))
			case "cylinder":
				ry := math.Min(11, g.h*0.18)
				lines = append(lines,
					fmt.Sprintf(`  <path d="M 2,%.1f A %.1f,%.1f 0 0,1 %.1f,%.1f L %.1f,%.1f A %.1f,%.1f 0 0,1 2,%.1f Z" fill="%s" stroke="%s" stroke-width="1.5"%s/>`,
						ry+2, g.w/2-2, ry, g.w-2, ry+2, g.w-2, g.h-ry-2, g.w/2-2, ry, g.h-ry-2, pal.fill, pal.stroke, dash),
					fmt.Sprintf(`  <ellipse cx="%.1f" cy="%.1f" rx="%.1f" ry="%.1f" fill="%s" stroke="%s" stroke-width="1.4"/>`, g.w/2, ry+2, g.w/2-2, ry, pal.fill, pal.stroke),
				)
			case "queue":
				lines = append(lines,
					fmt.Sprintf(`  <rect x="2" y="2" width="%.0f" height="%.0f" rx="%.0f" fill="%s" stroke="%s" stroke-width="1.5"%s/>`, g.w-4, g.h-4, (g.h-4)/2, pal.fill, pal.stroke, dash),
					fmt.Sprintf(`  <path d="M %.1f,6 Q %.1f,%.1f %.1f,%.1f" fill="none" stroke="%s" stroke-width="1.3"/>`, g.w-18, g.w-10, g.h/2, g.w-18, g.h-6, pal.stroke),
					fmt.Sprintf(`  <path d="M %.1f,6 Q %.1f,%.1f %.1f,%.1f" fill="none" stroke="%s" stroke-width="1.3"/>`, g.w-26, g.w-18, g.h/2, g.w-26, g.h-6, pal.stroke),
				)
			default:
				rx := 12.0
				if a.Data.Shape == "pill" {
					rx = g.h / 2
				}
				lines = append(lines, fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="%.0f" fill="%s" stroke="%s" stroke-width="1.5"%s/>`, g.w, g.h, rx, pal.fill, pal.stroke, dash))
			}
			iconSVG := drawBadgeIconSVG(a.Data.Icon, 14, g.h/2-6.5, pal.stroke)
			textOffsetX := 0.0
			if iconSVG != "" {
				lines = append(lines, "  "+iconSVG)
				textOffsetX = 9
			}
			txtLines := strings.Split(a.Data.Text, "\n")
			startY := (g.h-float64(len(txtLines))*(fs+4))/2 + fs
			if a.Data.Shape == "cylinder" {
				startY += 5
			}
			for i, ln := range txtLines {
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="middle" fill="%s" font-size="%.0f" font-weight="600" font-family="%s">%s</text>`, g.w/2+textOffsetX, startY+float64(i)*(fs+4), pal.text, fs, svgFontSans, esc(ClipDisplayText(ln, int(g.w/7.5)))))
			}

		default: // textNote
			isNote := a.Data.Variant != "text"
			if isNote {
				lines = append(lines,
					fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.2"/>`, g.w, g.h, pal.fill, pal.stroke),
					fmt.Sprintf(`  <rect width="3.5" height="%.0f" rx="2" fill="%s"/>`, g.h, pal.stroke),
				)
			}
			anchor, tx := "start", 12.0
			if !isNote {
				tx = 6
			}
			if a.Data.Align == "center" {
				anchor, tx = "middle", g.w/2
			} else if a.Data.Align == "right" {
				anchor, tx = "end", g.w-10
			}
			fill := th.titleText
			if !isNote && a.Data.Color != "none" {
				fill = pal.text
			}
			unitPx := fs * 0.56
			if unitPx < 6.8 {
				unitPx = 6.8
			}
			maxUnits := int(math.Floor((g.w - 22.0) / unitPx))
			if maxUnits < 8 {
				maxUnits = 8
			}
			wrapped := WrapDisplayText(a.Data.Text, maxUnits)
			for i, ln := range wrapped {
				ty := 12 + fs + float64(i)*(fs+5.5)
				if ty > g.h-4 {
					break
				}
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="%s" fill="%s" font-size="%.0f" font-family="%s">%s</text>`, tx, ty, anchor, fill, fs, svgFontSans, esc(ClipDisplayText(ln, maxUnits+2))))
			}
		}
		lines = append(lines, `</g>`)
	}

	// 5. 可选底部全语义矢量图例栏
	if opts.IncludeLegend {
		ly := svgH - 38
		lw := math.Min(svgW-32, 660)
		if crowsFoot {
			lw = math.Min(svgW-32, 760)
		}
		lx := svgW - lw - 16
		lines = append(lines,
			fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, lx, ly),
			fmt.Sprintf(`  <rect width="%.0f" height="28" rx="7" fill="%s" stroke="%s" stroke-width="1"/>`, lw, th.legendBg, th.legendStroke),
			fmt.Sprintf(`  <line x1="12" y1="14" x2="32" y2="14" stroke="%s" stroke-width="2"/>`, th.edgeFK),
			fmt.Sprintf(`  <text x="38" y="18" fill="%s" font-size="10.5" font-family="%s">物理外键</text>`, th.colText, svgFontSans),
			fmt.Sprintf(`  <line x1="94" y1="14" x2="114" y2="14" stroke="%s" stroke-width="2" stroke-dasharray="5 3"/>`, th.edgePlanned),
			fmt.Sprintf(`  <text x="120" y="18" fill="%s" font-size="10.5" font-family="%s">规划外键</text>`, th.colText, svgFontSans),
			fmt.Sprintf(`  <line x1="176" y1="14" x2="196" y2="14" stroke="%s" stroke-width="2" stroke-dasharray="5 3"/>`, th.edgeCustom),
			fmt.Sprintf(`  <text x="202" y="18" fill="%s" font-size="10.5" font-family="%s">业务弱关联</text>`, th.colText, svgFontSans),
			fmt.Sprintf(`  <rect x="270" y="7" width="16" height="14" rx="3" fill="%s" stroke="#f59e0b" stroke-width="1.3" stroke-dasharray="3 2"/>`, th.draftHeaderFill),
			fmt.Sprintf(`  <text x="292" y="18" fill="%s" font-size="10.5" font-family="%s">设计态草稿表</text>`, th.colText, svgFontSans),
		)
		if crowsFoot {
			lines = append(lines,
				fmt.Sprintf(`  <path d="M 378,14 L 392,14 M 382,9 L 382,19 M 386,9 L 386,19" stroke="%s" stroke-width="1.4" fill="none"/>`, th.edgeFK),
				fmt.Sprintf(`  <text x="398" y="18" fill="%s" font-size="10.5" font-family="%s">一端(1)</text>`, th.colText, svgFontSans),
				fmt.Sprintf(`  <path d="M 450,14 L 464,14 M 450,9 L 462,14 L 450,19" stroke="%s" stroke-width="1.4" fill="none"/>`, th.edgeFK),
				fmt.Sprintf(`  <text x="470" y="18" fill="%s" font-size="10.5" font-family="%s">多端(N)</text>`, th.colText, svgFontSans),
			)
		}
		lines = append(lines, `</g>`)
	}

	lines = append(lines, `</svg>`)
	return strings.Join(lines, "\n")
}

// resolveEffectiveCardinality 计算边的有效基数：物理外键根据源表外键列唯一性自动推导 1:1 或 N:1
func resolveEffectiveCardinality(e SavedEREdge, srcEntity ERNode) string {
	if c := strings.TrimSpace(e.Data.Cardinality); c != "" {
		return c
	}
	if e.Data.Origin == "fk" {
		pairs := EdgeColumnPairs(e.Data)
		if len(pairs) == 1 && pairs[0].SourceColumn != "" {
			colLower := strings.ToLower(strings.TrimSpace(pairs[0].SourceColumn))
			for _, c := range srcEntity.Columns {
				if strings.ToLower(c.Name) == colLower {
					if c.Unique || (c.IsPrimaryKey && countPKColumns(srcEntity.Columns) == 1) {
						return "1:1"
					}
					break
				}
			}
		} else if len(pairs) > 1 {
			// 若复合外键恰好覆盖完整主键或唯一索引，则亦为 1:1
			want := make(map[string]bool, len(pairs))
			for _, p := range pairs {
				want[strings.ToLower(strings.TrimSpace(p.SourceColumn))] = true
			}
			for _, idx := range srcEntity.Indexes {
				if idx.Unique && len(idx.Columns) == len(want) {
					allMatch := true
					for _, ic := range idx.Columns {
						if !want[strings.ToLower(ic)] {
							allMatch = false
							break
						}
					}
					if allMatch {
						return "1:1"
					}
				}
			}
		}
	}
	return "N:1"
}

func countPKColumns(cols []ERColumn) int {
	n := 0
	for _, c := range cols {
		if c.IsPrimaryKey {
			n++
		}
	}
	return n
}

func splitCardinalityEnds(card string) (srcEnd, tgtEnd string) {
	switch strings.ToUpper(strings.TrimSpace(card)) {
	case "1:1":
		return "one", "one"
	case "1:N":
		return "one", "many"
	case "N:M":
		return "many", "many"
	default: // N:1
		return "many", "one"
	}
}

// drawCrowsFootEndpointSVG 按锚点与方向纯几何绘制 Crow's Foot 端点（零 SVG2 依赖，导出与 PNG 100% 稳定）
func drawCrowsFootEndpointSVG(x, y float64, side, kind, stroke string) string {
	ux, uy := dirX(side), dirY(side)
	if ux == 0 && uy == 0 {
		ux = 1
	}
	nx, ny := -uy, ux

	// 主干短线段：从卡片边缘延伸 13px 衔接折线/曲线
	bx, by := x+ux*13, y+uy*13
	if kind == "many" {
		// 三叉鸦足：从 12px 处向卡片边缘 1px 处分叉（上、中、下三叉）+ 12px 处小垂直短线
		tx, ty := x+ux*12, y+uy*12
		e1x, e1y := x+ux*1+nx*6.5, y+uy*1+ny*6.5
		e2x, e2y := x+ux*1-nx*6.5, y+uy*1-ny*6.5
		d := fmt.Sprintf("M %.1f %.1f L %.1f %.1f M %.1f %.1f L %.1f %.1f L %.1f %.1f",
			x, y, bx, by, e1x, e1y, tx, ty, e2x, e2y)
		return fmt.Sprintf(`<path d="%s" fill="none" stroke="%s" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>`, d, stroke)
	}
	// 一端（||）：主干 + 距边缘 6px 与 10px 两道垂直短竖线
	p1aX, p1aY := x+ux*6+nx*5.5, y+uy*6+ny*5.5
	p1bX, p1bY := x+ux*6-nx*5.5, y+uy*6-ny*5.5
	p2aX, p2aY := x+ux*10+nx*5.5, y+uy*10+ny*5.5
	p2bX, p2bY := x+ux*10-nx*5.5, y+uy*10-ny*5.5
	d := fmt.Sprintf("M %.1f %.1f L %.1f %.1f M %.1f %.1f L %.1f %.1f M %.1f %.1f L %.1f %.1f",
		x, y, bx, by, p1aX, p1aY, p1bX, p1bY, p2aX, p2aY, p2bX, p2bY)
	return fmt.Sprintf(`<path d="%s" fill="none" stroke="%s" stroke-width="1.6" stroke-linecap="round"/>`, d, stroke)
}

func drawArrowHeadAtAnchorSVG(x, y float64, side, fill string) string {
	ux, uy := dirX(side), dirY(side)
	if ux == 0 && uy == 0 {
		ux = 1
	}
	nx, ny := -uy, ux
	p1x, p1y := x+ux*9+nx*3.5, y+uy*9+ny*3.5
	p2x, p2y := x+ux*9-nx*3.5, y+uy*9-ny*3.5
	return fmt.Sprintf(`<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s"/>`, x, y, p1x, p1y, p2x, p2y, fill)
}

func drawBadgeIconSVG(icon string, x, y float64, stroke string) string {
	switch strings.ToLower(strings.TrimSpace(icon)) {
	case "service":
		return fmt.Sprintf(`<g transform="translate(%.1f,%.1f)" fill="none" stroke="%s" stroke-width="1.3"><rect x="1" y="1" width="11" height="4.5" rx="1.2"/><rect x="1" y="7.5" width="11" height="4.5" rx="1.2"/></g>`, x, y, stroke)
	case "user":
		return fmt.Sprintf(`<g transform="translate(%.1f,%.1f)" fill="none" stroke="%s" stroke-width="1.3"><circle cx="6.5" cy="4" r="2.6"/><path d="M 1.5,12 C 1.5,9 3.8,7.8 6.5,7.8 C 9.2,7.8 11.5,9 11.5,12"/></g>`, x, y, stroke)
	case "clock":
		return fmt.Sprintf(`<g transform="translate(%.1f,%.1f)" fill="none" stroke="%s" stroke-width="1.3"><circle cx="6.5" cy="6.5" r="5.2"/><path d="M 6.5,3.5 L 6.5,6.5 L 8.8,7.8"/></g>`, x, y, stroke)
	case "cloud":
		return fmt.Sprintf(`<g transform="translate(%.1f,%.1f)" fill="none" stroke="%s" stroke-width="1.3"><path d="M 3.5,10.5 H 10 C 11.5,10.5 12.2,9.3 12.2,8.1 C 12.2,7 11.4,6 10.2,5.9 C 9.9,3.8 8.2,2.5 6.3,2.5 C 4.5,2.5 3.1,3.7 2.8,5.4 C 1.6,5.7 0.8,6.7 0.8,8 C 0.8,9.4 1.9,10.5 3.5,10.5 Z"/></g>`, x, y, stroke)
	default:
		return ""
	}
}

type svgColorSpec struct {
	fill, groupFill, stroke, text string
}

func svgPaletteForTheme(key string, isLight bool) svgColorSpec {
	if isLight {
		switch key {
		case "emerald":
			return svgColorSpec{"rgba(16,185,129,0.14)", "rgba(16,185,129,0.06)", "#059669", "#047857"}
		case "purple":
			return svgColorSpec{"rgba(168,85,247,0.14)", "rgba(168,85,247,0.06)", "#9333ea", "#7e22ce"}
		case "amber":
			return svgColorSpec{"rgba(245,158,11,0.16)", "rgba(245,158,11,0.07)", "#d97706", "#b45309"}
		case "rose":
			return svgColorSpec{"rgba(244,63,94,0.14)", "rgba(244,63,94,0.06)", "#e11d48", "#be123c"}
		case "cyan":
			return svgColorSpec{"rgba(6,182,212,0.14)", "rgba(6,182,212,0.06)", "#0891b2", "#0e7490"}
		case "slate":
			return svgColorSpec{"rgba(100,116,139,0.13)", "rgba(100,116,139,0.05)", "#64748b", "#334155"}
		case "none":
			return svgColorSpec{"none", "none", "#94a3b8", "#0f172a"}
		default: // blue
			return svgColorSpec{"rgba(59,130,246,0.14)", "rgba(59,130,246,0.06)", "#2563eb", "#1d4ed8"}
		}
	}
	switch key {
	case "emerald":
		return svgColorSpec{"rgba(16,185,129,0.18)", "rgba(16,185,129,0.09)", "#10b981", "#6ee7b7"}
	case "purple":
		return svgColorSpec{"rgba(168,85,247,0.18)", "rgba(168,85,247,0.09)", "#a855f7", "#d8b4fe"}
	case "amber":
		return svgColorSpec{"rgba(245,158,11,0.20)", "rgba(245,158,11,0.09)", "#f59e0b", "#fcd34d"}
	case "rose":
		return svgColorSpec{"rgba(244,63,94,0.18)", "rgba(244,63,94,0.09)", "#f43f5e", "#fda4af"}
	case "cyan":
		return svgColorSpec{"rgba(6,182,212,0.18)", "rgba(6,182,212,0.09)", "#06b6d4", "#67e8f9"}
	case "slate":
		return svgColorSpec{"rgba(148,163,184,0.16)", "rgba(148,163,184,0.08)", "#64748b", "#cbd5e1"}
	case "none":
		return svgColorSpec{"none", "none", "#64748b", "#e6edf3"}
	default: // blue
		return svgColorSpec{"rgba(59,130,246,0.18)", "rgba(59,130,246,0.09)", "#3b82f6", "#93c5fd"}
	}
}

func dirX(side string) float64 {
	if side == "left" {
		return -1
	}
	if side == "right" {
		return 1
	}
	return 0
}

func dirY(side string) float64 {
	if side == "top" {
		return -1
	}
	if side == "bottom" {
		return 1
	}
	return 0
}

func formatSVGEdgeLabel(data SavedEREdgeData, mode string) string {
	if mode == "hidden" {
		return ""
	}
	pairs := EdgeColumnPairs(data)
	note := strings.TrimSpace(data.Note)
	if data.Origin == "annotation" {
		return ClipDisplayText(note, 18)
	}
	if mode == "full" {
		var ps []string
		for _, p := range pairs {
			ps = append(ps, fmt.Sprintf("%s→%s", defaultIfEmpty(p.SourceColumn, "*"), defaultIfEmpty(p.TargetColumn, "*")))
		}
		var parts []string
		if data.Cardinality != "" && data.Origin == "custom" {
			parts = append(parts, "["+data.Cardinality+"]")
		}
		if note != "" {
			parts = append(parts, note)
		}
		if len(ps) > 0 {
			parts = append(parts, strings.Join(ps, " & "))
		}
		return strings.Join(parts, " ")
	}
	if data.Origin == "custom" {
		card := defaultIfEmpty(data.Cardinality, "N:1")
		if note != "" {
			return card + " · " + ClipDisplayText(note, 14)
		}
		if len(pairs) > 1 {
			return fmt.Sprintf("%s · %d列", card, len(pairs))
		}
		return card
	}
	if len(pairs) > 1 {
		return fmt.Sprintf("FK · %d列", len(pairs))
	}
	return "FK"
}

var (
	reVarcharLong = regexp.MustCompile(`(?i)^character\s+varying\b`)
	reCharLong    = regexp.MustCompile(`(?i)^character\b`)
	reDoubleLong  = regexp.MustCompile(`(?i)^double\s+precision\b`)
)

func formatCompactDataTypeGo(raw string) string {
	s := strings.TrimSpace(raw)
	s = reVarcharLong.ReplaceAllString(s, "varchar")
	s = reCharLong.ReplaceAllString(s, "char")
	s = reDoubleLong.ReplaceAllString(s, "double")
	return s
}

func defaultIfEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func sanitizeFilenamePart(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', ' ', '\t', '\n':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), "_")
}

func escapeMarkdownCell(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}

func scenarioCategoryLabel(cat string) string {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "sample_data":
		return "联动示例"
	case "design_decision":
		return "设计决策"
	case "edge_case":
		return "边界异常"
	case "migration":
		return "演进迁移"
	default:
		return "业务用例"
	}
}

func formatScenarioMarkdownBody(md string) string {
	if !strings.Contains(md, "[[") {
		return strings.TrimSpace(md)
	}
	lines := strings.Split(md, "\n")
	inFence := false
	fence := ""
	for li, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			m := trimmed[:3]
			if !inFence {
				inFence = true
				fence = m
				continue
			} else if m == fence {
				inFence = false
				fence = ""
				continue
			}
		}
		if inFence || !strings.Contains(line, "[[") {
			continue
		}
		var sb strings.Builder
		n := len(line)
		for i := 0; i < n; {
			if line[i] == '`' {
				tickLen := 1
				for i+tickLen < n && line[i+tickLen] == '`' {
					tickLen++
				}
				closeMarker := line[i : i+tickLen]
				endIdx := strings.Index(line[i+tickLen:], closeMarker)
				if endIdx >= 0 {
					sb.WriteString(line[i : i+tickLen+endIdx+tickLen])
					i = i + tickLen + endIdx + tickLen
					continue
				}
				sb.WriteString(line[i:])
				break
			}
			if i+1 < n && line[i] == '[' && line[i+1] == '[' && (i+2 >= n || line[i+2] != '[') {
				closeIdx := strings.Index(line[i+2:], "]]")
				if closeIdx > 0 {
					inner := strings.TrimSpace(line[i+2 : i+2+closeIdx])
					target, alias := inner, ""
					if bar := strings.IndexByte(inner, '|'); bar >= 0 {
						target = strings.TrimSpace(inner[:bar])
						alias = strings.TrimSpace(inner[bar+1:])
					}
					if target != "" && !strings.ContainsAny(target, " \t:`[]()") && !strings.HasPrefix(target, ":") {
						if alias != "" {
							fmt.Fprintf(&sb, "**%s** (`%s`)", alias, target)
						} else {
							fmt.Fprintf(&sb, "`%s`", target)
						}
						i = i + 2 + closeIdx + 2
						continue
					}
				}
			}
			sb.WriteByte(line[i])
			i++
		}
		lines[li] = sb.String()
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func renderScenariosMarkdownSection(
	b *strings.Builder,
	payload SavedERPayload,
	primaryDB, defaultSch string,
	scenarios []storage.ERScenario,
) {
	b.WriteString("## 业务场景与用例解析\n\n")
	for idx, sc := range scenarios {
		fmt.Fprintf(b, "### %d. %s（%s）\n\n", idx+1, strings.TrimSpace(sc.Title), scenarioCategoryLabel(sc.Category))
		if len(sc.Tags) > 0 {
			fmt.Fprintf(b, "- **业务标签**：`%s`\n", strings.Join(sc.Tags, "` · `"))
		}
		if len(sc.Bindings) > 0 {
			b.WriteString("- **涉及实体与关键字段**：\n")
			for _, bind := range sc.Bindings {
				roleStr := ""
				if strings.TrimSpace(bind.Role) != "" {
					roleStr = " — *" + strings.TrimSpace(bind.Role) + "*"
				}
				colStr := ""
				if len(bind.Columns) > 0 {
					colStr = fmt.Sprintf("（聚焦列：`%s`）", strings.Join(bind.Columns, "`, `"))
				}
				fmt.Fprintf(b, "  - `%s`%s%s\n", bind.Target, roleStr, colStr)
			}
		}
		if len(sc.Tags) > 0 || len(sc.Bindings) > 0 {
			b.WriteByte('\n')
		}
		if body := formatScenarioMarkdownBody(sc.Markdown); body != "" {
			b.WriteString(body)
			b.WriteString("\n\n")
		}
		if len(sc.Steps) > 0 {
			b.WriteString("#### 分步演练故事板\n\n")
			for si, st := range sc.Steps {
				focusPart := ""
				if len(st.FocusTables) > 0 {
					focusPart = fmt.Sprintf("（聚焦：`%s`）", strings.Join(st.FocusTables, "`, `"))
				}
				fmt.Fprintf(b, "%d. **%s**%s", si+1, strings.TrimSpace(st.Title), focusPart)
				if note := strings.TrimSpace(st.Note); note != "" {
					fmt.Fprintf(b, " — %s", strings.ReplaceAll(note, "\n", " "))
				}
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}
		for _, ds := range sc.SampleDatasets {
			if len(ds.Rows) == 0 {
				continue
			}
			caption := strings.TrimSpace(ds.Caption)
			if caption != "" {
				fmt.Fprintf(b, "#### 示例数据：`%s` — %s\n\n", ds.Table, caption)
			} else {
				fmt.Fprintf(b, "#### 示例数据：`%s`\n\n", ds.Table)
			}
			// 列序优先：highlight_columns -> 画布表真实列序 -> 数据行其余键字典序
			var colOrder []string
			seenCol := make(map[string]bool)
			hlSet := make(map[string]bool)
			pushCol := func(c string) {
				c = strings.TrimSpace(c)
				if c == "" {
					return
				}
				low := strings.ToLower(c)
				if !seenCol[low] {
					seenCol[low] = true
					colOrder = append(colOrder, c)
				}
			}
			rowKeysPresent := make(map[string]string)
			for _, r := range ds.Rows {
				for k := range r {
					low := strings.ToLower(strings.TrimSpace(k))
					if _, exists := rowKeysPresent[low]; !exists {
						rowKeysPresent[low] = k
					}
				}
			}
			for _, hc := range ds.HighlightColumns {
				low := strings.ToLower(strings.TrimSpace(hc))
				hlSet[low] = true
				if actual, ok := rowKeysPresent[low]; ok {
					pushCol(actual)
				}
			}
			if nid, _ := resolveTableNodeIDWithScope(payload, primaryDB, defaultSch, ds.Table); nid != "" {
				if node, ok := findTableNode(payload, nid); ok {
					for _, col := range node.Entity.Columns {
						if actual, okK := rowKeysPresent[strings.ToLower(col.Name)]; okK {
							pushCol(actual)
						}
					}
				}
			}
			var restKeys []string
			for _, orig := range rowKeysPresent {
				if !seenCol[strings.ToLower(strings.TrimSpace(orig))] {
					restKeys = append(restKeys, orig)
				}
			}
			sort.Strings(restKeys)
			for _, rk := range restKeys {
				pushCol(rk)
			}
			if len(colOrder) == 0 {
				continue
			}

			b.WriteByte('|')
			for _, col := range colOrder {
				hdr := escapeMarkdownCell(col)
				if hlSet[strings.ToLower(col)] {
					hdr = "**" + hdr + " ★**"
				}
				fmt.Fprintf(b, " %s |", hdr)
			}
			b.WriteString("\n|")
			for range colOrder {
				b.WriteString("---|")
			}
			b.WriteByte('\n')

			for _, r := range ds.Rows {
				// 大小写不敏感读取单元格
				b.WriteByte('|')
				for _, col := range colOrder {
					val, ok := r[col]
					if !ok {
						for rk, rv := range r {
							if strings.EqualFold(rk, col) {
								val = rv
								ok = true
								break
							}
						}
					}
					cell := "*NULL*"
					if ok && val != nil {
						cell = "`" + escapeMarkdownCell(fmt.Sprint(val)) + "`"
					}
					fmt.Fprintf(b, " %s |", cell)
				}
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}
	}
}

func buildERVisualAudit(payload SavedERPayload, rasterizer string, degraded bool) ERVisualAudit {
	diag := AnalyzeERDiagnostics(payload, 0, nil, nil)
	stats := ComputeERStats(payload)
	return ERVisualAudit{
		CanvasWidth:           diag.CanvasWidth,
		CanvasHeight:          diag.CanvasHeight,
		AspectRatio:           diag.AspectRatio,
		TableCount:            stats.TotalTables,
		EdgeCount:             len(payload.Edges),
		GroupCount:            stats.Groups,
		EnumCardCount:         stats.EnumCards,
		Overlaps:              diag.Overlaps,
		GroupOverflows:        diag.GroupOverflows,
		GroupHeaderCollisions: diag.GroupHeaderCollisions,
		BorderCrossings:       diag.BorderCrossings,
		IsolatedTables:        diag.IsolatedTables,
		Rasterizer:            rasterizer,
		DegradedToSVG:         degraded,
	}
}

var (
	reSVGWidthAttr  = regexp.MustCompile(`\bwidth="(\d+)"`)
	reSVGHeightAttr = regexp.MustCompile(`\bheight="(\d+)"`)
)

func parseSVGDimensions(svg string) (int, int) {
	header := svg
	if len(header) > 512 {
		header = header[:512]
	}
	w, h := 1400, 900
	if m := reSVGWidthAttr.FindStringSubmatch(header); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
			w = v
		}
	}
	if m := reSVGHeightAttr.FindStringSubmatch(header); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
			h = v
		}
	}
	return w, h
}

// tryRasterizeSVGToPNG 零 CGO 纯外部进程按需探测将矢量 SVG 光栅化为 PNG（5 秒硬超时，无任何编译期 C 依赖）
func tryRasterizeSVGToPNG(svgContent string, maxWidth int) ([]byte, string, error) {
	if maxWidth <= 0 {
		maxWidth = 1800
	}
	if maxWidth > 3200 {
		maxWidth = 3200
	}
	svgW, svgH := parseSVGDimensions(svgContent)
	targetW := svgW
	if targetW > maxWidth {
		targetW = maxWidth
	}
	if targetW < 480 {
		targetW = 480
	}
	targetH := int(math.Round(float64(svgH) * (float64(targetW) / float64(max(1, svgW)))))
	if targetH > 3200 {
		targetH = 3200
	}

	tmpDir, err := os.MkdirTemp("", "dbstudio-er-raster-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmpDir)

	svgPath := filepath.Join(tmpDir, "diagram.svg")
	pngPath := filepath.Join(tmpDir, "diagram.png")
	if err := os.WriteFile(svgPath, []byte(svgContent), 0o600); err != nil {
		return nil, "", err
	}

	isPNG := func(b []byte) bool {
		return len(b) > 8 && bytes.Equal(b[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	}

	// 1. 首选高速纯 Rust SVG 引擎 resvg
	if bin, lErr := exec.LookPath("resvg"); lErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, bin, "-w", strconv.Itoa(targetW), svgPath, pngPath)
		_ = cmd.Run()
		cancel()
		if data, rErr := os.ReadFile(pngPath); rErr == nil && isPNG(data) {
			return data, "resvg", nil
		}
	}

	// 2. 次选 librsvg 命令行工具 rsvg-convert
	if bin, lErr := exec.LookPath("rsvg-convert"); lErr == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, bin, "-w", strconv.Itoa(targetW), "-f", "png", "-o", pngPath, svgPath)
		_ = cmd.Run()
		cancel()
		if data, rErr := os.ReadFile(pngPath); rErr == nil && isPNG(data) {
			return data, "rsvg-convert", nil
		}
	}

	// 3. 备选本机无头浏览器（100% 离线 file:// 本地渲染，自带完整中文字体栈支持）
	browserBins := []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "microsoft-edge", "msedge"}
	for _, cand := range browserBins {
		bin, lErr := exec.LookPath(cand)
		if lErr != nil {
			continue
		}
		htmlWrapper := fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><style>html,body{margin:0;padding:0;overflow:hidden;background:transparent;}svg{width:%dpx;height:%dpx;display:block;}</style></head><body>%s</body></html>`,
			targetW, targetH, svgContent)
		htmlPath := filepath.Join(tmpDir, "diagram.html")
		if wErr := os.WriteFile(htmlPath, []byte(htmlWrapper), 0o600); wErr != nil {
			continue
		}
		fileURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(htmlPath)}).String()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		cmd := exec.CommandContext(ctx, bin,
			"--headless",
			"--disable-gpu",
			"--no-sandbox",
			"--disable-dev-shm-usage",
			"--no-first-run",
			"--hide-scrollbars",
			fmt.Sprintf("--window-size=%d,%d", targetW, max(320, targetH)),
			"--screenshot="+pngPath,
			fileURL,
		)
		_ = cmd.Run()
		cancel()
		if data, rErr := os.ReadFile(pngPath); rErr == nil && isPNG(data) {
			return data, "headless-" + cand, nil
		}
	}

	return nil, "", fmt.Errorf("未检测到可用的 resvg、rsvg-convert 或本机无头 Chromium/Edge")
}

func pngRasterizerInstallHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "宿主机安装提示（macOS）：执行 `brew install librsvg` 即可解锁高清 PNG 视觉自检"
	case "windows":
		return "宿主机安装提示（Windows）：执行 `winget install resvg` 或确保已安装 Edge/Chrome 即可解锁高清 PNG 视觉自检"
	default:
		return "宿主机安装提示（Linux）：Debian/Ubuntu 执行 `sudo apt install -y librsvg2-bin fonts-noto-cjk`，RHEL/Rocky/CentOS 执行 `sudo dnf install -y librsvg2-tools google-noto-sans-cjk-sc-fonts` 即可 10 秒解锁高清中文 PNG 视觉自检"
	}
}
