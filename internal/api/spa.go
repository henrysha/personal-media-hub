package api

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

type apiErrorResponse struct {
	Status int    `json:"status"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

func isAPIPath(urlPath string) bool {
	return urlPath == "/api" || strings.HasPrefix(urlPath, "/api/")
}

func writeJSONError(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(apiErrorResponse{
		Status: status,
		Title:  http.StatusText(status),
		Detail: detail,
	})
}

func writeAPINotFound(w http.ResponseWriter) {
	writeJSONError(w, http.StatusNotFound, "API endpoint not found")
}

func newFallbackHandler(spaFS fs.FS) http.HandlerFunc {
	var fileServer http.Handler
	if spaFS != nil {
		fileServer = http.FileServerFS(spaFS)
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if isAPIPath(r.URL.Path) {
			writeAPINotFound(w)
			return
		}

		if spaFS == nil {
			http.NotFound(w, r)
			return
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")

		// Serve index.html below so Workbox can fetch it without the file
		// server's implicit redirect to the root directory.
		if cleanPath != "" && cleanPath != "index.html" {
			if info, err := fs.Stat(spaFS, cleanPath); err == nil && !info.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
			// Never mask missing static bundle chunks with index.html.
			if strings.HasPrefix(cleanPath, "assets/") {
				http.NotFound(w, r)
				return
			}
		}

		// SPA fallback: serve index.html for client-side routes.
		indexBytes, err := fs.ReadFile(spaFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(indexBytes)
		}
	}
}
