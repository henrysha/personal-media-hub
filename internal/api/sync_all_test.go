package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	collect "github.com/henrysha/personal-media-hub/internal/sync"
)

func waitForSyncAllCompleted(t *testing.T, h *libHarness) SyncAllStatusDTO {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var status SyncAllStatusDTO
		h.must(http.MethodGet, "/api/connections/sync-all/status", "", http.StatusOK, &status)
		if status.Status == "completed" {
			return status
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for sync-all batch to complete")
	return SyncAllStatusDTO{}
}

func TestSyncAll_SequentialSkipDisabledAndConflict(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	var active atomic.Int32
	var maxConcurrent atomic.Int32
	var mu sync.Mutex
	var executed []string
	firstStarted := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return now }
		opts.SyncRuntime = func(conn sqlc.Connection) collect.BrowserRuntime {
			return testBrowserRuntime(func(ctx context.Context, _ string, _ collect.CollectInput) (collect.CollectionResult, error) {
				cur := active.Add(1)
				for {
					prev := maxConcurrent.Load()
					if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer active.Add(-1)

				mu.Lock()
				executed = append(executed, conn.ProviderID)
				isFirst := len(executed) == 1
				mu.Unlock()

				if isFirst {
					select {
					case firstStarted <- struct{}{}:
					default:
					}
					select {
					case <-releaseFirst:
					case <-ctx.Done():
						return collect.CollectionResult{}, ctx.Err()
					}
				}

				return collect.CollectionResult{
					ProviderProfile: &collect.ProviderProfileObservation{
						ExternalProfileKey: "id:main",
						DisplayName:        "Main",
					},
					Status:     collect.StatusComplete,
					Records:    []json.RawMessage{},
					ObservedAt: now,
					Assertion: collect.PageAssertion{
						AuthenticatedMarkerSeen: true,
						EmptyStateSentinelSeen:  true,
						ObservedURL:             "https://example.com/" + conn.ProviderID,
					},
				}, nil
			})
		}
	})
	t.Cleanup(srv.Close)

	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)

	// Initial status before any run is idle.
	var initialStatus SyncAllStatusDTO
	h.must(http.MethodGet, "/api/connections/sync-all/status", "", http.StatusOK, &initialStatus)
	if initialStatus.Status != "idle" || initialStatus.Total != 0 || len(initialStatus.Results) != 0 {
		t.Fatalf("initial status = %+v, want idle empty", initialStatus)
	}

	// Create 2 enabled connections + 1 disabled connection.
	var c1, c2, cDisabled ConnectionDTO
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"netflix","adapter":"aside","enabled":true,"browser_profile_ref":"shared-aside","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, &c1)
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"max","adapter":"aside","enabled":false,"browser_profile_ref":"shared-aside","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, &cDisabled)
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"disney-plus","adapter":"aside","enabled":true,"browser_profile_ref":"shared-aside","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, &c2)

	// Trigger Sync All -> 202 Accepted with running status.
	var started SyncAllStatusDTO
	h.must(http.MethodPost, "/api/connections/sync-all", "", http.StatusAccepted, &started)
	if started.Status != "running" || started.Total != 2 || started.Completed != 0 || started.BatchID == "" {
		t.Fatalf("started status = %+v", started)
	}

	// Wait until the first connection is actively running.
	select {
	case <-firstStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first connection to start")
	}

	// Concurrent status reads + overlapping trigger while running.
	var readWG sync.WaitGroup
	for range 5 {
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			req := newLocalRequest(http.MethodGet, "/api/connections/sync-all/status", "")
			req.AddCookie(h.cookie)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent status read code = %d, want 200", rec.Code)
			}
		}()
	}

	// Overlapping POST /api/connections/sync-all must return 409 Conflict.
	h.must(http.MethodPost, "/api/connections/sync-all", "", http.StatusConflict, nil)

	// Status endpoint reflects running state.
	var running SyncAllStatusDTO
	h.must(http.MethodGet, "/api/connections/sync-all/status", "", http.StatusOK, &running)
	if running.Status != "running" || running.BatchID != started.BatchID || running.Total != 2 || running.CurrentConnectionID == "" || running.CurrentProviderID == "" {
		t.Fatalf("running status = %+v", running)
	}

	readWG.Wait()
	close(releaseFirst)

	final := waitForSyncAllCompleted(t, h)
	if final.BatchID != started.BatchID {
		t.Fatalf("final batch_id = %q, want %q", final.BatchID, started.BatchID)
	}
	if final.Total != 2 || final.Completed != 2 || final.Succeeded != 2 || final.Degraded != 0 || final.AuthRequired != 0 || final.Failed != 0 {
		t.Fatalf("final counts = %+v", final)
	}
	if final.CurrentConnectionID != "" || final.CurrentProviderID != "" || final.FinishedAt == "" {
		t.Fatalf("final metadata not cleared/set = %+v", final)
	}
	if len(final.Results) != 2 {
		t.Fatalf("final results len = %d, want 2", len(final.Results))
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("max concurrent executions = %d, want 1 (strictly sequential)", maxConcurrent.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(executed) != 2 {
		t.Fatalf("executed = %v, want 2 enabled connections only (disabled skipped)", executed)
	}
	for _, provider := range executed {
		if provider == "max" {
			t.Fatalf("disabled connection max was executed: %v", executed)
		}
	}
}

func TestSyncAll_FailureIsolation(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return now }
		opts.SyncRuntime = func(conn sqlc.Connection) collect.BrowserRuntime {
			return testBrowserRuntime(func(_ context.Context, _ string, in collect.CollectInput) (collect.CollectionResult, error) {
				switch conn.ProviderID {
				case "netflix":
					// Single capability collector failure -> failed
					return collect.CollectionResult{}, errors.New("collector crashed")
				case "prime-video":
					// Auth required -> auth_required
					return collect.CollectionResult{
						Status:     collect.StatusAuthRequired,
						Records:    []json.RawMessage{},
						ObservedAt: now,
						Assertion:  collect.PageAssertion{ObservedURL: "https://www.amazon.com/ap/signin"},
					}, nil
				case "disney-plus":
					// Two capabilities: progress fails, watchlist succeeds -> degraded
					if in.Capability == collect.CapabilityProgress {
						return collect.CollectionResult{}, errors.New("progress selector failed")
					}
					return collect.CollectionResult{
						ProviderProfile: &collect.ProviderProfileObservation{
							ExternalProfileKey: "id:d1",
							DisplayName:        "Main",
						},
						Status:     collect.StatusComplete,
						Records:    []json.RawMessage{},
						ObservedAt: now,
						Assertion: collect.PageAssertion{
							AuthenticatedMarkerSeen: true,
							EmptyStateSentinelSeen:  true,
							ObservedURL:             "https://www.disneyplus.com/watchlist",
						},
					}, nil
				default:
					// hbo-max succeeds cleanly -> succeeded
					return collect.CollectionResult{
						ProviderProfile: &collect.ProviderProfileObservation{
							ExternalProfileKey: "id:h1",
							DisplayName:        "Main",
						},
						Status:     collect.StatusComplete,
						Records:    []json.RawMessage{},
						ObservedAt: now,
						Assertion: collect.PageAssertion{
							AuthenticatedMarkerSeen: true,
							EmptyStateSentinelSeen:  true,
							ObservedURL:             "https://play.max.com/my-stuff",
						},
					}, nil
				}
			})
		}
	})
	t.Cleanup(srv.Close)

	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)

	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"netflix","adapter":"aside","enabled":true,"browser_profile_ref":"p1","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, nil)
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"prime-video","adapter":"aside","enabled":true,"browser_profile_ref":"p1","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, nil)
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"disney-plus","adapter":"aside","enabled":true,"browser_profile_ref":"p1","enabled_capabilities":["progress","watchlist"]}`,
		http.StatusCreated, nil)
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"max","adapter":"aside","enabled":true,"browser_profile_ref":"p1","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, nil)

	h.must(http.MethodPost, "/api/connections/sync-all", "", http.StatusAccepted, nil)
	final := waitForSyncAllCompleted(t, h)

	if final.Total != 4 || final.Completed != 4 {
		t.Fatalf("final total/completed = %d/%d, want 4/4 (%+v)", final.Total, final.Completed, final)
	}
	if final.Succeeded != 1 || final.Degraded != 1 || final.AuthRequired != 1 || final.Failed != 1 {
		t.Fatalf("final breakdown = succeeded:%d degraded:%d auth_required:%d failed:%d (results=%+v)",
			final.Succeeded, final.Degraded, final.AuthRequired, final.Failed, final.Results)
	}

	byProvider := map[string]SyncAllConnectionResultDTO{}
	for _, r := range final.Results {
		byProvider[r.ProviderID] = r
	}
	if byProvider["netflix"].Status != "failed" {
		t.Fatalf("netflix status = %+v, want failed", byProvider["netflix"])
	}
	if byProvider["prime-video"].Status != "auth_required" {
		t.Fatalf("prime-video status = %+v, want auth_required", byProvider["prime-video"])
	}
	if byProvider["disney-plus"].Status != "degraded" {
		t.Fatalf("disney-plus status = %+v, want degraded", byProvider["disney-plus"])
	}
	if byProvider["max"].Status != "succeeded" {
		t.Fatalf("max status = %+v, want succeeded", byProvider["max"])
	}
}

func TestSyncAll_ZeroEnabledConnections(t *testing.T) {
	srv, password := newTestServer(t, nil)
	t.Cleanup(srv.Close)

	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)

	// Create only a disabled connection.
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"netflix","adapter":"aside","enabled":false,"browser_profile_ref":"p1","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, nil)

	var first SyncAllStatusDTO
	h.must(http.MethodPost, "/api/connections/sync-all", "", http.StatusAccepted, &first)
	if first.Status != "completed" || first.Total != 0 || first.Completed != 0 || first.BatchID == "" || first.FinishedAt == "" {
		t.Fatalf("empty sync-all response = %+v", first)
	}

	// Ensure no lock was left held: a second immediate trigger also succeeds with 202.
	var second SyncAllStatusDTO
	h.must(http.MethodPost, "/api/connections/sync-all", "", http.StatusAccepted, &second)
	if second.Status != "completed" || second.Total != 0 || second.Completed != 0 || second.BatchID == first.BatchID {
		t.Fatalf("second empty sync-all response = %+v", second)
	}
}

func TestSyncAll_AuthAndCSRF(t *testing.T) {
	srv, password := newTestServer(t, nil)
	t.Cleanup(srv.Close)

	// Unauthenticated POST and GET -> 401.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/connections/sync-all"},
		{http.MethodGet, "/api/connections/sync-all/status"},
	} {
		req := newLocalRequest(tc.method, tc.path, "")
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	cookie, _ := loginTestSession(t, srv, password)

	// Missing CSRF token on POST -> 403.
	reqMissing := newLocalRequest(http.MethodPost, "/api/connections/sync-all", "")
	reqMissing.Header.Set("Origin", "http://127.0.0.1:8080")
	reqMissing.AddCookie(cookie)
	recMissing := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status = %d, want 403", recMissing.Code)
	}

	// Invalid CSRF token on POST -> 403.
	reqInvalid := newLocalRequest(http.MethodPost, "/api/connections/sync-all", "")
	reqInvalid.Header.Set("Origin", "http://127.0.0.1:8080")
	reqInvalid.Header.Set("X-CSRF-Token", "invalid-token")
	reqInvalid.AddCookie(cookie)
	recInvalid := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recInvalid, reqInvalid)
	if recInvalid.Code != http.StatusForbidden {
		t.Fatalf("invalid CSRF status = %d, want 403", recInvalid.Code)
	}
}

func TestSyncAll_CloseDrainsInFlightBatch(t *testing.T) {
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.SyncRuntime = func(sqlc.Connection) collect.BrowserRuntime {
			return testBrowserRuntime(func(ctx context.Context, _ string, _ collect.CollectInput) (collect.CollectionResult, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				select {
				case canceled <- struct{}{}:
				default:
				}
				return collect.CollectionResult{}, ctx.Err()
			})
		}
	})

	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)

	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"netflix","adapter":"aside","enabled":true,"browser_profile_ref":"p1","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, nil)

	h.must(http.MethodPost, "/api/connections/sync-all", "", http.StatusAccepted, nil)

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight sync-all to start")
	}

	srv.Close()

	select {
	case <-canceled:
	default:
		t.Fatal("srv.Close returned before in-flight sync-all goroutine observed cancellation")
	}
}
