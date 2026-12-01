# Personal Media Hub — Technical Design Document

| Field | Value |
| --- | --- |
| Status | Proposed / pre-implementation |
| Version | 0.1 |
| Date | 2026-11-30 |
| Audience | Personal developer and household users |
| Deployment | Self-hosted on macOS; browser/PWA clients |
| Primary stack | TypeScript, Next.js, SQLite, Drizzle |
| External integrations | TMDB (catalog); Aside Browser (optional collection runtime) |

## 1. Executive summary

Build a private, centralized application for discovering movies and TV shows across existing streaming subscriptions, maintaining a personal library and viewing history, and understanding subscription costs and value.

The application owns all personal data in a local SQLite database. It uses TMDB for public media metadata and regional streaming availability. Aside Browser is the preferred initial runtime for collecting data exposed by authenticated streaming websites, using deterministic scripts where permitted. It is an optional adapter, not a core dependency. Manual tracking and file imports work without it; Playwright is a potential replacement.

The system is intended for personal and household use, not commercialization. Prioritize reliability, simplicity, data portability, and minimal recurring costs over scale or comprehensive provider coverage.

### 1.1 Key architectural decisions

| Decision | Rationale |
| --- | --- |
| Self-hosted modular monolith | One deployable application, no distributed infrastructure |
| SQLite over PostgreSQL | Small household workload; simple backups and deployment |
| PWA over native apps | One codebase for desktop, iPhone and iPad |
| TMDB for public catalog | Avoid maintaining a comprehensive media database |
| Local data as source of truth | No mandatory Trakt, Younify or external account for library data |
| Aside REPL for initial automation | Reuse browser-managed authentication and deterministic automation |
| Read-only provider collection first | Reduce risk, accidental changes and synchronization conflicts |
| Local recommendation scoring | No required LLM, embedding service or paid AI API |
| Manual subscription registry first | Few subscriptions; no banking or email account access required |

## 2. Goals and scope

### 2.1 Functional requirements

| ID | Requirement | Priority |
| --- | --- | --- |
| F01 | Search movies and TV series by title, including localized titles | P0 |
| F02 | Discover titles available on currently subscribed services in the configured region | P0 |
| F03 | Display title details, posters, seasons, episodes and availability | P0 |
| F04 | Create watchlists; mark titles/episodes watched, in progress, paused or dropped | P0 |
| F05 | Track subscriptions, price, billing frequency, renewals and active periods | P0 |
| F06 | Import Netflix viewing history from user-provided CSV; generic JSON import/export | P0 |
| F07 | Maintain separate viewer profiles and a shared household watchlist | P0 |
| F08 | Recommend unwatched titles based on preferences and existing subscriptions | P0 |
| F09 | Synchronize exposed provider history, watchlists and progress using local browser adapters | P1, subject to feasibility |
| F10 | Display integration health, last sync time, errors and unresolved title matches | P1 |
| F11 | Estimate subscription utilization and suggest subscription rotation | P1 |
| F12 | Offer provider watchlist write-back with explicit confirmation | P2, optional |
| F13 | Natural-language discovery using an optional local model | P2 |

P0 = core MVP; P1 = enhanced personal workflow; P2 = optional. Automated collection is valuable but deliberately not a release blocker for the core app.

### 2.2 Non-functional requirements

- No required cloud hosting, hosted database, paid AI service, Trakt, Younify, or bank integration.
- Core library reads and writes continue without internet, provided the local server is reachable; new catalog searches and provider collection require connectivity.
- No storage of streaming passwords, session cookies or authentication tokens in the application database.
- Repeated imports must be idempotent; preserve legitimate repeat viewings when the source distinguishes them.
- Provider outages must not corrupt existing personal records or block the core UI.
- Backup and restore must be possible without a proprietary service.
- Prefer a single running application plus an optional on-demand worker; no dedicated queue server.

### 2.3 Non-goals

Video playback or hosting, downloading video, bypassing DRM or access controls, cross-device real-time playback interception, global streaming catalog mirroring, social networking, commercial billing, automated subscription purchases/cancellations, and universal streaming provider coverage.

