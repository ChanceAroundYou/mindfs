package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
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
	destFixture := newGovernanceFixture(t)
	primary, worker, dest := newGovernanceFixture(t).handler, newGovernanceFixture(t).handler, destFixture.handler
	var stop, revoked, inactive atomic.Bool
	var loseReply atomic.Bool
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
			if loseReply.Swap(false) {
				rec := httptest.NewRecorder()
				dest.handleProjectPeerCommand(rec, r)
				if rec.Code != http.StatusOK {
					t.Errorf("target write failed before simulated disconnect: %d", rec.Code)
				}
				http.Error(w, "response lost", http.StatusServiceUnavailable)
			} else {
				dest.handleProjectPeerCommand(w, r)
			}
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
	main, err := dest.AppContext.Kanban.EnsureProjectContext(t.Context(), mindfs.EnsureProjectContextInput{RootID: "root", Ref: refs["dest"], OwnerID: "owner", ContextKey: mindfs.ProjectMainContextKey})
	if err != nil {
		t.Fatal(err)
	}
	dest.AppContext.ProjectPilotControl = &PilotControl{
		Workspace: func(context.Context, string) (ProjectWorkspace, error) {
			return ProjectWorkspace{Main: main, RootID: "root", Ready: true, Enabled: true, Active: !inactive.Load()}, nil
		},
		Snapshot: func(context.Context, mindfs.ProjectTaskRoute) (PilotSnapshot, error) {
			return PilotSnapshot{}, errors.New("offline handoff")
		},
	}
	dest.AppContext.ProjectPilotControl.Observe = dest.AppContext.ProjectPilotControl.Workspace
	if err := os.WriteFile(filepath.Join(destFixture.root.RootPath, "peer.md"), []byte("target text"), 0600); err != nil {
		t.Fatal(err)
	}
	doc := projectPeerCommand{Ref: refs["worker"], Account: acct, Target: "dest", Root: "root", DocumentPath: "peer.md", Action: agentgw.ActionProjectRouterStatus}
	data, err := worker.forwardOwnerProject(t.Context(), doc, func(context.Context) error { return nil })
	if err != nil || !strings.Contains(string(data), `"content":"target text"`) || !strings.Contains(string(data), `"version":`) {
		t.Fatalf("remote document: %s %v", data, err)
	}
	checks := 0
	if _, err = worker.forwardOwnerProject(t.Context(), doc, func(context.Context) error {
		checks++
		if checks > 1 {
			return errors.New("stopped")
		}
		return nil
	}); err == nil || checks < 2 {
		t.Fatal("stopped source read accepted")
	}
	stop.Store(true)
	if _, err = worker.forwardOwnerProject(t.Context(), doc, func(context.Context) error { return nil }); err == nil {
		t.Fatal("stopped target read accepted")
	}
	stop.Store(false)
	docWrite := projectPeerCommand{Ref: refs["worker"], Account: acct, Target: "dest", Root: "root", Action: agentgw.ActionProjectRouterEditDocument,
		Write: &mindfs.ProjectPeerWrite{RequestID: peerIntakeKey("worker", "p-worker", "inst-worker", "session", "original-request"), Document: &mindfs.ProjectPeerDocument{Path: "peer.md", Version: fmt.Sprintf("%x", sha256.Sum256([]byte("target text"))), Old: "target text", New: "updated text"}}}
	checks = 0
	if _, err = worker.forwardOwnerProject(t.Context(), docWrite, func(context.Context) error {
		checks++
		if checks > 1 {
			return errors.New("stopped")
		}
		return nil
	}); err == nil || checks < 2 {
		t.Fatal("stopped source write accepted")
	}
	loseReply.Store(true)
	if _, err = worker.forwardOwnerProject(t.Context(), docWrite, func(context.Context) error { return nil }); err == nil {
		t.Fatal("lost reply reported success")
	}
	lookup := doc
	lookup.DocumentRequestID = docWrite.Write.RequestID
	firstDoc, err := worker.forwardOwnerProject(t.Context(), lookup, func(context.Context) error { return nil })
	if err != nil || !strings.Contains(string(firstDoc), `"state":"verified"`) {
		t.Fatalf("receipt after disconnect: %s %v", firstDoc, err)
	}
	wrongID, wrongPath, mixed := lookup, lookup, lookup
	wrongID.DocumentRequestID, wrongPath.DocumentPath, mixed.Write = peerIntakeKey("other"), "other.md", docWrite.Write
	for _, bad := range []projectPeerCommand{wrongID, wrongPath, mixed} {
		if _, err := worker.forwardOwnerProject(t.Context(), bad, func(context.Context) error { return nil }); err == nil {
			t.Fatal("mismatched receipt accepted")
		}
	}
	secondDoc, err := worker.forwardOwnerProject(t.Context(), docWrite, func(context.Context) error { return nil })
	if err != nil || string(firstDoc) != string(secondDoc) {
		t.Fatalf("remote document receipt: %s %v", secondDoc, err)
	}
	current, err := os.ReadFile(filepath.Join(destFixture.root.RootPath, "peer.md"))
	if err != nil || string(current) != "updated text" {
		t.Fatalf("document result: %s %v", current, err)
	}
	docWrite.Write.Document.New = "different"
	if _, err = worker.forwardOwnerProject(t.Context(), docWrite, func(context.Context) error { return nil }); err == nil {
		t.Fatal("conflicting request accepted")
	}
	for _, scenario := range []string{"stopped", "rebound", "inactive"} {
		name := scenario + ".md"
		if err := os.WriteFile(filepath.Join(destFixture.root.RootPath, name), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
		write := projectPeerCommand{Ref: refs["worker"], Account: acct, Target: "dest", Root: "root", Action: agentgw.ActionProjectRouterEditDocument,
			Write: &mindfs.ProjectPeerWrite{RequestID: scenario, Document: &mindfs.ProjectPeerDocument{Path: name, Version: fmt.Sprintf("%x", sha256.Sum256([]byte("before"))), Old: "before", New: "after"}}}
		original := refs["dest"]
		checks := 0
		_, err := worker.forwardOwnerProject(t.Context(), write, func(context.Context) error {
			checks++
			if checks > 1 {
				if scenario == "inactive" {
					inactive.Store(true)
				} else if scenario == "stopped" {
					stop.Store(true)
				} else {
					changed := original
					changed.Revision++
					refs["dest"] = changed
				}
			}
			return nil
		})
		inactive.Store(false)
		stop.Store(false)
		refs["dest"] = original
		if err == nil || checks < 2 {
			t.Fatalf("%s target write accepted", scenario)
		}
		data, readErr := os.ReadFile(filepath.Join(destFixture.root.RootPath, name))
		if readErr != nil || string(data) != "before" {
			t.Fatalf("%s published: %s %v", scenario, data, readErr)
		}
	}
	write := &mindfs.ProjectPeerWrite{RequestID: "stable", Sequence: 1, Name: "remote", Input: "verify result"}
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
