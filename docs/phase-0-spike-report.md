# Phase 0 Integration Spike Report: Aside CLI & Streaming Providers (Go / No-Go)

| Field | Value |
| --- | --- |
| Issue | `#1` — `[Phase 0] Provider & Aside CLI integration spike (go/no-go)` |
| Date | 2026-12-03 |
| Aside CLI version | `1.26.1126.1735` (`$HOME/.local/bin/aside`) |
| Browser runtime tested | Local Aside Browser daemon, signed-in browser profile (`--profile <profile-id>`) |
| Inspection mode | Strictly read-only (zero mutations, zero CAPTCHA/anti-bot bypass, all temporary tabs closed) |

---

## 1. Executive Go / No-Go Matrix (Evidence-Based & Conditional)

All browser collectors remain **disabled by default** (`BROWSER_RUNTIME=disabled`, `SYNC_ENABLED=false`) until their Phase 0 gates in Section 1.1 are completed or explicitly waived by the owner. No capability is marked unconditional `GO` prior to completing those gates and Issue #13 schema-validated collector verification.

| Provider | Viewing History (`history`) | Continue Watching (`progress`) | Watchlist (`watchlist`) | Profile Handling | Rollout Readiness |
| --- | :---: | :---: | :---: | --- | --- |
| **Prime Video** | **Conditional GO** — DOM verified, pending owner gates (date-only, stable GTI IDs) | **Conditional GO (partial)** — storefront carousel only renders when active items exist; pending owner gates | **Conditional GO** — DOM verified, pending owner gates (`EmptyStateSentinelSeen` unverified; circuit-breaker-guarded) | Single profile (`pv-nav-account-and-profiles-dropdown-trigger`) | Wave 1 candidate (disabled by default until gates clear) |
| **Netflix** | **Conditional GO** — DOM verified on `/settings/viewed` (date-only, paginated + CSV button), pending owner gates | **Conditional GO** — title-level `progress-card` verified (no `%` in collapsed DOM), pending owner gates | **Conditional GO** — DOM verified (`standard-card` on `/browse/my-list`), pending owner gates (`EmptyStateSentinelSeen` unverified) | Multi-profile gate (`profile-selector+tile-*`), locale-aware UI | Wave 1 candidate (pair with Phase 2 CSV importer; disabled by default until gates clear) |
| **HBO Max** | **NO-GO** — not exposed in web UI | **Conditional GO** — DOM verified (`/my-stuff?tab=continue-watching`, episode S/E metadata), pending owner gates | **Conditional GO** — DOM + **`EmptyStateSentinelSeen` live-verified** (`empty_my_list_tab_title`), pending owner gates | Multi-profile (`profile_button` icon; check dropdown or `/profile-select`) | Wave 2 candidate (disabled by default until gates clear) |
| **Disney+** | **NO-GO** — not exposed in web UI | **Conditional GO** — DOM verified (`<progress>` + remaining minutes + episode metadata), pending owner gates | **Conditional GO** — DOM verified (`/<locale>/browse/watchlist`, paginated grid), pending owner gates (`EmptyStateSentinelSeen` unverified) | Single profile (`dropdown-active-profile`) | Wave 2 candidate (disabled by default until gates clear) |
| **Apple TV** (`tv.apple.com`) | **NO-GO** — not exposed on web | **Conditional GO** — DOM verified (inline home shelf with episode S/E + remaining minutes), pending owner gates | **Conditional GO** — DOM verified (unified inside Continue Watching shelf as `In Watchlist`), pending owner gates (`EmptyStateSentinelSeen` unverified) | Single profile (`menu-avatar`; multi-profile supported via popover) | Wave 3 candidate (disabled by default until gates clear) |

### 1.1 Phase 0 Gate Status Table (Design §14.1)

