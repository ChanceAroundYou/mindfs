package kanban

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func newTaskApprovalLifecycle(store *PendingAskStore) *PendingAskApprovalLifecycle {
	return &PendingAskApprovalLifecycle{
		resolveStore: func(rootID string) (*PendingAskStore, error) {
			if rootID != "root-1" {
				return nil, ErrPendingAskNotFound
			}
			return store, nil
		},
		defaultUserID: func() string { return "owner-1" },
		now: func() time.Time {
			return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		},
		defaultTTL: 24 * time.Hour,
		rootLister: func() []string { return []string{"root-1"} },
	}
}

func taskApprovalInput() TaskApprovalRequest {
	return TaskApprovalRequest{
		OriginNode:    "node-origin",
		OriginRootID:  "root-1",
		OriginTaskID:  "task-1",
		OriginSession: "session-1",
		CallerRole:    "router",
		CallerAgent:   "router",
		TargetNode:    "node-target",
		TargetRootID:  "root-1",
		ActionKind:    "workflow.publish",
		Summary:       "Publish workflow",
		Reason:        "ready for review",
		Payload:       map[string]any{"workflow_id": "wf-1", "version": float64(2)},
		Precondition:  map[string]any{"revision": "rev-1"},
		DecisionID:    "decision-1",
	}
}

func TestPendingAskApprovalLifecycleCreatesTaskApproval(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	in := taskApprovalInput()

	id, err := lifecycle.CreateTaskApproval(ctx, in)
	if err != nil {
		t.Fatalf("CreateTaskApproval: %v", err)
	}
	if id == "" {
		t.Fatal("CreateTaskApproval returned an empty id")
	}
	ask, err := store.GetPendingAsk(ctx, id)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if ask.Kind != PendingAskKindApproval || ask.Source != PendingAskSourceActionGate {
		t.Fatalf("ask kind/source = %s/%s", ask.Kind, ask.Source)
	}
	if ask.Status != PendingAskStatusPending {
		t.Fatalf("ask status = %s, want pending", ask.Status)
	}
	if ask.TaskID != "task-1" || ask.SessionKey != "session-1" || ask.RootID != "root-1" {
		t.Fatalf("owner fields = task=%q session=%q root=%q", ask.TaskID, ask.SessionKey, ask.RootID)
	}
	if ask.UserID != "owner-1" {
		t.Fatalf("ask user = %q, want fallback owner-1", ask.UserID)
	}
	if ask.ActionKind != in.ActionKind || ask.ActionSummary != in.Summary ||
		ask.ActionReason != in.Reason || ask.DecisionID != in.DecisionID {
		t.Fatalf("action metadata not preserved: %+v", ask)
	}
	wantTarget := map[string]any{"task_id": "task-1", "node_id": "node-target", "root_id": "root-1"}
	if !reflect.DeepEqual(ask.ActionTarget, wantTarget) {
		t.Fatalf("action target = %#v, want %#v", ask.ActionTarget, wantTarget)
	}
	if !reflect.DeepEqual(ask.ActionPayload, in.Payload) ||
		!reflect.DeepEqual(ask.ActionPrecondition, in.Precondition) {
		t.Fatalf("payload/precondition = %#v / %#v", ask.ActionPayload, ask.ActionPrecondition)
	}
	wantExpiry := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if ask.ExpiresAt == nil || !ask.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("expires_at = %v, want %v", ask.ExpiresAt, wantExpiry)
	}

	again, err := lifecycle.CreateTaskApproval(ctx, in)
	if err != nil {
		t.Fatalf("replay CreateTaskApproval: %v", err)
	}
	if again != id {
		t.Fatalf("replay id = %q, want %q", again, id)
	}
	rows, err := store.ListPendingAsks(ctx, PendingAskFilter{DecisionID: in.DecisionID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows after replay = %d, %v", len(rows), err)
	}

	conflict := in
	conflict.Summary = "different request"
	if _, err := lifecycle.CreateTaskApproval(ctx, conflict); !errors.Is(err, ErrPendingAskDecisionConflict) {
		t.Fatalf("conflicting decision err = %v, want ErrPendingAskDecisionConflict", err)
	}
}

func TestPendingAskApprovalLifecyclePreservesExplicitIDAndExpiry(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	expires := time.Date(2026, 12, 19, 18, 30, 0, 0, time.UTC)

	ask, err := lifecycle.CreateTaskApprovalWithID(ctx, taskApprovalInput(), "apr-existing-id", &expires)
	if err != nil {
		t.Fatalf("CreateTaskApprovalWithID: %v", err)
	}
	if ask.ID != "apr-existing-id" {
		t.Fatalf("ask id = %q, want explicit id", ask.ID)
	}
	if ask.ExpiresAt == nil || !ask.ExpiresAt.Equal(expires) {
		t.Fatalf("expires_at = %v, want %v", ask.ExpiresAt, expires)
	}
}