## 3. User experience

### 3.1 Primary screens

| Screen | Contents |
| --- | --- |
| Home | Continue watching, recommended tonight, upcoming episodes, renewal reminders |
| Discover | Search, provider filters, genre, language, release year, rating, runtime |
| Title details | Synopsis, seasons/episodes, availability, watchlist and watched actions |
| Library | Want to watch, watching, caught up, completed, paused, dropped, favorites |
| History | Chronological viewings, source, date, profile, corrections and imports |
| Subscriptions | Active and past plans, costs, renewal dates, value and rotation suggestions |
| Settings / integrations | Viewer profiles, provider mappings, sync status, imports, exports, backups |

### 3.2 Key workflows

**Find something tonight:** select a viewer or household, filter to active subscriptions, exclude completed or dismissed titles, rank candidates, and open the provider website or TMDB availability page. Only display direct playback links when a reliable source supplies them.

**Track viewing:** manually mark an episode complete, import history, or run a permitted provider collector. Update progress only after identity resolution and validation. For ongoing series, distinguish caught up from completed.

**Manage subscriptions:** record a plan and effective dates, see monthly-equivalent cost, review catalog coverage, and decide whether to keep or pause the plan. Any actual cancellation happens manually at the provider.

## 4. Architecture

```mermaid
flowchart TD
    Clients[Mac / iPhone / iPad browsers or PWA] -->|LAN or private VPN| App[Next.js UI and local API]
    App --> Services[Domain services]
    Services --> DB[(SQLite)]
    Services --> Catalog[Catalog adapter]
    Catalog --> TMDB[TMDB API]
    Scheduler[macOS launchd or manual sync] --> Worker[Local sync worker]
    Worker --> DB
    Worker --> Collectors[Provider collectors]
    Collectors --> Aside[Aside CLI / REPL]
    Collectors -. alternative .-> PW[Playwright]
    Aside --> Sites[Signed-in streaming websites]
    PW --> Sites
    Import[CSV / JSON files] --> Services
    DB --> Backup[Local backup and export]
```

### 4.1 Trust boundaries and data ownership

The personal database, UI, worker and backup files live on the host. Browser authentication stays in the browser's credential/session storage. TMDB receives public catalog requests, not a complete personal history or profile. Searches and title lookups still disclose queried titles to the catalog service. Aside may have its own account, synchronization and model dependencies; review those settings before enabling it. Do not assume that using its local CLI guarantees zero external communication.

### 4.2 Technology choices

| Layer | Choice |
| --- | --- |
| UI/API | Next.js App Router, React, TypeScript, Route Handlers |
| UI styling | Tailwind CSS or existing component library |
| Database | SQLite on local disk, Drizzle ORM, migrations, foreign keys, WAL mode |
| Search | SQLite FTS5 for local catalog; TMDB search for uncached titles |
| Validation | Zod for input, provider payloads and configuration |
| Jobs | Small TypeScript worker, SQLite-backed sync state, launchd on macOS |
| Browser automation | Aside CLI/REPL; optional Playwright persistent context |
| Testing | Vitest, fixture-based parser tests, Playwright UI tests |
| Deployment | Native Node.js on macOS; containerization optional for the core only |
| Access | Loopback by default; private HTTPS LAN/VPN access for household devices |

Use a supported Node.js LTS release and pin dependencies. A native worker avoids complications of invoking a desktop browser from a Linux container. Do not add GraphQL, Redis, vector storage or a separate queue unless a concrete need emerges.

### 4.3 Suggested repository layout

```text
personal-media-hub/
  app/                         # Next.js UI and route handlers
    api/
    (dashboard)/
  src/
    domain/
      catalog/
      library/
      history/
      subscriptions/
      recommendations/
    db/
      schema.ts
      migrations/
    integrations/
      tmdb/
      browser/
        aside/
        playwright/
      providers/
        netflix/
        prime-video/
        disney-plus/
        hbo-max/
      importers/
    sync/
      runner.ts
      matching.ts
      reconciliation.ts
    security/
    config/
  scripts/                     # Sync, backup, restore, launchd setup
  tests/
    fixtures/                  # Sanitized provider data only
  data/                        # Ignored; local DB and import staging
  docs/
  .env.example
```

