# AI-Native 系统参考架构蓝图：MCP / API / Skill / CLI / 细粒度权限 / 自动发现

> 本文沉淀自 **DBStudio v0.4.x** 在真实多租户、跨库、反代（Nginx/通用网关）与多 Agent 客户端（Claude Code / Codex / Cursor / Antigravity / T3 Code）下的完整实战验证。任何需要对外提供 **“人类 Web UI + AI Agent 安全协作”** 的业务或平台系统，均可直接复用这套分层设计与防坑清单。

---

## 一、全局分层总览（核心理念：一套领域内核，多端零漂移投射）

```text
┌────────────────────────────────────────────────────────────────────────────┐
│                           外部消费者（人 + AI）                              │
│  Web 浏览器    │  原生 Streamable HTTP Agent  │  本地 stdio / --remote 代理 │
└───────┬────────┴──────────────┬───────────────┴──────────────┬─────────────┘
        │ Cookie/JWT            │ Bearer pat_xxx               │ stdio JSON-RPC
        ▼                       ▼                              ▼
┌────────────────────────────────────────────────────────────────────────────┐
│                   统一边缘网关与安全防线（withAuth / BasePath）               │
│  1. 免认证自发现层（跟随 MCP 热开关，关闭 404 零指纹）                        │
│     • GET  /mcphow, /llms.txt        → 动态同源精简引导 + 自适应 curl 示例    │
│     • GET  /SKILL.md, /skill         → 内嵌权威专家手册（SHA-256 指纹同步）   │
│     • POST /api/v1/mcp/grant-requests→ 免登录换 <70 字符审批短链（纯内存有界）│
│     • GET  /mcp/downloads/{ticket}   → 256-bit 短期大产物下载（CSP sandbox） │
│  2. 强隔离鉴权层                                                            │
│     • scope_mode=mcp_only 物理封死 /api/v1/* 与 /ws/* 旁路                   │
│     • GET/DELETE 审批单 & 签发/更新 Token 仅限人类登录态（拒一切 PAT）        │
└───────────────────────────────┬────────────────────────────────────────────┘
                                │ 统一 Principal + Fine-Grained Policy
                                ▼
┌────────────────────────────────────────────────────────────────────────────┐
│                   极薄传输层（严禁写业务逻辑与 SQL 拼装）                     │
│   Huma OpenAPI 3.1 REST   │   MCP Server (stdio + Streamable HTTP)   │ CLI │
│   └─ 导出 openapi.json    │   └─ tools/list 按 Scope×资源双重裁剪     │     │
│      └─ 自动生成前端 TS   │   └─ 401/403/Hint 自动指路短链申请与文档  │     │
└───────────────────────────────┬────────────────────────────────────────────┘
                                │
                                ▼
┌────────────────────────────────────────────────────────────────────────────┐
│                  极厚领域层（脱离 HTTP/WS 可直接单测与 CLI 调用）              │
│   Auth/PAT V2 │ 业务领域引擎 │ Schema/DDL 正向生成 │ 流式搬运 │ 统一任务中心  │
└────────────────────────────────────────────────────────────────────────────┘
```

---

## 二、五大支柱落地范式（可直接照搬的工程模板）

### 支柱 1：Agent 自发现 5 层触点（让陌生 AI 零学习成本“自己找到并会用”）

外部 Agent 不可能靠人脑每次把几十个接口背给它，必须建立**“在线 + 本地 + 报错自愈”五层闭环**：

| 触点层级 | 端点 / 命令 | 面向对象 | 核心设计原则 |
| --- | --- | --- | --- |
| **1. 在线精简入口** | `GET /mcphow` & `GET /llms.txt` | 刚拿到 URL 的任意 Agent | 免认证纯函数渲染（**零查库、零泄露版本号/宿主机路径/连接名**）；按请求头同源推导完整反代 URL（防 Host Header Injection）；按是否裸 IP/localhost 自动切换 `curl -fsSL` / `-fsSLk`；**关闭 MCP 开关时直接 404 零指纹** |
| **2. 在线权威手册** | `GET /SKILL.md` & `GET /skill` | 需要深度工作流的 Agent | `go:embed` 单二进制内嵌，确保文档与线上代码版本 **100% 原子同步**；附带 `curl -o ~/.claude/skills/<app>/SKILL.md` 一行同步命令 |
| **3. 报错自指路** | `401 / 403` + 工具 `Hint` | 没 Token 或权限不足的 Agent | 未带 Token 调 `/mcp` 返 `401` + `Link: </mcphow>; rel="help"` + 提示 `POST /api/v1/mcp/grant-requests`；工具因缺 Scope/缺写权被拒时，报错 JSON 的 `hint` 字段**直接给出所需的精确 Scope 与短链扩容入口** |
| **4. CLI 自省与安装** | `<app> mcp --help`<br>`<app> mcp tools --json`<br>`<app> mcp install-skill` | 本机终端 / T3 Code / CI | **无锁只读输出**全量 JSON Schema（不碰本地 SQLite 锁）；`install-skill` 自动探测 Claude/Codex/Gemini/Cursor/OpenCode 目录，用 SHA-256 指纹判定「未改则自动静默升级、人工手改则跳过保护」 |
| **5. 漂移门禁单测** | `guide_test.go` | CI / 研发自身 | **强制单测断言**：`/mcphow` 里的静态工具清单必须与 `DescribeCapabilities()` 暴露的真实工具集 **100% 一致**，新增/删减任意工具未更新引导文档直接编译测试失败 |

