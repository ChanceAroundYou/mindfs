package agent

import "testing"

func TestDefaultConfigUsesAntigravityInsteadOfGemini(t *testing.T) {
	cfg := defaultConfig()

	def, ok := cfg.GetAgent("antigravity")
	if !ok {
		t.Fatal("default config is missing antigravity")
	}
	if def.Command != "agy" {
		t.Fatalf("antigravity command = %q, want agy", def.Command)
	}
	if def.Protocol != ProtocolACP {
		t.Fatalf("antigravity protocol = %q, want %q", def.Protocol, ProtocolACP)
	}
	if len(def.Args) != 1 || def.Args[0] != "acp" {
		t.Fatalf("antigravity args = %v, want [acp]", def.Args)
	}
	if _, ok := cfg.GetAgent("gemini"); ok {
		t.Fatal("default config still contains gemini")
	}
}
