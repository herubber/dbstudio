package schemaops

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// ApplyDDLResult DDL 批量执行结果
type ApplyDDLResult struct {
	ExecutedCount int                 `json:"executed_count"`
	Statements    []string            `json:"statements" nullable:"false"`
	Tx            *session.TxSnapshot `json:"tx,omitempty"`
}

// SQLPlanNode 归一化执行计划节点（与 internal/dba.PlanNode 对齐，通过函数注入解耦循环依赖）
type SQLPlanNode struct {
	ID            string        `json:"id"`
	Operation     string        `json:"operation"`
	Relation      string        `json:"relation,omitempty"`
	IndexName     string        `json:"index_name,omitempty"`
	Cost          float64       `json:"cost"`
	CostPct       float64       `json:"cost_pct"`
	ActualTimeMs  float64       `json:"actual_time_ms"`
	TimePct       float64       `json:"time_pct"`
	EstimatedRows int64         `json:"estimated_rows"`
	ActualRows    int64         `json:"actual_rows"`
	Filter        string        `json:"filter,omitempty"`
	Extra         string        `json:"extra,omitempty"`
	RiskLevel     string        `json:"risk_level,omitempty"`
	Children      []SQLPlanNode `json:"children" nullable:"false"`
}

// SQLExplainFunc 执行计划回调函数（返回归一化执行计划根节点、方言标识、告警及错误）
type SQLExplainFunc func(ctx context.Context, connID, database, sqlText string, analyze bool, timeoutMs int) (root *SQLPlanNode, dialect string, warnings []string, err error)

// Service 统一表设计、对象运维、ER 图与数据字典编排服务
type Service struct {
	sessions  *session.Manager
	catalog   *catalog.Service
	completer *query.Completer
	store     *storage.Store
	drivers   *driver.Registry
	explainer SQLExplainFunc
}

func NewService(sessions *session.Manager, cat *catalog.Service, completer *query.Completer) *Service {
	return &Service{
		sessions:  sessions,
		catalog:   cat,
		completer: completer,
	}
}

// SetStore 注入本地加密配置仓库，供语义 ER 图编排、修订历史与漂移巡检复用
func (s *Service) SetStore(st *storage.Store) {
	s.store = st
}

// SetDrivers 注入驱动注册表，供事务回滚沙盒验算、迁移 SQL 预检与场景行级 Diff 录制复用
func (s *Service) SetDrivers(reg *driver.Registry) {
	s.drivers = reg
}

// SetSQLExplainer 注入只读执行计划适配器，供 SQL 路径叠加 ER 图可视化复用
func (s *Service) SetSQLExplainer(fn SQLExplainFunc) {
	s.explainer = fn
}

func (s *Service) resolveEmitOptions(ctx context.Context, sessionID string, quoteMode core.QuoteMode) (EmitOptions, string, error) {
	var dial core.DialectId
	var dbName string
	for _, snap := range s.sessions.ListSessions() {
		if snap.SessionID == sessionID {
			dial = snap.Dialect
			dbName = snap.Database
			break
		}
	}
	if dial == "" {
		return EmitOptions{}, "", core.NewError(core.CodeNotFound, "会话不存在: "+sessionID, nil)
	}
	opts := EmitOptions{
		Dialect:   dial,
		QuoteMode: quoteMode,
	}
	// PG 系探测 server_version_num 以精准区分 PG 9.6 SERIAL 降级 vs PG 10+ IDENTITY
	if dial.Family() == core.FamilyPGLike {
		_ = s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, _ session.SessionSummary) error {
			cur, err := conn.Query(ctx, "SELECT current_setting('server_version_num')")
			if err != nil {
				return nil
			}
			defer func() { _ = cur.Close() }()
			if rows, _, err := cur.NextChunk(ctx, 1); err == nil && len(rows) > 0 && len(rows[0]) > 0 {
				raw := strings.TrimSpace(rows[0][0].Str)
				if n, parseErr := strconv.Atoi(raw); parseErr == nil {
					opts.ServerVersionNum = n
				}
			}
			return nil
		})
	}
	return opts, dbName, nil
}

