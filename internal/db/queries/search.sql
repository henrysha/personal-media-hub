-- name: SearchMediaTitlesFTS :many
SELECT
    mt.id,
    mt.type,
    mt.tmdb_id,
    mt.title,
    mt.original_title,
    mt.original_language,
    mt.release_year,
    mt.runtime_minutes,
    mt.series_status,
    mt.season_count,
    mt.poster_local_path,
    mt.metadata_json,
    mt.fetched_at,
    mt.episodes_fetched_at,
    mta.alias AS matched_alias,
    CAST(bm25(media_search_fts) AS REAL) AS fts_rank
FROM media_search_fts
INNER JOIN media_title_aliases mta ON mta.id = media_search_fts.rowid
INNER JOIN media_titles mt ON mt.id = mta.title_id
WHERE media_search_fts.normalized_alias MATCH sqlc.arg(fts_query)
ORDER BY bm25(media_search_fts) ASC, mt.title ASC
LIMIT sqlc.arg(limit_count);

-- name: SearchMediaTitlesPrefix :many
SELECT
    mt.id,
    mt.type,
    mt.tmdb_id,
    mt.title,
    mt.original_title,
    mt.original_language,
    mt.release_year,
    mt.runtime_minutes,
    mt.series_status,
    mt.season_count,
    mt.poster_local_path,
    mt.metadata_json,
    mt.fetched_at,
    mt.episodes_fetched_at,
    CAST(MIN(mta.alias) AS TEXT) AS matched_alias,
    CAST(MIN(CASE WHEN mta.normalized_alias = sqlc.arg(prefix_start) THEN 0 ELSE 1 END) AS INTEGER) AS exact_rank
FROM media_title_aliases mta
INNER JOIN media_titles mt ON mt.id = mta.title_id
WHERE mta.normalized_alias >= sqlc.arg(prefix_start)
  AND mta.normalized_alias < sqlc.arg(prefix_end)
GROUP BY mt.id
ORDER BY exact_rank ASC, LENGTH(MIN(mta.normalized_alias)) ASC, mt.title ASC
LIMIT sqlc.arg(limit_count);
