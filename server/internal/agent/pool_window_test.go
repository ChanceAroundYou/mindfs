package agent

import (
	"testing"

	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/proxy"
	"mindfs/server/internal/agent/types"
)

type claudeWindowSession struct {
	types.Session
	observer claude.ContextWindowObserver
}

func (s *claudeWindowSession) SetContextWindowObserver(o claude.ContextWindowObserver) {
	s.observer = o
}

type codexWindowSession struct {
	types.Session
	observer codex.ContextWindowObserver
}

func (s *codexWindowSession) SetContextWindowObserver(o codex.ContextWindowObserver) { s.observer = o }

func TestPoolWindowObserversRejectReplacedSession(t *testing.T) {
	ps, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{Mode: proxy.LiveCompactShadow})
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	p := &Pool{compactProxy: ps, sessions: map[string]*sessionEntry{}}
	c := &claudeWindowSession{}
	x := &codexWindowSession{}
	ps.RegisterSessionWithKey("t", "https://example.invalid", "c")
	ps.RegisterThread("x1", "x")
	p.sessions["c"] = &sessionEntry{session: c, sessionKey: "c", proxyToken: "t"}
	p.sessions["x"] = &sessionEntry{session: x, sessionKey: "x", threadID: "x1"}
	p.attachWindowObserver(p.sessions["c"])
	p.attachWindowObserver(p.sessions["x"])
	c.observer.ObserveContextWindow(fold.WindowObservation{WindowTokens: 200000, Generation: fold.NextWindowGeneration()})
	x.observer.ObserveContextWindow(fold.WindowObservation{WindowTokens: 475000, Generation: fold.NextWindowGeneration(), ThreadID: "x1"})
	for key, want := range map[string]int{"t": 200000, "thread:x1": 475000} {
		if got, ok := ps.SessionWindow(key); !ok || got.Tokens != want {
			t.Fatalf("%s: %+v", key, got)
		}
	}
	p.sessions["c"] = &sessionEntry{sessionKey: "c", proxyToken: "t"}
	ps.RegisterSessionWithKey("t", "https://example.invalid", "c")
	c.observer.ObserveContextWindow(fold.WindowObservation{WindowTokens: 300000, Generation: fold.NextWindowGeneration()})
	if _, ok := ps.SessionWindow("t"); ok {
		t.Fatal("retired Claude session overwrote new window")
	}
	p.sessions["x"].threadID = "x2"
	ps.RegisterThread("x2", "x")
	x.observer.ObserveContextWindow(fold.WindowObservation{WindowTokens: 475000, Generation: fold.NextWindowGeneration(), ThreadID: "x1"})
	if _, ok := ps.SessionWindow("thread:x2"); ok {
		t.Fatal("old Codex thread leaked across rethread")
	}
}
