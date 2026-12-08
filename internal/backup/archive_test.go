package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/auth"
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
		UPDATE providers SET display_name = 'Customized Viki', is_active = 0 WHERE id = 'rakuten-viki';
		UPDATE provider_tmdb_mappings SET include_by_default = 0 WHERE provider_id = 'rakuten-viki';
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
	roundTrip, err := Export(ctx, dst.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(roundTrip.Tables, archive.Tables) {
		t.Fatal("current-format archive round trip changed archived rows")
	}

	// Pre-0013 archives predate both plan_tier and the Viki catalog entries.
	tables := archive.Tables
	tables["providers"] = slices.DeleteFunc(tables["providers"], func(row map[string]any) bool {
		return row["id"] == "rakuten-viki"
	})
	tables["provider_tmdb_mappings"] = slices.DeleteFunc(tables["provider_tmdb_mappings"], func(row map[string]any) bool {
		return row["provider_id"] == "rakuten-viki"
	})
	tables["subscriptions"] = slices.DeleteFunc(tables["subscriptions"], func(row map[string]any) bool {
		return row["id"] == "sub-free"
	})
	tables["subscription_entitlements"] = slices.DeleteFunc(tables["subscription_entitlements"], func(row map[string]any) bool {
		return row["subscription_id"] == "sub-free"
	})
	delete(tables["subscriptions"][0], "plan_tier")
	pre0013Bytes, err := json.Marshal(archive)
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
	restored, err := Export(ctx, legacyDst.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The single US mapping is shared by both movie and TV discovery.
	tables["providers"] = append(tables["providers"], map[string]any{
		"id": "rakuten-viki", "display_name": "Rakuten Viki", "home_url": "https://www.viki.com",
		"account_url": "https://www.viki.com/user-account-settings", "is_active": int64(1),
	})
	tables["provider_tmdb_mappings"] = append(tables["provider_tmdb_mappings"], map[string]any{
		"provider_id": "rakuten-viki", "region": "US", "tmdb_provider_id": int64(344),
		"tier_kind": "standard", "include_by_default": int64(1),
	})
	tables["subscriptions"][0]["plan_tier"] = "paid"
	for table, want := range tables {
		// Export sorts providers by ID. The Viki rows were appended above.
		switch table {
		case "providers":
			slices.SortFunc(want, func(a, b map[string]any) int { return strings.Compare(a["id"].(string), b["id"].(string)) })
		case "provider_tmdb_mappings":
			slices.SortStableFunc(want, func(a, b map[string]any) int {
				return strings.Compare(a["provider_id"].(string), b["provider_id"].(string))
			})
		}
		if got := restored.Tables[table]; !reflect.DeepEqual(got, want) {
			t.Errorf("pre-0013 restored %s = %v, want %v", table, got, want)
		}
	}
}

func TestArchiveOmitsAndPreservesHouseholdPasswordHash(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const (
		srcHash      = "$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		dstHash      = "$argon2id$v=19$m=65536,t=3,p=2$BBBBBBBBBBBBBBBBBBBBBB$BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
		untrustedRow = "$argon2id$v=19$m=65536,t=3,p=2$CCCCCCCCCCCCCCCCCCCCCC$CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
		now          = "2026-12-07T18:00:00Z"
	)

	srcDir := t.TempDir()
	src, err := db.Open(ctx, db.Options{
		DataDir: srcDir, DatabasePath: filepath.Join(srcDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	if _, err := src.Write().ExecContext(ctx, `
		INSERT INTO settings (key, value_json, updated_at) VALUES
			(?, ?, ?),
			('timezone', '"America/New_York"', ?);
	`, auth.HouseholdPasswordHashSettingKey, `"`+srcHash+`"`, now, now); err != nil {
		t.Fatal(err)
	}

	// 1. Export must omit household_password_hash completely.
	archive, err := Export(ctx, src.Read(), nil)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	for _, row := range archive.Tables["settings"] {
		if row["key"] == auth.HouseholdPasswordHashSettingKey {
			t.Fatalf("Export leaked %s in settings table", auth.HouseholdPasswordHashSettingKey)
		}
	}
	exportedBytes, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(exportedBytes), srcHash) || strings.Contains(string(exportedBytes), auth.HouseholdPasswordHashSettingKey) {
		t.Fatalf("Export JSON payload contains household password hash or key")
	}

	// 2. Inject an untrusted household_password_hash row into the archive JSON and
	// verify both HTTP Apply and offline ApplyOffline preserve destination hash and ignore archive row.
	archive.Tables["settings"] = append(archive.Tables["settings"], map[string]any{
		"key":        auth.HouseholdPasswordHashSettingKey,
		"value_json": `"` + untrustedRow + `"`,
		"updated_at": now,
	})
	taintedBytes, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"http", "offline"} {
		t.Run(mode, func(t *testing.T) {
			dstDir := t.TempDir()
			dst, err := db.Open(ctx, db.Options{
				DataDir: dstDir, DatabasePath: filepath.Join(dstDir, "db", "media.sqlite"), AutoMigrate: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()

			if _, err := dst.Write().ExecContext(ctx, `
				INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)
			`, auth.HouseholdPasswordHashSettingKey, `"`+dstHash+`"`, now); err != nil {
				t.Fatal(err)
			}

			prepared, err := PrepareRestore(ctx, taintedBytes)
			if err != nil {
				t.Fatalf("PrepareRestore: %v", err)
			}

			if mode == "http" {
				if _, err := prepared.Apply(ctx, dst, filepath.Join(dstDir, "backups"), nil); err != nil {
					t.Fatalf("Apply: %v", err)
				}
			} else {
				if _, err := prepared.ApplyOffline(ctx, dst, filepath.Join(dstDir, "backups")); err != nil {
					t.Fatalf("ApplyOffline: %v", err)
				}
			}

			var gotHashJSON string
			if err := dst.Read().QueryRowContext(ctx,
				"SELECT value_json FROM settings WHERE key = ?",
				auth.HouseholdPasswordHashSettingKey,
			).Scan(&gotHashJSON); err != nil {
				t.Fatalf("destination household_password_hash missing after %s restore: %v", mode, err)
			}
			if gotHashJSON != `"`+dstHash+`"` {
				t.Fatalf("destination household_password_hash = %q, want %q", gotHashJSON, `"`+dstHash+`"`)
			}

			var gotTZ string
			if err := dst.Read().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&gotTZ); err != nil {
				t.Fatalf("restored timezone missing: %v", err)
			}
			if gotTZ != `"America/New_York"` {
				t.Fatalf("restored timezone = %q, want America/New_York", gotTZ)
			}
		})
	}
}

func TestArchiveRestorePre0014ConnectionsTargetProfileNameRoundTrip(t *testing.T) {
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
		INSERT INTO connections (id, provider_id, adapter, enabled, browser_profile_ref, target_profile_name, enabled_capabilities, health_state, health_detail, created_at, updated_at)
		VALUES ('conn-1', 'netflix', 'aside', 1, 'profile-ref', '프로필A', '["history","progress","watchlist"]', 'healthy', '', ?, ?);
	`, now, now); err != nil {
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

	// 1. Round-trip current-format archive preserves non-empty target_profile_name.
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
	var gotTarget string
	if err := dst.Read().QueryRowContext(ctx,
		"SELECT target_profile_name FROM connections WHERE id = 'conn-1'",
	).Scan(&gotTarget); err != nil {
		t.Fatal(err)
	}
	if gotTarget != "프로필A" {
		t.Fatalf("restored target_profile_name = %q, want %q", gotTarget, "프로필A")
	}
	roundTrip, err := Export(ctx, dst.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(roundTrip.Tables, archive.Tables) {
		t.Fatal("current-format archive round trip changed archived rows")
	}

	// 2. Pre-0014 archive omitting target_profile_name from connections rows must restore cleanly as "".
	var raw map[string]any
	if err := json.Unmarshal(exported, &raw); err != nil {
		t.Fatal(err)
	}
	tables := raw["tables"].(map[string]any)
	for _, item := range tables["connections"].([]any) {
		delete(item.(map[string]any), "target_profile_name")
	}
	pre0014Bytes, err := json.Marshal(raw)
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

	legacyPrepared, err := PrepareRestore(ctx, pre0014Bytes)
	if err != nil {
		t.Fatalf("PrepareRestore pre-0014 archive failed: %v", err)
	}
	if _, err := legacyPrepared.Apply(ctx, legacyDst, filepath.Join(legacyDstDir, "backups"), nil); err != nil {
		t.Fatalf("Apply pre-0014 archive failed: %v", err)
	}
	var legacyTarget string
	if err := legacyDst.Read().QueryRowContext(ctx,
		"SELECT target_profile_name FROM connections WHERE id = 'conn-1'",
	).Scan(&legacyTarget); err != nil {
		t.Fatal(err)
	}
	if legacyTarget != "" {
		t.Fatalf("pre-0014 restored target_profile_name = %q, want empty string", legacyTarget)
	}
}
