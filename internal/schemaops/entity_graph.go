package schemaops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

const (
	entityGraphMaxTablesHard = 12
	entityGraphMaxSQLHard    = 15
	entityGraphTimeout       = 8 * time.Second
	entityGraphUnindexedMax  = int64(10_000)
)

// SampleEntityGraphRequest 沿物理外键 + 可选 ER 逻辑弱关联做 1~2 跳有界跨表脱敏采样入参
type SampleEntityGraphRequest struct {
	SessionID         string                               `json:"session_id,omitempty"`
	ConnID            string                               `json:"conn_id,omitempty"`
	Database          string                               `json:"database,omitempty"`
	Schema            string                               `json:"schema,omitempty"`
	DiagramID         string                               `json:"diagram_id,omitempty"`
	AnchorTable       string                               `json:"anchor_table"`
	AnchorKey         map[string]any                       `json:"anchor_key"`
	MaxHops           int                                  `json:"max_hops,omitempty"`        // 默认 1，硬上限 2
	Direction         string                               `json:"direction,omitempty"`       // both(默认) | outbound_only
	PerTableLimit     int                                  `json:"per_table_limit,omitempty"` // 默认 5，硬上限 20
	IncludeTables     []string                             `json:"include_tables,omitempty"`
	ExcludeTables     []string                             `json:"exclude_tables,omitempty"`
	OmitEmptyTables   *bool                                `json:"omit_empty_tables,omitempty"` // 默认 true：过滤 0 行空表且不占用 12 表配额（遍历审计仍保留在 traversed_edges）
	MaskSensitive     bool                                 `json:"mask_sensitive"`
	AllowExternalConn func(connID string) (bool, bool)     `json:"-"` // 跨库外键/逻辑边权限钩子 -> (allowed, maskSensitive)
	Sanitize          func(colName, raw string) string     `json:"-"`
}

// EntityGraphEdgeTrace 采样图谱中实际走过或被熔断跳过的关联边摘要
type EntityGraphEdgeTrace struct {
	FromTable   string   `json:"from_table"`
	ToTable     string   `json:"to_table"`
	FromColumns []string `json:"from_columns"`
	ToColumns   []string `json:"to_columns"`
	Direction   string   `json:"direction"` // outbound | inbound
	Source      string   `json:"source"`    // physical_fk | er_logical
	Hop         int      `json:"hop"`
	MatchedRows int      `json:"matched_rows,omitempty"`
	Skipped     bool     `json:"skipped,omitempty"`
	SkipReason  string   `json:"skip_reason,omitempty"`
}

// SampleEntityGraphResult 跨表顺藤摸瓜脱敏采样结果（内置可直接喂给 upsert_er_scenarios 的 sample_datasets）
type SampleEntityGraphResult struct {
	Dialect        core.DialectId                    `json:"dialect"`
	AnchorTable    string                            `json:"anchor_table"`
	AnchorKey      map[string]any                    `json:"anchor_key"`
	MaxHops        int                               `json:"max_hops"`
	Direction      string                            `json:"direction"`
	Masked         bool                              `json:"masked"`
	TablesSampled  int                               `json:"tables_sampled"`
	TotalRows      int                               `json:"total_rows"`
	SQLCount       int                               `json:"sql_count"`
	Truncated      bool                              `json:"truncated,omitempty"`
	TraversedEdges []EntityGraphEdgeTrace            `json:"traversed_edges" nullable:"false"`
	SkippedEdges   []EntityGraphEdgeTrace            `json:"skipped_edges" nullable:"false"`
	SampleDatasets []storage.ERScenarioSampleDataset `json:"sample_datasets" nullable:"false"`
	Warnings       []string                          `json:"warnings,omitempty"`
}

type graphRelEdge struct {
	fromSchema string
	fromTable  string
	fromCols   []string
	toSchema   string
	toTable    string
	toCols     []string
	direction  string // outbound (FK->Parent) | inbound (Parent->Child)
	source     string // physical_fk | er_logical
}

