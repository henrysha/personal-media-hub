# Phase 0 Integration Spike Report: Aside CLI & Streaming Providers (Go / No-Go)

| Field | Value |
| --- | --- |
| Issue | `#1` — `[Phase 0] Provider & Aside CLI integration spike (go/no-go)` |
| Date | 2026-12-03 |
| Aside CLI version | `1.26.1126.1735` (`$HOME/.local/bin/aside`) |
| Browser runtime tested | Local Aside Browser daemon, dedicated signed-in browser profile (`--profile <profile-id>`) |
| Inspection mode | Strictly read-only (zero mutations, zero CAPTCHA/anti-bot bypass, all temporary tabs closed) |

---

## 1. Executive Go / No-Go Summary

| Provider | Viewing History (`history`) | Continue Watching (`progress`) | Watchlist (`watchlist`) | Profile Handling | Overall Recommendation |
| --- | :---: | :---: | :---: | --- | --- |
| **Prime Video** | **GO** (date-only, stable GTI IDs) | **PARTIAL / CONDITIONAL** (storefront carousel only when active items exist) | **GO** (explicit `data-testid="card"`, ASIN links) | Single profile (`pv-nav-account-and-profiles-dropdown-trigger`) | **GO (Wave 1)** — cleanest `data-testid` / `data-automation-id` selectors and full web watch history |
| **Netflix** | **GO** (date-only on `/settings/viewed`, paginated + CSV button) | **GO** (title-level `progress-card`, no `%` in collapsed DOM) | **GO** (`standard-card` on `/browse/my-list`) | Multi-profile gate (`profile-selector+tile-*`), locale-aware UI | **GO (Wave 1)** — strong `data-uia` selectors; pair with Phase 2 CSV importer for full historical backfill |
| **HBO Max** | **NO-GO** (not exposed in web UI) | **GO** (`/my-stuff?tab=continue-watching`, episode S/E metadata) | **GO** (verified explicit empty-state sentinels!) | Multi-profile (`profile_button` icon; check dropdown or `/profile-select`) | **GO (Wave 2)** — best empty-watchlist sentinel (`empty_my_list_tab_title`); must exclude `For You` rail |
| **Disney+** | **NO-GO** (not exposed in web UI) | **GO** (`<progress>` + remaining minutes + episode metadata) | **GO** (`/<locale>/browse/watchlist`, paginated grid) | Single profile (`dropdown-active-profile`) | **GO (Wave 2)** — reliable `data-testid` markers; locale-prefixed paths |
| **Apple TV** (`tv.apple.com`) | **NO-GO** (not exposed on web) | **GO** (inline home shelf with episode S/E + remaining minutes) | **GO** (unified inside Continue Watching shelf as `In Watchlist`) | Single profile (`menu-avatar`; multi-profile supported via popover) | **GO (Wave 3)** — unified Up Next shelf works cleanly; direct shelf URL fails without query params |

### Key Go / No-Go Decision
- **GO for Phase 3 (`BrowserRuntime` + Aside CLI)** for **all 5 providers** on their supported capabilities above.
- **Watchlist deletion safety (`H3`)**: Because HBO Max was the only account with a genuinely empty watchlist during this strictly read-only spike, **only HBO Max has a live-verified `EmptyStateSentinelSeen` selector** today. For Netflix, Prime Video, Disney+, and Apple TV, Phase 3 collectors **must** default `EmptyStateSentinelSeen = false` when `len(records) == 0` until an empty-state DOM snapshot is captured on a test/empty profile—relying on the design's circuit breaker (`status = "failed"`, `health_state = "circuit_open"`, zero removals) to guarantee zero accidental deletions.

---

## 2. Verified `aside repl` Invocation Contract (for Issue #11 `BrowserRuntime`)

### 2.1 Binary, Flags, and Minimal Scrubbed Environment

Verified via Go `exec.CommandContext` against `/Users/<user>/.local/bin/aside` (`ASIDE_CLI_PATH`):

```text
<ASIDE_CLI_PATH> repl --file - --profile <browser_profile_ref> --json
```

**Minimal scrubbed `cmd.Env` allowlist** (verified working; even `env -i` succeeds locally via OS `getpwuid` home lookup, but the explicit allowlist below is recommended for portability and clean output):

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

Never inherit `AUTH_SECRET`, `HOUSEHOLD_PASSWORD_HASH`, `SYNC_INGEST_TOKEN`, `TMDB_READ_TOKEN`, or other host secrets.

### 2.2 Passing `CollectInput` Without JS String Interpolation

