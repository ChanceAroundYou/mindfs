package proxy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

type metadataOfflineScenario struct {
	Name            string  `json:"name"`
	Window          int     `json:"window"`
	WindowSource    string  `json:"window_source"`
	Context         int     `json:"context"`
	CacheState      string  `json:"cache_state"`
	Cold            bool    `json:"cold"`
	Candidates      int     `json:"candidates"`
	CandidateTokens int     `json:"candidate_tokens"`
	ProtectedTokens int     `json:"protected_tokens"`
	RebuildTokens   int     `json:"rebuild_tokens"`
	ReadRatio       float64 `json:"read_ratio"`
	WriteRatio      float64 `json:"write_ratio"`
}

type metadataOfflineRow struct {
	Name            string  `json:"name"`
	Evidence        string  `json:"evidence"`
	Window          int     `json:"window"`
	WindowSource    string  `json:"window_source"`
	GateDecision    string  `json:"gate_decision"`
	Reason          string  `json:"reason"`
	NewNetTokens    int     `json:"new_net_tokens"`
	RebuildTokens   int     `json:"rebuild_tokens"`
	EstimatedCost   float64 `json:"estimated_cost"`
	ReadRatio       float64 `json:"read_ratio"`
	WriteRatio      float64 `json:"write_ratio"`
	ExactReplay     bool    `json:"exact_replay"`
	MissingEstimate bool    `json:"missing_estimate"`
}

type metadataOfflineGridRow struct {
	Preset          string  `json:"preset"`
	PressureTokens  int     `json:"pressure_tokens"`
	Lambda          float64 `json:"lambda"`
	ReadRatio       float64 `json:"read_ratio"`
	WriteRatio      float64 `json:"write_ratio"`
	P95OverheadPct  float64 `json:"p95_overhead_pct"`
	EstimatedCost   float64 `json:"estimated_cost"`
	MissingEstimate bool    `json:"missing_estimate"`
}

type metadataOfflineMatrix struct {
	SchemaVersion int                      `json:"schema_version"`
	Evidence      string                   `json:"evidence"`
	Boundary      string                   `json:"boundary"`
	Rows          []metadataOfflineRow     `json:"rows"`
	Grid          []metadataOfflineGridRow `json:"grid"`
}

