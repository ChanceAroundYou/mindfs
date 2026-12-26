package kanban

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 用户留言回合也要能管 workflow 节点：用户说「让这个节点继续」时，Router 不能
// 因为「本回合没有监管事件」把重试挡回去；重启后冻结成 unknown / cancelled 的
// 节点同样要能显式重试。

func userTurnRetryFixture(t *testing.T) *coordinateFixture {
	t.Helper()
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.svc.SetRouterConfig(RouterConfig{
		Mode:        RouterModeCoordinate,
		IdleClose:   time.Hour,
		Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn},
	})
	f.stopLoop(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{
		"agent-1": RunflowNodePending,
		"agent-2": RunflowNodeCancelled,
	})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "agent-1",
		SessionKey: "sess-nr1",
		// 旧 unknown 的新承载：pending + recovery_required，待核实而非待运行。
		Status:        RunflowNodePending,
		PendingReason: RunflowNodePendingReasonRecoveryRequired,
		Output:        map[string]any{"error": "startup_ambiguous_side_effect"}})
	// 真实 unknown 都有会话键；brief 注入据此把进度挂上，证据门才放行重试。
	f.svc.SetRouterTranscriptReader(&fakeTailReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-nr1": {{Type: "text", Text: "上一轮已经启动，继续确认进度"}},
	}})
	f.addRunflowNode(t, RunflowNode{ID: "nr-2", RunID: "run-1", NodeID: "agent-2",
		Status: RunflowNodeCancelled})
	return f
}

func TestUserTurnRetriesUnknownNodeWithoutEventTurn(t *testing.T) {
	f := userTurnRetryFixture(t)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"node_id": "agent-1", "session_mode": RouterSessionModeNew, "reason": "请让该节点继续"}},
	}
	if _, _, err := f.activity.CreateUserActivity(context.Background(), "task-1",
		"请让该节点继续", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitForCondition(t, func() bool {
		nr, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0)
		return err == nil && nr.ExecutionGen == 1
	})
	retried, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0)
	must(t, err, "retry RunflowNode")
	if retried.SessionKey != "" || sessionModeForRunflowNode(retried) != RouterSessionModeNew {
		t.Fatalf("explicit new reused %q", retried.SessionKey)
	}
	if retried.ID != "nr-1" || retried.ExecutionGen != 1 {
		t.Fatalf("retry identity = %s/%d", retried.ID, retried.ExecutionGen)
	}
	prompt, ok := f.agent.lastPrompt()
	if !ok {
		t.Fatal("router turn did not record a prompt")
	}
	if !strings.Contains(prompt, "上一轮已经启动，继续确认进度") {
		t.Fatalf("user-turn message lost the supervision node progress: %s", prompt)
	}
	if strings.Contains(prompt, `"supervision":`) {
		t.Fatalf("user-turn message should stay conversational, not carry brief JSON: %s", prompt)
	}
	if strings.Contains(prompt, "user_requested") {
		t.Fatalf("brief still carries the removed user_requested marker: %s", prompt)
	}
}

func TestUserTurnRetriesUnknownNodeWithItsPreviousSession(t *testing.T) {
	f := userTurnRetryFixture(t)
	f.svc.SetSessionRunningProbe(func(string) bool { return false })
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_resume_node",
		args: map[string]any{
			"node_id": "agent-1", "session_mode": RouterSessionModeContinue,
			"session_key": "sess-nr1", "reason": "继续已有进度",
		},
	}}
	if _, _, err := f.activity.CreateUserActivity(context.Background(), "task-1",
		"继续已有进度", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitForCondition(t, func() bool {
		nr, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0)
		return err == nil && nr.ID == "nr-1" && nr.ExecutionGen == 1 && nr.SessionKey == "sess-nr1"
	})
	retried, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0)
	must(t, err, "retry RunflowNode")
	if retried.SessionKey != "sess-nr1" {
		t.Fatalf("retried session = %q, want sess-nr1", retried.SessionKey)
	}
	if got, _ := retried.Input[workflowNodeSessionModeKey].(string); got != RouterSessionModeContinue {
		t.Fatalf("retry session mode = %q, want continue", got)
	}
}

