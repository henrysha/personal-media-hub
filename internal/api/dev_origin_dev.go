//go:build dev

package api

// defaultDevOrigins returns explicit loopback-only Vite dev server origins
// when running with `-tags dev` (e.g. `make go-dev` + `make web-dev`).
// Production builds (!dev) return nil to keep strict Host/Origin enforcement.
func defaultDevOrigins() []string {
	return []string{
		"http://127.0.0.1:5173",
		"http://localhost:5173",
		"http://[::1]:5173",
	}
}
