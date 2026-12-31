package mindfs

import (
	"context"
	"testing"
)

// 运行时四的零活动行回归：HumanGate 停等与批准、worker_request 升级、worktree
// 合并冲突、普通节点转移，四条链路都必须把证据落在各自的真值表上
// （pending_asks / runflow_events / router_events / task_events），
// task_activities 全程零行。
func TestRuntime4JourneysLeaveNoActivityRows(t *testing.T) {
	ctx := context.Background()
	const taskID, runID = "wf-r4-task", "wf-r4-run"
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "verify", Name: "上线确认", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, graph)
	node := graph.Nodes[0]

	assertNoActivityRows := func(stage string) {
		t.Helper()
		rows, err := NewActivityStore(store.db).ListIncludingHidden(ctx, taskID)
		if err != nil {
			t.Fatalf("%s: list activities: %v", stage, err)
		}
		if len(rows) != 0 {
			t.Fatalf("%s: task_activities rows = %+v, want 0", stage, rows)
		}
	}
	assertNoActivityRows("before any transition")

	// 1) HumanGate 停等：真值是节点 pending(awaiting_approval) + human_waiting 事件
	//    + pending_asks 待办，不再物化 gate 活动卡。
	loading, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	nr := workflowTopLevelNode(loading, node)
	nr.PendingReason = RunflowNodePendingReasonAwaitingApproval
	if err := svc.ensureWorkflowGatePendingAsk(ctx, store, loading, node, nr, "确认可以上线"); err != nil {
		t.Fatalf("ensureWorkflowGatePendingAsk: %v", err)
	}
	if _, _, err := store.CommitWorkflowNodeTransition(ctx, loading, WorkflowNodeTransition{
		RunflowNode: nr, EventType: WorkflowEventHumanWaiting,
		EventPayload: map[string]any{"prompt": "确认可以上线", "node_name": node.Name},
	}); err != nil {
		t.Fatalf("park gate: %v", err)
	}
	parked, err := store.RunflowNodeByKey(ctx, run.ID, "verify", "", 0)
	if err != nil || parked.Status != RunflowNodePending || parked.PendingReason != RunflowNodePendingReasonAwaitingApproval {
		t.Fatalf("parked gate = %+v err=%v, want pending/awaiting_approval", parked, err)
	}
	asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{
		TaskID: taskID, Kind: PendingAskKindApproval, Source: PendingAskSourceWorkflowGate,
	})
	if err != nil {
		t.Fatalf("ListOpenPendingAsks: %v", err)
	}
	if len(asks) != 1 {
		t.Fatalf("open gate asks = %d, want exactly 1", len(asks))
	}
	assertNoActivityRows("after gate parks")

	// 2) 批准：真值是节点 success + human_approved 事件，待办收口。
	approved, changed, err := store.DecideWorkflowHumanGate(ctx, loading, parked, "approve", "", "user")
	if err != nil || !changed || approved.Status != RunflowNodeSuccess {
		t.Fatalf("DecideWorkflowHumanGate = %+v changed=%v err=%v, want success", approved, changed, err)
	}
	events, err := store.ListRunflowEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	if !hasRunflowEventType(events, WorkflowEventHumanApproved, parked.ID) {
		t.Fatalf("human_approved event missing: %+v", events)
	}
	assertNoActivityRows("after gate approval")

	// 3) worker_request 升级：真值是 router_events 事件行（幂等键 + 唤醒证据）。
	if _, err := svc.AppendWorkerRequestEvent(ctx, root.ID, taskID, run.ID, "",
		WorkerRequestPayload{
			WorkerSessionKey: "sess-worker", RequestedAction: "release",
			Reason: "需要主控批准",
		}); err != nil {
		t.Fatalf("AppendWorkerRequestEvent: %v", err)
	}
	routerEvents, err := NewRouterStore(store.db).ListEventsByTask(ctx, taskID)
	if err != nil {
		t.Fatalf("ListEventsByTask: %v", err)
	}
	var workerRequests int
	for _, event := range routerEvents {
		if event.Kind == RouterEventWorkerRequest {
			workerRequests++
		}
	}
	if workerRequests != 1 {
		t.Fatalf("worker_request events = %d in %+v, want 1", workerRequests, routerEvents)
	}
	assertNoActivityRows("after worker request")

	// 4) worktree 合并冲突：真值是 task_events 上的结构化冲突事件。
	if err := store.RecordMergeConflictEvent(ctx, taskID, "wt-r4", "main",
		[]string{"server/app.go"}, "CONFLICT (content)", WorktreeStateMerged); err != nil {
		t.Fatalf("RecordMergeConflictEvent: %v", err)
	}
	taskEvents, err := store.ListEvents(ctx, taskID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	found := false
	for _, event := range taskEvents {
		if event.Type == WorktreeMergeConflictEventType {
			found = true
		}
	}
	if !found {
		t.Fatalf("worktree_merge_conflict event missing: %+v", taskEvents)
	}
	assertNoActivityRows("after merge conflict")

	// 5) 普通节点转移：真值是节点状态 + runflow_events，没有活动影子。
	done, err := store.RunflowNodeByKey(ctx, run.ID, "verify", "", 0)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if _, _, err := store.CommitWorkflowNodeTransition(ctx, loading, WorkflowNodeTransition{
		RunflowNode: done, EventType: WorkflowEventNodeSucceeded, Route: "",
	}); err != nil {
		t.Fatalf("CommitWorkflowNodeTransition: %v", err)
	}
	assertNoActivityRows("after node transition")
}

