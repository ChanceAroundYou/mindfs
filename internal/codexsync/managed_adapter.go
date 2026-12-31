package codexsync

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// DiscoveryDirs returns the user-scoped skill roots in harness precedence order.
func DiscoveryDirs(harness string) []string {
	home, _ := os.UserHomeDir()
	envHome := func(key, fallback string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return filepath.Join(home, fallback)
	}
	agents := filepath.Join(home, ".agents")
	managed := agents
	if paths, err := ResolvePaths(); err == nil && paths.AgentsRoot != "" {
		managed = paths.AgentsRoot
	}
	switch strings.ToLower(harness) {
	case "codex":
		return []string{filepath.Join(envHome("CODEX_HOME", ".codex"), "skills"), filepath.Join(agents, "skills")}
	case "claude":
		return []string{filepath.Join(envHome("CLAUDE_CONFIG_DIR", ".claude"), "skills")}
	case "dsh":
		return []string{filepath.Join(managed, ".render", "dsh"), filepath.Join(envHome("DSH_HOME", ".dsh"), "skills"), filepath.Join(agents, "skills")}
	case "hermes":
		h := envHome("HERMES_HOME", ".hermes")
		return []string{filepath.Join(h, "skills"), filepath.Join(h, "agents-skills")}
	case "ekko":
		return []string{filepath.Join(managed, ".render", "hermes"), filepath.Join(managed, "skills")}
	}
	return nil
}

// removeLegacySessionHook retires only the shared link synchronizer.
// Managed adapters reconcile links when source files change.
func removeLegacySessionHook(settings map[string]any) {
	hooks, _ := settings["hooks"].(map[string]any)
	sessions, _ := hooks["SessionStart"].([]any)
	if len(sessions) == 0 {
		return
	}
	kept := slices.DeleteFunc(sessions, func(item any) bool {
		group, _ := item.(map[string]any)
		commands, _ := group["hooks"].([]any)
		n := len(commands)
		commands = slices.DeleteFunc(commands, func(entry any) bool {
			hook, _ := entry.(map[string]any)
			text, _ := hook["command"].(string)
			switch strings.TrimSpace(text) {
			case `python3 "$HOME/.agents/scripts/skills-session-start.py" codex`, "python3 ~/.agents/scripts/skills-session-start.py codex", "python3 ~/.agents/scripts/skills-session-start.py claude", "mindfs agents-config-sync --session-context":
				return true
			}
			return false
		})
		if len(commands) == n {
			return false
		}
		group["hooks"] = commands
		return len(commands) == 0
	})
	if len(kept) == 0 {
		delete(hooks, "SessionStart")
	} else {
		hooks["SessionStart"] = kept
	}
}

// ApplyManagedAdapters refreshes local discovery entries from the imported source.
func ApplyManagedAdapters(p Paths) error {
	if p.AgentsRoot == "" {
		return fmt.Errorf("managed adapter: missing agents root")
	}
	return applyManagedLayout(p)
}
