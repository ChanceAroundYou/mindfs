package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPendingAskApprovalDecisionAndExecution(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()
	ask, err := store.CreatePendingAsk(ctx, pendingAskApprovalInput())
	if err != nil {
		t.Fatalf("create approval: %v", err)
	}

	if _, err := store.DecideApproval(ctx, ask.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorRouter,
	}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("router decision err = %v, want ErrPendingAskUnauthorized", err)
	}
	if _, err := store.DecideApproval(ctx, ask.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: "someone-else",
	}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("mismatched user err = %v, want ErrPendingAskUnauthorized", err)
	}
	if _, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-1",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("claim before approval err = %v, want ErrPendingAskNotOpen", err)
	}

	approved, err := store.DecideApproval(ctx, ask.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
		ActorUserID: "user-1", Note: "looks safe",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != PendingAskStatusApproved || approved.DecidedBy != PendingAskActorUser ||
		approved.DecidedUserID != "user-1" || approved.DecidedAt == nil || approved.DecisionNote != "looks safe" {
		t.Fatalf("approved row = %#v", approved)
	}
	if _, err := store.DecideApproval(ctx, ask.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser,
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("second decision err = %v, want ErrPendingAskNotOpen", err)
	}

	if _, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorRouter, ClaimedBy: "router",
	}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("router execution err = %v, want ErrPendingAskUnauthorized", err)
	}
	executing, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-1",
	})
	if err != nil {
		t.Fatalf("claim execution: %v", err)
	}
	if executing.Status != PendingAskStatusExecuting ||
		executing.ExecutionClaimToken == "" || executing.ExecutionClaimedBy != "worker-1" ||
		executing.ExecutionClaimedAt == nil {
		t.Fatalf("executing row = %#v", executing)
	}
	if _, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-2",
	}); !errors.Is(err, ErrPendingAskAlreadyClaimed) {
		t.Fatalf("second claim err = %v, want ErrPendingAskAlreadyClaimed", err)
	}

	if _, err := store.CompleteApprovalExecution(ctx, ask.ID, PendingAskExecutionCompletion{
		ClaimToken: "wrong", Succeeded: true, Result: map[string]any{"ok": true},
	}); !errors.Is(err, ErrPendingAskClaimMismatch) {
		t.Fatalf("wrong completion token err = %v, want ErrPendingAskClaimMismatch", err)
	}
	executed, err := store.CompleteApprovalExecution(ctx, ask.ID, PendingAskExecutionCompletion{
		ClaimToken: executing.ExecutionClaimToken,
		Succeeded:  true,
		Result:     map[string]any{"ok": true},
	})
	if err != nil {
		t.Fatalf("complete execution: %v", err)
	}
	if executed.Status != PendingAskStatusExecuted || executed.ExecutedAt == nil ||
		executed.ExecutionResult["ok"] != true || executed.EndedAt == nil {
		t.Fatalf("executed row = %#v", executed)
	}
	if _, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-3",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("claim executed err = %v, want ErrPendingAskNotOpen", err)
	}
	if _, err := store.CompleteApprovalExecution(ctx, ask.ID, PendingAskExecutionCompletion{
		ClaimToken: executing.ExecutionClaimToken, Succeeded: true,
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("repeat completion err = %v, want ErrPendingAskNotOpen", err)
	}

	if _, err := store.AcknowledgeApprovalResultDelivered(ctx, ask.ID, PendingAskResultDeliveryAck{
		ExecutionClaimToken: "wrong",
	}); !errors.Is(err, ErrPendingAskClaimMismatch) {
		t.Fatalf("wrong result ack token err = %v, want ErrPendingAskClaimMismatch", err)
	}
	acked, err := store.AcknowledgeApprovalResultDelivered(ctx, ask.ID, PendingAskResultDeliveryAck{
		ExecutionClaimToken: executing.ExecutionClaimToken,
	})
	if err != nil || acked.ExecutionResultDeliveredAt == nil {
		t.Fatalf("result ack = %#v, %v", acked, err)
	}
	again, err := store.AcknowledgeApprovalResultDelivered(ctx, ask.ID, PendingAskResultDeliveryAck{
		ExecutionClaimToken: executing.ExecutionClaimToken,
	})
	if err != nil || again.ExecutionResultDeliveredAt == nil {
		t.Fatalf("idempotent result ack = %#v, %v", again, err)
	}
}

