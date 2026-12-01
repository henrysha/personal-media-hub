package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	DefaultSessionTTL = 30 * 24 * time.Hour

	SessionCookieNamePlain  = "mediahub_session"
	SessionCookieNameSecure = "__Host-mediahub_session"
)

type sessionContextKey struct{}

// Session represents an authenticated household session.
type Session struct {
	ID               string
	ActiveProfileID  *string
	UnlockedProfiles []string
	CSRFToken        string
	CreatedAt        time.Time
	LastSeenAt       time.Time
	ExpiresAt        time.Time
}

// HasUnlockedProfile reports whether profileID has been unlocked in this session.
func (s *Session) HasUnlockedProfile(profileID string) bool {
	if s == nil {
		return false
	}
	return slices.Contains(s.UnlockedProfiles, profileID)
}

// WithSession attaches sess to ctx.
func WithSession(ctx context.Context, sess *Session) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, sess)
}

// SessionFromContext retrieves the authenticated Session from ctx, if present.
func SessionFromContext(ctx context.Context) (*Session, bool) {
	sess, ok := ctx.Value(sessionContextKey{}).(*Session)
	return sess, ok && sess != nil
}

// SessionManager manages household sessions, cookies, and session-bound CSRF tokens.
type SessionManager struct {
	db           *db.DB
	authSecret   []byte
	secureCookie bool
	sessionTTL   time.Duration
	now          func() time.Time
}

// NewSessionManager constructs a SessionManager.
func NewSessionManager(database *db.DB, authSecret string, secureCookie bool) *SessionManager {
	return &SessionManager{
		db:           database,
		authSecret:   []byte(authSecret),
		secureCookie: secureCookie,
		sessionTTL:   DefaultSessionTTL,
		now:          func() time.Time { return time.Now().UTC() },
	}
}

// CookieName returns __Host-mediahub_session when secureCookie is enabled,
// or mediahub_session on local HTTP loopback.
func (m *SessionManager) CookieName() string {
	if m.secureCookie {
		return SessionCookieNameSecure
	}
	return SessionCookieNamePlain
}

// SecureCookie reports whether cookies are marked Secure with the __Host- prefix.
func (m *SessionManager) SecureCookie() bool {
	return m.secureCookie
}

// CreateSession generates a new random session token, stores its SHA-256 hash
// in SQLite, and returns the raw cookie token alongside the Session object.
func (m *SessionManager) CreateSession(ctx context.Context, userAgent, ipAddr string) (string, *Session, error) {
	if m.db == nil {
		return "", nil, errors.New("database is not initialized")
	}

	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		return "", nil, fmt.Errorf("generate session token: %w", err)
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawBytes)
	tokenHash := hashSessionToken(rawToken)

	now := m.now().UTC()
	expiresAt := now.Add(m.sessionTTL)
	sessionID := uuid.NewString()

	if len(userAgent) > 512 {
		userAgent = userAgent[:512]
	}

	_, err := m.db.WriteQueries().CreateSession(ctx, sqlc.CreateSessionParams{
		ID:                   sessionID,
		TokenHash:            tokenHash,
		ActiveProfileID:      sql.NullString{},
		UnlockedProfilesJson: "[]",
		CreatedAt:            now.Format(time.RFC3339),
		LastSeenAt:           now.Format(time.RFC3339),
		ExpiresAt:            expiresAt.Format(time.RFC3339),
		UserAgent:            userAgent,
		IpAddr:               ipAddr,
	})
	if err != nil {
		return "", nil, fmt.Errorf("persist session: %w", err)
	}

	sess := &Session{
		ID:               sessionID,
		ActiveProfileID:  nil,
		UnlockedProfiles: []string{},
		CSRFToken:        m.CSRFToken(sessionID),
		CreatedAt:        now,
		LastSeenAt:       now,
		ExpiresAt:        expiresAt,
	}
	return rawToken, sess, nil
}

