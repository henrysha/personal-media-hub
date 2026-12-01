-- name: UpsertMediaTitle :one
INSERT INTO media_titles (
    id,
    type,
    tmdb_id,
    title,
    original_title,
    original_language,
    release_year,
    runtime_minutes,
    series_status,
    season_count,
    poster_local_path,
    metadata_json,
    fetched_at,
    episodes_fetched_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    tmdb_id = excluded.tmdb_id,
    title = excluded.title,
    original_title = excluded.original_title,
    original_language = excluded.original_language,
    release_year = excluded.release_year,
    runtime_minutes = excluded.runtime_minutes,
    series_status = excluded.series_status,
    season_count = excluded.season_count,
    poster_local_path = excluded.poster_local_path,
    metadata_json = excluded.metadata_json,
    fetched_at = excluded.fetched_at,
    episodes_fetched_at = excluded.episodes_fetched_at
RETURNING *;

-- name: GetMediaTitle :one
SELECT *
FROM media_titles
WHERE id = ?;

-- name: GetMediaTitleByTMDB :one
SELECT *
FROM media_titles
WHERE type = ? AND tmdb_id = ?;

-- name: DeleteMediaTitle :exec
DELETE FROM media_titles
WHERE id = ?;

-- name: UpsertMediaTitleAlias :one
INSERT INTO media_title_aliases (title_id, alias, normalized_alias, language_tag, source)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(title_id, normalized_alias) DO UPDATE SET
    alias = excluded.alias,
    language_tag = excluded.language_tag,
    source = excluded.source
RETURNING *;

-- name: UpdateMediaTitleAlias :one
UPDATE media_title_aliases
SET alias = ?,
    normalized_alias = ?,
    language_tag = ?,
    source = ?
WHERE id = ?
RETURNING *;

-- name: DeleteMediaTitleAlias :exec
DELETE FROM media_title_aliases
WHERE id = ?;

-- name: ListAliasesByTitle :many
SELECT *
FROM media_title_aliases
WHERE title_id = ?
ORDER BY id ASC;

-- name: UpsertEpisode :one
INSERT INTO episodes (
    id,
    title_id,
    tmdb_episode_id,
    season_number,
    episode_number,
    name,
    air_date,
    runtime_seconds
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(title_id, season_number, episode_number) DO UPDATE SET
    tmdb_episode_id = excluded.tmdb_episode_id,
    name = excluded.name,
    air_date = excluded.air_date,
    runtime_seconds = excluded.runtime_seconds
RETURNING *;

-- name: ListEpisodesByTitle :many
SELECT *
FROM episodes
WHERE title_id = ?
ORDER BY season_number ASC, episode_number ASC;

-- name: UpsertExternalID :one
INSERT INTO external_ids (
    id,
    namespace,
    external_id,
    entity_type,
    title_id,
    episode_id,
    confidence
)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(namespace, entity_type, external_id) DO UPDATE SET
    title_id = excluded.title_id,
    episode_id = excluded.episode_id,
    confidence = excluded.confidence
RETURNING *;

-- name: GetExternalID :one
SELECT *
FROM external_ids
WHERE namespace = ? AND entity_type = ? AND external_id = ?;

-- name: UpsertProvider :one
INSERT INTO providers (id, display_name, home_url, account_url, is_active)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    display_name = excluded.display_name,
    home_url = excluded.home_url,
    account_url = excluded.account_url,
    is_active = excluded.is_active
RETURNING *;

-- name: ListProviders :many
SELECT *
FROM providers
ORDER BY display_name ASC;

-- name: UpsertProviderTMDBMapping :one
INSERT INTO provider_tmdb_mappings (
    provider_id,
    region,
    tmdb_provider_id,
    tier_kind,
    include_by_default
)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(provider_id, region, tmdb_provider_id) DO UPDATE SET
    tier_kind = excluded.tier_kind,
    include_by_default = excluded.include_by_default
RETURNING *;

-- name: ListProviderTMDBMappings :many
SELECT *
FROM provider_tmdb_mappings
WHERE region = ?
ORDER BY provider_id ASC, tmdb_provider_id ASC;

-- name: UpsertAvailability :one
INSERT INTO availability (
    id,
    title_id,
    provider_id,
    tmdb_provider_id,
    region,
    offer_type,
    source_link,
    observed_at,
    expires_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(title_id, provider_id, tmdb_provider_id, region, offer_type) DO UPDATE SET
    source_link = excluded.source_link,
    observed_at = excluded.observed_at,
    expires_at = excluded.expires_at
RETURNING *;

-- name: ListAvailabilityByTitle :many
SELECT *
FROM availability
WHERE title_id = ? AND region = ?
ORDER BY provider_id ASC, offer_type ASC;

-- name: DeleteAvailabilityByTitleRegion :exec
DELETE FROM availability
WHERE title_id = ? AND region = ?;

-- name: UpdateMediaTitleEpisodesFetchedAt :one
UPDATE media_titles
SET series_status = ?,
    season_count = ?,
    episodes_fetched_at = ?
WHERE id = ?
RETURNING *;

-- name: UpdateMediaTitlePosterPath :exec
UPDATE media_titles
SET poster_local_path = ?
WHERE id = ?;

-- name: ListMediaTitles :many
SELECT *
FROM media_titles
ORDER BY fetched_at DESC, id ASC;

-- name: ListAvailabilityByRegion :many
SELECT *
FROM availability
WHERE region = ?
ORDER BY title_id ASC, provider_id ASC, offer_type ASC;

-- name: CountRegularEpisodesByTitle :many
SELECT title_id, COUNT(*) AS regular_episode_count
FROM episodes
WHERE season_number > 0
GROUP BY title_id;
