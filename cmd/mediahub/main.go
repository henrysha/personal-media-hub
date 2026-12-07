package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/henrysha/personal-media-hub/internal/api"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/backup"
	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
	"github.com/henrysha/personal-media-hub/web"
	"golang.org/x/term"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	spaFS, err := web.DistFS()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load embedded web assets: %v\n", err)
		os.Exit(1)
	}

	os.Exit(run(ctx, os.Args[1:], os.Getenv, spaFS, os.Stdin, os.Stdout, os.Stderr))
}

func run(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	spaFS fs.FS,
	stdin io.Reader,
	stdout, stderr io.Writer,
) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	subcmd := args[0]
	subargs := args[1:]

	switch subcmd {
	case "serve":
		return runServe(ctx, subargs, getenv, spaFS, stdout, stderr)
	case "hash-password":
		return runHashPassword(subargs, stdin, stdout, stderr)
	case "reset-password":
		return runResetPassword(ctx, subargs, getenv, stdout, stderr)
	case "backup":
		return runBackup(ctx, subargs, getenv, stdout, stderr)
	case "restore":
		return runRestore(ctx, subargs, getenv, stdout, stderr)
	case "sync":
		return runSync(ctx, subargs, getenv, stdout, stderr)
	case "openapi":
		return runOpenAPI(subargs, stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown subcommand %q\n\n", subcmd)
		printUsage(stderr)
		return 2
	}
}

func runServe(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	spaFS fs.FS,
	stdout, stderr io.Writer,
) int {
	cfg, err := config.Load(getenv, args)
	if err != nil {
		fmt.Fprintf(stderr, "configuration error: %v\n", err)
		return 1
	}

	if err := cfg.ValidateServe(); err != nil {
		fmt.Fprintf(stderr, "startup security check failed: %v\n", err)
		return 1
	}

	logger := newLogger(stderr, cfg.LogLevel)

	// Held for the whole serve lifetime so `mediahub sync --once` can tell a live
	// (or still-starting) daemon from a stopped one without guessing from HTTP.
	releaseLock, err := acquireDaemonLock(cfg.DatabasePath)
	if err != nil {
		logger.Error("another mediahub serve appears to be running", "error", err)
		return 1
	}
	defer releaseLock()

	database, err := db.Open(ctx, db.Options{
		DataDir:      cfg.DataDir,
		DatabasePath: cfg.DatabasePath,
		AutoMigrate:  true,
	})
	if err != nil {
		logger.Error("failed to initialize database", "path", cfg.DatabasePath, "error", err)
		return 1
	}
	defer func() {
		if closeErr := database.Close(); closeErr != nil {
			logger.Error("failed to close database", "error", closeErr)
		}
	}()

	// Bind before any collector can start so a concurrent `sync --once` sees a live daemon.
	ln, err := net.Listen("tcp", cfg.ListenAddr())
	if err != nil {
		logger.Error("failed to bind HTTP listener", "addr", cfg.ListenAddr(), "error", err)
		return 1
	}
	defer ln.Close()

	scheduler := newScheduler(database, cfg, logger)
	backups := backup.NewScheduler(ctx, database, cfg.BackupDir, backup.ScheduleOptions{
		Enabled: cfg.BackupScheduleEnabled, JSONExport: cfg.BackupJSONExportEnabled,
		Retention: backup.Retention{Days: cfg.BackupRetentionDays, Count: cfg.BackupMaxCount},
	}, logger)

	serverOpts := api.ServerOptions{
		SPAFS:                 spaFS,
		DB:                    database,
		BackupDir:             cfg.BackupDir,
		Backups:               backups,
		AppHost:               cfg.AppHost,
		AppPort:               cfg.AppPort,
		AppOrigin:             cfg.AppOrigin,
		TrustedProxies:        cfg.TrustedProxies,
		AuthSecret:            cfg.AuthSecret,
		HouseholdPasswordHash: cfg.HouseholdPasswordHash,
		SecureCookie:          cfg.UsesHTTPS(),
		TMDBReadToken:         cfg.TMDBReadToken,
		TMDBAPIKey:            cfg.TMDBAPIKey,
		PosterCacheDir:        cfg.PosterCacheDir,
		DefaultRegion:         cfg.DefaultRegion,
		DefaultTimezone:       cfg.DefaultTimezone,
		DefaultLanguage:       cfg.DefaultLanguage,
		SyncIngestToken:       cfg.SyncIngestToken,
		SyncRuntime:           syncRuntimeFactory(cfg),
		// HTTP-triggered syncs are cancelled with the server and drained by srv.Close.
		Context: ctx,
	}
	if scheduler != nil {
		serverOpts.SyncTrigger = scheduler.RunOnce
		serverOpts.OnManualSync = scheduler.ResetBackoff
	}
	srv := api.NewServer(serverOpts)
	defer srv.Close()

	// Cancel and join both schedulers before the database closes.
	schedCtx, stopScheduler := context.WithCancel(ctx)
	schedDone := make(chan struct{})
	backupDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		// Automatic background collection is opt-in; manual runs only need SYNC_ENABLED.
		if scheduler != nil && cfg.SyncScheduleEnabled {
			scheduler.Run(schedCtx)
		}
	}()
	go func() {
		defer close(backupDone)
		backups.Run(schedCtx)
	}()
	defer func() {
		stopScheduler()
		<-schedDone
		<-backupDone
	}()

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	defer httpServer.Close()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("mediahub server listening", "addr", ln.Addr().String(), "loopback", cfg.IsLoopback())
		fmt.Fprintf(stdout, "listening on http://%s\n", ln.Addr().String())
		if serveErr := httpServer.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown error", "error", err)
			return 1
		}
		return 0
	case err := <-errCh:
		if err != nil {
			logger.Error("HTTP server exited with error", "error", err)
			return 1
		}
		return 0
	}
}

