package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

// ProfileDTO is the public representation of a viewer profile.
// It never exposes pin_hash; callers inspect has_pin and is_locked instead.
// When is_locked is true, protected fields (member_profile_ids, preferences)
// are omitted/redacted until the profile is unlocked in the current session.
type ProfileDTO struct {
	ID               string         `json:"id" doc:"Profile UUID"`
	Name             string         `json:"name" doc:"Display name"`
	Kind             string         `json:"kind" enum:"individual,household" doc:"Profile kind (individual or household)"`
	HasPIN           bool           `json:"has_pin" doc:"Whether this profile is protected by a 4-6 digit PIN"`
	IsLocked         bool           `json:"is_locked" doc:"Whether this profile is currently PIN-locked in the caller's session"`
	MemberProfileIDs []string       `json:"member_profile_ids,omitempty" doc:"Member individual profile IDs (omitted when profile is PIN-locked)"`
	Preferences      map[string]any `json:"preferences,omitempty" doc:"Arbitrary non-secret viewer preferences (omitted when profile is PIN-locked)"`
	CreatedAt        string         `json:"created_at" doc:"Creation timestamp (UTC RFC3339)"`
	UpdatedAt        string         `json:"updated_at" doc:"Last update timestamp (UTC RFC3339)"`
}

type ListProfilesOutput struct {
	Body struct {
		Profiles []ProfileDTO `json:"profiles"`
	}
}

type CreateProfileInput struct {
	Body struct {
		Name             string         `json:"name" minLength:"1" maxLength:"80" doc:"Unique profile display name"`
		Kind             string         `json:"kind" enum:"individual,household" doc:"Profile kind"`
		PIN              *string        `json:"pin,omitempty" doc:"Optional 4-6 digit numeric PIN"`
		MemberProfileIDs []string       `json:"member_profile_ids,omitempty" doc:"Optional member profile IDs (household profiles only)"`
		Preferences      map[string]any `json:"preferences,omitempty" doc:"Optional viewer preferences"`
	}
}

type ProfileOutput struct {
	Body ProfileDTO
}

type UpdateProfileInput struct {
	ID   string `path:"id" doc:"Profile ID"`
	Body struct {
		Name             *string        `json:"name,omitempty" minLength:"1" maxLength:"80" doc:"Updated display name"`
		PIN              *string        `json:"pin,omitempty" doc:"New 4-6 digit numeric PIN"`
		ClearPIN         bool           `json:"clear_pin,omitempty" doc:"Remove the existing PIN from this profile"`
		MemberProfileIDs *[]string      `json:"member_profile_ids,omitempty" doc:"Replacement member profile IDs (household profiles only)"`
		Preferences      map[string]any `json:"preferences,omitempty" doc:"Replacement viewer preferences"`
	}
}

type DeleteProfileInput struct {
	ID string `path:"id" doc:"Profile ID"`
}

type SelectProfileInput struct {
	ID   string `path:"id" doc:"Profile ID"`
	Body struct {
		PIN *string `json:"pin,omitempty" doc:"4-6 digit PIN required when selecting a locked profile"`
	}
}

type SelectProfileOutput struct {
	Body struct {
		Profile            ProfileDTO `json:"profile"`
		ActiveProfileID    string     `json:"active_profile_id"`
		UnlockedProfileIDs []string   `json:"unlocked_profile_ids"`
	}
}

