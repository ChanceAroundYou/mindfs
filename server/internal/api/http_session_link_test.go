package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/session"
)

func TestPairedSessionLink(t *testing.T) {
	dst, routes, root, mgr := newMessageSenderTestHandler(t)
	chat, err := mgr.Create(t.Context(), session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	hub := dst.AppContext.GetSessionStreamHub()
	hub.SetPendingUser(root, chat.Key, "", "claude", "", "", "", "", "", false, "busy")
	dst.NodeRole = "worker"
	dst.InstanceID = "fn-instance"
	dst.DispatchRemoteEnabled = true
	dst.DispatchNodeToken = "test-link"
	wantBinding := SessionLinkBinding{}
	wantBinding.From.ProjectID = "project"
	wantBinding.From.Revision = 1
	accept := func(_ context.Context, from, source, key, r, k string, binding SessionLinkBinding) bool {
		return binding == wantBinding && from == "home" && source == "src" && key == "a" && r == root && k == chat.Key
	}
	dst.AcceptSessionLink = accept
	remote := httptest.NewTLSServer(http.StripPrefix("/relay/fn", routes))
	defer remote.Close()
	gw, err := agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: remote.URL, HTTPClient: remote.Client(), Nodes: func() []agentgw.Node {
		return []agentgw.Node{{ID: "fn-instance", Name: "fn", Role: "worker", RelayURL: remote.URL + "/relay/fn"}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	authority := actionclass.NewAuthorizer(nil, nil)
	authority.LocalSessionGrant = func(_ context.Context, req actionclass.Request) bool {
		return req.Actor.SessionKey == "a" && req.Target.SessionKey == chat.Key && req.Target.NodeID == "fn-instance" && req.Target.RootID == root
	}
	src := &HTTPHandler{AppContext: dst.AppContext, NodeID: "home", NodeName: "controller", LocalAgentAuthority: authority,
		AgentRouter: gw, AcceptSessionLink: accept, DispatchRemoteEnabled: true, DispatchNodeToken: "test-link", LocalListenAddr: "127.0.0.1:7331"}
	send := func(want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/local/api/agent/sessions/"+chat.Key+"/messages?node=fn&root="+root, strings.NewReader(`{"root_id":"`+root+`","message":"ping"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-MindFS-Local", "1")
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "127.0.0.1:7331"
		id := agentgw.CallerIdentity{UserID: "acct", Role: agentgw.RoleChat, RootID: "src", SessionKey: "a", NodeName: "controller", Agent: "codex"}
		req = req.WithContext(context.WithValue(req.Context(), sessionCallerKey{}, id))
		rec := httptest.NewRecorder()
		src.handleLocalAgentSessions(rec, req)
		if rec.Code != want {
			t.Fatalf("got %d want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	send(403) // Missing sender binding must not match the receiving configuration.
	sent := wantBinding
	src.OutgoingSessionLink = func(context.Context, actionclass.Request) (SessionLinkBinding, bool) { return sent, true }
	send(202)
	q, ok := hub.FreezeQueuedSessionMessages(chat.Key)
	if !ok || len(q) != 1 || q[0].Sender == nil || q[0].Sender.FromRootID != "src" || q[0].Sender.FromSessionKey != "a" || q[0].Sender.HopDepth != 1 {
		t.Fatalf("unexpected queue: %+v", q)
	}
	sent.From.Revision++
	send(403)
	sent = wantBinding
	src.DispatchNodeToken = "wrong"
	send(403)
	src.DispatchNodeToken = "test-link"
	dst.InstanceID = "new-instance"
	send(403)
	dst.InstanceID = "fn-instance"
	dst.AcceptSessionLink = nil
	send(403)
}