| Design §14.1 Gate | Status | Evidence / Blocker |
| --- | :---: | --- |
| Aside CLI `exec.CommandContext` non-interactive invocation (scrubbed env, exit codes, timeout) | **Verified** | Verified with Go `exec.CommandContext` + `aside repl --file - --profile <id> --json`; formal §7.1 transport amendment documented in Section 2.2 |
| Live read-only DOM & `AuthenticatedMarkerSeen` inspection (all 5 providers) | **Verified** | All 5 providers inspected read-only; selectors and synthetic-data fixtures committed under `testdata/collectors/` |
| `EmptyStateSentinelSeen` verification (per provider) | **Partial (1/5 verified)** | **HBO Max**: live-verified (`empty_my_list_tab_title` / `empty_my_list_tab_text`). **Netflix, Prime Video, Disney+, Apple TV**: pending (live accounts had non-empty lists during read-only spike); collectors **must** emit `EmptyStateSentinelSeen: false` when `len(records) == 0` so the H3 circuit breaker blocks all removals |
| Aside account, sync, and AI model privacy settings audit | **Pending (Owner)** | CLI `aside settings get` checked (`saveSessions: false`); desktop app Settings (account sync, telemetry, AI model privacy) require owner sign-off before enabling Phase 3 sync |
| Per-provider Terms of Service review | **Pending (Owner)** | Owner must review ToS posture per provider before toggling any `connections.enabled = true` |
| Dedicated browser profile isolation | **Pending (Owner)** | Spike used an existing shared browser profile; owner should provision or approve a dedicated streaming-only Aside profile before enabling scheduled sync |
| Expired-session detection test (`auth_required`) | **Pending (Phase 3 / Owner)** | Signed-out URL/DOM markers documented from inspection; live expired-session end-to-end test deferred to Issue #13 collector test harness without mutating active sessions |
| Deterministic schema-validated collector verification | **Deferred to Issue #13** | Static collector scripts and Go parser/schema validation are implemented and tested against `testdata/collectors/` fixtures in Issue #13 |
| Apple TV hardware-to-web playback propagation (latency, precision, profile attribution) | **Pending (Owner / Scope Deferral)** | Requires playing a real episode on Apple TV/iOS hardware and observing `tv.apple.com` (mutates account state; not executed in read-only spike) |
| Real Netflix basic 2-col & GDPR CSV export provenance | **Pending (Owner / Scope Deferral)** | Download button selector (`viewing-activity-page+download-all-btn`) verified; real export/GDPR archive request requires owner action (existing synthetic fixtures live in `testdata/importers/`) |
| macOS sleep/wake lease recovery & `launchd` LaunchAgent drill | **Pending (Phase 3 / Owner)** | Requires Phase 3 `SyncSink` fenced leases (Issue #11) and live macOS `launchd` session |

---

## 2. Hardened `aside repl` Contract & Formal Design §7.1 / Issue #11 Amendment

### 2.1 Binary, Flags, and Minimal Scrubbed Environment

Verified via Go `exec.CommandContext` against `$HOME/.local/bin/aside` (`ASIDE_CLI_PATH`):

```text
<ASIDE_CLI_PATH> repl --file - --profile <browser_profile_ref> --json
```

**Minimal scrubbed `cmd.Env` allowlist** (verified working; even `env -i` succeeds locally via OS `getpwuid` home lookup, but the explicit allowlist below is required for deterministic non-interactive execution):

```go
cmd.Env = []string{
    "HOME=" + homeDir,
    "PATH=/usr/bin:/bin",
    "TMPDIR=" + os.TempDir(),
    "CI=1",
    "NO_UPDATE_NOTIFIER=1",
    "NO_COLOR=1",
}
```

`BrowserRuntime` must never inherit `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, `SYNC_INGEST_TOKEN`, `TMDB_READ_TOKEN`, or any other host secrets.

### 2.2 Formal Transport Amendment to Design §7.1 / Issue #11 (Base64 Preamble on `stdin`)

> **Amendment Notice**: Design §7.1 originally envisioned passing structured JSON parameters directly on `stdin` to a standalone collector script file. Live testing of Aside CLI `1.26.1126.1735` proved that `aside repl` does **not** expose `stdin`, `process.env`, or host filesystem paths to the REPL sandbox:
> 1. `process` is **`undefined`** inside `aside repl` (`typeof process === 'undefined'`).
> 2. `fs` is **strictly jailed** to the ephemeral per-session directory (`~/.aside/u/<n>/sessions/<date>_<rand>`); reading `/tmp/...` or `cmd.Dir` throws `Error: Path escapes Project and session roots`.
> 3. `aside repl --file -` treats `stdin` as the JavaScript source to evaluate, not as a data stream readable by a separate `--file <script.js>` process.

**Amended `BrowserRuntime` transport contract for Issue #11**:
1. `BrowserRuntime` maps `(providerID, capability)` through a static Go allowlist to a reviewed script file under `./collectors/<provider>/<capability>.js`.
2. Before spawning `aside`, `BrowserRuntime` verifies **both** the configured `ASIDE_CLI_PATH` binary and the resolved collector script file:
   - Regular file (`mode.IsRegular()`), not a symlink escape outside `./collectors/`.
   - Owned by the running UID or `root` (uid `0`).
   - Neither group-writable nor world-writable (`mode.Perm() & 0o022 == 0`).
3. `BrowserRuntime` marshals `CollectInput` (including a mandatory `timeoutMs` field) via `json.Marshal`, encodes the JSON bytes with strict RFC 4648 `base64.StdEncoding.EncodeToString`, and validates that the encoded string contains only `[A-Za-z0-9+/=]`. Because the Base64 alphabet cannot contain quotes, backslashes, newlines, or JS syntax tokens, JS string breakout or injection is structurally impossible (verified against adversarial cursor `cur'"\;alert(1)`).
4. `BrowserRuntime` streams the static two-line preamble concatenated with the verbatim bytes of the verified static collector script to `aside repl --file - --profile <id> --json` over `cmd.Stdin`:

```js
const COLLECT_INPUT = JSON.parse(Buffer.from("<STRICT_BASE64_JSON>", "base64").toString("utf8"));
// --- verbatim bytes of verified static collector script follow ---
```

### 2.3 Hardened Output Framing, Validation, and Cleanup Contract (Issue #11)

**Verified `--json` stdout envelope**:
```json
{
  "run": {
    "content": [
      {
        "type": "text",
        "text": "✔︎ Opened a new tab and set it active: ...\nMEDIAHUB_RESULT:{...}\n[system] last tab closed..."
      }
    ],
    "error": null,
    "elapsedMs": 7356
  }
}
```

Because `run.content[].text` interleaves Aside CLI system messages (`✔︎ Opened a new tab...`, `[system] last tab closed...`) with script `console.log()` output, `BrowserRuntime` in Issue #11 **must** enforce all of the following fail-closed checks before passing any `CollectionResult` to `SyncSink`:

1. **Bounded capture with truncation rejection**: Read `stdout` and `stderr` via `io.LimitReader(r, maxBytes+1)` (`maxBytes = 10 MiB`). If `len(stdout) > 10 MiB`, **reject the run as failed** (`truncated_stdout`) rather than attempting partial JSON parsing.
2. **Strict exit-code and envelope verification**:
   - Require process exit code `0` (exit `1` = uncaught JS error with `run.error` populated; exit `2` = invalid CLI usage).
   - Unmarshal the Aside `--json` envelope strictly and require `run.error == nil`.
3. **Single-frame `MEDIAHUB_RESULT:` invariant**:
   - Every collector script emits exactly one line prefixed with `MEDIAHUB_RESULT:` containing compact single-line JSON (`console.log("MEDIAHUB_RESULT:" + JSON.stringify(result));`).
   - `BrowserRuntime` scans all lines across `run.content[]` (`type == "text"`) for the `MEDIAHUB_RESULT:` prefix:
     - **0 frames found** -> reject (`missing_result_frame`).
     - **> 1 frames found** -> reject (`ambiguous_multiple_result_frames`).
     - **Exactly 1 frame found** -> unmarshal into `CollectionResult` and validate required schema fields (`status`, `observed_at`, `assertion.observed_url`, non-nil `records` slice) before handing off to `SyncSink` and the H3 circuit breakers.
4. **Script-side deadline (`input.timeoutMs`) and mandatory tab cleanup**:
   - `exec.CommandContext` sends `SIGKILL` immediately upon Go context expiration (verified: 1.5s deadline -> `context.DeadlineExceeded` / `signal: killed` in 1.51s). However, killing the CLI client does **not** guarantee the Aside daemon closes an already-open browser tab.
   - Therefore, Go must set a context deadline below Aside's 120s REPL ceiling (e.g., `90s`), pass a shorter script-side deadline in `COLLECT_INPUT.timeoutMs` (e.g., `60000`), and every collector script must enforce `COLLECT_INPUT.timeoutMs` on navigation/waits and always close any tab it opened inside a `try { ... } finally { if (tab) await closeTab(tab); }` block.

### 2.4 Aside CLI Settings & Privacy Posture

`aside settings get` reported `saveSessions: false` (default: CLI REPL runs stay off the browser chat list, though ephemeral session directories are created under `~/.aside/u/0/sessions/`). Before enabling Phase 3 collection, the owner should:
1. Run `aside settings save-sessions disable` and `aside settings analytics disable`.
2. Audit Aside desktop Settings (account sync, telemetry, AI model privacy) and confirm `computer-use` remains disabled if not needed.
3. Configure a dedicated streaming-only Aside browser profile (`--profile <id>`) isolated from general work/personal browsing cookies.

---

## 3. Fixture Provenance & Per-Provider Findings

Browser history sync collects incremental recent history, up to 500 rows per capability and profile per run. A run at the limit reports `partial` with `recent_history_cap_reached`. Use the official Netflix Viewing Activity CSV or GDPR archive in **Settings → Imports** for full historical backfill.

### 3.1 Synthetic Fixture Provenance (`testdata/collectors/`)

All 10 HTML fixtures under `testdata/collectors/<provider>/` preserve the **exact DOM hierarchy, tag names, `data-uia` / `data-testid` / `data-automation-id` attributes, URL path patterns, and locale date/progress string formats** observed during live read-only inspection, while **every title, episode name, watch date, entity ID/ASIN/UMC ID, progress percentage/remaining-minutes value, and profile name has been replaced with clearly synthetic placeholder data** (e.g., `Profile A`, `Sample Sci-Fi Series`, `Synthetic Drama Title`, `25. 1. 15.`, `January 15, 2025`, `42%`, `28 min left`, `B00SAMPLE01`, `umc.cmc.sampleep000000000001`). Zero real account viewing history, watchlists, cookies, tokens, or personal profile names are committed.

### 3.2 Netflix (`netflix`)
- **Fixtures**: [profile_gate.html](../testdata/collectors/netflix/profile_gate.html), [my_netflix.html](../testdata/collectors/netflix/my_netflix.html), [viewing_activity.html](../testdata/collectors/netflix/viewing_activity.html)
- **URLs**:
  - Home / profile gate: `https://www.netflix.com/browse`
  - Continue Watching + My List ("My Netflix"): `https://www.netflix.com/browse/my-list`
  - Viewing Activity: `https://www.netflix.com/settings/viewed` (legacy `/viewingactivity` redirects here)
- **Profile handling**: Multi-profile accounts land on the profile gate (`button[data-uia="profile-gate-screen+manage"]`, tiles `button[data-uia^="profile-selector+tile-"]`). Collectors match the configured profile display name and select its tile before reading `/browse/my-list` or `/settings/viewed`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-uia="navigation+profile-menu+trigger"]` or `[data-uia="my-netflix"]` (on `/browse/my-list`), or `h1` + `[data-uia="viewing-activity-page+list-item+action-list"]` (on `/settings/viewed`).
  - Signed-out patterns: redirect to `/login` or marketing landing page lacking `[data-uia="navigation+profile-menu+trigger"]`.
  - `EmptyStateSentinelSeen`: **Unverified** (live My List was non-empty). Must emit `false` when `len(records) == 0` until verified on an empty profile.
- **Capabilities observed**:
  - **Viewing History (`Conditional GO`)**: `[data-uia="viewing-activity-page+list-item+action-list"]` exposes locale-formatted **date-only** strings (e.g., `25. 1. 15.` in Korean locale = `YY. M. D.`), episode title (`Series: Season N: "Episode"`), and canonical `https://www.netflix.com/title/<id>` URLs. Paginated via `button[data-uia="viewing-activity-page+show-more-btn"]`; CSV export button is `button[data-uia="viewing-activity-page+download-all-btn"]`.
  - **Continue Watching (`Conditional GO`)**: `[data-uia="carousel-row-section-0"]` on `/browse/my-list` contains `a[data-uia="progress-card"]` with `aria-label` (title) and `href="/browse?jbv=<id>"`. Collapsed cards do not expose numeric `%` progress—title-level only.
  - **Watchlist / My List (`Conditional GO`)**: `[data-uia="carousel-row-section-1"]` on `/browse/my-list` contains `a[data-uia="standard-card"]` with `aria-label` and `href="/browse?jbv=<id>"`.
