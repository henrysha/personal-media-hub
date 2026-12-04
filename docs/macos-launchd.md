# Running Media Hub under macOS `launchd`

Browser collection drives Aside Browser, which needs your logged-in desktop session. Run `mediahub serve` as a **user LaunchAgent** (not a system LaunchDaemon). The agent restarts the server if it exits and starts it at login. Its in-process scheduler then catches up overdue syncs. See [design §8.4](personal-media-hub-design.md).

## Files

| File | Purpose |
| --- | --- |
| [`deploy/com.personalmediahub.mediahub.plist`](deploy/com.personalmediahub.mediahub.plist) | LaunchAgent: `RunAtLoad`, `KeepAlive`, `LimitLoadToSessionType=Aqua`, `ProcessType=Background`, logs under `~/Library/Logs/personal-media-hub/`. Contains **no secrets**. |
| [`deploy/run-mediahub.sh`](deploy/run-mediahub.sh) | Wrapper that loads a `0600` env file and `exec`s `mediahub serve`. Refuses to start if the env file is not `0600`/`0400`. |
| [`deploy/install-launchd.sh`](deploy/install-launchd.sh) | Copies the binary, wrapper, and reviewed `collectors/`, renders the plist, lints it, and bootstraps the agent. |

## Install

```sh
make build                              # bin/mediahub
docs/deploy/install-launchd.sh          # or pass a path to another binary
```

The helper creates `~/Library/Application Support/personal-media-hub/mediahub.env` (mode `0600`) on first run. Fill in the secrets there, then restart the agent. Generate the household hash with `bin/mediahub hash-password`.

```dotenv
APP_HOST=127.0.0.1
APP_PORT=8080
DATA_DIR='/Users/you/Library/Application Support/personal-media-hub/data'
AUTH_SECRET=<32+ random characters>
HOUSEHOLD_PASSWORD_HASH=<output of mediahub hash-password>
SYNC_ENABLED=true
SYNC_SCHEDULE_ENABLED=false   # true opts in to automatic background syncs
BROWSER_RUNTIME=aside
ASIDE_CLI_PATH=/absolute/path/to/aside
SYNC_INGEST_TOKEN=<long random token>
```

The wrapper **sources** this file under `zsh`, so single-quote any value that contains spaces or shell metacharacters (the default `Application Support` path does). The installer does this for the values it writes (`mediahub.env` is created with `docs/deploy/install-launchd.sh --env-only` if you want only that step).

`SYNC_INGEST_TOKEN` lets `mediahub sync --once` hand work to the running daemon (HMAC-signed, never via a browser session). Keep the env file out of git and backups you share.

### Manual install

```sh
sed "s|__HOME__|$HOME|g" docs/deploy/com.personalmediahub.mediahub.plist \
  > ~/Library/LaunchAgents/com.personalmediahub.mediahub.plist
plutil -lint ~/Library/LaunchAgents/com.personalmediahub.mediahub.plist
mkdir -p ~/Library/Logs/personal-media-hub
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.personalmediahub.mediahub.plist
```

Place the wrapper at `~/Library/Application Support/personal-media-hub/run-mediahub.sh` (`chmod 700`), the binary at `.../bin/mediahub`, and a copy of `collectors/` next to them. The runtime reads reviewed scripts from `./collectors` relative to the agent's working directory.

## Operate

```sh
launchctl print gui/$(id -u)/com.personalmediahub.mediahub          # state, last exit code
launchctl kickstart -k gui/$(id -u)/com.personalmediahub.mediahub   # restart
launchctl bootout gui/$(id -u)/com.personalmediahub.mediahub        # stop and unload
tail -f ~/Library/Logs/personal-media-hub/mediahub.err.log          # structured slog output
```

## Scheduler behavior

Automatic background collection is **opt-in**: set `SYNC_SCHEDULE_ENABLED=true` (default `false`). Without it, `SYNC_ENABLED=true` still allows **Sync now** and `mediahub sync --once`, but nothing runs in the background, so existing manually configured connections are never silently scheduled.

- On startup, and every minute thereafter, enabled connections are checked per capability against the last `complete`/`partial` run. Defaults: history and progress daily, watchlist weekly. Billing is manual only. Capabilities that are not enabled on a connection are never scheduled.
- A wall-clock jump (laptop sleep/wake) is detected and logged. Overdue work then runs immediately.
- Runs that share a `browser_profile_ref` serialize across scheduled and manual **Sync now** triggers. Different profiles run in parallel.
- Transient failures back off exponentially per connection and capability (5 min doubling to 6 h). A manual trigger or a later success resets the backoff.
- `auth_required` and `circuit_open` (empty-DOM, mass-drop) pause automatic runs completely, with no retries. Re-authenticate in the browser profile, or confirm or discard the pending removals in Settings, to resume.

## `mediahub sync --once`

```sh
bin/mediahub sync --once                                  # run whatever is due, then exit
bin/mediahub sync --once --connection conn_netflix        # one connection, all enabled capabilities
bin/mediahub sync --once --connection conn_netflix --capability history
bin/mediahub sync --once --force --timeout 45m            # every enabled connection, ignore cadence
```

Use the same environment as the daemon, for example `set -a; . "$HOME/Library/Application Support/personal-media-hub/mediahub.env"; set +a`.

- **Daemon running:** the CLI checks `GET /api/health`, then calls `POST /api/internal/sync-trigger` with an HMAC signature from `SYNC_INGEST_TOKEN`. The run shares the daemon's browser-profile gate and database writer. A missing or wrong token fails with an error, and the CLI does not fall back to direct mode while the daemon is alive.
- **Inconclusive probe:** if `/api/health` times out, returns a non-200 status or an unexpected body, or a daemon holds the lock file `<DATA_DIR>/db/mediahub.serve.lock` (held by `mediahub serve` for its whole lifetime) without answering, the CLI fails instead of starting an overlapping collector run.
- **Daemon stopped** (connection refused and the lock is free): the CLI takes that lock, opens SQLite directly, takes the fenced lease through `LeaseManager`, runs the collectors, and commits through `LocalDBSyncSink`. It releases the lease afterwards.
- Exit codes: `0` success or nothing due, `1` a run failed, needs auth, or errored, `2` usage error.
