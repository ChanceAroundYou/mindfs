package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
)

// A: four concurrent requests on one session must serialize fold decision,
// state updates and commits without racing BatchState or the read-back stats.
func TestLiveCompactConcurrentSameSessionRace(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens = 2000
	cfg.ColdRailTokens = 50000
	cfg.NetSavingsTokens = 1
	cfg.BatchInterval = 1
	cfg.KeepRounds = 1
	cfg.MinFoldBytes = 1
	cfg.MinBodyBytes = 1
	cfg.LargeBlockTokens = 1000000
	s, token, sessionKey, _ := startPhase1Messages(t, cfg, func(int) string {
		return phase1MessagesStream(100, 0, 9000)
	})

	body := distinctFoldBody(t, 8, 8001)
	seedHotPrefix(s, token)
	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- postMessagesConcurrent(s, token, body)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(s.SessionFoldUsage(sessionKey)) < workers {
		if time.Now().After(deadline) {
			t.Fatalf("ledger rows = %d, want %d", len(s.SessionFoldUsage(sessionKey)), workers)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func postMessagesConcurrent(s *Server, token string, body []byte) error {
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/p/%s/v1/messages", s.Port(), token),
		"application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status = %d", resp.StatusCode)
	}
	return nil
}

// A: different sessions must not share a lock. One session's upstream is held
// open while another session completes its request.
func TestLiveCompactConcurrentDifferentSessionsDoNotBlock(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens = 2000
	cfg.ColdRailTokens = 50000
	cfg.NetSavingsTokens = 1
	cfg.BatchInterval = 1
	cfg.KeepRounds = 1
	cfg.MinFoldBytes = 1
	cfg.MinBodyBytes = 1
	cfg.LargeBlockTokens = 1000000
	s, slowToken, _, _ := startPhase1Messages(t, cfg, func(int) string {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return phase1MessagesStream(100, 0, 9000)
	})
	fastToken := "fast-token"
	fastUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, phase1MessagesStream(100, 0, 9000))
	}))
	t.Cleanup(fastUpstream.Close)
	s.RegisterSessionWithKey(fastToken, fastUpstream.URL, "fast-session")
	body := distinctFoldBody(t, 4, 8001)
	done := make(chan error, 1)
	go func() { done <- postMessagesConcurrent(s, slowToken, body) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("slow upstream was never reached")
	}
	fastDone := make(chan error, 1)
	go func() { fastDone <- postMessagesConcurrent(s, fastToken, body) }()
	select {
	case err := <-fastDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second session blocked behind the first session's upstream")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A: a decision snapshot taken before a compaction or session replacement must
// not write its pending-fold/prefix flags into the new generation.
func TestLiveCompactStaleSnapshotDoesNotWriteBack(t *testing.T) {
	s := &Server{sessions: make(map[string]*sessionState)}
	const token = "stale-token"
	s.RegisterSessionWithHarness(token, "", "stale-session", harnessClaude, true)

	first := s.foldSession(token)
	first.PendingColdFold = true
	first.PrefixWarned = true
	s.applyFoldSession(token, first)
	s.mu.Lock()
	st := s.sessions[token]
	if !st.live.pendingColdFold || !st.live.prefixWarned {
		s.mu.Unlock()
		t.Fatal("fresh snapshot did not write back")
	}
	s.mu.Unlock()

	oldEpoch := s.foldSession(token)
	req := httptest.NewRequest(http.MethodPost, "/compact-signal", strings.NewReader(`{"token":"`+token+`"}`))
	rec := httptest.NewRecorder()
	s.handleCompactSignal(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("compact signal status = %d", rec.Code)
	}
	// The old snapshot disagrees with the new generation (pending false,
	// prefix false) and must be ignored.
	oldEpoch.PendingColdFold = false
	oldEpoch.PrefixWarned = false
	s.applyFoldSession(token, oldEpoch)
	s.mu.Lock()
	if !st.live.pendingColdFold {
		s.mu.Unlock()
		t.Fatal("stale epoch snapshot overwrote the new generation pendingColdFold")
	}
	s.mu.Unlock()

	beforeReplace := s.foldSession(token)
	s.UnregisterSession(token)
	s.mu.Lock()
	if _, exists := s.sessions[token]; exists {
		s.mu.Unlock()
		t.Fatal("unregister left session state behind")
	}
	s.mu.Unlock()
	s.RegisterSessionWithHarness(token, "", "stale-session-2", harnessClaude, true)
	beforeReplace.PrefixWarned = true
	beforeReplace.PendingColdFold = false
	s.applyFoldSession(token, beforeReplace)
	s.mu.Lock()
	newSt := s.sessions[token]
	if newSt == st {
		t.Fatal("unregister/register reused the old state")
	}
	if newSt.live.prefixWarned || newSt.live.pendingColdFold {
		s.mu.Unlock()
		t.Fatal("stale session snapshot wrote into replacement state")
	}
	s.mu.Unlock()
}

// A: read-back stats may be updated concurrently with ledger snapshots. The
// ledger must copy the stats (including the failure map) without racing.
func TestLiveCompactConcurrentReadStatsSnapshot(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	s, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const token = "readstats-token"
	const sessionKey = "readstats-session"
	s.RegisterSessionWithKey(token, "http://127.0.0.1:1", sessionKey)

	s.mu.Lock()
	st := s.sessions[token]
	st.firstForward = fold.NewFirstForwardState(nil)
	st.firstForwardReads.FailureReasons = map[string]int{"seeded": 1}
	s.mu.Unlock()

	pending := &foldLedgerPending{
		harness: harnessClaude,
		mode:    LiveCompactOn,
		result: foldResult{firstForward: &fold.FirstForwardLedger{
			Blocks: 1, NewBlocks: 1, OriginalBytes: 100, FirstForwardBytes: 10,
		}},
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for n := 0; n < 15; n++ {
				reason := ""
				if (i+n)%2 == 0 {
					reason = "range_invalid"
				}
				s.recordContextRead(token, "0123456789abcdef01234567.txt", int64(n), 10, 5, 10, reason)
				issued := *pending
				s.captureLedger(st, &issued)
				s.writeFoldLedgerUsage(token, &issued, fold.Usage{
					Source: fold.UsageSourceResponse, ContextTokens: 100, CacheRead: 50,
				}, "http://127.0.0.1:1")
			}
		}(i)
	}
	wg.Wait()
	rows := s.SessionFoldUsage(sessionKey)
	if len(rows) == 0 {
		t.Fatal("no ledger rows written")
	}
	last := rows[len(rows)-1]
	if last.FirstForward == nil || last.FirstForward.ReadBacks.Reads == 0 {
		t.Fatalf("ledger missing read-back snapshot: %+v", last.FirstForward)
	}
}

// A: unregister waits for an in-flight fold lock on that session before
// reclaiming its record, without blocking other sessions.
func TestLiveCompactUnregisterWaitsForSessionFoldLock(t *testing.T) {
	s := &Server{sessions: make(map[string]*sessionState)}
	const token = "cleanup-token"
	s.RegisterSessionWithHarness(token, "", "cleanup-session", harnessClaude, true)
	s.mu.Lock()
	st := s.sessions[token]
	s.mu.Unlock()
	st.foldMu.Lock()
	done := make(chan struct{})
	go func() {
		s.UnregisterSession(token)
		close(done)
	}()
	select {
	case <-done:
		st.foldMu.Unlock()
		t.Fatal("unregister reclaimed state while a fold decision held its lock")
	case <-time.After(30 * time.Millisecond):
	}
	s.mu.Lock()
	stillThere := s.sessions[token] == st
	s.mu.Unlock()
	if !stillThere {
		st.foldMu.Unlock()
		t.Fatal("session vanished before unregister finished waiting")
	}
	st.foldMu.Unlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("unregister did not finish after fold lock was released")
	}
	s.mu.Lock()
	_, exists := s.sessions[token]
	s.mu.Unlock()
	if exists {
		t.Fatal("session state not reclaimed")
	}
}
