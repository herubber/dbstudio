package schemaops

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

// ERScenarioIssue 单条场景用例与当前画布表/列/枚举发生漂移的具体问题项
type ERScenarioIssue struct {
	Severity   string `json:"severity"` // error | warning
	Code       string `json:"code"`     // MISSING_TABLE | AMBIGUOUS_TABLE | MISSING_COLUMN | BROKEN_INLINE_REF | INVALID_ENUM_VALUE
	Location   string `json:"location"` // bindings[0] | sample_datasets[1] | markdown
	Reference  string `json:"reference"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion,omitempty"`
}

// ERScenarioValidationItem 单个场景用例的漂移体检结果
type ERScenarioValidationItem struct {
	ScenarioID string            `json:"scenario_id"`
	Title      string            `json:"title"`
	Status     string            `json:"status"` // ok | warning | broken
	Issues     []ERScenarioIssue `json:"issues" nullable:"false"`
}

// ERScenarioValidationReport 整张 ER 图的全部场景防漂移校验总报告
type ERScenarioValidationReport struct {
	DiagramID    string                     `json:"diagram_id,omitempty"`
	Total        int                        `json:"total"`
	OKCount      int                        `json:"ok_count"`
	WarningCount int                        `json:"warning_count"`
	BrokenCount  int                        `json:"broken_count"`
	Results      []ERScenarioValidationItem `json:"results" nullable:"false"`
}

// ERScenarioUpsertResult 批量增改（或 dry_run 校验）场景用例的统一响应
type ERScenarioUpsertResult struct {
	DryRun               bool                       `json:"dry_run"`
	DiagramID            string                     `json:"diagram_id"`
	SavedCount           int                        `json:"saved_count"`
	ScenariosUpdatedAtMs int64                      `json:"scenarios_updated_at_ms,omitempty"`
	Scenarios            []storage.ERScenario       `json:"scenarios" nullable:"false"`
	Validation           ERScenarioValidationReport `json:"validation"`
}

// ERScenarioItemSchema 供 MCP Server 与内置 AI 助手共享的精简场景 JSON Schema（严禁 $ref，支持 steps[] 分步故事板）
func ERScenarioItemSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":         map[string]any{"type": "string", "description": "可选：场景 ID（留空时按同图内相同 title 幂等更新或新建）"},
			"sort_order": map[string]any{"type": "integer", "description": "可选：排序序号"},
			"title":      map[string]any{"type": "string", "description": "场景标题（必填，如：用例：订单履约拆分与状态流转追溯）"},
			"category":   map[string]any{"type": "string", "enum": []string{"use_case", "sample_data", "design_decision", "edge_case", "migration"}, "description": "场景类别（默认 use_case）"},
			"tags":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选业务标签列表"},
			"bindings": map[string]any{
				"type":        "array",
				"description": "多对多精确绑定：激活该场景时画布自动开启聚光灯，高亮绑定表、临时展开聚焦列并高亮表间关联边",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"target":  map[string]any{"type": "string", "description": "表名或跨库自然键（如 biz_order / iam.sys_org）"},
						"columns": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "本场景聚焦的关键字段名列表"},
						"role":    map[string]any{"type": "string", "description": "该表在本场景中的角色短标签（如 版本时间轴 / 闭包路径表）"},
					},
					"required": []string{"target"},
				},
			},
			"markdown": map[string]any{"type": "string", "description": "富文本解析说明（支持 GFM 表格、SQL 代码块及 [[table]] / [[table.column]] / [[table.column|别名]] 点击飞镜引用）"},
			"sample_datasets": map[string]any{
				"type":        "array",
				"description": "可选：结构化多表联动示例数据（支持跨表同值点击高亮与列名/枚举防漂移校验）",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"table":             map[string]any{"type": "string", "description": "关联表名或跨库自然键"},
						"caption":           map[string]any{"type": "string", "description": "示例表说明标题"},
						"highlight_columns": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "重点高亮列名"},
						"rows":              map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "示例数据行（列名为键的对象数组）"},
					},
					"required": []string{"table", "rows"},
				},
			},
			"steps": map[string]any{
				"type":        "array",
				"description": "可选：分步演练故事板（前端与离线 HTML 支持逐步点击切换当前高亮表、聚焦列、步骤说明与关联示例数据表）",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title":              map[string]any{"type": "string", "description": "步骤标题（如：1. 创建待支付订单并冻结库存）"},
						"note":               map[string]any{"type": "string", "description": "该步骤的演进要点说明"},
						"step_kind":          map[string]any{"type": "string", "enum": []string{"normal", "blocked"}, "description": "可选：normal（默认正向流转）| blocked（反面教材步骤：已被数据库物理约束拦截，渲染为红盾拦截卡）"},
						"blocked_rule":       map[string]any{"type": "string", "description": "可选（step_kind=blocked 时生效）：触发拦截的数据库约束名/唯一索引名"},
						"blocked_error":      map[string]any{"type": "string", "description": "可选（step_kind=blocked 时生效）：数据库内核真实拒签错误摘要（SQLState + 简述）"},
						"focus_tables":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "该步骤聚光灯高亮的表名或跨库自然键列表"},
						"focus_columns":      map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "description": "可选：该步骤按表高亮展开的字段映射（如 {\"biz_order\": [\"order_no\", \"status\"]}）"},
						"highlight_datasets": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "可选：该步骤重点关联的 sample_datasets 下标（0-based）"},
						"row_highlights": map[string]any{
							"type":        "array",
							"description": "可选：该步骤示例数据行级变更 Diff 高亮（0-based 下标；展示新增绿/修改黄/废弃删除线，直观表达状态流转）",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"dataset_index":   map[string]any{"type": "integer", "description": "关联的 sample_datasets 下标（0-based）"},
									"row_index":       map[string]any{"type": "integer", "description": "该数据集内的行下标（0-based）"},
									"kind":            map[string]any{"type": "string", "enum": []string{"added", "modified", "deprecated"}, "description": "变更类型：added(新增) | modified(修改) | deprecated(废弃/替代)"},
									"changed_columns": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：kind=modified 时精准标亮变更的列名列表"},
									"note":            map[string]any{"type": "string", "description": "可选：该行变更的一句话说明"},
								},
								"required": []string{"dataset_index", "row_index", "kind"},
							},
						},
					},
					"required": []string{"title"},
				},
			},
		},
		"required": []string{"title"},
	}
}

