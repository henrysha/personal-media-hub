package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
)

func TestInternalSyncTrigger_HMACAuthAndDispatch(t *testing.T) {
	const token = "test-sync-ingest-token-with-sufficient-entropy-1234"
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	var gotReq syncpkg.OnceRequest
	srv, _ := newTestServer(t, func(o *ServerOptions) {
		o.SyncIngestToken = token
		o.Now = func() time.Time { return now }
		o.SyncTrigger = func(_ context.Context, req syncpkg.OnceRequest) (syncpkg.OnceReport, error) {
			calls.Add(1)
			gotReq = req
			return syncpkg.OnceReport{Results: []syncpkg.OnceResult{{ConnectionID: req.ConnectionID, Status: "complete"}}}, nil
		}
	})
	send := func(body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
		req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncTriggerPath, body)
		if mutate != nil {
			mutate(req)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	sign := func(ts time.Time, body string) func(*http.Request) {
		return func(req *http.Request) {
			tsStr, sig, _ := syncpkg.SignSyncRequest(token, ts, http.MethodPost, syncpkg.InternalSyncTriggerPath, []byte(body))
			req.Header.Set(syncpkg.HeaderSyncTimestamp, tsStr)
			req.Header.Set(syncpkg.HeaderSyncSignature, sig)
		}
	}
	body := `{"connection_id":"conn_a","capability":"history"}`

	if rec := send(body, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing HMAC status = %d, want 401", rec.Code)
	}
	if rec := send(body, func(r *http.Request) {
		r.Header.Set(syncpkg.HeaderSyncTimestamp, "1796306400")
		r.Header.Set(syncpkg.HeaderSyncSignature, "sha256="+strings.Repeat("0", 64))
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid HMAC status = %d, want 401", rec.Code)
	}
	if rec := send(body, sign(now.Add(-10*time.Minute), body)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed HMAC status = %d, want 401", rec.Code)
	}
	if rec := send(body+" ", sign(now, body)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered body status = %d, want 401", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatal("unauthenticated requests must never reach the scheduler")
	}

	rec := send(body, sign(now, body))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid HMAC status = %d body=%s", rec.Code, rec.Body.String())
	}
	var report syncpkg.OnceReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil || len(report.Results) != 1 {
		t.Fatalf("report = %s err=%v", rec.Body.String(), err)
	}
	if calls.Load() != 1 || gotReq.ConnectionID != "conn_a" || gotReq.Capability != syncpkg.CapabilityHistory {
		t.Fatalf("dispatched request = %+v calls=%d", gotReq, calls.Load())
	}

	bad := `{"capability":"nope"}`
	if rec := send(bad, sign(now, bad)); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid capability status = %d, want 400", rec.Code)
	}
	// A browser session cookie alone can never reach this endpoint.
	srv2, _ := newTestServer(t, func(o *ServerOptions) { o.SyncIngestToken = "" })
	req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncTriggerPath, `{}`)
	rec2 := httptest.NewRecorder()
	srv2.Handler().ServeHTTP(rec2, req)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("unconfigured token status = %d, want 401", rec2.Code)
	}
}

func TestInternalSyncTrigger_UnavailableWithoutScheduler(t *testing.T) {
	const token = "test-sync-ingest-token-with-sufficient-entropy-1234"
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	srv, _ := newTestServer(t, func(o *ServerOptions) {
		o.SyncIngestToken = token
		o.Now = func() time.Time { return now }
	})
	req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncTriggerPath, `{}`)
	ts, sig, _ := syncpkg.SignSyncRequest(token, now, http.MethodPost, syncpkg.InternalSyncTriggerPath, []byte(`{}`))
	req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
	req.Header.Set(syncpkg.HeaderSyncSignature, sig)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestServerCloseCancelsAndDrainsInFlightTriggeredSync(t *testing.T) {
	const token = "test-sync-ingest-token-with-sufficient-entropy-1234"
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	started := make(chan struct{})
	var cleanedUp atomic.Bool
	lifecycle, cancelLifecycle := context.WithCancel(context.Background())
	defer cancelLifecycle()
	srv, _ := newTestServer(t, func(o *ServerOptions) {
		o.SyncIngestToken = token
		o.Now = func() time.Time { return now }
		o.Context = lifecycle
		o.SyncTrigger = func(ctx context.Context, _ syncpkg.OnceRequest) (syncpkg.OnceReport, error) {
			close(started)
			<-ctx.Done()
			time.Sleep(100 * time.Millisecond) // lease release / collector teardown
			cleanedUp.Store(true)
			return syncpkg.OnceReport{}, ctx.Err()
		}
	})
	req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncTriggerPath, `{}`)
	ts, sig, _ := syncpkg.SignSyncRequest(token, now, http.MethodPost, syncpkg.InternalSyncTriggerPath, []byte(`{}`))
	req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
	req.Header.Set(syncpkg.HeaderSyncSignature, sig)
	rec := httptest.NewRecorder()
	handled := make(chan struct{})
	go func() { srv.Handler().ServeHTTP(rec, req); close(handled) }()
	<-started

	cancelLifecycle() // server shutdown begins
	srv.Close()       // must wait for the in-flight sync
	if !cleanedUp.Load() {
		t.Fatal("Close returned before the in-flight sync finished its cleanup")
	}
	<-handled
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 for a sync cancelled by shutdown", rec.Code)
	}
}
