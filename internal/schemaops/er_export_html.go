package schemaops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"strings"

	"github.com/herubber/dbstudio/internal/storage"
)

type htmlExportNodeDetail struct {
	ID            string                  `json:"id"`
	Schema        string                  `json:"schema,omitempty"`
	Table         string                  `json:"table"`
	Comment       string                  `json:"comment,omitempty"`
	IsDraft       bool                    `json:"is_draft,omitempty"`
	SourceBadge   string                  `json:"source_badge,omitempty"`
	EstimatedRows *int64                  `json:"estimated_rows,omitempty"`
	HeatBadge     *ERTableHeatBadge       `json:"heat_badge,omitempty"`
	Guardrails    []ERTableGuardrail      `json:"guardrails,omitempty"`
	Columns       []ERColumn              `json:"columns"`
	Indexes       []htmlExportIndexDetail `json:"indexes,omitempty"`
	Checks        []htmlExportCheckDetail `json:"checks,omitempty"`
	PrimaryKey    []string                `json:"primary_key,omitempty"`
}

type htmlExportIndexDetail struct {
	Name      string   `json:"name"`
	Unique    bool     `json:"unique,omitempty"`
	Primary   bool     `json:"primary,omitempty"`
	Columns   []string `json:"columns"`
	IndexType string   `json:"index_type,omitempty"`
	OpClass   string   `json:"op_class,omitempty"`
	Where     string   `json:"where,omitempty"`
}

type htmlExportCheckDetail struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

type htmlExportScenario struct {
	ID             string                            `json:"id"`
	Title          string                            `json:"title"`
	Category       string                            `json:"category"`
	CategoryLabel  string                            `json:"category_label"`
	Tags           []string                          `json:"tags,omitempty"`
	Bindings       []htmlExportBinding               `json:"bindings,omitempty"`
	Markdown       string                            `json:"markdown,omitempty"`
	SampleDatasets []storage.ERScenarioSampleDataset `json:"sample_datasets,omitempty"`
	Steps          []htmlExportStep                  `json:"steps,omitempty"`
}

