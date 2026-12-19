package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestRouterJourneyScenario1VagueTaskInvestigatedThenCompleted 覆盖 S12 场景 1：
// Router 只收到模糊任务，先读 workflow 目录调查，再自行拆成两节点临时图运行；
// 节点真实执行并结算后，Router 读取 runflow 证据，完成真实任务级验收并收尾。
func TestRouterJourneyScenario1VagueTaskInvestigatedThenCompleted(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeCoordinate)
	f.router.Close() // 停自动巡检拍；事件消费由测试显式驱动，避免 30s 定时抖动。

	runner := newJourneyNodeRunner()
	f.svc.SetWorkflowNodeRunner(runner)
	agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
		{
			{Tool: "router_inspect_workflow", Args: map[string]any{}},
			{Tool: "router_start_runflow", Args: journeyPlanArgs()},
		},
		{
			{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_complete_task", Args: map[string]any{
				"summary": "已完成调查与修复：定位登录偶发失败根因，修复节点验证通过并完成验收。",
				"reason":  "两个节点均真实成功，runflow 证据显示修复输出已通过验证。",
			}},
		},
	}}
	f.svc.SetRouterAgent(agent)

	// 用户只给现象，不拆节点、不指定 workflow；后续路由均由 Router 决定。
	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1",
		"登录偶尔失败，我不确定原因。请先自行判断问题范围，必要时拆成多个节点处理并最终修好。",
		CommentWorkflowChoiceEmpty, nil)
	journeyRequireNoErr(t, err, "CreateUserActivity")
	if userAct == nil || strings.TrimSpace(userAct.ID) == "" {
		t.Fatal("user activity was not persisted")
	}

	first := journeyWaitDecision(t, f, 1)
	if len(first.Actions) != 1 {
		t.Fatalf("turn 0 actions = %+v, want one start_runflow write action", first.Actions)
	}
	if first.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("turn 0 action[0] = %s (%+v), want %s", first.Actions[0].Kind, first.Actions[0], RouterActionRunWorkflow)
	}
	if first.Actions[0].Graph == nil || len(first.Actions[0].Graph.Nodes) != 2 || len(first.Actions[0].Graph.Edges) != 1 {
		t.Fatalf("inline graph action = %+v, want 2 nodes and 1 edge", first.Actions[0].Graph)
	}

	// 首轮节点必须由真实 workflow runtime 执行完成；settleWorkflowReply 写出 run_settled。
	run, nodeRows := journeyWaitInitialRun(t, f, 2)
	if run.TaskID != "task-1" || run.TriggeredBy != WorkflowTriggeredByUser {
		t.Fatalf("run = task:%s trigger:%s, want task-1 triggered_by_user", run.TaskID, run.TriggeredBy)
	}
	if len(run.Graph.Nodes) != 2 || len(run.Graph.Edges) != 1 {
		t.Fatalf("run graph = %d nodes/%d edges, want 2/1", len(run.Graph.Nodes), len(run.Graph.Edges))
	}
	for _, row := range nodeRows {
		if row.Status != NodeRunSuccess || strings.TrimSpace(row.SessionKey) == "" {
			t.Fatalf("node run %s status=%s session=%q, want success with session", row.ID, row.Status, row.SessionKey)
		}
	}

	// 读工具结果必须真实返回目录与 runflow 证据，而不是脚本硬编码字符串。
	inspectCatalog := agent.resultsFor(0, "router_inspect_workflow")
	if len(inspectCatalog) != 1 || !strings.Contains(inspectCatalog[0].Output, "workflow-debug") {
		t.Fatalf("router_inspect_workflow output = %+v, want directory listing with workflow-debug", inspectCatalog)
	}

	// 真实服务消费事件，驱动第 2 个 Router 回合；禁止用 ask_user 把拆解推回用户。
	events := journeyEvents(t, f)
	if got := journeyEventCount(events, RouterEventRunSettled, RouterEventPending); got != 1 {
		t.Fatalf("pending run_settled events = %d, want 1", got)
	}
	res, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents")
	if res.Enqueued != 1 {
		t.Fatalf("ConsumeRouterEvents enqueued=%d skipped=%d, want 1/0", res.Enqueued, res.Skipped)
	}
	second := journeyWaitDecision(t, f, 2)
	if len(second.Actions) != 1 || second.Actions[0].Kind != RouterActionComplete {
		t.Fatalf("turn 1 actions = %+v, want one complete_task", second.Actions)
	}
	if journeyToolCalled(agent, "router_ask_user") {
		t.Fatal("Router unexpectedly asked the user instead of investigating and decomposing")
	}
	journeyAssertNoToolErrors(t, agent)
	inspectRun := agent.resultsFor(1, "router_inspect_runflow")
	if len(inspectRun) != 1 {
		t.Fatalf("router_inspect_runflow calls = %d, want 1", len(inspectRun))
	}
	for _, want := range []string{"investigate", "fix", `"status":"success"`, `"attempt":1`, "fix 完成"} {
		if !strings.Contains(inspectRun[0].Output, want) {
			t.Fatalf("router_inspect_runflow output missing %q: %s", want, inspectRun[0].Output)
		}
	}

	// 节点真实执行记录：两节点各一次、按边顺序、各自持有独立会话。
	execs := runner.snapshot()
	if len(execs) != 2 {
		t.Fatalf("runner executions = %d (%+v), want 2", len(execs), execs)
	}
	if execs[0].NodeID != "investigate" || execs[1].NodeID != "fix" {
		t.Fatalf("execution order = %s -> %s, want investigate -> fix", execs[0].NodeID, execs[1].NodeID)
	}
	if !strings.Contains(execs[0].Prompt, "根因") || !strings.Contains(execs[1].Prompt, "修复") {
		t.Fatalf("node prompts not carried to execution: %q / %q", execs[0].Prompt, execs[1].Prompt)
	}
	if execs[0].SessionKey == execs[1].SessionKey {
		t.Fatalf("per-node sessions collided: %q", execs[0].SessionKey)
	}
	for _, row := range nodeRows {
		var matched bool
		for _, exec := range execs {
			if exec.NodeID == row.NodeID && exec.SessionKey == row.SessionKey && exec.NodeRunID == row.ID {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("node row %s (%s) has no matching runner execution", row.ID, row.NodeID)
		}
		if out, _ := row.Output["summary"].(string); !strings.Contains(out, row.NodeID) {
			t.Fatalf("node %s output summary = %q", row.NodeID, out)
		}
	}

	// 任务收尾必须落到真实投影、完成记录、结果摘要与事件状态，不只看动作。
	task := journeyTask(t, f)
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %s, want %s", task.Status, StatusSuccess)
	}
	if !strings.Contains(task.ResultSummary, "完成验收") {
		t.Fatalf("task result_summary = %q, want completion summary", task.ResultSummary)
	}
	if task.WorkflowRunID != run.ID {
		t.Fatalf("task workflow_run_id = %q, want %q", task.WorkflowRunID, run.ID)
	}
	completion, report := journeyCompletionReport(t, f)
	if completion.Status != CompletionStatusCompleted || completion.DecisionID != second.ID || completion.RunID != run.ID {
		t.Fatalf("completion = %+v, want completed decision=%s run=%s", completion, second.ID, run.ID)
	}
	if !report.Passed || report.RunID != run.ID || len(report.Items) == 0 {
		t.Fatalf("completion report = %+v, want passed report for run %s", report, run.ID)
	}
	after := journeyEvents(t, f)
	settled := false
	for _, ev := range after {
		if ev.Kind == RouterEventRunSettled {
			settled = ev.Status == RouterEventDone
		}
	}
	if !settled {
		t.Fatalf("run_settled event not completed after Router turn: %+v", after)
	}
	t.Logf("scenario1 evidence: user=%s run=%s decisions=%s,%s completion=%s sessionKeys=%s/%s reportItems=%d",
		userAct.ID, run.ID, first.ID, second.ID, completion.DecisionID,
		execs[0].SessionKey, execs[1].SessionKey, len(report.Items))
}
