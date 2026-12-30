package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/routine"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

// listP0UnlockTools 返回按细粒度原子 Scope 裁剪的新增 5 个零底座 P0 高价值工具
func (s *Server) listP0UnlockTools(caps effectiveCapabilities) []Tool {
	tools := make([]Tool, 0, 5)

	if caps.DBRead {
		tools = append(tools, Tool{
			Name:        "search_sql_history",
			Description: "【只读诊断 · db:read】检索当前用户本人近期在 DBStudio 执行过的 SQL 历史记录（支持关键字、连接、方言、状态过滤）。策略令牌下仅返回当前令牌非 denied 连接的记录，命中 mask_sensitive 连接时自动对 SQL 字面量与报错做脱敏指纹处理。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"keyword":  map[string]any{"type": "string", "description": "可选：按 SQL 片段、连接名或库名关键字过滤"},
					"conn_id":  map[string]any{"type": "string", "description": "可选：仅检索指定连接 ID 的历史"},
					"database": map[string]any{"type": "string", "description": "可选：按数据库名过滤"},
					"dialect":  map[string]any{"type": "string", "description": "可选：按方言过滤（如 postgres / kingbase / mysql）"},
					"status":   map[string]any{"type": "string", "enum": []string{"", "ok", "error"}, "description": "可选：按执行状态过滤"},
					"limit":    map[string]any{"type": "integer", "description": "返回条数上限（默认 30，最大 100）"},
				},
			},
		})
	}

	if caps.SchemaMigrate && caps.HasWritableConn {
		tools = append(tools,
			Tool{
				Name:        "alter_table_schema",
				Description: "【正向结构演进 · schema:migrate · 零手拼 DDL】对已有表执行结构化增量演进（新增/修改/重命名/删除列、增删索引含 op_class/where_clause/concurrently/with_params、增删 CHECK 检查约束、增删外键、修改表注释）。内部自动自省现状后交由 47 方言权威 DdlEmitter 正向生成 DDL（原生支持 SQLite 事务内整表重建；不支持部分唯一索引的方言直接阻断防静默建全表唯一索引）。支持 dry_run=true 预览；涉及删列须同时满足令牌 allow_destructive=true 与参数 allow_destructive=true；目标 prod 库须传 confirm_prod_write=true。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":           map[string]any{"type": "string", "description": "目标写入连接 ID"},
						"database":          map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":            map[string]any{"type": "string", "description": "可选模式名"},
						"table":             map[string]any{"type": "string", "description": "待修改表名（必填）"},
						"table_comment":     map[string]any{"type": "string", "description": "可选：更新表注释"},
						"add_columns":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "可选：新增列定义列表（name, raw_type, nullable, default, comment, auto_increment, primary_key）"},
						"modify_columns":    map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "可选：修改已有列定义列表（按 name 匹配，更新 raw_type/nullable/default/comment）"},
						"rename_columns":    map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"from": map[string]any{"type": "string"}, "to": map[string]any{"type": "string"}}, "required": []string{"from", "to"}}, "description": "可选：列重命名列表 [{from, to}]"},
						"drop_columns":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：删除列名列表（破坏性操作，须 allow_destructive=true 且令牌允许）"},
						"add_indexes":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "可选：新增索引列表（name, columns[], unique, method, op_class, where_clause, concurrently, with_params, tablespace, comment）"},
						"drop_indexes":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：删除索引名称列表"},
						"add_checks":        map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}, "expression": map[string]any{"type": "string"}, "not_valid": map[string]any{"type": "boolean"}}, "required": []string{"expression"}}, "description": "可选：新增 CHECK 检查约束列表 [{name?, expression, not_valid?}]（未传 name 自动生成 <=30 字节确定性短名；PG/KingbaseES 支持 not_valid=true 避免大表排他扫描）"},
						"drop_checks":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：删除 CHECK 检查约束名称列表"},
						"add_foreign_keys":  map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "可选：新增外键列表（name, columns[], ref_schema, ref_table, ref_columns[], on_delete, on_update）"},
						"drop_foreign_keys": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：删除外键约束名列表"},
						"dry_run":           map[string]any{"type": "boolean", "description": "可选：true 时仅返回正向生成的权威 DDL 计划与警告，不执行"},
						"allow_destructive": map[string]any{"type": "boolean", "description": "显式确认删列或破坏性重建操作"},
						"confirm_prod_write": map[string]any{
							"type":        "boolean",
							"description": "目标 env_tag=prod 时的强制二次确认开关",
						},
					},
					"required": []string{"conn_id", "table"},
				},
			},
			Tool{
				Name:        "compile_routine",
				Description: "【结构化过程编译 · schema:migrate】在目标连接上编译部署存储过程、函数或触发器源码，自动按方言程序体规则切分并返回精准报错行列号诊断（支持 Oracle/达梦 ALL_ERRORS 诊断与对象有效性检查）；目标 prod 库须传 confirm_prod_write=true。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":            map[string]any{"type": "string", "description": "目标写入连接 ID"},
						"database":           map[string]any{"type": "string", "description": "可选数据库名"},
						"kind":               map[string]any{"type": "string", "enum": []string{"function", "procedure", "trigger"}, "description": "对象类型（默认 function）"},
						"schema":             map[string]any{"type": "string", "description": "可选模式名"},
						"name":               map[string]any{"type": "string", "description": "可选对象名称（用于编译后回刷有效性状态）"},
						"source":             map[string]any{"type": "string", "description": "完整 CREATE [OR REPLACE] ... 源码（必填）"},
						"confirm_prod_write": map[string]any{"type": "boolean", "description": "目标 env_tag=prod 时的强制二次确认开关"},
					},
					"required": []string{"conn_id", "source"},
				},
			},
		)
	}

	if caps.DBWrite && caps.HasWritableConn {
		tools = append(tools, Tool{
			Name:        "test_routine",
			Description: "【存储过程/函数回滚沙盒试跑 · db:write】按参数试跑函数或存储过程，返回 OUT/INOUT 参数、多结果集与 RAISE NOTICE/DBMS_OUTPUT 日志。默认 rollback_after=true（独立事务试跑后强制回滚零副作用）；若目标开启 mask_sensitive=true 则自动对全部返回结果脱敏。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":            map[string]any{"type": "string", "description": "目标连接 ID"},
					"database":           map[string]any{"type": "string", "description": "可选数据库名"},
					"kind":               map[string]any{"type": "string", "enum": []string{"function", "procedure"}, "description": "对象类型（默认 function）"},
					"schema":             map[string]any{"type": "string", "description": "可选模式名"},
					"name":               map[string]any{"type": "string", "description": "函数或存储过程名称（必填）"},
					"params":             map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "可选入参列表（name, type, mode, value, is_null, is_raw）"},
					"rollback_after":     map[string]any{"type": "boolean", "description": "试跑后是否强制 ROLLBACK（默认 true，强烈推荐保持开启）"},
					"max_rows":           map[string]any{"type": "integer", "description": "每个结果集最大返回行数（默认 100，最大 500）"},
					"confirm_prod_write": map[string]any{"type": "boolean", "description": "当 rollback_after=false 且目标为 prod 库时须显式传 true 确认"},
				},
				"required": []string{"conn_id", "name"},
			},
		})
	}

	if caps.DBAControl && caps.HasReadableConn {
		tools = append(tools, Tool{
			Name:        "dba_terminate_session",
			Description: "【线上应急会话治理 · dba:control】取消正在运行的慢查询或强杀阻塞死锁会话（无需授予危险的 db:write 即可让值班 SRE 止血）。默认 mode=cancel（温和取消当前 SQL）；传 mode=terminate 强制断开会话，若连接标记 env_tag=prod 且 mode=terminate 须显式传 confirm_prod_terminate=true。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":                map[string]any{"type": "string", "description": "目标数据库连接 ID（仅需可读权限 + dba:control Scope）"},
					"database":               map[string]any{"type": "string", "description": "可选数据库名"},
					"pid":                    map[string]any{"type": "string", "description": "待取消/终止的数据库会话 PID（可通过 dba_inspect 获取）"},
					"mode":                   map[string]any{"type": "string", "enum": []string{"cancel", "terminate"}, "description": "干预模式：cancel（默认，温和取消当前查询）| terminate（强断会话）"},
					"confirm_prod_terminate": map[string]any{"type": "boolean", "description": "目标 env_tag=prod 且 mode=terminate 时的强制二次确认开关"},
				},
				"required": []string{"conn_id", "pid"},
			},
		})
	}

	return tools
}

