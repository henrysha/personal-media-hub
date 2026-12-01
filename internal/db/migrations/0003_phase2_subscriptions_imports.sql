-- Phase 2 core relational schema (5 new tables, bringing total to 18 Phase 1-2 tables)
-- per Design Doc v0.2 Section 5:
--   subscriptions, subscription_price_periods, subscription_entitlements,
--   import_jobs, import_records.
-- Also adds the nullable import_record_id foreign key on watch_events.

-- 14. subscriptions
CREATE TABLE subscriptions (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    billing_interval TEXT NOT NULL CHECK (
        billing_interval IN ('monthly', 'quarterly', 'annual', 'weekly', 'custom_months')
    ),
    interval_months INTEGER NOT NULL DEFAULT 1 CHECK (interval_months >= 1),
    started_on TEXT NOT NULL CHECK (length(started_on) = 10),
    ended_on TEXT CHECK (ended_on IS NULL OR (length(ended_on) = 10 AND ended_on >= started_on)),
    next_renewal_on TEXT CHECK (next_renewal_on IS NULL OR length(next_renewal_on) = 10),
    status TEXT NOT NULL DEFAULT 'active' CHECK (
        status IN ('active', 'paused', 'canceled', 'expired')
    ),
    must_keep INTEGER NOT NULL DEFAULT 0 CHECK (must_keep IN (0, 1)),
    commitment_until TEXT CHECK (commitment_until IS NULL OR length(commitment_until) = 10),
    notes TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX idx_subscriptions_status_renewal
    ON subscriptions(status, next_renewal_on);

-- 15. subscription_price_periods
CREATE TABLE subscription_price_periods (
    id TEXT PRIMARY KEY,
    subscription_id TEXT NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
    currency TEXT NOT NULL CHECK (length(currency) = 3),
    amount_minor INTEGER NOT NULL CHECK (amount_minor >= 0),
    reporting_fx_rate REAL NOT NULL DEFAULT 1.0 CHECK (reporting_fx_rate > 0.0),
    effective_from TEXT NOT NULL CHECK (length(effective_from) = 10),
    effective_to TEXT CHECK (
        effective_to IS NULL OR (length(effective_to) = 10 AND effective_to >= effective_from)
    ),
    created_at TEXT NOT NULL
);

CREATE INDEX idx_subscription_price_periods_sub_from
    ON subscription_price_periods(subscription_id, effective_from);

-- At most one open-ended (current/future) price period per subscription.
CREATE UNIQUE INDEX idx_subscription_price_periods_sub_open
    ON subscription_price_periods(subscription_id)
    WHERE effective_to IS NULL;

-- 16. subscription_entitlements
CREATE TABLE subscription_entitlements (
    subscription_id TEXT NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
    provider_id TEXT NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    plan_tier TEXT,
    cost_weight REAL NOT NULL DEFAULT 1.0 CHECK (cost_weight > 0.0),
    PRIMARY KEY (subscription_id, provider_id)
);

CREATE INDEX idx_subscription_entitlements_provider_id
    ON subscription_entitlements(provider_id);

-- 17. import_jobs
CREATE TABLE import_jobs (
    id TEXT PRIMARY KEY,
    profile_id TEXT REFERENCES profiles(id) ON DELETE SET NULL,
    format TEXT NOT NULL CHECK (format IN ('netflix_csv_basic', 'netflix_csv_gdpr', 'generic_json')),
    source_sha256 TEXT NOT NULL,
    date_order TEXT CHECK (date_order IS NULL OR date_order IN ('MDY', 'DMY', 'YMD')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (
        status IN ('pending', 'pending_confirmation', 'processing', 'completed', 'failed')
    ),
    counts_json TEXT NOT NULL DEFAULT '{}',
    error_message TEXT,
    created_at TEXT NOT NULL,
    completed_at TEXT
);

CREATE INDEX idx_import_jobs_profile_created
    ON import_jobs(profile_id, created_at DESC);

-- 18. import_records
-- Phase 2 requires import_job_id to be non-null; Phase 3 adds sync_run_id and
-- provider_profile_id and relaxes the CHECK to
-- ((import_job_id IS NOT NULL AND sync_run_id IS NULL) OR (import_job_id IS NULL AND sync_run_id IS NOT NULL)).
CREATE TABLE import_records (
    id TEXT PRIMARY KEY,
    import_job_id TEXT NOT NULL REFERENCES import_jobs(id) ON DELETE CASCADE,
    target_profile_id TEXT REFERENCES profiles(id) ON DELETE SET NULL,
    source_key TEXT NOT NULL,
    sanitized_payload_json TEXT NOT NULL DEFAULT '{}',
    payload_sha256 TEXT NOT NULL,
    match_status TEXT NOT NULL DEFAULT 'pending' CHECK (
        match_status IN ('pending', 'matched', 'needs_review', 'skipped', 'failed')
    ),
    matched_title_id TEXT REFERENCES media_titles(id) ON DELETE SET NULL,
    matched_episode_id TEXT REFERENCES episodes(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    resolved_at TEXT
);

CREATE INDEX idx_import_records_import_job_id
    ON import_records(import_job_id);
CREATE INDEX idx_import_records_match_status
    ON import_records(match_status);

-- Link watch_events to staging import_records (nullable).
ALTER TABLE watch_events
    ADD COLUMN import_record_id TEXT REFERENCES import_records(id) ON DELETE SET NULL;

CREATE INDEX idx_watch_events_import_record_id
    ON watch_events(import_record_id)
    WHERE import_record_id IS NOT NULL;
