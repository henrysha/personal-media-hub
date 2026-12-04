//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

const daemonLockName = "mediahub.serve.lock"

var errDaemonLockHeld = errors.New("another mediahub process holds the daemon lock")

// daemonLockPath lives beside the SQLite database (<DataDir>/db/ by default).
func daemonLockPath(databasePath string) string {
	return filepath.Join(filepath.Dir(databasePath), daemonLockName)
}

// acquireDaemonLock takes an exclusive non-blocking flock. `mediahub serve` holds it
// for its entire lifetime; `mediahub sync --once` holds it during a direct run so the
// two can never run collectors at the same time. The kernel drops it if the holder dies.
func acquireDaemonLock(databasePath string) (release func(), err error) {
	path := daemonLockPath(databasePath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w (%s)", errDaemonLockHeld, path)
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
