package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/auth"
)

func TestSecurityMatrix_UnauthenticatedAPIBlocked(t *testing.T) {
	srv, _ := newTestServer(t, nil)

	protected := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/auth/session", ""},
		{http.MethodPost, "/api/auth/logout", ""},
		{http.MethodPost, "/api/auth/password", `{"current_password":"old","new_password":"new-password-123"}`},
		{http.MethodGet, "/api/profiles", ""},
		{http.MethodPost, "/api/profiles", `{"name":"Alice","kind":"individual"}`},
		{http.MethodPatch, "/api/profiles/fake-id", `{"name":"Alice2"}`},
		{http.MethodDelete, "/api/profiles/fake-id", ""},
		{http.MethodPost, "/api/profiles/fake-id/select", `{}`},
		{http.MethodGet, "/api/profiles/fake-id/library", ""},
		{http.MethodGet, "/api/profiles/fake-id/library/fake-title", ""},
		{http.MethodPut, "/api/profiles/fake-id/library/fake-title", `{}`},
		{http.MethodDelete, "/api/profiles/fake-id/library/fake-title", ""},
		{http.MethodGet, "/api/profiles/fake-id/home", ""},
		{http.MethodGet, "/api/profiles/fake-id/recommendations", ""},
		{http.MethodGet, "/api/profiles/fake-id/history", ""},
		{http.MethodPost, "/api/profiles/fake-id/history", `{"title_id":"t"}`},
		{http.MethodPost, "/api/profiles/fake-id/history/batch", `{"title_id":"t","scope":"all_released"}`},
		{http.MethodPost, "/api/profiles/fake-id/history/batch-void", `{"event_ids":["e1"]}`},
		{http.MethodPost, "/api/profiles/fake-id/history/batch-titles", `{"targets":[{"title_id":"t"}]}`},
		{http.MethodGet, "/api/profiles/fake-id/history/batch-titles/status", ""},
		{http.MethodGet, "/api/profiles/fake-id/history/batch-titles/fake-job", ""},
		{http.MethodPatch, "/api/history/fake-id", `{"watched_date":"2026-01-01"}`},
		{http.MethodDelete, "/api/history/fake-id", ""},
		{http.MethodGet, "/api/connections", ""},
		{http.MethodPost, "/api/connections", "{}"},
		{http.MethodPatch, "/api/connections/fake-id", "{}"},
		{http.MethodGet, "/api/connections/fake-id/profiles", ""},
		{http.MethodPatch, "/api/connections/fake-id/profiles/fake-provider-profile", "{}"},
		{http.MethodPost, "/api/connections/fake-id/sync", ""},
		{http.MethodPost, "/api/connections/sync-all", ""},
		{http.MethodGet, "/api/connections/sync-all/status", ""},
		{http.MethodGet, "/api/sync-runs/fake-run", ""},
		{http.MethodGet, "/api/sync/review", ""},
		{http.MethodPost, "/api/sync/review/fake-record/resolve", "{}"},
		{http.MethodGet, "/api/history/unmapped", ""},
		{http.MethodPost, "/api/history/unmapped/fake-event/assign", "{}"},
		{http.MethodGet, "/api/profiles/fake-id/provider-watchlist", ""},
		{http.MethodPost, "/api/profiles/fake-id/provider-watchlist/fake-item/promote", ""},

		{http.MethodGet, "/api/providers", ""},
		{http.MethodGet, "/api/subscriptions", ""},
		{http.MethodPost, "/api/subscriptions", `{"name":"Netflix","billing_interval":"monthly","started_on":"2026-01-01","price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-01-01"}],"entitlements":[{"provider_id":"netflix"}]}`},
		{http.MethodPatch, "/api/subscriptions/fake-id", `{"must_keep":true}`},
		{http.MethodGet, "/api/subscriptions/insights", ""},
		{http.MethodGet, "/api/imports", ""},
		{http.MethodPost, "/api/imports", `{"format":"generic_json","items":[]}`},
		{http.MethodGet, "/api/imports/fake-id", ""},
		{http.MethodPost, "/api/imports/fake-id/confirm", `{"date_order":"MDY"}`},
		{http.MethodGet, "/api/backups", ""},
		{http.MethodPost, "/api/backups", ""},
		{http.MethodGet, "/api/export", ""},
		{http.MethodPost, "/api/restore", "{}"},
		{http.MethodGet, "/api/search?q=squid", ""},
		{http.MethodGet, "/api/discover", ""},
		{http.MethodGet, "/api/titles/fake-id", ""},
		{http.MethodGet, "/api/titles/tmdb/tv/93405", ""},
		{http.MethodGet, "/api/posters/status?ids=fake-id", ""},
		{http.MethodGet, "/api/posters/test_poster.jpg", ""},
		{http.MethodGet, "/api/openapi.json", ""},
		{http.MethodGet, "/api/docs", ""},
		{http.MethodGet, "/api/unknown", ""},
	}

	for _, tc := range protected {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := newLocalRequest(tc.method, tc.path, tc.body)
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestSecurityMatrix_DNSRebindingHostAllowlist(t *testing.T) {
	srv, _ := newTestServer(t, func(opts *ServerOptions) {
		opts.AppOrigin = "https://media.internal"
	})

	badHosts := []string{
		"evil.com",
		"evil.com:8080",
		"127.0.0.1.evil.com:8080",
		"127.0.0.1:9999",
		"media.internal.evil.com",
		"",
	}
	for _, h := range badHosts {
		t.Run("rejects_"+h, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
			req.Host = h
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("Host %q status = %d, want 403", h, rec.Code)
			}
		})
	}

	goodHosts := []string{
		"127.0.0.1:8080",
		"localhost:8080",
		"media.internal",
		"media.internal:443",
	}
	for _, h := range goodHosts {
		t.Run("allows_"+h, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
			req.Host = h
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("Host %q status = %d, want 200", h, rec.Code)
			}
		})
	}
}

