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

func phase1MessagesStream(input, creation, read int) string {
	return fmt.Sprintf("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":%d,\"cache_creation_input_tokens\":%d,\"cache_read_input_tokens\":%d}}}\n\n", input, creation, read)
}

type phase1MessagesUpstream struct {
	url       string
	mu        sync.Mutex
	calls     int
	forwarded [][]byte
}

func (u *phase1MessagesUpstream) last() []byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.forwarded) == 0 {
		return nil
	}
	return u.forwarded[len(u.forwarded)-1]
}

func startPhase1Messages(t *testing.T, cfg LiveCompactConfig, stream func(call int) string) (*Server, string, string, *phase1MessagesUpstream) {
	t.Helper()
	recorder := &phase1MessagesUpstream{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recorder.mu.Lock()
		recorder.calls++
		call := recorder.calls
		recorder.forwarded = append(recorder.forwarded, body)
		recorder.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, stream(call))
	}))
	recorder.url = upstream.URL
	t.Cleanup(upstream.Close)
	s, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	token, sessionKey := "phase1-token", "phase1-session"
	s.RegisterSessionWithKey(token, upstream.URL, sessionKey)
	return s, token, sessionKey, recorder
}

func postPhase1Messages(t *testing.T, s *Server, token string, body []byte) {
	t.Helper()
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/p/%s/v1/messages", s.Port(), token), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func waitPhase1LedgerRows(t *testing.T, s *Server, key string, want int) []fold.LedgerEntry {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows := s.SessionFoldUsage(key)
		if len(rows) >= want {
			if len(rows) != want {
				t.Fatalf("ledger rows = %d, want %d", len(rows), want)
			}
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("ledger rows = %d, want %d", len(rows), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitPhase1CacheKnown(t *testing.T, s *Server, token string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.mu.Lock()
		st := s.sessions[token]
		ok := st != nil && !st.live.cacheUnknown && st.live.lastCacheContext > 0
		s.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("session cache sample was not recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func phase1SizedBody(t *testing.T, sizes ...int) []byte {
	t.Helper()
	messages := []any{userText("start")}
	for index, size := range sizes {
		id := fmt.Sprintf("toolu_%d", index)
		messages = append(messages,
			assistantToolUse(id, "Read"),
			userToolResult(id, strings.Repeat(string(rune('a'+index)), size), false),
		)
	}
	return wireBody(t, messages)
}

func TestPhase1ProxyMessagesAccumulationIntervalAndLedger(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens = 2000
	cfg.ColdRailTokens = 50000
	cfg.NetSavingsTokens = 8192
	cfg.BatchInterval = 3
	cfg.KeepRounds = 1
	cfg.MinBodyBytes = 1
	cfg.LargeBlockTokens = 100000
	s, token, sessionKey, upstream := startPhase1Messages(t, cfg, func(int) string {
		return phase1MessagesStream(100, 0, 9000)
	})

	small := distinctFoldBody(t, 2, 8001)
	postPhase1Messages(t, s, token, small)
	waitPhase1CacheKnown(t, s, token)
	if rows := s.SessionFoldUsage(sessionKey); len(rows) != 0 {
		t.Fatalf("below-threshold accumulation wrote %d ledger rows", len(rows))
	}

	medium := distinctFoldBody(t, 10, 8001)
	postPhase1Messages(t, s, token, medium)
	rows := waitPhase1LedgerRows(t, s, sessionKey, 1)
	row := rows[0]
	if row.NewBlocks != 9 || row.Blocks != 9 || row.StickyNetSavingsTokens != 0 {
		t.Fatalf("first commit blocks=%d total=%d sticky_net=%d", row.NewBlocks, row.Blocks, row.StickyNetSavingsTokens)
	}
	if row.NewNetSavingsTokens < cfg.NetSavingsTokens || row.PendingNetSavingsTokens < cfg.NetSavingsTokens {
		t.Fatalf("net savings = %d pending=%d, want >= %d", row.NewNetSavingsTokens, row.PendingNetSavingsTokens, cfg.NetSavingsTokens)
	}
	if row.PendingCandidates != 9 || row.PolicyReason != fold.PolicyNetSavings || row.DelayReason != "" {
		t.Fatalf("diagnostics = %+v", row)
	}
	if row.EarliestModifiedOffset <= 0 || row.EarliestModifiedOffset >= len(medium) {
		t.Fatalf("earliest modified = %d, body len %d", row.EarliestModifiedOffset, len(medium))
	}
	if row.RequestsSinceCommit != 2 || row.BatchInterval != 3 || row.FallbackTargetTokens != cfg.KeepTailTokens {
		t.Fatalf("batch diagnostics = %+v", row)
	}
	if !row.CacheBeforeAvailable || row.CacheBeforeContextTokens != 9100 || row.CacheBeforeCacheRead != 9000 {
		t.Fatalf("cache before = %+v", row)
	}
	if !row.CacheAfterAvailable || row.CacheAfterContextTokens != 9100 || row.CacheAfterCacheRead != 9000 {
		t.Fatalf("cache after = %+v", row)
	}
	if row.WindowTokens != 200000 || row.WindowEmergencyTokens != 150000 {
		t.Fatalf("anthropic window diagnostics = %d/%d", row.WindowTokens, row.WindowEmergencyTokens)
	}

	large := distinctFoldBody(t, 16, 8001)
	postPhase1Messages(t, s, token, large)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 2)
	row = rows[1]
	if row.NewBlocks != 0 || row.Blocks != 9 || row.NewNetSavingsTokens != 0 || row.StickyNetSavingsTokens <= 0 {
		t.Fatalf("deferred sticky row = %+v", row)
	}
	if row.PolicyReason != fold.PolicyBatchPending || row.DelayReason != fold.DelayBatchInterval {
		t.Fatalf("deferred reason = %q/%q", row.PolicyReason, row.DelayReason)
	}
	if row.PendingCandidates != 6 || row.PendingNetSavingsTokens < cfg.NetSavingsTokens || row.RequestsSinceCommit != 1 {
		t.Fatalf("deferred accumulation = %+v", row)
	}
	if got := strings.Count(string(upstream.last()), fold.PointerMarker); got != 9 {
		t.Fatalf("deferred request rendered %d sticky pointer cards, want 9", got)
	}

	postPhase1Messages(t, s, token, large)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 3)
	if rows[2].NewBlocks != 0 || rows[2].RequestsSinceCommit != 2 || rows[2].DelayReason != fold.DelayBatchInterval {
		t.Fatalf("second deferred row = %+v", rows[2])
	}

	postPhase1Messages(t, s, token, large)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 4)
	row = rows[3]
	if row.NewBlocks != 6 || row.Blocks != 15 || row.RequestsSinceCommit != 3 {
		t.Fatalf("interval commit row = %+v", row)
	}
	if row.NewNetSavingsTokens < cfg.NetSavingsTokens || row.StickyNetSavingsTokens <= 0 || row.PolicyReason != fold.PolicyNetSavings {
		t.Fatalf("interval commit diagnostics = %+v", row)
	}

	postPhase1Messages(t, s, token, large)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 5)
	row = rows[4]
	if row.NewBlocks != 0 || row.Blocks != 15 || row.NewNetSavingsTokens != 0 || row.StickyNetSavingsTokens <= 0 {
		t.Fatalf("sticky-only row = %+v", row)
	}
	if row.PolicyReason != fold.PolicyNoBacklog {
		t.Fatalf("sticky-only policy = %q", row.PolicyReason)
	}
}

