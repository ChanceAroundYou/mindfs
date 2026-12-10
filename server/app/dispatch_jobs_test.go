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

func TestDispatchTurnEngineEnabledSwitch(t *testing.T) {
	cases := []struct {
		value string
		want  bool
	}{
		{"", true},
		{"turn", true},
		{"anything", true},
		{"legacy", false},
		{"http", false},
		{"off", false},
		{" LEGACY ", false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("MINDFS_DISPATCH_ENGINE", tc.value)
			if got := dispatchTurnEngineEnabled(); got != tc.want {
				t.Fatalf("dispatchTurnEngineEnabled(%q)=%v want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestDispatchRegistryNeedsWorkspace(t *testing.T) {
	t.Setenv("MINDFS_DISPATCH_ENGINE", "")
	if got := dispatchRegistry(nil); got != nil {
		t.Fatalf("nil context registry = %#v", got)
	}
	if got := dispatchRegistry(&api.AppContext{}); got != nil {
		t.Fatalf("context without dirs registry = %#v", got)
	}
}

func TestDispatchRegistrySwapsAllHarnessesToTurn(t *testing.T) {
	t.Setenv("MINDFS_DISPATCH_ENGINE", "")
	ctx := &api.AppContext{Dirs: fs.NewRegistry("")}
	registry := dispatchRegistry(ctx)
	if registry == nil {
		t.Fatal("registry is nil")
	}
	for _, harness := range []string{"claude", "codex", "mindfs"} {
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

	t.Setenv("MINDFS_DISPATCH_ENGINE", "legacy")
	if got := dispatchRegistry(ctx); got != nil {
		t.Fatalf("legacy switch should keep the default registry, got %#v", got)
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

	if got, err := resolveTurnRoot(ctx, "proj", ""); err != nil || got != "proj" {
		t.Fatalf("by id = %q, %v", got, err)
	}
	if got, err := resolveTurnRoot(ctx, rootPath, ""); err != nil || got != "proj" {
		t.Fatalf("by path = %q, %v", got, err)
	}
	if _, err := resolveTurnRoot(ctx, "missing", ""); err == nil {
		t.Fatal("unknown root should fail")
	}
	if got, err := resolveTurnRoot(ctx, "", rootPath); err != nil || got != "proj" {
		t.Fatalf("by workdir = %q, %v", got, err)
	}
	if _, err := resolveTurnRoot(ctx, "", other); err == nil {
		t.Fatal("unregistered workdir should fail")
	}
	if _, err := resolveTurnRoot(nil, "proj", ""); err == nil {
		t.Fatal("nil context should fail")
	}
}

func TestCatalogAllowsModelPolicy(t *testing.T) {
	status := agent.Status{Models: []agenttypes.ModelInfo{{ID: "sonnet"}, {ID: "gpt-6.2-sol"}}}
	legacyAliasCatalog := agent.Status{Models: []agenttypes.ModelInfo{{ID: "os[1m]"}}}
	cases := []struct {
		name           string
		harness, agent string
		status         agent.Status
		model          string
		want           bool
	}{
		{"claude alias against full-id catalog", "claude", "claude", status, "sonnet", true},
		{"claude full id against alias catalog", "claude", "claude", status, "claude-sonnet-5", true},
		{"claude legacy short alias in catalog", "claude", "claude", legacyAliasCatalog, "sonnet", true},
		{"claude family mismatch", "claude", "claude", status, "haiku", false},
		{"claude empty catalog defers to runtime", "claude", "claude", agent.Status{}, "claude-sonnet-5", true},
		{"codex exact hit", "codex", "codex", status, "gpt-6.2-sol", true},
		{"codex exact miss", "codex", "codex", status, "gpt-5.5", false},
		{"mindfs exact hit", "mindfs", "claude", status, "sonnet", true},
		{"mindfs exact miss", "mindfs", "claude", status, "claude-sonnet-5", false},
	}
	for _, tc := range cases {
		if got := catalogAllowsModel(tc.harness, tc.agent, tc.status, tc.model); got != tc.want {
			t.Errorf("%s: catalogAllowsModel(%q,%q,%q)=%v want %v", tc.name, tc.harness, tc.agent, tc.model, got, tc.want)
		}
	}
}
