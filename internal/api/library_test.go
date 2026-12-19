package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/library"
)

// libHarness drives the API with a logged-in session and a fixed clock
// (2026-06-15 12:00 UTC == 2026-06-15 08:00 America/New_York).
type libHarness struct {
	t      *testing.T
	srv    *Server
	cookie *http.Cookie
	csrf   string
}

func newLibHarness(t *testing.T) *libHarness {
	t.Helper()
	fixed := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(o *ServerOptions) {
		o.Now = func() time.Time { return fixed }
		o.DefaultTimezone = "America/New_York"
	})
	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)
	return h
}

func (h *libHarness) newSession() *libHarness {
	h.t.Helper()
	// Log in again to get a session without any profile unlock grants.
	req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"household-pass-2026"}`)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		h.t.Fatalf("second login status = %d", rec.Code)
	}
	var body SessionResponseBody
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return &libHarness{t: h.t, srv: h.srv, cookie: rec.Result().Cookies()[0], csrf: body.CSRFToken}
}

func (h *libHarness) do(method, path, body string) *httptest.ResponseRecorder {
	req := newLocalRequest(method, path, body)
	req.AddCookie(h.cookie)
	if method != http.MethodGet {
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-CSRF-Token", h.csrf)
	}
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (h *libHarness) must(method, path, body string, want int, out any) {
	h.t.Helper()
	rec := h.do(method, path, body)
	if rec.Code != want {
		h.t.Fatalf("%s %s = %d, want %d (body=%s)", method, path, rec.Code, want, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			h.t.Fatalf("decode %s %s: %v (body=%s)", method, path, err, rec.Body.String())
		}
	}
}

func (h *libHarness) profile(name, pin string) ProfileDTO {
	h.t.Helper()
	body := `{"name":"` + name + `","kind":"individual"`
	if pin != "" {
		body += `,"pin":"` + pin + `"`
	}
	body += `}`
	var p ProfileDTO
	h.must(http.MethodPost, "/api/profiles", body, http.StatusCreated, &p)
	return p
}

type seedEp struct {
	season, num int64
	air         string
}

// seedTitle inserts a title (and optional episodes) directly via sqlc.
func (h *libHarness) seedTitle(id, typ, name, seriesStatus string, hydrated bool, eps ...seedEp) map[string]string {
	h.t.Helper()
	ctx := context.Background()
	q := h.srv.db.WriteQueries()
	params := sqlc.UpsertMediaTitleParams{
		ID: id, Type: typ, Title: name, MetadataJson: "{}", FetchedAt: "2026-06-01T00:00:00Z",
	}
	if seriesStatus != "" {
		params.SeriesStatus = sql.NullString{String: seriesStatus, Valid: true}
	}
	if hydrated {
		params.EpisodesFetchedAt = sql.NullString{String: "2026-06-01T00:00:00Z", Valid: true}
	}
	if _, err := q.UpsertMediaTitle(ctx, params); err != nil {
		h.t.Fatalf("seed title: %v", err)
	}
	ids := map[string]string{}
	for _, e := range eps {
		epID := id + "-" + itoa(e.season) + "x" + itoa(e.num)
		p := sqlc.UpsertEpisodeParams{ID: epID, TitleID: id, SeasonNumber: e.season, EpisodeNumber: e.num, Name: "Ep " + itoa(e.num)}
		if e.air != "" {
			p.AirDate = sql.NullString{String: e.air, Valid: true}
		}
		if _, err := q.UpsertEpisode(ctx, p); err != nil {
			h.t.Fatalf("seed episode: %v", err)
		}
		ids[itoa(e.season)+"x"+itoa(e.num)] = epID
	}
	return ids
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (h *libHarness) library(profileID, query string) ListLibraryOutputBody {
	h.t.Helper()
	var out ListLibraryOutputBody
	h.must(http.MethodGet, "/api/profiles/"+profileID+"/library"+query, "", http.StatusOK, &out)
	return out
}

type ListLibraryOutputBody struct {
	Items  []LibraryItemDTO `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
	Counts map[string]int   `json:"counts"`
}

