package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"

	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const snapshotLayout = "20060102T150405.000000000Z"

type backupSeries string

const (
	routineSeries  backupSeries = "snapshot-"
	rollbackSeries backupSeries = "pre-restore-"
	exportSeries   backupSeries = "export-"
)

func (s backupSeries) fileType() (SnapshotKind, string) {
	if s == exportSeries {
		return KindJSON, ".json"
	}
	return KindSQLite, ".sqlite"
}

func (s backupSeries) filename(scope string, now time.Time) string {
	_, suffix := s.fileType()
	stamp := now.Format(snapshotLayout)
	if scope != "" {
		stamp += "-" + scope
	}
	return string(s) + stamp + suffix
}

type SnapshotKind string

const (
	KindSQLite SnapshotKind = "sqlite"
	KindJSON   SnapshotKind = "json"
)

type SnapshotInfo struct {
	Filename  string       `json:"filename"`
	SizeBytes int64        `json:"size_bytes"`
	CreatedAt time.Time    `json:"created_at"`
	Kind      SnapshotKind `json:"kind" enum:"sqlite,json"`
	SHA256    string       `json:"sha256,omitempty"`
	Path      string       `json:"-"`
	series    backupSeries
	scope     string
}

// Authorize checks access within the same database view as the operation.
type Authorize func(context.Context, *sql.Tx) error

// Snapshot takes a consistent SQLite Online Backup from a pinned WAL read view.
// An explicit output path must not already exist.
func Snapshot(ctx context.Context, source *sql.DB, databasePath, dir, out string, authorize Authorize) (SnapshotInfo, error) {
	var scope string
	if out == "" {
		var err error
		scope, err = readInstanceID(ctx, sqlc.New(source))
		if errors.Is(err, sql.ErrNoRows) {
			live, openErr := db.Open(ctx, db.Options{DatabasePath: databasePath})
			if openErr != nil {
				return SnapshotInfo{}, openErr
			}
			defer live.Close()
			scope, err = instanceID(ctx, live)
		}
		if err != nil {
			return SnapshotInfo{}, err
		}
	}
	return snapshotAt(ctx, source, dir, out, scope, routineSeries, authorize, time.Now().UTC())
}

func snapshotAt(ctx context.Context, source *sql.DB, dir, out, scope string, series backupSeries, authorize Authorize, now time.Time) (SnapshotInfo, error) {
	if out == "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return SnapshotInfo{}, err
		}
		out = filepath.Join(dir, series.filename(scope, now))
	}
	out, err := filepath.Abs(out)
	if err != nil {
		return SnapshotInfo{}, err
	}
	f, err := os.CreateTemp(filepath.Dir(out), ".mediahub-snapshot-*")
	if err != nil {
		return SnapshotInfo{}, err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err := errors.Join(f.Chmod(0o600), f.Close()); err != nil {
		return SnapshotInfo{}, err
	}

	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(temp), RawQuery: "mode=rw"}).String()
	if err := copySnapshot(ctx, source, uri, authorize); err != nil {
		return SnapshotInfo{}, fmt.Errorf("copy SQLite snapshot: %w", err)
	}
	if err := verifySnapshot(ctx, uri); err != nil {
		return SnapshotInfo{}, fmt.Errorf("verify SQLite snapshot: %w", err)
	}
	f, err = os.OpenFile(temp, os.O_RDWR, 0)
	if err != nil {
		return SnapshotInfo{}, err
	}
	defer f.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, f)
	if err != nil {
		return SnapshotInfo{}, err
	}
	if err := f.Sync(); err != nil {
		return SnapshotInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return SnapshotInfo{}, err
	}
	if err := publish(temp, out); err != nil {
		return SnapshotInfo{}, err
	}
	return SnapshotInfo{
		Filename: filepath.Base(out), Path: out, SizeBytes: size,
		CreatedAt: now, Kind: KindSQLite, SHA256: fmt.Sprintf("%x", hash.Sum(nil)),
		series: series, scope: scope,
	}, nil
}

