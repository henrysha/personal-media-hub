package importers

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	dir := t.TempDir()
	database, err := db.Open(context.Background(), db.Options{
		DataDir:      dir,
		DatabasePath: filepath.Join(dir, "db", "media.sqlite"),
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

type seededCatalog struct {
	profileAlex  string
	profileKids  string
	parasiteID   string
	squidID      string
	squidEp1ID   string
	squidEp2ID   string
	cloneWarsID  string
	cloneWarsEp1 string
	starWarsID   string
	unhydratedTV string
}

func seedTestCatalog(t *testing.T, database *db.DB) seededCatalog {
	t.Helper()
	ctx := context.Background()
	now := "2025-01-01T00:00:00Z"

	var s seededCatalog
	s.profileAlex = uuid.NewString()
	s.profileKids = uuid.NewString()
	s.parasiteID = uuid.NewString()
	s.squidID = uuid.NewString()
	s.squidEp1ID = uuid.NewString()
	s.squidEp2ID = uuid.NewString()
	s.cloneWarsID = uuid.NewString()
	s.cloneWarsEp1 = uuid.NewString()
	s.starWarsID = uuid.NewString()
	s.unhydratedTV = uuid.NewString()

	err := database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		for _, p := range []struct {
			id, name string
		}{
			{s.profileAlex, "Alex"},
			{s.profileKids, "Kids"},
		} {
			if _, err := q.CreateProfile(ctx, sqlc.CreateProfileParams{
				ID: p.id, Name: p.name, Kind: "individual", PreferencesJson: "{}", CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				return err
			}
		}

		// Movie: Parasite
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: s.parasiteID, Type: "movie", TmdbID: sql.NullInt64{Int64: 496243, Valid: true},
			Title: "Parasite", OriginalTitle: "기생충", OriginalLanguage: "ko",
			MetadataJson: "{}", FetchedAt: now,
		}); err != nil {
			return err
		}
		for _, a := range []struct{ alias, lang string }{{"Parasite", "en"}, {"기생충", "ko"}} {
			if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
				TitleID: s.parasiteID, Alias: a.alias, NormalizedAlias: db.NormalizeAlias(a.alias), LanguageTag: a.lang, Source: "tmdb",
			}); err != nil {
				return err
			}
		}

		// TV: Squid Game (English + Korean aliases, hydrated episodes)
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: s.squidID, Type: "tv", TmdbID: sql.NullInt64{Int64: 93405, Valid: true},
			Title: "Squid Game", OriginalTitle: "오징어 게임", OriginalLanguage: "ko",
			SeriesStatus: sql.NullString{String: "returning", Valid: true},
			SeasonCount:  sql.NullInt64{Int64: 2, Valid: true},
			MetadataJson: "{}", FetchedAt: now,
			EpisodesFetchedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return err
		}
		for _, a := range []struct{ alias, lang string }{{"Squid Game", "en"}, {"오징어 게임", "ko"}} {
			if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
				TitleID: s.squidID, Alias: a.alias, NormalizedAlias: db.NormalizeAlias(a.alias), LanguageTag: a.lang, Source: "tmdb",
			}); err != nil {
				return err
			}
		}
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: s.squidEp1ID, TitleID: s.squidID, SeasonNumber: 1, EpisodeNumber: 1, Name: "Red Light, Green Light",
		}); err != nil {
			return err
		}
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: s.squidEp2ID, TitleID: s.squidID, SeasonNumber: 1, EpisodeNumber: 2, Name: "Hell",
		}); err != nil {
			return err
		}
		// Add a Korean-named episode S1E3 for Korean title resolution test.
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: uuid.NewString(), TitleID: s.squidID, SeasonNumber: 1, EpisodeNumber: 3, Name: "무궁화 꽃이 피던 날",
		}); err != nil {
			return err
		}

		// Shorter prefix movie "Star Wars" vs longer prefix TV "Star Wars: The Clone Wars"
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: s.starWarsID, Type: "movie", TmdbID: sql.NullInt64{Int64: 11, Valid: true},
			Title: "Star Wars", MetadataJson: "{}", FetchedAt: now,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID: s.starWarsID, Alias: "Star Wars", NormalizedAlias: db.NormalizeAlias("Star Wars"), LanguageTag: "en", Source: "tmdb",
		}); err != nil {
			return err
		}

		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: s.cloneWarsID, Type: "tv", TmdbID: sql.NullInt64{Int64: 4194, Valid: true},
			Title: "Star Wars: The Clone Wars", MetadataJson: "{}", FetchedAt: now,
			EpisodesFetchedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID: s.cloneWarsID, Alias: "Star Wars: The Clone Wars", NormalizedAlias: db.NormalizeAlias("Star Wars: The Clone Wars"), LanguageTag: "en", Source: "tmdb",
		}); err != nil {
			return err
		}
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: s.cloneWarsEp1, TitleID: s.cloneWarsID, SeasonNumber: 1, EpisodeNumber: 1, Name: "Ambush",
		}); err != nil {
			return err
		}

		// Unhydrated TV series (episodes_fetched_at IS NULL) to verify SeasonHydrator enqueueing.
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: s.unhydratedTV, Type: "tv", TmdbID: sql.NullInt64{Int64: 94605, Valid: true},
			Title: "Arcane", MetadataJson: "{}", FetchedAt: now,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID: s.unhydratedTV, Alias: "Arcane", NormalizedAlias: db.NormalizeAlias("Arcane"), LanguageTag: "en", Source: "tmdb",
		}); err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		t.Fatalf("seed catalog: %v", err)
	}
	return s
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "importers", name)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture %s: %v", p, err)
	}
	return data
}

