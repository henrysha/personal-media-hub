package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func spaHeaderFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><div id=\"root\"></div>")},
		"sw.js":                {Data: []byte("self.skipWaiting")},
		"registerSW.js":        {Data: []byte("register()")},
		"manifest.webmanifest": {Data: []byte(`{"name":"x"}`)},
		"assets/app-abc123.js": {Data: []byte("console.log(1)")},
		"icons/pwa-192.png":    {Data: []byte("png")},
	}
}

func spaDo(h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSPAHeadersAndConditionalRequests(t *testing.T) {
	h := newFallbackHandler(spaHeaderFS())
	const html = "text/html; charset=utf-8"
	const noStore = "no-cache, no-store, must-revalidate"
	cases := []struct {
		path, cc, ct string
	}{
		{"/", "no-cache", html},
		{"/index.html", "no-cache", html},
		{"/index.html?__WB_REVISION__=test", "no-cache", html},
		{"/library", "no-cache", html},
		{"/sw.js", noStore, "text/javascript; charset=utf-8"},
		{"/registerSW.js", noStore, "text/javascript; charset=utf-8"},
		{"/manifest.webmanifest", "no-cache", "application/manifest+json; charset=utf-8"},
		{"/assets/app-abc123.js", "public, max-age=31536000, immutable", "text/javascript; charset=utf-8"},
		{"/icons/pwa-192.png", "public, max-age=3600", "image/png"},
	}
	for _, c := range cases {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+" "+c.path, func(t *testing.T) {
				rec := spaDo(h, method, c.path, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d", rec.Code)
				}
				if got := rec.Header().Get("Cache-Control"); got != c.cc {
					t.Errorf("Cache-Control = %q, want %q", got, c.cc)
				}
				if got := rec.Header().Get("Content-Type"); got != c.ct {
					t.Errorf("Content-Type = %q, want %q", got, c.ct)
				}
				etag := rec.Header().Get("ETag")
				if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
					t.Fatalf("ETag = %q, want strong quoted tag", etag)
				}
				if method == http.MethodHead && rec.Body.Len() != 0 {
					t.Errorf("HEAD body = %q, want empty", rec.Body.String())
				}
				if method == http.MethodGet && rec.Body.Len() == 0 {
					t.Error("GET body empty")
				}

				matches := []string{etag, "W/" + etag, `"nope", ` + etag, "*"}
				for _, inm := range matches {
					nm := spaDo(h, method, c.path, map[string]string{"If-None-Match": inm})
					if nm.Code != http.StatusNotModified {
						t.Errorf("If-None-Match %q: status = %d, want 304", inm, nm.Code)
					}
					if nm.Body.Len() != 0 {
						t.Errorf("304 body = %q, want empty", nm.Body.String())
					}
					if nm.Header().Get("ETag") != etag || nm.Header().Get("Cache-Control") != c.cc {
						t.Errorf("304 headers missing ETag/Cache-Control: %v", nm.Header())
					}
				}
				miss := spaDo(h, method, c.path, map[string]string{"If-None-Match": `"mismatch"`})
				if miss.Code != http.StatusOK {
					t.Errorf("mismatch status = %d, want 200", miss.Code)
				}
			})
		}
	}
}

func TestSPAETagChangesWithContent(t *testing.T) {
	a := spaDo(newFallbackHandler(fstest.MapFS{"index.html": {Data: []byte("a")}}), http.MethodGet, "/", nil)
	b := spaDo(newFallbackHandler(fstest.MapFS{"index.html": {Data: []byte("b")}}), http.MethodGet, "/", nil)
	if a.Header().Get("ETag") == b.Header().Get("ETag") {
		t.Fatal("ETag must differ for different content")
	}
}
