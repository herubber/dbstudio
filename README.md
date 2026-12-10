# DBStudio

新一代跨平台通用数据库查询分析与运维工具，支持主流及国产数据库（MySQL / MariaDB / TiDB / OceanBase / Doris / PostgreSQL / KingbaseES / openGauss / SQL Server / Oracle / 达梦 DM8 / SQLite / ClickHouse 及通用 ODBC），采用 **Go 单二进制（Web + 可选 TUI + CLI）+ React 19 现代工作台** 架构。

## 快速开始

```bash
# 1. 导出 OpenAPI 3.1 并自动生成前端 TypeScript SDK
make gen-api

# 2. 开发模式（分别启动后端与前端）
make dev-backend
make dev-web

# 3. 编译生产单二进制（内嵌前端静态资源，CGO_ENABLED=0）
make build
./bin/dbstudio serve --addr 127.0.0.1:8520

# 4. 静态交叉编译全平台（含 Linux amd64/arm64/loong64、Windows、macOS）
make build-all
```

## 文档索引

- [AGENTS.md](./AGENTS.md) — 架构红线与开发约定
- [docs/00-架构总览与路线图.md](./docs/00-架构总览与路线图.md) — 总体架构与 11 阶段进度表
- [docs/01-接口契约与协议规范.md](./docs/01-接口契约与协议规范.md) — HTTP OpenAPI 控制面 + WS 流协议规范