type listHistoryBody struct {
	Items  []WatchEventDTO `json:"items"`
	Total  int64           `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}

func (h *libHarness) history(profileID, query string) listHistoryBody {
	h.t.Helper()
	var out listHistoryBody
	h.must(http.MethodGet, "/api/profiles/"+profileID+"/history"+query, "", http.StatusOK, &out)
	return out
}

func TestLibraryHistoryAPI_ManualBatchCorrectionAndHome(t *testing.T) {
	h := newLibHarness(t)
	alex := h.profile("Alex", "")
	base := "/api/profiles/" + alex.ID

	eps := h.seedTitle("show-1", "tv", "Ongoing Show", "returning", true,
		seedEp{0, 1, "2019-01-01"}, // special, excluded
		seedEp{1, 1, "2026-05-01"}, seedEp{1, 2, "2026-05-08"}, seedEp{1, 3, "2026-05-15"},
		seedEp{1, 4, "2026-06-22"}, // unreleased
	)

	// Watchlist membership + rating validation.
	var item LibraryItemDTO
	h.must(http.MethodPut, base+"/library/show-1", `{"in_watchlist":true,"rating":8,"notes":"hype"}`, http.StatusOK, &item)
	if item.Status != "want_to_watch" || !item.InWatchlist || item.Rating == nil || *item.Rating != 8 || item.Notes != "hype" {
		t.Fatalf("unexpected item after PUT: %+v", item)
	}
	if item.Progress.TotalEpisodes != 4 || item.Progress.ReleasedEpisodes != 3 {
		t.Fatalf("progress = %+v, want total 4 (specials excluded) released 3", item.Progress)
	}
	for _, bad := range []string{`{"rating":0}`, `{"rating":11}`, `{"status_override":"favorites"}`} {
		rec := h.do(http.MethodPut, base+"/library/show-1", bad)
		if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 4xx validation error", bad, rec.Code)
		}
	}
	h.must(http.MethodPut, base+"/library/missing-title", `{}`, http.StatusNotFound, nil)

	// Manual single events: date-only vs exact precision.
	var created CreateHistoryOutput
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-1","episode_id":"`+eps["1x1"]+`","watched_date":"2026-06-01"}`, http.StatusCreated, &created.Body)
	e1 := created.Body.Event
	if e1.WatchedDate != "2026-06-01" || e1.WatchedAt != "" || e1.Precision != "date" || e1.Source != "manual" || e1.State != "active" {
		t.Fatalf("date-only event = %+v", e1)
	}
	if created.Body.Library.Status != "watching" || created.Body.Library.Progress.WatchedEpisodes != 1 {
		t.Fatalf("library after first event = %+v", created.Body.Library)
	}
	if !created.Body.Library.InWatchlist {
		t.Error("watching must not clear watchlist membership")
	}
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-1","episode_id":"`+eps["1x2"]+`","watched_at":"2026-06-02T01:30:00Z"}`, http.StatusCreated, &created.Body)
	e2 := created.Body.Event
	if e2.Precision != "exact" || e2.WatchedAt != "2026-06-02T01:30:00Z" || e2.WatchedDate != "2026-06-01" {
		t.Fatalf("exact event = %+v (watched_date must project into America/New_York)", e2)
	}

	// Validation errors.
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-1","watched_date":"2026-06-01"}`, http.StatusBadRequest, nil)
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-1","episode_id":"`+eps["1x3"]+`","watched_date":"2026-06-16"}`, http.StatusBadRequest, nil)
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-1","episode_id":"nope"}`, http.StatusNotFound, nil)

	// Batch: all released. E1/E2 already watched; special and unreleased excluded.
	var batch BatchHistoryOutput
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"show-1","scope":"all_released"}`, http.StatusOK, &batch.Body)
	if batch.Body.MarkedCount != 1 || batch.Body.AlreadyWatched != 2 || batch.Body.SkippedUnreleased != 1 {
		t.Fatalf("batch = %+v", batch.Body)
	}
	if batch.Body.Library.Status != "caught_up" || batch.Body.Library.Progress.WatchedEpisodes != 3 || batch.Body.Library.NextEpisode != nil {
		t.Fatalf("library after batch = %+v", batch.Body.Library)
	}
	// Idempotent.
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"show-1","scope":"all_released"}`, http.StatusOK, &batch.Body)
	if batch.Body.MarkedCount != 0 || batch.Body.AlreadyWatched != 3 {
		t.Fatalf("second batch = %+v", batch.Body)
	}
	if got := h.history(alex.ID, "").Total; got != 3 {
		t.Fatalf("active history total = %d, want 3", got)
	}

	// Tabs: watchlist is independent of completion status.
	lib := h.library(alex.ID, "?tab=caught_up")
	if lib.Total != 1 || lib.Items[0].TitleID != "show-1" {
		t.Fatalf("caught_up tab = %+v", lib)
	}
	if h.library(alex.ID, "?tab=want_to_watch").Total != 0 {
		t.Error("caught-up show must leave want_to_watch tab")
	}
	if h.library(alex.ID, "?watchlist=true").Total != 1 {
		t.Error("show must remain in the watchlist filter")
	}
	if h.library(alex.ID, "").Counts["caught_up"] != 1 {
		t.Error("counts.caught_up should be 1")
	}

	// Append-only correction.
	var corr PatchHistoryOutput
	h.must(http.MethodPatch, "/api/history/"+e1.ID, `{"watched_date":"2026-05-30"}`, http.StatusOK, &corr.Body)
	if corr.Body.SupersededID != e1.ID || corr.Body.Event.Source != "correction" || corr.Body.Event.WatchedDate != "2026-05-30" || corr.Body.Event.ID == e1.ID {
		t.Fatalf("correction = %+v", corr.Body)
	}
	if corr.Body.Library.Progress.WatchedEpisodes != 3 {
		t.Fatalf("correction must not change progress: %+v", corr.Body.Library.Progress)
	}
	all := h.history(alex.ID, "?include_inactive=true")
	if all.Total != 4 {
		t.Fatalf("include_inactive total = %d, want 4", all.Total)
	}
	var orig *WatchEventDTO
	for i := range all.Items {
		if all.Items[i].ID == e1.ID {
			orig = &all.Items[i]
		}
	}
	if orig == nil || orig.SupersededByID != corr.Body.Event.ID || orig.State != "superseded" || orig.WatchedDate != "2026-06-01" {
		t.Fatalf("original row = %+v", orig)
	}
	if got := h.history(alex.ID, ""); got.Total != 3 {
		t.Fatalf("active history after correction total = %d, want 3", got.Total)
	}
	row, err := h.srv.db.ReadQueries().GetWatchEvent(context.Background(), e1.ID)
	if err != nil || !row.SupersededByID.Valid || row.SupersededByID.String != corr.Body.Event.ID || row.WatchedDate != "2026-06-01" || row.Source != "manual" {
		t.Fatalf("original row mutated or missing: %+v err=%v", row, err)
	}
	// Superseded rows cannot be edited or voided again.
	h.must(http.MethodPatch, "/api/history/"+e1.ID, `{"watched_date":"2026-05-29"}`, http.StatusConflict, nil)
	h.must(http.MethodDelete, "/api/history/"+e1.ID, "", http.StatusConflict, nil)
	h.must(http.MethodPatch, "/api/history/"+corr.Body.Event.ID, `{}`, http.StatusBadRequest, nil)

	// Void tombstone preserves the row and reverts progress.
	h.must(http.MethodDelete, "/api/history/"+corr.Body.Event.ID, "", http.StatusNoContent, nil)
	h.must(http.MethodDelete, "/api/history/"+corr.Body.Event.ID, "", http.StatusNoContent, nil) // idempotent
	h.must(http.MethodPatch, "/api/history/"+corr.Body.Event.ID, `{"watched_date":"2026-05-29"}`, http.StatusConflict, nil)
	voided, err := h.srv.db.ReadQueries().GetWatchEvent(context.Background(), corr.Body.Event.ID)
	if err != nil || !voided.VoidedAt.Valid {
		t.Fatalf("voided row = %+v err=%v", voided, err)
	}
	if got := h.history(alex.ID, ""); got.Total != 2 {
		t.Fatalf("active history after void total = %d, want 2", got.Total)
	}
	var after LibraryItemDTO
	h.must(http.MethodGet, base+"/library/show-1", "", http.StatusOK, &after)
	if len(after.WatchedEpisodeIDs) != 2 {
		t.Fatalf("watched_episode_ids = %v, want 2 ids", after.WatchedEpisodeIDs)
	}
	if after.Status != "watching" || after.Progress.WatchedEpisodes != 2 || after.NextEpisode == nil || after.NextEpisode.EpisodeID != eps["1x1"] {
		t.Fatalf("library after void = %+v", after)
	}

	// Home: continue watching with next episode + newly aired.
	var home HomeOutput
	h.must(http.MethodGet, base+"/home", "", http.StatusOK, &home.Body)
	if len(home.Body.ContinueWatching) != 1 || home.Body.ContinueWatching[0].NextEpisode == nil {
		t.Fatalf("continue watching = %+v", home.Body.ContinueWatching)
	}
	if home.Body.Today != "2026-06-15" {
		t.Errorf("home today = %q", home.Body.Today)
	}
	if len(home.Body.NewlyAired) != 0 { // all aired episodes are older than 14 days
		t.Fatalf("newly aired = %+v, want none", home.Body.NewlyAired)
	}
	h.seedTitle("show-1", "tv", "Ongoing Show", "returning", true, seedEp{1, 5, "2026-06-12"})
	h.must(http.MethodGet, base+"/home", "", http.StatusOK, &home.Body)
	if len(home.Body.NewlyAired) != 1 || home.Body.NewlyAired[0].AirDate != "2026-06-12" || home.Body.NewlyAired[0].EpisodeNumber != 5 {
		t.Fatalf("newly aired = %+v", home.Body.NewlyAired)
	}

	// DELETE library entry preserves history.
	h.must(http.MethodDelete, base+"/library/show-1", "", http.StatusNoContent, nil)
	if h.library(alex.ID, "").Total != 0 {
		t.Error("library entry should be gone")
	}
	if h.history(alex.ID, "").Total != 2 {
		t.Error("history must survive library entry deletion")
	}
}