func TestSecurityMatrix_OriginAndCSRFProtection(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

	t.Run("login blocks cross-origin and cross-site requests", func(t *testing.T) {
		cases := []struct {
			name      string
			origin    string
			fetchSite string
		}{
			{"missing origin", "", "same-origin"},
			{"evil origin", "https://evil.example", "same-origin"},
			{"cross-site fetch metadata", "http://127.0.0.1:8080", "cross-site"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				if tc.fetchSite != "" {
					req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
				}
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
				}
			})
		}
	})

	t.Run("authenticated mutations require valid Origin, Sec-Fetch-Site, and X-CSRF-Token", func(t *testing.T) {
		cases := []struct {
			name      string
			origin    string
			fetchSite string
			csrf      string
		}{
			{"missing Origin", "", "same-origin", csrf},
			{"wrong Origin", "https://evil.example", "same-origin", csrf},
			{"cross-site Sec-Fetch-Site", "http://127.0.0.1:8080", "cross-site", csrf},
			{"missing X-CSRF-Token", "http://127.0.0.1:8080", "same-origin", ""},
			{"invalid X-CSRF-Token", "http://127.0.0.1:8080", "same-origin", "tampered-token"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := newLocalRequest(http.MethodPost, "/api/profiles", `{"name":"Mallory","kind":"individual"}`)
				req.AddCookie(cookie)
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				if tc.fetchSite != "" {
					req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
				}
				if tc.csrf != "" {
					req.Header.Set("X-CSRF-Token", tc.csrf)
				}
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
				}
			})
		}
	})
}

