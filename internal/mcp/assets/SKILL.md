---
name: dbstudio-mcp
description: 通过 DBStudio 内置 MCP Server 操作 47 种数据库（建连、测活、整模式紧凑自省、自动脱敏画像、方言诊断、内核只读真执行计划、事务回滚沙盒验算、双端结构/数据比对与一键同步、受管逻辑备份/恢复/流式跨库传输、列变更影响面反查与受控 SQL 执行），并完成专业级 ER 2.0 建模（主库自省 + 跨库外部引用表 + 草稿表 + 一等业务场景用例 scenarios + 零碰撞自动避让布局 + 跨图同构对齐 + PNG 视觉自检 + 精确勾选落库 + 多格式导出）。当用户要求分析数据库、排障比对、备份恢复、跨库迁移同步、验证迁移脚本、设计表结构、画带业务用例与示例数据的 ER 图或导出数据库架构手册时激活。
---

# DBStudio MCP 专家使用指南

DBStudio 是一体化跨平台 47 方言数据库查询分析、ER 建模与运维平台。所有数据库凭据由本地 SQLite + AES-256-GCM 加密保管，自动复用内置纯 Go SSH 隧道与 SSL 配置，绝不向模型暴露明文密码或私钥。

## 零、接入模式与分级权限令牌（`dbs_pat_`）

- **命令行自发现**：运行 `dbstudio mcp --help` 或 `dbstudio mcp tools --allow-write --json` 可无锁查看全量工具 Schema。
- **三种接入拓扑**：
  1. **无锁透明远程代理（服务常驻/跨系统用户/Docker/VPS 首选）**：
     当 DBStudio 以独立用户（如 `dbstudio`）常驻运行 Web 服务时，使用 `dbstudio mcp --remote http://127.0.0.1:8520 --token-env DBSTUDIO_API_TOKEN` 透明转发到服务端 `/mcp`，完全不碰本地 `data/` 锁，无缝共享 Web UI 里的全部连接与 ER 图。
  2. **Streamable HTTP 直连**：连接 `http://<host>:8520/mcp` 并携带 `Authorization: Bearer dbs_pat_...`（Web 设置页可一键热开启 `/mcp` 端点）。
  3. **单机本地直连 stdio**：`dbstudio mcp`（默认业务库只读 + ER 画布/片段收藏夹可写；加 `--allow-write` 解锁业务库写能力）。
- **GitHub 风格细粒度权限令牌（`dbs_pat_` V2）与「一键预填短链审批流」**：
  - 管理员可在 Web「访问安全 → MCP 接入」按 5 大预设或 **8 大原子 Scope**（`db:read` / `workspace:write` / `schema:migrate` / `db:write` / `ops:backup` / `ops:sync` / `dba:control` / `admin:connections`）+ **环境/连接规则** + **硬件级破坏锁 `allow_destructive`** 签发令牌。MCP `tools/list` 按「Scope × 可见连接真实读写/脱敏能力」双重动态裁剪。
  - **强烈推荐 · 帮用户免去手动勾选的「短链权限申请 API」**（冷启动取首枚令牌与**原令牌原地扩容/续期**均适用，**严禁索要登录密码**）：
    1. 向 `POST <DBSTUDIO_URL>/api/v1/mcp/grant-requests` 提交精简最小权限 JSON（含 `name`、`reason`、`scopes` / `preset`、`default_access`、`default_mask`、`env_rules`、`conn_hints: [{"match":"app_dev","level":"read_write","mask_sensitive":false}]`、`allow_destructive: false`、`ttl_days: 30`、`expires_in_seconds?: 1800`）；若已持有未吊销（含自然过期）的现有 `dbs_pat_`，附带 `-H "Authorization: Bearer <原令牌>"` 即可自动绑定**原地扩容/续期（同归属人确认后免更换 Token 立即热生效）**；
    2. 服务端免登录返回 `<70` 字符的极短链接 `approve_url`（默认 30 分钟有效，过期后 24 小时内登录仍可查看申请摘要并一键转手动签发，防终端截断、零数据库连接名泄露）；
    3. 把 `approve_url` 发给用户在浏览器点开登录，Web 会自动预填勾选并智能匹配真实连接（扩容时高亮前后策略 Diff），人工审阅一键确认即可热更新原令牌或复制新 `dbs_pat_` 与配置；
    4. 若当前处于无网纯聊天环境无法执行 `curl`，直接将同一份 JSON 代码块输出给用户，请其打开 `<DBSTUDIO_URL>/?open=mcp-grant` 粘贴一键预填确认。

