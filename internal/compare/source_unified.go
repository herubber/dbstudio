package compare

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/session"
)

const (
	// 分批点查目标库的主键批大小（单列主键）
	batchLookupSizeSinglePK = 400
	// 复合主键 OR 条件的批大小，避免语句过长
	batchLookupSizeCompositePK = 120
	// 记录已见源端主键集合用于目标独有行扫描的内存上限
	maxTrackedSeenKeys = 500_000
)

// unifiedCompareEnv 封装三源统一比对所需的运行时句柄（database / file / dbbak）
type unifiedCompareEnv struct {
	srcRef EndpointRef
	dstRef EndpointRef

	srcKind string
	dstKind string

	srcSess    session.OpenResult
	hasSrcSess bool
	dstSess    session.OpenResult
	hasDstSess bool

	srcFilePath string
	srcFileFmt  string
	srcBakPath  string
	srcBakMan   *pipeline.BackupManifest

	dstBakPath string
	dstBakMan  *pipeline.BackupManifest

	srcDialect core.DialectId
	dstDialect core.DialectId

	srcLabel string
	dstLabel string
}

func validateCompareEndpoints(src, dst EndpointRef, requireWritableTarget bool) error {
	sk := src.NormalizedKind()
	dk := dst.NormalizedKind()

	switch sk {
	case "database":
		if strings.TrimSpace(src.ConnID) == "" {
			return core.NewError(core.CodeBadRequest, "源端为数据库时必须指定 conn_id", nil)
		}
	case "file":
		if strings.TrimSpace(src.UploadID) == "" {
			return core.NewError(core.CodeBadRequest, "源端为数据文件时必须先选择或上传文件 (upload_id)", nil)
		}
	case "dbbak":
		if strings.TrimSpace(src.UploadID) == "" {
			return core.NewError(core.CodeBadRequest, "源端为 .dbbak 备份包时必须先选择或上传备份文件 (upload_id)", nil)
		}
	default:
		return core.NewError(core.CodeBadRequest, "不支持的源端类型: "+sk, nil)
	}

	switch dk {
	case "database":
		if strings.TrimSpace(dst.ConnID) == "" {
			return core.NewError(core.CodeBadRequest, "目标端为数据库时必须指定 conn_id", nil)
		}
	case "dbbak":
		if requireWritableTarget {
			return core.NewError(core.CodeBadRequest, "目标端为 .dbbak 备份归档时仅支持只读比对与差异导出，不能直接写入同步", nil)
		}
		if strings.TrimSpace(dst.UploadID) == "" {
			return core.NewError(core.CodeBadRequest, "目标端为 .dbbak 备份包时必须先选择或上传备份文件 (upload_id)", nil)
		}
	default:
		return core.NewError(core.CodeBadRequest, "目标端仅支持数据库或 .dbbak 备份归档: "+dk, nil)
	}
	return nil
}

func (s *Service) openUnifiedCompareEnv(ctx context.Context, src, dst EndpointRef) (*unifiedCompareEnv, func(), error) {
	if err := validateCompareEndpoints(src, dst, false); err != nil {
		return nil, nil, err
	}
	env := &unifiedCompareEnv{
		srcRef:  src,
		dstRef:  dst,
		srcKind: src.NormalizedKind(),
		dstKind: dst.NormalizedKind(),
	}
	var closers []func()
	cleanup := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}

	// 1. 初始化源端
	switch env.srcKind {
	case "database":
		sess, closeFn, err := s.openEphemeral(ctx, src)
		if err != nil {
			cleanup()
			return nil, nil, core.NewError(core.CodeConnFailed, "连接源库失败: "+err.Error(), err)
		}
		closers = append(closers, closeFn)
		env.srcSess = sess
		env.hasSrcSess = true
		env.srcDialect = sess.Dialect
		env.srcLabel = string(sess.Dialect)
	case "file":
		if s.pipeline == nil {
			cleanup()
			return nil, nil, core.NewError(core.CodeInternal, "文件比对需要数据搬运引擎支持", nil)
		}
		fp, err := s.pipeline.ResolveUploadPath(src.UploadID)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		fmtStr := strings.ToLower(strings.TrimSpace(src.Format))
		if fmtStr == "" {
			fmtStr = inferFileFormatFromPath(fp)
		}
		env.srcFilePath = fp
		env.srcFileFmt = fmtStr
		env.srcDialect = core.DialectSQLite
		env.srcLabel = "file:" + fmtStr
	case "dbbak":
		if s.pipeline == nil {
			cleanup()
			return nil, nil, core.NewError(core.CodeInternal, "备份包比对需要数据搬运引擎支持", nil)
		}
		fp, err := s.pipeline.ResolveUploadPath(src.UploadID)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		man, err := pipeline.ReadDBBakManifest(fp)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		env.srcBakPath = fp
		env.srcBakMan = man
		env.srcDialect = man.SourceDialect
		if env.srcDialect == "" {
			env.srcDialect = core.DialectSQLite
		}
		env.srcLabel = fmt.Sprintf("dbbak(%s)", env.srcDialect)
	}

	// 2. 初始化目标端
	switch env.dstKind {
	case "database":
		sess, closeFn, err := s.openEphemeral(ctx, dst)
		if err != nil {
			cleanup()
			return nil, nil, core.NewError(core.CodeConnFailed, "连接目标库失败: "+err.Error(), err)
		}
		closers = append(closers, closeFn)
		env.dstSess = sess
		env.hasDstSess = true
		env.dstDialect = sess.Dialect
		env.dstLabel = string(sess.Dialect)
	case "dbbak":
		if s.pipeline == nil {
			cleanup()
			return nil, nil, core.NewError(core.CodeInternal, "备份包比对需要数据搬运引擎支持", nil)
		}
		fp, err := s.pipeline.ResolveUploadPath(dst.UploadID)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		man, err := pipeline.ReadDBBakManifest(fp)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		env.dstBakPath = fp
		env.dstBakMan = man
		env.dstDialect = man.SourceDialect
		if env.dstDialect == "" {
			env.dstDialect = core.DialectSQLite
		}
		env.dstLabel = fmt.Sprintf("dbbak(%s)", env.dstDialect)
	}

	return env, cleanup, nil
}

func inferFileFormatFromPath(fp string) string {
	low := strings.ToLower(fp)
	switch {
	case strings.HasSuffix(low, ".xlsx"):
		return "xlsx"
	case strings.HasSuffix(low, ".tsv"):
		return "tsv"
	case strings.HasSuffix(low, ".json"):
		return "json"
	case strings.HasSuffix(low, ".ndjson") || strings.HasSuffix(low, ".jsonl"):
		return "ndjson"
	default:
		return "csv"
	}
}