func (s *Server) registerProfileRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-profiles",
		Method:      http.MethodGet,
		Path:        "/api/profiles",
		Summary:     "List viewer profiles",
		Description: "Lists viewer profiles for the picker, redacting preferences and household members for PIN-locked profiles until unlocked in the session.",
		Tags:        []string{"Profiles"},
	}, s.handleListProfiles)

	huma.Register(s.api, huma.Operation{
		OperationID:   "create-profile",
		Method:        http.MethodPost,
		Path:          "/api/profiles",
		Summary:       "Create viewer profile",
		Description:   "Creates an individual or household profile with optional member mappings and optional 4-6 digit Argon2id PIN.",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Profiles"},
	}, s.handleCreateProfile)

	huma.Register(s.api, huma.Operation{
		OperationID: "update-profile",
		Method:      http.MethodPatch,
		Path:        "/api/profiles/{id}",
		Summary:     "Update viewer profile",
		Description: "Updates profile name, preferences, household members, or PIN. Requires the profile to be unlocked in the current session if PIN-protected; PIN changes invalidate prior unlock grants in other sessions.",
		Tags:        []string{"Profiles"},
	}, s.handleUpdateProfile)

	huma.Register(s.api, huma.Operation{
		OperationID:   "delete-profile",
		Method:        http.MethodDelete,
		Path:          "/api/profiles/{id}",
		Summary:       "Delete viewer profile",
		Description:   "Deletes a viewer profile. Requires the profile to be unlocked in the current session if PIN-protected.",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Profiles"},
	}, s.handleDeleteProfile)

	huma.Register(s.api, huma.Operation{
		OperationID: "select-profile",
		Method:      http.MethodPost,
		Path:        "/api/profiles/{id}/select",
		Summary:     "Select active profile",
		Description: "Sets the active viewer profile on the current session, verifying and recording a versioned unlock grant when PIN-protected (rate-limited on failed attempts).",
		Tags:        []string{"Profiles"},
	}, s.handleSelectProfile)
}

func (s *Server) handleListProfiles(ctx context.Context, _ *struct{}) (*ListProfilesOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	sess, _ := auth.SessionFromContext(ctx)

	profiles, err := s.db.ReadQueries().ListProfiles(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list profiles")
	}

	allMembers, err := s.db.ReadQueries().ListAllProfileMembers(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list profile members")
	}
	membersByHousehold := make(map[string][]string)
	for _, m := range allMembers {
		membersByHousehold[m.HouseholdProfileID] = append(membersByHousehold[m.HouseholdProfileID], m.MemberProfileID)
	}

	out := &ListProfilesOutput{}
	out.Body.Profiles = make([]ProfileDTO, 0, len(profiles))
	for _, p := range profiles {
		isLocked := isProfileLockedForSession(sess, p)
		out.Body.Profiles = append(out.Body.Profiles, profileToDTO(p, membersByHousehold[p.ID], isLocked))
	}
	return out, nil
}

