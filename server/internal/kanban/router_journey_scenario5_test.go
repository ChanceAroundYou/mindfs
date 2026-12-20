package kanban

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// setStepsAt 在脚本化 Router 的第 N 个全局回合格进工具调用序列。Runflow 另存的
// 新 Workflow id 由批准时的目录生成、事前不可知，场景 5 在用户批准后才追加
// task-2 的脚本步；必须在触发对应回合之前写入。
func (a *journeyRouterAgent) setStepsAt(turn int, calls []journeyRouterCall) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(a.steps) <= turn {
		a.steps = append(a.steps, nil)
	}
	a.steps[turn] = calls
}

func journey5WaitDecision(t *testing.T, f *routeFixture, taskID string, want int) *RouterDecision {
	t.Helper()
	var got *RouterDecision
	journeyWait(t, 5*time.Second, func() bool {
		rows, err := NewRouterStore(f.store.db).ListDecisions(context.Background(), taskID, 100, time.Time{})
		if err != nil || len(rows) < want {
			return false
		}
		// ListDecisions 是倒序；翻成时间顺序，索引对应第 N 个 Router 回合。
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
			rows[i], rows[j] = rows[j], rows[i]
		}
		got = rows[want-1]
		return got.Status != RouterDecisionApplying
	}, fmt.Sprintf("decision #%d of %s terminal", want, taskID))
	if got.Status != RouterDecisionApplied {
		t.Fatalf("decision #%d of %s status=%s err=%q actions=%+v", want, taskID, got.Status, got.Error, got.Actions)
	}
	waitRouterLaneIdle(t, f.router, taskID, true)
	return got
}

// journey5WaitRunSettled 等指定任务的 run 全部节点成功且真实结算写出 pending 的
// run_settled 事件。
func journey5WaitRunSettled(t *testing.T, f *routeFixture, taskID string, wantNodes int) (*WorkflowRun, []NodeRun) {
	t.Helper()
	var runID string
	journeyWait(t, 8*time.Second, func() bool {
		runs, err := f.store.ListWorkflowRunsForTask(context.Background(), taskID)
		if err != nil || len(runs) == 0 {
			return false
		}
		runID = runs[0].ID
		rows, err := f.store.ListWorkflowNodeRuns(context.Background(), runID)
		if err != nil || len(rows) < wantNodes {
			return false
		}
		for _, row := range rows {
			if row.Status != NodeRunSuccess {
				return false
			}
		}
		events, err := f.svc.ListRouterEventsForTask(context.Background(), f.rootID, taskID)
		if err != nil {
			return false
		}
		return journeyEventCount(events, RouterEventRunSettled, RouterEventPending) >= 1
	}, fmt.Sprintf("run of %s settled with %d success nodes", taskID, wantNodes))
	run, err := f.store.WorkflowRunByID(context.Background(), runID)
	if err != nil {
		t.Fatalf("WorkflowRunByID(%s): %v", runID, err)
	}
	rows, err := f.store.ListWorkflowNodeRuns(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListWorkflowNodeRuns(%s): %v", runID, err)
	}
	return run, rows
}

