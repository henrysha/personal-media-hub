package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	collect "github.com/henrysha/personal-media-hub/internal/sync"
)

type SyncAllConnectionResultDTO struct {
	ConnectionID string       `json:"connection_id"`
	ProviderID   string       `json:"provider_id"`
	Status       string       `json:"status" enum:"succeeded,degraded,auth_required,failed"`
	HealthState  string       `json:"health_state,omitempty"`
	Error        string       `json:"error,omitempty"`
	StartedAt    string       `json:"started_at"`
	FinishedAt   string       `json:"finished_at"`
	Runs         []SyncRunDTO `json:"runs"`
}

type SyncAllStatusDTO struct {
	BatchID             string                       `json:"batch_id"`
	Status              string                       `json:"status" enum:"idle,running,completed"`
	StartedAt           string                       `json:"started_at,omitempty"`
	FinishedAt          string                       `json:"finished_at,omitempty"`
	Total               int                          `json:"total"`
	Completed           int                          `json:"completed"`
	Succeeded           int                          `json:"succeeded"`
	Degraded            int                          `json:"degraded"`
	AuthRequired        int                          `json:"auth_required"`
	Failed              int                          `json:"failed"`
	CurrentConnectionID string                       `json:"current_connection_id,omitempty"`
	CurrentProviderID   string                       `json:"current_provider_id,omitempty"`
	Results             []SyncAllConnectionResultDTO `json:"results"`
}

type SyncAllStatusOutput struct{ Body SyncAllStatusDTO }

type syncAllManager struct {
	mu      sync.Mutex
	running bool
	status  SyncAllStatusDTO
}

func cloneSyncAllStatus(in SyncAllStatusDTO) SyncAllStatusDTO {
	out := in
	if len(in.Results) == 0 {
		out.Results = []SyncAllConnectionResultDTO{}
		return out
	}
	out.Results = make([]SyncAllConnectionResultDTO, len(in.Results))
	for i, res := range in.Results {
		cp := res
		if len(res.Runs) == 0 {
			cp.Runs = []SyncRunDTO{}
		} else {
			cp.Runs = make([]SyncRunDTO, len(res.Runs))
			copy(cp.Runs, res.Runs)
		}
		out.Results[i] = cp
	}
	return out
}

func (s *Server) handleSyncAllStatus(_ context.Context, _ *struct{}) (*SyncAllStatusOutput, error) {
	s.syncAll.mu.Lock()
	defer s.syncAll.mu.Unlock()
	if s.syncAll.status.Status == "" {
		return &SyncAllStatusOutput{
			Body: SyncAllStatusDTO{
				Status:  "idle",
				Results: []SyncAllConnectionResultDTO{},
			},
		}, nil
	}
	return &SyncAllStatusOutput{Body: cloneSyncAllStatus(s.syncAll.status)}, nil
}

func (s *Server) handleSyncAll(ctx context.Context, _ *struct{}) (*SyncAllStatusOutput, error) {
	s.syncAll.mu.Lock()
	if s.syncAll.running {
		s.syncAll.mu.Unlock()
		return nil, huma.Error409Conflict("a sync-all batch is already running")
	}
	s.syncAll.running = true
	s.syncAll.mu.Unlock()

	releaseOnErr := true
	defer func() {
		if releaseOnErr {
			s.syncAll.mu.Lock()
			s.syncAll.running = false
			s.syncAll.mu.Unlock()
		}
	}()

	rows, err := s.db.ReadQueries().ListConnections(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list connections")
	}

	enabled := make([]sqlc.Connection, 0, len(rows))
	for _, row := range rows {
		if row.Enabled != 0 && row.Adapter != "remote_push" {
			enabled = append(enabled, row)
		}
	}

	now := s.clock().UTC().Format(time.RFC3339)
	batchID := uuid.NewString()

	if len(enabled) == 0 {
		empty := SyncAllStatusDTO{
			BatchID:    batchID,
			Status:     "completed",
			StartedAt:  now,
			FinishedAt: now,
			Total:      0,
			Completed:  0,
			Results:    []SyncAllConnectionResultDTO{},
		}
		s.syncAll.mu.Lock()
		s.syncAll.status = empty
		s.syncAll.running = false
		s.syncAll.mu.Unlock()
		releaseOnErr = false
		return &SyncAllStatusOutput{Body: cloneSyncAllStatus(empty)}, nil
	}

	opCtx, done := s.beginOperation(s.lifecycle)
	if opCtx.Err() != nil {
		done()
		return nil, huma.Error503ServiceUnavailable("server is shutting down")
	}

	initial := SyncAllStatusDTO{
		BatchID:             batchID,
		Status:              "running",
		StartedAt:           now,
		Total:               len(enabled),
		Completed:           0,
		CurrentConnectionID: enabled[0].ID,
		CurrentProviderID:   enabled[0].ProviderID,
		Results:             []SyncAllConnectionResultDTO{},
	}

	s.syncAll.mu.Lock()
	s.syncAll.status = initial
	snapshot := cloneSyncAllStatus(initial)
	s.syncAll.mu.Unlock()
	releaseOnErr = false

	go s.runSyncAllBatch(opCtx, done, enabled)

	return &SyncAllStatusOutput{Body: snapshot}, nil
}

