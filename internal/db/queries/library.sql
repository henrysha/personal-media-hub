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

-- name: EnsureLibraryEntry :exec
INSERT INTO library_entries (profile_id, title_id, watchlist, favorite, notes, created_at, updated_at)
VALUES (?, ?, 0, 0, '', ?, ?)
ON CONFLICT(profile_id, title_id) DO NOTHING;

-- name: TouchLibraryEntry :exec
UPDATE library_entries
SET updated_at = ?
WHERE profile_id = ? AND title_id = ?;

-- name: ListLibraryRowsByProfile :many
SELECT
    le.profile_id,
    le.title_id,
    le.watchlist,
    le.favorite,
    le.status_override,
    le.rating,
    le.notes,
    le.dismissed_at,
    le.created_at,
    le.updated_at,
    mt.type AS title_type,
    mt.title AS title_name,
    mt.release_year,
    mt.series_status,
    mt.poster_local_path,
    mt.episodes_fetched_at
FROM library_entries le
JOIN media_titles mt ON mt.id = le.title_id
WHERE le.profile_id = ?
ORDER BY le.updated_at DESC, le.title_id ASC;

-- name: GetLibraryRow :one
SELECT
    le.profile_id,
    le.title_id,
    le.watchlist,
    le.favorite,
    le.status_override,
    le.rating,
    le.notes,
    le.dismissed_at,
    le.created_at,
    le.updated_at,
    mt.type AS title_type,
    mt.title AS title_name,
    mt.release_year,
    mt.series_status,
    mt.poster_local_path,
    mt.episodes_fetched_at
FROM library_entries le
JOIN media_titles mt ON mt.id = le.title_id
WHERE le.profile_id = ? AND le.title_id = ?;

-- name: ListEpisodesForProfileLibrary :many
SELECT e.id, e.title_id, e.season_number, e.episode_number, e.name, e.air_date
FROM episodes e
JOIN library_entries le ON le.title_id = e.title_id
WHERE le.profile_id = ?
ORDER BY e.title_id ASC, e.season_number ASC, e.episode_number ASC;

-- name: ListActiveWatchEventsByProfileTitle :many
SELECT *
FROM watch_events
WHERE profile_id = ?
  AND title_id = ?
  AND voided_at IS NULL
  AND superseded_by_id IS NULL
ORDER BY watched_date DESC, created_at DESC;

-- name: CountHistory :one
SELECT COUNT(*)
FROM watch_events we
WHERE we.profile_id = ?
  AND (CAST(sqlc.arg(include_inactive) AS INTEGER) = 1
       OR (we.voided_at IS NULL AND we.superseded_by_id IS NULL));

-- name: ListHistoryPage :many
SELECT
    we.id,
    we.profile_id,
    we.title_id,
    we.episode_id,
    we.provider_id,
    we.source,
    we.watched_date,
    we.watched_at,
    we.progress_seconds,
    we.completion_state,
    we.superseded_by_id,
    we.voided_at,
    we.created_at,
    mt.title AS title_name,
    mt.type AS title_type,
    mt.poster_local_path,
    ep.season_number AS season_number,
    ep.episode_number AS episode_number,
    ep.name AS episode_name
FROM watch_events we
JOIN media_titles mt ON mt.id = we.title_id
LEFT JOIN episodes ep ON ep.id = we.episode_id
WHERE we.profile_id = sqlc.arg(profile_id)
  AND (CAST(sqlc.arg(include_inactive) AS INTEGER) = 1
       OR (we.voided_at IS NULL AND we.superseded_by_id IS NULL))
ORDER BY we.watched_date DESC, RTRIM(we.watched_at, 'Z') DESC, we.created_at DESC, we.id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: GetHistoryRow :one
SELECT
    we.id,
    we.profile_id,
    we.title_id,
    we.episode_id,
    we.provider_id,
    we.source,
    we.watched_date,
    we.watched_at,
    we.progress_seconds,
    we.completion_state,
    we.superseded_by_id,
    we.voided_at,
    we.created_at,
    mt.title AS title_name,
    mt.type AS title_type,
    mt.poster_local_path,
    ep.season_number AS season_number,
    ep.episode_number AS episode_number,
    ep.name AS episode_name
FROM watch_events we
JOIN media_titles mt ON mt.id = we.title_id
LEFT JOIN episodes ep ON ep.id = we.episode_id
WHERE we.id = ?;

-- name: GetEpisode :one
SELECT *
FROM episodes
WHERE id = ?;
