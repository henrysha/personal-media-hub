package backup

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
)

func backupTestDB(t *testing.T) *db.DB {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	database, err := db.Open(t.Context(), db.Options{
		DataDir: dir, DatabasePath: filepath.Join(dir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func TestSchedulerStartupAndWake(t *testing.T) {
	database := backupTestDB(t)
	dir := filepath.Join(t.TempDir(), "backups")
	options := ScheduleOptions{Enabled: true, JSONExport: true, Retention: Retention{Count: 2}}
	s := NewScheduler(database, dir, options, nil)
	now := time.Now().UTC().Truncate(time.Second)
	s.now = func() time.Time { return now }

	expect := func(wantCount int) {
		t.Helper()
		status := s.Status()
		if status.LastStatus != "ok" || status.LastBackupAt == nil || !status.LastBackupAt.Equal(now) ||
			status.NextBackupAt == nil || !status.NextBackupAt.Equal(now.Add(backupInterval)) {
			t.Fatalf("unexpected scheduler status: %+v", status)
		}
		files, err := s.List()
		if err != nil || len(files) != wantCount {
			t.Fatalf("backup files = %+v, %v, want %d", files, err, wantCount)
		}
		kinds := map[SnapshotKind]int{}
		for _, file := range files {
			kinds[file.Kind]++
			info, err := os.Stat(filepath.Join(dir, file.Filename))
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("backup %s permissions: %v, %v", file.Filename, info, err)
			}
		}
		if kinds[KindSQLite] != wantCount/2 || kinds[KindJSON] != wantCount/2 {
			t.Fatalf("unexpected backup formats: %v", kinds)
		}
	}

	s.check(t.Context())
	expect(2)
	s = NewScheduler(database, dir, options, nil) // Restart with current on-disk backups.
	s.now = func() time.Time { return now }
	s.check(t.Context())
	expect(2)

	now = now.Add(3 * backupInterval) // Miss several runs while the host sleeps.
	var checks sync.WaitGroup
	for range 5 {
		checks.Go(func() { s.check(t.Context()) })
	}
	checks.Wait()
	expect(4)

	now = now.Add(backupInterval)
	s.check(t.Context())
	expect(4) // The older pair was pruned.
}

func TestSchedulerFailureAndRecovery(t *testing.T) {
	database := backupTestDB(t)
	dir := filepath.Join(t.TempDir(), "backup-dir-private")
	s := NewScheduler(database, dir, ScheduleOptions{Enabled: true}, nil)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	if err := os.WriteFile(dir, []byte("block backup directory creation"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.check(t.Context())
	failed := s.Status()
	if failed.LastStatus != "failed" || failed.LastBackupAt != nil || failed.LastError == "" ||
		strings.Contains(failed.LastError, dir) || !failed.NextBackupAt.Equal(now.Add(retryInterval)) {
		t.Fatalf("failure status: %+v", failed)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	s.check(t.Context())
	if s.Status().LastStatus != "failed" {
		t.Fatal("retried before the backoff expired")
	}
	now = now.Add(retryInterval)
	s.check(t.Context())
	if status := s.Status(); status.LastStatus != "ok" || status.LastBackupAt == nil || status.LastError != "" {
		t.Fatalf("recovery status: %+v", status)
	}
}

func TestSchedulerRunCancelsAndDrains(t *testing.T) {
	database := backupTestDB(t)
	s := NewScheduler(database, t.TempDir(), ScheduleOptions{Enabled: true}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Block the scheduler in its SQLite read. The queued manual backup
	// cannot enter until Run has cancelled and released the gate.
	database.Read().SetMaxOpenConns(1)
	blocker, err := database.Read().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	for database.Read().Stats().WaitCount == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("scheduler did not start the overdue backup")
		case <-time.After(time.Millisecond):
		}
	}

	manualCtx, cancelManual := context.WithCancel(t.Context())
	cancelManual()
	if _, err := s.Create(manualCtx, func(context.Context, *sql.Tx) error {
		t.Error("cancelled manual backup entered the SQLite operation")
		return nil
	}); err == nil {
		t.Fatal("cancelled manual backup succeeded")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler failed to drain on shutdown")
	}
	if status := s.Status(); status.LastStatus != "" || status.LastBackupAt != nil {
		t.Fatalf("shutdown recorded an interrupted backup: %+v", status)
	}
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(t.Context(), nil); err != nil {
		t.Fatalf("scheduler left the gate or connection locked: %v", err)
	}
}
