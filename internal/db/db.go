package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"modernc.org/sqlite"
)

const (
	writeDriverName = "mediahub_sqlite_rw"
	readDriverName  = "mediahub_sqlite_ro"
)

// DataSubdirs lists the mutable runtime directories initialized under DATA_DIR
// with 0700 permissions (Design Doc Section 12.4).
var DataSubdirs = []string{
	"db",
	"posters",
	"backups",
	"browser-profiles",
	"debug",
}

var (
	registerDriverOnce sync.Once

	writePragmaStatements = []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
		"PRAGMA temp_store = MEMORY",
	}

	// Read pool connections open with mode=ro and enforce query_only = ON
	// so mutations/DDL can never bypass dbWrite. journal_mode = WAL is
	// database-persistent and initialized by dbWrite before dbRead opens.
	readPragmaStatements = []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
		"PRAGMA temp_store = MEMORY",
		"PRAGMA query_only = ON",
	}
)

func registerDrivers() {
	registerDriverOnce.Do(func() {
		writeDrv := &sqlite.Driver{}
		writeDrv.RegisterConnectionHook(makePragmaHook(writePragmaStatements))
		sql.Register(writeDriverName, writeDrv)

		readDrv := &sqlite.Driver{}
		readDrv.RegisterConnectionHook(makePragmaHook(readPragmaStatements))
		sql.Register(readDriverName, readDrv)
	})
}

func makePragmaHook(stmts []string) sqlite.ConnectionHookFn {
	return func(conn sqlite.ExecQuerierContext, _ string) error {
		ctx := context.Background()
		for _, stmt := range stmts {
			if _, err := conn.ExecContext(ctx, stmt, nil); err != nil {
				return fmt.Errorf("apply connection pragma %q: %w", stmt, err)
			}
		}
		return nil
	}
}

// Options configures opening the process-owned dual-pool SQLite database.
type Options struct {
	// DataDir is the root directory for mutable runtime state (e.g. ./data).
	// When non-empty, InitDataDirs creates {db,posters,backups,browser-profiles,debug}
	// with 0700 permissions.
	DataDir string
	// DatabasePath is the path to the SQLite database file (e.g. ./data/db/media.sqlite).
	DatabasePath string
	// AutoMigrate runs all embedded sequential migrations before returning when true.
	AutoMigrate bool
}

// DB owns the single-writer and concurrent read-only WAL reader SQLite connection pools.
type DB struct {
	path  string
	write *sql.DB
	read  *sql.DB
}

// InitDataDirs creates dataDir and its standard subdirectories
// (db, posters, backups, browser-profiles, debug) with 0700 permissions.
func InitDataDirs(dataDir string) error {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return errors.New("data directory must not be empty")
	}

	if err := ensureDir0700(dataDir); err != nil {
		return err
	}
	for _, sub := range DataSubdirs {
		if err := ensureDir0700(filepath.Join(dataDir, sub)); err != nil {
			return err
		}
	}
	return nil
}

func ensureDir0700(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod 0700 %s: %w", dir, err)
	}
	return nil
}

// ensureParentDirExists ensures dir exists as a directory.
// If dir does not exist, it creates any missing directories with 0700 permissions
// without altering the permissions of already-existing ancestor directories.
// If dir already exists, its permissions are left untouched; an error is returned
// if it is not a directory.
func ensureParentDirExists(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("database parent path %s is not a directory", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat database parent directory %s: %w", dir, err)
	}

	// Collect missing directories from leaf upward so we chmod 0700 only on
	// directories we actually create (avoiding umask loosening while preserving
	// unrelated pre-existing ancestor directories).
	var missing []string
	cur := filepath.Clean(dir)
	for {
		st, statErr := os.Stat(cur)
		if statErr == nil {
			if !st.IsDir() {
				return fmt.Errorf("database parent ancestor %s is not a directory", cur)
			}
			break
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("stat database parent directory %s: %w", cur, statErr)
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o700); err != nil {
			return fmt.Errorf("create directory %s: %w", missing[i], err)
		}
		if err := os.Chmod(missing[i], 0o700); err != nil {
			return fmt.Errorf("chmod 0700 %s: %w", missing[i], err)
		}
	}
	return nil
}

func ensureFile0600(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("create database file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close database file %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("chmod 0600 %s: %w", path, err)
	}
	return nil
}

func chmodIfExists(path string, mode os.FileMode) error {
	if err := os.Chmod(path, mode); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("chmod %04o %s: %w", mode, path, err)
	}
	return nil
}

