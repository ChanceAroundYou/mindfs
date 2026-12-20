package kanban

import "testing"

// 用户裁定（2026-12-12）：彻底放开 workflow 新建/修改。save_workflow 与
// patch_run 不再只限 worker_request 回合，任何运行期事件回合都能直接发。
func TestRuntimeEventAllowsWorkflowAuthoring(t *testing.T) {
	base := &SituationBrief{
		Task:      RouterBriefTask{Status: StatusWaitingUser},
		Trigger:   RouterBriefTrigger{Kind: RouterTriggerRunSettled},
		Event:     &RouterBriefEvent{Kind: string(RouterEventRunSettled)},
		LatestRun: &RouterBriefRun{ID: "run-1"},
	}
	for _, action := range []RouterAction{
		{Kind: RouterActionSaveWorkflow, WorkflowID: "wf-1"},
		{Kind: RouterActionPatchRun, RunID: "run-1"},
	} {
		if err := validateRuntimeEventActions(base, []RouterAction{action}, RouterConfig{}); err != nil {
			t.Fatalf("%s rejected on run_settled: %v", action.Kind, err)
		}
	}
}

func TestCheckpointTurnAllowsContinuationWithGuards(t *testing.T) {
	base := &SituationBrief{
		Task:    RouterBriefTask{Status: StatusWaitingUser},
		Trigger: RouterBriefTrigger{Kind: RouterTriggerTurnSettled},
		Event:   &RouterBriefEvent{Kind: string(RouterEventTurnSettled)},
	}
	for _, action := range []RouterAction{
		{Kind: RouterActionMessageAgent, Body: "继续"},
		{Kind: RouterActionRunWorkflow, WorkflowID: "wf-1"},
	} {
		if err := validateRuntimeEventActions(base, []RouterAction{action}, RouterConfig{}); err != nil {
			t.Fatalf("%s rejected on checkpoint: %v", action.Kind, err)
		}
	}
	paused := *base
	paused.Task.Status = StatusPaused
	if err := validateRuntimeEventActions(&paused, []RouterAction{{Kind: RouterActionMessageAgent, Body: "继续"}}, RouterConfig{}); err == nil {
		t.Fatal("paused task accepted continuation")
	}
	stale := *base
	stale.Trigger = RouterBriefTrigger{Kind: RouterTriggerRunSettled, Ref: "run-old"}
	stale.Event = &RouterBriefEvent{Kind: string(RouterEventRunSettled)}
	stale.LatestRun = &RouterBriefRun{ID: "run-new"}
	if err := validateRuntimeEventActions(&stale, []RouterAction{{Kind: RouterActionRunWorkflow, WorkflowID: "wf-1"}}, RouterConfig{}); err == nil {
		t.Fatal("stale run_settled accepted continuation")
	}
	// 白名单移除后（2026-12-17 裁决）：heartbeat / run_stalled / 未知 kind 在
	// 校验层不再按种类被拒；「没有来源留言的回合不能续聊」这条边界落在应用层
	// routeActionAllowedWithoutUserActivity（TestNoUserActivityContinuationGate 钉住）。
	for _, kind := range []RouterTriggerKind{
		RouterTriggerKind("turn_heartbeat"), RouterTriggerRunStalled, RouterTriggerKind("direct_stalled"),
	} {
		stalled := *base
		stalled.Trigger = RouterBriefTrigger{Kind: kind}
		stalled.Event = &RouterBriefEvent{Kind: string(kind)}
		if err := validateRuntimeEventActions(&stalled, []RouterAction{{Kind: RouterActionMessageAgent, Body: "继续"}}, RouterConfig{}); err != nil {
			t.Fatalf("%s rejected at validation layer (apply-layer gate should carry it): %v", kind, err)
		}
	}
}

func TestNoUserActivityContinuationGate(t *testing.T) {
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerTurnSettled), RouterActionMessageAgent) {
		t.Fatal("turn_settled should allow message_agent")
	}
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerRunSettled), RouterActionRunWorkflow) {
		t.Fatal("run_settled should allow run_workflow")
	}
	if routeActionAllowedWithoutUserActivity("turn_heartbeat", RouterActionMessageAgent) {
		t.Fatal("heartbeat should not allow message_agent")
	}
	if !routeActionAllowedWithoutUserActivity("turn_heartbeat", RouterActionSay) {
		t.Fatal("heartbeat should allow a timeline say")
	}
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerRunStalled), RouterActionMessageAgent) {
		t.Fatal("run_stalled should not allow message_agent")
	}
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerKind("direct_stalled")), RouterActionRunWorkflow) {
		t.Fatal("direct_stalled should not allow run_workflow")
	}
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerTurnSettled), RouterActionSay) {
		t.Fatal("say should stay allowed")
	}
}

func TestAutonomousManagementActionsAllowedWithoutUserMessage(t *testing.T) {
	for _, kind := range []RouterActionKind{
		RouterActionRetryNode,
		RouterActionResumeRun,
		RouterActionPauseTask,
		RouterActionPauseRun,
		RouterActionResumeTask,
		RouterActionCancelNode,
		RouterActionCancelRun,
		RouterActionSetNodeModel,
		RouterActionSetNodeSession,
		RouterActionSkipNode,
		RouterActionPatchRun,
		RouterActionRestoreNode,
		RouterActionSetNodeStatus,
	} {
		if !routeActionAllowedWithoutUserActivity(string(RouterTriggerRunStalled), kind) {
			t.Fatalf("%s should be available to autonomous task management", kind)
		}
	}
	if routeActionAllowedWithoutUserActivity(string(RouterTriggerRunStalled), RouterActionDeliver) {
		t.Fatal("deliver must keep a real user message")
	}
	if !routeActionAllowedWithoutUserActivity(string(RouterTriggerRunStalled), RouterActionAnswerWaiting) {
		t.Fatal("answer_ask must be available to autonomous task management")
	}
}
