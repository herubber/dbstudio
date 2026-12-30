package schemaops

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	erDataAuditMaxProbes = 40
	erDataAuditTimeout   = 15 * time.Second
)

// AuditERDataRequest 基于 ER 图逻辑弱关联边与枚举字典卡对真实数据库执行只读数据完整性体检入参
type AuditERDataRequest struct {
	DiagramID         string                           `json:"diagram_id"`
	ConnID            string                           `json:"conn_id,omitempty"`
	Database          string                           `json:"database,omitempty"`
	Schema            string                           `json:"schema,omitempty"`
	CheckLogicalEdges *bool                            `json:"check_logical_edges,omitempty"` // 默认 true：检测 logical / planned_fk 边孤儿外键值
	CheckPhysicalFKs  bool                             `json:"check_physical_fks,omitempty"`  // 可选：是否一并检测物理外键
	CheckEnumCards    *bool                            `json:"check_enum_cards,omitempty"`    // 默认 true：检测 enumCard 锚定列的未登记脏枚举值
	RespectSoftDelete *bool                            `json:"respect_soft_delete,omitempty"` // 默认 true：自动探测 is_del / deleted_at 列过滤已软删行
	IgnoreValues      []string                         `json:"ignore_values,omitempty"`       // 可选：孤儿键探针中忽略的约定哨兵值（如 ["0", ""] 表示系统账号或未分配占位，不计为孤儿违例）
	SampleLimit       int                              `json:"sample_limit,omitempty"`        // 每条探针最多返回的违例样例数（默认 10，上限 30）
	MaskSensitive     bool                             `json:"-"`
	Sanitize          func(colName, raw string) string `json:"-"`
}

