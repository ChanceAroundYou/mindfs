package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api"
	"mindfs/server/internal/fs"
)

func TestDispatchRegistryNeedsWorkspace(t *testing.T) {
	if got := dispatchRegistry(nil); got != nil {
		t.Fatalf("nil context registry = %#v", got)
	}
	if got := dispatchRegistry(&api.AppContext{}); got != nil {
		t.Fatalf("context without dirs registry = %#v", got)
	}
}

func TestDispatchRegistryUsesTurnForEveryManifestAgent(t *testing.T) {
	ctx := &api.AppContext{Dirs: fs.NewRegistry("")}
	registry := dispatchRegistry(ctx)
	if registry == nil {
		t.Fatal("registry is nil")
	}
	agents := dispatch.ManifestAgents()
	if len(agents) == 0 {
		t.Fatal("no manifest agents")
	}
	for _, harness := range agents {
		adapter, ok := registry[harness]
		if !ok {
			t.Fatalf("%s adapter missing: %#v", harness, registry)
		}
		turn, ok := adapter.(*dispatch.TurnAdapter)
		if !ok {
			t.Fatalf("%s adapter = %T, want *dispatch.TurnAdapter", harness, adapter)
		}
		if turn.Harness != harness {
			t.Fatalf("%s adapter harness = %q", harness, turn.Harness)
		}
		if turn.Runner == nil {
			t.Fatalf("%s adapter has no runner", harness)
		}
	}
}

func newTurnRootRegistry(t *testing.T, rootPath string) *fs.Registry {
	t.Helper()
	path := filepath.Join(t.TempDir(), "registry.json")
	rootJSON, err := json.Marshal(rootPath)
	if err != nil {
		t.Fatalf("marshal root path: %v", err)
	}
	payload := `{"dirs":[{"id":"proj","name":"proj","root_path":` + string(rootJSON) + `}],"order":["proj"]}`
	if err := os.WriteFile(path, []byte(payload), 0o644); err != nil {
		t.Fatalf("write registry: %v", err)
	}
	registry := fs.NewRegistry(path)
	if err := registry.Load(); err != nil {
		t.Fatalf("load registry: %v", err)
	}
	return registry
}

func TestResolveTurnRoot(t *testing.T) {
	rootPath := t.TempDir()
	ctx := &api.AppContext{Dirs: newTurnRootRegistry(t, rootPath)}
	other := t.TempDir()
	child := filepath.Join(rootPath, "sub", "dir")

	if got, runtimeRoot, err := resolveTurnRoot(ctx, "claude", "proj", ""); err != nil || got != "proj" || runtimeRoot != rootPath {
		t.Fatalf("by id = %q, %q, %v", got, runtimeRoot, err)
	}
	if got, _, err := resolveTurnRoot(ctx, "claude", rootPath, ""); err != nil || got != "proj" {
		t.Fatalf("by path = %q, %v", got, err)
	}
	if _, _, err := resolveTurnRoot(ctx, "claude", "missing", ""); err == nil {
		t.Fatal("unknown root should fail")
	}
	if got, runtimeRoot, err := resolveTurnRoot(ctx, "claude", "", rootPath); err != nil || got != "proj" || runtimeRoot != rootPath {
		t.Fatalf("by workdir = %q, %q, %v", got, runtimeRoot, err)
	}
	if got, runtimeRoot, err := resolveTurnRoot(ctx, "claude", "", child); err != nil || got != "proj" || runtimeRoot != child {
		t.Fatalf("claude ancestor fallback = %q, %q, %v", got, runtimeRoot, err)
	}
	if got, runtimeRoot, err := resolveTurnRoot(ctx, "codex", "", other); err != nil || got != "proj" || runtimeRoot != other {
		t.Fatalf("codex first-root fallback = %q, %q, %v", got, runtimeRoot, err)
	}
	if _, _, err := resolveTurnRoot(ctx, "mindfs", "", child); err == nil {
		t.Fatal("mindfs requires a registered workdir")
	}
	if _, _, err := resolveTurnRoot(ctx, "mindfs", "", other); err == nil {
		t.Fatal("mindfs must not guess a root")
	}
	if _, _, err := resolveTurnRoot(nil, "claude", "proj", ""); err == nil {
		t.Fatal("nil context should fail")
	}
}

// The receipt must report what the agent said it ran, not what was requested:
// a gateway rewrite shows up as reported != selected. A run that reports nothing
// falls back to the recorded session model.
func TestApplyReceiptModelReportsWhatRan(t *testing.T) {
	claudeReport := agenttypes.ModelReport{
		SelectedModel:       "sonnet",
		SelectedModelSource: "claude.stream_json.system.init.model",
		ReportedModel:       "deepseek/deepseek-v4.1-flash-1017",
		ReportedModelSource: "claude.stream_json.assistant.message.model",
	}
	result := dispatch.TurnResult{}
	applyReceiptModel(&result, "sonnet", claudeReport)
	if result.SelectedModel != "sonnet" || result.SelectedModelSource != "claude.stream_json.system.init.model" {
		t.Fatalf("claude selected = %q/%q", result.SelectedModel, result.SelectedModelSource)
	}
	if result.ReportedModel != "deepseek/deepseek-v4.1-flash-1017" || result.ReportedModelSource != "claude.stream_json.assistant.message.model" {
		t.Fatalf("claude reported = %q/%q", result.ReportedModel, result.ReportedModelSource)
	}

	fallback := dispatch.TurnResult{}
	applyReceiptModel(&fallback, "gpt-6.2-sol", agenttypes.ModelReport{})
	if fallback.SelectedModel != "gpt-6.2-sol" || fallback.ReportedModel != "gpt-6.2-sol" ||
		fallback.SelectedModelSource != "session.model" {
		t.Fatalf("unreported run must fall back to the recorded model: %+v", fallback)
	}

	silent := dispatch.TurnResult{}
	applyReceiptModel(&silent, "sonnet", agenttypes.ModelReport{})
	if silent.SelectedModel != "sonnet" || silent.ReportedModel != "sonnet" {
		t.Fatalf("silent receipt = %+v", silent)
	}
}

func TestCatalogAllowsModelPolicy(t *testing.T) {
	status := agent.Status{Models: []agenttypes.ModelInfo{{ID: "sonnet"}, {ID: "gpt-6.2-sol"}}}
	legacyAliasCatalog := agent.Status{Models: []agenttypes.ModelInfo{{ID: "os[1m]"}}}
	cases := []struct {
		name   string
		agent  string
		status agent.Status
		model  string
		want   bool
	}{
		{"claude alias against full-id catalog", "claude", status, "sonnet", true},
		{"claude full id against alias catalog", "claude", status, "claude-sonnet-5", true},
		{"claude legacy short alias in catalog", "claude", legacyAliasCatalog, "sonnet", true},
		{"claude family mismatch", "claude", status, "haiku", false},
		{"claude empty catalog defers to runtime", "claude", agent.Status{}, "claude-sonnet-5", true},
		{"codex exact hit", "codex", status, "gpt-6.2-sol", true},
		{"codex exact miss", "codex", status, "gpt-5.5", false},
		{"agent without claude semantics needs exact entry", "dsh", status, "sonnet", true},
		{"agent without claude semantics rejects family", "dsh", status, "claude-sonnet-5", false},
	}
	for _, tc := range cases {
		if got := catalogAllowsModel(tc.agent, tc.status, tc.model); got != tc.want {
			t.Errorf("%s: catalogAllowsModel(%q,%q)=%v want %v", tc.name, tc.agent, tc.model, got, tc.want)
		}
	}
}
