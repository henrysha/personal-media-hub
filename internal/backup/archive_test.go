package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
)

func TestArchiveRestorePre0012ProviderProfilesAndSupersessionRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srcDir := t.TempDir()
	src, err := db.Open(ctx, db.Options{
		DataDir: srcDir, DatabasePath: filepath.Join(srcDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	const now = "2026-12-07T18:00:00Z"
	if _, err := src.Write().ExecContext(ctx, `
		INSERT INTO connections (id, provider_id, adapter, enabled, browser_profile_ref, enabled_capabilities, health_state, health_detail, created_at, updated_at)
		VALUES ('conn-1', 'apple-tv-plus', 'aside', 1, 'profile-ref', '["progress"]', 'healthy', '', ?, ?);
		INSERT INTO provider_profiles (id, connection_id, external_profile_key, display_name, is_kids, is_shared, created_at, updated_at, superseded_by_profile_key)
		VALUES
			('pp-legacy',  'conn-1', 'name:Profile A', 'Profile A', 0, 0, ?, ?, 'id:durable-001'),
			('pp-durable', 'conn-1', 'id:durable-001', 'Profile A', 0, 0, ?, ?, NULL);
	`, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	archive, err := Export(ctx, src.Read(), nil)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	exported, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Round-trip current-format archive preserves non-null superseded_by_profile_key.
	dstDir := t.TempDir()
	dst, err := db.Open(ctx, db.Options{
		DataDir: dstDir, DatabasePath: filepath.Join(dstDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	prepared, err := PrepareRestore(ctx, exported)
	if err != nil {
		t.Fatalf("PrepareRestore current format: %v", err)
	}
	if _, err := prepared.Apply(ctx, dst, filepath.Join(dstDir, "backups"), nil); err != nil {
		t.Fatalf("Apply current format: %v", err)
	}
	var gotSuperseded sql.NullString
	if err := dst.Read().QueryRowContext(ctx,
		"SELECT superseded_by_profile_key FROM provider_profiles WHERE id = 'pp-legacy'",
	).Scan(&gotSuperseded); err != nil {
		t.Fatal(err)
	}
	if !gotSuperseded.Valid || gotSuperseded.String != "id:durable-001" {
		t.Fatalf("restored superseded_by_profile_key = %+v, want id:durable-001", gotSuperseded)
	}

	// 2. Pre-0012 archive omitting superseded_by_profile_key from provider_profiles rows must restore cleanly.
	var raw map[string]any
	if err := json.Unmarshal(exported, &raw); err != nil {
		t.Fatal(err)
	}
	tables := raw["tables"].(map[string]any)
	for _, item := range tables["provider_profiles"].([]any) {
		delete(item.(map[string]any), "superseded_by_profile_key")
	}
	pre0012Bytes, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}

	legacyDstDir := t.TempDir()
	legacyDst, err := db.Open(ctx, db.Options{
		DataDir: legacyDstDir, DatabasePath: filepath.Join(legacyDstDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer legacyDst.Close()

	legacyPrepared, err := PrepareRestore(ctx, pre0012Bytes)
	if err != nil {
		t.Fatalf("PrepareRestore pre-0012 archive failed: %v", err)
	}
	if _, err := legacyPrepared.Apply(ctx, legacyDst, filepath.Join(legacyDstDir, "backups"), nil); err != nil {
		t.Fatalf("Apply pre-0012 archive failed: %v", err)
	}
	var legacySuperseded sql.NullString
	if err := legacyDst.Read().QueryRowContext(ctx,
		"SELECT superseded_by_profile_key FROM provider_profiles WHERE id = 'pp-legacy'",
	).Scan(&legacySuperseded); err != nil {
		t.Fatal(err)
	}
	if legacySuperseded.Valid {
		t.Fatalf("pre-0012 restored superseded_by_profile_key = %+v, want NULL", legacySuperseded)
	}
}

func TestArchiveRestorePre0013SubscriptionsPlanTierRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srcDir := t.TempDir()
	src, err := db.Open(ctx, db.Options{
		DataDir: srcDir, DatabasePath: filepath.Join(srcDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	const now = "2026-12-07T18:00:00Z"
	if _, err := src.Write().ExecContext(ctx, `
		INSERT INTO subscriptions (id, name, billing_interval, interval_months, started_on, status, must_keep, notes, plan_tier, created_at, updated_at)
		VALUES
			('sub-paid', 'Netflix Standard', 'monthly', 1, '2026-01-01', 'active', 0, '', 'paid', ?, ?),
			('sub-free', 'Rakuten Viki Free', 'monthly', 1, '2026-01-01', 'active', 0, '', 'free', ?, ?);
		INSERT INTO subscription_entitlements (subscription_id, provider_id, cost_weight)
		VALUES
			('sub-paid', 'netflix', 1.0),
			('sub-free', 'rakuten-viki', 1.0);
	`, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	archive, err := Export(ctx, src.Read(), nil)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	exported, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Round-trip preserves both 'paid' and 'free' plan_tier values.
	dstDir := t.TempDir()
	dst, err := db.Open(ctx, db.Options{
		DataDir: dstDir, DatabasePath: filepath.Join(dstDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()

	prepared, err := PrepareRestore(ctx, exported)
	if err != nil {
		t.Fatalf("PrepareRestore current format: %v", err)
	}
	if _, err := prepared.Apply(ctx, dst, filepath.Join(dstDir, "backups"), nil); err != nil {
		t.Fatalf("Apply current format: %v", err)
	}
	var gotPaid, gotFree string
	if err := dst.Read().QueryRowContext(ctx, "SELECT plan_tier FROM subscriptions WHERE id = 'sub-paid'").Scan(&gotPaid); err != nil {
		t.Fatal(err)
	}
	if err := dst.Read().QueryRowContext(ctx, "SELECT plan_tier FROM subscriptions WHERE id = 'sub-free'").Scan(&gotFree); err != nil {
		t.Fatal(err)
	}
	if gotPaid != "paid" || gotFree != "free" {
		t.Fatalf("restored plan_tier = (%q, %q), want (paid, free)", gotPaid, gotFree)
	}

	// 2. Pre-0013 archive omitting plan_tier on subscriptions rows restores cleanly with default 'paid'.
	var raw map[string]any
	if err := json.Unmarshal(exported, &raw); err != nil {
		t.Fatal(err)
	}
	tables := raw["tables"].(map[string]any)
	for _, item := range tables["subscriptions"].([]any) {
		delete(item.(map[string]any), "plan_tier")
	}
	pre0013Bytes, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}

	legacyDstDir := t.TempDir()
	legacyDst, err := db.Open(ctx, db.Options{
		DataDir: legacyDstDir, DatabasePath: filepath.Join(legacyDstDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer legacyDst.Close()

	legacyPrepared, err := PrepareRestore(ctx, pre0013Bytes)
	if err != nil {
		t.Fatalf("PrepareRestore pre-0013 archive failed: %v", err)
	}
	if _, err := legacyPrepared.Apply(ctx, legacyDst, filepath.Join(legacyDstDir, "backups"), nil); err != nil {
		t.Fatalf("Apply pre-0013 archive failed: %v", err)
	}
	var legacyTier string
	if err := legacyDst.Read().QueryRowContext(ctx, "SELECT plan_tier FROM subscriptions WHERE id = 'sub-free'").Scan(&legacyTier); err != nil {
		t.Fatal(err)
	}
	if legacyTier != "paid" {
		t.Fatalf("pre-0013 restored plan_tier = %q, want paid", legacyTier)
	}
}
