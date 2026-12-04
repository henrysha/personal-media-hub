# Personal Media Hub — Technical Design Document

| Field | Value |
| --- | --- |
| Status | Proposed / pre-implementation |
| Version | 0.2 |
| Date | 2026-12-01 |
| Audience | Personal developer and household users |
| Deployment | Self-hosted single Go binary on macOS (or Linux home server); embedded Vite React PWA |
| Primary stack | Go (`net/http`, `chi` + `huma`, `sqlc`, `modernc.org/sqlite`), Vite, React, TypeScript, TanStack Router & Query, Tailwind CSS |
| External integrations | TMDB API (public catalog & watch providers); Aside Browser CLI/REPL or Playwright (optional collection runtime) |

## 1. Executive summary

Build a private, centralized application for discovering movies and TV shows across existing streaming subscriptions, maintaining a canonical personal library and viewing history, and understanding subscription costs and value.

The system runs as a **single self-contained Go binary** (`cmd/mediahub`) that embeds the compiled **Vite + React + TypeScript PWA** (`embed.FS` / `go:embed`) and SQL migrations, owning all personal data in a local SQLite database (`./data/db/media.sqlite`). It uses TMDB for public media metadata and regional streaming availability, caching compressed poster thumbnails locally (`./data/posters/`). Aside Browser is the preferred initial runtime for collecting read-only data exposed by authenticated streaming websites via static, reviewed scripts invoked over `os/exec` JSON `stdin`/`stdout`. Browser collection remains strictly optional: manual tracking, Netflix CSV imports, and portable JSON exports/restores work without it, and Playwright is a drop-in runtime alternative.

The application is built for personal and cooperative household use rather than commercialization. Every trade-off prioritizes operational simplicity, security by default, offline resilience, data portability, and zero recurring infrastructure cost over multi-tenant scale or universal provider coverage.

### 1.1 Key architectural decisions

| Decision | Rationale |
| --- | --- |
| Single-binary Go daemon + embedded SPA | One ~20 MB static executable embeds SQL migrations and `web/dist`, eliminating Node.js runtime management and multi-process worker coordination |
| Vite React PWA over Next.js or native apps | One TypeScript codebase for desktop, iPhone, and iPad Safari with a Workbox static app shell and IndexedDB query cache—without RSC flight-payload fragility |
| Pure-Go SQLite (`modernc.org/sqlite`) + `sqlc` | Built-in FTS5 (`trigram`) and Online Backup API with zero CGO cross-compile friction; raw SQL migrations + `sqlc` prevent ORM drift on virtual tables and triggers |
| In-process scheduler & single-writer WAL topology | One process owns a `MaxOpenConns(1)` `BEGIN IMMEDIATE` writer pool plus concurrent WAL readers, eliminating cross-process `SQLITE_BUSY` contention |
| OpenAPI 3.1 REST contract (`/api/*`) | Single HTTP middleware boundary (`huma`) generates frontend TypeScript types from one source of truth instead of duplicating validation across RSC/Server Actions |
| Loopback-by-default + Phase 1 household auth | Explicit `127.0.0.1:8080` bind, startup LAN guard, Argon2id session cookies, and CSRF/Origin/CSP protections guard **all** reads and writes from day one |
| TMDB + local poster cache for public catalog | Avoid maintaining a global catalog while keeping library browsing and artwork fast and offline-capable |
| Local SQLite as canonical source of truth | Remote provider watchlists and unmapped shared-profile observations are isolated from canonical local library state |
| Deterministic subprocess collection + circuit breakers | Static allowlisted scripts with JSON `stdin`/`stdout`, fenced SQLite leases, and empty-DOM/mass-drop circuit breakers prevent silent data loss |
| Two-stage local recommendation scoring + MMR | Transparent affinity scoring followed by Maximal Marginal Relevance diversity reranking—no paid LLM, embedding service, or cloud vector store |
| Dated subscription price & entitlement model | Unified single-service and bundle entitlements with effective-dated price periods preserve historical cost-per-hour accuracy across price hikes |

## 2. Goals and scope

### 2.1 Functional requirements

| ID | Requirement | Priority |
| --- | --- | --- |
| F01 | Search movies and TV series by English, Korean, original, and localized aliases (local FTS5 `trigram` + TMDB) | P0 |
| F02 | Discover titles available on currently entitled streaming services in the configured region (including ad-tier/channel mappings) | P0 |
| F03 | Display title details, locally cached posters, seasons, episodes, hydration status, and regional availability | P0 |
| F04 | Manage watchlists; mark titles, seasons, or episodes watched, in progress, paused, dropped, or dismissed | P0 |
| F05 | Track single and bundled subscriptions, dated price periods, billing intervals, renewals, commitments, and must-keep flags | P0 |
| F06 | Import Netflix viewing history (both basic 2-column and GDPR CSV variants) plus lossless versioned JSON export/restore | P0 |
| F07 | Authenticate household sessions and support individual viewer profiles, a shared household profile, and optional profile PINs | P0 |
| F08 | Recommend unwatched titles across individual or joint household profiles with MMR diversity reranking | P0 |
| F09 | Synchronize exposed provider history, watchlists, and playback progress via local browser collectors | P1, subject to feasibility |
| F10 | Display connection health, fenced sync status, circuit-breaker warnings, unmapped profile events, and unresolved title matches | P1 |
| F11 | Compute historical subscription cost-per-hour, watchlist coverage, and constraint-aware rotation suggestions | P1 |
| F12 | Offer provider watchlist write-back with explicit per-action confirmation | P2, optional |
| F13 | Natural-language filter translation using an optional local model (Ollama / MLX) | P2, optional |

`P0` = core MVP (Phases 1–2); `P1` = automated personal workflow (Phase 3); `P2` = optional extensions. Automated browser collection is explicitly non-blocking for shipping and daily use of the core application.

### 2.2 Non-functional requirements

- **Zero mandatory cloud dependencies**: No hosted database, external queue/cache (Redis), paid AI API, Trakt, Younify, FX feed, or bank/email scraping.
- **Single-process operational footprint**: One Go binary (`mediahub`) serves the embedded PWA, `/api/*` endpoints, and in-process background scheduler/sync runner.
- **Two-tier offline resilience**:
  1. *WAN offline, local server reachable*: Full library reads/writes, local FTS5 search, subscription analytics, and locally cached posters continue without internet; only uncached TMDB lookups and live provider syncs require WAN connectivity.
  2. *Host unreachable / MacBook asleep*: The installed Vite PWA serves its precached Workbox app shell and IndexedDB-persisted TanStack Query cache so desktop and iPhone/iPad Safari users can browse their library, watchlists, and subscriptions read-only with clear offline indicators.
- **Mandatory Phase 1 security**: Explicit `127.0.0.1:8080` default bind, Argon2id-backed household sessions gating **all** personal reads and writes, strict CSRF/Origin/Host/CSP enforcement, and zero storage of streaming passwords, cookies, payment cards, or MFA tokens.
- **Idempotency and non-destructive failure modes**: Repeated CSV/JSON imports and retried sync runs produce zero duplicate observations while preserving legitimate intra-day rewatches. Provider outages, selector changes, or empty-DOM glitches never delete or corrupt local library state.
- **Consistent portability**: Daily hot backups via SQLite's Online Backup API plus lossless versioned JSON export and transactional restore without proprietary tooling.

### 2.3 Non-goals

Video playback or hosting, media downloading, bypassing DRM/CAPTCHA/access controls, network-traffic or native Apple TV playback interception, mirroring the global TMDB catalog, multi-household public SaaS tenancy, social feeds, automated subscription purchases/cancellations, and universal streaming provider coverage.

## 3. User experience

### 3.1 Primary screens

| Screen | Contents |
| --- | --- |
| Sign in & profile picker | Household password login, Netflix-style viewer profile selector (`individual` or `household`), optional 4–6 digit profile PIN unlock |
| Home | Continue watching, recommended tonight (individual or joint household), newly aired episodes, upcoming subscription renewals |
| Discover | English/Korean/localized search, entitled-provider filter, genre, language, release year, rating, runtime, completed-series toggle |
| Title details | Synopsis, aliases, season/episode checklist, hydration indicator, verified `https:` availability links, local watchlist & provider-list badges |
| Library | Canonical tabs (`want_to_watch`, `watching`, `caught_up`, `completed`, `paused`, `dropped`, `favorites`, `dismissed`) + per-provider watchlist filter |
| History | Chronological `watch_events`, precision badge (exact time vs date-only), append-only corrections/voids, unmapped shared-profile holding queue |
| Subscriptions | Active/past single & bundled plans, dated price periods, monthly-equivalent spend, cost-per-hour, coverage, and rotation planner |
| Settings & integrations | Profiles & household member mappings, `provider_profiles` mappings, collector health & circuit-breaker alerts, CSV/JSON imports, backups & lossless restore |

### 3.2 Key workflows

**Find something tonight:** Select an `individual` viewer or the `household` profile, filter to active subscription entitlements, exclude completed, dropped, and `dismissed_at` titles, score and MMR-rerank candidates, and open the verified `https:` TMDB/JustWatch or provider link. When browsing offline on iPhone/iPad while the host sleeps, review the cached watchlist and recommendations in read-only mode.

**Track viewing:** Mark an episode, full season, or movie watched manually, upload a Netflix CSV, or trigger an allowlisted collector. Imported titles immediately enter the library while background TMDB hydration fetches season/episode counts; ongoing shows transition to `caught_up` only once `episodes_fetched_at` is populated and all released regular episodes are watched.

**Manage subscriptions:** Record single-service or bundled plans with dated price periods (`effective_from` / `effective_to`), `must_keep` flags, and `commitment_until` lock-in dates. Review utilization and rotation candidates without historical cost-per-hour distortion after provider price hikes; execute any plan changes manually at the provider.

## 4. Architecture

