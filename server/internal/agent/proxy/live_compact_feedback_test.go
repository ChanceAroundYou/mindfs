package proxy

import (
	"strings"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestRecentRebuildDebtRequiresRepeatedComparableBatches(t *testing.T) {
	var h foldFeedback
	r := cacheSampleRequest{seq: 1, epoch: 2, generation: 3}
	step := func(net, nonread, sticky int) {
		r.economics = foldEconomics{ordinaryNet: net, stickyNet: sticky, enabled: true}
		h.observe(&r, 100000+nonread, 100000)
		r.seq++
	}
	step(0, 1000, 0)
	step(9000, 51000, 0)
	step(0, 1000, 9000)
	if h.deferOrdinary() {
		t.Fatal("one loss blocked ordinary folds")
	}
	step(9000, 51000, 9000)
	step(0, 1000, 18000)
	if !h.deferOrdinary() {
		t.Fatal("repeated large reconstruction went unnoticed")
	}
	for i := 0; i < feedbackPause; i++ {
		step(0, 1000, 18000)
	}
	if h.deferOrdinary() {
		t.Fatal("defer never expired")
	}
	r.epoch++
	step(9000, 51000, 18000)
	if h.deferOrdinary() {
		t.Fatal("crossed compaction boundary")
	}
}
func TestFeedbackDoesNotCrossMissingOrStaleSamples(t *testing.T) {
	var h foldFeedback
	req := cacheSampleRequest{generation: 2, epoch: 1, seq: 1, economics: foldEconomics{enabled: true}}
	for i := 0; i < 3; i++ {
		req.economics.ordinaryNet = 0
		h.observe(&req, 90000, 89000)
		req.seq += 2
		req.economics.ordinaryNet = 10000
		h.observe(&req, 90000, 1000)
		req.seq++
	}
	if h.deferOrdinary() {
		t.Fatal("gap counted as loss")
	}
	h.observe(&req, 0, 0)
	if h.deferOrdinary() {
		t.Fatal("missing sample counted as loss")
	}
	h = foldFeedback{generation: 2, epoch: 1, seq: 10, pause: feedbackPause}
	l := liveCompactState{lastCacheSampleSeq: 10, cacheSampleAppliedSeq: 10, feedback: h}
	s := &fold.Session{ContextEpoch: 1, Generation: 2, CacheState: fold.CacheHot}
	l.attachFeedback(s)
	if !s.DeferOrdinary {
		t.Fatal("feedback missing from valid snapshot")
	}
	s.DeferOrdinary = false
	l.lastCacheSampleSeq++
	l.attachFeedback(s)
	if s.DeferOrdinary {
		t.Fatal("in-flight feedback admitted")
	}
}

// Include an opaque item after the first foldable output, the shape that used
// to reject even perfectly stable history on the Responses path.
func TestResponsesOrdinaryUsesMeasuredPrefixAcrossRequests(t *testing.T) {
	for _, change := range []bool{false, true} {
		cfg := codexFoldConfig(t)
		cfg.NetSavingsTokens = 8192
		cfg.RailTokens = 100000
		s, _ := newCodexRoute(t, cfg, codexStreamWithUsage(120000, 117000, 20))
		scaffold := `{"model":"gpt-6-luna","store":false,"input":[`
		item := `{"type":"reasoning","encrypted_content":"opaque-one"}`
		first := []byte(scaffold + item + `]}`)
		postCodexThread(t, s, "session-id", "thread-1", first)
		waitLiveCompactMetadata(t, cfg.ArchiveDir, 1)
		if change {
			item = strings.Replace(item, "one", "two", 1)
		}
		tail := strings.TrimPrefix(string(codexTestBody()), scaffold)
		body := []byte(scaffold + item + "," + strings.TrimSuffix(tail, "]}") + `,{"type":"reasoning","encrypted_content":"opaque-tail"}]}`)
		postCodexThread(t, s, "session-id", "thread-1", body)
		waitLiveCompactMetadata(t, cfg.ArchiveDir, 2)
		rows := readLiveCompactMetadata(t, cfg.ArchiveDir, 2)
		r := rows[1]
		if change {
			if r.Folds.NewBlocks != 0 || r.Cost.SelectionRejections.RebuildNonTextUnknown == 0 {
				t.Fatalf("changed history accepted: %+v", r.Cost)
			}
		} else if r.Folds.NewBlocks != 1 || r.PolicyReason != fold.PolicyNetSavings || r.Cost.EstimatedRebuildSource != fold.RebuildSourceMeasuredPrefix || r.Cost.EstimatedRebuildTokens != 3000 {
			t.Fatalf("gate=%s policy=%s usage=%+v outcome=%+v folds=%+v", r.GateDecision, r.PolicyReason, rows[0].Usage, r.Cost, r.Folds)
		}
	}
}

// A new fold changes the bytes already sent. Only a subsequent sticky-only
// request can certify the new prefix for additions after that request.
func TestResponsesMeasuredPrefixAfterStickyReuse(t *testing.T) {
	cfg := codexFoldConfig(t)
	cfg.NetSavingsTokens, cfg.RailTokens, cfg.BatchInterval = 8192, 100000, 1
	s, _ := newCodexRoute(t, cfg, codexStreamWithUsage(120000, 117000, 20))
	const start = `{"model":"gpt-6-luna","store":false,"input":[`
	const opaque = `{"type":"reasoning","encrypted_content":"opaque"}`
	pair := strings.TrimSuffix(strings.TrimPrefix(string(codexTestBody()), start), "]}")
	// Pointer keys include content. Different calls with identical results
	// would otherwise all be eligible for reuse of the first pointer.
	pair = strings.Replace(pair, strings.Repeat("A", 40000), strings.Repeat("B", 40000), 1)
	next := strings.NewReplacer(`"c1"`, `"c3"`, `"c2"`, `"c4"`, "B", "C", "A", "D").Replace(pair)
	body := opaque + "," + pair + "," + opaque
	for i, input := range []string{opaque, body, body, body + "," + next + "," + opaque} {
		postCodexThread(t, s, "session-id", "thread-1", []byte(start+input+"]}"))
		waitLiveCompactMetadata(t, cfg.ArchiveDir, i+1)
	}
	rows := readLiveCompactMetadata(t, cfg.ArchiveDir, 4)
	if rows[1].Folds.NewBlocks != 1 || rows[2].Folds.StickyBlocks != 1 || rows[2].Folds.NewBlocks != 0 {
		t.Fatalf("unexpected setup: %+v %+v", rows[1].Folds, rows[2].Folds)
	}
	last := rows[3]
	if last.Folds.StickyBlocks != 1 || last.Folds.NewBlocks != 1 || last.Cost.EstimatedRebuildSource != fold.RebuildSourceMeasuredPrefix || last.Cost.EstimatedRebuildTokens != 3000 {
		t.Fatalf("policy=%s outcome=%+v folds=%+v", last.PolicyReason, last.Cost, last.Folds)
	}
}