---

### 支柱 2：三拓扑统一接入 + 大产物“控制面/数据面分离”

AI Agent 接入一个常驻服务存在 3 种现实拓扑，**绝不能只设计其中一种**：

1. **原生 Streamable HTTP 直连（推荐）**：单端点 `POST/GET /mcp` + `Authorization: Bearer <pat>`（严禁再用旧版 `/sse`）。
2. **本地无锁透明代理 `<app> mcp --remote <url> --token-env <ENV>`**：
   - **解决的痛点**：服务以独立 Linux 用户（`0700` 数据目录）、Docker 容器或远程 VPS 常驻运行时，避免本机 stdio 进程争抢本地库锁、完美复用自签名 TLS 开关，并与 Web 共享同一套连接、会话与后台任务中心。
3. **单机本地 stdio `<app> mcp`**：默认安全只读（或仅允许无副作用本地工作区写），写生产资源须显式 `--allow-write`。

**大产物传输铁律（避免撞穿 LLM 上下文预算墙 & 烧光 Token）**：
- **教训**：把 500KB HTML/SVG/报表塞进 MCP JSON-RPC 文本字段，JSON 转义会再膨胀 8%~15%，直接撞穿上下文截断阈值把尾部标签砍坏（如砍断 `</html>`），还白烧十几万 Token。
- **标准解法（控制面走 JSON-RPC，大载荷走磁盘临时票据）**：
  - 服务端设磁盘临时票据端点 `GET /mcp/downloads/{ticket}`（`0700` 临时目录、256-bit 随机码、5 分钟 TTL、限次读取、总磁盘配额 LRU 淘汰、**绝不驻留堆内存**、文件名纯随机杜绝路径穿越）；
  - **强安全响应头（防同源 XSS 必配！）**：`Content-Disposition: attachment` + `Content-Security-Policy: sandbox` + `X-Content-Type-Options: nosniff` + `Cache-Control: no-store`；
  - **`--remote` 代理拦截落盘**：当 Agent 传 `output_path` 时，本机代理把路径**锁死在本地变量**（绝不信任远端响应路径防恶意服务端诱导写 `~/.ssh`），发往远端改为 `delivery="ticket"`，拿到票据后流式下载至本机并校验 `SHA-256`，仅把 `<1KB` 摘要回传给 LLM；
  - **原生 HTTP 直连**：产物超阈值（如 `160KB`）自动切票据模式返回 `download_url` + 一行 `curl` 落盘命令；对结构化大产物**严禁按字节硬截断破坏闭合结构**，超硬限直接返回合法闭合错误 JSON。

---

### 支柱 3：GitHub 风格 Fine-Grained PAT V2（告别 `--allow-write` 一刀切）

```json
{
  "policy_version": 2,
  "scope_mode": "mcp_only",
  "scopes": ["db:read", "workspace:write", "schema:migrate", "ops:backup"],
  "allow_destructive": false,
  "default_access": "read_only",
  "default_mask": true,
  "env_rules": {
    "dev":  { "level": "read_write", "mask_sensitive": false },
    "prod": { "level": "read_only",  "mask_sensitive": true }
  },
  "conn_policies": {
    "conn_app_dev": { "level": "read_write", "mask_sensitive": false }
  }
}
```

**5 条核心安全红线**：
1. **三层正交模型**：`原子操作域 Scopes` × `资源范围（连接覆盖 > 环境规则 > 默认策略）` × `硬件破坏锁 allow_destructive`（删表/删列/DROP/TRUNCATE/清空必须令牌级+参数级双确认，默认锁死）。
2. **`tools/list` 双重动态裁剪**：按「令牌 Scope × 可见资源的真实读写/脱敏能力」实时裁剪工具列表——没权限的工具连 Schema 都不暴露给模型，既降幻觉又省 Token。
3. **网关硬隔离 `mcp_only`**：默认 PAT 物理封死 `/api/v1/*` 与 `/ws/*`，杜绝令牌绕过 MCP 护栏直调后台 REST 接口；仅 `/mcp` 与 `/mcp/downloads/*` 放行。
4. **防“两跳洗白”硬护栏**：标记了 `mask_sensitive=true` 的资源，禁止导出明文备份或作为跨库传输数据源，防止敏感数据被搬进开发库再明文读取。
5. **独立操作审计表**：每次工具调用记录操作人、令牌 ID、目标资源、风险级别、耗时与状态（敏感连接的 SQL 仅记脱敏指纹）。

---

### 支柱 4：免手动勾选的「短链权限审批流」+ 离线 JSON 兜底 + 原地扩容

> **解决的核心痛点**：权限粒度越细，人类在 Web 上越不知道该点哪、该勾哪几项；用 URL Query 拼全量权限又太长、在终端极易折行截断；而让 Agent 轮询取明文 Token 又有严重凭证劫持风险。

