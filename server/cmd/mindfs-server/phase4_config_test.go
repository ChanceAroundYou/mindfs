package main

import (
	"encoding/json"
	"testing"
)

func TestLiveCompactFirstForwardConfigOnServer(t *testing.T) {
	raw := []byte(`{"live_compact":{"window_tokens":200000,"first_forward":false,"first_forward_min_bytes":32768,"first_forward_min_savings":2048,"harness":{"codex":{"window_tokens":200000,"first_forward":true,"first_forward_min_bytes":16384,"first_forward_min_savings":1024}}}}`)
	var cfg startupConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	ff := true
	minBytes, minSavings, window := 0, 0, 0
	flags := startupFlags{
		LiveCompactFirstForward:           &ff,
		LiveCompactFirstForwardMinBytes:   &minBytes,
		LiveCompactFirstForwardMinSavings: &minSavings,
		LiveCompactWindowTokens:           &window,
	}
	if err := applyStartupConfig(cfg, map[string]bool{}, flags); err != nil {
		t.Fatal(err)
	}
	if ff || minBytes != 32768 || minSavings != 2048 || window != 200000 {
		t.Fatalf("server config not applied: ff=%v bytes=%d savings=%d window=%d", ff, minBytes, minSavings, window)
	}
	ff, minBytes = true, 16384
	if err := applyStartupConfig(cfg, map[string]bool{
		"live-compact-first-forward": true, "live-compact-first-forward-min-bytes": true,
	}, flags); err != nil {
		t.Fatal(err)
	}
	if !ff || minBytes != 16384 || minSavings != 2048 {
		t.Fatalf("explicit server flags must win: ff=%v bytes=%d savings=%d", ff, minBytes, minSavings)
	}
	codex := liveCompactHarnessOverrides(&cfg)["codex"]
	if codex.FirstForward == nil || !*codex.FirstForward || codex.FirstForwardMinBytes != 16384 ||
		codex.FirstForwardMinSavings != 1024 || codex.WindowTokens != 200000 {
		t.Fatalf("codex harness override = %+v", codex)
	}
}
