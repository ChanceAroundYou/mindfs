package fold

import (
	"testing"
	"time"
)

// TestOfflinePhase2Comparison is a deterministic offline replay, not a
// production measurement. It feeds the same synthetic transcript and the same
// synthetic cache observations to Phase 1 (forced through phase1Selection) and
// Phase 2, so the numbers below compare the selection algorithms only. Run with
//
//	go test ./server/internal/agent/fold -run TestOfflinePhase2Comparison -v
func TestOfflinePhase2Comparison(t *testing.T) {
	const requests = 120
	workload := make([]int, 0, requests)
	for i := 0; i < requests; i++ {
		size := 5000 + (i*173)%4000
		if i%17 == 16 {
			size = 30000
		}
		workload = append(workload, size)
	}
	base := Config{
		Mode:             ModeOn,
		RailTokens:       100000,
		ColdRailTokens:   60000,
		KeepRounds:       3,
		KeepTailTokens:   20000,
		MinBlockTokens:   10,
		LargeBlockTokens: 32000,
		MinFoldBytes:     4096,
		MaxFoldBytes:     262144,
		CacheTTLSeconds:  300,
		NetSavingsTokens: DefaultNetSavingsTokens,
		BatchInterval:    DefaultBatchInterval,
	}.Normalized()

	type metrics struct {
		FoldEvents           int
		NewBlocks            int
		NewNetTokens         int
		EstimatedRebuild     int
		EstimatedSamples     int
		EstimatedNetBenefit  int
		AppliedRebuild       int
		AppliedRebuildCount  int
		AppliedNetBenefit    int
		ContextPeak          int
		FinalContext         int
		DeferredRequests     int
		SelectionMicros      int64
		SelectionNanos       int64
		SelectionEvaluations int
		NetBenefitEvents     int
	}
	run := func(cfg Config) metrics {
		engine := NewEngine(cfg, &fakeAdapter{},
			NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
		session := &Session{Commits: NewCommits(), Batch: NewBatchState(0, false)}
		items := []string{"IMAGE" + phase1Item('i', 420000)}
		var m metrics
		lastRawEstimate := 0
		now := time.Unix(1700000000, 0)
		for _, size := range workload {
			now = now.Add(time.Second)
			items = append(items, phase1Item(byte('a'+len(items)%26), size))
			body := phase1Body(items...)
			rawEstimate := EstimateByteTokens(body)
			cacheBefore := &Session{
				LastContext:       session.LastContext,
				LastCacheRead:     session.LastCacheRead,
				LastCacheCreation: session.LastCacheCreation,
				CacheUnknown:      session.CacheUnknown,
			}
			out, err := engine.Fold(Request{
				Body:         body,
				Session:      session,
				Now:          now,
				FoldAllowed:  true,
				LastEstimate: lastRawEstimate,
			})
			if err != nil {
				t.Fatal(err)
			}
			lastRawEstimate = rawEstimate
			session.LastUsageAt = now
			session.NoReadStreak = 0
			session.CacheUnknown = false
			context := EstimateByteTokens(out.Body)
			// Synthetic cache observation: 75% cached read + 10% cache write.
			// It is replayed identically into both arms.
			session.LastContext = context
			session.LastCacheRead = context * 3 / 4
			session.LastCacheCreation = context / 10

			m.SelectionMicros += out.SelectionMicros
			m.SelectionNanos += out.SelectionNanos
			m.SelectionEvaluations += out.SelectionEvaluations
			if out.EstimatedRebuildTokens >= 0 {
				m.EstimatedRebuild += out.EstimatedRebuildTokens
				m.EstimatedSamples++
				m.EstimatedNetBenefit += out.EstimatedNetBenefitTokens
			}
			if out.SelectionStrategy == SelectionStrategyNetBenefit {
				m.NetBenefitEvents++
			}
			if out.NewBlocks > 0 {
				m.FoldEvents++
				m.NewBlocks += out.NewBlocks
				m.NewNetTokens += out.NewNetTokens
				if rebuild, _, ok := estimateRebuildTokens(len(body), out.NewEarliestModified, cacheBefore); ok {
					m.AppliedRebuild += rebuild
					m.AppliedRebuildCount++
					m.AppliedNetBenefit += out.NewNetTokens - rebuild
				}
			}
			if out.Verdict.Reason == GateBatchPending {
				m.DeferredRequests++
			}
			if context > m.ContextPeak {
				m.ContextPeak = context
			}
			m.FinalContext = context
		}
		return m
	}

	phase1Cfg := base
	phase1Cfg.phase1Selection = true
	p1 := run(phase1Cfg)
	p2 := run(base)
	if p2.FoldEvents == 0 || p2.NewNetTokens <= 0 {
		t.Fatalf("Phase 2 never folded in simulation: %+v", p2)
	}
	if p2.NetBenefitEvents == 0 || p1.NetBenefitEvents != 0 {
		t.Fatalf("selection strategy split p1=%d p2=%d", p1.NetBenefitEvents, p2.NetBenefitEvents)
	}
	if p1.AppliedRebuildCount == 0 || p2.AppliedRebuildCount == 0 {
		t.Fatalf("missing replay rebuild samples p1=%d p2=%d", p1.AppliedRebuildCount, p2.AppliedRebuildCount)
	}
	if p2.AppliedNetBenefit <= p1.AppliedNetBenefit || p2.AppliedRebuild >= p1.AppliedRebuild {
		t.Fatalf("Phase 2 did not improve estimated net benefit: p1=%+v p2=%+v", p1, p2)
	}
	t.Logf("OFFLINE SIMULATION (synthetic deterministic replay; NOT production measurement):")
	t.Logf("  phase1: fold_events=%d (%.1f%% of %d), new_blocks=%d, net_savings=%d, rebuild_estimate_samples=%d, rebuild_estimate_sum=%d, applied_rebuild_replay=%d/%d, net_benefit_replay=%d, context_peak=%d, final_context=%d, deferred=%d, selection_evals=%d, selection_nanos=%d",
		p1.FoldEvents, float64(p1.FoldEvents)/requests*100, requests, p1.NewBlocks, p1.NewNetTokens,
		p1.EstimatedSamples, p1.EstimatedRebuild, p1.AppliedRebuild, p1.AppliedRebuildCount,
		p1.AppliedNetBenefit, p1.ContextPeak, p1.FinalContext,
		p1.DeferredRequests, p1.SelectionEvaluations, p1.SelectionNanos)
	t.Logf("  phase2: fold_events=%d (%.1f%% of %d), new_blocks=%d, net_savings=%d, rebuild_estimate_samples=%d, rebuild_estimate_sum=%d, estimated_net_benefit_sum=%d, applied_rebuild_replay=%d/%d, net_benefit_replay=%d, context_peak=%d, final_context=%d, deferred=%d, selection_evals=%d, selection_nanos=%d",
		p2.FoldEvents, float64(p2.FoldEvents)/requests*100, requests, p2.NewBlocks, p2.NewNetTokens,
		p2.EstimatedSamples, p2.EstimatedRebuild, p2.EstimatedNetBenefit,
		p2.AppliedRebuild, p2.AppliedRebuildCount, p2.AppliedNetBenefit,
		p2.ContextPeak, p2.FinalContext, p2.DeferredRequests, p2.SelectionEvaluations, p2.SelectionNanos)
}
