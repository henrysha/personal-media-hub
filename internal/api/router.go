package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db"
)

const (
	APITitle   = "Personal Media Hub API"
	APIVersion = "0.2.0"
)

// ServerOptions configures the HTTP server, security middleware, and handlers.
type ServerOptions struct {
	SPAFS                 fs.FS
	DB                    *db.DB
	AppHost               string
	AppPort               int
	AppOrigin             string
	ExtraDevOrigins       []string
	TrustedProxies        []string
	AuthSecret            string
	HouseholdPasswordHash string
	SecureCookie          bool
	LoginRateLimiter      *auth.LoginRateLimiter
	PINRateLimiter        *auth.PINRateLimiter
	Argon2Params          *auth.Argon2Params
}

// Server holds the HTTP router, Huma OpenAPI 3.1 contract, and auth services.
type Server struct {
	router                chi.Router
	api                   huma.API
	db                    *db.DB
	sessions              *auth.SessionManager
	trustedProxies        *auth.TrustedProxyList
	loginLimiter          *auth.LoginRateLimiter
	pinLimiter            *auth.PINRateLimiter
	householdPasswordHash string
	argon2Params          auth.Argon2Params
}

// HealthOutput is the response envelope for GET /api/health.
// Per Section 11 of the design doc, it exposes zero counts or personal metadata.
type HealthOutput struct {
	Body struct {
		Status string `json:"status" example:"ok" doc:"Service liveness status"`
	}
}

// NewServer builds the chi + Huma v2 HTTP router with Host, Auth/Session,
// Origin/CSRF, and CSP/security-header middleware, and mounts the embedded SPA
// fallback handler when opts.SPAFS is non-nil. Unknown /api/* routes always
// return a JSON error and are never masked by the SPA fallback.
func NewServer(opts ServerOptions) *Server {
	appHost := opts.AppHost
	if appHost == "" {
		appHost = config.DefaultAppHost
	}
	appPort := opts.AppPort
	if appPort == 0 {
		appPort = config.DefaultAppPort
	}

	trustedProxies, err := auth.ParseTrustedProxies(opts.TrustedProxies)
	if err != nil {
		trustedProxies = &auth.TrustedProxyList{}
	}

	loginLimiter := opts.LoginRateLimiter
	if loginLimiter == nil {
		loginLimiter = auth.NewLoginRateLimiter(0, 0, 0)
	}

	pinLimiter := opts.PINRateLimiter
	if pinLimiter == nil {
		pinLimiter = auth.NewPINRateLimiter(0, 0, 0)
	}

	argonParams := auth.DefaultArgon2Params()
	if opts.Argon2Params != nil {
		argonParams = *opts.Argon2Params
	}

	var sessions *auth.SessionManager
	if opts.DB != nil && opts.AuthSecret != "" {
		sessions = auth.NewSessionManager(opts.DB, opts.AuthSecret, opts.SecureCookie)
	}

	srv := &Server{
		db:                    opts.DB,
		sessions:              sessions,
		trustedProxies:        trustedProxies,
		loginLimiter:          loginLimiter,
		pinLimiter:            pinLimiter,
		householdPasswordHash: opts.HouseholdPasswordHash,
		argon2Params:          argonParams,
	}

	devOrigins := opts.ExtraDevOrigins
	if len(devOrigins) == 0 {
		devOrigins = defaultDevOrigins()
	}

	secCfg := auth.SecurityConfig{
		AppHost:         appHost,
		AppPort:         appPort,
		AppOrigin:       opts.AppOrigin,
		ExtraDevOrigins: devOrigins,
		SessionManager:  sessions,
	}

	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(attachRequestContextMiddleware)
	r.Use(auth.SecurityHeadersMiddleware)
	r.Use(auth.HostAllowlistMiddleware(secCfg))
	r.Use(auth.APIAuthAndCSRFMiddleware(secCfg))

	cfg := huma.DefaultConfig(APITitle, APIVersion)
	cfg.OpenAPIPath = "/api/openapi"
	cfg.DocsPath = "/api/docs"
	cfg.SchemasPath = "/api/schemas"
	cfg.CreateHooks = nil
	cfg.Transformers = nil
	cfg.Info.Description = "Private local-first Personal Media Hub REST API (OpenAPI 3.1)."

	humaAPI := humachi.New(r, cfg)
	srv.router = r
	srv.api = humaAPI
	srv.registerRoutes()

	r.NotFound(newFallbackHandler(opts.SPAFS))

	return srv
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.router
}

// OpenAPIJSON marshals the Huma OpenAPI 3.1 specification as indented JSON.
func (s *Server) OpenAPIJSON() ([]byte, error) {
	return json.MarshalIndent(s.api.OpenAPI(), "", "  ")
}

// OpenAPISpec returns the OpenAPI 3.1 JSON specification without needing a live listener.
func OpenAPISpec() ([]byte, error) {
	return NewServer(ServerOptions{}).OpenAPIJSON()
}

func (s *Server) registerRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "get-health",
		Method:      http.MethodGet,
		Path:        "/api/health",
		Summary:     "Health check",
		Description: "Unauthenticated liveness probe returning minimal status with zero personal metadata.",
		Tags:        []string{"System"},
	}, func(_ context.Context, _ *struct{}) (*HealthOutput, error) {
		resp := &HealthOutput{}
		resp.Body.Status = "ok"
		return resp, nil
	})

	s.registerAuthRoutes()
	s.registerProfileRoutes()
}
