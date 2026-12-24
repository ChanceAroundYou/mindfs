package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func stopScopeAdmitWrite(t *testing.T, gate *agenttypes.WorkerGate, id string) (*agenttypes.WorkerLease, agenttypes.WorkerBoundary, string) {
	t.Helper()
	workspace := t.TempDir()
	boundary := agenttypes.WorkerBoundary{
		DelegationID: id, Actor: "worker-1", Duty: agenttypes.WorkerDutyWrite, WorkspaceRoot: workspace,
	}
	lease, err := gate.Admit(boundary, "test")
	if err != nil {
		t.Fatalf("Admit(%s): %v", id, err)
	}
	return lease, boundary, workspace
}

func stopScopeAssertOldIdentityRevoked(t *testing.T, gate *agenttypes.WorkerGate, lease *agenttypes.WorkerLease, boundary agenttypes.WorkerBoundary, target string) {
	t.Helper()
	ctx := context.Background()
	if err := lease.CheckActive(); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("CheckActive = %v, want ErrWorkerBoundaryRevoked", err)
	}
	if err := lease.AuthorizeWrite(ctx, target, "Write"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("AuthorizeWrite old identity = %v, want ErrWorkerBoundaryRevoked", err)
	}
	for _, tool := range []string{"Bash", "mcp__mindfs_router__send_message"} {
		if err := lease.AuthorizeTool(tool); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
			t.Fatalf("AuthorizeTool(%s) old identity = %v, want ErrWorkerBoundaryRevoked", tool, err)
		}
	}
	if _, err := gate.Admit(boundary, "claim-again"); !errors.Is(err, agenttypes.ErrWorkerBoundaryRevoked) {
		t.Fatalf("old identity re-admit = %v, want ErrWorkerBoundaryRevoked", err)
	}
}

