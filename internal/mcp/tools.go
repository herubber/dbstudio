package mcp

import (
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
	"github.com/herubber/dbstudio/internal/schemaops"
	"github.com/herubber/dbstudio/internal/session"
)

func (s *Server) listTools() []Tool {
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
			Name:        "list_databases",
			Description: "列出指定数据库连接上的所有可见数据库/实例（只读）。",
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

	if s.allowWrite {
		tools = append(tools,
			Tool{
				Name:        "save_connection",
				Description: "【写操作 · 需 --allow-write】在 DBStudio 中新建或更新一条加密保存的数据库连接（不会在返回中回显明文密码）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":   map[string]any{"type": "string", "description": "留空新建，传已有 ID 则更新"},
						"name":      map[string]any{"type": "string", "description": "连接名称（唯一）"},
						"driver":    map[string]any{"type": "string", "description": "方言驱动 ID，如 postgres/mysql/dm/kingbase/mssql/oracle/sqlite"},
						"host":      map[string]any{"type": "string", "description": "主机地址"},
						"port":      map[string]any{"type": "integer", "description": "端口"},
						"username":  map[string]any{"type": "string", "description": "用户名"},
						"password":  map[string]any{"type": "string", "description": "密码（将经 AES-256-GCM 加密存储）"},
						"database":  map[string]any{"type": "string", "description": "默认数据库或服务名"},
						"file_path": map[string]any{"type": "string", "description": "SQLite 文件路径"},
						"group":     map[string]any{"type": "string", "description": "分组名称"},
					},
					"required": []string{"name", "driver"},
				},
			},
			Tool{
				Name:        "execute_sql",
				Description: "【写操作 · 需 --allow-write】在指定数据库连接上执行单条 DML/DDL 语句（带 60 秒超时保护）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
						"database": map[string]any{"type": "string", "description": "可选数据库名"},
						"sql":      map[string]any{"type": "string", "description": "要执行的 SQL 语句"},
					},
					"required": []string{"conn_id", "sql"},
				},
			},
		)
	}
	return tools
}

