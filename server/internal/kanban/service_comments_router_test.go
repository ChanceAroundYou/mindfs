package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPostCommentRoutesThroughRouterBeforeWaitingNode(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeRoute)
	const body = "先按这个方案处理"
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_message_user",
		args: map[string]any{"body": "收到"},
	}}

	act, _, err := f.svc.PostComment(ctx, PostCommentServiceInput{
		RootID: f.rootID, TaskID: "task-1", CommentID: "c-router-1",
		Author: "user", Role: RoleUser, Body: body,
		WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: "workflow-debug@r1",
		ExpectedRunflowNodeID: "nr-waiting-1",
	})
	if err != nil {
		t.Fatalf("PostComment: %v", err)
	}
	if act.ID != "c-router-1" || act.Body != body || act.Type != ActivityTypeUserMessage {
		t.Fatalf("stored instruction = %+v", act)
	}

	decision := f.waitDecision(t, RouterDecisionApplied)
	var brief SituationBrief
	if err := json.Unmarshal([]byte(decision.BriefJSON), &brief); err != nil {
		t.Fatalf("decode decision brief: %v", err)
	}
	if decision.TriggerKind != RouterTriggerUserMessage || decision.UserActivityID != "" ||
		brief.Trigger.UserMessage == nil || brief.Trigger.UserMessage.ID != act.ID {
		t.Fatalf("router decision = %+v brief trigger = %+v, want new-ledger user message from %s", decision, brief.Trigger, act.ID)
	}
	prompt, ok := f.agent.lastPrompt()
	if !ok || !strings.Contains(prompt, body) {
		t.Fatalf("router prompt missing comment body: ok=%v\n%s", ok, prompt)
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("ordinary comment launched %d workflow runs directly", len(runs))
	}
	requests, err := f.store.ListContinueRequests(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 0 {
		t.Fatalf("legacy continue requests = %+v, want none", requests)
	}
	pending, err := f.store.MessageQueue().ListPending(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("queue after router accepted comment = %+v, want consumed", pending)
	}
	all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Fatalf("activities after accepted comment = %+v, want retired activity table untouched", all)
	}

	// Idempotent replay: same CommentID must not create a second decision/turn.
	if _, _, err := f.svc.PostComment(ctx, PostCommentServiceInput{
		RootID: f.rootID, TaskID: "task-1", CommentID: "c-router-1",
		Author: "user", Role: RoleUser, Body: body,
		ExpectedRunflowNodeID: "nr-waiting-1",
	}); err != nil {
		t.Fatalf("PostComment replay: %v", err)
	}
	waitRouterLaneIdle(t, f.router, "task-1", false)
	decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions after replay = %d, want 1", len(decisions))
	}
}

func TestPostCommentPreservesInstructionWhenRouterUnavailable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*routeFixture)
	}{
		{"mode off", func(f *routeFixture) {
			f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeOff})
		}},
		{"shadow has no authority", func(f *routeFixture) {
			f.svc.SetRouterConfig(RouterConfig{Mode: RouterModeShadow})
		}},
		{"agent missing", func(f *routeFixture) {
			f.svc.SetRouterAgent(nil)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newRouteFixture(t, RouterModeRoute)
			tc.setup(f)
			const body = "没有 Router 也不能丢这条指令"
			act, _, err := f.svc.PostComment(ctx, PostCommentServiceInput{
				RootID: f.rootID, TaskID: "task-1", CommentID: "c-no-router",
				Author: "user", Role: RoleUser, Body: body,
				ExpectedRunflowNodeID: "nr-waiting",
			})
			if !errors.Is(err, ErrRouterUnavailable) {
				t.Fatalf("err = %v, want ErrRouterUnavailable", err)
			}
			if act.ID != "c-no-router" || act.Body != body {
				t.Fatalf("preserved activity = %+v", act)
			}
			pending, err := f.store.MessageQueue().ListPending(ctx, "task-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 1 || pending[0].TargetKind != MessageTargetRouter || pending[0].Body != body {
				t.Fatalf("pending queue = %+v, want preserved router instruction", pending)
			}
			all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 0 {
				t.Fatalf("activities = %+v, want retired activity table untouched", all)
			}
			if runs := f.runs(t); len(runs) != 0 {
				t.Fatalf("unavailable router launched %d runs", len(runs))
			}
			decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			if len(decisions) != 0 {
				t.Fatalf("decisions = %+v, want none", decisions)
			}
		})
	}
}

func TestPostCommentRejectsTerminalTaskWithoutWrites(t *testing.T) {
	for _, status := range []string{StatusSuccess, StatusCancelled, StatusCancelled} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			f := newRouteFixture(t, RouterModeRoute)
			if err := f.store.UpdateTaskStatus(ctx, "task-1", status, status == StatusSuccess); err != nil {
				t.Fatal(err)
			}
			_, _, err := f.svc.PostComment(ctx, PostCommentServiceInput{
				RootID: f.rootID, TaskID: "task-1", CommentID: "c-terminal",
				Author: "user", Role: RoleUser, Body: "结束后不能留言",
			})
			if !errors.Is(err, ErrTaskClosed) {
				t.Fatalf("err = %v, want ErrTaskClosed", err)
			}
			pending, err := f.store.MessageQueue().ListPending(ctx, "task-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 0 {
				t.Fatalf("terminal comment queued = %+v", pending)
			}
			all, err := NewActivityStore(f.store.db).ListIncludingHidden(ctx, "task-1")
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 0 {
				t.Fatalf("terminal comment stored activity = %+v", all)
			}
			decisions, err := NewRouterStore(f.store.db).ListDecisions(ctx, "task-1", 10, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			if len(decisions) != 0 {
				t.Fatalf("terminal comment reached router = %+v", decisions)
			}
		})
	}
}

func TestPostCommentRetainsInstructionUntilDecisionPersisted(t *testing.T) {
	f := newRouteFixture(t, RouterModeRoute)
	lane := f.router.lane("task-1")
	lane.mu.Lock()
	lane.running = true
	lane.mu.Unlock()
	defer func() { lane.mu.Lock(); lane.running = false; lane.queue = nil; lane.mu.Unlock() }()
	_, _, err := f.svc.PostComment(t.Context(), PostCommentServiceInput{RootID: f.rootID, TaskID: "task-1", CommentID: "blocked", Role: RoleUser, Author: "user", Body: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.store.MessageQueue().ListPending(t.Context(), "task-1")
	if err != nil || len(rows) != 1 || rows[0].Body != "pending" {
		t.Fatalf("lost instruction before durable decision: rows=%v err=%v", rows, err)
	}
}
