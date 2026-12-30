package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/herubber/dbstudio/internal/core"
)

// ERScenarioBinding 用例与画布表/列/连线的多对多精确绑定
type ERScenarioBinding struct {
	Target  string   `json:"target" doc:"目标表自然键（如 biz_order / user_db.users）或节点 ID"`
	Columns []string `json:"columns,omitempty" doc:"本场景聚焦的关键列名列表（聚光灯下高亮并自动展开）"`
	EdgeIDs []string `json:"edge_ids,omitempty" doc:"可选：显式指定高亮的批注连线 ID（表间关联边由绑定表集合自动推导）"`
	Role    string   `json:"role,omitempty" doc:"该表在本场景中承担的业务角色（如 版本时间轴 / 闭包路径表）"`
}

// ERScenarioSampleDataset 用例附带的结构化示例数据集（支持跨表同值联动高亮与列名防漂移校验）
type ERScenarioSampleDataset struct {
	Table            string           `json:"table" doc:"关联表自然键或表名"`
	Caption          string           `json:"caption,omitempty" doc:"示例数据说明标题"`
	HighlightColumns []string         `json:"highlight_columns,omitempty" doc:"重点关注列名列表"`
	Rows             []map[string]any `json:"rows" nullable:"false" doc:"结构化示例数据行"`
}

// ERScenarioRowHighlight 分步演练故事板的行级变更 Diff 高亮定义
type ERScenarioRowHighlight struct {
	DatasetIndex   int      `json:"dataset_index" doc:"关联的 sample_datasets 下标（0-based）"`
	RowIndex       int      `json:"row_index" doc:"该数据集内的数据行下标（0-based）"`
	Kind           string   `json:"kind" enum:"added,modified,deprecated" doc:"变更类型：added(新增绿) | modified(修改黄) | deprecated(废弃/被替代灰删除线)"`
	ChangedColumns []string `json:"changed_columns,omitempty" doc:"可选：kind=modified 时精准高亮发生变化的列名列表"`
	Note           string   `json:"note,omitempty" doc:"可选：该行变更的一句话说明（如 status: 0→1 且写入 paid_at）"`
}

// ERScenarioStep 分步演练故事板步骤
type ERScenarioStep struct {
	Title             string                   `json:"title"`
	Note              string                   `json:"note,omitempty"`
	StepKind          string                   `json:"step_kind,omitempty" enum:"normal,blocked"` // normal(默认，正向数据流转) | blocked(反面教材：已被数据库物理约束拦截)
	BlockedRule       string                   `json:"blocked_rule,omitempty"`                    // 触发物理拦截的数据库约束名/唯一索引名/规则名
	BlockedError      string                   `json:"blocked_error,omitempty"`                   // 数据库内核真实拒签错误摘要（SQLState + 核心信息）
	FocusTables       []string                 `json:"focus_tables,omitempty"`
	FocusColumns      map[string][]string      `json:"focus_columns,omitempty"`
	HighlightDatasets []int                    `json:"highlight_datasets,omitempty"`
	RowHighlights     []ERScenarioRowHighlight `json:"row_highlights,omitempty"`
}

// ERScenario ER 图一等业务场景用例与联动示例数据文档（与画布高频拖拽坐标独立存储，零乐观锁冲突）
type ERScenario struct {
	ID             string                    `json:"id"`
	DiagramID      string                    `json:"diagram_id,omitempty"`
	SortOrder      int                       `json:"sort_order,omitempty"`
	Title          string                    `json:"title"`
	Category       string                    `json:"category,omitempty" enum:"use_case,sample_data,design_decision,edge_case,migration"`
	Tags           []string                  `json:"tags" nullable:"false"`
	Bindings       []ERScenarioBinding       `json:"bindings" nullable:"false"`
	Markdown       string                    `json:"markdown,omitempty"`
	SampleDatasets []ERScenarioSampleDataset `json:"sample_datasets" nullable:"false"`
	Steps          []ERScenarioStep          `json:"steps,omitempty"`
	CreatedAtMs    int64                     `json:"created_at_ms,omitempty"`
	UpdatedAtMs    int64                     `json:"updated_at_ms,omitempty"`
}

func normalizeScenarioCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "sample_data", "design_decision", "edge_case", "migration":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "use_case"
	}
}

// ListERScenarios 列出指定 ER 图的全部场景用例（includeDetail=false 时省略长篇 Markdown 与 SampleDatasets 以节省目录浏览开销）
func (s *Store) ListERScenarios(ctx context.Context, diagramID string, access ERDiagramAccessContext, includeDetail bool) ([]ERScenario, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return nil, err
	}
	if err := s.checkERAccessLocked(ctx, rec, access, false); err != nil {
		return nil, err
	}
	return s.listERScenariosLocked(ctx, rec.ID, includeDetail)
}

