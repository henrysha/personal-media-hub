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
- [Private HTTPS LAN/VPN deployment](docs/lan-vpn-deployment.md) — Caddy internal CA and DNS-01 configs, Tailscale Serve, and iPhone/iPad offline PWA setup.
- [macOS `launchd` setup, scheduler, and `mediahub sync --once`](docs/macos-launchd.md)
- [Opt-in authenticated collector smoke test](docs/collector-smoke-test.md)

## Configuration & Local Data

- Copy `.env.example` to `.env` (with `0600` file permissions) and configure `AUTH_SECRET` (>= 32 bytes), `HOUSEHOLD_PASSWORD_HASH` (generated via `./bin/mediahub hash-password`), and `TMDB_READ_TOKEN`. Always single-quote `HOUSEHOLD_PASSWORD_HASH` in `.env` so `$` characters in the Argon2id PHC string are preserved when sourcing in a shell:
  ```bash
  # Example .env snippet:
  # AUTH_SECRET='replace-with-at-least-32-random-bytes'
  # HOUSEHOLD_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=2$...'
  set -a && source .env && set +a
  ```
- By default, `mediahub serve` binds strictly to loopback (`127.0.0.1:8080`), requires `AUTH_SECRET` and a valid Argon2id PHC `HOUSEHOLD_PASSWORD_HASH` before starting, and refuses non-loopback binding unless `APP_ORIGIN` (`https://...`) and `TRUSTED_PROXIES` are also explicitly configured and valid.
- You can change the household password anytime in **Settings → Household Password**. Updated passwords are stored as an Argon2id hash in SQLite (`settings.household_password_hash`), take effect immediately across restarts, and revoke all other active sessions. If you ever get locked out, stop `mediahub serve` and run `./bin/mediahub reset-password` to clear the SQLite override so `HOUSEHOLD_PASSWORD_HASH` from `.env` takes effect again.
- Mutable runtime state—SQLite database (`./data/db/media.sqlite`), cached poster thumbnails (`./data/posters/`), hot backups (`./data/backups/`), optional browser profiles (`./data/browser-profiles/`), and diagnostics (`./data/debug/`)—lives under `data/`, which is gitignored.

## Provider integrations

Use **Settings → Integrations** to add a connection, enable capabilities, and map provider profiles to local profiles. Local collection requires `SYNC_ENABLED=true`, a dedicated browser profile ID on the connection, and reviewed scripts under `collectors/` at the paths declared in the runtime registry. Set `BROWSER_RUNTIME=aside` and an absolute `ASIDE_CLI_PATH` for Aside, or `BROWSER_RUNTIME=playwright` and an absolute `PLAYWRIGHT_RUNNER_PATH` for a Playwright runner that implements the collector protocol. The HTML fixtures under `testdata/collectors/` are parser references. [Runtime registry](internal/sync/runtime.go)

With `SYNC_SCHEDULE_ENABLED=true` (opt-in; default `false`), `mediahub serve`'s in-process scheduler refreshes enabled connections (daily history/progress, weekly watchlist) and pauses on `auth_required` or `circuit_open`. Run `mediahub sync --once` for a one-shot pass. See [macOS launchd setup](docs/macos-launchd.md).

After **Sync now**, check the connection card for the result. A mass-drop warning preserves the proposed removals for review. Choose **Confirm removals** to apply the pending proposal or **Discard removals and reset** to leave the provider list intact and resume collection. Assign or dismiss shared and unmapped viewings in **History → Unmapped inbox**. Promote provider titles from **Library → Provider watchlists** to add them to the local watchlist.

Use **Collector review** in History or Settings to match unresolved provider observations to catalog titles and episodes, or skip them. Unlock the affected local profiles before reviewing protected observations or confirming their removals.

## Backups & Restore

While `mediahub serve` runs, it creates a hot SQLite snapshot every 24 hours and catches up after startup or sleep. Settings shows the last successful SQLite backup, backup health, retention limits, and recent files. It also supports manual snapshots, JSON downloads, and JSON restores up to 10 MiB. Unlock every PIN-protected profile before using those manual controls.

```bash
./bin/mediahub backup
./bin/mediahub backup --out /path/to/snapshot.sqlite
./bin/mediahub restore /path/to/archive.json
```

The CLI uses `DATA_DIR`, `DATABASE_PATH`, and `BACKUP_DIR` from the environment. For retention settings, encrypted off-device copies, and step-by-step recovery and verification, see the [disaster recovery runbook](docs/disaster-recovery.md).

## Development & Build

```bash
# 1. Install frontend dependencies
cd web && npm ci && cd ..

# 2. Emit OpenAPI 3.1 spec and generate TypeScript types into web/src/api/
make openapi

# 3. Run dev workflow (two terminals; works on a clean checkout without web/dist)
#    make go-dev uses -tags dev to skip embedding web/dist while Vite proxies /api -> http://127.0.0.1:8080
make go-dev
make web-dev

# 4. Build reproducible single binary (builds web/dist first, then embeds it via go:embed with CGO_ENABLED=0)
#    Note: run `make web-build` before invoking `CGO_ENABLED=0 go build ./cmd/mediahub` directly.
make build
./bin/mediahub serve

# 5. Run full test suite (OpenAPI freshness check, web production build, Vitest, and go test -race ./...)
make test
```

The Playwright test uses the built Go binary and a temporary SQLite database. It requires an FTS5-enabled `sqlite3` with the trigram tokenizer on your PATH. The commands below install the browsers and run the test.

```bash
cd web && npx playwright install chromium webkit && cd ..
make test-e2e
```
