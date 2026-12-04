package auth

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ContentSecurityPolicy is the strict CSP header per Design Doc Section 12.3.
const ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// SecurityConfig configures the HTTP security middleware chain.
type SecurityConfig struct {
	AppHost         string
	AppPort         int
	AppOrigin       string
	ExtraDevOrigins []string
	SessionManager  *SessionManager
}

type problemResponse struct {
	Status int    `json:"status"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

func writeProblem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problemResponse{
		Status: status,
		Title:  http.StatusText(status),
		Detail: detail,
	})
}

func isAPIPath(urlPath string) bool {
	return urlPath == "/api" || strings.HasPrefix(urlPath, "/api/")
}

func isStateChangingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// SecurityHeadersMiddleware attaches CSP, Referrer-Policy, X-Content-Type-Options,
// and X-Frame-Options headers to every response.
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// HostAllowlistMiddleware prevents DNS-rebinding attacks by rejecting requests
// whose Host header does not match the configured bind host or APP_ORIGIN.
func HostAllowlistMiddleware(cfg SecurityConfig) func(http.Handler) http.Handler {
	allowedHosts := buildAllowedHosts(cfg)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := strings.ToLower(strings.TrimSpace(r.Host))
			if host == "" || !allowedHosts[host] {
				if isAPIPath(r.URL.Path) {
					writeProblem(w, http.StatusForbidden, "request Host header is not allowed")
					return
				}
				http.Error(w, "Forbidden: invalid Host header", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// APIAuthAndCSRFMiddleware enforces:
//   - Only GET/HEAD /api/health and POST /api/auth/login are accessible without a session.
//   - Every other /api/* request (including OpenAPI docs/schema routes) requires a valid
//     HttpOnly session cookie (401 Unauthorized otherwise).
//   - All state-changing /api/* mutations (POST/PUT/PATCH/DELETE) verify Sec-Fetch-Site
//     and Origin against the allowed origin(s); authenticated mutations also require a
//     valid session-bound X-CSRF-Token header (403 Forbidden otherwise).
func APIAuthAndCSRFMiddleware(cfg SecurityConfig) func(http.Handler) http.Handler {
	allowedOrigins := buildAllowedOrigins(cfg)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isAPIPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}

			// Public liveness probe.
			if r.URL.Path == "/api/health" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				next.ServeHTTP(w, r)
				return
			}

			// Public login endpoint: still enforces Origin & Sec-Fetch-Site checks.
			if r.URL.Path == "/api/auth/login" && r.Method == http.MethodPost {
				if errMsg := checkOriginAndFetchSite(r, allowedOrigins); errMsg != "" {
					writeProblem(w, http.StatusForbidden, errMsg)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			// Split-host sync ingest and local sync-trigger endpoints: exempt from browser session cookie and CSRF
			// ONLY because it is strictly authenticated by HMAC-SHA256 SYNC_INGEST_TOKEN
			// in its dedicated handler (while still guarded by HostAllowlistMiddleware).
			if (r.URL.Path == "/api/internal/sync-results" || r.URL.Path == "/api/internal/sync-trigger") && r.Method == http.MethodPost {
				next.ServeHTTP(w, r)
				return
			}

			// Every other /api/* request requires a valid session cookie.
			if cfg.SessionManager == nil {
				writeProblem(w, http.StatusUnauthorized, "authentication required")
				return
			}

			cookie, err := r.Cookie(cfg.SessionManager.CookieName())
			if err != nil || cookie.Value == "" {
				writeProblem(w, http.StatusUnauthorized, "authentication required")
				return
			}

			sess, err := cfg.SessionManager.GetSession(r.Context(), cookie.Value)
			if err != nil {
				writeProblem(w, http.StatusInternalServerError, "failed to verify session")
				return
			}
			if sess == nil {
				writeProblem(w, http.StatusUnauthorized, "invalid or expired session")
				return
			}

			// Enforce Origin, Sec-Fetch-Site, and X-CSRF-Token on all mutations.
			if isStateChangingMethod(r.Method) {
				if errMsg := checkOriginAndFetchSite(r, allowedOrigins); errMsg != "" {
					writeProblem(w, http.StatusForbidden, errMsg)
					return
				}
				csrfHeader := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
				if !cfg.SessionManager.VerifyCSRFToken(sess.ID, csrfHeader) {
					writeProblem(w, http.StatusForbidden, "missing or invalid X-CSRF-Token header")
					return
				}
			}

			next.ServeHTTP(w, r.WithContext(WithSession(r.Context(), sess)))
		})
	}
}

func checkOriginAndFetchSite(r *http.Request, allowedOrigins map[string]bool) string {
	fetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if fetchSite == "cross-site" {
		return "cross-site request blocked"
	}

	origin := normalizeOrigin(r.Header.Get("Origin"))
	if origin == "" {
		return "missing Origin header on state-changing request"
	}
	if !allowedOrigins[origin] {
		return "request Origin header is not allowed"
	}
	return ""
}

func buildAllowedHosts(cfg SecurityConfig) map[string]bool {
	hosts := make(map[string]bool)
	port := strconv.Itoa(cfg.AppPort)
	appHost := strings.TrimSpace(cfg.AppHost)

	if appHost != "" && cfg.AppPort > 0 {
		hosts[strings.ToLower(net.JoinHostPort(appHost, port))] = true
		if cfg.AppPort == 80 || cfg.AppPort == 443 {
			hosts[strings.ToLower(appHost)] = true
		}
	}

	if ip := net.ParseIP(appHost); ip != nil && ip.IsLoopback() && cfg.AppPort > 0 {
		for _, loopbackHost := range []string{"127.0.0.1", "localhost", "::1"} {
			hosts[strings.ToLower(net.JoinHostPort(loopbackHost, port))] = true
			if cfg.AppPort == 80 || cfg.AppPort == 443 {
				hosts[loopbackHost] = true
			}
		}
	}

	if cfg.AppOrigin != "" {
		if u, err := url.Parse(cfg.AppOrigin); err == nil && u.Host != "" {
			hosts[strings.ToLower(u.Host)] = true
			if u.Port() == "" {
				if u.Scheme == "https" {
					hosts[strings.ToLower(net.JoinHostPort(u.Hostname(), "443"))] = true
				} else if u.Scheme == "http" {
					hosts[strings.ToLower(net.JoinHostPort(u.Hostname(), "80"))] = true
				}
			}
		}
	}

	return hosts
}

func buildAllowedOrigins(cfg SecurityConfig) map[string]bool {
	origins := make(map[string]bool)
	port := strconv.Itoa(cfg.AppPort)
	appHost := strings.TrimSpace(cfg.AppHost)

	if cfg.AppOrigin != "" {
		if norm := normalizeOrigin(cfg.AppOrigin); norm != "" {
			origins[norm] = true
		}
	}

	if ip := net.ParseIP(appHost); ip != nil && ip.IsLoopback() && cfg.AppPort > 0 {
		for _, loopbackHost := range []string{"127.0.0.1", "localhost", "::1"} {
			hostPort := net.JoinHostPort(loopbackHost, port)
			origins["http://"+strings.ToLower(hostPort)] = true
			if cfg.AppPort == 80 {
				origins["http://"+loopbackHost] = true
			}
		}
		for _, devOrigin := range cfg.ExtraDevOrigins {
			if isLoopbackHTTPOrigin(devOrigin) {
				if norm := normalizeOrigin(devOrigin); norm != "" {
					origins[norm] = true
				}
			}
		}
	}

	return origins
}

func isLoopbackHTTPOrigin(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normalizeOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if u.Path != "" && u.Path != "/" {
		return ""
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}
