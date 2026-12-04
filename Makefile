.PHONY: help openapi openapi-check sqlc sqlc-check collectors-check web-install web-build web-test web-dev go-dev build test test-e2e dr-drill clean

BINARY := bin/mediahub
SQLC_VERSION := v1.29.0

help:
	@echo "Targets:"
	@echo "  make openapi       Emit OpenAPI 3.1 spec and generate TypeScript types in web/src/api/"
	@echo "  make openapi-check Verify committed OpenAPI spec and generated TS schema are up to date"
	@echo "  make sqlc          Generate type-safe Go queries from internal/db/queries and migrations"
	@echo "  make sqlc-check    Verify committed sqlc generated code is up to date"
	@echo "  make collectors-check  Verify committed Aside bundles match their source"
	@echo "  make web-build     Build Vite React PWA into web/dist"
	@echo "  make web-test      Run Vitest test suite in web/"
	@echo "  make web-dev       Start Vite dev server with /api proxy to http://127.0.0.1:8080"
	@echo "  make go-dev        Start Go API server on 127.0.0.1:8080 without requiring web/dist (-tags dev)"
	@echo "  make build         Build web/dist and compile CGO_ENABLED=0 ./cmd/mediahub -> $(BINARY)"
	@echo "  make test          Run OpenAPI freshness check, web build/tests, and go test -race ./..."
	@echo "  make test-e2e      Build mediahub and run Playwright against the embedded PWA"
	@echo "  make dr-drill      Verify clean recovery from a hot snapshot and JSON archive"
	@echo "  make clean         Remove build artifacts"

openapi:
	go run ./cmd/openapi -out web/openapi.json
	cd web && npm run generate:api

openapi-check:
	@tmp_spec=$$(mktemp) && tmp_ts=$$(mktemp) && trap 'rm -f "$$tmp_spec" "$$tmp_ts"' EXIT && \
		go run ./cmd/openapi -out "$$tmp_spec" && \
		diff -u web/openapi.json "$$tmp_spec" && \
		(cd web && npx --no-install openapi-typescript "$$tmp_spec" -o "$$tmp_ts" >/dev/null) && \
		diff -u web/src/api/schema.d.ts "$$tmp_ts"

sqlc:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION) generate

sqlc-check:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION) diff

collectors-check:
	node collectors/build.mjs --check

web-install:
	cd web && npm ci

web-build:
	cd web && npm run build

web-test:
	cd web && npm test

web-dev:
	cd web && npm run dev

go-dev:
	go run -tags dev ./cmd/mediahub serve

build: web-build
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/mediahub

test: openapi-check collectors-check web-build web-test
	go test -race ./...

test-e2e: build
	cd web && npm run test:e2e

dr-drill:
	go test -tags dev -race -count=1 -run '^TestDisasterRecoveryDrill$$' -v ./cmd/mediahub

clean:
	rm -rf bin/ mediahub web/dist/
