//go:build !dev

package api

// defaultDevOrigins returns nil in production builds so only the configured
// bind origin and explicit APP_ORIGIN are permitted.
func defaultDevOrigins() []string {
	return nil
}
