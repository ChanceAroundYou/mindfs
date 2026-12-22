package claude

import (
	"testing"
)

func TestConfiguredDefaultModelResolvesProviderEnv(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("ANTHROPIC_DEFAULT_MODEL", "")

	cases := []struct {
		name    string
		baseEnv map[string]string
		want    string
	}{
		{name: "anthropic model wins", baseEnv: map[string]string{"ANTHROPIC_MODEL": "haiku"}, want: "haiku"},
		{name: "default model fallback", baseEnv: map[string]string{"ANTHROPIC_DEFAULT_MODEL": "sonnet"}, want: "sonnet"},
		{name: "strips long context suffix", baseEnv: map[string]string{"ANTHROPIC_DEFAULT_MODEL": "sonnet[1m]"}, want: "sonnet"},
		{name: "unset returns empty", baseEnv: nil, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := &session{baseEnv: tc.baseEnv}
			if got := sess.ConfiguredDefaultModel(); got != tc.want {
				t.Fatalf("ConfiguredDefaultModel() = %q, want %q", got, tc.want)
			}
		})
	}
}
