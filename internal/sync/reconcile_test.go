package sync

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func TestWatchlistCircuitBreakers(t *testing.T) {
	ctx := context.Background()
	database, connID, _ := openSyncTestDB(t)
	now := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	sink := NewLocalDBSyncSink(database, clock)
	leases := NewLeaseManager(database, clock)
	q := database.ReadQueries()
	assertion := &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/watchlist"}

	var items []WatchlistObservation
	for i := 0; i < 7; i++ {
		titleID := fmt.Sprintf("fixture-title-%d", i)
		if _, err := database.WriteQueries().UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: titleID, Title: titleID, Type: "movie", MetadataJson: "{}", FetchedAt: now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		items = append(items, WatchlistObservation{ExternalProfileKey: "main", TitleID: titleID})
	}
	batch := func(id string, items []WatchlistObservation) ValidatedBatch {
		return ValidatedBatch{
			SyncRunID: id, Capability: CapabilityWatchlist, Status: StatusComplete, Assertion: assertion,
			SnapshotProfileKey: "main", StartedAt: now, FinishedAt: now, ReleaseLease: true,
			WatchlistItems: items,
		}
	}
	commit := func(batch ValidatedBatch) (LeaseFence, CommitSummary) {
		t.Helper()
		now = now.Add(time.Second)
		fence, _, err := leases.Acquire(ctx, connID, "fixture-worker", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		summary, err := sink.Commit(ctx, fence, batch)
		if err != nil {
			t.Fatal(err)
		}
		return fence, summary
	}
	assertState := func(active int, health string) {
		t.Helper()
		profile, err := q.GetProviderProfileByExternalKey(ctx, sqlc.GetProviderProfileByExternalKeyParams{
			ConnectionID: connID, ExternalProfileKey: "main",
		})
		if err != nil {
			t.Fatal(err)
		}
		items, err := q.ListActiveProviderWatchlistItems(ctx, profile.ID)
		if err != nil || len(items) != active {
			t.Fatalf("active watchlist count = %d, %v, want %d", len(items), err, active)
		}
		conn, err := q.GetConnection(ctx, connID)
		if err != nil || conn.HealthState != health {
			t.Fatalf("connection health = %s, %v, want %s", conn.HealthState, err, health)
		}
	}
	resolve := func(action, runID string) {
		t.Helper()
		if err := database.WithWriteQueries(ctx, func(ctx context.Context, tx *sqlc.Queries) error {
			conn, err := tx.GetConnection(ctx, connID)
			if err != nil {
				return err
			}
			return ResolveCircuitBreaker(ctx, tx, conn, action, runID, now.Format(time.RFC3339))
		}); err != nil {
			t.Fatal(err)
		}
	}

	initial := batch("initial", items[:4])
	initial.ProviderProfiles = []ProviderProfileObservation{{ExternalProfileKey: "main"}}
	commit(initial)
	assertState(4, "healthy")
	_, empty := commit(batch("unverified-empty", nil))
	if empty.Status != string(StatusFailed) || empty.WatchlistRemoved != 0 {
		t.Fatalf("unverified empty result: %+v", empty)
	}
	run, err := q.GetSyncRun(ctx, empty.SyncRunID)
	if err != nil || !strings.Contains(run.WarningsJson, EmptyDOMWarning) || !run.SanitizedError.Valid {
		t.Fatalf("missing empty diagnostic: %+v, %v", run, err)
	}
	assertState(4, "circuit_open")
	resolve("reset", "")

	for _, status := range []CollectionStatus{StatusAuthRequired, StatusComplete} {
		bad := batch("invalid-"+string(status), items[5:])
		bad.Status = status
		bad.WatchlistItems = []WatchlistObservation{{ExternalProfileKey: "main", TitleID: "missing-catalog-id"}}
		_, summary := commit(bad)
		if summary.WatchlistUpserted != 0 || summary.WatchlistRemoved != 0 {
			t.Fatalf("unsafe batch mutated provider memberships: %+v", summary)
		}
		if status == StatusAuthRequired {
			assertState(4, "auth_required")
		} else {
			assertState(4, "degraded")
		}
	}

	verified := batch("verified-empty", nil)
	verified.Assertion = &PageAssertion{AuthenticatedMarkerSeen: true, EmptyStateSentinelSeen: true, ObservedURL: assertion.ObservedURL}
	_, empty = commit(verified)
	if empty.Status != string(StatusComplete) || empty.WatchlistRemoved != 4 {
		t.Fatalf("verified empty result: %+v", empty)
	}
	assertState(0, "healthy")

	commit(batch("repopulated", items[:6]))
	_, half := commit(batch("exactly-half", items[:3]))
	if half.Status != string(StatusComplete) || half.WatchlistRemoved != 3 {
		t.Fatalf("exactly half should not trip breaker: %+v", half)
	}
	assertState(3, "healthy")

	commit(batch("restore-six", items[:6]))
	drop := batch("mass-drop", []WatchlistObservation{items[0], items[1], items[6]})
	fence, pending := commit(drop)
	if pending.Status != string(StatusPartial) || pending.WatchlistRemoved != 0 || pending.WatchlistPending != 4 {
		t.Fatalf("mass-drop result: %+v", pending)
	}
	assertState(7, "circuit_open")
	run, err = q.GetSyncRun(ctx, pending.SyncRunID)
	if err != nil || !strings.Contains(run.WarningsJson, MassDropWarning) {
		t.Fatalf("missing mass-drop diagnostic: %+v, %v", run, err)
	}
	replayed, err := sink.Commit(ctx, fence, drop)
	if err != nil || replayed != pending {
		t.Fatalf("receipt replay = %+v, %v, want %+v", replayed, err, pending)
	}

	// New observations may arrive while a proposal is pending. Reappearing
	// items must survive confirmation even when named in the original review.
	_, blocked := commit(batch("later-snapshot", []WatchlistObservation{items[2]}))
	if blocked.WatchlistRemoved != 0 || blocked.Status != string(StatusPartial) {
		t.Fatalf("subsequent snapshot bypassed breaker: %+v", blocked)
	}
	resolve("confirm", drop.SyncRunID)
	assertState(4, "unknown")
}
