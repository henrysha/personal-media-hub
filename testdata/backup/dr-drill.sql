INSERT INTO profiles (id, name, kind, created_at, updated_at) VALUES
 ('7bd0d067-0073-41f7-a82b-000000000001', 'Alex', 'individual', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000002', 'Sam', 'individual', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000003', 'Family', 'household', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO profile_members VALUES ('7bd0d067-0073-41f7-a82b-000000000003', '7bd0d067-0073-41f7-a82b-000000000001'), ('7bd0d067-0073-41f7-a82b-000000000003', '7bd0d067-0073-41f7-a82b-000000000002');

INSERT INTO media_titles (id, type, tmdb_id, title, original_title, original_language, fetched_at, episodes_fetched_at)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000004', 'tv', 93405, 'Squid Game', '오징어 게임', 'ko', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO media_title_aliases (id, title_id, alias, normalized_alias, language_tag) VALUES
 (41, '7bd0d067-0073-41f7-a82b-000000000004', 'Squid Game', 'squid game', 'en'),
 (82, '7bd0d067-0073-41f7-a82b-000000000004', '오징어 게임', '오징어 게임', 'ko');
INSERT INTO episodes (id, title_id, season_number, episode_number, name, runtime_seconds)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000005', '7bd0d067-0073-41f7-a82b-000000000004', 1, 1, 'Red Light, Green Light', 3600);
INSERT INTO external_ids (id, namespace, external_id, entity_type, episode_id)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000006', 'dr-fixture', 'S01E01', 'episode', '7bd0d067-0073-41f7-a82b-000000000005');
INSERT INTO library_entries (profile_id, title_id, watchlist, rating, notes, created_at, updated_at) VALUES
 ('7bd0d067-0073-41f7-a82b-000000000001', '7bd0d067-0073-41f7-a82b-000000000004', 0, 9, 'Season one', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000002', '7bd0d067-0073-41f7-a82b-000000000004', 1, NULL, '', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000003', '7bd0d067-0073-41f7-a82b-000000000004', 1, NULL, 'Watch together', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO providers (id, display_name, home_url) VALUES ('dr-bundle', 'Bundle channel', 'https://example.com');
INSERT INTO provider_tmdb_mappings VALUES ('netflix', 'KR', 881, 'standard', 1);

INSERT INTO subscriptions (id, name, billing_interval, started_on, must_keep, commitment_until, created_at, updated_at)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000007', 'Household streaming bundle', 'monthly', '2025-01-01', 1, '2026-12-31', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO subscription_price_periods VALUES
 ('7bd0d067-0073-41f7-a82b-000000000008', '7bd0d067-0073-41f7-a82b-000000000007', 'USD', 800, 1.0, '2025-01-01', '2026-02-28', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000009', '7bd0d067-0073-41f7-a82b-000000000007', 'USD', 1099, 1.0, '2026-03-01', NULL, '2026-03-03T08:09:10.123456789Z');
INSERT INTO subscription_entitlements VALUES
 ('7bd0d067-0073-41f7-a82b-000000000007', 'netflix', 'standard', 0.75),
 ('7bd0d067-0073-41f7-a82b-000000000007', 'dr-bundle', 'addon_channel', 0.25);
INSERT INTO import_jobs (id, profile_id, format, source_sha256, date_order, status, created_at, completed_at)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000010', '7bd0d067-0073-41f7-a82b-000000000001', 'netflix_csv_basic', 'fixture-file-sha256', 'YMD', 'completed', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');

INSERT INTO connections (id, provider_id, adapter, enabled, browser_profile_ref, lease_token, enabled_capabilities, created_at, updated_at)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000011', 'netflix', 'remote_push', 1, 'mac-collector', 1, '["history","progress","watchlist"]', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO provider_profiles (id, connection_id, external_profile_key, display_name, profile_id, is_shared, created_at, updated_at)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000012', '7bd0d067-0073-41f7-a82b-000000000011', 'alex', 'Alex', '7bd0d067-0073-41f7-a82b-000000000001', 0, '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
        ('7bd0d067-0073-41f7-a82b-000000000013', '7bd0d067-0073-41f7-a82b-000000000011', 'shared', 'Shared TV', NULL, 1, '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO sync_runs (id, connection_id, lease_token, capability, started_at, finished_at, status, commit_seq) VALUES
 ('7bd0d067-0073-41f7-a82b-000000000014', '7bd0d067-0073-41f7-a82b-000000000011', 1, 'watchlist', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z', 'complete', 1),
 ('7bd0d067-0073-41f7-a82b-000000000015', '7bd0d067-0073-41f7-a82b-000000000011', 1, 'history', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z', 'complete', 2);
UPDATE sync_commit_sequence SET last_value = 2;
UPDATE provider_profiles SET last_complete_watchlist_at = '2026-03-03T08:09:10.123456789Z',
 last_complete_watchlist_lease_token = 1, last_complete_watchlist_commit_seq = 1 WHERE id = '7bd0d067-0073-41f7-a82b-000000000012';
INSERT INTO playback_snapshots (id, profile_id, provider_profile_id, title_id, episode_id, provider_id, progress_seconds, duration_seconds, observed_at)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000016', '7bd0d067-0073-41f7-a82b-000000000001', '7bd0d067-0073-41f7-a82b-000000000012', '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', 'netflix', 1800, 3600, '2026-03-03T08:09:10.123456789Z');
INSERT INTO provider_watchlist_items (id, provider_profile_id, title_id, external_item_key, first_seen_at, last_seen_at, last_sync_run_id)
 VALUES ('7bd0d067-0073-41f7-a82b-000000000017', '7bd0d067-0073-41f7-a82b-000000000012', '7bd0d067-0073-41f7-a82b-000000000004', 'netflix-93405', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z', '7bd0d067-0073-41f7-a82b-000000000014');

INSERT INTO import_records (id, import_job_id, sync_run_id, provider_profile_id, target_profile_id, source_key,
 payload_sha256, match_status, matched_title_id, matched_episode_id, created_at, resolved_at) VALUES
 ('7bd0d067-0073-41f7-a82b-000000000018', '7bd0d067-0073-41f7-a82b-000000000010', NULL, NULL, '7bd0d067-0073-41f7-a82b-000000000001', 'csv-row-1', 'fixture-row-sha256', 'matched', '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000019', NULL, '7bd0d067-0073-41f7-a82b-000000000015', '7bd0d067-0073-41f7-a82b-000000000013', NULL, 'tv-row-1', 'fixture-tv-sha256', 'matched', '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z');
INSERT INTO watch_events (id, profile_id, provider_profile_id, title_id, episode_id, provider_id, sync_run_id,
 import_record_id, source, watched_date, watched_at, superseded_by_id, voided_at, created_at) VALUES
 ('7bd0d067-0073-41f7-a82b-000000000020', '7bd0d067-0073-41f7-a82b-000000000001', NULL, '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', 'netflix', NULL, NULL, 'correction', '2026-03-03', '2026-03-03T08:09:10.123456789Z', NULL, NULL, '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000021', '7bd0d067-0073-41f7-a82b-000000000001', NULL, '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', 'netflix', NULL, '7bd0d067-0073-41f7-a82b-000000000018', 'import', '2026-03-02', NULL, '7bd0d067-0073-41f7-a82b-000000000020', NULL, '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000022', '7bd0d067-0073-41f7-a82b-000000000002', NULL, '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', NULL, NULL, NULL, 'manual', '2026-03-03', NULL, NULL, '2026-03-03T08:09:10.123456789Z', '2026-03-03T08:09:10.123456789Z'),
 ('7bd0d067-0073-41f7-a82b-000000000023', NULL, '7bd0d067-0073-41f7-a82b-000000000013', '7bd0d067-0073-41f7-a82b-000000000004', '7bd0d067-0073-41f7-a82b-000000000005', 'netflix', '7bd0d067-0073-41f7-a82b-000000000015', '7bd0d067-0073-41f7-a82b-000000000019', 'sync', '2026-03-03', '2026-03-03T08:09:10.123456789Z', NULL, NULL, '2026-03-03T08:09:10.123456789Z');
INSERT INTO settings VALUES ('timezone', '"America/New_York"', '2026-03-03T08:09:10.123456789Z');