**Critical sandbox discovery**: Inside `aside repl`:
1. `process` is **`undefined`** (`typeof process === 'undefined'`), so environment variables cannot be read inside the JS script.
2. `fs` is **strictly jailed** to the ephemeral per-session directory (`~/.aside/u/<n>/sessions/<date>_<rand>`). Attempting `fs.readFile('/tmp/input.json')` or reading from `cmd.Dir` throws:
   `Error: Path escapes Project and session roots`.

**Verified zero-interpolation pattern**:
1. `BrowserRuntime` resolves `(providerID, capability)` via a static Go allowlist map to a reviewed script file under `./collectors/<provider>/<capability>.js` and enforces the file-permission check (`regular file`, owned by running UID or root, `mode.Perm() & 0o022 == 0`).
2. `BrowserRuntime` marshals `CollectInput` with `json.Marshal`, encodes the bytes with `base64.StdEncoding.EncodeToString` (strict alphabet `[A-Za-z0-9+/=]`, making JS string breakout or syntax injection mathematically impossible—verified with adversarial cursor `cur'"\;alert(1)`).
3. `BrowserRuntime` streams the static preamble + static script bytes to `aside repl --file - --profile <id> --json` over `cmd.Stdin`:

```js
const COLLECT_INPUT = JSON.parse(Buffer.from("<BASE64_JSON>", "base64").toString("utf8"));
// --- static reviewed collector script follows verbatim ---
```

### 2.3 JSON Output Framing, Exit Codes, and Timeout Behavior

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

**Critical framing discovery**: `run.content[].text` is **not** raw collector JSON—Aside prepends/appends system status lines (`✔︎ Opened a new tab...`, `[system] last tab closed...`). Therefore:
- Every collector script **must** emit its final `CollectionResult` on a single line prefixed with a fixed sentinel: `console.log("MEDIAHUB_RESULT:" + JSON.stringify(result));`.
- `BrowserRuntime` reads `stdout`/`stderr` through `io.LimitReader` (`<= 10 MiB`), unmarshals the `aside` JSON envelope, scans `run.content` lines for the last `MEDIAHUB_RESULT:` prefix, and unmarshals the remainder into `CollectionResult`.

**Exit codes & cancellation**:
- **Exit `0`**: Script completed cleanly (`run.error == null`).
- **Exit `1`**: Script threw an uncaught error (`run.error` contains the JS error/stack in valid JSON on `stdout`; `run.content` preserves earlier logs).
- **Exit `2`**: Invalid CLI arguments/flags.
- **Context timeout / cancellation**: `exec.CommandContext` terminates the CLI immediately with `SIGKILL` (`ctx.Err() == context.DeadlineExceeded`, `err == signal: killed`). Because killing the CLI client does not guarantee the daemon closes an already-open tab, `BrowserRuntime` should set a Go context deadline below Aside's 120s REPL timeout (e.g., `60s–90s`) AND every collector script must wrap navigation in `try { ... } finally { if (tab) await closeTab(tab); }` with explicit Playwright action timeouts.

### 2.4 Aside CLI Settings & Privacy Audit

`aside settings get` confirmed the current local posture:
- `saveSessions: false` (default — CLI REPL sessions stay off the Aside chat list; note ephemeral working directories are still created under `~/.aside/u/0/sessions/`).
- `computer-use`: not needed for `aside repl` collectors and should remain disabled unless explicitly desired.
- **Recommendations before enabling Phase 3 sync**:
  1. Run `aside settings save-sessions disable` and `aside settings analytics disable`.
  2. Review Aside's account/sync/AI settings in the desktop app (`Settings`) to confirm acceptable vendor privacy posture.
  3. Consider creating a dedicated streaming-only Aside browser profile (`--profile <id>`) separate from general work/personal browsing cookies.

---

## 3. Per-Provider Findings

All fixtures under `testdata/collectors/<provider>/` have been sanitized to remove personal profile names, profile GUIDs, tokens, cookies, and tracking attributes.

### 3.1 Netflix (`netflix`)
- **Fixtures**: [profile_gate.html](../testdata/collectors/netflix/profile_gate.html), [my_netflix.html](../testdata/collectors/netflix/my_netflix.html), [viewing_activity.html](../testdata/collectors/netflix/viewing_activity.html)
- **URLs**:
  - Home / profile gate: `https://www.netflix.com/browse`
  - Continue Watching + My List ("My Netflix"): `https://www.netflix.com/browse/my-list`
  - Viewing Activity: `https://www.netflix.com/settings/viewed` (note: legacy `/viewingactivity` redirects here)
