package kanban

import (
	"context"
	"testing"
	"time"
)

// 卡片派生字段的判据：
//   - router_ask 只认仍开着的 Router 提问待办（pending_asks，source=router）；
//   - worker 透传 ask 的真值源也是 pending_asks（source=session），不进 router_ask；
//   - latest_attention 取最新一条非 hidden 的 attention，severity 原样透传。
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

	activities := []*TaskActivity{
		// 提醒：隐藏行不参与，最新可见行决定卡片内容。
		{ID: "att-old", TaskID: "task-router", RootID: root.ID, Type: ActivityTypeAttention,
			Role: "system", Status: ActivityStatusCompleted, Severity: ActivitySeverityWarning,
			Body: "旧提醒", CreatedAt: base},
		{ID: "att-new", TaskID: "task-router", RootID: root.ID, Type: ActivityTypeAttention,
			Role: "system", Status: ActivityStatusCompleted, Severity: ActivitySeverityError,
			Body: "最新提醒", CreatedAt: base.Add(2 * time.Second)},
		{ID: "att-hidden", TaskID: "task-router", RootID: root.ID, Type: ActivityTypeAttention,
			Role: "system", Status: ActivityStatusCompleted, Severity: ActivitySeverityError,
			Body: "隐藏提醒", Hidden: true, CreatedAt: base.Add(3 * time.Second)},
		// 诊断行即使更晚、severity 更高也不出卡片：卡片只承载需要用户动作的提醒。
		{ID: "att-diagnostic", TaskID: "task-router", RootID: root.ID, Type: ActivityTypeAttention,
			Role: "system", Status: ActivityStatusCompleted, Severity: ActivitySeverityError,
			Class: ActivityClassDiagnostic, Body: "诊断提醒", CreatedAt: base.Add(4 * time.Second)},
		// 存量提醒没有 severity。
		{ID: "att-legacy", TaskID: "task-worker", RootID: root.ID, Type: ActivityTypeAttention,
			Role: "system", Status: ActivityStatusCompleted, Body: "存量提醒", CreatedAt: base},
	}
	acts := NewActivityStore(store.db)
	for _, activity := range activities {
		if err := acts.Insert(ctx, activity); err != nil {
			t.Fatalf("Insert(%s): %v", activity.ID, err)
		}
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
	if routerTask.LatestAttention == nil || routerTask.LatestAttention.Body != "最新提醒" ||
		routerTask.LatestAttention.Severity != ActivitySeverityError {
		t.Fatalf("latest_attention = %+v, want the newest visible error notice", routerTask.LatestAttention)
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
	if workerTask.LatestAttention == nil || workerTask.LatestAttention.Severity != "" {
		t.Fatalf("latest_attention = %+v, want a legacy row with empty severity", workerTask.LatestAttention)
	}

	// GetTask 与列表必须给出同一份派生值。
	got, err := store.GetTask(ctx, "task-router")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.RouterAsk == nil || got.RouterAsk.Count != 2 || got.LatestAttention == nil ||
		got.LatestAttention.Body != "最新提醒" {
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

// 工作流 human_gate 的等待审批卡与 Router 提问卡一样，必须让看板卡片知道
// 「这张卡在等你动手」。router_ask 的口径刻意只认 type=question；审批卡是
// type=human_gate，需要单独的派生字段，否则看板上只有翻进详情才看得见审批。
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
	acts := NewActivityStore(store.db)
	gate := &TaskActivity{
		ID: "wf-gate", TaskID: "task-gate", RootID: root.ID, Type: ActivityTypeHumanGate,
		Role: "system", Status: ActivityStatusWaitingUser, Body: "等待你确认：是否发布到 fn？",
		PayloadJSON: `{"graph_node_id":"publish","node_name":"发布","prompt":"是否发布到 fn？"}`,
		CreatedAt:   base,
	}
	if err := acts.Insert(ctx, gate); err != nil {
		t.Fatalf("Insert gate: %v", err)
	}
	// 已决定的审批不应再进派生字段。
	decided := &TaskActivity{
		ID: "wf-gate-old", TaskID: "task-gate", RootID: root.ID, Type: ActivityTypeHumanGate,
		Role: "system", Status: ActivityStatusCompleted, Body: "已决定", CreatedAt: base.Add(-time.Minute),
	}
	if err := acts.Insert(ctx, decided); err != nil {
		t.Fatalf("Insert decided gate: %v", err)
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
		t.Fatal("waiting human_gate did not produce pending_approval")
	}
	if gateTask.PendingApproval.Kind != "gate" || gateTask.PendingApproval.ActivityID != "wf-gate" {
		t.Fatalf("pending_approval = %+v, want kind gate activity wf-gate", gateTask.PendingApproval)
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
	if got.PendingApproval == nil || got.PendingApproval.ActivityID != "wf-gate" {
		t.Fatalf("GetTask pending_approval = %+v", got.PendingApproval)
	}
}
