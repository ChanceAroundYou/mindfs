package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mindfs/internal/dispatch"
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

func TestDispatchRegistrySwapsMindFSAdapter(t *testing.T) {
	t.Setenv("MINDFS_DISPATCH_ENGINE", "")
	ctx := &api.AppContext{Dirs: fs.NewRegistry("")}
	registry := dispatchRegistry(ctx)
	if registry == nil {
		t.Fatal("registry is nil")
	}
	adapter, ok := registry["mindfs"]
	if !ok {
		t.Fatalf("mindfs adapter missing: %#v", registry)
	}
	if _, ok := adapter.(*dispatch.MindFSTurnAdapter); !ok {
		t.Fatalf("mindfs adapter = %T, want *dispatch.MindFSTurnAdapter", adapter)
	}
	if _, ok := registry["claude"]; !ok {
		t.Fatalf("claude adapter missing: %#v", registry)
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
