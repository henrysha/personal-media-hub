package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/importers"
)

func seedImportTitles(t *testing.T, srv *Server) (parasiteID, squidID, squidEp1ID, cloneWarsID string) {
	t.Helper()
	ctx := context.Background()
	now := "2025-01-01T00:00:00Z"
	parasiteID = uuid.NewString()
	squidID = uuid.NewString()
	squidEp1ID = uuid.NewString()
	cloneWarsID = uuid.NewString()

	err := srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: parasiteID, Type: "movie", TmdbID: sql.NullInt64{Int64: 496243, Valid: true},
			Title: "Parasite", OriginalTitle: "기생충", OriginalLanguage: "ko",
			RuntimeMinutes: sql.NullInt64{Int64: 120, Valid: true},
			MetadataJson:   "{}", FetchedAt: now,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID: parasiteID, Alias: "Parasite", NormalizedAlias: db.NormalizeAlias("Parasite"), LanguageTag: "en", Source: "tmdb",
		}); err != nil {
			return err
		}

		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: squidID, Type: "tv", TmdbID: sql.NullInt64{Int64: 93405, Valid: true},
			Title: "Squid Game", OriginalTitle: "오징어 게임", OriginalLanguage: "ko",
			MetadataJson: "{}", FetchedAt: now, EpisodesFetchedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return err
		}
		for _, a := range []string{"Squid Game", "오징어 게임"} {
			if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
				TitleID: squidID, Alias: a, NormalizedAlias: db.NormalizeAlias(a), LanguageTag: "en", Source: "tmdb",
			}); err != nil {
				return err
			}
		}
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: squidEp1ID, TitleID: squidID, SeasonNumber: 1, EpisodeNumber: 1, Name: "Red Light, Green Light",
			RuntimeSeconds: sql.NullInt64{Int64: 2700, Valid: true},
			AirDate:        sql.NullString{String: "2021-09-17", Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: uuid.NewString(), TitleID: squidID, SeasonNumber: 1, EpisodeNumber: 3, Name: "무궁화 꽃이 피던 날",
		}); err != nil {
			return err
		}

		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: cloneWarsID, Type: "tv", TmdbID: sql.NullInt64{Int64: 4194, Valid: true},
			Title: "Star Wars: The Clone Wars", MetadataJson: "{}", FetchedAt: now,
			EpisodesFetchedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID: cloneWarsID, Alias: "Star Wars: The Clone Wars", NormalizedAlias: db.NormalizeAlias("Star Wars: The Clone Wars"), LanguageTag: "en", Source: "tmdb",
		}); err != nil {
			return err
		}
		_, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID: uuid.NewString(), TitleID: cloneWarsID, SeasonNumber: 1, EpisodeNumber: 1, Name: "Ambush",
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed import titles: %v", err)
	}
	return parasiteID, squidID, squidEp1ID, cloneWarsID
}

func readImportFixture(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "testdata", "importers", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture %s: %v", p, err)
	}
	return b
}

