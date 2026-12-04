package main

import (
	"bufio"
	"context"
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

	srv := api.NewServer(api.ServerOptions{
		SPAFS:                 spaFS,
		DB:                    database,
		BackupDir:             cfg.BackupDir,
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
		SyncRuntime:           syncRuntime(cfg),
	})
	defer srv.Close()

	ln, err := net.Listen("tcp", cfg.ListenAddr())
	if err != nil {
		logger.Error("failed to bind HTTP listener", "addr", cfg.ListenAddr(), "error", err)
		return 1
	}

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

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
	if len(password) < auth.MinPasswordLength {
		fmt.Fprintf(stderr, "hash-password error: password must be at least %d characters\n", auth.MinPasswordLength)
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
	info, err := backup.Snapshot(ctx, source, cfg.BackupDir, *out, nil)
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
	snapshot, err := prepared.Apply(ctx, database, cfg.BackupDir, nil)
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

func runSync(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	once := fs.Bool("once", false, "Run a single sync pass and exit")
	connectionID := fs.String("connection", "", "Run only this connection ID")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if !*once || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "Usage: mediahub sync --once [--connection ID]")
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
	database, err := db.Open(ctx, db.Options{
		DataDir: cfg.DataDir, DatabasePath: cfg.DatabasePath, AutoMigrate: true,
	})
	if err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 1
	}
	defer database.Close()
	ids := []string{*connectionID}
	if *connectionID == "" {
		connections, err := database.ReadQueries().ListConnections(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "sync: %v\n", err)
			return 1
		}
		ids = ids[:0]
		for _, connection := range connections {
			if connection.Enabled != 0 {
				ids = append(ids, connection.ID)
			}
		}
	}
	runner := syncpkg.ManualRunner{
		DB: database, Sink: syncpkg.NewLocalDBSyncSink(database, time.Now), Runtime: syncRuntime(cfg),
		Timezone: cfg.DefaultTimezone,
	}
	code := 0
	for _, id := range ids {
		summaries, err := runner.Run(ctx, id)
		for _, summary := range summaries {
			fmt.Fprintf(stdout, "sync %s: %s (run %s)\n", summary.ConnectionID, summary.Status, summary.SyncRunID)
			if summary.Status == string(syncpkg.StatusFailed) || summary.Status == string(syncpkg.StatusAuthRequired) {
				code = 1
			}
		}
		if err != nil {
			fmt.Fprintf(stderr, "sync %s: %v\n", id, err)
			code = 1
		}
	}
	return code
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
  backup [--out <path>]        Create a consistent SQLite backup snapshot
  restore <archive.json>      Restore from a versioned JSON export bundle
  sync --once     Run a single pass for enabled streaming connections
  openapi         Emit the OpenAPI 3.1 JSON specification`)
}
