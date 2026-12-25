package agent

import (
	"errors"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestSessionChannelReuseRejectsTransportChanges(t *testing.T) {
	for _, old := range []string{"", "one", "two"} {
		for _, next := range []string{"", "one", "two"} {
			entry := &sessionEntry{sessionKey: "chat", channel: old}
			in := agenttypes.OpenSessionInput{SessionKey: "chat", SessionChannel: next}
			err := checkWorkerSessionReuse(entry, in)
			if (err == nil) != (old == next) {
				t.Fatalf("%q -> %q err=%v", old, next, err)
			}
		}
	}
}

func TestSessionChannelCloseAllDedicatedCodex(t *testing.T) {
	p := NewPool(loadPoolTestConfig(t))
	s := &idleReleaseTestSession{}
	p.sessions["codex"] = &sessionEntry{agentName: "codex", sessionKey: "codex", protocol: ProtocolCodexSDK, channel: "one", session: s}
	p.CloseAll()
	if s.closeCount != 1 {
		t.Fatalf("closed dedicated client %d times", s.closeCount)
	}
}

func TestSessionChannelIdleErrorEvictsDeadClient(t *testing.T) {
	p := NewPool(loadPoolTestConfig(t))
	defer p.CloseAll()
	s := &idleReleaseTestSession{closeErr: errors.New("thread close timeout")}
	p.sessions["codex"] = &sessionEntry{agentName: "codex", sessionKey: "codex", protocol: ProtocolCodexSDK, channel: "one", session: s}
	res := p.ReleaseInactiveSessionsDetailed(time.Now())
	if _, ok := p.Get("codex"); ok || res.FailedSessions != 1 {
		t.Fatal("closed dedicated client was reused or close error lost")
	}
}

func TestSessionChannelFailureLeavesSiblingActive(t *testing.T) {
	p := NewPool(loadPoolTestConfig(t))
	defer p.CloseAll()
	a, b := &idleReleaseTestSession{}, &idleReleaseTestSession{}
	for key, s := range map[string]*idleReleaseTestSession{"a": a, "b": b} {
		p.sessions[key] = &sessionEntry{agentName: "codex", sessionKey: key, protocol: ProtocolCodexSDK, channel: "one", session: s, activeUses: 1}
	}
	if !p.CloseFailedChannel(a) || a.closeCount != 1 || b.closeCount != 0 {
		t.Fatal("failed process not isolated")
	}
	if !p.CloseFailedChannel(a) {
		t.Fatal("late failure would recycle the entire pool")
	}
	if _, ok := p.Get("b"); !ok {
		t.Fatal("lost active sibling")
	}
}