func (s *Server) callTool(ctx context.Context, name string, args map[string]any) CallToolResult {
	if args == nil {
		args = map[string]any{}
	}
	switch name {
	case "list_connections":
		conns, err := s.filteredConnections(ctx)
		if err != nil {
			return toolError(err.Error())
		}
		return toolJSON(map[string]any{"count": len(conns), "connections": conns})

	case "list_sync_profiles":
		if s.store == nil {
			return toolError("本地配置仓库未初始化")
		}
		list, err := s.store.ListSyncProfiles(ctx)
		if err != nil {
			return toolError(err.Error())
		}
		return toolJSON(map[string]any{"count": len(list), "profiles": list})

	case "list_databases":
		return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
			dbs, err := s.catalog.ListDatabases(ctx, sessID)
			if err != nil {
				return toolError(err.Error())
			}
			return toolJSON(map[string]any{"databases": dbs})
		})

	case "list_schemas":
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			schs, err := s.catalog.ListSchemas(ctx, sessID)
			if err != nil {
				return toolError(err.Error())
			}
			return toolJSON(map[string]any{"schemas": schs})
		})

	case "list_tables":
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			tbls, err := s.catalog.ListTables(ctx, sessID, sch)
			if err != nil {
				return toolError(err.Error())
			}
			return toolJSON(map[string]any{"count": len(tbls), "tables": tbls})
		})

	case "describe_table":
		tbl := argStr(args, "table")
		if tbl == "" {
			return toolError("缺少必需参数 table")
		}
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
			ts, err := s.catalog.IntrospectTable(ctx, sessID, sch, tbl)
			if err != nil {
				return toolError(err.Error())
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
				return toolError(err.Error())
			}
			return toolJSON(map[string]any{"count": len(rts), "routines": rts})
		})

	case "get_routine_source":
		rtName := argStr(args, "name")
		if rtName == "" {
			return toolError("缺少必需参数 name")
		}
		if s.routines == nil {
			return toolError("存储过程服务未初始化")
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
				return toolError(err.Error())
			}
			return toolJSON(detail)
		})

	case "run_readonly_sql":
		sqlText := argStr(args, "sql")
		if ok, reason := ai.IsReadOnlySQL(sqlText); !ok {
			return toolError(reason)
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
				return toolError(err.Error())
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
			return toolError(reason)
		}
		if s.dba == nil {
			return toolError("执行计划服务未初始化")
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			rep, err := s.dba.Explain(ctx, dba.ExplainRequest{
				SessionID: sessID,
				SQL:       sqlText,
				Analyze:   false,
			})
			if err != nil {
				return toolError(err.Error())
			}
			return toolJSON(rep)
		})

	case "save_connection":
		if !s.allowWrite {
			return toolError("当前 MCP Server 处于只读安全模式，禁止保存连接；请以 --allow-write 启动后重试")
		}
		if s.store == nil {
			return toolError("本地配置仓库未初始化")
		}
		prof := core.ConnectionProfile{
			ConnID:   argStr(args, "conn_id"),
			Name:     argStr(args, "name"),
			Driver:   core.DialectId(argStr(args, "driver")),
			Host:     argStr(args, "host"),
			Port:     argInt(args, "port", 0),
			Username: argStr(args, "username"),
			Password: argStr(args, "password"),
			Database: argStr(args, "database"),
			FilePath: argStr(args, "file_path"),
			Group:    argStr(args, "group"),
		}
		saved, err := s.store.SaveConnection(ctx, prof)
		if err != nil {
			return toolError(err.Error())
		}
		return toolJSON(map[string]any{
			"status":     "saved",
			"connection": saved.Sanitized(),
		})

	case "execute_sql":
		if !s.allowWrite {
			return toolError("当前 MCP Server 处于只读安全模式，禁止执行写 SQL；请以 --allow-write 启动后重试")
		}
		sqlText := argStr(args, "sql")
		if sqlText == "" {
			return toolError("缺少必需参数 sql")
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			qCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			var affected int64
			err := s.sessions.WithConn(qCtx, sessID, func(conn driver.Conn, _ session.SessionSummary) error {
				res, eErr := conn.Exec(qCtx, sqlText)
				if eErr != nil {
					return eErr
				}
				affected = res.AffectedRows
				return nil
			})
			if err != nil {
				return toolError(err.Error())
			}
			return toolJSON(map[string]any{
				"status":        "ok",
				"rows_affected": affected,
			})
		})

	default:
		return toolError(fmt.Sprintf("未知 MCP 工具: %s", name))
	}
}

func (s *Server) filteredConnections(ctx context.Context) ([]core.ConnectionProfile, error) {
	if s.store == nil {
		return []core.ConnectionProfile{}, nil
	}
	all, err := s.store.ListConnections(ctx)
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
	connID := argStr(args, "conn_id")
	if connID == "" {
		return toolError("缺少必需参数 conn_id（请先调用 list_connections 获取）")
	}
	if !s.isConnectionAllowed(connID) {
		return toolError(fmt.Sprintf("连接 %s 不在当前 MCP Server 允许访问的白名单中", connID))
	}
	if s.sessions == nil {
		return toolError("会话引擎未初始化")
	}
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:   connID,
		Database: argStr(args, "database"),
		Mode:     session.ModeEphemeral,
	})
	if err != nil {
		return toolError("打开数据库连接失败: " + err.Error())
	}
	defer s.sessions.Close(context.Background(), res.SessionID)
	return fn(res.SessionID, res)
}

func toolJSON(v any) CallToolResult {
	b, _ := json.MarshalIndent(v, "", "  ")
	return CallToolResult{
		Content: []ContentBlock{{Type: "text", Text: string(b)}},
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