func (s *Server) handleCreateProfile(ctx context.Context, input *CreateProfileInput) (*ProfileOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	name := strings.TrimSpace(input.Body.Name)
	if name == "" {
		return nil, huma.Error400BadRequest("profile name must not be empty")
	}

	kind := input.Body.Kind
	if kind != "individual" && kind != "household" {
		return nil, huma.Error400BadRequest("profile kind must be 'individual' or 'household'")
	}

	if kind != "household" && len(input.Body.MemberProfileIDs) > 0 {
		return nil, huma.Error400BadRequest("member_profile_ids is only valid for household profiles")
	}

	var pinHash sql.NullString
	if input.Body.PIN != nil && *input.Body.PIN != "" {
		hashed, err := auth.HashPINWithParams(*input.Body.PIN, s.argon2Params)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		pinHash = sql.NullString{String: hashed, Valid: true}
	}

	prefs := input.Body.Preferences
	if prefs == nil {
		prefs = map[string]any{}
	}
	prefsJSON, err := json.Marshal(prefs)
	if err != nil {
		return nil, huma.Error400BadRequest("invalid preferences JSON")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	profileID := uuid.NewString()
	memberIDs := dedupeStrings(input.Body.MemberProfileIDs)

	var created sqlc.Profile
	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, lookupErr := q.GetProfileByName(ctx, name); lookupErr == nil {
			return huma.Error409Conflict("a profile with that name already exists")
		} else if !errors.Is(lookupErr, sql.ErrNoRows) {
			return huma.Error500InternalServerError("failed to check profile name uniqueness")
		}

		if err := validateHouseholdMembers(ctx, q, profileID, memberIDs); err != nil {
			return err
		}

		var createErr error
		created, createErr = q.CreateProfile(ctx, sqlc.CreateProfileParams{
			ID:              profileID,
			Name:            name,
			Kind:            kind,
			PinHash:         pinHash,
			PreferencesJson: string(prefsJSON),
			CreatedAt:       now,
			UpdatedAt:       now,
		})
		if createErr != nil {
			return huma.Error500InternalServerError("failed to create profile")
		}

		for _, memberID := range memberIDs {
			if err := q.AddProfileMember(ctx, sqlc.AddProfileMemberParams{
				HouseholdProfileID: profileID,
				MemberProfileID:    memberID,
			}); err != nil {
				return huma.Error500InternalServerError("failed to add household profile member")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	isLocked := created.PinHash.Valid && created.PinHash.String != ""
	return &ProfileOutput{
		Body: profileToDTO(created, memberIDs, isLocked),
	}, nil
}

func (s *Server) handleUpdateProfile(ctx context.Context, input *UpdateProfileInput) (*ProfileOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	// Pre-hash any new PIN outside the BEGIN IMMEDIATE write transaction so
	// Argon2id CPU work does not hold the SQLite write lock.
	var newPinHash sql.NullString
	pinSpecified := false
	if input.Body.ClearPIN {
		pinSpecified = true
		newPinHash = sql.NullString{}
	} else if input.Body.PIN != nil {
		pinSpecified = true
		if *input.Body.PIN == "" {
			newPinHash = sql.NullString{}
		} else {
			hashed, hashErr := auth.HashPINWithParams(*input.Body.PIN, s.argon2Params)
			if hashErr != nil {
				return nil, huma.Error400BadRequest(hashErr.Error())
			}
			newPinHash = sql.NullString{String: hashed, Valid: true}
		}
	}

	var encodedPrefs string
	prefsSpecified := false
	if input.Body.Preferences != nil {
		encoded, marshalErr := json.Marshal(input.Body.Preferences)
		if marshalErr != nil {
			return nil, huma.Error400BadRequest("invalid preferences JSON")
		}
		encodedPrefs = string(encoded)
		prefsSpecified = true
	}

	now := time.Now().UTC().Format(time.RFC3339)
	var updated sqlc.Profile
	var finalMemberIDs []string

	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		existing, err := q.GetProfile(ctx, input.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("profile not found")
			}
			return huma.Error500InternalServerError("failed to fetch profile")
		}

		// Re-read the fresh session row inside the write transaction so we
		// validate against up-to-date grants and never overwrite a concurrent
		// clearing of active_profile_id.
		sessionRow, err := q.GetSessionByID(ctx, sess.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error401Unauthorized("invalid or expired session")
			}
			return huma.Error500InternalServerError("failed to fetch session")
		}
		freshGrants := auth.ParseUnlockedGrants(sessionRow.UnlockedProfilesJson)
		if existing.PinHash.Valid && existing.PinHash.String != "" && !auth.HasMatchingPINGrant(freshGrants, existing.ID, existing.PinHash.String) {
			return huma.Error403Forbidden("profile is PIN-locked; unlock it before accessing or modifying")
		}

		name := existing.Name
		if input.Body.Name != nil {
			trimmed := strings.TrimSpace(*input.Body.Name)
			if trimmed == "" {
				return huma.Error400BadRequest("profile name must not be empty")
			}
			name = trimmed
		}

		pinHash := existing.PinHash
		if pinSpecified {
			pinHash = newPinHash
		}

		prefsJSON := existing.PreferencesJson
		if prefsSpecified {
			prefsJSON = encodedPrefs
		}

		if input.Body.MemberProfileIDs != nil && existing.Kind != "household" {
			return huma.Error400BadRequest("member_profile_ids is only valid for household profiles")
		}

		if name != existing.Name {
			if other, lookupErr := q.GetProfileByName(ctx, name); lookupErr == nil && other.ID != existing.ID {
				return huma.Error409Conflict("a profile with that name already exists")
			} else if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
				return huma.Error500InternalServerError("failed to check profile name uniqueness")
			}
		}

		if input.Body.MemberProfileIDs != nil {
			memberIDs := dedupeStrings(*input.Body.MemberProfileIDs)
			if err := validateHouseholdMembers(ctx, q, existing.ID, memberIDs); err != nil {
				return err
			}
			if err := q.ClearProfileMembers(ctx, existing.ID); err != nil {
				return huma.Error500InternalServerError("failed to update household members")
			}
			for _, memberID := range memberIDs {
				if err := q.AddProfileMember(ctx, sqlc.AddProfileMemberParams{
					HouseholdProfileID: existing.ID,
					MemberProfileID:    memberID,
				}); err != nil {
					return huma.Error500InternalServerError("failed to add household member")
				}
			}
			finalMemberIDs = memberIDs
		} else {
			members, err := q.ListProfileMembers(ctx, existing.ID)
			if err == nil {
				finalMemberIDs = make([]string, 0, len(members))
				for _, m := range members {
					finalMemberIDs = append(finalMemberIDs, m.ID)
				}
			}
		}

		var updateErr error
		updated, updateErr = q.UpdateProfile(ctx, sqlc.UpdateProfileParams{
			Name:            name,
			PinHash:         pinHash,
			PreferencesJson: prefsJSON,
			UpdatedAt:       now,
			ID:              existing.ID,
		})
		if updateErr != nil {
			return huma.Error500InternalServerError("failed to update profile")
		}

		// When a PIN is set, changed, or cleared, update the caller's fresh
		// session grant (preserving fresh active_profile_id) and clear
		// active_profile_id on other sessions when a PIN is set/changed.
		if pinSpecified && pinHash != existing.PinHash {
			if pinHash.Valid && pinHash.String != "" {
				freshGrants[existing.ID] = auth.PINFingerprint(pinHash.String)
				if err := q.ClearActiveProfileForOtherSessions(ctx, sqlc.ClearActiveProfileForOtherSessionsParams{
					ActiveProfileID: sql.NullString{String: existing.ID, Valid: true},
					ID:              sess.ID,
				}); err != nil {
					return huma.Error500InternalServerError("failed to revoke other sessions for PIN-updated profile")
				}
			} else {
				delete(freshGrants, existing.ID)
			}
			var freshActive *string
			if sessionRow.ActiveProfileID.Valid && sessionRow.ActiveProfileID.String != "" {
				v := sessionRow.ActiveProfileID.String
				freshActive = &v
			}
			if s.sessions != nil {
				if err := s.sessions.UpdateActiveProfileTx(ctx, q, sess.ID, freshActive, freshGrants); err != nil {
					return huma.Error500InternalServerError("failed to update session unlock grants")
				}
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return &ProfileOutput{
		Body: profileToDTO(updated, finalMemberIDs, false),
	}, nil
}

func (s *Server) handleDeleteProfile(ctx context.Context, input *DeleteProfileInput) (*struct{}, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		existing, err := q.GetProfile(ctx, input.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("profile not found")
			}
			return huma.Error500InternalServerError("failed to fetch profile")
		}

		sessionRow, err := q.GetSessionByID(ctx, sess.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error401Unauthorized("invalid or expired session")
			}
			return huma.Error500InternalServerError("failed to fetch session")
		}
		freshGrants := auth.ParseUnlockedGrants(sessionRow.UnlockedProfilesJson)
		if existing.PinHash.Valid && existing.PinHash.String != "" && !auth.HasMatchingPINGrant(freshGrants, existing.ID, existing.PinHash.String) {
			return huma.Error403Forbidden("profile is PIN-locked; unlock it before accessing or modifying")
		}

		if err := q.DeleteProfile(ctx, existing.ID); err != nil {
			return huma.Error500InternalServerError("failed to delete profile")
		}

		if s.sessions != nil {
			var nextActive *string
			if sessionRow.ActiveProfileID.Valid && sessionRow.ActiveProfileID.String != "" && sessionRow.ActiveProfileID.String != existing.ID {
				v := sessionRow.ActiveProfileID.String
				nextActive = &v
			}
			delete(freshGrants, existing.ID)
			if err := s.sessions.UpdateActiveProfileTx(ctx, q, sess.ID, nextActive, freshGrants); err != nil {
				return huma.Error500InternalServerError("failed to update session after profile deletion")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &struct{}{}, nil
}

func (s *Server) handleSelectProfile(ctx context.Context, input *SelectProfileInput) (*SelectProfileOutput, error) {
	if s.db == nil || s.sessions == nil {
		return nil, huma.Error500InternalServerError("server is not initialized")
	}

	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	profile, err := s.db.ReadQueries().GetProfile(ctx, input.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, huma.Error404NotFound("profile not found")
		}
		return nil, huma.Error500InternalServerError("failed to fetch profile")
	}

	clientIP := ""
	if req := requestFromContext(ctx); req != nil {
		clientIP = s.trustedProxies.ClientIP(req)
	}

	// Verify submitted PIN outside the SQLite BEGIN IMMEDIATE write lock so
	// Argon2id CPU work never blocks concurrent writers. Atomically reserve
	// rate-limit capacity before invoking Argon2id.
	verifiedPinHash := ""
	if profile.PinHash.Valid && profile.PinHash.String != "" {
		if !sess.HasUnlockedProfile(profile.ID, profile.PinHash.String) {
			if input.Body.PIN == nil || *input.Body.PIN == "" {
				return nil, huma.Error403Forbidden("profile PIN required")
			}

			var reservation auth.PINReservation
			if s.pinLimiter != nil {
				var allowed bool
				var retryAfter time.Duration
				reservation, allowed, retryAfter = s.pinLimiter.Reserve(profile.ID, sess.ID, clientIP)
				if !allowed {
					secs := int(math.Ceil(retryAfter.Seconds()))
					if secs < 1 {
						secs = 1
					}
					return nil, huma.ErrorWithHeaders(
						huma.Error429TooManyRequests("too many failed profile PIN attempts; please try again later"),
						http.Header{"Retry-After": []string{strconv.Itoa(secs)}},
					)
				}
			}

			valid, verifyErr := auth.VerifyPIN(*input.Body.PIN, profile.PinHash.String)
			if verifyErr != nil || !valid {
				return nil, huma.Error403Forbidden("invalid profile PIN")
			}
			if s.pinLimiter != nil {
				s.pinLimiter.ReleaseSuccess(reservation)
			}
			verifiedPinHash = profile.PinHash.String
		}
	}

	// Re-read both the profile and session inside a BEGIN IMMEDIATE write
	// transaction to guarantee a concurrent PIN change cannot be bypassed or
	// overwritten by a stale grant or stale active_profile_id.
	var finalProfile sqlc.Profile
	var memberIDs []string
	var unlockedIDs []string

	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		freshProfile, err := q.GetProfile(ctx, input.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("profile not found")
			}
			return huma.Error500InternalServerError("failed to fetch profile")
		}

		sessionRow, err := q.GetSessionByID(ctx, sess.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error401Unauthorized("invalid or expired session")
			}
			return huma.Error500InternalServerError("failed to fetch session")
		}

		freshGrants := auth.ParseUnlockedGrants(sessionRow.UnlockedProfilesJson)
		if freshProfile.PinHash.Valid && freshProfile.PinHash.String != "" {
			verifiedForCurrent := verifiedPinHash != "" && verifiedPinHash == freshProfile.PinHash.String
			alreadyUnlocked := auth.HasMatchingPINGrant(freshGrants, freshProfile.ID, freshProfile.PinHash.String)
			if !verifiedForCurrent && !alreadyUnlocked {
				return huma.Error403Forbidden("profile PIN required or changed; please re-enter PIN")
			}
			if verifiedForCurrent {
				freshGrants[freshProfile.ID] = auth.PINFingerprint(freshProfile.PinHash.String)
			}
		}

		activeID := freshProfile.ID
		if err := s.sessions.UpdateActiveProfileTx(ctx, q, sess.ID, &activeID, freshGrants); err != nil {
			return huma.Error500InternalServerError("failed to update active profile")
		}

		members, err := q.ListProfileMembers(ctx, freshProfile.ID)
		if err == nil {
			memberIDs = make([]string, 0, len(members))
			for _, m := range members {
				memberIDs = append(memberIDs, m.ID)
			}
		}

		unlockedIDs = make([]string, 0, len(freshGrants))
		for id := range freshGrants {
			unlockedIDs = append(unlockedIDs, id)
		}
		sort.Strings(unlockedIDs)
		finalProfile = freshProfile
		return nil
	})
	if err != nil {
		return nil, err
	}

	out := &SelectProfileOutput{}
	out.Body.Profile = profileToDTO(finalProfile, memberIDs, false)
	out.Body.ActiveProfileID = finalProfile.ID
	out.Body.UnlockedProfileIDs = unlockedIDs
	return out, nil
}

