package sync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeFakeScript(t *testing.T, dir, relPath, content string, mode os.FileMode) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatalf("chmod %s: %v", full, err)
	}
	return full
}

func TestHardenedBrowserRuntime_CapsChildAndScriptTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		runtime   time.Duration
		parent    time.Duration
		requested time.Duration
		want      time.Duration
	}{
		{"runtime budget", 400 * time.Millisecond, 3 * time.Second, 2 * time.Second, 400 * time.Millisecond},
		{"requested timeout", 3 * time.Second, 4 * time.Second, 300 * time.Millisecond, 300 * time.Millisecond},
		{"parent deadline", 3 * time.Second, 350 * time.Millisecond, 2 * time.Second, 350 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeFakeScript(t, tmp, "netflix/history.js", "// collector\n", 0o644)
			bin := writeFakeScript(t, tmp, "capture-sleep", "#!/bin/sh\ncat > \"$TMPDIR/input.json\"\nsleep 4\n", 0o755)
			rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
				Kind: RuntimeKindPlaywright, BinaryPath: bin, CollectorsDir: tmp, TmpDir: tmp, DefaultTimeout: tc.runtime,
			})
			ctx, cancel := context.WithTimeout(context.Background(), tc.parent)
			defer cancel()
			started := time.Now()
			_, err := rt.Run(ctx, "netflix:history", CollectInput{
				Capability: CapabilityHistory, TimeoutMs: tc.requested.Milliseconds(),
			})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > tc.want+time.Second {
				t.Fatalf("Run took %v and returned %v, want deadline at %v", time.Since(started), err, tc.want)
			}
			data, err := os.ReadFile(filepath.Join(tmp, "input.json"))
			if err != nil {
				t.Fatal(err)
			}
			var input CollectInput
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatal(err)
			}
			scriptCap := tc.want - tc.want/4
			if input.TimeoutMs <= 0 || input.TimeoutMs > scriptCap.Milliseconds() {
				t.Fatalf("script timeout = %dms, want (0, %d]ms with cleanup headroom", input.TimeoutMs, scriptCap.Milliseconds())
			}
		})
	}
}

func TestHardenedBrowserRuntime_AsideFinallyFinishesInsideProcessBudget(t *testing.T) {
	tmp := t.TempDir()
	writeFakeScript(t, tmp, "netflix/history.js", "// collector\n", 0o644)
	bin := writeFakeScript(t, tmp, "aside-with-cleanup", `#!/usr/bin/env python3
import base64, json, os, re, sys, time

time.sleep(0.05)  # Simulate CLI startup before the collector's timer begins.
source = sys.stdin.read()
encoded = re.search(r'Buffer\.from\("([A-Za-z0-9+/=]+)", "base64"\)', source).group(1)
timeout_ms = json.loads(base64.b64decode(encoded))["timeoutMs"]
try:
    time.sleep(timeout_ms / 1000)
finally:
    time.sleep(0.10)  # Simulate awaiting tab closure.
    with open(os.path.join(os.environ["TMPDIR"], "cleanup-complete"), "w") as marker:
        marker.write("tab closed")

result = {
    "status": "partial",
    "records": [{"timeout_ms": timeout_ms}],
    "observed_at": "2026-12-03T12:00:00Z",
    "assertion": {"authenticated_marker_seen": True, "observed_url": "https://www.netflix.com"}
}
frame = "MEDIAHUB_RESULT:" + json.dumps(result)
print(json.dumps({"run": {"content": [{"type": "text", "text": frame}], "error": None}}))
`, 0o755)
	const processBudget = 2 * time.Second
	rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
		Kind: RuntimeKindAside, BinaryPath: bin, CollectorsDir: tmp, TmpDir: tmp, DefaultTimeout: processBudget,
	})
	result, err := rt.Run(context.Background(), "netflix:history", CollectInput{
		Capability: CapabilityHistory, TimeoutMs: processBudget.Milliseconds(),
	})
	if err != nil {
		t.Fatalf("Run failed before script cleanup and exit: %v", err)
	}
	if result.Status != StatusPartial || len(result.Records) != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
	var record struct {
		TimeoutMs int64 `json:"timeout_ms"`
	}
	if err := json.Unmarshal(result.Records[0], &record); err != nil {
		t.Fatal(err)
	}
	if record.TimeoutMs <= 0 || record.TimeoutMs > (processBudget*3/4).Milliseconds() {
		t.Fatalf("script timeout = %dms, want headroom inside %v", record.TimeoutMs, processBudget)
	}
	marker, err := os.ReadFile(filepath.Join(tmp, "cleanup-complete"))
	if err != nil || string(marker) != "tab closed" {
		t.Fatalf("finally marker = %q, err = %v", marker, err)
	}
}

