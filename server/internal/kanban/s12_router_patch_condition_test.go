package kanban

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// S12 条件节点死角的修复回路（审计 §2.5）：条件求值失败是 Run 里的硬失败，
// 图断在那里。Router 用 router_edit_runflow 修条件节点后，driver 必须能继续
// 推进这轮 Run（条件节点从不冻结、重排到新 ExecutionGen），而不是把任务永远
// 留在 pending。已有测试钉住补丁的字段规则与冻结口径（runflow_edit_policy_*）
// 与 Router 动作面（router_run_patch_test）；本文件钉住端到端：坏条件失败 →
// Router 修图 → driver 续跑 → 整轮收敛 → Router 收口。
//
// 注意 update_fields 改不了 expression（字段集封闭），修条件必须用
// update_future_node 给完整节点 JSON。
func TestRouterPatchRepairsFailedConditionAndDriverContinues(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeCoordinate)
	f.router.Close()
	waitForCondition(t, func() bool { return !f.router.coordinateLoopActive() })

	runner := newJourneyNodeRunner()
	f.svc.SetWorkflowNodeRunner(runner)
	agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
		{{Tool: "router_start_runflow", Args: brokenConditionPlanArgs()}},
		{{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_edit_runflow", Args: map[string]any{
				"reason": "条件引用了不存在的字段，改为判定 investigate 的 verified 输出",
				"operations": []any{map[string]any{
					"op": "update_future_node",
					"node": map[string]any{
						"id": "gate", "name": "验证判定", "kind": NodeKindCondition,
						"params": map[string]any{
							"expression": "investigate.output.verified == true",
							"routes":     []any{"pass"},
						},
					},
				}},
			}}},
		{{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_complete_task", Args: map[string]any{"summary": "坏条件已修复，修码与验证按新条件走完"}}},
	}}
	f.svc.SetRouterAgent(agent)

	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1", "修码并验证登录偶发失败", CommentWorkflowChoiceEmpty, nil)
	journeyRequireNoErr(t, err, "CreateUserActivity")

	// 第 0 轮：Router 起 workflow，图里 gate 条件引用不存在的字段。
	first := journeyWaitDecision(t, f, 1)
	if len(first.Actions) != 1 || first.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("turn 0 actions = %+v, want one start_runflow", first.Actions)
	}

	// 坏条件落到硬失败：gate fail + node_failed 事件（不生成用户待办），任务回到
	// pending，run_failed 事件进入待消费。
	var runID string
	journeyWait(t, 8*time.Second, func() bool {
		run, err := f.store.RunflowForTask(ctx, "task-1")
		if err != nil || run == nil {
			return false
		}
		runID = run.ID
		rows := journeyRunflowNodesByNode(t, f, runID, "gate")
		return len(rows) == 1 && rows[0].Status == RunflowNodeFail
	}, "gate condition fails on missing field")

	gateRows := journeyRunflowNodesByNode(t, f, runID, "gate")
	if gateRows[0].Output["error"] == nil ||
		!strings.Contains(journeyString(gateRows[0].Output["error"]), "not found") {
		t.Fatalf("gate output error = %v, want the missing-field eval error", gateRows[0].Output["error"])
	}
	// Run 投影落到失败：任务头因运行时守卫停在 running，但这一轮 Run 已经
	// 没有可推进的节点 —— 这就是 §2.5 的死角形状，只能靠修图走出来。
	failedRun, err := f.store.RunflowByID(ctx, runID)
	journeyRequireNoErr(t, err, "RunflowByID(condition failure)")
	if projected := ProjectStatusFromRun(failedRun); projected != runflowStateFailed {
		t.Fatalf("run projection = %q after condition failure, want fail", projected)
	}
	diagnostic := findConditionDiagnostic(t, f)
	if diagnostic == nil {
		t.Fatal("condition failure left no node_failed event for the Router to repair from")
	}
	if diagnostic.NodeID != "gate" || diagnostic.RunflowNodeID == "" {
		t.Fatalf("node_failed correlation = %#v, want the gate node row", diagnostic)
	}
	// run_failed 事件随投影异步落账（gate 行先落，事件后到），等它进待消费。
	journeyWait(t, 5*time.Second, func() bool {
		return journeyEventCount(journeyEvents(t, f), RouterEventRunFailed, RouterEventPending) >= 1
	}, "run_failed event pending after condition failure")

	// Router 消费失败事件，第 1 轮修图。
	res, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents(after condition failure)")
	if res.Enqueued != 1 {
		t.Fatalf("events enqueued = %d (skipped=%d), want 1 run_failed", res.Enqueued, res.Skipped)
	}
	second := journeyWaitDecision(t, f, 2)
	if len(second.Actions) != 1 || second.Actions[0].Kind != RouterActionPatchRun {
		t.Fatalf("turn 1 actions = %+v, want one router_edit_runflow", second.Actions)
	}

	// 补丁落图：条件表达式换成可求值的，revision 前进。
	secondAction := second.Actions[0]
	baseRevision, convErr := strconv.Atoi(strings.TrimSpace(secondAction.Patch.BaseRevision))
	journeyRequireNoErr(t, convErr, "parse patch base revision")
	patched, err := f.store.RunflowByID(ctx, runID)
	journeyRequireNoErr(t, err, "RunflowByID(after patch)")
	if patched.Revision <= baseRevision {
		t.Fatalf("run revision = %d, want > base %d", patched.Revision, baseRevision)
	}
	gateNode := findGraphNode(patched.Graph, "gate")
	if gateNode == nil {
		t.Fatalf("gate node disappeared from patched graph: %+v", patched.Graph.Nodes)
	}
	expr, _ := gateNode.Params["expression"].(string)
	if !strings.Contains(expr, "investigate.output.verified") {
		t.Fatalf("patched gate expression = %q, want the repaired expression", expr)
	}

	// driver 续跑：gate 重新求值通过，fix 执行，整轮收敛（同一行重排到新
	// ExecutionGen，全部 success），run_settled 进入待消费。
	journeyWaitInitialRun(t, f, 3)
	for _, row := range journeyRunflowNodesByNode(t, f, runID, "gate") {
		if row.Status != RunflowNodeSuccess {
			t.Fatalf("gate rows after repair = %+v, want the re-queued row to succeed", row)
		}
	}
	fixExecs := runner.execsFor("fix")
	if len(fixExecs) != 1 {
		t.Fatalf("fix executions = %d, want exactly 1 after the condition passed: %+v", len(fixExecs), fixExecs)
	}

	// 第 2 轮：run_settled 送达，Router 收口。
	res, err = f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents(after repair)")
	if res.Enqueued != 1 || res.Skipped != 0 {
		t.Fatalf("events enqueued=%d skipped=%d, want 1/0 run_settled", res.Enqueued, res.Skipped)
	}
	third := journeyWaitDecision(t, f, 3)
	if len(third.Actions) != 1 || third.Actions[0].Kind != RouterActionComplete {
		t.Fatalf("turn 2 actions = %+v, want complete_task", third.Actions)
	}
	task := journeyTask(t, f)
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q after completion, want success", task.Status)
	}
	completion, report := journeyCompletionReport(t, f)
	if completion.Status != CompletionStatusCompleted || completion.DecisionID != third.ID || completion.RunID != runID {
		t.Fatalf("completion = %+v, want completed decision=%s run=%s", completion, third.ID, runID)
	}
	if !report.Passed || report.RunID != runID || len(report.Items) == 0 {
		t.Fatalf("completion report = %+v, want passed report for run %s", report, runID)
	}
	journeyAssertNoToolErrors(t, agent)
	t.Logf("scenario evidence: user=%s run=%s baseRevision=%d patchedRevision=%d decisions=%s,%s,%s",
		userAct.ID, runID, baseRevision, patched.Revision, first.ID, second.ID, third.ID)
}

