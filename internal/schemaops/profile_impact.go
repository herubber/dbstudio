package schemaops

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ProfileTableRequest 表数据画像与自动脱敏采样入参
type ProfileTableRequest struct {
	SessionID      string                           `json:"session_id,omitempty"`
	ConnID         string                           `json:"conn_id,omitempty"`
	Database       string                           `json:"database,omitempty"`
	Schema         string                           `json:"schema,omitempty"`
	Table          string                           `json:"table"`
	SampleLimit    int                              `json:"sample_limit,omitempty"` // 单遍统计采样上限（默认 1000，上限 2000）
	SampleRowCount int                              `json:"sample_rows,omitempty"`  // 返回脱敏样例行数（默认 5，范围 0..15）
	Sanitize       func(colName, raw string) string `json:"-"`                      // 单元格脱敏钩子（留空自动启用内置保底脱敏）
}

// ColumnValueFreq 低基数枚举/状态列的样本频次分布项
type ColumnValueFreq struct {
	Value string  `json:"value"`
	Count int     `json:"count"`
	Ratio float64 `json:"ratio"`
}

// ColumnProfile 单列数据画像摘要
type ColumnProfile struct {
	Name             string            `json:"name"`
	DataType         string            `json:"data_type"`
	Nullable         bool              `json:"nullable"`
	IsPrimaryKey     bool              `json:"is_primary_key,omitempty"`
	Comment          string            `json:"comment,omitempty"`
	NullCount        int               `json:"null_count"`
	NullRate         float64           `json:"null_rate"`
	CatalogNullFrac  *float64          `json:"catalog_null_frac,omitempty"`
	DistinctInSample int               `json:"distinct_in_sample"`
	IsLowCardinality bool              `json:"is_low_cardinality,omitempty"`
	TopValues        []ColumnValueFreq `json:"top_values,omitempty"`
	MinValue         string            `json:"min_value,omitempty"`
	MaxValue         string            `json:"max_value,omitempty"`
	MinMaxScope      string            `json:"min_max_scope,omitempty"` // exact | index_probe | sample
	SkippedReason    string            `json:"skipped_reason,omitempty"`
}

// TableProfileResult 单表数据画像与脱敏采样完整结果
type TableProfileResult struct {
	Dialect         core.DialectId   `json:"dialect"`
	Schema          string           `json:"schema,omitempty"`
	Table           string           `json:"table"`
	Comment         string           `json:"comment,omitempty"`
	EstimatedRows   *int64           `json:"estimated_rows,omitempty"`
	ExactRows       *int64           `json:"exact_rows,omitempty"`
	SampledRows     int              `json:"sampled_rows"`
	SampleTruncated bool             `json:"sample_truncated"`
	Masked          bool             `json:"masked"`
	Columns         []ColumnProfile  `json:"columns" nullable:"false"`
	SampleRows      []map[string]any `json:"sample_rows" nullable:"false"`
	Warnings        []string         `json:"warnings,omitempty"`
}

var (
	fallbackPhoneRe  = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	fallbackIDCardRe = regexp.MustCompile(`\b\d{6}(19|20)\d{2}(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`)
	fallbackEmailRe  = regexp.MustCompile(`([a-zA-Z0-9._%+\-]{1,3})[a-zA-Z0-9._%+\-]*(@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,})`)
)

func defaultProfileSanitizer(colName, raw string) string {
	trimmed := raw
	if len(trimmed) > 200 {
		trimmed = trimmed[:200] + "...(截断)"
	}
	if core.IsRedactedCredentialCell(colName, "", trimmed) {
		return "[REDACTED]"
	}
	s := fallbackIDCardRe.ReplaceAllStringFunc(trimmed, func(m string) string {
		if len(m) >= 10 {
			return m[:6] + "********" + m[len(m)-4:]
		}
		return "****"
	})
	s = fallbackPhoneRe.ReplaceAllStringFunc(s, func(m string) string {
		return m[:3] + "****" + m[len(m)-4:]
	})
	s = fallbackEmailRe.ReplaceAllString(s, "${1}***${2}")
	return s
}