func runHashPassword(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hash-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	password, err := readPasswordInput(stdin, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "hash-password error: %v\n", err)
		return 1
	}
	if err := auth.ValidatePassword(password); err != nil {
		fmt.Fprintf(stderr, "hash-password error: %v\n", err)
		return 1
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		fmt.Fprintf(stderr, "hash-password error: %v\n", err)
		return 1
	}

	fmt.Fprintln(stdout, hash)
	return 0
}

func runResetPassword(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reset-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "Usage: mediahub reset-password") }
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}

	cfg, err := config.Load(getenv, nil)
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}

	releaseLock, err := acquireDaemonLock(cfg.DatabasePath)
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: another mediahub process holds the database lock; stop mediahub serve before resetting the household password (%v)\n", err)
		return 1
	}
	defer releaseLock()

	if _, err := os.Stat(cfg.DatabasePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "reset-password: database not found at %s\n", cfg.DatabasePath)
			return 1
		}
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}

	database, err := db.Open(ctx, db.Options{
		DataDir:      cfg.DataDir,
		DatabasePath: cfg.DatabasePath,
		AutoMigrate:  true,
	})
	if err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}
	defer database.Close()

	var cleared int64
	if err := database.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, execErr := tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", auth.HouseholdPasswordHashSettingKey)
		if execErr != nil {
			return execErr
		}
		cleared, _ = res.RowsAffected()
		return nil
	}); err != nil {
		fmt.Fprintf(stderr, "reset-password: %v\n", err)
		return 1
	}

	if cleared > 0 {
		fmt.Fprintln(stdout, "Household password override cleared. HOUSEHOLD_PASSWORD_HASH from .env is now active.")
	} else {
		fmt.Fprintln(stdout, "No household password override was set. HOUSEHOLD_PASSWORD_HASH from .env is already active.")
	}
	return 0
}

