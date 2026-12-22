package compare

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dialect"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/job"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// EndpointRef 统一描述比对的源端或目标端定位（支持 database 数据库连接 / file 导入文件 / dbbak 逻辑备份归档）
type EndpointRef struct {
	Kind        string                     `json:"kind,omitempty" enum:"database,file,dbbak,"`
	ConnID      string                     `json:"conn_id,omitempty"`
	Database    string                     `json:"database,omitempty"`
	Schema      string                     `json:"schema,omitempty"`
	UploadID    string                     `json:"upload_id,omitempty"`
	Format      string                     `json:"format,omitempty" enum:"csv,tsv,json,ndjson,xlsx,"`
	Sheet       string                     `json:"sheet,omitempty"`
	TargetTable string                     `json:"target_table,omitempty"`
	Mappings    []pipeline.ColumnMapping   `json:"mappings,omitempty"`
	StartRow    int64                      `json:"start_row,omitempty"`
	MaxRows     int64                      `json:"max_rows,omitempty"`
	FilterLogic string                     `json:"filter_logic,omitempty" enum:"and,or,"`
	Filters     []pipeline.ImportRowFilter `json:"filters,omitempty"`
}

// NormalizedKind 归一化端点类型（留空默认 database，100% 向后兼容既有调用）
func (e EndpointRef) NormalizedKind() string {
	switch strings.ToLower(strings.TrimSpace(e.Kind)) {
	case "file":
		return "file"
	case "dbbak":
		return "dbbak"
	default:
		return "database"
	}
}

// SchemaCompareRequest 第 1 步结构比对请求（零写副作用，只读双端目录自省）
type SchemaCompareRequest struct {
	Source          EndpointRef `json:"source"`
	Target          EndpointRef `json:"target"`
	Tables          []string    `json:"tables,omitempty"`
	IncludeViews    bool        `json:"include_views,omitempty"`
	IncludeRoutines bool        `json:"include_routines,omitempty"`
	IncludeDrops    bool        `json:"include_drops,omitempty"`
	UseSQLGlot      bool        `json:"use_sqlglot,omitempty"`
}

// DiffAction 对象级结构差异动作类型
type DiffAction string

const (
	ActionCreate    DiffAction = "create"
	ActionAlter     DiffAction = "alter"
	ActionDrop      DiffAction = "drop"
	ActionIdentical DiffAction = "identical"
)

// RiskLevel 同步变更风险等级（destructive 默认在 UI 不勾选，防误删数据）
type RiskLevel string

const (
	RiskSafe        RiskLevel = "safe"
	RiskRebuild     RiskLevel = "rebuild"
	RiskDestructive RiskLevel = "destructive"
)

// SchemaDiffItem 单个数据库对象（表/视图/程序体）的细粒度差异与可执行同步计划
type SchemaDiffItem struct {
	ID              string     `json:"id"`
	ObjectKind      string     `json:"object_kind" enum:"table,view,mview,function,procedure,trigger"`
	Name            string     `json:"name"`
	Action          DiffAction `json:"action" enum:"create,alter,drop,identical"`
	Risk            RiskLevel  `json:"risk" enum:"safe,rebuild,destructive"`
	DefaultSelected bool       `json:"default_selected"`
	Summary         string     `json:"summary"`
	Changes         []string   `json:"changes" nullable:"false"`
	Statements      []string   `json:"statements" nullable:"false"`
	Warnings        []string   `json:"warnings" nullable:"false"`
	SourceSQL       string     `json:"source_sql,omitempty"`
	TargetSQL       string     `json:"target_sql,omitempty"`
	TranspiledBy    string     `json:"transpiled_by,omitempty"`
}

// SchemaCompareSummary 结构比对统计总览
type SchemaCompareSummary struct {
	Total     int `json:"total"`
	Create    int `json:"create"`
	Alter     int `json:"alter"`
	Drop      int `json:"drop"`
	Identical int `json:"identical"`
}

