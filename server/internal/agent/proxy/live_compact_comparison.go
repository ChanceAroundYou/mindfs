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

// ForecastGroup scores the three predictions on identical issued requests.
// Counts describe a threshold crossing, not the planner's decision to fold.
type ForecastGroup struct {
	Samples      int            `json:"samples"`
	PressureHits int            `json:"actual_pressure"`
	Live         *ForecastError `json:"live,omitempty"`
	Paired       *ForecastError `json:"paired,omitempty"`
	Tail         *ForecastError `json:"verified_tail,omitempty"`
}

type ForecastError struct {
	P95              int `json:"absolute_error_p95"`
	FalsePositive    int `json:"pressure_false_positive"`
	FalseNegative    int `json:"pressure_false_negative"`
	NewFalseNegative int `json:"additional_misses_vs_live"`
	errors           []int
}

func (g *ForecastGroup) add(r *liveCompactMetadataRecord) {
	p := r.Projection
	actual := r.ActualContextTokens
	if g.Samples == 0 {
		g.Live = &ForecastError{}
		g.Paired = &ForecastError{}
		g.Tail = &ForecastError{}
	}
	g.Samples++
	if actual >= p.Pressure {
		g.PressureHits++
	}
	score := func(x int, s *ForecastError) {
		s.errors = append(s.errors, max(actual-x, x-actual))
		if x >= p.Pressure && actual < p.Pressure {
			s.FalsePositive++
		}
		if x < p.Pressure && actual >= p.Pressure {
			s.FalseNegative++
			if r.ProjectedTokens >= p.Pressure {
				s.NewFalseNegative++
			}
		}
	}
	score(r.ProjectedTokens, g.Live)
	score(p.Paired, g.Paired)
	score(p.Tail, g.Tail)
}

func (g *ForecastGroup) finalize() {
	if g.Samples == 0 {
		return
	}
	for _, s := range []*ForecastError{g.Live, g.Paired, g.Tail} {
		slices.Sort(s.errors)
		s.P95 = s.errors[(95*g.Samples-1)/100]
		s.errors = nil
	}
}

func forecastExclusion(r *liveCompactMetadataRecord, pairing, action string) string {
	// Folded actuals have no unmodified counterfactual, even when projections
	// and subsequent usage are fully observed.
	if action != "original" && action != "reuse" {
		return action
	}
	if pairing != "" {
		return pairing
	}
	p := r.Projection
	if r.ProjectedTokens <= 0 || p.Paired <= 0 || p.Tail <= 0 {
		return "unknown_prediction"
	}
	if p.Pressure <= 0 || r.WindowTokens <= 0 {
		return "unknown_pressure"
	}
	return ""
}