type htmlExportBinding struct {
	Target  string   `json:"target"`
	NodeID  string   `json:"node_id,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Role    string   `json:"role,omitempty"`
}

type htmlExportStep struct {
	Title             string                           `json:"title"`
	Note              string                           `json:"note,omitempty"`
	StepKind          string                           `json:"step_kind,omitempty"`
	BlockedRule       string                           `json:"blocked_rule,omitempty"`
	BlockedError      string                           `json:"blocked_error,omitempty"`
	FocusTables       []string                         `json:"focus_tables,omitempty"`
	FocusNodeIDs      []string                         `json:"focus_node_ids,omitempty"`
	FocusColumns      map[string][]string              `json:"focus_columns,omitempty"`
	HighlightDatasets []int                            `json:"highlight_datasets,omitempty"`
	RowHighlights     []storage.ERScenarioRowHighlight `json:"row_highlights,omitempty"`
}

type htmlExportPayload struct {
	Title           string                    `json:"title"`
	Description     string                    `json:"description,omitempty"`
	Database        string                    `json:"database,omitempty"`
	Schema          string                    `json:"schema,omitempty"`
	Driver          string                    `json:"driver,omitempty"`
	InitialTheme    string                    `json:"initial_theme"`
	InitialAudience string                    `json:"initial_audience"`
	Stats           ERDiagramStats            `json:"stats"`
	SemanticMeta    []ERColumnSemanticTagInfo `json:"semantic_meta"`
	Nodes           []htmlExportNodeDetail    `json:"nodes"`
	Scenarios       []htmlExportScenario      `json:"scenarios"`
}

// safeInlineJSON 将结构体编码为可安全内嵌进 HTML <script type="application/json"> 的纯 JSON 文本，
// 转义 <, >, &, U+2028, U+2029，彻底阻断任何 </script> 标签闭合或 XSS 注入。
func safeInlineJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
	s := strings.TrimSpace(buf.String())
	s = strings.ReplaceAll(s, "\u2028", `\u2028`)
	s = strings.ReplaceAll(s, "\u2029", `\u2029`)
	return s
}

// RenderERInteractiveHTML 渲染 100% 离线零外网 CDN 的单文件交互式 ER 架构文档包。
// 严格遵守红线 8（零外网 CDN）与安全防线（服务端 html.EscapeString + 浏览器侧纯 DOM textContent / 转义输出防 XSS）。
func RenderERInteractiveHTML(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	scenarios []storage.ERScenario,
	theme string,
	includeLegend bool,
) string {
	return RenderERInteractiveHTMLWithOptions(rec, payload, scenarios, theme, "", includeLegend)
}

// RenderERInteractiveHTMLWithOptions 支持指定 audience_mode（developer / business）的离线交互式 HTML 导出
func RenderERInteractiveHTMLWithOptions(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	scenarios []storage.ERScenario,
	theme string,
	audienceMode string,
	includeLegend bool,
) string {
	return RenderERInteractiveHTMLFull(rec, payload, scenarios, ExportERDiagramOptions{
		Theme:         theme,
		AudienceMode:  audienceMode,
		IncludeLegend: includeLegend,
	})
}

// RenderERInteractiveHTMLFull 生成带「研发视图 ⇄ 大白话视图」秒切、「▶ 自动播放故事板导览」、防呆红线与体量角标的 100% 离线交互式 HTML 手册
func RenderERInteractiveHTMLFull(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	scenarios []storage.ERScenario,
	opts ExportERDiagramOptions,
) string {
	initTheme := "dark"
	if strings.EqualFold(strings.TrimSpace(opts.Theme), "light") {
		initTheme = "light"
	}
	initAudience := "developer"
	effAud := strings.TrimSpace(opts.AudienceMode)
	if effAud == "" {
		effAud = strings.TrimSpace(payload.Options.AudienceMode)
	}
	if strings.EqualFold(effAud, "business") {
		initAudience = "business"
	}

	// 双视图（研发版 / 大白话业务版）分别做零重叠临时排版后预渲染矢量 SVG，浏览器端一键秒切且 100% 零压盖
	devPayload := PreparePayloadForVisualExport(payload, "developer", opts.ShowGuardrails, opts.ShowRowCounts, rec.Database, rec.Schema)
	bizPayload := PreparePayloadForVisualExport(payload, "business", opts.ShowGuardrails, opts.ShowRowCounts, rec.Database, rec.Schema)
	svgDevDark := RenderERSVGWithOptions(devPayload, SVGRenderOptions{Theme: "dark", AudienceMode: "developer", ShowGuardrails: opts.ShowGuardrails, ShowRowCounts: opts.ShowRowCounts, IncludeLegend: opts.IncludeLegend})
	svgDevLight := RenderERSVGWithOptions(devPayload, SVGRenderOptions{Theme: "light", AudienceMode: "developer", ShowGuardrails: opts.ShowGuardrails, ShowRowCounts: opts.ShowRowCounts, IncludeLegend: opts.IncludeLegend})
	svgBizDark := RenderERSVGWithOptions(bizPayload, SVGRenderOptions{Theme: "dark", AudienceMode: "business", ShowGuardrails: opts.ShowGuardrails, ShowRowCounts: opts.ShowRowCounts, IncludeLegend: opts.IncludeLegend})
	svgBizLight := RenderERSVGWithOptions(bizPayload, SVGRenderOptions{Theme: "light", AudienceMode: "business", ShowGuardrails: opts.ShowGuardrails, ShowRowCounts: opts.ShowRowCounts, IncludeLegend: opts.IncludeLegend})

	nodes := make([]htmlExportNodeDetail, 0, len(payload.Nodes))
	for _, n := range payload.Nodes {
		var pks []string
		for _, c := range n.Entity.Columns {
			if c.IsPrimaryKey {
				pks = append(pks, c.Name)
			}
		}
		idxs := make([]htmlExportIndexDetail, 0, len(n.Entity.Indexes))
		for _, ix := range n.Entity.Indexes {
			idxs = append(idxs, htmlExportIndexDetail{
				Name:      ix.Name,
				Unique:    ix.Unique,
				Primary:   ix.Primary,
				Columns:   ix.Columns,
				IndexType: ix.IndexType,
				OpClass:   ix.OpClass,
				Where:     ix.Where,
			})
		}
		chks := make([]htmlExportCheckDetail, 0, len(n.Entity.Checks))
		for _, ck := range n.Entity.Checks {
			chks = append(chks, htmlExportCheckDetail{
				Name:       ck.Name,
				Expression: ck.Expression,
			})
		}
		nodes = append(nodes, htmlExportNodeDetail{
			ID:            n.ID,
			Schema:        n.Entity.Schema,
			Table:         n.Entity.Table,
			Comment:       n.Entity.Comment,
			IsDraft:       n.Entity.IsDraft,
			SourceBadge:   FormatNodeSourceBadge(n.Entity, rec.ConnID),
			EstimatedRows: n.Entity.EstimatedRows,
			HeatBadge:     ComputeTableHeatBadge(n.Entity),
			Guardrails:    ExtractTableGuardrails(n.Entity),
			Columns:       n.Entity.Columns,
			Indexes:       idxs,
			Checks:        chks,
			PrimaryKey:    pks,
		})
	}

	outScenarios := make([]htmlExportScenario, 0, len(scenarios))
	for _, sc := range scenarios {
		binds := make([]htmlExportBinding, 0, len(sc.Bindings))
		for _, b := range sc.Bindings {
			nid, _ := resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, b.Target)
			binds = append(binds, htmlExportBinding{
				Target:  b.Target,
				NodeID:  nid,
				Columns: b.Columns,
				Role:    b.Role,
			})
		}
		steps := make([]htmlExportStep, 0, len(sc.Steps))
		for _, st := range sc.Steps {
			var focusIDs []string
			seenID := make(map[string]bool)
			for _, ft := range st.FocusTables {
				if nid, _ := resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, ft); nid != "" && !seenID[nid] {
					seenID[nid] = true
					focusIDs = append(focusIDs, nid)
				}
			}
			steps = append(steps, htmlExportStep{
				Title:             st.Title,
				Note:              st.Note,
				StepKind:          st.StepKind,
				BlockedRule:       st.BlockedRule,
				BlockedError:      st.BlockedError,
				FocusTables:       st.FocusTables,
				FocusNodeIDs:      focusIDs,
				FocusColumns:      st.FocusColumns,
				HighlightDatasets: st.HighlightDatasets,
				RowHighlights:     st.RowHighlights,
			})
		}
		outScenarios = append(outScenarios, htmlExportScenario{
			ID:             sc.ID,
			Title:          sc.Title,
			Category:       sc.Category,
			CategoryLabel:  scenarioCategoryLabel(sc.Category),
			Tags:           sc.Tags,
			Bindings:       binds,
			Markdown:       sc.Markdown,
			SampleDatasets: sc.SampleDatasets,
			Steps:          steps,
		})
	}

	meta := htmlExportPayload{
		Title:           defaultIfEmpty(rec.Name, "DBStudio ER 架构文档"),
		Description:     rec.Description,
		Database:        rec.Database,
		Schema:          rec.Schema,
		Driver:          rec.Driver,
		InitialTheme:    initTheme,
		InitialAudience: initAudience,
		Stats:           ComputeERStats(payload),
		SemanticMeta:    AllowedColumnSemanticTags,
		Nodes:           nodes,
		Scenarios:       outScenarios,
	}

	escTitle := html.EscapeString(meta.Title)
	escDesc := html.EscapeString(meta.Description)
	dataJSON := safeInlineJSON(meta)

	var b strings.Builder
	b.Grow(len(svgDevDark) + len(svgDevLight) + len(svgBizDark) + len(svgBizLight) + len(dataJSON) + 16384)
	fmt.Fprintf(&b, `<!DOCTYPE html>
<html lang="zh-CN" data-theme="%s">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s — DBStudio 离线交互式 ER 架构手册</title>
<style>
:root{--bg:#0d1117;--panel:#161b22;--panel2:#1c232d;--border:#30363d;--text:#e6edf3;--muted:#8b949e;--accent:#3b82f6;--accent-soft:rgba(59,130,246,.16);--amber:#f59e0b;--green:#10b981;--purple:#a855f7;--shadow:0 8px 28px rgba(0,0,0,.4)}
html[data-theme="light"]{--bg:#f8fafc;--panel:#ffffff;--panel2:#f1f5f9;--border:#cbd5e1;--text:#0f172a;--muted:#475569;--accent:#2563eb;--accent-soft:rgba(37,99,235,.12);--amber:#d97706;--green:#059669;--purple:#9333ea;--shadow:0 8px 24px rgba(15,23,42,.12)}
*{box-sizing:border-box}
html,body{margin:0;padding:0;height:100%%;background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,'PingFang SC','Noto Sans SC','Microsoft YaHei',system-ui,sans-serif;font-size:13px;overflow:hidden}
.app{display:flex;flex-direction:column;height:100vh;width:100vw}
.topbar{height:48px;display:flex;align-items:center;gap:10px;padding:0 14px;background:var(--panel);border-bottom:1px solid var(--border);flex-shrink:0;z-index:10}
.brand{display:flex;align-items:center;gap:8px;min-width:0}
.brand h1{margin:0;font-size:14px;font-weight:700;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:340px}
.pill{font-size:11px;padding:2px 7px;border-radius:999px;background:var(--panel2);border:1px solid var(--border);color:var(--muted);white-space:nowrap}
.spacer{flex:1}
.search-box{width:210px;padding:5px 10px;border-radius:6px;border:1px solid var(--border);background:var(--bg);color:var(--text);font-size:12px;outline:none}
.search-box:focus{border-color:var(--accent)}
.btn{cursor:pointer;border:1px solid var(--border);background:var(--panel2);color:var(--text);padding:5px 10px;border-radius:6px;font-size:12px;display:inline-flex;align-items:center;gap:4px;white-space:nowrap;transition:background .15s,border-color .15s}
.btn:hover{border-color:var(--accent);background:var(--accent-soft)}
.btn.active{border-color:var(--accent);background:var(--accent);color:#fff}
.main{flex:1;display:flex;min-height:0;position:relative}
.stage-wrap{flex:1;position:relative;overflow:hidden;background:var(--bg);cursor:grab;user-select:none}
.stage-wrap.dragging{cursor:grabbing}
.stage-inner{position:absolute;top:0;left:0;transform-origin:0 0;will-change:transform}
.stage-inner svg{display:block;pointer-events:auto}
.stage-inner svg .er-node{cursor:pointer;transition:opacity .18s ease,filter .18s ease}
.stage-inner svg .er-edge,.stage-inner svg .er-group,.stage-inner svg .er-anno{transition:opacity .18s ease}
.stage-inner.spotlight-on svg .er-node:not(.is-focus){opacity:.16}
.stage-inner.spotlight-on svg .er-edge:not(.is-focus){opacity:.10}
.stage-inner.spotlight-on svg .er-anno{opacity:.25}
.stage-inner.spotlight-on.spotlight-isolate svg .er-node:not(.is-focus),
.stage-inner.spotlight-on.spotlight-isolate svg .er-edge:not(.is-focus),
.stage-inner.spotlight-on.spotlight-isolate svg .er-anno{opacity:0 !important;pointer-events:none !important}
.stage-inner svg .er-node.is-focus{filter:drop-shadow(0 0 10px rgba(59,130,246,.55))}
.stage-inner svg .er-node.is-pulse{filter:drop-shadow(0 0 16px rgba(245,158,11,.95))}
.spotlight-bar{position:absolute;top:12px;left:50%%;transform:translateX(-50%%);background:var(--panel);border:1px solid var(--accent);border-radius:10px;padding:6px 12px;display:none;align-items:center;gap:10px;box-shadow:var(--shadow);z-index:20;max-width:85%%}
.spotlight-bar.show{display:flex}
.spotlight-title{font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:340px}
.drawer{width:420px;max-width:46vw;background:var(--panel);border-left:1px solid var(--border);display:flex;flex-direction:column;min-height:0;flex-shrink:0;transition:width .18s ease}
.drawer.collapsed{width:0;border-left:none;overflow:hidden}
.tabs{display:flex;border-bottom:1px solid var(--border);padding:0 10px;gap:4px;flex-shrink:0}
.tab{padding:10px 12px;cursor:pointer;font-size:12px;font-weight:600;color:var(--muted);border-bottom:2px solid transparent}
.tab.active{color:var(--accent);border-bottom-color:var(--accent)}
.drawer-body{flex:1;overflow-y:auto;padding:12px 14px}
.card{border:1px solid var(--border);border-radius:8px;padding:10px 12px;margin-bottom:10px;background:var(--panel2)}
.card.clickable{cursor:pointer}
.card.clickable:hover,.card.active{border-color:var(--accent);background:var(--accent-soft)}
.card-title{font-weight:600;font-size:13px;margin:0 0 4px;display:flex;align-items:center;gap:6px;flex-wrap:wrap}
.badge{font-size:10px;padding:1px 6px;border-radius:4px;border:1px solid var(--border);color:var(--muted);background:var(--panel)}
.badge-draft{border-color:var(--amber);color:var(--amber)}
.badge-cat{border-color:var(--accent);color:var(--accent)}
.step-box{border:1px solid var(--accent);border-radius:8px;padding:10px;background:var(--accent-soft);margin:10px 0}
.step-box.blocked{border-color:#ef4444;background:rgba(239,68,68,.12)}
.blocked-alert{margin-top:8px;padding:8px 10px;border-radius:6px;border:1px solid rgba(239,68,68,.55);background:rgba(239,68,68,.10);font-size:11.5px;line-height:1.5}
.blocked-alert .rule-tag{display:inline-block;padding:1px 6px;border-radius:4px;background:rgba(239,68,68,.22);color:#ef4444;font-weight:700;font-family:ui-monospace,Consolas,monospace;font-size:11px;margin-bottom:4px}
.guardrail-pill{border-color:rgba(245,158,11,.55);color:var(--amber);background:rgba(245,158,11,.10)}
.step-head{display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:6px}
.step-dots{display:flex;gap:4px;flex-wrap:wrap;margin:6px 0}
.step-dot{cursor:pointer;min-width:22px;height:22px;padding:0 6px;border-radius:999px;border:1px solid var(--border);background:var(--panel);color:var(--text);font-size:11px;font-weight:600}
.step-dot.active{background:var(--accent);border-color:var(--accent);color:#fff}
.md-body{line-height:1.6;word-break:break-word}
.md-body h1,.md-body h2,.md-body h3,.md-body h4{margin:12px 0 6px;font-size:13px}
.md-body p{margin:6px 0}
.md-body ul,.md-body ol{padding-left:18px;margin:6px 0}
.md-body pre{background:var(--bg);border:1px solid var(--border);border-radius:6px;padding:8px 10px;overflow-x:auto;font-family:ui-monospace,Consolas,monospace;font-size:11.5px}
.md-body code{background:var(--bg);padding:1px 4px;border-radius:4px;font-family:ui-monospace,Consolas,monospace;font-size:11.5px}
.md-body pre code{background:none;padding:0}
.md-body blockquote{margin:6px 0;padding:4px 10px;border-left:3px solid var(--accent);color:var(--muted)}
.entity-link{cursor:pointer;display:inline-block;padding:0 5px;border-radius:4px;background:var(--accent-soft);color:var(--accent);border:1px solid rgba(59,130,246,.35);font-family:ui-monospace,Consolas,monospace;font-size:11.5px;margin:0 1px}
.entity-link:hover{background:var(--accent);color:#fff}
table.grid{width:100%%;border-collapse:collapse;font-size:11.5px;margin:6px 0 12px}
table.grid th,table.grid td{border:1px solid var(--border);padding:4px 7px;text-align:left;vertical-align:top}
table.grid th{background:var(--panel);font-weight:600;white-space:nowrap}
table.grid th.hl{color:var(--amber)}
table.grid td.val-cell{cursor:pointer;font-family:ui-monospace,Consolas,monospace}
table.grid td.val-cell.same-val{background:rgba(245,158,11,.28);outline:1px solid var(--amber);font-weight:700}
table.grid tr.row-added td{background:rgba(16,185,129,.14)}
table.grid tr.row-modified td{background:rgba(245,158,11,.11)}
table.grid tr.row-deprecated td{background:rgba(148,163,184,.12);color:var(--muted);text-decoration:line-through}
table.grid td.cell-changed{background:rgba(245,158,11,.30) !important;outline:1px solid var(--amber);font-weight:700}
.diff-tag{display:inline-block;font-size:10px;padding:0 4px;border-radius:3px;font-weight:700;margin-right:4px;text-decoration:none !important}
.diff-tag.added{background:rgba(16,185,129,.22);color:var(--green);border:1px solid rgba(16,185,129,.45)}
.diff-tag.modified{background:rgba(245,158,11,.22);color:var(--amber);border:1px solid rgba(245,158,11,.45)}
.diff-tag.deprecated{background:rgba(148,163,184,.22);color:var(--muted);border:1px solid var(--border)}
.ds-box{border:1px solid var(--border);border-radius:8px;padding:8px 10px;margin:8px 0;background:var(--panel2);overflow-x:auto}
.ds-box.step-hl{border-color:var(--amber);box-shadow:0 0 0 1px var(--amber)}
.sem-tag{display:inline-block;font-size:10px;padding:1px 5px;border-radius:4px;margin-right:3px;font-weight:600}
.muted{color:var(--muted)}
.mono{font-family:ui-monospace,Consolas,monospace}
.empty{text-align:center;color:var(--muted);padding:28px 12px}
.zoom-hud{position:absolute;bottom:14px;left:14px;background:var(--panel);border:1px solid var(--border);border-radius:8px;padding:4px 8px;display:flex;align-items:center;gap:6px;z-index:10;box-shadow:var(--shadow)}
.svg-slot{display:none}
.svg-slot.active{display:block}
</style>
</head>
<body>
<div class="app">
  <header class="topbar">
    <div class="brand">
      <h1 title="%s">%s</h1>
      <span class="pill" id="metaPill"></span>
    </div>
    <span class="muted" style="font-size:11.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;max-width:260px" title="%s">%s</span>
    <div class="spacer"></div>
    <input class="search-box" id="searchInput" type="search" placeholder="搜索表名 / 注释 / 场景..." autocomplete="off">
    <button class="btn" id="btnAudience" type="button" title="在研发技术视图与大白话业务视图间一键切换">研发视图 ⇄ 大白话</button>
    <button class="btn" id="btnFit" type="button">适应画布</button>
    <button class="btn" id="btnTheme" type="button">切换明暗</button>
    <button class="btn" id="btnDrawer" type="button">侧边栏</button>
  </header>
  <div class="main">
    <div class="stage-wrap" id="stageWrap">
      <div class="spotlight-bar" id="spotlightBar">
        <span class="spotlight-title" id="spotlightTitle"></span>
        <button class="btn" id="btnIsolate" type="button">仅看相关</button>
        <button class="btn" id="btnClearSpot" type="button">退出聚光</button>
      </div>
      <div class="stage-inner" id="stageInner">
        <div class="svg-slot" id="svgDevDark">%s</div>
        <div class="svg-slot" id="svgDevLight">%s</div>
        <div class="svg-slot" id="svgBizDark">%s</div>
        <div class="svg-slot" id="svgBizLight">%s</div>
      </div>
      <div class="zoom-hud">
        <button class="btn" id="btnZoomOut" type="button">-</button>
        <span class="mono" id="zoomPct" style="min-width:44px;text-align:center">100%%</span>
        <button class="btn" id="btnZoomIn" type="button">+</button>
      </div>
    </div>
    <aside class="drawer" id="drawer">
      <div class="tabs">
        <div class="tab active" data-tab="scenarios" id="tabScenarios">场景用例</div>
        <div class="tab" data-tab="tables" id="tabTables">表与约束</div>
      </div>
      <div class="drawer-body" id="drawerBody"></div>
    </aside>
  </div>
</div>
<script id="er-data" type="application/json">%s</script>
<script>
(function(){
  const DATA = JSON.parse(document.getElementById('er-data').textContent || '{}');
  const stageWrap = document.getElementById('stageWrap');
  const stageInner = document.getElementById('stageInner');
  const svgSlots = {
    'developer:dark': document.getElementById('svgDevDark'),
    'developer:light': document.getElementById('svgDevLight'),
    'business:dark': document.getElementById('svgBizDark'),
    'business:light': document.getElementById('svgBizLight')
  };
  const btnAudience = document.getElementById('btnAudience');
  const drawer = document.getElementById('drawer');
  const drawerBody = document.getElementById('drawerBody');
  const searchInput = document.getElementById('searchInput');
  const spotlightBar = document.getElementById('spotlightBar');
  const spotlightTitle = document.getElementById('spotlightTitle');
  const btnIsolate = document.getElementById('btnIsolate');
  const zoomPct = document.getElementById('zoomPct');

  const nodeByID = new Map();
  const nodeByLowerName = new Map();
  (DATA.nodes || []).forEach(n => {
    nodeByID.set(n.id, n);
    nodeByLowerName.set((n.id || '').toLowerCase(), n);
    nodeByLowerName.set((n.table || '').toLowerCase(), n);
    if (n.schema) nodeByLowerName.set((n.schema + '.' + n.table).toLowerCase(), n);
  });
  const semMeta = new Map();
  (DATA.semantic_meta || []).forEach(m => semMeta.set(m.code, m));

  const state = {
    theme: DATA.initial_theme === 'light' ? 'light' : 'dark',
    audience: DATA.initial_audience === 'business' ? 'business' : 'developer',
    tab: (DATA.scenarios && DATA.scenarios.length > 0) ? 'scenarios' : 'tables',
    selectedScenarioID: null,
    activeStepIndex: null,
    autoPlayTimer: null,
    selectedNodeID: null,
    isolate: false,
    highlightValue: null,
    search: '',
    scale: 1,
    tx: 24,
    ty: 24
  };

  function stopAutoPlay() {
    if (state.autoPlayTimer) {
      clearInterval(state.autoPlayTimer);
      state.autoPlayTimer = null;
    }
  }

  function activeSVG() {
    const slot = svgSlots[state.audience + ':' + state.theme] || svgSlots['developer:dark'];
    return slot ? slot.querySelector('svg') : null;
  }

  function applyTheme() {
    document.documentElement.setAttribute('data-theme', state.theme);
    Object.keys(svgSlots).forEach(k => {
      if (svgSlots[k]) svgSlots[k].classList.toggle('active', k === (state.audience + ':' + state.theme));
    });
    if (btnAudience) {
      btnAudience.textContent = state.audience === 'business' ? '大白话视图 ⇄ 切研发' : '研发视图 ⇄ 切大白话';
      btnAudience.classList.toggle('active', state.audience === 'business');
    }
    applySpotlight();
  }

  function applyTransform() {
    stageInner.style.transform = 'translate(' + state.tx.toFixed(1) + 'px,' + state.ty.toFixed(1) + 'px) scale(' + state.scale.toFixed(4) + ')';
    zoomPct.textContent = Math.round(state.scale * 100) + '%%';
  }

  function fitCanvas() {
    const svg = activeSVG();
    if (!svg) return;
    const w = parseFloat(svg.getAttribute('width')) || 1200;
    const h = parseFloat(svg.getAttribute('height')) || 800;
    const rect = stageWrap.getBoundingClientRect();
    const s = Math.min(1, Math.max(0.15, Math.min((rect.width - 48) / w, (rect.height - 48) / h)));
    state.scale = s;
    state.tx = (rect.width - w * s) / 2;
    state.ty = (rect.height - h * s) / 2;
    applyTransform();
  }

  function focusNodeOnCanvas(nodeID, pulse) {
    const svg = activeSVG();
    if (!svg || !nodeID) return;
    const el = svg.querySelector('.er-node[data-node-id="' + CSS.escape(nodeID) + '"]');
    if (!el) return;
    const x = parseFloat(el.getAttribute('data-x') || '0');
    const y = parseFloat(el.getAttribute('data-y') || '0');
    const w = parseFloat(el.getAttribute('data-w') || '240');
    const h = parseFloat(el.getAttribute('data-h') || '160');
    const rect = stageWrap.getBoundingClientRect();
    if (state.scale < 0.72) state.scale = 0.85;
    state.tx = rect.width / 2 - (x + w / 2) * state.scale;
    state.ty = rect.height / 2 - (y + h / 2) * state.scale;
    applyTransform();
    if (pulse) {
      el.classList.add('is-pulse');
      setTimeout(() => el.classList.remove('is-pulse'), 1400);
    }
  }

  function resolveRefNode(ref) {
    if (!ref) return null;
    const raw = ref.split('|')[0].trim().toLowerCase();
    if (nodeByLowerName.has(raw)) return nodeByLowerName.get(raw);
    const parts = raw.split('.');
    if (parts.length >= 2) {
      const prefix = parts.slice(0, -1).join('.');
      if (nodeByLowerName.has(prefix)) return nodeByLowerName.get(prefix);
      if (nodeByLowerName.has(parts[0])) return nodeByLowerName.get(parts[0]);
    }
    return null;
  }

  function getActiveFocusSet() {
    if (!state.selectedScenarioID) return null;
    const sc = (DATA.scenarios || []).find(s => s.id === state.selectedScenarioID);
    if (!sc) return null;
    const set = new Set();
    if (state.activeStepIndex !== null && sc.steps && sc.steps[state.activeStepIndex]) {
      const st = sc.steps[state.activeStepIndex];
      (st.focus_node_ids || []).forEach(id => set.add(id));
      (st.focus_tables || []).forEach(ft => { const n = resolveRefNode(ft); if (n) set.add(n.id); });
    }
    if (set.size === 0) {
      (sc.bindings || []).forEach(b => {
        if (b.node_id) set.add(b.node_id);
        else { const n = resolveRefNode(b.target); if (n) set.add(n.id); }
      });
    }
    return { scenario: sc, nodeIDs: set };
  }

  function applySpotlight() {
    const info = getActiveFocusSet();
    [svgDarkEl, svgLightEl].forEach(slot => {
      const svg = slot.querySelector('svg');
      if (!svg) return;
      svg.querySelectorAll('.er-node,.er-edge').forEach(el => el.classList.remove('is-focus'));
      if (!info) return;
      svg.querySelectorAll('.er-node').forEach(el => {
        if (info.nodeIDs.has(el.getAttribute('data-node-id'))) el.classList.add('is-focus');
      });
      svg.querySelectorAll('.er-edge').forEach(el => {
        const s = el.getAttribute('data-source');
        const t = el.getAttribute('data-target');
        if (info.nodeIDs.has(s) && info.nodeIDs.has(t)) el.classList.add('is-focus');
      });
    });
    const on = !!info;
    stageInner.classList.toggle('spotlight-on', on);
    stageInner.classList.toggle('spotlight-isolate', on && state.isolate);
    spotlightBar.classList.toggle('show', on);
    btnIsolate.classList.toggle('active', state.isolate);
    if (info) {
      let label = '聚光灯：' + info.scenario.title + '（' + info.nodeIDs.size + ' 表）';
      if (state.activeStepIndex !== null && info.scenario.steps && info.scenario.steps[state.activeStepIndex]) {
        label += ' · 步骤 ' + (state.activeStepIndex + 1) + '/' + info.scenario.steps.length;
      }
      spotlightTitle.textContent = label;
    }
  }

  function el(tag, attrs, children) {
    const node = document.createElement(tag);
    if (attrs) {
      Object.entries(attrs).forEach(([k, v]) => {
        if (v === undefined || v === null) return;
        if (k === 'className') node.className = v;
        else if (k === 'text') node.textContent = v;
        else if (k === 'style' && typeof v === 'object') Object.assign(node.style, v);
        else if (k.startsWith('on') && typeof v === 'function') node.addEventListener(k.slice(2).toLowerCase(), v);
        else node.setAttribute(k, String(v));
      });
    }
    if (children) {
      (Array.isArray(children) ? children : [children]).forEach(ch => {
        if (ch === null || ch === undefined) return;
        node.appendChild(typeof ch === 'string' ? document.createTextNode(ch) : ch);
      });
    }
    return node;
  }

  // 纯 DOM 构造离线安全 Markdown（绝不使用 innerHTML，100%% 免疫 XSS）
  function renderSafeInline(parent, text) {
    const tokenRe = /(\[\[[^\]\n]+\]\]|`+"`"+`[^`+"`"+`\n]+`+"`"+`|\*\*[^*\n]+\*\*)/g;
    let last = 0, m;
    while ((m = tokenRe.exec(text)) !== null) {
      if (m.index > last) parent.appendChild(document.createTextNode(text.slice(last, m.index)));
      const tok = m[0];
      if (tok.startsWith('[[') && tok.endsWith(']]')) {
        const inner = tok.slice(2, -2).trim();
        const parts = inner.split('|');
        const target = parts[0].trim();
        const label = (parts[1] || target).trim();
        const resolved = resolveRefNode(target);
        const btn = el('span', {
          className: 'entity-link',
          text: label,
          title: resolved ? '点击在画布定位 ' + resolved.table : target,
          onClick: () => {
            if (resolved) {
              focusNodeOnCanvas(resolved.id, true);
              state.selectedNodeID = resolved.id;
            }
          }
        });
        parent.appendChild(btn);
      } else if (tok.startsWith('`+"`"+`')) {
        parent.appendChild(el('code', { text: tok.slice(1, -1) }));
      } else if (tok.startsWith('**')) {
        parent.appendChild(el('strong', { text: tok.slice(2, -2) }));
      }
      last = tokenRe.lastIndex;
    }
    if (last < text.length) parent.appendChild(document.createTextNode(text.slice(last)));
  }

  function renderSafeMarkdown(md) {
    const wrap = el('div', { className: 'md-body' });
    if (!md) return wrap;
    const lines = md.replace(/\r\n/g, '\n').split('\n');
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      const trim = line.trim();
      if (!trim) { i++; continue; }
      if (trim.startsWith('`+"```"+`')) {
        const codeLines = [];
        i++;
        while (i < lines.length && !lines[i].trim().startsWith('`+"```"+`')) {
          codeLines.push(lines[i]);
          i++;
        }
        i++;
        wrap.appendChild(el('pre', null, el('code', { text: codeLines.join('\n') })));
        continue;
      }
      const hm = trim.match(/^(#{1,4})\s+(.+)$/);
      if (hm) {
        const h = el('h' + hm[1].length);
        renderSafeInline(h, hm[2]);
        wrap.appendChild(h);
        i++;
        continue;
      }
      if (trim.startsWith('> ')) {
        const bq = el('blockquote');
        renderSafeInline(bq, trim.slice(2));
        wrap.appendChild(bq);
        i++;
        continue;
      }
      if (trim.startsWith('|') && i + 1 < lines.length && /^\|[\s:|-]+\|?$/.test(lines[i + 1].trim())) {
        const parseRow = r => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map(c => c.trim());
        const headers = parseRow(line);
        i += 2;
        const tbl = el('table', { className: 'grid' });
        const trH = el('tr');
        headers.forEach(h => { const th = el('th'); renderSafeInline(th, h); trH.appendChild(th); });
        tbl.appendChild(el('thead', null, trH));
        const tbody = el('tbody');
        while (i < lines.length && lines[i].trim().startsWith('|')) {
          const cells = parseRow(lines[i]);
          const tr = el('tr');
          headers.forEach((_, ci) => { const td = el('td'); renderSafeInline(td, cells[ci] || ''); tr.appendChild(td); });
          tbody.appendChild(tr);
          i++;
        }
        tbl.appendChild(tbody);
        wrap.appendChild(tbl);
        continue;
      }
      if (/^[-*+]\s+/.test(trim)) {
        const ul = el('ul');
        while (i < lines.length && /^[-*+]\s+/.test(lines[i].trim())) {
          const li = el('li');
          renderSafeInline(li, lines[i].trim().replace(/^[-*+]\s+/, ''));
          ul.appendChild(li);
          i++;
        }
        wrap.appendChild(ul);
        continue;
      }
      if (/^\d+\.\s+/.test(trim)) {
        const ol = el('ol');
        while (i < lines.length && /^\d+\.\s+/.test(lines[i].trim())) {
          const li = el('li');
          renderSafeInline(li, lines[i].trim().replace(/^\d+\.\s+/, ''));
          ol.appendChild(li);
          i++;
        }
        wrap.appendChild(ol);
        continue;
      }
      const p = el('p');
      renderSafeInline(p, trim);
      wrap.appendChild(p);
      i++;
    }
    return wrap;
  }

  function renderDrawer() {
    document.getElementById('tabScenarios').classList.toggle('active', state.tab === 'scenarios');
    document.getElementById('tabTables').classList.toggle('active', state.tab === 'tables');
    drawerBody.textContent = '';

    if (state.tab === 'scenarios') {
      renderScenariosTab();
    } else {
      renderTablesTab();
    }
  }

  function renderScenariosTab() {
    const list = (DATA.scenarios || []).filter(sc => {
      if (!state.search) return true;
      const q = state.search.toLowerCase();
      return (sc.title || '').toLowerCase().includes(q) || (sc.tags || []).some(t => t.toLowerCase().includes(q));
    });
    if (list.length === 0) {
      drawerBody.appendChild(el('div', { className: 'empty', text: '暂无匹配的业务场景用例' }));
      return;
    }
    const activeSc = list.find(s => s.id === state.selectedScenarioID);
    if (activeSc) {
      drawerBody.appendChild(el('button', {
        className: 'btn',
        style: { marginBottom: '10px' },
        text: '← 返回全部场景 (' + list.length + ')',
        onClick: () => {
          stopAutoPlay();
          state.selectedScenarioID = null;
          state.activeStepIndex = null;
          state.highlightValue = null;
          applySpotlight();
          renderDrawer();
        }
      }));
      drawerBody.appendChild(renderScenarioDetail(activeSc));
      return;
    }

    list.forEach(sc => {
      const card = el('div', {
        className: 'card clickable',
        onClick: () => {
          state.selectedScenarioID = sc.id;
          state.activeStepIndex = (sc.steps && sc.steps.length > 0) ? 0 : null;
          state.highlightValue = null;
          applySpotlight();
          renderDrawer();
          const info = getActiveFocusSet();
          if (info && info.nodeIDs.size > 0) {
            focusNodeOnCanvas(Array.from(info.nodeIDs)[0], false);
          }
        }
      }, [
        el('div', { className: 'card-title' }, [
          el('span', { className: 'badge badge-cat', text: sc.category_label || '用例' }),
          el('span', { text: sc.title })
        ]),
        el('div', { className: 'muted', style: { fontSize: '11.5px', display: 'flex', gap: '8px', flexWrap: 'wrap' } }, [
          el('span', { text: '绑定 ' + (sc.bindings || []).length + ' 表' }),
          (sc.sample_datasets && sc.sample_datasets.length > 0) ? el('span', { text: '示例表 ' + sc.sample_datasets.length }) : null,
          (sc.steps && sc.steps.length > 0) ? el('span', { text: '分步演练 ' + sc.steps.length + ' 步' }) : null
        ])
      ]);
      drawerBody.appendChild(card);
    });
  }

  function renderScenarioDetail(sc) {
    const frag = document.createDocumentFragment();
    frag.appendChild(el('div', { className: 'card-title' }, [
      el('span', { className: 'badge badge-cat', text: sc.category_label || '用例' }),
      el('span', { text: sc.title })
    ]));
    if (sc.tags && sc.tags.length > 0) {
      const tagRow = el('div', { style: { display: 'flex', gap: '4px', flexWrap: 'wrap', marginBottom: '8px' } });
      sc.tags.forEach(t => tagRow.appendChild(el('span', { className: 'badge', text: t })));
      frag.appendChild(tagRow);
    }

    // 分步演练故事板步进条
    let activeDatasetIdxSet = null;
    const rowHighlightMap = new Map(); // "dsIdx:rowIdx" -> { kind, changedCols: Set, note }
    if (sc.steps && sc.steps.length > 0) {
      const curIdx = state.activeStepIndex === null ? 0 : Math.min(state.activeStepIndex, sc.steps.length - 1);
      const curStep = sc.steps[curIdx];
      if (curStep.highlight_datasets && curStep.highlight_datasets.length > 0) {
        activeDatasetIdxSet = new Set(curStep.highlight_datasets);
      }
      if (curStep.row_highlights && curStep.row_highlights.length > 0) {
        if (!activeDatasetIdxSet) activeDatasetIdxSet = new Set();
        curStep.row_highlights.forEach(rh => {
          activeDatasetIdxSet.add(rh.dataset_index);
          rowHighlightMap.set(rh.dataset_index + ':' + rh.row_index, {
            kind: rh.kind || 'modified',
            changedCols: new Set((rh.changed_columns || []).map(c => String(c).toLowerCase())),
            note: rh.note || ''
          });
        });
      }
      const isBlockedStep = (curStep.step_kind || '').toLowerCase() === 'blocked';
      const box = el('div', { className: 'step-box' + (isBlockedStep ? ' blocked' : '') });
      const head = el('div', { className: 'step-head' }, [
        el('strong', { text: '分步演练 (' + (curIdx + 1) + '/' + sc.steps.length + ')' }),
        el('div', { style: { display: 'flex', gap: '4px' } }, [
          sc.steps.length > 1 ? el('button', {
            className: 'btn' + (state.autoPlayTimer ? ' active' : ''),
            text: state.autoPlayTimer ? '⏸ 暂停' : '▶ 自动播放',
            onClick: () => {
              if (state.autoPlayTimer) {
                stopAutoPlay();
                renderDrawer();
                return;
              }
              state.autoPlayTimer = setInterval(() => {
                const scNow = (DATA.scenarios || []).find(x => x.id === state.selectedScenarioID);
                if (!scNow || !scNow.steps || scNow.steps.length <= 1) { stopAutoPlay(); return; }
                state.activeStepIndex = ((state.activeStepIndex || 0) + 1) %% scNow.steps.length;
                applySpotlight();
                renderDrawer();
                const info = getActiveFocusSet();
                if (info && info.nodeIDs.size > 0) focusNodeOnCanvas(Array.from(info.nodeIDs)[0], false);
              }, 2800);
              renderDrawer();
            }
          }) : null,
          el('button', {
            className: 'btn',
            text: '上一步',
            onClick: () => {
              stopAutoPlay();
              state.activeStepIndex = Math.max(0, curIdx - 1);
              applySpotlight();
              renderDrawer();
            }
          }),
          el('button', {
            className: 'btn',
            text: '下一步',
            onClick: () => {
              stopAutoPlay();
              state.activeStepIndex = Math.min(sc.steps.length - 1, curIdx + 1);
              applySpotlight();
              renderDrawer();
            }
          })
        ])
      ]);
      const dots = el('div', { className: 'step-dots' });
      sc.steps.forEach((st, idx) => {
        dots.appendChild(el('button', {
          className: 'step-dot' + (idx === curIdx ? ' active' : ''),
          text: String(idx + 1),
          title: st.title,
          onClick: () => {
            stopAutoPlay();
            state.activeStepIndex = idx;
            applySpotlight();
            renderDrawer();
          }
        }));
      });
      box.appendChild(head);
      box.appendChild(dots);
      box.appendChild(el('div', { style: { fontWeight: '600', marginBottom: '4px' }, text: curStep.title }));
      if (curStep.note) box.appendChild(el('div', { className: 'muted', style: { fontSize: '12px' }, text: curStep.note }));
      if (isBlockedStep) {
        const blk = el('div', { className: 'blocked-alert' });
        blk.appendChild(el('div', { className: 'rule-tag', text: '物理拦截：' + (curStep.blocked_rule || '数据库约束') }));
        if (curStep.blocked_error) blk.appendChild(el('div', { className: 'mono muted', style: { fontSize: '11px' }, text: curStep.blocked_error }));
        box.appendChild(blk);
      }
      frag.appendChild(box);
    }

    if (sc.bindings && sc.bindings.length > 0) {
      const bCard = el('div', { className: 'card' });
      bCard.appendChild(el('div', { style: { fontWeight: '600', marginBottom: '6px' }, text: '关联实体与聚焦字段' }));
      sc.bindings.forEach(b => {
        const row = el('div', { style: { marginBottom: '4px', fontSize: '12px' } });
        const link = el('span', {
          className: 'entity-link',
          text: b.target,
          onClick: () => {
            const nid = b.node_id || (resolveRefNode(b.target) || {}).id;
            if (nid) focusNodeOnCanvas(nid, true);
          }
        });
        row.appendChild(link);
        if (b.role) row.appendChild(el('span', { className: 'muted', text: ' — ' + b.role }));
        if (b.columns && b.columns.length > 0) row.appendChild(el('span', { className: 'mono muted', text: ' [' + b.columns.join(', ') + ']' }));
        bCard.appendChild(row);
      });
      frag.appendChild(bCard);
    }

    if (sc.markdown) {
      frag.appendChild(renderSafeMarkdown(sc.markdown));
    }

    if (sc.sample_datasets && sc.sample_datasets.length > 0) {
      frag.appendChild(el('div', { style: { fontWeight: '700', margin: '12px 0 4px' }, text: '多表联动示例数据（点击任意值跨表高亮）' }));
      sc.sample_datasets.forEach((ds, idx) => {
        if (!ds.rows || ds.rows.length === 0) return;
        const hlCols = new Set((ds.highlight_columns || []).map(c => c.toLowerCase()));
        const keys = [];
        const seen = new Set();
        (ds.highlight_columns || []).forEach(c => { if (!seen.has(c)) { seen.add(c); keys.push(c); } });
        ds.rows.forEach(r => Object.keys(r || {}).forEach(k => { if (!seen.has(k)) { seen.add(k); keys.push(k); } }));
        const box = el('div', { className: 'ds-box' + (activeDatasetIdxSet && activeDatasetIdxSet.has(idx) ? ' step-hl' : '') });
        box.appendChild(el('div', { style: { fontWeight: '600', marginBottom: '4px', fontSize: '12px' }, text: ds.table + (ds.caption ? ' — ' + ds.caption : '') }));
        const tbl = el('table', { className: 'grid' });
        const trH = el('tr');
        keys.forEach(k => trH.appendChild(el('th', { className: hlCols.has(k.toLowerCase()) ? 'hl' : '', text: k })));
        tbl.appendChild(el('thead', null, trH));
        const tbody = el('tbody');
        const stepRowNotes = [];
        ds.rows.forEach((r, rIdx) => {
          const rh = rowHighlightMap.get(idx + ':' + rIdx);
          const trCls = rh ? ('row-' + rh.kind) : '';
          const tr = el('tr', { className: trCls, title: rh && rh.note ? rh.note : '' });
          if (rh && rh.note) {
            const labelMap = { added: '新增', modified: '变更', deprecated: '废弃' };
            stepRowNotes.push({ kind: rh.kind, label: labelMap[rh.kind] || rh.kind, rowNum: rIdx + 1, note: rh.note });
          }
          keys.forEach((k, colIdx) => {
            const val = r[k];
            const strVal = (val === null || val === undefined) ? 'NULL' : String(val);
            const isMatch = state.highlightValue !== null && val !== null && val !== undefined && strVal === state.highlightValue;
            const isChangedCol = rh && rh.kind === 'modified' && rh.changedCols.has(k.toLowerCase());
            const td = el('td', {
              className: 'val-cell' + (isMatch ? ' same-val' : '') + (isChangedCol ? ' cell-changed' : ''),
              onClick: () => {
                if (val === null || val === undefined) return;
                state.highlightValue = (state.highlightValue === strVal) ? null : strVal;
                renderDrawer();
              }
            });
            if (colIdx === 0 && rh) {
              const badgeTxt = rh.kind === 'added' ? '+新增' : (rh.kind === 'deprecated' ? '×废弃' : '~变更');
              td.appendChild(el('span', { className: 'diff-tag ' + rh.kind, text: badgeTxt }));
            }
            td.appendChild(document.createTextNode(strVal));
            tr.appendChild(td);
          });
          tbody.appendChild(tr);
        });
        tbl.appendChild(tbody);
        box.appendChild(tbl);
        if (stepRowNotes.length > 0) {
          const noteWrap = el('div', { style: { marginTop: '4px', fontSize: '11px', display: 'flex', flexDirection: 'column', gap: '2px' } });
          stepRowNotes.forEach(rn => {
            const line = el('div', { className: 'muted' });
            line.appendChild(el('span', { className: 'diff-tag ' + rn.kind, text: '行' + rn.rowNum + ' · ' + rn.label }));
            line.appendChild(document.createTextNode(rn.note));
            noteWrap.appendChild(line);
          });
          box.appendChild(noteWrap);
        }
        box.appendChild(document.createTextNode(''));
        frag.appendChild(box);
      });
    }
    return frag;
  }

  function renderTablesTab() {
    const list = (DATA.nodes || []).filter(n => {
      if (!state.search) return true;
      const q = state.search.toLowerCase();
      return (n.table || '').toLowerCase().includes(q) || (n.comment || '').toLowerCase().includes(q);
    });
    if (state.selectedNodeID && nodeByID.has(state.selectedNodeID)) {
      const n = nodeByID.get(state.selectedNodeID);
      drawerBody.appendChild(el('button', {
        className: 'btn',
        style: { marginBottom: '10px' },
        text: '← 返回全部表 (' + list.length + ')',
        onClick: () => { state.selectedNodeID = null; renderDrawer(); }
      }));
      drawerBody.appendChild(renderTableDetail(n));
      return;
    }
    if (list.length === 0) {
      drawerBody.appendChild(el('div', { className: 'empty', text: '暂无匹配的数据表' }));
      return;
    }
    list.forEach(n => {
      const card = el('div', {
        className: 'card clickable',
        onClick: () => {
          state.selectedNodeID = n.id;
          focusNodeOnCanvas(n.id, true);
          renderDrawer();
        }
      }, [
        el('div', { className: 'card-title' }, [
          el('span', { className: 'mono', text: (n.schema ? n.schema + '.' : '') + n.table }),
          n.is_draft ? el('span', { className: 'badge badge-draft', text: '草稿' }) : null,
          n.source_badge ? el('span', { className: 'badge', text: n.source_badge }) : null,
          n.heat_badge ? el('span', { className: 'badge', style: { color: n.heat_badge.color, borderColor: n.heat_badge.color }, text: n.heat_badge.label }) : null,
          (n.guardrails && n.guardrails.length > 0) ? el('span', { className: 'badge guardrail-pill', text: '防呆 ' + n.guardrails.length }) : null
        ]),
        n.comment ? el('div', { className: 'muted', style: { fontSize: '11.5px' }, text: n.comment }) : null,
        el('div', { className: 'muted', style: { fontSize: '11px', marginTop: '4px' }, text: (n.columns || []).length + ' 列 · ' + (n.indexes || []).length + ' 索引 · ' + (n.checks || []).length + ' CHECK' })
      ]);
      drawerBody.appendChild(card);
    });
  }

  function renderTableDetail(n) {
    const frag = document.createDocumentFragment();
    frag.appendChild(el('div', { className: 'card-title' }, [
      el('span', { className: 'mono', style: { fontSize: '14px' }, text: (n.schema ? n.schema + '.' : '') + n.table }),
      n.is_draft ? el('span', { className: 'badge badge-draft', text: '草稿表' }) : null
    ]));
    if (n.comment) frag.appendChild(el('div', { className: 'muted', style: { marginBottom: '8px' }, text: n.comment }));

    const tbl = el('table', { className: 'grid' });
    tbl.appendChild(el('thead', null, el('tr', null, [
      el('th', { text: '列' }), el('th', { text: '类型' }), el('th', { text: '语义 / 注释' })
    ])));
    const tbody = el('tbody');
    (n.columns || []).forEach(c => {
      const nameTd = el('td', { className: 'mono' });
      const prefix = c.is_primary_key ? 'PK ' : (c.is_foreign_key ? 'FK ' : '');
      nameTd.textContent = prefix + c.name + (c.nullable ? '' : ' *');
      const noteTd = el('td');
      (c.semantic_tags || []).forEach(code => {
        const m = semMeta.get(code);
        if (m) {
          noteTd.appendChild(el('span', {
            className: 'sem-tag',
            text: m.label,
            style: { color: m.color, border: '1px solid ' + m.color }
          }));
        }
      });
      if (c.comment) noteTd.appendChild(document.createTextNode(c.comment));
      tbody.appendChild(el('tr', null, [nameTd, el('td', { className: 'mono', text: c.data_type }), noteTd]));
    });
    tbl.appendChild(tbody);
    frag.appendChild(tbl);

    if (n.guardrails && n.guardrails.length > 0) {
      frag.appendChild(el('div', { style: { fontWeight: '700', margin: '10px 0 4px', color: 'var(--amber)' }, text: '防呆红线（大白话自动提炼）' }));
      n.guardrails.forEach(g => {
        frag.appendChild(el('div', { className: 'card', style: { fontSize: '11.5px', padding: '6px 8px', borderColor: 'rgba(245,158,11,.45)' } }, [
          el('div', { style: { fontWeight: '600' }, text: g.plain_text }),
          g.expression ? el('div', { className: 'mono muted', style: { fontSize: '10.5px', marginTop: '2px' }, text: g.rule_name + ': ' + g.expression }) : null
        ]));
      });
    }
    if (n.indexes && n.indexes.length > 0) {
      frag.appendChild(el('div', { style: { fontWeight: '700', margin: '10px 0 4px' }, text: '索引与条件唯一约束' }));
      n.indexes.forEach(ix => {
        const line = (ix.unique ? '[UNIQUE] ' : '') + ix.name + ' (' + (ix.columns || []).join(', ') + ')' +
          (ix.op_class ? ' [' + ix.op_class + ']' : '') + (ix.where ? ' WHERE ' + ix.where : '');
        frag.appendChild(el('div', { className: 'card mono', style: { fontSize: '11px', padding: '6px 8px' }, text: line }));
      });
    }
    if (n.checks && n.checks.length > 0) {
      frag.appendChild(el('div', { style: { fontWeight: '700', margin: '10px 0 4px' }, text: 'CHECK 约束' }));
      n.checks.forEach(ck => {
        frag.appendChild(el('div', { className: 'card mono', style: { fontSize: '11px', padding: '6px 8px' }, text: (ck.name ? ck.name + ': ' : '') + ck.expression }));
      });
    }
    return frag;
  }

  // 拖拽平移与滚轮缩放
  let dragging = false, sx = 0, sy = 0, bx = 0, by = 0;
  stageWrap.addEventListener('mousedown', e => {
    if (e.button !== 0 || e.target.closest('.spotlight-bar,.zoom-hud')) return;
    dragging = true;
    sx = e.clientX; sy = e.clientY; bx = state.tx; by = state.ty;
    stageWrap.classList.add('dragging');
  });
  window.addEventListener('mousemove', e => {
    if (!dragging) return;
    state.tx = bx + (e.clientX - sx);
    state.ty = by + (e.clientY - sy);
    applyTransform();
  });
  window.addEventListener('mouseup', () => { dragging = false; stageWrap.classList.remove('dragging'); });
  stageWrap.addEventListener('wheel', e => {
    e.preventDefault();
    const rect = stageWrap.getBoundingClientRect();
    const mx = e.clientX - rect.left, my = e.clientY - rect.top;
    const factor = e.deltaY < 0 ? 1.12 : 0.89;
    const next = Math.min(2.5, Math.max(0.12, state.scale * factor));
    state.tx = mx - (mx - state.tx) * (next / state.scale);
    state.ty = my - (my - state.ty) * (next / state.scale);
    state.scale = next;
    applyTransform();
  }, { passive: false });

  // 点击 SVG 表节点查看表与约束详情
  stageInner.addEventListener('click', e => {
    const nodeEl = e.target.closest('.er-node');
    if (!nodeEl) return;
    const nid = nodeEl.getAttribute('data-node-id');
    if (nid && nodeByID.has(nid)) {
      state.selectedNodeID = nid;
      state.tab = 'tables';
      drawer.classList.remove('collapsed');
      renderDrawer();
    }
  });

  document.getElementById('btnAudience').addEventListener('click', () => {
    state.audience = state.audience === 'business' ? 'developer' : 'business';
    applyTheme();
    fitCanvas();
  });
  document.getElementById('btnFit').addEventListener('click', fitCanvas);
  document.getElementById('btnTheme').addEventListener('click', () => { state.theme = state.theme === 'dark' ? 'light' : 'dark'; applyTheme(); });
  document.getElementById('btnDrawer').addEventListener('click', () => drawer.classList.toggle('collapsed'));
  document.getElementById('btnZoomIn').addEventListener('click', () => { state.scale = Math.min(2.5, state.scale * 1.18); applyTransform(); });
  document.getElementById('btnZoomOut').addEventListener('click', () => { state.scale = Math.max(0.12, state.scale * 0.84); applyTransform(); });
  document.getElementById('btnIsolate').addEventListener('click', () => { state.isolate = !state.isolate; applySpotlight(); });
  document.getElementById('btnClearSpot').addEventListener('click', () => { stopAutoPlay(); state.selectedScenarioID = null; state.activeStepIndex = null; state.isolate = false; applySpotlight(); renderDrawer(); });
  document.getElementById('tabScenarios').addEventListener('click', () => { state.tab = 'scenarios'; renderDrawer(); });
  document.getElementById('tabTables').addEventListener('click', () => { state.tab = 'tables'; renderDrawer(); });
  searchInput.addEventListener('input', e => { state.search = e.target.value || ''; renderDrawer(); });

  const stats = DATA.stats || {};
  document.getElementById('metaPill').textContent = (stats.total_tables || 0) + ' 表 · ' + ((DATA.scenarios || []).length) + ' 场景' + (DATA.driver ? ' · ' + DATA.driver : '');
  document.getElementById('tabScenarios').textContent = '场景用例 (' + (DATA.scenarios || []).length + ')';
  document.getElementById('tabTables').textContent = '表与约束 (' + (DATA.nodes || []).length + ')';

  // 单场景聚焦切片导出时默认激活该场景与第 1 步故事板，打开即直入主题
  if ((DATA.scenarios || []).length === 1) {
    state.selectedScenarioID = DATA.scenarios[0].id;
    state.activeStepIndex = (DATA.scenarios[0].steps && DATA.scenarios[0].steps.length > 0) ? 0 : null;
  }

  applyTheme();
  applySpotlight();
  renderDrawer();
  fitCanvas();
})();
</script>
</body>
</html>`,
		initTheme, escTitle, escTitle, escTitle, escDesc, escDesc, svgDevDark, svgDevLight, svgBizDark, svgBizLight, dataJSON,
	)
	return b.String()
}
