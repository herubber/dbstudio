# 更新日志 (Changelog)

本项目遵循语义化版本规范。

## [0.2.3] - 2026-12-29

重点聚焦 **MCP/AI 全流程跨库 ER 建模闭环**、**`.env` / `.env.secret` 原生配置加载** 与 **多模式对象树稳定性及视觉体验升级**。

### 核心特性

- **MCP 全流程建模闭环、跨库 ER 拼图与 CLI 自发现**
  - 内置 MCP Server 支持完整 ER 建模闭环（离线草稿表、业务弱关联 `logical` / 规划外键 `planned_fk`、分层泳道、枚举字典卡、防碰撞自动排版、20 版历史修订一键回滚，以及 `safe_additive` 精确勾选落库转正）。
  - 新增 AI 跨库/跨连接 ER 拼图与防歧义解析，同步更新内置 AI 工具、MCP Prompts、内嵌权威 `SKILL.md` 及 Web 快捷帮助文档。
  - 新增 `dbstudio mcp tools / skill / install-skill` 无锁自发现与一键安装技能命令（自动探测 Claude Code / Codex / Antigravity / Cursor / OpenCode）。
- **Web ER 关系图专业重构与双向同步增强**
  - 支持从左侧对象树直接拖拽本库表与跨库外部只读引用表、非阻塞 1 跳外键关联带入、草稿表新建/克隆、Crow's Foot 鸦足记法、表头 8 色色标、6 向对齐分布与离线矢量 SVG / 2x PNG 导出。
  - 新增 ER 与真实数据库双向对比及勾选落库转正弹窗，支持多端实时热同步。
- **原生支持 `.env`、`.env.secret` 与 `--env-file`**
  - 零外部依赖纯 Go 环境变量文件加载器，严格遵循 `CLI 参数 > 宿主进程已有 OS 环境变量 > .env.secret > .env > YAML 配置 > 默认值` 优先级。
  - `serve` / `mcp` / `sync` / `task-trigger` 统一支持 `--env-file`（逗号分隔多路径，单文件自动叠加同路径 `.secret`），缺省按「当前工作目录 → 程序目录 → `--config` 目录」自动加载。
- **对象树视觉与交互升级**
  - 将左侧对象树 Schema 及「表 / 视图 / 函数·过程 / 触发器 / ER 图」分组由统一文件夹图标升级为高辨识度的离线语义矢量图标体系（`Boxes` / `Table` / `ScanEye` / `SquareFunction` / `Workflow` / `Waypoints`）。
  - 快捷帮助主题 ID 强类型化并拆分 `QuickHelpButton` 实现帮助抽屉按需懒加载。

### 问题修复

- 修复多模式数据库（如 KingbaseES / PostgreSQL / SQL Server）在非默认模式下右键「刷新表目录」导致该模式表归零，以及 WebSocket 闪断致服务端瞬态会话回收后刷新造成 Schema 列表消失的问题（#1）：
  - 新增单模式增量刷新 `refreshSchemaObjects`，仅更新当前模式并同步维护 `tableSchemas` 表列缓存，补齐 Schema 与各对象分类右键刷新入口；
  - 整库刷新并发重拉全部已展开模式并保留折叠状态，接口报错时保留旧缓存不覆写；
  - 新增对象树浏览/维护会话及对象运维弹窗（`ObjectOpsModal`）会话过期自动重建重试机制。

## [0.2.0] - 2026-12-24

重量级功能迭代版本：交付存储过程 IDE 与源码级单步调试器、统一认证与内置 MCP 服务、跨方言向量索引与离线 GIS 预览、ER 关系图/可视化建表全面增强以及 SQL 智能提示语义图标升级。

### 核心特性

