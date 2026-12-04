package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/importers"
)

// ImportCountsDTO summarizes row and event outcomes for an import job.
type ImportCountsDTO struct {
	TotalRows            int      `json:"total_rows"`
	ImportedEvents       int      `json:"imported_events"`
	MatchedRecords       int      `json:"matched_records"`
	NeedsReview          int      `json:"needs_review"`
	SkippedDuplicates    int      `json:"skipped_duplicates"`
	SuppressedTombstones int      `json:"suppressed_tombstones"`
	SkippedSupplemental  int      `json:"skipped_supplemental"`
	SkippedManual        int      `json:"skipped_manual"`
	FailedRecords        int      `json:"failed_records"`
	AmbiguousDateSamples []string `json:"ambiguous_date_samples,omitempty"`
}

// ImportCandidateDTO is a candidate local title for an ambiguous match.
type ImportCandidateDTO struct {
	TitleID string `json:"title_id"`
	Title   string `json:"title"`
	Type    string `json:"type" enum:"movie,tv"`
}

// ImportRecordDTO is one staged row in import_records.
type ImportRecordDTO struct {
	ID                  string               `json:"id"`
	ImportJobID         string               `json:"import_job_id"`
	TargetProfileID     string               `json:"target_profile_id,omitempty"`
	MatchStatus         string               `json:"match_status" enum:"pending,matched,needs_review,skipped,failed"`
	MatchedTitleID      string               `json:"matched_title_id,omitempty"`
	MatchedEpisodeID    string               `json:"matched_episode_id,omitempty"`
	RowNumber           int                  `json:"row_number"`
	RawTitle            string               `json:"raw_title"`
	SeriesTitle         string               `json:"series_title,omitempty"`
	SeasonNumber        *int                 `json:"season_number,omitempty"`
	EpisodeNumber       *int                 `json:"episode_number,omitempty"`
	EpisodeName         string               `json:"episode_name,omitempty"`
	RawDate             string               `json:"raw_date,omitempty"`
	WatchedDate         string               `json:"watched_date,omitempty"`
	WatchedAt           string               `json:"watched_at,omitempty"`
	ProgressSeconds     *int64               `json:"progress_seconds,omitempty"`
	ProfileName         string               `json:"profile_name,omitempty"`
	ProviderID          string               `json:"provider_id,omitempty"`
	ReviewReason        string               `json:"review_reason,omitempty"`
	CandidateTitles     []ImportCandidateDTO `json:"candidate_titles,omitempty"`
	DuplicateSuppressed bool                 `json:"duplicate_suppressed,omitempty"`
	TombstoneSuppressed bool                 `json:"tombstone_suppressed,omitempty"`
	CreatedAt           string               `json:"created_at"`
	ResolvedAt          string               `json:"resolved_at,omitempty"`
}

// ImportJobSummaryDTO is a summary of one import_jobs row.
type ImportJobSummaryDTO struct {
	ID                string          `json:"id"`
	ProfileID         string          `json:"profile_id,omitempty"`
	Format            string          `json:"format" enum:"netflix_csv_basic,netflix_csv_gdpr,generic_json"`
	SourceSHA256      string          `json:"source_sha256"`
	DateOrder         string          `json:"date_order,omitempty"`
	Status            string          `json:"status" enum:"pending,pending_confirmation,processing,completed,failed"`
	RequiresDateOrder bool            `json:"requires_date_order"`
	Counts            ImportCountsDTO `json:"counts"`
	ErrorMessage      string          `json:"error_message,omitempty"`
	CreatedAt         string          `json:"created_at"`
	CompletedAt       string          `json:"completed_at,omitempty"`
}

// ImportJobDetailDTO includes the import job summary and its staged/review records.
type ImportJobDetailDTO struct {
	ImportJobSummaryDTO
	Records []ImportRecordDTO `json:"records"`
}