// buildUnifiedComparePlans 为任意合法组合（database/file/dbbak → database/dbbak）生成表级比对计划
func (s *Service) buildUnifiedComparePlans(
	ctx context.Context,
	env *unifiedCompareEnv,
	requestedTables []string,
	tableRules []TableSyncRule,
	transforms []pipeline.ColumnTransformRule,
) (plans []tableComparePlan, skipped []DataTableDiff, err error) {
	ruleMap := resolveTableRuleMap(tableRules)

	// 文件源固定映射至单张目标表（Source.TargetTable 或 requestedTables[0]）
	if env.srcKind == "file" {
		return s.buildFileSourcePlan(ctx, env, requestedTables, ruleMap, transforms)
	}

	// 列举源端与目标端表集合（双端均为数据库时并行查询，减少网络 RTT）
	srcMap := make(map[string]string)
	srcBakMap := make(map[string]pipeline.BackupTableEntry)
	dstMap := make(map[string]string)
	dstBakMap := make(map[string]pipeline.BackupTableEntry)

	if env.srcKind == "database" && env.dstKind == "database" {
		var srcList, dstList []catalog.TableSummary
		var srcErr, dstErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			srcList, srcErr = s.catalog.ListTables(ctx, env.srcSess.SessionID, env.srcRef.Schema)
		}()
		go func() {
			defer wg.Done()
			dstList, dstErr = s.catalog.ListTables(ctx, env.dstSess.SessionID, env.dstRef.Schema)
		}()
		wg.Wait()
		if srcErr != nil {
			return nil, nil, srcErr
		}
		if dstErr != nil {
			return nil, nil, dstErr
		}
		for _, t := range srcList {
			if t.Kind == catalog.KindTable {
				srcMap[strings.ToLower(t.Name)] = t.Name
			}
		}
		for _, t := range dstList {
			if t.Kind == catalog.KindTable {
				dstMap[strings.ToLower(t.Name)] = t.Name
			}
		}
	} else {
		if env.srcKind == "database" {
			srcList, err := s.catalog.ListTables(ctx, env.srcSess.SessionID, env.srcRef.Schema)
			if err != nil {
				return nil, nil, err
			}
			for _, t := range srcList {
				if t.Kind == catalog.KindTable {
					srcMap[strings.ToLower(t.Name)] = t.Name
				}
			}
		} else {
			for _, entry := range env.srcBakMan.Tables {
				low := strings.ToLower(entry.Name)
				srcMap[low] = entry.Name
				srcBakMap[low] = entry
			}
		}

		if env.dstKind == "database" {
			dstList, err := s.catalog.ListTables(ctx, env.dstSess.SessionID, env.dstRef.Schema)
			if err != nil {
				return nil, nil, err
			}
			for _, t := range dstList {
				if t.Kind == catalog.KindTable {
					dstMap[strings.ToLower(t.Name)] = t.Name
				}
			}
		} else {
			for _, entry := range env.dstBakMan.Tables {
				low := strings.ToLower(entry.Name)
				dstMap[low] = entry.Name
				dstBakMap[low] = entry
			}
		}
	}

	targetNames := make([]string, 0)
	if len(requestedTables) > 0 {
		for _, n := range requestedTables {
			if trimmed := strings.TrimSpace(n); trimmed != "" {
				targetNames = append(targetNames, trimmed)
			}
		}
	} else {
		for k, name := range srcMap {
			if _, ok := dstMap[k]; ok {
				targetNames = append(targetNames, name)
			}
		}
		sort.Strings(targetNames)
	}

	type pendingTableItem struct {
		name     string
		low      string
		sName    string
		dName    string
		rule     TableSyncRule
		srcWhere string
		dstWhere string
	}
	pending := make([]pendingTableItem, 0, len(targetNames))

	for _, name := range targetNames {
		low := strings.ToLower(name)
		rule := ruleMap[low]
		if strings.EqualFold(strings.TrimSpace(rule.SyncMode), "skip") {
			skipped = append(skipped, skippedTableDiff(name, "skip", "已按表策略锁定跳过 (skip)"))
			continue
		}

		srcWhere := cleanWherePrefix(rule.SourceWhere)
		if srcWhere != "" {
			if vErr := pipeline.ValidateSQLFragment(srcWhere, fmt.Sprintf("表 %s 源端过滤条件", name)); vErr != nil {
				return nil, nil, vErr
			}
		}
		dstWhere := cleanWherePrefix(rule.TargetWhere)
		if dstWhere != "" {
			if vErr := pipeline.ValidateSQLFragment(dstWhere, fmt.Sprintf("表 %s 目标端过滤条件", name)); vErr != nil {
				return nil, nil, vErr
			}
		}

		sName, sOK := srcMap[low]
		dName, dOK := dstMap[low]
		if !sOK || !dOK {
			skipped = append(skipped, skippedTableDiff(name, rule.SyncMode, "仅在一端存在，请先完成结构同步或确认目标表名称"))
			continue
		}
		pending = append(pending, pendingTableItem{
			name:     name,
			low:      low,
			sName:    sName,
			dName:    dName,
			rule:     rule,
			srcWhere: srcWhere,
			dstWhere: dstWhere,
		})
	}

	type fetchedPair struct {
		srcTS       *catalog.TableSchema
		dstTS       *catalog.TableSchema
		srcBakEntry *pipeline.BackupTableEntry
		dstBakEntry *pipeline.BackupTableEntry
		skipMsg     string
		skipTable   string
	}
	fetched := make([]fetchedPair, len(pending))

	introspectOne := func(idx int, srcSessID, dstSessID string) {
		it := pending[idx]
		var fp fetchedPair
		if env.srcKind == "database" {
			ts, sErr := s.catalog.IntrospectTable(ctx, srcSessID, env.srcRef.Schema, it.sName)
			if sErr != nil || ts == nil {
				fp.skipTable = it.sName
				fp.skipMsg = "读取源表结构失败"
				fetched[idx] = fp
				return
			}
			fp.srcTS = ts
		} else {
			ent := srcBakMap[it.low]
			fp.srcBakEntry = &ent
			tsCopy := ent.SchemaDef
			fp.srcTS = &tsCopy
		}

		if env.dstKind == "database" {
			ts, dErr := s.catalog.IntrospectTable(ctx, dstSessID, env.dstRef.Schema, it.dName)
			if dErr != nil || ts == nil {
				fp.skipTable = it.dName
				fp.skipMsg = "读取目标表结构失败"
				fetched[idx] = fp
				return
			}
			fp.dstTS = ts
		} else {
			ent := dstBakMap[it.low]
			fp.dstBakEntry = &ent
			tsCopy := ent.SchemaDef
			fp.dstTS = &tsCopy
		}
		fetched[idx] = fp
	}

	// 多表且两端为非 SQLite 数据库时，使用最多 3 个独立短连接并发拉取表结构，将 50+ 表自省 RTT 压缩 3 倍
	canParallelIntrospect := env.srcKind == "database" && env.dstKind == "database" &&
		env.srcDialect != core.DialectSQLite && env.dstDialect != core.DialectSQLite &&
		len(pending) > 3
	if canParallelIntrospect {
		workers := 3
		if len(pending) < workers {
			workers = len(pending)
		}
		jobsCh := make(chan int, len(pending))
		for i := range pending {
			jobsCh <- i
		}
		close(jobsCh)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			workerIdx := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				srcSID := env.srcSess.SessionID
				dstSID := env.dstSess.SessionID
				if workerIdx > 0 {
					sSess, sClose, sErr := s.openEphemeral(ctx, env.srcRef)
					if sErr != nil {
						return
					}
					defer sClose()
					dSess, dClose, dErr := s.openEphemeral(ctx, env.dstRef)
					if dErr != nil {
						return
					}
					defer dClose()
					srcSID = sSess.SessionID
					dstSID = dSess.SessionID
				}
				for idx := range jobsCh {
					if ctx.Err() != nil {
						return
					}
					introspectOne(idx, srcSID, dstSID)
				}
			}()
		}
		wg.Wait()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
	} else {
		for idx := range pending {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			introspectOne(idx, env.srcSess.SessionID, env.dstSess.SessionID)
		}
	}

	rawSchemas := make([]catalog.TableSchema, 0, len(pending))
	planByLower := make(map[string]tableComparePlan, len(pending))

	for idx, it := range pending {
		fp := fetched[idx]
		if fp.skipMsg != "" || fp.srcTS == nil || fp.dstTS == nil {
			tbl := fp.skipTable
			if tbl == "" {
				tbl = it.name
			}
			msg := fp.skipMsg
			if msg == "" {
				msg = "读取表结构失败"
			}
			skipped = append(skipped, skippedTableDiff(tbl, it.rule.SyncMode, msg))
			continue
		}

		plan, skipItem, buildErr := buildMatchedTablePlan(
			it.dName, fp.srcTS, fp.dstTS, it.rule, transforms, fp.srcBakEntry, fp.dstBakEntry, it.srcWhere, it.dstWhere,
		)
		if buildErr != nil {
			return nil, nil, buildErr
		}
		if skipItem != nil {
			skipped = append(skipped, *skipItem)
			continue
		}

		rawSchemas = append(rawSchemas, *fp.dstTS)
		planByLower[strings.ToLower(fp.dstTS.Name)] = plan
	}

	// 按目标库外键依赖拓扑排序，保证主表优先于子表，并透出是否存在跨表循环外键
	ordered, hasCycle := pipeline.TopoSortTables(rawSchemas)
	plans = make([]tableComparePlan, 0, len(ordered))
	for _, ts := range ordered {
		if p, ok := planByLower[strings.ToLower(ts.Name)]; ok {
			p.hasCycleFK = hasCycle
			p.fkParents = extractFKParentNames(&p.dstSchema)
			plans = append(plans, p)
		}
	}
	return plans, skipped, nil
}