// Open initializes app-owned data directories (when DataDir is set) and DB file
// permissions, opens the single-writer (dbWrite) pool, optionally runs embedded
// migrations, and opens the concurrent read-only WAL reader (dbRead) pool.
func Open(ctx context.Context, opts Options) (*DB, error) {
	registerDrivers()

	dbPath := strings.TrimSpace(opts.DatabasePath)
	if dbPath == "" {
		return nil, errors.New("database path must not be empty")
	}

	if opts.DataDir != "" {
		if err := InitDataDirs(opts.DataDir); err != nil {
			return nil, err
		}
	}

	dbDir := filepath.Dir(dbPath)
	if err := ensureParentDirExists(dbDir); err != nil {
		return nil, err
	}
	if err := ensureFile0600(dbPath); err != nil {
		return nil, err
	}

	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve database path %s: %w", dbPath, err)
	}

	writeDSN := buildWriteDSN(absPath)
	writeDB, err := sql.Open(writeDriverName, writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open write pool: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	if err := writeDB.PingContext(ctx); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("ping write pool: %w", err)
	}

	d := &DB{
		path:  absPath,
		write: writeDB,
	}

	if opts.AutoMigrate {
		if err := d.Migrate(ctx); err != nil {
			_ = d.Close()
			return nil, fmt.Errorf("apply migrations: %w", err)
		}
	}

	// Open dbRead after dbWrite has initialized WAL mode (and any migrations)
	// so mode=ro connections always see an initialized WAL database.
	readDB, err := OpenReadOnly(ctx, absPath)
	if err != nil {
		_ = d.Close()
		return nil, fmt.Errorf("open read pool: %w", err)
	}
	d.read = readDB

	// Enforce 0600 permissions on the DB file and any WAL/SHM sidecar files.
	if err := enforceDBFilePermissions(absPath); err != nil {
		_ = d.Close()
		return nil, err
	}

	return d, nil
}

// OpenReadOnly opens an existing SQLite database for WAL-aware reads.
func OpenReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	registerDrivers()
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	readDB, err := sql.Open(readDriverName, buildReadDSN(absPath))
	if err != nil {
		return nil, err
	}
	maxConns := ReadPoolSize()
	readDB.SetMaxOpenConns(maxConns)
	readDB.SetMaxIdleConns(maxConns)
	if err := readDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		return nil, fmt.Errorf("ping read pool: %w", err)
	}
	return readDB, nil
}

// ReadPoolSize returns max(4, runtime.NumCPU()) per Design Doc Section 4.4.
func ReadPoolSize() int {
	if n := runtime.NumCPU(); n > 4 {
		return n
	}
	return 4
}

func buildWriteDSN(absPath string) string {
	u := url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(absPath),
	}
	q := u.Query()
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	return u.String()
}

func buildReadDSN(absPath string) string {
	u := url.URL{
		Scheme: "file",
		Path:   filepath.ToSlash(absPath),
	}
	q := u.Query()
	q.Set("mode", "ro")
	u.RawQuery = q.Encode()
	return u.String()
}

func enforceDBFilePermissions(absPath string) error {
	if err := chmodIfExists(absPath, 0o600); err != nil {
		return err
	}
	if err := chmodIfExists(absPath+"-wal", 0o600); err != nil {
		return err
	}
	if err := chmodIfExists(absPath+"-shm", 0o600); err != nil {
		return err
	}
	return nil
}

// Path returns the resolved absolute path of the SQLite database file.
func (d *DB) Path() string {
	return d.path
}

// Write returns the single-connection writer pool (MaxOpenConns=1, BEGIN IMMEDIATE).
func (d *DB) Write() *sql.DB {
	return d.write
}

// Read returns the concurrent read-only WAL reader pool (MaxOpenConns=max(4, NumCPU), mode=ro, query_only=ON).
func (d *DB) Read() *sql.DB {
	return d.read
}

// ReadQueries returns a sqlc Queries handle bound to the concurrent read-only WAL reader pool.
func (d *DB) ReadQueries() *sqlc.Queries {
	return sqlc.New(d.read)
}

// WriteQueries returns a sqlc Queries handle bound to the single-writer pool.
func (d *DB) WriteQueries() *sqlc.Queries {
	return sqlc.New(d.write)
}

// WithWriteQueries executes fn inside a BEGIN IMMEDIATE transaction on dbWrite
// with a transaction-scoped *sqlc.Queries handle.
func (d *DB) WithWriteQueries(ctx context.Context, fn func(ctx context.Context, q *sqlc.Queries) error) error {
	return d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return fn(ctx, sqlc.New(tx))
	})
}

// Close closes both the reader and writer pools.
func (d *DB) Close() error {
	var errs []error
	if d.read != nil {
		if err := d.read.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close read pool: %w", err))
		}
	}
	if d.write != nil {
		if err := d.write.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close write pool: %w", err))
		}
	}
	return errors.Join(errs...)
}

// BeginImmediate starts a BEGIN IMMEDIATE write transaction on dbWrite.
func (d *DB) BeginImmediate(ctx context.Context) (*sql.Tx, error) {
	return d.write.BeginTx(ctx, nil)
}

// WithWriteTx executes fn inside a BEGIN IMMEDIATE transaction on dbWrite,
// committing if fn returns nil or rolling back on error or panic.
func (d *DB) WithWriteTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) (err error) {
	tx, err := d.BeginImmediate(ctx)
	if err != nil {
		return fmt.Errorf("begin immediate transaction: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if err = fn(ctx, tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit write transaction: %w", err)
	}
	return nil
}
