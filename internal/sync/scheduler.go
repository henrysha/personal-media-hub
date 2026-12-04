package sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	// InternalSyncTriggerPath is the HMAC-authenticated endpoint `mediahub sync --once`
	// uses to hand a one-shot run to the live daemon.
	InternalSyncTriggerPath = "/api/internal/sync-trigger"

	// DefaultSchedulerPoll is how often due work is re-evaluated. A short poll bounds
	// the catch-up latency after macOS sleep because Go tickers pause while asleep.
	DefaultSchedulerPoll = time.Minute
	// DefaultBackoffBase and DefaultBackoffMax bound per-(connection, capability) retries.
	DefaultBackoffBase = 5 * time.Minute
	DefaultBackoffMax  = 6 * time.Hour
)

// DefaultCadence returns the automatic refresh interval for a capability.
// Zero means the capability is only ever collected manually.
func DefaultCadence(c Capability) time.Duration {
	switch c {
	case CapabilityHistory, CapabilityProgress:
		return 24 * time.Hour
	case CapabilityWatchlist:
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}

// CapabilityRunner executes one capability of one connection under the shared
// browser-profile gate and fenced lease. ManualRunner satisfies it.
type CapabilityRunner interface {
	RunCapabilities(ctx context.Context, connectionID string, only []Capability) ([]CommitSummary, error)
}

// SchedulerOptions configures a Scheduler.
type SchedulerOptions struct {
	DB     *db.DB
	Runner CapabilityRunner
	Logger *slog.Logger
	// Now must return wall-clock time. The default strips the monotonic reading so
	// macOS sleep is visible as a jump.
	Now func() time.Time
	// NewTicker is injectable for tests; it returns a tick channel and a stop func.
	NewTicker   func(d time.Duration) (<-chan time.Time, func())
	Poll        time.Duration
	BackoffBase time.Duration
	BackoffMax  time.Duration
	// Cadence overrides DefaultCadence when non-nil.
	Cadence func(Capability) time.Duration
}

type taskKey struct {
	connectionID string
	capability   Capability
}

type backoffState struct {
	failures int
	failedAt time.Time
	nextAt   time.Time
}

// Scheduler is the in-process scheduler and single-flight runner front end.
type Scheduler struct {
	opts SchedulerOptions

	mu       sync.Mutex
	backoff  map[taskKey]backoffState
	inflight map[string]struct{}
	paused   map[string]string
	lastTick time.Time
	wakes    int

	wg sync.WaitGroup
}

// NewScheduler applies defaults and returns a Scheduler.
func NewScheduler(opts SchedulerOptions) *Scheduler {
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().Round(0) }
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Poll <= 0 {
		opts.Poll = DefaultSchedulerPoll
	}
	if opts.BackoffBase <= 0 {
		opts.BackoffBase = DefaultBackoffBase
	}
	if opts.BackoffMax < opts.BackoffBase {
		opts.BackoffMax = max(DefaultBackoffMax, opts.BackoffBase)
	}
	if opts.Cadence == nil {
		opts.Cadence = DefaultCadence
	}
	if opts.NewTicker == nil {
		opts.NewTicker = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		}
	}
	return &Scheduler{
		opts:     opts,
		backoff:  make(map[taskKey]backoffState),
		inflight: make(map[string]struct{}),
		paused:   make(map[string]string),
	}
}

// Run checks for overdue work immediately, then on every poll tick until ctx is
// cancelled. It returns only after all in-flight runs have finished.
func (s *Scheduler) Run(ctx context.Context) {
	defer s.wg.Wait()
	ticks, stop := s.opts.NewTicker(s.opts.Poll)
	defer stop()

	s.opts.Logger.Info("sync scheduler started", "poll", s.opts.Poll.String())
	s.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			s.opts.Logger.Info("sync scheduler stopping")
			return
		case <-ticks:
			s.tick(ctx)
		}
	}
}

// Wait blocks until all dispatched runs have finished.
func (s *Scheduler) Wait() { s.wg.Wait() }

// WakeCount reports how many wall-clock jumps (sleep/wake) were detected.
func (s *Scheduler) WakeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.wakes
}

