## 变更摘要

<!-- 简述本次 PR 解决的问题或新增的能力 -->

## 关联 Issue

Closes #

## 改动清单

- [ ] 后端 Go 逻辑变更
- [ ] 前端 React / TypeScript 变更
- [ ] 协议 / OpenAPI 变更（已执行 `make gen-api` 同步 `docs/openapi.json` 与 `schema.d.ts`）
- [ ] 文档更新

## 验收检查

- [ ] `make test`（`go test -race ./...` + `go vet` + `tsc --noEmit`）全部通过
- [ ] 新增或更新了对应的单元测试 / E2E 用例
- [ ] 未引入 CGO 依赖或外网 CDN 资源，未提交任何敏感凭证或本地临时产物
