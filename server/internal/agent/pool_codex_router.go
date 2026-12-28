package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"mindfs/server/internal/agent/codex"
	"mindfs/server/internal/agent/proxy"
	"mindfs/server/internal/agent/types"
)

// Router never inherits the interactive profile. Only the selected Responses
// provider is used, and only the parent contacts it with the configured key.
func openCodexRouter(def Definition, in types.OpenSessionInput) (types.Session, error) {
	return openCodexRouterWithCompact(def, in, nil)
}

func openCodexRouterWithCompact(def Definition, in types.OpenSessionInput, compact *proxy.Server) (types.Session, error) {
	if in.AgentName != "codex" || len(def.Args) != 0 || in.CallerToken != "" || in.WorkerBoundary != nil || in.ForkPoint.AgentSessionID != "" || in.PlanMode {
		return nil, errors.New("incompatible Codex router launch options")
	}
	var cfg struct {
		Model     string `toml:"model"`
		Provider  string `toml:"model_provider"`
		Providers map[string]struct {
			BaseURL string `toml:"base_url"`
			EnvKey  string `toml:"env_key"`
			WireAPI string `toml:"wire_api"`
		} `toml:"model_providers"`
	}
	raw, err := os.ReadFile(codexConfigPath())
	if err != nil || toml.Unmarshal(raw, &cfg) != nil {
		return nil, errors.New("Codex router requires a readable provider configuration")
	}
	provider, ok := cfg.Providers[cfg.Provider]
	if !ok || provider.WireAPI != "responses" || provider.EnvKey == "" || !plainTOMLKey(provider.EnvKey) || strings.HasPrefix(strings.ToUpper(provider.EnvKey), "MINDFS_") {
		return nil, errors.New("Codex router requires a Responses provider with env_key")
	}
	key, ok := codexChildEnv(def)[provider.EnvKey]
	if !ok && provider.EnvKey != "LLMUX_API_KEY" {
		key = os.Getenv(provider.EnvKey)
	}
	if in.Model == "" || in.Model == "default" {
		in.Model = cfg.Model
	}
	return codex.NewRouterSession(def.Command, provider.BaseURL, key, in, compact)
}

// CheckCodexRouterReady verifies the same provider and adapter prerequisites
// used by a one-shot Router without starting a process or contacting a provider.
func (p *Pool) CheckCodexRouterReady(name string) error {
	if p == nil || name != "codex" {
		return errors.New("explicit codex adapter required")
	}
	var def Definition
	found := false
	for _, d := range p.Config().Agents {
		if d.Name != name {
			continue
		}
		if found {
			return errors.New("ambiguous codex adapter definition")
		}
		found, def = true, d
	}
	if !found || def.Protocol != ProtocolCodexSDK || strings.TrimSpace(def.Command) == "" {
		return errors.New("codex SDK adapter or command missing")
	}
	if _, err := exec.LookPath(def.Command); err != nil {
		return fmt.Errorf("codex executable unavailable: %w", err)
	}
	none := ""
	in := types.OpenSessionInput{
		AgentName: "codex", SessionKey: "read-capability-preflight", Model: "preflight",
		DeveloperInstructions: "preflight",
		Tools:                 []types.ToolSpec{{Name: "router_read_file", InputSchema: map[string]any{"type": "object"}, Handler: func(context.Context, json.RawMessage) (string, error) { return "", nil }}},
		ToolPolicy:            &types.ToolPolicy{DenyByDefault: true, BuiltinTools: &none, AllowedTools: []string{types.RouterToolPrefix + "router_read_file"}},
	}
	s, err := openCodexRouter(def, in)
	if err != nil {
		return err
	}
	return s.Close()
}
