package schemaops

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// InferredERRelation 启发式推理出的候选隐式弱关联（纯只读推荐，供 Agent 结合业务代码甄别）
type InferredERRelation struct {
	SourceTable   string         `json:"source_table"`
	TargetTable   string         `json:"target_table"`
	ColumnPairs   []ERColumnPair `json:"column_pairs"`
	Cardinality   string         `json:"cardinality"`
	Confidence    string         `json:"confidence" enum:"high,medium,low"`
	Reason        string         `json:"reason"`
	AlreadyLinked bool           `json:"already_linked,omitempty"`
}

// InferERRelationsRequest 隐式弱关联推理入参（支持直接指定 diagram_id，或指定 conn_id/database/schema 在线自省推理）
type InferERRelationsRequest struct {
	DiagramID string   `json:"diagram_id,omitempty"`
	ConnID    string   `json:"conn_id,omitempty"`
	Database  string   `json:"database,omitempty"`
	Schema    string   `json:"schema,omitempty"`
	Tables    []string `json:"tables,omitempty"`
	MinConf   string   `json:"min_confidence,omitempty"` // high | medium(默认) | low
}

// InferERRelationsResult 启发式推理返回结果
type InferERRelationsResult struct {
	TableCount     int                  `json:"table_count"`
	ExistingEdges  int                  `json:"existing_edges"`
	CandidateCount int                  `json:"candidate_count"`
	Candidates     []InferredERRelation `json:"candidates" nullable:"false"`
}

// InferERRelations 基于表名前缀/单复数词干、主键匹配与类型族兼容执行确定性隐式关联推理
func (s *Service) InferERRelations(
	ctx context.Context,
	req InferERRelationsRequest,
	access storage.ERDiagramAccessContext,
) (InferERRelationsResult, error) {
	var (
		nodes []ERNode
		edges []SavedEREdge
	)

	if did := strings.TrimSpace(req.DiagramID); did != "" {
		if s.store == nil {
			return InferERRelationsResult{}, core.NewError(core.CodeInternal, "配置仓库未初始化", nil)
		}
		rec, err := s.store.GetERDiagramForAccess(ctx, did, access)
		if err != nil {
			return InferERRelationsResult{}, err
		}
		payload, err := ParseSavedERPayload(rec.PayloadJSON)
		if err != nil {
			return InferERRelationsResult{}, core.NewError(core.CodeInternal, err.Error(), err)
		}
		for _, n := range payload.Nodes {
			nodes = append(nodes, n.Entity)
		}
		edges = payload.Edges
	} else {
		connID := strings.TrimSpace(req.ConnID)
		if connID == "" {
			return InferERRelationsResult{}, core.NewError(core.CodeBadRequest, "必须提供 diagram_id 或 conn_id", nil)
		}
		if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
			if _, ok := access.AllowedConnIDs[connID]; !ok {
				return InferERRelationsResult{}, core.NewError(core.CodeForbidden, "连接 "+connID+" 不在当前白名单内", nil)
			}
		}
		if s.store != nil {
			ok, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
			if accErr != nil {
				return InferERRelationsResult{}, accErr
			}
			if !ok {
				return InferERRelationsResult{}, core.NewError(core.CodeForbidden, "无权访问目标私有数据库连接", nil)
			}
		}
		openRes, err := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   connID,
			Database: strings.TrimSpace(req.Database),
			Mode:     session.ModeEphemeral,
		})
		if err != nil {
			return InferERRelationsResult{}, core.NewError(core.CodeConnFailed, "连接数据库失败: "+err.Error(), err)
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)

		tsList, _, err := s.introspectBatchWithMeta(ctx, openRes.SessionID, strings.TrimSpace(req.Schema), req.Tables, 120)
		if err != nil {
			return InferERRelationsResult{}, err
		}
		diag := BuildERDiagram(req.Database, req.Schema, tsList)
		nodes = diag.Nodes
		for _, fk := range diag.Edges {
			edges = append(edges, SavedEREdge{
				ID:     fk.ID,
				Source: fk.SourceNodeID,
				Target: fk.TargetNodeID,
				Data: SavedEREdgeData{
					Origin:       "fk",
					SourceColumn: fk.SourceColumn,
					TargetColumn: fk.TargetColumn,
				},
			})
		}
	}

	cands := InferRelationsFromNodes(nodes, edges, req.MinConf)
	return InferERRelationsResult{
		TableCount:     len(nodes),
		ExistingEdges:  len(edges),
		CandidateCount: len(cands),
		Candidates:     cands,
	}, nil
}

