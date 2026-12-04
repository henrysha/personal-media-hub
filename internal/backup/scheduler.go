package backup

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
)

const (
	backupInterval = 24 * time.Hour
	retryInterval  = time.Hour
	checkInterval  = time.Minute
)

type ScheduleOptions struct {
	Enabled    bool
	JSONExport bool
	Retention  Retention
}

type ScheduleStatus struct {
	Enabled        bool       `json:"enabled"`
	LastBackupAt   *time.Time `json:"last_backup_at,omitempty"`
	LastStatus     string     `json:"last_status,omitempty" enum:"ok,failed"`
	LastError      string     `json:"last_error,omitempty"`
	NextBackupAt   *time.Time `json:"next_backup_at,omitempty"`
	RetentionCount int        `json:"retention_count" minimum:"0"`
	RetentionDays  int        `json:"retention_days" minimum:"0"`
}

// Scheduler serializes scheduled work, Settings backups and pre-restore
// snapshots. Its owner must cancel and join Run before closing the database.
type Scheduler struct {
	database *db.DB
	dir      string
	options  ScheduleOptions
	logger   *slog.Logger
	now      func() time.Time
	gate     chan struct{}

	mu         sync.Mutex
	scope      string
	lastSQLite time.Time
	lastJSON   time.Time
	lastStatus string
	lastError  string
	retryAt    time.Time
}

func NewScheduler(ctx context.Context, database *db.DB, dir string, options ScheduleOptions, logger *slog.Logger) *Scheduler {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Scheduler{
		database: database, dir: dir,
		options: options, logger: logger, now: time.Now, gate: make(chan struct{}, 1),
	}
	_ = s.initialize(ctx)
	return s
}

