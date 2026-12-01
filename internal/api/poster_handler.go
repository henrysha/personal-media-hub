package api

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

func (s *Server) registerPosterRoutes() {
	s.router.Get("/api/posters/{file}", s.handleGetPoster)
	// Explicitly reject multi-segment or traversal paths under /api/posters/*
	// with 400 Bad Request rather than falling through to 404.
	s.router.Get("/api/posters/*", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusBadRequest, "invalid poster filename")
	})
}

func (s *Server) handleGetPoster(w http.ResponseWriter, r *http.Request) {
	if s.posterCache == nil {
		writeJSONError(w, http.StatusNotFound, "poster cache is not configured")
		return
	}

	// Defense-in-depth: reject raw encoded path separators or traversal sequences
	// before consulting chi's decoded URL parameter.
	rawPath := r.URL.EscapedPath()
	lowerRaw := strings.ToLower(rawPath)
	if strings.Contains(lowerRaw, "..") || strings.Contains(lowerRaw, "%2f") || strings.Contains(lowerRaw, "%5c") || strings.Contains(lowerRaw, "%00") {
		writeJSONError(w, http.StatusBadRequest, "invalid poster filename")
		return
	}

	file := chi.URLParam(r, "file")
	fullPath, contentType, err := s.posterCache.ResolveFile(file)
	if err != nil {
		switch {
		case errors.Is(err, tmdb.ErrInvalidPosterFile):
			writeJSONError(w, http.StatusBadRequest, "invalid poster filename")
		case errors.Is(err, tmdb.ErrPosterNotFound), errors.Is(err, tmdb.ErrPosterCacheDisabled):
			writeJSONError(w, http.StatusNotFound, "poster not found")
		default:
			writeJSONError(w, http.StatusInternalServerError, "failed to load poster")
		}
		return
	}

	f, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSONError(w, http.StatusNotFound, "poster not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "failed to open poster")
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeJSONError(w, http.StatusNotFound, "poster not found")
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	http.ServeContent(w, r, file, info.ModTime(), f)
}