func readPasswordInput(stdin io.Reader, stderr io.Writer) (string, error) {
	if stdin == nil {
		return "", errors.New("stdin is not available")
	}

	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(stderr, "Enter household password: ")
		first, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}

		fmt.Fprint(stderr, "Confirm household password: ")
		second, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("confirm password: %w", err)
		}

		if string(first) != string(second) {
			return "", errors.New("passwords do not match")
		}
		return string(first), nil
	}

	reader := bufio.NewReader(stdin)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read password from stdin: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func runBackup(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "Output SQLite snapshot path (defaults to the configured backup directory)")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "Usage: mediahub backup [--out <path>]")
		return 2
	}
	cfg, err := config.Load(getenv, nil)
	if err != nil {
		fmt.Fprintf(stderr, "backup: %v\n", err)
		return 1
	}
	source, err := db.OpenReadOnly(ctx, cfg.DatabasePath)
	if err != nil {
		fmt.Fprintf(stderr, "backup: %v\n", err)
		return 1
	}
	defer source.Close()
	info, err := backup.Snapshot(ctx, source, cfg.DatabasePath, cfg.BackupDir, *out, nil)
	if err != nil {
		fmt.Fprintf(stderr, "backup: %v\n", err)
		return 1
	}
	printSnapshot(stdout, info)
	return 0
}

func runRestore(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "Usage: mediahub restore <archive.json>") }
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	cfg, err := config.Load(getenv, nil)
	if err != nil {
		fmt.Fprintf(stderr, "restore: %v\n", err)
		return 1
	}
	payload, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "restore: %v\n", err)
		return 1
	}
	prepared, err := backup.PrepareRestore(ctx, payload)
	if err != nil {
		fmt.Fprintf(stderr, "restore: %v\n", err)
		return 1
	}
	// Hold the process lock across pre-restore snapshot, pending migrations, and
	// replacement so no concurrent restore, daemon startup, or sync can overlap.
	releaseLock, err := acquireDaemonLock(cfg.DatabasePath)
	if err != nil {
		fmt.Fprintf(stderr, "restore: another mediahub process holds the database lock (%v)\n", err)
		return 1
	}
	defer releaseLock()
	info, err := os.Stat(cfg.DatabasePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "restore: %v\n", err)
		return 1
	}
	// Initialize a new database, but avoid migrating an existing file before
	// the restore has secured its pre-restore snapshot.
	database, err := db.Open(ctx, db.Options{
		DataDir: cfg.DataDir, DatabasePath: cfg.DatabasePath,
		AutoMigrate: info == nil || info.Size() == 0,
	})
	if err != nil {
		fmt.Fprintf(stderr, "restore: %v\n", err)
		return 1
	}
	defer database.Close()
	snapshot, err := prepared.ApplyOffline(ctx, database, cfg.BackupDir)
	if err != nil {
		fmt.Fprintf(stderr, "restore: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "Household data restored. Pre-restore snapshot:")
	printSnapshot(stdout, snapshot)
	return 0
}

func printSnapshot(out io.Writer, info backup.SnapshotInfo) {
	fmt.Fprintf(out, "%s (%d bytes, SHA-256 %s)\n", info.Path, info.SizeBytes, info.SHA256)
}

// syncRuntimeFactory builds the BrowserRuntime selector; tests replace it.
var syncRuntimeFactory = syncRuntime

func syncRuntime(cfg config.Config) syncpkg.RuntimeFactory {
	return func(connection sqlc.Connection) syncpkg.BrowserRuntime {
		if !cfg.SyncEnabled || cfg.BrowserRuntime != connection.Adapter || connection.BrowserProfileRef == "" {
			return nil
		}
		var binary string
		kind := syncpkg.RuntimeKind(connection.Adapter)
		switch kind {
		case syncpkg.RuntimeKindAside:
			binary = cfg.AsideCLIPath
		case syncpkg.RuntimeKindPlaywright:
			binary = cfg.PlaywrightRunnerPath
		}
		if binary == "" {
			return nil
		}
		return syncpkg.NewHardenedBrowserRuntime(syncpkg.SubprocessRuntimeOptions{
			Kind: kind, BinaryPath: binary, BrowserProfileRef: connection.BrowserProfileRef,
		})
	}
}

func newScheduler(database *db.DB, cfg config.Config, logger *slog.Logger) *syncpkg.Scheduler {
	if !cfg.SyncEnabled || cfg.BrowserRuntime == "disabled" {
		return nil
	}
	return syncpkg.NewScheduler(syncpkg.SchedulerOptions{
		DB: database,
		Runner: syncpkg.ManualRunner{
			DB: database, Sink: syncpkg.NewLocalDBSyncSink(database, time.Now), Runtime: syncRuntimeFactory(cfg),
			Timezone: cfg.DefaultTimezone,
		},
		Logger: logger,
	})
}

const (
	syncOnceUsage         = "Usage: mediahub sync --once [--connection ID] [--capability CAP] [--force] [--timeout DUR]"
	defaultSyncOnceTimout = 30 * time.Minute
)

func runSync(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	once := fs.Bool("once", false, "Run a single sync pass and exit")
	connectionID := fs.String("connection", "", "Run only this connection ID (all enabled capabilities)")
	capability := fs.String("capability", "", "Run only this capability (history, watchlist, progress, billing)")
	force := fs.Bool("force", false, "Run every enabled connection even if it is not yet due")
	timeout := fs.Duration("timeout", defaultSyncOnceTimout, "Overall time limit for the run (0 disables)")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if !*once || fs.NArg() > 0 || *timeout < 0 {
		fmt.Fprintln(stderr, syncOnceUsage)
		return 2
	}
	req := syncpkg.OnceRequest{ConnectionID: *connectionID, Capability: syncpkg.Capability(*capability), Force: *force}
	if err := req.Validate(); err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 2
	}
	cfg, err := config.Load(getenv, nil)
	if err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 1
	}
	if !cfg.SyncEnabled || cfg.BrowserRuntime == "disabled" {
		fmt.Fprintln(stdout, "sync --once: browser collection is disabled")
		return 0
	}
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	var report syncpkg.OnceReport
	baseURL, state, probeErr := probeDaemon(ctx, cfg)
	switch state {
	case daemonRunning:
		fmt.Fprintf(stderr, "sync --once: dispatching to running daemon at %s\n", baseURL)
		report, err = dispatchToDaemon(ctx, baseURL, cfg.SyncIngestToken, req)
	case daemonAbsent:
		report, err = runSyncDirect(ctx, cfg, req)
	default:
		err = fmt.Errorf("cannot tell whether a mediahub daemon is running (%v); refusing to start an overlapping collector run", probeErr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 1
	}
	return printOnceReport(stdout, stderr, report)
}

