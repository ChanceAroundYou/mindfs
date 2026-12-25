package fold

import (
	"os"
	"strings"
	"testing"
	"time"
)

func policyInputAt(projected int) PolicyInput {
	return PolicyInput{
		Estimate:            Estimate{Est: 1000, Growth: 0},
		Current:             projected,
		PendingNet:          10000,
		PendingCandidates:   1,
		RequestsSinceCommit: 1,
		HasCommitted:        true,
	}
}

func TestPolicySeparatesRailAndColdTriggerHysteresis(t *testing.T) {
	cfg := phase1Config()
	cfg.RailTokens = 1000
	cfg.ColdRailTokens = 600
	cfg.BatchInterval = 1
	batch := NewBatchState(0, true)

	hot, decision := DecidePolicy(cfg, policyInputAt(1050))
	batch.NotePolicyHysteresis(decision)
	if !decision.TriggerLatched || decision.ColdTriggerLatched || decision.Decision != GateFold {
		t.Fatalf("hot trigger = %+v", decision)
	}
	if !hot.CommitNew || hot.MinNetTokens != cfg.NetSavingsTokens {
		t.Fatalf("hot budget should carry net floor: %+v", hot)
	}
	// Inside the 10% release band the rail stays latched.
	in := policyInputAt(950)
	in.TriggerLatched = batch.TriggerLatched
	in.ColdTriggerLatched = batch.ColdTriggerLatched
	_, held := DecidePolicy(cfg, in)
	batch.NotePolicyHysteresis(held)
	if !held.TriggerLatched || held.Decision != GateFold {
		t.Fatalf("release-band trigger dropped early: %+v", held)
	}
	in = policyInputAt(890)
	in.TriggerLatched = batch.TriggerLatched
	in.ColdTriggerLatched = batch.ColdTriggerLatched
	_, released := DecidePolicy(cfg, in)
	batch.NotePolicyHysteresis(released)
	if released.TriggerLatched || released.Decision != GateBelowRail {
		t.Fatalf("released trigger = %+v", released)
	}

	// Cold trigger latch must not arm the hotter rail on a later hot request.
	coldInput := policyInputAt(650)
	coldInput.Cold = true
	coldBudget, cold := DecidePolicy(cfg, coldInput)
	batch.NotePolicyHysteresis(cold)
	if cold.Decision != GateFold || cold.PolicyReason != PolicyCold || cold.TriggerLatched || !cold.ColdTriggerLatched {
		t.Fatalf("cold trigger = %+v", cold)
	}
	if coldBudget.MinNetTokens != 0 {
		t.Fatalf("cold protection should bypass hot net floor: %+v", coldBudget)
	}
	emergencyInput := policyInputAt(1440)
	emergencyInput.Window = 1600
	emergencyBudget, emergency := DecidePolicy(cfg, emergencyInput)
	if emergency.PolicyReason != PolicyWindowEmergency || emergencyBudget.MinNetTokens != 0 {
		t.Fatalf("window emergency = %+v %+v", emergency, emergencyBudget)
	}
	largeInput := policyInputAt(650)
	largeInput.LargeBlock = true
	largeBudget, large := DecidePolicy(cfg, largeInput)
	if large.PolicyReason != PolicyLargeBlock || largeBudget.MinNetTokens != 0 {
		t.Fatalf("large block = %+v %+v", large, largeBudget)
	}
	next := policyInputAt(950)
	next.TriggerLatched = batch.TriggerLatched
	next.ColdTriggerLatched = batch.ColdTriggerLatched
	budget, out := DecidePolicy(cfg, next)
	if out.Decision != GateBelowRail || out.TriggerLatched || out.ColdTriggerLatched {
		t.Fatalf("cold latch armed hot rail: %+v budget=%+v", out, budget)
	}
}