// SampleEntityGraph 在严格有界预算、无索引反向大表自动熔断与确定性脱敏保护下，沿物理外键与 ER 逻辑边做 1~2 跳跨表采样。
func (s *Service) SampleEntityGraph(
	ctx context.Context,
	req SampleEntityGraphRequest,
	access storage.ERDiagramAccessContext,
) (SampleEntityGraphResult, error) {
	if s.sessions == nil || s.catalog == nil {
		return SampleEntityGraphResult{}, core.NewError(core.CodeInternal, "数据库会话或元数据服务未初始化", nil)
	}
	anchorTbl := strings.TrimSpace(req.AnchorTable)
	anchorSch := strings.TrimSpace(req.Schema)
	if dot := strings.IndexByte(anchorTbl, '.'); dot > 0 && anchorSch == "" {
		anchorSch = strings.TrimSpace(anchorTbl[:dot])
		anchorTbl = strings.TrimSpace(anchorTbl[dot+1:])
	}
	if anchorTbl == "" {
		return SampleEntityGraphResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 anchor_table", nil)
	}
	if len(req.AnchorKey) == 0 {
		return SampleEntityGraphResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 anchor_key（请传入锚点行主键/业务键键值对，如 {\"id\": 1001}）", nil)
	}

	maxHops := req.MaxHops
	if maxHops <= 0 {
		maxHops = 1
	}
	if maxHops > 2 {
		maxHops = 2
	}
	direction := strings.ToLower(strings.TrimSpace(req.Direction))
	if direction != "outbound_only" {
		direction = "both"
	}
	perTableLimit := req.PerTableLimit
	if perTableLimit <= 0 {
		perTableLimit = 5
	}
	if perTableLimit > 20 {
		perTableLimit = 20
	}

	tCtx, cancel := context.WithTimeout(ctx, entityGraphTimeout)
	defer cancel()

	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		if strings.TrimSpace(req.ConnID) == "" {
			return SampleEntityGraphResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id 或 conn_id", nil)
		}
		openRes, err := s.sessions.Open(tCtx, session.OpenOptions{
			ConnID:   strings.TrimSpace(req.ConnID),
			Database: strings.TrimSpace(req.Database),
			Mode:     session.ModeEphemeral,
		})
		if err != nil {
			return SampleEntityGraphResult{}, err
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)
		sessID = openRes.SessionID
	}

	// 加载可选 ER 图，提取逻辑弱关联边与字段安全语义徽标
	erTagsByTableCol := make(map[string][]string) // lower(table)::lower(col) -> tags
	var erLogicalEdges []graphRelEdge
	var warnings []string

	if did := strings.TrimSpace(req.DiagramID); did != "" && s.store != nil {
		rec, dErr := s.store.GetERDiagramForAccess(tCtx, did, access)
		if dErr != nil {
			warnings = append(warnings, "加载参考 ER 图失败（已降级为仅按物理外键采样）: "+dErr.Error())
		} else if payload, pErr := ParseSavedERPayload(rec.PayloadJSON); pErr == nil {
			nodeByID := make(map[string]SavedERNode, len(payload.Nodes))
			for _, n := range payload.Nodes {
				nodeByID[n.ID] = n
				tLow := strings.ToLower(strings.TrimSpace(n.Entity.Table))
				for _, c := range n.Entity.Columns {
					if len(c.SemanticTags) > 0 {
						erTagsByTableCol[tLow+"::"+strings.ToLower(strings.TrimSpace(c.Name))] = c.SemanticTags
					}
				}
			}
			for _, e := range payload.Edges {
				if e.Data.Origin == "annotation" {
					continue
				}
				srcNode, okS := nodeByID[e.Source]
				tgtNode, okT := nodeByID[e.Target]
				if !okS || !okT {
					continue
				}
				// 跳过跨库外部表（需要跨连接授权单独评估；若目标属于不同连接且未放行则跳过防越权）
				srcIsExt := strings.TrimSpace(srcNode.Entity.SourceConnID) != "" || strings.HasPrefix(srcNode.ID, "ext:")
				tgtIsExt := strings.TrimSpace(tgtNode.Entity.SourceConnID) != "" || strings.HasPrefix(tgtNode.ID, "ext:")
				if srcIsExt || tgtIsExt {
					extConn := srcNode.Entity.SourceConnID
					if tgtIsExt {
						extConn = tgtNode.Entity.SourceConnID
					}
					if extConn != "" && req.AllowExternalConn != nil {
						if allowed, _ := req.AllowExternalConn(extConn); !allowed {
							continue
						}
					}
					// 当前同会话单连接图采样默认不穿透异构外部连接
					continue
				}
				pairs := EdgeColumnPairs(e.Data)
				if len(pairs) == 0 {
					continue
				}
				var sc, tc []string
				for _, p := range pairs {
					if strings.TrimSpace(p.SourceColumn) != "" && strings.TrimSpace(p.TargetColumn) != "" {
						sc = append(sc, strings.TrimSpace(p.SourceColumn))
						tc = append(tc, strings.TrimSpace(p.TargetColumn))
					}
				}
				if len(sc) == 0 {
					continue
				}
				erLogicalEdges = append(erLogicalEdges, graphRelEdge{
					fromSchema: srcNode.Entity.Schema,
					fromTable:  srcNode.Entity.Table,
					fromCols:   sc,
					toSchema:   tgtNode.Entity.Schema,
					toTable:    tgtNode.Entity.Table,
					toCols:     tc,
					direction:  "outbound",
					source:     "er_logical",
				})
			}
		}
	}

	// 表结构缓存与同模式表清单（用于快速枚举物理外键拓扑）
	tableCache := make(map[string]*catalog.TableSchema)
	var dial core.DialectId
	getTable := func(sch, tbl string) (*catalog.TableSchema, error) {
		k := strings.ToLower(strings.TrimSpace(sch)) + "." + strings.ToLower(strings.TrimSpace(tbl))
		if ts, ok := tableCache[k]; ok {
			return ts, nil
		}
		ts, err := s.catalog.IntrospectTable(tCtx, sessID, sch, tbl)
		if err != nil {
			return nil, err
		}
		tableCache[k] = ts
		tableCache["."+strings.ToLower(strings.TrimSpace(ts.Name))] = ts
		return ts, nil
	}

	anchorTS, err := getTable(anchorSch, anchorTbl)
	if err != nil || anchorTS == nil {
		if err != nil {
			return SampleEntityGraphResult{}, err
		}
		return SampleEntityGraphResult{}, core.NewError(core.CodeNotFound, "未找到锚点表: "+anchorTbl, nil)
	}
	if anchorSch == "" {
		anchorSch = anchorTS.Schema
	}

	// 获取方言
	_ = s.sessions.WithConn(tCtx, sessID, func(_ driver.Conn, meta session.SessionSummary) error {
		dial = meta.Dialect
		return nil
	})
	if dial == "" {
		dial = core.DialectPostgres
	}

	// 构建入向物理外键索引并缓存近似行数（供无索引反向大表自动熔断使用；最多扫描前 80 张表防止巨库超时）
	inboundCatalogEdges := make(map[string][]graphRelEdge) // lower(refTable) -> []edge
	estRowsByTable := make(map[string]*int64)
	if summaries, lErr := s.catalog.ListTables(tCtx, sessID, anchorSch); lErr == nil {
		for _, st := range summaries {
			if st.EstimatedRows != nil {
				v := *st.EstimatedRows
				estRowsByTable[strings.ToLower(strings.TrimSpace(st.Name))] = &v
			}
		}
		if direction == "both" {
			limitScan := min(len(summaries), 80)
			for i := 0; i < limitScan; i++ {
				if tCtx.Err() != nil {
					break
				}
				st := summaries[i]
				if st.Kind != catalog.KindTable {
					continue
				}
				ts, tErr := getTable(st.Schema, st.Name)
				if tErr != nil || ts == nil {
					continue
				}
				for _, fk := range ts.ForeignKeys {
					if len(fk.Columns) == 0 || len(fk.RefColumns) == 0 || strings.TrimSpace(fk.RefTable) == "" {
						continue
					}
					refLow := strings.ToLower(strings.TrimSpace(fk.RefTable))
					inboundCatalogEdges[refLow] = append(inboundCatalogEdges[refLow], graphRelEdge{
						fromSchema: fk.RefSchema,
						fromTable:  fk.RefTable,
						fromCols:   fk.RefColumns,
						toSchema:   ts.Schema,
						toTable:    ts.Name,
						toCols:     fk.Columns,
						direction:  "inbound",
						source:     "physical_fk",
					})
				}
			}
		}
	}

	includeSet := toLowerSet(req.IncludeTables)
	excludeSet := toLowerSet(req.ExcludeTables)
	isTablePermitted := func(tbl string) bool {
		low := strings.ToLower(strings.TrimSpace(tbl))
		if low == strings.ToLower(strings.TrimSpace(anchorTS.Name)) {
			return true
		}
		if excludeSet[low] {
			return false
		}
		if len(includeSet) > 0 && !includeSet[low] {
			return false
		}
		return true
	}

	// 查询与结果容器
	type sampledTableBucket struct {
		ts            *catalog.TableSchema
		rawRows       []map[string]any // 保留原始关联键值供下一跳 BFS 使用
		maskedRows    []map[string]any // 脱敏后的输出行
		seenRowSig    map[string]bool
		highlightCols map[string]bool
		hop           int
	}
	buckets := make(map[string]*sampledTableBucket) // lower(table) -> bucket
	bucketOrder := make([]string, 0, entityGraphMaxTablesHard)
	sqlCount := 0
	truncated := false

	omitEmpty := true
	if req.OmitEmptyTables != nil {
		omitEmpty = *req.OmitEmptyTables
	}

	sanitizeCell := func(tblName, colName, colType string, val any) any {
		if val == nil {
			return nil
		}
		rawStr := fmt.Sprint(val)
		tags := erTagsByTableCol[strings.ToLower(tblName)+"::"+strings.ToLower(colName)]
		for _, tag := range tags {
			switch strings.ToLower(tag) {
			case "encrypted", "blind_index":
				return "[REDACTED]"
			case "masked":
				return deterministicMaskValue(colName, rawStr)
			}
		}
		if !req.MaskSensitive && req.Sanitize == nil {
			if len(rawStr) > 200 {
				return rawStr[:200] + "...(截断)"
			}
			return val
		}
		if core.IsRedactedCredentialCell(colName, colType, rawStr) {
			return "[REDACTED]"
		}
		if req.Sanitize != nil {
			masked := req.Sanitize(colName, rawStr)
			if masked != rawStr {
				return masked
			}
		}
		det := deterministicMaskValue(colName, rawStr)
		if det != rawStr {
			return det
		}
		return val
	}

	recordRows := func(ts *catalog.TableSchema, rows []map[string]any, hop int, hlCols []string) int {
		// omit_empty_tables=true 时，0 行表不创建空 bucket、不占用 12 表硬配额（遍历记录仍在 traversed_edges 完整保留）
		if omitEmpty && len(rows) == 0 {
			return 0
		}
		tKey := strings.ToLower(strings.TrimSpace(ts.Name))
		bk, exists := buckets[tKey]
		if !exists {
			if len(buckets) >= entityGraphMaxTablesHard {
				truncated = true
				return 0
			}
			bk = &sampledTableBucket{
				ts:            ts,
				seenRowSig:    make(map[string]bool),
				highlightCols: make(map[string]bool),
				hop:           hop,
			}
			for _, pk := range ts.PrimaryKey {
				bk.highlightCols[pk] = true
			}
			buckets[tKey] = bk
			bucketOrder = append(bucketOrder, tKey)
		}
		for _, c := range hlCols {
			if strings.TrimSpace(c) != "" {
				bk.highlightCols[c] = true
			}
		}

		colTypeByName := make(map[string]string, len(ts.Columns))
		for _, c := range ts.Columns {
			colTypeByName[strings.ToLower(c.Name)] = c.DataType
		}

		added := 0
		for _, r := range rows {
			if len(bk.rawRows) >= perTableLimit {
				break
			}
			sig := buildRowSignature(ts, r)
			if bk.seenRowSig[sig] {
				continue
			}
			bk.seenRowSig[sig] = true
			bk.rawRows = append(bk.rawRows, r)

			outRow := make(map[string]any, len(r))
			for k, v := range r {
				outRow[k] = sanitizeCell(ts.Name, k, colTypeByName[strings.ToLower(k)], v)
			}
			bk.maskedRows = append(bk.maskedRows, outRow)
			added++
		}
		return added
	}

	// 第 0 跳：查询锚点表
	anchorSQL, err := buildEntityGraphTupleQuery(dial, anchorTS, req.AnchorKey, nil, perTableLimit)
	if err != nil {
		return SampleEntityGraphResult{}, err
	}
	anchorRows, qErr := s.execBoundedGraphQuery(tCtx, sessID, anchorSQL)
	sqlCount++
	if qErr != nil {
		return SampleEntityGraphResult{}, qErr
	}
	anchorKeyCols := make([]string, 0, len(req.AnchorKey))
	for k := range req.AnchorKey {
		anchorKeyCols = append(anchorKeyCols, k)
	}
	if len(anchorRows) == 0 {
		if suspectCol, suspectVal := detectSuspectTruncatedSnowflakeKey(req.AnchorKey); suspectCol != "" {
			warnings = append(warnings, fmt.Sprintf(
				"锚点表 %s 查询返回 0 行：检测到 anchor_key.%s 传入了超出 IEEE-754 安全整数上限 (2^53-1) 的大数字 (%s)，极可能已在客户端 JSON 解析时发生精度截断丢尾数；请改用字符串传参（如 {%q: \"%s\"}）",
				anchorTS.Name, suspectCol, suspectVal, suspectCol, suspectVal,
			))
		} else {
			warnings = append(warnings, fmt.Sprintf("锚点表 %s 按给定 anchor_key 未命中任何记录（0 行）", anchorTS.Name))
		}
	}
	recordRows(anchorTS, anchorRows, 0, anchorKeyCols)

	traversedEdges := make([]EntityGraphEdgeTrace, 0)
	skippedEdges := make([]EntityGraphEdgeTrace, 0)
	seenEdgeKey := make(map[string]bool)

	// 分层 BFS：1..maxHops
	frontier := []string{strings.ToLower(strings.TrimSpace(anchorTS.Name))}
	for hop := 1; hop <= maxHops && len(frontier) > 0; hop++ {
		if tCtx.Err() != nil {
			truncated = true
			warnings = append(warnings, "跨表采样达到 8 秒保护超时，已返回已采集的部分关联图谱")
			break
		}
		nextFrontierSet := make(map[string]bool)
		var nextFrontier []string

		for _, curKey := range frontier {
			bk := buckets[curKey]
			if bk == nil || len(bk.rawRows) == 0 {
				continue
			}
			curTS := bk.ts
			var candEdges []graphRelEdge

			// 1. 出向物理外键（当前表 -> 父表）
			for _, fk := range curTS.ForeignKeys {
				if len(fk.Columns) == 0 || len(fk.RefColumns) == 0 || strings.TrimSpace(fk.RefTable) == "" {
					continue
				}
				candEdges = append(candEdges, graphRelEdge{
					fromSchema: curTS.Schema,
					fromTable:  curTS.Name,
					fromCols:   fk.Columns,
					toSchema:   fk.RefSchema,
					toTable:    fk.RefTable,
					toCols:     fk.RefColumns,
					direction:  "outbound",
					source:     "physical_fk",
				})
			}
			// 2. 出向 & 入向 ER 逻辑弱关联边
			for _, le := range erLogicalEdges {
				if strings.EqualFold(le.fromTable, curTS.Name) {
					candEdges = append(candEdges, le)
				}
				if direction == "both" && strings.EqualFold(le.toTable, curTS.Name) {
					candEdges = append(candEdges, graphRelEdge{
						fromSchema: le.toSchema,
						fromTable:  le.toTable,
						fromCols:   le.toCols,
						toSchema:   le.fromSchema,
						toTable:    le.fromTable,
						toCols:     le.fromCols,
						direction:  "inbound",
						source:     "er_logical",
					})
				}
			}
			// 3. 入向物理外键（子表 -> 当前表）
			if direction == "both" {
				candEdges = append(candEdges, inboundCatalogEdges[strings.ToLower(strings.TrimSpace(curTS.Name))]...)
			}

			for _, edge := range candEdges {
				if sqlCount >= entityGraphMaxSQLHard || len(buckets) >= entityGraphMaxTablesHard {
					truncated = true
					break
				}
				if !isTablePermitted(edge.toTable) {
					continue
				}
				eKey := strings.ToLower(fmt.Sprintf("%s(%s)->%s(%s)", edge.fromTable, strings.Join(edge.fromCols, ","), edge.toTable, strings.Join(edge.toCols, ",")))
				if seenEdgeKey[eKey] {
					continue
				}
				seenEdgeKey[eKey] = true

				// 从当前节点已采样行中提取非空键值元组
				tuples := extractDistinctTuples(bk.rawRows, edge.fromCols, perTableLimit)
				if len(tuples) == 0 {
					continue
				}

				targetSch := edge.toSchema
				if targetSch == "" {
					targetSch = anchorSch
				}
				targetTS, tErr := getTable(targetSch, edge.toTable)
				if tErr != nil || targetTS == nil {
					skippedEdges = append(skippedEdges, EntityGraphEdgeTrace{
						FromTable: edge.fromTable, ToTable: edge.toTable,
						FromColumns: edge.fromCols, ToColumns: edge.toCols,
						Direction: edge.direction, Source: edge.source, Hop: hop,
						Skipped: true, SkipReason: "无法自省目标表结构",
					})
					continue
				}

				// 安全防爆护栏：入向 1:N 反查子表必须检查目标列是否命中 B-Tree 索引最左前缀；无索引大表/未知行数表立即熔断！
				if edge.direction == "inbound" && !hasLeadingIndexForColumns(targetTS, edge.toCols) {
					est := estRowsByTable[strings.ToLower(strings.TrimSpace(targetTS.Name))]
					if est == nil || *est > entityGraphUnindexedMax {
						skippedEdges = append(skippedEdges, EntityGraphEdgeTrace{
							FromTable: edge.fromTable, ToTable: edge.toTable,
							FromColumns: edge.fromCols, ToColumns: edge.toCols,
							Direction: edge.direction, Source: edge.source, Hop: hop,
							Skipped: true,
							SkipReason: fmt.Sprintf("无索引反向大表自动熔断：目标表 %s 关联列 (%s) 不在任何索引最左前缀且估算行数超 %d（或未知），为防全表扫描已跳过",
								targetTS.Name, strings.Join(edge.toCols, ","), entityGraphUnindexedMax),
						})
						continue
					}
				}

				qSQL, bErr := buildEntityGraphTupleQuery(dial, targetTS, nil, &tupleFilter{cols: edge.toCols, tuples: tuples}, perTableLimit)
				if bErr != nil {
					continue
				}
				rows, rErr := s.execBoundedGraphQuery(tCtx, sessID, qSQL)
				sqlCount++
				if rErr != nil {
					skippedEdges = append(skippedEdges, EntityGraphEdgeTrace{
						FromTable: edge.fromTable, ToTable: edge.toTable,
						FromColumns: edge.fromCols, ToColumns: edge.toCols,
						Direction: edge.direction, Source: edge.source, Hop: hop,
						Skipped: true, SkipReason: "查询失败: " + rErr.Error(),
					})
					continue
				}

				added := recordRows(targetTS, rows, hop, edge.toCols)
				// 同时把当前表参与关联的列标进 highlightCols
				for _, fc := range edge.fromCols {
					bk.highlightCols[fc] = true
				}
				traversedEdges = append(traversedEdges, EntityGraphEdgeTrace{
					FromTable: edge.fromTable, ToTable: edge.toTable,
					FromColumns: edge.fromCols, ToColumns: edge.toCols,
					Direction: edge.direction, Source: edge.source, Hop: hop,
					MatchedRows: len(rows),
				})

				targetKey := strings.ToLower(strings.TrimSpace(targetTS.Name))
				if added > 0 && !nextFrontierSet[targetKey] {
					nextFrontierSet[targetKey] = true
					nextFrontier = append(nextFrontier, targetKey)
				}
			}
		}
		frontier = nextFrontier
	}

	// 组装直接兼容 ERScenarioSampleDataset 的数据集清单
	datasets := make([]storage.ERScenarioSampleDataset, 0, len(bucketOrder))
	totalRows := 0
	for _, k := range bucketOrder {
		bk := buckets[k]
		if bk == nil {
			continue
		}
		hl := make([]string, 0, len(bk.highlightCols))
		for c := range bk.highlightCols {
			hl = append(hl, c)
		}
		sort.Strings(hl)
		caption := fmt.Sprintf("第 %d 跳关联实库脱敏采样（%d 行）", bk.hop, len(bk.maskedRows))
		if bk.hop == 0 {
			caption = fmt.Sprintf("锚点表实库脱敏采样（%d 行）", len(bk.maskedRows))
		}
		rowsOut := bk.maskedRows
		if rowsOut == nil {
			rowsOut = []map[string]any{}
		}
		totalRows += len(rowsOut)
		datasets = append(datasets, storage.ERScenarioSampleDataset{
			Table:            bk.ts.Name,
			Caption:          caption,
			HighlightColumns: hl,
			Rows:             rowsOut,
		})
	}

	return SampleEntityGraphResult{
		Dialect:        dial,
		AnchorTable:    anchorTS.Name,
		AnchorKey:      req.AnchorKey,
		MaxHops:        maxHops,
		Direction:      direction,
		Masked:         req.MaskSensitive || len(erTagsByTableCol) > 0,
		TablesSampled:  len(datasets),
		TotalRows:      totalRows,
		SQLCount:       sqlCount,
		Truncated:      truncated,
		TraversedEdges: traversedEdges,
		SkippedEdges:   skippedEdges,
		SampleDatasets: datasets,
		Warnings:       warnings,
	}, nil
}