func postMultipartImport(
	t *testing.T,
	srv *Server,
	cookie *http.Cookie,
	csrf string,
	fields map[string]string,
	filename string,
	fileData []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := fw.Write(fileData); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write multipart field %s: %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/imports", &buf)
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-CSRF-Token", csrf)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestImportsAPI_MultipartAmbiguousConfirmAndReviewQueue(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)
	parasiteID, _, _, _ := seedImportTitles(t, srv)
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)

	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Create unlocked profile.
	profRec := doAuth(http.MethodPost, "/api/profiles", `{"name":"Alex","kind":"individual"}`)
	if profRec.Code != http.StatusCreated {
		t.Fatalf("create profile status=%d body=%s", profRec.Code, profRec.Body.String())
	}
	var alex ProfileDTO
	_ = json.Unmarshal(profRec.Body.Bytes(), &alex)

	// 1. Upload ambiguous 2-col CSV via multipart (with untrusted client path traversal filename to verify filename is ignored).
	ambigCSV := readImportFixture(t, "netflix_2col_ambiguous.csv")
	rec := postMultipartImport(t, srv, cookie, csrf, map[string]string{
		"format":            "netflix_2col",
		"target_profile_id": alex.ID,
	}, "../../etc/passwd.csv", ambigCSV)
	if rec.Code != http.StatusCreated {
		t.Fatalf("ambiguous upload status=%d body=%s", rec.Code, rec.Body.String())
	}
	var job ImportJobDetailDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	if job.Status != importers.JobStatusPendingConfirmation || !job.RequiresDateOrder {
		t.Fatalf("expected pending_confirmation + requires_date_order=true, got %+v", job)
	}
	if job.ProfileID != alex.ID || job.SourceSHA256 != fmt.Sprintf("%x", sha256.Sum256(ambigCSV)) {
		t.Fatalf("file-first multipart lost profile metadata or file hash: %+v", job.ImportJobSummaryDTO)
	}
	if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
		t.Fatalf("temporary upload left behind after success: %v (err=%v)", entries, err)
	}

	// 2. Confirm MDY via POST /api/imports/{id}/confirm.
	confRec := doAuth(http.MethodPost, "/api/imports/"+job.ID+"/confirm", `{"date_order":"MDY"}`)
	if confRec.Code != http.StatusOK {
		t.Fatalf("confirm status=%d body=%s", confRec.Code, confRec.Body.String())
	}
	var confirmed ImportJobDetailDTO
	_ = json.Unmarshal(confRec.Body.Bytes(), &confirmed)
	if confirmed.Status != importers.JobStatusCompleted || confirmed.Counts.ImportedEvents != 2 {
		t.Fatalf("confirmed = %+v", confirmed)
	}

	// 3. Upload generic JSON via application/json and resolve/skip review item.
	jsonFixture := readImportFixture(t, "generic_history.json")
	req := newLocalRequest(http.MethodPost, "/api/imports?target_profile_id="+alex.ID, string(jsonFixture))
	req.AddCookie(cookie)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-CSRF-Token", csrf)
	jsonRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(jsonRec, req)
	if jsonRec.Code != http.StatusCreated {
		t.Fatalf("generic json upload status=%d body=%s", jsonRec.Code, jsonRec.Body.String())
	}
	var jsonJob ImportJobDetailDTO
	_ = json.Unmarshal(jsonRec.Body.Bytes(), &jsonJob)
	if jsonJob.Counts.ImportedEvents != 2 || jsonJob.Counts.NeedsReview != 1 {
		t.Fatalf("generic json counts = %+v", jsonJob.Counts)
	}

	// Fetch GET /api/imports/{id}?match_status=needs_review
	getRec := doAuth(http.MethodGet, "/api/imports/"+jsonJob.ID+"?match_status=needs_review", "")
	if getRec.Code != http.StatusOK {
		t.Fatalf("get import status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var filtered ImportJobDetailDTO
	_ = json.Unmarshal(getRec.Body.Bytes(), &filtered)
	if len(filtered.Records) != 1 {
		t.Fatalf("expected 1 needs_review record, got %d", len(filtered.Records))
	}

	// Resolve the needs_review record to Parasite.
	resBody, _ := json.Marshal(map[string]any{
		"resolutions": []map[string]any{
			{
				"record_id": filtered.Records[0].ID,
				"action":    "resolve",
				"title_id":  parasiteID,
			},
		},
	})
	resRec := doAuth(http.MethodPost, "/api/imports/"+jsonJob.ID+"/confirm", string(resBody))
	if resRec.Code != http.StatusOK {
		t.Fatalf("resolve status=%d body=%s", resRec.Code, resRec.Body.String())
	}
	var resolved ImportJobDetailDTO
	_ = json.Unmarshal(resRec.Body.Bytes(), &resolved)
	if resolved.Counts.NeedsReview != 0 || resolved.Counts.ImportedEvents != 3 {
		t.Fatalf("resolved counts = %+v", resolved.Counts)
	}
	skipBody := fmt.Sprintf(`{"resolutions":[{"record_id":%q,"action":"skip"}]}`, filtered.Records[0].ID)
	for _, stale := range []string{skipBody, string(resBody)} {
		r := doAuth(http.MethodPost, "/api/imports/"+jsonJob.ID+"/confirm", stale)
		if r.Code != http.StatusConflict {
			t.Fatalf("stale confirmation status=%d, want 409 (body=%s)", r.Code, r.Body.String())
		}
	}
	staleJob := doAuth(http.MethodGet, "/api/imports/"+jsonJob.ID, "")
	var latest ImportJobDetailDTO
	if err := json.Unmarshal(staleJob.Body.Bytes(), &latest); err != nil || !reflect.DeepEqual(latest.Counts, resolved.Counts) {
		t.Fatalf("stale confirmations changed counts: %+v, err=%v", latest.Counts, err)
	}
	active, err := srv.db.ReadQueries().ListActiveWatchEventsByProfile(context.Background(), sql.NullString{String: alex.ID, Valid: true})
	if err != nil {
		t.Fatal(err)
	}
	linked := 0
	for _, event := range active {
		if event.ImportRecordID.String == filtered.Records[0].ID {
			linked++
			if event.TitleID != parasiteID {
				t.Fatalf("stale confirmation changed the watch event: %+v", event)
			}
		}
	}
	for _, record := range latest.Records {
		if record.ID == filtered.Records[0].ID && (record.MatchStatus != importers.MatchStatusMatched || record.MatchedTitleID != parasiteID) {
			t.Fatalf("stale confirmation changed the import record: %+v", record)
		}
	}
	if linked != 1 {
		t.Fatalf("found %d events linked to the resolved record, want one", linked)
	}

	// List imports returns both jobs.
	listRec := doAuth(http.MethodGet, "/api/imports", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list imports status=%d", listRec.Code)
	}
	var listResp struct {
		Jobs []ImportJobSummaryDTO `json:"jobs"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Jobs) != 2 {
		t.Fatalf("len(jobs) = %d, want 2", len(listResp.Jobs))
	}
}

func TestImportsAPI_OversizedUploadReturns413(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

	// > 10 MiB payload must be rejected with 413 Request Entity Too Large.
	bigBody := strings.Repeat("a", int(importers.MaxUploadBytes)+1024)
	req := newLocalRequest(http.MethodPost, "/api/imports", bigBody)
	req.AddCookie(cookie)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-CSRF-Token", csrf)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload status = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestImportsAPI_ChunkedMultipartLimit(t *testing.T) {
	h := newLibHarness(t)
	profile := h.profile("Alex", "")
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	for _, largeFile := range []bool{true, false} {
		name := "oversized multipart epilogue"
		if largeFile {
			name = "oversized file part"
		}
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			if err := mw.WriteField("target_profile_id", profile.ID); err != nil {
				t.Fatal(err)
			}
			file, err := mw.CreateFormFile("file", "ViewingActivity.csv")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write([]byte("Title,Date\nParasite,04/22/2025\n")); err != nil {
				t.Fatal(err)
			}
			large := bytes.Repeat([]byte{' '}, int(importers.MaxUploadBytes))
			if largeFile {
				if _, err := file.Write(large); err != nil {
					t.Fatal(err)
				}
			}
			if err := mw.Close(); err != nil {
				t.Fatal(err)
			}
			if !largeFile {
				buf.Write(large)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/imports", &buf)
			req.ContentLength = -1
			req.Host = "127.0.0.1:8080"
			req.RemoteAddr = "127.0.0.1:54321"
			req.AddCookie(h.cookie)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", h.csrf)
			rec := httptest.NewRecorder()
			h.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("chunked multipart status=%d, want 413 (body=%s)", rec.Code, rec.Body.String())
			}
			files, err := os.ReadDir(tempDir)
			if err != nil || len(files) != 0 {
				t.Fatalf("temporary upload left behind: %v (err=%v)", files, err)
			}
		})
	}
	var list ListImportsOutput
	h.must(http.MethodGet, "/api/imports", "", http.StatusOK, &list.Body)
	if len(list.Body.Jobs) != 0 {
		t.Fatalf("oversized streams created jobs: %+v", list.Body.Jobs)
	}
}

func TestImportsAPI_PINLockedProfileEnforcedAcrossAllEndpoints(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie1, csrf1 := loginTestSession(t, srv, password)
	cookie2, csrf2 := loginTestSession(t, srv, password)
	seedImportTitles(t, srv)

	doAs := func(cookie *http.Cookie, csrf, method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Create a PIN-protected profile.
	profRec := doAs(cookie1, csrf1, http.MethodPost, "/api/profiles", `{"name":"Private","kind":"individual","pin":"2580"}`)
	if profRec.Code != http.StatusCreated {
		t.Fatalf("create profile status=%d", profRec.Code)
	}
	var priv ProfileDTO
	_ = json.Unmarshal(profRec.Body.Bytes(), &priv)

	ambigCSV := readImportFixture(t, "netflix_2col_ambiguous.csv")
	gdprCSV := readImportFixture(t, "netflix_gdpr.csv")

	// Session 1 (locked) attempting POST /api/imports targeting locked profile -> 403.
	rec := postMultipartImport(t, srv, cookie1, csrf1, map[string]string{
		"format":            "netflix_2col",
		"target_profile_id": priv.ID,
	}, "ViewingActivity.csv", ambigCSV)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/imports to locked profile status=%d, want 403", rec.Code)
	}

	// Session 1 (locked) attempting GDPR upload with profile_mappings pointing to locked profile -> 403.
	mappingsJSON, _ := json.Marshal(map[string]string{"Alex": priv.ID})
	rec = postMultipartImport(t, srv, cookie1, csrf1, map[string]string{
		"format":           "netflix_gdpr",
		"profile_mappings": string(mappingsJSON),
	}, "ViewingActivity.csv", gdprCSV)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GDPR POST /api/imports mapped to locked profile status=%d, want 403", rec.Code)
	}

	// Unlock profile in Session 1 only.
	if selRec := doAs(cookie1, csrf1, http.MethodPost, "/api/profiles/"+priv.ID+"/select", `{"pin":"2580"}`); selRec.Code != http.StatusOK {
		t.Fatalf("unlock profile status=%d", selRec.Code)
	}

	// Session 1 can now create the import job (pauses at pending_confirmation).
	rec = postMultipartImport(t, srv, cookie1, csrf1, map[string]string{
		"format":            "netflix_2col",
		"target_profile_id": priv.ID,
	}, "ViewingActivity.csv", ambigCSV)
	if rec.Code != http.StatusCreated {
		t.Fatalf("unlocked POST /api/imports status=%d body=%s", rec.Code, rec.Body.String())
	}
	var job ImportJobDetailDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &job)

	// Session 2 (does NOT have priv unlocked) gets 403 on GET /api/imports/{id} and POST /api/imports/{id}/confirm!
	if r := doAs(cookie2, csrf2, http.MethodGet, "/api/imports/"+job.ID, ""); r.Code != http.StatusForbidden {
		t.Fatalf("session 2 GET locked job status=%d, want 403", r.Code)
	}
	if r := doAs(cookie2, csrf2, http.MethodPost, "/api/imports/"+job.ID+"/confirm", `{"date_order":"MDY"}`); r.Code != http.StatusForbidden {
		t.Fatalf("session 2 POST confirm locked job status=%d, want 403", r.Code)
	}

	// Session 2 GET /api/imports hides the locked profile's job.
	listRec2 := doAs(cookie2, csrf2, http.MethodGet, "/api/imports", "")
	if listRec2.Code != http.StatusOK {
		t.Fatalf("session 2 list imports status=%d", listRec2.Code)
	}
	var listResp2 struct {
		Jobs []ImportJobSummaryDTO `json:"jobs"`
	}
	_ = json.Unmarshal(listRec2.Body.Bytes(), &listResp2)
	if len(listResp2.Jobs) != 0 {
		t.Fatalf("session 2 leaked locked profile job in GET /api/imports: %+v", listResp2.Jobs)
	}

	// Session 1 (unlocked) can GET and confirm the job.
	if r := doAs(cookie1, csrf1, http.MethodGet, "/api/imports/"+job.ID, ""); r.Code != http.StatusOK {
		t.Fatalf("session 1 GET job status=%d, want 200", r.Code)
	}
	if r := doAs(cookie1, csrf1, http.MethodPost, "/api/imports/"+job.ID+"/confirm", `{"date_order":"MDY"}`); r.Code != http.StatusOK {
		t.Fatalf("session 1 confirm job status=%d, want 200 (body=%s)", r.Code, r.Body.String())
	}
}

func TestImportsAPI_MixedProfilesAreFilteredBeforePagination(t *testing.T) {
	var tick atomic.Int64
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time {
			return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC).Add(time.Duration(tick.Add(1)) * time.Second)
		}
	})
	cookie, csrf := loginTestSession(t, srv, password)
	h := &libHarness{t: t, srv: srv, cookie: cookie, csrf: csrf}
	seedImportTitles(t, srv)
	public := h.profile("Alex", "")
	private := h.profile("Private", "2580")
	h.must(http.MethodPost, "/api/profiles/"+private.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)

	upload := func(fields map[string]string, data []byte) ImportJobDetailDTO {
		t.Helper()
		r := postMultipartImport(t, srv, cookie, csrf, fields, "ViewingActivity.csv", data)
		var job ImportJobDetailDTO
		if r.Code != http.StatusCreated {
			t.Fatalf("upload status=%d body=%s", r.Code, r.Body.String())
		}
		if err := json.Unmarshal(r.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		return job
	}
	publicFields := map[string]string{"target_profile_id": public.ID}
	first := upload(publicFields, []byte("Title,Date\nParasite,04/22/2025\n"))
	second := upload(publicFields, []byte("Title,Date\nParasite,04/23/2025\n"))
	mixed := upload(
		map[string]string{"profile_mappings": fmt.Sprintf(`{"Alex":%q,"Living Room TV":%q}`, public.ID, private.ID)},
		readImportFixture(t, "netflix_gdpr.csv"),
	)
	if mixed.ProfileID != "" || mixed.Counts.ImportedEvents != 3 {
		t.Fatalf("expected a mixed job with no owning profile, got %+v", mixed)
	}

	assertPage := func(query string, expectedID string) {
		t.Helper()
		var list ListImportsOutput
		h.must(http.MethodGet, "/api/imports?limit=1"+query, "", http.StatusOK, &list.Body)
		if expectedID == "" {
			if len(list.Body.Jobs) != 0 {
				t.Fatalf("expected empty page, got %+v", list.Body.Jobs)
			}
		} else if len(list.Body.Jobs) != 1 || list.Body.Jobs[0].ID != expectedID {
			t.Fatalf("expected %s, got %+v", expectedID, list.Body.Jobs)
		}
	}
	assertPage("", mixed.ID)
	h.must(http.MethodGet, "/api/imports/"+mixed.ID, "", http.StatusOK, nil)

	// Changing the PIN from another session revokes this session's old grant.
	other := h.newSession()
	other.must(http.MethodPost, "/api/profiles/"+private.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	other.must(http.MethodPatch, "/api/profiles/"+private.ID, `{"pin":"8765"}`, http.StatusOK, nil)
	h.must(http.MethodGet, "/api/imports/"+mixed.ID, "", http.StatusForbidden, nil)
	assertPage("", second.ID)
	assertPage("&offset=1", first.ID)
	assertPage("&offset=2", "")

	h.must(http.MethodPost, "/api/profiles/"+private.ID+"/select", `{"pin":"8765"}`, http.StatusOK, nil)
	assertPage("", mixed.ID)
	assertPage("&offset=1", second.ID)
	h.must(http.MethodGet, "/api/imports/"+mixed.ID, "", http.StatusOK, nil)
}

func TestImportsAPI_GDPRDurationDeterminesLibraryCompletion(t *testing.T) {
	h := newLibHarness(t)
	profile := h.profile("Alex", "")
	movieID, tvID, _, _ := seedImportTitles(t, h.srv)
	upload := func(date, movieDuration, tvDuration string) {
		t.Helper()
		data := fmt.Sprintf("Profile Name,Start Time,Duration,Title\nAlex,%s 01:00:00,%s,Parasite\nAlex,%s 02:00:00,%s,\"Squid Game: Season 1: Red Light, Green Light\"\n",
			date, movieDuration, date, tvDuration)
		r := postMultipartImport(t, h.srv, h.cookie, h.csrf,
			map[string]string{"profile_mappings": fmt.Sprintf(`{"Alex":%q}`, profile.ID)}, "ViewingActivity.csv", []byte(data))
		if r.Code != http.StatusCreated {
			t.Fatalf("upload status=%d body=%s", r.Code, r.Body.String())
		}
	}
	getLibraryItem := func(titleID string) LibraryItemDTO {
		t.Helper()
		var item LibraryItemDTO
		h.must(http.MethodGet, "/api/profiles/"+profile.ID+"/library/"+titleID, "", http.StatusOK, &item)
		return item
	}
	upload("2025-04-01", "00:02:00", "00:02:00")
	events, err := h.srv.db.ReadQueries().ListActiveWatchEventsByProfile(context.Background(), sql.NullString{String: profile.ID, Valid: true})
	if err != nil || len(events) != 2 {
		t.Fatalf("expected both GDPR events: events=%+v err=%v", events, err)
	}
	for _, event := range events {
		if event.CompletionState != "in_progress" || event.ProgressSeconds.Int64 != 120 {
			t.Fatalf("expected a two-minute partial watch event: %+v", event)
		}
	}
	if item := getLibraryItem(movieID); item.Progress.MovieWatched || item.Status == "completed" {
		t.Fatalf("movie sample completed library item: %+v", item)
	}
	if item := getLibraryItem(tvID); item.Progress.WatchedEpisodes != 0 || item.Status == "completed" {
		t.Fatalf("episode sample counted as watched: %+v", item)
	}

	// Both durations reach exactly 80% of their known runtimes.
	upload("2025-04-02", "01:36:00", "00:36:00")
	if item := getLibraryItem(movieID); !item.Progress.MovieWatched {
		t.Fatalf("movie reaching the threshold was not completed: %+v", item)
	}
	if item := getLibraryItem(tvID); item.Progress.WatchedEpisodes != 1 {
		t.Fatalf("episode reaching the threshold was not counted as watched: %+v", item)
	}
}
