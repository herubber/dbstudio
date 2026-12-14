# 贡献指南 (Contributing to DBStudio)

感谢您对 DBStudio 的关注与贡献！无论是提交 Bug 报告、补充国产数据库方言适配、优化查询体验还是提交 PR，我们都非常欢迎。

## 开发环境要求

- **Go**：1.27+（本项目默认静态纯 Go 编译 `CGO_ENABLED=0`，无 C 编译器依赖）
- **前端工具链**：[Bun](https://bun.sh/)（推荐，速度快）或 Node.js 20+ 与 pnpm 9+
- **可选 E2E 验收**：Chromium / Playwright（用于运行 `make e2e` 真浏览器回归）

## 本地开发流程

```bash
# 1. 安装前端依赖
bun install --cwd web   # 或 pnpm --dir web install

# 2. 启动后端开发服务（默认 127.0.0.1:8520）
make dev-backend

# 3. 另开终端启动前端 Vite 热更新服务
make dev-web

# 4. 变更后端 Huma REST API 或结构体后，一键同步 OpenAPI 3.1 与前端 TS 类型
make gen-api
```

## 提交前必须通过的验证

```bash
# 1. Go 全库竞态单测 + go vet + 前端 TypeScript 严格检查
make test

# 2. 构建内嵌前端的静态单二进制，并跑双层自动化 E2E（API/WS + 真浏览器）
make e2e
```

如需运行多数据库真实集成测试，请复制模板并填写本地测试库信息：

```bash
cp testenv/local.env.example testenv/local.env
# 编辑 testenv/local.env 后运行：
go test -v ./internal/driver/... ./internal/catalog/...
```

> 请勿将 `testenv/local.env`、任何 `.db` / `.dbbak` / `.dbpatch` / `.dbdiff.json.gz` 文件提交至仓库。

## 架构约定与红线

在提交较大改动前，请先阅读仓库根目录的 [AGENTS.md](./AGENTS.md) 与 `docs/` 设计文档，核心原则：

1. **零 CGO 红线**：所有核心驱动与压缩/加密能力均须在 `CGO_ENABLED=0` 下支持 `linux/amd64`、`linux/arm64`、`linux/loong64`、`windows/amd64` 交叉编译。
2. **零外网 CDN 红线**：前端所有样式、图标、字体、脚本均须静态打包进单二进制，严禁引入外网资源链接。
3. **契约优先**：后端修改 REST 路由或请求/响应结构后，务必运行 `make gen-api` 并将更新后的 `docs/openapi.json` 与 `web/src/shared/api/schema.d.ts` 一并提交。
4. **提交信息规范**：推荐使用 `<type>(<scope>): <summary>`，例如 `feat(dialect): add gbase 8s catalog support`、`fix(compare): handle composite pk delete`。
