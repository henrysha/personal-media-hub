package sync

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"golang.org/x/text/unicode/norm"
)

type stubBrowserRuntime func(ctx context.Context, scriptID string, input CollectInput) (CollectionResult, error)

func (f stubBrowserRuntime) Run(ctx context.Context, scriptID string, input CollectInput) (CollectionResult, error) {
	return f(ctx, scriptID, input)
}

func TestSameNormalizedProfileName(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{a: "Σ", b: "ς", want: true},
		{a: "Σ", b: "σ", want: true},
		{a: "ς", b: "σ", want: true},
		{a: "\u0085" + norm.NFD.String("테스트 A"), b: "테스트 a", want: true},
		{a: "ẞ", b: "ß", want: true},
		{a: "SS", b: "ß", want: false},
		{a: "I", b: "ı", want: false},
	} {
		if got := sameNormalizedProfileName(tc.a, tc.b); got != tc.want {
			t.Errorf("sameNormalizedProfileName(%q, %q) = %t, want %t", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestManualRunnerPlumbsTargetProfileNameAndFiltersProfiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dir := t.TempDir()
	database, err := db.Open(ctx, db.Options{
		DataDir:      dir,
		DatabasePath: filepath.Join(dir, "db", "media.sqlite"),
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	nowStr := now.Format(time.RFC3339)

	// Seed a connection with an NFD-encoded Korean target_profile_name and an unrelated existing profile.
	nfdTarget := norm.NFD.String("테스트")
	nfcTarget := norm.NFC.String("테스트")
	if _, err := database.Write().ExecContext(ctx, `
		INSERT INTO connections (id, provider_id, adapter, enabled, browser_profile_ref, target_profile_name, enabled_capabilities, health_state, health_detail, created_at, updated_at)
		VALUES ('conn-nf', 'netflix', 'aside', 1, 'work', ?, '["watchlist"]', 'unknown', '', ?, ?);
		INSERT INTO provider_profiles (id, connection_id, external_profile_key, display_name, is_kids, is_shared, created_at, updated_at)
		VALUES ('pp-other', 'conn-nf', 'id:OTHER_GUID', 'Other Profile', 0, 0, ?, ?);
	`, nfdTarget, nowStr, nowStr, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}

	var gotInputs []CollectInput
	runner := ManualRunner{
		DB:   database,
		Sink: NewLocalDBSyncSink(database, func() time.Time { return now }),
		Now:  func() time.Time { return now },
		Runtime: func(_ sqlc.Connection) BrowserRuntime {
			return stubBrowserRuntime(func(_ context.Context, _ string, in CollectInput) (CollectionResult, error) {
				gotInputs = append(gotInputs, in)
				return CollectionResult{
					Status:     StatusPartial,
					ObservedAt: now,
					ProviderProfile: &ProviderProfileObservation{
						ExternalProfileKey: "id:KO_GUID",
						DisplayName:        nfcTarget,
					},
					Records: []json.RawMessage{
						json.RawMessage(`{"title":"Synthetic Show","external_title_id":"900001","external_item_key":"900001"}`),
					},
					Assertion: PageAssertion{
						AuthenticatedMarkerSeen: true,
						ObservedURL:             "https://www.netflix.com/browse/my-list",
					},
					Warnings: []string{"incomplete_watchlist_snapshot"},
				}, nil
			})
		},
	}

	summaries, err := runner.Run(ctx, "conn-nf")
	if err != nil {
		t.Fatalf("runner.Run: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("summaries len = %d, want 1", len(summaries))
	}
	if len(gotInputs) != 1 {
		t.Fatalf("gotInputs len = %d, want 1", len(gotInputs))
	}
	if gotInputs[0].TargetProfileName != nfcTarget {
		t.Fatalf("CollectInput.TargetProfileName = %q, want %q", gotInputs[0].TargetProfileName, nfcTarget)
	}
	if gotInputs[0].ProviderProfileKey != "" || gotInputs[0].ProfileName != "" {
		t.Fatalf("expected unrelated existing profile to be skipped; got key=%q name=%q", gotInputs[0].ProviderProfileKey, gotInputs[0].ProfileName)
	}

	// Second run: now that KO_GUID exists with matching DisplayName, runner should pass its durable key + target_profile_name.
	gotInputs = nil
	if _, err := runner.Run(ctx, "conn-nf"); err != nil {
		t.Fatalf("second runner.Run: %v", err)
	}
	if len(gotInputs) != 1 || gotInputs[0].ProviderProfileKey != "id:KO_GUID" || gotInputs[0].TargetProfileName != nfcTarget {
		t.Fatalf("second run CollectInput = %+v, want ProviderProfileKey=id:KO_GUID TargetProfileName=%q", gotInputs, nfcTarget)
	}
}

func TestFailedHealthDetailTargetProfileWarnings(t *testing.T) {
	if got := failedHealthDetail(CapabilityWatchlist, []string{"target_profile_not_found"}); !strings.Contains(got, "target_profile_not_found") || !strings.Contains(got, "not found") {
		t.Fatalf("unexpected health detail for target_profile_not_found: %q", got)
	}
	if got := failedHealthDetail(CapabilityHistory, []string{"target_profile_locked"}); !strings.Contains(got, "target_profile_locked") || !strings.Contains(got, "PIN-locked") {
		t.Fatalf("unexpected health detail for target_profile_locked: %q", got)
	}
}

func TestManualRunnerRejectsUnexpectedFirstTargetProfile(t *testing.T) {
	ctx := t.Context()
	database, connectionID, _ := openSyncTestDB(t)
	if _, err := database.Write().ExecContext(ctx,
		"UPDATE connections SET target_profile_name = ? WHERE id = ?", "Target Profile", connectionID,
	); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	for _, tc := range []struct {
		name    string
		profile *ProviderProfileObservation
	}{
		{name: "wrong name", profile: &ProviderProfileObservation{ExternalProfileKey: "id:OTHER", DisplayName: "Other Profile"}},
		{name: "missing profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := ManualRunner{
				DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
				Runtime: func(sqlc.Connection) BrowserRuntime {
					return stubBrowserRuntime(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
						if input.ProviderProfileKey != "" || input.TargetProfileName != "Target Profile" {
							t.Fatalf("expected a first sync of the configured target, got %+v", input)
						}
						return CollectionResult{
							Status: StatusComplete, ObservedAt: now, ProviderProfile: tc.profile,
							Records: []json.RawMessage{json.RawMessage(`{"title":"Synthetic Movie","external_profile_key":"id:OTHER","external_title_id":"90000001"}`)},
							Assertion: PageAssertion{
								AuthenticatedMarkerSeen: true,
								ObservedURL:             "https://www.netflix.com/browse",
							},
						}, nil
					})
				},
			}
			summaries, err := runner.RunCapabilities(ctx, connectionID, []Capability{CapabilityProgress})
			if err != nil || len(summaries) != 1 {
				t.Fatalf("expected one persisted run, got %+v, %v", summaries, err)
			}
			summary := summaries[0]
			if summary.Status != string(StatusFailed) || summary.RecordsStaged != 0 ||
				summary.ProfilesUpserted != 0 || summary.SnapshotsInserted != 0 {
				t.Fatalf("expected failure with zero observations, got %+v", summary)
			}
			run, err := database.ReadQueries().GetSyncRun(ctx, summary.SyncRunID)
			if err != nil || !strings.Contains(run.WarningsJson, "profile_identity_mismatch") {
				t.Fatalf("expected a profile mismatch warning, got %q, %v", run.WarningsJson, err)
			}
		})
	}
}

func TestManualRunnerRenewsLeaseBeforeDelayedCommit(t *testing.T) {
	database, connectionID, _ := openSyncTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	runner := ManualRunner{
		DB:  database,
		Now: func() time.Time { return now },
		// Model a writer that starts its transaction after the original
		// collection lease would have expired.
		Sink: NewLocalDBSyncSink(database, func() time.Time { return now.Add(40 * time.Second) }),
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return stubBrowserRuntime(func(_ context.Context, _ string, _ CollectInput) (CollectionResult, error) {
				now = now.Add(DefaultSubprocessTimeout)
				return CollectionResult{
					Status:     StatusComplete,
					ObservedAt: now,
					ProviderProfile: &ProviderProfileObservation{
						ExternalProfileKey: "id:PROFILE_A",
						DisplayName:        "Profile A",
					},
					Records: []json.RawMessage{json.RawMessage(`{"title":"Synthetic Movie","external_title_id":"90000001"}`)},
					Assertion: PageAssertion{
						AuthenticatedMarkerSeen: true,
						ObservedURL:             "https://www.netflix.com/browse",
					},
				}, nil
			})
		},
	}

	summaries, err := runner.RunCapabilities(context.Background(), connectionID, []Capability{CapabilityProgress})
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].RecordsStaged != 1 {
		t.Fatalf("expected one committed progress batch with one staged record, got %+v", summaries)
	}
}