// SchemaCompareReport 第 1 步结构比对权威报告
type SchemaCompareReport struct {
	SourceDialect string               `json:"source_dialect"`
	TargetDialect string               `json:"target_dialect"`
	Heterogeneous bool                 `json:"heterogeneous"`
	SQLGlot       SQLGlotStatus        `json:"sqlglot"`
	Summary       SchemaCompareSummary `json:"summary"`
	Items         []SchemaDiffItem     `json:"items" nullable:"false"`
	DurationMs    int64                `json:"duration_ms"`
}

// SchemaSyncApplyRequest 第 2 步结构同步执行请求（用户审核并勾选同步语句后应用至目标库）
type SchemaSyncApplyRequest struct {
	Target     EndpointRef `json:"target"`
	Statements []string    `json:"statements"`
	StopOnErr  bool        `json:"stop_on_error,omitempty"`
}

// SchemaSyncApplyResult 第 2 步结构同步执行结果
type SchemaSyncApplyResult struct {
	ExecutedCount int      `json:"executed_count"`
	FailedCount   int      `json:"failed_count"`
	Errors        []string `json:"errors" nullable:"false"`
	DurationMs    int64    `json:"duration_ms"`
}

// Service 双向结构比对与数据比对同步统一编排服务
type Service struct {
	sessions *session.Manager
	catalog  *catalog.Service
	jobs     *job.Manager
	pipeline *pipeline.Service
	store    *storage.Store
	sqlglot  *SQLGlotPlugin

	inspectMu    sync.RWMutex
	inspectCache map[string]inspectTablesCacheEntry
}

// NewService 构造双向比对服务（纯 Go 零强制依赖 + 可选 sqlglot-worker 插件）
func NewService(sessions *session.Manager, cat *catalog.Service, jobs *job.Manager) *Service {
	return &Service{
		sessions:     sessions,
		catalog:      cat,
		jobs:         jobs,
		sqlglot:      NewSQLGlotPlugin(),
		inspectCache: make(map[string]inspectTablesCacheEntry),
	}
}

// SetPipeline 注入数据搬运引擎，用于同步前自动执行 .dbbak 目标表逻辑备份
func (s *Service) SetPipeline(p *pipeline.Service) {
	s.pipeline = p
}

// SetStore 注入本地配置仓库，用于解析与自动回写迁移方案高水位线 (last_sync_at)
func (s *Service) SetStore(st *storage.Store) {
	s.store = st
}

// Capabilities 返回比对工作室可选增强插件状态
func (s *Service) Capabilities(ctx context.Context) SQLGlotStatus {
	return s.sqlglot.Status(ctx)
}

func (s *Service) openEphemeral(ctx context.Context, ep EndpointRef) (session.OpenResult, func(), error) {
	if strings.TrimSpace(ep.ConnID) == "" {
		return session.OpenResult{}, nil, core.NewError(core.CodeBadRequest, "必须指定 conn_id", nil)
	}
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   ep.ConnID,
		Database: ep.Database,
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return session.OpenResult{}, nil, err
	}
	return res, func() {
		s.sessions.Close(context.Background(), res.SessionID)
	}, nil
}

