package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/catalog"
	"github.com/herubber/dbstudio/internal/core"
	"github.com/herubber/dbstudio/internal/dba"
	"github.com/herubber/dbstudio/internal/driver"
	"github.com/herubber/dbstudio/internal/pipeline"
	"github.com/herubber/dbstudio/internal/query"
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
	"github.com/herubber/dbstudio/internal/storage"
)

func (s *Server) listTools() []Tool {
	testConnDesc := "测试数据库连接连通性、服务端版本与延迟（只读）。默认仅允许检测已保存且有权限的 conn_id；可传 database 覆盖目标库。"
	testConnProps := map[string]any{
		"conn_id":  map[string]any{"type": "string", "description": "已保存连接 ID（来自 list_connections）"},
		"database": map[string]any{"type": "string", "description": "可选：覆盖要探测的目标数据库名"},
	}
	if s.allowWrite {
		testConnDesc = "测试数据库连接连通性、服务端版本与延迟。传 conn_id 检测已保存连接（自动安全复用加密凭据）；或在 --allow-write 下直接传 driver/host/port/username/password/file_path 探测临时连接（不会保存）。"
		testConnProps["driver"] = map[string]any{"type": "string", "description": "临时测活时填写：47 方言驱动 ID（如 postgres/mysql/sqlite/dm/kingbase/mssql/oracle）"}
		testConnProps["host"] = map[string]any{"type": "string", "description": "临时测活主机地址"}
		testConnProps["port"] = map[string]any{"type": "integer", "description": "临时测活端口"}
		testConnProps["username"] = map[string]any{"type": "string", "description": "临时测活用户名"}
		testConnProps["password"] = map[string]any{"type": "string", "description": "临时测活密码"}
		testConnProps["file_path"] = map[string]any{"type": "string", "description": "临时测活 SQLite 文件路径"}
		testConnProps["ssl"] = sslInputSchema()
		testConnProps["ssh"] = sshInputSchema()
	}

	tools := []Tool{
		{
			Name:        "list_connections",
			Description: "列出 DBStudio 已保存的全部数据库连接（脱敏，绝不包含密码或私钥）。调用其它数据库工具前请先通过此工具获取 conn_id。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "test_connection",
			Description: testConnDesc,
			InputSchema: map[string]any{
				"type":       "object",
				"properties": testConnProps,
			},
		},
		{
			Name:        "list_databases",
			Description: "列出指定数据库连接上的所有可见数据库/实例（只读；PostgreSQL 系自动通过维护库连接，无需目标库已存在）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id": map[string]any{"type": "string", "description": "连接 ID（来自 list_connections）"},
				},
				"required": []string{"conn_id"},
			},
		},
		{
			Name:        "list_schemas",
			Description: "列出指定连接与数据库下的所有模式/Schema（只读）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名（留空使用连接默认库）"},
				},
				"required": []string{"conn_id"},
			},
		},
		{
			Name:        "list_tables",
			Description: "列出指定连接、数据库、模式下的所有表和视图名称及注释（只读）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名"},
					"schema":   map[string]any{"type": "string", "description": "可选模式名"},
				},
				"required": []string{"conn_id"},
			},
		},
		{
			Name:        "describe_table",
			Description: "自省指定表的完整结构（列、类型、主键、索引、外键、注释）以及目标方言权威 CREATE TABLE DDL（只读）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名"},
					"schema":   map[string]any{"type": "string", "description": "可选模式名"},
					"table":    map[string]any{"type": "string", "description": "表名"},
				},
				"required": []string{"conn_id", "table"},
			},
		},
		{
			Name:        "list_routines",
			Description: "列出指定模式下的存储过程、函数和触发器清单（只读）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名"},
					"schema":   map[string]any{"type": "string", "description": "可选模式名"},
				},
				"required": []string{"conn_id"},
			},
		},
		{
			Name:        "get_routine_source",
			Description: "读取指定存储过程/函数/触发器的完整定义源码与参数元数据（只读）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名"},
					"schema":   map[string]any{"type": "string", "description": "可选模式名"},
					"name":     map[string]any{"type": "string", "description": "过程或函数名称"},
					"kind":     map[string]any{"type": "string", "enum": []string{"procedure", "function", "trigger"}, "description": "对象类型（默认 function）"},
					"oid":      map[string]any{"type": "string", "description": "可选对象 OID（PG 重载函数精确定位）"},
				},
				"required": []string{"conn_id", "name"},
			},
		},
		{
			Name:        "run_readonly_sql",
			Description: "执行严格受限的只读查询（仅允许单条 SELECT/WITH/SHOW/EXPLAIN/PRAGMA/DESC，默认最多返回 200 行，上限 1000 行；严禁任何写操作）。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名"},
					"sql":      map[string]any{"type": "string", "description": "单条只读 SQL 语句"},
					"limit":    map[string]any{"type": "integer", "description": "最多返回行数（1~1000，默认 200）"},
				},
				"required": []string{"conn_id", "sql"},
			},
		},
		{
			Name:        "explain_sql",
			Description: "对只读 SQL 运行非破坏性 EXPLAIN 执行计划分析与反模式诊断。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
					"database": map[string]any{"type": "string", "description": "可选数据库名"},
					"sql":      map[string]any{"type": "string", "description": "要分析的只读 SQL 语句"},
				},
				"required": []string{"conn_id", "sql"},
			},
		},
		{
			Name:        "list_sync_profiles",
			Description: "列出 DBStudio 已保存的数据比对/增量同步方案预设（只读）。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}

	tools = append(tools, s.listERTools()...)

	if s.allowWrite {
		tools = append(tools,
			Tool{
				Name:        "save_connection",
				Description: "【写操作 · 需 --allow-write】在 DBStudio 中新建或更新加密保存的数据库连接（支持 SSL/TLS 与内置纯 Go SSH 隧道；默认先测活再保存，返回绝不回显明文密码/私钥）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":          map[string]any{"type": "string", "description": "留空新建，传已有 ID 则更新"},
						"name":             map[string]any{"type": "string", "description": "连接名称（唯一）"},
						"driver":           map[string]any{"type": "string", "description": "47 方言驱动 ID，如 postgres/mysql/dm/kingbase/mssql/oracle/sqlite"},
						"host":             map[string]any{"type": "string", "description": "主机地址"},
						"port":             map[string]any{"type": "integer", "description": "端口"},
						"username":         map[string]any{"type": "string", "description": "用户名"},
						"password":         map[string]any{"type": "string", "description": "密码（经 AES-256-GCM 加密存储）"},
						"database":         map[string]any{"type": "string", "description": "默认数据库或服务名"},
						"file_path":        map[string]any{"type": "string", "description": "SQLite 文件路径"},
						"group":            map[string]any{"type": "string", "description": "分组名称"},
						"ssl":              sslInputSchema(),
						"ssh":              sshInputSchema(),
						"test_before_save": map[string]any{"type": "boolean", "description": "是否在保存前先测试连通性（默认 true）"},
						"save_on_fail":     map[string]any{"type": "boolean", "description": "测试失败时是否仍强制保存连接（默认 false）"},
					},
					"required": []string{"name", "driver"},
				},
			},
			Tool{
				Name:        "create_database_or_schema",
				Description: "【写操作 · 需 --allow-write】使用 DBStudio 47 方言权威 DDL 引擎安全创建数据库（database）或模式（schema），支持 dry_run 先预览 SQL 与跨方言提示（如 SQLite/Oracle/达梦限制）。建库自动走维护库连接，无需目标库已存在。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":   map[string]any{"type": "string", "description": "连接 ID"},
						"kind":      map[string]any{"type": "string", "enum": []string{"database", "schema"}, "description": "创建对象类型：database 或 schema"},
						"name":      map[string]any{"type": "string", "description": "新数据库名或新模式名"},
						"database":  map[string]any{"type": "string", "description": "可选（kind=schema 时生效）：要在哪个目标数据库内创建模式"},
						"charset":   map[string]any{"type": "string", "description": "可选（kind=database 时生效）：字符集，如 utf8mb4 / UTF8"},
						"collation": map[string]any{"type": "string", "description": "可选（kind=database 时生效）：排序规则，如 utf8mb4_unicode_ci / en_US.UTF-8"},
						"dry_run":   map[string]any{"type": "boolean", "description": "可选：true 时仅预览权威 DDL 与警告，不执行"},
					},
					"required": []string{"conn_id", "kind", "name"},
				},
			},
			Tool{
				Name:        "execute_sql",
				Description: "【写操作 · 需 --allow-write】在指定数据库连接上按方言词法安全切分并顺序执行单条或多条 DML/DDL 语句（自动处理 PG $$、注释与 RETURNING 结果集；任意一条失败立刻中止并返回已执行条数、失败序号与结构化数据库诊断错误）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":         map[string]any{"type": "string", "description": "连接 ID"},
						"database":        map[string]any{"type": "string", "description": "可选数据库名"},
						"sql":             map[string]any{"type": "string", "description": "要执行的单条或多条 SQL 语句"},
						"timeout_seconds": map[string]any{"type": "integer", "description": "可选：执行超时秒数（默认 60，最大 300）"},
					},
					"required": []string{"conn_id", "sql"},
				},
			},
		)
	}
	return tools
}

func sslInputSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "可选 SSL/TLS 配置",
		"properties": map[string]any{
			"mode":        map[string]any{"type": "string", "enum": []string{"disable", "prefer", "require", "verify-ca", "verify-full"}},
			"ca":          map[string]any{"type": "string", "description": "CA 证书 PEM 内容（管理员可填路径）"},
			"client_cert": map[string]any{"type": "string", "description": "客户端证书 PEM 内容"},
			"client_key":  map[string]any{"type": "string", "description": "客户端私钥 PEM 内容"},
		},
	}
}

func sshInputSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "可选内置纯 Go SSH 隧道配置",
		"properties": map[string]any{
			"enabled":    map[string]any{"type": "boolean"},
			"host":       map[string]any{"type": "string"},
			"port":       map[string]any{"type": "integer"},
			"username":   map[string]any{"type": "string"},
			"auth":       map[string]any{"type": "string", "enum": []string{"password", "key"}},
			"secret":     map[string]any{"type": "string", "description": "SSH 密码或私钥 PEM 内容"},
			"passphrase": map[string]any{"type": "string", "description": "可选私钥口令"},
		},
	}
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) CallToolResult {
	if args == nil {
		args = map[string]any{}
	}
	if res, handled := s.callERTool(ctx, name, args); handled {
		return res
	}
	switch name {
	case "list_connections":
		conns, err := s.filteredConnections(ctx)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{"count": len(conns), "connections": conns})

	case "test_connection":
		return s.handleTestConnection(ctx, args)

	case "list_sync_profiles":
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
		}
		list, err := s.store.ListSyncProfiles(ctx)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{"count": len(list), "profiles": list})

	case "list_databases":
		// 建库前常见场景：PG 连接配置了尚不存在的目标库，走维护库会话确保一定能列出实例全部数据库
		return s.withSessionMode(ctx, args, session.ModeMaintenance, func(sessID string, _ session.OpenResult) CallToolResult {
			dbs, err := s.catalog.ListDatabases(ctx, sessID)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"databases": dbs})
		})

	case "list_schemas":
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			schs, err := s.catalog.ListSchemas(ctx, sessID)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"schemas": schs})
		})

	case "list_tables":
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			tbls, err := s.catalog.ListTables(ctx, sessID, sch)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"count": len(tbls), "tables": tbls})
		})

	case "describe_table":
		tbl := argStr(args, "table")
		if tbl == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 table", nil))
		}
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
			ts, err := s.catalog.IntrospectTable(ctx, sessID, sch, tbl)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			ddl := ""
			if ts != nil {
				plan := schemaops.EmitCreateTable(*ts, schemaops.EmitOptions{Dialect: meta.Dialect})
				ddl = strings.Join(plan.Statements, ";\n")
			}
			return toolJSON(map[string]any{
				"dialect": meta.Dialect,
				"schema":  ts,
				"ddl":     ddl,
			})
		})

	case "list_routines":
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			rts, err := s.catalog.ListRoutines(ctx, sessID, sch)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"count": len(rts), "routines": rts})
		})

	case "get_routine_source":
		rtName := argStr(args, "name")
		if rtName == "" {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 name", nil))
		}
		if s.routines == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "存储过程服务未初始化", nil))
		}
		sch := argStr(args, "schema")
		oid := argStr(args, "oid")
		kind := catalog.RoutineKind(argStr(args, "kind"))
		if kind == "" {
			kind = catalog.KindFunction
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			detail, err := s.routines.GetDetail(ctx, sessID, kind, sch, rtName, oid)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(detail)
		})

	case "run_readonly_sql":
		sqlText := argStr(args, "sql")
		if ok, reason := ai.IsReadOnlySQL(sqlText); !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, reason, nil))
		}
		limit := argInt(args, "limit", 200)
		if limit <= 0 {
			limit = 200
		}
		if limit > 1000 {
			limit = 1000
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			qCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			var colNames []string
			var outRows [][]any
			truncated := false
			err := s.sessions.WithConn(qCtx, sessID, func(conn driver.Conn, _ session.SessionSummary) error {
				cur, qErr := conn.Query(qCtx, sqlText)
				if qErr != nil {
					return qErr
				}
				defer func() { _ = cur.Close() }()
				cols := cur.Columns()
				colNames = make([]string, len(cols))
				for i, c := range cols {
					colNames[i] = c.Name
				}
				chunk, hasMore, nErr := cur.NextChunk(qCtx, limit)
				if nErr != nil {
					return nErr
				}
				truncated = hasMore
				outRows = make([][]any, 0, len(chunk))
				for _, row := range chunk {
					vals := make([]any, len(row))
					for i, v := range row {
						if v.Kind == core.KindNull {
							vals[i] = nil
						} else {
							vals[i] = pipeline.FormatValuePlainText(v)
						}
					}
					outRows = append(outRows, vals)
				}
				return nil
			})
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{
				"columns":   colNames,
				"row_count": len(outRows),
				"truncated": truncated,
				"rows":      outRows,
			})
		})

	case "explain_sql":
		sqlText := argStr(args, "sql")
		if ok, reason := ai.IsReadOnlySQL(sqlText); !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, reason, nil))
		}
		if s.dba == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "执行计划服务未初始化", nil))
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			rep, err := s.dba.Explain(ctx, dba.ExplainRequest{
				SessionID: sessID,
				SQL:       sqlText,
				Analyze:   false,
			})
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(rep)
		})

	case "save_connection":
		return s.handleSaveConnection(ctx, args)

	case "create_database_or_schema":
		return s.handleCreateDatabaseOrSchema(ctx, args)

	case "execute_sql":
		return s.handleExecuteSQL(ctx, args)

	default:
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, fmt.Sprintf("未知 MCP 工具: %s", name), nil))
	}
}

