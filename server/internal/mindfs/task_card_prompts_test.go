package mindfs

import (
	"context"
	"testing"
	"time"
)

// 卡片派生字段的判据：
//   - router_ask 只认仍开着的 Router 提问待办（pending_asks，source=router）；
//   - worker 透传 ask 的真值源也是 pending_asks（source=session），不进 router_ask；
//   - latest_attention 从任务 last_error 与 runflow 失败事件派生，不再读活动流。
func TestTaskStoreCardPromptsSeparateRouterAskFromWorkerAsk(t *testing.T) {
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	ctx := context.Background()
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

	for _, id := range []string{"task-router", "task-worker"} {
		if _, err := store.CreateTask(ctx,
			Task{ID: id, RootID: root.ID, Name: id, Status: StatusPending},
			TaskEvent{ID: id + "-created", TaskID: id, Type: "created"}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	// G-WTQ 后任务行不再存 aux 徽标旗 —— 提问的真值源全部是 pending_asks：
	// Router 派发的是 source=router，worker 透传的是 source=session。
	pendingAskStore := NewPendingAskStore(store.db)
	if _, err := pendingAskStore.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-worker", TaskID: "task-worker", RootID: root.ID,
		Source: PendingAskSourceSession, SessionKey: "session-1", ToolCallID: "tool-1",
		Kind: PendingAskKindQuestion,
		Questions: []PendingAskQuestion{{
			ID: "q1", Question: "会话问题", AllowFreeText: true,
		}},
	}); err != nil {
		t.Fatalf("CreatePendingAsk(worker): %v", err)
	}
	// Router 自己派发的两轮提问：后一条是当前问题，最早时间仍从第一条算。
	if _, err := pendingAskStore.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-router-old", TaskID: "task-router", RootID: root.ID,
		Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		Questions: []PendingAskQuestion{{ID: "q_0", Question: "旧问题", AllowFreeText: true}},
		CreatedAt: base,
	}); err != nil {
		t.Fatalf("CreatePendingAsk(router-old): %v", err)
	}
	if _, err := pendingAskStore.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "ask-router-new", TaskID: "task-router", RootID: root.ID,
		Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		Questions: []PendingAskQuestion{{ID: "q_0", Question: "新问题", AllowFreeText: true}},
		CreatedAt: base.Add(time.Second),
	}); err != nil {
		t.Fatalf("CreatePendingAsk(router-new): %v", err)
	}

	// 活动流已退役：提醒的真值是任务 last_error 与 runflow 失败事件。
	routerTaskRow, err := store.GetTask(ctx, "task-router")
	if err != nil {
		t.Fatalf("GetTask(router): %v", err)
	}
	routerTaskRow.LastError = "收尾核对失败：证据不足"
	if err := store.UpdateTask(ctx, routerTaskRow); err != nil {
		t.Fatalf("UpdateTask(router): %v", err)
	}
	run := &Runflow{ID: "run-worker", TaskID: "task-worker",
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent}}}}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflow: %v", err)
	}
	if _, err := store.AppendRunflowEvent(ctx, RunflowEvent{
		RunID: "run-worker", Type: WorkflowEventNodeFailed, NodeID: "execute",
		Payload: map[string]any{"error": "工作树合并冲突"}, CreatedAt: base,
	}); err != nil {
		t.Fatalf("AppendRunflowEvent: %v", err)
	}

	tasks, err := store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	byID := map[string]Task{}
	for _, task := range tasks {
		byID[task.ID] = task
	}

	routerTask := byID["task-router"]
	if routerTask.RouterAsk == nil {
		t.Fatal("router-dispatched ask did not produce router_ask")
	}
	if routerTask.RouterAsk.Count != 2 || routerTask.RouterAsk.Question != "新问题" {
		t.Fatalf("router_ask = %+v, want count 2 with the newest question", routerTask.RouterAsk)
	}
	since, parseErr := time.Parse(time.RFC3339Nano, routerTask.RouterAsk.Since)
	if parseErr != nil || !since.Equal(base) {
		t.Fatalf("router_ask.since = %q, want %q", routerTask.RouterAsk.Since, base.Format(time.RFC3339Nano))
	}
	if routerTask.LatestAttention == nil || routerTask.LatestAttention.Body != "收尾核对失败：证据不足" ||
		routerTask.LatestAttention.Severity != "warning" {
		t.Fatalf("latest_attention = %+v, want the task last_error at warning severity", routerTask.LatestAttention)
	}

	workerTask := byID["task-worker"]
	if workerTask.RouterAsk != nil {
		t.Fatalf("session worker ask leaked into router_ask: %+v", workerTask.RouterAsk)
	}
	workerAsks, err := pendingAskStore.ListPendingAsks(ctx, PendingAskFilter{RootID: root.ID, TaskID: "task-worker"})
	if err != nil {
		t.Fatalf("ListPendingAsks(worker): %v", err)
	}
	if len(workerAsks) != 1 || workerAsks[0].Source != PendingAskSourceSession {
		t.Fatalf("worker ask must ride on pending_asks (source=session): %+v", workerAsks)
	}
	if workerTask.LatestAttention == nil || workerTask.LatestAttention.Body != "工作树合并冲突" {
		t.Fatalf("latest_attention = %+v, want the runflow failure reason", workerTask.LatestAttention)
	}

	// GetTask 与列表必须给出同一份派生值。
	got, err := store.GetTask(ctx, "task-router")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.RouterAsk == nil || got.RouterAsk.Count != 2 || got.LatestAttention == nil ||
		got.LatestAttention.Body != "收尾核对失败：证据不足" {
		t.Fatalf("GetTask derived fields = %+v / %+v", got.RouterAsk, got.LatestAttention)
	}
}

