package dispatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type callRecord struct {
	Path  string
	Args  []string
	Stdin string
}

type stubRunner struct {
	calls []callRecord
	fn    func(RunSpec) RunResult
}

func (s *stubRunner) Run(_ context.Context, spec RunSpec) RunResult {
	s.calls = append(s.calls, callRecord{Path: spec.Path, Args: append([]string(nil), spec.Args...), Stdin: spec.Stdin})
	if s.fn != nil {
		return s.fn(spec)
	}
	return RunResult{ExitCode: 0}
}

func runForTest(t *testing.T, args []string, stdin string, env Env, adapter AdapterOptions) (int, Receipt, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var reader *strings.Reader
	if stdin != "" {
		reader = strings.NewReader(stdin)
	}
	code := Run(context.Background(), Options{Args: args, Stdin: reader, Stdout: &stdout, Stderr: &stderr, Env: env, Adapter: adapter})
	receipt := Receipt{}
	if out := strings.TrimSpace(stdout.String()); out != "" {
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatalf("decode receipt: %v\nstdout=%s", err, out)
		}
	}
	return code, receipt, stderr.String()
}

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nset -eu\n" + body
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

func TestWrongArgumentCountIsRejectedBeforeRunner(t *testing.T) {
	cases := [][]string{
		{},
		{"claude"},
		{"claude", "haiku"},
		{"claude", "haiku", "hello", "extra"},
	}
	for _, args := range cases {
		runner := &stubRunner{}
		code, _, stderr := runForTest(t, args, "", Env{Runner: runner}, AdapterOptions{})
		if code != ExitUsage {
			t.Fatalf("args=%q code=%d want %d", args, code, ExitUsage)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("args=%q started %d child processes, want 0", args, len(runner.calls))
		}
		if !strings.Contains(stderr, "Usage: mindfs dispatch") {
			t.Fatalf("args=%q stderr=%q missing usage", args, stderr)
		}
	}
}

func TestUnknownHarnessIsRejectedBeforeRunner(t *testing.T) {
	runner := &stubRunner{}
	code, receipt, _ := runForTest(t, []string{"nope", "haiku", "hello"}, "", Env{Runner: runner}, AdapterOptions{})
	if code != ExitUnknownHarness {
		t.Fatalf("code=%d want %d", code, ExitUnknownHarness)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("started %d child processes, want 0", len(runner.calls))
	}
	if receipt.Status != "unknown_harness" {
		t.Fatalf("status=%q", receipt.Status)
	}
}

func TestModelOutsideManifestIsRejectedBeforeRunner(t *testing.T) {
	models := []string{"", "default", "auto", "*", "unknown-model", "sonnet*"}
	for _, harness := range []string{"claude", "codex", "mindfs"} {
		for _, model := range models {
			runner := &stubRunner{}
			code, receipt, _ := runForTest(t, []string{harness, model, "hello"}, "", Env{Runner: runner}, AdapterOptions{})
			if code != ExitUnsupportedModel {
				t.Fatalf("harness=%s model=%q code=%d want %d (receipt=%+v)", harness, model, code, ExitUnsupportedModel, receipt)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("harness=%s model=%q started %d child processes, want 0", harness, model, len(runner.calls))
			}
			if receipt.Status != "unsupported_model" {
				t.Fatalf("harness=%s model=%q status=%q", harness, model, receipt.Status)
			}
		}
	}
}