func isBinaryOrLobDataType(dt string) bool {
	low := strings.ToLower(strings.TrimSpace(dt))
	for _, kw := range []string{"blob", "bytea", "binary", "varbinary", "image", "bfile", "raw(", "long raw", "geometry", "geography", "raster"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isRangeComparableDataType(dt string) bool {
	low := strings.ToLower(strings.TrimSpace(dt))
	for _, kw := range []string{
		"int", "serial", "numeric", "decimal", "number", "float", "double", "real", "money",
		"date", "time", "timestamp", "year", "datetime",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isNumericDataType(dt string) bool {
	low := strings.ToLower(strings.TrimSpace(dt))
	for _, kw := range []string{"int", "serial", "numeric", "decimal", "number", "float", "double", "real", "money"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// ProfileTable 在有界样本与零全表扫描熔断保护下生成表数据画像与自动脱敏样本行
func (s *Service) ProfileTable(ctx context.Context, req ProfileTableRequest) (TableProfileResult, error) {
	if s.sessions == nil || s.catalog == nil {
		return TableProfileResult{}, core.NewError(core.CodeInternal, "数据库会话或元数据服务未初始化", nil)
	}
	tblRaw := strings.TrimSpace(req.Table)
	schRaw := strings.TrimSpace(req.Schema)
	if dot := strings.IndexByte(tblRaw, '.'); dot > 0 && schRaw == "" {
		schRaw = strings.TrimSpace(tblRaw[:dot])
		tblRaw = strings.TrimSpace(tblRaw[dot+1:])
	}
	if tblRaw == "" {
		return TableProfileResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 table", nil)
	}

	sampleLimit := req.SampleLimit
	if sampleLimit <= 0 {
		sampleLimit = 1000
	}
	if sampleLimit > 2000 {
		sampleLimit = 2000
	}
	sampleRowCount := req.SampleRowCount
	if sampleRowCount < 0 {
		sampleRowCount = 0
	} else if sampleRowCount == 0 && req.SampleRowCount == 0 {
		sampleRowCount = 5
	}
	if sampleRowCount > 15 {
		sampleRowCount = 15
	}
	sanitizeFn := req.Sanitize
	if sanitizeFn == nil {
		sanitizeFn = defaultProfileSanitizer
	}

	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		if strings.TrimSpace(req.ConnID) == "" {
			return TableProfileResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id 或 conn_id", nil)
		}
		openRes, err := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   strings.TrimSpace(req.ConnID),
			Database: strings.TrimSpace(req.Database),
			Mode:     session.ModeEphemeral,
		})
		if err != nil {
			return TableProfileResult{}, err
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)
		sessID = openRes.SessionID
	}

	ts, err := s.catalog.IntrospectTable(ctx, sessID, schRaw, tblRaw)
	if err != nil || ts == nil {
		if err != nil {
			return TableProfileResult{}, err
		}
		return TableProfileResult{}, core.NewError(core.CodeNotFound, "未找到表: "+tblRaw, nil)
	}

	var estRows *int64
	if summaries, lErr := s.catalog.ListTables(ctx, sessID, ts.Schema); lErr == nil {
		for _, sm := range summaries {
			if strings.EqualFold(sm.Name, ts.Name) {
				estRows = sm.EstimatedRows
				if ts.Comment == "" && sm.Comment != "" {
					ts.Comment = sm.Comment
				}
				break
			}
		}
	}

	out := TableProfileResult{
		Schema:        ts.Schema,
		Table:         ts.Name,
		Comment:       ts.Comment,
		EstimatedRows: estRows,
		Masked:        true,
		Columns:       make([]ColumnProfile, len(ts.Columns)),
		SampleRows:    []map[string]any{},
	}

	const maxProfiledCols = 60
	queryColIndices := make([]int, 0, min(len(ts.Columns), maxProfiledCols))
	for i, c := range ts.Columns {
		cp := ColumnProfile{
			Name:         c.Name,
			DataType:     c.DataType,
			Nullable:     c.Nullable,
			IsPrimaryKey: c.IsPrimaryKey,
			Comment:      c.Comment,
		}
		if isBinaryOrLobDataType(c.DataType) {
			cp.SkippedReason = "binary_or_lob"
		} else if len(queryColIndices) >= maxProfiledCols {
			cp.SkippedReason = "exceeded_60_column_cap"
		} else {
			queryColIndices = append(queryColIndices, i)
		}
		out.Columns[i] = cp
	}

	if len(queryColIndices) == 0 {
		return out, nil
	}

	type colAcc struct {
		nullCount    int
		freq         map[string]int
		capped       bool
		hasMinMax    bool
		hasIntMinMax bool
		isNum        bool
		minInt       int64
		maxInt       int64
		minNum       float64
		maxNum       float64
		minRaw       string
		maxRaw       string
	}
	accs := make([]colAcc, len(queryColIndices))
	for qi, colIdx := range queryColIndices {
		accs[qi] = colAcc{
			freq:  make(map[string]int),
			isNum: isNumericDataType(ts.Columns[colIdx].DataType),
		}
	}

	// 识别有最左 B-Tree 索引的范围列（用于大表 O(log N) 极值补齐）
	leftmostIndexed := make(map[string]bool)
	if len(ts.PrimaryKey) > 0 {
		leftmostIndexed[strings.ToLower(ts.PrimaryKey[0])] = true
	}
	for _, ix := range ts.Indexes {
		itLow := strings.ToLower(ix.IndexType)
		if strings.Contains(itLow, "hash") || strings.Contains(itLow, "gin") || strings.Contains(itLow, "gist") || strings.Contains(itLow, "fulltext") {
			continue
		}
		if len(ix.Columns) > 0 && strings.TrimSpace(ix.Where) == "" {
			leftmostIndexed[strings.ToLower(ix.Columns[0])] = true
		}
	}

	qErr := s.sessions.WithConn(ctx, sessID, func(conn driver.Conn, meta session.SessionSummary) error {
		out.Dialect = meta.Dialect

		// PG / KingbaseES 系可选零 I/O 读取 pg_stats 目录 null_frac 参考
		if meta.Dialect.Family() == core.FamilyPGLike {
			effSch := ts.Schema
			if effSch == "" {
				effSch = "public"
			}
			stCtx, stCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			stSQL := fmt.Sprintf("SELECT attname, null_frac FROM pg_stats WHERE schemaname = '%s' AND tablename = '%s'",
				strings.ReplaceAll(effSch, "'", "''"), strings.ReplaceAll(ts.Name, "'", "''"))
			if stCur, sErr := conn.Query(stCtx, stSQL); sErr == nil {
				if rows, _, rErr := stCur.NextChunk(stCtx, 200); rErr == nil {
					fracMap := make(map[string]float64, len(rows))
					for _, r := range rows {
						if len(r) >= 2 && r[0].Kind != core.KindNull && r[1].Kind != core.KindNull {
							if f, fErr := strconv.ParseFloat(strings.TrimSpace(r[1].DisplayString()), 64); fErr == nil {
								fracMap[strings.ToLower(strings.TrimSpace(r[0].DisplayString()))] = math.Round(f*10000) / 10000
							}
						}
					}
					for i := range out.Columns {
						if fv, ok := fracMap[strings.ToLower(out.Columns[i].Name)]; ok {
							fvCopy := fv
							out.Columns[i].CatalogNullFrac = &fvCopy
						}
					}
				}
				_ = stCur.Close()
			}
			stCancel()
		}

		qCols := make([]string, len(queryColIndices))
		for qi, colIdx := range queryColIndices {
			qCols[qi] = dialect.QuoteIdent(ts.Columns[colIdx].Name, meta.Dialect, core.QuoteAlways)
		}
		qTbl := dialect.QuoteIdent(ts.Name, meta.Dialect, core.QuoteAlways)
		if ts.Schema != "" {
			qTbl = dialect.QuoteIdent(ts.Schema, meta.Dialect, core.QuoteAlways) + "." + qTbl
		}
		sampleSQL := buildBoundedSelectSQL(meta.Dialect, strings.Join(qCols, ", "), qTbl, sampleLimit+1)

		pCtx, pCancel := context.WithTimeout(ctx, 5*time.Second)
		defer pCancel()

		cur, err := conn.Query(pCtx, sampleSQL)
		if err != nil {
			return err
		}
		rows, _, nErr := cur.NextChunk(pCtx, sampleLimit+1)
		_ = cur.Close()
		if nErr != nil {
			return nErr
		}

		if len(rows) > sampleLimit {
			out.SampleTruncated = true
			rows = rows[:sampleLimit]
		}
		out.SampledRows = len(rows)
		if !out.SampleTruncated {
			exact := int64(len(rows))
			out.ExactRows = &exact
		}

		for ri, row := range rows {
			var sampleMap map[string]any
			if ri < sampleRowCount {
				sampleMap = make(map[string]any, len(queryColIndices))
			}
			for qi, colIdx := range queryColIndices {
				colDef := ts.Columns[colIdx]
				acc := &accs[qi]
				if qi >= len(row) || row[qi].Kind == core.KindNull {
					acc.nullCount++
					if sampleMap != nil {
						sampleMap[colDef.Name] = nil
					}
					continue
				}
				rawVal := row[qi].DisplayString()
				if sampleMap != nil {
					if core.IsRedactedCredentialCell(colDef.Name, colDef.DataType, rawVal) {
						sampleMap[colDef.Name] = "[REDACTED]"
					} else {
						sampleMap[colDef.Name] = sanitizeFn(colDef.Name, rawVal)
					}
				}
				// 去重频次桶最多跟踪 256 个不同值，防止长文本列撑大内存
				if len(rawVal) <= 128 {
					if _, exists := acc.freq[rawVal]; exists {
						acc.freq[rawVal]++
					} else if len(acc.freq) < 256 {
						acc.freq[rawVal] = 1
					} else {
						acc.capped = true
					}
				} else {
					acc.capped = true
				}

				if isRangeComparableDataType(colDef.DataType) && rawVal != "" {
					if acc.isNum {
						// 优先走精确 int64 极值比较，防止 <1000 行雪花 ID 表同毫秒记录被 float64 比较截断失准
						if iv, iErr := strconv.ParseInt(strings.TrimSpace(rawVal), 10, 64); iErr == nil && (!acc.hasMinMax || acc.hasIntMinMax) {
							if !acc.hasMinMax || iv < acc.minInt {
								acc.minInt = iv
								acc.minNum = float64(iv)
								acc.minRaw = rawVal
							}
							if !acc.hasMinMax || iv > acc.maxInt {
								acc.maxInt = iv
								acc.maxNum = float64(iv)
								acc.maxRaw = rawVal
							}
							acc.hasMinMax = true
							acc.hasIntMinMax = true
						} else if nv, pErr := strconv.ParseFloat(strings.TrimSpace(rawVal), 64); pErr == nil {
							acc.hasIntMinMax = false
							if !acc.hasMinMax || nv < acc.minNum {
								acc.minNum = nv
								acc.minRaw = rawVal
							}
							if !acc.hasMinMax || nv > acc.maxNum {
								acc.maxNum = nv
								acc.maxRaw = rawVal
							}
							acc.hasMinMax = true
						}
					} else {
						if !acc.hasMinMax || rawVal < acc.minRaw {
							acc.minRaw = rawVal
						}
						if !acc.hasMinMax || rawVal > acc.maxRaw {
							acc.maxRaw = rawVal
						}
						acc.hasMinMax = true
					}
				}
			}
			if sampleMap != nil {
				out.SampleRows = append(out.SampleRows, sampleMap)
			}
		}

		// 大表截断时，对最多前 3 个具备最左 B-Tree 索引的范围列做 O(log N) 极值快探
		indexProbed := make(map[int][2]string)
		if out.SampleTruncated {
			probedCnt := 0
			for qi, colIdx := range queryColIndices {
				if probedCnt >= 3 {
					break
				}
				colDef := ts.Columns[colIdx]
				if !leftmostIndexed[strings.ToLower(colDef.Name)] || !isRangeComparableDataType(colDef.DataType) {
					continue
				}
				probedCnt++
				qCol := dialect.QuoteIdent(colDef.Name, meta.Dialect, core.QuoteAlways)
				mmCtx, mmCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
				mmCur, mmErr := conn.Query(mmCtx, fmt.Sprintf("SELECT MIN(%s), MAX(%s) FROM %s", qCol, qCol, qTbl))
				if mmErr == nil {
					if mmRows, _, rErr := mmCur.NextChunk(mmCtx, 1); rErr == nil && len(mmRows) == 1 && len(mmRows[0]) >= 2 {
						if mmRows[0][0].Kind != core.KindNull && mmRows[0][1].Kind != core.KindNull {
							indexProbed[qi] = [2]string{mmRows[0][0].DisplayString(), mmRows[0][1].DisplayString()}
						}
					}
					_ = mmCur.Close()
				}
				mmCancel()
			}
		}

		for qi, colIdx := range queryColIndices {
			cp := &out.Columns[colIdx]
			acc := accs[qi]
			cp.NullCount = acc.nullCount
			if out.SampledRows > 0 {
				cp.NullRate = math.Round((float64(acc.nullCount)/float64(out.SampledRows))*10000) / 10000
			}
			cp.DistinctInSample = len(acc.freq)
			nonNull := out.SampledRows - acc.nullCount

			if !acc.capped && nonNull > 0 && len(acc.freq) >= 1 && len(acc.freq) <= 20 && !cp.IsPrimaryKey {
				// 若脱敏结果为 [REDACTED]（如密钥列），绝不暴露枚举分布
				isRedacted := false
				freqs := make([]ColumnValueFreq, 0, len(acc.freq))
				for k, cnt := range acc.freq {
					maskedVal := sanitizeFn(cp.Name, k)
					if maskedVal == "[REDACTED]" {
						isRedacted = true
						break
					}
					freqs = append(freqs, ColumnValueFreq{
						Value: maskedVal,
						Count: cnt,
						Ratio: math.Round((float64(cnt)/float64(nonNull))*10000) / 10000,
					})
				}
				if !isRedacted {
					sort.Slice(freqs, func(i, j int) bool {
						if freqs[i].Count != freqs[j].Count {
							return freqs[i].Count > freqs[j].Count
						}
						return freqs[i].Value < freqs[j].Value
					})
					if len(freqs) > 10 {
						freqs = freqs[:10]
					}
					cp.IsLowCardinality = true
					cp.TopValues = freqs
				}
			}

			if mm, ok := indexProbed[qi]; ok {
				minM := sanitizeFn(cp.Name, mm[0])
				maxM := sanitizeFn(cp.Name, mm[1])
				if minM != "[REDACTED]" {
					cp.MinValue = minM
					cp.MaxValue = maxM
					cp.MinMaxScope = "index_probe"
				}
			} else if acc.hasMinMax {
				minM := sanitizeFn(cp.Name, acc.minRaw)
				maxM := sanitizeFn(cp.Name, acc.maxRaw)
				if minM != "[REDACTED]" {
					cp.MinValue = minM
					cp.MaxValue = maxM
					if out.SampleTruncated {
						cp.MinMaxScope = "sample"
					} else {
						cp.MinMaxScope = "exact"
					}
				}
			}
		}
		return nil
	})
	if qErr != nil {
		return TableProfileResult{}, qErr
	}

	return out, nil
}

func buildBoundedSelectSQL(d core.DialectId, selectCols, qualifiedTable string, limit int) string {
	switch {
	case d.Family() == core.FamilyTSQL:
		return fmt.Sprintf("SELECT TOP (%d) %s FROM %s", limit, selectCols, qualifiedTable)
	case d == core.DialectOracle || d == core.DialectOceanBaseOracle:
		return fmt.Sprintf("SELECT %s FROM %s WHERE ROWNUM <= %d", selectCols, qualifiedTable, limit)
	default:
		return fmt.Sprintf("SELECT %s FROM %s LIMIT %d", selectCols, qualifiedTable, limit)
	}
}

// --- 全栈列/表变更影响面反查 (analyze_column_impact) ---

// ColumnImpactRequest 列或整表变更（重命名/改类型/删除）影响面分析请求
type ColumnImpactRequest struct {
	SessionID string `json:"session_id,omitempty"`
	ConnID    string `json:"conn_id,omitempty"`
	Database  string `json:"database,omitempty"`
	Schema    string `json:"schema,omitempty"`
	Table     string `json:"table"`
	Column    string `json:"column,omitempty"` // 可选：留空时分析整张表被引用影响面
}

// DependentDBObject 依赖目标表/列的数据库视图、函数、存储过程或触发器
type DependentDBObject struct {
	Kind       string `json:"kind"` // view | materialized_view | trigger | function | procedure | package
	Schema     string `json:"schema,omitempty"`
	Name       string `json:"name"`
	Confidence string `json:"confidence"` // exact_catalog | lexical_source
	Snippet    string `json:"snippet,omitempty"`
}

// DependentERArtifact 引用了目标表/列的本地 ER 图弱关联、枚举卡或业务场景用例文档
type DependentERArtifact struct {
	DiagramID    string `json:"diagram_id"`
	DiagramName  string `json:"diagram_name"`
	ArtifactKind string `json:"artifact_kind"` // logical_relation | planned_fk | enum_card | scenario
	ArtifactID   string `json:"artifact_id,omitempty"`
	Title        string `json:"title"`
	Detail       string `json:"detail,omitempty"`
}

// ColumnImpactResult 三层（L1 物理约束 + L2 视图/例程/触发器 + L3 ER 图与场景用例）全栈影响面报告
type ColumnImpactResult struct {
	Dialect          core.DialectId           `json:"dialect"`
	Schema           string                   `json:"schema,omitempty"`
	Table            string                   `json:"table"`
	Column           string                   `json:"column,omitempty"`
	ColumnExists     bool                     `json:"column_exists"`
	IsPrimaryKey     bool                     `json:"is_primary_key,omitempty"`
	RiskLevel        string                   `json:"risk_level"` // low | medium | high
	Summary          string                   `json:"summary"`
	Indexes          []catalog.IndexDef       `json:"indexes" nullable:"false"`
	Checks           []catalog.CheckDef       `json:"checks" nullable:"false"`
	GeneratedColumns []string                 `json:"generated_columns" nullable:"false"`
	OutgoingFKs      []catalog.ForeignKeyDef  `json:"outgoing_fks" nullable:"false"`
	IncomingFKs      []catalog.ForeignKeyEdge `json:"incoming_fks" nullable:"false"`
	DBDependents     []DependentDBObject      `json:"db_dependents" nullable:"false"`
	ERArtifacts      []DependentERArtifact    `json:"er_artifacts" nullable:"false"`
	Warnings         []string                 `json:"warnings,omitempty"`
}

// AnalyzeColumnImpact 反查目标表/列的三层全栈依赖（物理外键/部分索引/CHECK/生成列 + 视图/触发器/例程 + ER 画布与业务场景用例）
func (s *Service) AnalyzeColumnImpact(
	ctx context.Context,
	req ColumnImpactRequest,
	access storage.ERDiagramAccessContext,
) (ColumnImpactResult, error) {
	if s.sessions == nil || s.catalog == nil {
		return ColumnImpactResult{}, core.NewError(core.CodeInternal, "数据库会话或元数据服务未初始化", nil)
	}
	tblRaw := strings.TrimSpace(req.Table)
	schRaw := strings.TrimSpace(req.Schema)
	if dot := strings.IndexByte(tblRaw, '.'); dot > 0 && schRaw == "" {
		schRaw = strings.TrimSpace(tblRaw[:dot])
		tblRaw = strings.TrimSpace(tblRaw[dot+1:])
	}
	if tblRaw == "" {
		return ColumnImpactResult{}, core.NewError(core.CodeBadRequest, "缺少必需参数 table", nil)
	}
	colRaw := strings.TrimSpace(req.Column)

	sessID := strings.TrimSpace(req.SessionID)
	connID := strings.TrimSpace(req.ConnID)
	dbName := strings.TrimSpace(req.Database)
	if sessID == "" {
		if connID == "" {
			return ColumnImpactResult{}, core.NewError(core.CodeBadRequest, "缺少 session_id 或 conn_id", nil)
		}
		openRes, err := s.sessions.Open(ctx, session.OpenOptions{
			ConnID:   connID,
			Database: dbName,
			Mode:     session.ModeEphemeral,
		})
		if err != nil {
			return ColumnImpactResult{}, err
		}
		defer s.sessions.Close(context.Background(), openRes.SessionID)
		sessID = openRes.SessionID
		if dbName == "" {
			dbName = openRes.Database
		}
	}

	ts, err := s.catalog.IntrospectTable(ctx, sessID, schRaw, tblRaw)
	if err != nil || ts == nil {
		if err != nil {
			return ColumnImpactResult{}, err
		}
		return ColumnImpactResult{}, core.NewError(core.CodeNotFound, "未找到表: "+tblRaw, nil)
	}

	res := ColumnImpactResult{
		Schema:           ts.Schema,
		Table:            ts.Name,
		Column:           colRaw,
		Indexes:          []catalog.IndexDef{},
		Checks:           []catalog.CheckDef{},
		GeneratedColumns: []string{},
		OutgoingFKs:      []catalog.ForeignKeyDef{},
		IncomingFKs:      []catalog.ForeignKeyEdge{},
		DBDependents:     []DependentDBObject{},
		ERArtifacts:      []DependentERArtifact{},
	}

	if colRaw == "" {
		res.ColumnExists = true
	} else {
		for _, c := range ts.Columns {
			if strings.EqualFold(c.Name, colRaw) {
				res.Column = c.Name
				res.ColumnExists = true
				res.IsPrimaryKey = c.IsPrimaryKey
				break
			}
		}
	}

	// L1a: 本表索引（含部分索引 WHERE 谓词引用）、CHECK 约束、生成列、出向外键
	for _, ix := range ts.Indexes {
		if colRaw == "" {
			res.Indexes = append(res.Indexes, ix)
			continue
		}
		hit := false
		for _, ic := range ix.Columns {
			if strings.EqualFold(ic, colRaw) {
				hit = true
				break
			}
		}
		if !hit && ix.Where != "" && containsSQLIdentifier(ix.Where, colRaw) {
			hit = true
		}
		if hit {
			res.Indexes = append(res.Indexes, ix)
		}
	}

	for _, ck := range ts.Checks {
		if colRaw == "" || containsSQLIdentifier(ck.Expression, colRaw) {
			res.Checks = append(res.Checks, ck)
		}
	}

	for _, c := range ts.Columns {
		if c.GeneratedExpr == "" {
			continue
		}
		if colRaw == "" || (!strings.EqualFold(c.Name, colRaw) && containsSQLIdentifier(c.GeneratedExpr, colRaw)) {
			res.GeneratedColumns = append(res.GeneratedColumns, fmt.Sprintf("%s AS (%s)", c.Name, c.GeneratedExpr))
		}
	}

	for _, fk := range ts.ForeignKeys {
		if colRaw == "" || sliceContainsFold(fk.Columns, colRaw) {
			res.OutgoingFKs = append(res.OutgoingFKs, fk)
		}
	}

	// L1b: 入向被引用物理外键（其他子表指向本表/本列）
	if fkEdges, fkErr := s.catalog.ListForeignKeyEdges(ctx, sessID, ts.Schema); fkErr == nil {
		for _, edge := range fkEdges {
			toTbl := edge.ToTable
			if dot := strings.LastIndexByte(toTbl, '.'); dot >= 0 {
				toTbl = toTbl[dot+1:]
			}
			if !strings.EqualFold(toTbl, ts.Name) {
				continue
			}
			if colRaw == "" || strings.EqualFold(edge.ToCol, colRaw) {
				res.IncomingFKs = append(res.IncomingFKs, edge)
			}
		}
	}

	// L2: 数据库视图、物化视图、触发器、函数与存储过程依赖
	_ = s.sessions.WithConn(ctx, sessID, func(conn driver.Conn, meta session.SessionSummary) error {
		res.Dialect = meta.Dialect
		depCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()

		deps, warns := collectDBObjectDependents(depCtx, conn, meta.Dialect, ts.Schema, ts.Name, res.Column)
		res.DBDependents = deps
		res.Warnings = append(res.Warnings, warns...)
		return nil
	})

	// L3: 本地已保存 ER 画布（弱关联、规划外键、枚举字典卡）与一等业务场景用例（scenarios）引用扫描
	if s.store != nil {
		res.ERArtifacts = s.collectERArtifactImpacts(ctx, connID, dbName, ts.Schema, ts.Name, res.Column, access)
	}

	// 计算综合变更风险等级与一句话中文摘要
	switch {
	case res.IsPrimaryKey || len(res.IncomingFKs) > 0 || len(res.DBDependents) > 0:
		res.RiskLevel = "high"
	case len(res.Indexes) > 0 || len(res.Checks) > 0 || len(res.GeneratedColumns) > 0 || len(res.OutgoingFKs) > 0 || len(res.ERArtifacts) > 0:
		res.RiskLevel = "medium"
	default:
		res.RiskLevel = "low"
	}

	targetDesc := ts.Name
	if res.Column != "" {
		targetDesc = ts.Name + "." + res.Column
	}
	res.Summary = fmt.Sprintf(
		"目标 %s 变更风险 [%s]：入向子表外键 %d 处、本表索引 %d 处、CHECK/生成列 %d 处、视图/触发器/例程 %d 处、ER 画布与场景用例 %d 处",
		targetDesc,
		strings.ToUpper(res.RiskLevel),
		len(res.IncomingFKs),
		len(res.Indexes),
		len(res.Checks)+len(res.GeneratedColumns),
		len(res.DBDependents),
		len(res.ERArtifacts),
	)
	return res, nil
}

func collectDBObjectDependents(
	ctx context.Context,
	conn driver.Conn,
	dial core.DialectId,
	schema, table, column string,
) ([]DependentDBObject, []string) {
	var out []DependentDBObject
	var warns []string
	seen := make(map[string]bool)
	addDep := func(d DependentDBObject) {
		key := strings.ToLower(d.Kind + ":" + d.Schema + "." + d.Name)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, d)
	}

	switch {
	case dial.Family() == core.FamilyPGLike:
		effSch := schema
		if effSch == "" {
			effSch = "public"
		}
		escSch := strings.ReplaceAll(effSch, "'", "''")
		escTbl := strings.ReplaceAll(table, "'", "''")

		// 1) pg_depend + pg_rewrite 精确目录级视图与物化视图依赖（支持列级 objsubid = attnum）
		colFilter := ""
		if column != "" {
			escCol := strings.ReplaceAll(column, "'", "''")
			colFilter = fmt.Sprintf(" AND (a.attname IS NULL OR LOWER(a.attname) = LOWER('%s'))", escCol)
		}
		viewSQL := fmt.Sprintf(`
			SELECT DISTINCT
				vn.nspname AS view_schema,
				vc.relname AS view_name,
				vc.relkind::text AS relkind
			FROM pg_depend d
			JOIN pg_rewrite rw ON d.objid = rw.oid
			JOIN pg_class vc ON rw.ev_class = vc.oid
			JOIN pg_namespace vn ON vc.relnamespace = vn.oid
			JOIN pg_class tc ON d.refobjid = tc.oid
			JOIN pg_namespace tn ON tc.relnamespace = tn.oid
			LEFT JOIN pg_attribute a ON a.attrelid = tc.oid AND a.attnum = d.refobjsubid
			WHERE tn.nspname = '%s'
			  AND LOWER(tc.relname) = LOWER('%s')
			  AND vc.oid <> tc.oid
			  AND vc.relkind IN ('v', 'm')%s
			ORDER BY 1, 2
			LIMIT 100
		`, escSch, escTbl, colFilter)
		if cur, err := conn.Query(ctx, viewSQL); err == nil {
			if rows, _, rErr := cur.NextChunk(ctx, 100); rErr == nil {
				for _, r := range rows {
					if len(r) < 3 {
						continue
					}
					kind := "view"
					if strings.TrimSpace(r[2].DisplayString()) == "m" {
						kind = "materialized_view"
					}
					addDep(DependentDBObject{
						Kind:       kind,
						Schema:     r[0].DisplayString(),
						Name:       r[1].DisplayString(),
						Confidence: "exact_catalog",
					})
				}
			}
			_ = cur.Close()
		}

		// 2) 本表触发器与引用本表的函数/存储过程
		trigSQL := fmt.Sprintf(`
			SELECT tg.tgname, pg_get_triggerdef(tg.oid), p.prosrc
			FROM pg_trigger tg
			JOIN pg_class tc ON tg.tgrelid = tc.oid
			JOIN pg_namespace tn ON tc.relnamespace = tn.oid
			LEFT JOIN pg_proc p ON tg.tgfoid = p.oid
			WHERE NOT tg.tgisinternal
			  AND tn.nspname = '%s'
			  AND LOWER(tc.relname) = LOWER('%s')
			LIMIT 50
		`, escSch, escTbl)
		if cur, err := conn.Query(ctx, trigSQL); err == nil {
			if rows, _, rErr := cur.NextChunk(ctx, 50); rErr == nil {
				for _, r := range rows {
					if len(r) < 3 {
						continue
					}
					tgName := r[0].DisplayString()
					tgDef := r[1].DisplayString()
					proSrc := r[2].DisplayString()
					if column == "" || containsSQLIdentifier(tgDef, column) || containsSQLIdentifier(proSrc, column) {
						conf := "exact_catalog"
						if column != "" && !containsSQLIdentifier(tgDef, column) {
							conf = "lexical_source"
						}
						addDep(DependentDBObject{
							Kind:       "trigger",
							Schema:     effSch,
							Name:       tgName,
							Confidence: conf,
							Snippet:    extractIdentifierSnippet(tgDef+"\n"+proSrc, defaultIfEmpty(column, table)),
						})
					}
				}
			}
			_ = cur.Close()
		}

		procSQL := fmt.Sprintf(`
			SELECT n.nspname, p.proname, p.prokind::text, p.prosrc
			FROM pg_proc p
			JOIN pg_namespace n ON p.pronamespace = n.oid
			WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			  AND p.prosrc ILIKE '%%%s%%'
			LIMIT 80
		`, escTbl)
		if cur, err := conn.Query(ctx, procSQL); err == nil {
			if rows, _, rErr := cur.NextChunk(ctx, 80); rErr == nil {
				for _, r := range rows {
					if len(r) < 4 {
						continue
					}
					src := r[3].DisplayString()
					if !containsSQLIdentifier(src, table) {
						continue
					}
					if column != "" && !containsSQLIdentifier(src, column) {
						continue
					}
					kind := "function"
					if strings.TrimSpace(r[2].DisplayString()) == "p" {
						kind = "procedure"
					}
					addDep(DependentDBObject{
						Kind:       kind,
						Schema:     r[0].DisplayString(),
						Name:       r[1].DisplayString(),
						Confidence: "lexical_source",
						Snippet:    extractIdentifierSnippet(src, defaultIfEmpty(column, table)),
					})
				}
			}
			_ = cur.Close()
		}
		return out, warns

	case dial == core.DialectSQLServer:
		effSch := defaultIfEmpty(schema, "dbo")
		escSch := strings.ReplaceAll(effSch, "'", "''")
		escTbl := strings.ReplaceAll(table, "'", "''")
		depSQL := fmt.Sprintf(`
			SELECT DISTINCT
				SCHEMA_NAME(o.schema_id) AS obj_schema,
				o.name AS obj_name,
				o.type_desc,
				ISNULL(m.definition, '')
			FROM sys.sql_expression_dependencies d
			JOIN sys.objects o ON d.referencing_id = o.object_id
			LEFT JOIN sys.sql_modules m ON o.object_id = m.object_id
			WHERE LOWER(d.referenced_entity_name) = LOWER('%s')
			  AND (d.referenced_schema_name IS NULL OR d.referenced_schema_name = '' OR LOWER(d.referenced_schema_name) = LOWER('%s'))
		`, escTbl, escSch)
		if cur, err := conn.Query(ctx, depSQL); err == nil {
			if rows, _, rErr := cur.NextChunk(ctx, 100); rErr == nil {
				for _, r := range rows {
					if len(r) < 4 {
						continue
					}
					def := r[3].DisplayString()
					if column != "" && !containsSQLIdentifier(def, column) {
						continue
					}
					typeDesc := strings.ToUpper(r[2].DisplayString())
					kind := "function"
					switch {
					case strings.Contains(typeDesc, "VIEW"):
						kind = "view"
					case strings.Contains(typeDesc, "TRIGGER"):
						kind = "trigger"
					case strings.Contains(typeDesc, "PROCEDURE"):
						kind = "procedure"
					}
					conf := "exact_catalog"
					if column != "" {
						conf = "lexical_source"
					}
					addDep(DependentDBObject{
						Kind:       kind,
						Schema:     r[0].DisplayString(),
						Name:       r[1].DisplayString(),
						Confidence: conf,
						Snippet:    extractIdentifierSnippet(def, defaultIfEmpty(column, table)),
					})
				}
			}
			_ = cur.Close()
			return out, warns
		}
	}

	// 通用跨方言兜底（MySQL / MariaDB / SQLite / Oracle / DM 等）：Provider 枚举同模式视图与例程源码做去注释精确标识符扫描
	prov, pErr := catalog.ProviderFor(dial)
	if pErr != nil {
		return out, warns
	}
	if tbls, lErr := prov.ListTables(ctx, conn, schema); lErr == nil {
		scannedViews := 0
		for _, sm := range tbls {
			if sm.Kind != catalog.KindView && sm.Kind != catalog.KindMView {
				continue
			}
			if strings.EqualFold(sm.Name, table) {
				continue
			}
			if scannedViews >= 60 {
				warns = append(warns, "当前模式视图超过 60 个，仅对前 60 个视图执行了源码依赖扫描")
				break
			}
			scannedViews++
			objKind := catalog.ObjectView
			if sm.Kind == catalog.KindMView {
				objKind = catalog.ObjectMView
			}
			src, sErr := prov.GetObjectSource(ctx, conn, objKind, sm.Schema, sm.Name)
			if sErr != nil || src == "" {
				continue
			}
			if containsSQLIdentifier(src, table) && (column == "" || containsSQLIdentifier(src, column)) {
				k := "view"
				if objKind == catalog.ObjectMView {
					k = "materialized_view"
				}
				addDep(DependentDBObject{
					Kind:       k,
					Schema:     sm.Schema,
					Name:       sm.Name,
					Confidence: "lexical_source",
					Snippet:    extractIdentifierSnippet(src, defaultIfEmpty(column, table)),
				})
			}
		}
	}

	if routines, rErr := prov.ListRoutines(ctx, conn, schema); rErr == nil {
		scannedRt := 0
		for _, rt := range routines {
			if scannedRt >= 60 {
				warns = append(warns, "当前模式过程/函数/触发器超过 60 个，仅对前 60 个对象执行了源码依赖扫描")
				break
			}
			scannedRt++
			var objKind catalog.ObjectKind
			switch rt.Kind {
			case catalog.KindProcedure:
				objKind = catalog.ObjectProcedure
			case catalog.KindTrigger:
				objKind = catalog.ObjectTrigger
			default:
				objKind = catalog.ObjectFunction
			}
			src, sErr := prov.GetObjectSource(ctx, conn, objKind, rt.Schema, rt.Name)
			if sErr != nil || src == "" {
				continue
			}
			if containsSQLIdentifier(src, table) && (column == "" || containsSQLIdentifier(src, column)) {
				addDep(DependentDBObject{
					Kind:       string(rt.Kind),
					Schema:     rt.Schema,
					Name:       rt.Name,
					Confidence: "lexical_source",
					Snippet:    extractIdentifierSnippet(src, defaultIfEmpty(column, table)),
				})
			}
		}
	}

	return out, warns
}

func (s *Service) collectERArtifactImpacts(
	ctx context.Context,
	connID, dbName, schema, table, column string,
	access storage.ERDiagramAccessContext,
) []DependentERArtifact {
	list, err := s.store.ListERDiagramsForAccess(ctx, storage.ERDiagramFilter{}, access)
	if err != nil || len(list) == 0 {
		return []DependentERArtifact{}
	}

	out := make([]DependentERArtifact, 0)
	for _, sm := range list {
		rec, gErr := s.store.GetERDiagramForAccess(ctx, sm.ID, access)
		if gErr != nil {
			continue
		}
		payload, pErr := ParseSavedERPayload(rec.PayloadJSON)
		if pErr != nil || len(payload.Nodes) == 0 {
			continue
		}

		// 在该图中匹配指向同一业务表的节点集合（优先匹配同 conn_id，同时兼容未绑连接的纯设计草稿图）
		matchedNodeIDs := make(map[string]bool)
		for _, n := range payload.Nodes {
			if !strings.EqualFold(n.Entity.Table, table) {
				continue
			}
			effCID, effDB, _ := EffectiveNodeScope(n.Entity, rec.ConnID, rec.Database, "")
			if connID != "" && effCID != "" && !strings.EqualFold(connID, effCID) {
				continue
			}
			if dbName != "" && effDB != "" && !strings.EqualFold(dbName, effDB) {
				continue
			}
			if schema != "" && n.Entity.Schema != "" && !strings.EqualFold(schema, n.Entity.Schema) {
				continue
			}
			matchedNodeIDs[n.ID] = true
		}
		if len(matchedNodeIDs) == 0 {
			continue
		}

		// 1) 自定义弱关联与规划外键
		for _, e := range payload.Edges {
			if e.Data.Origin != "custom" {
				continue
			}
			srcHit := matchedNodeIDs[e.Source]
			tgtHit := matchedNodeIDs[e.Target]
			if !srcHit && !tgtHit {
				continue
			}
			pairs := EdgeColumnPairs(e.Data)
			colHit := column == ""
			if !colHit {
				for _, p := range pairs {
					if (srcHit && strings.EqualFold(p.SourceColumn, column)) ||
						(tgtHit && strings.EqualFold(p.TargetColumn, column)) {
						colHit = true
						break
					}
				}
			}
			if !colHit {
				continue
			}
			kind := "logical_relation"
			if strings.EqualFold(e.Data.RelationKind, "planned_fk") {
				kind = "planned_fk"
			}
			out = append(out, DependentERArtifact{
				DiagramID:    rec.ID,
				DiagramName:  rec.Name,
				ArtifactKind: kind,
				ArtifactID:   e.ID,
				Title:        fmt.Sprintf("%s -> %s", e.Source, e.Target),
				Detail:       e.Data.Note,
			})
		}

		// 2) 画布枚举字典卡 (enumCard)
		enumByID := make(map[string]SavedERAnnotation)
		for _, a := range payload.Annotations {
			if a.Type == "enumCard" {
				enumByID[a.ID] = a
			}
		}
		for _, e := range payload.Edges {
			if e.Data.Origin != "annotation" {
				continue
			}
			var ec SavedERAnnotation
			var hasEC bool
			var handleCol string
			if a, ok := enumByID[e.Source]; ok && matchedNodeIDs[e.Target] {
				ec, hasEC = a, true
				handleCol = defaultIfEmpty(a.Data.TargetColumn, parseHandleColumn(e.TargetHandle))
			} else if a, ok := enumByID[e.Target]; ok && matchedNodeIDs[e.Source] {
				ec, hasEC = a, true
				handleCol = defaultIfEmpty(a.Data.TargetColumn, parseHandleColumn(e.SourceHandle))
			}
			if !hasEC {
				continue
			}
			if dot := strings.LastIndexByte(handleCol, '.'); dot >= 0 {
				handleCol = handleCol[dot+1:]
			}
			if column == "" || strings.EqualFold(handleCol, column) {
				out = append(out, DependentERArtifact{
					DiagramID:    rec.ID,
					DiagramName:  rec.Name,
					ArtifactKind: "enum_card",
					ArtifactID:   ec.ID,
					Title:        defaultIfEmpty(ec.Data.Title, "枚举字典"),
					Detail:       handleCol,
				})
			}
		}

		// 3) 一等业务场景用例 (scenarios) 中的 bindings、sample_datasets 与 Markdown [[table.col]] 引用
		if rec.ScenarioCount > 0 {
			scenarios, sErr := s.store.ListERScenarios(ctx, rec.ID, access, true)
			if sErr == nil {
				for _, sc := range scenarios {
					var reasons []string
					for _, b := range sc.Bindings {
						nid, _ := resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, b.Target)
						if !matchedNodeIDs[nid] {
							continue
						}
						if column == "" || sliceContainsFold(b.Columns, column) {
							reasons = append(reasons, "bindings")
							break
						}
					}
					for _, ds := range sc.SampleDatasets {
						nid, _ := resolveTableNodeIDWithScope(payload, rec.Database, rec.Schema, ds.Table)
						if !matchedNodeIDs[nid] {
							continue
						}
						if column == "" || sliceContainsFold(ds.HighlightColumns, column) || rowsContainKeyFold(ds.Rows, column) {
							reasons = append(reasons, "sample_datasets")
							break
						}
					}
					for _, ref := range ExtractMarkdownEntityRefs(sc.Markdown) {
						tid, tCol, _ := resolveAttachTargetWithScope(payload, rec.Database, rec.Schema, ref)
						if !matchedNodeIDs[tid] {
							continue
						}
						if column == "" || strings.EqualFold(tCol, column) {
							reasons = append(reasons, "markdown[["+ref+"]]")
							break
						}
					}
					if len(reasons) > 0 {
						out = append(out, DependentERArtifact{
							DiagramID:    rec.ID,
							DiagramName:  rec.Name,
							ArtifactKind: "scenario",
							ArtifactID:   sc.ID,
							Title:        sc.Title,
							Detail:       "引用位置: " + strings.Join(reasons, ", "),
						})
					}
				}
			}
		}
	}
	return out
}

func sliceContainsFold(items []string, want string) bool {
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it), want) {
			return true
		}
	}
	return false
}