// tick detects wall-clock jumps and dispatches overdue work.
func (s *Scheduler) tick(ctx context.Context) {
	now := s.opts.Now()
	s.mu.Lock()
	if !s.lastTick.IsZero() && now.Sub(s.lastTick) > 2*s.opts.Poll {
		s.wakes++
		s.opts.Logger.Info("wall-clock jump detected (sleep/wake); catching up overdue syncs",
			"gap", now.Sub(s.lastTick).Round(time.Second).String())
	}
	s.lastTick = now
	s.mu.Unlock()
	s.dispatchDue(ctx)
}

// CheckNow dispatches overdue work and waits for it to finish.
func (s *Scheduler) CheckNow(ctx context.Context) {
	s.tick(ctx)
	s.wg.Wait()
}

// ResetBackoff clears retry state for a connection (a manual trigger).
func (s *Scheduler) ResetBackoff(connectionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.backoff {
		if k.connectionID == connectionID {
			delete(s.backoff, k)
		}
	}
	delete(s.paused, connectionID)
}

// BackoffUntil reports the earliest next automatic attempt, if backing off.
func (s *Scheduler) BackoffUntil(connectionID string, c Capability) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.backoff[taskKey{connectionID, c}]
	return st.nextAt, ok
}

func (s *Scheduler) dispatchDue(ctx context.Context) {
	if s.opts.DB == nil || s.opts.Runner == nil || ctx.Err() != nil {
		return
	}
	conns, err := s.opts.DB.ReadQueries().ListConnections(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.opts.Logger.Error("scheduler: list connections failed", "error", err)
		}
		return
	}
	now := s.opts.Now()
	for _, conn := range conns {
		due := s.dueCapabilities(ctx, conn, now)
		if len(due) == 0 {
			continue
		}
		s.mu.Lock()
		if _, busy := s.inflight[conn.ID]; busy {
			s.mu.Unlock()
			continue
		}
		s.inflight[conn.ID] = struct{}{}
		s.mu.Unlock()

		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.inflight, conn.ID)
				s.mu.Unlock()
			}()
			for _, c := range due {
				if ctx.Err() != nil {
					return
				}
				if !s.runScheduled(ctx, conn.ID, c) {
					return
				}
			}
		}()
	}
}

// pausedHealth reports whether the connection needs user action before any
// automatic run may happen.
func pausedHealth(conn sqlc.Connection) bool {
	return conn.HealthState == "auth_required" || conn.HealthState == "circuit_open" || conn.PendingRemovalRunID.Valid
}

// dueCapabilities lists capabilities of conn that are overdue and not backing off.
func (s *Scheduler) dueCapabilities(ctx context.Context, conn sqlc.Connection, now time.Time) []Capability {
	if conn.Enabled == 0 {
		return nil
	}
	if pausedHealth(conn) {
		s.mu.Lock()
		s.paused[conn.ID] = conn.HealthState
		s.mu.Unlock()
		return nil
	}
	s.mu.Lock()
	delete(s.paused, conn.ID)
	s.mu.Unlock()
	caps, err := Capabilities(conn)
	if err != nil {
		return nil
	}
	var due []Capability
	for _, c := range caps {
		cadence := s.opts.Cadence(c)
		if cadence <= 0 {
			continue
		}
		last, ok, err := s.lastSuccess(ctx, conn.ID, c)
		if err != nil {
			continue
		}
		s.mu.Lock()
		st, backing := s.backoff[taskKey{conn.ID, c}]
		if backing && ok && last.After(st.failedAt) {
			delete(s.backoff, taskKey{conn.ID, c})
			backing = false
		}
		s.mu.Unlock()
		if backing && now.Before(st.nextAt) {
			continue
		}
		if ok && now.Sub(last) < cadence {
			continue
		}
		due = append(due, c)
	}
	return due
}

