package compare

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

const (
	inspectTablesCacheTTL      = 60 * time.Second
	inspectTablesCacheMaxItems = 64
	inspectTablesDefaultLimit  = 300
)

type inspectTablesCacheEntry struct {
	result    InspectCompareTablesResult
	expiresAt time.Time
}

// DialectQuoteMeta 暴露给前端 WHERE 方言引号辅助与大小写未引检测的精简规格（源头来自 internal/dialect/spec.go）
type DialectQuoteMeta struct {
	Dialect             string `json:"dialect"`
	QuoteStyle          string `json:"quote_style"`           // double_quote | backtick | bracket
	UnquotedFold        string `json:"unquoted_fold"`         // lower | upper | preserve
	QuotedCaseSensitive bool   `json:"quoted_case_sensitive"` // PG/Kingbase/Oracle 为 true
}

// CompareColumnMeta 双端合并后的单列元数据（支撑忽略列/匹配键下拉多选、单端列防呆与 WHERE 列提示）
type CompareColumnMeta struct {
	Name         string `json:"name"`
	SourceName   string `json:"source_name,omitempty"`
	TargetName   string `json:"target_name,omitempty"`
	DataType     string `json:"data_type,omitempty"`
	SourceType   string `json:"source_type,omitempty"`
	TargetType   string `json:"target_type,omitempty"`
	Presence     string `json:"presence" enum:"common,source_only,target_only"`
	IsPrimaryKey bool   `json:"is_primary_key"`
	IsTemporal   bool   `json:"is_temporal"`
}

// CompareTableMeta 单张表的双端列集合与轻量特征画像（估算行数、主键、时间列、外键层级）
type CompareTableMeta struct {
	Table           string              `json:"table"`
	SourceTable     string              `json:"source_table,omitempty"`
	TargetTable     string              `json:"target_table,omitempty"`
	Presence        string              `json:"presence" enum:"common,source_only,target_only"`
	EstimatedRows   *int64              `json:"estimated_rows,omitempty"`
	PrimaryKey      []string            `json:"primary_key" nullable:"false"`
	TemporalColumns []string            `json:"temporal_columns" nullable:"false"`
	Columns         []CompareColumnMeta `json:"columns" nullable:"false"`
	CommonCount     int                 `json:"common_count"`
	SourceOnlyCount int                 `json:"source_only_count"`
	TargetOnlyCount int                 `json:"target_only_count"`
	FKLevel         int                 `json:"fk_level"`
	FKParents       []string            `json:"fk_parents" nullable:"false"`
	HasSelfFK       bool                `json:"has_self_fk"`
}

// InspectCompareTablesRequest 批量表列元数据自省请求（单次短连接拉取双端元数据，避免 N+1 建连）
type InspectCompareTablesRequest struct {
	Source  EndpointRef `json:"source"`
	Target  EndpointRef `json:"target"`
	Tables  []string    `json:"tables,omitempty"`
	Refresh bool        `json:"refresh,omitempty"`
}

// InspectCompareTablesResult 批量表列元数据自省结果
type InspectCompareTablesResult struct {
	SourceDialect DialectQuoteMeta   `json:"source_dialect"`
	TargetDialect DialectQuoteMeta   `json:"target_dialect"`
	Tables        []CompareTableMeta `json:"tables" nullable:"false"`
	Truncated     bool               `json:"truncated,omitempty"`
	DurationMs    int64              `json:"duration_ms"`
}

// ValidateWhereItem 单张表的源/目标端 WHERE 预检条目
type ValidateWhereItem struct {
	Table       string `json:"table"`
	SourceWhere string `json:"source_where,omitempty"`
	TargetWhere string `json:"target_where,omitempty"`
}

// ValidateWhereRequest WHERE 条件真库毫秒级预检请求（默认 0 行扫描；显式勾选 count_matches 才跑 COUNT(*)）
type ValidateWhereRequest struct {
	Source       EndpointRef         `json:"source"`
	Target       EndpointRef         `json:"target"`
	Items        []ValidateWhereItem `json:"items"`
	ProfileID    string              `json:"profile_id,omitempty"`
	SinceExpr    string              `json:"since_expr,omitempty"`
	LastSyncAtMs int64               `json:"last_sync_at_ms,omitempty"`
	CountMatches bool                `json:"count_matches,omitempty"`
}

