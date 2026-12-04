package sync

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func TestSinkRejectsDisabledOrMixedCapabilities(t *testing.T) {
	db, connID, titleID := openSyncTestDB(t)
	ctx := context.Background()
	clock := time.Now
	fence, _, err := NewLeaseManager(db, clock).Acquire(ctx, connID, "worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["watchlist"]`,
	}); err != nil {
		t.Fatal(err)
	}
	before, err := db.ReadQueries().GetConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	batch := ValidatedBatch{
		SyncRunID: "test-run", Capability: CapabilityHistory, Status: StatusComplete,
		StartedAt: clock(), FinishedAt: clock(), ReleaseLease: true,
		Assertion:        &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com"},
		ProviderProfiles: []ProviderProfileObservation{{ExternalProfileKey: "main"}},
	}
	sink := NewLocalDBSyncSink(db, clock)
	if _, err := sink.Commit(ctx, fence, batch); !errors.Is(err, ErrCapabilityDisabled) {
		t.Fatalf("disabled capability: %v", err)
	}
	batch.Capability = CapabilityWatchlist
	batch.WatchlistItems = []WatchlistObservation{{ExternalProfileKey: "main", TitleID: titleID}}
	batch.PlaybackSnapshots = []PlaybackSnapshotObservation{{ExternalProfileKey: "main", TitleID: titleID}}
	if _, err := sink.Commit(ctx, fence, batch); !errors.Is(err, ErrMixedCapabilities) {
		t.Fatalf("mixed observation records: %v", err)
	}
	batch.PlaybackSnapshots = nil
	batch.StagedRecords = []StagedObservation{{SourceKey: "mixed-record", SanitizedPayloadJSON: json.RawMessage(`{"watched_date":"2026-06-01"}`)}}
	if _, err := sink.Commit(ctx, fence, batch); !errors.Is(err, ErrMixedCapabilities) {
		t.Fatalf("mixed staged record: %v", err)
	}
	assertSyncTableCounts(t, db, 0)
	after, err := db.ReadQueries().GetConnection(ctx, connID)
	if err != nil || after != before {
		t.Fatalf("rejected batch changed connection: %+v, %v", after, err)
	}
}

type browserRuntimeFunc func(context.Context, string, CollectInput) (CollectionResult, error)

func (f browserRuntimeFunc) Run(ctx context.Context, scriptID string, in CollectInput) (CollectionResult, error) {
	return f(ctx, scriptID, in)
}

func TestManualRunnerSingleFlightByBrowserProfile(t *testing.T) {
	db, first, _ := openSyncTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now()
	for id, browserProfile := range map[string]string{"same": "streaming", "different": "another-browser"} {
		if _, err := db.WriteQueries().CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID: id, ProviderID: "netflix", Enabled: 1, Adapter: "aside", BrowserProfileRef: browserProfile,
			HealthState: "unknown", CreatedAt: now.Format(time.RFC3339), UpdatedAt: now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{first, "same", "different"} {
		if _, err := db.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
			ID: id, EnabledCapabilities: `["watchlist"]`,
		}); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan string, 3)
	unblock := make(chan struct{})
	runner := ManualRunner{DB: db, Sink: NewLocalDBSyncSink(db, time.Now), Now: time.Now,
		Runtime: func(conn sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(ctx context.Context, _ string, _ CollectInput) (CollectionResult, error) {
				started <- conn.ID
				if conn.ID == first {
					select {
					case <-unblock:
					case <-ctx.Done():
						return CollectionResult{}, ctx.Err()
					}
				}
				return CollectionResult{
					Status: StatusComplete, Records: []json.RawMessage{}, ObservedAt: time.Now(),
					Assertion: PageAssertion{AuthenticatedMarkerSeen: true, EmptyStateSentinelSeen: true, ObservedURL: "https://example.com"},
				}, nil
			})
		},
	}
	results := make(chan error, 3)
	run := func(id string) {
		go func() {
			_, err := runner.Run(ctx, id)
			results <- err
		}()
	}
	expectStart := func(expected string) {
		t.Helper()
		select {
		case id := <-started:
			if id != expected {
				t.Fatalf("started %q, want %q", id, expected)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %q", expected)
		}
	}
	run(first)
	expectStart(first)
	run("same")
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		browserProfiles.Lock()
		queued := browserProfiles.gates["streaming"].users == 2
		browserProfiles.Unlock()
		if queued {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("connection sharing the browser profile did not queue")
		}
	}
	run("different")
	expectStart("different")
	close(unblock)
	expectStart("same")
	for range 3 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("sync run did not complete")
		}
	}
}