- **Fragility risks**: Carousel section indices (`carousel-row-section-0` vs `1`) can shift when Continue Watching is empty—match by `a[data-uia="progress-card"]` vs `a[data-uia="standard-card"]` plus locale-aware heading text (English/Korean). Korean `YY. M. D.` dates require locale-aware normalization to `YYYY-MM-DD`.

### 3.3 Prime Video (`prime-video`)
- **Fixtures**: [watchlist.html](../testdata/collectors/prime-video/watchlist.html), [watch_history.html](../testdata/collectors/prime-video/watch_history.html)
- **URLs**:
  - Storefront: `https://www.amazon.com/gp/video/storefront`
  - Watchlist: `https://www.amazon.com/gp/video/mystuff/watchlist`
  - Watch History: `https://www.amazon.com/gp/video/settings/watch-history`
- **Profile handling**: Single profile verified via `[data-testid="pv-nav-account-and-profiles-dropdown-trigger"]`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="pv-nav-account-and-profiles-dropdown-trigger"]`.
  - Signed-out / bot-gate patterns: URL containing `/ap/signin`, `input[name="email"]`, or CAPTCHA form (`form[action*="validateCaptcha"], #captchacharacters`) — collector must immediately return `status = "auth_required"` or `"failed"` and never attempt bypass.
  - `EmptyStateSentinelSeen`: **Unverified** (live Watchlist was non-empty). Must emit `false` when `len(records) == 0` until verified on an empty watchlist.
