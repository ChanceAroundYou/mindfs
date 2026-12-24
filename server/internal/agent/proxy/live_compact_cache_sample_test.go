package proxy

import (
	"bytes"
	"testing"
	"time"

	"mindfs/server/internal/agent/fold"
)

func TestCacheSampleClassifiesEvidenceAndExpectedMiss(t *testing.T) {
	values := []struct {
		name      string
		sample    cacheSampleInput
		wantState string
	}{
		{"hot", cacheSampleInput{seen: true, fields: cacheFieldsAll, cacheRead: 100}, cacheStateHot},
		{"cold", cacheSampleInput{seen: true, fields: cacheFieldsAll, lastContext: 60000, noReadStreak: 2}, cacheStateCold},
		{"unconfirmed-miss", cacheSampleInput{seen: true, fields: cacheFieldsAll, lastContext: 60000, noReadStreak: 1}, cacheStateUnconfirmedMiss},
		{"unobserved", cacheSampleInput{}, cacheStateUnobserved},
		{"missing-fields", cacheSampleInput{seen: true}, cacheStateMissingFields},
		{"expected-miss", cacheSampleInput{seen: true, fields: cacheFieldsAll, expectedRebuild: true}, cacheStateExpectedMiss},
	}
	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyCacheSample(tc.sample)
			if got.State != tc.wantState {
				t.Fatalf("state = %q, want %q", got.State, tc.wantState)
			}
		})
	}
	if got := classifyCacheSample(cacheSampleInput{seen: true, fields: cacheFieldsAll, cacheRead: 1}); got.ConfirmedCold {
		t.Fatal("one zero read confirmed cold")
	}
	if got := classifyCacheSample(cacheSampleInput{seen: true, fields: cacheFieldsAll, context: 60000}); got.State != cacheStateUnconfirmedMiss {
		t.Fatalf("first zero read state = %q, want unconfirmed", got.State)
	}
	if !(classifyCacheSample(cacheSampleInput{seen: true, fields: cacheFieldsAll, context: 60000, noReadStreak: 2})).ConfirmedCold {
		t.Fatal("two consecutive zero reads did not confirm cold")
	}
}

func TestFoldSessionExposesConservativeCacheSnapshot(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}, liveCompact: LiveCompactConfig{Mode: LiveCompactOn}.Normalized()}
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	st := s.sessions["tok"]
	st.live.lastCacheContext = 90000
	st.live.lastCacheRead = 20000
	st.live.lastCacheCreation = 3000
	st.live.lastContext = 90000
	st.live.cacheUnknown = false
	session := s.foldSession("tok")
	if session.CacheUnknown {
		t.Fatal("known cache sample reported unknown")
	}
	if session.LastContext != 90000 || session.LastCacheRead != 20000 || session.LastCacheCreation != 3000 {
		t.Fatalf("snapshot = %+v", session)
	}
}

func TestCacheSampleRequestBindingRejectsStaleResponse(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	owner := s.sessions["tok"]
	first := s.bindCacheSampleRequest("tok", owner, 1000)
	if first == nil {
		t.Fatal("bound request = nil")
	}
	second := s.bindCacheSampleRequest("tok", owner, 2000)
	if second == nil || second.seq <= first.seq {
		t.Fatalf("sequence did not increase: %+v %+v", first, second)
	}
	if err := s.commitCacheSample(first, usageTotals{Seen: true, InputTokens: 100, CacheReadInputTokens: 50}); err == nil {
		t.Fatal("stale response was accepted")
	}
	if st := s.sessions["tok"]; st.live.lastCacheRead != 0 {
		t.Fatalf("stale response mutated cache state: %d", st.live.lastCacheRead)
	}
	if err := s.commitCacheSample(second, usageTotals{Seen: true, InputTokens: 200, CacheReadInputTokens: 80}); err != nil {
		t.Fatalf("current response rejected: %v", err)
	}
}

func TestCacheSampleRejectsOldGenerationAndEpoch(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	old := s.bindCacheSampleRequest("tok", s.sessions["tok"], 1000)
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	if err := s.commitCacheSample(old, usageTotals{Seen: true, InputTokens: 100}); err == nil {
		t.Fatal("old generation was accepted")
	}
	fresh := s.bindCacheSampleRequest("tok", s.sessions["tok"], 2000)
	now := time.Now()
	s.mu.Lock()
	s.sessions["tok"].live.compactionEpoch++
	s.sessions["tok"].live.pendingColdFoldAt = now
	s.mu.Unlock()
	if err := s.commitCacheSample(fresh, usageTotals{Seen: true, InputTokens: 100}); err == nil {
		t.Fatal("pre-compaction response was accepted")
	}
}