func TestUserTurnRestoresCancelledNodesToContinueChain(t *testing.T) {
	f := userTurnRetryFixture(t)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_resume_node", args: map[string]any{"node_id": "agent-2", "restore": true, "reason": "恢复被取消的节点"}},
	}
	if _, _, err := f.activity.CreateUserActivity(context.Background(), "task-1",
		"把这一轮继续跑完", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitForCondition(t, func() bool {
		// 等待节点被恢复到 queued
		nr, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-2", "", 0)
		return err == nil && nr.Status == RunflowNodePending
	})
	restored, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-2", "", 0)
	must(t, err, "restore cancelled RunflowNode")
	if restored.Status != RunflowNodePending {
		t.Fatalf("expected status=queued, got %s", restored.Status)
	}
}

func TestValidateSupervisionRetryAllowedRegardlessOfFailureKind(t *testing.T) {
	cfg := RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn, MaxRetriesPerNode: 1}}
	for _, kind := range []SupervisionFailureKind{
		SupervisionFailureUncertain,
		SupervisionFailureNonRetryable,
	} {
		brief := &SituationBrief{Supervision: &SupervisionObservation{
			Mode: RouterSupervisionOn,
			FailedNodes: []SupervisionNodeState{{
				NodeID: "agent-1", RunflowNodeID: "nr-1", FailureKind: kind,
				Status: RunflowNodeFail, RetriesUsed: 0,
			}},
		}}
		action := RouterAction{Kind: RouterActionRetryNode, RunflowNodeID: "nr-1", Reason: "agent-1"}
		if err := validateSupervisionActions(brief, []RouterAction{action}, cfg); err != nil {
			t.Errorf("retry of %s node refused without user request: %v", kind, err)
		}
	}
}

// 每节点重试预算已按 2026-12-17 裁决移除（spec：不用动作次数限制 Router 的
// 流程选择）；RetriesUsed 超过 MaxRetriesPerNode 不再在校验层拦。
func TestValidateSupervisionRetryIgnoresPerNodeBudget(t *testing.T) {
	cfg := RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn, MaxRetriesPerNode: 1}}
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode: RouterSupervisionOn,
		FailedNodes: []SupervisionNodeState{{
			NodeID: "agent-1", RunflowNodeID: "nr-1", FailureKind: SupervisionFailureUncertain,
			Status: RunflowNodeFail, RetriesUsed: 5,
		}},
	}}
	action := RouterAction{Kind: RouterActionRetryNode, RunflowNodeID: "nr-1", Reason: "agent-1"}
	if err := validateSupervisionActions(brief, []RouterAction{action}, cfg); err != nil {
		t.Fatalf("budget-exhausted retry refused: %v", err)
	}
}

func TestUserTurnRetriesUnknownNodeByDefault(t *testing.T) {
	f := userTurnRetryFixture(t)
	f.svc.SetSessionRunningProbe(func(string) bool { return false })
	f.agent.calls = []scriptedRouterCall{{
		tool: "router_resume_node",
		args: map[string]any{
			"node_id": "agent-1",
			"reason":  "继续已有进度",
		},
	}}
	if _, _, err := f.activity.CreateUserActivity(context.Background(), "task-1",
		"继续已有进度", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitForCondition(t, func() bool {
		nr, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0)
		return err == nil && nr.ID == "nr-1" && nr.ExecutionGen == 1 && nr.SessionKey == "sess-nr1"
	})
	retried, err := f.store.RunflowNodeByKey(context.Background(), "run-1", "agent-1", "", 0)
	must(t, err, "retry RunflowNode")
	if retried.SessionKey != "sess-nr1" {
		t.Fatalf("retried session = %q, want sess-nr1", retried.SessionKey)
	}
	if got, _ := retried.Input[workflowNodeSessionModeKey].(string); got != RouterSessionModeContinue {
		t.Fatalf("retry session mode = %q, want continue", got)
	}
}

