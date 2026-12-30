package schemaops

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/storage"
)

// CompareERDiagramsRequest 双 ER 图（或同一图跨历史版本）纯快照结构化对比入参（零数据库连接开销，毫秒级返回）
type CompareERDiagramsRequest struct {
	LeftDiagramID   string `json:"left_diagram_id" doc:"左侧基准 ER 图 ID"`
	RightDiagramID  string `json:"right_diagram_id,omitempty" doc:"右侧对比 ER 图 ID（同一图跨版本对比时可留空，自动复用 left_diagram_id）"`
	LeftRevisionID  string `json:"left_revision_id,omitempty" doc:"可选：左侧指定历史修订 ID（来自 list_er_revisions；留空取当前最新版）"`
	RightRevisionID string `json:"right_revision_id,omitempty" doc:"可选：右侧指定历史修订 ID（来自 list_er_revisions；留空取当前最新版）"`
	TargetDialect   string `json:"target_dialect,omitempty" doc:"可选：生成表级对齐参考 DDL 的目标方言（留空自动取右侧或左侧图方言）"`
}

// ERDiagramCompareSideSnapshot 单侧 ER 图完整渲染快照（供 Web 双 ReactFlow 并排视口联动对比直接使用）
type ERDiagramCompareSideSnapshot struct {
	Diagram   storage.SavedERDiagramSummary `json:"diagram"`
	Payload   SavedERPayload                `json:"payload"`
	Scenarios []storage.ERScenario          `json:"scenarios" nullable:"false"`
}

// ERDiagramColumnDiff 单列结构或安全语义徽标差异项
type ERDiagramColumnDiff struct {
	Column      string   `json:"column"`
	Status      string   `json:"status" enum:"added_right,only_left,modified"`
	LeftType    string   `json:"left_type,omitempty"`
	RightType   string   `json:"right_type,omitempty"`
	LeftTags    []string `json:"left_tags,omitempty"`
	RightTags   []string `json:"right_tags,omitempty"`
	Differences []string `json:"differences" nullable:"false"`
}

// ERDiagramTableDiff 两张 ER 图按自然表名对齐后的单表差异项
type ERDiagramTableDiff struct {
	TableKey        string                `json:"table_key"`
	TableName       string                `json:"table_name"`
	Status          string                `json:"status" enum:"identical,different,left_only,right_only"`
	LeftNodeID      string                `json:"left_node_id,omitempty"`
	RightNodeID     string                `json:"right_node_id,omitempty"`
	LeftSchema      string                `json:"left_schema,omitempty"`
	RightSchema     string                `json:"right_schema,omitempty"`
	Summary         string                `json:"summary"`
	ColumnDiffs     []ERDiagramColumnDiff `json:"column_diffs" nullable:"false"`
	IndexDiffs      []string              `json:"index_diffs" nullable:"false"`
	CheckDiffs      []string              `json:"check_diffs" nullable:"false"`
	FKDiffs         []string              `json:"fk_diffs" nullable:"false"`
	AlignToRightSQL []string              `json:"align_to_right_sql,omitempty"`
	AlignToLeftSQL  []string              `json:"align_to_left_sql,omitempty"`
}

// ERDiagramScenarioDiff 两侧场景用例对比项
type ERDiagramScenarioDiff struct {
	Title       string   `json:"title"`
	Status      string   `json:"status" enum:"identical,different,left_only,right_only"`
	LeftID      string   `json:"left_id,omitempty"`
	RightID     string   `json:"right_id,omitempty"`
	Differences []string `json:"differences" nullable:"false"`
}

// ERDiagramCompareSummary 双 ER 图结构化比对统计总览
type ERDiagramCompareSummary struct {
	TotalUniqueTables   int `json:"total_unique_tables"`
	IdenticalTables     int `json:"identical_tables"`
	DifferentTables     int `json:"different_tables"`
	LeftOnlyTables      int `json:"left_only_tables"`
	RightOnlyTables     int `json:"right_only_tables"`
	ColumnTagDiffTables int `json:"column_tag_diff_tables"`
	SharedScenarios     int `json:"shared_scenarios"`
	ScenarioDiffCount   int `json:"scenario_diff_count"`
	LeftOnlyScenarios   int `json:"left_only_scenarios"`
	RightOnlyScenarios  int `json:"right_only_scenarios"`
}