func TestParseNetflixTitle_LongestPrefixAndLocalizedMarkers(t *testing.T) {
	database := openTestDB(t)
	cat := seedTestCatalog(t, database)
	rows, err := database.ReadQueries().ListAllMediaTitleAliases(context.Background())
	if err != nil {
		t.Fatalf("list aliases: %v", err)
	}
	idx := BuildAliasIndex(rows)

	t.Run("colon series matches longest prefix over shorter Star Wars alias", func(t *testing.T) {
		p := ParseNetflixTitle("Star Wars: The Clone Wars: Season 1: Ambush", idx)
		if len(p.Matches) != 1 || p.Matches[0].TitleID != cat.cloneWarsID {
			t.Fatalf("matched = %+v, want cloneWarsID %s", p.Matches, cat.cloneWarsID)
		}
		if p.SeasonNumber == nil || *p.SeasonNumber != 1 {
			t.Fatalf("season = %v, want 1", p.SeasonNumber)
		}
		if p.EpisodeName != "Ambush" {
			t.Fatalf("episode_name = %q, want Ambush", p.EpisodeName)
		}
	})

	t.Run("Korean alias and localized season marker", func(t *testing.T) {
		p := ParseNetflixTitle("오징어 게임: 시즌 1: 무궁화 꽃이 피던 날", idx)
		if len(p.Matches) != 1 || p.Matches[0].TitleID != cat.squidID {
			t.Fatalf("matched = %+v, want squidID %s", p.Matches, cat.squidID)
		}
		if p.SeasonNumber == nil || *p.SeasonNumber != 1 {
			t.Fatalf("season = %v, want 1", p.SeasonNumber)
		}
		if p.EpisodeName != "무궁화 꽃이 피던 날" {
			t.Fatalf("episode_name = %q, want 무궁화 꽃이 피던 날", p.EpisodeName)
		}
	})

	t.Run("Limited Series and Part N structural fallback", func(t *testing.T) {
		p1 := ParseNetflixTitle("The Queen's Gambit: Limited Series: Openings", idx)
		if p1.SeriesTitle != "The Queen's Gambit" || p1.SeasonNumber == nil || *p1.SeasonNumber != 1 || p1.EpisodeName != "Openings" {
			t.Fatalf("unexpected Limited Series parse: %+v", p1)
		}
		p2 := ParseNetflixTitle("Money Heist: Part 3: We're Back", idx)
		if p2.SeriesTitle != "Money Heist" || p2.SeasonNumber == nil || *p2.SeasonNumber != 3 || p2.EpisodeName != "We're Back" {
			t.Fatalf("unexpected Part N parse: %+v", p2)
		}
	})
}