// GetERScenario 获取单条场景用例完整记录
func (s *Store) GetERScenario(ctx context.Context, diagramID, scenarioID string, access ERDiagramAccessContext) (ERScenario, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return ERScenario{}, err
	}
	if err := s.checkERAccessLocked(ctx, rec, access, false); err != nil {
		return ERScenario{}, err
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, diagram_id, sort_order, title, category, tags_json, bindings_json,
		       markdown, sample_datasets_json, steps_json, created_at, updated_at
		FROM er_diagram_scenarios
		WHERE diagram_id = ? AND id = ?
	`, rec.ID, strings.TrimSpace(scenarioID))
	item, err := scanERScenarioRow(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return ERScenario{}, core.NewError(core.CodeNotFound, "场景用例不存在: "+scenarioID, nil)
	}
	return item, err
}

// UpsertERScenarios 批量幂等新增或更新 ER 图场景用例（按 ID 或同图下忽略大小写 Title 匹配）。
// 注意：仅更新主表 er_diagrams 的 scenario_count 与 scenarios_updated_at，绝不改动 updated_at，彻底消除与人工拖拽画布的乐观锁冲突。
func (s *Store) UpsertERScenarios(ctx context.Context, diagramID string, items []ERScenario, access ERDiagramAccessContext) ([]ERScenario, int64, error) {
	if len(items) == 0 {
		return []ERScenario{}, 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	diag, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return nil, 0, err
	}
	if err := s.checkERAccessLocked(ctx, diag, access, true); err != nil {
		return nil, 0, err
	}

	existingList, err := s.listERScenariosLocked(ctx, diag.ID, true)
	if err != nil {
		return nil, 0, err
	}
	byID := make(map[string]ERScenario, len(existingList))
	byTitle := make(map[string]ERScenario, len(existingList))
	maxOrder := 0
	for _, ex := range existingList {
		byID[ex.ID] = ex
		byTitle[strings.ToLower(strings.TrimSpace(ex.Title))] = ex
		if ex.SortOrder > maxOrder {
			maxOrder = ex.SortOrder
		}
	}

	now := time.Now().UnixMilli()
	if now <= diag.ScenariosUpdatedAtMs {
		now = diag.ScenariosUpdatedAtMs + 1
	}

	savedOut := make([]ERScenario, 0, len(items))
	for idx, in := range items {
		title := strings.TrimSpace(in.Title)
		if title == "" {
			return nil, 0, core.NewError(core.CodeBadRequest, "场景用例标题 (title) 不能为空", nil)
		}

		sid := strings.TrimSpace(in.ID)
		var prev ERScenario
		var isUpdate bool
		if sid != "" {
			if p, ok := byID[sid]; ok {
				prev = p
				isUpdate = true
			}
		} else if p, ok := byTitle[strings.ToLower(title)]; ok {
			prev = p
			sid = p.ID
			isUpdate = true
		}
		if sid == "" {
			sid = "scn-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
		}

		createdAt := now
		sortOrd := in.SortOrder
		if isUpdate {
			createdAt = prev.CreatedAtMs
			if sortOrd == 0 {
				sortOrd = prev.SortOrder
			}
		} else if sortOrd == 0 {
			maxOrder++
			sortOrd = maxOrder
		}

		tags := in.Tags
		if tags == nil {
			tags = []string{}
		}
		bindings := in.Bindings
		if bindings == nil {
			bindings = []ERScenarioBinding{}
		}
		datasets := in.SampleDatasets
		if datasets == nil {
			datasets = []ERScenarioSampleDataset{}
		}
		steps := in.Steps
		if steps == nil && isUpdate {
			steps = prev.Steps
		}
		if steps == nil {
			steps = []ERScenarioStep{}
		}

		item := ERScenario{
			ID:             sid,
			DiagramID:      diag.ID,
			SortOrder:      sortOrd,
			Title:          title,
			Category:       normalizeScenarioCategory(in.Category),
			Tags:           tags,
			Bindings:       bindings,
			Markdown:       in.Markdown,
			SampleDatasets: datasets,
			Steps:          steps,
			CreatedAtMs:    createdAt,
			UpdatedAtMs:    now + int64(idx),
		}

		tagsJSON, _ := json.Marshal(item.Tags)
		bindJSON, _ := json.Marshal(item.Bindings)
		dsJSON, _ := json.Marshal(item.SampleDatasets)
		stepsJSON, _ := json.Marshal(item.Steps)

		_, err := s.db.ExecContext(ctx, `
			INSERT INTO er_diagram_scenarios (
				id, diagram_id, sort_order, title, category, tags_json, bindings_json,
				markdown, sample_datasets_json, steps_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				sort_order = excluded.sort_order,
				title = excluded.title,
				category = excluded.category,
				tags_json = excluded.tags_json,
				bindings_json = excluded.bindings_json,
				markdown = excluded.markdown,
				sample_datasets_json = excluded.sample_datasets_json,
				steps_json = excluded.steps_json,
				updated_at = excluded.updated_at
			WHERE er_diagram_scenarios.diagram_id = excluded.diagram_id
		`, item.ID, item.DiagramID, item.SortOrder, item.Title, item.Category,
			string(tagsJSON), string(bindJSON), item.Markdown, string(dsJSON), string(stepsJSON),
			item.CreatedAtMs, item.UpdatedAtMs)
		if err != nil {
			return nil, 0, core.NewError(core.CodeInternal, "保存 ER 场景用例失败", err)
		}

		byID[item.ID] = item
		byTitle[strings.ToLower(item.Title)] = item
		savedOut = append(savedOut, item)
	}

	ts := now + int64(len(items)-1)
	if _, err := s.refreshDiagramScenarioMetaLocked(ctx, diag.ID, ts); err != nil {
		return nil, 0, err
	}
	return savedOut, ts, nil
}

// DeleteERScenarios 批量删除指定 ER 图下的场景用例（按 ID 或标题匹配）
func (s *Store) DeleteERScenarios(ctx context.Context, diagramID string, idsOrTitles []string, access ERDiagramAccessContext) (int, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	diag, err := s.getERDiagramLocked(ctx, diagramID)
	if err != nil {
		return 0, 0, err
	}
	if err := s.checkERAccessLocked(ctx, diag, access, true); err != nil {
		return 0, 0, err
	}

	removed := 0
	for _, raw := range idsOrTitles {
		k := strings.TrimSpace(raw)
		if k == "" {
			continue
		}
		res, eErr := s.db.ExecContext(ctx, `
			DELETE FROM er_diagram_scenarios
			WHERE diagram_id = ? AND (id = ? OR LOWER(title) = LOWER(?))
		`, diag.ID, k, k)
		if eErr != nil {
			return removed, 0, core.NewError(core.CodeInternal, "删除 ER 场景用例失败", eErr)
		}
		n, _ := res.RowsAffected()
		removed += int(n)
	}

	now := time.Now().UnixMilli()
	if now <= diag.ScenariosUpdatedAtMs {
		now = diag.ScenariosUpdatedAtMs + 1
	}
	if _, err := s.refreshDiagramScenarioMetaLocked(ctx, diag.ID, now); err != nil {
		return removed, 0, err
	}
	return removed, now, nil
}

// RemapERScenarioTables 当草稿表落库转正（节点 ID 从裸表名升级为 schema.table）时，同步重写该图场景中的表引用，防止软断链
func (s *Store) RemapERScenarioTables(ctx context.Context, diagramID string, idRemap map[string]string) error {
	if len(idRemap) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.listERScenariosLocked(ctx, strings.TrimSpace(diagramID), true)
	if err != nil || len(list) == 0 {
		return err
	}
	now := time.Now().UnixMilli()
	anyChanged := false
	for _, item := range list {
		changed := false
		for i := range item.Bindings {
			if mapped, ok := idRemap[item.Bindings[i].Target]; ok && mapped != item.Bindings[i].Target {
				item.Bindings[i].Target = mapped
				changed = true
			}
		}
		for i := range item.SampleDatasets {
			if mapped, ok := idRemap[item.SampleDatasets[i].Table]; ok && mapped != item.SampleDatasets[i].Table {
				item.SampleDatasets[i].Table = mapped
				changed = true
			}
		}
		for i := range item.Steps {
			for j, ft := range item.Steps[i].FocusTables {
				if mapped, ok := idRemap[ft]; ok && mapped != ft {
					item.Steps[i].FocusTables[j] = mapped
					changed = true
				}
			}
			if len(item.Steps[i].FocusColumns) > 0 {
				nextFC := make(map[string][]string, len(item.Steps[i].FocusColumns))
				fcChanged := false
				for tblKey, cols := range item.Steps[i].FocusColumns {
					if mapped, ok := idRemap[tblKey]; ok && mapped != tblKey {
						nextFC[mapped] = cols
						fcChanged = true
					} else {
						nextFC[tblKey] = cols
					}
				}
				if fcChanged {
					item.Steps[i].FocusColumns = nextFC
					changed = true
				}
			}
		}
		if !changed {
			continue
		}
		anyChanged = true
		bindJSON, _ := json.Marshal(item.Bindings)
		dsJSON, _ := json.Marshal(item.SampleDatasets)
		stepsJSON, _ := json.Marshal(item.Steps)
		_, _ = s.db.ExecContext(ctx, `
			UPDATE er_diagram_scenarios
			SET bindings_json = ?, sample_datasets_json = ?, steps_json = ?, updated_at = ?
			WHERE diagram_id = ? AND id = ?
		`, string(bindJSON), string(dsJSON), string(stepsJSON), now, item.DiagramID, item.ID)
	}
	if anyChanged {
		_, _ = s.refreshDiagramScenarioMetaLocked(ctx, strings.TrimSpace(diagramID), now)
	}
	return nil
}

func (s *Store) cloneERScenariosLocked(ctx context.Context, srcDiagramID, dstDiagramID string, now int64) (int, int64, error) {
	srcList, err := s.listERScenariosLocked(ctx, srcDiagramID, true)
	if err != nil || len(srcList) == 0 {
		return 0, 0, err
	}
	for i, it := range srcList {
		newID := "scn-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
		tagsJSON, _ := json.Marshal(it.Tags)
		bindJSON, _ := json.Marshal(it.Bindings)
		dsJSON, _ := json.Marshal(it.SampleDatasets)
		stepsJSON, _ := json.Marshal(it.Steps)
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO er_diagram_scenarios (
				id, diagram_id, sort_order, title, category, tags_json, bindings_json,
				markdown, sample_datasets_json, steps_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, newID, dstDiagramID, it.SortOrder, it.Title, it.Category,
			string(tagsJSON), string(bindJSON), it.Markdown, string(dsJSON), string(stepsJSON),
			now, now+int64(i))
		if err != nil {
			return 0, 0, err
		}
	}
	ts := now + int64(len(srcList)-1)
	cnt, err := s.refreshDiagramScenarioMetaLocked(ctx, dstDiagramID, ts)
	return cnt, ts, err
}

func (s *Store) refreshDiagramScenarioMetaLocked(ctx context.Context, diagramID string, ts int64) (int, error) {
	var cnt int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM er_diagram_scenarios WHERE diagram_id = ?`, diagramID).Scan(&cnt)
	_, err := s.db.ExecContext(ctx, `
		UPDATE er_diagrams
		SET scenario_count = ?, scenarios_updated_at = ?
		WHERE id = ?
	`, cnt, ts, diagramID)
	if err != nil {
		return cnt, core.NewError(core.CodeInternal, "更新 ER 图场景计数元数据失败", err)
	}
	return cnt, nil
}