// ERDiagramCompareResult 双 ER 图并排结构/徽标/约束/场景全维度对比结果
type ERDiagramCompareResult struct {
	Dialect         string                       `json:"dialect"`
	Left            ERDiagramCompareSideSnapshot `json:"left"`
	Right           ERDiagramCompareSideSnapshot `json:"right"`
	Summary         ERDiagramCompareSummary      `json:"summary"`
	TableDiffs      []ERDiagramTableDiff         `json:"table_diffs" nullable:"false"`
	ScenarioDiffs   []ERDiagramScenarioDiff      `json:"scenario_diffs" nullable:"false"`
	NodeStatusLeft  map[string]string            `json:"node_status_left"`
	NodeStatusRight map[string]string            `json:"node_status_right"`
}

// DiffERDiagrams 在纯内存中对比两张已保存 ER 图（或同一图两个历史修订版本）的表结构、索引、CHECK、外键、安全语义徽标与场景用例（毫秒级返回，零真库依赖）
func (s *Service) DiffERDiagrams(
	ctx context.Context,
	req CompareERDiagramsRequest,
	access storage.ERDiagramAccessContext,
) (ERDiagramCompareResult, error) {
	if s.store == nil {
		return ERDiagramCompareResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
	}
	leftID := strings.TrimSpace(req.LeftDiagramID)
	rightID := strings.TrimSpace(req.RightDiagramID)
	leftRevID := strings.TrimSpace(req.LeftRevisionID)
	rightRevID := strings.TrimSpace(req.RightRevisionID)
	if rightID == "" && (leftRevID != "" || rightRevID != "") {
		rightID = leftID
	}
	if leftID == "" || rightID == "" {
		return ERDiagramCompareResult{}, core.NewError(core.CodeBadRequest, "必须同时指定 left_diagram_id 与 right_diagram_id（同一图跨版本对比时传 left_diagram_id + left_revision_id 即可）", nil)
	}

	leftRec, err := s.store.GetERDiagramForAccess(ctx, leftID, access)
	if err != nil {
		return ERDiagramCompareResult{}, err
	}
	if leftRevID != "" {
		rev, rErr := s.store.GetERDiagramRevision(ctx, leftRec.ID, leftRevID, access)
		if rErr != nil {
			return ERDiagramCompareResult{}, rErr
		}
		leftRec.Name = fmt.Sprintf("%s (v%d)", rev.Name, rev.RevisionNo)
		leftRec.Description = rev.Description
		leftRec.NodeCount = rev.NodeCount
		leftRec.EdgeCount = rev.EdgeCount
		leftRec.PayloadJSON = rev.PayloadJSON
		leftRec.UpdatedAtMs = rev.CreatedAtMs
	}

	rightRec, err := s.store.GetERDiagramForAccess(ctx, rightID, access)
	if err != nil {
		return ERDiagramCompareResult{}, err
	}
	if rightRevID != "" {
		rev, rErr := s.store.GetERDiagramRevision(ctx, rightRec.ID, rightRevID, access)
		if rErr != nil {
			return ERDiagramCompareResult{}, rErr
		}
		rightRec.Name = fmt.Sprintf("%s (v%d)", rev.Name, rev.RevisionNo)
		rightRec.Description = rev.Description
		rightRec.NodeCount = rev.NodeCount
		rightRec.EdgeCount = rev.EdgeCount
		rightRec.PayloadJSON = rev.PayloadJSON
		rightRec.UpdatedAtMs = rev.CreatedAtMs
	}

	leftPayload, err := ParseSavedERPayload(leftRec.PayloadJSON)
	if err != nil {
		return ERDiagramCompareResult{}, core.NewError(core.CodeInternal, "解析左侧 ER 图失败: "+err.Error(), err)
	}
	rightPayload, err := ParseSavedERPayload(rightRec.PayloadJSON)
	if err != nil {
		return ERDiagramCompareResult{}, core.NewError(core.CodeInternal, "解析右侧 ER 图失败: "+err.Error(), err)
	}
	leftScenarios, _ := s.store.ListERScenarios(ctx, leftRec.ID, access, true)
	if leftScenarios == nil {
		leftScenarios = []storage.ERScenario{}
	}
	rightScenarios, _ := s.store.ListERScenarios(ctx, rightRec.ID, access, true)
	if rightScenarios == nil {
		rightScenarios = []storage.ERScenario{}
	}

	dial := core.DialectId(strings.TrimSpace(req.TargetDialect))
	if !dial.IsValid() && rightRec.Driver != "" {
		dial = core.DialectId(rightRec.Driver)
	}
	if !dial.IsValid() && leftRec.Driver != "" {
		dial = core.DialectId(leftRec.Driver)
	}
	if !dial.IsValid() {
		dial = core.DialectPostgres
	}
	emitOpts := EmitOptions{Dialect: dial, QuoteMode: core.QuoteAuto}

	return CompareERDiagramSnapshots(leftRec, leftPayload, leftScenarios, rightRec, rightPayload, rightScenarios, emitOpts), nil
}

