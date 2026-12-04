package importers

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

// ProfileAuthorizer checks that profileID exists and is unlocked in the
// caller's session. When nil (e.g. in unit tests), Service verifies existence only.
type ProfileAuthorizer func(ctx context.Context, q *sqlc.Queries, profileID string) error

// ServiceOptions configures the importers Service.
type ServiceOptions struct {
	DB              *db.DB
	Hydrator        *tmdb.SeasonHydrator
	DefaultTimezone string
	DefaultLanguage string
	Now             func() time.Time
}

// Service coordinates bounded streaming parsing, alias/episode matching,
// deduplication, review-queue staging, and confirmation inside BEGIN IMMEDIATE
// SQLite transactions.
type Service struct {
	db              *db.DB
	hydrator        *tmdb.SeasonHydrator
	defaultTimezone string
	defaultLanguage string
	now             func() time.Time
}

// NewService constructs an importers Service.
func NewService(opts ServiceOptions) *Service {
	tz := strings.TrimSpace(opts.DefaultTimezone)
	if tz == "" {
		tz = config.DefaultTimezone
	}
	lang := strings.TrimSpace(opts.DefaultLanguage)
	if lang == "" {
		lang = "en-US"
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		db:              opts.DB,
		hydrator:        opts.Hydrator,
		defaultTimezone: tz,
		defaultLanguage: lang,
		now:             nowFn,
	}
}

// JobDetail is the complete view of an import job with its counts and staged records.
type JobDetail struct {
	Job     sqlc.ImportJob
	Counts  JobCounts
	Records []RecordView
}

// RecordView combines a sqlc.ImportRecord with its decoded RecordPayload.
type RecordView struct {
	Record  sqlc.ImportRecord
	Payload RecordPayload
}

type hydrateTarget struct {
	titleID string
	tmdbID  int64
}

func (s *Service) clock() time.Time {
	return s.now()
}

func (s *Service) resolveLocation(ctx context.Context, q *sqlc.Queries) *time.Location {
	name := ""
	if q != nil {
		if row, err := q.GetSetting(ctx, "timezone"); err == nil {
			var v string
			if json.Unmarshal([]byte(row.ValueJson), &v) == nil {
				name = strings.TrimSpace(v)
			}
		}
	}
	if name == "" {
		name = s.defaultTimezone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

func (s *Service) authorizeProfile(ctx context.Context, q *sqlc.Queries, profileID string, authFn ProfileAuthorizer) error {
	if authFn != nil {
		return authFn(ctx, q, profileID)
	}
	if _, err := q.GetProfile(ctx, profileID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProfileNotFound
		}
		return err
	}
	return nil
}

// RunImport streams and parses r (bounded to MaxUploadBytes), persists an
// import_jobs row and import_records rows inside a BEGIN IMMEDIATE transaction,
// creates deduplicated watch_events for unambiguous matches, and enqueues
// unhydrated TV titles onto SeasonHydrator.
func (s *Service) RunImport(ctx context.Context, r io.Reader, opts ImportOptions, authFn ProfileAuthorizer) (*JobDetail, error) {
	digest := sha256.New()
	return s.runImport(ctx, io.TeeReader(r, digest), opts, authFn, func() string {
		return fmt.Sprintf("%x", digest.Sum(nil))
	})
}

// RunSpooledImport parses a rewound private upload file using the digest computed
// by the upload handler while it streamed the file part to disk.
func (s *Service) RunSpooledImport(ctx context.Context, file *os.File, sourceSHA string, opts ImportOptions, authFn ProfileAuthorizer) (*JobDetail, error) {
	return s.runImport(ctx, file, opts, authFn, func() string { return sourceSHA })
}

func (s *Service) runImport(ctx context.Context, r io.Reader, opts ImportOptions, authFn ProfileAuthorizer, getSHA256 func() string) (*JobDetail, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}

	format, err := NormalizeFormat(opts.Format)
	if err != nil {
		return nil, err
	}
	dateOrder, err := NormalizeDateOrder(opts.DateOrder)
	if err != nil {
		return nil, err
	}

	lr := &limitedImportReader{src: r, max: MaxUploadBytes}
	br := bufio.NewReaderSize(lr, 32*1024)

	if format == "" {
		format, err = detectStreamFormat(br)
		if err != nil {
			return nil, err
		}
	}

	// Resolve household timezone from a read snapshot before parsing timestamps.
	loc := s.resolveLocation(ctx, s.db.ReadQueries())

	var basicRows []BasicCSVRow
	var gdprRows []GDPRCSVRow
	var jsonItems []ValidatedGenericItem

	switch format {
	case FormatNetflixCSVBasic:
		if strings.TrimSpace(opts.TargetProfileID) == "" {
			return nil, ErrTargetProfileRequired
		}
		basicRows, err = ParseNetflixBasicCSV(br)
	case FormatNetflixCSVGDPR:
		gdprRows, err = ParseNetflixGDPRCSV(br, loc)
	case FormatGenericJSON:
		jsonItems, err = ParseGenericJSON(br, loc)
	default:
		return nil, ErrInvalidFormat
	}
	if err != nil {
		return nil, err
	}
	// The parser may stop before the end of the input. Check the remaining
	// bytes against the limit and include them in the digest for direct imports.
	if _, err := io.Copy(io.Discard, lr); err != nil {
		return nil, err
	}
	sourceSHA := getSHA256()

	var detail *JobDetail
	var toHydrate []hydrateTarget

	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		switch format {
		case FormatNetflixCSVBasic:
			detail, toHydrate, err = s.commitBasicCSV(ctx, q, basicRows, sourceSHA, opts.TargetProfileID, dateOrder, authFn)
		case FormatNetflixCSVGDPR:
			detail, toHydrate, err = s.commitGDPRCSV(ctx, q, gdprRows, sourceSHA, opts, authFn)
		case FormatGenericJSON:
			detail, toHydrate, err = s.commitGenericJSON(ctx, q, jsonItems, sourceSHA, opts, authFn)
		}
		return err
	})
	if err != nil {
		return nil, err
	}

	s.enqueueHydration(toHydrate)
	return detail, nil
}

