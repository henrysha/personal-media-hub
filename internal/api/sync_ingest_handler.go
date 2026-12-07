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

func (s *Server) registerSyncIngestRoutes() {
	s.router.Post(syncpkg.InternalSyncResultsPath, s.handleInternalSyncResults)
	s.router.Post(syncpkg.InternalSyncTriggerPath, s.handleInternalSyncTrigger)
}

type syncProblemResponse struct {
	Status int    `json:"status"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

func writeSyncProblem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(syncProblemResponse{
		Status: status,
		Title:  http.StatusText(status),
		Detail: detail,
	})
}

func (s *Server) handleInternalSyncResults(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.syncIngestToken) == "" {
		writeSyncProblem(w, http.StatusUnauthorized, "sync ingest authentication is not configured")
		return
	}

	maxBytes := int64(syncpkg.DefaultMaxOutputBytes)
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeSyncProblem(w, http.StatusRequestEntityTooLarge, "request body exceeds 10 MiB limit")
			return
		}
		writeSyncProblem(w, http.StatusBadRequest, "failed to read request body")
		return
	}

	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}

	if err := syncpkg.VerifySyncRequest(
		s.syncIngestToken,
		now,
		syncpkg.DefaultHMACReplayWindow,
		r.Header.Get(syncpkg.HeaderSyncTimestamp),
		r.Header.Get(syncpkg.HeaderSyncSignature),
		r.Method,
		r.URL.Path,
		rawBody,
	); err != nil {
		switch {
		case errors.Is(err, syncpkg.ErrExpiredTimestamp):
			writeSyncProblem(w, http.StatusUnauthorized, "sync ingest timestamp expired or outside replay window")
		default:
			writeSyncProblem(w, http.StatusUnauthorized, "missing or invalid sync ingest HMAC signature")
		}
		return
	}

	var payload syncpkg.SyncIngestRequest
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		writeSyncProblem(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		writeSyncProblem(w, http.StatusBadRequest, "request body must contain a single JSON object")
		return
	}

	if err := payload.Fence.Validate(); err != nil {
		writeSyncProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := payload.Batch.Validate(); err != nil {
		writeSyncProblem(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.syncSink == nil {
		writeSyncProblem(w, http.StatusServiceUnavailable, "sync sink is not initialized")
		return
	}

	// Legacy profile retirement is restricted to the trusted in-process local runner.
	payload.Batch.RetiredLegacyProfileKey = ""

	summary, err := s.syncSink.Commit(r.Context(), payload.Fence, payload.Batch)
	if err != nil {
		switch {
		case errors.Is(err, syncpkg.ErrLeaseFenced):
			writeSyncProblem(w, http.StatusConflict, "lease token is stale, expired, or superseded")
		case errors.Is(err, syncpkg.ErrSyncRunConflict):
			writeSyncProblem(w, http.StatusConflict, syncpkg.ErrSyncRunConflict.Error())
		case errors.Is(err, syncpkg.ErrConnectionDisabled):
			writeSyncProblem(w, http.StatusConflict, syncpkg.ErrConnectionDisabled.Error())
		case errors.Is(err, syncpkg.ErrCapabilityDisabled):
			writeSyncProblem(w, http.StatusConflict, syncpkg.ErrCapabilityDisabled.Error())
		case errors.Is(err, syncpkg.ErrMixedCapabilities):
			writeSyncProblem(w, http.StatusUnprocessableEntity, syncpkg.ErrMixedCapabilities.Error())
		case errors.Is(err, syncpkg.ErrConnectionNotFound):
			writeSyncProblem(w, http.StatusNotFound, "connection not found")
		default:
			writeSyncProblem(w, http.StatusInternalServerError, "failed to commit sync batch")
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(summary)
}
