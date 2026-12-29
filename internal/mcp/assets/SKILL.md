---
name: dbstudio-mcp
description: 通过 DBStudio 内置 MCP Server 操作 47 种数据库（建连、测活、建库/建模式、自省、只读查询、执行计划、受控 SQL 执行），并完成专业级单库与跨库/跨连接 ER 关系图建模（主库自省表 + 跨库外部只读引用表 + 设计态草稿表 + 业务弱关联/规划外键 + 分层泳道/枚举字典/鸦足记法 + 几何体检 + 精确勾选落库转正 + 多格式导出）。当用户要求分析数据库、设计表结构、画单库或跨库 ER 图、梳理表关系、建库建表或导出数据库设计文档时激活。
---

# DBStudio MCP 专家使用指南

DBStudio 是一体化跨平台 47 方言数据库查询分析、ER 建模与运维平台。所有数据库凭据由本地 SQLite + AES-256-GCM 加密保管，自动复用内置纯 Go SSH 隧道与 SSL 配置，绝不向模型暴露明文密码或私钥。

## 零、自发现与 T3 Code 环境自检接入

- **命令行快速自省**：如不确定当前环境可用的命令或工具，可随时运行 `dbstudio --help`、`dbstudio mcp --help` 或 `dbstudio mcp tools --allow-write --json`（纯无锁静态输出，不触碰数据库）。
- **T3 Code 宿主检测**：如果当前对话里尚未看到 `dbstudio` 提供的 MCP 工具（如 `list_connections` / `create_er_diagram`），在 T3 Code 环境中可先用 `t3_mcp_servers_read` 检查是否已注册；若未注册，可在征得用户确认后调用 `t3_mcp_server_update` 注册本地 stdio 服务：
  - 默认安全模式（业务库只读 + ER 画布可写）：`command: "<path/to/dbstudio>"`, `args: ["mcp"]`
  - 完整读写闭环（解锁建连、建库、写 SQL 与 ER 一键落库转正）：`args: ["mcp", "--allow-write"]`
  - 或接入已开启 `--enable-mcp-http` 的远端服务 URL（`http://<host>:8520/mcp`）。

## 一、权限边界与起手探查

1. **默认安全策略**：
   - **数据库只读**：默认可调用 `list_connections`、`test_connection(conn_id)`、`list_databases`、`list_schemas`、`list_tables`、`describe_table`、`list_routines`、`get_routine_source`、`run_readonly_sql`、`explain_sql`。
   - **ER 画布默认可写**：`create_er_diagram`、`update_er_diagram`、`delete_er_diagram`、`rollback_er_diagram` 仅写入 DBStudio 本地画布，绝不改动业务数据库，默认即开启（可用 `--allow-er-write=false` 关闭）。
   - **业务库写操作（需显式开启 `--allow-write`）**：开启后额外解锁 `save_connection`、`create_database_or_schema`、`execute_sql`、`apply_er_ddl` 及 `test_connection` 临时参数探测。
2. **先查后建**：
   - 总是先调用 `list_connections` 或读取资源 `dbstudio://connections`、`dbstudio://er-diagrams` 了解现状；
   - 查阅全部 47 种准确方言 ID（如 `postgres`/`mysql`/`sqlite`/`dm`/`kingbase`/`mssql`/`oracle`）可读取资源 `dbstudio://dialects`。

## 二、全流程操作闭环（可从任意中间环节切入）

1. **建立与验证连接**：
   - 已有连接：调用 `test_connection(conn_id)` 验证连通性、服务端版本与延迟。
   - 新建连接（需 `--allow-write`）：调用 `save_connection`，默认开启 `test_before_save: true` 先测活再加密保存；支持 `ssl` 与内置纯 Go `ssh` 隧道配置。
2. **创建数据库或模式（需 `--allow-write`）**：
   - 调用 `create_database_or_schema(conn_id, kind="database"|"schema", name, dry_run=true)` 预览 47 方言权威 DDL，确认后 `dry_run=false` 执行。
   - PostgreSQL 系建库自动走维护库会话（无需目标库已存在）；SQLite/Oracle/达梦不支持的语法会返回准确的 `code=UNSUPPORTED` 与 `hint`。
3. **在线自省与分析**：
   - `list_databases` → `list_schemas` → `list_tables` → `describe_table`；
   - `run_readonly_sql` 仅允许单条只读查询（上限 1000 行）；`explain_sql` 输出执行计划与反模式诊断。
