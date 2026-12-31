package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodes"
	"mindfs/server/internal/session"
)

// A different project still requires the exact target, even on the same node.
func TestControllerProjectSessionReviewAuthority(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	req := actionclass.Request{
		Actor: actionclass.ManagedActor{
			UserID: "acct-1", Role: actionclass.RoleRouter, Source: actionclass.SourceManagedToken, Resolved: true,
			NodeID: "home", RootID: f.rootA.ID, SessionKey: "router-session",
		},
		Target: actionclass.Target{
			ProjectRef: f.refB, NodeID: "home", RootID: f.rootB.ID, SessionKey: "exact-chat", State: actionclass.TargetActive,
		},
		Action: actionclass.ActionSessionSend,
	}
	check := func(want bool) {
		t.Helper()
		err := f.handler.ProjectSessionReviewRecheck(t.Context(), req)
		if (err == nil) != want || (!want && !errors.Is(err, actionclass.ErrMandateMissing) && !errors.Is(err, actionclass.ErrMandateStale)) {
			t.Fatalf("review target %s allowed=%t want=%t err=%v", req.Target.SessionKey, err == nil, want, err)
		}
	}
	grant := func(gen int64, scope string) {
		t.Helper()
		_, err := f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{
			ActorID: "acct-1", Role: string(actionclass.RoleRouter), SessionKey: "router-session", Generation: gen,
			DecisionVersion: 1, Scopes: []string{scope}, ExpiresAt: time.Now().Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	grant(1, actionclass.ScopeRead)
	check(false)
	grant(2, actionclass.ScopeManage)
	check(false)
	grant(3, "session.send:exact-chat")
	check(true)
	ref := req.Target.ProjectRef
	req.Target.ProjectRef.ProjectID = ""
	check(false)
	req.Target.ProjectRef = ref
	req.Target.SessionKey = "different"
	check(false)
	req.Target.SessionKey = "exact-chat"
	req.Actor.SessionKey = "other-source"
	check(false)
	req.Actor.SessionKey = "router-session"
	if _, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleRouter), "", "router-session"); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestProjectReviewSameProjectMainWithoutMandate(t *testing.T) {
	f := newLifecycleAuthorityFixture(t)
	ctx := t.Context()
	main, err := f.svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: f.rootB.ID, Ref: f.refB, ContextKey: kanban.ProjectMainContextKey, OwnerID: "owner-1"})
	if err != nil {
		t.Fatal(err)
	}
	req := actionclass.Request{
		Actor:  actionclass.ManagedActor{UserID: "acct-1", NodeID: "home", RootID: f.rootB.ID, SessionKey: main.SessionKey, Role: actionclass.RoleRouter, Resolved: true, Source: actionclass.SourceManagedToken},
		Action: actionclass.ActionSessionSend,
		Target: actionclass.Target{ProjectRef: f.refB, NodeID: "home", RootID: f.rootB.ID, SessionKey: "ordinary", State: actionclass.TargetActive},
	}
	f.svc.SetApprovalUserProvider(func() string { return "acct-1" })
	check := f.handler.ProjectSessionReviewRecheck
	if err := check(ctx, req); err != nil {
		t.Errorf("project owner should not need a per-session mandate: %v", err)
	}
	for _, mutate := range []func(*actionclass.Request){
		func(r *actionclass.Request) { r.Actor.SessionKey = "unrelated" },
		func(r *actionclass.Request) { r.Target.SessionKey = main.SessionKey },
		func(r *actionclass.Request) { r.Actor.Role = actionclass.RoleChat },
		func(r *actionclass.Request) { r.Target.State = "" },
		func(r *actionclass.Request) { r.Actor.TaskID = "worker" },
		func(r *actionclass.Request) { r.Actor.UserID = "other" },
		func(r *actionclass.Request) { r.Actor.RootID = f.rootA.ID },
		func(r *actionclass.Request) { r.Actor.NodeID = "other" },
		func(r *actionclass.Request) { r.Target.ProjectRef.Revision++ },
	} {
		other := req
		mutate(&other)
		if err := check(ctx, other); err == nil {
			t.Errorf("unexpected access: %+v", other)
		}
	}
	_, err = f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{ActorID: "acct-1", Role: string(actionclass.RoleRouter), SessionKey: main.SessionKey, Generation: 1, DecisionVersion: 1, Scopes: []string{actionclass.ScopeRead}, ExpiresAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := check(ctx, req); err != nil {
		t.Fatalf("obsolete read-only grant blocked local review: %v", err)
	}
	stopped := req
	stopped.Target.ActionID = "psr:stopped"
	if _, err := f.ownB.RequestProjectStop(ctx, f.refB, kanban.ProjectStopRequest{
		RequestID: "stop-review", ActionID: stopped.Target.ActionID, TargetNodeID: "home", TargetRootID: f.rootB.ID, Reachable: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := check(ctx, stopped); !errors.Is(err, actionclass.ErrProhibited) {
		t.Fatalf("stop was ignored: %v", err)
	}
	if err := check(ctx, req); err != nil {
		t.Fatalf("unrelated stop blocked review: %v", err)
	}
	if _, err = f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleRouter), "", main.SessionKey); err != nil {
		t.Fatal(err)
	}
	if err := check(ctx, req); err == nil {
		t.Fatal("explicit revocation ignored")
	}
}

