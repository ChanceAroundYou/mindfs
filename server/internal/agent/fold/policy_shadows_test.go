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