func rowsContainKeyFold(rows []map[string]any, key string) bool {
	for _, r := range rows {
		for k := range r {
			if strings.EqualFold(strings.TrimSpace(k), key) {
				return true
			}
		}
	}
	return false
}

// containsSQLIdentifier 剥离 SQL 单行/块注释与单引号字符串字面量后，按标识符边界（兼容双引号/反引号/方括号包裹）判断源码是否真实引用了目标标识符
func containsSQLIdentifier(sqlSource, ident string) bool {
	want := strings.ToLower(strings.TrimSpace(ident))
	if want == "" || sqlSource == "" {
		return false
	}
	isIdentRune := func(r rune) bool {
		return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	runes := []rune(sqlSource)
	n := len(runes)
	for i := 0; i < n; {
		c := runes[i]
		// 跳过 -- 行注释
		if c == '-' && i+1 < n && runes[i+1] == '-' {
			i += 2
			for i < n && runes[i] != '\n' {
				i++
			}
			continue
		}
		// 跳过 /* ... */ 块注释
		if c == '/' && i+1 < n && runes[i+1] == '*' {
			i += 2
			for i+1 < n && !(runes[i] == '*' && runes[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		// 跳过 '...' 字符串字面量（避免把注释字符串里的词误报为列引用）
		if c == '\'' {
			i++
			for i < n {
				if runes[i] == '\'' {
					if i+1 < n && runes[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				if runes[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				i++
			}
			continue
		}
		// 引号包裹标识符："col" / `col` / [col]
		if c == '"' || c == '`' || c == '[' {
			closeCh := c
			if c == '[' {
				closeCh = ']'
			}
			start := i + 1
			j := start
			for j < n && runes[j] != closeCh {
				j++
			}
			token := strings.ToLower(strings.TrimSpace(string(runes[start:j])))
			if token == want {
				return true
			}
			i = min(n, j+1)
			continue
		}
		if isIdentRune(c) {
			start := i
			for i < n && isIdentRune(runes[i]) {
				i++
			}
			if strings.ToLower(string(runes[start:i])) == want {
				return true
			}
			continue
		}
		i++
	}
	return false
}

func extractIdentifierSnippet(src, ident string) string {
	lowSrc := strings.ToLower(src)
	lowIdent := strings.ToLower(strings.TrimSpace(ident))
	idx := strings.Index(lowSrc, lowIdent)
	if idx < 0 {
		return ClipDisplayText(strings.Join(strings.Fields(src), " "), 120)
	}
	start := max(0, idx-48)
	end := min(len(src), idx+len(ident)+64)
	cleaned := strings.Join(strings.Fields(src[start:end]), " ")
	return ClipDisplayText(cleaned, 120)
}
