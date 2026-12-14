# 更新日志 (Changelog)

本项目遵循语义化版本规范。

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