func TestPolicyFallbackTargetHysteresisAndWindow(t *testing.T) {
	cfg := phase1Config()
	cfg.KeepTailTokens = 20000
	// A smaller window clamps the desired target, but lowering waits for the
	// projected context to come inside the release band.
	if got := policyFallbackTarget(cfg, 16000, 15000, 20000); got != 20000 {
		t.Fatalf("target fell early = %d", got)
	}
	if got := policyFallbackTarget(cfg, 16000, 9900, 20000); got != 8000 {
		t.Fatalf("target did not fall in band = %d", got)
	}
	// Raising the target applies immediately.
	if got := policyFallbackTarget(cfg, 0, 15000, 8000); got != 20000 {
		t.Fatalf("rising target delayed = %d", got)
	}
	if got := policyFallbackTarget(cfg, 100000, 15000, 20000); got != 20000 {
		t.Fatalf("large window clamped target = %d", got)
	}
	// An unmeasured request preserves the established target.
	in := PolicyInput{Estimate: Estimate{}, PreviousFallback: 8000, Window: 16000}
	_, decision := DecidePolicy(cfg, in)
	if decision.Decision != GateUnmeasured || decision.FallbackTarget != 8000 {
		t.Fatalf("unmeasured fallback = %+v", decision)
	}
}

func TestEngineWindowResolutionPrefersClientThenConfig(t *testing.T) {
	adapter := &phase1WindowAdapter{fakeAdapter: &fakeAdapter{}, window: 100000}
	cfg := phase1Config()
	cfg.WindowTokens = 40000
	engine := NewEngine(cfg, adapter, nil, nil)
	if got := engine.effectiveWindow(Request{}, "m"); got != 40000 {
		t.Fatalf("config window = %d", got)
	}
	if got := engine.effectiveWindow(Request{WindowTokens: 32000}, "m"); got != 32000 {
		t.Fatalf("client window precedence = %d", got)
	}
	cfg.WindowTokens = 0
	engine = NewEngine(cfg, adapter, nil, nil)
	if got := engine.effectiveWindow(Request{}, "m"); got != 100000 {
		t.Fatalf("adapter window = %d", got)
	}
}

func selectionCandidates() ([]Candidate, []bool, []candidateProbe) {
	items := []string{"a", "b"}
	candidates := make([]Candidate, len(items))
	probes := make([]candidateProbe, len(items))
	starts := []int{1000, 90000}
	widths := []int{40000, 13000}
	tokens := []int{10500, 3300}
	for i := range items {
		candidates[i] = Candidate{Result: Result{
			Parts:  []Span{{Start: starts[i], End: starts[i] + widths[i]}},
			Tokens: tokens[i],
		}}
		probes[i] = candidateProbe{ok: true, width: widths[i]}
	}
	return candidates, make([]bool, len(items)), probes
}

func TestSelectNetBenefitHonoursFinalNetFloor(t *testing.T) {
	candidates, used, probes := selectionCandidates()
	probes[0].net = 6995 // pair = 10240
	probes[1].net = 3245 // suffix alone below 8192, higher score without floor
	session := &Session{LastContext: 10000, LastCacheRead: 10000}
	budget := Budget{CommitNew: true, MinNetTokens: 8192}
	res := selectNetBenefit(
		buildSelectionItems(candidates, used, probes), 100000, session, budget, nil,
	)
	if res.Rejected || res.NetTokens != 10240 || len(res.Picked) != 2 {
		t.Fatalf("selection = %+v", res)
	}
	if res.NetTokens < 8192 {
		t.Fatalf("selected below-floor combination: %+v", res)
	}

	// When no suffix reaches the floor the batch delays instead of committing a
	// small net saving just because it has the best score.
	probes[0].net = 4000
	probes[1].net = 3245
	res = selectNetBenefit(
		buildSelectionItems(candidates, used, probes), 100000, session, budget, nil,
	)
	if !res.Rejected || len(res.Picked) != 0 || res.DelayReason != DelayBelowNetSavings {
		t.Fatalf("below-floor rejection = %+v", res)
	}
}