// CompareERDiagramSnapshots 纯函数执行双 ER 图全维度快照对比（便于单测与无状态复用）
func CompareERDiagramSnapshots(
	leftRec storage.SavedERDiagram,
	leftPayload SavedERPayload,
	leftScenarios []storage.ERScenario,
	rightRec storage.SavedERDiagram,
	rightPayload SavedERPayload,
	rightScenarios []storage.ERScenario,
	emitOpts EmitOptions,
) ERDiagramCompareResult {
	if leftScenarios == nil {
		leftScenarios = []storage.ERScenario{}
	}
	if rightScenarios == nil {
		rightScenarios = []storage.ERScenario{}
	}

	// 建立裸表名索引（同构微服务对比时左侧 schema 如 billing 与右侧 iam 不同，因此优先按裸表名聚合对齐；同侧多 schema 重名时自动带 schema 前缀区分）
	leftNodes := indexERCompareNodes(leftPayload.Nodes)
	rightNodes := indexERCompareNodes(rightPayload.Nodes)

	allKeys := make([]string, 0, len(leftNodes)+len(rightNodes))
	seen := make(map[string]bool)
	for k := range leftNodes {
		seen[k] = true
		allKeys = append(allKeys, k)
	}
	for k := range rightNodes {
		if !seen[k] {
			seen[k] = true
			allKeys = append(allKeys, k)
		}
	}
	sort.Strings(allKeys)

	nodeStatusLeft := make(map[string]string, len(leftPayload.Nodes))
	nodeStatusRight := make(map[string]string, len(rightPayload.Nodes))
	tableDiffs := make([]ERDiagramTableDiff, 0, len(allKeys))
	var summary ERDiagramCompareSummary
	summary.TotalUniqueTables = len(allKeys)

	for _, key := range allKeys {
		ln, hasL := leftNodes[key]
		rn, hasR := rightNodes[key]

		if hasL && !hasR {
			nodeStatusLeft[ln.ID] = "left_only"
			summary.LeftOnlyTables++
			tableDiffs = append(tableDiffs, ERDiagramTableDiff{
				TableKey:    key,
				TableName:   ln.Entity.Table,
				Status:      "left_only",
				LeftNodeID:  ln.ID,
				LeftSchema:  ln.Entity.Schema,
				Summary:     fmt.Sprintf("仅左侧图存在（%d 列）", len(ln.Entity.Columns)),
				ColumnDiffs: []ERDiagramColumnDiff{},
				IndexDiffs:  []string{},
				CheckDiffs:  []string{},
				FKDiffs:     []string{},
			})
			continue
		}
		if !hasL && hasR {
			nodeStatusRight[rn.ID] = "right_only"
			summary.RightOnlyTables++
			tableDiffs = append(tableDiffs, ERDiagramTableDiff{
				TableKey:    key,
				TableName:   rn.Entity.Table,
				Status:      "right_only",
				RightNodeID: rn.ID,
				RightSchema: rn.Entity.Schema,
				Summary:     fmt.Sprintf("仅右侧图存在（%d 列）", len(rn.Entity.Columns)),
				ColumnDiffs: []ERDiagramColumnDiff{},
				IndexDiffs:  []string{},
				CheckDiffs:  []string{},
				FKDiffs:     []string{},
			})
			continue
		}

		// 两侧共有表：逐列（含语义徽标）、索引、CHECK、外键细粒度对比
		colDiffs, hasTagDiff := diffERColumns(ln.Entity.Columns, rn.Entity.Columns)
		idxDiffs := diffERIndexSummaries(ln.Entity.Indexes, rn.Entity.Indexes, emitOpts.Dialect.Family())
		chkDiffs := diffERCheckSummaries(ln.Entity.Checks, rn.Entity.Checks)
		fkDiffs := diffEREdgeFKs(ln.ID, leftPayload.Edges, rn.ID, rightPayload.Edges, leftPayload.Nodes, rightPayload.Nodes)

		var toRightSQL, toLeftSQL []string
		isDiff := len(colDiffs) > 0 || len(idxDiffs) > 0 || len(chkDiffs) > 0 || len(fkDiffs) > 0
		if isDiff {
			leftTS := erNodeToCompareTableSchema(ln.Entity)
			rightTS := erNodeToCompareTableSchema(rn.Entity)
			// 统一比对时的表名/模式，避免跨 Schema（如 billing vs iam）触发无意义的 RENAME TABLE
			leftTSNorm := leftTS
			leftTSNorm.Schema = rightTS.Schema
			leftTSNorm.Name = rightTS.Name
			toRightSQL = EmitAlterTable(leftTSNorm, rightTS, emitOpts).Statements
			rightTSNorm := rightTS
			rightTSNorm.Schema = leftTS.Schema
			rightTSNorm.Name = leftTS.Name
			toLeftSQL = EmitAlterTable(rightTSNorm, leftTS, emitOpts).Statements
		}

		if hasTagDiff {
			summary.ColumnTagDiffTables++
		}

		status := "identical"
		sumText := "结构、约束与安全徽标 100% 完全同构"
		if isDiff {
			status = "different"
			summary.DifferentTables++
			var parts []string
			if len(colDiffs) > 0 {
				parts = append(parts, fmt.Sprintf("%d 列差异", len(colDiffs)))
			}
			if len(idxDiffs) > 0 {
				parts = append(parts, fmt.Sprintf("%d 索引差异", len(idxDiffs)))
			}
			if len(chkDiffs) > 0 {
				parts = append(parts, fmt.Sprintf("%d CHECK 差异", len(chkDiffs)))
			}
			if len(fkDiffs) > 0 {
				parts = append(parts, fmt.Sprintf("%d 关系差异", len(fkDiffs)))
			}
			sumText = strings.Join(parts, " · ")
		} else {
			summary.IdenticalTables++
		}

		nodeStatusLeft[ln.ID] = status
		nodeStatusRight[rn.ID] = status
		tableDiffs = append(tableDiffs, ERDiagramTableDiff{
			TableKey:        key,
			TableName:       ln.Entity.Table,
			Status:          status,
			LeftNodeID:      ln.ID,
			RightNodeID:     rn.ID,
			LeftSchema:      ln.Entity.Schema,
			RightSchema:     rn.Entity.Schema,
			Summary:         sumText,
			ColumnDiffs:     colDiffs,
			IndexDiffs:      idxDiffs,
			CheckDiffs:      chkDiffs,
			FKDiffs:         fkDiffs,
			AlignToRightSQL: toRightSQL,
			AlignToLeftSQL:  toLeftSQL,
		})
	}

	// 场景用例对比（按标题对齐）
	leftScMap := make(map[string]storage.ERScenario, len(leftScenarios))
	rightScMap := make(map[string]storage.ERScenario, len(rightScenarios))
	scKeys := make([]string, 0, len(leftScenarios)+len(rightScenarios))
	scSeen := make(map[string]bool)
	for _, sc := range leftScenarios {
		k := strings.ToLower(strings.TrimSpace(sc.Title))
		leftScMap[k] = sc
		if !scSeen[k] {
			scSeen[k] = true
			scKeys = append(scKeys, k)
		}
	}
	for _, sc := range rightScenarios {
		k := strings.ToLower(strings.TrimSpace(sc.Title))
		rightScMap[k] = sc
		if !scSeen[k] {
			scSeen[k] = true
			scKeys = append(scKeys, k)
		}
	}
	sort.Strings(scKeys)

	scenarioDiffs := make([]ERDiagramScenarioDiff, 0, len(scKeys))
	for _, k := range scKeys {
		ls, hasL := leftScMap[k]
		rs, hasR := rightScMap[k]
		if hasL && !hasR {
			summary.LeftOnlyScenarios++
			scenarioDiffs = append(scenarioDiffs, ERDiagramScenarioDiff{
				Title:       ls.Title,
				Status:      "left_only",
				LeftID:      ls.ID,
				Differences: []string{"仅左侧图存在该场景"},
			})
			continue
		}
		if !hasL && hasR {
			summary.RightOnlyScenarios++
			scenarioDiffs = append(scenarioDiffs, ERDiagramScenarioDiff{
				Title:       rs.Title,
				Status:      "right_only",
				RightID:     rs.ID,
				Differences: []string{"仅右侧图存在该场景"},
			})
			continue
		}
		summary.SharedScenarios++
		var diffs []string
		if len(ls.Bindings) != len(rs.Bindings) {
			diffs = append(diffs, fmt.Sprintf("绑定表数不同 (%d vs %d)", len(ls.Bindings), len(rs.Bindings)))
		}
		if len(ls.Steps) != len(rs.Steps) {
			diffs = append(diffs, fmt.Sprintf("故事板步骤数不同 (%d vs %d)", len(ls.Steps), len(rs.Steps)))
		}
		if len(ls.SampleDatasets) != len(rs.SampleDatasets) {
			diffs = append(diffs, fmt.Sprintf("示例数据集数量不同 (%d vs %d)", len(ls.SampleDatasets), len(rs.SampleDatasets)))
		}
		if strings.TrimSpace(ls.Markdown) != strings.TrimSpace(rs.Markdown) {
			diffs = append(diffs, "Markdown 说明正文存在差异")
		}
		st := "identical"
		if len(diffs) > 0 {
			st = "different"
			summary.ScenarioDiffCount++
		} else {
			diffs = []string{}
		}
		scenarioDiffs = append(scenarioDiffs, ERDiagramScenarioDiff{
			Title:       ls.Title,
			Status:      st,
			LeftID:      ls.ID,
			RightID:     rs.ID,
			Differences: diffs,
		})
	}

	return ERDiagramCompareResult{
		Dialect: string(emitOpts.Dialect),
		Left: ERDiagramCompareSideSnapshot{
			Diagram:   leftRec.SavedERDiagramSummary,
			Payload:   leftPayload,
			Scenarios: leftScenarios,
		},
		Right: ERDiagramCompareSideSnapshot{
			Diagram:   rightRec.SavedERDiagramSummary,
			Payload:   rightPayload,
			Scenarios: rightScenarios,
		},
		Summary:         summary,
		TableDiffs:      tableDiffs,
		ScenarioDiffs:   scenarioDiffs,
		NodeStatusLeft:  nodeStatusLeft,
		NodeStatusRight: nodeStatusRight,
	}
}

