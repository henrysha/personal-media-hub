-- Seed canonical provider Rakuten Viki and its US TMDB watch-provider mapping (#344),
-- and add plan_tier ('paid' | 'free') on subscriptions for free-tier Discover entitlement filtering.

INSERT OR IGNORE INTO providers (id, display_name, home_url, account_url, is_active) VALUES
    ('rakuten-viki', 'Rakuten Viki', 'https://www.viki.com', 'https://www.viki.com/user-account-settings', 1);

INSERT OR IGNORE INTO provider_tmdb_mappings (provider_id, region, tmdb_provider_id, tier_kind, include_by_default) VALUES
    -- Rakuten Viki (US): Rakuten Viki (344) for both TV and movies
    ('rakuten-viki', 'US', 344, 'standard', 1);

ALTER TABLE subscriptions
    ADD COLUMN plan_tier TEXT NOT NULL DEFAULT 'paid' CHECK (plan_tier IN ('paid', 'free'));
