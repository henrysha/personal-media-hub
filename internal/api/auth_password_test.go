package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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

func TestLogin_AbortsWhenPasswordRotatedBeforeSessionInsert(t *testing.T) {
	srv, oldPassword := newTestServer(t, nil)
	adminCookie, adminCSRF := loginTestSession(t, srv, oldPassword)

	loginVerified := make(chan struct{})
	resumeLogin := make(chan struct{})
	srv.beforeAuthWrite = func(op string) {
		if op == "login" {
			close(loginVerified)
			<-resumeLogin
		}
	}

	loginRec := httptest.NewRecorder()
	loginDone := make(chan struct{})
	go func() {
		defer close(loginDone)
		req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+oldPassword+`"}`)
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		srv.Handler().ServeHTTP(loginRec, req)
	}()

	<-loginVerified

	// Rotate password while the in-flight login has already verified the old password.
	newPassword := "rotated-while-login-in-flight-2026"
	rotRec := postChangePassword(t, srv, adminCookie, adminCSRF,
		`{"current_password":"`+oldPassword+`","new_password":"`+newPassword+`"}`)
	if rotRec.Code != http.StatusOK {
		close(resumeLogin)
		<-loginDone
		t.Fatalf("password rotation status = %d, want 200 (body=%s)", rotRec.Code, rotRec.Body.String())
	}

	close(resumeLogin)
	<-loginDone

	if loginRec.Code != http.StatusUnauthorized {
		t.Fatalf("stale in-flight login status = %d, want 401 (body=%s)", loginRec.Code, loginRec.Body.String())
	}
	if len(loginRec.Result().Cookies()) != 0 {
		t.Fatalf("stale in-flight login unexpectedly set a session cookie")
	}
}

func TestChangePassword_ConcurrentOverlappingChangesAllowAtMostOne(t *testing.T) {
	srv, initialPassword := newTestServer(t, nil)
	cookieA, csrfA := loginTestSession(t, srv, initialPassword)
	cookieB, csrfB := loginTestSession(t, srv, initialPassword)

	// Barrier ensures both handlers finish Argon2id verification & hashing before
	// either enters the serialized SQLite write transaction.
	var mu sync.Mutex
	arrived := 0
	bothReady := make(chan struct{})
	srv.beforeAuthWrite = func(op string) {
		if op != "change-password" {
			return
		}
		mu.Lock()
		arrived++
		if arrived == 2 {
			close(bothReady)
		}
		mu.Unlock()
		<-bothReady
	}

	passA := "test-candidate-alpha"
	passB := "test-candidate-beta"

	bodyA, _ := json.Marshal(map[string]string{"current_password": initialPassword, "new_password": passA})
	bodyB, _ := json.Marshal(map[string]string{"current_password": initialPassword, "new_password": passB})

	var wg sync.WaitGroup
	wg.Add(2)
	var recA, recB *httptest.ResponseRecorder
	go func() {
		defer wg.Done()
		recA = postChangePassword(t, srv, cookieA, csrfA, string(bodyA))
	}()
	go func() {
		defer wg.Done()
		recB = postChangePassword(t, srv, cookieB, csrfB, string(bodyB))
	}()
	wg.Wait()

	srv.beforeAuthWrite = nil

	var winnerPass, loserPass string
	var winnerCookie, loserCookie *http.Cookie
	switch {
	case recA.Code == http.StatusOK && recB.Code == http.StatusUnauthorized:
		winnerPass, loserPass = passA, passB
		winnerCookie, loserCookie = cookieA, cookieB
	case recB.Code == http.StatusOK && recA.Code == http.StatusUnauthorized:
		winnerPass, loserPass = passB, passA
		winnerCookie, loserCookie = cookieB, cookieA
	default:
		t.Fatalf("unexpected concurrent statuses: A=%d (%s), B=%d (%s); want exactly one 200 and one 401",
			recA.Code, recA.Body.String(), recB.Code, recB.Body.String())
	}

	// Winner's session stays valid; loser's session was revoked.
	reqW := newLocalRequest(http.MethodGet, "/api/auth/session", "")
	reqW.AddCookie(winnerCookie)
	recW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recW, reqW)
	if recW.Code != http.StatusOK {
		t.Fatalf("winner session status = %d, want 200", recW.Code)
	}

	reqL := newLocalRequest(http.MethodGet, "/api/auth/session", "")
	reqL.AddCookie(loserCookie)
	recL := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recL, reqL)
	if recL.Code != http.StatusUnauthorized {
		t.Fatalf("loser session status = %d, want 401", recL.Code)
	}

	// Winner's password works on login; loser's password is rejected.
	_, _ = loginTestSession(t, srv, winnerPass)

	reqLoserLogin := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+loserPass+`"}`)
	reqLoserLogin.Header.Set("Origin", "http://127.0.0.1:8080")
	reqLoserLogin.Header.Set("Sec-Fetch-Site", "same-origin")
	recLoserLogin := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recLoserLogin, reqLoserLogin)
	if recLoserLogin.Code != http.StatusUnauthorized {
		t.Fatalf("loser password login status = %d, want 401", recLoserLogin.Code)
	}
}