// CompareSchema 第 1 步：只读自省源库与目标库，生成异构兼容的结构差异清单与目标方言同步 DDL 计划
func (s *Service) CompareSchema(ctx context.Context, req SchemaCompareRequest) (*SchemaCompareReport, error) {
	start := time.Now()
	srcSess, closeSrc, err := s.openEphemeral(ctx, req.Source)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "连接源库失败: "+err.Error(), err)
	}
	defer closeSrc()

	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, core.NewError(core.CodeConnFailed, "连接目标库失败: "+err.Error(), err)
	}
	defer closeDst()

	srcList, err := s.catalog.ListTables(ctx, srcSess.SessionID, req.Source.Schema)
	if err != nil {
		return nil, err
	}
	dstList, err := s.catalog.ListTables(ctx, dstSess.SessionID, req.Target.Schema)
	if err != nil {
		return nil, err
	}

	filterSet := make(map[string]bool, len(req.Tables))
	for _, t := range req.Tables {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			filterSet[strings.ToLower(trimmed)] = true
		}
	}

	srcTables := make(map[string]catalog.TableSchema)
	dstTables := make(map[string]catalog.TableSchema)
	srcOrderedList := make([]catalog.TableSchema, 0)

	for _, t := range srcList {
		if t.Kind != catalog.KindTable {
			continue
		}
		if len(filterSet) > 0 && !filterSet[strings.ToLower(t.Name)] {
			continue
		}
		ts, iErr := s.catalog.IntrospectTable(ctx, srcSess.SessionID, req.Source.Schema, t.Name)
		if iErr != nil {
			continue
		}
		srcTables[strings.ToLower(ts.Name)] = *ts
		srcOrderedList = append(srcOrderedList, *ts)
	}

	for _, t := range dstList {
		if t.Kind != catalog.KindTable {
			continue
		}
		if len(filterSet) > 0 && !filterSet[strings.ToLower(t.Name)] {
			continue
		}
		ts, iErr := s.catalog.IntrospectTable(ctx, dstSess.SessionID, req.Target.Schema, t.Name)
		if iErr != nil {
			continue
		}
		dstTables[strings.ToLower(ts.Name)] = *ts
	}

	// 按外键依赖拓扑排序，保证目标库新建表时主表先于子表
	topoSrc, _ := pipeline.TopoSortTables(srcOrderedList)
	emitOpts := schemaops.EmitOptions{
		Dialect:   dstSess.Dialect,
		QuoteMode: core.QuoteAuto,
	}
	hetero := srcSess.Dialect.Family() != dstSess.Dialect.Family()
	sgStatus := s.sqlglot.Status(ctx)

	items := make([]SchemaDiffItem, 0, len(srcTables)+len(dstTables))

	// 1) 遍历源端表：新建或修改或一致
	for _, srcTS := range topoSrc {
		key := strings.ToLower(srcTS.Name)
		translated, mapWarns := pipeline.TranslateTableSchema(srcTS, srcSess.Dialect, dstSess.Dialect, req.Target.Schema, srcTS.Name)

		dstTS, existsInDst := dstTables[key]
		if !existsInDst {
			plan := schemaops.EmitCreateTable(translated, emitOpts)
			warns := append(append([]string{}, mapWarns...), plan.Warnings...)
			items = append(items, SchemaDiffItem{
				ID:              "table:" + srcTS.Name,
				ObjectKind:      "table",
				Name:            srcTS.Name,
				Action:          ActionCreate,
				Risk:            RiskSafe,
				DefaultSelected: true,
				Summary:         fmt.Sprintf("目标库缺失表 %s（共 %d 列），将新建", srcTS.Name, len(translated.Columns)),
				Changes:         []string{fmt.Sprintf("新建表 %s（%d 列，%d 索引，%d 外键）", srcTS.Name, len(translated.Columns), len(translated.Indexes), len(translated.ForeignKeys))},
				Statements:      nonNilStrings(plan.Statements),
				Warnings:        nonNilStrings(warns),
				SourceSQL:       strings.Join(plan.Statements, ";\n"),
			})
			continue
		}

		// 双方都存在：对 translated 与 dstTS 做同方言语义归一化对比
		changes, destructive := summarizeTableChanges(dstTS, translated, dstSess.Dialect)
		if len(changes) == 0 {
			items = append(items, SchemaDiffItem{
				ID:              "table:" + srcTS.Name,
				ObjectKind:      "table",
				Name:            srcTS.Name,
				Action:          ActionIdentical,
				Risk:            RiskSafe,
				DefaultSelected: false,
				Summary:         "源与目标表结构一致",
				Changes:         []string{},
				Statements:      []string{},
				Warnings:        []string{},
			})
			continue
		}

		plan := schemaops.EmitAlterTable(dstTS, translated, emitOpts)
		if len(plan.Statements) == 0 {
			// 目标方言下 DDL 语义等价，避免产生空同步语句
			items = append(items, SchemaDiffItem{
				ID:              "table:" + srcTS.Name,
				ObjectKind:      "table",
				Name:            srcTS.Name,
				Action:          ActionIdentical,
				Risk:            RiskSafe,
				DefaultSelected: false,
				Summary:         "表结构在目标方言语义上等价",
				Changes:         []string{},
				Statements:      []string{},
				Warnings:        []string{},
			})
			continue
		}

		risk := RiskSafe
		defaultSel := true
		if destructive {
			risk = RiskDestructive
			defaultSel = false
		} else if plan.RequiresRebuild {
			risk = RiskRebuild
		}
		warns := append(append([]string{}, mapWarns...), plan.Warnings...)
		items = append(items, SchemaDiffItem{
			ID:              "table:" + srcTS.Name,
			ObjectKind:      "table",
			Name:            srcTS.Name,
			Action:          ActionAlter,
			Risk:            risk,
			DefaultSelected: defaultSel,
			Summary:         fmt.Sprintf("发现 %d 项结构变更（%d 条 DDL）", len(changes), len(plan.Statements)),
			Changes:         nonNilStrings(changes),
			Statements:      nonNilStrings(plan.Statements),
			Warnings:        nonNilStrings(warns),
			SourceSQL:       strings.Join(schemaops.EmitCreateTable(translated, emitOpts).Statements, ";\n"),
			TargetSQL:       strings.Join(schemaops.EmitCreateTable(dstTS, emitOpts).Statements, ";\n"),
		})
	}

	// 2) 仅目标库存在的表（默认标记 destructive 且不自动勾选，防误删生产表）
	extraDstNames := make([]string, 0)
	for k, ts := range dstTables {
		if _, ok := srcTables[k]; !ok {
			extraDstNames = append(extraDstNames, ts.Name)
		}
	}
	sort.Strings(extraDstNames)
	for _, name := range extraDstNames {
		if !req.IncludeDrops {
			// 仍然展示在报告中以提供完整视野，仅勾选策略按 IncludeDrops 决定
		}
		tblRef := quoteTableForDialect(req.Target.Schema, name, dstSess.Dialect)
		dropStmt := fmt.Sprintf("DROP TABLE IF EXISTS %s", tblRef)
		items = append(items, SchemaDiffItem{
			ID:              "table:" + name,
			ObjectKind:      "table",
			Name:            name,
			Action:          ActionDrop,
			Risk:            RiskDestructive,
			DefaultSelected: req.IncludeDrops,
			Summary:         fmt.Sprintf("仅目标库存在多余表 %s（高危：删除将丢失该表数据）", name),
			Changes:         []string{fmt.Sprintf("删除多余表 %s", name)},
			Statements:      []string{dropStmt},
			Warnings:        []string{"删除表不可逆，请先确认已通过 .dbbak 备份数据"},
			TargetSQL:       strings.Join(schemaops.EmitCreateTable(dstTables[strings.ToLower(name)], emitOpts).Statements, ";\n"),
		})
	}

	// 3) 可选：视图比对（异构且 sqlglot-worker 可用时自动辅助转译）
	if req.IncludeViews {
		viewItems := s.compareViews(ctx, srcSess, dstSess, req, srcList, dstList, hetero, sgStatus)
		items = append(items, viewItems...)
	}

	// 4) 可选：函数 / 存储过程 / 触发器比对
	if req.IncludeRoutines {
		rtItems := s.compareRoutines(ctx, srcSess, dstSess, req, hetero)
		items = append(items, rtItems...)
	}

	// 汇总计数
	summary := SchemaCompareSummary{Total: len(items)}
	for _, it := range items {
		switch it.Action {
		case ActionCreate:
			summary.Create++
		case ActionAlter:
			summary.Alter++
		case ActionDrop:
			summary.Drop++
		case ActionIdentical:
			summary.Identical++
		}
	}

	return &SchemaCompareReport{
		SourceDialect: string(srcSess.Dialect),
		TargetDialect: string(dstSess.Dialect),
		Heterogeneous: hetero,
		SQLGlot:       sgStatus,
		Summary:       summary,
		Items:         items,
		DurationMs:    time.Since(start).Milliseconds(),
	}, nil
}

