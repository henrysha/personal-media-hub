package sync

import (
	"context"
	"errors"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func addTestConnection(t *testing.T, database *db.DB, id, provider, profileRef, caps string) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if err := database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID: id, ProviderID: provider, Adapter: "aside", Enabled: 1, BrowserProfileRef: profileRef,
			HealthState: "unknown", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		_, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
			ID: id, EnabledCapabilities: caps,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// probeRuntime reports per-browser-profile concurrency and can hold runs open.
type probeRuntime struct {
	profile string
	probe   *runtimeProbe
}

type runtimeProbe struct {
	mu      gosync.Mutex
	active  map[string]int
	maxSeen map[string]int
	total   atomic.Int32
	entered chan string
	release chan struct{}
}

func newRuntimeProbe() *runtimeProbe {
	return &runtimeProbe{active: map[string]int{}, maxSeen: map[string]int{}, entered: make(chan string, 16), release: make(chan struct{})}
}

func (r probeRuntime) Run(ctx context.Context, _ string, _ CollectInput) (CollectionResult, error) {
	p := r.probe
	p.mu.Lock()
	p.active[r.profile]++
	p.maxSeen[r.profile] = max(p.maxSeen[r.profile], p.active[r.profile])
	p.mu.Unlock()
	p.total.Add(1)
	p.entered <- r.profile
	select {
	case <-p.release:
	case <-ctx.Done():
	}
	p.mu.Lock()
	p.active[r.profile]--
	p.mu.Unlock()
	return CollectionResult{}, errors.New("probe collector finished")
}

func newProbeRunner(database *db.DB, probe *runtimeProbe) ManualRunner {
	return ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, time.Now),
		Runtime: func(c sqlc.Connection) BrowserRuntime {
			return probeRuntime{profile: c.BrowserProfileRef, probe: probe}
		},
	}
}

func TestSingleFlightSerializesScheduledAndManualOnSharedBrowserProfile(t *testing.T) {
	ctx := t.Context()
	database, connA, _ := openSyncTestDB(t) // profile "streaming"
	addTestConnection(t, database, "conn_disney", "disney-plus", "streaming", `["progress"]`)
	probe := newRuntimeProbe()
	runner := newProbeRunner(database, probe)

	sched := NewScheduler(SchedulerOptions{DB: database, Runner: runner})
	if _, err := database.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connA, EnabledCapabilities: `["history"]`,
	}); err != nil {
		t.Fatal(err)
	}

	// Scheduled run (both connections are overdue) plus concurrent manual runs.
	var wg gosync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); sched.CheckNow(ctx) }()
	for _, id := range []string{connA, "conn_disney"} {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = runner.Run(ctx, id) }()
	}

	// Exactly one browser invocation may be active at a time on this profile.
	<-probe.entered
	time.Sleep(100 * time.Millisecond)
	probe.mu.Lock()
	active := probe.active["streaming"]
	probe.mu.Unlock()
	if active != 1 {
		t.Fatalf("active invocations on shared profile = %d, want 1", active)
	}
	close(probe.release)
	wg.Wait()
	if probe.maxSeen["streaming"] != 1 {
		t.Fatalf("max concurrent invocations on shared profile = %d, want 1", probe.maxSeen["streaming"])
	}
	if probe.total.Load() < 3 {
		t.Fatalf("expected all triggers to run eventually, got %d", probe.total.Load())
	}
}

func TestSingleFlightRunsDistinctBrowserProfilesInParallel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	database, connA, _ := openSyncTestDB(t)
	addTestConnection(t, database, "conn_disney", "disney-plus", "other-profile", `["progress"]`)
	probe := newRuntimeProbe()
	runner := newProbeRunner(database, probe)

	var wg gosync.WaitGroup
	for _, id := range []string{connA, "conn_disney"} {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = runner.Run(ctx, id) }()
	}
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case p := <-probe.entered:
			seen[p] = true
		case <-ctx.Done():
			t.Fatal("distinct browser profiles did not run concurrently")
		}
	}
	close(probe.release)
	wg.Wait()
}
