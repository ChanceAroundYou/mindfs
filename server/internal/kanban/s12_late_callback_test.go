package kanban

import (
	"context"
	"strings"
	"testing"
)

// S12 终局保护：节点已经 success、Run 已收敛之后，迟到的会话回调（重试送达、
// 会话适配器重放、恢复重投）绝不能再动这行 —— 终态 CAS 只吃 running 的行，
// 迟到结果在投影之前就被拒。已有测试钉住 attempt 阶段的重复投递
// （workflow_executor_test 的 lost-claim 分支）与 blocked/silent 的 pending
// 语义；本文件钉住「成功之后」：迟到回调不能把 success 降回 pending/unknown，
// 也不能改写 Run 投影或任务状态。
func TestLateCallbackAfterNodeSuccessKeepsCompletion(t *testing.T) {
	ctx := context.Background()
	store, svc, run, node := newWorkflowAttemptFixture(t, "wf-late-task", "wf-late-run")

	runner := &scriptedWorkflowNodeRunner{
		outcomes: []WorkflowNodeResult{{Outcome: WorkflowNodeDone, Output: map[string]any{"summary": "第一版完成"}}},
	}
	svc.SetWorkflowNodeRunner(runner)

	first, err := svc.RunWorkflowNodeAttempt(ctx, store, run, node, attemptNodeRun(run.ID))
	if err != nil {
		t.Fatalf("RunWorkflowNodeAttempt: %v", err)
	}
	if first.Status != NodeRunSuccess {
		t.Fatalf("first attempt status = %q, want success", first.Status)
	}

	// 成功落账后的既成事实：行 success、Run 投影收敛、任务回到待审核。
	freshRun, err := store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID: %v", err)
	}
	if freshRun.NodeStates["build"] != NodeRunSuccess {
		t.Fatalf("run node state = %q, want success", freshRun.NodeStates["build"])
	}
	if projected := ProjectStatusFromRun(freshRun); projected != StatusSuccess {
		t.Fatalf("run projection = %q, want success", projected)
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q after node success, want waiting_user", task.Status)
	}
	eventsBefore, err := store.ListWorkflowRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowRunEvents: %v", err)
	}

	// 迟到回调：拿已经 success 的行再报一次，且报的是更差的结局（silent 应把
	// 行降回 pending）。CAS 必须拒收：行不在 running，也没有匹配的会话绑定。
	current, err := store.WorkflowNodeRunByID(ctx, first.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID: %v", err)
	}
	_, err = svc.finalizeWorkflowNodeResult(ctx, store, freshRun, node, current, WorkflowNodeResult{
		Outcome: WorkflowNodeSilent,
		Output:  map[string]any{"summary": "迟到的覆盖"},
		Reason:  "late duplicate report",
	})
	if err == nil {
		t.Fatal("late callback after success was accepted; want CAS rejection")
	}
	if !strings.Contains(err.Error(), "non-running") {
		t.Fatalf("late callback error = %v, want the non-running CAS rejection", err)
	}

	// 既成事实原样不动：行仍是 success 且带着第一版的输出，账本没有新事件，
	// Run 投影与任务状态不被降级。
	row, err := store.WorkflowNodeRunByID(ctx, first.ID)
	if err != nil {
		t.Fatalf("WorkflowNodeRunByID after late callback: %v", err)
	}
	if row.Status != NodeRunSuccess {
		t.Fatalf("node row status = %q after late callback, want success", row.Status)
	}
	if row.Output["summary"] != "第一版完成" {
		t.Fatalf("node output = %v after late callback, want the first completion preserved", row.Output)
	}
	eventsAfter, err := store.ListWorkflowRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListWorkflowRunEvents after late callback: %v", err)
	}
	if len(eventsAfter) != len(eventsBefore) {
		t.Fatalf("ledger events = %d, want unchanged %d (late callback must not append)", len(eventsAfter), len(eventsBefore))
	}
	freshRun, err = store.WorkflowRunByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowRunByID after late callback: %v", err)
	}
	if projected := ProjectStatusFromRun(freshRun); projected != StatusSuccess {
		t.Fatalf("run projection = %q after late callback, want success kept", projected)
	}
	task, err = store.GetTask(ctx, run.TaskID)
	if err != nil {
		t.Fatalf("GetTask after late callback: %v", err)
	}
	if task.Status != StatusWaitingUser {
		t.Fatalf("task status = %q after late callback, want waiting_user kept", task.Status)
	}
}