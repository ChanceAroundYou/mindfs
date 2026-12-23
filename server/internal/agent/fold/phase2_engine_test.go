package fold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func phase2Session(lastContext, cacheRead, cacheCreation int) *Session {
	session := phase1Session()
	session.LastContext = lastContext
	session.LastCacheRead = cacheRead
	session.LastCacheCreation = cacheCreation
	return session
}

// phase2SuffixBody places one early candidate, a large non-foldable filler,
// and two later candidates. The early candidate is expensive to rebuild after
// a cache break; the later pair is not.
func phase2SuffixBody() []byte {
	return phase1Body(
		phase1Item('a', 20000),
		"IMAGE"+phase1Item('i', 600000),
		phase1Item('b', 20000),
		phase1Item('c', 20000),
	)
}

func TestPhase2EstimateRebuildTokensFromPositionUsage(t *testing.T) {
	session := &Session{LastContext: 100000, LastCacheRead: 25000, LastCacheCreation: 5000}
	rebuild, prefix, ok := estimateRebuildTokens(1000, 250, session)
	if !ok || prefix != 25000 || rebuild != 5000 {
		t.Fatalf("estimate = %d/%d/%v, want 5000/25000/true", rebuild, prefix, ok)
	}
	if rebuild, prefix, ok = estimateRebuildTokens(1000, 0, session); !ok || prefix != 0 || rebuild != 30000 {
		t.Fatalf("start estimate = %d/%d/%v, want 30000/0/true", rebuild, prefix, ok)
	}
	if rebuild, prefix, ok = estimateRebuildTokens(1000, 1000, session); !ok || prefix != 100000 || rebuild != 0 {
		t.Fatalf("tail estimate = %d/%d/%v, want 0/100000/true", rebuild, prefix, ok)
	}
	if _, _, ok = estimateRebuildTokens(1000, 250, &Session{LastContext: 100000, CacheUnknown: true, LastCacheRead: 90000}); ok {
		t.Fatal("unknown cache data must not be estimated")
	}
	if _, _, ok = estimateRebuildTokens(1000, 250, &Session{LastContext: 100000}); ok {
		t.Fatal("missing cache counters must not be estimated")
	}
	if _, _, ok = estimateRebuildTokens(0, 0, session); ok {
		t.Fatal("zero-length body must not be estimated")
	}
}

func TestPhase2SelectsNetBenefitSuffixAndCountsRebuildOnce(t *testing.T) {
	cfg := phase1Config()
	cfg.NetSavingsTokens = 8192
	cfg.BatchInterval = 10
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase2Session(100000, 98000, 0)
	body := phase2SuffixBody()

	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Folded || out.NewBlocks != 2 || out.PolicyReason != PolicyNetSavings {
		t.Fatalf("phase 2 fold = %+v", out)
	}
	if out.SelectionStrategy != SelectionStrategyNetBenefit || out.SelectionEvaluations != 3 ||
		out.EstimatedRebuildSource != RebuildSourcePositionUsage {
		t.Fatalf("selection diagnostics = %+v", out)
	}
	if out.EstimatedRebuildTokens <= 0 || out.EstimatedRebuildTokens >= 98000 {
		t.Fatalf("estimated rebuild = %d", out.EstimatedRebuildTokens)
	}
	if out.EstimatedRebuildEarliest != out.EarliestModified || out.EarliestModified <= 600000 {
		t.Fatalf("earliest estimated=%d modified=%d, want the late suffix",
			out.EstimatedRebuildEarliest, out.EarliestModified)
	}
	// Overlapping later candidates share one suffix rebuild cost.
	if out.EstimatedNetBenefitTokens != out.NewNetTokens-out.EstimatedRebuildTokens {
		t.Fatalf("net benefit = %d, new net = %d, rebuild = %d",
			out.EstimatedNetBenefitTokens, out.NewNetTokens, out.EstimatedRebuildTokens)
	}
	if out.EstimatedNetBenefitTokens <= 0 {
		t.Fatalf("selected combination should have positive net benefit: %+v", out)
	}
	if !strings.Contains(string(out.Body), strings.Repeat("a", 20000)) {
		t.Fatal("early candidate should remain unfolded")
	}
	if got := strings.Count(string(out.Body), PointerMarker); got != 2 {
		t.Fatalf("pointers = %d, want 2", got)
	}
}

func TestPhase2FallsBackWhenCacheDataMissing(t *testing.T) {
	cfg := phase1Config()
	cfg.NetSavingsTokens = 8192
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	for _, session := range []*Session{
		phase2Session(100000, 0, 0),
		func() *Session { s := phase2Session(100000, 98000, 0); s.CacheUnknown = true; return s }(),
	} {
		body := phase1Body(phase1Item('a', 20000), phase1Item('b', 20000))
		out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
		if err != nil {
			t.Fatal(err)
		}
		if !out.Folded || out.NewBlocks != 2 {
			t.Fatalf("fallback fold = %+v", out)
		}
		if out.SelectionStrategy != SelectionStrategyPhase1 || out.EstimatedRebuildSource != RebuildSourceNoCacheData {
			t.Fatalf("fallback selection = %+v", out)
		}
		if out.EstimatedRebuildTokens != -1 || out.EstimatedRebuildEarliest != -1 || out.EstimatedNetBenefitTokens != -1 {
			t.Fatalf("missing estimate must stay -1: %+v", out)
		}
	}
}