## 5. Data model

```mermaid
erDiagram
    PROFILE ||--o{ LIBRARY_ENTRY : owns
    PROFILE ||--o{ WATCH_EVENT : records
    MEDIA_TITLE ||--o{ LIBRARY_ENTRY : referenced_by
    MEDIA_TITLE ||--o{ EPISODE : contains
    MEDIA_TITLE ||--o{ WATCH_EVENT : viewed
    EPISODE o|--o{ WATCH_EVENT : identifies
    MEDIA_TITLE ||--o{ AVAILABILITY : offered_as
    PROVIDER ||--o{ AVAILABILITY : offers
    PROVIDER ||--o{ SUBSCRIPTION : bills
    PROVIDER ||--o{ CONNECTION : connected_via
    CONNECTION ||--o{ PROVIDER_PROFILE : exposes
    PROFILE o|--o{ PROVIDER_PROFILE : maps_to
    CONNECTION ||--o{ SYNC_RUN : executes
    PROVIDER_PROFILE o|--o{ WATCH_EVENT : originates
    SYNC_RUN o|--o{ IMPORT_RECORD : captures
    MEDIA_TITLE o|--o{ IMPORT_RECORD : matches
```

| Entity | Important fields and constraints |
| --- | --- |
| `profiles` | `id`, `name`, `preferences_json`; individual or household viewing context |
| `media_titles` | `id`, `type`, `tmdb_id`, `title`, `original_title`, `release_year`, metadata JSON, `fetched_at`; unique `(type, tmdb_id)` when mapped |
| `episodes` | `id`, `title_id`, `tmdb_episode_id`, `season_number`, `episode_number`, `air_date`, `runtime_seconds`; unique title/season/episode |
| `library_entries` | `profile_id`, `title_id`, `watchlist`, `status_override`, `rating`, `notes`, timestamps; unique profile/title |
| `watch_events` | `id`, `profile_id`, `title_id`, nullable `episode_id`, `provider_id`, `provider_profile_id`, `source`, `external_event_key`, `watched_at`, `date_precision`, `progress_seconds`, `completion_state`, `created_at` |
| `playback_snapshots` | Profile, title/episode, provider, observed time, nullable progress and duration; latest observation per source |
| `providers` | `id`, display name, nullable TMDB provider ID, account/home URL |
| `subscriptions` | Provider, plan, currency, amount in minor units, billing interval, start/end, next renewal, status, optional bundle ID |
| `subscription_entitlements` | Subscription ID, provider ID; supports bundles without double-counting billing costs |
| `availability` | Title, provider, region, offer type, source link, observed time, expiry; no guarantee of episode or tier entitlement |
| `connections` | Provider, adapter, enabled, non-secret browser reference, last success, state |
| `provider_profiles` | Connection, external profile identifier or stable local alias, nullable local profile ID |
| `sync_runs` | Connection, start/end, status, cursor/checkpoint, counts, sanitized error |
| `import_records` | Run/import ID, source key, sanitized source fields, match status, matched title/episode, payload hash |
| `external_ids` | Source namespace, external identifier, local media/episode reference; unique source and external identifier within entity type |
| `settings` | Region, language, cache policy, schedule and feature flags; secrets excluded |

### 5.1 State semantics

Library state is derived from watch events and released episode metadata, with explicit user overrides. Watchlist membership is independent of completion state. An ongoing show with every released episode watched is `caught_up`, not automatically `completed`. Specials (season zero) are excluded from required completion by default.

History records and playback observations are distinct. A provider listing a title in its history is evidence of viewing, not necessarily completion. Store unknown progress as `null`, not zero or 100%. Imported date-only events retain date precision; never invent viewing timestamps or minutes watched.

