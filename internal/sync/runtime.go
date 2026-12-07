package sync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultMaxOutputBytes is the strict 10 MiB stdout/stderr capture ceiling
	// per Design Doc §7.1 and Phase 0 Spike Report §2.3.
	DefaultMaxOutputBytes = 10 << 20

	// DefaultSubprocessTimeout is below Aside's 120s REPL ceiling per Phase 0 Spike Report §2.3.
	DefaultSubprocessTimeout = 90 * time.Second

	// DefaultScriptTimeoutMs is the script-side timeout injected into CollectInput.TimeoutMs.
	DefaultScriptTimeoutMs int64 = 60_000

	maxScriptCleanupGrace = 5 * time.Second

	// ResultFramePrefix marks the single compact JSON output frame emitted by collectors.
	ResultFramePrefix = "MEDIAHUB_RESULT:"

	// DefaultAllowedPATH is the minimal PATH passed to scrubbed subprocesses.
	DefaultAllowedPATH = "/usr/bin:/bin"
)

// RuntimeKind selects the hardened subprocess protocol.
type RuntimeKind string

const (
	RuntimeKindAside      RuntimeKind = "aside"
	RuntimeKindPlaywright RuntimeKind = "playwright"
)

var (
	// ErrUnknownScriptID is returned when scriptID is not present in the static allowlist.
	ErrUnknownScriptID = errors.New("unknown collector script ID")
	// ErrTruncatedStdout is returned when child stdout exceeds MaxOutputBytes.
	ErrTruncatedStdout = errors.New("truncated_stdout: collector output exceeded byte limit")
	// ErrMissingResultFrame is returned when 0 MEDIAHUB_RESULT: frames are observed.
	ErrMissingResultFrame = errors.New("missing_result_frame: collector emitted no MEDIAHUB_RESULT frame")
	// ErrMultipleResultFrames is returned when >1 MEDIAHUB_RESULT: frames are observed.
	ErrMultipleResultFrames = errors.New("ambiguous_multiple_result_frames: collector emitted multiple MEDIAHUB_RESULT frames")
	// ErrInvalidAsideEnvelope is returned when Aside --json stdout cannot be parsed or run.error != nil.
	ErrInvalidAsideEnvelope = errors.New("invalid aside JSON envelope")
	// ErrCollectorFailed is returned when the subprocess exits with a non-zero exit code.
	ErrCollectorFailed = errors.New("collector subprocess failed")
	// ErrInvalidResultSchema is returned when CollectionResult fails fail-closed validation.
	ErrInvalidResultSchema = errors.New("invalid CollectionResult schema")
)

// StaticCollectorRegistry maps allowlisted scriptIDs ("<provider>:<capability>")
// strictly to reviewed relative script paths under ./collectors/.
// Zero shell invocation and zero dynamic path interpolation are permitted.
var StaticCollectorRegistry = map[string]string{
	"netflix:history":       "netflix/collector.js",
	"netflix:progress":      "netflix/collector.js",
	"netflix:watchlist":     "netflix/collector.js",
	"prime-video:history":   "prime-video/collector.js",
	"prime-video:watchlist": "prime-video/collector.js",
	"disney-plus:progress":  "disney-plus/collector.js",
	"disney-plus:watchlist": "disney-plus/collector.js",
	"hbo-max:progress":      "hbo-max/collector.js",
	"hbo-max:watchlist":     "hbo-max/collector.js",
	"apple-tv:progress":      "apple-tv/collector.js",
	"apple-tv:watchlist":     "apple-tv/collector.js",
	"rakuten-viki:progress":  "rakuten-viki/collector.js",
	"rakuten-viki:watchlist": "rakuten-viki/collector.js",
}

// ResolveScriptID resolves (providerID, capability) through the static allowlist.
func ResolveScriptID(providerID string, cap Capability) (string, bool) {
	providerID = strings.TrimSpace(providerID)
	// The catalog uses these provider IDs. Keep the existing collector IDs
	// and paths stable for callers that use the adapter names.
	switch providerID {
	case "max":
		providerID = "hbo-max"
	case "apple-tv-plus":
		providerID = "apple-tv"
	}
	id := providerID + ":" + string(cap)
	_, ok := StaticCollectorRegistry[id]
	return id, ok
}

