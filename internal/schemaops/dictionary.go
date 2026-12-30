package schemaops

import (
	"encoding/base64"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

// DictionaryResult 数据字典导出产出（同时支持 Markdown、离线 HTML、原生 Excel .xlsx 与 Word .docx）
type DictionaryResult struct {
	Format                   string   `json:"format" enum:"markdown,html,xlsx,docx"`
	MimeType                 string   `json:"mime_type,omitempty"`
	Filename                 string   `json:"filename"`
	TableCount               int      `json:"table_count"`
	SizeBytes                int      `json:"size_bytes,omitempty"`
	SHA256                   string   `json:"sha256,omitempty"`
	Content                  string   `json:"content"`
	ContentOmitted           bool     `json:"content_omitted,omitempty"`
	BinaryBase64             string   `json:"binary_base64,omitempty"`
	SavedPath                string   `json:"saved_path,omitempty"`
	DownloadTicket           string   `json:"download_ticket,omitempty"`
	DownloadURL              string   `json:"download_url,omitempty"`
	DownloadCommand          string   `json:"download_command,omitempty"`
	DownloadExpiresInSeconds int64    `json:"download_expires_in_seconds,omitempty"`
	Warnings                 []string `json:"warnings,omitempty"`
}

// ExportDictionaryOptions 数据字典导出扩展选项（供 REST 与 MCP 共用）
type ExportDictionaryOptions struct {
	Schema            string
	Format            string // markdown | html | xlsx | docx
	Tables            []string
	Dialect           core.DialectId
	ConnName          string
	OutputPath        string
	AllowLocalOutput  bool
	OmitInlineContent bool
}

// BuildTemporaryERPayloadFromTableSchemas 将批量自省出的真实表结构转为零副作用临时 SavedERPayload，
// 供原生 Excel (.xlsx) 与 Word (.docx) 数据字典导出复用权威 OOXML 渲染管线。
func BuildTemporaryERPayloadFromTableSchemas(database, schema string, tables []catalog.TableSchema) SavedERPayload {
	diag := BuildERDiagram(database, schema, tables)
	nodes := make([]SavedERNode, 0, len(diag.Nodes))
	for _, ent := range diag.Nodes {
		nodes = append(nodes, SavedERNode{
			ID:     ent.ID,
			Entity: ent,
		})
	}
	edges := make([]SavedEREdge, 0, len(diag.Edges))
	for _, e := range diag.Edges {
		edges = append(edges, SavedEREdge{
			ID:     e.ID,
			Source: e.SourceNodeID,
			Target: e.TargetNodeID,
			Data: SavedEREdgeData{
				Origin:       "fk",
				SourceColumn: e.SourceColumn,
				TargetColumn: e.TargetColumn,
				ColumnPairs: []ERColumnPair{
					{SourceColumn: e.SourceColumn, TargetColumn: e.TargetColumn},
				},
				FKName:   e.Name,
				OnDelete: e.OnDelete,
				OnUpdate: e.OnUpdate,
			},
		})
	}
	return SavedERPayload{
		Version: 1,
		Nodes:   nodes,
		Edges:   edges,
		Options: SavedEROptions{ShowComments: true, EdgeLabelMode: "compact"},
	}
}

// RenderDictionaryBundle 统一将权威 TableSchema 列表渲染为指定格式的数据字典（含可选本地写盘与 SHA-256 摘要）
func RenderDictionaryBundle(database, schema string, tables []catalog.TableSchema, opts ExportDictionaryOptions) (DictionaryResult, error) {
	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "" {
		format = "markdown"
	}
	if strings.TrimSpace(opts.OutputPath) != "" && !opts.AllowLocalOutput {
		return DictionaryResult{}, core.NewError(core.CodeForbidden, "当前上下文禁止将数据字典写入服务端本地路径 output_path", nil)
	}

	baseName := sanitizeFilenamePart(database)
	if baseName == "" {
		baseName = "database"
	}
	if schPart := sanitizeFilenamePart(schema); schPart != "" {
		baseName += "_" + schPart
	}

	writeOptFile := func(targetPath string, raw []byte) (string, error) {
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
		if err := os.WriteFile(abs, raw, 0o644); err != nil {
			return "", core.NewError(core.CodeInternal, "写入导出文件失败: "+err.Error(), err)
		}
		return abs, nil
	}

	title := database
	if schema != "" {
		if title != "" {
			title += " · " + schema
		} else {
			title = schema
		}
	}
	if title == "" {
		title = "数据库数据字典"
	}

	makeOfficeRec := func() storage.SavedERDiagram {
		return storage.SavedERDiagram{
			SavedERDiagramSummary: storage.SavedERDiagramSummary{
				Name:        title,
				Description: "基于真实数据库系统目录实时自省生成的数据字典",
				ConnName:    strings.TrimSpace(opts.ConnName),
				Driver:      string(opts.Dialect),
				Database:    database,
				Schema:      schema,
				NodeCount:   len(tables),
			},
		}
	}

	var (
		res DictionaryResult
		raw []byte
	)

	switch format {
	case "markdown", "md":
		md := RenderDictionaryMarkdown(database, schema, tables)
		raw = []byte(md)
		res = DictionaryResult{
			Format:     "markdown",
			MimeType:   "text/markdown; charset=utf-8",
			Filename:   baseName + "_dictionary.md",
			TableCount: len(tables),
			Content:    md,
		}
	case "html":
		htmlDoc := RenderDictionaryHTML(database, schema, tables)
		raw = []byte(htmlDoc)
		res = DictionaryResult{
			Format:     "html",
			MimeType:   "text/html; charset=utf-8",
			Filename:   baseName + "_dictionary.html",
			TableCount: len(tables),
			Content:    htmlDoc,
		}
	case "xlsx":
		payload := BuildTemporaryERPayloadFromTableSchemas(database, schema, tables)
		xlsxBytes, err := RenderERDataDictionaryXLSX(makeOfficeRec(), payload, nil)
		if err != nil {
			return DictionaryResult{}, err
		}
		raw = xlsxBytes
		res = DictionaryResult{
			Format:       "xlsx",
			MimeType:     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
			Filename:     baseName + "_dictionary.xlsx",
			TableCount:   len(tables),
			BinaryBase64: base64.StdEncoding.EncodeToString(xlsxBytes),
		}
	case "docx":
		payload := BuildTemporaryERPayloadFromTableSchemas(database, schema, tables)
		docxBytes, err := RenderERArchitectureDOCX(makeOfficeRec(), payload, nil)
		if err != nil {
			return DictionaryResult{}, err
		}
		raw = docxBytes
		res = DictionaryResult{
			Format:       "docx",
			MimeType:     "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			Filename:     baseName + "_dictionary.docx",
			TableCount:   len(tables),
			BinaryBase64: base64.StdEncoding.EncodeToString(docxBytes),
		}
	default:
		return DictionaryResult{}, core.NewError(core.CodeBadRequest, "不支持的数据字典格式: "+format+"（支持 markdown / html / xlsx / docx）", nil)
	}

	savedPath, err := writeOptFile(opts.OutputPath, raw)
	if err != nil {
		return DictionaryResult{}, err
	}
	res.SavedPath = savedPath
	res.SizeBytes = len(raw)
	res.SHA256 = computeBytesSHA256(raw)
	if opts.OmitInlineContent && res.SavedPath != "" {
		res.Content = ""
		res.BinaryBase64 = ""
		res.ContentOmitted = true
	}
	return res, nil
}

// RenderDictionaryMarkdown 将权威 TableSchema 列表渲染为结构清晰的标准 Markdown 数据字典
func RenderDictionaryMarkdown(database, schema string, tables []catalog.TableSchema) string {
	var b strings.Builder
	title := database
	if schema != "" {
		title += " · " + schema
	}
	if title == "" {
		title = "数据库"
	}
	fmt.Fprintf(&b, "# %s 数据字典\n\n", title)
	fmt.Fprintf(&b, "> 生成时间：%s · 表数量：%d\n\n", time.Now().Format("2006-01-02 15:04:05"), len(tables))

	// 目录
	b.WriteString("## 目录\n\n")
	for i, ts := range tables {
		cmt := ""
		if ts.Comment != "" {
			cmt = " — " + strings.ReplaceAll(ts.Comment, "\n", " ")
		}
		fmt.Fprintf(&b, "%d. [`%s`](#%s)%s\n", i+1, ts.Name, anchorID(ts.Name), cmt)
	}
	b.WriteString("\n---\n\n")

	for _, ts := range tables {
		fmt.Fprintf(&b, "## %s\n\n", ts.Name)
		if ts.Comment != "" {
			fmt.Fprintf(&b, "**表说明**：%s\n\n", ts.Comment)
		}
		var meta []string
		if ts.Schema != "" {
			meta = append(meta, "模式: `"+ts.Schema+"`")
		}
		if ts.Engine != "" {
			meta = append(meta, "引擎: `"+ts.Engine+"`")
		}
		if len(ts.PrimaryKey) > 0 {
			meta = append(meta, "主键: `"+strings.Join(ts.PrimaryKey, ", ")+"`")
		}
		if len(meta) > 0 {
			b.WriteString(strings.Join(meta, " | ") + "\n\n")
		}

		b.WriteString("| 序号 | 字段名 | 数据类型 | 可空 | 主键 | 自增 | 默认值 | 说明 |\n")
		b.WriteString("|---:|---|---|:---:|:---:|:---:|---|---|\n")
		for idx, c := range ts.Columns {
			nullable := "NO"
			if c.Nullable {
				nullable = "YES"
			}
			pk := ""
			if c.IsPrimaryKey {
				pk = "PK"
			}
			ai := ""
			if c.AutoIncrement {
				ai = "AUTO"
			}
			def := ""
			if c.DefaultExpr != nil {
				def = escapeMDCell(*c.DefaultExpr)
			}
			fmt.Fprintf(&b, "| %d | `%s` | `%s` | %s | %s | %s | %s | %s |\n",
				idx+1, escapeMDCell(c.Name), escapeMDCell(c.DataType), nullable, pk, ai, def, escapeMDCell(c.Comment))
		}
		b.WriteString("\n")

		if len(ts.Indexes) > 0 {
			b.WriteString("### 索引\n\n| 索引名 | 类型 | 列 |\n|---|---|---|\n")
			for _, idx := range ts.Indexes {
				kind := "INDEX"
				if idx.Primary {
					kind = "PRIMARY"
				} else if idx.Unique {
					kind = "UNIQUE"
				}
				fmt.Fprintf(&b, "| `%s` | %s | `%s` |\n", escapeMDCell(idx.Name), kind, escapeMDCell(strings.Join(idx.Columns, ", ")))
			}
			b.WriteString("\n")
		}

		if len(ts.ForeignKeys) > 0 {
			b.WriteString("### 外键\n\n| 约束名 | 本表列 | 引用表 | 引用列 | 级联规则 |\n|---|---|---|---|---|\n")
			for _, fk := range ts.ForeignKeys {
				ref := fk.RefTable
				if fk.RefSchema != "" {
					ref = fk.RefSchema + "." + ref
				}
				rules := strings.TrimSpace(fmt.Sprintf("DELETE %s / UPDATE %s", nonEmpty(fk.OnDelete, "NO ACTION"), nonEmpty(fk.OnUpdate, "NO ACTION")))
				fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s |\n",
					escapeMDCell(fk.Name), escapeMDCell(strings.Join(fk.Columns, ", ")), escapeMDCell(ref), escapeMDCell(strings.Join(fk.RefColumns, ", ")), rules)
			}
			b.WriteString("\n")
		}

		b.WriteString("---\n\n")
	}
	return b.String()
}