A household profile represents intentionally shared viewings. Do not infer who watched based solely on a shared provider profile. Support manual mapping or leave the record unresolved.

## 6. Catalog and streaming availability

Use TMDB's movie/TV search, discovery, details, season details and watch-provider endpoints. Maintain region and preferred language as settings (initial defaults: US and en-US, with support for Korean and original-language titles).

Example discovery request (values supplied from the local provider registry):

```http
GET /3/discover/tv?watch_region=US&with_watch_providers=8%7C337&with_watch_monetization_types=flatrate&sort_by=popularity.desc
```

Use provider IDs obtained from the provider API, not hard-coded mappings in production. `flatrate` is a catalog classification, not proof that a particular household plan includes the title. Keep rent/buy offers separate. Check individual title availability before showing a confident availability claim and show when the information was last refreshed.

### 6.1 Caching

- Cache only needed data in accordance with current TMDB terms; do not mirror the entire catalog.
- Suggested refresh intervals, subject to applicable terms: availability 24 hours, ongoing series metadata 24 hours, other details 7 days.
- Use bounded pagination, request timeouts, rate-limit backoff and stale-data indicators.
- Retain the user's own library independently of metadata cache expiry.
- Include TMDB and JustWatch attribution where required; use their documented availability links, not fabricated provider URLs.

## 7. Streaming account integration

### 7.1 Aside-first approach

Aside documents a local CLI, MCP server and a deterministic browser REPL. Its public HTTP API is for installer downloads, not remote task execution. Use the installed CLI from a local worker; MCP and agent prompts are optional development aids rather than required runtime components.

The user signs into each streaming service normally in a dedicated browser environment where supported. Collectors read only the data exposed to that user, where provider terms permit. They do not bypass sign-in, MFA, CAPTCHA, access controls or DRM. Do not automate a provider that prohibits the intended access; use official export or manual entry instead.

A documented basic REPL example is:

```bash
aside repl "const p = await openTab('https://example.com')"
```

The actual streaming scripts, CLI output format, profile isolation, non-interactive operation and ability to reuse logged-in sessions must be validated against the installed version. Aside integration code below is an application-level design, not a vendor SDK.

### 7.2 Runtime and provider boundaries

```typescript
type Capability = 'history' | 'watchlist' | 'progress' | 'billing';
type CollectionStatus = 'complete' | 'partial' | 'auth_required' |
  'unsupported' | 'failed';

type CollectionResult<T> = {
  status: CollectionStatus;
  records: T[];
  nextCursor?: string;
  observedAt: string;
  warnings: string[];
};

interface BrowserRuntime {
  // scriptId resolves only to a locally installed, reviewed script.
  run(scriptId: string, input: unknown): Promise<unknown>;
}

interface ProviderCollector {
  providerId: string;
  capabilities: ReadonlySet<Capability>;
  collect(input: {
    capability: Capability;
    providerProfileId: string;
    cursor?: string;
    since?: string;
  }): Promise<CollectionResult<unknown>>;
}
```

Implement a validated provider-specific payload schema behind each collector. Keep browser navigation primitives separated from provider parsers, so the latter can be reused with Playwright or test fixtures. No remote API accepts arbitrary script text. The host invokes the CLI with an argument array (not interpolated shell commands), a timeout, fixed script paths, and bounded output. Parse and validate output before any database writes.

### 7.3 Provider feasibility matrix

| Provider / method | History | Watchlist / progress | Billing | Initial action |
| --- | --- | --- | --- | --- |
| Netflix official CSV | Documented export | Not covered by basic CSV | No | Implement first |
| Netflix via Aside | Candidate | Candidate | Candidate | Validate after CSV |
| Prime Video via Aside | Unverified | Unverified | Unverified | Test if subscribed |
| Disney+ via Aside | Unverified | Unverified | Unverified | Test if subscribed |
| HBO Max via Aside | Unverified | Unverified | Unverified | Test if subscribed |
| Apple TV / Hulu / other | Unverified | Unverified | Unverified | Prioritize actual subscriptions |
| Manual tracking | Yes | Yes (local only) | Yes | Always available |