func TestHardenedBrowserRuntime_KillsDescendantHoldingStdout(t *testing.T) {
	tmp := t.TempDir()
	writeFakeScript(t, tmp, "netflix/history.js", "// collector\n", 0o644)
	bin := writeFakeScript(t, tmp, "collector-with-child", `#!/usr/bin/env python3
import fcntl, os, sys, time

sys.stdin.read()
r, w = os.pipe()
if os.fork() == 0:
    os.close(r)
    with open(os.path.join(os.environ["TMPDIR"], "descendant.lock"), "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        lock.write("ready")
        lock.flush()
        os.close(w)
        time.sleep(5)
else:
    os.close(w)
    os.read(r, 1)
    os._exit(0)
`, 0o755)
	rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
		Kind: RuntimeKindPlaywright, BinaryPath: bin, CollectorsDir: tmp, TmpDir: tmp, DefaultTimeout: 500 * time.Millisecond,
	})
	started := time.Now()
	_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 1500*time.Millisecond {
		t.Fatalf("Run took %v and returned %v, want prompt deadline", time.Since(started), err)
	}

	path := filepath.Join(tmp, "descendant.lock")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "ready" {
		t.Fatalf("descendant never started: lock marker = %q, err = %v", data, err)
	}
	lock, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	deadline := time.Now().Add(time.Second)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			t.Fatalf("descendant still holding lock after Run returned: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHardenedBrowserRuntime_AsideBase64AndEnvScrubbing(t *testing.T) {
	// Set host secrets in parent env to prove none leak into subprocess.
	t.Setenv("AUTH_SECRET", "super-secret-auth-value-32bytes!!")
	t.Setenv("HOUSEHOLD_PASSWORD_HASH", "$argon2id$v=19$m=65536,t=3,p=4$fake")
	t.Setenv("SYNC_INGEST_TOKEN", "sync-ingest-secret-token")
	t.Setenv("TMDB_API_KEY", "tmdb-api-key-secret")
	t.Setenv("TMDB_READ_TOKEN", "tmdb-read-token-secret")

	tmp := t.TempDir()
	collectorsDir := filepath.Join(tmp, "collectors")
	writeFakeScript(t, collectorsDir, "netflix/watchlist.js", "// static collector script marker\n", 0o644)

	// Fake "aside" binary that verifies args, decodes the Base64 preamble on stdin,
	// dumps its process env into records[0], and emits a valid Aside --json envelope.
	fakeAside := writeFakeScript(t, tmp, "bin/fake-aside", `#!/usr/bin/env python3
import base64, json, os, re, sys

stdin_text = sys.stdin.read()
m = re.match(r'^const COLLECT_INPUT = JSON\.parse\(Buffer\.from\("([A-Za-z0-9+/=]+)", "base64"\)\.toString\("utf8"\)\);\n', stdin_text)
if not m:
    sys.stderr.write("missing or invalid base64 preamble\n")
    sys.exit(2)

decoded_input = json.loads(base64.b64decode(m.group(1)).decode("utf-8"))
script_tail = stdin_text[m.end():]
if "// static collector script marker" not in script_tail:
    sys.stderr.write("missing static script body\n")
    sys.exit(3)

result = {
    "status": "complete",
    "records": [{
        "args": sys.argv[1:],
        "input": decoded_input,
        "env_keys": sorted(os.environ.keys()),
    }],
    "observed_at": "2026-12-03T12:00:00Z",
    "assertion": {
        "authenticated_marker_seen": True,
        "empty_state_sentinel_seen": False,
        "observed_url": "https://www.netflix.com/browse/my-list"
    }
}
envelope = {
    "run": {
        "content": [{
            "type": "text",
            "text": "✔︎ Opened tab\nMEDIAHUB_RESULT:" + json.dumps(result) + "\n[system] closed tab"
        }],
        "error": None,
        "elapsedMs": 123
    }
}
sys.stdout.write(json.dumps(envelope))
`, 0o755)

	rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
		Kind:              RuntimeKindAside,
		BinaryPath:        fakeAside,
		CollectorsDir:     collectorsDir,
		BrowserProfileRef: "streaming-profile",
		AllowedPATH:       "/usr/bin:/bin",
	})

	scriptID, ok := ResolveScriptID("netflix", CapabilityWatchlist)
	if !ok {
		t.Fatalf("expected netflix:watchlist to be allowlisted")
	}

	adversarialCursor := `cur'"\;alert(1)` + "\nconsole.log('pwned')"
	res, err := rt.Run(context.Background(), scriptID, CollectInput{
		Capability:         CapabilityWatchlist,
		ProviderProfileKey: "profile-a",
		Cursor:             adversarialCursor,
		MaxItems:           50,
	})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if res.Status != StatusComplete || len(res.Records) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}

	var rec struct {
		Args    []string     `json:"args"`
		Input   CollectInput `json:"input"`
		EnvKeys []string     `json:"env_keys"`
	}
	if err := json.Unmarshal(res.Records[0], &rec); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}

	wantArgs := []string{"repl", "--file", "-", "--profile", "streaming-profile", "--json"}
	if strings.Join(rec.Args, "|") != strings.Join(wantArgs, "|") {
		t.Errorf("argv = %v, want %v", rec.Args, wantArgs)
	}
	if rec.Input.Cursor != adversarialCursor {
		t.Errorf("cursor roundtrip = %q, want %q", rec.Input.Cursor, adversarialCursor)
	}
	if rec.Input.TimeoutMs <= 0 || rec.Input.TimeoutMs > DefaultScriptTimeoutMs {
		t.Errorf("expected injected TimeoutMs in (0, %d], got %d", DefaultScriptTimeoutMs, rec.Input.TimeoutMs)
	}

	forbidden := map[string]bool{
		"AUTH_SECRET":             true,
		"HOUSEHOLD_PASSWORD_HASH": true,
		"SYNC_INGEST_TOKEN":       true,
		"TMDB_API_KEY":            true,
		"TMDB_READ_TOKEN":         true,
	}
	for _, k := range rec.EnvKeys {
		if forbidden[k] {
			t.Errorf("secret env var %q leaked into collector subprocess!", k)
		}
	}
}

