package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
		{http.MethodGet, "/api/profiles", ""},
		{http.MethodPost, "/api/profiles", `{"name":"Alice","kind":"individual"}`},
		{http.MethodPatch, "/api/profiles/fake-id", `{"name":"Alice2"}`},
		{http.MethodDelete, "/api/profiles/fake-id", ""},
		{http.MethodPost, "/api/profiles/fake-id/select", `{}`},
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
		opts.SecureCookie = true
	})

	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"password":"`+password+`"}`))
	req.Host = "media.internal"
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://media.internal")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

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
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("unexpected cookie attributes: HttpOnly=%v Secure=%v SameSite=%v Path=%q", c.HttpOnly, c.Secure, c.SameSite, c.Path)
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
	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Henry","kind":"individual","pin":"2580"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Henry status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "pin_hash") || strings.Contains(rec.Body.String(), "$argon2id$") {
		t.Fatalf("profile response leaked pin_hash: %s", rec.Body.String())
	}
	var henry ProfileDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &henry); err != nil {
		t.Fatalf("decode Henry: %v", err)
	}
	if !henry.HasPIN {
		t.Error("Henry.HasPIN = false, want true")
	}

	// 3. Create household profile with both individual members.
	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Living Room","kind":"household","member_profile_ids":["`+alex.ID+`","`+henry.ID+`"]}`)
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
	if rec := doAuth(http.MethodPost, "/api/profiles/"+henry.ID+"/select", `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("select locked profile without PIN status = %d, want 403", rec.Code)
	}
	if rec := doAuth(http.MethodPost, "/api/profiles/"+henry.ID+"/select", `{"pin":"0000"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("select locked profile with wrong PIN status = %d, want 403", rec.Code)
	}

	// 5. Mutating/deleting PIN-locked profile before unlocking returns 403.
	if rec := doAuth(http.MethodPatch, "/api/profiles/"+henry.ID, `{"name":"Henry Hacked"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("PATCH locked profile before unlock status = %d, want 403", rec.Code)
	}
	if rec := doAuth(http.MethodDelete, "/api/profiles/"+henry.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE locked profile before unlock status = %d, want 403", rec.Code)
	}

	// 6. Unlocking with valid PIN succeeds and records unlocked profile in session.
	rec = doAuth(http.MethodPost, "/api/profiles/"+henry.ID+"/select", `{"pin":"2580"}`)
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
	if sessResp.ActiveProfileID == nil || *sessResp.ActiveProfileID != henry.ID {
		t.Errorf("ActiveProfileID = %v, want %s", sessResp.ActiveProfileID, henry.ID)
	}
	if len(sessResp.UnlockedProfileIDs) != 1 || sessResp.UnlockedProfileIDs[0] != henry.ID {
		t.Errorf("UnlockedProfileIDs = %v, want [%s]", sessResp.UnlockedProfileIDs, henry.ID)
	}

	// 7. Now PATCH and DELETE on unlocked profile succeed.
	if rec := doAuth(http.MethodPatch, "/api/profiles/"+henry.ID, `{"name":"Henry Updated"}`); rec.Code != http.StatusOK {
		t.Fatalf("PATCH unlocked profile status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuth(http.MethodDelete, "/api/profiles/"+henry.ID, ""); rec.Code != http.StatusNoContent {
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