// GetSession validates rawToken against the sessions table and returns the
// active Session if found and unexpired.
func (m *SessionManager) GetSession(ctx context.Context, rawToken string) (*Session, error) {
	if m.db == nil || rawToken == "" {
		return nil, nil
	}

	row, err := m.db.ReadQueries().GetSessionByTokenHash(ctx, hashSessionToken(rawToken))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("lookup session: %w", err)
	}

	now := m.now().UTC()
	expiresAt, err := time.Parse(time.RFC3339, row.ExpiresAt)
	if err != nil || !expiresAt.After(now) {
		_ = m.DeleteSession(ctx, row.ID)
		return nil, nil
	}

	createdAt, _ := time.Parse(time.RFC3339, row.CreatedAt)
	lastSeenAt, _ := time.Parse(time.RFC3339, row.LastSeenAt)

	var unlocked []string
	if row.UnlockedProfilesJson != "" {
		_ = json.Unmarshal([]byte(row.UnlockedProfilesJson), &unlocked)
	}
	if unlocked == nil {
		unlocked = []string{}
	}

	var activeProfileID *string
	if row.ActiveProfileID.Valid && row.ActiveProfileID.String != "" {
		v := row.ActiveProfileID.String
		activeProfileID = &v
	}

	return &Session{
		ID:               row.ID,
		ActiveProfileID:  activeProfileID,
		UnlockedProfiles: unlocked,
		CSRFToken:        m.CSRFToken(row.ID),
		CreatedAt:        createdAt,
		LastSeenAt:       lastSeenAt,
		ExpiresAt:        expiresAt,
	}, nil
}

// DeleteSession removes the session row from SQLite.
func (m *SessionManager) DeleteSession(ctx context.Context, sessionID string) error {
	if m.db == nil || sessionID == "" {
		return nil
	}
	return m.db.WriteQueries().DeleteSession(ctx, sessionID)
}

// UpdateActiveProfile updates the session's active_profile_id and unlocked_profiles_json.
func (m *SessionManager) UpdateActiveProfile(
	ctx context.Context,
	sessionID string,
	activeProfileID *string,
	unlockedProfiles []string,
) error {
	if m.db == nil {
		return errors.New("database is not initialized")
	}
	if unlockedProfiles == nil {
		unlockedProfiles = []string{}
	}
	unlockedJSON, err := json.Marshal(unlockedProfiles)
	if err != nil {
		return fmt.Errorf("marshal unlocked profiles: %w", err)
	}

	var active sql.NullString
	if activeProfileID != nil && *activeProfileID != "" {
		active = sql.NullString{String: *activeProfileID, Valid: true}
	}

	return m.db.WriteQueries().UpdateSessionActiveProfile(ctx, sqlc.UpdateSessionActiveProfileParams{
		ActiveProfileID:      active,
		UnlockedProfilesJson: string(unlockedJSON),
		LastSeenAt:           m.now().UTC().Format(time.RFC3339),
		ID:                   sessionID,
	})
}

// CSRFToken computes a session-bound HMAC-SHA256 CSRF token.
func (m *SessionManager) CSRFToken(sessionID string) string {
	mac := hmac.New(sha256.New, m.authSecret)
	mac.Write([]byte("csrf:"))
	mac.Write([]byte(sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyCSRFToken verifies provided against the session's expected CSRF token
// using constant-time comparison.
func (m *SessionManager) VerifyCSRFToken(sessionID, provided string) bool {
	if sessionID == "" || provided == "" {
		return false
	}
	expected := m.CSRFToken(sessionID)
	return hmac.Equal([]byte(expected), []byte(provided))
}

// SetSessionCookie writes the HttpOnly, SameSite=Lax session cookie.
func (m *SessionManager) SetSessionCookie(w http.ResponseWriter, rawToken string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     m.CookieName(),
		Value:    rawToken,
		Path:     "/",
		Expires:  expiresAt,
		MaxAge:   int(time.Until(expiresAt).Seconds()),
		HttpOnly: true,
		Secure:   m.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie expires and clears the session cookie.
func (m *SessionManager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     m.CookieName(),
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   m.secureCookie,
		SameSite: http.SameSiteLaxMode,
	})
}

func hashSessionToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