// RenderDictionaryHTML 生成 100% 离线自包含可打印 HTML 数据字典（零外网 CDN/字体/脚本，自带侧边目录与实时搜索）
func RenderDictionaryHTML(database, schema string, tables []catalog.TableSchema) string {
	title := database
	if schema != "" {
		title += " · " + schema
	}
	if title == "" {
		title = "数据库"
	}
	escTitle := html.EscapeString(title + " 数据字典")

	var nav strings.Builder
	var main strings.Builder

	for _, ts := range tables {
		id := anchorID(ts.Name)
		fmt.Fprintf(&nav, `<a class="nav-item" data-search="%s" href="#%s"><span class="nav-name">%s</span>`,
			html.EscapeString(strings.ToLower(ts.Name+" "+ts.Comment)), id, html.EscapeString(ts.Name))
		if ts.Comment != "" {
			fmt.Fprintf(&nav, `<span class="nav-cmt">%s</span>`, html.EscapeString(ts.Comment))
		}
		nav.WriteString(`</a>`)

		fmt.Fprintf(&main, `<section class="tbl-card" id="%s" data-search="%s">`,
			id, html.EscapeString(strings.ToLower(ts.Name+" "+ts.Comment)))
		fmt.Fprintf(&main, `<div class="tbl-head"><h2>%s</h2><span class="badge">%d 列</span></div>`,
			html.EscapeString(ts.Name), len(ts.Columns))
		if ts.Comment != "" {
			fmt.Fprintf(&main, `<p class="tbl-cmt">%s</p>`, html.EscapeString(ts.Comment))
		}

		main.WriteString(`<table><thead><tr><th>#</th><th>字段名</th><th>类型</th><th>可空</th><th>标记</th><th>默认值</th><th>说明</th></tr></thead><tbody>`)
		for i, c := range ts.Columns {
			var tags []string
			if c.IsPrimaryKey {
				tags = append(tags, `<span class="tag pk">PK</span>`)
			}
			if c.AutoIncrement {
				tags = append(tags, `<span class="tag ai">AUTO</span>`)
			}
			def := ""
			if c.DefaultExpr != nil {
				def = html.EscapeString(*c.DefaultExpr)
			}
			nullStr := "NOT NULL"
			if c.Nullable {
				nullStr = "NULL"
			}
			fmt.Fprintf(&main, `<tr><td>%d</td><td><code>%s</code></td><td><code>%s</code></td><td>%s</td><td>%s</td><td><code>%s</code></td><td>%s</td></tr>`,
				i+1, html.EscapeString(c.Name), html.EscapeString(c.DataType), nullStr, strings.Join(tags, " "), def, html.EscapeString(c.Comment))
		}
		main.WriteString(`</tbody></table>`)

		if len(ts.Indexes) > 0 {
			main.WriteString(`<div class="sub-title">索引</div><ul class="meta-list">`)
			for _, idx := range ts.Indexes {
				kind := "INDEX"
				if idx.Primary {
					kind = "PRIMARY"
				} else if idx.Unique {
					kind = "UNIQUE"
				}
				fmt.Fprintf(&main, `<li><span class="tag idx">%s</span> <code>%s</code> (%s)</li>`,
					kind, html.EscapeString(idx.Name), html.EscapeString(strings.Join(idx.Columns, ", ")))
			}
			main.WriteString(`</ul>`)
		}
		if len(ts.ForeignKeys) > 0 {
			main.WriteString(`<div class="sub-title">外键</div><ul class="meta-list">`)
			for _, fk := range ts.ForeignKeys {
				fmt.Fprintf(&main, `<li><span class="tag fk">FK</span> <code>%s</code> (%s) → <code>%s</code> (%s)</li>`,
					html.EscapeString(fk.Name), html.EscapeString(strings.Join(fk.Columns, ", ")),
					html.EscapeString(fk.RefTable), html.EscapeString(strings.Join(fk.RefColumns, ", ")))
			}
			main.WriteString(`</ul>`)
		}
		main.WriteString(`</section>`)
	}

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>%s</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif; background: #f8fafc; color: #0f172a; display: flex; min-height: 100vh; font-size: 13px; }
  aside { width: 270px; position: sticky; top: 0; height: 100vh; overflow-y: auto; background: #fff; border-right: 1px solid #e2e8f0; padding: 14px; flex-shrink: 0; }
  aside h1 { font-size: 15px; margin: 0 0 6px; }
  .meta-top { font-size: 11px; color: #64748b; margin-bottom: 10px; }
  #filter { width: 100%%; padding: 6px 8px; border: 1px solid #cbd5e1; border-radius: 6px; margin-bottom: 10px; font-size: 12px; }
  .nav-item { display: block; padding: 6px 8px; border-radius: 6px; text-decoration: none; color: #1e293b; margin-bottom: 2px; }
  .nav-item:hover { background: #eff6ff; color: #1d4ed8; }
  .nav-name { display: block; font-weight: 600; font-size: 12px; word-break: break-all; }
  .nav-cmt { display: block; font-size: 11px; color: #64748b; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  main { flex: 1; padding: 20px 28px; max-width: 1120px; }
  .tbl-card { background: #fff; border: 1px solid #e2e8f0; border-radius: 10px; padding: 16px 18px; margin-bottom: 18px; box-shadow: 0 1px 2px rgba(15,23,42,.04); }
  .tbl-head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px; }
  .tbl-head h2 { margin: 0; font-size: 16px; }
  .badge { background: #e2e8f0; color: #334155; padding: 2px 8px; border-radius: 99px; font-size: 11px; }
  .tbl-cmt { color: #475569; margin: 4px 0 10px; }
  table { width: 100%%; border-collapse: collapse; margin-top: 8px; }
  th, td { text-align: left; padding: 7px 8px; border-bottom: 1px solid #e2e8f0; vertical-align: top; }
  th { background: #f1f5f9; font-weight: 600; color: #334155; font-size: 12px; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; background: #f1f5f9; padding: 1px 4px; border-radius: 4px; }
  .tag { display: inline-block; padding: 1px 5px; border-radius: 4px; font-size: 10px; font-weight: 600; }
  .pk { background: #fef3c7; color: #b45309; }
  .ai { background: #dcfce7; color: #15803d; }
  .idx { background: #e0f2fe; color: #0369a1; }
  .fk { background: #f3e8ff; color: #7e22ce; }
  .sub-title { font-size: 12px; font-weight: 600; margin-top: 12px; color: #334155; }
  .meta-list { margin: 6px 0 0; padding-left: 18px; line-height: 1.7; }
  @media print { aside { display: none; } main { padding: 0; max-width: none; } .tbl-card { break-inside: avoid; box-shadow: none; } }
</style>
</head>
<body>
<aside>
  <h1>%s</h1>
  <div class="meta-top">共 %d 张表 · %s</div>
  <input id="filter" type="search" placeholder="过滤表名或注释..." />
  <nav>%s</nav>
</aside>
<main>%s</main>
<script>
document.getElementById('filter').addEventListener('input', function(e) {
  var q = (e.target.value || '').trim().toLowerCase();
  document.querySelectorAll('.nav-item, .tbl-card').forEach(function(el) {
    var hay = el.getAttribute('data-search') || '';
    el.style.display = !q || hay.indexOf(q) !== -1 ? '' : 'none';
  });
});
</script>
</body>
</html>`, escTitle, escTitle, len(tables), time.Now().Format("2006-01-02 15:04"), nav.String(), main.String())
}

func anchorID(name string) string {
	var b strings.Builder
	b.WriteString("tbl-")
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteString(fmt.Sprintf("%x", r))
		}
	}
	return b.String()
}

func escapeMDCell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