func TestPendingAskApprovalLifecycleDecidesAsOwner(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	firstID, err := lifecycle.CreateTaskApproval(ctx, taskApprovalInput())
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	if _, err := lifecycle.DecideTaskApproval(ctx, firstID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
		ActorUserID: "someone-else", Note: "not mine",
	}); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("wrong user decide err = %v, want ErrPendingAskUnauthorized", err)
	}
	approved, err := lifecycle.DecideTaskApproval(ctx, firstID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser,
		ActorUserID: "owner-1", Note: "looks good",
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.Status != PendingAskStatusApproved || approved.DecidedBy != PendingAskActorUser ||
		approved.DecidedUserID != "owner-1" || approved.DecisionNote != "looks good" {
		t.Fatalf("approved ask = %+v", approved)
	}
	if _, err := lifecycle.DecideTaskApproval(ctx, firstID, PendingAskDecisionInput{
		Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorUser, ActorUserID: "owner-1",
	}); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("repeat decide err = %v, want ErrPendingAskNotOpen", err)
	}

	second := taskApprovalInput()
	second.DecisionID = "decision-2"
	second.Summary = "Reject me"
	secondID, err := lifecycle.CreateTaskApproval(ctx, second)
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	rejected, err := lifecycle.DecideTaskApproval(ctx, secondID, PendingAskDecisionInput{
		Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser,
		ActorUserID: "owner-1", Note: "no",
	})
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if rejected.Status != PendingAskStatusRejected || rejected.EndReason != "rejected" {
		t.Fatalf("rejected ask = %+v", rejected)
	}
}

func TestPendingAskApprovalLifecycleFindsApprovalAcrossRoots(t *testing.T) {
	ctx := context.Background()
	firstStore := newPendingAskTestStore(t)
	secondStore := newPendingAskTestStore(t)
	stores := map[string]*PendingAskStore{"root-1": firstStore, "root-2": secondStore}
	lifecycle := &PendingAskApprovalLifecycle{
		resolveStore: func(rootID string) (*PendingAskStore, error) {
			store := stores[rootID]
			if store == nil {
				return nil, ErrPendingAskNotFound
			}
			return store, nil
		},
		defaultUserID: func() string { return "owner-1" },
		now: func() time.Time {
			return time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		},
		defaultTTL: 24 * time.Hour,
		rootLister: func() []string { return []string{"root-1", "root-2"} },
	}
	in := taskApprovalInput()
	in.OriginRootID = "root-2"
	in.TargetRootID = "root-2"
	secondStoreID, err := lifecycle.CreateTaskApproval(ctx, in)
	if err != nil {
		t.Fatalf("create in second root: %v", err)
	}
	found, err := lifecycle.GetTaskApproval(ctx, secondStoreID)
	if err != nil {
		t.Fatalf("GetTaskApproval across roots: %v", err)
	}
	if found.RootID != "root-2" {
		t.Fatalf("found root = %q, want root-2", found.RootID)
	}
	decided, err := lifecycle.DecideTaskApproval(ctx, secondStoreID, PendingAskDecisionInput{
		Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser, ActorUserID: "owner-1",
	})
	if err != nil || decided.Status != PendingAskStatusRejected {
		t.Fatalf("cross-root decide = %+v, %v", decided, err)
	}
}

func TestPendingAskApprovalLifecycleFallsBackToTargetRoot(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	in := taskApprovalInput()
	in.OriginRootID = ""
	in.TargetRootID = "root-1"

	id, err := lifecycle.CreateTaskApproval(ctx, in)
	if err != nil {
		t.Fatalf("create with target root fallback: %v", err)
	}
	ask, err := store.GetPendingAsk(ctx, id)
	if err != nil {
		t.Fatalf("GetPendingAsk: %v", err)
	}
	if ask.RootID != "root-1" {
		t.Fatalf("root id = %q, want root-1", ask.RootID)
	}
}

func TestPendingAskApprovalLifecycleEndsCancelled(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	id, err := lifecycle.CreateTaskApproval(ctx, taskApprovalInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	ended, err := lifecycle.EndTaskApproval(ctx, id, PendingAskEnd{
		Outcome: PendingAskEndCancelled, Reason: "cancelled by user", ActorRole: PendingAskActorUser,
	})
	if err != nil {
		t.Fatalf("EndTaskApproval: %v", err)
	}
	if ended.Status != PendingAskStatusCancelled || ended.EndReason != "cancelled by user" || ended.EndedBy != PendingAskActorUser {
		t.Fatalf("ended ask = %+v", ended)
	}
}

func TestPendingAskApprovalLifecycleCancelChecksOwner(t *testing.T) {
	ctx := context.Background()
	store := newPendingAskTestStore(t)
	lifecycle := newTaskApprovalLifecycle(store)
	id, err := lifecycle.CreateTaskApproval(ctx, taskApprovalInput())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := lifecycle.CancelTaskApprovalForUser(ctx, id, "other-user", "nope"); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("wrong owner cancel err = %v, want unauthorized", err)
	}
	still, err := store.GetPendingAsk(ctx, id)
	if err != nil || still.Status != PendingAskStatusPending {
		t.Fatalf("ask after wrong owner cancel = %+v, %v", still, err)
	}
	ended, err := lifecycle.CancelTaskApprovalForUser(ctx, id, "owner-1", "user cancel")
	if err != nil {
		t.Fatalf("owner cancel: %v", err)
	}
	if ended.Status != PendingAskStatusCancelled || ended.EndReason != "user cancel" {
		t.Fatalf("ended ask = %+v", ended)
	}
}

func TestApprovalReplayNotifiesOnlyCreator(t *testing.T) {
	l := newTaskApprovalLifecycle(newPendingAskTestStore(t))
	in := taskApprovalInput()
	in.DecisionID = "replay"
	var id string
	for i := range 2 {
		a, created, err := l.CreateOrReplayTaskApproval(context.Background(), in)
		if err != nil || created != (i == 0) || i > 0 && id != a.ID {
			t.Fatalf("attempt=%d created=%t id=%s err=%v", i, created, a.ID, err)
		}
		id = a.ID
	}
}