// ApplySchemaSync 第 2 步：按用户审核勾选的同步 DDL 语句顺序执行到目标库
func (s *Service) ApplySchemaSync(ctx context.Context, req SchemaSyncApplyRequest) (*SchemaSyncApplyResult, error) {
	start := time.Now()
	clean := make([]string, 0, len(req.Statements))
	for _, st := range req.Statements {
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(st), ";"))
		if trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return &SchemaSyncApplyResult{Errors: []string{}}, nil
	}

	dstSess, closeDst, err := s.openEphemeral(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	defer closeDst()

	res := &SchemaSyncApplyResult{Errors: []string{}}
	execErr := s.sessions.WithConn(ctx, dstSess.SessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for idx, st := range clean {
			if _, e := conn.ExecPlain(ctx, st); e != nil {
				res.FailedCount++
				res.Errors = append(res.Errors, fmt.Sprintf("语句 #%d 失败: %v\nSQL: %s", idx+1, e, st))
				if req.StopOnErr {
					return e
				}
			} else {
				res.ExecutedCount++
			}
		}
		return nil
	})
	res.DurationMs = time.Since(start).Milliseconds()
	if execErr != nil && req.StopOnErr && res.ExecutedCount == 0 {
		return res, core.NewError(core.CodeDBServer, res.Errors[0], execErr)
	}
	return res, nil
}

