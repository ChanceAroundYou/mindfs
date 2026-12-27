package proxy

import (
	"net/http/httptest"
	"testing"

	"mindfs/server/internal/agent/fold"
)

func TestRegisteredHarnessContract(t *testing.T) {
	s := &Server{sessions: map[string]*sessionState{}, liveCompact: foldTestConfig(t.TempDir())}
	s.RegisterSessionWithHarness("u", "", "claude-x", "../unknown", true)
	if s.SessionFoldAllowed("u") || s.harnessRuntimeFor("../unknown").archive != nil {
		t.Fatal("unregistered host can write")
	}
	for _, tc := range []struct{ host, wire, reason string }{
		{"future", adapterChat, "unknown_host"}, {harnessClaude, adapterChat, "protocol_mismatch"}, {"events", adapterResponses, "events_only"}, {harnessCodex, adapterResponses, ""}, {"dual", adapterResponses, ""}, {"dual", adapterAnthropic, ""},
	} {
		profiles := builtinHosts()
		profiles["events"] = hostProfile{events: true}
		profiles["dual"] = hostProfile{protocols: []string{adapterAnthropic, adapterResponses}, actions: allActions}
		b := profiles.bind(tc.host, tc.wire, true)
		if b.reason != tc.reason || (b.actions.rewrite() != (tc.reason == "")) {
			t.Fatalf("%+v => %+v", tc, b)
		}
		if b.reason == "" {
			rt := buildHostEngines(&harnessRuntime{cfg: fold.Config{}}, profiles[tc.host])
			e := rt.engines[tc.wire]
			if e == nil {
				t.Fatal("missing engine")
			}
			if tc.host == "dual" && (e.ResolveWindow(fold.Request{}, "").Tokens != 0 || e.PressureLine(258400) == 230000) {
				t.Fatal("inherited protocol policy")
			}
		}
	}
}

func TestAmbiguousCompactOwners(t *testing.T) {
	id := testConversationID
	for _, body := range []string{
		`{"messages":[{"role":"user","content":"Conversation ID: ` + id + `"}]}`,
		`{"messages":[{"role":"tool","content":"Conversation ID: ` + id + `"}]}`,
		`{"messages":[{"role":"system","content":"Conversation ID: ` + id + `x"}]}`,
		`{"messages":[{"role":"system","content":"Conversation ID: ` + id + `\nConversation ID: ` + id + `"}]}`,
		`{"messages":[{"role":"system","content":"Conversation ID: ` + id + `"}]`,
	} {
		if antigravityConversationID([]byte(body)) != "" {
			t.Fatal(body)
		}
	}
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("session-id", "a")
	r.Header.Add("thread-id", "b")
	if providerThreadID(r) != "" {
		t.Fatal("conflicting thread")
	}
}