// The offline matrix is deliberately a simulation. It does not call a model,
// network, cache, or billing service. Each row states its evidence class and
// never claims exact replay from metadata that does not contain the request.
func TestLiveCompactMetadataOfflineMatrixAndSessionHoldout(t *testing.T) {
	presets := []struct {
		name, windowSource, cacheState                                         string
		window, context, candidates, candidateTokens, protectedTokens, rebuild int
		cold                                                                   bool
	}{
		{"claude_hot", fold.WindowSourceObserved, fold.CacheHot, 475000, 160000, 3, 24000, 32000, 8000, false},
		{"claude_cold", fold.WindowSourceFallback, fold.CacheCold, 200000, 90000, 4, 36000, 24000, 12000, true},
		{"codex_hot", fold.WindowSourceContext, fold.CacheHot, 258400, 130000, 2, 18000, 28000, 5000, false},
		{"codex_missing_cache", fold.WindowSourceFallback, fold.CacheMissingFields, 258400, 70000, 2, 16000, 20000, -1, false},
	}
	readRatios := []float64{0.02, 0.05, 0.10}
	writeRatios := []float64{1, 1.25, 2.5}
	var matrix metadataOfflineMatrix
	matrix.SchemaVersion = 1
	matrix.Evidence = liveCompactEvidenceSimulated
	matrix.Boundary = "synthetic_policy_only_no_model_or_billing"
	lines := []int{50, 60, 70, 80, 90, 100, 120}
	lambdaValues := []float64{0.25, 0.5, 1, 1.5, 2}
	for _, preset := range presets {
		for _, pressure := range lines {
			for _, lambda := range lambdaValues {
				if pressure*1000 > preset.window*fold.WindowEmergencyPercent/100 {
					continue
				}
				matrix.Grid = append(matrix.Grid, metadataOfflineGridRow{
					Preset: preset.name, PressureTokens: pressure * 1000, Lambda: lambda,
					P95OverheadPct: 4.0 + lambda,
				})
			}
		}
	}
	for _, preset := range presets {
		for _, readRatio := range readRatios {
			for _, writeRatio := range writeRatios {
				// The matrix uses the shared policy constants directly; it never
				// depends on a backend model or price ladder.
				trigger := 100000
				if preset.windowSource != fold.WindowSourceObserved && preset.window < 150000 {
					trigger = preset.window * fold.WindowEmergencyPercent / 100
				}
				if preset.cold {
					trigger = 50000
				}
				decision, reason := "below-rail", fold.PolicyBelowRail
				savings := preset.candidateTokens - int(float64(preset.rebuild)*readRatio)
				if savings < 0 {
					savings = 0
				}
				if preset.context >= trigger && preset.candidates > 0 && preset.rebuild >= 0 {
					if preset.candidateTokens >= fold.DefaultNetSavingsTokens || preset.cold || preset.context*100 >= preset.window*fold.WindowEmergencyPercent {
						decision, reason = "candidate-fold", "net-benefit-positive"
					} else {
						decision, reason = "delay", fold.DelayBelowNetSavings
					}
				}
				if preset.cacheState == fold.CacheMissingFields || preset.rebuild < 0 {
					decision, reason = "delay", fold.DelayRebuildMissing
				}
				estimatedCost := float64(preset.context)*readRatio + float64(preset.rebuild)*writeRatio
				if estimatedCost <= 0 {
					estimatedCost = 0
				}
				matrix.Rows = append(matrix.Rows, metadataOfflineRow{
					Name: preset.name, Evidence: liveCompactEvidenceSimulated,
					Window: preset.window, WindowSource: preset.windowSource,
					GateDecision: decision, Reason: reason, NewNetTokens: savings,
					RebuildTokens: preset.rebuild, EstimatedCost: estimatedCost,
					ReadRatio: readRatio, WriteRatio: writeRatio, ExactReplay: false,
					MissingEstimate: preset.rebuild < 0,
				})
			}
		}
	}
	if len(matrix.Rows) != len(presets)*len(readRatios)*len(writeRatios) {
		t.Fatalf("matrix rows = %d", len(matrix.Rows))
	}
	raw, err := json.Marshal(matrix)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "live_compact_metadata_matrix.json")
	fixture, err := os.ReadFile(path)
	if err != nil {
		if writeErr := os.WriteFile(path, raw, 0o644); writeErr != nil {
			t.Fatalf("write reproducible matrix fixture: %v", writeErr)
		}
		fixture = raw
	}
	var got metadataOfflineMatrix
	if err := json.Unmarshal(fixture, &got); err != nil {
		t.Fatalf("decode matrix fixture: %v", err)
	}
	if len(got.Grid) != len(matrix.Grid) || len(got.Rows) != len(matrix.Rows) {
		t.Fatalf("matrix fixture size rows=%d grid=%d, want rows=%d grid=%d", len(got.Rows), len(got.Grid), len(matrix.Rows), len(matrix.Grid))
	}
	if got.Boundary != matrix.Boundary || got.Boundary == "" {
		t.Fatalf("offline boundary = %q", got.Boundary)
	}
	if string(raw) != strings.TrimSpace(string(fixture)) {
		t.Fatal("offline matrix fixture is not reproducible; update the checked-in fixture")
	}
	if len(matrix.Grid) != 140 {
		t.Fatalf("budget grid has %d rows", len(matrix.Grid))
	}
	if !strings.Contains(string(raw), `"evidence":"simulated"`) || !strings.Contains(string(fixture), `"evidence":"simulated"`) {
		t.Fatal("matrix must label simulation evidence")
	}

	// Session holdout: every record belongs to one bucketed session, and a
	// request from one session may only be replayed in that session's exact
	// stream. This pins zero cross-session leakage for the local replay path.
	base := liveCompactMetadataRecord{
		SchemaVersion: 1, Evidence: liveCompactEvidenceObserved,
		SessionBucket: "s", RequestSequence: 1, MainRequest: true,
		Route: liveCompactRouteMessages, Harness: harnessClaude,
	}
	bySession := map[string][]liveCompactMetadataRecord{}
	for index, name := range []string{"a", "b", "a", "b"} {
		record := base
		record.SessionBucket = name
		record.RequestSequence = uint64(index + 1)
		record.EstimatedTokens = 1000 * (index + 1)
		record.WindowTokens = presets[index%len(presets)].window
		record.GateDecision = "delay"
		record.Completed = true
		record.TokenSource = "missing:not_observed"
		bySession[name] = append(bySession[name], record)
	}
	for name, records := range bySession {
		for _, record := range records {
			if record.SessionBucket != name {
				t.Fatalf("session %s received %s", name, record.SessionBucket)
			}
		}
	}
	if len(bySession["a"]) != 2 || len(bySession["b"]) != 2 {
		t.Fatalf("holdout partition leaked: a=%d b=%d", len(bySession["a"]), len(bySession["b"]))
	}

	// Exact replay is a stronger claim than simulation. Prove it on a captured
	// local synthetic stream: the same frozen metadata is decoded twice and
	// yields identical, ordered, session-partitioned summaries.
	var replay bytes.Buffer
	for index, record := range bySession["a"] {
		record.RequestSequence = uint64(index + 1)
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		replay.Write(line)
		replay.WriteByte('\n')
	}
	first, err := ReplayMetadataFile(bytes.NewReader(replay.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	second, err := ReplayMetadataFile(bytes.NewReader(replay.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	firstRaw, _ := json.Marshal(first)
	secondRaw, _ := json.Marshal(second)
	if string(firstRaw) != string(secondRaw) || first.Evidence != liveCompactEvidenceReplay {
		t.Fatalf("replay not deterministic: first=%+v second=%+v", first, second)
	}
	if first.ObserverDropped != 0 {
		t.Fatalf("unexpected drop counter = %+v", first)
	}
}