func (s *Service) compareViews(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	req SchemaCompareRequest,
	srcList, dstList []catalog.TableSummary,
	hetero bool,
	sgStatus SQLGlotStatus,
) []SchemaDiffItem {
	srcViews := make(map[string]catalog.TableSummary)
	dstViews := make(map[string]catalog.TableSummary)
	for _, v := range srcList {
		if v.Kind == catalog.KindView || v.Kind == catalog.KindMView {
			srcViews[strings.ToLower(v.Name)] = v
		}
	}
	for _, v := range dstList {
		if v.Kind == catalog.KindView || v.Kind == catalog.KindMView {
			dstViews[strings.ToLower(v.Name)] = v
		}
	}

	out := make([]SchemaDiffItem, 0)
	names := make([]string, 0, len(srcViews))
	for _, v := range srcViews {
		names = append(names, v.Name)
	}
	sort.Strings(names)

	for _, name := range names {
		sv := srcViews[strings.ToLower(name)]
		kind := catalog.ObjectView
		if sv.Kind == catalog.KindMView {
			kind = catalog.ObjectMView
		}
		srcSQL, _ := s.catalog.GetObjectSource(ctx, srcSess.SessionID, kind, req.Source.Schema, sv.Name)
		dv, exists := dstViews[strings.ToLower(name)]
		var dstSQL string
		if exists {
			dstSQL, _ = s.catalog.GetObjectSource(ctx, dstSess.SessionID, kind, req.Target.Schema, dv.Name)
		}

		if exists && normalizeSQLForDiff(srcSQL) == normalizeSQLForDiff(dstSQL) {
			out = append(out, SchemaDiffItem{
				ID:         "view:" + sv.Name,
				ObjectKind: string(sv.Kind),
				Name:       sv.Name,
				Action:     ActionIdentical,
				Risk:       RiskSafe,
				Summary:    "视图定义一致",
				Changes:    []string{},
				Statements: []string{},
				Warnings:   []string{},
				SourceSQL:  srcSQL,
				TargetSQL:  dstSQL,
			})
			continue
		}

		candidateSQL := srcSQL
		transpiledBy := ""
		var warns []string
		if hetero && req.UseSQLGlot && sgStatus.Available && strings.TrimSpace(srcSQL) != "" {
			if tr, ok, err := s.sqlglot.Transpile(ctx, srcSQL, srcSess.Dialect, dstSess.Dialect); err == nil && ok {
				candidateSQL = tr
				transpiledBy = "sqlglot-worker"
				warns = append(warns, "已由 sqlglot-worker 辅助转译异构视图 DDL，请在应用前复核函数与标识符")
			} else if err != nil {
				warns = append(warns, "sqlglot-worker 转译未成功，已回退原视图 SQL: "+err.Error())
			}
		} else if hetero {
			warns = append(warns, "异构视图 DDL 可能含源方言函数，应用前请人工核对（或启用 sqlglot-worker 插件）")
		}

		stmts := []string{}
		if exists {
			tblRef := quoteTableForDialect(req.Target.Schema, sv.Name, dstSess.Dialect)
			stmts = append(stmts, "DROP VIEW IF EXISTS "+tblRef)
		}
		if strings.TrimSpace(candidateSQL) != "" {
			stmts = append(stmts, strings.TrimSpace(candidateSQL))
		}

		act := ActionCreate
		sum := fmt.Sprintf("目标库缺失视图 %s", sv.Name)
		if exists {
			act = ActionAlter
			sum = fmt.Sprintf("视图 %s 定义存在差异，将先删后重建", sv.Name)
		}
		out = append(out, SchemaDiffItem{
			ID:              "view:" + sv.Name,
			ObjectKind:      string(sv.Kind),
			Name:            sv.Name,
			Action:          act,
			Risk:            RiskSafe,
			DefaultSelected: !hetero,
			Summary:         sum,
			Changes:         []string{sum},
			Statements:      stmts,
			Warnings:        nonNilStrings(warns),
			SourceSQL:       srcSQL,
			TargetSQL:       dstSQL,
			TranspiledBy:    transpiledBy,
		})
	}

	// 仅目标库存在的视图
	for k, dv := range dstViews {
		if _, ok := srcViews[k]; ok {
			continue
		}
		tblRef := quoteTableForDialect(req.Target.Schema, dv.Name, dstSess.Dialect)
		out = append(out, SchemaDiffItem{
			ID:              "view:" + dv.Name,
			ObjectKind:      string(dv.Kind),
			Name:            dv.Name,
			Action:          ActionDrop,
			Risk:            RiskDestructive,
			DefaultSelected: false,
			Summary:         fmt.Sprintf("仅目标库存在多余视图 %s", dv.Name),
			Changes:         []string{fmt.Sprintf("删除视图 %s", dv.Name)},
			Statements:      []string{"DROP VIEW IF EXISTS " + tblRef},
			Warnings:        []string{"删除视图前请确认无下游依赖"},
		})
	}
	return out
}