func TestLibraryHistoryAPI_ChronologicalExactPrecision(t *testing.T) {
	h := newLibHarness(t)
	profile := h.profile("Alex", "")
	h.seedTitle("precision-movie", "movie", "A Film", "", false)
	path := "/api/profiles/" + profile.ID + "/history"
	h.must(http.MethodPost, path, `{"title_id":"precision-movie","watched_at":"2026-06-02T01:30:00.123456789Z"}`, http.StatusCreated, nil)
	h.must(http.MethodPost, path, `{"title_id":"precision-movie","watched_at":"2026-06-02T01:30:00Z"}`, http.StatusCreated, nil)
	h.must(http.MethodPost, path, `{"title_id":"precision-movie","watched_date":"2026-06-01"}`, http.StatusCreated, nil)
	items := h.history(profile.ID, "").Items
	if len(items) != 3 {
		t.Fatalf("history items = %d, want 3", len(items))
	}
	for i, want := range []string{"2026-06-02T01:30:00.123456789Z", "2026-06-02T01:30:00Z", ""} {
		if items[i].WatchedDate != "2026-06-01" || items[i].WatchedAt != want {
			t.Errorf("history item %d = %+v, want local June 1 and instant %q", i, items[i], want)
		}
	}
}

func TestLibraryHistoryAPI_HistoricalBatchUsesViewingDate(t *testing.T) {
	for _, tc := range []struct {
		name, scopeFields string
	}{
		{"season", `"scope":"season","season_number":1`},
		{"all released", `"scope":"all_released"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLibHarness(t)
			profile := h.profile("Alex", "")
			episodes := h.seedTitle("historical", "tv", "Historical", "ended", true,
				seedEp{1, 1, "2026-06-05"}, seedEp{1, 2, "2026-06-12"})
			path := "/api/profiles/" + profile.ID + "/history/batch"
			prefix := `{"title_id":"historical",` + tc.scopeFields + `,"watched_date":`
			h.must(http.MethodPost, path, prefix+`"2026-06-16"}`, http.StatusBadRequest, nil)
			var batch BatchHistoryOutput
			h.must(http.MethodPost, path, prefix+`"2026-06-08"}`, http.StatusOK, &batch.Body)
			if batch.Body.MarkedCount != 1 || batch.Body.SkippedUnreleased != 1 {
				t.Fatalf("historical batch = %+v, want one marked and one skipped", batch.Body)
			}
			if next := batch.Body.Library.NextEpisode; next == nil || next.EpisodeID != episodes["1x2"] {
				t.Errorf("next episode = %+v, want the later episode", next)
			}
			items := h.history(profile.ID, "").Items
			if len(items) != 1 || items[0].EpisodeID != episodes["1x1"] || items[0].WatchedDate != "2026-06-08" {
				t.Fatalf("historical batch events = %+v, want only the first episode on June 8", items)
			}
		})
	}
}

func TestLibraryHistoryAPI_CorrectionPreservesProviderAttribution(t *testing.T) {
	h := newLibHarness(t)
	profile := h.profile("Alex", "")
	h.seedTitle("film", "movie", "A Film", "", false)
	ctx := context.Background()
	q := h.srv.db.WriteQueries()
	provider, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
		ID: "test-provider", DisplayName: "Test Provider", HomeUrl: "https://example.com", IsActive: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	providerID := sql.NullString{String: provider.ID, Valid: true}
	key := sql.NullString{String: "provider-viewing-key", Valid: true}
	original, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
		ID: "provider-event", ProfileID: sql.NullString{String: profile.ID, Valid: true},
		TitleID: "film", ProviderID: providerID, Source: "import",
		ExternalEventKey: key, WatchedDate: "2026-06-01", CompletionState: "completed",
		CreatedAt: "2026-06-02T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	var correction PatchHistoryOutput
	h.must(http.MethodPatch, "/api/history/"+original.ID, `{"watched_date":"2026-06-02"}`, http.StatusOK, &correction.Body)

	reader := h.srv.db.ReadQueries()
	replacement, err := reader.GetWatchEvent(ctx, correction.Body.Event.ID)
	if err != nil || replacement.ProviderID != providerID || replacement.ExternalEventKey.Valid ||
		replacement.SupersededByID.Valid || replacement.VoidedAt.Valid || replacement.Source != "correction" {
		t.Fatalf("replacement = %+v, err=%v, want active correction with provider and no import key", replacement, err)
	}
	preserved, err := reader.GetWatchEvent(ctx, original.ID)
	original.SupersededByID = sql.NullString{String: replacement.ID, Valid: true}
	if err != nil || preserved != original {
		t.Fatalf("superseded original = %+v, err=%v, want %+v", preserved, err, original)
	}
}

func TestLibraryHistoryAPI_HydrationGuardAndCompletion(t *testing.T) {
	h := newLibHarness(t)
	alex := h.profile("Alex", "")
	base := "/api/profiles/" + alex.ID

	// Unhydrated ended series: every cached episode watched must not complete.
	un := h.seedTitle("ended-unhydrated", "tv", "Pending Show", "ended", false,
		seedEp{1, 1, "2020-01-01"}, seedEp{1, 2, "2020-01-08"})
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"ended-unhydrated","scope":"all_released"}`, http.StatusConflict, nil)
	var batch BatchHistoryOutput
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"ended-unhydrated","scope":"selected","episode_ids":["`+un["1x1"]+`","`+un["1x2"]+`"]}`, http.StatusOK, &batch.Body)
	if batch.Body.Library.Status != "watching" || batch.Body.Library.EpisodesHydrated {
		t.Fatalf("unhydrated library = %+v, want watching and never caught_up/completed", batch.Body.Library)
	}
	// Once hydrated the same history completes.
	if _, err := h.srv.db.WriteQueries().UpdateMediaTitleEpisodesFetchedAt(context.Background(), sqlc.UpdateMediaTitleEpisodesFetchedAtParams{
		SeriesStatus: sql.NullString{String: "ended", Valid: true}, EpisodesFetchedAt: sql.NullString{String: "2026-06-10T00:00:00Z", Valid: true}, ID: "ended-unhydrated",
	}); err != nil {
		t.Fatal(err)
	}
	var item LibraryItemDTO
	h.must(http.MethodGet, base+"/library/ended-unhydrated", "", http.StatusOK, &item)
	if item.Status != "completed" {
		t.Fatalf("hydrated ended series status = %q, want completed", item.Status)
	}

	// Ongoing series: caught_up, then explicit override.
	h.seedTitle("ongoing", "tv", "Ongoing", "returning", true,
		seedEp{1, 1, "2026-01-01"}, seedEp{1, 2, "2026-12-01"})
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"ongoing","scope":"season","season_number":1}`, http.StatusOK, &batch.Body)
	if batch.Body.MarkedCount != 1 || batch.Body.SkippedUnreleased != 1 || batch.Body.Library.Status != "caught_up" {
		t.Fatalf("season batch = %+v", batch.Body)
	}
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"ongoing","scope":"season","season_number":9}`, http.StatusNotFound, nil)
	h.must(http.MethodPut, base+"/library/ongoing", `{"status_override":"paused","in_watchlist":true,"favorite":true}`, http.StatusOK, &item)
	if item.Status != "paused" || item.DerivedStatus != "caught_up" {
		t.Fatalf("override item = %+v", item)
	}
	if h.library(alex.ID, "?tab=paused").Total != 1 || h.library(alex.ID, "?tab=favorites").Total != 1 {
		t.Error("paused + favorites tabs should both contain the title")
	}

	// Dismissal hides from other tabs and keeps dismissed_at stable.
	h.must(http.MethodPut, base+"/library/ongoing", `{"dismissed":true}`, http.StatusOK, &item)
	first := item.DismissedAt
	if first == "" || h.library(alex.ID, "?tab=dismissed").Total != 1 || h.library(alex.ID, "").Total != 1 {
		t.Fatalf("dismissed handling: %+v", item)
	}
	h.must(http.MethodPut, base+"/library/ongoing", `{"dismissed":true,"rating":3}`, http.StatusOK, &item)
	if item.DismissedAt != first {
		t.Errorf("dismissed_at changed: %q -> %q", first, item.DismissedAt)
	}

	// Movies.
	h.seedTitle("movie-1", "movie", "A Film", "", false)
	var created CreateHistoryOutput
	h.must(http.MethodPost, base+"/history", `{"title_id":"movie-1","episode_id":"x"}`, http.StatusBadRequest, nil)
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"movie-1","scope":"all_released"}`, http.StatusBadRequest, nil)
	h.must(http.MethodPost, base+"/history", `{"title_id":"movie-1"}`, http.StatusCreated, &created.Body)
	if created.Body.Library.Status != "completed" || !created.Body.Library.Progress.MovieWatched || created.Body.Event.WatchedDate != "2026-06-15" {
		t.Fatalf("movie event = %+v", created.Body)
	}
	if h.library(alex.ID, "?tab=completed&type=movie&q=film").Total != 1 {
		t.Error("completed movie filter failed")
	}
	// Pagination.
	page := h.library(alex.ID, "?limit=1&offset=1")
	if page.Total < 2 || len(page.Items) != 1 || page.Limit != 1 || page.Offset != 1 {
		t.Fatalf("pagination = %+v", page)
	}
}

