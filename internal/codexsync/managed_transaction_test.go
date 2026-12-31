package codexsync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedTransactionRollbackAndLocalAssets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DSH_HOME", filepath.Join(home, "no-dsh"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "no-hermes"))
	old := filepath.Join(home, ".agents")
	root := filepath.Join(home, "managed")
	codex := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codex, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(base, rel, body string) {
		t.Helper()
		path := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, base := range []string{old, root} {
		put(base, "AGENTS.md", "base")
		put(base, "codex/AGENTS.md", "before {{@GLOBAL_AGENTS}}")
		put(base, "codex/env.yml", "HARNESS_NAME: codex\n")
		put(base, "skills/demo/SKILL.md", "{{@HARNESS_NAME}}")
	}
	put(old, "skills/demo/.env", "FAKE=local")
	put(old, "claude/.hostpath-allowlist", "local paths")
	runtime := filepath.Join(codex, "config.toml")
	put(codex, "config.toml", "original")
	p := Paths{AgentsRoot: root, StateDir: filepath.Join(home, "state"), CodexHome: codex, RuntimeConfig: runtime, RuntimeLLMux: filepath.Join(codex, "llmux.toml"), ClaudeHome: filepath.Join(home, "no-claude")}
	p.SharedDefault = filepath.Join(root, "codex", "config.toml")
	p.SharedLLMux = filepath.Join(root, "codex", "profiles", "llmux.config.toml")
	p.SharedProviders = filepath.Join(root, "codex", "providers.json")
	p.LocalSecrets = filepath.Join(home, "secrets.json")
	for _, base := range []string{old, root} {
		put(base, "codex/config.toml", "model = \"shared\"\n")
	}
	put(home, "secrets.json", "local-secret")

	err := WithManagedHome(p, func() error {
		if e := ApplyManagedAdapters(p); e != nil {
			return e
		}
		if e := os.WriteFile(runtime, []byte("changed"), 0600); e != nil {
			return e
		}
		if e := os.WriteFile(p.SharedDefault, []byte("changed shared"), 0600); e != nil {
			return e
		}
		if e := os.WriteFile(p.LocalSecrets, []byte("changed secret"), 0600); e != nil {
			return e
		}
		if e := os.WriteFile(migrationMarkerPath(p.StateDir), []byte("changed marker"), 0600); e != nil {
			return e
		}
		return errors.New("injected failure")
	})
	if err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("error %v", err)
	}
	if info, e := os.Lstat(old); e != nil || !info.IsDir() {
		t.Fatalf("legacy not restored: %v", e)
	}
	if b, e := os.ReadFile(runtime); e != nil || string(b) != "original" {
		t.Fatalf("runtime %q %v", b, e)
	}
	if b, e := os.ReadFile(p.SharedDefault); e != nil || string(b) != "model = \"shared\"\n" {
		t.Fatalf("shared %q %v", b, e)
	}
	if b, e := os.ReadFile(p.LocalSecrets); e != nil || string(b) != "local-secret" {
		t.Fatalf("secrets %q %v", b, e)
	}
	if _, e := os.Lstat(migrationMarkerPath(p.StateDir)); !os.IsNotExist(e) {
		t.Fatalf("marker remained: %v", e)
	}
	if _, e := os.Lstat(filepath.Join(root, "skills/demo/.env")); !os.IsNotExist(e) {
		t.Fatalf("private asset remained in managed root: %v", e)
	}
	if err = WithManagedHome(p, func() error { return ApplyManagedAdapters(p) }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".agents", "skills", "demo", ".env")
	if b, e := os.ReadFile(path); e != nil || string(b) != "FAKE=local" {
		t.Fatalf("local env %q %v", b, e)
	}
	info, e := os.Stat(path)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode %v %v", info, e)
	}
	if _, e = os.Lstat(filepath.Join(root, ".render", "codex", "demo", ".env")); !os.IsNotExist(e) {
		t.Fatalf("env copied to render: %v", e)
	}
}

func TestManagedTransactionPreflightAndExistingEntry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "managed")
	codex := filepath.Join(home, ".codex")
	os.MkdirAll(filepath.Join(root, "codex"), 0700)
	os.MkdirAll(codex, 0700)
	os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("base"), 0600)
	os.WriteFile(filepath.Join(root, "codex", "AGENTS.md"), []byte("invalid"), 0600)
	if err := os.Symlink(root, filepath.Join(home, ".agents")); err != nil {
		t.Skip(err)
	}
	p := Paths{AgentsRoot: root, StateDir: filepath.Join(home, "state"), CodexHome: codex}
	called := false
	err := WithManagedHome(p, func() error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("preflight=%v called=%v", err, called)
	}
	if _, err = os.Readlink(filepath.Join(home, ".agents")); err != nil {
		t.Fatal(err)
	}
}

func TestManagedTransactionRejectsStaleRenderBeforeApply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DSH_HOME", filepath.Join(home, "no-dsh"))
	t.Setenv("HERMES_HOME", filepath.Join(home, "no-hermes"))
	root := filepath.Join(home, "managed")
	codex := filepath.Join(home, ".codex")
	put := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(root, "AGENTS.md"), "base")
	put(filepath.Join(root, "codex", "AGENTS.md"), "{{@GLOBAL_AGENTS}}")
	put(filepath.Join(root, "codex", "env.yml"), "HARNESS_NAME: Codex\n")
	put(filepath.Join(root, "skills", "x", "SKILL.md"), "{{@HARNESS_NAME}}")
	put(filepath.Join(root, ".render", "codex", "x", "obsolete.sh"), "old")
	os.MkdirAll(codex, 0700)
	p := Paths{AgentsRoot: root, StateDir: filepath.Join(home, "state"), CodexHome: codex}
	called := false
	err := WithManagedHome(p, func() error { called = true; return nil })
	if err == nil || called || !strings.Contains(err.Error(), "stale rendered file") {
		t.Fatalf("err %v called %v", err, called)
	}
	if _, err := os.Lstat(filepath.Join(home, ".agents")); !os.IsNotExist(err) {
		t.Fatal("legacy entry changed during preflight")
	}
}