// RequireProfileUnlocked enforces server-side PIN protection on PIN-locked profiles.
// Returns 403 Forbidden if profile has a PIN and the session does not hold a
// grant matching the profile's current pin_hash fingerprint.
func (s *Server) RequireProfileUnlocked(ctx context.Context, profile sqlc.Profile) error {
	if !profile.PinHash.Valid || profile.PinHash.String == "" {
		return nil
	}
	sess, ok := auth.SessionFromContext(ctx)
	if !ok {
		return huma.Error401Unauthorized("authentication required")
	}
	if !sess.HasUnlockedProfile(profile.ID, profile.PinHash.String) {
		return huma.Error403Forbidden("profile is PIN-locked; unlock it before accessing or modifying")
	}
	return nil
}

func isProfileLockedForSession(sess *auth.Session, profile sqlc.Profile) bool {
	if !profile.PinHash.Valid || profile.PinHash.String == "" {
		return false
	}
	return !sess.HasUnlockedProfile(profile.ID, profile.PinHash.String)
}

func validateHouseholdMembers(ctx context.Context, q *sqlc.Queries, householdID string, memberIDs []string) error {
	for _, memberID := range memberIDs {
		if memberID == householdID {
			return huma.Error400BadRequest("household profile cannot reference itself as a member")
		}
		member, err := q.GetProfile(ctx, memberID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error400BadRequest("member profile not found: " + memberID)
			}
			return huma.Error500InternalServerError("failed to validate member profile")
		}
		if member.Kind != "individual" {
			return huma.Error400BadRequest("household members must be individual profiles")
		}
	}
	return nil
}

func profileToDTO(p sqlc.Profile, memberIDs []string, isLocked bool) ProfileDTO {
	dto := ProfileDTO{
		ID:        p.ID,
		Name:      p.Name,
		Kind:      p.Kind,
		HasPIN:    p.PinHash.Valid && p.PinHash.String != "",
		IsLocked:  isLocked,
		CreatedAt: p.CreatedAt,
		UpdatedAt: p.UpdatedAt,
	}
	if isLocked {
		// Redact protected metadata (preferences and household members) until unlocked.
		return dto
	}

	if memberIDs == nil {
		memberIDs = []string{}
	}
	prefs := map[string]any{}
	if p.PreferencesJson != "" {
		_ = json.Unmarshal([]byte(p.PreferencesJson), &prefs)
	}
	dto.MemberProfileIDs = memberIDs
	dto.Preferences = prefs
	return dto
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