func TestLibraryHistoryAPI_UnreleasedEpisodesBlockSeriesCompletion(t *testing.T) {
	for _, tc := range []struct {
		status, airDate, want string
	}{
		{"ended", "2026-06-22", "watching"},
		{"canceled", "", "watching"},
		{"returning", "2026-06-08", "caught_up"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			h := newLibHarness(t)
			profile := h.profile("Alex", "")
			path := "/api/profiles/" + profile.ID + "/history/batch"
			episodes := h.seedTitle(tc.status, "tv", tc.status, tc.status, true,
				seedEp{1, 1, "2026-06-01"}, seedEp{1, 2, tc.airDate})
			var batch BatchHistoryOutput
			h.must(http.MethodPost, path, `{"title_id":"`+tc.status+`","scope":"selected","episode_ids":["`+episodes["1x1"]+`","`+episodes["1x2"]+`"]}`, http.StatusOK, &batch.Body)
			if batch.Body.MarkedCount != 2 || batch.Body.Library.DerivedStatus != tc.want {
				t.Fatalf("batch = %+v, want two recorded viewings and derived status %q", batch.Body, tc.want)
			}
		})
	}
}

func TestLibraryHistoryAPI_ProfileAuthorization(t *testing.T) {
	h := newLibHarness(t)
	locked := h.profile("Jordan", "2580")
	h.profile("Open", "")
	h.seedTitle("movie-1", "movie", "A Film", "", false)

	// Unlock Jordan in this session and create a watch event + library entry.
	h.must(http.MethodPost, "/api/profiles/"+locked.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	base := "/api/profiles/" + locked.ID
	var created CreateHistoryOutput
	h.must(http.MethodPost, base+"/history", `{"title_id":"movie-1"}`, http.StatusCreated, &created.Body)
	eventID := created.Body.Event.ID
	h.must(http.MethodPut, base+"/library/movie-1", `{"in_watchlist":true}`, http.StatusOK, nil)

	// A second session never unlocked Jordan: every route must be 403.
	other := h.newSession()
	cases := []struct {
		method, path, body string
	}{
		{http.MethodGet, base + "/library", ""},
		{http.MethodGet, base + "/library/movie-1", ""},
		{http.MethodPut, base + "/library/movie-1", `{"favorite":true}`},
		{http.MethodDelete, base + "/library/movie-1", ""},
		{http.MethodGet, base + "/home", ""},
		{http.MethodGet, base + "/history", ""},
		{http.MethodPost, base + "/history", `{"title_id":"movie-1"}`},
		{http.MethodPost, base + "/history/batch", `{"title_id":"movie-1","scope":"all_released"}`},
		{http.MethodPatch, "/api/history/" + eventID, `{"watched_date":"2026-06-01"}`},
		{http.MethodDelete, "/api/history/" + eventID, ""},
	}
	for _, tc := range cases {
		t.Run("locked "+tc.method+" "+tc.path, func(t *testing.T) {
			rec := other.do(tc.method, tc.path, tc.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
			}
		})
	}
	// Nothing was mutated by the denied calls.
	row, err := h.srv.db.ReadQueries().GetWatchEvent(context.Background(), eventID)
	if err != nil || row.VoidedAt.Valid || row.SupersededByID.Valid {
		t.Fatalf("locked profile event mutated: %+v err=%v", row, err)
	}
	var item LibraryItemDTO
	h.must(http.MethodGet, base+"/library/movie-1", "", http.StatusOK, &item)
	if item.Favorite || !item.InWatchlist {
		t.Fatalf("locked profile library mutated: %+v", item)
	}

	// The unlocked session may still correct and void.
	h.must(http.MethodPatch, "/api/history/"+eventID, `{"watched_date":"2026-06-01"}`, http.StatusOK, nil)

	// Unknown ids.
	h.must(http.MethodGet, "/api/profiles/missing/library", "", http.StatusNotFound, nil)
	h.must(http.MethodPatch, "/api/history/missing", `{"watched_date":"2026-06-01"}`, http.StatusNotFound, nil)
	h.must(http.MethodDelete, "/api/history/missing", "", http.StatusNotFound, nil)
}

func TestLibraryHistoryAPI_UnauthenticatedAndCSRF(t *testing.T) {
	h := newLibHarness(t)
	alex := h.profile("Alex", "")
	h.seedTitle("movie-1", "movie", "A Film", "", false)
	base := "/api/profiles/" + alex.ID

	routes := []struct{ method, path, body string }{
		{http.MethodGet, base + "/library", ""},
		{http.MethodPut, base + "/library/movie-1", `{}`},
		{http.MethodDelete, base + "/library/movie-1", ""},
		{http.MethodGet, base + "/home", ""},
		{http.MethodGet, base + "/history", ""},
		{http.MethodPost, base + "/history", `{"title_id":"movie-1"}`},
		{http.MethodPost, base + "/history/batch", `{"title_id":"movie-1","scope":"all_released"}`},
		{http.MethodPatch, "/api/history/some-id", `{"watched_date":"2026-06-01"}`},
		{http.MethodDelete, "/api/history/some-id", ""},
	}
	for _, tc := range routes {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := newLocalRequest(tc.method, tc.path, tc.body)
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			rec := httptest.NewRecorder()
			h.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
			}
			if tc.method == http.MethodGet {
				return
			}
			// Authenticated but missing CSRF token must be rejected.
			req = newLocalRequest(tc.method, tc.path, tc.body)
			req.AddCookie(h.cookie)
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec = httptest.NewRecorder()
			h.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("missing CSRF status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
			}
		})
	}
	if strings.Contains(h.do(http.MethodGet, base+"/library", "").Body.String(), "pin_hash") {
		t.Error("library response leaked pin_hash")
	}
}