func (s *Scheduler) lastSuccess(ctx context.Context, connectionID string, c Capability) (time.Time, bool, error) {
	var raw sql.NullString
	err := s.opts.DB.Read().QueryRowContext(ctx,
		`SELECT MAX(finished_at) FROM sync_runs
		 WHERE connection_id = ? AND capability = ? AND status IN ('complete', 'partial') AND finished_at IS NOT NULL`,
		connectionID, string(c)).Scan(&raw)
	if err != nil || !raw.Valid {
		return time.Time{}, false, err
	}
	t, err := time.Parse(time.RFC3339Nano, raw.String)
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

// outcome of one capability run.
type outcome int

const (
	outcomeOK outcome = iota
	outcomeTransient
	outcomePaused
	outcomeSkipped
)

// runScheduled runs one capability and records the result. It reports whether
// the remaining capabilities of the connection should still be attempted.
func (s *Scheduler) runScheduled(ctx context.Context, connectionID string, c Capability) bool {
	res, err := s.runOne(ctx, connectionID, c)
	switch res {
	case outcomeOK:
		s.mu.Lock()
		delete(s.backoff, taskKey{connectionID, c})
		s.mu.Unlock()
		return true
	case outcomePaused:
		s.opts.Logger.Warn("scheduler: connection paused until user action", "connection", connectionID, "capability", c)
		return false
	case outcomeSkipped:
		return ctx.Err() == nil
	default:
		if ctx.Err() != nil {
			return false
		}
		next := s.recordFailure(connectionID, c)
		s.opts.Logger.Warn("scheduler: sync failed; backing off",
			"connection", connectionID, "capability", c, "error", err, "retry_at", next.Format(time.RFC3339))
		return true
	}
}

func (s *Scheduler) recordFailure(connectionID string, c Capability) time.Time {
	now := s.opts.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	k := taskKey{connectionID, c}
	st := s.backoff[k]
	st.failures++
	st.failedAt = now
	st.nextAt = now.Add(backoffDelay(st.failures, s.opts.BackoffBase, s.opts.BackoffMax))
	s.backoff[k] = st
	return st.nextAt
}

// backoffDelay is base * 2^(failures-1), capped at limit.
func backoffDelay(failures int, base, limit time.Duration) time.Duration {
	d := base
	for i := 1; i < failures; i++ {
		d *= 2
		if d >= limit || d <= 0 {
			return limit
		}
	}
	return min(d, limit)
}

func (s *Scheduler) runOne(ctx context.Context, connectionID string, c Capability) (outcome, error) {
	summaries, err := s.opts.Runner.RunCapabilities(ctx, connectionID, []Capability{c})
	if err != nil {
		switch {
		case errors.Is(err, ErrCircuitOpen):
			return outcomePaused, err
		case errors.Is(err, ErrConnectionDisabled), errors.Is(err, ErrCapabilityDisabled),
			errors.Is(err, ErrRuntimeUnavailable), errors.Is(err, ErrConnectionNotFound),
			errors.Is(err, ErrBrowserProfileChanged), errors.Is(err, ErrLeaseHeld):
			// Not a collection failure: retried on a later poll without penalty.
			return outcomeSkipped, err
		}
		if ctx.Err() != nil {
			return outcomeSkipped, ctx.Err()
		}
		if s.healthPaused(ctx, connectionID) {
			return outcomePaused, err
		}
		return outcomeTransient, err
	}
	for _, sm := range summaries {
		switch CollectionStatus(sm.Status) {
		case StatusAuthRequired:
			return outcomePaused, nil
		case StatusFailed, StatusUnsupported:
			if s.healthPaused(ctx, connectionID) {
				return outcomePaused, nil
			}
			return outcomeTransient, fmt.Errorf("sync run %s finished %s", sm.SyncRunID, sm.Status)
		}
	}
	if s.healthPaused(ctx, connectionID) {
		return outcomePaused, nil
	}
	return outcomeOK, nil
}

func (s *Scheduler) healthPaused(ctx context.Context, connectionID string) bool {
	conn, err := s.opts.DB.ReadQueries().GetConnection(ctx, connectionID)
	if err != nil {
		return false
	}
	if pausedHealth(conn) {
		s.mu.Lock()
		s.paused[connectionID] = conn.HealthState
		s.mu.Unlock()
		return true
	}
	return false
}

// OnceRequest selects work for a one-shot run.
type OnceRequest struct {
	ConnectionID string     `json:"connection_id,omitempty"`
	Capability   Capability `json:"capability,omitempty"`
	// Force runs every enabled connection regardless of cadence.
	Force bool `json:"force,omitempty"`
}

// Validate checks request fields.
func (r OnceRequest) Validate() error {
	if r.Capability != "" && !r.Capability.Valid() {
		return fmt.Errorf("invalid capability %q", r.Capability)
	}
	return nil
}

// OnceResult is the per-capability result of a one-shot run.
type OnceResult struct {
	ConnectionID string     `json:"connection_id"`
	Capability   Capability `json:"capability,omitempty"`
	Status       string     `json:"status"`
	SyncRunIDs   []string   `json:"sync_run_ids,omitempty"`
	Error        string     `json:"error,omitempty"`
}

// OnceReport is the response of RunOnce / the sync-trigger endpoint.
type OnceReport struct {
	Results []OnceResult `json:"results"`
}

// Failed reports whether any result should produce a non-zero exit code.
func (r OnceReport) Failed() bool {
	for _, res := range r.Results {
		switch res.Status {
		case string(StatusFailed), string(StatusAuthRequired), string(StatusUnsupported), "error":
			return true
		}
	}
	return false
}

// RunOnce runs requested (or due) work synchronously. It is a manual trigger:
// it clears backoff for the targeted connections and shares the browser-profile
// gate with scheduled runs.
//
//   - ConnectionID set: that connection (all enabled capabilities, or Capability).
//   - otherwise: connections with overdue capabilities, or every enabled
//     connection when Force is set.
func (s *Scheduler) RunOnce(ctx context.Context, req OnceRequest) (OnceReport, error) {
	if err := req.Validate(); err != nil {
		return OnceReport{}, err
	}
	if s.opts.DB == nil || s.opts.Runner == nil {
		return OnceReport{}, ErrRuntimeUnavailable
	}
	q := s.opts.DB.ReadQueries()
	type target struct {
		id   string
		caps []Capability
	}
	var targets []target
	if req.ConnectionID != "" {
		conn, err := q.GetConnection(ctx, req.ConnectionID)
		if errors.Is(err, sql.ErrNoRows) {
			return OnceReport{}, ErrConnectionNotFound
		}
		if err != nil {
			return OnceReport{}, err
		}
		enabled, err := Capabilities(conn)
		if err != nil {
			return OnceReport{}, err
		}
		caps := enabled
		if req.Capability != "" {
			caps = []Capability{req.Capability}
			if !slices.Contains(enabled, req.Capability) {
				return OnceReport{Results: []OnceResult{{ConnectionID: conn.ID, Capability: req.Capability,
					Status: "error", Error: ErrCapabilityDisabled.Error()}}}, nil
			}
		}
		targets = append(targets, target{conn.ID, caps})
	} else {
		conns, err := q.ListConnections(ctx)
		if err != nil {
			return OnceReport{}, err
		}
		now := s.opts.Now()
		for _, conn := range conns {
			if conn.Enabled == 0 {
				continue
			}
			var caps []Capability
			if req.Force {
				caps, _ = Capabilities(conn)
				if pausedHealth(conn) {
					caps = nil
				}
			} else {
				caps = s.dueCapabilities(ctx, conn, now)
			}
			if req.Capability != "" {
				caps = slices.DeleteFunc(slices.Clone(caps), func(c Capability) bool { return c != req.Capability })
			}
			if len(caps) > 0 {
				targets = append(targets, target{conn.ID, caps})
			}
		}
	}

	report := OnceReport{Results: []OnceResult{}}
	for _, t := range targets {
		s.ResetBackoff(t.id)
		for _, c := range t.caps {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			summaries, err := s.opts.Runner.RunCapabilities(ctx, t.id, []Capability{c})
			res := OnceResult{ConnectionID: t.id, Capability: c, Status: string(StatusComplete)}
			for _, sm := range summaries {
				res.SyncRunIDs = append(res.SyncRunIDs, sm.SyncRunID)
				if worse(sm.Status, res.Status) {
					res.Status = sm.Status
				}
			}
			if err != nil {
				res.Status, res.Error = "error", err.Error()
			}
			report.Results = append(report.Results, res)
			if res.Status == string(StatusAuthRequired) || errors.Is(err, ErrCircuitOpen) {
				break
			}
		}
	}
	return report, nil
}

func worse(candidate, current string) bool {
	rank := func(s string) int {
		switch s {
		case string(StatusComplete):
			return 0
		case string(StatusPartial):
			return 1
		case string(StatusUnsupported):
			return 2
		case string(StatusFailed):
			return 3
		case string(StatusAuthRequired):
			return 4
		}
		return 3
	}
	return rank(candidate) > rank(current)
}
