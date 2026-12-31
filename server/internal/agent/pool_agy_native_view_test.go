package agent

import (
	"testing"

	"mindfs/server/internal/agent/proxy"
)

func TestPoolAGYNativeViewBindingAndGateway(t *testing.T) {
	s, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{Mode: proxy.LiveCompactOn, ArchiveEnabled: true, ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	p := &Pool{compactProxy: s, sessions: map[string]*sessionEntry{}}
	s.RegisterAGYNative("t")
	s.RegisterConversation("t", id, "antigravity-a", true)
	e := &sessionEntry{sessionKey: "antigravity-a", proxyToken: "t", conversationID: id}
	p.sessions[e.sessionKey] = e
	if v := p.AGYNativeCompactSnapshot(e.sessionKey); v == nil || v.Status != "ready" {
		t.Fatalf("ready: %+v", v)
	}
	e.compactRestricted = true
	if v := p.AGYNativeCompactSnapshot(e.sessionKey); v.Status != "guarded" {
		t.Fatalf("restricted: %+v", v)
	}
	e.compactRestricted = false
	s.UnregisterSession("t")
	if v := p.AGYNativeCompactSnapshot(e.sessionKey); v == nil || v.Status == "ready" {
		t.Fatalf("lost transport: %+v", v)
	}
	s.RegisterAGYNative("t")
	s.RegisterConversation("t", id, e.sessionKey, true)
	s.RegisterConversation("t", id, "other", true)
	if v := p.AGYNativeCompactSnapshot(e.sessionKey); v == nil || v.Status == "ready" {
		t.Fatalf("rebound: %+v", v)
	}
	s.RegisterConversation("t", id, e.sessionKey, true)
	p.sessions["b"] = &sessionEntry{sessionKey: "b", proxyToken: "t", conversationID: id}
	if v := p.AGYNativeCompactSnapshot(e.sessionKey); v == nil || v.Status == "ready" {
		t.Fatalf("conflict: %+v", v)
	}
	delete(p.sessions, "b")
	s.RegisterSessionWithHarness("t", "http://127.0.0.1:1", "", "antigravity", true)
	if v := p.AGYNativeCompactSnapshot(e.sessionKey); v != nil {
		t.Fatalf("gateway: %+v", v)
	}
}

// A running process keeps the transport it was started with. Config changes
// affect the fallback for an unbound session, never an active native binding.
func TestAGYChipUsesLiveTransportBeforeConfiguredGateway(t *testing.T) {
	p := NewPoolWithOptions(defaultConfig(), PoolOptions{LiveCompactMode: "on", LiveCompactArchiveDir: t.TempDir()})
	defer p.CloseAll()
	const key = "antigravity-active"
	const id = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	t.Setenv("AGY_LLM_GATEWAY_URL", "https://gateway.example")
	if view := p.AGYNativeCompactSnapshot(key); view != nil {
		t.Fatalf("unbound gateway received native status: %+v", view)
	}
	p.compactProxy.RegisterAGYNative("test")
	p.compactProxy.RegisterConversation("test", id, key, true)
	p.sessions[key] = &sessionEntry{sessionKey: key, proxyToken: "test", conversationID: id}
	defer delete(p.sessions, key)
	if v := p.AGYNativeCompactSnapshot(key); v == nil || v.Status != "ready" {
		t.Fatalf("existing native session hidden by a later gateway setting: %+v", v)
	}
}
