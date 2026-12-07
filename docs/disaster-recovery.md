# Disaster recovery

## Backup schedule and retention

`mediahub serve` takes a consistent SQLite Online Backup API snapshot every 24 hours by default. It checks when it starts and once per minute while awake. When it wakes after a missed backup, it takes one current snapshot and resumes the 24-hour cadence. A successful Settings snapshot also satisfies the SQLite schedule. A failed scheduled operation retries after an hour. Settings shows the last successful SQLite backup, the result of the last scheduled operation or successful manual backup, and the next due time. On startup, the scheduler checks existing SQLite snapshots for integrity and validates JSON archives before using their timestamps. Recent errors are available for the lifetime of the daemon.

| Environment variable | Default | Effect |
| --- | --- | --- |
| `BACKUP_SCHEDULE_ENABLED` | `true` | Run the daily backup scheduler in `mediahub serve`. |
| `BACKUP_JSON_EXPORT_ENABLED` | `false` | Save a daily versioned JSON archive alongside the hot snapshots while scheduling is enabled. |
| `BACKUP_RETENTION_DAYS` | `30` | Delete managed backups older than this many days. Set to `0` to disable the age limit. |
| `BACKUP_MAX_COUNT` | `30` | Keep at most this many backups per type, subject to the last-valid-copy safeguard. Set to `0` to disable the count limit. |

Backups default to `./data/backups/`. Retention runs after a scheduled backup or a successful Settings snapshot. Routine SQLite snapshots, pre-restore rollback copies, and JSON archives each have their own age and count allowance. Pruning keeps at least one verified copy of each type when available, including the last valid rollback copy.

New managed filenames carry a random identifier stored in the database. Each independent database schedules and prunes its own backups, even when installations use the same database path and share a backup directory. Legacy untagged files remain visible in Settings. All files from before the database had its random identifier stay outside automatic pruning. The CLI also supports an explicit destination for copies you manage separately.

Copy published backups periodically to encrypted off-device storage. SQLite snapshots contain the database, including its backup identity, profile PIN hashes, and session records, but scrub `settings.household_password_hash` and compact with `VACUUM` so restoring a SQLite snapshot falls back to `HOUSEHOLD_PASSWORD_HASH` from `.env`. For a rehearsal or a second installation created from a SQLite snapshot, use a separate backup directory. JSON archives omit the backup identity, household password hash, profile PIN hashes, session records, application secrets, and transient availability. A JSON restore keeps the destination database's identity and local household password hash. Both formats contain private household viewing and subscription data. Store the server configuration and secrets separately. Backups cover SQLite state. Poster cache files and browser profiles live in their own directories under `DATA_DIR`.

## Run the automated drill

From the repository root, run:

```sh
make dr-drill
```

The test seeds a household with two individual profiles and a shared profile. It commits a write while the Online Backup API holds a pinned WAL view, then restores the published snapshot into a fresh temporary `data` directory. It also sends the authenticated `GET /api/export` response to `POST /api/restore` with a valid CSRF token and passes the same bundle to `mediahub restore`. Each JSON path gets its own fresh `data` directory.

All three destinations are checked against the source for every row in the 21 portable tables. That includes UUIDs and relationships, date-only and exact-time viewings, corrections and tombstones, dated subscription prices, provider mappings and sync state. The drill also verifies FTS5 results for `Squid Game` and `오징어 게임`, an `ok` integrity check, and zero foreign-key violations.

## Rehearse with a saved SQLite snapshot

1. Choose a published `snapshot-*.sqlite` or `pre-restore-*.sqlite` file. To make a fresh copy while the source is running, use **Create backup snapshot** in Settings or `mediahub backup`. Use the published snapshot for recovery. The live `media.sqlite` file may depend on uncheckpointed WAL data.
2. From the repository root after building the binary, create an isolated recovery directory and install the snapshot with mode `0600`.

   ```sh
   mediahub_bin="$PWD/bin/mediahub"
   sqlite_drill="$(mktemp -d)"
   snapshot="/absolute/path/to/snapshot-20261204T120000.000000000Z-0123456789abcdef0123456789abcdef.sqlite"
   install -d -m 700 "$sqlite_drill/data" "$sqlite_drill/data/db"
   install -m 600 "$snapshot" "$sqlite_drill/data/db/media.sqlite"
   ```

3. Load the normal authentication settings and launch the recovery instance on a different loopback port. Use the same binary version as the source or a newer version with compatible migrations.

   ```sh
   APP_ORIGIN=http://127.0.0.1:8180 BACKUP_SCHEDULE_ENABLED=false SYNC_ENABLED=false \
     DATABASE_PATH="$sqlite_drill/data/db/media.sqlite" \
     POSTER_CACHE_DIR="$sqlite_drill/data/posters" BACKUP_DIR="$sqlite_drill/data/backups" \
     "$mediahub_bin" serve --host 127.0.0.1 --port 8180 --data-dir "$sqlite_drill/data"
   ```

4. Sign in at `http://127.0.0.1:8180` and verify the restored data using the checklist below. Stop the drill instance when finished.

## Rehearse with a saved JSON archive

1. Unlock every PIN-protected profile on the source and select **Download lossless JSON export** in Settings. You can also use an automatic `export-*.json` file created when scheduled JSON exports are enabled.
2. Use another fresh temporary directory for each JSON rehearsal. For the HTTP path, start the binary as in the SQLite rehearsal with the new path and an unused loopback port. Sign in, choose **Restore a JSON archive** in Settings, select the file, confirm the replacement, and submit. Settings sends the authenticated and CSRF-protected `POST /api/restore` request. The upload limit is 10 MiB.
3. For the CLI path, keep the destination daemon stopped while restoring. The CLI accepts archives larger than 10 MiB.

   ```sh
   mediahub_bin="$PWD/bin/mediahub"
   json_drill="$(mktemp -d)"
   archive="/absolute/path/to/mediahub-export.json"
   DATA_DIR="$json_drill/data" DATABASE_PATH="$json_drill/data/db/media.sqlite" \
     BACKUP_DIR="$json_drill/data/backups" "$mediahub_bin" restore "$archive"
   ```

4. Check that `data/backups/` in the recovery directory contains a `pre-restore-*.sqlite` snapshot of the destination before replacement. Start the recovered instance for UI verification. Sign in with the configured household password and set profile PINs again as needed on a fresh JSON restore.

## Verify the recovered data

- In Settings and Library, verify the expected profiles, household memberships, and a few profile-specific library entries. In History, check a date-only viewing, a viewing with an exact timestamp, a corrected viewing, and a voided viewing.
- Check current and historical subscription prices and bundle entitlements. In Integrations, check provider account mappings, sync runs, and watchlists before re-enabling collectors.
- Search for a known title in both languages. With the automated fixture, `Squid Game` and `오징어 게임` must resolve to the same title UUID.
- With the recovery instance stopped, run the following using a `sqlite3` CLI built with FTS5 support. Replace `$sqlite_drill` with the JSON recovery directory when verifying a JSON restore. Expect one line containing `ok` and no foreign-key rows.

  ```sh
  sqlite3 -readonly "$sqlite_drill/data/db/media.sqlite" \
    'PRAGMA integrity_check; PRAGMA foreign_key_check;'
  ```

For a production recovery, stop `mediahub` and any other process using the target database. Preserve the existing database and its matching `-wal` and `-shm` files together in a separate location before installing a verified SQLite snapshot. For a JSON recovery into an existing database, retain the pre-restore snapshot until the recovered data is verified. Restart the normal service only after the files are in the intended paths and restore verification has passed.
