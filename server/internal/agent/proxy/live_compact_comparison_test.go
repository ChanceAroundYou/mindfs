package proxy

import (
	"mindfs/server/internal/agent/fold"
	"testing"
)

func TestReplayShadowSeparatesAppliedAndSimulated(t *testing.T) {
	rows := followupFixture()
	rows[0].Cost.SelectionRejections = fold.SelectionRejections{BelowMinNet: 1, RebuildNonTextUnknown: 1, NonTextOnlyPrefix: 1}
	rows[0].Shadow = &fold.PolicyShadows{Evidence: "simulated", Lane: "ordinary", Baseline: &fold.PolicyShadowTrial{},
		DefaultRail: &fold.PolicyShadowTrial{NewBlocks: 2, NewNetTokens: 8192}, EquivalentVariants: []string{"default_rail_nontext_prefix_model"},
		UnavailableVariants: []string{"nontext_upper_bound"}}
	rows[1].Shadow = &fold.PolicyShadows{Evidence: "simulated", Lane: "pressure", Baseline: &fold.PolicyShadowTrial{NewBlocks: 1, NewNetTokens: 3000}, PressureMinNet: &fold.PolicyShadowTrial{}}
	rows[2].Shadow = &fold.PolicyShadows{Evidence: "simulated", Lane: "ordinary", SkippedReason: "candidate_limit"}
	got := followupSummary(t, rows)
	s := got.Comparisons["claude"]
	if s.MixedRequests != 1 || s.Rejections.Total() != 2 || s.Skipped["candidate_limit"] != 1 || s.Unavailable["nontext_upper_bound"] != 1 || s.WithoutSimulation != 1 {
		t.Fatalf("coverage: %+v", s)
	}
	if s.Trials["default_rail_nontext_prefix_model"].Added != 1 || s.Trials["default_rail"].DeltaNetTokens != 8192 || s.Trials["pressure_min_net"].Removed != 1 || got.Followups["claude"].NewBatches != 1 {
		t.Fatalf("mixed simulated and real: %+v", got)
	}
}

func TestReplayVariantSkipIsNotEquivalent(t *testing.T) {
	rows := followupFixture()
	rows[0].Shadow = &fold.PolicyShadows{Evidence: "simulated", Lane: "ordinary", Baseline: &fold.PolicyShadowTrial{}, SkippedVariants: map[string]string{"nontext_prefix_model": "estimated_work_limit"}, EquivalentVariants: []string{"default_rail"}}
	got := followupSummary(t, rows).Comparisons["claude"]
	if got.Skipped["nontext_prefix_model:estimated_work_limit"] != 1 || got.Trials["default_rail"].Paired != 1 || got.Trials["nontext_prefix_model"].Paired != 0 {
		t.Fatalf("skips: %+v", got)
	}
}

func TestReplayPressureLegacyIsSeparateFromApplied(t *testing.T) {
	rows := followupFixture()
	rows[0].Shadow = &fold.PolicyShadows{Evidence: "simulated", Lane: "pressure", Baseline: &fold.PolicyShadowTrial{},
		PressureLegacy: &fold.PolicyShadowTrial{NewBlocks: 1, NewNetTokens: 3000}}
	got := followupSummary(t, rows).Comparisons["claude"]
	if got.Trials["pressure_legacy"].Added != 1 || got.Trials["pressure_legacy"].DeltaNetTokens != 3000 || got.Trials["pressure_min_net"].Paired != 0 {
		t.Fatalf("lost or mislabeled old policy: %+v", got)
	}
}
