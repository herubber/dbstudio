package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/herubber/dbstudio/internal/ai"
	"github.com/herubber/dbstudio/internal/auth"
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
	return s.listToolsForContext(context.Background())
}

func (s *Server) listToolsForContext(ctx context.Context) []Tool {
	caps := s.resolveCapabilities(ctx)

	tools := make([]Tool, 0, 32)
	if caps.DBRead || caps.AdminConnections {
		tools = append(tools, Tool{
			Name:        "list_connections",
			Description: "列出 DBStudio 已保存的全部数据库连接（脱敏，绝不包含密码或私钥）。调用其它数据库工具前请先通过此工具获取 conn_id。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		})
	}

	if (caps.DBRead && caps.HasReadableConn) || caps.AdminConnections {
		testConnDesc := "测试数据库连接连通性、服务端版本与延迟（只读）。策略令牌或普通成员仅允许检测已保存且有权限的 conn_id（仅允许可选覆盖 database，严禁篡改主机/端口/账号/隧道）。"
		testConnProps := map[string]any{
			"conn_id":  map[string]any{"type": "string", "description": "已保存连接 ID（来自 list_connections）"},
			"database": map[string]any{"type": "string", "description": "可选：覆盖要探测的目标数据库名"},
		}
		if caps.AdminConnections {
			testConnDesc = "测试数据库连接连通性、服务端版本与延迟。传 conn_id 检测已保存连接；或在具备 admin:connections 权限时直接传 driver/host/port/username/password/file_path 探测临时连接（不会保存；策略令牌传 conn_id 时仍禁止篡改主机/账号）。"
			testConnProps["driver"] = map[string]any{"type": "string", "description": "临时测活时填写：47 方言驱动 ID（如 postgres/mysql/sqlite/dm/kingbase/mssql/oracle）"}
			testConnProps["host"] = map[string]any{"type": "string", "description": "临时测活主机地址"}
			testConnProps["port"] = map[string]any{"type": "integer", "description": "临时测活端口"}
			testConnProps["username"] = map[string]any{"type": "string", "description": "临时测活用户名"}
			testConnProps["password"] = map[string]any{"type": "string", "description": "临时测活密码"}
			testConnProps["file_path"] = map[string]any{"type": "string", "description": "临时测活 SQLite 文件路径"}
			testConnProps["ssl"] = sslInputSchema()
			testConnProps["ssh"] = sshInputSchema()
		}
		tools = append(tools, Tool{
			Name:        "test_connection",
			Description: testConnDesc,
			InputSchema: map[string]any{
				"type":       "object",
				"properties": testConnProps,
			},
		})
	}

	if caps.DBRead && caps.HasReadableConn {
		tools = append(tools,
			Tool{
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
			Tool{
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
			Tool{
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
			Tool{
				Name:        "describe_table",
				Description: "自省表结构（只读）。传单表 table（默认 mode=full）返回完整列/索引/外键/CHECK/生成列及 47 方言权威 CREATE TABLE DDL；传 tables[] 或省略 table（默认 mode=compact，单次上限 50 表）一次性高密度返回整模式/批量表的紧凑列签名、PK/部分唯一索引(WHERE/OpClass)、外键、CHECK 约束、近似行数与注释，省 80% 往返轮次。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":  map[string]any{"type": "string", "description": "连接 ID"},
						"database": map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":   map[string]any{"type": "string", "description": "可选模式名"},
						"table":    map[string]any{"type": "string", "description": "单表名称（与 tables 二选一；均留空时按 compact 模式批量自省当前模式前 50 张表）"},
						"tables":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：批量自省的表名清单（上限 50 张）"},
						"mode":     map[string]any{"type": "string", "enum": []string{"full", "compact"}, "description": "输出密度：full（单表默认，含完整 JSON 与 DDL）或 compact（批量/整模式默认，高密度含 CHECK、条件索引 WHERE/OpClass 与近似行数）"},
					},
					"required": []string{"conn_id"},
				},
			},
			Tool{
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
			Tool{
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
			Tool{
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
			Tool{
				Name:        "run_readonly_batch",
				Description: "【单只读事务批量巡检 · db:read】在同一个短连接只读事务内顺序执行最多 12 条命名只读 SQL（如一次拉齐多表行数、迁移历史、状态分布，彻底省掉手拼 UNION ALL 和多轮往返）；PG 系自动套用单句 SAVEPOINT 隔离单条报错，全链路只读白名单校验与敏感列自动脱敏。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":         map[string]any{"type": "string", "description": "连接 ID"},
						"database":        map[string]any{"type": "string", "description": "可选数据库名"},
						"default_limit":   map[string]any{"type": "integer", "description": "可选：每条查询默认最大行数（默认 50，上限 500）"},
						"timeout_seconds": map[string]any{"type": "integer", "description": "可选：批次总超时秒数（默认 30，上限 60）"},
						"queries": map[string]any{
							"type":        "array",
							"description": "要批量执行的命名只读查询列表（1~12 条）",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"name":  map[string]any{"type": "string", "description": "查询标识名（如 order_count / migration_history）"},
									"sql":   map[string]any{"type": "string", "description": "单条只读 SELECT/WITH/SHOW/PRAGMA 语句"},
									"limit": map[string]any{"type": "integer", "description": "可选：覆盖本条最大行数（上限 500）"},
								},
								"required": []string{"name", "sql"},
							},
						},
					},
					"required": []string{"conn_id", "queries"},
				},
			},
			Tool{
				Name:        "explain_sql",
				Description: "对只读 SQL 运行执行计划分析与反模式诊断（只读）。设 analyze=true 时在数据库内核级 READ ONLY 事务 + 强制 ROLLBACK + 超时真取消护栏下运行真实 EXPLAIN (ANALYZE, BUFFERS)，返回真实扫描行数与缓冲命中（默认超时 3000ms）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":    map[string]any{"type": "string", "description": "连接 ID"},
						"database":   map[string]any{"type": "string", "description": "可选数据库名"},
						"sql":        map[string]any{"type": "string", "description": "要分析的单条只读 SQL 语句"},
						"analyze":    map[string]any{"type": "boolean", "description": "可选：是否开启内核只读事务包裹的真实执行采样 EXPLAIN ANALYZE（默认 false）"},
						"timeout_ms": map[string]any{"type": "integer", "description": "可选：最大执行超时毫秒数（analyze=true 时默认 3000，上限 15000）"},
					},
					"required": []string{"conn_id", "sql"},
				},
			},
		)
	}
	if caps.DBRead {
		tools = append(tools, Tool{
			Name:        "list_sync_profiles",
			Description: "列出 DBStudio 已保存的数据比对/增量同步方案预设（只读）。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		})
	}

	tools = append(tools, s.listPlatformReadToolsWithCaps(caps)...)
	tools = append(tools, s.listERToolsWithCaps(caps.SchemaMigrate && caps.HasWritableConn, caps.WorkspaceWrite, caps.DBRead)...)
	tools = append(tools, s.listP0UnlockTools(caps)...)

	if caps.AdminConnections {
		tools = append(tools,
			Tool{
				Name:        "save_connection",
				Description: "【写操作 · admin:connections】在 DBStudio 中新建或更新加密保存的数据库连接（支持 SSL/TLS、内置纯 Go SSH 隧道、环境标签 env_tag 与连接级只读锁 read_only；默认先测活再保存，返回绝不回显明文密码/私钥）。",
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
						"env_tag":          map[string]any{"type": "string", "enum": []string{"", "dev", "test", "uat", "staging", "prod"}, "description": "可选：环境标识"},
						"read_only":        map[string]any{"type": "boolean", "description": "可选：连接级只读安全硬锁（true 时禁止任何 MCP 写操作）"},
						"ssl":              sslInputSchema(),
						"ssh":              sshInputSchema(),
						"test_before_save": map[string]any{"type": "boolean", "description": "是否在保存前先测试连通性（默认 true）"},
						"save_on_fail":     map[string]any{"type": "boolean", "description": "测试失败时是否仍强制保存连接（默认 false）"},
					},
					"required": []string{"name", "driver"},
				},
			},
		)
	}

	if caps.SchemaMigrate && caps.HasWritableConn {
		tools = append(tools,
			Tool{
				Name:        "create_database_or_schema",
				Description: "【结构迁移 · schema:migrate】使用 DBStudio 47 方言权威 DDL 引擎安全创建数据库（database）或模式（schema），支持 dry_run 先预览 SQL 与跨方言提示（如 SQLite/Oracle/达梦限制）。建库自动走维护库连接，无需目标库已存在。",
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
		)
	}

	if caps.DBWrite && caps.HasWritableConn {
		tools = append(tools,
			Tool{
				Name:        "execute_sql",
				Description: "【数据写操作 · db:write】在指定数据库连接上按方言词法安全切分并顺序执行单条或多条 DML/DDL 语句（自动处理 PG $$、注释与 RETURNING 结果集；任意一条失败立刻中止并返回已执行条数、失败序号与结构化数据库诊断错误；若令牌 allow_destructive=false，服务端自动拦截 DROP / TRUNCATE / 无 WHERE 全表 DELETE）。",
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
			Tool{
				Name:        "test_sql_in_rollback_tx",
				Description: "【零落盘验证沙盒 · db:write】在全新独占物理连接上开启 2s 锁超时的保护事务，顺序试跑迁移脚本或复杂 DML（PG/KingbaseES/openGauss/SQLite/MSSQL 支持事务内常规 DDL+DML 试跑，MySQL/Oracle/达梦自动硬拦截隐式提交 DDL 仅允许纯 DML）及可选 assertions 断言查询，精确返回影响行数、结果集或报错行号/约束名后强制 ROLLBACK 并断开连接。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":         map[string]any{"type": "string", "description": "授权为 read_write 的连接 ID"},
						"database":        map[string]any{"type": "string", "description": "可选数据库名"},
						"sql":             map[string]any{"type": "string", "description": "待试跑的单条或多条 SQL 脚本（请勿包含顶层 BEGIN/COMMIT/ROLLBACK）"},
						"assertions":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：在同一事务回滚前追加验证的只读 SELECT 断言查询列表"},
						"timeout_seconds": map[string]any{"type": "integer", "description": "可选：总超时秒数（默认 15，上限 60）"},
					},
					"required": []string{"conn_id", "sql"},
				},
			},
			Tool{
				Name:        "precheck_migration_sql",
				Description: "【迁移脚本内核级预检 · db:write / schema:migrate】针对本地待上线的 Vxxx__*.sql 迁移脚本，一次串联：① 静态方言诊断（DiagnoseSQL）；② DROP/ALTER 高危表三层依赖影响面反查（视图/触发器/外键/ER场景）；③ 对支持事务级 DDL 的方言（PG/Kingbase/openGauss/SQLite/MSSQL）在独占一次性连接的回滚事务中真跑脚本，并在同一未提交事务内直查系统目录计算前后权威 TableSchema Diff，最后强制 ROLLBACK 断连零污染（MySQL/Oracle/达梦自动安全降级为静态诊断+影响面）。",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"conn_id":         map[string]any{"type": "string", "description": "目标数据库连接 ID（必填）"},
						"database":        map[string]any{"type": "string", "description": "可选数据库名"},
						"schema":          map[string]any{"type": "string", "description": "可选模式名（用于目录自省前后 Diff）"},
						"sql":             map[string]any{"type": "string", "description": "待预检的迁移 SQL 脚本全文（请勿包含顶层 COMMIT）"},
						"check_impacts":   map[string]any{"type": "boolean", "description": "可选：对检出的高危 DROP/ALTER 表自动反查三层依赖影响面（默认 true）"},
						"timeout_seconds": map[string]any{"type": "integer", "description": "可选：沙盒执行超时秒数（默认 20，上限 60）"},
					},
					"required": []string{"conn_id", "sql"},
				},
			},
		)
	}

	tools = append(tools, s.listOpsToolsWithCaps(caps)...)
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
		if err := s.requireScope(ctx, name, storage.ScopeDBRead, storage.ScopeAdminConnections); err != nil {
			return s.toolDbError(ctx, err)
		}
		conns, err := s.filteredConnections(ctx)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{"count": len(conns), "connections": conns})

	case "test_connection":
		return s.handleTestConnection(ctx, args)

	case "list_sync_profiles":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		if s.store == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
		}
		list, err := s.store.ListSyncProfiles(ctx)
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(map[string]any{"count": len(list), "profiles": list})

	case "list_databases":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		// 建库前常见场景：PG 连接配置了尚不存在的目标库，走维护库会话确保一定能列出实例全部数据库
		return s.withSessionMode(ctx, args, session.ModeMaintenance, func(sessID string, _ session.OpenResult) CallToolResult {
			dbs, err := s.catalog.ListDatabases(ctx, sessID)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"databases": dbs})
		})

	case "list_schemas":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			schs, err := s.catalog.ListSchemas(ctx, sessID)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"schemas": schs})
		})

	case "list_tables":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			tbls, err := s.catalog.ListTables(ctx, sessID, sch)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"count": len(tbls), "tables": tbls})
		})

	case "describe_table":
		return s.handleDescribeTable(ctx, args)

	case "list_routines":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		sch := argStr(args, "schema")
		return s.withEphemeralSession(ctx, args, func(sessID string, _ session.OpenResult) CallToolResult {
			rts, err := s.catalog.ListRoutines(ctx, sessID, sch)
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(map[string]any{"count": len(rts), "routines": rts})
		})

	case "get_routine_source":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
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
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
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
		return s.withEphemeralSessionOpts(ctx, args, false, func(sessID string, _ session.OpenResult, maskSensitive bool) CallToolResult {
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
							plain := pipeline.FormatValuePlainText(v)
							if maskSensitive {
								colN := ""
								if i < len(colNames) {
									colN = colNames[i]
								}
								plain = ai.SanitizeCell("masked_sample", colN, plain)
							}
							vals[i] = plain
						}
					}
					outRows = append(outRows, vals)
				}
				return nil
			})
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			resp := map[string]any{
				"columns":   colNames,
				"row_count": len(outRows),
				"truncated": truncated,
				"rows":      outRows,
			}
			if maskSensitive {
				resp["masked"] = true
			}
			return toolJSON(resp)
		})

	case "run_readonly_batch":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		var req struct {
			ConnID         string                    `json:"conn_id"`
			Database       string                    `json:"database"`
			DefaultLimit   int                       `json:"default_limit"`
			TimeoutSeconds int                       `json:"timeout_seconds"`
			Queries        []query.ReadOnlyBatchItem `json:"queries"`
		}
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析批量巡检参数失败: "+err.Error(), err))
		}
		return s.withEphemeralSessionOpts(ctx, args, false, func(sessID string, meta session.OpenResult, maskSensitive bool) CallToolResult {
			var maskFn func(colName, raw string) string
			if maskSensitive {
				maskFn = func(colName, raw string) string {
					return ai.SanitizeCell("masked_sample", colName, raw)
				}
			}
			var batchRes query.ReadOnlyBatchResult
			err := s.sessions.WithConn(ctx, sessID, func(conn driver.Conn, _ session.SessionSummary) error {
				var bErr error
				batchRes, bErr = query.RunReadOnlyBatch(ctx, conn, query.ReadOnlyBatchRequest{
					Dialect:        meta.Dialect,
					Queries:        req.Queries,
					DefaultLimit:   req.DefaultLimit,
					TimeoutSeconds: req.TimeoutSeconds,
					MaskCell:       maskFn,
				})
				return bErr
			})
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(batchRes)
		})

	case "explain_sql":
		if err := s.requireScope(ctx, name, storage.ScopeDBRead); err != nil {
			return s.toolDbError(ctx, err)
		}
		sqlText := argStr(args, "sql")
		if s.dba == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "执行计划服务未初始化", nil))
		}
		analyze := argBool(args, "analyze")
		timeoutMs := argInt(args, "timeout_ms", 3000)
		if timeoutMs <= 0 {
			timeoutMs = 3000
		}
		if timeoutMs > 15000 {
			timeoutMs = 15000
		}
		return s.withEphemeralSession(ctx, args, func(sessID string, meta session.OpenResult) CallToolResult {
			if ok, reason := ai.IsReadOnlySQLForDialect(meta.Dialect, sqlText); !ok {
				return s.toolDbError(ctx, core.NewError(core.CodeForbidden, reason, nil))
			}
			rep, err := s.dba.Explain(ctx, dba.ExplainRequest{
				SessionID: sessID,
				SQL:       sqlText,
				Analyze:   analyze,
				TimeoutMs: timeoutMs,
			})
			if err != nil {
				return s.toolDbError(ctx, err)
			}
			return toolJSON(rep)
		})

	case "test_sql_in_rollback_tx":
		return s.handleTestSQLInRollbackTx(ctx, args)

	case "precheck_migration_sql":
		if err := s.requireScope(ctx, name, storage.ScopeDBWrite, storage.ScopeSchemaMigrate); err != nil {
			return s.toolDbError(ctx, err)
		}
		if s.schemaOps == nil {
			return s.toolDbError(ctx, core.NewError(core.CodeInternal, "结构运维服务未初始化", nil))
		}
		var req schemaops.PrecheckMigrationSQLRequest
		if err := decodeToolArgs(args, &req); err != nil {
			return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, "解析参数失败: "+err.Error(), err))
		}
		if _, _, err := s.checkConnAccess(ctx, req.ConnID, true); err != nil {
			return s.toolDbError(ctx, err)
		}
		res, err := s.schemaOps.PrecheckMigrationSQL(ctx, req, s.accessContext(ctx))
		if err != nil {
			return s.toolDbError(ctx, err)
		}
		return toolJSON(res)

	case "export_data_dictionary":
		return s.handleExportDataDictionary(ctx, args)

	case "profile_table":
		return s.handleProfileTable(ctx, args)

	case "sample_entity_graph":
		return s.handleSampleEntityGraph(ctx, args)

	case "analyze_column_impact":
		return s.handleAnalyzeColumnImpact(ctx, args)

	case "manage_snippets":
		return s.handleManageSnippets(ctx, args)

	case "diagnose_sql":
		return s.handleDiagnoseSQL(ctx, args)

	case "dba_inspect":
		return s.handleDBAInspect(ctx, args)

	case "compare_endpoints":
		return s.handleCompareEndpoints(ctx, args)

	case "save_connection":
		return s.handleSaveConnection(ctx, args)

	case "create_database_or_schema":
		return s.handleCreateDatabaseOrSchema(ctx, args)

	case "execute_sql":
		return s.handleExecuteSQL(ctx, args)

	case "backup_database":
		return s.handleBackupDatabase(ctx, args)

	case "manage_backups":
		return s.handleManageBackups(ctx, args)

	case "restore_database":
		return s.handleRestoreDatabase(ctx, args)

	case "transfer_data":
		return s.handleTransferData(ctx, args)

	case "apply_compare_sync":
		return s.handleApplyCompareSync(ctx, args)

	case "manage_jobs":
		return s.handleManageJobs(ctx, args)

	case "search_sql_history":
		return s.handleSearchSQLHistory(ctx, args)

	case "alter_table_schema":
		return s.handleAlterTableSchema(ctx, args)

	case "dba_terminate_session":
		return s.handleDBATerminateSession(ctx, args)

	case "compile_routine":
		return s.handleCompileRoutine(ctx, args)

	case "test_routine":
		return s.handleTestRoutine(ctx, args)

	default:
		return s.toolDbError(ctx, core.NewError(core.CodeBadRequest, fmt.Sprintf("未知 MCP 工具: %s", name), nil))
	}
}