func TestPendingAskApprovalRejectAndFailure(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()

	rejectedIn := pendingAskApprovalInput()
	rejectedIn.TaskID = "task-reject"
	rejected, err := store.CreatePendingAsk(ctx, rejectedIn)
	if err != nil {
		t.Fatalf("create reject approval: %v", err)
	}
	row, err := store.DecideApproval(ctx, rejected.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser, ActorUserID: "user-1", Note: "no",
	})
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if row.Status != PendingAskStatusRejected || row.EndedAt == nil || row.EndReason != "rejected" {
		t.Fatalf("rejected row = %#v", row)
	}
	if _, err := store.ClaimApprovalExecution(ctx, rejected.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("claim rejected err = %v, want ErrPendingAskNotOpen", err)
	}

	failedIn := pendingAskApprovalInput()
	failedIn.TaskID = "task-fail"
	failed, err := store.CreatePendingAsk(ctx, failedIn)
	if err != nil {
		t.Fatalf("create fail approval: %v", err)
	}
	if _, err := store.DecideApproval(ctx, failed.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorController,
	}); err != nil {
		t.Fatalf("approve fail approval: %v", err)
	}
	executing, err := store.ClaimApprovalExecution(ctx, failed.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker",
	})
	if err != nil {
		t.Fatalf("claim fail approval: %v", err)
	}
	failedRow, err := store.CompleteApprovalExecution(ctx, failed.ID, PendingAskExecutionCompletion{
		ClaimToken: executing.ExecutionClaimToken,
		Succeeded:  false,
		Error:      "remote rejected",
	})
	if err != nil || failedRow.Status != PendingAskStatusFailed ||
		failedRow.ExecutionError != "remote rejected" || failedRow.EndedAt == nil {
		t.Fatalf("failed row = %#v, %v", failedRow, err)
	}
	if _, err := store.ClaimApprovalExecution(ctx, failed.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-2",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("replay failed execution err = %v, want ErrPendingAskNotOpen", err)
	}
	if _, err := store.AcknowledgeApprovalResultDelivered(ctx, failed.ID, PendingAskResultDeliveryAck{
		ExecutionClaimToken: executing.ExecutionClaimToken,
	}); err != nil {
		t.Fatalf("ack failed result: %v", err)
	}
}

