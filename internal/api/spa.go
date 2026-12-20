package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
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

type spaFile struct {
	data         []byte
	etag         string
	contentType  string
	cacheControl string
}

const (
	cacheNoStore   = "no-cache, no-store, must-revalidate"
	cacheRevalid   = "no-cache"
	cacheImmutable = "public, max-age=31536000, immutable"
	cacheShort     = "public, max-age=3600"
)

func spaCacheControl(name string) string {
	switch {
	case name == "sw.js" || name == "registerSW.js":
		return cacheNoStore
	case name == "manifest.webmanifest" || name == "index.html":
		return cacheRevalid
	case strings.HasPrefix(name, "assets/"):
		return cacheImmutable
	default:
		return cacheShort
	}
}

func spaContentType(name string, data []byte) string {
	switch {
	case name == "manifest.webmanifest":
		return "application/manifest+json; charset=utf-8"
	case name == "index.html":
		return "text/html; charset=utf-8"
	}
	switch path.Ext(name) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		return ct
	}
	return http.DetectContentType(data)
}

func loadSPAFiles(spaFS fs.FS) map[string]*spaFile {
	files := map[string]*spaFile{}
	_ = fs.WalkDir(spaFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(spaFS, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		files[p] = &spaFile{
			data:         data,
			etag:         `"` + hex.EncodeToString(sum[:16]) + `"`,
			contentType:  spaContentType(p, data),
			cacheControl: spaCacheControl(p),
		}
		return nil
	})
	return files
}

// etagMatches implements weak comparison for If-None-Match (RFC 9110 13.1.2).
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || strings.TrimPrefix(part, "W/") == etag {
			return true
		}
	}
	return false
}

func serveSPAFile(w http.ResponseWriter, r *http.Request, f *spaFile) {
	h := w.Header()
	h.Set("Content-Type", f.contentType)
	h.Set("Cache-Control", f.cacheControl)
	h.Set("ETag", f.etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, f.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(f.data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(f.data)
	}
}

func newFallbackHandler(spaFS fs.FS) http.HandlerFunc {
	var files map[string]*spaFile
	if spaFS != nil {
		files = loadSPAFiles(spaFS)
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

		// index.html is served below (never via a redirect) so Workbox can
		// fetch /index.html?__WB_REVISION__=... directly.
		if cleanPath != "" && cleanPath != "index.html" {
			if f, ok := files[cleanPath]; ok {
				serveSPAFile(w, r, f)
				return
			}
			// Never mask missing static bundle chunks with index.html.
			if strings.HasPrefix(cleanPath, "assets/") {
				http.NotFound(w, r)
				return
			}
		}

		index, ok := files["index.html"]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveSPAFile(w, r, index)
	}
}
