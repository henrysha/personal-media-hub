package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
			MetadataJson: "{}", FetchedAt: now,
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
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write multipart field %s: %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := fw.Write(fileData); err != nil {
		t.Fatalf("write multipart file: %v", err)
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