func TestHardenedBrowserRuntime_PlaywrightJSONStdin(t *testing.T) {
	tmp := t.TempDir()
	collectorsDir := filepath.Join(tmp, "collectors")
	writeFakeScript(t, collectorsDir, "prime-video/watchlist.js", "// pw script\n", 0o644)

	fakePW := writeFakeScript(t, tmp, "bin/fake-pw", `#!/usr/bin/env python3
import json, sys
inp = json.loads(sys.stdin.read())
res = {
    "status": "complete",
    "records": [{"profile": inp["provider_profile_key"]}],
    "observed_at": "2026-12-03T12:00:00Z",
    "assertion": {
        "authenticated_marker_seen": True,
        "empty_state_sentinel_seen": False,
        "observed_url": "https://www.amazon.com/gp/video/mystuff/watchlist"
    }
}
print("noise line")
print("MEDIAHUB_RESULT:" + json.dumps(res))
`, 0o755)

	rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
		Kind:          RuntimeKindPlaywright,
		BinaryPath:    fakePW,
		CollectorsDir: collectorsDir,
	})
	res, err := rt.Run(context.Background(), "prime-video:watchlist", CollectInput{
		Capability:         CapabilityWatchlist,
		ProviderProfileKey: "main",
		MaxItems:           25,
	})
	if err != nil {
		t.Fatalf("Playwright Run() error: %v", err)
	}
	if res.Status != StatusComplete || len(res.Records) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestHardenedBrowserRuntime_SecurityAndValidationFailures(t *testing.T) {
	tmp := t.TempDir()
	collectorsDir := filepath.Join(tmp, "collectors")
	validScript := writeFakeScript(t, collectorsDir, "netflix/history.js", "// ok\n", 0o644)
	validBin := writeFakeScript(t, tmp, "bin/ok-aside", "#!/bin/sh\nexit 0\n", 0o755)

	t.Run("unknown script ID rejected", func(t *testing.T) {
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: validBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "../evil:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrUnknownScriptID) {
			t.Fatalf("err = %v, want ErrUnknownScriptID", err)
		}
	})

	t.Run("group-writable binary rejected", func(t *testing.T) {
		badBin := writeFakeScript(t, tmp, "bin/gw-aside", "#!/bin/sh\nexit 0\n", 0o775)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: badBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})

	t.Run("world-writable script rejected", func(t *testing.T) {
		badCol := filepath.Join(tmp, "bad-collectors")
		writeFakeScript(t, badCol, "netflix/history.js", "// bad\n", 0o646)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: validBin, CollectorsDir: badCol,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})

	t.Run("symlink script rejected", func(t *testing.T) {
		symCol := filepath.Join(tmp, "sym-collectors")
		if err := os.MkdirAll(filepath.Join(symCol, "netflix"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(validScript, filepath.Join(symCol, "netflix", "history.js")); err != nil {
			t.Fatal(err)
		}
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: validBin, CollectorsDir: symCol,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})

	t.Run("directory as binary rejected", func(t *testing.T) {
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: tmp, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("err = %v, want ErrUnsafePath", err)
		}
	})

	t.Run("stdout exceeding 10 MiB rejected as truncated_stdout", func(t *testing.T) {
		bigBin := writeFakeScript(t, tmp, "bin/big-out", `#!/usr/bin/env python3
import sys
sys.stdout.write("A" * (10 * 1024 * 1024 + 64))
`, 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: bigBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrTruncatedStdout) {
			t.Fatalf("err = %v, want ErrTruncatedStdout", err)
		}
	})

	t.Run("missing MEDIAHUB_RESULT frame rejected", func(t *testing.T) {
		noFrameBin := writeFakeScript(t, tmp, "bin/no-frame", `#!/usr/bin/env python3
import json, sys
sys.stdout.write(json.dumps({"run": {"content": [{"type": "text", "text": "hello"}], "error": None}}))
`, 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: noFrameBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrMissingResultFrame) {
			t.Fatalf("err = %v, want ErrMissingResultFrame", err)
		}
	})

	t.Run("multiple MEDIAHUB_RESULT frames rejected", func(t *testing.T) {
		multiFrameBin := writeFakeScript(t, tmp, "bin/multi-frame", `#!/usr/bin/env python3
import json, sys
line = 'MEDIAHUB_RESULT:{"status":"complete","records":[],"observed_at":"2026-12-03T12:00:00Z","assertion":{"authenticated_marker_seen":true,"empty_state_sentinel_seen":true,"observed_url":"https://www.netflix.com"}}'
sys.stdout.write(json.dumps({"run": {"content": [{"type": "text", "text": line + "\n" + line}], "error": None}}))
`, 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: multiFrameBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrMultipleResultFrames) {
			t.Fatalf("err = %v, want ErrMultipleResultFrames", err)
		}
	})

	t.Run("non-zero exit rejected", func(t *testing.T) {
		failBin := writeFakeScript(t, tmp, "bin/fail-exit", "#!/bin/sh\necho boom >&2\nexit 1\n", 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: failBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrCollectorFailed) {
			t.Fatalf("err = %v, want ErrCollectorFailed", err)
		}
	})

	t.Run("Aside run.error rejected", func(t *testing.T) {
		errEnvBin := writeFakeScript(t, tmp, "bin/err-env", `#!/usr/bin/env python3
import json, sys
sys.stdout.write(json.dumps({"run": {"content": [], "error": "ReferenceError: boom"}}))
`, 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: errEnvBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrInvalidAsideEnvelope) {
			t.Fatalf("err = %v, want ErrInvalidAsideEnvelope", err)
		}
	})

	t.Run("invalid CollectionResult schema rejected", func(t *testing.T) {
		badSchemaBin := writeFakeScript(t, tmp, "bin/bad-schema", `#!/usr/bin/env python3
import json, sys
line = 'MEDIAHUB_RESULT:{"status":"complete","records":null,"observed_at":"2026-12-03T12:00:00Z","assertion":{"authenticated_marker_seen":true,"empty_state_sentinel_seen":false,"observed_url":""}}'
sys.stdout.write(json.dumps({"run": {"content": [{"type": "text", "text": line}], "error": None}}))
`, 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: badSchemaBin, CollectorsDir: collectorsDir,
		})
		_, err := rt.Run(context.Background(), "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, ErrInvalidResultSchema) {
			t.Fatalf("err = %v, want ErrInvalidResultSchema", err)
		}
	})

	t.Run("context deadline terminates slow subprocess", func(t *testing.T) {
		slowBin := writeFakeScript(t, tmp, "bin/slow", "#!/bin/sh\nsleep 10\n", 0o755)
		rt := NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: slowBin, CollectorsDir: collectorsDir,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := rt.Run(ctx, "netflix:history", CollectInput{Capability: CapabilityHistory})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}
