package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db"
)

const testAuthSecret = "0123456789abcdef0123456789abcdef"

var testArgon2Params = auth.Argon2Params{
	Memory:      8 * 1024,
	Iterations:  1,
	Parallelism: 1,
	SaltLength:  16,
	KeyLength:   32,
}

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

func newTestServer(t *testing.T, modify func(*ServerOptions)) (*Server, string) {
	t.Helper()

	dataDir := filepath.Join(t.TempDir(), "data")
	database, err := db.Open(context.Background(), db.Options{
		DataDir:      dataDir,
		DatabasePath: filepath.Join(dataDir, "db", "media.sqlite"),
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("db.Open() error: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	password := "household-pass-2026"
	hash, err := auth.HashPasswordWithParams(password, testArgon2Params)
	if err != nil {
		t.Fatalf("HashPasswordWithParams() error: %v", err)
	}

	opts := ServerOptions{
		SPAFS:                 testSPAFS(),
		DB:                    database,
		BackupDir:             filepath.Join(dataDir, "backups"),
		AppHost:               "127.0.0.1",
		AppPort:               8080,
		AuthSecret:            testAuthSecret,
		HouseholdPasswordHash: hash,
		Argon2Params:          &testArgon2Params,
		PosterCacheDir:        filepath.Join(dataDir, "posters"),
	}
	if modify != nil {
		modify(&opts)
	}

	srv := NewServer(opts)
	t.Cleanup(srv.Close)
	return srv, password
}

func newLocalRequest(method, target string, body string) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = "127.0.0.1:50000"
	return req
}

func loginTestSession(t *testing.T, srv *Server, password string) (*http.Cookie, string) {
	t.Helper()
	req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login response did not set session cookie")
	}

	var body SessionResponseBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if body.CSRFToken == "" {
		t.Fatal("login response missing csrf_token")
	}
	return cookies[0], body.CSRFToken
}

func TestHealthEndpoint(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	req := newLocalRequest(http.MethodGet, "/api/health", "")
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

	if got := rec.Header().Get("Content-Security-Policy"); got != auth.ContentSecurityPolicy {
		t.Errorf("Content-Security-Policy = %q, want %q", got, auth.ContentSecurityPolicy)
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
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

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
			req := newLocalRequest(tc.method, tc.path, "")
			req.AddCookie(cookie)
			if tc.method == http.MethodPost {
				req.Header.Set("Origin", "http://127.0.0.1:8080")
				req.Header.Set("X-CSRF-Token", csrf)
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, http.StatusNotFound, rec.Body.String())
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
	srv, _ := newTestServer(t, nil)

	t.Run("root serves index.html", func(t *testing.T) {
		req := newLocalRequest(http.MethodGet, "/", "")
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
		req := newLocalRequest(http.MethodGet, "/library/watch-history", "")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "Personal Media Hub") {
			t.Errorf("expected index.html fallback, got %q", rec.Body.String())
		}
	})

	t.Run("Workbox can precache index.html without a redirect", func(t *testing.T) {
		req := newLocalRequest(http.MethodGet, "/index.html?__WB_REVISION__=test", "")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Personal Media Hub") {
			t.Fatalf("precache response status=%d body=%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("existing static asset is served directly", func(t *testing.T) {
		req := newLocalRequest(http.MethodGet, "/assets/app.js", "")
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
		req := newLocalRequest(http.MethodGet, "/assets/missing.js", "")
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
	for _, wantPath := range []string{
		"/api/health",
		"/api/auth/login",
		"/api/auth/logout",
		"/api/auth/session",
		"/api/profiles",
		"/api/profiles/{id}",
		"/api/profiles/{id}/select",
		"/api/search",
		"/api/posters/status",
		"/api/titles/{id}",
		"/api/titles/tmdb/{mediaType}/{tmdbId}",
	} {
		if _, ok := doc.Paths[wantPath]; !ok {
			t.Errorf("OpenAPI spec missing %s path", wantPath)
		}
	}

	srv, password := newTestServer(t, nil)

	// Unauthenticated /api/openapi.json must return 401.
	unauthReq := newLocalRequest(http.MethodGet, "/api/openapi.json", "")
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/openapi.json status = %d, want 401", unauthRec.Code)
	}

	// Authenticated /api/openapi.json returns 200 with spec.
	cookie, _ := loginTestSession(t, srv, password)
	authReq := newLocalRequest(http.MethodGet, "/api/openapi.json", "")
	authReq.AddCookie(cookie)
	authRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("authenticated GET /api/openapi.json status = %d, want 200", authRec.Code)
	}
	if !strings.Contains(authRec.Body.String(), `"/api/profiles"`) {
		t.Error("/api/openapi.json did not contain /api/profiles")
	}
}
