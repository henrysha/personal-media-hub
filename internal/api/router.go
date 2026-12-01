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
)

const (
	APITitle   = "Personal Media Hub API"
	APIVersion = "0.2.0"
)

// Server holds the HTTP router and Huma OpenAPI 3.1 contract instance.
type Server struct {
	router chi.Router
	api    huma.API
}

// HealthOutput is the response envelope for GET /api/health.
// Per Section 11 of the design doc, it exposes zero counts or personal metadata.
type HealthOutput struct {
	Body struct {
		Status string `json:"status" example:"ok" doc:"Service liveness status"`
	}
}

// NewServer builds the chi + Huma v2 HTTP router and mounts the embedded SPA
// fallback handler when spaFS is non-nil. Unknown /api/* routes always return
// a JSON 404 and are never masked by the SPA fallback.
func NewServer(spaFS fs.FS) *Server {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(securityHeadersMiddleware)

	cfg := huma.DefaultConfig(APITitle, APIVersion)
	cfg.OpenAPIPath = "/api/openapi"
	cfg.DocsPath = "/api/docs"
	cfg.SchemasPath = "/api/schemas"
	cfg.CreateHooks = nil
	cfg.Transformers = nil
	cfg.Info.Description = "Private local-first Personal Media Hub REST API (OpenAPI 3.1)."

	humaAPI := humachi.New(r, cfg)
	registerRoutes(humaAPI)

	r.NotFound(newFallbackHandler(spaFS))

	return &Server{
		router: r,
		api:    humaAPI,
	}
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
	return NewServer(nil).OpenAPIJSON()
}

func registerRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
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
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