// ValidateWhereSideResult 单侧（源端或目标端）WHERE 预检结果
type ValidateWhereSideResult struct {
	Checked     bool   `json:"checked"`
	Valid       bool   `json:"valid"`
	SQL         string `json:"sql,omitempty"`
	Error       string `json:"error,omitempty"`
	MatchedRows *int64 `json:"matched_rows,omitempty"`
	DurationMs  int64  `json:"duration_ms"`
}

// ValidateWhereItemResult 单张表的双侧 WHERE 预检结果
type ValidateWhereItemResult struct {
	Table  string                  `json:"table"`
	Source ValidateWhereSideResult `json:"source"`
	Target ValidateWhereSideResult `json:"target"`
}

// ValidateWhereResult 批量 WHERE 预检响应
type ValidateWhereResult struct {
	Results    []ValidateWhereItemResult `json:"results" nullable:"false"`
	DurationMs int64                     `json:"duration_ms"`
}

func quoteMetaForDialect(id core.DialectId, fallbackLabel string) DialectQuoteMeta {
	if id == "" {
		return DialectQuoteMeta{
			Dialect:      fallbackLabel,
			QuoteStyle:   string(dialect.QuoteDoubleQuote),
			UnquotedFold: string(dialect.FoldPreserve),
		}
	}
	spec := dialect.SpecFor(id)
	return DialectQuoteMeta{
		Dialect:             string(spec.ID),
		QuoteStyle:          string(spec.QuoteStyle),
		UnquotedFold:        string(spec.UnquotedFold),
		QuotedCaseSensitive: spec.QuotedCaseSensitive,
	}
}

func isTemporalDataType(dataType string) bool {
	low := strings.ToLower(strings.TrimSpace(dataType))
	if low == "" {
		return false
	}
	return strings.Contains(low, "date") ||
		strings.Contains(low, "time") ||
		strings.Contains(low, "timestamp") ||
		low == "year"
}

func (s *Service) inspectCacheKey(req InspectCompareTablesRequest) string {
	b, _ := json.Marshal(struct {
		S EndpointRef `json:"s"`
		T EndpointRef `json:"t"`
		L []string    `json:"l"`
	}{S: req.Source, T: req.Target, L: req.Tables})
	return string(b)
}

func (s *Service) getInspectCache(key string) (InspectCompareTablesResult, bool) {
	s.inspectMu.RLock()
	defer s.inspectMu.RUnlock()
	if s.inspectCache == nil {
		return InspectCompareTablesResult{}, false
	}
	ent, ok := s.inspectCache[key]
	if !ok || time.Now().After(ent.expiresAt) {
		return InspectCompareTablesResult{}, false
	}
	return ent.result, true
}

func (s *Service) putInspectCache(key string, res InspectCompareTablesResult) {
	s.inspectMu.Lock()
	defer s.inspectMu.Unlock()
	if s.inspectCache == nil {
		s.inspectCache = make(map[string]inspectTablesCacheEntry)
	}
	now := time.Now()
	if len(s.inspectCache) >= inspectTablesCacheMaxItems {
		for k, v := range s.inspectCache {
			if now.After(v.expiresAt) {
				delete(s.inspectCache, k)
			}
		}
		if len(s.inspectCache) >= inspectTablesCacheMaxItems {
			s.inspectCache = make(map[string]inspectTablesCacheEntry)
		}
	}
	s.inspectCache[key] = inspectTablesCacheEntry{
		result:    res,
		expiresAt: now.Add(inspectTablesCacheTTL),
	}
}

