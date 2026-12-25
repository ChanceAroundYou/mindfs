package kanban

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// applyReplyTestDecision 用真实 ApplyRouteActions 应用一条带 brief 的决策，
// 供回复账本测试验证“记录后再应用”的接线，避免测试直接改账本状态冒充应用。
func applyReplyTestDecision(
	t *testing.T,
	ctx context.Context,
	taskStore *TaskStore,
	activity *ActivityService,
	rootID string,
	taskID string,
	decisionID string,
	brief *SituationBrief,
	msg *RouterUserMessage,
	trigger RouterTriggerKind,
	turnID string,
	actions []RouterAction,
) {
	t.Helper()
	if brief == nil {
		t.Fatalf("%s: brief required", decisionID)
	}
	rawBrief, err := json.Marshal(brief)
	if err != nil {
		t.Fatalf("%s: marshal brief: %v", decisionID, err)
	}
	decision := &RouterDecision{
		ID: decisionID, TaskID: taskID, RootID: rootID,
		TriggerKind: trigger, TurnID: turnID,
		BriefJSON: string(rawBrief), Actions: actions, Status: RouterDecisionApplying,
	}
	if msg != nil {
		decision.UserMessage = msg
		decision.TriggerRef = msg.ID
		if strings.TrimSpace(turnID) == "" {
			decision.TurnID = "msg:" + msg.ID
		}
	} else {
		decision.TriggerRef = brief.Trigger.Ref
	}
	rs := NewRouterStore(taskStore.db)
	if err := rs.InsertDecision(ctx, decision); err != nil {
		t.Fatalf("%s: InsertDecision: %v", decisionID, err)
	}
	if err := rs.UpdateDecisionResult(ctx, decision.ID, decision.Status, decision.Actions, decision.RouterSessionKey, decision.Agreement, decision.Error, decision.LatencyMS, decision.PromptTokens, decision.CompletionTokens); err != nil {
		t.Fatalf("%s: UpdateDecisionResult: %v", decisionID, err)
	}
	if activity != nil {
		if err := activity.ApplyRouteActions(ctx, decision); err != nil {
			t.Fatalf("%s: ApplyRouteActions: %v", decisionID, err)
		}
	}
}

func must2BScope(t *testing.T, c *routerTurnCollector) routerReplyScope {
	t.Helper()
	scope, ok := c.replyScopeValue()
	if !ok {
		t.Fatalf("collector has no reply scope")
	}
	return scope
}

func countActions(actions []RouterAction, kind RouterActionKind) int {
	n := 0
	for _, a := range actions {
		if a.Kind == kind {
			n++
		}
	}
	return n
}

func countRepliesByKind(replies []RouterReplyRecord, kind RouterReplyTurnKind) int {
	n := 0
	for _, r := range replies {
		if r.TurnKind == kind {
			n++
		}
	}
	return n
}