func TestCacheSampleDoesNotLetAuxiliaryOrMissingSampleMoveCalibration(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	owner := s.sessions["tok"]
	s.mu.Lock()
	owner.lastActual, owner.lastForwardEst = 200000, 180000
	s.mu.Unlock()
	aux := s.bindCacheSampleRequest("tok", owner, 3000)
	aux.forwardEst = 3000
	if err := s.commitCacheSample(aux, usageTotals{Seen: true, InputTokens: 6000}); err != nil {
		t.Fatalf("auxiliary sample rejected: %v", err)
	}
	if owner.lastActual != 200000 || owner.lastForwardEst != 180000 {
		t.Fatalf("auxiliary sample moved calibration: %d/%d", owner.lastActual, owner.lastForwardEst)
	}
	missing := s.bindCacheSampleRequest("tok", owner, 9000)
	missing.forwardEst = 9000
	if err := s.commitCacheSample(missing, usageTotals{Seen: false}); err != nil {
		t.Fatalf("missing sample rejected: %v", err)
	}
	if owner.lastActual != 200000 || owner.lastForwardEst != 180000 {
		t.Fatalf("missing sample moved calibration: %d/%d", owner.lastActual, owner.lastForwardEst)
	}
}

func TestCacheSampleFieldPresenceDoesNotInventZeros(t *testing.T) {
	scanner := newUsageScanner()
	_, _ = scanner.Write([]byte("data: {\"message\":{\"usage\":{\"input_tokens\":5000,\"cache_read_input_tokens\":0}}}\n\n"))
	totals := scanner.Totals()
	if totals.cacheFields() != cacheFieldsRead|cacheFieldsContext {
		t.Fatalf("fields = %#x, want read+context", totals.cacheFields())
	}
	status := classifyCacheSample(cacheSampleInput{seen: true, fields: totals.cacheFields(), cacheRead: 0, lastContext: 5000, noReadStreak: 2})
	if status.State != cacheStateMissingFields || status.ConfirmedCold {
		t.Fatalf("missing write field became cold: %+v", status)
	}
}

func TestCacheSampleExpectedMissConsumedOnceByMatchingRequest(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{"tok": {generation: 7, live: liveCompactState{expectCacheRebuild: true}}}}
	totals := usageTotals{Seen: true, InputTokens: 60000, CacheReadInputTokens: 0, CacheCreationInputTokens: 0}.withPresence(true, true, true)
	req := s.bindCacheSampleRequest("tok", s.sessions["tok"], 60000)
	if req == nil || !req.expectedRebuild {
		t.Fatalf("bound request = %+v, want expected rebuild", req)
	}
	if err := s.commitCacheSample(req, totals); err != nil {
		t.Fatal(err)
	}
	st := s.sessions["tok"]
	if st.live.lastCacheState != cacheStateExpectedMiss || st.live.noReadStreak != 0 || st.lastActual != 60000 {
		t.Fatalf("expected miss state = %+v calibration=%d", st.live, st.lastActual)
	}
}

func TestCacheSampleAuxiliaryResponseDoesNotTouchMainCacheState(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithHarness("tok", "", "session", harnessClaude, true)
	own := s.sessions["tok"]
	own.lastActual, own.lastForwardEst = 200000, 180000
	own.live.lastContext, own.live.lastCacheRead, own.live.cacheUnknown = 200000, 190000, false
	req := s.bindBoundRequest("tok", []byte("small"))
	if req == nil || req.auxiliary {
		// A tiny est against the seeded pair is auxiliary only when est*4 <
		// lastForwardEst; use an explicit bound request for the invariant.
		req = s.bindCacheSampleRequestForOwner("tok", own, 3000, false, "")
	}
	if req == nil || !req.auxiliary {
		t.Fatalf("bound request = %+v, want auxiliary", req)
	}
	if err := s.commitCacheSample(req, usageTotals{Seen: true, InputTokens: 6000}.withPresence(true, true, true)); err != nil {
		t.Fatal(err)
	}
	if own.live.lastContext != 200000 || own.live.lastCacheRead != 190000 {
		t.Fatalf("auxiliary response changed main cache state: %+v", own.live)
	}
}

