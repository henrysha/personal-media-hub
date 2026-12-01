package importers

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// GenericJSONItem is one viewing-history or library entry in a generic_json import.
type GenericJSONItem struct {
	ProfileID        string `json:"profile_id,omitempty"`
	TitleID          string `json:"title_id,omitempty"`
	TMDBID           *int64 `json:"tmdb_id,omitempty"`
	Type             string `json:"type,omitempty"`
	Title            string `json:"title,omitempty"`
	SeasonNumber     *int   `json:"season_number,omitempty"`
	EpisodeNumber    *int   `json:"episode_number,omitempty"`
	EpisodeTitle     string `json:"episode_title,omitempty"`
	WatchedDate      string `json:"watched_date,omitempty"`
	WatchedAt        string `json:"watched_at,omitempty"`
	ProgressSeconds  *int64 `json:"progress_seconds,omitempty"`
	CompletionState  string `json:"completion_state,omitempty"`
	ProviderID       string `json:"provider_id,omitempty"`
	ExternalEventKey string `json:"external_event_key,omitempty"`
	Watchlist        *bool  `json:"watchlist,omitempty"`
	Favorite         *bool  `json:"favorite,omitempty"`
	Rating           *int64 `json:"rating,omitempty"`
	Notes            string `json:"notes,omitempty"`
	StatusOverride   string `json:"status_override,omitempty"`
}

type genericJSONEnvelope struct {
	Items   []GenericJSONItem `json:"items"`
	Events  []GenericJSONItem `json:"events"`
	History []GenericJSONItem `json:"history"`
}

// ValidatedGenericItem is a normalized and validated generic JSON item.
type ValidatedGenericItem struct {
	RowNumber int
	GenericJSONItem
}