```text
  Agent（无密码，零连接枚举）                   人类管理员（浏览器已登录）
    │                                                │
    │ 1. POST /api/v1/mcp/grant-requests             │
    │    (精简 JSON; 可选带现有 Bearer dbs_pat_ 扩容) │
    │    ← 返回 <70 字符短链 ?grant=grt_xxxxxxxxxxxx  │
    │                                                │
    │ 2. 将短链发给人类 ────────────────────────────► │ 3. 点开登录，GET 申请单
    │    （无网环境则发同构 JSON + ?open=mcp-grant）   │    • 4 级确定性智能匹配真实资源
    │                                                │    • 展示中文白话摘要 + 工具数预览
    │                                                │    • R1~R3 高危项红色独立勾选确认
    │                                                │    • 若带旧 PAT 且同归属人：默认
    │                                                │      「原地更新现有令牌」+ 前后 Diff
    │                                                │ 4. 人工点击确认：
    │                                                │    • 原地更新：客户端免换 Token 热生效
    │ ◄────────── (仅新建时人类手动复制配置) ───────── │    • 或新建：一次性复制带 Token 配置
```

**关键防坑设计**：
- **纯内存有界池（零库 I/O）**：活跃池默认 **30 分钟**（支持 5~60m）、全局 128 上限、单 IP 速率限制 + 单 IP 活跃上限防刷满挤占他人；自然过期移入 **24h 有界只读墓碑池**（上限 256，内存 <800KB），人类晚点开仍可见申请摘要并一键转手动签发。
- **零信息泄露**：`POST` 免登录、绝不查业务库（防枚举连接名）、Body 限 8KB、BiDi 隐形字符清洗、`scope_mode` 强锁 `mcp_only`；`GET/DELETE` 与签发强制人类浏览器会话（拒一切 PAT）；**严禁匿名轮询取走明文 Token**。
- **安全原地扩容铁律**：**绝不在 Body 开放 `token_id`**，只认请求头密码学自证的未吊销 `Bearer pat_...`；硬性校验 `审批人 == 原归属人`（防跨账号借壳越权）并默认做 **Additive Merge 增量合并**（绝不抹掉人工原有连接策略）。

---

### 支柱 5：Schema-First 契约唯一源 & 面向 AI 的高效工具设计法

1. **契约唯一源**：后端 Huma/OpenAPI 3.1 结构体定义 → 导出 `openapi.json` → 自动生成前端 `schema.d.ts`，**禁止手写镜像 DTO**，禁止 `map[string]any` 拆包；MCP Tool Schema 同样严禁复杂 `$ref` 嵌套（确保各家模型 100% 稳定解析）。
2. **减少轮次的 4 类 AI 友好工具范式**：
   - **紧凑批量读**：`mode="compact"` 1 次返回 50 张表完整骨架（替代 50 轮单表调用）；
   - **有界脱敏画像 & 跨表图采样**：内置无索引大表熔断 + 确定性脱敏，输出结构直接兼容下游建模/文档工具；
   - **真引擎零破坏试跑**：`dry_run=true` 预览计划 + 独占连接事务回滚沙盒（100% `ROLLBACK`）；
   - **长任务智能短等待 `wait_seconds`**：短任务 1 次调用拿终态，长任务超 10s 平滑转异步返回 `job_id` 不中断后台执行，配统一 `manage_jobs` 跟进。
3. **CLI `--help` 黄金分层**：把帮助文本按「直接运行（默认安全态）→ 写能力/分级权限提示 → `--remote` 远程代理 → 免登录自发现与审批端点 → `install-skill` → 3 行复制即用配置」排布，人类与 Agent 读一次 ` --help` 即可全懂。

---

## 三、新系统接入快速落地检查表（Checklist）

- [ ] **契约与分层**：核心能力全部沉入领域 Service，HTTP/MCP/CLI 三层极薄，OpenAPI 单一源自动生前端类型。
- [ ] **免登录自发现**：提供 `/mcphow`（同 `/llms.txt`）与 `/SKILL.md`（嵌入二进制），跟随 MCP 开关（关则 404），配防漂移单测。
- [ ] **三拓扑接入**：同时支持 Streamable HTTP `/mcp`、本地 `mcp --remote` 透明代理与单机 `stdio`。
- [ ] **细粒度权限**：实现「原子 Scope × 资源规则 × 破坏锁」PAT，`tools/list` 动态裁剪，默认 `mcp_only` 物理隔离 REST/WS。
- [ ] **短链预填审批**：`POST /api/v1/mcp/grant-requests` 换 `<70` 字符短链（30m TTL + 24h 过期摘要 + 离线 JSON 兜底 + 同归属人原地扩容 Diff）。
- [ ] **大产物下载票据**：超 `160KB` 自动走 `/mcp/downloads/{ticket}`（`0700` 临时文件 + `attachment` + `CSP: sandbox` + `--remote` 本机锁定路径直写校验 SHA-256）。
- [ ] **安全与审计**：独立 MCP 审计日志、防两跳洗白脱敏红线、生产二次确认开关、零外网 CDN 纯离线前端交付。
