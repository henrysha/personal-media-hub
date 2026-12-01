# Personal Media Hub

Self-hosted personal and household web/PWA application for discovering movies and TV shows across streaming subscriptions, maintaining a canonical local library and viewing history, and analyzing subscription costs and value.

## Planned Stack (v0.2)

- **Backend & Daemon**: Single Go binary (`cmd/mediahub`) using standard `net/http`, `chi` + `huma` (OpenAPI 3.1), an in-process scheduler/sync runner, and `go:embed` for static assets and SQL migrations
- **Frontend PWA**: Vite, React, TypeScript, Tailwind CSS, TanStack Router & TanStack Query (IndexedDB cache persistence), and `vite-plugin-pwa` (Workbox offline app shell) under `web/`
- **Database & Search**: Local SQLite (`./data/db/media.sqlite`) in WAL mode via pure-Go `modernc.org/sqlite`, `sqlc` compile-time typed queries, versioned raw SQL migrations, FTS5 (`trigram` tokenizer), and SQLite Online Backup API snapshots
- **Catalog**: TMDB API (rate-limited discovery, localized metadata, regional watch providers, and locally cached poster thumbnails)
- **Collection (optional)**: Static, reviewed Aside Browser CLI/REPL or Playwright collectors invoked via `os/exec` JSON `stdin`/`stdout`

## Documentation

- [Technical Design Document (v0.2)](docs/personal-media-hub-design.md) — Architecture, 23-table relational data model, Phase 1 household auth & loopback security posture, Netflix CSV & browser reconciliation rules, OpenAPI surface, and phased implementation roadmap.

## Configuration & Local Data

- Copy `.env.example` to `.env` (with `0600` file permissions) and configure `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, and `TMDB_READ_TOKEN`.
- By default, `mediahub` binds strictly to loopback (`127.0.0.1:8080`) and refuses non-loopback binding unless `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, `APP_ORIGIN`, and `TRUSTED_PROXIES` are explicitly configured.
- Mutable runtime state—SQLite database (`./data/db/media.sqlite`), cached poster thumbnails (`./data/posters/`), hot backups (`./data/backups/`), optional browser profiles (`./data/browser-profiles/`), and diagnostics (`./data/debug/`)—lives under `data/`, which is gitignored.

## Development & Build

```bash
# 1. Install frontend dependencies
cd web && npm ci && cd ..

# 2. Emit OpenAPI 3.1 spec and generate TypeScript types into web/src/api/
make openapi

# 3. Run dev workflow (two terminals; Vite proxies /api to http://127.0.0.1:8080)
make go-dev
make web-dev

# 4. Build reproducible single binary (web/dist embedded via go:embed, CGO_ENABLED=0)
make build
./bin/mediahub serve

# 5. Run full test suite (web production build, Vitest, and go test -race ./...)
make test
```
