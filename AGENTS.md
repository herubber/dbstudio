# AGENTS.md — DBStudio

> 新一代跨平台通用数据库查询分析与运维工具（Web + 可选 TUI + CLI 单二进制）。
> 架构总览与分阶段进度见 `docs/00-架构总览与路线图.md`，协议规范见 `docs/01-接口契约与协议规范.md`。

## 一、核心架构红线（所有改动必须遵守）

1. **传输层极薄、领域层极厚**：
   - `internal/api/`（HTTP/WS）与 `internal/tui/` 严禁写业务逻辑和 SQL 拼装，只做参数解析、调用领域 Service 与事件推流。
   - 任何核心能力（查询、编辑、导出、备份、恢复、传输、比对、定时任务）必须脱离 HTTP/WS 可直接单测与 CLI 调用。
2. **Schema-First 契约唯一源**：
   - HTTP 控制面一律由后端 `Huma` (OpenAPI 3.1) 声明结构体并导出 `docs/openapi.json`，前端经 `make gen-api`（`bun` 优先、`pnpm` 自动回退）自动生成 `web/src/shared/api/schema.d.ts`。
   - **禁止**在前端手写镜像 DTO，**禁止**后端 handler 手写 `map[string]any` 拆包。
3. **正向结构流水线（禁止文本往返）**：
   - 数据库结构必须由 `internal/catalog` 直出权威 `TableSchema`，由 `internal/dialect` 的 `DdlEmitter` 纯函数渲染目标方言 DDL。
   - **禁止**在 Service/Handler 中手拼 DDL 字符串；任何运行时生成的 DDL 必须走 `DdlEmitter` 并配黄金快照单测。
4. **纯 Go 静态交付（`CGO_ENABLED=0`）**：
   - 默认构建必须支持 `CGO_ENABLED=0` 无痛交叉编译 `linux/amd64`、`linux/arm64`、`linux/loong64`、`windows/amd64`、`darwin/amd64`、`darwin/arm64`。
   - 任何需要系统动态库的能力（如通用 ODBC）必须走运行时 `dlopen` 弱加载，禁止引入编译期 C 依赖破坏静态构建。
5. **强语义值模型与结构化错误**：
   - 全链路（查询/编辑/备份/传输/比对）共享 `internal/core.Value`（9 态）与 `internal/core.DbError`（强制保留 `SQLState`/`VendorCode`/`Detail`/`Hint`/`Schema`/`Table`/`Column`/`Retryable`）。
   - 驱动层严禁吞错或静默把异常值置 `NULL`。
6. **数据搬运 7 合 1、长任务 5 合 1**：
   - 备份、恢复、数据传输、导入、导出、复制、数据对比一律走 `internal/pipeline`；所有耗时任务一律注册到 `internal/job`。
7. **中文注释与代码质量**：
   - 注释使用中文；Go 代码遵循 `gofmt` + `go vet` 零警告；前端 TypeScript 严格模式（`tsc --noEmit` 零报错）。
8. **前端 100% 离线自包含（零外网 CDN 红线）**：
   - 前端所有依赖库、字体、图标、编辑器、图表与样式均通过本地打包随单二进制分发，**严禁**在 HTML/CSS/TS 中引用任何外网 CDN 地址（如 Google Fonts、unpkg、jsDelivr 等），确保纯内网断网环境 100% 正常加载运行。
9. **开源仓库脱敏与推送前强制自检红线**：
   - 本仓库为公开开源项目，**严禁**在代码、注释、文档、OpenAPI 契约、单测样例或提交信息中写入任何真实服务器公网 IP、非标测试端口、私有反代/网关名、宿主机绝对路径、真实账号凭证/Token、客户/内部业务项目专有名称或真实行政区划与业务数据。
   - 示例与测试数据统一使用 RFC 5737 文档保留 IP（`203.0.113.x` / `198.51.100.x` / `192.0.2.x`）、标准示例端口（`8443` / `8520`）及中性通用命名（如 `app_dev`、`billing`、`biz_order`、`biz_node`）。
   - **每次 `git commit` / `git push` 前必须先执行 `make check-privacy`（零告警通过）**，并核查待推送提交历史无敏感残留；切勿把本地私有黑名单 `.privacy-denylist.local` 加入版本控制。

## 二、目录职责

```text
cmd/dbstudio/            单二进制统一入口（serve / tui / task-trigger / openapi / version）
internal/
├── core/                强语义 Value、结构化 DbError、Capabilities、ObjectRef
├── dialect/             47 方言继承树、引号、关键字、函数库、TypeMap、DdlEmitter
├── driver/              数据库协议实现 + 纯 Go SSH 隧道 + 弱加载 ODBC
├── catalog/             按方言家族的权威系统目录自省 Provider
├── session/             两级锁会话引擎 + 维护/瞬态/持久分流 + 宽限期收养 + 事务状态机
├── query/               方言词法切分/分类 + 补全 + 流式执行/分页/真取消 + 乐观锁编辑 + 执行计划
├── pipeline/            统一流式数据搬运与对比内核（Source → Transform → Sink）
├── schemaops/           TableSchema Diff + 重命名启发 + 整表重建 + 两步制结构比对 + Transpiler
├── job/                 统一后台任务中心（幂等/flock/心跳/断连策略/定时调度/保留策略）
├── ai/                  多 LLM 供应商 + 脱敏 + Tool Registry + 审批流 + 审计
├── storage/             加密 SQLite 本地存储（连接/历史/收藏/片段/预设/任务运行日志）
├── api/                 极薄 HTTP OpenAPI + 单一 WS 流/事件适配器
└── tui/                 Bubble Tea 终端客户端
plugins/sqlglot-worker/  可选插件：锁定版 Python sqlglot Worker 池（仅复杂异构 SQL/视图）
web/                     React 19 + TS + Vite 6 + Tailwind v4 + Radix + CM6 + TanStack
testkit/                 真库集成测试矩阵 + 契约测试 + E2E
```

## 三、常用命令

```bash
make gen-api        # 导出 OpenAPI 3.1 并自动生成前端 TypeScript 类型
make dev-backend    # 启动后端开发服务（127.0.0.1:8520）
make dev-web        # 启动前端 Vite 开发服务（代理至后端）
make test           # 运行全量 Go 测试与前端类型检查
make check-privacy  # 开源提交/推送前隐私与敏感信息脱敏门禁检查
make install-hooks  # 启用 .githooks/pre-push 推送前自动防泄露校验
make build          # 构建前端并产出内嵌前端的静态单二进制 bin/dbstudio
make build-all      # 静态交叉编译全平台（含 linux/amd64、arm64、loong64）
```
