package usecase

import (
	"strings"
	"testing"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/preferences"
	"mindfs/server/internal/session"
)

func TestValidateModelAgainstModelsAcceptsCustomCatalogEntry(t *testing.T) {
	models := []agenttypes.ModelInfo{{ID: "gpt-6-luna"}, {ID: "gpt-6-sol"}}

	if err := validateModelAgainstModels("codex", "gpt-6-luna", models); err != nil {
		t.Fatalf("built-in model rejected: %v", err)
	}
	if err := validateModelAgainstModels("codex", "of", models); err == nil {
		t.Fatal("custom model accepted without being in the catalog")
	}

	merged := withCustomModels(models, []string{" of ", "gpt-6-luna", "", "of"})
	if len(merged) != 3 {
		t.Fatalf("merged models = %v, want built-ins plus one custom entry", merged)
	}
	if err := validateModelAgainstModels("codex", "of", merged); err != nil {
		t.Fatalf("custom model rejected after merge: %v", err)
	}
}

func TestValidateModelAgainstModelsErrorListsCustomEntries(t *testing.T) {
	merged := withCustomModels([]agenttypes.ModelInfo{{ID: "gpt-6-luna"}}, []string{"of"})
	err := validateModelAgainstModels("codex", "sonnet4.6", merged)
	if err == nil {
		t.Fatal("unknown model was accepted")
	}
	if !strings.Contains(err.Error(), `"sonnet4.6"`) || !strings.Contains(err.Error(), "gpt-6-luna") || !strings.Contains(err.Error(), "of") {
		t.Fatalf("error should list the merged catalog, got %v", err)
	}
}

func TestWithCustomModelsKeepsClaudeAliasCanonicalization(t *testing.T) {
	models := []agenttypes.ModelInfo{{ID: "gpt-6-luna"}}
	merged := withCustomModels(models, []string{"opus"})
	if err := validateModelAgainstModels("claude", "op[1m]", merged); err != nil {
		t.Fatalf("claude alias should canonicalize against custom entries: %v", err)
	}
}

// default 是 harness 自动默认的通用哨兵，不是具体模型；任何 harness 都不该
// 因为目录里没有一条 "default" 记录而拒绝它。
func TestValidateModelAgainstModelsAcceptsHarnessDefaultSentinel(t *testing.T) {
	models := []agenttypes.ModelInfo{{ID: "gpt-6-luna"}}
	for _, model := range []string{"default", " Default "} {
		for _, agent := range []string{"codex", "claude"} {
			if err := validateModelAgainstModels(agent, model, models); err != nil {
				t.Fatalf("%s default sentinel %q rejected: %v", agent, model, err)
			}
		}
	}
}

// The dispatch manifest is the single source of truth for Claude aliases and its
// per-entry long-context rule. The session-side check must agree with it for
// every model name it can resolve; only live catalog membership itself stays a
// separate source (Claude exposes no CLI model-catalog command to unify it).
func TestClaudeModelValidationAgreesWithDispatchManifest(t *testing.T) {
	catalog := []agenttypes.ModelInfo{
		{ID: "fable"}, {ID: "opus"}, {ID: "sonnet"}, {ID: "haiku"},
		{ID: "claude-fable-5-1"}, {ID: "claude-opus-5-5"}, {ID: "claude-sonnet-5"},
		{ID: "claude-haiku-4-5"}, {ID: "claude-haiku-4-5-20251001"},
	}
	models := []string{
		"of", "op", "os", "ok", "fable", "opus", "sonnet", "haiku",
		"opus[1m]", "OP[1M]",
		"claude-fable-5-1", "claude-opus-5-5", "claude-sonnet-5",
		"claude-haiku-4-5", "claude-haiku-4-5-20251001",
		"claude-fable-5-1[1m]", "claude-opus-5-5[1m]", "claude-sonnet-5[1m]",
		"claude-haiku-4-5[1m]", "claude-haiku-4-5-20251001[1m]",
	}
	for _, model := range models {
		sessionErr := validateModelAgainstModels("claude", model, catalog)
		_, dispatchErr := dispatch.ValidateModel("claude", model)
		if (sessionErr == nil) != (dispatchErr == nil) {
			t.Errorf("model %q: session err=%v, dispatch err=%v", model, sessionErr, dispatchErr)
		}
	}
}

// The alias table itself is not duplicated here: canonicalization must match the
// dispatch source for short aliases, full names and [1m] variants.
func TestSessionValidationAliasCanonicalizationComesFromDispatch(t *testing.T) {
	cases := []struct{ in, want, base string }{
		{"of", "fable", "fable"},
		{"OP[1M]", "opus[1m]", "opus"},
		{"os", "sonnet", "sonnet"},
		{"ok[1m]", "haiku[1m]", "haiku"},
		{"Sonnet", "sonnet", "sonnet"},
		{"claude-opus-5-5", "claude-opus-5-5", "claude-opus-5-5"},
		{"claude-opus-5-5[1m]", "claude-opus-5-5[1m]", "claude-opus-5-5"},
	}
	for _, tc := range cases {
		if got := canonicalClaudeModelForValidate(tc.in); got != tc.want {
			t.Errorf("canonical(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := claudeModelBaseForValidate(tc.in); got != tc.base {
			t.Errorf("base(%q) = %q, want %q", tc.in, got, tc.base)
		}
	}
}

func TestResetDefaultModelUsesConfigBeforePreviousSession(t *testing.T) {
	store, err := preferences.NewStoreAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	probe := agent.Status{
		Name: "codex", DefaultModelID: "configured",
		Models: []agenttypes.ModelInfo{{ID: "configured"}, {ID: "astra"}},
	}
	current := &session.Session{Model: "astra"}
	for _, tc := range []struct{ pin, request, want string }{
		{"astra", "", "astra"},
		{"", "", "configured"},
		{"", "astra", "astra"},
	} {
		if err := store.SetAgentDefaultModel("codex", tc.pin); err != nil {
			t.Fatal(err)
		}
		status := store.ApplyAgentDefaults([]agent.Status{probe})[0]
		in := SendMessageInput{Agent: "codex", Model: tc.request}
		applyMessageRuntimeDefaultsFromStatus(&in, status, true)
		if got := resolveRuntimeModel(current, nil, in.Model); got != tc.want {
			t.Fatalf("pin %q, request %q: got %q, want %q", tc.pin, tc.request, got, tc.want)
		}
	}
}