// CreateImportJSONBody documents the application/json payload accepted by POST /api/imports.
type CreateImportJSONBody struct {
	Format              string            `json:"format,omitempty" doc:"netflix_2col, netflix_gdpr, generic_json, or auto"`
	TargetProfileID     string            `json:"target_profile_id,omitempty" doc:"Target local profile UUID (required for 2-column Netflix CSV)"`
	DateOrder           string            `json:"date_order,omitempty" enum:"MDY,DMY,YMD" doc:"Optional explicit date order for 2-column Netflix CSV"`
	IncludeSupplemental bool              `json:"include_supplemental,omitempty" doc:"Include GDPR Supplemental Video Type trailers/hooks when true"`
	ProfileMappings     map[string]string `json:"profile_mappings,omitempty" doc:"Optional GDPR Profile Name -> local profile UUID map"`
	Content             string            `json:"content,omitempty" doc:"Raw CSV or JSON text content"`
	Items               []json.RawMessage `json:"items,omitempty" doc:"Generic JSON viewing-history/library items"`
}

type ListImportsInput struct {
	Limit  int `query:"limit" minimum:"1" maximum:"100" default:"25" doc:"Maximum number of import jobs to return"`
	Offset int `query:"offset" minimum:"0" default:"0" doc:"Pagination offset"`
}

type ListImportsOutput struct {
	Body struct {
		Jobs []ImportJobSummaryDTO `json:"jobs"`
	}
}

type GetImportInput struct {
	ID          string `path:"id" doc:"Import job UUID"`
	MatchStatus string `query:"match_status" enum:",pending,matched,needs_review,skipped,failed" doc:"Optional filter on returned import_records"`
}

type GetImportOutput struct {
	Body ImportJobDetailDTO
}

// ConfirmImportResolutionDTO resolves or skips one needs_review import_record.
type ConfirmImportResolutionDTO struct {
	RecordID    string `json:"record_id" minLength:"1" doc:"import_records UUID"`
	Action      string `json:"action,omitempty" enum:"resolve,skip" default:"resolve" doc:"resolve binds title/episode/profile and creates watch event; skip ignores the record"`
	ProfileID   string `json:"profile_id,omitempty" doc:"Target local profile UUID (required when resolving unmapped_profile records)"`
	TitleID     string `json:"title_id,omitempty" doc:"Local media_titles UUID"`
	EpisodeID   string `json:"episode_id,omitempty" doc:"Local episode UUID for a TV viewing. An episodic viewing requires an episode selection or a unique episode match."`
	NonEpisodic bool   `json:"non_episodic,omitempty" doc:"Explicitly resolve a viewing at the title level without an episode"`
}

type ConfirmImportInput struct {
	ID   string `path:"id" doc:"Import job UUID"`
	Body struct {
		DateOrder       string                       `json:"date_order,omitempty" enum:"MDY,DMY,YMD" doc:"Confirmed date order for pending_confirmation 2-column CSV jobs"`
		TargetProfileID string                       `json:"target_profile_id,omitempty" doc:"Optional target profile override for pending_confirmation jobs"`
		ProfileMappings map[string]string            `json:"profile_mappings,omitempty" doc:"Optional GDPR Profile Name -> local profile UUID mappings to apply to unmapped records"`
		Resolutions     []ConfirmImportResolutionDTO `json:"resolutions,omitempty" doc:"Per-record manual match resolutions or skips"`
	}
}

type ConfirmImportOutput struct {
	Body ImportJobDetailDTO
}

func (s *Server) registerImportRoutes() {
	// POST /api/imports supports streaming multipart/form-data AND application/json
	// wrapped in http.MaxBytesReader (<= 10 MiB) and documented in OpenAPI below.
	s.router.Post("/api/imports", s.handleCreateImport)
	s.registerCreateImportOpenAPI()

	huma.Register(s.api, huma.Operation{
		OperationID: "list-imports",
		Method:      http.MethodGet,
		Path:        "/api/imports",
		Summary:     "List import jobs",
		Description: "Lists recent CSV and JSON import jobs for profiles accessible in the current session.",
		Tags:        []string{"Imports"},
	}, s.handleListImports)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-import",
		Method:      http.MethodGet,
		Path:        "/api/imports/{id}",
		Summary:     "Get import job details and review queue",
		Description: "Returns import job status, summary counts, ambiguous date-order prompt, and staged/review records. Requires authorization for the job's profile(s).",
		Tags:        []string{"Imports"},
	}, s.handleGetImport)

	huma.Register(s.api, huma.Operation{
		OperationID: "confirm-import",
		Method:      http.MethodPost,
		Path:        "/api/imports/{id}/confirm",
		Summary:     "Confirm date order or resolve review-queue records",
		Description: "Confirms MDY/DMY date order for pending_confirmation jobs and/or resolves or skips needs_review import_records. Enforces PIN authorization on every target profile.",
		Tags:        []string{"Imports"},
		Errors:      []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict},
	}, s.handleConfirmImport)
}