- **Capabilities observed**:
  - **Viewing History (`Conditional GO`)**: `[data-automation-id="watch-history"]` / `[data-testid="activity-history-items"]` groups items under date headers `[data-automation-id^="wh-date-"]` (full calendar date, e.g., `January 15, 2025`, date-only precision). Each item `li[data-automation-id^="wh-item-"]` exposes a stable Amazon GTI identifier (`amzn1.dv.gti.<uuid>`) and `/gp/video/detail/<ASIN>` link.
  - **Watchlist (`Conditional GO`)**: `[data-testid="card"]` carries `data-card-title`, `data-card-entity-type` (`TV Show` / `Movie`), and `<a href="/gp/video/detail/<ASIN>">`.
  - **Continue Watching (`Conditional GO — partial`)**: Storefront carousels render dynamically; no Continue Watching carousel was visible above the fold when no titles were actively in progress.
- **Fragility risks**: Amazon may prompt for re-authentication or CAPTCHA on settings pages; date header formatting depends on Amazon storefront locale.

### 3.4 Disney+ (`disney-plus`)
- **Fixtures**: [continue_watching.html](../testdata/collectors/disney-plus/continue_watching.html), [watchlist.html](../testdata/collectors/disney-plus/watchlist.html)
- **URLs**:
  - Home: `https://www.disneyplus.com/home` (redirects to locale-prefixed `/<locale>/home`)
  - Watchlist: `/<locale>/browse/watchlist` (reached via `a[href="/browse/watchlist"]`; `/watchlist` returns 404)
