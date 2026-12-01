package api

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/auth"
)

type LoginInput struct {
	UserAgent string `header:"User-Agent" hidden:"true"`
	Body      struct {
		Password string `json:"password" minLength:"1" doc:"Household password"`
	}
}

type SessionResponseBody struct {
	Authenticated      bool     `json:"authenticated" doc:"Whether the current session is authenticated"`
	ActiveProfileID    *string  `json:"active_profile_id" doc:"Currently active viewer profile ID, or null if none selected"`
	UnlockedProfileIDs []string `json:"unlocked_profile_ids" doc:"Profile IDs unlocked with a PIN in this session"`
	CSRFToken          string   `json:"csrf_token" doc:"Session-bound CSRF token required in X-CSRF-Token for mutations"`
	ExpiresAt          string   `json:"expires_at" doc:"Session expiration timestamp (UTC RFC3339)"`
}

type LoginOutput struct {
	SetCookie string `header:"Set-Cookie"`
	Body      SessionResponseBody
}

type SessionOutput struct {
	Body SessionResponseBody
}

type LogoutOutput struct {
	SetCookie     string `header:"Set-Cookie"`
	ClearSiteData string `header:"Clear-Site-Data"`
	Body          struct {
		LoggedOut        bool `json:"logged_out" doc:"Confirms the server-side session was deleted"`
		ClearClientCache bool `json:"clear_client_cache" doc:"Instructs the PWA client to wipe IndexedDB and CacheStorage"`
	}
}

type remoteAddrKey struct{}

// withRequestInfo middleware attaches the *http.Request to context for client IP extraction.
func requestFromContext(ctx context.Context) *http.Request {
	req, _ := ctx.Value(remoteAddrKey{}).(*http.Request)
	return req
}

func attachRequestContextMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), remoteAddrKey{}, r)))
	})
}

func (s *Server) registerAuthRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "auth-login",
		Method:      http.MethodPost,
		Path:        "/api/auth/login",
		Summary:     "Household login",
		Description: "Rate-limited Argon2id household password login that sets an HttpOnly session cookie.",
		Tags:        []string{"Auth"},
	}, s.handleLogin)

	huma.Register(s.api, huma.Operation{
		OperationID: "auth-logout",
		Method:      http.MethodPost,
		Path:        "/api/auth/logout",
		Summary:     "Sign out",
		Description: "Deletes the current server-side session, clears the session cookie, and instructs the client to wipe offline caches.",
		Tags:        []string{"Auth"},
	}, s.handleLogout)

	huma.Register(s.api, huma.Operation{
		OperationID: "auth-get-session",
		Method:      http.MethodGet,
		Path:        "/api/auth/session",
		Summary:     "Get current session",
		Description: "Returns authenticated session metadata including active profile, unlocked profile IDs, and CSRF token.",
		Tags:        []string{"Auth"},
	}, s.handleGetSession)
}

func (s *Server) handleLogin(ctx context.Context, input *LoginInput) (*LoginOutput, error) {
	if s.sessions == nil || s.householdPasswordHash == "" {
		return nil, huma.Error500InternalServerError("authentication is not configured")
	}

	clientIP := ""
	if req := requestFromContext(ctx); req != nil {
		clientIP = s.trustedProxies.ClientIP(req)
	}

	allowed, retryAfter := s.loginLimiter.Allow(clientIP)
	if !allowed {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		return nil, huma.ErrorWithHeaders(
			huma.Error429TooManyRequests("too many login attempts; please try again later"),
			http.Header{"Retry-After": []string{strconv.Itoa(secs)}},
		)
	}

	ok, err := auth.VerifyPassword(input.Body.Password, s.householdPasswordHash)
	if err != nil || !ok {
		return nil, huma.Error401Unauthorized("invalid household password")
	}

	rawToken, sess, err := s.sessions.CreateSession(ctx, input.UserAgent, clientIP)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to create session")
	}

	cookie := &http.Cookie{
		Name:     s.sessions.CookieName(),
		Value:    rawToken,
		Path:     "/",
		Expires:  sess.ExpiresAt,
		MaxAge:   int(time.Until(sess.ExpiresAt).Seconds()),
		HttpOnly: true,
		Secure:   s.sessions.SecureCookie(),
		SameSite: http.SameSiteLaxMode,
	}

	return &LoginOutput{
		SetCookie: cookie.String(),
		Body: SessionResponseBody{
			Authenticated:      true,
			ActiveProfileID:    sess.ActiveProfileID,
			UnlockedProfileIDs: sess.UnlockedProfileIDs(),
			CSRFToken:          sess.CSRFToken,
			ExpiresAt:          sess.ExpiresAt.Format(time.RFC3339),
		},
	}, nil
}

func (s *Server) handleLogout(ctx context.Context, _ *struct{}) (*LogoutOutput, error) {
	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	if err := s.sessions.DeleteSession(ctx, sess.ID); err != nil {
		return nil, huma.Error500InternalServerError("failed to delete session")
	}

	cleared := &http.Cookie{
		Name:     s.sessions.CookieName(),
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.sessions.SecureCookie(),
		SameSite: http.SameSiteLaxMode,
	}

	resp := &LogoutOutput{
		SetCookie:     cleared.String(),
		ClearSiteData: `"cache", "storage"`,
	}
	resp.Body.LoggedOut = true
	resp.Body.ClearClientCache = true
	return resp, nil
}

func (s *Server) handleGetSession(ctx context.Context, _ *struct{}) (*SessionOutput, error) {
	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	activeProfileID, unlocked := s.validateSessionProfiles(ctx, sess)

	return &SessionOutput{
		Body: SessionResponseBody{
			Authenticated:      true,
			ActiveProfileID:    activeProfileID,
			UnlockedProfileIDs: unlocked,
			CSRFToken:          sess.CSRFToken,
			ExpiresAt:          sess.ExpiresAt.Format(time.RFC3339),
		},
	}, nil
}

// validateSessionProfiles checks the session's active_profile_id and unlock
// grants against current profiles in SQLite. If active_profile_id refers to a
// deleted profile or a PIN-locked profile without a matching grant, it is
// returned as nil so the client cannot enter a locked profile.
func (s *Server) validateSessionProfiles(ctx context.Context, sess *auth.Session) (*string, []string) {
	if s.db == nil || sess == nil {
		return nil, []string{}
	}
	profiles, err := s.db.ReadQueries().ListProfiles(ctx)
	if err != nil {
		return nil, []string{}
	}

	var validActive *string
	unlocked := make([]string, 0, len(sess.UnlockedProfileGrant))
	for _, p := range profiles {
		hasPIN := p.PinHash.Valid && p.PinHash.String != ""
		isUnlocked := sess.HasUnlockedProfile(p.ID, p.PinHash.String)
		if hasPIN && isUnlocked {
			unlocked = append(unlocked, p.ID)
		}
		if sess.ActiveProfileID != nil && *sess.ActiveProfileID == p.ID && isUnlocked {
			id := p.ID
			validActive = &id
		}
	}
	return validActive, unlocked
}