// 诊断类提醒不写卡片，但活动行本身必须原样保留 class，供详情页折叠展示。
func TestActivityStoreRoundTripsAttentionClass(t *testing.T) {
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	ctx := context.Background()
	if _, err := store.CreateTask(ctx,
		Task{ID: "task-class", RootID: root.ID, Name: "class"},
		TaskEvent{ID: "task-class-created", TaskID: "task-class", Type: "created"}); err != nil {
		t.Fatalf("create task: %v", err)
	}
	acts := NewActivityStore(store.db)
	row := &TaskActivity{
		ID: "att-class", TaskID: "task-class", RootID: root.ID, Type: ActivityTypeAttention,
		Role: "system", Status: ActivityStatusCompleted, Class: ActivityClassDiagnostic,
		Body: "补做轮失败", CreatedAt: time.Now().UTC(),
	}
	if _, err := acts.InsertOrIgnore(ctx, row); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, err := acts.Get(ctx, "att-class")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Class != ActivityClassDiagnostic {
		t.Fatalf("class = %q, want %q", got.Class, ActivityClassDiagnostic)
	}
	// ListActivities 是任务详情页读活动流的那条路径，必须同样带回 class。
	listed, err := store.ListActivities(ctx, "task-class")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != 1 || listed[0].Class != ActivityClassDiagnostic {
		t.Fatalf("listed = %+v, want one row with class %q", listed, ActivityClassDiagnostic)
	}
}