func indexERCompareNodes(nodes []SavedERNode) map[string]SavedERNode {
	bareCount := make(map[string]int, len(nodes))
	for _, n := range nodes {
		bareCount[strings.ToLower(strings.TrimSpace(n.Entity.Table))]++
	}
	out := make(map[string]SavedERNode, len(nodes))
	for _, n := range nodes {
		tbl := strings.ToLower(strings.TrimSpace(n.Entity.Table))
		if tbl == "" {
			tbl = strings.ToLower(strings.TrimSpace(n.ID))
		}
		key := tbl
		if bareCount[tbl] > 1 && strings.TrimSpace(n.Entity.Schema) != "" {
			key = strings.ToLower(strings.TrimSpace(n.Entity.Schema)) + "." + tbl
		}
		out[key] = n
	}
	return out
}

func diffERColumns(leftCols, rightCols []ERColumn) ([]ERDiagramColumnDiff, bool) {
	lMap := make(map[string]ERColumn, len(leftCols))
	rMap := make(map[string]ERColumn, len(rightCols))
	order := make([]string, 0, len(leftCols)+len(rightCols))
	seen := make(map[string]bool)
	for _, c := range leftCols {
		k := strings.ToLower(strings.TrimSpace(c.Name))
		lMap[k] = c
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
	}
	for _, c := range rightCols {
		k := strings.ToLower(strings.TrimSpace(c.Name))
		rMap[k] = c
		if !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
	}

	diffs := make([]ERDiagramColumnDiff, 0)
	hasTagDiff := false
	for _, k := range order {
		lc, hasL := lMap[k]
		rc, hasR := rMap[k]
		if hasL && !hasR {
			diffs = append(diffs, ERDiagramColumnDiff{
				Column:      lc.Name,
				Status:      "only_left",
				LeftType:    lc.DataType,
				LeftTags:    lc.SemanticTags,
				Differences: []string{"右侧表缺少该列"},
			})
			continue
		}
		if !hasL && hasR {
			diffs = append(diffs, ERDiagramColumnDiff{
				Column:      rc.Name,
				Status:      "added_right",
				RightType:   rc.DataType,
				RightTags:   rc.SemanticTags,
				Differences: []string{"右侧表新增该列"},
			})
			continue
		}
		var changes []string
		if !strings.EqualFold(strings.TrimSpace(lc.DataType), strings.TrimSpace(rc.DataType)) {
			changes = append(changes, fmt.Sprintf("类型 %s → %s", lc.DataType, rc.DataType))
		}
		if lc.Nullable != rc.Nullable {
			changes = append(changes, fmt.Sprintf("空性 nullable=%v → %v", lc.Nullable, rc.Nullable))
		}
		if lc.IsPrimaryKey != rc.IsPrimaryKey {
			changes = append(changes, fmt.Sprintf("主键 PK=%v → %v", lc.IsPrimaryKey, rc.IsPrimaryKey))
		}
		if strings.TrimSpace(lc.DefaultExpr) != strings.TrimSpace(rc.DefaultExpr) {
			changes = append(changes, fmt.Sprintf("默认值 %q → %q", lc.DefaultExpr, rc.DefaultExpr))
		}
		if !equalStringSetFold(lc.SemanticTags, rc.SemanticTags) {
			hasTagDiff = true
			changes = append(changes, fmt.Sprintf("安全徽标 [%s] → [%s]", strings.Join(lc.SemanticTags, ","), strings.Join(rc.SemanticTags, ",")))
		}
		if len(changes) > 0 {
			diffs = append(diffs, ERDiagramColumnDiff{
				Column:      lc.Name,
				Status:      "modified",
				LeftType:    lc.DataType,
				RightType:   rc.DataType,
				LeftTags:    lc.SemanticTags,
				RightTags:   rc.SemanticTags,
				Differences: changes,
			})
		}
	}
	return diffs, hasTagDiff
}

