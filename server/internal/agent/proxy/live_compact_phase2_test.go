package proxy

import (
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestPhase2ProxyMessagesLedgerEstimateVsObserved(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens = 2000
	cfg.ColdRailTokens = 50000
	cfg.NetSavingsTokens = 8192
	cfg.BatchInterval = 10
	cfg.KeepRounds = 1
	cfg.MinBodyBytes = 1
	cfg.LargeBlockTokens = 100000
	s, token, sessionKey, upstream := startPhase1Messages(t, cfg, func(int) string {
		return phase1MessagesStream(100, 0, 4000)
	})

	small := distinctFoldBody(t, 2, 8001)
	postPhase1Messages(t, s, token, small)
	waitPhase1CacheKnown(t, s, token)
	if rows := s.SessionFoldUsage(sessionKey); len(rows) != 0 {
		t.Fatalf("below-threshold accumulation wrote %d rows", len(rows))
	}

	medium := distinctFoldBody(t, 10, 8001)
	postPhase1Messages(t, s, token, medium)
	rows := waitPhase1LedgerRows(t, s, sessionKey, 1)
	row := rows[0]
	if row.SelectionStrategy != fold.SelectionStrategyNetBenefit ||
		row.EstimatedRebuildSource != fold.RebuildSourceBlockDistribution {
		t.Fatalf("selection diagnostics = %+v", row)
	}
	if row.EstimatedRebuildTokens <= 0 || row.EstimatedRebuildTokens > 4000 {
		t.Fatalf("estimated rebuild = %d, want within the cached prefix", row.EstimatedRebuildTokens)
	}
	if row.EstimatedRebuildEarliestOffset != row.EarliestModifiedOffset {
		t.Fatalf("estimated earliest = %d, modified = %d", row.EstimatedRebuildEarliestOffset, row.EarliestModifiedOffset)
	}
	if row.EstimatedNetBenefitTokens != row.NewNetSavingsTokens-2*row.EstimatedRebuildTokens {
		t.Fatalf("net benefit = %d, new net = %d, rebuild = %d",
			row.EstimatedNetBenefitTokens, row.NewNetSavingsTokens, row.EstimatedRebuildTokens)
	}
	if row.ObservedRebuildTokens != 100 || row.ObservedRebuildSource != "response_usage" {
		t.Fatalf("observed rebuild = %d/%q", row.ObservedRebuildTokens, row.ObservedRebuildSource)
	}
	if got := strings.Count(string(upstream.last()), fold.PointerMarker); got == 0 {
		t.Fatal("Phase 2 selection forwarded no pointer")
	}
	summary := s.SessionContextSaving(sessionKey)
	if summary.EstimatedRebuildSamples != 1 || summary.ObservedRebuildSamples != 1 ||
		summary.TotalEstimatedRebuildTokens != row.EstimatedRebuildTokens ||
		summary.TotalObservedRebuildTokens != 100 {
		t.Fatalf("summary rebuild totals = %+v", summary)
	}
}

func TestPhase2ProxyMissingCacheAndUsageMarkers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stream   string
		observed int
		source   string
		samples  int
	}{
		{
			name:     "no-cache-data",
			stream:   phase1MessagesStream(5000, 0, 0),
			observed: 5000,
			source:   "response_usage",
			samples:  1,
		},
		{
			name:     "missing-usage",
			stream:   "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{}}\n\n",
			observed: -1,
			source:   "usage_missing",
			samples:  0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := foldTestConfig(t.TempDir())
			cfg.RailTokens = 1000
			cfg.ColdRailTokens = 50000
			cfg.NetSavingsTokens = 1
			cfg.BatchInterval = 1
			cfg.KeepRounds = 1
			cfg.MinFoldBytes = 1
			cfg.MinBodyBytes = 1
			cfg.LargeBlockTokens = 100000
			s, token, sessionKey, upstream := startPhase1Messages(t, cfg, func(int) string { return tc.stream })
			body := distinctFoldBody(t, 4, 8001)
			postPhase1Messages(t, s, token, body)
			if string(upstream.last()) != string(body) || len(s.SessionFoldUsage(sessionKey)) != 0 {
				t.Fatal("unobserved cache must defer ordinary rewrites")
			}
			// An oversized tool output still bypasses the hot-cache gate. Exercise
			// missing usage diagnostics on that independent emergency path.
			postPhase1Messages(t, s, token, distinctFoldBody(t, 2, 420001))
			rows := waitPhase1LedgerRows(t, s, sessionKey, 1)
			row := rows[0]
			if row.NewBlocks == 0 {
				t.Fatalf("expected a fold row: %+v", row)
			}
			if row.SelectionStrategy != fold.SelectionStrategyPhase1 ||
				row.PolicyReason != fold.PolicyLargeBlock || row.EstimatedRebuildSource != fold.RebuildSourceNonHot {
				t.Fatalf("fallback selection = %+v", row)
			}
			if row.EstimatedRebuildTokens != -1 || row.EstimatedRebuildEarliestOffset != -1 ||
				row.EstimatedNetBenefitTokens != -1 {
				t.Fatalf("missing estimate must be -1: %+v", row)
			}
			if row.ObservedRebuildTokens != tc.observed || row.ObservedRebuildSource != tc.source {
				t.Fatalf("observed = %d/%q, want %d/%q",
					row.ObservedRebuildTokens, row.ObservedRebuildSource, tc.observed, tc.source)
			}
			summary := s.SessionContextSaving(sessionKey)
			if summary.EstimatedRebuildSamples != 0 || summary.ObservedRebuildSamples != tc.samples {
				t.Fatalf("summary samples = %d/%d", summary.EstimatedRebuildSamples, summary.ObservedRebuildSamples)
			}
		})
	}
}

func TestPhase2ProxyResponsesWindowEmergencyKeepsPhase1(t *testing.T) {
	cfg := codexFoldConfig(t)
	cfg.RailTokens = 10_000_000
	cfg.NetSavingsTokens = 10_000_000
	cfg.BatchInterval = 10
	cfg.KeepRounds = 1
	cfg.MinFoldBytes = 1
	cfg.LargeBlockTokens = 1_000_000
	cfg.ColdRailTokens = 500000
	cfg.MinBodyBytes = 1
	s, _ := newCodexRoute(t, cfg, codexStreamWithUsage(250000, 100000, 10))
	body := codexTestBody()
	postCodexThread(t, s, "session-id", "thread-1", body)
	if actual, _ := waitCalibration(t, s, threadStateKey("thread-1")); actual != 250000 {
		t.Fatalf("calibration = %d", actual)
	}
	postCodexThread(t, s, "session-id", "thread-1", body)
	rows := waitPhase1LedgerRows(t, s, "codex-mindfs-session-key", 1)
	row := rows[len(rows)-1]
	if row.NewBlocks == 0 || row.PolicyReason != fold.PolicyWindowEmergency {
		t.Fatalf("window emergency row = %+v", row)
	}
	if row.SelectionStrategy != fold.SelectionStrategyPhase1 ||
		row.EstimatedRebuildSource != fold.RebuildSourceNonHot {
		t.Fatalf("window emergency selection = %+v", row)
	}
	if row.EstimatedRebuildTokens != -1 || row.EstimatedNetBenefitTokens != -1 {
		t.Fatalf("non-hot estimate must be -1: %+v", row)
	}
	if row.ObservedRebuildTokens != row.RewriteTokens || row.ObservedRebuildSource != "response_usage" {
		t.Fatalf("observed rebuild = %d/%q, rewrite=%d",
			row.ObservedRebuildTokens, row.ObservedRebuildSource, row.RewriteTokens)
	}
}
