package agent

import "testing"

func TestDefaultConfigUsesAntigravityInsteadOfGemini(t *testing.T) {
	cfg := defaultConfig()

	def, ok := cfg.GetAgent("antigravity")
	if !ok {
		t.Fatal("default config is missing antigravity")
	}
	if def.Command != "agy-acp" {
		t.Fatalf("antigravity command = %q, want agy-acp", def.Command)
	}
	if def.Protocol != ProtocolACP {
		t.Fatalf("antigravity protocol = %q, want %q", def.Protocol, ProtocolACP)
	}
	if len(def.Args) != 0 {
		t.Fatalf("antigravity args = %v, want none", def.Args)
	}
	if _, ok := cfg.GetAgent("gemini"); ok {
		t.Fatal("default config still contains gemini")
	}
}