func diffERIndexSummaries(leftIdxs, rightIdxs []catalog.IndexDef, fam core.DialectFamily) []string {
	lMap := make(map[string]catalog.IndexDef)
	for _, it := range leftIdxs {
		if it.Primary {
			continue
		}
		lMap[strings.ToLower(strings.TrimSpace(it.Name))] = it
	}
	rMap := make(map[string]catalog.IndexDef)
	for _, it := range rightIdxs {
		if it.Primary {
			continue
		}
		rMap[strings.ToLower(strings.TrimSpace(it.Name))] = it
	}
	var out []string
	for k, lv := range lMap {
		rv, ok := rMap[k]
		if !ok {
			out = append(out, fmt.Sprintf("索引 %s 仅左侧存在 (%s)", lv.Name, strings.Join(lv.Columns, ",")))
		} else if !idxEqual(lv, rv, fam) {
			out = append(out, fmt.Sprintf("索引 %s 定义存在差异（列/唯一性/WHERE/OpClass）", lv.Name))
		}
	}
	for k, rv := range rMap {
		if _, ok := lMap[k]; !ok {
			out = append(out, fmt.Sprintf("索引 %s 仅右侧存在 (%s)", rv.Name, strings.Join(rv.Columns, ",")))
		}
	}
	sort.Strings(out)
	if out == nil {
		return []string{}
	}
	return out
}