// ExtractMarkdownEntityRefs 词法扫描 Markdown 正文中的 [[table]] / [[table.col]] / [[table.col|别名]] 引用。
// 严格跳过 ``` / ~~~ 围栏代码块与 `...` 行内代码，100% 避免误匹配 PostgreSQL ARRAY[[1,2]] 或正则 [[:digit:]]。
func ExtractMarkdownEntityRefs(md string) []string {
	if !strings.Contains(md, "[[") {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	lines := strings.Split(md, "\n")
	inFence := false
	fenceMarker := ""

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			marker := trimmed[:3]
			if !inFence {
				inFence = true
				fenceMarker = marker
				continue
			} else if marker == fenceMarker {
				inFence = false
				fenceMarker = ""
				continue
			}
		}
		if inFence {
			continue
		}

		// 在单行内跳过反引号包裹的行内代码段（兼容双反引号 ``code``）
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
					i = i + tickLen + endIdx + tickLen
					continue
				}
				break
			}
			if i+1 < n && line[i] == '[' && line[i+1] == '[' {
				// 若紧邻第三个 '['（如 [[[），推进一位
				if i+2 < n && line[i+2] == '[' {
					i++
					continue
				}
				closeIdx := strings.Index(line[i+2:], "]]")
				if closeIdx > 0 {
					inner := strings.TrimSpace(line[i+2 : i+2+closeIdx])
					if bar := strings.IndexByte(inner, '|'); bar >= 0 {
						inner = strings.TrimSpace(inner[:bar])
					}
					// 过滤掉明显非表/列引用的含空格或纯数字符号（如 :digit:）
					if inner != "" && !strings.ContainsAny(inner, " \t\r\n:`[]()") && !strings.HasPrefix(inner, ":") {
						if !seen[inner] {
							seen[inner] = true
							out = append(out, inner)
						}
					}
					i = i + 2 + closeIdx + 2
					continue
				}
			}
			i++
		}
	}
	return out
}

