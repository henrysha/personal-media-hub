-- Phase 1 core relational schema (13 tables) per Design Doc Section 5.
-- Phase 2 tables (subscriptions, imports) and Phase 3 sync tables
-- (connections, provider_profiles, sync_runs, playback_snapshots,
-- provider_watchlist_items) are added in later sequential migrations.

-- 1. profiles
CREATE TABLE profiles (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL CHECK (kind IN ('individual', 'household')),
    pin_hash TEXT,
    preferences_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

-- 2. sessions
CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    active_profile_id TEXT REFERENCES profiles(id) ON DELETE SET NULL,
    unlocked_profiles_json TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    ip_addr TEXT NOT NULL DEFAULT ''
);

CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);
CREATE INDEX idx_sessions_active_profile_id ON sessions(active_profile_id);

-- 3. profile_members
CREATE TABLE profile_members (
    household_profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    member_profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    PRIMARY KEY (household_profile_id, member_profile_id),
    CHECK (household_profile_id <> member_profile_id)
);

CREATE INDEX idx_profile_members_member_profile_id ON profile_members(member_profile_id);

-- 4. media_titles
CREATE TABLE media_titles (
    id TEXT PRIMARY KEY,
    type TEXT NOT NULL CHECK (type IN ('movie', 'tv')),
    tmdb_id INTEGER,
    title TEXT NOT NULL,
    original_title TEXT NOT NULL DEFAULT '',
    original_language TEXT NOT NULL DEFAULT '',
    release_year INTEGER,
    runtime_minutes INTEGER,
    series_status TEXT,
    season_count INTEGER,
    poster_local_path TEXT,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    fetched_at TEXT NOT NULL,
    episodes_fetched_at TEXT
);

CREATE UNIQUE INDEX idx_media_titles_type_tmdb_id
    ON media_titles(type, tmdb_id)
    WHERE tmdb_id IS NOT NULL;

-- 5. media_title_aliases
CREATE TABLE media_title_aliases (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    alias TEXT NOT NULL,
    normalized_alias TEXT NOT NULL,
    language_tag TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'manual',
    UNIQUE (title_id, normalized_alias)
);

CREATE INDEX idx_media_title_aliases_normalized_alias
    ON media_title_aliases(normalized_alias);
CREATE INDEX idx_media_title_aliases_title_id
    ON media_title_aliases(title_id);

-- 6. episodes
CREATE TABLE episodes (
    id TEXT PRIMARY KEY,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    tmdb_episode_id INTEGER UNIQUE,
    season_number INTEGER NOT NULL CHECK (season_number >= 0),
    episode_number INTEGER NOT NULL CHECK (episode_number >= 0),
    name TEXT NOT NULL DEFAULT '',
    air_date TEXT,
    runtime_seconds INTEGER CHECK (runtime_seconds IS NULL OR runtime_seconds >= 0),
    UNIQUE (title_id, season_number, episode_number)
);

CREATE INDEX idx_episodes_title_id ON episodes(title_id);

-- 7. external_ids
CREATE TABLE external_ids (
    id TEXT PRIMARY KEY,
    namespace TEXT NOT NULL,
    external_id TEXT NOT NULL,
    entity_type TEXT NOT NULL CHECK (entity_type IN ('title', 'episode')),
    title_id TEXT REFERENCES media_titles(id) ON DELETE CASCADE,
    episode_id TEXT REFERENCES episodes(id) ON DELETE CASCADE,
    confidence REAL NOT NULL DEFAULT 1.0 CHECK (confidence >= 0.0 AND confidence <= 1.0),
    CHECK (
        (entity_type = 'title' AND title_id IS NOT NULL AND episode_id IS NULL)
        OR (entity_type = 'episode' AND episode_id IS NOT NULL AND title_id IS NULL)
    ),
    UNIQUE (namespace, entity_type, external_id)
);

CREATE INDEX idx_external_ids_title_id ON external_ids(title_id) WHERE title_id IS NOT NULL;
CREATE INDEX idx_external_ids_episode_id ON external_ids(episode_id) WHERE episode_id IS NOT NULL;

