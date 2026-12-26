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
