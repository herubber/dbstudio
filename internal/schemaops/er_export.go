package schemaops

import (
	"context"
	"fmt"
	"html"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	svgFontSans = "'PingFang SC','Noto Sans SC','Microsoft YaHei',system-ui,-apple-system,sans-serif"
	svgFontMono = "'JetBrains Mono','Fira Code',Consolas,'Courier New',monospace"
)

// ERExportResult ER 图多格式导出结果
type ERExportResult struct {
	DiagramID  string   `json:"diagram_id,omitempty"`
	Name       string   `json:"name"`
	Format     string   `json:"format" enum:"mermaid,svg,ddl,markdown"`
	Dialect    string   `json:"dialect,omitempty"`
	Filename   string   `json:"filename"`
	Content    string   `json:"content"`
	Statements []string `json:"statements,omitempty"` // format=ddl 时的独立语句数组
	Warnings   []string `json:"warnings,omitempty"`
}

// ExportERDiagramOptions ER 图导出参数
type ExportERDiagramOptions struct {
	Format        string         // mermaid | svg | ddl | markdown
	TargetDialect core.DialectId // format=ddl 时目标方言（留空使用图归属 driver，兜底 postgres）
	DDLScope      string         // draft_only(默认，仅导出草稿表+planned_fk) | all(全部表+外键)
	Theme         string         // svg 主题：dark(默认) | light
	IncludeLegend bool           // svg 是否包含底部全语义矢量图例栏
}

// SVGRenderOptions 后端纯矢量 SVG 渲染参数（同时供 MCP 导出、Web SVG 导出与前端 2x PNG 栅格化共用）
type SVGRenderOptions struct {
	Theme         string // dark(默认) | light
	IncludeLegend bool
}

// RenderERPayloadRequest 前端画布无状态实时渲染请求（零副作用，支持未保存与 dirty 画布导出最新产物）
type RenderERPayloadRequest struct {
	Name          string         `json:"name,omitempty"`
	Description   string         `json:"description,omitempty"`
	ConnName      string         `json:"conn_name,omitempty"`
	Database      string         `json:"database,omitempty"`
	Schema        string         `json:"schema,omitempty"`
	Driver        string         `json:"driver,omitempty"`
	Format        string         `json:"format" enum:"mermaid,svg,ddl,markdown"`
	TargetDialect string         `json:"target_dialect,omitempty"`
	DDLScope      string         `json:"ddl_scope,omitempty" enum:"draft_only,all"`
	Theme         string         `json:"theme,omitempty" enum:"dark,light"`
	IncludeLegend bool           `json:"include_legend,omitempty"`
	Payload       SavedERPayload `json:"payload"`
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
		Format:        req.Format,
		TargetDialect: core.DialectId(strings.TrimSpace(req.TargetDialect)),
		DDLScope:      req.DDLScope,
		Theme:         req.Theme,
		IncludeLegend: req.IncludeLegend,
	})
}

// LayoutERPayload 无状态执行后端权威混合排版 + 分组自动包框 + 边锚点优化 + 几何体检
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
	for i := range p.Edges {
		OptimizeEdgeHandles(&p.Edges[i], p, "auto", "auto")
	}
	diag := AnalyzeERDiagnostics(p, 0, nil, nil)
	return LayoutERPayloadResult{
		Payload:     p,
		Diagnostics: diag,
	}
}

