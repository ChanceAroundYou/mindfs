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
		"agent-1": NodeRunUnknown,
		"agent-2": NodeRunCancelled,
	})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusWaitingUser)
	f.addNodeRun(t, NodeRun{ID: "nr-1", RunID: "run-1", NodeID: "agent-1", Attempt: 1,
		SessionKey: "sess-nr1",
		Status:     NodeRunUnknown, Output: map[string]any{"error": "startup_ambiguous_side_effect"}})
	// 真实 unknown 都有会话键；brief 注入据此把进度挂上，证据门才放行重试。
	f.svc.SetRouterTranscriptReader(&fakeTailReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-nr1": {{Type: "text", Text: "上一轮已经启动，继续确认进度"}},
	}})
	f.addNodeRun(t, NodeRun{ID: "nr-2", RunID: "run-1", NodeID: "agent-2", Attempt: 1,
		Status: NodeRunCancelled})
	return f
}

func TestUserTurnRetriesUnknownNodeWithoutEventTurn(t *testing.T) {
	f := userTurnRetryFixture(t)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_retry_node", args: map[string]any{"node_id": "agent-1", "reason": "请让该节点继续"}},
	}
	if _, _, err := f.activity.CreateUserActivity(context.Background(), "task-1",
		"请让该节点继续", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitForCondition(t, func() bool {
		_, err := f.store.WorkflowNodeRunByKey(context.Background(), "run-1", "agent-1", "", 0, 2)
		return err == nil
	})
	retried, err := f.store.WorkflowNodeRunByKey(context.Background(), "run-1", "agent-1", "", 0, 2)
	must(t, err, "retry NodeRun")
	if retried.PrevAttemptID != "nr-1" {
		t.Fatalf("prev attempt = %q, want nr-1", retried.PrevAttemptID)
	}
	prompt, ok := f.agent.lastPrompt()
	if !ok {
		t.Fatal("router turn did not record a prompt")
	}
	if !strings.Contains(prompt, `"failed_nodes"`) {
		t.Fatalf("user-turn brief lost the supervision block: %s", prompt)
	}
	if strings.Contains(prompt, "user_requested") {
		t.Fatalf("brief still carries the removed user_requested marker: %s", prompt)
	}
}

func TestUserTurnRetriesCancelledNodesToContinueChain(t *testing.T) {
	f := userTurnRetryFixture(t)
	f.agent.calls = []scriptedRouterCall{
		{tool: "router_retry_node", args: map[string]any{"node_id": "agent-1", "reason": "继续"}},
		{tool: "router_retry_node", args: map[string]any{"node_id": "agent-2", "reason": "继续下游"}},
	}
	if _, _, err := f.activity.CreateUserActivity(context.Background(), "task-1",
		"把这一轮继续跑完", CommentWorkflowChoiceEmpty, nil); err != nil {
		t.Fatalf("CreateUserActivity: %v", err)
	}
	waitForCondition(t, func() bool {
		_, err1 := f.store.WorkflowNodeRunByKey(context.Background(), "run-1", "agent-1", "", 0, 2)
		_, err2 := f.store.WorkflowNodeRunByKey(context.Background(), "run-1", "agent-2", "", 0, 2)
		return err1 == nil && err2 == nil
	})
	cancelledRetry, err := f.store.WorkflowNodeRunByKey(context.Background(), "run-1", "agent-2", "", 0, 2)
	must(t, err, "retry cancelled NodeRun")
	if cancelledRetry.PrevAttemptID != "nr-2" {
		t.Fatalf("prev attempt = %q, want nr-2", cancelledRetry.PrevAttemptID)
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
				NodeID: "agent-1", NodeRunID: "nr-1", FailureKind: kind,
				Status: NodeRunFail, Attempt: 6, RetriesUsed: 0,
			}},
		}}
		action := RouterAction{Kind: RouterActionRetryNode, NodeRunID: "nr-1", Reason: "agent-1"}
		if err := validateSupervisionActions(brief, []RouterAction{action}, cfg); err != nil {
			t.Errorf("retry of %s node refused without user request: %v", kind, err)
		}
	}
}

func TestValidateSupervisionRetryStillEnforcesPerNodeBudget(t *testing.T) {
	cfg := RouterConfig{Supervision: RouterSupervisionConfig{Mode: RouterSupervisionOn, MaxRetriesPerNode: 1}}
	brief := &SituationBrief{Supervision: &SupervisionObservation{
		Mode: RouterSupervisionOn,
		FailedNodes: []SupervisionNodeState{{
			NodeID: "agent-1", NodeRunID: "nr-1", FailureKind: SupervisionFailureUncertain,
			Status: NodeRunFail, Attempt: 6, RetriesUsed: 5,
		}},
	}}
	action := RouterAction{Kind: RouterActionRetryNode, NodeRunID: "nr-1", Reason: "agent-1"}
	err := validateSupervisionActions(brief, []RouterAction{action}, cfg)
	if err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("budget-exhausted retry err = %v, want budget error", err)
	}
}
