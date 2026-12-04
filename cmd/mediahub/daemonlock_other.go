//go:build !unix

package main

import "errors"

var errDaemonLockHeld = errors.New("another mediahub process holds the daemon lock")

func acquireDaemonLock(string) (func(), error) { return func() {}, nil }