// InspectCompareTables 批量自省双端表列元数据、主键、时间列、估算行数与外键拓扑层级（单次短连接，兼容三源）
func (s *Service) InspectCompareTables(ctx context.Context, req InspectCompareTablesRequest) (*InspectCompareTablesResult, error) {
	start := time.Now()
	cacheKey := s.inspectCacheKey(req)
	if !req.Refresh {
		if cached, ok := s.getInspectCache(cacheKey); ok {
			return &cached, nil
		}
	}

	srcKind := req.Source.NormalizedKind()
	dstKind := req.Target.NormalizedKind()
	hasSrc := (srcKind == "database" && strings.TrimSpace(req.Source.ConnID) != "") ||
		((srcKind == "file" || srcKind == "dbbak") && strings.TrimSpace(req.Source.UploadID) != "")
	hasDst := (dstKind == "database" && strings.TrimSpace(req.Target.ConnID) != "") ||
		(dstKind == "dbbak" && strings.TrimSpace(req.Target.UploadID) != "")
	if !hasSrc && !hasDst {
		return &InspectCompareTablesResult{
			SourceDialect: quoteMetaForDialect("", ""),
			TargetDialect: quoteMetaForDialect("", ""),
			Tables:        []CompareTableMeta{},
		}, nil
	}

	var closers []func()
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	defer cleanup()

	var (
		srcSess    session.OpenResult
		hasSrcSess bool
		dstSess    session.OpenResult
		hasDstSess bool

		srcFilePath string
		srcFileFmt  string
		srcBakMan   *pipeline.BackupManifest
		dstBakMan   *pipeline.BackupManifest

		srcDialect core.DialectId
		dstDialect core.DialectId
		srcLabel   string
		dstLabel   string
	)

	// 1. 打开源端句柄
	if hasSrc {
		switch srcKind {
		case "database":
			sess, closeFn, err := s.openEphemeral(ctx, req.Source)
			if err != nil {
				return nil, core.NewError(core.CodeConnFailed, "自省源库失败: "+err.Error(), err)
			}
			closers = append(closers, closeFn)
			srcSess = sess
			hasSrcSess = true
			srcDialect = sess.Dialect
			srcLabel = string(sess.Dialect)
		case "file":
			if s.pipeline != nil {
				fp, err := s.pipeline.ResolveUploadPath(req.Source.UploadID)
				if err != nil {
					return nil, err
				}
				srcFilePath = fp
				srcFileFmt = strings.ToLower(strings.TrimSpace(req.Source.Format))
				if srcFileFmt == "" {
					srcFileFmt = inferFileFormatFromPath(fp)
				}
				srcDialect = core.DialectSQLite
				srcLabel = "file:" + srcFileFmt
			}
		case "dbbak":
			if s.pipeline != nil {
				fp, err := s.pipeline.ResolveUploadPath(req.Source.UploadID)
				if err != nil {
					return nil, err
				}
				man, err := pipeline.ReadDBBakManifest(fp)
				if err != nil {
					return nil, err
				}
				srcBakMan = man
				srcDialect = man.SourceDialect
				srcLabel = fmt.Sprintf("dbbak(%s)", man.SourceDialect)
			}
		}
	}

	// 2. 打开目标端句柄
	if hasDst {
		switch dstKind {
		case "database":
			sess, closeFn, err := s.openEphemeral(ctx, req.Target)
			if err != nil {
				return nil, core.NewError(core.CodeConnFailed, "自省目标库失败: "+err.Error(), err)
			}
			closers = append(closers, closeFn)
			dstSess = sess
			hasDstSess = true
			dstDialect = sess.Dialect
			dstLabel = string(sess.Dialect)
		case "dbbak":
			if s.pipeline != nil {
				fp, err := s.pipeline.ResolveUploadPath(req.Target.UploadID)
				if err != nil {
					return nil, err
				}
				man, err := pipeline.ReadDBBakManifest(fp)
				if err != nil {
					return nil, err
				}
				dstBakMan = man
				dstDialect = man.SourceDialect
				dstLabel = fmt.Sprintf("dbbak(%s)", man.SourceDialect)
			}
		}
	}

	res := InspectCompareTablesResult{
		SourceDialect: quoteMetaForDialect(srcDialect, srcLabel),
		TargetDialect: quoteMetaForDialect(dstDialect, dstLabel),
		Tables:        []CompareTableMeta{},
	}

	// 特殊情况：源端为单文件（映射单张目标表）
	if srcKind == "file" && srcFilePath != "" {
		targetTable := strings.TrimSpace(req.Source.TargetTable)
		if targetTable == "" && len(req.Tables) > 0 {
			targetTable = strings.TrimSpace(req.Tables[0])
		}
		if targetTable != "" {
			fileCols, _, _, _, fErr := pipeline.InspectFileHeader(srcFilePath, srcFileFmt, req.Source.Sheet)
			if fErr != nil {
				return nil, fErr
			}
			srcPseudo := &catalog.TableSchema{
				Name:    targetTable,
				Columns: make([]catalog.ColumnDef, 0, len(fileCols)),
			}
			activeMap := pipeline.NormalizeActiveMappings(req.Source.Mappings)
			if len(activeMap) > 0 {
				for idx, m := range activeMap {
					colName := strings.TrimSpace(m.TargetColumn)
					if colName == "" {
						colName = strings.TrimSpace(m.SourceColumn)
					}
					if colName != "" {
						srcPseudo.Columns = append(srcPseudo.Columns, catalog.ColumnDef{
							Name:     colName,
							Ordinal:  idx + 1,
							DataType: "text",
						})
					}
				}
			} else {
				for idx, fc := range fileCols {
					if trimmed := strings.TrimSpace(fc); trimmed != "" {
						srcPseudo.Columns = append(srcPseudo.Columns, catalog.ColumnDef{
							Name:     trimmed,
							Ordinal:  idx + 1,
							DataType: "text",
						})
					}
				}
			}

			var dstTS *catalog.TableSchema
			if hasDstSess {
				if ts, iErr := s.catalog.IntrospectTable(ctx, dstSess.SessionID, req.Target.Schema, targetTable); iErr == nil {
					dstTS = ts
				}
			} else if dstBakMan != nil {
				for _, ent := range dstBakMan.Tables {
					if strings.EqualFold(ent.Name, targetTable) {
						cp := ent.SchemaDef
						dstTS = &cp
						break
					}
				}
			}
			res.Tables = append(res.Tables, buildCompareTableMeta(targetTable, srcPseudo, dstTS, nil, 0))
		}
		res.DurationMs = time.Since(start).Milliseconds()
		s.putInspectCache(cacheKey, res)
		return &res, nil
	}

	// 收集源/目标表目录摘要
	type tableEntry struct {
		name     string
		estRows  *int64
		bakEntry *pipeline.BackupTableEntry
	}
	srcTables := make(map[string]tableEntry)
	if hasSrcSess {
		list, err := s.catalog.ListTables(ctx, srcSess.SessionID, req.Source.Schema)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			if t.Kind == catalog.KindTable {
				srcTables[strings.ToLower(t.Name)] = tableEntry{name: t.Name, estRows: t.EstimatedRows}
			}
		}
	} else if srcBakMan != nil {
		for i := range srcBakMan.Tables {
			ent := srcBakMan.Tables[i]
			rc := ent.RowCount
			srcTables[strings.ToLower(ent.Name)] = tableEntry{name: ent.Name, estRows: &rc, bakEntry: &ent}
		}
	}

	dstTables := make(map[string]tableEntry)
	if hasDstSess {
		list, err := s.catalog.ListTables(ctx, dstSess.SessionID, req.Target.Schema)
		if err != nil {
			return nil, err
		}
		for _, t := range list {
			if t.Kind == catalog.KindTable {
				dstTables[strings.ToLower(t.Name)] = tableEntry{name: t.Name, estRows: t.EstimatedRows}
			}
		}
	} else if dstBakMan != nil {
		for i := range dstBakMan.Tables {
			ent := dstBakMan.Tables[i]
			rc := ent.RowCount
			dstTables[strings.ToLower(ent.Name)] = tableEntry{name: ent.Name, estRows: &rc, bakEntry: &ent}
		}
	}

	// 确定需要自省的表清单
	var orderedKeys []string
	seenKey := make(map[string]bool)
	if len(req.Tables) > 0 {
		for _, t := range req.Tables {
			low := strings.ToLower(strings.TrimSpace(t))
			if low != "" && !seenKey[low] {
				seenKey[low] = true
				orderedKeys = append(orderedKeys, low)
			}
		}
	} else {
		// 优先公共表，其次单端表（按名称排序，超过默认上限标记 truncated）
		var commonKeys, onlyKeys []string
		for k := range srcTables {
			if _, ok := dstTables[k]; ok {
				commonKeys = append(commonKeys, k)
			} else {
				onlyKeys = append(onlyKeys, k)
			}
		}
		for k := range dstTables {
			if _, ok := srcTables[k]; !ok {
				onlyKeys = append(onlyKeys, k)
			}
		}
		sort.Strings(commonKeys)
		sort.Strings(onlyKeys)
		orderedKeys = append(commonKeys, onlyKeys...)
		if len(orderedKeys) > inspectTablesDefaultLimit {
			orderedKeys = orderedKeys[:inspectTablesDefaultLimit]
			res.Truncated = true
		}
	}

	// 源端与目标端表结构并行自省（各自持有独立短连接，耗时直接减半）
	srcSchemas := make(map[string]*catalog.TableSchema, len(orderedKeys))
	dstSchemas := make(map[string]*catalog.TableSchema, len(orderedKeys))
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for _, low := range orderedKeys {
			if ctx.Err() != nil {
				return
			}
			if st, ok := srcTables[low]; ok {
				if st.bakEntry != nil {
					cp := st.bakEntry.SchemaDef
					srcSchemas[low] = &cp
				} else if hasSrcSess {
					if ts, err := s.catalog.IntrospectTable(ctx, srcSess.SessionID, req.Source.Schema, st.name); err == nil && ts != nil {
						srcSchemas[low] = ts
					}
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for _, low := range orderedKeys {
			if ctx.Err() != nil {
				return
			}
			if dt, ok := dstTables[low]; ok {
				if dt.bakEntry != nil {
					cp := dt.bakEntry.SchemaDef
					dstSchemas[low] = &cp
				} else if hasDstSess {
					if ts, err := s.catalog.IntrospectTable(ctx, dstSess.SessionID, req.Target.Schema, dt.name); err == nil && ts != nil {
						dstSchemas[low] = ts
					}
				}
			}
		}
	}()
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// 计算外键拓扑层级（基于目标端优先，缺失时回退源端）
	fkLevels := computeTableFKLevels(orderedKeys, dstSchemas, srcSchemas)

	for _, low := range orderedKeys {
		st, sOK := srcTables[low]
		dt, dOK := dstTables[low]
		displayName := low
		var estRows *int64
		if sOK {
			displayName = st.name
			estRows = st.estRows
		}
		if dOK {
			if !sOK {
				displayName = dt.name
			}
			if estRows == nil {
				estRows = dt.estRows
			}
		}
		meta := buildCompareTableMeta(displayName, srcSchemas[low], dstSchemas[low], estRows, fkLevels[low])
		if sOK {
			meta.SourceTable = st.name
		}
		if dOK {
			meta.TargetTable = dt.name
		}
		res.Tables = append(res.Tables, meta)
	}

	res.DurationMs = time.Since(start).Milliseconds()
	s.putInspectCache(cacheKey, res)
	return &res, nil
}

func buildCompareTableMeta(
	displayName string,
	srcTS, dstTS *catalog.TableSchema,
	estRows *int64,
	fkLevel int,
) CompareTableMeta {
	meta := CompareTableMeta{
		Table:           displayName,
		EstimatedRows:   estRows,
		PrimaryKey:      []string{},
		TemporalColumns: []string{},
		Columns:         []CompareColumnMeta{},
		FKLevel:         fkLevel,
		FKParents:       []string{},
	}
	fkRefSchema := dstTS
	if fkRefSchema == nil {
		fkRefSchema = srcTS
	}
	if parents := extractFKParentNames(fkRefSchema); len(parents) > 0 {
		meta.FKParents = parents
	}
	switch {
	case srcTS != nil && dstTS != nil:
		meta.Presence = "common"
		meta.SourceTable = srcTS.Name
		meta.TargetTable = dstTS.Name
	case srcTS != nil:
		meta.Presence = "source_only"
		meta.SourceTable = srcTS.Name
	default:
		meta.Presence = "target_only"
		if dstTS != nil {
			meta.TargetTable = dstTS.Name
		}
	}

	// 主键优先取目标端（写库权威），缺失时取源端
	pkNames := resolveMatchKeyNames(nil, dstTS)
	if len(pkNames) == 0 {
		pkNames = resolveMatchKeyNames(nil, srcTS)
	}
	if pkNames == nil {
		pkNames = []string{}
	}
	meta.PrimaryKey = pkNames
	pkSet := make(map[string]bool, len(pkNames))
	for _, pk := range pkNames {
		pkSet[strings.ToLower(pk)] = true
	}

	if dstTS != nil {
		meta.HasSelfFK = tableHasSelfFK(dstTS)
	} else if srcTS != nil {
		meta.HasSelfFK = tableHasSelfFK(srcTS)
	}

	dstColByLower := make(map[string]catalog.ColumnDef)
	if dstTS != nil {
		for _, c := range dstTS.Columns {
			dstColByLower[strings.ToLower(c.Name)] = c
		}
	}
	seenCols := make(map[string]bool)

	if srcTS != nil {
		for _, sc := range srcTS.Columns {
			low := strings.ToLower(sc.Name)
			seenCols[low] = true
			if dc, ok := dstColByLower[low]; ok {
				isTemp := isTemporalDataType(sc.DataType) || isTemporalDataType(dc.DataType)
				if isTemp {
					meta.TemporalColumns = append(meta.TemporalColumns, dc.Name)
				}
				meta.Columns = append(meta.Columns, CompareColumnMeta{
					Name:         dc.Name,
					SourceName:   sc.Name,
					TargetName:   dc.Name,
					DataType:     dc.DataType,
					SourceType:   sc.DataType,
					TargetType:   dc.DataType,
					Presence:     "common",
					IsPrimaryKey: pkSet[low],
					IsTemporal:   isTemp,
				})
				meta.CommonCount++
			} else {
				isTemp := isTemporalDataType(sc.DataType)
				if dstTS == nil && isTemp {
					meta.TemporalColumns = append(meta.TemporalColumns, sc.Name)
				}
				meta.Columns = append(meta.Columns, CompareColumnMeta{
					Name:         sc.Name,
					SourceName:   sc.Name,
					DataType:     sc.DataType,
					SourceType:   sc.DataType,
					Presence:     "source_only",
					IsPrimaryKey: pkSet[low],
					IsTemporal:   isTemp,
				})
				meta.SourceOnlyCount++
			}
		}
	}

	if dstTS != nil {
		for _, dc := range dstTS.Columns {
			low := strings.ToLower(dc.Name)
			if seenCols[low] {
				continue
			}
			isTemp := isTemporalDataType(dc.DataType)
			if srcTS == nil && isTemp {
				meta.TemporalColumns = append(meta.TemporalColumns, dc.Name)
			}
			meta.Columns = append(meta.Columns, CompareColumnMeta{
				Name:         dc.Name,
				TargetName:   dc.Name,
				DataType:     dc.DataType,
				TargetType:   dc.DataType,
				Presence:     "target_only",
				IsPrimaryKey: pkSet[low],
				IsTemporal:   isTemp,
			})
			meta.TargetOnlyCount++
		}
	}

	return meta
}

func computeTableFKLevels(
	keys []string,
	dstSchemas, srcSchemas map[string]*catalog.TableSchema,
) map[string]int {
	parents := make(map[string][]string, len(keys))
	for _, k := range keys {
		ts := dstSchemas[k]
		if ts == nil {
			ts = srcSchemas[k]
		}
		if ts == nil {
			continue
		}
		for _, fk := range ts.ForeignKeys {
			ref := strings.ToLower(strings.TrimSpace(fk.RefTable))
			if ref != "" && ref != k {
				parents[k] = append(parents[k], ref)
			}
		}
	}
	memo := make(map[string]int, len(keys))
	var depth func(node string, visiting map[string]bool) int
	depth = func(node string, visiting map[string]bool) int {
		if v, ok := memo[node]; ok {
			return v
		}
		if visiting[node] {
			return 0
		}
		visiting[node] = true
		maxParent := -1
		for _, p := range parents[node] {
			d := depth(p, visiting)
			if d > maxParent {
				maxParent = d
			}
		}
		delete(visiting, node)
		lvl := maxParent + 1
		memo[node] = lvl
		return lvl
	}
	for _, k := range keys {
		depth(k, make(map[string]bool))
	}
	return memo
}

// ValidateWhere 在真实数据库连接上执行 0 行扫描（可选 COUNT(*)）预检 WHERE 条件，毫秒级暴露列不存在、引号大小写、类型与语法错误
func (s *Service) ValidateWhere(ctx context.Context, req ValidateWhereRequest) (*ValidateWhereResult, error) {
	start := time.Now()
	if len(req.Items) == 0 {
		return &ValidateWhereResult{Results: []ValidateWhereItemResult{}}, nil
	}

	// 判断哪一侧需要连库
	needSrc := false
	needDst := false
	for _, it := range req.Items {
		if strings.TrimSpace(it.SourceWhere) != "" {
			needSrc = true
		}
		if strings.TrimSpace(it.TargetWhere) != "" {
			needDst = true
		}
	}

	// 解析测试用的占位符值（留空默认用当前时间戳，确保含 {{since}}/{{last_sync_at}} 的条件可直接预检）
	now := time.Now()
	sinceVal := ResolveSinceExpression(req.SinceExpr, now)
	if sinceVal == "" {
		sinceVal = now.Format("2006-01-02 15:04:05")
	}
	wmMs := req.LastSyncAtMs
	if wmMs <= 0 && strings.TrimSpace(req.ProfileID) != "" && s.store != nil {
		if prof, err := s.store.GetSyncProfile(ctx, req.ProfileID); err == nil {
			wmMs = prof.LastSyncAtMs
		}
	}
	lastSyncVal := sinceVal
	if wmMs > 0 {
		lastSyncVal = time.UnixMilli(wmMs).Format("2006-01-02 15:04:05")
	}

	var (
		srcSess    session.OpenResult
		hasSrcSess bool
		srcErrMsg  string
		srcTblMap  = make(map[string]string)

		dstSess    session.OpenResult
		hasDstSess bool
		dstErrMsg  string
		dstTblMap  = make(map[string]string)
	)
	var closers []func()
	defer func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}()

	if needSrc {
		if req.Source.NormalizedKind() != "database" {
			srcErrMsg = "源端为非数据库源（文件/备份），不支持 SQL WHERE 预检，请使用端点面板内的可视化条件筛选"
		} else if strings.TrimSpace(req.Source.ConnID) == "" {
			srcErrMsg = "尚未选择源数据库连接"
		} else {
			sess, closeFn, err := s.openEphemeral(ctx, req.Source)
			if err != nil {
				srcErrMsg = "连接源库失败: " + err.Error()
			} else {
				closers = append(closers, closeFn)
				srcSess = sess
				hasSrcSess = true
				if tbls, err := s.catalog.ListTables(ctx, sess.SessionID, req.Source.Schema); err == nil {
					for _, t := range tbls {
						srcTblMap[strings.ToLower(t.Name)] = t.Name
					}
				}
			}
		}
	}

	if needDst {
		if req.Target.NormalizedKind() != "database" {
			dstErrMsg = "目标端为非数据库源（备份归档），不支持 SQL WHERE 预检"
		} else if strings.TrimSpace(req.Target.ConnID) == "" {
			dstErrMsg = "尚未选择目标数据库连接"
		} else {
			sess, closeFn, err := s.openEphemeral(ctx, req.Target)
			if err != nil {
				dstErrMsg = "连接目标库失败: " + err.Error()
			} else {
				closers = append(closers, closeFn)
				dstSess = sess
				hasDstSess = true
				if tbls, err := s.catalog.ListTables(ctx, sess.SessionID, req.Target.Schema); err == nil {
					for _, t := range tbls {
						dstTblMap[strings.ToLower(t.Name)] = t.Name
					}
				}
			}
		}
	}

	out := &ValidateWhereResult{
		Results: make([]ValidateWhereItemResult, 0, len(req.Items)),
	}
	for _, it := range req.Items {
		itemRes := ValidateWhereItemResult{Table: it.Table}
		if raw := strings.TrimSpace(it.SourceWhere); raw != "" {
			itemRes.Source = s.probeSingleWhere(
				ctx, hasSrcSess, srcErrMsg, srcSess, req.Source.Schema, it.Table, srcTblMap,
				raw, sinceVal, lastSyncVal, req.CountMatches, "源端",
			)
		}
		if raw := strings.TrimSpace(it.TargetWhere); raw != "" {
			itemRes.Target = s.probeSingleWhere(
				ctx, hasDstSess, dstErrMsg, dstSess, req.Target.Schema, it.Table, dstTblMap,
				raw, sinceVal, lastSyncVal, req.CountMatches, "目标端",
			)
		}
		out.Results = append(out.Results, itemRes)
	}
	out.DurationMs = time.Since(start).Milliseconds()
	return out, nil
}