func diffERCheckSummaries(leftChks, rightChks []catalog.CheckDef) []string {
	lMap := make(map[string]string)
	for _, c := range leftChks {
		k := strings.ToLower(strings.TrimSpace(c.Name))
		if k == "" {
			k = normalizeIndexWhere(c.Expression)
		}
		lMap[k] = normalizeIndexWhere(c.Expression)
	}
	rMap := make(map[string]string)
	for _, c := range rightChks {
		k := strings.ToLower(strings.TrimSpace(c.Name))
		if k == "" {
			k = normalizeIndexWhere(c.Expression)
		}
		rMap[k] = normalizeIndexWhere(c.Expression)
	}
	var out []string
	for k, lv := range lMap {
		rv, ok := rMap[k]
		if !ok {
			out = append(out, fmt.Sprintf("CHECK %s 仅左侧存在", k))
		} else if lv != rv {
			out = append(out, fmt.Sprintf("CHECK %s 表达式变更", k))
		}
	}
	for k := range rMap {
		if _, ok := lMap[k]; !ok {
			out = append(out, fmt.Sprintf("CHECK %s 仅右侧存在", k))
		}
	}
	sort.Strings(out)
	if out == nil {
		return []string{}
	}
	return out
}

func diffEREdgeFKs(
	leftNodeID string, leftEdges []SavedEREdge,
	rightNodeID string, rightEdges []SavedEREdge,
	leftNodes, rightNodes []SavedERNode,
) []string {
	tableOf := func(nodes []SavedERNode) map[string]string {
		m := make(map[string]string, len(nodes))
		for _, n := range nodes {
			m[n.ID] = strings.ToLower(strings.TrimSpace(n.Entity.Table))
		}
		return m
	}
	lTbl := tableOf(leftNodes)
	rTbl := tableOf(rightNodes)

	collect := func(nodeID string, edges []SavedEREdge, tblMap map[string]string) map[string]string {
		res := make(map[string]string)
		for _, e := range edges {
			if e.Data.Origin == "annotation" || e.Source != nodeID {
				continue
			}
			tgt := tblMap[e.Target]
			if tgt == "" {
				tgt = strings.ToLower(e.Target)
			}
			var pairs []string
			for _, p := range EdgeColumnPairs(e.Data) {
				pairs = append(pairs, strings.ToLower(p.SourceColumn)+"->"+strings.ToLower(p.TargetColumn))
			}
			sort.Strings(pairs)
			sig := fmt.Sprintf("%s(%s)[%s]", tgt, strings.Join(pairs, ","), strings.ToLower(e.Data.Origin))
			res[sig] = sig
		}
		return res
	}
	lMap := collect(leftNodeID, leftEdges, lTbl)
	rMap := collect(rightNodeID, rightEdges, rTbl)
	var out []string
	for k := range lMap {
		if _, ok := rMap[k]; !ok {
			out = append(out, "关系 "+k+" 仅左侧存在")
		}
	}
	for k := range rMap {
		if _, ok := lMap[k]; !ok {
			out = append(out, "关系 "+k+" 仅右侧存在")
		}
	}
	sort.Strings(out)
	if out == nil {
		return []string{}
	}
	return out
}

