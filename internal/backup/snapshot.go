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
)

const (
	manualPrefix     = "snapshot-"
	preRestorePrefix = "pre-restore-"
	exportPrefix     = "export-"
	snapshotLayout   = "20060102T150405.000000000Z"
)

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
}

// Authorize checks access within the same database view as the operation.
type Authorize func(context.Context, *sql.Tx) error

// Snapshot takes a consistent SQLite Online Backup from a pinned WAL read view.
// An explicit output path must not already exist.
func Snapshot(ctx context.Context, source *sql.DB, dir, out string, authorize Authorize) (SnapshotInfo, error) {
	return snapshot(ctx, source, dir, out, manualPrefix, authorize)
}

func snapshot(ctx context.Context, source *sql.DB, dir, out, prefix string, authorize Authorize) (SnapshotInfo, error) {
	return snapshotAt(ctx, source, dir, out, prefix, authorize, time.Now().UTC())
}

func snapshotAt(ctx context.Context, source *sql.DB, dir, out, prefix string, authorize Authorize, now time.Time) (SnapshotInfo, error) {
	if out == "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return SnapshotInfo{}, err
		}
		out = filepath.Join(dir, prefix+now.Format(snapshotLayout)+".sqlite")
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
	// Switch the copy out of WAL mode so it opens as a standalone file
	// even in a directory where SQLite cannot create sidecars.
	var result string
	if err := database.QueryRowContext(ctx, "PRAGMA journal_mode = DELETE").Scan(&result); err != nil {
		return err
	}
	if result != "delete" {
		return errors.New("snapshot could not leave WAL mode")
	}
	return checkIntegrity(ctx, database)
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
		created, kind := managedSnapshot(name)
		if kind == "" {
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
			results = append(results, SnapshotInfo{Filename: name, SizeBytes: info.Size(), CreatedAt: created, Kind: kind})
		}
	}
	slices.SortFunc(results, func(a, b SnapshotInfo) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return results, nil
}

func managedSnapshot(name string) (time.Time, SnapshotKind) {
	for _, format := range []struct {
		prefix, suffix string
		kind           SnapshotKind
	}{
		{manualPrefix, ".sqlite", KindSQLite},
		{preRestorePrefix, ".sqlite", KindSQLite},
		{exportPrefix, ".json", KindJSON},
	} {
		stamp, prefixed := strings.CutPrefix(name, format.prefix)
		stamp, suffixed := strings.CutSuffix(stamp, format.suffix)
		if prefixed && suffixed {
			created, err := time.Parse(snapshotLayout, stamp)
			if err == nil && created.Format(snapshotLayout) == stamp {
				return created, format.kind
			}
		}
	}
	return time.Time{}, ""
}
