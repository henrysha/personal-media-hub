-- Phase 3 browser-sync relational schema (5 new tables, bringing total to 23 tables)
-- per Design Doc v0.2 Section 5 & Section 8.1:
--   connections, provider_profiles, sync_runs, playback_snapshots, provider_watchlist_items.
-- Also adds Phase 3 FK columns (provider_profile_id, sync_run_id) and relaxed CHECK constraints
-- on import_records and watch_events.

-- 19. connections
CREATE TABLE connections (
    id TEXT PRIMARY KEY,
    provider_id TEXT NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    adapter TEXT NOT NULL CHECK (adapter IN ('aside', 'playwright', 'remote_push')),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    browser_profile_ref TEXT NOT NULL DEFAULT '',
    lease_owner TEXT,
    lease_token INTEGER NOT NULL DEFAULT 0 CHECK (lease_token >= 0),
    lease_expires_at TEXT,
    last_success_at TEXT,
    health_state TEXT NOT NULL DEFAULT 'unknown' CHECK (
        health_state IN ('unknown', 'healthy', 'degraded', 'auth_required', 'circuit_open', 'error')
    ),
    health_detail TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_connections_provider_id
    ON connections(provider_id);
CREATE INDEX idx_connections_enabled_health
    ON connections(enabled, health_state);

-- 20. provider_profiles
CREATE TABLE provider_profiles (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    external_profile_key TEXT NOT NULL,
    display_name TEXT NOT NULL,
    profile_id TEXT REFERENCES profiles(id) ON DELETE SET NULL,
    is_kids INTEGER NOT NULL DEFAULT 0 CHECK (is_kids IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE (connection_id, external_profile_key)
);

CREATE INDEX idx_provider_profiles_connection_id
    ON provider_profiles(connection_id);
CREATE INDEX idx_provider_profiles_profile_id
    ON provider_profiles(profile_id)
    WHERE profile_id IS NOT NULL;

-- 21. sync_runs
CREATE TABLE sync_runs (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
    lease_token INTEGER NOT NULL CHECK (lease_token >= 1),
    capability TEXT NOT NULL CHECK (capability IN ('history', 'watchlist', 'progress', 'billing')),
    started_at TEXT NOT NULL,
    finished_at TEXT,
    status TEXT NOT NULL DEFAULT 'running' CHECK (
        status IN ('running', 'complete', 'partial', 'auth_required', 'unsupported', 'failed', 'fenced')
    ),
    checkpoint_cursor TEXT,
    counts_json TEXT NOT NULL DEFAULT '{}',
    warnings_json TEXT NOT NULL DEFAULT '[]',
    sanitized_error TEXT
);

CREATE INDEX idx_sync_runs_connection_started
    ON sync_runs(connection_id, started_at DESC);
CREATE INDEX idx_sync_runs_connection_lease
    ON sync_runs(connection_id, lease_token);

-- 22. playback_snapshots
CREATE TABLE playback_snapshots (
    id TEXT PRIMARY KEY,
    profile_id TEXT REFERENCES profiles(id) ON DELETE CASCADE,
    provider_profile_id TEXT REFERENCES provider_profiles(id) ON DELETE CASCADE,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    episode_id TEXT REFERENCES episodes(id) ON DELETE CASCADE,
    provider_id TEXT NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    progress_seconds INTEGER CHECK (progress_seconds IS NULL OR progress_seconds >= 0),
    duration_seconds INTEGER CHECK (duration_seconds IS NULL OR duration_seconds >= 0),
    observed_at TEXT NOT NULL,
    CHECK (profile_id IS NOT NULL OR provider_profile_id IS NOT NULL)
);

CREATE INDEX idx_playback_snapshots_profile_title
    ON playback_snapshots(profile_id, title_id)
    WHERE profile_id IS NOT NULL;
CREATE INDEX idx_playback_snapshots_provider_profile_title
    ON playback_snapshots(provider_profile_id, title_id, episode_id)
    WHERE provider_profile_id IS NOT NULL;
CREATE INDEX idx_playback_snapshots_observed_at
    ON playback_snapshots(observed_at DESC);

-- 23. provider_watchlist_items
CREATE TABLE provider_watchlist_items (
    id TEXT PRIMARY KEY,
    provider_profile_id TEXT NOT NULL REFERENCES provider_profiles(id) ON DELETE CASCADE,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    external_item_key TEXT,
    first_seen_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    removed_at TEXT,
    last_sync_run_id TEXT REFERENCES sync_runs(id) ON DELETE SET NULL,
    UNIQUE (provider_profile_id, title_id)
);

CREATE INDEX idx_provider_watchlist_items_title_id
    ON provider_watchlist_items(title_id);
CREATE INDEX idx_provider_watchlist_items_active
    ON provider_watchlist_items(provider_profile_id)
    WHERE removed_at IS NULL;
CREATE INDEX idx_provider_watchlist_items_last_sync_run_id
    ON provider_watchlist_items(last_sync_run_id)
    WHERE last_sync_run_id IS NOT NULL;

-- Rebuild import_records and watch_events to add Phase 3 FK columns
-- (sync_run_id, provider_profile_id) and relax CHECK constraints while preserving
-- all existing Phase 1-2 rows under PRAGMA foreign_keys = ON.
PRAGMA defer_foreign_keys = ON;

CREATE TABLE import_records_new (
    id TEXT PRIMARY KEY,
    import_job_id TEXT REFERENCES import_jobs(id) ON DELETE CASCADE,
    sync_run_id TEXT REFERENCES sync_runs(id) ON DELETE CASCADE,
    target_profile_id TEXT REFERENCES profiles(id) ON DELETE SET NULL,
    provider_profile_id TEXT REFERENCES provider_profiles(id) ON DELETE SET NULL,
    source_key TEXT NOT NULL,
    sanitized_payload_json TEXT NOT NULL DEFAULT '{}',
    payload_sha256 TEXT NOT NULL,
    match_status TEXT NOT NULL DEFAULT 'pending' CHECK (
        match_status IN ('pending', 'matched', 'needs_review', 'skipped', 'failed')
    ),
    matched_title_id TEXT REFERENCES media_titles(id) ON DELETE SET NULL,
    matched_episode_id TEXT REFERENCES episodes(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    resolved_at TEXT,
    CHECK (
        (import_job_id IS NOT NULL AND sync_run_id IS NULL)
        OR (import_job_id IS NULL AND sync_run_id IS NOT NULL)
    )
);

INSERT INTO import_records_new (
    id,
    import_job_id,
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
SELECT
    id,
    import_job_id,
    NULL,
    target_profile_id,
    NULL,
    source_key,
    sanitized_payload_json,
    payload_sha256,
    match_status,
    matched_title_id,
    matched_episode_id,
    created_at,
    resolved_at
FROM import_records;

CREATE TABLE watch_events_new (
    id TEXT PRIMARY KEY,
    profile_id TEXT REFERENCES profiles(id) ON DELETE CASCADE,
    provider_profile_id TEXT REFERENCES provider_profiles(id) ON DELETE CASCADE,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    episode_id TEXT REFERENCES episodes(id) ON DELETE CASCADE,
    provider_id TEXT REFERENCES providers(id) ON DELETE SET NULL,
    import_record_id TEXT REFERENCES import_records_new(id) ON DELETE SET NULL,
    sync_run_id TEXT REFERENCES sync_runs(id) ON DELETE SET NULL,
    source TEXT NOT NULL,
    external_event_key TEXT,
    watched_date TEXT NOT NULL CHECK (length(watched_date) = 10),
    watched_at TEXT,
    progress_seconds INTEGER CHECK (progress_seconds IS NULL OR progress_seconds >= 0),
    completion_state TEXT NOT NULL DEFAULT 'completed'
        CHECK (completion_state IN ('completed', 'in_progress', 'started')),
    superseded_by_id TEXT REFERENCES watch_events_new(id) ON DELETE SET NULL,
    voided_at TEXT,
    created_at TEXT NOT NULL,
    CHECK (profile_id IS NOT NULL OR provider_profile_id IS NOT NULL)
);

INSERT INTO watch_events_new (
    id,
    profile_id,
    provider_profile_id,
    title_id,
    episode_id,
    provider_id,
    import_record_id,
    sync_run_id,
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
SELECT
    id,
    profile_id,
    NULL,
    title_id,
    episode_id,
    provider_id,
    import_record_id,
    NULL,
    source,
    external_event_key,
    watched_date,
    watched_at,
    progress_seconds,
    completion_state,
    superseded_by_id,
    voided_at,
    created_at
FROM watch_events;

DROP TABLE watch_events;
DROP TABLE import_records;

ALTER TABLE import_records_new RENAME TO import_records;
ALTER TABLE watch_events_new RENAME TO watch_events;

CREATE INDEX idx_import_records_import_job_id
    ON import_records(import_job_id)
    WHERE import_job_id IS NOT NULL;
CREATE INDEX idx_import_records_sync_run_id
    ON import_records(sync_run_id)
    WHERE sync_run_id IS NOT NULL;
CREATE INDEX idx_import_records_provider_profile_id
    ON import_records(provider_profile_id)
    WHERE provider_profile_id IS NOT NULL;
CREATE INDEX idx_import_records_match_status
    ON import_records(match_status);

CREATE UNIQUE INDEX idx_watch_events_profile_provider_external_key
    ON watch_events(profile_id, provider_id, source, external_event_key)
    WHERE profile_id IS NOT NULL AND provider_id IS NOT NULL AND external_event_key IS NOT NULL;

CREATE UNIQUE INDEX idx_watch_events_profile_null_provider_external_key
    ON watch_events(profile_id, source, external_event_key)
    WHERE profile_id IS NOT NULL AND provider_id IS NULL AND external_event_key IS NOT NULL;

CREATE UNIQUE INDEX idx_watch_events_provider_profile_external_key
    ON watch_events(provider_profile_id, provider_id, source, external_event_key)
    WHERE profile_id IS NULL AND provider_profile_id IS NOT NULL AND provider_id IS NOT NULL AND external_event_key IS NOT NULL;

CREATE UNIQUE INDEX idx_watch_events_provider_profile_null_provider_external_key
    ON watch_events(provider_profile_id, source, external_event_key)
    WHERE profile_id IS NULL AND provider_profile_id IS NOT NULL AND provider_id IS NULL AND external_event_key IS NOT NULL;

CREATE INDEX idx_watch_events_profile_watched_date
    ON watch_events(profile_id, watched_date DESC);
CREATE INDEX idx_watch_events_provider_profile_watched_date
    ON watch_events(provider_profile_id, watched_date DESC)
    WHERE provider_profile_id IS NOT NULL;
CREATE INDEX idx_watch_events_title_episode
    ON watch_events(title_id, episode_id);
CREATE INDEX idx_watch_events_superseded_by_id
    ON watch_events(superseded_by_id)
    WHERE superseded_by_id IS NOT NULL;
CREATE INDEX idx_watch_events_import_record_id
    ON watch_events(import_record_id)
    WHERE import_record_id IS NOT NULL;
CREATE INDEX idx_watch_events_sync_run_id
    ON watch_events(sync_run_id)
    WHERE sync_run_id IS NOT NULL;
