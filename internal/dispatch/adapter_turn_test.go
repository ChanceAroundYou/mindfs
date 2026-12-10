package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"go/build"
	"strings"
	"testing"
)

// The turn port lives in internal/dispatch, which the CLI links directly.
// The engine (server/*) may depend on dispatch, never the other way round.
func TestDispatchPackageHasNoServerImports(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("import dir: %v", err)
	}
	for _, imp := range pkg.Imports {
		if strings.HasPrefix(imp, "mindfs/server/") {
			t.Fatalf("internal/dispatch must not import %s", imp)
		}
	}
}

// stubTurnRunner is the in-process session engine as seen by the adapter. The
// adapter must not care whether the engine talks to a harness or a test double.
type stubTurnRunner struct {
	preflight    PreflightInfo
	preflightErr error
	result       TurnResult
	runErr       error
	preflights   []TurnRequest
	runs         []TurnRequest
}

func (s *stubTurnRunner) PreflightTurn(_ context.Context, req TurnRequest) (PreflightInfo, error) {
	s.preflights = append(s.preflights, req)
	if s.preflightErr != nil {
		return s.preflight, s.preflightErr
	}
	return s.preflight, nil
}

func (s *stubTurnRunner) RunTurn(_ context.Context, req TurnRequest) (TurnResult, error) {
	s.runs = append(s.runs, req)
	return s.result, s.runErr
}

func runWithRegistry(t *testing.T, args []string, registry map[string]Adapter) (int, Receipt, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), Options{
		Args:     args,
		Stdin:    strings.NewReader(""),
		Stdout:   &stdout,
		Stderr:   &stderr,
		Env:      Env{},
		Registry: registry,
	})
	receipt := Receipt{}
	if out := strings.TrimSpace(stdout.String()); out != "" {
		if err := json.Unmarshal([]byte(out), &receipt); err != nil {
			t.Fatalf("decode receipt: %v\nstdout=%s", err, out)
		}
	}
	return code, receipt, stderr.String()
}

func turnRegistry(runner TurnRunner) map[string]Adapter {
	return map[string]Adapter{"mindfs": &TurnAdapter{Harness: "mindfs", Runner: runner}}
}

func okTurnRunner() *stubTurnRunner {
	return &stubTurnRunner{
		preflight: PreflightInfo{
			Version:           "v-fake",
			Agent:             "claude",
			RootID:            "proj",
			CapabilitiesProbe: []string{"prober:agent:claude"},
			CatalogProbe:      "prober:agent:claude.models",
			CredentialsSource: "mindfs.agent.claude.available",
		},
		result: TurnResult{
			Status:              "ok",
			Agent:               "claude",
			SelectedModel:       "haiku",
			SelectedModelSource: "mindfs.session.model",
			ReportedModel:       "haiku",
			ReportedModelSource: "mindfs.session.model",
			ChildSessionID:      "sess-1",
			ReplyText:           "OK",
		},
	}
}