func TestBasic2ColCSV_IdempotencyIntradayRewatchAndTombstones(t *testing.T) {
	ctx := context.Background()
	database := openTestDB(t)
	cat := seedTestCatalog(t, database)
	svc := NewService(ServiceOptions{DB: database, DefaultTimezone: "America/New_York"})

	// 1. Initial import of unambiguous 2-col CSV.
	raw1 := readFixture(t, "netflix_2col_unambiguous.csv")
	job1, err := svc.RunImport(ctx, bytes.NewReader(raw1), ImportOptions{
		TargetProfileID: cat.profileAlex,
	}, nil)
	if err != nil {
		t.Fatalf("first import failed: %v", err)
	}
	if job1.Job.Format != FormatNetflixCSVBasic || job1.Job.Status != JobStatusCompleted {
		t.Fatalf("job1 format=%s status=%s", job1.Job.Format, job1.Job.Status)
	}
	if job1.Job.DateOrder.String != DateOrderMDY {
		t.Fatalf("date_order = %q, want MDY", job1.Job.DateOrder.String)
	}
	// 5 matched rows (Clone Wars ep1, Squid Game ep1, Korean Squid Game ep3, Parasite x2 intra-day rewatch), 1 unresolved ("Unknown Indie Documentary").
	if job1.Counts.ImportedEvents != 5 || job1.Counts.NeedsReview != 1 {
		t.Fatalf("job1 counts = %+v, want imported=5 needs_review=1", job1.Counts)
	}

	// Verify watched_date is verbatim YYYY-MM-DD and watched_at is NULL, and both intra-day Parasite rewatches survived.
	events, err := database.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: cat.profileAlex, Valid: true})
	if err != nil {
		t.Fatalf("list watch events: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("len(events) = %d, want 5", len(events))
	}
	parasiteCount := 0
	var voidTargetID, supersedeTargetID string
	for _, ev := range events {
		if ev.WatchedAt.Valid {
			t.Errorf("2-col event %s unexpectedly has watched_at=%q", ev.ID, ev.WatchedAt.String)
		}
		if !ev.ImportRecordID.Valid {
			t.Errorf("event %s missing import_record_id", ev.ID)
		}
		if ev.TitleID == cat.parasiteID && ev.WatchedDate == "2025-02-25" {
			parasiteCount++
			if voidTargetID == "" {
				voidTargetID = ev.ID
			}
		}
		if ev.TitleID == cat.cloneWarsID && ev.EpisodeID.String == cat.cloneWarsEp1 {
			supersedeTargetID = ev.ID
		}
	}
	if parasiteCount != 2 {
		t.Fatalf("intra-day Parasite rewatch count = %d, want 2", parasiteCount)
	}
	if voidTargetID == "" || supersedeTargetID == "" {
		t.Fatalf("expected parasite (%q) and clone wars (%q) events", voidTargetID, supersedeTargetID)
	}

	// 2. Re-importing the exact same CSV produces ZERO duplicate watch_events.
	job2, err := svc.RunImport(ctx, bytes.NewReader(raw1), ImportOptions{
		TargetProfileID: cat.profileAlex,
	}, nil)
	if err != nil {
		t.Fatalf("identical re-import failed: %v", err)
	}
	if job2.Counts.ImportedEvents != 0 || job2.Counts.SkippedDuplicates != 5 {
		t.Fatalf("job2 counts = %+v, want imported=0 skipped_duplicates=5", job2.Counts)
	}

	// 3. Tombstone one event (voided_at) and supersede another (superseded_by_id).
	err = database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if err := q.VoidWatchEvent(ctx, sqlc.VoidWatchEventParams{
			VoidedAt: sql.NullString{String: "2025-03-01T00:00:00Z", Valid: true},
			ID:       voidTargetID,
		}); err != nil {
			return err
		}
		corr, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
			ID:              uuid.NewString(),
			ProfileID:       sql.NullString{String: cat.profileAlex, Valid: true},
			TitleID:         cat.cloneWarsID,
			EpisodeID:       sql.NullString{String: cat.cloneWarsEp1, Valid: true},
			Source:          "correction",
			WatchedDate:     "2025-02-26",
			CompletionState: "completed",
			CreatedAt:       "2025-03-01T00:00:00Z",
		})
		if err != nil {
			return err
		}
		return q.SupersedeWatchEvent(ctx, sqlc.SupersedeWatchEventParams{
			SupersededByID: sql.NullString{String: corr.ID, Valid: true},
			ID:             supersedeTargetID,
		})
	})
	if err != nil {
		t.Fatalf("void/supersede setup: %v", err)
	}

	// 4. Import overlapping CSV (contains all 5 previous matched rows + 1 brand-new Squid Game S1E2 "Hell").
	// Must import ONLY the 1 new row, skip 3 active duplicates, and keep the 2 voided/superseded events suppressed!
	rawOverlap := readFixture(t, "netflix_2col_overlapping.csv")
	job3, err := svc.RunImport(ctx, bytes.NewReader(rawOverlap), ImportOptions{
		TargetProfileID: cat.profileAlex,
	}, nil)
	if err != nil {
		t.Fatalf("overlapping import failed: %v", err)
	}
	if job3.Counts.ImportedEvents != 1 || job3.Counts.SkippedDuplicates != 3 || job3.Counts.SuppressedTombstones != 2 {
		t.Fatalf("job3 counts = %+v, want imported=1 skipped_duplicates=3 suppressed_tombstones=2", job3.Counts)
	}
}

