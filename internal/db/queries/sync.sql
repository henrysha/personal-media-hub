-- Phase 3 browser-sync & fenced lease queries.

-- name: CreateConnection :one
INSERT INTO connections (
    id,
    provider_id,
    adapter,
    enabled,
    browser_profile_ref,
    target_profile_name,
    lease_owner,
    lease_token,
    lease_expires_at,
    last_success_at,
    health_state,
    health_detail,
    created_at,
    updated_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
    target_profile_name = ?,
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
    lease_token = connections.lease_token + 1,
    lease_expires_at = sqlc.arg(lease_expires_at),
    updated_at = sqlc.arg(now)
WHERE connections.id = sqlc.arg(id)
  AND (
      connections.lease_owner IS NULL
      OR connections.lease_expires_at IS NULL
      OR connections.lease_expires_at <= sqlc.arg(now)
  )
  AND (
      TRIM(connections.browser_profile_ref) = ''
      OR COALESCE((
          SELECT MAX(other.lease_expires_at) FROM connections AS other
          WHERE other.id <> connections.id
            AND other.adapter = connections.adapter
            AND TRIM(other.browser_profile_ref) = TRIM(connections.browser_profile_ref)
            AND other.lease_owner IS NOT NULL
      ), '') <= sqlc.arg(now)
  )
RETURNING connections.id, connections.lease_owner, connections.lease_token, connections.lease_expires_at;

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
    commit_receipt_json,
    commit_seq
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT last_value + 1 FROM sync_commit_sequence WHERE id = 1))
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

-- name: HasPendingSyncObservation :one
SELECT EXISTS (
    SELECT 1 FROM import_records AS ir
    JOIN sync_runs AS sr ON sr.id = ir.sync_run_id
    WHERE sr.connection_id = sqlc.arg(connection_id)
      AND sr.capability = sqlc.arg(capability)
      AND ir.provider_profile_id IS sqlc.narg(provider_profile_id)
      AND ir.target_profile_id IS sqlc.narg(target_profile_id)
      AND ir.match_status = 'needs_review'
      AND json_remove(ir.sanitized_payload_json, '$.observed_at') =
          json_remove(sqlc.arg(payload), '$.observed_at')
);

-- Playback snapshots

-- name: ListPendingProgressReviews :many
SELECT ir.id, ir.provider_profile_id, ir.target_profile_id, ir.sanitized_payload_json,
       COALESCE(sr.finished_at, ir.created_at) AS fallback_observed_at
FROM import_records AS ir
JOIN sync_runs AS sr ON sr.id = ir.sync_run_id
WHERE sr.connection_id = ? AND sr.capability = 'progress' AND ir.match_status = 'needs_review'
ORDER BY ir.created_at, ir.id;

-- name: RefreshPendingProgressReview :exec
UPDATE import_records
SET sync_run_id = ?, source_key = ?, sanitized_payload_json = ?, payload_sha256 = ?
WHERE id = ? AND match_status = 'needs_review';

-- name: PlaybackSnapshotExists :one
SELECT EXISTS (
    SELECT 1 FROM playback_snapshots
    WHERE provider_profile_id = ? AND title_id = ? AND episode_id IS ?
      AND observed_at = ? AND progress_seconds IS ? AND duration_seconds IS ?
);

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

-- name: SetConnectionCapabilities :one
UPDATE connections SET enabled_capabilities = ? WHERE id = ? RETURNING *;

-- name: SetConnectionPendingRemoval :exec
UPDATE connections SET pending_removal_run_id = ? WHERE id = ?;

-- name: SetRunProposedRemovals :exec
UPDATE sync_runs SET proposed_removals_json = ? WHERE id = ?;

-- name: SetProviderProfileMapping :one
UPDATE provider_profiles SET profile_id = ?, is_shared = ?, updated_at = ?
WHERE id = ? AND connection_id = ? RETURNING *;