// ---- 工具 A：search_sql_history ----

func (s *Server) handleSearchSQLHistory(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "search_sql_history", storage.ScopeDBRead); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.store == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
	}
	access := s.accessContext(ctx)
	limit := argInt(args, "limit", 30)
	if limit <= 0 || limit > 100 {
		limit = 30
	}

	// 策略令牌严格限定本人记录（即使管理员签发也不穿透看全员），普通管理员浏览器/stdio 按原多账号语义
	includeAll := (access.IncludeAll || access.IsAdmin) && !s.isPolicyScopedContext(ctx)
	rawList, err := s.store.ListSQLHistoryForUser(ctx, argStr(args, "keyword"), min(limit*3, 300), access.UserID, includeAll)
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	wantConn := strings.TrimSpace(argStr(args, "conn_id"))
	wantDB := strings.ToLower(strings.TrimSpace(argStr(args, "database")))
	wantDial := strings.ToLower(strings.TrimSpace(argStr(args, "dialect")))
	wantStatus := strings.ToLower(strings.TrimSpace(argStr(args, "status")))

	type connState struct {
		allowed bool
		masked  bool
	}
	connCache := make(map[string]connState)
	checkConn := func(cid string) connState {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			return connState{allowed: !s.isPolicyScopedContext(ctx), masked: false}
		}
		if st, ok := connCache[cid]; ok {
			return st
		}
		_, mask, cErr := s.checkConnAccess(ctx, cid, false)
		st := connState{allowed: cErr == nil, masked: mask}
		connCache[cid] = st
		return st
	}

	out := make([]map[string]any, 0, min(len(rawList), limit))
	for _, it := range rawList {
		if wantConn != "" && it.ConnID != wantConn {
			continue
		}
		if wantDB != "" && strings.ToLower(it.Database) != wantDB {
			continue
		}
		if wantDial != "" && strings.ToLower(it.Dialect) != wantDial {
			continue
		}
		if wantStatus != "" && strings.ToLower(it.Status) != wantStatus {
			continue
		}
		st := checkConn(it.ConnID)
		if !st.allowed {
			continue
		}
		sqlOut := it.SQL
		errOut := it.ErrorMessage
		if st.masked {
			sqlOut = storage.FingerprintSQL(sqlOut)
			errOut = sanitizeJobTextForMask(errOut)
		}
		row := map[string]any{
			"id":             it.ID,
			"conn_id":        it.ConnID,
			"conn_name":      it.ConnName,
			"dialect":        it.Dialect,
			"database":       it.Database,
			"sql":            sqlOut,
			"status":         it.Status,
			"duration_ms":    it.DurationMs,
			"rows_affected":  it.RowsAffected,
			"executed_at_ms": it.ExecutedAtMs,
		}
		if errOut != "" {
			row["error_message"] = errOut
		}
		if st.masked {
			row["masked"] = true
		}
		out = append(out, row)
		if len(out) >= limit {
			break
		}
	}
	return toolJSON(map[string]any{
		"count":   len(out),
		"entries": out,
	})
}

