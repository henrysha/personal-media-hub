//go:build dev

package web

import "io/fs"

// DistFS returns nil in dev builds (-tags dev) so the Go API server can start
// cleanly from a fresh checkout alongside the Vite dev server without requiring
// web/dist to be prebuilt.
func DistFS() (fs.FS, error) {
	return nil, nil
}
