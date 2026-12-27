package agent

import (
	"testing"

	"mindfs/server/internal/agent/proxy"
	agenttypes "mindfs/server/internal/agent/types"
)

func TestCompactEntryOwnership(t *testing.T) {
	s, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{ArchiveDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := &Pool{compactProxy: s, sessions: map[string]*sessionEntry{}}
	old := &sessionEntry{sessionKey: "codex-a"}
	p.sessions[old.sessionKey] = old
	p.bindThread(old, "a", false)
	if !s.SessionFoldAllowed("thread:a") {
		t.Fatal("ordinary denied")
	}
	fresh := &sessionEntry{sessionKey: old.sessionKey, compactRestricted: true}
	p.sessions[old.sessionKey] = fresh
	p.bindThread(fresh, "a", false)
	p.bindThread(old, "late", true)
	p.closeSessions([]*sessionEntry{old})
	if _, ok := s.ThreadSessionKey("late"); ok || s.ProviderSwitchMarked("late") {
		t.Fatal("stale callback")
	}
	if _, ok := s.ThreadSessionKey("a"); !ok || s.SessionFoldAllowed("thread:a") {
		t.Fatal("old close or isolated permission")
	}
	p.bindThread(fresh, "b", true)
	if _, ok := s.ThreadSessionKey("a"); ok || s.SessionFoldAllowed("thread:b") || !s.ProviderSwitchMarked("b") {
		t.Fatal("rethread")
	}
	if compactMayRead(agenttypes.OpenSessionInput{ConfigDir: "private"}) || compactMayRead(agenttypes.OpenSessionInput{ToolPolicy: &agenttypes.ToolPolicy{}}) {
		t.Fatal("restricted session can read")
	}
}

func TestCompactConflictingOwners(t *testing.T) {
	for _, conversation := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			s, err := proxy.NewServerWithLiveCompact(proxy.LiveCompactConfig{ArchiveDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			p := &Pool{compactProxy: s, sessions: map[string]*sessionEntry{}}
			s.RegisterSessionWithHarness("tok", "", "process", "antigravity", true)
			a, b := &sessionEntry{sessionKey: "a"}, &sessionEntry{sessionKey: "b", compactRestricted: true}
			key := "thread:shared"
			bind := func(e *sessionEntry) {
				p.sessions[e.sessionKey] = e
				if conversation {
					e.conversationID = "shared"
					e.proxyToken = "tok"
					key = "tok\x00shared"
					p.syncCompactLocked(e, nil)
				} else {
					p.bindThread(e, "shared", false)
				}
			}
			bind(a)
			if !s.SessionFoldAllowed(key) {
				t.Fatal("unique owner denied")
			}
			bind(b)
			if s.SessionFoldAllowed(key) {
				t.Fatal("ambiguous owner rewrites")
			}
			if reverse {
				a, b = b, a
			}
			delete(p.sessions, a.sessionKey)
			p.detachCompact(a)
			if s.SessionFoldAllowed(key) == b.compactRestricted {
				t.Fatal("wrong surviving permissions")
			}
			if !conversation {
				if id, ok := s.ThreadSessionKey("shared"); !ok || id != b.sessionKey {
					t.Fatal("wrong owner")
				}
			}
		}
	}
}
