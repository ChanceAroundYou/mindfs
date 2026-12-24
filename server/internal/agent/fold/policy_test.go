package fold

import (
	"testing"
	"time"
)

func policyTestConfig() Config {
	return Config{
		Mode:             ModeOn,
		RailTokens:       100000,
		ColdRailTokens:   60000,
		KeepTailTokens:   20000,
		MinFoldBytes:     4096,
		MaxFoldBytes:     262144,
		NetSavingsTokens: 8192,
		BatchInterval:    10,
		CacheTTLSeconds:  300,
	}
}

func TestPolicyDefaultsAndBatchState(t *testing.T) {
	cfg := Config{}.Normalized()
	if cfg.NetSavingsTokens != DefaultNetSavingsTokens || cfg.BatchInterval != DefaultBatchInterval {
		t.Fatalf("defaults = %d/%d, want %d/%d", cfg.NetSavingsTokens, cfg.BatchInterval, DefaultNetSavingsTokens, DefaultBatchInterval)
	}
	override := cfg.ForHarness("codex")
	if override.NetSavingsTokens != DefaultNetSavingsTokens || override.BatchInterval != DefaultBatchInterval {
		t.Fatalf("normalized override lost defaults: %+v", override)
	}

	state := NewBatchState(3, false)
	key1, key2 := PointerCacheKey{1, 1}, PointerCacheKey{1, 2}
	if net, count := state.ReplacePending(map[PointerCacheKey]int{key1: 1200, key2: 3000}); net != 4200 || count != 2 {
		t.Fatalf("pending = %d/%d", net, count)
	}
	// Replacing the active set must replace, not accumulate, values.
	if net, count := state.ReplacePending(map[PointerCacheKey]int{key1: 1200}); net != 1200 || count != 1 {
		t.Fatalf("replaced pending = %d/%d", net, count)
	}
	state.NoteNewCommit([]PointerCacheKey{key1})
	if state.HasCommitted != true || state.RequestsSinceCommit != 0 || len(state.Pending) != 0 {
		t.Fatalf("after commit = %+v", state)
	}
	state.RequestsSinceCommit = 7
	state.Reset(4, false)
	if state.Epoch != 4 || state.HasCommitted || state.RequestsSinceCommit != 0 || len(state.Pending) != 0 {
		t.Fatalf("after epoch reset = %+v", state)
	}
	// Two epochs/sessions are independent.
	other := NewBatchState(3, true)
	state.ReplacePending(map[PointerCacheKey]int{{1, 3}: 50})
	if len(other.Pending) != 0 {
		t.Fatalf("other state leaked pending %+v", other.Pending)
	}
}

func TestPolicyHotAccumulationIntervalAndHysteresis(t *testing.T) {
	cfg := policyTestConfig()
	in := PolicyInput{
		Estimate:            Estimate{Est: 1000},
		Current:             150000, // above the 100k rail
		PendingNet:          4000,
		PendingCandidates:   2,
		RequestsSinceCommit: 3,
		HasCommitted:        true,
	}
	budget, decision := DecidePolicy(cfg, in)
	if budget.CommitNew || decision.Decision != GateBatchPending || decision.PolicyReason != PolicyBatchPending {
		t.Fatalf("below-net decision = %+v budget=%+v", decision, budget)
	}
	if decision.DelayReason != DelayBelowNetSavings+","+DelayBatchInterval {
		t.Fatalf("delay = %q", decision.DelayReason)
	}
	if decision.PendingNetTokens != 4000 || decision.PendingCandidates != 2 || decision.FallbackTarget != 20000 {
		t.Fatalf("diagnostics = %+v", decision)
	}

	in.PendingNet = 8192
	in.RequestsSinceCommit = 9
	_, decision = DecidePolicy(cfg, in)
	if decision.Decision != GateBatchPending || decision.DelayReason != DelayBatchInterval {
		t.Fatalf("net-ready but interval-pending = %+v", decision)
	}
	in.RequestsSinceCommit = 10
	budget, decision = DecidePolicy(cfg, in)
	if !budget.CommitNew || decision.Decision != GateFold || decision.PolicyReason != PolicyNetSavings {
		t.Fatalf("ready = %+v budget=%+v", decision, budget)
	}
	// First commit in an epoch bypasses the interval, not net savings.
	in.HasCommitted = false
	in.RequestsSinceCommit = 1
	in.PendingNet = 8191
	_, decision = DecidePolicy(cfg, in)
	if decision.Decision != GateBatchPending || decision.DelayReason != DelayBelowNetSavings {
		t.Fatalf("first commit below net = %+v", decision)
	}
	in.PendingNet = 8192
	if budget, decision = DecidePolicy(cfg, in); !budget.CommitNew || decision.Decision != GateFold {
		t.Fatalf("first commit = %+v", decision)
	}
	// Below rail, even a fully ready batch waits; this is the downward side of
	// the hysteresis after a fold drains toward the fallback target.
	in.Current = 90000
	in.PendingNet = 50000
	in.RequestsSinceCommit = 50
	if budget, decision = DecidePolicy(cfg, in); budget.CommitNew || decision.Decision != GateBelowRail {
		t.Fatalf("below rail = %+v budget=%+v", decision, budget)
	}
}