// TestRouterJourneyScenario5WorkflowAbstractionReuseInNewTask 覆盖 S12 场景 5：
// task-1 的执行过程真实跑完并验收（已验证的执行过程），Router 发起「把 Runflow
// 另存为 Workflow」，卡在用户手里；用户在 CLI/UI 决议入口批准后目录里长出一个
// **新 id** 的 Workflow（模板不带上次的会话/worktree 绑定）。随后一个全新任务
// task-2 直接按 workflow_id 复用这个 Workflow：run、node run、节点会话全部是
// 新资源，不继承 task-1 的任何执行资源，任务同样验收成功。
func TestRouterJourneyScenario5WorkflowAbstractionReuseInNewTask(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeCoordinate)
	f.router.Close() // 停自动巡检拍；事件消费由测试显式驱动。
	waitForCondition(t, func() bool { return !f.router.coordinateLoopActive() })

	runner := newJourneyNodeRunner()
	f.svc.SetWorkflowNodeRunner(runner)

	const saveName = "登录修复流程"
	agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
		{
			{Tool: "router_start_runflow", Args: journeyPlanArgs()},
		},
		{
			// 结算事件回合：发起另存（Router 只能发起），再完成任务级验收。
			{Tool: "router_request_save_workflow_from_runflow", Args: map[string]any{"name": saveName}},
			{Tool: "router_complete_task", Args: map[string]any{
				"summary": "登录偶发失败已定位并修复，验收通过。",
				"reason":  "调查与修复两节点均真实成功，runflow 证据完整。",
			}},
		},
	}}
	f.svc.SetRouterAgent(agent)

	// ── 阶段一：task-1 真实执行并验收，构成「已验证的执行过程」。 ──
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1",
		"登录偶尔失败，请调查根因并修好。", CommentWorkflowChoiceEmpty, nil); err != nil {
		journeyRequireNoErr(t, err, "CreateUserActivity(task-1)")
	}
	first := journeyWaitDecision(t, f, 1)
	if len(first.Actions) != 1 || first.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("turn 0 actions = %+v, want one start_runflow", first.Actions)
	}
	run1, _ := journeyWaitInitialRun(t, f, 2)
	nodeRows1, err := f.store.ListWorkflowNodeRuns(ctx, run1.ID)
	journeyRequireNoErr(t, err, "ListWorkflowNodeRuns(run1)")

	events := journeyEvents(t, f)
	if got := journeyEventCount(events, RouterEventRunSettled, RouterEventPending); got != 1 {
		t.Fatalf("pending run_settled events = %d, want 1", got)
	}
	consumed, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents(settled)")
	if consumed.Enqueued != 1 {
		t.Fatalf("ConsumeRouterEvents enqueued=%d skipped=%d, want 1/0", consumed.Enqueued, consumed.Skipped)
	}
	second := journeyWaitDecision(t, f, 2)
	if len(second.Actions) != 2 ||
		second.Actions[0].Kind != RouterActionRequestWorkflowSave ||
		second.Actions[1].Kind != RouterActionComplete {
		t.Fatalf("turn 1 actions = %+v, want request_save + complete", second.Actions)
	}
	journeyAssertNoToolErrors(t, agent)

	task1 := journeyTask(t, f)
	if task1.Status != StatusSuccess {
		t.Fatalf("task-1 status = %s, want %s", task1.Status, StatusSuccess)
	}

	// 另存请求只落一张待批准卡，钉住这一版 runflow；Router 侧没有任何批准动作。
	all, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	journeyRequireNoErr(t, err, "List activities")
	var card *TaskActivity
	publishCount := 0
	for _, act := range all {
		if act.Type == ActivityTypeWorkflowPublish {
			publishCount++
			c := *act
			card = &c
		}
	}
	if publishCount != 1 || card == nil {
		t.Fatalf("workflow publish cards = %d, want exactly 1", publishCount)
	}
	if card.Status != ActivityStatusWaitingUser {
		t.Fatalf("publish card status = %s, want %s", card.Status, ActivityStatusWaitingUser)
	}
	var pinned workflowPublishCard
	if err := json.Unmarshal([]byte(card.PayloadJSON), &pinned); err != nil {
		t.Fatalf("unmarshal publish card: %v", err)
	}
	if pinned.Request.SourceRunID != run1.ID ||
		pinned.Request.SourceRunRevision != run1.Revision ||
		pinned.Request.SourceGraphHash != WorkflowGraphHash(run1.Graph) {
		t.Fatalf("card pins run %s rev %d hash %s, want %s rev %d hash %s",
			pinned.Request.SourceRunID, pinned.Request.SourceRunRevision, pinned.Request.SourceGraphHash,
			run1.ID, run1.Revision, WorkflowGraphHash(run1.Graph))
	}
	// 目录里此刻还没有这个 Workflow：批准前 nothing written。
	if exists, err := f.workflows.WorkflowExists(ctx, run1.ID); err != nil || exists {
		t.Fatalf("WorkflowExists(%s) = %v, %v; want false before approval", run1.ID, exists, err)
	}

	// ── 阶段二：用户在 CLI/UI 决议入口批准（不是 Router 工具）。 ──
	approved, err := f.svc.ResolveWorkflowPublish(ctx, f.rootID, "task-1", card.ID, "approve", "")
	journeyRequireNoErr(t, err, "ResolveWorkflowPublish(approve)")
	if approved.Status != ActivityStatusCompleted {
		t.Fatalf("approved card status = %s, want %s", approved.Status, ActivityStatusCompleted)
	}
	var approvedCard workflowPublishCard
	if err := json.Unmarshal([]byte(approved.PayloadJSON), &approvedCard); err != nil {
		t.Fatalf("unmarshal approved card: %v", err)
	}
	savedID := strings.TrimSpace(approvedCard.Request.SavedWorkflowID)
	if savedID == "" {
		t.Fatal("approval did not record saved_workflow_id")
	}
	if savedID == run1.ID || savedID == "workflow-debug" || savedID == "workflow-feature" {
		t.Fatalf("saved workflow id %q must be a brand-new id, not source run or fixture entries", savedID)
	}

	// 批准的模板：保留已验证的执行图（节点与 prompt），但不带任何上次执行资源。
	saved, err := f.workflows.GetWorkflow(ctx, savedID)
	journeyRequireNoErr(t, err, "GetWorkflow(saved)")
	if len(saved.Graph.Nodes) != 2 {
		t.Fatalf("saved graph nodes = %d, want 2: %+v", len(saved.Graph.Nodes), saved.Graph.Nodes)
	}
	forbidden := []string{"session_binding", "session_id", "session_key",
		"worktree_id", "worktree_path", "worktree_branch", "integration_branch"}
	seen := map[string]string{}
	for _, node := range saved.Graph.Nodes {
		for _, key := range forbidden {
			if _, ok := node.Params[key]; ok {
				t.Fatalf("saved node %s carries runtime binding %q from last execution", node.ID, key)
			}
		}
		if prompt, _ := node.Params["prompt"].(string); prompt != "" {
			seen[node.ID] = prompt
		}
	}
	for _, want := range []string{
		"调查登录偶发失败的范围与根因，给出可验证的修复目标",
		"依据调查结果修复问题并验证边界分支",
	} {
		found := false
		for _, prompt := range seen {
			if prompt == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("saved template lost verified prompt %q: %+v", want, seen)
		}
	}
	meta, err := f.workflows.GetMeta(ctx, savedID)
	journeyRequireNoErr(t, err, "GetMeta(saved)")
	if meta == nil || meta.SourceRunID != run1.ID {
		t.Fatalf("saved meta source run = %+v, want traceability to %s", meta, run1.ID)
	}

	// ── 阶段三：全新任务 task-2 复用该 Workflow，执行资源全部新开。 ──
	if _, err := f.store.CreateTask(ctx,
		Task{ID: "task-2", RootID: f.rootID, Status: StatusPending},
		TaskEvent{ID: "task-2-event", TaskID: "task-2", Type: "created"}); err != nil {
		journeyRequireNoErr(t, err, "CreateTask(task-2)")
	}
	t.Cleanup(func() { waitRouterLaneIdle(t, f.router, "task-2", false) })

	runner2 := newJourneyNodeRunner()
	f.svc.SetWorkflowNodeRunner(runner2)
	agent.setStepsAt(2, []journeyRouterCall{
		{Tool: "router_start_runflow", Args: map[string]any{
			"workflow_id": savedID,
			"reason":      "复用已验证并批准入库的登录修复流程",
		}},
	})
	agent.setStepsAt(3, []journeyRouterCall{
		{Tool: "router_complete_task", Args: map[string]any{
			"summary": "同类登录失败已按已验证流程修复并验收。",
			"reason":  "复用 Workflow 的两节点均真实成功，证据完整。",
		}},
	})

	if _, _, err := f.activity.CreateUserActivity(ctx, "task-2",
		"登录又出现同类失败，按已验证的流程再修一次。", CommentWorkflowChoiceEmpty, nil); err != nil {
		journeyRequireNoErr(t, err, "CreateUserActivity(task-2)")
	}
	third := journey5WaitDecision(t, f, "task-2", 1)
	if len(third.Actions) != 1 || third.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("task-2 turn 0 actions = %+v, want one start_runflow", third.Actions)
	}
	if third.Actions[0].WorkflowID != savedID {
		t.Fatalf("task-2 runflow workflow_id = %q, want saved %q", third.Actions[0].WorkflowID, savedID)
	}

	run2, _ := journey5WaitRunSettled(t, f, "task-2", 2)
	nodeRows2, err := f.store.ListWorkflowNodeRuns(ctx, run2.ID)
	journeyRequireNoErr(t, err, "ListWorkflowNodeRuns(run2)")
	if run2.ID == run1.ID || run2.TaskID != "task-2" || run2.WorkflowID != savedID {
		t.Fatalf("run2 = %s task %s workflow %s, want new run for task-2 on %s",
			run2.ID, run2.TaskID, run2.WorkflowID, savedID)
	}
	if strings.TrimSpace(run2.SessionKey) != "" {
		t.Fatalf("run2 inherited a shared session key %q from last execution", run2.SessionKey)
	}

	// 不继承：run id、node run id、节点会话都与 task-1 那一次无关。
	task1Sessions := map[string]bool{}
	for _, exec := range runner.snapshot() {
		if strings.TrimSpace(exec.SessionKey) != "" {
			task1Sessions[exec.SessionKey] = true
		}
	}
	run1NodeRunIDs := map[string]bool{}
	for _, row := range nodeRows1 {
		run1NodeRunIDs[row.ID] = true
	}
	for _, row := range nodeRows2 {
		if run1NodeRunIDs[row.ID] {
			t.Fatalf("task-2 node run %s reuses a task-1 node run row", row.ID)
		}
		if row.WorktreeID != "" || row.WorktreePath != "" {
			t.Fatalf("task-2 node run %s inherited worktree %q/%q", row.ID, row.WorktreeID, row.WorktreePath)
		}
		if key := strings.TrimSpace(row.SessionKey); key != "" && task1Sessions[key] {
			t.Fatalf("task-2 node run %s reuses task-1 session %q", row.ID, key)
		}
	}

	execs2 := runner2.snapshot()
	if len(execs2) != 2 {
		t.Fatalf("task-2 runner executions = %d (%+v), want 2", len(execs2), execs2)
	}
	if execs2[0].NodeID != "investigate" || execs2[1].NodeID != "fix" {
		t.Fatalf("task-2 execution order = %s -> %s, want investigate -> fix", execs2[0].NodeID, execs2[1].NodeID)
	}
	for _, exec := range execs2 {
		// 会话在节点执行前已由 EnsureWorkflowNodeSession 分配：全新任务里它必须
		// 按 task-2 自己的 run 新开，而不是 task-1 那一次留下的任何会话。
		if prefilled := strings.TrimSpace(exec.PrefilledKey); prefilled != "" && task1Sessions[prefilled] {
			t.Fatalf("task-2 node %s pre-bound to task-1 session %q", exec.NodeID, prefilled)
		}
		if task1Sessions[exec.SessionKey] {
			t.Fatalf("task-2 node %s executed on task-1 session %q", exec.NodeID, exec.SessionKey)
		}
		if strings.TrimSpace(exec.SessionKey) == "" {
			t.Fatalf("task-2 node %s has no session: %+v", exec.NodeID, exec)
		}
	}
	if !strings.Contains(execs2[0].Prompt, "调查登录偶发失败") || !strings.Contains(execs2[1].Prompt, "依据调查结果修复") {
		t.Fatalf("task-2 did not execute the verified template prompts: %+v", execs2)
	}

	// 结算后 Router 读证据收尾：task-2 也走到成功投影与完成记录。
	events2, err := f.svc.ListRouterEventsForTask(ctx, f.rootID, "task-2")
	journeyRequireNoErr(t, err, "ListRouterEventsForTask(task-2)")
	if got := journeyEventCount(events2, RouterEventRunSettled, RouterEventPending); got != 1 {
		t.Fatalf("pending run_settled events for task-2 = %d, want 1", got)
	}
	consumed2, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents(task-2 settled)")
	if consumed2.Enqueued != 1 {
		t.Fatalf("ConsumeRouterEvents(task-2) enqueued=%d skipped=%d, want 1/0", consumed2.Enqueued, consumed2.Skipped)
	}
	fourth := journey5WaitDecision(t, f, "task-2", 2)
	if len(fourth.Actions) != 1 || fourth.Actions[0].Kind != RouterActionComplete {
		t.Fatalf("task-2 turn 1 actions = %+v, want one complete_task", fourth.Actions)
	}
	journeyAssertNoToolErrors(t, agent)

	task2, err := f.store.GetTask(ctx, "task-2")
	journeyRequireNoErr(t, err, "GetTask(task-2)")
	if task2.Status != StatusSuccess {
		t.Fatalf("task-2 status = %s, want %s", task2.Status, StatusSuccess)
	}
	if task2.WorkflowRunID != run2.ID {
		t.Fatalf("task-2 workflow_run_id = %q, want %q", task2.WorkflowRunID, run2.ID)
	}
	completion, found, err := f.store.GetTaskCompletion(ctx, "task-2")
	journeyRequireNoErr(t, err, "GetTaskCompletion(task-2)")
	if !found || completion.Status != CompletionStatusCompleted || completion.RunID != run2.ID {
		t.Fatalf("task-2 completion = %+v found=%v, want completed run=%s", completion, found, run2.ID)
	}
	var report CompletionReport
	if err := json.Unmarshal([]byte(completion.ReportJSON), &report); err != nil {
		t.Fatalf("unmarshal task-2 completion report: %v", err)
	}
	if !report.Passed || report.RunID != run2.ID || len(report.Items) == 0 {
		t.Fatalf("task-2 completion report = %+v, want passed report for run %s", report, run2.ID)
	}

	t.Logf("scenario5 evidence: run1=%s saved=%s run2=%s task1Sessions=%d task2Execs=%d reportItems=%d",
		run1.ID, savedID, run2.ID, len(task1Sessions), len(execs2), len(report.Items))
}