func TestSecurityMatrix_LoginRateLimitingAndTrustedProxies(t *testing.T) {
	srv, _ := newTestServer(t, func(opts *ServerOptions) {
		opts.TrustedProxies = []string{"127.0.0.1"}
		opts.LoginRateLimiter = auth.NewLoginRateLimiter(2, 3, time.Minute)
	})

	attempt := func(remoteAddr, xff string) *httptest.ResponseRecorder {
		req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"wrong-password"}`)
		req.RemoteAddr = remoteAddr
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Untrusted peer (192.168.1.99) spoofing different XFF headers is still bucketed
	// by its real peer IP and hits the per-IP limit (2) on the 3rd attempt.
	if rec := attempt("192.168.1.99:1111", "1.1.1.1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("attempt 1 status = %d, want 401", rec.Code)
	}
	if rec := attempt("192.168.1.99:1112", "2.2.2.2"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("attempt 2 status = %d, want 401", rec.Code)
	}
	if rec := attempt("192.168.1.99:1113", "3.3.3.3"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 3 status = %d, want 429 (spoofed XFF must be ignored)", rec.Code)
	} else if rec.Header().Get("Retry-After") == "" {
		t.Error("expected Retry-After header on 429 response")
	}

	// Trusted proxy (127.0.0.1) forwarding a distinct client IP succeeds once (hitting global limit 3),
	// then a 4th attempt from another distinct client IP hits global rate limit (429).
	if rec := attempt("127.0.0.1:2222", "198.51.100.10"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("trusted proxy attempt 1 status = %d, want 401", rec.Code)
	}
	if rec := attempt("127.0.0.1:2223", "198.51.100.11"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("global limit attempt status = %d, want 429", rec.Code)
	}
}

func TestSecurityMatrix_HTTPSCookiePrefixAndAttributes(t *testing.T) {
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.AppOrigin = "https://media.internal"
		opts.TrustedProxies = []string{"127.0.0.1/32"}
		opts.SecureCookie = true
		opts.LoginRateLimiter = auth.NewLoginRateLimiter(1, 10, time.Minute)
	})

	attempt := func(clientIP string) *httptest.ResponseRecorder {
		req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
		req.Host = "media.internal"
		req.Header.Set("Origin", "https://media.internal")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-For", clientIP)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := attempt("192.168.1.10")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != auth.SessionCookieNameSecure {
		t.Errorf("cookie name = %q, want %q", c.Name, auth.SessionCookieNameSecure)
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("unexpected cookie attributes: HttpOnly=%v Secure=%v SameSite=%v Path=%q Domain=%q", c.HttpOnly, c.Secure, c.SameSite, c.Path, c.Domain)
	}
	if rec := attempt("192.168.1.10"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("same forwarded IP status = %d, want 429", rec.Code)
	}
	if rec := attempt("192.168.1.11"); rec.Code != http.StatusOK {
		t.Errorf("different forwarded IP status = %d, want 200", rec.Code)
	}
}

func TestSecurityMatrix_UntrustedPeerCannotSpoofHTTPS(t *testing.T) {
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TrustedProxies = []string{"127.0.0.1/32"}
	})
	req := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
	req.RemoteAddr = "192.168.1.99:50000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "media.internal")
	req.Header.Set("Origin", "https://media.internal")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed HTTPS origin status = %d, want 403", rec.Code)
	}

	req = newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
	req.RemoteAddr = "192.168.1.99:50000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("login status = %d, cookies = %d, want 200 and one cookie", rec.Code, len(cookies))
	}
	if cookies[0].Name != auth.SessionCookieNamePlain || cookies[0].Secure {
		t.Error("spoofed X-Forwarded-Proto changed HTTP cookie attributes")
	}
}

func TestSecurityMatrix_ProfilesPINLockAndLogout(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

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

	// 1. Create individual profile without PIN.
	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"Alex","kind":"individual"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Alex status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	var alex ProfileDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &alex); err != nil {
		t.Fatalf("decode Alex: %v", err)
	}
	if alex.HasPIN {
		t.Error("Alex.HasPIN = true, want false")
	}

	// 2. Create PIN-protected individual profile.
	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Jordan","kind":"individual","pin":"2580"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Jordan status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "pin_hash") || strings.Contains(rec.Body.String(), "$argon2id$") {
		t.Fatalf("profile response leaked pin_hash: %s", rec.Body.String())
	}
	var jordan ProfileDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &jordan); err != nil {
		t.Fatalf("decode Jordan: %v", err)
	}
	if !jordan.HasPIN {
		t.Error("Jordan.HasPIN = false, want true")
	}

	// 3. Create household profile with both individual members.
	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Living Room","kind":"household","member_profile_ids":["`+alex.ID+`","`+jordan.ID+`"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Living Room status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	var household ProfileDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &household); err != nil {
		t.Fatalf("decode Living Room: %v", err)
	}
	if household.Kind != "household" || len(household.MemberProfileIDs) != 2 {
		t.Errorf("unexpected household profile: %+v", household)
	}

	// 4. Selecting PIN-locked profile without PIN or with wrong PIN returns 403.
	if rec := doAuth(http.MethodPost, "/api/profiles/"+jordan.ID+"/select", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("select locked profile without PIN status = %d, want 403", rec.Code)
	}
	if rec := doAuth(http.MethodPost, "/api/profiles/"+jordan.ID+"/select", `{"pin":"0000"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("select locked profile with wrong PIN status = %d, want 403", rec.Code)
	}

	// 5. Mutating/deleting PIN-locked profile before unlocking returns 403.
	if rec := doAuth(http.MethodPatch, "/api/profiles/"+jordan.ID, `{"name":"Jordan Hacked"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("PATCH locked profile before unlock status = %d, want 403", rec.Code)
	}
	if rec := doAuth(http.MethodDelete, "/api/profiles/"+jordan.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE locked profile before unlock status = %d, want 403", rec.Code)
	}

	// 6. Unlocking with valid PIN succeeds and records unlocked profile in session.
	rec = doAuth(http.MethodPost, "/api/profiles/"+jordan.ID+"/select", `{"pin":"2580"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("select locked profile with valid PIN status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	// Verify GET /api/auth/session reflects active_profile_id and unlocked_profile_ids.
	rec = doAuth(http.MethodGet, "/api/auth/session", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/session status = %d, want 200", rec.Code)
	}
	var sessResp SessionResponseBody
	if err := json.Unmarshal(rec.Body.Bytes(), &sessResp); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if sessResp.ActiveProfileID == nil || *sessResp.ActiveProfileID != jordan.ID {
		t.Errorf("ActiveProfileID = %v, want %s", sessResp.ActiveProfileID, jordan.ID)
	}
	if len(sessResp.UnlockedProfileIDs) != 1 || sessResp.UnlockedProfileIDs[0] != jordan.ID {
		t.Errorf("UnlockedProfileIDs = %v, want [%s]", sessResp.UnlockedProfileIDs, jordan.ID)
	}

	// 7. Now PATCH and DELETE on unlocked profile succeed.
	if rec := doAuth(http.MethodPatch, "/api/profiles/"+jordan.ID, `{"name":"Jordan Updated"}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH unlocked profile status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuth(http.MethodDelete, "/api/profiles/"+jordan.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE unlocked profile status = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
	}

	// 8. Logout invalidates session and returns clear_client_cache: true.
	rec = doAuth(http.MethodPost, "/api/auth/logout", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/logout status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"clear_client_cache":true`) {
		t.Errorf("logout body missing clear_client_cache:true: %s", rec.Body.String())
	}
	if got := rec.Header().Get("Clear-Site-Data"); got == "" {
		t.Error("expected Clear-Site-Data header on logout")
	}

	// Reusing old cookie must now return 401.
	if rec := doAuth(http.MethodGet, "/api/auth/session", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/auth/session after logout status = %d, want 401", rec.Code)
	}
}

func TestSecurityMatrix_PINChangeInvalidatesOtherSessionUnlocks(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie1, csrf1 := loginTestSession(t, srv, password)
	cookie2, csrf2 := loginTestSession(t, srv, password)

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

	// Session 1 creates a PIN-protected profile.
	rec := doAs(cookie1, csrf1, http.MethodPost, "/api/profiles", `{"name":"Private","kind":"individual","pin":"1234"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Private status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	var prof ProfileDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &prof); err != nil {
		t.Fatalf("decode profile: %v", err)
	}

	// Both sessions unlock and select the profile with the initial PIN.
	if rec := doAs(cookie1, csrf1, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1234"}`); rec.Code != http.StatusOK {
		t.Fatalf("session 1 select status = %d, want 200", rec.Code)
	}
	if rec := doAs(cookie2, csrf2, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1234"}`); rec.Code != http.StatusOK {
		t.Fatalf("session 2 select status = %d, want 200", rec.Code)
	}

	// Session 1 changes the profile PIN to 5678.
	if rec := doAs(cookie1, csrf1, http.MethodPatch, "/api/profiles/"+prof.ID, `{"pin":"5678"}`); rec.Code != http.StatusOK {
		t.Fatalf("session 1 change PIN status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	// Session 2's active_profile_id and unlock grant must now be revoked.
	sess2Rec := doAs(cookie2, csrf2, http.MethodGet, "/api/auth/session", "")
	if sess2Rec.Code != http.StatusOK {
		t.Fatalf("session 2 GET /api/auth/session status = %d, want 200", sess2Rec.Code)
	}
	var sess2 SessionResponseBody
	if err := json.Unmarshal(sess2Rec.Body.Bytes(), &sess2); err != nil {
		t.Fatalf("decode session 2: %v", err)
	}
	if sess2.ActiveProfileID != nil {
		t.Errorf("session 2 active_profile_id = %v, want nil after PIN change", *sess2.ActiveProfileID)
	}
	if len(sess2.UnlockedProfileIDs) != 0 {
		t.Errorf("session 2 unlocked_profile_ids = %v, want empty after PIN change", sess2.UnlockedProfileIDs)
	}

	// Session 2 must be rejected (403) when attempting to mutate, delete, or re-select without new PIN.
	if rec := doAs(cookie2, csrf2, http.MethodPatch, "/api/profiles/"+prof.ID, `{"name":"Stale"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("session 2 stale PATCH status = %d, want 403", rec.Code)
	}
	if rec := doAs(cookie2, csrf2, http.MethodDelete, "/api/profiles/"+prof.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("session 2 stale DELETE status = %d, want 403", rec.Code)
	}
	if rec := doAs(cookie2, csrf2, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("session 2 select without PIN status = %d, want 403", rec.Code)
	}
	if rec := doAs(cookie2, csrf2, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1234"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("session 2 select with old PIN status = %d, want 403", rec.Code)
	}

	// Session 2 succeeds once it provides the new PIN.
	if rec := doAs(cookie2, csrf2, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"5678"}`); rec.Code != http.StatusOK {
		t.Fatalf("session 2 select with new PIN status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestSecurityMatrix_ProfilePINRateLimitAndRecovery(t *testing.T) {
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	pinLimiter := auth.NewPINRateLimiter(2, 4, 5*time.Minute)
	pinLimiter.SetClock(func() time.Time { return now })

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.PINRateLimiter = pinLimiter
	})
	cookie, csrf := loginTestSession(t, srv, password)

	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"Locked","kind":"individual","pin":"4321"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile status = %d, want 201", rec.Code)
	}
	var prof ProfileDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &prof); err != nil {
		t.Fatalf("decode profile: %v", err)
	}

	// Two failed attempts return 403.
	for i := 1; i <= 2; i++ {
		r := doAuth(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"0000"}`)
		if r.Code != http.StatusForbidden {
			t.Fatalf("failed PIN attempt %d status = %d, want 403", i, r.Code)
		}
	}

	// Third attempt hits per-caller PIN rate limit (429 + Retry-After).
	r := doAuth(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"4321"}`)
	if r.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled PIN attempt status = %d, want 429 (body=%s)", r.Code, r.Body.String())
	}
	if r.Header().Get("Retry-After") == "" {
		t.Error("expected Retry-After header on 429 PIN response")
	}

	// Advance clock past the 5-minute rate-limit window; legitimate PIN now succeeds.
	now = now.Add(5*time.Minute + time.Second)
	r = doAuth(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"4321"}`)
	if r.Code != http.StatusOK {
		t.Fatalf("PIN unlock after window expiry status = %d, want 200 (body=%s)", r.Code, r.Body.String())
	}
}

func TestSecurityMatrix_LockedProfileDetailsRedactedUntilUnlocked(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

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

	// Create an individual profile and a PIN-locked household profile with preferences and members.
	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"Alex","kind":"individual"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Alex status = %d, want 201", rec.Code)
	}
	var alex ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &alex)

	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Parents","kind":"household","pin":"7788","member_profile_ids":["`+alex.ID+`"],"preferences":{"maturity":"R","theme":"cinema"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Parents status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	var parents ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &parents)

	// While locked, GET /api/profiles must show picker tile metadata only and redact preferences + members.
	listRec := doAuth(http.MethodGet, "/api/profiles", "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/profiles status = %d, want 200", listRec.Code)
	}
	var listResp struct {
		Profiles []ProfileDTO `json:"profiles"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode profiles list: %v", err)
	}

	var lockedParents *ProfileDTO
	for i := range listResp.Profiles {
		if listResp.Profiles[i].ID == parents.ID {
			lockedParents = &listResp.Profiles[i]
		}
	}
	if lockedParents == nil {
		t.Fatal("Parents profile missing from GET /api/profiles picker list")
	}
	if !lockedParents.HasPIN || !lockedParents.IsLocked {
		t.Errorf("expected Parents has_pin=true is_locked=true, got %+v", lockedParents)
	}
	if len(lockedParents.MemberProfileIDs) != 0 {
		t.Errorf("locked profile leaked member_profile_ids: %v", lockedParents.MemberProfileIDs)
	}
	if len(lockedParents.Preferences) != 0 {
		t.Errorf("locked profile leaked preferences: %v", lockedParents.Preferences)
	}

	// After unlocking with valid PIN, GET /api/profiles returns full details.
	if selRec := doAuth(http.MethodPost, "/api/profiles/"+parents.ID+"/select", `{"pin":"7788"}`); selRec.Code != http.StatusOK {
		t.Fatalf("unlock Parents status = %d, want 200", selRec.Code)
	}

	listRec2 := doAuth(http.MethodGet, "/api/profiles", "")
	var listResp2 struct {
		Profiles []ProfileDTO `json:"profiles"`
	}
	_ = json.Unmarshal(listRec2.Body.Bytes(), &listResp2)
	var unlockedParents *ProfileDTO
	for i := range listResp2.Profiles {
		if listResp2.Profiles[i].ID == parents.ID {
			unlockedParents = &listResp2.Profiles[i]
		}
	}
	if unlockedParents == nil || unlockedParents.IsLocked {
		t.Fatalf("expected Parents to be unlocked, got %+v", unlockedParents)
	}
	if len(unlockedParents.MemberProfileIDs) != 1 || unlockedParents.MemberProfileIDs[0] != alex.ID {
		t.Errorf("unlocked MemberProfileIDs = %v, want [%s]", unlockedParents.MemberProfileIDs, alex.ID)
	}
	if unlockedParents.Preferences["theme"] != "cinema" {
		t.Errorf("unlocked Preferences = %v, want theme=cinema", unlockedParents.Preferences)
	}
}

func TestSecurityMatrix_ViteDevProxyOriginFlow(t *testing.T) {
	// Dev server configuration allowing explicit loopback Vite origin (as in `-tags dev` + `changeOrigin: true`).
	devSrv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.ExtraDevOrigins = []string{
			"http://127.0.0.1:5173",
			"http://localhost:5173",
			"https://evil.example", // non-loopback entries must be ignored
		}
	})

	// 1. Login via Vite proxy (Host rewritten to 127.0.0.1:8080, browser Origin is http://127.0.0.1:5173).
	loginReq := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
	loginReq.Header.Set("Origin", "http://127.0.0.1:5173")
	loginReq.Header.Set("Sec-Fetch-Site", "same-origin")
	loginRec := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("Vite dev login status = %d, want 200 (body=%s)", loginRec.Code, loginRec.Body.String())
	}

	cookie := loginRec.Result().Cookies()[0]
	var sessResp SessionResponseBody
	_ = json.Unmarshal(loginRec.Body.Bytes(), &sessResp)

	// 2. Authenticated mutation via Vite proxy succeeds.
	createReq := newLocalRequest(http.MethodPost, "/api/profiles", `{"name":"DevUser","kind":"individual"}`)
	createReq.AddCookie(cookie)
	createReq.Header.Set("Origin", "http://127.0.0.1:5173")
	createReq.Header.Set("Sec-Fetch-Site", "same-origin")
	createReq.Header.Set("X-CSRF-Token", sessResp.CSRFToken)
	createRec := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("Vite dev mutation status = %d, want 201 (body=%s)", createRec.Code, createRec.Body.String())
	}

	// 3. Non-loopback origin is still blocked even if passed in ExtraDevOrigins.
	evilReq := newLocalRequest(http.MethodPost, "/api/auth/login", `{"password":"`+password+`"}`)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilRec := httptest.NewRecorder()
	devSrv.Handler().ServeHTTP(evilRec, evilReq)
	if evilRec.Code != http.StatusForbidden {
		t.Fatalf("evil origin status = %d, want 403", evilRec.Code)
	}

	// 4. Production middleware without ExtraDevOrigins rejects http://127.0.0.1:5173.
	prodHandler := auth.APIAuthAndCSRFMiddleware(auth.SecurityConfig{
		AppHost: "127.0.0.1",
		AppPort: 8080,
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	prodReq := newLocalRequest(http.MethodPost, "/api/auth/login", `{}`)
	prodReq.Header.Set("Origin", "http://127.0.0.1:5173")
	prodRec := httptest.NewRecorder()
	prodHandler.ServeHTTP(prodRec, prodReq)
	if prodRec.Code != http.StatusForbidden {
		t.Fatalf("production middleware with Vite origin status = %d, want 403", prodRec.Code)
	}
}

func TestSecurityMatrix_ConcurrentPINVerificationBounded(t *testing.T) {
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.PINRateLimiter = auth.NewPINRateLimiter(3, 5, 5*time.Minute)
	})
	cookie, csrf := loginTestSession(t, srv, password)

	createReq := newLocalRequest(http.MethodPost, "/api/profiles", `{"name":"ConcurrentLock","kind":"individual","pin":"9876"}`)
	createReq.AddCookie(cookie)
	createReq.Header.Set("Origin", "http://127.0.0.1:8080")
	createReq.Header.Set("Sec-Fetch-Site", "same-origin")
	createReq.Header.Set("X-CSRF-Token", csrf)
	createRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create profile status = %d, want 201", createRec.Code)
	}
	var prof ProfileDTO
	_ = json.Unmarshal(createRec.Body.Bytes(), &prof)

	var got403 atomic.Int32
	var got429 atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := newLocalRequest(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"0000"}`)
			req.AddCookie(cookie)
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusForbidden:
				got403.Add(1)
			case http.StatusTooManyRequests:
				got429.Add(1)
			default:
				t.Errorf("unexpected status = %d (body=%s)", rec.Code, rec.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()

	if got403.Load() != 3 || got429.Load() != 7 {
		t.Fatalf("got403=%d got429=%d, want got403=3 got429=7", got403.Load(), got429.Load())
	}
}

func TestSecurityMatrix_ConcurrentSelectRacingWithPINChange(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie1, csrf1 := loginTestSession(t, srv, password)
	cookie2, csrf2 := loginTestSession(t, srv, password)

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

	// Session 1 creates and unlocks a PIN-protected profile.
	rec := doAs(cookie1, csrf1, http.MethodPost, "/api/profiles", `{"name":"Raced","kind":"individual","pin":"1111"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Raced status = %d, want 201", rec.Code)
	}
	var prof ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &prof)
	if rec := doAs(cookie1, csrf1, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1111"}`); rec.Code != http.StatusOK {
		t.Fatalf("session 1 unlock status = %d, want 200", rec.Code)
	}

	// Race Session 1 changing PIN -> "2222" against Session 2 selecting with old PIN "1111".
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		r := doAs(cookie1, csrf1, http.MethodPatch, "/api/profiles/"+prof.ID, `{"pin":"2222"}`)
		if r.Code != http.StatusOK {
			t.Errorf("session 1 PIN change status = %d, want 200 (body=%s)", r.Code, r.Body.String())
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		r := doAs(cookie2, csrf2, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1111"}`)
		if r.Code != http.StatusOK && r.Code != http.StatusForbidden {
			t.Errorf("session 2 racing select unexpected status = %d (body=%s)", r.Code, r.Body.String())
		}
	}()
	close(start)
	wg.Wait()

	// Regardless of which goroutine won the race, after Session 1's PIN change
	// completes, Session 2 must NOT hold an active_profile_id or valid unlock
	// grant for the profile and must be rejected on mutations.
	sess2Rec := doAs(cookie2, csrf2, http.MethodGet, "/api/auth/session", "")
	if sess2Rec.Code != http.StatusOK {
		t.Fatalf("session 2 GET /api/auth/session status = %d, want 200", sess2Rec.Code)
	}
	var sess2 SessionResponseBody
	_ = json.Unmarshal(sess2Rec.Body.Bytes(), &sess2)
	if sess2.ActiveProfileID != nil {
		t.Errorf("session 2 active_profile_id = %q, want nil after concurrent PIN change", *sess2.ActiveProfileID)
	}
	if len(sess2.UnlockedProfileIDs) != 0 {
		t.Errorf("session 2 unlocked_profile_ids = %v, want empty", sess2.UnlockedProfileIDs)
	}
	if rec := doAs(cookie2, csrf2, http.MethodPatch, "/api/profiles/"+prof.ID, `{"name":"Hijacked"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("session 2 PATCH after concurrent PIN change status = %d, want 403", rec.Code)
	}
}

func TestSecurityMatrix_GetSessionClearsStaleActiveProfile(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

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

	// Create a PIN-locked profile, do NOT unlock it, and simulate a stale
	// active_profile_id stored in SQLite (e.g. before a PIN was added).
	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"StaleActive","kind":"individual","pin":"5555"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile status = %d, want 201", rec.Code)
	}
	var prof ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &prof)

	if _, err := srv.db.Write().ExecContext(
		context.Background(),
		`UPDATE sessions SET active_profile_id = ?`,
		prof.ID,
	); err != nil {
		t.Fatalf("seed stale active_profile_id: %v", err)
	}

	sessRec := doAuth(http.MethodGet, "/api/auth/session", "")
	if sessRec.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/session status = %d, want 200", sessRec.Code)
	}
	var sessResp SessionResponseBody
	_ = json.Unmarshal(sessRec.Body.Bytes(), &sessResp)
	if sessResp.ActiveProfileID != nil {
		t.Errorf("GET /api/auth/session returned stale locked active_profile_id = %q, want nil", *sessResp.ActiveProfileID)
	}
	if len(sessResp.UnlockedProfileIDs) != 0 {
		t.Errorf("GET /api/auth/session unlocked_profile_ids = %v, want empty", sessResp.UnlockedProfileIDs)
	}
}

func TestSecurityMatrix_BulkHistoryCSRFAndPINLock(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

	doAuth := func(method, path, body string, withCSRF bool) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet && withCSRF {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Create a PIN-locked profile without unlocking it.
	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"LockedBulk","kind":"individual","pin":"4242"}`, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile status = %d, want 201", rec.Code)
	}
	var prof ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &prof)

	// 1. POST endpoints reject missing CSRF/Origin with 403.
	postPaths := []struct {
		path string
		body string
	}{
		{"/api/profiles/" + prof.ID + "/history/batch-void", `{"event_ids":["e1"]}`},
		{"/api/profiles/" + prof.ID + "/history/batch-titles", `{"targets":[{"title_id":"t1"}]}`},
	}
	for _, tc := range postPaths {
		if r := doAuth(http.MethodPost, tc.path, tc.body, false); r.Code != http.StatusForbidden {
			t.Fatalf("POST %s without CSRF status = %d, want 403", tc.path, r.Code)
		}
	}

	// 2. All bulk history endpoints reject locked profile with 403 before unlock.
	lockedChecks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/profiles/" + prof.ID + "/history/batch-void", `{"event_ids":["e1"]}`},
		{http.MethodPost, "/api/profiles/" + prof.ID + "/history/batch-titles", `{"targets":[{"title_id":"t1"}]}`},
		{http.MethodGet, "/api/profiles/" + prof.ID + "/history/batch-titles/status", ""},
		{http.MethodGet, "/api/profiles/" + prof.ID + "/history/batch-titles/fake-job", ""},
	}
	for _, tc := range lockedChecks {
		if r := doAuth(tc.method, tc.path, tc.body, true); r.Code != http.StatusForbidden {
			t.Fatalf("%s %s while PIN-locked status = %d, want 403 (body=%s)", tc.method, tc.path, r.Code, r.Body.String())
		}
	}

	// 3. After unlocking with PIN, status endpoint returns 200 idle.
	if r := doAuth(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"4242"}`, true); r.Code != http.StatusOK {
		t.Fatalf("unlock profile status = %d, want 200", r.Code)
	}
	if r := doAuth(http.MethodGet, "/api/profiles/"+prof.ID+"/history/batch-titles/status", "", true); r.Code != http.StatusOK {
		t.Fatalf("status after unlock = %d, want 200 (body=%s)", r.Code, r.Body.String())
	}
}
