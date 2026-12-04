-- Fence tokens order successive reconciliations with identical timestamps.
ALTER TABLE provider_profiles ADD COLUMN last_complete_watchlist_lease_token INTEGER
    CHECK (last_complete_watchlist_lease_token >= 1);
