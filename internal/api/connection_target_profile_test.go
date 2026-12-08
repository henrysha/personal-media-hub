package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"golang.org/x/text/unicode/norm"
)

func TestConnectionTargetProfileNameCreatePatchAndClear(t *testing.T) {
	h := newLibHarness(t)

	// NFD-decomposed Korean synthetic name with surrounding whitespace.
	nfdInput := "  " + norm.NFD.String("테스트") + "  "
	wantNFC := norm.NFC.String("테스트")
	if nfdInput == wantNFC {
		t.Fatal("expected NFD input to differ from NFC output")
	}

	createPayload, err := json.Marshal(map[string]any{
		"provider_id":         "netflix",
		"adapter":             "aside",
		"enabled":             true,
		"browser_profile_ref": "work-profile",
		"target_profile_name": nfdInput,
	})
	if err != nil {
		t.Fatal(err)
	}
	var created ConnectionDTO
	h.must(http.MethodPost, "/api/connections", string(createPayload), http.StatusCreated, &created)
	if created.TargetProfileName != wantNFC {
		t.Fatalf("created target_profile_name = %q, want %q", created.TargetProfileName, wantNFC)
	}

	// Verify GET /api/connections returns the normalized value.
	var listed struct {
		Connections []ConnectionDTO `json:"connections"`
	}
	h.must(http.MethodGet, "/api/connections", "", http.StatusOK, &listed)
	if len(listed.Connections) != 1 || listed.Connections[0].TargetProfileName != wantNFC {
		t.Fatalf("listed connections = %+v, want target_profile_name=%q", listed.Connections, wantNFC)
	}

	// Omitting target_profile_name in PATCH preserves existing value.
	var preserved ConnectionDTO
	h.must(http.MethodPatch, "/api/connections/"+created.ID, `{"enabled":false}`, http.StatusOK, &preserved)
	if preserved.TargetProfileName != wantNFC {
		t.Fatalf("patched (omitted) target_profile_name = %q, want %q", preserved.TargetProfileName, wantNFC)
	}

	// Updating with NFD value trims and normalizes to NFC.
	nextNFD := "\t" + norm.NFD.String("프로필A") + "\n"
	wantNextNFC := norm.NFC.String("프로필A")
	patchPayload, err := json.Marshal(map[string]any{
		"target_profile_name": nextNFD,
	})
	if err != nil {
		t.Fatal(err)
	}
	var updated ConnectionDTO
	h.must(http.MethodPatch, "/api/connections/"+created.ID, string(patchPayload), http.StatusOK, &updated)
	if updated.TargetProfileName != wantNextNFC {
		t.Fatalf("patched target_profile_name = %q, want %q", updated.TargetProfileName, wantNextNFC)
	}

	// Setting whitespace-only / empty string clears target_profile_name.
	var cleared ConnectionDTO
	h.must(http.MethodPatch, "/api/connections/"+created.ID, `{"target_profile_name":"   "}`, http.StatusOK, &cleared)
	if cleared.TargetProfileName != "" {
		t.Fatalf("cleared target_profile_name = %q, want empty string", cleared.TargetProfileName)
	}
}
