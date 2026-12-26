package fold

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPolicyShadowsCompareOneSnapshot(t *testing.T) {
	cfg := phase1Config()
	cfg.RailTokens = 100000
	cfg.MinFoldBytes = 1
	cfg.windowPolicy = policyForWindow("responses", 272000)
	window := WindowResolution{Tokens: 272000, Source: WindowSourceAdapter}
	session := &Session{LastContext: 90000, LastCacheRead: 10000, CacheState: CacheHot}
	in := PolicyInput{
		Estimate: Estimate{Est: 90000}, Current: 90000, Window: 272000,
		PendingNet: 9000, PendingCandidates: 1,
	}
	items := []selectionItem{{start: 80000, width: 16000, net: 9000}}
	stats := comparePolicyShadows(cfg, in, window, 100000, session, items, nil)
	if stats.Lane != "ordinary" || stats.Baseline.NewBlocks != 0 ||
		stats.DefaultRail.NewBlocks != 1 || stats.DefaultRail.RailTokens != cfg.windowPolicy.rail ||
		stats.PressureMinNet != nil {
		t.Fatalf("ordinary comparison: %+v", stats)
	}

	in.Estimate.Est, in.Current, in.PendingNet = 245000, 245000, 3000
	items[0].net = 3000
	stats = comparePolicyShadows(cfg, in, window, 100000, session, items, nil)
	if stats.Lane != "pressure" || stats.DefaultRail != nil || stats.Baseline.NewBlocks != 1 ||
		stats.PressureMinNet.NewBlocks != 0 || stats.PressureMinNet.MinNetTokens != 4096 ||
		stats.PressureMinNet.DelayReason != DelayBelowNetSavings {
		t.Fatalf("pressure comparison: %+v", stats)
	}

	in.Estimate.Est, in.Current, in.PendingNet = 120000, 120000, 9000
	items[0].net = 9000
	profile := &rebuildProfile{
		body:   []byte(strings.Repeat("x", 100000)),
		blocks: []Block{{Span: Span{Start: 97000, End: 100000}, NonText: true}},
	}
	stats = comparePolicyShadows(cfg, in, window, 100000, session, items, profile)
	if stats.Baseline.RebuildSource != RebuildSourceNonTextUnknown ||
		stats.NonTextUpperBound.RebuildSource != RebuildSourceNonTextWindowCeiling ||
		stats.NonTextUpperBound.RebuildTokens != window.Tokens || stats.NonTextUpperBound.NewBlocks != 0 {
		t.Fatalf("nontext comparison: %+v", stats)
	}

	fallback := WindowResolution{Tokens: window.Tokens, Source: WindowSourceFallback}
	stats = comparePolicyShadows(cfg, in, fallback, 100000, session, items, profile)
	if stats.NonTextUpperBound != nil || !slices.Contains(stats.UnavailableVariants, "nontext_upper_bound") {
		t.Fatalf("unknown window ceiling trial did not report unavailable: %+v", stats)
	}

	in.Estimate.Est, in.Current = 90000, 90000
	profile.blocks[0].Span = Span{Start: 20000, End: 60000}
	stats = comparePolicyShadows(cfg, in, window, 100000, session, items, profile)
	if stats.Baseline.NewBlocks != 0 || stats.DefaultRail.NewBlocks != 0 ||
		stats.DefaultRail.SelectionRejections.NonTextOnlyPrefix != 1 ||
		stats.DefaultRailNonTextPrefix == nil || stats.DefaultRailNonTextPrefix.NewBlocks != 1 ||
		stats.DefaultRailNonTextPrefix.RebuildSource != RebuildSourceNonTextPrefixModelUpper ||
		!slices.Contains(stats.EquivalentVariants, "nontext_prefix_model") {
		t.Fatalf("default rail plus prefix comparison: %+v", stats)
	}

	in.Estimate.Est, in.Current = 30000, 30000
	stats = comparePolicyShadows(cfg, in, window, 100000, session, items, profile)
	if stats.DefaultRail != nil || !slices.Contains(stats.EquivalentVariants, "default_rail") ||
		stats.SkippedReason != "" {
		t.Fatalf("equivalent comparison: %+v", stats)
	}

	stats = comparePolicyShadows(cfg, in, window, 100000, session, make([]selectionItem, shadowMaxCandidates+1), nil)
	if stats.SkippedReason != "candidate_limit" || stats.Baseline != nil {
		t.Fatalf("work cap: %+v", stats)
	}
}

type shadowResponsesAdapter struct{ *fakeAdapter }

func (*shadowResponsesAdapter) Name() string { return "responses" }

