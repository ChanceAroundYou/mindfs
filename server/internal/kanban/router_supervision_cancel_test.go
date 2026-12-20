package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 用户裁定「解禁 cancel」：监管不再只会重试与汇报，可以把卡死的节点、这一轮 Run、
// 或整个任务停下来。取消是最小够用原则 —— 能停一个节点就不要停整轮。

// 行为：on 模式下 cancel_node 停掉卡住的节点，节点行落 cancelled，任务不因此
// 被判终态（用户还要看到现场并决定下一步）。
func TestSupervisionCancelNodeCancelsRunningNode(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_cancel_node",
		args: map[string]any{"node_id": "agent-1", "reason": "卡死十分钟"},
	}}
	ev := f.runStalledEvent(t, "cancel-node-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	nr, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0, 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if nr.Status != RunflowNodeCancelled {
		t.Fatalf("node run status = %q, want cancelled", nr.Status)
	}
	decision, err := NewRouterStore(f.store.db).DecisionByTurn(context.Background(), "task-1", "cancel-node-turn")
	if err != nil {
		t.Fatalf("DecisionByTurn: %v", err)
	}
	if decision.Status != RouterDecisionApplied {
		t.Fatalf("decision status = %q, want applied (%s)", decision.Status, decision.Error)
	}
	task, err := f.store.GetTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if isTerminalStatus(task.Status) {
		t.Fatalf("task status = %q, cancelling one node must not terminalize the task", task.Status)
	}
}

// 行为：整轮收口统一为 router_stop_runflow：停掉这一轮并冻结 Run，任务落
// paused（可 resume），不是直接取消任务 —— 取消任务需要显式的 cancel_task。
func TestSupervisionPauseTaskStopsCurrentRun(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_stop_runflow",
		args: map[string]any{"reason": "节点卡死且没有可重试的路径"},
	}}
	ev := f.runStalledEvent(t, "cancel-run-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	run := f.runByID(t, "run-1")
	if run == nil {
		t.Fatal("run missing after pause_task")
	}
	if state := run.NodeStates["agent-1"]; state != RunflowNodeCancelled {
		t.Fatalf("run projection agent-1 = %q, want cancelled", state)
	}
	task, err := f.store.GetTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPaused {
		t.Fatalf("task status = %q, want paused after pause_task", task.Status)
	}
}

// pause_task 是整轮收口：停在 waiting_user 的普通节点也必须一起关掉，否则
// 校验按 OpenNodes 放行、执行却只取消 queued/running，任务会停在半取消状态。
// human_gate 的 waiting_user 不在此列 —— 审批只能由人批准或驳回（见
// TestSupervisionRefusesCancelRunWhileGateWaiting）。
func TestSupervisionPauseTaskClosesWaitingUserNode(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.saveStates(t, "run-1", map[string]string{"agent-1": RunflowNodeRunning, "agent-2": RunflowNodeWaitingUser})
	f.addRunflowNode(t, RunflowNode{
		ID: "nr-wait", RunID: "run-1", NodeID: "agent-2", Attempt: 1,
		Status: RunflowNodeWaitingUser, StartedAt: time.Now().Add(-time.Minute),
	})
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_stop_runflow",
		args: map[string]any{"reason": "整轮停止，等待中的节点也不再等待"},
	}}
	ev := f.runStalledEvent(t, "cancel-run-with-waiting")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	run := f.runByID(t, "run-1")
	if run == nil {
		t.Fatal("run missing after pause_task")
	}
	if state := run.NodeStates["agent-2"]; state != RunflowNodeCancelled {
		t.Fatalf("run projection agent-2 = %q, want cancelled", state)
	}
	nodes, err := f.store.ListRunflowNodes(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("ListRunflowNodes: %v", err)
	}
	for _, nr := range nodes {
		if nr.ID == "nr-wait" && nr.Status != RunflowNodeCancelled {
			t.Fatalf("waiting_user node run = %q, want cancelled", nr.Status)
		}
	}
}

// 行为：审批等待中的 gate 节点不允许被 cancel_node 收掉 —— 用户裁定「不自动取消
// 等待审批的节点」，审批只能由人批准或驳回。
func TestSupervisionRefusesCancelOfGateWaitingNode(t *testing.T) {
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode: RouterSupervisionOn,
		OpenNodes: []SupervisionNodeState{{
			NodeID: "gate-1", RunflowNodeID: "nr-gate", NodeKind: NodeKindHumanGate,
			Status: RunflowNodeWaitingUser,
		}},
	}}
	err := validateSupervisionActions(brief, []RouterAction{{
		Kind: RouterActionCancelNode, RunflowNodeID: "nr-gate", Reason: "不想等了",
	}}, RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}})
	if err == nil {
		t.Fatal("cancel_node on a gate waiting for approval must be refused")
	}
	if !strings.Contains(err.Error(), "approval") && !strings.Contains(err.Error(), "human_gate") {
		t.Fatalf("error = %v, want it to name the approval gate", err)
	}
}