func TestEngineRenderedNetDropRejectsWholeBatch(t *testing.T) {
	dir := t.TempDir()
	store := NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes)
	cfg := phase1Config()
	cfg.RailTokens = 1
	cfg.NetSavingsTokens = 9000
	cfg.BatchInterval = 1
	engine := NewEngine(cfg, &fakeAdapter{}, store, NewPointerCache())
	session := phase1Session()
	itemA := phase1Item('a', 24000)
	itemB := phase1Item('b', 24000)
	body := phase1Body(itemA, itemB)
	store.RecordFailure(itemA)
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Folded || out.NewBlocks != 0 || out.NewNetTokens != 0 || string(out.Body) != string(body) {
		t.Fatalf("partial archive failure committed: %+v", out)
	}
	if out.ArchiveFailures != 1 || out.DelayReason != DelayBelowNetSavings || out.PolicyReason != PolicyBatchPending {
		t.Fatalf("diagnostics = %+v", out)
	}
	if session.Commits.Len() != 0 || session.Batch.HasCommitted {
		t.Fatalf("partial batch was committed: commits=%d", session.Commits.Len())
	}
}

func TestRebuildProfileUsesBlocksStickyAndReportsMissing(t *testing.T) {
	body := []byte(strings.Repeat("x", 80000))
	session := &Session{LastContext: 10000, LastCacheRead: 5000}
	blocks := []Block{{Span: Span{Start: 0, End: 40000}}, {Span: Span{Start: 40000, End: 80000}}}
	legacy, _, source, ok := estimateRebuildTokensWithProfile(80000, 40000, 0, session, nil)
	if !ok || source != RebuildSourcePositionUsage {
		t.Fatalf("legacy = %d %q %v", legacy, source, ok)
	}
	plain := &rebuildProfile{body: body, blocks: blocks}
	plainRebuild, _, source, ok := estimateRebuildTokensWithProfile(80000, 40000, 0, session, plain)
	if !ok || source != RebuildSourceBlockDistribution {
		t.Fatalf("block source = %q ok=%v", source, ok)
	}
	sticky := &rebuildProfile{body: body, blocks: blocks, sticky: []rebuildSticky{{span: Span{Start: 0, End: 40000}, tokens: 50}}}
	rebuild, _, source, ok := estimateRebuildTokensWithProfile(80000, 40000, 0, session, sticky)
	if !ok || source != RebuildSourceBlockDistribution {
		t.Fatalf("sticky source = %q ok=%v", source, ok)
	}
	if rebuild <= plainRebuild {
		t.Fatalf("sticky pointer weight not applied: sticky=%d plain=%d", rebuild, plainRebuild)
	}

	nonText := &rebuildProfile{body: body, blocks: []Block{
		{Span: Span{Start: 0, End: 40000}},
		{Span: Span{Start: 40000, End: 80000}, NonText: true},
	}}
	if _, _, source, ok := estimateRebuildTokensWithProfile(80000, 40000, 0, session, nonText); ok || source != RebuildSourceNonTextUnknown {
		t.Fatalf("nontext = %q ok=%v", source, ok)
	}
	inside := &rebuildProfile{body: body, blocks: []Block{{Span: Span{Start: 0, End: 80000}}}}
	if _, _, source, ok := estimateRebuildTokensWithProfile(80000, 40000, 0, session, inside); ok || source != RebuildSourceDistributionUnknown {
		t.Fatalf("inside block = %q ok=%v", source, ok)
	}
	partial := &rebuildProfile{body: body, blocks: blocks, sticky: []rebuildSticky{{span: Span{Start: 0, End: 20000}, tokens: 10}}}
	if _, _, source, ok := estimateRebuildTokensWithProfile(80000, 40000, 0, session, partial); ok || source != RebuildSourceDistributionUnknown {
		t.Fatalf("partial sticky = %q ok=%v", source, ok)
	}
}

