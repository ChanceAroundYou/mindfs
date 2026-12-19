package kanban

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRouterPausedAndClosedGuards(t *testing.T) {
	for _, tc := range []struct {
		status string
		reason error
	}{
		{StatusPaused, ErrTaskPaused},
		{StatusSuccess, ErrTaskClosed},
		{StatusCancelled, ErrTaskClosed},
		{StatusFail, ErrTaskClosed},
	} {
		for _, timing := range []string{"before_send", "while_queued"} {
			t.Run(tc.status+"/"+timing, func(t *testing.T) {
				ctx := context.Background()
				store, svc, run, root := newWorkflowCommentFixture(t, "task-guard", "run-guard", workflowCommentTestGraph)
				agent := &promptRecordingRouterAgent{}
				svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
				svc.SetRouterAgent(agent)
				router := svc.RouterServiceForRoot(root.ID)
				t.Cleanup(router.Close)
				activity, err := svc.ActivityServiceForRoot(root.ID)
				if err != nil {
					t.Fatal(err)
				}

				// Hold this lane so the operator can close/pause after enqueue but before consumption.
				lane := router.lane(run.TaskID)
				lane.running = true
				changeStatus := func() {
					t.Helper()
					if err := store.UpdateTaskStatus(ctx, run.TaskID, tc.status, false); err != nil {
						t.Fatal(err)
					}
				}
				if timing == "before_send" {
					changeStatus()
				}
				user, reply, err := activity.CreateUserActivity(ctx, run.TaskID, "补充说明", CommentWorkflowChoiceEmpty, nil)
				if timing == "before_send" {
					if !errors.Is(err, tc.reason) || user != nil || reply != nil {
						t.Fatalf("rejected turn: user=%v reply=%v err=%v", user, reply, err)
					}
					rows, err := store.MessageQueue().ListPending(ctx, run.TaskID)
					if err != nil || len(rows) != 0 {
						t.Fatalf("rejected queue=%v err=%v", rows, err)
					}
					return
				}
				if err != nil || reply == nil {
					t.Fatalf("CreateUserActivity reply=%#v err=%v", reply, err)
				}
				if timing == "while_queued" {
					if len(lane.queue) != 1 || reply.Status != ActivityStatusPending {
						t.Fatalf("expected a pending turn in lane: reply=%#v queue=%d", reply, len(lane.queue))
					}
					changeStatus()
				}
				router.drain(run.TaskID, lane)
				if _, called := agent.lastPrompt(); called {
					t.Error("Router called model after task was paused/closed")
				}
				got := reloadTestActivity(t, store, reply.ID)
				if got.Status != ActivityStatusFailed || got.Hidden || got.Summary != tc.reason.Error() {
					t.Errorf("reply=%#v, want visible failed reply with %q", got, tc.reason)
				}
				runs, err := store.ListWorkflowRunsForTask(ctx, run.TaskID)
				if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
					t.Fatalf("runs=%#v err=%v", runs, err)
				}
			})
		}
	}
}

func TestRouterBriefTargetsRespectAgentSessionAndUniqueness(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-target", "run-target", workflowCommentTestGraph)
	task := Task{ID: run.TaskID, Status: StatusRunning}
	build := startWorkflowAgentNode(t, store, run.ID, "build", "")
	// 没有会话的节点仍然要报出来（SessionPresent=false），否则 Router 会把
	// 「节点在跑但还没有会话」误判成「没有活动节点」；能不能投递由 delivery 建议决定。
	check := func(wantNodes, wantSessions int) {
		t.Helper()
		execution := briefActiveExecution(ctx, store, run, task)
		if execution.RunID != run.ID || len(execution.CurrentNodes) != wantNodes {
			t.Fatalf("execution=%#v, want original run with %d candidates", execution, wantNodes)
		}
		sessions := 0
		for _, node := range execution.CurrentNodes {
			if node.SessionPresent {
				sessions++
			}
		}
		if sessions != wantSessions {
			t.Fatalf("execution=%#v, want %d node(s) with a session", execution, wantSessions)
		}
	}
	check(1, 0)
	startWorkflowAgentNode(t, store, run.ID, "review", "sess-review")
	// 只把有会话的 review 列成候选会错误地把它说成唯一目标；两个节点都在跑，
	// 留言不能扇出，必须都报出来。
	check(2, 1)
	if err := store.BindWorkflowNodeSession(ctx, build, "sess-build"); err != nil {
		t.Fatal(err)
	}
	check(2, 2)
}

func TestRouterHumanGateBriefRetainsExecutionWithoutDeliveryTarget(t *testing.T) {
	ctx := context.Background()
	store, svc, run, _ := newWorkflowCommentFixture(t, "task-gate-brief", "run-gate-brief", humanGateGraph())
	if err := svc.AdvanceWorkflowRun(ctx, store, run.TaskID); err != nil {
		t.Fatal(err)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatal(err)
	}
	execution := brief.ActiveExecution
	if execution == nil || execution.RunID != run.ID || execution.Status != StatusWaitingUser || len(execution.CurrentNodes) != 0 {
		t.Fatalf("gate execution = %#v, want waiting run without a delivery target", execution)
	}
	if brief.LatestRun == nil || len(brief.LatestRun.WaitingUserNodes) != 1 || brief.LatestRun.WaitingUserNodes[0] != "gate" {
		t.Fatalf("missing approval evidence: %#v", brief.LatestRun)
	}
}
