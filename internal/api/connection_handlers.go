package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	collect "github.com/henrysha/personal-media-hub/internal/sync"
	"golang.org/x/text/unicode/norm"
)

type ConnectionDTO struct {
	ID                    string               `json:"id"`
	ProviderID            string               `json:"provider_id"`
	Adapter               string               `json:"adapter" enum:"aside,playwright,remote_push"`
	Enabled               bool                 `json:"enabled"`
	BrowserProfileRef     string               `json:"browser_profile_ref"`
	TargetProfileName     string               `json:"target_profile_name,omitempty"`
	EnabledCapabilities   []collect.Capability `json:"enabled_capabilities"`
	AvailableCapabilities []collect.Capability `json:"available_capabilities"`
	HealthState           string               `json:"health_state" enum:"unknown,healthy,degraded,auth_required,circuit_open,error"`
	HealthDetail          string               `json:"health_detail"`
	LastSuccessAt         string               `json:"last_success_at,omitempty"`
	LeaseExpiresAt        string               `json:"lease_expires_at,omitempty"`
	PendingRemovalRunID   string               `json:"pending_removal_run_id,omitempty"`
}

type ConnectionOutput struct{ Body ConnectionDTO }
type ConnectionsOutput struct {
	Body struct {
		Connections []ConnectionDTO `json:"connections"`
	}
}

type ConnectionPath struct {
	ID string `path:"id"`
}

type CreateConnectionInput struct {
	Body struct {
		ProviderID          string               `json:"provider_id" minLength:"1" maxLength:"100"`
		Adapter             string               `json:"adapter" enum:"aside,playwright,remote_push"`
		Enabled             bool                 `json:"enabled,omitempty"`
		BrowserProfileRef   string               `json:"browser_profile_ref,omitempty" maxLength:"256"`
		TargetProfileName   string               `json:"target_profile_name,omitempty" maxLength:"256"`
		EnabledCapabilities []collect.Capability `json:"enabled_capabilities,omitempty" maxItems:"4"`
	}
}

type PatchConnectionInput struct {
	ConnectionPath
	Body struct {
		Adapter             *string               `json:"adapter,omitempty" enum:"aside,playwright,remote_push"`
		Enabled             *bool                 `json:"enabled,omitempty"`
		BrowserProfileRef   *string               `json:"browser_profile_ref,omitempty" maxLength:"256"`
		TargetProfileName   *string               `json:"target_profile_name,omitempty" maxLength:"256"`
		EnabledCapabilities *[]collect.Capability `json:"enabled_capabilities,omitempty" maxItems:"4"`
		CircuitAction       string                `json:"circuit_action,omitempty" enum:"reset,confirm"`
		RunID               string                `json:"run_id,omitempty" doc:"Pending proposal run ID required for confirmation"`
	}
}

type ProviderProfileDTO struct {
	ID                 string `json:"id"`
	ExternalProfileKey string `json:"external_profile_key"`
	DisplayName        string `json:"display_name"`
	ProfileID          string `json:"profile_id,omitempty"`
	IsShared           bool   `json:"is_shared"`
	IsKids             bool   `json:"is_kids"`
}

type ConnectionProfilesOutput struct {
	Body struct {
		Profiles []ProviderProfileDTO `json:"profiles"`
	}
}

type ProviderProfileOutput struct{ Body ProviderProfileDTO }
type PatchProviderProfileInput struct {
	ConnectionPath
	ProviderProfileID string `path:"providerProfileId"`
	Body              struct {
		ProfileID string `json:"profile_id,omitempty" doc:"Omit or set empty to clear the mapping"`
		IsShared  bool   `json:"is_shared,omitempty"`
	}
}

type SyncRunDTO struct {
	ID                 string               `json:"id"`
	ConnectionID       string               `json:"connection_id"`
	Capability         string               `json:"capability"`
	Status             string               `json:"status"`
	StartedAt          string               `json:"started_at"`
	FinishedAt         string               `json:"finished_at,omitempty"`
	Warnings           []string             `json:"warnings"`
	Counts             map[string]int       `json:"counts"`
	SanitizedError     string               `json:"sanitized_error,omitempty"`
	RemovalPending     bool                 `json:"removal_pending"`
	CheckpointSaved    bool                 `json:"checkpoint_saved"`
	ProposedRemovals   []ProposedRemovalDTO `json:"proposed_removals"`
	LockedRemovalCount int                  `json:"locked_removal_count"`
}