func publish(temp, out string) error {
	// Link the synced file atomically, without replacing an existing path
	// such as the live database. The temporary name is removed on return.
	if err := os.Link(temp, out); err != nil {
		return fmt.Errorf("publish backup: %w", err)
	}
	parent, err := os.Open(filepath.Dir(out))
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync backup directory: %w", err)
	}
	return nil
}

func copySnapshot(ctx context.Context, source *sql.DB, uri string, authorize Authorize) error {
	conn, err := source.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if authorize != nil {
		if err := authorize(ctx, tx); err != nil {
			return err
		}
	}
	// A read pins the WAL view before the first step, so concurrent writes
	// can proceed without restarting a multi-step backup.
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&count); err != nil {
		return err
	}
	return conn.Raw(func(raw any) (err error) {
		source, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite driver does not support online backups")
		}
		backup, err := source.NewBackup(uri)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, backup.Finish()) }()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			more, err := backup.Step(128)
			if err != nil || !more {
				return err
			}
		}
	})
}

func verifySnapshot(ctx context.Context, uri string) error {
	database, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	// Switch the copy out of WAL mode so it opens as a standalone file
	// even in a directory where SQLite cannot create sidecars.
	var result string
	if err := database.QueryRowContext(ctx, "PRAGMA journal_mode = DELETE").Scan(&result); err != nil {
		return err
	}
	if result != "delete" {
		return errors.New("snapshot could not leave WAL mode")
	}
	if err := scrubSnapshotCredentials(ctx, database); err != nil {
		return err
	}
	return checkIntegrity(ctx, database)
}

// scrubSnapshotCredentials removes household_password_hash from the temporary
// snapshot and compacts it with VACUUM so raw SQLite pages do not retain the hash.
func scrubSnapshotCredentials(ctx context.Context, database *sql.DB) error {
	var hasSettings int
	if err := database.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'settings'",
	).Scan(&hasSettings); err != nil {
		return err
	}
	if hasSettings == 0 {
		return nil
	}
	if _, err := database.ExecContext(ctx, "PRAGMA secure_delete = ON"); err != nil {
		return err
	}
	res, err := database.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", auth.HouseholdPasswordHashSettingKey)
	if err != nil {
		return err
	}
	deleted, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if deleted > 0 {
		if _, err := database.ExecContext(ctx, "VACUUM"); err != nil {
			return fmt.Errorf("vacuum scrubbed snapshot: %w", err)
		}
	}
	return nil
}

func checkIntegrity(ctx context.Context, database *sql.DB) error {
	var result string
	if err := database.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("snapshot integrity check failed")
	}
	return checkForeignKeys(ctx, database)
}

// List returns only app-managed, published snapshots, newest first.
func List(dir string) ([]SnapshotInfo, error) {
	results := []SnapshotInfo{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return results, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() {
			continue
		}
		snapshot := managedSnapshot(name)
		if snapshot.series == "" {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			snapshot.SizeBytes = info.Size()
			results = append(results, snapshot)
		}
	}
	slices.SortFunc(results, func(a, b SnapshotInfo) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return results, nil
}

func managedSnapshot(name string) SnapshotInfo {
	for _, series := range []backupSeries{routineSeries, rollbackSeries, exportSeries} {
		kind, suffix := series.fileType()
		stamp, prefixed := strings.CutPrefix(name, string(series))
		stamp, suffixed := strings.CutSuffix(stamp, suffix)
		if prefixed && suffixed {
			stamp, scope, tagged := strings.Cut(stamp, "-")
			if tagged && !validInstanceID(scope) {
				return SnapshotInfo{}
			}
			created, err := time.Parse(snapshotLayout, stamp)
			if err == nil && created.Format(snapshotLayout) == stamp {
				return SnapshotInfo{Filename: name, CreatedAt: created, Kind: kind, series: series, scope: scope}
			}
		}
	}
	return SnapshotInfo{}
}
