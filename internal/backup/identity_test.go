package backup

import (
	"sync"
	"testing"

	"github.com/henrysha/personal-media-hub/internal/db"
)

func TestConcurrentBackupIdentityInitialization(t *testing.T) {
	ctx := t.Context()
	first := backupTestDB(t)
	second, err := db.Open(ctx, db.Options{DatabasePath: first.Path()})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	pools := []*db.DB{first, second}
	var ids [2]string
	start := make(chan struct{})
	var calls sync.WaitGroup
	for i, pool := range pools {
		calls.Go(func() {
			<-start
			id, err := instanceID(ctx, pool)
			if err != nil {
				t.Errorf("initialize backup identity: %v", err)
			}
			ids[i] = id
		})
	}
	close(start)
	calls.Wait()
	persisted, err := readInstanceID(ctx, first.ReadQueries())
	if err != nil || persisted != ids[0] || persisted != ids[1] || !validInstanceID(persisted) {
		t.Fatalf("initializers did not agree on the persisted backup identity: %v", err)
	}
}