// LookupScriptRelPath returns the reviewed relative script path for an allowlisted scriptID.
func LookupScriptRelPath(scriptID string) (string, bool) {
	rel, ok := StaticCollectorRegistry[scriptID]
	return rel, ok
}

// SubprocessRuntimeOptions configures HardenedBrowserRuntime.
type SubprocessRuntimeOptions struct {
	Kind              RuntimeKind
	BinaryPath        string
	CollectorsDir     string
	BrowserProfileRef string
	BrowserProfileDir string
	HomeDir           string
	TmpDir            string
	AllowedPATH       string
	MaxOutputBytes    int64
	DefaultTimeout    time.Duration
}

// HardenedBrowserRuntime implements BrowserRuntime with:
//   - Static allowlist script resolution (no shell, no dynamic JS string interpolation)
//   - Regular-file, ownership (running UID or root), and non-group/world-writable checks
//   - Phase 0 Aside REPL Base64-on-stdin transport amendment (or JSON stdin for Playwright)
//   - Strict environment variable scrubbing
//   - Bounded stdout/stderr capture with overflow detection
//   - Strict exit-code, Aside envelope, single MEDIAHUB_RESULT: frame, and schema checks
type HardenedBrowserRuntime struct {
	opts SubprocessRuntimeOptions
}

// NewHardenedBrowserRuntime creates a HardenedBrowserRuntime with safe defaults.
func NewHardenedBrowserRuntime(opts SubprocessRuntimeOptions) *HardenedBrowserRuntime {
	if opts.Kind == "" {
		opts.Kind = RuntimeKindAside
	}
	if opts.CollectorsDir == "" {
		opts.CollectorsDir = "./collectors"
	}
	if opts.AllowedPATH == "" {
		opts.AllowedPATH = DefaultAllowedPATH
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = DefaultMaxOutputBytes
	}
	if opts.DefaultTimeout <= 0 {
		opts.DefaultTimeout = DefaultSubprocessTimeout
	}
	return &HardenedBrowserRuntime{opts: opts}
}

