package kanban

import (
	"context"
	"errors"
	"testing"
)

// Waiting-node comments are ordinary task messages in the Router-led contract:
// PostComment must not bind ExpectedRunflowNodeID directly to the waiting attempt.
// With no Router available the instruction stays durable and the failure is explicit.
func TestPostCommentDoesNotDirectlyDeliverToWaitingNode(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, run := answerHarness(t, "run-comment-waiting")

	orig, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("original node run: %v", err)
	}
	if orig.Status != RunflowNodeWaitingUser {
		t.Fatalf("original status = %q, want waiting_user", orig.Status)
	}

	act, _, err := svc.PostComment(ctx, PostCommentServiceInput{
		RootID: task.RootID, TaskID: task.ID, CommentID: "c-wait-1",
		Author: "user", Role: RoleUser, Body: "选 A",
		ExpectedRunflowNodeID: orig.ID,
	})
	if !errors.Is(err, ErrRouterUnavailable) {
		t.Fatalf("err = %v, want ErrRouterUnavailable", err)
	}
	if act.ID != "c-wait-1" || act.Body != "选 A" {
		t.Fatalf("activity = %#v, want the preserved comment", act)
	}
	if runner.calls() != 1 {
		t.Fatalf("runner calls = %d, want 1 (no direct waiting-node delivery)", runner.calls())
	}
	requests, err := store.ListContinueRequests(ctx, task.ID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(requests) != 0 {
		t.Fatalf("continue requests = %#v, want none", requests)
	}
	pending, err := store.MessageQueue().ListPending(ctx, task.ID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 1 || pending[0].TargetKind != MessageTargetRouter || pending[0].Body != "选 A" {
		t.Fatalf("pending = %#v, want the instruction preserved for Router", pending)
	}

	// Replay is idempotent and keeps the same single pending instruction.
	_, _, err = svc.PostComment(ctx, PostCommentServiceInput{
		RootID: task.RootID, TaskID: task.ID, CommentID: "c-wait-1",
		Author: "user", Role: RoleUser, Body: "选 A",
		ExpectedRunflowNodeID: orig.ID,
	})
	if !errors.Is(err, ErrRouterUnavailable) {
		t.Fatalf("replay err = %v, want ErrRouterUnavailable", err)
	}
	pending, err = store.MessageQueue().ListPending(ctx, task.ID)
	if err != nil {
		t.Fatalf("ListPending replay: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending after replay = %#v, want one row", pending)
	}
}

func TestPostCommentWithUnknownExplicitTargetDoesNotBindDirectly(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-wait-unknown-task", "wf-wait-unknown-run", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")

	act, _, err := svc.PostComment(ctx, PostCommentServiceInput{
		RootID: root.ID, TaskID: run.TaskID, CommentID: "c-unknown",
		Author: "user", Role: RoleUser, Body: "hello",
		ExpectedRunflowNodeID: "nr-missing",
	})
	if !errors.Is(err, ErrRouterUnavailable) {
		t.Fatalf("err = %v, want ErrRouterUnavailable instead of direct target rejection", err)
	}
	if act.ID != "c-unknown" {
		t.Fatalf("activity = %#v, want preserved comment", act)
	}
	pending, err := store.MessageQueue().ListPending(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("ListPending: %v", err)
	}
	if len(pending) != 1 || pending[0].TargetKind != MessageTargetRouter {
		t.Fatalf("pending = %#v, want one router-target instruction", pending)
	}
}