// ---- 工具 B：alter_table_schema ----

type alterColumnPatch struct {
	Name          string  `json:"name"`
	RawType       string  `json:"raw_type,omitempty"`
	Nullable      *bool   `json:"nullable,omitempty"`
	Default       *string `json:"default,omitempty"`
	Comment       *string `json:"comment,omitempty"`
	AutoIncrement *bool   `json:"auto_increment,omitempty"`
	PrimaryKey    *bool   `json:"primary_key,omitempty"`
}

type alterRenamePatch struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type alterIndexPatch struct {
	Name         string            `json:"name"`
	Columns      []string          `json:"columns"`
	Unique       bool              `json:"unique,omitempty"`
	Method       string            `json:"method,omitempty"`
	OpClass      string            `json:"op_class,omitempty"`
	WhereClause  string            `json:"where_clause,omitempty"`
	Concurrently bool              `json:"concurrently,omitempty"`
	WithParams   map[string]string `json:"with_params,omitempty"`
	Tablespace   string            `json:"tablespace,omitempty"`
	Comment      string            `json:"comment,omitempty"`
}

type alterCheckPatch struct {
	Name       string `json:"name,omitempty"`
	Expression string `json:"expression"`
	NotValid   bool   `json:"not_valid,omitempty"`
}

func autoDeterministicCheckName(table, expr string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(table)) + "::" + strings.ToLower(strings.TrimSpace(expr))))
	suffix := hex.EncodeToString(h[:])[:6]
	cleanTbl := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			return r
		}
		return '_'
	}, strings.ToLower(strings.TrimSpace(table)))
	if len(cleanTbl) > 18 {
		cleanTbl = cleanTbl[:18]
	}
	if cleanTbl == "" {
		cleanTbl = "tbl"
	}
	// 总长度 <= 30 字节，100% 兼容 Oracle 11g / 达梦标识符长度限制
	return fmt.Sprintf("chk_%s_%s", cleanTbl, suffix)
}