// The receipts of the HTTP adapter and the in-process turn adapter must stay
// field-compatible: same model attribution, agent, status and exit code.
func TestMindFSTurnAdapterMatchesLegacyReceipt(t *testing.T) {
	root := t.TempDir()
	f := newMindFSFixture(t, root, "completed", []string{"haiku"}, true)
	legacyCode, legacy, legacyStderr := runForTest(t, []string{"mindfs", "haiku", "hello"}, "",
		Env{}, AdapterOptions{MindFSBaseURL: f.server.URL, MindFSRoot: "proj", WorkDir: root})
	if legacyCode != ExitOK {
		t.Fatalf("legacy code=%d receipt=%+v stderr=%s", legacyCode, legacy, legacyStderr)
	}

	runner := okTurnRunner()
	turnCode, turn, turnStderr := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, turnRegistry(runner))
	if turnCode != ExitOK {
		t.Fatalf("turn code=%d receipt=%+v stderr=%s", turnCode, turn, turnStderr)
	}

	if runner.preflights[0].Model != "haiku" {
		t.Fatalf("preflight model=%q", runner.preflights[0].Model)
	}
	if got := runner.runs[0]; got.Model != "haiku" || got.Agent != "claude" || got.RootID != "proj" || got.Prompt != "hello" {
		t.Fatalf("run request = %+v", got)
	}

	fields := []struct {
		name      string
		got, want string
	}{
		{"requested_model", turn.RequestedModel, legacy.RequestedModel},
		{"selected_model", turn.SelectedModel, legacy.SelectedModel},
		{"selected_model_source", turn.SelectedModelSource, legacy.SelectedModelSource},
		{"reported_model", turn.ReportedModel, legacy.ReportedModel},
		{"reported_model_source", turn.ReportedModelSource, legacy.ReportedModelSource},
		{"underlying_agent", turn.UnderlyingAgent, legacy.UnderlyingAgent},
		{"child_session_id", turn.ChildSessionID, legacy.ChildSessionID},
		{"adapter_version", turn.AdapterVersion, legacy.AdapterVersion},
		{"status", turn.Status, legacy.Status},
	}
	for _, field := range fields {
		if field.got != field.want {
			t.Errorf("%s: turn=%q legacy=%q", field.name, field.got, field.want)
		}
	}
	if turn.ExitCode != legacy.ExitCode {
		t.Errorf("exit_code: turn=%d legacy=%d", turn.ExitCode, legacy.ExitCode)
	}
	if turn.GatewayAlias != legacy.GatewayAlias {
		t.Errorf("gateway_alias: turn=%v legacy=%v", turn.GatewayAlias, legacy.GatewayAlias)
	}
	if turn.DispatchInvocation != "turn://mindfs/sess-1" {
		t.Errorf("dispatch_invocation=%q", turn.DispatchInvocation)
	}
}

// The turn adapter must not need an HTTP endpoint at all.
func TestMindFSTurnAdapterRunsWithoutHTTP(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, stderr := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.ReplyText != "OK" {
		t.Fatalf("reply=%q", receipt.ReplyText)
	}
}

func TestMindFSTurnTimeoutKeepsLegacyStatus(t *testing.T) {
	runner := okTurnRunner()
	runner.runErr = NewTurnError(ExitDispatchFailed, "dispatch_timeout", "MindFS turn exceeded the dispatch timeout")
	code, receipt, _ := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitDispatchFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitDispatchFailed, receipt)
	}
	if receipt.Status != "dispatch_timeout" {
		t.Fatalf("status=%q", receipt.Status)
	}
	if receipt.ChildSessionID != "sess-1" {
		t.Fatalf("child session lost on timeout: %+v", receipt)
	}
}

func TestMindFSTurnCancelKeepsLegacyStatus(t *testing.T) {
	runner := okTurnRunner()
	runner.runErr = NewTurnError(ExitDispatchFailed, "dispatch_failed", "MindFS turn was canceled")
	code, receipt, _ := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitDispatchFailed || receipt.Status != "dispatch_failed" {
		t.Fatalf("code=%d status=%q receipt=%+v", code, receipt.Status, receipt)
	}
}

// Model verification must stay in the dispatch pipeline: a turn that reports a
// different model than the one requested is a mismatch, not an alias.
func TestMindFSTurnModelMismatchStillFails(t *testing.T) {
	runner := okTurnRunner()
	runner.result.SelectedModel = "opus"
	runner.result.ReportedModel = "opus"
	code, receipt, _ := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitModelMismatch {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitModelMismatch, receipt)
	}
	if receipt.Status != "model_mismatch" {
		t.Fatalf("status=%q", receipt.Status)
	}
}

// A gateway rewriting the reported model is recorded as an alias but still OK,
// exactly like the HTTP path.
func TestMindFSTurnGatewayAliasSemanticsUnchanged(t *testing.T) {
	runner := okTurnRunner()
	runner.result.ReportedModel = "claude-3-5-sonnet-20240620"
	code, receipt, _ := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v", code, receipt)
	}
	if !receipt.GatewayAlias {
		t.Fatalf("gateway_alias not recorded: %+v", receipt)
	}
}

func TestMindFSTurnAdapterWithoutRunnerFailsPreflight(t *testing.T) {
	registry := map[string]Adapter{"mindfs": &TurnAdapter{Harness: "mindfs"}}
	code, receipt, _ := runWithRegistry(t, []string{"mindfs", "haiku", "hello"}, registry)
	if code != ExitPreflightFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitPreflightFailed, receipt)
	}
	if receipt.Status != "preflight_failed" {
		t.Fatalf("status=%q", receipt.Status)
	}
}