// initialize runs before publication or while holding the operation gate.
func (s *Scheduler) initialize(ctx context.Context) error {
	if s.scope != "" {
		return nil
	}
	scope, err := instanceID(ctx, s.database)
	if err != nil {
		s.failIfActive(ctx, "Could not initialize the backup instance ID.")
		return err
	}
	snapshots, err := List(s.dir)
	if err != nil {
		s.fail("Could not inspect the backup directory.")
	}
	var lastSQLite, lastJSON time.Time
	for _, snapshot := range snapshots {
		if ctx.Err() != nil || (!lastSQLite.IsZero() && (!s.options.JSONExport || !lastJSON.IsZero())) {
			break
		}
		if snapshot.scope != scope {
			continue
		}
		switch {
		case snapshot.series == routineSeries && lastSQLite.IsZero():
			if validBackup(ctx, s.dir, snapshot) {
				lastSQLite = snapshot.CreatedAt
			}
		case s.options.JSONExport && snapshot.series == exportSeries && lastJSON.IsZero():
			if validBackup(ctx, s.dir, snapshot) {
				lastJSON = snapshot.CreatedAt
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scope, s.lastSQLite, s.lastJSON = scope, lastSQLite, lastJSON
	if !lastSQLite.IsZero() && (!s.options.JSONExport || !lastJSON.IsZero()) {
		s.lastStatus = "ok"
	}
	return nil
}

func (s *Scheduler) List() ([]SnapshotInfo, error) {
	s.mu.Lock()
	scope := s.scope
	s.mu.Unlock()
	snapshots, err := List(s.dir)
	return slices.DeleteFunc(snapshots, func(info SnapshotInfo) bool {
		return info.scope != "" && info.scope != scope
	}), err
}

func (s *Scheduler) Status() ScheduleStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := ScheduleStatus{
		Enabled: s.options.Enabled, LastStatus: s.lastStatus, LastError: s.lastError,
		RetentionDays: s.options.Retention.Days, RetentionCount: s.options.Retention.Count,
	}
	if !s.lastSQLite.IsZero() {
		at := s.lastSQLite
		status.LastBackupAt = &at
	}
	if s.options.Enabled {
		next := s.lastSQLite.Add(backupInterval)
		if jsonNext := s.lastJSON.Add(backupInterval); s.options.JSONExport && jsonNext.Before(next) {
			next = jsonNext
		}
		if !s.retryAt.IsZero() {
			next = s.retryAt
		}
		if now := s.now().UTC(); next.Before(now) {
			next = now
		}
		status.NextBackupAt = &next
	}
	return status
}

// Run checks at startup and then regularly against wall time. The bounded
// poll interval also catches up after sleep on clocks whose monotonic time
// paused. Each check recomputes what is due inside the same serialization gate.
func (s *Scheduler) Run(ctx context.Context) {
	if !s.options.Enabled {
		return
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	for {
		s.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) check(ctx context.Context) {
	if !s.lock(ctx) {
		return
	}
	defer s.unlock()
	s.mu.Lock()
	throttled := s.now().UTC().Before(s.retryAt)
	s.mu.Unlock()
	if throttled || s.initialize(ctx) != nil {
		return
	}
	s.mu.Lock()
	now := s.now().UTC()
	sqliteDue := !now.Before(s.lastSQLite.Add(backupInterval))
	jsonDue := s.options.JSONExport && !now.Before(s.lastJSON.Add(backupInterval))
	retry := !s.retryAt.IsZero()
	throttled = now.Before(s.retryAt)
	s.mu.Unlock()
	if throttled || (!sqliteDue && !jsonDue && !retry) {
		return
	}

	if sqliteDue {
		info, err := snapshotAt(ctx, s.database.Read(), s.dir, "", s.scope, routineSeries, nil, now)
		if err != nil {
			s.failIfActive(ctx, "Could not create the SQLite snapshot.")
			return
		}
		s.recordSQLite(info)
	}
	if jsonDue {
		archive, err := s.saveExport(ctx, s.now().UTC())
		if err != nil {
			s.failIfActive(ctx, "Could not create the JSON export.")
			return
		}
		s.mu.Lock()
		s.lastJSON = archive.ExportedAt
		s.mu.Unlock()
	}
	s.prune(ctx)
}

func (s *Scheduler) Create(ctx context.Context, authorize Authorize) (SnapshotInfo, error) {
	if !s.lock(ctx) {
		return SnapshotInfo{}, ctx.Err()
	}
	defer s.unlock()
	if err := s.initialize(ctx); err != nil {
		return SnapshotInfo{}, err
	}
	info, err := snapshotAt(ctx, s.database.Read(), s.dir, "", s.scope, routineSeries, authorize, s.now().UTC())
	if err != nil {
		return SnapshotInfo{}, err
	}
	s.recordSQLite(info)
	s.prune(ctx)
	return info, nil
}

func (s *Scheduler) Restore(ctx context.Context, prepared *PreparedRestore, authorize Authorize) (SnapshotInfo, error) {
	if !s.lock(ctx) {
		return SnapshotInfo{}, ctx.Err()
	}
	defer s.unlock()
	if err := s.initialize(ctx); err != nil {
		return SnapshotInfo{}, err
	}
	return prepared.Apply(ctx, s.database, s.dir, authorize)
}

func (s *Scheduler) lock(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case s.gate <- struct{}{}:
		if ctx.Err() != nil {
			s.unlock()
			return false
		}
		return true
	}
}

func (s *Scheduler) unlock() { <-s.gate }

func (s *Scheduler) recordSQLite(info SnapshotInfo) {
	s.mu.Lock()
	s.lastSQLite = info.CreatedAt
	s.mu.Unlock()
}

func (s *Scheduler) prune(ctx context.Context) {
	if err := s.options.Retention.prune(ctx, s.dir, s.scope, s.now().UTC()); err != nil {
		s.failIfActive(ctx, "Could not prune old backups.")
		return
	}
	s.mu.Lock()
	s.lastStatus, s.lastError, s.retryAt = "ok", "", time.Time{}
	s.mu.Unlock()
}

func (s *Scheduler) failIfActive(ctx context.Context, message string) {
	if ctx.Err() == nil {
		s.fail(message)
	}
}

// Only operation-level messages are exposed or logged. SQLite and filesystem
// errors can include private absolute paths or household data.
func (s *Scheduler) fail(message string) {
	s.mu.Lock()
	s.lastStatus, s.lastError = "failed", message
	s.retryAt = s.now().UTC().Add(retryInterval)
	s.mu.Unlock()
	s.logger.Warn(message)
}

func (s *Scheduler) saveExport(ctx context.Context, now time.Time) (Archive, error) {
	archive, err := Export(ctx, s.database.Read(), nil)
	if err != nil {
		return Archive{}, err
	}
	archive.ExportedAt = now
	payload, err := json.Marshal(archive)
	if err != nil {
		return Archive{}, err
	}
	if _, err := PrepareRestore(ctx, payload); err != nil {
		return Archive{}, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return Archive{}, err
	}
	file, err := os.CreateTemp(s.dir, ".mediahub-export-*")
	if err != nil {
		return Archive{}, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(payload)
	if err := errors.Join(writeErr, file.Sync(), file.Close(), ctx.Err()); err != nil {
		return Archive{}, err
	}
	out := filepath.Join(s.dir, exportSeries.filename(s.scope, archive.ExportedAt))
	if err := publish(file.Name(), out); err != nil {
		return Archive{}, err
	}
	return archive, nil
}