type ProposedRemovalDTO struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Type            string `json:"type" enum:"movie,tv"`
	ProviderProfile string `json:"provider_profile"`
}

type SyncRunOutput struct{ Body SyncRunDTO }
type ManualSyncOutput struct {
	Body struct {
		Runs []SyncRunDTO `json:"runs"`
	}
}

func (s *Server) registerConnectionRoutes() {
	const connections = "/api/connections"
	huma.Register(s.api, huma.Operation{OperationID: "list-connections", Method: http.MethodGet, Path: connections, Tags: []string{"Integrations"}}, s.handleListConnections)
	huma.Register(s.api, huma.Operation{OperationID: "create-connection", Method: http.MethodPost, Path: connections, DefaultStatus: http.StatusCreated, Tags: []string{"Integrations"}}, s.handleCreateConnection)
	huma.Register(s.api, huma.Operation{OperationID: "sync-all-connections", Method: http.MethodPost, Path: connections + "/sync-all", DefaultStatus: http.StatusAccepted, Tags: []string{"Integrations"}}, s.handleSyncAll)
	huma.Register(s.api, huma.Operation{OperationID: "get-sync-all-status", Method: http.MethodGet, Path: connections + "/sync-all/status", Tags: []string{"Integrations"}}, s.handleSyncAllStatus)
	huma.Register(s.api, huma.Operation{OperationID: "update-connection", Method: http.MethodPatch, Path: connections + "/{id}", Tags: []string{"Integrations"}}, s.handlePatchConnection)
	huma.Register(s.api, huma.Operation{OperationID: "list-connection-profiles", Method: http.MethodGet, Path: connections + "/{id}/profiles", Tags: []string{"Integrations"}}, s.handleConnectionProfiles)
	huma.Register(s.api, huma.Operation{OperationID: "map-connection-profile", Method: http.MethodPatch, Path: connections + "/{id}/profiles/{providerProfileId}", Tags: []string{"Integrations"}}, s.handleMapConnectionProfile)
	huma.Register(s.api, huma.Operation{OperationID: "trigger-connection-sync", Method: http.MethodPost, Path: connections + "/{id}/sync", Tags: []string{"Integrations"}}, s.handleManualSync)
	huma.Register(s.api, huma.Operation{OperationID: "get-sync-run", Method: http.MethodGet, Path: "/api/sync-runs/{id}", Tags: []string{"Integrations"}}, s.handleSyncRun)
}

func availableCapabilities(provider string) []collect.Capability {
	caps := []collect.Capability{}
	for _, cap := range []collect.Capability{collect.CapabilityHistory, collect.CapabilityWatchlist, collect.CapabilityProgress, collect.CapabilityBilling} {
		if _, allowed := collect.ResolveScriptID(provider, cap); allowed {
			caps = append(caps, cap)
		}
	}
	return caps
}

func encodeCapabilities(provider, adapter string, caps []collect.Capability) (string, error) {
	seen := make(map[collect.Capability]bool, len(caps))
	out := make([]collect.Capability, 0, len(caps))
	for _, cap := range caps {
		_, allowed := collect.ResolveScriptID(provider, cap)
		if seen[cap] || !cap.Valid() || (!allowed && adapter != "remote_push") {
			return "", huma.Error422UnprocessableEntity("enabled_capabilities must contain distinct supported capabilities")
		}
		seen[cap] = true
		out = append(out, cap)
	}
	encoded, err := json.Marshal(out)
	return string(encoded), err
}

func normalizeTargetProfileName(value string) string {
	return norm.NFC.String(strings.TrimSpace(value))
}