func (s *Service) probeSingleWhere(
	ctx context.Context,
	hasSess bool,
	connErrMsg string,
	sess session.OpenResult,
	schema, table string,
	tblMap map[string]string,
	rawWhere, sinceVal, lastSyncVal string,
	countMatches bool,
	sideLabel string,
) ValidateWhereSideResult {
	t0 := time.Now()
	res := ValidateWhereSideResult{Checked: true}

	cleaned := cleanWherePrefix(rawWhere)
	replaced := strings.ReplaceAll(cleaned, "{{since}}", sinceVal)
	replaced = strings.ReplaceAll(replaced, "{{last_sync_at}}", lastSyncVal)

	if err := pipeline.ValidateSQLFragment(replaced, fmt.Sprintf("表 %s %s过滤条件", table, sideLabel)); err != nil {
		res.Error = err.Error()
		res.DurationMs = time.Since(t0).Milliseconds()
		return res
	}
	if !hasSess {
		res.Error = connErrMsg
		res.DurationMs = time.Since(t0).Milliseconds()
		return res
	}

	actualTable := strings.TrimSpace(table)
	if matched, ok := tblMap[strings.ToLower(actualTable)]; ok {
		actualTable = matched
	}
	probeSQL := buildZeroRowWhereProbeSQL(sess.Dialect, schema, actualTable, replaced)
	res.SQL = probeSQL

	timeout := 8 * time.Second
	if countMatches {
		timeout = 15 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	err := s.sessions.WithConn(probeCtx, sess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, qErr := conn.Query(probeCtx, probeSQL)
		if qErr != nil {
			return qErr
		}
		_ = cur.Close()

		if countMatches {
			tblRef := quoteTableForDialect(schema, actualTable, sess.Dialect)
			cntSQL := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE (%s)", tblRef, replaced)
			cCur, cErr := conn.Query(probeCtx, cntSQL)
			if cErr != nil {
				return cErr
			}
			defer func() { _ = cCur.Close() }()
			rows, _, nErr := cCur.NextChunk(probeCtx, 1)
			if nErr != nil {
				return nErr
			}
			if len(rows) > 0 && len(rows[0]) > 0 {
				if cnt, ok := extractInt64Value(rows[0][0]); ok {
					res.MatchedRows = &cnt
				}
			}
		}
		return nil
	})
	if err != nil {
		res.Error = err.Error()
	} else {
		res.Valid = true
	}
	res.DurationMs = time.Since(t0).Milliseconds()
	return res
}