func TestPolicyNoBacklogAndUnmeasured(t *testing.T) {
	cfg := policyTestConfig()
	budget, decision := DecidePolicy(cfg, PolicyInput{
		Estimate: Estimate{Est: 1000}, Current: 150000,
	})
	if budget.CommitNew || decision.Decision != GateNoBacklog || decision.PolicyReason != PolicyNoBacklog {
		t.Fatalf("no backlog = %+v budget=%+v", decision, budget)
	}
	budget, decision = DecidePolicy(cfg, PolicyInput{Estimate: Estimate{Est: 1000}, Current: 1})
	if budget.CommitNew || decision.Decision != GateBelowRail || decision.PolicyReason != PolicyBelowRail {
		t.Fatalf("below rail = %+v budget=%+v", decision, budget)
	}
	// An unmeasured/unconfigured rail preserves the historical immediate path.
	budget, decision = DecidePolicy(Config{}, PolicyInput{
		Estimate: Estimate{Est: 1000}, PendingNet: 1, PendingCandidates: 1,
	})
	if !budget.CommitNew || decision.Decision != GateUnmeasured || decision.PolicyReason != PolicyUnmeasured {
		t.Fatalf("unmeasured = %+v budget=%+v", decision, budget)
	}
}

func TestPolicyColdLowersRailButStillBatches(t *testing.T) {
	cfg := policyTestConfig()
	base := PolicyInput{
		Estimate:            Estimate{Est: 1000},
		Current:             70000, // above cold rail 60k, below hot rail 100k
		Cold:                true,
		ColdReason:          ColdReasonNoRead,
		PendingNet:          1000,
		PendingCandidates:   1,
		RequestsSinceCommit: 2,
		HasCommitted:        true,
	}
	_, decision := DecidePolicy(cfg, base)
	if decision.Decision != GateBatchPending || decision.DelayReason != DelayBelowNetSavings+","+DelayBatchInterval {
		t.Fatalf("cold not batched = %+v", decision)
	}
	base.PendingNet = 8192
	base.RequestsSinceCommit = 10
	budget, decision := DecidePolicy(cfg, base)
	if !budget.CommitNew || decision.Decision != GateFold || decision.PolicyReason != PolicyCold {
		t.Fatalf("cold ready = %+v budget=%+v", decision, budget)
	}
	// Cold below the cold rail still does nothing.
	base.Current = 59000
	if budget, decision = DecidePolicy(cfg, base); budget.CommitNew || decision.Decision != GateBelowRail {
		t.Fatalf("cold below rail = %+v budget=%+v", decision, budget)
	}
	// Disabling cold fold restores the ordinary 100k rail.
	off := false
	cfg.ColdFold = &off
	base.Current = 70000
	if budget, decision = DecidePolicy(cfg, base); budget.CommitNew || decision.Decision != GateBelowRail {
		t.Fatalf("cold disabled = %+v budget=%+v", decision, budget)
	}
}