// Run executes an allowlisted static collector script under the hardened subprocess contract.
func (r *HardenedBrowserRuntime) Run(ctx context.Context, scriptID string, input CollectInput) (CollectionResult, error) {
	relPath, ok := LookupScriptRelPath(scriptID)
	if !ok {
		return CollectionResult{}, fmt.Errorf("%w: %q", ErrUnknownScriptID, scriptID)
	}
	if !input.Capability.Valid() {
		return CollectionResult{}, fmt.Errorf("invalid capability %q", input.Capability)
	}
	if !strings.HasSuffix(scriptID, ":"+string(input.Capability)) {
		return CollectionResult{}, fmt.Errorf("collector script %q does not match capability %q", scriptID, input.Capability)
	}

	binPath, err := verifyExecutableFile(r.opts.BinaryPath)
	if err != nil {
		return CollectionResult{}, err
	}
	scriptPath, err := verifyScriptFile(r.opts.CollectorsDir, relPath)
	if err != nil {
		return CollectionResult{}, err
	}

	budget := r.opts.DefaultTimeout
	if input.TimeoutMs > 0 && input.TimeoutMs <= budget.Milliseconds() {
		budget = time.Duration(input.TimeoutMs) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	deadline, _ := runCtx.Deadline()
	scriptTimeoutMs := input.TimeoutMs
	if scriptTimeoutMs <= 0 {
		scriptTimeoutMs = DefaultScriptTimeoutMs
	}
	remaining := time.Until(deadline)
	// Leave room for CLI startup, tab cleanup, and emitting the result. Scale the
	// reserve for short deadlines so most of the budget is available to collect.
	cleanupGrace := min(maxScriptCleanupGrace, remaining/4)
	input.TimeoutMs = min(scriptTimeoutMs, (remaining - cleanupGrace).Milliseconds())
	if input.TimeoutMs <= 0 {
		return CollectionResult{}, fmt.Errorf("%w: %w", ErrCollectorFailed, context.DeadlineExceeded)
	}

	var args []string
	var stdinReader io.Reader

	switch r.opts.Kind {
	case RuntimeKindAside:
		scriptBytes, readErr := os.ReadFile(scriptPath)
		if readErr != nil {
			return CollectionResult{}, fmt.Errorf("read collector script: %w", readErr)
		}
		payload, buildErr := buildAsideReplStdin(input, scriptBytes)
		if buildErr != nil {
			return CollectionResult{}, buildErr
		}
		args = []string{"repl", "--file", "-"}
		if ref := strings.TrimSpace(r.opts.BrowserProfileRef); ref != "" {
			args = append(args, "--profile", ref)
		}
		args = append(args, "--json")
		stdinReader = bytes.NewReader(payload)

	case RuntimeKindPlaywright:
		inputJSON, marshalErr := json.Marshal(input)
		if marshalErr != nil {
			return CollectionResult{}, fmt.Errorf("marshal collect input: %w", marshalErr)
		}
		args = []string{scriptPath}
		if ref := strings.TrimSpace(r.opts.BrowserProfileRef); ref != "" {
			args = append(args, "--profile", ref)
		}
		stdinReader = bytes.NewReader(inputJSON)

	default:
		return CollectionResult{}, fmt.Errorf("unsupported browser runtime kind %q", r.opts.Kind)
	}

	cmd := exec.CommandContext(runCtx, binPath, args...)
	cmd.Stdin = stdinReader
	cmd.Env = r.scrubbedEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 250 * time.Millisecond

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return CollectionResult{}, fmt.Errorf("create stdout pipe: %w", err)
	}
	defer stdoutPipe.Close()
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return CollectionResult{}, fmt.Errorf("create stderr pipe: %w", err)
	}
	defer stderrPipe.Close()

	cmd.Cancel = func() error {
		killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		// A descendant outside the process group could still hold a pipe open.
		// Closing the read ends unblocks collection even in that case.
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		if errors.Is(killErr, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return killErr
	}

	if err := cmd.Start(); err != nil {
		return CollectionResult{}, fmt.Errorf("start collector subprocess: %w", err)
	}

	// Read stdout and stderr concurrently with strict MaxOutputBytes+1 overflow detection.
	type pipeResult struct {
		data []byte
		err  error
	}
	stdoutCh := make(chan pipeResult, 1)
	stderrCh := make(chan pipeResult, 1)

	maxBytes := r.opts.MaxOutputBytes
	readPipe := func(pipe io.Reader, result chan<- pipeResult) {
		data, readErr := io.ReadAll(io.LimitReader(pipe, maxBytes+1))
		if readErr == nil && int64(len(data)) > maxBytes {
			// Drain any excess without retaining it so the collector can exit.
			_, readErr = io.Copy(io.Discard, pipe)
		}
		result <- pipeResult{data: data, err: readErr}
	}
	go readPipe(stdoutPipe, stdoutCh)
	go readPipe(stderrPipe, stderrCh)

	outRes := <-stdoutCh
	errRes := <-stderrCh
	waitErr := cmd.Wait()

	if int64(len(outRes.data)) > maxBytes {
		return CollectionResult{}, fmt.Errorf("%w (limit %d bytes)", ErrTruncatedStdout, maxBytes)
	}
	if err := runCtx.Err(); err != nil {
		return CollectionResult{}, fmt.Errorf("%w: %w", ErrCollectorFailed, err)
	}
	if outRes.err != nil {
		return CollectionResult{}, fmt.Errorf("read collector stdout: %w", outRes.err)
	}
	if errRes.err != nil {
		return CollectionResult{}, fmt.Errorf("read collector stderr: %w", errRes.err)
	}

	if waitErr != nil {
		stderrSnippet := sanitizeDiagnostic(string(errRes.data), 256)
		if stderrSnippet != "" {
			return CollectionResult{}, fmt.Errorf("%w: %v (stderr: %s)", ErrCollectorFailed, waitErr, stderrSnippet)
		}
		return CollectionResult{}, fmt.Errorf("%w: %v", ErrCollectorFailed, waitErr)
	}

	var resultText string
	switch r.opts.Kind {
	case RuntimeKindAside:
		var parseErr error
		resultText, parseErr = extractAsideEnvelopeText(outRes.data)
		if parseErr != nil {
			return CollectionResult{}, parseErr
		}
	case RuntimeKindPlaywright:
		resultText = string(outRes.data)
	}

	frameJSON, err := extractSingleResultFrame(resultText)
	if err != nil {
		return CollectionResult{}, err
	}

	var result CollectionResult
	dec := json.NewDecoder(strings.NewReader(frameJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&result); err != nil {
		return CollectionResult{}, fmt.Errorf("%w: decode CollectionResult: %v", ErrInvalidResultSchema, err)
	}
	if err := result.Validate(); err != nil {
		return CollectionResult{}, fmt.Errorf("%w: %v", ErrInvalidResultSchema, err)
	}
	return result, nil
}

func (r *HardenedBrowserRuntime) scrubbedEnv() []string {
	homeDir := strings.TrimSpace(r.opts.HomeDir)
	if homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			homeDir = h
		}
	}
	tmpDir := strings.TrimSpace(r.opts.TmpDir)
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}

	env := []string{
		"HOME=" + homeDir,
		"PATH=" + r.opts.AllowedPATH,
		"TMPDIR=" + tmpDir,
		"CI=1",
		"NO_UPDATE_NOTIFIER=1",
		"NO_COLOR=1",
	}
	if dir := strings.TrimSpace(r.opts.BrowserProfileDir); dir != "" {
		env = append(env, "BROWSER_PROFILE_DIR="+dir)
	}
	return env
}

