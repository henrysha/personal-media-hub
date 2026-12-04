package backup

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRetentionPrunesManagedFilesOnly(t *testing.T) {
	database := backupTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	base := t.TempDir()
	info, err := Snapshot(t.Context(), database.Read(), base, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	sqlite, err := os.ReadFile(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewScheduler(database, base, ScheduleOptions{}, nil)
	if _, err := s.saveExport(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(filepath.Join(base, exportPrefix+now.Format(snapshotLayout)+".json"))
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name   string
		policy Retention
		want   []int
	}{
		{"count", Retention{Count: 2}, []int{1, 4}},
		{"age", Retention{Days: 4}, []int{1, 4}},
		{"both", Retention{Days: 12, Count: 1}, []int{1}},
		{"at least one", Retention{Days: 1}, []int{1}},
		{"disabled limits", Retention{}, []int{1, 4, 10}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, age := range []int{1, 4, 10} {
				stamp := now.AddDate(0, 0, -age).Format(snapshotLayout)
				prefix := manualPrefix
				if age == 4 {
					prefix = preRestorePrefix
				}
				writeBackupFixture(t, dir, prefix+stamp+".sqlite", sqlite)
				writeBackupFixture(t, dir, exportPrefix+stamp+".json", archive)
			}
			for _, name := range []string{"important.sqlite", "snapshot-invalid.sqlite", "export-manual.json", ".mediahub-snapshot-tmp",
				"snapshot-pre-restore-" + now.Format(snapshotLayout) + ".sqlite"} {
				writeBackupFixture(t, dir, name, []byte("unrelated data"))
			}
			link := filepath.Join(dir, manualPrefix+now.AddDate(0, 0, -20).Format(snapshotLayout)+".sqlite")
			if err := os.Symlink(info.Path, link); err != nil {
				t.Fatal(err)
			}
			subdir := filepath.Join(dir, exportPrefix+now.AddDate(0, 0, -20).Format(snapshotLayout)+".json")
			if err := os.Mkdir(subdir, 0o700); err != nil {
				t.Fatal(err)
			}
			// Make the newest file exceed the age limit in the minimum-keep case.
			pruneTime := now
			if test.name == "at least one" {
				pruneTime = now.AddDate(0, 0, 30)
			}
			if err := test.policy.Prune(t.Context(), dir, pruneTime); err != nil {
				t.Fatal(err)
			}
			files, err := List(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []SnapshotKind{KindSQLite, KindJSON} {
				var ages []int
				for _, file := range files {
					if file.Kind == kind {
						ages = append(ages, int(now.Sub(file.CreatedAt).Hours()/24))
						stat, err := os.Stat(filepath.Join(dir, file.Filename))
						if err != nil || stat.Mode().Perm() != 0o600 {
							t.Fatalf("retained backup permissions: %v, %v", stat, err)
						}
					}
				}
				if !slices.Equal(ages, test.want) {
					t.Fatalf("%s retained ages = %v, want %v", kind, ages, test.want)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != len(files)+7 {
				t.Fatalf("unrelated directory entries were touched: %v, %v", entries, err)
			}
			if stat, err := os.Lstat(link); err != nil || stat.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("snapshot symlink changed: %v, %v", stat, err)
			}
		})
	}
}

func TestRetentionPreservesOlderValidBackup(t *testing.T) {
	database := backupTestDB(t)
	dir := t.TempDir()
	now := time.Now().UTC()
	older, err := snapshotAt(t.Context(), database.Read(), dir, "", manualPrefix, nil, now.AddDate(0, 0, -10))
	if err != nil {
		t.Fatal(err)
	}
	corrupt := manualPrefix + now.Format(snapshotLayout) + ".sqlite"
	writeBackupFixture(t, dir, corrupt, []byte("not a database"))
	if err := (Retention{Count: 1}).Prune(t.Context(), dir, now); err != nil {
		t.Fatal(err)
	}
	files, err := List(dir)
	if err != nil || len(files) != 1 || files[0].Filename != older.Filename {
		t.Fatalf("last valid backup was not preserved: %v, %v", files, err)
	}
}

func writeBackupFixture(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