func TestPolicyShadowsNeverApplyCounterfactual(t *testing.T) {
	cfg := phase1Config()
	cfg.RailTokens = 100000
	body := phase1Body(phase1Item('a', 48000))
	for _, preview := range []bool{false, true} {
		dir := t.TempDir()
		session := phase1Session()
		session.LastContext, session.LastCacheRead, session.CacheState = 90000, 10000, CacheHot
		e := NewEngine(cfg, &shadowResponsesAdapter{&fakeAdapter{}}, NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
		out, err := e.Fold(Request{
			Body: body, Session: session, FoldAllowed: true, Preview: preview,
			LastActual: 90000, LastForwardEst: 12000, WindowTokens: CodexFallbackWindow,
			ObservePolicyShadows: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.PolicyShadows == nil || out.PolicyShadows.DefaultRail == nil || out.PolicyShadows.DefaultRail.NewBlocks != 1 {
			t.Fatalf("preview=%t counterfactual did not reach selection: %+v", preview, out.PolicyShadows)
		}
		if out.Folded || string(out.Body) != string(body) || session.Commits.Len() != 0 || session.Batch.TriggerLatched ||
			session.Batch.HasCommitted || session.Batch.RequestsSinceCommit != 1 || out.Verdict.Reason != GateBelowRail {
			t.Fatalf("preview=%t counterfactual affected actual out=%+v batch=%+v", preview, out, session.Batch)
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 0 {
			t.Fatalf("preview=%t counterfactual archived files: %v err=%v", preview, files, err)
		}
	}
}

func TestPolicyShadowsKeepCheapVariantsWhenDistributionOverBudget(t *testing.T) {
	cfg := phase1Config()
	cfg.RailTokens, cfg.MinFoldBytes = 100000, 1
	cfg.windowPolicy = policyForWindow("responses", CodexFallbackWindow)
	window := WindowResolution{Tokens: CodexFallbackWindow, Source: WindowSourceObserved}
	session := &Session{LastContext: 90000, LastCacheRead: 10000, CacheState: CacheHot}
	in := PolicyInput{
		Estimate: Estimate{Est: 110000}, Current: 110000, Window: window.Tokens,
		PendingNet: 20000, PendingCandidates: 10,
	}
	const bodyBytes = shadowMaxWorkBytes + 1
	items := make([]selectionItem, 20)
	for i := range items {
		items[i] = selectionItem{start: 20000 + i*10000, width: 10000, net: 9000}
	}
	profile := &rebuildProfile{
		body:   []byte(strings.Repeat("x", bodyBytes)),
		blocks: []Block{{Span: Span{Start: 0, End: 10000}, NonText: true}},
	}
	stats := comparePolicyShadows(cfg, in, window, bodyBytes, session, items, profile)
	if stats.SkippedReason != "" || stats.Baseline == nil || stats.Baseline.SelectionRejections.NonTextOnlyPrefix != len(items) ||
		stats.SkippedVariants["nontext_prefix_model"] != "estimated_work_limit" || stats.NonTextUpperBound == nil {
		t.Fatalf("nontext lanes did not preserve cheap evidence: %+v", stats)
	}
	in.Estimate.Est, in.Current = 240000, 240000
	stats = comparePolicyShadows(cfg, in, window, bodyBytes, session, items, profile)
	if stats.SkippedReason != "" || stats.Baseline == nil || stats.Lane != "pressure" || len(stats.SkippedVariants) != 0 {
		t.Fatalf("pressure paid for a distribution estimate: %+v", stats)
	}
}

func TestPolicyShadowCandidateLimitIgnoresSticky(t *testing.T) {
	candidates := make([]Candidate, shadowMaxCandidates+30)
	probes := make([]candidateProbe, len(candidates))
	for i := range candidates {
		candidates[i] = Candidate{
			Committed: i != 0,
			Result:    Result{Parts: []Span{{Start: i * 4000, End: (i + 1) * 4000}}},
		}
		probes[i] = candidateProbe{ok: true, net: 1000}
	}
	got := buildSelectionItemsLimited(candidates, nil, probes, shadowMaxCandidates)
	if len(got) != 1 || got[0].index != 0 {
		t.Fatalf("sticky blocks used active shadow budget: %+v", got)
	}
}

// Multiple suffixes share the same body geometry. Only the cut point moves.
func TestShadowDistributionScansBodyOnce(t *testing.T) {
	body := []byte(strings.Repeat("a", 1<<20))
	blocks := []Block{{Span: Span{Start: 0, End: 100}, NonText: true}}
	shape := scanPolicyShadowProfile(len(body), blocks)
	work := &policyShadowWork{}
	p := &rebuildProfile{body: body, blocks: blocks, shadowPrefixModel: true, shadowShape: &shape, shadowWork: work}
	s := &Session{LastContext: 90000, LastCacheRead: 80000, CacheState: CacheHot}
	for i := 0; i < 40; i++ {
		cut := 20000 + i*20000
		cost, prefix, source, ok := estimateRebuildTokensWithProfile(len(body), cut, 9000, s, p)
		if !ok || source != RebuildSourceNonTextPrefixModelUpper || cost != max(0, 80000-prefix) || prefix < cut*90000/len(body)-20 || prefix > cut*90000/len(body)+20 {
			t.Fatalf("cut %d cost %d prefix %d source %q budget %s", cut, cost, prefix, source, work.reason)
		}
	}
	if work.bytes != len(body) {
		t.Fatalf("scanned %d bytes, want %d", work.bytes, len(body))
	}
	if _, _, _, ok := estimateRebuildTokensWithProfile(len(body), 20, 9000, s, p); ok {
		t.Fatal("cached distribution crossed non-text boundary")
	}
}
