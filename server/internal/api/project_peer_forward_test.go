package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

type forwardTestRefs map[string]controlsync.ProjectRef

func (refs forwardTestRefs) ResolveProjectRef(node, root string) (controlsync.ProjectRef, error) {
	ref := refs[node]
	if ref.RootID != root {
		return ref, errors.New("unmapped")
	}
	return ref, nil
}

func TestProjectPeerForwardOwner(t *testing.T) {
	store, _ := gatewayOperatorStore(t)
	acct := store.PrimaryUserID()
	refs := forwardTestRefs{}
	primary, worker, dest := newGovernanceFixture(t).handler, newGovernanceFixture(t).handler, newGovernanceFixture(t).handler
	var stop, revoked atomic.Bool
	var executed atomic.Int32
	for node, h := range map[string]*HTTPHandler{"home": primary, "worker": worker, "dest": dest} {
		refs[node] = controlsync.ProjectRef{NodeID: node, RootID: "root", RootInstance: "inst-" + node, ProjectID: "p-" + node, Revision: 1}
		h.NodeID = node
		if h != primary {
			h.NodeRole = nodeinfo.RoleWorker
		}
		h.AppContext.Auth = store
		h.AppContext.runtimeUserID = acct
		h.DispatchRemoteEnabled = true
		h.DispatchNodeToken = "fixture-only"
		h.ProjectRefs = refs
		h.ProjectPeerStatusRecheck = func(ctx context.Context, ref controlsync.ProjectRef) error {
			if ref != refs[node] || stop.Load() {
				return errors.New("stopped or replaced")
			}
			return nil
		}
		h.AppContext.ProjectPilotControl = &PilotControl{Workspace: func(_ context.Context, root string) (ProjectWorkspace, error) {
			executed.Add(1)
			return ProjectWorkspace{RootID: root, ProjectID: refs[node].ProjectID, Ready: true}, nil
		}}
	}
	primary.LocalAgentAuthority = actionclass.NewAuthorizer(projectPeerRefStub{ref: refs["dest"]}, &projectPeerTestOwnership{})
	primary.TargetExecutionRecheck = func(context.Context, actionclass.Request) error { return nil }
	primary.ProjectRouterPeerRecheck = func(_ context.Context, req actionclass.Request) error {
		if req.Actor.NodeID != "worker" || req.Actor.Role != actionclass.RoleRouter || req.Actor.UserID != acct || refs[req.Target.NodeID] != req.Target.ProjectRef {
			return errors.New("binding")
		}
		return nil
	}
	var replay atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/project-command/forward":
			primary.handleProjectViaController(w, r)
		case "/relay/worker/api/project-command/source-check":
			body, _ := io.ReadAll(r.Body)
			replay.Store(string(body))
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			worker.handleProjectSourceCheck(w, r)
		case "/relay/dest/api/project-command":
			dest.handleProjectPeerCommand(w, r)
		case "/api/project-command/verify":
			primary.handleProjectPeerReceipt(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	router, err := agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: server.URL, LocalBaseURL: server.URL, Nodes: func() []agentgw.Node {
		return []agentgw.Node{{Name: "worker", ID: "worker", Role: "worker"}, {Name: "dest", ID: "dest", Role: "edge"}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	primary.AgentRouter, worker.AgentRouter, dest.AgentRouter = router, router, router
	for _, node := range []string{"home", "dest"} {
		call := func() (string, error) {
			initial := true
			out, err := worker.forwardOwnerProject(t.Context(), projectPeerCommand{Ref: refs["worker"], Account: acct, Target: node, Root: "root", Action: agentgw.ActionProjectRouterStatus}, func(context.Context) error {
				if !initial && revoked.Load() {
					return errors.New("revoked")
				}
				initial = false
				return nil
			})
			return string(out), err
		}
		if out, err := call(); err != nil || !strings.Contains(out, "p-"+node) {
			t.Fatalf("%s: %s %v", node, out, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/project-command/source-check?user="+acct, strings.NewReader(replay.Load().(string)))
		req.Header.Set(dispatchNodeTokenHeader, "fixture-only")
		rec := httptest.NewRecorder()
		worker.handleProjectSourceCheck(rec, req)
		if rec.Code != 403 {
			t.Fatal("reused source receipt")
		}
		revoked.Store(true)
		if _, err = call(); err == nil {
			t.Fatal("revoked turn accepted")
		}
		revoked.Store(false)
		stop.Store(true)
		if _, err = call(); err == nil {
			t.Fatal("stopped target accepted")
		}
		stop.Store(false)
	}
	if executed.Load() != 2 {
		t.Fatalf("executions %d", executed.Load())
	}

	dest.AppContext.Kanban.SetApprovalCreator(&recordingApprovalCreator{})
	dest.AppContext.Kanban.SetApprovalUserProvider(func() string { return acct })
	main, err := dest.AppContext.Kanban.EnsureProjectContext(t.Context(), kanban.EnsureProjectContextInput{RootID: "root", Ref: refs["dest"], OwnerID: "owner", ContextKey: kanban.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	dest.AppContext.ProjectPilotControl = &PilotControl{
		Workspace: func(context.Context, string) (ProjectWorkspace, error) {
			return ProjectWorkspace{Main: main, RootID: "root", Ready: true, Enabled: true, Active: true}, nil
		},
		Snapshot: func(context.Context, kanban.ProjectTaskRoute) (PilotSnapshot, error) {
			return PilotSnapshot{}, errors.New("offline handoff")
		},
	}
	write := &kanban.ProjectPeerWrite{RequestID: "stable", Sequence: 1, Name: "remote", Input: "verify result"}
	cmd := projectPeerCommand{Ref: refs["worker"], Account: acct, Target: "dest", Root: "root", Write: write, Action: agentgw.ActionProjectRouterCreate}
	var first string
	for range 2 {
		data, err := worker.forwardOwnerProject(t.Context(), cmd, func(context.Context) error { return nil })
		var receipt struct{ Task struct{ ID string } }
		if err != nil || json.Unmarshal(data, &receipt) != nil || receipt.Task.ID == "" || first != "" && receipt.Task.ID != first {
			t.Fatalf("create: %s %v", data, err)
		}
		first = receipt.Task.ID
	}
	write.Input = "different"
	if _, err := worker.forwardOwnerProject(t.Context(), cmd, func(context.Context) error { return nil }); err == nil {
		t.Fatal("conflicting create accepted")
	}
}