func TestBasic2ColCSV_AmbiguousDatePausesAndConfirms(t *testing.T) {
	ctx := context.Background()
	database := openTestDB(t)
	cat := seedTestCatalog(t, database)
	svc := NewService(ServiceOptions{DB: database})

	raw := readFixture(t, "netflix_2col_ambiguous.csv")
	job, err := svc.RunImport(ctx, bytes.NewReader(raw), ImportOptions{
		TargetProfileID: cat.profileAlex,
	}, nil)
	if err != nil {
		t.Fatalf("ambiguous import failed: %v", err)
	}
	if job.Job.Status != JobStatusPendingConfirmation {
		t.Fatalf("status = %q, want pending_confirmation", job.Job.Status)
	}
	if len(job.Counts.AmbiguousDateSamples) == 0 {
		t.Fatal("expected ambiguous_date_samples to be populated")
	}

	// Zero watch_events created while paused.
	events, _ := database.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: cat.profileAlex, Valid: true})
	if len(events) != 0 {
		t.Fatalf("expected 0 watch events while pending_confirmation, got %d", len(events))
	}

	// Confirm with DMY -> "01/02/2025" becomes 2025-02-01 and "03/04/2025" becomes 2025-04-03.
	confirmed, err := svc.ConfirmImport(ctx, job.Job.ID, ConfirmOptions{
		DateOrder: DateOrderDMY,
	}, nil)
	if err != nil {
		t.Fatalf("confirm DMY failed: %v", err)
	}
	if confirmed.Job.Status != JobStatusCompleted || confirmed.Job.DateOrder.String != DateOrderDMY {
		t.Fatalf("confirmed job status=%s date_order=%s", confirmed.Job.Status, confirmed.Job.DateOrder.String)
	}
	if confirmed.Counts.ImportedEvents != 2 {
		t.Fatalf("confirmed imported_events = %d, want 2", confirmed.Counts.ImportedEvents)
	}

	events, _ = database.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: cat.profileAlex, Valid: true})
	dates := map[string]bool{}
	for _, ev := range events {
		dates[ev.WatchedDate] = true
	}
	if !dates["2025-02-01"] || !dates["2025-04-03"] {
		t.Fatalf("DMY watched dates = %v, want 2025-02-01 and 2025-04-03", dates)
	}
}

