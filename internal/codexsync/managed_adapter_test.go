package codexsync

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedContextAndHookReplacement(t *testing.T) {
	root := t.TempDir()
	p := Paths{AgentsRoot: root, StateDir: filepath.Join(root, "state")}
	skill := filepath.Join(root, "skills", "using-superpowers", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("skill body\n"), 0644); err != nil {
		t.Fatal(err)
	}
	data, err := ManagedSessionContext(p)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err = json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "skill body") {
		t.Fatal(string(data))
	}
	settings := map[string]any{"hooks": map[string]any{"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{"command": "python3 ~/.agents/scripts/skills-session-start.py claude"}, map[string]any{"command": "other"}}}}}}
	if !replaceLegacySessionHook(settings, managedHookCommand(p)) {
		t.Fatal("hook not replaced")
	}
	b, _ := json.Marshal(settings)
	if !strings.Contains(string(b), "--session-context") || !strings.Contains(string(b), "other") {
		t.Fatal(string(b))
	}
}

func TestManagedLinkPreservesExternalAndDerivedEdits(t *testing.T) {
	root := t.TempDir()
	p := Paths{StateDir: filepath.Join(root, "state")}
	out := filepath.Join(root, "out")
	if err := managedTrackedWrite(p, out, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := managedTrackedWrite(p, out, []byte("two")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte("local"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := managedTrackedWrite(p, out, []byte("three")); err == nil {
		t.Fatal("overwrote local edit")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "external", "x"), link); err != nil {
		t.Skip(err)
	}
	if err := managedLink(link, filepath.Join(root, "managed", "x"), filepath.Join(root, "managed")); err == nil {
		t.Fatal("replaced external link")
	}
}

func TestManagedAdaptersFreshHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HERMES_HOME", filepath.Join(home, ".hermes"))
	root := filepath.Join(home, "config", "agents")
	put := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put("AGENTS.md", "base")
	for _, h := range []string{"codex", "claude", "dsh", "hermes"} {
		name := "AGENTS.md"
		if h == "claude" {
			name = "CLAUDE.md"
		}
		put(filepath.Join(h, name), "patch {{@GLOBAL_AGENTS}}")
		put(filepath.Join(h, "env.yml"), "HARNESS_NAME: "+h+"\n")
	}
	put("skills/test/SKILL.md", "hello {{@HARNESS_NAME}}")
	p := Paths{AgentsRoot: root, StateDir: filepath.Join(home, "state"), CodexHome: filepath.Join(home, ".codex"), ClaudeHome: filepath.Join(home, ".claude")}
	for _, dir := range []string{p.CodexHome, p.ClaudeHome, filepath.Join(home, ".hermes"), filepath.Join(home, ".dsh")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := ApplyManagedAdapters(p); err != nil {
		t.Fatal(err)
	}
	if err := ApplyManagedAdapters(p); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, ".claude", "skills", "test", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "hello claude" {
		t.Fatal(string(b))
	}
	b, err = os.ReadFile(filepath.Join(home, ".agents", "AGENTS.md"))
	if err != nil || string(b) != "base" {
		t.Fatalf("compat: %q %v", b, err)
	}
}

func TestPrepareManagedHomePreservesLegacyAndRejectsDifference(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	legacy := filepath.Join(home, ".agents")
	root := filepath.Join(home, "new")
	put := func(base, rel, value string) {
		t.Helper()
		path := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put(legacy, "AGENTS.md", "old")
	put(legacy, "skills/s/SKILL.md", "skill")
	put(legacy, "skills/s/.env", "local")
	put(root, "AGENTS.md", "old")
	put(root, "skills/s/SKILL.md", "different")
	p := Paths{AgentsRoot: root, StateDir: filepath.Join(home, "state")}
	if err := PrepareManagedHome(p); err == nil {
		t.Fatal("accepted differing skill")
	}
	put(root, "skills/s/SKILL.md", "skill")
	if err := PrepareManagedHome(p); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(legacy, "AGENTS.md"))
	if err != nil || string(b) != "old" {
		t.Fatalf("compat %q %v", b, err)
	}
	archives, err := filepath.Glob(filepath.Join(home, ".agents-archive-*", "agents", "skills", "s", ".env"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("archive %v %v", archives, err)
	}
	if err := PrepareManagedHome(p); err != nil {
		t.Fatal(err)
	}
}

func TestManagedConfigPreservesUnrelatedAndDisabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DSH_HOME", filepath.Join(home, ".dsh"))
	t.Setenv("HERMES_HOME", filepath.Join(home, ".hermes"))
	root := filepath.Join(home, "new")
	put := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(home, ".agents")
	dsh := filepath.Join(home, ".dsh", "profiles", "default", "cordis.patch.yml")
	put(dsh, "- id: skill-filesystem\n  disabled: true\n  config:\n    customSkillDirs:\n      - "+filepath.Join(old, ".render", "dsh")+"\n")
	hermes := filepath.Join(home, ".hermes", "config.yaml")
	put(hermes, "skills:\n  external_dirs:\n    - "+filepath.Join(old, "skills")+"\n    - /user/other\n")
	ekko := filepath.Join(home, ".hermes", "hermes-web-ui", ".ekko", "config", "config.json")
	put(ekko, `{"skills":{"enabled":false,"profiles":{"a":{"externalDirectories":["`+filepath.Join(old, ".render", "hermes")+`","`+filepath.Join(old, "skills")+`","/user/other"]}}}}`)
	p := Paths{AgentsRoot: root}
	if err := managedConfigPaths(p, home); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dsh, hermes, ekko} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), old) {
			t.Fatalf("old path in %s", path)
		}
	}
	b, _ := os.ReadFile(dsh)
	if !strings.Contains(string(b), "disabled: true") {
		t.Fatal(string(b))
	}
	b, _ = os.ReadFile(ekko)
	if !strings.Contains(string(b), `"enabled": false`) || !strings.Contains(string(b), "/user/other") {
		t.Fatal(string(b))
	}
	if err := managedConfigPaths(p, home); err != nil {
		t.Fatal(err)
	}
}