```mermaid
flowchart TD
    Clients["Mac / iPhone / iPad PWA (Workbox Shell + IndexedDB Cache)"] -->|"127.0.0.1:8080 or Private HTTPS Proxy / VPN"| Middleware["Security Middleware (Host, Auth Session, Origin/CSRF, CSP)"]

    subgraph Daemon["Single Go Binary (cmd/mediahub)"]
        Middleware --> SPA["Embedded Vite React SPA (go:embed web/dist)"]
        Middleware --> API["REST/JSON API (/api/* + Huma OpenAPI 3.1)"]
        API --> Domain["Domain Services (Catalog, Library, History, Subs, Recs)"]
        API --> Importers["Bounded Importers & Lossless Restore (<= 10 MiB)"]
        Importers --> Domain
        Scheduler["In-Process Scheduler & Single-Flight Sync Runner"] --> SyncSink["SyncSink (Fenced Lease Commit)"]
        API -->|"POST /api/internal/sync-results"| SyncSink
        Domain --> DBPool["SQLite Pool: 1 Writer (BEGIN IMMEDIATE) + WAL Readers"]
        SyncSink --> DBPool
        Domain --> TMDBClient["Rate-Limited TMDB Client (x/time/rate)"]
        Scheduler --> Runtime["BrowserRuntime (exec.CommandContext + JSON stdin/stdout)"]
        BackupSvc["Backup Service (SQLite Online Backup API)"] --> DBPool
    end

    DBPool --> SQLite[("SQLite DB + FTS5 trigram (./data/db/media.sqlite)")]
    TMDBClient --> Posters[("Local Poster Cache (./data/posters)")]
    TMDBClient --> TMDB["TMDB REST API"]
    BackupSvc --> Backups[("Consistent Snapshots & Exports (./data/backups)")]
    Runtime --> Collectors["Static Reviewed Collectors (./collectors/*)"]
    Collectors --> Aside["Aside CLI / REPL"]
    Collectors -. "alternative" .-> PW["Playwright Persistent Context"]
    Aside --> Sites["Signed-in Streaming Websites"]
    PW --> Sites
```

### 4.1 Why Go + Vite React PWA replaced Next.js

Revisiting the v0.1 Next.js App Router + Drizzle + separate Node worker design surfaced five structural mismatches for a private, local-first household appliance:

1. **Zero SSR/SEO value for an authenticated private app**: Every data view sits behind a household login. Server-side rendering, React Server Components (RSC), and dynamic metadata generation add framework complexity with zero public indexing benefit.
2. **Reliable offline PWA shell on Safari**: A Vite + `vite-plugin-pwa` (Workbox) static app shell paired with TanStack Query persisted to IndexedDB (`idb-keyval`) loads predictably on desktop and iPhone/iPad Safari even when the host MacBook is asleep—eliminating Next.js App Router RSC flight-payload cache misses and broken client transitions during offline navigation.
3. **Single HTTP security and schema boundary**: Consolidating all reads and mutations behind an explicit `/api/*` JSON API backed by OpenAPI 3.1 (`huma`) enforces authentication, CSRF/Origin checks, and input validation in one middleware chain and generates frontend TypeScript types from a single schema—instead of maintaining parallel guards across RSC renders, Server Actions, and Route Handlers.
4. **Elimination of multi-process SQLite WAL contention**: Running a Next.js web process alongside an out-of-process Node sync worker creates cross-process lock contention (`SQLITE_BUSY`) during batch imports and sync commits. An in-process Go scheduler and single-flight sync runner share one process-owned SQLite coordination layer (`MaxOpenConns(1)` writer pool + concurrent WAL reader pool).
5. **Self-contained ~20 MB single-binary deployment**: Pure-Go `modernc.org/sqlite` + `go:embed` compiles the HTTP server, SPA assets, SQL migrations, and CLI utilities into a single static binary (`mediahub`) that runs cleanly under macOS `launchd` (`KeepAlive`) or on a minimal Linux/Mac mini home server without shipping a Node.js runtime or `node_modules`.

### 4.2 Trust boundaries and data ownership

All personal state—`media.sqlite`, cached poster thumbnails, consistent backups, and optional Playwright profiles—lives under `./data/` on the host with `0700` directory and `0600` file permissions. Streaming credentials and session cookies remain exclusively inside the user's dedicated browser profile and never enter the Go process or SQLite.