func TestClaudeFakeExecutableDispatchesExactModel(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	script := writeScript(t, dir, "claude-fake", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help)
    echo "  --model <model>   Model for the current session."
    echo "  -p, --print       Print response and exit"
    ;;
  -p)
    model="$3"
    printf '%s\n' "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"fake-claude-session\",\"model\":\"$model\"}"
    printf '%s\n' "{\"type\":\"assistant\",\"message\":{\"model\":\"$model\",\"content\":[{\"type\":\"text\",\"text\":\"OK\"}]}}"
    printf '%s\n' "{\"type\":\"result\",\"subtype\":\"success\",\"session_id\":\"fake-claude-session\",\"is_error\":false,\"result\":\"OK\",\"modelUsage\":{\"$model\":{}}}"
    ;;
  *) echo "unexpected args: $*" >&2; exit 1;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	code, receipt, stderr := runForTest(t, []string{"claude", "haiku", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitOK {
		t.Fatalf("code=%d want 0; receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.RequestedModel != "haiku" || receipt.SelectedModel != "haiku" || receipt.ReportedModel != "haiku" {
		t.Fatalf("requested=%q selected=%q reported=%q", receipt.RequestedModel, receipt.SelectedModel, receipt.ReportedModel)
	}
	if receipt.ChildSessionID != "fake-claude-session" {
		t.Fatalf("child session=%q", receipt.ChildSessionID)
	}
	if receipt.AdapterVersion != "9.9.9 (fake)" {
		t.Fatalf("adapter version=%q", receipt.AdapterVersion)
	}
	if receipt.Status != "ok" || receipt.ExitCode != 0 || receipt.ModelMismatch {
		t.Fatalf("receipt=%+v", receipt)
	}
	if receipt.PromptSHA256 != sha256Hex("hello") {
		t.Fatalf("prompt sha=%q", receipt.PromptSHA256)
	}
	log, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	if !strings.Contains(string(log), "-p --model haiku") {
		t.Fatalf("dispatch argv does not contain the exact model:\n%s", log)
	}
}

func TestClaudeGatewayAliasIsRecordedButSucceeds(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	script := writeScript(t, dir, "claude-alias", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help)
    echo "  --model <model>"
    echo "  -p, --print"
    ;;
  -p)
    model="$3"
    printf '%s\n' "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"fake-session\",\"model\":\"$model\"}"
    printf '%s\n' "{\"type\":\"assistant\",\"message\":{\"model\":\"gateway-model\",\"content\":[]}}"
    ;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	code, receipt, _ := runForTest(t, []string{"claude", "haiku", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitOK {
		t.Fatalf("code=%d want 0; receipt=%+v", code, receipt)
	}
	if receipt.Status != "ok" || receipt.ModelMismatch {
		t.Fatalf("receipt=%+v", receipt)
	}
	if !receipt.GatewayAlias {
		t.Fatalf("gateway_alias=false; receipt=%+v", receipt)
	}
	if receipt.RequestedModel != "haiku" || receipt.SelectedModel != "haiku" || receipt.ReportedModel != "gateway-model" {
		t.Fatalf("requested=%q selected=%q reported=%q", receipt.RequestedModel, receipt.SelectedModel, receipt.ReportedModel)
	}
}

func TestClaudeSelectorIgnoredExitsSix(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	script := writeScript(t, dir, "claude-ignored", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help)
    echo "  --model <model>"
    echo "  -p, --print"
    ;;
  -p)
    printf '%s\n' "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"fake-session\",\"model\":\"some-default\"}"
    printf '%s\n' "{\"type\":\"assistant\",\"message\":{\"model\":\"some-default\",\"content\":[]}}"
    ;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	code, receipt, _ := runForTest(t, []string{"claude", "haiku", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitModelMismatch {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitModelMismatch, receipt)
	}
	if !receipt.ModelMismatch || receipt.Status != "model_mismatch" {
		t.Fatalf("receipt=%+v", receipt)
	}
	if receipt.SelectedModel != "some-default" || receipt.GatewayAlias {
		t.Fatalf("selected=%q gateway_alias=%v", receipt.SelectedModel, receipt.GatewayAlias)
	}
}

func TestClaudePreflightFailureNeverDispatches(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	script := writeScript(t, dir, "claude-broken", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "broken" >&2; exit 1;;
  *) echo "should not dispatch" >&2; exit 1;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")

	code, receipt, _ := runForTest(t, []string{"claude", "haiku", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitPreflightFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitPreflightFailed, receipt)
	}
	log, _ := os.ReadFile(argvLog)
	if strings.Contains(string(log), "-p --model") {
		t.Fatalf("dispatch ran despite failed preflight:\n%s", log)
	}
}

func TestClaudeMissingCredentialsNeverDispatches(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	script := writeScript(t, dir, "claude-fake", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help) echo "  --model <model>"; echo "  -p, --print";;
  -p) echo "should not dispatch" >&2; exit 1;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	code, receipt, _ := runForTest(t, []string{"claude", "haiku", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitPreflightFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitPreflightFailed, receipt)
	}
	log, _ := os.ReadFile(argvLog)
	if strings.Contains(string(log), "-p --model") {
		t.Fatalf("dispatch ran despite missing credentials:\n%s", log)
	}
}

func TestCodexFakeExecutableUsesCatalogAndExactModel(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	codexHome := t.TempDir()
	script := writeScript(t, dir, "codex-fake", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "codex-cli 9.9.9";;
  exec)
    if [ "${2:-}" = "--help" ]; then echo "  -m, --model <MODEL>"; exit 0; fi
    tid="fake-thread-1"
    mkdir -p "$CODEX_HOME/sessions/2026/01/01"
    printf '%s\n' "{\"type\":\"session_meta\",\"payload\":{\"base_instructions\":{\"provenance\":{\"model\":\"$3\"}}}}" > "$CODEX_HOME/sessions/2026/01/01/rollout-2026-01-01T00-00-00-$tid.jsonl"
    printf '%s\n' "{\"type\":\"thread.started\",\"thread_id\":\"$tid\"}"
    printf '%s\n' "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"OK\"}}"
    printf '%s\n' "{\"type\":\"turn.completed\"}"
    ;;
  debug)
    if [ "${2:-}" = "models" ]; then printf '%s\n' '{"models":[{"slug":"gpt-6.2-sol"}]}'; exit 0; fi
    ;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CODEX_BIN", script)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENAI_API_KEY", "test-token")

	code, receipt, stderr := runForTest(t, []string{"codex", "gpt-6.2-sol", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitOK {
		t.Fatalf("code=%d want 0; receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.RequestedModel != "gpt-6.2-sol" || receipt.SelectedModel != "gpt-6.2-sol" || receipt.ReportedModel != "gpt-6.2-sol" {
		t.Fatalf("requested=%q selected=%q reported=%q", receipt.RequestedModel, receipt.SelectedModel, receipt.ReportedModel)
	}
	if receipt.ChildSessionID != "fake-thread-1" {
		t.Fatalf("child session=%q", receipt.ChildSessionID)
	}
	if !strings.Contains(receipt.SelectedModelSource, "provenance.model") {
		t.Fatalf("source=%q", receipt.SelectedModelSource)
	}
	log, _ := os.ReadFile(argvLog)
	if !strings.Contains(string(log), "exec -m gpt-6.2-sol") {
		t.Fatalf("dispatch argv does not contain the exact model:\n%s", log)
	}
}

func TestCodexSelectorIgnoredExitsSix(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	codexHome := t.TempDir()
	script := writeScript(t, dir, "codex-ignored", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "codex-cli 9.9.9";;
  exec)
    if [ "${2:-}" = "--help" ]; then echo "  -m, --model <MODEL>"; exit 0; fi
    tid="fake-thread-2"
    mkdir -p "$CODEX_HOME/sessions/2026/01/01"
    printf '%s\n' "{\"type\":\"session_meta\",\"payload\":{\"base_instructions\":{\"provenance\":{\"model\":\"ignored-model\"}}}}" > "$CODEX_HOME/sessions/2026/01/01/rollout-2026-01-01T00-00-00-$tid.jsonl"
    printf '%s\n' "{\"type\":\"thread.started\",\"thread_id\":\"$tid\"}"
    printf '%s\n' "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"OK\"}}"
    ;;
  debug)
    if [ "${2:-}" = "models" ]; then printf '%s\n' '{"models":[{"slug":"gpt-6.2-sol"}]}'; exit 0; fi
    ;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CODEX_BIN", script)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENAI_API_KEY", "test-token")

	code, receipt, _ := runForTest(t, []string{"codex", "gpt-6.2-sol", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitModelMismatch {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitModelMismatch, receipt)
	}
	if !receipt.ModelMismatch || receipt.Status != "model_mismatch" {
		t.Fatalf("receipt=%+v", receipt)
	}
	if receipt.SelectedModel != "ignored-model" || receipt.GatewayAlias {
		t.Fatalf("selected=%q gateway_alias=%v", receipt.SelectedModel, receipt.GatewayAlias)
	}
}

func TestCodexLiveCatalogRejectsModelBeforeDispatch(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	script := writeScript(t, dir, "codex-fake", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "codex-cli 9.9.9";;
  exec)
    if [ "${2:-}" = "--help" ]; then echo "  -m, --model <MODEL>"; exit 0; fi
    echo "should not dispatch" >&2; exit 1;;
  debug)
    if [ "${2:-}" = "models" ]; then printf '%s\n' '{"models":[{"slug":"other-model"}]}'; exit 0; fi
    ;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CODEX_BIN", script)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "test-token")

	code, receipt, _ := runForTest(t, []string{"codex", "gpt-6.2-sol", "hello"}, "", Env{}, AdapterOptions{})
	if code != ExitUnsupportedModel {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitUnsupportedModel, receipt)
	}
	log, _ := os.ReadFile(argvLog)
	if strings.Contains(string(log), "exec -m") {
		t.Fatalf("dispatch ran despite live catalog rejection:\n%s", log)
	}
}