func TestManagedCodexHooksTracksSourceAndLocalConflict(t *testing.T) {
	home := t.TempDir()
	p := Paths{AgentsRoot: filepath.Join(home, "source"), CodexHome: filepath.Join(home, "codex"), StateDir: filepath.Join(home, "state")}
	source := filepath.Join(p.AgentsRoot, "codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(source), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(description string) {
		t.Helper()
		body := `{"description":"` + description + `","hooks":{"SessionStart":[{"hooks":[{"command":"python3 ~/.agents/scripts/skills-session-start.py codex"}]}]}}`
		if err := os.WriteFile(source, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	if err := managedCodexHooks(p, filepath.Join(home, ".agents")); err != nil {
		t.Fatal(err)
	}
	write("two")
	if err := managedCodexHooks(p, filepath.Join(home, ".agents")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(p.CodexHome, "hooks.json")
	b, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(b), "two") || !strings.Contains(string(b), "--session-context") {
		t.Fatalf("%s %v", b, err)
	}
	if err = os.WriteFile(out, []byte(`{"local":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	write("three")
	if err = managedCodexHooks(p, filepath.Join(home, ".agents")); err == nil {
		t.Fatal("overwrote local hooks")
	}
}

func TestManagedSoulPreservesPersonaAndProtectsBlock(t *testing.T) {
	home := t.TempDir()
	p := Paths{StateDir: filepath.Join(home, "state")}
	path := filepath.Join(home, "SOUL.md")
	if err := os.WriteFile(path, []byte("persona\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base := []byte("## 1. Rules\nalpha\n## 5. Research\nskip\n## 6. More\nomega\n")
	if err := managedSoul(p, home, base); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "persona") || strings.Contains(string(b), "Research") {
		t.Fatal(string(b))
	}
	if err := managedSoul(p, home, []byte("## 1. Rules\nnew\n")); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	b = []byte(strings.Replace(string(b), "new", "edited", 1))
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := managedSoul(p, home, base); err == nil {
		t.Fatal("accepted edited generated block")
	}
}

func TestRetireStaleManagedLinksPreservesExternal(t *testing.T) {
	home := t.TempDir()
	farm := filepath.Join(home, "farm")
	root := filepath.Join(home, "source")
	if err := os.MkdirAll(farm, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "skills", "removed"), filepath.Join(farm, "removed")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(home, "outside", "external"), filepath.Join(farm, "external")); err != nil {
		t.Fatal(err)
	}
	if err := retireStaleManagedLinks(farm, map[string]bool{}, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(farm, "removed")); !os.IsNotExist(err) {
		t.Fatal("stale entry not retired")
	}
	if _, err := os.Lstat(filepath.Join(farm, "external")); err != nil {
		t.Fatal(err)
	}
	retired, err := filepath.Glob(filepath.Join(farm, ".mindfs-retired-*", "removed"))
	if err != nil || len(retired) != 1 {
		t.Fatalf("retired %v %v", retired, err)
	}
}