// buildZeroRowWhereProbeSQL 按目标方言构造 0 行扫描的 WHERE 语法与列存在性验证 SQL（对生产大表零 I/O 压力）
func buildZeroRowWhereProbeSQL(d core.DialectId, schema, table, cond string) string {
	tblRef := quoteTableForDialect(schema, table, d)
	spec := dialect.SpecFor(d)
	switch spec.Pagination {
	case dialect.PageTop:
		return fmt.Sprintf("SELECT TOP 0 1 FROM %s WHERE (%s)", tblRef, cond)
	case dialect.PageOffsetFetch:
		// SQL Server 使用 OFFSET/FETCH 要求强制带 ORDER BY，改为 TOP 0 零依赖且同样零扫描
		if d.Family() == core.FamilyTSQL {
			return fmt.Sprintf("SELECT TOP 0 1 FROM %s WHERE (%s)", tblRef, cond)
		}
		return fmt.Sprintf("SELECT 1 FROM %s WHERE (%s) FETCH FIRST 0 ROWS ONLY", tblRef, cond)
	case dialect.PageRownum:
		return fmt.Sprintf("SELECT 1 FROM %s WHERE (%s) AND ROWNUM = 0", tblRef, cond)
	case dialect.PageFetchFirst:
		return fmt.Sprintf("SELECT 1 FROM %s WHERE (%s) FETCH FIRST 0 ROWS ONLY", tblRef, cond)
	case dialect.PageFirstSkip:
		return fmt.Sprintf("SELECT FIRST 0 1 FROM %s WHERE (%s)", tblRef, cond)
	default:
		return fmt.Sprintf("SELECT 1 FROM %s WHERE (%s) LIMIT 0", tblRef, cond)
	}
}

func extractInt64Value(v core.Value) (int64, bool) {
	switch v.Kind {
	case core.KindInt64:
		return v.I64, true
	case core.KindUint64:
		return int64(v.U64), true
	case core.KindFloat64:
		return int64(v.F64), true
	case core.KindDecimal, core.KindText:
		n, err := strconv.ParseInt(strings.TrimSpace(v.Str), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}