func connectionDTO(c sqlc.Connection) ConnectionDTO {
	caps, _ := collect.Capabilities(c)
	return ConnectionDTO{
		ID: c.ID, ProviderID: c.ProviderID, Adapter: c.Adapter, Enabled: c.Enabled == 1,
		BrowserProfileRef: c.BrowserProfileRef, TargetProfileName: c.TargetProfileName,
		EnabledCapabilities: caps, AvailableCapabilities: availableCapabilities(c.ProviderID),
		HealthState: c.HealthState, HealthDetail: c.HealthDetail, LastSuccessAt: c.LastSuccessAt.String,
		LeaseExpiresAt: c.LeaseExpiresAt.String, PendingRemovalRunID: c.PendingRemovalRunID.String,
	}
}

func providerProfileDTO(p sqlc.ProviderProfile) ProviderProfileDTO {
	return ProviderProfileDTO{
		ID: p.ID, ExternalProfileKey: p.ExternalProfileKey, DisplayName: p.DisplayName,
		ProfileID: p.ProfileID.String, IsShared: p.IsShared != 0, IsKids: p.IsKids != 0,
	}
}

func integrationError(err error, detail string) error {
	var httpErr huma.StatusError
	if errors.As(err, &httpErr) {
		return err
	}
	return huma.Error500InternalServerError(detail)
}

func (s *Server) handleListConnections(ctx context.Context, _ *struct{}) (*ConnectionsOutput, error) {
	rows, err := s.db.ReadQueries().ListConnections(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list connections")
	}
	out := &ConnectionsOutput{}
	out.Body.Connections = make([]ConnectionDTO, 0, len(rows))
	for _, row := range rows {
		out.Body.Connections = append(out.Body.Connections, connectionDTO(row))
	}
	return out, nil
}

func (s *Server) handleCreateConnection(ctx context.Context, in *CreateConnectionInput) (*ConnectionOutput, error) {
	body := in.Body
	providerID := strings.TrimSpace(body.ProviderID)
	caps, err := encodeCapabilities(providerID, body.Adapter, body.EnabledCapabilities)
	if err != nil {
		return nil, err
	}
	var conn sqlc.Connection
	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.GetProvider(ctx, providerID); errors.Is(err, sql.ErrNoRows) {
			return huma.Error404NotFound("provider not found")
		} else if err != nil {
			return err
		}
		now := s.clock().UTC().Format(time.RFC3339)
		row, err := q.CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID: uuid.NewString(), ProviderID: providerID, Adapter: body.Adapter, Enabled: boolInt(body.Enabled),
			BrowserProfileRef: strings.TrimSpace(body.BrowserProfileRef),
			TargetProfileName: normalizeTargetProfileName(body.TargetProfileName),
			HealthState:       "unknown", CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			return err
		}
		conn, err = q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{ID: row.ID, EnabledCapabilities: caps})
		return err
	})
	if err != nil {
		return nil, integrationError(err, "failed to create connection")
	}
	return &ConnectionOutput{Body: connectionDTO(conn)}, nil
}

func getConnection(ctx context.Context, q *sqlc.Queries, id string) (sqlc.Connection, error) {
	conn, err := q.GetConnection(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return conn, huma.Error404NotFound("connection not found")
	}
	return conn, err
}