func (s *Service) buildFileSourcePlan(
	ctx context.Context,
	env *unifiedCompareEnv,
	requestedTables []string,
	ruleMap map[string]TableSyncRule,
	transforms []pipeline.ColumnTransformRule,
) ([]tableComparePlan, []DataTableDiff, error) {
	targetTable := strings.TrimSpace(env.srcRef.TargetTable)
	if targetTable == "" && len(requestedTables) > 0 {
		targetTable = strings.TrimSpace(requestedTables[0])
	}
	if targetTable == "" {
		return nil, nil, core.NewError(core.CodeBadRequest, "源端为数据文件时必须指定要比对的目标表名 (target_table)", nil)
	}

	rule := ruleMap[strings.ToLower(targetTable)]
	if strings.EqualFold(strings.TrimSpace(rule.SyncMode), "skip") {
		return nil, []DataTableDiff{skippedTableDiff(targetTable, "skip", "已按表策略锁定跳过 (skip)")}, nil
	}
	dstWhere := cleanWherePrefix(rule.TargetWhere)
	if dstWhere != "" {
		if vErr := pipeline.ValidateSQLFragment(dstWhere, fmt.Sprintf("表 %s 目标端过滤条件", targetTable)); vErr != nil {
			return nil, nil, vErr
		}
	}

	var dstTS *catalog.TableSchema
	var dstBakEntry *pipeline.BackupTableEntry
	if env.dstKind == "database" {
		ts, err := s.catalog.IntrospectTable(ctx, env.dstSess.SessionID, env.dstRef.Schema, targetTable)
		if err != nil || ts == nil {
			return nil, []DataTableDiff{skippedTableDiff(targetTable, rule.SyncMode, "目标库中未找到表 "+targetTable)}, nil
		}
		dstTS = ts
	} else {
		for _, ent := range env.dstBakMan.Tables {
			if strings.EqualFold(ent.Name, targetTable) {
				entCopy := ent
				dstBakEntry = &entCopy
				tsCopy := ent.SchemaDef
				dstTS = &tsCopy
				break
			}
		}
		if dstTS == nil {
			return nil, []DataTableDiff{skippedTableDiff(targetTable, rule.SyncMode, "目标备份包中未找到表 "+targetTable)}, nil
		}
	}

	// 探测文件表头并构造列映射（用户自定义映射优先；留空则自动同名匹配目标列）
	fileCols, _, _, _, err := pipeline.InspectFileHeader(env.srcFilePath, env.srcFileFmt, env.srcRef.Sheet)
	if err != nil {
		return nil, nil, err
	}
	dstColByLower := make(map[string]catalog.ColumnDef, len(dstTS.Columns))
	for _, c := range dstTS.Columns {
		dstColByLower[strings.ToLower(c.Name)] = c
	}

	activeMappings := pipeline.NormalizeActiveMappings(env.srcRef.Mappings)
	if len(activeMappings) == 0 {
		for _, fc := range fileCols {
			if dc, ok := dstColByLower[strings.ToLower(strings.TrimSpace(fc))]; ok {
				activeMappings = append(activeMappings, pipeline.ColumnMapping{
					Mode:         "column",
					SourceColumn: fc,
					TargetColumn: dc.Name,
					NullIfEmpty:  dc.Nullable,
				})
			}
		}
	}
	// 过滤只保留目标表真实存在的列，并按目标表真实大小写对齐
	validMappings := make([]pipeline.ColumnMapping, 0, len(activeMappings))
	dstCommonCols := make([]string, 0, len(activeMappings))
	srcCommonCols := make([]string, 0, len(activeMappings))
	targetDefs := make([]catalog.ColumnDef, 0, len(activeMappings))
	colIdxByLower := make(map[string]int, len(activeMappings))

	for _, m := range activeMappings {
		dc, ok := dstColByLower[strings.ToLower(strings.TrimSpace(m.TargetColumn))]
		if !ok {
			continue
		}
		low := strings.ToLower(dc.Name)
		if _, dup := colIdxByLower[low]; dup {
			continue
		}
		m.TargetColumn = dc.Name
		colIdxByLower[low] = len(dstCommonCols)
		validMappings = append(validMappings, m)
		dstCommonCols = append(dstCommonCols, dc.Name)
		if m.Mode == "constant" {
			srcCommonCols = append(srcCommonCols, dc.Name)
		} else {
			srcCommonCols = append(srcCommonCols, m.SourceColumn)
		}
		targetDefs = append(targetDefs, dc)
	}
	if len(validMappings) == 0 {
		return nil, []DataTableDiff{skippedTableDiff(dstTS.Name, rule.SyncMode, "文件列与目标表列无任何匹配，请检查文件表头或配置列映射")}, nil
	}

	// 决定匹配键（自定义 match_keys 优先，否则取目标表主键）
	rawKeys := resolveMatchKeyNames(rule.MatchKeys, dstTS)
	if len(rawKeys) == 0 {
		return nil, []DataTableDiff{skippedTableDiff(dstTS.Name, rule.SyncMode, "目标表无主键且未配置自定义匹配键 (match_keys)")}, nil
	}
	dstPKCols := make([]string, 0, len(rawKeys))
	srcPKCols := make([]string, 0, len(rawKeys))
	pkIdx := make([]int, 0, len(rawKeys))
	pkLookup := make(map[int]bool, len(rawKeys))
	for _, k := range rawKeys {
		idx, ok := colIdxByLower[strings.ToLower(strings.TrimSpace(k))]
		if !ok {
			hint := formatClosestColumnHint(k, dstCommonCols)
			return nil, []DataTableDiff{skippedTableDiff(dstTS.Name, rule.SyncMode, fmt.Sprintf("文件映射中缺少匹配键列 %q%s，无法逐行比对", k, hint))}, nil
		}
		dstPKCols = append(dstPKCols, dstCommonCols[idx])
		srcPKCols = append(srcPKCols, srcCommonCols[idx])
		pkIdx = append(pkIdx, idx)
		pkLookup[idx] = true
	}

	ignoredActual, nonPK, ruleWarnings := resolveIgnoredColumnsWithWarnings(
		rule.IgnoreColumns, dstCommonCols, pkLookup, nil, nil,
	)

	compiledTx, txErr := pipeline.CompileRowTransforms(dstTS.Name, dstCommonCols, transforms)
	if txErr != nil {
		return nil, nil, txErr
	}

	var dstBakColIdx []int
	if dstBakEntry != nil {
		dstBakColIdx = mapColumnIndices(dstBakEntry.SchemaDef.Columns, dstCommonCols)
	}

	plan := tableComparePlan{
		tableName:      dstTS.Name,
		syncMode:       strings.ToLower(strings.TrimSpace(rule.SyncMode)),
		targetWhere:    dstWhere,
		srcSchema:      *dstTS,
		dstSchema:      *dstTS,
		srcPKCols:      srcPKCols,
		dstPKCols:      dstPKCols,
		srcCommonCols:  srcCommonCols,
		dstCommonCols:  dstCommonCols,
		ignoredCols:    ignoredActual,
		ruleWarnings:   ruleWarnings,
		pkIdxInCols:    pkIdx,
		nonPKIdx:       nonPK,
		transforms:     compiledTx,
		hasSelfFK:      tableHasSelfFK(dstTS),
		fileMappings:   validMappings,
		fileTargetDefs: targetDefs,
		dstBakEntry:    dstBakEntry,
		dstBakColIdx:   dstBakColIdx,
	}
	return []tableComparePlan{plan}, nil, nil
}