TMDB receives only public catalog and watch-provider queries (plus image fetches on cache miss), never user profiles, ratings, or watch histories; searches for uncached titles necessarily disclose the queried title string or TMDB ID to TMDB. Collector subprocesses run without shell interpolation, receive stripped environment variables (excluding `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, and `TMDB_READ_TOKEN`), read structured JSON parameters on `stdin`, and emit bounded JSON observations on `stdout`. Because Aside Browser is a third-party product with its own account, sync, and AI settings, those settings must be audited before enabling it; invoking a local CLI does not by itself guarantee zero vendor telemetry.

### 4.3 Technology choices

| Layer | Choice |
| --- | --- |
| Backend & daemon | Go LTS (`cmd/mediahub`), standard `net/http`, `chi` router, `embed.FS` (`go:embed`) for SPA and SQL migrations |
| API & contract | Versioned JSON REST (`/api/*`) via `huma` v2 (OpenAPI 3.1 validation & spec emission) + generated TS types (`openapi-typescript` / `oapi-codegen` / `tygo`) |
| Frontend PWA | Vite, React, TypeScript, Tailwind CSS, TanStack Router, TanStack Query (IndexedDB cache persistence), `vite-plugin-pwa` (Workbox) |
| Database & SQL | Local SQLite (`./data/db/media.sqlite`) via pure-Go `modernc.org/sqlite` (`mattn/go-sqlite3` with `-tags "fts5"` as CGO alternative), `sqlc`, raw SQL migrations |
| Search | SQLite FTS5 (`trigram` tokenizer) + normalized alias B-tree prefix fallback (`< 3` chars) locally; rate-limited TMDB search remotely |
| Concurrency & jobs | In-process Go scheduler & single-flight sync runner (`context.Context`, `errgroup`, `golang.org/x/time/rate`), fenced SQLite leases, macOS `launchd` |
| Auth & crypto | Argon2id (`golang.org/x/crypto/argon2`) for household password & optional profile PINs; SHA-256 hashed session tokens in `sessions`; `HttpOnly` cookies |
| Browser collection | `exec.CommandContext` invoking allowlisted static scripts in `./collectors/` (JSON `stdin`/`stdout`) via Aside CLI/REPL or Playwright |
| Testing | `go test -race ./...` (unit, WAL/lease concurrency, migration upgrade, auth/CSRF matrix, round-trip restore), Vitest (`web/` & `testdata/`), Playwright |
| Deployment & access | Single binary bound explicitly to `127.0.0.1:8080` by default; optional private HTTPS LAN/VPN reverse proxy (Caddy / Tailscale Serve) |

### 4.4 SQLite driver, connection pools, and why `sqlc` + raw SQL

- **Pure-Go driver (`modernc.org/sqlite`)**: Compiles SQLite's amalgamation in pure Go (`CGO_ENABLED=0`) with FTS5 (`trigram` tokenizer included) and SQLite's Online Backup API enabled out of the box, simplifying reproducible builds across Apple Silicon macOS and Linux home servers. Because access sits behind standard `database/sql` + `sqlc` interfaces, CGO `mattn/go-sqlite3` compiled with `-tags "fts5"` remains a drop-in alternative if ever desired.
- **Process-owned dual pool topology**:
  - `dbWrite`: Configured with `SetMaxOpenConns(1)` and `BEGIN IMMEDIATE` transactions. Every mutation acquires SQLite's write lock upfront and serializes cleanly in Go without mid-transaction read-to-write `SQLITE_BUSY_SNAPSHOT` deadlocks.
  - `dbRead`: Configured with `SetMaxOpenConns(max(4, runtime.NumCPU()))` to serve concurrent UI/API reads over snapshot-isolated WAL frames while sync or hydration writes proceed.
  - **Per-connection `PRAGMA` initialization** (enforced via driver connection hook):
    ```sql
    PRAGMA journal_mode = WAL;
    PRAGMA synchronous = NORMAL;
    PRAGMA foreign_keys = ON;
    PRAGMA busy_timeout = 5000;
    PRAGMA temp_store = MEMORY;
    ```
- **Why `sqlc` + versioned raw SQL migrations (`internal/db/migrations/`)**: External-content `FTS5(..., tokenize='trigram')` virtual tables, `AFTER INSERT/UPDATE/DELETE` index-maintenance triggers, scoped partial unique indexes (`WHERE ... IS NOT NULL`), and multi-column `CHECK` constraints across nullable foreign keys are first-class SQLite features that ORMs (such as Drizzle or GORM) either cannot express or repeatedly corrupt during schema-diff generation. Writing explicit `.sql` migrations keeps DDL exact and auditable, while `sqlc` verifies queries against that exact schema at compile time and generates zero-reflection Go types.

### 4.5 Repository layout

```text
personal-media-hub/
  cmd/
    mediahub/                    # Single-binary CLI & server entrypoint (serve, sync --once, backup, restore, hash-password)
  internal/
    config/                      # Env/flag loader & fail-closed loopback/auth/proxy startup validation
    auth/                        # Argon2id verifier, household session store, profile PINs, Host/Origin/CSRF/CSP middleware
    api/                         # Chi + Huma OpenAPI 3.1 route handlers, DTO schemas, embedded SPA handler
    domain/                      # Pure domain logic: catalog, library, history, subscriptions, recommendations
    db/
      migrations/                # Embedded sequential .sql migrations (Phase 1–2 core + Phase 3 sync tables)
      queries/                   # sqlc-annotated SQL queries
      sqlc/                      # Generated type-safe Go query & model code
    tmdb/                        # Rate-limited TMDB client (x/time/rate), async season hydrator, poster cache writer
    sync/                        # In-process scheduler, single-flight runner, BrowserRuntime, SyncSink, circuit breakers
    importers/                   # Streaming bounded (<= 10 MiB) Netflix 2-col/GDPR CSV & generic JSON parsers, lossless restore
    backup/                      # SQLite Online Backup API hot snapshots, retention pruning, versioned JSON export
  collectors/                    # Static, reviewed Aside REPL / Playwright / CDP scripts (JSON stdin -> JSON stdout)
    netflix/
    prime-video/
    disney-plus/
    hbo-max/
  web/                           # Vite + React + TypeScript + Tailwind + TanStack Router/Query PWA (built to web/dist)
    public/
    src/
  testdata/                      # Sanitized collector HTML/JSON snapshots & Netflix 2-col / GDPR CSV fixtures
  data/                          # Gitignored mutable runtime state (0700 directory permissions)
    db/                          # media.sqlite (+ -wal, -shm)
    posters/                     # Locally cached compressed poster thumbnails
    backups/                     # Consistent SQLite hot backups & scheduled JSON exports
    browser-profiles/            # Optional dedicated Playwright persistent browser contexts
    debug/                       # Opt-in sanitized collector diagnostic artifacts
  docs/
    personal-media-hub-design.md
  .env.example
  .gitignore
  README.md
```

## 5. Data model

The Mermaid ER diagram and entity table below correspond **1:1 across all 23 relational tables** (with the derived `media_search_fts` FTS5 external-content virtual index documented in Section 5.2).

**Migration staging across phases**: Phases 1–2 create the 18 core auth, catalog, library, history, import, and subscription tables. The 5 browser-sync tables (`connections`, `provider_profiles`, `sync_runs`, `playback_snapshots`, `provider_watchlist_items`)—along with the `provider_profile_id` and `sync_run_id` foreign-key columns on `watch_events` and `import_records`—are introduced in **Phase 3 migrations** after the Phase 0 integration spike validates real provider payloads.

```mermaid
erDiagram
    profiles ||--o{ sessions : "active_in"
    profiles ||--o{ profile_members : "household_has"
    profiles ||--o{ profile_members : "member_in"
    profiles ||--o{ library_entries : "owns"
    profiles o|--o{ watch_events : "records"
    profiles o|--o{ playback_snapshots : "observes"
    profiles o|--o{ import_jobs : "uploads"
    profiles o|--o{ provider_profiles : "maps_to"

    media_titles ||--o{ media_title_aliases : "aliased_as"
    media_titles ||--o{ episodes : "contains"
    media_titles o|--o{ external_ids : "identified_by"
    episodes o|--o{ external_ids : "identified_by"
    media_titles ||--o{ library_entries : "tracked_in"
    media_titles ||--o{ availability : "offered_as"
    media_titles ||--o{ watch_events : "viewed"
    episodes o|--o{ watch_events : "identifies"
    watch_events o|--o| watch_events : "superseded_by"
    media_titles ||--o{ playback_snapshots : "position_for"
    episodes o|--o{ playback_snapshots : "episode_pos"
    media_titles ||--o{ provider_watchlist_items : "listed_in"

    providers ||--o{ provider_tmdb_mappings : "maps_tmdb"
    providers ||--o{ availability : "offers"
    providers ||--o{ subscription_entitlements : "included_in"
    providers o|--o{ watch_events : "streamed_on"
    providers ||--o{ playback_snapshots : "observed_on"
    providers ||--o{ connections : "connected_via"

    subscriptions ||--o{ subscription_price_periods : "priced_by"
    subscriptions ||--o{ subscription_entitlements : "entitles"

    connections ||--o{ provider_profiles : "exposes"
    connections ||--o{ sync_runs : "executes"
    provider_profiles o|--o{ watch_events : "originates"
    provider_profiles o|--o{ playback_snapshots : "reports"
    provider_profiles ||--o{ provider_watchlist_items : "maintains"
    sync_runs o|--o{ provider_watchlist_items : "verified_in"

    import_jobs o|--o{ import_records : "stages"
    sync_runs o|--o{ import_records : "stages"
    media_titles o|--o{ import_records : "matches_title"
    episodes o|--o{ import_records : "matches_episode"
    import_records o|--o{ watch_events : "produces"

    settings {
        text key PK
        text value_json
        text updated_at
    }
```

| Table | Phase | Important fields, foreign keys, and constraints |
| --- | :---: | --- |
| `sessions` | 1 | `id`, `token_hash` (UNIQUE SHA-256 of cookie secret), nullable `active_profile_id` (`-> profiles.id`), `unlocked_profiles_json`, `created_at`, `last_seen_at`, `expires_at`, `user_agent`, `ip_addr` |
| `profiles` | 1 | `id`, `name` (UNIQUE), `kind` (`CHECK (kind IN ('individual', 'household'))`), nullable `pin_hash` (Argon2id), `preferences_json`, `created_at`, `updated_at` |
| `profile_members` | 1 | `household_profile_id` (`-> profiles.id`), `member_profile_id` (`-> profiles.id`); PK `(household_profile_id, member_profile_id)`, `CHECK (household_profile_id <> member_profile_id)` |
| `media_titles` | 1 | `id`, `type` (`'movie' \| 'tv'`), nullable `tmdb_id`, `title`, `original_title`, `original_language`, `release_year`, `runtime_minutes`, nullable `series_status`, nullable `season_count`, nullable `poster_local_path`, `metadata_json`, `fetched_at`, nullable `episodes_fetched_at`; partial `UNIQUE (type, tmdb_id) WHERE tmdb_id IS NOT NULL` |
| `media_title_aliases` | 1 | `id`, `title_id` (`-> media_titles.id` CASCADE), `alias`, `normalized_alias`, `language_tag` (`'en'`, `'ko'`, `'original'`, etc.), `source`; `UNIQUE (title_id, normalized_alias)`, B-tree index on `normalized_alias` |
| `episodes` | 1 | `id`, `title_id` (`-> media_titles.id` CASCADE), nullable `tmdb_episode_id` (UNIQUE), `season_number`, `episode_number`, `name`, `air_date` (`YYYY-MM-DD`), nullable `runtime_seconds`; `UNIQUE (title_id, season_number, episode_number)` |
| `external_ids` | 1 | `id`, `namespace`, `external_id`, `entity_type` (`'title' \| 'episode'`), nullable `title_id` (`-> media_titles.id` CASCADE), nullable `episode_id` (`-> episodes.id` CASCADE), `confidence`; `CHECK ((entity_type = 'title' AND title_id IS NOT NULL AND episode_id IS NULL) OR (entity_type = 'episode' AND episode_id IS NOT NULL AND title_id IS NULL))`, `UNIQUE (namespace, entity_type, external_id)` |
| `library_entries` | 1 | `profile_id` (`-> profiles.id` CASCADE), `title_id` (`-> media_titles.id` CASCADE), `watchlist`, `favorite`, nullable `status_override`, nullable `rating` (1–10), `notes`, nullable `dismissed_at`, `created_at`, `updated_at`; PK `(profile_id, title_id)` |
| `providers` | 1 | `id` (slug), `display_name`, `home_url` (`https:` CHECK), nullable `account_url` (`https:` CHECK), `is_active` |
| `provider_tmdb_mappings` | 1 | `provider_id` (`-> providers.id` CASCADE), `region`, `tmdb_provider_id`, `tier_kind` (`'standard' \| 'ads' \| 'addon_channel'`), `include_by_default`; PK `(provider_id, region, tmdb_provider_id)` |
| `availability` | 1 | `id`, `title_id` (`-> media_titles.id` CASCADE), `provider_id` (`-> providers.id` CASCADE), `tmdb_provider_id`, `region`, `offer_type` (`'flatrate' \| 'ads' \| 'free' \| 'rent' \| 'buy'`), nullable `source_link` (`https:` CHECK), `observed_at`, `expires_at`; `UNIQUE (title_id, provider_id, tmdb_provider_id, region, offer_type)` |
| `watch_events` | 1 (+3) | `id`, nullable `profile_id` (`-> profiles.id`), nullable `provider_profile_id` (`-> provider_profiles.id`, Phase 3), `title_id` (`-> media_titles.id`), nullable `episode_id` (`-> episodes.id`), nullable `provider_id` (`-> providers.id`), nullable `import_record_id` (`-> import_records.id`), `source`, nullable `external_event_key`, `watched_date` (`YYYY-MM-DD` NOT NULL), nullable `watched_at` (UTC RFC3339), nullable `progress_seconds`, `completion_state`, nullable `superseded_by_id` (`-> watch_events.id`), nullable `voided_at`, `created_at`; `CHECK (profile_id IS NOT NULL OR provider_profile_id IS NOT NULL)`, scoped partial unique index on `(profile_id, provider_id, source, external_event_key) WHERE profile_id IS NOT NULL AND external_event_key IS NOT NULL` (plus provider-profile equivalent when `profile_id IS NULL`) |
| `settings` | 1 | `key` (PK), `value_json`, `updated_at`; stores non-secret household settings (`region`, `language`, `timezone`, `reporting_currency`, `require_profile_pins`, `cache_policy`, `sync_schedule`) |
| `subscriptions` | 2 | `id`, `name`, `billing_interval` (`'monthly' \| 'annual' \| 'custom_months'`), `interval_months`, `started_on` (`YYYY-MM-DD`), nullable `ended_on`, nullable `next_renewal_on`, `status`, `must_keep` (bool), nullable `commitment_until` (`YYYY-MM-DD`), `notes`, `created_at`, `updated_at` (no `provider_id` or `bundle_id`—unified via `subscription_entitlements`) |
| `subscription_price_periods` | 2 | `id`, `subscription_id` (`-> subscriptions.id` CASCADE), `currency` (ISO 4217), `amount_minor` (int), `reporting_fx_rate` (explicit manual rate to `settings.reporting_currency`, `1.0` when matching), `effective_from` (`YYYY-MM-DD`), nullable `effective_to` (`YYYY-MM-DD`); non-overlapping per subscription |
| `subscription_entitlements` | 2 | `subscription_id` (`-> subscriptions.id` CASCADE), `provider_id` (`-> providers.id` CASCADE), nullable `plan_tier`, `cost_weight` (default `1.0`); PK `(subscription_id, provider_id)` |
| `import_jobs` | 2 | `id`, nullable `profile_id` (`-> profiles.id`), `format` (`'netflix_csv_basic' \| 'netflix_csv_gdpr' \| 'generic_json'`), `source_sha256`, nullable `date_order` (`'MDY' \| 'DMY' \| 'YMD'`), `status`, `counts_json`, nullable `error_message`, `created_at`, nullable `completed_at` |
| `import_records` | 2 (+3) | `id`, nullable `import_job_id` (`-> import_jobs.id` CASCADE), nullable `sync_run_id` (`-> sync_runs.id` CASCADE, Phase 3), nullable `target_profile_id`, nullable `provider_profile_id`, `source_key`, `sanitized_payload_json`, `payload_sha256`, `match_status`, nullable `matched_title_id`, nullable `matched_episode_id`, `created_at`, nullable `resolved_at`; `CHECK ((import_job_id IS NOT NULL AND sync_run_id IS NULL) OR (import_job_id IS NULL AND sync_run_id IS NOT NULL))` |
| `connections` | 3 | `id`, `provider_id` (`-> providers.id` CASCADE), `adapter` (`'aside' \| 'playwright' \| 'remote_push'`), `enabled`, `browser_profile_ref`, nullable `lease_owner`, nullable `lease_token` (monotonic fencing token), nullable `lease_expires_at`, nullable `last_success_at`, `health_state`, `health_detail` |
| `provider_profiles` | 3 | `id`, `connection_id` (`-> connections.id` CASCADE), `external_profile_key`, `display_name`, nullable `profile_id` (`-> profiles.id` SET NULL), `is_kids`; `UNIQUE (connection_id, external_profile_key)` |
| `sync_runs` | 3 | `id`, `connection_id` (`-> connections.id` CASCADE), `lease_token`, `capability`, `started_at`, nullable `finished_at`, `status`, nullable `checkpoint_cursor`, `counts_json`, `warnings_json`, nullable `sanitized_error` |
| `playback_snapshots` | 3 | `id`, nullable `profile_id` (`-> profiles.id` CASCADE), nullable `provider_profile_id` (`-> provider_profiles.id` CASCADE), `title_id` (`-> media_titles.id` CASCADE), nullable `episode_id` (`-> episodes.id` CASCADE), `provider_id` (`-> providers.id` CASCADE), nullable `progress_seconds`, nullable `duration_seconds`, `observed_at`; `CHECK (profile_id IS NOT NULL OR provider_profile_id IS NOT NULL)` |
| `provider_watchlist_items` | 3 | `id`, `provider_profile_id` (`-> provider_profiles.id` CASCADE), `title_id` (`-> media_titles.id` CASCADE), nullable `external_item_key`, `first_seen_at`, `last_seen_at`, nullable `removed_at`, nullable `last_sync_run_id` (`-> sync_runs.id` SET NULL); `UNIQUE (provider_profile_id, title_id)` |

### 5.1 State, precision, tombstone, and profile-mapping semantics

- **Canonical local library vs remote watchlists**: `library_entries` is strictly user-owned local state. Provider watchlists populate `provider_watchlist_items` as separate source memberships (viewable as provider badges/filters or one-click promoted to `library_entries`). Remote removals only set `provider_watchlist_items.removed_at` and never mutate `library_entries`. Setting `library_entries.dismissed_at` suppresses unwanted titles from Discover and Recommendations without fabricating watch history.
- **Episode hydration guard on series status**: Derived series state distinguishes `caught_up` (`series_status` ongoing) from `completed` (`series_status IN ('ended', 'canceled')`), excluding season `0` specials by default. Crucially, the domain layer **never derives `caught_up` or `completed` while `media_titles.episodes_fetched_at IS NULL`**—preventing newly imported TV shows with `0` cached episodes from falsely displaying as completed before background TMDB season hydration finishes.
- **Calendar-date vs UTC-instant precision & append-only corrections**:
  - `watch_events.watched_date` (`YYYY-MM-DD` text) is mandatory and stores date-only CSV imports verbatim without converting through UTC midnight (which otherwise shifts dates backward in US timezones). `watched_at` (nullable UTC RFC3339) is set only when an exact timestamp is observed; when set, `watched_date` is projected in `settings.timezone`.
  - User edits never overwrite or delete imported rows: retracting a mistaken viewing sets `voided_at`, and modifying a viewing inserts a replacement row (`source = 'correction'`) and sets `superseded_by_id` on the original row. Keeping the tombstoned original row intact with its `external_event_key` guarantees subsequent CSV imports or collector syncs remain idempotent and never resurrect user-corrected mistakes.
- **Unmapped shared provider profiles**: `watch_events.profile_id` is nullable whenever `provider_profile_id` is set. Activity collected from an unmapped or shared living-room provider profile is stored with `profile_id = NULL`, isolated from every individual viewer's library and recommendations, and held in `/api/history/unmapped` until mapped to an `individual` or `household` profile.

### 5.2 Localized & Korean search (`media_title_aliases` + FTS5 `trigram`)

`media_titles` and `media_title_aliases` store canonical, original, translated, and romanized titles (for example, English `Squid Game` alongside Korean `오징어 게임`). SQL triggers synchronize alias rows into an external-content FTS5 virtual table configured with `tokenize = 'trigram case_sensitive 0'`.

- **Queries with `>= 3` Unicode characters (runes)**: Execute against `media_search_fts MATCH`, giving fast case-insensitive substring and phrase matching across both Latin and Hangul scripts without word-segmentation gaps.
- **Queries with `< 3` characters**: Because trigram indexes require at least 3 runes (missing short titles such as `킹덤` (`Kingdom`, 2 Hangul syllables) or `Up`), the repository layer automatically falls back to an indexed prefix/exact query (`normalized_alias LIKE ? || '%'`) over `media_title_aliases(normalized_alias)`.
- **Remote fallback**: When online and the user requests catalog search, local hits merge with rate-limited TMDB `/3/search/multi` results (`language` from settings plus original-language matching for non-ASCII queries), caching newly viewed titles and aliases on demand.

## 6. Catalog, availability, and local media caching

Use TMDB's search, discovery, movie/TV details, season details, alternative titles, and watch-provider endpoints with configurable default region (`US`), language (`en-US`), and timezone (`America/New_York`).

Example discovery query constructed dynamically from `subscription_entitlements` joined with `provider_tmdb_mappings` (`region = 'US' AND include_by_default = 1`, e.g., Netflix Standard `8` + Netflix Standard with Ads `1796`, Disney+ `337`):

```http
GET /3/discover/tv?watch_region=US&with_watch_providers=8%7C1796%7C337&with_watch_monetization_types=flatrate%7Cads&sort_by=popularity.desc
```

Modeling `provider_tmdb_mappings(provider_id, region, tmdb_provider_id, tier_kind, include_by_default)` solves TMDB's split watch-provider IDs across ad-supported tiers and regional catalog variants while keeping paid add-on channels (`tier_kind = 'addon_channel'`, `include_by_default = 0`, such as Prime Video Channels or Apple TV Channels) excluded unless explicitly entitled. `flatrate`/`ads` offers remain catalog hints rather than proof of plan-tier entitlement; `rent` and `buy` offers stay segregated and never qualify a title as "included with your subscriptions."

### 6.1 Rate limiting, async hydration, and poster caching

- **Token-bucket rate limiting**: All outbound TMDB calls pass through a single in-process `golang.org/x/time/rate.Limiter` (default 20 req/s steady, burst 30) with `429 Retry-After` respect, `10s` per-request timeouts, and stale-if-error fallback.
- **Asynchronous season/episode hydration**: Large imports resolve `media_titles` first and enqueue TV series onto an in-process background hydration worker that fetches `/3/tv/{id}` (`series_status`, `season_count`) and `/3/tv/{id}/season/{n}` (`episodes`), setting `episodes_fetched_at` atomically once all regular seasons are stored.
- **Local poster thumbnail cache (`./data/posters/`)**: Poster thumbnails (`w342` WebP/JPEG) for library, watchlist, and cached discovery titles are downloaded once, validated (MIME type, `<= 2 MiB` byte cap, image header decode), saved under `./data/posters/`, and served from `/api/posters/:file`. Offline LAN and PWA sessions render full artwork without external requests to `image.tmdb.org`.
- **Refresh TTLs & attribution**: Availability refreshes after 24 hours, returning/in-production TV metadata after 24 hours, and ended movies/series after 7 days, in compliance with TMDB terms (never mirroring the full catalog). Display TMDB and JustWatch attribution and validate every persisted `source_link` via `net/url` to allow `https:` schemes only.

## 7. Streaming account integration and import parsers

### 7.1 Hardened subprocess boundary (`BrowserRuntime`)

Aside Browser provides a local CLI and browser REPL (`aside`); Playwright persistent contexts provide an open-source alternative. Collectors run strictly on the user's machine against streaming accounts the user signed into manually inside a dedicated browser profile, reading only user-visible account data where permitted and never bypassing sign-in, MFA, CAPTCHA, access controls, or DRM.

To prevent command and script injection (`H4`), `BrowserRuntime` enforces four invariants:

1. **No shell, no dynamic JS string interpolation**: Never invoke `sh -c` or construct `aside repl "... ${cursor} ..."` strings. `(providerId, capability)` resolves via a static Go map to a reviewed script file inside `./collectors/`.
2. **Executable & script path verification**: Before `exec.CommandContext`, verify that the configured binary (`ASIDE_CLI_PATH` or Playwright runner) and collector script are regular files owned by the running UID (or root) with neither group-write nor world-write permissions (`mode.Perm() & 0o022 == 0`).
3. **Structured JSON over `stdin` / bounded `stdout`**: Pass collector inputs (`provider_profile_key`, `cursor`, `since`, `max_items`) exclusively as serialized JSON over `stdin`. Read `stdout` and `stderr` through `io.LimitReader` (`<= 10 MiB`) under a strict context deadline, with sanitized diagnostics.
4. **Environment scrubbing**: Spawn subprocesses with an explicit minimal `Env` allowlist (`PATH`, `HOME`, `TMPDIR`, browser profile dir)—never inheriting `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, `SYNC_INGEST_TOKEN`, or `TMDB_READ_TOKEN`.

### 7.2 Go collector and `SyncSink` interfaces

```go
package sync

import (
	"context"
	"encoding/json"
	"time"
)

type Capability string       // "history" | "watchlist" | "progress" | "billing"
type CollectionStatus string // "complete" | "partial" | "auth_required" | "unsupported" | "failed"

type CollectInput struct {
	Capability         Capability `json:"capability"`
	ProviderProfileKey string     `json:"provider_profile_key"`
	Cursor             string     `json:"cursor,omitempty"`
	Since              string     `json:"since,omitempty"`
	MaxItems           int        `json:"max_items"`
}

// PageAssertion supplies mandatory DOM verification signals for the empty-snapshot circuit breaker.
type PageAssertion struct {
	AuthenticatedMarkerSeen bool   `json:"authenticated_marker_seen"`
	EmptyStateSentinelSeen  bool   `json:"empty_state_sentinel_seen"`
	ObservedURL             string `json:"observed_url"`
}

type CollectionResult struct {
	Status     CollectionStatus  `json:"status"`
	Records    []json.RawMessage `json:"records"`
	NextCursor string            `json:"next_cursor,omitempty"`
	ObservedAt time.Time         `json:"observed_at"`
	Assertion  PageAssertion     `json:"assertion"`
	Warnings   []string          `json:"warnings,omitempty"`
}

type BrowserRuntime interface {
	// scriptID must exist in the static reviewed collector registry.
	Run(ctx context.Context, scriptID string, input CollectInput) (CollectionResult, error)
}

type ProviderCollector interface {
	ProviderID() string
	Capabilities() []Capability
	Collect(ctx context.Context, input CollectInput) (CollectionResult, error)
}

type LeaseFence struct {
	ConnectionID string `json:"connection_id"`
	LeaseOwner   string `json:"lease_owner"`
	LeaseToken   int64  `json:"lease_token"`
}

// SyncSink decouples collector execution from database persistence:
// LocalDBSyncSink commits directly in-process via BEGIN IMMEDIATE;
// HTTPSyncSink posts to POST /api/internal/sync-results for split-host setups.
type SyncSink interface {
	Commit(ctx context.Context, fence LeaseFence, batch ValidatedBatch) (CommitSummary, error)
}
```

### 7.3 Netflix official CSV variants & bounded upload parsing

All file uploads (`POST /api/imports` and `POST /api/restore`) wrap the HTTP body in `http.MaxBytesReader` (`<= 10 MiB`), stream-parse directly without writing client-supplied filenames to disk, compute `source_sha256`, and bound individual field lengths.

The Netflix importer natively supports **both** official Netflix export formats:

| Variant | Columns & characteristics | Normalization, date, and deduplication rules |
| --- | --- | --- |
| **Basic `ViewingActivity.csv`** (Account -> Viewing Activity -> Download all) | 2 columns (`Title,Date`), single-profile export with no profile name, no timestamps, no duration, and locale-dependent short dates (`3/4/26`, `25/11/2026`) | 1. Requires explicit `target_profile_id`.<br>2. **Ambiguous date guard**: Pre-scans all rows; if no day component `> 12` disambiguates `MM/DD` vs `DD/MM`, holds `import_jobs.status = 'pending_confirmation'` until the user confirms `MDY` or `DMY`. Writes `watched_date` (`YYYY-MM-DD`) with `watched_at = NULL`.<br>3. **Colon title parsing**: Matches longest known series-title prefix in `media_title_aliases` plus localized season/part markers (`Season N`, `Limited Series`, `Part N`, `시즌 N`) rather than splitting naively on the first `:`.<br>4. **Multiset deduplication**: Assigns 0-based `occurrence_index` per `(profile_id, 'netflix_csv', watched_date, normalized_title)` within the file so legitimate same-day rewatches survive while re-importing overlapping CSVs creates zero duplicates. |
| **GDPR / Privacy archive `CONTENT_INTERACTION/ViewingActivity.csv`** | Multi-column (`Profile Name`, `Start Time` UTC, `Duration`, `Attributes`, `Title`, `Supplemental Video Type`, `Device Type`, `Bookmark`, `Latest Bookmark`, `Country`) | 1. Skips trailers/hooks/promos where `Supplemental Video Type` is non-empty (unless explicitly included).<br>2. Maps `Profile Name` through configured profile mappings (holding unmapped shared profiles for review rather than guessing).<br>3. Stores exact UTC `watched_at`, projects `watched_date` in household timezone, populates `progress_seconds` from `Duration`, and deduplicates via `(profile_id, 'netflix', 'netflix_csv', sha256(ProfileName + StartTime + Title))`. |

### 7.4 Provider feasibility matrix

| Provider / method | History | Watchlist / progress | Billing | Initial action |
| --- | --- | --- | --- | --- |
| Netflix official CSV (2-col & GDPR) | Documented export | Not in 2-col; bookmark in GDPR | Separate in GDPR | Implement first (Phase 2) |
| Netflix via Aside / Playwright | Candidate | Candidate | Candidate | Validate in Phase 0 spike |
| Prime Video via Aside / Playwright | Unverified | Unverified | Unverified | Spike if subscribed |
| Disney+ via Aside / Playwright | Unverified | Unverified | Unverified | Spike if subscribed |
| HBO Max via Aside / Playwright | Unverified | Unverified | Unverified | Spike if subscribed |
| Apple TV+ / Hulu / other | Unverified | Unverified | Unverified | Prioritize actual household plans |
| Manual & batch episode tracking | Yes | Yes (canonical local) | Yes | Phase 1 baseline |

Browser collectors do not intercept native Apple TV or iOS video playback; cross-device sync works strictly to the extent the streaming service reflects TV/mobile playback in its web-accessible account activity or continue-watching surfaces.

### 7.5 Deterministic collection before AI agents & runtime alternatives

Collectors execute static reviewed parsers against expected DOM/JSON structures. When a provider alters its markup, the collector fails closed, logs a sanitized diagnostic, and surfaces a health alert for developer repair—never falling back to unattended LLM-generated code or unverified agent guesses. Playwright with a dedicated persistent profile under `./data/browser-profiles/` implements the identical `BrowserRuntime` JSON `stdin`/`stdout` protocol if Aside's pricing, privacy terms, or stability prove unsuitable.

## 8. Synchronization, fenced leases, and circuit breakers

```mermaid
sequenceDiagram
    participant S as In-Process Runner
    participant W as SQLite (dbWrite)
    participant B as BrowserRuntime / Collector
    participant K as SyncSink

    S->>W: BEGIN IMMEDIATE — acquire lease (lease_owner, lease_token++, lease_expires_at)
    W-->>S: LeaseFence granted + checkpoint cursor
    S->>B: exec.CommandContext (JSON stdin -> bounded JSON stdout)
    B-->>S: CollectionResult + PageAssertion
    S->>S: Run Empty-DOM & >50% Mass-Drop Circuit Breakers
    S->>S: Validate schema, normalize, resolve external_ids & aliases
    S->>K: Commit(ctx, LeaseFence, ValidatedBatch)
    K->>W: BEGIN IMMEDIATE — verify connections.lease_token == fence.LeaseToken
    W-->>K: Fence valid (abort if expired/superseded across sleep/wake)
    K->>W: Stage import_records, merge watch_events / snapshots / provider_watchlist_items
    K->>W: Save checkpoint, health_state, release lease, COMMIT
```

### 8.1 Fenced leases across macOS sleep/wake and split-host option (`H2`)

In-memory mutexes alone cannot protect long-running browser collections across macOS laptop sleep/wake cycles (where process monotonic clocks pause while wall-clock lease TTLs elapse, or where `mediahub sync --once` / a remote collector runs concurrently).

- **Database-enforced fencing**: `connections` stores `lease_owner`, a monotonically incremented integer `lease_token`, and UTC `lease_expires_at`. Acquiring a lease runs inside `BEGIN IMMEDIATE`, increments `lease_token`, and records it on `sync_runs`.
- **Commit-time token check**: Every `SyncSink.Commit` opens `BEGIN IMMEDIATE` and verifies `SELECT lease_token FROM connections WHERE id = ?` matches `fence.LeaseToken` before writing a single observation. If the laptop slept past `lease_expires_at` and a newer run acquired `lease_token + 1`, the awakened stale goroutine aborts cleanly with zero out-of-order writes.
- **In-process single-flight + `SyncSink` transport**: An in-process single-flight coordinator additionally serializes browser invocations sharing the same browser profile. When running all-in-one on a Mac, `LocalDBSyncSink` commits directly to `dbWrite`; if the core server later moves to a headless Linux/Mac mini while Aside stays on a desktop Mac, the collector switches to `HTTPSyncSink`, posting identical fenced payloads to `POST /api/internal/sync-results` authenticated via `SYNC_INGEST_TOKEN`.

### 8.2 Empty-DOM and mass-drop snapshot circuit breaker (`H3`)

Streaming web apps routinely render `0` items—or a truncated DOM—during A/B markup rollouts, profile-selection interstitials, regional redirects, or stalled client hydration. Treating an unverified empty response as an authoritative snapshot would wipe `provider_watchlist_items`. Three circuit-breaker rules prevent this:

1. **Mandatory empty-watchlist sentinel**: A collector result with `status == "complete"` and `len(records) == 0` is accepted as genuinely empty **only** if `assertion.AuthenticatedMarkerSeen == true` (verified signed-in account/profile DOM element) **and** `assertion.EmptyStateSentinelSeen == true` (verified provider-specific "Your watchlist is empty" DOM element). If either marker is absent, the runner overrides `status` to `"failed"`, sets `connections.health_state = 'circuit_open'`, and performs **zero** removals.
2. **>50% drop downgrade**: When a `provider_profile` currently has `>= 5` active (`removed_at IS NULL`) `provider_watchlist_items` and a new `"complete"` snapshot would remove `> 50%` of them, the runner automatically downgrades the run to `status = "partial"` with warning `mass_drop_circuit_breaker`, inserts any newly observed items, suppresses all `removed_at` updates, and requires explicit user confirmation in Settings before applying mass removals.
3. **Strict local isolation**: Even validated remote watchlist removals only stamp `provider_watchlist_items.removed_at` and never touch canonical `library_entries`.

### 8.3 Conflict rules

| Data domain | Reconciliation policy |
| --- | --- |
| Watch history (`watch_events`) | Append-only; user edits create `correction` rows + `superseded_by_id` or `voided_at` tombstones; re-imports stay idempotent |
| Canonical watchlist (`library_entries`) | Strictly user-controlled local state; never modified or deleted by provider collectors |
| Provider watchlists (`provider_watchlist_items`) | Per-provider membership; `removed_at` applied only on sentinel-verified `complete` snapshots passing the `<= 50%` drop guard |
| Unmapped provider profiles | Stored with `profile_id = NULL` + `provider_profile_id`; held out of personal libraries until explicitly mapped |
| Playback progress (`playback_snapshots`) | Latest verified observation per `(provider_profile_id, title_id, episode_id)`; manual completion overrides take precedence |
| Subscriptions | Manual source of truth; optional Phase 3 billing observations stage as read-only suggestions until user-approved |
| Ambiguous title/episode matches | Staged in `import_records` with `match_status = 'needs_review'`; never mutate completion state until confirmed |

### 8.4 Schedule and `launchd` reliability

`mediahub serve` runs as a single user-level macOS `launchd` LaunchAgent (`KeepAlive = true`) when browser collection requires an interactive GUI login session. When `SYNC_SCHEDULE_ENABLED=true` (explicit opt-in, default `false`), its in-process scheduler checks due jobs on startup and after macOS wake notifications (`LastSuccessAt` + configured interval: manual `Sync now` initially, then optional daily history/progress and weekly watchlist refreshes), running browser collectors serially with bounded exponential backoff on transient errors and immediate pause on `auth_required` or `circuit_open`. One-shot CLI runs (`mediahub sync --once`) call the running daemon's local API or, if stopped, acquire the same SQLite fenced lease directly. The daemon dispatch uses the loopback `POST /api/internal/sync-trigger` endpoint, authenticated by the same `SYNC_INGEST_TOKEN` HMAC as `/api/internal/sync-results` and never by a browser session. See [macOS launchd setup](macos-launchd.md).

## 9. Recommendation engine

Recommendations require zero external AI APIs. Candidates come from cached catalog entries, TMDB discovery, and TMDB recommendations/similar endpoints for positively rated or completed library titles. Only positive signals (high ratings, favorites, completed/rewatched titles) contribute positive affinity; abandoned (`dropped`), retracted (`voided_at`), or `dismissed_at` titles act as negative signals or hard exclusions.

### 9.1 Candidate filtering

- **Subscription-only feed**: Require a non-expired regional `flatrate` or `ads` `availability` row mapped via `provider_tmdb_mappings` to an active `subscription_entitlements` provider; surface stale or unverified availability under a clearly labeled badge.
- **Hard exclusions**: Exclude titles with `dismissed_at IS NOT NULL`, `status_override = 'dropped'`, or already `completed` status (unless a "Rewatch favorites" filter is active). Keep `continue_watching` strictly separate from new-title discovery.
- **User & household filters**: Language, genre, runtime ceiling, release-year window, movie vs TV, completed-series-only (`series_status IN ('ended', 'canceled')`), and episode-count budget.

### 9.2 Two-stage scoring and greedy MMR diversity reranking

To keep per-title relevance well-defined while preventing monotonous top-N feeds (for example, ten consecutive dark crime thrillers from one franchise), scoring is explicitly split into two stages:

**Stage 1 — Intrinsic candidate score (`base_score` in `[0, 1]`)**:

```text
base_score(c) = 0.40 * content_affinity(c)
              + 0.30 * explicit_preference_affinity(c)
              + 0.20 * bayesian_quality_prior(c)
              + 0.10 * freshness(c)
```

- `bayesian_quality_prior` applies a vote-count-shrunk rating (`(v / (v + m)) * R + (m / (v + m)) * C`) with log-popularity damping so niche acclaimed titles compete fairly with blockbusters.
- For `household` profiles, individual `base_score` values are computed across mapped `profile_members` and combined as `mean(member_scores) - veto_penalty` (penalizing titles any member rated `<= 4`, `dropped`, or `dismissed`).

**Stage 2 — Greedy Maximal Marginal Relevance (MMR) + category-cap reranking**:

Over the top `K = 100` candidates by `base_score`, iteratively build the ordered recommendation list `S` of size `N`:

```text
next_pick = argmax_{c in TopK \ S} [ (1 - lambda) * base_score(c) - lambda * max_{s in S} similarity(c, s) ]
```

where `lambda = 0.15` and `similarity(c, s)` measures weighted Jaccard overlap across primary genres, TMDB keywords, franchise/collection ID, and primary streaming provider, paired with a sliding-window cap (at most 2 items from the same primary genre cluster or franchise within any 5-item window). Each card displays deterministic rule-based reason tags (e.g., *"Matches Korean mystery favorites"*, *"Included with Max"*, *"Joint pick for Household"*) rather than raw uncalibrated decimals.

Optional Phase 2+ enhancements—such as local `sqlite-vec` embeddings or an Ollama/MLX natural-language-to-filter translator—remain strictly opt-in and non-essential.

## 10. Subscription intelligence

Subscriptions unify single-service plans and multi-service bundles cleanly through three tables: `subscriptions` (billing contract, interval, renewal, `must_keep`, `commitment_until`), `subscription_price_periods` (`currency`, `amount_minor`, `reporting_fx_rate`, `effective_from`, `effective_to`), and `subscription_entitlements` (`subscription_id`, `provider_id`, `cost_weight`).

| Metric | Definition |
| --- | --- |
| Monthly equivalent spend | Sum of active `subscriptions` normalized to 1 month (`amount_minor * reporting_fx_rate / interval_months`) using the price period active today in `settings.reporting_currency` |
| Historical window cost | Day-by-day integral over `[start_date, end_date]` using whichever `subscription_price_periods` row was effective on each date—preserving historical accuracy across price hikes |
| Cost per observed hour | Historical window cost allocated to a subscription or entitled provider (`cost_weight`) divided by verified viewing hours in `[start_date, end_date]` (shown only when duration coverage `>= 70%`) |
| Utilization proxy | Distinct watched titles and active `watch_events` count when duration metadata (such as 2-column Netflix CSV) is unavailable |
| Watchlist coverage | Distinct `want_to_watch` / `watching` titles with current `flatrate`/`ads` availability under candidate entitlements divided by total eligible desired titles |

**Currency & bundle rules**: All cross-subscription rollups happen in `settings.reporting_currency` (default `USD`); a plan billed in another currency requires an explicit user-supplied `reporting_fx_rate` on its price period rather than silent external FX lookups. Bundles count once in total spend and allocate across entitled providers proportionally via `cost_weight`.

**Constraint-aware rotation planner**: Evaluates candidate subsets of household subscriptions (`2^k` enumeration for typical `k <= 12` plans) to minimize monthly equivalent cost for a user-chosen watchlist coverage target while honoring:
1. `must_keep = true` plans (never suggested for pause/cancel),
2. `commitment_until > today` lock-ins (annual prepaid or promotional commitments treated as fixed through expiry), and
3. Atomic bundle boundaries (comparing keeping a bundle vs replacing it with standalone plans).

All rotation outputs disclose stale availability windows, sunk annual costs, and reactivation price risks, and never trigger automated account actions.

## 11. Local API surface

All application endpoints live under `/api/*`, backed by an OpenAPI 3.1 specification (`huma`) from which `web/src/api/` TypeScript types are generated at build time.

**Uniform security matrix**:
- **Public endpoints**: Only `GET /api/health` (returns minimal `{"status":"ok"}` with zero counts or personal metadata) and `POST /api/auth/login` (rate-limited).
- **Session-protected endpoints**: **Every other `GET` and mutation endpoint** requires a valid `HttpOnly` household session cookie (`401 Unauthorized` otherwise), plus server-side profile PIN verification when accessing a PIN-locked profile (`403 Forbidden`), plus `Origin`/`Sec-Fetch-Site` and `X-CSRF-Token` validation on all `POST`/`PUT`/`PATCH`/`DELETE` requests.
- **Internal split-host ingest**: `POST /api/internal/sync-results` accepts a dedicated scoped `SYNC_INGEST_TOKEN` bearer HMAC header alongside a valid `LeaseFence`.

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/api/health` | Unauthenticated liveness probe (`{"status":"ok"}`) |
| POST | `/api/auth/login` | Rate-limited Argon2id household login; sets `HttpOnly` session cookie |
| POST | `/api/auth/logout` | Delete `sessions` row, clear cookie, instruct client to wipe IndexedDB cache |
| GET | `/api/auth/session` | Current session validity, active `profile_id`, and unlocked profile IDs |
| GET / POST | `/api/profiles` | List or create viewer profiles (`kind: individual \| household`, `member_profile_ids`, optional PIN) |
| PATCH / DELETE | `/api/profiles/:id` | Update profile preferences, household members, or PIN; delete profile |
| POST | `/api/profiles/:id/select` | Set active viewer profile on session (verifying profile PIN when enabled) |
| GET | `/api/search?q=...` | Local FTS5 `trigram` / `<3`-char alias prefix search + rate-limited TMDB lookup |
| GET | `/api/discover` | Entitled-subscription discovery via `provider_tmdb_mappings` |
| GET | `/api/titles/:id` | Title details, localized aliases, seasons/episodes, `episodes_fetched_at`, availability |
| GET | `/api/posters/:file` | Authenticated locally cached poster thumbnail from `./data/posters/` |
| GET | `/api/profiles/:id/library` | Paginated canonical local library & watchlist entries (plus optional provider-list filter) |
| PUT / DELETE | `/api/profiles/:id/library/:titleId` | Upsert watchlist, `status_override`, rating, notes, or `dismissed_at`; delete entry |
| GET / POST | `/api/profiles/:id/history` | Paginated `watch_events` and single manual watch event creation |
| POST | `/api/profiles/:id/history/batch` | Batch mark episodes, a full season, or all released episodes of a series watched |
| PATCH / DELETE | `/api/history/:id` | Append-only correction (`superseded_by_id`) or tombstone void (`voided_at`) |
| GET | `/api/history/unmapped` | List `watch_events` held on unmapped `provider_profiles` for assignment |
| GET | `/api/profiles/:id/recommendations` | Two-stage scored + MMR-diversified recommendations (individual or household) |
| GET / POST | `/api/subscriptions` | List or create subscriptions, `subscription_entitlements`, and `subscription_price_periods` |
| PATCH | `/api/subscriptions/:id` | Update status, renewal, `must_keep`, `commitment_until`, or append a dated price period |
| GET | `/api/subscriptions/insights` | Monthly spend, dated cost-per-hour, watchlist coverage, and rotation plans |
| POST | `/api/imports` | Streaming bounded (`<= 10 MiB`) CSV/JSON upload; creates `import_jobs` row |
| GET | `/api/imports/:id` | Import status, ambiguous date-order prompt (`MDY`/`DMY`), and `needs_review` records |
| POST | `/api/imports/:id/confirm` | Confirm CSV `target_profile_id` / `date_order` or submit manual title/episode matches |
| GET / PATCH | `/api/connections` | Integration capabilities, `health_state`, fenced lease status, and enable/disable toggle |
| GET / PATCH | `/api/connections/:id/profiles` | List `provider_profiles` and map them to local `individual` or `household` profiles |
| POST | `/api/connections/:id/sync` | Enqueue single-flight sync run for an allowlisted connection |
| GET | `/api/sync-runs/:id` | Sync run counts, checkpoint status, and sanitized circuit-breaker diagnostics |
| POST | `/api/internal/sync-results` | Fenced `SyncSink` ingest endpoint for optional split-host remote Mac collector |
| GET | `/api/export` | Lossless versioned JSON export of all personal relational tables (excluding secrets) |
| POST | `/api/restore` | Transactional lossless restore from a versioned `/api/export` bundle (creates pre-restore SQLite backup first; distinct from fuzzy `/api/imports`) |

## 12. Security, loopback binding, privacy, and deployment

### 12.1 Explicit loopback binding and fail-closed startup guard (`C2`)

The Go HTTP server never calls `http.ListenAndServe(":8080", ...)` with an implicit wildcard interface. Instead, `cmd/mediahub` resolves `addr := net.JoinHostPort(cfg.AppHost, cfg.AppPort)` (default `127.0.0.1:8080`) and binds via `net.Listen("tcp", addr)` after enforcing two startup invariants:

1. **Credentials required in Phase 1**: `AUTH_SECRET` (`>= 32` bytes of entropy) and `HOUSEHOLD_PASSWORD_HASH` (Argon2id PHC hash generated via `mediahub hash-password`) must be configured before the HTTP listener starts.
2. **Non-loopback safety gate**: If `cfg.AppHost` is not a loopback IP (`ip == nil || !ip.IsLoopback()`, such as `0.0.0.0`, a LAN IP, or a VPN interface), `mediahub serve` **refuses to start** unless `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, `APP_ORIGIN` (an explicit `https://` origin), and `TRUSTED_PROXIES` (explicit reverse-proxy IPs/CIDRs, when proxied) are all configured and valid.

### 12.2 Phase 1 household authentication and threat model (`C1`)

- **All reads and writes gated from Phase 1**: Resolving the v0.1 deferral gap, household authentication ships in **Phase 1** and protects every UI data query and `/api/*` endpoint (`GET /api/export`, history, library, posters, and subscriptions included), leaving only `GET /api/health`, `POST /api/auth/login`, and static unpersonalized SPA bundle assets accessible before login.
- **Session cookies & rate limits**: Successful Argon2id login creates a server-side `sessions` row (storing only `sha256(raw_token)`) and sets an `HttpOnly`, `SameSite=Lax`, `Path=/` cookie (`Secure` and `__Host-` prefixed whenever served over `https://`). Login attempts are rate-limited per client IP and globally to defeat brute-force guessing on a LAN.
- **Household threat model**: The default trust unit is a cooperative household sharing one household login, paired with a Netflix-style profile switcher (`individual` profiles plus a shared `household` profile) to keep viewing histories and recommendations organized without separate email/password accounts. Households wanting intra-household privacy can enable optional 4–6 digit Argon2id-hashed profile PINs (`settings.require_profile_pins`), enforced server-side on `session.unlocked_profiles_json`.

### 12.3 Host, Origin/CSRF, CSP, and link hardening (`C1`, `H4`)

- **DNS-rebinding `Host` allowlist**: Middleware rejects any HTTP request whose `Host` header does not match `net.JoinHostPort(cfg.AppHost, cfg.AppPort)` or the hostname of `APP_ORIGIN`, preventing malicious websites from reaching `127.0.0.1:8080` via DNS rebinding.
- **CSRF & Origin validation**: All state-changing methods (`POST`, `PUT`, `PATCH`, `DELETE`) verify that `Origin` matches the expected origin (`http://127.0.0.1:8080` on loopback or `APP_ORIGIN`), reject `Sec-Fetch-Site: cross-site`, and verify a session-bound `X-CSRF-Token` header.
- **Strict security headers**:
  - `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'`
  - `Referrer-Policy: no-referrer` (ensuring outbound clicks to Netflix/Disney+/TMDB leak neither internal origin URLs nor route parameters)
  - `X-Content-Type-Options: nosniff` and `X-Frame-Options: DENY`
- **External URL hygiene**: Every `providers.home_url`, `providers.account_url`, and `availability.source_link` is parsed via `net/url` and rejected unless `u.Scheme == "https"`, eliminating `javascript:`/`data:` XSS vectors in rendered links.

### 12.4 Filesystem, privacy, and consistent SQLite backups

- Create `./data/` subdirectories (`db`, `posters`, `backups`, `browser-profiles`, `debug`) with `0700` permissions and database/backup files with `0600` permissions on a FileVault-encrypted macOS volume; store secrets in macOS Keychain or a `0600` `.env` outside version control.
- Never log cookies, raw streaming account HTML, payment details, session tokens, or environment secrets. Default `LOG_LEVEL=info` emits structured redacted `slog` records.
- **Hot consistent backups**: Daily scheduled and pre-restore backups use SQLite's **Online Backup API** exposed by `modernc.org/sqlite` (never a raw `cp` of `media.sqlite` while `-wal` frames are active), writing timestamped snapshots to `./data/backups/` alongside periodic encrypted off-device copies and portable `/api/export` JSON archives.

### 12.5 Deployment phases and PWA offline behavior

1. **Initial (Single MacBook)**: Run `mediahub serve` under a user `launchd` plist (`KeepAlive`), bound to `127.0.0.1:8080`. Access directly on the Mac browser or installed desktop PWA.
2. **Household LAN / VPN PWA (iPhone, iPad, Mac)**: Place a private TLS reverse proxy (such as Caddy with a local/internal CA or DNS-01 certificate, or Tailscale Serve over a private tailnet—never public router port-forwarding) in front of `127.0.0.1:8080` and set `APP_ORIGIN=https://media.internal`. Safari installs the Vite PWA from the trusted `https://` origin. Workbox precaches the static bundle while TanStack Query persists read caches to IndexedDB: when the MacBook sleeps, iPhone/iPad users can still open the PWA and browse their watchlist, library, and subscriptions offline (read-only, with mutations disabled until connectivity returns). Signing out clears both the server session and local IndexedDB/CacheStorage caches.
3. **Optional always-on home server**: Deploy the `CGO_ENABLED=0` `mediahub` binary to a Mac mini or small Linux box for 24/7 household availability. Keep optional Aside desktop browser collection on a Mac if desired, pushing fenced batches to `POST /api/internal/sync-results`, or run Playwright headless/headed where provider terms and capabilities permit.

Example `.env.example` configuration:

```dotenv
# Network & explicit loopback bind (C2)
APP_HOST=127.0.0.1
APP_PORT=8080
# Required when exposing via private HTTPS LAN/VPN reverse proxy:
APP_ORIGIN=
TRUSTED_PROXIES=

# Storage & logging
DATABASE_PATH=./data/db/media.sqlite
POSTER_CACHE_DIR=./data/posters
BACKUP_DIR=./data/backups
LOG_LEVEL=info

# Phase 1 household authentication (C1) — generate hash via `mediahub hash-password`
AUTH_SECRET=
HOUSEHOLD_PASSWORD_HASH=

# Catalog & regional defaults
TMDB_READ_TOKEN=
DEFAULT_REGION=US
DEFAULT_LANGUAGE=en-US
DEFAULT_TIMEZONE=America/New_York

# Optional browser collection & scheduler (Phase 3)
BROWSER_RUNTIME=disabled
ASIDE_CLI_PATH=
SYNC_ENABLED=false
SYNC_SCHEDULE_ENABLED=false
SYNC_INGEST_TOKEN=
```

## 13. Testing and acceptance criteria

| Area | Verification & acceptance criterion |
| --- | --- |
| Go backend & concurrency | `go test -race ./...` passes with concurrent WAL readers alongside `MaxOpenConns(1)` `BEGIN IMMEDIATE` writes and zero `SQLITE_BUSY` errors |
| Migrations | Automated upgrade test applies every SQL migration sequentially from an empty DB (Phase 1 -> Phase 2 -> Phase 3), populates sample rows, and validates `PRAGMA foreign_key_check` |
| Security & auth matrix | Automated HTTP test table verifies **every** `/api/*` route (except `/api/health` and `/api/auth/login`) returns `401` without a session, rejects bad `Host` headers, blocks cross-origin mutations (`403`), and refuses non-loopback startup without `APP_ORIGIN` + auth secrets |
| Bilingual search | English, Korean (`오징어 게임`, 2-char `킹덤`), and localized aliases resolve accurately via FTS5 `trigram` (`>= 3` runes) and indexed prefix fallback (`< 3` runes) |
| Availability & tiers | Discovery expands `provider_tmdb_mappings` (including ad tiers, excluding unentitled add-on channels), separates `rent`/`buy`, and flags stale offers |
| Netflix CSV variants | Re-importing identical or overlapping 2-column and GDPR Netflix CSV fixtures yields zero duplicate `watch_events`, preserves intra-day rewatches (`occurrence_index`), prompts on ambiguous `MDY`/`DMY` dates, and parses colon-containing series titles |
| Episode hydration & status | Batch season/episode marking updates progress accurately; TV shows with `episodes_fetched_at IS NULL` never prematurely report `caught_up` |
| Profile isolation & tombstones | Unmapped `provider_profiles` events remain out of personal libraries (`profile_id IS NULL`); voided/superseded `watch_events` stay suppressed across re-imports |
| Fenced leases & circuit breakers | Simulated sleep/wake stale `lease_token` commits abort cleanly; 0-item snapshots without `EmptyStateSentinelSeen` and `>50%` watchlist drops trip circuit breakers with zero deletions |
| Subscriptions | Dated `subscription_price_periods`, bundles (`subscription_entitlements`), `must_keep`, and `commitment_until` fixtures produce exact monthly spend and historical cost-per-hour |
| Recommendations | Completed, `dropped`, and `dismissed_at` titles are excluded; Stage 2 MMR reranking enforces genre/franchise diversity across individual and joint `household` feeds |
| Backup & lossless restore | Online Backup API snapshot + `/api/export` -> `/api/restore` into an empty SQLite DB reproduces identical UUIDs, `watched_date`/`watched_at` values, tombstones, price history, and mappings |
| Offline PWA (`Vitest` & `Playwright`) | With TMDB/collectors disabled (server up) full local library works; with Go server stopped, Playwright verifies PWA app shell reload and read-only library browsing from IndexedDB cache |

Collector parser tests run deterministically in Vitest/Go against sanitized fixtures in `./testdata/`. Live authenticated streaming smoke tests and the Apple TV cross-device playback verification check remain strictly opt-in local developer checks and never run in CI.

## 14. Implementation roadmap

| Phase | Deliverables | Rough effort |
| --- | --- | ---: |
| 0 — Integration spike | Aside CLI `exec.CommandContext` JSON `stdin`/`stdout` smoke test, official Netflix 2-col & GDPR CSV capture, 2 subscribed provider DOM + empty-sentinel feasibility checks, Apple TV history check | 4–8 h |
| 1 — Core foundation & security | Single-binary Go server (`cmd/mediahub`), `chi` + `huma` OpenAPI 3.1 + TS codegen, Vite React PWA (`web/`), Phase 1 SQLite/FTS5 `trigram` + `sqlc` schema, loopback guard + Argon2id `sessions` auth + CSRF/Host/CSP middleware, rate-limited TMDB search/details + async season hydration + poster cache, profiles (`individual`/`household` + PINs), canonical watchlist & batch episode tracking | 14–20 h |
| 2 — Subscriptions, imports & portability | Phase 2 migrations (`subscriptions`, `subscription_price_periods`, `subscription_entitlements`, `import_jobs`, `import_records`), `provider_tmdb_mappings` discovery, dated cost-per-hour & rotation planner, two-stage scorer + MMR reranker, bounded Netflix 2-col/GDPR CSV & JSON importers, SQLite Online Backup API + lossless `/api/export` & `/api/restore` | 10–14 h |
| 3 — Browser collection & reconciliation | Phase 3 sync migrations (`connections`, `provider_profiles`, `sync_runs`, `playback_snapshots`, `provider_watchlist_items`), hardened `BrowserRuntime`, first validated collector, `SyncSink` (`LocalDBSyncSink` + `/api/internal/sync-results`), fenced leases, empty-DOM & `>50%` drop circuit breakers, unmapped-profile inbox, in-process scheduler & `launchd` setup | 10–16 h |
| 4 — Household LAN/PWA & polish | Private HTTPS proxy configuration (`APP_ORIGIN`, `TRUSTED_PROXIES`), Safari iPhone/iPad offline Workbox + IndexedDB read-only cache polish, automated backup retention & full disaster-recovery drill | 6–10 h |

Core self-contained product through Phase 2: **~28–42 hours** (including the Phase 0 spike). Full roadmap through Phase 4 with one validated automated provider: **~44–68 hours**. Additional provider collectors, ongoing selector maintenance, write-back (`F12`), and local LLM filter translation (`F13`) sit outside this baseline estimate.

### 14.1 Integration spike: go/no-go checklist

- [ ] Install Aside on macOS and verify non-interactive invocation from Go `exec.CommandContext` using fixed script files and JSON `stdin`/`stdout` (zero string interpolation).
- [ ] Audit provider terms of service and Aside's own account/sync/model privacy settings; confirm dedicated browser profile isolation.
- [ ] Export both basic 2-column and GDPR Netflix `ViewingActivity.csv` samples (if subscribed) and sanitize representative edge cases into `./testdata/`.
- [ ] Inspect 1–2 subscribed services for history, continue-watching, watchlist, and **explicit empty-watchlist DOM sentinels** + authenticated account markers.
- [ ] Watch one known episode on Apple TV and verify latency, precision (`watched_date` vs `watched_at`, progress), and profile attribution in web account activity.
- [ ] Test expired-session detection, macOS sleep/wake lease recovery, and `launchd` LaunchAgent execution under a logged-in macOS user session.
- [ ] Record supported capabilities, selector fragility risks, and go/no-go decision per provider before writing Phase 3 migrations.

**Go:** Enable Phase 3 Aside collector(s) only for capabilities that return deterministic, schema-validated records with reliable auth/empty-state sentinels and acceptable privacy posture. **No-go:** Rely on Phase 2 CSV/JSON imports and manual/batch tracking, or substitute Playwright persistent contexts where permitted.

## 15. Risks and open decisions

| Risk / open decision | Mitigation / resolution |
| --- | --- |
| Provider DOM changes or empty interstitials mimic empty watchlists | Mandatory `AuthenticatedMarkerSeen` + `EmptyStateSentinelSeen` assertion, `>50%` drop downgrade to `partial`, and strict separation from `library_entries` |
| macOS sleep/wake causes overlapping or stale sync commits | Monotonic `lease_token` fenced inside `BEGIN IMMEDIATE` via `SyncSink`, plus in-process single-flight runner |
| Provider terms prohibit automated browser reads | Review per provider in Phase 0; disable automated collector and use official exports (e.g., Netflix CSV) or manual tracking |
| Aside licensing, telemetry, or CLI breaking changes | Keep Aside behind `BrowserRuntime`; switch to Playwright persistent contexts without touching domain or `SyncSink` code |
| iOS Safari evicts PWA IndexedDB cache after extended inactivity | Treat SQLite + Online Backup snapshots on the host as canonical truth; IndexedDB is strictly a disposable offline read cache replenished on reconnect |
| Pure-Go `modernc.org/sqlite` performance vs CGO `mattn/go-sqlite3` | Household concurrency is tiny (1 writer, few readers); keep queries behind `database/sql` + `sqlc` so swapping drivers remains trivial |
| Ambiguous titles, colons in Netflix CSV, or shared profiles | Longest-prefix alias matching, `needs_review` queue, `MDY`/`DMY` confirmation prompt, and nullable `profile_id` holding queue for unmapped profiles |
| TMDB availability differs across ad tiers or add-on channels | Model `provider_tmdb_mappings` with `tier_kind` and `include_by_default`, show refresh timestamps, and separate `rent`/`buy` offers |
| Historical cost-per-hour skewed by streaming price increases | Effective-dated `subscription_price_periods` (`effective_from`, `effective_to`) integrated over the exact viewing window |
| Scope creep toward media server or multi-tenant SaaS | Enforce non-goals: single household login, zero video hosting/DRM touchpoints, no mandatory AI or cloud services |

## 16. References

Documentation and specifications reviewed as of 2026-12-01; third-party terms and APIs may evolve.

- [Aside developer documentation — local CLI, MCP and REPL](https://aside.com/developers)
- [Aside Help Center](https://docs.aside.com/) and [Aside privacy policy](https://aside.com/privacy)
- [TMDB API — non-commercial terms & attribution FAQ](https://developer.themoviedb.org/docs/faq)
- [TMDB API — search, movie/TV discovery, and watch providers](https://developer.themoviedb.org/reference/discover-tv)
- [Netflix Help — viewing history download and privacy archive](https://help.netflix.com/en/node/101917)
- [SQLite Online Backup API](https://sqlite.org/backup.html)
- [SQLite FTS5 Extension — `trigram` tokenizer](https://sqlite.org/fts5.html#the_trigram_tokenizer)
- [`modernc.org/sqlite` — CGO-free Go SQLite driver](https://pkg.go.dev/modernc.org/sqlite)
- [`sqlc` — compile-time type-safe SQL for Go](https://docs.sqlc.dev/)
- [Huma v2 — Go REST/HTTP API framework with OpenAPI 3.1](https://huma.rocks/)
- [Vite PWA Plugin (Workbox)](https://vite-pwa-org.netlify.app/) and [TanStack Query Persistence](https://tanstack.com/query/latest/docs/framework/react/plugins/persistQueryClient)
- [Playwright persistent browser contexts](https://playwright.dev/docs/api/class-browsertype#browser-type-launch-persistent-context)

## 17. Decision summary

Build Personal Media Hub v0.2 as a **single-binary Go daemon** (`cmd/mediahub`) embedding a **Vite + React + TypeScript PWA** (`web/`) backed by an in-process **SQLite WAL + FTS5 `trigram` database** (`modernc.org/sqlite` + `sqlc`) and an **OpenAPI 3.1** API boundary. Enforce loopback binding (`127.0.0.1:8080`), Argon2id household sessions, CSRF/Origin/Host/CSP protections, bounded uploads, and canonical local data isolation from Phase 1. Ship high-value manual tracking, bilingual search, dated subscription intelligence, and Netflix CSV / lossless JSON portability first, then layer optional Aside or Playwright collectors behind static subprocess allowlists, fenced SQLite leases, and empty-DOM circuit breakers wherever Phase 0 proves them reliable and permissible.
