# Opt-in authenticated Aside collector smoke test

Run this manually on the machine with your streaming accounts. The authenticated smoke test is excluded from CI and from `make test`. The automated suites only read synthetic fixtures and use a fake Aside subprocess.

## Prepare a connection

1. Review the provider's terms and the owner gates in the [Phase 0 spike report](phase-0-spike-report.md#11-phase-0-gate-status-table-design-141).
2. Sign in manually with a dedicated Aside browser profile. Use a unique streaming profile display name. If the provider presents a profile picker and you are leaving **Target profile name** blank, select the intended profile manually.
3. From the repository root, run `make build` and start Media Hub with your local configuration. Use a disposable `DATA_DIR` from `mktemp -d`, unset `DATABASE_PATH`, and use a dedicated loopback `APP_PORT` so the CLI cannot dispatch the test to your regular Media Hub server. Set `SYNC_ENABLED=true`, `BROWSER_RUNTIME=aside`, and `ASIDE_CLI_PATH` to the absolute path of your installed Aside CLI.
4. In **Settings → Integrations**, add an Aside connection with the dedicated browser profile ID. To verify Netflix profile selection, set **Target profile name** to the exact display name of a unique, unlocked profile. Enable the capabilities you want to verify. The command below uses the connection ID, available in the authenticated `GET /api/connections` response.

## Run and inspect

Stop the smoke-test server. From the repository root, use the same environment and data directory:

~~~bash
./bin/mediahub sync --once --connection "$MEDIAHUB_CONNECTION_ID"
~~~

The CLI prints a status and run ID. In **Settings → Integrations**, check the connection health, then inspect **Collector review** for any unresolved catalog matches. Map the observed provider profile before attributing records to a household member. Run again to verify that a matched history event or watchlist membership is reused. For an authentication check, use a separate disposable signed-out Aside profile. Confirm that the run reports `auth_required` and opens no removal proposal.

The collector closes its temporary tab when finished. Keep any titles, profile names, and observations from the smoke test local. Delete the disposable data directory when finished.

## Snapshot boundaries

| Provider | Capabilities | Snapshot behavior |
| --- | --- | --- |
| Netflix | History, Continue Watching, My List | Date-only history with Show More pagination. My List is additive because the carousel may virtualize titles. |
| Prime Video | History, Watchlist | Date-only history, using GTIs for viewing keys and ASINs for catalog identity. Populated watchlists are additive because the grid lacks a verified completion signal. A sign-in or CAPTCHA prompt stops collection. |
| Disney+ | Continue Watching, Watchlist | Resolves the locale through home navigation. A watchlist with an active pagination spy is partial. |
| HBO Max | Continue Watching, My List | Populated lists are additive. Only the selected My List tab and its verified empty-state markers can report an empty watchlist. The recommendations rail is excluded. The populated list grid and accessible profile menu options are covered by synthetic fixtures and await authenticated smoke verification. |
| Apple TV | Continue Watching, Watchlist | Uses the inline home shelf. Watchlist collection is additive because the shelf may show only some memberships. |
| Rakuten Viki | Continue Watching, Watchlist | Uses `/continue-watching` and `/watchlist`. Populated watchlists are additive because lazy-loaded grids lack a verified completion signal. A sign-in prompt stops collection with `auth_required`. |

Netflix and HBO Max inspect the profile menu before accepting the active profile. Observed durable IDs use the `id:` prefix. A display-name-only profile uses `name:` and leaves history unmapped even if the name previously had a household mapping. Assign individual viewings in the unmapped inbox. Its watchlist sync is additive even when HBO Max displays its verified empty-state markers. Once a durable ID is available, verify and map that profile explicitly. An ambiguous profile or a changed key requires review before collection can resume. An empty watchlist without a verified empty-state marker opens the circuit with zero removals.

Browser history sync collects recent observations, up to 500 rows per capability and profile in a run. At the limit the run reports `partial` with `recent_history_cap_reached`. Use Netflix's official Viewing Activity CSV or GDPR export in **Settings → Imports** for full historical backfill.

Remaining time and percentage can appear in collector output and staged review payloads. SQLite playback snapshots store elapsed and duration seconds where available.