func hasRunflowEventType(events []RunflowEvent, eventType, nodeRunID string) bool {
	for _, event := range events {
		if event.Type == eventType && event.RunflowNodeID == nodeRunID {
			return true
		}
	}
	return false
}

// 批准附言走任务对话留言：真值是 message_queue 的一行，task_activities 零行。
func TestHumanGateNoteQueuesTaskMessageWithoutActivityRow(t *testing.T) {
	ctx := context.Background()
	const taskID, runID = "wf-r4-note-task", "wf-r4-note-run"
	graph := WorkflowDefinition{Nodes: []WorkflowNode{
		{ID: "gate", Name: "上线确认", Kind: NodeKindHumanGate, Params: map[string]any{"prompt": "确认可以上线"}},
	}}
	store, svc, run, root := newWorkflowCommentFixture(t, taskID, runID, graph)
	node := graph.Nodes[0]

	loading, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("RunflowByID: %v", err)
	}
	nr := workflowTopLevelNode(loading, node)
	nr.PendingReason = RunflowNodePendingReasonAwaitingApproval
	if err := svc.ensureWorkflowGatePendingAsk(ctx, store, loading, node, nr, "确认可以上线"); err != nil {
		t.Fatalf("ensureWorkflowGatePendingAsk: %v", err)
	}
	if _, _, err := store.CommitWorkflowNodeTransition(ctx, loading, WorkflowNodeTransition{
		RunflowNode: nr, EventType: WorkflowEventHumanWaiting,
		EventPayload: map[string]any{"prompt": "确认可以上线", "node_name": node.Name},
	}); err != nil {
		t.Fatalf("park gate: %v", err)
	}

	updated, err := svc.ResolveWorkflowHumanGateAs(ctx, root.ID, taskID, "gate", "approve", "cmt-note", "先修一下登录页", "user")
	if err != nil || updated.Status != RunflowNodeSuccess {
		t.Fatalf("ResolveWorkflowHumanGateAs = %+v err=%v, want success", updated, err)
	}
	messages, err := store.MessageQueue().ListPendingForTarget(ctx, MessageTarget{
		TaskID: taskID, Kind: MessageTargetRouter,
	})
	if err != nil {
		t.Fatalf("ListPendingForTarget: %v", err)
	}
	if len(messages) != 1 || messages[0].Body != "先修一下登录页" {
		t.Fatalf("queued messages = %+v, want the note body", messages)
	}
	rows, err := NewActivityStore(store.db).ListIncludingHidden(ctx, taskID)
	if err != nil {
		t.Fatalf("ListIncludingHidden: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("task_activities rows = %+v, want 0", rows)
	}
}
