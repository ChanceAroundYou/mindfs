package agent

import (
	"mindfs/server/internal/agent/proxy"
	"testing"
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
