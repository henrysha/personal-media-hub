-- name: CreateSubscription :one
INSERT INTO subscriptions (
    id,
    name,
    billing_interval,
    interval_months,
    started_on,
    ended_on,
    next_renewal_on,
    status,
    must_keep,
    commitment_until,
    notes,
    plan_tier,
    created_at,
    updated_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetSubscription :one
SELECT *
FROM subscriptions
WHERE id = ?;

-- name: ListSubscriptions :many
SELECT *
FROM subscriptions
ORDER BY
    CASE status
        WHEN 'active' THEN 0
        WHEN 'paused' THEN 1
        WHEN 'canceled' THEN 2
        ELSE 3
    END ASC,
    name ASC,
    id ASC;

-- name: UpdateSubscription :one
UPDATE subscriptions
SET name = ?,
    billing_interval = ?,
    interval_months = ?,
    started_on = ?,
    ended_on = ?,
    next_renewal_on = ?,
    status = ?,
    must_keep = ?,
    commitment_until = ?,
    notes = ?,
    plan_tier = ?,
    updated_at = ?
WHERE id = ?
RETURNING *;

-- name: DeleteSubscription :exec
DELETE FROM subscriptions
WHERE id = ?;

-- name: CreateSubscriptionPricePeriod :one
INSERT INTO subscription_price_periods (
    id,
    subscription_id,
    currency,
    amount_minor,
    reporting_fx_rate,
    effective_from,
    effective_to,
    created_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListSubscriptionPricePeriods :many
SELECT *
FROM subscription_price_periods
WHERE subscription_id = ?
ORDER BY effective_from ASC, id ASC;

-- name: ListAllSubscriptionPricePeriods :many
SELECT *
FROM subscription_price_periods
ORDER BY subscription_id ASC, effective_from ASC, id ASC;

-- name: CloseSubscriptionPricePeriod :one
UPDATE subscription_price_periods
SET effective_to = ?
WHERE id = ?
RETURNING *;

-- name: UpsertSubscriptionEntitlement :one
INSERT INTO subscription_entitlements (
    subscription_id,
    provider_id,
    plan_tier,
    cost_weight
)
VALUES (?, ?, ?, ?)
ON CONFLICT(subscription_id, provider_id) DO UPDATE SET
    plan_tier = excluded.plan_tier,
    cost_weight = excluded.cost_weight
RETURNING *;

-- name: ListSubscriptionEntitlements :many
SELECT *
FROM subscription_entitlements
WHERE subscription_id = ?
ORDER BY provider_id ASC;

-- name: ListAllSubscriptionEntitlements :many
SELECT *
FROM subscription_entitlements
ORDER BY subscription_id ASC, provider_id ASC;

-- name: DeleteSubscriptionEntitlementsBySubscription :exec
DELETE FROM subscription_entitlements
WHERE subscription_id = ?;

-- name: GetProvider :one
SELECT *
FROM providers
WHERE id = ?;

-- name: ListAllProviderTMDBMappings :many
SELECT *
FROM provider_tmdb_mappings
ORDER BY provider_id ASC, region ASC, tmdb_provider_id ASC;

-- name: CreateImportJob :one
INSERT INTO import_jobs (
    id,
    profile_id,
    format,
    source_sha256,
    date_order,
    status,
    counts_json,
    error_message,
    created_at,
    completed_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: GetImportJob :one
SELECT *
FROM import_jobs
WHERE id = ?;

-- name: CreateImportRecord :one
INSERT INTO import_records (
    id,
    import_job_id,
    target_profile_id,
    source_key,
    sanitized_payload_json,
    payload_sha256,
    match_status,
    matched_title_id,
    matched_episode_id,
    created_at,
    resolved_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: ListImportRecordsByJob :many
SELECT *
FROM import_records
WHERE import_job_id = ?
ORDER BY created_at ASC, id ASC;

-- name: ListActiveWatchEventsForAnalytics :many
SELECT
    w.id,
    w.profile_id,
    w.title_id,
    w.episode_id,
    w.provider_id,
    w.watched_date,
    w.progress_seconds,
    w.completion_state,
    t.type AS title_type,
    t.runtime_minutes AS title_runtime_minutes,
    e.runtime_seconds AS episode_runtime_seconds
FROM watch_events w
JOIN media_titles t ON t.id = w.title_id
LEFT JOIN episodes e ON e.id = w.episode_id
WHERE w.superseded_by_id IS NULL
  AND w.voided_at IS NULL
  AND w.watched_date >= ?
  AND w.watched_date <= ?
ORDER BY w.watched_date ASC, w.id ASC;

-- name: ListDesiredLibraryTitles :many
SELECT
    le.profile_id,
    le.title_id,
    le.watchlist,
    le.status_override,
    le.dismissed_at,
    t.title AS title_name,
    t.type AS title_type
FROM library_entries le
JOIN media_titles t ON t.id = le.title_id
WHERE le.dismissed_at IS NULL
  AND (
      le.watchlist = 1
      OR le.status_override IN ('want_to_watch', 'watching')
  )
ORDER BY le.title_id ASC, le.profile_id ASC;

-- name: ListSubscriptionAvailabilityForRegion :many
SELECT
    a.title_id,
    CAST(COALESCE(m.provider_id, a.provider_id) AS TEXT) AS provider_id,
    a.tmdb_provider_id,
    a.offer_type,
    a.observed_at,
    a.expires_at
FROM availability a
LEFT JOIN provider_tmdb_mappings m
  ON m.region = a.region
 AND m.tmdb_provider_id = a.tmdb_provider_id
 AND (
      m.provider_id = a.provider_id
      OR a.provider_id = 'tmdb-' || CAST(m.tmdb_provider_id AS TEXT)
 )
WHERE a.region = ?
  AND a.offer_type IN ('flatrate', 'ads')
  AND (m.include_by_default IS NULL OR m.include_by_default = 1)
ORDER BY a.title_id ASC, CAST(COALESCE(m.provider_id, a.provider_id) AS TEXT) ASC;
