# Personal Media Hub

Self-hosted, local-first personal and household web/PWA application for discovering movies and TV shows across streaming subscriptions, maintaining a canonical local library and viewing history, and analyzing subscription costs and value.

## Architecture & Features

- **Single Go Binary (`cmd/mediahub`)**: Standard `net/http` with `chi` + `huma` (OpenAPI 3.1), an in-process backup and sync scheduler, and `go:embed` for static PWA assets and SQL migrations.
- **Offline-Capable React PWA (`web/`)**: Vite, React, TypeScript, Tailwind CSS, TanStack Router, TanStack Query (IndexedDB cache persistence), and `vite-plugin-pwa` (Workbox app shell).
- **Local SQLite & Full-Text Search**: Pure-Go `modernc.org/sqlite` (`./data/db/media.sqlite`, WAL mode), `sqlc` compile-time typed queries, versioned SQL migrations, FTS5 (`trigram`), and hot Online Backup API snapshots.
- **Catalog & Entitlements**: TMDB API integration with localized metadata, locally cached poster thumbnails, regional watch providers (including **Rakuten Viki**), and free-tier (`$0/mo`) Discover entitlement filtering.
- **Library & Bulk Mark-as-Watched**: Per-profile watchlists, viewing history, and **Bulk Mark-as-Watched** across Library, Discover, and Search multi-select plus Title Detail episode shortcuts, custom watched dates, and one-click append-only Undo.
- **Optional Browser Collection**: Static, reviewed Aside Browser CLI or Playwright collectors invoked via `os/exec` JSON `stdin`/`stdout`, with one-click **Sync All**, optional `target_profile_name` matching for multi-profile streaming accounts (such as Netflix), mass-drop safeguards, and unmapped inbox review.
- **Household Auth & Security**: Loopback-by-default server with Argon2id household authentication, optional per-profile PINs, in-app password rotation, and CLI lockout recovery.

## Prerequisites

