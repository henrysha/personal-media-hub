-- name: ListImportJobs :many
WITH authorized_profiles AS (
    SELECT profiles.id AS allowed_id
    FROM profiles
    WHERE profiles.id IN (sqlc.slice('profile_ids'))
)
SELECT *
FROM import_jobs
WHERE (
    profile_id IS NULL OR profile_id = '' OR
    profile_id IN (SELECT allowed_id FROM authorized_profiles)
)
AND NOT EXISTS (
    SELECT 1
    FROM import_records
    WHERE import_job_id = import_jobs.id
      AND target_profile_id IS NOT NULL
      AND target_profile_id <> ''
      AND target_profile_id NOT IN (SELECT allowed_id FROM authorized_profiles)
)
ORDER BY created_at DESC, id DESC
LIMIT ? OFFSET ?;

-- name: UpdateImportJob :one
UPDATE import_jobs
SET date_order = ?,
    status = ?,
    counts_json = ?,
    error_message = ?,
    completed_at = ?
WHERE id = ?
RETURNING *;

-- name: GetImportRecord :one
SELECT *
FROM import_records
WHERE id = ?;

-- name: ListImportRecordsByJobAndStatus :many
SELECT *
FROM import_records
WHERE import_job_id = ? AND match_status = ?
ORDER BY created_at ASC, id ASC;

-- name: UpdateImportRecord :one
UPDATE import_records
SET target_profile_id = ?,
    source_key = ?,
    sanitized_payload_json = ?,
    match_status = ?,
    matched_title_id = ?,
    matched_episode_id = ?,
    resolved_at = ?
WHERE id = ?
RETURNING *;

-- name: FindWatchEventByExternalKey :one
SELECT id, voided_at, superseded_by_id
FROM watch_events
WHERE profile_id = ?
  AND provider_id = ?
  AND source = ?
  AND external_event_key = ?
LIMIT 1;

-- name: FindWatchEventByExternalKeyNullProvider :one
SELECT id, voided_at, superseded_by_id
FROM watch_events
WHERE profile_id = ?
  AND provider_id IS NULL
  AND source = ?
  AND external_event_key = ?
LIMIT 1;

-- name: CreateImportedWatchEvent :one
INSERT INTO watch_events (
    id,
    profile_id,
    title_id,
    episode_id,
    provider_id,
    import_record_id,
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
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListAllMediaTitleAliases :many
SELECT
    mta.title_id,
    mta.alias,
    mta.normalized_alias,
    mta.language_tag,
    mt.type AS title_type,
    mt.title AS title_name,
    mt.tmdb_id,
    mt.runtime_minutes,
    mt.episodes_fetched_at
FROM media_title_aliases mta
JOIN media_titles mt ON mt.id = mta.title_id
ORDER BY length(mta.normalized_alias) DESC, mt.id ASC;