func TestPendingAskApprovalExecutionUnknownAntiReplay(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()
	ask, err := store.CreatePendingAsk(ctx, pendingAskApprovalInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.DecideApproval(ctx, ask.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	executing, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-1",
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.MarkApprovalExecutionUnknown(ctx, ask.ID, PendingAskExecutionUnknownInput{
		ClaimToken: "wrong", Reason: "restart",
	}); !errors.Is(err, ErrPendingAskClaimMismatch) {
		t.Fatalf("wrong unknown token err = %v, want ErrPendingAskClaimMismatch", err)
	}
	unknown, err := store.MarkApprovalExecutionUnknown(ctx, ask.ID, PendingAskExecutionUnknownInput{
		ClaimToken: executing.ExecutionClaimToken, Reason: "process_restarted",
	})
	if err != nil {
		t.Fatalf("mark unknown: %v", err)
	}
	if unknown.Status != PendingAskStatusExecutionUnknown ||
		unknown.ExecutionUnknownAt == nil || unknown.ExecutionUnknownReason != "process_restarted" ||
		unknown.ExecutionClaimToken != executing.ExecutionClaimToken {
		t.Fatalf("unknown row = %#v", unknown)
	}
	again, err := store.MarkApprovalExecutionUnknown(ctx, ask.ID, PendingAskExecutionUnknownInput{
		ClaimToken: executing.ExecutionClaimToken, Reason: "other",
	})
	if err != nil || again.Status != PendingAskStatusExecutionUnknown ||
		again.ExecutionUnknownReason != "process_restarted" {
		t.Fatalf("idempotent unknown = %#v, %v", again, err)
	}
	if _, err := store.ClaimApprovalExecution(ctx, ask.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-2",
	}); !errors.Is(err, ErrPendingAskExecutionUnknown) {
		t.Fatalf("replay unknown execution err = %v, want ErrPendingAskExecutionUnknown", err)
	}
	if _, err := store.CompleteApprovalExecution(ctx, ask.ID, PendingAskExecutionCompletion{
		ClaimToken: executing.ExecutionClaimToken, Succeeded: true,
	}); !errors.Is(err, ErrPendingAskExecutionUnknown) {
		t.Fatalf("complete unknown execution err = %v, want ErrPendingAskExecutionUnknown", err)
	}
	if _, err := store.EndPendingAsk(ctx, ask.ID, PendingAskEnd{
		Outcome: PendingAskEndCancelled, Reason: "cleanup",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("end unknown execution err = %v, want ErrPendingAskNotOpen", err)
	}
	kept, err := store.GetPendingAsk(ctx, ask.ID)
	if err != nil || kept.Status != PendingAskStatusExecutionUnknown ||
		kept.ExecutionClaimToken != executing.ExecutionClaimToken {
		t.Fatalf("recovery evidence was not retained: %#v, %v", kept, err)
	}

	// Startup sweep marks every executing row unknown but leaves approved rows alone.
	second, err := store.CreatePendingAsk(ctx, pendingAskApprovalInput())
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	if _, err := store.DecideApproval(ctx, second.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("approve second: %v", err)
	}
	if _, err := store.ClaimApprovalExecution(ctx, second.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker-1",
	}); err != nil {
		t.Fatalf("claim second: %v", err)
	}
	thirdIn := pendingAskApprovalInput()
	thirdIn.TaskID = "task-approved-only"
	third, err := store.CreatePendingAsk(ctx, thirdIn)
	if err != nil {
		t.Fatalf("create third: %v", err)
	}
	if _, err := store.DecideApproval(ctx, third.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("approve third: %v", err)
	}
	n, err := store.MarkInterruptedApprovalExecutionsUnknown(ctx, "server_restarted")
	if err != nil || n != 1 {
		t.Fatalf("interrupted sweep = %d, %v, want 1", n, err)
	}
	secondRow, _ := store.GetPendingAsk(ctx, second.ID)
	if secondRow.Status != PendingAskStatusExecutionUnknown || secondRow.ExecutionUnknownReason != "server_restarted" {
		t.Fatalf("swept row = %#v", secondRow)
	}
	thirdRow, _ := store.GetPendingAsk(ctx, third.ID)
	if thirdRow.Status != PendingAskStatusApproved {
		t.Fatalf("approved row swept to %q", thirdRow.Status)
	}
}

func TestPendingAskApprovalExpiryAndEnd(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()

	pendingIn := pendingAskApprovalInput()
	pendingIn.ExpiresAt = ptrTime(store.now().Add(time.Minute))
	pending, err := store.CreatePendingAsk(ctx, pendingIn)
	if err != nil {
		t.Fatalf("create pending: %v", err)
	}
	executingIn := pendingAskApprovalInput()
	executingIn.TaskID = "task-executing"
	executingIn.ExpiresAt = ptrTime(store.now().Add(time.Minute))
	executing, err := store.CreatePendingAsk(ctx, executingIn)
	if err != nil {
		t.Fatalf("create executing: %v", err)
	}
	if _, err := store.DecideApproval(ctx, executing.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("approve executing: %v", err)
	}
	if _, err := store.ClaimApprovalExecution(ctx, executing.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker",
	}); err != nil {
		t.Fatalf("claim executing: %v", err)
	}

	// Move the store clock past both expirations.
	store.now = func() time.Time { return time.Date(2026, 12, 19, 12, 2, 0, 0, time.UTC) }
	if _, err := store.DecideApproval(ctx, pending.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); !errors.Is(err, ErrPendingAskExpired) {
		t.Fatalf("decide expired err = %v, want ErrPendingAskExpired", err)
	}
	expired, _ := store.GetPendingAsk(ctx, pending.ID)
	if expired.Status != PendingAskStatusExpired || expired.EndedAt == nil || expired.EndReason != "expired" {
		t.Fatalf("expired approval = %#v", expired)
	}
	if _, err := store.DecideApproval(ctx, executing.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser,
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("decide executing err = %v, want ErrPendingAskNotOpen", err)
	}
	if _, err := store.EndPendingAsk(ctx, executing.ID, PendingAskEnd{
		Outcome: PendingAskEndCancelled, Reason: "request_ended",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("end executing err = %v, want ErrPendingAskNotOpen", err)
	}

	approvedExpiredIn := pendingAskApprovalInput()
	approvedExpiredIn.TaskID = "task-approved-expired"
	approvedExpiredIn.ExpiresAt = ptrTime(store.now().Add(time.Second))
	approvedExpired, err := store.CreatePendingAsk(ctx, approvedExpiredIn)
	if err != nil {
		t.Fatalf("create approved expired: %v", err)
	}
	if _, err := store.DecideApproval(ctx, approvedExpired.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("approve before expiry: %v", err)
	}
	store.now = func() time.Time { return time.Date(2026, 12, 19, 12, 3, 0, 0, time.UTC) }
	if _, err := store.ClaimApprovalExecution(ctx, approvedExpired.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker",
	}); !errors.Is(err, ErrPendingAskExpired) {
		t.Fatalf("claim expired approved err = %v, want ErrPendingAskExpired", err)
	}
	row, _ := store.GetPendingAsk(ctx, approvedExpired.ID)
	if row.Status != PendingAskStatusExpired {
		t.Fatalf("status after expiry = %q", row.Status)
	}

	// Sweep expires due pending rows but never claimed executing rows.
	dueIn := pendingAskApprovalInput()
	dueIn.TaskID = "task-due"
	dueIn.ExpiresAt = ptrTime(time.Date(2026, 12, 19, 12, 4, 0, 0, time.UTC))
	due, err := store.CreatePendingAsk(ctx, dueIn)
	if err != nil {
		t.Fatalf("create due: %v", err)
	}
	store.now = func() time.Time { return time.Date(2026, 12, 19, 12, 5, 0, 0, time.UTC) }
	n, err := store.ExpireDuePendingAsks(ctx, time.Time{})
	if err != nil || n != 1 {
		t.Fatalf("expire sweep = %d, %v, want 1", n, err)
	}
	dueRow, _ := store.GetPendingAsk(ctx, due.ID)
	if dueRow.Status != PendingAskStatusExpired {
		t.Fatalf("due status = %q", dueRow.Status)
	}
	execRow, _ := store.GetPendingAsk(ctx, executing.ID)
	if execRow.Status != PendingAskStatusExecuting {
		t.Fatalf("executing row expired to %q", execRow.Status)
	}
}

