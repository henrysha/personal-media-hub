-- name: UpsertLibraryEntry :one
INSERT INTO library_entries (
    profile_id,
    title_id,
    watchlist,
    favorite,
    status_override,
    rating,
    notes,
    dismissed_at,
    created_at,
    updated_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(profile_id, title_id) DO UPDATE SET
    watchlist = excluded.watchlist,
    favorite = excluded.favorite,
    status_override = excluded.status_override,
    rating = excluded.rating,
    notes = excluded.notes,
    dismissed_at = excluded.dismissed_at,
    updated_at = excluded.updated_at
RETURNING *;

-- name: GetLibraryEntry :one
SELECT *
FROM library_entries
WHERE profile_id = ? AND title_id = ?;

-- name: ListLibraryEntriesByProfile :many
SELECT *
FROM library_entries
WHERE profile_id = ?
ORDER BY updated_at DESC, title_id ASC;

-- name: DeleteLibraryEntry :exec
DELETE FROM library_entries
WHERE profile_id = ? AND title_id = ?;

-- name: CreateWatchEvent :one
INSERT INTO watch_events (
    id,
    profile_id,
    title_id,
    episode_id,
    provider_id,
    source,
    external_event_key,
    watched_date,
    watched_at,
    progress_seconds,
    completion_state,
    superseded_by_id,
    voided_at,
    created_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetWatchEvent :one
SELECT *
FROM watch_events
WHERE id = ?;

-- name: ListActiveWatchEventsByProfile :many
SELECT *
FROM watch_events
WHERE profile_id = ?
  AND voided_at IS NULL
  AND superseded_by_id IS NULL
ORDER BY watched_date DESC, created_at DESC;

-- name: SupersedeWatchEvent :exec
UPDATE watch_events
SET superseded_by_id = ?
WHERE id = ?;

-- name: VoidWatchEvent :exec
UPDATE watch_events
SET voided_at = ?
WHERE id = ?;
