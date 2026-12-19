package sync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

type fakeClock struct {
	mu gosync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type runCall struct {
	conn string
	cap  Capability
}

// fakeRunner scripts per-capability outcomes and records every attempt.
type fakeRunner struct {
	t        *testing.T
	database *db.DB
	clock    *fakeClock

	seq      atomic.Int64
	mu       gosync.Mutex
	calls    []runCall
	behavior func(conn string, c Capability) (status string, health string, err error)
}

func (f *fakeRunner) RunCapabilities(ctx context.Context, id string, only []Capability) ([]CommitSummary, error) {
	f.mu.Lock()
	for _, c := range only {
		f.calls = append(f.calls, runCall{id, c})
	}
	behavior := f.behavior
	f.mu.Unlock()
	var out []CommitSummary
	for _, c := range only {
		status, health, err := "complete", "", error(nil)
		if behavior != nil {
			status, health, err = behavior(id, c)
		}
		if err != nil {
			return out, err
		}
		runID := fmt.Sprintf("run-%s-%s-%d", id, c, f.seq.Add(1))
		if status == "complete" || status == "partial" {
			if _, e := f.database.Write().ExecContext(context.WithoutCancel(ctx),
				`INSERT INTO sync_runs (id, connection_id, lease_token, capability, started_at, finished_at, status) VALUES (?, ?, 1, ?, ?, ?, ?)`,
				runID, id, string(c), f.clock.Now().Format(time.RFC3339Nano), f.clock.Now().Format(time.RFC3339Nano), status); e != nil {
				f.t.Errorf("insert sync run: %v", e)
			}
		}
		if health != "" {
			f.setHealth(ctx, id, health)
		}
		out = append(out, CommitSummary{SyncRunID: runID, ConnectionID: id, Status: status})
	}
	return out, nil
}

func (f *fakeRunner) setHealth(ctx context.Context, id, health string) {
	if _, err := f.database.WriteQueries().UpdateConnectionHealth(ctx, sqlc.UpdateConnectionHealthParams{
		HealthState: health, ID: id, UpdatedAt: f.clock.Now().Format(time.RFC3339),
	}); err != nil {
		f.t.Errorf("set health: %v", err)
	}
}

func (f *fakeRunner) callsFor(conn string) []runCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []runCall
	for _, c := range f.calls {
		if c.conn == conn {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeRunner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newTestScheduler(t *testing.T) (*Scheduler, *fakeRunner, *fakeClock, string) {
	t.Helper()
	database, connID, _ := openSyncTestDB(t)
	clock := &fakeClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	runner := &fakeRunner{t: t, database: database, clock: clock}
	s := NewScheduler(SchedulerOptions{
		DB: database, Runner: runner, Now: clock.Now,
		BackoffBase: time.Minute, BackoffMax: 4 * time.Minute,
	})
	return s, runner, clock, connID
}

func capsOf(calls []runCall) []Capability {
	var out []Capability
	for _, c := range calls {
		out = append(out, c.cap)
	}
	slices.Sort(out)
	return out
}

func TestSchedulerStartupCatchUpAndCadence(t *testing.T) {
	ctx := t.Context()
	s, runner, clock, connID := newTestScheduler(t)

	// Never-synced enabled capabilities are overdue at startup.
	s.CheckNow(ctx)
	if got, want := capsOf(runner.callsFor(connID)), []Capability{CapabilityHistory, CapabilityProgress, CapabilityWatchlist}; !slices.Equal(got, want) {
		t.Fatalf("startup catch-up = %v, want %v", got, want)
	}

	before := runner.count()
	s.CheckNow(ctx)
	if runner.count() != before {
		t.Fatalf("nothing should be due right after success; got %d extra runs", runner.count()-before)
	}

	// Daily history/progress become due; weekly watchlist does not.
	clock.Advance(25 * time.Hour)
	s.CheckNow(ctx)
	if got := capsOf(runner.callsFor(connID)[before:]); !slices.Equal(got, []Capability{CapabilityHistory, CapabilityProgress}) {
		t.Fatalf("after 25h = %v, want history+progress", got)
	}

	before = runner.count()
	clock.Advance(7 * 24 * time.Hour)
	s.CheckNow(ctx)
	if got := capsOf(runner.callsFor(connID)[before:]); !slices.Equal(got, []Capability{CapabilityHistory, CapabilityProgress, CapabilityWatchlist}) {
		t.Fatalf("after 8 days = %v, want all three", got)
	}
}

func TestSchedulerHonorsEnabledFlagsAndCapabilities(t *testing.T) {
	ctx := t.Context()
	s, runner, _, connID := newTestScheduler(t)
	q := s.opts.DB.WriteQueries()
	if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["watchlist","billing"]`,
	}); err != nil {
		t.Fatal(err)
	}
	s.CheckNow(ctx)
	if got := capsOf(runner.callsFor(connID)); !slices.Equal(got, []Capability{CapabilityWatchlist}) {
		t.Fatalf("calls = %v, want only watchlist (billing is manual-only)", got)
	}

	if _, err := s.opts.DB.Write().ExecContext(ctx, `UPDATE connections SET enabled = 0 WHERE id = ?`, connID); err != nil {
		t.Fatal(err)
	}
	s.opts.Now = func() time.Time { return time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC) }
	before := runner.count()
	s.CheckNow(ctx)
	if runner.count() != before {
		t.Fatal("disabled connection must never be scheduled")
	}
}

func TestSchedulerDetectsWallClockJumpAndCatchesUp(t *testing.T) {
	ctx := t.Context()
	s, runner, clock, connID := newTestScheduler(t)
	s.opts.Poll = time.Minute

	s.tick(ctx)
	s.Wait()
	before := runner.count()
	if s.WakeCount() != 0 {
		t.Fatal("first tick is not a wake")
	}
	clock.Advance(30 * time.Second)
	s.tick(ctx)
	s.Wait()
	if s.WakeCount() != 0 {
		t.Fatal("normal tick misdetected as wake")
	}

	// Laptop sleeps for 3 hours then 2 days: wall clock jumps, ticker had paused.
	clock.Advance(26 * time.Hour)
	s.tick(ctx)
	s.Wait()
	if s.WakeCount() != 1 {
		t.Fatalf("WakeCount = %d, want 1", s.WakeCount())
	}
	if got := capsOf(runner.callsFor(connID)[before:]); !slices.Equal(got, []Capability{CapabilityHistory, CapabilityProgress}) {
		t.Fatalf("wake catch-up = %v, want history+progress", got)
	}
}

func TestSchedulerRunLoopUsesInjectedTicker(t *testing.T) {
	s, runner, clock, connID := newTestScheduler(t)
	ticks := make(chan time.Time)
	s.opts.NewTicker = func(time.Duration) (<-chan time.Time, func()) { return ticks, func() {} }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()

	waitFor(t, func() bool { return len(runner.callsFor(connID)) == 3 })
	s.Wait()
	clock.Advance(25 * time.Hour)
	ticks <- clock.Now()
	waitFor(t, func() bool { return len(runner.callsFor(connID)) == 5 })
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestSchedulerBoundedExponentialBackoff(t *testing.T) {
	ctx := t.Context()
	s, runner, clock, connID := newTestScheduler(t)
	if _, err := s.opts.DB.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["history"]`,
	}); err != nil {
		t.Fatal(err)
	}
	var failing atomic.Bool
	failing.Store(true)
	runner.behavior = func(string, Capability) (string, string, error) {
		if failing.Load() {
			return "failed", "", nil
		}
		return "complete", "", nil
	}

	attempt := func(wantRuns int, why string) {
		t.Helper()
		s.CheckNow(ctx)
		if got := len(runner.callsFor(connID)); got != wantRuns {
			t.Fatalf("%s: runs = %d, want %d", why, got, wantRuns)
		}
	}
	attempt(1, "first attempt")
	attempt(1, "immediate retry suppressed (no hot loop)")
	clock.Advance(59 * time.Second)
	attempt(1, "still inside 1m backoff")
	clock.Advance(2 * time.Second)
	attempt(2, "after 1m")
	next, ok := s.BackoffUntil(connID, CapabilityHistory)
	if !ok || next.Sub(clock.Now()) != 2*time.Minute {
		t.Fatalf("second backoff = %v, want 2m", next.Sub(clock.Now()))
	}
	clock.Advance(2 * time.Minute)
	attempt(3, "after 2m")
	next, _ = s.BackoffUntil(connID, CapabilityHistory)
	if next.Sub(clock.Now()) != 4*time.Minute {
		t.Fatalf("third backoff = %v, want 4m", next.Sub(clock.Now()))
	}
	clock.Advance(4 * time.Minute)
	attempt(4, "after 4m")
	next, _ = s.BackoffUntil(connID, CapabilityHistory)
	if next.Sub(clock.Now()) != 4*time.Minute {
		t.Fatalf("backoff must be capped at 4m, got %v", next.Sub(clock.Now()))
	}

	// A manual trigger resets the backoff immediately.
	s.ResetBackoff(connID)
	attempt(5, "after manual reset")

	// Success clears backoff state.
	failing.Store(false)
	clock.Advance(5 * time.Minute)
	attempt(6, "recovery attempt")
	if _, backing := s.BackoffUntil(connID, CapabilityHistory); backing {
		t.Fatal("backoff must clear after success")
	}
}

func TestSchedulerPausesOnAuthRequiredAndCircuitOpen(t *testing.T) {
	for _, tc := range []struct {
		name   string
		health string
		status string
		err    error
	}{
		{"auth_required summary", "auth_required", "auth_required", nil},
		{"circuit_open after run", "circuit_open", "partial", nil},
		{"circuit_open error", "", "", ErrCircuitOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, runner, clock, connID := newTestScheduler(t)
			var paused atomic.Bool
			paused.Store(true)
			runner.behavior = func(string, Capability) (string, string, error) {
				if paused.Load() {
					return tc.status, tc.health, tc.err
				}
				return "complete", "healthy", nil
			}
			s.CheckNow(ctx)
			first := runner.count()
			if first == 0 {
				t.Fatal("expected an initial attempt")
			}
			if tc.err != nil {
				// ErrCircuitOpen means the DB flag is set; mirror what the runner saw.
				runner.setHealth(ctx, connID, "circuit_open")
			}
			for i := 0; i < 5; i++ {
				clock.Advance(30 * 24 * time.Hour)
				s.CheckNow(ctx)
			}
			if runner.count() != first {
				t.Fatalf("paused connection retried: %d runs, want %d", runner.count(), first)
			}

			// User fixes auth / confirms breaker: scheduling resumes.
			paused.Store(false)
			runner.setHealth(ctx, connID, "healthy")
			s.CheckNow(ctx)
			if runner.count() <= first {
				t.Fatal("scheduling must resume once health is restored")
			}
		})
	}
}

