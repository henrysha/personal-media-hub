-- Phase 3 browser-sync & fenced lease queries.

-- name: CreateConnection :one
INSERT INTO connections (
    id,
    provider_id,
    adapter,
    enabled,
    browser_profile_ref,
    lease_owner,
    lease_token,
    lease_expires_at,
    last_success_at,
    health_state,
    health_detail,
    created_at,
    updated_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetConnection :one
SELECT *
FROM connections
WHERE id = ?;

-- name: ListConnections :many
SELECT *
FROM connections
ORDER BY provider_id ASC, id ASC;

-- name: UpdateConnectionConfig :one
UPDATE connections
SET adapter = ?,
    enabled = ?,
    browser_profile_ref = ?,
    updated_at = ?
WHERE id = ?
RETURNING *;

-- name: UpdateConnectionHealth :one
UPDATE connections
SET health_state = ?,
    health_detail = ?,
    last_success_at = COALESCE(?, last_success_at),
    updated_at = ?
WHERE id = ?
RETURNING *;

-- Fenced lease queries (must be executed inside BEGIN IMMEDIATE on dbWrite).

-- name: AcquireConnectionLease :one
UPDATE connections
SET lease_owner = sqlc.arg(lease_owner),
    lease_token = lease_token + 1,
    lease_expires_at = sqlc.arg(lease_expires_at),
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
  AND (
      lease_owner IS NULL
      OR lease_expires_at IS NULL
      OR lease_expires_at <= sqlc.arg(now)
  )
RETURNING id, lease_owner, lease_token, lease_expires_at;

-- name: RenewConnectionLease :one
UPDATE connections
SET lease_expires_at = sqlc.arg(lease_expires_at),
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
  AND lease_owner = sqlc.arg(lease_owner)
  AND lease_token = sqlc.arg(lease_token)
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > sqlc.arg(now)
RETURNING id, lease_owner, lease_token, lease_expires_at;

-- name: VerifyConnectionLease :one
SELECT id, lease_owner, lease_token, lease_expires_at
FROM connections
WHERE id = sqlc.arg(id)
  AND lease_owner = sqlc.arg(lease_owner)
  AND lease_token = sqlc.arg(lease_token)
  AND lease_expires_at IS NOT NULL
  AND lease_expires_at > sqlc.arg(now);

-- name: ReleaseConnectionLease :execrows
UPDATE connections
SET lease_owner = NULL,
    lease_expires_at = NULL,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
  AND lease_owner = sqlc.arg(lease_owner)
  AND lease_token = sqlc.arg(lease_token);

-- Provider profiles

-- name: UpsertProviderProfile :one
INSERT INTO provider_profiles (
    id,
    connection_id,
    external_profile_key,
    display_name,
    profile_id,
    is_kids,
    created_at,
    updated_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(connection_id, external_profile_key) DO UPDATE SET
    display_name = excluded.display_name,
    is_kids = excluded.is_kids,
    updated_at = excluded.updated_at
RETURNING *;

-- name: GetProviderProfile :one
SELECT *
FROM provider_profiles
WHERE id = ?;

-- name: GetProviderProfileByExternalKey :one
SELECT *
FROM provider_profiles
WHERE connection_id = ? AND external_profile_key = ?;

-- name: ListProviderProfilesByConnection :many
SELECT *
FROM provider_profiles
WHERE connection_id = ?
ORDER BY display_name ASC, id ASC;

-- name: MapProviderProfile :one
UPDATE provider_profiles
SET profile_id = ?,
    updated_at = ?
WHERE id = ?
RETURNING *;

-- Sync runs

-- name: CreateSyncRun :one
INSERT INTO sync_runs (
    id,
    connection_id,
    lease_token,
    capability,
    started_at,
    finished_at,
    status,
    checkpoint_cursor,
    counts_json,
    warnings_json,
    sanitized_error,
    commit_payload_sha256,
    commit_receipt_json
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetSyncRun :one
SELECT *
FROM sync_runs
WHERE id = ?;

-- name: ListSyncRunsByConnection :many
SELECT *
FROM sync_runs
WHERE connection_id = ?
ORDER BY started_at DESC, id DESC
LIMIT ? OFFSET ?;

-- name: UpdateSyncRun :one
UPDATE sync_runs
SET finished_at = ?,
    status = ?,
    checkpoint_cursor = ?,
    counts_json = ?,
    warnings_json = ?,
    sanitized_error = ?
WHERE id = ?
RETURNING *;

-- Staging sync import records

-- name: CreateSyncImportRecord :one
INSERT INTO import_records (
    id,
    sync_run_id,
    target_profile_id,
    provider_profile_id,
    source_key,
    sanitized_payload_json,
    payload_sha256,
    match_status,
    matched_title_id,
    matched_episode_id,
    created_at,
    resolved_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListImportRecordsBySyncRun :many
SELECT *
FROM import_records
WHERE sync_run_id = ?
ORDER BY created_at ASC, id ASC;

-- Playback snapshots

-- name: CreatePlaybackSnapshot :one
INSERT INTO playback_snapshots (
    id,
    profile_id,
    provider_profile_id,
    title_id,
    episode_id,
    provider_id,
    progress_seconds,
    duration_seconds,
    observed_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListPlaybackSnapshotsByProviderProfile :many
SELECT *
FROM playback_snapshots
WHERE provider_profile_id = ?
ORDER BY observed_at DESC, id DESC
LIMIT ? OFFSET ?;

-- Provider watchlist items

-- name: UpsertProviderWatchlistItem :one
INSERT INTO provider_watchlist_items (
    id,
    provider_profile_id,
    title_id,
    external_item_key,
    first_seen_at,
    last_seen_at,
    removed_at,
    last_sync_run_id
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(provider_profile_id, title_id) DO UPDATE SET
    external_item_key = COALESCE(excluded.external_item_key, provider_watchlist_items.external_item_key),
    last_seen_at = excluded.last_seen_at,
    removed_at = excluded.removed_at,
    last_sync_run_id = excluded.last_sync_run_id
RETURNING *;

-- name: ListActiveProviderWatchlistItems :many
SELECT *
FROM provider_watchlist_items
WHERE provider_profile_id = ?
  AND removed_at IS NULL
ORDER BY last_seen_at DESC, id ASC;

-- name: MarkProviderWatchlistItemRemoved :execrows
UPDATE provider_watchlist_items
SET removed_at = ?,
    last_sync_run_id = ?
WHERE provider_profile_id = ?
  AND title_id = ?
  AND removed_at IS NULL;