- **存储过程工作台（Routine Studio）与源码级单步调试器**
  - 新增 `internal/routine` 领域引擎：支持多方言/版本模板、精确行列编译诊断、IN/OUT/INOUT 多结果集参数化试跑及事务回滚沙箱。
  - 新增 `internal/debugger` 双连接调试状态机：支持 PostgreSQL / KingbaseES / openGauss（`pldbgapi` / `dbe_pldebugger`）、Oracle / 达梦 DM8（`DBMS_DEBUG`）与 MySQL / MariaDB（可选沙箱插桩单步与自动清理）。
  - Web Routine Studio IDE：集成 CodeMirror 6 断点槽、当前行高亮、编译错误波浪线、变量监视与改值、调用栈、线上源码 Diff 视图与实时 Notice / `DBMS_OUTPUT` 输出；驱动层补充 SSH `keyboard-interactive` 认证回退。
- **访问安全、AI 智能建连与内置 MCP 服务**
  - 统一多账号与单密码访问认证体系，内置四维防爆破保护（IP / 账号限流与锁定、可信反向代理真实 IP 链解析、跨站 WebSocket 劫持拦截）。
  - 新增 AI 建连解析（支持直接粘贴 JDBC / DSN 连接串或自然语言描述一键生成连接配置），新增本机 Antigravity CLI（`agy`）AI 供应商支持。
  - 内置只读 MCP 服务（`dbstudio mcp` / Streamable HTTP Bearer Token），支持主流 AI 编程客户端安全查询连接清单、表结构/DDL、存储过程源码、执行计划及受限只读 SQL。
  - 文件上传链路升级为纯流式 `MultipartReader`，消除大文件导入内存峰值。
- **可视化设计表、跨方言向量索引与离线 GIS 全链路**
  - 表设计器新增表空间、表选项、生成列、模板建表、索引与安全改名，完整支持分区主表与 `PARTITION OF` 子表设计，对象树支持自动收纳分区子表。
  - 新增跨方言向量类型与 HNSW / IVFFlat 向量索引支持（KingbaseES / pgvector / MySQL / MariaDB / TiDB / OceanBase / Oracle）以及 100% 离线纯 SVG 空间几何（GIS）图形可视化与结果网格增强。
- **离线 ER 关系图全面增强**
  - 新增可点击居中与拖动漫游的小地图（MiniMap）、分组框仅标题栏拖动且内部事件穿透、元件条拖放/点画拉框双模切换、冗长数据类型智能简写。
  - 新增防重叠可调自定义连线、多字段联动高亮 / Shift 合并、标注与布局持久化，打通「从自定义连线一键创建真实物理外键」闭环。
- **SQL 智能编写与主题交互打磨**
  - SQL 补全与树对象拖拽引号优化；智能提示左侧默认 Unicode 字符升级为与对象树统一配色的 11 类离线 SVG 语义图标（自动识别主键 `PK`）。
  - 内置 F1 可检索离线快捷帮助中心（Quick Help）。
  - 反向代理长连接保活与自愈加固：服务端 30s WS Ping、客户端 20s 心跳与 50s 僵死断链重连、页面唤醒重连、断链后全页签会话自动收养与空闲非事务 DB 物理连接自动重连。

### 问题修复

- 修复自定义连线点击添加字段对时空白占位行被过滤导致无响应的问题。
- 全局配置 `color-scheme` 与 `<select>/<option>` 主题配色，解决暗色模式下原生下拉菜单白底白字看不清的问题。

## [0.1.1] - 2026-12-14

### 问题修复与构建加固

- 修复非 TTY CI 环境下 `scripts/package.sh` 中 `printf` 参数解析问题，并补齐 CI 非交互式离线打包烟雾测试。
- 校正 Apache-2.0 协议文本，对齐 Go 1.27+ 文档与 CI 镜像/工具链配置（`GOTOOLCHAIN=auto`）。

## [0.1.0] - 2026-12-13

首个公开发布版本，完整交付跨数据库查询分析、可视化建模、双向异构比对割接、DBA 运维与 AI 助手全链路能力。

### 核心特性

- **零 CGO 静态单二进制 & 全平台信创离线交付**
  - Go 单二进制内嵌 React 19 前端（零外网 CDN），支持 `linux/amd64`、`linux/arm64`、`linux/loong64`（龙芯）、`windows/amd64`、`darwin/amd64`、`darwin/arm64` 静态交叉编译。
  - 原生支持子路径反向代理部署（`--base-path` / `X-Forwarded-Prefix` 动态基路径注入）。