- **Profile handling**: Single profile verified via `[data-testid="dropdown-active-profile"]` inside `[data-testid="account-dropdown"]`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="explore-ui-nav-primary"]` + `[data-testid="account-dropdown"]` + `[data-testid="dropdown-active-profile"]`.
  - Signed-out / profile-gate patterns: `/login`, `/identity/login`, `/select-profile`, or `input[type="email"]`.
  - `EmptyStateSentinelSeen`: **Unverified** (live Watchlist was non-empty). Must emit `false` when `len(records) == 0` until verified on an empty watchlist.
- **Capabilities observed**:
  - **Viewing History (`NO-GO`)**: Not exposed in the Disney+ web UI.
  - **Continue Watching (`Conditional GO`)**: Home shelf (`[data-testid="set-section"]` matching `Continue Watching` / `시청 중인 콘텐츠`) exposes `[data-testid="set-item"]` with a native `<progress>` bar AND `[data-testid="cw-set-item-metadata"]` linking to `/<locale>/browse/entity-<uuid>` with episode label and remaining minutes (e.g., `22분 남음`).
  - **Watchlist (`Conditional GO`)**: `[data-testid="set-grid"]` with `a[data-testid="set-item"][href*="/browse/entity-"]` and `[data-testid="grid-pagination-spy"]` for infinite-scroll pagination.
- **Fragility risks**: Paths are locale-prefixed; navigate to `/home` first and follow `a[href="/browse/watchlist"]` rather than hardcoding a locale. Strip localized helper suffixes from `aria-label` strings during title normalization.

### 3.5 HBO Max (`hbo-max`)
- **Fixtures**: [my_stuff_empty.html](../testdata/collectors/hbo-max/my_stuff_empty.html), [continue_watching.html](../testdata/collectors/hbo-max/continue_watching.html)
- **URLs**:
  - Home: `https://www.hbomax.com/` (`play.max.com` redirects here)
  - Watchlist ("My List"): `https://www.hbomax.com/my-stuff`
  - Continue Watching: `https://www.hbomax.com/my-stuff?tab=continue-watching`