type alterFKPatch struct {
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefSchema  string   `json:"ref_schema,omitempty"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
	OnDelete   string   `json:"on_delete,omitempty"`
	OnUpdate   string   `json:"on_update,omitempty"`
}

func (s *Server) handleAlterTableSchema(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "alter_table_schema", storage.ScopeSchemaMigrate); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.schemaOps == nil || s.catalog == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维或目录服务未初始化", nil))
	}

	connID := argStr(args, "conn_id")
	tableName := argStr(args, "table")
	schemaName := argStr(args, "schema")
	if connID == "" || tableName == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "alter_table_schema 必须指定 conn_id 与 table", nil))
	}

	dryRun := argBool(args, "dry_run")
	allowDestructive := argBool(args, "allow_destructive")
	confirmProd := argBool(args, "confirm_prod_write")

	if dryRun {
		if _, _, err := s.checkConnAccess(ctx, connID, false); err != nil {
			return s.toolDbError(ctx, err)
		}
	} else {
		if _, _, err := s.checkOpsTargetWriteAccess(ctx, connID, confirmProd, "结构化改表 (alter_table_schema)", tableName); err != nil {
			return s.toolDbError(ctx, err)
		}
	}

	dropCols := argStrSlice(args, "drop_columns")
	dropIdxs := argStrSlice(args, "drop_indexes")
	dropChks := argStrSlice(args, "drop_checks")
	dropFKs := argStrSlice(args, "drop_foreign_keys")
	var (
		addCols []alterColumnPatch
		modCols []alterColumnPatch
		renCols []alterRenamePatch
		addIdxs []alterIndexPatch
		addChks []alterCheckPatch
		addFKs  []alterFKPatch
	)
	decodeSubArg(args["add_columns"], &addCols)
	decodeSubArg(args["modify_columns"], &modCols)
	decodeSubArg(args["rename_columns"], &renCols)
	decodeSubArg(args["add_indexes"], &addIdxs)
	decodeSubArg(args["add_checks"], &addChks)
	decodeSubArg(args["add_foreign_keys"], &addFKs)

	hasDestructive := len(dropCols) > 0
	if !dryRun && hasDestructive {
		if err := s.checkDestructiveAllowed(ctx, fmt.Sprintf("alter_table_schema 删除表 %s 的列 (%s)", tableName, strings.Join(dropCols, ", "))); err != nil {
			return s.toolDbError(ctx, err)
		}
		if !allowDestructive {
			e := core.NewError(core.CodeForbidden, fmt.Sprintf("alter_table_schema 包含破坏性删列操作 (%s)，须显式传入 allow_destructive=true 确认", strings.Join(dropCols, ", ")), nil)
			e.Hint = "建议先调用 dry_run=true 预览权威 DDL 计划后再执行"
			return s.toolDbError(ctx, e)
		}
	}

	return s.withEphemeralSessionOpts(ctx, args, !dryRun, func(sessID string, meta session.OpenResult, _ bool) CallToolResult {
		orig, err := s.catalog.IntrospectTable(ctx, sessID, schemaName, tableName)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		desired := *orig
		desired.Columns = append([]catalog.ColumnDef{}, orig.Columns...)
		desired.Indexes = append([]catalog.IndexDef{}, orig.Indexes...)
		desired.Checks = append([]catalog.CheckDef{}, orig.Checks...)
		desired.ForeignKeys = append([]catalog.ForeignKeyDef{}, orig.ForeignKeys...)

		if _, hasComment := args["table_comment"]; hasComment {
			desired.Comment = argStr(args, "table_comment")
		}

		// 1. 删除列
		if len(dropCols) > 0 {
			dropSet := make(map[string]bool, len(dropCols))
			for _, dc := range dropCols {
				dropSet[strings.ToLower(strings.TrimSpace(dc))] = true
			}
			kept := make([]catalog.ColumnDef, 0, len(desired.Columns))
			for _, c := range desired.Columns {
				if !dropSet[strings.ToLower(c.Name)] {
					kept = append(kept, c)
				}
			}
			desired.Columns = kept
		}

		// 2. 重命名列（同时标记 OriginalName 供 TableSchema Diff 识别列重命名而非删旧建新）
		for _, rn := range renCols {
			from := strings.TrimSpace(rn.From)
			to := strings.TrimSpace(rn.To)
			if from == "" || to == "" {
				continue
			}
			for i := range desired.Columns {
				if strings.EqualFold(desired.Columns[i].Name, from) {
					if desired.Columns[i].OriginalName == "" {
						desired.Columns[i].OriginalName = desired.Columns[i].Name
					}
					desired.Columns[i].Name = to
					break
				}
			}
		}

		// 3. 修改已有列
		for _, mc := range modCols {
			name := strings.TrimSpace(mc.Name)
			if name == "" {
				continue
			}
			found := false
			for i := range desired.Columns {
				if strings.EqualFold(desired.Columns[i].Name, name) {
					if strings.TrimSpace(mc.RawType) != "" {
						desired.Columns[i].DataType = strings.TrimSpace(mc.RawType)
					}
					if mc.Nullable != nil {
						desired.Columns[i].Nullable = *mc.Nullable
					}
					if mc.Default != nil {
						d := *mc.Default
						if d == "" {
							desired.Columns[i].DefaultExpr = nil
						} else {
							desired.Columns[i].DefaultExpr = &d
						}
					}
					if mc.Comment != nil {
						desired.Columns[i].Comment = *mc.Comment
					}
					if mc.AutoIncrement != nil {
						desired.Columns[i].AutoIncrement = *mc.AutoIncrement
					}
					if mc.PrimaryKey != nil {
						desired.Columns[i].IsPrimaryKey = *mc.PrimaryKey
					}
					found = true
					break
				}
			}
			if !found {
				return s.toolDbError(ctx, core.NewError(core.CodeNotFound, fmt.Sprintf("表 %s 中未找到待修改列 %s", tableName, name), nil))
			}
		}

		// 4. 新增列
		for _, ac := range addCols {
			name := strings.TrimSpace(ac.Name)
			rawType := strings.TrimSpace(ac.RawType)
			if name == "" || rawType == "" {
				return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "add_columns 每项必须包含 name 与 raw_type", nil))
			}
			col := catalog.ColumnDef{
				Name:          name,
				DataType:      rawType,
				Nullable:      true,
				Ordinal:       len(desired.Columns) + 1,
				AutoIncrement: ac.AutoIncrement != nil && *ac.AutoIncrement,
				IsPrimaryKey:  ac.PrimaryKey != nil && *ac.PrimaryKey,
			}
			if ac.Nullable != nil {
				col.Nullable = *ac.Nullable
			}
			if ac.Default != nil && *ac.Default != "" {
				d := *ac.Default
				col.DefaultExpr = &d
			}
			if ac.Comment != nil {
				col.Comment = *ac.Comment
			}
			desired.Columns = append(desired.Columns, col)
		}

		// 5. 增删索引
		if len(dropIdxs) > 0 {
			dropIdxSet := make(map[string]bool, len(dropIdxs))
			for _, ix := range dropIdxs {
				dropIdxSet[strings.ToLower(strings.TrimSpace(ix))] = true
			}
			kept := make([]catalog.IndexDef, 0, len(desired.Indexes))
			for _, ix := range desired.Indexes {
				if !dropIdxSet[strings.ToLower(ix.Name)] {
					kept = append(kept, ix)
				}
			}
			desired.Indexes = kept
		}
		for _, ix := range addIdxs {
			if strings.TrimSpace(ix.Name) == "" || len(ix.Columns) == 0 {
				return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "add_indexes 每项必须包含 name 与 columns", nil))
			}
			var wp []catalog.StorageParam
			if len(ix.WithParams) > 0 {
				keys := make([]string, 0, len(ix.WithParams))
				for k := range ix.WithParams {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if tk := strings.TrimSpace(k); tk != "" {
						wp = append(wp, catalog.StorageParam{Key: tk, Value: strings.TrimSpace(ix.WithParams[k])})
					}
				}
			}
			desired.Indexes = append(desired.Indexes, catalog.IndexDef{
				Name:         strings.TrimSpace(ix.Name),
				Columns:      ix.Columns,
				Unique:       ix.Unique,
				IndexType:    strings.TrimSpace(ix.Method),
				OpClass:      strings.TrimSpace(ix.OpClass),
				Where:        strings.TrimSpace(ix.WhereClause),
				Concurrently: ix.Concurrently,
				WithParams:   wp,
				Tablespace:   strings.TrimSpace(ix.Tablespace),
				Comment:      strings.TrimSpace(ix.Comment),
			})
		}

		// 5.5 增删 CHECK 检查约束
		if len(dropChks) > 0 {
			dropChkSet := make(map[string]bool, len(dropChks))
			for _, dc := range dropChks {
				dropChkSet[strings.ToLower(strings.TrimSpace(dc))] = true
			}
			kept := make([]catalog.CheckDef, 0, len(desired.Checks))
			for _, ck := range desired.Checks {
				if !dropChkSet[strings.ToLower(strings.TrimSpace(ck.Name))] {
					kept = append(kept, ck)
				}
			}
			desired.Checks = kept
		}
		for _, ck := range addChks {
			expr := strings.TrimSpace(ck.Expression)
			if expr == "" {
				return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "add_checks 每项必须包含非空 expression", nil))
			}
			ckName := strings.TrimSpace(ck.Name)
			if ckName == "" {
				ckName = autoDeterministicCheckName(desired.Name, expr)
			}
			// 按约束名幂等替换，便于一次性更新约束表达式
			replaced := false
			for i := range desired.Checks {
				if strings.EqualFold(strings.TrimSpace(desired.Checks[i].Name), ckName) {
					desired.Checks[i].Expression = expr
					desired.Checks[i].NotValid = ck.NotValid
					replaced = true
					break
				}
			}
			if !replaced {
				desired.Checks = append(desired.Checks, catalog.CheckDef{
					Name:       ckName,
					Expression: expr,
					NotValid:   ck.NotValid,
				})
			}
		}

		// 6. 增删外键
		if len(dropFKs) > 0 {
			dropFKSet := make(map[string]bool, len(dropFKs))
			for _, fk := range dropFKs {
				dropFKSet[strings.ToLower(strings.TrimSpace(fk))] = true
			}
			kept := make([]catalog.ForeignKeyDef, 0, len(desired.ForeignKeys))
			for _, fk := range desired.ForeignKeys {
				if !dropFKSet[strings.ToLower(fk.Name)] {
					kept = append(kept, fk)
				}
			}
			desired.ForeignKeys = kept
		}
		for _, fk := range addFKs {
			if strings.TrimSpace(fk.RefTable) == "" || len(fk.Columns) == 0 || len(fk.RefColumns) == 0 {
				return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "add_foreign_keys 每项必须包含 columns、ref_table 与 ref_columns", nil))
			}
			fkName := strings.TrimSpace(fk.Name)
			if fkName == "" {
				fkName = fmt.Sprintf("fk_%s_%s", desired.Name, fk.Columns[0])
			}
			desired.ForeignKeys = append(desired.ForeignKeys, catalog.ForeignKeyDef{
				Name:       fkName,
				Columns:    fk.Columns,
				RefSchema:  strings.TrimSpace(fk.RefSchema),
				RefTable:   strings.TrimSpace(fk.RefTable),
				RefColumns: fk.RefColumns,
				OnDelete:   strings.TrimSpace(fk.OnDelete),
				OnUpdate:   strings.TrimSpace(fk.OnUpdate),
			})
		}

		plan, err := s.schemaOps.PreviewTableDesign(ctx, sessID, "alter", orig.Schema, orig.Name, desired, core.QuoteAuto)
		if err != nil {
			return s.toolDbError(ctx, err)
		}

		if len(plan.BlockingErrors) > 0 && !dryRun {
			e := core.NewError(core.CodeBadRequest, strings.Join(plan.BlockingErrors, "；"), nil)
			e.Hint = "已阻断存在方言不兼容风险的 DDL，请先以 dry_run=true 审阅并按方言特性调整定义"
			return s.toolDbError(ctx, e)
		}

		if dryRun || len(plan.Statements) == 0 {
			resp := map[string]any{
				"dry_run":          dryRun,
				"conn_id":          connID,
				"dialect":          meta.Dialect,
				"schema":           orig.Schema,
				"table":            orig.Name,
				"requires_rebuild": plan.RequiresRebuild,
				"has_destructive":  hasDestructive,
				"statements":       plan.Statements,
				"warnings":         plan.Warnings,
			}
			if len(plan.BlockingErrors) > 0 {
				resp["blocking_errors"] = plan.BlockingErrors
			}
			return toolJSON(resp)
		}

		res, err := s.schemaOps.ApplyDDLStatements(ctx, sessID, plan.Statements)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"dry_run":          false,
			"conn_id":          connID,
			"dialect":          meta.Dialect,
			"schema":           orig.Schema,
			"table":            orig.Name,
			"requires_rebuild": plan.RequiresRebuild,
			"executed_count":   res.ExecutedCount,
			"statements":       res.Statements,
			"warnings":         plan.Warnings,
		})
	})
}

func decodeSubArg(raw any, dst any) {
	if raw == nil {
		return
	}
	if b, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(b, dst)
	}
}

// ---- 工具 C：dba_terminate_session ----

func (s *Server) handleDBATerminateSession(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "dba_terminate_session", storage.ScopeDBAControl); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.dba == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "DBA 监控服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	pid := argStr(args, "pid")
	if connID == "" || pid == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "dba_terminate_session 必须指定 conn_id 与 pid", nil))
	}

	// 仅需连接非 denied 即可通过 dba:control 独立止血（无需开启 db:write！）
	prof, _, err := s.checkConnAccess(ctx, connID, false)
	if err != nil {
		return s.toolDbError(ctx, err)
	}

	mode := strings.ToLower(strings.TrimSpace(argStr(args, "mode")))
	if mode == "" {
		mode = "cancel"
	}
	if mode != "cancel" && mode != "terminate" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "mode 必须为 cancel 或 terminate", nil))
	}
	if mode == "terminate" && strings.EqualFold(strings.TrimSpace(prof.EnvTag), "prod") && !argBool(args, "confirm_prod_terminate") {
		e := core.NewError(core.CodeForbidden, fmt.Sprintf("目标连接 %q (%s) 标记为生产环境 (env_tag=prod)，强制断开会话 (mode=terminate) 须显式传入 confirm_prod_terminate=true 确认", prof.Name, connID), nil)
		e.Hint = "建议先使用温和的 mode=\"cancel\" 取消慢查询；确需强断连接请向用户确认后传 confirm_prod_terminate=true"
		return s.toolDbError(ctx, e)
	}

	if err := s.dba.TerminateSession(ctx, connID, argStr(args, "database"), pid, mode); err != nil {
		return s.toolDbError(ctx, err)
	}
	return toolJSON(map[string]any{
		"ok":      true,
		"conn_id": connID,
		"pid":     pid,
		"mode":    mode,
	})
}

// ---- 工具 D：compile_routine ----

func (s *Server) handleCompileRoutine(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "compile_routine", storage.ScopeSchemaMigrate); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.routines == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "存储过程服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	src := argStr(args, "source")
	if connID == "" || src == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "compile_routine 必须指定 conn_id 与 source", nil))
	}
	if _, _, err := s.checkOpsTargetWriteAccess(ctx, connID, argBool(args, "confirm_prod_write"), "编译存储过程/函数", firstNonEmptyStr(argStr(args, "name"), "routine")); err != nil {
		return s.toolDbError(ctx, err)
	}

	kind := catalog.RoutineKind(strings.ToLower(firstNonEmptyStr(argStr(args, "kind"), "function")))
	return s.withEphemeralSessionOpts(ctx, args, true, func(sessID string, _ session.OpenResult, _ bool) CallToolResult {
		res, err := s.routines.Compile(ctx, routine.CompileRequest{
			SessionID: sessID,
			Kind:      kind,
			Schema:    argStr(args, "schema"),
			Name:      argStr(args, "name"),
			Source:    src,
		}, nil)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(res)
	})
}

// ---- 工具 E：test_routine ----

func (s *Server) handleTestRoutine(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "test_routine", storage.ScopeDBWrite); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.routines == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "存储过程服务未初始化", nil))
	}
	connID := argStr(args, "conn_id")
	name := argStr(args, "name")
	if connID == "" || name == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "test_routine 必须指定 conn_id 与 name", nil))
	}

	rollbackAfter := argBoolDefault(args, "rollback_after", true)
	if !rollbackAfter {
		if _, _, err := s.checkOpsTargetWriteAccess(ctx, connID, argBool(args, "confirm_prod_write"), "非回滚模式执行存储过程/函数", name); err != nil {
			return s.toolDbError(ctx, err)
		}
	}

	var params []routine.ParamInput
	decodeSubArg(args["params"], &params)
	maxRows := argInt(args, "max_rows", 100)
	if maxRows <= 0 || maxRows > 500 {
		maxRows = 100
	}
	kind := catalog.RoutineKind(strings.ToLower(firstNonEmptyStr(argStr(args, "kind"), "function")))

	return s.withEphemeralSessionOpts(ctx, args, true, func(sessID string, _ session.OpenResult, maskSensitive bool) CallToolResult {
		res, err := s.routines.Execute(ctx, routine.ExecuteRequest{
			SessionID:     sessID,
			Kind:          kind,
			Schema:        argStr(args, "schema"),
			Name:          name,
			Params:        params,
			RollbackAfter: rollbackAfter,
			MaxRows:       maxRows,
		}, nil)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		if maskSensitive {
			sanitizeRoutineExecuteResult(&res)
		}
		return toolJSON(res)
	})
}

func sanitizeRoutineExecuteResult(res *routine.ExecuteResult) {
	if res == nil {
		return
	}
	for i := range res.Outputs {
		if res.Outputs[i].Value != nil {
			res.Outputs[i].Value = ai.SanitizeCell("masked_sample", res.Outputs[i].Name, fmt.Sprint(res.Outputs[i].Value))
		}
	}
	for si := range res.ResultSets {
		rs := &res.ResultSets[si]
		for ri := range rs.Rows {
			for ci := range rs.Rows[ri] {
				if rs.Rows[ri][ci] == nil {
					continue
				}
				colName := ""
				if ci < len(rs.Columns) {
					colName = rs.Columns[ci].Name
				}
				rs.Rows[ri][ci] = ai.SanitizeCell("masked_sample", colName, fmt.Sprint(rs.Rows[ri][ci]))
			}
		}
	}
}