func TestLibraryEntry_LastWatchedSeasonAndAsOfDate(t *testing.T) {
	// 2026-06-16 02:00 UTC is 2026-06-15 22:00 America/New_York.
	fixed := time.Date(2026, 6, 16, 2, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(o *ServerOptions) {
		o.Now = func() time.Time { return fixed }
		o.DefaultTimezone = "America/New_York"
	})
	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)

	prof := h.profile("Jordan", "")
	eps := h.seedTitle("show-recency", "tv", "Recency Show", "returning", true,
		seedEp{0, 1, "2026-01-01"},
		seedEp{1, 1, "2026-01-10"},
		seedEp{1, 2, "2026-01-17"},
		seedEp{2, 1, "2026-02-10"},
		seedEp{2, 2, "2026-02-17"},
		seedEp{3, 1, "2026-03-10"},
		seedEp{3, 2, "2026-03-17"},
	)
	base := "/api/profiles/" + prof.ID

	// Add to watchlist without watch events: as_of_date uses household timezone (2026-06-15, not UTC 2026-06-16).
	var item LibraryItemDTO
	h.must(http.MethodPut, base+"/library/show-recency", `{"in_watchlist":true}`, http.StatusOK, &item)
	if item.AsOfDate != "2026-06-15" {
		t.Fatalf("as_of_date = %q, want 2026-06-15", item.AsOfDate)
	}
	if item.LastWatchedSeasonNumber != nil {
		t.Fatalf("last_watched_season_number = %v, want nil before any regular watch", *item.LastWatchedSeasonNumber)
	}

	// Watching a Season 0 special must not set last_watched_season_number.
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-recency","episode_id":"`+eps["0x1"]+`","watched_date":"2026-06-12"}`, http.StatusCreated, nil)
	h.must(http.MethodGet, base+"/library/show-recency", "", http.StatusOK, &item)
	if item.LastWatchedSeasonNumber != nil {
		t.Fatalf("after special watch, last_watched_season_number = %v, want nil", *item.LastWatchedSeasonNumber)
	}

	// Watch S3E2 on 2026-06-10 -> season 3.
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-recency","episode_id":"`+eps["3x2"]+`","watched_date":"2026-06-10"}`, http.StatusCreated, nil)
	h.must(http.MethodGet, base+"/library/show-recency", "", http.StatusOK, &item)
	if item.LastWatchedSeasonNumber == nil || *item.LastWatchedSeasonNumber != 3 {
		t.Fatalf("after S3E2 watch, last_watched_season_number = %v, want 3", item.LastWatchedSeasonNumber)
	}

	// Backfill S1E1 on an earlier date (2026-06-05) -> still season 3.
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-recency","episode_id":"`+eps["1x1"]+`","watched_date":"2026-06-05"}`, http.StatusCreated, nil)
	h.must(http.MethodGet, base+"/library/show-recency", "", http.StatusOK, &item)
	if item.LastWatchedSeasonNumber == nil || *item.LastWatchedSeasonNumber != 3 {
		t.Fatalf("after earlier S1E1 watch, last_watched_season_number = %v, want 3", item.LastWatchedSeasonNumber)
	}

	// Watch S2E1 on 2026-06-10 with an exact watched_at timestamp -> season 2 wins on same watched_date.
	var s2Event struct {
		Event WatchEventDTO `json:"event"`
	}
	h.must(http.MethodPost, base+"/history", `{"title_id":"show-recency","episode_id":"`+eps["2x1"]+`","watched_at":"2026-06-10T20:00:00Z"}`, http.StatusCreated, &s2Event)
	h.must(http.MethodGet, base+"/library/show-recency", "", http.StatusOK, &item)
	if item.LastWatchedSeasonNumber == nil || *item.LastWatchedSeasonNumber != 2 {
		t.Fatalf("after same-day exact S2E1 watch, last_watched_season_number = %v, want 2", item.LastWatchedSeasonNumber)
	}

	// Voiding the S2E1 event reverts last_watched_season_number back to 3.
	h.must(http.MethodDelete, "/api/history/"+s2Event.Event.ID, "", http.StatusNoContent, nil)
	h.must(http.MethodGet, base+"/library/show-recency", "", http.StatusOK, &item)
	if item.LastWatchedSeasonNumber == nil || *item.LastWatchedSeasonNumber != 3 {
		t.Fatalf("after voiding S2E1, last_watched_season_number = %v, want 3", item.LastWatchedSeasonNumber)
	}

	// Batch mark up_to_episode S2E2 on 2026-06-14 creates same-timestamp events for S1 and S2;
	// tie-breaking by higher season picks season 2.
	h.must(http.MethodPost, base+"/history/batch", `{"title_id":"show-recency","scope":"up_to_episode","episode_id":"`+eps["2x2"]+`","watched_date":"2026-06-14"}`, http.StatusOK, nil)
	h.must(http.MethodGet, base+"/library/show-recency", "", http.StatusOK, &item)
	if item.LastWatchedSeasonNumber == nil || *item.LastWatchedSeasonNumber != 2 {
		t.Fatalf("after batch up_to_episode S2E2, last_watched_season_number = %v, want 2", item.LastWatchedSeasonNumber)
	}
}

