package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db"
)

func TestOnlineSnapshotWithWALReadersAndWriters(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	live, err := db.Open(ctx, db.Options{
		DataDir: dir, DatabasePath: filepath.Join(dir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	_, err = live.Write().ExecContext(ctx, `
		PRAGMA wal_autocheckpoint = 0;
		CREATE TABLE generations (
			id INTEGER PRIMARY KEY,
			a TEXT NOT NULL,
			b TEXT NOT NULL,
			body BLOB NOT NULL
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	oldReader, err := live.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer oldReader.Rollback()
	var count int
	if err := oldReader.QueryRowContext(ctx, "SELECT count(*) FROM generations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("old read view: count %d, error %v", count, err)
	}
	// Keep the baseline pages exclusively in the WAL and make the copy
	// span multiple steps.
	if _, err := live.Write().ExecContext(ctx, `
		WITH RECURSIVE ids(id) AS (SELECT 1 UNION ALL SELECT id + 1 FROM ids WHERE id < 160)
		INSERT INTO generations SELECT id, 'baseline', 'baseline', zeroblob(4096) FROM ids;
	`); err != nil {
		t.Fatal(err)
	}
	pinned := make(chan struct{})
	writerActive := make(chan error, 1)
	writerDone := make(chan error, 1)
	releaseWriter := make(chan struct{})
	defer close(releaseWriter)
	go func() {
		select {
		case <-pinned:
		case <-ctx.Done():
			writerActive <- ctx.Err()
			return
		}
		if _, err := live.Write().ExecContext(ctx, "UPDATE generations SET a = 'updated', b = 'updated'"); err != nil {
			writerActive <- err
			return
		}
		tx, err := live.BeginImmediate(ctx)
		if err != nil {
			writerActive <- err
			return
		}
		defer tx.Rollback()
		_, err = tx.ExecContext(ctx, "UPDATE generations SET a = 'in-flight', b = 'in-flight'")
		writerActive <- err
		if err == nil {
			<-releaseWriter
			writerDone <- tx.Rollback()
		}
	}()
	info, err := Snapshot(ctx, live.Read(), live.Path(), filepath.Join(dir, "backups"), "", func(ctx context.Context, view *sql.Tx) error {
		if err := view.QueryRowContext(ctx, "SELECT count(*) FROM generations").Scan(&count); err != nil {
			return err
		}
		if count != 160 {
			return fmt.Errorf("pinned read saw %d of 160 WAL rows", count)
		}
		close(pinned)
		return <-writerActive
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := oldReader.QueryRowContext(ctx, "SELECT count(*) FROM generations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("concurrent read view changed: count %d, error %v", count, err)
	}
	var latest string
	if err := live.Read().QueryRowContext(ctx, "SELECT a FROM generations WHERE id = 1").Scan(&latest); err != nil || latest != "updated" {
		t.Fatalf("concurrent write failed: state %q, error %v", latest, err)
	}
	file, err := os.Stat(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if file.Mode().Perm() != 0o600 || file.Size() != info.SizeBytes {
		t.Fatalf("snapshot metadata = mode %o, size %d, reported %d", file.Mode().Perm(), file.Size(), info.SizeBytes)
	}
	payload, err := os.ReadFile(info.Path)
	if err != nil || info.SHA256 != fmt.Sprintf("%x", sha256.Sum256(payload)) {
		t.Fatalf("snapshot checksum = %q, read error %v", info.SHA256, err)
	}
	snapshots, err := List(filepath.Join(dir, "backups"))
	if err != nil || len(snapshots) != 1 || snapshots[0].Filename != info.Filename {
		t.Fatalf("listed snapshots = %+v, error %v", snapshots, err)
	}
	uri := (&url.URL{Scheme: "file", Path: info.Path, RawQuery: "mode=ro&immutable=1"}).String()
	copy, err := sql.Open("sqlite", uri)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	var integrity string
	if err := copy.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity check = %q, error %v", integrity, err)
	}
	if err := checkForeignKeys(ctx, copy); err != nil {
		t.Fatal(err)
	}
	if err := copy.QueryRowContext(ctx, "SELECT count(*) FROM generations WHERE a = 'baseline' AND b = 'baseline'").Scan(&count); err != nil || count != 160 {
		t.Fatalf("backup did not preserve pinned WAL view: count %d, error %v", count, err)
	}
	releaseWriter <- struct{}{}
	if err := <-writerDone; err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotScrubsHouseholdPasswordHash(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dir := t.TempDir()
	live, err := db.Open(ctx, db.Options{
		DataDir: dir, DatabasePath: filepath.Join(dir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()

	const (
		secretHash = "$argon2id$v=19$m=65536,t=3,p=2$UNIQUEPASSWORDSALT1234$UNIQUEPASSWORDHASHVALUE1234567890ABCDEFGHIJ"
		now        = "2026-12-07T18:00:00Z"
	)
	if _, err := live.Write().ExecContext(ctx, `
		INSERT INTO settings (key, value_json, updated_at) VALUES
			(?, ?, ?),
			('timezone', '"America/New_York"', ?);
	`, auth.HouseholdPasswordHashSettingKey, `"`+secretHash+`"`, now, now); err != nil {
		t.Fatal(err)
	}

	info, err := Snapshot(ctx, live.Read(), live.Path(), filepath.Join(dir, "backups"), "", nil)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	// 1. Raw snapshot file bytes must not contain the hash or setting key anywhere.
	rawBytes, err := os.ReadFile(info.Path)
	if err != nil {
		t.Fatalf("read snapshot file: %v", err)
	}
	if bytes.Contains(rawBytes, []byte(secretHash)) {
		t.Fatalf("raw SQLite snapshot bytes contain the household Argon2id hash")
	}
	if bytes.Contains(rawBytes, []byte(auth.HouseholdPasswordHashSettingKey)) {
		t.Fatalf("raw SQLite snapshot bytes contain %q", auth.HouseholdPasswordHashSettingKey)
	}

	// 2. Snapshot DB must omit household_password_hash while retaining normal settings.
	uri := (&url.URL{Scheme: "file", Path: info.Path, RawQuery: "mode=ro&immutable=1"}).String()
	snapDB, err := sql.Open("sqlite", uri)
	if err != nil {
		t.Fatal(err)
	}
	defer snapDB.Close()

	var hashCount int
	if err := snapDB.QueryRowContext(ctx,
		"SELECT count(*) FROM settings WHERE key = ?",
		auth.HouseholdPasswordHashSettingKey,
	).Scan(&hashCount); err != nil {
		t.Fatal(err)
	}
	if hashCount != 0 {
		t.Fatalf("snapshot settings household_password_hash count = %d, want 0", hashCount)
	}

	var tz string
	if err := snapDB.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&tz); err != nil || tz != `"America/New_York"` {
		t.Fatalf("snapshot timezone = %q (err=%v), want America/New_York", tz, err)
	}

	// 3. Live DB must still retain its household_password_hash untouched.
	var liveHash string
	if err := live.Read().QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE key = ?",
		auth.HouseholdPasswordHashSettingKey,
	).Scan(&liveHash); err != nil || liveHash != `"`+secretHash+`"` {
		t.Fatalf("live DB household_password_hash = %q (err=%v), want %q", liveHash, err, `"`+secretHash+`"`)
	}
}
