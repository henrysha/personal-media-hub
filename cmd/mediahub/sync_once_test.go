package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
)

type countingRuntime struct{ calls *atomic.Int32 }

func (c countingRuntime) Run(_ context.Context, _ string, in syncpkg.CollectInput) (syncpkg.CollectionResult, error) {
	c.calls.Add(1)
	return syncpkg.CollectionResult{
		Status:     syncpkg.StatusComplete,
		Records:    []json.RawMessage{},
		ObservedAt: time.Now().UTC(),
		Assertion:  syncpkg.PageAssertion{AuthenticatedMarkerSeen: true, EmptyStateSentinelSeen: true, ObservedURL: "https://www.netflix.com/viewingactivity"},
	}, nil
}

func useCountingRuntime(t *testing.T) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	useRuntime(t, countingRuntime{&calls})
	return &calls
}

func useRuntime(t *testing.T, rt syncpkg.BrowserRuntime) {
	t.Helper()
	orig := syncRuntimeFactory
	syncRuntimeFactory = func(config.Config) syncpkg.RuntimeFactory {
		return func(sqlc.Connection) syncpkg.BrowserRuntime { return rt }
	}
	t.Cleanup(func() { syncRuntimeFactory = orig })
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func seedSyncDB(t *testing.T, dataDir string, enabled int64) *db.DB {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, db.Options{
		DataDir: dataDir, DatabasePath: filepath.Join(dataDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID: "conn_netflix", ProviderID: "netflix", Adapter: "aside", Enabled: enabled, BrowserProfileRef: "streaming",
			HealthState: "unknown", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		_, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
			ID: "conn_netflix", EnabledCapabilities: `["history"]`,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return database
}

func syncEnv(dataDir string, port int, token string) map[string]string {
	return map[string]string{
		"DATA_DIR":                dataDir,
		"APP_PORT":                strconv.Itoa(port),
		"AUTH_SECRET":             strings.Repeat("s", 32),
		"HOUSEHOLD_PASSWORD_HASH": testValidHash,
		"SYNC_ENABLED":            "true",
		"BROWSER_RUNTIME":         "aside",
		"ASIDE_CLI_PATH":          "/usr/bin/true",
		"SYNC_INGEST_TOKEN":       token,
	}
}

func TestSyncOnceRunsDirectlyWhenDaemonStopped(t *testing.T) {
	calls := useCountingRuntime(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	database := seedSyncDB(t, dataDir, 1)
	_ = database.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix", "--timeout", "30s"},
		testEnv(syncEnv(dataDir, freePort(t), "")), nil, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stderr.String(), "daemon") || calls.Load() != 1 {
		t.Fatalf("expected one direct run, calls=%d stderr=%q", calls.Load(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "conn_netflix history: complete") {
		t.Fatalf("stdout = %q", stdout.String())
	}

	// The fenced lease was committed and released.
	database = seedReopen(t, dataDir)
	defer database.Close()
	conn, err := database.ReadQueries().GetConnection(context.Background(), "conn_netflix")
	if err != nil {
		t.Fatal(err)
	}
	if conn.LeaseOwner.Valid || conn.LeaseToken < 1 {
		t.Fatalf("lease not released/fenced: owner=%v token=%d", conn.LeaseOwner, conn.LeaseToken)
	}
	var n int
	if err := database.Read().QueryRow(`SELECT COUNT(*) FROM sync_runs WHERE connection_id='conn_netflix' AND status='complete'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("committed sync_runs = %d err=%v", n, err)
	}

	// Unknown connection and bad flags have clear exit codes.
	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"sync", "--once", "--connection", "missing"},
		testEnv(syncEnv(dataDir, freePort(t), "")), nil, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("missing connection exit = %d", code)
	}
	if code := run(context.Background(), []string{"sync", "--once", "--capability", "bogus"},
		testEnv(syncEnv(dataDir, freePort(t), "")), nil, nil, &stdout, &stderr); code != 2 {
		t.Fatalf("bad capability exit = %d", code)
	}
}

func seedReopen(t *testing.T, dataDir string) *db.DB {
	t.Helper()
	database, err := db.Open(context.Background(), db.Options{
		DataDir: dataDir, DatabasePath: filepath.Join(dataDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return database
}

func TestSyncOnceDispatchesToRunningDaemonWithHMAC(t *testing.T) {
	calls := useCountingRuntime(t)
	const token = "test-sync-ingest-token-with-sufficient-entropy-1234"
	dataDir := filepath.Join(t.TempDir(), "data")
	seedSyncDB(t, dataDir, 0).Close() // disabled so the daemon's startup catch-up skips it
	port := freePort(t)
	env := syncEnv(dataDir, port, token)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var serveOut, serveErr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"serve", "-host", "127.0.0.1", "-port", strconv.Itoa(port)}, testEnv(env),
			fstest.MapFS{"index.html": {Data: []byte("ok")}}, nil, &serveOut, &serveErr)
	}()
	waitUntil(t, func() bool {
		_, state, _ := probeDaemon(ctx, config.Config{AppHost: "127.0.0.1", AppPort: port})
		return state == daemonRunning
	})

	reopened := seedReopen(t, dataDir)
	if _, err := reopened.Write().Exec(`UPDATE connections SET enabled = 1`); err != nil {
		t.Fatal(err)
	}
	_ = reopened.Close()

	// Wrong token: daemon rejects with 401 and nothing runs.
	badEnv := syncEnv(dataDir, port, "wrong-token-wrong-token-wrong-token-1234")
	var stdout, stderr bytes.Buffer
	before := calls.Load()
	if code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"}, testEnv(badEnv), nil, nil, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "HTTP 401") {
		t.Fatalf("bad token: exit=%d stderr=%q", code, stderr.String())
	}
	// Missing token never falls back to direct mode while the daemon is alive.
	stderr.Reset()
	if code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"}, testEnv(syncEnv(dataDir, port, "")), nil, nil, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "SYNC_INGEST_TOKEN") {
		t.Fatalf("missing token: exit=%d stderr=%q", code, stderr.String())
	}
	if calls.Load() != before {
		t.Fatal("rejected dispatches must not run collectors")
	}

	stdout.Reset()
	stderr.Reset()
	code := run(context.Background(), []string{"sync", "--once", "--connection", "conn_netflix"}, testEnv(env), nil, nil, &stdout, &stderr)
	if code != 0 || !strings.Contains(stderr.String(), "dispatching to running daemon") ||
		!strings.Contains(stdout.String(), "conn_netflix history: complete") {
		t.Fatalf("dispatch: exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if calls.Load() != before+1 {
		t.Fatalf("daemon should have run the collector once, calls=%d", calls.Load())
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("serve exit = %d stderr=%q", code, serveErr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve (with scheduler) did not shut down")
	}
}

func configFor(port int) config.Config {
	return config.Config{AppHost: "127.0.0.1", AppPort: port}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}