// PreviewTableDesign 生成新建表或修改已有表的权威 DDL 预览计划（零写副作用）
func (s *Service) PreviewTableDesign(
	ctx context.Context,
	sessionID string,
	mode string, // "create" | "alter"
	originalSchema string,
	originalTable string,
	desired catalog.TableSchema,
	quoteMode core.QuoteMode,
) (DDLPlan, error) {
	if strings.TrimSpace(desired.Name) == "" {
		return DDLPlan{}, core.NewError(core.CodeBadRequest, "表名不能为空", nil)
	}
	isPartChild := desired.Partition != nil && strings.EqualFold(strings.TrimSpace(desired.Partition.Mode), "child")
	if isPartChild {
		if strings.TrimSpace(desired.Partition.ParentTable) == "" {
			return DDLPlan{}, core.NewError(core.CodeBadRequest, "分区子表必须指定父分区表", nil)
		}
	} else if len(desired.Columns) == 0 {
		return DDLPlan{}, core.NewError(core.CodeBadRequest, "表至少需要定义一列", nil)
	}
	opts, _, err := s.resolveEmitOptions(ctx, sessionID, quoteMode)
	if err != nil {
		return DDLPlan{}, err
	}

	if strings.EqualFold(mode, "create") || strings.TrimSpace(originalTable) == "" {
		return EmitCreateTable(desired, opts), nil
	}

	before, err := s.catalog.IntrospectTable(ctx, sessionID, originalSchema, originalTable)
	if err != nil {
		return DDLPlan{}, err
	}
	return EmitAlterTable(*before, desired, opts), nil
}

// ApplyDDLStatements 顺序执行一组 DDL 语句，并自动失效该会话的智能补全元数据缓存
func (s *Service) ApplyDDLStatements(ctx context.Context, sessionID string, statements []string) (ApplyDDLResult, error) {
	clean := make([]string, 0, len(statements))
	for _, st := range statements {
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(st), ";"))
		if trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return ApplyDDLResult{Statements: []string{}}, nil
	}

	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, sess session.SessionSummary) error {
		// PG / KingbaseES 内核严禁在显式事务块内执行 CREATE/DROP INDEX CONCURRENTLY（否则直报 SQLState 25001）
		if sess.Tx.State != session.TxIdle || !sess.Tx.Autocommit {
			for _, st := range clean {
				upper := strings.ToUpper(strings.Join(strings.Fields(st), " "))
				if strings.Contains(upper, "INDEX CONCURRENTLY") {
					return core.NewError(
						core.CodeBadRequest,
						"当前会话处于未提交事务中，PostgreSQL/KingbaseES 禁止在事务块内执行 CREATE/DROP INDEX CONCURRENTLY，请先提交或回滚事务后再执行",
						nil,
					)
				}
			}
		}
		// SQLite 整表重建安全事务封装：PRAGMA foreign_keys 必须在事务外执行，中间建表/导数/删旧/重命名包裹在 BEGIN IMMEDIATE ... COMMIT
		if isSQLiteRebuildScript(clean) {
			return execSQLiteRebuildSafely(ctx, conn, clean)
		}
		for idx, st := range clean {
			if _, execErr := conn.ExecPlain(ctx, st); execErr != nil {
				return wrapDDLExecError(idx+1, st, execErr)
			}
		}
		return nil
	})
	if err != nil {
		return ApplyDDLResult{}, err
	}

	if s.completer != nil {
		s.completer.InvalidateSession(sessionID)
	}

	var txSnap *session.TxSnapshot
	for _, snap := range s.sessions.ListSessions() {
		if snap.SessionID == sessionID {
			cp := snap.Tx
			txSnap = &cp
			break
		}
	}
	return ApplyDDLResult{
		ExecutedCount: len(clean),
		Statements:    clean,
		Tx:            txSnap,
	}, nil
}

