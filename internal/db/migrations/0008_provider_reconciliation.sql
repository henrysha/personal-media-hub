ALTER TABLE connections ADD COLUMN enabled_capabilities TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(enabled_capabilities) AND json_type(enabled_capabilities) = 'array');
ALTER TABLE connections ADD COLUMN pending_removal_run_id TEXT;
ALTER TABLE provider_profiles ADD COLUMN is_shared INTEGER NOT NULL DEFAULT 0
    CHECK (is_shared IN (0, 1) AND (is_shared = 0 OR profile_id IS NULL));
ALTER TABLE sync_runs ADD COLUMN proposed_removals_json TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(proposed_removals_json) AND json_type(proposed_removals_json) = 'array');

CREATE INDEX idx_watch_events_provider_observation
    ON watch_events(provider_profile_id, provider_id, source, external_event_key)
    WHERE provider_profile_id IS NOT NULL AND external_event_key IS NOT NULL;