// ValidateERScenarios 对场景用例执行全维度防漂移校验（绑定表/列、示例数据表/列/枚举值、Markdown 行内引用）
func ValidateERScenarios(
	payload SavedERPayload,
	primaryDatabase, defaultSchema string,
	scenarios []storage.ERScenario,
) ERScenarioValidationReport {
	report := ERScenarioValidationReport{
		Total:   len(scenarios),
		Results: make([]ERScenarioValidationItem, 0, len(scenarios)),
	}

	// 建立画布 enumCard 关联目标表.列 -> 合法枚举码集合映射，用于校验示例数据码值漂移
	enumAllowByNodeCol := collectEnumCardAllowMap(payload, primaryDatabase, defaultSchema)

	for _, sc := range scenarios {
		item := ERScenarioValidationItem{
			ScenarioID: sc.ID,
			Title:      sc.Title,
			Status:     "ok",
			Issues:     []ERScenarioIssue{},
		}
		hasErr := false
		hasWarn := false
		addIssue := func(iss ERScenarioIssue) {
			if iss.Severity == "error" {
				hasErr = true
			} else {
				hasWarn = true
			}
			item.Issues = append(item.Issues, iss)
		}

		// 1. 校验 Bindings
		for bi, b := range sc.Bindings {
			loc := fmt.Sprintf("bindings[%d]", bi)
			nid, amb := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, b.Target)
			if nid == "" {
				if len(amb) > 0 {
					addIssue(ERScenarioIssue{
						Severity:   "error",
						Code:       "AMBIGUOUS_TABLE",
						Location:   loc,
						Reference:  b.Target,
						Message:    fmt.Sprintf("绑定表 %q 存在跨库/跨模式重名歧义", b.Target),
						Suggestion: "请改用限定自然键: " + strings.Join(amb, " 或 "),
					})
				} else {
					addIssue(ERScenarioIssue{
						Severity:  "error",
						Code:      "MISSING_TABLE",
						Location:  loc,
						Reference: b.Target,
						Message:   fmt.Sprintf("绑定表 %q 在当前 ER 画布中不存在（可能已重命名或移出）", b.Target),
					})
				}
				continue
			}
			node, ok := findTableNode(payload, nid)
			if !ok {
				continue
			}
			for _, col := range b.Columns {
				cTrim := strings.TrimSpace(col)
				if cTrim == "" {
					continue
				}
				if _, okCol := matchColumnExact(node.Entity.Columns, cTrim); !okCol {
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "MISSING_COLUMN",
						Location:   loc,
						Reference:  b.Target + "." + cTrim,
						Message:    fmt.Sprintf("表 %q 中不存在聚焦列 %q", node.Entity.Table, cTrim),
						Suggestion: strings.TrimSpace(suggestClosestColumn(node.Entity.Columns, cTrim)),
					})
				}
			}
		}

		// 2. 校验 SampleDatasets
		for di, ds := range sc.SampleDatasets {
			loc := fmt.Sprintf("sample_datasets[%d]", di)
			nid, amb := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, ds.Table)
			if nid == "" {
				if len(amb) > 0 {
					addIssue(ERScenarioIssue{
						Severity:   "error",
						Code:       "AMBIGUOUS_TABLE",
						Location:   loc,
						Reference:  ds.Table,
						Message:    fmt.Sprintf("示例数据表 %q 存在跨库重名歧义", ds.Table),
						Suggestion: "请改用限定自然键: " + strings.Join(amb, " 或 "),
					})
				} else {
					addIssue(ERScenarioIssue{
						Severity:  "error",
						Code:      "MISSING_TABLE",
						Location:  loc,
						Reference: ds.Table,
						Message:   fmt.Sprintf("示例数据表 %q 在当前 ER 画布中不存在", ds.Table),
					})
				}
				continue
			}
			node, ok := findTableNode(payload, nid)
			if !ok {
				continue
			}
			reportedMissingCols := make(map[string]bool)
			for _, hc := range ds.HighlightColumns {
				cTrim := strings.TrimSpace(hc)
				if cTrim == "" {
					continue
				}
				if _, okCol := matchColumnExact(node.Entity.Columns, cTrim); !okCol {
					reportedMissingCols[strings.ToLower(cTrim)] = true
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "MISSING_COLUMN",
						Location:   loc,
						Reference:  ds.Table + "." + cTrim,
						Message:    fmt.Sprintf("示例表 %q 的 highlight_columns 引用了不存在的列 %q", node.Entity.Table, cTrim),
						Suggestion: strings.TrimSpace(suggestClosestColumn(node.Entity.Columns, cTrim)),
					})
				}
			}
			for ri, row := range ds.Rows {
				keys := make([]string, 0, len(row))
				for k := range row {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					lowK := strings.ToLower(strings.TrimSpace(k))
					exactCol, okCol := matchColumnExact(node.Entity.Columns, k)
					if !okCol {
						if !reportedMissingCols[lowK] {
							reportedMissingCols[lowK] = true
							addIssue(ERScenarioIssue{
								Severity:   "warning",
								Code:       "MISSING_COLUMN",
								Location:   fmt.Sprintf("%s.rows[%d]", loc, ri),
								Reference:  ds.Table + "." + k,
								Message:    fmt.Sprintf("示例数据行包含当前表 %q 不存在的字段 %q", node.Entity.Table, k),
								Suggestion: strings.TrimSpace(suggestClosestColumn(node.Entity.Columns, k)),
							})
						}
						continue
					}
					val := row[k]
					if val == nil {
						continue
					}
					enumKey := nid + "::" + strings.ToLower(exactCol)
					if allowedCodes, hasEnum := enumAllowByNodeCol[enumKey]; hasEnum && len(allowedCodes) > 0 {
						valStr := strings.TrimSpace(fmt.Sprint(val))
						if valStr != "" && !allowedCodes[valStr] {
							var validList []string
							for code := range allowedCodes {
								validList = append(validList, code)
							}
							sort.Strings(validList)
							addIssue(ERScenarioIssue{
								Severity:   "warning",
								Code:       "INVALID_ENUM_VALUE",
								Location:   fmt.Sprintf("%s.rows[%d].%s", loc, ri, exactCol),
								Reference:  fmt.Sprintf("%s.%s=%s", ds.Table, exactCol, valStr),
								Message:    fmt.Sprintf("示例值 %q 不在该字段关联的枚举字典码值列表中", valStr),
								Suggestion: "合法枚举码值: " + strings.Join(validList, ", "),
							})
						}
					}
				}
			}
		}

		// 3. 校验 Markdown 中的 [[table]] / [[table.col]] 行内引用
		for _, ref := range ExtractMarkdownEntityRefs(sc.Markdown) {
			tid, tCol, amb := resolveAttachTargetWithScope(payload, primaryDatabase, defaultSchema, ref)
			if tid == "" {
				if len(amb) > 0 {
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "AMBIGUOUS_TABLE",
						Location:   "markdown",
						Reference:  "[[" + ref + "]]",
						Message:    fmt.Sprintf("Markdown 引用 [[%s]] 存在跨库重名歧义", ref),
						Suggestion: "建议改为限定引用，如: " + strings.Join(amb, " / "),
					})
				} else {
					addIssue(ERScenarioIssue{
						Severity:  "warning",
						Code:      "BROKEN_INLINE_REF",
						Location:  "markdown",
						Reference: "[[" + ref + "]]",
						Message:   fmt.Sprintf("Markdown 引用 [[%s]] 指向的表在画布中不存在", ref),
					})
				}
				continue
			}
			if tCol != "" {
				if node, ok := findTableNode(payload, tid); ok {
					if _, okCol := matchColumnExact(node.Entity.Columns, tCol); !okCol {
						addIssue(ERScenarioIssue{
							Severity:   "warning",
							Code:       "MISSING_COLUMN",
							Location:   "markdown",
							Reference:  "[[" + ref + "]]",
							Message:    fmt.Sprintf("Markdown 引用 [[%s]] 中的列 %q 在表 %q 中不存在", ref, tCol, node.Entity.Table),
							Suggestion: strings.TrimSpace(suggestClosestColumn(node.Entity.Columns, tCol)),
						})
					}
				}
			}
		}

		// 3.5 校验分步演练故事板 steps[] 中的表与聚焦列引用防漂移
		for si, st := range sc.Steps {
			loc := fmt.Sprintf("steps[%d]", si)
			for _, ft := range st.FocusTables {
				ftTrim := strings.TrimSpace(ft)
				if ftTrim == "" {
					continue
				}
				nid, amb := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, ftTrim)
				if nid == "" {
					if len(amb) > 0 {
						addIssue(ERScenarioIssue{
							Severity:   "warning",
							Code:       "AMBIGUOUS_TABLE",
							Location:   loc,
							Reference:  ftTrim,
							Message:    fmt.Sprintf("演练步骤 %d 聚焦表 %q 存在跨库重名歧义", si+1, ftTrim),
							Suggestion: "请改用限定自然键: " + strings.Join(amb, " 或 "),
						})
					} else {
						addIssue(ERScenarioIssue{
							Severity:  "warning",
							Code:      "MISSING_TABLE",
							Location:  loc,
							Reference: ftTrim,
							Message:   fmt.Sprintf("演练步骤 %d 聚焦表 %q 在当前画布中不存在", si+1, ftTrim),
						})
					}
				}
			}
			for tblKey, cols := range st.FocusColumns {
				tblTrim := strings.TrimSpace(tblKey)
				if tblTrim == "" {
					continue
				}
				tid, amb := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, tblTrim)
				if tid == "" {
					if len(amb) > 0 {
						addIssue(ERScenarioIssue{
							Severity:   "warning",
							Code:       "AMBIGUOUS_TABLE",
							Location:   loc,
							Reference:  tblTrim,
							Message:    fmt.Sprintf("演练步骤 %d 聚焦表 %q 存在跨库重名歧义", si+1, tblTrim),
							Suggestion: "请改用限定引用: " + strings.Join(amb, " / "),
						})
					} else {
						addIssue(ERScenarioIssue{
							Severity:  "warning",
							Code:      "MISSING_TABLE",
							Location:  loc,
							Reference: tblTrim,
							Message:   fmt.Sprintf("演练步骤 %d 聚焦列对应的表 %q 在画布中不存在", si+1, tblTrim),
						})
					}
					continue
				}
				if node, ok := findTableNode(payload, tid); ok {
					for _, col := range cols {
						cTrim := strings.TrimSpace(col)
						if cTrim == "" {
							continue
						}
						if _, okCol := matchColumnExact(node.Entity.Columns, cTrim); !okCol {
							addIssue(ERScenarioIssue{
								Severity:   "warning",
								Code:       "MISSING_COLUMN",
								Location:   loc,
								Reference:  tblTrim + "." + cTrim,
								Message:    fmt.Sprintf("演练步骤 %d 聚焦列 %q 在表 %q 中不存在", si+1, cTrim, node.Entity.Table),
								Suggestion: strings.TrimSpace(suggestClosestColumn(node.Entity.Columns, cTrim)),
							})
						}
					}
				}
			}

			// 校验 highlight_datasets 与 row_highlights 的 0-based 下标及列名防越界漂移
			for _, dsIdx := range st.HighlightDatasets {
				if dsIdx < 0 || dsIdx >= len(sc.SampleDatasets) {
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "INVALID_STEP_REF",
						Location:   loc + ".highlight_datasets",
						Reference:  fmt.Sprintf("dataset_index=%d", dsIdx),
						Message:    fmt.Sprintf("演练步骤 %d 的 highlight_datasets 下标 %d 越界（当前共有 %d 个示例数据集，须使用 0-based 下标）", si+1, dsIdx, len(sc.SampleDatasets)),
						Suggestion: fmt.Sprintf("合法范围为 0..%d", max(0, len(sc.SampleDatasets)-1)),
					})
				}
			}
			for rhi, rh := range st.RowHighlights {
				rhLoc := fmt.Sprintf("%s.row_highlights[%d]", loc, rhi)
				switch strings.ToLower(strings.TrimSpace(rh.Kind)) {
				case "added", "modified", "deprecated":
				default:
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "INVALID_STEP_REF",
						Location:   rhLoc,
						Reference:  rh.Kind,
						Message:    fmt.Sprintf("演练步骤 %d 行高亮 kind=%q 无效", si+1, rh.Kind),
						Suggestion: "仅支持 added | modified | deprecated",
					})
				}
				if rh.DatasetIndex < 0 || rh.DatasetIndex >= len(sc.SampleDatasets) {
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "INVALID_STEP_REF",
						Location:   rhLoc,
						Reference:  fmt.Sprintf("dataset_index=%d", rh.DatasetIndex),
						Message:    fmt.Sprintf("演练步骤 %d 行高亮 dataset_index=%d 越界（当前共 %d 个数据集，须 0-based）", si+1, rh.DatasetIndex, len(sc.SampleDatasets)),
						Suggestion: fmt.Sprintf("合法范围为 0..%d", max(0, len(sc.SampleDatasets)-1)),
					})
					continue
				}
				ds := sc.SampleDatasets[rh.DatasetIndex]
				if rh.RowIndex < 0 || rh.RowIndex >= len(ds.Rows) {
					addIssue(ERScenarioIssue{
						Severity:   "warning",
						Code:       "INVALID_STEP_REF",
						Location:   rhLoc,
						Reference:  fmt.Sprintf("dataset[%d].row[%d]", rh.DatasetIndex, rh.RowIndex),
						Message:    fmt.Sprintf("演练步骤 %d 行高亮 row_index=%d 越界（数据集 %q 共 %d 行，须 0-based）", si+1, rh.RowIndex, ds.Table, len(ds.Rows)),
						Suggestion: fmt.Sprintf("合法范围为 0..%d", max(0, len(ds.Rows)-1)),
					})
					continue
				}
				if len(rh.ChangedColumns) > 0 {
					if nid, _ := resolveTableNodeIDWithScope(payload, primaryDatabase, defaultSchema, ds.Table); nid != "" {
						if node, ok := findTableNode(payload, nid); ok {
							for _, cc := range rh.ChangedColumns {
								ccTrim := strings.TrimSpace(cc)
								if ccTrim == "" {
									continue
								}
								if _, okCol := matchColumnExact(node.Entity.Columns, ccTrim); !okCol {
									addIssue(ERScenarioIssue{
										Severity:   "warning",
										Code:       "MISSING_COLUMN",
										Location:   rhLoc,
										Reference:  ds.Table + "." + ccTrim,
										Message:    fmt.Sprintf("演练步骤 %d 行高亮 changed_columns 引用了表 %q 不存在的列 %q", si+1, node.Entity.Table, ccTrim),
										Suggestion: strings.TrimSpace(suggestClosestColumn(node.Entity.Columns, ccTrim)),
									})
								}
							}
						}
					}
				}
			}
		}

		if hasErr {
			item.Status = "broken"
			report.BrokenCount++
		} else if hasWarn {
			item.Status = "warning"
			report.WarningCount++
		} else {
			report.OKCount++
		}
		report.Results = append(report.Results, item)
	}
	return report
}

