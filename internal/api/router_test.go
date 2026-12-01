package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func testSPAFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html": {
			Data: []byte("<!doctype html><html><body><div id=\"root\">Personal Media Hub</div></body></html>"),
		},
		"assets/app.js": {
			Data: []byte("console.log('mediahub');"),
		},
		"manifest.webmanifest": {
			Data: []byte(`{"name":"Personal Media Hub"}`),
		},
	}
}

func TestHealthEndpoint(t *testing.T) {
	srv := NewServer(testSPAFS())

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/health status = %d, want %d", rec.Code, http.StatusOK)
	}

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode /api/health JSON: %v", err)
	}
	if len(body) != 1 || body["status"] != "ok" {
		t.Errorf("GET /api/health body = %v, want exact {\"status\":\"ok\"}", body)
	}

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
}

func TestAPINotFoundNeverMaskedBySPA(t *testing.T) {
	srv := NewServer(testSPAFS())

	paths := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api"},
		{http.MethodGet, "/api?foo=bar"},
		{http.MethodGet, "/api/"},
		{http.MethodGet, "/api/?foo=bar"},
		{http.MethodGet, "/api/does-not-exist"},
		{http.MethodPost, "/api/does-not-exist"},
		{http.MethodGet, "/api/v1/unknown/nested"},
	}

	for _, tc := range paths {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
			}
			ct := rec.Header().Get("Content-Type")
			if !strings.Contains(ct, "json") {
				t.Errorf("Content-Type = %q, want JSON error response", ct)
			}
			if strings.Contains(rec.Body.String(), "<html") {
				t.Errorf("response body leaked SPA HTML: %s", rec.Body.String())
			}
		})
	}
}

func TestSPAStaticAssetsAndFallback(t *testing.T) {
	srv := NewServer(testSPAFS())

	t.Run("root serves index.html", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "Personal Media Hub") {
			t.Errorf("expected index.html content, got %q", rec.Body.String())
		}
	})

	t.Run("client-side route falls back to index.html", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/library/watch-history", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "Personal Media Hub") {
			t.Errorf("expected index.html fallback, got %q", rec.Body.String())
		}
	})

	t.Run("existing static asset is served directly", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "console.log('mediahub')") {
			t.Errorf("unexpected asset content: %q", rec.Body.String())
		}
	})

	t.Run("missing static asset chunk returns 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})
}

func TestOpenAPI31SpecEmission(t *testing.T) {
	specBytes, err := OpenAPISpec()
	if err != nil {
		t.Fatalf("OpenAPISpec() error: %v", err)
	}

	var doc struct {
		OpenAPI string         `json:"openapi"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(specBytes, &doc); err != nil {
		t.Fatalf("failed to parse OpenAPI spec: %v", err)
	}

	if !strings.HasPrefix(doc.OpenAPI, "3.1.") {
		t.Errorf("openapi version = %q, want 3.1.x", doc.OpenAPI)
	}
	if _, ok := doc.Paths["/api/health"]; !ok {
		t.Errorf("OpenAPI spec missing /api/health path; paths = %v", doc.Paths)
	}

	// Also verify HTTP endpoint /api/openapi.json serves the spec.
	srv := NewServer(testSPAFS())
	req := httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/openapi.json status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"/api/health"`) {
		t.Error("/api/openapi.json did not contain /api/health")
	}
}
