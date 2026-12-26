package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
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
	report   fold.WindowObservation
}

func (s *claudeWindowSession) SetContextWindowObserver(o claude.ContextWindowObserver) {
	s.observer = o
	if s.report.Generation != 0 {
		o.ObserveContextWindow(s.report)
	}
}

func (s *claudeWindowSession) Close() error { return nil }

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
	oldClaude := &sessionEntry{session: c, sessionKey: "c", proxyToken: "t"}
	p.sessions["c"] = oldClaude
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
	c.report = fold.WindowObservation{WindowTokens: 475000, Generation: fold.NextWindowGeneration()}
	p.attachWindowObserver(oldClaude)
	if _, ok := ps.SessionWindow("t"); ok {
		t.Fatal("retired Claude session overwrote new window via a callback or late attachment")
	}
	p.sessions["x"].threadID = "x2"
	ps.RegisterThread("x2", "x")
	x.observer.ObserveContextWindow(fold.WindowObservation{WindowTokens: 475000, Generation: fold.NextWindowGeneration(), ThreadID: "x1"})
	if _, ok := ps.SessionWindow("thread:x2"); ok {
		t.Fatal("old Codex thread leaked across rethread")
	}
}

func TestPoolConcurrentOpenBindsClaudeWindowToWinningEntry(t *testing.T) {
	settingsDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", settingsDir)
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	defs := []Definition{
		{Name: "claude-a", Protocol: ProtocolClaudeSDK},
		{Name: "claude-b", Protocol: ProtocolClaudeSDK},
	}
	ps, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{Mode: proxy.LiveCompactShadow})
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	p := &Pool{
		cfg: Config{Agents: defs}, compactProxy: ps, sessions: make(map[string]*sessionEntry),
		pendingProxyTokens: make(map[string]string), runtimeLocks: make(map[runtimeGroup]*runtimeLock),
	}
	defer p.CloseAll()
	p.openClaudeSession = func(_ context.Context, opts claude.OpenOptions) (types.Session, error) {
		token := opts.Env["MINDFS_PROXY_TOKEN"]
		got, source := p.compactProxy.ResolveRequestWindow(token, "claude", 0, 0)
		if got != fold.ClaudeCodeFallbackWindow || source != fold.WindowSourceFallback {
			return nil, fmt.Errorf("before first result: window = %d/%s", got, source)
		}
		return &claudeWindowSession{report: fold.WindowObservation{
			WindowTokens: 475000, Source: fold.WindowSourceObserved, Generation: fold.NextWindowGeneration(),
			OwnerKey: opts.SessionKey,
		}}, nil
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 40 {
		wg.Go(func() {
			<-start
			key := fmt.Sprintf("session-%d", i)
			if _, err := p.GetOrCreate(context.Background(), types.OpenSessionInput{
				SessionKey: key, AgentName: defs[i%len(defs)].Name,
			}); err != nil {
				t.Errorf("%s: %v", key, err)
				return
			}
			p.mu.Lock()
			token := p.sessions[key].proxyToken
			p.mu.Unlock()
			got, source := p.compactProxy.ResolveRequestWindow(token, "claude", 0, 180000)
			if got != 475000 || source != fold.WindowSourceSession {
				t.Errorf("%s: first measured window = %d/%s, want 475000/%s", key, got, source, fold.WindowSourceSession)
			}
		})
	}
	close(start)
	wg.Wait()
}
