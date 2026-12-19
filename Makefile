.PHONY: build ui run dev test vet e2e image help
GO ?= go
VERSION ?= dev
REVISION ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
LDFLAGS = -X tg-x/internal/app.version=$(VERSION) -X tg-x/internal/app.revision=$(REVISION)

ui: ## 安装依赖并构建前端
	cd web && npm ci --no-audit --no-fund && npm run build

build: ui ## 构建包含前端的 Go 程序
	$(GO) build -buildvcs=false -trimpath -ldflags "$(LDFLAGS)" -o tg-x .

run: ## 启动 Go 后端
	$(GO) run -ldflags "$(LDFLAGS)" .

dev: ## 启动 Vite 开发服务
	cd web && npm run dev

test: ## 运行 Go 竞态检测测试
	$(GO) test -race ./...

vet: ## 检查 Go 和 TypeScript
	$(GO) vet ./...
	cd web && npm exec -- tsc --noEmit

e2e: ## 使用已构建的程序运行浏览器测试
	cd web && npm test

image: ## 构建本地镜像
	docker build --platform linux/amd64 --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION) -t tg-x:local .

help: ## 显示命令列表
	@awk -F ':.*## ' '/^[a-z0-9]+:.*## / {printf "make %-8s %s\n", $$1, $$2}' Makefile
