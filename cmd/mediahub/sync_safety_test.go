package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
)

var testSPA = fstest.MapFS{"index.html": {Data: []byte("ok")}}

func startServe(t *testing.T, env map[string]string, port int) (cancel context.CancelFunc, done <-chan int, stderr *bytes.Buffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var out bytes.Buffer
	stderr = &bytes.Buffer{}
	ch := make(chan int, 1)
	go func() {
		ch <- run(ctx, []string{"serve", "-host", "127.0.0.1", "-port", strconv.Itoa(port)}, testEnv(env), testSPA, nil, &out, stderr)
	}()
	return cancel, ch, stderr
}

func waitDaemon(t *testing.T, port int) {
	t.Helper()
	waitUntil(t, func() bool {
		_, state, _ := probeDaemon(context.Background(), configFor(port))
		return state == daemonRunning
	})
}

func TestScheduledCollectionIsOptIn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		schedule     string
		wantAutoRuns bool
	}{
		{"default does not schedule existing connections", "", false},
		{"explicit opt-in schedules overdue connections", "true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := useCountingRuntime(t)
			dataDir := filepath.Join(t.TempDir(), "data")
			seedSyncDB(t, dataDir, 1).Close() // enabled, never synced: overdue if scheduled
			port := freePort(t)
			env := syncEnv(dataDir, port, "test-sync-ingest-token-with-sufficient-entropy-1234")
			if tc.schedule != "" {
				env["SYNC_SCHEDULE_ENABLED"] = tc.schedule
			}
			cancel, done, stderr := startServe(t, env, port)
			waitDaemon(t, port)

			if tc.wantAutoRuns {
				waitUntil(t, func() bool { return calls.Load() >= 1 })
			} else {
				time.Sleep(300 * time.Millisecond)
				if calls.Load() != 0 {
					t.Fatalf("connection was background-scheduled without opt-in (%d runs)", calls.Load())
				}
				// Manual sync still works whenever collection is enabled.
				var stdout, errOut bytes.Buffer
				code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"}, testEnv(env), nil, nil, &stdout, &errOut)
				if code != 0 || calls.Load() != 1 {
					t.Fatalf("manual sync: exit=%d calls=%d stderr=%q", code, calls.Load(), errOut.String())
				}
			}
			cancel()
			if code := <-done; code != 0 {
				t.Fatalf("serve exit = %d stderr=%q", code, stderr.String())
			}
		})
	}
}

func TestServeBindsListenerBeforeStartingScheduler(t *testing.T) {
	calls := useCountingRuntime(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	seedSyncDB(t, dataDir, 1).Close()
	// Occupy the port so net.Listen fails.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	env := syncEnv(dataDir, port, "")
	env["SYNC_SCHEDULE_ENABLED"] = "true"
	_, done, stderr := startServe(t, env, port)
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("serve exit = %d, want 1 (stderr=%q)", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not fail on bind error")
	}
	if calls.Load() != 0 {
		t.Fatal("scheduler started collectors before the listener was bound")
	}
}

func TestSyncOnceRefusesDirectFallbackWhenProbeInconclusive(t *testing.T) {
	origTimeout := healthProbeTimeout
	healthProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { healthProbeTimeout = origTimeout })

	for name, handler := range map[string]http.HandlerFunc{
		"health returns 500": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"health is slow": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
		},
		"health returns garbage": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("nope")) },
	} {
		t.Run(name, func(t *testing.T) {
			calls := useCountingRuntime(t)
			dataDir := filepath.Join(t.TempDir(), "data")
			seedSyncDB(t, dataDir, 1).Close()
			srv := httptest.NewServer(handler)
			defer srv.Close()
			port := srv.Listener.Addr().(*net.TCPAddr).Port

			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"},
				testEnv(syncEnv(dataDir, port, "tok-tok-tok-tok-tok-tok-tok-tok-1234")), nil, nil, &stdout, &stderr)
			if code != 1 || !strings.Contains(stderr.String(), "refusing to start an overlapping collector run") {
				t.Fatalf("exit=%d stderr=%q", code, stderr.String())
			}
			if calls.Load() != 0 {
				t.Fatal("collector ran directly despite an inconclusive daemon probe")
			}
		})
	}
}

