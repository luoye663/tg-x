.PHONY: build ui test vet image
GO ?= go
ui:
	cd web && npm ci --no-audit --no-fund && npm run build

build: ui
	$(GO) build -buildvcs=false -trimpath -o tg-x .

test:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...
	cd web && npm exec -- tsc --noEmit

image:
	docker build --platform linux/amd64 -t tg-x:local .
