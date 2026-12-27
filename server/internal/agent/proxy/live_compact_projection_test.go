package proxy

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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

// A client can close the connection immediately after the final flush,
// before the proxy's accounting code runs.
type closeAfterFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *closeAfterFlush) Flush() {
	w.ResponseRecorder.Flush()
	if strings.Contains(w.Body.String(), "[DONE]") {
		w.cancel()
	}
}

func TestCompleteChatUsageSurvivesClientClose(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactOn, KeepRounds: 1, MinBlockTokens: 100, RailTokens: -1, MinBodyBytes: 1, ArchiveDir: t.TempDir(), ArchiveEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":50}}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	s.RegisterSessionWithHarness("test", up.URL, "process", harnessAntigravity, true)
	s.RegisterConversation("test", testConversationID, "chat-test", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/p/test/v1/chat/completions", bytes.NewReader(chatFoldBody(t, 5, 8001))).WithContext(ctx)
	w := &closeAfterFlush{httptest.NewRecorder(), cancel}
	s.handleProxied(w, req)
	rows := s.SessionFoldUsage("chat-test")
	if ctx.Err() == nil || w.Code != 200 || len(rows) != 1 || rows[0].UsageCacheRead != 50 {
		t.Fatalf("complete stream: canceled=%v status=%d rows=%d", ctx.Err(), w.Code, len(rows))
	}
}

func TestStreamCancellationRequiresTerminator(t *testing.T) {
	for _, line := range []string{"data: [DONE]", `data: {"type":"message_stop"}`, `data: {"type":"response.completed"}`} {
		s := newUsageScanner()
		s.consumeLine([]byte(`data: {"type":"message_start","usage":{"input_tokens":13}}`))
		if !s.streamInterrupted(nil, context.Canceled) {
			t.Fatal("incomplete response accepted")
		}
		s.consumeLine([]byte(line))
		if s.streamInterrupted(nil, context.Canceled) || !s.streamInterrupted(io.ErrUnexpectedEOF, nil) {
			t.Fatal(line)
		}
		s.consumeLine([]byte("event: error"))
		if !s.streamInterrupted(nil, nil) {
			t.Fatal("explicit failure ignored")
		}
	}
}

func TestWhitespaceProjectionPreservesStrictReason(t *testing.T) {
	s, issue := issuedProjectionFixture(t)
	first := issue("one", probeItem)
	if err := s.commitCacheSample(first, usageTotals{Seen: true, InputTokens: 100}); err != nil {
		t.Fatal(err)
	}
	second := issue("one", " "+probeItem+","+probeItem)
	p := second.probe.info
	if p.Reason != "history_changed" || p.HistoryDetail != "format_only" || p.CapacityMatch != "whitespace" || p.Paired <= 100 || p.Tail <= 100 || p.FreshEstimate != -1 || p.RebuildLimit != -1 {
		t.Fatalf("shadow prediction %+v", p)
	}
	if err := s.commitCacheSample(second, usageTotals{Seen: true, InputTokens: 120}); err != nil || second.probe.info.Acceptance != "accepted" {
		t.Fatal(err, second.probe.info)
	}
	third := issue("one", " "+probeItem+","+probeItem+","+probeItem)
	if third.probe.info.Reason != "ok" || third.probe.info.BaseSequence != second.seq {
		t.Fatal(third.probe.info)
	}
}

func TestWhitespaceHandlerToReport(t *testing.T) {
	dir := t.TempDir()
	stream := codexStreamWithUsage(120, 40, 3)
	s, _ := newCodexRoute(t, foldTestConfig(dir), stream)
	for _, items := range []string{probeItem, " " + probeItem + "," + probeItem, " " + probeItem + "," + probeItem + "," + probeItem} {
		body := `{"store":false,"model":"fixture","input":[` + items + `]}`
		req := httptest.NewRequest("POST", "/c/llmux/v1/responses", strings.NewReader(body))
		req.Header.Set("session-id", "thread-1")
		w := httptest.NewRecorder()
		s.handleProvider(w, req)
		if w.Code != 200 || w.Body.String() != stream {
			t.Fatal("response changed")
		}
	}
	rows := waitLiveCompactMetadata(t, dir, 3)
	a := followupSummary(t, rows).Accounting[0]
	if a.HTTP200 != 3 || a.Terminal["usage"] != 3 || a.History["format_only"] != 1 || a.ExtraForecast.Samples != 1 || a.Forecast.Samples != 1 || a.Excluded["history_changed"] != 1 {
		t.Fatalf("forecast=%d extra=%d history=%v excluded=%v extraExcluded=%v terminal=%v", a.Forecast.Samples, a.ExtraForecast.Samples, a.History, a.Excluded, a.ExtraExcluded, a.Terminal)
	}
}
