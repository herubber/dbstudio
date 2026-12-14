# DBStudio 方言知识包维护指南

`internal/dialect/knowledge/*.json` 通过 Go `//go:embed` 内嵌于单二进制中，覆盖 47 种数据库方言（采用「6 大基座 + 14 个增量差分包」血缘继承结构，离线零外网依赖）。

## 知识包结构

每份 `<dialect>.json` 支持：
- `extends`：继承的父方言 key（如 `dm` 继承 `oracle`，`doris` 继承 `mysql`，`kingbase` 继承 `postgres`）；
- `remove`：从父方言裁剪移除的函数名列表；
- `keywords` / `reserved_keywords` / `data_types`：方言关键字、保留字与数据类型；
- `snippets`：方言感知 SQL 语法模板（支持 `${1:placeholder}` Tab 跳转占位）；
- `functions`：结构化函数文档（`name`、`category`、`summary`、`overloads[]`、`since`、`deprecated`、`example`、`pitfall`）。

## 校验知识包

修改或新增方言包后，运行校验脚本与 Go 单元测试：

```bash
python3 scripts/knowledge/clean_knowledge.py --verify internal/dialect/knowledge
go test ./internal/dialect/...
```

## 企业内网 / 自定义扩展（免重新编译）

将自定义差分 JSON 放到 `<dataDir>/knowledge/<dialect>.json`（例如 `kingbase.json` 或 `mysql.json`），服务启动时会自动叠加到内置知识包之上。
