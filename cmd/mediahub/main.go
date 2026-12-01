package main

import (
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
	"syscall"
	"time"

	"github.com/henrysha/personal-media-hub/internal/api"
	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/web"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	spaFS, err := web.DistFS()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load embedded web assets: %v\n", err)
		os.Exit(1)
	}

	os.Exit(run(ctx, os.Args[1:], os.Getenv, spaFS, os.Stdout, os.Stderr))
}

func run(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	spaFS fs.FS,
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
		return runHashPassword(subargs, stdout, stderr)
	case "backup":
		return runBackup(subargs, stdout, stderr)
	case "restore":
		return runRestore(subargs, stdout, stderr)
	case "sync":
		return runSync(subargs, stdout, stderr)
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

	if !cfg.IsLoopback() {
		fmt.Fprintf(stderr, "startup security check failed: refusing non-loopback bind on %s until Phase 1 auth/origin/proxy middleware is enabled (Issue #4)\n", cfg.AppHost)
		return 1
	}

	logger := newLogger(stderr, cfg.LogLevel)

	if cfg.AuthSecret == "" || cfg.HouseholdPasswordHash == "" {
		logger.Warn("household auth credentials are not configured yet; loopback-only scaffold mode active")
	}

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

	srv := api.NewServer(spaFS)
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
		logger.Info("mediahub server listening", "addr", ln.Addr().String())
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

func runHashPassword(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hash-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fmt.Fprintln(stdout, "hash-password: not implemented yet (Phase 1 household auth)")
	return 0
}

func runBackup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fmt.Fprintln(stdout, "backup: not implemented yet (Phase 2 SQLite Online Backup API)")
	return 0
}

func runRestore(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fmt.Fprintln(stdout, "restore: not implemented yet (Phase 2 transactional lossless restore)")
	return 0
}

func runSync(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	once := fs.Bool("once", false, "Run a single sync pass and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *once {
		fmt.Fprintln(stdout, "sync --once: not implemented yet (Phase 3 browser collection)")
		return 0
	}
	fmt.Fprintln(stdout, "sync: pass --once for a single run (not implemented yet; Phase 3 browser collection)")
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
  hash-password   Generate an Argon2id household password hash (stub)
  backup          Create a consistent SQLite backup snapshot (stub)
  restore         Restore from a versioned JSON export bundle (stub)
  sync [--once]   Run streaming provider synchronization (stub)
  openapi         Emit the OpenAPI 3.1 JSON specification`)
}