func TestGDPRCSV_SupplementalSkipTimezoneDurationUnmappedAndDedupe(t *testing.T) {
	ctx := context.Background()
	database := openTestDB(t)
	cat := seedTestCatalog(t, database)
	svc := NewService(ServiceOptions{DB: database, DefaultTimezone: "America/New_York"})

	raw := readFixture(t, "netflix_gdpr.csv")
	job, err := svc.RunImport(ctx, bytes.NewReader(raw), ImportOptions{
		ProfileMappings: map[string]string{
			"Alex": cat.profileAlex,
		},
	}, nil)
	if err != nil {
		t.Fatalf("gdpr import failed: %v", err)
	}
	if job.Job.Format != FormatNetflixCSVGDPR || job.Job.Status != JobStatusCompleted {
		t.Fatalf("job format=%s status=%s", job.Job.Format, job.Job.Status)
	}
	// 5 total rows: 2 supplemental skipped (TRAILER, HOOK), 2 mapped+matched for Alex, 1 unmapped ("Living Room TV") held in needs_review.
	if job.Counts.SkippedSupplemental != 2 || job.Counts.ImportedEvents != 2 || job.Counts.NeedsReview != 1 {
		t.Fatalf("gdpr counts = %+v, want skipped_supplemental=2 imported=2 needs_review=1", job.Counts)
	}

	events, err := database.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: cat.profileAlex, Valid: true})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, want 2", len(events))
	}

	var cloneEv *sqlc.WatchEvent
	for i := range events {
		if events[i].TitleID == cat.cloneWarsID {
			cloneEv = &events[i]
		}
	}
	if cloneEv == nil {
		t.Fatal("missing Clone Wars watch event")
	}
	// 2025-03-14 02:15:30 UTC -> 2025-03-13 in America/New_York (EDT, UTC-4).
	if cloneEv.WatchedAt.String != "2025-03-14T02:15:30Z" {
		t.Errorf("watched_at = %q, want 2025-03-14T02:15:30Z", cloneEv.WatchedAt.String)
	}
	if cloneEv.WatchedDate != "2025-03-13" {
		t.Errorf("watched_date = %q, want 2025-03-13 (America/New_York)", cloneEv.WatchedDate)
	}
	// 00:22:15 -> 1335 seconds.
	if !cloneEv.ProgressSeconds.Valid || cloneEv.ProgressSeconds.Int64 != 1335 {
		t.Errorf("progress_seconds = %+v, want 1335", cloneEv.ProgressSeconds)
	}
	if cloneEv.CompletionState != "in_progress" {
		t.Errorf("completion_state = %q, want in_progress for an episode without runtime", cloneEv.CompletionState)
	}

	// Verify unmapped "Living Room TV" row is held in needs_review with target_profile_id NULL.
	var unmappedRec *RecordView
	for i := range job.Records {
		if job.Records[i].Record.MatchStatus == MatchStatusNeedsReview {
			unmappedRec = &job.Records[i]
		}
	}
	if unmappedRec == nil || unmappedRec.Payload.ReviewReason != ReviewReasonUnmappedProfile || unmappedRec.Record.TargetProfileID.Valid {
		t.Fatalf("unexpected unmapped record: %+v", unmappedRec)
	}

	// Resolve unmapped record by mapping "Living Room TV" -> Kids profile via ConfirmImport.
	confirmed, err := svc.ConfirmImport(ctx, job.Job.ID, ConfirmOptions{
		ProfileMappings: map[string]string{
			"Living Room TV": cat.profileKids,
		},
	}, nil)
	if err != nil {
		t.Fatalf("confirm gdpr mapping failed: %v", err)
	}
	if confirmed.Counts.NeedsReview != 0 || confirmed.Counts.ImportedEvents != 3 {
		t.Fatalf("after confirm counts = %+v, want needs_review=0 imported=3", confirmed.Counts)
	}

	// Re-importing the same GDPR CSV produces zero duplicates.
	reimport, err := svc.RunImport(ctx, bytes.NewReader(raw), ImportOptions{
		ProfileMappings: map[string]string{
			"Alex":           cat.profileAlex,
			"Living Room TV": cat.profileKids,
		},
	}, nil)
	if err != nil {
		t.Fatalf("gdpr reimport failed: %v", err)
	}
	if reimport.Counts.ImportedEvents != 0 || reimport.Counts.SkippedDuplicates != 3 {
		t.Fatalf("reimport counts = %+v, want imported=0 skipped_duplicates=3", reimport.Counts)
	}
}

