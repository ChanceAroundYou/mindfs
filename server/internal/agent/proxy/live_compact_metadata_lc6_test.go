package proxy

import (
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestLiveCompactMetadataKeepsSelectionAndFollowupFields(t *testing.T) {
	s := &Server{metadata: &liveCompactMetadataObserver{processEpoch: 1234}}
	ctx := metadataRequestContext{sessionBucket: "synthetic", sequence: 23, sample: &cacheSampleRequest{seq: 7}}
	gate := gateFromOutcome(fold.Outcome{
		Verdict: fold.Verdict{Reason: fold.GateBatchPending}, Window: 272000,
		PolicyShadows:        &fold.PolicyShadows{Evidence: "simulated", Lane: "ordinary"},
		SelectionEvaluations: 2, SelectionRejections: fold.SelectionRejections{
			BelowMinNet: 1, RebuildNonTextUnknown: 1,
		},
	}, 0)
	r := s.startMetadataRequest("", liveCompactRouteResponses, harnessCodex, ctx, gate, foldResult{})
	r.complete(200, fold.Usage{Source: fold.UsageSourceResponse, ContextTokens: 50, RewriteTokens: 40}, fold.CacheHot)
	if r.base.ProcessEpoch != 1234 || r.base.SampleSequence != 7 || r.base.RequestSequence != 23 ||
		r.base.Shadow == nil || r.base.Shadow.Evidence != "simulated" || r.base.Folds.Changed || r.base.Cost.SelectionRejections.Total() != 2 ||
		r.base.Cost.AttributedRebuildSource != "not_rewritten" || r.base.Cost.AttributedRebuildTokens != 0 {
		t.Fatalf("unfolded record: %+v", r.base)
	}

	gate.wireSavedBytes = 100
	r = s.startMetadataRequest("", liveCompactRouteResponses, harnessCodex, ctx, gate, foldResult{body: []byte("forwarded")})
	r.complete(200, fold.Usage{Source: fold.UsageSourceResponse, ContextTokens: 50, CacheWrite: 12, RewriteTokens: 40}, fold.CacheHot)
	if !r.base.Folds.Changed || r.base.Folds.WireSavedBytes != 100 ||
		r.base.Cost.AttributedRebuildSource != "cache_creation" || r.base.Cost.AttributedRebuildTokens != 12 {
		t.Fatalf("rewritten record: %+v", r.base)
	}
	r.complete(200, fold.Usage{Source: fold.UsageSourceResponse, ContextTokens: 50, RewriteTokens: 40}, fold.CacheHot)
	if r.base.Cost.AttributedRebuildSource != "missing_fields" || r.base.Cost.AttributedRebuildTokens != -1 {
		t.Fatalf("missing counter read as zero: %+v", r.base.Cost)
	}
}

func TestMetadataExplicitZeroWriteVsMissing(t *testing.T) {
	for _, present := range []bool{false, true} {
		r := &liveCompactMetadataRequest{}
		r.base.Folds.Changed = true
		totals := usageTotals{Seen: true, InputTokens: 17}.withPresence(true, present, true)
		usage := totals.foldUsage()
		r.recordEvidence(totals, usage.Source, "https://api.anthropic.com")
		r.complete(200, usage, fold.CacheHot)
		if r.base.UsageProvenance != fold.UsageProvenanceUpstream || !r.base.CacheReadPresent || r.base.CacheWritePresent != present {
			t.Fatalf("bad presence: %+v", r.base)
		}
		if present && (r.base.Cost.AttributedRebuildTokens != 0 || r.base.Cost.AttributedRebuildSource != "cache_creation") || !present && r.base.Cost.AttributedRebuildTokens != -1 {
			t.Fatalf("write present=%v: %+v", present, r.base.Cost)
		}
	}
}

// Exercise the real planner, SSE field-presence tracking, asynchronous
// metadata writer and offline join on the same sequence of requests.
func TestLiveCompactMetadataRoundTripTracksNewThenSticky(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens, cfg.ColdRailTokens = 2000, 50000
	cfg.NetSavingsTokens, cfg.BatchInterval = 8192, 3
	cfg.MinBodyBytes, cfg.LargeBlockTokens = 1, 100000
	s, token, _, _ := startPhase1Messages(t, cfg, func(int) string { return phase1MessagesStream(100, 0, 9000) })
	for i, rounds := range []int{2, 10, 16} {
		postPhase1Messages(t, s, token, distinctFoldBody(t, rounds, 8001))
		waitLiveCompactMetadata(t, cfg.ArchiveDir, i+1)
	}
	rows := readLiveCompactMetadata(t, cfg.ArchiveDir, 3)
	for i, r := range rows {
		if r.SampleSequence != uint64(i+1) || r.ProcessEpoch <= 0 || !r.CacheReadPresent || !r.CacheWritePresent || r.UsageProvenance != fold.UsageProvenanceRelay {
			t.Fatalf("row %d seq=%d process=%d read=%v write=%v origin=%q", i, r.SampleSequence, r.ProcessEpoch, r.CacheReadPresent, r.CacheWritePresent, r.UsageProvenance)
		}
	}
	for i, r := range rows {
		p := r.Projection
		if p == nil || p.Acceptance != "accepted" || p.Completion == 0 || p.RouteBucket == 0 || i > 0 && (p.Reason != "ok" || p.BaseSequence != uint64(i) || p.Tail <= 0 || p.Paired <= 0) {
			t.Fatalf("sample %d: %+v", i, p)
		}
	}
	if rows[1].Shadow == nil || rows[1].Shadow.Baseline == nil || rows[1].Shadow.Baseline.NewBlocks != rows[1].Folds.NewBlocks {
		t.Fatalf("shadow disagrees with committed batch: %+v", rows[1].Shadow)
	}
	s1 := followupSummary(t, rows)
	f := s1.Followups[harnessClaude]
	if f.NewBatches != 1 || f.WithBaseline != 1 || f.WithNext != 1 || f.StickyFollowups != 1 || f.MissingWrite != 0 || f.WireSavedBytes <= 0 || f.EstimatedReuseTokens != int64(rows[1].Cost.NewNetTokens) {
		t.Fatalf("followups=%+v folds=%+v/%+v", f, rows[1].Folds, rows[2].Folds)
	}
}