// QuickTableSQL 按真实表结构生成 SELECT / INSERT / UPDATE / DELETE / CREATE 模板
func (s *Service) QuickTableSQL(ctx context.Context, sessionID, schema, table, templateKind string) (string, error) {
	opts, _, err := s.resolveEmitOptions(ctx, sessionID, core.QuoteAuto)
	if err != nil {
		return "", err
	}
	ts, err := s.catalog.IntrospectTable(ctx, sessionID, schema, table)
	if err != nil {
		return "", err
	}
	return EmitTableQuickSQL(*ts, templateKind, opts), nil
}

// PreviewObjectOp 生成库/模式/表/视图/例程运维操作的预览 DDL
func (s *Service) PreviewObjectOp(
	ctx context.Context,
	sessionID string,
	action string,
	kind catalog.ObjectKind,
	schema string,
	name string,
	newName string,
	charset string,
	collation string,
	cascade bool,
) (DDLPlan, error) {
	opts, _, err := s.resolveEmitOptions(ctx, sessionID, core.QuoteAuto)
	if err != nil {
		return DDLPlan{}, err
	}
	plan := DDLPlan{Statements: []string{}, Warnings: []string{}}

	switch strings.ToLower(action) {
	case "create_database":
		if strings.TrimSpace(name) == "" {
			return plan, core.NewError(core.CodeBadRequest, "数据库名不能为空", nil)
		}
		switch opts.Dialect {
		case core.DialectSQLite:
			e := core.NewError(core.CodeUnsupported, "SQLite 不支持在线执行 CREATE DATABASE", nil)
			e.Hint = "SQLite 单文件即单库，请直接通过新建/编辑连接指定目标 file_path 后建表"
			return plan, e
		case core.DialectOracle, core.DialectOceanBaseOracle:
			e := core.NewError(core.CodeUnsupported, fmt.Sprintf("%s 不支持通过普通连接在线执行 CREATE DATABASE", opts.Dialect), nil)
			e.Hint = "Oracle 架构下通常按用户/模式隔离业务对象，请先由 DBA 准备 PDB/User，再在对应模式下建表"
			return plan, e
		case core.DialectDM:
			e := core.NewError(core.CodeUnsupported, "达梦 DM8 不支持在线执行 CREATE DATABASE", nil)
			e.Hint = "达梦实例下请改用 create_schema 创建新模式来隔离业务库表"
			return plan, e
		}
		plan.Statements = EmitCreateDatabase(name, charset, collation, opts)
	case "drop_database":
		plan.Statements = EmitDropDatabase(name, opts)
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("高危操作：将永久删除整个数据库 %q 及其中全部数据", name))
	case "create_schema":
		if strings.TrimSpace(name) == "" {
			return plan, core.NewError(core.CodeBadRequest, "模式名不能为空", nil)
		}
		switch opts.Dialect {
		case core.DialectSQLite:
			e := core.NewError(core.CodeUnsupported, "SQLite 不支持 CREATE SCHEMA", nil)
			e.Hint = "SQLite 无需创建 Schema，直接建表即可"
			return plan, e
		case core.DialectOracle, core.DialectOceanBaseOracle:
			e := core.NewError(core.CodeUnsupported, fmt.Sprintf("%s 不支持独立的 CREATE SCHEMA 语法", opts.Dialect), nil)
			e.Hint = "Oracle 中 Schema 与数据库用户一一对应，请使用 CREATE USER 并授权（或使用已有用户模式）"
			return plan, e
		}
		plan.Statements = EmitCreateSchema(name, opts)
		if opts.Dialect.Family() == core.FamilyMySQLLike {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("MySQL 族中 SCHEMA 等价于 DATABASE，创建成功后后续建表与自省请将 %q 作为 database 参数传入", name))
		}
	case "drop_schema":
		plan.Statements = EmitDropSchema(name, cascade, opts)
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("高危操作：将删除模式 %q", name))
	case "rename_table":
		if strings.TrimSpace(newName) == "" {
			return plan, core.NewError(core.CodeBadRequest, "新表名不能为空", nil)
		}
		plan.Statements = EmitRenameTable(schema, name, newName, opts)
	case "truncate_table":
		plan.Statements = EmitTruncateTable(schema, name, opts)
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("高危操作：将清空表 %q 内的全部数据行", name))
	case "duplicate_table_structure":
		if strings.TrimSpace(newName) == "" {
			return plan, core.NewError(core.CodeBadRequest, "目标新表名不能为空", nil)
		}
		ts, err := s.catalog.IntrospectTable(ctx, sessionID, schema, name)
		if err != nil {
			return plan, err
		}
		cp := *ts
		cp.Name = newName
		// 复制分区主表结构时清空原表的具体子分区列表，避免与原表子分区重名冲突
		if cp.Partition != nil {
			partCopy := *cp.Partition
			partCopy.Partitions = nil
			cp.Partition = &partCopy
		}
		// 调整复制表的二级索引名称，避免同库/同模式索引重名报错
		newIdxs := make([]catalog.IndexDef, 0, len(cp.Indexes))
		for i, idx := range cp.Indexes {
			if idx.Primary {
				continue
			}
			idxCopy := idx
			idxCopy.Name = fmt.Sprintf("idx_%s_%d", newName, i+1)
			newIdxs = append(newIdxs, idxCopy)
		}
		cp.Indexes = newIdxs
		plan = EmitCreateTable(cp, opts)
	case "drop_object":
		plan.Statements = EmitDropObject(kind, schema, name, opts)
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("高危操作：将永久删除 %s %q", kind, name))
	default:
		return plan, core.NewError(core.CodeBadRequest, "不支持的运维动作: "+action, nil)
	}
	return plan, nil
}