func (s *Server) handlePatchConnection(ctx context.Context, in *PatchConnectionInput) (*ConnectionOutput, error) {
	var conn sqlc.Connection
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		row, err := getConnection(ctx, q, in.ID)
		if err != nil {
			return err
		}
		now := s.clock().UTC().Format(time.RFC3339)
		if row.LeaseOwner.Valid && row.LeaseExpiresAt.String > now {
			return huma.Error409Conflict("connection has a running sync")
		}
		body := in.Body
		if body.CircuitAction != "" {
			if (body.RunID != "" || body.CircuitAction == "confirm") &&
				(!row.PendingRemovalRunID.Valid || body.RunID != row.PendingRemovalRunID.String) {
				return huma.Error409Conflict(collect.ErrRemovalProposalChanged.Error())
			}
			if body.CircuitAction == "confirm" {
				items, err := q.ListPendingRemovalItems(ctx, sqlc.ListPendingRemovalItemsParams{RunID: body.RunID, ConnectionID: row.ID})
				if err != nil {
					return err
				}
				for _, item := range items {
					if lockedSyncProfile(ctx, item.ProfileID, item.PinHash) {
						return huma.Error403Forbidden("unlock the affected profiles before confirming removals")
					}
				}
			}
			if err := collect.ResolveCircuitBreaker(ctx, q, row, body.CircuitAction, body.RunID, now); err != nil {
				if errors.Is(err, collect.ErrRemovalProposalChanged) {
					return huma.Error409Conflict(err.Error())
				}
				return err
			}
		}
		if body.Adapter != nil {
			row.Adapter = *body.Adapter
		}
		if body.Enabled != nil {
			row.Enabled = boolInt(*body.Enabled)
		}
		if body.BrowserProfileRef != nil {
			row.BrowserProfileRef = strings.TrimSpace(*body.BrowserProfileRef)
		}
		if body.TargetProfileName != nil {
			row.TargetProfileName = normalizeTargetProfileName(*body.TargetProfileName)
		}
		caps, err := collect.Capabilities(row)
		if err != nil {
			return err
		}
		if body.EnabledCapabilities != nil {
			caps = *body.EnabledCapabilities
		}
		encoded, err := encodeCapabilities(row.ProviderID, row.Adapter, caps)
		if err != nil {
			return err
		}
		if _, err := q.UpdateConnectionConfig(ctx, sqlc.UpdateConnectionConfigParams{
			ID: row.ID, Adapter: row.Adapter, Enabled: row.Enabled,
			BrowserProfileRef: row.BrowserProfileRef, TargetProfileName: row.TargetProfileName, UpdatedAt: now,
		}); err != nil {
			return err
		}
		conn, err = q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{ID: row.ID, EnabledCapabilities: encoded})
		return err
	})
	if err != nil {
		return nil, integrationError(err, "failed to update connection")
	}
	return &ConnectionOutput{Body: connectionDTO(conn)}, nil
}

func (s *Server) handleConnectionProfiles(ctx context.Context, in *ConnectionPath) (*ConnectionProfilesOutput, error) {
	q := s.db.ReadQueries()
	if _, err := getConnection(ctx, q, in.ID); err != nil {
		return nil, integrationError(err, "failed to load connection")
	}
	rows, err := q.ListProviderProfilesByConnection(ctx, in.ID)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list provider profiles")
	}
	out := &ConnectionProfilesOutput{}
	out.Body.Profiles = make([]ProviderProfileDTO, 0, len(rows))
	for _, row := range rows {
		out.Body.Profiles = append(out.Body.Profiles, providerProfileDTO(row))
	}
	return out, nil
}

func (s *Server) handleMapConnectionProfile(ctx context.Context, in *PatchProviderProfileInput) (*ProviderProfileOutput, error) {
	target := strings.TrimSpace(in.Body.ProfileID)
	if in.Body.IsShared && target != "" {
		return nil, huma.Error422UnprocessableEntity("a shared provider profile cannot also be mapped")
	}
	var mapped sqlc.ProviderProfile
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		row, err := q.GetProviderProfile(ctx, in.ProviderProfileID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && row.ConnectionID != in.ID) {
			return huma.Error404NotFound("provider profile not found on this connection")
		}
		if err != nil {
			return err
		}
		if row.ProfileID.Valid && row.ProfileID.String != target {
			if _, err := s.authorizeProfile(ctx, q, row.ProfileID.String); err != nil {
				return err
			}
		}
		if target != "" {
			if _, err := s.authorizeProfile(ctx, q, target); err != nil {
				return err
			}
		}
		mapped, err = q.SetProviderProfileMapping(ctx, sqlc.SetProviderProfileMappingParams{
			ID: row.ID, ConnectionID: in.ID, ProfileID: nullableIntegrationString(target),
			IsShared: boolInt(in.Body.IsShared), UpdatedAt: s.clock().UTC().Format(time.RFC3339),
		})
		return err
	})
	if err != nil {
		return nil, integrationError(err, "failed to map provider profile")
	}
	return &ProviderProfileOutput{Body: providerProfileDTO(mapped)}, nil
}