func reflectType[T any]() reflect.Type {
	return reflect.TypeOf((*T)(nil)).Elem()
}

func (s *Server) registerCreateImportOpenAPI() {
	oa := s.api.OpenAPI()
	if oa == nil {
		return
	}
	registry := oa.Components.Schemas
	if registry == nil {
		return
	}
	reqJSONSchema := huma.SchemaFromType(registry, reflectType[CreateImportJSONBody]())
	respSchema := huma.SchemaFromType(registry, reflectType[ImportJobDetailDTO]())

	multipartSchema := &huma.Schema{
		Type: huma.TypeObject,
		Properties: map[string]*huma.Schema{
			"file":                 {Type: huma.TypeString, Format: "binary", Description: "CSV or JSON file (<= 10 MiB)"},
			"format":               {Type: huma.TypeString, Description: "netflix_2col, netflix_gdpr, generic_json, or auto"},
			"target_profile_id":    {Type: huma.TypeString, Description: "Target local profile UUID"},
			"date_order":           {Type: huma.TypeString, Description: "Optional MDY, DMY, or YMD"},
			"include_supplemental": {Type: huma.TypeString, Description: "true or false"},
			"profile_mappings":     {Type: huma.TypeString, Description: "JSON object mapping GDPR Profile Name to local profile UUID"},
		},
		Required: []string{"file"},
	}

	oa.AddOperation(&huma.Operation{
		OperationID: "create-import",
		Method:      http.MethodPost,
		Path:        "/api/imports",
		Summary:     "Upload Netflix CSV or Generic JSON import",
		Description: "Streaming bounded (<= 10 MiB) CSV/JSON import accepting multipart/form-data or application/json. Creates import_jobs and import_records rows.",
		Tags:        []string{"Imports"},
		RequestBody: &huma.RequestBody{
			Required: true,
			Content: map[string]*huma.MediaType{
				"multipart/form-data": {Schema: multipartSchema},
				"application/json":    {Schema: reqJSONSchema},
			},
		},
		Responses: map[string]*huma.Response{
			"201": {
				Description: "Import job created",
				Content: map[string]*huma.MediaType{
					"application/json": {Schema: respSchema},
				},
			},
		},
	})
}

func (s *Server) handleCreateImport(w http.ResponseWriter, r *http.Request) {
	if s.db == nil || s.importers == nil {
		writeJSONError(w, http.StatusInternalServerError, "importers service is not initialized")
		return
	}

	// Fast-path Content-Length check plus hard http.MaxBytesReader cap (<= 10 MiB).
	if r.ContentLength > importers.MaxUploadBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, importers.ErrPayloadTooLarge.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, importers.MaxUploadBytes)

	ct := r.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(ct)

	var detail *importers.JobDetail
	var err error
	auth := s.importProfileAuthorizer()

	switch {
	case strings.HasPrefix(mediaType, "multipart/"):
		detail, err = s.runMultipartImport(r, auth)
	case mediaType == "application/json" || mediaType == "":
		reader, opts, parseErr := parseJSONImportRequest(r)
		if parseErr != nil {
			s.writeImportError(w, parseErr)
			return
		}
		detail, err = s.importers.RunImport(r.Context(), reader, opts, auth)
	default:
		writeJSONError(w, http.StatusUnsupportedMediaType, "expected multipart/form-data or application/json")
		return
	}

	if err != nil {
		s.writeImportError(w, err)
		return
	}

	dto := importJobDetailToDTO(detail, "")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(dto)
}

