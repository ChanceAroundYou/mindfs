package proxy

import (
	"testing"

	"mindfs/server/internal/agent/fold"
)

// The proxy must bind a window observation to the session record that owns
// the request. A later/unrelated session or a re-registration must not inherit
// the previous observation.
func TestSessionWindowObservationIsBoundToGenerationAndSession(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("token-a", "https://api.anthropic.com", "key-a")
	s.RegisterSessionWithKey("token-b", "https://api.anthropic.com", "key-b")

	if !s.ObserveSessionWindow("token-a", "key-a", 1, 1, 475000, fold.WindowSourceObserved) {
		t.Fatal("observed window was rejected")
	}
	if got, ok := s.SessionWindow("token-a"); !ok || got.Tokens != 475000 || got.Source != fold.WindowSourceObserved {
		t.Fatalf("session a window = %+v ok=%v", got, ok)
	}
	if got, ok := s.SessionWindow("token-b"); ok || got.Tokens != 0 {
		t.Fatalf("window leaked across sessions: %+v ok=%v", got, ok)
	}

	// A stale generation must not overwrite the current observation.
	if s.ObserveSessionWindow("token-a", "key-a", 0, 1, 200000, fold.WindowSourceObserved) {
		t.Fatal("stale generation was accepted")
	}
	if got, _ := s.SessionWindow("token-a"); got.Tokens != 475000 {
		t.Fatalf("stale generation overwrote window: %+v", got)
	}

	s.RegisterSessionWithKey("token-a", "https://api.anthropic.com", "key-a")
	if got, ok := s.SessionWindow("token-a"); ok || got.Tokens != 0 {
		t.Fatalf("re-registration inherited old window: %+v ok=%v", got, ok)
	}
}

func TestWindowObservationRejectsInvalidValuesAndKeepsUsageSeparate(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("token", "https://api.anthropic.com", "key")
	if s.ObserveSessionWindow("token", "key", 1, 1, -1, fold.WindowSourceObserved) {
		t.Fatal("negative window accepted")
	}
	if s.ObserveSessionWindow("token", "key", 1, 1, 0, fold.WindowSourceObserved) {
		t.Fatal("zero window accepted as observed")
	}
	if got, ok := s.SessionWindow("token"); ok || got.Tokens != 0 {
		t.Fatalf("invalid observation left a window: %+v ok=%v", got, ok)
	}
}

func TestProxyRequestWindowPrecedenceAndMeasurementSource(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow, WindowTokens: 180000})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("token", "https://api.anthropic.com", "session")

	if !s.ObserveSessionWindow("token", "session", 1, 1, 475000, fold.WindowSourceObserved) {
		t.Fatal("measured window was rejected")
	}
	got, source := s.ResolveRequestWindow("token", "claude", 475000, 180000)
	if got != 475000 || source != fold.WindowSourceObserved {
		t.Fatalf("observed resolution = %d/%s", got, source)
	}
	got, source = s.ResolveRequestWindow("token", "claude", 0, 180000)
	if got != 475000 || source != fold.WindowSourceSession {
		t.Fatalf("session resolution = %d/%s", got, source)
	}
	s.ResetSessionWindow("token", "session", 2)
	got, source = s.ResolveRequestWindow("token", "claude", 0, 180000)
	if got != 180000 || source != fold.WindowSourceConfig {
		t.Fatalf("configured resolution = %d/%s", got, source)
	}
	got, source = s.ResolveRequestWindow("token", "codex", 0, 0)
	if got != fold.CodexFallbackWindow || source != fold.WindowSourceFallback {
		t.Fatalf("fallback resolution = %d/%s", got, source)
	}
	got, source = s.ResolveRequestWindow("token", "claude", 0, 0)
	if got != fold.ClaudeCodeFallbackWindow || source != fold.WindowSourceFallback {
		t.Fatalf("claude fallback = %d/%s", got, source)
	}
}

func TestProxyWindowRejectsLateOldContextAndConcurrentReplacement(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("token", "https://api.anthropic.com", "session")
	if !s.ObserveSessionWindow("token", "session", 1, 1, 475000, fold.WindowSourceObserved) {
		t.Fatal("initial window rejected")
	}
	if !s.ObserveSessionWindowEvent("token", fold.WindowObservation{
		WindowTokens: 300000, Generation: 2, ContextEpoch: 1, OwnerKey: "session",
	}) {
		t.Fatal("current context observation should be accepted")
	}
	s.ResetSessionWindow("token", "session", 2)
	if s.ObserveSessionWindowEvent("token", fold.WindowObservation{
		WindowTokens: 300000, Generation: 3, ContextEpoch: 1, OwnerKey: "session",
	}) {
		t.Fatal("late event from the previous context epoch was accepted")
	}
	if s.ObserveSessionWindowEvent("token", fold.WindowObservation{
		WindowTokens: 200000, Generation: 4, ContextEpoch: 2, OwnerKey: "other",
	}) {
		t.Fatal("cross-session event was accepted")
	}
	if s.ObserveSessionWindowEvent("token", fold.WindowObservation{
		WindowTokens: 200000, Generation: 6, ContextEpoch: 2, OwnerKey: "session",
	}) != true {
		t.Fatal("current context event was rejected")
	}
}

