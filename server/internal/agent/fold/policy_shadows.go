package fold

const (
	shadowMaxCandidates   = 128
	shadowMaxIntervals    = 512
	shadowMaxWorkBytes    = 2 << 20
	shadowMaxGeometryWork = 4_000_000
)

// PolicyShadows compares planning decisions over one frozen request. These
// are simulated new folds; rendering, persistence and future rounds are never
// simulated. Sticky and first-forward rewrites stay outside these counts.
type PolicyShadows struct {
	Evidence      string `json:"evidence"`
	Lane          string `json:"lane"`
	SkippedReason string `json:"skipped_reason,omitempty"`
	// Each listed variant had the same result as its reference. Default
	// rail plus prefix compares to default rail; all others use baseline.
	EquivalentVariants       []string           `json:"equivalent_variants,omitempty"`
	SkippedVariants          map[string]string  `json:"skipped_variants,omitempty"`
	UnavailableVariants      []string           `json:"unavailable_variants,omitempty"`
	Baseline                 *PolicyShadowTrial `json:"baseline,omitempty"`
	DefaultRailTokens        int                `json:"default_rail_tokens,omitempty"`
	DefaultRail              *PolicyShadowTrial `json:"default_rail,omitempty"`
	NonTextPrefixModel       *PolicyShadowTrial `json:"nontext_prefix_model,omitempty"`
	NonTextUpperBound        *PolicyShadowTrial `json:"nontext_upper_bound,omitempty"`
	DefaultRailNonTextPrefix *PolicyShadowTrial `json:"default_rail_nontext_prefix_model,omitempty"`
	PressureLegacy           *PolicyShadowTrial `json:"pressure_legacy,omitempty"`
	PressureMinNet           *PolicyShadowTrial `json:"pressure_min_net,omitempty"`
}

type PolicyShadowTrial struct {
	skippedReason        string
	RailTokens           int                 `json:"rail_tokens"`
	WindowTokens         int                 `json:"window_tokens"`
	WindowEmergency      int                 `json:"window_emergency_tokens"`
	ProjectedTokens      int                 `json:"projected_tokens"`
	BatchInterval        int                 `json:"batch_interval"`
	RequestsSinceCommit  int                 `json:"requests_since_commit"`
	RebuildWeightTwice   int                 `json:"rebuild_weight_twice"`
	MinNetTokens         int                 `json:"min_net_tokens"`
	GateDecision         string              `json:"gate_decision"`
	PolicyReason         string              `json:"policy_reason"`
	DelayReason          string              `json:"delay_reason,omitempty"`
	SelectionStrategy    string              `json:"selection_strategy,omitempty"`
	SelectionEvaluations int                 `json:"selection_evaluations"`
	SelectionRejections  SelectionRejections `json:"selection_rejections"`
	RebuildTokens        int                 `json:"rebuild_tokens"`
	RebuildSource        string              `json:"rebuild_source,omitempty"`
	NetBenefitTokens     int                 `json:"net_benefit_tokens"`
	NewBlocks            int                 `json:"new_blocks"`
	NewNetTokens         int                 `json:"new_net_tokens"`
	NewEarliest          int                 `json:"new_earliest_offset"`
}

func shadowLane(in PolicyInput, decision Decision) string {
	switch {
	case decision.PolicyReason == PolicyLargeBlock:
		return "large_block"
	case decision.PressureLatched:
		return "pressure"
	case in.Cold && decision.ColdTriggerLatched:
		return "cold"
	case decision.PolicyReason == PolicyUnmeasured:
		return "unmeasured"
	default:
		return "ordinary"
	}
}

func (p *rebuildProfile) noteSticky(candidate Candidate, net int, ok bool) {
	if len(candidate.Result.Parts) == 0 {
		return
	}
	tokens := candidate.Result.Tokens - net
	if !ok {
		p.unreliable = RebuildSourceDistributionUnknown
		return
	}
	// The primary preview also uses this profile. Only counterfactual
	// trials are capped, when the shadow work budget is evaluated.
	p.sticky = append(p.sticky, rebuildSticky{span: candidate.Result.Parts[0], tokens: max(tokens, 0)})
}