func (s *Server) runMultipartImport(r *http.Request, auth importers.ProfileAuthorizer) (*importers.JobDetail, error) {
	// Spool the bounded file privately so metadata may appear after the file.
	file, err := os.CreateTemp("", "mediahub-import-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	defer file.Close()

	digest := sha256.New()
	opts, err := spoolMultipartImport(r, file, digest)
	if err != nil {
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return s.importers.RunSpooledImport(r.Context(), file, fmt.Sprintf("%x", digest.Sum(nil)), opts, auth)
}

func spoolMultipartImport(r *http.Request, file, digest io.Writer) (importers.ImportOptions, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return importers.ImportOptions{}, err
	}

	var opts importers.ImportOptions
	hasFile := false
	var fileSize int64

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return opts, err
		}
		fieldName := part.FormName()
		if fieldName == "file" {
			if hasFile {
				return opts, errors.New("multiple file parts are not supported")
			}
			fileSize, err = io.Copy(file, io.TeeReader(part, digest))
			if err != nil {
				return opts, err
			}
			hasFile = true
			continue
		}

		// Metadata field: cap to 64 KiB.
		valBytes, err := io.ReadAll(io.LimitReader(part, 64*1024+1))
		if err != nil {
			return opts, err
		}
		if len(valBytes) > 64*1024 {
			return opts, importers.ErrFieldTooLong
		}
		val := strings.TrimSpace(string(valBytes))
		switch fieldName {
		case "format":
			opts.Format = val
		case "target_profile_id":
			opts.TargetProfileID = val
		case "date_order":
			opts.DateOrder = val
		case "include_supplemental":
			opts.IncludeSupplemental = strings.EqualFold(val, "true") || val == "1"
		case "profile_mappings":
			if val != "" {
				var m map[string]string
				if err := json.Unmarshal([]byte(val), &m); err != nil {
					return opts, importers.ErrInvalidJSON
				}
				opts.ProfileMappings = m
			}
		}
	}

	// The multipart reader stops at the final boundary. Check any epilogue
	// against the complete request's MaxBytesReader limit before committing.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return opts, err
	}
	if !hasFile || fileSize == 0 {
		return opts, importers.ErrEmptyImport
	}
	return opts, nil
}

type jsonImportEnvelope struct {
	Format              string            `json:"format"`
	TargetProfileID     string            `json:"target_profile_id"`
	DateOrder           string            `json:"date_order"`
	IncludeSupplemental bool              `json:"include_supplemental"`
	ProfileMappings     map[string]string `json:"profile_mappings"`
	Content             *string           `json:"content"`
	Items               json.RawMessage   `json:"items"`
	Events              json.RawMessage   `json:"events"`
	History             json.RawMessage   `json:"history"`
}

func parseJSONImportRequest(r *http.Request) (io.Reader, importers.ImportOptions, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, importers.ImportOptions{}, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, importers.ImportOptions{}, importers.ErrEmptyImport
	}

	q := r.URL.Query()
	opts := importers.ImportOptions{
		Format:              q.Get("format"),
		TargetProfileID:     q.Get("target_profile_id"),
		DateOrder:           q.Get("date_order"),
		IncludeSupplemental: strings.EqualFold(q.Get("include_supplemental"), "true"),
	}

	// Raw JSON array of generic items.
	if trimmed[0] == '[' {
		if opts.Format == "" {
			opts.Format = importers.FormatGenericJSON
		}
		return bytes.NewReader(trimmed), opts, nil
	}

	var env jsonImportEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, opts, importers.ErrInvalidJSON
	}
	if env.Format != "" {
		opts.Format = env.Format
	}
	if env.TargetProfileID != "" {
		opts.TargetProfileID = env.TargetProfileID
	}
	if env.DateOrder != "" {
		opts.DateOrder = env.DateOrder
	}
	if env.IncludeSupplemental {
		opts.IncludeSupplemental = true
	}
	if len(env.ProfileMappings) > 0 {
		opts.ProfileMappings = env.ProfileMappings
	}

	if env.Content != nil {
		return strings.NewReader(*env.Content), opts, nil
	}
	if len(bytes.TrimSpace(env.Items)) > 0 {
		if opts.Format == "" {
			opts.Format = importers.FormatGenericJSON
		}
		return bytes.NewReader(env.Items), opts, nil
	}
	if len(bytes.TrimSpace(env.Events)) > 0 {
		if opts.Format == "" {
			opts.Format = importers.FormatGenericJSON
		}
		return bytes.NewReader(env.Events), opts, nil
	}
	if len(bytes.TrimSpace(env.History)) > 0 {
		if opts.Format == "" {
			opts.Format = importers.FormatGenericJSON
		}
		return bytes.NewReader(env.History), opts, nil
	}

	return nil, opts, importers.ErrEmptyImport
}

