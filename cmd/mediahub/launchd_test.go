package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchdPlistLintsAndIsSecretFree(t *testing.T) {
	plutil, err := exec.LookPath("plutil")
	if err != nil {
		t.Skip("plutil is only available on macOS")
	}
	plist := filepath.Join("..", "..", "docs", "deploy", "com.personalmediahub.mediahub.plist")
	if out, err := exec.Command(plutil, "-lint", plist).CombinedOutput(); err != nil {
		t.Fatalf("plutil -lint: %v\n%s", err, out)
	}
	out, err := exec.Command(plutil, "-convert", "json", "-o", "-", plist).Output()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"Label": "com.personalmediahub.mediahub", "KeepAlive": true, "RunAtLoad": true,
		"LimitLoadToSessionType": "Aqua", "ProcessType": "Background",
	}
	for k, v := range want {
		if doc[k] != v {
			t.Errorf("%s = %v, want %v", k, doc[k], v)
		}
	}
	if _, ok := doc["EnvironmentVariables"]; ok {
		t.Error("plist must not carry environment variables (secrets live in the 0600 env file)")
	}
	for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
		if p, _ := doc[key].(string); !strings.Contains(p, "/Library/Logs/personal-media-hub/") {
			t.Errorf("%s = %q, want a ~/Library/Logs/personal-media-hub path", key, p)
		}
	}
}