-- 8. library_entries
CREATE TABLE library_entries (
    profile_id TEXT NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    watchlist INTEGER NOT NULL DEFAULT 0 CHECK (watchlist IN (0, 1)),
    favorite INTEGER NOT NULL DEFAULT 0 CHECK (favorite IN (0, 1)),
    status_override TEXT CHECK (
        status_override IS NULL
        OR status_override IN ('want_to_watch', 'watching', 'caught_up', 'completed', 'paused', 'dropped')
    ),
    rating INTEGER CHECK (rating IS NULL OR (rating >= 1 AND rating <= 10)),
    notes TEXT NOT NULL DEFAULT '',
    dismissed_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (profile_id, title_id)
);

CREATE INDEX idx_library_entries_title_id ON library_entries(title_id);

-- 9. providers
CREATE TABLE providers (
    id TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    home_url TEXT NOT NULL CHECK (home_url LIKE 'https://%'),
    account_url TEXT CHECK (account_url IS NULL OR account_url LIKE 'https://%'),
    is_active INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1))
);

-- 10. provider_tmdb_mappings
CREATE TABLE provider_tmdb_mappings (
    provider_id TEXT NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    region TEXT NOT NULL,
    tmdb_provider_id INTEGER NOT NULL,
    tier_kind TEXT NOT NULL CHECK (tier_kind IN ('standard', 'ads', 'addon_channel')),
    include_by_default INTEGER NOT NULL DEFAULT 1 CHECK (include_by_default IN (0, 1)),
    PRIMARY KEY (provider_id, region, tmdb_provider_id)
);

-- 11. availability
CREATE TABLE availability (
    id TEXT PRIMARY KEY,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    provider_id TEXT NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    tmdb_provider_id INTEGER NOT NULL,
    region TEXT NOT NULL,
    offer_type TEXT NOT NULL CHECK (offer_type IN ('flatrate', 'ads', 'free', 'rent', 'buy')),
    source_link TEXT CHECK (source_link IS NULL OR source_link LIKE 'https://%'),
    observed_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    UNIQUE (title_id, provider_id, tmdb_provider_id, region, offer_type)
);

CREATE INDEX idx_availability_region_offer_expires
    ON availability(region, offer_type, expires_at);
CREATE INDEX idx_availability_provider_id ON availability(provider_id);

-- 12. watch_events
-- Phase 1 requires profile_id to be non-null; Phase 3 adds provider_profile_id
-- and relaxes the CHECK to (profile_id IS NOT NULL OR provider_profile_id IS NOT NULL).
CREATE TABLE watch_events (
    id TEXT PRIMARY KEY,
    profile_id TEXT REFERENCES profiles(id) ON DELETE CASCADE,
    title_id TEXT NOT NULL REFERENCES media_titles(id) ON DELETE CASCADE,
    episode_id TEXT REFERENCES episodes(id) ON DELETE CASCADE,
    provider_id TEXT REFERENCES providers(id) ON DELETE SET NULL,
    source TEXT NOT NULL,
    external_event_key TEXT,
    watched_date TEXT NOT NULL CHECK (length(watched_date) = 10),
    watched_at TEXT,
    progress_seconds INTEGER CHECK (progress_seconds IS NULL OR progress_seconds >= 0),
    completion_state TEXT NOT NULL DEFAULT 'completed'
        CHECK (completion_state IN ('completed', 'in_progress', 'started')),
    superseded_by_id TEXT REFERENCES watch_events(id) ON DELETE SET NULL,
    voided_at TEXT,
    created_at TEXT NOT NULL,
    CHECK (profile_id IS NOT NULL)
);

CREATE UNIQUE INDEX idx_watch_events_profile_provider_external_key
    ON watch_events(profile_id, provider_id, source, external_event_key)
    WHERE profile_id IS NOT NULL AND provider_id IS NOT NULL AND external_event_key IS NOT NULL;

CREATE UNIQUE INDEX idx_watch_events_profile_null_provider_external_key
    ON watch_events(profile_id, source, external_event_key)
    WHERE profile_id IS NOT NULL AND provider_id IS NULL AND external_event_key IS NOT NULL;

CREATE INDEX idx_watch_events_profile_watched_date
    ON watch_events(profile_id, watched_date DESC);
CREATE INDEX idx_watch_events_title_episode
    ON watch_events(title_id, episode_id);
CREATE INDEX idx_watch_events_superseded_by_id
    ON watch_events(superseded_by_id)
    WHERE superseded_by_id IS NOT NULL;

-- 13. settings
CREATE TABLE settings (
    key TEXT PRIMARY KEY,
    value_json TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