type tupleFilter struct {
	cols   []string
	tuples [][]any
}

func (s *Service) execBoundedGraphQuery(ctx context.Context, sessID, sqlText string) ([]map[string]any, error) {
	var rowsOut []map[string]any
	err := s.sessions.WithConn(ctx, sessID, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, qErr := conn.Query(ctx, sqlText)
		if qErr != nil {
			return qErr
		}
		defer func() { _ = cur.Close() }()
		cols := cur.Columns()
		chunk, _, nErr := cur.NextChunk(ctx, 50)
		if nErr != nil {
			return nErr
		}
		for _, raw := range chunk {
			m := make(map[string]any, len(cols))
			for i, c := range cols {
				if i < len(raw) {
					m[c.Name] = coreValueToGraphAny(raw[i])
				}
			}
			rowsOut = append(rowsOut, m)
		}
		return nil
	})
	return rowsOut, err
}

func coreValueToGraphAny(v core.Value) any {
	switch v.Kind {
	case core.KindNull:
		return nil
	case core.KindBytes:
		return fmt.Sprintf("<BLOB %dB>", len(v.Bytes))
	case core.KindBool:
		if strings.EqualFold(strings.TrimSpace(v.DisplayString()), "true") || strings.TrimSpace(v.DisplayString()) == "1" {
			return true
		}
		return false
	case core.KindInt64:
		raw := strings.TrimSpace(v.DisplayString())
		if i64, err := strconv.ParseInt(raw, 10, 64); err == nil {
			// 超出 IEEE-754 安全整数范围 (2^53-1) 的 64 位雪花 ID 强制编码为精确字符串，防 JS/浏览器/LLM 丢尾数
			return core.SafeInt64ForJSON(i64)
		}
		return raw
	case core.KindUint64:
		raw := strings.TrimSpace(v.DisplayString())
		if u64, err := strconv.ParseUint(raw, 10, 64); err == nil {
			return core.SafeUint64ForJSON(u64)
		}
		return raw
	case core.KindFloat64:
		if f64, err := strconv.ParseFloat(strings.TrimSpace(v.DisplayString()), 64); err == nil {
			return f64
		}
		return v.DisplayString()
	default:
		return v.DisplayString()
	}
}

