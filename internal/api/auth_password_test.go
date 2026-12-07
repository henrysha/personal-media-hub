package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db"
)

func postChangePassword(t *testing.T, srv *Server, cookie *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := newLocalRequest(http.MethodPost, "/api/auth/password", body)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestChangePassword_LifecyclePersistenceAndSessionRevocation(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dataDir, "db", "media.sqlite")
	database, err := db.Open(context.Background(), db.Options{
		DataDir:      dataDir,
		DatabasePath: dbPath,
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("db.Open() error: %v", err)
	}

	envPassword := "bootstrap-env-pass-2026"
	envHash, err := auth.HashPasswordWithParams(envPassword, testArgon2Params)
	if err != nil {
		t.Fatalf("HashPasswordWithParams() error: %v", err)
	}

	newSrv := func(d *db.DB) *Server {
		return NewServer(ServerOptions{
			SPAFS:                 testSPAFS(),
			DB:                    d,
			BackupDir:             filepath.Join(dataDir, "backups"),
			AppHost:               "127.0.0.1",
			AppPort:               8080,
			AuthSecret:            testAuthSecret,
			HouseholdPasswordHash: envHash,
			Argon2Params:          &testArgon2Params,
			PosterCacheDir:        filepath.Join(dataDir, "posters"),
		})
	}

	srv := newSrv(database)

	// 1. Bootstrap fallback: login succeeds with .env password when no DB override exists.
	callerCookie, callerCSRF := loginTestSession(t, srv, envPassword)
	otherCookie, _ := loginTestSession(t, srv, envPassword)

	// Confirm both sessions are initially valid.
	for name, c := range map[string]*http.Cookie{"caller": callerCookie, "other": otherCookie} {
		req := newLocalRequest(http.MethodGet, "/api/auth/session", "")
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s session initially got %d, want 200", name, rec.Code)
		}
	}

	// 2. Change password via POST /api/auth/password.
	newPassword := "updated-household-pass-2026!"
	rec := postChangePassword(t, srv, callerCookie, callerCSRF,
		`{"current_password":"`+envPassword+`","new_password":"`+newPassword+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/password status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var out struct {
		PasswordChanged bool `json:"password_changed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.PasswordChanged {
		t.Fatalf("unexpected response body: %s (err=%v)", rec.Body.String(), err)
	}

	// 3. Caller's session remains authenticated.
	reqCaller := newLocalRequest(http.MethodGet, "/api/auth/session", "")
	reqCaller.AddCookie(callerCookie)
	recCaller := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCaller, reqCaller)
	if recCaller.Code != http.StatusOK {
		t.Fatalf("caller session after password change got %d, want 200", recCaller.Code)
	}

	// 4. Other active session was revoked.
	reqOther := newLocalRequest(http.MethodGet, "/api/auth/session", "")
	reqOther.AddCookie(otherCookie)
	recOther := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOther, reqOther)
	if recOther.Code != http.StatusUnauthorized {
		t.Fatalf("other session after password change got %d, want 401", recOther.Code)
	}

	// 5. Old password is rejected on login; new password is accepted.
	loginOldReq := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+envPassword+`"}`)
	loginOldReq.Header.Set("Origin", "http://127.0.0.1:8080")
	loginOldReq.Header.Set("Sec-Fetch-Site", "same-origin")
	recOld := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOld, loginOldReq)
	if recOld.Code != http.StatusUnauthorized {
		t.Fatalf("login with old password got %d, want 401", recOld.Code)
	}

	_, _ = loginTestSession(t, srv, newPassword)

	// 6. Persistence across server restart / DB re-open (even with original .env hash).
	srv.Close()
	if err := database.Close(); err != nil {
		t.Fatalf("database.Close() error: %v", err)
	}

	reopened, err := db.Open(context.Background(), db.Options{
		DataDir:      dataDir,
		DatabasePath: dbPath,
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("reopen db.Open() error: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	restartedSrv := newSrv(reopened)
	t.Cleanup(restartedSrv.Close)

	// Old .env password still rejected after restart.
	loginOldAfterRestart := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+envPassword+`"}`)
	loginOldAfterRestart.Header.Set("Origin", "http://127.0.0.1:8080")
	loginOldAfterRestart.Header.Set("Sec-Fetch-Site", "same-origin")
	recOldRestart := httptest.NewRecorder()
	restartedSrv.Handler().ServeHTTP(recOldRestart, loginOldAfterRestart)
	if recOldRestart.Code != http.StatusUnauthorized {
		t.Fatalf("login with old password after restart got %d, want 401", recOldRestart.Code)
	}

	// New password works after restart.
	_, _ = loginTestSession(t, restartedSrv, newPassword)
}

func TestChangePassword_ValidationCSRFAndRateLimit(t *testing.T) {
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.PasswordChangeRateLimiter = auth.NewLoginRateLimiter(2, 10, time.Minute)
	})
	cookie, csrf := loginTestSession(t, srv, password)

	t.Run("missing or invalid CSRF rejected with 403", func(t *testing.T) {
		for name, token := range map[string]string{"missing": "", "invalid": "wrong-csrf-token"} {
			t.Run(name, func(t *testing.T) {
				rec := postChangePassword(t, srv, cookie, token,
					`{"current_password":"`+password+`","new_password":"new-valid-password-1"}`)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
				}
			})
		}
	})

	t.Run("short or oversized new_password rejected", func(t *testing.T) {
		recShort := postChangePassword(t, srv, cookie, csrf,
			`{"current_password":"`+password+`","new_password":"short"}`)
		if recShort.Code != http.StatusUnprocessableEntity && recShort.Code != http.StatusBadRequest {
			t.Fatalf("short password status = %d, want 400/422 (body=%s)", recShort.Code, recShort.Body.String())
		}

		oversized := strings.Repeat("a", auth.MaxPasswordLength+1)
		recLong := postChangePassword(t, srv, cookie, csrf,
			`{"current_password":"`+password+`","new_password":"`+oversized+`"}`)
		if recLong.Code != http.StatusUnprocessableEntity && recLong.Code != http.StatusBadRequest {
			t.Fatalf("oversized password status = %d, want 400/422 (body=%s)", recLong.Code, recLong.Body.String())
		}
	})

	t.Run("wrong current_password rejected with 400 and rate-limited on repeat", func(t *testing.T) {
		for i := 1; i <= 2; i++ {
			rec := postChangePassword(t, srv, cookie, csrf,
				`{"current_password":"wrong-current-pass","new_password":"new-valid-password-1"}`)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("attempt %d status = %d, want 400 (body=%s)", i, rec.Code, rec.Body.String())
			}
		}

		// 3rd attempt exceeds per-IP limit of 2 -> 429 with Retry-After.
		recLimited := postChangePassword(t, srv, cookie, csrf,
			`{"current_password":"`+password+`","new_password":"new-valid-password-1"}`)
		if recLimited.Code != http.StatusTooManyRequests {
			t.Fatalf("rate-limited status = %d, want 429 (body=%s)", recLimited.Code, recLimited.Body.String())
		}
		if recLimited.Header().Get("Retry-After") == "" {
			t.Fatalf("expected Retry-After header on 429 response")
		}
	})
}