// 已回答/收口的 Router 提问卡不再算角标：状态不是 waiting_user 就不显示。
func TestTaskStoreCardPromptsDropAnsweredRouterAsk(t *testing.T) {
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	ctx := context.Background()
	if _, err := store.CreateTask(ctx,
		Task{ID: "task-1", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "task-1-created", TaskID: "task-1", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := NewPendingAskStore(store.db).CreatePendingAsk(ctx, PendingAskCreate{
		ID: "answered", TaskID: "task-1", RootID: root.ID,
		Source: PendingAskSourceRouter, Kind: PendingAskKindQuestion,
		Questions: []PendingAskQuestion{{ID: "q_0", Question: "已答问题", AllowFreeText: true}},
	}); err != nil {
		t.Fatalf("CreatePendingAsk: %v", err)
	}
	if _, err := NewPendingAskStore(store.db).EndOpenRouterQuestionAsksForTask(
		ctx, "task-1", "keep-other", "已回答"); err != nil {
		t.Fatalf("EndOpenRouterQuestionAsksForTask: %v", err)
	}
	tasks, err := store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].RouterAsk != nil {
		t.Fatalf("router_ask = %+v, want nil after the question is answered", tasks[0].RouterAsk)
	}
}

// 工作流 human_gate 的等待审批必须让看板卡片知道「这张卡在等你动手」。
// 真值是 pending_asks 里仍开放的 workflow_gate 待办：决议后收口，卡片派生字段
// 当场消失。router_ask 只认 type=question，所以审批需要单独的派生字段。
func TestTaskStorePendingApprovalCoversHumanGate(t *testing.T) {
	svc, root := newTestService(t, nil)
	store, err := svc.taskStore(root.ID)
	if err != nil {
		t.Fatalf("task store: %v", err)
	}
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"task-gate", "task-plain"} {
		if _, err := store.CreateTask(ctx,
			Task{ID: id, RootID: root.ID, Name: id, Status: StatusPending},
			TaskEvent{ID: id + "-created", TaskID: id, Type: "created"}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
	}
	pendingAskStore := NewPendingAskStore(store.db)
	if _, err := pendingAskStore.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "wf-gate-ask", TaskID: "task-gate", RootID: root.ID, RunflowID: "run-gate", NodeID: "publish",
		Source: PendingAskSourceWorkflowGate, Kind: PendingAskKindApproval,
		ActionKind:   PendingAskActionWorkflowGate,
		ActionTarget: map[string]any{"node_id": "publish"},
		ActionPayload: map[string]any{
			"node_id": "publish", "node_name": "发布", "prompt": "是否发布到 fn？",
		},
		ActionSummary: "等待你确认：是否发布到 fn？", ActionReason: "是否发布到 fn？",
		UserID: publishTestUser, DecisionID: "wf-gate:nr-publish", CreatedAt: base,
	}); err != nil {
		t.Fatalf("CreatePendingAsk(gate): %v", err)
	}
	// 已决议的待办不应再进派生字段。
	if _, err := pendingAskStore.CreatePendingAsk(ctx, PendingAskCreate{
		ID: "wf-gate-ask-old", TaskID: "task-gate", RootID: root.ID,
		RunflowID: "run-gate-old", NodeID: "publish-old",
		Source: PendingAskSourceWorkflowGate, Kind: PendingAskKindApproval,
		ActionKind:    PendingAskActionWorkflowGate,
		ActionSummary: "已决定", UserID: publishTestUser, CreatedAt: base.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("CreatePendingAsk(old gate): %v", err)
	}
	if _, err := pendingAskStore.DecideApproval(ctx, "wf-gate-ask-old", PendingAskDecisionInput{
		Decision: PendingAskDecisionReject, ActorRole: PendingAskActorUser,
	}); err != nil {
		t.Fatalf("DecideApproval(old gate): %v", err)
	}

	tasks, err := store.ListTasks(ctx, ListTasksOptions{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	byID := map[string]Task{}
	for _, task := range tasks {
		byID[task.ID] = task
	}

	gateTask := byID["task-gate"]
	if gateTask.PendingApproval == nil {
		t.Fatal("open workflow gate ask did not produce pending_approval")
	}
	if gateTask.PendingApproval.Kind != "gate" || gateTask.PendingApproval.ActivityID != "wf-gate-ask" {
		t.Fatalf("pending_approval = %+v, want kind gate keyed by the pending ask id", gateTask.PendingApproval)
	}
	if gateTask.PendingApproval.NodeName != "发布" {
		t.Fatalf("pending_approval.node_name = %q, want 发布", gateTask.PendingApproval.NodeName)
	}
	if byID["task-plain"].PendingApproval != nil {
		t.Fatalf("plain task got pending_approval: %+v", byID["task-plain"].PendingApproval)
	}

	got, err := store.GetTask(ctx, "task-gate")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.PendingApproval == nil || got.PendingApproval.ActivityID != "wf-gate-ask" {
		t.Fatalf("GetTask pending_approval = %+v", got.PendingApproval)
	}
}
