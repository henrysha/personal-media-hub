package sync

import (
	"context"
	"sync"
)

type browserProfileGate struct {
	token chan struct{}
	users int
}

var browserProfiles = struct {
	sync.Mutex
	gates map[string]*browserProfileGate
}{gates: make(map[string]*browserProfileGate)}

// Keep the gate across the complete run, including lease cleanup, so a queued
// collection cannot change the browser's selected provider profile mid-run.
func acquireBrowserProfile(ctx context.Context, key string) (func(), error) {
	browserProfiles.Lock()
	gate := browserProfiles.gates[key]
	if gate == nil {
		gate = &browserProfileGate{token: make(chan struct{}, 1)}
		browserProfiles.gates[key] = gate
	}
	gate.users++
	browserProfiles.Unlock()

	done := func() {
		browserProfiles.Lock()
		defer browserProfiles.Unlock()
		gate.users--
		if gate.users == 0 {
			delete(browserProfiles.gates, key)
		}
	}
	select {
	case gate.token <- struct{}{}:
		return func() {
			<-gate.token
			done()
		}, nil
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
}
