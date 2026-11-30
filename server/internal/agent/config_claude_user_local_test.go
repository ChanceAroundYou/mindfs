package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeUserLocalClaudeFile(t *testing.T, userProfile string) string {
	t.Helper()
	path := filepath.Join(userProfile, ".local", "bin", "claude.exe")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir user-local claude dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("fake claude"), 0o755); err != nil {
		t.Fatalf("write user-local claude: %v", err)
	}
	return path
}

func TestPreferWindowsUserLocalClaudeFindsInstallerBinary(t *testing.T) {
	userProfile := t.TempDir()
	installed := makeUserLocalClaudeFile(t, userProfile)
	cfg := Config{Agents: []Definition{{
		Name:     "claude",
		Protocol: ProtocolClaudeSDK,
		Command:  "claude",
	}}}

	preferWindowsUserLocalClaude(&cfg, "windows", userProfile)

	if got := cfg.Agents[0].Command; got != installed {
		t.Fatalf("claude command = %q, want installer path %q", got, installed)
	}
}

func TestPreferWindowsUserLocalClaudeKeepsExplicitCommand(t *testing.T) {
	userProfile := t.TempDir()
	makeUserLocalClaudeFile(t, userProfile)
	const custom = `D:\tools\claude.exe`
	cfg := Config{Agents: []Definition{{
		Name:     "claude",
		Protocol: ProtocolClaudeSDK,
		Command:  custom,
	}}}

	preferWindowsUserLocalClaude(&cfg, "windows", userProfile)

	if got := cfg.Agents[0].Command; got != custom {
		t.Fatalf("custom command = %q, want %q", got, custom)
	}
}

func TestPreferWindowsUserLocalClaudeLeavesBareCommandWhenMissing(t *testing.T) {
	cfg := Config{Agents: []Definition{{
		Name:     "claude",
		Protocol: ProtocolClaudeSDK,
		Command:  "claude",
	}}}

	preferWindowsUserLocalClaude(&cfg, "windows", t.TempDir())

	if got := cfg.Agents[0].Command; got != "claude" {
		t.Fatalf("missing installer binary changed command to %q", got)
	}
}

func TestPreferWindowsUserLocalClaudeIgnoresNonWindowsAndOtherAgents(t *testing.T) {
	userProfile := t.TempDir()
	makeUserLocalClaudeFile(t, userProfile)
	const customClaude = "claude"
	cfg := Config{Agents: []Definition{
		{Name: "claude", Protocol: ProtocolClaudeSDK, Command: customClaude},
		{Name: "codex", Protocol: ProtocolCodexSDK, Command: "codex"},
	}}

	preferWindowsUserLocalClaude(&cfg, "linux", userProfile)
	if got := cfg.Agents[0].Command; got != customClaude {
		t.Fatalf("non-Windows claude command changed to %q", got)
	}

	preferWindowsUserLocalClaude(&cfg, "windows", userProfile)
	if got := cfg.Agents[0].Command; got != installedClaudePath(userProfile) {
		t.Fatalf("claude command = %q, want %q", got, installedClaudePath(userProfile))
	}
	if got := cfg.Agents[1].Command; got != "codex" {
		t.Fatalf("codex command changed to %q", got)
	}
}

func TestLoadConfigMakesUserLocalClaudeDetectable(t *testing.T) {
	userProfile := t.TempDir()
	installed := makeUserLocalClaudeFile(t, userProfile)
	t.Setenv("USERPROFILE", userProfile)
	previousGOOS := agentRuntimeGOOS
	agentRuntimeGOOS = "windows"
	t.Cleanup(func() { agentRuntimeGOOS = previousGOOS })
	configPath := filepath.Join(t.TempDir(), "agents.json")
	payload := `{"agents":[{"name":"claude","protocol":"claude-sdk","command":"claude"}]}`
	if err := os.WriteFile(configPath, []byte(payload), 0o644); err != nil {
		t.Fatalf("write agents.json: %v", err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	def, ok := cfg.GetAgent("claude")
	if !ok {
		t.Fatal("claude missing from loaded config")
	}
	if def.Command != installed {
		t.Fatalf("loaded command = %q, want %q", def.Command, installed)
	}
	status := probeInstallStatus("claude", def, time.Now().UTC())
	if !status.Installed {
		t.Fatalf("claude still not installed after config resolution: %+v", status)
	}
}
