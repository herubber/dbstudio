package schemaops

import (
	"fmt"
	"html"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

type deckSlide struct {
	Kind         string // overview | module | storyboard | scorecard
	Badge        string
	Title        string
	Subtitle     string
	SpeakerNotes string
	MainHTML     string
	StepSVGs     []string
	StepTitles   []string
	StepBlocked  []bool
}

// RenderERArchitectureDeckHTML 一键生成 100% 离线零 CDN、支持 ←/→ 键盘翻页与打印 PDF 的交互式架构宣讲演示 Deck（format="deck_html"）：
// 完整串联「第1页 L0 领域鸟瞰总览 → 第2~K页 大白话专题子图逐域精讲 → 第K+1~M页 分步可自动播放故事板连环画 → 末页 质量三维成绩单与防呆红线总表」。
func RenderERArchitectureDeckHTML(
	rec storage.SavedERDiagram,
	payload SavedERPayload,
	scenarios []storage.ERScenario,
	opts ExportERDiagramOptions,
) string {
	initTheme := "dark"
	if strings.EqualFold(strings.TrimSpace(opts.Theme), "light") {
		initTheme = "light"
	}
	effAud := strings.TrimSpace(opts.AudienceMode)
	if effAud == "" {
		effAud = "business" // 宣讲 Deck 默认大白话业务视图，便于非技术干系人一眼看懂
	}
	showGuardrails := opts.ShowGuardrails || strings.EqualFold(effAud, "business")
	showRowCounts := opts.ShowRowCounts
	if !showRowCounts {
		// 若画布已有目录行数快照则自动点亮体量热力角标
		for _, n := range payload.Nodes {
			if n.Entity.EstimatedRows != nil {
				showRowCounts = true
				break
			}
		}
	}

	esc := html.EscapeString
	stats := ComputeERStats(payload)
	allGuardrails := CollectDiagramGuardrails(payload)
	lintRep := LintERPayload(payload, ERLintOptions{
		Driver:          core.DialectId(rec.Driver),
		FoldLongColumns: true,
	})

	var slides []deckSlide

	// 1. 封面 & L0 领域鸟瞰总览页
	overviewSVG := RenderERDomainOverviewSVG(rec, payload, SVGRenderOptions{
		Theme:          initTheme,
		AudienceMode:   effAud,
		ShowGuardrails: showGuardrails,
		ShowRowCounts:  showRowCounts,
	})
	overviewNotes := fmt.Sprintf(
		"开场建议（30 秒建立全局心智地图）：本架构共涵盖 %d 张数据表、%d 个业务分组模块、%d 条数据库物理防呆红线与 %d 个典型业务场景。先通过这张 L0 领域鸟瞰图讲解各模块职责边界与跨模块协作流向，再逐页深入核心专题与数据流转演练。",
		stats.TotalTables, max(1, stats.Groups), len(allGuardrails), len(scenarios),
	)
	if strings.TrimSpace(rec.Description) != "" {
		overviewNotes = strings.TrimSpace(rec.Description) + " — " + overviewNotes
	}
	slides = append(slides, deckSlide{
		Kind:         "overview",
		Badge:        "L0 鸟瞰总览",
		Title:        defaultIfEmpty(rec.Name, "ER 架构宣讲 Deck"),
		Subtitle:     fmt.Sprintf("%d 张表 · %d 个业务域 · %d 条防呆红线 · %d 个演练场景", stats.TotalTables, max(1, stats.Groups), len(allGuardrails), len(scenarios)),
		SpeakerNotes: overviewNotes,
		MainHTML:     `<div class="svg-frame">` + overviewSVG + `</div>`,
	})

	// 2. L1 大白话专题子视图逐页精讲（优先用 SavedERView，若无子视图则按 groupZone 自动切片，最多 10 页防冗长）
	if len(payload.Views) > 0 {
		limit := min(len(payload.Views), 10)
		for vi := 0; vi < limit; vi++ {
			vw := payload.Views[vi]
			sliced, _, _, sErr := SliceERPayloadForView(payload, scenarios, rec.Database, rec.Schema, vw.ID, nil)
			if sErr != nil || len(sliced.Nodes) == 0 {
				continue
			}
			prep := PreparePayloadForVisualExport(sliced, effAud, showGuardrails, showRowCounts, rec.Database, rec.Schema)
			modSVG := RenderERSVGWithOptions(prep, SVGRenderOptions{
				Theme:          initTheme,
				AudienceMode:   effAud,
				ShowGuardrails: showGuardrails,
				ShowRowCounts:  showRowCounts,
				IncludeLegend:  false,
			})
			modGuardrails := CollectDiagramGuardrails(sliced)
			notes := strings.TrimSpace(vw.Description)
			if notes == "" {
				notes = fmt.Sprintf("专题聚焦 %d 张核心实体表（含 %d 条防呆红线），屏蔽了其余无关域干扰，便于集中讲透该模块的实体归属与安全语义。", len(sliced.Nodes), len(modGuardrails))
			}
			slides = append(slides, deckSlide{
				Kind:         "module",
				Badge:        fmt.Sprintf("L1 专题子图 %d/%d", vi+1, limit),
				Title:        vw.Name,
				Subtitle:     fmt.Sprintf("聚焦 %d 张表 · %d 条关联 · %d 条防呆红线", len(sliced.Nodes), len(sliced.Edges), len(modGuardrails)),
				SpeakerNotes: notes,
				MainHTML:     `<div class="svg-frame">` + modSVG + `</div>`,
			})
		}
	} else {
		var groups []SavedERAnnotation
		for _, a := range payload.Annotations {
			if a.Type == "groupZone" && len(a.Data.Members) > 0 {
				groups = append(groups, a)
			}
		}
		limit := min(len(groups), 8)
		for gi := 0; gi < limit; gi++ {
			g := groups[gi]
			fakeViewPayload := cloneSavedERPayloadForExport(payload)
			fakeViewPayload.Views = []SavedERView{{
				ID:             "deck-grp-" + g.ID,
				Name:           defaultIfEmpty(g.Data.Title, fmt.Sprintf("业务域 %d", gi+1)),
				VisibleNodeIDs: g.Data.Members,
			}}
			compactTrue := true
			sliced, _, _, sErr := SliceERPayloadForView(fakeViewPayload, scenarios, rec.Database, rec.Schema, "deck-grp-"+g.ID, &compactTrue)
			if sErr != nil || len(sliced.Nodes) == 0 {
				continue
			}
			prep := PreparePayloadForVisualExport(sliced, effAud, showGuardrails, showRowCounts, rec.Database, rec.Schema)
			modSVG := RenderERSVGWithOptions(prep, SVGRenderOptions{
				Theme:          initTheme,
				AudienceMode:   effAud,
				ShowGuardrails: showGuardrails,
				ShowRowCounts:  showRowCounts,
			})
			notes := strings.TrimSpace(g.Data.Description)
			if notes == "" {
				notes = fmt.Sprintf("本业务域包含 %d 张核心数据表，已按大白话模式自动隐藏常规审计字段并突出主键、外键与安全语义列。", len(sliced.Nodes))
			}
			slides = append(slides, deckSlide{
				Kind:         "module",
				Badge:        fmt.Sprintf("L1 业务域 %d/%d", gi+1, limit),
				Title:        defaultIfEmpty(g.Data.Title, fmt.Sprintf("业务域 %d", gi+1)),
				Subtitle:     fmt.Sprintf("%d 张核心表 · 大白话业务视图", len(sliced.Nodes)),
				SpeakerNotes: notes,
				MainHTML:     `<div class="svg-frame">` + modSVG + `</div>`,
			})
		}
	}

	// 3. L2 业务场景分步演练故事板页（每页内置 Step 1..N 单步全宽切换 + ▶ 自动播放按钮）
	scLimit := min(len(scenarios), 12)
	for si := 0; si < scLimit; si++ {
		sc := scenarios[si]
		normSteps := normalizeStoryboardSteps(sc)
		stepSVGs := make([]string, 0, len(normSteps))
		stepTitles := make([]string, 0, len(normSteps))
		stepBlocked := make([]bool, 0, len(normSteps))
		blockedCnt := 0
		for k, st := range normSteps {
			sSVG := RenderERScenarioStoryboardSVGWithOptions(rec, payload, sc, StoryboardRenderOptions{
				Theme:             initTheme,
				AudienceMode:      effAud,
				StepIndex:         k + 1,
				ShowProgressStrip: len(normSteps) > 1,
				TotalStepCount:    len(normSteps),
			})
			stepSVGs = append(stepSVGs, sSVG)
			stepTitles = append(stepTitles, defaultIfEmpty(st.Title, fmt.Sprintf("步骤 %d", k+1)))
			isBlk := strings.EqualFold(strings.TrimSpace(st.StepKind), "blocked")
			stepBlocked = append(stepBlocked, isBlk)
			if isBlk {
				blockedCnt++
			}
		}
		sub := fmt.Sprintf("共 %d 步数据流转演练", len(normSteps))
		if blockedCnt > 0 {
			sub += fmt.Sprintf(" · 含 %d 步防呆物理拦截实证", blockedCnt)
		}
		notes := fmt.Sprintf("讲解指引：点击上方步骤按钮或按「▶ 自动播放」，按顺序带领听众看清数据如何在多表间新增（绿）、变更（黄）、废弃（灰删除线）%s。",
			func() string {
				if blockedCnt > 0 {
					return "，以及违规写入如何触发数据库物理约束被红盾当场拦截"
				}
				return ""
			}(),
		)
		slides = append(slides, deckSlide{
			Kind:         "storyboard",
			Badge:        fmt.Sprintf("L2 场景故事板 %d/%d", si+1, scLimit),
			Title:        sc.Title,
			Subtitle:     sub,
			SpeakerNotes: notes,
			StepSVGs:     stepSVGs,
			StepTitles:   stepTitles,
			StepBlocked:  stepBlocked,
		})
	}

	// 4. 末页：架构质量三维成绩单 + 防呆红线总表 + 体量分布
	var scoreBuf strings.Builder
	scoreBuf.WriteString(`<div class="score-grid">`)
	scoreBuf.WriteString(fmt.Sprintf(`<div class="kpi-card"><div class="kpi-label">模型规范综合分</div><div class="kpi-val accent">%d</div><div class="kpi-sub">%d 错误 · %d 警告 · %d 提示</div></div>`,
		lintRep.Score, lintRep.ErrorCount, lintRep.WarningCount, lintRep.InfoCount))
	scoreBuf.WriteString(fmt.Sprintf(`<div class="kpi-card"><div class="kpi-label">结构健壮分</div><div class="kpi-val green">%d</div><div class="kpi-sub">主键/外键类型与命名规范</div></div>`, lintRep.IntegrityScore))
	scoreBuf.WriteString(fmt.Sprintf(`<div class="kpi-card"><div class="kpi-label">文档注释分</div><div class="kpi-val blue">%d</div><div class="kpi-sub">中文表/列注释可读性覆盖</div></div>`, lintRep.DocScore))
	scoreBuf.WriteString(fmt.Sprintf(`<div class="kpi-card"><div class="kpi-label">索引性能分</div><div class="kpi-val amber">%d</div><div class="kpi-sub">外键索引与软删部分索引覆盖</div></div>`, lintRep.IndexScore))
	scoreBuf.WriteString(`</div>`)

	scoreBuf.WriteString(`<div class="guardrail-panel"><h3>数据库防呆红线总表（共 ` + fmt.Sprintf("%d", len(allGuardrails)) + ` 条物理与安全护栏）</h3>`)
	if len(allGuardrails) == 0 {
		scoreBuf.WriteString(`<div class="muted" style="padding:12px 0">当前模型尚未声明 CHECK、条件唯一索引或列安全语义标签。</div>`)
	} else {
		scoreBuf.WriteString(`<table class="deck-table"><thead><tr><th>所属业务表</th><th>护栏类别</th><th>大白话防呆规则</th><th>物理约束 / 规则名</th></tr></thead><tbody>`)
		maxShow := min(len(allGuardrails), 18)
		kindLabel := map[string]string{
			"check":          "CHECK 校验",
			"partial_unique": "存活唯一防重",
			"unique":         "联合唯一",
			"immutable":      "不可篡改",
			"encrypted":      "密文保护",
		}
		for i := 0; i < maxShow; i++ {
			g := allGuardrails[i]
			scoreBuf.WriteString(fmt.Sprintf(`<tr><td><strong>%s</strong> <span class="mono muted">(%s)</span></td><td><span class="tag-pill %s">%s</span></td><td>%s</td><td class="mono muted">%s</td></tr>`,
				esc(g.TableTitle), esc(g.Table), esc(g.Kind), esc(defaultIfEmpty(kindLabel[g.Kind], g.Kind)), esc(g.PlainText), esc(ClipDisplayText(defaultIfEmpty(g.Expression, g.RuleName), 58))))
		}
		scoreBuf.WriteString(`</tbody></table>`)
		if len(allGuardrails) > maxShow {
			scoreBuf.WriteString(fmt.Sprintf(`<div class="muted" style="margin-top:6px;font-size:12px">另有 %d 条防呆红线可在交互式 ER 手册中按表逐条检视。</div>`, len(allGuardrails)-maxShow))
		}
	}
	scoreBuf.WriteString(`</div>`)

	slides = append(slides, deckSlide{
		Kind:         "scorecard",
		Badge:        "L3 质量与红线成绩单",
		Title:        "架构健壮性评估与数据库防呆红线总览",
		Subtitle:     fmt.Sprintf("综合评分 %d/100（结构 %d · 文档 %d · 索引 %d）· 共 %d 条系统级防呆护栏", lintRep.Score, lintRep.IntegrityScore, lintRep.DocScore, lintRep.IndexScore, len(allGuardrails)),
		SpeakerNotes: "收尾总结建议：展示本架构不仅在表结构与业务流转上清晰解耦，更在数据库内核层固化了完整的 CHECK 约束、部分唯一索引与密文/不可变安全护栏，确保任何代码 Bug 或人工误操作都会被数据库物理挡在门外。",
		MainHTML:     scoreBuf.String(),
	})

	// 组装完整离线零 CDN HTML Deck
	var b strings.Builder
	b.Grow(128 * 1024)
	titleStr := esc(defaultIfEmpty(rec.Name, "DBStudio 架构宣讲 Deck"))
	fmt.Fprintf(&b, `<!DOCTYPE html>
<html lang="zh-CN" data-theme="%s">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s — 架构宣讲演示 Deck</title>
<style>
:root{--bg:#0b1017;--surface:#141b24;--surface2:#1b2432;--border:#2b3648;--text:#e6edf3;--muted:#8b9bb4;--accent:#38bdf8;--green:#10b981;--amber:#f59e0b;--red:#ef4444;--purple:#a855f7}
html[data-theme="light"]{--bg:#f1f5f9;--surface:#ffffff;--surface2:#f8fafc;--border:#cbd5e1;--text:#0f172a;--muted:#475569;--accent:#0284c7;--green:#059669;--amber:#d97706;--red:#dc2626;--purple:#9333ea}
*{box-sizing:border-box}
html,body{margin:0;padding:0;height:100%%;background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,'PingFang SC','Noto Sans SC','Microsoft YaHei',system-ui,sans-serif;overflow:hidden}
.deck-shell{display:flex;flex-direction:column;height:100vh;width:100vw}
.deck-bar{height:48px;padding:0 16px;display:flex;align-items:center;gap:10px;background:var(--surface);border-bottom:1px solid var(--border);flex-shrink:0}
.deck-bar .brand{font-weight:700;font-size:13.5px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:340px}
.deck-bar .spacer{flex:1}
.btn{cursor:pointer;border:1px solid var(--border);background:var(--surface2);color:var(--text);padding:5px 10px;border-radius:6px;font-size:12px;display:inline-flex;align-items:center;gap:4px;white-space:nowrap}
.btn:hover{border-color:var(--accent)}
.btn.active{background:var(--accent);border-color:var(--accent);color:#fff}
.progress-track{height:3px;background:var(--border);flex-shrink:0}
.progress-fill{height:100%%;background:var(--accent);transition:width .22s ease;width:0%%}
.stage{flex:1;min-height:0;position:relative;overflow:hidden;display:flex;align-items:stretch;justify-content:center;padding:14px 20px}
.slide{display:none;flex-direction:column;width:100%%;max-width:1480px;height:100%%;background:var(--surface);border:1px solid var(--border);border-radius:14px;overflow:hidden;box-shadow:0 16px 40px rgba(0,0,0,.28)}
.slide.active{display:flex}
.slide-head{padding:14px 20px 10px;border-bottom:1px solid var(--border);background:var(--surface2);display:flex;align-items:center;justify-content:space-between;gap:12px;flex-shrink:0}
.slide-head-left{min-width:0}
.slide-badge{display:inline-block;font-size:10.5px;font-weight:700;padding:2px 8px;border-radius:999px;background:rgba(56,189,248,.16);color:var(--accent);border:1px solid rgba(56,189,248,.4);margin-bottom:4px}
.slide-title{margin:0;font-size:18px;font-weight:700;line-height:1.25}
.slide-sub{font-size:12px;color:var(--muted);margin-top:3px}
.slide-body{flex:1;min-height:0;overflow:auto;padding:14px 18px;display:flex;flex-direction:column;gap:10px}
.svg-frame{flex:1;min-height:0;display:flex;align-items:center;justify-content:center;overflow:auto}
.svg-frame svg{max-width:100%%;max-height:100%%;height:auto;width:auto;display:block;border-radius:8px}
.sb-controls{display:flex;align-items:center;gap:6px;flex-wrap:wrap;flex-shrink:0}
.sb-step-btn{cursor:pointer;padding:4px 10px;border-radius:999px;border:1px solid var(--border);background:var(--surface2);color:var(--text);font-size:11.5px;font-weight:600}
.sb-step-btn.active{background:var(--accent);border-color:var(--accent);color:#fff}
.sb-step-btn.blocked{border-color:rgba(239,68,68,.55);color:var(--red)}
.sb-step-btn.blocked.active{background:var(--red);border-color:var(--red);color:#fff}
.sb-frame{display:none;flex:1;min-height:0;align-items:center;justify-content:center;overflow:auto}
.sb-frame.active{display:flex}
.sb-frame svg{max-width:100%%;max-height:100%%;height:auto;width:auto;display:block}
.notes-bar{padding:10px 20px;border-top:1px solid var(--border);background:var(--surface2);font-size:12.5px;line-height:1.55;color:var(--muted);flex-shrink:0}
.notes-bar strong{color:var(--accent);margin-right:6px}
.notes-bar.hidden{display:none}
.score-grid{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:12px;margin-bottom:12px}
.kpi-card{border:1px solid var(--border);border-radius:10px;padding:12px 14px;background:var(--surface2)}
.kpi-label{font-size:11.5px;color:var(--muted);margin-bottom:4px}
.kpi-val{font-size:28px;font-weight:800;line-height:1.1}
.kpi-val.accent{color:var(--accent)}.kpi-val.green{color:var(--green)}.kpi-val.blue{color:#60a5fa}.kpi-val.amber{color:var(--amber)}
.kpi-sub{font-size:11px;color:var(--muted);margin-top:4px}
.guardrail-panel h3{margin:0 0 8px;font-size:14px}
.deck-table{width:100%%;border-collapse:collapse;font-size:12px}
.deck-table th,.deck-table td{border:1px solid var(--border);padding:6px 10px;text-align:left;vertical-align:top}
.deck-table th{background:var(--surface2);font-weight:700}
.tag-pill{display:inline-block;font-size:10.5px;padding:1px 7px;border-radius:999px;font-weight:700;border:1px solid var(--border)}
.tag-pill.check{color:var(--red);border-color:rgba(239,68,68,.5);background:rgba(239,68,68,.12)}
.tag-pill.partial_unique,.tag-pill.unique{color:var(--amber);border-color:rgba(245,158,11,.5);background:rgba(245,158,11,.12)}
.tag-pill.immutable,.tag-pill.encrypted{color:var(--purple);border-color:rgba(168,85,247,.5);background:rgba(168,85,247,.12)}
.mono{font-family:ui-monospace,Consolas,monospace}
.muted{color:var(--muted)}
.toc-pop{position:fixed;top:54px;right:16px;width:320px;max-height:74vh;overflow-y:auto;background:var(--surface);border:1px solid var(--border);border-radius:10px;padding:8px;box-shadow:0 12px 32px rgba(0,0,0,.45);display:none;z-index:30}
.toc-pop.show{display:block}
.toc-item{padding:7px 10px;border-radius:6px;cursor:pointer;font-size:12px;display:flex;align-items:center;gap:8px}
.toc-item:hover,.toc-item.active{background:rgba(56,189,248,.16);color:var(--accent)}
@media print{
  html,body{overflow:visible;height:auto;background:#fff;color:#000}
  .deck-bar,.progress-track,.toc-pop,.sb-controls{display:none !important}
  .stage{display:block;padding:0;overflow:visible}
  .slide{display:flex !important;page-break-after:always;break-after:page;height:auto;max-width:none;border:none;box-shadow:none;margin-bottom:24px}
  .sb-frame{display:flex !important;margin-bottom:12px}
}
</style>
</head>
<body>
<div class="deck-shell">
  <header class="deck-bar">
    <div class="brand">%s</div>
    <span class="muted" style="font-size:11.5px">键盘 ← / → 翻页 · N 开关旁白 · F 全屏 · P 打印 PDF</span>
    <div class="spacer"></div>
    <button class="btn" id="btnPrev" type="button">← 上一页</button>
    <span class="mono" id="pageIndicator" style="font-size:12px;min-width:54px;text-align:center">1 / %d</span>
    <button class="btn" id="btnNext" type="button">下一页 →</button>
    <button class="btn" id="btnToc" type="button">目录</button>
    <button class="btn active" id="btnNotes" type="button">旁白</button>
    <button class="btn" id="btnTheme" type="button">明暗</button>
    <button class="btn" id="btnPrint" type="button">导出 PDF</button>
  </header>
  <div class="progress-track"><div class="progress-fill" id="progressFill"></div></div>
  <main class="stage" id="stage">
`, initTheme, titleStr, titleStr, len(slides))

	for idx, sl := range slides {
		activeCls := ""
		if idx == 0 {
			activeCls = " active"
		}
		fmt.Fprintf(&b, `    <section class="slide%s" data-slide="%d">`+"\n", activeCls, idx)
		fmt.Fprintf(&b, `      <div class="slide-head"><div class="slide-head-left"><div class="slide-badge">%s</div><h2 class="slide-title">%s</h2><div class="slide-sub">%s</div></div><div class="mono muted" style="font-size:12px">%d / %d</div></div>`+"\n",
			esc(sl.Badge), esc(sl.Title), esc(sl.Subtitle), idx+1, len(slides))
		b.WriteString(`      <div class="slide-body">` + "\n")
		if sl.Kind == "storyboard" && len(sl.StepSVGs) > 0 {
			fmt.Fprintf(&b, `        <div class="sb-controls" data-sb-slide="%d">`+"\n", idx)
			if len(sl.StepSVGs) > 1 {
				fmt.Fprintf(&b, `          <button class="btn sb-play-btn" type="button" data-sb-play="%d">▶ 自动播放</button>`+"\n", idx)
			}
			for k, stTitle := range sl.StepTitles {
				cls := "sb-step-btn"
				if k == 0 {
					cls += " active"
				}
				if k < len(sl.StepBlocked) && sl.StepBlocked[k] {
					cls += " blocked"
				}
				fmt.Fprintf(&b, `          <button class="%s" type="button" data-sb-target="%d" data-sb-step="%d">%d. %s</button>`+"\n",
					cls, idx, k, k+1, esc(ClipDisplayText(stTitle, 24)))
			}
			b.WriteString(`        </div>` + "\n")
			for k, svgCode := range sl.StepSVGs {
				fCls := "sb-frame"
				if k == 0 {
					fCls += " active"
				}
				fmt.Fprintf(&b, `        <div class="%s" data-sb-frame-slide="%d" data-sb-frame-step="%d">%s</div>`+"\n", fCls, idx, k, svgCode)
			}
		} else {
			b.WriteString(`        ` + sl.MainHTML + "\n")
		}
		b.WriteString(`      </div>` + "\n")
		fmt.Fprintf(&b, `      <div class="notes-bar"><strong>讲解旁白：</strong>%s</div>`+"\n", esc(sl.SpeakerNotes))
		b.WriteString(`    </section>` + "\n")
	}

	b.WriteString(`  </main>
  <div class="toc-pop" id="tocPop">`)
	for idx, sl := range slides {
		fmt.Fprintf(&b, `<div class="toc-item" data-toc-idx="%d"><span class="mono muted">%02d</span><span>%s</span></div>`, idx, idx+1, esc(ClipDisplayText(sl.Title, 32)))
	}
	b.WriteString(`</div>
</div>
<script>
(function(){
  const slides = Array.from(document.querySelectorAll('.slide'));
  const tocItems = Array.from(document.querySelectorAll('.toc-item'));
  const tocPop = document.getElementById('tocPop');
  const pageInd = document.getElementById('pageIndicator');
  const prog = document.getElementById('progressFill');
  const btnNotes = document.getElementById('btnNotes');
  let cur = 0;
  let showNotes = true;
  let sbTimer = null;
  let sbSlideIdx = -1;
  const sbCurStep = {};

  function stopSBPlay() {
    if (sbTimer) { clearInterval(sbTimer); sbTimer = null; }
    document.querySelectorAll('.sb-play-btn').forEach(btn => { btn.textContent = '▶ 自动播放'; btn.classList.remove('active'); });
    sbSlideIdx = -1;
  }

  function showSBStep(slideIdx, stepIdx) {
    const frames = document.querySelectorAll('[data-sb-frame-slide="' + slideIdx + '"]');
    const btns = document.querySelectorAll('[data-sb-target="' + slideIdx + '"]');
    if (!frames.length) return;
    const safe = ((stepIdx % frames.length) + frames.length) % frames.length;
    sbCurStep[slideIdx] = safe;
    frames.forEach((f, i) => f.classList.toggle('active', i === safe));
    btns.forEach((b, i) => b.classList.toggle('active', i === safe));
  }

  function go(nextIdx) {
    if (!slides.length) return;
    stopSBPlay();
    cur = Math.max(0, Math.min(slides.length - 1, nextIdx));
    slides.forEach((s, i) => s.classList.toggle('active', i === cur));
    tocItems.forEach((t, i) => t.classList.toggle('active', i === cur));
    pageInd.textContent = (cur + 1) + ' / ' + slides.length;
    prog.style.width = ((cur + 1) / slides.length * 100).toFixed(1) + '%';
    tocPop.classList.remove('show');
  }

  document.getElementById('btnPrev').addEventListener('click', () => go(cur - 1));
  document.getElementById('btnNext').addEventListener('click', () => go(cur + 1));
  document.getElementById('btnToc').addEventListener('click', () => tocPop.classList.toggle('show'));
  document.getElementById('btnPrint').addEventListener('click', () => window.print());
  document.getElementById('btnTheme').addEventListener('click', () => {
    const next = document.documentElement.getAttribute('data-theme') === 'light' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
  });
  btnNotes.addEventListener('click', () => {
    showNotes = !showNotes;
    btnNotes.classList.toggle('active', showNotes);
    document.querySelectorAll('.notes-bar').forEach(n => n.classList.toggle('hidden', !showNotes));
  });
  tocItems.forEach(item => item.addEventListener('click', () => go(parseInt(item.getAttribute('data-toc-idx') || '0', 10))));

  document.querySelectorAll('[data-sb-target]').forEach(btn => {
    btn.addEventListener('click', () => {
      stopSBPlay();
      showSBStep(parseInt(btn.getAttribute('data-sb-target'), 10), parseInt(btn.getAttribute('data-sb-step'), 10));
    });
  });
  document.querySelectorAll('[data-sb-play]').forEach(btn => {
    btn.addEventListener('click', () => {
      const sIdx = parseInt(btn.getAttribute('data-sb-play'), 10);
      if (sbTimer && sbSlideIdx === sIdx) { stopSBPlay(); return; }
      stopSBPlay();
      sbSlideIdx = sIdx;
      btn.textContent = '⏸ 暂停播放';
      btn.classList.add('active');
      sbTimer = setInterval(() => {
        showSBStep(sIdx, (sbCurStep[sIdx] || 0) + 1);
      }, 2600);
    });
  });

  window.addEventListener('keydown', e => {
    if (e.target && ['INPUT','TEXTAREA'].includes(e.target.tagName)) return;
    if (e.key === 'ArrowRight' || e.key === ' ' || e.key === 'PageDown') { e.preventDefault(); go(cur + 1); }
    else if (e.key === 'ArrowLeft' || e.key === 'PageUp') { e.preventDefault(); go(cur - 1); }
    else if (e.key === 'Home') { e.preventDefault(); go(0); }
    else if (e.key === 'End') { e.preventDefault(); go(slides.length - 1); }
    else if (e.key === 'n' || e.key === 'N') { btnNotes.click(); }
    else if (e.key === 'p' || e.key === 'P') { window.print(); }
    else if (e.key === 'f' || e.key === 'F') {
      if (!document.fullscreenElement) document.documentElement.requestFullscreen && document.documentElement.requestFullscreen();
      else document.exitFullscreen && document.exitFullscreen();
    }
  });

  go(0);
})();
</script>
</body>
</html>`)
	return b.String()
}