func (s *Service) commitBasicCSV(
	ctx context.Context,
	q *sqlc.Queries,
	rows []BasicCSVRow,
	sourceSHA string,
	targetProfileID string,
	explicitDateOrder string,
	authFn ProfileAuthorizer,
) (*JobDetail, []hydrateTarget, error) {
	if err := s.authorizeProfile(ctx, q, targetProfileID, authFn); err != nil {
		return nil, nil, err
	}

	dates := make([]ParsedShortDate, len(rows))
	for i, row := range rows {
		dates[i] = row.Date
	}

	resolvedOrder := explicitDateOrder
	var ambiguousSamples []string
	if resolvedOrder != "" {
		// Validate that every row resolves under the caller's explicit date_order.
		for _, row := range rows {
			if _, err := row.Date.Resolve(resolvedOrder); err != nil {
				return nil, nil, fmt.Errorf("row %d: %w", row.RowNumber, err)
			}
		}
	} else {
		var err error
		resolvedOrder, ambiguousSamples, err = InferDateOrder(dates)
		if err != nil {
			return nil, nil, err
		}
	}

	nowStr := s.clock().UTC().Format(time.RFC3339)
	jobID := uuid.NewString()

	// Ambiguous date order -> pause at pending_confirmation and stage rows cleanly.
	if resolvedOrder == "" {
		counts := JobCounts{
			TotalRows:            len(rows),
			AmbiguousDateSamples: ambiguousSamples,
		}
		countsJSON, _ := json.Marshal(counts)
		job, err := q.CreateImportJob(ctx, sqlc.CreateImportJobParams{
			ID:           jobID,
			ProfileID:    sql.NullString{String: targetProfileID, Valid: true},
			Format:       FormatNetflixCSVBasic,
			SourceSha256: sourceSHA,
			DateOrder:    sql.NullString{},
			Status:       JobStatusPendingConfirmation,
			CountsJson:   string(countsJSON),
			ErrorMessage: sql.NullString{},
			CreatedAt:    nowStr,
			CompletedAt:  sql.NullString{},
		})
		if err != nil {
			return nil, nil, fmt.Errorf("create import job: %w", err)
		}

		recViews := make([]RecordView, 0, len(rows))
		for _, row := range rows {
			payload := RecordPayload{
				RowNumber:       row.RowNumber,
				RawTitle:        row.RawTitle,
				RawDate:         row.RawDate,
				ProviderID:      ProviderNetflix,
				CompletionState: "completed",
			}
			payloadBytes, _ := json.Marshal(payload)
			rec, err := q.CreateImportRecord(ctx, sqlc.CreateImportRecordParams{
				ID:                   uuid.NewString(),
				ImportJobID:          sql.NullString{String: jobID, Valid: true},
				TargetProfileID:      sql.NullString{String: targetProfileID, Valid: true},
				SourceKey:            fmt.Sprintf("row:%d", row.RowNumber),
				SanitizedPayloadJson: string(payloadBytes),
				PayloadSha256:        sha256Hex(string(payloadBytes)),
				MatchStatus:          MatchStatusPending,
				MatchedTitleID:       sql.NullString{},
				MatchedEpisodeID:     sql.NullString{},
				CreatedAt:            nowStr,
				ResolvedAt:           sql.NullString{},
			})
			if err != nil {
				return nil, nil, fmt.Errorf("stage import record row %d: %w", row.RowNumber, err)
			}
			recViews = append(recViews, RecordView{Record: rec, Payload: payload})
		}

		return &JobDetail{
			Job:     job,
			Counts:  counts,
			Records: recViews,
		}, nil, nil
	}

	// Date order is resolved -> process immediately.
	aliasRows, err := q.ListAllMediaTitleAliases(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("load aliases: %w", err)
	}
	aliasIdx := BuildAliasIndex(aliasRows)
	hasNetflixProvider := providerExists(ctx, q, ProviderNetflix)
	epCache := make(map[string][]sqlc.Episode)
	var hydrateList []hydrateTarget
	hydrateSeen := make(map[string]struct{})

	counts := JobCounts{TotalRows: len(rows)}
	countsJSON, _ := json.Marshal(counts)
	job, err := q.CreateImportJob(ctx, sqlc.CreateImportJobParams{
		ID:           jobID,
		ProfileID:    sql.NullString{String: targetProfileID, Valid: true},
		Format:       FormatNetflixCSVBasic,
		SourceSha256: sourceSHA,
		DateOrder:    sql.NullString{String: resolvedOrder, Valid: true},
		Status:       JobStatusProcessing,
		CountsJson:   string(countsJSON),
		ErrorMessage: sql.NullString{},
		CreatedAt:    nowStr,
		CompletedAt:  sql.NullString{},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create import job: %w", err)
	}

	occCounts := make(map[string]int, len(rows))
	recViews := make([]RecordView, 0, len(rows))

	for _, row := range rows {
		watchedDate, err := row.Date.Resolve(resolvedOrder)
		if err != nil {
			return nil, nil, fmt.Errorf("row %d: %w", row.RowNumber, err)
		}
		normTitle := db.NormalizeAlias(row.RawTitle)
		occKey := targetProfileID + "|" + watchedDate + "|" + normTitle
		occIdx := occCounts[occKey]
		occCounts[occKey] = occIdx + 1

		extKey := buildNetflixBasicKey(watchedDate, normTitle, occIdx)
		parsed := ParseNetflixTitle(row.RawTitle, aliasIdx)

		payload := RecordPayload{
			RowNumber:        row.RowNumber,
			RawTitle:         row.RawTitle,
			SeriesTitle:      parsed.SeriesTitle,
			SeasonNumber:     parsed.SeasonNumber,
			EpisodeNumber:    parsed.EpisodeNumber,
			EpisodeName:      parsed.EpisodeName,
			RawDate:          row.RawDate,
			WatchedDate:      watchedDate,
			CompletionState:  "completed",
			ProviderID:       ProviderNetflix,
			OccurrenceIndex:  occIdx,
			ExternalEventKey: extKey,
		}

		recID := uuid.NewString()
		matchStatus, matchedTitleID, matchedEpID, resolvedAt, err := s.matchRecord(
			ctx, q, FormatNetflixCSVBasic, targetProfileID, hasNetflixProvider, ProviderNetflix,
			parsed, &payload, epCache, &counts, &hydrateList, hydrateSeen, nowStr,
		)
		if err != nil {
			return nil, nil, err
		}

		payloadBytes, _ := json.Marshal(payload)
		rec, err := q.CreateImportRecord(ctx, sqlc.CreateImportRecordParams{
			ID:                   recID,
			ImportJobID:          sql.NullString{String: jobID, Valid: true},
			TargetProfileID:      sql.NullString{String: targetProfileID, Valid: true},
			SourceKey:            extKey,
			SanitizedPayloadJson: string(payloadBytes),
			PayloadSha256:        sha256Hex(string(payloadBytes)),
			MatchStatus:          matchStatus,
			MatchedTitleID:       matchedTitleID,
			MatchedEpisodeID:     matchedEpID,
			CreatedAt:            nowStr,
			ResolvedAt:           resolvedAt,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("create import record row %d: %w", row.RowNumber, err)
		}

		// Link the created watch_event (if any) after import_record exists for FK integrity.
		if matchStatus == MatchStatusMatched && !payload.DuplicateSuppressed && !payload.TombstoneSuppressed {
			if err := s.insertMatchedWatchEvent(ctx, q, rec.ID, targetProfileID, matchedTitleID.String, matchedEpID, hasNetflixProvider, ProviderNetflix, SourceNetflixCSV, payload, nowStr); err != nil {
				return nil, nil, err
			}
			counts.ImportedEvents++
		}

		recViews = append(recViews, RecordView{Record: rec, Payload: payload})
	}

	countsJSON, _ = json.Marshal(counts)
	job, err = q.UpdateImportJob(ctx, sqlc.UpdateImportJobParams{
		DateOrder:    sql.NullString{String: resolvedOrder, Valid: true},
		Status:       JobStatusCompleted,
		CountsJson:   string(countsJSON),
		ErrorMessage: sql.NullString{},
		CompletedAt:  sql.NullString{String: nowStr, Valid: true},
		ID:           jobID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("complete import job: %w", err)
	}

	return &JobDetail{
		Job:     job,
		Counts:  counts,
		Records: recViews,
	}, hydrateList, nil
}

func (s *Service) commitGDPRCSV(
	ctx context.Context,
	q *sqlc.Queries,
	rows []GDPRCSVRow,
	sourceSHA string,
	opts ImportOptions,
	authFn ProfileAuthorizer,
) (*JobDetail, []hydrateTarget, error) {
	// Merge stored netflix_profile_mappings setting with request-supplied mappings.
	mergedMappings := loadStoredProfileMappings(ctx, q)
	for k, v := range opts.ProfileMappings {
		kTrim := strings.TrimSpace(k)
		vTrim := strings.TrimSpace(v)
		if kTrim != "" && vTrim != "" {
			mergedMappings[kTrim] = vTrim
		}
	}

	// Authorize explicit target_profile_id (if supplied) and every explicitly mapped profile.
	authorized := make(map[string]struct{})
	checkAuth := func(pid string) error {
		if pid == "" {
			return nil
		}
		if _, ok := authorized[pid]; ok {
			return nil
		}
		if err := s.authorizeProfile(ctx, q, pid, authFn); err != nil {
			return err
		}
		authorized[pid] = struct{}{}
		return nil
	}
	if opts.TargetProfileID != "" {
		if err := checkAuth(opts.TargetProfileID); err != nil {
			return nil, nil, err
		}
	}
	for _, pid := range opts.ProfileMappings {
		if err := checkAuth(strings.TrimSpace(pid)); err != nil {
			return nil, nil, err
		}
	}

	// Pre-authorize any stored-mapping target profiles referenced by this file.
	for _, row := range rows {
		if !opts.IncludeSupplemental && row.SupplementalVideoType != "" {
			continue
		}
		if pid := lookupProfileMapping(mergedMappings, row.ProfileName); pid != "" {
			if err := checkAuth(pid); err != nil {
				return nil, nil, err
			}
		}
	}

	aliasRows, err := q.ListAllMediaTitleAliases(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("load aliases: %w", err)
	}
	aliasIdx := BuildAliasIndex(aliasRows)
	hasNetflixProvider := providerExists(ctx, q, ProviderNetflix)
	epCache := make(map[string][]sqlc.Episode)
	var hydrateList []hydrateTarget
	hydrateSeen := make(map[string]struct{})

	nowStr := s.clock().UTC().Format(time.RFC3339)
	jobID := uuid.NewString()
	counts := JobCounts{TotalRows: len(rows)}
	countsJSON, _ := json.Marshal(counts)

	var jobProfileID sql.NullString
	if opts.TargetProfileID != "" {
		jobProfileID = sql.NullString{String: opts.TargetProfileID, Valid: true}
	}

	job, err := q.CreateImportJob(ctx, sqlc.CreateImportJobParams{
		ID:           jobID,
		ProfileID:    jobProfileID,
		Format:       FormatNetflixCSVGDPR,
		SourceSha256: sourceSHA,
		DateOrder:    sql.NullString{String: DateOrderYMD, Valid: true},
		Status:       JobStatusProcessing,
		CountsJson:   string(countsJSON),
		ErrorMessage: sql.NullString{},
		CreatedAt:    nowStr,
		CompletedAt:  sql.NullString{},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create import job: %w", err)
	}

	recViews := make([]RecordView, 0, len(rows))
	for _, row := range rows {
		if !opts.IncludeSupplemental && row.SupplementalVideoType != "" {
			counts.SkippedSupplemental++
			continue
		}

		extKey := buildNetflixGDPRKey(row.ProfileName, row.WatchedAtUTC, row.RawTitle)
		parsed := ParseNetflixTitle(row.RawTitle, aliasIdx)
		mappedProfileID := lookupProfileMapping(mergedMappings, row.ProfileName)

		payload := RecordPayload{
			RowNumber:        row.RowNumber,
			RawTitle:         row.RawTitle,
			SeriesTitle:      parsed.SeriesTitle,
			SeasonNumber:     parsed.SeasonNumber,
			EpisodeNumber:    parsed.EpisodeNumber,
			EpisodeName:      parsed.EpisodeName,
			WatchedDate:      row.WatchedDate,
			WatchedAt:        row.WatchedAtUTC,
			ProgressSeconds:  row.ProgressSeconds,
			CompletionState:  "in_progress",
			ProfileName:      row.ProfileName,
			ProviderID:       ProviderNetflix,
			ExternalEventKey: extKey,
		}

		recID := uuid.NewString()
		var matchStatus string
		var matchedTitleID, matchedEpID, resolvedAt sql.NullString

		if mappedProfileID == "" {
			// Hold unmapped shared-profile rows cleanly in import_records; never guess!
			payload.ReviewReason = ReviewReasonUnmappedProfile
			if len(parsed.Matches) == 1 {
				target := parsed.Matches[0]
				matchedTitleID = sql.NullString{String: target.TitleID, Valid: true}
				if !target.EpisodesHydrated {
					queueTitleHydration(target, &hydrateList, hydrateSeen)
				}
			} else if len(parsed.Matches) > 1 {
				payload.CandidateTitles = toCandidateTitles(parsed.Matches)
			}
			matchStatus = MatchStatusNeedsReview
			counts.NeedsReview++
		} else {
			matchStatus, matchedTitleID, matchedEpID, resolvedAt, err = s.matchRecord(
				ctx, q, FormatNetflixCSVGDPR, mappedProfileID, hasNetflixProvider, ProviderNetflix,
				parsed, &payload, epCache, &counts, &hydrateList, hydrateSeen, nowStr,
			)
			if err != nil {
				return nil, nil, err
			}
		}

		payloadBytes, _ := json.Marshal(payload)
		rec, err := q.CreateImportRecord(ctx, sqlc.CreateImportRecordParams{
			ID:                   recID,
			ImportJobID:          sql.NullString{String: jobID, Valid: true},
			TargetProfileID:      sql.NullString{String: mappedProfileID, Valid: mappedProfileID != ""},
			SourceKey:            extKey,
			SanitizedPayloadJson: string(payloadBytes),
			PayloadSha256:        sha256Hex(string(payloadBytes)),
			MatchStatus:          matchStatus,
			MatchedTitleID:       matchedTitleID,
			MatchedEpisodeID:     matchedEpID,
			CreatedAt:            nowStr,
			ResolvedAt:           resolvedAt,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("create import record row %d: %w", row.RowNumber, err)
		}

		if mappedProfileID != "" && matchStatus == MatchStatusMatched && !payload.DuplicateSuppressed && !payload.TombstoneSuppressed {
			if err := s.insertMatchedWatchEvent(ctx, q, rec.ID, mappedProfileID, matchedTitleID.String, matchedEpID, hasNetflixProvider, ProviderNetflix, SourceNetflixCSV, payload, nowStr); err != nil {
				return nil, nil, err
			}
			counts.ImportedEvents++
		}

		recViews = append(recViews, RecordView{Record: rec, Payload: payload})
	}

	countsJSON, _ = json.Marshal(counts)
	job, err = q.UpdateImportJob(ctx, sqlc.UpdateImportJobParams{
		DateOrder:    sql.NullString{String: DateOrderYMD, Valid: true},
		Status:       JobStatusCompleted,
		CountsJson:   string(countsJSON),
		ErrorMessage: sql.NullString{},
		CompletedAt:  sql.NullString{String: nowStr, Valid: true},
		ID:           jobID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("complete import job: %w", err)
	}

	return &JobDetail{
		Job:     job,
		Counts:  counts,
		Records: recViews,
	}, hydrateList, nil
}

func (s *Service) commitGenericJSON(
	ctx context.Context,
	q *sqlc.Queries,
	items []ValidatedGenericItem,
	sourceSHA string,
	opts ImportOptions,
	authFn ProfileAuthorizer,
) (*JobDetail, []hydrateTarget, error) {
	authorized := make(map[string]struct{})
	checkAuth := func(pid string) error {
		if pid == "" {
			return nil
		}
		if _, ok := authorized[pid]; ok {
			return nil
		}
		if err := s.authorizeProfile(ctx, q, pid, authFn); err != nil {
			return err
		}
		authorized[pid] = struct{}{}
		return nil
	}

	if opts.TargetProfileID != "" {
		if err := checkAuth(opts.TargetProfileID); err != nil {
			return nil, nil, err
		}
	}
	for _, it := range items {
		pid := it.ProfileID
		if pid == "" {
			pid = opts.TargetProfileID
		}
		if pid != "" {
			if err := checkAuth(pid); err != nil {
				return nil, nil, err
			}
		}
	}

	aliasRows, err := q.ListAllMediaTitleAliases(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("load aliases: %w", err)
	}
	aliasIdx := BuildAliasIndex(aliasRows)
	providerCache := make(map[string]bool)
	epCache := make(map[string][]sqlc.Episode)
	var hydrateList []hydrateTarget
	hydrateSeen := make(map[string]struct{})

	nowStr := s.clock().UTC().Format(time.RFC3339)
	jobID := uuid.NewString()
	counts := JobCounts{TotalRows: len(items)}
	countsJSON, _ := json.Marshal(counts)

	var jobProfileID sql.NullString
	if opts.TargetProfileID != "" {
		jobProfileID = sql.NullString{String: opts.TargetProfileID, Valid: true}
	}

	job, err := q.CreateImportJob(ctx, sqlc.CreateImportJobParams{
		ID:           jobID,
		ProfileID:    jobProfileID,
		Format:       FormatGenericJSON,
		SourceSha256: sourceSHA,
		DateOrder:    sql.NullString{String: DateOrderYMD, Valid: true},
		Status:       JobStatusProcessing,
		CountsJson:   string(countsJSON),
		ErrorMessage: sql.NullString{},
		CreatedAt:    nowStr,
		CompletedAt:  sql.NullString{},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create import job: %w", err)
	}

	occCounts := make(map[string]int, len(items))
	recViews := make([]RecordView, 0, len(items))

	for _, it := range items {
		profileID := it.ProfileID
		if profileID == "" {
			profileID = opts.TargetProfileID
		}

		// Resolve title via TitleID -> TMDBID -> AliasIndex.
		var parsed ParsedTitle
		parsed.RawTitle = it.Title
		parsed.SeriesTitle = it.Title
		parsed.SeasonNumber = it.SeasonNumber
		parsed.EpisodeNumber = it.EpisodeNumber
		parsed.EpisodeName = it.EpisodeTitle

		if it.TitleID != "" {
			mt, getErr := q.GetMediaTitle(ctx, it.TitleID)
			if getErr == nil {
				parsed.Matches = []AliasTarget{mediaTitleToAliasTarget(mt)}
				if parsed.RawTitle == "" {
					parsed.RawTitle = mt.Title
					parsed.SeriesTitle = mt.Title
				}
			} else if !errors.Is(getErr, sql.ErrNoRows) {
				return nil, nil, fmt.Errorf("lookup title_id %s: %w", it.TitleID, getErr)
			}
		} else if it.TMDBID != nil {
			var hits []AliasTarget
			typesToCheck := []string{"movie", "tv"}
			if it.Type != "" {
				typesToCheck = []string{it.Type}
			}
			for _, mtType := range typesToCheck {
				mt, getErr := q.GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
					Type:   mtType,
					TmdbID: sql.NullInt64{Int64: *it.TMDBID, Valid: true},
				})
				if getErr == nil {
					hits = append(hits, mediaTitleToAliasTarget(mt))
				} else if !errors.Is(getErr, sql.ErrNoRows) {
					return nil, nil, fmt.Errorf("lookup tmdb_id %d: %w", *it.TMDBID, getErr)
				}
			}
			parsed.Matches = hits
		} else if it.Title != "" {
			parsed = ParseNetflixTitle(it.Title, aliasIdx)
			if it.SeasonNumber != nil {
				parsed.SeasonNumber = it.SeasonNumber
			}
			if it.EpisodeNumber != nil {
				parsed.EpisodeNumber = it.EpisodeNumber
			}
			if it.EpisodeTitle != "" {
				parsed.EpisodeName = it.EpisodeTitle
			}
		}

		extKey := it.ExternalEventKey
		if extKey == "" {
			titleKey := it.TitleID
			if titleKey == "" && it.TMDBID != nil {
				titleKey = fmt.Sprintf("tmdb:%s:%d", it.Type, *it.TMDBID)
			}
			if titleKey == "" {
				titleKey = db.NormalizeAlias(it.Title)
			}
			epKey := fmt.Sprintf("s%v-e%v-%s", intPtrVal(parsed.SeasonNumber), intPtrVal(parsed.EpisodeNumber), db.NormalizeAlias(parsed.EpisodeName))
			whenKey := it.WatchedAt
			if whenKey == "" {
				whenKey = it.WatchedDate
			}
			occBase := profileID + "|" + titleKey + "|" + epKey + "|" + whenKey
			occIdx := occCounts[occBase]
			occCounts[occBase] = occIdx + 1
			extKey = sha256Hex(fmt.Sprintf("generic_json|%s|%d", occBase, occIdx))
		}

		payload := RecordPayload{
			RowNumber:        it.RowNumber,
			RawTitle:         parsed.RawTitle,
			SeriesTitle:      parsed.SeriesTitle,
			SeasonNumber:     parsed.SeasonNumber,
			EpisodeNumber:    parsed.EpisodeNumber,
			EpisodeName:      parsed.EpisodeName,
			WatchedDate:      it.WatchedDate,
			WatchedAt:        it.WatchedAt,
			ProgressSeconds:  it.ProgressSeconds,
			CompletionState:  it.CompletionState,
			ProviderID:       it.ProviderID,
			ExternalEventKey: extKey,
			TMDBID:           it.TMDBID,
			MediaType:        it.Type,
			Watchlist:        it.Watchlist,
			Favorite:         it.Favorite,
			Rating:           it.Rating,
			Notes:            it.Notes,
			StatusOverride:   it.StatusOverride,
		}

		hasProv := false
		if it.ProviderID != "" {
			v, ok := providerCache[it.ProviderID]
			if !ok {
				v = providerExists(ctx, q, it.ProviderID)
				providerCache[it.ProviderID] = v
			}
			hasProv = v
		}

		recID := uuid.NewString()
		var matchStatus string
		var matchedTitleID, matchedEpID, resolvedAt sql.NullString

		if profileID == "" {
			payload.ReviewReason = ReviewReasonUnmappedProfile
			if len(parsed.Matches) == 1 {
				target := parsed.Matches[0]
				matchedTitleID = sql.NullString{String: target.TitleID, Valid: true}
				if !target.EpisodesHydrated {
					queueTitleHydration(target, &hydrateList, hydrateSeen)
				}
			} else if len(parsed.Matches) > 1 {
				payload.CandidateTitles = toCandidateTitles(parsed.Matches)
			}
			matchStatus = MatchStatusNeedsReview
			counts.NeedsReview++
		} else {
			matchStatus, matchedTitleID, matchedEpID, resolvedAt, err = s.matchRecord(
				ctx, q, FormatGenericJSON, profileID, hasProv, it.ProviderID,
				parsed, &payload, epCache, &counts, &hydrateList, hydrateSeen, nowStr,
			)
			if err != nil {
				return nil, nil, err
			}
		}

		payloadBytes, _ := json.Marshal(payload)
		rec, err := q.CreateImportRecord(ctx, sqlc.CreateImportRecordParams{
			ID:                   recID,
			ImportJobID:          sql.NullString{String: jobID, Valid: true},
			TargetProfileID:      sql.NullString{String: profileID, Valid: profileID != ""},
			SourceKey:            extKey,
			SanitizedPayloadJson: string(payloadBytes),
			PayloadSha256:        sha256Hex(string(payloadBytes)),
			MatchStatus:          matchStatus,
			MatchedTitleID:       matchedTitleID,
			MatchedEpisodeID:     matchedEpID,
			CreatedAt:            nowStr,
			ResolvedAt:           resolvedAt,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("create import record item %d: %w", it.RowNumber, err)
		}

		if profileID != "" && matchStatus == MatchStatusMatched {
			if payload.WatchedDate != "" && !payload.DuplicateSuppressed && !payload.TombstoneSuppressed {
				if err := s.insertMatchedWatchEvent(ctx, q, rec.ID, profileID, matchedTitleID.String, matchedEpID, hasProv, it.ProviderID, SourceGenericJSON, payload, nowStr); err != nil {
					return nil, nil, err
				}
				counts.ImportedEvents++
			}
			if err := applyGenericLibraryFields(ctx, q, profileID, matchedTitleID.String, payload, nowStr); err != nil {
				return nil, nil, err
			}
		}

		recViews = append(recViews, RecordView{Record: rec, Payload: payload})
	}

	countsJSON, _ = json.Marshal(counts)
	job, err = q.UpdateImportJob(ctx, sqlc.UpdateImportJobParams{
		DateOrder:    sql.NullString{String: DateOrderYMD, Valid: true},
		Status:       JobStatusCompleted,
		CountsJson:   string(countsJSON),
		ErrorMessage: sql.NullString{},
		CompletedAt:  sql.NullString{String: nowStr, Valid: true},
		ID:           jobID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("complete import job: %w", err)
	}

	return &JobDetail{
		Job:     job,
		Counts:  counts,
		Records: recViews,
	}, hydrateList, nil
}

// ConfirmImport confirms date_order for a pending_confirmation job and/or
// resolves/skips needs_review import_records inside a BEGIN IMMEDIATE transaction.
func (s *Service) ConfirmImport(ctx context.Context, jobID string, opts ConfirmOptions, authFn ProfileAuthorizer) (*JobDetail, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	dateOrder, err := NormalizeDateOrder(opts.DateOrder)
	if err != nil {
		return nil, err
	}

	var detail *JobDetail
	var toHydrate []hydrateTarget

	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		job, err := q.GetImportJob(ctx, jobID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrJobNotFound
			}
			return err
		}

		authorized := make(map[string]struct{})
		checkAuth := func(pid string) error {
			if pid == "" {
				return nil
			}
			if _, ok := authorized[pid]; ok {
				return nil
			}
			if err := s.authorizeProfile(ctx, q, pid, authFn); err != nil {
				return err
			}
			authorized[pid] = struct{}{}
			return nil
		}

		// Authorize the job's owning profile and any already-bound record profiles.
		if job.ProfileID.Valid && job.ProfileID.String != "" {
			if err := checkAuth(job.ProfileID.String); err != nil {
				return err
			}
		}
		records, err := q.ListImportRecordsByJob(ctx, sql.NullString{String: job.ID, Valid: true})
		if err != nil {
			return fmt.Errorf("list import records: %w", err)
		}
		for _, rec := range records {
			if rec.TargetProfileID.Valid && rec.TargetProfileID.String != "" {
				if err := checkAuth(rec.TargetProfileID.String); err != nil {
					return err
				}
			}
		}

		// Authorize any newly supplied target profiles.
		if opts.TargetProfileID != "" {
			if err := checkAuth(opts.TargetProfileID); err != nil {
				return err
			}
		}
		for _, pid := range opts.ProfileMappings {
			if err := checkAuth(strings.TrimSpace(pid)); err != nil {
				return err
			}
		}
		for _, res := range opts.Resolutions {
			if res.ProfileID != "" {
				if err := checkAuth(strings.TrimSpace(res.ProfileID)); err != nil {
					return err
				}
			}
		}

		var counts JobCounts
		_ = json.Unmarshal([]byte(job.CountsJson), &counts)
		nowStr := s.clock().UTC().Format(time.RFC3339)

		aliasRows, err := q.ListAllMediaTitleAliases(ctx)
		if err != nil {
			return fmt.Errorf("load aliases: %w", err)
		}
		aliasIdx := BuildAliasIndex(aliasRows)
		epCache := make(map[string][]sqlc.Episode)
		hydrateSeen := make(map[string]struct{})

		// Phase 1: Resume pending_confirmation 2-column Netflix CSV job.
		if job.Status == JobStatusPendingConfirmation {
			if dateOrder == "" {
				return fmt.Errorf("%w: date_order (MDY or DMY) is required to confirm this import", ErrInvalidDateOrder)
			}
			targetProfileID := strings.TrimSpace(opts.TargetProfileID)
			if targetProfileID == "" && job.ProfileID.Valid {
				targetProfileID = job.ProfileID.String
			}
			if targetProfileID == "" {
				return ErrTargetProfileRequired
			}
			if err := checkAuth(targetProfileID); err != nil {
				return err
			}

			hasNetflixProvider := providerExists(ctx, q, ProviderNetflix)
			occCounts := make(map[string]int, len(records))
			counts = JobCounts{TotalRows: len(records)}

			for i, rec := range records {
				var payload RecordPayload
				_ = json.Unmarshal([]byte(rec.SanitizedPayloadJson), &payload)

				parsedDate, err := ParseShortDate(payload.RawDate)
				if err != nil {
					return fmt.Errorf("row %d: %w", payload.RowNumber, err)
				}
				watchedDate, err := parsedDate.Resolve(dateOrder)
				if err != nil {
					return fmt.Errorf("row %d: %w", payload.RowNumber, err)
				}

				normTitle := db.NormalizeAlias(payload.RawTitle)
				occKey := targetProfileID + "|" + watchedDate + "|" + normTitle
				occIdx := occCounts[occKey]
				occCounts[occKey] = occIdx + 1

				extKey := buildNetflixBasicKey(watchedDate, normTitle, occIdx)
				parsed := ParseNetflixTitle(payload.RawTitle, aliasIdx)

				payload.SeriesTitle = parsed.SeriesTitle
				payload.SeasonNumber = parsed.SeasonNumber
				payload.EpisodeNumber = parsed.EpisodeNumber
				payload.EpisodeName = parsed.EpisodeName
				payload.WatchedDate = watchedDate
				payload.OccurrenceIndex = occIdx
				payload.ExternalEventKey = extKey
				payload.ProviderID = ProviderNetflix
				payload.CompletionState = "completed"

				matchStatus, matchedTitleID, matchedEpID, resolvedAt, err := s.matchRecord(
					ctx, q, job.Format, targetProfileID, hasNetflixProvider, ProviderNetflix,
					parsed, &payload, epCache, &counts, &toHydrate, hydrateSeen, nowStr,
				)
				if err != nil {
					return err
				}

				payloadBytes, _ := json.Marshal(payload)
				updatedRec, err := q.UpdateImportRecord(ctx, sqlc.UpdateImportRecordParams{
					TargetProfileID:      sql.NullString{String: targetProfileID, Valid: true},
					SourceKey:            extKey,
					SanitizedPayloadJson: string(payloadBytes),
					MatchStatus:          matchStatus,
					MatchedTitleID:       matchedTitleID,
					MatchedEpisodeID:     matchedEpID,
					ResolvedAt:           resolvedAt,
					ID:                   rec.ID,
				})
				if err != nil {
					return fmt.Errorf("update import record %s: %w", rec.ID, err)
				}
				records[i] = updatedRec

				if matchStatus == MatchStatusMatched && !payload.DuplicateSuppressed && !payload.TombstoneSuppressed {
					if err := s.insertMatchedWatchEvent(ctx, q, updatedRec.ID, targetProfileID, matchedTitleID.String, matchedEpID, hasNetflixProvider, ProviderNetflix, SourceNetflixCSV, payload, nowStr); err != nil {
						return err
					}
					counts.ImportedEvents++
				}
			}

			countsJSON, _ := json.Marshal(counts)
			job, err = q.UpdateImportJob(ctx, sqlc.UpdateImportJobParams{
				DateOrder:    sql.NullString{String: dateOrder, Valid: true},
				Status:       JobStatusCompleted,
				CountsJson:   string(countsJSON),
				ErrorMessage: sql.NullString{},
				CompletedAt:  sql.NullString{String: nowStr, Valid: true},
				ID:           job.ID,
			})
			if err != nil {
				return fmt.Errorf("update confirmed import job: %w", err)
			}
		}

		// Phase 2: Bulk profile_mappings resolution for unmapped GDPR records.
		if len(opts.ProfileMappings) > 0 {
			source := sourceForFormat(job.Format)
			hasNetflixProvider := providerExists(ctx, q, ProviderNetflix)
			for i, rec := range records {
				if rec.MatchStatus != MatchStatusNeedsReview || rec.TargetProfileID.Valid {
					continue
				}
				var payload RecordPayload
				_ = json.Unmarshal([]byte(rec.SanitizedPayloadJson), &payload)
				if payload.ProfileName == "" {
					continue
				}
				mappedPID := lookupProfileMapping(opts.ProfileMappings, payload.ProfileName)
				if mappedPID == "" {
					continue
				}
				parsed := ParseNetflixTitle(payload.RawTitle, aliasIdx)
				payload.SeriesTitle = parsed.SeriesTitle
				payload.SeasonNumber = parsed.SeasonNumber
				payload.EpisodeNumber = parsed.EpisodeNumber
				payload.EpisodeName = parsed.EpisodeName
				payload.ReviewReason = ""
				var dummyCounts JobCounts
				matchStatus, matchedTitleID, matchedEpID, resolvedAt, err := s.matchRecord(
					ctx, q, job.Format, mappedPID, hasNetflixProvider, payload.ProviderID,
					parsed, &payload, epCache, &dummyCounts, &toHydrate, hydrateSeen, nowStr,
				)
				if err != nil {
					return err
				}
				payloadBytes, _ := json.Marshal(payload)
				updatedRec, err := q.UpdateImportRecord(ctx, sqlc.UpdateImportRecordParams{
					TargetProfileID:      sql.NullString{String: mappedPID, Valid: true},
					SourceKey:            rec.SourceKey,
					SanitizedPayloadJson: string(payloadBytes),
					MatchStatus:          matchStatus,
					MatchedTitleID:       matchedTitleID,
					MatchedEpisodeID:     matchedEpID,
					ResolvedAt:           resolvedAt,
					ID:                   rec.ID,
				})
				if err != nil {
					return fmt.Errorf("update mapped import record %s: %w", rec.ID, err)
				}
				records[i] = updatedRec
				if matchStatus == MatchStatusMatched && !payload.DuplicateSuppressed && !payload.TombstoneSuppressed {
					if err := s.insertMatchedWatchEvent(ctx, q, updatedRec.ID, mappedPID, matchedTitleID.String, matchedEpID, hasNetflixProvider, payload.ProviderID, source, payload, nowStr); err != nil {
						return err
					}
					counts.ImportedEvents++
				}
			}
		}

		// Phase 3: Individual record resolutions (resolve or skip).
		if len(opts.Resolutions) > 0 {
			recByID := make(map[string]int, len(records))
			for i, r := range records {
				recByID[r.ID] = i
			}
			source := sourceForFormat(job.Format)
			providerCache := make(map[string]bool)

			for _, res := range opts.Resolutions {
				idx, ok := recByID[res.RecordID]
				if !ok {
					return fmt.Errorf("%w: %s", ErrRecordNotFound, res.RecordID)
				}
				rec := records[idx]
				if rec.MatchStatus != MatchStatusNeedsReview {
					return fmt.Errorf("%w: %s", ErrRecordNotReviewable, rec.ID)
				}
				var payload RecordPayload
				_ = json.Unmarshal([]byte(rec.SanitizedPayloadJson), &payload)

				action := strings.ToLower(strings.TrimSpace(res.Action))
				if action == "" {
					action = "resolve"
				}

				switch action {
				case "skip":
					payload.ReviewReason = ""
					payloadBytes, _ := json.Marshal(payload)
					updatedRec, err := q.UpdateImportRecord(ctx, sqlc.UpdateImportRecordParams{
						TargetProfileID:      rec.TargetProfileID,
						SourceKey:            rec.SourceKey,
						SanitizedPayloadJson: string(payloadBytes),
						MatchStatus:          MatchStatusSkipped,
						MatchedTitleID:       rec.MatchedTitleID,
						MatchedEpisodeID:     rec.MatchedEpisodeID,
						ResolvedAt:           sql.NullString{String: nowStr, Valid: true},
						ID:                   rec.ID,
					})
					if err != nil {
						return fmt.Errorf("skip import record %s: %w", rec.ID, err)
					}
					records[idx] = updatedRec

				case "resolve":
					profileID := strings.TrimSpace(res.ProfileID)
					if profileID == "" && rec.TargetProfileID.Valid {
						profileID = rec.TargetProfileID.String
					}
					if profileID == "" && job.ProfileID.Valid {
						profileID = job.ProfileID.String
					}
					if profileID == "" {
						return ErrTargetProfileRequired
					}
					if err := checkAuth(profileID); err != nil {
						return err
					}

					titleID := strings.TrimSpace(res.TitleID)
					if titleID == "" && rec.MatchedTitleID.Valid {
						titleID = rec.MatchedTitleID.String
					}
					if titleID == "" {
						return ErrTitleNotFound
					}
					mt, err := q.GetMediaTitle(ctx, titleID)
					if err != nil {
						if errors.Is(err, sql.ErrNoRows) {
							return ErrTitleNotFound
						}
						return err
					}

					epID := strings.TrimSpace(res.EpisodeID)
					if res.NonEpisodic && epID != "" {
						return fmt.Errorf("%w: select either an episode or a non-episodic viewing", ErrInvalidAction)
					}
					if !res.NonEpisodic && epID == "" && rec.MatchedTitleID.String == mt.ID && rec.MatchedEpisodeID.Valid {
						epID = rec.MatchedEpisodeID.String
					}
					var matchedEp sql.NullString
					var runtimeSeconds float64
					if mt.Type == "movie" {
						runtimeSeconds = float64(mt.RuntimeMinutes.Int64) * 60
					}
					if epID != "" {
						ep, err := q.GetEpisode(ctx, epID)
						if err != nil {
							if errors.Is(err, sql.ErrNoRows) {
								return ErrEpisodeNotFound
							}
							return err
						}
						if mt.Type != "tv" || ep.TitleID != mt.ID {
							return ErrEpisodeTitleMismatch
						}
						matchedEp = sql.NullString{String: ep.ID, Valid: true}
						runtimeSeconds = float64(ep.RuntimeSeconds.Int64)
					} else if payload.hasEpisodeHint() && !res.NonEpisodic {
						if mt.Type != "tv" {
							return ErrEpisodeRequired
						}
						ep, _, err := findEpisode(ctx, q, mt.ID, payload, epCache)
						if err != nil {
							return err
						}
						if ep == nil {
							return ErrEpisodeRequired
						}
						matchedEp = sql.NullString{String: ep.ID, Valid: true}
						runtimeSeconds = float64(ep.RuntimeSeconds.Int64)
					}

					target := mediaTitleToAliasTarget(mt)
					if !target.EpisodesHydrated {
						queueTitleHydration(target, &toHydrate, hydrateSeen)
					}
					if job.Format == FormatNetflixCSVGDPR {
						payload.CompletionState = gdprCompletionState(payload.ProgressSeconds, runtimeSeconds)
					}

					hasProv := false
					if payload.ProviderID != "" {
						v, ok := providerCache[payload.ProviderID]
						if !ok {
							v = providerExists(ctx, q, payload.ProviderID)
							providerCache[payload.ProviderID] = v
						}
						hasProv = v
					}

					dup, tomb, err := checkExistingWatchEvent(ctx, q, profileID, hasProv, payload.ProviderID, source, payload.ExternalEventKey)
					if err != nil {
						return err
					}
					payload.ReviewReason = ""
					payload.DuplicateSuppressed = dup
					payload.TombstoneSuppressed = tomb

					payloadBytes, _ := json.Marshal(payload)
					updatedRec, err := q.UpdateImportRecord(ctx, sqlc.UpdateImportRecordParams{
						TargetProfileID:      sql.NullString{String: profileID, Valid: true},
						SourceKey:            rec.SourceKey,
						SanitizedPayloadJson: string(payloadBytes),
						MatchStatus:          MatchStatusMatched,
						MatchedTitleID:       sql.NullString{String: mt.ID, Valid: true},
						MatchedEpisodeID:     matchedEp,
						ResolvedAt:           sql.NullString{String: nowStr, Valid: true},
						ID:                   rec.ID,
					})
					if err != nil {
						return fmt.Errorf("resolve import record %s: %w", rec.ID, err)
					}
					records[idx] = updatedRec

					if payload.WatchedDate != "" && !dup && !tomb {
						if err := s.insertMatchedWatchEvent(ctx, q, updatedRec.ID, profileID, mt.ID, matchedEp, hasProv, payload.ProviderID, source, payload, nowStr); err != nil {
							return err
						}
						counts.ImportedEvents++
					}
					if job.Format == FormatGenericJSON {
						if err := applyGenericLibraryFields(ctx, q, profileID, mt.ID, payload, nowStr); err != nil {
							return err
						}
					}

				default:
					return fmt.Errorf("%w: %q", ErrInvalidAction, res.Action)
				}
			}
		}

		// Recompute summary counts from records while preserving skipped_supplemental & imported_events.
		recomputed := recomputeCounts(records, counts.SkippedSupplemental, counts.ImportedEvents, counts.AmbiguousDateSamples)
		if job.Status != JobStatusPendingConfirmation {
			recomputed.AmbiguousDateSamples = nil
		}
		countsJSON, _ := json.Marshal(recomputed)
		job, err = q.UpdateImportJob(ctx, sqlc.UpdateImportJobParams{
			DateOrder:    job.DateOrder,
			Status:       job.Status,
			CountsJson:   string(countsJSON),
			ErrorMessage: job.ErrorMessage,
			CompletedAt:  job.CompletedAt,
			ID:           job.ID,
		})
		if err != nil {
			return fmt.Errorf("update job counts: %w", err)
		}

		detail = buildJobDetail(job, recomputed, records)
		return nil
	})
	if err != nil {
		return nil, err
	}

	s.enqueueHydration(toHydrate)
	return detail, nil
}

// GetJobDetail loads an import job and its records, enforcing profile PIN auth.
func (s *Service) GetJobDetail(ctx context.Context, jobID string, authFn ProfileAuthorizer) (*JobDetail, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	tx, err := s.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	job, err := q.GetImportJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrJobNotFound
		}
		return nil, err
	}

	authorized := make(map[string]struct{})
	checkAuth := func(pid string) error {
		if pid == "" {
			return nil
		}
		if _, ok := authorized[pid]; ok {
			return nil
		}
		if err := s.authorizeProfile(ctx, q, pid, authFn); err != nil {
			return err
		}
		authorized[pid] = struct{}{}
		return nil
	}

	if job.ProfileID.Valid && job.ProfileID.String != "" {
		if err := checkAuth(job.ProfileID.String); err != nil {
			return nil, err
		}
	}

	records, err := q.ListImportRecordsByJob(ctx, sql.NullString{String: job.ID, Valid: true})
	if err != nil {
		return nil, err
	}
	for _, rec := range records {
		if rec.TargetProfileID.Valid && rec.TargetProfileID.String != "" {
			if err := checkAuth(rec.TargetProfileID.String); err != nil {
				return nil, err
			}
		}
	}

	var counts JobCounts
	_ = json.Unmarshal([]byte(job.CountsJson), &counts)
	return buildJobDetail(job, counts, records), nil
}

// ListJobs lists recent import jobs, filtering out any job targeting a
// PIN-locked profile that the caller cannot access.
func (s *Service) ListJobs(ctx context.Context, limit, offset int, authFn ProfileAuthorizer) ([]sqlc.ImportJob, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	if limit <= 0 {
		limit = 25
	}
	tx, err := s.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	q := sqlc.New(tx)

	profiles, err := q.ListProfiles(ctx)
	if err != nil {
		return nil, err
	}
	authorized := make([]string, 0, len(profiles))
	for _, p := range profiles {
		if err := s.authorizeProfile(ctx, q, p.ID, authFn); err == nil {
			authorized = append(authorized, p.ID)
		}
	}
	return q.ListImportJobs(ctx, sqlc.ListImportJobsParams{
		ProfileIds: authorized,
		Limit:      int64(limit),
		Offset:     int64(offset),
	})
}

func queueTitleHydration(target AliasTarget, targets *[]hydrateTarget, seen map[string]struct{}) {
	if target.TitleType != "tv" || !target.HasTMDBID {
		return
	}
	if _, ok := seen[target.TitleID]; !ok {
		seen[target.TitleID] = struct{}{}
		*targets = append(*targets, hydrateTarget{titleID: target.TitleID, tmdbID: target.TMDBID})
	}
}

func findEpisode(ctx context.Context, q *sqlc.Queries, titleID string, payload RecordPayload, cache map[string][]sqlc.Episode) (*sqlc.Episode, bool, error) {
	episodes, cached := cache[titleID]
	if !cached {
		var err error
		episodes, err = q.ListEpisodesByTitle(ctx, titleID)
		if err != nil {
			return nil, false, fmt.Errorf("list episodes for %s: %w", titleID, err)
		}
		cache[titleID] = episodes
	}
	episode, ambiguous := MatchEpisode(episodes, payload.SeasonNumber, payload.EpisodeNumber, payload.EpisodeName)
	return episode, ambiguous, nil
}

func gdprCompletionState(progressSeconds *int64, runtimeSeconds float64) string {
	if progressSeconds != nil && runtimeSeconds > 0 && float64(*progressSeconds) >= 0.8*runtimeSeconds {
		return "completed"
	}
	return "in_progress"
}

func (s *Service) matchRecord(
	ctx context.Context,
	q *sqlc.Queries,
	format string,
	profileID string,
	hasProvider bool,
	providerID string,
	parsed ParsedTitle,
	payload *RecordPayload,
	epCache map[string][]sqlc.Episode,
	counts *JobCounts,
	hydrateList *[]hydrateTarget,
	hydrateSeen map[string]struct{},
	nowStr string,
) (matchStatus string, matchedTitleID sql.NullString, matchedEpID sql.NullString, resolvedAt sql.NullString, err error) {
	if len(parsed.Matches) == 0 {
		payload.ReviewReason = ReviewReasonUnresolvedTitle
		counts.NeedsReview++
		return MatchStatusNeedsReview, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil
	}
	if len(parsed.Matches) > 1 {
		payload.ReviewReason = ReviewReasonAmbiguousTitle
		payload.CandidateTitles = toCandidateTitles(parsed.Matches)
		counts.NeedsReview++
		return MatchStatusNeedsReview, sql.NullString{}, sql.NullString{}, sql.NullString{}, nil
	}

	target := parsed.Matches[0]
	matchedTitleID = sql.NullString{String: target.TitleID, Valid: true}

	if !target.EpisodesHydrated {
		queueTitleHydration(target, hydrateList, hydrateSeen)
	}

	var runtimeSeconds float64
	if target.TitleType == "movie" {
		runtimeSeconds = float64(target.RuntimeMinutes) * 60
	}
	if target.TitleType == "tv" && payload.hasEpisodeHint() {
		ep, ambiguous, err := findEpisode(ctx, q, target.TitleID, *payload, epCache)
		if err != nil {
			return "", sql.NullString{}, sql.NullString{}, sql.NullString{}, err
		}
		if ep == nil {
			payload.ReviewReason = ReviewReasonUnresolvedEpisode
			if ambiguous {
				payload.ReviewReason = ReviewReasonAmbiguousEpisode
			}
			queueTitleHydration(target, hydrateList, hydrateSeen)
			counts.NeedsReview++
			return MatchStatusNeedsReview, matchedTitleID, sql.NullString{}, sql.NullString{}, nil
		}
		matchedEpID = sql.NullString{String: ep.ID, Valid: true}
		runtimeSeconds = float64(ep.RuntimeSeconds.Int64)
	}
	if format == FormatNetflixCSVGDPR {
		payload.CompletionState = gdprCompletionState(payload.ProgressSeconds, runtimeSeconds)
	}

	// Check idempotency & tombstoned/superseded suppression.
	if payload.WatchedDate != "" && payload.ExternalEventKey != "" {
		dup, tomb, err := checkExistingWatchEvent(ctx, q, profileID, hasProvider, providerID, sourceForFormat(format), payload.ExternalEventKey)
		if err != nil {
			return "", sql.NullString{}, sql.NullString{}, sql.NullString{}, err
		}
		if tomb {
			payload.TombstoneSuppressed = true
			counts.SuppressedTombstones++
		} else if dup {
			payload.DuplicateSuppressed = true
			counts.SkippedDuplicates++
		}
	}

	counts.MatchedRecords++
	return MatchStatusMatched, matchedTitleID, matchedEpID, sql.NullString{String: nowStr, Valid: true}, nil
}

func (s *Service) insertMatchedWatchEvent(
	ctx context.Context,
	q *sqlc.Queries,
	importRecordID string,
	profileID string,
	titleID string,
	episodeID sql.NullString,
	hasProvider bool,
	providerID string,
	source string,
	payload RecordPayload,
	nowStr string,
) error {
	if err := q.EnsureLibraryEntry(ctx, sqlc.EnsureLibraryEntryParams{
		ProfileID: profileID,
		TitleID:   titleID,
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
	}); err != nil {
		return fmt.Errorf("ensure library entry: %w", err)
	}

	var provNull sql.NullString
	if hasProvider && providerID != "" {
		provNull = sql.NullString{String: providerID, Valid: true}
	}
	var progNull sql.NullInt64
	if payload.ProgressSeconds != nil {
		progNull = sql.NullInt64{Int64: *payload.ProgressSeconds, Valid: true}
	}
	compState := payload.CompletionState
	if compState == "" {
		compState = "completed"
	}

	if _, err := q.CreateImportedWatchEvent(ctx, sqlc.CreateImportedWatchEventParams{
		ID:               uuid.NewString(),
		ProfileID:        sql.NullString{String: profileID, Valid: true},
		TitleID:          titleID,
		EpisodeID:        episodeID,
		ProviderID:       provNull,
		ImportRecordID:   sql.NullString{String: importRecordID, Valid: true},
		Source:           source,
		ExternalEventKey: sql.NullString{String: payload.ExternalEventKey, Valid: payload.ExternalEventKey != ""},
		WatchedDate:      payload.WatchedDate,
		WatchedAt:        sql.NullString{String: payload.WatchedAt, Valid: payload.WatchedAt != ""},
		ProgressSeconds:  progNull,
		CompletionState:  compState,
		SupersededByID:   sql.NullString{},
		VoidedAt:         sql.NullString{},
		CreatedAt:        nowStr,
	}); err != nil {
		return fmt.Errorf("create imported watch event: %w", err)
	}

	if err := q.TouchLibraryEntry(ctx, sqlc.TouchLibraryEntryParams{
		UpdatedAt: nowStr,
		ProfileID: profileID,
		TitleID:   titleID,
	}); err != nil {
		return fmt.Errorf("touch library entry: %w", err)
	}
	return nil
}

func applyGenericLibraryFields(ctx context.Context, q *sqlc.Queries, profileID, titleID string, payload RecordPayload, nowStr string) error {
	if payload.Watchlist == nil && payload.Favorite == nil && payload.Rating == nil && payload.Notes == "" && payload.StatusOverride == "" {
		return nil
	}
	existing, err := q.GetLibraryEntry(ctx, sqlc.GetLibraryEntryParams{
		ProfileID: profileID,
		TitleID:   titleID,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	createdAt := nowStr
	var watchlist, favorite int64
	var statusOverride, dismissedAt sql.NullString
	var rating sql.NullInt64
	notes := ""
	if err == nil {
		createdAt = existing.CreatedAt
		watchlist = existing.Watchlist
		favorite = existing.Favorite
		statusOverride = existing.StatusOverride
		rating = existing.Rating
		notes = existing.Notes
		dismissedAt = existing.DismissedAt
	}
	if payload.Watchlist != nil {
		if *payload.Watchlist {
			watchlist = 1
		} else {
			watchlist = 0
		}
	}
	if payload.Favorite != nil {
		if *payload.Favorite {
			favorite = 1
		} else {
			favorite = 0
		}
	}
	if payload.Rating != nil {
		rating = sql.NullInt64{Int64: *payload.Rating, Valid: true}
	}
	if payload.Notes != "" {
		notes = payload.Notes
	}
	if payload.StatusOverride != "" {
		statusOverride = sql.NullString{String: payload.StatusOverride, Valid: true}
	}
	_, err = q.UpsertLibraryEntry(ctx, sqlc.UpsertLibraryEntryParams{
		ProfileID:      profileID,
		TitleID:        titleID,
		Watchlist:      watchlist,
		Favorite:       favorite,
		StatusOverride: statusOverride,
		Rating:         rating,
		Notes:          notes,
		DismissedAt:    dismissedAt,
		CreatedAt:      createdAt,
		UpdatedAt:      nowStr,
	})
	return err
}

func checkExistingWatchEvent(ctx context.Context, q *sqlc.Queries, profileID string, hasProvider bool, providerID, source, externalEventKey string) (duplicate bool, tombstone bool, err error) {
	if externalEventKey == "" {
		return false, false, nil
	}
	pid := sql.NullString{String: profileID, Valid: true}
	ek := sql.NullString{String: externalEventKey, Valid: true}

	if hasProvider && providerID != "" {
		row, findErr := q.FindWatchEventByExternalKey(ctx, sqlc.FindWatchEventByExternalKeyParams{
			ProfileID:        pid,
			ProviderID:       sql.NullString{String: providerID, Valid: true},
			Source:           source,
			ExternalEventKey: ek,
		})
		if errors.Is(findErr, sql.ErrNoRows) {
			return false, false, nil
		}
		if findErr != nil {
			return false, false, findErr
		}
		if row.VoidedAt.Valid || row.SupersededByID.Valid {
			return false, true, nil
		}
		return true, false, nil
	}

	row, findErr := q.FindWatchEventByExternalKeyNullProvider(ctx, sqlc.FindWatchEventByExternalKeyNullProviderParams{
		ProfileID:        pid,
		Source:           source,
		ExternalEventKey: ek,
	})
	if errors.Is(findErr, sql.ErrNoRows) {
		return false, false, nil
	}
	if findErr != nil {
		return false, false, findErr
	}
	if row.VoidedAt.Valid || row.SupersededByID.Valid {
		return false, true, nil
	}
	return true, false, nil
}

func (s *Service) enqueueHydration(targets []hydrateTarget) {
	if s.hydrator == nil || len(targets) == 0 {
		return
	}
	for _, t := range targets {
		s.hydrator.Enqueue(t.titleID, t.tmdbID, s.defaultLanguage)
	}
}

func providerExists(ctx context.Context, q *sqlc.Queries, providerID string) bool {
	if providerID == "" {
		return false
	}
	_, err := q.GetProvider(ctx, providerID)
	return err == nil
}

func loadStoredProfileMappings(ctx context.Context, q *sqlc.Queries) map[string]string {
	out := make(map[string]string)
	row, err := q.GetSetting(ctx, SettingNetflixProfileMappings)
	if err != nil {
		return out
	}
	_ = json.Unmarshal([]byte(row.ValueJson), &out)
	return out
}

func lookupProfileMapping(mappings map[string]string, profileName string) string {
	trimmed := strings.TrimSpace(profileName)
	if trimmed == "" || len(mappings) == 0 {
		return ""
	}
	if id, ok := mappings[trimmed]; ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	lower := strings.ToLower(trimmed)
	for k, v := range mappings {
		if strings.ToLower(strings.TrimSpace(k)) == lower && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func buildNetflixBasicKey(watchedDate, normalizedTitle string, occurrenceIndex int) string {
	return sha256Hex(fmt.Sprintf("netflix_2col|%s|%s|%d", watchedDate, normalizedTitle, occurrenceIndex))
}

func buildNetflixGDPRKey(profileName, watchedAtUTC, rawTitle string) string {
	return sha256Hex(fmt.Sprintf("%s|%s|%s", strings.TrimSpace(profileName), watchedAtUTC, strings.TrimSpace(rawTitle)))
}

func sourceForFormat(format string) string {
	if format == FormatGenericJSON {
		return SourceGenericJSON
	}
	return SourceNetflixCSV
}

func mediaTitleToAliasTarget(mt sqlc.MediaTitle) AliasTarget {
	return AliasTarget{
		TitleID:          mt.ID,
		TitleType:        mt.Type,
		TitleName:        mt.Title,
		TMDBID:           mt.TmdbID.Int64,
		HasTMDBID:        mt.TmdbID.Valid,
		RuntimeMinutes:   mt.RuntimeMinutes.Int64,
		EpisodesHydrated: mt.EpisodesFetchedAt.Valid && mt.EpisodesFetchedAt.String != "",
		MatchedAlias:     mt.Title,
	}
}

func toCandidateTitles(matches []AliasTarget) []CandidateTitle {
	out := make([]CandidateTitle, 0, len(matches))
	for _, m := range matches {
		out = append(out, CandidateTitle{
			TitleID: m.TitleID,
			Title:   m.TitleName,
			Type:    m.TitleType,
		})
	}
	return out
}

func buildJobDetail(job sqlc.ImportJob, counts JobCounts, records []sqlc.ImportRecord) *JobDetail {
	views := make([]RecordView, 0, len(records))
	for _, r := range records {
		var p RecordPayload
		_ = json.Unmarshal([]byte(r.SanitizedPayloadJson), &p)
		views = append(views, RecordView{Record: r, Payload: p})
	}
	return &JobDetail{
		Job:     job,
		Counts:  counts,
		Records: views,
	}
}

func recomputeCounts(records []sqlc.ImportRecord, skippedSupplemental, importedEvents int, samples []string) JobCounts {
	c := JobCounts{
		TotalRows:            len(records) + skippedSupplemental,
		ImportedEvents:       importedEvents,
		SkippedSupplemental:  skippedSupplemental,
		AmbiguousDateSamples: samples,
	}
	for _, r := range records {
		var p RecordPayload
		_ = json.Unmarshal([]byte(r.SanitizedPayloadJson), &p)
		switch r.MatchStatus {
		case MatchStatusMatched:
			c.MatchedRecords++
			if p.TombstoneSuppressed {
				c.SuppressedTombstones++
			} else if p.DuplicateSuppressed {
				c.SkippedDuplicates++
			}
		case MatchStatusNeedsReview:
			c.NeedsReview++
		case MatchStatusSkipped:
			c.SkippedManual++
		case MatchStatusFailed:
			c.FailedRecords++
		}
	}
	return c
}

func intPtrVal(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}