// GetERDiagram 批量自省指定模式下全部物理表并构建 ER 关系图
func (s *Service) GetERDiagram(ctx context.Context, sessionID, schema string, tablesFilter []string) (ERDiagram, error) {
	_, dbName, err := s.resolveEmitOptions(ctx, sessionID, core.QuoteAuto)
	if err != nil {
		return ERDiagram{}, err
	}
	schemas, truncated, err := s.introspectBatchWithMeta(ctx, sessionID, schema, tablesFilter, 120)
	if err != nil {
		return ERDiagram{}, err
	}
	diag := BuildERDiagram(dbName, schema, schemas)
	diag.TruncatedTables = truncated
	return diag, nil
}

// ExportDictionary 批量自省并生成 Markdown / 离线 HTML / 原生 Excel (.xlsx) / Word (.docx) 数据字典
func (s *Service) ExportDictionary(ctx context.Context, sessionID, schema, format string, tablesFilter []string) (DictionaryResult, error) {
	return s.ExportDictionaryWithOptions(ctx, sessionID, ExportDictionaryOptions{
		Schema: schema,
		Format: format,
		Tables: tablesFilter,
	})
}

// ExportDictionaryWithOptions 批量自省并导出多格式数据字典（支持本地落盘与截断告警，供 REST 与 MCP 共用）
func (s *Service) ExportDictionaryWithOptions(ctx context.Context, sessionID string, opts ExportDictionaryOptions) (DictionaryResult, error) {
	emitOpts, dbName, err := s.resolveEmitOptions(ctx, sessionID, core.QuoteAuto)
	if err != nil {
		return DictionaryResult{}, err
	}
	schemas, truncated, err := s.introspectBatchWithMeta(ctx, sessionID, opts.Schema, opts.Tables, 200)
	if err != nil {
		return DictionaryResult{}, err
	}
	if opts.Dialect == "" {
		opts.Dialect = emitOpts.Dialect
	}
	res, err := RenderDictionaryBundle(dbName, opts.Schema, schemas, opts)
	if err != nil {
		return DictionaryResult{}, err
	}
	if truncated > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("当前模式下物理表超过单次导出上限 200 张，已按前 200 张导出（另有 %d 张未包含；可通过 tables 指定目标表分批导出）", truncated))
	}
	return res, nil
}