func (s *Server) handleListImports(ctx context.Context, in *ListImportsInput) (*ListImportsOutput, error) {
	if s.db == nil || s.importers == nil {
		return nil, huma.Error500InternalServerError("importers service is not initialized")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 25
	}

	jobs, err := s.importers.ListJobs(ctx, limit, in.Offset, s.importProfileAuthorizer())
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list import jobs")
	}

	out := &ListImportsOutput{}
	out.Body.Jobs = make([]ImportJobSummaryDTO, 0, len(jobs))
	for _, job := range jobs {
		var counts importers.JobCounts
		_ = json.Unmarshal([]byte(job.CountsJson), &counts)
		out.Body.Jobs = append(out.Body.Jobs, importJobSummaryToDTO(job, counts))
	}
	return out, nil
}

func (s *Server) handleGetImport(ctx context.Context, in *GetImportInput) (*GetImportOutput, error) {
	if s.db == nil || s.importers == nil {
		return nil, huma.Error500InternalServerError("importers service is not initialized")
	}
	detail, err := s.importers.GetJobDetail(ctx, in.ID, s.importProfileAuthorizer())
	if err != nil {
		return nil, s.mapImportHumaError(err)
	}
	return &GetImportOutput{
		Body: importJobDetailToDTO(detail, in.MatchStatus),
	}, nil
}

func (s *Server) handleConfirmImport(ctx context.Context, in *ConfirmImportInput) (*ConfirmImportOutput, error) {
	if s.db == nil || s.importers == nil {
		return nil, huma.Error500InternalServerError("importers service is not initialized")
	}
	resolutions := make([]importers.RecordResolution, 0, len(in.Body.Resolutions))
	for _, r := range in.Body.Resolutions {
		resolutions = append(resolutions, importers.RecordResolution{
			RecordID:    r.RecordID,
			Action:      r.Action,
			ProfileID:   r.ProfileID,
			TitleID:     r.TitleID,
			EpisodeID:   r.EpisodeID,
			NonEpisodic: r.NonEpisodic,
		})
	}
	detail, err := s.importers.ConfirmImport(ctx, in.ID, importers.ConfirmOptions{
		DateOrder:       in.Body.DateOrder,
		TargetProfileID: in.Body.TargetProfileID,
		ProfileMappings: in.Body.ProfileMappings,
		Resolutions:     resolutions,
	}, s.importProfileAuthorizer())
	if err != nil {
		return nil, s.mapImportHumaError(err)
	}
	return &ConfirmImportOutput{
		Body: importJobDetailToDTO(detail, ""),
	}, nil
}

func (s *Server) importProfileAuthorizer() importers.ProfileAuthorizer {
	return func(ctx context.Context, q *sqlc.Queries, profileID string) error {
		_, err := s.authorizeProfile(ctx, q, profileID)
		return err
	}
}

func (s *Server) mapImportHumaError(err error) error {
	if err == nil {
		return nil
	}
	// Preserve Huma status errors returned by authorizeProfile (401, 403, 404).
	var statusErr huma.StatusError
	if errors.As(err, &statusErr) {
		return statusErr
	}
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) || errors.Is(err, importers.ErrPayloadTooLarge) {
		return huma.NewError(http.StatusRequestEntityTooLarge, importers.ErrPayloadTooLarge.Error())
	}
	switch {
	case errors.Is(err, importers.ErrRecordNotReviewable):
		return huma.Error409Conflict(err.Error())
	case errors.Is(err, importers.ErrJobNotFound),
		errors.Is(err, importers.ErrRecordNotFound),
		errors.Is(err, importers.ErrProfileNotFound),
		errors.Is(err, importers.ErrTitleNotFound),
		errors.Is(err, importers.ErrEpisodeNotFound):
		return huma.Error404NotFound(err.Error())
	case errors.Is(err, importers.ErrInvalidFormat),
		errors.Is(err, importers.ErrInvalidCSV),
		errors.Is(err, importers.ErrInvalidJSON),
		errors.Is(err, importers.ErrInvalidDate),
		errors.Is(err, importers.ErrInvalidDateOrder),
		errors.Is(err, importers.ErrTargetProfileRequired),
		errors.Is(err, importers.ErrEmptyImport),
		errors.Is(err, importers.ErrTooManyRows),
		errors.Is(err, importers.ErrFieldTooLong),
		errors.Is(err, importers.ErrEpisodeRequired),
		errors.Is(err, importers.ErrEpisodeTitleMismatch),
		errors.Is(err, importers.ErrInvalidAction):
		return huma.Error400BadRequest(err.Error())
	default:
		return huma.Error500InternalServerError("import operation failed")
	}
}

