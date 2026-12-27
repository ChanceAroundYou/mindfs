package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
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
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/relay/worker/api/project-command" {
			t.Errorf("path %s", r.URL.Path)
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
	if _, err = f.owners.RevokeWorkMandate(ref.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat"); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(http.MethodGet, path, f.chatToken, ""); rec.Code != http.StatusForbidden || calls != 1 {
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