func buildEntityGraphTupleQuery(d core.DialectId, ts *catalog.TableSchema, singleKey map[string]any, tf *tupleFilter, limit int) (string, error) {
	// 挑选非大对象/二进制列，防拉取几十 MB BLOB 爆内存
	var selectCols []string
	colTypeMap := make(map[string]string, len(ts.Columns))
	for _, c := range ts.Columns {
		colTypeMap[strings.ToLower(c.Name)] = c.DataType
		if isBinaryOrLobDataType(c.DataType) {
			continue
		}
		selectCols = append(selectCols, dialect.QuoteIdent(c.Name, d, core.QuoteAuto))
	}
	if len(selectCols) == 0 {
		selectCols = []string{"*"}
	}
	tblRef := dialect.QuoteQualified(ts.Schema, ts.Name, "", d, core.QuoteAuto)
	if d.Family() == core.FamilySQLite {
		tblRef = dialect.QuoteIdent(ts.Name, d, core.QuoteAuto)
	}

	var whereExpr string
	if len(singleKey) > 0 {
		keys := make([]string, 0, len(singleKey))
		for k := range singleKey {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var conds []string
		for _, k := range keys {
			actualName, ok := findCatalogColumnName(ts.Columns, k)
			if !ok {
				return "", core.NewError(core.CodeBadRequest, fmt.Sprintf("锚点表 %s 中不存在列 %q", ts.Name, k), nil)
			}
			lit := formatGraphSQLLiteral(singleKey[k], colTypeMap[strings.ToLower(actualName)])
			if lit == "NULL" {
				conds = append(conds, fmt.Sprintf("%s IS NULL", dialect.QuoteIdent(actualName, d, core.QuoteAuto)))
			} else {
				conds = append(conds, fmt.Sprintf("%s = %s", dialect.QuoteIdent(actualName, d, core.QuoteAuto), lit))
			}
		}
		whereExpr = strings.Join(conds, " AND ")
	} else if tf != nil && len(tf.cols) > 0 && len(tf.tuples) > 0 {
		resolvedCols := make([]string, len(tf.cols))
		for i, c := range tf.cols {
			actualName, ok := findCatalogColumnName(ts.Columns, c)
			if !ok {
				return "", core.NewError(core.CodeBadRequest, fmt.Sprintf("目标表 %s 不存在关联列 %q", ts.Name, c), nil)
			}
			resolvedCols[i] = actualName
		}
		if len(resolvedCols) == 1 {
			col := resolvedCols[0]
			dt := colTypeMap[strings.ToLower(col)]
			var vals []string
			for _, tup := range tf.tuples {
				if len(tup) > 0 && tup[0] != nil {
					vals = append(vals, formatGraphSQLLiteral(tup[0], dt))
				}
			}
			if len(vals) == 0 {
				return "", fmt.Errorf("无有效非空键值")
			}
			whereExpr = fmt.Sprintf("%s IN (%s)", dialect.QuoteIdent(col, d, core.QuoteAuto), strings.Join(vals, ", "))
		} else {
			// 跨 47 方言通用的复合键 OR 组合条件（100% 兼容 SQL Server / Oracle / SQLite / PG / MySQL / 金仓 / 达梦）
			var orParts []string
			for _, tup := range tf.tuples {
				var andParts []string
				for i, col := range resolvedCols {
					if i >= len(tup) {
						continue
					}
					lit := formatGraphSQLLiteral(tup[i], colTypeMap[strings.ToLower(col)])
					if lit == "NULL" {
						andParts = append(andParts, fmt.Sprintf("%s IS NULL", dialect.QuoteIdent(col, d, core.QuoteAuto)))
					} else {
						andParts = append(andParts, fmt.Sprintf("%s = %s", dialect.QuoteIdent(col, d, core.QuoteAuto), lit))
					}
				}
				if len(andParts) == len(resolvedCols) {
					orParts = append(orParts, "("+strings.Join(andParts, " AND ")+")")
				}
			}
			if len(orParts) == 0 {
				return "", fmt.Errorf("无有效复合键值")
			}
			whereExpr = strings.Join(orParts, " OR ")
		}
	} else {
		return "", fmt.Errorf("缺少有效过滤条件")
	}

	sel := strings.Join(selectCols, ", ")
	switch d.Family() {
	case core.FamilyTSQL:
		return fmt.Sprintf("SELECT TOP %d %s FROM %s WHERE %s", limit, sel, tblRef, whereExpr), nil
	case core.FamilyOracleLike:
		return fmt.Sprintf("SELECT %s FROM %s WHERE (%s) AND ROWNUM <= %d", sel, tblRef, whereExpr, limit), nil
	default:
		return fmt.Sprintf("SELECT %s FROM %s WHERE %s LIMIT %d", sel, tblRef, whereExpr, limit), nil
	}
}

func formatGraphSQLLiteral(v any, dataType string) string {
	if v == nil {
		return "NULL"
	}
	switch x := v.(type) {
	case bool:
		if x {
			return "TRUE"
		}
		return "FALSE"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case json.Number:
		s := strings.TrimSpace(x.String())
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			return s
		}
		if _, err := strconv.ParseUint(s, 10, 64); err == nil {
			return s
		}
		if _, err := strconv.ParseFloat(s, 64); err == nil {
			return s
		}
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		s := strings.TrimSpace(fmt.Sprint(v))
		if isNumericDataType(dataType) {
			if _, err := strconv.ParseInt(s, 10, 64); err == nil {
				return s
			}
			if _, err := strconv.ParseUint(s, 10, 64); err == nil {
				return s
			}
			if _, err := strconv.ParseFloat(s, 64); err == nil {
				return s
			}
		}
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
}

func detectSuspectTruncatedSnowflakeKey(anchorKey map[string]any) (string, string) {
	keys := make([]string, 0, len(anchorKey))
	for k := range anchorKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch x := anchorKey[k].(type) {
		case float64:
			if math.Abs(x) > float64(core.MaxJSSafeInt64) {
				return k, strconv.FormatFloat(x, 'f', 0, 64)
			}
		case json.Number:
			s := strings.TrimSpace(x.String())
			if i64, err := strconv.ParseInt(s, 10, 64); err == nil && (i64 > core.MaxJSSafeInt64 || i64 < core.MinJSSafeInt64) {
				return k, s
			}
		case int64:
			if x > core.MaxJSSafeInt64 || x < core.MinJSSafeInt64 {
				return k, strconv.FormatInt(x, 10)
			}
		}
	}
	return "", ""
}

