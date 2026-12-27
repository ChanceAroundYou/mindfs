package proxy

import (
	"slices"

	"mindfs/server/internal/agent/fold"
)

// FoldComparison keeps actual selector counters separate from paired shadow
// planning decisions. A record with no simulation is never a negative trial.
type FoldComparison struct {
	Rejections        fold.SelectionRejections `json:"observed_rejections"`
	MixedRequests     int                      `json:"mixed_requests"`
	WithoutSimulation int                      `json:"without_simulation"`
	Skipped           map[string]int           `json:"skipped"`
	Unavailable       map[string]int           `json:"unavailable"`
	Trials            map[string]TrialDelta    `json:"simulated_vs_baseline"`
}

type TrialDelta struct {
	Paired         int   `json:"paired"`
	Added          int   `json:"added_batches"`
	Removed        int   `json:"removed_batches"`
	DeltaNetTokens int64 `json:"delta_net_tokens"`
}

func replayComparisons(rows []liveCompactMetadataRecord) map[string]*FoldComparison {
	out := make(map[string]*FoldComparison)
	for i := range rows {
		r := &rows[i]
		if r.Harness == "" {
			continue
		}
		s := out[r.Harness]
		if s == nil {
			s = &FoldComparison{Skipped: map[string]int{}, Unavailable: map[string]int{}, Trials: map[string]TrialDelta{}}
			out[r.Harness] = s
		}
		s.addRejections(r.Cost.SelectionRejections)
		sh := r.Shadow
		if sh != nil && sh.Evidence == liveCompactEvidenceSimulated {
			for variant, reason := range sh.SkippedVariants {
				s.Skipped[variant+":"+reason]++
			}
		}
		switch {
		case sh == nil || sh.Evidence != liveCompactEvidenceSimulated:
			s.WithoutSimulation++
		case sh.SkippedReason != "":
			s.Skipped[sh.SkippedReason]++
		case sh.Baseline == nil:
			s.WithoutSimulation++
		default:
			s.compare(sh)
		}
	}
	return out
}

func (s *FoldComparison) addRejections(r fold.SelectionRejections) {
	if r.BelowMinNet > 0 && (r.RebuildNonTextUnknown > 0 || r.RebuildDistributionUnknown > 0 || r.RebuildOtherUnknown > 0) {
		s.MixedRequests++
	}
	t := &s.Rejections
	t.BelowMinBytes += r.BelowMinBytes
	t.BelowMinNet += r.BelowMinNet
	t.RebuildNonTextUnknown += r.RebuildNonTextUnknown
	t.RebuildDistributionUnknown += r.RebuildDistributionUnknown
	t.RebuildOtherUnknown += r.RebuildOtherUnknown
	t.NonPositiveBenefit += r.NonPositiveBenefit
	t.NonTextOnlyPrefix += r.NonTextOnlyPrefix
	t.NonTextSuffixOrBoth += r.NonTextSuffixOrBoth
}

func (s *FoldComparison) compare(sh *fold.PolicyShadows) {
	for _, name := range sh.UnavailableVariants {
		s.Unavailable[name]++
	}
	// Decode the abbreviated equivalents before comparing every alternative
	// with the same original baseline, including the combined experiment.
	baseline := sh.Baseline
	add := func(name string, trial, reference *fold.PolicyShadowTrial) *fold.PolicyShadowTrial {
		if slices.Contains(sh.UnavailableVariants, name) {
			return nil
		}
		if trial == nil && slices.Contains(sh.EquivalentVariants, name) {
			trial = reference
		}
		if trial == nil {
			return nil
		}
		d := s.Trials[name]
		d.Paired++
		if trial.NewBlocks > 0 && baseline.NewBlocks == 0 {
			d.Added++
		}
		if trial.NewBlocks == 0 && baseline.NewBlocks > 0 {
			d.Removed++
		}
		d.DeltaNetTokens += int64(trial.NewNetTokens) - int64(baseline.NewNetTokens)
		s.Trials[name] = d
		return trial
	}
	rail := add("default_rail", sh.DefaultRail, baseline)
	add("default_rail_nontext_prefix_model", sh.DefaultRailNonTextPrefix, rail)
	add("nontext_prefix_model", sh.NonTextPrefixModel, baseline)
	add("nontext_upper_bound", sh.NonTextUpperBound, baseline)
	add("pressure_min_net", sh.PressureMinNet, baseline)
	add("pressure_legacy", sh.PressureLegacy, baseline)
}