func TestAuthErrors_NeverEchoPlaintextPasswords(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

	mustJSON := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	sentinelOld := "sentinel-old-input"
	sentinelNew := "sentinel-new-input-value"
	sentinelShort := "tinyval"
	sentinelKey := "sentinel_unknown_key"
	sentinelVal := "sentinel_unknown_val"

	cases := []struct {
		name      string
		path      string
		body      string
		forbidden []string
	}{
		{
			name:      "short new_password on password change",
			path:      "/api/auth/password",
			body:      mustJSON(map[string]any{"current_password": sentinelOld, "new_password": sentinelShort}),
			forbidden: []string{sentinelOld, sentinelShort},
		},
		{
			name:      "empty current_password on password change",
			path:      "/api/auth/password",
			body:      mustJSON(map[string]any{"current_password": "", "new_password": sentinelNew}),
			forbidden: []string{sentinelNew},
		},
		{
			name:      "wrong field type on password change",
			path:      "/api/auth/password",
			body:      mustJSON(map[string]any{"current_password": 987654321, "new_password": sentinelNew}),
			forbidden: []string{"987654321", sentinelNew},
		},
		{
			name:      "malformed JSON on password change",
			path:      "/api/auth/password",
			body:      `{"current_password":"` + sentinelOld + `","new_password": ` + sentinelNew,
			forbidden: []string{sentinelOld, sentinelNew},
		},
		{
			name:      "unknown property with secret on password change",
			path:      "/api/auth/password",
			body:      mustJSON(map[string]any{sentinelKey: sentinelVal, "current_password": "a", "new_password": sentinelNew}),
			forbidden: []string{sentinelKey, sentinelVal},
		},
		{
			name:      "wrong field type on login",
			path:      "/api/auth/login",
			body:      mustJSON(map[string]any{"password": 987654321}),
			forbidden: []string{"987654321"},
		},
		{
			name:      "malformed JSON on login",
			path:      "/api/auth/login",
			body:      `{"password": ` + sentinelNew,
			forbidden: []string{sentinelNew},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := newLocalRequest(http.MethodPost, tc.path, tc.body)
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			if tc.path == "/api/auth/password" {
				req.AddCookie(cookie)
				req.Header.Set("X-CSRF-Token", csrf)
			}
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code < 400 || rec.Code >= 500 {
				t.Fatalf("status = %d, want 4xx (body=%s)", rec.Code, rec.Body.String())
			}
			respBody := rec.Body.String()
			for _, secret := range tc.forbidden {
				if strings.Contains(respBody, secret) {
					t.Errorf("error response leaked submitted secret %q in body: %s", secret, respBody)
				}
			}
		})
	}
}

func TestChangePassword_RejectsSessionExpiringWhileWaitingForWriteLock(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Now().UTC()
	getClock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		now = now.Add(d)
	}

	srv, oldPassword := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = getClock
	})
	cookie, csrf := loginTestSession(t, srv, oldPassword)

	// Hold the SQLite write lock so handleChangePassword queues behind it.
	blockerTx, err := srv.db.BeginImmediate(context.Background())
	if err != nil {
		t.Fatalf("BeginImmediate: %v", err)
	}
	defer blockerTx.Rollback()

	enteredBeforeWrite := make(chan struct{})
	srv.beforeAuthWrite = func(op string) {
		if op == "change-password" {
			close(enteredBeforeWrite)
		}
	}

	newPassword := "test-expired-lock-candidate"
	bodyBytes, _ := json.Marshal(map[string]string{
		"current_password": oldPassword,
		"new_password":     newPassword,
	})

	var rec *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec = postChangePassword(t, srv, cookie, csrf, string(bodyBytes))
	}()

	// Wait until handleChangePassword has finished Argon2id and is about to block on BEGIN IMMEDIATE.
	<-enteredBeforeWrite
	time.Sleep(50 * time.Millisecond)

	// Advance clock past the 30-day session expiry while the write lock is still held,
	// then release the lock so the handler acquires BEGIN IMMEDIATE with an expired session.
	advanceClock(auth.DefaultSessionTTL + time.Minute)
	if err := blockerTx.Rollback(); err != nil {
		t.Fatalf("blockerTx.Rollback: %v", err)
	}

	<-done
	srv.beforeAuthWrite = nil

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 when session expires while waiting for write lock (body=%s)", rec.Code, rec.Body.String())
	}

	// Confirm the household password was NOT changed (old password still works, new does not).
	_, _ = loginTestSession(t, srv, oldPassword)

	newLoginBody, _ := json.Marshal(map[string]string{"password": newPassword})
	reqNew := newLocalRequest(http.MethodPost, "/api/auth/login", string(newLoginBody))
	reqNew.Header.Set("Origin", "http://127.0.0.1:8080")
	reqNew.Header.Set("Sec-Fetch-Site", "same-origin")
	recNew := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recNew, reqNew)
	if recNew.Code != http.StatusUnauthorized {
		t.Fatalf("login with rejected new password got %d, want 401", recNew.Code)
	}
}