func TestDeriveItem_LastWatchedSeasonOrdering(t *testing.T) {
	row := sqlc.ListLibraryRowsByProfileRow{
		TitleID:   "t1",
		TitleType: "tv",
		TitleName: "Test Show",
	}
	eps := []library.Episode{
		{ID: "ep-0-1", SeasonNumber: 0, EpisodeNumber: 1, AirDate: "2026-01-01"},
		{ID: "ep-1-1", SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-01-10"},
		{ID: "ep-2-1", SeasonNumber: 2, EpisodeNumber: 1, AirDate: "2026-02-10"},
		{ID: "ep-3-1", SeasonNumber: 3, EpisodeNumber: 1, AirDate: "2026-03-10"},
	}

	// Same watched_date, no watched_at: later created_at wins; in_progress and season 0 ignored.
	events := []sqlc.WatchEvent{
		{ID: "ev-1", EpisodeID: sql.NullString{String: "ep-1-1", Valid: true}, WatchedDate: "2026-06-10", CompletionState: "completed", CreatedAt: "2026-06-10T10:00:00Z"},
		{ID: "ev-2", EpisodeID: sql.NullString{String: "ep-2-1", Valid: true}, WatchedDate: "2026-06-10", CompletionState: "completed", CreatedAt: "2026-06-10T11:00:00Z"},
		{ID: "ev-3", EpisodeID: sql.NullString{String: "ep-3-1", Valid: true}, WatchedDate: "2026-06-12", CompletionState: "in_progress", CreatedAt: "2026-06-12T12:00:00Z"},
		{ID: "ev-4", EpisodeID: sql.NullString{String: "ep-0-1", Valid: true}, WatchedDate: "2026-06-13", CompletionState: "completed", CreatedAt: "2026-06-13T12:00:00Z"},
	}
	got := deriveItem(row, eps, events, "2026-06-15")
	if got.asOfDate != "2026-06-15" {
		t.Fatalf("asOfDate = %q, want 2026-06-15", got.asOfDate)
	}
	if got.lastWatchedSeason == nil || *got.lastWatchedSeason != 2 {
		t.Fatalf("lastWatchedSeason = %v, want 2", got.lastWatchedSeason)
	}
}