func TestProxyWindowReconnectRejectsPreRegistrationCallback(t *testing.T) {
	s, err := NewServerWithLiveCompact(LiveCompactConfig{Mode: LiveCompactShadow})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterSessionWithKey("token", "https://api.anthropic.com", "session")
	if !s.ObserveSessionWindow("token", "session", fold.NextWindowGeneration(), 1, 475000, fold.WindowSourceObserved) {
		t.Fatal("first session window rejected")
	}
	apply := s.BindWindowObservation("token", "", fold.WindowObservation{OwnerKey: "session", Generation: fold.NextWindowGeneration(), WindowTokens: 200000, ContextEpoch: 1})
	if apply == nil {
		t.Fatal("registration missing")
	}
	s.RegisterSessionWithKey("token", "https://api.anthropic.com", "session")
	if s.ObserveSessionWindow("token", "session", fold.CurrentWindowGeneration(), 1, 200000, fold.WindowSourceObserved) {
		t.Fatal("stale callback crossed registration floor")
	}
	if apply() {
		t.Fatal("callback bound before reconnect reached replacement")
	}

	if got, ok := s.SessionWindow("token"); ok || got.Tokens != 0 {
		t.Fatalf("replacement inherited window: %+v ok=%v", got, ok)
	}
}

func TestProxyRequestPathUsesMeasuredWindowNotAdapterDefault(t *testing.T) {
	cfg := codexFoldConfig(t)
	cfg.WindowTokens = 0
	cfg.RailTokens = 10_000_000
	cfg.NetSavingsTokens = 10_000_000
	cfg.BatchInterval = 10
	cfg.KeepRounds = 1
	cfg.MinFoldBytes = 1
	cfg.LargeBlockTokens = 1_000_000
	cfg.ColdRailTokens = 500000
	cfg.MinBodyBytes = 1
	s, _ := newCodexRoute(t, cfg, codexStreamWithUsage(250000, 100000, 10))
	defer s.Close()
	s.RegisterThread("thread-window", "session-window")
	signalWindow := fold.WindowObservation{
		WindowTokens: 475000, Source: fold.WindowSourceObserved, Generation: 1, ContextEpoch: 1, OwnerKey: "session-window",
	}
	if !s.ObserveSessionWindowEvent(threadStateKey("thread-window"), signalWindow) {
		t.Fatal("thread window was rejected")
	}
	body := codexTestBody()
	postCodexThread(t, s, "session-id", "thread-window", body)
	if actual, _ := waitCalibration(t, s, threadStateKey("thread-window")); actual != 250000 {
		t.Fatalf("calibration = %d", actual)
	}
	postCodexThread(t, s, "session-id", "thread-window", body)
	if actual, _ := waitCalibration(t, s, threadStateKey("thread-window")); actual != 250000 {
		t.Fatalf("calibration = %d", actual)
	}
	postCodexThread(t, s, "session-id", "thread-window", body)
	if got, source := s.ResolveRequestWindow("thread:thread-window", harnessCodex, 0, 0); got != 475000 || source != fold.WindowSourceSession {
		t.Fatalf("request window = %d/%s, want measured 475000", got, source)
	}
	_, _, _, gate := s.foldRequestLedgerFor(threadStateKey("thread-window"), adapterResponses, body)
	if gate.window != 475000 || gate.windowSource != fold.WindowSourceContext {
		t.Fatalf("fold request window = %d, want measured 475000", gate.window)
	}
}

func TestWindowResetInvalidatesLateUsageAndCalibration(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}}
	s.RegisterSessionWithKey("token", "", "s")
	st := s.sessions["token"]
	s.noteForwardEstimate("token", 80000)
	s.noteActualContext("token", usageTotals{Seen: true, InputTokens: 90000})
	r := s.bindCacheSampleRequest("token", st, 90000)
	if !s.ObserveSessionWindowEvent("token", fold.WindowObservation{OwnerKey: "s", Reset: true, Generation: fold.NextWindowGeneration(), ContextEpoch: 1}) {
		t.Fatal("reset rejected")
	}
	if err := s.commitCacheSample(r, usageTotals{Seen: true, InputTokens: 60000}); err == nil {
		t.Fatal("accepted pre-reset sample")
	}
	if a, f := s.sessionCalibration("token"); a != 0 || f != 0 {
		t.Fatalf("stale calibration %d %d", a, f)
	}
}