Browser automation does not directly observe native Apple TV or iPhone playback. Cross-device viewing synchronization works only if the streaming service exposes those viewings in its account data. Historical activity, continue-watching lists and provider watchlists may have different completeness and semantics.

### 7.4 Why deterministic collection before AI agents?

Use scripts for repeatable reads and local parsers for normalization. If a website changes, stop the collector, record a diagnostic and repair it manually or with an opt-in AI-assisted workflow. Do not silently replace a failed parser with agent-generated results or run newly generated code unattended. Any AI output is untrusted, staged for review, and must meet the same schema and provenance rules.

### 7.5 Alternatives

- Playwright: open-source automation runtime using a separate persistent browser profile. Prefer if Aside's costs, privacy model or runtime reliability are unacceptable.
- Browser extension: useful for live web playback scrobbling, but does not automatically capture native TV viewing.
- Official exports: dependable fallback wherever available; no ongoing browser automation necessary.

Aside is an acceleration tool rather than a reason to change the local application architecture.

## 8. Synchronization and reconciliation

```mermaid
sequenceDiagram
    participant J as Worker
    participant C as Collector
    participant B as Browser
    participant D as SQLite
    J->>D: Acquire per-connection lease / read checkpoint
    J->>C: Collect capability and profile
    C->>B: Read authorized account data
    B-->>C: Source observations
    C-->>J: Records + status + cursor
    J->>J: Validate, normalize, resolve identities
    J->>D: Stage observations and unresolved matches
    J->>D: Transactionally merge accepted records
    J->>D: Commit checkpoint and sync status
    J->>D: Release lease
```

1. Select a connection and provider profile. Acquire a lease so repeated sync triggers cannot overlap.
2. Fetch incremental history when possible; otherwise retrieve a bounded recent snapshot or official export.
3. Validate types, dates, provider identity and completeness. Reject malformed or oversized payloads.
4. Map provider identifiers to canonical titles; otherwise match normalized localized title, type, release year, episode numbering and episode name against TMDB.
5. Auto-accept only high-confidence unambiguous matches; send the rest to a manual review queue. Cache approved mappings.
6. Deduplicate using stable provider event IDs where available. For date-only or ID-less records, use a stable source key and conservative multiset reconciliation; retain uncertainty rather than claiming exact repeat counts.
7. Commit staged observations, accepted changes and checkpoint transactionally. A partial response may add verified observations, but must never imply that missing entries were deleted.
8. Record counts, health and errors. Retry transient failures with bounded exponential backoff; stop on authentication or policy errors and request manual intervention.

### 8.1 Conflict rules

| Data | Merge policy |
| --- | --- |
| Watch history | Append-only observations; user corrections can supersede mistaken entries; preserve source provenance |
| Local watchlist | Canonical user-controlled list; provider watchlists are imported as separate source memberships |
| Provider removals | Apply only to that provider's membership after a known-complete snapshot; never remove a local entry |
| Playback progress | Latest reliable observation per source; explicit user overrides take precedence |
| Subscription details | Manual source of truth in MVP; later billing observations are suggestions until approved |
| Ambiguous identity | Stage for review; do not alter completion state |

### 8.2 Schedule and reliability

Start with a manual `Sync now` action. Add daily history/progress collection, weekly billing collection if validated, and on-demand watchlist imports. Configure launchd as a user-level LaunchAgent if the worker requires an interactive macOS browser session. It cannot guarantee execution while the laptop is asleep, logged out, or the browser is unavailable. On next startup, run overdue eligible jobs using persisted checkpoints. Run browser collection serially initially; set timeouts and a bounded retry budget.

## 9. Recommendation engine

No AI API is needed. Generate candidates from TMDB discovery, similar titles and the cached catalog. Build a preference profile using positive ratings, viewing history, explicit preferred languages, genres and keywords. Do not treat every historical viewing as positive feedback.

### 9.1 Candidate filtering

