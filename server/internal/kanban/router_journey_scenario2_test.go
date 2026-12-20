package kanban

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// gatedJourneyNodeRunner 在 gate 节点首次执行前插入可控闸门：测试用它制造
// 「上游节点在跑、下游节点尚未触发」的执行中窗口，验证 Router 能在 Run 未结算
// 时改图并让执行带着新图继续。release 幂等，失败路径的 cleanup 也能放行。
type gatedJourneyNodeRunner struct {
	inner     *journeyNodeRunner
	gateNode  string
	release   chan struct{}
	releaseOnce sync.Once
	blocked   chan struct{}
	blockOnce sync.Once
}

func newGatedJourneyNodeRunner(gateNode string) *gatedJourneyNodeRunner {
	return &gatedJourneyNodeRunner{
		inner:    newJourneyNodeRunner(),
		gateNode: gateNode,
		release:  make(chan struct{}),
		blocked:  make(chan struct{}),
	}
}

func (r *gatedJourneyNodeRunner) unblock() { r.releaseOnce.Do(func() { close(r.release) }) }

func (r *gatedJourneyNodeRunner) waitBlocked(t *testing.T) {
	t.Helper()
	select {
	case <-r.blocked:
	case <-time.After(8 * time.Second):
		t.Fatalf("gate node %s never reached execution", r.gateNode)
	}
}

func (r *gatedJourneyNodeRunner) EnsureWorkflowNodeSession(ctx context.Context, exec WorkflowNodeExecution) (string, error) {
	return r.inner.EnsureWorkflowNodeSession(ctx, exec)
}

func (r *gatedJourneyNodeRunner) RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	if exec.Node.ID == r.gateNode && len(r.inner.execsFor(exec.Node.ID)) == 0 {
		r.blockOnce.Do(func() { close(r.blocked) })
		select {
		case <-r.release:
		case <-time.After(30 * time.Second):
			return WorkflowNodeResult{}, errors.New("journey gate release timeout")
		}
	}
	return r.inner.RunWorkflowNode(ctx, exec)
}