func collectEnumCardAllowMap(payload SavedERPayload, primaryDB, defaultSch string) map[string]map[string]bool {
	out := make(map[string]map[string]bool)
	annoByID := make(map[string]SavedERAnnotation, len(payload.Annotations))
	for _, a := range payload.Annotations {
		if a.Type == "enumCard" && len(a.Data.EnumItems) > 0 {
			annoByID[a.ID] = a
		}
	}
	if len(annoByID) == 0 {
		return out
	}

	bindEnum := func(nodeID, colName string, items []EREnumItem) {
		c := strings.ToLower(strings.TrimSpace(colName))
		if nodeID == "" || c == "" {
			return
		}
		k := nodeID + "::" + c
		if out[k] == nil {
			out[k] = make(map[string]bool, len(items))
		}
		for _, it := range items {
			if code := strings.TrimSpace(it.Code); code != "" {
				out[k][code] = true
			}
		}
	}

	for _, a := range annoByID {
		if tc := strings.TrimSpace(a.Data.TargetColumn); tc != "" && strings.Contains(tc, ".") {
			tid, col, _ := resolveAttachTargetWithScope(payload, primaryDB, defaultSch, tc)
			if tid != "" && col != "" {
				bindEnum(tid, col, a.Data.EnumItems)
			}
		}
	}
	for _, e := range payload.Edges {
		if e.Data.Origin != "annotation" {
			continue
		}
		if a, ok := annoByID[e.Source]; ok {
			col := a.Data.TargetColumn
			if col == "" {
				col = parseHandleColumn(e.TargetHandle)
			} else if dot := strings.LastIndexByte(col, '.'); dot >= 0 {
				col = col[dot+1:]
			}
			bindEnum(e.Target, col, a.Data.EnumItems)
		} else if a, ok := annoByID[e.Target]; ok {
			col := a.Data.TargetColumn
			if col == "" {
				col = parseHandleColumn(e.SourceHandle)
			} else if dot := strings.LastIndexByte(col, '.'); dot >= 0 {
				col = col[dot+1:]
			}
			bindEnum(e.Source, col, a.Data.EnumItems)
		}
	}
	return out
}

