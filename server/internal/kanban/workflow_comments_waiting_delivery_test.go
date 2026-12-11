package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Waiting-node comment delivery is an explicit action: the caller names the
// waiting Agent NodeRun it is answering (ExpectedNodeRunID). The comment must
// turn into the node's next attempt, carry the comment body as the answer, and
// settle the continue_request/outbox projection as consumed.
func TestPostCommentDeliversToExplicitWaitingNode(t *testing.T) {
	ctx := context.Background()
	svc, runner, store, task, run := answerHarness(t, "run-comment-waiting")

	orig, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 1)
	if err != nil {
		t.Fatalf("original node run: %v", err)
	}
	if orig.Status != NodeRunWaitingUser {
		t.Fatalf("original status = %q, want waiting_user", orig.Status)
	}

	act, req, err := svc.PostComment(ctx, PostCommentServiceInput{
		RootID: task.RootID, TaskID: task.ID, CommentID: "c-wait-1",
		Author: "user", Role: RoleUser, Body: "选 A",
		ExpectedNodeRunID: orig.ID,
	})
	if err != nil {
		t.Fatalf("PostComment to waiting node: %v", err)
	}
	if act.ID != "c-wait-1" || act.Body != "选 A" {
		t.Fatalf("activity = %#v, want the stored comment", act)
	}
	if req.Status != ContinueRequestConsumed {
		t.Fatalf("request = %#v, want consumed", req)
	}
	if req.NodeRunID != orig.ID {
		t.Fatalf("request node run = %q, want the waiting row %s", req.NodeRunID, orig.ID)
	}
	if req.SessionKey != orig.SessionKey {
		t.Fatalf("request session = %q, want %q", req.SessionKey, orig.SessionKey)
	}

	answered, err := store.WorkflowNodeRunByKey(ctx, run.ID, "build", "", 0, 2)
	if err != nil {
		t.Fatalf("answered node run: %v", err)
	}
	if answered.Attempt != 2 || answered.PrevAttemptID != orig.ID {
		t.Fatalf("answered row = %+v, want attempt 2 linked to %s", answered, orig.ID)
	}
	if answered.Input["user_answer"] != "选 A" || answered.Input["user_answer_activity_id"] != "c-wait-1" {
		t.Fatalf("answered input = %#v, want the comment body as the answer", answered.Input)
	}

	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 2 {
		t.Fatalf("runner calls = %d, want 2 (blocked + comment answer)", runner.calls())
	}
	if prompt := runner.promptAt(1); !strings.Contains(prompt, "选 A") {
		t.Fatalf("second prompt missing the comment body:\n%s", prompt)
	}

	// Idempotency: replaying the same comment id must not open another attempt.
	_, again, err := svc.PostComment(ctx, PostCommentServiceInput{
		RootID: task.RootID, TaskID: task.ID, CommentID: "c-wait-1",
		Author: "user", Role: RoleUser, Body: "选 A",
		ExpectedNodeRunID: orig.ID,
	})
	if err != nil {
		t.Fatalf("PostComment replay: %v", err)
	}
	if again.Status != ContinueRequestConsumed || again.NodeRunID != orig.ID {
		t.Fatalf("replay request = %#v, want the same consumed binding on %s", again, orig.ID)
	}
	waitRuntimeIdle(t, svc, task.RootID, task.ID)
	if runner.calls() != 2 {
		t.Fatalf("runner calls after replay = %d, want 2 (no duplicate attempt)", runner.calls())
	}
	requests, err := store.ListContinueRequests(ctx, task.ID)
	if err != nil {
		t.Fatalf("ListContinueRequests: %v", err)
	}
	if len(requests) != 1 || requests[0].Status != ContinueRequestConsumed {
		t.Fatalf("persisted continue requests = %#v, want one consumed row", requests)
	}
}

// Unknown explicit targets keep the pre-existing contract: the transaction is
// rolled back with ErrCommentTargetNotActive instead of inventing a binding.
func TestPostCommentRejectsUnknownExplicitTarget(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-wait-unknown-task", "wf-wait-unknown-run", workflowCommentTestGraph)
	startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")

	_, _, err := svc.PostComment(ctx, PostCommentServiceInput{
		RootID: root.ID, TaskID: run.TaskID, CommentID: "c-unknown",
		Author: "user", Role: RoleUser, Body: "hello",
		ExpectedNodeRunID: "nr-missing",
	})
	if !errors.Is(err, ErrCommentTargetNotActive) {
		t.Fatalf("unknown target error = %v, want ErrCommentTargetNotActive", err)
	}
}

// A lookup failure while settling an explicit waiting-node answer is a system
// error, not "this comment is not an explicit answer". Swallowing it as
// handled=false makes PostComment report success while the answer was never
// delivered.
func TestDeliverToWaitingNodePropagatesLookupError(t *testing.T) {
	ctx := context.Background()
	store, svc, run, root := newWorkflowCommentFixture(t, "wf-wait-dberr-task", "wf-wait-dberr-run", workflowCommentTestGraph)

	in := PostCommentServiceInput{
		RootID: root.ID, TaskID: run.TaskID, CommentID: "c-dberr",
		Author: "user", Role: RoleUser, Body: "answer",
		ExpectedNodeRunID: "nr-dberr",
	}
	req := ContinueRequest{
		RequestID: "c-dberr", TaskID: run.TaskID, CommentID: "c-dberr",
		Status: ContinueRequestQueued, NodeRunID: "nr-dberr", SessionKey: "sess-dberr",
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	handled, err := svc.deliverToWaitingNode(ctx, store, in, &req)
	if !handled {
		t.Fatal("handled=false: explicit waiting-node lookup error was swallowed as 'not an explicit answer'")
	}
	if err == nil {
		t.Fatal("err=nil: lookup failure must surface instead of reporting the answer as handled")
	}
}