func (s *Service) compareRoutines(
	ctx context.Context,
	srcSess, dstSess session.OpenResult,
	req SchemaCompareRequest,
	hetero bool,
) []SchemaDiffItem {
	srcList, _ := s.catalog.ListRoutines(ctx, srcSess.SessionID, req.Source.Schema)
	dstList, _ := s.catalog.ListRoutines(ctx, dstSess.SessionID, req.Target.Schema)

	dstMap := make(map[string]catalog.RoutineInfo, len(dstList))
	for _, r := range dstList {
		dstMap[strings.ToLower(string(r.Kind)+":"+r.Name)] = r
	}
	srcSeen := make(map[string]bool, len(srcList))

	out := make([]SchemaDiffItem, 0)
	for _, sr := range srcList {
		k := strings.ToLower(string(sr.Kind) + ":" + sr.Name)
		srcSeen[k] = true
		objKind := routineObjectKind(sr.Kind)
		srcSQL, _ := s.catalog.GetObjectSource(ctx, srcSess.SessionID, objKind, req.Source.Schema, sr.Name)
		_, exists := dstMap[k]
		var dstSQL string
		if exists {
			dstSQL, _ = s.catalog.GetObjectSource(ctx, dstSess.SessionID, objKind, req.Target.Schema, sr.Name)
		}

		if exists && normalizeSQLForDiff(srcSQL) == normalizeSQLForDiff(dstSQL) {
			out = append(out, SchemaDiffItem{
				ID:         k,
				ObjectKind: string(sr.Kind),
				Name:       sr.Name,
				Action:     ActionIdentical,
				Risk:       RiskSafe,
				Summary:    "程序体源码一致",
				Changes:    []string{},
				Statements: []string{},
				Warnings:   []string{},
				SourceSQL:  srcSQL,
				TargetSQL:  dstSQL,
			})
			continue
		}

		act := ActionCreate
		sum := fmt.Sprintf("目标库缺失 %s %s", sr.Kind, sr.Name)
		if exists {
			act = ActionAlter
			sum = fmt.Sprintf("%s %s 定义存在差异", sr.Kind, sr.Name)
		}
		var warns []string
		if hetero {
			warns = append(warns, "异构存储过程/函数/触发器需结合 Phase 8 AI 程序体转换或人工重写后再执行")
		}
		stmts := []string{}
		if !hetero && strings.TrimSpace(srcSQL) != "" {
			stmts = append(stmts, strings.TrimSpace(srcSQL))
		}
		out = append(out, SchemaDiffItem{
			ID:              k,
			ObjectKind:      string(sr.Kind),
			Name:            sr.Name,
			Action:          act,
			Risk:            RiskSafe,
			DefaultSelected: !hetero && len(stmts) > 0,
			Summary:         sum,
			Changes:         []string{sum},
			Statements:      stmts,
			Warnings:        nonNilStrings(warns),
			SourceSQL:       srcSQL,
			TargetSQL:       dstSQL,
		})
	}
	return out
}

