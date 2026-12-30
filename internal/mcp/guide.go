package mcp

import (
	"fmt"
	"strings"
)

// PublicGuideOptions 公共免认证 MCP 接入引导文档渲染入参（纯值对象，不含任何敏感运行态信息）
type PublicGuideOptions struct {
	MCPEndpointURL        string // 当前实例的 MCP 端点地址，如 "https://host/dbstudio/mcp" 或回退 "/dbstudio/mcp"
	SkillURL              string // 当前实例的 SKILL.md 地址，如 "https://host/dbstudio/SKILL.md" 或回退 "/dbstudio/SKILL.md"
	GrantRequestURL       string // 当前实例的 AI 短链权限申请端点，如 "https://host/dbstudio/api/v1/mcp/grant-requests"
	ManualGrantURL        string // 当前实例的无网粘贴预填入口，如 "https://host/dbstudio/?open=mcp-grant"
	IsSelfSignedCandidate bool   // 当且仅当 HTTPS 且 Host 为裸 IP / localhost 时为 true，用于条件渲染自签名 TLS 提示
}

type guideToolGroup struct {
	Title string
	Items []string
}

// 静态高密度工具索引：由 guide_test.go 强约束单测校验与 DescribeCapabilities(AllowWrite: true) 100% 同步，永不漂移
var publicGuideToolGroups = []guideToolGroup{
	{
		Title: "连接、目录与紧凑自省",
		Items: []string{
			"`list_connections` 列出可见连接",
			"`test_connection` 测活与版本探测",
			"`list_databases` 列出数据库",
			"`list_schemas` 列出模式",
			"`list_tables` 列出表与视图",
			"`describe_table` 整模式紧凑自省(`compact`, 含 `CHECK`/部分索引)或单表完整 DDL(`full`)",
			"`list_sync_profiles` 列出主从/异构同步预设",
		},
	},
	{
		Title: "查询、性能分析、画像与比对（`db:read`）",
		Items: []string{
			"`run_readonly_sql` 只读查询(强制行/字节上限与脱敏)",
			"`run_readonly_batch` 单只读事务批量巡检(1~12 条命名查询一次往返，PG 自动 SAVEPOINT 隔离单条错误)",
			"`explain_sql` 执行计划(支持内核级只读 `analyze=true`)",
			"`list_routines` / `get_routine_source` 查看视图与存储过程源码",
			"`export_data_dictionary` 免建 ER 图直接自省真库/模式导出 4 格式交付级数据字典(`xlsx`/`docx`/`html`/`markdown`，纯元数据零行数据接触，支持 `--remote` 直写与短期下载票据)",
			"`profile_table` 自动脱敏数据画像(行数/NULL 率/分布/样例)",
			"`sample_entity_graph` 沿物理外键与 ER 逻辑边 1~2 跳顺藤摸瓜跨表脱敏采样(防大表熔断，直出 `sample_datasets`)",
			"`analyze_column_impact` 列变更三层影响面反查(物理外键/代码依赖/ER 用例)",
			"`diagnose_sql` SQL 静态反模式与方言踩坑诊断",
			"`dba_inspect` 字符集变量、锁等待与账号权限边界巡检",
			"`compare_endpoints` 双端结构(`schema`)与字典数据(`data`)比对",
			"`search_sql_history` 按库/关键字/状态检索本人历史 SQL(敏感连接自动脱敏)",
			"`manage_snippets` 读写 DBStudio 常用 SQL 片段收藏夹(写需 `workspace:write`)",
		},
	},
	{
		Title: "结构变更、受控写入与 DBA 应急止血（细粒度 Scope + 硬件破坏锁）",
		Items: []string{
			"`alter_table_schema` 47 方言结构化改表(加/改/重命名/删列、索引含 `op_class`/`where_clause`/`concurrently`、`add_checks`/`drop_checks`、外键，`dry_run` 先预览，需 `schema:migrate`)",
			"`create_database_or_schema` 新建库或模式(需 `schema:migrate`)",
			"`compile_routine` 编译/创建存储过程、函数或触发器并回传结构化行号诊断(需 `schema:migrate`)",
			"`test_sql_in_rollback_tx` 独占连接事务回滚沙盒试跑迁移脚本与断言(100% ROLLBACK，需 `db:write`)",
			"`precheck_migration_sql` 迁移 SQL 脚本内核级预检(静态方言诊断 + 三层依赖影响面 + 回滚沙盒内系统目录真自省前后 TableSchema Diff，需 `db:write` 或 `schema:migrate`)",
			"`test_routine` 参数化试跑存储过程/函数(默认 `rollback_after=true` 沙盒回滚+脱敏，需 `db:write`)",
			"`execute_sql` 受控执行单条或多条 DDL/DML(需 `db:write`，受令牌 `allow_destructive` 硬件锁约束)",
			"`dba_terminate_session` 精准取消慢查询(`cancel`)或强断死锁会话(`terminate`，需 `dba:control`，无需写表权限)",
			"`save_connection` 新建/更新加密连接配置(仅管理员 `admin:connections`)",
		},
	},
	{
		Title: "受管备份、恢复、流式传输与双端同步（`ops:backup` / `ops:sync`）",
		Items: []string{
			"`backup_database` 创建一致性 `.dbbak` 受管持久化备份(仅需 `ops:backup` + 源只读，支持纯只读从库备份；源 `mask_sensitive` 自动拒绝防洗白)",
			"`manage_backups` 列出/预检/删除受管 `backup_id` 备份(按归属与源连接权限实时隔离，需 `ops:backup`)",
			"`restore_database` 按 `backup_id` 同/异构恢复(需 `ops:sync`；支持 `dry_run`、`drop_if_exists` 需令牌与参数双 `allow_destructive`、`prod` 需 `confirm_prod_write`)",
			"`transfer_data` 跨库/同库在线流式迁移与单表改名克隆(需 `ops:sync`；支持 `include_data=false` / `insert|skip|upsert`)",
			"`apply_compare_sync` 应用双端 `schema`/`data` 差异同步(`schema:migrate` 或 `ops:sync`；`data` 默认前置备份 `pre_backup_id` 与 Undo 摘要)",
			"`manage_jobs` 查询/跟踪进度/取消/清理后台长任务(`wait_seconds` 短等待超时后接续轮询)",
		},
	},
	{
		Title: "ER 2.0 架构建模与场景用例（`workspace:write` / `schema:migrate`）",
		Items: []string{
			"`list_er_diagrams` / `get_er_diagram` 浏览与读取 ER 图、列安全语义徽标、单模型专题子视图(`views[]`)、`scenarios` 用例及 9 项表设计规范体检(`include_lint=true`)",
			"`create_er_diagram` / `update_er_diagram` / `delete_er_diagram` / `rollback_er_diagram` 建模、单模型多子视图(`views`/`upsert_views`/`remove_view_ids`)、列语义打标、零碰撞避让布局、跨图同构对齐(`align_layout_from_diagram_id`)与闭包同步元数据(`sync_metadata_from`)及回滚",
			"`manage_er_column_templates` 读写全局字段域与标准列组模板(含 5 套只读 `builtin:` 如雪花主键/审计四件套/国密三件套，写需 `workspace:write`)",
			"`list_er_scenarios` / `upsert_er_scenarios` / `delete_er_scenarios` 管理一等业务用例、`steps[]` 分步故事板(含行级 `row_highlights` Diff 高亮)与联动示例数据（支持 `scenario_ids` 过滤与 `patch=true` 局部合并）",
			"`record_scenario_diff` 基于前后快照对比或回滚沙盒试跑 DML 自动录制业务场景行级变更 Diff（绿增/黄改/软删废弃，支持一键写入 ER 图）",
			"`infer_er_relations` / `diff_er_with_db` / `diff_er_diagrams` / `list_er_revisions` 隐式关联推断、库图漂移与工程化迁移脚本/沙盒验算、跨图/跨历史版本对比及视觉 Diff 图/Word 评审单导出",
			"`audit_er_data_integrity` 基于 ER 弱关联边与枚举字典卡对真实库执行有界孤儿键与脏枚举值数据体检（自动兼容软删过滤）",
			"`visualize_sql_on_er` 将只读 SQL 与 `EXPLAIN` 执行计划扫描顺序 ①→②→③、命中索引与全表扫风险叠加渲染到 ER 切片图（SVG/PNG）",
			"`export_er_diagram` 导出 Mermaid/SVG/PNG 视觉自检/DDL/Markdown 手册/离线交互式单文件 HTML/原生 Excel(`xlsx`)/Word(`docx`)/分步故事板连环画(`storyboard_png`/`storyboard_svg`)（支持 `audience_mode=\"business\"` 大白话业务视图、`scenario_id` 或 `view_id` 切片、`--remote` 本机直写与短期票据下载）",
			"`apply_er_ddl` 精确勾选草稿表落库转正(需 `schema:migrate` 授权)",
		},
	},
}