func (s *Server) handleTestConnection(ctx context.Context, args map[string]any) CallToolResult {
	if s.drivers == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "驱动注册表未初始化", nil))
	}
	access := s.accessContext(ctx)
	authOn := !access.IncludeAll
	connID := argStr(args, "conn_id")

	var prof core.ConnectionProfile
	if connID != "" {
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
		}
		if !s.isConnectionAllowed(connID) {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, fmt.Sprintf("连接 %s 不在当前 MCP Server 允许访问的白名单中", connID), nil))
		}
		okAccess, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
		if accErr != nil {
			return s.toolDbError(ctx, accErr)
		}
		if !okAccess {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "无权访问他人私有数据库连接: "+connID, nil))
		}
		prof = parseConnectionProfileArgs(args)
		prof.ConnID = connID
		// 仅检查调用方自己传入的本地路径（未合并前）
		if err := storage.ValidateConnectionLocalPaths(prof, access.IsAdmin, authOn, s.allowLocalPaths); err != nil {
			return s.toolDbError(ctx, err)
		}
		if err := s.store.MergeSavedSecretsForTest(ctx, &prof, access.UserID, access.IsAdmin, authOn); err != nil {
			return s.toolDbError(ctx, err)
		}
	} else {
		// 只读模式下严格禁止探测未保存临时连接（防内网 SSRF 与 SQLite 写盘副作用）
		if !s.allowWrite {
			e := core.NewError(core.CodeForbidden, "只读模式下 test_connection 仅允许检测已保存连接（请传 conn_id）", nil)
			e.Hint = "请先调用 list_connections 获取已有 conn_id；若需探测未保存的新连接，请以 --allow-write 启动 MCP Server"
			return s.toolDbError(ctx, e)
		}
		prof = parseConnectionProfileArgs(args)
		if err := validateDialectOrHint(prof.Driver); err != nil {
			return s.toolDbError(ctx, err)
		}
		if err := storage.ValidateConnectionLocalPaths(prof, access.IsAdmin, authOn, s.allowLocalPaths); err != nil {
			return s.toolDbError(ctx, err)
		}
	}

	testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := s.drivers.Test(testCtx, prof)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if res == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "驱动未返回测活结果", nil))
	}
	return toolJSON(map[string]any{
		"ok":          true,
		"conn_id":     connID,
		"driver":      prof.Driver,
		"database":    prof.Database,
		"test_result": *res,
	})
}