func buildMatchedTablePlan(
	displayName string,
	srcTS, dstTS *catalog.TableSchema,
	rule TableSyncRule,
	transforms []pipeline.ColumnTransformRule,
	srcBakEntry, dstBakEntry *pipeline.BackupTableEntry,
	srcWhere, dstWhere string,
) (tableComparePlan, *DataTableDiff, error) {
	dstColByLower := make(map[string]string, len(dstTS.Columns))
	for _, c := range dstTS.Columns {
		dstColByLower[strings.ToLower(c.Name)] = c.Name
	}
	srcColByLower := make(map[string]string, len(srcTS.Columns))
	for _, c := range srcTS.Columns {
		srcColByLower[strings.ToLower(c.Name)] = c.Name
	}

	// 决定匹配键：优先使用表规则自定义 match_keys，其次目标/源表主键
	rawKeys := resolveMatchKeyNames(rule.MatchKeys, dstTS)
	if len(rawKeys) == 0 {
		rawKeys = resolveMatchKeyNames(nil, srcTS)
	}
	if len(rawKeys) == 0 {
		sk := skippedTableDiff(displayName, rule.SyncMode, "表缺少主键约束且未指定自定义匹配键 (match_keys)")
		return tableComparePlan{}, &sk, nil
	}

	srcPKCols := make([]string, 0, len(rawKeys))
	dstPKCols := make([]string, 0, len(rawKeys))
	for _, pk := range rawKeys {
		low := strings.ToLower(strings.TrimSpace(pk))
		sc, sOK := srcColByLower[low]
		dc, dOK := dstColByLower[low]
		if !sOK || !dOK {
			var allCommon []string
			for _, c := range srcTS.Columns {
				if dcName, ok := dstColByLower[strings.ToLower(c.Name)]; ok {
					allCommon = append(allCommon, dcName)
				}
			}
			sideMsg := "源端与目标端均不存在"
			if sOK && !dOK {
				sideMsg = "仅源端存在、目标端缺少"
			} else if !sOK && dOK {
				sideMsg = "仅目标端存在、源端缺少"
			}
			hint := formatClosestColumnHint(pk, allCommon)
			sk := skippedTableDiff(displayName, rule.SyncMode, fmt.Sprintf("匹配键列 %q %s%s，请先完成结构同步或调整匹配键", pk, sideMsg, hint))
			return tableComparePlan{}, &sk, nil
		}
		srcPKCols = append(srcPKCols, sc)
		dstPKCols = append(dstPKCols, dc)
	}

	// 交集公共列：双端真实大小写严格分离！
	srcCommonCols := make([]string, 0, len(srcTS.Columns))
	dstCommonCols := make([]string, 0, len(srcTS.Columns))
	colIndex := make(map[string]int, len(srcTS.Columns))
	for _, c := range srcTS.Columns {
		low := strings.ToLower(c.Name)
		if dc, ok := dstColByLower[low]; ok {
			colIndex[low] = len(srcCommonCols)
			srcCommonCols = append(srcCommonCols, c.Name)
			dstCommonCols = append(dstCommonCols, dc)
		}
	}

	pkIdx := make([]int, len(dstPKCols))
	pkLookup := make(map[int]bool, len(dstPKCols))
	for i, pk := range dstPKCols {
		idx := colIndex[strings.ToLower(pk)]
		pkIdx[i] = idx
		pkLookup[idx] = true
	}

	ignoredActual, nonPK, ruleWarnings := resolveIgnoredColumnsWithWarnings(
		rule.IgnoreColumns, dstCommonCols, pkLookup, srcColByLower, dstColByLower,
	)

	compiledTx, txErr := pipeline.CompileRowTransforms(dstTS.Name, dstCommonCols, transforms)
	if txErr != nil {
		return tableComparePlan{}, nil, txErr
	}

	var srcBakColIdx, dstBakColIdx []int
	if srcBakEntry != nil {
		srcBakColIdx = mapColumnIndices(srcBakEntry.SchemaDef.Columns, srcCommonCols)
	}
	if dstBakEntry != nil {
		dstBakColIdx = mapColumnIndices(dstBakEntry.SchemaDef.Columns, dstCommonCols)
	}

	return tableComparePlan{
		tableName:     dstTS.Name,
		syncMode:      strings.ToLower(strings.TrimSpace(rule.SyncMode)),
		sourceWhere:   srcWhere,
		targetWhere:   dstWhere,
		srcSchema:     *srcTS,
		dstSchema:     *dstTS,
		srcPKCols:     srcPKCols,
		dstPKCols:     dstPKCols,
		srcCommonCols: srcCommonCols,
		dstCommonCols: dstCommonCols,
		ignoredCols:   ignoredActual,
		ruleWarnings:  ruleWarnings,
		pkIdxInCols:   pkIdx,
		nonPKIdx:      nonPK,
		transforms:    compiledTx,
		hasSelfFK:     tableHasSelfFK(dstTS),
		srcBakEntry:   srcBakEntry,
		dstBakEntry:   dstBakEntry,
		srcBakColIdx:  srcBakColIdx,
		dstBakColIdx:  dstBakColIdx,
	}, nil, nil
}

