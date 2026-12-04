package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
	s := NewScheduler(t.Context(), database, dir, options, nil)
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
	s = NewScheduler(t.Context(), database, dir, options, nil) // Restart with current on-disk backups.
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
	s := NewScheduler(t.Context(), database, dir, ScheduleOptions{Enabled: true}, nil)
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

func TestOverdueBackupPreservesPreRestoreRollback(t *testing.T) {
	ctx := t.Context()
	database := backupTestDB(t)
	dir := t.TempDir()
	s := NewScheduler(ctx, database, dir, ScheduleOptions{Enabled: true, Retention: Retention{Count: 1}}, nil)
	now := time.Now().UTC().Add(-2 * backupInterval)
	s.now = func() time.Time { return now }
	s.check(ctx)
	oldRoutine := routineSeries.filename(s.scope, now)
	if _, err := os.Stat(filepath.Join(dir, oldRoutine)); err != nil {
		t.Fatal(err)
	}

	const original = `"America/New_York"`
	if _, err := database.Write().ExecContext(ctx, "INSERT INTO settings VALUES ('timezone', ?, '2026-01-01T00:00:00Z')", original); err != nil {
		t.Fatal(err)
	}
	archive, err := Export(ctx, database.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	archive.Tables["settings"][0]["value_json"] = `"Asia/Seoul"`
	payload, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareRestore(ctx, payload)
	if err != nil {
		t.Fatal(err)
	}

	rollback, err := s.Restore(ctx, prepared, nil)
	if err != nil {
		t.Fatal(err)
	}
	now = rollback.CreatedAt.Add(time.Millisecond)
	s.check(ctx)
	files, err := s.List()
	if err != nil || len(files) != 2 || files[0].Filename != routineSeries.filename(s.scope, now) || files[1].Filename != rollback.Filename {
		t.Fatalf("rotation should keep the new routine backup and the pre-restore copy: %v, %v", files, err)
	}
	previous, err := db.OpenReadOnly(ctx, rollback.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	var zone string
	if err := previous.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&zone); err != nil || zone != original {
		t.Fatalf("rollback copy timezone = %s, %v, want %s", zone, err, original)
	}
}

func TestSchedulersIsolateSharedBackupDirectory(t *testing.T) {
	ctx := t.Context()
	first, second := backupTestDB(t), backupTestDB(t)
	dir := t.TempDir()
	now := time.Now().UTC()
	legacy, err := snapshotAt(ctx, first.Read(), dir, "", "", routineSeries, nil, now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	options := ScheduleOptions{Enabled: true, JSONExport: true, Retention: Retention{Count: 1, Days: 1}}
	start := func(database *db.DB) *Scheduler {
		t.Helper()
		s := NewScheduler(ctx, database, dir, options, nil)
		s.now = func() time.Time { return now }
		if status := s.Status(); status.LastBackupAt != nil || status.LastStatus != "" {
			t.Fatalf("scheduler credited a foreign or legacy backup: %+v", status)
		}
		s.check(ctx)
		return s
	}
	a, b := start(first), start(second)
	if a.scope == b.scope {
		t.Fatal("different database paths use the same backup scope")
	}

	expectFiles := func(s *Scheduler, created time.Time) {
		t.Helper()
		files, err := s.List()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, file := range files {
			got = append(got, file.Filename)
		}
		want := []string{legacy.Filename, routineSeries.filename(s.scope, created), exportSeries.filename(s.scope, created)}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("visible files for scope %s = %v, want %v", s.scope, got, want)
		}
	}
	before := now
	expectFiles(a, before)
	expectFiles(b, before)
	now = now.Add(2 * backupInterval)
	a.check(ctx)
	expectFiles(a, now)
	expectFiles(b, before)
	b.check(ctx)
	expectFiles(a, now)
	expectFiles(b, now)
}

func TestSchedulerStartupIgnoresCorruptBackups(t *testing.T) {
	for _, corruptSeries := range []backupSeries{routineSeries, exportSeries} {
		t.Run(string(corruptSeries), func(t *testing.T) {
			ctx := t.Context()
			database := backupTestDB(t)
			dir := t.TempDir()
			options := ScheduleOptions{Enabled: true, JSONExport: true, Retention: Retention{Count: 1}}
			initial := NewScheduler(ctx, database, dir, options, nil)
			now := time.Now().UTC()
			initial.now = func() time.Time { return now }
			initial.check(ctx)
			corruptFile := corruptSeries.filename(initial.scope, now)
			writeBackupFixture(t, dir, corruptFile, []byte(`{"schema_version":1,"tables":{}}`))

			restarted := NewScheduler(ctx, database, dir, options, nil)
			restarted.now = func() time.Time { return now.Add(time.Second) }
			status := restarted.Status()
			if status.LastStatus == "ok" || status.NextBackupAt == nil || !status.NextBackupAt.Equal(restarted.now()) {
				t.Fatalf("corrupt %s file was treated as a recent successful backup: %+v", corruptSeries, status)
			}
			if corruptSeries == routineSeries && status.LastBackupAt != nil {
				t.Fatalf("corrupt SQLite backup timestamp was credited: %v", status.LastBackupAt)
			}

			restarted.check(ctx)
			status = restarted.Status()
			if status.LastStatus != "ok" || status.LastBackupAt == nil {
				t.Fatalf("startup catch-up did not succeed: %+v", status)
			}
			files, err := restarted.List()
			if err != nil || len(files) != 2 || files[0].Filename != corruptSeries.filename(restarted.scope, restarted.now()) ||
				!validBackup(ctx, dir, files[0]) {
				t.Fatalf("startup did not replace the corrupt %s backup: %v, %v", corruptSeries, files, err)
			}
		})
	}
}

func TestSchedulerRunCancelsAndDrains(t *testing.T) {
	database := backupTestDB(t)
	s := NewScheduler(t.Context(), database, t.TempDir(), ScheduleOptions{Enabled: true}, nil)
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