func runSyncDirect(ctx context.Context, cfg config.Config, req syncpkg.OnceRequest) (syncpkg.OnceReport, error) {
	// Nothing answered on the loopback port; the daemon lock confirms no serve process
	// (including one still starting up) owns this database.
	releaseLock, err := acquireDaemonLock(cfg.DatabasePath)
	if err != nil {
		if errors.Is(err, errDaemonLockHeld) {
			return syncpkg.OnceReport{}, fmt.Errorf("a mediahub daemon holds the database lock but is not answering /api/health: %w", err)
		}
		return syncpkg.OnceReport{}, err
	}
	defer releaseLock()
	database, err := db.Open(ctx, db.Options{
		DataDir: cfg.DataDir, DatabasePath: cfg.DatabasePath, AutoMigrate: true,
	})
	if err != nil {
		return syncpkg.OnceReport{}, err
	}
	defer database.Close()
	// ManualRunner acquires and releases the fenced SQLite lease per run via
	// LeaseManager and commits through LocalDBSyncSink.
	scheduler := newScheduler(database, cfg, nil)
	return scheduler.RunOnce(ctx, req)
}

type daemonState int

const (
	daemonRunning      daemonState = iota // /api/health answered 200 {"status":"ok"}
	daemonAbsent                          // connection refused: positive evidence nothing listens
	daemonInconclusive                    // timeout, non-200, bad body, or any other error
)

// healthProbeTimeout bounds the /api/health probe; tests shorten it.
var healthProbeTimeout = 2 * time.Second