func resolveMatchKeyNames(explicit []string, ts *catalog.TableSchema) []string {
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		for _, k := range explicit {
			if t := strings.TrimSpace(k); t != "" {
				out = append(out, t)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if ts == nil {
		return nil
	}
	if len(ts.PrimaryKey) > 0 {
		return append([]string{}, ts.PrimaryKey...)
	}
	var pk []string
	for _, c := range ts.Columns {
		if c.IsPrimaryKey {
			pk = append(pk, c.Name)
		}
	}
	return pk
}

func tableHasSelfFK(ts *catalog.TableSchema) bool {
	if ts == nil {
		return false
	}
	for _, fk := range ts.ForeignKeys {
		if strings.EqualFold(fk.RefTable, ts.Name) {
			return true
		}
	}
	return false
}

func mapColumnIndices(schemaCols []catalog.ColumnDef, targetNames []string) []int {
	posByLower := make(map[string]int, len(schemaCols))
	for i, c := range schemaCols {
		posByLower[strings.ToLower(c.Name)] = i
	}
	indices := make([]int, len(targetNames))
	for i, name := range targetNames {
		if pos, ok := posByLower[strings.ToLower(name)]; ok {
			indices[i] = pos
		} else {
			indices[i] = -1
		}
	}
	return indices
}

func skippedTableDiff(table, syncMode, reason string) DataTableDiff {
	return DataTableDiff{
		Table:           table,
		SyncMode:        syncMode,
		PrimaryKey:      []string{},
		CommonColumns:   []string{},
		IgnoredColumns:  []string{},
		RuleWarnings:    []string{},
		ColumnDiffStats: []ColumnDiffStat{},
		SkippedReason:   reason,
		Diffs:           []DataRowDiff{},
	}
}

// resolveIgnoredColumnsWithWarnings 校验忽略列配置并输出防呆警告，杜绝拼写错误或误填主键时静默失效
func resolveIgnoredColumnsWithWarnings(
	rawIgnored []string,
	commonCols []string,
	pkLookup map[int]bool,
	srcColByLower map[string]string,
	dstColByLower map[string]string,
) (ignoredActual []string, nonPK []int, warnings []string) {
	commonIdxByLower := make(map[string]int, len(commonCols))
	for i, c := range commonCols {
		commonIdxByLower[strings.ToLower(c)] = i
	}
	ignoreSet := make(map[string]bool, len(rawIgnored))
	seenRaw := make(map[string]bool, len(rawIgnored))
	warnings = []string{}
	for _, raw := range rawIgnored {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		low := strings.ToLower(trimmed)
		if seenRaw[low] {
			continue
		}
		seenRaw[low] = true

		if idx, ok := commonIdxByLower[low]; ok {
			if pkLookup[idx] {
				warnings = append(warnings, fmt.Sprintf("忽略列 %q 为当前匹配键，不能忽略（已自动跳过）", commonCols[idx]))
				continue
			}
			ignoreSet[low] = true
			continue
		}
		// 不在公共列中：区分单端独有列与彻底拼写错误
		_, inSrc := srcColByLower[low]
		_, inDst := dstColByLower[low]
		if inSrc && !inDst {
			warnings = append(warnings, fmt.Sprintf("忽略列 %q 仅源端存在，默认不参与双端比对", trimmed))
		} else if !inSrc && inDst {
			warnings = append(warnings, fmt.Sprintf("忽略列 %q 仅目标端存在，默认不参与双端比对", trimmed))
		} else {
			hint := formatClosestColumnHint(trimmed, commonCols)
			warnings = append(warnings, fmt.Sprintf("忽略列 %q 不在公共列中已失效%s", trimmed, hint))
		}
	}

	ignoredActual = make([]string, 0, len(ignoreSet))
	nonPK = make([]int, 0, len(commonCols)-len(pkLookup))
	for i, colName := range commonCols {
		if pkLookup[i] {
			continue
		}
		if ignoreSet[strings.ToLower(colName)] {
			ignoredActual = append(ignoredActual, colName)
			continue
		}
		nonPK = append(nonPK, i)
	}
	return ignoredActual, nonPK, warnings
}

func formatClosestColumnHint(input string, candidates []string) string {
	best := closestColumnName(input, candidates)
	if best == "" {
		return ""
	}
	return fmt.Sprintf("（是否指 %q？）", best)
}

func closestColumnName(input string, candidates []string) string {
	needle := strings.ToLower(strings.TrimSpace(input))
	if needle == "" || len(candidates) == 0 {
		return ""
	}
	maxDist := 3
	if len(needle) <= 3 {
		maxDist = 1
	} else if len(needle) <= 5 {
		maxDist = 2
	}
	bestName := ""
	bestDist := maxDist + 1
	for _, c := range candidates {
		cl := strings.ToLower(c)
		if cl == needle {
			return c
		}
		d := levenshteinDistance(needle, cl)
		if d < bestDist {
			bestDist = d
			bestName = c
		}
	}
	if bestDist <= maxDist {
		return bestName
	}
	return ""
}

func levenshteinDistance(a, b string) int {
	ra := []rune(a)
	rb := []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}

// streamUnifiedTableDiff 三源统一比对调度核心：
// 1) database → database（全表或双侧 WHERE）: O(1) 内存有序流式二路归并
// 2) database → database（仅源端有 source_where 增量窗口）: 源端流式分批 + 目标端主键 IN 精准点查（免扫目标大表、绝不撞主键）
// 3) file / dbbak → database: 源端流式读取（含筛选/映射/变换）+ 目标端主键 IN 精准分批点查 + 可选扫描目标独有行
// 4) any → dbbak: 目标备份包按匹配键索引 + 源端流式比对（支持 .dbbak ↔ .dbbak 审计对比）
func (s *Service) streamUnifiedTableDiff(
	ctx context.Context,
	env *unifiedCompareEnv,
	plan tableComparePlan,
	opts CompareOptions,
	emitTargetOnly bool,
	emit func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error,
) error {
	// 路径 D：目标为 .dbbak 备份包（只读比对）
	if env.dstKind == "dbbak" {
		return s.streamCompareAgainstDBBak(ctx, env, plan, opts, emitTargetOnly, emit)
	}

	// 路径 A：database → database 且未触发“单侧源端窗口”
	if env.srcKind == "database" && (plan.sourceWhere == "" || plan.targetWhere != "") {
		return s.streamMergeTableDiff(ctx, env.srcSess, env.dstSess, plan, opts, emit)
	}

	// 路径 B / C：源端（带窗口的 database / file / dbbak）流式分批 → 目标数据库主键 IN 分批点查
	// 注意：database 单侧源端窗口场景下不扫目标全表独有行，保护百万级大表性能与防误判
	scanTargetOnly := emitTargetOnly && env.srcKind != "database"
	return s.streamBatchLookupAgainstDB(ctx, env, plan, opts, scanTargetOnly, emit)
}

// streamSourceRows 统一从 database / file / dbbak 源端流式产出按 plan.dstCommonCols 对齐的行（并按需应用比对前变换）
func (s *Service) streamSourceRows(
	ctx context.Context,
	env *unifiedCompareEnv,
	plan tableComparePlan,
	opts CompareOptions,
	onRow func([]core.Value) error,
) error {
	applyTransform := func(row []core.Value) []core.Value {
		if opts.ApplyTransformsBeforeCompare && plan.transforms != nil && plan.transforms.RuleCount() > 0 {
			return plan.transforms.ApplyRow(row)
		}
		return row
	}

	switch env.srcKind {
	case "database":
		srcSQL := buildOrderedSelectSQL(env.srcDialect, plan.srcSchema.Schema, plan.srcSchema.Name, plan.srcCommonCols, plan.srcPKCols, plan.sourceWhere)
		return s.sessions.WithConn(ctx, env.srcSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			cur, err := conn.Query(ctx, srcSQL)
			if err != nil {
				return err
			}
			defer func() { _ = cur.Close() }()
			sr := &pkStreamReader{cur: cur}
			for {
				row, ok, err := sr.next(ctx)
				if err != nil {
					return err
				}
				if !ok {
					return nil
				}
				if err := onRow(applyTransform(row)); err != nil {
					return err
				}
			}
		})

	case "file":
		_, err := pipeline.StreamFileRecords(
			env.srcFilePath,
			env.srcFileFmt,
			env.srcRef.Sheet,
			plan.fileMappings,
			plan.fileTargetDefs,
			pipeline.FileStreamOptions{
				StartRow:    env.srcRef.StartRow,
				MaxRows:     env.srcRef.MaxRows,
				FilterLogic: env.srcRef.FilterLogic,
				Filters:     env.srcRef.Filters,
			},
			func(vals []core.Value) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return onRow(applyTransform(vals))
			},
		)
		return err

	case "dbbak":
		if plan.srcBakEntry == nil {
			return core.NewError(core.CodeNotFound, "源备份包缺少表条目: "+plan.tableName, nil)
		}
		return streamFilteredDBBakRows(
			ctx,
			env.srcBakPath,
			*plan.srcBakEntry,
			plan.srcBakColIdx,
			env.srcRef,
			func(vals []core.Value) error {
				return onRow(applyTransform(vals))
			},
		)

	default:
		return core.NewError(core.CodeBadRequest, "不支持的源端类型: "+env.srcKind, nil)
	}
}