func (s *Service) introspectBatch(ctx context.Context, sessionID, schema string, filter []string, maxTables int) ([]catalog.TableSchema, error) {
	out, _, err := s.introspectBatchWithMeta(ctx, sessionID, schema, filter, maxTables)
	return out, err
}

func (s *Service) introspectBatchWithMeta(ctx context.Context, sessionID, schema string, filter []string, maxTables int) ([]catalog.TableSchema, int, error) {
	targetNames := filter
	if len(targetNames) == 0 {
		summaries, err := s.catalog.ListTables(ctx, sessionID, schema)
		if err != nil {
			return nil, 0, err
		}
		targetNames = make([]string, 0, len(summaries))
		for _, t := range summaries {
			// 默认整模式批量加载 ER 图与数据字典时，跳过 PARTITION OF 子分区表，避免按月/按日分表刷屏画布
			if t.Kind == catalog.KindTable && strings.TrimSpace(t.ParentTable) == "" {
				targetNames = append(targetNames, t.Name)
			}
		}
	}
	truncated := 0
	if len(targetNames) > maxTables {
		truncated = len(targetNames) - maxTables
		targetNames = targetNames[:maxTables]
	}

	out, err := s.catalog.IntrospectTablesBatch(ctx, sessionID, schema, targetNames)
	if err != nil {
		return nil, truncated, err
	}
	return out, truncated, nil
}

func isSQLiteRebuildScript(stmts []string) bool {
	if len(stmts) < 3 {
		return false
	}
	first := strings.ToUpper(strings.TrimSpace(stmts[0]))
	last := strings.ToUpper(strings.TrimSpace(stmts[len(stmts)-1]))
	return strings.HasPrefix(first, "PRAGMA FOREIGN_KEYS") && strings.Contains(first, "OFF") &&
		strings.HasPrefix(last, "PRAGMA FOREIGN_KEYS") && strings.Contains(last, "ON")
}

// execSQLiteRebuildSafely 遵循 SQLite 规范：PRAGMA foreign_keys 在事务外切换，中间整表重建步骤原子化包裹在 BEGIN IMMEDIATE ... COMMIT 中
func execSQLiteRebuildSafely(ctx context.Context, conn driver.Conn, stmts []string) error {
	if _, err := conn.ExecPlain(ctx, stmts[0]); err != nil {
		return wrapDDLExecError(1, stmts[0], err)
	}
	defer func() {
		_, _ = conn.ExecPlain(context.Background(), stmts[len(stmts)-1])
	}()
	if _, err := conn.ExecPlain(ctx, "BEGIN IMMEDIATE"); err != nil {
		return wrapDDLExecError(1, "BEGIN IMMEDIATE", err)
	}
	for i := 1; i < len(stmts)-1; i++ {
		if _, err := conn.ExecPlain(ctx, stmts[i]); err != nil {
			_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
			return wrapDDLExecError(i+1, stmts[i], err)
		}
	}
	if _, err := conn.ExecPlain(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecPlain(context.Background(), "ROLLBACK")
		return wrapDDLExecError(len(stmts)-1, "COMMIT", err)
	}
	return nil
}

// wrapDDLExecError 保留底层驱动解析出的全部 *core.DbError 诊断字段（SQLState/VendorCode/Detail/Hint/Line/Constraint），避免外层空壳遮蔽
func wrapDDLExecError(index int, stmt string, cause error) error {
	var inner *core.DbError
	if errors.As(cause, &inner) && inner != nil {
		cp := *inner
		cp.Message = fmt.Sprintf("第 %d 条 DDL 执行失败: %s", index, inner.Message)
		if cp.Where == "" && stmt != "" {
			cp.Where = stmt
		}
		cp.Cause = cause
		return &cp
	}
	e := core.NewError(core.CodeDBServer, fmt.Sprintf("第 %d 条 DDL 执行失败: %v", index, cause), cause)
	e.Where = stmt
	return e
}