4. **专业级 ER 关系图建模**：
   - **纯设计态（无需连接）**：`create_er_diagram` 省略 `conn_id`，设置目标 `driver`（如 `postgres`），传入 `draft_tables`、`relations`（`planned_fk` 规划外键 / `logical` 业务弱关联）、`annotations`（`groupZone` 分组框或 `zone_style="lane"` 横向泳道、`enumCard` 枚举字典、`textNote` 便签、`shapeBadge` 外部组件徽章）。
   - **线上实库 + 混合演进**：传入 `conn_id` + `introspect_tables`（支持 `schema.table` 跨模式）+ `draft_tables` + `relations`。先跑 `infer_er_relations` 可基于命名与类型族启发式推荐缺失弱关联（支持已含跨库表的 ER 图）。
   - **跨库 / 跨连接架构方案拼图**：
     - **混合落库图**（有待建新表的主库）：顶层传主库 `conn_id`/`database`，用 `draft_tables` 规划本库新表，用 `external_tables` 引入其他库/其他连接的只读外部引用表（同实例跨库可省略 `external_tables[].conn_id`；`introspect_all` 默认 `false` 防误拉大库，显式开启上限 50 表）；
     - **独立全景架构图**（多微服务平等梳理）：省略顶层 `conn_id`，全部来源均通过多组 `external_tables` 引入（每组显式传 `conn_id` 与 `database`）；
     - **跨库自然键与防歧义规则**：在 `relations` / `annotations.members` / `node_styles` / `attach_to` / `remove_tables` 中，推荐写 `<db>.<table>`（跨连接连库名也相同时写 `<conn_name>.<db>.<table>`），主库重名表写 `<primary_db>.<table>` 或 `local.<table>`；无重名时裸表名也可直接命中，跨库重名会拒绝瞎猜并返回精确候选提示；涉及外部引用表的连线强制锁定为 `logical`（业务弱关联，不生成物理外键）。
     - 精简示例：
       ```json
       {
         "name": "订单联动用户中心方案",
         "conn_id": "conn-order",
         "database": "order_db",
         "introspect_tables": ["orders"],
         "external_tables": [{"conn_id": "conn-user", "database": "user_db", "tables": ["users"]}],
         "relations": [{"source": "order_db.orders", "target": "user_db.users", "source_column": "user_id", "target_column": "id", "relation_kind": "logical", "cardinality": "N:1"}]
       }
       ```
   - **先演练再落盘**：强烈建议先 `dry_run: true` 检查返回的 `diagnostics`（节点重叠、分组溢出、孤立表、重名歧义、引用不存在列名），零问题后再 `dry_run: false` 落盘，Web 工作台会通过 WebSocket 实时热刷新。
   - **可视化表达建议**：
     - 给不同业务域核心表配置 `accent_color`（`blue|emerald|purple|amber|rose|cyan|slate`）；
     - 关键状态码字段配置 `enumCard` 并用 `attach_to: "orders.status"`（或跨库 `"user_db.users.status"`）精准锚定到对应列；
     - 专业数据库评审可开启 `options.notation: "crowsfoot"` 鸦足记法。
   - **安全增量修改与回滚**：使用 `update_er_diagram` 按自然键幂等修改，默认 100% 保留已有坐标；支持 `add_external_tables` 增量引入跨库表；`refresh_from_db: true` **仅增量刷新画布已有主库及多源外部表（绝不拉入无关表冲爆专题图，且保护保留缺失表快照）**；传入 `expected_updated_at_ms` 防并发覆盖，随时可 `rollback_er_diagram`。
5. **从 ER 蓝图一键安全落库与自动转正（需 `--allow-write`）**：
   - 独立草案图可直接在 `apply_er_ddl` 或 `update_er_diagram` 中后绑定 `conn_id`/`database`/`schema`；
   - **只操作主连接主库**：跨库外部只读引用表自动跳过（列入 `skipped_external_tables`），绝不混入主库建表脚本；
   - 先执行 `diff_er_with_db` 或 `apply_er_ddl(diagram_id, dry_run=true)` 审阅待建草稿表、规划外键与 `has_destructive` 高危标记；
   - 默认 `scope: "safe_additive"` 仅执行新增草稿表与规划外键；也支持 `explicit_selection: true` + `selected_table_ids` + `selected_fk_edge_ids` 精确勾选子集落库（后端自动拓扑重算 DDL，剥离指向未勾选草稿父表的悬空外键）；
   - 执行成功后默认 `auto_refresh: true`，自动将已落库草稿表转正为真实物理表并刷新画布。
6. **多语句 SQL 执行（需 `--allow-write`）**：
   - `execute_sql` 按目标方言词法切分多语句并顺序执行（支持 PG `$$`、`RETURNING` 返回前 200 行）；某条报错立即中止并返回 `executed_count`、`failed_index`、`failed_sql` 与完整 `db_error`（含 `sql_state`/`vendor_code`/`detail`/`hint`/`constraint`）。
7. **多格式交付导出**：
   - 调用 `export_er_diagram` 导出 `mermaid`（跨库实体自动洗净为 `db__table`）、`svg`（离线纯矢量含跨库来源徽标）、`ddl`（47 方言权威 DDL，自动跳过 `logical` 弱关联与外部只读引用表）、`markdown`（含拓扑、弱关联矩阵、带来源标注的数据字典与业务枚举字典）。

## 三、推荐内置 Prompts

支持 MCP Prompts 的客户端可直接调用以下预设工作流：
- `er-full-lifecycle`：从建连/建库/建表到建模/落库转正的完整闭环
- `er-cross-db-architecture`：跨微服务 / 跨数据库 / 数仓分层 ER 架构方案设计
- `er-from-codebase`：结合代码与实库自省补全业务弱关联与枚举字典
- `er-design-blueprint`：设计阶段纯离线 ER 蓝图建模
- `er-audit-and-polish`：既有 ER 图碰撞体检、漂移比对与精修交付