func renderERPayloadCore(rec storage.SavedERDiagram, payload SavedERPayload, opts ExportERDiagramOptions) (ERExportResult, error) {
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "mermaid"
	}
	baseName := sanitizeFilenamePart(rec.Name)
	if baseName == "" {
		baseName = "er_diagram"
	}

	switch format {
	case "mermaid":
		return ERExportResult{
			Name:     rec.Name,
			Format:   "mermaid",
			Filename: baseName + ".mmd",
			Content:  RenderERMermaid(payload),
		}, nil

	case "svg":
		return ERExportResult{
			Name:     rec.Name,
			Format:   "svg",
			Filename: baseName + ".svg",
			Content: RenderERSVGWithOptions(payload, SVGRenderOptions{
				Theme:         opts.Theme,
				IncludeLegend: opts.IncludeLegend,
			}),
		}, nil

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
		return ERExportResult{
			Name:       rec.Name,
			Format:     "ddl",
			Dialect:    string(dial),
			Filename:   baseName + "_" + string(dial) + ".sql",
			Content:    content,
			Statements: stmts,
			Warnings:   warns,
		}, nil

	case "markdown":
		return ERExportResult{
			Name:     rec.Name,
			Format:   "markdown",
			Filename: baseName + "_design.md",
			Content:  RenderERDesignMarkdown(rec, payload),
		}, nil

	default:
		return ERExportResult{}, core.NewError(core.CodeBadRequest, "不支持的导出格式: "+format+"（支持 mermaid / svg / ddl / markdown）", nil)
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

// RenderERDesignMarkdown 复用既有 RenderDictionaryMarkdown 产出完整架构设计说明文档（分组 + Mermaid + 关系矩阵 + 枚举字典 + 批注 + 数据字典）
func RenderERDesignMarkdown(rec storage.SavedERDiagram, payload SavedERPayload) string {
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

	type svgGeom struct {
		x, y, w, h  float64
		colY        map[string]float64
		visibleCols []ERColumn
		hiddenCols  int
		isTable     bool
		entity      ERNode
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
		w, h, colY := EstimateERCardSize(n, payload.Options, linkedByNode[n.ID])
		vis, hid := VisibleEntityColumns(n.Entity, payload.Options.CompactColumns, linkedByNode[n.ID])
		geomMap[n.ID] = svgGeom{
			x: n.Position.X, y: n.Position.Y, w: w, h: h,
			colY: colY, visibleCols: vis, hiddenCols: hid, isTable: true, entity: n.Entity,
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

	// 1. 底层业务分组框与横向分层泳道
	for _, g := range groupAnnos {
		gm := geomMap[g.ID]
		pal := svgPaletteForTheme(g.Data.Color, th.isLight)
		isLane := strings.EqualFold(g.Data.ZoneStyle, "lane")
		dash := ""
		if !isLane && g.Data.BorderStyle == "dashed" {
			dash = ` stroke-dasharray="6 4"`
		}
		px, py := gm.x+shiftX, gm.y+shiftY
		lines = append(lines, fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, px, py))
		if isLane {
			lines = append(lines,
				fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.2"/>`, gm.w, gm.h, pal.groupFill, pal.stroke),
				fmt.Sprintf(`  <rect width="4" height="%.0f" rx="2" fill="%s"/>`, gm.h, pal.stroke),
				fmt.Sprintf(`  <rect x="4" width="%.0f" height="30" rx="6" fill="%s"/>`, math.Max(10, gm.w-4), pal.fill),
				fmt.Sprintf(`  <text x="16" y="19" fill="%s" font-size="12" font-weight="700" font-family="%s">%s</text>`, pal.text, svgFontSans, esc(ClipDisplayText(defaultIfEmpty(g.Data.Title, "业务分层泳道"), int(gm.w/9)))),
			)
		} else {
			lines = append(lines,
				fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="12" fill="%s" stroke="%s" stroke-width="1.5"%s/>`, gm.w, gm.h, pal.groupFill, pal.stroke, dash),
				fmt.Sprintf(`  <rect width="%.0f" height="30" rx="12" fill="%s"/>`, gm.w, pal.fill),
				fmt.Sprintf(`  <circle cx="14" cy="15" r="4" fill="%s"/>`, pal.stroke),
				fmt.Sprintf(`  <text x="26" y="19" fill="%s" font-size="12" font-weight="600" font-family="%s">%s</text>`, pal.text, svgFontSans, esc(ClipDisplayText(defaultIfEmpty(g.Data.Title, "业务分组"), int(gm.w/9)))),
			)
		}
		if g.Data.Description != "" {
			lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="19" text-anchor="end" fill="%s" font-size="10.5" font-family="%s">%s</text>`, gm.w-12, th.subText, svgFontSans, esc(ClipDisplayText(g.Data.Description, int(gm.w/12)))))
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

	// 2. 中层连线（支持 smoothstep / bezier / Crow's Foot 纯几何端点 / 双向批注连线）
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
			ly = (py1+py2)/2 - 6 + spread*14
		}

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
			lines = append(lines, fmt.Sprintf(`<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" font-size="10" font-family="%s">%s</text>`, lx, ly, stroke, svgFontSans, esc(lbl)))
		}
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
			fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, px, py),
			fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.3"%s/>`, g.w, g.h, th.cardFill, cardStroke, cardDash),
			fmt.Sprintf(`  <rect width="%.0f" height="30" rx="8" fill="%s"/>`, g.w, headerFill),
		)
		if accentBar != "" {
			lines = append(lines, fmt.Sprintf(`  <rect width="%.0f" height="3.5" rx="2" fill="%s"/>`, g.w, accentBar))
		}
		title := n.Entity.Table
		if multiSchema && n.Entity.Schema != "" {
			title = n.Entity.Schema + "." + n.Entity.Table
		}
		if n.Entity.IsDraft {
			title = "[草稿] " + title
		} else if badge := FormatNodeSourceBadge(n.Entity, ""); badge != "" {
			title = "[" + badge + "] " + title
		}
		lines = append(lines, fmt.Sprintf(`  <text x="12" y="20" fill="%s" font-size="12" font-weight="600" font-family="%s">%s</text>`, titleColor, svgFontSans, esc(ClipDisplayText(title, maxUnits))))

		if !n.Collapsed {
			cy := 34.0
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
				nameBudget := max(14, maxUnits-14)
				typeBudget := max(10, int(g.w*0.44/6.5))
				lines = append(lines,
					fmt.Sprintf(`  <text x="12" y="%.0f" fill="%s" font-size="11" font-family="%s">%s</text>`, cy+15, th.colText, svgFontMono, esc(ClipDisplayText(prefix+c.Name, nameBudget))),
					fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="10" font-family="%s">%s</text>`, g.w-10, cy+15, th.subText, svgFontMono, esc(ClipDisplayText(compactT, typeBudget))),
				)
				if payload.Options.ShowComments && strings.TrimSpace(c.Comment) != "" {
					lines = append(lines, fmt.Sprintf(`  <text x="18" y="%.0f" fill="%s" font-size="9.5" font-family="%s">%s</text>`, cy+29, th.mutedText, svgFontSans, esc(ClipDisplayText(c.Comment, maxUnits+6))))
				}
				cy += rowH
			}
			if g.hiddenCols > 0 {
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="middle" fill="%s" font-size="10" font-family="%s">已折叠 %d 个普通列</text>`, g.w/2, cy+14, th.mutedText, svgFontSans, g.hiddenCols))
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
		lines = append(lines, fmt.Sprintf(`<g transform="translate(%.0f,%.0f)">`, px, py))
		switch a.Type {
		case "enumCard":
			lines = append(lines,
				fmt.Sprintf(`  <rect width="%.0f" height="%.0f" rx="8" fill="%s" stroke="%s" stroke-width="1.3"/>`, g.w, g.h, th.cardFill, pal.stroke),
				fmt.Sprintf(`  <rect width="%.0f" height="30" rx="8" fill="%s"/>`, g.w, pal.fill),
				fmt.Sprintf(`  <polygon points="12,11 17,15 12,19 7,15" fill="%s"/>`, pal.stroke),
				fmt.Sprintf(`  <text x="23" y="19" fill="%s" font-size="11.5" font-weight="700" font-family="%s">%s</text>`, pal.text, svgFontSans, esc(ClipDisplayText(defaultIfEmpty(a.Data.Title, "枚举字典"), int(g.w/9)))),
			)
			if a.Data.TargetColumn != "" {
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="19" text-anchor="end" fill="%s" font-size="9.5" font-family="%s">%s</text>`, g.w-10, th.subText, svgFontMono, esc(ClipDisplayText(a.Data.TargetColumn, 14))))
			}
			rowY := 34.0
			for idx, item := range a.Data.EnumItems {
				if idx > 0 {
					lines = append(lines, fmt.Sprintf(`  <line x1="8" y1="%.0f" x2="%.0f" y2="%.0f" stroke="%s" stroke-opacity="0.25" stroke-width="0.8"/>`, rowY, g.w-8, rowY, pal.stroke))
				}
				lbl := item.Label
				if item.Note != "" {
					lbl += " · " + item.Note
				}
				lines = append(lines,
					fmt.Sprintf(`  <text x="10" y="%.0f" fill="%s" font-size="10.5" font-weight="600" font-family="%s">%s</text>`, rowY+15, pal.text, svgFontMono, esc(ClipDisplayText(item.Code, 14))),
					fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="end" fill="%s" font-size="10.5" font-family="%s">%s</text>`, g.w-10, rowY+15, th.colText, svgFontSans, esc(ClipDisplayText(lbl, int((g.w-76)/6.5)))),
				)
				rowY += 22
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
			for i, ln := range strings.Split(a.Data.Text, "\n") {
				ty := 12 + fs + float64(i)*(fs+5)
				if ty > g.h-4 {
					break
				}
				lines = append(lines, fmt.Sprintf(`  <text x="%.0f" y="%.0f" text-anchor="%s" fill="%s" font-size="%.0f" font-family="%s">%s</text>`, tx, ty, anchor, fill, fs, svgFontSans, esc(ClipDisplayText(ln, int(g.w/7.2)))))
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