// The legacy claude adapter and the turn adapter must produce the same verdict
// fields for the same request. Transport-identifying fields legitimately differ
// (source names, child session ids), so the comparison is limited to the
// semantic model/agent/version/status fields plus exit code and gateway alias.
func TestClaudeTurnAdapterMatchesLegacyReceipt(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, "claude-fake", `
case "$1" in
  --version) echo "9.9.9 (fake)";;
  --help) echo "  --model <model>   Model for the current session."; echo "  -p, --print       Print response.";;
  -p)
    echo '{"type":"system","subtype":"init","session_id":"legacy-session","model":"haiku"}'
    echo '{"type":"assistant","message":{"model":"haiku"}}'
    echo '{"type":"result","subtype":"success","result":"OK"}'
    ;;
esac
`)
	t.Setenv("MINDFS_DISPATCH_CLAUDE_BIN", script)
	t.Setenv("ANTHROPIC_API_KEY", "test-token")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())

	legacyCode, legacy, legacyStderr := runForTest(t, []string{"claude", "haiku", "hello"}, "", Env{}, AdapterOptions{})
	if legacyCode != ExitOK {
		t.Fatalf("legacy code=%d receipt=%+v stderr=%s", legacyCode, legacy, legacyStderr)
	}

	runner := okTurnRunner()
	runner.preflight.Version = legacy.AdapterVersion
	registry := map[string]Adapter{"claude": &TurnAdapter{Harness: "claude", Runner: runner}}
	turnCode, turn, turnStderr := runWithRegistry(t, []string{"claude", "haiku", "hello"}, registry)
	if turnCode != ExitOK {
		t.Fatalf("turn code=%d receipt=%+v stderr=%s", turnCode, turn, turnStderr)
	}
	if got := runner.preflights[0]; got.Harness != "claude" || got.Model != "haiku" {
		t.Fatalf("preflight request = %+v", got)
	}
	if got := runner.runs[0]; got.Harness != "claude" || got.Agent != "claude" || got.Model != "haiku" || got.Prompt != "hello" {
		t.Fatalf("run request = %+v", got)
	}
	if turn.DispatchInvocation != "turn://claude/sess-1" {
		t.Fatalf("dispatch_invocation=%q", turn.DispatchInvocation)
	}

	fields := []struct {
		name      string
		got, want string
	}{
		{"requested_model", turn.RequestedModel, legacy.RequestedModel},
		{"selected_model", turn.SelectedModel, legacy.SelectedModel},
		{"reported_model", turn.ReportedModel, legacy.ReportedModel},
		{"underlying_agent", turn.UnderlyingAgent, legacy.UnderlyingAgent},
		{"adapter_version", turn.AdapterVersion, legacy.AdapterVersion},
		{"status", turn.Status, legacy.Status},
	}
	for _, f := range fields {
		if f.got != f.want {
			t.Errorf("%s: turn=%q legacy=%q", f.name, f.got, f.want)
		}
	}
	if turn.ExitCode != legacy.ExitCode {
		t.Errorf("exit_code: turn=%d legacy=%d", turn.ExitCode, legacy.ExitCode)
	}
	if turn.GatewayAlias != legacy.GatewayAlias {
		t.Errorf("gateway_alias: turn=%v legacy=%v", turn.GatewayAlias, legacy.GatewayAlias)
	}
}