var errStopBakStream = fmt.Errorf("stop_dbbak_stream")

func streamFilteredDBBakRows(
	ctx context.Context,
	bakPath string,
	entry pipeline.BackupTableEntry,
	colIdx []int,
	ref EndpointRef,
	onRow func([]core.Value) error,
) error {
	hasFilters := len(ref.Filters) > 0
	var schemaColsLower []string
	if hasFilters {
		schemaColsLower = make([]string, len(entry.SchemaDef.Columns))
		for i, c := range entry.SchemaDef.Columns {
			schemaColsLower[i] = strings.ToLower(strings.TrimSpace(c.Name))
		}
	}
	var readRows, emitted int64

	err := pipeline.StreamDBBakTable(bakPath, entry, func(rawRow []core.Value) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		readRows++
		if ref.StartRow > 1 && readRows < ref.StartRow {
			return nil
		}
		if hasFilters {
			rowMap := make(map[string]string, len(schemaColsLower))
			for i, colLower := range schemaColsLower {
				if i < len(rawRow) {
					if rawRow[i].Kind == core.KindNull {
						rowMap[colLower] = ""
					} else {
						rowMap[colLower] = pipeline.FormatValuePlainText(rawRow[i])
					}
				}
			}
			if !pipeline.MatchesImportFilters(rowMap, ref.Filters, ref.FilterLogic) {
				return nil
			}
		}
		projected := make([]core.Value, len(colIdx))
		for i, pos := range colIdx {
			if pos >= 0 && pos < len(rawRow) {
				projected[i] = rawRow[pos]
			} else {
				projected[i] = core.NullValue()
			}
		}
		if err := onRow(projected); err != nil {
			return err
		}
		emitted++
		if ref.MaxRows > 0 && emitted >= ref.MaxRows {
			return errStopBakStream
		}
		return nil
	})
	if err == errStopBakStream {
		return nil
	}
	return err
}