## 一、高效探查与零破坏 SQL 验算闭环（少走 80% 弯路）

1. **批量高密度自省与免建图直出数据字典（1 次替代 30 次）**：
   - 先调 `list_connections` 获取 `conn_id`；
   - **面对多表或整模式**：直接调 `describe_table(conn_id, mode="compact")`（或传 `tables=[...]`，单次上限 50 表，PG/Kingbase/MySQL 自动启用 6-SQL 批量加速），一次拿齐紧凑列签名、主键、**部分唯一索引 `WHERE` 谓词与操作符类 `OpClass`**、外键、**`CHECK` 约束表达式**、近似行数与注释！
   - 需要单表完整 JSON 与权威 `CREATE TABLE` DDL 时调 `describe_table(conn_id, table="xxx", mode="full")`。
   - **直接交付真库数据字典（仅需 `db:read`，无需先建 ER 图）**：调 `export_data_dictionary(conn_id, database?, schema?, tables?, format="xlsx"|"docx"|"html"|"markdown", output_path?)`，纯元数据自省零业务行接触，原生直出 4 Sheet Excel 或 Word 架构说明书（`--remote` 代理与本地 stdio 自动本机落盘零 Token，远端直连自动生成 5 分钟下载票据）。
2. **单表画像 `profile_table` & 跨表顺藤摸瓜脱敏采样 `sample_entity_graph`**：
   - 摸清单表数据分布：调 `profile_table(conn_id, table)` 零全表扫描返回行数、NULL 率、低基数枚举 Top 频次、索引极值范围及自动脱敏样例；
   - **跨表排障或造 ER 场景示例数据**：调 `sample_entity_graph(conn_id, anchor_table, anchor_key={"id": 1001}, diagram_id?, max_hops=1..2)`，自动沿物理外键 + ER 逻辑弱关联做分层 BFS 批量 `IN` 采样，内置无索引反向大表自动熔断与确定性脱敏（保留跨表同值联动高亮），直接输出兼容 `upsert_er_scenarios` 的 `sample_datasets`！
3. **方言踩坑预检与 DBA 巡检**：
   - 写国产库（`kingbase`、`dm`、`opengauss`、`oceanbase-mysql` 等）迁移 SQL 前，先读资源 `dbstudio://dialects/<dialect>` 或调 `diagnose_sql(dialect, sql, lookup_keyword)` 获取方言特有规则（如 `varchar_pattern_ops`、空串变 NULL、隐式提交）与静态反模式体检；
   - 调 `dba_inspect(conn_id)` 一次查清数据库排序规则/字符集核心变量、活跃锁等待会话与当前账号权限边界。
4. **双端环境比对 `compare_endpoints`**：
   - 核对跨 Schema 或开发 vs UAT/生产差异时，调 `compare_endpoints(kind="schema"|"data", source={...}, target={...})` 直接产出结构差异或字典表行级差异（大表无 `WHERE` 自动安全熔断，敏感连接差异行自动脱敏）。
5. **内核只读真执行计划 & 事务回滚沙盒（迁移脚本神器）**：
   - **单只读事务批量巡检（1 次代替 10 次）**：调 `run_readonly_batch(conn_id, queries=[{name, sql, limit?}, ...])` 在同一内核只读事务内顺序跑最多 12 条命名只读查询（PG 自动套用 `SAVEPOINT` 隔离单条报错），一次拿齐多表行数、迁移历史与状态分布；
   - **实测索引命中 & SQL 路径叠加 ER 图**：调 `explain_sql(conn_id, sql, analyze=true, timeout_ms=3000)`，或调 `visualize_sql_on_er(diagram_id, sql, analyze=true, format="png")` 直接把执行顺序 `①→②→③`、命中索引与全表扫描高风险画在 ER 切片图上；
   - **零残留迁移脚本验算与内核级预检**：对已授权 `read_write` 的开发/测试库，调 `test_sql_in_rollback_tx(conn_id, sql, assertions=[...])`，或调 `precheck_migration_sql(conn_id, sql)` 一次串联静态方言诊断 + 三层依赖影响面 + 回滚沙盒内系统目录真自省前后 `TableSchema Diff`（PG/Kingbase/openGauss/SQLite/MSSQL 100% 强制 `ROLLBACK` 零残留；MySQL/Oracle/达梦自动安全降级）。
