package main

import (
	"encoding/json"
	"os"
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

func zshOrSkip(t *testing.T) string {
	t.Helper()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh is required for the LaunchAgent shell scripts")
	}
	return zsh
}

// The default support directory contains a space ("Application Support"); the generated env
// file must source cleanly under `zsh -eu` and export the exact DATA_DIR.
func TestInstallerEnvFileSourcesWithSpacesInPaths(t *testing.T) {
	zsh := zshOrSkip(t)
	home := filepath.Join(t.TempDir(), "Home With Spaces")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	deploy, _ := filepath.Abs(filepath.Join("..", "..", "docs", "deploy"))

	install := exec.Command(zsh, "-eu", filepath.Join(deploy, "install-launchd.sh"), "--env-only")
	install.Env = append(os.Environ(), "HOME="+home)
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install --env-only: %v\n%s", err, out)
	}
	supportDir := filepath.Join(home, "Library", "Application Support", "personal-media-hub")
	envFile := filepath.Join(supportDir, "mediahub.env")
	if info, err := os.Stat(envFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode: %v %v", info, err)
	}

	probe := exec.Command(zsh, "-eu", "-c", `set -a; source "$1"; set +a; print -rn -- "$DATA_DIR"`, "zsh", envFile)
	out, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("sourcing env file under zsh -eu failed: %v\n%s", err, out)
	}
	if want := filepath.Join(supportDir, "data"); string(out) != want {
		t.Fatalf("DATA_DIR = %q, want %q", out, want)
	}
}

// End to end through the wrapper: spaces in HOME and DATA_DIR reach the exec'd binary intact.
func TestWrapperExportsEnvWithSpaces(t *testing.T) {
	zsh := zshOrSkip(t)
	home := filepath.Join(t.TempDir(), "Home With Spaces")
	deploy, _ := filepath.Abs(filepath.Join("..", "..", "docs", "deploy"))
	install := exec.Command(zsh, "-eu", filepath.Join(deploy, "install-launchd.sh"), "--env-only")
	install.Env = append(os.Environ(), "HOME="+home)
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install --env-only: %v\n%s", err, out)
	}
	supportDir := filepath.Join(home, "Library", "Application Support", "personal-media-hub")
	fakeBin := filepath.Join(supportDir, "fake mediahub")
	script := "#!/bin/sh\nprintf '%s|%s|%s' \"$1\" \"$DATA_DIR\" \"$SYNC_SCHEDULE_ENABLED\"\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := exec.Command(zsh, "-eu", filepath.Join(deploy, "run-mediahub.sh"))
	wrapper.Env = append(os.Environ(), "HOME="+home, "MEDIAHUB_BIN="+fakeBin)
	out, err := wrapper.CombinedOutput()
	if err != nil {
		t.Fatalf("wrapper: %v\n%s", err, out)
	}
	want := "serve|" + filepath.Join(supportDir, "data") + "|false"
	if string(out) != want {
		t.Fatalf("wrapper output = %q, want %q", out, want)
	}
}