// InferRelationsFromNodes 纯函数版确定性隐式关联推理引擎（零副作用，易单测）
func InferRelationsFromNodes(nodes []ERNode, existingEdges []SavedEREdge, minConf string) []InferredERRelation {
	if len(nodes) < 2 {
		return []InferredERRelation{}
	}
	minRank := confRank(minConf)
	if minConf == "" {
		minRank = confRank("medium")
	}

	// 建立已有连线集合（忽略方向或同向已连过的字段对）
	linkedSet := make(map[string]bool)
	for _, e := range existingEdges {
		if e.Data.Origin == "annotation" {
			continue
		}
		linkedSet[edgeNaturalKey(e.Source, e.Target, EdgeColumnPairs(e.Data))] = true
	}

	// 为每张目标表构建：词干别名 -> 单列主键信息
	type targetEntry struct {
		node  ERNode
		pkCol ERColumn
		stem  string
	}
	stemTargets := make(map[string][]targetEntry)
	for _, n := range nodes {
		var pks []ERColumn
		for _, c := range n.Columns {
			if c.IsPrimaryKey {
				pks = append(pks, c)
			}
		}
		if len(pks) != 1 {
			continue
		}
		pk := pks[0]
		for _, stem := range tableStems(n.Table) {
			stemTargets[stem] = append(stemTargets[stem], targetEntry{
				node:  n,
				pkCol: pk,
				stem:  stem,
			})
		}
	}

	cands := make([]InferredERRelation, 0)
	seen := make(map[string]bool)

	for _, src := range nodes {
		for _, col := range src.Columns {
			if col.IsPrimaryKey {
				continue
			}
			colLow := strings.ToLower(strings.TrimSpace(col.Name))
			prefix, suffixKind := splitRefColumnName(colLow)
			if prefix == "" {
				continue
			}

			targets := stemTargets[prefix]
			if len(targets) == 0 {
				// 尝试再剥一次单复数词干
				targets = stemTargets[singularize(prefix)]
			}
			for _, tgt := range targets {
				if tgt.node.ID == src.ID {
					continue
				}
				pairs := []ERColumnPair{{SourceColumn: col.Name, TargetColumn: tgt.pkCol.Name}}
				nk := edgeNaturalKey(src.ID, tgt.node.ID, pairs)
				if seen[nk] {
					continue
				}
				seen[nk] = true

				typeCompat := typeFamilyMatch(col.DataType, tgt.pkCol.DataType)
				conf := "medium"
				tgtLabel := tgt.node.Table
				if badge := FormatNodeSourceBadge(tgt.node, ""); badge != "" {
					tgtLabel = fmt.Sprintf("[%s] %s", badge, tgt.node.Table)
				}
				reason := fmt.Sprintf("列名 %s 匹配目标表 %s 主键 %s（%s）", col.Name, tgtLabel, tgt.pkCol.Name, suffixKind)

				if suffixKind == "_id" && typeCompat {
					conf = "high"
					reason += "，且数据类型族一致"
				} else if !typeCompat {
					conf = "low"
					reason += fmt.Sprintf("，但类型存在差异（%s vs %s）", col.DataType, tgt.pkCol.DataType)
				}
				if col.Comment != "" && (strings.Contains(col.Comment, tgt.node.Table) || (tgt.node.Comment != "" && hasSharedKeyword(col.Comment, tgt.node.Comment))) {
					if conf == "medium" {
						conf = "high"
					}
					reason += "，注释语义高度吻合"
				}

				if confRank(conf) < minRank {
					continue
				}
				card := "N:1"
				if col.Unique {
					card = "1:1"
				}
				cands = append(cands, InferredERRelation{
					SourceTable:   src.ID,
					TargetTable:   tgt.node.ID,
					ColumnPairs:   pairs,
					Cardinality:   card,
					Confidence:    conf,
					Reason:        reason,
					AlreadyLinked: linkedSet[nk],
				})
			}
		}
	}

	sort.Slice(cands, func(i, j int) bool {
		ri, rj := confRank(cands[i].Confidence), confRank(cands[j].Confidence)
		if ri != rj {
			return ri > rj
		}
		if cands[i].AlreadyLinked != cands[j].AlreadyLinked {
			return !cands[i].AlreadyLinked
		}
		if cands[i].SourceTable != cands[j].SourceTable {
			return cands[i].SourceTable < cands[j].SourceTable
		}
		return cands[i].TargetTable < cands[j].TargetTable
	})
	return cands
}