- **Go** `1.27.4` or newer (matching [`go.mod`](go.mod))
- **Node.js** `24 LTS` (or `22.12+ LTS`) and **npm** (used to build the frontend PWA)
- **TMDB Read Access Token** — free API v4 Read Access Token from [TMDB API Settings](https://www.themoviedb.org/settings/api)
- **Aside Browser** *(optional)* — only needed if you enable local streaming provider sync (`SYNC_ENABLED=true`)

## Quickstart

1. **Install frontend dependencies and build the binary** (builds `web/dist` and embeds it into `./bin/mediahub` before generating your password hash):
   ```bash
   cd web && npm ci && cd ..
   make build
   ```
2. **Create a private environment file**:
   ```bash
   cp .env.example .env && chmod 600 .env
   ```
3. **Generate `AUTH_SECRET` and `HOUSEHOLD_PASSWORD_HASH`**:
   ```bash
   openssl rand -hex 32
   ./bin/mediahub hash-password
   ```
   Edit `.env` to set `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, and `TMDB_READ_TOKEN`. Always **single-quote** `HOUSEHOLD_PASSWORD_HASH` so `$` characters in the Argon2id PHC string are preserved verbatim when sourcing `.env`:
   ```dotenv
   AUTH_SECRET='<output-of-openssl-rand-hex-32>'
   HOUSEHOLD_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=2$...'
   TMDB_READ_TOKEN='<your-tmdb-v4-read-access-token>'
   ```
4. **Load `.env` and start the server**:
   ```bash
   set -a && source .env && set +a
   ./bin/mediahub serve
   ```
5. **Sign in**: Open `http://127.0.0.1:8080` in your browser and sign in with your household password.

## Configuration & Local Data

- By default, `mediahub serve` binds strictly to loopback (`127.0.0.1:8080`), requires `AUTH_SECRET` (>= 32 bytes) and a valid Argon2id PHC `HOUSEHOLD_PASSWORD_HASH` before starting, and refuses non-loopback binding unless `APP_ORIGIN` (`https://...`) and `TRUSTED_PROXIES` are also explicitly configured and valid.
- You can change the household password anytime in **Settings → Household Password**. Updated passwords are stored as an Argon2id hash in SQLite (`settings.household_password_hash`), take effect immediately across restarts, and revoke all other active sessions. If you ever get locked out, stop `mediahub serve` and run `./bin/mediahub reset-password` to clear the SQLite override so `HOUSEHOLD_PASSWORD_HASH` from `.env` takes effect again.
- Mutable runtime state—SQLite database (`./data/db/media.sqlite`), cached poster thumbnails (`./data/posters/`), hot backups (`./data/backups/`), optional browser profiles (`./data/browser-profiles/`), and diagnostics (`./data/debug/`)—lives under `data/`, which is gitignored.

## Provider Integrations

Use **Settings → Integrations** to add a connection, enable capabilities, optionally set `target_profile_name` for multi-profile streaming accounts (e.g. Netflix), and map provider profiles to local profiles. Use **Sync All** to trigger a refresh across all enabled connections at once, or **Sync now** on an individual card.

Local collection requires `SYNC_ENABLED=true`, a dedicated browser profile ID on the connection, and reviewed scripts under `collectors/` at the paths declared in the [runtime registry](internal/sync/runtime.go). Set `BROWSER_RUNTIME=aside` and an absolute `ASIDE_CLI_PATH` for Aside, or `BROWSER_RUNTIME=playwright` and an absolute `PLAYWRIGHT_RUNNER_PATH` for a Playwright runner that implements the collector protocol. The HTML fixtures under `testdata/collectors/` are parser references.

With `SYNC_SCHEDULE_ENABLED=true` (opt-in; default `false`), `mediahub serve`'s in-process scheduler refreshes enabled connections (daily history/progress, weekly watchlist) and pauses on `auth_required` or `circuit_open`. Run `./bin/mediahub sync --once` for a one-shot pass. See [macOS launchd setup](docs/macos-launchd.md).

After a sync, check the connection card for the result. A mass-drop warning preserves the proposed removals for review. Choose **Confirm removals** to apply the pending proposal or **Discard removals and reset** to leave the provider list intact and resume collection. Assign or dismiss shared and unmapped viewings in **History → Unmapped inbox**. Promote provider titles from **Library → Provider watchlists** to add them to the local watchlist.

Use **Collector review** in History or Settings to match unresolved provider observations to catalog titles and episodes, or skip them. Unlock the affected local profiles before reviewing protected observations or confirming their removals.

## Backups & Restore

While `mediahub serve` runs, it creates a hot SQLite snapshot every 24 hours and catches up after startup or sleep. Settings shows the last successful SQLite backup, backup health, retention limits, and recent files. It also supports manual snapshots, JSON downloads, and JSON restores up to 10 MiB. Unlock every PIN-protected profile before using those manual controls.

```bash
./bin/mediahub backup
./bin/mediahub backup --out /path/to/snapshot.sqlite
./bin/mediahub restore /path/to/archive.json
```

The CLI uses `DATA_DIR`, `DATABASE_PATH`, and `BACKUP_DIR` from the environment. For retention settings, encrypted off-device copies, and step-by-step recovery and verification, see the [disaster recovery runbook](docs/disaster-recovery.md).

## Documentation

- [Technical Design Document (v0.2)](docs/personal-media-hub-design.md) — Architecture, relational data model, household auth & loopback security posture, reconciliation rules, and OpenAPI surface.
- [Private HTTPS LAN/VPN deployment](docs/lan-vpn-deployment.md) — Caddy internal CA and DNS-01 configs, Tailscale Serve (and Tailscale Services), and iPhone/iPad offline PWA setup.
- [macOS `launchd` setup, scheduler, and `mediahub sync --once`](docs/macos-launchd.md)
- [Disaster recovery runbook](docs/disaster-recovery.md)
- [Opt-in authenticated collector smoke test](docs/collector-smoke-test.md)
- [Security Policy](SECURITY.md)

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

# 5. Run full test suite (OpenAPI freshness check, collectors check, web production build, Vitest, and go test -race ./...)
make test
```

The Playwright test uses the built Go binary and a temporary SQLite database. It requires an FTS5-enabled `sqlite3` with the trigram tokenizer on your PATH. The commands below install the browsers and run the test:

```bash
cd web && npx playwright install chromium webkit && cd ..
make test-e2e
```

## Attribution & Disclaimers

> This product uses the TMDB API but is not endorsed or certified by TMDB.

The bundled TMDB logo (`web/public/icons/tmdb-logo.svg`) is the unmodified official primary short logo from [TMDB Logos & Attribution](https://www.themoviedb.org/about/logos-attribution).

The optional local browser collectors (Netflix, Prime Video, Disney+, HBO Max, Apple TV+, and Rakuten Viki) are provided strictly for personal, local-only household use against your own authenticated browser sessions. This project is not affiliated with, endorsed by, or sponsored by any of those streaming services. You are responsible for ensuring your use complies with applicable terms of service.

## License

[MIT](LICENSE)
