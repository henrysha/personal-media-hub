package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
)

// handleInternalSyncTrigger lets `mediahub sync --once` hand a one-shot run to the
// live daemon so it shares the daemon's browser-profile single-flight gate and
// writer pool. It is exempt from session cookies only because every request must
// carry a valid HMAC-SHA256 signature derived from SYNC_INGEST_TOKEN.
func (s *Server) handleInternalSyncTrigger(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.syncIngestToken) == "" {
		writeSyncProblem(w, http.StatusUnauthorized, "sync ingest authentication is not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeSyncProblem(w, http.StatusRequestEntityTooLarge, "request body exceeds 64 KiB limit")
			return
		}
		writeSyncProblem(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	if err := syncpkg.VerifySyncRequest(s.syncIngestToken, now, syncpkg.DefaultHMACReplayWindow,
		r.Header.Get(syncpkg.HeaderSyncTimestamp), r.Header.Get(syncpkg.HeaderSyncSignature),
		r.Method, r.URL.Path, rawBody); err != nil {
		writeSyncProblem(w, http.StatusUnauthorized, "missing or invalid sync ingest HMAC signature")
		return
	}

	var req syncpkg.OnceRequest
	if len(bytes.TrimSpace(rawBody)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(rawBody))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeSyncProblem(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			writeSyncProblem(w, http.StatusBadRequest, "request body must contain a single JSON object")
			return
		}
	}
	if err := req.Validate(); err != nil {
		writeSyncProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.syncTrigger == nil {
		writeSyncProblem(w, http.StatusServiceUnavailable, "sync scheduler is not running")
		return
	}
	ctx, done := s.beginOperation(r.Context())
	defer done()
	report, err := s.syncTrigger(ctx, req)
	if err != nil {
		switch {
		case errors.Is(err, syncpkg.ErrConnectionNotFound):
			writeSyncProblem(w, http.StatusNotFound, "connection not found")
		case errors.Is(err, syncpkg.ErrRuntimeUnavailable):
			writeSyncProblem(w, http.StatusServiceUnavailable, err.Error())
		default:
			if r.Context().Err() != nil {
				return
			}
			if ctx.Err() != nil {
				writeSyncProblem(w, http.StatusServiceUnavailable, "server is shutting down")
				return
			}
			writeSyncProblem(w, http.StatusInternalServerError, "failed to run sync")
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(report)
}