func TestGenericJSON_AndReviewQueueAndHydratorEnqueue(t *testing.T) {
	ctx := context.Background()
	database := openTestDB(t)
	cat := seedTestCatalog(t, database)

	// Fake TMDB server for SeasonHydrator verification (zero live network calls).
	hydratedDone := make(chan string, 4)
	allowHydration := make(chan struct{})
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/3/tv/94605" || r.URL.Path == "/tv/94605":
			select {
			case <-allowHydration:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"id":94605,"name":"Arcane","status":"Ended","number_of_seasons":1,"number_of_episodes":1,"seasons":[{"season_number":1,"episode_count":1}]}`))
		case r.URL.Path == "/3/tv/94605/season/1" || r.URL.Path == "/tv/94605/season/1":
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"id":55501,"season_number":1,"episode_number":1,"name":"Welcome to the Playground","air_date":"2021-11-06","runtime":44}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		BaseURL:   tmdbSrv.URL,
		ReadToken: "test-token",
	})
	hydrator := tmdb.NewSeasonHydrator(tmdb.SeasonHydratorOptions{
		DB:      database,
		Client:  tmdbClient,
		Workers: 1,
		OnComplete: func(titleID string, err error) {
			if err == nil {
				hydratedDone <- titleID
			}
		},
	})
	hydrator.Start(ctx)
	defer hydrator.Stop()

	svc := NewService(ServiceOptions{
		DB:              database,
		Hydrator:        hydrator,
		DefaultTimezone: "America/New_York",
	})

	// 1. Import generic JSON fixture.
	raw := readFixture(t, "generic_history.json")
	job, err := svc.RunImport(ctx, bytes.NewReader(raw), ImportOptions{
		TargetProfileID: cat.profileAlex,
	}, nil)
	if err != nil {
		t.Fatalf("generic json import failed: %v", err)
	}
	if job.Counts.ImportedEvents != 2 || job.Counts.NeedsReview != 1 {
		t.Fatalf("counts = %+v, want imported=2 needs_review=1", job.Counts)
	}

	// Verify library fields (favorite, rating, notes) applied to Parasite.
	libEntry, err := database.ReadQueries().GetLibraryEntry(ctx, sqlc.GetLibraryEntryParams{
		ProfileID: cat.profileAlex,
		TitleID:   cat.parasiteID,
	})
	if err != nil {
		t.Fatalf("get library entry: %v", err)
	}
	if libEntry.Favorite != 1 || !libEntry.Rating.Valid || libEntry.Rating.Int64 != 10 || libEntry.Notes != "Masterpiece" {
		t.Fatalf("unexpected library entry: %+v", libEntry)
	}

	// An episodic row for a known TV title waits for hydration without creating a watch event.
	arcaneJSON := `[{"title":"Arcane","season_number":1,"episode_number":1,"watched_date":"2025-04-03"}]`
	arcane, err := svc.RunImport(ctx, strings.NewReader(arcaneJSON), ImportOptions{TargetProfileID: cat.profileAlex}, nil)
	if err != nil {
		t.Fatalf("import Arcane episode: %v", err)
	}
	record := arcane.Records[0]
	if arcane.Counts.ImportedEvents != 0 || record.Record.MatchStatus != MatchStatusNeedsReview ||
		record.Record.MatchedTitleID.String != cat.unhydratedTV || record.Payload.ReviewReason != ReviewReasonUnresolvedEpisode {
		t.Fatalf("expected Arcane episode to await review, got %+v / %+v", arcane.Counts, record)
	}
	if !hydrator.IsHydrating(cat.unhydratedTV) {
		t.Fatal("unresolved Arcane episode did not enqueue hydration")
	}
	resolution := RecordResolution{RecordID: record.Record.ID}
	if _, err := svc.ConfirmImport(ctx, arcane.Job.ID, ConfirmOptions{Resolutions: []RecordResolution{resolution}}, nil); !errors.Is(err, ErrEpisodeRequired) {
		t.Fatalf("confirm without a cached episode: %v, want ErrEpisodeRequired", err)
	}
	resolution.EpisodeID = cat.squidEp1ID
	if _, err := svc.ConfirmImport(ctx, arcane.Job.ID, ConfirmOptions{Resolutions: []RecordResolution{resolution}}, nil); !errors.Is(err, ErrEpisodeTitleMismatch) {
		t.Fatalf("confirm episode of another show: %v, want ErrEpisodeTitleMismatch", err)
	}
	events, err := database.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: cat.profileAlex, Valid: true})
	if err != nil || len(events) != 2 {
		t.Fatalf("unresolved Arcane episode changed watch history: events=%+v err=%v", events, err)
	}
	close(allowHydration)
	select {
	case hydratedID := <-hydratedDone:
		if hydratedID != cat.unhydratedTV {
			t.Fatalf("hydrated title = %s, want %s", hydratedID, cat.unhydratedTV)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SeasonHydrator to hydrate Arcane")
	}
	resolution.EpisodeID = "" // The newly cached episode can now be resolved from the hints.
	resolvedEpisode, err := svc.ConfirmImport(ctx, arcane.Job.ID, ConfirmOptions{Resolutions: []RecordResolution{resolution}}, nil)
	if err != nil {
		t.Fatalf("confirm after episode hydration: %v", err)
	}
	if resolvedEpisode.Counts.NeedsReview != 0 || resolvedEpisode.Counts.ImportedEvents != 1 || !resolvedEpisode.Records[0].Record.MatchedEpisodeID.Valid {
		t.Fatalf("expected a linked episode event, got %+v", resolvedEpisode)
	}
	events, err = database.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: cat.profileAlex, Valid: true})
	if err != nil || len(events) != 3 {
		t.Fatalf("expected three watch events after confirming episode: events=%+v err=%v", events, err)
	}
	for _, event := range events {
		if event.TitleID == cat.unhydratedTV && event.EpisodeID != resolvedEpisode.Records[0].Record.MatchedEpisodeID {
			t.Fatalf("Arcane watch event has wrong episode: %+v", event)
		}
	}

	// An unresolved title without episode hints can still be bound at the series level.
	var reviewID string
	for _, r := range job.Records {
		if r.Record.MatchStatus == MatchStatusNeedsReview {
			reviewID = r.Record.ID
		}
	}
	confirmed, err := svc.ConfirmImport(ctx, job.Job.ID, ConfirmOptions{
		Resolutions: []RecordResolution{
			{RecordID: reviewID, Action: "resolve", TitleID: cat.unhydratedTV},
		},
	}, nil)
	if err != nil {
		t.Fatalf("confirm resolution failed: %v", err)
	}
	if confirmed.Counts.NeedsReview != 0 || confirmed.Counts.ImportedEvents != 3 {
		t.Fatalf("after resolve counts = %+v, want needs_review=0 imported=3", confirmed.Counts)
	}
}

func TestBoundedUploadLimitRejected(t *testing.T) {
	database := openTestDB(t)
	cat := seedTestCatalog(t, database)
	svc := NewService(ServiceOptions{DB: database})

	t.Run("rejects > 10 MiB payload", func(t *testing.T) {
		// 20,000 rows x ~620 bytes = ~12.4 MiB (below MaxRows so byte limit triggers first).
		longTitle := strings.Repeat("A", 600)
		oversized := "Title,Date\n" + strings.Repeat(longTitle+",02/25/2025\n", 20_000)
		if int64(len(oversized)) <= MaxUploadBytes {
			t.Fatalf("test fixture not oversized: %d", len(oversized))
		}
		_, err := svc.RunImport(context.Background(), strings.NewReader(oversized), ImportOptions{
			Format:          FormatNetflixCSVBasic,
			TargetProfileID: cat.profileAlex,
		}, nil)
		if !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("err = %v, want ErrPayloadTooLarge", err)
		}
	})

	t.Run("rejects > MaxRows rows", func(t *testing.T) {
		tooMany := "Title,Date\n" + strings.Repeat("Parasite,02/25/2025\n", MaxRows+5)
		_, err := svc.RunImport(context.Background(), strings.NewReader(tooMany), ImportOptions{
			Format:          FormatNetflixCSVBasic,
			TargetProfileID: cat.profileAlex,
		}, nil)
		if !errors.Is(err, ErrTooManyRows) {
			t.Fatalf("err = %v, want ErrTooManyRows", err)
		}
	})
}