func TestPhase1ProxyMissingUsageAndPostFoldMissAreConservative(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens = 100000
	cfg.ColdRailTokens = 100
	cfg.NetSavingsTokens = 1
	cfg.BatchInterval = 1
	cfg.KeepRounds = 1
	cfg.LargeBlockTokens = 1500
	cfg.MinFoldBytes = 1
	cfg.MinBodyBytes = 1
	s, token, sessionKey, _ := startPhase1Messages(t, cfg, func(call int) string {
		if call == 1 {
			return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{}}\n\n"
		}
		return phase1MessagesStream(5000, 0, 0)
	})

	first := phase1SizedBody(t, 8001, 3600)
	postPhase1Messages(t, s, token, first)
	rows := waitPhase1LedgerRows(t, s, sessionKey, 1)
	row := rows[0]
	if row.NewBlocks != 1 || row.PolicyReason != fold.PolicyLargeBlock {
		t.Fatalf("large-block commit = %+v", row)
	}
	if row.CacheBeforeAvailable || row.CacheBeforeMissingReason == "" {
		t.Fatalf("cache before missing markers = %+v", row)
	}
	if row.CacheAfterAvailable || row.CacheAfterMissingReason != fold.UsageMissingNoUsageBlock {
		t.Fatalf("cache after missing markers = %+v", row)
	}
	if row.UsageSource != fold.UsageSourceMissing || row.UsageMissingReason != fold.UsageMissingNoUsageBlock || row.RewriteTokens != -1 {
		t.Fatalf("missing usage = %+v", row)
	}
	summary := s.SessionContextSaving(sessionKey)
	if summary.CacheBeforeMissing != 1 || summary.CacheAfterMissing != 1 {
		t.Fatalf("summary missing counts = %d/%d", summary.CacheBeforeMissing, summary.CacheAfterMissing)
	}
	s.mu.Lock()
	unknownAfterMissing := s.sessions[token].live.cacheUnknown
	s.mu.Unlock()
	if !unknownAfterMissing {
		t.Fatal("missing usage did not mark cache unknown")
	}

	postPhase1Messages(t, s, token, first)
	waitPhase1LedgerRows(t, s, sessionKey, 2)
	waitPhase1CacheKnown(t, s, token)

	second := phase1SizedBody(t, 8001, 3600, 3600)
	postPhase1Messages(t, s, token, second)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 3)
	if rows[2].NewBlocks != 0 || rows[2].Blocks != 1 || rows[2].PolicyReason != fold.PolicyBelowRail {
		t.Fatalf("first miss after fold triggered early fold: %+v", rows[2])
	}

	third := phase1SizedBody(t, 8001, 3600, 3600, 3600)
	postPhase1Messages(t, s, token, third)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 4)
	if rows[3].NewBlocks != 0 || rows[3].PolicyReason != fold.PolicyBelowRail {
		t.Fatalf("second response after fold should only arm cold, got %+v", rows[3])
	}

	postPhase1Messages(t, s, token, third)
	rows = waitPhase1LedgerRows(t, s, sessionKey, 5)
	row = rows[4]
	if row.NewBlocks != 2 || row.Blocks != 3 || row.PolicyReason != fold.PolicyCold {
		t.Fatalf("cold batch commit = %+v", row)
	}
	if row.DelayReason != "" || row.NewNetSavingsTokens <= 0 {
		t.Fatalf("cold diagnostics = %+v", row)
	}
}