func TestUserTurnReopensSuccessfulNodeWithBoundSession(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeSuccess})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "agent-1", Status: RunflowNodeSuccess, SessionKey: "bound"})
	f.agent.calls = []scriptedRouterCall{{tool: "router_resume_node", args: map[string]any{"node_id": "agent-1", "reopen": true}}}
	ctx := context.Background()
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "重新检查", CommentWorkflowChoiceEmpty, nil)
	must(t, err, "reopen")
	waitForCondition(t, func() bool {
		nr, err := f.store.RunflowNodeByKey(ctx, "run-1", "agent-1", "", 0)
		return err == nil && nr.SessionKey == "bound" && nr.ID == "nr-1" && nr.Status != RunflowNodeSuccess
	})
}

func TestResumeNodeChecksCurrentPath(t *testing.T) {
	for _, tc := range []struct {
		status, route string
		allowed       bool
	}{
		{RunflowNodePending, "yes", true}, {RunflowNodeSkipped, "yes", true}, {RunflowNodeSkipped, "no", false}, {RunflowNodePending, "no", false}, {RunflowNodePending, "", false},
	} {
		run := &Runflow{ID: "r", Graph: wfDef(wfNode("cond", NodeKindCondition), wfNode("middle", NodeKindAgent), wfNode("work", NodeKindAgent)), NodeStates: map[string]string{"cond": RunflowNodeSuccess, "middle": RunflowNodeSkipped, "work": tc.status}, SelectedRoutes: map[string]string{"cond": tc.route}}
		run.Graph.Edges = []WorkflowEdge{{From: "cond", To: "middle", Route: "yes"}, {From: "middle", To: "work"}}
		if tc.route == "" {
			run.NodeStates["cond"] = RunflowNodePending
			run.NodeStates["middle"] = RunflowNodePending
		}
		if err := checkNodeResumePath(run, "work"); (err == nil) != tc.allowed {
			t.Errorf("%+v: %v", tc, err)
		}
		if run.NodeStates["work"] != tc.status {
			t.Fatal("probe changed projection")
		}
	}
}

func TestUserTurnResumesSelectedSkippedNode(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeSkipped})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.addRunflowNode(t, RunflowNode{ID: "nr-1", RunID: "run-1", NodeID: "agent-1", Status: RunflowNodeSkipped})
	f.agent.calls = []scriptedRouterCall{{tool: "router_resume_node", args: map[string]any{"node_id": "agent-1"}}}
	ctx := context.Background()
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "继续已跳过节点", CommentWorkflowChoiceEmpty, nil)
	must(t, err, "resume")
	waitForCondition(t, func() bool {
		nr, err := f.store.RunflowNodeByKey(ctx, "run-1", "agent-1", "", 0)
		return err == nil && nr.ID == "nr-1" && nr.ExecutionGen == 1
	})
}

func TestUserTurnResumesPendingNode(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodePending})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.agent.calls = []scriptedRouterCall{{tool: "router_resume_node", args: map[string]any{"node_id": "agent-1"}}}
	ctx := context.Background()
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "继续待运行节点", CommentWorkflowChoiceEmpty, nil)
	must(t, err, "resume")
	waitForCondition(t, func() bool {
		_, err := f.store.RunflowNodeByKey(ctx, "run-1", "agent-1", "", 0)
		return err == nil
	})
}

func TestUserTurnResumesPendingNodeExplicitContinue(t *testing.T) {
	f := newCoordinateFixture(t, RouterModeCoordinate)
	f.stopLoop(t)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodePending})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusPending)
	f.agent.calls = []scriptedRouterCall{{tool: "router_resume_node", args: map[string]any{"node_id": "agent-1", "session_mode": "continue", "session_key": "", "restore": false, "reopen": false, "reason": "resume pending"}}}
	ctx := context.Background()
	_, _, err := f.activity.CreateUserActivity(ctx, "task-1", "继续待运行节点", CommentWorkflowChoiceEmpty, nil)
	must(t, err, "resume")
	waitForCondition(t, func() bool {
		_, err := f.store.RunflowNodeByKey(ctx, "run-1", "agent-1", "", 0)
		return err == nil
	})
}