// streamBatchLookupAgainstDB 源端流式分批 + 目标数据库主键 IN 分批点查，兼顾高性能与精准差异识别
func (s *Service) streamBatchLookupAgainstDB(
	ctx context.Context,
	env *unifiedCompareEnv,
	plan tableComparePlan,
	opts CompareOptions,
	scanTargetOnly bool,
	emit func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error,
) error {
	batchSize := batchLookupSizeSinglePK
	if len(plan.dstPKCols) > 1 {
		batchSize = batchLookupSizeCompositePK
	}
	colOpts := resolveColumnCompareOptions(opts, plan.tableName, plan.dstCommonCols)

	var seenKeys map[string]struct{}
	seenOverflow := false
	if scanTargetOnly {
		seenKeys = make(map[string]struct{}, 1024)
	}

	batch := make([][]core.Value, 0, batchSize)

	flushBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		// 抽取本批去重后的主键元组去点查目标表
		keyTuples := make([][]core.Value, 0, len(batch))
		batchKeySet := make(map[string]struct{}, len(batch))
		for _, row := range batch {
			kStr := canonicalTupleKey(row, plan.pkIdxInCols, opts)
			if _, dup := batchKeySet[kStr]; !dup {
				batchKeySet[kStr] = struct{}{}
				keyTuples = append(keyTuples, extractValues(row, plan.pkIdxInCols))
			}
			if scanTargetOnly && !seenOverflow {
				if len(seenKeys) >= maxTrackedSeenKeys {
					seenOverflow = true
					seenKeys = nil
				} else {
					seenKeys[kStr] = struct{}{}
				}
			}
		}

		dstByKey, err := s.fetchTargetRowsByKeys(ctx, env.dstSess, plan, keyTuples, opts)
		if err != nil {
			return err
		}

		for _, sRow := range batch {
			kStr := canonicalTupleKey(sRow, plan.pkIdxInCols, opts)
			dRow, exists := dstByKey[kStr]
			if !exists {
				if err := emit("insert", sRow, nil, nil); err != nil {
					return err
				}
				continue
			}
			var changed []int
			for _, ci := range plan.nonPKIdx {
				if !valuesEqualWithOptions(sRow[ci], dRow[ci], colOpts[ci]) {
					changed = append(changed, ci)
				}
			}
			if len(changed) == 0 {
				if err := emit("identical", sRow, dRow, nil); err != nil {
					return err
				}
			} else {
				if err := emit("update", sRow, dRow, changed); err != nil {
					return err
				}
			}
		}
		batch = batch[:0]
		return nil
	}

	if err := s.streamSourceRows(ctx, env, plan, opts, func(row []core.Value) error {
		batch = append(batch, row)
		if len(batch) >= batchSize {
			return flushBatch()
		}
		return nil
	}); err != nil {
		return err
	}
	if err := flushBatch(); err != nil {
		return err
	}

	// 可选：扫描仅目标库存在的行（目标独有 / 默认保留）
	if scanTargetOnly && !seenOverflow {
		dstSQL := buildOrderedSelectSQL(env.dstDialect, plan.dstSchema.Schema, plan.dstSchema.Name, plan.dstCommonCols, plan.dstPKCols, plan.targetWhere)
		return s.sessions.WithConn(ctx, env.dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			cur, err := conn.Query(ctx, dstSQL)
			if err != nil {
				return err
			}
			defer func() { _ = cur.Close() }()
			dr := &pkStreamReader{cur: cur}
			for {
				dRow, ok, err := dr.next(ctx)
				if err != nil {
					return err
				}
				if !ok {
					return nil
				}
				kStr := canonicalTupleKey(dRow, plan.pkIdxInCols, opts)
				if _, matched := seenKeys[kStr]; !matched {
					if err := emit("delete", nil, dRow, nil); err != nil {
						return err
					}
				}
			}
		})
	}
	return nil
}