- **47 种数据库方言与驱动生态**
  - 原生纯 Go 驱动覆盖：MySQL / MariaDB / TiDB / OceanBase / Doris / StarRocks、PostgreSQL / KingbaseES（人大金仓）/ openGauss / GaussDB、SQL Server、Oracle、达梦 DM8、SQLite、ClickHouse，以及基于 `purego` 的零 CGO 通用 ODBC 桥。
- **现代 SQL 查询工作台、深度智能编写与可视化建模**
  - **47 方言全量离线知识包 + 运行时活体自省引擎**：以「6 基座 + 14 差分包」覆盖 47 种数据库（2,255 个清洗去噪函数与语法模板，支持 `<dataDir>/knowledge/*.json` 免编译热扩展）；结合运行时活体自省（当前精确版本关键字、扩展函数、存储过程/UDF 完整参数签名与外键边）与版本门控引擎（低版本/弃用函数沉底置灰标注并预警）。
  - **CodeMirror 6 全栈智能编写体验**：动态 47 方言精准高亮、离线/在线双轨补全（双向作用域、CTE 虚拟列、外键感知智能 `JOIN ... ON`、`CALL/EXEC` 存储过程参数占位 Tab 跳转、富文本函数卡片）、0ms 嵌套函数参数签名浮窗（Signature Help）、上下文富文本 Hover、防抖轻量诊断（括号/高危无 WHERE DML/版本兼容预警）、`SELECT *` 一键展开（`Alt+E` + Quick Fix）以及方言函数/语法模板速查抽屉（`Alt+K`）。
  - 多页签独立会话隔离、流式/分页双执行模式、驱动级真取消、显式事务工具栏、刷新宽限期未提交事务收养。
  - 百万行虚拟滚动网格、表单/JSON 三视图、结果网格在线直编（含多表主键安全规划与回滚预览）。
  - 可视化设计表、离线 React Flow ER 关系图、数据字典导出（Markdown / HTML）、SQL 执行历史与收藏夹。
- **双向比对工作室 & 生产异构增量割接**
  - 结构比对两步制（只读风险分级 + 目标方言 DDL 预览）与数据比对三源统一（数据库 / CSV·TSV·JSON·XLSX 文件 / `.dbbak` 备份包）。
  - 支持百万行级并发异步流式比对、高频差异列自动归因消噪、跨库时间语义等价（时区偏移 / 混合 0 偏移 / 哨兵空时间 / 单列覆盖）、单元格级三向裁决与规则实时试算、局部单表秒级重跑、`.dbdiff.json.gz` 快照断点续审（内置端点自动还原与防误写护栏）。
  - **高性能批量写入与分片 `.dbpatch` 变更包**：自动 Multi-Row 批插与批量 `DELETE IN`、冲突无缝降级 SAVEPOINT、父→子外键拓扑序与自引用/跨表循环外键多轮收敛；边提交边生成 zstd 压缩分片 `.dbpatch`，支持一键严格 LIFO 精确回滚、局部单表回滚、跨环境正向重放及按需流式导出原生 SQL。
- **7 合 1 数据搬运与后台任务中心**
  - 流式导出（CSV/JSON/SQL/XLSX）、多表外键拓扑导入、表复制、`.dbbak` 一致性快照压缩备份与异构恢复、在线直传；支持多产物并存下载与实时吞吐进度推流。
- **DBA 运维、定期任务与隐私脱敏 AI 助手**
  - 可视化 EXPLAIN 执行计划诊断与索引建议、活动会话/锁监控/系统变量查看、Crontab 定期备份与 CLI `dbstudio task-trigger` / `dbstudio sync` 无常驻调度。
  - 多供应商 AI 网关（AES-256-GCM 密钥加密）、只读元数据 Function Calling、NL2SQL 与异构 SQL/视图转译。
