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

func TestPhase1ToPhase2UpgradeAll18TablesAndForeignKeyCheck(t *testing.T) {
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

	// Step 1: Apply ONLY Phase 1 migrations (0001 and 0002) to simulate an existing Phase 1 DB.
	allMigs, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("EmbeddedMigrations() error: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)

	err = d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
			return err
		}
		for _, m := range allMigs {
			if !strings.HasPrefix(m.Version, "0001_") && !strings.HasPrefix(m.Version, "0002_") {
				continue
			}
			if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
				return fmt.Errorf("apply phase 1 %s: %w", m.Version, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, m.Version, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("apply Phase 1 migrations: %v", err)
	}

	// Populate Phase 1 rows before upgrading to Phase 2.
	err = d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		stmts := []string{
			fmt.Sprintf(`INSERT INTO profiles (id, name, kind, preferences_json, created_at, updated_at) VALUES ('p1', 'Alice', 'individual', '{}', '%s', '%s')`, now, now),
			fmt.Sprintf(`INSERT INTO profiles (id, name, kind, preferences_json, created_at, updated_at) VALUES ('p_house', 'Household', 'household', '{}', '%s', '%s')`, now, now),
			`INSERT INTO profile_members (household_profile_id, member_profile_id) VALUES ('p_house', 'p1')`,
			fmt.Sprintf(`INSERT INTO sessions (id, token_hash, active_profile_id, unlocked_profiles_json, created_at, last_seen_at, expires_at) VALUES ('s1', 'hash1', 'p1', '["p1"]', '%s', '%s', '%s')`, now, now, expires),
			fmt.Sprintf(`INSERT INTO media_titles (id, type, tmdb_id, title, fetched_at) VALUES ('t1', 'movie', 550, 'Fight Club', '%s')`, now),
			`INSERT INTO media_title_aliases (title_id, alias, normalized_alias, language_tag, source) VALUES ('t1', 'Fight Club', 'fight club', 'en', 'tmdb')`,
			`INSERT INTO episodes (id, title_id, season_number, episode_number, name) VALUES ('e1', 't1', 1, 1, 'Pilot')`,
			`INSERT INTO external_ids (id, namespace, external_id, entity_type, title_id, confidence) VALUES ('ext1', 'imdb', 'tt0137523', 'title', 't1', 1.0)`,
			fmt.Sprintf(`INSERT INTO library_entries (profile_id, title_id, watchlist, created_at, updated_at) VALUES ('p1', 't1', 1, '%s', '%s')`, now, now),
			`INSERT INTO providers (id, display_name, home_url, is_active) VALUES ('netflix', 'Netflix', 'https://www.netflix.com', 1)`,
			`INSERT INTO provider_tmdb_mappings (provider_id, region, tmdb_provider_id, tier_kind, include_by_default) VALUES ('netflix', 'US', 8, 'standard', 1)`,
			fmt.Sprintf(`INSERT INTO availability (id, title_id, provider_id, tmdb_provider_id, region, offer_type, observed_at, expires_at) VALUES ('av1', 't1', 'netflix', 8, 'US', 'flatrate', '%s', '%s')`, now, expires),
			fmt.Sprintf(`INSERT INTO watch_events (id, profile_id, title_id, provider_id, source, watched_date, completion_state, created_at) VALUES ('we_p1', 'p1', 't1', 'netflix', 'manual', '2026-11-01', 'completed', '%s')`, now),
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
		t.Fatalf("seed Phase 1 data: %v", err)
	}

	// Step 2: Sequentially upgrade Phase 1 -> Phase 2 via d.Migrate(ctx).
	if err := d.Migrate(ctx); err != nil {
		t.Fatalf("Phase 1 -> Phase 2 Migrate() error: %v", err)
	}
	applied, err := d.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations() error: %v", err)
	}
	if len(applied) < 4 {
		t.Fatalf("expected >= 4 applied migrations, got %v", applied)
	}

	// Verify all 18 Phase 1-2 relational tables exist.
	all18Tables := []string{
		"sessions", "profiles", "profile_members", "media_titles", "media_title_aliases",
		"episodes", "external_ids", "library_entries", "providers", "provider_tmdb_mappings",
		"availability", "watch_events", "settings",
		"subscriptions", "subscription_price_periods", "subscription_entitlements",
		"import_jobs", "import_records",
	}
	for _, tbl := range all18Tables {
		var name string
		if err := d.Read().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, tbl).Scan(&name); err != nil {
			t.Errorf("expected table %q to exist: %v", tbl, err)
		}
	}

	// Step 3: Populate rows across all 5 Phase 2 tables and verify SeedDefaultProviders idempotency.
	err = d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if err := SeedDefaultProviders(ctx, q); err != nil {
			return fmt.Errorf("SeedDefaultProviders: %w", err)
		}
		if _, err := q.CreateSubscription(ctx, sqlc.CreateSubscriptionParams{
			ID: "sub_bundle", Name: "Disney+ Hulu Bundle", BillingInterval: "monthly", IntervalMonths: 1,
			StartedOn: "2026-01-01", NextRenewalOn: sql.NullString{String: "2026-12-15", Valid: true},
			Status: "active", MustKeep: 0, CommitmentUntil: sql.NullString{String: "2027-01-01", Valid: true},
			Notes: "Bundle plan", PlanTier: "paid", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return fmt.Errorf("CreateSubscription: %w", err)
		}
		if _, err := q.CreateSubscriptionPricePeriod(ctx, sqlc.CreateSubscriptionPricePeriodParams{
			ID: "spp_1", SubscriptionID: "sub_bundle", Currency: "USD", AmountMinor: 1999,
			ReportingFxRate: 1.0, EffectiveFrom: "2026-01-01", EffectiveTo: sql.NullString{String: "2026-06-30", Valid: true},
			CreatedAt: now,
		}); err != nil {
			return fmt.Errorf("CreateSubscriptionPricePeriod 1: %w", err)
		}
		if _, err := q.CreateSubscriptionPricePeriod(ctx, sqlc.CreateSubscriptionPricePeriodParams{
			ID: "spp_2", SubscriptionID: "sub_bundle", Currency: "USD", AmountMinor: 2199,
			ReportingFxRate: 1.0, EffectiveFrom: "2026-07-01", CreatedAt: now,
		}); err != nil {
			return fmt.Errorf("CreateSubscriptionPricePeriod 2: %w", err)
		}
		if _, err := q.UpsertSubscriptionEntitlement(ctx, sqlc.UpsertSubscriptionEntitlementParams{
			SubscriptionID: "sub_bundle", ProviderID: "disney-plus", CostWeight: 1.5,
		}); err != nil {
			return fmt.Errorf("UpsertSubscriptionEntitlement disney-plus: %w", err)
		}
		if _, err := q.UpsertSubscriptionEntitlement(ctx, sqlc.UpsertSubscriptionEntitlementParams{
			SubscriptionID: "sub_bundle", ProviderID: "hulu", CostWeight: 1.0,
		}); err != nil {
			return fmt.Errorf("UpsertSubscriptionEntitlement hulu: %w", err)
		}
		if _, err := q.CreateImportJob(ctx, sqlc.CreateImportJobParams{
			ID: "job_1", ProfileID: sql.NullString{String: "p1", Valid: true},
			Format: "netflix_csv_basic", SourceSha256: "abc123", DateOrder: sql.NullString{String: "MDY", Valid: true},
			Status: "completed", CountsJson: `{"matched":1}`, CreatedAt: now,
			CompletedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("CreateImportJob: %w", err)
		}
		if _, err := q.CreateImportRecord(ctx, sqlc.CreateImportRecordParams{
			ID: "rec_1", ImportJobID: sql.NullString{String: "job_1", Valid: true}, TargetProfileID: sql.NullString{String: "p1", Valid: true},
			SourceKey: "row_0", SanitizedPayloadJson: `{"title":"Fight Club"}`, PayloadSha256: "def456",
			MatchStatus: "matched", MatchedTitleID: sql.NullString{String: "t1", Valid: true},
			CreatedAt: now, ResolvedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("CreateImportRecord: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("populate Phase 2 tables: %v", err)
	}

	// Link watch_events.import_record_id to rec_1 and verify PRAGMA foreign_key_check.
	if err := d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE watch_events SET import_record_id = 'rec_1' WHERE id = 'we_p1'`)
		return err
	}); err != nil {
		t.Fatalf("link watch_events.import_record_id: %v", err)
	}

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

	// Verify partial unique index prevents a second open-ended price period for the same subscription.
	err = d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.CreateSubscriptionPricePeriod(ctx, sqlc.CreateSubscriptionPricePeriodParams{
			ID: "spp_dup_open", SubscriptionID: "sub_bundle", Currency: "USD", AmountMinor: 2500,
			ReportingFxRate: 1.0, EffectiveFrom: "2026-08-01", CreatedAt: now,
		})
		return err
	})
	if err == nil {
		t.Error("expected second open-ended subscription_price_period to fail unique index")
	}
}