- **Profile handling**: Multi-profile accounts land on the profile gate (`button[data-uia="profile-gate-screen+manage"]`, tiles `button[data-uia^="profile-selector+tile-"]`). Collectors must match the configured profile display name and click its tile before reading `/browse/my-list` or `/settings/viewed`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-uia="navigation+profile-menu+trigger"]` or `[data-uia="my-netflix"]` (on `/browse/my-list`), or `h1` + `[data-uia="viewing-activity-page+list-item+action-list"]` (on `/settings/viewed`).
  - Signed-out patterns: redirect to `/login` or marketing landing page lacking `[data-uia="navigation+profile-menu+trigger"]`.
  - `EmptyStateSentinelSeen`: Not directly observed (My List had 11 items). Keep `false` until verified on an empty profile.
- **Capabilities observed**:
  - **Viewing History (`GO`)**: `[data-uia="viewing-activity-page+list-item+action-list"]` exposes locale-formatted **date-only** strings (e.g., `26. 12. 1.` in Korean locale = `YY. M. D.`), full episode title (`Series: Season N: "Episode"`), and canonical `https://www.netflix.com/title/<id>` URLs. Paginated via `button[data-uia="viewing-activity-page+show-more-btn"]`; official CSV export button is `button[data-uia="viewing-activity-page+download-all-btn"]`.
  - **Continue Watching (`GO`)**: `[data-uia="carousel-row-section-0"]` on `/browse/my-list` contains `a[data-uia="progress-card"]` with `aria-label` (title) and `href="/browse?jbv=<id>"`. Collapsed cards do not expose numeric `%` progress—title-level only.
  - **Watchlist / My List (`GO`)**: `[data-uia="carousel-row-section-1"]` on `/browse/my-list` contains `a[data-uia="standard-card"]` with `aria-label` and `href="/browse?jbv=<id>"`.
- **Fragility risks**: Row section indices (`carousel-row-section-0` vs `1`) can shift if Continue Watching is empty—match by `a[data-uia="progress-card"]` vs `a[data-uia="standard-card"]` plus heading text (locale-aware: English/Korean). Korean date format (`YY. M. D.`) must be parsed cleanly into `YYYY-MM-DD`.

### 3.2 Prime Video (`prime-video`)
- **Fixtures**: [watchlist.html](../testdata/collectors/prime-video/watchlist.html), [watch_history.html](../testdata/collectors/prime-video/watch_history.html)
- **URLs**:
  - Storefront: `https://www.amazon.com/gp/video/storefront`
  - Watchlist: `https://www.amazon.com/gp/video/mystuff/watchlist`
  - Watch History: `https://www.amazon.com/gp/video/settings/watch-history`
- **Profile handling**: Single profile verified via `[data-testid="pv-nav-account-and-profiles-dropdown-trigger"]`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="pv-nav-account-and-profiles-dropdown-trigger"]`.
  - Signed-out / bot-gate patterns: URL containing `/ap/signin`, `input[name="email"]`, or CAPTCHA form (`form[action*="validateCaptcha"], #captchacharacters`) — collector must immediately return `status = "auth_required"` or `"failed"` and never attempt bypass.
  - `EmptyStateSentinelSeen`: Not directly observed (Watchlist had 1 item). Keep `false` until verified on an empty watchlist.
- **Capabilities observed**:
  - **Viewing History (`GO`)**: `[data-automation-id="watch-history"]` / `[data-testid="activity-history-items"]` groups items under date headers `[data-automation-id^="wh-date-"]` (full calendar date, e.g., `September 7, 2026`, date-only precision). Each item `li[data-automation-id^="wh-item-"]` exposes a stable Amazon GTI identifier (`amzn1.dv.gti.<uuid>`) and `/gp/video/detail/<ASIN>` link.
  - **Watchlist (`GO`)**: `[data-testid="card"]` carries clean `data-card-title`, `data-card-entity-type` (`TV Show` / `Movie`), and `<a href="/gp/video/detail/<ASIN>">`.
  - **Continue Watching (`CONDITIONAL`)**: Storefront renders carousels dynamically; no Continue Watching carousel was visible above the fold during inspection (no active in-progress titles).
- **Fragility risks**: Amazon occasionally prompts for re-authentication or CAPTCHA on settings pages; watch history date headers are English-formatted on `amazon.com` and may vary by Amazon locale.