// ListERScenariosWithValidation 列出指定 ER 图的场景用例并同步附带实时防漂移校验报告
func (s *Service) ListERScenariosWithValidation(
	ctx context.Context,
	diagramID string,
	includeDetail bool,
	access storage.ERDiagramAccessContext,
) ([]storage.ERScenario, ERScenarioValidationReport, error) {
	return s.ListERScenariosFiltered(ctx, diagramID, nil, includeDetail, access)
}

// ListERScenariosFiltered 按可选 scenarioIDs（支持场景 ID 或忽略大小写精确标题）过滤列出场景用例与防漂移校验报告，
// 避免多场景大图单次拉取突破 64KB 预算。
func (s *Service) ListERScenariosFiltered(
	ctx context.Context,
	diagramID string,
	scenarioIDs []string,
	includeDetail bool,
	access storage.ERDiagramAccessContext,
) ([]storage.ERScenario, ERScenarioValidationReport, error) {
	if s.store == nil {
		return nil, ERScenarioValidationReport{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	rec, err := s.store.GetERDiagramForAccess(ctx, diagramID, access)
	if err != nil {
		return nil, ERScenarioValidationReport{}, err
	}
	fullList, err := s.store.ListERScenarios(ctx, rec.ID, access, true)
	if err != nil {
		return nil, ERScenarioValidationReport{}, err
	}
	payload, pErr := ParseSavedERPayload(rec.PayloadJSON)
	if pErr != nil {
		return nil, ERScenarioValidationReport{}, core.NewError(core.CodeInternal, pErr.Error(), pErr)
	}

	targetList := fullList
	if len(scenarioIDs) > 0 {
		want := make(map[string]bool, len(scenarioIDs))
		for _, raw := range scenarioIDs {
			if k := strings.ToLower(strings.TrimSpace(raw)); k != "" {
				want[k] = true
			}
		}
		if len(want) > 0 {
			filtered := make([]storage.ERScenario, 0, len(want))
			for _, it := range fullList {
				if want[strings.ToLower(strings.TrimSpace(it.ID))] || want[strings.ToLower(strings.TrimSpace(it.Title))] {
					filtered = append(filtered, it)
				}
			}
			targetList = filtered
		}
	}

	valReport := ValidateERScenarios(payload, rec.Database, rec.Schema, targetList)
	valReport.DiagramID = rec.ID

	if !includeDetail {
		slim := make([]storage.ERScenario, len(targetList))
		for i, it := range targetList {
			it.Markdown = ""
			it.SampleDatasets = []storage.ERScenarioSampleDataset{}
			it.Steps = nil
			slim[i] = it
		}
		return slim, valReport, nil
	}
	return targetList, valReport, nil
}

// UpsertERScenarios 批量新增/更新场景用例（dryRun=true 时仅执行全量防漂移校验，零写库副作用）
func (s *Service) UpsertERScenarios(
	ctx context.Context,
	diagramID string,
	items []storage.ERScenario,
	dryRun bool,
	access storage.ERDiagramAccessContext,
) (ERScenarioUpsertResult, error) {
	return s.UpsertERScenariosWithOptions(ctx, diagramID, items, dryRun, false, access)
}

// UpsertERScenariosWithOptions 批量新增/更新场景用例，支持 patch=true 按 ID/标题局部合并（未传的 markdown/bindings/sample_datasets 原样保留，steps 按标题增量修补 row_highlights 等字段）
func (s *Service) UpsertERScenariosWithOptions(
	ctx context.Context,
	diagramID string,
	items []storage.ERScenario,
	dryRun bool,
	patch bool,
	access storage.ERDiagramAccessContext,
) (ERScenarioUpsertResult, error) {
	if s.store == nil {
		return ERScenarioUpsertResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	rec, err := s.store.GetERDiagramForAccess(ctx, diagramID, access)
	if err != nil {
		return ERScenarioUpsertResult{}, err
	}
	payload, pErr := ParseSavedERPayload(rec.PayloadJSON)
	if pErr != nil {
		return ERScenarioUpsertResult{}, core.NewError(core.CodeInternal, pErr.Error(), pErr)
	}

	effectiveItems := items
	if patch && len(items) > 0 {
		existingList, lErr := s.store.ListERScenarios(ctx, rec.ID, access, true)
		if lErr != nil {
			return ERScenarioUpsertResult{}, lErr
		}
		byID := make(map[string]storage.ERScenario, len(existingList))
		byTitle := make(map[string]storage.ERScenario, len(existingList))
		for _, ex := range existingList {
			byID[strings.TrimSpace(ex.ID)] = ex
			byTitle[strings.ToLower(strings.TrimSpace(ex.Title))] = ex
		}
		merged := make([]storage.ERScenario, 0, len(items))
		for _, in := range items {
			var prev storage.ERScenario
			found := false
			if idKey := strings.TrimSpace(in.ID); idKey != "" {
				if p, ok := byID[idKey]; ok {
					prev = p
					found = true
				}
			}
			if !found {
				if tKey := strings.ToLower(strings.TrimSpace(in.Title)); tKey != "" {
					if p, ok := byTitle[tKey]; ok {
						prev = p
						found = true
					}
				}
			}
			if !found {
				merged = append(merged, in)
				continue
			}
			out := prev
			if t := strings.TrimSpace(in.Title); t != "" {
				out.Title = t
			}
			if c := strings.TrimSpace(in.Category); c != "" {
				out.Category = c
			}
			if in.SortOrder != 0 {
				out.SortOrder = in.SortOrder
			}
			if len(in.Tags) > 0 {
				out.Tags = in.Tags
			}
			if len(in.Bindings) > 0 {
				out.Bindings = in.Bindings
			}
			if in.Markdown != "" {
				out.Markdown = in.Markdown
			}
			if len(in.SampleDatasets) > 0 {
				out.SampleDatasets = in.SampleDatasets
			}
			if len(in.Steps) > 0 {
				out.Steps = mergeScenarioStepsPatch(prev.Steps, in.Steps)
			}
			merged = append(merged, out)
		}
		effectiveItems = merged
	}

	if dryRun {
		targetList := effectiveItems
		if len(targetList) == 0 {
			// dry_run 且未传新场景时，直接对库内现有全部场景执行防漂移体检
			targetList, err = s.store.ListERScenarios(ctx, rec.ID, access, true)
			if err != nil {
				return ERScenarioUpsertResult{}, err
			}
		}
		report := ValidateERScenarios(payload, rec.Database, rec.Schema, targetList)
		report.DiagramID = rec.ID
		return ERScenarioUpsertResult{
			DryRun:     true,
			DiagramID:  rec.ID,
			SavedCount: 0,
			Scenarios:  targetList,
			Validation: report,
		}, nil
	}

	if len(effectiveItems) == 0 {
		return ERScenarioUpsertResult{}, core.NewError(core.CodeBadRequest, "scenarios 列表不能为空", nil)
	}
	saved, updatedTs, err := s.store.UpsertERScenarios(ctx, rec.ID, effectiveItems, access)
	if err != nil {
		return ERScenarioUpsertResult{}, err
	}
	allList, _ := s.store.ListERScenarios(ctx, rec.ID, access, true)
	report := ValidateERScenarios(payload, rec.Database, rec.Schema, allList)
	report.DiagramID = rec.ID
	return ERScenarioUpsertResult{
		DryRun:               false,
		DiagramID:            rec.ID,
		SavedCount:           len(saved),
		ScenariosUpdatedAtMs: updatedTs,
		Scenarios:            saved,
		Validation:           report,
	}, nil
}

// mergeScenarioStepsPatch 按步骤标题增量修补分步故事板（例如仅追加 row_highlights 而不重发旧 note / focus_tables）
func mergeScenarioStepsPatch(prevSteps, patchSteps []storage.ERScenarioStep) []storage.ERScenarioStep {
	if len(prevSteps) == 0 {
		return patchSteps
	}
	out := append([]storage.ERScenarioStep(nil), prevSteps...)
	idxByTitle := make(map[string]int, len(out))
	for i, st := range out {
		idxByTitle[strings.ToLower(strings.TrimSpace(st.Title))] = i
	}
	for _, ps := range patchSteps {
		key := strings.ToLower(strings.TrimSpace(ps.Title))
		if idx, ok := idxByTitle[key]; ok {
			cur := out[idx]
			if strings.TrimSpace(ps.Note) != "" {
				cur.Note = ps.Note
			}
			if len(ps.FocusTables) > 0 {
				cur.FocusTables = ps.FocusTables
			}
			if len(ps.FocusColumns) > 0 {
				cur.FocusColumns = ps.FocusColumns
			}
			if len(ps.HighlightDatasets) > 0 {
				cur.HighlightDatasets = ps.HighlightDatasets
			}
			if len(ps.RowHighlights) > 0 {
				cur.RowHighlights = ps.RowHighlights
			}
			out[idx] = cur
		} else {
			idxByTitle[key] = len(out)
			out = append(out, ps)
		}
	}
	return out
}

// DeleteERScenarios 批量删除指定 ER 图的场景用例
func (s *Service) DeleteERScenarios(
	ctx context.Context,
	diagramID string,
	idsOrTitles []string,
	access storage.ERDiagramAccessContext,
) (int, int64, error) {
	if s.store == nil {
		return 0, 0, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	return s.store.DeleteERScenarios(ctx, diagramID, idsOrTitles, access)
}
