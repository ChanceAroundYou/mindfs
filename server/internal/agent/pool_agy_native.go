package agent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func shellQuote(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func agyNativeCommand(command string, args []string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	return (base == "agy" || base == "agy.exe") && len(args) > 0 && args[0] == "acp"
}

func removeAGYHookDir(dir string) {
	if dir == "" {
		return
	}
	hooks := filepath.Join(dir, ".agents")
	_ = os.Remove(filepath.Join(hooks, "hooks.json"))
	_ = os.Remove(hooks)
	_ = os.Remove(dir)
}

func agyNativeEligible(env map[string]string, args []string) bool {
	for _, key := range []string{"AGY_LLM_GATEWAY_URL", "AGY_LLM_GATEWAY_PROXY_URL"} {
		value, ok := env[key]
		if !ok {
			value = os.Getenv(key)
		}
		if strings.TrimSpace(value) != "" {
			return false
		}
	}
	for i, arg := range args {
		if arg == "--sandbox" || strings.HasPrefix(arg, "--sandbox=") || arg == "--include-default-customizations=false" || (arg == "--include-default-customizations" && i+1 < len(args) && args[i+1] == "false") {
			return false
		}
	}
	return true
}

func (p *Pool) agyNativeHookDir(cli string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.agyHookDir != "" {
		return p.agyHookDir, nil
	}
	dir, err := os.MkdirTemp("", "mindfs-agy-hooks-")
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok {
			removeAGYHookDir(dir)
		}
	}()
	hookDir := filepath.Join(dir, ".agents")
	if err = os.Mkdir(hookDir, 0700); err != nil {
		return "", err
	}
	hook := map[string]any{"type": "command", "command": shellQuote(cli) + " --internal-agy-compact", "timeout": 5}
	postTool := map[string]any{"matcher": "run_command", "hooks": []any{hook}}
	body, err := json.Marshal(map[string]any{"mindfs-live-compact": map[string]any{"PostToolUse": []any{postTool}}})
	if err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(hookDir, "hooks.json"), body, 0600); err != nil {
		return "", err
	}
	p.agyHookDir = dir
	ok = true
	return dir, nil
}

// prepareAGYNative is called while the agent runtime lock is held.
func (p *Pool) prepareAGYNative(agentName, sessionKey string, env map[string]string, args []string, dedicated bool) (map[string]string, []string) {
	if p.compactProxy == nil {
		return env, args
	}
	if !dedicated && p.antigravityProcessRunning(agentName) {
		p.mu.Lock()
		token := p.antigravityProxyBindings[agentName]
		if token != "" {
			p.pendingProxyTokens[sessionKey] = token
		}
		p.mu.Unlock()
		return env, args
	}
	if !p.compactProxy.AGYNativeEnabled() {
		return env, args
	}
	if !agyNativeEligible(env, args) {
		return env, args
	}
	p.mu.Lock()
	cli := strings.TrimSpace(p.managedEnv["MINDFS_CLI"])
	p.mu.Unlock()
	if cli == "" {
		var err error
		cli, err = os.Executable()
		if err != nil {
			return env, args
		}
	}
	dir, err := p.agyNativeHookDir(cli)
	if err != nil {
		return env, args
	}
	raw := make([]byte, 16)
	if _, err = rand.Read(raw); err != nil {
		return env, args
	}
	token := hex.EncodeToString(raw)
	p.compactProxy.RegisterAGYNative(token)
	p.mu.Lock()
	if p.pendingProxyTokens == nil {
		p.pendingProxyTokens = make(map[string]string)
	}
	p.pendingProxyTokens[sessionKey] = token
	stale := ""
	if !dedicated {
		if p.antigravityProxyBindings == nil {
			p.antigravityProxyBindings = make(map[string]string)
		}
		stale = p.antigravityProxyBindings[agentName]
		p.antigravityProxyBindings[agentName] = token
	}
	p.mu.Unlock()
	if stale != "" {
		p.compactProxy.UnregisterSession(stale)
	}
	out := cloneEnv(env)
	if out == nil {
		out = map[string]string{}
	}
	out["MINDFS_AGY_COMPACT_PORT"] = fmt.Sprint(p.compactProxy.Port())
	out["MINDFS_AGY_COMPACT_TOKEN"] = token
	return out, append(args, "--add-dir", dir)
}

func (p *Pool) cleanupFailedAGY(agentName, sessionKey string, dedicated bool) {
	if p.compactProxy == nil {
		return
	}
	p.mu.Lock()
	token := p.pendingProxyTokens[sessionKey]
	delete(p.pendingProxyTokens, sessionKey)
	keep := !dedicated && p.antigravityProxyBindings[agentName] == token && p.antigravityProcessRunning(agentName)
	if !keep && p.antigravityProxyBindings[agentName] == token {
		delete(p.antigravityProxyBindings, agentName)
	}
	p.mu.Unlock()
	if token != "" && !keep {
		p.compactProxy.UnregisterSession(token)
	}
}