6. **变更影响面全景反查 `analyze_column_impact`**：
   - 修改或删除表/列前调用一次，同时反查三层依赖：① 物理层（入向子表外键、含部分索引 `WHERE` 的索引、`CHECK`、生成列）；② 代码层（依赖它的视图/物化视图/触发器/函数/存储过程，PG/Kingbase 直查 `pg_depend` 目录级精确依赖）；③ 文档层（所有引用它的 ER 弱关联、枚举卡与 `scenarios` 业务场景用例）。
7. **沉淀巡检片段与历史回溯（`manage_snippets` / `search_sql_history`）**：
   - 排查完复杂问题后，调 `manage_snippets(action="save", title="...", sql="...")` 把常用一致性巡检 SQL 存入 DBStudio 收藏夹；需要追溯历史排查记录时调 `search_sql_history(keyword=..., conn_id=...)`（严格本人隔离，敏感连接自动输出脱敏 SQL 指纹）。
8. **结构化安全改表、过程编译/试跑与 DBA 应急止血**：
   - **47 方言结构化改表**：调 `alter_table_schema(conn_id, table, add_columns/modify_columns/rename_columns/drop_columns/add_indexes[含 op_class/where_clause/concurrently/with_params]/add_checks[含 not_valid]/drop_checks/add_foreign_keys, dry_run=true)` 走权威 `TableSchema Diff + DdlEmitter` 正向生成安全 DDL（删列受 `allow_destructive` 硬件锁保护；不支持部分唯一索引的方言自动阻断防建出全表唯一索引）；
   - **存储过程/函数编译与沙盒试跑**：调 `compile_routine` 编译函数/过程并获取精准行号诊断，调 `test_routine` 参数化试跑（默认 `rollback_after=true` 事务回滚，敏感连接结果自动脱敏）；
   - **DBA 精准止血（`dba:control`）**：无需写表权限即可在发现锁阻塞/慢查询时调 `dba_terminate_session(conn_id, pid, mode="cancel"|"terminate")` 取消查询或强断会话（生产强断须 `confirm_prod_terminate=true`）。

## 二、受管备份、恢复、跨库传输、比对同步与后台任务（运维闭环）

按细粒度原子 Scope 独立授权，全部内建严格安全护栏：
- **纯只读从库巡检备份（`ops:backup`）**：`backup_database` 与 `manage_backups` 仅需 `ops:backup` + 源库只读（非脱敏）权限，无需给业务库开放写权限；
- **写入/恢复/跨库同步（`ops:sync` / `schema:migrate`）**：`restore_database`、`transfer_data`、`apply_compare_sync` 需对应 Scope 与目标库 `read_write` 权限，且受令牌级硬件破坏锁 `allow_destructive` 制约。

1. **防「两跳洗白」源端脱敏硬红线**：
   - 若源连接启用了 `mask_sensitive=true`，服务端硬拦截 `backup_database`、`transfer_data(include_data=true)`、`apply_compare_sync(kind="data")` 以及对对应历史明文备份的预检/恢复，防止敏感数据经由非脱敏开发库明文流出（纯表结构迁移 `include_data=false` / `kind="schema"` 仍可放行）。
2. **持久化受管备份与恢复（`backup_database` / `manage_backups` / `restore_database`）**：
   - 备份产物统一原子持久化在服务端受管目录 `<dataDir>/backups/<backup_id>.dbbak`（自带周期性磁盘剩余水位熔断，绝不接收/泄露宿主机绝对路径），Web 端与本地 stdio 互通；
   - 大变更前先调 `backup_database(conn_id, tables=[...])` 获取 `backup_id`；恢复前先调 `manage_backups(action="inspect", backup_id=...)` 或 `restore_database(..., dry_run=true)` 预览目标方言 DDL 与行数；
   - 涉及删表（`drop_if_exists=true`）须显式传 `allow_destructive=true`；目标连接标记 `env_tag="prod"` 时强制要求 `confirm_prod_write=true` 经用户确认防源/目填反。
3. **跨库流式传输与双端比对同步（`transfer_data` / `apply_compare_sync`）**：
   - `transfer_data` 支持整库/多表/单表改名克隆（`target_table`）及 `insert` / `skip` / `upsert` 冲突策略；
   - `apply_compare_sync(kind="schema"|"data")` 内部实时重跑权威 Diff（绝不接收手拼 SQL）：`schema` 默认跳过所有 `DROP`（需 `allow_destructive=true` 解锁）；`data` 默认开启 **`backup_before_sync=true`**（自动登记受管 `pre_backup_id`）、默认关闭 `include_delete`、自带大表无 `WHERE` 熔断，完成后返回结构化 `audit_summary` 与前 15 条 LIFO `undo_preview_sql` 摘要。
