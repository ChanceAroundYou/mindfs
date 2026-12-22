package fold

// Defaults for the Phase 1 hot-cache batching policy. They are trial starting
// values; Config.Normalized makes them explicit on a live node.
const (
	DefaultNetSavingsTokens = 8192
	DefaultBatchInterval    = 10
	// WindowEmergencyPercent is the fraction of a known adapter window at which
	// context pressure bypasses the hot batch threshold and interval.
	WindowEmergencyPercent = 90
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
		Window:               in.Window,
		WindowEmergencyToken: windowEmergency,
	}
	foldBudget := Budget{
		CommitNew:   true,
		MinNewBytes: cfg.MinFoldBytes,
		MaxNewBytes: cfg.MaxFoldBytes,
	}
	if in.Estimate.Est <= 0 || cfg.RailTokens <= 0 {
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
	coldTriggered := cfg.ColdFoldOn() && in.Cold && projected >= cfg.ColdRailTokens
	if projected > cfg.RailTokens || coldTriggered {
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
