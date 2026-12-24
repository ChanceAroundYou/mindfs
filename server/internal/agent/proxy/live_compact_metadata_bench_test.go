package proxy

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// Compare observer off/on in the same build. Includes planning, calibration
// and enqueue, excludes upstream latency and the asynchronous final drain.
func BenchmarkMetadataRequestPath(b *testing.B) {
	body, err := json.Marshal(map[string]any{"model": "claude-sonnet-4-5", "messages": distinctFoldMessages(8, 16000)})
	if err != nil {
		b.Fatal(err)
	}
	var servers [2]*Server
	var samples [2][]int64
	for i := range servers {
		cfg := LiveCompactConfig{Mode: LiveCompactShadow, ArchiveDir: b.TempDir(), RailTokens: 1000000}.Normalized()
		s := &Server{liveCompact: cfg, sessions: map[string]*sessionState{"bench": {foldAllowed: true, harness: harnessClaude, generation: nextSessionGeneration(), sessionKey: "bench-session"}}}
		s.harnessRuntimeFor(harnessClaude)
		if i == 1 {
			s.metadata = newLiveCompactMetadataObserver(cfg.ArchiveDir, 0, 0)
			defer s.metadata.close()
		}
		servers[i] = s
		samples[i] = make([]int64, b.N)
	}
	totals := usageTotals{Seen: true, InputTokens: 3000, CacheReadInputTokens: 30000}.withPresence(true, true, true)
	b.ResetTimer()
	// Alternate which path goes first to reduce load and warmup bias.
	for i := range b.N {
		for j := range 2 {
			mode := (i + j) % 2
			s := servers[mode]
			start := time.Now()
			_, result, _, gate, ctx := s.foldRequestLedgerForMetadata("bench", adapterAnthropic, body)
			req := s.startMetadataRequest("bench", "messages", harnessClaude, ctx, gate, result)
			if err := s.commitCacheSample(ctx.sample, totals); err != nil {
				b.Fatal(err)
			}
			req.finish(s, "bench", 200, totals.foldUsage())
			samples[mode][i] = time.Since(start).Nanoseconds()
			if gate.est == 0 || (req != nil) != (mode == 1) {
				b.Fatal("missing request or metadata")
			}
		}
	}
	b.StopTimer()
	for i, label := range []string{"off", "on"} {
		slices.Sort(samples[i])
		b.ReportMetric(float64(samples[i][(b.N*95-1)/100]), "ns/p95-"+label)
	}
	observer := servers[1].metadata
	observer.close()
	if observer.rows == 0 {
		b.Fatal("no metadata written")
	}
	b.ReportMetric(float64(observer.droppedCount()), "drops")
}