func erNodeToCompareTableSchema(ent ERNode) catalog.TableSchema {
	cols := make([]catalog.ColumnDef, 0, len(ent.Columns))
	var pk []string
	for i, c := range ent.Columns {
		var defPtr *string
		if strings.TrimSpace(c.DefaultExpr) != "" {
			d := strings.TrimSpace(c.DefaultExpr)
			defPtr = &d
		}
		cols = append(cols, catalog.ColumnDef{
			Name:          c.Name,
			DataType:      c.DataType,
			Nullable:      c.Nullable,
			DefaultExpr:   defPtr,
			Comment:       c.Comment,
			Ordinal:       i + 1,
			AutoIncrement: c.AutoIncrement,
			IsPrimaryKey:  c.IsPrimaryKey,
		})
		if c.IsPrimaryKey {
			pk = append(pk, c.Name)
		}
	}
	idxs := make([]catalog.IndexDef, 0, len(ent.Indexes))
	for _, ix := range ent.Indexes {
		idxs = append(idxs, catalog.IndexDef{
			Name:      ix.Name,
			Columns:   ix.Columns,
			Unique:    ix.Unique,
			Primary:   ix.Primary,
			IndexType: ix.IndexType,
			OpClass:   ix.OpClass,
			Where:     ix.Where,
		})
	}
	chks := make([]catalog.CheckDef, 0, len(ent.Checks))
	for _, ck := range ent.Checks {
		chks = append(chks, catalog.CheckDef{
			Name:       ck.Name,
			Expression: ck.Expression,
		})
	}
	return catalog.TableSchema{
		Schema:     ent.Schema,
		Name:       ent.Table,
		Kind:       catalog.KindTable,
		Comment:    ent.Comment,
		Columns:    cols,
		PrimaryKey: pk,
		Indexes:    idxs,
		Checks:     chks,
	}
}

func equalStringSetFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := make(map[string]bool, len(a))
	for _, x := range a {
		sa[strings.ToLower(strings.TrimSpace(x))] = true
	}
	for _, y := range b {
		if !sa[strings.ToLower(strings.TrimSpace(y))] {
			return false
		}
	}
	return true
}