func TestPhase1ProxyResponsesWindowEmergencyDiagnostics(t *testing.T) {
	cfg := codexFoldConfig(t)
	cfg.RailTokens = 10_000_000
	cfg.NetSavingsTokens = 10_000_000
	cfg.BatchInterval = 10
	cfg.KeepRounds = 1
	cfg.MinFoldBytes = 1
	cfg.LargeBlockTokens = 1_000_000
	cfg.ColdRailTokens = 500000
	cfg.MinBodyBytes = 1
	s, _ := newCodexRoute(t, cfg, codexStreamWithUsage(250000, 100000, 10))
	body := codexTestBody()
	postCodexThread(t, s, "session-id", "thread-1", body)
	if actual, _ := waitCalibration(t, s, threadStateKey("thread-1")); actual != 250000 {
		t.Fatalf("calibration = %d", actual)
	}
	postCodexThread(t, s, "session-id", "thread-1", body)
	rows := waitPhase1LedgerRows(t, s, "codex-mindfs-session-key", 1)
	row := rows[len(rows)-1]
	if row.NewBlocks == 0 || row.PolicyReason != fold.PolicyWindowEmergency {
		t.Fatalf("window emergency row = %+v", row)
	}
	if row.WindowTokens != 258400 || row.WindowEmergencyTokens != 230000 {
		t.Fatalf("window diagnostics = %d/%d", row.WindowTokens, row.WindowEmergencyTokens)
	}
	if !row.CacheBeforeAvailable || row.CacheBeforeContextTokens != 250000 || row.CacheBeforeCacheRead != 100000 {
		t.Fatalf("responses cache before = %+v", row)
	}
	if row.BatchInterval != 10 || row.RequestsSinceCommit != 2 {
		t.Fatalf("window emergency bypass diagnostics = %+v", row)
	}
}

func phase1BatchView(t *testing.T, s *Server, token string) (epoch, pending, requests int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[token]
	if st == nil || st.live.batch == nil {
		t.Fatalf("session %s has no batch state", token)
	}
	return st.live.batch.Epoch, len(st.live.batch.Pending), st.live.batch.RequestsSinceCommit
}