// streamCompareAgainstDBBak 目标端为 .dbbak 备份包时的只读比对（支持 .dbbak↔.dbbak / DB↔.dbbak / file↔.dbbak）
func (s *Service) streamCompareAgainstDBBak(
	ctx context.Context,
	env *unifiedCompareEnv,
	plan tableComparePlan,
	opts CompareOptions,
	emitTargetOnly bool,
	emit func(kind string, srcRow, dstRow []core.Value, changedIdx []int) error,
) error {
	if plan.dstBakEntry == nil {
		return core.NewError(core.CodeNotFound, "目标备份包缺少表条目: "+plan.tableName, nil)
	}
	colOpts := resolveColumnCompareOptions(opts, plan.tableName, plan.dstCommonCols)
	dstByKey := make(map[string][]core.Value, 256)
	dstOrder := make([]string, 0, 256)
	if err := streamFilteredDBBakRows(
		ctx,
		env.dstBakPath,
		*plan.dstBakEntry,
		plan.dstBakColIdx,
		env.dstRef,
		func(dRow []core.Value) error {
			kStr := canonicalTupleKey(dRow, plan.pkIdxInCols, opts)
			if _, exists := dstByKey[kStr]; !exists {
				dstOrder = append(dstOrder, kStr)
			}
			dstByKey[kStr] = dRow
			return nil
		},
	); err != nil {
		return err
	}

	matchedKeys := make(map[string]struct{}, len(dstByKey))
	if err := s.streamSourceRows(ctx, env, plan, opts, func(sRow []core.Value) error {
		kStr := canonicalTupleKey(sRow, plan.pkIdxInCols, opts)
		dRow, exists := dstByKey[kStr]
		if !exists {
			return emit("insert", sRow, nil, nil)
		}
		matchedKeys[kStr] = struct{}{}
		var changed []int
		for _, ci := range plan.nonPKIdx {
			if !valuesEqualWithOptions(sRow[ci], dRow[ci], colOpts[ci]) {
				changed = append(changed, ci)
			}
		}
		if len(changed) == 0 {
			return emit("identical", sRow, dRow, nil)
		}
		return emit("update", sRow, dRow, changed)
	}); err != nil {
		return err
	}

	if emitTargetOnly {
		for _, kStr := range dstOrder {
			if _, ok := matchedKeys[kStr]; !ok {
				if err := emit("delete", nil, dstByKey[kStr], nil); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// fetchTargetRowsByKeys 按主键值批次点查目标数据库对应行
func (s *Service) fetchTargetRowsByKeys(
	ctx context.Context,
	dstSess session.OpenResult,
	plan tableComparePlan,
	keyTuples [][]core.Value,
	opts CompareOptions,
) (map[string][]core.Value, error) {
	result := make(map[string][]core.Value, len(keyTuples))
	if len(keyTuples) == 0 {
		return result, nil
	}
	lookupSQL := buildBatchPKLookupSQL(
		dstSess.Dialect,
		plan.dstSchema.Schema,
		plan.dstSchema.Name,
		plan.dstCommonCols,
		plan.dstPKCols,
		keyTuples,
		plan.targetWhere,
	)
	if lookupSQL == "" {
		return result, nil
	}

	err := s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		cur, qErr := conn.Query(ctx, lookupSQL)
		if qErr != nil {
			return qErr
		}
		defer func() { _ = cur.Close() }()
		dr := &pkStreamReader{cur: cur}
		for {
			row, ok, nErr := dr.next(ctx)
			if nErr != nil {
				return nErr
			}
			if !ok {
				return nil
			}
			kStr := canonicalTupleKey(row, plan.pkIdxInCols, opts)
			result[kStr] = row
		}
	})
	return result, err
}

// buildBatchPKLookupSQL 构造全数据库方言兼容的批量主键回查 SELECT（兼容单列主键 IN 与复合主键 OR 组合）
func buildBatchPKLookupSQL(
	d core.DialectId,
	schema, table string,
	cols, pkCols []string,
	keyTuples [][]core.Value,
	extraWhere string,
) string {
	if len(keyTuples) == 0 || len(pkCols) == 0 {
		return ""
	}
	tblRef := quoteTableForDialect(schema, table, d)
	qCols := make([]string, len(cols))
	for i, c := range cols {
		qCols[i] = dialect.QuoteIdent(c, d, core.QuoteAlways)
	}

	var keyPred string
	if len(pkCols) == 1 {
		qPK := dialect.QuoteIdent(pkCols[0], d, core.QuoteAlways)
		nonNull := make([]string, 0, len(keyTuples))
		hasNull := false
		for _, tup := range keyTuples {
			if len(tup) == 0 || tup[0].Kind == core.KindNull {
				hasNull = true
				continue
			}
			nonNull = append(nonNull, pipeline.FormatValueSQLLiteral(tup[0], d))
		}
		var parts []string
		if len(nonNull) > 0 {
			parts = append(parts, fmt.Sprintf("%s IN (%s)", qPK, strings.Join(nonNull, ", ")))
		}
		if hasNull {
			parts = append(parts, fmt.Sprintf("%s IS NULL", qPK))
		}
		if len(parts) == 0 {
			return ""
		}
		keyPred = "(" + strings.Join(parts, " OR ") + ")"
	} else {
		qPKs := make([]string, len(pkCols))
		for i, pk := range pkCols {
			qPKs[i] = dialect.QuoteIdent(pk, d, core.QuoteAlways)
		}
		clauses := make([]string, 0, len(keyTuples))
		for _, tup := range keyTuples {
			conds := make([]string, len(pkCols))
			for i := range pkCols {
				if i >= len(tup) || tup[i].Kind == core.KindNull {
					conds[i] = fmt.Sprintf("%s IS NULL", qPKs[i])
				} else {
					conds[i] = fmt.Sprintf("%s = %s", qPKs[i], pipeline.FormatValueSQLLiteral(tup[i], d))
				}
			}
			clauses = append(clauses, "("+strings.Join(conds, " AND ")+")")
		}
		keyPred = "(" + strings.Join(clauses, " OR ") + ")"
	}

	where := keyPred
	if strings.TrimSpace(extraWhere) != "" {
		where = fmt.Sprintf("(%s) AND (%s)", extraWhere, keyPred)
	}
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(qCols, ", "), tblRef, where)
}

// canonicalTupleKey 生成跨方言/跨文件兼容的规范化主键元组键（如 Int64(100) 与 Decimal("100.00") 与文本 "100" 一致归并）
func canonicalTupleKey(row []core.Value, pkIdx []int, opts CompareOptions) string {
	parts := make([]string, len(pkIdx))
	for i, idx := range pkIdx {
		if idx < 0 || idx >= len(row) {
			parts[i] = "\x00NULL"
			continue
		}
		parts[i] = canonicalKeyAtom(row[idx], opts)
	}
	return strings.Join(parts, "\x1f")
}

func canonicalKeyAtom(v core.Value, opts CompareOptions) string {
	switch v.Kind {
	case core.KindNull:
		return "\x00NULL"
	case core.KindInt64:
		return "N:" + strconv.FormatInt(v.I64, 10)
	case core.KindUint64:
		return "N:" + strconv.FormatUint(v.U64, 10)
	case core.KindFloat64:
		return "N:" + normalizeDecimalString(strconv.FormatFloat(v.F64, 'f', -1, 64))
	case core.KindDecimal:
		return "N:" + normalizeDecimalString(v.Str)
	case core.KindBool:
		if v.Bool {
			return "B:1"
		}
		return "B:0"
	case core.KindTemporal:
		if opts.temporalEnabled() {
			if t, _, ok := parseTemporalInstant(v.Temporal.Raw); ok {
				trunc := opts.temporalTruncateDuration()
				if trunc > 0 {
					t = t.UTC().Truncate(trunc)
				} else {
					t = t.UTC()
				}
				return "T:" + t.Format("2006-01-02T15:04:05.999999999Z")
			}
		}
		return "S:" + strings.TrimSpace(v.Temporal.Raw)
	case core.KindText:
		trimmed := strings.TrimSpace(v.Str)
		// 兼容文本主键与数值主键跨文件对齐（例如 JSON/CSV 的 "1001" vs 目标库 BIGINT 1001）
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && trimmed == strconv.FormatInt(n, 10) {
			return "N:" + strconv.FormatInt(n, 10)
		}
		return "S:" + v.Str
	default:
		return "S:" + pipeline.FormatValuePlainText(v)
	}
}

// canonicalWireTupleKey 为前端传回的 wire JSON 主键数组生成与 canonicalTupleKey 完全一致的匹配键（用于流式同步排除/覆写）
func canonicalWireTupleKey(keyVals []any, pkDefs []catalog.ColumnDef, opts CompareOptions) string {
	vals := make([]core.Value, len(keyVals))
	idx := make([]int, len(keyVals))
	for i, raw := range keyVals {
		var def catalog.ColumnDef
		if i < len(pkDefs) {
			def = pkDefs[i]
		}
		vals[i] = pipeline.CoerceWireValueToCore(raw, def)
		idx[i] = i
	}
	return canonicalTupleKey(vals, idx, opts)
}