// 行为：cancel_run 的保护边界必须与 cancel_node 一致 —— 实现只取消 queued/running
// 行，等待审批的节点不会被取消，所以只要 Run 里还有这种节点，cancel_run 就不可能
// 真正把 Run 冻结。此时必须拒绝，而不是先报「已取消本轮」再把 gate 留在原地。
func TestSupervisionRefusesCancelRunWhileGateWaiting(t *testing.T) {
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode: RouterSupervisionOn,
		OpenNodes: []SupervisionNodeState{
			{
				NodeID: "gate-1", RunflowNodeID: "nr-gate", NodeKind: NodeKindHumanGate,
				Status: RunflowNodeWaitingUser,
			},
			{
				NodeID: "agent-1", RunflowNodeID: "nr-agent", NodeKind: NodeKindAgent,
				Status: RunflowNodeRunning,
			},
		},
	}}
	err := validateSupervisionActions(brief, []RouterAction{{
		Kind: RouterActionCancelRun, Reason: "这一轮卡死了",
	}}, RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}})
	if err == nil {
		t.Fatal("cancel_run with a node waiting for approval must be refused")
	}
	if !strings.Contains(err.Error(), "approval") {
		t.Fatalf("error = %v, want it to name the approval gate", err)
	}
}

// 行为（2026-12-17 重设计裁决）：取消不再排他 —— cancel 与 resume_run / 其它
// 写入动作同轮合法，校验只保留目标解析与审批保护边界。
func TestSupervisionCancelCombinedWithOtherWritesIsAllowed(t *testing.T) {
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode: RouterSupervisionOn,
		OpenNodes: []SupervisionNodeState{{
			NodeID: "agent-1", RunflowNodeID: "nr-1", NodeKind: NodeKindAgent, Status: RunflowNodeRunning,
		}},
	}}
	actions := []RouterAction{
		{Kind: RouterActionCancelNode, RunflowNodeID: "nr-1", Reason: "卡死", Seq: 0},
		{Kind: RouterActionResumeRun, Reason: "再推一把", Seq: 1},
	}
	if err := validateSupervisionActions(brief, actions, RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}}); err != nil {
		t.Fatalf("cancel_node combined with resume_run must be allowed now: %v", err)
	}
}

// 行为：终态任务拒绝 cancel_task —— 已经收尾的任务不需要取消，取消动作也不该
// 成为改写终态的旁路。
func TestSupervisionCancelTaskOnTerminalTaskIsRefused(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.setTaskStatus(t, "task-1", StatusSuccess)
	if err := f.svc.CancelTaskForRouter(context.Background(), f.root.ID, "task-1", "不跑了"); err == nil {
		t.Fatal("cancel_task on a success task must be refused")
	}
	task, err := f.store.GetTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusSuccess {
		t.Fatalf("task status = %q, want it untouched", task.Status)
	}
}

// 行为：取消保留现场 —— 节点行与它的会话绑定都还在，只是状态变成 cancelled。
func TestSupervisionCancelKeepsRunflowNodeEvidence(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOn)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_stop_runflow",
		args: map[string]any{"reason": "卡死，先停这一轮"},
	}}
	ev := f.runStalledEvent(t, "cancel-keep-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	nr, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0, 1)
	if err != nil {
		t.Fatalf("RunflowNodeByKey: %v", err)
	}
	if nr.Status != RunflowNodeCancelled {
		t.Fatalf("node run status = %q, want cancelled", nr.Status)
	}
	if nr.SessionKey != "sess-idle" {
		t.Fatalf("session key = %q, cancel must keep the session binding", nr.SessionKey)
	}
	if nr.StartedAt.IsZero() {
		t.Fatal("started_at was cleared; cancel must keep the attempt record")
	}
}

// 行为：pause/resume 是执行层控制，不依赖 supervision 开关；无监管块也必须通过。
func TestPauseActionsDoNotRequireSupervisionBlock(t *testing.T) {
	brief := &SituationBrief{}
	actions := []RouterAction{
		{Kind: RouterActionPauseTask, Body: "用户要暂停"},
		{Kind: RouterActionResumeTask},
	}
	if err := validateSupervisionActions(brief, actions, RouterConfig{}); err != nil {
		t.Fatalf("pause/resume must be allowed without a supervision block: %v", err)
	}
}

// 行为：每轮一个 cancel 的硬上限已取消；同一轮多个收口动作只受副作用预算约束。
func TestSupervisionAllowsMultipleCancelActions(t *testing.T) {
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode: RouterSupervisionOn,
		OpenNodes: []SupervisionNodeState{{
			NodeID: "agent-1", RunflowNodeID: "nr-1", NodeKind: NodeKindAgent, Status: RunflowNodeRunning,
		}},
	}}
	actions := []RouterAction{
		{Kind: RouterActionCancelNode, RunflowNodeID: "nr-1", Reason: "卡死", Seq: 0},
		{Kind: RouterActionCancelNode, RunflowNodeID: "nr-1", Reason: "还是卡死", Seq: 1},
	}
	if err := validateSupervisionActions(brief, actions, RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn}}); err != nil {
		t.Fatalf("multiple cancel actions must no longer be capped per turn: %v", err)
	}
}

// 行为：Router 关掉 supervision 时仍能用 pause 工具把在飞任务停成 paused。
func TestSupervisionOffStillPausesTask(t *testing.T) {
	f := stalledRunFixture(t, RouterSupervisionOff)
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_stop_runflow",
		args: map[string]any{"reason": "用户要暂停"},
	}}
	ev := f.runStalledEvent(t, "pause-off-turn")
	if _, err := f.router.ConsumeRouterEvents(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("ConsumeRouterEvents: %v", err)
	}
	f.waitEvent(t, ev.ID, RouterEventDone)

	task, err := f.store.GetTask(context.Background(), "task-1")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if task.Status != StatusPaused {
		t.Fatalf("task status = %q, want paused with supervision off", task.Status)
	}
}