- For the subscription-only feed, require a recent matching regional subscription-type offer from an active entitlement; label stale or unknown availability separately.
- Exclude dropped, dismissed and already completed titles unless rewatching is selected.
- Apply optional user filters: language, genre, runtime, release year, completed series, episode count.
- Keep continue-watching separate from new-title recommendations.

### 9.2 Initial scoring (illustrative weights)

```text
score = 0.35 * content_affinity
      + 0.25 * explicit_preference_affinity
      + 0.20 * quality_prior
      + 0.10 * freshness
      + 0.10 * diversity_bonus
```

Normalize features to 0–1. Use a rating prior adjusted for vote count, damp popularity bias, and diversify the final feed. Cold-start profiles use selected preferences and well-rated candidates. For joint recommendations, average individual affinity scores with a penalty for strongly disliked titles. Show rule-based reasons such as shared genre, preferred language or similarity to a liked show; do not display an uncalibrated score as a probability of enjoyment.

Optional later work: local embeddings using Transformers.js and sqlite-vec, or an Ollama/MLX model to translate natural-language requests into validated filters. Neither is needed for the MVP.

## 10. Subscription intelligence

Store actual plans with start/end dates, billing interval and currency. Normalize annual plans into monthly equivalents for reporting, but distinguish those estimates from actual payments. Avoid double-counting bundles. Renewals and cancellation status are user-entered unless a confirmed integration supplies them.

| Metric | Definition |
| --- | --- |
| Monthly equivalent cost | Sum of active plan costs normalized to one month |
| Upcoming renewals | User-recorded next billing dates, sorted by date |
| Watchlist coverage | Distinct desired titles available through selected entitlements / eligible watchlist titles |
| Cost per observed hour | Allocated plan cost / measured viewing hours, only if duration coverage is adequate |
| Utilization proxy | Distinct observed titles or viewing events when duration is missing |

For rotation, enumerate combinations of candidate subscriptions (small household service count). Minimize monthly equivalent cost subject to a coverage target, must-keep plans, minimum commitment periods and bundle constraints. Compare against current coverage; disclose missing/stale availability, annual-plan sunk costs, and reactivation uncertainty. Suggestions are informational, not automated account changes.

## 11. Local API surface

