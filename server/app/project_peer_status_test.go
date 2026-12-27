package app

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

// Exercise the production authorizer and target recheck before any peer call.
// The API package separately exercises receipt issuance and consumption.
func TestProjectPeerStatusProductionGovernance(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	ref, err := f.projects.RegisterRoot(controlsync.RootObservation{NodeID: "worker", RootID: f.rootB.ID, RootInstance: "remote-instance", Name: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owners.AssignOwner(f.projects, ref, "remote-owner"); err != nil {
		t.Fatal(err)
	}
	store, err := f.svc.TaskStoreForRoot(f.rootA.ID)
	if err != nil {
		t.Fatal(err)
	}
	own := kanban.NewProjectOwnership(store, "worker", f.link)
	if _, err = own.PutProjectOwner(f.ctx, ref, "remote-owner", 0); err != nil {
		t.Fatal(err)
	}
	if _, err = own.WriteProjectDecision(f.ctx, ref, kanban.ProjectDecisionWrite{RequestID: "remote-decision-request", DecisionID: "remote-decision", ExpectedVersion: 0, Kind: "project_policy", PayloadJSON: `{"version":1}`}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	revokeDuringRelay := false
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/relay/worker/api/project-command" {
			t.Errorf("path %s", r.URL.Path)
		}
		if revokeDuringRelay {
			if _, err := f.owners.RevokeWorkMandate(ref.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat"); err != nil {
				t.Error(err)
			}
		}
		req := httptest.NewRequest(http.MethodPost, "/api/project-command/verify?user=acct-1", r.Body)
		req.Header.Set("X-MindFS-Node-Token", "fixture-only")
		rec := httptest.NewRecorder()
		f.handler.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ready":true}`))
	}))
	defer relay.Close()
	f.handler.DispatchRemoteEnabled = true
	f.handler.DispatchNodeToken = "fixture-only"
	f.handler.AgentRouter, err = agentgw.NewRouter(agentgw.RouterConfig{LocalBaseURL: relay.URL, Nodes: func() []agentgw.Node { return []agentgw.Node{{ID: "worker", Name: "worker", Role: "worker"}} }})
	if err != nil {
		t.Fatal(err)
	}
	path := "/local/api/agent/project?node=worker&root=" + f.rootB.ID
	if rec := f.do(http.MethodGet, path, f.chatToken, ""); rec.Code != http.StatusForbidden || calls != 0 {
		t.Fatalf("missing mandate: %d %s calls=%d", rec.Code, rec.Body, calls)
	}
	_, err = f.owners.GrantWorkMandate(f.projects, ref, controlsync.ProjectMandate{ActorID: "acct-1", Role: string(actionclass.RoleChat), SessionKey: "sess-chat", Generation: 1, DecisionVersion: 1, Scopes: []string{actionclass.ScopeRead, actionclass.ScopeCrossNode}, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if rec := f.do(http.MethodGet, path, f.chatToken, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ready":true`) || calls != 1 {
		t.Fatalf("authorized: %d %s calls=%d", rec.Code, rec.Body, calls)
	}
	for _, write := range []struct{ url, body string }{{"/tasks", `{"input":"new work","request_id":"one"}`}, {"/select", `{"agent":"codex","model":"test-model"}`}} {
		rec := f.do(http.MethodPost, "/local/api/agent/project"+write.url+"?node=worker&root="+f.rootB.ID, f.chatToken, write.body)
		if rec.Code != http.StatusForbidden || calls != 1 {
			t.Fatalf("read-only mandate forwarded write %s status=%d calls=%d", write.url, rec.Code, calls)
		}
	}
	revokeDuringRelay = true
	if rec := f.do(http.MethodGet, path, f.chatToken, ""); rec.Code != http.StatusForbidden || calls != 2 {
		t.Fatalf("revoked before receipt: %d %s calls=%d", rec.Code, rec.Body, calls)
	}
	if rec := f.do(http.MethodGet, path, f.chatToken, ""); rec.Code != http.StatusForbidden || calls != 2 {
		t.Fatalf("revoked: %d %s calls=%d", rec.Code, rec.Body, calls)
	}
}

func TestProjectPeerStatusTargetRechecksBindingAndAuthority(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	// Production workers have no projectPrimaryLink. The HTTP handler has
	// already consumed the primary receipt before this callback runs.
	f.handler.NodeRole = nodeinfo.RoleWorker
	f.handler.ProjectPeerStatusRecheck = nil
	shared := sharedServices{projectMap: f.projects, projectOwnerIndex: f.owners}
	wireLifecycleAuthority(f.handler, shared, f.svc)
	check := f.handler.ProjectPeerStatusRecheck
	if check == nil {
		t.Fatal("peer recheck not wired")
	}
	if err := check(f.ctx, f.refB); err != nil {
		t.Fatalf("current binding: %v", err)
	}
	stale := f.refB
	stale.RootInstance = "replaced-instance"
	if err := check(f.ctx, stale); err == nil {
		t.Fatal("replaced root instance accepted")
	}
	stale = f.refB
	stale.Revision++
	if err := check(f.ctx, stale); err == nil {
		t.Fatal("stale revision accepted")
	}
	if _, err := f.ownB.PutProjectOwner(f.ctx, f.refB, "different-owner", 1); err != nil {
		t.Fatal(err)
	}
	if err := check(f.ctx, f.refB); err == nil {
		t.Fatal("mismatched target owner accepted")
	}
}

func TestProjectPeerStatusVerifiedOperatorAndReceiptRecheck(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	dir := t.TempDir()
	const password = "test-only-password"
	if err := os.WriteFile(filepath.Join(dir, "login.json"), []byte(`{"password":"`+password+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := auth.EnsureStoreAt(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	account := store.PrimaryUserID()
	f.handler.AppContext.Auth = store
	f.handler.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "home"}, account)
	ref, err := f.projects.RegisterRoot(controlsync.RootObservation{NodeID: "worker", RootID: f.rootB.ID, RootInstance: "remote-instance", Name: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owners.AssignOwner(f.projects, ref, "remote-owner"); err != nil {
		t.Fatal(err)
	}
	f.handler.DispatchRemoteEnabled = true
	f.handler.DispatchNodeToken = "fixture-only"
	stale := false
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stale {
			if _, err := f.projects.Unbind("worker", f.rootB.ID); err != nil {
				t.Error(err)
			}
		}
		req := httptest.NewRequest(http.MethodPost, "/api/project-command/verify?user="+url.QueryEscape(account), r.Body)
		req.Header.Set("X-MindFS-Node-Token", "fixture-only")
		rec := httptest.NewRecorder()
		f.handler.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		_, _ = w.Write([]byte(`{"ready":true}`))
	}))
	defer relay.Close()
	f.handler.AgentRouter, err = agentgw.NewRouter(agentgw.RouterConfig{LocalBaseURL: relay.URL, Nodes: func() []agentgw.Node { return []agentgw.Node{{ID: "worker", Name: "worker", Role: "worker"}} }})
	if err != nil {
		t.Fatal(err)
	}
	path := "/local/api/agent/project?node=worker&root=" + f.rootB.ID
	send := func(token string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "127.0.0.1:7331"
		req.Header.Set("X-MindFS-Local", "1")
		if token != "" {
			req.Header.Set("X-MindFS-Caller-Token", token)
		}
		if authenticated {
			req.SetBasicAuth("admin", password)
		}
		w := httptest.NewRecorder()
		f.handler.Routes().ServeHTTP(w, req)
		return w
	}
	forged := f.reg.Issue(agentgw.CallerIdentity{Role: agentgw.RoleOperator, UserID: account, NodeName: "home"})
	if rec := send(forged, false); rec.Code != http.StatusForbidden {
		t.Fatalf("operator token impersonation: %d %s", rec.Code, rec.Body)
	}
	if rec := send("", true); rec.Code != http.StatusOK {
		t.Fatalf("authenticated operator: %d %s", rec.Code, rec.Body)
	}
	stale = true
	if rec := send("", true); rec.Code != http.StatusForbidden {
		t.Fatalf("rebound after issuance: %d %s", rec.Code, rec.Body)
	}
}

func TestProjectRouterPeerRechecksTargetWithoutExtraMandate(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	ref, err := f.projects.RegisterRoot(controlsync.RootObservation{NodeID: "worker", RootID: f.rootB.ID, RootInstance: "remote-instance", Name: "remote"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owners.AssignOwner(f.projects, ref, "remote-owner"); err != nil {
		t.Fatal(err)
	}
	store, err := f.svc.TaskStoreForRoot(f.rootA.ID)
	if err != nil {
		t.Fatal(err)
	}
	own := kanban.NewProjectOwnership(store, "worker", f.link)
	if _, err := own.PutProjectOwner(f.ctx, ref, "remote-owner", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := own.WriteProjectDecision(f.ctx, ref, kanban.ProjectDecisionWrite{RequestID: "router-peer-decision-request", DecisionID: "router-peer-decision", ExpectedVersion: 0, Kind: "project_policy", PayloadJSON: `{"version":1}`}); err != nil {
		t.Fatal(err)
	}
	req := actionclass.Request{Actor: actionclass.ManagedActor{UserID: "acct-1", Role: actionclass.RoleRouter, NodeID: "home", RootID: f.rootA.ID, SessionKey: "project-session", Source: actionclass.SourceManagedToken, Resolved: true}, Action: actionclass.ActionProjectRouterStatus, Target: actionclass.Target{ProjectRef: ref, NodeID: "worker", RootID: f.rootB.ID, State: actionclass.TargetActive}}
	if f.handler.ProjectRouterPeerRecheck == nil {
		t.Fatal("router peer recheck not wired")
	}
	if err := f.handler.ProjectRouterPeerRecheck(f.ctx, req); err != nil {
		t.Fatalf("valid router target: %v", err)
	}
	for _, action := range []actionclass.Action{actionclass.ActionProjectRouterSelect, actionclass.ActionProjectRouterCreate} {
		req.Action = action
		if err := f.handler.ProjectRouterPeerRecheck(f.ctx, req); err != nil {
			t.Fatalf("router write blocked: %v", err)
		}
	}
	req.Action = actionclass.ActionProjectRouterTakeover
	if err := f.handler.ProjectRouterPeerRecheck(f.ctx, req); err == nil {
		t.Fatal("grant change accepted")
	}
	req.Action = actionclass.ActionProjectRouterCreate
	req.Actor.Role = actionclass.RoleChat
	if err := f.handler.ProjectRouterPeerRecheck(f.ctx, req); err == nil {
		t.Fatal("ordinary chat accepted as router")
	}
	req.Actor.Role = actionclass.RoleRouter
	req.Target.ProjectRef.RootInstance = "replaced"
	if err := f.handler.ProjectRouterPeerRecheck(f.ctx, req); err == nil {
		t.Fatal("replaced target accepted")
	}
}