func (s *Server) runSyncAllBatch(ctx context.Context, done func(), connections []sqlc.Connection) {
	defer done()
	defer func() {
		s.syncAll.mu.Lock()
		s.syncAll.status.Status = "completed"
		s.syncAll.status.FinishedAt = s.clock().UTC().Format(time.RFC3339)
		s.syncAll.status.CurrentConnectionID = ""
		s.syncAll.status.CurrentProviderID = ""
		s.syncAll.running = false
		s.syncAll.mu.Unlock()
	}()

	for _, conn := range connections {
		if ctx.Err() != nil {
			return
		}

		s.syncAll.mu.Lock()
		s.syncAll.status.CurrentConnectionID = conn.ID
		s.syncAll.status.CurrentProviderID = conn.ProviderID
		s.syncAll.mu.Unlock()

		if s.onManualSync != nil {
			s.onManualSync(conn.ID)
		}

		connStartedAt := s.clock().UTC().Format(time.RFC3339)
		summaries, runErr := s.manualSync.Run(ctx, conn.ID)
		connFinishedAt := s.clock().UTC().Format(time.RFC3339)

		result := SyncAllConnectionResultDTO{
			ConnectionID: conn.ID,
			ProviderID:   conn.ProviderID,
			StartedAt:    connStartedAt,
			FinishedAt:   connFinishedAt,
			Runs:         make([]SyncRunDTO, 0, len(summaries)),
		}

		for _, summary := range summaries {
			if run, err := s.loadSyncRun(ctx, summary.SyncRunID); err == nil {
				result.Runs = append(result.Runs, run)
			}
		}

		healthState := conn.HealthState
		healthDetail := ""
		if refreshed, err := s.db.ReadQueries().GetConnection(ctx, conn.ID); err == nil {
			healthState = refreshed.HealthState
			healthDetail = strings.TrimSpace(refreshed.HealthDetail)
		}
		result.HealthState = healthState

		if runErr != nil {
			result.Status = "failed"
			result.Error = sanitizeSyncAllError(runErr)
		} else {
			result.Status = classifySyncAllConnection(result.Runs, healthState)
			if result.Status != "succeeded" {
				result.Error = firstRunError(result.Runs, healthDetail)
			}
		}

		s.syncAll.mu.Lock()
		s.syncAll.status.Results = append(s.syncAll.status.Results, result)
		s.syncAll.status.Completed++
		switch result.Status {
		case "succeeded":
			s.syncAll.status.Succeeded++
		case "degraded":
			s.syncAll.status.Degraded++
		case "auth_required":
			s.syncAll.status.AuthRequired++
		default:
			s.syncAll.status.Failed++
		}
		s.syncAll.mu.Unlock()
	}
}

func classifySyncAllConnection(runs []SyncRunDTO, healthState string) string {
	var hasComplete, hasPartial, hasFailed, hasAuthRequired bool
	for _, run := range runs {
		switch run.Status {
		case string(collect.StatusComplete):
			hasComplete = true
		case string(collect.StatusPartial):
			hasPartial = true
		case string(collect.StatusAuthRequired):
			hasAuthRequired = true
		case string(collect.StatusFailed), string(collect.StatusUnsupported):
			hasFailed = true
		}
	}

	if hasAuthRequired || healthState == "auth_required" {
		return "auth_required"
	}
	if healthState == "error" || (hasFailed && !hasComplete && !hasPartial) {
		return "failed"
	}
	if hasFailed || healthState == "degraded" || healthState == "circuit_open" {
		return "degraded"
	}
	return "succeeded"
}

func sanitizeSyncAllError(err error) string {
	switch {
	case errors.Is(err, collect.ErrConnectionNotFound),
		errors.Is(err, collect.ErrRuntimeUnavailable),
		errors.Is(err, collect.ErrConnectionDisabled),
		errors.Is(err, collect.ErrCircuitOpen),
		errors.Is(err, collect.ErrLeaseHeld),
		errors.Is(err, collect.ErrLeaseFenced),
		errors.Is(err, collect.ErrBrowserProfileChanged):
		return err.Error()
	case errors.Is(err, context.Canceled):
		return "sync canceled"
	default:
		return "failed to run connection sync"
	}
}

func firstRunError(runs []SyncRunDTO, fallback string) string {
	for _, run := range runs {
		if msg := strings.TrimSpace(run.SanitizedError); msg != "" {
			return msg
		}
	}
	return fallback
}