func observePolicyShadows(out *Outcome, req Request, cfg Config, in PolicyInput, candidates []Candidate, used []bool, probes []candidateProbe, profile *rebuildProfile) {
	if !req.ObservePolicyShadows {
		return
	}
	window := WindowResolution{Tokens: out.Window, Source: out.WindowSource}
	items := buildSelectionItemsLimited(candidates, used, probes, shadowMaxCandidates)
	out.PolicyShadows = comparePolicyShadows(cfg, in, window, len(req.Body), req.Session, items, profile)
}

func comparePolicyShadows(cfg Config, in PolicyInput, window WindowResolution, bodyLen int, session *Session, items []selectionItem, profile *rebuildProfile) *PolicyShadows {
	budget, decision := DecidePolicy(cfg, in)
	stats := &PolicyShadows{Evidence: "simulated", Lane: shadowLane(in, decision)}
	switch {
	case len(items) == 0:
		stats.SkippedReason = "no_candidates"
	case len(items) > shadowMaxCandidates:
		stats.SkippedReason = "candidate_limit"
	}
	if stats.SkippedReason != "" {
		return stats
	}
	if profile != nil && stats.Lane == "ordinary" {
		shadowProfile := *profile
		shape := scanPolicyShadowProfile(bodyLen, profile.blocks)
		shadowProfile.shadowShape = &shape
		profile = &shadowProfile
	}
	baseline := evaluatePolicyShadow(cfg, decision, budget, bodyLen, session, items, profile)
	if baseline.skippedReason == "" {
		stats.Baseline = &baseline
	} else {
		stats.noteSkip("baseline", baseline.skippedReason)
	}
	switch stats.Lane {
	case "pressure":
		oldBudget, oldDecision := decideWindowPolicy(cfg, in, true)
		trial := evaluatePolicyShadow(cfg, oldDecision, oldBudget, bodyLen, session, items, profile)
		stats.PressureLegacy = stats.changedVariant("pressure_legacy", baseline, trial)
	case "ordinary":
		defaults, defaultDecision, defaultBudget, defaultTrial := cfg, decision, budget, baseline
		if cfg.RailTokens == 100000 && cfg.windowPolicy.rail > 0 && cfg.RailTokens != cfg.windowPolicy.rail {
			defaults.RailTokens = cfg.windowPolicy.rail
			defaultBudget, defaultDecision = DecidePolicy(defaults, in)
			defaultTrial = evaluatePolicyShadow(defaults, defaultDecision, defaultBudget, bodyLen, session, items, profile)
		}
		stats.DefaultRailTokens = defaults.RailTokens
		stats.DefaultRail = stats.changedVariant("default_rail", baseline, defaultTrial)
		prefix := evaluatePrefixShadow(baseline, cfg, decision, budget, bodyLen, session, items, profile)
		stats.NonTextPrefixModel = stats.changedVariant("nontext_prefix_model", baseline, prefix)
		defaultPrefix := prefix
		if defaults.RailTokens != cfg.RailTokens {
			defaultPrefix = evaluatePrefixShadow(defaultTrial, defaults, defaultDecision, defaultBudget, bodyLen, session, items, profile)
		}
		stats.DefaultRailNonTextPrefix = stats.changedVariant("default_rail_nontext_prefix_model", defaultTrial, defaultPrefix)
		if baseline.skippedReason != "" {
			stats.noteSkip("nontext_upper_bound", baseline.skippedReason)
		} else if baseline.SelectionRejections.RebuildNonTextUnknown == 0 {
			stats.EquivalentVariants = append(stats.EquivalentVariants, "nontext_upper_bound")
		} else if len(profile.blocks)+len(profile.sticky) > shadowMaxIntervals {
			stats.noteSkip("nontext_upper_bound", "interval_limit")
		} else if bound := prepareNonTextRebuildBound(bodyLen, window, session, profile); bound != nil {
			trialProfile := *profile
			trialProfile.shadowNonText = bound
			ceiling := evaluatePolicyShadow(cfg, decision, budget, bodyLen, session, items, &trialProfile)
			stats.NonTextUpperBound = stats.changedVariant("nontext_upper_bound", baseline, ceiling)
		} else {
			stats.UnavailableVariants = append(stats.UnavailableVariants, "nontext_upper_bound")
		}
	}
	return stats
}