func TestCacheSampleResponseParserKeepsReadWriteTTLAndInputSeparate(t *testing.T) {
	payload := []byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"prompt_cache_options\":{\"ttl\":\"30m\"},\"usage\":{\"input_tokens\":1000,\"input_tokens_details\":{\"cached_tokens\":600,\"cache_write_tokens\":200},\"output_tokens\":7}}}\n\n")
	scanner := newUsageScanner()
	_, _ = scanner.Write(payload)
	totals := scanner.Totals()
	if !totals.Seen || totals.ContextTokens() != 1000 || totals.InputTokens != 200 || totals.CacheReadInputTokens != 600 || totals.CacheCreationInputTokens != 200 {
		t.Fatalf("normalized usage = %+v", totals)
	}
	if totals.CacheTTL != "30m" || totals.cacheFields() != cacheFieldsAll {
		t.Fatalf("ttl/fields = %q/%#x", totals.CacheTTL, totals.cacheFields())
	}
}

func TestCacheSampleCodexRouteOnlyCommitsActualCacheFieldsAndTTL(t *testing.T) {
	s, _ := newCodexRoute(t, codexFoldConfig(t), codexStreamWithUsage(120000, 40000, 10))
	body := codexTestBody()
	body = bytes.Replace(body, []byte(`"model"`), []byte(`"prompt_cache_options":{"ttl":"30m"},"model"`), 1)
	postCodexThread(t, s, "session-id", "thread-1", body)
	waitCalibration(t, s, threadStateKey("thread-1"))
	deadline := time.Now().Add(2 * time.Second)
	var read int
	var state, ttl, source string
	for {
		s.mu.Lock()
		st := s.sessions[threadStateKey("thread-1")]
		read, state, ttl, source = st.live.lastCacheRead, st.live.lastCacheState, st.live.lastCacheTTL, st.live.lastCacheTTLSource
		s.mu.Unlock()
		if read == 40000 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if read != 40000 || state != cacheStateHot {
		t.Fatalf("cache read/state = %d/%q", read, state)
	}
	if ttl != "30m" || source != "request" {
		t.Fatalf("ttl/source = %q/%q", ttl, source)
	}
}

func TestCacheSampleCodexRejectsMissingCacheFields(t *testing.T) {
	s, _ := newCodexRoute(t, codexFoldConfig(t), "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":120000,\"output_tokens\":10}}}\n\n")
	postCodexThread(t, s, "session-id", "thread-1", codexTestBody())
	waitCalibration(t, s, threadStateKey("thread-1"))
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		st := s.sessions[threadStateKey("thread-1")]
		missing := st.live.cacheUnknown && st.live.lastCacheState == cacheStateMissingFields
		s.mu.Unlock()
		if missing || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	st := s.sessions[threadStateKey("thread-1")]
	if !st.live.cacheUnknown || (st.live.lastCacheState != cacheStateUnobserved && st.live.lastCacheState != cacheStateMissingFields) {
		t.Fatalf("missing fields became observed: %+v", st.live)
	}
}

func TestCacheSampleMissingWriteDoesNotReusePreviousValue(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithKey("tok", "", "key")
	s.noteActualContext("tok", usageTotals{Seen: true, InputTokens: 100, CacheCreationInputTokens: 900})
	s.noteFoldRewrite("tok")
	s.noteActualContext("tok", usageTotals{Seen: true, InputTokens: 100, CacheReadInputTokens: 800}.withPresence(true, false, true))
	if got := s.foldSession("tok"); got.LastCacheCreation != 0 || got.CacheState != fold.CacheHot {
		t.Fatalf("stale write or lost hot sample: %+v", got)
	}
	s.noteActualContext("tok", usageTotals{Seen: true, InputTokens: 1000})
	if got := s.foldSession("tok"); got.CacheState != fold.CacheUnconfirmedMiss {
		t.Fatalf("positive read did not consume expected miss: %+v", got)
	}
}

func TestCacheSampleNoUsageOnUnrelatedPathLeavesSnapshotAlone(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithKey("tok", "", "key")
	s.noteActualContext("tok", usageTotals{Seen: true, InputTokens: 500, CacheReadInputTokens: 100})
	s.recordBoundProxyResponseUsage(nil, nil, "tok", "", nil, nil, nil, nil, false, false)
	if got := s.foldSession("tok"); got.CacheState != fold.CacheHot {
		t.Fatalf("side request erased cache: %+v", got)
	}
}
