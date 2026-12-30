.PHONY: help gen-api dev-backend dev-web build-web build build-all package test e2e lint check-privacy install-hooks clean upgrade-go

GO ?= go

# 前端包管理器优先使用 bun（安装与脚本执行更快），无 bun 时自动回退 pnpm
WEB_PM := $(shell command -v bun >/dev/null 2>&1 && echo "bun" || echo "pnpm")
WEB_RUN = $(if $(filter bun,$(WEB_PM)),bun run --cwd web,pnpm --dir web run)
WEB_INSTALL = $(if $(filter bun,$(WEB_PM)),bun install --cwd web,pnpm --dir web install)

VERSION ?= 0.1.0-dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "dev")
BUILD_TIME ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS := -s -w -X github.com/herubber/dbstudio/internal/core.Version=$(VERSION) -X github.com/herubber/dbstudio/internal/core.Commit=$(COMMIT) -X github.com/herubber/dbstudio/internal/core.BuildTime=$(BUILD_TIME)

help:
	@echo "DBStudio 构建与开发命令（前端工具: $(WEB_PM)）："
	@echo "  make gen-api      导出 OpenAPI 3.1 并自动生成前端 TS SDK 类型"
	@echo "  make dev-backend  启动后端开发服务（127.0.0.1:8520）"
	@echo "  make dev-web      启动前端 Vite 开发服务"
	@echo "  make test          运行 Go 单元测试 + 前端类型检查"
	@echo "  make check-privacy 执行开源提交/推送前敏感信息与隐私脱敏检查"
	@echo "  make install-hooks 启用仓库 .githooks/pre-push 自动防泄露门禁"
	@echo "  make e2e          启动单二进制运行双层自动化 E2E（API+WS 与真浏览器 Playwright）"
	@echo "  make build        编译前端并生成内嵌前端的静态单二进制 bin/dbstudio"
	@echo "  make build-all    静态交叉编译 Linux(amd64/arm64/loong64) + Windows + macOS"
	@echo "  make package      启动交互式编译打包向导（生成含启停脚本与systemd的离线生产交付包）"
	@echo "  make upgrade-go   升级本机 Go 工具链至官方最新稳定版"

gen-api:
	$(GO) run ./cmd/dbstudio openapi --out docs/openapi.json
	$(WEB_RUN) gen:api

dev-backend:
	$(GO) run ./cmd/dbstudio serve --addr 127.0.0.1:8520

dev-web:
	$(WEB_RUN) dev

build-web:
	$(WEB_RUN) build
	rm -rf internal/webembed/dist
	mkdir -p internal/webembed/dist
	cp -r web/dist/. internal/webembed/dist/
	touch internal/webembed/dist/.gitkeep

build: build-web
	mkdir -p bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/dbstudio ./cmd/dbstudio

build-all: build-web
	mkdir -p bin/release
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64   $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/release/dbstudio-linux-amd64     ./cmd/dbstudio
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64   $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/release/dbstudio-linux-arm64     ./cmd/dbstudio
	CGO_ENABLED=0 GOOS=linux   GOARCH=loong64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/release/dbstudio-linux-loong64   ./cmd/dbstudio
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64   $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/release/dbstudio-windows-amd64.exe ./cmd/dbstudio
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64   $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/release/dbstudio-darwin-amd64    ./cmd/dbstudio
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64   $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/release/dbstudio-darwin-arm64    ./cmd/dbstudio
	@ls -lh bin/release/

test:
	$(GO) test -race ./...
	$(GO) vet ./...
	$(WEB_RUN) typecheck

e2e: build
	bun run e2e/run.ts

lint:
	$(GO) vet ./...
	$(WEB_RUN) typecheck

check-privacy:
	bash scripts/check-privacy.sh

install-hooks:
	git config core.hooksPath .githooks
	@echo "已启用仓库 Git Hooks (.githooks/pre-push)"

clean:
	rm -rf bin internal/webembed/dist/*
	touch internal/webembed/dist/.gitkeep

upgrade-go:
	bash scripts/upgrade-go.sh

package:
	bash scripts/package.sh
