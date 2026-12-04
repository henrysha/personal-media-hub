package sync

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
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
		if err == nil {
			_, err = q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
				ID: connID, EnabledCapabilities: `["history","progress","watchlist"]`,
			})
		}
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

func TestLocalDBSyncSink_QueuedCommitUsesPostLockTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	database, connID, _ := openSyncTestDB(t)
	var clock atomic.Int64
	clock.Store(1_800_000_000)
	now := func() time.Time { return time.Unix(clock.Load(), 0) }
	leases := NewLeaseManager(database, now)
	fence, expiresAt, err := leases.Acquire(ctx, connID, "worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	before, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := database.BeginImmediate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()

	waitCount := database.Write().Stats().WaitCount
	batch := ValidatedBatch{
		SyncRunID: "queued-run", Capability: CapabilityHistory,
		StartedAt: now(), FinishedAt: now(), Status: StatusComplete,
		ProviderProfiles: []ProviderProfileObservation{{ExternalProfileKey: "main"}},
	}
	sink := NewLocalDBSyncSink(database, now)
	result := make(chan error, 1)
	go func() {
		_, err := sink.Commit(ctx, fence, batch)
		result <- err
	}()
	for database.Write().Stats().WaitCount == waitCount {
		if ctx.Err() != nil {
			t.Fatal("commit never queued behind the immediate transaction")
		}
		time.Sleep(time.Millisecond)
	}
	clock.Store(expiresAt.Add(time.Second).Unix())
	if err := lock.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrLeaseFenced) {
		t.Fatalf("queued Commit error = %v, want ErrLeaseFenced", err)
	}
	after, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil || after != before {
		t.Fatalf("queued commit changed connection from %+v to %+v, err = %v", before, after, err)
	}
	assertSyncTableCounts(t, database, 0)
}