### 3.3 Disney+ (`disney-plus`)
- **Fixtures**: [continue_watching.html](../testdata/collectors/disney-plus/continue_watching.html), [watchlist.html](../testdata/collectors/disney-plus/watchlist.html)
- **URLs**:
  - Home: `https://www.disneyplus.com/home` (redirects to locale-prefixed `/<locale>/home`, e.g., `/ko-kr/home`)
  - Watchlist: `/<locale>/browse/watchlist` (reached via `a[href="/browse/watchlist"]`; note `/watchlist` returns 404!)
- **Profile handling**: Single profile verified via `[data-testid="dropdown-active-profile"]` inside `[data-testid="account-dropdown"]`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="explore-ui-nav-primary"]` + `[data-testid="account-dropdown"]` + `[data-testid="dropdown-active-profile"]`.
  - Signed-out / profile-gate patterns: `/login`, `/identity/login`, `/select-profile`, or `input[type="email"]`.
  - `EmptyStateSentinelSeen`: Not directly observed (Watchlist had 21 items). Keep `false` until verified on an empty watchlist.
- **Capabilities observed**:
  - **Viewing History (`NO-GO`)**: Not exposed in the Disney+ web UI.
  - **Continue Watching (`GO`)**: Home shelf (`[data-testid="set-section"]` with heading matching `Continue Watching` / `시청 중인 콘텐츠`) exposes `[data-testid="set-item"]` with a native `<progress>` bar AND `[data-testid="cw-set-item-metadata"]` linking to `/<locale>/browse/entity-<uuid>` with episode label and remaining minutes (e.g., `34분 남음`).
  - **Watchlist (`GO`)**: `[data-testid="set-grid"]` with `a[data-testid="set-item"][href*="/browse/entity-"]` and `[data-testid="grid-pagination-spy"]` for infinite-scroll pagination.
- **Fragility risks**: Paths are locale-prefixed (`/ko-kr/...`); navigate to `/home` first and click `a[href="/browse/watchlist"]` rather than hardcoding a locale. `aria-label` strings include localized helper suffixes (`이 콘텐츠에 대한 정보를 보려면 선택하세요.`) that must be stripped during title normalization.

### 3.4 HBO Max (`hbo-max`)
- **Fixtures**: [my_stuff_empty.html](../testdata/collectors/hbo-max/my_stuff_empty.html), [continue_watching.html](../testdata/collectors/hbo-max/continue_watching.html)
- **URLs**:
  - Home: `https://www.hbomax.com/` (`play.max.com` redirects here)
  - Watchlist ("My List"): `https://www.hbomax.com/my-stuff`
  - Continue Watching: `https://www.hbomax.com/my-stuff?tab=continue-watching`
- **Profile handling**: Multi-profile account; `[data-testid="profile_button"]` is an avatar button whose accessible label does not inline the profile name while closed—collectors must open the profile dropdown (or visit `/profile-select`) to verify/select the target profile.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="navigationMenu"]` + `[data-testid="profile_button"]` + `[data-testid="my-stuff_button"]`.
  - `EmptyStateSentinelSeen` (**LIVE-VERIFIED!**): `[data-testid="empty_my_list_tab_title"]` (`"No Saved Titles"`) + `[data-testid="empty_my_list_tab_text"]`.
  - Signed-out patterns: redirect to `/login` or `/sign-in`, or presence of `input[type="password"]`.
- **Capabilities observed**:
  - **Viewing History (`NO-GO`)**: Not exposed in the HBO Max web UI.
  - **Watchlist (`GO`)**: `/my-stuff` (`[data-testid="my-list_Tab"]`). **Critical trap discovered**: when My List is empty, HBO Max still renders `[data-testid="my-stuff-page-rail-for-you_rail"]` ("Recommended For You") with ~19 `/show/` and `/movie/` tiles below the empty-state message! Collectors **must** check `empty_my_list_tab_title` first and strictly exclude `[data-testid="my-stuff-page-rail-for-you_rail"]`.
  - **Continue Watching (`GO`)**: `/my-stuff?tab=continue-watching` renders `[data-testid="my-stuff-page-rail-continue-watching_grid"]` with `a[data-testid$="_tile"]`, `href="/video/watch/<uuid>"`, and detailed `aria-label` containing series name, Season, Episode, and episode title (`Watch <Show>. Season 1, Episode 3: <Episode>`).
- **Fragility risks**: Domain branding recently transitioned (`play.max.com` -> `www.hbomax.com`); follow redirects dynamically and match `data-testid` attributes rather than hostnames. Strip Unicode bidi isolate characters (`\u2066`–`\u2069`) observed in HBO Max `aria-label` text.

### 3.5 Apple TV (`apple-tv`)
- **Fixtures**: [continue_watching.html](../testdata/collectors/apple-tv/continue_watching.html)
- **URLs**:
  - Home (with inline Continue Watching / Up Next shelf): `https://tv.apple.com/`
  - Note: Direct navigation to `/us/shelf/continue-watching-on-apple-tv/...` without ephemeral `ctx_*` query parameters returns `[data-testid="page-error-title"]` (`An Error Occurred`). Always read the inline shelf on `https://tv.apple.com/`.