func (s *Server) handleSaveConnection(ctx context.Context, args map[string]any) CallToolResult {
	if !s.allowWrite {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 处于只读安全模式，禁止保存连接；请以 --allow-write 启动后重试", nil))
	}
	if s.store == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
	}
	access := s.accessContext(ctx)
	authOn := !access.IncludeAll
	prof := parseConnectionProfileArgs(args)
	if prof.ConnID != "" && !s.isConnectionAllowed(prof.ConnID) {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, fmt.Sprintf("连接 %s 不在当前 MCP Server 允许修改的白名单中", prof.ConnID), nil))
	}
	if err := validateDialectOrHint(prof.Driver); err != nil {
		return s.toolDbError(ctx, err)
	}
	if err := s.store.CheckConnectionWritePermission(ctx, &prof, access.UserID, access.Username, access.IsAdmin, authOn, s.allowLocalPaths); err != nil {
		return s.toolDbError(ctx, err)
	}

	testBeforeSave := argBoolDefault(args, "test_before_save", true)
	saveOnFail := argBoolDefault(args, "save_on_fail", false)

	var testRes *core.ConnTestResult
	var testWarning string
	if testBeforeSave && s.drivers != nil {
		testProf := prof.Clone()
		if testProf.ConnID != "" {
			if err := s.store.MergeSavedSecretsForTest(ctx, &testProf, access.UserID, access.IsAdmin, authOn); err != nil {
				return s.toolDbError(ctx, err)
			}
		}
		testCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		tr, tErr := s.drivers.Test(testCtx, testProf)
		cancel()
		if tErr != nil {
			if !saveOnFail {
				return s.toolDbError(ctx, tErr, "连接测试未通过，尚未保存；如需忽略连通性强制保存请传 save_on_fail=true")
			}
			testWarning = "连接连通性测试未通过但因 save_on_fail=true 已保存：" + sanitizeErrorString(tErr.Error(), s.shouldMaskHostPaths(ctx))
		} else if tr != nil {
			cp := *tr
			testRes = &cp
		}
	}

	saved, err := s.store.SaveConnection(ctx, prof)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	resp := map[string]any{
		"status":     "saved",
		"connection": saved.Sanitized(),
	}
	if testRes != nil {
		resp["test_result"] = testRes
	}
	var warns []string
	if testWarning != "" {
		warns = append(warns, testWarning)
	}
	if len(s.allowedMap) > 0 && !s.isConnectionAllowed(saved.ConnID) {
		warns = append(warns, fmt.Sprintf("当前 MCP 实例已启用 --connections 白名单限制，新建连接 %s 尚未列入白名单，需重启加入白名单后方可被本实例查询", saved.ConnID))
	}
	if len(warns) > 0 {
		resp["warnings"] = warns
	}
	return toolJSON(resp)
}