// brokenConditionPlanArgs 是一张合法但跑不通的图：gate 条件引用 investigate
// 输出里不存在的字段 —— 求值必错，正是审计 §2.5 的死角形状。
func brokenConditionPlanArgs() map[string]any {
	return map[string]any{
		"reason": "先查清根因，再按验证结果决定修码",
		"graph": map[string]any{
			"nodes": []any{
				map[string]any{"id": "investigate", "name": "排查根因", "kind": NodeKindAgent,
					"params": map[string]any{
						"prompt":           "定位登录偶发失败的根因，输出 verified 结论",
						"writes_workspace": false,
					}},
				map[string]any{"id": "gate", "name": "验证判定", "kind": NodeKindCondition,
					"params": map[string]any{
						"expression": "investigate.output.missing_field >= 1",
						"routes":     []any{"pass"},
					}},
				map[string]any{"id": "fix", "name": "修码并验证", "kind": NodeKindAgent,
					"params": map[string]any{
						"prompt":           "按根因实施修复并跑验证",
						"writes_workspace": false,
					}},
			},
			"edges": []any{
				map[string]any{"from": "investigate", "to": "gate"},
				map[string]any{"from": "gate", "to": "fix", "route": "pass"},
			},
		},
	}
}

func findConditionDiagnostic(t *testing.T, f *routeFixture) *RunflowEvent {
	t.Helper()
	run, err := f.store.RunflowForTask(context.Background(), "task-1")
	if err != nil || run == nil {
		t.Fatalf("RunflowForTask: %v", err)
	}
	events, err := f.store.ListRunflowEvents(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("ListRunflowEvents: %v", err)
	}
	for i := range events {
		if events[i].Type != WorkflowEventNodeFailed {
			continue
		}
		if reason, _ := events[i].Payload["error"].(string); strings.Contains(reason, "not found") {
			return &events[i]
		}
	}
	return nil
}

func findGraphNode(graph WorkflowDefinition, nodeID string) *WorkflowNode {
	for i := range graph.Nodes {
		if graph.Nodes[i].ID == nodeID {
			return &graph.Nodes[i]
		}
	}
	return nil
}

func journeyString(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}