func confRank(c string) int {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 2
	}
}

var commonTablePrefixes = []string{"t_", "tbl_", "tb_", "sys_", "biz_", "ods_", "dwd_", "dim_", "app_"}

func tableStems(table string) []string {
	low := strings.ToLower(strings.TrimSpace(table))
	if low == "" {
		return nil
	}
	set := map[string]bool{low: true, singularize(low): true}
	for _, p := range commonTablePrefixes {
		if strings.HasPrefix(low, p) && len(low) > len(p)+1 {
			stripped := strings.TrimPrefix(low, p)
			set[stripped] = true
			set[singularize(stripped)] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

func singularize(w string) string {
	if strings.HasSuffix(w, "ies") && len(w) > 4 {
		return w[:len(w)-3] + "y"
	}
	if strings.HasSuffix(w, "ses") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes") {
		return w[:len(w)-2]
	}
	if strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && len(w) > 2 {
		return w[:len(w)-1]
	}
	return w
}

func splitRefColumnName(col string) (prefix string, suffixKind string) {
	for _, suf := range []string{"_id", "_uid", "_code", "_no", "_key"} {
		if strings.HasSuffix(col, suf) && len(col) > len(suf)+1 {
			return strings.TrimSuffix(col, suf), suf
		}
	}
	if strings.HasSuffix(col, "id") && len(col) > 3 && !strings.HasSuffix(col, "_id") && col != "uuid" && col != "guid" && col != "valid" && col != "paid" {
		return strings.TrimSuffix(col, "id"), "id"
	}
	return "", ""
}

func typeFamilyMatch(a, b string) bool {
	fa, fb := normalizeTypeFamily(a), normalizeTypeFamily(b)
	return fa != "" && fa == fb
}

func normalizeTypeFamily(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	// 先识别数组类型，避免 PG bigint[] 因含 "int" 被误判为普通整型
	if strings.HasSuffix(s, "[]") || strings.HasPrefix(s, "array") || strings.HasPrefix(s, "_") {
		return "array"
	}
	// 去除括号长度精度，仅提取基础类型名
	if idx := strings.IndexByte(s, '('); idx > 0 {
		s = s[:idx]
	}
	// 去除 unsigned / signed / zerofill / varying / without time zone 等修饰
	s = strings.TrimSpace(s)
	switch {
	case strings.Contains(s, "json"):
		return "json"
	case strings.Contains(s, "bool"):
		return "bool"
	case strings.Contains(s, "uuid") || s == "uniqueidentifier":
		return "uuid"
	case strings.Contains(s, "int") || strings.Contains(s, "serial") || s == "number":
		return "int"
	case strings.Contains(s, "char") || strings.Contains(s, "text") || s == "string" || s == "clob" || s == "nvarchar" || s == "varchar2":
		return "str"
	case strings.Contains(s, "dec") || strings.Contains(s, "num") || strings.Contains(s, "float") || strings.Contains(s, "double") || s == "real" || s == "money":
		return "num"
	case strings.Contains(s, "blob") || strings.Contains(s, "bytea") || strings.Contains(s, "binary") || s == "raw" || s == "image":
		return "binary"
	case strings.Contains(s, "timestamp") || strings.Contains(s, "datetime"):
		return "timestamp"
	case s == "date":
		return "date"
	case strings.HasPrefix(s, "time"):
		return "time"
	default:
		return s
	}
}

func hasSharedKeyword(a, b string) bool {
	// 简易双字 CJK 词块重合检测（无外部分词依赖）
	ra := []rune(strings.TrimSpace(a))
	rb := strings.TrimSpace(b)
	for i := 0; i+1 < len(ra); i++ {
		if isWideRune(ra[i]) && isWideRune(ra[i+1]) {
			if strings.Contains(rb, string(ra[i:i+2])) {
				return true
			}
		}
	}
	return false
}