func (s *Server) handleCreateDatabaseOrSchema(ctx context.Context, args map[string]any) CallToolResult {
	if !s.allowWrite {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 处于只读安全模式，禁止创建数据库或模式；请以 --allow-write 启动后重试", nil))
	}
	if s.schemaOps == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
	}
	kind := strings.ToLower(argStr(args, "kind"))
	if kind != "database" && kind != "schema" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "参数 kind 仅支持 database 或 schema", nil))
	}
	objName := argStr(args, "name")
	if objName == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 name", nil))
	}
	charset := argStr(args, "charset")
	collation := argStr(args, "collation")
	dryRun := argBool(args, "dry_run")

	mode := session.ModeEphemeral
	if kind == "database" {
		mode = session.ModeMaintenance
	}

	return s.withSessionMode(ctx, args, mode, func(sessID string, meta session.OpenResult) CallToolResult {
		plan, err := s.schemaOps.PreviewObjectOp(ctx, sessID, "create_"+kind, "", "", objName, "", charset, collation, false)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		if dryRun {
			return toolJSON(map[string]any{
				"status":     "dry_run",
				"dry_run":    true,
				"kind":       kind,
				"name":       objName,
				"dialect":    meta.Dialect,
				"statements": plan.Statements,
				"warnings":   plan.Warnings,
			})
		}
		if _, err := s.schemaOps.ApplyDDLStatements(ctx, sessID, plan.Statements); err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{
			"status":         "ok",
			"dry_run":        false,
			"kind":           kind,
			"name":           objName,
			"dialect":        meta.Dialect,
			"statements":     plan.Statements,
			"warnings":       plan.Warnings,
			"executed_count": len(plan.Statements),
		})
	})
}

