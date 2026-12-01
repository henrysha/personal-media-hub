package importers

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	// MaxUploadBytes bounds every import payload to 10 MiB (Design Doc Section 7.3).
	MaxUploadBytes int64 = 10 << 20

	// MaxRows bounds the number of records processed in a single upload.
	MaxRows = 50_000

	// MaxFieldLen bounds individual CSV/JSON text fields to prevent memory abuse.
	MaxFieldLen = 1024

	// Supported canonical import_jobs.format values (matching DB CHECK constraint).
	FormatNetflixCSVBasic = "netflix_csv_basic"
	FormatNetflixCSVGDPR  = "netflix_csv_gdpr"
	FormatGenericJSON     = "generic_json"

	// Canonical watch_events.source values for imported history.
	SourceNetflixCSV  = "netflix_csv"
	SourceGenericJSON = "generic_json"

	// Netflix canonical provider ID seeded in providers table.
	ProviderNetflix = "netflix"

	// import_jobs.status values.
	JobStatusPending             = "pending"
	JobStatusPendingConfirmation = "pending_confirmation"
	JobStatusProcessing          = "processing"
	JobStatusCompleted           = "completed"
	JobStatusFailed              = "failed"

	// import_records.match_status values.
	MatchStatusPending     = "pending"
	MatchStatusMatched     = "matched"
	MatchStatusNeedsReview = "needs_review"
	MatchStatusSkipped     = "skipped"
	MatchStatusFailed      = "failed"

	// DateOrder values for 2-column Netflix CSV.
	DateOrderMDY = "MDY"
	DateOrderDMY = "DMY"
	DateOrderYMD = "YMD"

	// Review reasons persisted in import_records.sanitized_payload_json.
	ReviewReasonUnresolvedTitle   = "unresolved_title"
	ReviewReasonAmbiguousTitle    = "ambiguous_title"
	ReviewReasonUnresolvedEpisode = "unresolved_episode"
	ReviewReasonAmbiguousEpisode  = "ambiguous_episode"
	ReviewReasonUnmappedProfile   = "unmapped_profile"

	// Setting key for stored GDPR profile name -> local profile UUID mappings.
	SettingNetflixProfileMappings = "netflix_profile_mappings"
)

var (
	ErrPayloadTooLarge       = errors.New("import payload exceeds 10 MiB limit")
	ErrTooManyRows           = errors.New("import exceeds maximum allowed row count")
	ErrFieldTooLong          = errors.New("import field exceeds maximum allowed length")
	ErrInvalidFormat         = errors.New("unsupported or unrecognized import format")
	ErrInvalidCSV            = errors.New("invalid CSV input")
	ErrInvalidJSON           = errors.New("invalid JSON input")
	ErrInvalidDate           = errors.New("invalid date value in import")
	ErrInvalidDateOrder      = errors.New("date_order must be MDY, DMY, or YMD")
	ErrTargetProfileRequired = errors.New("target_profile_id is required for this import format")
	ErrProfileNotFound       = errors.New("profile not found")
	ErrJobNotFound           = errors.New("import job not found")
	ErrRecordNotFound        = errors.New("import record not found")
	ErrRecordNotReviewable   = errors.New("import record is no longer awaiting review")
	ErrTitleNotFound         = errors.New("title not found")
	ErrEpisodeNotFound       = errors.New("episode not found")
	ErrEpisodeRequired       = errors.New("select an episode or mark the viewing as non-episodic")
	ErrEpisodeTitleMismatch  = errors.New("episode does not belong to the specified title")
	ErrEmptyImport           = errors.New("import contains no records")
	ErrInvalidAction         = errors.New("invalid confirmation action")
)