func TestLocalDBSyncSink_CommitRetry(t *testing.T) {
	ctx := context.Background()
	database, connID, titleID := openSyncTestDB(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	leases := NewLeaseManager(database, clock)
	fence, _, err := leases.Acquire(ctx, connID, "worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	batch := ValidatedBatch{
		SyncRunID: "stable-run", Capability: CapabilityProgress,
		StartedAt: now, FinishedAt: now, Status: StatusComplete,
		Assertion:         &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/list"},
		ProviderProfiles:  []ProviderProfileObservation{{ExternalProfileKey: "main"}},
		StagedRecords:     []StagedObservation{{SourceKey: "item", SanitizedPayloadJSON: json.RawMessage(`{"item":true}`)}},
		PlaybackSnapshots: []PlaybackSnapshotObservation{{ExternalProfileKey: "main", TitleID: titleID}},
	}
	sink := NewLocalDBSyncSink(database, clock)
	missingID := batch
	missingID.SyncRunID = ""
	if _, err := sink.Commit(ctx, fence, missingID); err == nil {
		t.Fatal("Commit accepted a missing sync_run_id")
	}
	summary, err := sink.Commit(ctx, fence, batch)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	retry, err := sink.Commit(ctx, fence, batch)
	if err != nil || retry != summary {
		t.Fatalf("retry = %+v, %v, want %+v", retry, err, summary)
	}
	conn, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil || conn.UpdatedAt != batch.FinishedAt.Format(time.RFC3339) {
		t.Fatalf("retry changed connection updated_at to %q, err = %v", conn.UpdatedAt, err)
	}

	changed := batch
	changed.StagedRecords = []StagedObservation{{SourceKey: "different-item"}}
	if _, err := sink.Commit(ctx, fence, changed); !errors.Is(err, ErrSyncRunConflict) {
		t.Fatalf("changed batch error = %v, want ErrSyncRunConflict", err)
	}
	if _, err := database.Write().ExecContext(ctx, `
		INSERT INTO connections (id, provider_id, adapter, created_at, updated_at)
		SELECT 'other-conn', provider_id, adapter, created_at, updated_at
		FROM connections WHERE id = ?`, connID); err != nil {
		t.Fatal(err)
	}
	otherFence, _, err := leases.Acquire(ctx, "other-conn", "worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Commit(ctx, otherFence, batch); !errors.Is(err, ErrSyncRunConflict) {
		t.Fatalf("other connection error = %v, want ErrSyncRunConflict", err)
	}
	assertSyncTableCounts(t, database, 1)

	repeatedObservation := batch
	repeatedObservation.SyncRunID = "resampled-run"
	repeatedObservation.StagedRecords = nil
	resampled, err := sink.Commit(ctx, fence, repeatedObservation)
	if err != nil || resampled.SnapshotsInserted != 0 {
		t.Fatalf("repeated playback observation inserted a duplicate: %+v, %v", resampled, err)
	}
}

func assertSyncTableCounts(t *testing.T, database *db.DB, want int) {
	t.Helper()
	for _, table := range []string{"sync_runs", "provider_profiles", "import_records", "playback_snapshots"} {
		var count int
		if err := database.Read().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != want {
			t.Errorf("%s count = %d, err = %v, want %d", table, count, err, want)
		}
	}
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
		SyncRunID:    "sleep-wake-run",
		Capability:   CapabilityWatchlist,
		StartedAt:    currentTime.Add(-2 * time.Minute),
		FinishedAt:   currentTime,
		Status:       StatusComplete,
		Assertion:    &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/list"},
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
	validBatch.PlaybackSnapshots = nil
	validBatch.WatchlistItems = []WatchlistObservation{
		{ExternalProfileKey: "prof-live", TitleID: titleID, ExternalItemKey: "81040344"},
	}

	summary, err := sink.Commit(ctx, fenceB, validBatch)
	if err != nil {
		t.Fatalf("valid Commit err: %v", err)
	}
	if summary.LeaseToken != 2 || !summary.LeaseReleased || summary.ProfilesUpserted != 1 || summary.RecordsStaged != 1 || summary.SnapshotsInserted != 0 || summary.WatchlistUpserted != 1 {
		t.Fatalf("unexpected CommitSummary: %+v", summary)
	}

	released, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil || released.LeaseOwner.Valid || released.LeaseExpiresAt.Valid {
		t.Fatalf("expected released connection, got %+v, err = %v", released, err)
	}
	currentTime = currentTime.Add(2 * time.Minute)
	retry, err := sink.Commit(ctx, fenceB, validBatch)
	if err != nil || retry != summary {
		t.Fatalf("released lease retry = %+v, %v, want %+v", retry, err, summary)
	}
	newRun := validBatch
	newRun.SyncRunID = "run-after-release"
	changedBatch := validBatch
	changedBatch.Status = StatusPartial
	wrongOwner := fenceB
	wrongOwner.LeaseOwner = fenceA.LeaseOwner
	for _, tc := range []struct {
		name  string
		fence LeaseFence
		batch ValidatedBatch
	}{
		{"new run", fenceB, newRun},
		{"changed payload", fenceB, changedBatch},
		{"different owner with same token", wrongOwner, validBatch},
		{"different token with same owner", LeaseFence{ConnectionID: connID, LeaseOwner: fenceB.LeaseOwner, LeaseToken: fenceA.LeaseToken}, validBatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sink.Commit(ctx, tc.fence, tc.batch)
			if !errors.Is(err, ErrLeaseFenced) || got != (CommitSummary{}) {
				t.Fatalf("Commit = %+v, %v, want no summary and ErrLeaseFenced", got, err)
			}
		})
	}
	afterRetry, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil || afterRetry != released {
		t.Fatalf("retry changed released connection from %+v to %+v, err = %v", released, afterRetry, err)
	}
	assertCount("sync_runs", 1)
	assertCount("provider_profiles", 1)
	assertCount("import_records", 1)
	assertCount("playback_snapshots", 0)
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