// TestRouterJourneyScenario2MidExecutionReplanAndContinue 覆盖 S12 场景 2：
// Run 执行中发现原工作安排不合适（调查仍在跑、fix 尚未触发），Router 用
// router_edit_runflow 对当前 Run 快照动态改图（改 prompt、加验证节点与边），
// 改图立即生效且无需用户确认；放行后执行带着新图继续，三节点真实成功并结算，
// Router 读取 runflow 证据完成真实任务级验收。
func TestRouterJourneyScenario2MidExecutionReplanAndContinue(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t, RouterModeCoordinate)
	f.router.Close() // 停自动巡检拍；事件消费由测试显式驱动。
	waitForCondition(t, func() bool { return !f.router.coordinateLoopActive() })

	runner := newGatedJourneyNodeRunner("investigate")
	t.Cleanup(runner.unblock)
	f.svc.SetWorkflowNodeRunner(runner)

	newFixPrompt := "排查配置漂移，修正部署配置并验证服务恢复"
	verifyPrompt := "独立验证服务已恢复且无回归"
	agent := &journeyRouterAgent{steps: [][]journeyRouterCall{
		{
			{Tool: "router_start_runflow", Args: journeyPlanArgs()},
		},
		{
			{Tool: "router_inspect_runflow", Args: map[string]any{"view": "evidence"}},
			{Tool: "router_edit_runflow", Args: map[string]any{
				"reason": "确认这是配置漂移而非代码缺陷，原修复安排不合适：改为修配置并追加独立验证节点",
				"operations": []any{
					map[string]any{"op": "update_fields", "node_id": "fix", "fields": map[string]any{"prompt": newFixPrompt}},
					map[string]any{"op": "add_node", "node": map[string]any{
						"id": "verify", "name": "独立验证", "kind": NodeKindAgent,
						"params": map[string]any{"prompt": verifyPrompt, "writes_workspace": false},
					}},
					map[string]any{"op": "add_edge", "edge": map[string]any{"from": "fix", "to": "verify"}},
				},
			}},
		},
		{
			{Tool: "router_complete_task", Args: map[string]any{
				"summary": "配置漂移已修复并通过独立验证，任务完成验收。",
				"reason":  "调查、配置修复与独立验证三节点均真实成功，runflow 证据显示验证通过。",
			}},
		},
	}}
	f.svc.SetRouterAgent(agent)

	userAct, _, err := f.activity.CreateUserActivity(ctx, "task-1",
		"登录偶尔失败，请调查根因并修好。", CommentWorkflowChoiceEmpty, nil)
	journeyRequireNoErr(t, err, "CreateUserActivity(comment 1)")
	if userAct == nil || strings.TrimSpace(userAct.ID) == "" {
		t.Fatal("user activity was not persisted")
	}

	first := journeyWaitDecision(t, f, 1)
	if len(first.Actions) != 1 || first.Actions[0].Kind != RouterActionRunWorkflow {
		t.Fatalf("turn 0 actions = %+v, want one start_runflow", first.Actions)
	}

	// 执行确实进入 investigate（被闸门扣住），fix 尚未触发——这是「执行中」窗口。
	runner.waitBlocked(t)
	run, err := f.store.WorkflowRunForTask(ctx, "task-1")
	journeyRequireNoErr(t, err, "WorkflowRunForTask(mid-run)")
	if rows := journeyNodeRunsByNode(t, f, run.ID, "fix"); len(rows) != 0 {
		t.Fatalf("fix node triggered before gate release: %+v", rows)
	}
	investigateRows := journeyNodeRunsByNode(t, f, run.ID, "investigate")
	if len(investigateRows) != 1 ||
		(investigateRows[0].Status != NodeRunRunning && investigateRows[0].Status != NodeRunQueued) {
		t.Fatalf("investigate mid-run rows = %+v, want one queued/running row", investigateRows)
	}

	// 执行中用户补充关键事实；Router 应据此重排当前 Run，而不是推回用户或等结算。
	if _, _, err := f.activity.CreateUserActivity(ctx, "task-1",
		"等等，我刚确认这是运维配置问题，不是代码缺陷，原来的修复思路不适用。",
		CommentWorkflowChoiceEmpty, nil); err != nil {
		journeyRequireNoErr(t, err, "CreateUserActivity(comment 2)")
	}

	second := journeyWaitDecision(t, f, 2)
	if len(second.Actions) != 1 || second.Actions[0].Kind != RouterActionPatchRun {
		t.Fatalf("turn 1 actions = %+v, want one patch_run", second.Actions)
	}
	patchAction := second.Actions[0]
	if patchAction.RunID != run.ID || patchAction.Patch == nil || len(patchAction.Patch.Operations) != 3 {
		t.Fatalf("patch action = run %q patch %+v, want current run %s with 3 ops",
			patchAction.RunID, patchAction.Patch, run.ID)
	}
	baseRevision, convErr := strconv.Atoi(strings.TrimSpace(patchAction.Patch.BaseRevision))
	journeyRequireNoErr(t, convErr, "parse base_revision")

	// 改图立即生效：Run 快照长出 verify 节点与 fix→verify 边，fix prompt 被替换，
	// revision 前进；此时执行仍被闸门扣住，证明改图发生在 Run 未结算时。
	patched, err := f.store.WorkflowRunByID(ctx, run.ID)
	journeyRequireNoErr(t, err, "WorkflowRunByID(patched)")
	if patched.Revision <= baseRevision {
		t.Fatalf("run revision = %d, want > base %d", patched.Revision, baseRevision)
	}
	var fixPatched, hasVerify bool
	for _, node := range patched.Graph.Nodes {
		if node.ID == "fix" {
			if got, _ := node.Params["prompt"].(string); got != newFixPrompt {
				t.Fatalf("patched fix prompt = %q, want %q", got, newFixPrompt)
			}
			fixPatched = true
		}
		if node.ID == "verify" {
			if got, _ := node.Params["prompt"].(string); got != verifyPrompt {
				t.Fatalf("added verify prompt = %q, want %q", got, verifyPrompt)
			}
			hasVerify = true
		}
	}
	if !fixPatched || !hasVerify || len(patched.Graph.Nodes) != 3 {
		t.Fatalf("patched graph = %+v, want investigate/fix/verify", patched.Graph.Nodes)
	}
	hasEdge := false
	for _, edge := range patched.Graph.Edges {
		if edge.From == "fix" && edge.To == "verify" {
			hasEdge = true
		}
	}
	if !hasEdge {
		t.Fatalf("patched graph missing fix→verify edge: %+v", patched.Graph.Edges)
	}

	// 改图必须留下用户可见的诊断记录，而不是只活在决策动作里。
	all, err := NewActivityStore(f.store.db).List(ctx, "task-1")
	journeyRequireNoErr(t, err, "List activities")
	var patchNote string
	for _, act := range all {
		if strings.Contains(act.Body, "已直接修改运行中的 workflow") {
			patchNote = act.Body
		}
	}
	if patchNote == "" {
		t.Fatalf("no patch diagnostic note among %d activities", len(all))
	}

	// 放行闸门：执行必须带着改后的图继续，而不是按旧图跑完或停摆。
	runner.unblock()
	runFinal, nodeRows := journeyWaitInitialRun(t, f, 3)
	if runFinal.ID != run.ID {
		t.Fatalf("continued run = %s, want patched run %s", runFinal.ID, run.ID)
	}
	if len(runFinal.Graph.Nodes) != 3 {
		t.Fatalf("run graph after settle = %d nodes, want 3", len(runFinal.Graph.Nodes))
	}
	successCount := 0
	for _, row := range nodeRows {
		if row.Status == NodeRunSuccess {
			successCount++
		}
	}
	if successCount != 3 {
		t.Fatalf("node rows = %+v, want 3 success", nodeRows)
	}

	// 节点真实执行记录：按改后依赖顺序 investigate → fix(新 prompt) → verify，各持会话。
	execs := runner.inner.snapshot()
	if len(execs) != 3 {
		t.Fatalf("runner executions = %d (%+v), want 3", len(execs), execs)
	}
	if execs[0].NodeID != "investigate" || execs[1].NodeID != "fix" || execs[2].NodeID != "verify" {
		t.Fatalf("execution order = %s -> %s -> %s, want investigate -> fix -> verify",
			execs[0].NodeID, execs[1].NodeID, execs[2].NodeID)
	}
	if !strings.Contains(execs[1].Prompt, "配置漂移") {
		t.Fatalf("fix executed with stale prompt %q, want patched prompt", execs[1].Prompt)
	}
	if !strings.Contains(execs[2].Prompt, "独立验证") {
		t.Fatalf("verify prompt not carried to execution: %q", execs[2].Prompt)
	}
	for _, exec := range execs {
		if strings.TrimSpace(exec.SessionKey) == "" {
			t.Fatalf("execution %s has no session: %+v", exec.NodeID, exec)
		}
	}

	// 结算后 Router 读证据收尾：真实事件驱动第 3 回合，任务落到成功投影与完成记录。
	events := journeyEvents(t, f)
	if got := journeyEventCount(events, RouterEventRunSettled, RouterEventPending); got != 1 {
		t.Fatalf("pending run_settled events = %d, want 1", got)
	}
	res, err := f.router.ConsumeRouterEvents(ctx, time.Now().UTC())
	journeyRequireNoErr(t, err, "ConsumeRouterEvents")
	if res.Enqueued != 1 {
		t.Fatalf("ConsumeRouterEvents enqueued=%d skipped=%d, want 1/0", res.Enqueued, res.Skipped)
	}
	third := journeyWaitDecision(t, f, 3)
	if len(third.Actions) != 1 || third.Actions[0].Kind != RouterActionComplete {
		t.Fatalf("turn 2 actions = %+v, want one complete_task", third.Actions)
	}
	if journeyToolCalled(agent, "router_ask_user") {
		t.Fatal("Router asked the user instead of re-organizing the run mid-flight")
	}
	journeyAssertNoToolErrors(t, agent)
	inspectReplan := agent.resultsFor(1, "router_inspect_runflow")
	if len(inspectReplan) != 1 {
		t.Fatalf("router_inspect_runflow calls in turn 1 = %d, want 1", len(inspectReplan))
	}
	for _, want := range []string{"investigate", "fix"} {
		if !strings.Contains(inspectReplan[0].Output, want) {
			t.Fatalf("mid-run inspect output missing %q: %s", want, inspectReplan[0].Output)
		}
	}

	task := journeyTask(t, f)
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %s, want %s", task.Status, StatusSuccess)
	}
	if task.WorkflowRunID != run.ID {
		t.Fatalf("task workflow_run_id = %q, want %q", task.WorkflowRunID, run.ID)
	}
	completion, report := journeyCompletionReport(t, f)
	if completion.Status != CompletionStatusCompleted || completion.DecisionID != third.ID || completion.RunID != run.ID {
		t.Fatalf("completion = %+v, want completed decision=%s run=%s", completion, third.ID, run.ID)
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
	t.Logf("scenario2 evidence: user=%s run=%s baseRevision=%d patchedRevision=%d decisions=%s,%s,%s reportItems=%d",
		userAct.ID, run.ID, baseRevision, patched.Revision, first.ID, second.ID, third.ID, len(report.Items))
}