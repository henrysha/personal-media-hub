package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"
)

func testEnv(m map[string]string) func(string) string {
	return func(k string) string {
		return m[k]
	}
}

func TestCLISubcommandDispatch(t *testing.T) {
	spaFS := fstest.MapFS{
		"index.html": {Data: []byte("<html>ok</html>")},
	}

	tests := []struct {
		name           string
		args           []string
		wantCode       int
		wantStdoutPart string
		wantStderrPart string
	}{
		{
			name:           "no args prints usage",
			args:           nil,
			wantCode:       2,
			wantStderrPart: "Usage: mediahub",
		},
		{
			name:           "unknown command",
			args:           []string{"bogus"},
			wantCode:       2,
			wantStderrPart: `unknown subcommand "bogus"`,
		},
		{
			name:           "help",
			args:           []string{"help"},
			wantCode:       0,
			wantStdoutPart: "Usage: mediahub",
		},
		{
			name:           "hash-password stub",
			args:           []string{"hash-password"},
			wantCode:       0,
			wantStdoutPart: "hash-password:",
		},
		{
			name:           "backup stub",
			args:           []string{"backup"},
			wantCode:       0,
			wantStdoutPart: "backup:",
		},
		{
			name:           "restore stub",
			args:           []string{"restore"},
			wantCode:       0,
			wantStdoutPart: "restore:",
		},
		{
			name:           "sync --once stub",
			args:           []string{"sync", "--once"},
			wantCode:       0,
			wantStdoutPart: "sync --once:",
		},
		{
			name:           "openapi emits 3.1 spec",
			args:           []string{"openapi"},
			wantCode:       0,
			wantStdoutPart: `"/api/health"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, testEnv(nil), spaFS, &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdoutPart != "" && !strings.Contains(stdout.String(), tc.wantStdoutPart) {
				t.Errorf("stdout = %q, want substring %q", stdout.String(), tc.wantStdoutPart)
			}
			if tc.wantStderrPart != "" && !strings.Contains(stderr.String(), tc.wantStderrPart) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tc.wantStderrPart)
			}
		})
	}
}

func TestServeRefusesNonLoopbackInScaffold(t *testing.T) {
	spaFS := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}

	t.Run("without security config", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(
			context.Background(),
			[]string{"serve", "-host", "0.0.0.0"},
			testEnv(nil),
			spaFS,
			&stdout,
			&stderr,
		)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "refusing non-loopback bind") {
			t.Errorf("stderr = %q, want non-loopback refusal message", stderr.String())
		}
	})

	t.Run("even when all security config values are present", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(
			context.Background(),
			[]string{"serve"},
			testEnv(map[string]string{
				"APP_HOST":                "0.0.0.0",
				"APP_ORIGIN":              "https://media.internal",
				"TRUSTED_PROXIES":         "127.0.0.1,100.64.0.0/10",
				"AUTH_SECRET":             strings.Repeat("x", 32),
				"HOUSEHOLD_PASSWORD_HASH": "$argon2id$v=19$m=65536,t=3,p=2$salt$hash",
			}),
			spaFS,
			&stdout,
			&stderr,
		)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "refusing non-loopback bind") {
			t.Errorf("stderr = %q, want non-loopback refusal message", stderr.String())
		}
	})
}

func TestOpenAPISubcommandProducesValidJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"openapi"}, testEnv(nil), nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}

	var spec struct {
		OpenAPI string `json:"openapi"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &spec); err != nil {
		t.Fatalf("invalid JSON from openapi subcommand: %v", err)
	}
	if !strings.HasPrefix(spec.OpenAPI, "3.1.") {
		t.Errorf("openapi = %q, want 3.1.x", spec.OpenAPI)
	}
}