- **Profile handling**: Multi-profile account; `[data-testid="profile_button"]` is an avatar button whose closed label does not inline the profile name—collectors must inspect the profile dropdown (or `/profile-select`) to verify/select the target profile.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="navigationMenu"]` + `[data-testid="profile_button"]` + `[data-testid="my-stuff_button"]`.
  - `EmptyStateSentinelSeen` (**LIVE-VERIFIED**): `[data-testid="empty_my_list_tab_title"]` (`"No Saved Titles"`) + `[data-testid="empty_my_list_tab_text"]`.
  - Signed-out patterns: redirect to `/login` or `/sign-in`, or presence of `input[type="password"]`.
- **Capabilities observed**:
  - **Viewing History (`NO-GO`)**: Not exposed in the HBO Max web UI.
  - **Watchlist (`Conditional GO`)**: `/my-stuff` (`[data-testid="my-list_Tab"]`). **Critical trap discovered**: when My List is empty, HBO Max still renders `[data-testid="my-stuff-page-rail-for-you_rail"]` ("Recommended For You") with ~19 `/show/` and `/movie/` tiles below the empty-state message. Collectors **must** check `empty_my_list_tab_title` first and strictly exclude `[data-testid="my-stuff-page-rail-for-you_rail"]`.
  - **Continue Watching (`Conditional GO`)**: `/my-stuff?tab=continue-watching` renders `[data-testid="my-stuff-page-rail-continue-watching_grid"]` with `a[data-testid$="_tile"]`, `href="/video/watch/<uuid>"`, and `aria-label` containing series name, Season, Episode, and episode title (`Watch <Show>. Season 1, Episode 2: <Episode>`).
- **Fragility risks**: Domain branding recently transitioned (`play.max.com` -> `www.hbomax.com`); follow redirects dynamically and match `data-testid` attributes rather than hostnames. Strip Unicode bidi isolate characters (`\u2066`–`\u2069`) observed in HBO Max `aria-label` text.

### 3.6 Apple TV (`apple-tv`)
- **Fixtures**: [continue_watching.html](../testdata/collectors/apple-tv/continue_watching.html)
- **URLs**:
  - Home (with inline Continue Watching / Up Next shelf): `https://tv.apple.com/`
  - Note: Direct navigation to `/us/shelf/continue-watching-on-apple-tv/...` without ephemeral `ctx_*` query parameters returns `[data-testid="page-error-title"]` (`An Error Occurred`). Always read the inline shelf on `https://tv.apple.com/`.
