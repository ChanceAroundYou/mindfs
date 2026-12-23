package fold

// Defaults for the Phase 1 hot-cache batching policy. They are trial starting
// values; Config.Normalized makes them explicit on a live node.
const (
	DefaultNetSavingsTokens = 8192
	DefaultBatchInterval    = 10
	// WindowEmergencyPercent is the fraction of a known adapter window at which
	// context pressure bypasses the hot batch threshold and interval.
	WindowEmergencyPercent = 90
	// PolicyHysteresisPercent keeps a rail trigger latched after projected
	// context crosses it, and holds a falling fallback target, until the
	// value moves this far back inside the band. It only adds stickiness; it
	// never delays a large-block or window-emergency fold.
	PolicyHysteresisPercent = 10
)

const (
	PolicyUnmeasured      = "unmeasured"
	PolicyLargeBlock      = "large-block"
	PolicyWindowEmergency = "window-emergency"
	PolicyCold            = "cold"
	PolicyNetSavings      = "net-savings"
	PolicyBatchPending    = "batch-pending"
	PolicyBelowRail       = "below-rail"
	PolicyNoBacklog       = "no-backlog"

	DelayBelowNetSavings = "below-net-savings"
	DelayBatchInterval   = "batch-interval"
	// DelayRebuildCost means the net-benefit combination search found no
	// positive-net combo after charging the estimated cache-prefix rebuild.
	DelayRebuildCost = "rebuild-cost"
	// DelayRebuildMissing means no combination could be scored because the
	// block distribution needed for the prefix estimate is missing non-text
	// token weights or an unreliable boundary.
	DelayRebuildMissing = "rebuild-estimate-missing"
)

// BatchState is the per-session, per-context-epoch accumulation state for the
// hot-cache fold policy. Pending is a set of currently active candidate keys,
// not a lifetime counter: re-evaluating the same block on the next request
// replaces its entry instead of adding its saving twice.
type BatchState struct {
	Epoch               int
	Pending             map[PointerCacheKey]int
	HasCommitted        bool
	RequestsSinceCommit int
	// TriggerLatched and FallbackTarget carry the two policy hysteresis
	// latches across requests in one context epoch. Both reset with the
	// batch so a harness compaction starts from a clean release band.
	TriggerLatched     bool
	ColdTriggerLatched bool
	FallbackTarget     int
}

// NewBatchState returns an empty accumulation state for one context epoch.
func NewBatchState(epoch int, hasCommits bool) *BatchState {
	return &BatchState{
		Epoch:        epoch,
		Pending:      make(map[PointerCacheKey]int),
		HasCommitted: hasCommits,
	}
}

// Reset drops all accumulation state for a new context epoch.
func (b *BatchState) Reset(epoch int, hasCommits bool) {
	if b == nil {
		return
	}
	b.Epoch = epoch
	b.Pending = make(map[PointerCacheKey]int)
	b.HasCommitted = hasCommits
	b.RequestsSinceCommit = 0
	b.TriggerLatched = false
	b.ColdTriggerLatched = false
	b.FallbackTarget = 0
}

// ReplacePending installs the current request's active uncommitted candidates.
// It returns the net token saving and candidate count of that active set.
func (b *BatchState) ReplacePending(active map[PointerCacheKey]int) (net, count int) {
	if b == nil {
		return 0, 0
	}
	b.Pending = active
	for _, saving := range active {
		net += saving
		count++
	}
	return net, count
}

// NotePolicyHysteresis stores the latches DecidePolicy returned so the next
// request sees the same release bands a rehearsal used.
func (b *BatchState) NotePolicyHysteresis(d Decision) {
	if b == nil {
		return
	}
	b.TriggerLatched = d.TriggerLatched
	b.ColdTriggerLatched = d.ColdTriggerLatched
	if d.FallbackTarget > 0 {
		b.FallbackTarget = d.FallbackTarget
	}
}

// NoteNewCommit clears the committed candidate entries and starts the interval
// clock over. Sticky-only reuses do not call this: they do not break the cache.
func (b *BatchState) NoteNewCommit(keys []PointerCacheKey) {
	if b == nil || len(keys) == 0 {
		return
	}
	b.HasCommitted = true
	b.RequestsSinceCommit = 0
	for _, key := range keys {
		delete(b.Pending, key)
	}
}

// PolicyInput is everything the pure policy function needs for one request.
type PolicyInput struct {
	Estimate            Estimate
	Current             int
	Cold                bool
	ColdReason          string
	LargeBlock          bool
	Window              int
	PendingNet          int
	PendingCandidates   int
	RequestsSinceCommit int
	HasCommitted        bool
	TriggerLatched      bool
	ColdTriggerLatched  bool
	PreviousFallback    int
}