func TestPolicyEmergencyOverrides(t *testing.T) {
	cfg := policyTestConfig()
	base := PolicyInput{
		Estimate:            Estimate{Est: 1000},
		Current:             50000, // below every rail
		PendingNet:          0,
		PendingCandidates:   1,
		RequestsSinceCommit: 1,
		HasCommitted:        true,
	}
	large := base
	large.LargeBlock = true
	budget, decision := DecidePolicy(cfg, large)
	if !budget.CommitNew || decision.Decision != GateFold || decision.PolicyReason != PolicyLargeBlock {
		t.Fatalf("large block = %+v budget=%+v", decision, budget)
	}

	window := base
	window.Window = 100000
	window.Current = 90000
	budget, decision = DecidePolicy(cfg, window)
	if !budget.CommitNew || decision.Decision != GateFold || decision.PolicyReason != PolicyWindowEmergency {
		t.Fatalf("window emergency = %+v budget=%+v", decision, budget)
	}
	if decision.WindowEmergencyToken != 90000 {
		t.Fatalf("window threshold = %d", decision.WindowEmergencyToken)
	}
	window.Current = 89999
	if budget, decision = DecidePolicy(cfg, window); budget.CommitNew {
		t.Fatalf("below window threshold folded = %+v", decision)
	}
	// No window or calibration: byte estimates alone cannot trigger pressure.
	unknown := window
	unknown.Window = 0
	unknown.Current = 10000000
	if budget, decision = DecidePolicy(cfg, unknown); budget.CommitNew || decision.PolicyReason == PolicyWindowEmergency {
		t.Fatalf("unknown window = %+v budget=%+v", decision, budget)
	}
}

func TestColdUnknownAndPostFoldMissAreConservative(t *testing.T) {
	cfg := policyTestConfig()
	now := time.Unix(1000, 0)
	session := Session{
		PendingColdFold: false,
		LastUsageAt:     now.Add(-time.Hour),
		NoReadStreak:    4,
		LastContext:     90000,
		CacheUnknown:    true,
	}
	cold, reason := ColdDecision(ColdSnapshot{
		PendingCompact: session.PendingColdFold,
		CompactedAt:    session.CompactedAt,
		LastUsageAt:    session.LastUsageAt,
		NoReadStreak:   session.NoReadStreak,
		LastContext:    session.LastContext,
		CacheUnknown:   session.CacheUnknown,
	}, cfg, now)
	if cold || reason != "" {
		t.Fatalf("unknown cache looked cold: %v %q", cold, reason)
	}
	session.CacheUnknown = false
	if cold, reason = ColdDecision(ColdSnapshot{
		LastUsageAt: now.Add(-time.Hour), NoReadStreak: 4, LastContext: 90000,
	}, cfg, now); !cold || reason != ColdReasonIdle {
		t.Fatalf("known idle not cold: %v %q", cold, reason)
	}
	if cold, reason = ColdDecision(ColdSnapshot{
		LastUsageAt: now, NoReadStreak: 2, LastContext: 90000,
	}, cfg, now); !cold || reason != ColdReasonNoRead {
		t.Fatalf("known no-read not cold: %v %q", cold, reason)
	}
	// Explicit PostCompact still works even while usage is unknown.
	if cold, reason = ColdDecision(ColdSnapshot{
		PendingCompact: true, CompactedAt: now, CacheUnknown: true,
	}, cfg, now); !cold || reason != ColdReasonCompact {
		t.Fatalf("explicit compact lost: %v %q", cold, reason)
	}
	// A single miss (streak 1) is not enough.
	if cold, _ = ColdDecision(ColdSnapshot{
		LastUsageAt: now, NoReadStreak: 1, LastContext: 90000,
	}, cfg, now); cold {
		t.Fatal("single miss counted as cold")
	}
}

func TestPolicy200kPressure(t *testing.T) {
	cfg := policyTestConfig()
	for _, tc := range []struct {
		name                                   string
		window, actual, forward, growth, limit int
		want                                   bool
	}{
		{"explicit boundary", 200000, 159000, 159000, 1000, 160000, true},
		{"explicit below", 200000, 159000, 159000, 999, 160000, false},
		{"unknown with calibration", 0, 158000, 79000, 1000, 160000, true},
		{"unknown below", 0, 158000, 79000, 999, 160000, false},
		{"unknown without calibration", 0, 161000, 0, 0, 0, false},
		{"explicit larger window", 272000, 161000, 161000, 0, 244800, false},
		{"explicit smaller window", 100000, 90000, 90000, 0, 90000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := policyInputAt(tc.actual)
			in.Window = tc.window
			in.Estimate = Estimate{Est: tc.forward + tc.growth + 1, Actual: tc.actual, ForwardEst: tc.forward, Growth: tc.growth}
			in.PendingNet = 3500
			b, d := DecidePolicy(cfg, in)
			if b.CommitNew != tc.want || (d.PolicyReason == PolicyWindowEmergency) != tc.want || d.WindowEmergencyToken != tc.limit || d.Window != tc.window {
				t.Fatalf("budget=%+v decision=%+v", b, d)
			}
		})
	}
}
