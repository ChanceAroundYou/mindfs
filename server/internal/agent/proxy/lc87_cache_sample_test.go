package proxy

import (
	"testing"
	"time"
)

func TestLC87MessagesPartialDoesNotCalibrate(t *testing.T) {
	s, err := NewServerWithLiveCompact(foldTestConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	st := s.sessions["tok"]
	issue := func(u usageTotals) {
		t.Helper()
		_, _, _, _, ctx := s.foldRoutedRequest("tok", adapterAnthropic, []byte(`{"model":"fixture","messages":[{"role":"user","content":"hello"}]}`), "")
		if ctx.sample == nil {
			t.Fatal("missing sample")
		}
		if err := s.commitCacheSample(ctx.sample, u); err != nil {
			t.Fatal(err)
		}
	}
	full := usageTotals{Seen: true, InputTokens: 100, CacheReadInputTokens: 800, CacheCreationInputTokens: 100}.withPresence(true, true, true)
	issue(full)
	oldActual, oldEst := st.lastActual, st.lastForwardEst
	st.live.lastUsageAt = time.Now().Add(-2 * time.Hour)
	st.live.feedback.seq = 42
	partial := usageTotals{Seen: true, InputTokens: 200, CacheReadInputTokens: 700}.withPresence(true, false, true)
	issue(partial)
	if st.lastActual != oldActual || st.lastForwardEst != oldEst || st.live.lastContext != 1000 {
		t.Errorf("partial changed calibration: actual=%d estimate=%d context=%d", st.lastActual, st.lastForwardEst, st.live.lastContext)
	}
	if st.live.lastCacheState != cacheStateHot || time.Since(st.live.lastUsageAt) > time.Minute {
		t.Errorf("positive read did not refresh hot state: %+v", st.live)
	}
	if before := s.cacheSnapshot("tok"); before.available {
		t.Errorf("partial cache snapshot available: %+v", before)
	}
	snap := s.foldSession("tok")
	if snap.LastContext != 0 || snap.LastCacheRead != 700 {
		t.Errorf("mixed snapshot: %+v", snap)
	}
	if st.live.feedback.seq != 0 {
		t.Error("partial entered feedback")
	}
	issue(full)
	if st.lastActual != 1000 || s.foldSession("tok").LastContext != 1000 {
		t.Fatal("complete sample did not restore")
	}
	s.mu.Lock()
	st.live.compactionEpoch++
	st.calibrationReset = true
	s.mu.Unlock()
	issue(partial)
	if !st.calibrationReset {
		t.Error("partial cleared reset")
	}
	issue(usageTotals{Seen: true, InputTokens: 55}.withPresence(false, true, true))
	if !st.calibrationReset || st.live.lastContext != 1000 || s.foldSession("tok").LastContext != 0 {
		t.Error("missing read contaminated context or cleared reset")
	}
	issue(usageTotals{Seen: true, InputTokens: 55}.withPresence(true, true, true))
	if st.calibrationReset || st.lastActual != 55 {
		t.Error("explicit zeros not accepted")
	}
}

func TestLC87InclusiveProtocolsKeepTotalWithoutCacheDetails(t *testing.T) {
	for _, tc := range []struct{ protocol, host, body string }{
		{adapterResponses, harnessCodex, `{"model":"fixture","input":[{"type":"message","role":"user","content":"hello"}]}`},
		{adapterChat, harnessAntigravity, `{"model":"fixture","messages":[{"role":"user","content":"hello"}]}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			s, err := NewServerWithLiveCompact(foldTestConfig(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			s.RegisterSessionWithHarness("tok", "", "session", tc.host, true)
			st := s.sessions["tok"]
			issue := func(u usageTotals) {
				t.Helper()
				_, _, _, _, ctx := s.foldRoutedRequest("tok", tc.protocol, []byte(tc.body), "")
				if ctx.sample == nil {
					t.Fatal("missing sample")
				}
				if err := s.commitCacheSample(ctx.sample, u); err != nil {
					t.Fatal(err)
				}
			}
			issue(usageTotals{Seen: true, InputTokens: 500}.withPresence(false, false, true))
			if st.lastActual != 500 || st.lastForwardEst <= 0 || st.live.lastCacheContext != 500 {
				t.Fatalf("inclusive total lost: %d/%d", st.lastActual, st.lastForwardEst)
			}
			issue(usageTotals{Seen: true, CacheReadInputTokens: 10}.withPresence(true, false, false))
			if st.lastActual != 500 || st.live.lastCacheContext != 500 {
				t.Fatal("missing total cleared previous inclusive context")
			}
		})
	}
}

func TestLC87MessagesWithoutDiagnostics(t *testing.T) {
	cfg := foldTestConfig(t.TempDir())
	cfg.ArchiveDir = ""
	s, err := NewServerWithLiveCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.metadata != nil {
		t.Fatal("metadata unexpectedly enabled")
	}
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	st := s.sessions["tok"]
	st.calibrationReset = true
	_, _, _, _, ctx := s.foldRoutedRequest("tok", adapterAnthropic, []byte(`{"model":"fixture","messages":[{"role":"user","content":"hello"}]}`), "")
	if ctx.sample == nil || ctx.sample.probe != nil {
		t.Fatal("expected bound request without probe")
	}
	if err := s.commitCacheSample(ctx.sample, usageTotals{Seen: true, InputTokens: 20, CacheReadInputTokens: 40}.withPresence(true, false, true)); err != nil {
		t.Fatal(err)
	}
	if !st.calibrationReset || st.lastActual != 0 || s.foldSession("tok").LastContext != 0 {
		t.Fatal("unprobed partial calibrated")
	}
}