func TestPhase2NonHotPolicyKeepsPhase1(t *testing.T) {
	cfg := phase1Config()
	cfg.RailTokens = 1_000_000
	cfg.LargeBlockTokens = 100
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase2Session(100000, 98000, 0)
	body := phase1Body(phase1Item('L', 20000))
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Folded || out.PolicyReason != PolicyLargeBlock {
		t.Fatalf("large-block fold = %+v", out)
	}
	if out.SelectionStrategy != SelectionStrategyPhase1 || out.EstimatedRebuildSource != RebuildSourceNonHot ||
		out.EstimatedRebuildTokens != -1 || out.EstimatedNetBenefitTokens != -1 {
		t.Fatalf("non-hot selection = %+v", out)
	}
}

func TestPhase2RejectsNegativeNetCombination(t *testing.T) {
	cfg := phase1Config()
	cfg.NetSavingsTokens = 8192
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase2Session(100000, 60000, 0)
	body := phase1Body(phase1Item('a', 20000), phase1Item('b', 20000))
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Folded || out.NewBlocks != 0 || string(out.Body) != string(body) {
		t.Fatalf("negative benefit folded: %+v", out)
	}
	if out.Verdict.Reason != GateBatchPending || out.PolicyReason != PolicyBatchPending || out.DelayReason != DelayRebuildCost {
		t.Fatalf("verdict=%q policy=%q delay=%q", out.Verdict.Reason, out.PolicyReason, out.DelayReason)
	}
	if out.SelectionStrategy != SelectionStrategyNetBenefit || out.SelectionEvaluations != 2 ||
		out.EstimatedRebuildSource != RebuildSourcePositionUsage {
		t.Fatalf("selection = %+v", out)
	}
	if out.EstimatedRebuildTokens <= 0 || out.EstimatedNetBenefitTokens >= 0 {
		t.Fatalf("estimate/benefit = %d/%d", out.EstimatedRebuildTokens, out.EstimatedNetBenefitTokens)
	}
	if out.PendingCandidates != 2 || len(session.Batch.Pending) != 2 || session.Commits.Len() != 0 {
		t.Fatalf("pending state = %+v commits=%d", session.Batch, session.Commits.Len())
	}
}

func TestPhase2PreviewParityAndNoArchiveWrites(t *testing.T) {
	cfg := phase1Config()
	cfg.NetSavingsTokens = 8192
	body := phase2SuffixBody()
	actualEngine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	actual, err := actualEngine.Fold(Request{Body: body, Session: phase2Session(100000, 98000, 0), Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	previewDir := t.TempDir()
	previewEngine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(previewDir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	previewSession := phase2Session(100000, 98000, 0)
	preview, err := previewEngine.Fold(Request{Body: body, Session: previewSession, Now: time.Now(), Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Folded || string(preview.Body) != string(body) {
		t.Fatalf("preview mutated body: %+v", preview)
	}
	if preview.SelectionStrategy != actual.SelectionStrategy ||
		preview.SelectionEvaluations != actual.SelectionEvaluations ||
		preview.EstimatedRebuildTokens != actual.EstimatedRebuildTokens ||
		preview.EstimatedRebuildSource != actual.EstimatedRebuildSource ||
		preview.EstimatedRebuildEarliest != actual.EstimatedRebuildEarliest ||
		preview.EstimatedNetBenefitTokens != actual.EstimatedNetBenefitTokens {
		t.Fatalf("preview selection %+v != actual %+v", preview, actual)
	}
	if preview.NewBlocks != actual.NewBlocks || preview.NewNetTokens != actual.NewNetTokens ||
		preview.EarliestModified != actual.EarliestModified || preview.PolicyReason != actual.PolicyReason ||
		preview.DelayReason != actual.DelayReason {
		t.Fatalf("preview outcome %+v != actual %+v", preview, actual)
	}
	entries, err := os.ReadDir(previewDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("preview wrote archive entries: %v", entries)
	}
}

func TestPhase2ArchiveFailurePreservesFallback(t *testing.T) {
	cfg := phase1Config()
	cfg.NetSavingsTokens = 8192
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := writeSmallFile(blocker); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(blocker, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase2Session(100000, 98000, 0)
	body := phase2SuffixBody()
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Folded || out.ArchiveFailures == 0 || string(out.Body) != string(body) || session.Commits.Len() != 0 {
		t.Fatalf("archive failure fallback = %+v commits=%d", out, session.Commits.Len())
	}
	if out.SelectionStrategy != SelectionStrategyNetBenefit || out.EstimatedRebuildTokens < 0 {
		t.Fatalf("selection diagnostics = %+v", out)
	}
	if out.PolicyReason == PolicyNetSavings && out.NewBlocks != 0 {
		t.Fatalf("archive failure should not commit: %+v", out)
	}
}
