<div align="center">

# DBStudio

**新一代跨平台通用数据库查询、建模、异构比对与运维工作台**

**零 CGO 静态单二进制 · 零外网 CDN · 47 种数据库方言 · 生产级异构割接与 `.dbpatch` 精确回滚**

[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](./LICENSE)
[![Go](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![React](https://img.shields.io/badge/React-19-61DAFB?logo=react&logoColor=black)](https://react.dev/)
[![Platform](https://img.shields.io/badge/Arch-amd64%20%7C%20arm64%20%7C%20loong64-emerald)](#快速开始)

[简体中文](./README.md) · [English](./README_EN.md) · [更新日志](./CHANGELOG.md) · [贡献指南](./CONTRIBUTING.md) · [安全策略](./SECURITY.md)

</div>

---

## 为什么选择 DBStudio？

DBStudio 采用 **Go 单二进制（内嵌 React 19 前端 + WebSocket 流式内核 + CLI）** 架构，既可以作为轻量本机桌面 Web 工具开箱即用，也可以单文件丢到内网服务器/信创堡垒机离线运行：

- **真正单二进制零依赖**：`CGO_ENABLED=0` 纯 Go 编译，所有前端脚本、样式与图标全部内嵌，**无外网 CDN、无运行时环境依赖**，原生支持 Linux（`amd64 / arm64 / loong64 龙芯`）、Windows 与 macOS。
- **主流 + 国产数据库全覆盖（47 种方言）**：纯 Go 原生直连 MySQL / PostgreSQL / SQL Server / Oracle / 达梦 DM8 / SQLite / ClickHouse，完整适配人大金仓 KingbaseES、openGauss / GaussDB、TiDB、OceanBase、Doris、StarRocks、PolarDB 等，并提供零 CGO `purego` 通用 ODBC 桥接。
- **为生产异构割接而生（双向比对工作室）**：
  - 实测支持 **600 万+ 行并发流式比对**（单机 ~6.8 万行/秒），支持**数据库 / CSV·XLSX·JSON 文件 / `.dbbak` 备份包**三源统一比对；
  - 自动归因高频假差异（跨库时区偏移、混合 0 偏移、哨兵空时间、路径 `\`/`/` 分隔符、尾部空格等），支持单元格级三向裁决与规则实时试算；
  - **高性能批量写入 + 分片 `.dbpatch` 变更包**：Multi-Row 批插 + 批量 `DELETE IN` + 冲突无缝降级 SAVEPOINT + 父→子外键拓扑与自引用/循环外键多轮收敛；边提交边生成 zstd 压缩分片 `.dbpatch`（较纯 SQL 省 85%~95% 体积），随时一键**严格 LIFO 精确回滚**、**单表局部回滚**、**跨环境正向重放**或**按需流式导出原生 SQL**；
  - 支持 `.dbdiff.json.gz` 快照断点续审，内置端点还原与跨库防误写硬护栏。
- **现代查询、深度智能编辑器、可视化建模与 DBA 运维一体**：
  - **47 方言离线知识包 + 活体自省智能编辑器**（CodeMirror 6）：内嵌 6 基座 + 14 差分包（2200+ 函数中文文档/示例/避坑与版本门控置灰，支持 `<dataDir>/knowledge/*.json` 免编译热扩展）+ 运行时活体自省（精准版本关键字、PostGIS 等扩展函数、存储过程完整参数签名、表间外键关系边）；支持双向作用域补全、CTE 虚拟列、外键感知智能 `JOIN ... ON` 推荐、嵌套函数参数签名浮窗、富文本 Hover 卡片、轻量静态诊断（无 WHERE 高危 DML / 低版本不兼容警告）、`SELECT *` 一键展开（`Alt+E`）与方言语法速查抽屉（`Alt+K`）；
  - 流式/分页双模式、百万行虚拟滚动、网格直接编辑、驱动级真取消、显式事务与页面刷新宽限期收养；
  - 可视化表设计器、离线 ER 关系图、数据字典导出、7 合 1 数据搬运（含 zstd `.dbbak` 备份与异构恢复）、EXPLAIN 火焰成本与索引诊断、会话/锁监控、Crontab 定期备份与 CLI 触发；
  - 内置隐私脱敏 AI 助手（AES-256-GCM 密钥加密、只读元数据 Function Calling、NL2SQL 与异构 SQL 转译）。

---

## 界面预览

### SQL 查询工作台与流式结果网格
![SQL 查询工作台](./docs/screenshots/01-query-workspace.png)

### 双向比对工作室（自动差异归因、逐行裁决与 `.dbpatch` 回滚）
![双向比对工作室](./docs/screenshots/02-compare-studio.png)

### 离线 ER 关系图与可视化执行计划诊断
| 离线 React Flow ER 关系图 | EXPLAIN 成本诊断与索引建议 |
| :---: | :---: |
| ![离线 ER 关系图](./docs/screenshots/03-er-diagram.png) | ![执行计划诊断](./docs/screenshots/04-explain-plan.png) |

---

## 数据库支持矩阵

| 类别 | 驱动 / 协议方式 | 代表数据库 |
|---|---|---|
| **MySQL 体系** | 纯 Go (`go-sql-driver/mysql`) | MySQL 5.7/8.x/9.x、MariaDB、TiDB、OceanBase (MySQL)、PolarDB、TDSQL、Doris、StarRocks、GreatSQL |
| **PostgreSQL 体系** | 纯 Go (`pgx/v5` + SimpleProtocol) | PostgreSQL 9.6~17、**人大金仓 KingbaseES**、openGauss、GaussDB、CockroachDB、Greenplum、Vastbase、HighGo |
| **SQL Server** | 纯 Go (`go-mssqldb`) | Microsoft SQL Server 2012~2022、Azure SQL |
| **Oracle** | 纯 Go (`go-ora/v2`) | Oracle 11g / 12c / 19c / 21c / 23ai |
| **达梦** | 纯 Go (`dm`) | **达梦 DM8** |
| **SQLite** | 纯 Go (`modernc.org/sqlite`) | SQLite 3（零 CGO） |
| **ClickHouse** | 原生 HTTP 接口 | ClickHouse |
| **通用 ODBC** | 零 CGO `purego` 弱加载 | GBase、神通 Oscar、南大通用及其他 ODBC 数据源 |

---

## 快速开始

### 方式 1：下载预编译离线包（推荐，30 秒运行）

从 Releases 页面下载对应架构的压缩包，解压即可运行：

```bash
tar -xzf dbstudio-*-linux-amd64.tar.gz
cd dbstudio-*
./dbstudio serve --addr 127.0.0.1:8520
# 浏览器打开 http://127.0.0.1:8520
```

> 生产服务器部署支持子路径反向代理：`./dbstudio serve --addr 127.0.0.1:8520 --base-path /dbstudio`（包内附带 `start.sh` / `install-systemd.sh` / `DEPLOY.md`）。

### 方式 2：Docker Compose 一键启动

```bash
docker compose up -d --build
# 浏览器打开 http://127.0.0.1:8520
```

### 方式 3：从源码构建

前置依赖：Go 1.27+，以及 [Bun](https://bun.sh/)（或 Node.js 20+ 与 pnpm）。

```bash
# 1. 安装前端依赖
bun install --cwd web   # 或 pnpm --dir web install

# 2. 编译生产静态单二进制（内嵌全部离线前端）
make build
./bin/dbstudio serve --addr 127.0.0.1:8520

# 开发模式（分别启动后端与前端热更新）
make dev-backend
make dev-web

# 一键打包多架构离线交付包（含 Linux amd64/arm64/loong64、Windows、macOS）
make package
```

### CLI 无常驻自动化命令

```bash
# 供系统 crontab 直接调用的定期任务触发器
./bin/dbstudio task-trigger --data-dir ./data --task-id <task_id>

# 执行已保存的异构增量同步方案
./bin/dbstudio sync --data-dir ./data --profile-id <profile_id>
```

---

## 内置 MCP Server、AI 全流程运维与专业 ER 建模

DBStudio 单二进制原生内置 **MCP Server**（同时支持本地 `stdio` 与远程 `Streamable HTTP /mcp`），让 Claude Code、Codex、Antigravity、Cursor、OpenCode 等任意外部 AI Agent 零额外凭据复用 DBStudio 本地加密连接与内置纯 Go SSH 隧道：

### 1. 一键安装 Agent Skill（推荐，让 AI 瞬间掌握全部工具与最佳实践）

```bash
# 自动识别本机已安装的 Claude Code / Codex / Antigravity / Cursor / OpenCode 并幂等安装
./bin/dbstudio mcp install-skill

# 查看探测状态 / 指定目标 / 打印原始 SKILL.md / 卸载
./bin/dbstudio mcp install-skill --list
./bin/dbstudio mcp install-skill --target claude
./bin/dbstudio mcp skill
./bin/dbstudio mcp install-skill --uninstall
```

### 2. 接入配置（`stdio` 示例）

```json
{
  "mcpServers": {
    "dbstudio": {
      "command": "/path/to/dbstudio",
      "args": ["mcp", "--data-dir", "/path/to/data"]
    }
  }
}
```

- **默认安全策略**：业务数据库**只读**（自省、测活已有连接、执行计划、受限只读查询），**ER 本地画布默认可写**（仅写入 DBStudio 本地画布，绝不改动业务库；可加 `--allow-er-write=false` 关闭）。
- **开启完整闭环写权限**：追加 `--allow-write` 解锁 `save_connection`（默认先测活）、`create_database_or_schema`（PG 自动走维护库）、`execute_sql`（方言词法拆多语句 + `RETURNING` 逐条反馈）与 `apply_er_ddl`（默认 `safe_additive` 仅建草稿表与规划外键、绝不误删线上列，落库后自动转正草稿表并热刷新 Web 画布）。
- **专业 ER 建模（Web + MCP + 内置 AI 三端同步）**：支持离线手工新建/克隆草稿表、业务弱关联 (`logical`) 与规划外键 (`planned_fk`)、Crow's Foot 鸦足记法、表头 8 色色标、枚举/状态码字典卡（支持 `表.列` 精准锚定与自动写入 Markdown 字典）、圆柱/消息队列/图标徽章、横向分层泳道、多选 6 向对齐/等距分布、100% 离线暗色/浅色矢量 SVG 与 2x 高清 PNG/剪贴板导出，以及 20 版历史修订一键回滚。
- **典型提问示例**：
  - *「帮我结合项目里的订单代码和线上 PG 库，画一张带业务弱关联、分层泳道和订单状态枚举卡的 ER 图并导出 Markdown 设计文档」*
  - *「先离线设计一套多租户 SaaS 计费系统的 ER 蓝图（草稿表 + planned_fk），体检零碰撞后帮我绑定测试库建表并自动转正」*

---

## 安全提醒

> [!IMPORTANT]
> DBStudio 定位于个人桌面工具或受控内网运维工作台，当前版本未内置多用户登录鉴权。
> **请勿将 `0.0.0.0:8520` 直接暴露到公网！** 服务器共享部署请务必置于带认证与 HTTPS 的反向代理之后（详见 [SECURITY.md](./SECURITY.md)）。

---

## 文档索引

- [AGENTS.md](./AGENTS.md) — 架构红线、仓库目录与开发约定
- [docs/00-架构总览与路线图.md](./docs/00-架构总览与路线图.md) — 总体架构设计与阶段路线图
- [docs/01-接口契约与协议规范.md](./docs/01-接口契约与协议规范.md) — HTTP OpenAPI 3.1 + WebSocket 协议规范
- [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md) — 第三方开源依赖与版权声明

## 开源协议

本项目基于 [Apache License 2.0](./LICENSE) 开源。