// ParseGenericJSON decodes and validates a bounded generic JSON import stream.
// Accepts either a top-level JSON array or an object with "items", "events", or "history".
func ParseGenericJSON(br *bufio.Reader, loc *time.Location) ([]ValidatedGenericItem, error) {
	if err := stripUTF8BOM(br); err != nil {
		return nil, err
	}
	if loc == nil {
		loc = time.UTC
	}

	// Peek first non-whitespace byte to accept either array or object envelope.
	var firstByte byte
	for {
		b, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, ErrEmptyImport
			}
			if errors.Is(err, ErrPayloadTooLarge) {
				return nil, ErrPayloadTooLarge
			}
			return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			firstByte = b
			_ = br.UnreadByte()
			break
		}
	}

	dec := json.NewDecoder(br)
	var rawItems []GenericJSONItem
	switch firstByte {
	case '[':
		if err := dec.Decode(&rawItems); err != nil {
			if errors.Is(err, ErrPayloadTooLarge) {
				return nil, ErrPayloadTooLarge
			}
			return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
		}
	case '{':
		var env genericJSONEnvelope
		if err := dec.Decode(&env); err != nil {
			if errors.Is(err, ErrPayloadTooLarge) {
				return nil, ErrPayloadTooLarge
			}
			return nil, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
		}
		switch {
		case len(env.Items) > 0:
			rawItems = env.Items
		case len(env.Events) > 0:
			rawItems = env.Events
		case len(env.History) > 0:
			rawItems = env.History
		}
	default:
		return nil, fmt.Errorf("%w: expected JSON array or object", ErrInvalidJSON)
	}

	// Reject trailing garbage after the root JSON value.
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if errors.Is(err, ErrPayloadTooLarge) {
			return nil, ErrPayloadTooLarge
		}
		return nil, fmt.Errorf("%w: unexpected trailing data", ErrInvalidJSON)
	}

	if len(rawItems) == 0 {
		return nil, ErrEmptyImport
	}
	if len(rawItems) > MaxRows {
		return nil, ErrTooManyRows
	}

	out := make([]ValidatedGenericItem, 0, len(rawItems))
	for i, item := range rawItems {
		rowNum := i + 1
		item.ProfileID = strings.TrimSpace(item.ProfileID)
		item.TitleID = strings.TrimSpace(item.TitleID)
		item.Type = strings.ToLower(strings.TrimSpace(item.Type))
		item.Title = strings.TrimSpace(item.Title)
		item.EpisodeTitle = strings.TrimSpace(item.EpisodeTitle)
		item.WatchedDate = strings.TrimSpace(item.WatchedDate)
		item.WatchedAt = strings.TrimSpace(item.WatchedAt)
		item.CompletionState = strings.ToLower(strings.TrimSpace(item.CompletionState))
		item.ProviderID = strings.TrimSpace(item.ProviderID)
		item.ExternalEventKey = strings.TrimSpace(item.ExternalEventKey)
		item.Notes = strings.TrimSpace(item.Notes)
		item.StatusOverride = strings.ToLower(strings.TrimSpace(item.StatusOverride))

		for _, s := range []string{
			item.ProfileID, item.TitleID, item.Title, item.EpisodeTitle,
			item.WatchedDate, item.WatchedAt, item.ProviderID,
			item.ExternalEventKey, item.Notes, item.StatusOverride,
		} {
			if err := checkFieldLen(s); err != nil {
				return nil, fmt.Errorf("%w: item %d", err, rowNum)
			}
		}

		if item.TitleID == "" && item.Title == "" && item.TMDBID == nil {
			return nil, fmt.Errorf("%w: item %d requires title, title_id, or tmdb_id", ErrInvalidJSON, rowNum)
		}
		if item.Type != "" && item.Type != "movie" && item.Type != "tv" {
			return nil, fmt.Errorf("%w: item %d invalid type %q", ErrInvalidJSON, rowNum, item.Type)
		}
		if item.ProgressSeconds != nil && *item.ProgressSeconds < 0 {
			return nil, fmt.Errorf("%w: item %d progress_seconds must be >= 0", ErrInvalidJSON, rowNum)
		}
		if item.CompletionState == "" {
			item.CompletionState = "completed"
		}
		if item.CompletionState != "completed" && item.CompletionState != "in_progress" && item.CompletionState != "started" {
			return nil, fmt.Errorf("%w: item %d invalid completion_state %q", ErrInvalidJSON, rowNum, item.CompletionState)
		}
		if item.Rating != nil && (*item.Rating < 1 || *item.Rating > 10) {
			return nil, fmt.Errorf("%w: item %d rating must be 1..10", ErrInvalidJSON, rowNum)
		}
		if item.StatusOverride != "" {
			switch item.StatusOverride {
			case "want_to_watch", "watching", "caught_up", "completed", "paused", "dropped":
			default:
				return nil, fmt.Errorf("%w: item %d invalid status_override %q", ErrInvalidJSON, rowNum, item.StatusOverride)
			}
		}

		// Validate watched_at / watched_date.
		if item.WatchedAt != "" {
			watchedAtUTC, projectedDate, err := ParseGDPRStartTime(item.WatchedAt, loc)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", rowNum, err)
			}
			item.WatchedAt = watchedAtUTC
			if item.WatchedDate == "" {
				item.WatchedDate = projectedDate
			}
		}
		if item.WatchedDate != "" {
			if _, err := time.Parse("2006-01-02", item.WatchedDate); err != nil {
				return nil, fmt.Errorf("%w: item %d watched_date %q must be YYYY-MM-DD", ErrInvalidDate, rowNum, item.WatchedDate)
			}
		} else if item.Watchlist == nil && item.Favorite == nil && item.Rating == nil && item.StatusOverride == "" {
			return nil, fmt.Errorf("%w: item %d requires watched_date or watched_at (or library fields)", ErrInvalidDate, rowNum)
		}

		out = append(out, ValidatedGenericItem{
			RowNumber:       rowNum,
			GenericJSONItem: item,
		})
	}
	return out, nil
}
