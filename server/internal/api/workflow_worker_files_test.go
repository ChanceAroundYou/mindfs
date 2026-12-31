package api

import (
	"context"
	"testing"
	"time"

	at "mindfs/server/internal/agent/types"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
)

func TestWorkflowWorkerApprovalAndRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	_, svc, root := workflowsHandler(t)
	app := &AppContext{Kanban: svc, runtimeUserID: "user"}
	detail, err := svc.CreateTask(ctx, mindfs.CreateTaskInput{RootID: root})
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	run := &mindfs.Runflow{ID: "rf", TaskID: detail.Task.ID, Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "a", Name: "a", Kind: mindfs.NodeKindAgent, Params: map[string]any{"worker_files": []string{"output.txt"}}}}}}
	if err = store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	node, claimed, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: "node", NodeID: "a", RunID: "rf", SessionKey: "sdk", Status: mindfs.RunflowNodePending})
	if err != nil || !claimed {
		t.Fatalf("claim %v", err)
	}
	if err = store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = store.UpdateTaskStatus(ctx, detail.Task.ID, mindfs.StatusRunning, false); err != nil {
		t.Fatal(err)
	}
	id := agentgw.CallerIdentity{Role: agentgw.RoleWorker, UserID: "user", RootID: root, TaskID: detail.Task.ID, SessionKey: "sdk", Agent: "claude", NodeName: "home"}
	resolved, valid := app.WorkerChannel(ctx, id, "node")
	if valid == nil || !valid() || resolved.RunflowID != "rf" {
		t.Fatal("active attempt rejected")
	}
	asks, err := svc.PendingAskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	type response struct {
		b   *at.WorkerBoundary
		err error
	}
	done := make(chan response, 1)
	workspace := t.TempDir()
	go func() { b, e := app.WorkflowBoundary(ctx, id, "node", workspace); done <- response{b, e} }()
	for {
		select {
		case result := <-done:
			t.Fatalf("released before approval: %v", result.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
		open, err := asks.ListOpenPendingAsks(ctx, mindfs.PendingAskFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(open) == 0 {
			continue
		}
		if len(open) != 1 || open[0].ActionKind != "worker_files" {
			t.Fatal("unexpected approval")
		}
		if _, err = asks.DecideApproval(ctx, open[0].ID, mindfs.PendingAskDecisionInput{Decision: mindfs.PendingAskDecisionApprove, ActorRole: mindfs.PendingAskActorUser, ActorUserID: "user"}); err != nil {
			t.Fatal(err)
		}
		break
	}
	result := <-done
	if result.err != nil || result.b == nil {
		t.Fatalf("authorization: %v", result.err)
	}
	if result.b.ResourceHandler == nil {
		t.Fatal("missing worker resource gateway")
	}
	req := at.WorkerApprovalRequest{DelegationID: result.b.DelegationID, Actor: "sdk", Path: "output.txt"}
	if got, err := result.b.Approval(ctx, req); err != nil || got != at.WorkerApprovalAllow {
		t.Fatal("lost approval")
	}
	if err = store.FinishRunflowNode(ctx, node, mindfs.RunflowNodeFail, nil, time.Now(), mindfs.WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	if valid() {
		t.Fatal("retired worker still active")
	}
	if got, _ := result.b.Approval(ctx, req); got != at.WorkerApprovalDeny {
		t.Fatal("approval remained live")
	}
	if _, err := result.b.ResourceHandler(ctx, at.WorkerResourceOperation{Action: "status", RequestID: "missing"}); err == nil {
		t.Fatal("retired worker reached resource gateway")
	}
}
