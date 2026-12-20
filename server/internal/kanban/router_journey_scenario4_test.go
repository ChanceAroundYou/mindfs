package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestRouterJourneyScenario4ReopenCompletedNodeReusesSession 覆盖 S12 场景 4：
// 首轮节点成功后任务完成；用户恢复任务并报告修复节点有缺陷，Router 收到留言后
// 显式 reopen 原节点；节点 attempt 复用原会话修复并重新结算，Router 再读证据验收。
// 同时按计划第 3 节检查「不创建 RunflowNode，不创建 attempt」这一 invariants。
func TestRouterJourneyScenario4ReopenCompletedNodeReusesSession(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeCoordinate)
	f.router.Close()

	runner := newJourneyNodeRunner()
	runner.defectFirstFix = true
	f.svc.SetWorkflowNodeRunner(runner)
	agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
		{
			{Tool: "router_inspect_workflow", Args: map[string]any{}},
			{Tool: "router_start_runflow", Args: journeyPlanArgs()},
		},
		{
			{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_complete_task", Args: map[string]any{
				"summary": "初版修复完成并通过首轮验收。",
				"reason":  "两个节点成功，修复节点首版输出验证通过。",
			}},
		},
		{
			{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_resume_node", Args: map[string]any{
				"node_id":      "fix",
				"reopen":       true,
				"session_mode": RouterSessionModeContinue,
				"reason":       "用户反馈修复节点存在边界缺陷，重新打开原节点复用会话修复",
			}},
		},
		{
			{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_complete_task", Args: map[string]any{
				"summary": "已重新打开 fix 节点并复用原会话修复，二次验收通过。",
				"reason":  "runflow 证据显示修复节点已更新为边界分支修复完成且 verified=true。",
			}},
		},
	}}
	f.svc.SetRouterAgent(agent)

	// 首轮：与场景 1 相同，走真实用户留言 → Router 建图 → 节点执行 → Router 验收。
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1",
		"登录偶发失败，请调查根因后修复并完成验收。", CommentWorkflowChoiceEmpty, nil)
	journeyRequireNoErr(t, err, "initial CreateUserActivity")
	first := journeyWaitDecision(t, f, 1)
	if len(first.Actions) != 1 || first.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("initial actions = %+v, want start_runflow", first.Actions)
	}
	run, _ := journeyWaitInitialRun(t, f, 2)
	if res, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC()); err != nil || res.Enqueued != 1 {
		t.Fatalf("initial ConsumeRouterEvents = %+v err=%v, want enqueued 1", res, err)
	}
	second := journeyWaitDecision(t, f, 2)
	if len(second.Actions) != 1 || second.Actions[0].Kind != RouterActionComplete {
		t.Fatalf("initial complete actions = %+v, want complete_task", second.Actions)
	}
	initialTask := journeyTask(t, f)
	if initialTask.Status != StatusSuccess {
		t.Fatalf("initial task status = %s, want success", initialTask.Status)
	}
	initialCompletion, initialReport := journeyCompletionReport(t, f)
	if initialCompletion.DecisionID != second.ID || !initialReport.Passed {
		t.Fatalf("initial completion = %+v report=%+v, want decision %s passed", initialCompletion, initialReport, second.ID)
	}

	initialFixRows := journeyRunflowNodesByNode(t, f, run.ID, "fix")
	if len(initialFixRows) != 1 || initialFixRows[0].Status != RunflowNodeSuccess {
		t.Fatalf("initial fix node rows = %+v, want one success row", initialFixRows)
	}
	originalFix := initialFixRows[0]
	originalKey := strings.TrimSpace(originalFix.SessionKey)
	if originalKey == "" {
		t.Fatal("initial fix node has empty session key")
	}
	initialFixExecs := runner.execsFor("fix")
	if len(initialFixExecs) != 1 || initialFixExecs[0].SessionKey != originalKey || !initialFixExecs[0].Defective {
		t.Fatalf("initial fix execution = %+v, want defective run on session %s", initialFixExecs, originalKey)
	}

	// 已结束任务必须先由用户恢复，再发缺陷反馈触发 Router 重新打开节点。
	_, err = f.svc.Reopen(ctx, MoveInput{RootID: f.rootID, TaskID: "task-1"})
	journeyRequireNoErr(t, err, "Reopen task")
	if got := journeyTask(t, f); got.Status != StatusWaitingUser {
		t.Fatalf("reopened task status = %s, want waiting_user", got.Status)
	}
	_, _, err = f.activity.CreateUserActivity(ctx, "task-1",
		"上一个修复节点的结果有缺陷：边界条件下仍然失败。请重新打开原节点，复用原会话修复并重新验收。",
		CommentWorkflowChoiceEmpty, nil)
	journeyRequireNoErr(t, err, "defect follow-up CreateUserActivity")

	third := journeyWaitDecision(t, f, 3)
	if len(third.Actions) != 1 {
		t.Fatalf("reopen-turn actions = %+v, want one resume_node action", third.Actions)
	}
	reopenAction := third.Actions[0]
	if reopenAction.Kind != RouterActionRetryNode || !reopenAction.Reopen ||
		reopenAction.RunflowNodeID != originalFix.ID || reopenAction.SessionMode != RouterSessionModeContinue {
		t.Fatalf("reopen action = %+v, want retry_node reopen=true continue on %s", reopenAction, originalFix.ID)
	}

	// 等真实 workflow runtime 执行 reopen 后的节点尝试并完成结算。
	var fixRows []RunflowNode
	journeyWait(t, 8*time.Second, func() bool {
		rows := journeyRunflowNodesByNode(t, f, run.ID, "fix")
		fixRows = rows
		if len(rows) == 0 {
			return false
		}
		latest := rows[len(rows)-1]
		return len(runner.execsFor("fix")) == 2 && latest.Status == RunflowNodeSuccess && journeyTask(t, f).Status == StatusWaitingUser
	}, "reopened fix node rerun success and task waiting_user")
	journeyWaitRunIdle(t, f)

	fixRows = journeyRunflowNodesByNode(t, f, run.ID, "fix")
	rerunFix := fixRows[len(fixRows)-1]
	fixExecs := runner.execsFor("fix")
	if len(fixExecs) != 2 {
		t.Fatalf("fix executions = %d (%+v), want 2", len(fixExecs), fixExecs)
	}
	rerunExec := fixExecs[1]
	if rerunExec.SessionKey != originalKey || rerunExec.PrefilledKey != originalKey {
		t.Fatalf("session reuse failed: initial=%q rerun=%q prefilled=%q", originalKey, rerunExec.SessionKey, rerunExec.PrefilledKey)
	}
	if rerunExec.Defective || !strings.Contains(rerunExec.OutputSummary, "修复完成") {
		t.Fatalf("rerun output = %q defective=%v, want repaired result", rerunExec.OutputSummary, rerunExec.Defective)
	}
	if got := journeyRunflowNodesByNode(t, f, run.ID, "investigate"); len(got) != 1 {
		t.Fatalf("reopen reset downstream/upstream investigate rows = %d, want 1", len(got))
	}
	if got := runner.execsFor("investigate"); len(got) != 1 {
		t.Fatalf("reopen reran investigate executions = %d, want 1", len(got))
	}

	// 计划第 3 节明确：重新打开成功节点「不创建 RunflowNode，不创建 attempt」。
	// 检查存储行与实际执行的身份一致，且不增加尝试。
	if len(fixRows) != 1 || fixRows[0].Attempt != 1 {
		t.Errorf("PLAN_GAP: section 3 says reopening a completed node must not create RunflowNode/attempt, but fix has %d RunflowNode rows with attempts %v (original=%s, rerun=%s attempt=%d)",
			len(fixRows), journeyAttempts(fixRows), originalFix.ID, rerunFix.ID, rerunFix.Attempt)
	}
	if rerunFix.ID != originalFix.ID {
		t.Errorf("PLAN_GAP: reopen produced a different RunflowNode ID: original=%s rerun=%s", originalFix.ID, rerunFix.ID)
	}

	// 观察同 Run 第二次终态结算：记录 run_settled/turn_settled 事件事实。
	beforeTurnSettle := journeyEvents(t, f)
	t.Logf("post-rerun events before node turn settle: run_settled=%d turn_settled=%d",
		journeyEventCount(beforeTurnSettle, RouterEventRunSettled, ""),
		journeyEventCount(beforeTurnSettle, RouterEventTurnSettled, ""))
	if pending := journeyEventCount(beforeTurnSettle, RouterEventRunSettled, RouterEventPending); pending > 0 {
		t.Fatalf("unexpected new pending run_settled for same run after reopen: %d", pending)
	}

	// 生产里节点会话结束时由 API EndSessionTurn 调用 SettleSessionTurn；这里用
	// 同一个真实服务入口模拟节点会话回合结算，驱动 Router 再次验收。
	settled, err := f.svc.SettleSessionTurn(ctx, f.rootID, TurnSettledInput{
		SessionKey: originalKey,
		TurnID:     "journey-fix-rerun-turn-2",
		Excerpt:    rerunExec.OutputSummary,
		ToolCalls:  1,
	})
	journeyRequireNoErr(t, err, "SettleSessionTurn for reopened fix node")
	if !settled {
		t.Fatal("SettleSessionTurn inserted=false, want new turn_settled event")
	}
	events := journeyEvents(t, f)
	if got := journeyEventCount(events, RouterEventTurnSettled, RouterEventPending); got != 1 {
		t.Fatalf("pending turn_settled events = %d, want 1", got)
	}
	res, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents after fix rerun")
	if res.Enqueued != 1 {
		t.Fatalf("ConsumeRouterEvents(enqueued=%d skipped=%d), want 1/0", res.Enqueued, res.Skipped)
	}
	fourth := journeyWaitDecision(t, f, 4)
	if len(fourth.Actions) != 1 || fourth.Actions[0].Kind != RouterActionComplete {
		t.Fatalf("post-repair acceptance actions = %+v, want complete_task", fourth.Actions)
	}
	journeyAssertNoToolErrors(t, agent)

	inspectAfter := agent.resultsFor(3, "router_inspect_runflow")
	if len(inspectAfter) != 1 || !strings.Contains(inspectAfter[0].Output, "修复完成：边界分支已修正") ||
		!strings.Contains(inspectAfter[0].Output, `"status":"success"`) ||
		!strings.Contains(inspectAfter[0].Output, `"node_id":"fix"`) || rerunExec.RunflowNodeID != originalFix.ID {
		t.Fatalf("post-repair inspect_runflow output = %+v, want repaired original node success evidence", inspectAfter)
	}
	if strings.Contains(inspectAfter[0].Output, "初版修复") {
		t.Fatalf("post-repair inspect_runflow still shows defective summary: %s", inspectAfter[0].Output)
	}

	task := journeyTask(t, f)
	if task.Status != StatusSuccess {
		t.Fatalf("final task status = %s, want success", task.Status)
	}
	if !strings.Contains(task.ResultSummary, "二次验收通过") {
		t.Fatalf("final result_summary = %q, want updated acceptance summary", task.ResultSummary)
	}
	completion, report := journeyCompletionReport(t, f)
	if completion.Status != CompletionStatusCompleted || completion.DecisionID != fourth.ID || completion.RunID != run.ID {
		t.Fatalf("final completion = %+v, want completed decision=%s run=%s", completion, fourth.ID, run.ID)
	}
	if !report.Passed || report.RunID != run.ID || len(report.Items) == 0 {
		t.Fatalf("final completion report = %+v, want passed", report)
	}
	if completion.DecisionID == initialCompletion.DecisionID {
		t.Fatalf("completion decision was not refreshed after repair: %s", completion.DecisionID)
	}
	finalEvents := journeyEvents(t, f)
	if got := journeyEventCount(finalEvents, RouterEventTurnSettled, RouterEventDone); got != 1 {
		t.Fatalf("done turn_settled events = %d, want 1", got)
	}
	t.Logf("scenario4 evidence: initialRun=%s initialCompletion=%s reopenedDecision=%s finalDecision=%s sameSession=%s originalRunflowNode=%s rerunRunflowNode=%s rerunAttempt=%d",
		run.ID, initialCompletion.DecisionID, third.ID, fourth.ID, originalKey, originalFix.ID, rerunFix.ID, rerunFix.Attempt)
}

func journeyAttempts(rows []RunflowNode) []int {
	out := make([]int, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Attempt)
	}
	return out
}
