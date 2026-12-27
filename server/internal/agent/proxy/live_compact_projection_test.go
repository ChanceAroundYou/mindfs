package proxy

import (
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func issuedProjectionFixture(t *testing.T) (*Server, func(string, string) *cacheSampleRequest) {
	t.Helper()
	s, err := NewServerWithLiveCompact(foldTestConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.RegisterThread("probe", "codex-s")
	return s, func(route, msg string) *cacheSampleRequest {
		body := []byte(`{"store":false,"model":"fixture","input":[` + msg + `]}`)
		f, _, _, _, ctx := s.foldRoutedRequest(threadStateKey("probe"), adapterResponses, body, route)
		if string(f) != string(body) || ctx.sample == nil || ctx.sample.probe == nil {
			t.Fatal("missing probe or unexpected rewrite")
		}
		return ctx.sample
	}
}

const probeItem = `{"type":"message","role":"user","content":"hello world"}`

func TestPairedProjectionUsesOnlyFrozenForward(t *testing.T) {
	s, issue := issuedProjectionFixture(t)
	a := issue("one", probeItem)
	if err := s.commitCacheSample(a, usageTotals{Seen: true, InputTokens: 100}); err != nil {
		t.Fatal(err)
	}
	b := issue("one", probeItem+","+probeItem)
	p := b.probe.info
	n, d := (fold.Estimate{Actual: 100, ForwardEst: a.forwardEst}).Scale()
	if p.Reason != "ok" || p.Paired != 100+(b.forwardEst-a.forwardEst)*n/d || p.Tail <= 100 || p.BaseSequence != 1 {
		t.Fatalf("pair %+v", p)
	}
	c := issue("one", probeItem+","+probeItem+","+probeItem)
	if s.commitCacheSample(b, usageTotals{Seen: true, InputTokens: 5000}) == nil || b.probe.info.Acceptance != "stale_sequence" {
		t.Fatal("late response")
	}
	if c.probe.info.BaseSequence != 1 {
		t.Fatal("inflight baseline changed")
	}
	_ = s.commitCacheSample(c, usageTotals{MissingReason: "timeout"})
	d1 := issue("one", probeItem+","+probeItem)
	if d1.probe.info.BaseSequence != 1 || d1.probe.info.Reason != "ok" {
		t.Fatalf("missing gap %+v", d1.probe.info)
	}
	_ = s.commitCacheSample(d1, usageTotals{Seen: true})
	if d1.probe.info.Acceptance != "zero_context" {
		t.Fatal(d1.probe.info)
	}
	changed := issue("one", strings.Replace(probeItem, "hello", "other", 1))
	if changed.probe.info.Reason != "history_changed" {
		t.Fatal(changed.probe.info)
	}
	_ = s.commitCacheSample(changed, usageTotals{Seen: true, InputTokens: 90})
	rerouted := issue("two", probeItem)
	if rerouted.probe.info.BaseSequence != 0 || rerouted.probe.info.Reason != "route_change" {
		t.Fatal(rerouted.probe.info)
	}
	s.SignalCompact("probe")
	if s.commitCacheSample(rerouted, usageTotals{Seen: true, InputTokens: 22}) == nil {
		t.Fatal("compact")
	}
	if after := issue("two", probeItem); after.probe.info.Paired != 0 {
		t.Fatal("epoch leak")
	}
}

func TestProjectionOpaqueAndStaleBinding(t *testing.T) {
	s, issue := issuedProjectionFixture(t)
	a := issue("one", probeItem)
	_ = s.commitCacheSample(a, usageTotals{Seen: true, InputTokens: 111})
	opaque := issue("one", probeItem+`,{"type":"reasoning","encrypted_content":"secret"}`)
	if opaque.probe.info.Reason != "opaque_tail" || opaque.probe.info.Tail != 0 {
		t.Fatal(opaque.probe.info)
	}
	s.RegisterThread("probe", "codex-other")
	if s.commitCacheSample(opaque, usageTotals{Seen: true, InputTokens: 17}) == nil || opaque.probe.info.Acceptance != "stale_owner" {
		t.Fatal(opaque.probe.info)
	}
}

func TestProjectionWindowAndInvalidUsage(t *testing.T) {
	s, issue := issuedProjectionFixture(t)
	a := issue("one", probeItem)
	_ = s.commitCacheSample(a, usageTotals{Seen: true, InputTokens: 101})
	b := issue("one", probeItem)
	key := threadStateKey("probe")
	if !s.ObserveSessionWindow(key, "codex-s", fold.NextWindowGeneration(), 0, 200000, fold.WindowSourceObserved) {
		t.Fatal("window")
	}
	_ = s.commitCacheSample(b, usageTotals{Seen: true, InputTokens: 80})
	c := issue("one", probeItem)
	if b.probe.info.Acceptance != "window_change" || c.probe.info.Reason != "window_change" || c.probe.info.Paired != 0 {
		t.Fatal(b.probe.info, c.probe.info)
	}
	scanner := newUsageScanner()
	scanner.Write([]byte("data: " + `{"usage":{"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":11}}}` + "\n"))
	_ = s.commitCacheSample(c, scanner.Totals())
	if c.probe.info.Acceptance != "invalid_usage" {
		t.Fatal(c.probe.info)
	}
	scanner.interrupted = true
	totals, _ := responseUsageSample(nil, scanner)
	if totals.Seen || totals.MissingReason != "interrupted" {
		t.Fatal("interrupted stream counted")
	}
}

func TestLedgerResponseUsesOriginalBinding(t *testing.T) {
	s, err := NewServerWithLiveCompact(codexFoldConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key := threadStateKey("late")
	s.RegisterThread("late", "codex-before")
	seedHotPrefix(s, key)
	_, _, pending, _, ctx := s.foldRequestLedgerForMetadata(key, adapterResponses, codexTestBody())
	if pending == nil || ctx.sample == nil {
		t.Fatal("fixture did not fold")
	}
	s.RegisterThreadWithAccess("late", "codex-after", false)
	before := s.cacheSampleOwner(key)
	before.firstForwardReads.Reads = 12
	if err := s.commitCacheSample(ctx.sample, usageTotals{Seen: true, InputTokens: 101}); err == nil {
		t.Fatal("accepted old response")
	}
	s.writeFoldLedgerUsage(key, pending, fold.Usage{Source: fold.UsageSourceResponse, ContextTokens: 101}, "https://api.openai.com")
	if len(s.SessionFoldUsage("codex-before")) != 1 || len(s.SessionFoldUsage("codex-after")) != 0 || before.lastActual != 0 || pending.readBacks.Reads != 0 || before.live.feedback.seq != 0 {
		t.Fatal("late response attributed to replacement")
	}
}

func TestStreamFailureAndFirstForwardFailure(t *testing.T) {
	scanner := newUsageScanner()
	scanner.Write([]byte(phase1MessagesStream(50000, 0, 1000) + "\nevent: error\ndata: {\"type\":\"error\",\"error\":{}}\n"))
	totals, _ := responseUsageSample(nil, scanner)
	if totals.Seen || totals.MissingReason != "interrupted" {
		t.Fatal("partial usage accepted")
	}
	s, issue := issuedProjectionFixture(t)
	req := issue("one", probeItem)
	_ = s.commitCacheSample(req, totals)
	m := s.startMetadataRequest(threadStateKey("probe"), liveCompactRouteResponses, harnessCodex, metadataRequestContext{sample: req, sessionBucket: "s", sequence: 1}, liveCompactGate{}, foldResult{firstForward: &fold.FirstForwardLedger{ArchiveFailures: 1}})
	if m == nil || m.base.Folds.ArchiveFailures != 1 {
		t.Fatal("lost first-forward failure")
	}
	m.complete(200, totals.foldUsage(), fold.CacheUnobserved)
	if !m.base.Interrupted {
		t.Fatal("interrupted HTTP 200 counted")
	}
}

func TestCustomLedgerKeyAfterRestart(t *testing.T) {
	cfg := codexFoldConfig(t)
	s, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	key := "custom-x"
	s.RegisterThread("thread", key)
	if err := s.harnessRuntimeFor(harnessCodex).ledger.Write(key, fold.LedgerEntry{TS: 11}); err != nil {
		t.Fatal(err)
	}
	if len(s.SessionFoldUsage(key)) != 1 {
		t.Fatal("live binding")
	}
	s.Close()
	s, err = NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.SessionFoldUsage(key)) != 1 {
		t.Fatal("legacy lookup")
	}
	if err := s.harnessRuntimeFor(harnessClaude).ledger.Write(key, fold.LedgerEntry{TS: 12}); err != nil {
		t.Fatal(err)
	}
	if len(s.SessionFoldUsage(key)) != 0 {
		t.Fatal("ambiguous lookup")
	}
}
