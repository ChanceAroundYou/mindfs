package codexsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

// replaceLegacySessionHook changes only the known retired synchronizer; other hooks
// and their ordering remain intact.
func replaceLegacySessionHook(settings map[string]any, command string) bool {
	hooks, ok := settings["hooks"].(map[string]any)
	if !ok {
		return false
	}
	sessions, ok := hooks["SessionStart"].([]any)
	if !ok {
		return false
	}
	changed := false
	for _, item := range sessions {
		group, ok := item.(map[string]any)
		if !ok {
			continue
		}
		commands, ok := group["hooks"].([]any)
		if !ok {
			continue
		}
		for _, entry := range commands {
			hook, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			text, ok := hook["command"].(string)
			if !ok || !strings.Contains(text, "skills-session-start.py") {
				continue
			}
			hook["command"] = command
			changed = true
		}
	}
	return changed
}

func managedHookCommand(_ Paths) string { return "mindfs agents-config-sync --session-context" }

// ManagedSessionContext preserves the old SessionStart instruction injection.
func ManagedSessionContext(p Paths) ([]byte, error) {
	path := filepath.Join(p.AgentsRoot, "skills", "using-superpowers", "SKILL.md")
	content, err := os.ReadFile(path)
	text := "Shared skill instructions (using-superpowers):\n" + strings.TrimSpace(string(content))
	if os.IsNotExist(err) {
		text = "Shared skill entry point is missing: " + path
	} else if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "SessionStart", "additionalContext": text}})
}

// ApplyManagedAdapters refreshes local discovery entries from the imported source.
func ApplyManagedAdapters(p Paths) error {
	if p.AgentsRoot == "" {
		return fmt.Errorf("managed adapter: missing agents root")
	}
	return applyManagedLayout(p)
}
