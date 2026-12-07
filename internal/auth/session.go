package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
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
	ID                   string
	ActiveProfileID      *string
	UnlockedProfileGrant map[string]string
	CSRFToken            string
	CreatedAt            time.Time
	LastSeenAt           time.Time
	ExpiresAt            time.Time
}

// HasUnlockedProfile reports whether profileID has a valid unlock grant in this
// session matching the profile's current Argon2id pin_hash. When currentPinHash
// is empty, the profile is not PIN-protected and this returns true.
func (s *Session) HasUnlockedProfile(profileID, currentPinHash string) bool {
	if s == nil {
		return currentPinHash == ""
	}
	return HasMatchingPINGrant(s.UnlockedProfileGrant, profileID, currentPinHash)
}

// HasMatchingPINGrant checks whether grants contains a fingerprint matching
// currentPinHash for profileID. Returns true when currentPinHash is empty.
func HasMatchingPINGrant(grants map[string]string, profileID, currentPinHash string) bool {
	if currentPinHash == "" {
		return true
	}
	if len(grants) == 0 {
		return false
	}
	granted, ok := grants[profileID]
	if !ok || granted == "" {
		return false
	}
	expected := PINFingerprint(currentPinHash)
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(granted), []byte(expected)) == 1
}

// UnlockedProfileIDs returns the sorted list of profile IDs with grants in this session.
func (s *Session) UnlockedProfileIDs() []string {
	if s == nil || len(s.UnlockedProfileGrant) == 0 {
		return []string{}
	}
	ids := make([]string, 0, len(s.UnlockedProfileGrant))
	for id := range s.UnlockedProfileGrant {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// CloneUnlockedGrants returns a shallow copy of the session's unlock grants map.
func (s *Session) CloneUnlockedGrants() map[string]string {
	out := make(map[string]string)
	if s == nil {
		return out
	}
	for k, v := range s.UnlockedProfileGrant {
		out[k] = v
	}
	return out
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
	return m.CreateSessionTx(ctx, m.db.WriteQueries(), userAgent, ipAddr)
}

// CreateSessionTx generates a new random session token and persists it using
// the caller's transaction-scoped sqlc.Queries handle.
func (m *SessionManager) CreateSessionTx(ctx context.Context, q *sqlc.Queries, userAgent, ipAddr string) (string, *Session, error) {
	if q == nil {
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

	_, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID:                   sessionID,
		TokenHash:            tokenHash,
		ActiveProfileID:      sql.NullString{},
		UnlockedProfilesJson: "{}",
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
		ID:                   sessionID,
		ActiveProfileID:      nil,
		UnlockedProfileGrant: map[string]string{},
		CSRFToken:            m.CSRFToken(sessionID),
		CreatedAt:            now,
		LastSeenAt:           now,
		ExpiresAt:            expiresAt,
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

	grants := ParseUnlockedGrants(row.UnlockedProfilesJson)

	var activeProfileID *string
	if row.ActiveProfileID.Valid && row.ActiveProfileID.String != "" {
		v := row.ActiveProfileID.String
		activeProfileID = &v
	}

	return &Session{
		ID:                   row.ID,
		ActiveProfileID:      activeProfileID,
		UnlockedProfileGrant: grants,
		CSRFToken:            m.CSRFToken(row.ID),
		CreatedAt:            createdAt,
		LastSeenAt:           lastSeenAt,
		ExpiresAt:            expiresAt,
	}, nil
}

// DeleteSession removes the session row from SQLite.
func (m *SessionManager) DeleteSession(ctx context.Context, sessionID string) error {
	if m.db == nil || sessionID == "" {
		return nil
	}
	return m.db.WriteQueries().DeleteSession(ctx, sessionID)
}

// UpdateActiveProfile updates the session's active_profile_id and versioned
// unlocked_profiles_json map.
func (m *SessionManager) UpdateActiveProfile(
	ctx context.Context,
	sessionID string,
	activeProfileID *string,
	unlockedGrants map[string]string,
) error {
	if m.db == nil {
		return errors.New("database is not initialized")
	}
	return m.UpdateActiveProfileTx(ctx, m.db.WriteQueries(), sessionID, activeProfileID, unlockedGrants)
}

// UpdateActiveProfileTx updates active_profile_id and unlocked_profiles_json
// using the caller's transaction-scoped sqlc.Queries handle.
func (m *SessionManager) UpdateActiveProfileTx(
	ctx context.Context,
	q *sqlc.Queries,
	sessionID string,
	activeProfileID *string,
	unlockedGrants map[string]string,
) error {
	if unlockedGrants == nil {
		unlockedGrants = map[string]string{}
	}
	unlockedJSON, err := json.Marshal(unlockedGrants)
	if err != nil {
		return fmt.Errorf("marshal unlocked profiles: %w", err)
	}

	var active sql.NullString
	if activeProfileID != nil && *activeProfileID != "" {
		active = sql.NullString{String: *activeProfileID, Valid: true}
	}

	return q.UpdateSessionActiveProfile(ctx, sqlc.UpdateSessionActiveProfileParams{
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

// ParseUnlockedGrants parses sessions.unlocked_profiles_json into a map of
// profile_id -> pin_fingerprint. Legacy unversioned array values return an
// empty map so they cannot satisfy PIN fingerprint checks.
func ParseUnlockedGrants(raw string) map[string]string {
	grants := map[string]string{}
	if raw == "" {
		return grants
	}
	if err := json.Unmarshal([]byte(raw), &grants); err == nil && grants != nil {
		return grants
	}
	return map[string]string{}
}

func hashSessionToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