type mindfsFixture struct {
	server       *httptest.Server
	createBodies []map[string]any
	waitStatus   string
}

func newMindFSFixture(t *testing.T, rootPath string, waitStatus string, models []string, available bool) *mindfsFixture {
	t.Helper()
	f := &mindfsFixture{waitStatus: waitStatus}
	type modelEntry struct {
		ID string `json:"id"`
	}
	modelEntries := make([]modelEntry, 0, len(models))
	for _, model := range models {
		modelEntries = append(modelEntries, modelEntry{ID: model})
	}
	modelJSON, _ := json.Marshal(modelEntries)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"version":"v-fake"}`))
	})
	mux.HandleFunc("/api/agents", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"agents":[{"name":"claude","installed":true,"available":` + boolJSON(available) + `,"models":` + string(modelJSON) + `}]}`))
	})
	mux.HandleFunc("/api/dirs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":"proj","root_path":` + jsonString(rootPath) + `}]`))
	})
	mux.HandleFunc("/api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.createBodies = append(f.createBodies, body)
		_, _ = w.Write([]byte(`{"session_key":"sess-1","root_id":"proj","agent":"claude","model":"haiku"}`))
	})
	mux.HandleFunc("/api/sessions/sess-1/messages", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"session_key":"sess-1","request_id":"req-1"}`))
	})
	mux.HandleFunc("/api/sessions/sess-1/turns/req-1/wait", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"` + f.waitStatus + `","reply_text":"OK"}`))
	})
	mux.HandleFunc("/api/sessions/sess-1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"haiku"}`))
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func boolJSON(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestMindFSDispatchSendsExplicitModelInAPIPayload(t *testing.T) {
	root := t.TempDir()
	f := newMindFSFixture(t, root, "completed", []string{"haiku"}, true)
	code, receipt, stderr := runForTest(t, []string{"mindfs", "haiku", "hello"}, "", Env{}, AdapterOptions{MindFSBaseURL: f.server.URL, MindFSRoot: "proj", WorkDir: root})
	if code != ExitOK {
		t.Fatalf("code=%d want 0; receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if len(f.createBodies) != 1 {
		t.Fatalf("create calls=%d", len(f.createBodies))
	}
	if f.createBodies[0]["model"] != "haiku" || f.createBodies[0]["agent"] != "claude" {
		t.Fatalf("create body=%v", f.createBodies[0])
	}
	if receipt.RequestedModel != "haiku" || receipt.SelectedModel != "haiku" || receipt.ReportedModel != "haiku" {
		t.Fatalf("requested=%q selected=%q reported=%q", receipt.RequestedModel, receipt.SelectedModel, receipt.ReportedModel)
	}
	if receipt.ChildSessionID != "sess-1" || receipt.AdapterVersion != "v-fake" {
		t.Fatalf("receipt=%+v", receipt)
	}
	if receipt.UnderlyingAgent != "claude" {
		t.Fatalf("agent=%q", receipt.UnderlyingAgent)
	}
}

func TestMindFSLiveCatalogRejectsModel(t *testing.T) {
	root := t.TempDir()
	f := newMindFSFixture(t, root, "completed", []string{"sonnet"}, true)
	code, receipt, _ := runForTest(t, []string{"mindfs", "haiku", "hello"}, "", Env{}, AdapterOptions{MindFSBaseURL: f.server.URL, MindFSRoot: "proj", WorkDir: root})
	if code != ExitUnsupportedModel {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitUnsupportedModel, receipt)
	}
	if len(f.createBodies) != 0 {
		t.Fatalf("created %d sessions after live catalog rejection", len(f.createBodies))
	}
}

func TestMindFSUnavailableAgentIsUnsupportedOnNode(t *testing.T) {
	root := t.TempDir()
	f := newMindFSFixture(t, root, "completed", []string{"haiku"}, false)
	code, receipt, _ := runForTest(t, []string{"mindfs", "haiku", "hello"}, "", Env{}, AdapterOptions{MindFSBaseURL: f.server.URL, MindFSRoot: "proj", WorkDir: root})
	if code != ExitPreflightFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitPreflightFailed, receipt)
	}
	if receipt.Status != "unsupported_on_node" {
		t.Fatalf("status=%q", receipt.Status)
	}
	if len(f.createBodies) != 0 {
		t.Fatalf("created sessions for unavailable agent")
	}
}