func TestLCStopScopeWorkerIsolation(t *testing.T) {
	t.Run("success terminal revokes worker before old identity can write or claim", func(t *testing.T) {
		ctx := context.Background()
		store, svc, task, _, node, _, _ := lcStopScopeSetup(t, "worker-success")
		gate := agenttypes.NewWorkerGate()
		svc.SetStopScopeWorkerRevoker(task.RootID, stopScopeGateRevoker{gate: gate})
		lease, boundary, workspace := stopScopeAdmitWrite(t, gate, "del-success")
		target := filepath.Join(workspace, "probe.txt")
		if err := os.WriteFile(target, []byte("before"), 0o600); err != nil {
			t.Fatalf("seed file: %v", err)
		}
		if err := svc.BindStopScopeWorker(ctx, task.RootID, task.ID, node.ID, boundary.DelegationID, boundary.Actor); err != nil {
			t.Fatalf("BindStopScopeWorker: %v", err)
		}
		lease.Release()
		if _, err := svc.Complete(ctx, MoveInput{RootID: task.RootID, TaskID: task.ID, Reason: "done"}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		afterTask, err := store.GetTask(ctx, task.ID)
		if err != nil || afterTask.Status != StatusSuccess {
			t.Fatalf("task after Complete = %+v err=%v", afterTask, err)
		}
		scope, err := svc.StopScopeStatus(ctx, task.RootID, "terminal:"+task.ID)
		if err != nil || scope.Scope.State != StopScopeStateConfirmed {
			t.Fatalf("terminal scope = %+v err=%v", scope.Scope, err)
		}
		if len(scope.WorkerRevocations) != 1 || !scope.WorkerRevocations[0].Revoked || !scope.WorkerRevocations[0].Isolated {
			t.Fatalf("worker revocations = %+v, want isolated revocation", scope.WorkerRevocations)
		}
		stopScopeAssertOldIdentityRevoked(t, gate, lease, boundary, target)
		data, err := os.ReadFile(target)
		if err != nil || string(data) != "before" {
			t.Fatalf("old identity modified workspace: %q err=%v", data, err)
		}
	})

	t.Run("cancel task exposes pending writer then confirms isolation after exit", func(t *testing.T) {
		ctx := context.Background()
		store, svc, task, run, node, _, _ := lcStopScopeSetup(t, "worker-cancel")
		gate := agenttypes.NewWorkerGate()
		svc.SetStopScopeWorkerRevoker(task.RootID, stopScopeGateRevoker{gate: gate})
		lease, boundary, workspace := stopScopeAdmitWrite(t, gate, "del-cancel")
		target := filepath.Join(workspace, "probe.txt")
		if err := svc.BindStopScopeWorker(ctx, task.RootID, task.ID, node.ID, boundary.DelegationID, boundary.Actor); err != nil {
			t.Fatalf("BindStopScopeWorker: %v", err)
		}
		canceller := &runtimeCanceller{}
		svc.SetWorkflowNodeCanceller(canceller)
		req := StopScopeRequest{
			ScopeID: "scope-worker-cancel", Kind: StopScopeCancelTask, RootID: task.RootID,
			TaskID: task.ID, RunID: run.ID, Reason: "cancel with live writer",
		}
		res, err := svc.ApplyStopScope(ctx, req)
		if err != nil || res.Confirmed || res.Scope.State != StopScopeStateSealed {
			t.Fatalf("cancel with live writer = %+v err=%v, want sealed unconfirmed", res, err)
		}
		if len(res.WorkerRevocations) != 1 || !res.WorkerRevocations[0].Revoked ||
			res.WorkerRevocations[0].PendingWriters != 1 || res.WorkerRevocations[0].Isolated {
			t.Fatalf("live writer revocation = %+v, want revoked with pending writer", res.WorkerRevocations)
		}
		if len(res.UnconfirmedResources) != 1 || res.UnconfirmedResources[0] != "worker:del-cancel" {
			t.Fatalf("unconfirmed resources = %v, want worker:del-cancel", res.UnconfirmedResources)
		}
		stopScopeAssertOldIdentityRevoked(t, gate, lease, boundary, target)
		afterTask, err := store.GetTask(ctx, task.ID)
		if err != nil || afterTask.Status != StatusCancelled {
			t.Fatalf("task after cancel = %+v err=%v, want cancelled", afterTask, err)
		}
		lease.Release()
		replay, err := svc.ApplyStopScope(ctx, req)
		if err != nil || !replay.Confirmed || replay.Scope.State != StopScopeStateConfirmed {
			t.Fatalf("replay after writer exit = %+v err=%v, want confirmed", replay, err)
		}
		sawIsolated := false
		for _, rev := range replay.WorkerRevocations {
			if rev.DelegationID == "del-cancel" && rev.Revoked && rev.Isolated && rev.PendingWriters == 0 {
				sawIsolated = true
			}
		}
		if !sawIsolated {
			t.Fatalf("worker revocations after exit = %+v, want isolated", replay.WorkerRevocations)
		}
		stopScopeAssertOldIdentityRevoked(t, gate, lease, boundary, target)
	})
}

func TestLCStopScope235BacklogAndSupervisorReopen(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "task-235-backlog", "run-235-backlog", agentGraph("node-1"))
	runner := &continuityFakeRunner{}
	svc.SetWorkflowNodeRunner(runner)
	if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
		t.Fatalf("UpdateTaskStatus(running): %v", err)
	}
	node := startWorkflowAgentNode(t, store, run.ID, "node-1", "sess-235-backlog")
	postTestComment(t, store, run.TaskID, "comment-235-backlog", "old queued message", node.ID)
	if err := store.FinishRunflowNode(ctx, node, RunflowNodeSuccess,
		map[string]any{"summary": "completed 20:43:38"}, time.Date(2026, 12, 23, 20, 43, 38, 0, time.UTC),
		WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}
	if _, err := svc.Complete(ctx, MoveInput{RootID: root.ID, TaskID: run.TaskID, Reason: "completed 20:43:38"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	// Replayed supervisor_reopen at 20:44:11 must be refused by the terminal seal.
	if _, err := svc.ReopenWorkflowNode(ctx, root.ID, run.TaskID, node.ID, RouterSessionModeContinue, ""); err == nil {
		t.Fatal("supervisor_reopen after terminal returned nil, want sealed refusal")
	}
	if _, _, err := store.PostComment(ctx, PostCommentInput{
		TaskID: run.TaskID, CommentID: "late-235-comment", Author: "supervisor", Role: RoleUser,
		Body: "late backlog after terminal",
	}); err != nil {
		// A late write may be rejected outright; either way it must not leave live work.
		t.Logf("late PostComment rejected: %v", err)
	}
	pending, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	for _, msg := range pending {
		if msg.State == MessageStateQueued || msg.State == MessageStatePendingPhase || msg.State == MessageStateNeedsUser {
			t.Fatalf("backlog message stayed live after terminal: %+v", msg)
		}
	}
	// Old identity cannot claim a fresh attempt either.
	stale := RunflowNode{ID: "late-235-attempt", RunID: run.ID, NodeID: node.NodeID, Status: RunflowNodePending}
	_, err = svc.RunWorkflowNodeAttempt(ctx, store, run,
		WorkflowNode{ID: "node-1", Kind: NodeKindAgent, Params: map[string]any{"prompt": "late"}}, stale)
	if !errors.Is(err, ErrStopScopeSealed) {
		t.Fatalf("late attempt error = %v, want ErrStopScopeSealed", err)
	}
	if err := svc.WakeRunflow(ctx, root.ID, run.TaskID, "supervisor_reopen"); err != nil {
		t.Fatalf("WakeRunflow replay: %v", err)
	}
	idleCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := svc.WaitRunflowIdle(idleCtx, root.ID, run.TaskID); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
	after, err := store.GetTask(ctx, run.TaskID)
	if err != nil || after.Status != StatusSuccess {
		t.Fatalf("task after replay = %+v err=%v, want success", after, err)
	}
	row, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || row.Status != RunflowNodeSuccess {
		t.Fatalf("node after replay = %+v err=%v, want success", row, err)
	}
	if got := runner.sessions(); len(got) != 0 {
		t.Fatalf("runner executed after terminal replay: %v", got)
	}
}