// buildAsideReplStdin implements the Phase 0 Spike Report §2.2 formal transport amendment:
// Base64-encode CollectInput JSON using strict RFC 4648 alphabet, validate alphabet,
// and prepend the static preamble before the verbatim static collector script bytes.
func buildAsideReplStdin(input CollectInput, scriptBytes []byte) ([]byte, error) {
	rawJSON, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("marshal collect input: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(rawJSON)
	if !isStrictBase64(encoded) {
		return nil, errors.New("encoded CollectInput failed strict Base64 alphabet check")
	}

	var buf bytes.Buffer
	buf.Grow(len(encoded) + len(scriptBytes) + 128)
	buf.WriteString(`const MEDIAHUB_COLLECT_INPUT_B64 = "`)
	buf.WriteString(encoded)
	buf.WriteString(`";`)
	buf.WriteByte('\n')
	buf.WriteString(`const COLLECT_INPUT = JSON.parse(Buffer.from(MEDIAHUB_COLLECT_INPUT_B64, "base64").toString("utf8"));`)
	buf.WriteByte('\n')
	buf.Write(scriptBytes)
	return buf.Bytes(), nil
}

func isStrictBase64(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '+' && c != '/' && c != '=' {
			return false
		}
	}
	return true
}

type asideEnvelope struct {
	Run *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Error     any   `json:"error"`
		ElapsedMs int64 `json:"elapsedMs"`
	} `json:"run"`
}

func extractAsideEnvelopeText(stdout []byte) (string, error) {
	var env asideEnvelope
	if err := json.Unmarshal(stdout, &env); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidAsideEnvelope, err)
	}
	if env.Run == nil {
		return "", fmt.Errorf("%w: missing run object", ErrInvalidAsideEnvelope)
	}
	if env.Run.Error != nil {
		return "", fmt.Errorf("%w: run.error=%s", ErrInvalidAsideEnvelope, sanitizeDiagnostic(fmt.Sprint(env.Run.Error), 256))
	}

	var sb strings.Builder
	for _, item := range env.Run.Content {
		if item.Type == "text" {
			if sb.Len() > 0 {
				sb.WriteByte('\n')
			}
			sb.WriteString(item.Text)
		}
	}
	return sb.String(), nil
}

func extractSingleResultFrame(text string) (string, error) {
	var frames []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, ResultFramePrefix) {
			frames = append(frames, strings.TrimPrefix(line, ResultFramePrefix))
		}
	}
	switch len(frames) {
	case 0:
		return "", ErrMissingResultFrame
	case 1:
		return frames[0], nil
	default:
		return "", fmt.Errorf("%w: found %d frames", ErrMultipleResultFrames, len(frames))
	}
}

func sanitizeDiagnostic(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > maxLen {
		return s[:maxLen] + "..."
	}
	return s
}
