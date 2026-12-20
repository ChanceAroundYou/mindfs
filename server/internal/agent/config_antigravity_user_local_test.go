package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func makeUserLocalAgyFile(t *testing.T, localAppData string) string {
	t.Helper()
	path := installedAntigravityPath(localAppData)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir agy dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("fake agy"), 0o755); err != nil {
		t.Fatalf("write agy: %v", err)
	}
	return path
}

func TestPreferWindowsUserLocalAntigravityFindsInstallerBinary(t *testing.T) {
	localAppData := t.TempDir()
	installed := makeUserLocalAgyFile(t, localAppData)
	cfg := Config{Agents: []Definition{{
		Name:     "antigravity",
		Protocol: ProtocolACP,
		Command:  "agy",
		Args:     []string{"acp"},
	}}}

	preferWindowsUserLocalAntigravity(&cfg, "windows", localAppData)

	if got := cfg.Agents[0].Command; got != installed {
		t.Fatalf("agy command = %q, want installer path %q", got, installed)
	}
}

func TestPreferWindowsUserLocalAntigravityKeepsExplicitCommand(t *testing.T) {
	localAppData := t.TempDir()
	makeUserLocalAgyFile(t, localAppData)
	const custom = `D:\tools\agy.exe`
	cfg := Config{Agents: []Definition{{
		Name:     "antigravity",
		Protocol: ProtocolACP,
		Command:  custom,
	}}}

	preferWindowsUserLocalAntigravity(&cfg, "windows", localAppData)

	if got := cfg.Agents[0].Command; got != custom {
		t.Fatalf("custom command = %q, want %q", got, custom)
	}
}

func TestPreferWindowsUserLocalAntigravityLeavesBareCommandWhenMissing(t *testing.T) {
	cfg := Config{Agents: []Definition{{
		Name:     "antigravity",
		Protocol: ProtocolACP,
		Command:  "agy",
	}}}

	preferWindowsUserLocalAntigravity(&cfg, "windows", t.TempDir())

	if got := cfg.Agents[0].Command; got != "agy" {
		t.Fatalf("missing installer binary changed command to %q", got)
	}
}

func TestPreferWindowsUserLocalAntigravityIgnoresNonWindowsAndOtherAgents(t *testing.T) {
	localAppData := t.TempDir()
	makeUserLocalAgyFile(t, localAppData)
	cfg := Config{Agents: []Definition{
		{Name: "antigravity", Protocol: ProtocolACP, Command: "agy"},
		{Name: "codex", Command: "codex"},
	}}

	preferWindowsUserLocalAntigravity(&cfg, "linux", localAppData)
	if cfg.Agents[0].Command != "agy" {
		t.Fatalf("non-Windows command changed to %q", cfg.Agents[0].Command)
	}
	if cfg.Agents[1].Command != "codex" {
		t.Fatalf("unrelated agent command changed to %q", cfg.Agents[1].Command)
	}
}
