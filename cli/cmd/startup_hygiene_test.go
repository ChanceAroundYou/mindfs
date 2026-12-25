package main

import (
	"encoding/json"
	"testing"
)

// session_hygiene 只在 config.json：新键落到 StartOptions 上，harness 段逐字段覆盖。
func TestSessionHygieneConfigFromFile(t *testing.T) {
	var cfg startupConfig
	raw := []byte(`{"session_hygiene":{"enabled":true,"active_hours":2.5,"context_percent":65,"over_line_turns":4,"idle_gap_minutes":45,"harness":{"codex":{"context_percent":85,"over_line_turns":2}}}}`)
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	opts := sessionHygieneOptions(cfg)
	if opts.ActiveSeconds != 9000 || opts.ContextPercent != 65 || opts.IdleGapSeconds != 2700 {
		t.Fatalf("global section not applied: %+v", opts)
	}
	codex, ok := opts.Harnesses["codex"]
	if !ok {
		t.Fatalf("codex override missing: %+v", opts.Harnesses)
	}
	if codex.ContextPercent != 85 {
		t.Fatalf("codex override = %+v", codex)
	}
}

// 旧键仍可解析，不再产生提前压缩策略。
func TestSessionHygieneDeprecatedKeys(t *testing.T) {
	var cfg startupConfig
	raw := []byte(`{"session_hygiene":{"hint_turns":5,"context_tokens":140000,"harness":{"codex":{"hint_turns":2,"context_tokens":180000}}}}`)
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	opts := sessionHygieneOptions(cfg)
	if opts.ContextPercent != 0 {
		t.Fatalf("legacy context_tokens must not be reinterpreted as a percent: %d", opts.ContextPercent)
	}
	if codex := opts.Harnesses["codex"]; codex.ContextPercent != 0 {
		t.Fatalf("harness legacy keys = %+v", codex)
	}

}
