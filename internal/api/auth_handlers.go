package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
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

type ChangePasswordInput struct {
	Body struct {
		CurrentPassword string `json:"current_password" minLength:"1" maxLength:"1024" doc:"Current household password"`
		NewPassword     string `json:"new_password" minLength:"8" maxLength:"1024" doc:"New household password (at least 8 characters)"`
	}
}

type ChangePasswordOutput struct {
	Body struct {
		PasswordChanged bool `json:"password_changed" doc:"Confirms the household password was updated and other active sessions were revoked"`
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

type bufferedAuthResponseWriter struct {
	header      http.Header
	body        bytes.Buffer
	status      int
	wroteHeader bool
}

func (b *bufferedAuthResponseWriter) Header() http.Header {
	return b.header
}

func (b *bufferedAuthResponseWriter) WriteHeader(code int) {
	if !b.wroteHeader {
		b.status = code
		b.wroteHeader = true
	}
}

func (b *bufferedAuthResponseWriter) Write(p []byte) (int, error) {
	if !b.wroteHeader {
		b.WriteHeader(http.StatusOK)
	}
	return b.body.Write(p)
}

// redactAuthErrorResponsesMiddleware ensures password endpoints never echo
// submitted plaintext values or raw JSON parser fragments in error responses.
func redactAuthErrorResponsesMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || (r.URL.Path != "/api/auth/password" && r.URL.Path != "/api/auth/login") {
			next.ServeHTTP(w, r)
			return
		}

		buf := &bufferedAuthResponseWriter{
			header: make(http.Header),
			status: http.StatusOK,
		}
		next.ServeHTTP(buf, r)

		for k, vals := range buf.header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		if buf.status < http.StatusBadRequest {
			w.WriteHeader(buf.status)
			_, _ = w.Write(buf.body.Bytes())
			return
		}

		sanitized := sanitizeAuthErrorBody(buf.status, buf.body.Bytes())
		w.Header().Del("Content-Length")
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/problem+json")
		}
		w.WriteHeader(buf.status)
		_, _ = w.Write(sanitized)
	})
}

func sanitizeAuthErrorBody(status int, raw []byte) []byte {
	fallback := func(detail string) []byte {
		out, _ := json.Marshal(map[string]any{
			"status": status,
			"title":  http.StatusText(status),
			"detail": detail,
		})
		return append(out, '\n')
	}

	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return fallback("request failed")
	}

	if errs, ok := payload["errors"].([]any); ok && len(errs) > 0 {
		if status == http.StatusBadRequest {
			return fallback("invalid request body")
		}
		sanitizedErrs := make([]map[string]any, 0, len(errs))
		for _, item := range errs {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			clean := map[string]any{}
			if loc, ok := m["location"].(string); ok {
				switch loc {
				case "body", "body.password", "body.current_password", "body.new_password":
					clean["location"] = loc
				default:
					clean["location"] = "body"
				}
			}
			if msg, ok := m["message"].(string); ok {
				if strings.HasPrefix(msg, "invalid character") || strings.Contains(msg, "cannot unmarshal") {
					clean["message"] = "invalid field value"
				} else {
					clean["message"] = msg
				}
			}
			sanitizedErrs = append(sanitizedErrs, clean)
		}
		payload["errors"] = sanitizedErrs
	} else if status == http.StatusBadRequest {
		if detail, ok := payload["detail"].(string); ok {
			lower := strings.ToLower(detail)
			if strings.Contains(lower, "json") || strings.Contains(lower, "decode") ||
				strings.Contains(lower, "parse") || strings.Contains(lower, "eof") ||
				strings.Contains(lower, "invalid character") {
				return fallback("invalid request body")
			}
		}
	}

	out, err := json.Marshal(payload)
	if err != nil {
		return fallback("request failed")
	}
	return append(out, '\n')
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

	huma.Register(s.api, huma.Operation{
		OperationID: "auth-change-password",
		Method:      http.MethodPost,
		Path:        "/api/auth/password",
		Summary:     "Change household password",
		Description: "Verifies the current household password, persists a new Argon2id hash in SQLite, and revokes all other active sessions while keeping the caller signed in.",
		Tags:        []string{"Auth"},
	}, s.handleChangePassword)
}

var (
	errStaleCredential = errors.New("household credential changed concurrently")
	errStaleSession    = errors.New("session is no longer active")
)

