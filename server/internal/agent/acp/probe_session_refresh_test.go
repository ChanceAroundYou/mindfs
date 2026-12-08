package acp

import "testing"

func TestResetStaleSessionDropsOnlyOnRefresh(t *testing.T) {
	newProcess := func() *Process {
		stale := &sessionState{ID: "sess-stale"}
		return &Process{
			sessions:     map[string]*sessionState{"probe-healstub": stale},
			sessionsByID: map[string]*sessionState{"sess-stale": stale},
		}
	}

	proc := newProcess()
	resetStaleSession(proc, "probe-healstub", false)
	if proc.sessions["probe-healstub"] == nil {
		t.Fatal("non-refresh open dropped the cached session")
	}

	proc = newProcess()
	resetStaleSession(proc, "probe-healstub", true)
	if got := proc.sessions["probe-healstub"]; got != nil {
		t.Fatalf("refresh open kept the stale session: %+v", got)
	}
	if got := proc.sessionsByID["sess-stale"]; got != nil {
		t.Fatalf("refresh open kept the stale session id mapping: %+v", got)
	}
}
