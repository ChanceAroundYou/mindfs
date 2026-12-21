package kanban

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Interrupt a real Router turn after its brief was built, before returning the scripted decision.
type changingTaskRouterAgent struct {
	scriptedRouterAgent
	beforeAction func(context.Context) error
}

func (a *changingTaskRouterAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	if err := a.beforeAction(ctx); err != nil {
		return RouterAgentResult{}, err
	}
	return a.scriptedRouterAgent.RunRouterTurn(ctx, req)
}

func TestRouterApplyRechecksStateAfterModel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tool   string
		status string
		cause  error
		// rejected=true：收敛后 pending 任务 + 未结算 Run 已算活动执行，
		// message_agent 在校验层就被拒（RouterDecisionRejected），回复行落通用拒绝摘要。
		rejected bool
	}{
		{"cancelled_before_delivery", "router_send_to_node", StatusPending, errors.New("is cancelled"), false},
		{"completed_before_say", "router_message_user", StatusSuccess, ErrTaskClosed, false},
		{"human_gate_blocks_message_agent", "router_start_runflow", StatusPending, errors.New("message_agent is not allowed while an execution is active"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			graph := workflowCommentTestGraph
			if tc.tool == "router_start_runflow" {
				graph = humanGateGraph()
			}
			store, svc, run, root := newWorkflowCommentFixture(t, "task-apply-guard", "run-apply-guard", graph)
			const summary = "操作员验收的结果"
			switch tc.tool {
			case "router_send_to_node":
				startWorkflowAgentNode(t, store, run.ID, "build", "sess-build")
				if err := store.UpdateTaskStatus(ctx, run.TaskID, StatusRunning, false); err != nil {
					t.Fatal(err)
				}
			case "router_message_user":
				if err := store.UpdateTaskResultSummary(ctx, run.TaskID, summary); err != nil {
					t.Fatal(err)
				}
			}
			beforeAction := func(ctx context.Context) error {
				switch tc.tool {
				case "router_send_to_node":
					return svc.PauseRunflow(ctx, root.ID, run.TaskID, "人工暂停")
				case "router_message_user":
					_, err := svc.Complete(ctx, MoveInput{RootID: root.ID, TaskID: run.TaskID})
					return err
				default:
					return svc.AdvanceRunflow(ctx, store, run.TaskID)
				}
			}
			agent := &changingTaskRouterAgent{beforeAction: beforeAction}
			args := map[string]any{"body": "迟到的 Router 回复"}
			if tc.tool == "router_send_to_node" {
				args["node_id"] = "build"
			}
			agent.calls = []scriptedRouterCall{{tool: tc.tool, args: args}}
			svc.SetRouterConfig(RouterConfig{Mode: RouterModeRoute, IdleClose: time.Hour})
			svc.SetRouterAgent(agent)
			router := svc.RouterServiceForRoot(root.ID)
			t.Cleanup(router.Close)
			t.Cleanup(func() { waitRouterLaneIdle(t, router, run.TaskID, false) })
			activity, err := svc.ActivityServiceForRoot(root.ID)
			if err != nil {
				t.Fatal(err)
			}
			user, reply, err := activity.CreateUserActivity(ctx, run.TaskID, "补充", CommentWorkflowChoiceEmpty, nil)
			if err != nil {
				t.Fatal(err)
			}
			decision := waitRouteDecisionTerminal(t, store, run.TaskID)
			waitRouterLaneIdle(t, router, run.TaskID, true)
			if err := svc.WaitActivityTurnsIdle(ctx); err != nil {
				t.Fatal(err)
			}
			want := RouterDecisionFailed
			if tc.rejected {
				want = RouterDecisionRejected
			}
			if decision.Status != want || !strings.Contains(decision.Error, tc.cause.Error()) {
				t.Errorf("decision=%s error=%q, want %s with %q", decision.Status, decision.Error, want, tc.cause)
			}
			got := reloadTestActivity(t, store, reply.ID)
			wantSummary := tc.cause.Error()
			if tc.rejected {
				wantSummary = "Router 拒绝了这一轮决策"
			}
			if got.Status != ActivityStatusFailed || got.Hidden || !strings.Contains(got.Summary, wantSummary) {
				t.Errorf("reply status=%s hidden=%t summary=%q", got.Status, got.Hidden, got.Summary)
			}
			task, err := store.GetTask(ctx, run.TaskID)
			if err != nil || task.Status != tc.status {
				t.Fatalf("task status=%s err=%v", task.Status, err)
			}
			runs, err := store.ListRunflowsForTask(ctx, run.TaskID)
			if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
				t.Fatalf("runs=%#v err=%v", runs, err)
			}
			switch tc.tool {
			case "router_send_to_node":
				requests, err := store.ListOpenWorkflowComments(ctx, run.TaskID)
				if err != nil || len(requests) != 0 || reloadTestActivity(t, store, user.ID).RunflowNodeID != "" {
					t.Errorf("paused task accepted a binding: requests=%#v err=%v", requests, err)
				}
				// 暂停已把 build 节点取消：投递必须被拒绝，节点保持 cancelled。
				node, err := store.RunflowNodeByKey(ctx, run.ID, "build", "", 0)
				if err != nil || node.Status != RunflowNodeCancelled {
					t.Errorf("build node=%#v err=%v, want cancelled after pause", node, err)
				}
			case "router_message_user":
				if task.ResultSummary != summary {
					t.Errorf("terminal result changed to %q", task.ResultSummary)
				}
			case "router_start_runflow":
				gate, err := store.RunflowNodeByKey(ctx, run.ID, "gate", "", 0)
				if err != nil || gate.Status != RunflowNodePending || gate.PendingReason != RunflowNodePendingReasonAwaitingApproval {
					t.Fatalf("gate=%#v err=%v", gate, err)
				}
				// Runflow 在人工门等待时，显式「纯对话」也不再绕开引擎绑定：内置
				// Runflow 被事务护栏拒绝，可见失败回写在回复行上。
				_, reply, err := activity.CreateUserActivity(ctx, task.ID, "显式纯对话", CommentWorkflowChoiceDisabled, nil)
				if err != nil {
					t.Fatal(err)
				}
				waitRouterLaneIdle(t, router, task.ID, false)
				if err := svc.WaitActivityTurnsIdle(ctx); err != nil {
					t.Fatal(err)
				}
				runs, err := store.ListRunflowsForTask(ctx, run.TaskID)
				if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
					t.Fatalf("explicit chat started a second run: runs=%#v err=%v", runs, err)
				}
				if got := reloadTestActivity(t, store, reply.ID); got.Status != ActivityStatusFailed {
					t.Fatalf("explicit chat reply = %+v, want visible failure", got)
				}
			}
		})
	}
}