func TestPendingAskEndRequestScoping(t *testing.T) {
	store := newPendingAskTestStore(t)
	ctx := context.Background()

	nodeIn := pendingAskNodeQuestionInput()
	nodeIn.TaskID = "task-end"
	nodeIn.NodeID = "node-end"
	nodeQ, err := store.CreatePendingAsk(ctx, nodeIn)
	if err != nil {
		t.Fatalf("create node q: %v", err)
	}
	routerIn := nodeIn
	routerIn.Source = PendingAskSourceRouter
	routerIn.NodeID = ""
	routerQ, err := store.CreatePendingAsk(ctx, routerIn)
	if err != nil {
		t.Fatalf("create router q: %v", err)
	}
	executingIn := pendingAskApprovalInput()
	executingIn.TaskID = "task-end"
	executingIn.NodeID = "node-end"
	executing, err := store.CreatePendingAsk(ctx, executingIn)
	if err != nil {
		t.Fatalf("create executing: %v", err)
	}
	if _, err := store.DecideApproval(ctx, executing.ID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("approve executing: %v", err)
	}
	if _, err := store.ClaimApprovalExecution(ctx, executing.ID, PendingAskExecutionClaim{
		ActorRole: PendingAskActorController, ClaimedBy: "worker",
	}); err != nil {
		t.Fatalf("claim executing: %v", err)
	}

	if _, err := store.EndPendingAsksForRequest(ctx, PendingAskRequestScope{}, PendingAskEnd{
		Outcome: PendingAskEndCancelled, Reason: "missing_scope",
	}); !errors.Is(err, ErrPendingAskInvalid) {
		t.Fatalf("empty scope err = %v, want ErrPendingAskInvalid", err)
	}
	// Router stopping a node ends node asks, but must not touch its own asks.
	n, err := store.EndPendingAsksForRequest(ctx, PendingAskRequestScope{
		TaskID: "task-end", NodeID: "node-end",
	}, PendingAskEnd{Outcome: PendingAskEndCancelled, Reason: "node_cancelled", ActorRole: PendingAskActorRouter})
	if err != nil || n != 1 {
		t.Fatalf("router scoped end = %d, %v, want 1", n, err)
	}
	nodeRow, _ := store.GetPendingAsk(ctx, nodeQ.ID)
	if nodeRow.Status != PendingAskStatusCancelled || nodeRow.EndedAt == nil {
		t.Fatalf("node ask after scope end = %#v", nodeRow)
	}
	routerRow, _ := store.GetPendingAsk(ctx, routerQ.ID)
	if routerRow.Status != PendingAskStatusPending {
		t.Fatalf("router ask changed to %q", routerRow.Status)
	}
	execRow, _ := store.GetPendingAsk(ctx, executing.ID)
	if execRow.Status != PendingAskStatusExecuting {
		t.Fatalf("executing ask changed to %q", execRow.Status)
	}
	// Session invalidation ends only asks bound to that session.
	n, err = store.EndPendingAsksForRequest(ctx, PendingAskRequestScope{
		SessionKey: nodeIn.SessionKey,
	}, PendingAskEnd{Outcome: PendingAskEndInvalidated, Reason: "session_switched", ActorRole: PendingAskActorController})
	if err != nil || n != 1 {
		t.Fatalf("session scoped end = %d, %v, want 1", n, err)
	}
	routerRow, _ = store.GetPendingAsk(ctx, routerQ.ID)
	if routerRow.Status != PendingAskStatusInvalidated || routerRow.EndReason != "session_switched" {
		t.Fatalf("router ask after session end = %#v", routerRow)
	}
}