// Run the two tools through the same workspace turn and the real authority
// resolver. Only the model and the last delivery hop are replaced.
func TestProjectOwnerWorkspaceReviewAndClose(t *testing.T) {
	t.Run("normal", func(t *testing.T) { testOwnerWorkspaceReview(t, true) })
	t.Run("no-task-intake", func(t *testing.T) { testOwnerWorkspaceReview(t, false) })
}

func testOwnerWorkspaceReview(t *testing.T, intake bool) {
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	useLCGrantCapabilityProvider(t)
	fixture := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, fixture.shared)
	h := mgr.NewHTTPHandler(ws, "test")
	wireApprovalLedger(ws, h)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(ws.Nodes.Replace([]nodes.NodeConnection{{ID: lcGrantNodeID, Name: "home", Role: "controller", URL: "http://127.0.0.1:7332"}}))
	root, err := ws.Dirs.Upsert(t.TempDir())
	must(err)
	v, err := ws.ProjectPilotControl.Workspace(ctx, root.ID)
	must(err)
	manager, err := ws.GetSessionManager(root.ID)
	must(err)
	target, err := manager.Create(ctx, session.CreateInput{Key: "ordinary", Type: session.TypeChat})
	must(err)
	deliveries := 0
	h.ProjectSessionReviewDeliver = func(_ context.Context, rid, key, taskID string, worker kanban.RunflowNode, request, body string) (string, error) {
		if rid != root.ID || key != target.Key || taskID != "" || worker.ID != "" || !strings.HasPrefix(request, "psr:") || !strings.Contains(body, "review request") {
			t.Fatalf("wrong delivery %s %s %s", rid, key, request)
		}
		deliveries++
		return "delivered", nil
	}
	svc := ws.Kanban
	card, err := svc.CreateBoundProjectTask(ctx, kanban.CreateTaskInput{RootID: root.ID}, v.Main)
	must(err)
	run := &kanban.Runflow{ID: "run-313", TaskID: card.Task.ID, Revision: 1,
		Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "work", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "check"}}}}}
	must(v.Store.CreateRunflowAndSetEngine(ctx, run))
	route, err := v.Store.ProjectCutover().ResolveTask(ctx, root.ID, card.Task.ID)
	must(err)
	_, err = v.Store.ProjectCutover().ClaimExecution(ctx, kanban.ProjectCutoverClaimRequest{
		RootID: root.ID, TaskID: card.Task.ID, Binding: route.Binding, ExpectedGeneration: route.Generation,
		Side: kanban.ProjectCutoverSideProject, EffectID: "router-event:historic",
	})
	must(err)
	if !intake {
		svc.ProjectTaskIntake = nil
	}
	agent := &evidenceAgent{make(chan evidenceTurn), make(chan struct{})}
	svc.SetRouterAgent(agent)
	msg, _, err := svc.PostProjectDialogMessage(ctx, kanban.ProjectDialogMessageInput{
		RootID: root.ID, Ref: v.Main.Ref, ContextKey: v.Main.ContextKey, Body: "请协作并处理空闲任务",
		Source: "workspace", Timeline: "project-main", ClientMessageID: "owner-ops", ReplyID: "reply-owner-ops",
	})
	must(err)
	var turn evidenceTurn
	select {
	case turn = <-agent.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("missing project turn")
	}
	defer func() {
		close(agent.done)
		lcWaitProcessed(t, svc, root.ID, msg)
	}()
	for range 2 {
		_, err = turn.call("project_session_review", map[string]any{"node": lcGrantNodeID, "root": root.ID, "session": target.Key, "input": "review request"})
		must(err)
	}
	if deliveries != 1 {
		t.Fatalf("expected one delivery, got %d", deliveries)
	}
	if !intake {
		return
	}
	selector := fmt.Sprintf("#%d", card.Task.TaskNumber)
	raw, err := turn.call("project_inspect", map[string]any{"view": "disposition", "task": selector})
	must(err)
	var facts struct {
		Version string `json:"disposition_version"`
	}
	must(json.Unmarshal([]byte(raw), &facts))
	if facts.Version == "" {
		t.Fatalf("missing disposition version %s", raw)
	}
	_, err = turn.call("project_disposition", map[string]any{"task": selector, "disposition": map[string]any{
		"kind": "force_close", "version": facts.Version, "basis": "负责人确认空闲", "risk": "尚未实测", "evidence": "已核对执行记录",
	}})
	must(err)
	fresh, err := v.Store.GetTask(ctx, card.Task.ID)
	must(err)
	if fresh.Status != kanban.StatusSuccess || fresh.ArchivedAt == "" {
		t.Fatal("owner operation did not archive card")
	}
}
