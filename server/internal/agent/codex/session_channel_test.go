package codex

import (
	"testing"
)

func TestSessionChannelOwnsDedicatedClient(t *testing.T) {
	r := NewRuntime()
	defer r.CloseAll()
	opts := OpenOptions{AgentName: "codex"}
	shared := r.getOrCreateClient(opts)
	if shared != r.getOrCreateClient(opts) {
		t.Fatal("legacy client not shared")
	}
	opts.Dedicated = true
	a, b := r.getOrCreateClient(opts), r.getOrCreateClient(opts)
	if a == b || a == shared || b == shared || len(r.clients) != 1 {
		t.Fatal("managed app-server reused")
	}
	a.Close()
	b.Close()
}