-- name: ApplyProviderWatchlistRemoval :execrows
UPDATE provider_watchlist_items SET removed_at = sqlc.arg(removed_at), last_sync_run_id = sqlc.arg(run_id)
WHERE provider_watchlist_items.id = sqlc.arg(id) AND removed_at IS NULL
  AND last_sync_run_id IS sqlc.narg(previous_run_id)
  AND provider_profile_id IN (
      SELECT id FROM provider_profiles WHERE connection_id = sqlc.arg(connection_id)
          AND external_profile_key NOT GLOB 'name:*'
  );

-- name: ProviderWatchEventExists :one
SELECT EXISTS (
    SELECT 1 FROM watch_events
    WHERE provider_profile_id = ? AND provider_id = ? AND source = 'collector'
      AND external_event_key = ?
);

-- name: InsertProviderWatchEvent :execrows
INSERT INTO watch_events (
    id, profile_id, provider_profile_id, title_id, episode_id, provider_id, sync_run_id,
    source, external_event_key, watched_date, watched_at, progress_seconds, completion_state, created_at, import_record_id
)
VALUES (?, ?, ?, ?, ?, ?, ?, 'collector', ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING;

-- name: ListUnmappedEvents :many
SELECT we.id, mt.title, we.watched_date, we.watched_at, we.episode_id,
       ep.season_number, ep.episode_number, pp.display_name AS provider_profile, p.display_name AS provider
FROM watch_events we
JOIN media_titles mt ON mt.id = we.title_id
JOIN provider_profiles pp ON pp.id = we.provider_profile_id
LEFT JOIN providers p ON p.id = we.provider_id
LEFT JOIN episodes ep ON ep.id = we.episode_id
WHERE we.profile_id IS NULL AND we.voided_at IS NULL AND we.superseded_by_id IS NULL
ORDER BY we.watched_date DESC, we.created_at DESC, we.id
LIMIT ? OFFSET ?;

-- name: GetUnmappedEvent :one
SELECT * FROM watch_events
WHERE id = ? AND profile_id IS NULL AND voided_at IS NULL AND superseded_by_id IS NULL;

-- name: AssignUnmappedEvent :execrows
UPDATE OR IGNORE watch_events SET profile_id = sqlc.arg(profile_id)
WHERE id = sqlc.arg(id) AND profile_id IS NULL AND voided_at IS NULL AND superseded_by_id IS NULL;

-- name: ListProfileProviderWatchlist :many
SELECT wi.id, wi.title_id, mt.title, mt.type, pp.display_name AS provider_profile, p.id AS provider_id, p.display_name AS provider, COALESCE(le.watchlist, 0) AS in_watchlist
FROM provider_watchlist_items wi
JOIN provider_profiles pp ON pp.id = wi.provider_profile_id
JOIN connections c ON c.id = pp.connection_id
JOIN providers p ON p.id = c.provider_id
JOIN media_titles mt ON mt.id = wi.title_id
LEFT JOIN library_entries le ON le.profile_id = pp.profile_id AND le.title_id = wi.title_id
WHERE pp.profile_id = ? AND pp.is_shared = 0 AND pp.external_profile_key NOT GLOB 'name:*' AND wi.removed_at IS NULL
ORDER BY p.display_name, mt.title, wi.id;

-- name: GetProfileProviderWatchlistItem :one
SELECT wi.title_id FROM provider_watchlist_items wi
JOIN provider_profiles pp ON pp.id = wi.provider_profile_id
WHERE wi.id = ? AND pp.profile_id = ? AND pp.is_shared = 0 AND pp.external_profile_key NOT GLOB 'name:*' AND wi.removed_at IS NULL;

-- name: PromoteProviderWatchlistItem :exec
INSERT INTO library_entries (profile_id, title_id, watchlist, created_at, updated_at)
VALUES (?, ?, 1, ?, ?)
ON CONFLICT(profile_id, title_id) DO UPDATE SET watchlist = 1, updated_at = excluded.updated_at
WHERE library_entries.watchlist = 0;

-- name: FinalizeSyncCommit :exec
UPDATE sync_runs SET counts_json = ?, commit_receipt_json = ? WHERE id = ?;

-- name: FindCollectorTitleByAlias :many
SELECT DISTINCT title_id FROM media_title_aliases
WHERE normalized_alias = ? LIMIT 2;

-- name: ListPendingRemovalItems :many
SELECT wi.id, mt.title, mt.type, pp.display_name AS provider_profile,
       pp.profile_id, p.pin_hash
FROM sync_runs r
JOIN connections c ON c.id = r.connection_id AND c.pending_removal_run_id = r.id
JOIN json_each(r.proposed_removals_json) AS proposal
JOIN provider_watchlist_items wi ON wi.id = json_extract(proposal.value, '$.id')
    AND wi.removed_at IS NULL AND wi.last_sync_run_id IS json_extract(proposal.value, '$.previous_run_id')
JOIN provider_profiles pp ON pp.id = wi.provider_profile_id
JOIN media_titles mt ON mt.id = wi.title_id
LEFT JOIN profiles p ON p.id = pp.profile_id
WHERE r.id = sqlc.arg(run_id) AND c.id = sqlc.arg(connection_id) AND pp.connection_id = c.id
  AND pp.external_profile_key NOT GLOB 'name:*'
ORDER BY pp.display_name, mt.title, wi.id;

-- name: ListSyncReviewRecords :many
SELECT ir.id, ir.sync_run_id, ir.sanitized_payload_json, ir.target_profile_id,
       r.capability, c.provider_id, COALESCE(pp.display_name, '') AS provider_profile,
       current.id AS current_profile_id, saved.pin_hash AS target_pin_hash, current.pin_hash AS current_pin_hash
FROM import_records ir
JOIN sync_runs r ON r.id = ir.sync_run_id
JOIN connections c ON c.id = r.connection_id
JOIN provider_profiles pp ON pp.id = ir.provider_profile_id AND pp.connection_id = c.id
LEFT JOIN profiles saved ON saved.id = ir.target_profile_id
LEFT JOIN profiles current ON current.id = pp.profile_id AND pp.external_profile_key NOT GLOB 'name:*'
WHERE ir.match_status = 'needs_review'
ORDER BY ir.created_at DESC, ir.id;

-- name: GetSyncReviewRecord :one
SELECT * FROM import_records WHERE id = ? AND sync_run_id IS NOT NULL AND provider_profile_id IS NOT NULL;

-- name: SetProviderWatchlistComplete :exec
UPDATE provider_profiles
SET last_complete_watchlist_at = ?, last_complete_watchlist_lease_token = ?, last_complete_watchlist_commit_seq = ?
WHERE id = ?;

-- name: MarkProviderProfileSuperseded :exec
UPDATE provider_profiles
SET superseded_by_profile_key = ?, updated_at = ?
WHERE connection_id = ? AND external_profile_key = ?;

-- name: SetSyncReviewResolution :execrows
UPDATE import_records SET match_status = ?, matched_title_id = ?, matched_episode_id = ?, resolved_at = ?
WHERE id = ? AND sync_run_id IS NOT NULL AND match_status = 'needs_review';

-- name: InsertReviewedWatchlistItem :exec
INSERT INTO provider_watchlist_items (
    id, provider_profile_id, title_id, external_item_key, first_seen_at, last_seen_at, last_sync_run_id
) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(provider_profile_id, title_id) DO UPDATE SET
    external_item_key = COALESCE(excluded.external_item_key, provider_watchlist_items.external_item_key),
    last_seen_at = excluded.last_seen_at,
    removed_at = NULL,
    last_sync_run_id = excluded.last_sync_run_id
WHERE provider_watchlist_items.last_seen_at <= excluded.last_seen_at
  AND (provider_watchlist_items.removed_at IS NULL OR provider_watchlist_items.removed_at < excluded.last_seen_at)
  AND (
      provider_watchlist_items.last_sync_run_id IS NULL
      OR (SELECT lease_token FROM sync_runs WHERE id = provider_watchlist_items.last_sync_run_id)
         < (SELECT lease_token FROM sync_runs WHERE id = excluded.last_sync_run_id)
  );
