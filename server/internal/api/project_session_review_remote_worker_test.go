package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

func TestProjectSessionReviewRemoteWorkerSnapshot(t *testing.T) {
	f := newProjectSessionReviewWriteFixture(t)
	ctx := context.Background()
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateTask(ctx, mindfs.Task{ID: "task-r", RootID: f.root.ID, Status: mindfs.StatusRunning}, mindfs.TaskEvent{ID: "event-r", TaskID: "task-r", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	if err = store.CreateRunflowAndSetEngine(ctx, &mindfs.Runflow{ID: "run-r", TaskID: "task-r", Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "graph-r", Kind: mindfs.NodeKindAgent}}}}); err != nil {
		t.Fatal(err)
	}
	node, _, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: "row-r", RunID: "run-r", NodeID: "graph-r", Status: mindfs.RunflowNodePending})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, node, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err = store.BindWorkflowNodeSession(ctx, node, "worker-r"); err != nil {
		t.Fatal(err)
	}
	manager, err := f.h.AppContext.GetSessionManager(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Create(ctx, session.CreateInput{Key: "worker-r", Type: session.TypeChat, Name: "worker"}); err != nil {
		t.Fatal(err)
	}
	ref := f.turn.Ref
	if _, _, err = f.h.remoteReviewWorker(ctx, ref, f.account, "worker-r"); err == nil {
		t.Fatal("accepted worker without explicit task association")
	}
	if _, err = f.svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: ref.RootID, Ref: ref, ContextKey: mindfs.ProjectTaskContextKey("task-r"), TaskID: "task-r"}); err != nil {
		t.Fatal(err)
	}
	snap, _, err := f.h.remoteReviewWorker(ctx, ref, f.account, "worker-r")
	if err != nil || snap.TaskID != "task-r" || snap.RunID != "run-r" || snap.WorkerNodeID != "row-r" || snap.SessionKey != "worker-r" {
		t.Fatalf("snapshot=%+v err=%v", snap, err)
	}
	origin := controlsync.ProjectRef{ProjectID: ref.ProjectID, NodeID: "controller", RootID: "origin", RootInstance: "origin-inst", Revision: 1}
	route := &mindfs.ProjectSessionReviewRemoteRoute{OriginRef: origin, TargetRef: ref, OwnerID: "owner", MainSessionKey: "main", MessageType: "user", OriginalDialogMessageID: "dialog", InboxRequestID: "inbox"}
	cmd := projectPeerCommand{Target: ref.NodeID, Account: f.account, Root: ref.RootID, Ref: ref, Action: agentgw.ActionProjectRouterStatus, Review: &projectPeerReview{Operation: "deliver", Session: "worker-r", RequestID: "psr:remote", Input: "inspect", Route: route, Snapshot: &snap}}
	call := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", nil)
		f.h.serveProjectReviewPeer(rec, req, cmd)
		return rec
	}
	first := call()
	var proof mindfs.ProjectSessionReviewDeliveryProof
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &proof) != nil || proof.DeliveryState != "submitted" || f.deliverCalls != 1 {
		t.Fatalf("first status=%d body=%s calls=%d", first.Code, first.Body.String(), f.deliverCalls)
	}
	replay := call()
	if replay.Code != 200 || f.deliverCalls != 1 {
		t.Fatalf("replay status=%d calls=%d", replay.Code, f.deliverCalls)
	}
	callback := projectPeerCommand{Target: origin.NodeID, Account: f.account, Root: origin.RootID, Ref: ref, Action: agentgw.ActionProjectRouterStatus, Review: &projectPeerReview{Operation: "reply", Session: "worker-r", RequestID: "psr:remote", Reply: "reviewed"}}
	key, err := projectPeerIssue(f.h, callback, actionclass.Request{}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	callback.Receipt = key
	verify := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", nil)
		f.h.verifyRemoteProjectReviewSource(rec, req, callback)
		return rec
	}
	verified := verify()
	if verified.Code != 200 {
		t.Fatalf("callback status=%d body=%s", verified.Code, verified.Body.String())
	}
	if reused := verify(); reused.Code != 403 {
		t.Fatalf("reused callback receipt status=%d", reused.Code)
	}
	forged := snap
	forged.ExecutionGen++
	cmd.Review.Snapshot = &forged
	if got := call(); got.Code != 403 || f.deliverCalls != 1 {
		t.Fatalf("forged snapshot status=%d calls=%d", got.Code, f.deliverCalls)
	}
	wrong := ref
	wrong.Revision++
	if _, _, err = f.h.remoteReviewWorker(ctx, wrong, f.account, "worker-r"); err == nil {
		t.Fatal("accepted changed mapping")
	}
	if _, _, err = f.h.remoteReviewWorker(ctx, ref, "other-account", "worker-r"); err == nil {
		t.Fatal("accepted wrong account")
	}
	if _, _, err = f.h.remoteReviewWorker(ctx, ref, f.account, "sess-target"); err == nil {
		t.Fatal("accepted ordinary chat")
	}
	if err = store.UpdateTaskStatus(ctx, "task-r", mindfs.StatusCancelled, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.h.remoteReviewWorker(ctx, ref, f.account, "worker-r"); err == nil {
		t.Fatal("accepted retired worker")
	}
}

func TestProjectReviewWorkerRejectsDifferentProjectTask(t *testing.T) {
	f := newProjectSessionReviewWriteFixture(t)
	ctx := context.Background()
	store, err := f.svc.TaskStoreForRoot(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateTask(ctx, mindfs.Task{ID: "other-task", RootID: f.root.ID, Status: mindfs.StatusRunning}, mindfs.TaskEvent{ID: "other-event", TaskID: "other-task", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	if err = store.CreateRunflowAndSetEngine(ctx, &mindfs.Runflow{ID: "other-run", TaskID: "other-task", Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "graph", Kind: mindfs.NodeKindAgent}}}}); err != nil {
		t.Fatal(err)
	}
	node, _, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: "other-row", RunID: "other-run", NodeID: "graph", Status: mindfs.RunflowNodePending})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, node, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err = store.BindWorkflowNodeSession(ctx, node, "other-session"); err != nil {
		t.Fatal(err)
	}
	manager, err := f.h.AppContext.GetSessionManager(f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Create(ctx, session.CreateInput{Key: "other-session", Type: session.TypeChat, Name: "other"}); err != nil {
		t.Fatal(err)
	}
	other := f.turn.Ref
	other.ProjectID = "other-project"
	if _, err = f.svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: other.RootID, Ref: other, ContextKey: mindfs.ProjectTaskContextKey("other-task"), TaskID: "other-task"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.h.remoteReviewWorker(ctx, f.turn.Ref, f.account, "other-session"); err == nil {
		t.Fatal("accepted task associated with a different project")
	}
}