// readDBHouseholdPasswordHash reads the persisted SQLite household password
// override, returning ("", false, nil) when no override exists (.env fallback).
func readDBHouseholdPasswordHash(ctx context.Context, q *sqlc.Queries) (string, bool, error) {
	row, err := q.GetSetting(ctx, auth.HouseholdPasswordHashSettingKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	var storedHash string
	if unmarshalErr := json.Unmarshal([]byte(row.ValueJson), &storedHash); unmarshalErr != nil {
		return "", false, errors.New("stored household password hash is invalid")
	}
	if err := auth.ValidatePHCHash(storedHash); err != nil {
		return "", false, errors.New("stored household password hash is invalid")
	}
	return storedHash, true, nil
}

// activeHouseholdPasswordHash returns the active Argon2id hash to verify against
// alongside the exact DB override value (or "" if the .env fallback was used).
func (s *Server) activeHouseholdPasswordHash(ctx context.Context) (activeHash string, dbOverride string, err error) {
	if s.db != nil {
		storedHash, hasOverride, readErr := readDBHouseholdPasswordHash(ctx, s.db.ReadQueries())
		if readErr != nil {
			return "", "", readErr
		}
		if hasOverride {
			return storedHash, storedHash, nil
		}
	}
	if s.householdPasswordHash == "" {
		return "", "", errors.New("authentication is not configured")
	}
	return s.householdPasswordHash, "", nil
}

func (s *Server) handleLogin(ctx context.Context, input *LoginInput) (*LoginOutput, error) {
	if s.sessions == nil || s.db == nil {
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

	activeHash, verifiedDBOverride, err := s.activeHouseholdPasswordHash(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("authentication is not configured")
	}

	if len(input.Body.Password) > auth.MaxPasswordLength {
		return nil, huma.Error401Unauthorized("invalid household password")
	}

	ok, err := auth.VerifyPassword(input.Body.Password, activeHash)
	if err != nil || !ok {
		return nil, huma.Error401Unauthorized("invalid household password")
	}

	if s.beforeAuthWrite != nil {
		s.beforeAuthWrite("login")
	}

	var (
		rawToken string
		sess     *auth.Session
	)
	err = s.db.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		q := sqlc.New(tx)
		currentDBOverride, _, readErr := readDBHouseholdPasswordHash(ctx, q)
		if readErr != nil {
			return readErr
		}
		if currentDBOverride != verifiedDBOverride {
			return errStaleCredential
		}
		var createErr error
		rawToken, sess, createErr = s.sessions.CreateSessionTx(ctx, q, input.UserAgent, clientIP)
		return createErr
	})
	if err != nil {
		if errors.Is(err, errStaleCredential) {
			return nil, huma.Error401Unauthorized("invalid household password")
		}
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

func (s *Server) handleChangePassword(ctx context.Context, input *ChangePasswordInput) (*ChangePasswordOutput, error) {
	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if s.db == nil || s.sessions == nil {
		return nil, huma.Error500InternalServerError("authentication is not configured")
	}

	if err := auth.ValidatePassword(input.Body.NewPassword); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}

	clientIP := ""
	if req := requestFromContext(ctx); req != nil {
		clientIP = s.trustedProxies.ClientIP(req)
	}

	allowed, retryAfter := s.passwordChangeLimiter.Allow(clientIP)
	if !allowed {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		return nil, huma.ErrorWithHeaders(
			huma.Error429TooManyRequests("too many password change attempts; please try again later"),
			http.Header{"Retry-After": []string{strconv.Itoa(secs)}},
		)
	}

	activeHash, verifiedDBOverride, err := s.activeHouseholdPasswordHash(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("authentication is not configured")
	}

	if input.Body.CurrentPassword == "" || len(input.Body.CurrentPassword) > auth.MaxPasswordLength {
		return nil, huma.Error400BadRequest("current household password is incorrect")
	}

	matched, err := auth.VerifyPassword(input.Body.CurrentPassword, activeHash)
	if err != nil || !matched {
		return nil, huma.Error400BadRequest("current household password is incorrect")
	}

	newHash, err := auth.HashPasswordWithParams(input.Body.NewPassword, s.argon2Params)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to update household password")
	}
	encodedHash, err := json.Marshal(newHash)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to update household password")
	}

	if s.beforeAuthWrite != nil {
		s.beforeAuthWrite("change-password")
	}

	if err := s.db.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		nowTime := s.clock().UTC()
		now := nowTime.Format(time.RFC3339)
		q := sqlc.New(tx)
		currentDBOverride, _, readErr := readDBHouseholdPasswordHash(ctx, q)
		if readErr != nil {
			return readErr
		}
		if currentDBOverride != verifiedDBOverride {
			return errStaleCredential
		}

		sessionRow, sessErr := q.GetSessionByID(ctx, sess.ID)
		if sessErr != nil {
			if errors.Is(sessErr, sql.ErrNoRows) {
				return errStaleSession
			}
			return sessErr
		}
		expiresAt, parseErr := time.Parse(time.RFC3339, sessionRow.ExpiresAt)
		if parseErr != nil || !expiresAt.After(nowTime) {
			return errStaleSession
		}

		if err := q.UpsertSetting(ctx, sqlc.UpsertSettingParams{
			Key:       auth.HouseholdPasswordHashSettingKey,
			ValueJson: string(encodedHash),
			UpdatedAt: now,
		}); err != nil {
			return err
		}
		return q.DeleteOtherSessions(ctx, sess.ID)
	}); err != nil {
		if errors.Is(err, errStaleCredential) || errors.Is(err, errStaleSession) {
			return nil, huma.Error401Unauthorized("session or credentials changed; please sign in again")
		}
		return nil, huma.Error500InternalServerError("failed to persist household password")
	}

	resp := &ChangePasswordOutput{}
	resp.Body.PasswordChanged = true
	return resp, nil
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