4. **智能短等待（`wait_seconds`）与后台任务管控（`manage_jobs`）**：
   - 重型工具默认等待 `wait_seconds=10` 秒（范围 `0~30`）：短任务 1 次调用直接返回终态结果；长任务超时**绝不中断后台执行**，平滑返回 `completed: false` 与 `job_id`，随后通过 `manage_jobs(action="get"|"cancel"|"list"|"delete")` 跟进。
   - **生命周期提示**：本地 `stdio` 进程内运行的后台任务会随客户端关闭管道自动结束；跨会话长耗时迁移或需与 Web 任务中心共享实时进度时，推荐使用 HTTP `/mcp` 或 `dbstudio mcp --remote`。

## 三、专业级 ER 2.0 建模（含一等场景用例、零碰撞布局与视觉自检）

1. **一等业务场景用例与联动示例数据（`scenarios[]`）**：
   - 在 `create_er_diagram(scenarios=[...])` 一步带齐，或用独立工具 `upsert_er_scenarios` / `list_er_scenarios` / `delete_er_scenarios` 批量维护（**底层独立表存储，绝不触发主画布 `updated_at_ms` 乐观锁冲突**，Web 端局部无打扰热刷新）：
     - `bindings`：多对多绑定 `{target, columns[], role}`。用户在 Web 右侧抽屉点开该用例时，左侧画布自动激活 **零重渲染 CSS 聚光灯**（无关表暗化、高亮绑定表与关联边、并在紧凑模式下自动临时展开聚焦列）；
     - `markdown`：支持 GFM 表格、`sql` 代码块（Web 端带一键跳查询台试跑）及 **`[[table]]` / `[[table.column]]` / `[[table.column|别名]]` 行内引用**（点击画布自动平滑飞镜居中并脉冲闪烁该列）；
     - `sample_datasets`：结构化多表联动示例数据 `{table, caption, highlight_columns[], rows[]}`（Web 端点击任意主键值自动跨表高亮所有关联外键单元格，且后端自动校验列名与 `enumCard` 枚举码值防漂移！）；
     - `steps[]`：可选分步演练故事板 `{title, note, focus_tables[], focus_columns[], highlight_datasets[], row_highlights?: [{dataset_index, row_index, kind:"added"|"modified"|"deprecated", changed_columns[], note?}]}`，Web 右侧抽屉与离线 HTML 均支持行级绿增/黄改单列/灰删删除线演示，并配合「仅看相关」聚光隔离一键隐藏无关表。
   - **字段安全语义徽标与中文注释**：草稿表列或 `update_er_diagram(column_tags=[...])` 支持给列标注 `encrypted`（密文）、`blind_index`（盲索引）、`masked`（脱敏）、`immutable`（不可变）、`business_key`（稳定业务键），`refresh_from_db` 自动保留，画布与 SVG/Markdown/HTML 导出全链路可见；Web 端单表/全图「备注」开关与右侧检视抽屉直接读取数据库 `COMMENT ON TABLE / COLUMN`（及草稿表 `comment`），AI 建表或建草稿时应尽量补齐中文 `comment` 以便人机协同阅图；用户在 Web 端设置的单对象锁定（`locked`）、无框组合（`bundleId`）与画布布局锁（`options.layoutLocked`）在 `update_er_diagram` 增量更新时自动无损保留。
2. **零碰撞自动避让、跨图同构对齐与闭包元数据同步**：
   - `create_er_diagram` / `update_er_diagram` 默认开启 `avoid_overlaps: true`：附着 `enumCard` 自动遵守「同组要么全内含避开标题栏、要么全外置不骑墙」定律，`textNote` 按中文宽度 `[240, 520]` 自适应并软折行，`visual_audit` 同步检测 `group_header_collisions` 与 `border_crossings`；
   - 维护多套同构图（如多微服务共享底座或 `v1` vs `v2` 演进图）时，可同时传入 `align_layout_from_diagram_id`（复用坐标与分组色系）与 `sync_metadata_from: {diagram_id, include:["column_tags","enum_cards","scenarios"]}`（按目标画布严格闭包继承共享安全徽标、枚举卡与共享底座场景，自动跳过源图专属表场景防脏同步），并可在 Web 打开**双 ER 图并排视口联动 Diff 视图**。
