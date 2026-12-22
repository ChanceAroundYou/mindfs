package kanban

import (
	"context"
	"errors"
	"testing"
)

func TestPendingAskApprovalLifecycleExecutionTransitions(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	id, err := lifecycle.CreateTaskApproval(ctx, taskApprovalInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "owner-1", "executor", ""); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("claim before approve err = %v, want not open", err)
	}
	if _, err := lifecycle.DecideTaskApproval(ctx, id, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: "owner-1",
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "other-user", "executor", ""); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("wrong owner claim err = %v, want unauthorized", err)
	}
	claimed, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "owner-1", "executor", "")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if claimed.Status != PendingAskStatusExecuting || claimed.ExecutionClaimToken == "" ||
		claimed.ExecutionClaimedBy != "executor" {
		t.Fatalf("claimed ask = %+v", claimed)
	}
	if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "owner-1", "executor", ""); !errors.Is(err, ErrPendingAskAlreadyClaimed) {
		t.Fatalf("claim replay err = %v, want already claimed", err)
	}
	completed, err := lifecycle.CompleteTaskApprovalExecution(ctx, id, PendingAskExecutionCompletion{
		ClaimToken: claimed.ExecutionClaimToken, Succeeded: true,
		Result: map[string]any{"ok": true, "execution_status": float64(200)},
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if completed.Status != PendingAskStatusExecuted || completed.ExecutionResult["ok"] != true {
		t.Fatalf("completed ask = %+v", completed)
	}

	unknownID, err := lifecycle.CreateTaskApproval(ctx, withTaskApprovalDecision(taskApprovalInput(), "decision-2"))
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	if _, err := lifecycle.DecideTaskApproval(ctx, unknownID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: "owner-1",
	}); err != nil {
		t.Fatalf("approve second: %v", err)
	}
	unknownClaim, err := lifecycle.ClaimTaskApprovalExecution(ctx, unknownID, "owner-1", "executor", "claim-2")
	if err != nil {
		t.Fatalf("claim second: %v", err)
	}
	unknown, err := lifecycle.MarkTaskApprovalExecutionUnknown(ctx, unknownID, PendingAskExecutionUnknownInput{
		ClaimToken: unknownClaim.ExecutionClaimToken, Reason: "server_restarted",
	})
	if err != nil {
		t.Fatalf("mark unknown: %v", err)
	}
	if unknown.Status != PendingAskStatusExecutionUnknown || unknown.ExecutionUnknownReason != "server_restarted" {
		t.Fatalf("unknown ask = %+v", unknown)
	}
	if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, unknownID, "owner-1", "executor", ""); !errors.Is(err, ErrPendingAskExecutionUnknown) {
		t.Fatalf("unknown claim replay err = %v, want execution unknown", err)
	}
	if _, err := lifecycle.CompleteTaskApprovalExecution(ctx, unknownID, PendingAskExecutionCompletion{
		ClaimToken: unknownClaim.ExecutionClaimToken, Succeeded: true,
	}); !errors.Is(err, ErrPendingAskExecutionUnknown) {
		t.Fatalf("unknown complete err = %v, want execution unknown", err)
	}
}

func TestPendingAskApprovalLifecycleListsAndSweepsAllRoots(t *testing.T) {
	ctx := context.Background()
	store1 := newPendingAskTestStore(t)
	store2 := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store1)
	lifecycle.resolveStore = func(rootID string) (*PendingAskStore, error) {
		switch rootID {
		case "root-1":
			return store1, nil
		case "root-2":
			return store2, nil
		default:
			return nil, ErrPendingAskNotFound
		}
	}
	lifecycle.rootLister = func() []string { return []string{"root-1", "root-2"} }

	in1 := taskApprovalInput()
	in2 := withTaskApprovalDecision(taskApprovalInput(), "decision-2")
	in2.OriginRootID = "root-2"
	in2.TargetRootID = "root-2"
	id1, err := lifecycle.CreateTaskApproval(ctx, in1)
	if err != nil {
		t.Fatalf("create root1: %v", err)
	}
	id2, err := lifecycle.CreateTaskApproval(ctx, in2)
	if err != nil {
		t.Fatalf("create root2: %v", err)
	}
	for _, id := range []string{id1, id2} {
		if _, err := lifecycle.DecideTaskApproval(ctx, id, PendingAskDecisionInput{
			Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: "owner-1",
		}); err != nil {
			t.Fatalf("approve %s: %v", id, err)
		}
		if _, err := lifecycle.ClaimTaskApprovalExecution(ctx, id, "owner-1", "executor", ""); err != nil {
			t.Fatalf("claim %s: %v", id, err)
		}
	}
	asks, err := lifecycle.ListTaskApprovals(ctx)
	if err != nil {
		t.Fatalf("ListTaskApprovals: %v", err)
	}
	if len(asks) != 2 {
		t.Fatalf("listed approvals = %d, want 2", len(asks))
	}
	swept, err := lifecycle.MarkInterruptedTaskApprovalExecutionsUnknown(ctx, "server_restarted")
	if err != nil || swept != 2 {
		t.Fatalf("sweep = %d, %v; want 2, nil", swept, err)
	}
	for _, id := range []string{id1, id2} {
		ask, err := lifecycle.GetTaskApproval(ctx, id)
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if ask.Status != PendingAskStatusExecutionUnknown || ask.ExecutionUnknownReason != "server_restarted" {
			t.Fatalf("swept ask %s = %+v", id, ask)
		}
	}
}

func withTaskApprovalDecision(in TaskApprovalRequest, decisionID string) TaskApprovalRequest {
	in.DecisionID = decisionID
	return in
}