- **Profile handling**: Single profile currently configured (`[data-testid="menu-avatar"]`); Apple TV web now exposes profile switching/creation inside `[data-testid="popover-menu"]`.
- **Verified markers**:
  - `AuthenticatedMarkerSeen`: `[data-testid="auth-content"]` + `[data-testid="menu-avatar"]` + `[data-testid="popover-menu-item-signout"]` (and absence of Sign In button).
  - Signed-out patterns: presence of Sign In button / absence of `[data-testid="popover-menu-item-signout"]`.
  - `EmptyStateSentinelSeen`: Not directly observed (shelf had 7 items). Keep `false` until verified on an empty account.
- **Capabilities observed**:
  - **Viewing History (`NO-GO`)**: Not exposed on `tv.apple.com` (`/settings` redirects to `/`).
  - **Continue Watching + Watchlist (`GO`, unified shelf)**: `[data-testid="section-container"]` containing `h2[data-testid="header-title"]` (`Continue Watching on Apple TV`) lists both:
    - In-progress episodes: `/us/episode/<slug>/umc.cmc.<ep_id>?showId=umc.cmc.<show_id>` with text `<Show>, <Episode>, S1, E2, 53 min left`.
    - Watchlisted titles: `/us/show/<slug>/umc.cmc.<show_id>` (or `/us/movie/...`) with badge text `In Watchlist`.
- **Fragility risks**: Shelf matching relies on heading text (`Continue Watching on Apple TV`) and Svelte-scoped classes (`svelte-*`) must never be used as selectors—stick to `[data-testid="section-container"]`, `[data-testid="header-title"]`, and URL path patterns (`/episode/`, `/show/`, `/movie/`).

---

## 4. Recommended Phase 3 Collector Rollout Order

1. **Wave 1 — Prime Video & Netflix**:
   - **Prime Video** first to validate the end-to-end `BrowserRuntime` -> `SyncSink` pipeline across both `history` (with stable `amzn1.dv.gti.*` keys) and `watchlist` using clean `data-testid` / `data-automation-id` selectors.
   - **Netflix** second (paired with the existing Phase 2 Netflix CSV importer) to exercise multi-profile gate handling, locale-aware Korean/English date parsing, and all three capabilities (`history`, `progress`, `watchlist`).
2. **Wave 2 — HBO Max & Disney+**:
   - **HBO Max** exercises the live-verified `EmptyStateSentinelSeen` circuit-breaker path and multi-profile verification.
   - **Disney+** exercises locale-prefixed routing, `<progress>` bar extraction, and infinite-scroll watchlist pagination (`grid-pagination-spy`).
3. **Wave 3 — Apple TV**:
   - **Apple TV** exercises dual-capability parsing (`progress` + `watchlist`) from a single unified `Continue Watching` shelf on `tv.apple.com`.

---

## 5. Remaining Manual / Opt-In Checks for the User

1. **Apple TV device-to-web propagation test** (optional, design doc Section 14.1): Watch one known episode on an Apple TV hardware device / iOS TV app and verify how quickly it appears on `https://tv.apple.com/`'s `Continue Watching on Apple TV` shelf.
2. **Real Netflix CSV export** (optional): Download a live `ViewingActivity.csv` via `button[data-uia="viewing-activity-page+download-all-btn"]` on `/settings/viewed` (or GDPR privacy archive) to test against the Phase 2 importer in addition to existing fixtures under `testdata/importers/`.
3. **Empty-watchlist sentinel capture** (before enabling automated `removed_at` tombstoning): On a secondary/empty profile for Netflix, Prime Video, Disney+, and Apple TV, capture the empty-state DOM so `EmptyStateSentinelSeen` can be enabled safely for those providers (HBO Max is already verified).
4. **macOS sleep/wake & `launchd` LaunchAgent drill**: Verify `BrowserRuntime` + SQLite fenced leases (`lease_token`) across a real MacBook sleep/wake cycle during Phase 3 implementation (Issue #11).