func (s *Store) listERScenariosLocked(ctx context.Context, diagramID string, includeDetail bool) ([]ERScenario, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, diagram_id, sort_order, title, category, tags_json, bindings_json,
		       markdown, sample_datasets_json, steps_json, created_at, updated_at
		FROM er_diagram_scenarios
		WHERE diagram_id = ?
		ORDER BY sort_order ASC, created_at ASC
	`, strings.TrimSpace(diagramID))
	if err != nil {
		return nil, core.NewError(core.CodeInternal, "查询 ER 场景用例列表失败", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ERScenario, 0)
	for rows.Next() {
		item, sErr := scanERScenarioRow(rows, includeDetail)
		if sErr != nil {
			return nil, sErr
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanERScenarioRow(sc rowScanner, includeDetail bool) (ERScenario, error) {
	var (
		r                          ERScenario
		tagsJSON, bindJSON, dsJSON string
		stepsJSON                  string
	)
	if err := sc.Scan(
		&r.ID, &r.DiagramID, &r.SortOrder, &r.Title, &r.Category,
		&tagsJSON, &bindJSON, &r.Markdown, &dsJSON, &stepsJSON,
		&r.CreatedAtMs, &r.UpdatedAtMs,
	); err != nil {
		return ERScenario{}, err
	}
	if strings.TrimSpace(tagsJSON) != "" {
		_ = json.Unmarshal([]byte(tagsJSON), &r.Tags)
	}
	if r.Tags == nil {
		r.Tags = []string{}
	}
	if strings.TrimSpace(bindJSON) != "" {
		_ = json.Unmarshal([]byte(bindJSON), &r.Bindings)
	}
	if r.Bindings == nil {
		r.Bindings = []ERScenarioBinding{}
	}
	if includeDetail {
		if strings.TrimSpace(dsJSON) != "" {
			dec := json.NewDecoder(strings.NewReader(dsJSON))
			dec.UseNumber()
			if dec.Decode(&r.SampleDatasets) == nil {
				for di := range r.SampleDatasets {
					for ri := range r.SampleDatasets[di].Rows {
						for k, v := range r.SampleDatasets[di].Rows[ri] {
							r.SampleDatasets[di].Rows[ri][k] = core.NormalizeSafeJSONValue(v)
						}
					}
				}
			}
		}
		if strings.TrimSpace(stepsJSON) != "" {
			_ = json.Unmarshal([]byte(stepsJSON), &r.Steps)
		}
	} else {
		r.Markdown = ""
	}
	if r.SampleDatasets == nil {
		r.SampleDatasets = []ERScenarioSampleDataset{}
	}
	return r, nil
}