func TestMindFSTurnFailureIsDispatchFailure(t *testing.T) {
	root := t.TempDir()
	f := newMindFSFixture(t, root, "failed", []string{"haiku"}, true)
	code, receipt, _ := runForTest(t, []string{"mindfs", "haiku", "hello"}, "", Env{}, AdapterOptions{MindFSBaseURL: f.server.URL, MindFSRoot: "proj", WorkDir: root})
	if code != ExitDispatchFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitDispatchFailed, receipt)
	}
	if receipt.Status != "dispatch_failed" {
		t.Fatalf("status=%q", receipt.Status)
	}
}

func TestClaudeTimeoutIsEnforced(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, "claude-slow", `
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help) echo "  --model <model>"; echo "  -p, --print";;
  -p) exec sleep 5;;
esac
`)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	start := time.Now()
	code, receipt, _ := runForTest(t, []string{"claude", "haiku", "hello", "--timeout", "1s"}, "", Env{}, AdapterOptions{})
	elapsed := time.Since(start)
	if code != ExitDispatchFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitDispatchFailed, receipt)
	}
	if receipt.Status != "dispatch_timeout" {
		t.Fatalf("status=%q", receipt.Status)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s, want ~1s", elapsed)
	}
}

func TestStdinPromptAndReceiptFile(t *testing.T) {
	dir := t.TempDir()
	argvLog := filepath.Join(dir, "argv.log")
	receiptPath := filepath.Join(dir, "nested", "receipt.json")
	script := writeScript(t, dir, "claude-fake", `
printf '%s\n' "$*" >> "$ARGV_LOG"
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help) echo "  --model <model>"; echo "  -p, --print";;
  -p)
    model="$3"
    printf '%s\n' "{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"s\",\"model\":\"$model\"}"
    printf '%s\n' "{\"type\":\"assistant\",\"message\":{\"model\":\"$model\"}}"
    ;;
esac
`)
	t.Setenv("ARGV_LOG", argvLog)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	code, receipt, _ := runForTest(t, []string{"claude", "haiku", "-", "--receipt", receiptPath}, "from stdin", Env{}, AdapterOptions{})
	if code != ExitOK {
		t.Fatalf("code=%d; receipt=%+v", code, receipt)
	}
	sum := sha256.Sum256([]byte("from stdin"))
	if receipt.PromptSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("prompt sha=%q", receipt.PromptSHA256)
	}
	data, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	var onDisk Receipt
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatalf("decode receipt file: %v", err)
	}
	if onDisk.RequestedModel != "haiku" || onDisk.PromptSHA256 != receipt.PromptSHA256 {
		t.Fatalf("receipt file=%+v", onDisk)
	}
}

