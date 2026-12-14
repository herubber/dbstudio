# 第三方开源组件与版权声明 (Third-Party Notices)

DBStudio 站在众多优秀开源项目的肩膀上构建。本文件列出项目直接集成的主要第三方 Go 与前端组件及其许可证信息。

## 后端 Go 依赖

| 组件 | 许可证 | 用途 |
|---|---|---|
| `github.com/danielgtaylor/huma/v2` | MIT | OpenAPI 3.1 REST 框架 |
| `github.com/coder/websocket` | ISC | 高性能 WebSocket 流式协议 |
| `github.com/go-sql-driver/mysql` | MPL-2.0 | MySQL / MariaDB / TiDB / OceanBase / Doris 驱动 |
| `github.com/jackc/pgx/v5` | MIT | PostgreSQL / KingbaseES / openGauss / GaussDB 驱动 |
| `github.com/microsoft/go-mssqldb` | BSD-3-Clause | Microsoft SQL Server 驱动 |
| `github.com/sijms/go-ora/v2` | MIT | 纯 Go Oracle 数据库驱动 |
| `modernc.org/sqlite` | BSD-3-Clause | 纯 Go 无 CGO SQLite 引擎 |
| `github.com/ebitengine/purego` | Apache-2.0 | 零 CGO 动态链接 ODBC 桥接 |
| `github.com/klauspost/compress` | BSD-3-Clause / Apache-2.0 | 纯 Go Zstandard (`.dbbak` / `.dbpatch`) 压缩 |
| `github.com/google/uuid` | BSD-3-Clause | UUID 生成 |
| `golang.org/x/crypto` / `golang.org/x/text` | BSD-3-Clause | AES-GCM、SSH 隧道与字符编码 |
| `gopkg.in/yaml.v3` | MIT / Apache-2.0 | YAML 解析 |

### 达梦数据库 Go 驱动特别说明

- **`gitee.com/chunanyong/dm`**：该模块为达梦数据库有限公司（Dameng Database Co., Ltd.）官方发布的 Go 语言数据库驱动（`Copyright (c) 2000-2018, 达梦数据库有限公司`）之社区 Go Module 镜像，用于在零 CGO 条件下连接达梦 DM8 数据库。
- 该驱动版权归达梦数据库有限公司所有，独立于 DBStudio 本体的 Apache-2.0 协议；如您在商业再分发场景中对第三方驱动协议有严格合规要求，请参照达梦官方驱动授权条款使用或移除达梦驱动注册。

## 前端 Web 依赖

| 组件 | 许可证 | 用途 |
|---|---|---|
| `react` / `react-dom` | MIT | UI 渲染框架 |
| `codemirror` / `@codemirror/*` / `@lezer/highlight` | MIT | SQL 代码编辑器、方言高亮、补全与静态诊断 |
| `@tanstack/react-query` / `@tanstack/react-virtual` | MIT | 服务端状态管理与百万行虚拟滚动 |
| `@xyflow/react` | MIT | 离线 ER 关系图渲染 |
| `@radix-ui/react-dialog` | MIT | 无障碍弹窗基础组件 |
| `zustand` | MIT | 轻量前端状态管理 |
| `openapi-fetch` / `openapi-typescript` | MIT | 强类型 OpenAPI 客户端 |
| `lucide-react` | ISC | 图标库 |
| `tailwindcss` / `vite` | MIT | 样式与离线打包构建 |
