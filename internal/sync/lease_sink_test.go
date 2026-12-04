package sync

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func openSyncTestDB(t *testing.T) (*db.DB, string, string) {
	t.Helper()
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	database, err := db.Open(ctx, db.Options{
		DataDir:      dataDir,
		DatabasePath: filepath.Join(dataDir, "db", "media.sqlite"),
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	const connID = "conn_netflix"
	const titleID = "title_squid_game"

	if err := database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID:                connID,
			ProviderID:        "netflix",
			Adapter:           "aside",
			Enabled:           1,
			BrowserProfileRef: "streaming",
			LeaseToken:        0,
			HealthState:       "unknown",
			CreatedAt:         now,
			UpdatedAt:         now,
		})
		return err
	}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if _, err := database.Write().ExecContext(ctx,
		`INSERT INTO media_titles (id, type, title, original_title, original_language, metadata_json, fetched_at) VALUES (?, 'tv', 'Squid Game', '오징어 게임', 'ko', '{}', ?)`,
		titleID, now,
	); err != nil {
		t.Fatalf("seed media_title: %v", err)
	}
	return database, connID, titleID
}

func TestLeaseManager_SleepWakeTakeoverAndLocalDBSyncSinkFencing(t *testing.T) {
	ctx := context.Background()
	database, connID, titleID := openSyncTestDB(t)

	currentTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return currentTime }

	leases := NewLeaseManager(database, clock)
	sink := NewLocalDBSyncSink(database, clock)

	// 1. Worker A acquires lease (token=1, TTL=60s).
	fenceA, _, err := leases.Acquire(ctx, connID, "worker-a", 60*time.Second)
	if err != nil {
		t.Fatalf("Acquire worker-a: %v", err)
	}
	if fenceA.LeaseToken != 1 {
		t.Fatalf("fenceA.LeaseToken = %d, want 1", fenceA.LeaseToken)
	}

	// 2. Worker B cannot acquire while lease is active.
	if _, _, err := leases.Acquire(ctx, connID, "worker-b", 60*time.Second); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("Acquire while held err = %v, want ErrLeaseHeld", err)
	}

	// 3. Worker A renews lease at +30s (expires at +90s).
	currentTime = currentTime.Add(30 * time.Second)
	if _, err := leases.Renew(ctx, fenceA, 60*time.Second); err != nil {
		t.Fatalf("Renew worker-a: %v", err)
	}

	// 4. Simulate macOS laptop sleep: clock jumps +120s past lease_expires_at.
	currentTime = currentTime.Add(120 * time.Second)

	// Worker B takes over expired lease -> monotonic token=2.
	fenceB, _, err := leases.Acquire(ctx, connID, "worker-b", 60*time.Second)
	if err != nil {
		t.Fatalf("Acquire worker-b after sleep: %v", err)
	}
	if fenceB.LeaseToken != 2 {
		t.Fatalf("fenceB.LeaseToken = %d, want 2", fenceB.LeaseToken)
	}

	// 5. Awakened Worker A tries to commit with stale token=1 -> MUST abort with ErrLeaseFenced and ZERO writes!
	progress := int64(420)
	duration := int64(3600)
	staleBatch := ValidatedBatch{
		Capability:   CapabilityWatchlist,
		StartedAt:    currentTime.Add(-2 * time.Minute),
		FinishedAt:   currentTime,
		Status:       StatusComplete,
		ReleaseLease: true,
		ProviderProfiles: []ProviderProfileObservation{
			{ExternalProfileKey: "prof-stale", DisplayName: "Stale Profile"},
		},
		StagedRecords: []StagedObservation{
			{SourceKey: "stale-1", ExternalProfileKey: "prof-stale", SanitizedPayloadJSON: json.RawMessage(`{"title":"Squid Game"}`)},
		},
		PlaybackSnapshots: []PlaybackSnapshotObservation{
			{ExternalProfileKey: "prof-stale", TitleID: titleID, ProgressSeconds: &progress, DurationSeconds: &duration, ObservedAt: currentTime},
		},
		WatchlistItems: []WatchlistObservation{
			{ExternalProfileKey: "prof-stale", TitleID: titleID, ExternalItemKey: "81040344"},
		},
	}
	if _, err := sink.Commit(ctx, fenceA, staleBatch); !errors.Is(err, ErrLeaseFenced) {
		t.Fatalf("stale Commit err = %v, want ErrLeaseFenced", err)
	}

	// Assert ZERO database writes occurred from Worker A's fenced commit.
	assertCount := func(table string, want int) {
		t.Helper()
		var got int
		if err := database.Read().QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&got); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if got != want {
			t.Errorf("COUNT(%s) = %d, want %d", table, got, want)
		}
	}
	assertCount("sync_runs", 0)
	assertCount("provider_profiles", 0)
	assertCount("import_records", 0)
	assertCount("playback_snapshots", 0)
	assertCount("provider_watchlist_items", 0)

	conn, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil {
		t.Fatalf("GetConnection: %v", err)
	}
	if conn.LeaseOwner.String != "worker-b" || conn.LeaseToken != 2 || conn.HealthState != "unknown" {
		t.Fatalf("stale commit mutated connection: %+v", conn)
	}

	// 6. Worker B commits with valid token=2 -> succeeds atomically and releases lease.
	validBatch := staleBatch
	validBatch.ProviderProfiles = []ProviderProfileObservation{
		{ExternalProfileKey: "prof-live", DisplayName: "Live Profile"},
	}
	validBatch.StagedRecords = []StagedObservation{
		{SourceKey: "live-1", ExternalProfileKey: "prof-live", SanitizedPayloadJSON: json.RawMessage(`{"title":"Squid Game"}`), MatchStatus: "matched", MatchedTitleID: titleID},
	}
	validBatch.PlaybackSnapshots = []PlaybackSnapshotObservation{
		{ExternalProfileKey: "prof-live", TitleID: titleID, ProgressSeconds: &progress, DurationSeconds: &duration, ObservedAt: currentTime},
	}
	validBatch.WatchlistItems = []WatchlistObservation{
		{ExternalProfileKey: "prof-live", TitleID: titleID, ExternalItemKey: "81040344"},
	}

	summary, err := sink.Commit(ctx, fenceB, validBatch)
	if err != nil {
		t.Fatalf("valid Commit err: %v", err)
	}
	if summary.LeaseToken != 2 || !summary.LeaseReleased || summary.ProfilesUpserted != 1 || summary.RecordsStaged != 1 || summary.SnapshotsInserted != 1 || summary.WatchlistUpserted != 1 {
		t.Fatalf("unexpected CommitSummary: %+v", summary)
	}
	assertCount("sync_runs", 1)
	assertCount("provider_profiles", 1)
	assertCount("import_records", 1)
	assertCount("playback_snapshots", 1)
	assertCount("provider_watchlist_items", 1)

	// 7. Next acquire after release must monotonically advance token to 3.
	fenceC, _, err := leases.Acquire(ctx, connID, "worker-c", 60*time.Second)
	if err != nil {
		t.Fatalf("Acquire worker-c after release: %v", err)
	}
	if fenceC.LeaseToken != 3 {
		t.Fatalf("fenceC.LeaseToken = %d, want 3", fenceC.LeaseToken)
	}
	if err := leases.Release(ctx, fenceC); err != nil {
		t.Fatalf("Release worker-c: %v", err)
	}
}