func TestNonTextProfileDefersPreviewAndExecutionAlike(t *testing.T) {
	cfg := phase1Config()
	cfg.RailTokens = 1
	cfg.NetSavingsTokens = 1
	body := phase1Body(strings.Repeat("IMAGE", 2000), phase1Item('t', 40000))
	freshSession := func() *Session {
		session := phase1Session()
		session.LastContext = 10000
		session.LastCacheRead = 9000
		return session
	}
	run := func(preview bool, dir string) Outcome {
		engine := NewEngine(cfg, &fakeAdapter{blocks: true},
			NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
		out, err := engine.Fold(Request{
			Body: body, Session: freshSession(), Now: time.Now(), FoldAllowed: true, Preview: preview,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	realDir := t.TempDir()
	real := run(false, realDir)
	previewOut := run(true, t.TempDir())
	for _, out := range []Outcome{real, previewOut} {
		if out.NewBlocks != 0 || out.PolicyReason != PolicyBatchPending ||
			out.DelayReason != DelayRebuildMissing || out.EstimatedRebuildSource != RebuildSourceNonTextUnknown {
			t.Fatalf("nontext defer = %+v", out)
		}
	}
	if real.TriggerLatched != previewOut.TriggerLatched || real.FallbackTarget != previewOut.FallbackTarget ||
		real.Window != previewOut.Window {
		t.Fatalf("preview diverged: real=%+v preview=%+v", real, previewOut)
	}
	if string(real.Body) != string(body) {
		t.Fatal("nontext deferral rewrote body")
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("deferred selection wrote archives: %d", len(entries))
	}
}

// The suffix has 10k tokens, of which 8k were cached. A 6k shrink can
// leave at most 4k to rebuild. Small savings may all be in the fresh tail.
func TestRebuildBoundedByRetainedSuffix(t *testing.T) {
	body := []byte(strings.Repeat("x", 80000))
	profile := &rebuildProfile{body: body, blocks: []Block{{Span: Span{Start: 40000, End: 80000}}}}
	session := &Session{LastContext: 20000, LastCacheRead: 18000}
	for _, tc := range []struct{ net, want int }{{0, 8000}, {1000, 8000}, {6000, 4000}} {
		got, _, _, ok := estimateRebuildTokensWithProfile(len(body), 40000, tc.net, session, profile)
		if !ok || got != tc.want {
			t.Fatalf("net %d: rebuild %d, want %d", tc.net, got, tc.want)
		}
	}
	session.LastContext, session.LastCacheRead = 10000, 9000
	if got, _, _, ok := estimateRebuildTokensWithProfile(len(body), 40000, 6000, session, profile); !ok || got != 2000 {
		t.Fatalf("uncalibrated rebuild: %d", got)
	}
}

// Both reads would save ~23k against a 25k suffix. Losing one archive
// leaves ~11k saved (above the floor), but ~14k to rebuild.
func TestRenderedBatchRejectsLossAfterArchiveFailure(t *testing.T) {
	cfg := phase1Config()
	store := NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes)
	engine := NewEngine(cfg, &fakeAdapter{blocks: true}, store, NewPointerCache())
	session := phase2Session(25000, 25000, 0)
	a, b := phase1Item('a', 50000), phase1Item('b', 50000)
	store.RecordFailure(b)
	body := phase1Body(a, b)
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.ArchiveFailures != 1 || out.Folded || out.NewBlocks != 0 || out.DelayReason != DelayRebuildCost || out.EstimatedNetBenefitTokens >= 0 || session.Batch.HasCommitted {
		t.Fatalf("unprofitable partial batch: failed=%d folded=%v blocks=%d reason=%s benefit=%d", out.ArchiveFailures, out.Folded, out.NewBlocks, out.DelayReason, out.EstimatedNetBenefitTokens)
	}
}