func TestSyncOnceRefusesDirectRunWhileDaemonLockHeld(t *testing.T) {
	calls := useCountingRuntime(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	seedSyncDB(t, dataDir, 1).Close()
	cfg := configFor(freePort(t))
	cfg.DatabasePath = filepath.Join(dataDir, "db", "media.sqlite")
	release, err := acquireDaemonLock(cfg.DatabasePath) // a daemon that is up but not yet listening
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := acquireDaemonLock(cfg.DatabasePath); !errors.Is(err, errDaemonLockHeld) {
		t.Fatalf("second lock err = %v, want errDaemonLockHeld", err)
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"},
		testEnv(syncEnv(dataDir, freePort(t), "")), nil, nil, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "holds the database lock") || calls.Load() != 0 {
		t.Fatalf("exit=%d calls=%d stderr=%q", code, calls.Load(), stderr.String())
	}
	release()
	code = run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"},
		testEnv(syncEnv(dataDir, freePort(t), "")), nil, nil, &stdout, &stderr)
	if code != 0 || calls.Load() != 1 {
		t.Fatalf("after release: exit=%d calls=%d stderr=%q", code, calls.Load(), stderr.String())
	}
}

func TestSecondServeRefusedWhileLockHeld(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	port := freePort(t)
	env := syncEnv(dataDir, port, "")
	cancel, done, _ := startServe(t, env, port)
	waitDaemon(t, port)
	_, done2, stderr2 := startServe(t, env, freePort(t))
	if code := <-done2; code != 1 || !strings.Contains(stderr2.String(), "another mediahub serve") {
		t.Fatalf("second serve exit=%d stderr=%q", code, stderr2.String())
	}
	cancel()
	<-done
}

// blockingRuntime holds the collector until its context is cancelled.
type blockingRuntime struct {
	started chan struct{}
	exited  atomic.Bool
}

func (b *blockingRuntime) Run(ctx context.Context, _ string, _ syncpkg.CollectInput) (syncpkg.CollectionResult, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	b.exited.Store(true)
	return syncpkg.CollectionResult{}, ctx.Err()
}

func TestServeShutdownCancelsAndDrainsHTTPTriggeredSync(t *testing.T) {
	rt := &blockingRuntime{started: make(chan struct{}, 1)}
	useRuntime(t, rt)
	const token = "test-sync-ingest-token-with-sufficient-entropy-1234"
	dataDir := filepath.Join(t.TempDir(), "data")
	seedSyncDB(t, dataDir, 1).Close()
	port := freePort(t)
	env := syncEnv(dataDir, port, token)
	cancel, done, stderr := startServe(t, env, port)
	waitDaemon(t, port)

	cliDone := make(chan int, 1)
	go func() {
		var out, errOut bytes.Buffer
		cliDone <- run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"}, testEnv(env), nil, nil, &out, &errOut)
	}()
	select {
	case <-rt.started:
	case <-time.After(10 * time.Second):
		t.Fatal("HTTP-triggered sync never reached the collector")
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit = %d stderr=%q", code, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not drain the in-flight HTTP-triggered sync")
	}
	if !rt.exited.Load() {
		t.Fatal("collector was not cancelled by server shutdown")
	}
	<-cliDone

	// serve has exited: lease cleanup completed before SQLite closed.
	database := seedReopen(t, dataDir)
	defer database.Close()
	conn, err := database.ReadQueries().GetConnection(context.Background(), "conn_netflix")
	if err != nil {
		t.Fatal(err)
	}
	if conn.LeaseOwner.Valid {
		t.Fatalf("lease still held after shutdown by %q", conn.LeaseOwner.String)
	}
}