func (s *PolicyShadows) noteSkip(name, reason string) {
	if s.SkippedVariants == nil {
		s.SkippedVariants = make(map[string]string)
	}
	s.SkippedVariants[name] = reason
}

func (s *PolicyShadows) changedVariant(name string, ref, trial PolicyShadowTrial) *PolicyShadowTrial {
	if trial.skippedReason != "" {
		s.noteSkip(name, trial.skippedReason)
		return nil
	}
	// Rail threshold itself is recorded separately even when the decision
	// and evaluated combinations are identical for this request.
	ref.RailTokens = trial.RailTokens
	if trial == ref {
		s.EquivalentVariants = append(s.EquivalentVariants, name)
		return nil
	}
	return &trial
}

func evaluatePrefixShadow(ref PolicyShadowTrial, cfg Config, decision Decision, budget Budget, bodyLen int, session *Session, items []selectionItem, profile *rebuildProfile) PolicyShadowTrial {
	if ref.SelectionRejections.NonTextOnlyPrefix == 0 {
		return ref
	}
	trialProfile := *profile
	trialProfile.shadowPrefixModel = true
	return evaluatePolicyShadow(cfg, decision, budget, bodyLen, session, items, &trialProfile)
}

func evaluatePolicyShadow(cfg Config, decision Decision, budget Budget, bodyLen int, session *Session, items []selectionItem, profile *rebuildProfile) PolicyShadowTrial {
	trial := PolicyShadowTrial{
		RailTokens: cfg.RailTokens, WindowTokens: decision.Window,
		WindowEmergency: decision.WindowEmergencyToken, ProjectedTokens: decision.Projected,
		BatchInterval: decision.BatchInterval, RequestsSinceCommit: decision.RequestsSinceCommit,
		RebuildWeightTwice: budget.rebuildWeight, MinNetTokens: budget.MinNetTokens,
		GateDecision: decision.Decision, PolicyReason: decision.PolicyReason, DelayReason: decision.DelayReason,
		RebuildTokens: -1, NetBenefitTokens: -1, NewEarliest: -1,
	}
	if !budget.CommitNew {
		return trial
	}
	var work policyShadowWork
	if profile != nil && decision.PolicyReason == PolicyNetSavings {
		trialProfile := *profile
		trialProfile.shadowWork = &work
		profile = &trialProfile
	}
	sel := selectItems(cfg, session, decision.PolicyReason, bodyLen, items, budget, profile)
	if work.reason != "" {
		trial.skippedReason = work.reason
		return trial
	}
	trial.SelectionStrategy, trial.SelectionEvaluations = sel.Strategy, sel.Evaluations
	if sel.Strategy == SelectionStrategyNetBenefit && budget.rebuildWeight == 0 {
		trial.RebuildWeightTwice = 2
	}
	trial.SelectionRejections = sel.Rejections
	trial.RebuildTokens, trial.RebuildSource = sel.RebuildTokens, sel.RebuildSource
	trial.NetBenefitTokens = sel.NetBenefit
	switch {
	case sel.Rejected:
		trial.GateDecision, trial.PolicyReason = GateBatchPending, PolicyBatchPending
		trial.DelayReason = sel.DelayReason
		if trial.DelayReason == "" {
			trial.DelayReason = DelayRebuildCost
		}
	case sel.BelowMinBytes || len(sel.Picked) == 0:
		trial.GateDecision = GateNoBacklog
	default:
		trial.NewBlocks, trial.NewNetTokens, trial.NewEarliest = len(sel.Picked), sel.NetTokens, sel.Earliest
	}
	return trial
}