func (s *Server) writeImportError(w http.ResponseWriter, err error) {
	he := s.mapImportHumaError(err)
	var statusErr huma.StatusError
	if errors.As(he, &statusErr) {
		writeJSONError(w, statusErr.GetStatus(), statusErr.Error())
		return
	}
	writeJSONError(w, http.StatusInternalServerError, "import operation failed")
}

func importJobSummaryToDTO(job sqlc.ImportJob, counts importers.JobCounts) ImportJobSummaryDTO {
	return ImportJobSummaryDTO{
		ID:                job.ID,
		ProfileID:         nullStr(job.ProfileID),
		Format:            job.Format,
		SourceSHA256:      job.SourceSha256,
		DateOrder:         nullStr(job.DateOrder),
		Status:            job.Status,
		RequiresDateOrder: job.Status == importers.JobStatusPendingConfirmation,
		Counts: ImportCountsDTO{
			TotalRows:            counts.TotalRows,
			ImportedEvents:       counts.ImportedEvents,
			MatchedRecords:       counts.MatchedRecords,
			NeedsReview:          counts.NeedsReview,
			SkippedDuplicates:    counts.SkippedDuplicates,
			SuppressedTombstones: counts.SuppressedTombstones,
			SkippedSupplemental:  counts.SkippedSupplemental,
			SkippedManual:        counts.SkippedManual,
			FailedRecords:        counts.FailedRecords,
			AmbiguousDateSamples: counts.AmbiguousDateSamples,
		},
		ErrorMessage: nullStr(job.ErrorMessage),
		CreatedAt:    job.CreatedAt,
		CompletedAt:  nullStr(job.CompletedAt),
	}
}

func importJobDetailToDTO(detail *importers.JobDetail, statusFilter string) ImportJobDetailDTO {
	dto := ImportJobDetailDTO{
		ImportJobSummaryDTO: importJobSummaryToDTO(detail.Job, detail.Counts),
		Records:             make([]ImportRecordDTO, 0, len(detail.Records)),
	}
	for _, rv := range detail.Records {
		if statusFilter != "" && rv.Record.MatchStatus != statusFilter {
			continue
		}
		var cands []ImportCandidateDTO
		if len(rv.Payload.CandidateTitles) > 0 {
			cands = make([]ImportCandidateDTO, 0, len(rv.Payload.CandidateTitles))
			for _, c := range rv.Payload.CandidateTitles {
				cands = append(cands, ImportCandidateDTO{
					TitleID: c.TitleID,
					Title:   c.Title,
					Type:    c.Type,
				})
			}
		}
		dto.Records = append(dto.Records, ImportRecordDTO{
			ID:                  rv.Record.ID,
			ImportJobID:         rv.Record.ImportJobID.String,
			TargetProfileID:     nullStr(rv.Record.TargetProfileID),
			MatchStatus:         rv.Record.MatchStatus,
			MatchedTitleID:      nullStr(rv.Record.MatchedTitleID),
			MatchedEpisodeID:    nullStr(rv.Record.MatchedEpisodeID),
			RowNumber:           rv.Payload.RowNumber,
			RawTitle:            rv.Payload.RawTitle,
			SeriesTitle:         rv.Payload.SeriesTitle,
			SeasonNumber:        rv.Payload.SeasonNumber,
			EpisodeNumber:       rv.Payload.EpisodeNumber,
			EpisodeName:         rv.Payload.EpisodeName,
			RawDate:             rv.Payload.RawDate,
			WatchedDate:         rv.Payload.WatchedDate,
			WatchedAt:           rv.Payload.WatchedAt,
			ProgressSeconds:     rv.Payload.ProgressSeconds,
			ProfileName:         rv.Payload.ProfileName,
			ProviderID:          rv.Payload.ProviderID,
			ReviewReason:        rv.Payload.ReviewReason,
			CandidateTitles:     cands,
			DuplicateSuppressed: rv.Payload.DuplicateSuppressed,
			TombstoneSuppressed: rv.Payload.TombstoneSuppressed,
			CreatedAt:           rv.Record.CreatedAt,
			ResolvedAt:          nullStr(rv.Record.ResolvedAt),
		})
	}
	return dto
}
