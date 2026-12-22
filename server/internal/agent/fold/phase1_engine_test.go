package fold

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func phase1Body(items ...string) []byte {
	raw, err := json.Marshal(items)
	if err != nil {
		panic(err)
	}
	return append(append([]byte(`{"items":`), raw...), '}')
}

func phase1Item(ch byte, n int) string { return strings.Repeat(string(ch), n) }

func phase1Config() Config {
	return Config{
		Mode:             ModeOn,
		RailTokens:       1000,
		ColdRailTokens:   500,
		KeepRounds:       0,
		KeepTailTokens:   1 << 30,
		MinBlockTokens:   10,
		LargeBlockTokens: 1 << 30,
		MinFoldBytes:     1,
		MaxFoldBytes:     0,
		NetSavingsTokens: 8192,
		BatchInterval:    10,
		CacheTTLSeconds:  300,
	}
}

func phase1Session() *Session {
	return &Session{Commits: NewCommits(), Batch: NewBatchState(0, false)}
}

func TestEngineAccumulatesNetSavingsAndAvoidsDoubleCounting(t *testing.T) {
	dir := t.TempDir()
	engine := NewEngine(phase1Config(), &fakeAdapter{},
		NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase1Session()
	itemA := phase1Item('a', 20000)
	bodyA := phase1Body(itemA)

	first, err := engine.Fold(Request{Body: bodyA, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if first.Folded || first.NewBlocks != 0 || string(first.Body) != string(bodyA) {
		t.Fatalf("small first candidate folded: %+v", first)
	}
	if first.Verdict.Reason != GateBatchPending || first.PolicyReason != PolicyBatchPending {
		t.Fatalf("verdict = %q policy=%q", first.Verdict.Reason, first.PolicyReason)
	}
	if first.DelayReason != DelayBelowNetSavings {
		t.Fatalf("delay = %q", first.DelayReason)
	}
	if first.PendingCandidates != 1 || first.PendingNetTokens <= 0 || first.PendingNetTokens >= 8192 {
		t.Fatalf("pending = %d/%d", first.PendingNetTokens, first.PendingCandidates)
	}
	// Re-evaluating the same request must replace the active set, not add it
	// a second time.
	second, err := engine.Fold(Request{Body: bodyA, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if second.PendingNetTokens != first.PendingNetTokens || second.PendingCandidates != 1 {
		t.Fatalf("double counted pending: first=%d second=%d", first.PendingNetTokens, second.PendingNetTokens)
	}
	if second.RequestsSinceCommit != first.RequestsSinceCommit+1 {
		t.Fatalf("interval clock = %d want %d", second.RequestsSinceCommit, first.RequestsSinceCommit+1)
	}

	// A second small candidate pushes the accumulated net saving over 8K. The
	// first commit in the epoch needs no interval wait.
	twoItems := phase1Body(itemA, phase1Item('b', 20000))
	third, err := engine.Fold(Request{Body: twoItems, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !third.Folded || third.NewBlocks != 2 || third.PolicyReason != PolicyNetSavings {
		t.Fatalf("accumulated fold = %+v", third)
	}
	if third.NewNetTokens < 8192 || third.NewNetTokens > 10000 {
		t.Fatalf("new net = %d", third.NewNetTokens)
	}
	if third.PendingCandidates != 2 {
		t.Fatalf("trigger diagnostics should include accumulated candidates, got %d", third.PendingCandidates)
	}
	if third.EarliestModified <= 0 || third.EarliestModified >= len(twoItems) {
		t.Fatalf("earliest modified = %d", third.EarliestModified)
	}
	if strings.Count(string(third.Body), PointerMarker) != 2 {
		t.Fatalf("folded body missing pointers: %s", third.Body)
	}
	if got := session.Batch.RequestsSinceCommit; got != 0 {
		t.Fatalf("commit did not reset interval clock: %d", got)
	}
	if !session.Batch.HasCommitted || len(session.Batch.Pending) != 0 {
		t.Fatalf("batch state after commit = %+v", session.Batch)
	}
}

func TestEngineStickyReuseWhileNewBatchDefers(t *testing.T) {
	dir := t.TempDir()
	engine := NewEngine(phase1Config(), &fakeAdapter{},
		NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase1Session()
	a, b, c := phase1Item('a', 20000), phase1Item('b', 20000), phase1Item('c', 20000)
	bodyAB := phase1Body(a, b)
	out, err := engine.Fold(Request{Body: bodyAB, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil || out.NewBlocks != 2 {
		t.Fatalf("setup fold: %+v err=%v", out, err)
	}

	bodyABC := phase1Body(a, b, c)
	next, err := engine.Fold(Request{Body: bodyABC, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if next.NewBlocks != 0 || next.StickyBlocks != 2 {
		t.Fatalf("sticky/new blocks = %d/%d", next.NewBlocks, next.StickyBlocks)
	}
	if next.StickyNetTokens <= 0 || next.NewNetTokens != 0 {
		t.Fatalf("net sticky/new = %d/%d", next.StickyNetTokens, next.NewNetTokens)
	}
	if next.PolicyReason != PolicyBatchPending || next.DelayReason == "" {
		t.Fatalf("new candidate should defer: policy=%q delay=%q", next.PolicyReason, next.DelayReason)
	}
	if next.PendingCandidates != 1 || next.PendingNetTokens <= 0 || next.PendingNetTokens >= 8192 {
		t.Fatalf("pending only covers new block: %d/%d", next.PendingNetTokens, next.PendingCandidates)
	}
	if strings.Count(string(next.Body), PointerMarker) != 2 {
		t.Fatalf("sticky blocks were not rendered: %s", next.Body)
	}
	if !strings.Contains(string(next.Body), c) {
		t.Fatal("deferred new block was modified")
	}

	// The committed sticky blocks must not trigger an immediate replay fold.
	again, err := engine.Fold(Request{Body: bodyAB, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if again.NewBlocks != 0 || again.StickyBlocks != 2 || again.FoldedTokens == 0 {
		t.Fatalf("sticky replay = %+v", again)
	}
}

func TestEngineColdIsBatchedAndUnknownIsConservative(t *testing.T) {
	dir := t.TempDir()
	cfg := phase1Config()
	cfg.RailTokens = 20000 // keep body below the hot rail so cold rail is observable
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	item := phase1Item('z', 20000)
	body := phase1Body(item)
	now := time.Now()
	session := &Session{
		Commits:      NewCommits(),
		Batch:        NewBatchState(0, false),
		NoReadStreak: 2,
		LastContext:  100000,
		LastUsageAt:  now.Add(-time.Hour),
	}
	out, err := engine.Fold(Request{Body: body, Session: session, Now: now, FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Cold != true || out.ColdReason == "" {
		t.Fatalf("expected cold signal: %+v", out)
	}
	if out.Folded || out.Verdict.Reason != GateBatchPending {
		t.Fatalf("cold small block should wait for net savings: %+v", out)
	}
	// Unknown cache state makes a long idle gap and prior miss non-evidence.
	unknown := &Session{
		Commits:      NewCommits(),
		Batch:        NewBatchState(0, false),
		NoReadStreak: 5,
		LastContext:  100000,
		LastUsageAt:  now.Add(-time.Hour),
		CacheUnknown: true,
	}
	blocked, err := engine.Fold(Request{Body: body, Session: unknown, Now: now, FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if blocked.Cold || blocked.Verdict.Reason != GateBelowRail {
		t.Fatalf("unknown cache used cold rail: %+v", blocked)
	}

	// Two larger candidates clear both the cold rail and net threshold.
	largeBody := phase1Body(phase1Item('q', 20000), phase1Item('r', 20000))
	folded, err := engine.Fold(Request{Body: largeBody, Session: session, Now: now, FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !folded.Folded || folded.NewBlocks != 2 || folded.PolicyReason != PolicyCold {
		t.Fatalf("cold fold = %+v", folded)
	}
}

func TestEngineEmergencyWindowAndLargeBlockBypass(t *testing.T) {
	cfg := phase1Config()
	cfg.ColdRailTokens = 1 << 30
	dir := t.TempDir()
	// fakeAdapter.Window must be extended by a small wrapper for the window case.
	windowAdapter := &phase1WindowAdapter{fakeAdapter: &fakeAdapter{}, window: 2000}
	engine := NewEngine(cfg, windowAdapter,
		NewArchiveStore(dir, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	session := phase1Session()
	// 20000 chars is ~5000 est tokens, above both rail 1000 and 2000*0.9; disable
	// large-block threshold so the window path is the thing under test.
	cfg.LargeBlockTokens = 1 << 30
	engine.cfg.LargeBlockTokens = 1 << 30
	body := phase1Body(phase1Item('w', 20000), phase1Item('x', 20000))
	out, err := engine.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	// Window emergency (90% of 2000 = 1800) bypasses net/interval even with one
	// candidate still under the 8K net threshold; two candidates pass anyway.
	if !out.Folded || out.WindowEmergencyToken != 1800 || out.PolicyReason != PolicyWindowEmergency {
		t.Fatalf("window emergency = %+v", out)
	}

	// Large block still bypasses even with cold and batch interval exhausted.
	cfg2 := phase1Config()
	cfg2.RailTokens = 1 << 30
	cfg2.ColdRailTokens = 1 << 30
	cfg2.NetSavingsTokens = 1 << 30
	cfg2.LargeBlockTokens = 100
	engine2 := NewEngine(cfg2, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	s2 := phase1Session()
	s2.Batch.HasCommitted = true
	s2.Batch.RequestsSinceCommit = 1
	largeOut, err := engine2.Fold(Request{Body: body, Session: s2, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !largeOut.Folded || largeOut.PolicyReason != PolicyLargeBlock {
		t.Fatalf("large block = %+v", largeOut)
	}
}

type phase1WindowAdapter struct {
	*fakeAdapter
	window int
}

func (p *phase1WindowAdapter) Window(string) int { return p.window }

func TestEngineFailureFallbackAndPendingRetry(t *testing.T) {
	// Splice failure: body unchanged, no commit recorded, pending can retry.
	cfg := phase1Config()
	cfg.NetSavingsTokens = 1
	cfg.BatchInterval = 1
	body := phase1Body(phase1Item('s', 20000))
	session := phase1Session()
	bad := NewEngine(cfg, &fakeAdapter{spliceErr: true},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	out, err := bad.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err == nil {
		t.Fatal("expected splice error")
	}
	if out.Folded || out.NewNetTokens != 0 || out.EarliestModified != -1 || string(out.Body) != string(body) {
		t.Fatalf("failure fallback = %+v", out)
	}
	if session.Commits.Len() != 0 || len(session.Batch.Pending) != 1 {
		t.Fatalf("failure state commits=%d pending=%d", session.Commits.Len(), len(session.Batch.Pending))
	}
	// Verification failure behaves the same.
	broken := NewEngine(cfg, &fakeAdapter{breakPairing: true},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	out2, err := broken.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err == nil {
		t.Fatal("expected verify error")
	}
	if out2.Folded || out2.NewNetTokens != 0 || string(out2.Body) != string(body) {
		t.Fatalf("verify fallback = %+v", out2)
	}

	// Archive failure: the block is skipped, body unchanged and nothing commits.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := writeSmallFile(blocker); err != nil {
		t.Fatal(err)
	}
	archiveFail := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(blocker, time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	out3, err := archiveFail.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if out3.Folded || out3.ArchiveFailures == 0 || string(out3.Body) != string(body) || out3.NewNetTokens != 0 {
		t.Fatalf("archive fallback = %+v", out3)
	}
	if session.Commits.Len() != 0 {
		t.Fatalf("archive failure committed %d blocks", session.Commits.Len())
	}
	// Once the archive is healthy the same pending block folds.
	good := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	recovered, err := good.Fold(Request{Body: body, Session: session, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !recovered.Folded || recovered.NewBlocks != 1 || recovered.NewNetTokens <= 0 {
		t.Fatalf("pending retry = %+v", recovered)
	}
}

func TestEnginePreviewParityAndIsolation(t *testing.T) {
	cfg := phase1Config()
	cfg.NetSavingsTokens = 1
	cfg.BatchInterval = 1
	body := phase1Body(phase1Item('p', 20000), phase1Item('v', 20000), phase1Item('y', 20000))
	engine := NewEngine(cfg, &fakeAdapter{},
		NewArchiveStore(t.TempDir(), time.Hour, DefaultMaxArchiveBytes), NewPointerCache())
	actualSession := phase1Session()
	actual, err := engine.Fold(Request{Body: body, Session: actualSession, Now: time.Now(), FoldAllowed: true})
	if err != nil {
		t.Fatal(err)
	}
	previewSession := phase1Session()
	preview, err := engine.Fold(Request{Body: body, Session: previewSession, Now: time.Now(), Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.NewBlocks != actual.NewBlocks || preview.StickyBlocks != actual.StickyBlocks {
		t.Fatalf("preview blocks %d/%d actual %d/%d", preview.StickyBlocks, preview.NewBlocks, actual.StickyBlocks, actual.NewBlocks)
	}
	if preview.PolicyReason != actual.PolicyReason || preview.DelayReason != actual.DelayReason ||
		preview.NewNetTokens != actual.NewNetTokens || preview.EarliestModified != actual.EarliestModified ||
		preview.PendingNetTokens != actual.PendingNetTokens || preview.PendingCandidates != actual.PendingCandidates {
		t.Fatalf("preview %+v != actual %+v", preview, actual)
	}
	if preview.Folded || string(preview.Body) != string(body) {
		t.Fatalf("preview mutated body: %+v", preview)
	}
	// Preview used a separate session: it must not leak commitments or batch
	// state into the real session.
	if actualSession.Batch.RequestsSinceCommit != 0 || !actualSession.Batch.HasCommitted {
		t.Fatalf("actual batch = %+v", actualSession.Batch)
	}
	if previewSession.Batch.RequestsSinceCommit != 0 || !previewSession.Batch.HasCommitted {
		t.Fatalf("preview batch = %+v", previewSession.Batch)
	}
	// Sessions do not share pending sets.
	other := phase1Session()
	other.Batch.ReplacePending(map[PointerCacheKey]int{{9, 9}: 1})
	if len(actualSession.Batch.Pending) != 0 || len(previewSession.Batch.Pending) != 0 {
		t.Fatal("batch state shared between sessions")
	}
}

func writeSmallFile(path string) error {
	return os.WriteFile(path, []byte("block"), 0o600)
}