// EREdgeOrphanCheckResult 单条逻辑弱关联边的孤儿键探针结果
type EREdgeOrphanCheckResult struct {
	EdgeID          string   `json:"edge_id"`
	Origin          string   `json:"origin"`
	SourceTable     string   `json:"source_table"`
	SourceColumn    string   `json:"source_column"`
	TargetTable     string   `json:"target_table"`
	TargetColumn    string   `json:"target_column"`
	Status          string   `json:"status" enum:"ok,violated,skipped,error"`
	SampleCount     int      `json:"sample_count"`
	HasMore         bool     `json:"has_more,omitempty"`
	SampleOrphans   []string `json:"sample_orphans,omitempty"`
	SoftDeleteGuard string   `json:"soft_delete_guard,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

// EREnumDirtyCheckResult 单张枚举字典卡的脏码值探针结果
type EREnumDirtyCheckResult struct {
	AnnotationID    string              `json:"annotation_id"`
	Title           string              `json:"title"`
	Table           string              `json:"table"`
	Column          string              `json:"column"`
	AllowedCodes    []string            `json:"allowed_codes" nullable:"false"`
	Status          string              `json:"status" enum:"ok,violated,skipped,error"`
	DirtyValues     []EREnumDirtySample `json:"dirty_values,omitempty"`
	HasMore         bool                `json:"has_more,omitempty"`
	SoftDeleteGuard string              `json:"soft_delete_guard,omitempty"`
	Reason          string              `json:"reason,omitempty"`
}

// EREnumDirtySample 检出的单条未登记脏枚举值与出现频次
type EREnumDirtySample struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

// AuditERDataResult ER 弱关联与枚举卡真库数据完整性体检综合报告
type AuditERDataResult struct {
	DiagramID      string                    `json:"diagram_id"`
	DiagramName    string                    `json:"diagram_name"`
	ConnID         string                    `json:"conn_id"`
	Dialect        core.DialectId            `json:"dialect"`
	HealthScore    int                       `json:"health_score"` // 0~100 数据完整性健康分
	TotalChecks    int                       `json:"total_checks"`
	PassedChecks   int                       `json:"passed_checks"`
	ViolatedChecks int                       `json:"violated_checks"`
	SkippedChecks  int                       `json:"skipped_checks"`
	ErrorChecks    int                       `json:"error_checks"`
	EdgeChecks     []EREdgeOrphanCheckResult `json:"edge_checks" nullable:"false"`
	EnumChecks     []EREnumDirtyCheckResult  `json:"enum_checks" nullable:"false"`
	Warnings       []string                  `json:"warnings,omitempty"`
	DurationMs     int64                     `json:"duration_ms"`
}

// AuditERDataIntegrity 沿 ER 图声明的业务弱关联边与枚举字典卡，对线上真实数据库执行有界只读孤儿键与脏枚举值体检。
func (s *Service) AuditERDataIntegrity(
	ctx context.Context,
	req AuditERDataRequest,
	access storage.ERDiagramAccessContext,
) (AuditERDataResult, error) {
	start := time.Now()
	if s.store == nil || s.sessions == nil {
		return AuditERDataResult{}, core.NewError(core.CodeInternal, "配置仓库或会话服务未初始化", nil)
	}
	did := strings.TrimSpace(req.DiagramID)
	if did == "" {
		return AuditERDataResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 diagram_id", nil)
	}
	rec, err := s.store.GetERDiagramForAccess(ctx, did, access)
	if err != nil {
		return AuditERDataResult{}, err
	}

	connID := strings.TrimSpace(req.ConnID)
	if connID == "" {
		connID = strings.TrimSpace(rec.ConnID)
	}
	if connID == "" {
		return AuditERDataResult{}, core.NewError(core.CodeBadRequest, "ER 图未绑定连接且未传入 conn_id，无法执行真库数据体检", nil)
	}
	if access.RestrictConnScope && len(access.AllowedConnIDs) > 0 {
		if _, ok := access.AllowedConnIDs[connID]; !ok {
			return AuditERDataResult{}, core.NewError(core.CodeForbidden, "连接不在当前允许访问的白名单中: "+connID, nil)
		}
	}
	okAcc, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
	if accErr != nil {
		return AuditERDataResult{}, accErr
	}
	if !okAcc {
		return AuditERDataResult{}, core.NewError(core.CodeForbidden, "无权访问目标数据库连接", nil)
	}

	payload, err := ParseSavedERPayload(rec.PayloadJSON)
	if err != nil {
		return AuditERDataResult{}, core.NewError(core.CodeInternal, err.Error(), err)
	}

	dbName := strings.TrimSpace(req.Database)
	if dbName == "" {
		dbName = strings.TrimSpace(rec.Database)
	}
	defaultSch := strings.TrimSpace(req.Schema)
	if defaultSch == "" {
		defaultSch = strings.TrimSpace(rec.Schema)
	}
	sampleLimit := req.SampleLimit
	if sampleLimit <= 0 {
		sampleLimit = 10
	}
	if sampleLimit > 30 {
		sampleLimit = 30
	}
	checkLogical := true
	if req.CheckLogicalEdges != nil {
		checkLogical = *req.CheckLogicalEdges
	}
	checkEnums := true
	if req.CheckEnumCards != nil {
		checkEnums = *req.CheckEnumCards
	}
	respectSoftDel := true
	if req.RespectSoftDelete != nil {
		respectSoftDel = *req.RespectSoftDelete
	}

	tCtx, cancel := context.WithTimeout(ctx, erDataAuditTimeout)
	defer cancel()

	openRes, err := s.sessions.Open(tCtx, session.OpenOptions{
		ConnID:   connID,
		Database: dbName,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return AuditERDataResult{}, err
	}
	defer s.sessions.Close(context.Background(), openRes.SessionID)

	res := AuditERDataResult{
		DiagramID:   rec.ID,
		DiagramName: rec.Name,
		ConnID:      connID,
		Dialect:     openRes.Dialect,
		HealthScore: 100,
		EdgeChecks:  []EREdgeOrphanCheckResult{},
		EnumChecks:  []EREnumDirtyCheckResult{},
	}

	nodeByID := make(map[string]SavedERNode, len(payload.Nodes))
	for _, n := range payload.Nodes {
		nodeByID[n.ID] = n
	}

	qualTable := func(d core.DialectId, ent ERNode) string {
		sch := strings.TrimSpace(ent.Schema)
		if sch == "" {
			sch = defaultSch
		}
		if sch != "" && d.Family() != core.FamilySQLite {
			return dialect.QuoteIdent(sch, d, core.QuoteAuto) + "." + dialect.QuoteIdent(ent.Table, d, core.QuoteAuto)
		}
		return dialect.QuoteIdent(ent.Table, d, core.QuoteAuto)
	}

	softDeletePredicate := func(d core.DialectId, ent ERNode, alias string) string {
		if !respectSoftDel {
			return ""
		}
		prefix := ""
		if alias != "" {
			prefix = alias + "."
		}
		for _, c := range ent.Columns {
			low := strings.ToLower(strings.TrimSpace(c.Name))
			switch low {
			case "is_del", "is_deleted", "del_flag", "deleted":
				if isNumericDataType(c.DataType) {
					return prefix + dialect.QuoteIdent(c.Name, d, core.QuoteAuto) + " = 0"
				}
				dtLow := strings.ToLower(c.DataType)
				if strings.Contains(dtLow, "bool") {
					return prefix + dialect.QuoteIdent(c.Name, d, core.QuoteAuto) + " = FALSE"
				}
				return prefix + dialect.QuoteIdent(c.Name, d, core.QuoteAuto) + " = '0'"
			case "deleted_at", "delete_time":
				return prefix + dialect.QuoteIdent(c.Name, d, core.QuoteAuto) + " IS NULL"
			}
		}
		return ""
	}

	sanitizeVal := func(col, raw string) string {
		if !req.MaskSensitive {
			return raw
		}
		if req.Sanitize != nil {
			return req.Sanitize(col, raw)
		}
		return defaultProfileSanitizer(col, raw)
	}

	probesUsed := 0
	err = s.sessions.WithConn(tCtx, openRes.SessionID, func(conn driver.Conn, meta session.SessionSummary) error {
		d := meta.Dialect
		// 超时驱动级真取消
		doneCh := make(chan struct{})
		defer close(doneCh)
		go func() {
			select {
			case <-doneCh:
				return
			case <-tCtx.Done():
				cCtx, cCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cCancel()
				_ = conn.Cancel(cCtx)
			}
		}()

		// 1. 弱关联边孤儿键探针
		if checkLogical || req.CheckPhysicalFKs {
			for _, e := range payload.Edges {
				if e.Data.Origin == "annotation" {
					continue
				}
				isFK := e.Data.Origin == "fk"
				if isFK && !req.CheckPhysicalFKs {
					continue
				}
				if !isFK && !checkLogical {
					continue
				}
				srcNode, okS := nodeByID[e.Source]
				tgtNode, okT := nodeByID[e.Target]
				if !okS || !okT {
					continue
				}
				pairs := EdgeColumnPairs(e.Data)
				if len(pairs) == 0 {
					continue
				}
				sc := strings.TrimSpace(pairs[0].SourceColumn)
				tc := strings.TrimSpace(pairs[0].TargetColumn)
				if sc == "" || tc == "" {
					continue
				}
				chk := EREdgeOrphanCheckResult{
					EdgeID:       e.ID,
					Origin:       e.Data.Origin,
					SourceTable:  displayTableName(srcNode.Entity),
					SourceColumn: sc,
					TargetTable:  displayTableName(tgtNode.Entity),
					TargetColumn: tc,
				}
				if srcNode.Entity.IsDraft || tgtNode.Entity.IsDraft {
					chk.Status = "skipped"
					chk.Reason = "包含未落库草稿表，已跳过真库探针"
					res.SkippedChecks++
					res.EdgeChecks = append(res.EdgeChecks, chk)
					continue
				}
				if IsExternalRefNode(srcNode.Entity) || IsExternalRefNode(tgtNode.Entity) {
					chk.Status = "skipped"
					chk.Reason = "跨库/跨连接外部引用表不支持单库 NOT EXISTS 联查，已跳过"
					res.SkippedChecks++
					res.EdgeChecks = append(res.EdgeChecks, chk)
					continue
				}
				if probesUsed >= erDataAuditMaxProbes {
					chk.Status = "skipped"
					chk.Reason = fmt.Sprintf("已达单次体检探针上限 (%d)", erDataAuditMaxProbes)
					res.SkippedChecks++
					res.EdgeChecks = append(res.EdgeChecks, chk)
					continue
				}
				probesUsed++

				srcQT := qualTable(d, srcNode.Entity)
				tgtQT := qualTable(d, tgtNode.Entity)
				srcColQ := dialect.QuoteIdent(sc, d, core.QuoteAuto)
				tgtColQ := dialect.QuoteIdent(tc, d, core.QuoteAuto)

				srcSoft := softDeletePredicate(d, srcNode.Entity, "s")
				tgtSoft := softDeletePredicate(d, tgtNode.Entity, "t")
				var conds []string
				conds = append(conds, fmt.Sprintf("s.%s IS NOT NULL", srcColQ))
				if len(req.IgnoreValues) > 0 {
					srcColDef, hasSrcCol := findERColumnDef(srcNode.Entity.Columns, sc)
					isNum := hasSrcCol && isNumericDataType(srcColDef.DataType)
					ignLits := make([]string, 0, len(req.IgnoreValues))
					for _, raw := range req.IgnoreValues {
						if isNum {
							v := strings.TrimSpace(raw)
							if v == "" {
								continue
							}
							if _, err := strconv.ParseInt(v, 10, 64); err == nil {
								ignLits = append(ignLits, v)
							} else if _, err := strconv.ParseFloat(v, 64); err == nil {
								ignLits = append(ignLits, v)
							}
						} else {
							ignLits = append(ignLits, "'"+strings.ReplaceAll(raw, "'", "''")+"'")
						}
					}
					if len(ignLits) > 0 {
						conds = append(conds, fmt.Sprintf("s.%s NOT IN (%s)", srcColQ, strings.Join(ignLits, ", ")))
					}
				}
				if srcSoft != "" {
					conds = append(conds, srcSoft)
					chk.SoftDeleteGuard = srcSoft
				}
				notExistsCond := fmt.Sprintf("t.%s = s.%s", tgtColQ, srcColQ)
				if tgtSoft != "" {
					notExistsCond += " AND " + tgtSoft
				}
				conds = append(conds, fmt.Sprintf("NOT EXISTS (SELECT 1 FROM %s t WHERE %s)", tgtQT, notExistsCond))

				baseSQL := fmt.Sprintf("SELECT DISTINCT s.%s FROM %s s WHERE %s", srcColQ, srcQT, strings.Join(conds, " AND "))
				sqlQ := applyDialectRowLimit(d, baseSQL, sampleLimit+1)

				cur, qErr := conn.Query(tCtx, sqlQ)
				if qErr != nil {
					chk.Status = "error"
					chk.Reason = qErr.Error()
					res.ErrorChecks++
					res.EdgeChecks = append(res.EdgeChecks, chk)
					continue
				}
				rows, _, nErr := cur.NextChunk(tCtx, sampleLimit+1)
				_ = cur.Close()
				if nErr != nil {
					chk.Status = "error"
					chk.Reason = nErr.Error()
					res.ErrorChecks++
					res.EdgeChecks = append(res.EdgeChecks, chk)
					continue
				}
				if len(rows) == 0 {
					chk.Status = "ok"
					res.PassedChecks++
				} else {
					chk.Status = "violated"
					if len(rows) > sampleLimit {
						chk.HasMore = true
						rows = rows[:sampleLimit]
					}
					chk.SampleCount = len(rows)
					for _, r := range rows {
						if len(r) > 0 {
							chk.SampleOrphans = append(chk.SampleOrphans, sanitizeVal(sc, r[0].DisplayString()))
						}
					}
					res.ViolatedChecks++
					res.HealthScore -= 8
				}
				res.EdgeChecks = append(res.EdgeChecks, chk)
			}
		}

		// 2. 枚举字典卡脏值探针
		if checkEnums {
			// 建立 annoID -> 附着表 ID 索引
			annoTargetTable := make(map[string]string)
			for _, e := range payload.Edges {
				if e.Data.Origin != "annotation" {
					continue
				}
				if _, ok := nodeByID[e.Target]; ok {
					annoTargetTable[e.Source] = e.Target
				} else if _, ok := nodeByID[e.Source]; ok {
					annoTargetTable[e.Target] = e.Source
				}
			}

			for _, a := range payload.Annotations {
				if a.Type != "enumCard" || len(a.Data.EnumItems) == 0 {
					continue
				}
				tgtNodeID := annoTargetTable[a.ID]
				colName := strings.TrimSpace(a.Data.TargetColumn)
				if tgtNodeID == "" || colName == "" {
					continue
				}
				node, okN := nodeByID[tgtNodeID]
				if !okN {
					continue
				}
				allowed := make([]string, 0, len(a.Data.EnumItems))
				for _, it := range a.Data.EnumItems {
					if c := strings.TrimSpace(it.Code); c != "" {
						allowed = append(allowed, c)
					}
				}
				if len(allowed) == 0 {
					continue
				}

				chk := EREnumDirtyCheckResult{
					AnnotationID: a.ID,
					Title:        a.Data.Title,
					Table:        displayTableName(node.Entity),
					Column:       colName,
					AllowedCodes: allowed,
				}
				if node.Entity.IsDraft || IsExternalRefNode(node.Entity) {
					chk.Status = "skipped"
					chk.Reason = "草稿表或外部引用表，已跳过真库探针"
					res.SkippedChecks++
					res.EnumChecks = append(res.EnumChecks, chk)
					continue
				}
				colDef, okCol := findERColumnDef(node.Entity.Columns, colName)
				if !okCol {
					chk.Status = "skipped"
					chk.Reason = fmt.Sprintf("表 %s 中未找到目标列 %s", node.Entity.Table, colName)
					res.SkippedChecks++
					res.EnumChecks = append(res.EnumChecks, chk)
					continue
				}
				if probesUsed >= erDataAuditMaxProbes {
					chk.Status = "skipped"
					chk.Reason = fmt.Sprintf("已达单次体检探针上限 (%d)", erDataAuditMaxProbes)
					res.SkippedChecks++
					res.EnumChecks = append(res.EnumChecks, chk)
					continue
				}
				probesUsed++

				// 根据列数据类型构造安全的 NOT IN 常量列表（整型仅保留合法整数，字符串统一单引号转义）
				isNum := isNumericDataType(colDef.DataType)
				literals := make([]string, 0, len(allowed))
				for _, code := range allowed {
					if isNum {
						if _, err := strconv.ParseInt(code, 10, 64); err == nil {
							literals = append(literals, code)
						} else if _, err := strconv.ParseFloat(code, 64); err == nil {
							literals = append(literals, code)
						}
					} else {
						literals = append(literals, "'"+strings.ReplaceAll(code, "'", "''")+"'")
					}
				}
				if len(literals) == 0 {
					chk.Status = "skipped"
					chk.Reason = "枚举码值与列数据类型不兼容，无法构造 NOT IN 探针"
					res.SkippedChecks++
					res.EnumChecks = append(res.EnumChecks, chk)
					continue
				}

				qt := qualTable(d, node.Entity)
				colQ := dialect.QuoteIdent(colDef.Name, d, core.QuoteAuto)
				var conds []string
				conds = append(conds, fmt.Sprintf("%s IS NOT NULL", colQ))
				if sd := softDeletePredicate(d, node.Entity, ""); sd != "" {
					conds = append(conds, sd)
					chk.SoftDeleteGuard = sd
				}
				conds = append(conds, fmt.Sprintf("%s NOT IN (%s)", colQ, strings.Join(literals, ", ")))

				baseSQL := fmt.Sprintf("SELECT %s, COUNT(*) AS cnt FROM %s WHERE %s GROUP BY %s ORDER BY cnt DESC", colQ, qt, strings.Join(conds, " AND "), colQ)
				sqlQ := applyDialectRowLimit(d, baseSQL, sampleLimit+1)

				cur, qErr := conn.Query(tCtx, sqlQ)
				if qErr != nil {
					chk.Status = "error"
					chk.Reason = qErr.Error()
					res.ErrorChecks++
					res.EnumChecks = append(res.EnumChecks, chk)
					continue
				}
				rows, _, nErr := cur.NextChunk(tCtx, sampleLimit+1)
				_ = cur.Close()
				if nErr != nil {
					chk.Status = "error"
					chk.Reason = nErr.Error()
					res.ErrorChecks++
					res.EnumChecks = append(res.EnumChecks, chk)
					continue
				}
				if len(rows) == 0 {
					chk.Status = "ok"
					res.PassedChecks++
				} else {
					chk.Status = "violated"
					if len(rows) > sampleLimit {
						chk.HasMore = true
						rows = rows[:sampleLimit]
					}
					for _, r := range rows {
						valStr := ""
						var cnt int64
						if len(r) > 0 {
							valStr = sanitizeVal(colDef.Name, r[0].DisplayString())
						}
						if len(r) > 1 {
							cnt, _ = strconv.ParseInt(strings.TrimSpace(r[1].DisplayString()), 10, 64)
						}
						chk.DirtyValues = append(chk.DirtyValues, EREnumDirtySample{Value: valStr, Count: cnt})
					}
					res.ViolatedChecks++
					res.HealthScore -= 6
				}
				res.EnumChecks = append(res.EnumChecks, chk)
			}
		}
		return nil
	})
	if err != nil {
		return AuditERDataResult{}, err
	}

	res.TotalChecks = len(res.EdgeChecks) + len(res.EnumChecks)
	if res.HealthScore < 0 {
		res.HealthScore = 0
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func findERColumnDef(cols []ERColumn, name string) (ERColumn, bool) {
	for _, c := range cols {
		if strings.EqualFold(strings.TrimSpace(c.Name), strings.TrimSpace(name)) {
			return c, true
		}
	}
	return ERColumn{}, false
}

func applyDialectRowLimit(d core.DialectId, baseSQL string, limit int) string {
	switch d.Family() {
	case core.FamilyTSQL:
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(baseSQL)), "SELECT DISTINCT ") {
			return "SELECT DISTINCT TOP " + strconv.Itoa(limit) + " " + strings.TrimSpace(baseSQL)[len("SELECT DISTINCT "):]
		}
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(baseSQL)), "SELECT ") {
			return "SELECT TOP " + strconv.Itoa(limit) + " " + strings.TrimSpace(baseSQL)[len("SELECT "):]
		}
		return baseSQL
	case core.FamilyOracleLike:
		return fmt.Sprintf("SELECT * FROM (%s) WHERE ROWNUM <= %d", baseSQL, limit)
	default:
		return fmt.Sprintf("%s LIMIT %d", baseSQL, limit)
	}
}
