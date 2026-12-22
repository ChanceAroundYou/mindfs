package fold

import (
	"testing"
	"time"
)

// TestOfflinePolicyComparison is a deterministic offline simulation, not a
// measurement of production traffic. It replays the same synthetic 240-request
// Messages-like transcript through the fold kernel twice: once with the old
// immediate-fold thresholds (net=1, interval=1), once with the Phase 1 policy
// defaults (net=8192, interval=10, rail 100k, fallback tail 20k). Run with
//
//	go test ./server/internal/agent/fold -run TestOfflinePolicyComparison -v
func TestOfflinePolicyComparison(t *testing.T) {
	const requests = 120
	workload := func() []int {
		sizes := make([]int, 0, requests)
		for i := 0; i < requests; i++ {
			size := 5000 + (i*173)%4000 // small blocks: 1.25k-2.25k est tokens
			if i%17 == 16 {
				size = 30000 // occasional medium block, still not LargeBlockTokens
			}
			sizes = append(sizes, size)
		}
		return sizes
	}()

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
		NetSavingsTokens: 1,
		BatchInterval:    1,
	}.Normalized()
	newPolicy := base
	newPolicy.NetSavingsTokens = DefaultNetSavingsTokens
	newPolicy.BatchInterval = DefaultBatchInterval

	type metrics struct {
		Requests         int
		FoldEvents       int
		NewBlocks        int
		SmallFoldEvents  int
		DeferredRequests int
		NewNetTokens     int
		RawNewTokens     int
		ContextPeak      int
		FinalContext     int
	}
	run := func(cfg Config) metrics {
		dir := t.TempDir()
		engine := NewEngine(cfg, &fakeAdapter{},
			NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
		session := &Session{Commits: NewCommits(), Batch: NewBatchState(0, false)}
		var m metrics
		// A persistent non-foldable part of the transcript (e.g. user messages
		// and reasoning). It keeps the folded context near the rail so small
		// new candidates reappear request by request, like real sessions.
		items := []string{"IMAGE" + phase1Item('i', 420000)}
		lastRawEstimate := 0
		now := time.Unix(1700000000, 0)
		for i, size := range workload {
			now = now.Add(time.Second)
			items = append(items, phase1Item(byte('a'+i%26), size))
			body := phase1Body(items...)
			rawEstimate := EstimateByteTokens(body)
			out, err := engine.Fold(Request{
				Body:         body,
				Session:      session,
				Now:          now,
				FoldAllowed:  true,
				LastEstimate: lastRawEstimate,
			})
			if err != nil {
				t.Fatalf("request %d: %v", i, err)
			}
			lastRawEstimate = rawEstimate
			session.LastUsageAt = now
			session.NoReadStreak = 0
			session.CacheUnknown = false
			session.LastContext = EstimateByteTokens(out.Body)
			m.Requests++
			m.NewNetTokens += out.NewNetTokens
			m.RawNewTokens += out.NewTokens
			if out.NewBlocks > 0 {
				m.FoldEvents++
				m.NewBlocks += out.NewBlocks
				if out.NewTokens < 4096 {
					m.SmallFoldEvents++
				}
			}
			if out.Verdict.Reason == GateBatchPending {
				m.DeferredRequests++
			}
			if peak := EstimateByteTokens(out.Body); peak > m.ContextPeak {
				m.ContextPeak = peak
			}
			m.FinalContext = EstimateByteTokens(out.Body)
		}
		return m
	}

	oldMetrics := run(base)
	newMetrics := run(newPolicy)
	oldFrequency := float64(oldMetrics.FoldEvents) / float64(requests)
	newFrequency := float64(newMetrics.FoldEvents) / float64(requests)
	oldSmallShare := float64(oldMetrics.SmallFoldEvents) / float64(maxInt(oldMetrics.FoldEvents, 1))
	newSmallShare := float64(newMetrics.SmallFoldEvents) / float64(maxInt(newMetrics.FoldEvents, 1))
	t.Logf("OFFLINE SIMULATION (synthetic, deterministic; not production measurement):")
	t.Logf("  baseline: new_fold_events=%d (%.1f%% of requests), new_blocks=%d, small_event_share=%.1f%%, deferred=%d, new_net_savings=%d, raw_new_tokens=%d, context_peak=%d, final_context=%d",
		oldMetrics.FoldEvents, oldFrequency*100, oldMetrics.NewBlocks, oldSmallShare*100,
		oldMetrics.DeferredRequests, oldMetrics.NewNetTokens, oldMetrics.RawNewTokens,
		oldMetrics.ContextPeak, oldMetrics.FinalContext)
	t.Logf("  new:      new_fold_events=%d (%.1f%% of requests), new_blocks=%d, small_event_share=%.1f%%, deferred=%d, new_net_savings=%d, raw_new_tokens=%d, context_peak=%d, final_context=%d",
		newMetrics.FoldEvents, newFrequency*100, newMetrics.NewBlocks, newSmallShare*100,
		newMetrics.DeferredRequests, newMetrics.NewNetTokens, newMetrics.RawNewTokens,
		newMetrics.ContextPeak, newMetrics.FinalContext)

	if newMetrics.FoldEvents == 0 || newMetrics.NewNetTokens <= 0 {
		t.Fatalf("new policy never folded in simulation: %+v", newMetrics)
	}
	if newMetrics.FoldEvents >= oldMetrics.FoldEvents {
		t.Fatalf("new policy did not reduce fold events: old=%d new=%d", oldMetrics.FoldEvents, newMetrics.FoldEvents)
	}
	if newMetrics.DeferredRequests == 0 {
		t.Fatalf("new policy never deferred: %+v", newMetrics)
	}
	if newMetrics.NewBlocks > oldMetrics.NewBlocks {
		t.Fatalf("new policy folded more blocks than baseline: old=%d new=%d", oldMetrics.NewBlocks, newMetrics.NewBlocks)
	}
	if newMetrics.NewNetTokens > newMetrics.RawNewTokens {
		t.Fatalf("net savings exceeded raw tokens: %+v", newMetrics)
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