func (s *Server) handleExecuteSQL(ctx context.Context, args map[string]any) CallToolResult {
	if !s.allowWrite {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "当前 MCP Server 处于只读安全模式，禁止执行写 SQL；请以 --allow-write 启动后重试", nil))
	}
	sqlText := argStr(args, "sql")
	if sqlText == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 sql", nil))
	}
	timeoutSec := argInt(args, "timeout_seconds", 60)
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	if timeoutSec > 300 {
		timeoutSec = 300
	}

	return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
		spans := query.SplitSQL(meta.Dialect, sqlText)
		if len(spans) == 0 {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "未解析到可执行的有效 SQL 语句（请检查是否仅包含注释）", nil))
		}

		qCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()

		type stmtResult struct {
			Index        int      `json:"index"`
			Kind         string   `json:"kind"`
			SQLPreview   string   `json:"sql_preview"`
			RowsAffected int64    `json:"rows_affected,omitempty"`
			Columns      []string `json:"columns,omitempty"`
			RowCount     int      `json:"row_count,omitempty"`
			Truncated    bool     `json:"truncated,omitempty"`
			Rows         [][]any  `json:"rows,omitempty"`
			DurationMs   int64    `json:"duration_ms"`
		}

		results := make([]stmtResult, 0, len(spans))
		var totalAffected int64
		failedIndex := 0
		failedSQL := ""
		var execErr error

		connErr := s.sessions.WithConn(qCtx, sessID, func(conn driver.Conn, _ session.SessionSummary) error {
			for i, sp := range spans {
				stStart := time.Now()
				stMeta := query.ClassifyStatement(meta.Dialect, sp.SQL)
				preview := sp.SQL
				if len(preview) > 160 {
					preview = preview[:160] + "..."
				}
				if stMeta.MayReturnRows {
					cur, qErr := conn.Query(qCtx, sp.SQL)
					if qErr != nil {
						failedIndex = i + 1
						failedSQL = sp.SQL
						execErr = qErr
						return qErr
					}
					cols := cur.Columns()
					colNames := make([]string, len(cols))
					for ci, c := range cols {
						colNames[ci] = c.Name
					}
					chunk, hasMore, nErr := cur.NextChunk(qCtx, 200)
					_ = cur.Close()
					if nErr != nil {
						failedIndex = i + 1
						failedSQL = sp.SQL
						execErr = nErr
						return nErr
					}
					outRows := make([][]any, 0, len(chunk))
					for _, row := range chunk {
						vals := make([]any, len(row))
						for ri, v := range row {
							if v.Kind == core.KindNull {
								vals[ri] = nil
							} else {
								vals[ri] = pipeline.FormatValuePlainText(v)
							}
						}
						outRows = append(outRows, vals)
					}
					results = append(results, stmtResult{
						Index:      i + 1,
						Kind:       stMeta.FirstKeyword,
						SQLPreview: preview,
						Columns:    colNames,
						RowCount:   len(outRows),
						Truncated:  hasMore,
						Rows:       outRows,
						DurationMs: time.Since(stStart).Milliseconds(),
					})
				} else {
					res, eErr := conn.ExecPlain(qCtx, sp.SQL)
					if eErr != nil {
						failedIndex = i + 1
						failedSQL = sp.SQL
						execErr = eErr
						return eErr
					}
					totalAffected += res.AffectedRows
					results = append(results, stmtResult{
						Index:        i + 1,
						Kind:         stMeta.FirstKeyword,
						SQLPreview:   preview,
						RowsAffected: res.AffectedRows,
						DurationMs:   time.Since(stStart).Milliseconds(),
					})
				}
			}
			return nil
		})

		if connErr != nil {
			if execErr == nil {
				execErr = connErr
			}
			status := "error"
			if len(results) > 0 {
				status = "partial_error"
			}
			out := toolJSON(map[string]any{
				"is_error":          true,
				"status":            status,
				"dialect":           meta.Dialect,
				"executed_count":    len(results),
				"total_statements":  len(spans),
				"failed_index":      failedIndex,
				"failed_sql":        failedSQL,
				"statement_results": results,
				"db_error":          s.buildStructuredError(ctx, execErr),
			})
			out.IsError = true
			return out
		}

		return toolJSON(map[string]any{
			"status":            "ok",
			"dialect":           meta.Dialect,
			"executed_count":    len(results),
			"total_statements":  len(spans),
			"rows_affected":     totalAffected,
			"statement_results": results,
		})
	})
}

