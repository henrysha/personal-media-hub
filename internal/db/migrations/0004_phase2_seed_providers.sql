-- Seed canonical streaming providers and default US TMDB watch-provider mappings
-- (including ad tiers with include_by_default = 1 and add-on channels with
-- include_by_default = 0 per Design Doc v0.2 Section 6).
-- Uses INSERT OR IGNORE so user edits or prior upserts are never overwritten.

INSERT OR IGNORE INTO providers (id, display_name, home_url, account_url, is_active) VALUES
    ('netflix', 'Netflix', 'https://www.netflix.com', 'https://www.netflix.com/account', 1),
    ('prime-video', 'Prime Video', 'https://www.primevideo.com', 'https://www.amazon.com/gp/primecentral', 1),
    ('disney-plus', 'Disney+', 'https://www.disneyplus.com', 'https://www.disneyplus.com/account', 1),
    ('max', 'Max', 'https://www.max.com', 'https://www.max.com/account', 1),
    ('hulu', 'Hulu', 'https://www.hulu.com', 'https://secure.hulu.com/account', 1),
    ('apple-tv-plus', 'Apple TV+', 'https://tv.apple.com', 'https://tv.apple.com/settings', 1),
    ('peacock', 'Peacock', 'https://www.peacocktv.com', 'https://www.peacocktv.com/account', 1),
    ('paramount-plus', 'Paramount+', 'https://www.paramountplus.com', 'https://www.paramountplus.com/account', 1),
    ('crunchyroll', 'Crunchyroll', 'https://www.crunchyroll.com', 'https://www.crunchyroll.com/account', 1),
    ('criterion-channel', 'The Criterion Channel', 'https://www.criterionchannel.com', 'https://www.criterionchannel.com/account', 1);

INSERT OR IGNORE INTO provider_tmdb_mappings (provider_id, region, tmdb_provider_id, tier_kind, include_by_default) VALUES
    -- Netflix (US): Standard (8), Standard with Ads (1796)
    ('netflix', 'US', 8, 'standard', 1),
    ('netflix', 'US', 1796, 'ads', 1),
    -- Prime Video (US): Prime Video (9), Prime Video with Ads (2100)
    ('prime-video', 'US', 9, 'standard', 1),
    ('prime-video', 'US', 2100, 'ads', 1),
    -- Disney+ (US): Disney+ (337)
    ('disney-plus', 'US', 337, 'standard', 1),
    -- Max (US): Max (1899), Max Amazon Channel (1825, addon_channel excluded by default)
    ('max', 'US', 1899, 'standard', 1),
    ('max', 'US', 1825, 'addon_channel', 0),
    -- Hulu (US): Hulu (15)
    ('hulu', 'US', 15, 'standard', 1),
    -- Apple TV+ (US): Apple TV+ (350), Apple TV+ Amazon Channel (2243, addon_channel)
    ('apple-tv-plus', 'US', 350, 'standard', 1),
    ('apple-tv-plus', 'US', 2243, 'addon_channel', 0),
    -- Peacock (US): Peacock Premium (386), Peacock Premium Plus (387)
    ('peacock', 'US', 386, 'ads', 1),
    ('peacock', 'US', 387, 'standard', 1),
    -- Paramount+ (US): Paramount+ (531), Paramount+ Essential (1770), Paramount+ Amazon Channel (582)
    ('paramount-plus', 'US', 531, 'standard', 1),
    ('paramount-plus', 'US', 1770, 'ads', 1),
    ('paramount-plus', 'US', 582, 'addon_channel', 0),
    -- Crunchyroll (US): Crunchyroll (283), Crunchyroll Amazon Channel (1968)
    ('crunchyroll', 'US', 283, 'standard', 1),
    ('crunchyroll', 'US', 1968, 'addon_channel', 0),
    -- The Criterion Channel (US): Criterion Channel (258)
    ('criterion-channel', 'US', 258, 'standard', 1);
