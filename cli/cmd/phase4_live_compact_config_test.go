package main

import (
	"testing"
)

func TestLiveCompactFirstForwardConfigAndExplicitFlags(t *testing.T) {
	writeConfig(t, `{"live_compact":{"first_forward":false,"first_forward_min_bytes":32768,"first_forward_min_savings":2048,"window_tokens":200000}}`)
	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	firstForward := true
	minBytes, minSavings, window := 0, 0, 0
	flags := startupFlags{
		LiveCompactFirstForward:           &firstForward,
		LiveCompactFirstForwardMinBytes:   &minBytes,
		LiveCompactFirstForwardMinSavings: &minSavings,
		LiveCompactWindowTokens:           &window,
	}
	if err := applyStartupConfig(cfg, map[string]bool{}, flags); err != nil {
		t.Fatal(err)
	}
	if firstForward || minBytes != 32768 || minSavings != 2048 || window != 200000 {
		t.Fatalf("config values not applied: first_forward=%v min_bytes=%d min_savings=%d window=%d",
			firstForward, minBytes, minSavings, window)
	}
	firstForward = true
	minBytes = 16384
	explicit := map[string]bool{
		"live-compact-first-forward":           true,
		"live-compact-first-forward-min-bytes": true,
	}
	if err := applyStartupConfig(cfg, explicit, flags); err != nil {
		t.Fatal(err)
	}
	if !firstForward || minBytes != 16384 {
		t.Fatalf("explicit flags must win: first_forward=%v min_bytes=%d", firstForward, minBytes)
	}
	if minSavings != 2048 {
		t.Fatalf("unset explicit flag must keep config value: min_savings=%d", minSavings)
	}
}

func TestLiveCompactHarnessCarriesFirstForwardAndWindow(t *testing.T) {
	cfg := startupConfig{LiveCompact: &startupLiveCompactConfig{
		Harness: map[string]startupLiveCompactHarnessConfig{
			"Codex": {
				FirstForward:           boolPtr(false),
				FirstForwardMinBytes:   intPtr(32768),
				FirstForwardMinSavings: intPtr(4096),
				WindowTokens:           intPtr(200000),
			},
		},
	}}
	got := liveCompactHarnessOverrides(cfg)["codex"]
	if got.FirstForward == nil || *got.FirstForward {
		t.Fatalf("first_forward = %v, want explicit false", got.FirstForward)
	}
	if got.FirstForwardMinBytes != 32768 || got.FirstForwardMinSavings != 4096 || got.WindowTokens != 200000 {
		t.Fatalf("override = %+v", got)
	}
}