func TestCodexTurnAdapterMatchesLegacyReceipt(t *testing.T) {
	dir := t.TempDir()
	codexHome := t.TempDir()
	script := writeScript(t, dir, "codex-fake", `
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
	t.Setenv("MINDFS_DISPATCH_CODEX_BIN", script)
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENAI_API_KEY", "test-token")

	legacyCode, legacy, legacyStderr := runForTest(t, []string{"codex", "gpt-6.2-sol", "hello"}, "", Env{}, AdapterOptions{})
	if legacyCode != ExitOK {
		t.Fatalf("legacy code=%d receipt=%+v stderr=%s", legacyCode, legacy, legacyStderr)
	}

	runner := okTurnRunner()
	runner.preflight.Agent = "codex"
	runner.preflight.Version = legacy.AdapterVersion
	runner.result.Agent = "codex"
	runner.result.SelectedModel = "gpt-6.2-sol"
	runner.result.ReportedModel = "gpt-6.2-sol"
	registry := map[string]Adapter{"codex": &TurnAdapter{Harness: "codex", Runner: runner}}
	turnCode, turn, turnStderr := runWithRegistry(t, []string{"codex", "gpt-6.2-sol", "hello"}, registry)
	if turnCode != ExitOK {
		t.Fatalf("turn code=%d receipt=%+v stderr=%s", turnCode, turn, turnStderr)
	}
	if got := runner.runs[0]; got.Harness != "codex" || got.Agent != "codex" || got.Model != "gpt-6.2-sol" {
		t.Fatalf("run request = %+v", got)
	}
	if turn.DispatchInvocation != "turn://codex/sess-1" {
		t.Fatalf("dispatch_invocation=%q", turn.DispatchInvocation)
	}

	fields := []struct {
		name      string
		got, want string
	}{
		{"requested_model", turn.RequestedModel, legacy.RequestedModel},
		{"selected_model", turn.SelectedModel, legacy.SelectedModel},
		{"reported_model", turn.ReportedModel, legacy.ReportedModel},
		{"underlying_agent", turn.UnderlyingAgent, legacy.UnderlyingAgent},
		{"adapter_version", turn.AdapterVersion, legacy.AdapterVersion},
		{"status", turn.Status, legacy.Status},
	}
	for _, f := range fields {
		if f.got != f.want {
			t.Errorf("%s: turn=%q legacy=%q", f.name, f.got, f.want)
		}
	}
	if turn.ExitCode != legacy.ExitCode {
		t.Errorf("exit_code: turn=%d legacy=%d", turn.ExitCode, legacy.ExitCode)
	}
	if turn.GatewayAlias != legacy.GatewayAlias {
		t.Errorf("gateway_alias: turn=%v legacy=%v", turn.GatewayAlias, legacy.GatewayAlias)
	}
}

// Each harness must keep validating against its own manifest even when it runs
// on the shared turn adapter.
func TestTurnAdapterKeepsHarnessManifests(t *testing.T) {
	cases := []struct{ harness, foreignModel string }{
		{"claude", "gpt-6.2-sol"},
		{"codex", "haiku"},
		{"mindfs", "claude-sonnet-5"},
	}
	for _, tc := range cases {
		runner := okTurnRunner()
		registry := map[string]Adapter{tc.harness: &TurnAdapter{Harness: tc.harness, Runner: runner}}
		code, receipt, stderr := runWithRegistry(t, []string{tc.harness, tc.foreignModel, "hello"}, registry)
		if code != ExitUnsupportedModel {
			t.Fatalf("%s/%s: code=%d want %d; receipt=%+v stderr=%s", tc.harness, tc.foreignModel, code, ExitUnsupportedModel, receipt, stderr)
		}
		if receipt.Status != "unsupported_model" {
			t.Fatalf("%s/%s: status=%q", tc.harness, tc.foreignModel, receipt.Status)
		}
		if len(runner.preflights) != 0 {
			t.Fatalf("%s/%s: manifest rejection must run before preflight", tc.harness, tc.foreignModel)
		}
	}
}

func TestResolveHarnessModelMapsAgents(t *testing.T) {
	cases := []struct{ harness, model, agent string }{
		{"claude", "sonnet", "claude"},
		{"claude", "claude-sonnet-5", "claude"},
		{"claude", "sonnet[1m]", "claude"},
		{"codex", "gpt-6.2-sol", "codex"},
		{"mindfs", "haiku", "claude"},
		{"mindfs", "gpt-6.2-sol", "codex"},
	}
	for _, tc := range cases {
		entry, ok := ResolveHarnessModel(tc.harness, tc.model)
		if !ok {
			t.Fatalf("%s/%s: not resolved", tc.harness, tc.model)
		}
		if entry.Agent != tc.agent {
			t.Fatalf("%s/%s: agent=%q want %q", tc.harness, tc.model, entry.Agent, tc.agent)
		}
	}
	if _, ok := ResolveHarnessModel("nope", "sonnet"); ok {
		t.Fatal("unknown harness must fail closed")
	}
	if _, ok := ResolveHarnessModel("claude", "gpt-6.2-sol"); ok {
		t.Fatal("model outside the claude manifest must not resolve")
	}
	if _, ok := ResolveHarnessModel("mindfs", "claude-sonnet-5"); ok {
		t.Fatal("full claude IDs are not part of the mindfs manifest")
	}
}
