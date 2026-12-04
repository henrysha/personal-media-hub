-- Track complete reconciliations even when a snapshot contains no items for
-- the profile. Partial snapshots and pending removals leave this unchanged.
ALTER TABLE provider_profiles ADD COLUMN last_complete_watchlist_at TEXT;
