package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/backup"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

type ListBackupsOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         struct {
		backup.ScheduleStatus
		Snapshots      []backup.SnapshotInfo `json:"snapshots" nullable:"false"`
		SnapshotsError string                `json:"snapshots_error,omitempty"`
	}
}

type CreateBackupOutput struct {
	Body backup.SnapshotInfo
}

type CreateBackupInput struct {
	CSRFToken string `header:"X-CSRF-Token" required:"true" doc:"Session-bound CSRF token verified by middleware"`
}

type RestoreOutput struct {
	PreRestoreBackup backup.SnapshotInfo `json:"pre_restore_backup"`
}

func (s *Server) registerBackupRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-backups", Method: http.MethodGet, Path: "/api/backups",
		Summary: "List recent backups and their schedule status", Tags: []string{"Backups"},
		Errors: []int{401, 500},
	}, s.handleListBackups)
	huma.Register(s.api, huma.Operation{
		OperationID: "create-backup", Method: http.MethodPost, Path: "/api/backups",
		Summary: "Create a hot SQLite snapshot", Tags: []string{"Backups"},
		DefaultStatus: http.StatusCreated, Errors: []int{401, 403, 500},
	}, s.handleCreateBackup)

	s.router.Get("/api/export", s.handleExport)
	s.router.Post("/api/restore", s.handleRestore)
	oa := s.api.OpenAPI()
	archive := oa.Components.Schemas.Schema(reflectType[backup.Archive](), true, "")
	problem := oa.Components.Schemas.Schema(reflectType[apiErrorResponse](), true, "")
	problemResponse := func(detail string) *huma.Response {
		return &huma.Response{
			Description: detail,
			Content:     map[string]*huma.MediaType{"application/problem+json": {Schema: problem}},
		}
	}
	oa.AddOperation(&huma.Operation{
		OperationID: "export-archive", Method: http.MethodGet, Path: "/api/export",
		Summary: "Download a household JSON archive", Tags: []string{"Backups"},
		Description: "Requires every PIN-protected profile to be unlocked. Sessions, PIN hashes, application secrets and transient availability are excluded.",
		Responses: map[string]*huma.Response{
			"200": {
				Description: "Versioned JSON archive",
				Headers: map[string]*huma.Param{
					"Content-Disposition": {Schema: &huma.Schema{Type: huma.TypeString}},
				},
				Content: map[string]*huma.MediaType{"application/json": {Schema: archive}},
			},
			"401": problemResponse("Session required"),
			"403": problemResponse("A profile is PIN-locked or the request is forbidden"),
			"500": problemResponse("Export failed"),
		},
	})

	oa.AddOperation(&huma.Operation{
		OperationID: "restore-archive", Method: http.MethodPost, Path: "/api/restore",
		Summary: "Restore a household JSON archive", Tags: []string{"Backups"},
		Description: "Replaces household data transactionally after validating the archive and creating a pre-restore SQLite snapshot. Requires all PIN-protected profiles to be unlocked.",
		Parameters: []*huma.Param{
			{Name: "X-CSRF-Token", In: "header", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		},
		RequestBody: &huma.RequestBody{
			Required: true, Description: "Versioned JSON archive (up to 10 MiB)",
			Content: map[string]*huma.MediaType{"application/json": {Schema: archive}},
		},
		Responses: map[string]*huma.Response{
			"200": {
				Description: "Restore complete",
				Content: map[string]*huma.MediaType{
					"application/json": {Schema: oa.Components.Schemas.Schema(reflectType[RestoreOutput](), true, "")},
				},
			},
			"400": problemResponse("Invalid archive"),
			"401": problemResponse("Session required"),
			"403": problemResponse("A profile is PIN-locked or the request is forbidden"),
			"413": problemResponse("Archive exceeds 10 MiB"),
			"415": problemResponse("Expected application/json"),
			"500": problemResponse("Restore failed"),
		},
	})
}

func (s *Server) snapshotsDirectory() string {
	if s.backupDir != "" {
		return s.backupDir
	}
	return filepath.Join(filepath.Dir(s.db.Path()), "backups")
}