func TestParseDashPromptAfterDoubleDash(t *testing.T) {
	inv, err := Parse([]string{"claude", "haiku", "--", "-literal"}, nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if inv.Prompt != "-literal" {
		t.Fatalf("prompt=%q", inv.Prompt)
	}
}

func TestClaudeFamilyMatchAcceptsCanonicalFullID(t *testing.T) {
	matched, reason := ModelsMatch("claude", "claude", "sonnet", "claude-sonnet-5")
	if !matched || reason != "family_match" {
		t.Fatalf("matched=%v reason=%q", matched, reason)
	}
	matched, reason = ModelsMatch("claude", "claude", "haiku", "Qwen4-35B-A3B")
	if matched || reason == "family_match" {
		t.Fatalf("matched=%v reason=%q", matched, reason)
	}
}

func TestTimeoutBoundsAreEnforced(t *testing.T) {
	args := func(v string) []string {
		return []string{"claude", "haiku", "hello", "--timeout", v}
	}
	for _, v := range []string{"1s", "120", "6h", "2m"} {
		inv, err := Parse(args(v), strings.NewReader(""))
		if err != nil {
			t.Fatalf("timeout %q rejected: %v", v, err)
		}
		if inv.Timeout <= 0 {
			t.Fatalf("timeout %q parsed as %v", v, inv.Timeout)
		}
	}
	for _, v := range []string{"", "999ms", "0s", "6h1s", "-1s", "abc"} {
		if _, err := Parse(args(v), strings.NewReader("")); err == nil {
			t.Fatalf("timeout %q must be rejected", v)
		} else if CodeOf(err) != ExitUsage {
			t.Fatalf("timeout %q exit=%d want %d", v, CodeOf(err), ExitUsage)
		}
	}
}

func TestReceiptFieldsCoverTheContract(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, "claude", `
if [ "$1" = "--version" ]; then echo "2.1.283 (Claude Code)"; exit 0; fi
if [ "$1" = "--help" ]; then echo "--model <model>"; echo "-p, --print"; exit 0; fi
cat >/dev/null
echo '{"type":"system","subtype":"init","session_id":"sess-fields","model":"haiku"}'
echo '{"type":"assistant","message":{"model":"haiku"}}'
echo '{"type":"result","result":"pong"}'
`)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", bin)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	prompt := "hello receipt"
	code, receipt, stderr := runForTest(t, []string{"claude", "haiku", prompt}, "", Env{}, AdapterOptions{})
	if code != ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	required := map[string]string{
		"harness":               receipt.Harness,
		"requested_model":       receipt.RequestedModel,
		"selected_model":        receipt.SelectedModel,
		"selected_model_source": receipt.SelectedModelSource,
		"reported_model":        receipt.ReportedModel,
		"reported_model_source": receipt.ReportedModelSource,
		"child_session_id":      receipt.ChildSessionID,
		"adapter_version":       receipt.AdapterVersion,
		"dispatch_invocation":   receipt.DispatchInvocation,
		"prompt_sha256":         receipt.PromptSHA256,
		"status":                receipt.Status,
	}
	for field, value := range required {
		if strings.TrimSpace(value) == "" {
			t.Errorf("receipt field %s is empty", field)
		}
	}
	if receipt.ExitCode != ExitOK {
		t.Fatalf("exit=%d", receipt.ExitCode)
	}
	started, err := time.Parse(time.RFC3339Nano, receipt.StartedAt)
	if err != nil {
		t.Fatalf("started_at %q: %v", receipt.StartedAt, err)
	}
	ended, err := time.Parse(time.RFC3339Nano, receipt.EndedAt)
	if err != nil {
		t.Fatalf("ended_at %q: %v", receipt.EndedAt, err)
	}
	if ended.Before(started) {
		t.Fatalf("ended_at %v before started_at %v", ended, started)
	}
	if len(receipt.CapabilitiesProbe) < 2 || len(receipt.CredentialsSource) == 0 {
		t.Fatalf("probe=%v credentials=%q", receipt.CapabilitiesProbe, receipt.CredentialsSource)
	}
	sum := sha256.Sum256([]byte(prompt))
	if receipt.PromptSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("prompt_sha256 = %q", receipt.PromptSHA256)
	}
	if receipt.ReplyText != "pong" || receipt.SelectedModel != "haiku" || receipt.ReportedModel != "haiku" || receipt.GatewayAlias {
		t.Fatalf("receipt = %+v", receipt)
	}
}