func TestPhase1ProxySessionAndEpochIsolation(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.RailTokens = 2000
	cfg.ColdRailTokens = 50000
	cfg.NetSavingsTokens = 8192
	cfg.BatchInterval = 2
	cfg.KeepRounds = 1
	cfg.MinBodyBytes = 1
	cfg.LargeBlockTokens = 100000
	s, token, sessionKey, upstream := startPhase1Messages(t, cfg, func(int) string {
		return phase1MessagesStream(100, 0, 9000)
	})
	otherToken, otherSession := "phase1-token2", "phase1-session2"
	s.RegisterSessionWithKey(otherToken, upstream.url, otherSession)
	body := distinctFoldBody(t, 6, 8001)

	postPhase1Messages(t, s, token, body)
	postPhase1Messages(t, s, otherToken, body)
	waitPhase1CacheKnown(t, s, token)
	waitPhase1CacheKnown(t, s, otherToken)

	epoch1, pending1, reqs1 := phase1BatchView(t, s, token)
	epoch2, pending2, reqs2 := phase1BatchView(t, s, otherToken)
	if epoch1 != 0 || pending1 != 5 || reqs1 != 1 || epoch2 != 0 || pending2 != 5 || reqs2 != 1 {
		t.Fatalf("initial batches = %d/%d/%d and %d/%d/%d", epoch1, pending1, reqs1, epoch2, pending2, reqs2)
	}

	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/compact-signal", s.Port()), "application/json", strings.NewReader(`{"token":"phase1-token"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("compact signal status = %d", resp.StatusCode)
	}

	epoch1, pending1, reqs1 = phase1BatchView(t, s, token)
	epoch2, pending2, reqs2 = phase1BatchView(t, s, otherToken)
	if epoch1 != 1 || pending1 != 0 || reqs1 != 0 {
		t.Fatalf("compacted batch = %d/%d/%d", epoch1, pending1, reqs1)
	}
	if epoch2 != 0 || pending2 != 5 || reqs2 != 1 {
		t.Fatalf("other session batch changed: %d/%d/%d", epoch2, pending2, reqs2)
	}
	if rows := s.SessionFoldUsage(sessionKey); len(rows) != 0 {
		t.Fatalf("deferred compacted session wrote %d rows", len(rows))
	}
	if rows := s.SessionFoldUsage(otherSession); len(rows) != 0 {
		t.Fatalf("deferred other session wrote %d rows", len(rows))
	}
}

// The first response calibrates the request without advertising a window.
// A small backlog must drain before a typical 200k harness compacts.
func TestProxy200kPressureWithoutReportedWindow(t *testing.T) {
	for _, tc := range []struct {
		label        string
		tokens, size int
		want         bool
	}{
		{"aggregate smaller batches", 161000, 16000, false},
		{"drain medium backlog", 161000, 23000, true},
		{"small rescue close to limit", 191000, 16000, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			cfg := foldTestConfig(t.TempDir())
			cfg.RailTokens = 100000
			cfg.NetSavingsTokens = 8192
			cfg.KeepRounds = 3
			cfg.LargeBlockTokens = 32000
			cfg.MinBodyBytes = 1
			s, token, key, upstream := startPhase1Messages(t, cfg, func(int) string { return phase1MessagesStream(4000, 0, tc.tokens-4000) })
			body := distinctFoldBody(t, 4, tc.size)
			postPhase1Messages(t, s, token, body)
			waitPhase1CacheKnown(t, s, token)
			if !bytes.Equal(upstream.last(), body) {
				t.Fatal("uncalibrated request was modified")
			}
			postPhase1Messages(t, s, token, body)
			if !tc.want {
				if !bytes.Equal(upstream.last(), body) || len(s.SessionFoldUsage(key)) != 0 {
					t.Fatal("small pressure rewrite should be deferred")
				}
				return
			}
			if len(upstream.last()) >= len(body) {
				t.Fatal("backlog remained above the applicable floor")
			}
			row := waitPhase1LedgerRows(t, s, key, 1)[0]
			if row.WindowTokens != 200000 || row.WindowEmergencyTokens != 150000 || row.PolicyReason != fold.PolicyWindowEmergency ||
				row.NewBlocks != 1 || row.NewNetSavingsTokens <= 0 || row.NewNetSavingsTokens >= cfg.NetSavingsTokens {
				t.Fatalf("window=%d threshold=%d policy=%s new=%d saved=%d", row.WindowTokens, row.WindowEmergencyTokens, row.PolicyReason, row.NewBlocks, row.NewNetSavingsTokens)
			}
			if tc.tokens < 190000 && row.NewNetSavingsTokens < 4096 {
				t.Fatal("below rendered minimum")
			}
		})
	}
}