- **Profile handling**: Single profile currently configured (`[data-testid="menu-avatar"]`); Apple TV web now exposes profile switching/creation inside `[data-testid="popover-menu"]`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="auth-content"]` + `[data-testid="menu-avatar"]` + `[data-testid="popover-menu-item-signout"]` (and absence of Sign In button).
  - Signed-out patterns: presence of Sign In button / absence of `[data-testid="popover-menu-item-signout"]`.
  - `EmptyStateSentinelSeen`: **Unverified** (live shelf was non-empty). Must emit `false` when `len(records) == 0` until verified on an empty account.
- **Capabilities observed**:
  - **Viewing History (`NO-GO`)**: Not exposed on `tv.apple.com` (`/settings` redirects to `/`).
  - **Continue Watching + Watchlist (`Conditional GO`, unified shelf)**: `[data-testid="section-container"]` containing `h2[data-testid="header-title"]` (`Continue Watching on Apple TV`) lists both:
    - In-progress episodes: `/us/episode/<slug>/umc.cmc.<ep_id>?showId=umc.cmc.<show_id>` with text `<Show>, <Episode>, S1, E2, 28 min left`.
    - Watchlisted titles: `/us/show/<slug>/umc.cmc.<show_id>` (or `/us/movie/...`) with badge text `In Watchlist`.
- **Fragility risks**: Shelf matching relies on heading text (`Continue Watching on Apple TV`), and Svelte-scoped classes (`svelte-*`) must never be used as selectors—stick to `[data-testid="section-container"]`, `[data-testid="header-title"]`, and URL path patterns (`/episode/`, `/show/`, `/movie/`).

---

## 4. Recommended Phase 3 Collector Rollout Order

Each collector ships **disabled by default** and is enabled per provider only after the owner clears the relevant Section 1.1 gates:

1. **Wave 1 — Prime Video & Netflix**:
   - **Prime Video** first to validate the end-to-end `BrowserRuntime` -> `SyncSink` pipeline across both `history` (with stable `amzn1.dv.gti.*` keys) and `watchlist` using clean `data-testid` / `data-automation-id` selectors.
   - **Netflix** second (paired with the existing Phase 2 Netflix CSV importer) to exercise multi-profile gate handling, locale-aware Korean/English date parsing, and all three capabilities (`history`, `progress`, `watchlist`).
2. **Wave 2 — HBO Max & Disney+**:
   - **HBO Max** exercises the live-verified `EmptyStateSentinelSeen` circuit-breaker path and multi-profile verification.
   - **Disney+** exercises locale-prefixed routing, `<progress>` bar extraction, and infinite-scroll watchlist pagination (`grid-pagination-spy`).
3. **Wave 3 — Apple TV**:
   - **Apple TV** exercises dual-capability parsing (`progress` + `watchlist`) from a single unified `Continue Watching` shelf on `tv.apple.com`.

---

## 5. Pending Owner-Approved Checks & Explicit Scope Deferrals

The following Design §14.1 / Issue #1 items were **not** executed during this strictly read-only spike and remain **pending owner completion or explicit scope deferral** before closing Issue #1 or enabling automated Phase 3 collectors:

1. **Aside privacy & per-provider ToS sign-off**: Owner audit of Aside desktop Settings (account sync, telemetry, AI model privacy), dedicated streaming browser profile setup, and per-provider Terms of Service sign-off.
2. **Apple TV device-to-web playback propagation check**: Play one known episode on Apple TV hardware / iOS TV app and measure propagation latency, precision (`watched_date` vs `watched_at`, remaining-minutes progress), and profile attribution on `https://tv.apple.com/`.
3. **Real Netflix basic 2-col & GDPR CSV export provenance**: Export a live `ViewingActivity.csv` via `button[data-uia="viewing-activity-page+download-all-btn"]` on `/settings/viewed` (and GDPR privacy archive if desired) to verify format parity against the synthetic fixtures in `testdata/importers/`.
4. **Empty-watchlist sentinel capture (Netflix, Prime Video, Disney+, Apple TV)**: Capture empty-state DOM on an empty/secondary profile before allowing automated `removed_at` tombstoning on those four providers (HBO Max is already live-verified).
5. **Expired-session detection & macOS sleep/wake + `launchd` LaunchAgent drill**: Verify `auth_required` handling on an expired session and verify `BrowserRuntime` + SQLite fenced leases (`lease_token`) across a live macOS sleep/wake cycle and `launchd` user agent during Phase 3 implementation (Issues #11–#13).