func routineObjectKind(k catalog.RoutineKind) catalog.ObjectKind {
	switch k {
	case catalog.KindProcedure:
		return catalog.ObjectProcedure
	case catalog.KindTrigger:
		return catalog.ObjectTrigger
	default:
		return catalog.ObjectFunction
	}
}

// summarizeTableChanges 对齐两张同方言目标表结构模型，输出人类可读的细粒度变更清单与高危标记
func summarizeTableChanges(before, after catalog.TableSchema, dstDialect core.DialectId) (changes []string, destructive bool) {
	beforeCols := make(map[string]catalog.ColumnDef, len(before.Columns))
	for _, c := range before.Columns {
		beforeCols[strings.ToLower(c.Name)] = c
	}
	afterCols := make(map[string]catalog.ColumnDef, len(after.Columns))
	for _, c := range after.Columns {
		afterCols[strings.ToLower(c.Name)] = c
	}

	for _, ac := range after.Columns {
		bc, ok := beforeCols[strings.ToLower(ac.Name)]
		if !ok {
			changes = append(changes, fmt.Sprintf("新增列 %s (%s)", ac.Name, ac.DataType))
			continue
		}
		var diffs []string
		if normalizeColumnTypeForCompare(bc.DataType, dstDialect) != normalizeColumnTypeForCompare(ac.DataType, dstDialect) {
			diffs = append(diffs, fmt.Sprintf("类型 %s → %s", bc.DataType, ac.DataType))
		}
		if bc.Nullable != ac.Nullable {
			diffs = append(diffs, fmt.Sprintf("可空 %v → %v", bc.Nullable, ac.Nullable))
		}
		if normalizeDefaultForCompare(bc.DefaultExpr) != normalizeDefaultForCompare(ac.DefaultExpr) {
			diffs = append(diffs, fmt.Sprintf("默认值 %s → %s", ptrText(bc.DefaultExpr), ptrText(ac.DefaultExpr)))
		}
		if strings.TrimSpace(bc.Comment) != strings.TrimSpace(ac.Comment) && dstDialect.Family() != core.FamilySQLite {
			diffs = append(diffs, "列注释变更")
		}
		if len(diffs) > 0 {
			changes = append(changes, fmt.Sprintf("修改列 %s：%s", ac.Name, strings.Join(diffs, "，")))
		}
	}

	for _, bc := range before.Columns {
		if _, ok := afterCols[strings.ToLower(bc.Name)]; !ok {
			changes = append(changes, fmt.Sprintf("删除列 %s（高危：将丢失该列数据）", bc.Name))
			destructive = true
		}
	}

	// 主键变化
	if !equalFoldSlice(before.PrimaryKey, after.PrimaryKey) {
		changes = append(changes, fmt.Sprintf("主键变更 (%s) → (%s)", strings.Join(before.PrimaryKey, ","), strings.Join(after.PrimaryKey, ",")))
	}

	// 非主键索引变化
	bIdx := indexMapBySig(before.Indexes)
	aIdx := indexMapBySig(after.Indexes)
	for sig, idx := range aIdx {
		if _, ok := bIdx[sig]; !ok {
			changes = append(changes, fmt.Sprintf("新增索引 %s (%s)", idx.Name, strings.Join(idx.Columns, ",")))
		}
	}
	for sig, idx := range bIdx {
		if _, ok := aIdx[sig]; !ok {
			changes = append(changes, fmt.Sprintf("删除索引 %s (%s)", idx.Name, strings.Join(idx.Columns, ",")))
		}
	}

	// 外键变化
	bFK := fkMapBySig(before.ForeignKeys)
	aFK := fkMapBySig(after.ForeignKeys)
	for sig, fk := range aFK {
		if _, ok := bFK[sig]; !ok {
			changes = append(changes, fmt.Sprintf("新增外键 (%s) → %s(%s)", strings.Join(fk.Columns, ","), fk.RefTable, strings.Join(fk.RefColumns, ",")))
		}
	}
	for sig, fk := range bFK {
		if _, ok := aFK[sig]; !ok {
			changes = append(changes, fmt.Sprintf("删除外键 (%s) → %s(%s)", strings.Join(fk.Columns, ","), fk.RefTable, strings.Join(fk.RefColumns, ",")))
		}
	}

	return changes, destructive
}