func TestClaudeCredentialSettingsAcceptsUTF8BOM(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"token"}}`)...)
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	env := Env{
		Getenv:  func(string) string { return "" },
		HomeDir: func() (string, error) { return home, nil },
	}
	source, ok := claudeCredentials(env)
	if !ok || source != "file:~/.claude/settings.json#env.ANTHROPIC_*" {
		t.Fatalf("source=%q ok=%v", source, ok)
	}
}

func TestCanonicalAliasMapsShortNamesOnly(t *testing.T) {
	cases := map[string]string{
		"of": "fable", "op": "opus", "os": "sonnet", "ok": "haiku",
		"fable": "fable", "opus": "opus", "sonnet": "sonnet", "haiku": "haiku",
		"OS": "sonnet", " Sonnet ": "sonnet",
		"claude-sonnet-5": "claude-sonnet-5",
		"gpt-6.2-sol":     "gpt-6.2-sol",
		"":                "",
		"default":         "default",
	}
	for in, want := range cases {
		if got := CanonicalAlias(in); got != want {
			t.Errorf("CanonicalAlias(%q)=%q want %q", in, got, want)
		}
	}
}

func TestIsModelAliasCoversFamilyNamesOnly(t *testing.T) {
	for _, name := range []string{"fable", "opus", "sonnet", "haiku", "of", "op", "os", "ok", "OS", " Sonnet "} {
		if !IsModelAlias(name) {
			t.Errorf("IsModelAlias(%q)=false", name)
		}
	}
	for _, name := range []string{"", "default", "claude-sonnet-5", "gpt-6.2-sol"} {
		if IsModelAlias(name) {
			t.Errorf("IsModelAlias(%q)=true", name)
		}
	}
}