func findCatalogColumnName(cols []catalog.ColumnDef, want string) (string, bool) {
	w := strings.TrimSpace(want)
	for _, c := range cols {
		if strings.EqualFold(c.Name, w) {
			return c.Name, true
		}
	}
	return "", false
}

// hasLeadingIndexForColumns 判断关联列集合是否命中表主键或任一索引的最左前缀（防止无索引大表反向全表扫描）
func hasLeadingIndexForColumns(ts *catalog.TableSchema, cols []string) bool {
	if ts == nil || len(cols) == 0 {
		return false
	}
	matchesPrefix := func(idxCols []string) bool {
		if len(idxCols) == 0 {
			return false
		}
		// 只要关联第一列在索引最左前缀（或全部关联列构成索引前缀），即可走索引范围扫描
		firstWant := strings.ToLower(strings.TrimSpace(cols[0]))
		firstIdx := strings.ToLower(strings.TrimSpace(strings.Fields(idxCols[0])[0]))
		firstIdx = strings.Trim(firstIdx, `"`+"`[]")
		if firstIdx == firstWant {
			return true
		}
		// 若 cols 顺序不同但全部落在索引前缀内（支持复合键乱序匹配）
		if len(cols) <= len(idxCols) {
			wantSet := toLowerSet(cols)
			allHit := true
			for i := 0; i < len(cols); i++ {
				ic := strings.ToLower(strings.TrimSpace(strings.Fields(idxCols[i])[0]))
				ic = strings.Trim(ic, `"`+"`[]")
				if !wantSet[ic] {
					allHit = false
					break
				}
			}
			if allHit {
				return true
			}
		}
		return false
	}
	if matchesPrefix(ts.PrimaryKey) {
		return true
	}
	for _, ix := range ts.Indexes {
		if matchesPrefix(ix.Columns) {
			return true
		}
	}
	return false
}