func normalizeColumnTypeForCompare(raw string, d core.DialectId) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Join(strings.Fields(s), " ")
	switch d.Family() {
	case core.FamilyPGLike:
		s = strings.ReplaceAll(s, "character varying", "varchar")
		s = strings.ReplaceAll(s, "int4", "integer")
		s = strings.ReplaceAll(s, "int8", "bigint")
		s = strings.ReplaceAll(s, "int2", "smallint")
		s = strings.ReplaceAll(s, "bool", "boolean")
		if s == "booleanlean" {
			s = "boolean"
		}
		if strings.HasPrefix(s, "timestamp without time zone") {
			s = "timestamp"
		}
	case core.FamilyMySQLLike:
		if s == "int(11)" || s == "integer" {
			s = "int"
		}
		if s == "bigint(20)" {
			s = "bigint"
		}
		if s == "bool" || s == "boolean" {
			s = "tinyint(1)"
		}
	case core.FamilySQLite:
		if s == "int" || s == "bigint" || s == "smallint" || s == "tinyint" {
			s = "integer"
		}
		if strings.HasPrefix(s, "varchar") || strings.HasPrefix(s, "nvarchar") || strings.HasPrefix(s, "char") {
			s = "text"
		}
	}
	return s
}

func normalizeDefaultForCompare(p *string) string {
	if p == nil {
		return ""
	}
	s := strings.TrimSpace(*p)
	if strings.EqualFold(s, "NULL") {
		return ""
	}
	return s
}

func ptrText(p *string) string {
	if p == nil || strings.TrimSpace(*p) == "" {
		return "无"
	}
	return *p
}

func equalFoldSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func indexMapBySig(list []catalog.IndexDef) map[string]catalog.IndexDef {
	m := make(map[string]catalog.IndexDef)
	for _, idx := range list {
		if idx.Primary || strings.HasPrefix(strings.ToLower(idx.Name), "sqlite_autoindex_") {
			continue
		}
		cols := make([]string, len(idx.Columns))
		for i, c := range idx.Columns {
			cols[i] = strings.ToLower(c)
		}
		sig := fmt.Sprintf("%v|%s", idx.Unique, strings.Join(cols, ","))
		m[sig] = idx
	}
	return m
}

func fkMapBySig(list []catalog.ForeignKeyDef) map[string]catalog.ForeignKeyDef {
	m := make(map[string]catalog.ForeignKeyDef)
	for _, fk := range list {
		cols := strings.ToLower(strings.Join(fk.Columns, ","))
		refCols := strings.ToLower(strings.Join(fk.RefColumns, ","))
		sig := fmt.Sprintf("%s->%s(%s)", cols, strings.ToLower(fk.RefTable), refCols)
		m[sig] = fk
	}
	return m
}

func normalizeSQLForDiff(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimSpace(s), ";")), " "))
}

func quoteTableForDialect(schema, table string, d core.DialectId) string {
	// 机器执行的内部表引用强制加引号，彻底免疫各方言保留字与特殊字符
	if d.Family() == core.FamilySQLite {
		return dialect.QuoteIdent(table, d, core.QuoteAlways)
	}
	return dialect.QuoteQualified(schema, table, "", d, core.QuoteAlways)
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
