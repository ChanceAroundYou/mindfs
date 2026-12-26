package dispatch

import (
	"context"
	"go/build"
	"strings"
	"testing"
)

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
	return runForTest(t, args, "", AdapterOptions{}, registry)
}

func turnRegistry(runner TurnRunner) map[string]Adapter {
	return registryFor("claude", runner)
}

func registryFor(harness string, runner TurnRunner) map[string]Adapter {
	return map[string]Adapter{harness: &TurnAdapter{Harness: harness, Runner: runner}}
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

// The turn adapter must surface the engine's model attribution, agent, status
// and exit code unchanged: those fields are the dispatch receipt contract.
func TestTurnAdapterReceiptContract(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, stderr := runWithRegistry(t, []string{"claude", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.Harness != "claude" || receipt.RequestedModel != "haiku" {
		t.Fatalf("harness/model = %q/%q", receipt.Harness, receipt.RequestedModel)
	}
	if receipt.SelectedModel != "haiku" || receipt.ReportedModel != "haiku" {
		t.Fatalf("selected/reported = %q/%q", receipt.SelectedModel, receipt.ReportedModel)
	}
	if receipt.UnderlyingAgent != "claude" || receipt.AdapterVersion != "v-fake" {
		t.Fatalf("agent/version = %q/%q", receipt.UnderlyingAgent, receipt.AdapterVersion)
	}
	if receipt.ChildSessionID != "sess-1" || receipt.DispatchInvocation != "turn://claude/sess-1" {
		t.Fatalf("child/invocation = %q/%q", receipt.ChildSessionID, receipt.DispatchInvocation)
	}
	if receipt.GatewayAlias || receipt.ExitCode != ExitOK || receipt.Status != "ok" {
		t.Fatalf("verdict = %+v", receipt)
	}
	if len(runner.preflights) != 1 || runner.preflights[0].Harness != "claude" || runner.preflights[0].Model != "haiku" {
		t.Fatalf("preflight requests = %+v", runner.preflights)
	}
	if len(runner.runs) != 1 || runner.runs[0].Prompt != "hello" || runner.runs[0].RootID != "proj" {
		t.Fatalf("run requests = %+v", runner.runs)
	}
}

func TestTurnAdapterRunsOnTurnEngine(t *testing.T) {
	runner := okTurnRunner()
	code, receipt, stderr := runWithRegistry(t, []string{"claude", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.ReplyText != "OK" {
		t.Fatalf("reply=%q", receipt.ReplyText)
	}
	if !strings.HasPrefix(receipt.DispatchInvocation, "turn://") {
		t.Fatalf("invocation=%q", receipt.DispatchInvocation)
	}
}

func TestTurnTimeoutStatus(t *testing.T) {
	runner := okTurnRunner()
	runner.runErr = NewTurnError(ExitDispatchFailed, "dispatch_timeout", "MindFS turn exceeded the dispatch timeout")
	code, receipt, _ := runWithRegistry(t, []string{"claude", "haiku", "hello"}, turnRegistry(runner))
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

func TestTurnCancelStatus(t *testing.T) {
	runner := okTurnRunner()
	runner.runErr = NewTurnError(ExitDispatchFailed, "dispatch_failed", "MindFS turn was canceled")
	code, receipt, _ := runWithRegistry(t, []string{"claude", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitDispatchFailed || receipt.Status != "dispatch_failed" {
		t.Fatalf("code=%d status=%q receipt=%+v", code, receipt.Status, receipt)
	}
}

// Model verification must stay in the dispatch pipeline: a turn that reports a
// different model than the one requested is a mismatch, not an alias.
func TestTurnModelMismatchStillFails(t *testing.T) {
	runner := okTurnRunner()
	runner.result.SelectedModel = "opus"
	runner.result.ReportedModel = "opus"
	code, receipt, _ := runWithRegistry(t, []string{"claude", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitModelMismatch {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitModelMismatch, receipt)
	}
	if receipt.Status != "model_mismatch" {
		t.Fatalf("status=%q", receipt.Status)
	}
}

// A gateway rewriting the reported model is recorded as an alias but still OK.
func TestTurnGatewayAliasSemantics(t *testing.T) {
	runner := okTurnRunner()
	runner.result.ReportedModel = "claude-3-5-sonnet-20240620"
	code, receipt, _ := runWithRegistry(t, []string{"claude", "haiku", "hello"}, turnRegistry(runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v", code, receipt)
	}
	if !receipt.GatewayAlias {
		t.Fatalf("gateway_alias not recorded: %+v", receipt)
	}
}

func TestTurnAdapterWithoutRunnerFailsPreflight(t *testing.T) {
	registry := map[string]Adapter{"claude": &TurnAdapter{Harness: "claude"}}
	code, receipt, _ := runWithRegistry(t, []string{"claude", "haiku", "hello"}, registry)
	if code != ExitPreflightFailed {
		t.Fatalf("code=%d want %d; receipt=%+v", code, ExitPreflightFailed, receipt)
	}
	if receipt.Status != "preflight_failed" {
		t.Fatalf("status=%q", receipt.Status)
	}
}

// The shared turn adapter must keep each harness's own manifest and verdict
// semantics: claude canonicalizes its alias while reporting the provider id.
func TestClaudeTurnAdapterReceiptContract(t *testing.T) {
	runner := okTurnRunner()
	runner.preflight.Agent = "claude"
	runner.result.SelectedModel = "sonnet"
	runner.result.ReportedModel = "claude-sonnet-5"
	runner.result.ChildSessionID = "claude-sess"
	code, receipt, stderr := runWithRegistry(t, []string{"claude", "sonnet", "hello"}, registryFor("claude", runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.Harness != "claude" || receipt.SelectedModel != "sonnet" || receipt.ReportedModel != "claude-sonnet-5" {
		t.Fatalf("model fields = %+v", receipt)
	}
	// sonnet -> claude-sonnet-5 is a family match, not a gateway rewrite.
	if receipt.GatewayAlias {
		t.Fatalf("family match must not set gateway_alias: %+v", receipt)
	}
	if receipt.DispatchInvocation != "turn://claude/claude-sess" {
		t.Fatalf("invocation=%q", receipt.DispatchInvocation)
	}
	if len(runner.runs) != 1 || runner.runs[0].Harness != "claude" || runner.runs[0].Model != "sonnet" {
		t.Fatalf("run requests = %+v", runner.runs)
	}
}

func TestCodexAstraExplicitModel(t *testing.T) {
	for _, model := range []string{"gpt-6.3-astra", "gpt-6.2-astra", "gpt-6-astra"} {
		t.Run(model, func(t *testing.T) {
			runner := okTurnRunner()
			runner.preflight.Agent = "codex"
			runner.result.Agent = "codex"
			runner.result.SelectedModel = model
			runner.result.ReportedModel = model
			code, receipt, stderr := runWithRegistry(t, []string{"codex", model, "hello"}, registryFor("codex", runner))
			if code != ExitOK || receipt.SelectedModel != model || receipt.GatewayAlias {
				t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
			}
			if len(runner.runs) != 1 || runner.runs[0].Model != model {
				t.Fatalf("want explicit %q, got %+v", model, runner.runs)
			}
		})
	}
}

func TestCodexTurnAdapterReceiptContract(t *testing.T) {
	runner := okTurnRunner()
	runner.preflight.Agent = "codex"
	runner.result.Agent = "codex"
	runner.result.SelectedModel = "gpt-6.2-sol"
	runner.result.ReportedModel = "gpt-6.2-sol"
	runner.result.ChildSessionID = "codex-sess"
	code, receipt, stderr := runWithRegistry(t, []string{"codex", "gpt-6.2-sol", "hello"}, registryFor("codex", runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if receipt.UnderlyingAgent != "codex" || receipt.SelectedModel != "gpt-6.2-sol" {
		t.Fatalf("fields = %+v", receipt)
	}
	if receipt.GatewayAlias {
		t.Fatalf("exact model must not be an alias: %+v", receipt)
	}
	if receipt.DispatchInvocation != "turn://codex/codex-sess" {
		t.Fatalf("invocation=%q", receipt.DispatchInvocation)
	}
}

// A dispatch without --root must not fail: the engine resolves a root itself
// and claude/codex fall back to the first registered project.
func TestTurnAdapterRunsWithoutRoot(t *testing.T) {
	runner := okTurnRunner()
	runner.preflight.RootID = ""
	runner.result.SelectedModel = "sonnet"
	runner.result.ReportedModel = "sonnet"
	code, receipt, stderr := runWithRegistry(t, []string{"claude", "sonnet", "hello"}, registryFor("claude", runner))
	if code != ExitOK {
		t.Fatalf("code=%d receipt=%+v stderr=%s", code, receipt, stderr)
	}
	if len(runner.runs) != 1 || runner.runs[0].RootID != "" {
		t.Fatalf("run requests = %+v", runner.runs)
	}
}

// Each harness must keep validating against its own manifest even when it runs
// on the shared turn adapter.
func TestTurnAdapterKeepsHarnessManifests(t *testing.T) {
	cases := []struct{ harness, foreignModel string }{
		{"claude", "gpt-6.2-sol"},
		{"claude", "gpt-6.3-astra"},
		{"codex", "gpt-6.3-astra-unknown"},
		{"codex", "haiku"},
	}
	for _, tc := range cases {
		runner := okTurnRunner()
		registry := registryFor(tc.harness, runner)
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
		{"claude", "haiku", "claude"},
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
	// There is no merged manifest any more: agent=auto is resolved from the model,
	// and a model no manifest serves resolves to nothing (the caller fails closed).
	if agent, ok := ResolveAgent("haiku"); !ok || agent != "claude" {
		t.Fatalf("ResolveAgent(haiku)=%q,%v", agent, ok)
	}
	if agent, ok := ResolveAgent("gpt-6.2-sol"); !ok || agent != "codex" {
		t.Fatalf("ResolveAgent(gpt-6.2-sol)=%q,%v", agent, ok)
	}
	for _, model := range []string{"", "implicit", "definitely-not-a-model", "all"} {
		if agent, ok := ResolveAgent(model); ok {
			t.Fatalf("ResolveAgent(%q)=%q must not resolve", model, agent)
		}
	}
}