func extractDistinctTuples(rows []map[string]any, cols []string, limit int) [][]any {
	seen := make(map[string]bool)
	var out [][]any
	for _, r := range rows {
		tup := make([]any, 0, len(cols))
		allNil := true
		var sigParts []string
		for _, c := range cols {
			var v any
			for rk, rv := range r {
				if strings.EqualFold(rk, c) {
					v = rv
					break
				}
			}
			if v != nil {
				allNil = false
			}
			tup = append(tup, v)
			sigParts = append(sigParts, fmt.Sprint(v))
		}
		if allNil {
			continue
		}
		sig := strings.Join(sigParts, "\x1f")
		if seen[sig] {
			continue
		}
		seen[sig] = true
		out = append(out, tup)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func buildRowSignature(ts *catalog.TableSchema, row map[string]any) string {
	if len(ts.PrimaryKey) > 0 {
		parts := make([]string, 0, len(ts.PrimaryKey))
		allFound := true
		for _, pk := range ts.PrimaryKey {
			found := false
			for rk, rv := range row {
				if strings.EqualFold(rk, pk) {
					parts = append(parts, fmt.Sprint(rv))
					found = true
					break
				}
			}
			if !found {
				allFound = false
				break
			}
		}
		if allFound {
			return "pk:" + strings.Join(parts, "\x1f")
		}
	}
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(fmt.Sprint(row[k]))
		b.WriteByte('\x1f')
	}
	return b.String()
}

// deterministicMaskValue 对敏感字段执行确定性掩码，既杜绝原文泄露又保证多表同一敏感值在 ER 故事板中仍可跨表同值联动高亮
func deterministicMaskValue(colName, raw string) string {
	base := defaultProfileSanitizer(colName, raw)
	if base != raw {
		return base
	}
	low := strings.ToLower(strings.TrimSpace(colName))
	for _, kw := range []string{"phone", "mobile", "tel", "id_card", "idcard", "cert_no", "identity", "bank_card", "email", "address", "real_name"} {
		if strings.Contains(low, kw) {
			sum := sha256.Sum256([]byte(low + ":" + raw))
			tag := hex.EncodeToString(sum[:])[:6]
			if len(raw) >= 7 {
				return raw[:2] + "****" + raw[len(raw)-2:] + "#" + tag
			}
			return "[MASKED#" + tag + "]"
		}
	}
	return raw
}

func toLowerSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		if t := strings.ToLower(strings.TrimSpace(it)); t != "" {
			m[t] = true
		}
	}
	return m
}