func parseConnectionProfileArgs(args map[string]any) core.ConnectionProfile {
	prof := core.ConnectionProfile{
		ConnID:   argStr(args, "conn_id"),
		Name:     argStr(args, "name"),
		Driver:   core.DialectId(strings.ToLower(argStr(args, "driver"))),
		Host:     argStr(args, "host"),
		Port:     argInt(args, "port", 0),
		Username: argStr(args, "username"),
		Password: argStr(args, "password"),
		Database: argStr(args, "database"),
		FilePath: argStr(args, "file_path"),
		Group:    argStr(args, "group"),
	}
	if rawSSL, ok := args["ssl"].(map[string]any); ok && len(rawSSL) > 0 {
		prof.SSL = &core.SSLConfig{
			Mode:       core.SSLMode(argStr(rawSSL, "mode")),
			CA:         argStr(rawSSL, "ca"),
			ClientCert: argStr(rawSSL, "client_cert"),
			ClientKey:  argStr(rawSSL, "client_key"),
		}
	}
	if rawSSH, ok := args["ssh"].(map[string]any); ok && len(rawSSH) > 0 {
		prof.SSH = &core.SSHConfig{
			Enabled:    argBoolDefault(rawSSH, "enabled", true),
			Host:       argStr(rawSSH, "host"),
			Port:       argInt(rawSSH, "port", 22),
			Username:   argStr(rawSSH, "username"),
			Auth:       core.SSHAuthMode(argStr(rawSSH, "auth")),
			Secret:     argStr(rawSSH, "secret"),
			Passphrase: argStr(rawSSH, "passphrase"),
		}
	}
	return prof
}

func (s *Server) filteredConnections(ctx context.Context) ([]core.ConnectionProfile, error) {
	if s.store == nil {
		return []core.ConnectionProfile{}, nil
	}
	access := s.accessContext(ctx)
	all, err := s.store.ListConnectionsForUser(ctx, access.UserID, access.IncludeAll)
	if err != nil {
		return nil, err
	}
	if len(s.allowedMap) == 0 {
		return all, nil
	}
	out := make([]core.ConnectionProfile, 0, len(all))
	for _, c := range all {
		if s.isConnectionAllowed(c.ConnID) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Server) withEphemeralSession(ctx context.Context, args map[string]any, fn func(sessID string, meta session.OpenResult) CallToolResult) CallToolResult {
	return s.withSessionMode(ctx, args, session.ModeEphemeral, fn)
}

func (s *Server) withSessionMode(ctx context.Context, args map[string]any, mode session.SessionMode, fn func(sessID string, meta session.OpenResult) CallToolResult) CallToolResult {
	connID := argStr(args, "conn_id")
	if connID == "" {
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "缺少必需参数 conn_id（请先调用 list_connections 获取）", nil))
	}
	if !s.isConnectionAllowed(connID) {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, fmt.Sprintf("连接 %s 不在当前 MCP Server 允许访问的白名单中", connID), nil))
	}
	if s.store != nil {
		access := s.accessContext(ctx)
		ok, accErr := s.store.CanUserAccessConnection(ctx, connID, access.UserID, access.IncludeAll)
		if accErr != nil {
			return s.toolDbError(ctx, accErr)
		}
		if !ok {
			return s.toolDbError(ctx, core.NewError(core.CodeForbidden, "无权访问他人私有数据库连接: "+connID, nil))
		}
	}
	if s.sessions == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "会话引擎未初始化", nil))
	}
	dbName := argStr(args, "database")
	if mode == session.ModeMaintenance {
		dbName = ""
	}
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: dbName,
		Mode:     mode,
	})
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	defer s.sessions.Close(context.Background(), res.SessionID)
	return fn(res.SessionID, res)
}

func toolJSON(v any) CallToolResult {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return CallToolResult{
		Content: []ContentBlock{{Type: "text", Text: strings.TrimSpace(buf.String())}},
	}
}

func toolError(msg string) CallToolResult {
	return CallToolResult{
		Content: []ContentBlock{{Type: "text", Text: msg}},
		IsError: true,
	}
}

func argStr(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func argInt(args map[string]any, key string, fallback int) int {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	}
	return fallback
}

func argBoolDefault(args map[string]any, key string, fallback bool) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return fallback
}