// DecidePolicy applies the Phase 1 policy.
//
// The ordinary rail stays at RailTokens. Above it, hot-cache new folds wait
// until the active candidates' net saving (after pointer-card cost) reaches
// NetSavingsTokens and at least BatchInterval requests have elapsed since the
// previous new commit (the first commit in an epoch does not wait). A cold
// cache lowers the trigger to ColdRailTokens but stays on the same net and
// interval rail; only a large block or a known-window emergency bypasses the
// batch limits. The fallback target recorded for hysteresis is the existing
// protected tail (KeepTailTokens), which bounds how far a fold event drains.
func DecidePolicy(cfg Config, in PolicyInput) (Budget, Decision) {
	netThreshold := cfg.NetSavingsTokens
	if netThreshold <= 0 {
		netThreshold = DefaultNetSavingsTokens
	}
	interval := cfg.BatchInterval
	if interval <= 0 {
		interval = DefaultBatchInterval
	}
	windowEmergency := 0
	if in.Window > 0 {
		windowEmergency = in.Window * WindowEmergencyPercent / 100
	}
	decision := Decision{
		Est:                  in.Estimate.Est,
		Growth:               in.Estimate.Growth,
		Cold:                 in.Cold,
		ColdReason:           in.ColdReason,
		PendingNetTokens:     in.PendingNet,
		PendingCandidates:    in.PendingCandidates,
		RequestsSinceCommit:  in.RequestsSinceCommit,
		BatchInterval:        interval,
		NetSavingsThreshold:  netThreshold,
		FallbackTarget:       cfg.KeepTailTokens,
		TriggerLatched:       in.TriggerLatched,
		ColdTriggerLatched:   in.ColdTriggerLatched,
		Window:               in.Window,
		WindowEmergencyToken: windowEmergency,
	}
	foldBudget := Budget{
		CommitNew:   true,
		MinNewBytes: cfg.MinFoldBytes,
		MaxNewBytes: cfg.MaxFoldBytes,
	}
	if in.Estimate.Est <= 0 || cfg.RailTokens <= 0 {
		if in.PreviousFallback > 0 {
			decision.FallbackTarget = in.PreviousFallback
		}
		decision.Decision = GateUnmeasured
		decision.PolicyReason = PolicyUnmeasured
		return Budget{CommitNew: true}, decision
	}
	current := in.Current
	if current < 0 {
		current = 0
	}
	num, den := in.Estimate.Scale()
	projected := current + in.Estimate.Growth*num/den
	decision.Projected = projected
	decision.FallbackTarget = policyFallbackTarget(cfg, in.Window, projected, in.PreviousFallback)

	rail := cfg.RailTokens
	railActive := projected > rail
	if in.TriggerLatched && !railActive {
		railActive = projected > rail*(100-PolicyHysteresisPercent)/100
	}
	coldThreshold := cfg.ColdRailTokens
	coldActive := cfg.ColdFoldOn() && in.Cold && projected >= coldThreshold
	if in.ColdTriggerLatched && in.Cold && cfg.ColdFoldOn() && !coldActive {
		coldActive = projected >= coldThreshold*(100-PolicyHysteresisPercent)/100
	}
	decision.TriggerLatched = railActive
	decision.ColdTriggerLatched = coldActive

	if in.LargeBlock {
		decision.Decision = GateFold
		decision.PolicyReason = PolicyLargeBlock
		return foldBudget, decision
	}
	if windowEmergency > 0 && projected >= windowEmergency {
		decision.Decision = GateFold
		decision.PolicyReason = PolicyWindowEmergency
		return foldBudget, decision
	}
	coldTriggered := coldActive
	if railActive || coldTriggered {
		if in.PendingCandidates == 0 {
			decision.Decision = GateNoBacklog
			decision.PolicyReason = PolicyNoBacklog
			return Budget{}, decision
		}
		netReady := in.PendingNet >= netThreshold
		intervalReady := !in.HasCommitted || in.RequestsSinceCommit >= interval
		if netReady && intervalReady {
			decision.Decision = GateFold
			if coldTriggered {
				decision.PolicyReason = PolicyCold
			} else {
				decision.PolicyReason = PolicyNetSavings
				budget := foldBudget
				budget.MinNetTokens = netThreshold
				return budget, decision
			}
			return foldBudget, decision
		}
		decision.Decision = GateBatchPending
		decision.PolicyReason = PolicyBatchPending
		switch {
		case !netReady && !intervalReady:
			decision.DelayReason = DelayBelowNetSavings + "," + DelayBatchInterval
		case !netReady:
			decision.DelayReason = DelayBelowNetSavings
		default:
			decision.DelayReason = DelayBatchInterval
		}
		return Budget{}, decision
	}
	decision.Decision = GateBelowRail
	decision.PolicyReason = PolicyBelowRail
	return Budget{}, decision
}

// policyFallbackTarget resolves the post-fold fallback target with downward
// hysteresis. A rising target (for example a known window turning unknown)
// applies at once because it protects more context; lowering it waits until
// projected context has returned inside the release band, so window/client
// churn near the current target cannot make the target flap.
func policyFallbackTarget(cfg Config, window, projected, previous int) int {
	desired := cfg.KeepTailTokens
	if window > 0 && desired > window {
		desired = window / 2
	}
	if desired <= 0 {
		return 0
	}
	if previous <= 0 || desired >= previous {
		return desired
	}
	band := previous * PolicyHysteresisPercent / 100
	if band <= 0 {
		band = 1
	}
	if projected <= desired+band {
		return desired
	}
	return previous
}