// probeDaemon classifies the local daemon. Only an explicit connection refusal counts as
// "absent"; anything ambiguous must not be treated as permission to run collectors directly.
func probeDaemon(ctx context.Context, cfg config.Config) (string, daemonState, error) {
	host := strings.TrimSpace(cfg.AppHost)
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	base := "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.AppPort))
	probeCtx, cancel := context.WithTimeout(ctx, healthProbeTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, base+"/api/health", nil)
	if err != nil {
		return "", daemonInconclusive, err
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return "", daemonAbsent, nil
		}
		return "", daemonInconclusive, err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", daemonInconclusive, fmt.Errorf("GET /api/health returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil || body.Status != "ok" {
		return "", daemonInconclusive, errors.New("GET /api/health returned an unexpected body")
	}
	return base, daemonRunning, nil
}

func dispatchToDaemon(ctx context.Context, baseURL, token string, req syncpkg.OnceRequest) (syncpkg.OnceReport, error) {
	if strings.TrimSpace(token) == "" {
		return syncpkg.OnceReport{}, errors.New("the mediahub daemon is running but SYNC_INGEST_TOKEN is not set; set it to dispatch sync --once to the daemon")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return syncpkg.OnceReport{}, err
	}
	path := syncpkg.InternalSyncTriggerPath
	ts, sig, err := syncpkg.SignSyncRequest(token, time.Now(), http.MethodPost, path, body)
	if err != nil {
		return syncpkg.OnceReport{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(body))
	if err != nil {
		return syncpkg.OnceReport{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
	httpReq.Header.Set(syncpkg.HeaderSyncSignature, sig)
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return syncpkg.OnceReport{}, fmt.Errorf("dispatch to daemon: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		var problem struct {
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(raw, &problem)
		return syncpkg.OnceReport{}, fmt.Errorf("daemon rejected sync trigger: HTTP %d: %s", resp.StatusCode, problem.Detail)
	}
	var report syncpkg.OnceReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return syncpkg.OnceReport{}, fmt.Errorf("decode daemon response: %w", err)
	}
	return report, nil
}

func printOnceReport(stdout, stderr io.Writer, report syncpkg.OnceReport) int {
	if len(report.Results) == 0 {
		fmt.Fprintln(stdout, "sync --once: nothing is due")
		return 0
	}
	for _, res := range report.Results {
		line := fmt.Sprintf("sync %s %s: %s", res.ConnectionID, res.Capability, res.Status)
		if len(res.SyncRunIDs) > 0 {
			line += " (run " + strings.Join(res.SyncRunIDs, ", ") + ")"
		}
		fmt.Fprintln(stdout, line)
		if res.Error != "" {
			fmt.Fprintf(stderr, "sync %s %s: %s\n", res.ConnectionID, res.Capability, res.Error)
		}
	}
	if report.Failed() {
		return 1
	}
	return 0
}

func runOpenAPI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("openapi", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "", "Output path for OpenAPI 3.1 JSON spec (defaults to stdout)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	spec, err := api.OpenAPISpec()
	if err != nil {
		fmt.Fprintf(stderr, "failed to generate OpenAPI spec: %v\n", err)
		return 1
	}
	spec = append(spec, '\n')

	if *outPath == "" {
		_, _ = stdout.Write(spec)
		return 0
	}
	if err := os.WriteFile(*outPath, spec, 0o644); err != nil {
		fmt.Fprintf(stderr, "failed to write %s: %v\n", *outPath, err)
		return 1
	}
	return 0
}

func newLogger(w io.Writer, level string) *slog.Logger {
	var slogLevel slog.Level
	switch level {
	case "debug":
		slogLevel = slog.LevelDebug
	case "warn":
		slogLevel = slog.LevelWarn
	case "error":
		slogLevel = slog.LevelError
	default:
		slogLevel = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slogLevel}))
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: mediahub <command> [flags]

Commands:
  serve           Start the HTTP API and embedded PWA server
  hash-password   Generate an Argon2id household password hash
  reset-password  Clear the SQLite household password override and restore .env fallback
  backup [--out <path>]        Create a consistent SQLite backup snapshot
  restore <archive.json>      Restore from a versioned JSON export bundle
  sync --once [--connection ID] [--capability CAP] [--force] [--timeout DUR]
                  Run due syncs once (dispatches to the running daemon when reachable)
  openapi         Emit the OpenAPI 3.1 JSON specification`)
}
