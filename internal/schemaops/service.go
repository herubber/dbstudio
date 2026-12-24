package schemaops

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/session"
)

// ApplyDDLResult DDL 批量执行结果
type ApplyDDLResult struct {
	ExecutedCount int                 `json:"executed_count"`
	Statements    []string            `json:"statements" nullable:"false"`
	Tx            *session.TxSnapshot `json:"tx,omitempty"`
}

// Service 统一表设计、对象运维、ER 图与数据字典编排服务
type Service struct {
	sessions  *session.Manager
	catalog   *catalog.Service
	completer *query.Completer
}

func NewService(sessions *session.Manager, cat *catalog.Service, completer *query.Completer) *Service {
	return &Service{
		sessions:  sessions,
		catalog:   cat,
		completer: completer,
	}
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

	err := s.sessions.WithConn(ctx, sessionID, func(conn driver.Conn, _ session.SessionSummary) error {
		for idx, st := range clean {
			if _, execErr := conn.ExecPlain(ctx, st); execErr != nil {
				return core.NewError(
					core.CodeDBServer,
					fmt.Sprintf("第 %d 条 DDL 执行失败: %v", idx+1, execErr),
					execErr,
				)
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
		plan.Statements = EmitCreateDatabase(name, charset, collation, opts)
	case "drop_database":
		plan.Statements = EmitDropDatabase(name, opts)
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("高危操作：将永久删除整个数据库 %q 及其中全部数据", name))
	case "create_schema":
		if strings.TrimSpace(name) == "" {
			return plan, core.NewError(core.CodeBadRequest, "模式名不能为空", nil)
		}
		plan.Statements = EmitCreateSchema(name, opts)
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
	schemas, err := s.introspectBatch(ctx, sessionID, schema, tablesFilter, 120)
	if err != nil {
		return ERDiagram{}, err
	}
	return BuildERDiagram(dbName, schema, schemas), nil
}

// ExportDictionary 批量自省并生成 Markdown 或离线 HTML 数据字典
func (s *Service) ExportDictionary(ctx context.Context, sessionID, schema, format string, tablesFilter []string) (DictionaryResult, error) {
	_, dbName, err := s.resolveEmitOptions(ctx, sessionID, core.QuoteAuto)
	if err != nil {
		return DictionaryResult{}, err
	}
	schemas, err := s.introspectBatch(ctx, sessionID, schema, tablesFilter, 200)
	if err != nil {
		return DictionaryResult{}, err
	}
	baseName := dbName
	if baseName == "" {
		baseName = "database"
	}
	if schema != "" {
		baseName += "_" + schema
	}

	if strings.EqualFold(format, "html") {
		return DictionaryResult{
			Format:     "html",
			Filename:   baseName + "_dictionary.html",
			TableCount: len(schemas),
			Content:    RenderDictionaryHTML(dbName, schema, schemas),
		}, nil
	}
	return DictionaryResult{
		Format:     "markdown",
		Filename:   baseName + "_dictionary.md",
		TableCount: len(schemas),
		Content:    RenderDictionaryMarkdown(dbName, schema, schemas),
	}, nil
}

func (s *Service) introspectBatch(ctx context.Context, sessionID, schema string, filter []string, maxTables int) ([]catalog.TableSchema, error) {
	targetNames := filter
	if len(targetNames) == 0 {
		summaries, err := s.catalog.ListTables(ctx, sessionID, schema)
		if err != nil {
			return nil, err
		}
		targetNames = make([]string, 0, len(summaries))
		for _, t := range summaries {
			// 默认整模式批量加载 ER 图与数据字典时，跳过 PARTITION OF 子分区表，避免按月/按日分表刷屏画布
			if t.Kind == catalog.KindTable && strings.TrimSpace(t.ParentTable) == "" {
				targetNames = append(targetNames, t.Name)
			}
		}
	}
	if len(targetNames) > maxTables {
		targetNames = targetNames[:maxTables]
	}

	out := make([]catalog.TableSchema, 0, len(targetNames))
	for _, tbl := range targetNames {
		ts, err := s.catalog.IntrospectTable(ctx, sessionID, schema, tbl)
		if err != nil || ts == nil {
			continue
		}
		out = append(out, *ts)
	}
	return out, nil
}
