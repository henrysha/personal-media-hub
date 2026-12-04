package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func TestPhase1ToPhase2ToPhase3UpgradeAll23TablesAndForeignKeyCheck(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dataDir, "db", "media.sqlite")

	d, err := Open(ctx, Options{
		DataDir:      dataDir,
		DatabasePath: dbPath,
		AutoMigrate:  false,
	})
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	allMigs, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("EmbeddedMigrations() error: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)

	applyPrefix := func(prefixes ...string) {
		t.Helper()
		err := d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
				return err
			}
			for _, m := range allMigs {
				matched := false
				for _, p := range prefixes {
					if strings.HasPrefix(m.Version, p) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
				if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
					return fmt.Errorf("apply %s: %w", m.Version, err)
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, m.Version, now); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("applyPrefix(%v): %v", prefixes, err)
		}
	}

	// Step 1: Apply Phase 1 (0001, 0002) and populate Phase 1 rows.
	applyPrefix("0001_", "0002_")
	err = d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		stmts := []string{
			fmt.Sprintf(`INSERT INTO profiles (id, name, kind, preferences_json, created_at, updated_at) VALUES ('p1', 'Alice', 'individual', '{}', '%s', '%s')`, now, now),
			fmt.Sprintf(`INSERT INTO profiles (id, name, kind, preferences_json, created_at, updated_at) VALUES ('p_house', 'Household', 'household', '{}', '%s', '%s')`, now, now),
			`INSERT INTO profile_members (household_profile_id, member_profile_id) VALUES ('p_house', 'p1')`,
			fmt.Sprintf(`INSERT INTO sessions (id, token_hash, active_profile_id, unlocked_profiles_json, created_at, last_seen_at, expires_at) VALUES ('s1', 'hash1', 'p1', '["p1"]', '%s', '%s', '%s')`, now, now, expires),
			fmt.Sprintf(`INSERT INTO media_titles (id, type, tmdb_id, title, fetched_at) VALUES ('t1', 'tv', 93405, 'Squid Game', '%s')`, now),
			`INSERT INTO media_title_aliases (title_id, alias, normalized_alias, language_tag, source) VALUES ('t1', 'Squid Game', 'squid game', 'en', 'tmdb')`,
			`INSERT INTO episodes (id, title_id, season_number, episode_number, name) VALUES ('e1', 't1', 1, 1, 'Red Light, Green Light')`,
			`INSERT INTO external_ids (id, namespace, external_id, entity_type, title_id, confidence) VALUES ('ext1', 'imdb', 'tt10919420', 'title', 't1', 1.0)`,
			fmt.Sprintf(`INSERT INTO library_entries (profile_id, title_id, watchlist, created_at, updated_at) VALUES ('p1', 't1', 1, '%s', '%s')`, now, now),
			`INSERT INTO providers (id, display_name, home_url, is_active) VALUES ('netflix', 'Netflix', 'https://www.netflix.com', 1)`,
			`INSERT INTO provider_tmdb_mappings (provider_id, region, tmdb_provider_id, tier_kind, include_by_default) VALUES ('netflix', 'US', 8, 'standard', 1)`,
			fmt.Sprintf(`INSERT INTO availability (id, title_id, provider_id, tmdb_provider_id, region, offer_type, observed_at, expires_at) VALUES ('av1', 't1', 'netflix', 8, 'US', 'flatrate', '%s', '%s')`, now, expires),
			fmt.Sprintf(`INSERT INTO watch_events (id, profile_id, title_id, episode_id, provider_id, source, watched_date, completion_state, created_at) VALUES ('we_orig', 'p1', 't1', 'e1', 'netflix', 'manual', '2026-11-01', 'completed', '%s')`, now),
			fmt.Sprintf(`INSERT INTO watch_events (id, profile_id, title_id, episode_id, provider_id, source, watched_date, completion_state, created_at) VALUES ('we_corr', 'p1', 't1', 'e1', 'netflix', 'correction', '2026-11-02', 'completed', '%s')`, now),
			`UPDATE watch_events SET superseded_by_id = 'we_corr' WHERE id = 'we_orig'`,
			fmt.Sprintf(`INSERT INTO settings (key, value_json, updated_at) VALUES ('reporting_currency', '"USD"', '%s')`, now),
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("seed phase 1 (%s): %w", stmt, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed phase 1: %v", err)
	}

	// Step 2: Apply Phase 2 (0003, 0004) and populate Phase 2 rows including import_records + watch_events.import_record_id.
	applyPrefix("0003_", "0004_")
	err = d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		stmts := []string{
			fmt.Sprintf(`INSERT INTO subscriptions (id, name, billing_interval, interval_months, started_on, status, created_at, updated_at) VALUES ('sub1', 'Netflix Standard', 'monthly', 1, '2026-01-01', 'active', '%s', '%s')`, now, now),
			fmt.Sprintf(`INSERT INTO subscription_price_periods (id, subscription_id, currency, amount_minor, reporting_fx_rate, effective_from, created_at) VALUES ('spp1', 'sub1', 'USD', 1549, 1.0, '2026-01-01', '%s')`, now),
			`INSERT INTO subscription_entitlements (subscription_id, provider_id, cost_weight) VALUES ('sub1', 'netflix', 1.0)`,
			fmt.Sprintf(`INSERT INTO import_jobs (id, profile_id, format, source_sha256, date_order, status, counts_json, created_at, completed_at) VALUES ('job1', 'p1', 'netflix_csv_basic', 'sha_job1', 'MDY', 'completed', '{"matched":1}', '%s', '%s')`, now, now),
			fmt.Sprintf(`INSERT INTO import_records (id, import_job_id, target_profile_id, source_key, sanitized_payload_json, payload_sha256, match_status, matched_title_id, created_at, resolved_at) VALUES ('rec_job1', 'job1', 'p1', 'row:1', '{"title":"Squid Game"}', 'sha_rec1', 'matched', 't1', '%s', '%s')`, now, now),
			`UPDATE watch_events SET import_record_id = 'rec_job1' WHERE id = 'we_orig'`,
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("seed phase 2 (%s): %w", stmt, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed phase 2: %v", err)
	}

	// Step 3: Upgrade populated Phase 2 DB -> Phase 3 via d.Migrate(ctx).
	if err := d.Migrate(ctx); err != nil {
		t.Fatalf("Phase 2 -> Phase 3 Migrate() error: %v", err)
	}

	// Verify all 23 relational tables exist.
	all23Tables := []string{
		"sessions", "profiles", "profile_members", "media_titles", "media_title_aliases",
		"episodes", "external_ids", "library_entries", "providers", "provider_tmdb_mappings",
		"availability", "watch_events", "settings",
		"subscriptions", "subscription_price_periods", "subscription_entitlements",
		"import_jobs", "import_records",
		"connections", "provider_profiles", "sync_runs", "playback_snapshots", "provider_watchlist_items",
	}
	for _, tbl := range all23Tables {
		var name string
		if err := d.Read().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, tbl).Scan(&name); err != nil {
			t.Errorf("expected table %q to exist: %v", tbl, err)
		}
	}

	// Verify pre-existing Phase 1-2 rows survived table rebuild intact.
	var supersededBy, importRecID sql.NullString
	if err := d.Read().QueryRowContext(ctx, `SELECT superseded_by_id, import_record_id FROM watch_events WHERE id = 'we_orig'`).Scan(&supersededBy, &importRecID); err != nil {
		t.Fatalf("query rebuilt watch_events: %v", err)
	}
	if supersededBy.String != "we_corr" || importRecID.String != "rec_job1" {
		t.Fatalf("rebuilt watch_events lost FK links: superseded_by=%q import_record_id=%q", supersededBy.String, importRecID.String)
	}

	// Step 4: Populate all 5 Phase 3 tables + sync-backed import_record + unmapped watch_event.
	err = d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID: "conn_nf", ProviderID: "netflix", Adapter: "aside", Enabled: 0,
			BrowserProfileRef: "streaming-profile", LeaseToken: 0, HealthState: "unknown",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return fmt.Errorf("CreateConnection: %w", err)
		}
		lease, err := q.AcquireConnectionLease(ctx, sqlc.AcquireConnectionLeaseParams{
			LeaseOwner:     sql.NullString{String: "worker-1", Valid: true},
			LeaseExpiresAt: sql.NullString{String: expires, Valid: true},
			Now:            now,
			ID:             "conn_nf",
		})
		if err != nil {
			return fmt.Errorf("AcquireConnectionLease: %w", err)
		}
		if lease.LeaseToken != 1 {
			return fmt.Errorf("expected lease_token=1, got %d", lease.LeaseToken)
		}
		if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
			ID: "pp_living", ConnectionID: "conn_nf", ExternalProfileKey: "living-room",
			DisplayName: "Living Room", ProfileID: sql.NullString{}, IsKids: 0,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return fmt.Errorf("UpsertProviderProfile: %w", err)
		}
		if _, err := q.CreateSyncRun(ctx, sqlc.CreateSyncRunParams{
			ID: "run_1", ConnectionID: "conn_nf", LeaseToken: lease.LeaseToken,
			Capability: "watchlist", StartedAt: now, FinishedAt: sql.NullString{String: now, Valid: true},
			Status: "complete", CountsJson: `{"watchlist_upserted":1}`, WarningsJson: `[]`,
		}); err != nil {
			return fmt.Errorf("CreateSyncRun: %w", err)
		}
		if _, err := q.CreateSyncImportRecord(ctx, sqlc.CreateSyncImportRecordParams{
			ID: "rec_sync1", SyncRunID: sql.NullString{String: "run_1", Valid: true},
			ProviderProfileID: sql.NullString{String: "pp_living", Valid: true},
			SourceKey: "nf:item:1", SanitizedPayloadJson: `{"title":"Squid Game"}`,
			PayloadSha256: "sha_sync1", MatchStatus: "matched",
			MatchedTitleID: sql.NullString{String: "t1", Valid: true},
			CreatedAt: now, ResolvedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("CreateSyncImportRecord: %w", err)
		}
		if _, err := q.CreatePlaybackSnapshot(ctx, sqlc.CreatePlaybackSnapshotParams{
			ID: "snap_1", ProfileID: sql.NullString{},
			ProviderProfileID: sql.NullString{String: "pp_living", Valid: true},
			TitleID: "t1", EpisodeID: sql.NullString{String: "e1", Valid: true},
			ProviderID: "netflix", ProgressSeconds: sql.NullInt64{Int64: 1200, Valid: true},
			DurationSeconds: sql.NullInt64{Int64: 3600, Valid: true}, ObservedAt: now,
		}); err != nil {
			return fmt.Errorf("CreatePlaybackSnapshot: %w", err)
		}
		if _, err := q.UpsertProviderWatchlistItem(ctx, sqlc.UpsertProviderWatchlistItemParams{
			ID: "pwl_1", ProviderProfileID: "pp_living", TitleID: "t1",
			ExternalItemKey: sql.NullString{String: "81040344", Valid: true},
			FirstSeenAt: now, LastSeenAt: now,
			LastSyncRunID: sql.NullString{String: "run_1", Valid: true},
		}); err != nil {
			return fmt.Errorf("UpsertProviderWatchlistItem: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("populate Phase 3 tables: %v", err)
	}

	// Insert an unmapped watch_event (profile_id IS NULL, provider_profile_id = 'pp_living', sync_run_id = 'run_1').
	if err := d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO watch_events (id, profile_id, provider_profile_id, title_id, episode_id, provider_id, import_record_id, sync_run_id, source, external_event_key, watched_date, completion_state, created_at)
			 VALUES ('we_unmapped', NULL, 'pp_living', 't1', 'e1', 'netflix', 'rec_sync1', 'run_1', 'aside', 'nf:evt:1', '2026-12-01', 'completed', ?)`,
			now,
		)
		return err
	}); err != nil {
		t.Fatalf("insert unmapped watch_event: %v", err)
	}

	// Verify CHECK constraints fail closed.
	invalidInserts := []struct {
		name string
		sql  string
	}{
		{
			name: "import_records neither job nor sync_run",
			sql:  fmt.Sprintf(`INSERT INTO import_records (id, source_key, payload_sha256, created_at) VALUES ('bad_rec1', 'k', 'h', '%s')`, now),
		},
		{
			name: "import_records both job and sync_run",
			sql:  fmt.Sprintf(`INSERT INTO import_records (id, import_job_id, sync_run_id, source_key, payload_sha256, created_at) VALUES ('bad_rec2', 'job1', 'run_1', 'k', 'h', '%s')`, now),
		},
		{
			name: "watch_events neither profile nor provider_profile",
			sql:  fmt.Sprintf(`INSERT INTO watch_events (id, title_id, source, watched_date, created_at) VALUES ('bad_we', 't1', 'aside', '2026-12-01', '%s')`, now),
		},
		{
			name: "playback_snapshots neither profile nor provider_profile",
			sql:  fmt.Sprintf(`INSERT INTO playback_snapshots (id, title_id, provider_id, observed_at) VALUES ('bad_snap', 't1', 'netflix', '%s')`, now),
		},
	}
	for _, tc := range invalidInserts {
		err := d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, tc.sql)
			return err
		})
		if err == nil {
			t.Errorf("expected CHECK constraint failure for %s", tc.name)
		}
	}

	// Verify PRAGMA foreign_key_check across all 23 populated tables.
	rows, err := d.Read().QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var tbl, parent string
		var rowid sql.NullInt64
		var fkid int
		_ = rows.Scan(&tbl, &rowid, &parent, &fkid)
		t.Errorf("foreign_key_check violation: table=%s rowid=%v parent=%s fkid=%d", tbl, rowid, parent, fkid)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("foreign_key_check rows.Err: %v", err)
	}
}