REST endpoints are sufficient. All mutations require a validated authenticated household session (or a separate local worker identity). Use pagination for lists and explicit error codes. The worker can call domain services directly when running on the same host.

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/api/search?q=...` | Local and remote catalog lookup |
| GET | `/api/discover` | Subscription-aware discovery |
| GET | `/api/titles/:id` | Details, episodes and availability |
| GET / PUT | `/api/profiles/:id/library` | List and upsert local library entry |
| GET / POST | `/api/profiles/:id/history` | History and manual viewing event |
| PATCH | `/api/history/:id` | Record a user correction |
| GET | `/api/profiles/:id/recommendations` | Ranked recommendations |
| GET / POST | `/api/subscriptions` | List/create plans |
| PATCH | `/api/subscriptions/:id` | Update plan or effective cancellation date |
| POST | `/api/imports` | Validated CSV/JSON import; return job ID |
| GET | `/api/imports/:id` | Import results and unresolved items |
| POST | `/api/imports/:id/resolve` | Confirm identity mapping |
| GET | `/api/connections` | Integration capabilities and health |
| POST | `/api/connections/:id/sync` | Queue an allowlisted sync operation |
| GET | `/api/sync-runs/:id` | Job status and sanitized diagnostics |
| GET | `/api/export` | Versioned export of personal data |

## 12. Security, privacy and deployment

- Default bind address: `127.0.0.1`. For household access, use a private network/VPN and HTTPS with a trusted certificate. Do not port-forward the app directly to the public internet.
- Use authenticated household sessions, secure HttpOnly cookies, CSRF protection, authorization checks on profile resources and rate limits on login and sync actions. A trusted LAN alone is not authentication.
- On macOS use FileVault and restricted permissions for DB, backups and automation directories. Store the TMDB read token and app secrets outside the repository (Keychain or restricted environment file).
- Use a dedicated streaming browser profile/account context where supported; review Aside's own sync and AI model settings. Never log browser credential files, cookies, full account HTML, payment card details or MFA codes.
- Only allowlisted providers, URLs and scripts may be invoked by worker operations. Treat imported page text as untrusted data; no embedded instructions or agent-directed actions.
- Never store arbitrary raw HTML by default. Retain only fields required for matching and history; delete temporary exports after a successful import when desired.
- Make provider disconnect and data deletion explicit. Removing a connection need not remove local history unless requested.
- Back up SQLite with the online backup API or equivalent consistent snapshot mechanism (not a live copy of the main DB file alone under WAL). Keep daily local snapshots, periodic encrypted copies on a second device, and a portable JSON export. Test restoration.

### 12.1 Deployment phases

**Initial:** existing MacBook runs the application and sync worker natively. A single process manager or launchd handles startup; use the web UI from the Mac. No hardware purchase required.

**Household access:** enable private HTTPS and authentication before exposing the service to other devices. Install as a PWA on iPhone/iPad. PWA installation requires a suitable manifest and trusted secure context; optional offline app-shell caching does not imply offline writes or complete database replication. When the host sleeps, other devices cannot reach it.

**Optional always-on host:** move the core app to a Mac mini or small Linux server. Keep Aside-based collection on a compatible desktop host if needed, with validated authenticated imports over a private link; otherwise use a supported replacement runtime. Tailscale is optional and adds a vendor dependency; a self-managed VPN is another option.

Example configuration (illustrative):

```dotenv
APP_HOST=127.0.0.1
APP_PORT=3000
DATABASE_PATH=./data/media.sqlite
TMDB_READ_TOKEN=
DEFAULT_REGION=US
DEFAULT_LANGUAGE=en-US
BROWSER_RUNTIME=disabled
ASIDE_CLI_PATH=
SYNC_ENABLED=false
```

## 13. Testing and acceptance criteria

| Area | Acceptance criterion |
| --- | --- |
| Search | Known movie and TV titles resolve correctly, including original/translated names |
| Availability | Active subscriptions filter discovery; stale data clearly marked; rental offers not shown as included |
| History import | Re-importing identical CSV/JSON yields zero additional duplicate observations |
| Episode tracking | Manual episode completion updates series progress; unreleased episodes do not prevent caught-up state |
| Profiles | Unmapped provider data cannot silently appear in the wrong person's library |
| Matching | Ambiguous titles and season/episode mappings require review |
| Sync | Simulated malformed, incomplete, expired-auth and unavailable-browser responses preserve local data |
| Subscription | Annual/monthly normalization and bundle accounting pass deterministic fixtures |
| Recommendations | Known completed titles excluded; subscription changes update eligible feed |
| Security | Unauthorized LAN requests cannot read personal data or trigger collection |
| Backup | Restore on a fresh local environment reproduces personal library, history and plans |
| Offline | Existing library and cached metadata remain available with TMDB and browser adapters disabled, host reachable |

Keep provider parser unit tests based on sanitized fixtures. Live authenticated smoke tests are opt-in and never run in public CI. Include a cross-device test: watch one known episode on Apple TV, compare the provider's exposed activity and collected record, and verify its actual precision and completion semantics.

## 14. Implementation roadmap

| Phase | Deliverables | Rough effort |
| --- | --- | ---: |
| 0 — Integration spike | Aside CLI smoke test, official Netflix export, two actual provider feasibility checks, Apple TV history verification | 4–8 h |
| 1 — Core | Next.js, SQLite migrations, profiles, TMDB search/details, watchlist and manual episode tracking | 12–18 h |
| 2 — Intelligence | Subscription registry, provider-aware discovery, initial local ranking, JSON/CSV portability | 8–12 h |
| 3 — Automation | First validated provider collector, staging, identity mapping, idempotency, sync health, local scheduling | 8–16 h |
| 4 — Household deployment | Auth, private HTTPS, PWA, backups, restore test and UI polish | 6–12 h |

Core application through Phase 2: approximately 24–38 hours including the initial spike. All listed phases: approximately 38–66 hours, assuming a reusable browser runtime and one supported automated provider. Additional provider adapters, selector repairs, advanced recommendation work and write-back are outside this estimate. These are planning estimates, not tested delivery commitments.

### 14.1 Integration spike: go/no-go checklist

- [ ] Install Aside and confirm macOS compatibility, CLI access and deterministic output extraction.
- [ ] Review provider automation terms and Aside privacy/synchronization settings; choose permitted data sources.
- [ ] Sign into one or two actual subscribed services using a dedicated environment.
- [ ] Collect an official Netflix CSV if subscribed; compare a permitted browser-derived result with the export.
- [ ] Verify activity from Apple TV appears in account history and record which fields are actually available.
- [ ] Confirm profile selection, pagination, repeat imports and legitimate rewatch handling.
- [ ] Restart Aside, test expired session handling and validate launchd/manual operation.
- [ ] Document supported capabilities, unsupported fields and any required user interaction for each provider.

**Go:** proceed with Aside if it produces reliable validated records without prohibited automation, mandatory paid infrastructure, or unacceptable privacy trade-offs. **No-go:** keep manual/official export ingestion and evaluate Playwright where permitted. Do not delay core development indefinitely for unsupported providers.

## 15. Risks and open decisions

| Risk / decision | Mitigation / next step |
| --- | --- |
| Provider pages change or do not expose history | Per-provider adapters, fixtures, explicit health status, official export fallback |
| Provider terms restrict automation | Check each provider; do not bypass restrictions; disable affected adapter |
| Aside is proprietary or requires account/usage fees | Keep optional, review actual plan and privacy settings, retain replaceable runtime |
| Apple TV native activity is missing | Verify account-level history; offer manual tracking; do not infer viewing from network traffic |
| False title/episode matches | Conservative matching, review queue, durable mappings and corrections |
| Availability is stale, tier-specific or region-limited | Refresh timestamps, eligibility disclaimers, unknown state and user correction |
| MacBook sleep interrupts service | Catch-up jobs, manual refresh, later always-on host if necessary |
| Household profile ambiguity | Explicit mappings, independent histories, shared viewing entries |
| Scope creep | Ship core without AI, write-back, bank integration or native mobile apps |
| Provider selection not specified | Select initial adapters based on actual household subscriptions during the spike |

## 16. References

Documentation reviewed on 2026-11-30; capabilities and terms may change. The architecture is proposed, not an implemented or tested system.

- [Aside developer documentation — local CLI, MCP and REPL, platform requirements](https://aside.com/developers)
- [Aside Help Center](https://docs.aside.com/)
- [Aside privacy policy](https://aside.com/privacy)
- [TMDB developer FAQ — non-commercial use and attribution](https://developer.themoviedb.org/docs/faq)
- [TMDB finding data](https://developer.themoviedb.org/docs/finding-data)
- [TMDB TV discovery](https://developer.themoviedb.org/reference/discover-tv)
- [TMDB movie discovery](https://developer.themoviedb.org/reference/discover-movie)
- [TMDB watch provider reference](https://developer.themoviedb.org/reference/tv-series-watch-providers)
- [Netflix Help — viewing history and CSV export](https://help.netflix.com/en/node/101917)
- [Playwright persistent browser contexts](https://playwright.dev/docs/api/class-browsertype#browser-type-launch-persistent-context)
- [SQLite online backup API](https://sqlite.org/backup.html)
- [Universal Trakt Scrobbler — optional open-source integration reference](https://github.com/trakt-tools/universal-trakt-scrobbler)

## 17. Decision summary

Build a small personal media hub with a portable local data store and one public catalog integration. Validate Aside as an optional read-only collector first, but never let it become a prerequisite for using the app. Start with a useful manual library and subscription-aware discovery, then automate only the provider capabilities that prove reliable and permissible. Aim for zero required paid third-party infrastructure, without assuming any optional vendor will remain free indefinitely.