func authorizeHouseholdBackup(ctx context.Context, tx *sql.Tx) error {
	session, ok := auth.SessionFromContext(ctx)
	if !ok {
		return huma.Error401Unauthorized("valid session required")
	}
	// Use the live session grants from the same transaction as the profiles.
	fresh, err := sqlc.New(tx).GetSessionByID(ctx, session.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return huma.Error401Unauthorized("valid session required")
	}
	if err != nil {
		return err
	}
	expiry, err := time.Parse(time.RFC3339, fresh.ExpiresAt)
	if err != nil || !expiry.After(time.Now()) {
		return huma.Error401Unauthorized("valid session required")
	}
	grants := auth.ParseUnlockedGrants(fresh.UnlockedProfilesJson)
	rows, err := tx.QueryContext(ctx, "SELECT id, pin_hash FROM profiles WHERE pin_hash <> ''")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, pinHash string
		if err := rows.Scan(&id, &pinHash); err != nil {
			return err
		}
		if !auth.HasMatchingPINGrant(grants, id, pinHash) {
			return huma.Error403Forbidden("unlock every PIN-protected profile in this session to continue")
		}
	}
	return rows.Err()
}

func (s *Server) handleListBackups(_ context.Context, _ *struct{}) (*ListBackupsOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	out := &ListBackupsOutput{CacheControl: "no-store"}
	out.Body.ScheduleStatus = s.backups.Status()
	snapshots, err := s.backups.List()
	if err != nil {
		out.Body.SnapshotsError = "Could not list saved backups."
		out.Body.Snapshots = []backup.SnapshotInfo{}
	} else {
		out.Body.Snapshots = snapshots[:min(len(snapshots), 50)]
	}
	return out, nil
}

func (s *Server) handleCreateBackup(ctx context.Context, _ *CreateBackupInput) (*CreateBackupOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	ctx, done := s.beginOperation(ctx)
	defer done()
	info, err := s.backups.Create(ctx, authorizeHouseholdBackup)
	if err != nil {
		var status huma.StatusError
		if errors.As(err, &status) {
			return nil, status
		}
		return nil, huma.Error500InternalServerError("could not create SQLite snapshot")
	}
	return &CreateBackupOutput{Body: info}, nil
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.db == nil {
		writeJSONError(w, http.StatusInternalServerError, "database is not initialized")
		return
	}
	archive, err := backup.Export(r.Context(), s.db.Read(), authorizeHouseholdBackup)
	if err != nil {
		writeBackupError(w, err, "could not export household data")
		return
	}
	data, err := json.Marshal(archive)
	if err != nil {
		writeBackupError(w, err, "could not encode household archive")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="mediahub-export-`+archive.ExportedAt.Format("20060102T150405Z")+`.json"`)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.db == nil {
		writeJSONError(w, http.StatusInternalServerError, "database is not initialized")
		return
	}
	ctx, done := s.beginOperation(r.Context())
	defer done()
	tx, err := s.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err == nil {
		err = authorizeHouseholdBackup(ctx, tx)
		_ = tx.Rollback()
	}
	if err != nil {
		writeBackupError(w, err, "could not check restore permissions")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, backup.MaxRestoreBytes)
	defer r.Body.Close()
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "expected application/json")
		return
	}
	if r.ContentLength > backup.MaxRestoreBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "archive exceeds 10 MiB")
		return
	}
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "archive exceeds 10 MiB")
		} else {
			writeJSONError(w, http.StatusBadRequest, "could not read archive")
		}
		return
	}
	prepared, err := backup.PrepareRestore(ctx, payload)
	if err != nil {
		writeBackupError(w, err, "could not validate restore archive")
		return
	}
	info, err := s.backups.Restore(ctx, prepared, authorizeHouseholdBackup)
	if err != nil {
		writeBackupError(w, err, "restore failed; household data was not replaced")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(RestoreOutput{PreRestoreBackup: info})
}

func writeBackupError(w http.ResponseWriter, err error, fallback string) {
	var status huma.StatusError
	switch {
	case errors.As(err, &status):
		writeJSONError(w, status.GetStatus(), status.Error())
	case errors.Is(err, backup.ErrInvalidArchive):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, fallback)
	}
}
