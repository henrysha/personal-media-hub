.PHONY: help openapi web-install web-build web-test web-dev go-dev build test clean

BINARY := bin/mediahub

help:
	@echo "Targets:"
	@echo "  make openapi     Emit OpenAPI 3.1 spec and generate TypeScript types in web/src/api/"
	@echo "  make web-build   Build Vite React PWA into web/dist"
	@echo "  make web-test    Run Vitest test suite in web/"
	@echo "  make web-dev     Start Vite dev server with /api proxy to http://127.0.0.1:8080"
	@echo "  make go-dev      Start Go API server on 127.0.0.1:8080"
	@echo "  make build       Build web/dist and compile CGO_ENABLED=0 ./cmd/mediahub -> $(BINARY)"
	@echo "  make test        Run OpenAPI check, web build/tests, and go test -race ./..."
	@echo "  make clean       Remove build artifacts"

openapi:
	go run ./cmd/openapi -out web/openapi.json
	cd web && npm run generate:api

web-install:
	cd web && npm ci

web-build:
	cd web && npm run build

web-test:
	cd web && npm test

web-dev:
	cd web && npm run dev

go-dev:
	go run ./cmd/mediahub serve

build: web-build
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/mediahub

test: web-build web-test
	go test -race ./...

clean:
	rm -rf bin/ mediahub web/dist/