// Complete the task from inside a Router-started built-in runflow node: the
// late settle must not replace the operator's terminal result summary.
func TestRouterBuiltInResultDoesNotOverwriteTerminalSummary(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeRoute)
	const summary = "已验收"
	if err := f.store.UpdateTaskResultSummary(ctx, "task-1", summary); err != nil {
		t.Fatal(err)
	}
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_start_runflow",
		args: map[string]any{"body": "内置修复"},
	}}
	var completeErr error
	f.nodeRunner.onRun = func(WorkflowNodeExecution) error {
		_, completeErr = f.svc.Complete(ctx, MoveInput{RootID: f.rootID, TaskID: "task-1"})
		return nil
	}

	_, reply, err := f.activity.CreateUserActivity(ctx, "task-1", "修复登录", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.waitDecision(t, RouterDecisionApplied)
	if err := f.svc.WaitActivityTurnsIdle(ctx); err != nil {
		t.Fatal(err)
	}
	// driver 唤醒是异步的，节点跑完可能晚于活动回合排空。
	waitForCondition(t, func() bool { return f.nodeRunner.runCalls == 1 })
	if completeErr != nil {
		t.Fatal(completeErr)
	}
	if f.nodeRunner.runCalls != 1 {
		t.Fatalf("node runs = %d, want one", f.nodeRunner.runCalls)
	}
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil || task.Status != StatusSuccess || task.ResultSummary != summary {
		t.Errorf("task status=%q summary=%q err=%v, want the terminal summary preserved", task.Status, task.ResultSummary, err)
	}
	if got := reloadTestActivity(t, f.store, reply.ID); got.Body == "迟到的内置回复" || strings.Contains(got.Summary, "已验收") {
		t.Errorf("late settle leaked into the reply: status=%q body=%q summary=%q", got.Status, got.Body, got.Summary)
	}
}

// Complete the task when the first reply becomes visible, before its summary
// projection or the second action can write.
type completeAfterReply struct {
	ActivityBroadcaster
	complete func()
}

func (b completeAfterReply) ActivityUpdated(a *TaskActivity, _ map[string]any) {
	if a.Status == ActivityStatusCompleted && a.RouterDecisionID != "" && a.Ordinal == 0 {
		b.complete()
	}
}

func TestRouterCompletionBetweenAppliedRepliesKeepsFirstEffect(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeRoute)
	const summary = "已验收"
	if err := f.store.UpdateTaskResultSummary(ctx, "task-1", summary); err != nil {
		t.Fatal(err)
	}
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_message_user", args: map[string]any{"body": "第一条"}},
		{tool: "router_message_user", args: map[string]any{"body": "第二条"}},
	}
	var completeErr error
	f.svc.SetActivityBroadcaster(completeAfterReply{
		ActivityBroadcaster: &recordingActivityBroadcaster{},
		complete: func() {
			_, completeErr = f.svc.Complete(ctx, MoveInput{RootID: f.rootID, TaskID: "task-1"})
		},
	})
	_, reply, err := f.activity.CreateUserActivity(ctx, "task-1", "汇报", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatal(err)
	}
	decision := waitRouteDecisionTerminal(t, f.store, "task-1")
	waitRouterLaneIdle(t, f.activity.router, "task-1", true)
	if completeErr != nil {
		t.Fatal(completeErr)
	}
	if decision.Status != RouterDecisionFailed || !strings.Contains(decision.Error, ErrTaskClosed.Error()) {
		t.Errorf("decision=%s error=%q", decision.Status, decision.Error)
	}
	task, err := f.store.GetTask(ctx, "task-1")
	if err != nil || task.Status != StatusSuccess || task.ResultSummary != summary {
		t.Errorf("status=%q summary=%q err=%v", task.Status, task.ResultSummary, err)
	}
	rows, err := f.activity.activities.List(ctx, "task-1")
	if err != nil || len(rows) != 2 {
		t.Fatalf("visible activities=%d err=%v, want user and original reply", len(rows), err)
	}
	got := reloadTestActivity(t, f.store, reply.ID)
	if got.Status != ActivityStatusCompleted || got.Body != "第一条" {
		t.Errorf("first effect status=%q body=%q", got.Status, got.Body)
	}
}