func TestSchedulerRunDrainsOnCancel(t *testing.T) {
	s, runner, _, connID := newTestScheduler(t)
	started := make(chan struct{})
	var exited atomic.Bool
	runner.behavior = nil
	s.opts.Runner = blockingRunner{started: started, exited: &exited}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run leaked: did not return after cancel")
	}
	if !exited.Load() {
		t.Fatal("in-flight run goroutine was not drained before Run returned")
	}
	_ = connID
}

type blockingRunner struct {
	started chan struct{}
	exited  *atomic.Bool
}

func (b blockingRunner) RunCapabilities(ctx context.Context, _ string, _ []Capability) ([]CommitSummary, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	b.exited.Store(true)
	return nil, ctx.Err()
}

func TestSchedulerRunOnce(t *testing.T) {
	ctx := t.Context()
	s, runner, clock, connID := newTestScheduler(t)

	rep, err := s.RunOnce(ctx, OnceRequest{ConnectionID: connID, Capability: CapabilityHistory})
	if err != nil || len(rep.Results) != 1 || rep.Results[0].Status != "complete" || rep.Failed() {
		t.Fatalf("report = %+v err=%v", rep, err)
	}
	// Not due anymore: due-only run reports nothing; --force runs everything enabled.
	rep, _ = s.RunOnce(ctx, OnceRequest{})
	if len(rep.Results) != 2 { // progress + watchlist never ran
		t.Fatalf("due run results = %+v, want progress+watchlist", rep.Results)
	}
	before := runner.count()
	rep, _ = s.RunOnce(ctx, OnceRequest{})
	if len(rep.Results) != 0 || runner.count() != before {
		t.Fatal("nothing should be due")
	}
	rep, _ = s.RunOnce(ctx, OnceRequest{Force: true})
	if len(rep.Results) != 3 {
		t.Fatalf("force results = %+v, want 3", rep.Results)
	}
	if _, err := s.RunOnce(ctx, OnceRequest{ConnectionID: "missing"}); !errors.Is(err, ErrConnectionNotFound) {
		t.Fatalf("missing connection err = %v", err)
	}
	rep, _ = s.RunOnce(ctx, OnceRequest{ConnectionID: connID, Capability: CapabilityBilling})
	if !rep.Failed() {
		t.Fatalf("disabled capability should fail: %+v", rep)
	}
	if _, err := s.RunOnce(ctx, OnceRequest{Capability: "bogus"}); err == nil {
		t.Fatal("invalid capability must be rejected")
	}
	_ = clock
}