func (s *Server) loadSyncRun(ctx context.Context, id string) (SyncRunDTO, error) {
	q := s.db.ReadQueries()
	run, err := q.GetSyncRun(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return SyncRunDTO{}, huma.Error404NotFound("sync run not found")
	}
	if err != nil {
		return SyncRunDTO{}, err
	}
	conn, err := q.GetConnection(ctx, run.ConnectionID)
	if err != nil {
		return SyncRunDTO{}, err
	}
	out := SyncRunDTO{
		ID: run.ID, ConnectionID: run.ConnectionID, Capability: run.Capability, Status: run.Status,
		StartedAt: run.StartedAt, FinishedAt: run.FinishedAt.String, Warnings: []string{}, Counts: map[string]int{},
		SanitizedError: run.SanitizedError.String, RemovalPending: conn.PendingRemovalRunID.String == run.ID,
		CheckpointSaved:  run.CheckpointCursor.Valid,
		ProposedRemovals: []ProposedRemovalDTO{},
	}
	if err := json.Unmarshal([]byte(run.WarningsJson), &out.Warnings); err != nil {
		return SyncRunDTO{}, err
	}
	if err := json.Unmarshal([]byte(run.CountsJson), &out.Counts); err != nil {
		return SyncRunDTO{}, err
	}
	if out.RemovalPending {
		items, err := q.ListPendingRemovalItems(ctx, sqlc.ListPendingRemovalItemsParams{RunID: id, ConnectionID: conn.ID})
		if err != nil {
			return SyncRunDTO{}, err
		}
		for _, item := range items {
			if lockedSyncProfile(ctx, item.ProfileID, item.PinHash) {
				out.LockedRemovalCount++
				continue
			}
			out.ProposedRemovals = append(out.ProposedRemovals, ProposedRemovalDTO{
				ID: item.ID, Title: item.Title, Type: item.Type, ProviderProfile: item.ProviderProfile,
			})
		}
	}
	return out, nil
}

func lockedSyncProfile(ctx context.Context, profileID, pinHash sql.NullString) bool {
	if !profileID.Valid || !pinHash.Valid || pinHash.String == "" {
		return false
	}
	sess, ok := auth.SessionFromContext(ctx)
	return !ok || !sess.HasUnlockedProfile(profileID.String, pinHash.String)
}

func (s *Server) handleSyncRun(ctx context.Context, in *ConnectionPath) (*SyncRunOutput, error) {
	run, err := s.loadSyncRun(ctx, in.ID)
	if err != nil {
		return nil, integrationError(err, "failed to load sync run")
	}
	return &SyncRunOutput{Body: run}, nil
}

func (s *Server) handleManualSync(ctx context.Context, in *ConnectionPath) (*ManualSyncOutput, error) {
	if s.onManualSync != nil {
		s.onManualSync(in.ID)
	}
	ctx, done := s.beginOperation(ctx)
	defer done()
	summaries, err := s.manualSync.Run(ctx, in.ID)
	if err != nil {
		switch {
		case errors.Is(err, collect.ErrConnectionNotFound):
			return nil, huma.Error404NotFound(err.Error())
		case errors.Is(err, collect.ErrRuntimeUnavailable):
			return nil, huma.Error503ServiceUnavailable(err.Error())
		case errors.Is(err, collect.ErrConnectionDisabled), errors.Is(err, collect.ErrCircuitOpen), errors.Is(err, collect.ErrLeaseHeld), errors.Is(err, collect.ErrLeaseFenced), errors.Is(err, collect.ErrBrowserProfileChanged):
			return nil, huma.Error409Conflict(err.Error())
		default:
			return nil, huma.Error500InternalServerError("failed to run connection sync")
		}
	}
	out := &ManualSyncOutput{}
	out.Body.Runs = make([]SyncRunDTO, 0, len(summaries))
	for _, summary := range summaries {
		run, err := s.loadSyncRun(ctx, summary.SyncRunID)
		if err != nil {
			return nil, integrationError(err, "failed to load sync result")
		}
		out.Body.Runs = append(out.Body.Runs, run)
	}
	return out, nil
}

func nullableIntegrationString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}