func (s *Server) handleTestConnection(ctx context.Context, args map[string]any) CallToolResult {
	if err := s.requireScope(ctx, "test_connection", storage.ScopeDBRead, storage.ScopeAdminConnections); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.drivers == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "驱动注册表未初始化", nil))
	}
	access := s.accessContext(ctx)
	authOn := !access.IncludeAll
	connID := argStr(args, "conn_id")
	caps := s.resolveCapabilities(ctx)
	p, hasP := auth.PrincipalFromContext(ctx)
	policyScoped := hasP && p.TokenPolicy != nil

	var prof core.ConnectionProfile
	if connID != "" {
		if _, _, cErr := s.checkConnAccess(ctx, connID, false); cErr != nil {
			return s.toolDbError(ctx, cErr)
		}
		if policyScoped || !caps.AdminConnections {
			// 包 0 防凭据外带硬红线：策略令牌或非连接管理员按 conn_id 测活时，仅允许可选传入 database，
			// 严禁覆盖 driver/host/port/username/password/file_path/ssh/ssl，彻底封死将已加密凭据外带至恶意主机
			if s.store == nil {
				return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
			}
			saved, gErr := s.store.GetConnectionWithSecrets(ctx, connID)
			if gErr != nil {
				return s.toolDbError(ctx, gErr)
			}
			reqProf := parseConnectionProfileArgs(args)
			if (reqProf.Driver != "" && !strings.EqualFold(string(reqProf.Driver), string(saved.Driver))) ||
				(reqProf.Host != "" && !strings.EqualFold(reqProf.Host, saved.Host)) ||
				(reqProf.Port > 0 && reqProf.Port != saved.Port) ||
				(reqProf.Username != "" && reqProf.Username != saved.Username) ||
				reqProf.Password != "" ||
				(reqProf.FilePath != "" && reqProf.FilePath != saved.FilePath) ||
				reqProf.SSL != nil ||
				reqProf.SSH != nil {
				e := core.NewError(core.CodeForbidden, "策略令牌或受限上下文按 conn_id 测活时，仅允许可选指定 database，禁止修改 host/port/driver/username/file_path 或注入 ssh/ssl 参数", nil)
				e.Hint = "为防止已保存的数据库加密凭据被重放至未受信任地址，请仅传 conn_id（及可选 database）"
				return s.toolDbError(ctx, e)
			}
			prof = saved
			if dbOverride := argStr(args, "database"); dbOverride != "" {
				prof.Database = dbOverride
			}
		} else {
			prof = parseConnectionProfileArgs(args)
			prof.ConnID = connID
			// 仅检查调用方自己传入的本地路径（未合并前）
			if err := storage.ValidateConnectionLocalPaths(prof, access.IsAdmin, authOn, s.allowLocalPaths); err != nil {
				return s.toolDbError(ctx, err)
			}
			if err := s.store.MergeSavedSecretsForTestWithPolicy(ctx, &prof, access.UserID, access.IsAdmin, authOn, false); err != nil {
				return s.toolDbError(ctx, err)
			}
		}
	} else {
		// 只读模式或无 admin:connections 权限下严格禁止探测未保存临时连接（防内网 SSRF 与 SQLite 写盘副作用）
		if !caps.AdminConnections {
			e := core.NewError(core.CodeForbidden, "当前上下文缺少 admin:connections 权限，test_connection 仅允许检测已保存连接（请传 conn_id）", nil)
			e.Hint = "请先调用 list_connections 获取已有 conn_id；若需探测未保存的新连接，请由管理员签发开启 admin:connections 的令牌"
			return s.toolDbError(ctx, e)
		}
		prof = parseConnectionProfileArgs(args)
		if err := validateDialectOrHint(prof.Driver); err != nil {
			return s.toolDbError(ctx, err)
		}
		effectiveAdmin := access.IsAdmin && !policyScoped
		if err := storage.ValidateConnectionLocalPaths(prof, effectiveAdmin, authOn, s.allowLocalPaths); err != nil {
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
	if err := s.requireScope(ctx, "save_connection", storage.ScopeAdminConnections); err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.store == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "本地配置仓库未初始化", nil))
	}
	access := s.accessContext(ctx)
	authOn := !access.IncludeAll
	p, hasP := auth.PrincipalFromContext(ctx)
	policyScoped := hasP && p.TokenPolicy != nil
	effectiveAdmin := access.IsAdmin && !policyScoped
	prof := parseConnectionProfileArgs(args)
	if prof.ConnID != "" && !s.isConnectionAllowed(prof.ConnID) {
		return s.toolDbError(ctx, core.NewError(core.CodeForbidden, fmt.Sprintf("连接 %s 不在当前 MCP Server 允许修改的白名单中", prof.ConnID), nil))
	}
	if err := validateDialectOrHint(prof.Driver); err != nil {
		return s.toolDbError(ctx, err)
	}
	if err := s.store.CheckConnectionWritePermission(ctx, &prof, access.UserID, access.Username, effectiveAdmin, authOn, s.allowLocalPaths); err != nil {
		return s.toolDbError(ctx, err)
	}

	testBeforeSave := argBoolDefault(args, "test_before_save", true)
	saveOnFail := argBoolDefault(args, "save_on_fail", false)

	var testRes *core.ConnTestResult
	var testWarning string
	if testBeforeSave && s.drivers != nil {
		testProf := prof.Clone()
		if testProf.ConnID != "" {
			if err := s.store.MergeSavedSecretsForTestWithPolicy(ctx, &testProf, access.UserID, access.IsAdmin, authOn, policyScoped); err != nil {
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
	if err := s.requireScope(ctx, "create_database_or_schema", storage.ScopeSchemaMigrate); err != nil {
		return s.toolDbError(ctx, err)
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

	return s.withSessionModeOpts(ctx, args, mode, true, func(sessID string, meta session.OpenResult, _ bool) CallToolResult {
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
	if err := s.requireScope(ctx, "execute_sql", storage.ScopeDBWrite); err != nil {
		return s.toolDbError(ctx, err)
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

	return s.withEphemeralSessionOpts(ctx, args, true, func(sessID string, meta session.OpenResult, maskSensitive bool) CallToolResult {
		if destructive, reason := detectDestructiveSQL(meta.Dialect, sqlText); destructive {
			if err := s.checkDestructiveAllowed(ctx, "execute_sql "+reason); err != nil {
				return s.toolDbError(ctx, err)
			}
		}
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
								plain := pipeline.FormatValuePlainText(v)
								if maskSensitive {
									colN := ""
									if ri < len(colNames) {
										colN = colNames[ri]
									}
									plain = ai.SanitizeCell("masked_sample", colN, plain)
								}
								vals[ri] = plain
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
		EnvTag:   strings.ToLower(argStr(args, "env_tag")),
		ReadOnly: argBool(args, "read_only"),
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
	multiUserOn := s.enforceMultiUser != nil && s.enforceMultiUser(ctx)
	userID := ""
	var policy *storage.APITokenPolicy
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		userID = p.UserID
		policy = p.TokenPolicy
	}
	all, err := s.store.ListConnectionsForUser(ctx, userID, !multiUserOn)
	if err != nil {
		return nil, err
	}
	out := make([]core.ConnectionProfile, 0, len(all))
	for _, c := range all {
		if !s.isConnectionAllowed(c.ConnID) {
			continue
		}
		if policy != nil {
			lvl, _ := policy.EffectiveConnAccess(c)
			if lvl == "denied" {
				continue
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// checkConnAccess 统一校验连接白名单、多账号可见性、连接级 ReadOnly 硬锁与 API 令牌分级策略，并返回是否要求结果脱敏
func (s *Server) checkConnAccess(ctx context.Context, connID string, requireWrite bool) (core.ConnectionProfile, bool, error) {
	cid := strings.TrimSpace(connID)
	if cid == "" {
		return core.ConnectionProfile{}, false, core.NewError(core.CodeBadRequest, "缺少必需参数 conn_id（请先调用 list_connections 获取）", nil)
	}
	if !s.isConnectionAllowed(cid) {
		return core.ConnectionProfile{}, false, core.NewError(core.CodeForbidden, fmt.Sprintf("连接 %s 不在当前 MCP Server 允许访问的白名单中", cid), nil)
	}
	var prof core.ConnectionProfile
	if s.store != nil {
		multiUserOn := s.enforceMultiUser != nil && s.enforceMultiUser(ctx)
		userID := ""
		if p, ok := auth.PrincipalFromContext(ctx); ok {
			userID = p.UserID
		}
		okAccess, accErr := s.store.CanUserAccessConnection(ctx, cid, userID, !multiUserOn)
		if accErr != nil {
			return core.ConnectionProfile{}, false, accErr
		}
		if !okAccess {
			return core.ConnectionProfile{}, false, core.NewError(core.CodeForbidden, "无权访问他人私有数据库连接: "+cid, nil)
		}
		var gErr error
		prof, gErr = s.store.GetConnection(ctx, cid)
		if gErr != nil {
			return core.ConnectionProfile{}, false, gErr
		}
		if requireWrite && prof.ReadOnly {
			return core.ConnectionProfile{}, false, core.NewError(core.CodeForbidden, fmt.Sprintf("连接 %q (%s) 已启用连接级只读安全硬锁 (read_only=true)，禁止执行任何数据库写操作", prof.Name, cid), nil)
		}
	}

	if p, ok := auth.PrincipalFromContext(ctx); ok && p.TokenPolicy != nil {
		if s.store == nil {
			if p.TokenPolicy.Normalize().DefaultAccess == "denied" {
				return core.ConnectionProfile{}, false, core.NewError(core.CodeForbidden, "当前 API 令牌未授权访问该连接", nil)
			}
			if requireWrite && p.TokenPolicy.Normalize().DefaultAccess != "read_write" {
				return core.ConnectionProfile{}, false, core.NewError(core.CodeForbidden, "当前 API 令牌仅具有只读权限", nil)
			}
			return prof, p.TokenPolicy.DefaultMask, nil
		}
		lvl, mask := p.TokenPolicy.EffectiveConnAccess(prof)
		if lvl == "denied" {
			e := core.NewError(core.CodeForbidden, fmt.Sprintf("当前 API 令牌未授权访问连接 %s", cid), nil)
			e.Hint = fmt.Sprintf("如需申请访问连接 %q，可调用 POST <DBSTUDIO_URL>/api/v1/mcp/grant-requests 在 conn_hints 中填写 match=%q 生成短审批链接交由用户确认", prof.Name, prof.Name)
			return core.ConnectionProfile{}, false, e
		}
		if requireWrite && lvl != "read_write" {
			e := core.NewError(core.CodeForbidden, fmt.Sprintf("当前 API 令牌对连接 %q (%s) 仅具有只读权限 (read_only)，禁止执行写操作", prof.Name, cid), nil)
			e.Hint = fmt.Sprintf("如需申请该连接写权限，可调用 POST <DBSTUDIO_URL>/api/v1/mcp/grant-requests（conn_hints 指定 match=%q, level=\"read_write\"）生成短审批链接请用户在 Web 确认", prof.Name)
			return core.ConnectionProfile{}, false, e
		}
		return prof, mask, nil
	}

	if requireWrite && !s.baseAllowWrite(ctx) {
		return core.ConnectionProfile{}, false, core.NewError(core.CodeForbidden, "当前 MCP Server 处于只读安全模式，禁止执行数据库写操作；请以 --allow-write 启动或签发授权 read_write 的分级 API 令牌", nil)
	}
	return prof, false, nil
}

func (s *Server) withEphemeralSession(ctx context.Context, args map[string]any, fn func(sessID string, meta session.OpenResult) CallToolResult) CallToolResult {
	return s.withSessionModeOpts(ctx, args, session.ModeEphemeral, false, func(sessID string, meta session.OpenResult, _ bool) CallToolResult {
		return fn(sessID, meta)
	})
}

func (s *Server) withEphemeralSessionOpts(ctx context.Context, args map[string]any, requireWrite bool, fn func(sessID string, meta session.OpenResult, maskSensitive bool) CallToolResult) CallToolResult {
	return s.withSessionModeOpts(ctx, args, session.ModeEphemeral, requireWrite, fn)
}

func (s *Server) withSessionMode(ctx context.Context, args map[string]any, mode session.SessionMode, fn func(sessID string, meta session.OpenResult) CallToolResult) CallToolResult {
	return s.withSessionModeOpts(ctx, args, mode, false, func(sessID string, meta session.OpenResult, _ bool) CallToolResult {
		return fn(sessID, meta)
	})
}

func (s *Server) withSessionModeOpts(ctx context.Context, args map[string]any, mode session.SessionMode, requireWrite bool, fn func(sessID string, meta session.OpenResult, maskSensitive bool) CallToolResult) CallToolResult {
	connID := argStr(args, "conn_id")
	_, maskSensitive, err := s.checkConnAccess(ctx, connID, requireWrite)
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	if s.sessions == nil {
		return s.toolDbError(ctx, core.NewError(core.CodeInternal, "会话引擎未初始化", nil))
	}
	dbName := argStr(args, "database")
	if mode == session.ModeMaintenance {
		dbName = ""
	}
	res, err := s.sessions.Open(ctx, session.OpenOptions{
		ConnID:       connID,
		Database:     dbName,
		Mode:         mode,
		RequireWrite: requireWrite,
	})
	if err != nil {
		return s.toolDbError(ctx, err)
	}
	defer s.sessions.Close(context.Background(), res.SessionID)
	return fn(res.SessionID, res, maskSensitive)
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
	case json.Number:
		if iv, err := x.Int64(); err == nil {
			return int(iv)
		}
		if fv, err := x.Float64(); err == nil {
			return int(fv)
		}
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
