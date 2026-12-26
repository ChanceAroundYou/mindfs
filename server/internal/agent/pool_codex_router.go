package agent

import (
	"errors"
	"os"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"mindfs/server/internal/agent/codex"
	"mindfs/server/internal/agent/types"
)

// Router never inherits the interactive profile. Only the selected Responses
// provider is used, and only the parent contacts it with the configured key.
func openCodexRouter(def Definition, in types.OpenSessionInput) (types.Session, error) {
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
	return codex.NewRouterSession(def.Command, provider.BaseURL, key, in)
}