var publicGuidePrompts = []string{
	"`er-full-lifecycle`",
	"`er-from-codebase`",
	"`er-design-blueprint`",
	"`er-cross-db-architecture`",
	"`er-audit-and-polish`",
}

var publicGuideResources = []string{
	"`dbstudio://connections`",
	"`dbstudio://dialects`（及 `dbstudio://dialects/<dialect>` 查单方言踩坑知识）",
	"`dbstudio://er-diagrams`（及 `dbstudio://er-diagrams/<id>`）",
	"`dbstudio://er-column-templates`（只读查看 5 套内置与团队自定义标准列组模板）",
}

// RenderPublicGuideMarkdown 渲染面向外部 AI Agent 与开发者的免认证精简接入指南（同时严格符合 llms.txt 规范）。
// 该函数为无副作用纯函数，绝不读取数据库、不输出版本号、宿主机路径、连接清单或任何服务端开关状态。
func RenderPublicGuideMarkdown(opts PublicGuideOptions) string {
	endpoint := strings.TrimSpace(opts.MCPEndpointURL)
	if endpoint == "" {
		endpoint = "/mcp"
	}
	skillURL := strings.TrimSpace(opts.SkillURL)
	if skillURL == "" {
		skillURL = "/SKILL.md"
	}
	baseRoot := strings.TrimSuffix(endpoint, "/mcp")
	grantURL := strings.TrimSpace(opts.GrantRequestURL)
	if grantURL == "" {
		grantURL = baseRoot + "/api/v1/mcp/grant-requests"
	}
	manualGrantURL := strings.TrimSpace(opts.ManualGrantURL)
	if manualGrantURL == "" {
		if baseRoot == "" {
			manualGrantURL = "/?open=mcp-grant"
		} else {
			manualGrantURL = baseRoot + "/?open=mcp-grant"
		}
	}

	curlFlags := "-fsSL"
	remoteExtra := ""
	selfSignedNote := ""
	if opts.IsSelfSignedCandidate {
		curlFlags = "-fsSLk"
		remoteExtra = `, "--insecure-skip-verify"`
		selfSignedNote = "\n> **自签名 HTTPS 提示**：当前地址疑似裸 IP/本地自签名证书。原生 HTTP 客户端若报 TLS 证书错误，请将网关 CA 加入系统信任，或改用下方 **方式 2（`dbstudio mcp --remote --insecure-skip-verify`）**。\n"
	}

	var b strings.Builder
	b.Grow(4800)

	b.WriteString("# DBStudio MCP\n\n")
	b.WriteString("> 跨平台 47 方言数据库查询分析、紧凑自省、只读真执行计划、事务回滚沙盒、双端比对与 ER 2.0 建模 MCP 服务。所有数据库密码与 SSH 私钥均在服务端加密托管，Agent 侧零明文凭据。\n\n")

	b.WriteString("## 1. 端点与认证\n\n")
	fmt.Fprintf(&b, "- **MCP Endpoint**: `%s`\n", endpoint)
	fmt.Fprintf(&b, "- **预填权限申请 API（免登录换短审批链）**: `POST %s`\n", grantURL)
	b.WriteString("- **Transport**: `streamable-http`（**单端点 POST/GET `/mcp`，严禁拼接旧版 `/sse`**）\n")
	b.WriteString("- **Authentication**: 请求头携带 `Authorization: Bearer dbs_pat_<token>`\n")
	b.WriteString("- **安全红线**: **严禁向用户索要 DBStudio 登录账号或密码**！当未持有 `dbs_pat_` 或现有令牌权限不足时，**强烈推荐**先调用下方预填权限申请 API 生成 `<70` 字符的极短审批链接交由用户点开登录确认，避免用户手动寻找勾选 8 项 Scope 与连接覆盖矩阵。\n")
	if selfSignedNote != "" {
		b.WriteString(selfSignedNote)
	}

	b.WriteString("\n## 2. 推荐：免手动勾选的一键预填权限短链（冷启动与原地扩容/续期首选）\n\n")
	b.WriteString("Agent 按最小权限原则提交一段精简 JSON，服务端（纯内存，默认 **30 分钟**有效，过期后 24 小时内仍保留只读摘要供一键转手动签发）立即返回极短审批链接 `approve_url`（如 `?grant=grt_xxxxxxxxxxxx`）。\n")
	b.WriteString("**原地扩容/续期免换 Token**：若当前已有未吊销（含自然过期）的 `dbs_pat_`，在下方请求中附带 `-H \"Authorization: Bearer <现有令牌>\"`，原令牌归属人登录确认后可一键**原地更新策略/续期**，客户端无需修改配置文件即可热生效：\n\n```bash\n")
	fmt.Fprintf(&b, "curl %s -X POST %q \\\n", curlFlags, grantURL)
	b.WriteString("  -H \"Content-Type: application/json\" \\\n")
	b.WriteString("  -d '{\n")
	b.WriteString("    \"name\": \"AI 开发工作台令牌\",\n")
	b.WriteString("    \"agent_name\": \"Claude Code\",\n")
	b.WriteString("    \"reason\": \"分析开发库结构、维护 ER 图与验证迁移脚本\",\n")
	b.WriteString("    \"scopes\": [\"db:read\", \"workspace:write\", \"schema:migrate\", \"ops:backup\"],\n")
	b.WriteString("    \"default_access\": \"read_only\",\n")
	b.WriteString("    \"default_mask\": true,\n")
	b.WriteString("    \"env_rules\": { \"prod\": { \"level\": \"read_only\", \"mask_sensitive\": true } },\n")
	b.WriteString("    \"conn_hints\": [\n")
	b.WriteString("      { \"match\": \"app_dev\", \"level\": \"read_write\", \"mask_sensitive\": false }\n")
	b.WriteString("    ],\n")
	b.WriteString("    \"allow_destructive\": false,\n")
	b.WriteString("    \"ttl_days\": 30\n")
	b.WriteString("  }'\n```\n\n")
	b.WriteString("- **返回结果**：JSON 包含 `approve_url`（`<70` 字符，永不折行截断）、`expires_in_seconds`（默认 1800 秒，可传 `expires_in_seconds` 在 300~3600 秒内自定义）与 `upgrade_bound`（是否已绑定原地扩容）。**请直接把 `approve_url` 发给用户点击登录确认**，签发页会提供一键复制 `dbs_pat_` 及已自动填好令牌的 MCP 配置。\n")
	b.WriteString("- **可用 `preset` 一键预设（可选）**：`readonly_analyst` | `er_architect` | `app_developer` | `backup_inspector` | `dba_release`；与 `scopes`/`conn_hints` 混用时自定义项优先覆盖。\n")
	b.WriteString("- **8 大原子 `scopes`**：`db:read`（查库/自省/画像/比对/只读 ER）、`workspace:write`（本地 ER 建模/场景/片段）、`schema:migrate`（改表/建库/编译过程/ER 落库）、`db:write`（写 SQL/回滚沙盒/试跑过程）、`ops:backup`（只读逻辑备份）、`ops:sync`（恢复/传输/数据同步）、`dba:control`（杀慢查询/死锁）、`admin:connections`（新建连接，仅管理员）。\n")
	b.WriteString("- **参数注意**：`reason` 必填（≤280 字）；`conn_hints[].match` 可填连接名/库名/ID（≤16 条，人类登录后自动匹配）；`scope_mode` 强制锁死 `mcp_only`；`allow_destructive` 默认 `false`（非必要切勿请求 `true` 或 `prod` 写权限）。\n")
	fmt.Fprintf(&b, "- **无网纯聊天兜底**：若当前对话环境无法执行 `curl` 访问服务端，请直接把上述同一份 JSON 代码块输出给用户，并提示用户打开 `%s` 粘贴一键预填确认。\n", manualGrantURL)

	b.WriteString("\n## 3. 快速接入模板（拿到 `dbs_pat_` 后）\n\n")
	b.WriteString("### 方式 1：原生 Streamable HTTP 直连（推荐）\n\n")
	b.WriteString("Claude Code CLI：\n\n```bash\n")
	fmt.Fprintf(&b, "claude mcp add --transport http dbstudio %q \\\n  --header \"Authorization: Bearer <DBSTUDIO_API_TOKEN>\"\n", endpoint)
	b.WriteString("```\n\n")
	b.WriteString("通用客户端 JSON（Cursor / Codex / OpenCode 等）：\n\n```json\n")
	fmt.Fprintf(&b, "{\n  \"mcpServers\": {\n    \"dbstudio\": {\n      \"url\": %q,\n      \"headers\": {\n        \"Authorization\": \"Bearer <DBSTUDIO_API_TOKEN>\"\n      }\n    }\n  }\n}\n", endpoint)
	b.WriteString("```\n\n")

	b.WriteString("### 方式 2：本地 `dbstudio` 无锁 stdio 代理（适合仅支持 stdio 或自签名 HTTPS 环境）\n\n```json\n")
	fmt.Fprintf(&b, "{\n  \"mcpServers\": {\n    \"dbstudio\": {\n      \"command\": \"dbstudio\",\n      \"args\": [\"mcp\", \"--remote\", %q, \"--token-env\", \"DBSTUDIO_API_TOKEN\"%s],\n      \"env\": {\n        \"DBSTUDIO_API_TOKEN\": \"<DBSTUDIO_API_TOKEN>\"\n      }\n    }\n  }\n}\n", endpoint, remoteExtra)
	b.WriteString("```\n\n")

	b.WriteString("### 方式 3：一键同步完整 `SKILL.md` 到本机 Agent\n\n```bash\n")
	fmt.Fprintf(&b, "# 按需替换目标目录：~/.claude/skills | ~/.agents/skills | ~/.gemini/config/skills | ~/.cursor/skills | ~/.config/opencode/skills\n")
	fmt.Fprintf(&b, "mkdir -p ~/.claude/skills/dbstudio-mcp && curl %s %q -o ~/.claude/skills/dbstudio-mcp/SKILL.md\n", curlFlags, skillURL)
	b.WriteString("```\n\n")

	b.WriteString("## 4. 能力与工具速览\n\n")
	b.WriteString("接入 `/mcp` 后通过 `tools/list` 获取精确 JSON Schema（服务端按令牌权限自动裁剪可见工具）：\n\n")
	for _, g := range publicGuideToolGroups {
		fmt.Fprintf(&b, "### %s\n", g.Title)
		for _, item := range g.Items {
			fmt.Fprintf(&b, "- %s\n", item)
		}
		b.WriteString("\n")
	}

	b.WriteString("- **内置 Prompts**: " + strings.Join(publicGuidePrompts, "、") + "\n")
	b.WriteString("- **内置 Resources**: " + strings.Join(publicGuideResources, "、") + "\n\n")

	b.WriteString("## 5. 完整工作流文档\n\n")
	fmt.Fprintf(&b, "- [DBStudio MCP 完整专家操作手册 (SKILL.md)](%s): 包含批量紧凑自省、事务回滚沙盒验算、ER 2.0 `scenarios` 业务场景用例建模、零碰撞布局与落库转正的完整工作流规范。\n", skillURL)

	return b.String()
}