// NormalizeFormat maps API aliases (e.g. netflix_2col, netflix_gdpr) to the
// canonical import_jobs.format values. Empty string or "auto" returns "" to
// request format auto-detection.
func NormalizeFormat(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "", nil
	case "netflix_csv_basic", "netflix_2col", "netflix_basic":
		return FormatNetflixCSVBasic, nil
	case "netflix_csv_gdpr", "netflix_gdpr":
		return FormatNetflixCSVGDPR, nil
	case "generic_json", "json":
		return FormatGenericJSON, nil
	default:
		return "", ErrInvalidFormat
	}
}

// NormalizeDateOrder validates and canonicalizes a date_order string.
func NormalizeDateOrder(raw string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case DateOrderMDY:
		return DateOrderMDY, nil
	case DateOrderDMY:
		return DateOrderDMY, nil
	case DateOrderYMD:
		return DateOrderYMD, nil
	default:
		return "", ErrInvalidDateOrder
	}
}

// JobCounts is serialized into import_jobs.counts_json.
type JobCounts struct {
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

// CandidateTitle is a lightweight title candidate stored on ambiguous review records.
type CandidateTitle struct {
	TitleID string `json:"title_id"`
	Title   string `json:"title"`
	Type    string `json:"type"`
}

// RecordPayload is stored as sanitized JSON in import_records.sanitized_payload_json.
// It preserves all structured fields needed to resume a pending_confirmation job
// or resolve a needs_review record without storing raw upload files on disk.
type RecordPayload struct {
	RowNumber           int              `json:"row_number"`
	RawTitle            string           `json:"raw_title"`
	SeriesTitle         string           `json:"series_title,omitempty"`
	SeasonNumber        *int             `json:"season_number,omitempty"`
	EpisodeNumber       *int             `json:"episode_number,omitempty"`
	EpisodeName         string           `json:"episode_name,omitempty"`
	RawDate             string           `json:"raw_date,omitempty"`
	WatchedDate         string           `json:"watched_date,omitempty"`
	WatchedAt           string           `json:"watched_at,omitempty"`
	ProgressSeconds     *int64           `json:"progress_seconds,omitempty"`
	CompletionState     string           `json:"completion_state,omitempty"`
	ProfileName         string           `json:"profile_name,omitempty"`
	ProviderID          string           `json:"provider_id,omitempty"`
	OccurrenceIndex     int              `json:"occurrence_index,omitempty"`
	ExternalEventKey    string           `json:"external_event_key,omitempty"`
	TMDBID              *int64           `json:"tmdb_id,omitempty"`
	MediaType           string           `json:"media_type,omitempty"`
	Watchlist           *bool            `json:"watchlist,omitempty"`
	Favorite            *bool            `json:"favorite,omitempty"`
	Rating              *int64           `json:"rating,omitempty"`
	Notes               string           `json:"notes,omitempty"`
	StatusOverride      string           `json:"status_override,omitempty"`
	ReviewReason        string           `json:"review_reason,omitempty"`
	CandidateTitles     []CandidateTitle `json:"candidate_titles,omitempty"`
	DuplicateSuppressed bool             `json:"duplicate_suppressed,omitempty"`
	TombstoneSuppressed bool             `json:"tombstone_suppressed,omitempty"`
}

// ImportOptions configures a single import execution.
type ImportOptions struct {
	Format              string
	TargetProfileID     string
	DateOrder           string
	IncludeSupplemental bool
	ProfileMappings     map[string]string
}

// RecordResolution resolves or skips a single needs_review import_record.
type RecordResolution struct {
	RecordID    string
	Action      string // "resolve" | "skip"
	ProfileID   string
	TitleID     string
	EpisodeID   string
	NonEpisodic bool
}

func (p RecordPayload) hasEpisodeHint() bool {
	return p.SeasonNumber != nil || p.EpisodeNumber != nil || p.EpisodeName != ""
}

// ConfirmOptions configures POST /api/imports/{id}/confirm.
type ConfirmOptions struct {
	DateOrder       string
	TargetProfileID string
	ProfileMappings map[string]string
	Resolutions     []RecordResolution
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func checkFieldLen(s string) error {
	if len(s) > MaxFieldLen {
		return ErrFieldTooLong
	}
	return nil
}
