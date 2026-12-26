package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
)

func TestLCWakeDiagnostic(t *testing.T) {
	f := newGovernanceFixture(t)
	app := f.handler.AppContext
	app.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, "u1")
	app.taskWakeChanges = make(chan struct{}, 1)
	id := agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: f.root.ID, SessionKey: "origin", Role: agentgw.RoleChat}
	req := httptest.NewRequest("POST", "/local/api/agent/tasks", strings.NewReader(`{"name":"diagnostic"}`))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7433"
	req.Header.Set(localHeaderName, localHeaderValue)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(t.Context(), sessionCallerKey{}, id))
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	body := decodeGovernanceBody(t, rec)
	task := body["task"].(map[string]any)["id"].(string)
	for _, tc := range []struct {
		name, user, session string
		visible             bool
	}{{"origin", "u1", "origin", true}, {"session", "u1", "other", false}, {"account", "u2", "origin", false}} {
		t.Run(tc.name, func(t *testing.T) {
			caller := id
			caller.UserID = tc.user
			caller.SessionKey = tc.session
			r := httptest.NewRequest("GET", "/local/api/agent/tasks/"+task, nil)
			r = r.WithContext(context.WithValue(t.Context(), sessionCallerKey{}, caller))
			r.RemoteAddr = "127.0.0.1:50000"
			r.Host = "127.0.0.1:7433"
			r.Header.Set(localHeaderName, localHeaderValue)
			out := httptest.NewRecorder()
			f.router.ServeHTTP(out, r)
			got := decodeGovernanceBody(t, out)
			diagnostic, ok := got["wake_diagnostic"].(map[string]any)
			if ok != tc.visible {
				t.Fatalf("diagnostic visibility: %s", out.Body.String())
			}
			if ok && (diagnostic["registration"] != "waiting" || diagnostic["event_type"] != "unknown" || diagnostic["processing"] != "unknown") {
				t.Fatalf("diagnostic: %s", out.Body.String())
			}
		})
	}
}