3. **单模型多子视图（Saved Lenses）与全局字段域标准列组模板**：
   - **单模型专题子视图**：画完 30+ 表大图后，可在 `create_er_diagram(views=[...])` 或 `update_er_diagram(upsert_views=[...], remove_view_ids=[...])` 中按表名/跨库自然键创建多个专题子视图（如「仅 RBAC」「仅订单域」），底层与全量画布 100% 共享表定义、支持子视图专属坐标覆写，调用 `get_er_diagram` 可查看 `views[]` 摘要，`export_er_diagram(view_id="...")` 支持按子视图一键导出聚焦 PNG/SVG/HTML/Excel/Word；
   - **全局字段域与标准列组模板**：建草稿表前先调 `manage_er_column_templates(action="list")` 或读资源 `dbstudio://er-column-templates`，对齐团队内置 5 套只读列组（雪花主键、审计四件套、逻辑删除+乐观锁、多租户归属、国密敏感字段三件套）及自定义列组规范；也可通过 `manage_er_column_templates(action="upsert"|"delete")` 为团队沉淀新的标准列组模板。
4. **跨库 / 跨连接拼图与自然键消歧**：
   - 顶层 `conn_id` 管主库表与 `draft_tables`，`external_tables` 引入跨库/跨连接只读外部引用表（不混入主库 DDL）；跨库重名表用 `<db>.<table>`、`<conn_name>.<db>.<table>` 或 `local.<table>` 消歧。
5. **多模态视觉自检、规范体检、单场景/子视图切片与零截断大产物落盘**：
   - 画完大图后可调用 `get_er_diagram(diagram_id, view="none"|"summary", include_diagnostics=true, include_lint=true)` 一次拿齐拓扑、几何碰撞、空枚举卡检查与 9 项表设计规范体检（含结构/文档/索引三维子分与软删部分索引区分，默认折叠长缺注释列防超 64KB）；调用 `update_er_diagram(auto_fix_overlaps=true)` 最小扰动推开重叠表卡片；调用 `upsert_er_scenarios(patch=true)` 仅局改 `steps[].row_highlights` 而不重发全文；调用 `record_scenario_diff` 自动录制前后行级变更 Diff；调用 `audit_er_data_integrity(ignore_values=["0"])` 巡检逻辑弱关联孤儿键与枚举卡脏码值（支持过滤系统哨兵值）；调用 `diff_er_diagrams` 对比双图或跨历史版本并导出视觉 Diff PNG / Word 变更评审单；
   - **面向业务方/小白的分层架构讲解交付**：`export_er_diagram` 完整支持四层金字塔讲解：① **`zoom_level="domain"`** 导出 L0 领域鸟瞰总览图（模块卡+聚合协作箭头）；② **`audience_mode="business"`** + **`show_guardrails=true`**（自动提炼 `CHECK`/部分唯一/不可变防呆红线）+ **`show_row_counts=true`**（实时目录体量冷热角标，自动无碰撞下推）；③ **`format="storyboard_png"`**（支持 `step_index=1..N` 单步 1080px 全宽聚焦与 `record_scenario_diff` `expect_error=true` 录制的红盾物理拦截步骤）与 **`format="storyboard_gif"`**（循环演示动图）；④ **`format="deck_html"`** 一键导出可键盘翻页的离线架构宣讲演示文稿，以及内置研发/大白话秒切与自动播放的 `format="html"` 交互手册！
6. **从 ER 蓝图安全落库转正（需业务库写权限）**：
   - 先调 `diff_er_with_db(diagram_id, include_ddl=false)` 先看轻量漂移表清单，或加 `emit_migration_script=true, verify_in_sandbox=true` 一键生成 `Vxxx__*.sql` 增量脚本并在回滚沙盒实测通过，再调 `apply_er_ddl`（支持 `scope="safe_additive"` 或 `explicit_selection=true` 精确勾选子集），落库后自动转正草稿表并同步重映射场景引用零断链。

## 四、推荐内置 Prompts

- `er-full-lifecycle`：从建连/建库/建表到建模/场景编写/落库转正完整闭环
- `er-cross-db-architecture`：跨微服务 / 跨数据库 ER 架构方案拼图
- `er-from-codebase`：结合代码与实库自省补全弱关联、枚举字典与核心业务用例
- `er-design-blueprint`：纯离线 ER 蓝图与场景示例数据设计
- `er-audit-and-polish`：既有 ER 图碰撞体检、场景防漂移校验与精修交付
